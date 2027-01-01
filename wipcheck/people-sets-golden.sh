#!/usr/bin/env bash
# people-sets-golden.sh: the golden of today's rights as it stands, then with one right changed, to see what its failure says
set -uo pipefail; export GOMAXPROCS=12
P=./internal/cipher/natscallout; T='^TestTodaysServersGiveEachKindItsAccountAndRight$'
go -C packages/envoy test -tags testhooks -count=1 -timeout 10m -v -run "$T" $P >/tmp/g2.log 2>&1; rc=$?; grep -aE '^(---|ok|FAIL|panic|#)|\.go:[0-9]+' /tmp/g2.log | cut -c1-400 | head -40; echo "SETS_GOLDEN_EXIT $rc"
for tags in '' testhooks; do go -C packages/envoy vet -tags "$tags" $P 2>&1 | cut -c1-300 | head -20; echo "SETS_VET_${tags:-none}_EXIT ${PIPESTATUS[0]}"; done
sed -i 's|jsAPI + "STREAM.NAMES",|jsAPI + "STREAM.NAMES", "planted.subject",|' packages/envoy/natsgrant/natsgrant.go; git diff --stat -- packages/envoy/natsgrant | tail -1
go -C packages/envoy test -tags testhooks -count=1 -timeout 10m -v -run "$T" $P >/tmp/g3.log 2>&1; echo "SETS_PLANTED_EXIT $?"; sed -n '/is answered/,/^--- FAIL/p' /tmp/g3.log | cut -c1-200 | head -40
exit $rc
