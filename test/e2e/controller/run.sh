#!/usr/bin/env bash
# End-to-end test of ct build + ct-controller + Flux on a disposable kind
# cluster. Manual, not part of `go test ./...`. See README.md next to it.
#
#   export KUBECONFIG="$(mktemp -d)/kind-ct.yaml"   # never ~/.kube/config
#   test/e2e/controller/run.sh
#
# Needs docker, go, kind, kubectl and flux (v2.10.2) on PATH. E2E_KEEP=1 keeps
# the cluster (and stops at the first failure with it intact) for debugging.
set -euo pipefail

CLUSTER=ct-test
CTX=kind-ct-test
FLUX_VERSION=v2.10.2
# The default node image of kind v0.33.0.
NODE_IMAGE=kindest/node:v1.37.0@sha256:a1ed56cfb0e7b93589bdf97c8cd566405a265939e3620fc4f5de89adff580ae5
AGNHOST=registry.k8s.io/e2e-test-images/agnhost:2.53
# The image of the e2e package (testdata/pkg/values.json); also the node's sandbox image.
APP_IMAGE=registry.k8s.io/pause:3.10
# Calico enforces NetworkPolicy with iptables. kindnet's own NetworkPolicy
# support needs nftables queues (CONFIG_NFT_QUEUE), which some CI kernels lack.
CALICO_VERSION=v3.31.2
CALICO_SHA256=c74c5a073af478dc841c909de708bd93242d685a6543616638c8f81b5d8daa71
REG_PORT=5001
PKG_REPO=localhost:${REG_PORT}/e2e-ct
CONTROLLER_IMAGE=localhost:${REG_PORT}/ct-controller:e2e

HERE=$(cd "$(dirname "$0")" && pwd -P)
ROOT=$(cd "$HERE/../../.." && pwd -P)
DATA=$HERE/testdata

say() { printf '\n=== %s\n' "$*"; }
pass() { printf 'PASS: %s\n' "$*"; }
die() { printf 'ERROR: %s\n' "$*" >&2; exit 1; }

# ---------------------------------------------------------------- safety ----
# Never touch a real cluster: KUBECONFIG must be one file in a temporary
# directory, and its current context must be the kind cluster of this test.
[ -n "${KUBECONFIG:-}" ] || die 'KUBECONFIG is not set; run: export KUBECONFIG="$(mktemp -d)/kind-ct.yaml"'
case "$KUBECONFIG" in *:*) die "KUBECONFIG must be a single file, got $KUBECONFIG" ;; esac
kc_dir=$(cd "$(dirname "$KUBECONFIG")" 2>/dev/null && pwd -P) || die "the directory of KUBECONFIG ($KUBECONFIG) does not exist"
in_tmp=false
for t in "${TMPDIR:-/tmp}" /tmp; do
  t=$(cd "$t" 2>/dev/null && pwd -P) || continue
  case "$kc_dir/" in "$t"/?*) in_tmp=true ;; esac
done
$in_tmp || die "KUBECONFIG ($KUBECONFIG) is not in a temporary directory; run: export KUBECONFIG=\"\$(mktemp -d)/kind-ct.yaml\""
[ "$(cd "$kc_dir" && pwd -P)/$(basename "$KUBECONFIG")" != "$(cd ~ && pwd -P)/.kube/config" ] || die "KUBECONFIG points at ~/.kube/config"

for tool in docker go kind kubectl flux; do
  command -v "$tool" >/dev/null || die "$tool is not on PATH"
done
flux version --client 2>/dev/null | grep -q "flux: ${FLUX_VERSION}" || die "flux CLI ${FLUX_VERSION} is required, got: $(flux version --client 2>/dev/null)"

check_context() {
  local cur
  cur=$(kubectl config current-context 2>/dev/null || true)
  [ "$cur" = "$CTX" ] || die "kubectl config current-context is '$cur', not $CTX; refusing to run"
}
if [ -s "$KUBECONFIG" ]; then
  check_context
