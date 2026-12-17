#!/usr/bin/env bash
# Go turns cgo on for a native build where gcc is present and off for a cross build, so on an
# x86-64 runner this builds the release's own pair, an amd64 listener linked against glibc and a
# static arm64 one; its target is tagged x86_64 for that.
set -euo pipefail

out=${1:?usage: scripts/pack-envoy-binaries.sh <out>}
archs=$(jq -r '.envoy[]' ../../.github/go-release-targets.json)
[ -n "$archs" ] || {
  echo "::error::.github/go-release-targets.json lists no envoy target"
  exit 1
}
mkdir -p "$out"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
for arch in $archs; do
  dir="$work/envoy-$arch"
  mkdir -p "$dir"
  GOOS=linux GOARCH=$arch go build -buildvcs=false -o "$dir/envoy-listener" ./cmd/listener
  GOOS=linux GOARCH=$arch ../../scripts/go-third-party-notices.sh "$dir/THIRD_PARTY_NOTICES" ./cmd/listener
  tar czf "$out/legion-envoy-$arch.tar.gz" -C "$dir" envoy-listener THIRD_PARTY_NOTICES
  tar tzvf "$out/legion-envoy-$arch.tar.gz"
done
