module deliveryPromise {
  import promise.* from "./delivery_promise"

  action init = nondet p = Set("window", "takeover", "move", "authority", "absence").oneOf() initProfile(p)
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
  observation contextRetiredGapSeen = settledWith("context_retired")
  observation repositoryWithheldGapSeen = settledWith("repository_withheld")
  observation quietFollowAfterTakeoverSeen = settled and fanout.owner.term == 2 and
    items.indices().exists(a => items[a].term == 2 and items[a].kind == "copy" and
      src(items[a].src).topic == "B" and fate.keys().contains(("s1", items[a].src)))
  observation mergedViewSeen = settled and activated("N") and client("O").st == "stopped" and
    items.indices().exists(a =>
      items[a].ctx == "O" and items[a].kind == "copy" and a + 1 > client("O").mseq and
      fate.keys().contains(("s1", items[a].src)) and fate.get(("s1", items[a].src)) == "delivered" and
      items.indices().forall(b => not(items[b].ctx == "N" and items[b].src == items[a].src)))

  run fullWindowTest = initProfile("window")
    .then(publish(msg("A"))).then(publish(msg("A"))).then(stall("R"))
    .then(copyStep(1)).then(commitStep(1)).then(copyStep(1)).then(commitStep(1))
    .then(readNext("O")).then(readNext("O")).then(readNext("O"))
    .expect(quiescentFor("s1") and promiseFor("s1") and not(quiescentFor("s2")) and windowNoLoss)

  run widenedMoveTest = initProfile("move")
    .then(registerN).then(publish(msg("B"))).then(publish(msg("A")))
    .then(copyStep(1)).then(commitStep(1)).then(copyStep(1)).then(commitStep(1))
    .then(copyStep(1)).then(commitStep(1))
    .then(handleLive("O")).then(startN)
    .then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .expect(settled and promiseFor("s1") and fate.get(("s1", 2)) == "delivered")

  run activationTest = initProfile("move")
    .then(publish(msg("A"))).then(registerN).then(startN).then(readNext("N"))
    .then(copyStep(1)).then(commitStep(1)).then(copyStep(1)).then(commitStep(1))
    .then(handleLive("N")).then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .expect(settled and promiseFor("s1") and fate.get(("s1", 1)) == "delivered")

  run restoredFloorTest = initProfile("restore")
    .then(publish(msg("D"))).then(restore(0, 2))
    .then(rebuildStep(1)).then(rebuildStep(1)).then(rebuildStep(1))
    .then(registerN).then(copyStep(1)).then(commitStep(1)).then(copyStep(1)).then(commitStep(1))
    .then(startN)
    .then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .expect(settled and promiseFor("s1") and fate.get(("s1", 3)) == "store_loss" and copiesOnce)

  run restoredFrameWaitsTest = initProfile("restore")
    .then(publish(msg("D"))).then(restore(0, 2))
    .then(handleLive("O"))
    .expect(client("O").reading and client("O").live == [1] and client("O").rseq == 2)
    .then(rebuildStep(1)).then(rebuildStep(1)).then(rebuildStep(1)).then(copyStep(1)).then(commitStep(1))
    .then(readNext("O")).then(readNext("O")).then(readNext("O")).then(readNext("O")).then(readNext("O"))
    .then(readNext("O")).then(readNext("O"))
    .expect(settled and promiseFor("s1") and fate.get(("s1", 3)) == "store_loss" and copiesOnce)

  run rebuiltCopyTest = initProfile("restore")
    .then(publish(msg("D"))).then(copyStep(1)).then(commitStep(1)).then(restore(2, 3))
    .then(rebuildStep(1)).then(rebuildStep(1)).then(rebuildStep(1))
    .then(readNext("O")).then(readNext("O")).then(readNext("O")).then(readNext("O"))
    .then(readNext("O")).then(readNext("O")).then(readNext("O")).then(readNext("O"))
    .expect(settled and promiseFor("s1") and fate.get(("s1", 3)) == "delivered" and copiesOnce)

  run keptMarkerActivationTest = initProfile("restore")
    .then(registerN).then(copyStep(1)).then(commitStep(1)).then(startN)
    .then(publish(msg("D"))).then(copyStep(1)).then(commitStep(1))
    .then(restore(4, 3)).then(rebuildStep(1)).then(rebuildStep(1))
    .then(readNext("N"))
    .expect(client("N").restoredThrough == 4 and itemAt(3).ctx == "N" and itemAt(3).kind == "register" and
      actPoint("N") == 9 and itemAt(9).ctx == "N" and itemAt(9).kind == "register" and itemAt(9).src == 3 and
      itemAt(10).kind == "rebuild_complete")
    .then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .expect(client("N").rseq == 3 and client("N").mseq == 0 and not(activated("N")))
    .then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .expect(settled and promiseFor("s1") and fate.get(("s1", 4)) == "delivered" and activated("N") and copiesOnce)