fi
if kind get clusters 2>/dev/null | grep -qx "$CLUSTER"; then
  die "a kind cluster named $CLUSTER already exists; delete it first: kind delete cluster --name $CLUSTER --kubeconfig \"\$KUBECONFIG\""
fi

k() { kubectl --context "$CTX" "$@"; }

WORK=$(mktemp -d "${TMPDIR:-/tmp}/ct-e2e.XXXXXX")
REGISTRY_PID=
cluster_created=false
cleanup() {
  local code=$?
  if [ -n "$REGISTRY_PID" ]; then kill "$REGISTRY_PID" 2>/dev/null || true; fi
  if $cluster_created && [ "${E2E_KEEP:-}" != 1 ]; then
    kind delete cluster --name "$CLUSTER" --kubeconfig "$KUBECONFIG" >/dev/null 2>&1 || true
    echo "deleted kind cluster $CLUSTER"
  elif $cluster_created; then
    echo "E2E_KEEP=1: cluster $CLUSTER kept; delete it with: kind delete cluster --name $CLUSTER --kubeconfig \"$KUBECONFIG\""
  fi
  rm -rf "$WORK"
  exit "$code"
}
trap cleanup EXIT

# dump prints what is needed to understand a failure.
dump() {
  echo "--- CtReleases"; k get ctrelease -A -o yaml 2>&1 | sed -n '/^  status:/,/^- apiVersion/p' | head -150 || true
  echo "--- ExternalArtifacts"; k get externalartifacts -A -o wide 2>&1 || true
  echo "--- Kustomizations"; k get kustomizations -A -o yaml 2>&1 | grep -A40 '^  status:' | head -150 || true
  echo "--- Jobs and pods"; k get jobs,pods -A -o wide 2>&1 | grep -v kube-system || true
  echo "--- ct-controller logs"; k logs -n ct-system deploy/ct-controller --tail=60 2>&1 || true
  echo "--- kustomize-controller logs"; k logs -n flux-system deploy/kustomize-controller --tail=40 2>&1 || true
}
fail() {
  printf 'FAIL: %s\n' "$*" >&2
  dump >&2
  exit 1
}

# wait_for <seconds> <description> <command...> polls the command every 2 s.
wait_for() {
  local timeout=$1 what=$2 start
  shift 2
  start=$(date +%s)
  until "$@" >/dev/null 2>&1; do
    if [ $(($(date +%s) - start)) -ge "$timeout" ]; then
      fail "timed out after ${timeout}s waiting for: $what"
    fi
    sleep 2
  done
}

now() { date +%s.%N; }
since() { awk -v a="$1" -v b="$(now)" 'BEGIN { printf "%.1f", b - a }'; }

# cond <kind/name> <namespace> <type> [field] prints a condition field.
cond() { k get "$1" -n "$2" -o jsonpath="{.status.conditions[?(@.type==\"$3\")].${4:-status}}"; }

# release_ready <name> <namespace>: Ready=True for the current generation.
release_ready() {
  local gen
  gen=$(k get ctrelease "$1" -n "$2" -o jsonpath='{.metadata.generation}')
  [ "$(cond "ctrelease/$1" "$2" Ready)" = True ] && [ "$(cond "ctrelease/$1" "$2" Ready observedGeneration)" = "$gen" ]
}
release_rendered_reason() {
  local gen
  gen=$(k get ctrelease "$1" -n "$2" -o jsonpath='{.metadata.generation}')
  [ "$(cond "ctrelease/$1" "$2" Rendered observedGeneration)" = "$gen" ] && [ "$(cond "ctrelease/$1" "$2" Rendered reason)" = "$3" ]
}
ks_ready() { [ "$(cond "kustomization/$1" "$2" Ready)" = True ]; }
ks_ready_at() {
  ks_ready "$1" "$2" && [ "$(k get kustomization "$1" -n "$2" -o jsonpath='{.status.lastAppliedRevision}')" = "$3" ]
}
ks_handled() {
  ks_ready "$1" "$2" && [ "$(k get kustomization "$1" -n "$2" -o jsonpath='{.status.lastHandledReconcileAt}')" = "$3" ]
}
gone() { [ -z "$(k get "$@" -o name 2>/dev/null)" ]; }
exists() { k get "$@" >/dev/null 2>&1; }

