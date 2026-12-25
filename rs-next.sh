#!/bin/bash
LOCK=/legion/scratch/tmp/impl8633s.xL862g/build.lock
while pgrep -f "bash /legion/scratch/tmp/rs-compile.sh" > /dev/null; do sleep 5; done
cd /legion/scratch/tmp/ws-rs || exit 2
echo "### vet internal/fanout/router"
flock -o -w 3600 "$LOCK" go -C packages/envoy vet -tags natslive ./internal/fanout/router/ 2>&1 | tail -40
echo "exit ${PIPESTATUS[0]}"
echo "### size and vectors"
flock -o -w 3600 "$LOCK" go -C packages/envoy test -tags natslive -count=1 -timeout 300s -v -run '^(TestTheLargestFanoutCheckpointEncodesWithinItsStatedBytes|TestEveryFanoutWireTypeRoundTripsItsCommittedVector|TestAFanoutValuePastItsBoundOnlyByUnknownFieldsRoundTrips|TestAFanoutCheckpointRefusesOneHalfOfAPair)$' ./listenerwire/ 2>&1 | grep -E '^(=== RUN|--- |PASS|FAIL|ok|panic)|encodes to|want' | head -40
echo "exit ${PIPESTATUS[0]}"
cd packages/contracts || exit 2
echo "### bun install"
flock -o -w 3600 "$LOCK" bun install --frozen-lockfile 2>&1 | tail -5
echo "exit ${PIPESTATUS[0]}"
echo "### bun test"
timeout 600 bun test src/envoy-fanout.test.ts 2>&1 | tail -20
echo "exit ${PIPESTATUS[0]}"
echo "### done"
