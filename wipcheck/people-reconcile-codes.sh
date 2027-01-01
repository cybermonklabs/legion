#!/usr/bin/env bash
# people-reconcile-codes.sh FAULT...: vet of cmd/cipherd in both build modes, the tests of reconcile-service-ends, the command by hand, the restore of the stop's row as the operator's guide says, and the named faults
set -uo pipefail
export GOMAXPROCS=8
bad=0
report() { printf 'CODES_%s_EXIT %d\n' "$1" "$2"; [ "$2" = 0 ] || bad=1; }
printf 'CODES_HEAD %s\n' "$(git rev-parse HEAD)"
go -C packages/envoy vet ./cmd/cipherd/; report VET_none $?
go -C packages/envoy vet -tags testhooks ./cmd/cipherd/; report VET_testhooks $?
go -C packages/envoy test -tags testhooks -count=1 -v -timeout 10m -run '^(TestEachDatabaseGetsTheEndsOfTheOther|TestAnEndThatCannotBeStoredLeavesTheOthersStoredAndTheCommandUnfinished|TestReconcileServiceEndsNamesWhatItCannotUse|TestStoredEndsAcrossCopiesAndRestores)$' ./cmd/cipherd/ 2>&1 | grep -E '^\s*--- |^(ok|FAIL|panic)|^\s+\S+_test\.go:[0-9]+: (exit|run|after|with|the)'; report TESTS "${PIPESTATUS[0]}"
bash wipcheck/people-reconcile-use.sh; report USE $?
cp wipcheck/people-hold-restore-test.sh packages/envoy/cmd/cipherd/zz_hold_restore_live_test.go
go -C packages/envoy test -tags testhooks -count=1 -v -timeout 12m -run '^TestHoldRestoreAsTheDraftSays$' ./cmd/cipherd/ > /tmp/hold.$$ 2>&1; rc=$?
grep -E 'HOLD |^\s*--- |^(ok|FAIL|panic|#)|zz_hold_restore_live_test.go:[0-9]+' /tmp/hold.$$ | grep -vE '> (CONNECT|GET|POST|PUT)' | cut -c1-900; report HOLD "$rc"
rm packages/envoy/cmd/cipherd/zz_hold_restore_live_test.go
bash wipcheck/people-restore-why.sh "$@"; report FAULTS $?
printf 'CODES_EXIT %d\n' "$bad"; exit "$bad"
