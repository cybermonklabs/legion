#!/usr/bin/env bash
# Runs each W2-E1 mutant: apply, test, revert.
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
run_mutant 'E1-01-bound-at-the-hold' './internal/dispatch/delivery' '^TestTheIntakeExportsWhetherItHoldsABoundDurable$'
run_mutant 'E1-02-gap-a-fetch-wait-early' './internal/dispatch/delivery' '^TestAGapWatchRecordsNoGapForAMessageNotYetPastMaxAge$'
run_mutant 'E1-08-time-rule-on-the-first-clock' './internal/dispatch/delivery' '^TestAMessageThatExpiresBetweenTheClockAndTheOldestReadRecordsAGap$'
run_mutant 'E1-09-quiet-stamp-on-the-second-clock' './internal/dispatch/delivery' '^TestAQuietCheckStampsBehindSinceWithTheClockReadBeforeTheDurable$'
run_mutant 'E1-03-pull-waits-out-its-expiry' './internal/bus' '^TestAPullReturnsOnceAMessageIsThereAndAQuietPullWaitsOutItsExpiry$'
run_mutant 'E1-04-missing-counter-reads-zero' './loadtest/cmd/ci-webhook-replay' '^TestMissingDataReadsUnknownAndNeverPasses$'
run_mutant 'E1-05-reset-reads-a-negative-rate' './loadtest/cmd/ci-webhook-replay' '^TestACounterResetReadsUnknownAndADeclaredUnsampledCounterReadsZero$'
run_mutant 'E1-07-late-send-dropped' './loadtest/cmd/ci-webhook-replay' '^TestAStalledReplaySendsWhatItHeldUpAndRecordsHowLate$'
run_mutant 'E1-06-catch-up-window-left-open' './loadtest/cmd/ci-webhook-replay' '^TestTheCatchUpBoundaryIsTenMinutesAfterTheTenXEnd$'
echo '=== summary'
printf '%s\n' "${summary[@]}"
