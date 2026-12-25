#!/bin/bash
# run-13899e.sh: #13899 at 75d44516, second batch: the lagging-copy test with the removal-then-restore
# rows at the head and at d54e7a9d; the PR's 75d44516 test file run against d54e7a9d's and main
# 00940de7's production code; the listener's E4 rows at the head. Logs in send/r13899-e/.
set -u
S=/legion/scratch/tmp/infra9352-tester/send; R=$S/r13899-e; rm -rf $R; mkdir -p $R
REPO=/legion/workspaces/cybermonklabs/legion/infra-9352
N=75d4451688cf73a108babfcd8ed7f3e88a2ce959
export GOWORK=off CGO_ENABLED=1 GOFLAGS=-p=2 DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" BROKER_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN"
H=$S/t-75d44516/packages/envoy; D=$S/t-d54e7a9d/packages/envoy; M=$S/t-00940de7/packages/envoy
run() {
  local label=$1 dir=$2 pkg=$3 re=$4
  echo "command: cd $dir && go test -race -count=1 -v -timeout 15m -run '$re' $pkg" > $R/$label.log
  (cd $dir && flock /legion/scratch/tmp/infra9352.build.lock go test -race -count=1 -v -timeout 15m -run "$re" $pkg) >> $R/$label.log 2>&1
  echo "$label exit=$? $(date -u +%T)" >> $R/results.txt
}
cp $S/tester_13899_attack_test.go $H/internal/store/; cp $S/tester_13899_attack_test.go $D/internal/store/
run lag-head $H ./internal/store '^TestTesterAttack13899ALaggingCopy'
run lag-d54e $D ./internal/store '^TestTesterAttack13899ALaggingCopy'
for d in $D $M; do git -C $REPO show $N:packages/envoy/internal/store/role_release_interest_test.go > $d/internal/store/role_release_interest_test.go; done
PRT='^TestADeregistrationThatKeepsASupersededLaneRemovesATopicSubscribedSinceItsRead$'
run prnew-d54e $D ./internal/store "$PRT"
run prnew-main $M ./internal/store "$PRT"
git -C $REPO show d54e7a9d808cedd6a0bbea98958a8fcc7a1a92c9:packages/envoy/internal/store/role_release_interest_test.go > $D/internal/store/role_release_interest_test.go
run e4-head $H ./cmd/listener '^TestEveryListedEnvoyRouteRefusesAnOlderEpochAsSuperseded$/E4'
echo "ended $(date -u +%T)" >> $R/results.txt
