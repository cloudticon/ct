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
// Content is looked up by "owner/repo[/dir]@gitref" (one version), then by
// "owner/repo" (every version).
type fakeRemote struct {
	mu      sync.Mutex
	content map[string]string // "owner/repo[/dir]@gitref" or "owner/repo" -> index.ts
	fetches int
}

func (f *fakeRemote) fetch(ref *cache.PackageRef, commit, dir string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fetches++
	repo := ref.Owner + "/" + ref.Repo
	key := repo
	if ref.Dir != "" {
		key += "/" + ref.Dir
	}
	body, ok := f.content[key+"@"+ref.GitRef()]
	if !ok {
		body, ok = f.content[repo]
	}
	if !ok {
		return "", fmt.Errorf("repository not found")
	}
	sum := sha1.Sum([]byte(body))
	got := hex.EncodeToString(sum[:])
	if commit != "" && commit != got {
		return "", fmt.Errorf("commit %s not found", commit)
	}
	// A directory package lives under its directory in the clone.
	pkgDir := filepath.Join(dir, filepath.FromSlash(ref.Dir))
	if err := os.MkdirAll(pkgDir, 0o755); err != nil {
		return "", err
	}
	return got, os.WriteFile(filepath.Join(pkgDir, "index.ts"), []byte(body), 0o644)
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

// A factories package built against k8s v1.33.2 and a project importing
// k8s v1.35.0: two versions of one package.
const (
	selFactories = `export { v as fv } from "github.com/acme/k8s@v1.33.2";`
	selMain      = `import { fv } from "github.com/acme/factories@v1.0.0";
import { v } from "github.com/acme/k8s@v1.35.0";
__ct_resources.push({ apiVersion: "v1", kind: "ConfigMap", metadata: { name: "k8s-" + fv + "-" + v } });
`
)

func selRemote() map[string]string {
	return map[string]string{
		"acme/factories@v1.0.0": selFactories,
		"acme/k8s@v1.33.2":      `export const v = "1.33.2";`,
		"acme/k8s@v1.35.0":      `export const v = "1.35.0";`,
	}
}

func TestLock_SelectsHighestVersion(t *testing.T) {
	useFakeRemote(t, selRemote())
	dir := writeProject(t, selMain, nil)

	_, err := runCmd(t, "template", "demo", dir)
	assert.Equal(t, diag.CodeVersionConflict, diagCode(t, err), "unlocked, the render loads two versions")

	_, err = runCmd(t, "lock", dir)
	require.NoError(t, err)
	f, err := lock.Read(dir)
	require.NoError(t, err)
	old := f.Find("https://github.com/acme/k8s@v1.33.2")
	sel := f.Find("https://github.com/acme/k8s@v1.35.0")
	require.NotNil(t, old)
	require.NotNil(t, sel)
	require.NotNil(t, f.Find("https://github.com/acme/factories@v1.0.0"))
	assert.Len(t, f.Packages, 3)
	assert.Equal(t, "v1.35.0", old.Selected)
	assert.Empty(t, sel.Selected)
	assert.Equal(t, sel.Commit, old.Commit)
	assert.Equal(t, sel.Hash, old.Hash)

	out, err := runCmd(t, "template", "demo", dir, "--locked")
	require.NoError(t, err)
	assert.Contains(t, out, "name: k8s-1.35.0-1.35.0")

	first, _ := os.ReadFile(filepath.Join(dir, lock.FileName))
	_, err = runCmd(t, "lock", dir)
	require.NoError(t, err)
	second, _ := os.ReadFile(filepath.Join(dir, lock.FileName))
	assert.Equal(t, string(first), string(second), "locking a selected project again changes nothing")
}

func TestLock_SemverNotStringOrder(t *testing.T) {
	useFakeRemote(t, map[string]string{
		"acme/factories@v1.0.0": `export { v as fv } from "github.com/acme/k8s@v1.10.0";`,
		"acme/k8s@v1.9.0":       `export const v = "1.9.0";`,
		"acme/k8s@v1.10.0":      `export const v = "1.10.0";`,
	})
	dir := writeProject(t, `import { fv } from "github.com/acme/factories@v1.0.0";
import { v } from "github.com/acme/k8s@v1.9.0";
__ct_resources.push({ apiVersion: "v1", kind: "ConfigMap", metadata: { name: "k8s-" + fv + "-" + v } });
`, nil)
	_, err := runCmd(t, "lock", dir)
	require.NoError(t, err)
	f, _ := lock.Read(dir)
	assert.Equal(t, "v1.10.0", f.Find("https://github.com/acme/k8s@v1.9.0").Selected)
	out, err := runCmd(t, "template", "demo", dir, "--locked")
	require.NoError(t, err)
	assert.Contains(t, out, "name: k8s-1.10.0-1.10.0")
}

// Selection can pull in imports of the selected version that the older one
// did not have; lock iterates until the selection is stable.
func TestLock_SelectionFollowsNewImports(t *testing.T) {
	useFakeRemote(t, map[string]string{
		"acme/factories@v1.0.0": `export { v as fv } from "github.com/acme/k8s@v1.35.0";`,
		"acme/k8s@v1.33.2":      `export const v = "1.33.2";`,
		"acme/k8s@v1.35.0":      `export { w as v } from "github.com/acme/lib@v2.0.0";`,
		"acme/lib@v1.0.0":       `export const w = "lib1";`,
		"acme/lib@v2.0.0":       `export const w = "lib2";`,
	})
	dir := writeProject(t, `import { fv } from "github.com/acme/factories@v1.0.0";
import { v } from "github.com/acme/k8s@v1.33.2";
import { w } from "github.com/acme/lib@v1.0.0";
__ct_resources.push({ apiVersion: "v1", kind: "ConfigMap", metadata: { name: fv + "-" + v + "-" + w } });
`, nil)
	_, err := runCmd(t, "lock", dir)
	require.NoError(t, err)
	f, _ := lock.Read(dir)
	assert.Equal(t, "v1.35.0", f.Find("https://github.com/acme/k8s@v1.33.2").Selected)
	assert.Equal(t, "v2.0.0", f.Find("https://github.com/acme/lib@v1.0.0").Selected)
	out, err := runCmd(t, "template", "demo", dir, "--locked")
	require.NoError(t, err)
	assert.Contains(t, out, "name: lib2-lib2-lib2")
}

func TestLock_BranchAndTagConflict(t *testing.T) {
	useFakeRemote(t, map[string]string{
		"acme/factories@v1.0.0": `export { v as fv } from "github.com/acme/k8s@master";`,
		"acme/k8s@master":       `export const v = "master";`,
		"acme/k8s@v1.0.0":       `export const v = "1.0.0";`,
	})
	dir := writeProject(t, `import { fv } from "github.com/acme/factories@v1.0.0";
import { v } from "github.com/acme/k8s@v1.0.0";
__ct_resources.push({ apiVersion: "v1", kind: "ConfigMap", metadata: { name: fv + "-" + v } });
`, nil)
	_, err := runCmd(t, "lock", dir)
	assert.Equal(t, diag.CodeVersionConflict, diagCode(t, err))
	assert.Contains(t, err.Error(), "package github.com/acme/k8s is imported at 2 versions that cannot be ordered: "+
		"master (by github.com/acme/factories@v1.0.0), v1.0.0 (by main package)")
	_, statErr := os.Stat(filepath.Join(dir, lock.FileName))
	assert.True(t, os.IsNotExist(statErr), "no lock is written")
}

func TestLock_ByteIdenticalWithoutConflicts(t *testing.T) {
	useFakeRemote(t, map[string]string{
		"acme/factories@v1.0.0": `export { v as fv } from "github.com/acme/k8s@v1.35.0";`,
		"acme/k8s@v1.35.0":      `export const v = "1.35.0";`,
	})
	dir := writeProject(t, `import { fv } from "github.com/acme/factories@v1.0.0";
import { v } from "github.com/acme/k8s@v1.35.0";
__ct_resources.push({ apiVersion: "v1", kind: "ConfigMap", metadata: { name: fv + "-" + v } });
`, nil)
	_, err := runCmd(t, "lock", dir)
	require.NoError(t, err)
	first, _ := os.ReadFile(filepath.Join(dir, lock.FileName))
	assert.NotContains(t, string(first), "selected")
	_, err = runCmd(t, "lock", dir)
	require.NoError(t, err)
	second, _ := os.ReadFile(filepath.Join(dir, lock.FileName))
	assert.Equal(t, string(first), string(second))
}

// A selected pin downloads its selected version, not the requested one, when
// the cache does not have its commit yet. The project imports the older
// version itself, so it is resolved before the newer one.
func TestTemplate_LockedSelectedPinsDownloadSelectedVersion(t *testing.T) {
	remote := map[string]string{
		"acme/factories@v1.0.0": `export { v as fv } from "github.com/acme/k8s@v1.35.0";`,
		"acme/k8s@v1.33.2":      `export const v = "1.33.2";`,
		"acme/k8s@v1.35.0":      `export const v = "1.35.0";`,
	}
	main := `import { fv } from "github.com/acme/factories@v1.0.0";
import { v } from "github.com/acme/k8s@v1.33.2";
__ct_resources.push({ apiVersion: "v1", kind: "ConfigMap", metadata: { name: "k8s-" + fv + "-" + v } });
`
	useFakeRemote(t, remote)
	dir := writeProject(t, main, nil)
	_, err := runCmd(t, "lock", dir)
	require.NoError(t, err)

	useFakeRemote(t, remote) // an empty cache
	out, err := runCmd(t, "template", "demo", dir, "--locked")
	require.NoError(t, err)
	assert.Contains(t, out, "name: k8s-1.35.0-1.35.0")
}

// Two packages ask for v1.33.2 and v1.34.0 of k8s; the selected v1.34.0 is
// requested by a package, the project itself asks for neither directly.
func movedTagProject(t *testing.T) (*fakeRemote, string) {
	t.Helper()
	remote := useFakeRemote(t, map[string]string{
		"acme/a@v1.0.0":    `export { v as av } from "github.com/acme/k8s@v1.33.2";`,
		"acme/b@v1.0.0":    `export { v as bv } from "github.com/acme/k8s@v1.34.0";`,
		"acme/k8s@v1.33.2": `export const v = "1.33.2";`,
		"acme/k8s@v1.34.0": `export const v = "1.34.0";`,
	})
	dir := writeProject(t, `import { av } from "github.com/acme/a@v1.0.0";
import { bv } from "github.com/acme/b@v1.0.0";
__ct_resources.push({ apiVersion: "v1", kind: "ConfigMap", metadata: { name: "k8s-" + av + "-" + bv } });
`, nil)
	_, err := runCmd(t, "lock", dir)
	require.NoError(t, err)
	return remote, dir
}

func TestLock_KeepsSelectedPinsWhenTagMoves(t *testing.T) {
	remote, dir := movedTagProject(t)
	first, _ := os.ReadFile(filepath.Join(dir, lock.FileName))

	remote.mu.Lock()
	remote.content["acme/k8s@v1.33.2"] = `export const v = "1.33.2-moved";`
	remote.content["acme/k8s@v1.34.0"] = `export const v = "1.34.0-moved";`
	before := remote.fetches
	remote.mu.Unlock()

	_, err := runCmd(t, "lock", dir)
	require.NoError(t, err)
	second, _ := os.ReadFile(filepath.Join(dir, lock.FileName))
	assert.Equal(t, string(first), string(second), "the tags moved, but the pins stay without --update")
	assert.Equal(t, before, remote.fetches, "a warm cache needs no fetch")

	out, err := runCmd(t, "template", "demo", dir, "--locked")
	require.NoError(t, err)
	assert.Contains(t, out, "name: k8s-1.34.0-1.34.0")
}

func TestLock_UpdatePicksUpMovedSelectedTag(t *testing.T) {
	remote, dir := movedTagProject(t)
	before, _ := lock.Read(dir)

	remote.mu.Lock()
	remote.content["acme/k8s@v1.34.0"] = `export const v = "1.34.0-moved";`
	remote.mu.Unlock()

	_, err := runCmd(t, "lock", dir, "--update")
	require.NoError(t, err)
	after, _ := lock.Read(dir)
	oldPin := after.Find("https://github.com/acme/k8s@v1.33.2")
	require.NotNil(t, oldPin)
	assert.Equal(t, "v1.34.0", oldPin.Selected)
	assert.NotEqual(t, before.Find("https://github.com/acme/k8s@v1.33.2").Commit, oldPin.Commit)
	assert.Equal(t, after.Find("https://github.com/acme/k8s@v1.34.0").Commit, oldPin.Commit)

	out, err := runCmd(t, "template", "demo", dir, "--locked")
	require.NoError(t, err)
	assert.Contains(t, out, "name: k8s-1.34.0-moved-1.34.0-moved")
}

func TestLock_DropsStaleSelection(t *testing.T) {
	_, dir := movedTagProject(t)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "main.ct"), []byte(`import { av } from "github.com/acme/a@v1.0.0";
__ct_resources.push({ apiVersion: "v1", kind: "ConfigMap", metadata: { name: "k8s-" + av } });
`), 0o644))
	_, err := runCmd(t, "lock", dir)
	require.NoError(t, err)
	f, _ := lock.Read(dir)
	assert.Len(t, f.Packages, 2)
	p := f.Find("https://github.com/acme/k8s@v1.33.2")
	require.NotNil(t, p)
	assert.Empty(t, p.Selected, "nothing asks for v1.34.0 any more")
	out, err := runCmd(t, "template", "demo", dir, "--locked")
	require.NoError(t, err)
	assert.Contains(t, out, "name: k8s-1.33.2")
}

