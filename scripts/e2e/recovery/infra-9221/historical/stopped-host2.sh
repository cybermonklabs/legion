set -euo pipefail
report=/work/receipt-evidence
mkdir -p "$report"
test "$(git rev-parse HEAD)" = 21636fee4e01c451bf1b6304a5b23e73b2194103
printf 'Receipt base %s / patch %s
' "$(git rev-parse HEAD)" "$(sha256sum /work/in/answers2.patch)"
test -n "${DISPATCH_TEST_DATABASE_URL:?}"
test -n "${LEGION_TEST_PG_DSN:?}"
git apply /work/in/answers2.patch
cd packages/daemon
run() {
  env GOFLAGS=-p=3 GOMAXPROCS=3 GOMEMLIMIT=4200MiB go test -count=1 -parallel=2 -timeout=9m -v -run "$@"
}
status=0
run '^Test(AnswerDelegation|Delegated|AStartEndsAnAnswer|ACanceledStartCannotPass|TwoWritesOnOneClaim|ARefusedStartAndAnOlderConversation|TheGate|TheControllersExplicitRetryClearsRunnerExit|AutomaticAndOperatorRetriesDoNotClearRunnerExit|AnswerWriteWithoutScopedCredential|StoppedAnswerRefuses|StoppedReview|ALiveReviewKeeps|TheAnswer)' ./internal/daemon ./internal/api ./internal/ghtool ./internal/dispatchtool ./cmd/legion ./cmd/legiond >"$report/host.log" 2>&1 || status=1
cat "$report/host.log"
for fn in TestAStartEndsAnAnswer TestAnswerDelegationScopes TestAnswerWriteWithoutScoped TestDelegatedToolKeeps; do grep -q -- "PASS: $fn" "$report/host.log" || status=1; done
exit "$status"
