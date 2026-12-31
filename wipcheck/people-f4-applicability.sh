#!/usr/bin/env bash
set -uo pipefail
status=0
for file in packages/envoy/internal/cipher/natscallout/testdata/mutants/*.patch packages/envoy/internal/cipher/sessionpath/testdata/mutants/*.patch packages/envoy/internal/cipher/oauth/testdata/mutants/*.patch packages/envoy/internal/login/people/testdata/mutants/*.patch packages/envoy/infra/core/testdata/mutants/*.patch; do
  output=$(git apply --check "$file" 2>&1) || { printf 'DOES NOT APPLY %s\n%s\n' "$file" "$output"; status=1; }
done
printf 'F4_FAULT_APPLICABILITY_EXIT %d\n' "$status"
exit "$status"