// The project imports a@v1 and x@v1; a@v1 imports x@v2. x@v1 imports
// k8s@v1.35.0 and x@v2 imports k8s@v1.34.0. Selection: x → v2 and, because
// x@v1 asked for it before it was deselected, k8s → v1.35.0, which no pin
// requests directly.
func TestLock_KeepsSelectionFromDeselectedVersion(t *testing.T) {
	remote := useFakeRemote(t, map[string]string{
		"acme/a@v1.0.0":    `export { v as av } from "github.com/acme/x@v2.0.0";`,
		"acme/x@v1.0.0":    `export { v } from "github.com/acme/k8s@v1.35.0";`,
		"acme/x@v2.0.0":    `export { v } from "github.com/acme/k8s@v1.34.0";`,
		"acme/k8s@v1.34.0": `export const v = "1.34.0";`,
		"acme/k8s@v1.35.0": `export const v = "1.35.0";`,
	})
	dir := writeProject(t, `import { av } from "github.com/acme/a@v1.0.0";
import { v } from "github.com/acme/x@v1.0.0";
__ct_resources.push({ apiVersion: "v1", kind: "ConfigMap", metadata: { name: "k8s-" + av + "-" + v } });
`, nil)
	_, err := runCmd(t, "lock", dir)
	require.NoError(t, err)
	f, _ := lock.Read(dir)
	assert.Equal(t, "v2.0.0", f.Find("https://github.com/acme/x@v1.0.0").Selected)
	assert.Equal(t, "v1.35.0", f.Find("https://github.com/acme/k8s@v1.34.0").Selected)
	assert.Nil(t, f.Find("https://github.com/acme/k8s@v1.35.0"))
	first, _ := os.ReadFile(filepath.Join(dir, lock.FileName))

	remote.mu.Lock()
	remote.content["acme/x@v1.0.0"] = `export const v = "x1-moved";`
	before := remote.fetches
	remote.mu.Unlock()

	_, err = runCmd(t, "lock", dir)
	require.NoError(t, err)
	second, _ := os.ReadFile(filepath.Join(dir, lock.FileName))
	assert.Equal(t, string(first), string(second), "x@v1's tag moved, but the pins stay without --update")
	assert.Equal(t, before, remote.fetches, "a warm cache needs no fetch")

	out, err := runCmd(t, "template", "demo", dir, "--locked")
	require.NoError(t, err)
	assert.Contains(t, out, "name: k8s-1.35.0-1.35.0")
}

