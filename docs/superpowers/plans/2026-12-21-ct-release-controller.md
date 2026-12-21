# Obraz pakietu ct i kontroler `CtRelease` — plan wykonania

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Push na `main` w repo aplikacji sam zmienia klaster: CI buduje obraz pakietu (`ct build`), Flux podbija jego tag w `CtRelease`, `ct-controller` renderuje w zamkniętym Jobie i wystawia wynik jako `ExternalArtifact`, który stosuje Kustomization Fluxa.

**Architecture:** Wszystko w repo ct. CLI dostaje `ct build` (odtwarzalny obraz OCI z ct, pakietem, zależnościami i wartościami czasu budowy) oraz `ct contract render` (render wewnątrz obrazu, wynik w kopercie na stdout). Wspólny pakiet `pkg/rendercontract` opisuje kontrakt v1. Nowa binarka `cmd/ct-controller` (controller-runtime) obsługuje CRD `CtRelease`, tworzy Joby, czyta koperty z logów, sprawdza politykę, serwuje paczki tar.gz przez HTTP i aktualizuje `ExternalArtifact` oraz warunki `Rendered`/`Applied`/`Ready`.

**Tech Stack:** Go 1.25, cobra, goja/esbuild (istniejący silnik), `github.com/google/go-containerregistry` (budowa i push obrazu), `sigs.k8s.io/controller-runtime` (wersja zgodna z `k8s.io/* v0.35.3`), obiekty Fluxa przez `unstructured` (bez importu API Fluxa), kind + Flux `v2.10.2` w e2e.

**Spec:** `docs/superpowers/specs/2026-12-21-ct-release-controller-design.md` (czytać razem z planem; numery sekcji poniżej odnoszą się do niego).

## Global Constraints

- Przed każdym commitem z repo root: `test -z "$(gofmt -l .)"`, `go vet ./...`, `go test -race ./...`, `go build -ldflags="-s -w" -o ct ./cmd/ct` (potem `rm ct`). Ten sam zestaw dla `./cmd/ct-controller`.
- Binarka `ct` zostaje statyczna (`CGO_ENABLED=0`), bez zależności od `node`, `tsc`, `kubectl`, `docker`.
- Wyjście deterministyczne: obraz (ten sam pakiet + te same `--set` → ten sam digest), koperta, paczka artefaktu, diagnostyki, status (posortowane).
- Kody diagnostyk to kontrakt: jedyny nowy kod to `render-output-too-large`; każda zmiana kodów idzie do `pkg/diag/diag.go`, testów, `docs/diagnostics.md`, README i opisu commita.
- Każda zmiana CLI aktualizuje `README.md` (CLI reference, przykłady, Source layout).
- Kontrakt v1: argumenty `--contract 1 --release-name <n> --namespace <ns> --values /ct/values/values.yaml [--package-ref <image>]`, katalog `/ct`, koperta `CT-RESULT 1 BEGIN sha256=<hex> bytes=<n>` / linie base64 po 4096 znaków / `CT-RESULT 1 END`, limit payloadu po gzip 4 MiB (4194304 B).
- Kolejność wartości: `values.json|yaml|yml` pakietu < `/ct/build-values.json` < wartości z `CtRelease`.
- CRD: `ct.cloudticon.com/v1alpha1`, `CtRelease`, namespace'owy; kontroler w namespace `ct-system`, obraz `ghcr.io/cloudticon/ct-controller` (publiczny).
- Job: `automountServiceAccountToken: false`, `enableServiceLinks: false`, `runAsNonRoot`, UID/GID 65532, `seccompProfile: RuntimeDefault`, `readOnlyRootFilesystem`, `allowPrivilegeEscalation: false`, `capabilities.drop: [ALL]`, limity `cpu: 1`, `memory: 512Mi`, `ephemeral-storage: 16Mi`, `backoffLimit: 0`, `activeDeadlineSeconds = timeout` (domyślnie 2m, maks. 10m), `ttlSecondsAfterFinished: 300`, NetworkPolicy bez ruchu w obie strony dla `ct.cloudticon.com/render: "true"`.
- Kontroler nie czyta Secretów, nie wykonuje kodu pakietu, nie stosuje manifestów.
- Klaster: tylko kind z osobnym `KUBECONFIG` (`export KUBECONFIG="$(mktemp -d)/kind-ct.yaml"`) i `--context kind-ct-test`. Nigdy domyślny kubeconfig ani krs.
- Tagi `v0.1.0-beta.N` tworzy wyłącznie właściciel. Zadania 12–13 (krs-infra, meetme) ruszają dopiero po jego tagu i zgodzie; w tamtych repo tylko gałęzie, bez merge'a.
- Commity: krótkie zdania w trybie rozkazującym, z trailerami z instrukcji sesji; nie commitować `ct`, `ct-*`, `ct-controller`.

## Review Focus

1. Pakiet bez pliku `values.*` i `CtRelease` bez `spec.values` — render ma przejść (pusty plik wartości, brak `build-values` traktowany jak `{}`). Test w zadaniu 3.
2. Pod Joba nigdy nie startuje (zły tag, brak `ghcr-pull`) albo zostaje wyrzucony — status nie może wisieć w `Unknown`; po `timeout` wpada `ImagePullFailed`/`Timeout` z ponowieniem. Test w zadaniu 9.
3. Spec `CtRelease` zmienia się w trakcie renderu — wynik starego specu nie może zostać opublikowany (porównanie `generation` przy publikacji). Test w zadaniu 9.
4. Usunięcie `CtRelease` — Job, ConfigMapy i `ExternalArtifact` znikają (ownerReferences), paczka znika z magazynu. Test w zadaniu 9 (magazyn) i e2e w zadaniu 11.
5. Dwa `CtRelease` o tej samej nazwie w różnych namespace'ach — ścieżki magazynu i URL-e kluczowane `namespace/name/digest`, bez kolizji. Test w zadaniu 8.

