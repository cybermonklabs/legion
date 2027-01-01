#!/usr/bin/env bash
# people-cutpause.sh: the closer after its pauses were repaired: vet, its tests alone, with race, and many at once so that the machine is busy, then its planted faults
set -uo pipefail; bad=0; C=./internal/cipher/closer
go -C packages/envoy vet $C && go -C packages/envoy vet -tags testhooks $C ./cmd/cipherd; rc=$?; echo "CUTPAUSE_VET_EXIT $rc"; [ $rc = 0 ] || bad=1
show() { grep -aE '^(ok|FAIL|panic)|--- FAIL|WARNING: DATA RACE' "$1" | sort | uniq -c | cut -c1-200; grep -aE '_test\.go:[0-9]+: |Error|expected|actual' "$1" | cut -c1-300 | head -40; }
go -C packages/envoy test -tags testhooks -count=20 -timeout 15m $C >/tmp/a.log 2>&1; rc=$?; show /tmp/a.log; echo "CUTPAUSE_REPEAT_EXIT $rc"; [ $rc = 0 ] || bad=1
go -C packages/envoy test -race -tags testhooks -count=5 -timeout 15m $C >/tmp/b.log 2>&1; rc=$?; show /tmp/b.log; echo "CUTPAUSE_RACE_EXIT $rc"; [ $rc = 0 ] || bad=1
go -C packages/envoy test -tags testhooks -c -o /tmp/closer.test $C || bad=1
cd packages/envoy/internal/cipher/closer; : >/tmp/c.log; pids=()
for i in $(seq 24); do (GOMAXPROCS=2 /tmp/closer.test -test.count=6 -test.timeout 14m >/tmp/c.$i.log 2>&1 || { echo "copy $i failed" >>/tmp/c.log; grep -aE '^\s+--- FAIL|^--- FAIL|_test\.go:[0-9]+|expected|actual|panic' /tmp/c.$i.log | cut -c1-300 | head -30 >>/tmp/c.log; }) & pids+=($!); done; wait "${pids[@]}"
echo "CUTPAUSE_LOAD failed copies: $(grep -c '^copy' /tmp/c.log) of 24"; head -60 /tmp/c.log; [ -s /tmp/c.log ] && bad=1
cd - >/dev/null
mapfile -t F < <(cd packages/envoy/internal/cipher/closer/testdata/mutants && ls nats-closer-*.patch | sed 's/\.patch$//')
echo "CUTPAUSE_FAULTS ${#F[@]}"; bash wipcheck/why.sh "${F[@]}"; rc=$?; echo "CUTPAUSE_FAULTS_EXIT $rc"; [ $rc = 0 ] || bad=1
echo "CUTPAUSE_EXIT $bad"; exit $bad
