#!/usr/bin/env bash
# Tester throwaway: the merger's new tests on legion/INFRA-7548-merge-6949-tests, each at the
# branch and under a control that must fail it.
set -uo pipefail
B=16c114567a3ccfe59a8850ad2d3a5793959e2a5b
mkdir -p /work/out
git fetch -q --depth 1 origin $B && mkdir -p /work/base && git archive $B packages/envoy | tar -x -C /work/base
(cd /work/base/packages/envoy && GOWORK=off go build -o /work/base/envoy-dispatch ./cmd/dispatch) || { echo BASE_BUILD_FAILED; exit 4; }
echo "base_server_sha256=$(sha256sum /work/base/envoy-dispatch | cut -d' ' -f1)"
export DISPATCH_BASE_SERVER=/work/base/envoy-dispatch ISSUE_LIST_V1_CORPUS=access-tree
t() { # t NAME PKG RUN
  (cd packages/envoy && GOWORK=off go test -count=1 -v -timeout 40m -run "$3" "$2") >/work/out/$1.log 2>&1
  echo "RC $1=$?"
  grep -E -- '^\s*--- (FAIL|SKIP)|^--- PASS|^(ok|FAIL)\s|_test\.go:[0-9]+: .*(differ|identical|UNKNOWN|want|names|reads|text|tree)' /work/out/$1.log | head -10 | cut -c1-300
}
ctl() { # ctl PATCH
  git apply zz-tester-controls/$1.patch && echo "CONTROL $1 applied" || { echo "CONTROL $1 DOES NOT APPLY"; return 1; }
}
unctl() { git apply -R zz-tester-controls/$1.patch; }
t v2tree-head ./internal/dispatch/api '^TestEveryV2IssueListReadAnswersTheComponentsReasonTree$'
t stream-head ./internal/dispatch/api '^TestEveryStreamedListingAnswersTheUnpagedStatementsBytes$'
t accessor-head ./internal/dispatch/store '^TestEveryGoReaderOfVersionTextGoesThroughTheAccessor$'
t listseed-head ./internal/dispatch/store/storetest/listseed/... '.'
t d7-head ./cmd/dispatch '^TestTheSharedV1ReadsAnswerTheBaseBytes$'
t v1cmp-head ./cmd/dispatch '^TestEveryChangedV1IssueListFormAnswersTheBaseBytes$/^production$'
ctl v2tree && { t v2tree-ctl ./internal/dispatch/api '^TestEveryV2IssueListReadAnswersTheComponentsReasonTree$'; unctl v2tree; }
ctl streamtree && { t stream-ctl ./internal/dispatch/api '^TestEveryStreamedListingAnswersTheUnpagedStatementsBytes$'; t v1cmp-ctl ./cmd/dispatch '^TestEveryChangedV1IssueListFormAnswersTheBaseBytes$/^production$'; unctl streamtree; }
ctl listseed-direct && { t accessor-ctl ./internal/dispatch/store '^TestEveryGoReaderOfVersionTextGoesThroughTheAccessor$'; unctl listseed-direct; }
exit 0
