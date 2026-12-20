package engine_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/cloudticon/ct/pkg/cache"
	"github.com/cloudticon/ct/pkg/diag"
	"github.com/cloudticon/ct/pkg/engine"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBundle_SimpleTS(t *testing.T) {
	dir := t.TempDir()
	entry := filepath.Join(dir, "main.ts")
	err := os.WriteFile(entry, []byte(`console.log(42 as number);`), 0644)
	require.NoError(t, err)

	tr := engine.NewTranspiler("")
	js, err := tr.Bundle(entry)
	require.NoError(t, err)
	assert.Contains(t, js, "42")
	assert.NotContains(t, js, "as number")
}

func TestBundle_CtFileAsTS(t *testing.T) {
	dir := t.TempDir()
	entry := filepath.Join(dir, "main.ct")
	err := os.WriteFile(entry, []byte(`const x: number = 42; console.log(x);`), 0644)
	require.NoError(t, err)

	tr := engine.NewTranspiler("")
	js, err := tr.Bundle(entry)
	require.NoError(t, err)
	assert.Contains(t, js, "42")
	assert.NotContains(t, js, ": number")
}

func TestBundle_InvalidTS(t *testing.T) {
	dir := t.TempDir()
	entry := filepath.Join(dir, "main.ts")
	err := os.WriteFile(entry, []byte(`this is not valid { typescript`), 0644)
	require.NoError(t, err)

	tr := engine.NewTranspiler("")
	_, err = tr.Bundle(entry)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "main.ts:1:6")
	assert.Contains(t, err.Error(), "[syntax]")
}

func TestBundle_IIFEFormat(t *testing.T) {
	dir := t.TempDir()
	entry := filepath.Join(dir, "main.ts")
	err := os.WriteFile(entry, []byte(`const x = 1;`), 0644)
	require.NoError(t, err)

	tr := engine.NewTranspiler("")
	js, err := tr.Bundle(entry)
	require.NoError(t, err)

	assert.Contains(t, js, "()")
}

func setupFakeCache(t *testing.T, host, owner, repo, version string) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)

	cacheVersion := version
	if cacheVersion == "" {
		cacheVersion = "_default"
	}
	pkgDir := filepath.Join(home, ".ct", "cache", host, owner, repo+"@"+cacheVersion)
	require.NoError(t, os.MkdirAll(pkgDir, 0o755))
	return pkgDir
}

func writeTS(t *testing.T, dir, name, content string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644))
}

func TestBundle_BareGitImport(t *testing.T) {
	pkgDir := setupFakeCache(t, "github.com", "someone", "my-pkg", "")
	writeTS(t, pkgDir, "index.ts", `export const hello = "world";`)

	dir := t.TempDir()
	entry := filepath.Join(dir, "main.ts")
	require.NoError(t, os.WriteFile(entry, []byte(`
import { hello } from "github.com/someone/my-pkg";
console.log(hello);
`), 0o644))

	tr := engine.NewTranspiler("")
	js, err := tr.Bundle(entry)
	require.NoError(t, err)
	assert.Contains(t, js, "world")
}

func TestBundle_BareGitImportWithVersion(t *testing.T) {
	pkgDir := setupFakeCache(t, "github.com", "someone", "my-pkg", "v1.0.0")
	writeTS(t, pkgDir, "index.ts", `export const hello = "versioned";`)

	dir := t.TempDir()
	entry := filepath.Join(dir, "main.ts")
	require.NoError(t, os.WriteFile(entry, []byte(`
import { hello } from "github.com/someone/my-pkg@v1.0.0";
console.log(hello);
`), 0o644))

	tr := engine.NewTranspiler("")
	js, err := tr.Bundle(entry)
	require.NoError(t, err)
	assert.Contains(t, js, "versioned")
}

func TestBundle_BareGitImportSubpathFile(t *testing.T) {
	pkgDir := setupFakeCache(t, "github.com", "someone", "my-pkg", "")
	writeTS(t, pkgDir, "index.ts", `export const root = true;`)
	writeTS(t, pkgDir, "lib/helpers.ts", `export const helper = "from-file";`)

	dir := t.TempDir()
	entry := filepath.Join(dir, "main.ts")
	require.NoError(t, os.WriteFile(entry, []byte(`
import { helper } from "github.com/someone/my-pkg/lib/helpers";
console.log(helper);
`), 0o644))

	tr := engine.NewTranspiler("")
	js, err := tr.Bundle(entry)
	require.NoError(t, err)
	assert.Contains(t, js, "from-file")
}

