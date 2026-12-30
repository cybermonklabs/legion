#!/usr/bin/env bash
set -uo pipefail
printf 'F2_DRIVER_RED_HEAD %s\n' "$(git rev-parse HEAD)"
python3 -m unittest discover -s scripts/e2e/lib -p login_dispatch_judge_test.py
rc=$?
printf 'F2_DRIVER_RED_EXIT %d\n' "$rc"
exit "$rc"