func TestLock_HigherRequestRaisesSeededSelection(t *testing.T) {
	remote, dir := movedTagProject(t)
	remote.mu.Lock()
	remote.content["acme/k8s@v1.36.0"] = `export const v = "1.36.0";`
	before := remote.fetches
	remote.mu.Unlock()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "main.ct"), []byte(`import { av } from "github.com/acme/a@v1.0.0";
import { bv } from "github.com/acme/b@v1.0.0";
import { v } from "github.com/acme/k8s@v1.36.0";
__ct_resources.push({ apiVersion: "v1", kind: "ConfigMap", metadata: { name: "k8s-" + av + "-" + bv + "-" + v } });
`), 0o644))

	_, err := runCmd(t, "lock", dir)
	require.NoError(t, err)
	f, _ := lock.Read(dir)
	assert.Equal(t, "v1.36.0", f.Find("https://github.com/acme/k8s@v1.33.2").Selected)
	assert.Equal(t, "v1.36.0", f.Find("https://github.com/acme/k8s@v1.34.0").Selected)
	// The project changed, so the selection runs from scratch: the new
	// version and k8s@v1.33.2 (its old pin held v1.34.0, not its own
	// version) are fetched; own pins are reused.
	assert.Equal(t, before+2, remote.fetches)
	out, err := runCmd(t, "template", "demo", dir, "--locked")
	require.NoError(t, err)
	assert.Contains(t, out, "name: k8s-1.36.0-1.36.0-1.36.0")
}

