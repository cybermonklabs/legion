#!/usr/bin/env bash
# people-rolestores-vet.sh: vet in both modes of natsgrant, natscallout and each package of the three modules that imports natsgrant, itself or through its tests
set -uo pipefail
export GOMAXPROCS=8
printf 'ROLES_VET_HEAD %s\n' "$(git rev-parse HEAD)"
bad=0
for module in packages/envoy packages/envoy/infra packages/daemon; do
  for tag in none testhooks natslive censusautomation; do
    mapfile -t importers < <(go -C "$module" list -tags "$tag" -f '{{.ImportPath}} {{join .Imports " "}} {{join .TestImports " "}} {{join .XTestImports " "}}' ./... |
      awk '{ if ($1 ~ /\/natsgrant$|\/natscallout$/) { print $1; next } for (i = 2; i <= NF; i++) if ($i == "github.com/sjawhar/envoy/natsgrant" || $i == "github.com/sjawhar/envoy/internal/cipher/natscallout") { print $1; next } }')
    printf 'ROLES_VETTED %s %s %d\n' "$module" "$tag" "${#importers[@]}"
    [ "${#importers[@]}" -gt 0 ] || { bad=1; continue; }
    go -C "$module" vet -tags "$tag" "${importers[@]}"
    rc=$?; printf 'ROLES_VET_%s_%s_EXIT %d\n' "${module##*/}" "$tag" "$rc"; [ "$rc" = 0 ] || bad=1
  done
done
printf 'ROLES_VET_EXIT %d\n' "$bad"; exit "$bad"
