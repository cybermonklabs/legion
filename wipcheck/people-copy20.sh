#!/usr/bin/env bash
# people-copy20.sh FAULT...: the test of the pools twenty times, then the named faults
set -uo pipefail; export GOMAXPROCS=12
go -C packages/envoy test -tags testhooks -count=20 -timeout 15m -v -run '^TestACopyOpensThePoolsOfASignInWholeOnlyForAHub$' ./cmd/cipherd >/tmp/c20.log 2>&1; a=$?
echo "COPY20_EXIT $a passed $(grep -acE '^--- PASS: TestACopyOpens' /tmp/c20.log) failed $(grep -acE '^--- FAIL: TestACopyOpens' /tmp/c20.log) cases-before-the-first-sign-in $(grep -acE '^ +--- PASS: .*/a-hub-before-its-first-sign-in' /tmp/c20.log)"; grep -aE 'open connections for the read|^(ok|FAIL|panic)' /tmp/c20.log | cut -c1-250 | head
bash wipcheck/people-sets-faults.sh "$@"; b=$?; echo "COPY20_ALL_EXIT $a $b"; exit $((a|b))
