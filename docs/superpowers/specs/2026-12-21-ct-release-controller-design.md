# Projekt: dostarczanie pakietów ct przez obraz pakietu i kontroler `CtRelease`

- **Data:** 2026-12-21
- **Status:** projekt do zatwierdzenia przez właściciela
- **Repo:** `cloudticon/ct` (ct, kontroler), `krs2k/krs-infra` (instalacja, pilot), `krs2k/meetme` (pilot)
- **Tło:** [RFC gitops-delivery](../../rfc/gitops-delivery.md) (P0 wdrożone), raport burzy na gałęzi `claude/gitops-delivery-proposal`, ocena person na gałęzi `claude/gitops-delivery-evaluation`

## 1. Po co

Dziś po zmianie `main.ct` ktoś ręcznie robi `ct vendor` i `ct render` w krs-infra, a zmiana potrafi po cichu nie dotrzeć na klaster. Do tego każde wydanie ct wymusza zmianę `ct.lock` we wszystkich repo, bo ct wymaga dokładnej wersji.

Cel właściciela: **push na `main` w repo aplikacji sam, bez niczyjej ręki, zmienia klaster w ciągu minut.** Każda aplikacja niesie własną wersję ct, więc wydanie ct niczego nie wymusza.

## 2. Cele, nie-cele, anty-cele

**Cele (MVP):**

1. Push na `main` w repo aplikacji → nowy stan na klastrze bez kroku ręcznego. Szacunek 1–3 min od opublikowania obrazu (do zmierzenia w pilocie).
2. Ten sam digest obrazu pakietu + te same wartości → zawsze te same manifesty (bajt w bajt).
3. Każda aplikacja renderuje się wersją ct zapisaną w jej `ct.lock`. Nowe wydanie ct nie wymaga zmian w żadnym repo.
4. Błąd renderu (kod, plik, linia z `main.ct`) widać w statusie `CtRelease` i w Events. Wynik z błędem nigdy nie trafia na klaster: zostaje poprzedni stan.
5. Kod pakietu wykonuje się tylko w szczelnie zamkniętym Jobie: bez sieci, bez tokena, bez zapisu na dysk.
6. Wynik stosuje Flux (kustomize-controller) kontem o uprawnieniach tylko do namespace'u aplikacji.
7. Pilot na MeetMe, bez przestoju i bez zmiany obiektów na klastrze przy przejęciu.

**Nie-cele (teraz):**

- Wyrenderowane manifesty w gicie i tryb `pullRequest` (właściciel: na razie niepotrzebne).
- **Plan zmian do przeglądu (np. w PR-ze)**: cel na później. Projekt nie może go zablokować (patrz 4.6).
- Argo CD, wiele klastrów, podpisy obrazów (cosign), obrazy wieloarchitekturowe.
- Migracja aplikacji innych niż MeetMe. Pagi jest następna, osobnym planem.
- `valuesFrom` (ConfigMap/Secret) w `CtRelease`. Na start tylko wartości w samym zasobie.

**Anty-cele (porażka, nawet jeśli działa):**

- Job renderujący z dostępem do sieci, tokena konta usługi albo sekretów.
- Kontroler, który sam wykonuje kod pakietu albo sam stosuje manifesty.
- Ciche niedotarcie: nowy tag bez widocznego wyniku (sukces albo błąd) w statusie.
- Niedeterministyczny wynik albo diagnostyki (mapy, czas, losowość).
- Nowy długowieczny sekret w klastrze lub w repo aplikacji (wystarcza istniejący `ghcr-pull` i `GITHUB_TOKEN` w CI).

## 3. Ograniczenia

