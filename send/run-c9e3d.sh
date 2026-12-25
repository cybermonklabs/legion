#!/bin/bash
# run-c9e3d.sh: the reader's route order for the PR's second "not proven" item, and the
# second-listener field attack with its setup check, at #12513's c9e37145 and 5018ff4c. Logs in send/rc9e37145-d/.
set -u
export GOWORK=off CGO_ENABLED=1 GOFLAGS=-p=2 DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" BROKER_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN"
S=/legion/scratch/tmp/infra9352-tester/send; R=$S/rc9e37145-d; rm -rf $R; mkdir -p $R
run() {
  local label=$1 dir=$2 pkg=$3 re=$4
  echo "command: cd $dir && go test -race -count=1 -v -timeout 20m -run '$re' $pkg" > $R/$label.log
  (cd $dir && go test -race -count=1 -v -timeout 20m -run "$re" $pkg) >> $R/$label.log 2>&1
  echo "$label exit=$? $(date -u +%T)" >> $R/results.txt
}
for c in c9e37145 5018ff4c; do
  D=$S/t-$c/packages/envoy
  cp $S/tester_c9e3_attack_test.go $D/cmd/listener/
  cp $S/tester_c9e3_session_attack_test.go $D/internal/session/
  run again-$c $D ./cmd/listener '^TestTesterObserveARegistrationAfterADeleteLeftTheRecordEmptyThenADeleteDuringItsHold$'
  run second-$c $D ./internal/session '^TestTesterAttackASecondListenersRewriteOverADamagedRecordKeepsANewerBuildField$'
done
echo "ended $(date -u +%T)" >> $R/results.txt
