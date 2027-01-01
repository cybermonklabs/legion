#!/usr/bin/env bash
# people-sets12.sh: the live tests of both sets with the row of the topology step put right, with vet of their package
set -uo pipefail; export GOMAXPROCS=12; cd packages/envoy
go vet -tags testhooks ./cmd/cipherd; v=$?
go test -tags testhooks -count=1 -v -run '^(TestProgramsSignInOnBothSets|TestAKindWithoutAnAccountIsRefusedOnTheNewServersAlone|TestOneSetAwayStopsNothingOnTheOther|TestTodaysStopStopsNobodyOnTheNewServers)$' ./cmd/cipherd >/tmp/s12.log 2>&1; b=$?; grep -aE '^ *--- |^(ok|FAIL)' /tmp/s12.log | cut -c1-140; [ $b = 0 ] || grep -aE '_test\.go:[0-9]+:' /tmp/s12.log | cut -c1-260 | head -12; echo "SETS12_EXIT $v $b"; exit $((v+b))
