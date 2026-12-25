# ct with GitOps (Flux and Argo CD)

This guide explains how ct fits a GitOps setup: where each file lives, what each command does, how Flux or Argo CD pick up the result, and what CI checks. The reasoning behind the design is in the [RFC](rfc/gitops-delivery.md); the flag reference is in the [README](../README.md#cli-reference). Pinning and vendoring are covered in depth in [Packages, `ct.lock` and vendoring](packages.md), the render guarantees in [Rendering](rendering.md).

## How it works

ct renders **before the cluster**. The rendered YAML is committed to the GitOps repository next to the values it came from, and Flux or Argo CD apply it with their own apply, prune, drift detection and health checks. Nothing ct-specific runs in the cluster.

```
application repository          GitOps repository                               cluster
─────────────────────           ─────────────────                               ───────
deploy/                         vendor/.../deploy/   ◄── ct vendor              Flux / Argo CD
  main.ct           ──────────►   (package + deps,      (pull request)            read rendered/,
  values.json                      pinned, offline)                                apply, prune,
  ct.lock                       releases/<cluster>/                                detect drift
                                  <release>.yaml     ◄── edited by people
                                  values-<cluster>.yaml
                                rendered/<cluster>/  ◄── ct render  ───────────►
                                  <release>/            (committed in the
                                    *.yaml               same pull request)
                                    kustomization.yaml
```

Three things, three owners:

| What | Where | Owned by |
| --- | --- | --- |
| **Package**: `main.ct`, default `values.json`, `ct.lock` | application repository | the application team |
| **Release**: which package, which values, name and namespace | GitOps repository, `releases/` | whoever runs the cluster |
| **Rendered manifests**: plain YAML, one file per object | GitOps repository, `rendered/` | `ct render` only; never edited by hand |

Because the rendered output is committed in the same pull request as the change that caused it, the reviewer sees the exact diff of what will reach the cluster, and rollback is `git revert`.

## The pieces

### `ct.lock`: pinned dependencies

A package imports other packages by URL (`github.com/cloudticon/k8s-factories@v1.1.0`). A tag can be moved and a branch moves on; a lock does not. `ct lock` pins every import, including imports of imports, to the commit it resolved to and a hash of its files, and records the ct version that wrote it:

```bash
cd deploy && ct lock
```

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

Commit `ct.lock` with the package. Every render then uses the pinned commits and checks the hashes. `ct lock --update` moves the pins on purpose.

The `ct` field matters: `ct render` and `ct vendor` refuse a lock written by another ct version (`ct-version-mismatch`), because a different ct may render the same sources differently. Upgrade ct and re-run `ct lock` together, in one pull request.

### `ct vendor`: the package inside the GitOps repository

The GitOps repository holds a full copy of the package and its pinned dependencies, so rendering needs no network, no package cache and no token for another organisation's private repository, and a package upgrade shows up as a reviewable diff.

```bash
# run from the GitOps repository, pointing at a checkout of the application repository
ct vendor ../app/deploy -o vendor/github.com/acme/app/deploy
```

```
vendor/github.com/acme/app/deploy/
  main.ct                                       # and the local files it imports
  values.json                                   # values.*, values-* at the top of the package
  ct.lock
  .ct-vendored                                  # marker: ct wrote this directory
  vendor/
    .ct-vendor
    github.com/cloudticon/crds/gateway-api@v1.7.1+k8s.1/ # pinned dependencies
    github.com/cloudticon/k8s-factories@v1.1.0/
    github.com/cloudticon/k8s@v1.36.2/
```

Only what renders read is copied: `main.ct` and its local imports, the top-level values files and `ct.lock`. Other files of the application repository (sources, `.env`, docs) stay behind. ct only replaces a directory it wrote itself (the marker files), so `ct vendor` never overwrites something hand-made.

### Release files

A Release says what to render. It lives under `releases/`, a path that Flux and Argo CD do **not** apply.

```yaml
# releases/krs/app.yaml
apiVersion: ct.cloudticon.com/v1alpha1
kind: Release
metadata:
  name: app
  namespace: app              # optional; empty leaves objects without a namespace
spec:
  package: ../../vendor/github.com/acme/app/deploy   # relative to this file
  values: [values-krs.yaml]   # layered on the package's own values.json
  # allowSecretData: true     # only if a rendered Secret may carry data
```

- All paths are relative to the Release file.
- Values layer lowest first: the package's `values.json` (or `.yaml`/`.yml`), then each `spec.values` entry left to right. An entry is looked up next to the Release file first, then inside the package, so a package can ship `values-prod.yaml` that releases reuse.
- The schema is the schema of a future in-cluster `CtRelease`, so moving a release to an operator later will not be a format change.

### `ct render`: plain manifests

```bash
ct render releases/ -o rendered/ --locked --offline
```

```
rendered/krs/app/
  kustomization.yaml               # generated, lists the files below
  apps-v1-Deployment-web-app.yaml  # one file per object, stable names
  v1-Service-web-app.yaml
```

The output directory mirrors where the Release file sits: `releases/krs/app.yaml` renders to `rendered/krs/app/`. Group releases by cluster (`releases/<cluster>/<release>.yaml`) and you get `rendered/<cluster>/<release>/`.

Each object carries provenance annotations and nothing else from ct:

```yaml
metadata:
  annotations:
    ct.cloudticon.com/package: ../../vendor/github.com/acme/app/deploy
    ct.cloudticon.com/package-hash: sha256:8ed44699...   # hash of exactly the files the render read
    ct.cloudticon.com/release: app/app                    # <namespace>/<name>
    ct.cloudticon.com/source: main.ct:5:7                 # only with --annotate-source
  name: web-app
  namespace: app
```

There are no ct release labels and no inventory ConfigMap: Flux and Argo CD own prune. `--annotate-source` points an error shown in the Flux or Argo CD UI back at the line of `main.ct`; it is off by default because every line shift then changes the rendered files.

What `ct render` guarantees:

- **All or nothing.** Every release is rendered first; nothing is written unless all of them succeed.
- **Byte-identical output.** The same sources and values give the same bytes on every machine and in every time zone: `Date` sees 1970-01-01T00:00:00Z, `Math.random()` is seeded, and files are sorted. That is what makes the CI check below possible.
- **Only its own directories.** ct replaces or removes a release directory only when its `kustomization.yaml` starts with `# Generated by ct render`. Release directories that no Release produces any more are removed, so deleting a Release file and re-rendering removes its manifests and the GitOps tool prunes the objects.
- **No secrets in git.** A `Secret` with `data` or `stringData` fails:

  ```
  Error: releases/krs/app.yaml: main.ct:13:7: Secret "db" (namespace "app"): stringData: a rendered Secret carries values; they would be committed to the GitOps repository [secret-data]
    hint: create the Secret with the cluster's secret operator (Infisical, External Secrets) and reference it, or set spec.allowSecretData: true in the Release
  ```

- **Confined and bounded code.** Imports cannot leave their package (`import-outside-package`), `tsconfig.json` and `node_modules` are never read, a render stops after 1 minute (`timeout`) or 1 GiB of heap growth (`memory-limit`), and a package download after 2 minutes or 256 MiB. CI can render packages it did not write while holding a write token.
- In a directory, YAML files that are not Release documents (Helm templates, kustomize patches) are skipped. A release name may appear once per directory.

## Wiring Flux or Argo CD

### Image tags: a hand-owned overlay

ct does not manage image tags. Keep the rendered image as a stable placeholder and let an overlay outside `rendered/` set the tag. An image bump then never needs a re-render, and Flux image automation (or Argo CD Image Updater) keeps writing where it always has:

```yaml
# apps/app/kustomization.yaml — written by people and image automation, never by ct
resources: [../../rendered/krs/app]
images:
  - name: ghcr.io/acme/app
    newTag: main-b11fdf9-1797760381  # {"$imagepolicy": "flux-system:app:tag"}
```

### Flux

```yaml
apiVersion: kustomize.toolkit.fluxcd.io/v1
kind: Kustomization
metadata: { name: app, namespace: flux-system }
spec:
  interval: 5m
  sourceRef: { kind: GitRepository, name: flux-system }
  path: ./apps/app          # the overlay, or ./rendered/krs/app without one
  prune: true
  wait: true
```

### Argo CD

One Application per rendered release, generated from the directory layout:

```yaml
apiVersion: argoproj.io/v1alpha1
kind: ApplicationSet
metadata: { name: krs, namespace: argocd }
spec:
  generators:
    - git:
        repoURL: https://github.com/acme/gitops
        revision: main
        directories: [{ path: rendered/krs/* }]
  template:
    metadata: { name: '{{path.basename}}' }
    spec:
      project: default
      source: { repoURL: https://github.com/acme/gitops, targetRevision: main, path: '{{path}}' }
      destination: { server: https://kubernetes.default.svc }
      syncPolicy: { automated: { prune: true, selfHeal: true } }
```

Point `directories` at your overlays instead (`apps/*`) if you use them.

## Day to day

### Change values

1. Edit `releases/<cluster>/values-<cluster>.yaml`.
2. Run `ct render releases/ -o rendered/ --locked --offline`.
3. Commit both, open a pull request. The `rendered/` diff is what will be applied.

### Upgrade the package

1. In the application repository, change `main.ct` (and run `ct lock --update` if dependencies should move), run `ct check`, merge, tag.
2. In the GitOps repository, run `ct vendor <app checkout>/deploy -o vendor/github.com/acme/app/deploy`, then `ct render`.
3. One pull request with the `vendor/` diff and the `rendered/` diff.

The application team needs no access to the GitOps repository: a workflow in the application repository can check it out with a short-lived GitHub App token (`actions/create-github-app-token`; `GITHUB_TOKEN` cannot write to another repository), run steps 2–3 and open the pull request.

### Promote between clusters

Copy the pinned package (or point the other cluster's Release at the same vendored directory), render, open a pull request.

### Roll back

`git revert` the merge. The previous `rendered/` comes back and Flux or Argo CD apply it.

### Urgent fix

`ct render` runs locally in seconds and needs no network: render, commit, push. CI only verifies.

## CI: verify what is committed

The check is: render again and make sure nothing changed, new files included. Use the **same ct version** that wrote the `ct.lock` files.

```yaml
# .github/workflows/render.yml in the GitOps repository
name: render
on: pull_request
jobs:
  verify:
    runs-on: ubuntu-latest
    env:
      CT_VERSION: v0.1.0-beta.12   # the version in ct.lock
    steps:
      - uses: actions/checkout@v4
      - name: Install ct
        run: |
          curl -fsSLo /usr/local/bin/ct \
            "https://github.com/cloudticon/ct/releases/download/${CT_VERSION}/ct-linux-amd64"
          chmod +x /usr/local/bin/ct
      - name: Render
        run: ct render releases/ -o rendered/ --locked --offline
      - name: Committed output matches
        run: |
          git status --porcelain rendered/
          test -z "$(git status --porcelain rendered/)"
```

`--locked` fails when an import is not pinned or a pin is unused (`lock-mismatch`) or the lock was written by another ct (`ct-version-mismatch`); `--offline` makes sure the vendored copy is complete. Add `--error-format json` to feed diagnostics to another tool.

If you prefer CI to render and commit to the pull request branch instead, commit with a GitHub App token: commits made with `GITHUB_TOKEN` do not trigger other workflows. Never let CI commit to `main`.

## `ct apply` next to GitOps

`ct apply` stays the tool for development clusters and hand-run releases. It does not fight a GitOps tool:

- Objects rendered by `ct render` carry no `ct.cloudticon.com/instance` label, so `ct apply` refuses to take them over (`not-owned`) unless `--adopt`.
- Fields owned by another field manager (Flux's `kustomize-controller`, Argo CD) are a `field-conflict` unless `--force-conflicts`.
- Prune and `ct delete` only remove objects that carry the release's label and the UID ct applied; Namespaces and CRDs are kept unless asked.

To move a release from `ct apply` to GitOps: render it with `ct render`, compare the result with the live objects (`flux diff kustomization` or the Argo CD diff view), let the GitOps tool take the objects over, then remove the old inventory ConfigMap `ct-inventory-<release>` and stop running `ct apply` for that release. Do **not** run `ct delete`: the live objects still carry the release's instance label, so it would delete what the GitOps tool now manages.

## Errors you will meet

| Code | Meaning | Fix |
| --- | --- | --- |
| `invalid-release` | a Release file does not parse, or two releases render to the same directory | fix the file; releases in one directory need different names |
| `values` | a `spec.values` file is found neither next to the Release nor in the package | check the path, relative to the Release file |
| `lock-mismatch` | `--locked` and an import is not pinned, a pin is unused, `ct.lock` is missing, or a dependency is not vendored | `ct lock` in the package, then `ct vendor` again |
| `package-hash-mismatch` | a package's files differ from the hash in `ct.lock` | someone edited a vendored copy: re-vendor, never edit `vendor/` by hand |
| `ct-version-mismatch` | the running ct is not the one that wrote `ct.lock` | install that version, or upgrade ct and re-run `ct lock` |
| `secret-data` | a rendered `Secret` carries `data`/`stringData` | use the cluster's secret operator, or `spec.allowSecretData: true` |
| `import-outside-package` | an import leaves the package (`../`, absolute path, symlink out, unsupported file type) | move the file into the package |
| `timeout`, `memory-limit` | the render ran too long or grew too big | look for a runaway loop in the package |

Every other code (`unknown-field`, `invalid-value`, ...) is the same as for `ct template`; the full list is in [Diagnostics and exit codes](diagnostics.md).

## Package image and `CtRelease`

Instead of rendering in CI, an application repository can publish its package as an OCI image and let the `ct-controller` render it in the cluster. `ct build --image <repo> --tag <sha> --set image=<app image>:<sha> --push` builds a reproducible image (ct, the package, its vendored dependencies and the build-time values) whose entrypoint is `ct contract render`; a push to `main` builds the image, Flux bumps the tag in the `CtRelease`, and the controller renders it in a closed Job. See the `ct build` section of the [README](../README.md#package-image--ct-build); the controller guide is [ct-controller](ct-controller.md).

## Not there yet

These are planned in the [RFC](rfc/gitops-delivery.md#what-ct-needs) and not available today:

- `--error-format github|sarif` for pull request annotations, and `ct diff --against <dir>` for pull request comments.
- A hook API for migration Jobs (Argo CD hook/sync-wave and Flux `force` annotations). Until then, split strict ordering into separate Flux Kustomizations with `dependsOn` and `wait`, or write the annotations in `main.ct`.
- A `setup-ct` GitHub Action and ready-made render and vendor workflows.
- Pushing rendered output as an OCI artifact (`ct push` / `ct pull`) and an Argo CD Config Management Plugin. Package images (`ct build`) and the in-cluster controller ([ct-controller](ct-controller.md)) exist.
