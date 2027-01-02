#!/usr/bin/env bash
# people-ends-wave-short.sh BASELINE SESSIONS ROWS: one round of the wave of sign-ins at the hub with ROWS ended pods and accounts on each side
set -uo pipefail
out=/work/waves/short; mkdir -p /work/waves
bash scripts/e2e/sign-in-waves.sh --baseline "$1" --evidence-dir "$out" --sessions "$2" --rounds 1 --hangs 0 --ended-rows "$3"; rc=$?
echo "WAVES_EXIT $rc"; echo WAVES_COMMITS; cat "$out/commits"; echo WAVES_SUMMARY; cut -c1-6000 "$out/summary.json"; echo
exit "$rc"
