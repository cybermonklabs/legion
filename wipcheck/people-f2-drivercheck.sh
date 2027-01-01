#!/usr/bin/env bash
set -uo pipefail
printf 'F2_DRIVER_CHECK_HEAD %s\n' "$(git rev-parse HEAD)"
python3 -m unittest discover -s scripts/e2e/lib -p login_dispatch_judge_test.py
rc=$?
printf 'F2_DRIVER_JUDGE_EXIT %d\n' "$rc"
[ "$rc" = 0 ] || exit "$rc"
bash -n scripts/e2e/login-dispatch-follower.sh
rc=$?
printf 'F2_DRIVER_SHELL_EXIT %d\n' "$rc"
[ "$rc" = 0 ] || exit "$rc"
bash scripts/e2e/login-dispatch-follower.sh --case wrong
rc=$?
printf 'F2_DRIVER_WRONG_INPUT_EXIT %d\n' "$rc"
[ "$rc" = 2 ] || exit 1
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
for name in binding driver measure network; do
  cp "scripts/e2e/lib/login-dispatch-$name.go.txt" "$work/$name.go"
done
formatting=$(gofmt -l "$work"/*.go)
rc=$?
printf '%s' "$formatting"
[ "$rc" = 0 ] && [ -z "$formatting" ] || exit 1
bash scripts/e2e/login-dispatch-follower.sh --case distance --sessions 12 --rounds 1 --compile-only --baseline 46d9861aafd4a40639ace02ec74444978f6b0b79 --evidence-dir "$work/evidence"
rc=$?
printf 'F2_DRIVER_COMPILE_EXIT %d\n' "$rc"
exit "$rc"
