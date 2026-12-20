# Ocena wariantów dostarczania pakietów ct przez GitOps

Stan na 2026-12-20. Uzupełnia [gitops-delivery.md](gitops-delivery.md), zwłaszcza pytania otwarte 2 (vendoring czy OCI) i 4 (GitHub App czy Renovate).

Cztery osoby oceniały warianty niezależnie, każda z perspektywy jednej persony. Oceny opierają się na RFC, sekcji „Decisions” planu P0, README i kodzie (`internal/cli/vendor.go`, `internal/cli/render.go`, `pkg/lock/`, `pkg/release/`, `pkg/engine/hashname.go`). Nikt niczego nie uruchamiał na klastrze.

## Fakty z kodu, które ważą najwięcej

- `Release.spec.package` przyjmuje tylko lokalny katalog względem pliku Release (`pkg/release/release.go`, `PackageDir()`). Release wskazujący `oci://…` albo `github.com/…@tag` nie istnieje.
- `ct push` i `ct pull` nie istnieją (w RFC to P2). Operator `CtRelease` to P3.
- `ct render` sprawdza wersję ct z `ct.lock` zawsze, także bez `--locked` (`internal/cli/render.go`, komentarz „The GitOps path always pins the ct version”). `ct vendor` robi to samo. `lock.CheckVersion` porównuje napisy dokładnie.
- `ct vendor -o` nie zapisuje, z którego commita ani tagu repo aplikacji powstała kopia. Pochodzenie kopii widać tylko w historii PR-a.
- `--error-format github` (adnotacje w PR) jeszcze nie istnieje (RFC P1).
- Tagi obrazów podbija automatyzacja Fluxa w nakładce, bez ponownego renderu. Żaden wariant tego nie zmienia, a wszystkie persony uznały to za plus.

## Oceny (1–5)

| Wariant | DevOps (GitOps) | Nowicjusz | Deweloper aplikacji | Wygoda | Suma | Średnia |
|---|:-:|:-:|:-:|:-:|:-:|:-:|
| A. Obecny (vendor + `rendered/` ręcznie) | 3 | 3 | 1 | 1 | 8 | 2,0 |
| **B. Workflow w repo aplikacji + GitHub App → PR do GitOps** | **4** | **4** | **4** | **4** | **16** | **4,0** |
| C. Renovate (regex po commicie) + render w repo GitOps | 4 | 2 | 3 | 3 | 12 | 3,0 |
| D. Pakiety jako wersjonowane OCI | 3 | 3 | 3 | 5 | 14 | 3,5 |
| E. Import po gicie z tagiem | 3 | 3 | 2 | 3 | 11 | 2,75 |
| F. Wyrenderowane manifesty jako OCI z CI aplikacji | 1 | 2 | 2 | 2 | 7 | 1,75 |
| G. Operator `CtRelease` | 2 | 2 | 3 | 4 | 11 | 2,75 |
| H. Argo CD CMP | 1 | 1 | 1 | 2 | 5 | 1,25 |
| Wymóg dokładnej wersji ct w `ct.lock` (osobno) | 2 | 2 | 2 | 2 | 8 | 2,0 |

Rankingi person:

- **DevOps:** C > B > D > E > A > G > F > H
- **Nowicjusz:** B > A > E > D > C > F > G > H
- **Deweloper aplikacji:** B > C > D ≈ G > E ≈ F > A ≈ H
- **Wygoda:** D > B ≈ G > C ≈ E > F ≈ H > A

Kroki od zmiany w `main.ct` do klastra (zgodnie u wszystkich person): A ok. 6–7, w tym 3–4 ręczne; B i C 2 akcje człowieka (merge w aplikacji, merge w GitOps), przy C z opóźnieniem harmonogramu Renovate; D i E 2 akcje plus rytuał wydania (tag/semver); G 1 akcja, ale bez przeglądu wyniku.

## Najważniejsze argumenty person

### DevOps, fan GitOpsa — rekomenduje C, B jako zapas

