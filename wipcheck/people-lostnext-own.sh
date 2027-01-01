#!/usr/bin/env bash
# people-lostnext-own.sh: the tests of the follow-up to the lost projects, Go and TypeScript
bad=0; export BROKER_TEST_DATABASE_URL="${BROKER_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}" DISPATCH_TEST_DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}"
run() { p=$1 k=$2; go -C packages/envoy test -tags testhooks -count=1 -timeout 15m -v -run "$k" "./internal/dispatch/$p" 2>&1 | grep -aE '^(--- |ok|FAIL|panic|#)|^ +--- |\.go:[0-9]+:' | grep -av 'cloned from' | cut -c1-900 | head -120; rc=${PIPESTATUS[0]}; echo "=== $p rc=$rc"; [ "$rc" = 0 ] || bad=1; }
run api/tests/conversations 'TestAFullMemberSeesTheAgentsThatNeverUsedAPrivateProject'
run access ''
run api/tests/going 'TestARepeatedStop|TestAPersonalTokenRepeatsAStop'
run api/tests/rest 'TestAnEventStreamEndsOnceItsCallersSignInDoes'
run api/tests/documents 'TestADocumentSocketHeartbeatRefusesABrokerTokenWithNoDecidedCaller|TestADocumentSocketsProjectRefusalClosesIt'
run api/tests/issues 'TestManagingArchitectKeepsItsRefusalsInAnUnlistedProjectWhenItsTokenIsNotForTheProject'
run store 'TestTheRowKeepsWho|TestASessionUseRecords|TestALimitedMembersTokenPlaces|TestASessionOfAPersonOfAn'
run api/tests/access 'TestTheCallerReadsSay|TestDispatchKeepsABrokerAnswerTenMinutesAtMost|TestAResultOnAPrivateProjectsCheck|TestAnUnrecordedSessionUse|TestARememberedSessionUse|TestANamedTokenGives|TestAnOpenSocketClosesOnce|ARepeatedCreate|TheResultRoutesSecondChecks|TheReadsUnderTheLocks|StopsHoldingLive|StopsResolving|TestAnActorNames|BrokerStops|Revo'
bun install --frozen-lockfile 2>&1 | tail -1
(cd packages/envoy-client && env -u AGENT -u CLAUDECODE bun test --timeout 20000 -t dispatch_whoami src/__tests__/dispatch-execute.test.ts 2>&1 | tail -40 | cut -c1-300; exit "${PIPESTATUS[0]}"); rc=$?; echo "=== client rc=$rc"; [ "$rc" = 0 ] || bad=1
echo "OWN_EXIT $bad"; exit $bad
