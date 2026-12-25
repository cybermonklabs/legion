#!/bin/bash
# run-13899.sh: #13899 at d54e7a9d and main 00940de7: the tester's store attacks at both; the PR's two
# new tests at the head and on main's code; the store tests of removeInterestTopics's callers at the
# head; the listener's E4 deregistration rows at both. Logs in send/r13899/.
set -u
S=/legion/scratch/tmp/infra9352-tester/send; R=$S/r13899; rm -rf $R; mkdir -p $R
REPO=/legion/workspaces/cybermonklabs/legion/infra-9352
N=d54e7a9d808cedd6a0bbea98958a8fcc7a1a92c9; M=00940de753
export GOWORK=off CGO_ENABLED=1 GOFLAGS=-p=2 DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" BROKER_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN"
for c in $N $M; do d=$S/t-${c:0:8}; [ -d "$d/packages/envoy" ] || { mkdir -p "$d"; git -C "$REPO" archive "$c" packages/envoy go.work go.work.sum packages/daemon tools | tar -x -C "$d"; }; done
H=$S/t-${N:0:8}/packages/envoy; P=$S/t-${M:0:8}/packages/envoy
cp $S/tester_13899_attack_test.go $H/internal/store/; cp $S/tester_13899_attack_test.go $P/internal/store/
git -C $REPO show $N:packages/envoy/internal/store/role_release_interest_test.go > $P/internal/store/role_release_interest_test.go
run() {
  local label=$1 dir=$2 pkg=$3 re=$4
  echo "command: cd $dir && go test -race -count=1 -v -timeout 15m -run '$re' $pkg" > $R/$label.log
  (cd $dir && flock /legion/scratch/tmp/infra9352.build.lock go test -race -count=1 -v -timeout 15m -run "$re" $pkg) >> $R/$label.log 2>&1
  echo "$label exit=$? $(date -u +%T)" >> $R/results.txt
}
PRT='^(TestADeregistrationThatKeepsASupersededLaneRemovesATopicSubscribedSinceItsRead|TestARowUndecodableAtADeregistrationsWriteIsLeftOnlyWhenItsReadFoundASupersededLane)$'
run attacks-head $H ./internal/store '^TestTesterAttack13899'
run attacks-main $P ./internal/store '^TestTesterAttack13899'
run prtests-head $H ./internal/store "$PRT"
run prtests-main $P ./internal/store "$PRT"
run callers-head $H ./internal/store '^Test.*(Role|Release|Remov|Deregist|Unsubscrib|Interest)'
run e4-head $H ./cmd/listener '^TestEveryListedEnvoyRouteRefusesAnOlderEpochAsSuperseded$/E4'
run e4-main $P ./cmd/listener '^TestEveryListedEnvoyRouteRefusesAnOlderEpochAsSuperseded$/E4'
echo "ended $(date -u +%T)" >> $R/results.txt