  run markerAboveRestoreActivationTest = initProfile("restore")
    .then(registerN).then(publish(msg("B"))).then(restore(2, 3)).then(rebuildStep(1)).then(rebuildStep(1))
    .then(copyStep(1)).then(commitStep(1)).then(copyStep(1)).then(commitStep(1)).then(startN)
    .expect(client("N").sid == 1 and itemAt(3).ctx == "O" and itemAt(3).kind == "stream_replaced" and itemAt(3).cover == Set() and
      itemAt(7).ctx == "N" and itemAt(7).kind == "stream_replaced" and itemAt(7).cover == Set(4))
    .then(readNext("N"))
    .expect(client("N").restoredThrough == 2 and client("N").streamGaps == 1 and fate.get(("s1", 4)) == "store_loss" and
      actPoint("N") == 6 and itemAt(4).ctx == "O" and itemAt(4).kind == "register" and itemAt(6).kind == "register")
    .then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .expect(client("N").rseq == 3 and not(activated("N")))
    .then(readNext("N"))
    .expect(client("N").rseq == 6 and client("N").mseq == 6 and activated("N"))
    .then(readNext("N")).then(readNext("N"))
    .expect(settled and promiseFor("s1") and copiesOnce)

  run registeredAgainAboveBoundaryTest = initProfile("restoreStreamsAgain")
    .then(registerN).then(copyStep(1)).then(commitStep(1)).then(restore(3, 3))
    .then(publish(msg("A"))).then(registerN)
    .expect(fanout.rebuildTo == 4 and src(3).topics == Set("B") and src(5).topics == Set("A", "B") and client("N").reg == 5)
    .then(rebuildStep(1)).then(rebuildStep(1))
    .then(copyStep(1)).then(commitStep(1)).then(copyStep(1)).then(commitStep(1))
    .then(startN)
    .then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .expect(fate.keys().contains(("s1", 4)) and fate.get(("s1", 4)) == "delivered" and not(activated("N")))
    .then(readNext("N")).then(readNext("N"))
    .expect(settled and promiseFor("s1") and activated("N") and actPoint("N") == 12 and
      itemAt(6).ctx == "N" and itemAt(6).kind == "register" and itemAt(6).src == 3 and
      itemAt(9).ctx == "N" and itemAt(9).kind == "register" and itemAt(9).src == 3 and
      itemAt(10).ctx == "N" and itemAt(10).kind == "rebuild_complete" and
      itemAt(11).ctx == "O" and itemAt(11).src == 4 and itemAt(12).ctx == "N" and itemAt(12).kind == "register" and
      itemAt(12).src == 5 and markerBeforeCompletion and sourceOrder and copiesOnce)

  run notificationsRestoreTest = initProfile("notificationsRestore")
    .then(registerN).then(copyStep(1)).then(commitStep(1)).then(publish(msg("D")))
    .then(restoreNotifications(3, false))
    .expect(mailbox.sid == 1 and fanout.rebuildAt == 3 and fanout.rebuildTo == 4 and
      itemAt(5).ctx == "N" and itemAt(5).kind == "stream_replaced" and itemAt(5).cover == Set(4))
    .then(rebuildStep(1)).then(rebuildStep(1)).then(copyStep(1)).then(commitStep(1))
    .then(startN).then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .expect(client("N").rseq == 0 and client("N").floor == 5 and actPoint("N") == 8)
    .then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .then(readNext("N"))
    .expect(settled and promiseFor("s1") and fate.get(("s1", 4)) == "store_loss" and activated("N") and
      client("N").streamGaps == 0 and sourceOrder and copiesOnce)

  run activatedContextStartsAgainTest = initProfile("notificationsRestore")
    .then(registerN).then(copyStep(1)).then(commitStep(1)).then(startN).then(readNext("N")).then(readNext("N"))
    .expect(activated("N") and actPoint("N") == 3 and not(client("N").reading))
    .then(publish(msg("D"))).then(copyStep(1)).then(commitStep(1)).then(handleLive("N"))
    .then(restoreNotifications(4, false)).then(rebuildStep(1)).then(rebuildStep(1))
    .expect(itemAt(10).ctx == "N" and itemAt(10).kind == "register" and itemAt(10).src == 3 and
      itemAt(11).ctx == "N" and itemAt(11).kind == "rebuild_complete" and markerBeforeCompletion and copiesOnce)
    .then(readNext("N")).then(readNext("N"))
    .expect(client("N").rseq == 0 and client("N").floor == 7 and client("N").reg == 3 and not(activated("N")) and
      actPoint("N") == 10)
    .then(readNext("N"))
    .expect(client("N").rseq == 3 and client("N").mseq == 7 and mailboxSeqKept)
    .then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .expect(settled and promiseFor("s1") and activated("N") and actPoint("N") == 10 and client("N").rseq == 11 and copiesOnce)

