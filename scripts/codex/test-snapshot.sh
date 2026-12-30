#!/usr/bin/env bash
# Run the project's gate from a fresh copy of a trusted candidate tree.
set -euo pipefail

tree=$1
quality=${2:-false}
root=$(git rev-parse --show-toplevel)
objects=$(git rev-parse --path-format=absolute --git-path objects)
# The parent tree may use a temporary index or object store. Keep those
# overrides for the archive, but never use them to resolve submodule pins.
git_vars=$(git rev-parse --local-env-vars)
clear_git_env() {
  local name
  while IFS= read -r name; do
    unset "$name" || return 1
  done <<< "$git_vars"
}
submodule_git() (
  clear_git_env || exit 1
  git -C "$@"
)
shared=$(git rev-parse "$tree:.claude/shared")
shared_root="$root/.claude/shared"
if [[ ! -e "$shared_root/.git" ]]; then
  echo 'Initialize .claude/shared at the recorded revision before preparing a commit.' >&2
  exit 2
fi
shared_objects=$(submodule_git "$shared_root" rev-parse --path-format=absolute --git-path objects)

wiki_link=$(git ls-tree --format='%(objectmode) %(objectname)' "$tree" -- wiki)
wiki=
if [[ "$wiki_link" == '160000 '* ]]; then
  wiki=${wiki_link#160000 }
  wiki_root="$root/wiki"
  if [[ ! -e "$wiki_root/.git" || $(GIT_NO_LAZY_FETCH=1 submodule_git "$wiki_root" cat-file -t "$wiki" 2>/dev/null) != commit ]]; then
    echo 'Initialize wiki at the recorded revision before preparing a commit.' >&2
    exit 2
  fi
  wiki_objects=$(submodule_git "$wiki_root" rev-parse --path-format=absolute --git-path objects)
fi

snapshot=$(mktemp -d "${TMPDIR:-/tmp}/ocms-test-tree.XXXXXXXX")
trap 'rm -rf -- "$snapshot"' EXIT
git archive "$tree" | tar -xf - -C "$snapshot"

(
  # Clear repository-local overrides before initializing the snapshot.
  clear_git_env
  export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1
  cd "$snapshot"
  git init -q --template=
  printf '%s\n' "$objects" > .git/objects/info/alternates
  git read-tree "$tree"

  git init -q --template= .claude/shared
  printf '%s\n' "$shared_objects" > .claude/shared/.git/objects/info/alternates
  git -C .claude/shared switch --quiet --detach "$shared"

  if [[ -n "$wiki" ]]; then
    git init -q --template= wiki
    printf '%s\n' "$wiki_objects" > wiki/.git/objects/info/alternates
    git -C wiki switch --quiet --detach "$wiki"
  fi

  check_tree() {
    if [[ $(git write-tree) != "$tree" || $(git -C .claude/shared rev-parse HEAD) != "$shared" ]] ||
      ! git diff --exit-code --no-ext-diff --no-textconv --ignore-submodules=all ||
      [[ -n $(git -C .claude/shared status --porcelain) ]]; then
      echo 'The snapshot changed tracked content or the shared tooling revision.' >&2
      exit 2
    fi
    if [[ -n "$wiki" ]] &&
      [[ $(git -C wiki rev-parse HEAD) != "$wiki" || -n $(git -C wiki status --porcelain) ]]; then
      echo 'The snapshot changed the wiki revision or its contents.' >&2
      exit 2
    fi
  }

  export GOWORK=off GOENV=off GOFLAGS='' OCMS_REQUIRE_SHARED_TOOLING=1
  unset OCMS_SESSION_SECRET
  # A local replacement can import code from outside the snapshot.
  go mod edit -json | node -e '
    const mod = JSON.parse(require("fs").readFileSync(0, "utf8"));
    if ((mod.Replace || []).some(replacement => !replacement.New.Version)) {
      console.error("The snapshot gate requires versioned Go dependencies.");
      process.exit(2);
    }
  '
  check_tree
  # Check the exact candidate before building assets or submitting a draft.
  go run ./scripts/check-privacy -staged
  CI=true ./scripts/build-assets.sh
  check_tree
  if [[ "$quality" == true ]]; then
    golangci-lint run ./...
    check_tree
  fi
  ./scripts/test-gate.sh
  check_tree
)