// A package imported at two versions for reasons of its own (factories)
// must not keep another package's stale selection alive.
func TestLock_DropsStaleSelectionWithUnrelatedSelection(t *testing.T) {
	remote := map[string]string{
		"acme/a@v1.0.0":         `export { v as av } from "github.com/acme/k8s@v1.34.0";`,
		"acme/b@v1.0.0":         `export { v as bv } from "github.com/acme/k8s@v1.35.0";`,
		"acme/factories@v1.0.0": `export const f = "f1";`,
		"acme/factories@v2.0.0": `export const f = "f2";`,
		"acme/k8s@v1.34.0":      `export const v = "1.34.0";`,
		"acme/k8s@v1.35.0":      `export const v = "1.35.0";`,
	}
	useFakeRemote(t, remote)
	dir := writeProject(t, `import { av } from "github.com/acme/a@v1.0.0";
import { bv } from "github.com/acme/b@v1.0.0";
import { f as f1 } from "github.com/acme/factories@v1.0.0";
import { f as f2 } from "github.com/acme/factories@v2.0.0";
__ct_resources.push({ apiVersion: "v1", kind: "ConfigMap", metadata: { name: av + "-" + bv + "-" + f1 + "-" + f2 } });
`, nil)
	_, err := runCmd(t, "lock", dir)
	require.NoError(t, err)
	f, _ := lock.Read(dir)
	require.Equal(t, "v1.35.0", f.Find("https://github.com/acme/k8s@v1.34.0").Selected)
	require.Equal(t, "v2.0.0", f.Find("https://github.com/acme/factories@v1.0.0").Selected)

	require.NoError(t, os.WriteFile(filepath.Join(dir, "main.ct"), []byte(`import { av } from "github.com/acme/a@v1.0.0";
import { f as f1 } from "github.com/acme/factories@v1.0.0";
import { f as f2 } from "github.com/acme/factories@v2.0.0";
__ct_resources.push({ apiVersion: "v1", kind: "ConfigMap", metadata: { name: av + "-" + f1 + "-" + f2 } });
`), 0o644))
	_, err = runCmd(t, "lock", dir)
	require.NoError(t, err)
	relocked, _ := os.ReadFile(filepath.Join(dir, lock.FileName))
	f, _ = lock.Read(dir)
	assert.Empty(t, f.Find("https://github.com/acme/k8s@v1.34.0").Selected, "nothing imports v1.35.0 any more")
	assert.Equal(t, "v2.0.0", f.Find("https://github.com/acme/factories@v1.0.0").Selected)

	_, err = runCmd(t, "lock", dir, "--update")
	require.NoError(t, err)
	fresh, _ := os.ReadFile(filepath.Join(dir, lock.FileName))
	assert.Equal(t, string(fresh), string(relocked), "the lock is a function of the project")

	out, err := runCmd(t, "template", "demo", dir, "--locked")
	require.NoError(t, err)
	assert.Contains(t, out, "name: 1.34.0-f2-f2")
}