  run notificationsOnlyPathTest = initProfile("notificationsRestore")
    .then(registerN).then(publish(msg("B"))).then(restoreNotifications(3, false))
    .then(rebuildStep(1)).then(rebuildStep(1))
    .then(copyStep(1)).then(commitStep(1)).then(copyStep(1)).then(commitStep(1))
    .then(startN)
    .then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .expect(settled and promiseFor("s1") and fate.get(("s1", 4)) == "store_loss" and mailbox.sid == 1 and
      client("N").streamGaps == 0 and itemAt(3).ctx == "O" and itemAt(3).kind == "stream_replaced" and
      itemAt(3).cover == Set() and itemAt(6).ctx == "N" and itemAt(6).kind == "register" and
      itemAt(7).ctx == "N" and itemAt(7).kind == "stream_replaced" and itemAt(7).cover == Set(4) and copiesOnce)

  run relandedRegistrationTest = initProfile("notificationsRestore")
    .then(registerN).then(publish(msg("B"))).then(restoreNotifications(2, false))
    .expect(src(3).lost and src(4).lost and src(5).kind == "register" and src(5).rev == 3 and not(src(5).lost))
    .then(rebuildStep(1)).then(rebuildStep(1))
    .then(copyStep(1)).then(commitStep(1)).then(copyStep(1)).then(commitStep(1)).then(copyStep(1)).then(commitStep(1))
    .expect(itemAt(6).ctx == "N" and itemAt(6).kind == "register" and itemAt(6).src == 5 and
      itemAt(7).ctx == "N" and itemAt(7).kind == "stream_replaced" and itemAt(7).cover == Set(4))
    .then(startN)
    .then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .expect(settled and promiseFor("s1") and fate.get(("s1", 4)) == "store_loss" and client("N").reg == 5 and activated("N") and
      copiesOnce)

  run replacedRegistrationTest = initProfile("notificationsRestore")
    .then(registerN).then(publish(msg("B"))).then(restoreNotifications(2, true))
    .expect(src(3).lost and src(4).lost and src(5).kind == "register" and src(5).rev == 5 and
      not(src(5).lost) and stream.length() == 5 and affectedBy("N", 4) and fanout.contextRecordsThrough == 4)
    .then(rebuildStep(1)).then(rebuildStep(1))
    .then(copyStep(1)).then(commitStep(1)).then(copyStep(1)).then(commitStep(1)).then(copyStep(1)).then(commitStep(1))
    .expect(itemAt(6).ctx == "N" and itemAt(6).kind == "register" and itemAt(6).src == 5 and
      itemAt(7).ctx == "N" and itemAt(7).kind == "stream_replaced" and itemAt(7).cover == Set(4))
    .then(startN)
    .then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .expect(settled and promiseFor("s1") and fate.get(("s1", 4)) == "store_loss" and client("N").reg == 5 and copiesOnce)

  run retainedOwnWatermarkAfterNotificationsRestoreTest = initProfile("notificationsRestoreTopicRegisteredTickSpent")
    .then(registerN).then(publish(msg("B")))
    .then(copyStep(1)).then(commitStep(1)).then(copyStep(1))
    .then(tick).then(expire(4))
    .then(heartbeat("O")).then(readNext("O"))
    .expect(client("O").accAt == 1 and client("N").accAt == 0 and
      itemAt(4).ctx == "N" and itemAt(4).src == 4 and itemAt(4).expired and
      not(fate.keys().contains(("s1", 4))))
    .then(restoreNotifications(0, true))
    .expect(client("N").reg == 5 and client("N").regAt == 1 and client("N").accAt == 0 and src(3).lost)
    .then(handleLive("O"))
    .expect(firstWatermark("N", 5) == 0)
    .then(startN)
    .expect(client("N").gapFlag and client("N").mseq < 4 and not(fate.keys().contains(("s1", 4))))
    .then(readNext("N"))
    .expect(client("N").mseq < 4 and not(fate.keys().contains(("s1", 4))))
    .then(readNext("N"))
    .expect(client("N").mseq == 6 and client("N").rseq == 6 and
      fate.get(("s1", 4)) == "retention" and windowNoLoss)

  run retainedOwnPositionWithoutEarlierRecordTest = initProfile("notificationsRestore")
    .then(tick).then(registerN).then(heartbeat("O")).then(readNext("O"))
    .then(restoreNotifications(2, false)).then(startN)
    .expect(client("N").accAt == 0)

