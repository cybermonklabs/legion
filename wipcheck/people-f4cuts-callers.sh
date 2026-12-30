#!/usr/bin/env bash
# people-f4cuts-callers.sh: the tests of cmd/cipherd that use a helper or a stand that the live cuts changed
set -uo pipefail
export GOMAXPROCS=8
tests='TestOnlyOneCopyReadsAShorterList|TestDispatchContactBoundsDependentLogins|TestHoldLiftSurvivesCipherHistoryChange|TestEachRevisionOfAPreparationFinishesByItself|TestTheBinaryFollowsDispatchWithTheCutOffAndOnlyWithKeys|TestACutHasBegunOnceALookHasFoundItsRows|TestApplyingDispatchLossStartsTheCutWithoutWaitingForItsTick|TestFrozenLossAdmitsTheSameRequestedList|TestEachConnection.*|TestTheHub.*|TestARenewedCredentialKeepsItsSessionsList|TestASessionWithANewLinkSignsInWithItsTokenUnderANewLabel|TestADependentLoginEndsWithTheContactWhateverTheAuthServicesClockSays|TestTheConfigured.*|Test.*(Configured|Label|Listener).*'
log=$(mktemp)
go -C packages/envoy test -tags testhooks -count=1 -timeout 15m -v -run "^($tests)\$" ./cmd/cipherd >"$log" 2>&1
rc=$?
grep -E '^(--- |ok|FAIL|panic)|^    --- FAIL' "$log" | cut -c1-200
[ "$rc" = 0 ] || grep -E '_test.go:[0-9]+: ' "$log" | grep -vE '[<>] (POST|PUT|GET|[0-9]{3})' | tail -30 | cut -c1-400
printf 'CUTS_CALLERS_EXIT %d\n' "$rc"; exit "$rc"
