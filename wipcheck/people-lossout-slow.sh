#!/usr/bin/env bash
# people-lossout-slow.sh: the test under the race detector beside many busy processes, and the tests that share its helpers
here=$(cd "$(dirname "$0")" && pwd)
T=TestDispatchRemovalAndHoldStopHTTPWithinTenSeconds
P=./internal/dispatch/access/losshttp
(cd packages/envoy && go test -tags testhooks -c -race -o /tmp/losshttp.race $P); echo "BUILD_EXIT $?"
bash "$here/people-gotest.sh" -count=1 -run "^$T\$" $P >/dev/null 2>&1; echo "WARM_EXIT $?"
busy=(); for i in $(seq 200); do (while :; do :; done) & busy+=($!); done
(cd packages/envoy/internal/dispatch/access/losshttp && time /tmp/losshttp.race -test.count=5 -test.timeout=20m -test.v -test.run "^$T\$") >/tmp/slow.log 2>&1; echo "SLOW_EXIT $?"
kill "${busy[@]}"; wait 2>/dev/null
grep -hE '^ *--- |took its last|^real|WARNING: DATA RACE|_test\.go:[0-9]+: .*want' /tmp/slow.log | cut -c1-200
bash "$here/people-gotest.sh" -count=1 ./internal/cipher/ciphertest ./internal/lossdispatchtest | grep -E '^(TESTS|gotest|ok|FAIL)|--- FAIL'
bash "$here/people-gotest.sh" -count=1 -run 'Loss|Limited|Introspect|Validity|NoDispatch|WithoutContact|Clock' ./internal/cipher/oauth | grep -E '^(TESTS|gotest|ok|FAIL)|--- FAIL'
bash "$here/people-gotest.sh" -count=1 -run 'Loss|Lost' ./cmd/cipherd | grep -E '^(TESTS|gotest|ok|FAIL)|--- FAIL'
echo DONE
