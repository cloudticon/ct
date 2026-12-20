package mapper_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/cloudticon/ct/internal/mapper"
	"github.com/cloudticon/ct/pkg/cache"
	"github.com/cloudticon/ct/pkg/lock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	pkgURL  = "https://github.com/o/r@v1"
	commitC = "cccccccccccccccccccccccccccccccccccccccc"
)

type fakeFetcher struct {
	mu    sync.Mutex
	calls []string // commit asked for ("" = the version)
}

func (f *fakeFetcher) fetch(ref *cache.PackageRef, commit, dir string) (string, error) {
	f.mu.Lock()
	f.calls = append(f.calls, commit)
	f.mu.Unlock()
	if commit == "" {
		commit = commitC
	}
	return commit, os.WriteFile(filepath.Join(dir, "index.ts"), []byte("export const v = 1;\n"), 0o644)
}

func newCache(t *testing.T) (*cache.Cache, *fakeFetcher) {
	f := &fakeFetcher{}
	return &cache.Cache{Dir: t.TempDir(), Fetcher: f.fetch}, f
}

// lockProject writes a ct.lock into dir pinning pkgURL to the commit the
// fake fetches, with its hash. It returns the commit directory.
func lockProject(t *testing.T, dir string, c *cache.Cache) string {
	t.Helper()
	pkgDir, commit, err := c.Fetch(pkgURL)
	require.NoError(t, err)
	hash, err := lock.HashDir(pkgDir)
	require.NoError(t, err)
	f := &lock.File{CT: "v1", Packages: []lock.Package{{URL: pkgURL, Commit: commit, Hash: hash}}}
	require.NoError(t, f.Write(dir))
	return pkgDir
}

func newProject(t *testing.T) string {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "main.ct"), "")
	return dir
}

func TestFindProject_Nested(t *testing.T) {
	repo := t.TempDir()
	writeFile(t, filepath.Join(repo, "a", "main.ct"), "")
	writeFile(t, filepath.Join(repo, "b", "main.ct"), "")
	writeFile(t, filepath.Join(repo, "b", "lib", "x.ct"), "")

	dir, ok := mapper.FindProject(filepath.Join(repo, "b", "lib", "x.ct"))
	require.True(t, ok)
	assert.Equal(t, filepath.Join(repo, "b"), dir)

	dir, ok = mapper.FindProject(filepath.Join(repo, "a", "main.ct"))
	require.True(t, ok)
	assert.Equal(t, filepath.Join(repo, "a"), dir)
}

func TestFindProject_DevCtAndNone(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "p", "dev.ct"), "")
	dir, ok := mapper.FindProject(filepath.Join(root, "p", "x.ct"))
	require.True(t, ok)
	assert.Equal(t, filepath.Join(root, "p"), dir)

	require.NoError(t, os.MkdirAll(filepath.Join(root, "q", "main.ct"), 0o755)) // a directory, not a file
	dir, ok = mapper.FindProject(filepath.Join(root, "q", "x.ct"))
	assert.False(t, ok && dir == filepath.Join(root, "q"), "a main.ct directory does not mark a project")
}

func TestLoadProject_ValuesAndEnv(t *testing.T) {
	dir := newProject(t)
	writeFile(t, filepath.Join(dir, "values.yaml"), "replicas: 2\n")
	writeFile(t, filepath.Join(dir, ".env"), "ZETA=1\nALPHA=2\n")
	c, _ := newCache(t)

	p, err := mapper.LoadProject(dir, c)
	require.NoError(t, err)
	assert.Equal(t, dir, p.Dir)
	assert.Equal(t, filepath.Join(dir, "values.yaml"), p.ValuesFile)
	assert.Equal(t, []string{"ALPHA", "ZETA"}, p.EnvKeys)

	empty, err := mapper.LoadProject(newProject(t), c)
	require.NoError(t, err)
	assert.Empty(t, empty.ValuesFile)
	assert.Empty(t, empty.EnvKeys)
}

func TestLoadProject_NeedsCacheUnlessVendored(t *testing.T) {
	_, err := mapper.LoadProject(newProject(t), nil)
	assert.Error(t, err)

	dir := newProject(t)
	writeFile(t, filepath.Join(dir, lock.VendorDir, lock.VendorMarker), "")
	_, err = mapper.LoadProject(dir, nil)
	assert.NoError(t, err)
}

func TestLoadProject_InvalidLock(t *testing.T) {
	dir := newProject(t)
	writeFile(t, filepath.Join(dir, lock.FileName), "{")
	c, _ := newCache(t)
	_, err := mapper.LoadProject(dir, c)
	assert.Error(t, err)
}