---

### Task 1: Kontrakt renderu v1 (`pkg/rendercontract`) i kod `render-output-too-large`

**Files:**
- Create: `pkg/rendercontract/contract.go`, `pkg/rendercontract/envelope.go`
- Test: `pkg/rendercontract/envelope_test.go`
- Modify: `pkg/diag/diag.go` (nowa stała), `docs/diagnostics.md`

**Interfaces:**
- Produces:
  - `const Version = 1`, `const MaxPayloadBytes = 4 << 20`, `const LineWidth = 4096`
  - `const Root = "/ct"`, `PackageDir = "/ct/package"`, `BuildValuesFile = "/ct/build-values.json"`, `ContractFile = "/ct/contract.json"`, `ValuesMountDir = "/ct/values"`, `ValuesFile = "/ct/values/values.yaml"`, `Binary = "/ct/ct"`
  - `type File struct { Name string `json:"name"`; Content string `json:"content"` }`
  - `type Payload struct { Contract int `json:"contract"`; CT string `json:"ct"`; OK bool `json:"ok"`; Files []File `json:"files"`; Diagnostics diag.List `json:"diagnostics"` }` (pliki posortowane po `Name`; `Diagnostics` nigdy `nil` w JSON — `[]`)
  - `type Args struct { ReleaseName, Namespace, ValuesFile, PackageRef string }` + `func (a Args) Argv() []string` (kolejność: `--contract 1 --release-name … --namespace … --values … [--package-ref …]`)
  - `func Encode(w io.Writer, p Payload) error` — zwraca `*TooLargeError{Bytes int}` gdy gzip > `MaxPayloadBytes`
  - `func Decode(log []byte) (Payload, error)` — szuka ostatniej pary BEGIN/END, ignoruje inne linie; błędy: `ErrNoEnvelope`, `ErrTruncated`, `ErrChecksum`, `*UnsupportedError{Version int}`
  - `diag.CodeRenderOutputTooLarge = "render-output-too-large"`

- [ ] **Step 1: Napisz testy**

`TestEncodeDecodeRoundTrip` (payload z 2 plikami i 1 diagnostyką → identyczny po `Decode`), `TestEncodeDeterministic` (dwa `Encode` tego samego payloadu → te same bajty), `TestEncodeLineWidth` (każda linia base64 ≤ 4096), `TestDecodeIgnoresNoise` (linie przed/po kopercie i stderr przemieszany), `TestDecodeTruncated` (brak `END` → `ErrTruncated`; ucięta ostatnia linia base64 → `ErrTruncated` albo `ErrChecksum`), `TestDecodeChecksum` (zmieniony bajt → `ErrChecksum`), `TestDecodeUnsupported` (`CT-RESULT 2 BEGIN` → `*UnsupportedError{2}`), `TestDecodeNone` (`ErrNoEnvelope`), `TestEncodeTooLarge` (losowe-nieściśliwe 5 MiB z ziarnem → `*TooLargeError`), `TestArgsArgv` (dokładna lista z i bez `PackageRef`).

- [ ] **Step 2: `go test ./pkg/rendercontract/...` — FAIL (brak pakietu)**
- [ ] **Step 3: Zaimplementuj** — gzip z `gzip.NewWriterLevel(…, gzip.BestCompression)` i zerowym nagłówkiem (`Header.ModTime` zero, bez nazwy), `sha256`/`bytes` liczone na JSON przed gzip, base64 `StdEncoding`. Dopisz stałą do bloku „Stable diagnostic codes” i opis w `docs/diagnostics.md`.
- [ ] **Step 4: `go test -race ./pkg/rendercontract/... ./pkg/diag/...` — PASS**
- [ ] **Step 5: Commit** `Add the render contract envelope for package images`

### Task 2: Wydzielenie wspólnego renderu i zbierania pakietu

**Files:**
- Modify: `internal/cli/render.go`, `internal/cli/vendor.go`
- Test: istniejące `internal/cli/render_test.go`, `internal/cli/vendor_test.go` (bez zmian zachowania) + `TestRenderPackageExplicitValues` w `render_test.go`

**Interfaces:**
- Produces:
  - `type packageRender struct { name, namespace, packageRef string; valuesFiles []string; allowSecretData, locked, offline, annotateSource bool }`
  - `func renderPackage(pkgDir string, p packageRender) (map[string][]byte, error)` — dotychczasowe ciało `renderRelease` od sprawdzenia `main.ct` i `lock.CheckVersion` po zwrot plików (z `kustomization.yaml`); adnotacja `ct.cloudticon.com/package` = `p.packageRef`.
  - `renderRelease(r, opts)` woła `renderPackage(r.PackageDir(), …)` z `packageRef: filepath.ToSlash(r.Spec.Package)`, `valuesFiles: r.ValuesFiles()`.
  - `func collectPackage(absDir, dst string, offline bool) error` — to, co dziś robi gałąź `-o` w `runVendor` wewnątrz `replaceDir` (pliki pakietu + `vendor/` + `.ct-vendored`); `runVendor` jej używa.

