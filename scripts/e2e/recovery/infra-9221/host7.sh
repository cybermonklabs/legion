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
printf '%s  %s\n' 3edf0d442e3dd322eedcb23385ea239f211b99c0590ac230bc8b07881cdb74ce "$report/changed.sha256" | sha256sum --check
wc -l "$report/changed.sha256"
test -s packages/daemon/internal/dispatchtool/delegated_test.go
test -x "$LEGION_TEST_OMP"
"$LEGION_TEST_OMP" --version
psql "$LEGION_TEST_PG_DSN" -At -v ON_ERROR_STOP=1 -c "select current_setting('server_version'),current_setting('scram_iterations'),current_user"
cd packages/daemon
run() {
  env GOFLAGS=-p=3 GOMAXPROCS=3 GOMEMLIMIT=4200MiB go test -count=1 -parallel=2 -timeout=9m -v -run "$@"
}
status=0
run '^Test(TmuxAnswersNeedBrokerPodRegistration|AnswersRunnerSocket|AnAnswerIsPostedAsTheAgentsSession|EachMigrationCarriesItsWayBackOrSaysItCarriesNone|AHandoffIsAcknowledgedOnlyOnceTheLoopRecordedIt|AnswerDelegation|Delegated|AStartEndsAnAnswer|ACanceledStartCannotPass|TwoWritesOnOneClaim|ARefusedStartAndAnOlderConversation|TheGateReads|TheGateHoldsAReleased|TheControllersExplicitRetryClearsRunnerExit|AutomaticAndOperatorRetriesDoNotClearRunnerExit|AnswerWriteWithoutScopedCredential|StoppedAnswerRefuses|StoppedReview|ALiveReviewKeeps|TheAnswerOfAHandoffSaysWhetherTheSessionWasShortened|TheRunnerCreatesPrivateTMPDIR|TheRelayReportsSIGKILL)' ./internal/daemon ./internal/api ./internal/ghtool ./internal/dispatchtool ./internal/answerrunner ./internal/config ./internal/dispatch ./internal/store/migrations ./internal/intake >"$report/host.log" 2>&1 || status=1
cat "$report/host.log"
for fn in TestAStartEndsAnAnswer TestAnswerDelegationScopes TestAnswerWriteWithoutScoped TestDelegatedToolKeeps; do grep -q -- "PASS: $fn" "$report/host.log" || status=1; done
for name in TestAHandoffIsAcknowledged TestTmuxAnswersNeedBroker TestEachMigrationCarries TestTheAnswerOfAHandoffSaysWhetherTheSessionWasShortened TestAnswerDelegationRefusalAndTimeoutSendNothing TestTheControllersExplicitRetry TestStoppedReviewersRecordedApproval; do grep -q -- "--- PASS: $name" "$report/host.log" || status=1; done
if ! env GOFLAGS=-p=3 GOMAXPROCS=3 GOMEMLIMIT=4200MiB go build -o "$TMPDIR/legion" ./cmd/legion; then exit 1; fi
if "$TMPDIR/legion" answer-runner --socket relative >"$report/cli-invalid.log" 2>&1; then exit 1; fi
grep -F -- '--socket must name an absolute path' "$report/cli-invalid.log"
"$TMPDIR/legion" answer-relay --help
exit "$status"
