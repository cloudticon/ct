# RFC: automatyczne dostarczanie pakietów ct z repo aplikacji do repo GitOps

- **Status:** propozycja do dyskusji (synteza siedmiu propozycji i dwóch krytyk)
- **Zakres:** ct CLI (`pkg/release`, `pkg/lock`, `internal/cli`), GitHub Actions w repo GitOps, Flux image automation, `krs2k/krs-infra` jako pierwszy użytkownik
- **Powiązane:** [gitops-delivery.md](gitops-delivery.md) (pytania otwarte 2 i 4), ocena person na gałęzi `claude/gitops-delivery-evaluation` (`docs/rfc/gitops-delivery-evaluation.md`)

Stan na 2026-12-20. Fakty o kodzie ct są sprawdzone w repo. Fakty o Fluksie i GitHubie są oznaczone: **[sprawdzone]** (dokumentacja przeczytana w tej sesji), **[z pamięci]** (wysoka pewność, niesprawdzone teraz), **[niepewne]** (do testu przed wdrożeniem). Pełna lista: sekcja 8.

## 1. Streszczenie

Rekomendacja: **model pull, cały po stronie repo GitOps, wyzwalany tagiem obrazu, który Flux już podbija.**

- Plik Release w repo GitOps dostaje pole `spec.source` (repo, gałąź, ścieżka, `revision`). W `revision` stoi ten sam marker `$imagepolicy` co przy tagu obrazu w nakładce. Osobna dla każdej aplikacji `ImageUpdateAutomation` zapisuje w jednym commicie nowy tag obrazu i nową rewizję pakietu i wypycha go na gałąź `flux/<klaster>/<release>` istniejącym poświadczeniem zapisu Fluxa.
- Ten push budzi workflow w repo GitOps. Nowa komenda `ct release sync` wyciąga SHA z tagu, **sprawdza, że commit leży na śledzonej gałęzi repo aplikacji i jest nowszy od zvendorowanego**, pobiera pakiet kluczem wdrożeniowym tylko do odczytu, robi vendor z zapisanym pochodzeniem i renderuje. Drugi job, który nie wykonuje kodu pakietu, wypycha wynik na gałąź `ct/<klaster>/<release>` kluczem wdrożeniowym z prawem zapisu do repo GitOps i otwiera PR.
- Niezależne sprawdzenie (`ct-verify`) rusza na tym pushu. Dla stagingu PR scala się sam, gdy zakres zmian jest dozwolony, a raport ryzyka pusty. Produkcja i zmiany z flagami ryzyka (RBAC, obiekty cluster-scoped, hostPath…) czekają na CODEOWNERS.
- **Zero sekretów i zero nowych plików w repo aplikacji, zero GitHub App, zero nowych sekretów w klastrze, zero nowego PAT do ghcr.** Nowe sekrety to N kluczy wdrożeniowych tylko do odczytu (po jednym na repo aplikacji) i jeden klucz zapisu do repo GitOps. Wszystkie leżą w środowiskach (environments) Actions repo GitOps, dostępnych tylko z `main`.
- Obraz i manifesty z tego samego commita docierają na klaster **w jednym commicie**. Staging: typowo 3–5 min od opublikowania obrazu. Ciche niedotarcie zamienia się w czerwony job: strażnik dryfu co 15 min i nowy kod `release-out-of-sync` w `ct render --locked`.
- `ct.lock` pakietu przestaje wymagać dokładnej wersji ct. Wersja jest minimalna w obrębie linii `v0.1.0-beta.*`, a dokładny ct przypina tylko repo GitOps (`.ct-version` + suma kontrolna).

Pomysł „infra wywołuje pakiet z własnymi Values” jest już zrealizowany: każdy Release renderuje się we własnym runtime Goja z kopią Values (`engine.Render` → `injectGlobals`, `pkg/engine/runtime.go`), więc pakiety zostają bez zmian. Brakowało tylko transportu i pinu źródła po stronie GitOps.

Największe dziury: zmiana samego `main.ct` bez nowego obrazu nie ma szybkiego wyzwalacza (strażnik ją wykrywa, ale z opóźnieniem); deweloper aplikacji nie widzi wyniku w swoim repo; podbicie obrazu aplikacji ct trwa o ok. 2 min dłużej niż dziś i zależy od zdrowia syncu tej aplikacji; kilka zachowań GitHuba (wymagane checki przy PR-ach od `GITHUB_TOKEN`) trzeba sprawdzić testem.

## 2. Rekomendowane rozwiązanie

### 2.1 Obraz całości

```
repo aplikacji (pagi-mobile/api)        klaster krs (Flux)                  repo GitOps (krs2k/krs-infra)
────────────────────────────────        ──────────────────                  ─────────────────────────────
merge do main
CI buduje obraz (jak dziś)
  ghcr.io/pagi-mobile/api:main-<sha>-<ts>
                     ─────────────►  ImageRepository (skan 1m)
                                     ImagePolicy pagi-api
                                     ImageUpdateAutomation ct-krs-pagi ──push──► flux/krs/pagi
                                       (newTag + spec.source.revision           │ (ct-trigger.yml, bez sekretów)
                                        w jednym commicie)                      ▼
                     ◄──── odczyt kluczem deploy (read-only) ─────────  ct-sync.yml (workflow_run, kod z main)
                                                                         job sync:    ct release sync + render
                                                                         job propose: push ct/krs/pagi, PR,
                                                                                      auto-merge (staging)
                                                                        ct-verify.yml (push na ct/**)
                                                                        merge → main
                                     Receiver ◄──── webhook push ───────
                                     Kustomization apps/pagi: apply (obraz + manifesty razem)
```

### 2.2 Przepływ krok po kroku (staging, aplikacja pagi)

1. **Merge w repo aplikacji.** Deweloper scala PR do `main` w `pagi-mobile/api` (zmiana `main.ct`, kodu albo obu). Istniejące CI aplikacji buduje obraz `ghcr.io/pagi-mobile/api:main-<sha7>-<ts>`. W repo aplikacji nic się nie zmienia, `ct check` w CI aplikacji łapie błędy pakietu przed merge'em.
2. **Flux widzi tag.** `ImageRepository` wykrywa tag przy interwale (zalecane `1m`). `ImagePolicy pagi-api` zmienia wynik. Zmiana ImagePolicy uruchamia ImageUpdateAutomation od razu, poza interwałem **[sprawdzone]**.
3. **Jeden commit z obrazem i rewizją.** `ImageUpdateAutomation ct-krs-pagi` (osobna na aplikację, `policySelector` na etykietę aplikacji) przepisuje w jednym commicie `newTag` w `apps/pagi/kustomization.yaml` i `spec.source.revision` w `releases/krs/pagi.yaml` (ten sam marker) i wypycha `main + commit` na `flux/krs/pagi`. Istniejąca gałąź push jest nadpisywana stanem z checkout i zmianą **[sprawdzone]**. Push idzie dzisiejszym kluczem zapisu Fluxa, nie przez `GITHUB_TOKEN`, więc uruchamia workflowy `on: push` **[z pamięci]**.
4. **Wyzwalacz bez sekretów.** `ct-trigger.yml` (`on: push: branches: ['flux/**']`, `permissions: {}`) kończy się od razu. Istnieje tylko po to, żeby `ct-sync.yml` ruszył przez `workflow_run`. `workflow_run` wykonuje definicję workflow z gałęzi domyślnej, więc sekrety widzi wyłącznie kod z `main`, nigdy definicja z wypchniętej gałęzi **[z pamięci]**. Kosztuje to ok. 15–30 s.
5. **Job `sync`** (environment `ct-sync`, sekrety: tylko klucz odczytu tego jednego repo aplikacji; `GITHUB_TOKEN`: `contents: read`):
   1. checkout `main` krs-infra, `setup-ct` w wersji z `.ct-version` (z sumą kontrolną);
   2. z gałęzi `flux/krs/pagi` bierze **tylko dane**: `git checkout origin/flux/krs/pagi -- releases/krs/pagi.yaml apps/pagi/kustomization.yaml`. Resztę zawartości tej gałęzi ignoruje;
   3. `actions/checkout` repo `pagi-mobile/api` (gałąź z `spec.source.branch`, `fetch-depth: 500`, `ssh-key` z sekretu) do `src/`;
   4. `ct release sync releases/krs/pagi.yaml --from src --summary pr.md --error-format github`. ct:
      - wyciąga SHA z `revision` (wzorzec domyślny: pierwszy ciąg 7–40 znaków hex między myślnikami, nadpisywany przez `spec.source.revisionPattern`), rozwiązuje skrót w `src` i odmawia przy niejednoznaczności;
      - sprawdza `git merge-base --is-ancestor <sha> origin/<branch>`: commit musi leżeć na śledzonej gałęzi. Tag z obrazu zbudowanego z niescalonej gałęzi zostaje odrzucony (`source-revision-rejected`). Taki obraz nie trafi więc też na klaster, bo obraz i rewizja jadą razem. To poprawa względem dzisiejszej automatyzacji obrazów;
      - sprawdza monotoniczność: nowy commit musi być potomkiem commita z `.ct-vendored`. Starszy oznacza odmowę, chyba że podano `--allow-rollback`;
      - robi `git archive <sha> <path>` do katalogu tymczasowego i z niego to, co dziś `ct vendor -o` (pliki czytane przez render, pliki wartości, `ct.lock`, zależności z cache przez https). Zapisuje do `spec.package` z pochodzeniem w `.ct-vendored`;
      - renderuje ten jeden Release (`runRender` dla pliku nie przycina katalogów innych releasów, sprawdzone w `internal/cli/render.go`) i pisze `pr.md`: zakres commitów źródła (link compare), zmienione obiekty, raport ryzyka (`--changes-report`).
   5. Gdy `git status --porcelain` jest pusty, job kończy się jako no-op. W przeciwnym razie zapisuje patch (`git diff --binary`), `pr.md` i `risk.json` jako artefakt.
