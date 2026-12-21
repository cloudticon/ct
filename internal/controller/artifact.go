package controller

import (
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/cloudticon/ct/api/v1alpha1"
)

// Flux kinds the controller creates or watches, handled as unstructured so
// the Flux API packages are not imported.
var (
	ExternalArtifactGVK = schema.GroupVersionKind{Group: "source.toolkit.fluxcd.io", Version: "v1", Kind: "ExternalArtifact"}
	KustomizationGVK    = schema.GroupVersionKind{Group: "kustomize.toolkit.fluxcd.io", Version: "v1", Kind: "Kustomization"}
)

// revisionOf is the artifact revision: the image tag and digest plus a hash
// of the values, so a change to either gives a new revision.
func revisionOf(tag, imageDigest, valuesHash string) string {
	return tag + "@" + imageDigest + "/values@" + valuesHash
}

// desiredExternalArtifact returns the ExternalArtifact for rel, owned by it.
// Its status is set separately with setArtifactStatus.
func desiredExternalArtifact(rel *v1alpha1.CtRelease) *unstructured.Unstructured {
	u := &unstructured.Unstructured{}
	u.SetGroupVersionKind(ExternalArtifactGVK)
	u.SetName(rel.Name)
	u.SetNamespace(rel.Namespace)
	u.SetOwnerReferences([]metav1.OwnerReference{ownerRef(rel)})
	_ = unstructured.SetNestedField(u.Object, map[string]any{
		"apiVersion": v1alpha1.GroupVersion.String(),
		"kind":       "CtRelease",
		"name":       rel.Name,
		"namespace":  rel.Namespace,
	}, "spec", "sourceRef")
	return u
}

// setArtifactStatus writes status.artifact and a Ready=True condition.
func setArtifactStatus(u *unstructured.Unstructured, a Artifact) {
	stamp := a.LastUpdate.UTC().Format(time.RFC3339)
	_ = unstructured.SetNestedMap(u.Object, map[string]any{
		"url":            a.URL,
		"revision":       a.Revision,
		"digest":         a.Digest,
		"path":           a.Path,
		"size":           a.Size,
		"lastUpdateTime": stamp,
	}, "status", "artifact")
	_ = unstructured.SetNestedSlice(u.Object, []any{map[string]any{
		"type":               "Ready",
		"status":             "True",
		"reason":             "Succeeded",
		"message":            "stored artifact for revision " + a.Revision,
		"observedGeneration": u.GetGeneration(),
		"lastTransitionTime": stamp,
	}}, "status", "conditions")
}