# ----------------------------------------------------------------- build ----
say "build ct, ct-controller and the local registry"
CT_VERSION=$(sed -n 's/^ *"ct": *"\([^"]*\)".*/\1/p' "$DATA/pkg/ct.lock")
[ -n "$CT_VERSION" ] || die "no ct version in $DATA/pkg/ct.lock"
(cd "$ROOT" && CGO_ENABLED=0 go build -ldflags="-s -w -X github.com/cloudticon/ct/internal/cli.version=$CT_VERSION" -o "$WORK/ct" ./cmd/ct)
mkdir -p "$WORK/image"
(cd "$ROOT" && CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -ldflags="-s -w -X main.version=e2e" -o "$WORK/image/ct-controller" ./cmd/ct-controller)
# The registry is go-containerregistry's in-process registry (the version in
# go.mod), so the test pulls nothing from Docker Hub for it.
(cd "$ROOT" && go build -o "$WORK/crane" github.com/google/go-containerregistry/cmd/crane)
echo "ct $CT_VERSION built from $ROOT"

if curl -fsS --noproxy '*' -m 2 "http://127.0.0.1:${REG_PORT}/v2/" >/dev/null 2>&1; then
  die "port $REG_PORT is already in use"
fi
"$WORK/crane" registry serve --address "0.0.0.0:${REG_PORT}" >"$WORK/registry.log" 2>&1 &
REGISTRY_PID=$!
wait_for 20 "the local registry" curl -fsS --noproxy '*' -m 2 "http://127.0.0.1:${REG_PORT}/v2/"

docker build -q -f "$ROOT/Dockerfile.controller" -t "$CONTROLLER_IMAGE" "$WORK/image" >/dev/null

