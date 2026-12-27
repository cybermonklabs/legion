#!/usr/bin/env bash
# The mutation controls of cf-rebuild's judgements: for each predicate, a copy of
# packages/envoy/internal/dispatch/indexupkeep/upkeeptest/judge.go whose judgement of that
# predicate answers nil at once, given to `go test` as an overlay, must make that predicate's row of
# TestEachCaseJudgementFailsOnItsWrongReading fail; and the unchanged file must pass every row. A row
# that still passed with its judgement gone would not be able to fail.
# usage: index-upkeep-judge-controls.sh <evidence directory>
# The evidence directory gets one log per judgement and controls.txt, a line per predicate.
set -euo pipefail
root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)
out=${1:?usage: index-upkeep-judge-controls.sh <evidence directory>}
mkdir -p "$out"
package=$root/packages/envoy/internal/dispatch/indexupkeep/upkeeptest
judge=$package/judge.go
test_name=TestEachCaseJudgementFailsOnItsWrongReading
work=$(mktemp -d "${TMPDIR:-/tmp}/judge-controls.XXXXXXXX")
trap 'rm -rf "$work"' EXIT

# Each judgement and the predicates whose rows its mutant must fail.
controls=(
  "judgeRebuildOIDs rebuild_oids"
  "judgeOptionAfterRebuilds option_after_rebuilds"
  "judgeUntouched unnamed_untouched"
  "judgeFirstSight first_sight_kept"
  "judgeRebuiltAtOnce off_rebuilt_at_once"
  "judgeOptionReset option_reset"
  "judgeOptionLockBounded option_lock_bounded"
  "judgeNamedElsewhereKept named_elsewhere_kept"
  "judgeInsideSettleKept inside_settle_kept"
  "judgeSettledReset settled_reset"
  "judgeRebuilt partition_due"
  "judgeRebuiltBySize size_by_predicate"
  "judgeNoStart inserts_start_nothing orphan_blocks"
  "judgeRefusal disk_present_only busy_per_sample load_at_bar load_fresh gauge_error_refuses other_builds_refuses pause_refuses freezing_refuses counters_reset_due"
  "judgeAdmitted admitted_when_clear"
  "judgeCleanupPauseOnly cleanup_pause_only"
  "judgeOneWorker cleanup_one_worker"
  "judgeOrphanHoldsKey orphan_holds_key"
  "judgeFoundCompletion found_names_oids"
  "judgeCleanupFound cleanup_found"
  "judgeUnfinishedRetried unfinished_retried"
  "judgeForeignBuildKept foreign_build_kept"
  "judgeLeftoverDropped leftover_dropped"
  "judgeReleaseFirst release_first"
  "judgeReleaseAfterDeadlock release_after_deadlock"
  "judgeForeignLockKept foreign_lock_kept"
  "judgeCompletesAfterGiveWays completes_after_give_ways"
  "judgeFreezingCancel freezing_cancel"
  "judgeEnded cancel_not_failure terminate_not_failure restart_logged failure_retried"
  "judgeOneAtATime one_at_a_time"
  "judgeFreezeBeside freeze_beside"
  "judgeAllRebuiltFirst all_rebuilt_first"
  "judgeDeadCleared dead_cleared"
  "judgeDeadEntriesGone dead_entries_gone"
  "judgeBtreeUntouched btree_untouched"
  "judgeCleanupRerun cleanup_rerun"
  "judgeStaleRestarts stale_restarts"
  "judgeRetiredKept retired_kept"
  "judgeNoGaugeOnce no_gauge_once"
  "judgeWarnedEachPass warned_each_pass"
  "judgeAgesSurvive ages_survive_restart"
  "judgeHoldSurvives hold_survives_restart"
  "judgeRefusalRetried refusal_retried"
  "judgeRunsPastDeadline runs_past_deadline"
  "judgeOtherDatabaseIgnored other_database_ignored"
  "judgeFreezeRuns freeze_runs"
  "judgeCycleGoesOn cycle_goes_on"
  "judgeCycleWithinLimit cycle_within_limit"
)

# The unchanged judgements pass every row: a control that fails only because the test already fails
# proves nothing.
go -C "$root/packages/envoy" test -count=1 -run "^$test_name\$" -v ./internal/dispatch/indexupkeep/upkeeptest/ > "$out/unchanged.log" 2>&1 ||
  { echo "the unchanged judgements fail; see $out/unchanged.log" >&2; exit 1; }

: > "$out/controls.txt"
failed=0
rows=0
for control in "${controls[@]}"; do
  read -r function predicates <<< "$control"
  mutant=$work/$function.go
  # The mutant answers nil before the judgement's first statement; its signature is one line.
  awk -v fn="$function" '
    $0 ~ "^func " fn "\\(" { if ($0 !~ /\{$/) { exit 3 } print; print "\treturn nil"; found++; next }
    { print }
    END { if (found != 1) exit 4 }
  ' "$judge" > "$mutant" || { echo "$function: no single one-line signature in judge.go" >&2; exit 1; }
  printf '{"Replace":{"%s":"%s"}}\n' "$judge" "$mutant" > "$work/$function.json"
  pattern=$(tr ' ' '|' <<< "$predicates")
  log=$out/$function.log
  # A build that failed ran no row: it is tried once more, and never read as a row that passed.
  for attempt in 1 2; do
    go -C "$root/packages/envoy" test -count=1 -overlay "$work/$function.json" \
      -run "^$test_name\$/^($pattern)\$" -v ./internal/dispatch/indexupkeep/upkeeptest/ > "$log" 2>&1 || :
    grep -q '\[build failed\]' "$log" || break
    cp "$log" "$log.attempt$attempt"
  done
  for predicate in $predicates; do
    rows=$((rows + 1))
    if grep -q -- "--- FAIL: $test_name/$predicate " "$log"; then
      printf '%s %s fails with %s answering nil\n' ok "$predicate" "$function" >> "$out/controls.txt"
    elif grep -q -- "--- PASS: $test_name/$predicate " "$log"; then
      printf '%s %s still passes with %s answering nil\n' FAIL "$predicate" "$function" >> "$out/controls.txt"
      failed=1
    else
      printf '%s %s did not run with %s answering nil; see %s\n' FAIL "$predicate" "$function" "$log" >> "$out/controls.txt"
      failed=1
    fi
  done
done
listed=$(grep -c -- "--- PASS: $test_name/" "$out/unchanged.log" || :)
if [ "$listed" -ne "$rows" ]; then
  echo "the test has $listed rows and the controls name $rows predicates; each row needs its control" >&2
  failed=1
fi
cat "$out/controls.txt"
exit "$failed"
