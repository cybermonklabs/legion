#!/usr/bin/env bash
# build-listener.sh SOURCE OUT builds the Envoy listener (packages/envoy/cmd/listener) and the
# fixturebuckets command (packages/envoy/internal/testnats/cmd/fixturebuckets) of one source into
# the directory OUT, as OUT/listener and OUT/fixturebuckets, for scope.ts. fixturebuckets is built
# beside the listener because no listener creates a bucket it copies: scope.ts provisions the NATS
# server with it before the edge listener starts.
#
# SOURCE is one of:
#   - a build directory of packages/envoy/scripts/build-dispatch-build.sh, whose COMMIT file names
#     the commit;
#   - a commit of this repository;
#   - a tree that holds packages/envoy/go.mod, such as a mutant worktree, built as it stands.
# A commit is built from `git archive` of it, extracted into a directory of its own under OUT that
# is removed after the build, so no file of this checkout's working tree reaches the binaries.
# OUT/listener.source names what was built: `commit <sha>`, or `tree <path> <HEAD sha>[ dirty]`.
set -euo pipefail

fail() {
  printf 'build-listener.sh: %s\n' "$*" >&2
  exit 1
}

[ "$#" -eq 2 ] || fail "usage: build-listener.sh <build-dir|commit|tree> <out-dir>"
source_arg=$1
out=$2
root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd -P)

mkdir -p -- "$out"
out=$(cd -- "$out" && pwd -P)

build() {
  local envoy=$1
  (cd -- "$envoy" && GOTOOLCHAIN=auto go build -o "$out/" ./cmd/listener ./internal/testnats/cmd/fixturebuckets) ||
    fail "go build of the listener and fixturebuckets in $envoy failed"
}

if [ -f "$source_arg/COMMIT" ] || ! [ -f "$source_arg/packages/envoy/go.mod" ]; then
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
  [ -z "$(git -C "$tree" status --porcelain --untracked-files=no -- packages/envoy 2>/dev/null)" ] || dirty=' dirty'
  build "$tree/packages/envoy"
  printf 'tree %s %s%s\n' "$tree" "$head" "$dirty" >"$out/listener.source"
fi
printf 'build-listener.sh: built %s and %s from %s' "$out/listener" "$out/fixturebuckets" "$(<"$out/listener.source")"
printf '\n'