- [ ] **Step 1: Test** `TestRenderPackageExplicitValues`: pakiet testowy z `values.json` `{"a":1,"b":1}`, dwa dodatkowe pliki `{"b":2}` i `{"c":3}` podane jako `valuesFiles` (ścieżki absolutne poza pakietem) → wyrenderowany ConfigMap ma `a=1,b=2,c=3`.
- [ ] **Step 2: `go test ./internal/cli/ -run 'TestRenderPackageExplicitValues'` — FAIL**
- [ ] **Step 3: Refaktor** bez zmiany zachowania.
- [ ] **Step 4: `go test -race ./internal/cli/...` — PASS (wszystkie istniejące testy render/vendor bez zmian)**
- [ ] **Step 5: Commit** `Share package rendering and collection between commands`

### Task 3: `ct contract render`

**Files:**
- Create: `internal/cli/contract.go`
- Test: `internal/cli/contract_test.go`, golden w `internal/cli/testdata/contract/`
- Modify: `README.md` (CLI reference: sekcja „ct contract render” jako komenda dla obrazów pakietu, z opisem koperty i kodów wyjścia)

**Interfaces:**
- Consumes: `rendercontract.Encode`, `Payload`, `File`, stałe ścieżek; `renderPackage`.
- Produces: komenda `ct contract render --contract 1 --release-name <n> --namespace <ns> --values <file> [--package-ref <ref>] [--root <dir>]` (`--root` domyślnie `rendercontract.Root`, ukryta flaga dla testów). Zawsze `locked: true, offline: true, annotateSource: true, allowSecretData: false`. Pliki wartości: wykryty plik pakietu, potem `<root>/build-values.json` jeśli istnieje, potem `--values` jeśli istnieje (brak pliku = pominięty, nie błąd). Wynik: koperta na stdout; kod wyjścia 0 (`ok`), 1 (diagnostyki, `ok:false`, `Files` puste), 2 (zły argument / nieznany `--contract`, wtedy bez koperty). Wynik za duży → koperta z diagnostyką `render-output-too-large` (message z rozmiarem i limitem) i kod 1. Cache pakietów: przy `offline` nie wolno wymagać `HOME` (ustaw katalog cache na pusty tymczasowy albo pomiń cache — `newPackageCache` błąd ignorowany jak w `renderWithOrigins`).

- [ ] **Step 1: Testy** (budują w `t.TempDir()` układ `/ct`: `collectPackage` pakietu z `testdata`, `build-values.json`, plik wartości):
  - `TestContractRenderOK` — dekodowany payload: `OK`, `CT == version`, pliki zgodne z golden (`kustomization.yaml` + jeden plik na obiekt), adnotacja `ct.cloudticon.com/package` = `--package-ref`.
  - `TestContractRenderValuesOrder` — pakiet `{"image":"a","x":1}`, build `{"image":"b"}`, release `{"x":2}` → obraz `b`, `x=2`.
  - `TestContractRenderNoValues` — pakiet bez `values.*`, brak `build-values.json`, brak `--values` → `OK`.
  - `TestContractRenderDiagnostics` — pakiet z błędem (nieznane pole) → kod 1, `OK:false`, diagnostyka z `File:"main.ct"`, `Line>0`.
  - `TestContractRenderTooLarge` — pakiet generujący ConfigMapę > limit → kod 1, kod `render-output-too-large`.
  - `TestContractRenderUnknownContract` — `--contract 2` → kod 2, stdout pusty.
  - `TestContractRenderDeterministic` — dwa uruchomienia → identyczny stdout.
- [ ] **Step 2: `go test ./internal/cli/ -run TestContractRender` — FAIL**
- [ ] **Step 3: Zaimplementuj** `newContractCmd()` (grupa `contract` z podkomendą `render`), rejestracja w `init()`.
- [ ] **Step 4: `go test -race ./internal/cli/...` — PASS**
- [ ] **Step 5: Commit** `Add ct contract render for package images`

### Task 4: `ct build` — odtwarzalny obraz pakietu

**Files:**
- Create: `pkg/pkgimage/image.go` (budowa warstwy i obrazu), `pkg/pkgimage/push.go`, `internal/cli/build.go`
- Test: `pkg/pkgimage/image_test.go`, `internal/cli/build_test.go`
- Modify: `go.mod`/`go.sum` (`github.com/google/go-containerregistry`), `README.md` (CLI reference `ct build`, przykład kroku GitHub Actions z `docker/login-action` i `--set image=…`), `docs/gitops.md` (krótka sekcja „Obraz pakietu i CtRelease” z odnośnikiem do docs kontrolera z zadania 10)

**Interfaces:**
- Consumes: `collectPackage`, `rendercontract` stałe, `lock.Read`/`lock.CheckVersion`.
- Produces:
  - `type Spec struct { PackageDir string; CTBinary string; BuildValues map[string]interface{}; CTVersion string; Source, Revision string }`
  - `func Build(s Spec) (v1.Image, error)` — jedna warstwa (tar posortowany, mtime 0, uid/gid 65532, katalogi 0755, pliki 0644, `/ct/ct` 0755), config: `Entrypoint ["/ct/ct","contract","render"]`, `User "65532:65532"`, `WorkingDir "/ct"`, platforma `linux/amd64`, `Created` zero, bez historii z datą, etykiety `org.opencontainers.image.source`, `org.opencontainers.image.revision`, `ct.cloudticon.com/contract=1`, `ct.cloudticon.com/version=<CTVersion>`. `/ct/contract.json` = `{"contract":1,"ct":"<CTVersion>"}`, `/ct/build-values.json` = JSON z posortowanymi kluczami (`{}` gdy brak).
  - `func Push(img v1.Image, repo string, tags []string) (digest string, err error)` — `authn.DefaultKeychain`.
  - `func WriteTarball(img v1.Image, ref string, path string) error`
  - komenda `ct build [dir] --image <repo> --tag <t>... [--set k=v]... [--set-string k=v]... [--push] [--output <file.tar>] [--source <url>] [--revision <sha>]`; wymaga `ct.lock` z `ct` == wersja (błąd `ct-version-mismatch` / `lock-mismatch` jak w `lockedPackages`); `CTBinary` = `os.Executable()`; odmowa, gdy `runtime.GOOS/GOARCH != linux/amd64` (komunikat z podpowiedzią). Bez `--push` i bez `--output` — błąd użycia. Na stdout: `<repo>@<digest>` (jedna linia).
  - `--set` parsowane tym samym kodem co `ct template --set` (`engine.LoadValues` z `Set`/`SetString`, bez plików).

