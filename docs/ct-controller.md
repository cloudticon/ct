# `ct-controller`: render package images in the cluster

`ct-controller` renders a package image into Kubernetes objects inside the cluster and hands the result to Flux. A push to `main` in the application repository builds the package image ([`ct build`](../README.md#package-image--ct-build)), Flux bumps its tag in a `CtRelease`, the controller renders the image in a closed Job and publishes the result as a Flux `ExternalArtifact`, and a Flux `Kustomization` applies it. No manifests are committed anywhere.

```
app repo push ─► ct build --push ─► ghcr.io/acme/app-ct:<tag>
                                        │ Flux image automation bumps spec.image
                                        ▼
                       CtRelease ─► render Job (no network, no token) ─► ct-controller
                                                                          │ checks the result, stores a tar.gz
                                                                          ▼
                       Flux Kustomization ◄── ExternalArtifact (URL of the controller's HTTP server)
```

The controller never runs package code itself and never applies manifests. It reads no Secrets.

## Install

Requirements: Flux with the `ExternalArtifact` resource and its feature gate on in `kustomize-controller` (Flux `v2.10.2` was used, see below) and a CNI that enforces NetworkPolicy (the render Job is closed with one).

Every release publishes `ct-controller.yaml` (CRD, namespace, RBAC, Service, NetworkPolicy and Deployment) next to the binaries, and the image `ghcr.io/cloudticon/ct-controller:<tag>` (public, `linux/amd64`). Apply the manifest of the release you use:

```bash
kubectl apply -f https://github.com/cloudticon/ct/releases/download/v0.1.0-beta.5/ct-controller.yaml
```

Maintainers: GHCR creates a new package private, and the `org.opencontainers.image.source` label in `Dockerfile.controller` only links it to the repository. After the first tagged release the owner must check that the `ghcr.io/cloudticon/ct-controller` package is public (package settings), or `ct-system` will need a pull secret.

With GitOps, commit that file to the cluster repository (for example `infrastructure/controllers/ct-controller.yaml`) and let Flux apply it. The same files are in [`deploy/controller`](../deploy/controller) (`kustomization.yaml` lists them); the image there is `:latest`, a release replaces it with its tag.

The controller runs in `ct-system`, one replica. Flags (defaults in brackets): `--metrics-addr` (`:8080`), `--probe-addr` (`:8081`, `/healthz` and `/readyz`), `--artifact-addr` (`:9090`), `--artifact-dir` (`/data`), `--artifact-base-url` (`http://ct-controller.ct-system.svc.cluster.local:9090`), `--leader-elect` (`true`).

RBAC is a ClusterRole without any access to Secrets: `ctreleases` and their status, `externalartifacts`, `kustomizations` (read), `jobs`, `pods` and `pods/log` (read), `configmaps` (get, create, update, delete), `networkpolicies` (get, create, update, list), both read live and never cached (no watch), events, and a Lease in `ct-system` for leader election. The NetworkPolicy lets only the `flux-system` namespace reach port 9090.

### Flux feature gate

Flux `v2.10.2` still needs a feature gate in `kustomize-controller` to accept an `ExternalArtifact` as `sourceRef` (verified by the kind e2e test, [`test/e2e/controller`](../test/e2e/controller)). Without it the `Kustomization` stalls:

```
Ready=False AccessDenied: can't access 'ExternalArtifact/meetme/meetme', ExternalArtifact feature gate is disabled
```

Turn it on in the Flux installation of the cluster repository, `clusters/<name>/flux-system/kustomization.yaml`:

```yaml
apiVersion: kustomize.config.k8s.io/v1beta1
kind: Kustomization
resources:
  - gotk-components.yaml
  - gotk-sync.yaml
patches:
  - target: { kind: Deployment, name: kustomize-controller }
    patch: |
      - op: add
        path: /spec/template/spec/containers/0/args/-
        value: --feature-gates=ExternalArtifact=true
```

If the `kustomize-controller` container already has a `--feature-gates=` argument, you can add `ExternalArtifact=true` to its comma-separated list instead of adding the flag on its own. Check after the next Flux reconcile with `kubectl -n flux-system get deploy kustomize-controller -o jsonpath='{.spec.template.spec.containers[0].args}'`.

## `CtRelease`

```yaml
apiVersion: ct.cloudticon.com/v1alpha1
kind: CtRelease
metadata:
  name: meetme
  namespace: meetme
spec:
  image: ghcr.io/krs2k/meetme-ct:main-7b37f7c-1797846481 # {"$imagepolicy": "flux-system:meetme-ct"}
  pullSecretRef: { name: ghcr-pull }     # optional; a private image needs it
  releaseName: meetme                    # default: metadata.name
  values:                                # optional, any object; not for secrets
    server: { publicUrl: https://meetme.krs2k.dev }
  timeout: 2m                            # default 2m, at most 10m
  suspend: false
```

The result lands in the namespace of the `CtRelease`; objects for another namespace, cluster-scoped objects and Secrets with data are rejected (`PolicyViolation`), and so is a result file that holds more or fewer than one object or whose name is not a single `*.yaml` file name. The artifact holds one file per object and a `kustomization.yaml` written by the controller that lists exactly those files; a `kustomization.yaml` from the image is never published. `values` are visible in Git and in the resource, so they must not be secrets. Values merge in this order, the last wins: the package's `values.*`, the values baked in by `ct build --set`, then `spec.values`.

A render starts when `metadata.generation` changes (image, values, timeout) or when the previous attempt failed with a transient error (`ImagePullFailed`, `Timeout`, `IsolationBroken`), retried with a backoff of up to 5 minutes. `RenderFailed` is not retried until the spec changes: the same image and values give the same error.

### Conditions and reasons

The reasons are part of the API of the resource.

| Condition | Reason | Meaning |
| --- | --- | --- |
| `Rendered` | `Rendered` | the current spec rendered and the artifact is published |
| | `Progressing` | a render Job is running (`Unknown`); when the Job could not be created, the message says why and the start is retried |
| | `RenderFailed` | the package failed to render; `status.diagnostics` has the first 20 diagnostics (code, file, line, column, message) |
| | `ImagePullFailed` | the pod never started (wrong tag, missing `pullSecretRef`) |
| | `ContractUnsupported` | the image speaks another render contract than v1 |
| | `OutputInvalid` | no valid result envelope in the pod log (missing, truncated, bad checksum or size, no image digest): a broken or rogue image. An honest image whose result is over 4 MiB after gzip reports `RenderFailed` with the diagnostic `render-output-too-large` instead |
| | `PolicyViolation` | the result breaks the policy above; nothing is published |
| | `Timeout` | the render did not finish within `spec.timeout` |
| | `IsolationBroken` | another NetworkPolicy in the namespace selects the render pods and allows them traffic, so the render was not started; retried with backoff (see [Limits](#limits)) |
| `Applied` | `Applied` | a Kustomization applied exactly this artifact revision |
| | `ApplyPending` | the Kustomization has not applied this revision yet |
| | `ApplyFailed` | the Kustomization reports an error (a denied kind, a failing health check); its message is copied |
| | `NoKustomization` | no Kustomization in the namespace uses this `ExternalArtifact` (a warning) |
| `Ready` | | `Rendered` and `Applied` are both `True` for the current generation |

Other status fields: `observedGeneration`, `lastAttemptedImage`, `lastRenderedImage` (the digest the pod actually ran), `ct` (the ct version from the envelope) and `artifact` (`revision`, `digest`). The artifact revision is `<tag>@<image digest>/values@sha256:<hash>`: the same image and values give the same artifact, so Flux applies nothing again. The controller emits an Event for every state change.

```bash
kubectl get ctrelease -A
kubectl describe ctrelease -n meetme meetme
```

## Apply the artifact with Flux

The `Kustomization` lives in the application namespace, because `serviceAccountName` must be in the namespace of the Kustomization. The `ct-apply` account gets a Role only for the kinds the application uses; widening the list is a reviewed change to this Role. With `wait: true`, Flux checks the health of a Deployment as this account and lists its ReplicaSets and Pods, so the Role also needs read access to them; without it the Kustomization fails with `HealthCheckFailed: ... replicasets.apps is forbidden` after its timeout.

```yaml
apiVersion: v1
kind: ServiceAccount
metadata: { name: ct-apply, namespace: meetme }
---
apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata: { name: ct-apply, namespace: meetme }
rules:
  - apiGroups: [apps]
    resources: [deployments]
    verbs: [get, list, watch, create, update, patch, delete]
  - apiGroups: [batch]
    resources: [cronjobs, jobs]
    verbs: [get, list, watch, create, update, patch, delete]
  - apiGroups: [""]
    resources: [services, configmaps]
    verbs: [get, list, watch, create, update, patch, delete]
  - apiGroups: [networking.k8s.io]
    resources: [ingresses, networkpolicies]
    verbs: [get, list, watch, create, update, patch, delete]
  - apiGroups: [traefik.io]
    resources: [middlewares]
    verbs: [get, list, watch, create, update, patch, delete]
  # Read only, for the health checks of wait: true.
  - apiGroups: [apps]
    resources: [replicasets]
    verbs: [get, list, watch]
  - apiGroups: [""]
    resources: [pods]
    verbs: [get, list, watch]
---
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata: { name: ct-apply, namespace: meetme }
roleRef: { apiGroup: rbac.authorization.k8s.io, kind: Role, name: ct-apply }
subjects:
  - { kind: ServiceAccount, name: ct-apply, namespace: meetme }
---
apiVersion: kustomize.toolkit.fluxcd.io/v1
kind: Kustomization
metadata: { name: meetme-ct, namespace: meetme }
spec:
  interval: 10m
  prune: true
  wait: true
  serviceAccountName: ct-apply
  sourceRef:
    kind: ExternalArtifact
    name: meetme          # the CtRelease name
  path: ./
```

Flux must reach the controller's Service (`ct-system`, port 9090) from `flux-system`; the install manifest's NetworkPolicy allows exactly that.

## Roll back and hotfix

- Roll back: suspend the image automation (`flux suspend image update <name>`), set the previous tag in `CtRelease.spec.image` and commit. This is the same model as for plain images.
- Hotfix of the application image without a new package: set the package's image value (for example `spec.values.image`) in the `CtRelease`.
- `spec.suspend: true` stops rendering the `CtRelease`; the published artifact stays, also after a controller restart (the last good state is restored, the current spec is not rendered until `suspend` is `false` again).

## Delete a `CtRelease`

Deleting a `CtRelease` garbage-collects its `ExternalArtifact` and removes its artifacts from the store. The `Kustomization` that applies it then fails on its missing source and prunes nothing: the application keeps running as it was. To remove the application, delete the `Kustomization` (with `prune: true` it deletes the objects it applied) or suspend it before you delete the `CtRelease`, depending on whether the objects should go or stay.

## After a restart

Artifacts live in an `emptyDir`. After every successful render the controller records the pinned image digest in `status.lastRenderedImage`, and the values, the pinned digest and the image reference (`spec.image` at that render) in a ConfigMap `<name>-ct-last-good`. On start it renders that last good state first, pulling the pinned digest but rendering with the recorded reference (the `ct.cloudticon.com/package` annotation) and publishing under the original revision, and only then the current spec, so the artifact is back even when the current spec is broken. Nothing is rendered before this restore pass is done (deleting a `CtRelease` is never held back); a release whose restore fails is retried with backoff and does not hold back the others. The result is deterministic, so the artifact digest does not change and Flux applies nothing again. Until the restore Jobs finish, Flux cannot download the artifact and reports an error, but the cluster does not change.

## End-to-end test

[`test/e2e/controller/run.sh`](../test/e2e/controller) runs the whole chain on kind (Calico, Flux `v2.10.2`, `ct build --push` to a local registry, the controller from this repository). Measured there: a new `CtRelease` is `Ready` about 11 s after it is created, and about 11 s after `kubectl patch` of its tag; after a controller restart the last good artifact is back about 25 s later, with the same revision and bytes. Render pods report the pulled image as `<repo>@sha256:<manifest digest>`, so `status.lastRenderedImage` is the digest `ct build` printed and the pinned reference pulls on restore.

## Limits

- State is in `emptyDir`: one replica, no persistence. The previous artifact is kept in memory only and is lost on restart.
- The `ct-controller` image is published for `linux/amd64` only.
- Package images are `linux/amd64` only (`ct build` builds no other platform), so render Jobs need `linux/amd64` nodes.
- The result goes to the namespace of the `CtRelease` only, namespaced kinds only.
- Render isolation needs every NetworkPolicy of the namespace to leave the render pods alone. NetworkPolicies are additive: a policy of the application that selects the render pods (for example `podSelector: {}`) and allows any ingress or egress opens them, whatever `ct-render-isolation` says. Give such policies a `podSelector` that excludes the render label, for example `matchExpressions: [{ key: ct.cloudticon.com/render, operator: DoesNotExist }]`. Before every render the controller lists the namespace's NetworkPolicies; if one other than `ct-render-isolation` selects the render pods and allows traffic, it starts no Job and sets `Rendered=False` with `IsolationBroken`.
- Render Jobs have no network and no service account token, run as UID 65532 with a read-only root filesystem, and are limited to 1 CPU, 512 MiB memory and 16 MiB ephemeral storage. A render longer than `spec.timeout` (at most 10 minutes) fails.
- Flux `Alert` notifications are not configured by the controller.
