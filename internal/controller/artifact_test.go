package controller

import (
	"reflect"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"

	"github.com/cloudticon/ct/api/v1alpha1"
)

func TestRevisionOf(t *testing.T) {
	got := revisionOf("v1.2.3", "sha256:aaa", "sha256:bbb")
	if want := "v1.2.3@sha256:aaa/values@sha256:bbb"; got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}

func artifactTestRelease() *v1alpha1.CtRelease {
	return &v1alpha1.CtRelease{ObjectMeta: metav1.ObjectMeta{Name: "app", Namespace: "apps", UID: types.UID("uid-1"), Generation: 4}}
}

func TestDesiredExternalArtifact(t *testing.T) {
	u := desiredExternalArtifact(artifactTestRelease())
	if u.GroupVersionKind() != ExternalArtifactGVK || u.GetName() != "app" || u.GetNamespace() != "apps" {
		t.Fatalf("bad identity: %v", u.Object)
	}
	refs := u.GetOwnerReferences()
	if len(refs) != 1 || refs[0].Kind != "CtRelease" || refs[0].Name != "app" || refs[0].UID != "uid-1" ||
		refs[0].Controller == nil || !*refs[0].Controller {
		t.Fatalf("bad ownerRef: %+v", refs)
	}
	src, _, _ := unstructured.NestedMap(u.Object, "spec", "sourceRef")
	want := map[string]any{"apiVersion": "ct.cloudticon.com/v1alpha1", "kind": "CtRelease", "name": "app", "namespace": "apps"}
	if !reflect.DeepEqual(src, want) {
		t.Fatalf("sourceRef %v", src)
	}
}

func TestSetArtifactStatus(t *testing.T) {
	u := desiredExternalArtifact(artifactTestRelease())
	u.SetGeneration(7)
	stamp := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	a := Artifact{Path: "apps/app/abc.tar.gz", URL: "http://x/apps/app/abc.tar.gz", Revision: "rev", Digest: "sha256:abc", Size: 12, LastUpdate: metav1.NewTime(stamp)}
	setArtifactStatus(u, a)
	art, _, _ := unstructured.NestedMap(u.Object, "status", "artifact")
	want := map[string]any{"url": a.URL, "revision": "rev", "digest": "sha256:abc", "path": a.Path, "size": int64(12), "lastUpdateTime": "2026-12-21T10:00:00Z"}
	if !reflect.DeepEqual(art, want) {
		t.Fatalf("artifact %v", art)
	}
	conds, _, _ := unstructured.NestedSlice(u.Object, "status", "conditions")
	wantC := []any{map[string]any{"type": "Ready", "status": "True", "reason": "Succeeded", "message": "stored artifact for revision rev", "observedGeneration": int64(7), "lastTransitionTime": "2026-12-21T10:00:00Z"}}
	if !reflect.DeepEqual(conds, wantC) {
		t.Fatalf("conditions %v", conds)
	}
	// Setting it again replaces, not appends.
	setArtifactStatus(u, a)
	conds, _, _ = unstructured.NestedSlice(u.Object, "status", "conditions")
	if len(conds) != 1 {
		t.Fatal("conditions duplicated")
	}
}