func TestBundle_BareGitImportSubpathIndex(t *testing.T) {
	pkgDir := setupFakeCache(t, "github.com", "someone", "my-pkg", "")
	writeTS(t, pkgDir, "index.ts", `export const root = true;`)
	writeTS(t, pkgDir, "lib/utils/index.ts", `export const util = "from-index";`)

	dir := t.TempDir()
	entry := filepath.Join(dir, "main.ts")
	require.NoError(t, os.WriteFile(entry, []byte(`
import { util } from "github.com/someone/my-pkg/lib/utils";
console.log(util);
`), 0o644))

	tr := engine.NewTranspiler("")
	js, err := tr.Bundle(entry)
	require.NoError(t, err)
	assert.Contains(t, js, "from-index")
}

func TestBundle_BareGitImportVersionedSubpath(t *testing.T) {
	pkgDir := setupFakeCache(t, "github.com", "someone", "my-pkg", "master")
	writeTS(t, pkgDir, "index.ts", `export const root = true;`)
	writeTS(t, pkgDir, "apps/v1.ts", `export const app = "v1-app";`)

	dir := t.TempDir()
	entry := filepath.Join(dir, "main.ts")
	require.NoError(t, os.WriteFile(entry, []byte(`
import { app } from "github.com/someone/my-pkg@master/apps/v1";
console.log(app);
`), 0o644))

	tr := engine.NewTranspiler("")
	js, err := tr.Bundle(entry)
	require.NoError(t, err)
	assert.Contains(t, js, "v1-app")
}

func TestBundle_URLImportWithoutVersion(t *testing.T) {
	pkgDir := setupFakeCache(t, "github.com", "cloudticon", "k8s", "")
	writeTS(t, pkgDir, "index.ts", `export const k8s = "no-version";`)

	dir := t.TempDir()
	entry := filepath.Join(dir, "main.ts")
	require.NoError(t, os.WriteFile(entry, []byte(`
import { k8s } from "https://github.com/cloudticon/k8s";
console.log(k8s);
`), 0o644))

	tr := engine.NewTranspiler("")
	js, err := tr.Bundle(entry)
	require.NoError(t, err)
	assert.Contains(t, js, "no-version")
}

func TestBundle_CtEntryPoint(t *testing.T) {
	pkgDir := setupFakeCache(t, "github.com", "someone", "ct-pkg", "")
	writeTS(t, pkgDir, "index.ct", `export const greeting = "from-ct";`)

	dir := t.TempDir()
	entry := filepath.Join(dir, "main.ts")
	require.NoError(t, os.WriteFile(entry, []byte(`
import { greeting } from "github.com/someone/ct-pkg";
console.log(greeting);
`), 0o644))

	tr := engine.NewTranspiler("")
	js, err := tr.Bundle(entry)
	require.NoError(t, err)
	assert.Contains(t, js, "from-ct")
}

func TestBundle_CtEntryPointURL(t *testing.T) {
	pkgDir := setupFakeCache(t, "github.com", "someone", "ct-pkg", "v2")
	writeTS(t, pkgDir, "index.ct", `export const greeting = "ct-url";`)

	dir := t.TempDir()
	entry := filepath.Join(dir, "main.ts")
	require.NoError(t, os.WriteFile(entry, []byte(`
import { greeting } from "https://github.com/someone/ct-pkg@v2";
console.log(greeting);
`), 0o644))

	tr := engine.NewTranspiler("")
	js, err := tr.Bundle(entry)
	require.NoError(t, err)
	assert.Contains(t, js, "ct-url")
}

func TestBundle_CtSubpathFile(t *testing.T) {
	pkgDir := setupFakeCache(t, "github.com", "someone", "ct-pkg", "")
	writeTS(t, pkgDir, "index.ts", `export const root = true;`)
	writeTS(t, pkgDir, "lib/helpers.ct", `export const helper = "ct-helper";`)

	dir := t.TempDir()
	entry := filepath.Join(dir, "main.ts")
	require.NoError(t, os.WriteFile(entry, []byte(`
import { helper } from "github.com/someone/ct-pkg/lib/helpers";
console.log(helper);
`), 0o644))

	tr := engine.NewTranspiler("")
	js, err := tr.Bundle(entry)
	require.NoError(t, err)
	assert.Contains(t, js, "ct-helper")
}

