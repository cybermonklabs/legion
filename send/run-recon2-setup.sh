#!/bin/bash
# run-recon2-setup.sh: the reviewer's set 1 #2 and set 2 orders as attacks, at e443618b (with the private
# rig test) and on main 00940de7 (without it), to check their setups and controls before the reshaped
# head. Logs in send/rrecon2-setup/.
set -u
S=/legion/scratch/tmp/infra9352-tester/send; R=$S/rrecon2-setup; rm -rf $R; mkdir -p $R
export GOWORK=off CGO_ENABLED=1 GOFLAGS=-p=2 DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" BROKER_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN"
H=$S/t-e443618b/packages/envoy; M=$S/t-00940de7/packages/envoy
for d in $H $M; do cp $S/tester_e443_fence_attack_test.go $S/tester_e443_deep_attack_test.go $S/tester_e443_cross_attack_test.go $S/tester_reconcile_attack_test.go $S/tester_reconcile2_attack_test.go $d/cmd/listener/; done
cp $S/tester_reconcile_private_attack_test.go $H/cmd/listener/
RE='^(TestTesterAttackARegistrationsReconcileThatCannotJudgeTheRowAnswersTheRetryable503|TestTesterAttackADamagedHeadsSynthesizedWildcardShowsAReaderWithoutPRIVNoPrivateTopic|TestTesterAttackARegistrationThatReaddsTheTopicsKeepsThemOverAnOlderReconcile|TestTesterAttackAHeldRegistrationAfterAnEffectiveRemovalLandsNothingWhenItsReconcileFails|TestTesterAttackARemovalMovesTheTimeOfARecordInsideItsRetention|TestTesterAttackAReconcileWhoseRowReadIsOneWriteBehindKeepsALandedTopic|TestTesterAttackAReconcileWhoseRowReadIsOneWriteBehindLandsNoRemovedTopic|TestTesterAttackAnUnrelatedRemovalDoesNotCostAHeldRegistrationItsTopic)$'
run() {
  local label=$1 dir=$2
  echo "command: cd $dir && go test -race -count=1 -v -timeout 20m -run '$RE' ./cmd/listener" > $R/$label.log
  (cd $dir && flock /legion/scratch/tmp/infra9352.build.lock go test -race -count=1 -v -timeout 20m -run "$RE" ./cmd/listener) >> $R/$label.log 2>&1
  echo "$label exit=$? $(date -u +%T)" >> $R/results.txt
}
run setup-e443 $H
run setup-main $M
echo "ended $(date -u +%T)" >> $R/results.txt
