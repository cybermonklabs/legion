#!/bin/bash
# run-14005.sh: #14005 at fc666062 and its base 3f670058 (the negative control). The PR's bus and
# listener tests by name, the served-series test, and the tester's attacks
# (tester_14005_attack_test.go), at the head; the same tests at the base with the PR's test files and
# its bustest helper laid on. Logs in send/r14005-fc66/.
set -u
S=/legion/scratch/tmp/infra9352-tester/send; REPO=/legion/workspaces/cybermonklabs/legion/infra-9352
N=fc666062a492eb925e270042de1cda49264cf187; BASE=3f670058875b23225304324b64a540573f77a738
R=$S/r14005-fc66; rm -rf $R; mkdir -p $R
export GOWORK=off CGO_ENABLED=1 GOFLAGS=-p=2 DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" BROKER_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN"
tree() { local d=$S/t-${1:0:8}; [ -d "$d/packages/envoy" ] || { mkdir -p "$d"; git -C "$REPO" archive "$1" packages/envoy packages/contracts go.work go.work.sum packages/daemon tools | tar -x -C "$d"; }; echo $d/packages/envoy; }
H=$(tree $N); P=$(tree $BASE)
run() {
  local label=$1 dir=$2 pkg=$3 re=$4
  echo "command: cd $dir && go test -race -count=1 -v -timeout 15m -run '$re' $pkg" > $R/$label.log
  (cd $dir && flock /legion/scratch/tmp/infra9352.build.lock go test -race -count=1 -v -timeout 15m -run "$re" $pkg) >> $R/$label.log 2>&1
  echo "$label exit=$? $(date -u +%T)" >> $R/results.txt
}
BUS='^(TestAStoredRead.*|TestAKeptLaneCursorTheLeaderCannotServeIsAnErrorNotTheZeroCursor|TestADirectSendRecord.*|TestEachStoredReadTheLeaderCannotServeCountsOnceOnItsWritersSeries|TestTesterAttack14005.*)$'
LIS='^(TestATakeoverPass.*|TestAFloorMissedTakeoverRecordDoesNotFinishOnAFirstMessageItCannotRead|TestAHeldHandoverRaisesItsAlertWhenItsMailCheckCannotReadTheReplacedSubject|TestAKeptRoleDrainDoesNotEndDrainedOnACopyItCannotRead|TestAKeptLaneWhoseHeadCannotBeReadIsNotSkipped|TestTheWakeScanOfAKeptLaneAnswersAnErrorForACopyItCannotRead|TestTheKeptRoleSweepDoesNotSkipCopiesWhoseEndItCannotRead|TestADrainedKeepTimeLaneLeavesTheDefaultLaneItsBusyClaimRetry|TestALaneWhoseHeadCannotBeReadHoldsBackNoOtherLane|TestALaneDiscoveryThatIsNotAnsweredStillWalksTheDefaultLane|TestASweepDoesNotReportLaneDiscoveryItsShutdownCancelled|TestASweepWhoseLaneDiscoveryFailsStillWalksTheDefaultLane|TestEveryServedSeries.*|TestTheListenerServes.*)$'
cp $S/tester_14005_attack_test.go $H/internal/bus/
run bus-head $H ./internal/bus "$BUS"
run listener-head $H ./cmd/listener "$LIS"
for f in internal/bus/stored_unreadable_test.go internal/bus/stored_unreadable_count_test.go internal/bus/bustest/unreadable.go cmd/listener/unreadable_subject_test.go cmd/listener/role_keep_lane_holdback_test.go; do git -C $REPO show $N:packages/envoy/$f > $P/$f; done
cp $S/tester_14005_attack_test.go $P/internal/bus/
run bus-base $P ./internal/bus "$BUS"
run listener-base $P ./cmd/listener "$LIS"
echo "ended $(date -u +%T)" >> $R/results.txt
