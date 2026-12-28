set -euo pipefail
report=/work/receipt-evidence
mkdir -p "$report"
test "$(git rev-parse HEAD)" = 9d3ea86770b742b1b3668387187841616107e638
printf 'Receipt base %s / patch %s
' "$(git rev-parse HEAD)" "$(sha256sum /work/in/task62.patch)"
test -n "${DISPATCH_TEST_DATABASE_URL:?}"
test -n "${LEGION_TEST_PG_DSN:?}"
git apply /work/in/task62.patch
git apply --numstat /work/in/task62.patch | cut -f3 | LC_ALL=C sort | xargs sha256sum >"$report/changed.sha256"
printf '%s  %s\n' 7190017b12b7e36176cd10d1a0dc88852555d90eaac9dba4aa59518aa73b56b3 "$report/changed.sha256" | sha256sum --check
wc -l "$report/changed.sha256"
test -s packages/daemon/internal/dispatchtool/delegated_test.go
test -x "$LEGION_TEST_OMP"
"$LEGION_TEST_OMP" --version
psql "$LEGION_TEST_PG_DSN" -At -v ON_ERROR_STOP=1 -c "select current_setting('server_version'),current_setting('scram_iterations'),current_user"
cd packages/daemon
status=0
env GOFLAGS=-p=3 GOMAXPROCS=3 GOMEMLIMIT=4200MiB go test -count=1 -timeout=9m -v -run "^(TestSessionWakeRecordsItsOwedNoticeBeforeDeletion|TestAnAcceptedWakeIsNotRelayedAfterRestart|TestMissingWakeStreamIdentityDoesNotProveAbsence|TestReplacedWakeStreamDoesNotProveAbsence|TestTruncatedWakeStreamDoesNotProveAbsence|TestStoredWakeBeforeNoticeCommit|TestUnstoredWakeAfterLostResponse)$" ./internal/daemon >"$report/positive.log" 2>&1 || status=1
cat "$report/positive.log"
for check in TestSessionWakeRecordsItsOwedNoticeBeforeDeletion TestAnAcceptedWakeIsNotRelayedAfterRestart TestMissingWakeStreamIdentityDoesNotProveAbsence TestReplacedWakeStreamDoesNotProveAbsence TestTruncatedWakeStreamDoesNotProveAbsence TestStoredWakeBeforeNoticeCommit TestUnstoredWakeAfterLostResponse; do
 grep -q -- "^--- PASS: $check " "$report/positive.log" || status=1
done
if grep -q -- "--- SKIP:" "$report/positive.log"; then status=1; fi
exit "$status"
