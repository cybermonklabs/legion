#!/bin/bash
LOCK=/legion/scratch/tmp/impl8633s.xL862g/build.lock
WS=/legion/scratch/tmp/ws-rs
cd "$WS/packages/contracts" || exit 2
echo "### gen:go"
flock -o -w 3600 "$LOCK" bun run gen:go 2>&1 | tail -3
echo "exit ${PIPESTATUS[0]}"
cd "$WS" || exit 2
for p in listenerwire internal/fanout/store internal/fanout/scan internal/fanout/router internal/fanout/fanouttest; do
  echo "### vet $p"
  flock -o -w 3600 "$LOCK" go -C packages/envoy vet -tags natslive "./$p/" 2>&1 | tail -20
  echo "exit ${PIPESTATUS[0]}"
done
echo "### gofmt"
gofmt -l packages/envoy/listenerwire/fanout.go packages/envoy/listenerwire/fanout_generated.go packages/envoy/listenerwire/fanout_live_test.go packages/envoy/internal/fanout/store/recovery.go packages/envoy/internal/fanout/store/restore_live_test.go packages/envoy/internal/fanout/store/rebuild_boundary_live_test.go packages/envoy/internal/fanout/scan/partition.go
echo "### size and vectors"
flock -o -w 3600 "$LOCK" go -C packages/envoy test -tags natslive -count=1 -timeout 300s -v -run '^(TestTheLargestFanoutCheckpointEncodesWithinItsStatedBytes|TestEveryFanoutWireTypeRoundTripsItsCommittedVector)$' ./listenerwire/ 2>&1 | grep -E '^(--- |ok|FAIL|PASS)|fanout_live_test.go' | head -30
echo "exit ${PIPESTATUS[0]}"
cd "$WS/packages/contracts" || exit 2
echo "### bun test"
timeout 600 bun test src/envoy-fanout.test.ts 2>&1 | tail -4
cd "$WS" || exit 2
echo "### store rows"
flock -o -w 3600 "$LOCK" go -C packages/envoy test -tags natslive -count=1 -timeout 900s -v -run '^(TestACommitDuringARebuildInPlaceKeepsTheRestoreOwed|TestTheNextOwnerKeepsTheStoredBoundaryAndOwedMarkers|TestASecondRestoreBeforeTheBoundaryReplacesTheOpenRebuild)$' ./internal/fanout/store/ 2>&1 | grep -E '^\s*(--- |ok|FAIL|PASS|panic)|_test.go:[0-9]+:' | head -40
echo "exit ${PIPESTATUS[0]}"
echo "### done"
