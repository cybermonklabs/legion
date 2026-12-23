#!/usr/bin/env bash
set -uo pipefail
mkdir -p /work/out
t() { (cd packages/envoy && GOWORK=off go test -count=1 -v -timeout 20m -run "$2" ./internal/dispatch/api) >/work/out/$1.log 2>&1; echo "RC $1=$?"; grep -E -- '^\s*--- (PASS|FAIL|SKIP)|^(ok|FAIL)\s|_test\.go:[0-9]+: .*(want|panic)' /work/out/$1.log | grep -vE 'storetest:' | cut -c1-260 | head -20; }
t cc-head '^TestABrokenStreamEndsItsBodyAndItsLineCountsAsAFault$'
git apply zz-tester-controls/stream-clean-close.patch && echo "CONTROL stream-clean-close applied" && t cc-ctl '^TestABrokenStreamEndsItsBodyAndItsLineCountsAsAFault$'
exit 0
