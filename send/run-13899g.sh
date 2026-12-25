#!/bin/bash
# run-13899g.sh: the reviewer's two-role order (TestTesterAttack13899AFirstReadOneWriteBehindKeepsALaneItDidNotSee)
# at #13899's 64c3e1af, 75d44516 and main 00940de7. Logs in send/r13899-g/.
set -u
S=/legion/scratch/tmp/infra9352-tester/send; R=$S/r13899-g; rm -rf $R; mkdir -p $R
export GOWORK=off CGO_ENABLED=1 GOFLAGS=-p=2
RE='^TestTesterAttack13899AFirstReadOneWriteBehindKeepsALaneItDidNotSee$'
for c in 64c3e1af 75d44516 00940de7; do
  d=$S/t-$c/packages/envoy
  cp $S/tester_13899_attack_test.go $d/internal/store/
  echo "command: cd $d && go test -race -count=1 -v -timeout 15m -run '$RE' ./internal/store" > $R/two-roles-$c.log
  (cd $d && flock /legion/scratch/tmp/infra9352.build.lock go test -race -count=1 -v -timeout 15m -run "$RE" ./internal/store) >> $R/two-roles-$c.log 2>&1
  echo "two-roles-$c exit=$? $(date -u +%T)" >> $R/results.txt
done
echo "ended $(date -u +%T)" >> $R/results.txt
