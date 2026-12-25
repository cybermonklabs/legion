#!/bin/bash
# run-e443deep.sh: the deep reviews' orders A-E (tester_e443_deep_attack_test.go, with the fence file's
# helpers) at #12513's e443618b and on main 00940de7. Logs in send/re443deep/.
set -u
S=/legion/scratch/tmp/infra9352-tester/send; R=$S/re443deep; rm -rf $R; mkdir -p $R
REPO=/legion/workspaces/cybermonklabs/legion/infra-9352
N=e443618b5b8bc0baa49771d7c44f9936620b2767; M=00940de753
export GOWORK=off CGO_ENABLED=1 GOFLAGS=-p=2 DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" BROKER_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN"
for c in $N $M; do d=$S/t-${c:0:8}; [ -d "$d/packages/envoy" ] || { mkdir -p "$d"; git -C "$REPO" archive "$c" packages/envoy packages/contracts go.work go.work.sum packages/daemon tools | tar -x -C "$d"; }; done
H=$S/t-${N:0:8}/packages/envoy; P=$S/t-${M:0:8}/packages/envoy
for d in $H $P; do cp $S/tester_e443_fence_attack_test.go $S/tester_e443_deep_attack_test.go $d/cmd/listener/; done
RE='^(TestTesterAttackALostAnswerOnAHeldFirstRegistrationLeavesNoDeletedTopic|TestTesterAttackAFenceWriteOverALaterRegistrationKeepsItsTopic|TestTesterAttackAReplayedUnsubscribeFencesAHeldRegistration|TestTesterAttackAnUndecodableKnownRecordAtAdmissionLandsNoDeletedTopic|TestTesterObserveAForgedHeadAtAPrincipalClear)$'
run() {
  local label=$1 dir=$2
  echo "command: cd $dir && go test -race -count=1 -v -timeout 20m -run '$RE' ./cmd/listener" > $R/$label.log
  (cd $dir && flock /legion/scratch/tmp/infra9352.build.lock go test -race -count=1 -v -timeout 20m -run "$RE" ./cmd/listener) >> $R/$label.log 2>&1
  echo "$label exit=$? $(date -u +%T)" >> $R/results.txt
}
run deep-head $H
run deep-main $P
echo "ended $(date -u +%T)" >> $R/results.txt
