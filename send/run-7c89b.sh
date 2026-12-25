#!/bin/bash
# run-7c89b.sh: the deep review's order (A), in the store at 7c891f37, c9e37145 and main 9a9789d8, and
# through the routes at 7c891f37 and c9e37145. Logs in send/r7c891f37-b/.
set -u
export GOWORK=off CGO_ENABLED=1 GOFLAGS=-p=2 DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" BROKER_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN"
S=/legion/scratch/tmp/infra9352-tester/send; R=$S/r7c891f37-b; rm -rf $R; mkdir -p $R
run() {
  local label=$1 dir=$2 pkg=$3 re=$4
  echo "command: cd $dir && go test -race -count=1 -v -timeout 20m -run '$re' $pkg" > $R/$label.log
  (cd $dir && go test -race -count=1 -v -timeout 20m -run "$re" $pkg) >> $R/$label.log 2>&1
  echo "$label exit=$? $(date -u +%T)" >> $R/results.txt
}
for c in 7c891f37 c9e37145; do
  D=$S/t-$c/packages/envoy
  cp $S/tester_7c89_attack_test.go $D/cmd/listener/
  cp $S/tester_7c89_session_attack_test.go $D/internal/session/
  run store-$c $D ./internal/session '^(TestTesterAttackTwoPartialUnsubscribesDoNotLetAHeldRegistrationRestoreTheSecond|TestTesterObserveACopyHoldingAnotherRecordAtTheLeadersRevision)$'
  run routes-$c $D ./cmd/listener '^(TestTesterAttackTwoPartialUnsubscribesThroughTheRoutesLandNoUnsubscribedTopic|TestTesterAttackAStalePUBEntryOverADamagedPRIVHeadShowsATokenWithoutPRIVNothingOfIt|TestTesterObserveAPublicDamagedRecordHiddenUntilTheNextRegistration|TestTesterAttackTwoRemovalsThroughTheRoutesLandNoDeletedTopic)$'
done
M=$S/t-main-9a9789d8/packages/envoy
cp $S/main-only/tester_departure2_main_test.go $S/main-only/tester_two_removals_main_test.go $M/internal/session/
run store-main $M ./internal/session '^(TestTesterAttackTwoPartialUnsubscribesDoNotLetAHeldRegistrationRestoreTheSecond|TestTesterObserveACopyHoldingAnotherRecordAtTheLeadersRevision)$'
echo "ended $(date -u +%T)" >> $R/results.txt