func TestBundle_CtSubpathIndex(t *testing.T) {
	pkgDir := setupFakeCache(t, "github.com", "someone", "ct-pkg", "")
	writeTS(t, pkgDir, "index.ts", `export const root = true;`)
	writeTS(t, pkgDir, "lib/utils/index.ct", `export const util = "ct-index";`)

	dir := t.TempDir()
	entry := filepath.Join(dir, "main.ts")
	require.NoError(t, os.WriteFile(entry, []byte(`
import { util } from "github.com/someone/ct-pkg/lib/utils";
console.log(util);
`), 0o644))

	tr := engine.NewTranspiler("")
	js, err := tr.Bundle(entry)
	require.NoError(t, err)
	assert.Contains(t, js, "ct-index")
}

func TestBundle_RejectsAsyncFunction(t *testing.T) {
	dir := t.TempDir()
	entry := filepath.Join(dir, "main.ct")
	err := os.WriteFile(entry, []byte("async function fetchData() {\n  return \"data\";\n}\n"), 0644)
	require.NoError(t, err)

	tr := engine.NewTranspiler("")
	_, err = tr.Bundle(entry)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "async")
	assert.Contains(t, err.Error(), "main.ct:1:1")
}

func TestBundle_RejectsAwait(t *testing.T) {
	dir := t.TempDir()
	entry := filepath.Join(dir, "main.ct")
	err := os.WriteFile(entry, []byte("const x = 1;\nconst data = await fetch(\"http://example.com\");\n"), 0644)
	require.NoError(t, err)

	tr := engine.NewTranspiler("")
	_, err = tr.Bundle(entry)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "await")
	assert.Contains(t, err.Error(), "main.ct:2:14")
}

func TestBundle_RejectsAsyncArrow(t *testing.T) {
	dir := t.TempDir()
	entry := filepath.Join(dir, "main.ct")
	err := os.WriteFile(entry, []byte("const fn = async () => {};\n"), 0644)
	require.NoError(t, err)

	tr := engine.NewTranspiler("")
	_, err = tr.Bundle(entry)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "async")
}

func TestBundle_AllowsSyncCode(t *testing.T) {
	dir := t.TempDir()
	entry := filepath.Join(dir, "main.ct")
	err := os.WriteFile(entry, []byte("const data = \"synchronous code\";\nconsole.log(data);\n"), 0644)
	require.NoError(t, err)

	tr := engine.NewTranspiler("")
	js, err := tr.Bundle(entry)
	assert.NoError(t, err)
	assert.Contains(t, js, "synchronous")
}

func TestBundle_RejectsAsyncInImportedFile(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(
		filepath.Join(dir, "helper.ts"),
		[]byte("export async function load() { return 1; }\n"),
		0644,
	))
	entry := filepath.Join(dir, "main.ct")
	require.NoError(t, os.WriteFile(entry, []byte("import { load } from \"./helper\";\nload();\n"), 0644))

	tr := engine.NewTranspiler("")
	_, err := tr.Bundle(entry)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "async")
	assert.Contains(t, err.Error(), "helper.ts")
}

func TestBundle_TsPreferedOverCt(t *testing.T) {
	pkgDir := setupFakeCache(t, "github.com", "someone", "both-pkg", "")
	writeTS(t, pkgDir, "index.ts", `export const entry = "ts-wins";`)
	writeTS(t, pkgDir, "index.ct", `export const entry = "ct-loses";`)

	dir := t.TempDir()
	entry := filepath.Join(dir, "main.ts")
	require.NoError(t, os.WriteFile(entry, []byte(`
import { entry } from "github.com/someone/both-pkg";
console.log(entry);
`), 0o644))

	tr := engine.NewTranspiler("")
	js, err := tr.Bundle(entry)
	require.NoError(t, err)
	assert.Contains(t, js, "ts-wins")
}

