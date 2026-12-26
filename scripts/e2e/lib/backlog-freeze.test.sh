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