6. **Job `propose`** (environment `ct-propose`, sekret: klucz zapisu `CT_BOT_KEY` do krs-infra; `GITHUB_TOKEN`: `contents: write`, `pull-requests: write`; **ct nie wykonuje tu kodu pakietu**):
   1. nakłada patch na świeży `main`;
   2. `ct release verify releases/krs/pagi.yaml --base origin/main --scope-only` (czysta logika diffu, bez renderu): zmienione mogą być wyłącznie `vendor/<spec.package>/**`, `rendered/krs/pagi/**`, linia `spec.source.revision` w pliku Release i linie `newTag`/`newName` w nakładce z `ct-delivery.yaml`. Każda inna ścieżka przerywa run (`sync-scope`);
   3. commit („ct: krs/pagi ← pagi-mobile/api@<sha7>”), `git push --force-with-lease` na `ct/krs/pagi` kluczem `CT_BOT_KEY`;
   4. `gh pr create|edit --head ct/krs/pagi --body-file pr.md` (jeden PR na release). Jeśli release ma w `ct-delivery.yaml` `merge: auto`, a `risk.json` jest pusty: `gh pr merge --auto --squash`. Przy flagach ryzyka job dodaje etykiety `risk:*` i nie włącza auto-merge.
7. **Niezależna weryfikacja.** Push kluczem wdrożeniowym na `ct/**` uruchamia `ct-verify.yml` (`on: push: branches: ['ct/**']`). Wymagany check `ct-verify` uruchamia `ct render releases/ -o rendered/ --locked --offline`, sprawdza czysty `git status --porcelain rendered/` i `ct release verify --base origin/main` dla releasu z nazwy gałęzi (zakres, zgodność `.ct-vendored` ze `spec.source.revision`). Check przypina się do SHA głowy gałęzi, więc spełnia wymagany check PR-a niezależnie od tego, że PR otworzył `GITHUB_TOKEN` **[niepewne, test]**.
8. **Merge.** Auto-merge scala PR po zielonym `ct-verify`. Squash daje jeden commit na `main` z obrazem, rewizją, vendorem i rendered. Webhook push z krs-infra do istniejącego Receivera, potem reconcile GitRepository i `Kustomization apps/pagi` (nakładka nad `rendered/krs/pagi` z `InfisicalStaticSecret` i `images:`), apply z `wait: true`.
9. **Po każdym pushu na `main`** `ct-sync.yml` (`on: push: branches: [main]`) przebudowuje otwarte gałęzie `ct/**` od nowego `main`. PR pakietu nie zostaje więc z nieaktualnym `rendered/`, gdy w międzyczasie wejdzie PR z wartościami tej samej aplikacji.
10. **Strażnik dryfu.** `ct-drift.yml` (`schedule: '*/15 * * * *'`, best-effort) uruchamia `ct release status releases/ --fail-on-drift=30m`. Dryfem jest: czubek `spec.source.branch` wyprzedza `revision` dłużej niż 30 min (zmiana pakietu bez obrazu, padnięty build obrazu), `revision` różni się od `.ct-vendored`, gałąź `flux/**` bez otwartego PR-a, PR `ct/**` otwarty dłużej niż N minut. Wynik: czerwony job (`source-drift`) i Alert na Slacku. Z poziomu Actions ten sam workflow można odpalić ręcznie z `to: tip` (sync do czubka gałęzi, gdy zmiana pakietu nie wymaga obrazu).

Produkcja: osobna ImagePolicy (np. semver po tagach `v*`), osobna automatyzacja na `flux/krs-prod/pagi`, `merge: review` w `ct-delivery.yaml`, CODEOWNERS na `rendered/krs-prod/**`, `vendor/**` i `releases/krs-prod/**`. Diff pakietu i wyniku jest przeglądany przed wdrożeniem.

Rollback: `git revert` merge'a w krs-infra (cofa razem obraz, rewizję, vendor i rendered) **plus** `flux suspend image update ct-krs-pagi`, bo inaczej automatyzacja zaproponuje najnowszy tag ponownie. To ten sam model co dziś przy obrazach. Pilna poprawka: lokalnie `ct release sync … --from ../api && ct render …`, a potem zwykły PR.

### 2.3 Obiekty i pliki

**Release** (`releases/krs/pagi.yaml`, nowe pole `spec.source`, render go nie pobiera):

```yaml
apiVersion: ct.cloudticon.com/v1alpha1
kind: Release
metadata:
  name: pagi
  namespace: pagi
spec:
  package: ../../vendor/github.com/pagi-mobile/api   # katalog należący do ct release sync
  values: [values-krs-pagi.yaml]
  source:
    repo: https://github.com/pagi-mobile/api
    branch: main
    path: .
    revision: main-b11fdf9-1797760381 # {"$imagepolicy": "flux-system:pagi-api:tag"}
    # revisionPattern: '-(?P<sha>[0-9a-f]{7,40})-'   # gdy tagi mają inny kształt
```

**`.ct-vendored`** (dziś tylko nagłówek, `internal/cli/vendor.go`). Po zmianie deterministyczny, posortowany:

```yaml
# Generated by ct vendor. Do not edit.
source:
  repo: https://github.com/pagi-mobile/api
  path: .
  commit: b11fdf9c0d0e6e3d4c...   # pełny SHA
  revision: main-b11fdf9-1797760381
  packageHash: sha256:…
```

**`ct-delivery.yaml`** (korzeń repo GitOps, nowy plik czytany przez `ct release sync|verify|status`):

```yaml
apiVersion: ct.cloudticon.com/v1alpha1
kind: Delivery
releases:
  krs/pagi:      { overlay: apps/pagi/kustomization.yaml, merge: auto,   sourceKey: CT_SRC_PAGI_MOBILE_API }
  krs/quokka:    { overlay: apps/quokka/kustomization.yaml, merge: auto, sourceKey: CT_SRC_QUOKKA_PM_QUOKKA }
  krs/meetme:    { overlay: apps/meetme/kustomization.yaml, merge: auto, sourceKey: CT_SRC_KRS2K_MEETME }
  krs-prod/pagi: { overlay: apps-prod/pagi/kustomization.yaml, merge: review, sourceKey: CT_SRC_PAGI_MOBILE_API }
```

Nazwa releasu `krs/pagi` wyznacza `releases/krs/pagi.yaml`, `rendered/krs/pagi`, gałęzie `flux/krs/pagi` i `ct/krs/pagi` oraz grupę concurrency.

