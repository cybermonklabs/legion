#!/usr/bin/env bash
# Which statement is slow in the fifth edit, and does the plan that the server keeps make it slow?
# Two states (A: 25dd918a, B: 3bc1364d), three choices of plan, tables analysed or as filled. "As filled" is the condition of the two timed runs before: nothing analysed, and B's project columns filled.
# Every statement of 20 ms or more prints its plan. The times are not judged against the limits.
set -uo pipefail
root=$(cd "$(dirname "$0")/.." && pwd); bad=0 call=0
mkdir -p /work/out
for where in "$root" "$root/zz-first-state"; do
  (cd "$where/packages/envoy" && go vet -tags testhooks ./internal/dispatch/api/tests/documents) || { echo "BAD: $where does not compile"; exit 5; }
done
for filled in yes no; do
  for mode in auto force_custom_plan force_generic_plan; do
    for state in A B; do
      call=$((call + 1)); where=$root; [[ $state == B ]] || where=$root/zz-first-state
      log=/work/out/plans-$call-$state-$mode-filled-$filled.log
      EDIT_TIME_PLAN_MODE=$mode EDIT_TIME_AS_FILLED=${filled/no/} bash "$where/packages/envoy/scripts/edit-time.sh" any blocks 2 list-beside >"$log" 2>&1; code=$?
      rm -f /work/out/edit-time.log
      echo "CALL $call state=$state mode=$mode as-filled=$filled: ended with $code, $(grep -c '^EDIT' "$log") edits, $(grep -c '^PLAN ' "$log") plans"
      grep -E '^(EDIT|PLAN |PLANS OFF|EMPTIED|ANALYSED|AS FILLED|--- FAIL)' "$log" | cut -c1-330
      grep -E '^STATISTICS' "$log" | grep -E 'by-itself=[1-9]' | cut -c1-200 | sort | uniq -c
      [[ $(grep -c '^EDIT' "$log") == 30 && $(grep -c '^PLAN ' "$log") -gt 0 ]] || { echo "BAD: call $call gave no 30 edits with plans"; bad=1; tail -n 40 "$log" | cut -c1-300; }
    done
  done
done
echo "PLANS done, bad=$bad"; exit "$bad"