  run fanoutRestoreTest = initProfile("restore")
    .then(registerN).then(copyStep(1)).then(commitStep(1))
    .then(restoreFanout(1)).then(rebuildStep(1)).then(rebuildStep(1)).then(rebuildStep(1))
    .then(publish(msg("D"))).then(copyStep(1)).then(commitStep(1))
    .then(startN).then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .expect(settled and promiseFor("s1") and fate.get(("s1", 4)) == "delivered" and sourceOrder and activated("N") and
      items.indices().forall(b => isRepeat(b) implies endMarker(b)) and copiesOnce)

  run restartRestoreTest = initProfile("restartRestore")
    .then(publish(msg("D"))).then(copyStep(1)).then(restartOwner).then(restore(2, 3))
    .expect(proc(2).role == "stopped" and items.length() == 2)
    .then(restartOwner)
    .expect(fanout.owner.term == 3 and fanout.rebuildAt == 2 and fanout.rebuildTo == 3)
    .then(rebuildStep(3)).then(rebuildStep(3)).then(copyStep(3)).then(commitStep(3))
    .then(readNext("O")).then(readNext("O")).then(readNext("O")).then(readNext("O"))
    .then(readNext("O")).then(readNext("O")).then(readNext("O")).then(readNext("O"))
    .expect(settled and promiseFor("s1") and fate.get(("s1", 3)) == "delivered" and sourceOrder and copiesOnce)

  run restartFanoutRestoreTest = initProfile("restartFanoutRestore")
    .then(registerN).then(copyStep(1)).then(restartOwner).then(restoreFanout(1))
    .expect(proc(2).role == "stopped" and fanout.owner == START_OWNER and fanout.cp.seq == 1)
    .then(restartOwner)
    .expect(fanout.owner.term == 3 and proc(3).cur == 2 and fanout.rebuildAt == 3 and fanout.rebuildTo == 2)
    .then(rebuildStep(3)).then(copyStep(3)).then(commitStep(3)).then(copyStep(3)).then(commitStep(3))
    .then(publish(msg("D"))).then(copyStep(3)).then(commitStep(3))
    .then(startN).then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .expect(settled and promiseFor("s1") and fate.get(("s1", 4)) == "delivered" and sourceOrder and
      not(items.indices().exists(b => isRepeat(b))) and copiesOnce)

  run restoredCopyFenceTest = initProfile("restartRestore")
    .then(registerN).then(publish(msg("D"))).then(copyStep(1)).then(restartOwner)
    .expect(fanout.owner == { term: 2, phase: "active", rev: 3 } and proc(1).role == "retired" and
      proc(2).role == "active" and proc(2).cur == 3 and copyFence == { term: 2, at: 4 } and
      mboxFence == { term: 2, at: 3 } and formerOwnerRefused)
    .then(copyStep(2)).then(startN).then(restore(3, 3))
    .expect(proc(2).role == "stopped" and items.length() == 3 and mboxFence == { term: 2, at: 3 } and
      copyFence == { term: 1, at: 0 } and fanout.barredFrom == 3 and fencedOut and rolledBackOwnerStoresNothing)
    .then(restartOwner)
    .expect(fanout.owner.term == 3 and proc(3).role == "active" and copyFence == { term: 3, at: 4 } and
      mboxFence == { term: 3, at: 3 } and itemAt(4).ctx == "O" and itemAt(4).kind == "stream_replaced" and
      itemAt(4).cover == Set(4) and formerOwnerRefused and rolledBackOwnerStoresNothing)
    .then(rebuildStep(3)).then(copyStep(3)).then(commitStep(3)).then(copyStep(3)).then(commitStep(3))
    .expect(itemAt(7).ctx == "N" and itemAt(7).kind == "register" and itemAt(7).src == 3 and
      itemAt(8).ctx == "N" and itemAt(8).kind == "stream_replaced" and itemAt(8).cover == Set(4) and copiesOnce)
    .then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .expect(settled and promiseFor("s1") and fate.get(("s1", 4)) == "store_loss" and actPoint("N") == 7 and activated("N") and
      formerOwnerRefused and rolledBackOwnerStoresNothing and copiesOnce)

