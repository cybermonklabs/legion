#!/bin/bash
# run-e443cross.sh: the cross-listener second first registration (tester_e443_cross_attack_test.go) at
# e443618b, its parent 878a8f62 and main 00940de7; then #13899's lagging-copy rows (direct-bucket-write
# rows fixed) at d54e7a9d. Logs in send/re443cross/.
set -u
S=/legion/scratch/tmp/infra9352-tester/send; R=$S/re443cross; rm -rf $R; mkdir -p $R
export GOWORK=off CGO_ENABLED=1 GOFLAGS=-p=2 DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" BROKER_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN"
RE='^TestTesterAttackASecondFirstRegistrationThroughAnotherListenerLeavesNoDeletedTopic$'
run() {
  local label=$1 dir=$2 pkg=$3 re=$4
  echo "command: cd $dir && go test -race -count=1 -v -timeout 20m -run '$re' $pkg" > $R/$label.log
  (cd $dir && flock /legion/scratch/tmp/infra9352.build.lock go test -race -count=1 -v -timeout 20m -run "$re" $pkg) >> $R/$label.log 2>&1
  echo "$label exit=$? $(date -u +%T)" >> $R/results.txt
}
for c in e443618b 878a8f62 00940de7; do
  d=$S/t-$c/packages/envoy
  cp $S/tester_e443_fence_attack_test.go $S/tester_e443_cross_attack_test.go $d/cmd/listener/
  run cross-$c $d ./cmd/listener "$RE"
done
cp $S/tester_13899_attack_test.go $S/t-d54e7a9d/packages/envoy/internal/store/
run lag-d54e7a9d $S/t-d54e7a9d/packages/envoy ./internal/store '^TestTesterAttack13899ALaggingCopy'
echo "ended $(date -u +%T)" >> $R/results.txt
