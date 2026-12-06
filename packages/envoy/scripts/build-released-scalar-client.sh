#!/usr/bin/env bash
# Build the actual previous release's scalar Verifier with a test-only stdin driver.
# Run compilation on CI or an authorized build machine/Job, not a shared issue pod.
# No Dispatch server, CLI or web assets are built. Source and build output stay under TMPDIR.
#
#   bash packages/envoy/scripts/build-released-scalar-client.sh --previous-release --out <empty-dir>
#   bash packages/envoy/scripts/build-released-scalar-client.sh --commit <release-tag-or-sha> --out <empty-dir>
#   bash packages/envoy/scripts/build-released-scalar-client.sh --previous-release --resolve
# Add --with-broker to build that release's cipherd too, for the old-producer capture test.
set -euo pipefail

fail() { printf 'build-released-scalar-client: %s\n' "$*" >&2; exit 1; }
usage() {
  printf 'usage: %s (--previous-release | --commit <tag-or-sha>) (--out <empty-dir> [--with-broker] | --resolve)\n' "$0" >&2
  exit 2
}

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd -P)
selection=()
out=
resolve=
with_broker=
while (($#)); do
  case "$1" in
    --previous-release) ((${#selection[@]} == 0)) || usage; selection=(--previous-release); shift ;;
    --commit) (($# >= 2 && ${#selection[@]} == 0)) || usage; selection=(--commit "$2"); shift 2 ;;
    --out) (($# >= 2)) || usage; out=$2; shift 2 ;;
    --resolve) resolve=1; shift ;;
    --with-broker) with_broker=1; shift ;;
    *) usage ;;
  esac
done
((${#selection[@]} > 0)) || usage
[[ -n "$out" && -z "$resolve" || -z "$out" && -n "$resolve" && -z "$with_broker" ]] || usage
# Reuse the existing previous-release selection and ancestry checks, without its build path.
sha=$(bash "$root/packages/envoy/scripts/build-dispatch-build.sh" "${selection[@]}" --resolve)
if [[ -n "$resolve" ]]; then
  printf '%s\n' "$sha"
  exit 0
fi
: "${TMPDIR:?Set TMPDIR to build scratch storage before running this script.}"
for command in tar go; do
  command -v "$command" >/dev/null || fail "the command $command is required."
done
mapfile -t releases < <(git -C "$root" tag --list 'legion-envoy-v*' --sort=-v:refname --points-at "$sha")
((${#releases[@]} > 0)) || fail "$sha has no legion-envoy-v* release tag."
release=${releases[0]}
mkdir -p -- "$out"
out=$(cd -- "$out" && pwd -P)
scratch=$(cd -- "$TMPDIR" && pwd -P)
export GOCACHE=${GOCACHE:-$scratch/go-build}
export GOMODCACHE=${GOMODCACHE:-$scratch/go-mod}
[[ "$out" == "$scratch/"* ]] || fail "the output directory must be under TMPDIR."
shopt -s nullglob dotglob
parts=("$out"/*)
((${#parts[@]} == 0)) || fail "$out is not empty. Give an empty build directory."
# This script owns src and removes only that exact directory, including on a failed build.
src=$out/src
mkdir -- "$src"
trap 'rm -rf -- "$src"' EXIT
git -C "$root" archive "$sha" packages/envoy | tar -x -C "$src"
module=$src/packages/envoy
probe=$module/cmd/released-scalar-client-probe
[[ ! -e "$probe" ]] || fail "the release already has cmd/released-scalar-client-probe."
mkdir -- "$probe"
cp -- "$root/packages/envoy/cmd/cipherd/testdata/released-scalar-client/main.go" "$probe/main.go"
# The module's committed contracts are sufficient. There is no JavaScript install or codegen.
# GOWORK=off prevents a caller's workspace from substituting current-source packages.
(cd -- "$module" && GOWORK=off GOTOOLCHAIN=auto go build -trimpath \
  -ldflags "-X main.releaseCommit=$sha -X main.releaseVersion=$release" \
  -o "$out/released-scalar-client" ./cmd/released-scalar-client-probe)
if [[ -n "$with_broker" ]]; then
  (cd -- "$module" && GOWORK=off GOTOOLCHAIN=auto go build \
    -ldflags "-X main.buildCommit=$sha" -o "$out/envoy-broker" ./cmd/cipherd)
fi
printf '%s\n' "$release" >"$out/RELEASE"
printf '%s\n' "$sha" >"$out/COMMIT"
printf 'build-released-scalar-client: built %s (%s)\n' "$release" "$sha" >&2
