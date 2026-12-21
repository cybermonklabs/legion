#!/usr/bin/env bash
# Builds one binary of release 1's earlier builds from a commit of this repository into a
# directory: the edge listener or the Legion daemon, which are no Dispatch builds, so
# build-dispatch-build.sh does not make them. dispatch-build-prepare.sh runs it for the builds
# release-one-listener and release-one-daemon, and a build Job runs it by hand.
#
#   packages/envoy/scripts/build-release-one-binary.sh <listener|daemon> --commit <sha|tag> --out <dir>
#
# listener is `go build ./cmd/listener` in packages/envoy, written as <dir>/listener; daemon is
# `go build ./cmd/legion` in packages/daemon, written as <dir>/legion. It builds from `git archive`
# of the commit in <dir>/src, so it makes no worktree, branch or checkout, and removes that
# directory once the binary is out, so a cache of <dir> holds the build alone. COMMIT, the full sha,
# is written last. `go build` runs with GOTOOLCHAIN=auto unless the caller sets GOTOOLCHAIN, so a
# commit that needs another Go toolchain gets it.
#
# <dir> must be absent or empty, or hold a complete build of the same commit (its COMMIT and its
# executable binary), which the script leaves as it is: dispatch-build-prepare.sh checks a cache
# entry it copied that way, as build-dispatch-build.sh checks a Dispatch build's.
set -euo pipefail

usage() {
  printf 'usage: %s <listener|daemon> --commit <sha|tag> --out <dir>\n' "$0" >&2
  exit 2
}

fail() {
  printf 'build-release-one-binary: %s\n' "$*" >&2
  exit 1
}

(($# > 0)) || usage
case "$1" in
listener) module=packages/envoy package=./cmd/listener binary=listener ;;
daemon) module=packages/daemon package=./cmd/legion binary=legion ;;
*) usage ;;
esac
shift
commit=
out=
while (($# > 0)); do
  case "$1" in
  --commit)
    (($# >= 2)) && [[ -n "$2" ]] || usage
    commit=$2
    shift 2
    ;;
  --out)
    (($# >= 2)) && [[ -n "$2" ]] || usage
    out=$2
    shift 2
    ;;
  *) usage ;;
  esac
done
[[ -n "$commit" && -n "$out" ]] || usage

for command in git tar go; do
  command -v "$command" >/dev/null || fail "the command $command is necessary. Install it and run this script again."
done

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd -P)
readonly root
sha=$(git -C "$root" rev-parse --verify --quiet "$commit^{commit}") || fail "$commit is not a commit of $root."

mkdir -p -- "$out"
out=$(cd -- "$out" && pwd -P)
readonly out
if [[ -f "$out/COMMIT" && "$(<"$out/COMMIT")" == "$sha" && -x "$out/$binary" ]]; then
  printf 'build-release-one-binary: %s already holds the %s build of %s. It stays as it is.\n' "$out" "$binary" "$sha" >&2
  exit 0
fi
[[ -z "$(ls -A -- "$out")" ]] ||
  fail "$out is not empty and holds no complete $binary build of $sha. Remove it, or give an empty directory."

printf 'build-release-one-binary: building %s of %s (%s) in %s/src\n' "$package" "$commit" "$sha" "$out" >&2
mkdir -- "$out/src"
git -C "$root" archive "$sha" | tar -x -C "$out/src" || fail "the archive of $sha did not extract into $out/src."
(cd -- "$out/src/$module" && GOTOOLCHAIN=${GOTOOLCHAIN:-auto} go build -o "$out/$binary" "$package") ||
  fail "go build $package in $module of $sha failed."
rm -rf -- "$out/src" || fail "could not remove $out/src, the archive $sha was built in."
printf '%s\n' "$sha" >"$out/COMMIT"
printf 'build-release-one-binary: built the %s of %s (%s) in %s\n' "$binary" "$commit" "$sha" "$out" >&2