**Flux** (generuje `ct release add`, potem zwykły plik w repo):

```yaml
apiVersion: image.toolkit.fluxcd.io/v1beta2
kind: ImagePolicy
metadata:
  name: pagi-api
  namespace: flux-system
  labels: { ct.cloudticon.com/release: krs-pagi }
spec:
  imageRepositoryRef: { name: pagi-api }
  filterTags: { pattern: '^main-[a-f0-9]+-(?P<ts>[0-9]+)$', extract: '$ts' }
  policy: { numerical: { order: asc } }
---
apiVersion: image.toolkit.fluxcd.io/v1beta2
kind: ImageUpdateAutomation
metadata: { name: ct-krs-pagi, namespace: flux-system }
spec:
  interval: 10m
  sourceRef: { kind: GitRepository, name: flux-system }
  policySelector:
    matchLabels: { ct.cloudticon.com/release: krs-pagi }
  git:
    checkout: { ref: { branch: main } }
    commit:
      author: { name: fluxcdbot, email: fluxcdbot@users.noreply.github.com }
      messageTemplate: 'flux: krs/pagi {{range .Changed.Changes}}{{.NewValue}} {{end}}'
    push: { branch: flux/krs/pagi }
  update: { path: ./, strategy: Setters }   # obejmuje apps/ i releases/
```

Istniejąca automatyzacja dla obrazów spoza ct (`update.path: ./apps`, push na `main`) dostaje `policySelector` z `matchExpressions: [{key: ct.cloudticon.com/release, operator: DoesNotExist}]`, żeby nie przejęła polityk aplikacji ct **[niepewne: czy markery niewybranych polityk zostają nietknięte; dokumentacja tego nie mówi]**. Wersje API (`v1beta2` albo `v1`) dobrać do wersji Fluxa na krs.

**Workflowy w repo GitOps** (generuje `ct init --gitops`; skrót):

```yaml
# .github/workflows/ct-trigger.yml
name: ct-trigger
on: { push: { branches: ['flux/**'] } }
permissions: {}
jobs: { noop: { runs-on: ubuntu-latest, steps: [ { run: 'echo "$GITHUB_REF_NAME"' } ] } }
```

```yaml
# .github/workflows/ct-sync.yml
name: ct-sync
on:
  workflow_run: { workflows: [ct-trigger], types: [completed] }
  workflow_dispatch:
    inputs:
      release: { required: true, description: 'np. krs/pagi' }
      to: { default: image, description: 'image | tip' }
  push: { branches: [main] }              # przebudowa otwartych ct/**
permissions: { contents: read }
jobs:
  plan:          # ustala listę releasów: z head_branch (flux/<release>), z inputu albo z otwartych ct/**
    runs-on: ubuntu-latest
    outputs: { releases: '${{ steps.p.outputs.releases }}' }
    steps:
      - uses: actions/checkout@<sha>
      - id: p
        run: ct-plan   # skrypt z ct init --gitops; nazwy walidowane względem ct-delivery.yaml
  sync:
    needs: plan
    strategy: { matrix: { release: '${{ fromJSON(needs.plan.outputs.releases) }}' }, fail-fast: false }
    concurrency: { group: 'ct-sync-${{ matrix.release }}', cancel-in-progress: false }
    environment: ct-sync                  # branch policy: tylko main
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@<sha>
      - uses: cloudticon/setup-ct@<sha>   # wersja z .ct-version, suma sha256
      - run: ct release checkout-source ${{ matrix.release }} --emit-github-output   # repo, branch, sourceKey z Release/ct-delivery
        id: src
      - uses: actions/checkout@<sha>
        with: { repository: '${{ steps.src.outputs.repo }}', ref: '${{ steps.src.outputs.branch }}',
                path: src, fetch-depth: 500, ssh-key: '${{ secrets[steps.src.outputs.key] }}', persist-credentials: false }
      - run: ct release sync ${{ matrix.release }} --from src --flux-branch origin/flux/${{ matrix.release }} --summary out/pr.md --changes-report out/risk.json --error-format github
      - run: git diff --binary > out/change.patch
      - uses: actions/upload-artifact@<sha>
        with: { name: 'ct-${{ strategy.job-index }}', path: out/ }
  propose:
    needs: [plan, sync]
    strategy: { matrix: { release: '${{ fromJSON(needs.plan.outputs.releases) }}' } }
    environment: ct-propose               # branch policy: tylko main; sekret CT_BOT_KEY
    permissions: { contents: write, pull-requests: write }
    runs-on: ubuntu-latest
    steps: [ checkout main, setup-ct, download artifact, 'git apply', 'ct release verify --scope-only',
             'push ct/<release> kluczem CT_BOT_KEY', 'gh pr create|edit', 'gh pr merge --auto --squash (merge: auto i pusty risk.json)' ]
```

```yaml
# .github/workflows/ct-verify.yml — jedyny wymagany check na main
name: ct-verify
on:
  push: { branches: ['ct/**'] }
  pull_request: {}
permissions: { contents: read }
jobs:
  ct-verify:
    if: github.event_name == 'push' || !startsWith(github.head_ref, 'ct/')
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@<sha>
        with: { fetch-depth: 0 }
      - uses: cloudticon/setup-ct@<sha>
      - run: ct render releases/ -o rendered/ --locked --offline --error-format github
      - run: test -z "$(git status --porcelain rendered/)"
      - run: ct release verify --changed-since origin/main --error-format github   # zakres + .ct-vendored vs revision
```

```yaml
# .github/workflows/ct-drift.yml
on: { schedule: [ { cron: '*/15 * * * *' } ], workflow_dispatch: {} }
# job w environment ct-sync: ct release status releases/ --fail-on-drift=30m (git ls-remote kluczami odczytu)
```

Pozycje `ct-plan` i `checkout-source` to szczegół implementacji; ważne jest, że lista releasów i nazwy sekretów pochodzą z `ct-delivery.yaml` na `main`, a nie z danych gałęzi `flux/**`.

**Ustawienia repo GitOps:**

- Ruleset na `main`: PR obowiązkowy, wymagany check `ct-verify`, zakaz force-push, tylko squash, **0 wymaganych zatwierdzeń + „Require review from Code Owners”**. Bez bypassu dla kluczy wdrożeniowych.
- Ruleset na `flux/**`: tworzenie i aktualizacja tylko dla klucza Fluxa (aktor bypass). Ruleset na `ct/**`: tylko dla klucza `CT_BOT_KEY`. Deploy keys mogą być aktorami bypass w rulesetach od kwietnia 2024 (changelog GitHuba) **[sprawdzone częściowo]**.
- CODEOWNERS: `/.github/**`, `/ct-delivery.yaml`, `/releases/krs-prod/**`, `/rendered/krs-prod/**`, `/apps-prod/**`, `/vendor/**` dla produkcji. Ścieżki stagingu bez właściciela. Zmiana workflowów i polityki dostarczania zawsze wymaga przeglądu.
- „Allow auto-merge”: włączone. „Allow GitHub Actions to create and approve pull requests”: włączone, bo PR otwiera `GITHUB_TOKEN`. Zatwierdzenie przez `github-actions[bot]` nie spełnia wymogu przeglądu CODEOWNERS, a liczba wymaganych zatwierdzeń wynosi 0, więc ta opcja nie otwiera obejścia przeglądu produkcji **[z pamięci; test]**.
- Domyślne uprawnienia `GITHUB_TOKEN`: read. Wszystkie sekrety w environments z polityką gałęzi `main`, żadnych sekretów na poziomie repo.

### 2.4 Sekrety

