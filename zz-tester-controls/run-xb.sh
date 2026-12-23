#!/usr/bin/env bash
set -uo pipefail
B=7939bd1998f445792802f3a850fd2f88ea150145
mkdir -p /work/out
git fetch -q --depth 1 origin $B && mkdir -p /work/base && git archive $B packages/envoy | tar -x -C /work/base
(cd /work/base/packages/envoy && GOWORK=off go build -o /work/base/envoy-dispatch ./cmd/dispatch) || { echo BASE_BUILD_FAILED; exit 4; }
echo "base_server_sha256=$(sha256sum /work/base/envoy-dispatch | cut -d' ' -f1)"
export DISPATCH_BASE_SERVER=/work/base/envoy-dispatch ISSUE_LIST_V1_CORPUS=access-tree
t() { (cd packages/envoy && GOWORK=off go test -count=1 -v -timeout 40m -run "$3" "$2") >/work/out/$1.log 2>&1
  echo "RC $1=$?"
  grep -E -- '^\s*--- (FAIL|SKIP)|^--- PASS|^(ok|FAIL)\s|_test\.go:[0-9]+: .*(differ|identical|UNKNOWN|want|names|refuse|answered|tree|403|404)' /work/out/$1.log | head -10 | cut -c1-300; }
ctl() { git apply zz-tester-controls/$1.patch && echo "CONTROL $1 applied" || { echo "CONTROL $1 DOES NOT APPLY"; return 1; }; }
unctl() { git apply -R zz-tester-controls/$1.patch; }
ctl sight-v2issues && { t sightv2-ctl ./internal/dispatch/api '^TestNoV2PageStatementReadsAnIssueOutsideItsPage$'; unctl sight-v2issues; }
ctl sight-waitcount && { t d7-ctl ./cmd/dispatch '^TestTheSharedV1ReadsAnswerTheBaseBytes$'; t count-ctl ./internal/dispatch/api '^TestTheCountReadsAgreeWithTheInbox$'; unctl sight-waitcount; }
ctl projroute-check && { t projroute-built-ctl ./cmd/dispatch '^TestTheV2IssueFiltersAnswerOnABuiltServer$'; t projroute-api-ctl ./internal/dispatch/api '^(TestEveryV2IssueListAnswersOnlyTheIssuesItsReaderMayRead|TestNoV2PageStatementReadsAnIssueOutsideItsPage|TestTheCountReadsAgreeWithTheInbox)$'; unctl projroute-check; }
exit 0
