#!/bin/bash
# run-13899f.sh: #13899 at 64c3e1af: the tester's 13899 attacks (lagging copy, retries, the undecodable
# rows seen first from the copy) at the head, 75d44516 and main 00940de7; the PR's 64c3e1af test file at
# the head and against 75d44516's and main's code; the callers' store tests and E4 at the head.
# Logs in send/r13899-f/.
set -u
S=/legion/scratch/tmp/infra9352-tester/send; R=$S/r13899-f; rm -rf $R; mkdir -p $R
REPO=/legion/workspaces/cybermonklabs/legion/infra-9352
N=64c3e1af974aff5f88c922fdbdc2d30cca89fd1b
export GOWORK=off CGO_ENABLED=1 GOFLAGS=-p=2 DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" BROKER_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN"
d=$S/t-${N:0:8}; [ -d "$d/packages/envoy" ] || { mkdir -p "$d"; git -C "$REPO" archive "$N" packages/envoy packages/contracts go.work go.work.sum packages/daemon tools | tar -x -C "$d"; }
H=$d/packages/envoy; P=$S/t-75d44516/packages/envoy; M=$S/t-00940de7/packages/envoy
run() {
  local label=$1 dir=$2 pkg=$3 re=$4
  echo "command: cd $dir && go test -race -count=1 -v -timeout 15m -run '$re' $pkg" > $R/$label.log
  (cd $dir && flock /legion/scratch/tmp/infra9352.build.lock go test -race -count=1 -v -timeout 15m -run "$re" $pkg) >> $R/$label.log 2>&1
  echo "$label exit=$? $(date -u +%T)" >> $R/results.txt
}
for x in $H $P $M; do cp $S/tester_13899_attack_test.go $x/internal/store/; done
run attacks-head $H ./internal/store '^TestTesterAttack13899'
run attacks-75d4 $P ./internal/store '^TestTesterAttack13899'
run attacks-main $M ./internal/store '^TestTesterAttack13899AnUndecodableRowSeenFirstFromTheCopy$'
PRT='^(TestADeregistrationThatKeepsASupersededLaneRemovesATopicSubscribedSinceItsRead|TestARowUndecodableAtADeregistrationsWriteIsLeftOnlyWhenItsReadFoundASupersededLane)$'
run prtests-head $H ./internal/store "$PRT"
for x in $P $M; do git -C $REPO show $N:packages/envoy/internal/store/role_release_interest_test.go > $x/internal/store/role_release_interest_test.go; done
run prnew-75d4 $P ./internal/store '^TestADeregistrationThatKeepsASupersededLaneRemovesATopicSubscribedSinceItsRead$'
run prnew-main $M ./internal/store '^TestADeregistrationThatKeepsASupersededLaneRemovesATopicSubscribedSinceItsRead$'
git -C $REPO show 75d4451688cf73a108babfcd8ed7f3e88a2ce959:packages/envoy/internal/store/role_release_interest_test.go > $P/internal/store/role_release_interest_test.go
run callers-head $H ./internal/store '^Test.*(Role|Release|Remov|Deregist|Unsubscrib|Interest)'
run e4-head $H ./cmd/listener '^TestEveryListedEnvoyRouteRefusesAnOlderEpochAsSuperseded$/E4'
echo "ended $(date -u +%T)" >> $R/results.txt
