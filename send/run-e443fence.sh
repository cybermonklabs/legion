#!/bin/bash
# run-e443fence.sh: #12513's fence races (tester_e443_fence_attack_test.go) at e443618b and at its parent
# 878a8f62 (the merge of main, before the fence), the negative control. Logs in send/re443fence/.
set -u
S=/legion/scratch/tmp/infra9352-tester/send; R=$S/re443fence; rm -rf $R; mkdir -p $R
REPO=/legion/workspaces/cybermonklabs/legion/infra-9352
N=e443618b5b8bc0baa49771d7c44f9936620b2767; M=878a8f6260
export GOWORK=off CGO_ENABLED=1 GOFLAGS=-p=2 DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" BROKER_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN"
for c in $N $M; do d=$S/t-${c:0:8}; [ -d "$d/packages/envoy" ] || { mkdir -p "$d"; git -C "$REPO" archive "$c" packages/envoy packages/contracts go.work go.work.sum packages/daemon tools | tar -x -C "$d"; }; done
H=$S/t-${N:0:8}/packages/envoy; P=$S/t-${M:0:8}/packages/envoy
cp $S/tester_e443_fence_attack_test.go $H/cmd/listener/; cp $S/tester_e443_fence_attack_test.go $P/cmd/listener/
run() {
  local label=$1 dir=$2
  echo "command: cd $dir && go test -race -count=1 -v -timeout 20m -run '^(TestTesterAttackAnAdminDeleteAroundTheFencesReadLeavesNoDeletedTopic|TestTesterObserveARowUndecodableAtTheFencesRead|TestTesterAttackASecondFirstRegistrationRacingTheFenceLeavesNoDeletedTopic)\$' ./cmd/listener" > $R/$label.log
  (cd $dir && flock /legion/scratch/tmp/infra9352.build.lock go test -race -count=1 -v -timeout 20m -run '^(TestTesterAttackAnAdminDeleteAroundTheFencesReadLeavesNoDeletedTopic|TestTesterObserveARowUndecodableAtTheFencesRead|TestTesterAttackASecondFirstRegistrationRacingTheFenceLeavesNoDeletedTopic)$' ./cmd/listener) >> $R/$label.log 2>&1
  echo "$label exit=$? $(date -u +%T)" >> $R/results.txt
}
run fence-head $H
run fence-parent $P
echo "ended $(date -u +%T)" >> $R/results.txt
