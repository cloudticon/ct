# Rendering: reproducible, confined and bounded

`ct template`, `ct check`, `ct apply`, `ct diff`, `ct dev` and `ct render` all run the same render engine: esbuild bundles `main.ct` with its imports, and an embedded JavaScript runtime executes it. This chapter describes the guarantees that engine gives. They matter most when a render's output is committed (GitOps) or when CI renders code from repositories it does not control while holding a write token.

## Same input, same bytes

Rendering the same sources with the same values gives byte-identical output on every machine, in every time zone, on every run:

| Source of difference | What ct does |
| --- | --- |
| `Date`, `Date.now()` | always 1970-01-01T00:00:00Z |
| time zone (`getHours()`, `toString()`) | the process runs in UTC, whatever `TZ` says |
| `Math.random()` | a fixed seed: the same sequence on every run |
| `Values` | each script gets its own copy; writing to it changes nothing outside the render |
| object and file order | sorted before printing |

A ConfigMap built from those values renders the same on a laptop and with `TZ=Asia/Tokyo` in CI:

```yaml
data:
  h: "0"                            # new Date().getHours()
  now: "1970-01-01T00:00:00.000Z"   # new Date().toISOString()
  r: "0.6764556596678251"           # Math.random()
```

Consequences:

- Do not use `Date` for timestamps or `Math.random()` for unique names: they are constants now. Put build information (a version, a commit) into values instead (`--set image.tag=…`).
- Two renders can be compared with `git diff` or `test -z "$(git status --porcelain rendered/)"`. That is how the [GitOps CI check](gitops.md#ci-verify-what-is-committed) works.

## Imports stay inside the package

A file can import only files of its own package:

- files of the project import files of the project;
- files of an imported package import files of that package;
- a remote source rendered from a sub-path may import files anywhere in its repository.

Everything else fails with `import-outside-package`:

```
Error: main.ct:1:15: import "../outside.json" leaves the package [import-outside-package]
    1 | import o from "../outside.json";
  hint: imports stay inside their package: the project directory, or the imported package's own files; move the file into it
```

That covers:

- `../` that leaves the package, and absolute paths;
- symlinks that point outside the package (for example `ln -s /etc/hostname h.json`); the target's content is never printed in the error;
- file types other than `.ts`, `.ct`, `.tsx`, `.js` and `.json`.

ct also reads no `tsconfig.json` and does no `node_modules` lookup: there is no npm, and nothing from a parent directory can change how a package compiles. There is still no `async`/`await`; rendering is synchronous.

The reason: without confinement, `import x from "../../.env"` in a package someone else wrote would end up in the rendered manifests, and in a GitOps repository those are committed and pushed.

## Limits

| Limit | Default | Diagnostic |
| --- | --- | --- |
| render time | 1 minute | `timeout` |
| heap growth during a render | 1 GiB | `memory-limit` |
| package download time | 2 minutes | `import` |
| package download size | 256 MiB | `import` |

```
Error: rendering did not finish within 1m0s [timeout]
  hint: look for an endless loop or recursion around the frames below
```

The memory check is a coarse guard against runaway loops, not a sandbox. It samples the heap while the script runs, so one huge allocation inside a single built-in call (for example `new Array(4e8).fill(0)`) can finish before it is noticed. Programs that embed the engine as a Go library can change both limits in `engine.ExecuteOpts` (`Timeout`, `MemoryLimit`).

## What the engine reports about its inputs

The engine records every file a render read: the project's sources, the sources of every imported package and the values files. `ct render` hashes exactly that set into the `ct.cloudticon.com/package-hash` annotation, so the annotation changes when, and only when, something the output depends on changed.

## See also

- [Packages, `ct.lock` and vendoring](packages.md): where imported packages come from and how they are pinned.
- [Diagnostics and exit codes](diagnostics.md): every code with its meaning.
