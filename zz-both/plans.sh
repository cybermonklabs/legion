#!/usr/bin/env bash
# Which statement is slow in the fifth edit when no table has statistics? Run it with autovacuum=off, so that nothing analyses the tables.
# Two states (A: 25dd918a, B: 3bc1364d), three choices of plan, tables analysed or as filled. "As filled" is the condition of the two timed runs before: nothing analysed, and B's project columns filled.
# Every statement of 2 ms or more prints its plan into the call's log in /work/out, and the ones of 20 ms or more are listed here. The times are not judged against the limits.
set -uo pipefail
root=$(cd "$(dirname "$0")/.." && pwd); bad=0 call=0
mkdir -p /work/out
for where in "$root" "$root/zz-first-state"; do
  (cd "$where/packages/envoy" && go vet -tags testhooks ./internal/dispatch/api/tests/documents) || { echo "BAD: $where does not compile"; exit 5; }
done
for filled in yes; do
  for mode in auto force_custom_plan; do
    for state in A B; do
      call=$((call + 1)); where=$root; [[ $state == B ]] || where=$root/zz-first-state
      log=/work/out/plans-$call-$state-$mode-filled-$filled.log
      EDIT_TIME_PLAN_MODE=$mode EDIT_TIME_AS_FILLED=${filled/no/} bash "$where/packages/envoy/scripts/edit-time.sh" any blocks 1 list-beside >"$log" 2>&1; code=$?
      rm -f /work/out/edit-time.log
      echo "CALL $call state=$state mode=$mode as-filled=$filled: ended with $code, $(grep -c '^EDIT' "$log") edits, $(grep -c '^PLAN ' "$log") plans"
      grep -E '^(processor|EDIT|PLAN duration: ([2-9][0-9]|[0-9]{3,})[.]|PLANS OFF|EMPTIED|ANALYSED|AS FILLED|--- FAIL)' "$log" | cut -c1-330
      echo "tables with statistics: $(grep -E '^STATISTICS' "$log" | grep -c 'known=true'), without: $(grep -E '^STATISTICS' "$log" | grep -c 'known=false')"
      ! grep -E '^STATISTICS' "$log" | grep -q 'known=true' || { echo "BAD: call $call has a table with statistics"; bad=1; }
      [[ $(grep -c '^EDIT' "$log") -ge 15 && $(grep -c '^PLAN ' "$log") -gt 0 ]] || { echo "BAD: call $call gave no 15 edits with plans"; bad=1; tail -n 60 "$log" | cut -c1-300; ((call > 2)) || exit 1; }
    done
  done
done
echo "PLANS done, bad=$bad"; exit "$bad"
