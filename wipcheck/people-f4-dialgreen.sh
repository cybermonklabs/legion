#!/usr/bin/env bash
set -uo pipefail
python3 -m unittest discover -s scripts/e2e/lib -p login_dispatch_judge_test.py
rc=$?
printf 'F4_DIAL_JUDGE_EXIT %d\n' "$rc"
[[ "$rc" = 0 ]] || exit "$rc"
exec bash wipcheck/people-f4-dialdiagnose.sh