# Package images: t1 the package, t2 the broken package, t3 the package with
# build-time values (replicas from the build, message overridden by the CtRelease).
T1=$("$WORK/ct" build "$DATA/pkg" --image "$PKG_REPO" --tag t1 --push)
T2=$("$WORK/ct" build "$DATA/pkg-broken" --image "$PKG_REPO" --tag t2 --push)
T3=$("$WORK/ct" build "$DATA/pkg" --image "$PKG_REPO" --tag t3 --set replicas=2 --set message="from the build" --push)
T1_DIGEST=${T1#*@}
echo "t1 = $T1"; echo "t2 = $T2"; echo "t3 = $T3"

# --------------------------------------------------------------- cluster ----
say "create kind cluster $CLUSTER"
cat >"$WORK/kind.yaml" <<'EOF'
kind: Cluster
apiVersion: kind.x-k8s.io/v1alpha4
containerdConfigPatches:
  # localhost:5001 is redirected to the registry on the host (hosts.toml below).
  # restrict_oom_score_adj lets containerd run where the node cannot lower
  # oom_score_adj (CI sandboxes without CAP_SYS_RESOURCE); harmless elsewhere.
  - |-
    [plugins."io.containerd.grpc.v1.cri"]
      restrict_oom_score_adj = true
    [plugins."io.containerd.grpc.v1.cri".registry]
      config_path = "/etc/containerd/certs.d"
networking:
  disableDefaultCNI: true       # Calico, below
  podSubnet: 192.168.0.0/16     # Calico's default pool
kubeadmConfigPatches:
  # Kubernetes 1.35+ refuses cgroup v1 hosts by default; allow them.
  - |
    kind: KubeletConfiguration
    failCgroupV1: false
EOF
cluster_created=true
kind create cluster --name "$CLUSTER" --kubeconfig "$KUBECONFIG" --image "$NODE_IMAGE" --config "$WORK/kind.yaml"
check_context

# The nodes reach the host registry through the gateway of the kind network.
REG_HOST=${E2E_REGISTRY_HOST:-$(docker network inspect kind -f '{{range .IPAM.Config}}{{.Gateway}} {{end}}' | tr ' ' '\n' | grep -m1 '\.')}
[ -n "$REG_HOST" ] || die "no IPv4 gateway on the kind network; set E2E_REGISTRY_HOST"
for node in $(kind get nodes --name "$CLUSTER"); do
  for reg in "localhost:${REG_PORT}" ghcr.io registry.k8s.io quay.io; do
    docker exec "$node" mkdir -p "/etc/containerd/certs.d/$reg"
    printf '[host."http://%s:%s"]\n  capabilities = ["pull", "resolve"]\n' "$REG_HOST" "$REG_PORT" |
      docker exec -i "$node" cp /dev/stdin "/etc/containerd/certs.d/$reg/hosts.toml"
  done
done
echo "nodes pull localhost:${REG_PORT}, ghcr.io, registry.k8s.io and quay.io from http://${REG_HOST}:${REG_PORT}"

say "copy images into the local registry"
# The nodes have no way out of the kind network (in CI sandboxes no proxy
# either), and kind load fails for multi-platform images with docker's
# containerd image store. So every image the cluster needs is copied, linux/amd64
# only, into the local registry, and containerd on the nodes uses it as a
# mirror of ghcr.io, registry.k8s.io and quay.io (hosts.toml above).
curl -fsSL -o "$WORK/calico.yaml" "https://raw.githubusercontent.com/projectcalico/calico/${CALICO_VERSION}/manifests/calico.yaml"
echo "${CALICO_SHA256}  $WORK/calico.yaml" | sha256sum -c --quiet - || die "calico.yaml ${CALICO_VERSION} does not match its pinned sha256"
# One node: no encapsulation (the IPIP module may be missing in CI kernels).
sed -i '/name: CALICO_IPV4POOL_IPIP/{n;s/"Always"/"Never"/}' "$WORK/calico.yaml"
flux install --version="$FLUX_VERSION" --components=source-controller,kustomize-controller --export >"$WORK/flux.yaml"
images=$(sed -n 's/^ *image: *//p' "$WORK/flux.yaml" | sort -u)
images="$images $(sed -n 's/^ *image: *//p' "$WORK/calico.yaml" | sort -u)"
for img in $images $AGNHOST $APP_IMAGE; do
  "$WORK/crane" copy --platform linux/amd64 "$img" "localhost:${REG_PORT}/${img#*/}" >/dev/null 2>&1 ||
    die "could not copy $img into the local registry"
  echo "mirrored $img"
done
docker push -q "$CONTROLLER_IMAGE" >/dev/null
echo "pushed $CONTROLLER_IMAGE"

say "install Calico $CALICO_VERSION"
k apply -f "$WORK/calico.yaml" >/dev/null
k -n kube-system rollout status daemonset/calico-node --timeout=240s
k wait node --all --for condition=Ready --timeout=120s >/dev/null
k -n kube-system rollout status deployment/coredns --timeout=120s

say "install Flux $FLUX_VERSION"
k apply -f "$WORK/flux.yaml" >/dev/null
# Flux v2.10.2 kustomize-controller refuses an ExternalArtifact sourceRef unless
# the gate is on ("can't access 'ExternalArtifact/<ns>/<name>', ExternalArtifact
# feature gate is disabled", reason AccessDenied, Stalled). Measured with this
# test; docs/ct-controller.md says how to set it in a cluster repository.
# E2E_NO_FEATURE_GATE=1 skips the patch to see that failure again.
if [ "${E2E_NO_FEATURE_GATE:-}" != 1 ]; then
  k -n flux-system patch deployment kustomize-controller --type json \
    -p '[{"op":"add","path":"/spec/template/spec/containers/0/args/-","value":"--feature-gates=ExternalArtifact=true"}]' >/dev/null
fi
k -n flux-system rollout status deploy/source-controller --timeout=180s
k -n flux-system rollout status deploy/kustomize-controller --timeout=180s
echo "kustomize-controller args: $(k -n flux-system get deploy kustomize-controller -o jsonpath='{.spec.template.spec.containers[0].args}')"

say "install ct-controller (kubectl apply -k deploy/controller)"
k apply -k "$ROOT/deploy/controller" >/dev/null
k -n ct-system set image deploy/ct-controller "controller=$CONTROLLER_IMAGE" >/dev/null
k -n ct-system rollout status deploy/ct-controller --timeout=180s

# ------------------------------------------------------------ assertions ----
say "1. CtRelease t1 -> Ready=True within 120 s, objects in the namespace"
k create namespace e2e >/dev/null
k apply -f "$DATA/ct-apply.yaml" >/dev/null
start=$(now)
k apply -f "$DATA/ctrelease.yaml" >/dev/null
deadline=$(($(date +%s) + 120))
until release_ready app e2e; do
  if [ "$(date +%s)" -ge "$deadline" ]; then
    # 2. Feature gate: when the Kustomization does not take the
    # ExternalArtifact, show why before failing.
    echo "--- Kustomization app-ct conditions (feature gate check)"
    k get kustomization app-ct -n e2e -o jsonpath='{range .status.conditions[*]}{.type}={.status} {.reason}: {.message}{"\n"}{end}' || true
    fail "CtRelease app is not Ready within 120 s"
  fi
  sleep 2
done
t_first=$(since "$start")
for o in deployment/app service/app configmap/app-config; do
  exists "$o" -n e2e || fail "$o is missing in namespace e2e"
done
[ "$(k get configmap app-config -n e2e -o jsonpath='{.data.message}')" = "from the CtRelease" ] ||
  fail "configmap app-config: spec.values of the CtRelease did not win"
pass "Ready=True after ${t_first}s; deployment, service and configmap exist"

say "2. Flux feature gate for ExternalArtifact"
REV1=$(k get externalartifact app -n e2e -o jsonpath='{.status.artifact.revision}')
ks_ready_at app-ct e2e "$REV1" || fail "Kustomization app-ct did not apply $REV1"
pass "kustomize-controller ${FLUX_VERSION} with --feature-gates=ExternalArtifact=true applied ExternalArtifact app ($REV1)"

LAST_RENDERED=$(k get ctrelease app -n e2e -o jsonpath='{.status.lastRenderedImage}')
[ "$LAST_RENDERED" = "$PKG_REPO@$T1_DIGEST" ] ||
  fail "status.lastRenderedImage is '$LAST_RENDERED', want the manifest digest $PKG_REPO@$T1_DIGEST"
pass "status.lastRenderedImage is the pushed manifest digest ($LAST_RENDERED)"

say "3. t2 (broken package) -> RenderFailed with main.ct:<line>, cluster unchanged"
rv() { k get deployment/app service/app configmap/app-config -n e2e -o jsonpath='{range .items[*]}{.kind}/{.metadata.name}={.metadata.resourceVersion} {end}'; }
before=$(rv)
k patch ctrelease app -n e2e --type merge -p "{\"spec\":{\"image\":\"$PKG_REPO:t2\"}}" >/dev/null
wait_for 120 "Rendered=False/RenderFailed for t2" release_rendered_reason app e2e RenderFailed
msg=$(cond ctrelease/app e2e Rendered message)
echo "Rendered message: $msg"
case "$msg" in *main.ct:11:*) ;; *) fail "RenderFailed message does not point at main.ct:11: $msg" ;; esac
diag=$(k get ctrelease app -n e2e -o jsonpath='{.status.diagnostics[0].file}:{.status.diagnostics[0].line} {.status.diagnostics[0].code}')
[ "$diag" = "main.ct:11 unknown-values-key" ] || fail "status.diagnostics[0] is '$diag'"
[ "$(cond ctrelease/app e2e Ready)" != True ] || fail "Ready is True for a spec that does not render"
sleep 10
[ "$(rv)" = "$before" ] || fail "objects changed after a failed render: before '$before', after '$(rv)'"
[ "$(k get externalartifact app -n e2e -o jsonpath='{.status.artifact.revision}')" = "$REV1" ] || fail "the artifact changed after a failed render"
pass "RenderFailed ($diag), resourceVersions unchanged: $before"