- `AGENTS.md` repo ct: kody diagnostyk to kontrakt; wyjście deterministyczne; README przy każdej zmianie CLI; binarka ct statyczna, bez Node, `tsc` i `kubectl`; tagi `v0.1.0-beta.N` tylko na prośbę właściciela; testy na fake cluster (`pkg/k8s/k8stest`), klaster tylko kind z osobnym `KUBECONFIG`.
- Klaster krs: jeden węzeł k3s (`v1.37.4+k3s1`), Flux `v2.10.2` z zasobem `ExternalArtifact` (CRD zainstalowane, `Kustomization.spec.sourceRef.kind` przyjmuje `ExternalArtifact`). NetworkPolicy egzekwuje wbudowany kube-router k3s.
- Flux zapisuje do krs-infra tylko kluczem SSH (deploy key). Automatyzacja obrazów pushuje prosto na `main`. Webhooki: `registry_package` z repo aplikacji wyzwala skan rejestru, a push do krs-infra reconcile `GitRepository` (`infrastructure/configs/flux-images/receiver.yaml`).
- Obrazy w ghcr są prywatne. W namespace'ach aplikacji jest sekret `ghcr-pull`.
- Wszystkie pięć aplikacji renderuje dziś tylko zasoby namespace'owe: Deployment, CronJob, Job, Service, Ingress, NetworkPolicy, ConfigMap, traefik `Middleware`.

## 4. Projekt

### 4.1 Przepływ (MeetMe)

```
krs2k/meetme: push na main
  CI: obraz aplikacji ghcr.io/krs2k/meetme:main-<sha7>-<ts>      (jak dziś)
      ct build → obraz pakietu ghcr.io/krs2k/meetme-ct:main-<sha7>-<ts>
                 (ct z ct.lock + pakiet + zależności + image=ghcr.io/krs2k/meetme:<ten sam tag>)
        │ webhook registry_package
        ▼
Flux: ImageRepository meetme-ct → ImagePolicy → ImageUpdateAutomation
      commit na main krs-infra: CtRelease.spec.image := nowy tag    (marker $imagepolicy)
        │ webhook push → GitRepository → Kustomization apps
        ▼
ct-controller: CtRelease zmieniony (generation)
      Job renderujący w namespace meetme (bez sieci, bez tokena)
      czyta wynik z logów poda, sprawdza kopertę i politykę
      zapisuje paczkę tar.gz u siebie, aktualizuje ExternalArtifact meetme
        ▼
Flux: Kustomization meetme-ct (sourceRef: ExternalArtifact meetme, SA ct-apply w meetme)
      stosuje, prune, health checks
```

Błąd na dowolnym kroku po stronie kontrolera: `ExternalArtifact` się nie zmienia, więc klaster zostaje na poprzednim stanie, a `CtRelease` dostaje `Ready=False` z powodem i diagnostykami.

### 4.2 Obraz pakietu i `ct build`

Nowa komenda:

```
ct build [dir] --image <repo> --tag <tag> [--tag <tag>...] [--set <path>=<value>...] [--push] [--output <file.tar>]
```

- Pakiet z `dir` (domyślnie `.`) jest zbierany tak jak w `ct vendor`: pliki czytane przez render, pliki wartości, `ct.lock` i zależności z `ct.lock` (wymaga `--locked` semantyki: brak locka albo niezgodność to błąd jak w `ct render --locked`).
- Do obrazu trafia **binarka ct, która wykonuje `ct build`**. Działa to, bo `lock.CheckVersion` i tak wymaga, żeby uruchomiony ct był wersją z `ct.lock`. CI instaluje ct w wersji z `ct.lock` pakietu. Platforma: `linux/amd64`, a `ct build` odmawia na innej platformie, jeśli nie podano binarki przez `--ct-binary` (decyzja budowniczego, czy ta flaga jest w MVP).
- `--set path=value` zapisuje wartości czasu budowy (np. obraz aplikacji, pomysł 2) do pliku `/ct/build-values.json` w obrazie. Kolejność łączenia wartości przy renderze (deep merge jak w `pkg/engine/values.go`): `values.json` pakietu < wartości czasu budowy < wartości z `CtRelease`. Wartości z `CtRelease` nadpisują więc obraz przy hotfixie albo wycofaniu.
- Układ obrazu (`FROM scratch`, jedna warstwa, właściciel 65532:65532):

  ```
  /ct/ct                    statyczna binarka
  /ct/package/...           pakiet + zależności (jak wynik ct vendor)
  /ct/build-values.json     wartości czasu budowy (może być puste {})
  /ct/contract.json         {"contract": 1, "ct": "<wersja>"}
  ```

  Entrypoint: `["/ct/ct", "contract", "render"]`. Etykiety OCI: `org.opencontainers.image.source`, `.revision`, `ct.cloudticon.com/contract=1`, `ct.cloudticon.com/version=<ct>`.
