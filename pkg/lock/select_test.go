package lock_test

import (
	"testing"

	"github.com/cloudticon/ct/pkg/diag"
	"github.com/cloudticon/ct/pkg/lock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// urls makes requests of unknown importers.
func urls(us ...string) []lock.Request {
	out := make([]lock.Request, len(us))
	for i, u := range us {
		out[i] = lock.Request{URL: u}
	}
	return out
}

func conflictOf(t *testing.T, err error) diag.Diagnostic {
	t.Helper()
	var list diag.List
	require.ErrorAs(t, err, &list)
	require.Len(t, list, 1)
	require.Equal(t, diag.CodeVersionConflict, list[0].Code)
	return list[0]
}

func TestSelect(t *testing.T) {
	sel, err := lock.Select(urls(
		"https://github.com/o/k8s@v1.9.0",
		"https://github.com/o/k8s@v1.10.0",
		"https://github.com/o/crds/gateway-api@v1.2.1",
		"https://github.com/o/lib@main",
	))
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"github.com/o/k8s": "v1.10.0"}, sel)
}

func TestSelect_SameVersionTwiceIsNoSelection(t *testing.T) {
	sel, err := lock.Select(urls("https://github.com/o/lib@main", "https://github.com/o/lib@main"))
	require.NoError(t, err)
	assert.Empty(t, sel)
}

func TestSelect_DirectoryPackagesAreSeparateModules(t *testing.T) {
	sel, err := lock.Select(urls(
		"https://github.com/o/crds/gateway-api@v1.2.1",
		"https://github.com/o/crds/gateway-api@v1.3.0",
		"https://github.com/o/crds/cert-manager@v1.0.0",
	))
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"github.com/o/crds/gateway-api": "v1.3.0"}, sel)
}

func TestSelect_BranchAndTag(t *testing.T) {
	_, err := lock.Select(urls("https://github.com/o/k8s@master", "https://github.com/o/k8s@v1.0.0"))
	var list diag.List
	require.ErrorAs(t, err, &list)
	require.Len(t, list, 1)
	assert.Equal(t, diag.CodeVersionConflict, list[0].Code)
	assert.Equal(t, "use one version of github.com/o/k8s everywhere: a branch and a tag are not compared", list[0].Hint)
	assert.Contains(t, list[0].Message, "master")
	assert.Contains(t, list[0].Message, "v1.0.0")
}

func TestPackage_ResolvedURL(t *testing.T) {
	p := lock.Package{URL: "https://github.com/o/k8s@v1.33.2"}
	assert.Equal(t, "https://github.com/o/k8s@v1.33.2", p.ResolvedURL())
	p.Selected = "v1.35.0"
	assert.Equal(t, "https://github.com/o/k8s@v1.35.0", p.ResolvedURL())
	d := lock.Package{URL: "https://github.com/o/crds/gateway-api@v1.2.1", Selected: "v1.3.0"}
	assert.Equal(t, "https://github.com/o/crds/gateway-api@v1.3.0", d.ResolvedURL())
}

// The conflict names who asked for each version, as the render-time
// version-conflict does; with several importers, the lowest by name.
func TestSelect_ConflictNamesImporters(t *testing.T) {
	_, err := lock.Select([]lock.Request{
		{URL: "https://github.com/o/k8s@v1.0.0", Importer: "main package"},
		{URL: "https://github.com/o/k8s@master", Importer: "github.com/o/zeta@v1.0.0"},
		{URL: "https://github.com/o/k8s@master", Importer: "github.com/o/factories@v1.0.0"},
	})
	d := conflictOf(t, err)
	assert.Equal(t, "package github.com/o/k8s is imported at 2 versions that cannot be ordered: "+
		"master (by github.com/o/factories@v1.0.0), v1.0.0 (by main package)", d.Message)
}

// Requests accumulate across the rounds of ct lock: a version asked for
// only by a package version that is no longer selected says so.
func TestSelect_ConflictNamesEarlierRoundImporter(t *testing.T) {
	_, err := lock.Select([]lock.Request{
		{URL: "https://github.com/o/k8s@master", Importer: "github.com/o/x@v1.0.0", Earlier: true},
		{URL: "https://github.com/o/k8s@v1.0.0", Importer: "github.com/o/x@v2.0.0"},
		{URL: "https://github.com/o/k8s@v1.0.0", Importer: "github.com/o/a@v1.0.0", Earlier: true},
	})
	d := conflictOf(t, err)
	assert.Equal(t, "package github.com/o/k8s is imported at 2 versions that cannot be ordered: "+
		"master (by a package version that was not selected: github.com/o/x@v1.0.0), v1.0.0 (by github.com/o/x@v2.0.0)", d.Message)
}

// A version without the leading v is not semver: the hint says tags must
// start with v.
func TestSelect_VersionWithoutVHint(t *testing.T) {
	_, err := lock.Select(urls("https://github.com/o/crds/gw@1.2.1", "https://github.com/o/crds/gw@1.3.0"))
	d := conflictOf(t, err)
	assert.Contains(t, d.Hint, "tags must start with `v` (e.g. `v1.2.1`, not `1.2.1`)")
	assert.Contains(t, d.Hint, "prefixed tag of a directory package")

	_, err = lock.Select(urls("https://github.com/o/k8s@master", "https://github.com/o/k8s@v1.0.0"))
	assert.NotContains(t, conflictOf(t, err).Hint, "must start with `v`", "master does not look like a version")
}
