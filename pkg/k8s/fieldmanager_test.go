package k8s

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"
)

func patches(dyn *dynamicfake.FakeDynamicClient, resource string) []k8stesting.PatchActionImpl {
	var out []k8stesting.PatchActionImpl
	for _, a := range dyn.Actions() {
		if p, ok := a.(k8stesting.PatchActionImpl); ok && p.GetResource().Resource == resource {
			out = append(out, p)
		}
	}
	return out
}

func forced(p k8stesting.PatchActionImpl) bool {
	return p.PatchOptions.Force != nil && *p.PatchOptions.Force
}

// conflictUnlessForced makes unforced apply patches of configmaps fail with a
// field manager conflict naming manager.
func conflictUnlessForced(dyn *dynamicfake.FakeDynamicClient, manager string) {
	dyn.PrependReactor("patch", "configmaps", func(action k8stesting.Action) (bool, runtime.Object, error) {
		p := action.(k8stesting.PatchActionImpl)
		if forced(p) {
			obj := &unstructured.Unstructured{}
			_ = json.Unmarshal(p.Patch, &obj.Object)
			return true, obj, nil
		}
		return true, nil, apierrors.NewApplyConflict([]metav1.StatusCause{{
			Type:    metav1.CauseTypeFieldManagerConflict,
			Message: `conflict with "` + manager + `" using v1`,
			Field:   ".data.a",
		}}, `Apply failed with 1 conflict: conflict with "`+manager+`" using v1: .data.a`)
	})
}

func TestApply_ReleaseFieldManagerWithoutForce(t *testing.T) {
	c, dyn := newReleaseTestClient(t)
	c.Namespace = "test-ns"
	require.NoError(t, c.applyRelease(context.Background(), "test-ns", "rel", []Resource{cm("a")}, ApplyOpts{}))
	ps := patches(dyn, "configmaps")
	require.Len(t, ps, 1)
	assert.Equal(t, "ct-rel", ps[0].PatchOptions.FieldManager)
	assert.False(t, forced(ps[0]))
	assert.Equal(t, "ct-rel", FieldManager("rel"))
}

func TestApply_LegacyConflictIsTakenOver(t *testing.T) {
	c, dyn := newReleaseTestClient(t)
	c.Namespace = "test-ns"
	conflictUnlessForced(dyn, "ct")
	require.NoError(t, c.applyRelease(context.Background(), "test-ns", "rel", []Resource{cm("a")}, ApplyOpts{}))
	ps := patches(dyn, "configmaps")
	require.Len(t, ps, 2)
	assert.False(t, forced(ps[0]))
	assert.True(t, forced(ps[1]), "fields of the pre-release field manager \"ct\" are ct's own")
}

func TestApply_ForeignConflictNeedsForceConflicts(t *testing.T) {
	c, dyn := newReleaseTestClient(t)
	c.Namespace = "test-ns"
	conflictUnlessForced(dyn, "kubectl-edit")
	err := c.applyRelease(context.Background(), "test-ns", "rel", []Resource{cm("a")}, ApplyOpts{})
	var conflict *FieldConflictError
	require.True(t, errors.As(err, &conflict), "%v", err)
	assert.Equal(t, []string{"kubectl-edit"}, conflict.Managers)
	assert.Equal(t, []string{".data.a"}, conflict.Fields)
	var objErr *ObjectError
	require.True(t, errors.As(err, &objErr))

	require.NoError(t, c.applyRelease(context.Background(), "test-ns", "rel", []Resource{cm("a")}, ApplyOpts{ForceConflicts: true}))
	ps := patches(dyn, "configmaps")
	assert.True(t, forced(ps[len(ps)-1]))
}

func TestApply_RefusesObjectsItDoesNotOwn(t *testing.T) {
	c, dyn := newReleaseTestClient(t)
	c.Namespace = "test-ns"
	seedLive(t, dyn, gvrConfigMap, "v1", "ConfigMap", "test-ns", "hand", "u1", "")
	seedLive(t, dyn, gvrConfigMap, "v1", "ConfigMap", "test-ns", "other", "u2", "other-release")

	for name, owner := range map[string]string{"hand": "", "other": "other-release"} {
		err := c.applyRelease(context.Background(), "test-ns", "rel", []Resource{cm(name)}, ApplyOpts{})
		var notOwned *NotOwnedError
		require.True(t, errors.As(err, &notOwned), "%s: %v", name, err)
		assert.Equal(t, owner, notOwned.Owner)
	}
	assert.Empty(t, patches(dyn, "configmaps"))

	require.NoError(t, c.applyRelease(context.Background(), "test-ns", "rel", []Resource{cm("hand")}, ApplyOpts{Adopt: true}))
	assert.Len(t, patches(dyn, "configmaps"), 1)
}

func TestApply_TakesItsNamespaceCreatedByCreateNamespace(t *testing.T) {
	c, dyn := newReleaseTestClient(t)
	c.Namespace = "test-ns"
	obj := &unstructured.Unstructured{Object: map[string]interface{}{"apiVersion": "v1", "kind": "Namespace"}}
	obj.SetName("team")
	obj.SetLabels(map[string]string{managedByLabelKey: managedByLabelVal})
	require.NoError(t, dyn.Tracker().Create(gvrNamespace, obj, ""))

	ns := Resource{"apiVersion": "v1", "kind": "Namespace", "metadata": map[string]interface{}{"name": "team"}}
	require.NoError(t, c.applyRelease(context.Background(), "test-ns", "rel", []Resource{ns}, ApplyOpts{}))
}

func TestPlanRelease_ReportsNotOwned(t *testing.T) {
	c, dyn := newReleaseTestClient(t)
	c.Namespace = "test-ns"
	seedLive(t, dyn, gvrConfigMap, "v1", "ConfigMap", "test-ns", "hand", "u1", "")
	_, err := c.planRelease(context.Background(), "test-ns", "rel", []Resource{cm("hand")}, PlanOpts{})
	var notOwned *NotOwnedError
	require.True(t, errors.As(err, &notOwned), "%v", err)

	_, err = c.planRelease(context.Background(), "test-ns", "rel", []Resource{cm("hand")}, PlanOpts{ApplyOpts: ApplyOpts{Adopt: true}})
	require.NoError(t, err)
}

func TestInjectReleaseLabels_InstanceWins(t *testing.T) {
	out := InjectReleaseLabels([]Resource{{"metadata": map[string]interface{}{"labels": map[string]interface{}{
		instanceLabelKey: "spoofed", managedByLabelKey: "helm",
	}}}}, "rel")
	labels := out[0]["metadata"].(map[string]interface{})["labels"].(map[string]interface{})
	assert.Equal(t, "rel", labels[instanceLabelKey])
	assert.Equal(t, "helm", labels[managedByLabelKey])
}