// Selection stops after maxSelectRounds rounds and names the packages whose
// versions still move. A graph needs as many rounds as its selections pull
// in imports that were not loaded before; with the bound at 1, the first
// selection of this graph is already too many.
func TestLock_SelectionRoundsAreBounded(t *testing.T) {
	orig := maxSelectRounds
	maxSelectRounds = 1
	t.Cleanup(func() { maxSelectRounds = orig })
	useFakeRemote(t, map[string]string{
		"acme/factories@v1.0.0": `export { v as fv } from "github.com/acme/k8s@v1.35.0";`,
		"acme/k8s@v1.33.2":      `export const v = "1.33.2";`,
		"acme/k8s@v1.35.0":      `export { w as v } from "github.com/acme/lib@v2.0.0";`,
		"acme/lib@v1.0.0":       `export const w = "lib1";`,
		"acme/lib@v2.0.0":       `export const w = "lib2";`,
	})
	dir := writeProject(t, `import { fv } from "github.com/acme/factories@v1.0.0";
import { v } from "github.com/acme/k8s@v1.33.2";
import { w } from "github.com/acme/lib@v1.0.0";
__ct_resources.push({ apiVersion: "v1", kind: "ConfigMap", metadata: { name: fv + "-" + v + "-" + w } });
`, nil)
	_, err := runCmd(t, "lock", dir)
	require.Error(t, err)
	assert.Equal(t, "selecting package versions did not settle after 1 rounds; still moving: github.com/acme/k8s, github.com/acme/lib", err.Error())
	_, statErr := os.Stat(filepath.Join(dir, lock.FileName))
	assert.True(t, os.IsNotExist(statErr), "no lock is written")
}

