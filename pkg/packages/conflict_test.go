package packages_test

import (
	"slices"
	"testing"

	"github.com/cloudticon/ct/pkg/diag"
	"github.com/cloudticon/ct/pkg/packages"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestConflicts(t *testing.T) {
	got := packages.Conflicts([]packages.Request{
		{URL: "https://github.com/o/k8s@v1.35.0", Dir: "/c/a", Importer: "main package"},
		{URL: "https://github.com/o/k8s@v1.33.2", Dir: "/c/b", Importer: "github.com/o/factories@v1.0.0"},
		{URL: "https://github.com/o/lib@v1", Dir: "/c/l", Importer: "main package"},
		{URL: "https://github.com/o/lib@v1", Dir: "/c/l", Importer: "github.com/o/factories@v1.0.0"},
	})
	require.Len(t, got, 1)
	assert.Equal(t, diag.CodeVersionConflict, got[0].Code)
	assert.Equal(t, "package github.com/o/k8s is imported at 2 versions: v1.33.2 (by github.com/o/factories@v1.0.0), v1.35.0 (by main package)", got[0].Message)
	assert.Equal(t, "run `ct lock` to select one version for the whole project, or import the same version everywhere", got[0].Hint)
}

func TestConflicts_SameDirIsNoConflict(t *testing.T) { // what ct.lock selection produces
	assert.Empty(t, packages.Conflicts([]packages.Request{
		{URL: "https://github.com/o/k8s@v1.33.2", Dir: "/c/x"},
		{URL: "https://github.com/o/k8s@v1.35.0", Dir: "/c/x"},
	}))
}

func TestConflicts_SemverOrderThenBranchesAndFirstImporter(t *testing.T) {
	got := packages.Conflicts([]packages.Request{
		{URL: "https://github.com/o/k8s@master", Dir: "/c/m", Importer: "main package"},
		{URL: "https://github.com/o/k8s@v1.10.0", Dir: "/c/10", Importer: "github.com/o/z@v1"},
		{URL: "https://github.com/o/k8s@v1.10.0", Dir: "/c/10", Importer: "github.com/o/a@v1"},
		{URL: "https://github.com/o/k8s@v1.9.0", Dir: "/c/9", Importer: "main package"},
		{URL: "https://github.com/o/k8s@develop", Dir: "/c/d", Importer: "main package"},
	})
	require.Len(t, got, 1)
	assert.Equal(t, "package github.com/o/k8s is imported at 4 versions: v1.9.0 (by main package), v1.10.0 (by github.com/o/a@v1), develop (by main package), master (by main package)", got[0].Message)
}

func TestConflicts_SortedByModuleAndDirPackages(t *testing.T) {
	got := packages.Conflicts([]packages.Request{
		{URL: "https://github.com/o/z@v1", Dir: "/z1", Importer: "main package"},
		{URL: "https://github.com/o/z@v2", Dir: "/z2", Importer: "main package"},
		{URL: "https://github.com/o/crds/gateway-api@v1.2.1", Dir: "/g1", Importer: "main package"},
		{URL: "https://github.com/o/crds/gateway-api@v1.3.0", Dir: "/g2", Importer: "main package"},
		// Another directory of the same repository is another package.
		{URL: "https://github.com/o/crds/istio@v1.0.0", Dir: "/i1", Importer: "main package"},
	})
	require.Len(t, got, 2)
	assert.Contains(t, got[0].Message, "package github.com/o/crds/gateway-api ")
	assert.Contains(t, got[1].Message, "package github.com/o/z ")
}

func TestCompareURLs(t *testing.T) {
	urls := []string{
		"https://github.com/o/lib@master",
		"https://github.com/o/lib@v1.10.0",
		"https://github.com/o/lib@v1.0.0",
		"not a url",
		"https://github.com/o/lib@v1",
		"https://github.com/o/lib@v1.9.0",
	}
	slices.SortFunc(urls, packages.CompareURLs)
	assert.Equal(t, []string{
		"https://github.com/o/lib@v1",
		"https://github.com/o/lib@v1.0.0",
		"https://github.com/o/lib@v1.9.0",
		"https://github.com/o/lib@v1.10.0",
		"https://github.com/o/lib@master",
		"not a url",
	}, urls)
}