| Sekret | Gdzie | Zakres | Wygasanie | Skutek wycieku |
|---|---|---|---|---|
| Klucz wdrożeniowy odczytu `CT_SRC_<OWNER>_<REPO>` (ed25519), po jednym na repo aplikacji | prywatny: environment `ct-sync` w krs-infra; publiczny: Settings → Deploy keys repo aplikacji, bez „Allow write access” | odczyt jednego repo | nie wygasa; rotacja ręczna raz w roku (dodać nowy, usunąć stary) | odczyt kodu jednego repo |
| Klucz wdrożeniowy zapisu `CT_BOT_KEY` | prywatny: environment `ct-propose`; publiczny: Deploy keys krs-infra z zapisem | push do krs-infra, rulesetami ograniczony do `ct/**`; `main` chroniony bez bypassu | nie wygasa; rotacja raz w roku | push gałęzi `ct/**` i wywołanie `ct-verify`; bez merge'a na `main`, bez PR-ów (deploy key nie ma API) |
| `GITHUB_TOKEN` w `propose` | wydawany na job | `contents: write`, `pull-requests: write` w krs-infra | koniec joba | otwarcie PR-a, włączenie auto-merge; merge tylko po wymaganym checku i (prod) CODEOWNERS |
| Poświadczenie zapisu Fluxa (istniejące) | klaster | zapis do krs-infra | bez zmian | dziś: push na `main`; po migracji aplikacje ct pushują tylko na `flux/**`, więc obrazy ct przestają omijać PR |
| HMAC Receivera, PAT do ghcr dla image-reflectora, Infisical (istniejące) | klaster | bez zmian | bez zmian | bez zmian |

Repo aplikacji: **nic**. Klaster: **nic nowego**. GitHub App: **żadna**. Kod pakietu (niezaufany TypeScript z trzech repo) wykonuje się tylko w jobie `sync`, gdzie jedynym sekretem jest klucz odczytu tego samego repo, z którego kod pochodzi. Do tego dochodzi izolacja silnika, która jest już w kodzie: `pkg/engine/confine.go`, stały zegar `FixedTime`, ziarno `Math.random`, `DefaultTimeout` 1 min, `DefaultMemoryLimit` 1 GiB, limity klonowania `CloneTimeout`/`MaxPackageBytes` w `pkg/cache`.

Wariant dla wielu repo aplikacji (opcjonalny): zamiast N kluczy odczytu jedna GitHub App „ct-reader” właściciela repo GitOps (`contents: read`), którą właściciele repo aplikacji **instalują** na pojedynczych repo, z kluczem w environment `ct-sync`. To nie jest odrzucony wariant „klient zakłada App i rozsyła klucz”: App zakłada raz operator GitOps, a klucz nie opuszcza repo GitOps. Wyciek daje jednak odczyt wszystkich podłączonych repo, a nie jednego, więc domyślnie zostają klucze wdrożeniowe.

### 2.5 Opóźnienie stagingu

Liczone od opublikowania obrazu (budowa obrazu jest w ścieżce już dziś). To szacunki, nie pomiar:

| Etap | Czas |
|---|---|
| Skan ImageRepository przy `interval: 1m` | 0–60 s (średnio 30 s) |
| ImagePolicy → ImageUpdateAutomation (klon, commit, push) | 5–20 s |
| `ct-trigger` + `workflow_run` | 15–40 s |
| Job `sync` (checkout ×2, setup-ct z cache, vendor, render) | 30–60 s |
| Job `propose` (start runnera, patch, push, PR, auto-merge) | 20–40 s |
| `ct-verify` na pushu `ct/**` (kolejka + render całości) | 30–75 s |
| Auto-merge, webhook, Receiver, GitRepository, Kustomization z `wait` | 15–60 s + rollout |
| **Razem** | **typowo 3–5 min**, źle ok. 8 min (kolejki Actions) |

Bez polingu w ścieżce krytycznej, jeśli nie liczyć minutowego skanu tagów. Koszt: samo podbicie obrazu aplikacji ct zwalnia z ok. 1–2 min do 3–5 min. Zmiana pakietu bez obrazu: wykrywa ją strażnik co 15 min (cron GitHuba bywa opóźniany) z progiem 30 min albo ręczny `workflow_dispatch` z `to: tip`. Dlatego zalecenie brzmi: CI aplikacji buduje obraz przy każdym pushu na `main`.

### 2.6 Konfiguracja dla nowicjusza

Raz na repo GitOps (ok. 30 min z instrukcją, najlepiej z kimś doświadczonym):

1. `flux bootstrap` jak w dokumentacji Fluxa, Receiver na push repo GitOps, image-reflector i image-automation włączone.
2. `ct init --gitops` (nowe) zapisuje `ct-delivery.yaml`, `.ct-version`, `ct-trigger.yml`, `ct-sync.yml`, `ct-verify.yml`, `ct-drift.yml`, szablon CODEOWNERS i `docs/ct-delivery.md` z diagramem „kto kogo budzi”. Drukuje listę ustawień repo (rulesety, auto-merge, environments) do odklikania.
3. `ssh-keygen -t ed25519 -N '' -f ct-bot`: klucz publiczny w Deploy keys repo GitOps z zapisem, prywatny jako `CT_BOT_KEY` w environment `ct-propose` (`gh secret set CT_BOT_KEY --env ct-propose`).

Na każdą aplikację (ok. 5 min):

4. `ct release add pagi --cluster krs --repo https://github.com/pagi-mobile/api --branch main --image ghcr.io/pagi-mobile/api --merge auto` tworzy Release ze `spec.source`, szkielet `values-krs-pagi.yaml` (kopię wartości domyślnych do edycji), nakładkę `apps/pagi/kustomization.yaml` z markerami, manifesty ImageRepository/ImagePolicy/ImageUpdateAutomation i wpis w `ct-delivery.yaml`. Drukuje gotowe polecenia: `ssh-keygen`, `gh repo deploy-key add ct-src.pub --repo pagi-mobile/api` (bez `--allow-write`), `gh secret set CT_SRC_PAGI_MOBILE_API --env ct-sync`. ct ich nie wykonuje, binarka zostaje bez zależności.
5. Właściciel repo aplikacji dodaje klucz publiczny (jedno kliknięcie albo jedno polecenie). Więcej po jego stronie nic się nie dzieje.
6. Pierwszy sync: `gh workflow run ct-sync -f release=krs/pagi -f to=tip`.

Codziennie: merge w repo aplikacji, a na stagingu nic więcej. Pojęcia do zrozumienia: Release (pakiet + wartości), `rendered/` (nie edytujesz), PR bota (diff tego, co wejdzie).

### 2.7 Konfiguracja dla użytkownika Fluxa

Ma już GitRepository, Receiver, ImageRepository, ImagePolicy, ImageUpdateAutomation i nakładki z `$imagepolicy`. Mapowanie: Release ≈ HelmRelease, `spec.source` ≈ `sourceRef` chartu, `revision` z markerem ≈ `values.image.tag` z markerem, `rendered/` ≈ to, co helm-controller zaaplikowałby w klastrze, tylko zcommitowane i przejrzane w PR-ze. Do zrobienia:

- na aplikację osobna ImageUpdateAutomation z `policySelector` i `push.branch: flux/<release>`, a w istniejącej automatyzacji wykluczenie polityk ct (selector `DoesNotExist`);
- marker na `spec.source.revision` (ten sam co na `newTag`);
- workflowy z `ct init --gitops`, dwa rodzaje kluczy wdrożeniowych, rulesety;
- Kustomization wskazuje nakładkę jak dotąd. Bez nowego kontrolera, CRD ani sekretu w klastrze. Debugowanie: `flux get images update`, `flux events`, a potem Actions w repo GitOps i `ct release status`.

Bez automatyzacji obrazów (albo z Argo CD): Release ze stałą `revision` (SHA albo tag gita) i sync przez `workflow_dispatch`/strażnika z `to: tip`. Opóźnienie jest wtedy zależne od crona i nie spełnia wymogu stagingu. Argo CD Image Updater z zapisem do gita na osobną gałąź prawdopodobnie da to samo co ImageUpdateAutomation **[niepewne]**. Szybki sygnał bez obrazu to osobny, późniejszy etap (sekcja 4, GitHub-native).

## 3. Dziury i mitygacje