  run restoredOwnerKeyTest = initProfile("restartFanoutRestore")
    .then(registerN).then(publish(msg("D"))).then(copyStep(1)).then(commitStep(1)).then(copyStep(1))
    .expect(fanout.cp == { seq: 3, applied: Set(3), term: 1, rev: 2 } and fanout.cp.rev > fanout.owner.rev and
      proc(1).orev == fanout.owner.rev)
    .then(restartOwner)
    .expect(fanout.owner == { term: 2, phase: "active", rev: 3 } and proc(2).orev == fanout.owner.rev and
      not(fanout.cp.rev > fanout.owner.rev))
    .then(copyStep(2)).then(commitStep(2))
    .expect(fanout.cp == { seq: 4, applied: Set(3), term: 2, rev: 4 } and fanout.cp.rev > fanout.owner.rev and
      ownerAt(fanout.cpRevs.get(3)) == START_OWNER and ownerAt(fanout.cpRevs.get(4)) == fanout.owner and
      fanout.activation.rev > fanout.cpRevs.get(1) and not(fanout.activation.rev > fanout.cpRevs.get(4)))
    .then(restoreFanout(1))
    .expect(proc(2).role == "stopped" and fanout.owner == START_OWNER and proc(2).orev != fanout.owner.rev and
      fanout.cp == { seq: 1, applied: Set(), term: 1, rev: 2 } and fanout.cp.rev > fanout.owner.rev and
      fanout.cp.term == fanout.owner.term and items.length() == 5 and fencedOut and
      fanout.barredFrom == 5 and rolledBackOwnerStoresNothing)
    .then(restartOwner)
    .expect(fanout.owner == { term: 3, phase: "active", rev: 5 } and proc(3).orev == fanout.owner.rev and
      not(fanout.cp.rev > fanout.owner.rev) and proc(3).cur == 2 and
      copyFence.term == 3 and mboxFence.term == 3 and formerOwnerRefused and rolledBackOwnerStoresNothing)
    .then(rebuildStep(3)).then(copyStep(3)).then(commitStep(3)).then(copyStep(3)).then(commitStep(3))
    .then(copyStep(3)).then(commitStep(3))
    .then(startN).then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .expect(settled and promiseFor("s1") and fate.get(("s1", 4)) == "delivered" and sourceOrder and
      not(items.indices().exists(b => isRepeat(b))) and formerOwnerRefused and rolledBackOwnerStoresNothing and copiesOnce)

  run expiredCopyStoredAgainTest = initProfile("restartFanoutRestore")
    .then(registerN).then(tick).then(copyStep(1)).then(restartOwner).then(copyStep(2)).then(startN)
    .then(commitStep(2)).then(readNext("N")).then(restoreFanout(0)).then(restartOwner).then(readNext("N"))
    .then(expire(1)).then(publish(msg("D"))).then(rebuildStep(3))
    .expect(fanout.owner.term == 3 and proc(3).cur == 1 and itemAt(1).expired and items.length() == 5 and
      itemAt(4).ctx == "O" and itemAt(4).kind == "register" and itemAt(4).src == 0)
    .then(copyStep(3))
    .expect(items.length() == 6 and itemAt(6).ctx == "O" and itemAt(6).kind == "copy" and itemAt(6).src == 1 and
      not(itemAt(6).expired) and isRepeat(5) and copiesOnce)
    .then(commitStep(3)).then(copyStep(3)).then(commitStep(3)).then(copyStep(3)).then(commitStep(3))
    .expect(items.length() == 6)
    .then(copyStep(3)).then(commitStep(3)).then(handleLive("N"))
    .expect(settled and promiseFor("s1") and fate.get(("s1", 4)) == "delivered" and copiesOnce and deliveredOrGap and
      sourceOrder)

  run forcedRestartTest = initProfile("restartRestore")
    .then(registerN).then(startN).then(copyStep(1)).then(restartOwner).then(copyStep(2)).then(restore(2, 3))
    .expect(proc(2).role == "stopped" and items.length() == 2 and
      mboxFence == { term: 1, at: 0 } and proc(2).fence == 3 and formerOwnerRefused)
    .then(restartOwner)
    .expect(proc(3).cur == 3 and fanout.rebuildAt == 2 and fanout.rebuildTo == 3 and
      itemAt(3).ctx == "O" and itemAt(3).kind == "stream_replaced")
    .then(rebuildStep(3)).then(rebuildStep(3)).then(copyStep(3)).then(commitStep(3))
    .then(publish(msg("D"))).then(copyStep(3)).then(commitStep(3))
    .expect(itemAt(6).ctx == "N" and itemAt(6).kind == "register" and
      itemAt(7).ctx == "N" and itemAt(7).kind == "stream_replaced" and
      itemAt(9).ctx == "N" and itemAt(9).kind == "copy" and itemAt(9).src == 4)
    .then(readNext("N"))
    .expect(client("N").sid == mailbox.sid and client("N").restoredThrough == 2 and
      client("N").rseq == 0 and client("N").mseq == 0 and client("N").srcSeq == 0 and
      client("N").accAt == -1 and client("N").streamGaps == 1 and actPoint("N") == 6)
    .then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .expect(client("N").rseq == 6 and activated("N"))
    .then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .expect(settled and promiseFor("s1") and fate.get(("s1", 4)) == "delivered" and sourceOrder and formerOwnerRefused and
      copiesOnce)

  run keptFenceTest = initProfile("restartRestore")
    .then(publish(msg("D"))).then(copyStep(1)).then(restartOwner).then(restore(3, 3))
    .expect(proc(2).role == "active" and mboxFence == { term: 2, at: 3 } and holdsMboxFence(2) and
      copyFence == { term: 2, at: 3 } and formerOwnerRefused and copiesOnce)

