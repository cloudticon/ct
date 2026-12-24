# Diagnostics and exit codes

Every error ct reports is a diagnostic with a **stable code**. Tools and coding agents match on the code, so codes are never renamed or repurposed by accident. With `--error-format json` diagnostics go to stderr as JSON; the format is described in [Validation and errors](../README.md#validation-and-errors).

## Exit codes

| Exit | Meaning | What to do |
| --- | --- | --- |
| 0 | success | — |
| 1 | the `.ct` code, values, manifests, lock or Release files are wrong, the flags must change (`not-owned`, `field-conflict`, `empty-render`), or the cluster rejected an object that ct applies or checks (`forbidden`, `invalid-value`, `unknown-kind`, ...) | fix what the diagnostic points at; for `forbidden`, check `--context` and RBAC |
| 2 | wrong use of ct: arguments, flags, unknown command (`usage`) | fix the call; the hint shows the usage line and an example |
| 3 | any other cluster error: connection, a refused request (listing, a failed delete or prune), `namespace-not-found`, `release-locked` | check the cluster, kubeconfig and `--context`; retry a `release-locked` later |

## Codes

### Code and values

| Code | Meaning |
| --- | --- |
| `syntax` | the source does not parse |
| `import` | an import cannot be resolved or downloaded, or is not available offline |
| `async-not-supported` | `async`/`await` used; rendering is synchronous |
| `runtime` | the script threw |
| `timeout` | the render ran longer than 1 minute |
| `memory-limit` | the render's heap grew by more than 1 GiB |
| `import-outside-package` | an import leaves its package (`../`, absolute path, symlink out, unsupported file type), or a remote source's sub-path contains `..` |
| `values` | a values file is missing or invalid |
| `unknown-values-key` | the script read a key that no values file or `--set` declares |
| `invalid-input` | a package rejected its input (a factory argument) |

### Manifests

| Code | Meaning |
| --- | --- |
| `duplicate-resource` | two objects with the same kind, namespace and name |
| `invalid-resource` | an object is not a valid Kubernetes object |
| `unknown-kind` | the kind is not known (no CRD) |
| `unknown-field` | a field that the schema does not have (built-in kinds and custom resources whose factory registered a schema) |
| `invalid-value` | a value of the wrong type or out of range (or outside a schema's `enum`), or a change to an immutable field |
| `missing-field` | a required field is missing (also a custom resource's `required` fields) |

Custom resources written with a typed factory from a `cloudticon/k8s` release that registers schemas are checked against the factory's schema: `spec.parentRefs[0].name` style paths, no new codes. A resource whose factory registered no schema (hand-written `resource(…, { spec: {} as any })`, an older `cloudticon/k8s`) gets metadata checks only. When two factories register different schemas for one apiVersion and kind (a typed factory and a hand-written `resource()` of the same kind, or two versions of one CRD package), neither is trusted: objects of that kind get the metadata checks only, whatever the module order. The same schema registered twice is no conflict. Schemas registered for built-in groups (`v1`, `apps/v1`, `networking.k8s.io/v1`, ...) are ignored: built-in kinds are checked from the Kubernetes Go types. `ct gen crd` leaves a field with a schema `default` out of `required`, because the API server fills it in before it validates. `--validate=false` skips them.

### Packages and lock

| Code | Meaning | Fix |
| --- | --- | --- |
| `lock-mismatch` | `ct.lock` is missing or invalid, an import is not pinned, a pin is unused, or a vendored project lacks a package | `ct lock`, then `ct vendor` if you vendor |
| `package-hash-mismatch` | a package's files differ from the hash in `ct.lock` | restore it (`ct vendor` again) or re-pin (`ct lock --update`) |
| `ct-version-mismatch` | the running ct did not write `ct.lock` | install that ct, or run `ct lock` with this one |
| `version-conflict` | one package is imported at two versions (for example `k8s@v1.33.2` by a package and `k8s@v1.35.0` by `main.ct`); a render loads one version per package | `ct lock` selects one version for the whole project, or import the same version everywhere |

See [Packages, `ct.lock` and vendoring](packages.md).

### GitOps

| Code | Meaning | Fix |
| --- | --- | --- |
| `invalid-release` | a Release file does not parse or validate, or two releases render to the same or nested directories | fix the file; releases in one directory need different names |
| `secret-data` | `ct render` met a `Secret` with `data` or `stringData` | use the cluster's secret operator, or `spec.allowSecretData: true` |

In `ct render`, a diagnostic also carries `release`: the Release file being rendered. `file` is then relative to that release's package:

```
Error: releases/krs/app.yaml: main.ct:13:7: Secret "db" (namespace "app"): stringData: … [secret-data]
```

See [GitOps](gitops.md).

### Package images

| Code | Meaning | Fix |
| --- | --- | --- |
| `render-output-too-large` | a package image's render result is larger than 4 MiB after gzip, so it does not fit the render contract envelope | render fewer or smaller objects; split the package |

### Cluster

| Code | Meaning | Fix |
| --- | --- | --- |
| `namespace-not-found` | the target namespace does not exist (`ct diff` and `ct apply --dry-run` report it once per namespace, with the number of objects) | `--create-namespace`, or a Namespace object in `main.ct` |
| `forbidden` | the cluster refused access | check `--context` and the user's RBAC |
| `not-owned` | an existing object belongs to no or another release | `--adopt` if this release should own it |
| `field-conflict` | another field manager owns fields the code sets | `--force-conflicts`, or stop setting them |
| `empty-render` | the render is empty and applying would prune the whole release | fix the input; `ct delete` to remove a release |
| `release-locked` | another ct run holds the release Lease | wait, or delete a stale Lease |

See [`ct apply` and `ct delete`](apply.md).

### Other

| Code | Meaning |
| --- | --- |
| `usage` | ct was called wrongly (exit 2) |
| `error` | anything else |

## Codes added with the GitOps work

`memory-limit`, `import-outside-package`, `lock-mismatch`, `package-hash-mismatch`, `ct-version-mismatch`, `invalid-release`, `secret-data`, `empty-render`, `not-owned`, `field-conflict`, `release-locked`. Directory packages added `version-conflict`. Package images added `render-output-too-large`. Tools that match on codes should handle them; `ct init` lists them in the generated `AGENTS.md`.