| # | Dziura | Waga | Mitygacja |
|---|---|---|---|
| 1 | Zmiana samego `main.ct` bez nowego obrazu nie ma szybkiego wyzwalacza | poważna | Zalecenie: obraz budowany na każdy push do `main` (sprawdzić w 3 repo); strażnik co 15 min, próg 30 min, czerwony job i Slack; `workflow_dispatch to: tip`; później opcjonalny sygnał OIDC (sekcja 4) |
| 2 | Deweloper aplikacji nie widzi wyniku w swoim repo (klucz odczytu nie zapisze statusu) | poważna | `ct check` w CI aplikacji łapie większość błędów; Alert Fluxa i podsumowanie PR-a na kanale Slack widocznym dla deweloperów; opcjonalnie później instalacja App z `checks: write` na repo aplikacji (instalacja, nie zakładanie) |
| 3 | Podbicie obrazu aplikacji ct zależy od zdrowia jej syncu (wygasły klucz, błąd w wartościach blokuje też nowy obraz) | poważna | Izolacja per release (matrix, `fail-fast: false`, osobne grupy concurrency i gałęzie); błąd jednej aplikacji nie blokuje innych; strażnik zgłasza `flux/**` bez PR-a; awaryjnie wariant „niezależny” (dwie automatyzacje: tag na `main` jak dziś, rewizja na `flux/**`) kosztem atomowości |
| 4 | Tag obrazu może pochodzić z buildu niescalonej gałęzi | poważna (dziś też) | `merge-base --is-ancestor` względem `spec.source.branch`; przy odmowie nie wchodzi ani pakiet, ani obraz; filtr `^main-` w ImagePolicy |
| 5 | Cofnięcie stagingu przez starsze zdarzenie | poważna | Monotoniczność względem `.ct-vendored`, `--allow-rollback` tylko ręcznie |
| 6 | Rollback przez `git revert` nadpisany przez automatyzację | średnia | Runbook: `flux suspend image update ct-<release>` + revert; strażnik pokazuje stan wstrzymania |
| 7 | PR otwarty przez `GITHUB_TOKEN`: runy `pull_request` są w stanie approval-required **[sprawdzone]**; czy nie zablokują wymaganego checku | średnia | `ct-verify` rusza z pushu `ct/**`, a job PR-owy pomija gałęzie `ct/` (`if`); test na kopii repo; zapas: otwieranie PR-a tokenem App właściciela GitOps |
| 8 | Wyciek `CT_BOT_KEY` → push gałęzi z podmienionym workflow | średnia | Sekrety tylko w environments z polityką `main`; `ct-sync` przez `workflow_run` (kod z `main`); rulesety ograniczają klucz do `ct/**`; CODEOWNERS na `/.github/**` |
| 9 | Złośliwy `main.ct` z repo aplikacji wdraża na staging obiekty cluster-scoped lub RBAC | średnia | Raport ryzyka blokuje auto-merge przy flagach; etap 2: `Kustomization.spec.serviceAccountName` z uprawnieniami tylko do namespace'u aplikacji |
| 10 | Staging bez przeglądu człowieka przed wdrożeniem | świadomy wybór | Diff w PR-ze i historii, niezależny check, zakres, raport ryzyka; produkcja i flagi ryzyka zawsze z przeglądem |
| 11 | Wyścig PR pakietu z PR-em wartości tej samej aplikacji | drobna | Przebudowa `ct/**` po każdym pushu na `main`; konflikt tekstowy blokuje auto-merge; CI na `main` łapie resztę |
| 12 | Wyciąganie SHA z tagu to konwencja | drobna | `revisionPattern`; ct odmawia przy braku lub niejednoznaczności SHA; zalecany tag z pełnym SHA |
| 13 | Minuty Actions: każdy nowy obraz to przebieg (także bez zmian pakietu) | drobna | No-op kończy się po jobie `sync`; PR powstaje tylko przy zmianie (obraz zmienia zawsze co najmniej nakładkę) |
| 14 | Prywatne zależności URL pakietu (ct pobiera przez https) | drobna | Dziś zależności są publiczne (`cloudticon/k8s*`); prywatne: vendor zależności w repo aplikacji (`ct vendor`) albo `url.insteadOf` z tokenem |
| 15 | Ruleset „PR na `main`” zablokuje dzisiejsze pushe automatyzacji obrazów spoza ct | średnia | Sprawdzić, które ImageUpdateAutomation zostają na `main`; dodać ich klucz jako aktora bypass albo przenieść na gałąź z PR-em |
| 16 | Rollback ct do starszej wersji: stare ct odrzuci nieznane pole `spec.source` (`decodeStrict` z `KnownFields`) | drobna | Przy wycofaniu ct najpierw usunąć `spec.source`; opisać w `docs/upgrading.md` |
| 17 | Zależność od GitHuba (Actions, webhooki) | drobna | Ręczny `ct release sync` + PR działa zawsze; Flux dalej stosuje to, co jest na `main` |

## 4. Propozycje

Oceny krytyk: K1 to soczewka bezpieczeństwa, K2 to soczewka użyteczności (skala 0–10).

### Flux-native (K1: 6, K2: 6)

Flux obserwuje repo aplikacji (GitRepository + Receiver, deploy key read-only w klastrze), Alert `githubdispatch` z GitHub App właściciela GitOps wysyła `repository_dispatch` do krs-infra, jeden workflow robi `ct release sync` i PR tokenem App, auto-merge na stagingu. Zero plików w repo aplikacji, 2–4 min.

- K1: klucz App z Contents+PR RW w klastrze; `revision` z payloadu bez kontroli przodka i monotoniczności, czyli droga dla kodu z niescalonej gałęzi i cofania stagingu; tarball całego repo aplikacji w klastrze; render na ludzkich PR-ach z kluczem App.
- K2: wysoki próg (App, publiczny `/hook/`, klucze w dwóch miejscach); ulotne zdarzenia notification-controllera; ruleset z wymaganym checkiem blokuje pushe automatyzacji obrazów; `pkg/cache` obsługuje tylko https (regex `^https://`), a nie ssh.
- Ocena: najbliżej wymagań, ale to dokładnie ścieżka odrzucona przez właściciela („bez sensu”), a `repository_dispatch` wymaga Contents: write. **Bierzemy:** `spec.source`, `ct release sync`, gałąź i PR na release, concurrency per release, strażnik. **Odrzucamy:** dispatch z klastra.

### GitHub-native (K1: 6, K2: 7)

Workflow w repo aplikacji wymienia OIDC (octo-sts) na token `actions: write` i woła `workflow_dispatch` w repo GitOps. Sygnał nic nie niesie, źródło z `spec.source`, sync czubka gałęzi kluczem deploy, PR tokenem instalacji, `ct-sync-scope`, job notify pokazuje wynik w repo aplikacji.

- K1: publiczne octo-sts.dev z szerokimi uprawnieniami na repo GitOps nie do przyjęcia; zatwierdzanie PR-ów przez `GITHUB_TOKEN` może otworzyć obejście przeglądu; `actions: write` daje też logi i artefakty; siatka tylko co noc.
- K2: najlepsza informacja zwrotna dla dewelopera, ale wymiana OIDC między właścicielami jest niesprawdzona (blokujące); przypisanie błędu do `hint_sha` przy czubku `main` mylące; dużo ruchomych części.
- Ocena: najlepszy model sygnału, ale wymaga pliku w repo aplikacji i usługi STS (publicznej, czyli zaufania do strony trzeciej, albo hostowanej). **Bierzemy:** „sygnał nic nie niesie, dane z `spec.source`”, `ct-sync-scope`, `workflow_dispatch` jako wejście ręczne. OIDC + własny STS zostaje opcjonalnym, późniejszym szybkim sygnałem dla zmian bez obrazu.

### Rejestr/OCI-native (K1: 4, K2: 5)

`ct publish` pakietu do ghcr przez `GITHUB_TOKEN`, ImageRepository/ImagePolicy/ImageUpdateAutomation podbija `spec.source` na gałęzi, workflow robi `ct vendor --from oci://`, render i PR z auto-merge, status wystawia ten sam job.

- K1: blokujące: tag `main-*` może wypchnąć dowolny workflow z dowolnej gałęzi, a krs-infra nie umie sprawdzić, czy rewizja leży na `main`; nowy klasyczny PAT `read:packages`; status do podrobienia.
- K2: dwie gałęzie bota, rytuał publikacji i retencji, PAT konta maszynowego w trzech organizacjach.
- Ocena: odpada jako transport. **Bierzemy:** automatyzację obrazów Fluxa jako wyzwalacz, ale z tagiem obrazu, który już istnieje (bez nowego artefaktu i bez PAT), i z treścią z gita z kontrolą przodka.