- [ ] **Step 1: Testy**
  - `TestBuildReproducible` (pkgimage) — dwa `Build` z tym samym wejściem → ten sam `img.Digest()`; zmiana `BuildValues` → inny digest.
  - `TestBuildLayout` — lista wpisów warstwy: `ct/`, `ct/ct`, `ct/build-values.json`, `ct/contract.json`, `ct/package/main.ct`, `ct/package/ct.lock`, `ct/package/vendor/...`; tryby i uid jak wyżej; config: entrypoint, user, etykiety.
  - `TestBuildCommandOutputTarball` (cli) — `ct build testdata/pkg --image example.test/p --tag t1 --set image=app:1 --output out.tar` → plik istnieje, `build-values.json` = `{"image":"app:1"}`.
  - `TestBuildRequiresLock` — pakiet bez `ct.lock` → kod `lock-mismatch`.
  - `TestBuildVersionMismatch` — `ct.lock` z inną wersją → `ct-version-mismatch`.
  - `TestBuildNeedsDestination` — bez `--push` i `--output` → błąd użycia.
  - `TestBuildPushToRegistry` — `ggcr/pkg/registry` w `httptest` jako rejestr, `--push` → digest na stdout zgodny z `remote.Head`.
- [ ] **Step 2: `go test ./pkg/pkgimage/... ./internal/cli/ -run TestBuild` — FAIL**
- [ ] **Step 3: Zaimplementuj** (`mutate`/`empty.Image`/`tarball.LayerFromOpener` z ggcr; własny writer tar dla determinizmu). Test platformy obejść zmienną pakietową `buildPlatformCheck` nadpisywaną w testach.
- [ ] **Step 4: `go test -race ./...` i build statyczny `CGO_ENABLED=0 go build ./cmd/ct` — PASS**
- [ ] **Step 5: Commit** `Add ct build for reproducible package images`

### Task 5: API `CtRelease` i CRD

**Files:**
- Create: `api/v1alpha1/types.go`, `api/v1alpha1/groupversion.go`, `api/v1alpha1/zz_generated.deepcopy.go`, `deploy/controller/crd.yaml`
- Test: `api/v1alpha1/types_test.go`
- Modify: `go.mod` (`sigs.k8s.io/controller-runtime`)

**Interfaces:**
- Produces (Go, pola jak w spec 4.4):
  - `CtReleaseSpec{ Image string; PullSecretRef *corev1.LocalObjectReference; ReleaseName string; Values *apiextensionsv1.JSON; Timeout *metav1.Duration; Suspend bool }`
  - `CtReleaseStatus{ ObservedGeneration int64; Conditions []metav1.Condition; LastAttemptedImage, LastRenderedImage, CT string; Artifact *ArtifactRef; Diagnostics []Diagnostic }`, `ArtifactRef{ Revision, Digest string }`, `Diagnostic{ Code, File string; Line, Column int; Message string }`
  - stałe: `ConditionRendered="Rendered"`, `ConditionApplied="Applied"`, `ConditionReady="Ready"`; powody `ReasonRendered, ReasonRenderFailed, ReasonImagePullFailed, ReasonContractUnsupported, ReasonOutputInvalid, ReasonPolicyViolation, ReasonTimeout, ReasonApplied, ReasonApplyFailed, ReasonApplyPending, ReasonNoKustomization, ReasonProgressing`
  - `func (r *CtRelease) EffectiveReleaseName() string`, `func (r *CtRelease) EffectiveTimeout() time.Duration` (domyślnie 2m, maks. 10m)
  - CRD: walidacja OpenAPI (`image` wymagane, `minLength: 1`; `timeout` jako duration; subresource `status`; `printerColumns`: Ready, Image, Age); `x-kubernetes-preserve-unknown-fields` dla `values`.
- CRD i deepcopy: wolno `controller-gen` jako narzędzie (`go run sigs.k8s.io/controller-tools/cmd/controller-gen@<pin>`), wynik commitowany; albo ręcznie. Test pilnuje zgodności.

- [ ] **Step 1: Testy** `TestEffectiveDefaults` (pusty `ReleaseName` → `metadata.name`; `Timeout` nil → 2m; 20m → 10m), `TestCRDMatchesTypes` (dekoduje `deploy/controller/crd.yaml`, sprawdza grupę, wersję, `scope: Namespaced`, wymagane `spec.image`, subresource status), `TestDeepCopy` (mutacja kopii nie zmienia oryginału dla `Values` i `Conditions`).
- [ ] **Step 2: FAIL**
- [ ] **Step 3: Zaimplementuj**
- [ ] **Step 4: `go test -race ./api/...` — PASS**
- [ ] **Step 5: Commit** `Add the CtRelease API and CRD`

### Task 6: Job, ConfigMap i NetworkPolicy renderu (czyste funkcje)

**Files:**
- Create: `internal/controller/render_objects.go`
- Test: `internal/controller/render_objects_test.go`