- **Obraz jest odtwarzalny**: stałe znaczniki czasu (epoka 0 albo `SOURCE_DATE_EPOCH`), posortowane wpisy tar, stałe uprawnienia, brak historii z datą. Ten sam pakiet i te same `--set` dają ten sam digest.
- Budowa i push bez Dockera, biblioteką Go (propozycja: `github.com/google/go-containerregistry`, decyzja budowniczego). Poświadczenia z `~/.docker/config.json` (zapisuje je `docker/login-action` z `GITHUB_TOKEN`). Binarka zostaje statyczna.
- README: nowa komenda w CLI reference i przykład workflow.

### 4.3 Kontrakt renderu v1 (kontroler ↔ obraz)

Kontrakt jest stabilny i wersjonowany: nowy kontroler musi renderować obrazy zbudowane starszym ct. Typy i stałe w jednym pakiecie Go (`pkg/rendercontract`), używanym przez `ct contract render` i przez kontroler.

**Wywołanie** (kontroler zawsze podaje argumenty jawnie):

```
/ct/ct contract render --contract 1 \
  --release-name <name> --namespace <ns> \
  --values /ct/values/values.yaml \    # zamontowane tylko do odczytu, może nie istnieć
  --package-ref <obraz>                # opcjonalne: trafia do adnotacji ct.cloudticon.com/package
```

Komenda czyta `/ct/package`, łączy wartości (4.2), renderuje z `--locked --offline` i zawsze kończy się wypisaniem koperty na stdout. Nic innego nie pisze na stdout. Na stderr może pisać, kontroler to ignoruje.

**Koperta** (linie tekstu, odporne na dzielenie długich linii przez runtime):

```
CT-RESULT 1 BEGIN sha256=<hex> bytes=<n>
<base64 gzip(payload JSON), w liniach po 4096 znaków>
CT-RESULT 1 END
```

`sha256` i `bytes` dotyczą zdekodowanego payloadu (JSON przed gzip). Kontroler odrzuca wynik, gdy brak `END`, suma się nie zgadza albo długość się nie zgadza (ucięty log).

**Payload v1:**

```json
{
  "contract": 1,
  "ct": "v0.1.0-beta.N",
  "ok": true,
  "files": [ { "name": "apps-v1-Deployment-web.yaml", "content": "<jeden obiekt YAML, deterministyczny, jak ct render>" } ],
  "diagnostics": [ { "...": "dokładnie format --error-format json" } ]
}
```

- `files`: jeden plik na obiekt, nazwy jak w `ct render`, posortowane po nazwie. Kontroler przyjmuje tylko nazwy z jednym segmentem ścieżki, pasujące do `^[A-Za-z0-9][A-Za-z0-9._-]*\.yaml$`, i pliki z dokładnie jednym obiektem (sprawdza każdy dokument YAML); inaczej `PolicyViolation`. `kustomization.yaml` (także `kustomization.yml`, `Kustomization`) z payloadu nie jest ani sprawdzany, ani publikowany: kontroler nie ufa mu i zapisuje w artefakcie własny `kustomization.yaml`, który ma tylko `resources` = sprawdzone pliki, posortowane.
- `ok: false` → `files` puste, `diagnostics` niepuste. Kod wyjścia 1.
- Kod wyjścia 0 przy `ok: true`, 1 przy błędzie renderu, inny przy awarii, gdy koperty może nie być.
- Limit: payload po gzip ≤ 4 MiB. Większy wynik to błąd renderu z nowym kodem diagnostyki (patrz 4.8), żeby nie oprzeć się o rotację logów kubeleta (zwykle 10 MiB).
- Termination message (4 KB) nie jest używany.
- Nowsze wersje kontraktu dodają pola. Kontroler wybiera wersję z etykiety obrazu nie mając dostępu do rejestru, więc **wersję czyta z koperty**. Kontroler zna zbiór obsługiwanych wersji i wersję nieznaną zgłasza w statusie (`ContractUnsupported`).

### 4.4 Zasób `CtRelease`

