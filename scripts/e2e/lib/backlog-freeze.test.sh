#!/usr/bin/env bash
set -euo pipefail

root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../../.." && pwd -P)
work=$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/backlog-freeze.XXXXXXXX")
trap 'rm -rf -- "$work"' EXIT

# shellcheck source-path=SCRIPTDIR source=backlog-freeze.sh
. "$root/scripts/e2e/lib/backlog-freeze.sh"
run_dir=$work
freeze_stop_ms=1700000000000
printf '%s\n' 1699999998000 1699999999000 1700000000000 >"$work/detached-before.log"
cp "$work/detached-before.log" "$work/detached-after.log"
printf '%s\n' 1700000010000 >>"$work/detached-after.log"
[[ $(freeze_late detached) == $'0\t0' ]]
printf '%s\n' 1700000010001 >>"$work/detached-after.log"
[[ $(freeze_late detached) == $'1\t1700000010001' ]]
: >"$work/detached-after.log"
if freeze_late detached; then echo 'an empty witness was treated as stopped' >&2; exit 1; fi
printf 'PASS lib/backlog-freeze.sh freeze_late\n'

# A window the driver cannot sample twice still asks for one sample: a zero would let an empty
# queue-window.jsonl satisfy "the queue held the fixture entry alone through the observation".
[[ $(freeze_window_want 30000) == 2 ]]
[[ $(freeze_window_want 24000) == 2 ]]
[[ $(freeze_window_want 11999) == 1 ]]
[[ $(freeze_window_want 0) == 1 ]]
printf 'PASS lib/backlog-freeze.sh freeze_window_want\n'

# lib/rig.sh's until_true ends a timed-out wait with fail, which exits 1, so a wait that gave up
# would leave the control arm on exit 1, its pass mark, with no writer timestamp read. The driver's
# waits take the timeout_hook rig.sh runs first, so every timeout is exit 3 in either arm.
timed_out_wait() {
  local arm=$1 status=0
  (
    freeze_control=$arm
    fail() { printf 'FAIL backlog-freeze: %s\n' "$*" >&2; exit 1; }
    until_true() {
      local limit=$1 what=$2
      shift 2
      if [ -n "$timeout_hook" ]; then "$timeout_hook" || true; fi
      fail "timed out after ${limit}s (1 polls) waiting for $what"
    }
    timeout_hook=''
    freeze_wait 1 'a condition that never holds' 'the condition never held while the driver waited' false
  ) 2>"$work/wait-$arm.err" || status=$?
  printf '%s\n' "$status"
}

for arm in 0 1; do
  [[ $(timed_out_wait "$arm") == 3 ]]
  grep -qF 'UNKNOWN backlog-freeze: the condition never held while the driver waited' "$work/wait-$arm.err"
done
printf 'PASS lib/backlog-freeze.sh freeze_wait\n'
