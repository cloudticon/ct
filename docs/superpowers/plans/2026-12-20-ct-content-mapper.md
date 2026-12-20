# ct content mapper (editor support for .ct) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Add `ct content-mapper`, a TypeScript 7.1 content mapper that lets the native TypeScript language service understand `.ct` files: package imports, `.ct` imports without extension, `Values`/`Release` typed per project, `dev.ct` globals only in `dev.ct`, and packages that are missing from the cache downloaded in the background.

**Architecture:** TypeScript 7.1 starts `ct content-mapper` (the `exec` of a content-mapper manifest that the editor extension registers, see the companion plan `2026-12-20-ct-editors-vscode.md`). They exchange JSON-RPC messages over stdio with LSP framing. For each `.ct` file the mapper returns the file's text unchanged, except that package and extensionless `.ct` import specifiers are rewritten to absolute or explicit paths (Alias segments, so editor positions stay exact). A module-scoped prelude declaring `Values`, `Release` and, in `dev.ct`, the dev functions is prepended (a synthesized span with no mapping). Imports are resolved with ct's own rules (the cache layout, `ct.lock` pins, `vendor/`), so the editor and `ct template` agree. The mapper reports a missing package as a mapper diagnostic and downloads it in the background. When the download finishes it touches a stamp file listed in `watchedFiles`, and TypeScript reopens the project and transforms the file again.

**Tech Stack:** Go 1.25, cobra, existing `pkg/cache`, `pkg/lock`, `pkg/engine`, `pkg/packages`; TypeScript 7.1 content mapper protocol (`typescript@7.1.x`, `schemas/contentmapper.schema.json`, handbook "Implementing content mappers").

**Spec:** Decisions taken in the session of 2026-12-20, recorded under "Decisions" below, plus the prototype findings under "Verified behaviour". Repository rules: `AGENTS.md`.

## Global Constraints

- Every commit: `test -z "$(gofmt -l .)"`, `go vet ./...`, `go test -race ./...`, `go build -ldflags="-s -w" -o ct ./cmd/ct` then `rm ct`.
- The binary stays static and Node-free. Go tests need neither Node nor TypeScript; the end-to-end check against real `tsc` lives in the ct-editors repository.
- Mapper output is deterministic: same file, same values and same cache state give byte-identical `transform` results (sorted keys, no maps iterated unsorted).
- No new codes in `pkg/diag/diag.go`. Mapper diagnostics are protocol diagnostics (`code` integers in the 99xxx range below), not ct diagnostics.
- Every CLI change updates `README.md`.
- No cluster access anywhere in this plan.

## Decisions (reversible ones marked ↺)