**Interfaces:**
- Consumes: `v1alpha1.CtRelease`, `rendercontract.Args`, stałe ścieżek.
- Produces:
  - `const LabelRender = "ct.cloudticon.com/render"`, `LabelRelease = "ct.cloudticon.com/ctrelease"`, `const NetworkPolicyName = "ct-render-isolation"`
  - `func valuesData(rel *v1alpha1.CtRelease) (string, string, error)` — YAML wartości (klucze posortowane, `{}` gdy brak) i `sha256:<hex>`
  - `func renderConfigMap(rel *v1alpha1.CtRelease, name, data string) *corev1.ConfigMap` (ownerRef do `rel`)
  - `func renderJob(rel *v1alpha1.CtRelease, image, cmName, attempt string) *batchv1.Job` — dokładnie spec 4.7 + Global Constraints; `imagePullSecrets` tylko gdy `PullSecretRef` ustawione; nazwa `<name>-render-<attempt>` przycięta do 63 znaków; etykiety `LabelRender: "true"`, `LabelRelease: <name>`; ownerRef do `rel`; args = `rendercontract.Args{…, PackageRef: image}.Argv()`.
  - `func isolationPolicy(namespace string) *networkingv1.NetworkPolicy` — `podSelector` na `LabelRender: "true"`, `policyTypes: [Ingress, Egress]`, bez reguł.

- [ ] **Step 1: Testy** `TestRenderJobSecurity` (każde pole z Global Constraints sprawdzone osobno), `TestRenderJobArgs`, `TestRenderJobNoPullSecret`, `TestRenderJobNameLength` (nazwa 60 znaków → ≤ 63), `TestValuesDataDeterministic` (te same wartości w innej kolejności kluczy → ten sam hash), `TestValuesDataEmpty` (`{}`), `TestIsolationPolicy`.
- [ ] **Step 2: FAIL** → **Step 3: implementacja** → **Step 4: `go test -race ./internal/controller/...` PASS**
- [ ] **Step 5: Commit** `Build isolated render Jobs for CtRelease`

### Task 7: Odczyt wyniku i polityka

**Files:**
- Create: `internal/controller/result.go`, `internal/controller/policy.go`
- Test: `internal/controller/result_test.go`, `internal/controller/policy_test.go`

**Interfaces:**
- Consumes: `rendercontract.Decode`, `Payload`.
- Produces:
  - `type Outcome struct { Payload rendercontract.Payload; ImageDigest string; Reason, Message string }`
  - `func readOutcome(logs []byte, pod *corev1.Pod) Outcome` — mapowanie: koperta OK + `ok` → `ReasonRendered`; `ok:false` → `ReasonRenderFailed` (message = pierwsza diagnostyka `file:line:col code: message`); `ErrNoEnvelope`/`ErrTruncated`/`ErrChecksum` → `ReasonOutputInvalid`; `*UnsupportedError` → `ReasonContractUnsupported`. `ImageDigest` z `pod.Status.ContainerStatuses[0].ImageID` (część po `@`), pusty gdy brak.
  - `func podWaitingReason(pod *corev1.Pod) (reason string, transient bool)` — `ErrImagePull`/`ImagePullBackOff`/`InvalidImageName` → `ReasonImagePullFailed`.
  - `type ScopeFunc func(gvk schema.GroupVersionKind) (namespaced bool, err error)`
  - `func checkPolicy(files []rendercontract.File, namespace string, scope ScopeFunc) error` — błąd (z listą obiektów, posortowaną) gdy: obiekt z innym `metadata.namespace`, obiekt cluster-scoped, `Secret` z `data`/`stringData`. `kustomization.yaml` pomijany.
  - `func diagnosticsFor(p rendercontract.Payload) []v1alpha1.Diagnostic` — maks. 20, posortowane po (file, line, column, code).

- [ ] **Step 1: Testy** tabelaryczne dla `readOutcome` (5 przypadków), `podWaitingReason` (3), `checkPolicy` (obcy namespace, `ClusterRole`, Secret z danymi, Secret bez danych OK, obiekt bez namespace OK, nieznany GVK → błąd ScopeFunc przechodzi jako naruszenie), `diagnosticsFor` (25 → 20, kolejność).
- [ ] **Step 2: FAIL** → **Step 3: implementacja** → **Step 4: PASS**
- [ ] **Step 5: Commit** `Read render envelopes and check the output policy`

### Task 8: Magazyn artefaktów, serwer HTTP i `ExternalArtifact`

**Files:**
- Create: `internal/controller/store.go`, `internal/controller/artifact.go`
- Test: `internal/controller/store_test.go`, `internal/controller/artifact_test.go`

**Interfaces:**
- Produces:
  - `type Artifact struct { Path, URL, Revision, Digest string; Size int64; LastUpdate metav1.Time }`
  - `type Store struct{…}`; `func NewStore(dir, baseURL string) *Store`; `func (s *Store) Put(namespace, name, revision string, files []rendercontract.File) (Artifact, error)` — deterministyczny `tar.gz` (posortowane, mtime 0, 0644), ścieżka `<namespace>/<name>/<digest-hex>.tar.gz`, `Digest = "sha256:<hex>"` paczki; trzyma bieżący i poprzedni, starsze usuwa; `func (s *Store) Delete(namespace, name)`; `func (s *Store) Handler() http.Handler` (tylko GET/HEAD, tylko istniejące ścieżki, 404 w pozostałych, bez listowania).
  - `func revisionOf(tag, imageDigest, valuesHash string) string` → `"<tag>@<imageDigest>/values@<valuesHash>"`
  - `var ExternalArtifactGVK = schema.GroupVersionKind{Group: "source.toolkit.fluxcd.io", Version: "v1", Kind: "ExternalArtifact"}`, `var KustomizationGVK = {Group: "kustomize.toolkit.fluxcd.io", Version: "v1", Kind: "Kustomization"}`
  - `func desiredExternalArtifact(rel *v1alpha1.CtRelease) *unstructured.Unstructured` (`spec.sourceRef{apiVersion,kind,name,namespace}` → `CtRelease`, ownerRef)
  - `func setArtifactStatus(u *unstructured.Unstructured, a Artifact)` (`status.artifact{url,revision,digest,path,size,lastUpdateTime}`, warunek `Ready=True`, reason `Succeeded`)

