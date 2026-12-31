#!/usr/bin/env bash
# people-revd-long.sh: the table test's own time, the judge's tests, the script's other cases compiled, then the outage in its eleven real minutes
set -uo pipefail
export PYTHONDONTWRITEBYTECODE=1
go -C packages/envoy test -tags testhooks -count=1 -timeout 10m -v -run 'TestTheHubJudgesByDispatchs' ./cmd/cipherd/ 2>&1 | grep -E '^(--- |ok|FAIL|panic)'
python3 -m unittest discover -s scripts/e2e/lib -p login_dispatch_judge_test.py 2>&1 | tail -4
bash scripts/e2e/login-dispatch-follower.sh --case dispatch-outage --baseline "$(git rev-parse HEAD)"; printf 'REVD_WRONG_INPUT_EXIT %d, want 2\n' $?
for case in wave distance; do
  d=$(mktemp -d); bash scripts/e2e/login-dispatch-follower.sh --case "$case" --compile-only --baseline 65258bb2fefa40652fbdaddb3faa5b8662d0a88c --evidence-dir "$d" >"$d.log" 2>&1; printf 'REVD_COMPILE %s exit %d: %s\n' "$case" $? "$(tail -1 "$d.log")"
done
bash wipcheck/people-revd-outage.sh full