  run quietFollowTest = initProfile("takeover")
    .then(publish(follow("O", "B"))).then(copyStep(1)).then(commitStep(1))
    .then(takeover).then(installCopyFence(2)).then(installMailboxFence(2)).then(activate(2))
    .then(publish(msg("B"))).then(copyStep(2)).then(commitStep(2)).then(handleLive("O"))
    .then(copyStep(1)).then(commitStep(1))
    .expect(settled and promiseFor("s1") and proc(1).role == "stopped" and quietFollowApplies and formerOwnerRefused)

  run withheldTest = initProfile("authority")
    .then(writerPass(1, false)).then(publish(msg("G")))
    .then(copyStep(1)).then(commitStep(1)).then(copyStep(1)).then(commitStep(1))
    .then(handleLive("R"))
    .expect(settled and promiseFor("s2") and fate.get(("s2", 2)) == "repository_withheld")

  run absenceTest = initProfile("absence")
    .then(publish(msg("A"))).then(copyStep(1)).then(commitStep(1))
    .then(goOff("O")).then(tick).then(expire(1)).then(absenceRetire(1, "O", 0))
    .then(publish(msg("A"))).then(copyStep(1)).then(commitStep(1)).then(copyStep(1)).then(commitStep(1))
    .then(connect("O")).then(readNext("O")).then(copyStep(1)).then(commitStep(1))
    .then(handleLive("O")).then(readNext("O")).then(readNext("O"))
    .expect(settled and promiseFor("s1") and fate.get(("s1", 1)) == "retention" and fate.get(("s1", 3)) == "context_retired")

  run scopeWatermarkTest = initProfile("move")
    .then(publish(msg("A"))).then(copyStep(1)).then(commitStep(1)).then(tick).then(expire(1))
    .then(registerN).then(copyStep(1)).then(commitStep(1)).then(startN)
    .then(readNext("N")).then(readNext("N"))
    .expect(settled and promiseFor("s1") and fate.get(("s1", 1)) == "retention")

  run restoredWatermarkTest = initProfile("restore")
    .then(publish(msg("D"))).then(copyStep(1)).then(commitStep(1)).then(tick).then(expire(3))
    .then(restore(3, 2)).then(rebuildStep(1)).then(rebuildStep(1))
    .then(readNext("O")).then(readNext("O")).then(readNext("O")).then(readNext("O")).then(readNext("O"))
    .then(readNext("O")).then(readNext("O"))
    .expect(settled and promiseFor("s1") and fate.get(("s1", 3)) == "retention" and copiesOnce)

  run mergedReadKeepsSelectedMailboxesTest = initProfile("restartFanoutRestore")
    .then(registerN).then(copyStep(1)).then(restartOwner).then(restoreFanout(1)).then(restartOwner)
    .then(rebuildStep(3)).then(startN).then(readNext("N")).then(readNext("N"))
    .expect(activated("N") and not(client("N").reading) and client("N").rseq == 5 and
      itemAt(3).ctx == "N" and itemAt(3).kind == "register" and itemAt(5).ctx == "O")

  run retainedExcludedTailTest = initProfile("restore")
    .then(restore(2, 2)).then(rebuildStep(1)).then(rebuildStep(1))
    .then(registerN).then(startN).then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .expect(not(client("N").reading) and client("N").rseq == 5 and
      itemAt(5).ctx == "O" and itemAt(5).kind == "rebuild_complete" and not(activated("N")))

  run restoredWatermarksVoidTest = initProfile("restartRestore")
    .then(registerN).then(startN).then(copyStep(1)).then(restartOwner).then(copyStep(2)).then(restore(2, 3))
    .then(restartOwner).then(readNext("N"))
    .expect(client("N").sid == 2 and client("N").accAt == -1 and client("N").regAt == -1)

  run excludedTailStartsReadTest = initProfile("restore")
    .then(registerN).then(startN).then(readNext("N"))
    .then(restoreFanout(1)).then(rebuildStep(1)).then(rebuildStep(1))
    .expect(not(client("N").reading) and heartbeatEnabled("N"))
    .then(heartbeat("N")).then(readNext("N"))
    .expect(not(client("N").reading) and client("N").rseq == 4)

  run firstWatermarkUsesCurrentEarlierPositionTest = initProfile("notificationsRestore")
    .then(tick).then(registerN).then(heartbeat("O")).then(readNext("O"))
    .then(startN).then(copyStep(1)).then(commitStep(1)).then(readNext("N")).then(readNext("N"))
    .expect(client("O").accAt == 1 and client("N").accAt == 1 and activated("N"))
    .then(restoreNotifications(3, false)).then(rebuildStep(1)).then(rebuildStep(1))
    .then(readNext("N")).then(readNext("N"))
    .expect(client("N").rseq == 0 and client("N").accAt == 1 and not(client("N").gapFlag))

