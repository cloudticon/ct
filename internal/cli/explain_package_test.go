package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cloudticon/ct/pkg/cache"
	"github.com/cloudticon/ct/pkg/lock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const explainPkgSource = `const factory = (def: any, fn: any) =>
  Object.assign((a: any) => fn(a), { inputSchema: def, _isCtFactory: true });
const web = factory({ type: "object", properties: {
  name: { type: "string" },
  replicas: { type: "integer", optional: true, default: 1, description: "Number\n of pods." },
} }, () => 1);
export const app = { web };
export const ports = factory({ type: "array", items: { type: "integer" } }, () => 1);
export function merge() {}
`

func writeExplainPkg(t *testing.T, dir, src string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(dir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "index.ct"), []byte(src), 0o644))
}

// cachedExplainPkg runs the test in an empty directory with
// github.com/o/r@v1 in the package cache and no way to download.
func cachedExplainPkg(t *testing.T) (dir string) {
	t.Helper()
	cacheDir := t.TempDir()
	t.Setenv("CT_CACHE_DIR", cacheDir)
	t.Chdir(t.TempDir())
	stubPackageCache(t, cacheDir, func(ref *cache.PackageRef, _, _ string) (string, error) {
		t.Errorf("downloaded %s", ref.Display())
		return "", os.ErrNotExist
	})
	dir = filepath.Join(cacheDir, "github.com/o/r@v1")
	writeExplainPkg(t, dir, explainPkgSource)
	return dir
}

func stubPackageCache(t *testing.T, dir string, fetch func(*cache.PackageRef, string, string) (string, error)) {
	t.Helper()
	old := newPackageCache
	newPackageCache = func() (*cache.Cache, error) { return &cache.Cache{Dir: dir, Fetcher: fetch}, nil }
	t.Cleanup(func() { newPackageCache = old })
}

func TestExplainPackage_ListsExports(t *testing.T) {
	dir := cachedExplainPkg(t)
	out, err := runExplainCmd(t, "github.com/o/r@v1")
	require.NoError(t, err)
	assert.Equal(t, strings.ReplaceAll(`PACKAGE:    github.com/o/r@v1
SOURCE:     DIR

EXPORTS:
  app        object    DIR/index.ct:7
    app.web  factory   DIR/index.ct:3
  merge      function  DIR/index.ct:9
  ports      factory   DIR/index.ct:8
`, "DIR", dir), out)
}

func TestExplainPackage_FactoryOptions(t *testing.T) {
	dir := cachedExplainPkg(t)
	out, err := runExplainCmd(t, "https://github.com/o/r@v1", "app.web")
	require.NoError(t, err)
	assert.Equal(t, strings.ReplaceAll(`PACKAGE:    github.com/o/r@v1
EXPORT:     app.web <factory>
SOURCE:     DIR/index.ct:3

OPTIONS:
  NAME      TYPE     REQUIRED  DEFAULT  DESCRIPTION
  name      string   yes       -        -
  replicas  integer  no        1        Number of pods.
