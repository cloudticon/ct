# ct — Kubernetes packages in TypeScript, checked before they ship

[![Build](https://github.com/cloudticon/ct/actions/workflows/build.yml/badge.svg)](https://github.com/cloudticon/ct/actions/workflows/build.yml)
[![Release](https://github.com/cloudticon/ct/actions/workflows/release.yml/badge.svg)](https://github.com/cloudticon/ct/actions/workflows/release.yml)
[![Go Version](https://img.shields.io/github/go-mod/go-version/cloudticon/ct)](https://github.com/cloudticon/ct)
[![License](https://img.shields.io/github/license/cloudticon/ct)](https://github.com/cloudticon/ct/blob/master/LICENSE)

> **⚠️ Beta.** `ct` is under active development. APIs, CLI flags and file formats may change between releases. Feedback and bug reports are welcome.

`ct` replaces Helm with real code and fast, precise feedback. You describe a release in TypeScript (`main.ct`), and `ct` renders it, **validates every object against the Kubernetes API before anything reaches a cluster**, and applies it with inventory-based pruning. Every error points at the line of your code that caused it, in plain text or JSON. That tight loop is what humans and AI coding agents both need.

```bash
ct init                         # main.ct, values.json, AGENTS.md, CLAUDE.md, .gitattributes
ct check                        # render + validate the base and every values-*.yaml
ct template my-app . -n prod    # render + validate -> YAML
ct apply my-app . -n prod       # render + validate + server-side apply + prune
```

**Documentation:** [cloudticon.com](https://cloudticon.com/) · [Guides](docs/README.md) ([GitOps](docs/gitops.md), [packages and ct.lock](docs/packages.md), [apply safety](docs/apply.md), [upgrading](docs/upgrading.md)) · **Direction:** [RFC: ct as an AI-friendly Helm replacement](docs/rfc/ai-friendly-helm-replacement.md) · [RFC: GitOps delivery with Flux and Argo CD](docs/rfc/gitops-delivery.md)

## Why ct

- **Code, not text templates.** Loops, conditionals, functions and imports instead of `{{ range }}`, `nindent` and `_helpers.tpl`. Objects are values, so cross-references (`web.spec.selector.matchLabels`) can't drift.
- **Checked before it ships.** Built-in kinds are decoded strictly against the Kubernetes API types, plus the admission rules the API server enforces (selector vs. template labels, Job `restartPolicy`, port names, volume sources, ...). Unknown fields, wrong types, `core/v1`-style apiVersions and removed APIs fail at render time, not in Argo CD.
- **Errors point at your code.** Bundles carry source maps, and `ct` records where each object was registered, so diagnostics read `main.ct:12:3: Deployment "web": spec.replicas: ...`. Add `--error-format json` for tools and agents.
- **Releases without ceremony.** `ct apply` does server-side apply in Helm's install order (namespaces and CRDs first), tracks an inventory per release, and prunes objects you removed from the code.
- **Agent-ready.** `ct init` writes an `AGENTS.md`, output is deterministic, every diagnostic has a stable code, and git never blocks on a password prompt.
- **One static binary.** No Node.js, no Tiller, no plugins.

## Helm vs ct, side by side

The same Deployment, with labels and an optional `env` map from values.

**Helm** (`templates/deployment.yaml` + `_helpers.tpl`):

```yaml
apiVersion: apps/v1
kind: Deployment
metadata:
  name: {{ include "app.fullname" . }}
  labels:
    {{- include "app.labels" . | nindent 4 }}
spec:
  replicas: {{ .Values.replicas }}
  selector:
    matchLabels:
      {{- include "app.selectorLabels" . | nindent 6 }}
  template:
    metadata:
      labels:
        {{- include "app.selectorLabels" . | nindent 8 }}
    spec:
      containers:
        - name: web
          image: "{{ .Values.image.repository }}:{{ .Values.image.tag }}"
          {{- with .Values.env }}
          env:
            {{- range $k, $v := . }}
            - name: {{ $k }}
              value: {{ $v | quote }}
            {{- end }}
          {{- end }}
```

**ct** (`main.ct`):

```typescript
import { deployment } from "github.com/cloudticon/k8s@v1.36.2";

const labels = { app: Release.name };

deployment({
  name: Release.name,
  replicas: Values.replicas,
  selector: { matchLabels: labels },
  template: {
    metadata: { labels },
    spec: {
      containers: [{
        name: "web",
        image: `${Values.image.repository}:${Values.image.tag}`,
        env: Object.entries(Values.env ?? {}).map(([name, value]) => ({ name, value: String(value) })),
      }],
    },
  },
});
```

The optional `env` is declared in the values file as `"env": null` (or a map): `ct` fails on a read of a key no values file declares, so a typo like `Values.replicsa` can't fall back to a default.

Helm renders whatever text the template produces, so a mismatched selector, a misindented block or a 16-character port name surfaces when the cluster (or Argo CD) rejects the object. `ct` reports it at render time, with the line in `main.ct` that caused it — see [Validation and errors](#validation-and-errors).

### And the others?

- **Kustomize** patches YAML; it has no loops, functions or values, and it doesn't check objects against the API.
- **cdk8s** is code too, but it needs Node.js, synthesizes YAML and leaves applying and pruning to other tools. `ct` is one binary that renders, validates and applies.
- **Pulumi** is general-purpose infrastructure as code with a state backend. `ct` keeps state in the cluster (an inventory ConfigMap per release) and stays a Kubernetes package tool.
- **Timoni** validates too, but you write CUE. `ct` uses TypeScript, which your team and your coding agent already know.

## Install

One-line install (Linux/macOS):

```bash
curl -fsSL https://cloudticon.com/install.sh | sudo sh
```

Via `go install`:

```bash
go install github.com/cloudticon/ct/cmd/ct@latest
```

Or build from source:

```bash
git clone https://github.com/cloudticon/ct.git
cd ct
go build -ldflags="-s -w" -o ct ./cmd/ct
```

Error codes and messages are a contract for AI agents, so they have golden tests: each directory in `internal/cli/testdata/diag/` is a broken project plus the `expected.json` that `ct --error-format json` must print for it. After an intended change to a diagnostic, refresh the expected files and review the diff:

```bash
go test ./internal/cli -run TestDiagnosticsGolden -update
```

## Quick start

```bash
ct init                                    # scaffold in the current directory (or: ct init myproject)
ct template my-app . -n production         # render to YAML (validated)
ct template my-app . -n production -o json
ct template my-app . -f values.yaml -f values-prod.yaml --set replicas=5
ct template my-app github.com/acme/my-app@v1.0 -n staging   # render a remote source
ct check                                   # validate every values variant, one line each
```

After `ct init`:

```
myproject/
  main.ct        # the release, in TypeScript
  values.json    # settings, read as Values.<key>
  AGENTS.md      # how coding agents should work on this project (work loop, cache path, codes)
  CLAUDE.md      # one line: @AGENTS.md (Claude Code reads CLAUDE.md, not AGENTS.md)
  .gitattributes # *.ct linguist-language=TypeScript (GitHub highlighting)
```

No `tsconfig.json`, no generated directories, no `node_modules`.

## Writing main.ct

### High level: factories

[`k8s-factories`](https://github.com/cloudticon/k8s-factories) builds common shapes for you. `app.web` registers a Deployment and a Service, plus a PodDisruptionBudget with `replicas` above 1, or an HPA and a PodDisruptionBudget with `scaling`:

```typescript
import { app, probe } from "github.com/cloudticon/k8s-factories@v1.1.0";

app.web({
  name: "api",
  image: Values.image,
  ports: { http: 8080 },
  replicas: Values.replicas,
  probes: probe.http("/healthz"),
});
```

`app.worker`, `app.job`, `app.cron` and `app.stateful` cover the other workloads. Pods run with `runAsNonRoot` and without capabilities by default, so the image must support a non-root user; `securityContext: false` turns this off.

`createPlatform` sets the cluster-specific choices once (Gateway, secret store, monitoring, defaults merged under every app) and returns the `app` that uses them. `expose.http` routes hosts and path prefixes to apps with a Gateway API `HTTPRoute`; `expose.ingress` renders an `Ingress` for clusters without Gateway API:

```typescript
import { createPlatform, expose } from "github.com/cloudticon/k8s-factories@v1.1.0";

const { app } = createPlatform({
  gateway: { name: "public", namespace: "gateway" },
  defaults: { imagePullSecrets: ["ghcr"], resources: "small" },
});

const api = app.web({
  name: "api",
  image: Values.image,
  ports: { http: 8080 },
  scaling: { min: 2, max: 5 },   // instead of replicas; needs resources.requests
});

expose.http({ name: "api", hosts: [Values.host], routes: { "/": api } });
```

### Primitives: the Kubernetes API, typed

[`cloudticon/k8s`](https://github.com/cloudticon/k8s) has one typed factory per kind. Each call registers the object and returns it:

```typescript
import { deployment, service, configMap } from "github.com/cloudticon/k8s@v1.36.2";

const labels = { app: "web" };

const web = deployment({
  name: "web",
  selector: { matchLabels: labels },
  template: {
    metadata: { labels },
    spec: {
      containers: [{ name: "web", image: Values.image, ports: [{ name: "http", containerPort: 8080 }] }],
    },
  },
});

service({
  name: "web",
  selector: web.spec.selector.matchLabels,   // cross-reference, not a copy
  ports: [{ port: 80, targetPort: "http" }],
});

// values.json declares the optional key: "logLevel": null
configMap({ name: "web-config", data: { LOG_LEVEL: Values.logLevel ?? "info" } });
```

### Loops, conditionals, local helpers

It's TypeScript, so reuse is a function and an import:

```typescript
// lib/worker.ct
import { deployment } from "github.com/cloudticon/k8s@v1.36.2";

export function worker(w: { name: string; queue: string; replicas?: number }) {
  const labels = { app: `worker-${w.name}` };
  return deployment({
    name: `worker-${w.name}`,
    replicas: w.replicas ?? 1,
    selector: { matchLabels: labels },
    template: {
      metadata: { labels },
      spec: { containers: [{ name: "worker", image: Values.image, args: ["--queue", w.queue] }] },
    },
  });
}
```

```typescript
// main.ct
import { worker } from "./lib/worker";   // .ct/.ts extensions are optional

// values.json: "workers": [{ "name": "mail", "queue": "mail", "replicas": null }]
// (every entry declares replicas, null when the default is fine)
for (const w of Values.workers) worker(w);
```

### Custom resources

`resource()` defines a typed factory for any CRD. Cluster-scoped kinds get no namespace:

```typescript
import { resource, z } from "github.com/cloudticon/k8s@v1.36.2";

const redis = resource("redis.redis.opstreelabs.in/v1beta2", "Redis", {
  spec: { kubernetesConfig: z.object({ image: z.string() }) },
});

// values.json: "redis": null, or "redis": { "enabled": true }
if (Values.redis?.enabled) {
  redis({ name: "cache", kubernetesConfig: { image: "redis:7.2" } });
}
```

`ct gen crd` writes these factories for you from CustomResourceDefinition YAML (files, directories or https URLs), one module per group/version, typed from each served version's `openAPIV3Schema`:

```bash
ct gen crd ./crds -o resources                     # resources/redis-redis-opstreelabs-in/v1beta2.ts, ...
ct gen crd https://example.com/operator.crds.yaml --import github.com/cloudticon/k8s@v1.36.2   # a cloudticon/k8s release with z.intOrString()
```

`ct gen kube v1.37.4` does the same for the built-in kinds of a Kubernetes release, from its `api/openapi-spec/v3` files (how `cloudticon/k8s` is generated). `ct gen crd` makes a `required` field with a schema `default` optional, since the API server fills it in before it validates. Each file starts with a `// Generated by ct gen ...` line naming its sources and their sha256 (a URL as given, query string included; a file in a directory by its path under it, e.g. `crds/a/crd.yaml`); the same input always gives the same bytes. Factories are named after the kind (`ConfigMap` → `configMap`); a name that is a JavaScript reserved word gets a `_` suffix (`Function` → `function_`, `Package` → `package_`), as do `resource` and `z`, which every generated module imports (`Resource` → `resource_`). Flags, header formats and schema rules: [Packages](docs/packages.md#generating-typed-resources).

### Imports

- Packages are git repositories, imported by URL: `github.com/{owner}/{repo}@{tag-or-branch}`, optionally with a sub-path (`github.com/acme/lib@v2/presets/ha`). Other hosts work too (`git.example.com/group/team/repo@v1`).
- A directory of a repository is a package too: `github.com/{owner}/{repo}/{dir}@{version}` (`github.com`, `gitlab.com`, `bitbucket.org`; the version is required). A semver version is the tag `{dir}/{version}` (`github.com/cloudticon/crds/gateway-api@v1.2.1` is the tag `gateway-api/v1.2.1`); a branch or commit is used as written. The download is a shallow clone of the repository (the download limits apply to it); only `{dir}` is installed into the cache, and it is the package root. Semver needs the leading `v`: `@1.2.1` is the ref `1.2.1`, not the tag `{dir}/1.2.1`.
- A project loads one version per package. An unlocked render that imports a package at two versions fails with `version-conflict`; `ct lock` selects the highest semver version requested anywhere and pins every request to it (`"selected"` in `ct.lock`). A branch and a tag, or two branches, are never unified.
- Packages are cloned on first use into the package cache and reused offline. The cache is `$CT_CACHE_DIR` when set, otherwise `~/.ct/cache/`; set `CT_CACHE_DIR` in CI and containers that have no home directory. `--no-cache` re-downloads the source and every imported package (useful for branch versions like `@master`).
- `ct lock` writes `ct.lock`: every imported package (also those imported by packages) pinned to the commit its version resolved to and a hash of its files, plus the ct version that wrote it (`lockVersion` 2 when a pin is `selected`, else 1, which older ct versions read). With a `ct.lock`, renders (also `ct dev` and `ct types --dev`) use the pinned commits and check the hashes (`package-hash-mismatch`), so a moved tag, or a branch such as `@master` moving on, does not change the render; `ct lock --update` moves the pins. `--locked` also fails when an import is not pinned, a pin is unused (`lock-mismatch`), or the lock was written by another ct version (`ct-version-mismatch`). `--offline` never downloads.
- `ct vendor` copies the pinned packages into `vendor/<host>/<owner>/<repo>[/<dir>]@<version>/`, one copy per selected version. A package with a `vendor/` directory renders from it alone, with no network and no cache. `ct vendor -o <dir>` copies the package plus its dependencies, e.g. into a GitOps repository. The package is only what renders read: `main.ct` and the files it imports, the values files at the top (`values.json`, `values.yaml`, `values-*.yaml`, ...) and `ct.lock`, so `main.ct` can sit at the root of an application repository without copying the application's sources. ct marks what it writes (`vendor/.ct-vendor`, `<dir>/.ct-vendored`) and refuses to replace a `vendor/` or output directory it did not write, or an output that contains the package.
- A package download stops after 2 minutes or 256 MiB. A render stops after 1 minute (`timeout`), or with `memory-limit` when the process heap has grown by more than 1 GiB. The memory check is a coarse guard against runaway loops, not a sandbox: one huge allocation inside a built-in call (e.g. `new Array(4e8).fill(0)`) finishes before it is noticed.
- Private repositories need git credentials for https (e.g. `gh auth setup-git`). `ct` never waits on a password prompt.
- Imports stay inside their package: a project file imports files of the project, a package file files of that package. `../` out of it, absolute paths, symlinks pointing outside and file types other than `.ts`, `.ct`, `.tsx`, `.js` and `.json` fail with `import-outside-package`. `tsconfig.json` files are not read.
- There is no npm (no `node_modules` lookup), and no `async`/`await`: rendering is synchronous.

### Globals

| Global | Value |
| --- | --- |
| `Values` | merged values (files + `--set`); reading a key none of them declares is an error |
| `Release.name` | the release name given to `ct template`/`ct apply` |
| `Release.namespace` | the `-n` namespace (empty if not set) |
| `hashedName(name, data?, binaryData?)` | `name` plus a suffix derived from the ConfigMap content, the same as kustomize's `configMapGenerator` gives (`quokka-env-69fkffhc5k`). Name a ConfigMap with it and reference that name in the pods: a changed value renames the ConfigMap and rolls the pods. Values must be strings. |

```typescript
const data = { LOG_LEVEL: "info", PUBLIC_URL: Values.publicUrl };
const env = configMap({ name: hashedName("app-env", data), data });
// ... envFrom: [{ configMapRef: { name: env.metadata.name } }]
```

Rendering is deterministic: the same sources and values give the same bytes on every machine. `Date` always sees 1970-01-01T00:00:00Z in UTC, `Math.random()` returns the same sequence on every run, and a script gets its own copy of `Values`, so writing to it changes nothing outside the render.

## Values

- **Layers, lowest first:** the project's values file (the first of `values.json`, `values.yaml`, `values.yml`) is always the base; each `-f` file is merged on top in the order given; `--set` and `--set-string` come last. A base file that is also passed with `-f` is not loaded twice.
- **Breaking change (beta.2):** a single `-f` used to replace the project's values file; now it only overrides it. Put just the overrides in `-f` files. There is no flag to drop the base.
- `-f` is repeatable. Files deep-merge left to right: objects merge key by key, everything else (including arrays) is replaced, like Helm. A relative `-f` that isn't in the working directory is looked up in the project, so remote sources can use their own `values-prod.yaml`.
- **Only declared keys can be read.** Reading `Values.x` (or `Values.a.x`) when no values file and no `--set` declares `x` stops the render with an `unknown-values-key` diagnostic at the line of the read, the full key path and the closest known key (`did you mean Values.replicas?`). Declare an optional key as `null` and read it with `?.` or `??`. Iterating, `Object.keys`, spread, `in` and `JSON.stringify` never fail. Imported packages may probe optional keys of a values object you pass them; only reads in your project are checked.
- **Breaking change (beta.2):** `Values.x ?? default` without `x` in a values file used to give the default; now it is an error. Add `"x": null` to the values file.
- `--set key.nested=value` overrides one value. `true`/`false`/`null` and numbers are typed, but only when the number round-trips: `1.10`, `1.0` and `0123` stay strings. `--set-string` always sets a string. Escape dots in keys with a backslash: `--set 'annotations.nginx\.ingress\.kubernetes\.io/rewrite-target=/'`.

```bash
ct template shop . -f values.yaml -f values-prod.yaml --set-string image.tag=1.10
```

## Validation and errors

`ct template` and `ct apply` validate every rendered object before printing or applying anything:

- **built-in kinds** are decoded strictly into the Kubernetes API types (those of Kubernetes 1.38, the newest supported minor; a field a newer release adds can be passed with `--validate=false` until ct is updated): unknown fields, wrong types and wrong apiVersions are reported with their field path, all in one run;
- **removed APIs** (e.g. `extensions/v1beta1` Ingress, `batch/v1beta1` CronJob) name their replacement;
- **admission rules** the API server enforces: valid names and labels, selector matching the template labels, containers with name and image, at most one source per volume, `volumeMounts` referencing a volume (or a StatefulSet volume claim), Jobs with `restartPolicy: OnFailure|Never`, Services with ports, Ingress paths with `pathType`, base64 `Secret.data`, TLS secrets with `tls.crt`/`tls.key`, CRD names equal to `<plural>.<group>`, and more;
- **duplicates**: registering the same object twice is an error, not a silent last-write-wins;
- **custom resources** get metadata checks, and when the factory that wrote them registered a schema, their `spec` (and top-level fields) are checked against it, with the same codes as built-in kinds: a field the schema doesn't have → `unknown-field`, a wrong type or a value outside `enum` → `invalid-value`, a missing `required` field → `missing-field`. Factories from `cloudticon/k8s` releases that register schemas (the typed factories generated by `ct gen crd` and the CRD packages built on them) do this automatically. A hand-written `resource("traefik.io/v1alpha1", "Middleware", { spec: {} as any })`, an older `cloudticon/k8s` and any object without a registered schema get the metadata checks only; so does a kind for which two factories registered different schemas (e.g. a typed factory and a hand-written `resource()` of the same kind), whatever the module order. The rules follow OpenAPI v3 structural schemas: `additionalProperties` and `x-kubernetes-preserve-unknown-fields` accept anything below them, `x-kubernetes-int-or-string` takes a string or a number, `integer` and `number` take any number, and `null` counts as absent. `--validate=false` skips all of it.

Each diagnostic names the code location that registered the object:

```
$ ct template web . -n prod
Error: 3 problems
main.ct:3:11: Deployment "web" (namespace "prod"): spec.replicas: Invalid value: expected an integer, got string [invalid-value]
main.ct:3:11: Deployment "web" (namespace "prod"): spec.template.metadata.labels: Invalid value: {"app":"website"}: `selector` does not match template `labels` [invalid-value]
main.ct:3:11: Deployment "web" (namespace "prod"): spec.template.spec.containers[0].ports[0].name: Invalid value: "http-metrics-port": must be no more than 15 characters [invalid-value]
```

Syntax and runtime errors carry positions in your `.ct` files too (bundles have source maps), with the offending line and a stack:

```
Error: lib/factory.ct:3:10: Error: name is required [runtime]
    at make (lib/factory.ct:3:10)
    at main.ct:4:5
```

With `--error-format json`, errors go to stderr as JSON with stable codes (`syntax`, `import`, `async-not-supported`, `runtime`, `timeout`, `duplicate-resource`, `invalid-resource`, `unknown-kind`, `unknown-field`, `invalid-value`, `missing-field`, `namespace-not-found`, `forbidden`, `invalid-input`, `values`, `unknown-values-key`, `usage`, `memory-limit`, `import-outside-package`, `lock-mismatch`, `package-hash-mismatch`, `ct-version-mismatch`, `version-conflict`, `invalid-release`, `secret-data`, `empty-render`, `not-owned`, `field-conflict`, `release-locked`, `render-output-too-large`, or `error` for anything else):

```json
{
  "errors": [
    {
      "code": "invalid-value",
      "message": "Invalid value: expected an integer, got string",
      "file": "main.ct",
      "line": 3,
      "column": 11,
      "resource": "Deployment \"web\" (namespace \"prod\")",
      "path": "spec.replicas"
    }
  ]
}
```

### Every values variant at once — `ct check`

`ct check [dir]` renders and validates without printing manifests and without a cluster. Without `-f` it checks the project values file alone (variant named after it, or `base` when the project has none) and then, separately, the base layered with each `values-*.json|yaml|yml` of the project. With `-f` it checks that one combination. `--set`, `--set-string` and `--validate` work as in `ct template`. `Release.name` is `--name` (default: the directory name) and `Release.namespace` is `-n` (default `default`).

It prints one line per variant on stdout and, on stderr, every diagnostic prefixed with its variant; it exits 1 when any variant has a problem:

```
$ ct check
values.yaml       ok
values-dev.yaml   ok
values-prod.yaml  1 problem
Error: 1 of 3 variants failed
values-prod.yaml: main.ct:4:20: ConfigMap "Bad_Name" (namespace "default"): metadata.name: Invalid value: "Bad_Name": ... [invalid-value]
```

With `--error-format json` stdout is one document instead — `{ok, release, namespace, variants: [{name, files, ok, errors}]}`, `errors` in the same shape as above — and nothing goes to stderr.

Validation uses the Kubernetes types `ct` was built with. If your cluster is newer and you use a field `ct` doesn't know yet, pass `--validate=false`.

### Field and package reference — `ct explain`

An unknown-field diagnostic points at `ct explain` for the object around the field (e.g. ``hint: check the field name and nesting with `ct explain Deployment.spec.template.spec.containers` ``). It shows the fields of a built-in kind, or of a field path inside it, with types, `-required-` markers and descriptions — from the same Kubernetes types validation uses, so it needs no cluster and no network:

```
$ ct explain Deployment.spec.strategy
KIND:       Deployment
VERSION:    apps/v1

FIELD: spec.strategy <DeploymentStrategy>

DESCRIPTION:
    The deployment strategy to use to replace existing pods with new ones.

FIELDS:
  rollingUpdate	<RollingUpdateDeployment>
    Rolling update config params. Present only if DeploymentStrategyType = RollingUpdate.

  type	<string>
    Type of deployment. Can be "Recreate" or "RollingUpdate". Default is RollingUpdate.
```

Kinds are case-insensitive and list indexes are ignored (`ct explain pod.spec.containers[0].resources`). A kind served under several apiVersions resolves to the stable, newest one (core group first); pick another with `--api-version autoscaling/v1`. `-o json` prints one JSON document (`kind`, `apiVersion`, `path`, `type`, `required`, `description`, `fields[]`). An unknown kind or field exits with code 2 and names the closest match (`Deployment.spec has no field "replcas"` → `did you mean "replicas"`). Custom resources are not covered — their schemas live in their CRDs.

With a package address, written as in an import, `ct explain` lists what the package exports and where each export is defined:

```
$ ct explain github.com/cloudticon/k8s-factories@v1.1.0
PACKAGE:    github.com/cloudticon/k8s-factories@v1.1.0
SOURCE:     /home/me/.ct/cache/github.com/cloudticon/k8s-factories@v1.1.0

EXPORTS:
  app                     object    /home/me/.ct/cache/github.com/cloudticon/k8s-factories@v1.1.0/app.ct:352
    app.web               factory   /home/me/.ct/cache/github.com/cloudticon/k8s-factories@v1.1.0/app.ct:203
...
  merge                   function  /home/me/.ct/cache/github.com/cloudticon/k8s-factories@v1.1.0/patch.ct:12
```

A `factory` is a function that carries the schema of its input (`defineFactory` of `cloudticon/k8s`), an `object` has functions among its members, everything else that is not a `function` is a `constant`. Name an export, a member with a dot, to see the options of a factory:

```
$ ct explain github.com/cloudticon/k8s-factories@v1.1.0 app.web
PACKAGE:    github.com/cloudticon/k8s-factories@v1.1.0
EXPORT:     app.web <factory>
SOURCE:     /home/me/.ct/cache/github.com/cloudticon/k8s-factories@v1.1.0/app.ct:203

OPTIONS:
  NAME              TYPE                       REQUIRED  DEFAULT  DESCRIPTION
  name              string                     yes       -        -
  image             string                     yes       -        -
...
  replicas          integer                    no        -        Fixed number of pods (default 1); not together with scaling.
  scaling           object                     no        -        HPA and PDB instead of fixed replicas.
  scaling.min       integer                    yes       -        -
```

- Nested fields follow their parent: `scaling.min`, `rules[].path` for the items of a list, `mounts.<key>.path` for the values of a map. `REQUIRED` is about the object the field is in: `scaling.min` is required once `scaling` is given.
- `DEFAULT` is the default the schema declares, as JSON; a default the factory's code applies is only in the description. `any` is a value the schema does not describe.
- For a function without a schema, an object or a constant it prints the file and line of the definition (for an object also its members); read the signature there. The line is left out when it is not known, e.g. for a JSON file or `export * as ns`. The line of a member is where the declaration of the object writes it, or, when it holds a name (`{ web: old }`), where that name is declared; when a later spread of an unknown value or a computed key in that declaration may replace it, it is the line of the object. Changes the code makes to the object afterwards are not followed: a replaced member still points at the declaration. TypeScript types are not listed: they do not exist at runtime.
- The package loads as an import does: from the package cache, with no network when it is there, downloaded otherwise. When `ct.lock` in the current directory pins the address, the pinned (or vendored) copy is read. A version with a slash needs the scheme: `https://github.com/o/r@release/1.0`.
- `-o json` prints one JSON document: `package`, `source` and `exports[]` (`name`, `kind`, `file`, `line`, `members[]`, and for a factory `input` and `options[]`), or with an export `package` and the fields of that export. An option has `name`, `type`, `required`, `default` (only when the schema has one) and `description`.
- An unknown export is an `import` diagnostic with exit code 2 and the closest name (`has no export "app.wbe"` → `did you mean "app.web"?`). A package that cannot be downloaded, bundled or run exits with code 1.

### Reporting bad input from a package

Factories in packages should check their input and fail with an error that names the field. Throw an `Error` with a string `code`, and optionally a `path` (the field) and a `hint`; `ct` turns it into a diagnostic with exactly that code, path and hint. Use `invalid-input` for a bad argument to a factory:

```ts
// lib/web-service.ts, inside a package
export function webService(opts: { replicas?: number }) {
  if (opts.replicas !== undefined && typeof opts.replicas !== "number") {
    throw Object.assign(new Error("expected a number, got " + typeof opts.replicas), {
      code: "invalid-input",
      path: "replicas",
      hint: "pass an integer, e.g. replicas: 3",
    });
  }
  // ...
}
```

The diagnostic points at the first stack frame outside imported packages, that is the call in your own code (`main.ct:4:5`), not the `throw` inside the package. The package frames stay in the stack. A plain `throw new Error("...")` (no `code`) is still reported as `runtime`.

```json
{
  "errors": [
    {
      "code": "invalid-input",
      "message": "expected a number, got string",
      "file": "main.ct",
      "line": 4,
      "column": 5,
      "path": "replicas",
      "hint": "pass an integer, e.g. replicas: 3",
      "stack": [{ "file": "github.com/acme/infra@v1/lib/web-service.ts", "line": 3, "column": 11, "function": "webService" }]
    }
  ]
}
```

## Exit codes

The exit code tells you what to fix:

| Code | Meaning | What to do |
|------|---------|------------|
| 0 | Success | - |
| 1 | Error in `.ct` code, values or manifests (render and validation), or the cluster rejected an object that ct applies or checks (apply, diff, dev) | Fix what the diagnostic points at (`file:line`); for `forbidden`, check `--context` and RBAC |
| 2 | Wrong use of `ct` (arguments, flags, unknown command) | Fix the call; the error shows the usage line and an example |
| 3 | Any other cluster error: connection, a refused request (listing, a failed delete or prune), `namespace-not-found`, `release-locked` | Check the cluster, kubeconfig and `--context` |

`--error-format json` keeps the same codes. Releases before `v0.1.0-beta.2` exited with 1 for every error; scripts that test for exactly 1 must accept 2 and 3 too.

## Releases: apply, diff, list, delete

- **Breaking change (beta.2):** `ct apply`, `ct delete` and `ct dev` need `--context` when stdin is not a terminal (agents, CI). Without it they exit with code 2 before any change, listing the kubeconfig contexts and the current one. In a terminal the default context still works, and the command prints its name and API server before it changes anything. Inside a cluster (in-cluster configuration) `--context` is not needed, and `ct list` never needs it. CI scripts that call `ct apply` without `--context` must add it.

```bash
ct apply my-app . -n production                     # render + validate + apply + prune
ct apply my-app . -n development --create-namespace
ct apply my-app . -n production --context prod-cluster -o yaml
ct apply my-app github.com/acme/my-app@v1.0 -n staging

ct diff my-app . -n production                      # what apply would create, change and prune
ct diff my-app . -n production -o json              # the same as a list of objects with an action
ct apply my-app . -n production --dry-run           # server-side checks and the summary, nothing written

ct list -n production       # releases in a namespace
ct list -A -o json          # all namespaces, structured

ct delete my-app -n production   # deletes what the inventory tracks; no source needed
ct delete my-app -n production --dry-run   # list what would be deleted, change nothing
```

`ct apply` uses server-side apply with a field manager per release (`ct-<release>`), without forcing, in Helm's install order. Fields set by another tool or person are a `field-conflict` unless `--force-conflicts`. Objects last applied by an older ct (the single field manager `ct`) migrate on the first apply: conflicts with `ct` are forced, and `ct` then gives up its fields, so fields the code no longer sets are removed as before. Every object records its release namespace in `ct.cloudticon.com/release-namespace`, so releases with the same name in two namespaces never own each other's objects. `ct dev` always takes over conflicting fields (it re-applies over controllers such as an HPA), but never another release's objects. An existing object without the release's `ct.cloudticon.com/instance` label (made by hand, by another tool or by another release) is `not-owned` unless `--adopt`. ct's instance label always wins over one set in the code. Custom resources wait until the API server serves a CRD applied in the same run. Each release keeps an inventory in the ConfigMap `ct-inventory-<release>` (labels `app.kubernetes.io/managed-by=ct`, `ct.cloudticon.com/instance=<release>`); objects that disappear from the code are pruned on the next apply, including objects created by an apply that failed halfway.

Prune and `ct delete` treat the inventory as a hint, not as authority:

- each object is read first and deleted only if its `ct.cloudticon.com/instance` label (and release namespace) names the release and its UID is the one ct applied, with a UID precondition, so an object someone re-created in the meantime, or one that belongs to another release or tool, is left in place;
- Namespaces and CustomResourceDefinitions are never pruned or deleted without `--prune-namespaces` / `--prune-crds` (apply) or `--delete-namespaces` / `--delete-crds` (delete): deleting one deletes everything in it. Kept objects stay in the inventory (after `ct delete` too, so `ct delete --delete-namespaces` can finish later), and the plan shows them as `keep`;
- an empty render that would prune the release fails with `empty-render`; remove a release on purpose with `ct delete`.

`ct apply` and `ct delete` hold a Lease (`coordination.k8s.io/v1`, `ct-release-<release>` in the inventory namespace) while they run, so two runs on one release (a laptop and CI) cannot interleave: the second fails with `release-locked` (exit code 3) and names the holder. A run that crashed blocks others for at most 2 minutes. The kubeconfig user therefore needs `get`, `create`, `update` and `delete` on `coordination.k8s.io` `leases` in the inventory namespace, in addition to the release's own objects. The inventory is written with its `resourceVersion`, so a concurrent change is a conflict instead of a silent overwrite, and it records each object's UID.

When the cluster rejects an object, the error names the object and points at the line in your code that registered it, like a validation error:

- a field the API server refuses (an immutable field changed, a value its admission rejects, a field the CRD schema doesn't declare) gives one diagnostic per field with its path (`invalid-value`, `missing-field`, `unknown-field`);
- a kind the cluster doesn't serve gives `unknown-kind` with a hint about the missing CRD;
- a kubeconfig user without access gives `forbidden` with a hint to check `--context` and RBAC.

```
$ ct apply web . -n prod --context kind-ct-test --set app=web2
Error: main.ct:3:20: Deployment "web" (namespace "prod"): spec.selector: Invalid value: {"matchLabels":{"app":"web2"}}: field is immutable [invalid-value]
  hint: this field can't change on an existing object: keep the old value, or delete the object (or the release) and apply again to recreate it
```

### Preview: `ct diff` and `ct apply --dry-run`

Both take the same arguments and flags as `ct apply`, send every object to the API server as a server-side apply dry run (`dryRun=All`, so admission and schema checks run) and compare the result with the live object. Nothing is written to the cluster, the inventory included; `--create-namespace` only tells the plan that the namespace would exist.

- `ct diff` prints, on stdout, one line per object with its action — `create`, `change` or `none` — and a unified diff of the YAML (`--- live`, `+++ ct`) for created and changed objects, then the objects prune would delete (`prune`) and a one-line summary. Status and server-owned metadata (`managedFields`, `resourceVersion`, `uid`, ...) are not compared. It exits 0 whether or not something would change.
- `ct diff -o json` prints a JSON list of `{action, apiVersion, kind, namespace, name, diff}`, with `action` one of `create`, `change`, `none`, `prune`.
- `ct apply --dry-run` prints the same lines and summary without diffs, on stderr like the rest of apply's report; `-o yaml|json` still prints the rendered objects on stdout.
- Secret values never reach the output: every value under `data` and `stringData` (and kubectl's `last-applied-configuration` copy) shows as `***`, and a changed value as `*** (changed)`, so the diff still tells which keys are added, removed or changed.
- Objects the API server would reject fail the command with the same diagnostics as `ct apply`, one per rejected object in a single run. A missing namespace is the exception: it is one `namespace-not-found` per namespace, pointing at its first object in apply order, with the number of objects it affects (`namespaces "ghost" not found (affects 3 objects)`).

```
$ ct diff web . -n demo --context kind-ct-test
change v1 Secret demo/creds
--- live
+++ ct
@@ -1,6 +1,6 @@
 apiVersion: v1
 data:
-  password: '***'
+  password: '*** (changed)'
 kind: Secret
 metadata:
   labels:
create v1 ConfigMap demo/cfg
--- live
+++ ct
@@ -0,0 +1,10 @@
+apiVersion: v1
+data:
+  mode: prod
+kind: ConfigMap
+metadata:
+  labels:
+    app.kubernetes.io/managed-by: ct
+    ct.cloudticon.com/instance: web
+  name: cfg
+  namespace: demo
change apps/v1 Deployment demo/web
--- live
+++ ct
@@ -10,7 +10,7 @@
   namespace: demo
 spec:
   progressDeadlineSeconds: 600
-  replicas: 1
+  replicas: 3
   revisionHistoryLimit: 10
   selector:
     matchLabels:
prune  v1 Service demo/old
Plan: 1 to create, 2 to change, 1 to prune, 0 unchanged.
```

## GitOps: render for Flux or Argo CD — `ct render`

ct can render before the cluster, in a GitOps repository, and commit plain YAML that Flux or Argo CD apply with their own prune, drift detection and health checks. The [GitOps guide](docs/gitops.md) walks through the whole flow (package, `ct.lock`, `ct vendor`, Release files, Flux and Argo CD wiring, CI check, day-to-day changes); the design is in the [RFC](docs/rfc/gitops-delivery.md).

```
deploy/            # application repository: the package
  main.ct
  values.json
  ct.lock          # ct lock: packages pinned to commit + hash, and the ct version

gitops/            # GitOps repository
  vendor/github.com/acme/app/deploy/   # ct vendor deploy -o ...: the package (only what renders read) and its dependencies
  releases/krs/app.yaml                # Release
  releases/krs/values-krs.yaml
  rendered/krs/app/                    # ct render releases/ -o rendered/ (ct owns this directory)
```

```yaml
# releases/krs/app.yaml; paths are relative to this file
apiVersion: ct.cloudticon.com/v1alpha1
kind: Release
metadata:
  name: app
  namespace: app            # optional; empty leaves objects without a namespace
spec:
  package: ../../vendor/github.com/acme/app/deploy
  values: [values-krs.yaml] # next to this file, else in the package; layered on the package's values file
  # allowSecretData: true   # only if a rendered Secret may carry data
```

`ct render releases/ -o rendered/` writes one directory per release, `rendered/<sub-path>/<release>/`, mirroring where the Release file sits. Each directory holds one file per object (`apps-v1-Deployment-app-api.yaml`, `v1-Service-app.yaml`, ...) and a generated `kustomization.yaml` that lists them. Every object carries `ct.cloudticon.com/release`, `ct.cloudticon.com/package` and `ct.cloudticon.com/package-hash` (a hash of exactly the files the render read: the package's sources, imported packages and values files) annotations, plus `ct.cloudticon.com/source: main.ct:12:3` with `--annotate-source`. There are no ct release labels and no inventory: Flux or Argo CD own prune.

- A `Secret` with `data` or `stringData` fails with `secret-data`: secret values come from the cluster's secret operator, not from git.
- ct only replaces directories it generated (their `kustomization.yaml` starts with `# Generated by ct render`), and removes generated release directories no Release produces any more. Keep hand-written overlays, e.g. the image tag, outside `rendered/`.
- A package with `ct.lock` must have been locked by the same ct version (`ct-version-mismatch`). In CI, verify that what is committed is what the sources produce, new files included: `ct render releases/ -o rendered/ --locked --offline && test -z "$(git status --porcelain rendered/)"`.
- In a directory, files that are not Release documents (Helm templates, kustomize patches) are skipped; the same release name may appear once per directory, so `releases/<cluster>/<release>.yaml` renders each cluster separately.
- Point Flux (`Kustomization.spec.path`) or Argo CD (an `ApplicationSet` git directory generator) at `rendered/<cluster>/<release>` or at an overlay that includes it.

### Inside a package image — `ct contract render`

`ct contract render` is the command the `CtRelease` controller runs inside a package image (built by `ct build`); it is not meant for interactive use. It renders the package in `<root>/package` (default root `/ct`) with the same rules as `ct render --locked --offline --annotate-source`, never allowing Secret data, and writes **only** the render-contract envelope to stdout: `CT-RESULT 1 BEGIN sha256=<hex> bytes=<n>`, the gzipped JSON payload (`contract`, `ct`, `ok`, `files`, `diagnostics`) as base64 lines of 4096 characters, `CT-RESULT 1 END`. The payload is limited to 4 MiB (4194304 bytes) after gzip; a larger result becomes an `ok:false` envelope with the `render-output-too-large` diagnostic.

Values layers, lowest first: the package's own `values.json|yaml|yml`, `<root>/build-values.json` (an empty file or `{}` adds nothing), then `--values` (YAML; a missing file is skipped). Exit codes: `0` rendered; `1` the package has problems (the envelope has `ok:false`, no files and the diagnostics; nothing else is printed); `2` wrong arguments or an unknown `--contract` (no envelope).

### Package image — `ct build`

`ct build` packs a package into a reproducible OCI image for the `CtRelease` controller: one layer with the running `ct` binary (`/ct/ct`), the package and its locked dependencies (`/ct/package`, as `ct vendor` collects them), the build-time values (`/ct/build-values.json`, keys sorted, `{}` without `--set`) and `/ct/contract.json`. The entrypoint is `/ct/ct contract render`, the user is `65532:65532`, the platform is `linux/amd64`. The same package and the same `--set` give the same digest (sorted tar, mtime 0, no creation date). `ct.lock` must exist and be written by the running ct version (`lock-mismatch`, `ct-version-mismatch`). Because it copies the running binary, `ct build` refuses to run on other platforms than linux/amd64. It prints `<image>@<digest>` on stdout.

```bash
ct build --image ghcr.io/acme/app-package --tag "$GITHUB_SHA" --tag main \
  --set image=ghcr.io/acme/app:"$GITHUB_SHA" \
  --source "https://github.com/$GITHUB_REPOSITORY" --revision "$GITHUB_SHA" --push
```

In GitHub Actions, log in first (`--push` uses the docker config as `docker push` does):

```yaml
- uses: docker/login-action@v3
  with: { registry: ghcr.io, username: "${{ github.actor }}", password: "${{ secrets.GITHUB_TOKEN }}" }
- run: ct build --image ghcr.io/${{ github.repository }}-package --tag ${{ github.sha }} --set image=ghcr.io/${{ github.repository }}:${{ github.sha }} --push
```

The image is rendered in the cluster by `ct-controller` (a `CtRelease` per application, the result applied by a Flux Kustomization). Installation, the `CtRelease` resource, status reasons and rollback are in [docs/ct-controller.md](docs/ct-controller.md).

## Development mode — `ct dev`

Run live development workflows directly on cluster workloads from `dev.ct` (DevSpace-inspired):

```bash
ct dev                        # from the current directory
ct dev --env-file .env.dev    # custom env file ("" to skip)
ct dev --context staging
ct dev --delete               # remove the dev release and exit
```

`ct dev` executes `dev.ct`, applies the resources, then starts port forwarding, log streaming, file sync and a terminal for each dev target. An object the API server rejects is reported as with `ct apply`: the diagnostic names the object, the field and the line of `main.ct` that registered it.

## IDE support

Editor support for `.ct` files comes from two parts: the upcoming ct VS Code extension (being built in `cloudticon/editors`, not published yet) and TypeScript 7.1, whose language service reads `.ct` files through a content mapper. The extension will start the mapper as `ct content-mapper` (a hidden command that speaks stdio; you do not run it by hand), so install a recent `ct` and keep it on your `PATH`. With it you get imports of packages and of other `.ct` files without an extension, typed `Values` and `Release`, `dev.ct` globals only in `dev.ct`, hover, completion and go-to-definition into cached packages. A package that is not in the cache yet is downloaded in the background and the editor picks it up without a reload.

The mapper runs `ct` code paths on files in your workspace, so the extension will need a **trusted workspace** in VS Code.

Known limitations:

- `.ts` files inside a ct project are not mapped and do not see `Values`.
- `operator.ct` is not supported.
- The resource names offered in `dev.ct` come from rendering `main.ct` offline. After you edit `main.ct` they update the next time the editor reloads the project, for example after a values file changes.

`ct types` still works for editors without the mapper:

```bash
ct types .                 # values.d.ts + globals.d.ts, path printed to stdout
ct types . --output ./types
ct types . --dev           # dev.d.ts for dev.ct
```

`values.d.ts` holds a `CtValues` interface inferred from your values file; `globals.d.ts` declares `Values`, `Release` and `hashedName`. The command also caches URL imports so the editor resolves them offline.

## Claude Code plugin

The `ct` plugin from [cloudticon/claude-plugins](https://github.com/cloudticon/claude-plugins) teaches Claude Code to work with ct packages. In Claude Code:

```
/plugin marketplace add cloudticon/claude-plugins
/plugin install ct@cloudticon
```

or from a shell:

```bash
claude plugin marketplace add cloudticon/claude-plugins
claude plugin install ct@cloudticon
```

It adds four skills, which load when a task matches: `ct:authoring` (writing `main.ct` and values files), `ct:cli` (commands, flags and diagnostics), `ct:dev` (`ct dev` and `dev.ct`) and `ct:gitops` (delivery with Flux or Argo CD). A session-start hook makes `ct` available in the session: it uses the `ct` on your `PATH`, or downloads a release when there is none or `ct.lock` pins another version.

## CLI reference

```
Global flags:
      --error-format string   how to print errors: text, or json for tools and AI agents (default "text")

ct init [dir] [flags]
  -d, --dir string            project directory (default ".")
      --force                 overwrite an existing main.ct and values.json (AGENTS.md, CLAUDE.md and .gitattributes are never overwritten)

ct template <name> <dir|repo> [flags]
  -n, --namespace string      default namespace for resources
  -o, --output string         output format: yaml or json (default "yaml")
  -f, --values stringArray    overrides layered on the project values file; repeat to deep-merge left to right
      --set stringArray       override a value (typed)
      --set-string stringArray  override a value as a string
      --validate              check objects against the Kubernetes API (default true)
      --no-cache              re-download the source and imported packages
      --locked                fail unless ct.lock pins exactly the imported packages and was written by this ct
      --offline               never download packages: use vendor/ or the package cache only

ct lock [dir] [flags]
      --update                re-resolve every version instead of keeping existing pins
  (selects the highest semver version of each package; without --update, unchanged imports keep their pins with no network)

ct vendor [dir] [flags]
  -o, --output string         copy the package and its dependencies to this directory (default: vendor/ in place)
      --offline               never download packages: use the package cache only

ct build [dir] [flags]
      --image string          image repository, e.g. ghcr.io/acme/app-package (required)
      --tag stringArray       image tag (repeatable, at least one)
      --set stringArray       build-time value, key=value (as ct template --set)
      --set-string stringArray  build-time string value, key=value
      --push                  push the image to the registry (credentials from the docker config)
      --output string         write the image as a tarball to this file (--push or --output is required)
      --source string         source URL for the org.opencontainers.image.source label
      --revision string       revision for the org.opencontainers.image.revision label

ct render <release file|dir> [flags]
  -o, --output string         directory to write the rendered releases to (required)
      --locked                fail unless every package's ct.lock pins exactly its imports
      --offline               never download packages: use vendor/ or the package cache only
      --annotate-source       annotate every object with the main.ct position that registered it

ct contract render [flags]    (runs inside a package image; prints the result envelope on stdout)
      --contract int          render contract version, 1 (required)
      --release-name string   release name (required)
      --namespace string      release namespace (required)
      --values string         YAML values file from the release; skipped when missing
      --package-ref string    package image reference, written to the ct.cloudticon.com/package annotation

ct check [dir] [flags]
      --name string           release name for Release.name (default: the directory name)
  -n, --namespace string      namespace for Release.namespace (default "default")
  -f, --values stringArray    check this combination only (default: the base and each values-* file)
      --set, --set-string, --validate, --locked, --offline   as in ct template

ct apply <name> <dir|repo> [flags]
  (template flags, with -o defaulting to no output, plus)
      --context string        kubeconfig context to use (required when stdin is not a terminal)
      --create-namespace      create the namespace if it does not exist
      --dry-run               check every object with the API server and print what would change; write nothing
      --adopt                 take over existing objects this release does not own
      --force-conflicts       take over fields another field manager owns
      --prune-namespaces      prune Namespaces the release no longer renders (kept by default)
      --prune-crds            prune CRDs the release no longer renders (kept by default)

ct diff <name> <dir|repo> [flags]
  (apply flags, except --dry-run, with)
  -o, --output string         text or json (default text)

ct delete <name> [flags]
  -n, --namespace string      namespace holding the release inventory
      --context string        kubeconfig context to use (required when stdin is not a terminal)
      --delete-namespaces     also delete the release's Namespaces (kept by default)
      --delete-crds           also delete the release's CRDs (kept by default)

ct explain <Kind>[.<field>...] | <package> [<export>] [flags]
      --api-version string    apiVersion of the kind when it is served under several (kinds only)
  -o, --output string         text or json (default text)

ct list [flags]
  -n, --namespace string      namespace to search
  -A, --all-namespaces        list releases across all namespaces
      --context string        kubeconfig context to use
  -o, --output string         table, json or yaml (default table)

ct dev [flags]
      --confine-sync          sync only files inside the project directory, also through links
      --env-file string       .env file to load ("" to skip) (default ".env")
      --context string        kubeconfig context (required when stdin is not a terminal)
      --name string           release name for labels/inventory (default "dev")
      --create-namespace      create the namespace before apply (default true)
      --delete                delete the dev release and exit

ct types [dir] [flags]
      --output string         output directory (default ~/.ct/types/<project-hash>)
      --operator              include operator globals (getStatus, setStatus, fetch, log, Env)
      --dev                   generate dev.d.ts for dev.ct

ct gen crd <file|dir|https-url>... [flags]
  -o, --output string         output directory; writes <out>/<group, dots as dashes>/<version>.ts (default "resources")
      --import string         module the generated files import resource and z from (default "../../")
  (directories are read recursively for *.yaml/*.yml, skipping files without a CustomResourceDefinition;
   files are written only after every source was read; groups must be DNS subdomains, versions DNS labels,
   kinds a capital letter followed by letters and digits, scopes Namespaced or Cluster; two group-versions
   that map to the same file (foo.io and foo-io) are an error; https only, every redirect too; a URL with
   user information or a source name with control characters or line separators (U+2028, U+2029) is a usage error (exit 2) — the URL, query
   string included, is written into the header)

ct gen kube <version> [flags]
  -o, --output, --import      as in ct gen crd (the core group goes to <out>/core/)
      --group-versions strings  group-versions to generate (default v1,apps/v1,batch/v1,autoscaling/v2,networking.k8s.io/v1,policy/v1,rbac.authorization.k8s.io/v1,storage.k8s.io/v1)
      --source string         read api__v1_openapi.json, apis__<group>__<version>_openapi.json from this directory instead of
                              https://raw.githubusercontent.com/kubernetes/kubernetes/<version>/api/openapi-spec/v3/
```

## How it works

1. **esbuild** bundles `main.ct` and its imports into one script with an inline source map. URL imports resolve from `~/.ct/cache/`; `async`/`await` is rejected by the parser with a precise location.
2. **Goja**, a JavaScript engine written in Go, runs the bundle with `Values` and `Release` as globals. Each factory call pushes an object to `__ct_resources`; `ct` records the call site of each push. Runaway scripts stop after a minute with a stack trace.
3. **Normalize**: objects are copied out of the JS runtime, `null`/`undefined` fields are dropped the way `JSON.stringify` drops `undefined` (empty objects and arrays like `emptyDir: {}` or `ingress: [{}]` are kept), and namespaced objects without a namespace get `-n`.
4. **Validate** against the Kubernetes API types and admission rules; reject duplicates.
5. **Order** objects like Helm does, add the release labels, and print YAML/JSON or server-side-apply them.

No Node.js runtime is needed. Everything runs inside the Go binary.

## Using ct as a Go library

```go
import (
    "github.com/cloudticon/ct/pkg/engine"
    "github.com/cloudticon/ct/pkg/validate"
)

tr := engine.NewTranspiler("/path/to/project")
js, err := tr.Bundle("/path/to/project/main.ct")

values, err := engine.LoadValues(engine.ValuesOpts{
    Files: []string{"values.yaml", "values-prod.yaml"},
    Set:   []string{"replicas=5"},
})

result, err := engine.Render(engine.ExecuteOpts{
    JSCode:    js,
    Values:    values,
    Namespace: "production",
    SourceDir: "/path/to/project",
})

problems := validate.Resources(result.Resources, result.Origin, result.Schemas) // diag.List
```

Errors from `Bundle`, `Render` and `validate.Resources` are `diag.List` values: structured diagnostics with code, position, resource, field path and hint.

## Source layout

```
cmd/ct/              CLI entry point
cmd/ct-controller/   in-cluster controller for CtRelease (docs/ct-controller.md)
cmd/ct-devbox/       MCP server that switches ct dev environments on and off (docs/ct-devbox.md)
api/v1alpha1/        CtRelease API types
deploy/controller/   ct-controller install manifests (CRD, RBAC, Deployment, ...)
deploy/devbox/       scripts of the box of ct-devbox (Dockerfile.devbox)
internal/
  applyerr/          cluster errors of apply as diagnostics with a position (ct apply, ct diff, ct dev)
  controller/        CtRelease reconciler, artifact store and HTTP server
  cli/               commands
  dev/               ct dev runner
  devbox/            ct-devbox: state, worker, status, tools, Access login
  mapper/            ct content-mapper (TypeScript 7 content mapper for editors)
  output/            YAML/JSON serializer
  scaffold/          ct init
pkg/
  engine/            transpiler (esbuild) + runtime (Goja) + values + package exports (ct explain <package>)
  diag/              structured diagnostics
  dts/               values.d.ts / globals.d.ts / dev.d.ts generation (ct types)
  gen/               resource() modules from CRDs and Kubernetes OpenAPI v3 (ct gen)
  manifest/          pure object transforms: cleaning, namespaces, ordering, duplicates
  validate/          Kubernetes schema and admission checks
  explain/           offline field reference for built-in kinds (ct explain)
  k8s/               cluster port: apply, dry-run plan, inventory, prune, exec, port-forward, logs
  sync/              ct dev file sync
  cache/             URL import cache (CT_CACHE_DIR, commit-pinned entries)
  lock/              ct.lock, package content hash, lock/vendor/offline resolution
  release/           Release files read by ct render
  pkgimage/          ct build: reproducible package image, push and tarball
  rendercontract/    render contract v1: the result envelope of ct contract render
  packages/          import parsing and dependency sync
examples/            the TypeScript examples of README.md and docs/ as projects, rendered in CI
test/e2e/controller/ manual end-to-end test of ct build + ct-controller + Flux on kind
```

## Development

```bash
go test -race ./...
go vet ./...
go build -ldflags="-s -w" -o ct ./cmd/ct
CT_BIN="$PWD/ct" go test -count=1 ./examples   # render the examples and a `ct init` project (needs network)
```

Every `ts` block of this file and `docs/*.md` is part of a project in `examples/`, line for line (the few that cannot render are listed with a reason in `examples/examples_test.go`); `go test ./...` fails when one changes without the other.

## Feedback and contributing

`ct` is young, and real-world charts are the best test it can get. If something doesn't render, validate or apply the way Helm would, [open an issue](https://github.com/cloudticon/ct/issues) with the smallest `main.ct` that shows it. Ideas and questions go to [Discussions](https://github.com/cloudticon/ct/discussions).

If `ct` saved you from one more `nindent`, a ⭐ helps other people find it.

## License

[Apache 2.0](LICENSE)