- A ma wzorcowy model docelowy (diff pakietu i `rendered/` w jednym PR, `git revert`, `--locked --offline` w CI), ale ręczny krok powoduje cichy dryf: zmiana w `main.ct` nie dociera na klaster i nic tego nie sygnalizuje.
- C to model „pull”, jak automatyzacja obrazów we Fluxie: token zapisu nigdy nie opuszcza `krs-infra`, repo aplikacji potrzebują tylko odczytu. B to model „push”: klucz GitHub App z prawem zapisu do repo GitOps leży u trzech różnych właścicieli.
- Słabość C: regex po SHA commitów jest kruchy. Lepiej śledzić tagi gita i zapisać wersję źródła deklaratywnie w krs-infra (wymaga zmiany w ct).
- D ładne długoterminowo, ale klasyczny PAT do ghcr to długowieczny, szeroki sekret, a bez vendoringu znika diff pakietu w review.
- F i G odpadają: brak przeglądalnego diffu, w G błąd widać dopiero w statusie CR, a revert cofa wejście, nie wynik.

### Nowicjusz — rekomenduje B

- Wspólny koszt każdego wariantu jest już duży: pakiet, Release, wartości środowiska, `rendered/`, Flux Kustomization, nakładka z `$imagepolicy`.
- B daje najmniej pojęć w codziennej pracy (merge i przegląd gotowego PR-a). Jednorazowej konfiguracji GitHub App nowicjusz sam nie zrobi, ale robi ją raz ktoś doświadczony.
- A wysoko, bo nie ma tokenów, a błędy widać lokalnie z podpowiedziami. C nisko: dwa nowe systemy naraz i regex jako czarna skrzynka („dlaczego PR się nie pojawił?”).
- Komunikaty w `pkg/lock` są dobre (kod, opis, podpowiedź). Słabsze: `package-hash-mismatch` pokazuje dwa hashe bez wyjaśnienia; błędy w `hash.go`/`vendor.go` (np. symlink) i błędy klonowania nie mają kodu ani podpowiedzi; bez `--error-format github` błąd z CI trzeba szukać w logu joba.
- G najgorszy pod względem czytelności błędów (status condition zamiast linii w `main.ct`).

### Deweloper aplikacji — rekomenduje B

- B najbliżej celu „merge i widzę na klastrze” bez dostępu do krs-infra. Warunek: workflow dostarczony jako jedna linijka (reusable workflow albo akcja), wyzwalany zmianą pakietu na `main`, nie tagiem, bo zmiana env albo nowy CronJob to konfiguracja, nie wydanie.
- Diagnostyki renderu muszą wracać do repo aplikacji (status checku albo komentarz z linkiem do PR-a w infra).
- D i E wprowadzają rytuał wydań („dodaj CronJob” staje się „wydaj 1.5.0”). G: błąd widać w klastrze, do którego deweloper nie ma dostępu.
- Zastrzeżenie: jeśli zmienna env jest specyficzna dla środowiska, siedzi w `values-krs-<app>.yaml` i żaden wariant nie oszczędzi PR-a do krs-infra.
- Niewiadoma, która decyduje o wartości B: kto zatwierdza automatyczne PR-y w krs-infra i czy wolno je automatycznie mergować, gdy diff dotyczy tylko `vendor/` i `rendered/` jednej aplikacji, a CI jest zielone.

### Wygoda (także użytkownik z Fluxa/Helma) — rekomenduje B teraz, D docelowo

- D to model HelmRelease 1:1: wersja w Release, Renovate podbija semver natywnie, push zwykłym `GITHUB_TOKEN`, jeden sekret pull zamiast N kopii klucza aplikacji. Ale dziś nic z tego nie istnieje.
- B działa na dzisiejszym kodzie: jedna aplikacja należąca do `krs2k` i wspólny workflow.
- G najbliżej helm-controllera (zero `rendered/`, zero botów), utratę diffu ta persona akceptuje, ale to P3 i wymaga D.
- A najgorsze: dokładnie to kopiowanie plików między repo, którego persona nie chce.

## Gdzie persony się zgadzają

1. **B jest jedynym wariantem, który każda persona ocenia na 4.** Nikt nie stawia go niżej niż na drugim miejscu.
2. **Wymóg dokładnej wersji ct jest uciążliwy: wszyscy dali 2/5.** Każde wydanie ct to PR-y z `ct lock` w repo trzech właścicieli i w krs-infra. Determinizm i tak gwarantuje CI krs-infra (`ct render --locked --offline` + czysty `git status rendered/`), które łapie każdą różnicę bajtów niezależnie od wersji.
3. **F i H odpadają.** F przenosi wartości środowisk do repo aplikacji (zgodnie z odrzuceniem w RFC), H nie pasuje do produkcji na Fluxie.
4. **G jest za daleko i bez diffu przed wdrożeniem**; tylko persona „wygoda” widzi w nim wartość.
5. **Pakiety w `krs-infra/packages/<app>` (glitchtip, authticon) zostają przy A**: vendor i render dzieją się w tym samym repo, wystarczy lokalny render albo workflow na PR w krs-infra.
6. **Automatyczna ścieżka potrzebuje wersji ct przypiętej w jednym miejscu** (CI krs-infra).

