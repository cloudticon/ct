package lock_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/cloudticon/ct/pkg/cache"
	"github.com/cloudticon/ct/pkg/diag"
	"github.com/cloudticon/ct/pkg/lock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	pkgURL  = "https://github.com/o/r@main"
	commitA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
)

type fetchLog struct{ calls int }

func (f *fetchLog) fetch(ref *cache.PackageRef, commit, dir string) (string, error) {
	f.calls++
	if commit == "" {
		commit = commitA
	}
	return commit, os.WriteFile(filepath.Join(dir, "index.ts"), []byte("export const v = 1;"), 0o644)
}

func newCache(t *testing.T) (*cache.Cache, *fetchLog) {
	fl := &fetchLog{}
	return &cache.Cache{Dir: t.TempDir(), Fetcher: fl.fetch}, fl
}

// pinned fetches pkgURL into c and returns a lock pinning it.
func pinned(t *testing.T, c *cache.Cache) *lock.File {
	dir, commit, err := c.Fetch(pkgURL)
	require.NoError(t, err)
	hash, err := lock.HashDir(dir)
	require.NoError(t, err)
	return &lock.File{CT: "v1", Packages: []lock.Package{{URL: pkgURL, Commit: commit, Hash: hash}}}
}

func codeOf(t *testing.T, err error) string {
	t.Helper()
	var list diag.List
	require.ErrorAs(t, err, &list)
	return list[0].Code
}

func TestResolver_LockedEntry(t *testing.T) {
	c, _ := newCache(t)
	f := pinned(t, c)
	r := lock.NewResolver(t.TempDir(), c, f, lock.Options{Locked: true})
	dir, err := r.Resolve(pkgURL)
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(c.Dir, "github.com", "o", "r@"+commitA), dir)
	assert.Empty(t, r.Unused())
}

func TestResolver_TamperedContent(t *testing.T) {
	c, _ := newCache(t)
	f := pinned(t, c)
	dir, _ := c.ResolveCommit(pkgURL, commitA, false)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "index.ts"), []byte("evil"), 0o644))
	_, err := lock.NewResolver(t.TempDir(), c, f, lock.Options{}).Resolve(pkgURL)
	assert.Equal(t, diag.CodePackageHashMismatch, codeOf(t, err))
}

func TestResolver_UnlockedImportWhenLocked(t *testing.T) {
	c, _ := newCache(t)
	_, err := lock.NewResolver(t.TempDir(), c, &lock.File{CT: "v1"}, lock.Options{Locked: true}).Resolve(pkgURL)
	assert.Equal(t, diag.CodeLockMismatch, codeOf(t, err))
}

func TestResolver_VendoredPackage(t *testing.T) {
	c, fl := newCache(t)
	f := pinned(t, c)
	fl.calls = 0
	project := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(project, "vendor"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(project, "vendor", lock.VendorMarker), nil, 0o644))

	_, err := lock.NewResolver(project, c, f, lock.Options{}).Resolve(pkgURL)
	assert.Equal(t, diag.CodeLockMismatch, codeOf(t, err))
	var list diag.List
	require.ErrorAs(t, err, &list)
	assert.Contains(t, list[0].Hint, "ct vendor")

	vendored := filepath.Join(project, "vendor", "github.com", "o", "r@main")
	require.NoError(t, os.MkdirAll(vendored, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(vendored, "index.ts"), []byte("export const v = 1;"), 0o644))
	dir, err := lock.NewResolver(project, c, f, lock.Options{}).Resolve(pkgURL)
	require.NoError(t, err)
	assert.Equal(t, vendored, dir)
	assert.Zero(t, fl.calls, "vendored packages never touch the network")

	_, err = lock.NewResolver(project, c, &lock.File{CT: "v1"}, lock.Options{}).Resolve(pkgURL)
	assert.Equal(t, diag.CodeLockMismatch, codeOf(t, err), "a vendored project needs a lock entry")
}

func TestResolver_OfflineNeverFetches(t *testing.T) {
	c, fl := newCache(t)
	_, err := lock.NewResolver(t.TempDir(), c, nil, lock.Options{Offline: true}).Resolve(pkgURL)
	assert.Equal(t, diag.CodeImport, codeOf(t, err))

	f := &lock.File{CT: "v1", Packages: []lock.Package{{URL: pkgURL, Commit: commitA, Hash: "sha256:x"}}}
	_, err = lock.NewResolver(t.TempDir(), c, f, lock.Options{Offline: true}).Resolve(pkgURL)
	assert.Equal(t, diag.CodeImport, codeOf(t, err))
	assert.Zero(t, fl.calls)
}

func TestResolver_Unused(t *testing.T) {
	c, _ := newCache(t)
	f := pinned(t, c)
	f.Packages = append(f.Packages, lock.Package{URL: "https://github.com/x/unused@v1", Commit: commitA, Hash: "sha256:x"})
	r := lock.NewResolver(t.TempDir(), c, f, lock.Options{Locked: true})
	_, err := r.Resolve(pkgURL)
	require.NoError(t, err)
	assert.Equal(t, []string{"https://github.com/x/unused@v1"}, r.Unused())
}

func TestResolver_VendoredSelectedPinUsesSelectedVersionDir(t *testing.T) {
	c, _ := newCache(t)
	project := t.TempDir()
	vendored := filepath.Join(project, "vendor", "github.com", "o", "r@v1.2.0")
	require.NoError(t, os.MkdirAll(vendored, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(project, "vendor", lock.VendorMarker), nil, 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(vendored, "index.ts"), []byte("export const v = 1;"), 0o644))
	hash, err := lock.HashDir(vendored)
	require.NoError(t, err)
	f := &lock.File{CT: "v1", Packages: []lock.Package{
		{URL: "https://github.com/o/r@v1.0.0", Commit: "c", Hash: hash, Selected: "v1.2.0"},
	}}

	dir, err := lock.NewResolver(project, c, f, lock.Options{}).Resolve("https://github.com/o/r@v1.0.0")
	require.NoError(t, err)
	assert.Equal(t, vendored, dir)
}
