#!/bin/bash
set -u
if [ -s "$RT_INPUTS/change.diff" ]; then
	git apply --whitespace=nowarn "$RT_INPUTS/change.diff" || { echo "remote-go-test: the change does not apply at $(git rev-parse HEAD)"; exit 3; }
fi
echo "remote-go-test: applied $(git diff --stat | tail -1)"
cd packages/envoy && go test -tags natslive -count=1 -timeout 1500s -v -run \^\(TestEveryPartitionOfALostReplicaResumesWithinFifteenSeconds TestEveryPartitionResumesWithin120SecondsOfLosingAFenceStreamsLeader\|TestAFirstOwnerCrashedAroundItsOwnerKeysCreationIsTakenOver\|TestAStateBucketRestoredFromBeforeTheFirstAcquisitionIsAcquiredAboveEveryFence\|TestASlotFoundFreeAtTheNextReadIsTakenWhileAnEarlierTakeoverRuns\|TestLivenessRoundsKeepTheirCadenceWithoutOverlapOrBurst\|TestAnOwnerRequestsTheRetirementOfAContextAbsentPastTheLimit\)\$\|./internal/fanout/scan/ ./internal/fanout/router/ 