func TestChangedModules(t *testing.T) {
	assert.Empty(t, changedModules(map[string]string{"a": "v1"}, map[string]string{"a": "v1"}))
	assert.Equal(t, []string{"a", "b", "c"}, changedModules(
		map[string]string{"a": "v1", "c": "v1"},
		map[string]string{"a": "v2", "b": "v1"}))
}

// A lock an older ct wrote pins each version of k8s on its own commit. With
// --locked, the render loads two versions and says to run ct lock; ct lock
// (without --update) then selects one version with no download, and the
// locked render works.
func TestLock_UpgradesOldLockWithTwoVersions(t *testing.T) {
	remote := useFakeRemote(t, selRemote())
	dir := writeProject(t, selMain, nil)
	_, err := runCmd(t, "lock", dir)
	require.NoError(t, err)

	// What an older ct wrote: k8s@v1.33.2 on its own commit, no selection.
	c, err := newPackageCache()
	require.NoError(t, err)
	oldDir, oldCommit, err := c.Fetch("https://github.com/acme/k8s@v1.33.2")
	require.NoError(t, err)
	oldHash, err := lock.HashDir(oldDir)
	require.NoError(t, err)
	f, err := lock.Read(dir)
	require.NoError(t, err)
	p := f.Find("https://github.com/acme/k8s@v1.33.2")
	p.Commit, p.Hash, p.Selected = oldCommit, oldHash, ""
	require.NoError(t, f.Write(dir))
	written, _ := os.ReadFile(filepath.Join(dir, lock.FileName))
	require.Contains(t, string(written), `"lockVersion": 1`)

	_, err = runCmd(t, "template", "demo", dir, "--locked")
	var list diag.List
	require.ErrorAs(t, err, &list)
	assert.Equal(t, diag.CodeVersionConflict, list[0].Code)
	assert.Contains(t, list[0].Hint, "run `ct lock`")

	remote.mu.Lock()
	before := remote.fetches
	remote.mu.Unlock()
	_, err = runCmd(t, "lock", dir)
	require.NoError(t, err)
	assert.Equal(t, before, remote.fetches, "every version is in the cache already")
	f, err = lock.Read(dir)
	require.NoError(t, err)
	assert.Equal(t, 2, f.LockVersion)
	assert.Equal(t, "v1.35.0", f.Find("https://github.com/acme/k8s@v1.33.2").Selected)

	out, err := runCmd(t, "template", "demo", dir, "--locked")
	require.NoError(t, err)
	assert.Contains(t, out, "name: k8s-1.35.0-1.35.0")
}

