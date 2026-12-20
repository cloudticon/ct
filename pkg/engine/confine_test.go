package engine_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/cloudticon/ct/pkg/cache"
	"github.com/cloudticon/ct/pkg/diag"
	"github.com/cloudticon/ct/pkg/engine"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const secretMarker = "TOP-SECRET-FROM-OUTSIDE"

// project creates <tmp>/outside.json (holding secretMarker) and the project
// directory <tmp>/project with the given files.
func project(t *testing.T, files map[string]string) (dir, outside string) {
	t.Helper()
	root := t.TempDir()
	outside = filepath.Join(root, "outside.json")
	require.NoError(t, os.WriteFile(outside, []byte(`{"secret": "`+secretMarker+`"}`), 0o644))
	dir = filepath.Join(root, "project")
	for name, body := range files {
		writeTS(t, dir, name, body)
	}
	return dir, outside
}

func bundleErr(t *testing.T, dir string) diag.List {
	t.Helper()
	tr := engine.NewTranspiler(dir)
	js, err := tr.Bundle(filepath.Join(dir, "main.ct"))
	assert.NotContains(t, js, secretMarker)
	var list diag.List
	require.ErrorAs(t, err, &list)
	assert.NotContains(t, string(diag.JSON(list)), secretMarker)
	return list
}

func assertCode(t *testing.T, list diag.List, code string) {
	t.Helper()
	require.NotEmpty(t, list)
	assert.Equal(t, code, list[0].Code, list.Error())
}

func TestBundle_RejectsParentImport(t *testing.T) {
	dir, _ := project(t, map[string]string{"main.ct": `import o from "../outside.json"; console.log(o);`})
	list := bundleErr(t, dir)
	assertCode(t, list, diag.CodeImportOutsidePackage)
	assert.Equal(t, "main.ct", list[0].File)
	assert.Equal(t, 1, list[0].Line)
}

func TestBundle_RejectsAbsoluteImport(t *testing.T) {
	dir, outside := project(t, nil)
	writeTS(t, dir, "main.ct", `import o from "`+filepath.ToSlash(outside)+`"; console.log(o);`)
	assertCode(t, bundleErr(t, dir), diag.CodeImportOutsidePackage)
}

func TestBundle_RejectsSymlinkOutside(t *testing.T) {
	dir, outside := project(t, map[string]string{"main.ct": `import o from "./x.json"; console.log(o);`})
	require.NoError(t, os.Symlink(outside, filepath.Join(dir, "x.json")))
	assertCode(t, bundleErr(t, dir), diag.CodeImportOutsidePackage)
}

func TestBundle_RejectsSymlinkedEntry(t *testing.T) {
	root := t.TempDir()
	real := filepath.Join(root, "elsewhere.ct")
	require.NoError(t, os.WriteFile(real, []byte(`console.log("`+secretMarker+`")`), 0o644))
	dir := filepath.Join(root, "project")
	require.NoError(t, os.MkdirAll(dir, 0o755))
	require.NoError(t, os.Symlink(real, filepath.Join(dir, "main.ct")))
	assertCode(t, bundleErr(t, dir), diag.CodeImportOutsidePackage)
}

func TestBundle_IgnoresParentTsconfig(t *testing.T) {
	root := t.TempDir()
	writeTS(t, root, "tsconfig.json", `{"compilerOptions": {"baseUrl": ".", "paths": {"lib": ["./outside.ts"]}}}`)
	writeTS(t, root, "outside.ts", `export const s = "`+secretMarker+`";`)
	dir := filepath.Join(root, "project")
	writeTS(t, dir, "main.ct", `import { s } from "lib"; console.log(s);`)
	assertCode(t, bundleErr(t, dir), diag.CodeImport)
}

func TestBundle_RejectsParentNodeModules(t *testing.T) {
	root := t.TempDir()
	writeTS(t, root, "node_modules/lodash/index.js", `module.exports = "`+secretMarker+`";`)
	dir := filepath.Join(root, "project")
	writeTS(t, dir, "main.ct", `import l from "lodash"; console.log(l);`)
	list := bundleErr(t, dir)
	assertCode(t, list, diag.CodeImport)
	assert.Contains(t, list[0].Hint, "npm")
}

