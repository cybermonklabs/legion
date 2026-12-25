#!/bin/bash
# run-c9e3.sh: the reviewer's and architect's orders at #12513's c9e37145, at the head and at
# 5018ff4c (listener and store), and the two store probes on main a1e28d8b. Logs in send/rc9e37145-extra/.
set -u
export GOWORK=off CGO_ENABLED=1 GOFLAGS=-p=2 DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" BROKER_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN"
S=/legion/scratch/tmp/infra9352-tester/send; R=$S/rc9e37145-extra; rm -rf $R; mkdir -p $R
LRE='^(TestTesterAttackAnOmittedCapabilitiesRegistrationDoesNotSkipTheUnsubscribeBeforeAHeldOne|TestTesterObserveADeleteDuringAHeldSameRegistrationOverAnEmptyRecord|TestTesterAttackAHandoverOfASessionWhoseDamagedRecordAnUnsubscribeRewroteStands)$'
SRE='^(TestTesterAttackALaggingCopyDoesNotSkipTheInterestWriteBeforeAHeldRegistration|TestTesterObserveADamagedHeadOfAnotherPrincipalThanTheEntrysRegistration|TestTesterObserveAnInterestWriteOverADamagedKeyedRecord|TestTesterObserveAnInterestChangeWithNoRowOverAnEmptyRecordBeforeAHeldRegistration)$'
run() {
  local label=$1 dir=$2 pkg=$3 re=$4
  echo "command: cd $dir && go test -race -count=1 -v -timeout 20m -run '$re' $pkg" > $R/$label.log
  (cd $dir && go test -race -count=1 -v -timeout 20m -run "$re" $pkg) >> $R/$label.log 2>&1
  echo "$label exit=$? $(date -u +%T)" >> $R/results.txt
}
for c in c9e37145 5018ff4c; do
  D=$S/t-$c/packages/envoy
  cp $S/tester_c9e3_attack_test.go $D/cmd/listener/
  cp $S/tester_c9e3_session_attack_test.go $S/tester_damaged_key_attack_test.go $D/internal/session/
done
for c in c9e37145 5018ff4c; do
  D=$S/t-$c/packages/envoy
  run session-$c $D ./internal/session "$SRE"
  run listener-$c $D ./cmd/listener "$LRE"
done
D=$S/t-main-a1e28d8b/packages/envoy
cp $S/main-only/tester_damaged_key_attack_main_test.go $S/main-only/tester_departure2_main_test.go $D/internal/session/
run session-main $D ./internal/session '^(TestTesterObserveAnInterestWriteOverADamagedKeyedRecord|TestTesterObserveAnInterestChangeWithNoRowOverAnEmptyRecordBeforeAHeldRegistration)$'
rm -f $D/internal/session/tester_damaged_key_attack_main_test.go $D/internal/session/tester_departure2_main_test.go
echo "ended $(date -u +%T)" >> $R/results.txt
