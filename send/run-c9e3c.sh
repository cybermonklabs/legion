#!/bin/bash
# run-c9e3c.sh: the second-listener newer-build field attack at c9e37145 and 5018ff4c, and the PR's
# changed rows (c9e37145's test files) on 5018ff4c's code in a separate tree. Logs in send/rc9e37145-c/.
set -u
export GOWORK=off CGO_ENABLED=1 GOFLAGS=-p=2 DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" BROKER_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN"
S=/legion/scratch/tmp/infra9352-tester/send; R=$S/rc9e37145-c; rm -rf $R; mkdir -p $R
REPO=/legion/workspaces/cybermonklabs/legion/infra-9352
N=c9e37145a597fc6f4617bc6a03ade553a1c636a8; P=5018ff4c3175d00cc8fb43699b901bb477246167
run() {
  local label=$1 dir=$2 pkg=$3 re=$4
  echo "command: cd $dir && go test -race -count=1 -v -timeout 20m -run '$re' $pkg" > $R/$label.log
  (cd $dir && go test -race -count=1 -v -timeout 20m -run "$re" $pkg) >> $R/$label.log 2>&1
  echo "$label exit=$? $(date -u +%T)" >> $R/results.txt
}
for c in c9e37145 5018ff4c; do
  D=$S/t-$c/packages/envoy
  cp $S/tester_c9e3_session_attack_test.go $D/internal/session/
  run second-$c $D ./internal/session '^TestTesterAttackASecondListenersRewriteOverADamagedRecordKeepsANewerBuildField$'
  cp $S/tester_c9e3_attack_test.go $D/cmd/listener/
  run handover-$c $D ./cmd/listener '^TestTesterAttackAHandoverOfASessionWhoseDamagedRecordAnUnsubscribeRewroteStands$'
done
T=$S/t-5018-headtests; rm -rf $T; mkdir -p $T
git -C $REPO archive $P packages/envoy go.work go.work.sum packages/daemon tools | tar -x -C $T
for f in internal/session/known_test.go internal/session/known_chunks_test.go internal/session/scope_test.go cmd/listener/known_record_one_registration_test.go; do
  git -C $REPO show $N:packages/envoy/$f > $T/packages/envoy/$f
done
echo "tree: 5018ff4c code with c9e37145's four changed test files" >> $R/results.txt
run prrows-session-5018 $T/packages/envoy ./internal/session '^(TestAnInterestChangeInsideTheRefreshAgeSkipsItsWriteOnlyForTheEntrysOwnRegistrationAndTopics|TestAnInterestChangeOverADamagedRecordKeepsItsRegistrationKeyAndPrincipalUnderTheEntrysScope|TestAnInterestChangeOverADamagedRecordKeepsTheNewerBuildsKeysTheStoreHoldsForIt|TestARewriteOfAKnownSessionRecordKeepsANewerBuildsKeys)$'
run prrows-listener-5018 $T/packages/envoy ./cmd/listener '^TestTheHandoverGateJudgesASessionWhoseDamagedRecordAnInterestChangeRewroteByItsPrincipal$'
echo "ended $(date -u +%T)" >> $R/results.txt
