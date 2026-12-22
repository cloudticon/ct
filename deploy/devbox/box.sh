#!/bin/bash
# Keeps `ct dev` running: it copies /work/src (git.sh) into the app pod. Holds the Kubernetes account of the box.
#   RELEASE   release name of `ct dev`
#   PREPARE   optional: a command to run first, e.g. one that creates Secrets
#   CI_IMAGE  optional, for dev.ct: run this image instead of the sources
set -uo pipefail
. /devbox/errors.sh
MARK=/work/src/zz.devbox-commit

printf 'image=%s\n' "${CI_IMAGE:-}" > /work/box-follows # ct-devbox compares it with the wanted state
touch /work/alive
until [ -z "${PREPARE:-}" ] || out=$(timeout 60 sh -c "$PREPARE" 2>&1); do
  fail box "prepare: $(tail -n 1 <<< "$out")"
  touch /work/alive
  sleep 5
done
[ -z "${out:-}" ] || echo "$out"
fine box

commit() { head -1 "$MARK" 2>/dev/null; }
manifest_hash() { (cd /work/src && cat main.ct dev.ct values*.json values*.yaml ct.lock 2>/dev/null | sha256sum); }
until [ -n "$(commit)" ]; do touch /work/alive; sleep 1; done
cd /work/src || exit 1

ct_pid=""
start_ct() {
  seen=$(commit)
  manifests=$(manifest_hash)
  started=$(date +%s)
  ct dev --name "$RELEASE" --env-file "" --create-namespace=false --confine-sync < /dev/null 2> >(tee /work/ct-stderr >&2) &
  ct_pid=$!
}
stop_ct() {
  kill "$ct_pid" 2>/dev/null
  for _ in $(seq 50); do kill -0 "$ct_pid" 2>/dev/null || break; sleep 0.1; done
  kill -KILL "$ct_pid" 2>/dev/null
  wait "$ct_pid" 2>/dev/null
}

trap 'kill $ct_pid 2>/dev/null; exit 0' TERM INT
start_ct
while :; do
  sleep "${POLL_SECONDS:-2}"
  touch /work/alive
  if [ "$(commit)" != "$seen" ]; then
    seen=$(commit)
    if [ "$(manifest_hash)" != "$manifests" ]; then
      echo "[box] $(now) manifests changed: restarting ct dev"
      echo "applying changed manifests" > /work/box-error # not ready until `fine` below
      stop_ct
      start_ct
      continue
    fi
  fi
  if ! kill -0 "$ct_pid" 2>/dev/null; then
    fail box "ct dev ended: $(grep -v '^ *$' /work/ct-stderr | tail -n 3 | tr '\n' ' ' | cut -c1-1500)"
    sleep 3
    start_ct
  elif [ $(($(date +%s) - started)) -ge 20 ]; then
    fine box
  fi
done
