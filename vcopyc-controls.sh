#!/usr/bin/env bash
set -uo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")" || exit 2
if (($# == 0)); then
  printf '%s\n' 'usage: vcopyc-controls.sh "CRnn|patch-name|case-timeout|lowest-test-name|lowest-assertion-regex|case-assertion-regex" ...' >&2
  exit 2
fi
logs=$(mktemp -d "${TMPDIR:-/tmp}/vcopyc-controls.XXXXXX") || exit 2
printf 'CONTROL_LOGS=%s\n' "$logs"
active=""
cleanup() {
  if [[ -n $active ]]; then
    if git apply -R "$active"; then
      printf '=== CONTROL cleanup: reversed %s\n' "$active"
      active=""
    else
      printf '=== CONTROL cleanup: reversal failed for %s\n' "$active" >&2
      return 1
    fi
  fi
}
trap 'cleanup || exit 1' EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
judge() {
  local output=$1 status=$2 expected=$3 assertion=$4
  local named=false line matched=false
  if ((status == 124 || status == 137)); then
    printf 'OUTCOME=command-timeout\n'
    return 1
  fi
  if grep -a -E -q 'panic:|\[build failed\]|\[setup failed\]|no tests to run|^go: (cannot|error|downloading.*failed)' "$output"; then
    printf 'OUTCOME=setup-build-or-panic\n'
    return 1
  fi
  while IFS= read -r line; do
    if [[ $line == "--- FAIL: $expected ("* || $line == *"    --- FAIL: $expected ("* ]]; then
      named=true
    fi
  done < "$output"
  if ((status != 1)) || [[ $named != true ]]; then
    printf 'OUTCOME=missing-expected-failure exit=%s expected=%s\n' "$status" "$expected"
    return 1
  fi
  while IFS= read -r line; do
    if [[ $line =~ _test\.go:[0-9]+: ]] && [[ $line =~ $assertion ]]; then
      matched=true
    fi
  done < "$output"
  if [[ $matched != true ]]; then
    printf 'OUTCOME=unexpected-assertion expected=%s\n' "$assertion"
    return 1
  fi
  printf 'OUTCOME=expected-assertion expected=%s\n' "$expected"
}
failed=0
for item in "$@"; do
  IFS='|' read -r case name ctimeout expected lowest_assertion case_assertion extra <<< "$item"
  if [[ ! $case =~ ^CR([3-6][0-9]|7[0-3])$ || ! $name =~ ^[a-z0-9-]+$ || -z $ctimeout || ! $expected =~ ^Test[A-Za-z0-9_]+$ || -z $lowest_assertion || -z $case_assertion || -n ${extra:-} ]]; then
    printf '=== CONTROL invalid proof specification: %s\n' "$item" >&2
    failed=1
    continue
  fi
  patch=packages/envoy/internal/fanout/controls/$name.patch
  printf '=== CONTROL %s on TestMarksVCopy15%s\n' "$name" "$case"
  lowest=""
  if [[ -r $patch ]]; then
    while IFS= read -r line; do
      if [[ $line == '  go -C packages/envoy test '* ]]; then
        lowest=${line#  }
        break
      fi
    done < "$patch"
  fi
  if [[ -z $lowest ]]; then
    printf '=== CONTROL %s: missing lowest-test command\n' "$name" >&2
    failed=1
    continue
  fi
  if ! git apply --check "$patch" || ! git apply "$patch"; then
    printf '=== CONTROL %s: patch setup failed\n' "$name" >&2
    failed=1
    continue
  fi
  active=$patch
  git diff --stat || failed=1
  if [[ $lowest != *' -timeout '* ]]; then
    lowest="$lowest -timeout ${LOWEST_TIMEOUT:-3m}"
  fi
  printf '=== CONTROL %s: lowest command: %s -p 1 -v\n' "$name" "$lowest"
  timeout 900 bash -c "$lowest -p 1 -v" 2>&1 | tee "$logs/$name.lowest.log"
  statuses=("${PIPESTATUS[@]}")
  if ((statuses[1] != 0)); then failed=1; fi
  judge "$logs/$name.lowest.log" "${statuses[0]}" "$expected" "$lowest_assertion" || failed=1
  printf '=== CONTROL %s: case command: go -C packages/envoy test -tags natslive -p 1 -parallel 1 -count=1 -v -timeout %s -run ^TestMarksVCopy15%s$ ./internal/fanout/markcheck\n' "$name" "$ctimeout" "$case"
  go -C packages/envoy test -tags natslive -p 1 -parallel 1 -count=1 -v -timeout "$ctimeout" -run "^TestMarksVCopy15${case}\$" ./internal/fanout/markcheck 2>&1 | tee "$logs/$name.case.log"
  statuses=("${PIPESTATUS[@]}")
  if ((statuses[1] != 0)); then failed=1; fi
  judge "$logs/$name.case.log" "${statuses[0]}" "TestMarksVCopy15$case" "$case_assertion" || failed=1
  if ! cleanup; then
    failed=1
    break
  fi
done
printf 'CONTROL_BATCH_EXIT=%s\n' "$failed"
exit "$failed"
