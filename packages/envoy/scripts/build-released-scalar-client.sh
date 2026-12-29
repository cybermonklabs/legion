#!/usr/bin/env bash
set -euo pipefail

fail() { printf 'build-released-scalar-client: %s\n' "$*" >&2; exit 1; }
usage() {
  printf '%s\n' \
    "usage: $0 (--previous-release | --commit <tag-or-sha>) (--out <empty-dir> [--with-broker] | --resolve)" \
    "  --previous-release: the newest public legion-envoy-v* release in the history of HEAD's merge base with origin/main." \
    "  --commit: a commit that a legion-envoy-v* tag points at; it need not be an ancestor of HEAD." >&2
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
command -v git >/dev/null || fail "the command git is required."
if [[ "${selection[0]}" == --previous-release ]]; then
  release=$(bash "$root/packages/envoy/scripts/build-dispatch-build.sh" --previous-release --resolve-tag)
  sha=$(git -C "$root" rev-parse --verify --quiet "refs/tags/$release^{commit}") ||
    fail "the release tag $release names no commit of this repository."
else
  sha=$(git -C "$root" rev-parse --verify --quiet "${selection[1]}^{commit}") ||
    fail "${selection[1]} is not a commit of this repository. Fetch its release tag, then run this script again."
  mapfile -t releases < <(git -C "$root" tag --list 'legion-envoy-v*' --sort=-v:refname --points-at "$sha")
  ((${#releases[@]} > 0)) || fail "$sha has no legion-envoy-v* release tag."
  release=${releases[0]}
fi
if [[ -n "$resolve" ]]; then
  printf '%s\n' "$sha"
  exit 0
fi
: "${TMPDIR:?Set TMPDIR to build scratch storage before running this script.}"
for command in tar go; do
  command -v "$command" >/dev/null || fail "the command $command is required."
done
out=$(realpath -m -- "$out")
scratch=$(cd -- "$TMPDIR" && pwd -P)
export GOCACHE=${GOCACHE:-$scratch/go-build}
export GOMODCACHE=${GOMODCACHE:-$scratch/go-mod}
[[ "$out" == "$scratch/"* ]] || fail "the output directory must be under TMPDIR."
mkdir -p -- "$out"
shopt -s nullglob dotglob
parts=("$out"/*)
((${#parts[@]} == 0)) || fail "$out is not empty. Give an empty build directory."
src=$out/src
target_go_dir=$out/.target-go
mkdir -- "$src"
trap 'rm -rf -- "$src" "$target_go_dir"' EXIT
archive_paths=(packages/envoy)
metadata=$(git -C "$root" ls-tree --name-only "$sha" -- go.mod go.sum)
while IFS= read -r path; do
  [ -z "$path" ] || archive_paths+=("$path")
done <<<"$metadata"
git -C "$root" archive "$sha" "${archive_paths[@]}" | tar -x -C "$src"
module=$src/packages/envoy
probe=$module/cmd/released-scalar-client-probe
[[ ! -e "$probe" ]] || fail "the release already has cmd/released-scalar-client-probe."
mkdir -- "$probe"
source_envoy=$root/packages/envoy
source_mod=$(GOWORK=off go -C "$source_envoy" env GOMOD)
[[ -f "$source_mod" && "$source_mod" == "$root/"* ]] || fail "this checkout has no Go module for packages/envoy."
source_import=$(GOWORK=off go -C "$source_envoy" list -m -f '{{.Path}}')
source_import+=${source_envoy#"${source_mod%/*}"}
target_mod=$(GOWORK=off GOTOOLCHAIN=auto go -C "$module" env GOMOD)
[[ -f "$target_mod" && "$target_mod" == "$src/"* ]] || fail "the release $release ($sha) has no Go module for packages/envoy."
target_import=$(GOWORK=off GOTOOLCHAIN=auto go -C "$module" list -m -f '{{.Path}}')
target_import+=${module#"${target_mod%/*}"}
probe_source=$root/packages/envoy/cmd/cipherd/testdata/released-scalar-client/main.go
if [[ "$source_import" == "$target_import" ]]; then
  cp -- "$probe_source" "$probe/main.go"
else
  # shellcheck source-path=SCRIPTDIR source=../../../scripts/e2e/lib/target-go.sh
  . "$root/scripts/e2e/lib/target-go.sh"
  mkdir -- "$target_go_dir"
  target_go_rewrite "$source_import" "$target_import" "$probe_source" "$probe/main.go"
fi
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