Grupa `ct.cloudticon.com`, wersja `v1alpha1`, rodzaj `CtRelease`, zasób namespace'owy. (Plik `Release` używany przez `ct render` to inny rodzaj w tej samej grupie i zostaje bez zmian).

```yaml
apiVersion: ct.cloudticon.com/v1alpha1
kind: CtRelease
metadata:
  name: meetme
  namespace: meetme
spec:
  image: ghcr.io/krs2k/meetme-ct:main-7b37f7c-1797846481 # {"$imagepolicy": "flux-system:meetme-ct"}
  pullSecretRef: { name: ghcr-pull }     # opcjonalne
  releaseName: meetme                    # domyślnie metadata.name
  values:                                # dowolny obiekt, opcjonalny
    server: { publicUrl: https://meetme.krs2k.dev }
  timeout: 2m                            # domyślnie 2m, maks. 10m
  suspend: false
status:
  observedGeneration: 3
  conditions:
    - type: Rendered       # True / False / Unknown (render w toku)
      reason: Rendered | RenderFailed | ImagePullFailed | ContractUnsupported | OutputInvalid | PolicyViolation | Timeout | IsolationBroken
      message: "main.ct:42:7 unknown-field: ..."
    - type: Applied        # Flux zastosował dokładnie ten artefakt
      reason: Applied | ApplyFailed | ApplyPending | NoKustomization
      message: "Kustomization meetme/meetme-ct: ..."
    - type: Ready          # Rendered=True i Applied=True dla bieżącego specu
  lastAttemptedImage: ghcr.io/krs2k/meetme-ct:main-...
  lastRenderedImage: ghcr.io/krs2k/meetme-ct@sha256:...   # imageID z poda
  ct: v0.1.0-beta.4                                        # z koperty
  artifact: { revision: "...", digest: "sha256:..." }
  diagnostics:                                             # pierwsze 20, posortowane
    - { code: unknown-field, file: main.ct, line: 42, column: 7, message: "..." }
```

- Namespace docelowy wyniku = namespace `CtRelease`. Inny namespace nie jest w MVP obsługiwany.
- Render rusza, gdy zmieni się `metadata.generation` (obraz, wartości, timeout) albo gdy poprzednia próba skończyła się błędem przejściowym (pull obrazu, timeout), z wykładniczym odstępem do 5 min. Błąd renderu (`RenderFailed`) nie jest powtarzany, dopóki spec się nie zmieni: ten sam obraz i wartości dadzą ten sam błąd.
- Wartości z `values` są widoczne w krs-infra i w zasobie, więc nie mogą być sekretami. Sekrety dalej idą przez Infisical.
- `Applied`: kontroler obserwuje Kustomizations w namespace `CtRelease`, których `spec.sourceRef` wskazuje `ExternalArtifact` tego zasobu, i porównuje ich `status.lastAppliedRevision` z `revision` artefaktu. Błąd stosowania (np. rola `ct-apply` odmawia rodzaju, health check nie przechodzi) jest więc widoczny w `CtRelease`, a nie tylko w Kustomization. Brak takiej Kustomization to `NoKustomization` (ostrzeżenie, nie błąd). Dzięki temu „nowy tag bez widocznego wyniku” nie może się zdarzyć po stronie kontrolera. Powiadomienia (Flux `Alert`) na krs nie są skonfigurowane i są poza MVP.
- Events dla każdej zmiany stanu (Normal `Rendered`, Warning z powodem błędu).

### 4.5 Kontroler `ct-controller`

- Binarka `cmd/ct-controller` w repo ct, controller-runtime, obraz `ghcr.io/cloudticon/ct-controller` wydawany przy tych samych tagach `v0.1.0-beta.N`. Manifesty instalacyjne (CRD, Deployment, RBAC, Service) w repo i jako zasób wydania.
- **Nie wykonuje kodu pakietu i nie stosuje manifestów.**
- Pętla dla `CtRelease`:
  1. Tworzy ConfigMap z wartościami (właściciel: `CtRelease`) i Job w namespace `CtRelease` (4.7).
  2. Czeka na koniec Joba albo `timeout`. Czyta logi poda, wycina kopertę, weryfikuje sumę i rozmiar.
  3. Z poda czyta `imageID` (digest faktycznie użytego obrazu). Nie potrzebuje więc dostępu do rejestru ani do sekretu pull.
  4. Sprawdza politykę (4.8) na obiektach.
  5. Zapisuje paczkę `tar.gz` (jeden plik na obiekt, nazwy jak w `ct render`, plus własny `kustomization.yaml` kontrolera, deterministyczny tar) w swoim magazynie i ustawia `ExternalArtifact` o nazwie `CtRelease` w tym samym namespace: `spec.sourceRef` → `CtRelease`, `status.artifact` z URL do własnego serwera HTTP, `revision`, `digest`, `size`, `lastUpdateTime`.
  6. Sprząta Job i ConfigMap (wynik w statusie, logi nie są potrzebne dalej).