func TestResolver_UnlockedProjectUsesCache(t *testing.T) {
	c, f := newCache(t)
	p, err := mapper.LoadProject(newProject(t), c)
	require.NoError(t, err)

	_, ok := p.Resolve(pkgURL)
	assert.False(t, ok, "not cached yet")

	_, err = c.Resolve(pkgURL)
	require.NoError(t, err)
	dir, ok := p.Resolve(pkgURL)
	require.True(t, ok)
	assert.Equal(t, filepath.Join(c.Dir, "github.com", "o", "r@v1"), dir)
	assert.Len(t, f.calls, 1, "Resolve never downloads")
}

func TestResolver_LockedProjectUsesCommitDir(t *testing.T) {
	c, f := newCache(t)
	dir := newProject(t)
	commitDir := lockProject(t, dir, c)
	// A cached @v1 must not win over the pin.
	_, err := c.Resolve(pkgURL)
	require.NoError(t, err)
	calls := len(f.calls)

	p, err := mapper.LoadProject(dir, c)
	require.NoError(t, err)
	got, ok := p.Resolve(pkgURL)
	require.True(t, ok)
	assert.Equal(t, filepath.Join(c.Dir, "github.com", "o", "r@"+commitC), got)
	assert.Equal(t, commitDir, got)
	assert.NotContains(t, got, "@v1")
	assert.Len(t, f.calls, calls, "Resolve never downloads")
}

func TestResolver_LockedProjectCommitNotCached(t *testing.T) {
	c, f := newCache(t)
	dir := newProject(t)
	commitDir := lockProject(t, dir, c)
	require.NoError(t, os.RemoveAll(commitDir))
	_, err := c.Resolve(pkgURL) // @v1 is cached, the pinned commit is not
	require.NoError(t, err)
	calls := len(f.calls)

	p, err := mapper.LoadProject(dir, c)
	require.NoError(t, err)
	_, ok := p.Resolve(pkgURL)
	assert.False(t, ok)
	assert.Len(t, f.calls, calls)
}

func TestResolver_VendoredProject(t *testing.T) {
	c, f := newCache(t)
	dir := newProject(t)
	lockProject(t, dir, c)
	vendored := filepath.Join(dir, lock.VendorDir, "github.com", "o", "r@v1")
	writeFile(t, filepath.Join(vendored, "index.ts"), "export const v = 1;\n")
	writeFile(t, filepath.Join(dir, lock.VendorDir, lock.VendorMarker), "")
	calls := len(f.calls)

	p, err := mapper.LoadProject(dir, c)
	require.NoError(t, err)
	got, ok := p.Resolve(pkgURL)
	require.True(t, ok)
	assert.Equal(t, vendored, got)
	assert.Len(t, f.calls, calls)

	_, ok = p.Resolve("https://github.com/o/other@v1")
	assert.False(t, ok)
}

func TestDownload_UnlockedDownloadsVersion(t *testing.T) {
	c, f := newCache(t)
	p, err := mapper.LoadProject(newProject(t), c)
	require.NoError(t, err)

	require.NoError(t, p.Download(pkgURL))
	assert.Equal(t, []string{""}, f.calls)
	dir, ok := p.Resolve(pkgURL)
	require.True(t, ok)
	assert.Equal(t, filepath.Join(c.Dir, "github.com", "o", "r@v1"), dir)
}

func TestDownload_LockedDownloadsCommit(t *testing.T) {
	c, f := newCache(t)
	dir := newProject(t)
	commitDir := lockProject(t, dir, c)
	require.NoError(t, os.RemoveAll(commitDir))
	f.calls = nil

	p, err := mapper.LoadProject(dir, c)
	require.NoError(t, err)
	require.NoError(t, p.Download(pkgURL))
	assert.Equal(t, []string{commitC}, f.calls)
	got, ok := p.Resolve(pkgURL)
	require.True(t, ok)
	assert.Equal(t, commitDir, got)
	_, ok = c.Lookup(pkgURL)
	assert.False(t, ok, "the @v1 directory is not downloaded")
}

func TestDownload_VendoredNeverDownloads(t *testing.T) {
	c, f := newCache(t)
	dir := newProject(t)
	lockProject(t, dir, c)
	writeFile(t, filepath.Join(dir, lock.VendorDir, lock.VendorMarker), "")
	f.calls = nil

	p, err := mapper.LoadProject(dir, c)
	require.NoError(t, err)
	err = p.Download(pkgURL)
	require.Error(t, err)
	assert.Equal(t, "github.com/o/r@v1 is not vendored: run ct vendor", err.Error())
	assert.Empty(t, f.calls)
}