func TestBundle_RejectsUnknownFileType(t *testing.T) {
	dir, _ := project(t, map[string]string{
		"main.ct": `import a from "./a.txt"; console.log(a);`,
		"a.txt":   secretMarker,
	})
	assertCode(t, bundleErr(t, dir), diag.CodeImportOutsidePackage)
}

func TestBundle_AllowsProjectInternalImports(t *testing.T) {
	dir, _ := project(t, map[string]string{
		"main.ct":   `import { x } from "./lib/x"; import d from "./data.json"; console.log(x, d.v);`,
		"lib/x.ts":  `import { y } from "../lib2/y"; export const x = y + 1;`,
		"lib2/y.ts": `export const y = 41;`,
		"data.json": `{"v": "ok"}`,
	})
	_, err := engine.NewTranspiler(dir).Bundle(filepath.Join(dir, "main.ct"))
	require.NoError(t, err)
}

func TestBundle_PackageCannotReachAnotherPackage(t *testing.T) {
	t.Setenv("CT_CACHE_DIR", "")
	cacheDir := t.TempDir()
	pkg := filepath.Join(cacheDir, "github.com", "a", "lib@v1")
	writeTS(t, pkg, "index.ts", `import { s } from "./inner/s"; export const v = s;`)
	writeTS(t, pkg, "inner/s.ts", `export const s = "fine";`)
	other := filepath.Join(cacheDir, "github.com", "b", "other@v1")
	writeTS(t, other, "index.ts", `export const s = "`+secretMarker+`";`)

	dir := t.TempDir()
	writeTS(t, dir, "main.ct", `import { v } from "github.com/a/lib@v1"; console.log(v);`)
	tr := engine.NewTranspiler(dir)
	tr.Cache = &cache.Cache{Dir: cacheDir}
	js, err := tr.Bundle(filepath.Join(dir, "main.ct"))
	require.NoError(t, err)
	assert.Contains(t, js, "fine")

	writeTS(t, pkg, "index.ts", `import { s } from "../../b/other@v1/index"; export const v = s;`)
	tr = engine.NewTranspiler(dir)
	tr.Cache = &cache.Cache{Dir: cacheDir}
	_, err = tr.Bundle(filepath.Join(dir, "main.ct"))
	var list diag.List
	require.ErrorAs(t, err, &list)
	assertCode(t, list, diag.CodeImportOutsidePackage)
}

// On Windows the entry point is C:\...\main.ct: it starts with a letter, so
// it reaches the bare-import hook, which must leave entry points to esbuild.
func TestBundle_DriveLetterEntryIsNotABareImport(t *testing.T) {
	dir := t.TempDir()
	texts := engine.NewTranspiler(dir).BuildErrors(`C:\proj\main.ct`, dir)
	for _, text := range texts {
		assert.NotRegexp(t, `^(url-resolver|confine): `, text, "a ct plugin rejected the entry point")
	}
}

func TestBundle_RootCoversParentOfProject(t *testing.T) {
	repo := t.TempDir()
	writeTS(t, repo, "lib/x.ts", `export const x = "shared";`)
	writeTS(t, repo, "deploy/main.ct", `import { x } from "../lib/x"; console.log(x);`)
	tr := engine.NewTranspiler(filepath.Join(repo, "deploy"))
	tr.Root = repo
	js, err := tr.Bundle(filepath.Join(repo, "deploy", "main.ct"))
	require.NoError(t, err)
	assert.Contains(t, js, "shared")
}

func TestBundle_PackageSubPathWithBackslashDotDot(t *testing.T) {
	cacheDir := t.TempDir()
	writeTS(t, filepath.Join(cacheDir, "github.com", "a", "lib@v1"), "index.ts", `export const v = 1;`)
	dir := t.TempDir()
	writeTS(t, dir, "main.ct", `import { v } from "github.com/a/lib@v1/..\\..\\b"; console.log(v);`)
	tr := engine.NewTranspiler(dir)
	tr.Cache = &cache.Cache{Dir: cacheDir}
	_, err := tr.Bundle(filepath.Join(dir, "main.ct"))
	var list diag.List
	require.ErrorAs(t, err, &list)
	assert.Contains(t, list[0].Message, "leaves its package")
}
