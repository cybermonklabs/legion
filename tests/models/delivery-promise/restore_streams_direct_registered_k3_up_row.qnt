module restoreStreamsDirectRegisteredK3UpRow {
  import promise.* from "./delivery_promise"

  action init = initProfile("restoreStreamsDirectRegisteredK3Up")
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
  observation restoredNSettled = settled and mailbox.sid > 1 and client("N").sid == mailbox.sid and client("N").st == "up" and
    items.indices().exists(a => items[a].ctx == "N" and items[a].kind == "register" and
      items[a].src == client("N").reg and a + 1 <= mailbox.restoredThrough)
  temporal recoverySettles = fairDelivery implies eventually(always(settled))
}

module restoreStreamsDirectRegisteredK3UpTemporal {
  import promise.* from "./delivery_promise"

  action init = initProfile("restoreStreamsDirectRegisteredK3Up")
  action step = any { systemStep, stutter }

  temporal recoverySettles = fairDelivery implies eventually(always(settled))
}