- `revision` artefaktu: `<tag>@<digest obrazu>/values@sha256:<hash wartości>`. Ta sama para obraz + wartości daje ten sam digest artefaktu, więc Flux nie stosuje niczego ponownie bez potrzeby.
- Serwer HTTP artefaktów: Service `ct-controller` w `ct-system`, tylko do odczytu, tylko w klastrze, ścieżki z digestem (nie do zgadnięcia przypadkiem, ale bez autoryzacji, jak source-controller). NetworkPolicy wpuszcza ruch tylko z `flux-system`.
- Magazyn: `emptyDir`, bez stanu na dysku. Po każdym udanym renderze kontroler zapisuje „ostatni dobry” stan: digest obrazu w `status.lastRenderedImage` i wartości w ConfigMap `<name>-ct-last-good` (właściciel: `CtRelease`). Po restarcie najpierw renderuje ostatni dobry stan (przypięty digest + zapisane wartości), więc artefakt wraca nawet wtedy, gdy bieżący spec jest błędny, a potem próbuje bieżącego specu. Wynik jest deterministyczny, więc digest artefaktu się nie zmienia i Flux niczego nie stosuje ponownie. Do czasu zakończenia tych Jobów (np. po restarcie jedynego węzła krs) Flux nie może pobrać artefaktu i zgłasza błąd, ale klaster się nie zmienia. Poprzedni artefakt z 4.6 jest trzymany tylko w pamięci i po restarcie znika, co MVP akceptuje.
- Uprawnienia (ClusterRole): `ctreleases` i `/status` (get, list, watch, update), `externalartifacts` i `/status` (create, update, get, list, watch), `jobs` (create, delete, get, list, watch), `pods` (get, list, watch), `pods/log` (get), `configmaps` (create, update, delete, get), `kustomizations.kustomize.toolkit.fluxcd.io` (get, list, watch), `networkpolicies` (create, update, get, list; lista na żywo, bez cache, do sprawdzenia, czy inna NetworkPolicy nie otwiera podów renderu), `events` (create). **Bez dostępu do Secretów.**

### 4.6 Plan zmian na później (żeby go nie zablokować)

Kontroler przechowuje bieżący i poprzedni artefakt każdego `CtRelease`. Później można dodać: diff „było → będzie” w statusie, renderowanie dla gałęzi PR-a repo aplikacji, komentarz w PR-ze. Nic w MVP nie zależy od tego, jak ten plan będzie wyglądał.

### 4.7 Job renderujący (izolacja)

```yaml
spec:
  backoffLimit: 0
  activeDeadlineSeconds: <timeout>
  ttlSecondsAfterFinished: 300
  template:
    metadata:
      labels: { app.kubernetes.io/managed-by: ct-controller, ct.cloudticon.com/render: "true" }
    spec:
      restartPolicy: Never
      automountServiceAccountToken: false
      enableServiceLinks: false
      imagePullSecrets: [ { name: ghcr-pull } ]
      securityContext: { runAsNonRoot: true, runAsUser: 65532, runAsGroup: 65532, seccompProfile: { type: RuntimeDefault } }
      containers:
        - name: render
          image: <spec.image>
          imagePullPolicy: IfNotPresent
          args: [ --contract, "1", --release-name, <name>, --namespace, <ns>, --values, /ct/values/values.yaml ]
          securityContext: { readOnlyRootFilesystem: true, allowPrivilegeEscalation: false, capabilities: { drop: [ALL] } }
          resources: { requests: { cpu: 100m, memory: 128Mi }, limits: { cpu: "1", memory: 512Mi, ephemeral-storage: 16Mi } }
          volumeMounts: [ { name: values, mountPath: /ct/values, readOnly: true } ]
      volumes: [ { name: values, configMap: { name: <cm> } } ]
```

