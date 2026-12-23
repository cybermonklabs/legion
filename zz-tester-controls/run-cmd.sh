#!/usr/bin/env bash
set -uo pipefail
B=e6d6f70756c332e16af9e10268b509ab3ee97457
mkdir -p /work/out /work/tmp/base
git fetch -q --depth 1 origin $B && git archive $B packages/envoy | tar -x -C /work/tmp/base || { echo BASE_FETCH_FAILED; exit 4; }
(cd /work/tmp/base/packages/envoy && GOWORK=off go build -o /work/tmp/base/envoy-dispatch ./cmd/dispatch) || { echo BASE_BUILD_FAILED; exit 4; }
echo "base_server_sha256=$(sha256sum /work/tmp/base/envoy-dispatch | cut -d' ' -f1)"
export DISPATCH_BASE_SERVER=/work/tmp/base/envoy-dispatch
t() { (cd packages/envoy && GOWORK=off go test -count=1 -v -timeout 40m -run "$3" "$2") >/work/out/$1.log 2>&1; echo "RC $1=$?"; echo "PASS lines: $(grep -cE -- '^\s*--- PASS' /work/out/$1.log) SKIP: $(grep -cE -- '--- SKIP' /work/out/$1.log) FAIL: $(grep -cE -- '--- FAIL' /work/out/$1.log)"; grep -E -- '^\s*--- (FAIL|SKIP)|^--- PASS|^(ok|FAIL)\s|_test\.go:[0-9]+: .*(differ|identical|UNKNOWN|want|names|refuse|answered|tree|403|404|ready)' /work/out/$1.log | cut -c1-300 | head -${4:-20}; }
ctl() { git apply zz-tester-controls/$1.patch && echo "CONTROL $1 applied" || { echo "CONTROL $1 DOES NOT APPLY"; return 1; }; }
unctl() { git apply -R zz-tester-controls/$1.patch; }
t cmd-head ./cmd/dispatch '^(TestTheV2IssueFiltersAnswerOnABuiltServer|TestTheSharedV1ReadsAnswerTheBaseBytes|TestAStepOnServerAnswersChangedAfterAnIssueTheReleasePassFilled)$' 40
ctl sight-waitcount && { t d7-ctl ./cmd/dispatch '^TestTheSharedV1ReadsAnswerTheBaseBytes$' 20; unctl sight-waitcount; }
for v in fill-noop fill-nofill; do ctl $v && { t $v ./cmd/dispatch '^TestAStepOnServerAnswersChangedAfterAnIssueTheReleasePassFilled$' 20; unctl $v; }; done
exit 0
