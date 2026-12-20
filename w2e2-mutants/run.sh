#!/usr/bin/env bash
# Runs each W2-E2 mutant: apply, test, revert.
set -u
D=$(cd "$(dirname "$0")" && pwd)
cd "$(git rev-parse --show-toplevel)"
summary=()
run_mutant() {
  local id=$1 pkg=$2 test=$3 out
  out=$(mktemp)
  echo "=== $id"
  if ! git apply "$D/$id.patch"; then summary+=("$id PATCH-FAILED"); return; fi
  ( cd packages/envoy && go test -count=1 -run "$test" "$pkg" ) > "$out" 2>&1; local rc=$?
  tail -25 "$out"
  local v
  if [ $rc -eq 0 ]; then v=SURVIVED; elif grep -q -- '--- FAIL' "$out"; then v=CAUGHT; else v=BUILD-OR-RUN-FAILED; fi
  echo "$id $v"; summary+=("$id $v")
  git apply -R "$D/$id.patch"
}
run_mutant 'E2-01-every-not-current-suite-a-gap' './internal/dispatch/cievents' '^TestAQueuedSuiteThatNoRunNamesIsNoGap$'
run_mutant 'E2-02-reason-fixed-at-running' './internal/dispatch/cievents' '^TestAHeldSuiteRunsWhileItsReRunRunsAndIsMissingOnceTheReRunCompleted$'
echo '=== summary'
printf '%s\n' "${summary[@]}"
