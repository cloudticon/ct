# RFC: delivering ct releases with GitOps (Flux and Argo CD)

- **Status:** draft for discussion
- **Scope:** ct CLI, render engine, GitHub Actions, `krs2k/krs-infra` as the first production user
- **Related:** [ct as an AI-friendly replacement for Helm](ai-friendly-helm-replacement.md)

## Summary

ct renders **before the cluster**, in the GitOps repository, and commits plain YAML next to the values it was rendered from. Flux or Argo CD apply that YAML with their own apply, prune, drift detection and health checks. Nothing ct-specific runs in the cluster.

- **Package**: the `.ct` sources live in the application repository, like a Helm chart.
- **Release**: the values and a pinned copy of the package live in the GitOps repository.
- **Rendered manifests**: committed in the same pull request as the change that produced them, so the reviewer sees the exact diff of what will reach the cluster.

A ct operator that renders in the cluster (a `CtRelease`, comparable to Flux's helm-controller) stays possible, but it is optional, comes later, and is allowed only with the controls listed below. The CLI, CI, an Argo CD plugin and the operator share one render library, so they produce the same bytes and the same diagnostics.

## Why

ct's value is the authoring loop: edit, render, read a precise error that points at a line of `main.ct`, fix. That loop happens before merge. Rendering in CI keeps diagnostics rich (JSON, PR annotations) and gives a reviewable, deterministic diff. Rendering in the cluster turns the same diagnostics into a truncated status condition and makes the cluster run template code.

The design also has to fit how teams already run GitOps:

- application code and environment configuration in separate repositories;
- values owned by whoever runs the cluster, not by application CI;
- Flux and Argo CD as the appliers, both supported, neither required;
- coding agents working in application repositories without write access to the GitOps repository.

Alternatives considered:

| Option | Why not the default |
| --- | --- |
| Render in app CI, push a manifest artifact | App CI would need every environment's values. |
| Render at deploy time in an operator | No reviewable diff before deploy; template code runs in the cluster; an operator is a second product to maintain (CRD versions, RBAC, images, upgrades). Kept as an optional later phase. |
| Argo CD Config Management Plugin | Argo only; renders inside the shared repo-server, where a render loop or memory bomb affects every application. Kept as an option for single-tenant Argo. |
| Push rendered manifests as an OCI artifact | Adds registry credentials (ghcr pulls need a classic PAT) and signing, with no gain for a single cluster. Kept for multi-cluster and air-gapped use. |

## Design

### Package (application repository)

```
deploy/
  main.ct
  values.json        # defaults
  ct.lock            # imports pinned to commit SHA + content hash, and the ct version
```

The package is developed where the application is. Application CI runs `ct check` (every values variant) and never needs environment values. A release of the package is a git tag; later it can also be published as an OCI artifact (`ct push`) with the same content.

### Release (GitOps repository)

```yaml
# releases/krs/pagi.yaml — not under any path Flux or Argo applies
apiVersion: ct.cloudticon.com/v1alpha1
kind: Release
metadata:
  name: pagi
  namespace: pagi
spec:
  package: vendor/github.com/pagi-mobile/api/deploy   # pinned copy, hash in ct.lock
  values: [values.yaml, values-krs.yaml]
```

The `Release` schema is the schema of the future `CtRelease` CRD from day one, so moving a release to the operator later is not a format migration.

The package is **vendored** into the GitOps repository (`ct vendor`): rendering is offline, needs no token for another organisation's private repository, and the vendored diff is part of the review.

### Rendered manifests (GitOps repository)

`ct render releases/ -o rendered/` writes:

```
rendered/krs/pagi/
  kustomization.yaml               # generated, lists the files below
  apps-v1-Deployment-pagi-api.yaml # one file per object, stable names
  ...
```

- No inventory ConfigMap: Flux and Argo own prune.
- Provenance annotations on every object: package ref and hash, release name, and optionally the source position (`ct.cloudticon.com/source: main.ct:12:3`) so an error in the Flux or Argo UI leads back to the code.
- No secret data: rendering a `Secret` with `data`/`stringData` fails unless explicitly allowed. Secrets come from the cluster's secret operator (Infisical, External Secrets).
- ct owns only `rendered/`. Anything a person or another bot edits lives elsewhere (see image tags).

### Flow

1. **A package changes.** The author tags a release in the application repository. A workflow there checks out the GitOps repository with a short-lived token from a GitHub App (`actions/create-github-app-token`; the built-in `GITHUB_TOKEN` cannot write to another repository), runs `ct vendor` from its own checkout, and opens a pull request. Agents working in the application repository never need access to the GitOps repository. Renovate with a custom manager is an alternative to the workflow.
2. **Values change.** Someone edits `values-*.yaml` in the GitOps repository and opens a pull request.
3. **Render on the pull request.** A workflow in the GitOps repository runs `ct render --locked` and commits the result to the **pull request branch**, never to `main`. A person or agent can do the same locally; CI then only verifies with `ct render --locked && git diff --exit-code`. Diagnostics are posted as PR annotations (`--error-format github`).
4. **Review and merge.** The diff of `rendered/` is exactly what will be applied.
5. **Apply.** Flux or Argo CD reads `rendered/<cluster>/<release>`.

Rollback is `git revert`. Promotion between environments is a pull request that copies the pinned package. An urgent fix needs only a local `ct render` and a push, without waiting for CI.

Commits made with `GITHUB_TOKEN` do not trigger other workflows, so the render workflow either uses the GitHub App token for its commit or runs the verification in the same job.

### Flux

```yaml
apiVersion: kustomize.toolkit.fluxcd.io/v1
kind: Kustomization
metadata: { name: pagi, namespace: flux-system }
spec:
  sourceRef: { kind: GitRepository, name: flux-system }
  path: ./apps/pagi          # overlay, see image tags
  prune: true
  wait: true
```

### Argo CD

```yaml
apiVersion: argoproj.io/v1alpha1
kind: ApplicationSet
spec:
  generators: [{ git: { directories: [{ path: rendered/krs/* }] } }]
  template:
    spec:
      source: { path: '{{path}}' }
      syncPolicy: { automated: { prune: true, selfHeal: true } }
```

### Image tags

ct does not manage image tags. The rendered output keeps a stable placeholder image, and a hand-owned overlay applies the tag:

```yaml
# apps/pagi/kustomization.yaml — never written by ct
resources: [../../rendered/krs/pagi]
images:
  - name: ghcr.io/krs2k/pagi-api
    newName: ghcr.io/pagi-mobile/api # {"$imagepolicy": "flux-system:pagi-api:name"}
    newTag: main-b11fdf9-1797760381  # {"$imagepolicy": "flux-system:pagi-api:tag"}
```

Flux image automation keeps working unchanged, and an image bump never needs a re-render (no bot → CI → bot loop). Argo users do the same with Argo CD Image Updater's kustomize support.

### Ordering and migration Jobs

Flux has no hooks. A single ct hook API emits both Argo annotations (`argocd.argoproj.io/hook`, `sync-wave`) and Flux's `kustomize.toolkit.fluxcd.io/force: enabled`, with a Job name derived from the image tag so an immutable Job is recreated. Where order is strict, the release is split into separate Flux Kustomizations with `dependsOn` and `wait`.

### Optional later: the ct operator

A `CtRelease` that reads the package from a Flux `OCIRepository` and values from `valuesFrom`, renders and applies, with helm-controller-like convenience. It ships only with all of these:

1. Inputs only from digest-pinned, signed source artifacts. No network and no git during render.
2. Render outside the controller process: no service account token, memory and CPU limits, a hard timeout, no egress.
3. Apply by impersonating a per-release `serviceAccountName` with namespace-scoped RBAC; cluster-scoped kinds only from an allowlist.
4. Diagnostics as JSON in status conditions and Events (code, file, line).

Trigger to build it: a cluster or team where the pull-request render step is not acceptable, after the engine work below is done.

### Optional: Argo CD plugin and OCI artifacts

- **Argo CD CMP**: a sidecar image running `ct render` on the package. Single-tenant installations only.
- **OCI**: `ct push` / `ct pull` for packages and for rendered output. One tar+gzip layer with media type `application/vnd.oci.image.layer.v1.tar+gzip` works with both Flux `OCIRepository` and Argo CD OCI sources; metadata goes in OCI annotations, never in the layer, because both tools apply every YAML/JSON file they find. Push from GitHub Actions with `GITHUB_TOKEN` (`packages: write`); sign with cosign (`id-token: write`). Flux verifies signatures natively; Argo CD does not.

## What ct needs

### P0: render engine (every placement, including CI)

CI renders code from other repositories while holding a write token, so these block the CI flow too.

- Confine imports to the package root: resolve symlinks, no host files (today `import x from "../outside.json"` lands in the output), no parent `node_modules` or `tsconfig.json`, `..` rejected in remote sub-paths.
- Deterministic runtime: fixed time source and seeded or removed `Math.random` (today `Date.now()` differs on every run).
- Engine-level default timeout and a memory cap; timeouts and size limits on git clones.
- Do not mutate the caller's `Values`; no dependency on `HOME` (cache dir from options or `CT_CACHE_DIR`).

### P0: GitOps flow

- `ct.lock`: imports pinned to commit SHA and content hash, plus the required ct version; a mismatch is an error with a new stable diagnostic code.
- `ct vendor`, `--locked` and `--offline`.
- `ct render <release file|dir> -o <dir>`: one file per object, generated `kustomization.yaml`, provenance annotations, no inventory, no release labels (or `managed-by` set to the GitOps tool), optional empty namespace.
- Refuse `Secret` data in rendered output unless allowed.

### P0: `ct apply` (still used for development and by hand on real clusters)

- Prune and delete only objects whose labels match the release, with a UID precondition; the inventory is a hint, not authority.
- Never prune Namespaces or CRDs without opt-in; refuse to prune when the render is empty.
- Field manager per release, no `Force` by default, explicit adoption of objects owned by other tools; ct's instance label always wins.
- A Lease per release and inventory writes with `resourceVersion`.

### P1

- `--error-format github|sarif` for PR annotations.
- Hook API (Argo and Flux annotations).
- Hardened git: isolated config, https only, optional host allowlist, content-addressed cache without in-place deletes.
- Move the render pipeline from `internal/cli` to `pkg/render`.
- `ct diff --against <dir>` for PR comments.

### P2

- GitHub Actions: setup-ct (pinned version, checksum), render-on-PR, vendor-and-open-PR.
- `ct push` / `ct pull` (packages and rendered output).
- Argo CD CMP image.
- Values schema shipped in the package.
- Helm interoperability so teams can switch one chart at a time: `helmChart()` as a dependency, or a converter from a chart to a ct package skeleton.

### P3

- The ct operator.

## First production user: krs-infra

1. Start with `apps/pagi`: 1033 of its 1771 lines are `cronjobs.yaml`, the most repetitive part.
2. Add `releases/krs/pagi.yaml`, vendor the package, render to `rendered/krs/pagi`, and turn `apps/pagi/kustomization.yaml` into the overlay above.
3. Check that `kustomize build apps/pagi` gives the same objects before and after (dyff) before merging.
4. `ImageUpdateAutomation` scans `./apps`; the overlay stays there, so it keeps working.
5. Then the rest of the apps. Infrastructure (HelmReleases, operators, CNPG) stays as it is.

## Open questions

1. Render workflow commits to the PR branch, or authors render locally and CI only verifies? Both are supported; which is the documented default?
2. Vendoring forever, or switch to OCI packages once a registry pull credential is acceptable?
3. Where should `rendered/` live: `rendered/<cluster>/<release>` at the root (proposed) or under `apps/`?
4. GitHub App workflow in each application repository, or Renovate with a custom manager for ct packages?
5. Helm interoperability: embed the Helm SDK in `helmChart()`, emit a Flux `HelmRelease`, or a one-off converter?
