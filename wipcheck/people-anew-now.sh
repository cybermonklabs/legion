#!/usr/bin/env bash
# people-sharednow-waves.sh BASELINE: the smallest case of the waves, one round, and one wrong server
set -uo pipefail
export GOMAXPROCS=16
echo "WAVES_TEST $(cd scripts/e2e/lib && python3 -I -m unittest discover -s . -p sign_in_waves_judge_test.py 2>&1 | tail -1)"
bash scripts/e2e/sign-in-waves.sh --baseline "$1" --evidence-dir /work/waves --rounds 1 --hangs 0,500; echo "WAVES_EXIT $?"
LEGION_TEST_PG_DSN=postgres://nobody@192.0.2.1/none bash scripts/e2e/sign-in-waves.sh --baseline "$1" --evidence-dir /work/wrong --sessions 4 --rounds 1; echo "WAVES_WRONG_SERVER_EXIT $?"
