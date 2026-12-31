#!/usr/bin/env bash
# people-lostnext-own.sh: the tests of the follow-up to the lost projects, Go and TypeScript
bad=0; export BROKER_TEST_DATABASE_URL="${BROKER_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}" DISPATCH_TEST_DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}"
run() { p=$1 k=$2; go -C packages/envoy test -tags testhooks -count=1 -timeout 15m -v -run "$k" "./internal/dispatch/api/tests/$p" 2>&1 | grep -aE '^(--- |ok|FAIL|panic|#)|^ +--- |\.go:[0-9]+:' | grep -av 'cloned from' | cut -c1-900 | head -120; rc=${PIPESTATUS[0]}; echo "=== $p rc=$rc"; [ "$rc" = 0 ] || bad=1; }
run going 'TestKeyedCommandReplayChecksProjectVisibility|TestAKeyedCommandProblemReplays'
run rest 'TestAnEventStreamEndsOnceItsCallersSignInDoes'
run documents 'TestADocumentSocketHeartbeatRefusesABrokerTokenWithNoDecidedCaller|TestADocumentSocketsProjectRefusalClosesIt'
run access 'TestTheCallerReadsSay|TestAnOpenSocketClosesOnce|ARepeatedCreate|TheResultRoutesSecondChecks|TheReadsUnderTheLocks|StopsHoldingLive|StopsResolving|TestAnActorNames|BrokerStops|Revo'
bun install --frozen-lockfile 2>&1 | tail -1
(cd packages/envoy-client && env -u AGENT -u CLAUDECODE bun test --timeout 20000 -t dispatch_whoami src/__tests__/dispatch-execute.test.ts 2>&1 | tail -40 | cut -c1-300; exit "${PIPESTATUS[0]}"); rc=$?; echo "=== client rc=$rc"; [ "$rc" = 0 ] || bad=1
echo "OWN_EXIT $bad"; exit $bad
