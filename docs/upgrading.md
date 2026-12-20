# Upgrading to the GitOps release

The GitOps work changed how ct renders, resolves packages and applies. Most projects need no change. This page lists what behaves differently and what to check when you upgrade an existing project or cluster.

## Rendering

| Before | Now | What to check |
| --- | --- | --- |
| `Date` was the current time | `Date` is always 1970-01-01T00:00:00Z, in UTC | code that put timestamps into objects; pass them in values instead |
| `Math.random()` differed per run | the same sequence on every run | code that generated unique names with it |
| the local time zone applied | the process runs in UTC | `getHours()`, `toString()` |
| a script could change `Values` for later code | each script gets its own copy | code that wrote to `Values` on purpose (rare) |
| `import x from "../outside.json"` worked | fails with `import-outside-package` | move shared files into the package, or make them a package |
| symlinks out of the project were followed | fail with `import-outside-package` | replace them with real files |
| `tsconfig.json` and `node_modules` could affect the bundle | neither is read | path aliases from `tsconfig.json`; use relative imports |
| no render limits | 1 minute and 1 GiB heap growth | very large renders (unlikely to hit) |

Run `ct check` on every project after upgrading. The rendered output only changes if the code used `Date`, `Math.random()` or the time zone.

## Packages

- The cache can be moved with `CT_CACHE_DIR`, and ct no longer needs a home directory.
- Package downloads stop after 2 minutes or 256 MiB.
- New: `ct lock`, `ct vendor`, `--locked`, `--offline`. Nothing changes until you create a `ct.lock`. We recommend running `ct lock` in every project and committing the file. See [Packages](packages.md).
- Once a project has a `ct.lock`, upgrading ct means running `ct lock` again with the new version: `ct render`, `ct vendor` and `--locked` refuse a lock written by another version.

## Applying

| Before | Now | What to do |
| --- | --- | --- |
| one field manager `ct` for every release, applying with force | field manager `ct-<release>`, no force | nothing: the first apply migrates from `ct` automatically. Fields set by other tools now fail with `field-conflict` (use `--force-conflicts` or stop setting them). |
| ct silently took over any existing object with the same name | `not-owned` unless `--adopt` | for objects created outside ct, run `ct diff`, then apply once with `--adopt` |
| prune deleted whatever the inventory listed | only owned objects with the recorded UID | nothing |
| Namespaces and CRDs were pruned and deleted | kept unless `--prune-namespaces`/`--prune-crds` (apply) or `--delete-namespaces`/`--delete-crds` (delete) | add the flag where you really want them gone |
| an empty render pruned the whole release | `empty-render` | use `ct delete` to remove a release |
| two runs could interleave | a Lease per release; the second run gets `release-locked` (exit 3) | give the kubeconfig user `get`, `create`, `update`, `delete` on `coordination.k8s.io` `leases` in the inventory namespace |
| — | objects carry `ct.cloudticon.com/release-namespace` | nothing; same-named releases in two namespaces are now separate |

`ct dev` always takes conflicting fields back (as with `--force-conflicts`) but never adopts another release's objects; use `--name` to work on a release installed with `ct apply`.

See [`ct apply` and `ct delete`](apply.md) for details.

## New diagnostic codes

`memory-limit`, `import-outside-package`, `lock-mismatch`, `package-hash-mismatch`, `ct-version-mismatch`, `invalid-release`, `secret-data`, `empty-render`, `not-owned`, `field-conflict`, `release-locked`. `release-locked` exits with 3; the others with 1. See [Diagnostics](diagnostics.md).

## New: GitOps

`ct render` turns Release files into plain manifests for Flux or Argo CD. Start with the [GitOps guide](gitops.md).
