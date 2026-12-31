#!/usr/bin/env bash
# people-quiet-whole.sh K N: the K-th of N parts of all tests of cmd/cipherd in the build testhooks
set -uo pipefail
cd packages/envoy
git cat-file -e f6c7bb2859f81f891d4209bfe5842c6e2fa7d580 2>/dev/null || git fetch -q --depth=1 origin f6c7bb2859f81f891d4209bfe5842c6e2fa7d580
go test -tags testhooks -c -o /tmp/cipherd.test ./cmd/cipherd || exit 1
cd cmd/cipherd
all=$(/tmp/cipherd.test -test.list '^Test' 2>/dev/null | grep '^Test' | sort)
names=$(awk -v k="$1" -v n="$2" 'NR % n == k % n' <<<"$all")
printf 'QUIET_WHOLE_ALL %d PART %d\n' "$(wc -l <<<"$all")" "$(wc -l <<<"$names")"
cd ../..
go test -tags testhooks -count=1 -timeout 50m -v -run "^($(paste -sd'|' <<<"$names"))\$" ./cmd/cipherd >/tmp/whole.log 2>&1; rc=$?
printf 'QUIET_WHOLE_PASSED %d FAILED %d SKIPPED %d\n' "$(grep -c '^--- PASS' /tmp/whole.log)" "$(grep -c '^--- FAIL' /tmp/whole.log)" "$(grep -c '^--- SKIP' /tmp/whole.log)"
grep -E '^ *--- (FAIL|SKIP)|sign-ins, |^ok|^FAIL|^panic' /tmp/whole.log | cut -c1-400
[ "$rc" = 0 ] || grep -vE ' INFO | WARN |^=== |: > (POST|GET|CONNECT|PUT) |^ *(< |nats |[0-9]+ )' /tmp/whole.log | grep -E '_test\.go:[0-9]+: ' | grep -v 'sign-ins, ' | cut -c1-700 | head -60
printf 'QUIET_WHOLE_EXIT %d\n' "$rc"; exit "$rc"
