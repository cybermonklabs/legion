#!/usr/bin/env bash
# people-final-clock.sh: the short form of the case dispatch-outage on the tree as it is, and with both times of memberDeadline from the machine's clock; then the tests of natscallout with that line. An experiment in the job's own copy, no repair
set -uo pipefail
export PYTHONDONTWRITEBYTECODE=1 GOMAXPROCS=8
short() { # NAME
  local d=/work/follower-evidence/$1 rc; mkdir -p "$d"; bash scripts/e2e/login-dispatch-follower.sh --case dispatch-outage --short --evidence-dir "$d/outage" >"$d.log" 2>&1; rc=$?
  grep -aE '^( *---|panic|login-dispatch-follower:)|outage_test\.go:[0-9]+' "$d.log" | cut -c1-400
  python3 - "$1" "$d/outage/events.jsonl" <<'PY'
import collections, json, sys
rows = [json.loads(l) for l in open(sys.argv[2])]
print("CLOCK_REFUSED_AGAIN", sys.argv[1], dict(collections.Counter(f"{r['loss']}/{r['service']}" for r in rows if r["kind"] == "login" and r["reason"] == "path_try_again")), "of", sum(r["kind"] == "login" for r in rows), "sign-ins")
PY
  tr -d '\n' <"$d/outage/summary.json" | cut -c1-600; printf '\nCLOCK_%s_EXIT %d\n' "$1" "$rc"
}
short asitis
f=packages/envoy/internal/cipher/natscallout/decide.go
sed -i 's/deps\.clock()\.WithDeadline(ctx, memberDeadline(ctx, deps\.clock()\.Now()))/context.WithDeadline(ctx, memberDeadline(ctx, time.Now()))/' "$f"
git diff -U0 -- "$f"; git diff --quiet -- "$f" && { echo "CLOCK_NOT_CHANGED"; exit 1; }
short machineclock
go -C packages/envoy test -tags testhooks -count=1 -v -timeout 900s ./internal/cipher/natscallout/ >/tmp/clock.log 2>&1; rc=$?
grep -E '^(ok|FAIL|panic)|^ *--- FAIL|_test\.go:[0-9]+: ' /tmp/clock.log | grep -vE 'testnats:' | cut -c1-300 | tail -20
echo "CLOCK_TESTS passed $(grep -c '^--- PASS' /tmp/clock.log) failed $(grep -c '^--- FAIL' /tmp/clock.log)"; printf 'CLOCK_TESTS_EXIT %d\n' "$rc"
