#!/usr/bin/env bash
# Times the edit "list-beside" of the shape "blocks" on two states of the repository in one pod, in turns.
# A is the state of the first timed run (25dd918a), in zz-first-state; B is today's code (3bc1364d: main at b0f5b948 with #15743's 07970978 and every part of the edit time), in the root.
# Both databases hold rows as they are stored before the background fill of the project columns: A has no such columns, and B's are emptied after the fill of the shape. No background fill runs.
# Both databases are vacuumed and analysed after the fill of the shape, as B's always was after its columns were emptied. A's was not in the trial before this script's first run.
#
# Laid down before the run:
#   - Eight calls in the order A B B A A B B A, three runs each, and no call is left out or repeated.
#   - Each edit whose control writes were quiet counts. A row is one situation and one edit.
#   - A row of a state is over when the median of its counted edits from all four calls is over a limit.
#   - B is slower than A in a row when the median request or hold is more than 10% higher
#     and the two-sided rank test over the counted edits gives p < 0.01.
#   - The row in question is situation=write edit=4. The other 19 rows are printed beside it.
set -uo pipefail
root=$(cd "$(dirname "$0")/.." && pwd)
processor=$1
status=0 call=0
for where in "$root" "$root/zz-first-state"; do
  (cd "$where/packages/envoy" && go vet -tags testhooks ./internal/dispatch/api/tests/documents) || { echo "BAD: $where does not compile"; exit 5; }
done
for state in A B B A A B B A; do
  call=$((call + 1))
  where=$root; [[ $state == B ]] || where=$root/zz-first-state
  echo "CALL $call state=$state start=$(date -u +%TZ)"
  bash "$where/packages/envoy/scripts/edit-time.sh" "$processor" blocks 3 list-beside
  code=$?
  [[ ! -f /work/out/edit-time.log ]] || mv /work/out/edit-time.log "/work/out/edit-time-$call-$state.log"
  ((code != 4)) || exit 4
  ((code == 0)) || { status=$code; echo "CALL $call state=$state ended with $code"; }
done
echo "BOTH STATES done, status=$status"
exit "$status"