- [ ] **Step 1: Testy** `TestStoreDeterministic` (te same pliki → ten sam digest i ścieżka), `TestStoreKeepsTwo` (trzy `Put` → dwa pliki na dysku), `TestStoreNamespaces` (Review Focus 5: `a/x` i `b/x` z różnymi plikami → różne URL-e, oba serwowane), `TestStoreDelete`, `TestHandlerRejects` (POST → 405, `../` → 404, nieistniejący → 404), `TestRevisionOf`, `TestDesiredExternalArtifact`, `TestSetArtifactStatus`.
- [ ] **Step 2: FAIL** → **Step 3: implementacja** → **Step 4: PASS**
- [ ] **Step 5: Commit** `Serve CtRelease artifacts for Flux`

### Task 9: Reconciler `CtRelease`

**Files:**
- Create: `internal/controller/reconciler.go`, `internal/controller/applied.go`, `internal/controller/lastgood.go`
- Test: `internal/controller/reconciler_test.go` (fake klient controller-runtime + fake `LogReader`)

**Interfaces:**
- Consumes: wszystko z zadań 5–8.
- Produces:
  - `type LogReader interface { PodLogs(ctx context.Context, namespace, pod string) ([]byte, error) }` (produkcyjnie: clientset `GetLogs`, limit 8 MiB)
  - `type Reconciler struct { Client client.Client; Logs LogReader; Store *Store; Scope ScopeFunc; Recorder record.EventRecorder; Now func() time.Time }`
  - `func (r *Reconciler) Reconcile(ctx, req) (ctrl.Result, error)`; `func (r *Reconciler) SetupWithManager(mgr) error` (watch `CtRelease`, owned `Job`, Kustomizations przez `unstructured` z mapowaniem po `spec.sourceRef`)
  - `func (r *Reconciler) RestoreLastGood(ctx) error` — przy starcie: dla każdego `CtRelease` z `status.lastRenderedImage` i ConfigMapą `<name>-ct-last-good` uruchamia render ostatniego dobrego stanu przed bieżącym specem.
  - Logika (spec 4.4–4.5): `suspend` → nic; brak NetworkPolicy → utwórz; zmiana `generation` albo błąd przejściowy po odstępie (10s·2^n, maks. 5m) → nowy Job (attempt = `generation` + licznik); Job w toku → `Rendered=Unknown/Progressing`, requeue; pod czeka z błędem pull > 60 s albo `timeout` minął → `ImagePullFailed`/`Timeout` (przejściowe); Job zakończony → `readOutcome` → `checkPolicy` → **jeśli `rel.Generation` nadal równe generacji Joba (adnotacja na Jobie)** `Store.Put` + upsert `ExternalArtifact` + zapis last-good ConfigMap + status; inaczej wynik porzucony; `RenderFailed`/`PolicyViolation`/`ContractUnsupported`/`OutputInvalid` nie są ponawiane bez zmiany specu; po zakończeniu usuń Job i ConfigMapę wartości. `Applied`: znajdź Kustomizations w namespace z `spec.sourceRef.kind=ExternalArtifact,name=<name>`; brak → `NoKustomization`; `status.lastAppliedRevision == artifact.revision` → `Applied=True`; warunek `Ready=False` Kustomization → `ApplyFailed` z jej message; inaczej `ApplyPending`. `Ready=True` ⇔ `Rendered=True` ∧ `Applied=True`. Events przy każdej zmianie powodu. Finalizer `ct.cloudticon.com/artifact` → `Store.Delete` przy usuwaniu.

- [ ] **Step 1: Testy** (tabele, fake klient z rejestracją `CtRelease`, `unstructured` Fluxa):
  - `TestReconcileHappyPath` — nowy `CtRelease` → Job utworzony z oczekiwanymi args; symulacja zakończenia + logi z poprawną kopertą → `ExternalArtifact` ze statusem, `Rendered=True`, `Applied=NoKustomization`, last-good ConfigMap, Job usunięty.
  - `TestReconcileRenderFailed` — koperta `ok:false` → `Rendered=False/RenderFailed`, diagnostyki w statusie, `ExternalArtifact` bez zmian, brak nowego Joba przy kolejnym reconcile.
  - `TestReconcilePolicyViolation` — obiekt w obcym namespace → `PolicyViolation`, brak artefaktu.
  - `TestReconcileImagePull` (Review Focus 2) — pod w `ImagePullBackOff` 61 s → `ImagePullFailed`, requeue z odstępem; Job bez poda po `timeout` → `Timeout`.
  - `TestReconcileStaleGeneration` (Review Focus 3) — spec zmieniony w trakcie Joba → wynik nie publikowany, nowy Job dla nowej generacji.
  - `TestReconcileNoChange` — ten sam spec po sukcesie → brak nowego Joba.
  - `TestReconcileApplied` — Kustomization z `lastAppliedRevision` równym rewizji → `Applied=True`, `Ready=True`; z `Ready=False` → `ApplyFailed`.
  - `TestReconcileSuspend`.
  - `TestReconcileDelete` (Review Focus 4) — usunięcie → finalizer zdjęty, `Store` bez plików.
  - `TestRestoreLastGood` — bieżący spec błędny, last-good istnieje → najpierw Job z `image@digest` i wartościami z last-good, artefakt wraca.
