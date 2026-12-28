set -euo pipefail
report=/work/receipt-evidence
mkdir -p "$report"
test "$(git rev-parse HEAD)" = d2a6a7151b2c583c934db90e5a3d865af07c2990
printf 'Receipt base %s / patch %s
' "$(git rev-parse HEAD)" "$(sha256sum /work/in/send.patch)"
test -n "${DISPATCH_TEST_DATABASE_URL:?}"
test -n "${LEGION_TEST_PG_DSN:?}"
git apply --include='*test.*' /work/in/send.patch
cd packages/envoy
run_go() {
  env GOFLAGS=-p=3 GOMEMLIMIT=3900MiB GOMAXPROCS=3 go test -count=1 -p 1 -parallel 2 -timeout 8m -v ./internal/dispatch/api -run "$1"
}
status=0
run_go '^TestWriteReceipt(GoneWithoutAHandoffGateCannotProveNonDelivery|ResumedHandoffEndsThePriorNonDeliveryFinding|DeadlineFailsOnlyAGoneAttemptWhoseHandoffIsNotRecorded)$' >"$report/before.log" 2>&1 && status=1
cat "$report/before.log"
for match in 'owner loss without evidence of non-delivery' 'resumed handoff without a take' '--- PASS: TestWriteReceiptDeadlineFailsOnlyAGoneAttemptWhoseHandoffIsNotRecorded'; do
  grep -Fq -- "$match" "$report/before.log" || { echo "UNKNOWN: missing control: $match"; status=1; }
done
cd ../..
git apply --exclude='*test.*' /work/in/send.patch
cd packages/envoy
run_go '^Test(WriteReceipt|TheHandoff|ATranscriptUnreadReplyStaysBesideALaterReceiptOrExpiry|SettlingAnAttemptClearsItsHoldWithoutDerivingTheSessionCount)' >"$report/after.log" 2>&1 || status=1
cat "$report/after.log"
grep -q '^--- PASS: TestWriteReceiptGoneWithoutAHandoffGateCannotProveNonDelivery' "$report/after.log" || status=1
grep -q '^--- PASS: TestWriteReceiptResumedHandoffEndsThePriorNonDeliveryFinding' "$report/after.log" || status=1
if grep -q -- '--- SKIP:' "$report/after.log" 2>/dev/null; then status=1; fi
exit "$status"
