#!/bin/bash
# run-13899d.sh: #13899 at 75d44516: the tester's lagging-copy rows (unapplied subscribe and direct
# bucket write) and retry orders, the PR's tests, and the store tests of removeInterestTopics's callers.
# Logs in send/r13899-d/.
set -u
S=/legion/scratch/tmp/infra9352-tester/send; R=$S/r13899-d; rm -rf $R; mkdir -p $R
REPO=/legion/workspaces/cybermonklabs/legion/infra-9352
N=75d4451688cf73a108babfcd8ed7f3e88a2ce959
export GOWORK=off CGO_ENABLED=1 GOFLAGS=-p=2 DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" BROKER_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN"
d=$S/t-${N:0:8}; [ -d "$d/packages/envoy" ] || { mkdir -p "$d"; git -C "$REPO" archive "$N" packages/envoy packages/contracts go.work go.work.sum packages/daemon tools | tar -x -C "$d"; }
H=$d/packages/envoy
cp $S/tester_13899_attack_test.go $H/internal/store/
run() {
  local label=$1 re=$2
  echo "command: cd $H && go test -race -count=1 -v -timeout 15m -run '$re' ./internal/store" > $R/$label.log
  (cd $H && flock /legion/scratch/tmp/infra9352.build.lock go test -race -count=1 -v -timeout 15m -run "$re" ./internal/store) >> $R/$label.log 2>&1
  echo "$label exit=$? $(date -u +%T)" >> $R/results.txt
}
run attacks-head '^TestTesterAttack13899'
run prtests-head '^(TestADeregistrationThatKeepsASupersededLaneRemovesATopicSubscribedSinceItsRead|TestARowUndecodableAtADeregistrationsWriteIsLeftOnlyWhenItsReadFoundASupersededLane)$'
run callers-head '^Test.*(Role|Release|Remov|Deregist|Unsubscrib|Interest)'
echo "ended $(date -u +%T)" >> $R/results.txt
