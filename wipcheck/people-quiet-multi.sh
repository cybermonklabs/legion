#!/usr/bin/env bash
# people-quiet-multi.sh: vet of cmd/cipherd with the tag multiprocess, and each test of the files that only this tag builds
set -uo pipefail
cd packages/envoy
go vet -tags testhooks,multiprocess ./cmd/cipherd; printf 'VET_multiprocess %d\n' "$?"
names=$(grep -hoE '^func Test[A-Za-z0-9_]+' $(grep -lE '^//go:build multiprocess' cmd/cipherd/*_test.go) | sed 's/func //' | sort -u)
printf 'QUIET_MULTI_TESTS %d\n' "$(wc -l <<<"$names")"
go test -tags testhooks,multiprocess -count=1 -timeout 28m -v -run "^($(paste -sd'|' <<<"$names"))\$" ./cmd/cipherd >/tmp/multi.log 2>&1; rc=$?
printf 'QUIET_MULTI_PASSED %d FAILED %d SKIPPED %d\n' "$(grep -c '^--- PASS' /tmp/multi.log)" "$(grep -c '^--- FAIL' /tmp/multi.log)" "$(grep -c '^--- SKIP' /tmp/multi.log)"
printf 'QUIET_MULTI_STARTED %d\n' "$(grep -cE '^=== RUN +Test[^/]*$' /tmp/multi.log)"
grep -E '^ *--- (PASS|FAIL|SKIP)|^ok|^FAIL|^panic' /tmp/multi.log | cut -c1-300
[ "$rc" = 0 ] || grep -vE ' INFO |^=== ' /tmp/multi.log | grep -E -A6 '_test\.go:[0-9]+: ' | cut -c1-700 | tail -150
printf 'QUIET_MULTI_EXIT %d\n' "$rc"; exit "$rc"
