package k8s

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/cloudticon/ct/pkg/diag"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	coordinationv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
	fakecorev1 "k8s.io/client-go/kubernetes/typed/core/v1/fake"
	k8stesting "k8s.io/client-go/testing"
)

var leaseNow = time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

// lockedClient is a release test client with a Coordination API.
func lockedClient(t *testing.T) (*client, *fake.Clientset) {
	t.Helper()
	c, _ := newReleaseTestClient(t)
	c.Namespace = "test-ns"
	cs := fake.NewSimpleClientset(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "test-ns"}})
	c.Coordination = cs.CoordinationV1()
	c.now = func() time.Time { return leaseNow }
	c.holder = "me"
	return c, cs
}

func heldLease(holder string, renew time.Time) *coordinationv1.Lease {
	d := int32(leaseDuration / time.Second)
	r := metav1.NewMicroTime(renew)
	return &coordinationv1.Lease{
		ObjectMeta: metav1.ObjectMeta{Name: leaseName("rel"), Namespace: "test-ns"},
		Spec:       coordinationv1.LeaseSpec{HolderIdentity: &holder, LeaseDurationSeconds: &d, RenewTime: &r, AcquireTime: &r},
	}
}

func TestLease_HeldByAnotherFailsWithReleaseLocked(t *testing.T) {
	c, _ := lockedClient(t)
	_, err := c.Coordination.Leases("test-ns").Create(context.Background(), heldLease("ci-runner-7", leaseNow.Add(-30*time.Second)), metav1.CreateOptions{})
	require.NoError(t, err)

	err = c.applyRelease(context.Background(), "test-ns", "rel", []Resource{cm("a")}, ApplyOpts{})
	var list diag.List
	require.ErrorAs(t, err, &list)
	assert.Equal(t, diag.CodeReleaseLocked, list[0].Code)
	assert.Contains(t, list[0].Message, "ci-runner-7")
	assert.Contains(t, list[0].Message, "2026-12-20T12:01:30Z", "the message says when the lease expires")
}

func TestLease_ExpiredIsTakenOverAndReleased(t *testing.T) {
	c, _ := lockedClient(t)
	_, err := c.Coordination.Leases("test-ns").Create(context.Background(), heldLease("crashed", leaseNow.Add(-3*time.Minute)), metav1.CreateOptions{})
	require.NoError(t, err)

	require.NoError(t, c.applyRelease(context.Background(), "test-ns", "rel", []Resource{cm("a")}, ApplyOpts{}))
	_, err = c.Coordination.Leases("test-ns").Get(context.Background(), leaseName("rel"), metav1.GetOptions{})
	assert.True(t, apierrors.IsNotFound(err), "the lease is released after apply: %v", err)
}

func TestLease_ReleasedAfterFailedApply(t *testing.T) {
	c, _ := lockedClient(t)
	dyn := c.Dynamic.(interface {
		PrependReactor(verb, resource string, reaction k8stesting.ReactionFunc)
	})
	dyn.PrependReactor("patch", "*", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("apply boom")
	})
	require.Error(t, c.applyRelease(context.Background(), "test-ns", "rel", []Resource{cm("a")}, ApplyOpts{}))
	_, err := c.Coordination.Leases("test-ns").Get(context.Background(), leaseName("rel"), metav1.GetOptions{})
	assert.True(t, apierrors.IsNotFound(err))
}

func TestLease_FirstInstallWithoutNamespaceSkipsTheLease(t *testing.T) {
	c, _ := newReleaseTestClient(t)
	c.Namespace = "new-ns"
	cs := fake.NewSimpleClientset()
	cs.PrependReactor("create", "leases", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewNotFound(schema.GroupResource{Resource: "namespaces"}, "new-ns")
	})
	c.Coordination = cs.CoordinationV1()
	c.now = func() time.Time { return leaseNow }
	require.NoError(t, c.applyRelease(context.Background(), "new-ns", "rel", []Resource{cm("a")}, ApplyOpts{}))
}

func TestDeleteRelease_TakesTheLease(t *testing.T) {
	c, _ := lockedClient(t)
	_, err := c.Coordination.Leases("test-ns").Create(context.Background(), heldLease("other", leaseNow), metav1.CreateOptions{})
	require.NoError(t, err)
	_, err = (&liveCluster{client: c}).DeleteRelease(context.Background(), "test-ns", "rel", DeleteOpts{})
	var list diag.List
	require.ErrorAs(t, err, &list)
	assert.Equal(t, diag.CodeReleaseLocked, list[0].Code)
}

func TestInventory_UpdateCarriesResourceVersionAndConflictFails(t *testing.T) {
	c, _ := newReleaseTestClient(t)
	c.Namespace = "test-ns"
	seedInventory(t, c, "test-ns", "rel", []ResourceRef{{APIVersion: "v1", Kind: "ConfigMap", Namespace: "test-ns", Name: "a"}})
	inv, err := loadInventoryState(context.Background(), c, "test-ns", "rel")
	require.NoError(t, err)
	require.True(t, inv.Exists)

	var sentRV []string
	c.CoreV1.(*fakecorev1.FakeCoreV1).PrependReactor("update", "configmaps", func(action k8stesting.Action) (bool, runtime.Object, error) {
		obj := action.(k8stesting.UpdateAction).GetObject().(*corev1.ConfigMap)
		sentRV = append(sentRV, obj.ResourceVersion)
		if obj.ResourceVersion != "41" {
			return true, nil, apierrors.NewConflict(schema.GroupResource{Resource: "configmaps"}, obj.Name, errors.New("the object has been modified"))
		}
		return false, nil, nil
	})

	inv.ResourceVersion = "41"
	require.NoError(t, saveInventoryState(context.Background(), c, "test-ns", "rel", inv))
	inv.ResourceVersion = "40" // someone else wrote the inventory since it was read
	err = saveInventoryState(context.Background(), c, "test-ns", "rel", inv)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "changed while")
	assert.Equal(t, []string{"41", "40"}, sentRV)
}

func TestApplyRelease_InventoryRecordsUIDs(t *testing.T) {
	c, dyn := newReleaseTestClient(t)
	c.Namespace = "test-ns"
	dyn.PrependReactor("patch", "configmaps", func(action k8stesting.Action) (bool, runtime.Object, error) {
		obj := &unstructured.Unstructured{Object: map[string]interface{}{"apiVersion": "v1", "kind": "ConfigMap"}}
		obj.SetName(action.(k8stesting.PatchAction).GetName())
		obj.SetNamespace("test-ns")
		obj.SetUID(types.UID("uid-" + obj.GetName()))
		return true, obj, nil
	})
	require.NoError(t, c.applyRelease(context.Background(), "test-ns", "rel", []Resource{cm("a")}, ApplyOpts{}))
	refs, err := loadInventory(context.Background(), c, "test-ns", "rel")
	require.NoError(t, err)
	assert.Equal(t, []ResourceRef{{APIVersion: "v1", Kind: "ConfigMap", Namespace: "test-ns", Name: "a", UID: "uid-a"}}, refs)
}
