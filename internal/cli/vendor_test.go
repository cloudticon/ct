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
	require.NoError(t, os.WriteFile(filepath.Join(dir, "vendor", lock.VendorMarker), nil, 0o644))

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
	assert.Contains(t, err.Error(), "not written by ct vendor")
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

func TestVendor_RefusesOutputThatContainsThePackage(t *testing.T) {
	dir := lockedProject(t, map[string]string{"acme/lib": `export const name = "x";`})
	root := filepath.Dir(dir)
	require.NoError(t, os.WriteFile(filepath.Join(root, "IMPORTANT.txt"), []byte("keep"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(root, lock.FileName), []byte("{}"), 0o644))

	_, err := runCmdV(t, "vendor", dir, "-o", root)
	require.Error(t, err)
	assert.FileExists(t, filepath.Join(root, "IMPORTANT.txt"))
	assert.FileExists(t, filepath.Join(dir, "main.ct"))

	_, err = runCmdV(t, "vendor", dir, "-o", filepath.Join(dir, "sub"))
	require.Error(t, err, "an output inside the package is refused too")
}

func TestVendor_RefusesAProjectThatHasOnlyALock(t *testing.T) {
	dir := lockedProject(t, map[string]string{"acme/lib": `export const name = "x";`})
	other := writeProject(t, lockedMain, map[string]string{lock.FileName: "{}", "precious.txt": "keep"})
	_, err := runCmdV(t, "vendor", dir, "-o", other)
	require.Error(t, err)
	assert.FileExists(t, filepath.Join(other, "precious.txt"))
}

func TestVendor_InPlaceRefusesForeignVendorDir(t *testing.T) {
	dir := lockedProject(t, map[string]string{"acme/lib": `export const name = "x";`})
	gomod := filepath.Join(dir, "vendor", "modules.txt")
	require.NoError(t, os.MkdirAll(filepath.Dir(gomod), 0o755))
	require.NoError(t, os.WriteFile(gomod, []byte("# go modules"), 0o644))

	_, err := runCmdV(t, "vendor", dir)
	require.Error(t, err)
	assert.FileExists(t, gomod)
}

func TestTemplate_ForeignVendorDirIsNotVendoredMode(t *testing.T) {
	remote := useFakeRemote(t, map[string]string{"acme/lib": `export const name = "from-remote";`})
	dir := writeProject(t, lockedMain, map[string]string{"vendor/modules.txt": "# go modules"})
	out, err := runCmd(t, "template", "demo", dir)
	require.NoError(t, err)
	assert.Contains(t, out, "from-remote")
	assert.NotZero(t, remote.fetches)
}

func TestVendor_OutputSkipsDotfiles(t *testing.T) {
	dir := lockedProject(t, map[string]string{"acme/lib": `export const name = "x";`})
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".env"), []byte("SECRET=1"), 0o644))
	dest := filepath.Join(t.TempDir(), "out")
	_, err := runCmdV(t, "vendor", dir, "-o", dest)
	require.NoError(t, err)
	assert.NoFileExists(t, filepath.Join(dest, ".env"))
}
