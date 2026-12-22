# `ct-devbox`: development environments over MCP

`ct-devbox` lets an agent (Claude, or any MCP client) run a branch from its sources on a cluster: every push is live within seconds, without building an image. It switches the environment on and off, shows what is wrong in it and runs commands there.

```
git push ──> box (git.sh follows the branch, box.sh runs `ct dev`) ──sync──> app pod
                 ▲ on / off, branch                                           ▲ status, logs, commands
MCP client ──> Cloudflare Access ──> ct-devbox ───────────────────────────────┘
```

- **The server** (`cmd/ct-devbox`, image `ghcr.io/cloudticon/ct-devbox`) is small and always on. It only scales Deployments, deletes what `ct dev` made, reads state and logs, and executes commands in pods. It has no rights to Secrets, quotas, network rules or roles.
- **The box** (image `ghcr.io/cloudticon/ct-devbox-box`) is a pod in a namespace of its own with two containers. `git` holds the GitHub token and checks out the last commit of the branch. `devbox` runs `ct dev --confine-sync`, and with it `main.ct` and `dev.ct` of the branch; it never sees the token.
- **The app** is deployed by `ct dev` from `dev.ct` of the branch.

Everything that must not depend on the branch stays in GitOps: namespaces, quotas, network policies, admission rules, the database, the box, the rights of both accounts. Write those Deployments **without `replicas`**: `ct-devbox` owns that field, and `0` means off.

## Settings

One YAML file, `--config` (default `/etc/ct-devbox/config.yaml`). Unknown keys are errors.

```yaml
publicURL: https://ct-devbox.example.com   # the MCP address is /mcp below it
auth:                                      # the Cloudflare Access application in front (Managed OAuth on)
  teamDomain: https://<team>.cloudflareaccess.com
  audience: <AUD tag>
  allowedEmails: [me@example.com]
idleAfter: 48h                             # unused for this long = switched off, with its database
projects:
  web:
    url: https://web-dev.example.com
    namespace: web-dev                     # of the app; not shared with anything else
    release: web                           # release name of `ct dev`
    app: { deployment: web, container: web }
    database: { deployment: postgres, container: postgres }
    services: [photos]                     # other GitOps Deployments that run with the environment
    box: { namespace: web-devbox, deployment: devbox }
    imagePrefix: "ghcr.io/acme/web:devbox-"  # optional, + full commit = the image CI built from it
```

Pods of a Deployment `<name>` carry the label `app: <name>`. When it switches off, the server deletes every Deployment, Job and CronJob of `namespace` that is not listed here.

## Tools

| Tool | What it does |
| --- | --- |
| `list_projects` | the projects and whether each is on |
| `status` | database, app and box apart: running, the error now, the last error, and the commit that really answers |
| `turn_on` | on for a branch, or moves a running environment to another branch; returns at once, poll `status` until `ready` |
| `turn_off` | off, with the database |
| `restart` | the app (in place, or `clean` for a new pod) or the box |
| `clear_database` | an empty database, migrated again by the app |
| `logs` | of the app, the database, the box or its `git` container |
| `run_command` | a shell command in the app or the box, at most 80 seconds |
| `use_ci_image`, `use_source` | the image CI built from a commit instead of the sources, and back; the database stays |

A push, and every tool except `list_projects` and `status`, counts as use. Every call is written to the log with the login, the arguments and the outcome, never with the result.

## State

The ConfigMap `devbox-state` in the box's namespace: `ENABLED`, `BRANCH`, `COMMIT`, `CI_IMAGE` and the server's own keys. The box reads `BRANCH`, `COMMIT` and `CI_IMAGE` as environment variables when it starts (`configMapKeyRef` with `optional: true`). A worker per project compares the cluster with this state once a minute and after every tool call, so a restart of the server loses nothing.

## What a project has to provide

`git.sh` writes `zz.devbox-commit` after all other files: the commit, then the list of its files, then `#end`. A supervisor in the app pod, started by `command` in `dev.ct`, restarts the app when that file changes and tells the server how it went:

| File in the app container | Meaning |
| --- | --- |
| `/tmp/devbox/running` | the commit that answers; absent = the app does not answer |
| `/tmp/devbox/error` | what is wrong now; absent = nothing |
| `/tmp/devbox/last-error` | the last thing that went wrong, stays |
| `/tmp/devbox/restart` | made by the server: restart the app, then delete the file |

With `CI_IMAGE` set, `dev.ct` must use that image, without `sync` and `command`, and keep its probes (`probes: true`): the environment is ready when the readiness probe passes.

The box runs code of the branch with a Kubernetes account that can create Deployments, Services and Ingresses. Keep production out of its reach with a quota, network policies and admission rules (host names of Ingresses, images and Secrets of pods, Service types), not with trust in the branch.

| Variable of the box | Container | Meaning |
| --- | --- | --- |
| `REPO_URL`, `BRANCH`, `COMMIT`, `GITHUB_TOKEN` | `git` | what to follow, and a read-only token |
| `RELEASE`, `CI_IMAGE` | `devbox` | release name, and the image `dev.ct` reads with `env("CI_IMAGE", "")` |
| `PREPARE` | `devbox` | optional command that runs first, for example one that creates Secrets |
| `POLL_SECONDS` | both | how often to look, default 2 |
