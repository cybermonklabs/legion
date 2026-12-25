#!/bin/bash
# run-recon-setup.sh: the reconcile-shape attacks at e443618b, to check their setups before the reshaped head. Logs in send/rrecon-setup/.
set -u
S=/legion/scratch/tmp/infra9352-tester/send; R=$S/rrecon-setup; rm -rf $R; mkdir -p $R
export GOWORK=off CGO_ENABLED=1 GOFLAGS=-p=2 DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" BROKER_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN"
H=$S/t-e443618b/packages/envoy
cp $S/tester_e443_fence_attack_test.go $S/tester_e443_deep_attack_test.go $S/tester_e443_cross_attack_test.go $S/tester_reconcile_attack_test.go $H/cmd/listener/
RE='^(TestTesterAttackAReconcileWhoseRowReadIsOneWriteBehindKeepsALandedTopic|TestTesterAttackAReconcileWhoseRowReadIsOneWriteBehindLandsNoRemovedTopic|TestTesterAttackAnUnrelatedRemovalDoesNotCostAHeldRegistrationItsTopic)$'
echo "command: cd $H && go test -race -count=1 -v -timeout 15m -run '$RE' ./cmd/listener" > $R/setup-e443.log
(cd $H && flock /legion/scratch/tmp/infra9352.build.lock go test -race -count=1 -v -timeout 15m -run "$RE" ./cmd/listener) >> $R/setup-e443.log 2>&1
echo "setup-e443 exit=$? $(date -u +%T)" >> $R/results.txt
