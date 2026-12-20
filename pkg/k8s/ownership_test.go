package k8s

import (
	"context"
	"testing"

	"github.com/cloudticon/ct/pkg/diag"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"
)

var (
	gvrConfigMap = schema.GroupVersionResource{Version: "v1", Resource: "configmaps"}
	gvrService   = schema.GroupVersionResource{Version: "v1", Resource: "services"}
	gvrNamespace = schema.GroupVersionResource{Version: "v1", Resource: "namespaces"}
	gvrCRD       = schema.GroupVersionResource{Group: "apiextensions.k8s.io", Version: "v1", Resource: "customresourcedefinitions"}
)

// seedLive puts a live object into the fake dynamic client. instance is the
// ct.cloudticon.com/instance label ("" = no label).
func seedLive(t *testing.T, dyn *dynamicfake.FakeDynamicClient, gvr schema.GroupVersionResource, apiVersion, kind, ns, name, uid, instance string) {
	t.Helper()
	obj := &unstructured.Unstructured{Object: map[string]interface{}{"apiVersion": apiVersion, "kind": kind}}
	obj.SetName(name)
	obj.SetNamespace(ns)
	obj.SetUID(types.UID(uid))
	if instance != "" {
		obj.SetLabels(map[string]string{instanceLabelKey: instance, managedByLabelKey: managedByLabelVal})
	}
	require.NoError(t, dyn.Tracker().Create(gvr, obj, ns))
}

// deletions returns name -> UID precondition of every delete call.
func deletions(dyn *dynamicfake.FakeDynamicClient) map[string]string {
	out := map[string]string{}
	for _, a := range dyn.Actions() {
		d, ok := a.(k8stesting.DeleteActionImpl)
		if !ok {
			continue
		}
		uid := ""
		if p := d.DeleteOptions.Preconditions; p != nil && p.UID != nil {
			uid = string(*p.UID)
		}
		out[d.GetName()] = uid
	}
	return out
}

func cm(name string) Resource {
	return Resource{"apiVersion": "v1", "kind": "ConfigMap", "metadata": map[string]interface{}{"name": name, "namespace": "test-ns"}}
}

func TestPrune_DeletesOnlyOwnedObjectsWithUIDPrecondition(t *testing.T) {
	c, dyn := newReleaseTestClient(t)
	c.Namespace = "test-ns"
	seedInventory(t, c, "test-ns", "rel", []ResourceRef{
		{APIVersion: "v1", Kind: "ConfigMap", Namespace: "test-ns", Name: "keep"},
		{APIVersion: "v1", Kind: "ConfigMap", Namespace: "test-ns", Name: "ours"},
		{APIVersion: "v1", Kind: "ConfigMap", Namespace: "test-ns", Name: "theirs"},
		{APIVersion: "v1", Kind: "Service", Namespace: "test-ns", Name: "unlabeled"},
		{APIVersion: "v1", Kind: "Service", Namespace: "test-ns", Name: "gone"},
	})
	seedLive(t, dyn, gvrConfigMap, "v1", "ConfigMap", "test-ns", "ours", "uid-ours", "rel")
	seedLive(t, dyn, gvrConfigMap, "v1", "ConfigMap", "test-ns", "theirs", "uid-theirs", "other-release")
	seedLive(t, dyn, gvrService, "v1", "Service", "test-ns", "unlabeled", "uid-x", "")

	require.NoError(t, c.applyRelease(context.Background(), "test-ns", "rel", []Resource{cm("keep")}, ApplyOpts{}))
	assert.Equal(t, map[string]string{"ours": "uid-ours"}, deletions(dyn))
}

func TestPrune_KeepsNamespacesAndCRDsWithoutOptIn(t *testing.T) {
	c, dyn := newReleaseTestClient(t)
	c.Namespace = "test-ns"
	inventory := []ResourceRef{
		{APIVersion: "v1", Kind: "ConfigMap", Namespace: "test-ns", Name: "keep"},
		{APIVersion: "v1", Kind: "Namespace", Name: "team"},
		{APIVersion: "apiextensions.k8s.io/v1", Kind: "CustomResourceDefinition", Name: "widgets.example.com"},
	}
	seedInventory(t, c, "test-ns", "rel", inventory)
	seedLive(t, dyn, gvrNamespace, "v1", "Namespace", "", "team", "uid-ns", "rel")
	seedLive(t, dyn, gvrCRD, "apiextensions.k8s.io/v1", "CustomResourceDefinition", "", "widgets.example.com", "uid-crd", "rel")

	require.NoError(t, c.applyRelease(context.Background(), "test-ns", "rel", []Resource{cm("keep")}, ApplyOpts{}))
	assert.Empty(t, deletions(dyn))
	refs, err := loadInventory(context.Background(), c, "test-ns", "rel")
	require.NoError(t, err)
	assert.ElementsMatch(t, inventory, refs, "kept objects stay tracked so a later opt-in can prune them")

	require.NoError(t, c.applyRelease(context.Background(), "test-ns", "rel", []Resource{cm("keep")}, ApplyOpts{PruneNamespaces: true, PruneCRDs: true}))
	assert.Equal(t, map[string]string{"team": "uid-ns", "widgets.example.com": "uid-crd"}, deletions(dyn))
}