### ct-native (K1: 5, K2: 6)

`spec.source.revision` z markerem `$imagepolicy`, ImageUpdateAutomation podbija tag i rewizję w jednym commicie na `flux/auto`, `ct release sync` z kontrolą „commit na gałęzi”, push na `main` kluczem z bypassem, fine-grained PAT do odczytu, `ct release status`.

- K1: blokujące: niezaufany kod i klucz z bypassem `main` w jednym jobie; push na `main` bez PR-a; PAT osobowe.
- K2: pułapka „zmiana samego `main.ct` nie dotrze”; jedna wspólna kolejka dla wszystkich aplikacji; konwencja tagów.
- Ocena: **rdzeń rekomendacji** (wyzwalacz, atomowość obraz+pakiet, kontrola pochodzenia, `release status`). Naprawiamy: automatyzacja per aplikacja, dwa joby (render bez prawa zapisu, propose bez kodu pakietu), PR z niezależnym checkiem zamiast bypassu, klucze wdrożeniowe zamiast PAT (`actions/checkout` z `ssh-key`, więc ct nie potrzebuje ssh).

### Niekonwencjonalna (K1: 3, K2: 4,5)

Jak OCI-native: `ct push` do ghcr, ImageUpdateAutomation na `ct-source/<app>`, job renderu commituje na tę samą gałąź, status z joba, `vendor-stale`.

- K1 i K2: ta sama luka pochodzenia; kolizja z force-pushem automatyzacji na wspólnej gałęzi (pętla, zgubione commity); status do podrobienia; PAT; trudny rollback.
- Ocena: odpada. **Bierzemy:** `ct render --summary` w treści PR-a (u nas `--summary` w `ct release sync`).

### Skrajność: maksymalna wygoda (K1: 2, K2: 5)

`spec.package: https://github.com/…@main` bez vendoru, blokada Release'ów, `ct render --update` wyzwalany pushem automatyzacji obrazów, commit prosto na `main` przez `GITHUB_TOKEN`, klasyczny PAT `repo` bota bez wygasania.

- K1: blokujące: niezaufany kod z tokenem zapisu i bez przeglądu, niechroniony `main`; PAT `repo` bez wygasania; utrata vendoru i renderu offline.
- K2: najprostszy model pojęć, ale zmiany konfiguracji docierają po godzinie, releasy mieszają się w jednym renderze, rollback zostaje po cichu nadpisany.
- Ocena: dolna granica. **Bierzemy:** model mentalny „Release wskazuje repo jak HelmRelease”, zalecenie `serviceAccountName` dla Kustomization.

### Skrajność: maksymalne bezpieczeństwo (K1: 5, K2: 3,5)

Self-hosted octo-sts w klastrze, dwie wąskie App, OIDC w obie strony, trzy joby (fetch/render/propose) z allowlistą ścieżek, obowiązkowy przegląd także na stagingu, `spec.verify` podpisów commitów, `--changes-report`.

- K1: wzorcowy model zaufania, ale łamie wymóg opóźnienia; klucz `krs-sts-read` czyta kod wszystkich klientów; złożoność.
- K2: wewnętrzna sprzeczność (ruleset bez bypassu kontra pushe automatyzacji obrazów na `main`); dla klienta prawie tak uciążliwe jak odrzucona App.
- Ocena: górna granica. **Bierzemy:** rozdział wykonywania kodu od prawa zapisu, allowlistę ścieżek, raport ryzyka jako warunek auto-merge, sekrety w environments, ruleset bez bypassu na `main`.

## 4a. Skrajności i kompromis

| | Maks. wygoda | **Rekomendacja** | Maks. bezpieczeństwo |
|---|---|---|---|
| Sekrety w repo aplikacji | 0 | **0** | 0 (ale plik workflow i polityka STS) |
| Nowe długowieczne sekrety | 1 klasyczny PAT `repo` bez wygasania (czyta wszystko, co bot widzi) | **N kluczy odczytu (po 1 repo) + 1 klucz zapisu do `ct/**`** | 2 klucze App w podzie STS |
| GitHub App | 0 | **0** | 2 (instalowane przez obcych właścicieli) |
| Nowe usługi | 0 | **0** | STS z publicznym endpointem |
| Kroki konfiguracji: repo GitOps / aplikacja / właściciel repo aplikacji | ok. 6 / 2 / 1 (dodać bota jako współpracownika) | **ok. 8 (z generatorem) / 2 / 1 (dodać klucz)** | ok. 15 / 4 / 3 (instalacja App, plik workflow, plik polityki) |
| Przegląd przed stagingiem | brak | **maszynowy (zakres, render, ryzyko); człowiek przy flagach** | zawsze człowiek |
| Opóźnienie stagingu | obraz + 1–2 min (zmiana konfiguracji bez obrazu: do 1 h) | **obraz + 3–5 min (bez obrazu: 15–45 min, alarm)** | 5–7 min + czas człowieka (minuty do godzin) |
| Wyciek najgroźniejszego klucza | odczyt wszystkich repo bota i, przez render z tokenem zapisu, wdrożenie na staging | **odczyt jednego repo albo push gałęzi `ct/**` bez możliwości merge'a** | odczyt kodu wszystkich klientów (krs-sts-read) |
| Ciche niedotarcie | cron co godzinę | **check + strażnik 15 min + `release-out-of-sync`** | schedule 30 min |

