# Packages, `ct.lock` and vendoring

A ct package is a directory with a `main.ct`. It can import other packages by URL. This chapter covers where those imports come from, how to pin them with `ct lock`, and how to make a package render with no network with `ct vendor`. The flag reference is in the [README](../README.md#cli-reference).

## Imports and the package cache

```ts
import { app } from "github.com/cloudticon/k8s-factories@v1.1.0";
import { configMap } from "github.com/cloudticon/k8s@v1.36.2";
import { preset } from "git.example.com/group/team/lib@v2/presets/ha"; // sub-path inside the repository
import { helper } from "./lib/helper.ts";                              // a file of this package
```

- A package is a git repository, imported as `<host>/<path>@<tag-or-branch>`, optionally with a sub-path.
- The first use clones it into the package cache. The cache is `$CT_CACHE_DIR` when set, otherwise `~/.ct/cache/`. ct no longer needs a home directory: set `CT_CACHE_DIR` in CI and in containers.
- Cache entries are stored per commit, so pinning (below) and offline renders find the exact commit they need.
- A download stops after **2 minutes** or **256 MiB**.
- Private repositories need git credentials for https (for example `gh auth setup-git`). ct never waits on a password prompt.
- `--no-cache` re-downloads the source and every imported package. Use it for branch versions such as `@master` when you do not use a lock.

To see what a package exports, and the options of its factories, without reading its sources in the cache:

```bash
ct explain github.com/cloudticon/k8s-factories@v1.1.0            # exports, with file and line
ct explain github.com/cloudticon/k8s-factories@v1.1.0 app.web    # options of one factory
```

It uses the copy that `ct.lock` in the current directory pins, or the package cache. See [`ct explain` in the README](../README.md#field-and-package-reference--ct-explain).

Relative imports stay inside their package. See [Rendering: imports stay inside the package](rendering.md#imports-stay-inside-the-package).

## Packages in a directory of a repository

One repository can hold many packages, each in its own directory (CRDs for several operators, say). Import a directory with its version after the directory path:

```ts
import { gateway } from "github.com/cloudticon/crds/gateway-api@v1.2.1";
import { route } from "github.com/cloudticon/crds/gateway-api@v1.2.1/routes"; // sub-path inside the directory
import { main } from "github.com/cloudticon/crds/gateway-api@main";           // a branch
```

- The form is `github.com/<owner>/<repo>/<dir...>@<version>[/<sub-path>]`. It works on `github.com`, `gitlab.com` and `bitbucket.org` only. Other hosts keep the rule above: everything before the `@` is the repository path.
- A directory package needs a version. Without `@`, `github.com/o/r/dir` is the repository `o/r` with the sub-path `dir`.
- The git ref is `<dir>/<version>` when the version is semver (`v1.2.1` is the tag `gateway-api/v1.2.1`, the convention of Go modules in a monorepo). Any other version, a branch or a commit, is used as written: `@main` is the branch `main`. Semver needs the leading `v`: `@1.2.1` is not semver, so it is the ref `1.2.1` (not `gateway-api/1.2.1`), and `ct lock` cannot order `1.2.1` against `1.3.0`. Tag and import `v1.2.1`.
- The download is a shallow clone of the whole repository at that ref, and the download limits (2 minutes, 256 MiB) apply to that clone. Only `<dir>` is installed into the cache, and it is the package root: its imports cannot leave it (`import-outside-package`). The cache entry is `host/owner/repo/<dir>@<version>`.
- If the directory does not exist at that ref, the import fails and names the directory and the ref; nothing is left in the cache.

## One version per package

A render loads one version of a package. If the project imports the same package at two versions, say `k8s@v1.33.2` through a factory package and `k8s@v1.35.0` from `main.ct`, an unlocked render fails and names each version with the package that imports it (`main package` for the project's own files):

```
Error: package github.com/cloudticon/k8s is imported at 2 versions: v1.33.2 (by github.com/cloudticon/k8s-factories@v0.4.0), v1.35.0 (by main package) [version-conflict]
  hint: run `ct lock` to select one version for the whole project, or import the same version everywhere
```

`ct lock` resolves it by selecting the **highest semver version** requested anywhere in the import graph, like Go's minimal version selection. Requests made only by a version that was deselected still count, so a selection never goes down. Every requested URL is then pinned to the commit of the selected version, so all imports resolve to one copy (the `selected` field below).

A branch is never unified with a tag, and two branches are never unified: `k8s@master` next to `k8s@v1.4.0`, or `@master` next to `@main`, is a `version-conflict` from `ct lock` too, naming who asked for each version:

```
Error: package github.com/cloudticon/k8s is imported at 2 versions that cannot be ordered: master (by github.com/cloudticon/k8s-factories@v0.4.0), v1.4.0 (by main package) [version-conflict]
  hint: use one version of github.com/cloudticon/k8s everywhere: a branch and a tag are not compared
```

A version asked for only by a package version that `ct lock` did not select is shown as `(by a package version that was not selected: …)`. Import the same version everywhere. A version without the leading `v` (`1.2.1`) is not semver either: the hint then says that tags must start with `v`.

## `ct lock`: pin every package

Without a lock, a version means "whatever it pointed to when the cache was filled": a tag can be moved, and a branch such as `@master` moves on. That can differ between your laptop, a colleague's and CI. The imports of your imports are not in your code either. `ct lock` pins all of them:

```bash
ct lock            # in the package directory
ct lock ./deploy   # or point at it
```

```
wrote ct.lock with 3 package(s)
```

It bundles `main.ct`, resolves every imported package, **including packages imported by packages**, and writes `ct.lock`:

```json
{
  "lockVersion": 1,
  "ct": "v0.1.0-beta.12",
  "packages": [
    {
      "url": "https://github.com/cloudticon/crds/gateway-api@v1.7.1+k8s.1",
      "commit": "7026bb02712bd42677128a676fc532ed2dbb1c8a",
      "hash": "sha256:0b93c7fcaf4c8bf65895647b3b783bac54d9d7041946a95744ffded2bcd94ff8"
    },
    {
      "url": "https://github.com/cloudticon/k8s-factories@v1.1.0",
      "commit": "0f6fc7c66b803ab5469f53d822a9623e343e956c",
      "hash": "sha256:fd5636463e55fe2d941ce48e756879eeea2ad53e740c150a93e00a48acc9b2a1"
    },
    {
      "url": "https://github.com/cloudticon/k8s@v1.36.2",
      "commit": "c0953b76a2f12a9554c1cefca983ce5436db26c0",
      "hash": "sha256:92d160b406bb716778c36f9d00c60d7e6750c3bdc8403581645c6d405d32381a"
    }
  ]
}
```

| Field | Meaning |
| --- | --- |
| `url` | the import as written, normalised to https |
| `commit` | the commit the version resolved to when it was locked |
| `hash` | a hash of the package's files: `sha256` over every regular file's path and content hash, sorted by path, `.git` left out. A symlink in a package is an error. |
| `selected` | only when a package was requested at several versions: the version `ct lock` selected for it. The `url` keeps the version that was requested, the `commit` and `hash` are those of the selected one. Left out otherwise. |
| `ct` | the ct version that wrote the lock |
| `lockVersion` | the format of the file: `1` when no pin is `selected`, `2` when some pin is. A lock without selection stays `1`, byte for byte, so older ct versions keep reading it; they refuse a `2` lock (run that project with this ct or newer). ct reads both. |

For example, a package that asks for `k8s@v1.33.2` while `main.ct` asks for `k8s@v1.35.0` gives two entries on the same commit:

```json
{ "url": "https://github.com/cloudticon/k8s@v1.33.2", "commit": "<commit of v1.35.0>", "hash": "sha256:…", "selected": "v1.35.0" },
{ "url": "https://github.com/cloudticon/k8s@v1.35.0", "commit": "<commit of v1.35.0>", "hash": "sha256:…" }
```

Commit `ct.lock` next to `main.ct`. Packages are listed sorted by URL, so the file is stable and diffs are readable.

### Moving pins

`ct lock` keeps pins that are already in `ct.lock` and only adds what is new. If a pinned package's content no longer matches its hash, it stops with `package-hash-mismatch`.

```bash
ct lock --update   # re-resolve every version: @master moves to today's master
```

Running `ct lock` again without `--update` needs no network as long as the project requests exactly the same package URLs: the old pins and selections stay. If imports were added or removed, selection runs again from scratch, and pins are fresh only where a selection needs them. `--update` re-resolves everything.

Run `--update` on purpose, in its own commit, and read the diff of `ct.lock`.

### What a lock changes in a render

Once `ct.lock` exists, `ct template`, `ct check`, `ct apply`, `ct diff`, `ct dev` (main.ct and dev.ct) and `ct types --dev` use the pinned commits and check each package's hash. A package whose files differ from the lock fails:

```
Error: package github.com/cloudticon/k8s@v1.36.2 does not match ct.lock (hash sha256:…, pinned sha256:…) [package-hash-mismatch]
  hint: the package's files changed after it was locked; restore them (`ct vendor` again) or re-pin with `ct lock`
```

An import that is not pinned yet still resolves the normal way. To make that an error, use `--locked`.

### `--locked`: the lock must match exactly

`--locked` is for CI and for anything that must be reproducible. On top of the above, it fails with `lock-mismatch` when:

- there is no `ct.lock`;
- an import is not pinned;
- a pin is not used by any import (a leftover);

and with `ct-version-mismatch` when `ct.lock` was written by another ct version:

```
Error: ct.lock was written by ct v0.1.0-beta.9, this is ct v0.1.0-beta.12 [ct-version-mismatch]
  hint: install ct v0.1.0-beta.9, or run `ct lock` with this ct to move the package to it
```

The version is part of the lock because a different ct can render the same sources differently. Upgrading ct is a change like any other: install the new version, run `ct lock`, review the rendered output, commit. `ct render` and `ct vendor` always check the version, with or without `--locked`.

### `--offline`: never download

`--offline` never touches the network. Packages come from `vendor/` or from the package cache. A package that is in neither fails with `import`, and the hint says to run `ct vendor` or render once online.

## `ct vendor`: everything inside the repository

Vendoring copies the pinned packages into the repository, so a render needs no network, no cache and no git credentials. That is what you want in CI, in an air-gapped environment, and in a GitOps repository that renders packages from other organisations.

`ct vendor` first checks that `ct.lock` pins exactly what `main.ct` imports (the same check as `--locked`, version included), then copies.

`ct vendor` keeps one copy per selected version, `vendor/<host>/<owner>/<repo>[/<dir>]@<selected>`, even when several URLs were pinned to it. Vendored and `--offline` renders read from that copy.

### In place

```bash
ct vendor
```

```
deploy/
  main.ct
  ct.lock
  vendor/
    .ct-vendor                                   # marker: ct vendor wrote this directory
    github.com/cloudticon/crds/gateway-api@v1.7.1+k8s.1/
    github.com/cloudticon/k8s-factories@v1.1.0/
    github.com/cloudticon/k8s@v1.36.2/
```

A package with a `vendor/` directory resolves imports **only** from it, like Go. Every import must be pinned and vendored, otherwise the render fails with `lock-mismatch` ("not pinned" or "not vendored"). Each vendored package is checked against its hash, so a hand edit inside `vendor/` is caught (`package-hash-mismatch`).

### Into another directory: `-o`

```bash
ct vendor ./deploy -o ../gitops/vendor/github.com/acme/app/deploy
```

```
vendored the package and 3 dependency(ies) into ../gitops/vendor/github.com/acme/app/deploy
```

This copies the package plus a `vendor/` with its dependencies. The package is only what its renders read: `main.ct` and the local files it imports, the values files at the top of the package (`values.json`, `values.yaml`, `values.yml`, `values-*.json|yaml|yml`) and `ct.lock`. Nothing else in the directory travels, so `main.ct` can sit at the root of an application repository without copying the application's sources, `.env` files or `.git`. This is how a package gets into a [GitOps repository](gitops.md).

### Safety rules

ct only replaces what it wrote:

- in place, `vendor/` must be missing or carry `vendor/.ct-vendor`;
- with `-o`, the output must be missing, empty, or carry `.ct-vendored`;
- the output may not contain, or sit inside, the package directory.

Anything else is refused with a message that says why. The copy is written to a temporary directory first and swapped in, so a failed `ct vendor` leaves the old copy intact.

## Remote sources

`ct template`, `ct apply` and friends also accept a remote source instead of a directory:

```bash
ct template my-app github.com/acme/app@v1.2.0/deploy
```

The sub-path must stay inside the repository: `..` in it fails with `import-outside-package`. Files of a source rendered from a sub-path may import other files of the same repository.

## Generating typed resources

`ct gen` writes TypeScript modules of typed `resource()` factories, one file per group/version: `<out>/<group with dots as dashes>/<version>.ts` (`core` for the core group). Existing files with the same path are replaced, others are kept. Files are written only after every source was read and parsed, so a run that fails while reading or parsing sources leaves `-o` untouched.

`cloudticon/k8s` holds the built-in kinds: one `release-1.<minor>` branch per supported Kubernetes minor (1.36 to 1.38), generated with `ct gen kube`, and `v1.<minor>.<patch>` tags on it, where `<patch>` counts the releases of the library, not the Kubernetes patch version. Import a tag of the minor that matches your clusters. To regenerate the built-in kinds for a minor:

```bash
ct gen kube v1.37.4 -o resources
```

It downloads the OpenAPI v3 files of that release from `raw.githubusercontent.com` (https only, 2 minutes and 64 MiB per file) for `v1`, `apps/v1`, `batch/v1`, `autoscaling/v2`, `networking.k8s.io/v1`, `policy/v1`, `rbac.authorization.k8s.io/v1` and `storage.k8s.io/v1`; `--group-versions` picks others (`v1` is the core group). `<version>` must look like `v1.<minor>.<patch>`; anything else is a usage error (exit 2). `-o` (default `resources`) and `--import` (default `../../`) are the same as in `ct gen crd`. `--source <dir>` reads the same file names (`api__v1_openapi.json`, `apis__<group>__<version>_openapi.json`) from a directory instead of downloading. The kinds are the ones with a `list` operation.

To type a CRD, point `ct gen crd` at files, directories (read recursively for `*.yaml` and `*.yml` in sorted order) or https URLs:

```bash
ct gen crd https://example.com/crd.yaml -o resources --import github.com/cloudticon/k8s@v1.36.2
```

Then import the generated module from `main.ct`. `--import` is the module the generated files take `resource` and `z` from (default `../../`, which suits `resources/<group>/<version>.ts` inside `cloudticon/k8s`); use a pinned `cloudticon/k8s` import elsewhere. It must be a `cloudticon/k8s` version that has `z.intOrString()` and `z.unknown()`.

- A file with several documents may mix CRDs with other kinds: the others are ignored. An explicit file or URL without a CRD is an error. A directory skips such files, but must hold at least one CRD.
- Each served version with an `openAPIV3Schema` gets a kind; versions without one are skipped. The group must be a DNS subdomain (or empty/`core`) and the version a DNS label. The kind must be a capital ASCII letter followed by ASCII letters and digits (`Certificate`, `V1Thing`); anything else (a hyphen, an underscore, an empty kind) is an error naming the CRD. The scope must be `Namespaced` (the default when missing) or `Cluster`.
- Two group-versions whose output file is the same (`foo.io` and `foo-io` both give `foo-io/v1.ts`) are an error naming both, and nothing is written; generate them into different `-o` directories.
- Only https URLs are downloaded; any other scheme is a usage error (exit 2), and a redirect to anything but https is an error. A URL with user information (`https://user:token@host/...`) is a usage error: the URL, including any query string, is written into the generated header, so do not put secrets in it.
- A source whose name holds a control character (a newline, an escape) or a line separator (U+2028, U+2029) is refused: a usage error for an argument, an error for a file found in a directory.

Every file starts with a header and then `/* eslint-disable */` and the import line:

```ts
// Generated by ct gen kube v1.37.4 from kubernetes api/openapi-spec/v3/apis__apps__v1_openapi.json (sha256:<hex>). Do not edit.
// Generated by ct gen crd from <url or file name> (sha256:<hex>). Do not edit.
```

Sources are named reproducibly, never by an absolute path: a URL as given, a file argument by its base name (`./crds/cert.yaml` → `cert.yaml`), and a file found in a directory argument by its slash-separated path under that directory, prefixed by the directory's base name (`ct gen crd ./crds` names `./crds/a/crd.yaml` as `crds/a/crd.yaml`; `ct gen crd .` names it `a/crd.yaml`). Errors use the same names.

Each kind becomes `export const <name> = resource(...)`, where `<name>` is the kind with its leading capitals lowercased, keeping the last one when a lowercase letter follows: `ConfigMap` → `configMap`, `CSIDriver` → `csiDriver`, `IPAddress` → `ipAddress`, `URL` → `url`. A name that is a JavaScript reserved word (the ES2022 reserved words, including those reserved in strict mode and in modules, such as `function`, `package`, `class`, `delete`, `enum`, `interface`, `static`, `await`, plus `arguments` and `eval`) gets a `_` suffix: `Function` → `function_`, `Package` → `package_`. The names `resource` and `z`, which every generated module imports, get the suffix too: `Resource` → `resource_`, `Z` → `z_`. Two kinds of one group/version that get the same name (`URL` and `Url`) are an error naming both.

A `ct gen crd` header lists every source that contributed kinds to the group/version, sorted, as `<source> (sha256:<hex>)` joined by `, `. The output carries no timestamp, local path or ct version, and kinds and properties are sorted, so the same input gives the same bytes.

How schemas become types:

- No defaults are emitted: the server applies them.
- A property is `.optional()` exactly when it is not in `required`. `ct gen crd` drops from `required` every property whose schema has a `default` (at any depth: nested objects, array items, `additionalProperties`), because the API server applies a CRD's structural defaults before it validates: such a field may be left out, and the schema the factory registers does not require it either. `ct gen kube` keeps `required` as the OpenAPI files write it.
- `x-kubernetes-int-or-string` (and the Quantity `oneOf` of string and number) becomes `z.intOrString()`.
- `x-kubernetes-preserve-unknown-fields`, a schema with no type, properties, items or additionalProperties, and a `$ref` cycle become `z.unknown()`.
- Property names that are not identifiers are written as quoted keys.

### Schemas for validation: the `__ct_registerSchema` hook

A library that defines resource factories can let ct check the custom resources they write. When it defines a factory, it calls the optional global hook:

```ts
globalThis.__ct_registerSchema?.(apiVersion, kind, { spec?, topLevel?, status? });
```

- `apiVersion` and `kind` name the kind (`"gateway.networking.k8s.io/v1"`, `"HTTPRoute"`); each part is an OpenAPI v3 object schema: `spec` for the object's `spec`, `topLevel` for its other top-level fields (all but `apiVersion`, `kind`, `metadata`, `spec` and `status`, e.g. a `data` field), `status` for its status (not checked). Parts may be left out.
- Call it with `?.`: older ct versions do not define the hook, and it returns nothing. Arguments of the wrong type are ignored.
- The first registration of a kind is kept; registering the same schema again changes nothing. A different schema for a kind already registered marks the kind as conflicting: its objects then get the metadata checks only, so the result never depends on the order in which modules run.
- Kinds of built-in groups (the core group `v1`, `apps/v1`, `networking.k8s.io/v1` and every other group of the Kubernetes API) are ignored: ct checks them from the Kubernetes Go types.
- The schema is read as a structural schema: `properties`, `required`, `additionalProperties`, `items`, `type`, `enum`, `x-kubernetes-int-or-string` and `x-kubernetes-preserve-unknown-fields`. A field the schema does not have is `unknown-field`, a wrong type or a value outside `enum` is `invalid-value`, a missing required field is `missing-field`; formats, patterns, lengths and CEL rules are left to the API server. Do not list a field with a `default` in `required`: the API server fills it in before it validates. Details: [Diagnostics](diagnostics.md).

`cloudticon/k8s` releases that register schemas call the hook from `resource()`, so every factory generated by `ct gen crd` and `ct gen kube` registers its schema.

## Typical setups

| Situation | Do this |
| --- | --- |
| Local development | `ct lock` once, commit `ct.lock`, work as usual |
| CI in the package repository | `ct check --locked` (needs network or a cache) |
| CI with no network | `ct vendor`, commit `vendor/`, `ct check --locked --offline` |
| GitOps repository | `ct vendor <pkg> -o vendor/...`, then `ct render --locked --offline`; see [GitOps](gitops.md) |
| Upgrade dependencies | `ct lock --update`, review, `ct vendor` again if you vendor |
| Type a CRD or regenerate built-in kinds | `ct gen crd ...` or `ct gen kube <version>`, see above |
| Upgrade ct | install it, `ct lock`, compare the rendered output, commit |
