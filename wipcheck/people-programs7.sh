#!/usr/bin/env bash
# people-programs7.sh: vet of both test packages, natscallout whole, and the live tests of programs on both sets
set -uo pipefail; export GOMAXPROCS=12; F=0
for tags in '' testhooks; do go -C packages/envoy vet -tags "$tags" ./cmd/cipherd ./internal/cipher/natscallout 2>&1 | grep -v downloading | cut -c1-300 | head -30; rc=${PIPESTATUS[0]}; echo "P7_VET_${tags:-none}_EXIT $rc"; [ $rc = 0 ] || F=1; done
run(){ local n=$1; shift; go -C packages/envoy test -tags testhooks -count=1 -timeout 20m "$@" >/tmp/$n.log 2>&1; local rc=$?; echo "P7_${n}_EXIT $rc"; [ $rc = 0 ] || F=1
 grep -aE '^ *--- FAIL|^(ok|FAIL|panic|#)' /tmp/$n.log | cut -c1-200 | head -40; [ $rc = 0 ] || grep -aE '_test\.go:[0-9]+: |Error:|expected|actual|^panic' /tmp/$n.log | grep -avE ': > (CONNECT|PUT|POST|GET)|: < ' | cut -c1-600 | head -40; }
run natscallout ./internal/cipher/natscallout
run programs -v -run '^(TestProgramsSignInOnBothSets|TestAKindWithoutAnAccountIsRefusedOnTheNewServersAlone|TestANewServerWithoutALayoutLetsNobodyIn|TestWithoutTheSettingTheBrokerHasOneSet|TestEachSetHasItsOwnLevel|TestOneSetAwayStopsNothingOnTheOther|TestTodaysStopStopsNobodyOnTheNewServers|TestNewServersThatRefuseTheServiceKeepNoPodOut|TestNoSessionGetsInOnTheNewServersYet)$' ./cmd/cipherd
grep -aE '^ *--- (PASS|FAIL|SKIP)' /tmp/programs.log | cut -c1-120; echo "P7_EXIT $F"; exit $F
