# RFC: generic factories, resource versioning and custom resources

- **Status:** accepted direction (2026-12-20)
- **Scope:** ct CLI, `cloudticon/k8s`, new `cloudticon/crds`, `cloudticon/k8s-factories`, adapters
- **Follows:** [ai-friendly-helm-replacement.md](ai-friendly-helm-replacement.md), [gitops-delivery.md](gitops-delivery.md)

## Why

ct replaced Helm on every cluster we run, but the layer above the typed primitives never took off:

- No package in production imports `cloudticon/k8s-factories`. They all write `deployment()`/`service()` by hand and copy the same helpers (env from secret, HTTP app with three probes, migration Job, ingress paths).
- `k8s-factories` assumes Istio, has real bugs (an RWO PVC under a RollingUpdate Deployment never rolls; HPA plus `replicas` fight under server-side apply; shallow `deploymentOverrides`) and returns untyped objects.
- `cloudticon/k8s` has no tags (everything is `@master`), mixes built-in kinds with Istio, cert-manager and our own CRDs in one index, and records no Kubernetes version.
- The generator (`cloudticon/k8s-resource-genrator`, Node) cannot regenerate built-in kinds (the OpenAPI → "CRD form" step is not in the repository) and emits wrong types: `int-or-string` as `string`, type-mismatched defaults (`creationTimestamp: z.string().default({})`) and ~600 `.default("")` per file that turn required fields optional.
- Custom resources are written as `resource("traefik.io/v1alpha1", "Middleware", { spec: {} as any })` and ct checks only their metadata.

## Decisions

1. **Factories are generic.** The library assumes nothing about a cluster. Anything cluster-specific is an adapter, chosen by a platform layer the user writes.
2. **Gateway API is the default exposure.** `expose.http` renders `HTTPRoute` (`gateway.networking.k8s.io/v1`) attached to a Gateway given by the platform or values. Ingress is an adapter. Istio/Traefik adapters exist only for features outside the standard (e.g. a Traefik Middleware through an `ExtensionRef` filter).
3. **Secrets abstraction is in the core from the start.** An app declares what it needs; a `SecretSource` adapter decides what is created. Core ships `existing()` (the Secret already exists); `externalSecrets()` is the first adapter, `infisical()` a separate package.
4. **Built-in kinds track the three newest Kubernetes minors.** `cloudticon/k8s` holds only built-in kinds; its version mirrors the Kubernetes minor (as of 2026-12: `v1.36.x`, `v1.37.x`, `v1.38.x`), patch = generator fixes, one `release-1.<minor>` branch each. When a new minor ships, the oldest branch stops getting releases.
5. **Factories target the common subset.** They use only GA APIs present in every supported minor, so their output does not depend on the cluster. The cluster version matters for validation, not for imports: `kubeVersion` in the Release / `--kube-version`, read from the server on `apply`.
6. **Custom resources are versioned by their upstream project.** One monorepo `cloudticon/crds`, a directory per project (`gateway-api/`, `cert-manager/`, `istio/`, `external-secrets/`, `prometheus-operator/`, `cloudticon/`), tags prefixed with the directory and carrying the upstream version: `gateway-api/v1.2.1`.
7. **Monorepo packages, Go style.** `github.com/cloudticon/crds/gateway-api@v1.2.1` is the directory `gateway-api` of `cloudticon/crds` at tag `gateway-api/v1.2.1`. Adapters of the factories use the same layout (`k8s-factories/adapters/infisical@v0.3.0`).
8. **One copy of a package per project.** When the import graph asks for several semver versions of one package, `ct lock` selects the highest (minimal version selection) and pins every request to it; without a lock, differing versions are a `version-conflict` error. A branch and a tag of the same package never unify silently.
9. **The generator moves into ct** (Go, no Node): `ct gen crd <file|url|dir>` and `ct gen kube <minor>`, with correct `int-or-string`, typed defaults, `required` kept, and a header recording source, version and input hash. The schemas it emits also drive validation of custom resources in ct.

## Factory core (sketch)

```ts
import { app, config, env, secret, probe, expose, policy } from "github.com/cloudticon/k8s-factories@v1.0.0";

const cfg = config("env", Values.env);                       // hashed ConfigMap name: a change rolls pods
const db = secret("db", { remote: "db", keys: ["DATABASE_URL"] });

const api = app.web({
  name: "api", image: Values.image, args: ["api"], ports: { http: 3000 },
  env: { DATABASE_URL: db.key("DATABASE_URL") }, envFrom: [cfg],
  probes: probe.http("/health"), resources: "small",
  scaling: { min: 2, max: 5, cpu: 70 },                      // HPA + PDB, no replicas
});
app.worker({ name: "worker", image: Values.image, singleton: true });   // Recreate
app.job({ name: "migrate", image: Values.image, args: ["migrate"] });
app.cron({ name: "cleanup", schedule: "0 3 * * *", image: Values.image });
app.stateful({ name: "redis", image: "redis:7", volumes: { "/data": "1Gi" } });
expose.http({ hosts: [Values.host], routes: { "/api": api, "/": web } });  // HTTPRoute
policy.allow(worker).to(api, "http");                                     // NetworkPolicy
```

- Kinds: `web`, `worker`, `job`, `cron`, `stateful`; each returns typed manifests plus `ref(port)`.
- Defaults: RollingUpdate `maxUnavailable: 0`, `runAsNonRoot`, no `replicas` with scaling, PVCs only through StatefulSet.
- Every factory takes `patch` (deep merge; lists of containers, env, ports and volumes merge by `name`).
- Adapter interfaces: `ExposeBackend` (gatewayApi default, ingress, istio, traefik), `SecretSource` (existing default, externalSecrets, infisical), `Monitoring` (serviceMonitor, podMonitor, vmPodScrape), `Certificates` (certManager). Adapters are versioned by the operator they target.
- `createPlatform({ expose, secrets, monitoring, defaults })` lives in the user's organisation repository, not in the library.

Secrets: `secret(name, { remote, keys?, template? })`. `remote` is a logical name the adapter maps to a path/project; `template` builds derived values (`DATABASE_URL` from `username`/`password`) and is translated by adapters that support templates (`existing()` rejects it). Restart-on-change is a platform default (an annotation), not an app concern.

## Plans

Each is a separate implementation plan under `docs/superpowers/plans/`, in this order:

1. ct: monorepo directory packages with prefixed tags; one version per package (`version-conflict`, selection in `ct lock`).
2. ct: `ct gen crd` / `ct gen kube` in Go; tagged `cloudticon/k8s` `v1.36`–`v1.38`.
3. `cloudticon/crds` starting with `gateway-api`; validation of custom resources in ct from the schemas their factories register.
3b. `kubeVersion` for validation of built-in kinds and `k8s.io/*` at the newest supported minor.
4. `k8s-factories@v1` core (app kinds, config, env, secret, probe, expose via Gateway API, policy, patch).
5. Adapters: externalSecrets, ingress, serviceMonitor, infisical; `createPlatform`.
