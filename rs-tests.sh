#!/bin/bash
LOCK=/legion/scratch/tmp/impl8633s.xL862g/build.lock
while pgrep -f "bash /legion/scratch/tmp/rs-(compile|next).sh" > /dev/null; do sleep 5; done
cd /legion/scratch/tmp/ws-rs || exit 2
run() {
  local name=$1 pkg=$2 tests=$3
  echo "### $name"
  flock -o -w 3600 "$LOCK" go -C packages/envoy test -tags natslive -count=1 -timeout 900s -v -run "^(${tests})\$" "./$pkg/" 2>&1 \
    | grep -E '^(=== RUN|\s*--- (PASS|FAIL)|PASS$|FAIL|ok |panic)|_test\.go:[0-9]+:' | grep -v '^=== RUN' | head -80
  echo "exit ${PIPESTATUS[0]}"
}
run new-store internal/fanout/store 'TestALaggingOwnersRebuildRunsToTheStreamsTailBeforeRebuildComplete|TestARegistrationAboveTheCheckpointGetsItsMarkerBeforeRebuildComplete|TestAContextFirstRegisteredAfterARestoreGetsRebuildComplete|TestASecondRestoreBeforeTheBoundaryReplacesTheOpenRebuild|TestALaterRestoreReplacesAnOpenRebuildKeptPastItsBoundary'
run new-owner internal/fanout/store 'TestTheNextOwnerKeepsTheStoredBoundaryAndOwedMarkers|TestTheRestoreBoundaryWaitsForTheBucketsValuesToLandAndCopiesMeanwhile|TestAnActivationCommitsEachSecondWhileItsBoundaryWaits|TestALostRegistrationThatLandsAgainGetsItsMarkerBeforeRebuildComplete'
run changed-1 internal/fanout/store 'TestASourceStreamRestoreRebuildsFromTheMappedPosition|TestAnEnvoyFanoutRestoreRebuildsFromTheRestoredCheckpoint|TestALaneMessageDeliveredTwiceCarriesOneDigest|TestALiveOwnerRebuildsInPlaceThroughTheStreamsTailAfterARestore|TestARestartedOwnerRebuildsThroughTheStreamsTailBeforeRebuildComplete|TestANotificationsRestoreRebuildsTheNewSourcesBeforeRebuildComplete'
run changed-2 internal/fanout/store 'TestANewSourceIdentityReusesNoCheckpointAndMarksTheGap|TestALinkedRestoreRebuildsARetainedFamilySourceAboveTheCut|TestARestoredThroughBelowTheCutRoutesOnlyNewFamilySources|TestALiveNotificationsRestoreMapsTheCheckpointAndDoesNotAcknowledgeReusedSequences|TestACommitDuringARebuildInPlaceKeepsTheRestoreOwed|TestAForcedRestartRecopiesEveryEligibleSourceAboveTheCheckpoint|TestAScanOwnerDropsThePulledDeliveriesOfAReplacedNotificationsStream'
run existing internal/fanout/store 'TestAMailboxRestoreOlderThanTheCheckpointRebuildsEveryMissingCopyThenRebuildComplete|TestARebuiltCopyOfAnIdlessSourceKeepsItsDigestAndCopyIdAcrossARestore|TestAPausedFormerHolderStopsAtARestoreThatPutsItsMailboxFenceBack|TestALiveOwnerStopsAtARestoreThatTakesItsOwnerKeyBack|TestRetentionPastTheCheckpointPutsARetentionMarkerBeforeLaterCopies|TestRetentionIsDecidedByTheFirstSequenceAndNeverByANoMessageRead|TestAnOwnerRecoveredInPlaceRefreshesItsMailboxFenceUnderTheRestoredIdentity|TestARestoredMailboxStartsBelowItsDiscardedTip|TestARestoredIdentityMarksEveryContextWhoseHeadHoldsARecord|TestAnUnknownContextStoresOneContextUnknownMarkerInEachMailboxForEachLoss'
echo "### done"
