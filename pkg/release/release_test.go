package release_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/cloudticon/ct/pkg/diag"
	"github.com/cloudticon/ct/pkg/release"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func write(t *testing.T, dir, name, body string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
	require.NoError(t, os.WriteFile(p, []byte(body), 0o644))
	return p
}

const pagi = `apiVersion: ct.cloudticon.com/v1alpha1
kind: Release
metadata:
  name: pagi
  namespace: pagi
spec:
  package: ../../vendor/github.com/pagi-mobile/api/deploy
  values: [values.yaml, values-krs.yaml]
`

func TestLoad_File(t *testing.T) {
	root := t.TempDir()
	path := write(t, root, "releases/krs/pagi.yaml", pagi)
	rels, err := release.Load(path)
	require.NoError(t, err)
	require.Len(t, rels, 1)
	r := rels[0]
	assert.Equal(t, "pagi", r.Metadata.Name)
	assert.Equal(t, "pagi", r.Metadata.Namespace)
	assert.Equal(t, path, r.File)
	assert.Equal(t, filepath.Join(root, "vendor/github.com/pagi-mobile/api/deploy"), r.PackageDir())
}

func TestValuesFiles_NextToReleaseThenPackage(t *testing.T) {
	root := t.TempDir()
	path := write(t, root, "releases/krs/pagi.yaml", pagi)
	write(t, root, "releases/krs/values-krs.yaml", "a: 1")
	write(t, root, "vendor/github.com/pagi-mobile/api/deploy/values.yaml", "a: 0")
	write(t, root, "vendor/github.com/pagi-mobile/api/deploy/values-krs.yaml", "a: 2")
	rels, err := release.Load(path)
	require.NoError(t, err)
	assert.Equal(t, []string{
		filepath.Join(root, "vendor/github.com/pagi-mobile/api/deploy/values.yaml"),
		filepath.Join(root, "releases/krs/values-krs.yaml"),
	}, rels[0].ValuesFiles())
}

func TestLoad_DirWalksSortedAndSkipsOtherYAML(t *testing.T) {
	root := t.TempDir()
	write(t, root, "krs/web.yaml", `apiVersion: ct.cloudticon.com/v1alpha1
kind: Release
metadata: {name: web}
spec: {package: ../pkg}
`)
	write(t, root, "krs/pagi.yaml", pagi)
	write(t, root, "krs/values-krs.yaml", "replicas: 2\n")
	write(t, root, "a/notes.yml", "kind: Something\n")
	rels, err := release.Load(root)
	require.NoError(t, err)
	require.Len(t, rels, 2)
	assert.Equal(t, "pagi", rels[0].Metadata.Name)
	assert.Equal(t, "web", rels[1].Metadata.Name)
	assert.Empty(t, rels[1].Metadata.Namespace)
}

func TestLoad_Invalid(t *testing.T) {
	cases := map[string]struct{ body, msg string }{
		"api version":     {`apiVersion: v1` + "\nkind: Release\nmetadata: {name: a}\nspec: {package: p}\n", "apiVersion"},
		"other kind":      {`apiVersion: ct.cloudticon.com/v1alpha1` + "\nkind: ConfigMap\nmetadata: {name: a}\nspec: {package: p}\n", "kind"},
		"bad name":        {`apiVersion: ct.cloudticon.com/v1alpha1` + "\nkind: Release\nmetadata: {name: Bad_Name}\nspec: {package: p}\n", "metadata.name"},
		"bad namespace":   {`apiVersion: ct.cloudticon.com/v1alpha1` + "\nkind: Release\nmetadata: {name: a, namespace: NS!}\nspec: {package: p}\n", "metadata.namespace"},
		"no package":      {`apiVersion: ct.cloudticon.com/v1alpha1` + "\nkind: Release\nmetadata: {name: a}\nspec: {}\n", "spec.package"},
		"unknown field":   {`apiVersion: ct.cloudticon.com/v1alpha1` + "\nkind: Release\nmetadata: {name: a}\nspec: {package: p, valuez: []}\n", "valuez"},
		"not yaml":        {"{{{", "parse"},
		"duplicate names": {pagi + "---\n" + pagi, "twice"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			path := write(t, t.TempDir(), "r.yaml", tc.body)
			_, err := release.Load(path)
			var list diag.List
			require.ErrorAs(t, err, &list)
			assert.Equal(t, diag.CodeInvalidRelease, list[0].Code)
			assert.Equal(t, path, list[0].File)
			assert.Contains(t, list[0].Message, tc.msg)
		})
	}
}

func TestLoad_AllowSecretData(t *testing.T) {
	path := write(t, t.TempDir(), "r.yaml", `apiVersion: ct.cloudticon.com/v1alpha1
kind: Release
metadata: {name: a}
spec: {package: p, allowSecretData: true}
`)
	rels, err := release.Load(path)
	require.NoError(t, err)
	assert.True(t, rels[0].Spec.AllowSecretData)
}
