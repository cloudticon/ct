package applyerr

import (
	"errors"
	"fmt"
	"testing"

	"github.com/cloudticon/ct/pkg/diag"
	"github.com/cloudticon/ct/pkg/k8s"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

func TestMap_MissingNamespaceGetsHint(t *testing.T) {
	notFound := apierrors.NewNotFound(schema.GroupResource{Resource: "namespaces"}, "ghost")

	err := Map(fmt.Errorf("applying resources: %w", notFound), nil)

	var list diag.List
	require.ErrorAs(t, err, &list)
	assert.Equal(t, "namespace-not-found", list[0].Code)
	assert.Contains(t, list[0].Hint, "--create-namespace")
}

func TestMissingNamespace(t *testing.T) {
	name, ok := MissingNamespace(&k8s.ObjectError{Object: k8s.Resource{}, Err: apierrors.NewNotFound(schema.GroupResource{Resource: "namespaces"}, "ghost")})
	assert.True(t, ok)
	assert.Equal(t, "ghost", name)

	_, ok = MissingNamespace(apierrors.NewNotFound(schema.GroupResource{Resource: "configmaps"}, "ghost"))
	assert.False(t, ok)
}

func TestMap_OtherErrorsPassThrough(t *testing.T) {
	err := Map(errors.New("boom"), nil)
	assert.EqualError(t, err, "apply failed: boom")
}

func TestMap_NotOwnedAndFieldConflict(t *testing.T) {
	obj := k8s.Resource{"apiVersion": "v1", "kind": "ConfigMap", "metadata": map[string]interface{}{"name": "cfg", "namespace": "prod"}}

	err := Map(&k8s.ObjectError{Object: obj, Err: &k8s.NotOwnedError{Owner: "other"}}, nil)
	var list diag.List
	require.ErrorAs(t, err, &list)
	assert.Equal(t, diag.CodeNotOwned, list[0].Code)
	assert.Contains(t, list[0].Message, `"other"`)
	assert.Contains(t, list[0].Hint, "--adopt")

	err = Map(&k8s.ObjectError{Object: obj, Err: &k8s.FieldConflictError{Managers: []string{"kubectl-edit"}, Fields: []string{".data.a"}, Message: "conflict"}}, nil)
	require.ErrorAs(t, err, &list)
	assert.Equal(t, diag.CodeFieldConflict, list[0].Code)
	assert.Contains(t, list[0].Message, "kubectl-edit")
	assert.Contains(t, list[0].Path, ".data.a")
	assert.Contains(t, list[0].Hint, "--force-conflicts")
}
