module notificationsRestoreDirectRegisteredRecordsLostAfterPublishBeforeTickRow {
  import promise.* from "../delivery_promise"

  action init = initProfile("notificationsRestoreDirectRegisteredRecordsLostAfterPublishBeforeTick")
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
  observation storeLossGapSeen = settledWith("store_loss")
}