func TestBundle_AsyncWordsInCommentsStringsAndNamesAreFine(t *testing.T) {
	dir := t.TempDir()
	entry := filepath.Join(dir, "main.ct")
	require.NoError(t, os.WriteFile(entry, []byte(`// we never await anything here
/* async is mentioned in a comment */
const name = "async-worker";
const awaitingApproval = true;
const tpl = `+"`await ${name}`"+`;
function* gen() { yield 1; }
console.log(name, awaitingApproval, tpl, [...gen()]);
`), 0o644))

	_, err := engine.NewTranspiler(dir).Bundle(entry)
	require.NoError(t, err)
}

func TestBundle_ResolvesRelativeImportsWithoutExtension(t *testing.T) {
	dir := t.TempDir()
	writeTS(t, dir, "lib/helper.ct", `export const helper = () => "from-ct";`)
	writeTS(t, dir, "lib/util/index.ts", `export const util = () => "from-index";`)
	entry := filepath.Join(dir, "main.ct")
	require.NoError(t, os.WriteFile(entry, []byte(`import { helper } from "./lib/helper";
import { util } from "./lib/util";
console.log(helper(), util());
`), 0o644))

	js, err := engine.NewTranspiler(dir).Bundle(entry)
	require.NoError(t, err)
	assert.Contains(t, js, "from-ct")
	assert.Contains(t, js, "from-index")
}

func TestBundle_ReportsUnresolvedImportsWithHints(t *testing.T) {
	dir := t.TempDir()
	entry := filepath.Join(dir, "main.ct")
	require.NoError(t, os.WriteFile(entry, []byte(`import _ from "lodash";
import { x } from "./missing";
console.log(_, x);
`), 0o644))

	_, err := engine.NewTranspiler(dir).Bundle(entry)

	var list diag.List
	require.ErrorAs(t, err, &list)
	require.Len(t, list, 2)
	assert.Equal(t, diag.CodeImport, list[0].Code)
	assert.Equal(t, "main.ct", list[0].File)
	assert.Equal(t, 1, list[0].Line)
	assert.Contains(t, list[0].Hint, "doesn't use npm")
	assert.Equal(t, 2, list[1].Line)
	assert.Contains(t, list[1].Hint, "relative to the importing file")
}

func TestBundle_RelativeEntryPointAndProjectDir(t *testing.T) {
	dir := t.TempDir()
	writeTS(t, dir, "app/main.ct", `import { v } from "./v"; console.log(v);`)
	writeTS(t, dir, "app/v.ct", `export const v = "relative-ok";`)
	t.Chdir(dir)

	js, err := engine.NewTranspiler("app").Bundle(filepath.Join("app", "main.ct"))
	require.NoError(t, err)
	assert.Contains(t, js, "relative-ok")
}

func TestBundle_RefreshPackagesInvalidatesCacheOncePerBundle(t *testing.T) {
	// invalid.invalid never resolves, so the re-download fails fast offline.
	pkgDir := setupFakeCache(t, "invalid.invalid", "someone", "fresh", "main")
	writeTS(t, pkgDir, "index.ts", `export const v = "stale";`)

	dir := t.TempDir()
	entry := filepath.Join(dir, "main.ct")
	require.NoError(t, os.WriteFile(entry, []byte(`import { v } from "invalid.invalid/someone/fresh@main"; console.log(v);`), 0o644))

	tr := engine.NewTranspiler(dir)
	js, err := tr.Bundle(entry)
	require.NoError(t, err)
	assert.Contains(t, js, "stale", "cache is trusted by default")

	tr.RefreshPackages = true
	_, err = tr.Bundle(entry)
	require.Error(t, err, "the stale copy is dropped and a re-download is attempted")
	assert.NoDirExists(t, pkgDir)
}

func TestBundle_PackageSubPathCannotLeaveThePackage(t *testing.T) {
	pkgDir := setupFakeCache(t, "github.com", "someone", "pkg", "v1")
	writeTS(t, pkgDir, "index.ts", `export const ok = 1;`)
	writeTS(t, filepath.Dir(pkgDir), "secret.ts", `export const secret = "leaked";`)

	dir := t.TempDir()
	entry := filepath.Join(dir, "main.ct")
	require.NoError(t, os.WriteFile(entry, []byte(`import { secret } from "github.com/someone/pkg@v1/../secret"; console.log(secret);`), 0o644))

	_, err := engine.NewTranspiler(dir).Bundle(entry)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "leaves its package")
}

