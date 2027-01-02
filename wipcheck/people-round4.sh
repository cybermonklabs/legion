#!/usr/bin/env bash
# people-round4.sh: an answered end after the way back and an address in both lists: vet, units, the live tests of both sets, and both tests on the code before
set -uo pipefail; export GOMAXPROCS=12; F=0; B=03dffb4e0a2bce2494a6a30cfb04cca6af94e3ae
V="./cmd/cipherd ./internal/cipher/ends ./internal/cipher/config ./natscred ./internal/cipher/natscallout"
for tags in '' testhooks; do go -C packages/envoy vet -tags "$tags" $V 2>&1 | grep -v downloading | cut -c1-300 | head -30; rc=${PIPESTATUS[0]}; echo "R4_VET_${tags:-none}_EXIT $rc"; [ $rc = 0 ] || F=1; done
run(){ local n=$1; shift; go -C packages/envoy test -tags testhooks -count=1 -timeout 20m -v "$@" >/tmp/$n.log 2>&1; local rc=$?; echo "R4_${n}_EXIT $rc pass $(grep -acE '^ *--- PASS' /tmp/$n.log) fail $(grep -acE '^ *--- FAIL' /tmp/$n.log) skip $(grep -acE '^ *--- SKIP' /tmp/$n.log)"
 grep -aE '^ *--- FAIL|^(ok|FAIL|panic|#)' /tmp/$n.log | cut -c1-200 | head -40
 [ $rc = 0 ] || grep -aE '_test\.go:[0-9]+: |Error:|expected|actual|Messages|^panic' /tmp/$n.log | grep -avE ': > (CONNECT|PUT|POST|GET)|: < ' | cut -c1-500 | head -40; return $rc; }
run units ./internal/cipher/ends ./internal/cipher/config ./natscred ./internal/cipher/natscallout || F=1
run looks -run '^(TestALook|TestARow|TestAnEnd|TestAnAnswered|TestLoginExpiry|TestASessionThatAsks|TestAShown|TestACut|TestTheLook)' ./cmd/cipherd || F=1
run sets -run '^(TestAKindWithoutAnAccountIsRefusedOnTheNewServersAlone|TestANewServerWithoutALayoutLetsNobodyIn|TestEachSetHasItsOwnLevel|TestNewServersThatRefuseTheServiceKeepNoPodOut|TestOneSetAwayStopsNothingOnTheOther|TestProgramsSignInOnBothSets|TestTodaysStopStopsNobodyOnTheNewServers|TestWithoutTheSettingTheBrokerHasOneSet|TestASessionThatMovesSignsInOnTheOtherSet|TestASessionThatWasInIsRefusedOnceTheListChanges|TestWithoutTheListTodaysServersLetInBoth|TestNoSessionGetsInOnTheNewServersYet|TestACopyOpensThePoolsOfASignInWholeOnlyForAHub|TestASignInThatWasJudgedBeforeTheEndIsCutWithASecondSet|TestTodaysServersAloneFinishNothing|TestEachSetLetsInItsOwnPaths|TestARefusalByTheListStoresNothing|TestAProgramTooOldForNativeStillRegisters|TestEveryUseOfTheLoginsTablesIsInTheDatabaseThatItsSettingNames|TestServicesThatSignInAtTheSameMomentAreAllLetIn)$' ./cmd/cipherd || F=1
grep -aE '^--- (PASS|FAIL|SKIP)' /tmp/sets.log /tmp/looks.log | cut -c1-130
echo "== the code before"; git fetch -q --depth=1 origin $B; 
for f in internal/cipher/config/nats.go cmd/cipherd/connection_cut.go; do git show $B:packages/envoy/$f >packages/envoy/$f || F=1; done
run oldaddress -run '^TestNATSCalloutSettings$' ./internal/cipher/config && F=1
run oldalarm -run '^TestAnAnsweredEndIsAskedAboutAgainAndNeverCountsAsOverdue$' ./cmd/cipherd && F=1
echo "R4_EXIT $F"; exit $F
