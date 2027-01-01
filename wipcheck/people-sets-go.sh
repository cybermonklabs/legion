#!/usr/bin/env bash
# people-sets-go.sh: vet in both build modes, the whole packages that change without a server, then the live tests of both sets
set -uo pipefail; export GOMAXPROCS=12
V="./cmd/cipherd ./internal/cipher/... ./natsgrant ./natscred ./natslayout/... ./internal/holdrecord/... ./internal/bus/signedrecord"
for tags in '' testhooks; do go -C packages/envoy vet -tags "$tags" $V 2>&1 | grep -v 'downloading' | cut -c1-300 | head -40; echo "SETS_VET_${tags:-none}_EXIT ${PIPESTATUS[0]}"; done
go -C packages/envoy test -tags testhooks -count=1 -timeout 15m ./natsgrant ./natscred ./natslayout/... ./internal/cipher/config ./internal/cipher/natscallout >/tmp/u.log 2>&1; echo "SETS_UNIT_EXIT $?"
grep -aE '^ *--- FAIL|^(ok|FAIL|panic|#)|\.go:[0-9]+:|Error:|expected|actual|Messages' /tmp/u.log | cut -c1-400 | head -80
bash wipcheck/people-sets-live.sh "${1:-^(TestProgramsSignInOnBothSets|TestAKindWithoutAnAccountIsRefusedOnTheNewServersAlone|TestANewServerWithoutALayoutLetsNobodyIn|TestWithoutTheSettingTheBrokerHasOneSet|TestEachSetHasItsOwnLevel|TestOneSetAwayStopsNothingOnTheOther|TestNewServersThatRefuseTheServiceKeepNoPodOut|TestNoSessionGetsInOnTheNewServersYet|TestLoginLevel.*)$}"
