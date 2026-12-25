# AGENTS.md — working on cloudticon/ct

`ct` is a Go CLI that renders Kubernetes packages written in TypeScript (`main.ct`), validates them and applies them. This file is for coding agents contributing to this repository. (Instructions for agents writing `main.ct` live in the `AGENTS.md` that `ct init` generates.)

## Verify every change

Run all of these from the repository root before you commit. Each must exit 0.

```bash
test -z "$(gofmt -l .)" || (gofmt -l . && exit 1)   # formatting; fix with: gofmt -w .
go vet ./...
go test -race ./...
go build -ldflags="-s -w" -o ct ./cmd/ct             # then delete ./ct, it is not tracked
```

`.github/workflows/build.yml` runs the same checks, and the examples below. Unit tests use a fake cluster (`pkg/k8s/k8stest`) and need no Kubernetes access.

### Examples of the documentation

Every `ts`/`typescript` block of `README.md` and `docs/*.md` must appear line for line (indentation aside) in a `.ct` or `.ts` file of a project `examples/<name>/`, and every project must hold such a block. `go test ./...` checks that offline; the `examples` job of `build.yml` also renders each project, with all its values variants, and a fresh `ct init` project. After a change to a block, a project, the scaffold or the renderer, run the same step (it downloads the libraries from GitHub):

```bash
go build -ldflags="-s -w" -o ct ./cmd/ct
CT_BIN="$PWD/ct" go test -count=1 -v ./examples      # then delete ./ct
```

- To add an example, write `examples/<name>/main.ct` around the block, with the values it reads in `values.json` (and `values-<variant>.json` for the other branches of its conditions).
- An example that is broken on purpose has a file `expected-codes` with the diagnostic codes it must give, one per line.
- Only a block that cannot render (a signature, a made-up address) goes to `notRendered` in `examples/examples_test.go`, with the reason.

### End-to-end test of ct-controller (manual)

Changes to `ct build`, `ct contract render`, `cmd/ct-controller`, `internal/controller` or `deploy/controller` are also checked on kind with `test/e2e/controller/run.sh`. It is not part of `go test ./...`. It needs `docker`, `go`, `kind`, `kubectl` and the `flux` CLI `v2.10.2` on `PATH`, creates the cluster `ct-test` itself and deletes it at the end:

```bash
export KUBECONFIG="$(mktemp -d)/kind-ct.yaml"   # the kubeconfig rules below apply unchanged
test/e2e/controller/run.sh                      # E2E_KEEP=1 keeps the cluster for debugging
```

The script refuses to run unless `KUBECONFIG` is one file in a temporary directory and its current context is `kind-ct-test`. What it asserts and the measured results are in `test/e2e/controller/README.md`.

## Package map

```
cmd/ct/              CLI entry point
cmd/ct-controller/   in-cluster controller binary (CtRelease)
cmd/ct-devbox/       MCP server that switches `ct dev` environments on and off
api/v1alpha1/        CtRelease API types
deploy/controller/   ct-controller install manifests (CRD, RBAC, Deployment, ...)
deploy/devbox/       scripts of the box of ct-devbox (Dockerfile.devbox)
internal/applyerr/   cluster errors of apply as diagnostics with a position (ct apply, ct diff, ct dev)
internal/controller/ CtRelease reconciler, artifact store, output policy
internal/cli/        cobra commands: init, template, check, apply, diff, delete, explain, list, dev, types, lock, vendor, render, gen, build, contract
internal/dev/        `ct dev` runner (dev.ct config, patching, port-forward/log/sync wiring)
internal/devbox/     ct-devbox: state, worker, status, tools, Access login
internal/mapper/     ct content-mapper (TypeScript 7 content mapper for editors)
internal/output/     YAML/JSON serializer
internal/scaffold/   `ct init` (main.ct, values.json, AGENTS.md, CLAUDE.md templates)
pkg/engine/          esbuild transpiler + Goja runtime + values loading; exports of a package (`ct explain <package>`)
pkg/diag/            structured diagnostics (stable codes, positions, hints)
pkg/dts/             values.d.ts / globals.d.ts / dev.d.ts generation (`ct types`)
pkg/gen/             resource module generator (`ct gen`)
pkg/manifest/        pure object transforms: cleaning, namespaces, ordering, duplicates
pkg/validate/        Kubernetes schema and admission checks
pkg/explain/         offline field reference for built-in kinds (`ct explain`)
pkg/k8s/             cluster port: apply, dry-run plan, inventory, prune, exec, port-forward, logs; k8stest/ holds the fake
pkg/sync/            `ct dev` file sync
pkg/cache/           URL import cache
pkg/lock/            ct.lock, content hash, lock/vendor/offline resolution
pkg/release/         Release files (ct render)
pkg/pkgimage/        `ct build`: reproducible package image, push and tarball
pkg/rendercontract/  render contract v1: the result envelope of `ct contract render`
pkg/packages/        import parsing and dependency sync
examples/            TypeScript examples of README.md and docs/*.md as ct projects, rendered in CI
test/e2e/controller/ manual e2e test of ct build + ct-controller + Flux on kind (run.sh)
docs/                user guides (index: docs/README.md)
docs/rfc/            direction documents
```

## Rules

- **Diagnostic codes are a contract.** The constants in `pkg/diag/diag.go` ("Stable diagnostic codes") are matched by tools and agents. Never rename or repurpose one by accident; change a code only on purpose, update the tests that pin it, and say so in the commit message and the release notes.
- **Output is deterministic.** Rendering the same input must give byte-identical output: no map-iteration order, timestamps or random values in rendered objects, diagnostics or `--error-format json`. Sort before you print.
- **Never test against the default kubeconfig context.** On the owner's machine the default context is a real cluster. Do not run `ct apply`, `ct delete`, `ct dev` or any code that builds a live client without an explicit, disposable target. Cluster tests run only on a local kind cluster with its own kubeconfig file:

  ```bash
  export KUBECONFIG="$(mktemp -d)/kind-ct.yaml"   # a separate file, never ~/.kube/config
  kind create cluster --name ct-test --kubeconfig "$KUBECONFIG"
  ct apply my-app . --context kind-ct-test        # only with that KUBECONFIG exported
  kind delete cluster --name ct-test --kubeconfig "$KUBECONFIG"
  ```

  Keep `KUBECONFIG` pointing at that file for the whole session and always pass `--context kind-ct-test`. If `KUBECONFIG` is unset or `kubectl config current-context` is not `kind-ct-test`, stop.
- **Tags follow `vX.Y.Z`.** The first is `v0.1.0`; the `v0.1.0-beta.N` line is closed. Release tags are public: create or push one only when the repository owner asks. Do not invent other tag shapes.
- **Every CLI change updates `README.md`** (CLI reference, examples, Source layout when packages move). The README is the user-facing contract.
- Keep the binary static and Node-free: no new runtime dependency on external tools such as `node`, `tsc` or `kubectl`.
- Write tests with the change; prefer the fake cluster and table tests as the neighbouring `_test.go` files do.
- Commit messages are short imperative sentences; do not commit build outputs (`ct`, `ct-*`).
