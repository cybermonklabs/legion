#!/usr/bin/env bash
# Runs each W2-E4 mutant: apply, test, revert.
set -u
D=$(cd "$(dirname "$0")" && pwd)
cd "$(git rev-parse --show-toplevel)"
summary=()
run_mutant() {
  local id=$1 pkg=$2 test=$3 tags=$4 out
  out=$(mktemp)
  echo "=== $id"
  if ! git apply "$D/$id.patch"; then summary+=("$id PATCH-FAILED"); return; fi
  ( cd packages/envoy && go test ${tags:+-tags $tags} -count=1 -run "$test" "$pkg" ) > "$out" 2>&1; local rc=$?
  tail -25 "$out"
  local v
  if [ $rc -eq 0 ]; then v=SURVIVED; elif grep -q -- '--- FAIL' "$out"; then v=CAUGHT; else v=BUILD-OR-RUN-FAILED; fi
  echo "$id $v"; summary+=("$id $v")
  git apply -R "$D/$id.patch"
}
run_mutant 'D01-caller-dropped' './internal/dispatch/delivery' '^TestTheRepairsCallsCountUnderCIRepair$' ''
run_mutant 'D02-listed-runs-as-answers' './internal/dispatch/delivery' '^TestRepairAnswersAreCountedByNeedAndResult$' ''
run_mutant 'D03-every-message-counted' './internal/dispatch/delivery' '^TestRepairAnswersAreCountedByNeedAndResult$' ''
run_mutant 'D04-failed-listing-uncounted' './internal/dispatch/delivery' '^TestAListingWhosePublishFailsIsCountedFailedOnce$' ''
run_mutant 'D05-cutoff-now' './internal/dispatch/delivery' '^TestAnIntakeThatIsBehindOrStuckRepairsNothingStillInTheStream$' ''
run_mutant 'D06-no-stuck-test' './internal/dispatch/delivery' '^TestAnIntakeThatIsBehindOrStuckRepairsNothingStillInTheStream$' ''
run_mutant 'D07-idle-worker-holds-cutoff' './internal/dispatch/delivery' '^TestAnIdleWorkerDoesNotHoldBackTheCutoff$' ''
run_mutant 'D08-gave-up-log-every-pass' './internal/dispatch/delivery' '^TestTheGaveUpGaugeAndOneLogPerObject$' ''
run_mutant 'D09-repair-not-in-pass' './internal/dispatch/delivery' '^TestTheDeliveryReconcileRunsTheRepairWithNoDeliverySettings$' ''
run_mutant 'D10-no-run-stub' './internal/dispatch/delivery' '^TestA403OrA404ForAJobsMissingRunIsRecordedOnItsStub$' ''
run_mutant 'D11-no-suite-stub' './internal/dispatch/delivery' '^TestA403OrA404ForALackingSuiteIsRecordedOnItsStub$' ''
run_mutant 'D12-job-handler-unregistered' './internal/dispatch/delivery' '^TestAWorkflowJobMessageIsAppliedToItsJobRow$' ''
echo '=== summary'
printf '%s\n' "${summary[@]}"
