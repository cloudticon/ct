package cli

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/cloudticon/ct/pkg/cache"
	"github.com/cloudticon/ct/pkg/lock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// offlineCache makes every later download fail, as on a machine without
// network and an empty cache.
func offlineCache(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	newPackageCache = func() (*cache.Cache, error) {
		return &cache.Cache{Dir: dir, Fetcher: func(*cache.PackageRef, string, string) (string, error) {
			return "", errors.New("network is off")
		}}, nil
	}
}

func lockedProject(t *testing.T, content map[string]string) string {
	t.Helper()
	useFakeRemote(t, content)
	dir := writeProject(t, lockedMain, map[string]string{"values.json": `{}`})
	_, err := runCmdV(t, "lock", dir)
	require.NoError(t, err)
	return dir
}

func runCmdV(t *testing.T, args ...string) (string, error) {
	t.Helper()
	if args[0] == "vendor" {
		cmd := newVendorCmd()
		cmd.SetArgs(args[1:])
		cmd.SetOut(&discard{})
		cmd.SetErr(&discard{})
		return "", cmd.Execute()
	}
	return runCmd(t, args...)
}

type discard struct{}

func (discard) Write(p []byte) (int, error) { return len(p), nil }

func TestVendor_InPlaceThenOfflineLockedRender(t *testing.T) {
	dir := lockedProject(t, map[string]string{"acme/lib": `export const name = "vendored-lib";`})
	_, err := runCmdV(t, "vendor", dir)
	require.NoError(t, err)
	assert.FileExists(t, filepath.Join(dir, "vendor", "github.com", "acme", "lib@main", "index.ts"))

	offlineCache(t)
	out, err := runCmd(t, "template", "demo", dir, "--locked", "--offline")
	require.NoError(t, err)
	assert.Contains(t, out, "name: vendored-lib")
}

func TestVendor_OutputCopiesPackageAndDeps(t *testing.T) {
	dir := lockedProject(t, map[string]string{"acme/lib": `export const name = "x";`})
	dest := filepath.Join(t.TempDir(), "vendor", "github.com", "acme", "app", "deploy")
	_, err := runCmdV(t, "vendor", dir, "-o", dest)
	require.NoError(t, err)
	for _, f := range []string{"main.ct", "values.json", lock.FileName, "vendor/github.com/acme/lib@main/index.ts"} {
		assert.FileExists(t, filepath.Join(dest, f))
	}
	assert.NoDirExists(t, filepath.Join(dir, "vendor"), "-o leaves the source alone")

	first, err := lock.HashDir(dest)
	require.NoError(t, err)
	_, err = runCmdV(t, "vendor", dir, "-o", dest)
	require.NoError(t, err)
	second, err := lock.HashDir(dest)
	require.NoError(t, err)
	assert.Equal(t, first, second)

	offlineCache(t)
	out, err := runCmd(t, "template", "demo", dest, "--locked", "--offline")
	require.NoError(t, err)
	assert.Contains(t, out, "name: x")
}

func TestVendor_DropsDependencyNoLongerLocked(t *testing.T) {
	dir := lockedProject(t, map[string]string{"acme/lib": `export const name = "x";`})
	stale := filepath.Join(dir, "vendor", "github.com", "old", "gone@v1")
	require.NoError(t, os.MkdirAll(stale, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(stale, "index.ts"), nil, 0o644))

	_, err := runCmdV(t, "vendor", dir)
	require.NoError(t, err)
	assert.NoDirExists(t, stale)
	assert.FileExists(t, filepath.Join(dir, "vendor", "github.com", "acme", "lib@main", "index.ts"))
}

func TestVendor_RefusesForeignDestination(t *testing.T) {
	dir := lockedProject(t, map[string]string{"acme/lib": `export const name = "x";`})
	dest := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dest, "precious.txt"), []byte("keep"), 0o644))
	_, err := runCmdV(t, "vendor", dir, "-o", dest)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "ct.lock")
	assert.FileExists(t, filepath.Join(dest, "precious.txt"))
}

func TestVendor_NeedsLock(t *testing.T) {
	useFakeRemote(t, map[string]string{"acme/lib": `export const name = "x";`})
	dir := writeProject(t, lockedMain, nil)
	_, err := runCmdV(t, "vendor", dir)
	assert.Equal(t, "lock-mismatch", diagCode(t, err))
}

func TestVendor_RejectsSymlinkInPackage(t *testing.T) {
	dir := lockedProject(t, map[string]string{"acme/lib": `export const name = "x";`})
	require.NoError(t, os.Symlink("/etc/hostname", filepath.Join(dir, "link")))
	_, err := runCmdV(t, "vendor", dir, "-o", filepath.Join(t.TempDir(), "out"))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "symlink")
}
