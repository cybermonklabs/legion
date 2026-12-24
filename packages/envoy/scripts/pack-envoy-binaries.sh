#!/usr/bin/env bash
set -euo pipefail

out=${1:?usage: scripts/pack-envoy-binaries.sh <out>}
arch_list=$(jq -r '.envoy[]' ../../.github/go-release-targets.json)
[ -n "$arch_list" ] || {
  echo "::error::.github/go-release-targets.json lists no envoy target"
  exit 1
}
mapfile -t archs <<<"$arch_list"
shards=${TEST_TOTAL_SHARDS:-1}
shard=${TEST_SHARD_INDEX:-0}
if [[ ! $shards =~ ^[1-9][0-9]*$ || ! $shard =~ ^(0|[1-9][0-9]*)$ ]] ||
  ((shard >= shards || shards > ${#archs[@]})); then
  printf 'pack-envoy-binaries.sh: invalid shard %s of %s for %s archives\n' \
    "$shard" "$shards" "${#archs[@]}" >&2
  exit 2
fi
if ((shards > 1)); then
  : >"${TEST_SHARD_STATUS_FILE:?Bazel sets TEST_SHARD_STATUS_FILE}"
fi
mkdir -p "$out"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
for ((i = shard; i < ${#archs[@]}; i += shards)); do
  arch=${archs[i]}
  dir="$work/envoy-$arch"
  mkdir -p "$dir"
  GOOS=linux GOARCH=$arch go build -buildvcs=false -o "$dir/envoy-listener" ./cmd/listener
  GOOS=linux GOARCH=$arch ../../scripts/go-third-party-notices.sh "$dir/THIRD_PARTY_NOTICES" ./cmd/listener
  tar czf "$out/legion-envoy-$arch.tar.gz" -C "$dir" envoy-listener THIRD_PARTY_NOTICES
  tar tzvf "$out/legion-envoy-$arch.tar.gz"
done
