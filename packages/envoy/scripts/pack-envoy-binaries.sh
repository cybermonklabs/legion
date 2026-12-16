#!/usr/bin/env bash
# packages/envoy/scripts/pack-envoy-binaries.sh
#
# The release's envoy listener archives, packed as envoy-go-build's step "Pack envoy binaries"
# packs them (.github/workflows/ci-job-envoy-go-build.yaml) and as release-envoy-listener.yaml
# builds them: for each envoy target of .github/go-release-targets.json, a GOOS=linux build of
# ./cmd/listener with no CGO_ENABLED, its THIRD_PARTY_NOTICES (scripts/go-third-party-notices.sh),
# and legion-envoy-<arch>.tar.gz of the two, which tar tzvf then lists.
#
# Usage, from packages/envoy: scripts/pack-envoy-binaries.sh <out>
#   <out>  the directory that takes each legion-envoy-<arch>.tar.gz, as the step's out/pr-artifacts
#          took them for its legion-envoy-binaries-pr artifact. Each archive's two files are built
#          in a directory of their own under TMPDIR first, which the script removes.
# //packages/envoy:pack_envoy_binaries runs it with <out> under the test's undeclared outputs.
#
# Go turns cgo on for a native build where gcc is present and off for a cross build, so on an
# x86-64 runner this builds the release's own pair, an amd64 listener linked against glibc and a
# static arm64 one; its target is tagged x86_64 for that.
#
# Exits 1 when the target list names no envoy target, and with the failing command's status when
# a build, a notices file or an archive fails.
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
