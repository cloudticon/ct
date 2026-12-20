package k8s

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
)

func TestDeleteRelease_KeepsInventoryForKeptObjectsThenFinishes(t *testing.T) {
	c, dyn := newReleaseTestClient(t)
	c.Namespace = "test-ns"
	seedInventory(t, c, "test-ns", "rel", []ResourceRef{
		{APIVersion: "v1", Kind: "ConfigMap", Namespace: "test-ns", Name: "ours"},
		{APIVersion: "v1", Kind: "Namespace", Name: "team"},
	})
	seedLive(t, dyn, gvrConfigMap, "v1", "ConfigMap", "test-ns", "ours", "uid-ours", "rel")
	seedLive(t, dyn, gvrNamespace, "v1", "Namespace", "", "team", "uid-ns", "rel")
	lc := &liveCluster{client: c}

	_, err := lc.DeleteRelease(context.Background(), "test-ns", "rel", DeleteOpts{})
	require.NoError(t, err)
	refs, err := loadInventory(context.Background(), c, "test-ns", "rel")
	require.NoError(t, err)
	assert.Equal(t, []ResourceRef{{APIVersion: "v1", Kind: "Namespace", Name: "team"}}, refs, "the kept namespace stays tracked")

	_, err = lc.DeleteRelease(context.Background(), "test-ns", "rel", DeleteOpts{DeleteNamespaces: true})
	require.NoError(t, err)
	assert.Equal(t, "uid-ns", deletions(dyn)["team"])
	_, err = c.CoreV1.ConfigMaps("test-ns").Get(context.Background(), inventoryConfigMapName("rel"), metav1.GetOptions{})
	assert.Error(t, err, "nothing is kept any more, so the inventory goes")
}

func TestDelete_LeavesObjectRecreatedWithTheLabel(t *testing.T) {
	c, dyn := newReleaseTestClient(t)
	c.Namespace = "test-ns"
	seedLive(t, dyn, gvrConfigMap, "v1", "ConfigMap", "test-ns", "ours", "uid-new", "rel")
	_, err := c.del(context.Background(), []ResourceRef{
		{APIVersion: "v1", Kind: "ConfigMap", Namespace: "test-ns", Name: "ours", UID: "uid-old"},
	}, "rel", "")
	require.NoError(t, err)
	assert.Empty(t, deletions(dyn), "a different UID than the one ct applied means someone re-created it")
}

func TestOwnership_ReleaseNamespaceSeparatesSameNamedReleases(t *testing.T) {
	c, dyn := newReleaseTestClient(t)
	c.Namespace = "prod"
	obj := &unstructured.Unstructured{Object: map[string]interface{}{"apiVersion": "v1", "kind": "Namespace"}}
	obj.SetName("shared")
	obj.SetUID(types.UID("uid-shared"))
	obj.SetLabels(map[string]string{instanceLabelKey: "app"})
	obj.SetAnnotations(map[string]string{releaseNamespaceAnnotation: "staging"})
	require.NoError(t, dyn.Tracker().Create(gvrNamespace, obj, ""))

	ns := Resource{"apiVersion": "v1", "kind": "Namespace", "metadata": map[string]interface{}{"name": "shared"}}
	err := c.applyRelease(context.Background(), "prod", "app", []Resource{ns}, ApplyOpts{})
	var notOwned *NotOwnedError
	require.ErrorAs(t, err, &notOwned, "release app in prod must not take over release app in staging")

	_, err = c.del(context.Background(), []ResourceRef{{APIVersion: "v1", Kind: "Namespace", Name: "shared"}}, "app", "prod")
	require.NoError(t, err)
	assert.Empty(t, deletions(dyn))
}

func TestApply_AnnotatesReleaseNamespace(t *testing.T) {
	c, dyn := newReleaseTestClient(t)
	c.Namespace = "test-ns"
	require.NoError(t, c.applyRelease(context.Background(), "test-ns", "rel", []Resource{cm("a")}, ApplyOpts{}))
	p := patches(dyn, "configmaps")[0]
	assert.Contains(t, string(p.Patch), `"`+releaseNamespaceAnnotation+`":"test-ns"`)
}

func TestApply_ReleasesLegacyFieldManagerFields(t *testing.T) {
	c, dyn := newReleaseTestClient(t)
	c.Namespace = "test-ns"
	live := &unstructured.Unstructured{Object: map[string]interface{}{"apiVersion": "v1", "kind": "ConfigMap"}}
	live.SetName("a")
	live.SetNamespace("test-ns")
	live.SetLabels(map[string]string{instanceLabelKey: "rel"})
	live.SetManagedFields([]metav1.ManagedFieldsEntry{{Manager: "ct", Operation: metav1.ManagedFieldsOperationApply, APIVersion: "v1"}})
	require.NoError(t, dyn.Tracker().Create(gvrConfigMap, live, "test-ns"))

	require.NoError(t, c.applyRelease(context.Background(), "test-ns", "rel", []Resource{cm("a")}, ApplyOpts{}))
	ps := patches(dyn, "configmaps")
	require.Len(t, ps, 2)
	assert.Equal(t, "ct-rel", ps[0].PatchOptions.FieldManager)
	assert.Equal(t, "ct", ps[1].PatchOptions.FieldManager, "an empty apply as the old manager releases its fields")
	assert.JSONEq(t, `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"a","namespace":"test-ns"}}`, string(ps[1].Patch))

	require.NoError(t, c.applyRelease(context.Background(), "test-ns", "rel", []Resource{cm("b")}, ApplyOpts{}))
	for _, p := range patches(dyn, "configmaps")[2:] {
		assert.NotEqual(t, "ct", p.PatchOptions.FieldManager, "objects without a legacy entry get no release patch")
	}
}