func TestDownload_Concurrent(t *testing.T) {
	c, _ := newCache(t)
	p, err := mapper.LoadProject(newProject(t), c)
	require.NoError(t, err)
	urls := []string{pkgURL, "https://github.com/o/s@v1", "https://github.com/o/t@v2"}
	var wg sync.WaitGroup
	errs := make([]error, len(urls)*2)
	for i := range errs {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			errs[i] = p.Download(urls[i%len(urls)])
		}(i)
	}
	wg.Wait()
	require.NoError(t, errors.Join(errs...))
	for _, u := range urls {
		_, ok := p.Resolve(u)
		assert.True(t, ok, u)
	}
}

func TestPrelude_DevOnlyInDevCt(t *testing.T) {
	dir := newProject(t)
	writeFile(t, filepath.Join(dir, "dev.ct"), "")
	writeFile(t, filepath.Join(dir, "values.json"), `{"image": "nginx", "replicas": 1}`)
	writeFile(t, filepath.Join(dir, ".env"), "DB_URL=x\n")
	c, _ := newCache(t)
	p, err := mapper.LoadProject(dir, c)
	require.NoError(t, err)

	dev, err := mapper.Prelude(filepath.Join(dir, "dev.ct"), p)
	require.NoError(t, err)
	assert.Contains(t, dev, "declare function dev")
	assert.Contains(t, dev, `type CtEnvKey = "DB_URL";`)
	assert.NotContains(t, dev, "///")

	main, err := mapper.Prelude(filepath.Join(dir, "main.ct"), p)
	require.NoError(t, err)
	assert.NotContains(t, main, "declare function dev")
	for _, s := range []string{dev, main} {
		assert.True(t, strings.HasPrefix(s, "export {};\n"), s)
		assert.Contains(t, s, "interface CtValues {\n  image: string;\n  replicas: number;\n}\n")
		assert.Contains(t, s, "declare const Values: CtValues;\n")
		assert.Contains(t, s, "declare const Release: { readonly name: string; readonly namespace: string };\n")
	}

	again, err := mapper.Prelude(filepath.Join(dir, "dev.ct"), p)
	require.NoError(t, err)
	assert.Equal(t, dev, again, "deterministic")
}

func TestPrelude_NoValuesFile(t *testing.T) {
	c, _ := newCache(t)
	p, err := mapper.LoadProject(newProject(t), c)
	require.NoError(t, err)
	s, err := mapper.Prelude(filepath.Join(p.Dir, "main.ct"), p)
	require.NoError(t, err)
	assert.Contains(t, s, "interface CtValues {}\n")
}

func TestPrelude_InvalidValues(t *testing.T) {
	dir := newProject(t)
	writeFile(t, filepath.Join(dir, "values.json"), "{")
	c, _ := newCache(t)
	p, err := mapper.LoadProject(dir, c)
	require.NoError(t, err)
	_, err = mapper.Prelude(filepath.Join(dir, "main.ct"), p)
	assert.Error(t, err)
}

func TestPrelude_NoProject(t *testing.T) {
	s, err := mapper.Prelude("/cache/github.com/o/r@v1/index.ct", nil)
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(s, "export {};\n"))
	assert.Contains(t, s, "declare const Values: Readonly<Record<string, unknown>>;\n")
	assert.Contains(t, s, "declare const Release:")
	assert.Contains(t, s, "declare function hashedName(name: string")
	assert.NotContains(t, s, "declare function dev")
}

func TestDownload_VendoredUnpinned(t *testing.T) {
	c, f := newCache(t)
	locked := newProject(t)
	lockProject(t, locked, c)
	writeFile(t, filepath.Join(locked, lock.VendorDir, lock.VendorMarker), "")
	unlocked := newProject(t) // vendored without a ct.lock
	writeFile(t, filepath.Join(unlocked, lock.VendorDir, lock.VendorMarker), "")
	f.calls = nil

	for _, dir := range []string{locked, unlocked} {
		p, err := mapper.LoadProject(dir, c)
		require.NoError(t, err)
		err = p.Download("https://github.com/o/other@v1")
		require.Error(t, err)
		assert.Equal(t, "github.com/o/other@v1 is not pinned in ct.lock: run ct lock, then ct vendor", err.Error())
	}
	assert.Empty(t, f.calls)
}
