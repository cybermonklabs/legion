#!/usr/bin/env bash
# people-cut2-short.sh: parts 2 and 3 after the stop went: vet, the packages it touched, and the live tests of both sets
set -uo pipefail; export GOMAXPROCS=12; F=0
V="./cmd/cipherd ./cmd/cipher-refgen ./internal/cipher/... ./natsgrant ./natscred ./natslayout/... ./internal/holdrecord/... ./internal/bus/signedrecord"
for tags in '' testhooks; do go -C packages/envoy vet -tags "$tags" $V 2>&1 | grep -v 'downloading' | cut -c1-300 | head -40; rc=${PIPESTATUS[0]}; echo "CUT2_VET_${tags:-none}_EXIT $rc"; [ $rc = 0 ] || F=1; done
run(){ local n=$1; shift; go -C packages/envoy test -tags testhooks -count=1 -timeout 20m "$@" >/tmp/$n.log 2>&1; local rc=$?; echo "CUT2_${n}_EXIT $rc"; [ $rc = 0 ] || F=1
 grep -aE '^ *--- FAIL|^(ok|FAIL|panic|#)' /tmp/$n.log | cut -c1-200 | head -50
 [ $rc = 0 ] || grep -aE '_test\.go:[0-9]+: |Error:|expected|actual|Messages|^panic' /tmp/$n.log | grep -avE ': > (CONNECT|PUT|POST|GET)|: < ' | cut -c1-600 | head -60; }
run units ./internal/cipher/natscallout ./internal/cipher/natshold ./internal/holdrecord/... ./internal/bus/signedrecord ./natsgrant ./natscred ./internal/cipher/config ./internal/cipher/logindb ./internal/cipher/ends ./cmd/cipher-refgen
run api -run 'Hold|Route' ./internal/cipher/api
run sets -v -run '^(TestAKindWithoutAnAccountIsRefusedOnTheNewServersAlone|TestANewServerWithoutALayoutLetsNobodyIn|TestEachSetHasItsOwnLevel|TestNewServersThatRefuseTheServiceKeepNoPodOut|TestOneSetAwayStopsNothingOnTheOther|TestProgramsSignInOnBothSets|TestTodaysStopStopsNobodyOnTheNewServers|TestWithoutTheSettingTheBrokerHasOneSet|TestASessionThatMovesSignsInOnTheOtherSet|TestASessionThatWasInIsRefusedOnceTheListChanges|TestWithoutTheListTodaysServersLetInBoth|TestNoSessionGetsInOnTheNewServersYet|TestACopyOpensThePoolsOfASignInWholeOnlyForAHub|TestASignInThatWasJudgedBeforeTheEndIsCutWithASecondSet|TestTodaysServersAloneFinishNothing|TestEachSetLetsInItsOwnPaths|TestARefusalByTheListStoresNothing|TestAProgramTooOldForNativeStillRegisters|TestEveryUseOfTheLoginsTablesIsInTheDatabaseThatItsSettingNames|TestServicesThatSignInAtTheSameMomentAreAllLetIn)$' ./cmd/cipherd
grep -aE '^--- (PASS|FAIL|SKIP)' /tmp/sets.log | cut -c1-120; echo "CUT2_EXIT $F"; exit $F
