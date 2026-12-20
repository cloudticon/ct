# `ct apply` and `ct delete`: ownership, prune and locking

`ct apply` renders, validates, applies with server-side apply and prunes what the code no longer renders. Since the GitOps work it follows one rule: **ct changes and deletes only what belongs to the release, and only on request takes over anything else.** This chapter explains how that works. For the commands themselves, see [Releases](../README.md#releases-apply-diff-list-delete) in the README; for clusters run by Flux or Argo CD, see [GitOps](gitops.md).

## What belongs to a release

An object belongs to release `R` in namespace `N` when:

- its label `ct.cloudticon.com/instance` is `R`, and
- its annotation `ct.cloudticon.com/release-namespace` is `N` (objects applied by older ct have no such annotation and count as owned).

ct sets both on every object it applies. Its instance label always wins over one set in the code. Because of the release namespace, two releases with the same name in two namespaces (`app` in `staging` and `app` in `prod`) never touch each other's objects.

The inventory ConfigMap `ct-inventory-<release>` still lists what the release applied, now with each object's UID. It is used as a **hint**: ownership is checked on the live object every time.

## Applying: field manager per release

Each release applies with its own field manager, `ct-<release>`, and **without forcing**. Two things can stop an apply:

### `not-owned`: the object exists and is someone else's

An object with the same kind, namespace and name already exists, and it does not carry the release's instance label: created by hand, by Helm, by Flux or Argo CD, or by another ct release.

```
Error: main.ct:4:1: Deployment "web" (namespace "prod"): the object already exists and was not created by this release [not-owned]
  hint: ct takes over existing objects only on request: pass --adopt if this release should own it, or rename the object
```

`--adopt` takes it over: ct labels it as the release's and applies. Use it when you migrate an object to ct on purpose.

Exception: a Namespace that ct created with `--create-namespace` (labelled `app.kubernetes.io/managed-by=ct`, no instance label) counts as owned.

### `field-conflict`: another tool owns the fields

The object is the release's, but some fields were last set by another field manager: `kubectl edit`, `kubectl scale`, an HPA, a mutating controller.

```
Error: main.ct:4:1: Deployment "web" (namespace "prod"): fields owned by another field manager (kubectl-edit): … [field-conflict]
  hint: another tool or person set these fields; pass --force-conflicts to take them over, or stop setting them in the code
```

Either pass `--force-conflicts`, or stop setting the field in `main.ct` (for example, leave `replicas` out when an HPA scales the Deployment).

### Moving from older ct

Older ct used a single field manager named `ct` for every release. The first apply with the new ct migrates automatically: conflicts with `ct` are forced, and `ct` then gives up its fields, so fields the code no longer sets are removed as before. Nothing to do by hand.

### `ct dev`

`ct dev` re-applies again and again on a development cluster, where controllers and `kubectl edit` change fields all the time. It always takes conflicting fields back, as with `--force-conflicts`. It never adopts another release's objects: if a `ct apply` release already owns them, give the dev release that name with `--name`, or `ct delete` the other release first.

## Prune and delete: only what is provably the release's

Objects that disappear from the code are pruned on the next apply; `ct delete <release>` deletes everything the inventory lists. Both follow the same rules.

1. **Read first, then delete with a precondition.** ct reads each candidate and deletes it only if it is owned by the release (label and release namespace) and its UID is the one ct applied. The delete carries a UID precondition, so an object re-created by someone in the meantime is left alone. Skipped objects are reported as `left in place`, with the reason: `it belongs to release api in namespace staging, not web`, or `it was deleted and re-created since ct applied it`.
2. **Namespaces and CRDs are kept.** Deleting a Namespace deletes everything in it; deleting a CRD deletes every custom resource of that kind. They are pruned or deleted only with an explicit flag:

   | Command | Flags |
   | --- | --- |
   | `ct apply` | `--prune-namespaces`, `--prune-crds` |
   | `ct delete` | `--delete-namespaces`, `--delete-crds` |

   Kept objects stay in the inventory, even after `ct delete`, so `ct delete --delete-namespaces` can finish the job later. `ct diff` and `ct apply --dry-run` show them as `keep`.
3. **An empty render does not wipe a release.** If the render has no objects but the inventory does, `ct apply` stops with `empty-render` instead of pruning everything. A wrong directory or a values file that disables everything is the usual cause. To remove a release on purpose, use `ct delete`.

```
Error: the render has no objects; applying it would prune all 7 object(s) of the release [empty-render]
  hint: check the source directory and values; to remove the release on purpose, use `ct delete`
```

`ct delete --dry-run` lists what would be deleted in deletion order without changing anything.

## One run at a time: the release Lease

`ct apply` and `ct delete` hold a Lease (`coordination.k8s.io/v1`) named `ct-release-<release>` in the inventory namespace while they run. A second run on the same release (a laptop and CI, two CI jobs) fails at once:

```
Error: release web is locked by ct-runner-42-1234-9f3a2c1d until 2026-12-20T14:02:00Z [release-locked]
  hint: another ct is applying or deleting this release; wait for it to finish (the lock expires 2m0s after its last renewal), or delete the Lease ct-release-web in namespace prod if that run is gone
```

- The holder is named `ct-<host>-<pid>-<random>`, so you can tell who holds it.
- The Lease lasts 2 minutes and is renewed every 40 seconds while the run is alive; a crashed run blocks others for at most 2 minutes. A finished run deletes it.
- On a first install whose namespace does not exist yet there is nothing to protect, and no Lease is taken.
- `ct diff` and `ct apply --dry-run` change nothing and take no Lease.
- `release-locked` exits with code 3, like other cluster errors, so scripts can retry.

On top of the Lease, the inventory is written with its `resourceVersion`: if it changed while ct was applying, the write is a conflict ("the inventory changed while ct was applying (another ct run?); apply again") instead of a silent overwrite.

### RBAC

Besides the release's own objects and the inventory ConfigMap (as before), the kubeconfig user now needs, in the inventory namespace:

```yaml
- apiGroups: ["coordination.k8s.io"]
  resources: ["leases"]
  verbs: ["get", "create", "update", "delete"]
```

## Flags at a glance

| Flag | Command | Effect |
| --- | --- | --- |
| `--adopt` | apply, diff | take over existing objects this release does not own |
| `--force-conflicts` | apply, diff | take over fields another field manager owns |
| `--prune-namespaces`, `--prune-crds` | apply, diff | allow pruning Namespaces / CRDs the release no longer renders |
| `--delete-namespaces`, `--delete-crds` | delete | also delete the release's Namespaces / CRDs |
| `--locked`, `--offline` | template, check, apply, diff | see [Packages](packages.md) |

## Troubleshooting

| Symptom | Cause | Fix |
| --- | --- | --- |
| `not-owned` on the first apply of an existing app | the objects were made by hand, Helm or another tool | `--adopt` once, after checking `ct diff` |
| `not-owned` in `ct dev` | a `ct apply` release owns the objects | `ct dev --name <that release>`, or `ct delete` it |
| `field-conflict` on `replicas` | an HPA or `kubectl scale` set it | drop `replicas` from the code, or `--force-conflicts` |
| `empty-render` | wrong directory, or values that render nothing | fix the input; `ct delete` to remove the release |
| `release-locked` | another run is in progress, or one crashed | wait (at most 2 minutes after a crash), or delete the Lease |
| `ct delete` left objects behind | Namespaces/CRDs without the flag, or objects someone else owns now | read the `left in place` lines; add `--delete-namespaces` / `--delete-crds` if intended |
| `forbidden` on `leases` | the kubeconfig user lacks Lease permissions | add the RBAC above |
