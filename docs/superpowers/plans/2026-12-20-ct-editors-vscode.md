> **Note:** the repository was created as `cloudticon/editors`; this plan continues there as `docs/plans/2026-12-20-vscode-extension.md`.

# ct-editors: VS Code extension on TypeScript 7 Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A new repository `cloudticon/ct-editors` whose first editor is VS Code: `.ct` files get colors, IntelliSense, type errors and go-to-definition through the native TypeScript 7.1 language service, with `ct content-mapper` (companion plan `2026-12-20-ct-content-mapper.md`) doing all ct-specific work.

**Architecture:** The extension is thin. It declares the `ct` language (grammar reused from `cloudticon/ct-vscode`), depends on the official TypeScript 7 extension (`TypeScriptTeam.native-preview`), finds the user's `ct`, checks it with `ct content-mapper --probe`, and calls `registerContentMappers(context.extension.id, [{ extensions: [".ct"], inferredProjectContribution: { options: {}, manifest: { name: "ct", version, exec: [ctPath, "content-mapper"], dynamicConfig: true } } }])`. No tsserver plugin, no language switching, no `ct types` runs, no tsconfig.json in user repositories.

**Tech Stack:** TypeScript, VS Code extension API, `TypeScriptTeam.native-preview` (TypeScript 7.1 extension API: `registerContentMappers`), esbuild for bundling, vitest, `@vscode/vsce`.

**Spec:** Decisions of the session of 2026-12-20 (below) and the content mapper plan's "Verified behaviour".

## Global Constraints

- Requires ct with `ct content-mapper --probe` printing `content-mapper 1`.
- Requires TypeScript 7.1 (content mappers are a 7.1 feature) through `TypeScriptTeam.native-preview`.
- The extension never runs `ct` outside a trusted workspace.
- Published under the existing Marketplace ID `cloudticon.cloudticon-ct` (it has no users yet). `cloudticon/ct-vscode` is archived after the first release.
- Every user-facing message names the fix (install link, update link, setting name).

## Decisions

1. **VS Code only for now**; the repository layout (`vscode/`, `e2e/`) leaves room for Neovim/Zed later.
2. **Build new, don't patch** the tsserver-plugin extension.
3. **TypeScript comes from `extensionDependencies: ["TypeScriptTeam.native-preview"]`**, not bundled.
4. **ct is the user's installed binary** (`ct.path` setting, else `PATH`). Missing ct → warning with the install link; ct without content-mapper → warning with the update link.
5. **Packages missing from the cache are fetched by the mapper in the background** (the user sees a "downloading" diagnostic). A failure shows the error at the import and is retried automatically.
6. **Untrusted workspace:** `capabilities.untrustedWorkspaces.supported = "limited"`. Colors work; the extension shows one info message explaining that IntelliSense needs trust (content mappers only run in trusted workspaces).
7. **Several ct projects in one folder** work from day one (handled by the mapper, see its Decision 4).
8. **TypeScript 7 is opt-in in VS Code** (`js/ts.experimental.useTsgo`). When a workspace has `.ct` files and TS 7 is off, the extension offers to turn it on for the workspace (one-click prompt, "Enable TypeScript 7" / "Not now"). The spike (Task 1) confirms that the setting works at workspace level; if it only works at user level, the prompt sets it there and says so.
9. **Marketplace only, no Open VSX for now.** Checked 2026-12-20: `TypeScriptTeam.native-preview` is not on Open VSX (only unofficial copies such as `Nsttt.native-preview` 0.2026.3 and `kriya.tsgo`), so the dependency cannot be met there. Full support (IntelliSense, type errors) is in VS Code from the Marketplace. Cursor/VSCodium users who install the `.vsix` get colors only. Revisit when the official extension appears on Open VSX.

## Review Focus

- **TypeScript 7 not enabled**: the user expects a clear message with one-click enabling, not silent plain-text `.ct` files. Covered by `showsEnableTs7Prompt` (Task 2).
- **`ct` on PATH but too old**: the user expects an update hint, not a broken server. Covered by `warnsOnOldCt` (Task 2).
- **Untrusted folder**: colors work, one info message, `ct` is never run. Covered by `doesNotRunCtWhenUntrusted` (Task 2).
- **`js/ts.contentMappers.enabled: false`**: the user expects to be told why IntelliSense is off. Covered by `explainsDisabledContentMappers` (Task 2).
- **Fresh clone with uncached packages**: IntelliSense appears after the download without reload. Covered by e2e `missing-package` (Task 3).

