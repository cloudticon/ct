# ct documentation

The [README](../README.md) is the reference: install, writing `main.ct`, values, every command and flag. These chapters go deeper.

| Chapter | Read it when |
| --- | --- |
| [Packages, `ct.lock` and vendoring](packages.md) | you import packages and want the same result everywhere, or must render with no network; also `ct gen` for typed CRD and built-in resources |
| [Rendering: reproducible, confined and bounded](rendering.md) | you want to know what a render may read, how long it may run, and why the output is byte-identical |
| [`ct apply` and `ct delete`: ownership, prune and locking](apply.md) | you apply to a cluster and meet `not-owned`, `field-conflict`, `empty-render` or `release-locked` |
| [ct with GitOps (Flux and Argo CD)](gitops.md) | you deliver through a GitOps repository |
| [`ct-controller`: render package images in the cluster](ct-controller.md) | you deliver a package image through a `CtRelease` and Flux |
| [`ct-devbox`: development environments over MCP](ct-devbox.md) | you want an agent to run a branch from its sources on a cluster, live after every push |
| [Diagnostics and exit codes](diagnostics.md) | you script ct or build a tool on its errors |
| [Upgrading to v0.1.0](upgrading.md) | you upgrade an existing project or cluster; see also the [release notes](releases/v0.1.0.md) |

Direction documents: [ct as an AI-friendly Helm replacement](rfc/ai-friendly-helm-replacement.md), [GitOps delivery with Flux and Argo CD](rfc/gitops-delivery.md).
