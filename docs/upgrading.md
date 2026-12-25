# Upgrading to v0.1.0

This page lists what behaves differently in v0.1.0 than in v0.1.0-beta.1 and what to check when you upgrade an existing project or cluster. The [release notes](releases/v0.1.0.md) say in which version each change arrived, with an example before and after.

Start with `ct check` on every project. It renders and validates the base and every `values-*` file without a cluster.

## Values

| Before | Now | What to do |
| --- | --- | --- |
| `-f` replaced the project values file | `values.json` (or `.yaml`/`.yml`) is always the base, `-f` files merge over it | override the keys a `-f` file must not inherit |
| reading a key no values file declares gave `undefined` | `unknown-values-key`, also for `Values.x ?? "default"` | declare every key; write `null` for an optional one |

## Exit codes

Every failure used to exit with 1. Now 1 means the code, values, manifests, lock or Release files are wrong, or the cluster rejected an object that ct applies or checks; 2 means ct was called wrongly; 3 means the cluster is unreachable or refused another request (listing, a failed delete or prune), `namespace-not-found` or `release-locked`. In `ct dev`, a failure that is not a diagnostic also exits with 3.

## `--context`

When stdin is not a terminal, `ct apply`, `ct delete`, `ct diff` and `ct dev` require `--context <name>` (except inside a cluster). Add it to CI jobs and scripts. In a terminal the default context is used, and ct prints which cluster that is.

## Factories and libraries

Import every library by a tag:

| Library | Version |
| --- | --- |
| `github.com/cloudticon/k8s-factories` | `v1.1.0` (needs ct v0.1.0-beta.5 or newer) |
| `github.com/cloudticon/k8s` | `v1.36.2`, `v1.37.2`, `v1.38.2` |
| `github.com/cloudticon/crds/gateway-api` | `v1.7.1+k8s.1` |

`k8s-factories@v1.1.0` imports `k8s@v1.36.2`. If your project imports a newer tag of `k8s`, run `ct lock`, which selects one version for the whole project. A branch is never compared with a tag, so `k8s@master` next to it is a `version-conflict` that `ct lock` cannot resolve.

A factory of v1.1.0 rejects what it does not know with `invalid-input`: an unknown option, `null` for an option (`env` and `patch` still take it), a field of `resources` other than `requests` and `limits`, and a route `{ app }` without `port`.

With a `ct.lock`, a branch import stays on the pinned commit until `ct lock --update`.

### From `webApp` and `createFactory`