Plus NetworkPolicy w namespace `CtRelease` (tworzona przez kontroler), która dla podów z etykietą `ct.cloudticon.com/render: "true"` blokuje cały ruch wychodzący i przychodzący. Silnik ct sam ma już limity: stały zegar, ziarno `Math.random`, `DefaultTimeout`, limit pamięci, `--offline`.

### 4.8 Polityka wyniku

Kontroler przed wystawieniem artefaktu odrzuca wynik (`PolicyViolation`, nic nie trafia na klaster), gdy obiekt:

- ma `metadata.namespace` inny niż namespace `CtRelease`;
- jest cluster-scoped (rozpoznane przez discovery API);
- jest rodzaju `Secret` z danymi (to już robi `ct render`, kontroler sprawdza drugi raz).

To pierwsza linia. Druga to RBAC konta `ct-apply`, którym Flux stosuje wynik (4.9): rola tylko w namespace aplikacji, tylko na rodzaje z sekcji 3. Rozszerzenie listy rodzajów to zmiana roli w krs-infra, czyli świadoma decyzja w PR-ze.

Nowe stabilne kody diagnostyk w ct (dopisać do `pkg/diag/diag.go`, testy, `docs/diagnostics.md`, README, release notes): propozycja `render-output-too-large` (4.3). Powody w statusie `CtRelease` (`RenderFailed` itd.) to nie są kody diagnostyk ct, ale też są kontraktem API zasobu i opisuje je dokumentacja.

### 4.9 Repo GitOps (krs-infra) dla MeetMe

```
infrastructure/controllers/ct-controller.yaml     # instalacja kontrolera (manifest z wydania ct)
infrastructure/configs/flux-images/images.yaml    # + ImageRepository/ImagePolicy meetme-ct
infrastructure/configs/flux-images/receiver.yaml  # + meetme-ct w Receiver images
apps/meetme/
  kustomization.yaml       # namespace, sekrety, ct-release.yaml, ct-apply.yaml; bez rendered/ i images:
  ct-release.yaml          # CtRelease meetme (wartości z dzisiejszego values-krs-meetme.yaml)
  ct-apply.yaml            # SA ct-apply, Role + RoleBinding, Kustomization meetme-ct (sourceRef ExternalArtifact)
```

- Kustomization `meetme-ct` mieszka w namespace `meetme` (konto w `serviceAccountName` musi być w namespace Kustomization), `prune: true`, `wait: true`, `interval: 10m`.
- Znikają: `releases/krs/meetme.yaml`, `releases/krs/values-krs-meetme.yaml`, `vendor/github.com/krs2k/meetme`, `rendered/krs/meetme`, wpis `images:` w nakładce, ImagePolicy `meetme` (obraz aplikacji jedzie w obrazie pakietu).
- `ct-render.yml` dalej sprawdza pozostałe aplikacje.

### 4.10 Repo aplikacji (meetme)

W jobie `image` w `.github/workflows/ci.yml`, po pushu obrazu aplikacji:

1. instalacja ct w wersji z `ct.lock` (z sumą sha256);
2. `docker/login-action` do ghcr z `GITHUB_TOKEN` (`packages: write`), już jest;
3. `ct build . --image ghcr.io/krs2k/meetme-ct --tag <ten sam tag> --set image=ghcr.io/krs2k/meetme:<tag> --push`.

Obraz pakietu musi trafić do rejestru po obrazie aplikacji, żeby render nie wskazał obrazu, którego jeszcze nie ma.

### 4.11 Wycofanie i hotfix

- Wycofanie: `flux suspend image update apps`, ustawić w `CtRelease.spec.image` poprzedni tag, commit. To ten sam model co dziś przy obrazach.
- Hotfix obrazu aplikacji bez nowego pakietu: `values.image` w `CtRelease`.
- Wycofanie całego pilota: przywrócić w `apps/meetme` `rendered/krs/meetme` i stare pliki z historii, usunąć `ct-apply.yaml` i `ct-release.yaml` (z adnotacją przeciw prune, patrz 4.13).

