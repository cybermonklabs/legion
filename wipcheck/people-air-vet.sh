#!/usr/bin/env bash
# people-air-vet.sh: vet of the airlock's proxy and of each package that imports it, in both build modes
set -uo pipefail
export GOMAXPROCS=8
printf 'AIR_VET_HEAD %s\n' "$(git rev-parse HEAD)"
packages=(./internal/cipher/proxy ./cmd/cipherd ./cmd/cipher ./cmd/cipher-refgen ./cmd/dev-proxy-stands ./internal/cipher/requests)
bad=0
for tag in none testhooks; do
  if [ "$tag" = none ]; then go -C packages/envoy vet "${packages[@]}"; else go -C packages/envoy vet -tags "$tag" "${packages[@]}"; fi
  rc=$?
  printf 'AIR_VET_%s_EXIT %d\n' "$tag" "$rc"
  [ "$rc" = 0 ] || bad=1
done
exit "$bad"
