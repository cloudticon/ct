# Monorepo packages and one version per package — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** ct imports a directory of a git repository as its own package at a directory-prefixed tag (`github.com/cloudticon/crds/gateway-api@v1.2.1` → tag `gateway-api/v1.2.1`), and a project never loads two versions of one package: `ct lock` selects the highest semver version, and unlocked renders fail with `version-conflict`.

**Architecture:** `cache.PackageRef` gains `Dir`; the cache clones the repository at `GitRef()` and installs only `Dir` as the package. The transpiler records which package URL each import asked for and which directory it got; after bundling, two directories for one module are a `version-conflict`. `ct lock` iterates bundles until the highest requested semver version of every module is stable and pins every requested URL to that version's commit (field `selected`), so all requests resolve to the same cache/vendor directory and esbuild loads one copy.

**Tech Stack:** Go 1.25, esbuild (Go API), `golang.org/x/mod/semver` (new, pure Go), testify.

**Spec:** `docs/rfc/factories-and-resource-versioning.md` (decisions 7 and 8).

## Global Constraints

- Directory packages exist only on well-known hosts (`github.com`, `gitlab.com`, `bitbucket.org`); other hosts keep today's rule (all segments before the `@` segment are the repository path, nested groups).
- A directory package needs an explicit version. `github.com/o/r/dir` without `@` stays repository `o/r` with sub-path `dir` (today's behaviour).
- Git ref of a directory package: `<dir>/<version>` when `semver.IsValid(version)`; otherwise the version as is (branch or commit), like Go modules.
- Cache key: `host/owner/repo/<dir>@<version>`; commit key: `host/owner/repo/<dir>@<commit>` (version not in it, so every URL pinned to one commit shares one directory).
- New diagnostic code `CodeVersionConflict = "version-conflict"`, exit code 1. Adding a code is a contract change: pin it in `codes_test.go`, list it in README, `docs/diagnostics.md` and the `ct init` AGENTS.md list, and name it in the commit message.
- Output stays deterministic: conflicts, versions and importers are sorted before they are printed.
- `ct.lock` stays `lockVersion: 1`; the new optional field is `"selected"`, omitted when empty, so existing locks are byte-identical after `ct lock`.
- Verify each task with: `gofmt -l .` empty, `go vet ./...`, `go test -race ./...`.

## Review Focus

1. A directory package whose tag exists but whose directory does not exist at that tag → error naming the directory and the ref, no cache entry left (Task 2).
2. `@main` on a directory package → clones branch `main`, not `dir/main` (Task 1).
3. `@master` and `@v1.0.0` of one module in one graph → `version-conflict` from `ct lock` too, never a silent choice (Task 5).
4. `v1.10.0` vs `v1.9.0` → `v1.10.0` wins (semver, not string order) (Task 5).
5. A vendored project with `selected` pins renders offline from one vendored copy (Task 6).

---

### Task 1: `PackageRef.Dir` and refs of directory packages

**Files:**
- Modify: `pkg/cache/cache.go`
- Modify: `go.mod`, `go.sum` (`go get golang.org/x/mod@latest`)
- Test: `pkg/cache/cache_test.go`

**Interfaces:**
- Produces:
  - `PackageRef.Dir string` — slash-separated directory inside the repository, "" for a whole repository.
  - `func (r *PackageRef) GitRef() string` — ref to clone: `Dir+"/"+Version` when `Dir != ""` and `semver.IsValid(Version)`, else `Version`.
  - `func (r *PackageRef) Module() string` — `host/owner/repo[/dir]`, no version.
  - `func (r *PackageRef) WithVersion(v string) *PackageRef` — copy with another version.
  - `func (r *PackageRef) URL() string` — `"https://" + Display()`.
  - `Display()`, `CacheKey()` and `commitDir` include `Dir`; `GitURL()` does not.

- [ ] **Step 1: Write the failing tests**

```go
func TestParsePackageURL_Dir(t *testing.T) {
	ref, err := cache.ParsePackageURL("https://github.com/cloudticon/crds/gateway-api@v1.2.1")
	require.NoError(t, err)
	assert.Equal(t, "cloudticon", ref.Owner)
	assert.Equal(t, "crds", ref.Repo)
	assert.Equal(t, "gateway-api", ref.Dir)
	assert.Equal(t, "gateway-api/v1.2.1", ref.GitRef())
	assert.Equal(t, "github.com/cloudticon/crds/gateway-api", ref.Module())
	assert.Equal(t, "github.com/cloudticon/crds/gateway-api@v1.2.1", ref.Display())
	assert.Equal(t, "https://github.com/cloudticon/crds.git", ref.GitURL())
	assert.Equal(t, filepath.Join("github.com", "cloudticon", "crds", "gateway-api@v1.2.1"), ref.CacheKey())

	nested, err := cache.ParsePackageURL("https://github.com/o/r/adapters/infisical@v0.3.0")
	require.NoError(t, err)
	assert.Equal(t, "adapters/infisical", nested.Dir)
	assert.Equal(t, "adapters/infisical/v0.3.0", nested.GitRef())
}

func TestPackageRef_GitRef_BranchIsNotPrefixed(t *testing.T) {
	ref, err := cache.ParsePackageURL("https://github.com/o/r/dir@main")
	require.NoError(t, err)
	assert.Equal(t, "main", ref.GitRef())
	whole, _ := cache.ParsePackageURL("https://github.com/o/r@v1.0.0")
	assert.Equal(t, "v1.0.0", whole.GitRef())
}

func TestPackageRef_WithVersion(t *testing.T) {
	ref, _ := cache.ParsePackageURL("https://github.com/o/r/dir@v1.0.0")
	assert.Equal(t, "https://github.com/o/r/dir@v1.2.0", ref.WithVersion("v1.2.0").URL())
	assert.Equal(t, "v1.0.0", ref.Version, "original unchanged")
}
```

Also in `TestParsePackageURL_Invalid`: remove `"https://github.com/owner/repo/sub@v1"` (now valid) and add `"https://github.com/owner/repo/../x@v1"`, `"https://github.com/owner/repo/dir"` (a directory without a version is not a package URL).

- [ ] **Step 2: Run** `go test ./pkg/cache/ -run 'Dir|GitRef|WithVersion|Invalid'` — expected FAIL (`ref.Dir undefined`).

- [ ] **Step 3: Implement** in `pkg/cache/cache.go`: in `ParsePackageURL`, for a well-known host take segments `[0]`, `[1]` as owner/repo and join the rest into `Dir`; reject `Dir != ""` with an empty version; keep the `.`/`..` segment check. Add the methods from Interfaces; make `cloneFn` pass `--branch ref.GitRef()`, and `cloneFailureReason` quote `ref.GitRef()` in the "version not found" message.

- [ ] **Step 4: Run** `go test -race ./pkg/cache/` — expected PASS (all old tests too).

- [ ] **Step 5: Commit** — `git commit -m "Parse directory packages and their prefixed tags"`

---

### Task 2: Install only the package directory

**Files:**
- Modify: `pkg/cache/cache.go`
- Test: `pkg/cache/commit_test.go`, `pkg/cache/cache_test.go`

**Interfaces:**
- Consumes: `PackageRef.Dir`, `GitRef()` (Task 1).
- Produces: `Cache.Resolve`, `Fetch`, `ResolveCommit` return a directory holding the contents of `Dir` (not the repository root). `Fetcher` keeps its signature and still fetches the whole repository at `ref.GitRef()` (or `commit`).

- [ ] **Step 1: Write the failing tests**

```go
func TestFetch_DirPackageInstallsOnlyItsDirectory(t *testing.T) {
	c := &cache.Cache{Dir: t.TempDir(), Fetcher: func(ref *cache.PackageRef, commit, dir string) (string, error) {
		assert.Equal(t, "gateway-api/v1.2.1", ref.GitRef())
		write(t, dir, "gateway-api/index.ts", "export const v = 1")
		write(t, dir, "istio/index.ts", "x")
		return commitA, nil
	}}
	dir, _, err := c.Fetch("https://github.com/cloudticon/crds/gateway-api@v1.2.1")
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(c.Dir, "github.com", "cloudticon", "crds", "gateway-api@"+commitA), dir)
	assert.FileExists(t, filepath.Join(dir, "index.ts"))
	assert.NoDirExists(t, filepath.Join(dir, "istio"))
}

func TestResolve_DirMissingAtRef(t *testing.T) {
	c := &cache.Cache{Dir: t.TempDir(), Fetcher: func(ref *cache.PackageRef, commit, dir string) (string, error) {
		write(t, dir, "other/index.ts", "x")
		return commitA, nil
	}}
	_, err := c.Resolve("https://github.com/o/r/gateway-api@v1.2.1")
	require.Error(t, err)
	assert.Contains(t, err.Error(), `directory "gateway-api" not found`)
	assert.Contains(t, err.Error(), "gateway-api/v1.2.1")
	_, ok := c.Lookup("https://github.com/o/r/gateway-api@v1.2.1")
	assert.False(t, ok, "no cache entry left")
}
```

(`write(t, root, rel, content)` is a small helper in the test file: `MkdirAll` + `WriteFile`.) Add the same "only the directory" assertion for `ResolveCommit`.

- [ ] **Step 2: Run** `go test ./pkg/cache/ -run 'DirPackage|DirMissing'` — expected FAIL.

- [ ] **Step 3: Implement**: make `install` install `filepath.Join(tmp, ref.Dir)` when `Dir != ""` (error `directory %q not found in %s at %s` with `Dir`, `GitURL()`, `GitRef()` when it is missing or not a directory); route `Resolve` without a `Fetcher` through `install` + `gitFetch` and delete `download`, so there is one install path. `.git` is removed before the move as today.

- [ ] **Step 4: Run** `go test -race ./pkg/cache/` — expected PASS (`TestResolve_FailedCloneLeavesNoCacheEntry` and `TestResolve_ReplacesEmptyLeftoverDir` included).

- [ ] **Step 5: Commit** — `git commit -m "Install only the directory of a directory package"`

---

### Task 3: Import directory packages end to end

**Files:**
- Test: `pkg/packages/resolver_test.go`, `pkg/engine/transpiler_test.go`
- Modify (only if a test fails): `pkg/packages/resolver.go`

**Interfaces:**
- Consumes: Tasks 1–2.
- Produces: `packages.ImportURL("github.com/o/r/dir@v1.2.1/sub")` → `"https://github.com/o/r/dir@v1.2.1"`; `SplitPackagePath` → sub-path `"sub"`.

- [ ] **Step 1: Write the tests**

```go
func TestImportURL_DirPackage(t *testing.T) {
	for in, want := range map[string]string{
		"github.com/cloudticon/crds/gateway-api@v1.2.1":    "https://github.com/cloudticon/crds/gateway-api@v1.2.1",
		"github.com/cloudticon/crds/gateway-api@v1.2.1/v1": "https://github.com/cloudticon/crds/gateway-api@v1.2.1",
		"github.com/o/r/adapters/infisical@v0.3.0":         "https://github.com/o/r/adapters/infisical@v0.3.0",
		"github.com/o/r/dir":                               "https://github.com/o/r", // no version: dir is a sub-path
	} {
		got, ok := packages.ImportURL(in)
		assert.True(t, ok, in)
		assert.Equal(t, want, got, in)
	}
	_, sub := packages.SplitPackagePath("github.com/cloudticon/crds/gateway-api@v1.2.1/v1")
	assert.Equal(t, "v1", sub)
}
```

In `transpiler_test.go`, `TestBundle_DirPackage`: a `cache.Cache` whose `Fetcher` writes `gateway-api/v1.ts` (`export const httpRoute = "HTTPRoute"`) and `istio/index.ts`; `main.ct` imports `{ httpRoute } from "github.com/cloudticon/crds/gateway-api@v1.2.1/v1"`; the bundle succeeds and contains `"HTTPRoute"`. A second case where `gateway-api/v1.ts` does `import "../istio"` fails with `import-outside-package`.

- [ ] **Step 2: Run** `go test ./pkg/packages/ ./pkg/engine/ -run 'DirPackage'` — expected PASS if `SplitPackagePath` already handles it (it cuts at the `@` segment); fix `resolver.go` only if not.

- [ ] **Step 3: Commit** — `git commit -m "Test imports of directory packages end to end"`

---

### Task 4: `version-conflict` for unlocked renders

**Files:**
- Modify: `pkg/diag/diag.go`, `pkg/diag/codes_test.go`
- Create: `pkg/packages/conflict.go`, `pkg/packages/conflict_test.go`
- Modify: `pkg/engine/transpiler.go`
- Test: `pkg/engine/transpiler_test.go`

**Interfaces:**
- Produces:
  - `diag.CodeVersionConflict = "version-conflict"`.
  - `type Request struct { URL, Dir, Importer string }` — `Importer` is the importing package's display name (`github.com/o/r@v1`) or `"main package"`.
  - `func Conflicts(reqs []Request) diag.List` in `pkg/packages` — one diagnostic per module (`cache.PackageRef.Module()`) whose requests resolved to more than one `Dir`; sorted by module.
  - `Transpiler.Bundle` returns `Conflicts(...)` of its requests when non-empty (after a successful build).

- [ ] **Step 1: Write the failing tests**

```go
func TestConflicts(t *testing.T) {
	got := packages.Conflicts([]packages.Request{
		{URL: "https://github.com/o/k8s@v1.35.0", Dir: "/c/a", Importer: "main package"},
		{URL: "https://github.com/o/k8s@v1.33.2", Dir: "/c/b", Importer: "github.com/o/factories@v1.0.0"},
		{URL: "https://github.com/o/lib@v1", Dir: "/c/l", Importer: "main package"},
		{URL: "https://github.com/o/lib@v1", Dir: "/c/l", Importer: "github.com/o/factories@v1.0.0"},
	})
	require.Len(t, got, 1)
	assert.Equal(t, diag.CodeVersionConflict, got[0].Code)
	assert.Equal(t, "package github.com/o/k8s is imported at 2 versions: v1.33.2 (by github.com/o/factories@v1.0.0), v1.35.0 (by main package)", got[0].Message)
	assert.Equal(t, "run `ct lock` to select one version for the whole project, or import the same version everywhere", got[0].Hint)
}

func TestConflicts_SameDirIsNoConflict(t *testing.T) { // what ct.lock selection produces
	assert.Empty(t, packages.Conflicts([]packages.Request{
		{URL: "https://github.com/o/k8s@v1.33.2", Dir: "/c/x"},
		{URL: "https://github.com/o/k8s@v1.35.0", Dir: "/c/x"},
	}))
}
```

`TestBundle_VersionConflict` in `transpiler_test.go`: `main.ct` imports `lib@v1.0.0`, and package `lib@v1.0.0` imports `k8s@v1.33.2` while `main.ct` imports `k8s@v1.35.0` (fake `Fetcher` with per-ref content) → `Bundle` returns a `diag.List` with code `version-conflict`. Add `"CodeVersionConflict": "version-conflict"` to both maps of `TestCodes_Stable`.

- [ ] **Step 2: Run** `go test ./pkg/diag/ ./pkg/packages/ ./pkg/engine/ -run 'Conflict|Codes'` — expected FAIL.

- [ ] **Step 3: Implement**: the code constant with a doc comment; `Conflicts` (versions shown from each URL's ref, listed in `semver.Compare` order, non-semver after them by string, each with its first importer by sort order). In the transpiler, record a `Request` in both `OnResolve` callbacks under `t.mu` (importer: the URL whose resolved dir contains `args.Importer`, else `"main package"`; keep a dir→URL map), reset requests at the start of `Bundle`, and return `Conflicts` after a successful build.

- [ ] **Step 4: Run** `go test -race ./...` — expected PASS.

- [ ] **Step 5: Commit** — `git commit -m "Fail renders that load two versions of one package (new code version-conflict)"`

---

### Task 5: Version selection in `ct lock`

**Files:**
- Modify: `pkg/lock/lock.go` (field), `internal/cli/lock.go`
- Create: `pkg/lock/select.go`, `pkg/lock/select_test.go`
- Test: `internal/cli/lock_test.go`

**Interfaces:**
- Consumes: `PackageRef.Module()`, `WithVersion`, `URL()` (Task 1); `diag.CodeVersionConflict` (Task 4).
- Produces:
  - `Package.Selected string `json:"selected,omitempty"`` — the version this URL was unified to; "" when it is the URL's own.
  - `func (p Package) ResolvedURL() string` — the URL with its version replaced by `Selected` (the URL itself when empty).
  - `func Select(requested []string) (map[string]string, error)` in `pkg/lock` — module → selected version, for modules requested at more than one version: the semver maximum; any non-semver version among several → `diag.List` with `CodeVersionConflict`, hint "use one version of <module> everywhere: a branch and a tag are not compared".

- [ ] **Step 1: Write the failing tests**

```go
func TestSelect(t *testing.T) {
	sel, err := lock.Select([]string{
		"https://github.com/o/k8s@v1.9.0",
		"https://github.com/o/k8s@v1.10.0",
		"https://github.com/o/crds/gateway-api@v1.2.1",
		"https://github.com/o/lib@main",
	})
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"github.com/o/k8s": "v1.10.0"}, sel)
}

func TestSelect_BranchAndTag(t *testing.T) {
	_, err := lock.Select([]string{"https://github.com/o/k8s@master", "https://github.com/o/k8s@v1.0.0"})
	var list diag.List
	require.ErrorAs(t, err, &list)
	assert.Equal(t, diag.CodeVersionConflict, list[0].Code)
}
```

`TestLock_SelectsHighestVersion` in `internal/cli/lock_test.go`: a fake remote keyed by `owner/repo@gitref` serving `factories@v1.0.0` (imports `k8s@v1.33.2`) and `k8s@v1.33.2`, `k8s@v1.35.0`; `main.ct` imports factories and `k8s@v1.35.0`. After `ct lock`: the pin of `https://github.com/acme/k8s@v1.33.2` has `selected: "v1.35.0"` and the commit and hash of v1.35.0; then `ct template --locked` renders with no `version-conflict`. A second test: a lock with no conflicts is byte-identical before and after `ct lock` (no `selected` keys).

- [ ] **Step 2: Run** `go test ./pkg/lock/ ./internal/cli/ -run 'Select|SelectsHighest|ByteIdentical'` — expected FAIL.

- [ ] **Step 3: Implement**: `Select` with `semver.Compare`. In `runLock`, loop (at most 10 rounds, else an error naming the modules still moving): bundle with `tr.Resolve` that maps a URL whose module has a selection to `ref.WithVersion(sel).URL()`, pins that URL's commit and hash under the requested URL with `Selected` set, and adds every requested URL to an accumulated set; after each bundle, `Select(accumulated)`; stop when the selection did not change. Fetch each resolved URL at most once across rounds. `tr.Bundle`'s `version-conflict` (Task 4) is expected in rounds before the last and ignored there.

- [ ] **Step 4: Run** `go test -race ./...` — expected PASS.

- [ ] **Step 5: Commit** — `git commit -m "Select the highest semver version of each package in ct lock"`

---

### Task 6: Vendored projects with selected pins

**Files:**
- Modify: `pkg/lock/resolver.go`, `internal/cli/vendor.go`
- Test: `internal/cli/vendor_test.go`, `pkg/lock/resolver_test.go`

**Interfaces:**
- Consumes: `Package.ResolvedURL()` (Task 5).
- Produces: the vendored directory of a pin is `vendor/<CacheKey of ResolvedURL()>`; `ct vendor` copies each resolved URL once.

- [ ] **Step 1: Write the failing test** — `TestVendor_SelectedPinsShareOneCopy`: the project of Task 5's lock test; after `ct vendor`, `vendor/github.com/acme/k8s@v1.35.0` exists and `vendor/github.com/acme/k8s@v1.33.2` does not; `ct template --offline` with an empty cache renders, with no `version-conflict`.

- [ ] **Step 2: Run** `go test ./internal/cli/ -run SelectedPins` — expected FAIL.

- [ ] **Step 3: Implement**: in the vendored branch of `Resolver.resolve` parse `pin.ResolvedURL()` for the directory; in `lockedPackages`/`copyDeps` key and de-duplicate by `ResolvedURL()`.

- [ ] **Step 4: Run** `go test -race ./...` — expected PASS.

- [ ] **Step 5: Commit** — `git commit -m "Vendor one copy of a package for all its selected pins"`

---

### Task 7: Documentation

**Files:**
- Modify: `README.md` (CLI reference of imports and `ct lock`; codes list at "With `--error-format json`"), `docs/packages.md`, `docs/diagnostics.md`, `internal/scaffold/scaffold.go`, `internal/scaffold/scaffold_test.go`

- [ ] **Step 1:** In `docs/packages.md`, add "Packages in a directory of a repository" (import form, tag `<dir>/<version>`, branches unprefixed, well-known hosts only, version required) and "One version per package" (`version-conflict`, selection by `ct lock`, `selected` in the lock example, branch vs tag never unify). Add a matching example to the README imports section and a line under `ct lock`.
- [ ] **Step 2:** Add `version-conflict` to the codes in README, the table and the list in `docs/diagnostics.md` (exit code 1, fix: "run `ct lock` or import one version"), and to the `ct init` AGENTS.md list in `scaffold.go` plus its test.
- [ ] **Step 3:** Run the four checks from AGENTS.md (`gofmt`, `go vet`, `go test -race ./...`, `go build -ldflags="-s -w" -o ct ./cmd/ct`, then `rm ct`) — all exit 0.
- [ ] **Step 4: Commit** — `git commit -m "Document directory packages and version-conflict"`