func TestBundle_SyntaxErrorNextToAsyncLikeNameIsASyntaxError(t *testing.T) {
	dir := t.TempDir()
	entry := filepath.Join(dir, "main.ct")
	require.NoError(t, os.WriteFile(entry, []byte("const o = { name: workerName asyncWorker: true };\n"), 0o644))

	_, err := engine.NewTranspiler(dir).Bundle(entry)

	var list diag.List
	require.ErrorAs(t, err, &list)
	assert.Equal(t, diag.CodeSyntax, list[0].Code)
	assert.Contains(t, list[0].Message, `Expected "}" but found "asyncWorker"`)
}

func TestBundle_RejectsEveryAsyncForm(t *testing.T) {
	for _, src := range []string{
		"async function f() {}",
		"const f = async () => 1;",
		"const x = await g();",
		"async function* gen() {}",
		"class A { async m() {} }",
	} {
		dir := t.TempDir()
		entry := filepath.Join(dir, "main.ct")
		require.NoError(t, os.WriteFile(entry, []byte(src+"\n"), 0o644))

		_, err := engine.NewTranspiler(dir).Bundle(entry)

		var list diag.List
		require.ErrorAs(t, err, &list, src)
		assert.Equal(t, diag.CodeAsync, list[0].Code, src)
	}
}

func TestDisplayPath_ProjectInsideCacheStaysRelative(t *testing.T) {
	pkgDir := setupFakeCache(t, "github.com", "acme", "infra", "v1")
	other := filepath.Join(filepath.Dir(filepath.Dir(pkgDir)), "cloudticon", "k8s@master", "resource.ts")

	assert.Equal(t, "main.ct", engine.DisplayPath(filepath.Join(pkgDir, "main.ct"), pkgDir))
	assert.Equal(t, "github.com/cloudticon/k8s@master/resource.ts", engine.DisplayPath(other, pkgDir))
}

func TestBundle_RefreshKeepsPackagesMarkedFresh(t *testing.T) {
	// A remote source importing its own repository: the CLI already
	// re-downloaded it, so refreshing must not delete it mid-bundle.
	pkgDir := setupFakeCache(t, "github.com", "acme", "infra", "v1")
	writeTS(t, pkgDir, "lib/x.ts", `export const x = "from-self";`)
	writeTS(t, pkgDir, "main.ct", `import { x } from "github.com/acme/infra@v1/lib/x"; console.log(x);`)

	tr := engine.NewTranspiler(pkgDir)
	tr.RefreshPackages = true
	tr.MarkFresh("https://github.com/acme/infra@v1")
	js, err := tr.Bundle(filepath.Join(pkgDir, "main.ct"))

	require.NoError(t, err)
	assert.Contains(t, js, "from-self")
	assert.DirExists(t, pkgDir)
}

func renderWithPackage(t *testing.T, pkgSrc string) error {
	t.Helper()
	pkgDir := setupFakeCache(t, "github.com", "acme", "infra", "v1")
	writeTS(t, pkgDir, "lib/web.ts", pkgSrc)

	dir := t.TempDir()
	entry := filepath.Join(dir, "main.ct")
	require.NoError(t, os.WriteFile(entry, []byte(`import { webApp } from "github.com/acme/infra@v1/lib/web";

webApp({ replcas: 3 });
`), 0o644))

	js, err := engine.NewTranspiler(dir).Bundle(entry)
	require.NoError(t, err)
	_, err = engine.Render(engine.ExecuteOpts{JSCode: js, SourceDir: dir})
	return err
}

func TestRender_PackageInputErrorPointsAtProjectCall(t *testing.T) {
	err := renderWithPackage(t, `
export function webApp(opts: any) {
  throw Object.assign(new Error("unknown option"), {
    code: "invalid-input", path: "replcas", hint: "did you mean replicas?",
  });
}
`)
	var list diag.List
	require.ErrorAs(t, err, &list)
	require.Len(t, list, 1)
	d := list[0]
	assert.Equal(t, "invalid-input", d.Code)
	assert.Equal(t, "replcas", d.Path)
	assert.Equal(t, "did you mean replicas?", d.Hint)
	assert.Equal(t, "unknown option", d.Message)
	assert.Equal(t, "main.ct", d.File)
	assert.Equal(t, 3, d.Line)
	require.NotEmpty(t, d.Stack)
	assert.Contains(t, d.Stack[0].File, "github.com/acme/infra@v1/lib/web.ts")
}

