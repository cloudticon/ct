package k8s

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	k8stesting "k8s.io/client-go/testing"
)

func TestOrderForDelete_SafetyOrder(t *testing.T) {
	input := []ResourceRef{
		{APIVersion: "v1", Kind: "Namespace", Name: "prod"},
		{APIVersion: "v1", Kind: "ConfigMap", Namespace: "prod", Name: "ct-inventory-prod"},
		{APIVersion: "apps/v1", Kind: "Deployment", Namespace: "prod", Name: "web"},
		{APIVersion: "rbac.authorization.k8s.io/v1", Kind: "ClusterRole", Name: "web-role"},
	}

	ordered := orderForDelete(input)
	assert.Equal(t, []ResourceRef{
		{APIVersion: "apps/v1", Kind: "Deployment", Namespace: "prod", Name: "web"},
		{APIVersion: "rbac.authorization.k8s.io/v1", Kind: "ClusterRole", Name: "web-role"},
		{APIVersion: "v1", Kind: "Namespace", Name: "prod"},
		{APIVersion: "v1", Kind: "ConfigMap", Namespace: "prod", Name: "ct-inventory-prod"},
	}, ordered)
}

func TestOrderForDelete_ReversesInstallOrderWithCustomResourcesFirst(t *testing.T) {
	ref := func(apiVersion, kind, name string) ResourceRef {
		return ResourceRef{APIVersion: apiVersion, Kind: kind, Name: name, Namespace: "team"}
	}
	input := []ResourceRef{
		{APIVersion: "v1", Kind: "Namespace", Name: "team"},
		ref("v1", "ConfigMap", "cfg"),
		{APIVersion: "apiextensions.k8s.io/v1", Kind: "CustomResourceDefinition", Name: "widgets.example.com"},
		ref("v1", "Service", "web"),
		ref("apps/v1", "Deployment", "web"),
		ref("example.com/v1", "Widget", "w1"),
		ref("v1", "ConfigMap", "ct-inventory-e2e"),
	}

	var kinds []string
	for _, r := range orderForDelete(input) {
		kinds = append(kinds, r.Kind+"/"+r.Name)
	}
	assert.Equal(t, []string{
		"Widget/w1", "Deployment/web", "Service/web", "CustomResourceDefinition/widgets.example.com",
		"ConfigMap/cfg", "Namespace/team", "ConfigMap/ct-inventory-e2e",
	}, kinds)
}

func TestDelete_ContinuesOnNotFound(t *testing.T) {
	c, dynClient := newTestClient(t, []*metav1.APIResourceList{
		{
			GroupVersion: "v1",
			APIResources: []metav1.APIResource{
				{Name: "configmaps", Kind: "ConfigMap", Namespaced: true},
			},
		},
	})
	seedLive(t, dynClient, gvrConfigMap, "v1", "ConfigMap", "default", "existing", "uid-e", "rel")

	deleted, err := c.del(context.Background(), []ResourceRef{
		{APIVersion: "v1", Kind: "ConfigMap", Namespace: "default", Name: "missing"},
		{APIVersion: "v1", Kind: "ConfigMap", Namespace: "default", Name: "existing"},
	}, "rel", "")
	require.NoError(t, err)
	assert.Equal(t, 1, deleted)
	assert.Equal(t, map[string]string{"existing": "uid-e"}, deletions(dynClient))
}

func TestDelete_UsesClusterScopedClient(t *testing.T) {
	c, dynClient := newTestClient(t, []*metav1.APIResourceList{
		{
			GroupVersion: "v1",
			APIResources: []metav1.APIResource{
				{Name: "namespaces", Kind: "Namespace", Namespaced: false},
			},
		},
	})
	seedLive(t, dynClient, gvrNamespace, "v1", "Namespace", "", "prod", "uid-p", "rel")

	_, err := c.del(context.Background(), []ResourceRef{
		{APIVersion: "v1", Kind: "Namespace", Name: "prod"},
	}, "rel", "")
	require.NoError(t, err)

	var verbs []string
	for _, a := range dynClient.Actions() {
		verbs = append(verbs, a.GetVerb())
		assert.Equal(t, "", a.GetNamespace())
	}
	assert.Equal(t, []string{"get", "delete"}, verbs)
}

func TestDelete_ReturnsJoinedErrors(t *testing.T) {
	c, dynClient := newTestClient(t, []*metav1.APIResourceList{
		{
			GroupVersion: "v1",
			APIResources: []metav1.APIResource{
				{Name: "configmaps", Kind: "ConfigMap", Namespaced: true},
			},
		},
	})
	seedLive(t, dynClient, gvrConfigMap, "v1", "ConfigMap", "default", "cfg1", "u1", "rel")
	seedLive(t, dynClient, gvrConfigMap, "v1", "ConfigMap", "default", "cfg2", "u2", "rel")
	dynClient.PrependReactor("delete", "*", func(action k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("boom")
	})

	_, err := c.del(context.Background(), []ResourceRef{
		{APIVersion: "v1", Kind: "ConfigMap", Namespace: "default", Name: "cfg1"},
		{APIVersion: "v1", Kind: "ConfigMap", Namespace: "default", Name: "cfg2"},
	}, "rel", "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "deleting resources")
	assert.Contains(t, err.Error(), "boom")
}
