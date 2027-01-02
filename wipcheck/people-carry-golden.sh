#!/usr/bin/env bash
# people-carry-golden.sh: writes the golden of today's rights on the tree as it is, and shows it
set -uo pipefail; export GOMAXPROCS=12
P=./internal/cipher/natscallout; T='^TestTodaysServersGiveEachKindItsAccountAndRight$'
go -C packages/envoy test -tags testhooks -count=1 -timeout 10m -run "$T" $P -args -update-todays-rights >/tmp/g.log 2>&1; rc=$?; grep -aE '^(---|ok|FAIL|panic|#)|\.go:[0-9]+' /tmp/g.log | cut -c1-300 | head -20; echo "CARRY_GOLDEN_EXIT $rc"
echo GOLDEN_BEGIN; cat packages/envoy/internal/cipher/natscallout/testdata/todays-rights.txt; echo GOLDEN_END; exit $rc
