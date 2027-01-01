#!/usr/bin/env bash
# people-sets-first.sh: the tables of both stops, then the live tests of the programs on both sets
set -uo pipefail; export GOMAXPROCS=12
go -C packages/envoy test -tags testhooks -count=1 ./internal/cipher/logindb ./internal/cipher/api ./cmd/cipher-refgen >/tmp/l.log 2>&1; echo "SETS_TABLES_EXIT $?"; grep -aE '^ *--- FAIL|^(ok|FAIL|panic|#)|_test\.go:[0-9]+|Error:|^ *[-+]|expected|actual' /tmp/l.log | cut -c1-500 | head -50
bash wipcheck/people-sets-live.sh '^(TestProgramsSignInOnBothSets|TestAKindWithoutAnAccountIsRefusedOnTheNewServersAlone|TestANewServerWithoutALayoutLetsNobodyIn|TestNoSessionGetsInOnTheNewServersYet|TestWithoutTheSettingTheBrokerHasOneSet)$'