  run firstWatermarkKeepsOriginalCaptureTest = initProfile("notificationsRestore")
    .then(registerN).then(tick).then(heartbeat("O")).then(readNext("O"))
    .expect(client("O").accAt == 1 and client("N").regAt == 0 and firstWatermark("N", 3) == 0)

  run firstWatermarkRejectsEarlierIdentityTest = initProfile("restore")
    .then(restore(0, 2)).then(registerN)
    .expect(client("N").sid == 2 and client("N").regAt == 0 and client("O").sid == 1 and
      client("N").accAt == -1 and firstWatermark("N", 3) == -1)

  run firstRegistrationNeedsNoOwnPositionTest = initProfile("notificationsRestore")
    .then(tick).then(heartbeat("O")).then(readNext("O")).then(registerN)
    .expect(client("N").regAt == 1 and client("N").accAt == 1 and firstWatermark("N", 3) == 1)

  run preactivationOwnCopyAdvancesFloorTest = initProfile("restore")
    .then(registerN).then(copyStep(1)).then(commitStep(1)).then(startN)
    .then(publish(msg("D"))).then(copyStep(1)).then(commitStep(1))
    .then(restore(5, 3)).then(rebuildStep(1)).then(rebuildStep(1))
    .then(readNext("N"))
    .expect(client("N").restoredThrough == 5 and itemAt(3).ctx == "N" and itemAt(3).kind == "register" and
      itemAt(5).ctx == "N" and itemAt(5).kind == "copy" and actPoint("N") == 10 and
      itemAt(10).ctx == "N" and itemAt(10).kind == "register" and itemAt(11).ctx == "N" and itemAt(11).kind == "rebuild_complete")
    .then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .expect(client("N").rseq == 3 and client("N").mseq == 0 and not(activated("N")))
    .then(readNext("N"))
    .expect(client("N").rseq == 4 and client("N").mseq == 0 and not(activated("N")))
    .then(readNext("N"))
    .expect(client("N").rseq == 5 and client("N").mseq == 5 and client("N").srcSeq == 4 and not(activated("N")))
    .then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .expect(client("N").rseq == 10 and client("N").mseq == 10 and activated("N"))
    .then(readNext("N"))
    .expect(client("N").rseq == 11 and client("N").mseq == 11 and activated("N"))

  run publicationUnspentRestoreThenPublishTest = initProfile("restoreStreamsAgainTickUnspentK0PublishUnspent")
    .then(registerN).expect(restoreAllowed("streams"))
    .then(restore(0, 3)).then(publish(msg("A"))).then(registerN).then(tick)
    .expect(mailbox.sid == 2 and mailbox.restoredThrough == 0 and stream.length() == 5 and
      src(4).topic == "A" and src(5).topics == Set("A", "B") and client("N").reg == 5 and
      not(allowed("restore")) and not(allowed("publish")) and not(allowed("registerAgain")) and now == 1)

  run publicationSpentRestoreAfterPublishTest = initProfile("restoreStreamsAgainTickUnspentK0PublishSpent")
    .then(registerN).then(publish(msg("A"))).expect(restoreAllowed("streams"))
    .then(restore(0, 4)).then(registerN).then(tick)
    .expect(mailbox.sid == 2 and mailbox.restoredThrough == 0 and stream.length() == 5 and
      src(4).topic == "A" and src(5).topics == Set("A", "B") and client("N").reg == 5 and
      not(allowed("restore")) and not(allowed("publish")) and not(allowed("registerAgain")) and now == 1)

  run publicationUnspentRejectsPublishedRestoreTest = initProfile("restoreStreamsAgainTickUnspentK0PublishUnspent")
    .then(registerN).then(publish(msg("A")))
    .expect(not(restoreAllowed("streams")) and allowed("restore") and allowed("tick") and keepAllowed(0))

  run publicationSpentRejectsUnpublishedRestoreTest = initProfile("restoreStreamsAgainTickUnspentK0PublishSpent")
    .then(registerN)
    .expect(not(restoreAllowed("streams")) and allowed("restore") and allowed("tick") and keepAllowed(0))

  run publicationUnspentWithoutRestoreTest = initProfile("restoreStreamsAgainTickUnspentK0PublishUnspent")
    .then(registerN).then(publish(msg("A"))).then(tick)
    .expect(mailbox.sid == 1 and allowed("restore") and stream.length() == 4 and src(4).topic == "A" and now == 1)

  run publicationSpentWithoutRestoreTest = initProfile("restoreStreamsAgainTickUnspentK0PublishSpent")
    .then(registerN).then(publish(msg("A"))).then(tick)
    .expect(mailbox.sid == 1 and allowed("restore") and stream.length() == 4 and src(4).topic == "A" and now == 1)

