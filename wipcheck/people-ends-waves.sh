#!/usr/bin/env bash
# people-ends-waves.sh BASELINE ROWS: the judge's own tests and a small wave of sign-ins at the hub with ROWS ended pods and accounts on each side
set -uo pipefail
export GOMAXPROCS=12
echo "WAVES_TEST $(cd scripts/e2e/lib && python3 -I -m unittest discover -s . -p sign_in_waves_judge_test.py 2>&1 | tail -1)"
out=/work/waves/small; mkdir -p /work/waves
bash scripts/e2e/sign-in-waves.sh --baseline "$1" --evidence-dir "$out" --sessions 300 --rounds 1 --hangs 0 --ended-rows "$2"; rc=$?
echo "WAVES_EXIT $rc"; echo WAVES_COMMITS; cat "$out/commits"; echo WAVES_SUMMARY; cut -c1-4000 "$out/summary.json"; echo
LEGION_TEST_PG_DSN=postgres://nobody@192.0.2.1/none bash scripts/e2e/sign-in-waves.sh --baseline "$1" --evidence-dir "$(mktemp -d)" --sessions 4 --rounds 1 --ended-rows 200001; echo "WAVES_TOO_MANY_ROWS_EXIT $? (2 is right)"
exit "$rc"