### 4.12 Kolejność wydania

Pilot wymaga wydania ct, bo binarka w obrazie pakietu musi być wersją z `ct.lock`, a `v0.1.0-beta.4` nie ma `ct build` ani `ct contract render`. Tagi tworzy tylko właściciel, a jedyny dozwolony kształt to `v0.1.0-beta.N`, więc pilot nie używa buildów deweloperskich:

1. Implementacja i e2e na kind na gałęzi (bez tagu).
2. Właściciel tworzy `v0.1.0-beta.5` (albo kolejny numer). Wydanie zawiera binarki ct z sumami sha256 (jak dziś), obraz `ghcr.io/cloudticon/ct-controller:v0.1.0-beta.5` i manifest instalacyjny.
3. Dopiero potem kroki w krs-infra i meetme (w meetme `ct lock` podbija `ct.lock` do nowej wersji, ostatni raz wymuszony przez wydanie ct).

Obraz kontrolera jest publiczny, tak jak repo `cloudticon/ct` i jego wydania, więc `ct-system` nie potrzebuje sekretu pull.

### 4.13 Migracja MeetMe bez przestoju

Obiekty MeetMe są dziś w inwentarzu Kustomization `apps`. Gdyby po prostu zniknęły z `apps`, Flux by je usunął. Kolejność (każdy krok to osobny commit):

1. Kontroler zainstalowany, `CtRelease meetme` i Kustomization `meetme-ct` dodane z **`suspend: true`** na Kustomization. Kontroler renderuje, a artefakt porównujemy z `kustomize build apps/meetme` (obiekty z `rendered/`): mają być identyczne poza adnotacjami pochodzenia (`dyff`, jak w poprzednim pilocie).
2. Adnotacja `kustomize.toolkit.fluxcd.io/prune: disabled` na obiektach MeetMe w `apps` (patch w nakładce).
3. Usunięcie `rendered/krs/meetme` z `apps` (obiekty zostają na klastrze) i zdjęcie `suspend` z `meetme-ct`. Ten sam field manager (kustomize-controller) przejmuje obiekty server-side apply bez zmiany specyfikacji, więc pody się nie restartują.
4. Sprzątanie: usunięcie starych plików i `images:`. Adnotacja znika sama, bo artefakt jej nie ma.

Cały ten ciąg najpierw próbujemy na kind (4.14).

### 4.14 Testy

- Jednostkowe w ct: `ct build` (odtwarzalny digest, zawartość warstwy, `--set`, odmowa bez locka), `pkg/rendercontract` (koperta: zapis, odczyt, ucięcie, zła suma, za duży wynik), `ct contract render` (golden, w tym błąd z plikiem i linią), łączenie wartości (pakiet < build < release).
- Kontroler: testy reconcile na fake kliencie controller-runtime (tabele: sukces, błąd renderu, `Applied` z Kustomization, odtworzenie ostatniego dobrego stanu po restarcie, timeout, ucięta koperta, nieznany kontrakt, naruszenie polityki, brak zmiany przy tym samym specu), serwer artefaktów.
- E2E na kind, wyłącznie z osobnym `KUBECONFIG` i `--context kind-ct-test`: lokalny rejestr, Flux `v2.10.2`, kontroler, `ct build` przykładowego pakietu, `CtRelease`, Kustomization z `ExternalArtifact`, sprawdzenie obiektów; błąd renderu nie zmienia klastra; NetworkPolicy faktycznie blokuje ruch Joba (w kind z CNI, które ją egzekwuje); próba migracji z 4.13.
- Kontrola z `AGENTS.md` (gofmt, vet, `go test -race`, build) dla każdej zmiany.

## 5. Rozważone podejścia

**Jak wynik trafia na klaster** (wybór właściciela: przez `ExternalArtifact`, bez gita):

