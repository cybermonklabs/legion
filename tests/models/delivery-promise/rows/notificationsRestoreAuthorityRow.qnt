module notificationsRestoreAuthorityRow {
  import promise.* from "../delivery_promise"

  action init = initProfile("notificationsRestoreAuthority")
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
  invariant latePassDecidesNothing = latePassDecidesNothingHolds
  invariant controlLeadsByOnePass = controlLeadsByOnePassHolds
  invariant passChainsDecode = passChainsDecodeHolds
  invariant copyMatchesPass = copyMatchesPassHolds
  invariant witnessOnNewestPass = witnessOnNewestPassHolds
  invariant decidedOnlyByStoredPass = decidedOnlyByStoredPassHolds
  invariant noPassOfEarlierIdentityDecides = noPassOfEarlierIdentityDecidesHolds
  observation deliveredSeen = settledWith("delivered")
  observation repositoryWithheldGapSeen = settledWith("repository_withheld")
  observation storeLossGapSeen = settledWith("store_loss")
}