- [ ] **Step 2: FAIL** → **Step 3: implementacja** → **Step 4: `go test -race ./internal/controller/...` PASS**
- [ ] **Step 5: Commit** `Reconcile CtRelease renders into Flux artifacts`

### Task 10: Binarka `ct-controller`, manifesty instalacyjne, wydanie, dokumentacja

**Files:**
- Create: `cmd/ct-controller/main.go`, `deploy/controller/{namespace,rbac,deployment,service,networkpolicy,kustomization}.yaml`, `Dockerfile.controller` (`FROM scratch`, binarka statyczna, user 65532), `docs/ct-controller.md`
- Modify: `.github/workflows/build.yml` (build `./cmd/ct-controller`), `.github/workflows/release.yml` (job `controller-image`: `permissions: packages: write`, `docker/login-action` z `GITHUB_TOKEN`, build + push `ghcr.io/cloudticon/ct-controller:${{ github.ref_name }}` dla `linux/amd64`; job `controller-manifest`: `kustomize`-free złożenie `deploy/controller/*.yaml` w `ct-controller.yaml` z podmienionym tagiem obrazu przez `sed`, upload do wydania), `README.md` (Source layout: `api/`, `cmd/ct-controller`, `internal/controller`, `pkg/rendercontract`, `pkg/pkgimage`, `deploy/controller`; odnośnik do `docs/ct-controller.md`), `docs/README.md` (indeks)
- Test: `cmd/ct-controller/main_test.go` (flagi), `deploy/controller/manifests_test.go` (Go: dekoduje YAML i sprawdza)

**Interfaces:**
- Produces: flagi `--metrics-addr` (domyślnie `:8080`), `--artifact-addr` (`:9090`), `--artifact-dir` (`/data`), `--artifact-base-url` (`http://ct-controller.ct-system.svc.cluster.local:9090`), `--leader-elect` (domyślnie true). Deployment: 1 replika, `emptyDir` na `/data`, ten sam security context co Job (bez limitu sieci), Service z portem 9090, NetworkPolicy wpuszcza na 9090 tylko z namespace `flux-system`. RBAC dokładnie jak spec 4.5 (z `kustomizations` get/list/watch) plus lease w `ct-system` dla leader election.
- `docs/ct-controller.md`: instalacja (Flux), `CtRelease` z przykładem MeetMe, Kustomization z `ExternalArtifact` i kontem `ct-apply` (Role tylko na rodzaje z sekcji 3 spec), warunki i powody statusu (kontrakt API), wycofanie/hotfix (spec 4.11), ograniczenia (emptyDir, `linux/amd64`).

- [ ] **Step 1: Testy** `TestManifestsRBAC` (żadna reguła nie daje `secrets`; dokładny zbiór zasobów i czasowników), `TestManifestsSecurity` (Deployment: runAsNonRoot, readOnlyRootFilesystem, drop ALL), `TestManifestsNetworkPolicy`, `TestFlagsDefaults`.
- [ ] **Step 2: FAIL** → **Step 3: implementacja** → **Step 4: `go test -race ./...`, `CGO_ENABLED=0 go build ./cmd/ct-controller` PASS**
- [ ] **Step 5: Commit** `Add the ct-controller binary, install manifests and release job`

### Task 11: E2E na kind (oba końce + Flux) i sprawdzenie bramki funkcji

**Files:**
- Create: `test/e2e/controller/run.sh`, `test/e2e/controller/testdata/` (pakiet z `ct.lock`, `CtRelease`, Kustomization, Role `ct-apply`), `test/e2e/controller/README.md`
- Modify: `AGENTS.md` (jak uruchomić e2e kontrolera; zasady kubeconfig bez zmian)

**Interfaces:**
- Consumes: wszystko powyżej. Skrypt ręczny, nie w `go test ./...`.

- [ ] **Step 1: Skrypt** — kończy się błędem, jeśli `KUBECONFIG` nie jest ustawiony na plik w katalogu tymczasowym albo `kubectl config current-context` ≠ `kind-ct-test`. Kroki: `kind create cluster --name ct-test --kubeconfig "$KUBECONFIG"` z CNI egzekwującym NetworkPolicy (Calico, manifest przypięty wersją); lokalny rejestr `registry:2` podłączony do kind; `flux install --version=v2.10.2`; build i `kind load` obrazu kontrolera; `kubectl apply -k deploy/controller`; `ct build testdata/pkg --image localhost:5001/e2e-ct --tag t1 --push` (ct zbudowany z `-X …version=` równym `ct` w `testdata/pkg/ct.lock`).
- [ ] **Step 2: Asercje** (każda z czytelnym komunikatem):
  1. `CtRelease` → `Ready=True` w ≤ 120 s; obiekty z pakietu istnieją w namespace.
  2. **Bramka funkcji**: jeśli Kustomization z `ExternalArtifact` nie przechodzi, skrypt wypisuje warunki kustomize-controllera; wtedy dopisz do skryptu patch `--feature-gates=ExternalArtifact=true` i zanotuj wynik w `test/e2e/controller/README.md` oraz w `docs/ct-controller.md` (ta sama informacja trafi do zadania 12).
  3. `CtRelease` z tagiem `t2`, w którym pakiet ma błąd → `RenderFailed` z `main.ct:<line>`, obiekty na klastrze bez zmian (porównanie `resourceVersion`).
  4. Izolacja sieci: silnik ct nie ma API sieci, więc test sprawdza samą NetworkPolicy — `kubectl run` poda z etykietą `ct.cloudticon.com/render=true` w namespace releasu i `wget -T 5` do Service kontrolera oraz do adresu spoza klastra → oba kończą się timeoutem; ten sam pod bez etykiety łączy się z Service.
  5. Restart kontrolera przy błędnym bieżącym specu → artefakt wraca (`Ready` po stronie Kustomization), Review Focus „last good”.
  6. Usunięcie `CtRelease` → brak `ExternalArtifact`, Jobów, ConfigMap.
  7. Migracja (spec 4.13): obiekty najpierw stosowane przez Kustomization z gita (katalog z `ct render`), potem kroki 1–4 przejęcia → `metadata.uid` i `generation` Deploymentu bez zmian, brak restartu podów.
  8. Czas od `kubectl patch` tagu do `Ready=True` wypisany na koniec.
