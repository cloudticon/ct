package cli

import (
	"bytes"
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/cloudticon/ct/pkg/cache"
	"github.com/cloudticon/ct/pkg/diag"
	"github.com/cloudticon/ct/pkg/lock"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeRemote serves packages to the cache without git: every fetch of a ref
// returns the package's current content under a commit derived from it.
type fakeRemote struct {
	mu      sync.Mutex
	content map[string]string // "owner/repo" -> index.ts
	fetches int
}

func (f *fakeRemote) fetch(ref *cache.PackageRef, commit, dir string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fetches++
	body, ok := f.content[ref.Owner+"/"+ref.Repo]
	if !ok {
		return "", fmt.Errorf("repository not found")
	}
	sum := sha1.Sum([]byte(body))
	got := hex.EncodeToString(sum[:])
	if commit != "" && commit != got {
		return "", fmt.Errorf("commit %s not found", commit)
	}
	return got, os.WriteFile(filepath.Join(dir, "index.ts"), []byte(body), 0o644)
}

// useFakeRemote points the CLI's package cache at a temp dir served by a
// fake remote.
func useFakeRemote(t *testing.T, content map[string]string) *fakeRemote {
	t.Helper()
	f := &fakeRemote{content: content}
	dir := t.TempDir()
	orig := newPackageCache
	newPackageCache = func() (*cache.Cache, error) { return &cache.Cache{Dir: dir, Fetcher: f.fetch}, nil }
	t.Cleanup(func() { newPackageCache = orig })
	return f
}

const lockedMain = `import { name } from "github.com/acme/lib@main";
__ct_resources.push({ apiVersion: "v1", kind: "ConfigMap", metadata: { name: name } });
`

// runCmd runs a freshly built command (args[0]), so flag values never leak
// from one call to the next.
func runCmd(t *testing.T, args ...string) (string, error) {
	t.Helper()
	builders := map[string]func() *cobra.Command{
		"lock":     newLockCmd,
		"template": newTemplateCmd,
	}
	build, ok := builders[args[0]]
	require.True(t, ok, "no builder for %s", args[0])
	cmd := build()
	args = args[1:]
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs(args)
	err := cmd.Execute()
	return out.String(), err
}

func diagCode(t *testing.T, err error) string {
	t.Helper()
	var list diag.List
	require.ErrorAs(t, err, &list)
	return list[0].Code
}

func TestLock_WritesPins(t *testing.T) {
	useFakeRemote(t, map[string]string{"acme/lib": `export const name = "from-lib";`})
	dir := writeProject(t, lockedMain, nil)

	_, err := runCmd(t, "lock", dir)
	require.NoError(t, err)
	f, err := lock.Read(dir)
	require.NoError(t, err)
	require.Len(t, f.Packages, 1)
	assert.Equal(t, "https://github.com/acme/lib@main", f.Packages[0].URL)
	assert.Len(t, f.Packages[0].Commit, 40)
	assert.Regexp(t, `^sha256:`, f.Packages[0].Hash)
	assert.Equal(t, version, f.CT)

	first, _ := os.ReadFile(filepath.Join(dir, lock.FileName))
	_, err = runCmd(t, "lock", dir)
	require.NoError(t, err)
	second, _ := os.ReadFile(filepath.Join(dir, lock.FileName))
	assert.Equal(t, string(first), string(second))
}

func TestLock_KeepsPinsUnlessUpdate(t *testing.T) {
	remote := useFakeRemote(t, map[string]string{"acme/lib": `export const name = "v1";`})
	dir := writeProject(t, lockedMain, nil)
	_, err := runCmd(t, "lock", dir)
	require.NoError(t, err)
	before, _ := lock.Read(dir)

	remote.content["acme/lib"] = `export const name = "v2";`
	_, err = runCmd(t, "lock", dir)
	require.NoError(t, err)
	kept, _ := lock.Read(dir)
	assert.Equal(t, before.Packages, kept.Packages, "the branch moved, but the pin stays without --update")

	_, err = runCmd(t, "lock", dir, "--update")
	require.NoError(t, err)
	moved, _ := lock.Read(dir)
	assert.NotEqual(t, before.Packages[0].Commit, moved.Packages[0].Commit)
}

func TestTemplate_LockedWithoutLock(t *testing.T) {
	useFakeRemote(t, map[string]string{"acme/lib": `export const name = "x";`})
	dir := writeProject(t, lockedMain, nil)
	_, err := runCmd(t, "template", "demo", dir, "--locked")
	assert.Equal(t, diag.CodeLockMismatch, diagCode(t, err))
}

func TestTemplate_LockedStaleLock(t *testing.T) {
	useFakeRemote(t, map[string]string{"acme/lib": `export const name = "x";`, "acme/extra": `export const e = "y";`})
	dir := writeProject(t, lockedMain, nil)
	_, err := runCmd(t, "lock", dir)
	require.NoError(t, err)

	require.NoError(t, os.WriteFile(filepath.Join(dir, "main.ct"), []byte(`import { e } from "github.com/acme/extra@v1";
console.log(e);
`+lockedMain), 0o644))
	_, err = runCmd(t, "template", "demo", dir, "--locked")
	assert.Equal(t, diag.CodeLockMismatch, diagCode(t, err), "an import was added after locking")

	require.NoError(t, os.WriteFile(filepath.Join(dir, "main.ct"), []byte(`__ct_resources.push({ apiVersion: "v1", kind: "ConfigMap", metadata: { name: "x" } });`), 0o644))
	_, err = runCmd(t, "template", "demo", dir, "--locked")
	assert.Equal(t, diag.CodeLockMismatch, diagCode(t, err), "a pin nothing imports")
}

func TestTemplate_LockedOtherCTVersion(t *testing.T) {
	useFakeRemote(t, map[string]string{"acme/lib": `export const name = "x";`})
	dir := writeProject(t, lockedMain, nil)
	_, err := runCmd(t, "lock", dir)
	require.NoError(t, err)
	f, _ := lock.Read(dir)
	f.CT = "v0.0.1-other"
	require.NoError(t, f.Write(dir))

	_, err = runCmd(t, "template", "demo", dir, "--locked")
	assert.Equal(t, diag.CodeCTVersionMismatch, diagCode(t, err))
}

func TestTemplate_LockedRendersPinnedContent(t *testing.T) {
	remote := useFakeRemote(t, map[string]string{"acme/lib": `export const name = "pinned";`})
	dir := writeProject(t, lockedMain, nil)
	_, err := runCmd(t, "lock", dir)
	require.NoError(t, err)
	remote.content["acme/lib"] = `export const name = "moved";`

	out, err := runCmd(t, "template", "demo", dir, "--locked")
	require.NoError(t, err)
	assert.Contains(t, out, "name: pinned")
}

func TestTemplate_OfflineEmptyCache(t *testing.T) {
	remote := useFakeRemote(t, map[string]string{"acme/lib": `export const name = "x";`})
	dir := writeProject(t, lockedMain, nil)
	_, err := runCmd(t, "template", "demo", dir, "--offline")
	assert.Equal(t, diag.CodeImport, diagCode(t, err))
	assert.Zero(t, remote.fetches)
}