Since `k8s-factories` v1.0.0 the old helpers are gone. The [release notes](releases/v0.1.0.md#webapp-createfactory-and-expose-are-gone) have a whole project before and after.

| Before | After |
| --- | --- |
| `webApp({ … })` | `app.web({ … })` |
| `port: 8080` | `ports: { http: 8080 }` |
| `hpa: { min, max, cpu, memory }` | `scaling: { min, max, cpu, memory }`; needs `resources.requests`, and not together with `replicas` |
| `probes: "/health"` | `probes: probe.http("/health")` (also adds a startup probe) |
| `resources: "small"` | the same names, new values: no CPU limit, and `small` requests `50m` CPU instead of `100m` |
| `env.configMap(name, key)` | `env.config(name, key)`; `env.secret` is unchanged |
| `volumes: { "/d": "claim" }` | `volumes: { "/d": vol.claim("claim") }` |
| `vol.configMap(name)` | `vol.config(name)`; `vol.secret` and `vol.emptyDir` stay (`emptyDir` takes the size limit as a string) |
| `vol.pvc({ size })` | declare the claim with `persistentVolumeClaim` from `k8s` under its old name, `<app>-<path with - for />` (`/var/data` of `api` is `api-var-data`), and mount it with `vol.claim`; otherwise apply prunes it |
| `annotations` | `annotations` (workload) and `podAnnotations` (pods) |
| `serviceType: "NodePort"` | `patch: { service: { type: "NodePort" } }` |
| `tty: true` | `patch: { container: { tty: true } }` |
| `deploymentOverrides`, `serviceOverrides` | `patch.workload`, `patch.pod`, `patch.container`, `patch.service` |
| inline `expose: { type: "ingress", host }` | `expose.ingress({ name, hosts: [host], routes: { "/": api } })` |
| `expose({ type: "ingress", tls: { secretName } })` | `expose.ingress({ …, tlsSecret })` |
| `expose({ type: "istio" })` | `expose.http`, a Gateway API `HTTPRoute` (needs a Gateway); no `VirtualService`, `Gateway` or `Certificate` |
| `routes: [{ prefix, destination }]` | `routes: { "/api": api }` |
| `createFactory({ networking, webApp: { defaults } })` | `createPlatform({ gateway, defaults })`; it returns `app` only, import `expose` from the library; `replicas` and `scaling` cannot be defaults |
| `createFactory({ networking: { ingressClassName, annotations, tls } })` | `className`, `annotations` and `tlsSecret` in every `expose.ingress`; `createPlatform` has no ingress defaults |
| `resourcePresets`, `transform` | no counterpart: write `{ requests, limits }`, or wrap the factory in your own function |

Pods of the new factories run as non-root with all capabilities dropped. An image that must run as root needs `securityContext: false`. Run `ct diff` before the first apply.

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

Compare the output of `ct template` with what your old ct printed. Apart from the values and factory changes above, it differs when the code used `Date`, `Math.random()`, the time zone or pushed to an array in `Values`.

Custom resources whose factory registers a schema (`resource()` of `k8s` v1.36.2, v1.37.2 and v1.38.2) are now validated.

Built-in kinds are checked against Kubernetes 1.38 instead of 1.35. Alpha APIs that Kubernetes dropped in between no longer pass:

| Before | Now | What to do |
| --- | --- | --- |
| `PriorityClass` in `scheduling.k8s.io/v1alpha1` rendered | `unknown-kind` | use `scheduling.k8s.io/v1` |
| `Workload` in `scheduling.k8s.io/v1alpha1` rendered | `unknown-kind` | move to the version your cluster serves; ct knows `v1alpha3` and `v1beta1` |
| `workloadRef` in a pod spec rendered | `unknown-field` | Kubernetes 1.38 has `schedulingGroup` instead |

If an older cluster still needs one of these, pass `--validate=false`; it turns off all validation of that run. `ct render` has no such flag.

## Packages

- The cache can be moved with `CT_CACHE_DIR`, and ct no longer needs a home directory.
- Two versions of one package in one render are a `version-conflict`. For two tags, `ct lock` selects the highest.
- Package downloads stop after 2 minutes or 256 MiB, counted for the whole shallow clone (`.git` included) even when you import one directory of the repository. The limits cannot be changed: move a package that hits them to a small repository of its own.
- New: `ct lock`, `ct vendor`, `--locked`, `--offline`. Nothing changes until you create a `ct.lock`. We recommend running `ct lock` in every project and committing the file. See [Packages](packages.md).
- Once a project has a `ct.lock`, upgrading ct means running `ct lock` again with the new version: `ct render`, `ct vendor` and `--locked` refuse a lock written by another version.
- `ct vendor` copies only the files that renders read (since v0.1.0-beta.3), so run it again after upgrading from an earlier beta.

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

`ct dev` always takes conflicting fields back (as with `--force-conflicts`) but has no `--adopt`: an existing object that does not belong to its release, whether made by hand, by another tool or by another release, is `not-owned`. Use `--name` to work on a release installed with `ct apply`.

`ct dev --delete` also keeps Namespaces and CRDs and has no flag to delete them. `ct delete <name> -n <namespace>` with `--delete-namespaces`/`--delete-crds` does.

See [`ct apply` and `ct delete`](apply.md) for details.

## Diagnostic codes

- Problems with values files have the code `values` instead of `error`.
- A duplicate object no longer hides the other problems, so one run can report several.
- An object the cluster rejects has a code, the field path and the line of `main.ct`.
- In `ct dev`, a rejected apply (an object or a missing namespace) and `release-locked` from `ct dev --delete` are printed without `running dev mode:` in front. Other errors keep it, such as a failure to run `main.ct` or `release-locked` while `ct dev` applies.
- `ct diff` and `ct apply --dry-run` report `namespace-not-found` once per namespace, with the number of objects.

New codes since v0.1.0-beta.1: `forbidden`, `invalid-input`, `values`, `unknown-values-key`, `usage`, `memory-limit`, `import-outside-package`, `lock-mismatch`, `package-hash-mismatch`, `ct-version-mismatch`, `version-conflict`, `invalid-release`, `secret-data`, `empty-render`, `not-owned`, `field-conflict`, `release-locked`, `render-output-too-large`. See [Diagnostics](diagnostics.md).

## New: GitOps

`ct render` turns Release files into plain manifests for Flux or Argo CD. Start with the [GitOps guide](gitops.md).