Wygoda kosztuje utratę przeglądu, vendoru i kontroli nad tym, kto wdraża co (każdy z merge'em w dowolnym z trzech repo wdraża obiekty cluster-scoped). Bezpieczeństwo kosztuje człowieka w ścieżce stagingu (łamie twardy wymóg), usługę STS i zaufanie do obcych App. Rekomendacja leży bliżej wygody w kosztach konfiguracji i opóźnieniu, a bliżej bezpieczeństwa w modelu zaufania. Repo aplikacji nie ma żadnego prawa do repo GitOps, kod pakietu nie widzi klucza zapisu, `main` nie ma bypassu, a jedynym nowym kluczem zapisu jest klucz, który nie może niczego scalić. Brakuje jej względem skrajności bezpieczeństwa dwóch rzeczy: przeglądu człowieka przed stagingiem (świadomie, wymóg opóźnienia) i weryfikacji podpisów commitów we Fluxie (możliwy etap 3).

## 5. Odrzucone pomysły

| Pomysł | Powód |
|---|---|
| Workflow w repo aplikacji z GitHub App, klucz rozsyłany do repo aplikacji (wariant B z oceny person) | Właściciel: zbyt uciążliwe dla klientów; klucz zapisu do GitOps u trzech właścicieli |
| Przebudowa pakietów na eksport funkcji przyjmujących wartości | Właściciel: wartości są globalne; zresztą zbędne, bo osobny runtime z kopią Values już istnieje |
| Operator renderujący w klastrze | Właściciel: brak diffu przed wdrożeniem, błędy w statusie CR, drugi produkt |
| Flux jako automatyzator: GitRepository repo aplikacji + Receiver + Alert `githubdispatch` | Właściciel: „bez sensu” w tej formie; `repository_dispatch` wymaga Contents: write w klastrze; klaster trzyma kod aplikacji |
| Sam polling (Renovate, cron Actions) jako wyzwalacz | Opóźnienie kilkanaście minut i więcej; cron best-effort; Renovate to dwie automatyzacje i regex |
| Pakiety jako OCI w ghcr jako transport | Klasyczny PAT `read:packages`; tag do wypchnięcia z dowolnej gałęzi; format artefaktu jako nowy kontrakt. Zostaje opcją P2 na multi-cluster/air-gap |
| Publiczne octo-sts.dev zainstalowane na repo GitOps | Szerokie uprawnienia App strony trzeciej na najcenniejszym repo, brak SLA |
| `spec.package` jako URL bez vendoru | Utrata diffu pakietu w review i renderu offline; force-push w repo aplikacji psuje odtwarzalność |
| Push bota prosto na `main` (z bypassem albo przez `GITHUB_TOKEN`) | Brak niezależnego checku; klucz z bypassem obok niezaufanego kodu |
| Status `ct-render` wystawiany przez job, który renderuje | Do podrobienia przez każdego z `statuses: write`; niezależny `ct-verify` z pushu |
| Obowiązkowy przegląd człowieka na stagingu | Łamie wymóg opóźnienia |
| Zatwierdzanie PR-ów bota przez `GITHUB_TOKEN` | Albo się nie liczy, albo otwiera obejście; polegamy na CODEOWNERS i 0 wymaganych zatwierdzeń |
| Render manifestów w CI aplikacji, Argo CD CMP | Wartości środowisk w repo aplikacji; render we współdzielonym repo-serverze (jak w RFC) |
| Klasyczny/fine-grained PAT jako dostęp do odczytu | Osobowy, wygasa (fine-grained: jeden właściciel na token) albo zbyt szeroki (klasyczny `repo`) |

## 6. Plan migracji klastra krs

Każdy krok ma osobny PR i da się go cofnąć niezależnie.

**Krok 0. Rozpoznanie (bez zmian):**

- wersja Fluxa i API image automation na krs; interwał ImageRepository; czy Receiver krs-infra reaguje na push do samego repo GitOps;
- jakie ImageUpdateAutomation istnieją i co pushują na `main`; czy `main` krs-infra ma ochronę lub ruleset; plan GitHuba konta `krs2k` (rulesety w repo prywatnym);
- czy CI `pagi-mobile/api`, `quokka-pm/quokka` i `krs2k/meetme` buduje obraz przy każdym pushu do `main` i jaki ma kształt tagu;
- polityki organizacji `pagi-mobile` i `quokka-pm` wobec deploy keys (organizacja może je wyłączyć).

**Krok 1. Wydanie ct** z sekcji 7 (pkt 1–8) jako `v0.1.0-beta.N`. Tag tworzy właściciel. Wycofanie: wrócić do poprzedniej wersji ct, wcześniej usunąć `spec.source` z Release'ów.

**Krok 2. krs-infra, infrastruktura bez zmiany zachowania:** `.ct-version`, `ct-verify.yml` z przypiętym ct (zastępuje dzisiejsze CI renderu), environments `ct-sync` i `ct-propose`, klucz `CT_BOT_KEY`, `ct-delivery.yaml` (puste), CODEOWNERS. Rulesety najpierw w trybie „Evaluate”, potem „Active”. Wycofanie: usunąć pliki, wyłączyć rulesety.

**Krok 3. Pilot `krs2k/meetme`** (ten sam właściciel co krs-infra):

1. klucz odczytu w Deploy keys meetme, sekret `CT_SRC_KRS2K_MEETME`;
2. `spec.source` ze **stałą** rewizją (bez markera) = commit z obecnego vendoru; `gh workflow run ct-sync -f release=krs/meetme -f to=tip`; PR; `dyff` / `kustomize build apps/meetme` przed i po; merge z ręcznym przeglądem;
3. etykieta `ct.cloudticon.com/release: krs-meetme` na ImagePolicy, `ImageUpdateAutomation ct-krs-meetme` na `flux/krs/meetme`, wykluczenie z dotychczasowej automatyzacji, marker na `revision`; `merge: review` przez tydzień (PR-y oglądane), potem `merge: auto`.

Wycofanie: usunąć `ct-krs-meetme`, zdjąć wykluczenie (obrazy znowu na `main` jak dziś), przestawić `ct-delivery.yaml` na brak wpisu. `spec.source` może zostać, render go ignoruje.

**Krok 4. `pagi-mobile/api`, potem `quokka-pm/quokka`.** Jak krok 3; właściciel każdego repo dodaje klucz odczytu. Kolejność: pagi ma największy pakiet (CronJoby), więc daje najlepszy test raportu ryzyka i czasu renderu.

**Krok 5. glitchtip i authticon** (`krs-infra/packages/<app>`, ich repo nietknięte): bez `spec.source`; render na PR człowieka (lokalnie albo job, który commituje na gałąź PR-a). Obrazy jak dziś, automatyzacją na `main`. Jeśli ruleset wymaga PR-a na `main`, klucz Fluxa dla tej automatyzacji dostaje bypass (krok 0 rozstrzyga).

**Krok 6. Domknięcie:** `ct-drift.yml` + Alert Fluxa na Slacku (Kustomization, ImageUpdateAutomation, severity error); runbook rollbacku; usunięcie ręcznej instrukcji `ct vendor` z docs krs-infra; po wydaniu ct z nową semantyką wersji koniec PR-ów `ct lock` w repo aplikacji przy każdym wydaniu ct.

Wycofanie całości: wyłączyć `ct-trigger`/`ct-sync`/`ct-drift`, usunąć automatyzacje `ct-krs-*`, przywrócić selector dotychczasowej automatyzacji. Stan na `main` jest zawsze spójny i renderowalny, a ręczny `ct release sync` + PR działa dalej.

## 7. Zmiany w ct (w kolejności wdrażania)

Nowe kody diagnostyczne są **kontraktem** (`pkg/diag/diag.go`, „Stable diagnostic codes”): dopisać stałe, testy pinujące, `docs/diagnostics.md`, listę kodów w szablonie `AGENTS.md` (`internal/scaffold`), README i release notes.

1. **Semantyka wersji w `ct.lock`** (`pkg/lock/lock.go` `CheckVersion`): wersja z locka jest minimalna w linii `v0.1.0-beta.*` (porównanie numeru beta). Nowszy ct z tej linii daje ostrzeżenie na stderr, a starszy, inna linia albo inny `lockVersion` błąd `ct-version-mismatch`. Flaga `--strict-version` (render, vendor, template, release sync) przywraca dokładne porównanie. **Świadoma zmiana znaczenia stabilnego kodu `ct-version-mismatch`:** testy (`pkg/lock/lock_test.go` i testy CLI), README, `docs/gitops.md`, `docs/packages.md`, `docs/upgrading.md`, commit message, release notes.
2. **`spec.source` w Release** (`pkg/release/release.go`): `Source{Repo, Branch, Path, Revision, RevisionPattern}`. Walidacja: `repo` jako URL https (zgodny z `cache.ParsePackageURL` bez wersji), `branch` niepusty, `path` bez `..` i nie absolutna, `revisionPattern` kompiluje się i ma grupę `sha`. Rozszerzyć podpowiedź `invalid()` (kod `invalid-release` bez zmian). Pole odpowiada przyszłemu `sourceRef` w `CtRelease`.
3. **Pochodzenie w `.ct-vendored`** (`internal/cli/vendor.go`): `ct vendor -o` zapisuje `source.{repo,path,commit,revision,packageHash}` deterministycznie. Wartości z flag `--source-repo/--source-commit/--source-revision`, a bez flag z `git -C <dir>` (gdy checkout czysty). Pierwsza linia (nagłówek) bez zmian, więc `checkOwnedOutput` dalej rozpoznaje katalog.
4. **`ct render --locked` sprawdza pochodzenie**: dla Release'u ze `spec.source` marker w `spec.package` musi mieć tę samą `revision`, a `packageHash` zgadzać się z plikami kopii. Nowy kod **`release-out-of-sync`** (podpowiedź: `ct release sync <plik>`). Bez `--locked` ostrzeżenie.
5. **`ct release sync <release> [--from <checkout>] [--flux-branch <ref>] [--to tip] [--allow-rollback] [--summary <md>] [--changes-report <json>] [--offline]`** (nowy `internal/cli/release.go`; logika do `pkg/release/sync` albo przyszłego `pkg/render`). Rozwiązanie rewizji (`pkg/cache`: nowe `ResolveRevision` z płytkim fetchem gałęzi i `rev-parse`, gdy brak `--from`), kontrola przodka i monotoniczności, `git archive` do katalogu tymczasowego, vendor (`lockedPackages`/`packageFiles`/`copyDeps`/`replaceDir`), render jednego releasu (`runRender`). Zapis tylko po sukcesie wszystkiego, edycja `revision` przez `yaml.v3` Node z zachowaniem formatowania i komentarza z markerem. Nowe kody: **`source-revision-rejected`** (brak SHA w rewizji, skrót niejednoznaczny, commit nie na gałęzi, starszy niż zvendorowany) i **`source-unreachable`** (klon/fetch nie powiódł się; podpowiedź wskazuje klucz wdrożeniowy, URL i metodę). Izolacja per release: przy katalogu błąd jednego releasu nie zatrzymuje pozostałych, ale kod wyjścia ≠ 0.
6. **`ct release verify <release|--changed-since <ref>> [--scope-only]`**: zakres diffu względem bazy (dozwolone: `vendor/<spec.package>/**`, `rendered/<release>/**`, linia `spec.source.revision`, linie `images[].newTag|newName` w nakładce z `ct-delivery.yaml`), zgodność `.ct-vendored`, render `--locked --offline` danego releasu. Nowy kod **`sync-scope`**.
7. **`ct render --changes-report <plik>`** (też w `release sync`): deterministyczny JSON + Markdown zmian względem poprzedniego `rendered/` (dodane/zmienione/usunięte obiekty) z flagami: RBAC (Role/ClusterRole/*Binding), obiekty cluster-scoped, ServiceAccount, `hostPath`, `privileged`/`hostNetwork`/capabilities, NetworkPolicy, usunięcie PVC lub Namespace. Bez kodu diagnostycznego (to raport, nie błąd).
8. **`ct-delivery.yaml`** (`kind: Delivery`, nowy pakiet `pkg/delivery`): mapowanie release → nakładka, `merge: auto|review`, `sourceKey`. Walidacja strict jak Release.
9. **`ct release status <dir> [--fail-on-drift=<dur>]`**: rewizja w Release, commit w `.ct-vendored`, czubek gałęzi źródła (`git ls-remote`), wiek rozjazdu. Nowy kod **`source-drift`**. Z `--error-format json` jako wejście dla Slacka.
10. **`--error-format github`** (RFC P1): adnotacje `::error file=…,line=…` z plikiem w `vendor/…/main.ct`, czyli tą samą linią co w repo aplikacji.
11. **Generatory** (`internal/scaffold`): `ct init --gitops` (workflowy, `ct-delivery.yaml`, `.ct-version`, CODEOWNERS, `docs/ct-delivery.md`) i `ct release add` (Release, wartości, nakładka, obiekty Fluxa, wpis delivery; drukuje polecenia `ssh-keygen`/`gh`, nie wykonuje ich). Deterministyczne, bez nadpisywania istniejących plików bez `--force`.
12. **Akcja `cloudticon/setup-ct`** (osobne publiczne repo): wersja z `.ct-version`, weryfikacja sha256, cache.
13. **Dokumentacja**: README (CLI reference: `release sync|verify|status|add`, `init --gitops`, `spec.source`, `ct-delivery.yaml`, nowe kody, semantyka wersji), `docs/gitops.md` (rozdział „Automatyczne dostarczanie”), `docs/diagnostics.md`, odpowiedzi na pytania otwarte 2 i 4 w `gitops-delivery.md`, skill `ct:gitops`.
14. **Później, opcjonalnie:** szybki sygnał bez obrazu (OIDC → `workflow_dispatch` przez własny STS albo App właściciela GitOps z samym `actions: write`), wariant „ct-reader” App, `ct push`/`ct pull` (OCI) na multi-cluster.

Nowe stabilne kody razem: `release-out-of-sync`, `source-revision-rejected`, `source-unreachable`, `sync-scope`, `source-drift`. Zmieniony świadomie: `ct-version-mismatch`.

## 8. Niepewne fakty do sprawdzenia przed wdrożeniem

| Fakt | Status | Ryzyko | Jak sprawdzić / zapas |
|---|---|---|---|
| ImageUpdateAutomation: zmiana ImagePolicy uruchamia przebieg od razu; `push.branch` ≠ checkout nadpisuje gałąź klonem + zmianą (feature gate `GitForcePushBranch`); push tylko przy zmianie (`lastPushTime`); `update.path` to jeden katalog; `signingKey` istnieje | sprawdzone (fluxcd.io, ImageUpdateAutomation) | niskie | — |
| `policySelector` zostawia markery niewybranych polityk nietknięte | niepewne (dokumentacja mówi tylko, że ogranicza branie polityk pod uwagę) | średnie | test na kind; zapas: osobne pliki/ścieżki per aplikacja |
| Setter `:tag` przy `filterTags.extract` wpisuje pełny tag; marker działa w pliku Release (nie obiekcie k8s) | z pamięci | niskie/średnie | test na kind; zapas `revisionPattern` |
| Push kluczem wdrożeniowym (Flux, `CT_BOT_KEY`) uruchamia workflowy `on: push` | z pamięci (dokumentacja wyłącza tylko `GITHUB_TOKEN`) | niskie, ale krytyczne | jeden testowy push |
| Zdarzenia z `GITHUB_TOKEN` nie tworzą runów poza `workflow_dispatch`/`repository_dispatch`; `pull_request` opened/synchronize/reopened z PR-a utworzonego przez workflow → runy approval-required | sprawdzone (docs GitHub, GITHUB_TOKEN) | — | — |
| Check z runu `push` na `ct/**` spełnia wymagany check PR-a, a wiszący run approval-required z `pull_request` go nie blokuje | niepewne | średnie | test na kopii ustawień; zapas: PR otwierany tokenem App właściciela GitOps |
| Merge przez auto-merge włączony `GITHUB_TOKEN`-em wysyła webhook push do Receivera | z pamięci (wyciszane są workflowy, nie webhooki) | niskie | test; zapas: interwał GitRepository |
| `gh pr merge --auto` przez `GITHUB_TOKEN`: wymagane uprawnienia (`contents: write` + `pull-requests: write`) | z pamięci | niskie | test |
| Zatwierdzenie przez `github-actions[bot]` nie spełnia „Require review from Code Owners” | z pamięci | średnie | test; i tak 0 wymaganych zatwierdzeń |
| `workflow_run` wykonuje definicję z gałęzi domyślnej i może używać environment z polityką `main` | z pamięci | niskie | test |
| Deploy keys jako aktorzy bypass w rulesetach (od 04.2024); dostępność rulesetów dla repo prywatnego na planie `krs2k`; ograniczanie tworzenia gałęzi wzorcem | częściowo sprawdzone (changelog GitHub 2024-04-30) | średnie | ustawienia testowego repo; zapas: klasyczna ochrona gałęzi |
| Dynamiczny dostęp `secrets[expr]` w `with:` | z pamięci | niskie | test; zapas: osobny krok `case` po nazwie |
| `actions/checkout` z `ssh-key` dla repo innego właściciela i read-only deploy key wystarcza do `fetch-depth: 500` | z pamięci | niskie | test |
| Organizacje `pagi-mobile` i `quokka-pm` pozwalają na deploy keys | nieznane | średnie | ustawienia organizacji; zapas: App „ct-reader” instalowana na repo |
| CI trzech repo aplikacji buduje obraz przy każdym pushu do `main`; kształt tagów | nieznane | średnie (decyduje o dziurze 1) | przegląd workflowów (przez właścicieli) |
| Interwał ImageRepository na krs i to, czy Receiver obsługuje push repo GitOps | nieznane | średnie dla opóźnienia | `flux get images repository`, `kubectl get receivers` (tylko odczyt) |
| Argo CD Image Updater zapisuje do gita na osobną gałąź (dla użytkowników Argo) | niepewne | niskie dla krs | dokumentacja Image Updatera |
| Cron Actions jest best-effort i bywa opóźniany | z pamięci | niskie (tylko strażnik) | — |
| Renovate | nie dotyczy | — | projekt go nie używa |

Źródła sprawdzone w tej sesji: dokumentacja Fluxa ImageUpdateAutomation (https://fluxcd.io/flux/components/image/imageupdateautomations/), dokumentacja GitHub o `GITHUB_TOKEN` (https://docs.github.com/en/actions/concepts/security/github_token), changelog GitHub o deploy keys w rulesetach (https://github.blog/changelog/2024-04-30-repository-updates-april-30th-2024).
