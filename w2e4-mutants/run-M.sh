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
run_mutant 'M01-repeat-any-digest' './internal/dispatch/cievents' '^TestALaneControlAppliesOnlyAsTheNextGeneration$' ''
run_mutant 'M02-activate-while-active' './internal/dispatch/cievents' '^TestALaneControlAppliesOnlyAsTheNextGeneration$' ''
run_mutant 'M03-suspend-while-suspended' './internal/dispatch/cievents' '^TestALaneControlAppliesOnlyAsTheNextGeneration$' ''
run_mutant 'M04-time-not-the-database-clock' './internal/dispatch/cievents' '^TestALaneControlAppliesOnlyAsTheNextGeneration$' ''
run_mutant 'M05-no-gap-before-activation' './internal/dispatch/cievents' '^TestNoHeadReadsWholeBeforeTheFirstActivationOrWhileSuspended$' ''
run_mutant 'M06-suspension-not-blocking' './internal/dispatch/cievents' '^TestNoHeadReadsWholeBeforeTheFirstActivationOrWhileSuspended$' ''
run_mutant 'M07-margin-at-or-after' './internal/dispatch/cievents' '^TestAStatusIsMadeAfterOnlyMoreThanFiveMinutesAfterTheActivation$' ''
run_mutant 'M08-no-margin' './internal/dispatch/cievents' '^TestAStatusIsMadeAfterOnlyMoreThanFiveMinutesAfterTheActivation$' ''
run_mutant 'M09-status-never-made-after' './internal/dispatch/cievents' '^TestAStatusIsMadeAfterOnlyMoreThanFiveMinutesAfterTheActivation$' ''
run_mutant 'M10-run-dated-by-its-start' './internal/dispatch/cievents' '^TestACheckRunIsDatedByItsSuitesCreationNotItsStart$' ''
run_mutant 'M11-job-dated-by-newest-attempt' './internal/dispatch/cievents' '^TestAJobIsDatedByItsOwnAttemptsStart$' ''
run_mutant 'M12-cover-incomplete' './internal/dispatch/cievents' '^TestACoverClearsOnlyItsActivationWhenCompleteAndEveryAnswerIsApplied$' ''
run_mutant 'M13-cover-stale-epoch' './internal/dispatch/cievents' '^TestACoverClearsOnlyItsActivationWhenCompleteAndEveryAnswerIsApplied$' ''
run_mutant 'M14-cover-before-activation' './internal/dispatch/cievents' '^TestACoverClearsOnlyItsActivationWhenCompleteAndEveryAnswerIsApplied$' ''
run_mutant 'M15-components-unchecked' './internal/dispatch/cievents' '^TestACoverClearsOnlyItsActivationWhenCompleteAndEveryAnswerIsApplied$' ''
run_mutant 'M16-parked-ignored' './internal/dispatch/cievents' '^TestACoverClearsOnlyItsActivationWhenCompleteAndEveryAnswerIsApplied$' ''
run_mutant 'M17-any-activations-cover' './internal/dispatch/cievents' '^TestACoverClearsOnlyItsActivationWhenCompleteAndEveryAnswerIsApplied$' ''
run_mutant 'M18-head-hold-from-rows-only' './internal/dispatch/cievents' '^TestAnOlderStatusThatDecidesNothingHoldsNoHead$' ''
run_mutant 'M19-nondeciding-status-holds' './internal/dispatch/cievents' '^TestAnOlderStatusThatDecidesNothingHoldsNoHead$' ''
run_mutant 'M20-no-hold-on-replace' './internal/dispatch/cievents' '^TestAStatusIsMadeAfterOnlyMoreThanFiveMinutesAfterTheActivation$' ''
run_mutant 'M21-backfill-no-wait' './cmd/dispatch' '^TestTheBackfillStartsOnlyMoreThanTenMinutesAfterTheActivation$' ''
run_mutant 'M22-backfill-while-suspended' './cmd/dispatch' '^TestTheBackfillStartsOnlyMoreThanTenMinutesAfterTheActivation$' ''
run_mutant 'M23-backfill-before-activation' './cmd/dispatch' '^TestTheBackfillStartsOnlyMoreThanTenMinutesAfterTheActivation$' ''
echo '=== summary'
printf '%s\n' "${summary[@]}"
