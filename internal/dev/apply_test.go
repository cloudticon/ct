package dev

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/cloudticon/ct/pkg/diag"
	"github.com/cloudticon/ct/pkg/k8s"
	"github.com/cloudticon/ct/pkg/k8s/k8stest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation/field"
)

// runAgainst runs ct dev on a project with webDeploymentCT against fake.
func runAgainst(t *testing.T, fake *k8stest.Fake) error {
	t.Helper()
	silenceDevLog(t)
	t.Setenv("HOME", t.TempDir())
	dir := writeDevProject(t, `config({ namespace: "dev" })
`)
	useFakeCluster(t, fake)
	return Run(context.Background(), RunOpts{Dir: dir, Stdin: strings.NewReader(""), Stdout: &bytes.Buffer{}, Stderr: &bytes.Buffer{}})
}

func TestRun_RejectedObjectPointsAtRegistration(t *testing.T) {
	tests := []struct {
		name     string
		err      error
		code     string
		path     string
		hintPart string
	}{
		{
			name: "invalid field",
			err: apierrors.NewInvalid(schema.GroupKind{Group: "apps", Kind: "Deployment"}, "web", field.ErrorList{
				field.Invalid(field.NewPath("spec", "selector"), "{app: web2}", "field is immutable"),
			}),
			code:     diag.CodeInvalidValue,
			path:     "spec.selector",
			hintPart: "can't change on an existing object",
		},
		{
			name:     "unknown kind",
			err:      &k8s.UnknownKindError{APIVersion: "apps/v1", Kind: "Deployment"},
			code:     diag.CodeUnknownKind,
			hintPart: "install the CRD",
		},
		{
			name:     "not owned",
			err:      &k8s.NotOwnedError{Owner: "shop"},
			code:     diag.CodeNotOwned,
			hintPart: "--name",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fake := k8stest.NewFake()
			fake.Reject("Deployment", "web", tt.err)

			err := runAgainst(t, fake)

			list, ok := err.(diag.List)
			require.True(t, ok, "the diagnostics are returned as they are, got %v", err)
			require.Len(t, list, 1)
			assert.Equal(t, tt.code, list[0].Code)
			assert.Equal(t, `Deployment "web" (namespace "dev")`, list[0].Resource)
			assert.Equal(t, "main.ct:2:20", list[0].Location(), "points at the registration in main.ct")
			assert.Equal(t, tt.path, list[0].Path)
			assert.Contains(t, list[0].Hint, tt.hintPart)
		})
	}
}

func TestRun_ApplyErrorWithoutAnObjectStaysProse(t *testing.T) {
	boom := errors.New("boom")
	fake := k8stest.NewFake()
	fake.ApplyHook = func(string, string, []k8s.Resource) error { return boom }

	err := runAgainst(t, fake)

	require.ErrorIs(t, err, boom)
	assert.EqualError(t, err, "applying resources: boom")
}
