module notificationsRestoreDirectRegisteredTickUnspentRow {
  import promise.* from "./delivery_promise"

  action init = initProfile("notificationsRestoreDirectRegisteredTickUnspent")
  action step = systemStep

  invariant deliveredOrGap = deliveredOrGapHolds
  invariant othersUndelayed = othersUndelayedHolds
  invariant windowNoLoss = windowNoLossHolds
  invariant quietFollowApplies = quietFollowAppliesHolds
  invariant formerOwnerRefused = formerOwnerRefusedHolds
  invariant ackAfterDurable = ackAfterDurableHolds
  invariant sourceOrder = sourceOrderHolds
  invariant copiesOnce = copiesOnceHolds
  invariant rolledBackOwnerStoresNothing = rolledBackOwnerStoresNothingHolds
  invariant markerBeforeCompletion = markerBeforeCompletionHolds
  invariant mailboxSeqKept = mailboxSeqKeptHolds
  observation deliveredSeen = settledWith("delivered")
  observation retentionGapSeen = settledWith("retention")
  observation storeLossGapSeen = settledWith("store_loss")
}