say "5. controller restart with a broken current spec -> last good artifact is back"
# Remove the package images from the node so the restore must pull the pinned
# repo@digest reference from the registry.
for node in $(kind get nodes --name "$CLUSTER"); do
  for id in $(docker exec "$node" crictl images | awk -v r="$PKG_REPO" '$1 == r { print $3 }' | sort -u); do
    docker exec "$node" crictl rmi "$id" >/dev/null 2>&1 || true
  done
done
# node_has_t1 prints the node's image line for t1's digest (crictl shortens it).
node_has_t1() {
  docker exec "$CLUSTER-control-plane" crictl images --digests |
    awk -v r="$PKG_REPO" -v d="${T1_DIGEST#sha256:}" '$1 == r && index(d, $3) == 1'
}
[ -z "$(node_has_t1)" ] || fail "could not remove $PKG_REPO@$T1_DIGEST from the node before the restart"
k delete pod -n ct-system -l app.kubernetes.io/name=ct-controller --wait=true >/dev/null
restart=$(now)
k -n ct-system rollout status deploy/ct-controller --timeout=120s >/dev/null
restored() { k get events -n e2e --field-selector involvedObject.kind=CtRelease,involvedObject.name=app,reason=Restored -o name | grep -q .; }
wait_for 120 "a Restored event on CtRelease app" restored
[ "$(k get externalartifact app -n e2e -o jsonpath='{.status.artifact.revision}')" = "$REV1" ] || fail "the restored artifact is not $REV1"
token=$(date +%s)
k annotate kustomization app-ct -n e2e --overwrite "reconcile.fluxcd.io/requestedAt=$token" >/dev/null
wait_for 120 "Kustomization app-ct to download and apply the restored artifact" ks_handled app-ct e2e "$token"
ks_ready_at app-ct e2e "$REV1" || fail "Kustomization app-ct is not at $REV1 after the restore"
[ -n "$(node_has_t1)" ] || fail "the node has no $PKG_REPO image at $T1_DIGEST after the restore"
wait_for 60 "RenderFailed again for the current spec" release_rendered_reason app e2e RenderFailed
[ "$(rv)" = "$before" ] || fail "objects changed after the restart"
pass "artifact $REV1 restored $(since "$restart")s after the restart (pulled $PKG_REPO@$T1_DIGEST); Kustomization Ready; objects unchanged"

