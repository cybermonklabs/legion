#!/usr/bin/env bash
# Writes the directory of each patched Go module below third_party/go: the module's published code
# from the Go module cache, checked against packages/envoy/go.sum, with its patches from patches/
# applied. go.work and packages/{envoy,daemon}/go.mod replace each module with its directory, so run
# this after each checkout, and after a change to this list or a patch, before any go command.
# The directories are not committed (third_party/go/.gitignore); README.md says why.
set -euo pipefail
root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)

# module version patch...
modules=(
  'github.com/anthropics/anthropic-sdk-go v1.84.0 anthropic-sdk-go-encoder-pool.patch'
  'github.com/grafana/ai-sdk/providers/anthropic v0.1.0-alpha.3 grafana-ai-sdk-anthropic-request-capture.patch'
)

scratch=$(mktemp -d)
trap 'rm -rf "$scratch"' EXIT
for row in "${modules[@]}"; do
  read -r module version patches <<<"$row"
  # Outside any module, so nothing here writes a go.mod or go.sum of this repository.
  json=$(cd "$scratch" && GOWORK=off GOFLAGS= go mod download -json "$module@$version")
  dir=$(python3 -c 'import json, sys; print(json.loads(sys.argv[1])["Dir"])' "$json")
  sum=$(python3 -c 'import json, sys; print(json.loads(sys.argv[1])["Sum"])' "$json")
  want=$(awk -v m="$module" -v v="$version" '$1 == m && $2 == v { print $3 }' "$root/packages/envoy/go.sum")
  if [[ -z $want || $sum != "$want" ]]; then
    printf 'materialize: %s@%s has hash %s; packages/envoy/go.sum has %s\n' "$module" "$version" "$sum" "${want:-none}" >&2
    exit 1
  fi
  dest="$root/third_party/go/$module"
  rm -rf "$dest"
  mkdir -p "$(dirname "$dest")"
  cp -R "$dir" "$dest"
  chmod -R u+w "$dest"
  for patch in $patches; do
    git -C "$root" apply --directory="third_party/go/$module" -p1 "patches/$patch"
  done
  printf 'materialize: %s@%s (%s) patches: %s\n' "$module" "$version" "$sum" "${patches:-none}"
done