- [ ] **Step 3: Uruchom** z osobnym `KUBECONFIG`; wszystkie asercje zielone; `kind delete cluster --name ct-test --kubeconfig "$KUBECONFIG"`.
- [ ] **Step 4: Commit** `Add an end-to-end test for ct-controller on kind`

**Bramka właściciela:** po zadaniu 11 raport dla właściciela (wyniki e2e, bramka funkcji, czasy) i prośba o tag `v0.1.0-beta.5` (albo kolejny numer). Zadania 12–13 tylko po tagu i jego zgodzie.

### Task 12: krs-infra — instalacja kontrolera i przejęcie MeetMe (gałąź, bez merge'a)

**Files (w `krs2k/krs-infra`, gałąź `claude/ct-controller-meetme`, osobny commit na każdy krok):**
- Create: `infrastructure/controllers/ct-controller.yaml` (manifest z wydania, przypięty tag), `apps/meetme/ct-release.yaml`, `apps/meetme/ct-apply.yaml`
- Modify: `infrastructure/controllers/kustomization.yaml`, `infrastructure/configs/flux-images/images.yaml` (ImageRepository + ImagePolicy `meetme-ct`, filtr `^main-[0-9a-f]{7}-(?P<ts>[0-9]+)$`, `numerical: asc` jak dla innych), `infrastructure/configs/flux-images/receiver.yaml` (`meetme-ct`), `apps/meetme/kustomization.yaml`, ewentualnie `clusters/krs/flux-system/kustomization.yaml` (bramka funkcji z zadania 11)
- Delete (krok 4): `releases/krs/meetme.yaml`, `releases/krs/values-krs-meetme.yaml`, `vendor/github.com/krs2k/meetme`, `rendered/krs/meetme`, ImagePolicy/ImageRepository `meetme` (obraz aplikacji jedzie w pakiecie)

- [ ] **Krok 1 (commit):** kontroler + CRD; `CtRelease meetme` (wartości przepisane z `values-krs-meetme.yaml`, bez `image`), `ct-apply.yaml` (SA, Role na rodzaje z sekcji 3 spec, RoleBinding, Kustomization `meetme-ct` z `suspend: true`, `prune: true`, `wait: true`, `serviceAccountName: ct-apply`, `sourceRef: {kind: ExternalArtifact, name: meetme}`), obrazy `meetme-ct`.
- [ ] **Weryfikacja przed krokiem 2 (właściciel, tylko odczyt na krs):** pobrany artefakt vs `kustomize build apps/meetme` — `dyff between` pokazuje różnice wyłącznie w adnotacjach `ct.cloudticon.com/*`.
- [ ] **Krok 2:** patch w nakładce `apps/meetme`: `kustomize.toolkit.fluxcd.io/prune: disabled` na obiektach z `rendered/krs/meetme`.
- [ ] **Krok 3:** usunięcie `../../rendered/krs/meetme` i `images:` z nakładki; `suspend: false` na `meetme-ct`.
- [ ] **Krok 4:** usunięcie starych plików; `ct-render.yml` bez zmian (pozostałe aplikacje).
- [ ] **Wycofanie** opisane w opisie gałęzi (spec 4.11).
- [ ] Wypchnij gałąź; **nie merguj**. Właściciel scala kroki po kolei.

### Task 13: meetme — obraz pakietu w CI (gałąź, bez merge'a)

**Files (w `krs2k/meetme`, gałąź `claude/ct-package-image`):**
- Modify: `ct.lock` (`ct lock` nowym ct → `"ct": "v0.1.0-beta.5"`), `.github/workflows/ci.yml` (job `image`: `permissions: packages: write` już jest; po pushu obrazu aplikacji kroki: instalacja ct w wersji z `ct.lock` z weryfikacją sha256, `ct build . --image ghcr.io/krs2k/meetme-ct --tag ${{ steps.tag.outputs.tag }} --set image=ghcr.io/krs2k/meetme:${{ steps.tag.outputs.tag }} --source https://github.com/krs2k/meetme --revision ${{ github.sha }} --push`), `docs/ct-package.md` (krótko: jak powstaje obraz pakietu)

- [ ] **Step 1:** lokalnie `ct build . --image example.test/meetme-ct --tag t --set image=x --output /tmp/…/m.tar` przechodzi; `ct check` przechodzi.
- [ ] **Step 2:** commit, wypchnij gałąź; **nie merguj**. Kolejność scalania: krs-infra krok 1 → meetme → krs-infra kroki 2–4.
- [ ] **Step 3 (po scaleniu przez właściciela):** zmierz czas od pushu na `main` meetme do `Ready=True` na `CtRelease meetme` (tylko odczyt: `kubectl get ctrelease -n meetme` z kontekstem krs wykonuje właściciel albo narzędzie tylko do odczytu) i dopisz do `docs/ct-controller.md`.