say "8. patch the tag (t3) -> Ready=True"
start=$(now)
k patch ctrelease app -n e2e --type merge -p "{\"spec\":{\"image\":\"$PKG_REPO:t3\"}}" >/dev/null
wait_for 180 "Ready=True for t3" release_ready app e2e
T_PATCH=$(since "$start")
[ "$(k get deployment app -n e2e -o jsonpath='{.spec.replicas}')" = 2 ] || fail "replicas from the build values (2) not applied"
[ "$(k get configmap app-config -n e2e -o jsonpath='{.data.message}')" = "from the CtRelease" ] || fail "spec.values did not win over the build values"
pass "Ready=True ${T_PATCH}s after kubectl patch; replicas=2 from ct build --set, message from spec.values"

say "4. NetworkPolicy closes render pods in both directions"
CTRL_IP=$(k get service ct-controller -n ct-system -o jsonpath='{.spec.clusterIP}')
API_IP=$(k get service kubernetes -n default -o jsonpath='{.spec.clusterIP}')
# connect_pod <name> <render label: true|false> <ip:port> prints Succeeded or Failed.
connect_pod() {
  local labels=()
  [ "$2" = true ] && labels=(--labels ct.cloudticon.com/render=true)
  k run "$1" -n e2e --image "$AGNHOST" --image-pull-policy IfNotPresent --restart Never "${labels[@]}" \
    --command -- /agnhost connect --timeout 5s "$3" >/dev/null
  wait_for 60 "pod $1 to finish" pod_done "$1"
  k get pod "$1" -n e2e -o jsonpath='{.status.phase}'
}
pod_done() { case "$(k get pod "$1" -n e2e -o jsonpath='{.status.phase}')" in Succeeded | Failed) return 0 ;; esac; return 1; }
expect_connect() {
  local got
  got=$(connect_pod "$1" "$2" "$3")
  [ "$got" = "$4" ] || { k logs "$1" -n e2e >&2 || true; fail "pod $1 (render=$2) to $3: $got, want $4"; }
  echo "  $1 (render=$2) -> $3: $got"
}
expect_connect np-closed-controller true "$CTRL_IP:9090" Failed
expect_connect np-closed-outside true "$REG_HOST:$REG_PORT" Failed
expect_connect np-closed-api true "$API_IP:443" Failed
expect_connect np-open-outside false "$REG_HOST:$REG_PORT" Succeeded
expect_connect np-open-api false "$API_IP:443" Succeeded
# Ingress: a server with the render label is unreachable, without it reachable.
for s in closed open; do
  labels=()
  [ $s = closed ] && labels=(--labels ct.cloudticon.com/render=true)
  k run "np-server-$s" -n e2e --image "$AGNHOST" --image-pull-policy IfNotPresent --restart Never "${labels[@]}" \
    --command -- /agnhost netexec --http-port 8080 >/dev/null
