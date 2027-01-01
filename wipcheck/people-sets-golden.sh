#!/usr/bin/env bash
# people-sets-golden.sh: writes the golden of today's rights, prints it packed, then runs its test without the flag
set -uo pipefail; export GOMAXPROCS=12
P=./internal/cipher/natscallout; G=packages/envoy/internal/cipher/natscallout/testdata/todays-rights.json; T='^TestTodaysServersGiveEachKindItsAccountAndRight$'
go -C packages/envoy test -tags testhooks -count=1 -timeout 10m -run "$T" $P -args -update-todays-rights >/tmp/g.log 2>&1; echo "SETS_WRITE_EXIT $?"; tail -40 /tmp/g.log | cut -c1-400
wc "$G"; sha256sum "$G"
echo SETS_GOLDEN_BEGIN; xz -9e -c "$G" | base64 -w 300; echo SETS_GOLDEN_END
go -C packages/envoy test -tags testhooks -count=1 -timeout 10m -v -run "$T" $P >/tmp/g2.log 2>&1; rc=$?; grep -aE '^(---|ok|FAIL|panic)|_test\.go:[0-9]+:' /tmp/g2.log | cut -c1-400 | head -30; echo "SETS_GOLDEN_EXIT $rc"; exit $rc
