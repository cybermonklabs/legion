#!/usr/bin/env bash
# people-cutfix-live.sh: the live tests of the cut, three times on four processors as on GitHub's machines, with their times
set -uo pipefail; export GOMAXPROCS=4; bad=0
R='^(TestTheConnectionsOfAnEndedRightAreCutWithinTenSeconds|TestASignInThatWasJudgedBeforeTheEndIsCut|TestNothingFromAfterTheEndReachesASessionOnAServerThatIsCutOff|TestAServerThatStandsStillKeepsTheEndOpenAndCutsOnceItGoesOn|TestFrozenMoveDoesNotWaitForItsCut|TestFrozenListChangeUsesExpiryWithoutAFalseProof|TestRestartedProgramChangesListAfterAbsentLook|TestPresentOrRenewedFirstListBlocksAReplacement)$'
go -C packages/envoy test -tags testhooks -count=3 -v -timeout 28m -run "$R" ./cmd/cipherd >/tmp/o.log 2>&1; rc=$?; [ $rc = 0 ] || bad=1
grep -aE '^--- (PASS|FAIL)|^(ok|FAIL|panic)' /tmp/o.log; [ $rc = 0 ] || grep -aE '_test\.go:[0-9]+: ' /tmp/o.log | grep -avE '_test\.go:[0-9]+: > ' | cut -c1-400 | tail -60
echo "CUTFIX_LIVE_EXIT $bad"; exit $bad