done
k wait pod/np-server-closed pod/np-server-open -n e2e --for condition=Ready --timeout 60s >/dev/null
expect_connect np-in-closed false "$(k get pod np-server-closed -n e2e -o jsonpath='{.status.podIP}'):8080" Failed
expect_connect np-in-open false "$(k get pod np-server-open -n e2e -o jsonpath='{.status.podIP}'):8080" Succeeded
k delete pod -n e2e -l run --wait=false >/dev/null
pass "render-labelled pods reach neither the controller, the API nor the host, and nothing reaches them; unlabelled pods do"

say "6. delete the CtRelease -> no ExternalArtifact, Jobs or ConfigMaps"
k delete ctrelease app -n e2e --timeout 120s >/dev/null
wait_for 60 "ExternalArtifact app to be deleted" gone externalartifact app -n e2e
wait_for 60 "render Jobs to be deleted" gone jobs -n e2e -l ct.cloudticon.com/ctrelease=app
wait_for 60 "ConfigMaps of the release to be deleted" gone configmaps -n e2e -l ct.cloudticon.com/ctrelease=app
pass "ExternalArtifact, Jobs and ConfigMaps of CtRelease app are gone"

say "7. migration from a Git-rendered Kustomization (spec 4.13)"
k create namespace e2e-mig >/dev/null
"$WORK/ct" render "$DATA/migration/releases" -o "$WORK/rendered" --locked --offline --annotate-source >/dev/null
flux push artifact "oci://localhost:${REG_PORT}/e2e-rendered:v1" --path "$WORK/rendered/mig" \
  --source e2e --revision "v1@sha1:0000000000000000000000000000000000000001" --insecure-registry >/dev/null