func TestRender_PlainPackageErrorStaysRuntime(t *testing.T) {
	err := renderWithPackage(t, `
export function webApp(opts: any) {
  throw new Error("boom");
}
`)
	var list diag.List
	require.ErrorAs(t, err, &list)
	require.Len(t, list, 1)
	d := list[0]
	assert.Equal(t, "runtime", d.Code)
	assert.Equal(t, "main.ct", d.File)
	var files []string
	for _, f := range d.Stack {
		files = append(files, f.File)
	}
	assert.Contains(t, strings.Join(files, " "), "github.com/acme/infra@v1/lib/web.ts", "package frame stays in the stack")
	assert.Contains(t, strings.Join(files, " "), "main.ct", "project frame is in the stack")
}

func TestBundle_MissingExportNamesPackageAndSuggests(t *testing.T) {
	pkgDir := setupFakeCache(t, "github.com", "acme", "factories", "master")
	writeTS(t, pkgDir, "index.ct", `export * from "./web";
export const dbApp = 1;`)
	writeTS(t, pkgDir, "web.ct", `export const webApp = 1;`)

	dir := t.TempDir()
	entry := filepath.Join(dir, "main.ct")
	require.NoError(t, os.WriteFile(entry, []byte(`import { webbApp } from "github.com/acme/factories@master";
console.log(webbApp);
`), 0o644))

	_, err := engine.NewTranspiler(dir).Bundle(entry)

	var list diag.List
	require.ErrorAs(t, err, &list)
	require.Len(t, list, 1)
	d := list[0]
	assert.Equal(t, diag.CodeImport, d.Code)
	assert.Equal(t, `package github.com/acme/factories@master has no export "webbApp"`, d.Message)
	assert.NotContains(t, d.Message, ".ct/cache")
	assert.Contains(t, d.Hint, `did you mean "webApp"?`)
	assert.Contains(t, d.Hint, "exports: dbApp, webApp")
	assert.Equal(t, "main.ct", d.File)
	assert.Equal(t, 1, d.Line)
}

func TestBundle_UsesTranspilerCacheWithoutHome(t *testing.T) {
	t.Setenv("HOME", "")
	t.Setenv("CT_CACHE_DIR", "")
	cacheDir := t.TempDir()
	writeTS(t, filepath.Join(cacheDir, "github.com", "someone", "my-pkg@v1"), "index.ts", `export const hello = "from-cache";`)

	dir := t.TempDir()
	entry := filepath.Join(dir, "main.ct")
	writeTS(t, dir, "main.ct", `import { hello } from "github.com/someone/my-pkg@v1"; console.log(hello);`)

	tr := engine.NewTranspiler(dir)
	tr.Cache = &cache.Cache{Dir: cacheDir}
	js, err := tr.Bundle(entry)
	require.NoError(t, err)
	assert.Contains(t, js, "from-cache")
}

func TestBundle_ResolverErrorKeepsItsCode(t *testing.T) {
	dir := t.TempDir()
	writeTS(t, dir, "main.ct", `import { x } from "github.com/o/r@v1"; console.log(x);`)
	tr := engine.NewTranspiler(dir)
	tr.Resolve = func(url string) (string, error) {
		return "", diag.List{{Code: diag.CodeLockMismatch, Message: "package github.com/o/r@v1 is not pinned", Hint: "run `ct lock`"}}
	}
	_, err := tr.Bundle(filepath.Join(dir, "main.ct"))
	var list diag.List
	require.ErrorAs(t, err, &list)
	assert.Equal(t, diag.CodeLockMismatch, list[0].Code)
	assert.Equal(t, "run `ct lock`", list[0].Hint)
	assert.Equal(t, "main.ct", list[0].File)
}

func TestBundle_ResolverDirIsAPackageRoot(t *testing.T) {
	dir := t.TempDir()
	pkg := filepath.Join(dir, "vendor", "github.com", "o", "r@v1")
	writeTS(t, pkg, "index.ts", `import { y } from "./y"; export const x = y;`)
	writeTS(t, pkg, "y.ts", `export const y = "vendored";`)
	writeTS(t, dir, "main.ct", `import { x } from "github.com/o/r@v1"; console.log(x);`)
	tr := engine.NewTranspiler(dir)
	tr.Resolve = func(string) (string, error) { return pkg, nil }
	js, err := tr.Bundle(filepath.Join(dir, "main.ct"))
	require.NoError(t, err)
	assert.Contains(t, js, "vendored")
}

