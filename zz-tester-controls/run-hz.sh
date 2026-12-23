#!/usr/bin/env bash
set -uo pipefail
B=e6d6f70756c332e16af9e10268b509ab3ee97457
mkdir -p /work/out /work/tmp/base
git fetch -q --depth 1 origin $B && git archive $B packages/envoy | tar -x -C /work/tmp/base || { echo BASE_FETCH_FAILED; exit 4; }
(cd /work/tmp/base/packages/envoy && GOWORK=off go build -o /work/tmp/base/envoy-dispatch ./cmd/dispatch) || { echo BASE_BUILD_FAILED; exit 4; }
echo "base_server_sha256=$(sha256sum /work/tmp/base/envoy-dispatch | cut -d' ' -f1)"
export DISPATCH_BASE_SERVER=/work/tmp/base/envoy-dispatch
git apply zz-tester-controls/horizon-zero.patch && echo "CONTROL horizon-zero applied" || { echo "CONTROL horizon-zero DOES NOT APPLY"; exit 5; }
t() { (cd packages/envoy && GOWORK=off go test -count=1 -v -timeout 20m -run "$3" "$2") >/work/out/$1.log 2>&1; echo "RC $1=$?"; echo "PASS lines: $(grep -cE -- '^\s*--- PASS' /work/out/$1.log) SKIP: $(grep -cE -- '--- SKIP' /work/out/$1.log) FAIL: $(grep -cE -- '--- FAIL' /work/out/$1.log)"; grep -E -- '^\s*--- (FAIL|SKIP)|^(ok|FAIL)\s|panic:|_test\.go:[0-9]+: .*(differ|identical|UNKNOWN|want|answered|exited)' /work/out/$1.log | cut -c1-400 | head -12; }
t hz-d7 ./cmd/dispatch '^TestTheSharedV1ReadsAnswerTheBaseBytes$'
t hz-built ./cmd/dispatch '^TestTheV2IssueFiltersAnswerOnABuiltServer$'
t hz-fill ./cmd/dispatch '^TestAStepOnServerAnswersChangedAfterAnIssueTheReleasePassFilled$'
exit 0
