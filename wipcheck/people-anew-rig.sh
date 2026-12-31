#!/usr/bin/env bash
# people-anew-rig.sh BASELINE: the rig itself, small: vet of its overlay, both plans, and one wrong server
set -uo pipefail
export GOMAXPROCS=12
echo "WAVES_TEST $(cd scripts/e2e/lib && python3 -I -m unittest discover -s . -p sign_in_waves_judge_test.py 2>&1 | tail -1)"
command -v shellcheck >/dev/null && { shellcheck -x scripts/e2e/sign-in-waves.sh; echo "WAVES_SHELLCHECK $?"; }
LEGION_WAVES_MORE="base=$2" bash scripts/e2e/sign-in-waves.sh --baseline "$1" --evidence-dir /work/waves/stops --sessions 8000 --rounds 2 --hangs 0,500; echo "WAVES_STOPS_EXIT $?"
LEGION_WAVES_PLAN=alone LEGION_WAVES_MORE="legacy-two=$1" bash scripts/e2e/sign-in-waves.sh --baseline "$1" --evidence-dir /work/waves/alone --sessions 40 --rounds 1 --hangs 0,500; echo "WAVES_ALONE_EXIT $?"
LEGION_TEST_PG_DSN=postgres://nobody@192.0.2.1/none bash scripts/e2e/sign-in-waves.sh --baseline "$1" --evidence-dir /work/waves/wrong --sessions 4 --rounds 1; echo "WAVES_WRONG_SERVER_EXIT $?"