---

### Task 1: Spike in real VS Code (manual, gates the rest)

The prototype used a hand-written LSP client. These points must be confirmed in VS Code with `TypeScriptTeam.native-preview` before Task 2:

- [ ] `registerContentMappers` from a scratch extension makes VS Code send `.ct` documents with language `ct` (not switched to `typescript`) to the TS 7 server, and our grammar stays active.
- [ ] VS Code forwards `workspace/didChangeWatchedFiles` for the mapper's stamp file (a path outside the workspace, under the OS temp dir), so background downloads refresh without a reload.
- [ ] The content mapper permission prompt: record its exact text and when it appears.
- [ ] Whether `js/ts.experimental.useTsgo` can be set at workspace level (Decision 8).
- [ ] The `engines.vscode` minimum required by `TypeScriptTeam.native-preview`.

Record results in `docs/spike-2026-12.md` in ct-editors.

### Task 2: Extension

**Files (repo `cloudticon/ct-editors`):**
- Create: `vscode/package.json`, `vscode/src/extension.ts`, `vscode/src/ct.ts`, `vscode/src/ct.test.ts`, `vscode/src/activate.test.ts`, `vscode/syntaxes/ct.tmLanguage.json` and `vscode/language-configuration.json` and `vscode/media/*` (copied from ct-vscode), `vscode/build.mjs`, `.github/workflows/ci.yml`

**Interfaces:**
- Produces: `findCt(setting: string | undefined): Promise<string | undefined>`; `probeCt(path: string): Promise<"ok" | "too-old" | "missing">` (runs `ct content-mapper --probe`, expects `content-mapper 1`); `buildContribution(ctPath: string, ctVersion: string): ContentMapperContribution`.

- [ ] **Step 1:** Write vitest tests with the `vscode` module mocked: `buildsContribution` (exact object from Architecture), `warnsOnOldCt`, `warnsWhenCtMissing`, `doesNotRunCtWhenUntrusted`, `explainsDisabledContentMappers`, `showsEnableTs7Prompt` (Decision 8: prompt shown once per workspace when `.ct` files exist and TS 7 is off; "Enable" writes `js/ts.experimental.useTsgo: true` at workspace scope).
- [ ] **Step 2:** Run `npm test`, see FAIL. Implement. Run, see PASS.
- [ ] **Step 3:** `package.json`: `contributes.languages` (`id: "ct"`, `.ct`, icon), `grammars`, `configuration` (`ct.path`), `extensionDependencies`, `capabilities.untrustedWorkspaces`. No `typescriptServerPlugins`.
- [ ] **Step 4:** Commit `Add VS Code extension for ct on TypeScript 7`.

### Task 3: End-to-end check against real TypeScript and ct

**Files:** `e2e/lsp-client.mjs`, `e2e/run.mjs`, `e2e/fixtures/{single,multi,dev,missing-package,locked}/…`, CI job.

- [ ] **Step 1:** Port the session prototype's LSP client: it starts `tsc --lsp --stdio` from `typescript@7.1.x` with `initializationOptions.runExternalCode: true`, sends `custom/setContentMapperContributions` with `exec: [<ct built from cloudticon/ct>, "content-mapper"]`, opens fixtures, and asserts diagnostics, hover on `Values`, completion after `Values.`, and definition into the package.
- [ ] **Step 2:** Fixtures and expectations: `single` (no errors except one deliberate `port: "80"`), `multi` (two projects, different `Values`), `dev` (`dev()` only in `dev.ct`), `missing-package` (diagnostic 99001, then resolved after the stamp change, using a local git fixture repo as the package), `locked` (definition lands in the commit directory).
- [ ] **Step 3:** CI builds ct from `cloudticon/ct` at a pinned ref and runs `node e2e/run.mjs`. Commit `Add end-to-end editor check`.

### Task 4: Release and handover

- [ ] Release workflow (tag `v*`): `vsce package`, publish to Marketplace as `cloudticon.cloudticon-ct` (not Open VSX, Decision 9); attach the `.vsix` to the GitHub release.
- [ ] README: requirements (VS Code, TypeScript 7.1 extension, ct ≥ the release with content-mapper, workspace trust), troubleshooting (each warning from Task 2).
- [ ] After the first release, archive `cloudticon/ct-vscode` with a README pointer to ct-editors.
