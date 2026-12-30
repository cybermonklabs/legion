#!/usr/bin/env bash
set -uo pipefail
judge=scripts/e2e/lib/login-dispatch-judge.py
kept=$(mktemp)
cp "$judge" "$kept"
git fetch -q --no-tags --depth=1 origin 7f405e532e14de793f1572fcac7f3e1c8e6ad9d0 && git show "FETCH_HEAD:$judge" >"$judge" || exit 2
python3 -m unittest discover -s scripts/e2e/lib -p login_dispatch_judge_test.py
printf 'F4_CONTROL_RULE_RED_EXIT %d\n' "$?"
cp "$kept" "$judge"
rm -f -- "$kept"
python3 -m unittest discover -v -s scripts/e2e/lib -p login_dispatch_judge_test.py
rc=$?
printf 'F4_CONTROL_RULE_GREEN_EXIT %d\n' "$rc"
exit "$rc"
