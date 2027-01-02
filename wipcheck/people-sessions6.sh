#!/usr/bin/env bash
# people-sessions6.sh: part 3 on the new head of part 2, with the holders of many sessions: vet, the packages both touch, and the live tests of both sets
set -uo pipefail; export GOMAXPROCS=12; F=0
V="./cmd/cipherd ./cmd/cipher-refgen ./internal/cipher/... ./natsgrant ./natscred ./natslayout/... ./internal/holdrecord/... ./internal/bus/signedrecord"
for tags in '' testhooks; do go -C packages/envoy vet -tags "$tags" $V 2>&1 | grep -v 'downloading' | cut -c1-300 | head -40; rc=${PIPESTATUS[0]}; echo "S6_VET_${tags:-none}_EXIT $rc"; [ $rc = 0 ] || F=1; done
run(){ local n=$1; shift; go -C packages/envoy test -tags testhooks -count=1 -timeout 20m "$@" >/tmp/$n.log 2>&1; local rc=$?; echo "S6_${n}_EXIT $rc"; [ $rc = 0 ] || F=1
 grep -aE '^ *--- FAIL|^(ok|FAIL|panic|#)' /tmp/$n.log | cut -c1-200 | head -50
 [ $rc = 0 ] || grep -aE '_test\.go:[0-9]+: |Error:|expected|actual|Messages|^panic' /tmp/$n.log | grep -avE ': > (CONNECT|PUT|POST|GET)|: < ' | cut -c1-600 | head -60; }
run units ./internal/cipher/natscallout ./internal/cipher/natshold ./internal/holdrecord/... ./internal/bus/signedrecord ./natsgrant ./natscred ./internal/cipher/config ./internal/cipher/logindb ./internal/cipher/ends ./cmd/cipher-refgen ./internal/cipher/oauth ./internal/cipher/oauthstore/... ./internal/cipher/sessionpath/...
run api -run 'Hold|Route' ./internal/cipher/api
run sets -v -run '^(TestTwoAuthProcessesKeepOnePathForASessionWhateverTheirSettingsSay|TestAMovedSessionsProgramComesBackOnItsNewPathByItself|TestAfterARestoreNoSessionIsInBeforeTheOperatorSetItsPath|TestTheNATSAuthServiceAdmitsABoundTokenOnlyWhenItsBindingNamesIt|TestAKindWithoutAnAccountIsRefusedOnTheNewServersAlone|TestANewServerWithoutALayoutLetsNobodyIn|TestEachSetHasItsOwnLevel|TestNewServersThatRefuseTheServiceKeepNoPodOut|TestOneSetAwayStopsNothingOnTheOther|TestProgramsSignInOnBothSets|TestTodaysStopStopsNobodyOnTheNewServers|TestWithoutTheSettingTheBrokerHasOneSet|TestASessionThatMovesSignsInOnTheOtherSet|TestASessionThatWasInIsRefusedOnceTheListChanges|TestWithoutTheListTodaysServersLetInBoth|TestNoSessionGetsInOnTheNewServersYet|TestACopyOpensThePoolsOfASignInWholeOnlyForAHub|TestASignInThatWasJudgedBeforeTheEndIsCutWithASecondSet|TestTodaysServersAloneFinishNothing|TestEachSetLetsInItsOwnPaths|TestARefusalByTheListStoresNothing|TestAProgramTooOldForNativeStillRegisters|TestEveryUseOfTheLoginsTablesIsInTheDatabaseThatItsSettingNames|TestServicesThatSignInAtTheSameMomentAreAllLetIn)$' ./cmd/cipherd
grep -aE '^--- (PASS|FAIL|SKIP)' /tmp/sets.log | cut -c1-120; echo "S6_CODE_EXIT $F"
# red(NAME, FILE, SED, TEST, PACKAGE): the test has to fail on the code from before its fix
red(){ local f=packages/envoy/internal/cipher/$2; cp $f /tmp/$1.was; sed -i "$3" $f; cmp -s $f /tmp/$1.was && { echo "S6_$1_RED nothing changed"; F=1; }
 go -C packages/envoy test -tags testhooks -count=1 -v -run "^$4\$" $5 >/tmp/$1.red 2>&1; local rc=$?; cp /tmp/$1.was $f; echo "S6_$1_RED_EXIT $rc (1 is right)"; [ $rc = 1 ] || F=1
 grep -aE '^ *--- FAIL|^#|_test\.go:[0-9]+: ' /tmp/$1.red | grep -avE ': > (CONNECT|PUT|POST|GET)|: < ' | cut -c1-260 | head -12; }
red holders oauthstore/session_bindings.go '/both.Queue(findByKeys)/d' "$(grep -oE '^func Test[A-Za-z]+' packages/envoy/internal/cipher/logindb/kept_plan_test.go | sed 's/func //' | paste -sd'|' | sed 's/.*/(&)/')" ./internal/cipher/logindb
red signin oauth/introspect.go 's/if asks != hubSignIn \&\& namesPersonAndSession/if namesPersonAndSession/' TestTheNATSAuthServiceAdmitsABoundTokenOnlyWhenItsBindingNamesIt ./cmd/cipherd
echo "S6_EXIT $F"; exit $F
