#!/usr/bin/env bash
# people-sets-golden.sh: runs the golden of today's rights as it stands, and prints what the service gives where it differs
set -uo pipefail; export GOMAXPROCS=12
P=./internal/cipher/natscallout; T='^TestTodaysServersGiveEachKindItsAccountAndRight$'
go -C packages/envoy test -tags testhooks -count=1 -timeout 10m -v -run "$T" $P >/tmp/g2.log 2>&1; rc=$?; grep -aE '^(---|ok|FAIL|panic|#)|\.go:[0-9]+|^ +[-+]' /tmp/g2.log | cut -c1-400 | head -60; echo "SETS_GOLDEN_EXIT $rc"
for tags in '' testhooks; do go -C packages/envoy vet -tags "$tags" $P 2>&1 | cut -c1-300 | head -20; echo "SETS_VET_${tags:-none}_EXIT ${PIPESTATUS[0]}"; done
exit $rc