## Gdzie się nie zgadzają

| Sprawa | Stanowiska |
|---|---|
| B czy C (pytanie 4) | DevOps woli C: token zapisu zostaje w krs-infra, model „pull”. Nowicjusz i deweloper wolą B: jeden jawny plik YAML, PR od razu po merge'u, bez czarnej skrzynki regexu i harmonogramu. Wygoda: B teraz, Renovate dopiero z wersjami OCI/semver. |
| Vendoring czy OCI (pytanie 2) | DevOps, nowicjusz i deweloper: zostać przy vendoringu (offline, brak PAT, diff pakietu w review); OCI dopiero przy wielu klastrach, wymogu podpisów albo gdy ghcr przestanie wymagać klasycznego PAT. Wygoda: przejść na OCI, gdy tylko powstanie `ct push` i `oci://` w Release. |
| Wyzwalacz | Deweloper: zmiana na `main` (konfiguracja). DevOps i wygoda: tag/wersja (czytelne pochodzenie, natywny Renovate). |
| A | Nowicjusz i DevOps dają 3 (prosto i przejrzyście), deweloper i wygoda 1 (zależność od człowieka z infra). |

## Rekomendacja

### Teraz: B jako udokumentowany domyślny przepływ

B to jedyny wariant, który zgodnie wszystkim pasuje i działa na dzisiejszym kodzie ct. Zastrzeżenia DevOpsa łagodzimy w ten sposób:

- **Jedna GitHub App należąca do `krs2k`**, zainstalowana na `krs2k/krs-infra` z uprawnieniami `contents: write` i `pull-requests: write` i niczym więcej. Jej klucz trafia do sekretów organizacji `pagi-mobile` i `quokka-pm` oraz repo `krs2k/meetme`. Klucz, który wycieknie z repo aplikacji, pozwala najwyżej otworzyć PR w krs-infra; merge dalej wymaga przeglądu (ochrona gałęzi `main`, CODEOWNERS). Trzeba sprawdzić, czy aplikacja zainstalowana tylko na koncie `krs2k` wystarcza do wydania tokena z workflow w repo innego właściciela (z kontekstu to nie wynika; `actions/create-github-app-token` przyjmuje `owner`/`repositories`, więc powinno wystarczyć).
- **Workflow wielokrotnego użytku** (jedna linijka `uses:` w repo aplikacji), wyzwalany zmianą plików pakietu na `main`. Robi `ct vendor`, `ct render --locked` i otwiera albo aktualizuje jeden PR na aplikację. Zapisuje w PR-ze (i w krs-infra, patrz niżej) commit źródła.
- **Status wraca do repo aplikacji**: link do PR-a w krs-infra i wynik renderu, żeby deweloper wiedział, co się stało.
- **Auto-merge** dla PR-ów, które zmieniają tylko `vendor/<app>` i `rendered/krs/<app>`, przy zielonym CI, to decyzja właściciela krs-infra (niewiadoma). Bez niego B daje „merge i czekam na przegląd”, z nim „merge i widzę na klastrze”.
- Glitchtip i authticon zostają przy A z renderem na PR w krs-infra.

### Pytanie otwarte 4 (GitHub App czy Renovate)

**GitHub App z workflow w repo aplikacji jako domyślny.** Renovate z regexem po commitach (C) to dwie automatyzacje, opóźnienie i trudne szukanie przyczyny; w krs-infra i tak potrzebny byłby token odczytu trzech prywatnych organizacji (klasyczny PAT albo instalacje aplikacji u trzech właścicieli). Renovate staje się dobrym wyborem dopiero wtedy, gdy pakiety mają wersje, które zna natywnie (OCI w D albo tagi gita w E); wtedy wracamy do tematu. C zostaje opcją dla repo, w których nie wolno trzymać klucza aplikacji.

### Pytanie otwarte 2 (vendoring czy OCI)

**Vendoring zostaje domyślny bez terminu.** Daje render offline, diff pakietu w review i nie wymaga sekretu do ghcr. OCI (D) budujemy jako opcję w P2 (`ct push`/`ct pull`, `spec.package: oci://…`), bo to naturalna droga dla użytkowników z Fluxa/Helma i dla wielu klastrów, ale nawet wtedy CI GitOps powinno vendorować pobraną wersję, żeby diff pakietu został w PR-ze. Przejście krs-infra na OCI ma sens dopiero, gdy pobieranie z prywatnego ghcr nie będzie wymagało osobistego klasycznego PAT.

