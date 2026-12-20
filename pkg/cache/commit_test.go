package cache_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/cloudticon/ct/pkg/cache"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const commitA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

type fakeFetch struct {
	calls   []string // "ref" or the commit asked for
	content string
}

func (f *fakeFetch) fetch(ref *cache.PackageRef, commit, dir string) (string, error) {
	if commit == "" {
		f.calls = append(f.calls, "ref:"+ref.Version)
		commit = commitA
	} else {
		f.calls = append(f.calls, commit)
	}
	if err := os.MkdirAll(filepath.Join(dir, ".git"), 0o755); err != nil {
		return "", err
	}
	return commit, os.WriteFile(filepath.Join(dir, "index.ts"), []byte(f.content), 0o644)
}

func TestFetch_StoresUnderCommit(t *testing.T) {
	ff := &fakeFetch{content: "v1"}
	c := &cache.Cache{Dir: t.TempDir(), Fetcher: ff.fetch}

	dir, commit, err := c.Fetch("https://github.com/o/r@main")
	require.NoError(t, err)
	assert.Equal(t, commitA, commit)
	assert.Equal(t, filepath.Join(c.Dir, "github.com", "o", "r@"+commitA), dir)
	assert.FileExists(t, filepath.Join(dir, "index.ts"))
	assert.NoDirExists(t, filepath.Join(dir, ".git"))
	assert.Equal(t, []string{"ref:main"}, ff.calls)
}

func TestResolveCommit(t *testing.T) {
	ff := &fakeFetch{content: "v1"}
	c := &cache.Cache{Dir: t.TempDir(), Fetcher: ff.fetch}

	_, err := c.ResolveCommit("https://github.com/o/r@main", commitA, false)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not in the cache")
	assert.Empty(t, ff.calls)

	dir, err := c.ResolveCommit("https://github.com/o/r@main", commitA, true)
	require.NoError(t, err)
	assert.FileExists(t, filepath.Join(dir, "index.ts"))
	again, err := c.ResolveCommit("https://github.com/o/r@main", commitA, true)
	require.NoError(t, err)
	assert.Equal(t, dir, again)
	assert.Equal(t, []string{commitA}, ff.calls, "second call is served from the cache")
}

func TestResolveCommit_RejectsBadCommit(t *testing.T) {
	c := &cache.Cache{Dir: t.TempDir(), Fetcher: func(*cache.PackageRef, string, string) (string, error) {
		return "", errors.New("must not fetch")
	}}
	_, err := c.ResolveCommit("https://github.com/o/r@main", "../../etc", true)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid commit")
}

func TestLookup(t *testing.T) {
	c := &cache.Cache{Dir: t.TempDir()}
	_, ok := c.Lookup("https://github.com/o/r@v1")
	assert.False(t, ok)
	pkg := filepath.Join(c.Dir, "github.com", "o", "r@v1")
	require.NoError(t, os.MkdirAll(pkg, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(pkg, "index.ts"), nil, 0o644))
	got, ok := c.Lookup("https://github.com/o/r@v1")
	assert.True(t, ok)
	assert.Equal(t, pkg, got)
}

func writeTestFile(t *testing.T, root, rel, content string) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
	require.NoError(t, os.WriteFile(p, []byte(content), 0o644))
}

func TestFetch_DirPackageInstallsOnlyItsDirectory(t *testing.T) {
	c := &cache.Cache{Dir: t.TempDir(), Fetcher: func(ref *cache.PackageRef, commit, dir string) (string, error) {
		assert.Equal(t, "gateway-api/v1.2.1", ref.GitRef())
		writeTestFile(t, dir, "gateway-api/index.ts", "export const v = 1")
		writeTestFile(t, dir, "istio/index.ts", "x")
		return commitA, nil
	}}
	dir, _, err := c.Fetch("https://github.com/cloudticon/crds/gateway-api@v1.2.1")
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(c.Dir, "github.com", "cloudticon", "crds", "gateway-api@"+commitA), dir)
	assert.FileExists(t, filepath.Join(dir, "index.ts"))
	assert.NoDirExists(t, filepath.Join(dir, "istio"))
}

func TestResolveCommit_DirPackageInstallsOnlyItsDirectory(t *testing.T) {
	c := &cache.Cache{Dir: t.TempDir(), Fetcher: func(ref *cache.PackageRef, commit, dir string) (string, error) {
		writeTestFile(t, dir, "gateway-api/index.ts", "export const v = 1")
		writeTestFile(t, dir, "istio/index.ts", "x")
		return commit, nil
	}}
	dir, err := c.ResolveCommit("https://github.com/cloudticon/crds/gateway-api@v1.2.1", commitA, true)
	require.NoError(t, err)
	assert.FileExists(t, filepath.Join(dir, "index.ts"))
	assert.NoDirExists(t, filepath.Join(dir, "istio"))
}

func TestResolve_DirPackageInstallsOnlyItsDirectory(t *testing.T) {
	c := &cache.Cache{Dir: t.TempDir(), Fetcher: func(ref *cache.PackageRef, commit, dir string) (string, error) {
		writeTestFile(t, dir, "gateway-api/index.ts", "export const v = 1")
		writeTestFile(t, dir, "istio/index.ts", "x")
		return commitA, nil
	}}
	dir, err := c.Resolve("https://github.com/o/r/gateway-api@v1.2.1")
	require.NoError(t, err)
	assert.FileExists(t, filepath.Join(dir, "index.ts"))
	assert.NoDirExists(t, filepath.Join(dir, "istio"))
}

func TestResolve_DirMissingAtRef(t *testing.T) {
	c := &cache.Cache{Dir: t.TempDir(), Fetcher: func(ref *cache.PackageRef, commit, dir string) (string, error) {
		writeTestFile(t, dir, "other/index.ts", "x")
		return commitA, nil
	}}
	_, err := c.Resolve("https://github.com/o/r/gateway-api@v1.2.1")
	require.Error(t, err)
	assert.Contains(t, err.Error(), `directory "gateway-api" not found`)
	assert.Contains(t, err.Error(), "gateway-api/v1.2.1")
	_, ok := c.Lookup("https://github.com/o/r/gateway-api@v1.2.1")
	assert.False(t, ok, "no cache entry left")
	entries, _ := os.ReadDir(c.Dir)
	assert.Empty(t, entries, "no temp dir left behind")
}

func TestResolve_WholeRepoPackageInstallsRepoRoot(t *testing.T) {
	c := &cache.Cache{Dir: t.TempDir(), Fetcher: func(ref *cache.PackageRef, commit, dir string) (string, error) {
		writeTestFile(t, dir, "index.ts", "root")
		writeTestFile(t, dir, "sub/index.ts", "sub")
		return commitA, nil
	}}
	dir, err := c.Resolve("https://github.com/o/r@v1.0.0")
	require.NoError(t, err)
	assert.FileExists(t, filepath.Join(dir, "index.ts"))
	assert.FileExists(t, filepath.Join(dir, "sub", "index.ts"))
}
