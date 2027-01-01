#!/usr/bin/env bash
# people-held-restore.sh: a held restore straight at the broker's route, the tests beside it, and the planted fault
set -uo pipefail
export GOMAXPROCS=8
bad=0
report() { printf 'HELD_%s_EXIT %d\n' "$1" "$2"; [ "$2" = 0 ] || bad=1; }
printf 'HELD_HEAD %s\n' "$(git rev-parse HEAD)"
go -C packages/envoy vet ./internal/cipher/api/; report VET_none $?
go -C packages/envoy vet -tags testhooks ./internal/cipher/api/; report VET_testhooks $?
o=$(mktemp)
go -C packages/envoy test -tags testhooks -count=1 -v -timeout 5m -run '^TestAHeldRestoreFollowsTheLogAndNotTheDoneRecord$' ./internal/cipher/api/ > "$o" 2>&1; rc=$?
grep -vE '^=== |"severity"' "$o" | cut -c1-900; report NEW "$rc"
go -C packages/envoy test -tags testhooks -count=20 -timeout 10m -run '^TestAHeldRestoreFollowsTheLogAndNotTheDoneRecord$' ./internal/cipher/api/ 2>&1 | grep -E '^(ok|FAIL|---)|--- FAIL'; report TWENTY "${PIPESTATUS[0]}"
go -C packages/envoy test -tags testhooks -count=1 -timeout 10m ./internal/cipher/api/ ./internal/holdrecord/ 2>&1 | grep -E '^(ok|FAIL|panic)|--- FAIL|_test\.go:[0-9]+: '; report PACKAGES "${PIPESTATUS[0]}"
bash wipcheck/people-restore-why.sh "$@"; report FAULTS $?
printf 'HELD_EXIT %d\n' "$bad"; exit "$bad"