### Wymóg wersji ct w `ct.lock`

Poluzować. Proponowana semantyka (wymaga decyzji właściciela, bo zmienia znaczenie stabilnego kodu `ct-version-mismatch`):

- `ct.lock` zapisuje wersję ct, która go napisała, jak dziś, ale traktuje ją jako **minimalną w obrębie tej samej linii** (`v0.1.0-beta.*`).
- Nowszy ct z tej samej linii: **ostrzeżenie**, nie błąd. Starszy ct, inna linia albo inny `lockVersion`: błąd `ct-version-mismatch` jak dziś.
- **Dokładną wersję ct przypinamy w jednym miejscu**: w CI krs-infra (`setup-ct` z sumą kontrolną). Podbicie ct to jeden PR w krs-infra, a każda różnica w wyjściu pojawia się w nim jako czytelny diff `rendered/`.
- Opcjonalnie flaga `--strict-version` dla tych, którzy chcą dzisiejszego zachowania.

## Co trzeba zmienić

### W ct

1. **Semantyka wersji w `ct.lock`** jak wyżej (`pkg/lock/lock.go` `CheckVersion`, testy pinujące kod, README, `docs/upgrading.md`, informacja w release notes, bo zmienia się zachowanie `ct-version-mismatch`).
2. **Pochodzenie kopii przy `ct vendor -o`**: zapisywać URL źródła i commit (albo tag) repo aplikacji w markerze kopii albo w adnotacji, żeby było wiadomo, która wersja jest zvendorowana, i żeby workflow B (a w przyszłości Renovate) miał deklaratywne miejsce do porównania.
3. **Akcje GitHub**: `setup-ct` (przypięta wersja z sumą kontrolną) i workflow wielokrotnego użytku „vendor i otwórz PR w repo GitOps” (RFC P2), plus przykład w `docs/` i w skillu `ct:gitops`.
4. **`--error-format github`** (RFC P1), żeby błędy renderu w PR-ze trafiały przy linii pliku.
5. **Lepsze komunikaty**: kod i podpowiedź dla błędów symlinków i plików w `hash.go`/`vendor.go`, dla błędów klonowania (`diag.CodeImport` z surowym `err.Error()`), oraz wyjaśnienie w `package-hash-mismatch`, co zrobić (np. „kopia w vendor/ różni się od ct.lock, uruchom `ct vendor`”).
6. **Później (P2)**: `ct push`/`ct pull` i `spec.package: oci://…` jako opcja dla D.

### W krs-infra (i repo aplikacji)

1. Założyć GitHub App należącą do `krs2k` z dostępem tylko do `krs-infra` (`contents`, `pull-requests: write`); klucz i App ID w sekretach `pagi-mobile`, `quokka-pm` i `krs2k/meetme`.
2. W każdym repo aplikacji dodać jedną linijkę z workflow wielokrotnego użytku, wyzwalaną zmianą plików pakietu na `main`.
3. Workflow na PR w krs-infra: `ct render --locked --offline` + czysty `git status rendered/` (już jest) z wersją ct przypiętą w jednym miejscu.
4. Ochrona gałęzi i CODEOWNERS dla `vendor/`, `releases/`, `rendered/`; decyzja o auto-merge dla PR-ów bota dotyczących jednej aplikacji.
5. Glitchtip i authticon bez zmian (render na PR w krs-infra).
6. Po zmianie semantyki wersji: przestać podbijać `ct.lock` w repo aplikacji przy każdym wydaniu ct.

## Niewiadome

- Czy aplikacja GitHub zainstalowana tylko na `krs2k` wystarczy do wydania tokena z workflow w repo innego właściciela, czy trzeba ją instalować u każdego.
- Kto zatwierdza automatyczne PR-y w krs-infra i czy dopuszczalny jest auto-merge.
- Czy Renovate jest już gdzieś używany.
- Ile zmiennych env siedzi w `values.json` pakietu, a ile w `values-krs-<app>.yaml` (od tego zależy, jak często deweloper i tak musi otwierać PR w krs-infra).
- Czy pakiet aplikacji z zasobami na najwyższym poziomie da się zaimportować URL-em jak bibliotekę (wariant E).
