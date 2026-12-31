#!/usr/bin/env bash
# people-gossip.sh: each route of n3 goes over its relay: the forced order with and without the setting, then the cut's tests
set -uo pipefail; export GOMAXPROCS=12; P=packages/envoy/internal/testnats/process.go; bad=0
t() { go -C packages/envoy test -tags testhooks ./cmd/cipherd -run "$1" -count="$2" -parallel 3 -timeout 25m -v >/tmp/t.log 2>&1; rc=$?; echo "$3: exit $rc, $(grep -c '^--- PASS' /tmp/t.log) passed, $(grep -c '^--- FAIL' /tmp/t.log) failed"; }
go -C packages/envoy vet -tags testhooks ./internal/testnats ./cmd/cipherd 2>&1 | tail -5; echo "GOSSIP_VET ${PIPESTATUS[0]}"
t '^TestScratchNoRouteGoesPastTheRelay$' 10 "WITH the setting"; [ $rc = 0 ] || { bad=1; tail -60 /tmp/t.log | cut -c1-300; }; grep -m3 'had routes to' /tmp/t.log; grep -m6 'Trying to connect' /tmp/t.log | cut -c1-200
cp $P /tmp/keep.go; sed -i 's/ advertise: \\"127.0.0.1:1\\",//' $P; cmp -s $P /tmp/keep.go && { echo "NOT REVERTED"; exit 9; }
t '^TestScratchNoRouteGoesPastTheRelay$' 10 "WITHOUT the setting"; [ $rc = 1 ] || bad=1; grep -m3 'had routes to\|still has a route' /tmp/t.log; grep -m6 'Trying to connect' /tmp/t.log | cut -c1-200; [ "$(grep -c '^--- PASS' /tmp/t.log)" = 0 ] || echo "NOT EACH TIME"
cp /tmp/keep.go $P
t '^TestNothingFromAfterTheEndReachesASessionOnAServerThatIsCutOff$' 10 "the test that was seen red, with the setting"; [ $rc = 0 ] || { bad=1; tail -60 /tmp/t.log | cut -c1-300; }
F=$(grep -l 'newCutStand\|StartCalloutHubProcesses' packages/envoy/cmd/cipherd/*_test.go); R=$(grep -h '^func Test' $F | sed 's/func \(Test[A-Za-z0-9_]*\).*/\1/' | grep -v Scratch | sort -u | paste -sd'|')
t "^($R)\$" 1 "each test of the files that start this hub"; [ $rc = 0 ] || { bad=1; grep -A12 '^--- FAIL' /tmp/t.log | cut -c1-300 | head -60; }
echo "GOSSIP_EXIT $bad"; exit $bad