// A directory package (github.com/acme/crds/gw, tags gw/v1.2.1 and
// gw/v1.3.0) asked for at v1.2.1 by a factory and at v1.3.0 by main.ct:
// ct lock selects v1.3.0, the locked render uses it, vendor keeps one copy.
func TestLock_DirectoryPackageSelectionTemplateVendor(t *testing.T) {
	useFakeRemote(t, map[string]string{
		"acme/factory@v1.0.0":    `export { gw as fgw } from "github.com/acme/crds/gw@v1.2.1";`,
		"acme/crds/gw@gw/v1.2.1": `export const gw = "gw-1.2.1";`,
		"acme/crds/gw@gw/v1.3.0": `export const gw = "gw-1.3.0";`,
	})
	dir := writeProject(t, `import { fgw } from "github.com/acme/factory@v1.0.0";
import { gw } from "github.com/acme/crds/gw@v1.3.0";
__ct_resources.push({ apiVersion: "v1", kind: "ConfigMap", metadata: { name: fgw + "-" + gw } });
`, map[string]string{"values.json": `{}`})

	_, err := runCmd(t, "template", "demo", dir)
	assert.Equal(t, diag.CodeVersionConflict, diagCode(t, err))

	_, err = runCmd(t, "lock", dir)
	require.NoError(t, err)
	f, err := lock.Read(dir)
	require.NoError(t, err)
	old := f.Find("https://github.com/acme/crds/gw@v1.2.1")
	require.NotNil(t, old)
	assert.Equal(t, "v1.3.0", old.Selected)
	assert.Equal(t, f.Find("https://github.com/acme/crds/gw@v1.3.0").Commit, old.Commit)

	out, err := runCmd(t, "template", "demo", dir, "--locked")
	require.NoError(t, err)
	assert.Contains(t, out, "name: gw-1.3.0-gw-1.3.0")

	_, err = runCmdV(t, "vendor", dir)
	require.NoError(t, err)
	vendored := filepath.Join(dir, "vendor", "github.com", "acme", "crds", "gw@v1.3.0")
	assert.FileExists(t, filepath.Join(vendored, "index.ts"))
	assert.NoDirExists(t, filepath.Join(dir, "vendor", "github.com", "acme", "crds", "gw@v1.2.1"))

	offlineCache(t)
	out, err = runCmd(t, "template", "demo", dir, "--locked", "--offline")
	require.NoError(t, err)
	assert.Contains(t, out, "name: gw-1.3.0-gw-1.3.0")
}
