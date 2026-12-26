module restoreStreamsDirectRegisteredK1RecordsKeptAfterPublishBeforeTickRow {
  import promise.* from "../delivery_promise"

  action init = initProfile("restoreStreamsDirectRegisteredK1RecordsKeptAfterPublishBeforeTick")
  action step = systemStep

  invariant deliveredOrGap = deliveredOrGapHolds
  invariant othersUndelayed = othersUndelayedHolds
  invariant windowNoLoss = windowNoLossHolds
  invariant quietFollowApplies = quietFollowAppliesHolds
  invariant formerOwnerRefused = formerOwnerRefusedHolds
  invariant ackAtCheckpoint = ackAtCheckpointHolds
  invariant ackedCovered = ackedCoveredHolds
  invariant sourceOrder = sourceOrderHolds
  invariant copiesOnce = copiesOnceHolds
  invariant rolledBackOwnerStoresNothing = rolledBackOwnerStoresNothingHolds
  invariant rebuildProgressStored = rebuildProgressStoredHolds
  invariant markerBeforeRebuildComplete = markerBeforeRebuildCompleteHolds
  observation deliveredSeen = settledWith("delivered")
  observation retentionGapSeen = settledWith("retention")
}