func TestDisplayPath_Vendored(t *testing.T) {
	base := t.TempDir()
	assert.Equal(t, "github.com/o/r@v1/index.ts",
		engine.DisplayPath(filepath.Join(base, "vendor", "github.com", "o", "r@v1", "index.ts"), base))
	assert.Equal(t, "vendor/notes.ts", engine.DisplayPath(filepath.Join(base, "vendor", "notes.ts"), base))
}

func dirPackageCache(t *testing.T, gatewayV1 string) *cache.Cache {
	t.Helper()
	return &cache.Cache{
		Dir: t.TempDir(),
		Fetcher: func(ref *cache.PackageRef, commit, dir string) (string, error) {
			// esbuild calls the fetcher on its own goroutines: no t.FailNow here.
			assert.Equal(t, "gateway-api/v1.2.1", ref.GitRef())
			for name, src := range map[string]string{
				filepath.Join("gateway-api", "v1.ts"): gatewayV1,
				filepath.Join("istio", "index.ts"):    `export const secret = "istio";`,
			} {
				if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755); err != nil {
					return "", err
				}
				if err := os.WriteFile(filepath.Join(dir, name), []byte(src), 0o644); err != nil {
					return "", err
				}
			}
			return "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", nil
		},
	}
}

func TestBundle_DirPackage(t *testing.T) {
	dir := t.TempDir()
	writeTS(t, dir, "main.ct", `import { httpRoute } from "github.com/cloudticon/crds/gateway-api@v1.2.1/v1"; console.log(httpRoute);`)
	tr := engine.NewTranspiler(dir)
	tr.Cache = dirPackageCache(t, `export const httpRoute = "HTTPRoute";`)
	js, err := tr.Bundle(filepath.Join(dir, "main.ct"))
	require.NoError(t, err)
	assert.Contains(t, js, "HTTPRoute")
}

func TestBundle_DirPackageCannotImportSiblingDir(t *testing.T) {
	dir := t.TempDir()
	writeTS(t, dir, "main.ct", `import { x } from "github.com/cloudticon/crds/gateway-api@v1.2.1/v1"; console.log(x);`)
	tr := engine.NewTranspiler(dir)
	c := dirPackageCache(t, `import { secret } from "../other@v1"; export const x = secret;`)
	// A package installed next to the directory package in the cache: it exists, but is not part of it.
	writeTS(t, filepath.Join(c.Dir, "github.com", "cloudticon", "crds", "other@v1"), "index.ts", `export const secret = "other";`)
	tr.Cache = c
	_, err := tr.Bundle(filepath.Join(dir, "main.ct"))
	require.Error(t, err)
	var list diag.List
	require.ErrorAs(t, err, &list)
	assert.Equal(t, diag.CodeImportOutsidePackage, list[0].Code)
}

// versionedCache serves each package version from files[ref.Display()].
func versionedCache(t *testing.T, files map[string]string) *cache.Cache {
	t.Helper()
	var mu sync.Mutex
	commits := map[string]string{} // one distinct commit per version
	return &cache.Cache{
		Dir: t.TempDir(),
		Fetcher: func(ref *cache.PackageRef, commit, dir string) (string, error) {
			// esbuild calls the fetcher on its own goroutines: no t.FailNow here.
			src, ok := files[ref.Display()]
			if !ok {
				t.Errorf("unexpected fetch of %s", ref.Display())
				return "", fmt.Errorf("unexpected fetch of %s", ref.Display())
			}
			if err := os.WriteFile(filepath.Join(dir, "index.ts"), []byte(src), 0o644); err != nil {
				return "", err
			}
			mu.Lock()
			defer mu.Unlock()
			if commits[ref.Display()] == "" {
				commits[ref.Display()] = strings.Repeat(string("abcdef0123456789"[len(commits)]), 40)
			}
			return commits[ref.Display()], nil
		},
	}
}