| Podejście | Za | Przeciw |
|---|---|---|
| Kontroler commituje `rendered/` na `main` | diff w historii, `git revert` | drugi commit w łańcuchu, kontroler z kluczem do repo, check CI bez dostępu do obrazów |
| **Kontroler wystawia `ExternalArtifact`, Flux stosuje** | szybciej, kontroler bez klucza, wąskie konto Fluxa | brak manifestów w gicie (plan zmian później) |
| Kontroler otwiera PR (App albo workflow) | przegląd przed wdrożeniem | klucz Fluxa nie umie otworzyć PR-a; nowy sekret albo obejścia; niepotrzebne teraz |

**Gdzie kontroler** (wybór właściciela: repo ct):

| Podejście | Za | Przeciw |
|---|---|---|
| **To samo repo co ct** | jeden kontrakt, jedne testy, e2e obu końców w jednym PR-ze | cięższe zależności, drugi artefakt wydania |
| Osobne repo | niezależne wydania | zgrywanie kontraktu między repo |
| Bez obrazu pakietu (kontroler pobiera z gita) | CI aplikacji bez zmian | token do repo aplikacji w klastrze, wersja ct z zewnątrz: łamie powody całego kierunku |

**Kto otwiera PR** (pytanie zamknięte decyzją „prosto na klaster”, wróci przy planie zmian).

## 6. Decyzje właściciela

- Na start bez PR-ów: push w repo aplikacji od razu zmienia klaster.
- Bez manifestów w gicie; plan zmian do przeglądu jest celem na później.
- Pilot: MeetMe; potem Pagi.
- Kontroler w repo ct.
- Wcześniej ustalone (z briefu): obraz pakietu z własnym ct, obraz aplikacji zapisany w pakiecie z możliwością nadpisania w wartościach, `CtRelease` deklarowany w repo GitOps i podbijany automatyzacją obrazów Fluxa, Job szczelnie zamknięty, wynik przez stdout z kopertą i sumą kontrolną, stabilny wersjonowany kontrakt, ograniczenie rodzajów i namespace'ów, błędy renderu w statusie, najpierw Flux.

## 7. Decyzje projektanta (do sprawdzenia przez właściciela)

- `ExternalArtifact` serwowany przez sam kontroler (`emptyDir`, re-render po restarcie).
- Warunek `Applied` z obserwacji Kustomization; `Ready` = wyrenderowane i zastosowane.
- Ostatni dobry render odtwarzany po restarcie z digestu i ConfigMap, bez PVC.
- Obraz kontrolera publiczny; pilot dopiero po wydaniu `v0.1.0-beta.N` przez właściciela.
- Kontroler bez dostępu do Secretów: digest z `imageID` poda, wersja kontraktu z koperty.
- Wartości tylko w `spec.values` (bez `valuesFrom`) w MVP.
- Wartości czasu budowy przez `ct build --set`, kolejność: pakiet < build < `CtRelease`.
- Limit wyniku 4 MiB po gzip, nowy kod `render-output-too-large`.
- Nazwy: `CtRelease` w `ct.cloudticon.com/v1alpha1`, `ct-controller` w namespace `ct-system`, `ct build`, `ct contract render`, `pkg/rendercontract`.
- Drugi obraz (Pagi `admin`): marker `$imagepolicy` w `CtRelease.spec.values` (poza MVP).

## 8. Zostawione budowniczemu

- Biblioteka OCI i sposób generowania CRD (ręcznie albo `controller-gen` jako narzędzie deweloperskie).
- Układ pakietów kontrolera (`internal/controller`, `api/v1alpha1`).
- Workflow wydania obrazu kontrolera i manifestu instalacyjnego (tag tworzy właściciel).
- Czy `--ct-binary` (inna platforma) wchodzi do MVP.

## 9. Do sprawdzenia przed wdrożeniem

- Czy Flux `v2.10.2` wymaga bramki funkcji (feature gate) w kustomize-controller, żeby przyjmować `ExternalArtifact` jako źródło (w Fluksie 2.7 była wymagana). Sprawdzić na kind; jeśli tak, patch w `clusters/krs/flux-system/kustomization.yaml`.
- Czy kubelet k3s składa z powrotem linie dzielone przez containerd (koperta i tak dzieli payload na linie po 4096 znaków, więc to tylko zapas).
- Czy kube-router w k3s na krs egzekwuje NetworkPolicy dla egress (domyślnie tak).
- Czas od pushu do zmiany na klastrze w pilocie.