1. **The editor uses the user's installed `ct`.** The extension runs `ct content-mapper`; ct itself does not bundle TypeScript. `ct content-mapper --probe` exits 0 and prints `content-mapper 1`, so the extension can detect a ct that is too old without parsing version strings.
2. **Positions are UTF-8 byte offsets** (`positionEncoding: "utf-8"`), matching Go string indexing. `diagnosticSource: "ct"`.
3. **Globals are module-scoped, not global.** Each transformed file starts with `export {};` and `declare const` lines. This is what lets two ct projects with different values files share one inferred TypeScript program, and keeps `dev.ct` globals out of `main.ct` (verified, see below).
4. **Project of a file** = the nearest ancestor directory (the file's own directory included) that contains `main.ct` or `dev.ct`. Values come from `engine.DetectValuesFile(projectDir)` only (base layer; `-f` overlays may not add keys anyway, `unknown-values-key`). A file with no project (e.g. inside the package cache) gets `declare const Values: Readonly<Record<string, unknown>>;`. ↺
5. **Resolution follows render:** a project with `vendor/` (ct's marker) or `ct.lock` resolves through `lock.Resolver` with `Offline: true`; otherwise `cache.Lookup`. The mapper never blocks a `transform` on the network.
6. **Missing packages download in the background** (one goroutine per URL, deduplicated). While a download runs, the import carries diagnostic 99001 `downloading <pkg>…`. A failure carries 99002 with the error text and is retried on the next `openProject`. ↺
7. **Refresh via a stamp file:** the manifest declares `dynamicConfig: true`. `openProject` returns `watchedFiles` = the stamp plus every values file of the projects seen so far, and `configIdentity` = a sha256 over the stamp mtime and those files' contents. The mapper touches the stamp when a download finishes and when the set of watched values files grows. A download can finish before TypeScript watches the stamp, which loses that touch, so after a download's touch the mapper touches the stamp again after 1, 2, 4, 8 and 16 s until an `openProject` arrives (re-touches never start downloads). Stamp path: `filepath.Join(os.TempDir(), fmt.Sprintf("ct-content-mapper-%d.stamp", os.Getpid()))`, removed on exit; at start the mapper removes such stamps whose pid is not a live process (left by a killed mapper). ↺
8. **`operator.ct` is out of scope** (operator globals are not working yet). `.ts` files inside a ct project are not content-mapped and do not see `Values` (known limitation, documented).
9. **`ct init` writes `.gitattributes`** with `*.ct linguist-language=TypeScript` (optional file, never overwritten, like `AGENTS.md`). This repository gets the same line, for `internal/cli/testdata`.

## Verified behaviour (prototype, typescript 7.1.2, 2026-12-20)

- `tsc --runExternalCode` and `tsc --lsp --stdio` both run a mapper from `exec`. Framing is `Content-Length` JSON-RPC. Methods: `initialize`, `openProject`, `transform`, `closeProject`.
- Through `custom/setContentMapperContributions` (what `registerContentMappers` sends), a mapper applies to inferred projects with **no tsconfig.json**. Hover, completion, go-to-definition into the cached package and type errors all worked.
- An Alias segment `[virtualStart, virtualLength, originalStart, originalLength, 2]` over a rewritten specifier keeps diagnostics at the right original positions.
- Global `declare const` in supplemental outputs conflicts across files (TS2451). Module-scoped prelude declarations do not: two projects with different values types in one program, and `dev()` visible only in `dev.ct`, both worked.
- With `dynamicConfig`, touching a file listed in `watchedFiles` makes TypeScript send `closeProject` and then `openProject`, and transform the file again. A package downloaded after the first transform then resolved.
- Packages such as `k8s-factories` are themselves `.ct` files importing `github.com/cloudticon/k8s@master`, so they are mapped as well and their URL imports resolve the same way.

## Review Focus

- **A package that is not cached yet** (fresh clone): the user expects one "downloading" diagnostic and then working IntelliSense, with no manual step and no reload. Pinned by `TestServer_MissingPackageDownloadsAndTouchesStamp` (Task 5).
- **A project with `ct.lock` pinned to a commit**: the editor must show the pinned commit's code, not `@master`. Pinned by `TestResolver_LockedProjectUsesCommitDir` (Task 3).
- **Imports inside comments, strings and template literals**: these must not be rewritten. Pinned by `TestSpecifiers_IgnoresCommentsStringsTemplates` (Task 2).
- **Non-ASCII text before an import** (Polish comments): offsets must stay correct in UTF-8. Pinned by `TestRewrite_MultibyteBeforeImport` (Task 3).
- **Editing `values.json`**: `Values.<new key>` must complete without reopening the editor. Pinned by `TestServer_ValuesFileChangeChangesIdentity` (Task 5).

---

### Task 1: Move values detection and `.d.ts` generation to reusable packages

**Files:**
- Create: `pkg/dts/dts.go`, `pkg/dts/dts_test.go`
- Modify: `internal/cli/types.go` (use `pkg/dts`), `internal/cli/template.go` (`detectValuesFile` → `engine.DetectValuesFile`), `pkg/engine/values.go`
- Test: `internal/cli/types_test.go` keeps passing unchanged

**Interfaces:**
- Produces: `engine.DetectValuesFile(dir string) string` (same behaviour as today's `detectValuesFile`); `dts.Values(values map[string]interface{}) string` (today's `generateValuesDts`, output `interface CtValues {…}`); `dts.Globals(operator bool) string` (today's `generateGlobalsDts`); `dts.Dev(resourceNames, envKeys []string) string` (today's `generateDevDts`).

- [ ] **Step 1:** Move the functions without changing their output. Move their unit tests into `pkg/dts/dts_test.go` and `pkg/engine`.
- [ ] **Step 2:** Run `go test ./internal/cli/ ./pkg/dts/ ./pkg/engine/`. Expected: PASS, with `ct types` golden output unchanged.
- [ ] **Step 3:** Commit `Move values detection and d.ts generation into packages`.

### Task 2: Import specifier scanner with offsets

**Files:**
- Create: `pkg/packages/specifiers.go`, `pkg/packages/specifiers_test.go`

**Interfaces:**
- Produces: `type Specifier struct { Path string; Start, End int }` (byte offsets of the text between the quotes); `func Specifiers(src []byte) []Specifier`, in source order.

- [ ] **Step 1: Write the failing table test `TestSpecifiers`.** Cases: `import { a } from "./x"` → `./x`; `import "./side"`; `export * from 'github.com/o/r@v1/lib'`; `import type { T } from "./t.ct"`; multi-line named imports; `import("./lazy")`. Assert `src[Start:End] == Path` for each.
- [ ] **Step 2: Write `TestSpecifiers_IgnoresCommentsStringsTemplates`.** `// import "./a"`, `/* from "./b" */`, `const s = 'from "./c"'`, and `` `import("./d")` `` give no specifiers.
- [ ] **Step 3:** Run `go test ./pkg/packages/ -run Specifiers`. Expected: FAIL (undefined).
- [ ] **Step 4: Implement `Specifiers`** as a single-pass scanner that skips `//`, `/* */`, `'…'`, `"…"` and template literals (including `${}` nesting) and recognises the keywords `import`/`export` followed by `from "<s>"`, `import "<s>"` and `import("<s>")`. No regex over the whole file.
- [ ] **Step 5:** Run the tests. Expected: PASS. Commit `Add import specifier scanner with offsets`.

### Task 3: Project discovery, resolver and rewrite

**Files:**
- Create: `internal/mapper/project.go`, `internal/mapper/rewrite.go`, `internal/mapper/rewrite_test.go`, `internal/mapper/project_test.go`
- Modify: `pkg/engine/transpiler.go` (export `ResolveFilePath`)

**Interfaces:**
- Consumes: `packages.Specifiers`, `packages.ImportURL`, `packages.SplitPackagePath`, `cache.Cache.Lookup`, `lock.NewResolver`, `lock.Read`, `engine.DetectValuesFile`, `engine.LoadValues`, `dts.Values`, `dts.Dev`.
- Produces:
  - `func FindProject(file string) (dir string, ok bool)`
  - `type Project struct { Dir string; ValuesFile string }` and `func LoadProject(dir string) (*Project, error)`
  - `func (p *Project) Resolve(url string) (dir string, ok bool)`: per Decision 5; `ok=false` means not available offline.
  - `func Prelude(file string, p *Project) (string, error)`: `export {};` + `interface CtValues {…}` (from `dts.Values`) + `declare const Values: CtValues;` + `declare const Release: { readonly name: string; readonly namespace: string };` + for basename `dev.ct` the declarations from `dts.Dev`. `p == nil` → Decision 4 fallback.
  - `type Segment [5]int` (`virtualStart, virtualLength, originalStart, originalLength, kind`; kinds `Verbatim = 0`, `Alias = 2`)
  - `type Missing struct { URL string; Start, End int }`
  - `func Rewrite(file string, src []byte, resolve func(url string) (string, bool)) (text string, segs []Segment, missing []Missing)`. Relative specifiers without a known extension become `<spec>.ct` or `<spec>/index.ct` when that file exists and no `.ts` sibling does (same order as the transpiler's `resolveFilePath`, exported in this task as `engine.ResolveFilePath(pkgDir, subPath string) string` and used by both). Package specifiers become the absolute path of the resolved file, chosen with `engine.ResolveFilePath` (`sub.ts`, `sub.ct`, `index.ts`, `index.ct`), and written without a `.ts` extension so `allowImportingTsExtensions` is not needed.

- [ ] **Step 1: Write the failing tests** with temp dirs and a fake resolve func:
  - `TestRewrite_ExtensionlessCtImport`: `./lib/factory` with `lib/factory.ct` present → text contains `"./lib/factory.ct"`; the segments are Verbatim, Alias, Verbatim, and reconstructing the original from them gives `src`.
  - `TestRewrite_PrefersTsSibling`: `lib/x.ts` and `lib/x.ct` both present → specifier untouched.
  - `TestRewrite_PackageWithSubPath`: `github.com/o/r@v1/lib/x` with the package dir holding `lib/x.ct` → absolute path to `…/r@v1/lib/x.ct`.
  - `TestRewrite_VersionWithSlash`: `github.com/o/r@feature/x` → resolve func receives `https://github.com/o/r@feature/x`.
  - `TestRewrite_MissingPackage`: resolve returns false → specifier untouched, one `Missing` with the specifier's offsets.
  - `TestRewrite_MultibyteBeforeImport`: `// zażółć\nimport { a } from "./a"` → Alias segment offsets equal the byte offsets of `./a`.
  - `TestResolver_LockedProjectUsesCommitDir`: project with `ct.lock` pinning commit `c…` → `Resolve` returns `<cache>/github.com/o/r@<commit>`, never `@v1`.
  - `TestResolver_VendoredProject`: project with a `vendor/` that `lock.IsVendorDir` accepts → resolves inside `vendor/`.
  - `TestPrelude_DevOnlyInDevCt`: prelude for `dev.ct` contains `declare function dev`; for `main.ct` it does not.
  - `TestPrelude_NoProject`: `p == nil` → contains `Readonly<Record<string, unknown>>`.
  - `TestFindProject_Nested`: `repo/a/main.ct`, `repo/b/main.ct`, file `repo/b/lib/x.ct` → `repo/b`.
- [ ] **Step 2:** Run `go test ./internal/mapper/`. Expected: FAIL.
- [ ] **Step 3:** Implement. `dts.Dev` needs resource names; call it with `nil` names here (the server fills names in Task 5).
- [ ] **Step 4:** Run the tests. Expected: PASS. Commit `Add content mapper project discovery and import rewriting`.

### Task 4: JSON-RPC framing and protocol types

**Files:**
- Create: `internal/mapper/rpc.go`, `internal/mapper/protocol.go`, `internal/mapper/rpc_test.go`

**Interfaces:**
- Produces: `func ReadMessage(r *bufio.Reader) ([]byte, error)`, `func WriteMessage(w io.Writer, v any) error` (writes `Content-Length: N\r\n\r\n` + JSON); request/response structs mirroring `contentmapper.schema.json`: `InitializeParams/Result`, `OpenProjectParams/Result{ConfigIdentity, WatchedFiles}`, `TransformParams{FileName, Content, ProjectHandle}`, `TransformResult{Text, Extension, Mappings [][]int, Diagnostics []Diagnostic}`, `Diagnostic{MessageText, Start, Length, Code}`.

- [ ] **Step 1:** Write `TestReadWriteMessage_RoundTrip` (two messages back to back in one buffer, one split across reads) and `TestReadMessage_BadHeader` (error, no panic).
- [ ] **Step 2:** Run, see FAIL. Implement. Run, see PASS. Commit `Add content mapper JSON-RPC framing`.

### Task 5: Mapper server

**Files:**
- Create: `internal/mapper/server.go`, `internal/mapper/fetch.go`, `internal/mapper/server_test.go`

**Interfaces:**
- Consumes: Tasks 3 and 4.
- Produces: `type Options struct { Cache *cache.Cache; Fetch func(url string) error; StampPath string; RenderNames func(projectDir string) []string }` and `func Serve(ctx context.Context, in io.Reader, out io.Writer, opts Options) error`.

Behaviour: `initialize` → `{positionEncoding: "utf-8", diagnosticSource: "ct"}`. `openProject` → Decision 7. `transform` → `Prelude` + `Rewrite`, mappings shifted by the prelude length. Each `Missing` starts or joins a background `Fetch`, and the transform result carries diagnostic 99001 `downloading <pkg>…` or 99002 `cannot download <pkg>: <err>` at the specifier. When a fetch completes, the server touches the stamp. `closeProject` drops that handle's state. State is per `projectHandle`; requests may arrive for different handles in any order. Unknown methods → JSON-RPC error -32601.

- [ ] **Step 1: Write the failing tests** with `io.Pipe` as the transport:
  - `TestServer_InitializeAndTransformIdentity`: a file with no imports → `text == prelude + content`, one Verbatim mapping covering the content at offset `len(prelude)`.
  - `TestServer_MissingPackageDownloadsAndTouchesStamp`: fake `Fetch` that blocks on a channel. The first transform → diagnostic 99001. After releasing the fetch, the stamp mtime changes and the next transform has an Alias rewrite and no diagnostic.
  - `TestServer_FetchErrorReported`: `Fetch` returns an error → 99002 with the error text; a later `openProject` retries.
  - `TestServer_ValuesFileChangeChangesIdentity`: `configIdentity` differs after rewriting `values.json`, and `watchedFiles` lists it once its project has been transformed.
  - `TestServer_Deterministic`: the same transform twice → byte-identical JSON.
- [ ] **Step 2:** Run, see FAIL. Implement. Run `go test -race ./internal/mapper/`, see PASS.
- [ ] **Step 3:** Commit `Add content mapper server`.

### Task 6: `ct content-mapper` command, `.gitattributes` in `ct init`, docs

**Files:**
- Create: `internal/cli/contentmapper.go`, `internal/cli/contentmapper_test.go`, `.gitattributes`
- Modify: `internal/scaffold/scaffold.go` (+ test), `README.md` (CLI reference, IDE support section, Source layout: `internal/mapper/`, `pkg/dts/`), `AGENTS.md` package map

**Interfaces:**
- Consumes: `mapper.Serve`; `Fetch` = `cache.Default().Resolve`; `RenderNames` = today's `collectUniqueWorkloadNames`.
- Produces: hidden cobra command `content-mapper` (stdio server, exits when stdin closes, removes the stamp). With `--probe` it prints `content-mapper 1` and exits 0.

- [ ] **Step 1:** Write `TestContentMapperProbe` (output `content-mapper 1\n`, exit 0) and `TestInit_WritesGitattributes` (content `*.ct linguist-language=TypeScript\n`; an existing file is left as is).
- [ ] **Step 2:** Run, see FAIL. Implement. Run the full check list from Global Constraints, see PASS.
- [ ] **Step 3:** README: document that editor support comes from the VS Code extension plus TypeScript 7.1, that `ct content-mapper` is started by the editor and not meant to be run by hand, and the known limitations (Decision 8, workspace trust).
- [ ] **Step 4:** Commit `Add ct content-mapper for TypeScript 7 editors` and `Write .gitattributes in ct init`.