func TestBundle_VersionConflict(t *testing.T) {
	dir := t.TempDir()
	writeTS(t, dir, "main.ct", `import { lib } from "github.com/o/lib@v1.0.0";
import { kind } from "github.com/o/k8s@v1.35.0";
console.log(lib, kind);`)
	tr := engine.NewTranspiler(dir)
	tr.Cache = versionedCache(t, map[string]string{
		"github.com/o/lib@v1.0.0":  `import { kind } from "github.com/o/k8s@v1.33.2"; export const lib = kind;`,
		"github.com/o/k8s@v1.33.2": `export const kind = "old";`,
		"github.com/o/k8s@v1.35.0": `export const kind = "new";`,
	})
	_, err := tr.Bundle(filepath.Join(dir, "main.ct"))
	var list diag.List
	require.ErrorAs(t, err, &list)
	require.Len(t, list, 1)
	assert.Equal(t, diag.CodeVersionConflict, list[0].Code)
	assert.Equal(t, "package github.com/o/k8s is imported at 2 versions: v1.33.2 (by github.com/o/lib@v1.0.0), v1.35.0 (by main package)", list[0].Message)
}

func TestBundle_SameVersionTwiceIsNoConflict(t *testing.T) {
	dir := t.TempDir()
	writeTS(t, dir, "main.ct", `import { lib } from "github.com/o/lib@v1.0.0";
import { kind } from "https://github.com/o/k8s@v1.35.0";
console.log(lib, kind);`)
	tr := engine.NewTranspiler(dir)
	tr.Cache = versionedCache(t, map[string]string{
		"github.com/o/lib@v1.0.0":  `import { kind } from "github.com/o/k8s@v1.35.0"; export const lib = kind;`,
		"github.com/o/k8s@v1.35.0": `export const kind = "new";`,
	})
	_, err := tr.Bundle(filepath.Join(dir, "main.ct"))
	require.NoError(t, err)
}

func TestBundle_ConflictRequestsResetPerBundle(t *testing.T) {
	dir := t.TempDir()
	writeTS(t, dir, "a.ct", `import { kind } from "github.com/o/k8s@v1.33.2"; console.log(kind);`)
	writeTS(t, dir, "b.ct", `import { kind } from "github.com/o/k8s@v1.35.0"; console.log(kind);`)
	tr := engine.NewTranspiler(dir)
	tr.Cache = versionedCache(t, map[string]string{
		"github.com/o/k8s@v1.33.2": `export const kind = "old";`,
		"github.com/o/k8s@v1.35.0": `export const kind = "new";`,
	})
	_, err := tr.Bundle(filepath.Join(dir, "a.ct"))
	require.NoError(t, err)
	_, err = tr.Bundle(filepath.Join(dir, "b.ct"))
	require.NoError(t, err)
}

func TestBundle_ConflictImporterIsStableWhenURLsShareADir(t *testing.T) {
	dir := t.TempDir()
	// lib@v1 and lib@v1.0.0 are pinned to one directory (one commit).
	libDir := filepath.Join(t.TempDir(), "lib")
	writeTS(t, libDir, "index.ts", `import { kind } from "github.com/o/k8s@v1.33.2"; export const lib = kind;`)
	oldK8s, newK8s := filepath.Join(t.TempDir(), "k8s-old"), filepath.Join(t.TempDir(), "k8s-new")
	writeTS(t, oldK8s, "index.ts", `export const kind = "old";`)
	writeTS(t, newK8s, "index.ts", `export const kind = "new";`)
	writeTS(t, dir, "main.ct", `import { lib as a } from "github.com/o/lib@v1.0.0";
import { lib as b } from "github.com/o/lib@v1";
import { kind } from "github.com/o/k8s@v1.35.0";
console.log(a, b, kind);`)
	dirs := map[string]string{
		"https://github.com/o/lib@v1":      libDir,
		"https://github.com/o/lib@v1.0.0":  libDir,
		"https://github.com/o/k8s@v1.33.2": oldK8s,
		"https://github.com/o/k8s@v1.35.0": newK8s,
	}
	tr := engine.NewTranspiler(dir)
	tr.Resolve = func(url string) (string, error) {
		if d, ok := dirs[url]; ok {
			return d, nil
		}
		return "", fmt.Errorf("unexpected %s", url)
	}
	for range 30 {
		_, err := tr.Bundle(filepath.Join(dir, "main.ct"))
		var list diag.List
		require.ErrorAs(t, err, &list)
		require.Len(t, list, 1)
		assert.Equal(t, "package github.com/o/k8s is imported at 2 versions: v1.33.2 (by github.com/o/lib@v1), v1.35.0 (by main package)", list[0].Message)
	}
}
