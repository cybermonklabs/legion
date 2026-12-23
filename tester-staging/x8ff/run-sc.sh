#!/usr/bin/env bash
set -uo pipefail
mkdir -p /work/out
re='^(TestABrokenStreamEndsItsBodyAndItsLineCountsAsAFault|TestABrokenScaleStreamEndsBeforeItsLastByte)$'
t() { (cd packages/envoy && GOWORK=off go test -count=1 -v -timeout 30m -run "$re" ./internal/dispatch/api) >/work/out/$1.log 2>&1; echo "RC $1=$?"; grep -E -- '^\s*--- (PASS|FAIL|SKIP)|^(ok|FAIL)\s|_test\.go:[0-9]+: .*(5xx|fault|aborted|stream_end|want|status|panic)' /work/out/$1.log | cut -c1-300 | head -14; }
t sc-head
git apply zz-tester-controls/stream-clean-close.patch && echo "CONTROL stream-clean-close applied" && t sc-ctl
exit 0
