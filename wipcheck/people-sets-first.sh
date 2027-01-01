#!/usr/bin/env bash
# people-sets-first.sh: the live tests of the programs on both sets, and of the stop of each
set -uo pipefail; export GOMAXPROCS=12
go -C packages/envoy vet ./cmd/cipherd 2>&1 | grep -v downloading | head -20
bash wipcheck/people-sets-live.sh '^(TestProgramsSignInOnBothSets|TestAKindWithoutAnAccountIsRefusedOnTheNewServersAlone|TestANewServerWithoutALayoutLetsNobodyIn|TestNoSessionGetsInOnTheNewServersYet|TestWithoutTheSettingTheBrokerHasOneSet|TestAStopOfOneSetStopsNobodyOnTheOther|TestTheNewServersNeedNoRowWhileTheirSwitchIsOff)$'
