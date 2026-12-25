#!/bin/bash
# run-13899h.sh <head>: #13899's next head: the two-role order (with the late ordinary topic row), the
# kept-only leader rows, and every tester 13899 attack as guards, at <head> and at 64c3e1af; the PR's
# tests, the callers' store tests and E4 at <head>. Logs in send/r13899-h-<head8>/.
set -u
S=/legion/scratch/tmp/infra9352-tester/send; REPO=/legion/workspaces/cybermonklabs/legion/infra-9352
N=$1; R=$S/r13899-h-${N:0:8}; rm -rf $R; mkdir -p $R
export GOWORK=off CGO_ENABLED=1 GOFLAGS=-p=2 DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" BROKER_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN"
d=$S/t-${N:0:8}; [ -d "$d/packages/envoy" ] || { mkdir -p "$d"; git -C "$REPO" archive "$N" packages/envoy packages/contracts go.work go.work.sum packages/daemon tools | tar -x -C "$d"; }
H=$d/packages/envoy; P=$S/t-64c3e1af/packages/envoy
git -C $REPO show 64c3e1af974aff5f88c922fdbdc2d30cca89fd1b:packages/envoy/internal/store/role_release_interest_test.go > $P/internal/store/role_release_interest_test.go
run() {
  local label=$1 dir=$2 pkg=$3 re=$4
  echo "command: cd $dir && go test -race -count=1 -v -timeout 15m -run '$re' $pkg" > $R/$label.log
  (cd $dir && flock /legion/scratch/tmp/infra9352.build.lock go test -race -count=1 -v -timeout 15m -run "$re" $pkg) >> $R/$label.log 2>&1
  echo "$label exit=$? $(date -u +%T)" >> $R/results.txt
}
for x in $H $P; do cp $S/tester_13899_attack_test.go $x/internal/store/; done
run attacks-head $H ./internal/store '^TestTesterAttack13899'
[ "$H" != "$P/" ] && [ "${N:0:8}" != "64c3e1af" ] && run attacks-64c3 $P ./internal/store '^TestTesterAttack13899'
run prtests-head $H ./internal/store '^(TestADeregistrationThatKeepsASupersededLaneRemovesATopicSubscribedSinceItsRead|TestARowUndecodableAtADeregistrationsWriteIsLeftOnlyWhenItsReadFoundASupersededLane)$'
run callers-head $H ./internal/store '^Test.*(Role|Release|Remov|Deregist|Unsubscrib|Interest)'
run e4-head $H ./cmd/listener '^TestEveryListedEnvoyRouteRefusesAnOlderEpochAsSuperseded$/E4'
echo "ended $(date -u +%T)" >> $R/results.txt
