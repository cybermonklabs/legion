#!/usr/bin/env bash

set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
driver="${TEST_SRCDIR:?}/${LEGION_E2E_DRIVER:?}"
[ -x "$driver" ] || { echo "FAIL: the declared test driver is not executable" >&2; exit 2; }
[ "$#" -ge 1 ] || { echo "FAIL: name the witness tests to run" >&2; exit 2; }
run="^($(IFS='|'; echo "$*"))\$"
log=$(mktemp "${TMPDIR:-/tmp}/supplied-plan-witness.XXXXXXXX")
cd "$root/packages/daemon/internal/daemon"
status=0
"$driver" -test.count=1 -test.v -test.run "$run" 2>&1 | tee "$log" || status=$?
[ "$status" -eq 0 ] || exit "$status"
for name in "$@"; do
  grep -q -- "^--- PASS: $name " "$log" || { echo "FAIL: no --- PASS line for $name" >&2; exit 1; }
done
