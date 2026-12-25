#!/bin/bash
# run-e443live.sh: deep review (E) with a live chunked victim in the listener's copy, at e443618b and
# main 00940de7; the cross-listener second first registration at the parent 878a8f62 with every
# helper file in place. Logs in send/re443live/.
set -u
S=/legion/scratch/tmp/infra9352-tester/send; R=$S/re443live; rm -rf $R; mkdir -p $R
export GOWORK=off CGO_ENABLED=1 GOFLAGS=-p=2 DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" BROKER_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN"
run() {
  local label=$1 dir=$2 re=$3
  echo "command: cd $dir && go test -race -count=1 -v -timeout 20m -run '$re' ./cmd/listener" > $R/$label.log
  (cd $dir && flock /legion/scratch/tmp/infra9352.build.lock go test -race -count=1 -v -timeout 20m -run "$re" ./cmd/listener) >> $R/$label.log 2>&1
  echo "$label exit=$? $(date -u +%T)" >> $R/results.txt
}
for c in e443618b 00940de7 878a8f62; do cp $S/tester_e443_fence_attack_test.go $S/tester_e443_deep_attack_test.go $S/tester_e443_cross_attack_test.go $S/t-$c/packages/envoy/cmd/listener/; done
LIVE='^(TestTesterAttackAForgedHeadNamingALiveRecordsGenerationLeavesItsChunks|TestTesterObserveAForgedHeadAtAPrincipalClear)$'
run live-head $S/t-e443618b/packages/envoy "$LIVE"
run live-main $S/t-00940de7/packages/envoy "$LIVE"
run cross-parent $S/t-878a8f62/packages/envoy '^TestTesterAttackASecondFirstRegistrationThroughAnotherListenerLeavesNoDeletedTopic$'
echo "ended $(date -u +%T)" >> $R/results.txt