func TestApplyRelease_EmptyRenderRefusesToPrune(t *testing.T) {
	c, dyn := newReleaseTestClient(t)
	c.Namespace = "test-ns"
	seedInventory(t, c, "test-ns", "rel", []ResourceRef{{APIVersion: "v1", Kind: "ConfigMap", Namespace: "test-ns", Name: "ours"}})
	seedLive(t, dyn, gvrConfigMap, "v1", "ConfigMap", "test-ns", "ours", "uid-ours", "rel")

	err := c.applyRelease(context.Background(), "test-ns", "rel", nil, ApplyOpts{})
	var list diag.List
	require.ErrorAs(t, err, &list)
	assert.Equal(t, diag.CodeEmptyRender, list[0].Code)
	assert.Contains(t, list[0].Hint, "ct delete")
	assert.Empty(t, deletions(dyn))
}

func TestDeleteRelease_OnlyOwnedAndKeepsNamespaces(t *testing.T) {
	c, dyn := newReleaseTestClient(t)
	c.Namespace = "test-ns"
	seedInventory(t, c, "test-ns", "rel", []ResourceRef{
		{APIVersion: "v1", Kind: "ConfigMap", Namespace: "test-ns", Name: "ours"},
		{APIVersion: "v1", Kind: "ConfigMap", Namespace: "test-ns", Name: "theirs"},
		{APIVersion: "v1", Kind: "Namespace", Name: "team"},
	})
	seedLive(t, dyn, gvrConfigMap, "v1", "ConfigMap", "test-ns", "ours", "uid-ours", "rel")
	seedLive(t, dyn, gvrConfigMap, "v1", "ConfigMap", "test-ns", "theirs", "uid-theirs", "")
	seedLive(t, dyn, gvrNamespace, "v1", "Namespace", "", "team", "uid-ns", "rel")
	lc := &liveCluster{client: c}

	deleted, err := lc.DeleteRelease(context.Background(), "test-ns", "rel", DeleteOpts{})
	require.NoError(t, err)
	assert.Equal(t, 1, deleted)
	assert.Equal(t, map[string]string{"ours": "uid-ours"}, deletions(dyn))
	refs, err := loadInventory(context.Background(), c, "test-ns", "rel")
	require.NoError(t, err)
	assert.Equal(t, []ResourceRef{{APIVersion: "v1", Kind: "Namespace", Name: "team"}}, refs, "the kept namespace stays in the inventory")
}

func TestDeleteRelease_NamespacesWithOptIn(t *testing.T) {
	c, dyn := newReleaseTestClient(t)
	c.Namespace = "test-ns"
	seedInventory(t, c, "test-ns", "rel", []ResourceRef{{APIVersion: "v1", Kind: "Namespace", Name: "team"}})
	seedLive(t, dyn, gvrNamespace, "v1", "Namespace", "", "team", "uid-ns", "rel")
	lc := &liveCluster{client: c}

	_, err := lc.DeleteRelease(context.Background(), "test-ns", "rel", DeleteOpts{DeleteNamespaces: true})
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"team": "uid-ns"}, deletions(dyn))
}

func TestSplitPrunable(t *testing.T) {
	refs := []ResourceRef{
		{APIVersion: "v1", Kind: "ConfigMap", Name: "a"},
		{APIVersion: "v1", Kind: "Namespace", Name: "n"},
		{APIVersion: "apiextensions.k8s.io/v1beta1", Kind: "CustomResourceDefinition", Name: "c"},
	}
	prune, keep := splitPrunable(refs, false, false)
	assert.Equal(t, refs[:1], prune)
	assert.Equal(t, refs[1:], keep)
	prune, keep = splitPrunable(refs, true, true)
	assert.Equal(t, refs, prune)
	assert.Empty(t, keep)
}
