# End-to-end test: `ct build` + `ct-controller` + Flux on kind

`run.sh` builds `ct` and `ct-controller` from this repository, creates a disposable kind cluster, installs Calico, Flux `v2.10.2` and the controller (`kubectl apply -k deploy/controller`), pushes package images with `ct build --push` to a local registry and checks the whole chain. It is a manual test, not part of `go test ./...`.

```bash
export KUBECONFIG="$(mktemp -d)/kind-ct.yaml"   # never ~/.kube/config
test/e2e/controller/run.sh                      # about 5 minutes
```

Requirements on `PATH`: `docker`, `go`, `kind` (tested with v0.33.0), `kubectl` and the `flux` CLI `v2.10.2`. The script stops unless `KUBECONFIG` is a single file in a temporary directory and its current context is `kind-ct-test` (checked before anything else and again after the cluster is created); it refuses to reuse an existing `ct-test` cluster. It deletes the cluster at the end; `E2E_KEEP=1` keeps it (and the first failure leaves it as it was). Every assertion prints `PASS: …`, a failure prints `FAIL: …` with the state of the CtReleases, Kustomizations, Jobs and controller logs.

## Setup

- **Registry**: go-containerregistry's in-process registry (`crane registry serve`, the version pinned in `go.mod`) on host port 5001, so nothing comes from Docker Hub except the kind node image. The nodes reach it through the gateway of the `kind` Docker network (`E2E_REGISTRY_HOST` overrides it, e.g. `host.docker.internal` on Docker Desktop).
- **Images**: every image the cluster needs (Flux, Calico, agnhost, pause) is copied, `linux/amd64` only, into that registry, and containerd on the nodes uses it as a mirror of `ghcr.io`, `registry.k8s.io` and `quay.io`. The nodes need no internet access, and `kind load` (which fails for multi-platform images with Docker's containerd image store) is not used. The controller image is built from `Dockerfile.controller` and pushed there as `localhost:5001/ct-controller:e2e`.
- **CNI**: Calico `v3.31.2` (manifest checked against a pinned sha256, IPIP off). kindnet in kind v0.33.0 watches NetworkPolicies, but enforces them with nftables queues; on a kernel without `CONFIG_NFT_QUEUE` it enforces nothing (only its logs show the nftables errors), so it is not used.
- **kind node**: `kindest/node:v1.37.0` (the default of kind v0.33.0) with `failCgroupV1: false` (Kubernetes 1.35+ refuses cgroup v1 hosts) and containerd's `restrict_oom_score_adj` (for sandboxes without `CAP_SYS_RESOURCE`); both are harmless elsewhere.
- **Packages** (`testdata/`): `pkg` (a Deployment, Service and ConfigMap from `github.com/cloudticon/k8s`, locked in `ct.lock`) and `pkg-broken` (the same with a bug on line 11). `ct` is built with the version in `testdata/pkg/ct.lock` (`v0.0.0-e2e`), as `ct build` requires. Images: `t1` = `pkg`, `t2` = `pkg-broken`, `t3` = `pkg` with `--set replicas=2 --set message="from the build"`.

## Assertions

1. `CtRelease` `e2e/app` at `t1` is `Ready=True` within 120 s; the Deployment, Service and ConfigMap exist, and `spec.values` won over the package values.
2. **Feature gate**: the `Kustomization` with an `ExternalArtifact` source applies the artifact (with the gate on, see below); `status.lastRenderedImage` is exactly `<repo>@<digest printed by ct build>`.
3. `t2` gives `Rendered=False/RenderFailed` with `main.ct:11:71 unknown-values-key …` and `status.diagnostics[0]` = `main.ct:11`; `Ready` is not `True`; the objects' `resourceVersion`s and the artifact stay the same.
4. **Isolation**: pods labelled `ct.cloudticon.com/render=true` in the release namespace cannot connect (agnhost `connect --timeout 5s`) to the controller Service, the API Service or the host registry (outside the cluster), and an unlabelled pod cannot connect to a labelled server; without the label the same connections to the API, the host and the server work. (The controller Service itself only admits `flux-system`, so it is closed to every pod in the namespace.)
5. **Last good after a restart**: with `t2` (broken) as the current spec, the package images are removed from the node and the controller pod is deleted. A `Restored` event follows, the `ExternalArtifact` is back at the `t1` revision, the forced Kustomization reconcile downloads and applies it, the node pulled `<repo>@<t1 digest>` again, `Rendered` is `RenderFailed` again for `t2`, and no object changed.
6. Deleting the `CtRelease` removes its `ExternalArtifact`, Jobs and ConfigMaps.
7. **Migration (spec 4.13)**: `e2e-mig/mig` is first applied by the Kustomization `flux-system/apps` from `ct render` output (pushed as an OCI artifact: the test has no Git server, but the objects land in the inventory of a kustomize-controller Kustomization as with Git). Then step 1 (`CtRelease` + suspended `mig-ct`), step 2 (`kustomize.toolkit.fluxcd.io/prune: disabled` patched into `apps`), step 3 (the objects leave `apps`, `mig-ct` resumed) and step 4 (the prune annotation disappears on its own). The Deployment keeps its uid, `.spec`, rollout revision, ReplicaSet and pod (0 restarts), and `mig-ct`'s inventory holds it.
8. The time from `kubectl patch` of the tag (`t3`) to `Ready=True` is printed; `t3` also checks the value order: `replicas` from the build, `message` from `spec.values`.

## Results (2026-12-21, kind v0.33.0, Kubernetes v1.37.0, Calico v3.31.2, Flux v2.10.2)

All assertions pass.

| Question | Answer |
| --- | --- |
| Does kustomize-controller v1.10.3 (Flux v2.10.2) need a feature gate for `ExternalArtifact`? | **Yes.** Without it: `Stalled=True AccessDenied: can't access 'ExternalArtifact/e2e/app', ExternalArtifact feature gate is disabled`. `run.sh` adds `--feature-gates=ExternalArtifact=true` to the `kustomize-controller` Deployment (`E2E_NO_FEATURE_GATE=1` skips the patch to see the failure). How to set it in a cluster repository: [docs/ct-controller.md](../../../docs/ct-controller.md#flux-feature-gate). |
| What imageID does a pod report for the package image? | `localhost:5001/e2e-ct@sha256:<manifest digest>`, the digest `ct build` prints (containerd 2.3, image pulled from a registry), not the config digest. `status.lastRenderedImage` is that reference. |
| Does the pinned `repo@<digest>` pull on restore? | Yes: after the images were removed from the node, the restore Job pulled `localhost:5001/e2e-ct@sha256:…` and rendered. |
| Time from `kubectl patch` of the tag to `Ready=True` | 10.7–10.8 s (a new `CtRelease` to `Ready`: 10.7–12.8 s; artifact back after a controller restart: 24–27 s; over four full runs). |
| Does the takeover keep `metadata.generation`? | **No, and it cannot**: the Deployment registry bumps `generation` on every annotation change, and steps 2 and 4 add and remove the prune annotation, so it goes 1 → 2 → 3. There is no rollout: spec, `deployment.kubernetes.io/revision`, ReplicaSet and pod stay the same. The test compares those instead. |

Found and fixed while writing the test (separate commits with unit tests):

- The `package-hash` annotation was different in every render pod: the values file is mounted from a ConfigMap (`values.yaml -> ..data/values.yaml -> ..<timestamp>/values.yaml`) and the hash took the resolved, timestamped path. Every re-render of the same image and values gave other bytes.
- A restore rendered with the pinned digest as `--package-ref` and published under the revision `restore@…`, so after a restart Flux re-applied changed annotations. The last-good ConfigMap now keeps the original image reference.
- The `ct-apply` Role in `docs/ct-controller.md` lacked read access to ReplicaSets and Pods, which Flux's health check of a Deployment needs with `wait: true` (`HealthCheckFailed: … replicasets.apps is forbidden`). Fixed in the docs and in `testdata/ct-apply.yaml`.
