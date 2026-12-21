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
run_mutant 'V01-no-grace' './internal/dispatch/cievents' '^TestARunStillOpenAfterItsSuiteCompletedIsReadOnce$' ''
run_mutant 'V02-need9-not-quiet' './internal/dispatch/cievents' '^TestALongRunningJobIsNeverRead$' ''
run_mutant 'V03-proof-deliveries-only' './internal/dispatch/cievents' '^TestARepairAnswerShowingCompletionIsAProof$' ''
run_mutant 'V04-no-first-stored-fallback' './internal/dispatch/cievents' '^TestARowFirstStoredByTheBackfillIsProvedByItsFirstStoredTime$' ''
run_mutant 'V05-need1-not-current' './internal/dispatch/cievents' '^TestAReRunsOpenRunsAreNotReadOnTheEarlierAttemptsCompletion$' ''
run_mutant 'V06-wait-not-doubled' './internal/dispatch/cievents' '^TestAQuietHeadsOpenRunIsReadOnADoublingWaitAndGivesUpAt24Hours$' ''
run_mutant 'V07-every-quiet-candidate' './internal/dispatch/cievents' '^TestFiftyQueuedRunsAtOneQuietHeadGiveOneReadPerPass$' ''
run_mutant 'V08-oldest-first' './internal/dispatch/cievents' '^TestAGoneOrGivenUpObjectNeverHoldsTheQuietHeadsSlotAndHoldersGoFirst$' ''
run_mutant 'V09-former-heads-quiet' './internal/dispatch/cievents' '^TestTheQuietHeadFallbackReachesItsHeadKindsAndNoFormerHead$' ''
run_mutant 'V10-need10-no-proof' './internal/dispatch/cievents' '^TestNeedTenReadsTheAttemptHeldOpenAfterItsSuiteCompletedByIt$' ''
run_mutant 'V11-short-counts-every-run' './internal/dispatch/cievents' '^TestAShortSuiteIsListedAndOneThatIsNotShortIsNeverListed$' ''
run_mutant 'V12-suites-from-workflow-runs' './internal/dispatch/cievents' '^TestAMissingActionsSuiteIsReadOnceItsWorkflowRunCompletedAndASuiteWithNoRunNever$' ''
run_mutant 'V13-one-read-per-need' './internal/dispatch/cievents' '^TestAnObjectMatchingTwoNeedsIsReadOncePerPass$' ''
run_mutant 'V14-listing-one-request' './internal/dispatch/cievents' '^TestTheBudgetSpendsOnePerPageAndPutsNewNeedsFirst$' ''
run_mutant 'V15-read-before-first' './internal/dispatch/cievents' '^TestTheBudgetSpendsOnePerPageAndPutsNewNeedsFirst$' ''
run_mutant 'V17-actions-run-quiet' './internal/dispatch/cievents' '^TestAnActionsRunWhoseWorkflowRunIsStillOpenIsNotTheQuietHeadsObject$' ''
run_mutant 'V18-no-lacking-suite-quiet' './internal/dispatch/cievents' '^TestASuiteLostWithItsWorkflowRunIsReadAtTheQuietHead$' ''
run_mutant 'V19-no-need2' './internal/dispatch/cievents' '^TestAReRunIsNotListedAgainstTheEarlierAttemptsCompletion$' ''
run_mutant 'V20-origin-first-unsettling' './internal/dispatch/cievents' '^TestARunThatKeepsChangingIsReadOnceForEachDeliveryThatUnsettlesIt$' ''
run_mutant 'V21-no-gave-up-gap' './internal/dispatch/cievents' '^TestAQuietHeadsOpenRunIsReadOnADoublingWaitAndGivesUpAt24Hours$' ''
run_mutant 'V22-no-attempt-stub' './internal/dispatch/cievents' '^TestA403OrA404ForAMissingAttemptIsRecordedOnItsStub$' ''
run_mutant 'V23-attempt-zero-stub-kept' './internal/dispatch/cievents' '^TestStoringAnAttemptDeletesTheRunsAttemptZeroStub$' ''
run_mutant 'V24-job-row-taken-back' './internal/dispatch/cievents' '^TestJobRowsArePermanentAndPlaceRunsInTheirAttempt$' ''
run_mutant 'V25-job-handler-unregistered' './internal/dispatch/cievents' '^TestTheBuildRegistersEachCIHandler$' ''
run_mutant 'V30-listed-runs-null-placement' './internal/dispatch/cievents' '^TestARunNothingPlacesIsHeldNotPlacedBeforeTheListing$' ''
run_mutant 'V28-graphql-bot-suffix-dropped' './internal/dispatch/cievents' '^TestTheStatusReadAsksForOneContextInOneGraphQLQuery$' ''
run_mutant 'V29-graphql-creator-without-id-kept' './internal/dispatch/cievents' '^TestTheStatusReadAsksForOneContextInOneGraphQLQuery$' ''
echo '=== summary'
printf '%s\n' "${summary[@]}"
