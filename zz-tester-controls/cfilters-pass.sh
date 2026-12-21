set -uo pipefail
B=a181b8846af28c21d899746aaa50427f99aaaf9e
git fetch -q --depth 1 origin $B && mkdir -p /work/base && git archive $B packages/envoy | tar -x -C /work/base
(cd /work/base/packages/envoy && GOWORK=off go build -o /work/base/envoy-dispatch ./cmd/dispatch) || { echo BASE_BUILD_FAILED; exit 4; }
echo "base_server_sha256=$(sha256sum /work/base/envoy-dispatch | cut -d' ' -f1)"
cd packages/envoy; rc=0
DISPATCH_BASE_SERVER=/work/base/envoy-dispatch go test -count=1 -v -timeout 20m -run '^(TestTheV2IssueFiltersAnswerOnABuiltServer|TestTheSharedV1ReadsAnswerTheBaseBytes)$' ./cmd/dispatch || rc=1
go test -count=1 -v -timeout 60m -run '^(TestAJudgedRouteStatusListingWhoseClientLeftWhileItWaitedIsLoggedClosed|TestARouteStatusPageInTheOneOrderHoldsExactlyTheIssuesInThatState|TestARouteStatusPageReadsOnlyTheIssuesItsRosterKeeps|TestEachV2IssueFilterReadsOnlyItsOwnRows|TestEveryFlushingWriterPassesTheFlushErrorUp|TestEveryV2FormsTotalIsTheCountOfItsReadableIssues|TestEveryV2IssueListAnswersOnlyTheIssuesItsReaderMayRead|TestEveryV2WalkReadsEachChildByItsParent|TestNoListingRequestReadsMoreOnTheGenericPlan|TestNoV2PageStatementReadsAnIssueOutsideItsPage|TestRouteStatusFilterListsOnlyOpenIssuesInThatState|TestTheAncestorFilterAnswersEveryIssueBelowTheAnchorThatTheReaderMayRead|TestTheChangedAfterFilterAnswersEachIssueChangedAfterTheCursor|TestTheKeyFilterAnswersExactlyTheReadableIssuesItNames|TestTheV2IssueListServesNoReadAtACut|TestTheV2PageAnswersWhatTheGatheringTextAnswered|TestTheV2PageReadsItsKeysThroughTheListOrderIndex|TestV2RouteTour|TestEachReaderResolvesPriorityAndAdvancesByItsCutChain|TestPriorityAndAdvancesReadEachKeySetOnceNotOncePerIssue|TestEachRouteStatusPageAnswersOneSnapshotOfItsIssues|TestAV2IssueListTextNobodyBuiltFailsAtTheServerNamingItsKey|TestTheV1ProjectWaitingCountAnswersAProjectItsCallerMayNotSee)$' ./internal/dispatch/api || rc=1
echo "TESTS_RC=$rc"
cd "$(git rev-parse --show-toplevel)"
git apply zz-tester-controls/pageitem-parent-children.patch && echo "CONTROL pageitem-parent-children: $(git diff --stat -- packages/envoy | tail -1)"
(cd packages/envoy && go test -count=1 -v -timeout 40m -run '^(TestNoV2PageStatementReadsAnIssueOutsideItsPage|TestEachV2IssueFilterReadsOnlyItsOwnRows)$' ./internal/dispatch/api) > /work/controls/pageitem.log 2>&1; echo "PAGEITEM_RC=$?"
grep -E '^\s*--- (PASS|FAIL)' /work/controls/pageitem.log | head -20
git checkout -q -- packages/envoy
exit $rc
