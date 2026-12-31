#!/usr/bin/env bash
# people-ends-faults.sh PACKAGE FROM COUNT: the service-end faults of one package's testdata/mutants, from the FROMth on, each with why it was caught
set -uo pipefail
export GOMAXPROCS=8
mapfile -t faults < <(find "packages/envoy/internal/cipher/$1/testdata/mutants" -name 'service-end-*.patch' -printf '%f\n' | sort | sed 's/\.patch$//' | tail -n "+$2" | head -n "$3")
printf 'ENDS_FAULTS %d of %s\n' "${#faults[@]}" "$1"
[ "${#faults[@]}" -gt 0 ] || exit 1
bash wipcheck/why.sh "${faults[@]}"; rc=$?
printf 'ENDS_FAULTS_EXIT %d\n' "$rc"; exit "$rc"
