#!/usr/bin/env bash
# people-s14-steps2.sh [LIVE]: vet of the packages of S14, the tests that its steps 1 and 2 name, and the live test (LIVE is a -run pattern of its cases)
set -uo pipefail; export GOMAXPROCS=12; bad=0
C=./internal/cipher
go -C packages/envoy vet -tags testhooks $C/api $C/oauth $C/oauthstore $C/enroll $C/store/... ./cmd/cipherd >/tmp/v.log 2>&1; rc=$?; grep -v '^#' /tmp/v.log | cut -c1-300 | head -60; echo "S14_VET_EXIT $rc"; [ $rc = 0 ] || exit $rc
run() {
  go -C packages/envoy test -tags testhooks -count=1 -timeout 15m -v -run "$2" $1 >/tmp/o.log 2>&1; rc=$?; [ $rc = 0 ] || bad=1
  grep -aE '^ *--- |^(ok|FAIL|panic)|_test\.go:[0-9]+: ' /tmp/o.log | cut -c1-700 | head -150; [ $rc = 0 ] || grep -aE '"level":"(ERROR|FATAL)"|fatal' /tmp/o.log | cut -c1-900 | sort -u | head -12; echo "S14_TEST_EXIT $rc $1"
}
run $C/api '^(TestNoEndOfALoginLosesWhatItsTokenWasIssuedFor|TestReusingARotatedRefreshTokenRevokesTheMachine|TestRevokingASignInEndsTheCredentialItHolds|TestRevokingAReplacedAccountEndsWhatItAndNoAccountMade)$'
run $C/oauthstore '^(TestAnEndTurnsOffTheTokenOfAMintItWaitedOn|Test.*[Ss]weep.*)$'
run $C/oauth '^TestALimitedMembersOwnSignInGivesNoToken$'
run ./cmd/cipherd '^(TestALookWritesTheRowsOfAnEndedToken|TestALookGoesOnWithoutTheNames)$'
run ./cmd/cipherd "^TestARevokedRightIsCutWithinTenSeconds\$${1:+/$1}"
echo "S14_STEPS_EXIT $bad"; exit $bad
