# shellcheck shell=bash
# What ct-devbox shows in `status`: $1-error disappears when the problem does, $1-last-error stays.
now() { date -u +%Y-%m-%dT%H:%M:%SZ; }
fail() {
  printf '%s\n' "$2" > "/work/$1-error"
  printf '%s %s\n' "$(now)" "$2" > "/work/$1-last-error"
  echo "[$1] $(now) $2"
}
fine() { rm -f "/work/$1-error"; }
