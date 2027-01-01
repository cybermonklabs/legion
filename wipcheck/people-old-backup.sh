#!/usr/bin/env bash
# people-old-backup.sh FAULT...: the two commands on databases from before the ends, their tests once and four times, both vets, and the named faults
set -uo pipefail
export GOMAXPROCS=8
bad=0
report() { printf 'OLDER_%s_EXIT %d\n' "$1" "$2"; [ "$2" = 0 ] || bad=1; }
printf 'OLDER_HEAD %s\n' "$(git rev-parse HEAD)"
go -C packages/envoy vet ./cmd/cipherd/ ./internal/cipher/store/ ./internal/cipher/oauthstore/ ./internal/cipher/enroll/; report VET_none $?
go -C packages/envoy vet -tags testhooks ./cmd/cipherd/ ./internal/cipher/store/ ./internal/cipher/oauthstore/ ./internal/cipher/enroll/; report VET_testhooks $?
N='^(TestADatabaseFromBeforeTheEndsNeedsOneStartOfACopyFirst|TestARestoredBackupGivesNoRight|TestReconcileServiceEndsNamesWhatItCannotUse|TestEachDatabaseGetsTheEndsOfTheOther|TestAnEndThatCannotBeStoredLeavesTheOthersStoredAndTheCommandUnfinished|TestTheCommandEndsWhatItWaitedForAtTheDatabasesOwnLevel|TestEndRestoredRightsRefusesWhatItCannotRead)$'
o=$(mktemp)
go -C packages/envoy test -tags testhooks -count=1 -v -timeout 5m -run "$N" ./cmd/cipherd/ > "$o" 2>&1; rc=$?
if [ "$rc" = 0 ]; then grep -E '^\s*--- |^(ok|FAIL)' "$o"; else grep -vE '^=== |> (CONNECT|GET|POST|PUT|DELETE)|< |"severity"' "$o" | cut -c1-900 | tail -90; fi
report FIRST "$rc"
go -C packages/envoy test -count=1 -timeout 6m -run '^TestTheEndOfARestoredBackup' ./internal/cipher/enroll/ > "$o" 2>&1; er=$?; grep -E '^(ok|FAIL|panic)|--- FAIL|_test\.go:[0-9]+: |Error: ' "$o" | cut -c1-400 | tail -20; report ENROLL "$er"
if [ "$rc" = 0 ]; then
  go -C packages/envoy test -tags testhooks -count=4 -timeout 10m -run "$N" ./cmd/cipherd/ > "$o" 2>&1; rc=$?; grep -E '^(ok|FAIL|panic)|--- FAIL|_test\.go:[0-9]+: ' "$o" | cut -c1-400 | tail -20; report FOUR "$rc"
  bash wipcheck/people-restore-why.sh "$@"; report FAULTS $?
fi
printf 'OLDER_EXIT %d\n' "$bad"; exit "$bad"
