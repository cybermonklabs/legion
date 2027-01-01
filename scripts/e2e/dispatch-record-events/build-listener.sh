#!/usr/bin/env bash
set -euo pipefail

fail() {
  printf 'build-listener.sh: %s\n' "$*" >&2
  exit 1
}

[ "$#" -eq 2 ] || fail "usage: build-listener.sh <build-dir|commit|tree> <out-dir>"
source_arg=$1
out=$2
root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd -P)
# shellcheck source-path=SCRIPTDIR source=../lib/nats-server.sh
. "$root/scripts/e2e/lib/nats-server.sh"

mkdir -p -- "$out"
out=$(cd -- "$out" && pwd -P)

build() {
  local envoy=$1
  (cd -- "$envoy" && GOTOOLCHAIN=auto go build -o "$out/" ./cmd/listener &&
    GOTOOLCHAIN=auto go build $(nats_server_stamp .) -o "$out/" ./internal/testnats/cmd/fixturebuckets) ||
    fail "go build of the listener and fixturebuckets in $envoy failed"
}

source_mod=
if [ ! -f "$source_arg/COMMIT" ] && [ -d "$source_arg/packages/envoy" ]; then
  source_real=$(cd -- "$source_arg" && pwd -P)
  source_mod=$(GOWORK=off go -C "$source_real/packages/envoy" env GOMOD 2>/dev/null) || source_mod=
  case "$source_mod" in
    "$source_real/"*) ;;
    *) source_mod= ;;
  esac
fi
if [ -f "$source_arg/COMMIT" ] || ! [ -f "$source_mod" ]; then
  if [ -f "$source_arg/COMMIT" ]; then
    commit=$(<"$source_arg/COMMIT")
  else
    commit=$source_arg
  fi
  sha=$(git -C "$root" rev-parse --verify --quiet "$commit^{commit}") ||
    fail "$commit is not a commit of $root: fetch it, or give a build directory, a commit or a tree"
  src=$(mktemp -d "$out/src.XXXXXX")
  git -C "$root" archive "$sha" | tar -x -C "$src" || fail "the archive of $sha did not extract into $src"
  build "$src/packages/envoy"
  rm -rf -- "$src"
  printf 'commit %s\n' "$sha" >"$out/listener.source"
else
  tree=$(cd -- "$source_arg" && pwd -P)
  head=$(git -C "$tree" rev-parse HEAD 2>/dev/null || printf 'unknown')
  dirty=
  [ -z "$(git -C "$tree" status --porcelain --untracked-files=no -- packages/envoy go.mod go.sum 2>/dev/null)" ] || dirty=' dirty'
  build "$tree/packages/envoy"
  printf 'tree %s %s%s\n' "$tree" "$head" "$dirty" >"$out/listener.source"
fi
printf 'build-listener.sh: built %s and %s from %s' "$out/listener" "$out/fixturebuckets" "$(<"$out/listener.source")"
printf '\n'
