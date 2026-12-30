#!/usr/bin/env bash
# people-f4cuts-faults.sh live|other: the faults that a live cut names, or every other fault in a file that this change touches
set -uo pipefail
export GOMAXPROCS=8
live='TestHeldPersonCutsWithoutAnotherTokenRequest|TestOneLostProjectGetsNewAuthority|TestLimitedMemberLossCutsWithoutPrivateRowChange'
faults=()
while IFS= read -r file; do
  if grep -qE "^# must fail: ($live)\$" "$file"; then kind=live
  elif grep -qE '^\+\+\+ b/packages/envoy/internal/(cipher/natscallout/stored_path|login/people/rights/view)\.go' "$file"; then kind=other
  else continue; fi
  [ "$kind" != "$1" ] || faults+=("$(basename "$file" .patch)")
done < <(find packages/envoy -path '*testdata/mutants/*.patch' | sort)
printf 'CUTS_FAULTS_%s %d: %s\n' "$1" "${#faults[@]}" "${faults[*]}"
bash wipcheck/why.sh "${faults[@]}"
rc=$?; printf 'CUTS_FAULTS_%s_EXIT %d\n' "$1" "$rc"; exit "$rc"
