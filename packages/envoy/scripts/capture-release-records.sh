#!/usr/bin/env bash
# Captures one deployed release's bytes of each retained shared record of Envoy, and that release's
# reading of the head's bytes of each, as the fixtures of the head tests that hold each record's
# compatibility rule in both directions (release_records_test.go in listenerwire, internal/bus,
# internal/cistore and topology; their one fixture body is internal/releaserecordtest).
#
#   bash packages/envoy/scripts/capture-release-records.sh --tag <release tag> --out <dir>
#
# <release tag> is a tag of this repository that the checkout holds (`jj git fetch --tag <tag>`, or
# `git fetch --no-tags origin "refs/tags/<tag>:refs/tags/<tag>"`). A legion-envoy-v* tag, whose
# image the listener and Dispatch run, captures the envelope (listenerwire), the expiry notice and
# the stream's configuration (internal/bus) and the CI records (internal/cistore); an
# envoy-infra-v* tag, whose provider the deployment programs run, captures the declared topology
# (topology). Run it once for each release a production pin names: the legion-envoy tag at the
# org.opencontainers.image.revision of each envoyImage and listenerImage pin of the listener's and
# Dispatch's stacks, and the envoy-infra release a deployment program pins that carries the
# topology, else the newest envoy-infra tag.
#
# It extracts the tag with `git archive`, as build-dispatch-build.sh does, copies over the release's
# Envoy module the capture program of the tag's family (scripts/testdata/release-records/<family>,
# laid out as the module is) and the head's internal/releaserecordtest, builds that program with the
# release's own module (GOWORK=off, GOTOOLCHAIN=auto) and runs it. The program writes under <dir> a
# tree laid out as packages/envoy: <package>/testdata/release-records/<tag>/<record>.json, the
# release's bytes, and <record>.head-read.json, the release's reading of the head's bytes
# (<package>/testdata/release-records/head/<record>.json in this checkout, which each head test
# writes with -update). Copy that tree into packages/envoy. <dir> must be absent or empty. The build
# is a whole module's: run it in CI or a builds Job, not in a shared pod.
set -euo pipefail

usage() {
  printf 'usage: %s --tag <legion-envoy-vX.Y.Z | envoy-infra-vX.Y.Z> --out <dir>\n' "$0" >&2
  exit 2
}

fail() {
  printf 'capture-release-records: %s\n' "$*" >&2
  exit 1
}

tag=
out=
while (($# > 0)); do
  case "$1" in
  --tag)
    (($# >= 2)) && [[ -z "$tag" && -n "$2" ]] || usage
    tag=$2
    shift 2
    ;;
  --out)
    (($# >= 2)) && [[ -z "$out" && -n "$2" ]] || usage
    out=$2
    shift 2
    ;;
  *) usage ;;
  esac
done
[[ -n "$tag" && -n "$out" ]] || usage

if [[ "$tag" =~ ^(legion-envoy|envoy-infra)-v[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
  family=${BASH_REMATCH[1]}
else
  printf 'capture-release-records: %s is no release tag: give a legion-envoy-vX.Y.Z or an envoy-infra-vX.Y.Z tag\n' "$tag" >&2
  usage
fi

if [[ -e "$out" ]]; then
  [[ -d "$out" ]] || fail "$out is not a directory. Give an absent or empty directory."
  [[ -z "$(ls -A -- "$out")" ]] || fail "$out is not empty. Give an absent or empty directory."
fi

for command in git tar go; do
  command -v "$command" >/dev/null || fail "the command $command is necessary. Install it and run this script again."
done

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd -P)
readonly root
sha=$(git -C "$root" rev-parse --verify --quiet "refs/tags/$tag^{commit}") ||
  fail "$tag is no tag of $root. Fetch it (jj git fetch --tag $tag, or git fetch --no-tags origin refs/tags/$tag:refs/tags/$tag), then run this script again."

mkdir -p -- "$out"
out=$(cd -- "$out" && pwd -P)
readonly out
scratch=$(mktemp -d "${TMPDIR:-/tmp}/capture-release-records.XXXXXX")
readonly scratch
trap 'rm -rf -- "$scratch"' EXIT

printf 'capture-release-records: capturing %s (%s)\n' "$tag" "$sha" >&2
mkdir -- "$scratch/src"
git -C "$root" archive "$sha" packages/envoy | tar -x -C "$scratch/src" ||
  fail "the archive of packages/envoy at $sha did not extract into $scratch/src."
readonly module=$scratch/src/packages/envoy
readonly overlay=$root/packages/envoy/scripts/testdata/release-records/$family
readonly support=$root/packages/envoy/internal/releaserecordtest

[[ ! -e "$module/internal/releaserecordtest" ]] || fail "$tag already has internal/releaserecordtest, which this script copies from the head."
while IFS= read -r -d '' file; do
  [[ ! -e "$module/${file#"$overlay/"}" ]] || fail "$tag already has ${file#"$overlay/"}, which this script copies from $overlay."
done < <(find "$overlay" -type f -print0)
cp -R -- "$overlay/." "$module/"
mkdir -- "$module/internal/releaserecordtest"
for file in "$support"/*.go; do
  [[ "$file" == *_test.go ]] || cp -- "$file" "$module/internal/releaserecordtest/"
done

# A release whose CI store exports its record decoder (DecodeState, once decodeState) builds the
# overlay's adapter for it (internal/cistore/release_records_decode_exported.go).
tags=
if grep -qs '^func DecodeState(' "$module"/internal/cistore/*.go; then
  tags=release_records_decode_exported
fi
(cd -- "$module" && GOWORK=off GOTOOLCHAIN=auto go build -tags "$tags" -o "$scratch/release-records-capture" ./cmd/release-records-capture) ||
  fail "the capture program did not build against $tag's own types."
"$scratch/release-records-capture" \
  -tag "$tag" \
  -commit "$sha" \
  -command "bash packages/envoy/scripts/capture-release-records.sh --tag $tag --out <dir>" \
  -head "$root/packages/envoy" \
  -out "$out" ||
  fail "the capture program of $tag failed."
printf 'capture-release-records: captured %s (%s) in %s\n' "$tag" "$sha" "$out" >&2
