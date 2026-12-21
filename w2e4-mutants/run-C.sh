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
run_mutant 'C01-step-without-user-agent' './cmd/dispatch' '^TestEveryGitHubCallerCountsUnderItsOwnKind$' ''
run_mutant 'C02-production-reads-setting' './cmd/dispatch' '^TestOnlyTheTestBuildShortensTheOverdueWait$' ''
run_mutant 'C03-testhooks-ignores-setting' './cmd/dispatch' '^TestOnlyTheTestBuildShortensTheOverdueWait$' 'testhooks'
run_mutant 'C05-each-status-published' './cmd/dispatch' '^TestTheBackfillPublishesEachContextsNewestStatusAlone$' ''
run_mutant 'C08-statuses-only-reads-merge-groups' './cmd/dispatch' '^TestTheStatusesOnlyBackfillClearsAGapPerContext$' ''
run_mutant 'C09-full-run-skips-regapped-heads' './cmd/dispatch' '^TestTheStatusesOnlyBackfillClearsAGapPerContext$' ''
run_mutant 'C07-statuses-only-lists-no-row' './cmd/dispatch' '^TestTheStatusesOnlyBackfillClearsAGapPerContext$' ''
run_mutant 'C06-end-as-every-context-seen' './internal/dispatch/githubapp' '^TestCommitStatusListStopsOnceEveryWantedContextIsSeen$' ''
run_mutant 'C04-another-path-builds-a-step' './cmd/dispatch' '^TestOnlyStartupDeliveryBuildsOrWiresTheCIRepairStep$' ''
echo '=== summary'
printf '%s\n' "${summary[@]}"
