#!/usr/bin/env bash
# people-nohub-wide.sh: vet in both build modes of internal/cipher/config, cmd/cipherd and each package of both modules that imports config, then the whole tests of the two
set -uo pipefail
export GOMAXPROCS=8
printf 'NOHUB_HEAD %s\n' "$(git rev-parse HEAD)"
bad=0
report() { printf 'NOHUB_%s_EXIT %d\n' "$1" "$2"; [ "$2" = 0 ] || bad=1; }
for module in packages/envoy packages/envoy/infra; do
  for tags in none testhooks censusautomation natslive; do
    mapfile -t vetted < <(go -C "$module" list -tags "$tags" -f '{{.ImportPath}} {{join .Imports " "}} {{join .TestImports " "}} {{join .XTestImports " "}}' ./... |
      awk '{ for (i = 1; i <= NF; i++) if ($i == "github.com/sjawhar/envoy/internal/cipher/config") { print $1; next } }')
    printf 'NOHUB_VETTED %s %s %d: %s\n' "$module" "$tags" "${#vetted[@]}" "${vetted[*]}"
    [ "${#vetted[@]}" -gt 0 ] || { report "VET_${module##*/}_$tags" 1; continue; }
    go -C "$module" vet -tags "$tags" "${vetted[@]}"; report "VET_${module##*/}_$tags" $?
  done
done
go -C packages/envoy test -tags testhooks -count=1 -p 2 -timeout 40m ./internal/cipher/config ./cmd/cipher-refgen ./cmd/cipherd 2>&1 | grep -vE ' INFO | WARN |^\s*$|^=== |^\s*--- (PASS|SKIP)|^PASS$' | cut -c1-700; report TEST "${PIPESTATUS[0]}"
printf 'NOHUB_WIDE_EXIT %d\n' "$bad"; exit "$bad"