`, "DIR", dir), out)
}

func TestExplainPackage_OtherExports(t *testing.T) {
	dir := cachedExplainPkg(t)
	for name, want := range map[string]string{
		"merge": "EXPORT:     merge <function>\nSOURCE:     DIR/index.ct:9\n",
		"app":   "EXPORT:     app <object>\nSOURCE:     DIR/index.ct:7\n\nMEMBERS:\n  app.web  factory  DIR/index.ct:3\n",
		"ports": "EXPORT:     ports <factory>\nSOURCE:     DIR/index.ct:8\nINPUT:      integer[]\n",
	} {
		out, err := runExplainCmd(t, "github.com/o/r@v1", name)
		require.NoError(t, err)
		assert.Equal(t, "PACKAGE:    github.com/o/r@v1\n"+strings.ReplaceAll(want, "DIR", dir), out)
	}
}

func TestExplainPackage_JSON(t *testing.T) {
	dir := cachedExplainPkg(t)
	decode := func(args ...string) (doc map[string]any) {
		out, err := runExplainCmd(t, append(args, "-o", "json")...)
		require.NoError(t, err)
		dec := json.NewDecoder(bytes.NewBufferString(out))
		require.NoError(t, dec.Decode(&doc))
		assert.False(t, dec.More(), "a single JSON document")
		return doc
	}
	file := filepath.Join(dir, "index.ct")
	name := map[string]any{"name": "name", "type": "string", "required": true}
	replicas := map[string]any{"name": "replicas", "type": "integer", "required": false,
		"default": 1.0, "description": "Number\n of pods."}
	web := map[string]any{"name": "app.web", "kind": "factory", "file": file, "line": 3.0,
		"input": "object", "options": []any{name, replicas}}

	list := decode("github.com/o/r@v1")
	assert.Equal(t, "github.com/o/r@v1", list["package"])
	assert.Equal(t, dir, list["source"])
	exports := list["exports"].([]any)
	require.Len(t, exports, 3)
	assert.Equal(t, map[string]any{"name": "app", "kind": "object", "file": file, "line": 7.0,
		"members": []any{web}}, exports[0])

	web["package"] = "github.com/o/r@v1"
	assert.Equal(t, web, decode("github.com/o/r@v1", "app.web"))
}

func TestExplainPackage_UnknownExportSuggestsClosest(t *testing.T) {
	cachedExplainPkg(t)
	code, out := execExit(t, "explain", "github.com/o/r@v1", "app.wbe")
	assert.Equal(t, ExitCodeUsage, code)
	assert.Contains(t, out, `package github.com/o/r@v1 has no export "app.wbe" [import]`)
	assert.Contains(t, out, `did you mean "app.web"?`)
}

func TestExplainPackage_WrongUse(t *testing.T) {
	cachedExplainPkg(t)
	for name, tc := range map[string]struct {
		args []string
		want string
	}{
		"kind with an export":      {[]string{"Pod", "spec"}, `"Pod" is not a package address`},
		"package with api version": {[]string{"github.com/o/r@v1", "--api-version", "v1"}, "--api-version is for Kubernetes kinds"},
		"empty export":             {[]string{"github.com/o/r@v1", ""}, "the export name is empty"},
		"incomplete address":       {[]string{"github.com/o"}, "invalid package URL"},
	} {
		t.Run(name, func(t *testing.T) {
			cmd := newExplainCmd()
			cmd.SilenceErrors, cmd.SilenceUsage = true, true
			cmd.SetArgs(tc.args)
			err := cmd.Execute()
			require.ErrorContains(t, err, tc.want)
			assert.Equal(t, ExitCodeUsage, ExitCode(err))
		})
	}
}

func TestExplainPackage_DownloadsLikeAnImport(t *testing.T) {
	cacheDir := t.TempDir()
	t.Setenv("CT_CACHE_DIR", cacheDir)
	t.Chdir(t.TempDir())
	fetched := 0
	stubPackageCache(t, cacheDir, func(_ *cache.PackageRef, _, dir string) (string, error) {
		fetched++
		writeExplainPkg(t, dir, explainPkgSource)
		return "", nil
	})
	for range 2 {
		out, err := runExplainCmd(t, "github.com/o/r@v1", "merge")
		require.NoError(t, err)
		assert.Contains(t, out, filepath.Join(cacheDir, "github.com/o/r@v1", "index.ct")+":9")
	}
	assert.Equal(t, 1, fetched)
}

func TestExplainPackage_DownloadFailureIsNotUsage(t *testing.T) {
	cacheDir := t.TempDir()
	t.Setenv("CT_CACHE_DIR", cacheDir)
	t.Chdir(t.TempDir())
	stubPackageCache(t, cacheDir, func(*cache.PackageRef, string, string) (string, error) {
		return "", os.ErrPermission
	})
	code, out := execExit(t, "explain", "github.com/o/r@v1")
	assert.Equal(t, ExitCodeError, code)
	assert.Contains(t, out, "cannot download package github.com/o/r@v1")
	assert.NotContains(t, out, "<package>")
}

// A package pinned in ./ct.lock is read at its pin; one that is not pinned
// comes from the cache, so it can be looked at before it is imported.
func TestExplainPackage_FollowsLock(t *testing.T) {
	dir := cachedExplainPkg(t)
	const commit = "0123456789012345678901234567890123456789"
	pinned := filepath.Join(filepath.Dir(dir), "r@"+commit)
	writeExplainPkg(t, pinned, "export const pinned = 1;")
	hash, err := lock.HashDir(pinned)
	require.NoError(t, err)

	f := &lock.File{CT: version, Packages: []lock.Package{{URL: "https://github.com/o/other@v1", Commit: commit, Hash: hash}}}
	require.NoError(t, f.Write("."))
	out, err := runExplainCmd(t, "github.com/o/r@v1", "merge")
	require.NoError(t, err)
	assert.Contains(t, out, dir)

	f.Packages[0].URL = "https://github.com/o/r@v1"
	require.NoError(t, f.Write("."))
	out, err = runExplainCmd(t, "github.com/o/r@v1")
	require.NoError(t, err)
	assert.Contains(t, out, "pinned  constant  "+filepath.Join(pinned, "index.ct")+":1")
}
