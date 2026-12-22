#!/usr/bin/env bash
set -uo pipefail
B=a159b46f0b1d2b08b2372c9becca4ae2d30dd17c
git fetch -q --depth 1 origin $B && mkdir -p /work/base && git archive $B packages/envoy | tar -x -C /work/base
(cd /work/base/packages/envoy && GOWORK=off go build -o /work/base/envoy-dispatch ./cmd/dispatch) || { echo BASE_BUILD_FAILED; exit 4; }
echo "base_server_sha256=$(sha256sum /work/base/envoy-dispatch | cut -d' ' -f1)"
mkdir -p /work/out
git apply zz-tester-controls/v1-waiting-count-404.patch && echo "CONTROL v1-waiting-count-404 applied"
cd packages/envoy
DISPATCH_BASE_SERVER=/work/base/envoy-dispatch GOWORK=off go test -count=1 -v -timeout 25m -run '^TestTheSharedV1ReadsAnswerTheBaseBytes$' ./cmd/dispatch > /work/out/cmd.log 2>&1
echo "TESTS_RC=$?"
grep -E '^\s*--- (PASS|FAIL|SKIP)|^(ok|FAIL)\s' /work/out/cmd.log | head -20
grep -E '_test\.go:[0-9]+: .*(refuses|comparisons|differ|count)' /work/out/cmd.log | sed 's/^ *//' | head -8 | cut -c1-260
exit 0
