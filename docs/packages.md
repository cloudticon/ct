# Packages, `ct.lock` and vendoring

A ct package is a directory with a `main.ct`. It can import other packages by URL. This chapter covers where those imports come from, how to pin them with `ct lock`, and how to make a package render with no network with `ct vendor`. The flag reference is in the [README](../README.md#cli-reference).

## Imports and the package cache

```ts
import { webApp } from "github.com/cloudticon/k8s-factories@master";
import { configMap } from "github.com/cloudticon/k8s@v1.4.0";
import { preset } from "git.example.com/group/team/lib@v2/presets/ha"; // sub-path inside the repository
import { helper } from "./lib/helper.ts";                              // a file of this package
```

- A package is a git repository, imported as `<host>/<path>@<tag-or-branch>`, optionally with a sub-path.
- The first use clones it into the package cache. The cache is `$CT_CACHE_DIR` when set, otherwise `~/.ct/cache/`. ct no longer needs a home directory: set `CT_CACHE_DIR` in CI and in containers.
- Cache entries are stored per commit, so pinning (below) and offline renders find the exact commit they need.
- A download stops after **2 minutes** or **256 MiB**.
- Private repositories need git credentials for https (for example `gh auth setup-git`). ct never waits on a password prompt.
- `--no-cache` re-downloads the source and every imported package. Use it for branch versions such as `@master` when you do not use a lock.

Relative imports stay inside their package. See [Rendering: imports stay inside the package](rendering.md#imports-stay-inside-the-package).

## `ct lock`: pin every package

Without a lock, `@master` means "whatever master is when the cache was filled". That differs between your laptop, a colleague's and CI. `ct lock` fixes that:

```bash
ct lock            # in the package directory
ct lock ./deploy   # or point at it
```

```
wrote ct.lock with 2 package(s)
```

It bundles `main.ct`, resolves every imported package, **including packages imported by packages**, and writes `ct.lock`:

```json
{
  "lockVersion": 1,
  "ct": "v0.1.0-beta.12",
  "packages": [
    {
      "url": "https://github.com/cloudticon/k8s-factories@master",
      "commit": "ff1dfb15246fb4dc849871e25a6fca126d50fb2d",
      "hash": "sha256:e5311fbb3f9756df10b701271bffbf11aa8c70c62952a15880b81505a034b5f8"
    },
    {
      "url": "https://github.com/cloudticon/k8s@master",
      "commit": "e2a3c214f29619fd1e66d8cc10e4cd43c3f1e9df",
      "hash": "sha256:ff799884784cc234f50e894f5464deb59f1febc8e2e49dbca057f2639eb5c948"
    }
  ]
}
```

| Field | Meaning |
| --- | --- |
| `url` | the import as written, normalised to https |
| `commit` | the commit the version resolved to when it was locked |
| `hash` | a hash of the package's files: `sha256` over every regular file's path and content hash, sorted by path, `.git` left out. A symlink in a package is an error. |
| `ct` | the ct version that wrote the lock |

Commit `ct.lock` next to `main.ct`. Packages are listed sorted by URL, so the file is stable and diffs are readable.

### Moving pins

`ct lock` keeps pins that are already in `ct.lock` and only adds what is new. If a pinned package's content no longer matches its hash, it stops with `package-hash-mismatch`.

```bash
ct lock --update   # re-resolve every version: @master moves to today's master
```

Run `--update` on purpose, in its own commit, and read the diff of `ct.lock`.

### What a lock changes in a render

Once `ct.lock` exists, `ct template`, `ct check`, `ct apply`, `ct diff` and `ct dev` use the pinned commits and check each package's hash. A package whose files differ from the lock fails:

```
Error: package github.com/cloudticon/k8s@master does not match ct.lock (hash sha256:…, pinned sha256:…) [package-hash-mismatch]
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
    github.com/cloudticon/k8s-factories@master/
    github.com/cloudticon/k8s@master/
```

A package with a `vendor/` directory resolves imports **only** from it, like Go. Every import must be pinned and vendored, otherwise the render fails with `lock-mismatch` ("not pinned" or "not vendored"). Each vendored package is checked against its hash, so a hand edit inside `vendor/` is caught (`package-hash-mismatch`).

### Into another directory: `-o`

```bash
ct vendor ./deploy -o ../gitops/vendor/github.com/acme/app/deploy
```

```
vendored the package and 2 dependency(ies) into ../gitops/vendor/github.com/acme/app/deploy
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

## Typical setups

| Situation | Do this |
| --- | --- |
| Local development | `ct lock` once, commit `ct.lock`, work as usual |
| CI in the package repository | `ct check --locked` (needs network or a cache) |
| CI with no network | `ct vendor`, commit `vendor/`, `ct check --locked --offline` |
| GitOps repository | `ct vendor <pkg> -o vendor/...`, then `ct render --locked --offline`; see [GitOps](gitops.md) |
| Upgrade dependencies | `ct lock --update`, review, `ct vendor` again if you vendor |
| Upgrade ct | install it, `ct lock`, compare the rendered output, commit |
