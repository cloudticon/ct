package lock_test

import (
	"testing"

	"github.com/cloudticon/ct/pkg/diag"
	"github.com/cloudticon/ct/pkg/lock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSelect(t *testing.T) {
	sel, err := lock.Select([]string{
		"https://github.com/o/k8s@v1.9.0",
		"https://github.com/o/k8s@v1.10.0",
		"https://github.com/o/crds/gateway-api@v1.2.1",
		"https://github.com/o/lib@main",
	})
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"github.com/o/k8s": "v1.10.0"}, sel)
}

func TestSelect_SameVersionTwiceIsNoSelection(t *testing.T) {
	sel, err := lock.Select([]string{"https://github.com/o/lib@main", "https://github.com/o/lib@main"})
	require.NoError(t, err)
	assert.Empty(t, sel)
}

func TestSelect_DirectoryPackagesAreSeparateModules(t *testing.T) {
	sel, err := lock.Select([]string{
		"https://github.com/o/crds/gateway-api@v1.2.1",
		"https://github.com/o/crds/gateway-api@v1.3.0",
		"https://github.com/o/crds/cert-manager@v1.0.0",
	})
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"github.com/o/crds/gateway-api": "v1.3.0"}, sel)
}

func TestSelect_BranchAndTag(t *testing.T) {
	_, err := lock.Select([]string{"https://github.com/o/k8s@master", "https://github.com/o/k8s@v1.0.0"})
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
