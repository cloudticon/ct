package controller

import (
	"bytes"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"

	"github.com/cloudticon/ct/api/v1alpha1"
	"github.com/cloudticon/ct/pkg/diag"
	"github.com/cloudticon/ct/pkg/rendercontract"
)

func envelope(t *testing.T, p rendercontract.Payload) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := rendercontract.Encode(&b, p); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func podWithImageID(id string) *corev1.Pod {
	return &corev1.Pod{Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{ImageID: id}}}}
}

func TestReadOutcome(t *testing.T) {
	const digest = "sha256:" + "ab12ab12ab12ab12ab12ab12ab12ab12ab12ab12ab12ab12ab12ab12ab12ab12"
	ok := rendercontract.Payload{Contract: 1, CT: "v0", OK: true, Files: []rendercontract.File{{Name: "a.yaml", Content: "x"}}, Diagnostics: diag.List{}}
	failed := rendercontract.Payload{Contract: 1, CT: "v0", OK: false, Files: []rendercontract.File{}, Diagnostics: diag.List{
		{Code: "z-code", Message: "later", File: "main.ct", Line: 9, Column: 1},
		{Code: "unknown-field", Message: "no such field", File: "main.ct", Line: 3, Column: 7},
	}}
	noFile := rendercontract.Payload{Contract: 1, CT: "v0", OK: false, Files: []rendercontract.File{}, Diagnostics: diag.List{{Code: "boom", Message: "it broke"}}}
	good := envelope(t, ok)
	tests := []struct {
		name       string
		logs       []byte
		pod        *corev1.Pod
		wantReason string
		wantMsg    string
		wantDigest string
	}{
		{"ok", good, podWithImageID("docker-pullable://ghcr.io/x/app@" + digest), v1alpha1.ReasonRendered, "", digest},
		{"ok no digest", good, &corev1.Pod{}, v1alpha1.ReasonRendered, "", ""},
		{"ok bare digest", good, podWithImageID(digest), v1alpha1.ReasonRendered, "", digest},
		{"ok bad bare digest", good, podWithImageID("sha256:xyz"), v1alpha1.ReasonRendered, "", ""},
		{"ok bare image id", good, podWithImageID("ab12"), v1alpha1.ReasonRendered, "", ""},
		{"render failed", envelope(t, failed), podWithImageID("ghcr.io/x/app@" + digest), v1alpha1.ReasonRenderFailed, "main.ct:3:7 unknown-field: no such field", digest},
		{"render failed no file", envelope(t, noFile), nil, v1alpha1.ReasonRenderFailed, "boom: it broke", ""},
		{"no envelope", []byte("just logs\n"), nil, v1alpha1.ReasonOutputInvalid, "", ""},
		{"truncated", good[:len(good)/2], nil, v1alpha1.ReasonOutputInvalid, "", ""},
		{"checksum", bytes.Replace(good, []byte("sha256="), []byte("sha256=00"), 1), nil, v1alpha1.ReasonOutputInvalid, "", ""},
		{"unsupported", []byte(strings.Replace(string(good), "CT-RESULT 1 ", "CT-RESULT 2 ", 2)), nil, v1alpha1.ReasonContractUnsupported, "", ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := readOutcome(tc.logs, tc.pod)
			if got.Reason != tc.wantReason {
				t.Fatalf("reason = %q (%s), want %q", got.Reason, got.Message, tc.wantReason)
			}
			if tc.wantMsg != "" && got.Message != tc.wantMsg {
				t.Errorf("message = %q, want %q", got.Message, tc.wantMsg)
			}
			if got.Reason != v1alpha1.ReasonRendered && got.Reason != v1alpha1.ReasonRenderFailed && got.Message == "" {
				t.Error("invalid outcome must carry a message")
			}
			if got.ImageDigest != tc.wantDigest {
				t.Errorf("digest = %q, want %q", got.ImageDigest, tc.wantDigest)
			}
		})
	}
}

func TestReadOutcomeOversize(t *testing.T) {
	logs := []byte("CT-RESULT 1 BEGIN sha256=" + strings.Repeat("0", 64) + " bytes=99999999\nCT-RESULT 1 END\n")
	if got := readOutcome(logs, nil); got.Reason != v1alpha1.ReasonOutputInvalid {
		t.Fatalf("reason = %q, want OutputInvalid", got.Reason)
	}
}

func TestPodWaitingReason(t *testing.T) {
	waiting := func(r string) *corev1.Pod {
		return &corev1.Pod{Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: r}}}}}}
	}
	tests := []struct {
		name      string
		pod       *corev1.Pod
		reason    string
		transient bool
	}{
		{"ErrImagePull", waiting("ErrImagePull"), v1alpha1.ReasonImagePullFailed, true},
		{"ImagePullBackOff", waiting("ImagePullBackOff"), v1alpha1.ReasonImagePullFailed, true},
		{"InvalidImageName", waiting("InvalidImageName"), v1alpha1.ReasonImagePullFailed, false},
		{"ContainerCreating", waiting("ContainerCreating"), "", false},
		{"running", &corev1.Pod{}, "", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r, tr := podWaitingReason(tc.pod)
			if r != tc.reason || tr != tc.transient {
				t.Fatalf("got (%q, %v), want (%q, %v)", r, tr, tc.reason, tc.transient)
			}
		})
	}
}

func TestDiagnosticsFor(t *testing.T) {
	var ds diag.List
	for i := 25; i >= 1; i-- {
		ds = append(ds, diag.Diagnostic{Code: "c", Message: "m", File: "f.ct", Line: i, Column: 1})
	}
	ds = append(ds, diag.Diagnostic{Code: "b", File: "f.ct", Line: 1, Column: 1}, diag.Diagnostic{Code: "a", File: "a.ct", Line: 50})
	got := diagnosticsFor(rendercontract.Payload{Diagnostics: ds})
	if len(got) != 20 {
		t.Fatalf("len = %d, want 20", len(got))
	}
	if got[0].File != "a.ct" || got[1].Code != "b" || got[2].Code != "c" || got[2].Line != 1 || got[19].Line != 18 {
		t.Fatalf("unexpected order: first=%+v second=%+v third=%+v last=%+v", got[0], got[1], got[2], got[19])
	}
	if got := diagnosticsFor(rendercontract.Payload{}); len(got) != 0 {
		t.Fatalf("empty payload gave %v", got)
	}
}
