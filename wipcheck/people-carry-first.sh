#!/usr/bin/env bash
# people-carry-first.sh: vet in both build modes, then the tests that the carry changed
set -uo pipefail; export GOMAXPROCS=12; F=0
V="./cmd/cipherd ./internal/cipher/... ./natsgrant ./natscred ./natslayout/... ./internal/holdrecord/... ./internal/bus/signedrecord"
for tags in '' testhooks; do go -C packages/envoy vet -tags "$tags" $V 2>&1 | grep -v 'downloading' | cut -c1-300 | head -40; rc=${PIPESTATUS[0]}; echo "CARRY_VET_${tags:-none}_EXIT $rc"; [ $rc = 0 ] || F=1; done
go -C packages/envoy test -tags testhooks -count=1 -timeout 20m ./internal/cipher/natshold ./internal/cipher/logindb >/tmp/u.log 2>&1 || F=1
go -C packages/envoy test -tags testhooks -count=1 -timeout 20m -v -run '^(TestProgramsSignInOnBothSets|TestAKindWithoutAnAccountIsRefusedOnTheNewServersAlone|TestSignInsOnTheTwoSetsShareNoReadOfAStop|TestAStopOfOneSetStopsNobodyOnTheOther|TestAReadThatHangsHoldsUpNoOtherService|TestServicesThatSignInAtTheSameMomentAreAllLetIn)$' ./cmd/cipherd >>/tmp/u.log 2>&1 || F=1
grep -aE '^ *--- |^(ok|FAIL|panic|#)|_test\.go:[0-9]+:|Error:|expected|actual' /tmp/u.log | cut -c1-500 | head -120; echo "CARRY_FIRST_EXIT $F"; exit $F
