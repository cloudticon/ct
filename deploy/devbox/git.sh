#!/bin/bash
# Follows one branch: /work/src always equals its last commit. The only container with the GitHub token; the
# repository itself stays in /git, out of reach of `ct dev` in the other container, which runs code of the branch.
#   REPO_URL, BRANCH  what to follow
#   COMMIT            optional: stay at this commit instead
set -uo pipefail
. /devbox/errors.sh
export GIT_DIR=/git/repo GIT_WORK_TREE=/work/src GIT_ASKPASS=/devbox/askpass.sh GIT_TERMINAL_PROMPT=0
# Written after every other file; the app restarts on it. Line 1 is the commit, then every file of it, then "#end".
MARK=zz.devbox-commit

# A new repository on every start: a killed container can leave a git lock behind.
rm -rf "$GIT_DIR"
mkdir -p "$GIT_WORK_TREE" && cd "$GIT_WORK_TREE" || exit 1
git init -q || exit 1
git config core.symlinks false # `ct dev` follows links when it copies

checkout() { # <ref or commit>
  timeout 60 git fetch -q --depth=1 "$REPO_URL" "$1" 2> /git/stderr || return 1
  git reset -q --hard FETCH_HEAD 2> /git/stderr && git clean -qfdx -e "$MARK" 2> /git/stderr || return 1
  { git rev-parse HEAD; git -c core.quotePath=false ls-files; echo "#end"; } > "$MARK"
  current=$(head -1 "$MARK")
  echo "[git] $(now) checked out $current"
}

printf 'branch=%s commit=%s\n' "${BRANCH:-}" "${COMMIT:-}" > /work/git-follows # ct-devbox compares it with the wanted state
current=""
ref=${COMMIT:-refs/heads/${BRANCH:-}}
trap 'exit 0' TERM INT
while :; do
  touch /work/git-alive
  if [ -n "${COMMIT:-}" ]; then
    remote=$COMMIT
  elif [ -n "${BRANCH:-}" ]; then
    if remote=$(timeout 20 git ls-remote "$REPO_URL" "$ref" 2> /git/stderr | cut -f1); then
      [ -n "$remote" ] || fail git "there is no branch $BRANCH"
    else
      fail git "cannot reach the repository: $(tail -n 1 /git/stderr)"
      remote=""
    fi
  else
    remote="" # switched off
  fi
  if [ -n "$remote" ]; then
    if [ "$remote" = "$current" ] || checkout "$ref"; then
      fine git
    else
      fail git "cannot check out $remote: $(tail -n 1 /git/stderr)"
    fi
  fi
  sleep "${POLL_SECONDS:-2}"
done
