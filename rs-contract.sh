#!/bin/bash
LOCK=/legion/scratch/tmp/impl8633s.xL862g/build.lock
cd /legion/scratch/tmp/ws-rs || exit 2
echo "### listenerwire size and vectors"
flock -o -w 3600 "$LOCK" go -C packages/envoy test -tags natslive -count=1 -timeout 300s -v -run '^(TestTheLargestFanoutCheckpointEncodesWithinItsStatedBytes|TestTheLargestFanoutNonceEncodesWithinItsStatedBytes|TestTheLargestFanoutAuthorityStateEncodesWithinItsStatedBytes|TestEveryFanoutWireTypeRoundTripsItsCommittedVector|TestAFanoutCheckpointRefusesOneHalfOfAPair|TestAFanoutValuePastItsBoundOnlyByUnknownFieldsRoundTrips)$' ./listenerwire/ 2>&1 | grep -E '^(--- |ok|FAIL|PASS)|fanout_live_test.go|^\s+--- |panic' | head -60
echo "exit ${PIPESTATUS[0]}"
echo "### vet listenerwire"
flock -o -w 3600 "$LOCK" go -C packages/envoy vet -tags natslive ./listenerwire/ 2>&1 | tail -10
echo "exit ${PIPESTATUS[0]}"
echo "### done"