  run publicationUnspentRestoreWithoutPublicationTest = initProfile("restoreStreamsAgainTickUnspentK0PublishUnspent")
    .then(registerN).then(restore(0, 3)).then(registerN).then(tick)
    .expect(mailbox.sid == 2 and stream.length() == 4 and client("N").reg == 4 and
      src(4).topics == Set("A", "B") and allowed("publish") and not(allowed("restore")) and now == 1)

  val keepsOnlyTwo: bool = keepAllowed(2) and not(keepAllowed(0)) and not(keepAllowed(1)) and not(keepAllowed(3))
  val restoredBothFirstCopies: bool = mailbox.sid == 2 and mailbox.restoredThrough == 2 and
    itemAt(1).kind == "copy" and itemAt(1).src == 1 and itemAt(2).kind == "copy" and itemAt(2).src == 2

  run keptTwoPublicationUnspentRestoreThenPublishTest = initProfile("restoreStreamsAgainTickUnspentK2PublishUnspent")
    .then(registerN).expect(restoreAllowed("streams") and keepsOnlyTwo)
    .then(restore(2, 3)).expect(restoredBothFirstCopies)
    .then(publish(msg("A"))).then(registerN).then(tick)
    .expect(restoredBothFirstCopies and stream.length() == 5 and src(4).topic == "A" and not(src(4).lost) and
      src(5).topics == Set("A", "B") and client("N").reg == 5 and
      not(allowed("restore")) and not(allowed("publish")) and not(allowed("registerAgain")) and now == 1)

  run keptTwoPublicationUnspentRestoreWithoutPublicationTest = initProfile("restoreStreamsAgainTickUnspentK2PublishUnspent")
    .then(registerN).then(restore(2, 3)).then(registerN).then(tick)
    .expect(restoredBothFirstCopies and stream.length() == 4 and client("N").reg == 4 and
      src(4).topics == Set("A", "B") and allowed("publish") and not(allowed("restore")) and now == 1)

  run keptTwoPublicationSpentRestoreKeepsPublicationTest = initProfile("restoreStreamsAgainTickUnspentK2PublishSpent")
    .then(registerN).then(publish(msg("A"))).expect(restoreAllowed("streams") and keepsOnlyTwo)
    .then(restore(2, 4)).then(registerN).then(tick)
    .expect(restoredBothFirstCopies and stream.length() == 5 and src(4).topic == "A" and not(src(4).lost) and
      src(5).topics == Set("A", "B") and client("N").reg == 5 and
      not(allowed("restore")) and not(allowed("publish")) and not(allowed("registerAgain")) and now == 1)

  run keptTwoPublicationSpentRestoreLosesPublicationTest = initProfile("restoreStreamsAgainTickUnspentK2PublishSpent")
    .then(registerN).then(publish(msg("A"))).then(restore(2, 3))
    .expect(restoredBothFirstCopies and stream.length() == 4 and src(4).topic == "A" and src(4).lost and
      allowed("registerAgain") and allowed("tick") and not(allowed("restore")) and not(allowed("publish")))

  run keptTwoPublicationBeforeRegistrationTest = initProfile("restoreStreamsAgainTickUnspentK2PublishSpent")
    .then(publish(msg("A"))).then(registerN).then(restore(2, 4))
    .expect(restoredBothFirstCopies and stream.length() == 4 and src(3).topic == "A" and not(src(3).lost) and
      src(4).kind == "register" and client("N").reg == 4 and not(allowed("restore")))

  run keptTwoPublicationUnspentRejectsPublishedRestoreTest = initProfile("restoreStreamsAgainTickUnspentK2PublishUnspent")
    .then(registerN).then(publish(msg("A")))
    .expect(not(restoreAllowed("streams")) and allowed("restore") and allowed("tick") and keepsOnlyTwo and
      items.length() == 2 and lastContextRecord == 3)

  run keptTwoPublicationSpentRejectsUnpublishedRestoreTest = initProfile("restoreStreamsAgainTickUnspentK2PublishSpent")
    .then(registerN)
    .expect(not(restoreAllowed("streams")) and allowed("restore") and allowed("tick") and keepsOnlyTwo and
      items.length() == 2 and lastContextRecord == 3)

  run keptTwoPublicationUnspentWithoutRestoreTest = initProfile("restoreStreamsAgainTickUnspentK2PublishUnspent")
    .then(registerN).then(publish(msg("A"))).then(tick)
    .expect(mailbox.sid == 1 and allowed("restore") and stream.length() == 4 and src(4).topic == "A" and now == 1)

  run keptTwoPublicationSpentWithoutRestoreTest = initProfile("restoreStreamsAgainTickUnspentK2PublishSpent")
    .then(registerN).then(publish(msg("A"))).then(tick)
    .expect(mailbox.sid == 1 and allowed("restore") and stream.length() == 4 and src(4).topic == "A" and now == 1)
}

