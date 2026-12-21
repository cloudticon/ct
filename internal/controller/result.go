package controller

import (
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"

	corev1 "k8s.io/api/core/v1"

	"github.com/cloudticon/ct/api/v1alpha1"
	"github.com/cloudticon/ct/pkg/diag"
	"github.com/cloudticon/ct/pkg/rendercontract"
)

// maxStatusDiagnostics caps the diagnostics copied into the CtRelease status.
const maxStatusDiagnostics = 20

// Outcome is what a finished render Job reported.
type Outcome struct {
	Payload     rendercontract.Payload
	ImageDigest string
	// Reason is one of the v1alpha1 Reason* constants; Message explains it.
	Reason, Message string
}

// readOutcome decodes the envelope in the render pod's logs and maps it to a
// status reason. The payload is only meaningful with ReasonRendered (and, for
// the diagnostics, ReasonRenderFailed).
func readOutcome(logs []byte, pod *corev1.Pod) Outcome {
	out := Outcome{ImageDigest: imageDigest(pod)}
	p, err := rendercontract.Decode(logs)
	if err != nil {
		var unsupported *rendercontract.UnsupportedError
		switch {
		case errors.As(err, &unsupported):
			out.Reason = v1alpha1.ReasonContractUnsupported
		default:
			// ErrNoEnvelope, ErrTruncated, ErrChecksum, ErrOversize and
			// anything else the decoder rejects.
			out.Reason = v1alpha1.ReasonOutputInvalid
		}
		out.Message = err.Error()
		return out
	}
	out.Payload = p
	if p.OK {
		out.Reason = v1alpha1.ReasonRendered
		return out
	}
	out.Reason = v1alpha1.ReasonRenderFailed
	out.Message = "render failed"
	if ds := sortedDiagnostics(p); len(ds) > 0 {
		out.Message = formatDiagnostic(ds[0])
	}
	return out
}

// formatDiagnostic is "<file>:<line>:<column> <code>: <message>", each part
// capped (the diagnostics come from the package image).
func formatDiagnostic(d diag.Diagnostic) string {
	msg := truncate(d.Code, maxFieldBytes) + ": " + truncate(d.Message, maxDiagnosticMessageBytes)
	if d.File == "" {
		return msg
	}
	return truncate(fmt.Sprintf("%s:%d:%d %s", truncate(d.File, maxFieldBytes), d.Line, d.Column, msg), maxMessageBytes)
}

// bareDigest matches an imageID that is only a digest, as containerd can
// report for images loaded into the node (kind load).
var bareDigest = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// imageDigest returns the sha256:… part of the first container's imageID,
// which is either <repo>@sha256:… or a bare sha256:<hex>.
func imageDigest(pod *corev1.Pod) string {
	if pod == nil || len(pod.Status.ContainerStatuses) == 0 {
		return ""
	}
	id := pod.Status.ContainerStatuses[0].ImageID
	if bareDigest.MatchString(id) {
		return id
	}
	_, digest, ok := strings.Cut(id, "@")
	if !ok || !strings.HasPrefix(digest, "sha256:") {
		return ""
	}
	return digest
}

// podWaitingReason reports why a render pod is stuck before running. transient
// is true when the kubelet retries on its own (a pull may still succeed) and
// false when waiting cannot help (an invalid image name).
func podWaitingReason(pod *corev1.Pod) (reason string, transient bool) {
	if pod == nil {
		return "", false
	}
	statuses := append(append([]corev1.ContainerStatus{}, pod.Status.InitContainerStatuses...), pod.Status.ContainerStatuses...)
	for _, cs := range statuses {
		w := cs.State.Waiting
		if w == nil {
			continue
		}
		switch w.Reason {
		case "ErrImagePull", "ImagePullBackOff":
			return v1alpha1.ReasonImagePullFailed, true
		case "InvalidImageName":
			return v1alpha1.ReasonImagePullFailed, false
		}
	}
	return "", false
}

func sortedDiagnostics(p rendercontract.Payload) []diag.Diagnostic {
	ds := append([]diag.Diagnostic(nil), p.Diagnostics...)
	sort.SliceStable(ds, func(i, j int) bool {
		a, b := ds[i], ds[j]
		if a.File != b.File {
			return a.File < b.File
		}
		if a.Line != b.Line {
			return a.Line < b.Line
		}
		if a.Column != b.Column {
			return a.Column < b.Column
		}
		return a.Code < b.Code
	})
	return ds
}

// diagnosticsFor converts the payload diagnostics for the status: sorted by
// (file, line, column, code), capped at 20, each field length-capped.
func diagnosticsFor(p rendercontract.Payload) []v1alpha1.Diagnostic {
	ds := sortedDiagnostics(p)
	if len(ds) > maxStatusDiagnostics {
		ds = ds[:maxStatusDiagnostics]
	}
	out := make([]v1alpha1.Diagnostic, 0, len(ds))
	for _, d := range ds {
		out = append(out, v1alpha1.Diagnostic{
			Code:    truncate(d.Code, maxFieldBytes),
			File:    truncate(d.File, maxFieldBytes),
			Line:    d.Line,
			Column:  d.Column,
			Message: truncate(d.Message, maxDiagnosticMessageBytes),
		})
	}
	return out
}
