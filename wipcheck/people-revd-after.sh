#!/usr/bin/env bash
# people-revd-after.sh: vet and the changed tests of cmd/cipherd alone and beside each other, then the short form of the outage, whole and with the hub's old rule
set -uo pipefail
export GOMAXPROCS=8
go -C packages/envoy vet ./cmd/cipherd/ ./internal/cipher/projectaccess/...; printf 'REVD_VET_EXIT %d\n' $?
go -C packages/envoy vet -tags testhooks ./cmd/cipherd/ ./internal/cipher/projectaccess/...; printf 'REVD_VET_HOOKS_EXIT %d\n' $?
go -C packages/envoy test -tags testhooks -count=2 -timeout 10m -v -run 'TestTheHubJudgesByDispatchs|TestTheConfiguredSource' ./cmd/cipherd/ 2>&1 | grep -E '^(---|ok|FAIL|panic)|_test.go:[0-9]+: |sign-in' | sort | uniq -c | sort -rn | cut -c1-220 | grep -E -- '---|ok|FAIL|panic|want|took [0-9]{3,}ms|did not' | head -60; printf 'REVD_HUB_EXIT %d\n' "${PIPESTATUS[0]}"
go -C packages/envoy test -tags testhooks -count=1 -timeout 25m -v -run "$1" ./cmd/cipherd/ 2>&1 | grep -E '^(---|ok|FAIL|panic)|session_access_test.go:[0-9]+: ' | grep -v 'the sign-in of' | cut -c1-300 | grep -vE '^--- (PASS|SKIP): .*\([0-9]\.[0-9]+s\)'; printf 'REVD_CIPHERD_EXIT %d\n' "${PIPESTATUS[0]}"
bash wipcheck/people-revd-outage.sh short
bash wipcheck/people-revd-outage.sh broken; printf 'REVD_BROKEN_EXIT %d, want 1\n' $?