sed "s|REGISTRY|${REG_HOST}:${REG_PORT}|" "$DATA/migration/apps.yaml" | k apply -f - >/dev/null
wait_for 180 "Kustomization apps (ct render output) Ready" ks_ready apps flux-system
k -n e2e-mig rollout status deployment/mig --timeout=120s >/dev/null
# state is what must not change in the takeover: the Deployment's uid, spec
# and rollout revision, its ReplicaSets and pods (uid and restarts).
# metadata.generation is printed but not compared: the Deployment registry
# bumps it on every annotation change, and steps 2 and 4 add and remove the
# prune annotation (spec 4.13), so it goes up by 2 with no rollout.
state() {
  k get deployment mig -n e2e-mig -o jsonpath='{.metadata.uid} rev={.metadata.annotations.deployment\.kubernetes\.io/revision} spec='
  printf '%s rs=' "$(k get deployment mig -n e2e-mig -o jsonpath='{.spec}' | sha256sum | cut -c1-12)"
  k get replicasets -n e2e-mig -l app=mig -o jsonpath='{range .items[*]}{.metadata.uid} {end}'
  printf 'pods='
  k get pods -n e2e-mig -l app=mig -o jsonpath='{range .items[*]}{.metadata.uid}/{.status.containerStatuses[0].restartCount} {end}'
}
generation() { k get deployment mig -n e2e-mig -o jsonpath='{.metadata.generation}'; }
mig_before=$(state)
echo "before: $mig_before gen=$(generation)"
# Step 1: CtRelease and a suspended Kustomization.
k apply -f "$DATA/migration/ct-apply.yaml" -f "$DATA/migration/ctrelease.yaml" >/dev/null
wait_for 120 "CtRelease mig rendered" release_rendered_reason mig e2e-mig Rendered
# Step 2: prune disabled on the objects in apps.
k patch kustomization apps -n flux-system --type merge -p '{"spec":{"patches":[{"target":{"namespace":"e2e-mig"},"patch":"- op: add\n  path: /metadata/annotations/kustomize.toolkit.fluxcd.io~1prune\n  value: disabled\n"}]}}' >/dev/null
wait_for 120 "prune: disabled on deployment mig" \
  sh -c "kubectl --context $CTX get deployment mig -n e2e-mig -o jsonpath='{.metadata.annotations.kustomize\.toolkit\.fluxcd\.io/prune}' | grep -qx disabled"
echo "step 2: $(state) gen=$(generation)"
# Step 3: the objects leave apps (they stay on the cluster), mig-ct resumes.
mkdir -p "$WORK/placeholder"
cat >"$WORK/placeholder/placeholder.yaml" <<'EOF'
apiVersion: v1
kind: ConfigMap
metadata: { name: apps-placeholder, namespace: flux-system }
EOF
flux push artifact "oci://localhost:${REG_PORT}/e2e-rendered:v2" --path "$WORK/placeholder" \
  --source e2e --revision "v2@sha1:0000000000000000000000000000000000000002" --insecure-registry >/dev/null
k patch ocirepository apps -n flux-system --type merge -p '{"spec":{"ref":{"tag":"v2"}}}' >/dev/null
apps_moved() { ks_ready apps flux-system && k get kustomization apps -n flux-system -o jsonpath='{.status.lastAppliedRevision}' | grep -q '^v2@'; }
wait_for 120 "Kustomization apps at v2" apps_moved
exists deployment/mig -n e2e-mig || fail "apps pruned deployment mig despite prune: disabled"
k patch kustomization mig-ct -n e2e-mig --type merge -p '{"spec":{"suspend":false}}' >/dev/null
wait_for 180 "CtRelease mig Ready after resuming mig-ct" release_ready mig e2e-mig
# Step 4 needs no action: the artifact has no prune annotation, so the apply drops it.
wait_for 60 "the prune annotation to be dropped" \
  sh -c "! kubectl --context $CTX get deployment mig -n e2e-mig -o jsonpath='{.metadata.annotations}' | grep -q kustomize.toolkit.fluxcd.io/prune"
inv=$(k get kustomization mig-ct -n e2e-mig -o jsonpath='{.status.inventory.entries[*].id}')
case "$inv" in *e2e-mig_mig_apps_Deployment*) ;; *) fail "mig-ct inventory does not hold deployment mig: $inv" ;; esac
mig_after=$(state)
echo "after:  $mig_after gen=$(generation)"
[ "$mig_after" = "$mig_before" ] || fail "the Deployment or its pods changed during the takeover"
pass "mig-ct took over deployment mig: same uid, spec, rollout revision, ReplicaSet and pods, no restarts"

say "summary"
echo "first render to Ready: ${t_first}s"
echo "kubectl patch of the tag to Ready=True: ${T_PATCH}s"
echo "all assertions passed"
