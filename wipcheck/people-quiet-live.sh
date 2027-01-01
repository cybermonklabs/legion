#!/usr/bin/env bash
# people-quiet-live.sh: the tests of cmd/cipherd in each file that names the hub, the login's database, a migration or readiness
set -uo pipefail
cd packages/envoy
names=$(grep -hoE '^func Test[A-Za-z0-9_]+' $(grep -lE 'NATS|nats|oginDatabase|igrat|healthz|LoginReady' cmd/cipherd/*_test.go) | sed 's/func //' | grep -v '^TestMain$' | sort -u)
printf 'QUIET_LIVE_TESTS %d\n' "$(wc -l <<<"$names")"
go test -tags testhooks -count=1 -timeout 28m -v -run "^($(paste -sd'|' <<<"$names"))\$" ./cmd/cipherd >/tmp/live.log 2>&1; rc=$?
printf 'QUIET_LIVE_PASSED %d FAILED %d SKIPPED %d\n' "$(grep -c '^--- PASS' /tmp/live.log)" "$(grep -c '^--- FAIL' /tmp/live.log)" "$(grep -c '^--- SKIP' /tmp/live.log)"
grep -E '^ *--- (FAIL|SKIP)|sign-ins, |^ok|^FAIL|^panic' /tmp/live.log | cut -c1-400
grep -vE ' INFO | WARN |^=== |: > (POST|GET|CONNECT|PUT) |^ *(< |nats |[0-9]+ )' /tmp/live.log | grep -E '_test\.go:[0-9]+: ' | grep -v 'sign-ins, ' | cut -c1-700 | head -60
printf 'QUIET_LIVE_EXIT %d\n' "$rc"; exit "$rc"
