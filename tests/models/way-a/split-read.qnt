


module wayAReadService {
  import wayA.* from "./way_a"
  import wayARuns.* from "./way_a"

  def rsCauses(g: RSGap): Set[(str, int)] = rsg.tells.get(g.gapId).causes
  def rsNumbers(g: RSGap): Set[int] = rsg.tells.get(g.gapId).numbers
  action rsTake(r: str, p: str, verb: str): bool = all {
    rs.pending.exists(x => x.program == p and x.verb == verb),
    nondet x = rs.pending.filter(y => y.program == p and y.verb == verb).oneOf()
    rsTakeOn(r, rs.replicas.get(r).connection, x),
  }
  action rsReceiptRequest(r: str, p: str, id: int, mailboxId: int, places: str -> RSPlace, handled: RSHandled,
      gaps: Set[RSGapAck], given: Set[RSGivenAck]): bool =
    rsReceiptPublish(p, id, mailboxId, log.id, places, handled, gaps, given).then(rsTake(r, p, "receipt"))
  action rsSettleRecord(r: str, p: str, verb: str, s: str): bool =
    if (rs.calls.get((r, p, verb)).todo.contains(s)) rsCommit(r, p, verb, s) else unchangedAll
  action rsSettle(r: str, p: str, verb: str): bool =
    rsRead(r, p, verb).then(rsSettleRecord(r, p, verb, "s1")).then(rsSettleRecord(r, p, verb, "s2"))
      .then(if (rs.calls.get((r, p, verb)).stage == "read") rsNoWrite(r, p, verb) else unchangedAll)

  def rsAwaited(p: str, verb: str, stage: str): Set[RSOutbound] = rs.outbox.filter(x =>
    x.program == p and x.verb == verb and x.stage == stage
      and x.answer.requestId == rs.programs.get(p).waits.get(verb))
  action rsReply(p: str, verb: str): bool =
    all { rsAwaited(p, verb, "made") != Set(), nondet x = rsAwaited(p, verb, "made").oneOf() rsSend(x) }
      .then(all { rsAwaited(p, verb, "sent") != Set(), nondet x = rsAwaited(p, verb, "sent").oneOf() rsDeliver(x) })
  action rsAnswer(r: str, p: str, verb: str): bool =
    rsSettle(r, p, verb).then(rsMake(r, p, verb)).then(rsReply(p, verb))
  action rsMail(r: str, p: str, id: int): bool =
    rsMailPublish(p, id, 0, Map(), 0).then(rsTake(r, p, "mail")).then(rsAnswer(r, p, "mail"))
  action rsReceipt(r: str, p: str, id: int, places: str -> RSPlace): bool =
    rsReceiptRequest(r, p, id, mbox.id, places, RSHANDLED, Set(), Set()).then(rsAnswer(r, p, "receipt"))

  action rsMailOn(r: str, p: str, id: int): bool =
    val pg = rs.programs.get(p)
    rsMailPublish(p, id, pg.mailboxId, pg.places.keys().mapBy(s => pg.places.get(s).seq), 0)
      .then(rsTake(r, p, "mail")).then(rsAnswer(r, p, "mail"))

  action rsConfirmLast(r: str, p: str, id: int): bool =
    rsReceiptRequest(r, p, id, mbox.id, Map(), RSHANDLED, rs.last.answer.gaps.map(rsGapAck), Set())
      .then(rsAnswer(r, p, "receipt"))


  action rsPass(s: str): bool = handle("r1", s, false)
  action rsCopy(s: str): bool = rsPass(s).then(pushAny).then(storeAny)

  action rsTwoCopiesIn(p: str): bool =
    initProfile(p).then(publish("B")).then(publish("B"))
      .then(rsPass("s1")).then(rsPass("s1")).then(rsCopy("s1")).then(rsCopy("s1")).then(wk("r1"))
  action rsTwoCopies: bool = rsTwoCopiesIn("readMail")
  action rsBothCopiesIn(p: str): bool =
    rsTwoCopiesIn(p).then(rsPass("s2")).then(rsPass("s2")).then(rsCopy("s2")).then(rsCopy("s2")).then(wk("r1"))
  action rsBothCopies: bool = rsBothCopiesIn("readMail")
  action rsAdoptS1: bool = rsProgramStops("s1a").then(rsProgramStops("s1b")).then(rsAdopt("s1", "s2"))

  action rsConfirmRecovery: bool =
    all { not(rsSettled), if (rs.mailboxRecovery.ready) unchangedAll else rsConfirmMailboxes }
      .then(if (rs.logRecovery.ready) unchangedAll else rsConfirmLog)
  action rsRestoreMailbox: bool = mboxRestore.then(rsConfirmRecovery)

  action rsCopyAfterBackup: bool =
    initProfile("readMail").then(takeBackup).then(publish("B")).then(rsPass("s1")).then(rsPass("s1")).then(rsCopy("s1"))

  run rsConcurrentReceiptCaseTest =
    rsTwoCopies.then(rsMail("r1", "s1a", 1)).then(rsMail("r2", "s1b", 2))
      .then(rsReceiptRequest("r1", "s1a", 3, mbox.id, Map("s1" -> rsPlaceOf(copyAt(1))), RSHANDLED, Set(), Set()))
      .then(rsRead("r1", "s1a", "receipt"))
      .then(rsReceipt("r2", "s1b", 4, Map("s1" -> rsPlaceOf(copyAt(2)))))
      .then(rsCommit("r1", "s1a", "receipt", "s1"))
      .expect(RSPlaceNeverBack and rs.records.get("s1").place.seq == 2)


  run rsLostReceiptAnswerCaseTest =
    rsTwoCopies.then(rsMail("r1", "s1a", 1))
      .then(rsReceiptRequest("r1", "s1a", 2, mbox.id, Map("s1" -> rsPlaceOf(copyAt(2))), RSHANDLED, Set(), Set()))
      .then(rsSettle("r1", "s1a", "receipt")).then(rsCrash("r1")).then(rsGiveUp("s1a", "receipt"))
      .then(rsReceipt("r2", "s1a", 2, Map("s1" -> rsPlaceOf(copyAt(2)))))
      .expect(RSPlaceNeverBack and rs.records.get("s1").place.seq == 2 and rs.last.answer.status == "success")

  run rsWrongMailboxCaseTest =
    rsTwoCopies.then(rsMail("r1", "s1a", 1))
      .then(rsReceiptRequest("r1", "s1a", 2, 999, Map("s1" -> rsPlaceOf(copyAt(2))), RSHANDLED, Set(), Set()))
      .then(rsAnswer("r1", "s1a", "receipt"))
      .expect(rs.last.answer.status == "other_mailbox" and rs.records.get("s1").place.seq == 0)

  action rsHandledThenRestored: bool =
    rsCopyAfterBackup.then(wk("r1")).then(rsMail("r1", "s1a", 1))
      .then(rsReceipt("r1", "s1a", 2, Map("s1" -> rsPlaceOf(copyAt(1))))).then(mboxRestore)
  run rsRestoreCutsPlaceCaseTest =
    rsHandledThenRestored.then(rsConfirmRecovery).then(rsMail("r2", "s1a", 3))
      .expect(RSPlaceFitsRestore and rs.records.get("s1").mailboxId == mbox.id and rs.records.get("s1").place.seq == 0)

  run rsUnsettledRecoveryCaseTest =
    rsHandledThenRestored.then(rsMail("r2", "s1a", 3))
      .expect(rs.last.answer.status == "unavailable" and rs.last.answer.retryAfterMs > 0
        and rs.records.get("s1").place.seq == 1 and rs.records.get("s1").gaps == Set())

  run rsOwnWaitsCaseTest =
    rsBothCopies.then(rsAdoptS1).then(rsMail("r2", "s2a", 1))
      .expect(RSPredecessorBeforeOwn and not(rs.last.answer.through.keys().contains("s2"))
        and rs.last.answer.retryAfterMs > 0)
  run rsOwnAfterMinuteCaseTest =
    rsBothCopies.then(rsAdoptS1).then(tick(MIN)).then(rsMail("r2", "s2a", 1))
      .then(rsMailPublish("s2a", 2, mbox.id, Map("s1" -> 2), 0)).then(rsTake("r2", "s2a", "mail"))
      .then(rsAnswer("r2", "s2a", "mail"))
      .expect(RSPredecessorBeforeOwn and rs.last.answer.through.keys().contains("s2"))


  run rsRenewedHandoverMinuteCaseTest =
    rsBothCopiesIn("readAge").then(rsAdoptS1).then(tick(MIN - 1)).then(rewrite("s1")).then(tick(1))
      .then(rsMail("r2", "s2a", 1))
      .expect(RSPredecessorBeforeOwn and rs.last.answer.through.keys().contains("s2"))


  action rsLogRestored: bool = initProfile("readLog").then(logRestore(2)).then(rsConfirmRecovery)
  run rsLogLossWithoutRowCaseTest =
    rsLogRestored.then(rsMail("r2", "s2a", 1))
      .expect(RSLossEachSession and rs.last.answer.gaps.exists(g => rsCauses(g) == Set(("log", 2))))
  run rsGapReceiptCaseTest =
    rsLogRestored.then(rsMail("r2", "s1a", 1))
      .then(rsReceiptRequest("r2", "s1a", 2, mbox.id, Map(), RSHANDLED, rs.last.answer.gaps.map(rsGapAck), Set()))
      .then(rsAnswer("r2", "s1a", "receipt"))
      .expect(RSGapUntilReceipt and rs.records.get("s1").gaps == Set() and rsg.confirmed.size() == 1)


  run rsExpiryReplacedMailboxCaseTest =
    initProfile("readAge").then(publish("B"))
      .then(rsPass("s1")).then(rsPass("s1")).then(rsCopy("s1")).then(wk("r1"))
      .then(rewrite("s1")).then(rewrite("s2")).then(rsPass("s1")).then(rsPass("s1"))
      .then(rsPass("s2")).then(rsPass("s2")).then(rsCopy("s2")).then(rsPass("s2")).then(rsPass("s2")).then(wk("r1"))
      .then(expire).then(expire).then(expire).then(expireCopy).then(rsAdoptS1).then(rsMail("r2", "s2a", 1))
      .expect(RSExpiryEachMailbox and rs.last.answer.gaps.exists(g =>
        g.session == "s1" and g.lastLost == 1))


  run rsRecopyReopensMailboxCaseTest =
    rsCopyAfterBackup.then(rsPass("s2")).then(rsPass("s2")).then(rsCopy("s2"))
      .then(rsAdoptS1).then(rsPass("s1")).then(rsPass("s2")).then(wk("r1")).then(rsMail("r2", "s2a", 1))
      .then(rsReceipt("r2", "s2a", 2, Map("s1" -> rsPlaceOf(copyAt(1))))).then(rsFinish("s1", "s2"))
      .then(rsRestoreMailbox).then(rsMail("r2", "s2a", 3))
      .then(rsReceiptRequest("r2", "s2a", 4, mbox.id, Map(), RSHANDLED, rs.last.answer.gaps.map(rsGapAck), Set()))
      .then(rsAnswer("r2", "s2a", "receipt"))
      .then(reconnect("r1")).then(readIds("r1"))
      .then(rsPass("s1")).then(rsPass("s1")).then(rsCopy("s1")).then(wk("r1")).then(rsMail("r2", "s2a", 5))
      .expect(RSRestoredPredecessorRead and rs.last.answer.through.keys().contains("s1"))


  run rsLateAnswerCaseTest =
    rsTwoCopies.then(rsMailPublish("s1a", 1, 0, Map(), 0)).then(rsTake("r1", "s1a", "mail"))
      .then(rsSettle("r1", "s1a", "mail")).then(rsMake("r1", "s1a", "mail"))
      .then(rsGiveUp("s1a", "mail")).then(rsMail("r2", "s1a", 2)).then(sendAny)
      .then(rsMailPublish("s1a", 3, 0, Map(), 0)).then(deliverAny)
      .expect(rs.programs.get("s1a").firstPage and rs.programs.get("s1a").waits.get("mail") == 3 and rs.outbox == Set())

  run rsWrongContextCaseTest =
    rsTwoCopiesIn("readRights").then(rsMail("r1", "s1a", 1))
      .then(rsReceiptRequest("r1", "s1a", 2, mbox.id, Map("s1" -> rsPlaceOf(copyAt(2))),
        { logId: 1, logSeq: 4, messageId: 4 }, Set(), Set()))
      .then(rehash("s1")).then(rsContext("s1")).then(rsAnswer("r1", "s1a", "receipt"))
      .expect(RSWrongContextMovesNoPlace and rs.records.get("s1").place.seq == 0
        and rs.records.get("s1").handled.messageId == 4)

  run rsReceiptContextRaceCaseTest =
    rsTwoCopiesIn("readRights").then(rsMail("r1", "s1a", 1))
      .then(rsReceiptRequest("r1", "s1a", 2, mbox.id, Map("s1" -> rsPlaceOf(copyAt(2))), RSHANDLED, Set(), Set()))
      .then(rsRead("r1", "s1a", "receipt")).then(rehash("s1")).then(rsContext("s1"))
      .then(rsCommit("r1", "s1a", "receipt", "s1"))
      .expect(RSWrongContextMovesNoPlace and rs.records.get("s1").place.seq == 0
        and rs.calls.get(("r1", "s1a", "receipt")).stage == "requested")

  run rsGivenAgainMovesNoPlaceCaseTest =
    rsTwoCopies.then(rsMail("r1", "s1a", 1)).then(rsReceipt("r1", "s1a", 2, Map("s1" -> rsPlaceOf(copyAt(2)))))
      .then(rsGiveAgain("s1", 3)).then(rsMail("r2", "s1a", 4))
      .then(rsReceiptRequest("r2", "s1a", 5, mbox.id, Map(), RSHANDLED, Set(), rs.programs.get("s1a").given))
      .then(rsAnswer("r2", "s1a", "receipt"))
      .expect(RSGivenMovesNoPlace and rs.records.get("s1").place.seq == 2
        and rs.records.get("s1").givenAgain.next == 2)

  run rsOldMailIdentityCaseTest =
    initProfile("readMail").then(takeBackup).then(rsRestoreMailbox)
      .then(rsMailPublish("s1a", 1, 1, Map("s1" -> 1), 1)).then(rsTake("r2", "s1a", "mail"))
      .then(rsAnswer("r2", "s1a", "mail"))
      .expect(rs.last.answer.status == "other_mailbox" and rs.records.get("s1").mailboxId == 1)


  run rsTwoListsCaseTest =
    initProfile("readAnswers").then(rsListRead("r1", "s1a", Set("A"))).then(rsListRead("r2", "s1b", Set("B")))
      .then(rsListStore("r2", "s1b")).then(rsListStore("r1", "s1a"))
      .expect(RSListRestsOnNewest and rsLastEntry("s1").topics == Set("B"))

  run rsPageAfterBucketLossCaseTest =
    initProfile("readAnswers").then(bucketLoss).then(rsMail("r1", "s1a", 1))
      .expect(RSLossEachSession and ServiceGapFirst and RecordKeepsGap
        and rs.last.answer.gaps.exists(g => rsCauses(g) == Set(("fanout", 2))))


  action rsAlone: bool = initProfile("readAnswers").then(rsCrash("r1")).then(rsRestart("r1", true))


  run rsRenewalAnswersCaseTest =
    rsAlone.then(tick(APART)).then(rsRenewLogin("r1", 0)).then(rsTurn("r1"))
      .then(rsHeartbeat("r1", 2, "s1", true, true)).then(rsHeartbeat("r1", 3, "s1", true, true))
      .then(rsHeartbeat("r1", 3, "s1", false, true))
      .then(all { severalAnswersSeen, rs.beats.size() == 3, nondet x = rs.beats.oneOf() rsBeatAnswer(x) })
      .expect(rs.beats.size() == 2 and rs.beats.forall(x => not(x.awaited)))

  run rsUnavailableBesideStandsCaseTest =
    rsAlone.then(rsHeartbeat("r1", 2, "s1", true, true)).then(rsHeartbeat("r2", 1, "s1", false, false))
      .expect(rs.beats.map(x => (x.maker.replica, x.word)) == Set(("r1", "stands"), ("r2", "unavailable")))


  run rsListLossStartCaseTest =
    initProfile("readAnswers").then(tick(4)).then(loseStart).then(rsHeartbeat("r1", 1, "s1", false, true))
      .expect(RSGapStart and rs.records.get("s1").gaps.map(g => (rsCauses(g), g.since, g.openStart))
        == Set((Set(("list", 2)), (4 - MAXAGE) * 5000, true)))
  action rsBeatArrives: bool = all { rs.beats.size() == 1, nondet x = rs.beats.oneOf() rsBeatAnswer(x) }


  action rsAnswerBeforeStartLoss: bool =
    initProfile("readAnswers").then(bucketLoss).then(rsHeartbeat("r1", 1, "s2", false, true)).then(loseStart)
      .then(publish("B")).then(rsBeatArrives).then(takeover("r2"))
  run rsAnswerBeforeStartLossCaseTest =
    rsAnswerBeforeStartLoss.expect(AtLeastOnce and bkt.pseq == 3 and ghost.unanswered.contains("s2"))

  run rsAnswerAfterStartLossCaseTest =
    rsAnswerBeforeStartLoss.then(rsHeartbeat("r1", 1, "s2", false, true)).then(rsBeatArrives)
      .expect(AtLeastOnce and not(ghost.unanswered.contains("s2")) and ghost.told.contains(("s2", 1, 3)))

  run rsAnswerBeforeBucketLossCaseTest =
    initProfile("readAnswers").then(loseStart).then(rsHeartbeat("r1", 1, "s2", false, true)).then(bucketLoss)
      .then(rsBeatArrives).expect(ghost.unanswered.contains("s2"))
  run rsOldAnswerCountsFaultControl = rsAnswerBeforeStartLoss.expect(not(AtLeastOnce))


  action rsStartedBehind: bool =
    initProfile("readAnswers").then(loseStart).then(bucketLoss).then(publish("B")).then(takeover("r2"))
  run rsNoListBesideLostCaseTest = rsStartedBehind.then(follow("s1", Set("A")).fail())

  run rsLostListBackFirstCaseTest =
    rsStartedBehind.then(rsHeartbeat("r1", 1, "s1", false, true)).then(follow("s1", Set("A"))).then(rsBeatArrives)
      .expect(AtLeastOnce and bkt.pseq == 3 and log.last == 5 and not(ghost.unanswered.contains("s1"))
        and ghost.told.contains(("s1", 1, 3)))


  run rsNoListAfterLogBackCaseTest =
    initProfile("repairLists").then(logRestore(1)).then(rsConfirmRecovery).then(follow("s2", Set("A")).fail())
  run rsListBesideLostFaultControl =
    rsStartedBehind.then(follow("s1", Set("A", "B"))).then(rsHeartbeat("r1", 1, "s1", false, true)).then(rsBeatArrives)
      .expect(not(AtLeastOnce))

  run rsRecoveryStartCaseTest =
    initProfile("readLog").then(tick(4)).then(publish("B")).then(tick(4)).then(logRestore(3)).then(rsConfirmRecovery)
      .then(tick(4)).then(rsMail("r1", "s1a", 1))
      .expect(RSGapStart and rs.last.answer.gaps.map(g => (rsCauses(g), g.since, g.openStart))
        == Set((Set(("log", 2)), 4 * 5000, false)))

  run rsEmptyMailboxStartCaseTest =
    initProfile("readMail").then(tick(4)).then(takeBackup).then(rsRestoreMailbox).then(rsMail("r1", "s1a", 1))
      .then(tick(4)).then(rsMail("r1", "s2a", 2))
      .expect(RSGapStart and SESSIONS.forall(s => rs.records.get(s).gaps
        .map(g => (rsCauses(g), g.since, g.openStart)) == Set((Set(("mailbox", 2)), (4 - 2 * MAXAGE) * 5000, false))))

  run rsSleptTwoCaseTest =
    initProfile("readTwice").then(tick(4)).then(logRestore(2)).then(logRestore(2)).then(rsConfirmRecovery)
      .then(rsMail("r1", "s1a", 1))
      .expect(RSGapStart and rs.last.answer.gaps.map(g => (rsCauses(g), g.since, g.openStart))
        == Set((Set(("log", 3)), (4 - MAXAGE) * 5000, true)))



  run rsSecondPageCaseTest =
    rsTwoCopies.then(rsMail("r1", "s1a", 1))
      .then(rsMailPublish("s1a", 2, mbox.id, Map("s1" -> 2), 2)).then(rsTake("r1", "s1a", "mail"))
      .then(rsAnswer("r1", "s1a", "mail")).then(rsReceipt("r1", "s1a", 3, rs.programs.get("s1a").places))
      .expect(RSThroughOwnNumber and rs.records.get("s1").place == rsPlaceOf(copyAt(2)))



  action rsEntryBehindCopy: bool =
    initProfile("readGap").then(rsPass("s1")).then(rsPass("s1")).then(publish("B")).then(publish("B"))
      .then(tick(LIFE)).then(rewrite("s1")).then(rewrite("s2")).then(tick(MAXAGE - LIFE - MIN))
      .then(r1Again).then(rsCopy("s1")).then(tick(MIN))
      .then(ageLog).then(ageLog).then(ageLog).then(ageLog).then(rsCopy("s1"))
  run rsLossBelowConfirmedCaseTest =
    rsEntryBehindCopy.then(rsConnectAt("r1", true, 0)).then(rsMail("r1", "s1a", 1))
      .then(rsConfirmLast("r1", "s1a", 2))
      .then(tick(MAXAGE - MIN)).then(expireCopy).then(rsConnectAt("r1", true, 0)).then(rsMail("r1", "s1a", 3))
      .expect(RSExpiryEachMailbox and RSEntryEachGap and RSGapStart
        and rsg.confirmed.map(t => (t.numbers, t.gap.lastLost)) == Set((Set(2), 2))
        and rs.last.answer.gaps.map(g => (rsNumbers(g), g.lastLost)) == Set((Set(1), 1))
        and rs.records.get("s1").notedLost == [{ lo: 1, hi: 2 }])


  run rsListTakenCaseTest =
    initProfile("readLogList").then(logRestore(1)).then(rsConfirmRecovery).then(rsMail("r1", "s2a", 1))
      .then(rsHeartbeat("r1", 1, "s2", false, true))
      .expect(RSOneGapEachLoss and rs.records.get("s2").gaps.map(rsCauses) == Set(Set(("log", 2)))
        and rsLastEntry("s2").topics == Set("A", "B"))


  run rsLossBelowOpenCaseTest =
    rsEntryBehindCopy.then(rsConnectAt("r1", true, 0)).then(rsMail("r1", "s1a", 1))
      .then(tick(MAXAGE - MIN)).then(expireCopy).then(rsConnectAt("r1", true, 0)).then(rsMail("r1", "s1a", 2))
      .expect(RSExpiryEachMailbox and RSEntryEachGap
        and rs.last.answer.gaps.map(g => (rsNumbers(g), g.lastLost)) == Set((Set(2), 2), (Set(1), 1)))

  run rsEntryReceiptKeepsRangeCaseTest =
    rsEntryBehindCopy.then(rsConnectAt("r1", true, 0)).then(rsMail("r1", "s1a", 1))
      .then(rsConfirmLast("r1", "s1a", 2)).then(rsMail("r1", "s1a", 3))
      .expect(RSNotedRangesDurable and RSGapHasCause and rs.last.answer.gaps == Set()
        and rs.records.get("s1").notedLost == [{ lo: 2, hi: 2 }])

  run rsPlacePassesRangeCaseTest =
    rsEntryBehindCopy.then(wk("r1")).then(rsConnectAt("r1", true, 0)).then(rsMail("r1", "s1a", 1))
      .then(rsReceiptRequest("r1", "s1a", 2, mbox.id, Map("s1" -> rsPlaceOf(copyAt(2))), RSHANDLED,
        rs.last.answer.gaps.map(rsGapAck), Set()))
      .then(rsAnswer("r1", "s1a", "receipt"))
      .expect(RSNotedRangesDurable and rs.records.get("s1").notedLost == [])

  run rsRangeWrittenWithGapCaseTest =
    rsEntryBehindCopy.then(rsConnectAt("r1", true, 0))
      .then(rsMailPublish("s1a", 1, 0, Map(), 0)).then(rsTake("r1", "s1a", "mail"))
      .then(rsRead("r1", "s1a", "mail")).then(rsCommit("r1", "s1a", "mail", "s1"))
      .expect(RSNotedRangesDurable and rs.records.get("s1").notedLost == [{ lo: 2, hi: 2 }]
        and rs.records.get("s1").gaps.size() == 1)

  run rsEntrySinceLiteralCaseTest =
    rsEntryBehindCopy.then(rsConnectAt("r1", true, 0)).then(rsMail("r1", "s1a", 1))
      .expect(RSGapStart and rs.last.answer.gaps.map(g => (g.since, g.openStart)) == Set((0, true)))



  action rsFourMessages: bool = publish("B").then(publish("B")).then(publish("B")).then(publish("B"))
  action rsFourCopies: bool = rsCopy("s1").then(rsCopy("s1")).then(rsCopy("s1")).then(rsCopy("s1")).then(wk("r1"))
  action rsFourAged: bool = ageLog.then(ageLog).then(ageLog).then(ageLog)
  action rsSevenLost: bool =
    initProfile("readRanges").then(rsFourMessages).then(rsFourMessages)
      .then(rsPass("s1")).then(rsPass("s1")).then(rsFourCopies)
      .then(rsMail("r1", "s1a", 1)).then(rsMailOn("r1", "s1a", 2))
      .then(rsReceipt("r1", "s1a", 3, rs.programs.get("s1a").places))
      .then(rsFourCopies).then(loseCopy(7)).then(rsMail("r1", "s1a", 4))
  action rsFiveSixEnded: bool =
    tick(LIFE).then(rewrite("s1")).then(rewrite("s2")).then(tick(MAXAGE - LIFE + MIN))
      .then(rsFourAged).then(rsFourAged).then(expireCopy).then(expireCopy).then(expireCopy)
      .then(expireCopy).then(expireCopy).then(expireCopy).then(rsConnectAt("r1", true, 0))
  run rsLostCopySinceCaseTest =
    rsSevenLost
      .expect(RSGapStart and rs.records.get("s1").place.seq == 4
        and rs.last.answer.gaps.map(g => (g.lastLost, g.since, g.openStart, rsNumbers(g))) == Set((7, 0, false, Set(7)))
        and rs.records.get("s1").notedLost == [{ lo: 7, hi: 7 }])
  run rsLostReceiptKeepsRangeCaseTest =
    rsSevenLost.then(rsConfirmLast("r1", "s1a", 5)).then(rsMail("r1", "s1a", 6))
      .expect(RSNotedRangesDurable and RSGapHasCause and rs.last.answer.gaps == Set()
        and rs.records.get("s1").notedLost == [{ lo: 7, hi: 7 }])

  run rsHigherLossBeforeLowerOpenCaseTest =
    rsSevenLost.then(rsFiveSixEnded).then(rsMail("r1", "s1a", 5))
      .expect(RSExpiryEachMailbox and RSGapStart and RSGapHasCause
        and rs.last.answer.gaps.map(g => (g.lastLost, g.since, g.openStart, rsNumbers(g)))
          == Set((7, 0, false, Set(7)), (7, MIN * 5000, true, Set(5, 6)))
        and rs.records.get("s1").notedLost == [{ lo: 5, hi: 7 }])
  run rsReceiptCutsRangeCaseTest =
    rsSevenLost.then(rsFiveSixEnded).then(rsMail("r1", "s1a", 5))
      .then(rsReceipt("r1", "s1a", 6, Map("s1" -> rsPlaceOf(copyAt(5)))))
      .expect(RSNotedRangesDurable and rs.records.get("s1").place.seq == 5
        and rs.records.get("s1").notedLost == [{ lo: 6, hi: 7 }])

  run rsHigherLossBeforeLowerConfirmedCaseTest =
    rsSevenLost.then(rsConfirmLast("r1", "s1a", 5)).then(rsFiveSixEnded).then(rsMail("r1", "s1a", 6))
      .expect(RSExpiryEachMailbox and RSGapStart and RSGapHasCause
        and rs.last.answer.gaps.map(g => (g.lastLost, g.since, g.openStart, rsNumbers(g)))
          == Set((7, MIN * 5000, true, Set(5, 6)))
        and rs.records.get("s1").notedLost == [{ lo: 5, hi: 7 }])

  run rsRangePrecisionLimitCaseTest =
    initProfile("readMail").expect(RSRANGE_LIMIT == 256
      and rsRangeUnion([{ lo: 1, hi: 1 }, { lo: 3, hi: 3 }], { lo: 5, hi: 5 }, 2)
        == [{ lo: 1, hi: 3 }, { lo: 5, hi: 5 }]
      and rsRangeUnion([{ lo: 1, hi: 1 }, { lo: 3, hi: 3 }], { lo: 5, hi: 5 }, 3)
        == [{ lo: 1, hi: 1 }, { lo: 3, hi: 3 }, { lo: 5, hi: 5 }]
      and rsRangeUnion([{ lo: 1, hi: 1 }, { lo: 7, hi: 8 }], { lo: 2, hi: 6 }, 3) == [{ lo: 1, hi: 8 }])



  action rsTwoRestoresFirstConfirmed: bool =
    initProfile("readTwice").then(logRestore(2)).then(rsConfirmRecovery)
      .then(rsMail("r1", "s1a", 1)).then(rsMail("r1", "s1b", 2))
      .then(rsConfirmLast("r1", "s1a", 3)).then(logRestore(2)).then(rsConfirmRecovery)
  action rsLateReceipt(id: int): bool =
    rsReceiptPublish("s1b", id, mbox.id, rs.programs.get("s1b").logId, Map(), RSHANDLED,
        rs.programs.get("s1b").gaps, Set())
      .then(rsTake("r1", "s1b", "receipt")).then(rsAnswer("r1", "s1b", "receipt"))

  run rsStaleReceiptNameCaseTest =
    rsTwoRestoresFirstConfirmed.then(rsLateReceipt(4)).then(rsMail("r1", "s1a", 5))
      .expect(RSLossEachSession and RSGapIdsFresh and rs.last.answer.gaps.map(rsCauses) == Set(Set(("log", 3))))

  run rsStaleReceiptAfterSecondPageCaseTest =
    rsTwoRestoresFirstConfirmed.then(rsMail("r1", "s1a", 4)).then(rsLateReceipt(5)).then(rsMail("r1", "s1a", 6))
      .expect(RSLossEachSession and RSGapIdsFresh and rs.last.answer.gaps.map(rsCauses) == Set(Set(("log", 3))))

  run rsSecondLossHostToldCaseTest =
    rsTwoRestoresFirstConfirmed.then(rsMail("r1", "s1a", 4))
      .expect(RSGapIdsFresh and RSHostTellsEachLoss
        and rsg.told.filter(t => t._1 == "s1a").map(t => t._2.gap.gapId).size() == 2
        and rsg.told.filter(t => t._1 == "s1a").map(t => (t._2.gap.lastLost, t._2.gap.since, t._2.gap.openStart))
          == Set((0, 0, false)))

  run rsOpenGapIdsUniqueCaseTest =
    initProfile("readTwice").then(logRestore(2)).then(rsConfirmRecovery).then(rsMail("r1", "s1a", 1))
      .then(logRestore(2)).then(rsConfirmRecovery).then(rsMail("r1", "s1a", 2))
      .expect(RSUniqueOpenGapIds and RSGapIdsFresh and rs.last.answer.gaps.size() == 2
        and rs.last.answer.gaps.map(g => (g.lastLost, g.since, g.openStart)).size() == 1)

  run rsLostListJoinsFreshIdCaseTest =
    initProfile("readAnswers").then(bucketLoss).then(rsMail("r1", "s1a", 1)).then(loseStart)
      .then(rsHeartbeat("r1", 1, "s1", false, true))
      .then(rsReceiptRequest("r1", "s1a", 2, mbox.id, Map(), RSHANDLED, rs.programs.get("s1a").gaps, Set()))
      .then(rsAnswer("r1", "s1a", "receipt")).then(rsMail("r1", "s1a", 3))
      .expect(RSGapIdsFresh and RSGapUntilReceipt and RSGapStart
        and rs.last.answer.gaps.map(rsCauses) == Set(Set(("fanout", 2), ("list", 2))))

  run rsOneCallOneMailboxGapCaseTest =
    initProfile("readTwice").then(takeBackup).then(logRestore(2)).then(mboxRestore).then(rsConfirmRecovery)
      .then(rsMail("r1", "s1a", 1))
      .expect(RSGapStart and rs.last.answer.gaps.map(g => (rsCauses(g), g.since, g.openStart))
        == Set((Set(("mailbox", 2), ("log", 2)), (0 - 2 * MAXAGE) * 5000, false)))



  action rsBothRestored: bool = initProfile("readTwice").then(takeBackup).then(logRestore(2)).then(mboxRestore)
  action rsTriesAgain: bool = all {
    rs.last.answer.status == "unavailable", rs.last.answer.gaps == Set(), rs.records.get("s1").gaps == Set(),
    rs.records.get("s1").mailboxId == 1, rs.records.get("s1").logId == 1, unchangedAll,
  }
  run rsMailboxesConfirmedFirstCaseTest =
    rsBothRestored.then(rsConfirmMailboxes).then(rsMail("r1", "s1a", 1)).then(rsTriesAgain)
      .then(rsConfirmLog).then(rsMail("r1", "s1a", 2))
      .expect(RSGapStart and rs.last.answer.gaps.map(rsCauses) == Set(Set(("mailbox", 2), ("log", 2))))
  run rsLogConfirmedFirstCaseTest =
    rsBothRestored.then(rsConfirmLog).then(rsMail("r1", "s1a", 1)).then(rsTriesAgain)
      .then(rsConfirmMailboxes).then(rsMail("r1", "s1a", 2))
      .expect(RSGapStart and rs.last.answer.gaps.map(rsCauses) == Set(Set(("mailbox", 2), ("log", 2))))




  action rsListLostAgain(r: str): bool =
    loseStart.then(rsHeartbeat(r, 1, "s1", false, true))
      .then(all { rs.beats.size() == 1, nondet x = rs.beats.oneOf() rsBeatAnswer(x) })
  run rsThreeNoticesTwoJoinsCaseTest =
    initProfile("readJoins").then(bucketLoss).then(rsMail("r1", "s1a", 1))
      .then(rsListLostAgain("r1")).then(rsMail("r1", "s1a", 2)).then(rsListLostAgain("r2")).then(rsMail("r1", "s1a", 3))
      .then(rsReceiptRequest("r1", "s1a", 4, mbox.id, Map(), RSHANDLED,
        rs.programs.get("s1a").gaps.exclude(rs.last.answer.gaps.map(rsGapAck)), Set()))
      .then(rsAnswer("r1", "s1a", "receipt"))
      .expect(RSGapHasCause and RSLossKept and RSGapUntilReceipt and RSPageGapOnce
        and rs.records.get("s1").gaps.map(rsCauses) == Set(Set(("fanout", 2), ("list", 2), ("list", 3)))
        and rsg.told.filter(x => x._1 == "s1a").map(x => x._2.causes) == Set(
          Set(("fanout", 2)), Set(("fanout", 2), ("list", 2)), Set(("fanout", 2), ("list", 2), ("list", 3))))

  action rsStandingList: bool =
    initProfile("readJoins").then(bucketLoss).then(rsMail("r1", "s1a", 1)).then(rsHeartbeat("r1", 1, "s1", false, true))
  run rsStandingListDrawsNoGapCaseTest =
    rsStandingList
      .expect(RSGapHasCause and rs.records.get("s1").gaps == rs.last.answer.gaps and rs.last.answer.gaps.size() == 1)

  run rsGapWithoutCauseFaultControl =
    rsStandingList.expect(not(RSGapHasCause) and RSLossKept and RSPageGapOnce and RSHostNotices)

  run rsStandingListGoneFaultControl = rsStandingList.expect(not(RSGapHasCause))


  action rsJoinedUntold: bool =
    initProfile("readJoins").then(bucketLoss).then(rsHeartbeat("r1", 1, "s1", false, true))
      .then(all { rs.beats.size() == 1, nondet x = rs.beats.oneOf() rsBeatAnswer(x) })
      .then(tick(MIN)).then(rsListLostAgain("r2"))
  run rsJoinKeepsOlderLossCaseTest =
    rsJoinedUntold
      .expect(RSLossKept and RSGapStart and RSGapUntilReceipt and RSGapHasCause and rsg.told == Set()
        and rs.records.get("s1").gaps.map(g => (rsCauses(g), g.since))
          == Set((Set(("fanout", 2), ("list", 2)), (0 - MAXAGE) * 5000)))
  run rsForgottenLossFaultControl = rsJoinedUntold.expect(not(RSLossKept))

  run rsGapAgainAfterReconnectCaseTest =
    rsLogRestored.then(rsMail("r1", "s1a", 1)).then(rsReconnect("s1a")).then(rsMail("r1", "s1a", 2))
      .expect(RSPageGapOnce and rs.last.answer.gaps.size() == 1
        and rs.programs.get("s1a").saved == rs.last.answer.gaps.map(g => g.gapId))



  def rsListNow(s: str): RSListId =
    val n = listNum(s, log.last + 1)
    { logId: log.id, seq: n, write: ent(n).uid }
  action rsListBrings(p: str): bool =
    rsListAnswer(p, rsListNow(rsSession(p)), rs.records.get(rsSession(p)).gaps)
  def rsSaid(p: str): Set[int] = rs.programs.get(p).said.keys().map(id => rs.programs.get(p).said.get(id))
  action rsListLost: bool = initProfile("readJoins").then(rsListLostAgain("r1"))

  run rsPageThenListTellsTwiceCaseTest =
    rsListLost.then(rsMail("r1", "s1a", 1)).then(rsListBrings("s1a"))
      .expect(RSHostNotices and RSPageGapOnce and rs.records.get("s1").gaps.size() == 1 and rsSaid("s1a") == Set(2))

  run rsListThenPageTellsOnceCaseTest =
    rsListLost.then(rsListBrings("s1a")).then(rsMail("r1", "s1a", 1))
      .expect(RSHostNotices and rs.last.answer.gaps.size() == 1 and rs.last.answer.gaps == rs.records.get("s1").gaps
        and rsSaid("s1a") == Set(1))

  run rsSameListAgainTellsNothingCaseTest =
    rsListLost.then(rsListBrings("s1a")).then(rsListBrings("s1a"))
      .expect(RSHostNotices and rsg.heard.length() == 2 and rsSaid("s1a") == Set(1))

  run rsPageListTwicePageCaseTest =
    rsListLost.then(rsMail("r1", "s1a", 1)).then(rsListBrings("s1a")).then(rsListBrings("s1a"))
      .then(rsReconnect("s1a")).then(rsMail("r1", "s1a", 2))
      .expect(RSHostNotices and rs.last.answer.gaps.size() == 1 and rsSaid("s1a") == Set(2))

  run rsNextLostListTellsJoinedCaseTest =
    rsListLost.then(rsListBrings("s1a")).then(rsListLostAgain("r2")).then(rsListBrings("s1a"))
      .expect(RSHostNotices and RSGapHasCause and rs.records.get("s1").gaps.size() == 1
        and rs.programs.get("s1a").said.keys().size() == 2 and rsSaid("s1a") == Set(1))

  run rsListGapConfirmedCaseTest =
    initProfile("readJoins").then(rsMail("r1", "s1a", 1)).then(rsListLostAgain("r1")).then(rsListBrings("s1a"))
      .then(rsReceiptRequest("r1", "s1a", 2, mbox.id, Map(), RSHANDLED, rs.programs.get("s1a").gaps, Set()))
      .then(rsAnswer("r1", "s1a", "receipt"))
      .expect(RSHostNotices and RSGapUntilReceipt and RSLossKept and rs.last.answer.status == "success"
        and rs.records.get("s1").gaps == Set() and rsSaid("s1a") == Set(1))



  action rsFullRecord: bool =
    initProfile("readFull").then(takeBackup)
      .then(logRestore(2)).then(rsConfirmRecovery).then(rsMail("r1", "s1a", 1))
      .then(logRestore(2)).then(rsConfirmRecovery).then(rsMail("r1", "s1a", 2))

  run rsFullRecordJoinsCaseTest =
    rsFullRecord.then(logRestore(2)).then(rsConfirmRecovery).then(rsMail("r1", "s1a", 3))
      .expect(RSGapLimit and RSGapIdsFresh and RSGapUntilReceipt and RSHostTellsEachLoss
        and rs.last.answer.gaps.map(rsCauses) == Set(Set(("log", 2)), Set(("log", 3), ("log", 4))))


  action rsFullRecordNewMailbox: bool =
    rsFullRecord.then(mboxRestore).then(rsConfirmRecovery).then(rsMail("r1", "s1a", 3))
  def rsGapsBy: Set[(int, Set[(str, int)])] = rs.last.answer.gaps.map(g => (g.mailboxId, rsCauses(g)))
  run rsFullRecordPairMakesRoomCaseTest =
    rsFullRecordNewMailbox.expect(RSGapLimit and RSRoomByRightPair and RSGapIdsFresh and RSGapHasCause and RSLossKept
      and RSGapStart and RSHostTellsEachLoss and not(rs.last.answer.gapsFull)
      and rsGapsBy == Set((1, Set(("log", 2), ("log", 3))), (2, Set(("mailbox", 2)))))


  run rsPairReceiptEndsNothingCaseTest =
    rsFullRecord.then(mboxRestore).then(rsConfirmRecovery)
      .then(rsReceiptPublish("s1a", 3, mbox.id, log.id, Map(), RSHANDLED, rs.programs.get("s1a").gaps, Set()))
      .then(rsMail("r2", "s1b", 4)).then(rsTake("r1", "s1a", "receipt")).then(rsAnswer("r1", "s1a", "receipt"))
      .expect(rs.last.answer.status == "success" and RSGapUntilReceipt and RSLossKept
        and rs.records.get("s1").gaps.map(rsCauses) == Set(Set(("log", 2), ("log", 3)), Set(("mailbox", 2))))


  action rsFourGaps: bool =
    initProfile("readRoom").then(takeBackup)
      .then(logRestore(2)).then(rsConfirmRecovery).then(rsMail("r1", "s1a", 1))
      .then(logRestore(2)).then(rsConfirmRecovery).then(rsMail("r1", "s1a", 2))
      .then(mboxRestore).then(rsConfirmRecovery).then(rsMail("r1", "s1a", 3))
      .then(logRestore(2)).then(rsConfirmRecovery).then(rsMail("r1", "s1a", 4))
      .then(mboxRestore).then(rsConfirmRecovery).then(rsMail("r1", "s1a", 5))
  run rsNewestPairMakesRoomCaseTest =
    rsFourGaps.expect(RSGapLimit and RSRoomByRightPair and RSGapStart and RSLossKept and rsGapsBy == Set(
      (1, Set(("log", 2))), (1, Set(("log", 3))), (2, Set(("mailbox", 2), ("log", 4))), (3, Set(("mailbox", 3)))))

  action rsThreeOfOne: bool =
    initProfile("readRoom").then(takeBackup)
      .then(logRestore(2)).then(rsConfirmRecovery).then(rsMail("r1", "s1a", 1))
      .then(logRestore(2)).then(rsConfirmRecovery).then(rsMail("r1", "s1a", 2))
      .then(logRestore(2)).then(rsConfirmRecovery).then(rsMail("r1", "s1a", 3))
      .then(mboxRestore).then(rsConfirmRecovery).then(rsMail("r1", "s1a", 4))
      .then(mboxRestore).then(rsConfirmRecovery).then(rsMail("r1", "s1a", 5))
  run rsNewestMateMakesRoomCaseTest =
    rsThreeOfOne.expect(RSGapLimit and RSRoomByRightPair and RSGapStart and RSLossKept and rsGapsBy == Set(
      (1, Set(("log", 2))), (1, Set(("log", 3), ("log", 4))), (2, Set(("mailbox", 2))), (3, Set(("mailbox", 3)))))
  run rsFullJoinsOwnOnlyFaultControl =
    rsFullRecordNewMailbox.expect(rs.last.answer.gapsFull and not(RSRoomByRightPair))
  run rsOldestPairFaultControl = rsFourGaps.expect(not(RSRoomByRightPair))
  run rsOldestMateFaultControl = rsThreeOfOne.expect(not(RSRoomByRightPair))
  run rsJoinedPairLastFaultControl = rsFourGaps.expect(not(RSRoomByRightPair))


  action rsNoteAfterRestore: bool =
    rsListOpen("r1", "s1", false).then(rsListLook("r1", "s1")).then(rsRestoreMailbox).then(rsListNote("r1", "s1"))
      .then(rsListGiveUp("r1", "s1"))


  action rsGapNotedAfterRestore: bool =
    initProfile("readFull").then(takeBackup).then(logRestore(2)).then(rsConfirmRecovery).then(rsNoteAfterRestore)
  run rsGapNotedAfterRestoreCaseTest =
    rsGapNotedAfterRestore.then(rsMail("r1", "s1a", 1))
      .expect(RSRoomByRightPair and RSGapHasCause and RSGapStart and RSLossKept
        and rsGapsBy == Set((1, Set(("log", 2))), (2, Set(("mailbox", 2)))))

  action rsMailAfterRestore: bool =
    initProfile("readFull").then(takeBackup).then(rsRestoreMailbox).then(rsMail("r1", "s1a", 1))
  run rsRecordNamesNewMailboxCaseTest =
    rsMailAfterRestore.expect(RSRoomByRightPair and rs.records.get("s1").mailboxId == 2
      and rs.records.get("s1").gaps.map(g => g.mailboxId) == Set(2))

  run rsOldMailboxIdKeptFaultControl =
    initProfile("readFull").then(takeBackup).then(rsRestoreMailbox).then(rsMailPublish("s1a", 1, 0, Map(), 0))
      .then(rsTake("r1", "s1a", "mail")).then(rsSettle("r1", "s1a", "mail"))
      .expect(not(RSRoomByRightPair) and rs.records.get("s1").mailboxId == 1)


  run rsRoomMadeBeforeRestoreCaseTest =
    rsFullRecord.then(rsRestoreMailbox).then(logRestore(2)).then(rsConfirmRecovery).then(rsNoteAfterRestore)
      .expect(RSGapLimit and RSRoomByRightPair and RSGapHasCause and RSLossKept
        and rs.records.get("s1").gaps.map(g => (g.mailboxId, rsCauses(g)))
          == Set((1, Set(("log", 2), ("log", 3))), (2, Set(("mailbox", 2), ("log", 4)))))
  run rsPresentMailboxJudgedFaultControl = rsGapNotedAfterRestore.expect(not(RSRoomByRightPair))


  action rsFullApart: bool =
    initProfile("readFull").then(takeBackup)
      .then(logRestore(2)).then(rsConfirmRecovery).then(rsMail("r1", "s1a", 1))
      .then(mboxRestore).then(rsConfirmRecovery).then(rsMail("r1", "s1a", 2))


  action rsFullRecordAlone: bool =
    rsFullApart.then(mboxRestore).then(rsConfirmRecovery).then(rsMail("r1", "s1a", 3))
  run rsFullRecordAloneCaseTest =
    rsFullRecordAlone
      .expect(RSGapLimit and rs.last.answer.status == "page" and rs.last.answer.through == Map()
        and rs.last.answer.copies == [] and rs.last.answer.retryAfterMs > 0
        and RSRoomByRightPair and rs.last.answer.gaps.map(rsCauses) == Set(Set(("log", 2)), Set(("mailbox", 2)))
        and rs.last.answer.gaps == rs.records.get("s1").gaps and rs.records.get("s1").mailboxId == 2)

  run rsFullRecordMakesRoomCaseTest =
    rsFullRecordAlone.then(rsConfirmLast("r1", "s1a", 4)).then(rsMail("r1", "s1a", 5))
      .expect(RSGapLimit and RSLossEachSession and RSGapUntilReceipt and rs.records.get("s1").mailboxId == 3
        and rs.last.answer.gaps.map(rsCauses) == Set(Set(("mailbox", 3))))



  action rsFullForReader: bool = rsFullRecord.then(rsAdoptS1).then(rsMail("r1", "s2a", 3))
  run rsPageGapLimitCaseTest =
    rsFullForReader
      .expect(RSGapLimit and RSPageEnds and rs.last.answer.gaps == rs.records.get("s1").gaps
        and rs.last.answer.gaps.size() == 2 and rs.records.get("s2").gaps.map(rsCauses) == Set(Set(("log", 3)))
        and rs.last.answer.through.keys() == Set("s1") and rs.last.answer.retryAfterMs > 0)

  run rsPageGapLimitThenRoomCaseTest =
    rsFullForReader.then(rsConfirmLast("r1", "s2a", 4)).then(rsMail("r1", "s2a", 5))
      .expect(RSGapLimit and RSLossEachSession and RSGapUntilReceipt and RSPageCut
        and rs.records.get("s1").gaps == Set() and rs.last.answer.gaps == Set()
        and rs.records.get("s2").gaps.size() == 1
        and rs.last.answer.through.keys() == Set("s1") and rs.last.answer.retryAfterMs > 0)
  run rsOwnGapAfterMinuteCaseTest =
    rsFullForReader.then(rsConfirmLast("r1", "s2a", 4)).then(tick(MIN)).then(rsMail("r1", "s2a", 5))
      .expect(RSPageCut and RSPageEnds and rs.last.answer.gaps == rs.records.get("s2").gaps
        and rs.last.answer.gaps.size() == 1 and rs.last.answer.through.keys() == Set("s1", "s2"))

  run rsPageGapLimitMoreCaseTest =
    initProfile("readFull").then(publish("B")).then(rsPass("s1")).then(rsPass("s1")).then(rsCopy("s1")).then(wk("r1"))
      .then(logRestore(3)).then(rsConfirmRecovery).then(rsMail("r1", "s1a", 1))
      .then(logRestore(3)).then(rsConfirmRecovery).then(rsMail("r1", "s1a", 2))
      .then(rsAdoptS1).then(tick(MIN)).then(rsMail("r1", "s2a", 3))
      .expect(RSGapLimit and RSPageEnds and RSPageCut and rs.last.answer.gaps == rs.records.get("s1").gaps
        and rs.last.answer.copies.length() == 1 and rs.last.answer.through.keys() == Set("s1", "s2")
        and rs.last.answer.through.get("s2") == RSZERO and rs.last.answer.more and rs.last.answer.retryAfterMs == 0)



  action rsPageCutOwnGap: bool =
    initProfile("readFull").then(publish("B"))
      .then(rsPass("s1")).then(rsPass("s1")).then(rsCopy("s1")).then(rsPass("s2")).then(rsPass("s2")).then(rsCopy("s2"))
      .then(wk("r1"))
      .then(logRestore(3)).then(rsConfirmRecovery).then(rsMail("r1", "s2a", 1))
      .then(logRestore(3)).then(rsConfirmRecovery).then(rsMail("r1", "s2a", 2))
      .then(rsAdoptS1).then(tick(MIN)).then(rsMail("r1", "s2a", 3))
  run rsPageCutOwnGapCaseTest =
    rsPageCutOwnGap
      .expect(RSGapLimit and RSPageCut and RSPageEnds
        and rs.last.answer.gaps.map(rsCauses) == Set(Set(("log", 3)), Set(("log", 2)))
        and rs.last.answer.copies.length() == 1 and rs.last.answer.copies[0].session == "s1"
        and rs.last.answer.through.keys() == Set("s1", "s2") and rs.last.answer.through.get("s2") == RSZERO
        and rs.last.answer.more and rs.last.answer.retryAfterMs == 0)

  run rsPageCutThenRestCaseTest =
    rsPageCutOwnGap.then(rsConfirmLast("r1", "s2a", 4)).then(rsMail("r1", "s2a", 5))
      .expect(RSPageCut and RSGapUntilReceipt and rs.last.answer.gaps.map(rsCauses) == Set(Set(("log", 3)))
        and rs.last.answer.copies.length() == 2 and rs.last.answer.through.get("s2").seq == 2)

  run rsPageCutWaitsCaseTest =
    initProfile("readFull")
      .then(logRestore(2)).then(rsConfirmRecovery).then(rsMail("r1", "s2a", 1))
      .then(logRestore(2)).then(rsConfirmRecovery).then(rsMail("r1", "s2a", 2))
      .then(rsAdoptS1).then(tick(MIN)).then(rsMail("r1", "s2a", 3))
      .expect(RSPageCut and RSPageEnds and rs.last.answer.gaps.size() == 2
        and rs.last.answer.through == Map("s1" -> RSZERO, "s2" -> RSZERO)
        and not(rs.last.answer.more) and rs.last.answer.retryAfterMs > 0)


  run rsPageCutFoundGapCaseTest =
    initProfile("readFull").then(publish("B")).then(publish("B")).then(publish("B"))
      .then(rsPass("s2")).then(rsPass("s2")).then(rsCopy("s2")).then(rsCopy("s2")).then(rsCopy("s2")).then(wk("r1"))
      .then(logRestore(5)).then(rsConfirmRecovery).then(rsMail("r1", "s2a", 1)).then(loseCopy(2))
      .then(rsAdoptS1).then(tick(MIN)).then(rsMail("r1", "s2a", 2))
      .expect(RSGapLimit and RSPageCut and RSPageEnds and rs.records.get("s2").gaps.exists(g => g.lastLost == 2)
        and rs.last.answer.gaps.size() == 2 and rs.last.answer.gaps.forall(g => g.lastLost == 0)
        and rs.last.answer.copies.length() == 1 and rs.last.answer.copies[0].seq == 1
        and rs.last.answer.through.get("s2") == rsPlaceOf(copyAt(1)) and rs.last.answer.more)




  run rsPageCutJoinedGapCaseTest =
    initProfile("readFull").then(publish("B")).then(publish("B")).then(publish("B"))
      .then(rsPass("s2")).then(rsPass("s2")).then(rsCopy("s2")).then(rsCopy("s2")).then(rsCopy("s2")).then(wk("r1"))
      .then(logRestore(5)).then(rsConfirmRecovery).then(rsMail("r1", "s2a", 1))
      .then(logRestore(5)).then(rsConfirmRecovery).then(rsMail("r1", "s2a", 2)).then(loseCopy(2))
      .then(rsAdoptS1).then(tick(MIN)).then(rsMail("r1", "s2a", 3))
      .expect(RSGapLimit and RSPageCut and RSPageEnds and RSLossKept
        and rs.records.get("s2").gaps.map(g => (rsCauses(g), g.lastLost))
          == Set((Set(("log", 2)), 0), (Set(("log", 3)), 2))
        and rs.last.answer.gaps.size() == 2 and rs.last.answer.gaps.forall(g => g.lastLost == 0)
        and rs.last.answer.copies == [] and rs.last.answer.through.get("s2") == RSZERO
        and not(rs.last.answer.more) and rs.last.answer.retryAfterMs > 0)

  run rsWaitWithoutEndFaultControl =
    rsBothCopies.then(rsAdoptS1).then(tick(MIN)).then(rsMail("r2", "s2a", 1)).expect(not(RSPageCut))



  run rsFullPageFirstCaseTest =
    rsFullApart.then(rsReconnect("s1a")).then(mboxRestore).then(rsConfirmRecovery).then(rsMail("r1", "s1a", 3))
      .expect(RSGapLimit and rs.last.answer.gapsFull and not(rs.programs.get("s1a").firstPage)
        and rs.programs.get("s1a").places == Map()
        and rs.programs.get("s1a").full == rs.last.answer.gaps.map(rsGapAck))
  run rsFullPageFirstConfirmedCaseTest =
    rsFullApart.then(rsReconnect("s1a")).then(mboxRestore).then(rsConfirmRecovery).then(rsMail("r1", "s1a", 3))
      .then(rsConfirmLast("r1", "s1a", 4))
      .expect(rs.last.answer.status == "success" and rs.records.get("s1").mailboxId == 3
        and rs.records.get("s1").gaps.map(rsCauses) == Set(Set(("mailbox", 3))))

  run rsFullReceiptSaysSoCaseTest =
    rsFullApart.then(mboxRestore).then(rsConfirmRecovery)
      .then(rsReceiptRequest("r1", "s1a", 3, mbox.id, Map(), RSHANDLED, Set(), Set()))
      .then(rsAnswer("r1", "s1a", "receipt"))
      .expect(rs.last.answer.status == "unavailable" and rs.last.answer.gapsFull and RSRoomByRightPair
        and rs.records.get("s1").mailboxId == 2)


  action rsFullWhileWaiting: bool =
    initProfile("readFull").then(takeBackup)
      .then(logRestore(2)).then(rsConfirmRecovery).then(rsMail("r1", "s2a", 1))
      .then(mboxRestore).then(rsConfirmRecovery).then(rsMail("r1", "s2a", 2))
      .then(rsAdoptS1).then(mboxRestore).then(rsConfirmRecovery).then(rsMail("r1", "s2a", 3))
  run rsFullPageWhileOwnWaitsCaseTest =
    rsFullWhileWaiting
      .expect(RSGapLimit and RSPredecessorBeforeOwn and rsOwnWaits(rs.last.request, rs.last.answer)
        and rs.last.answer.gapsFull and rs.last.answer.through == Map() and rs.last.answer.copies == []
        and rs.last.answer.gaps == rs.records.get("s2").gaps and rs.last.answer.gaps.size() == 2
        and rs.records.get("s2").mailboxId == 2)

  run rsFullWhileWaitingMakesRoomCaseTest =
    rsFullWhileWaiting.then(rsConfirmLast("r1", "s2a", 4)).then(rsMail("r1", "s2a", 5))
      .expect(RSGapLimit and RSPageCut and RSPageEnds and RSLossEachSession and not(rs.last.answer.gapsFull)
        and rs.last.answer.gaps == rs.records.get("s1").gaps and rs.last.answer.gaps.size() == 1
        and rs.last.answer.through.keys() == Set("s1") and rs.last.answer.retryAfterMs > 0
        and rs.records.get("s2").gaps.map(rsCauses) == Set(Set(("mailbox", 3))))


  run rsReceiptOtherSessionCaseTest =
    rsLogRestored.then(rsMail("r2", "s1a", 1))
      .then(rsReceiptRequest("r2", "s1a", 2, mbox.id, Map(), RSHANDLED,
        rs.last.answer.gaps.map(g => { session: "s2", gapId: g.gapId }), Set()))
      .then(rsAnswer("r2", "s1a", "receipt"))
      .expect(RSGapUntilReceipt and rs.last.answer.status == "success" and rs.records.get("s1").gaps == Set())


  run rsReceiptUnknownIdCaseTest =
    rsLogRestored.then(rsMail("r2", "s1a", 1)).then(rsMail("r2", "s2a", 2))
      .then(rsReceiptRequest("r2", "s2a", 3, mbox.id, Map(), RSHANDLED,
        rs.records.get("s1").gaps.map(rsGapAck).union(Set({ session: "s2", gapId: 1000 })), Set()))
      .then(rsAnswer("r2", "s2a", "receipt"))
      .expect(rs.last.answer.status == "success" and SESSIONS.forall(s => rs.records.get(s).gaps.size() == 1))



  action rsEntryAboveOther: bool =
    initProfile("readGap").then(rsPass("s1")).then(rsPass("s1")).then(rsPass("s2")).then(rsPass("s2"))
      .then(publish("B")).then(publish("B")).then(tick(LIFE)).then(rewrite("s1")).then(rewrite("s2"))
      .then(tick(MAXAGE - LIFE - MIN)).then(r1Again).then(rsCopy("s1")).then(tick(MIN))
      .then(ageLog).then(ageLog).then(ageLog).then(ageLog).then(rsCopy("s2")).then(wk("r1"))
      .then(rsConnectAt("r1", true, 0)).then(rsMail("r1", "s2a", 1))
  action rsBothEnded: bool = tick(MAXAGE).then(expireCopy).then(expireCopy).then(rsConnectAt("r1", true, 0))
  run rsEntryEndsToldAgainCaseTest =
    rsEntryAboveOther.then(rsBothEnded).then(rsMail("r1", "s2a", 2))
      .expect(RSExpiryEachMailbox and RSGapStart and RSGapHasCause
        and rs.last.answer.gaps.map(g => (g.lastLost, g.openStart, rsNumbers(g)))
          == Set((2, true, Set(2)), (2, true, Set()))
        and rs.records.get("s2").notedLost == [{ lo: 1, hi: 2 }])

  run rsEntryEndsNoThirdGapCaseTest =
    rsEntryAboveOther.then(rsBothEnded)
      .then(rsMailPublish("s2a", 2, 0, Map(), 0)).then(rsTake("r1", "s2a", "mail"))
      .then(rsSettle("r1", "s2a", "mail")).then(rsMake("r1", "s2a", "mail"))
      .then(if (rs.calls.get(("r1", "s2a", "mail")).stage == "requested") rsSettle("r1", "s2a", "mail")
        else unchangedAll)
      .expect(RSGapHasCause and RSNotedRangesDurable and rs.records.get("s2").gaps.size() == 2)


  run rsEntryEndsAfterGapReceiptCaseTest =
    rsEntryAboveOther.then(rsConfirmLast("r1", "s2a", 2)).then(rsBothEnded).then(rsMail("r1", "s2a", 3))
      .expect(RSGapHasCause and rsg.confirmed.size() == 1 and rs.records.get("s2").place.seq == 0
        and rs.last.answer.gaps.map(g => (g.lastLost, g.openStart, rsNumbers(g))) == Set((2, true, Set()))
        and rs.records.get("s2").notedLost == [{ lo: 1, hi: 2 }])


  run rsEmptyLogSinceLiteralCaseTest =
    initProfile("readLog").then(tick(4)).then(logRestore(0)).then(rsConfirmRecovery)
      .then(tick(4)).then(rsMail("r1", "s1a", 1))
      .expect(RSGapStart
        and rs.last.answer.gaps.map(g => (g.since, g.openStart)) == Set(((4 - 2 * MAXAGE) * 5000, false)))



  action rsHears(s: str): bool =
    rsConnectAt("r1", true, 0).then(rsMail("r1", if (s == "s1") "s1a" else "s2a", rs.nextRequestId))
  def rsHeardStart(s: str): Set[(Set[(str, int)], int, bool)] =
    rs.records.get(s).gaps.map(g => (rsCauses(g), g.since, g.openStart))

  run rsDrawnLateLogCaseTest =
    initProfile("readLog").then(publish("B"))
      .then(rsPass("s1")).then(rsPass("s1")).then(rsCopy("s1")).then(rsPass("s2")).then(rsPass("s2")).then(rsCopy("s2"))
      .then(wk("r1")).then(tick(AGE71)).then(logRestore(0)).then(tick(2 * HOUR)).then(rsConfirmRecovery)
      .then(rsHears("s1"))
      .expect(RSRecoveryStart and RSGapStart and bkt.pat == AGE71 and bkt.logAt == 0
        and rsHeardStart("s1") == Set((Set(("log", 2)), (0 - MAXAGE) * 5000, false)))

  run rsDrawnLateMailboxCaseTest =
    initProfile("readMail").then(takeBackup).then(tick(4)).then(publish("B"))
      .then(rsPass("s1")).then(rsPass("s1")).then(rsCopy("s1")).then(wk("r1"))
      .then(tick(AGE71 - 4)).then(mboxRestore).then(tick(2 * HOUR)).then(rsConfirmRecovery).then(rsHears("s1"))
      .expect(RSRecoveryStart and RSGapStart
        and rsHeardStart("s1") == Set((Set(("mailbox", 2)), (AGE71 + 2 * HOUR - 2 * MAXAGE) * 5000, false)))



  action rsMailboxOutage: bool =
    initProfile("readDraw").then(takeBackup).then(tick(4)).then(publish("B"))
      .then(rsPass("s1")).then(rsPass("s1")).then(rsCopy("s1")).then(rsPass("s2")).then(rsPass("s2")).then(rsCopy("s2"))
      .then(wk("r1")).then(tick(AGE71 - 4)).then(tick(96 * HOUR)).then(mailboxesBack(bkt, AGE71))
      .then(rsConfirmRecovery)
  run rsMailboxOutageStartCaseTest =
    rsMailboxOutage.expect(RSRecoveryStart and bkt.pat == AGE71 + 96 * HOUR and rs.mailboxRecovery.at == 4 - MAXAGE)


  run rsPlaceKeyTimeFaultControl = rsMailboxOutage.expect(not(RSRecoveryStart) and rs.mailboxRecovery.at > 4)


  action rsPlaceThenLogLost: bool =
    initProfile("readDraw").then(rsPass("s1")).then(rsPass("s1")).then(rsPass("s2")).then(rsPass("s2")).then(wk("r1"))
      .then(tick(4)).then(publish("B")).then(tick(AGE71 - 4)).then(logRestore(0)).then(tick(100 * HOUR))
  run rsStoodStillCaseTest =
    rsPlaceThenLogLost.then(rsConfirmRecovery).then(rsHears("s1"))
      .expect(RSRecoveryStart and RSGapStart
        and rsHeardStart("s1") == Set((Set(("log", 2)), (0 - MAXAGE) * 5000, false)))


  run rsKeptEntryEndsLogCaseTest =
    initProfile("readDraw").then(tick(4)).then(publish("B")).then(rewrite("s1")).then(rewrite("s2"))
      .then(tick(MAXAGE - 4)).then(ageLog).then(ageLog).then(logRestore(3))
      .then(tick(HOUR)).then(ageLog).then(rsConfirmRecovery).then(rsHears("s1"))
      .expect(RSRecoveryStart and RSGapStart and log.first > rs.logRecovery.through
        and rsHeardStart("s1") == Set((Set(("log", 2)), (HOUR - MAXAGE) * 5000, false)))

  run rsKeptEntryEndsMailboxCaseTest =
    initProfile("readDraw").then(tick(4)).then(publish("B")).then(rewrite("s1")).then(rewrite("s2"))
      .then(rsPass("s1")).then(rsPass("s1")).then(rsCopy("s1")).then(takeBackup)
      .then(rsPass("s2")).then(rsPass("s2")).then(rsCopy("s2"))
      .then(tick(AGE71 - 4)).then(mboxRestore).then(tick(2 * HOUR))
      .then(ageLog).then(ageLog).then(ageLog).then(expireCopy).then(rsConfirmRecovery).then(rsHears("s2"))
      .expect(RSRecoveryStart and RSGapStart and mbox.first > rs.mailboxRecovery.through
        and rsHeardStart("s2") == Set((Set(("mailbox", 2)), (AGE71 + 2 * HOUR - 2 * MAXAGE) * 5000, false)))


  run rsNoPlaceTwoGapsCaseTest =
    initProfile("readDraw").then(tick(AGE71)).then(bucketLoss).then(rsHears("s1"))
      .then(logRestore(0)).then(tick(2 * HOUR)).then(rsConfirmRecovery).then(rsHears("s1"))
      .expect(RSGapStart and bkt.pat < 0 and rsHeardStart("s1") == Set(
        (Set(("fanout", 2)), (AGE71 - MAXAGE) * 5000, true),
        (Set(("log", 2)), (AGE71 + 2 * HOUR - 2 * MAXAGE) * 5000, false)))

  run rsNoPlaceOneGapCaseTest =
    initProfile("readDraw").then(tick(AGE71)).then(bucketLoss).then(logRestore(0))
      .then(tick(2 * HOUR)).then(rsConfirmRecovery).then(rsHears("s1"))
      .expect(RSGapStart and rsHeardStart("s1") == Set(
        (Set(("fanout", 2), ("log", 2)), (AGE71 + 2 * HOUR - 2 * MAXAGE) * 5000, true)))



  run rsNoPlaceStoodStillCaseTest =
    initProfile("readDraw").then(tick(AGE71)).then(bucketLoss).then(logRestore(0))
      .then(tick(100 * HOUR)).then(rsConfirmRecovery).then(rsHears("s1"))
      .expect(RSRecoveryStart and RSGapStart and rs.logRecovery.at > 0 and rsHeardStart("s1") == Set(
        (Set(("fanout", 2), ("log", 2)), (AGE71 + 100 * HOUR - 2 * MAXAGE) * 5000, true)))


  action rsNewEntryAtThrough: bool =
    initProfile("listRestore").then(logRestore(1)).then(tick(1)).then(logCut(0)).then(publish("A")).then(tick(1))
      .then(rsConfirmRecovery)


  action rsNewEntryBelowThrough: bool =
    initProfile("listRestore").then(publish("B")).then(logRestore(2)).then(tick(1)).then(logCut(0)).then(publish("A"))
      .then(tick(1)).then(rsConfirmRecovery)

  action rsS2Hears: bool =
    r1Again.then(wk("r1")).then(rsListCall("r1", "s2a", 1, rsSignsOn("s2a"))).then(rsMail("r1", "s2a", 2))

  def rsNewEntryHeard: bool = RSRecoveryStart and RSGapStart and rs.logRecovery.at == 1
    and rsg.oldestLost == Set(("log", 2, 0, 0)) and rs.last.answer.status == "page"
    and rs.last.answer.gaps.map(g => (rsCauses(g), g.since, g.openStart)) == Set((Set(("log", 2)), 5000, false))
    and rsSaid("s2a") == Set(1)
  run rsNewEntryAtThroughCaseTest =
    rsNewEntryAtThrough.then(rsS2Hears)
      .expect(rs.logRecovery.through == 1 and rsNewEntryHeard and RSRecoveryStartAccepted)
  run rsNewEntryBelowThroughCaseTest =
    rsNewEntryBelowThrough.then(rsS2Hears).expect(rs.logRecovery.through == 2 and rsNewEntryHeard)

  run rsNewEntryBelowThroughCounterexample =
    rsNewEntryBelowThrough.expect(RSRecoveryStart and not(RSRecoveryStartAccepted))


  action rsOneLossNewEntry: bool =
    initProfile("listRestore").then(logRestore(0)).then(tick(1)).then(publish("A")).then(tick(1))
      .then(rsConfirmRecovery)
  run rsOneLossNewEntryCaseTest =
    rsOneLossNewEntry.expect(RSRecoveryStart and log.last == 1 and rs.logRecovery.at == 2 - 2 * MAXAGE)

  run rsOneLossNewEntryFaultControl = rsOneLossNewEntry.expect(not(RSRecoveryStart) and rs.logRecovery.at == 1)
  run rsTwoLossesLaterStartFaultControl = rsNewEntryAtThrough.expect(not(RSRecoveryStart) and rs.logRecovery.at == 2)

  run rsMailboxIdentityWaitsForDrawCaseTest =
    initProfile("readDraw").then(takeBackup).then(mboxRestore).then(reconnect("r1")).then(readIds("r1").fail())
  run rsLogIdentityWaitsForDrawCaseTest =
    initProfile("readDraw").then(logRestore(2)).then(reconnect("r1")).then(readIds("r1").fail())

  action rsRestingOwner: bool =
    initProfile("readDraw").then(rsPass("s1")).then(rsPass("s1")).then(rsPass("s2")).then(rsPass("s2")).then(wk("r1"))
      .then(tick(HOUR)).then(takeBackup).then(mboxRestore).then(tick(2 * HOUR))
  run rsRestingOwnerWaitsForDrawCaseTest = rsRestingOwner.expect(RSDrawFirst and bkt.pat == HOUR)
  run rsRestingOwnerAfterDrawCaseTest =
    rsRestingOwner.then(rsConfirmRecovery).then(tick(HOUR)).expect(RSDrawFirst and bkt.pat == 4 * HOUR)



  run rsTailLossLateStartCounterexample =
    initProfile("readDraw").then(tick(100 * HOUR))
      .expect(lostSince(Set(), Set(69 * HOUR)) <= 10 * HOUR and lostSince(Set(), Set(69 * HOUR, 99 * HOUR)) > 10 * HOUR)

  run rsDrawThenPlaceCaseTest =
    rsPlaceThenLogLost.then(rsConfirmRecovery).then(r1Again).then(wk("r1")).then(rsHears("s1"))
      .expect(RSDrawFirst and RSRecoveryStart and RSGapStart and bkt.plog == log.id and bkt.pat == AGE71 + 100 * HOUR
        and rsHeardStart("s1") == Set((Set(("log", 2)), (0 - MAXAGE) * 5000, false)))

  run rsDrawAfterPlaceMovedFaultControl =
    rsPlaceThenLogLost.then(r1Again).then(wk("r1")).then(rsConfirmRecovery)
      .expect(not(RSRecoveryStart) and rs.logRecovery.at > 4)
  run rsRestingPlaceFaultControl = rsRestingOwner.expect(not(RSDrawFirst))
  run rsCopyBeforeDrawFaultControl =
    initProfile("readDraw").then(takeBackup).then(publish("B")).then(mboxRestore).then(r1Again)
      .then(rsPass("s1")).then(rsPass("s1")).then(rsCopy("s1")).expect(not(RSDrawFirst))
  run rsLogPlaceBeforeDrawFaultControl =
    initProfile("readDraw").then(logRestore(2)).then(r1Again)
      .then(rsPass("s1")).then(rsPass("s1")).then(rsPass("s2")).then(rsPass("s2")).then(wk("r1"))
      .expect(not(RSDrawFirst))

  run rsPlaceBeforeLossDrawFaultControl =
    initProfile("readDraw").then(takeBackup).then(tick(4)).then(publish("B"))
      .then(rsPass("s1")).then(rsPass("s1")).then(rsCopy("s1"))
      .then(tick(AGE71 - 4)).then(mboxRestore).then(bucketLoss).then(tick(100 * HOUR))
      .then(reconnect("r1")).then(readIds("r1")).then(takeover("r1")).then(rsConfirmRecovery)
      .expect(not(RSRecoveryStart))

  action rsNonemptyBackup: bool =
    initProfile("readClip").then(tick(4)).then(publish("B")).then(publish("B"))
      .then(rsPass("s1")).then(rsPass("s1")).then(rsCopy("s1"))
      .then(rsPass("s2")).then(rsPass("s2")).then(rsCopy("s2")).then(wk("r1")).then(takeBackup)
  run rsNonemptyMailboxSinceLiteralCaseTest =
    rsNonemptyBackup.then(tick(4)).then(rsRestoreMailbox).then(tick(4)).then(rsMail("r1", "s1a", 1))
      .expect(RSGapStart and rs.last.answer.gaps.map(g => (g.since, g.openStart)) == Set((4 * 5000, false)))

  run rsClipKeepsOldLogCaseTest =
    rsNonemptyBackup.then(rsCopy("s1")).then(wk("r1")).then(rsMail("r1", "s1a", 1))
      .then(rsReceipt("r1", "s1a", 2, Map("s1" -> rsPlaceOf(copyAt(3)))))
      .then(rsRestoreMailbox).then(rsMail("r1", "s1a", 3))
      .expect(RSClipKeepsLog and RSThroughOwnNumber
        and rs.records.get("s1").place == { seq: 2, logId: 1, logSeq: 4 }
        and rs.last.answer.through.get("s1") == { seq: 2, logId: 1, logSeq: 4 })

  run rsClipKeepsOthersLogCaseTest =
    rsNonemptyBackup.then(rsCopy("s1")).then(wk("r1")).then(rsAdoptS1).then(rsMail("r1", "s2a", 1))
      .then(rsReceipt("r1", "s2a", 2, Map("s1" -> rsPlaceOf(copyAt(3)))))
      .then(rsRestoreMailbox).then(rsMail("r1", "s2a", 3))
      .expect(RSClipKeepsLog and RSThroughOwnNumber
        and rs.records.get("s1").othersPlace == { seq: 2, logId: 1, logSeq: 4 }
        and rs.last.answer.through.get("s1") == { seq: 2, logId: 1, logSeq: 4 })


  run rsFirstReaderHighestCaseTest =
    rsTwoCopies.then(rsMail("r1", "s1a", 1)).then(rsReceipt("r1", "s1a", 2, Map("s1" -> rsPlaceOf(copyAt(2)))))
      .then(rsAdoptS1).then(rsMail("r1", "s2a", 3))
      .then(rsReceipt("r1", "s2a", 4, Map("s1" -> rsPlaceOf(copyAt(1)))))
      .expect(RSReaderStartsAtHighest and rs.records.get("s1").othersPlace == rsPlaceOf(copyAt(2)))



  action rsReadBeforeRow: bool =
    initProfile("readMail").then(takeBackup).then(rsRestoreMailbox).then(r1Again)
      .then(publish("B")).then(publish("B"))
      .then(rsPass("s1")).then(rsPass("s1")).then(rsCopy("s1")).then(rsCopy("s1"))
      .then(rsPass("s2")).then(rsPass("s2")).then(rsCopy("s2")).then(rsCopy("s2")).then(wk("r1"))
      .then(rsAdoptS1).then(publish("B")).then(rsPass("s2")).then(rsCopy("s2")).then(tick(MIN))
      .then(rsMail("r2", "s2a", 1)).then(rsMailOn("r2", "s2a", 2)).then(rsMailOn("r2", "s2a", 3))
  action rsEarlyReceipt: bool =
    rsReceiptRequest("r2", "s2a", 4, mbox.id, rs.programs.get("s2a").places, { logId: 1, logSeq: 6, messageId: 6 },
      rs.programs.get("s2a").gaps, Set()).then(rsAnswer("r2", "s2a", "receipt"))
  run rsAboveRowWritesNothingCaseTest =
    rsReadBeforeRow.then(rsEarlyReceipt)
      .expect(RSAboveRowWritesNothing and rs.last.answer.status == "unavailable" and rs.last.answer.retryAfterMs > 0
        and rs.last.request.places.get("s2").seq == 5 and rs.last.request.gaps.size() == 2
        and rs.records.get("s2").handled == RSHANDLED
        and SESSIONS.forall(s => rs.records.get(s).place == RSZERO and rs.records.get(s).othersPlace == RSZERO
          and rs.records.get(s).gaps.size() == 1))

  run rsAboveRowThenWrittenCaseTest =
    rsReadBeforeRow.then(rsEarlyReceipt).then(wk("r1")).then(rsEarlyReceipt)
      .expect(rs.last.answer.status == "success" and rs.records.get("s2").handled.messageId == 6
        and rs.records.get("s2").place == rsPlaceOf(copyAt(5))
        and rs.records.get("s1").othersPlace == rsPlaceOf(copyAt(2))
        and SESSIONS.forall(s => rs.records.get(s).gaps == Set()))


  run rsRestoredHandoverStillReadCaseTest =
    rsTwoCopiesIn("readLog").then(rsAdoptS1).then(logRestore(4)).then(rsConfirmRecovery).then(rsMail("r1", "s2a", 1))
      .expect(RSRestoredPredecessorRead and rs.last.answer.through.keys().contains("s1"))
  run rsRefusedMailKeepsGapCounterCaseTest =
    rsBothRestored.then(rsConfirmMailboxes).then(rsMail("r1", "s1a", 1))
      .expect(rs.last.answer.status == "unavailable" and rs.nextGapId == 1
        and rs.records.get("s1") == rsRecordAt(1))
  run rsRefusedReceiptKeepsGapCounterCaseTest =
    rsTwoCopiesIn("readTwice").then(rsMail("r1", "s1a", 1)).then(takeBackup)
      .then(logRestore(4)).then(mboxRestore).then(rsConfirmLog)
      .then(rsReceipt("r2", "s1a", 2, Map()))
      .expect(rs.last.answer.status == "unavailable" and rs.nextGapId == 1
        and rs.records.get("s1") == rsRecordAt(1))
  run rsUnsettledHeartbeatKeepsGapCounterCaseTest =
    initProfile("readLogList").then(logRestore(1))
      .then(rsHeartbeat("r1", 1, "s2", false, true))
      .expect(rs.nextGapId == 1 and rs.records.get("s2") == rsRecordAt(1)
        and rs.beats.forall(x => x.word == "stands" and not(x.mail) and not(x.gaps)))
  run rsOnlyLogConfirmationAllowsListCaseTest =
    initProfile("repairLists").then(takeBackup).then(mboxRestore)
      .then(rsListRead("r1", "s1a", Set("A"))).then(rsListStore("r1", "s1a"))
      .expect(rsLastEntry("s1").topics == Set("A") and RSListRestsOnNewest)


  action rsMailRead(r: str, p: str, id: int): bool =
    rsMailPublish(p, id, 0, Map(), 0).then(rsTake(r, p, "mail")).then(rsRead(r, p, "mail"))
  run rsRefusedReadKeepsNoProposalCaseTest =
    rsBothRestored.then(rsConfirmMailboxes).then(rsMailRead("r1", "s1a", 1))
      .expect(rs.calls.get(("r1", "s1a", "mail")).answer.status == "unavailable"
        and rs.calls.get(("r1", "s1a", "mail")).snapshots.keys() == Set("s1")
        and rs.calls.get(("r1", "s1a", "mail")).proposals == Map())
  run rsFullPageKeepsNoProposalCaseTest =
    rsFullApart.then(mboxRestore).then(rsConfirmRecovery).then(rsMailRead("r1", "s1a", 3))
      .expect(rs.calls.get(("r1", "s1a", "mail")).answer.status == "page"
        and rs.calls.get(("r1", "s1a", "mail")).proposals == Map())


  action rsLogUnconfirmed: bool = initProfile("repairLists").then(logRestore(2))
  run rsListReadWaitsForLogCaseTest = rsLogUnconfirmed.then(rsListRead("r1", "s1a", Set("A")).fail())
  run rsListStoreWaitsForLogCaseTest =
    initProfile("repairLists").then(rsListRead("r1", "s1a", Set("A"))).then(logRestore(2))
      .then(rsListStore("r1", "s1a").fail())
  run rsFollowWaitsForLogCaseTest = rsLogUnconfirmed.then(follow("s1", Set("A")).fail())
  run rsHandoverWaitsForLogCaseTest =
    rsLogUnconfirmed.then(rsProgramStops("s1a")).then(rsProgramStops("s1b")).then(rsAdopt("s1", "s2").fail())
  run rsListWritesAfterConfirmationCaseTest =
    rsLogUnconfirmed.then(rsConfirmLog).then(rsListRead("r1", "s1a", Set("A"))).then(rsListStore("r1", "s1a"))
      .then(follow("s1", Set("B"))).then(rsAdoptS1)
      .expect(rsLastEntry("s1").topic == "s2" and rsLastEntry("s1").topics == Set("B"))

  run rsGiveAgainWaitsForMailboxCaseTest = rsHandledThenRestored.then(rsGiveAgain("s1", 3).fail())

  run rsGiveAgainAfterConfirmationCaseTest =
    initProfile("readMail").then(publish("B")).then(rsPass("s1")).then(rsPass("s1")).then(rsCopy("s1")).then(wk("r1"))
      .then(rsMail("r1", "s1a", 1)).then(rsReceipt("r1", "s1a", 2, Map("s1" -> rsPlaceOf(copyAt(1)))))
      .then(takeBackup).then(mboxRestore).then(rsConfirmMailboxes).then(rsMail("r2", "s1a", 3))
      .then(rsGiveAgain("s1", 4))
      .expect(rs.records.get("s1").mailboxId == mbox.id and rs.records.get("s1").place.seq == 1
        and rs.records.get("s1").givenAgain.mailboxId == mbox.id and rs.records.get("s1").givenAgain.to == 1)


  run rsGiveAgainCutsOldRecordCaseTest =
    initProfile("readMail").then(publish("B")).then(publish("B"))
      .then(rsPass("s1")).then(rsPass("s1")).then(rsCopy("s1")).then(wk("r1")).then(takeBackup)
      .then(rsCopy("s1")).then(wk("r1")).then(rsMail("r1", "s1a", 1))
      .then(rsReceipt("r1", "s1a", 2, Map("s1" -> rsPlaceOf(copyAt(2))))).then(mboxRestore).then(rsConfirmRecovery)
      .then(rsGiveAgain("s1", 3))
      .expect(RSGivenAgainFits and RSGapStart and rs.records.get("s1").mailboxId == mbox.id
        and rs.records.get("s1").place.seq == 1 and rs.records.get("s1").givenAgain.to == 1
        and rs.records.get("s1").gaps.map(rsCauses) == Set(Set(("mailbox", 2))))

  run rsGiveAgainNothingLeftCaseTest =
    rsHandledThenRestored.then(rsConfirmRecovery)
      .expect(rsGiveAgainAnswer("s1", 3) == "nothing" and rs.records.get("s1").mailboxId == 1)
  run rsGiveAgainNothingWritesNothingCaseTest =
    rsHandledThenRestored.then(rsConfirmRecovery).then(rsGiveAgain("s1", 3).fail())

  action rsHandledInFullRecord: bool =
    initProfile("readFull").then(publish("B")).then(rsPass("s1")).then(rsPass("s1")).then(rsCopy("s1")).then(wk("r1"))
      .then(rsMail("r1", "s1a", 1)).then(rsReceipt("r1", "s1a", 2, Map("s1" -> rsPlaceOf(copyAt(1)))))
      .then(takeBackup)
      .then(logRestore(3)).then(rsConfirmRecovery).then(rsMail("r1", "s1a", 3))
      .then(mboxRestore).then(rsConfirmRecovery).then(rsMail("r1", "s1a", 4))
      .then(mboxRestore).then(rsConfirmRecovery)
  run rsGiveAgainNoRoomCaseTest =
    rsHandledInFullRecord
      .expect(rsGiveAgainAnswer("s1", 9) == "unavailable" and rs.records.get("s1").place.seq == 1
        and allowed("giveAgain"))
  run rsGiveAgainNoRoomWritesNothingCaseTest = rsHandledInFullRecord.then(rsGiveAgain("s1", 9).fail())

  run rsGiveAgainNothingWithoutRoomCaseTest =
    rsFullApart.then(mboxRestore).then(rsConfirmRecovery).expect(rsGiveAgainAnswer("s1", 9) == "nothing")

  action rsHandledThenReplaced: bool =
    rsTwoCopies.then(rsMail("r1", "s1a", 1)).then(rsReceipt("r1", "s1a", 2, Map("s1" -> rsPlaceOf(copyAt(2)))))
      .then(rsAdoptS1)
  run rsGiveAgainOfReplacedCaseTest =
    rsHandledThenReplaced
      .expect(rsGiveAgainAnswer("s1", 3) == "replaced" and rs.records.get("s1").place.seq == 2
        and allowed("giveAgain"))
  run rsGiveAgainOfReplacedWritesNothingCaseTest = rsHandledThenReplaced.then(rsGiveAgain("s1", 3).fail())


  action rsGivenAgainWithGap: bool =
    initProfile("readMail").then(publish("B")).then(rsPass("s2")).then(rsPass("s2")).then(rsCopy("s2")).then(wk("r1"))
      .then(rsMail("r1", "s2a", 1)).then(rsReceipt("r1", "s2a", 2, Map("s2" -> rsPlaceOf(copyAt(1)))))
      .then(takeBackup).then(rsAdoptS1).then(rsRestoreMailbox).then(rsGiveAgain("s2", 3))

  run rsGivenAgainPassesWaitingGapCaseTest =
    rsGivenAgainWithGap.then(rsMail("r2", "s2a", 4))
      .expect(RSPageCut and RSGivenAgainGoesOut and RSPredecessorBeforeOwn and rs.records.get("s2").gaps.size() == 1
        and rs.last.answer.gaps == rs.records.get("s1").gaps
        and not(rs.last.answer.through.keys().contains("s2")) and rs.last.answer.retryAfterMs > 0
        and rs.last.answer.givenAgain.length() == 1 and rs.last.answer.givenAgain[0].session == "s2")
  run rsGivenAgainAfterMinuteCaseTest =
    rsGivenAgainWithGap.then(tick(MIN)).then(rsMail("r2", "s2a", 4))
      .expect(RSPageCut and rs.records.get("s2").gaps.subseteq(rs.last.answer.gaps)
        and rs.last.answer.givenAgain.length() == 1 and rs.last.answer.givenAgain[0].session == "s2")

  run rsGivenAgainPassesCutGapCaseTest =
    initProfile("readFull").then(publish("B"))
      .then(rsPass("s1")).then(rsPass("s1")).then(rsCopy("s1")).then(rsPass("s2")).then(rsPass("s2")).then(rsCopy("s2"))
      .then(wk("r1")).then(rsMail("r1", "s2a", 1)).then(rsReceipt("r1", "s2a", 2, Map("s2" -> rsPlaceOf(copyAt(2)))))
      .then(rsGiveAgain("s2", 3))
      .then(logRestore(3)).then(rsConfirmRecovery).then(rsMail("r1", "s2a", 4))
      .then(logRestore(3)).then(rsConfirmRecovery).then(rsMail("r1", "s2a", 5))
      .then(rsAdoptS1).then(tick(MIN)).then(rsMail("r1", "s2a", 6))
      .expect(RSGapLimit and RSPageCut and RSPageEnds and RSGivenAgainGoesOut and rs.last.answer.gaps.size() == 2
        and rsGapsLeft(rs.last.answer, "s2").size() == 1
        and rs.last.answer.copies.length() == 1 and rs.last.answer.copies[0].session == "s1"
        and rs.last.answer.givenAgain.length() == 1 and rs.last.answer.givenAgain[0].seq == 2)

  run rsFullPageGivesNothingAgainCaseTest =
    initProfile("readFull").then(publish("B")).then(rsPass("s1")).then(rsPass("s1")).then(rsCopy("s1")).then(wk("r1"))
      .then(rsMail("r1", "s1a", 1)).then(rsReceipt("r1", "s1a", 2, Map("s1" -> rsPlaceOf(copyAt(1)))))
      .then(rsGiveAgain("s1", 3)).then(takeBackup)
      .then(logRestore(3)).then(rsConfirmRecovery).then(rsMail("r1", "s1a", 4))
      .then(mboxRestore).then(rsConfirmRecovery).then(rsMail("r1", "s1a", 5))
      .then(mboxRestore).then(rsConfirmRecovery).then(rsMail("r1", "s1a", 6))
      .expect(RSGapLimit and rs.last.answer.gapsFull and rs.last.answer.through == Map()
        and rs.last.answer.gaps.size() == 2 and rs.records.get("s1").givenAgain.givenAt > 0
        and rs.last.answer.givenAgain == [])

  run rsGivenAgainLowestFirstCaseTest =
    initProfile("readFull").then(publish("B"))
      .then(rsPass("s2")).then(rsPass("s2")).then(rsCopy("s2")).then(rsPass("s1")).then(rsPass("s1")).then(rsCopy("s1"))
      .then(wk("r1")).then(rsMail("r1", "s1a", 1)).then(rsReceipt("r1", "s1a", 2, Map("s1" -> rsPlaceOf(copyAt(2)))))
      .then(rsMail("r1", "s2a", 3)).then(rsReceipt("r1", "s2a", 4, Map("s2" -> rsPlaceOf(copyAt(1)))))
      .then(rsGiveAgain("s1", 5)).then(rsGiveAgain("s2", 6)).then(rsAdoptS1).then(rsMail("r1", "s2a", 7))
      .expect(RSGivenAgainGoesOut and rs.records.get("s1").givenAgain.givenAt > 0
        and rs.last.answer.givenAgain.length() == 1 and rs.last.answer.givenAgain[0].seq == 1)

  run rsGivenAgainLimitCaseTest =
    rsTwoCopies.then(rsMail("r1", "s1a", 1)).then(rsReceipt("r1", "s1a", 2, Map("s1" -> rsPlaceOf(copyAt(2)))))
      .then(rsGiveAgain("s1", 3)).then(rsMail("r2", "s1a", 4))
      .expect(RSGivenAgainGoesOut and rs.records.get("s1").givenAgain.to == 2
        and rs.last.answer.givenAgain.length() == 1 and rs.last.answer.givenAgain[0].seq == 1)

  action rsGivenAgainBesideTwo: bool =
    initProfile("readMail").then(publish("B")).then(rsPass("s1")).then(rsPass("s1")).then(rsCopy("s1")).then(wk("r1"))
      .then(rsMail("r1", "s1a", 1)).then(rsReceipt("r1", "s1a", 2, Map("s1" -> rsPlaceOf(copyAt(1)))))
      .then(rsGiveAgain("s1", 3)).then(publish("B")).then(publish("B")).then(rsCopy("s1")).then(rsCopy("s1"))
      .then(wk("r1")).then(rsMail("r1", "s1a", 4))
  run rsGivenAgainNoRoomCaseTest =
    rsGivenAgainBesideTwo
      .expect(RSGivenAgainGoesOut and rs.last.answer.copies.length() == 2 and rs.last.answer.givenAgain == [])
  run rsGivenAgainThenRoomCaseTest =
    rsGivenAgainBesideTwo.then(rsReceipt("r1", "s1a", 5, Map("s1" -> rsPlaceOf(copyAt(3)))))
      .then(rsMail("r1", "s1a", 6))
      .expect(RSGivenAgainGoesOut and rs.last.answer.copies == [] and rs.last.answer.givenAgain.length() == 1
        and rs.last.answer.givenAgain[0].seq == 1)

  run rsGivenAgainStopsAtUnjudgedCaseTest =
    initProfile("readMail").then(publish("A")).then(publish("B"))
      .then(rsPass("s1")).then(rsPass("s1")).then(rsCopy("s1")).then(rsCopy("s1")).then(wk("r1"))
      .then(rsMail("r1", "s1a", 1)).then(rsReceipt("r1", "s1a", 2, Map("s1" -> rsPlaceOf(copyAt(2)))))
      .then(rsGiveAgain("s1", 3)).then(rsCrash("r1")).then(rsRestart("r1", true)).then(rsMail("r1", "s1a", 4))
      .expect(RSGivenAgainGoesOut and rs.last.answer.status == "page"
        and rs.records.get("s1").givenAgain.givenAt > 0 and rs.last.answer.givenAgain == [])

  run rsGivenAgainPassesLostCopyCaseTest =
    rsTwoCopiesIn("readFull").then(rsMail("r1", "s1a", 1))
      .then(rsReceipt("r1", "s1a", 2, Map("s1" -> rsPlaceOf(copyAt(2))))).then(rsGiveAgain("s1", 3)).then(loseCopy(1))
      .then(rsMail("r1", "s1a", 4))
      .expect(RSGivenAgainGoesOut and rs.last.answer.givenAgain.length() == 1
        and rs.last.answer.givenAgain[0].seq == 2)


  action rsStartAfterBucketLoss: bool =
    initProfile("readBucket").then(publish("A")).then(follow("s1", Set("A"))).then(tick(MAXAGE)).then(ageLog)
      .then(bucketLoss).then(reconnect("r1")).then(readIds("r1")).then(readList("r1", false)).then(takeover("r1"))


  run rsListMissingAfterBucketLossCaseTest =
    rsStartAfterBucketLoss.then(rsCopy("s1")).then(rsPass("s2")).then(rsCopy("s2"))
      .expect(GapEntryCaused and bkt.bid == 2 and bkt.began == (1, 1)
        and copiesOf("s1").map(c => (c.reason, c.gapTo)) == Set(("list_missing", 3))
        and copiesOf("s2").map(c => (c.seq, c.gapTo)) == Set((3, 0)))

  run rsNoTimeOfEndedEntryCaseTest = rsStartAfterBucketLoss.expect(bkt.pseq == 1 and bkt.logAt == -1)
  run rsTimeOfEndedEntryFaultControl = rsStartAfterBucketLoss.expect(bkt.logAt >= 0)

  run rsEntryAfterBucketLossFaultControl =
    rsStartAfterBucketLoss.then(rsCopy("s2")).expect(not(GapEntryCaused))

  run rsSkippedMessageStaysToldCaseTest =
    initProfile("readBucket").then(publish("B")).then(follow("s1", Set("A"))).then(tick(MAXAGE)).then(ageLog)
      .then(bucketLoss).then(reconnect("r1")).then(readIds("r1")).then(readList("r1", false)).then(takeover("r1"))
      .then(rsCopy("s1")).then(rsPass("s1"))
      .then(rsPass("s2")).then(rsCopy("s2")).then(rsPass("s2")).then(wk("r1")).then(rsConnectAt("r1", true, 0))
      .then(rsHeartbeat("r1", rs.replicas.get("r1").connection, "s1", true, true))
      .then(all { rs.beats.size() == 1, nondet x = rs.beats.oneOf() rsBeatAnswer(x) })
      .expect(AtLeastOnce and GapEntryCaused and bkt.pseq == 4 and not(ghost.unanswered.contains("s1")))

  run rsListMissingAtLookCaseTest =
    initProfile("readBucket").then(publish("B")).then(follow("s1", Set("A"))).then(tick(MAXAGE)).then(ageLog)
      .then(reconnect("r1")).then(readIds("r1")).then(rsCopy("s1"))
      .expect(GapEntryCaused and copiesOf("s1").map(c => (c.reason, c.gapTo)) == Set(("list_missing", 3)))

  run rsCutStretchEndsCaseTest =
    rsCopyAfterBackup.then(wk("r1")).then(rsMail("r1", "s1a", 1))
      .then(rsReceipt("r1", "s1a", 2, Map("s1" -> rsPlaceOf(copyAt(1))))).then(rsGiveAgain("s1", 3))
      .then(rsRestoreMailbox).then(rsMail("r1", "s1a", 4))
      .expect(rs.records.get("s1").mailboxId == mbox.id and rs.records.get("s1").givenAgain == RSGIVEN)

  run rsEmptyGivenAgainEndsNothingCaseTest =
    rsTwoCopies.then(rsMail("r1", "s1a", 1)).then(rsReceipt("r1", "s1a", 2, Map("s1" -> rsPlaceOf(copyAt(2)))))
      .then(rsGiveAgain("s1", 3)).then(rsMail("r2", "s1a", 4))
      .then(rsReceiptRequest("r2", "s1a", 5, mbox.id, Map(), RSHANDLED, Set(), Set()))
      .then(rsAnswer("r2", "s1a", "receipt"))
      .expect(rs.last.answer.status == "success" and rs.records.get("s1").givenAgain.givenAt > 0
        and rs.records.get("s1").givenAgain.next == 1)

  run rsUnsettledListReadFaultControl =
    initProfile("repairLists").then(logRestore(2))
      .then(rsListRead("r1", "s1a", Set("A")))
      .expect(not(rs.logRecovery.ready))
  run rsUnsettledListStoreFaultControl =
    initProfile("repairLists").then(rsListRead("r1", "s1a", Set("A"))).then(logRestore(2))
      .then(rsListStore("r1", "s1a"))
      .expect(not(rs.logRecovery.ready))
  run rsUnsettledHandoverFaultControl =
    initProfile("readLog").then(logRestore(2)).then(rsAdoptS1)
      .expect(not(rs.logRecovery.ready) and rsLastEntry("s1").topic == "s2")
  run rsUnsettledFollowFaultControl =
    rsLogUnconfirmed.then(follow("s1", Set("A")))
      .expect(not(rs.logRecovery.ready) and rsLastEntry("s1").topics == Set("A"))

  run rsUnsettledGiveAgainFaultControl =
    rsHandledThenRestored.then(rsGiveAgain("s1", 3))
      .expect(not(rs.mailboxRecovery.ready) and rs.records.get("s1").givenAgain.mailboxId == mbox.id
        and rs.records.get("s1").givenAgain.to > rs.mailboxRecovery.through)




  action rsListStep(r: str, k: str): bool =
    val stage = rs.lists.get((r, k)).stage
    if (stage == "look") rsListLook(r, k)
    else if (stage == "note") rsListNote(r, k)
    else if (stage == "presence") rsListPresence(r, k, true)
    else if (stage == "put") rsListPut(r, k)
    else if (stage == "send") rsListSend(r, k)
    else if (stage == "sent") all {
      rs.sends.filter(x => x.key == k and x.replica == r) != Set(),
      nondet x = rs.sends.filter(x => x.key == k and x.replica == r).oneOf()
      if (x.stage == "out") rsListLand(x) else rsListHear(x),
    }
    else unchangedAll
  action rsListFour(r: str, k: str): bool =
    rsListStep(r, k).then(rsListStep(r, k)).then(rsListStep(r, k)).then(rsListStep(r, k))
  action rsListEight(r: str, k: str): bool = rsListFour(r, k).then(rsListFour(r, k))
  action rsListWork(r: str, k: str): bool =
    rsListEight(r, k).then(rsListEight(r, k)).then(rsListEight(r, k)).then(rsListFour(r, k))
  action rsListBegins(r: str, p: str, id: int, ask: RSListAsk): bool =
    rsListAsk(p, id, ask).then(rsTake(r, p, "list")).then(rsListLook(r, p))
  action rsListMade(r: str, p: str, id: int, ask: RSListAsk): bool =
    rsListBegins(r, p, id, ask).then(rsListWork(r, p)).then(rsListMake(r, p))
  action rsListCall(r: str, p: str, id: int, ask: RSListAsk): bool = rsListMade(r, p, id, ask).then(rsReply(p, "list"))
  def rsHostOf(p: str): RSHost = rs.programs.get(p).host
  def rsLeavesOut(p: str, topic: str): RSListAsk = { ...NOASK, base: rsHostOf(p).base, remove: Set(topic) }
  def rsSignsOn(p: str): RSListAsk = { ...NOASK, start: true, base: rsHostOf(p).base }
  def rsSendsWhole(p: str): RSListAsk =
    { ...NOASK, start: true, whole: true, base: rsHostOf(p).base, add: rsWholeTopics(rsHostOf(p)),
      lastWrite: rs.programs.get(p).lastWrite }
  def rsEndsItself(p: str): RSListAsk = { ...NOASK, ends: true, base: rsHostOf(p).base }

  action rsListAtThree(profile: str): bool =
    initProfile(profile)
      .then(rsListCall("r1", "s1a", 1, { ...NOASK, base: { logId: 1, seq: 1, write: 1 }, remove: Set("B") }))
  run rsListStoredCaseTest =
    rsListAtThree("listChange").expect(rsListChecks and rs.last.answer.status == "stored" and log.last == 3
      and rsLastEntry("s1").topics == Set("A") and rsHostOf("s1a").base.seq == 3
      and rs.copies.get("s1").writing.why == "" and rs.last.answer.gaps == Set())
  run rsListWhileWritingCaseTest =
    initProfile("listChange").then(rsListBegins("r1", "s1a", 1, rsLeavesOut("s1a", "B"))).then(rsListStep("r1", "s1a"))
      .then(rsListCall("r2", "s1b", 2, rsLeavesOut("s1b", "A")))
      .expect(rsListChecks and rs.last.answer.status == "unavailable" and log.last == 2)

  run rsListTakenUpCaseTest =
    initProfile("listChange").then(rsListBegins("r1", "s1a", 1, rsLeavesOut("s1a", "B"))).then(rsListFour("r1", "s1a"))
      .then(rsCrash("r1")).then(tick(RSTAKEUP)).then(rsListCall("r2", "s1b", 2, rsLeavesOut("s1b", "A")))
      .expect(rsListChecks and rs.last.answer.status == "changed" and rs.last.answer.list.entry.topics == Set("A")
        and log.last == 3 and rs.copies.get("s1").newest.seq == 3)

  run rsListUnheardCaseTest =
    initProfile("listChange").then(rsListBegins("r1", "s1a", 1, rsLeavesOut("s1a", "B"))).then(rsListFour("r1", "s1a"))
      .then(all { rs.sends.size() == 1, nondet x = rs.sends.oneOf() rsListUnheard(x) })
      .then(rsListWork("r1", "s1a")).then(rsListMake("r1", "s1a"))
      .expect(rsListChecks and rs.last.answer.status == "stored" and log.last == 3)
  run rsListCopyConditionCaseTest =
    initProfile("listChange").then(rsListBegins("r1", "s1a", 1, rsLeavesOut("s1a", "B")))
      .then(rsListBegins("r2", "s1b", 2, rsLeavesOut("s1b", "A")))
      .then(rsListStep("r1", "s1a")).then(rsListStep("r2", "s1b"))
      .expect(rs.copies.get("s1").writing.entry.topics == Set("A") and rs.lists.get(("r2", "s1b")).owns == 0)

  run rsMailWaitsForListCaseTest =
    initProfile("listChange").then(rsListBegins("r1", "s1a", 1, rsLeavesOut("s1a", "B"))).then(rsListStep("r1", "s1a"))
      .then(rsMail("r2", "s1b", 2)).expect(rs.last.answer.status == "unavailable")
  run rsReceiptPassesListCaseTest =
    initProfile("listChange").then(rsMail("r2", "s1b", 1))
      .then(rsListBegins("r1", "s1a", 2, rsLeavesOut("s1a", "B"))).then(rsListStep("r1", "s1a"))
      .then(rsReceipt("r2", "s1b", 3, Map())).expect(rs.last.answer.status == "success")

  action rsSignsOnAfterRenewal: bool =
    rsListAtThree("listChange").then(rsListOpen("r1", "s1", true)).then(rsListWork("r1", "s1"))
      .then(rsListGiveUp("r1", "s1")).then(rsListCall("r1", "s1b", 2, rsSignsOn("s1a")))
  run rsListRenewedCaseTest =
    rsSignsOnAfterRenewal.expect(rsListChecks and rs.last.answer.status == "stored"
      and log.last == 5 and rs.last.answer.gaps == Set())

  action rsListEndLost: bool = rsListAtThree("listLoss").then(logCut(2))
  run rsListWaitsForLogCaseTest =
    rsListEndLost.then(rsListCall("r1", "s1a", 2, rsSignsOn("s1a")))
      .expect(rsListChecks and rs.last.answer.status == "unavailable" and log.last == 2)

  action rsListCutInRenewal: bool =
    rsListAtThree("listLoss").then(rsListOpen("r1", "s1", true))
      .then(rsListStep("r1", "s1")).then(rsListStep("r1", "s1")).then(logCut(2)).then(rsListWork("r1", "s1"))
  run rsListBackAboveCopyCaseTest =
    rsListCutInRenewal.expect(log.last == 2 and rs.copies.get("s1").newest.seq == 3)


  action rsListBack: bool =
    rsListEndLost.then(publish("A")).then(rsListCall("r1", "s1a", 2, rsSignsOn("s1a")))
  run rsListGoesBackCaseTest =
    rsListBack.expect(rsListChecks and RSGapHasCause and RSGapStart and rs.last.answer.status == "unavailable"
      and rs.copies.get("s1").newest.seq == 4 and rsLastEntry("s1").topics == Set("A")
      and rs.records.get("s1").gaps.size() == 1)


  action rsRenewalLost: bool =
    rsListAtThree("listLoss").then(rsListOpen("r1", "s1", true)).then(rsListWork("r1", "s1"))
      .then(rsListGiveUp("r1", "s1")).then(logCut(3)).then(publish("A"))
      .then(rsListCall("r1", "s1a", 2, rsSignsOn("s1a")))
  run rsRenewedListBackCaseTest =
    rsRenewalLost.then(rsListCall("r1", "s1a", 3, rsSignsOn("s1a")))
      .expect(rsListChecks and ent(5).fw == 5 and ent(5).firstWrite == ent(3).write
        and rs.last.answer.status == "changed" and rsHostOf("s1a").base.seq == 5
        and rsHostOf("s1a").base.write == ent(3).write)



  action rsPageBeforeListAnswer: bool =
    rsListBack.then(rsListBegins("r1", "s1a", 3, rsSignsOn("s1a"))).then(rsListStep("r1", "s1a"))
      .then(rsMail("r2", "s1a", 4)).then(rsListWork("r1", "s1a")).then(rsListMake("r1", "s1a"))
      .then(rsReply("s1a", "list"))
  run rsHostPageThenListCaseTest =
    rsPageBeforeListAnswer.expect(rsListChecks and RSHostNotices and RSPageGapOnce
      and rs.last.answer.status == "changed" and rs.last.answer.gaps.size() == 1 and rsSaid("s1a") == Set(2))


  run rsHostPageThenNewGapCaseTest =
    rsListBack.then(rsMail("r1", "s1a", 3)).then(rsListCall("r1", "s1a", 4, rsSignsOn("s1a")))
      .expect(rsListChecks and RSHostNotices and RSGapHasCause and rs.last.answer.status == "changed"
        and rs.last.answer.gaps.size() == 1 and rsSaid("s1a") == Set(1) and rsg.heard.length() == 2)

  action rsListThenPage: bool =
    rsListBack.then(rsListCall("r1", "s1a", 3, rsSignsOn("s1a"))).then(rsMail("r1", "s1a", 4))
  run rsHostListThenPageCaseTest =
    rsListThenPage.expect(rsListChecks and RSHostNotices and RSPageGapOnce and rsHostOf("s1a").base.seq == 4
        and rs.last.answer.gaps == rs.records.get("s1").gaps and rsSaid("s1a") == Set(1))

  run rsHostAnswerLostThenAgainCaseTest =
    rsListBack.then(rsListMade("r1", "s1a", 3, rsSignsOn("s1a"))).then(rsGiveUp("s1a", "list"))
      .then(rsMail("r1", "s1a", 4)).then(rsListCall("r1", "s1a", 5, rsSignsOn("s1a")))
      .expect(rsListChecks and RSHostNotices and RSGapHasCause and RSLossKept and rsHostOf("s1a").base.seq == 4
        and rs.last.answer.gaps.size() == 1 and rsg.heard.length() == 2)

  action rsListLostInBoth: bool = rsListAtThree("listLoss").then(rsRecordCut(0)).then(logCut(2)).then(publish("A"))
  action rsWholeWanted: bool = rsListLostInBoth.then(rsListCall("r1", "s1a", 2, rsSignsOn("s1a")))
  run rsWholeWantedCaseTest =
    rsWholeWanted.expect(rsListChecks and rs.last.answer.status == "no_list" and rs.copies.get("s1").whole.on
      and rs.copies.get("s1").whole.above == 3 and rs.records.get("s1").gaps.size() == 1 and log.last == 3)
  run rsWholeStoredCaseTest =
    rsWholeWanted.then(rsListCall("r1", "s1a", 3, rsSendsWhole("s1a")))
      .expect(rsListChecks and RSGapHasCause and rs.last.answer.status == "stored"
        and rsLastEntry("s1").topics == Set("A") and rs.last.answer.gaps.size() == 1
        and not(rs.copies.get("s1").whole.on))

  action rsWholeAcrossLogs: bool =
    rsListAtThree("listRestore").then(rsRecordCut(0)).then(logCut(2)).then(publish("A"))
      .then(rsListCall("r1", "s1a", 2, rsSignsOn("s1a")))
      .then(logRestore(2)).then(rsConfirmRecovery).then(r1Again).then(wk("r1"))
      .then(rsListCall("r1", "s1a", 3, rsSignsOn("s1a")))
  run rsWholeAcrossLogsCaseTest =
    rsWholeAcrossLogs.expect(RSWholeGapBeforeClear and rs.last.answer.status == "no_list"
      and rs.copies.get("s1").whole.on and rs.copies.get("s1").whole.every and rs.copies.get("s1").whole.above == 0)

  action rsHigherNumber: bool =
    rsListAtThree("listLoss").then(rsRecordCut(0)).then(logCut(2))
      .then(rsListCall("r1", "s1b", 2, rsLeavesOut("s1b", "A")))
      .then(rsListCall("r1", "s1b", 3, { ...NOASK, base: rsHostOf("s1b").base, add: Set("A") }))
      .then(rsListCall("r1", "s1a", 4, rsSignsOn("s1a")))
  run rsListHigherNumberCaseTest =
    rsHigherNumber.expect(rsListChecks and rs.last.answer.status == "changed" and rs.last.answer.gaps.size() == 1
      and rs.copies.get("s1").newest.seq == 4)

  action rsEndedAfterLoss: bool =
    rsListAtThree("listLoss").then(rsRecordCut(0)).then(logCut(2))
      .then(rsListCall("r1", "s1b", 2, { ...NOASK, ends: true, base: rsHostOf("s1b").base }))
      .then(rsListCall("r1", "s1a", 3, rsSignsOn("s1a")))
  run rsEndedAfterLossCaseTest =
    rsEndedAfterLoss.expect(rs.last.answer.status == "no_list" and rs.records.get("s1").gaps.size() == 1)


  action rsLandsSentAt(at: int): bool = all {
    rs.sends.exists(x => x.sentAt == at and x.stage == "out"),
    nondet x = rs.sends.filter(y => y.sentAt == at and y.stage == "out").oneOf() rsListLand(x),
  }
  action rsHearsSentAt(at: int): bool = all {
    rs.sends.exists(x => x.sentAt == at and x.stage == "stored"),
    nondet x = rs.sends.filter(y => y.sentAt == at and y.stage == "stored").oneOf() rsListHear(x),
  }
  action rsOldSendLands: bool =
    initProfile("listLoss").then(rsListBegins("r1", "s1a", 1, rsLeavesOut("s1a", "B")))
      .then(rsListStep("r1", "s1a")).then(rsListStep("r1", "s1a")).then(rsListStep("r1", "s1a"))
      .then(all { rs.sends.size() == 1, nondet x = rs.sends.oneOf() rsListUnheard(x) }).then(tick(1))
      .then(rsListStep("r1", "s1a")).then(rsListStep("r1", "s1a")).then(rsLandsSentAt(1)).then(rsHearsSentAt(1))
      .then(rsListStep("r1", "s1a")).then(rsListStep("r1", "s1a")).then(rsListMake("r1", "s1a"))
      .then(rsReply("s1a", "list"))
      .then(rsListCall("r2", "s1a", 2, { ...NOASK, base: rsHostOf("s1a").base, add: Set("B") }))
      .then(logCut(2)).then(publish("A")).then(publish("A")).then(rsLandsSentAt(0))
      .then(rsListCall("r2", "s1a", 3, rsSignsOn("s1a")))
  run rsOldSendDisplacesNothingCaseTest =
    rsOldSendLands.expect(RSListKeepsAnswered and ent(5).topics == Set("A")
      and rsLastEntry("s1").topics == Set("A", "B"))

  run rsRenewalKeepsWholeCaseTest =
    rsWholeWanted.then(rsListOpen("r1", "s1", true)).then(rsListWork("r1", "s1"))
      .expect(rsListChecks and rs.copies.get("s1").whole.on and log.last == 4)

  action rsSameNumber: bool =
    rsListAtThree("listLoss").then(rsRecordCut(0)).then(logCut(2))
      .then(rsListCall("r1", "s1b", 2, rsLeavesOut("s1b", "A"))).then(rsListCall("r1", "s1a", 3, rsSignsOn("s1a")))
  run rsListSameNumberCaseTest =
    rsSameNumber.expect(rsListChecks and rs.last.answer.status == "changed" and rs.last.answer.gaps.size() == 1
        and rs.last.answer.list.entry.topics == Set("B"))


  action rsBaseLostAfterLook: bool =
    rsListAtThree("listLoss").then(rsListBegins("r1", "s1b", 2, rsSignsOn("s1b"))).then(logCut(0))
      .then(rsListMake("r1", "s1b"))
  run rsBaseLostAfterLookCaseTest =
    rsBaseLostAfterLook.expect(rsListChecks and rs.last.answer.status == "changed" and rs.last.answer.gaps == Set())
  run rsBaseLostNextCallCaseTest =
    rsBaseLostAfterLook.then(rsReply("s1b", "list")).then(publish("A")).then(publish("A")).then(publish("A"))
      .then(rsListCall("r1", "s1b", 3, rsSignsOn("s1b")))
      .expect(rsListChecks and RSGapHasCause and RSGapStart and rs.last.answer.status == "unavailable"
        and rs.records.get("s1").gaps.size() == 1 and rsLastEntry("s1").topics == Set("A"))

  action rsMovedBack: bool =
    initProfile("listStay").then(rsReturns("s1", Set("B"))).then(rsListCall("r1", "s1a", 1, rsSignsOn("s1a")))
  run rsListAfterMoveCaseTest =
    rsMovedBack.expect(rs.last.answer.status == "no_list" and rs.last.answer.gaps == Set() and log.last == 2)
  run rsWholeAfterMoveCaseTest =
    rsMovedBack.then(rsListCall("r1", "s1a", 2, rsSendsWhole("s1a")))
      .expect(rsListChecks and rs.last.answer.status == "stored" and rsLastEntry("s1").topics == Set("B")
        and rsLastEntry("s1").stay == 1)


  run rsListAfterBackupWaitsCaseTest =
    rsListAtThree("listRestore").then(rsRecordsRestore(0)).then(rsListCall("r1", "s1a", 2, rsSignsOn("s1a")))
      .expect(rs.last.answer.status == "unavailable" and rs.copies.get("s1").recordsId == 1 and log.last == 3)

  run rsBaseByNewestWritingFaultControl =
    rsSignsOnAfterRenewal.expect(rs.last.answer.status == "changed" and log.last == 4)
  run rsListGapByIdFaultControl = rsPageBeforeListAnswer.expect(not(RSHostNotices))
  run rsListGapNotSavedFaultControl = rsListThenPage.expect(not(RSHostNotices))
  run rsListNumberOnlyFaultControl = rsSameNumber.expect(not(RSListGapWithBase))
  run rsBaseJudgedAtAnswerFaultControl = rsBaseLostAfterLook.expect(not(RSListGapWithBase))
  run rsHigherListUncheckedFaultControl = rsHigherNumber.expect(not(RSListGapWithBase))
  run rsReadAfterNoListFaultControl =
    rsEndedAfterLoss.expect(rs.last.answer.status == "no_list" and rs.records.get("s1").gaps == Set())
  run rsEveryLostFaultControl = rsWholeAcrossLogs.expect(rs.copies.get("s1").whole.above == 3)
  run rsNewerByPlaceFaultControl = rsOldSendLands.expect(not(RSListKeepsAnswered))
  run rsListBackTooEarlyFaultControl = rsListCutInRenewal.expect(log.last == 3)
  run rsWholeFromSavedFaultControl =
    rsMovedBack.then(rsListCall("r1", "s1a", 2, rsSendsWhole("s1a")))
      .expect(rsLastEntry("s1").topics == Set("A", "B"))
  run rsMailWhileWritingFaultControl =
    initProfile("listChange").then(rsListBegins("r1", "s1a", 1, rsLeavesOut("s1a", "B"))).then(rsListStep("r1", "s1a"))
      .then(rsMail("r2", "s1b", 2)).expect(rs.last.answer.status == "page")
  run rsListWithoutGapFaultControl =
    rsListBack.then(rsListCall("r1", "s1a", 3, rsSignsOn("s1a"))).expect(not(RSListGapWithBase))
  run rsHostSavesAloneFaultControl =
    rsListBack.then(rsListCall("r1", "s1a", 3, rsSignsOn("s1a"))).expect(not(RSHostSavesListAndGap))
  run rsWholeClearedFaultControl =
    rsWholeWanted.then(rsListCall("r1", "s1a", 3, rsSendsWhole("s1a"))).expect(not(RSWholeGapBeforeClear))
  run rsRenewalClearsFaultControl =
    rsWholeWanted.then(rsListOpen("r1", "s1", true)).then(rsListWork("r1", "s1")).expect(not(RSWholeGapBeforeClear))




  action rsEndedThenStarts: bool =
    initProfile("listLate").then(rsListCall("r1", "s1a", 1, rsEndsItself("s1a")))
      .then(rsListCall("r1", "s1a", 2, rsSignsOn("s1a")))

  action rsWholeHangs: bool =
    rsEndedThenStarts.then(rsListAsk("s1a", 3, rsSendsWhole("s1a"))).then(rsTake("r2", "s1a", "list"))
      .then(rsGiveUp("s1a", "list"))

  action rsEndedAgain: bool =
    rsWholeHangs.then(rsListCall("r1", "s1a", 4, rsSendsWhole("s1a")))
      .then(rsListCall("r1", "s1a", 5, rsEndsItself("s1a")))
  action rsHangEnds: bool =
    rsListLook("r2", "s1a").then(rsListWork("r2", "s1a")).then(rsListMake("r2", "s1a"))
  action rsLateAfterEnd: bool = rsEndedAgain.then(rsHangEnds)
  run rsLateWholeAfterEndCaseTest =
    rsLateAfterEnd.expect(rsListChecks and rs.last.answer.status == "no_list" and log.last == 5
      and rs.last.answer.lastWrite == rsLastEntry("s1").firstWrite and rsLastEntry("s1").ended
      and rs.copies.get("s1").writing.why == "")

  run rsLateWholeThenBackCaseTest =
    rsLateAfterEnd.then(rsReconnect("s1a")).then(rsListCall("r1", "s1a", 6, rsSignsOn("s1a")))
      .then(rsListCall("r1", "s1a", 7, rsSendsWhole("s1a")))
      .expect(rsListChecks and rs.last.answer.status == "stored" and log.last == 6
        and rsLastEntry("s1").topics == Set("A", "B"))

  action rsLateOverHandover: bool = rsEndedAgain.then(rsAdoptS1).then(rsHangEnds)
  run rsLateWholeOverHandoverCaseTest =
    rsLateOverHandover.expect(rsListChecks and rs.last.answer.status == "no_list" and log.last == 6
      and rs.last.answer.lastWrite == rsLastEntry("s1").firstWrite and rsLastEntry("s1").topic == "s2")

  action rsHandoverOfNamedEnd: bool = rsWholeHangs.then(rsAdoptS1).then(rsHangEnds)
  run rsWholeBeforeHandoverCaseTest =
    rsHandoverOfNamedEnd.expect(rsListChecks and rs.last.answer.status == "no_list" and log.last == 4
      and rs.last.answer.lastWrite == rsLastEntry("s1").firstWrite and rsLastEntry("s1").topic == "s2")

  action rsOtherListFirst: bool =
    rsEndedThenStarts.then(rsListCall("r1", "s1b", 3, rsSignsOn("s1b")))
      .then(rsListCall("r1", "s1b", 4, rsSendsWhole("s1b")))
  run rsWholeAfterOtherListCaseTest =
    rsOtherListFirst.then(rsListCall("r1", "s1a", 5, rsSendsWhole("s1a")))
      .expect(rsListChecks and rs.last.answer.status == "changed" and log.last == 4
        and rsHostOf("s1a").base.seq == 4)

  action rsNoListTwice: bool =
    rsOtherListFirst.then(rsListCall("r1", "s1b", 5, rsEndsItself("s1b")))
      .then(rsListCall("r1", "s1a", 6, rsSendsWhole("s1a"))).then(rsListCall("r1", "s1a", 7, rsSendsWhole("s1a")))
  run rsWholeHearsNewLastCaseTest =
    rsNoListTwice.expect(rsListChecks and rs.last.answer.status == "stored" and log.last == 6)

  action rsRenewedThenWhole: bool =
    rsWholeWanted.then(rsListOpen("r1", "s1", true)).then(rsListWork("r1", "s1")).then(rsListGiveUp("r1", "s1"))
      .then(rsListCall("r1", "s1a", 3, rsSendsWhole("s1a")))
  run rsWholeAfterRenewalCaseTest =
    rsRenewedThenWhole.expect(rsListChecks and rs.last.answer.status == "stored" and log.last == 5)

  action rsNoEntryStands: bool =
    rsListAtThree("listRestore").then(logRestore(0)).then(rsConfirmRecovery).then(r1Again).then(wk("r1"))
      .then(rsRecordsRestore(0)).then(rsListCall("r1", "s1a", 2, rsSignsOn("s1a")))
      .then(rsListCall("r1", "s1a", 3, rsSendsWhole("s1a")))
  run rsWholeWithNullCaseTest =
    rsNoEntryStands.expect(RSWholeUndoesNothing and RSLastWriteWhileOwed and rs.last.request.ask.lastWrite == 0
      and rs.last.answer.status == "stored" and log.last == 1)
  action rsWholeWithoutField: bool =
    rsEndedThenStarts.then(rsListCall("r1", "s1a", 3, { ...rsSendsWhole("s1a"), lastWrite: -1 }))
  run rsWholeWithoutFieldCaseTest =
    rsWholeWithoutField.expect(rsListChecks and rs.last.answer.status == "bad_request" and log.last == 3
      and rs.programs.get("s1a").waits.get("list") == 0)
  action rsStartsAnew: bool = rsEndedThenStarts.then(rsProgramStops("s1a")).then(rsReconnect("s1a"))
  run rsLastWriteNotSavedCaseTest =
    rsStartsAnew.expect(rsListChecks and rs.programs.get("s1a").lastWrite == -1)

  run rsLateWholeTakenFaultControl =
    rsLateAfterEnd.expect(not(RSWholeUndoesNothing) and log.last == 6 and not(rsLastEntry("s1").ended))
  run rsLateWholeTakesMailboxFaultControl =
    rsLateOverHandover.expect(not(RSWholeUndoesNothing) and rsLastEntry("s1").topic == "")
  run rsHandoverNamesItsListFaultControl =
    rsHandoverOfNamedEnd.expect(not(RSWholeUndoesNothing) and rsLastEntry("s1").topic == "")
  run rsFirstLastWriteKeptFaultControl = rsNoListTwice.expect(rs.last.answer.status == "no_list" and log.last == 5)
  run rsLastWriteByWritingFaultControl =
    rsRenewedThenWhole.expect(rs.last.answer.status == "no_list" and log.last == 4)
  run rsNullLeftOutFaultControl = rsNoEntryStands.expect(rs.last.answer.status == "bad_request" and log.last == 0)
  run rsWholeWithoutFieldFaultControl = rsWholeWithoutField.expect(rs.last.answer.status == "stored")
  run rsLastWriteSavedFaultControl = rsStartsAnew.expect(not(RSLastWriteWhileOwed))



  run rsSignInPresenceFirstCaseTest =
    initProfile("listChange").then(rsListBegins("r1", "s1a", 1, rsSignsOn("s1a"))).then(rsListStep("r1", "s1a"))
      .expect(rs.presence.get("s1") == 1 and rs.copies.get("s1").writing.why == "" and log.last == 2)
  action rsSignInTaken: bool = initProfile("listChange").then(rsListCall("r1", "s1a", 1, rsSignsOn("s1a")))
  run rsSignInStoredCaseTest =
    rsSignInTaken.expect(rsListChecks and rs.last.answer.status == "stored" and log.last == 3
      and rs.presence.get("s1") == 1)

  action rsSignInOverChange: bool =
    initProfile("listChange").then(rsListCall("r1", "s1b", 1, rsLeavesOut("s1b", "B")))
      .then(rsListCall("r1", "s1a", 2, rsSignsOn("s1a")))
  run rsSignInChangedNoPresenceCaseTest =
    rsSignInOverChange.expect(rsListChecks and rs.last.answer.status == "changed" and log.last == 3
      and rs.presence.get("s1") == 0)

  action rsSignInAfterEnd: bool =
    initProfile("listChange").then(rsListAsk("s1a", 1, rsSignsOn("s1a"))).then(rsTake("r2", "s1a", "list"))
      .then(rsGiveUp("s1a", "list")).then(rsListCall("r1", "s1a", 2, rsEndsItself("s1a"))).then(rsHangEnds)
  run rsLateSignInAfterEndCaseTest =
    rsSignInAfterEnd.expect(rsListChecks and rs.last.answer.status == "no_list" and log.last == 3
      and rsLastEntry("s1").ended and rs.presence.get("s1") == 0)

  action rsListBetweenWrites: bool =
    initProfile("listChange").then(rsListBegins("r1", "s1a", 1, rsSignsOn("s1a"))).then(rsListStep("r1", "s1a"))
      .then(rsListCall("r2", "s1b", 2, rsLeavesOut("s1b", "B")))
      .then(rsListWork("r1", "s1a")).then(rsListMake("r1", "s1a"))
  run rsListBetweenPresenceCaseTest =
    rsListBetweenWrites.expect(rsListChecks and rs.last.answer.status == "changed"
      and rs.last.answer.list.entry.topics == Set("A") and log.last == 3 and rs.presence.get("s1") == 1)

  action rsPresenceWritten(profile: str): bool =
    initProfile(profile).then(rsListBegins("r1", "s1a", 1, rsSignsOn("s1a"))).then(rsListStep("r1", "s1a"))
  run rsEndBesidePresenceCaseTest =
    rsPresenceWritten("listChange").then(rsListCall("r2", "s1b", 2, rsEndsItself("s1b")))
      .then(rsListWork("r1", "s1a")).then(rsListMake("r1", "s1a"))
      .expect(rsListChecks and rs.last.answer.status == "no_list" and log.last == 3 and rsLastEntry("s1").ended
        and rs.presence.get("s1") == 1)

  run rsNewLogBesidePresenceCaseTest =
    rsPresenceWritten("listRestore").then(logRestore(2)).then(rsConfirmRecovery).then(r1Again).then(wk("r1"))
      .then(rsListWork("r1", "s1a")).then(rsListMake("r1", "s1a"))
      .expect(rsListChecks and rs.last.answer.status == "stored" and log.last == 3 and rsLastEntry("s1").write
        == ent(3).write and rs.copies.get("s1").logId == 2 and rs.presence.get("s1") == 1)

  run rsTakenUpBesidePresenceCaseTest =
    rsPresenceWritten("listChange").then(rsListStep("r1", "s1a")).then(rsCrash("r1")).then(tick(RSTAKEUP))
      .then(rsListCall("r2", "s1b", 2, rsLeavesOut("s1b", "B")))
      .expect(rsListChecks and rs.last.answer.status == "changed" and log.last == 3
        and rsLastEntry("s1").topics == Set("A", "B") and rs.presence.get("s1") == 1)

  run rsStopAfterPresenceCaseTest =
    rsPresenceWritten("listChange").then(rsCrash("r1")).then(rsGiveUp("s1a", "list"))
      .then(rsListCall("r2", "s1a", 2, rsSignsOn("s1a")))
      .expect(rsListChecks and rs.last.answer.status == "stored" and log.last == 3 and rs.presence.get("s1") == 2)
  action rsPresenceUnheard: bool =
    initProfile("listChange").then(rsListBegins("r1", "s1a", 1, rsSignsOn("s1a")))
      .then(rsListPresence("r1", "s1a", false)).then(rsListWork("r1", "s1a")).then(rsListMake("r1", "s1a"))
  run rsPresenceNotConfirmedCaseTest =
    rsPresenceUnheard.expect(rsListChecks and rs.last.answer.status == "unavailable"
      and rs.last.answer.retryAfterMs > 0 and log.last == 2 and rs.presence.get("s1") == 0
      and rs.copies.get("s1").writing.why == "")

  run rsListBeforePresenceFaultControl = rsSignInTaken.expect(not(RSPresenceBeforeList) and log.last == 3)
  run rsPresenceAtEachStartFaultControl =
    rsSignInAfterEnd.expect(not(RSPresenceOnlyToStore) and rs.last.answer.status == "no_list")
  run rsPresenceWithdrawnFaultControl =
    rsListBetweenWrites.expect(rs.last.answer.status == "changed" and rs.presence.get("s1") == 0)
  run rsUnconfirmedPresenceFaultControl =
    rsPresenceUnheard.expect(not(RSPresenceBeforeList) and rs.last.answer.status == "stored")



  action rsEndDueForRenewal: bool =
    initProfile("listChange").then(rsListCall("r1", "s1a", 1, rsEndsItself("s1a")))
      .then(rsListOpen("r1", "s1", true)).then(rsListWork("r1", "s1"))
  run rsEndNotRenewedCaseTest =
    rsEndDueForRenewal.expect(rsListChecks and log.last == 3 and rsOwnEnd(ent(3)))

  action rsEndGoesBack: bool =
    initProfile("listLoss").then(rsListCall("r1", "s1a", 1, rsEndsItself("s1a"))).then(logCut(2)).then(publish("A"))
      .then(rsPass("s1")).then(rsPass("s1")).then(rsCopy("s1")).then(rsPass("s2")).then(rsPass("s2"))
      .then(rsCopy("s2")).then(wk("r1")).then(rsListOpen("r1", "s1", false)).then(rsListWork("r1", "s1"))
  run rsEndGoesBackCaseTest =
    rsEndGoesBack.expect(rsListChecks and log.last == 4 and rsOwnEnd(ent(4)) and ent(4).fw == 4)
  run rsListKeepsFirstFaultControl = rsEndGoesBack.expect(not(RSEndIsFirstWriting) and ent(4).fw == 3)
  run rsOwnEndRenewedFaultControl = rsEndDueForRenewal.expect(not(RSEndIsFirstWriting) and log.last == 4)



  action rsLogDrawUnheard: bool = initProfile("readLog").then(logRestore(2)).then(rsDrawLog(false))
  run rsUnheardDrawReadBackCaseTest =
    rsLogDrawUnheard.then(rsDrawReadBack).expect(RSOneDraw and lossesDrawn and rs.logRecovery.draws == 1)
  run rsUnheardDrawNotRepeatedCaseTest = rsLogDrawUnheard.then(rsConfirmLog.fail())

  run rsUnheardDrawTellsCaseTest =
    rsLogDrawUnheard.then(rsMail("r1", "s1a", 1)).expect(RSDrawFirst and not(fanoutMayWrite)
      and rs.last.answer.gaps.exists(g => rsCauses(g) == Set(("log", 2))))
  run rsUnheardDrawLostWithBucketCaseTest =
    initProfile("readDraw").then(logRestore(2)).then(rsDrawLog(false)).then(bucketLoss).then(rsConfirmLog)
      .expect(RSOneDraw and lossesDrawn)
  run rsUnansweredDrawEndsFaultControl = rsLogDrawUnheard.then(rsDrawReadBack.fail())
  run rsSecondDrawFaultControl = rsLogDrawUnheard.then(rsConfirmLog).expect(not(RSOneDraw))




  action rsPlaceUnderWay: bool =
    initProfile("readDraw").then(rsPass("s1")).then(rsPass("s1")).then(rsPass("s2")).then(rsPass("s2")).then(wk("r1"))
      .then(tick(4)).then(logRestore(2))

  run rsOldPlaceBeforeDrawCaseTest =
    rsPlaceUnderWay.then(rsOldPlaceLands).expect(RSDrawFirst and not(lossesDrawn) and bkt.plog == 1 and bkt.pat == 4)
  run rsOldPlaceAfterDrawCaseTest =
    rsPlaceUnderWay.then(rsConfirmRecovery).then(rsOldPlaceLands).then(r1Again).then(wk("r1"))
      .expect(RSDrawFirst and RSRecoveryStart and bkt.plog == log.id)
  run rsOldPlaceRefusedCaseTest =
    rsPlaceUnderWay.then(rsConfirmRecovery).then(bucketLoss).then(rsOldPlaceLands).expect(bkt.plog == 0)


  run rsOldPlaceOverNewCounterexample =
    rsPlaceUnderWay.then(rsConfirmRecovery).then(r1Again).then(wk("r1")).then(rsOldPlaceLands).expect(bkt.plog == 1)
  run rsOldPlaceNoOwnerFaultControl =
    rsPlaceUnderWay.then(rsConfirmRecovery).then(bucketLoss).then(rsOldPlaceLands).expect(bkt.plog == 1)
  run rsOldPlaceNamesNewFaultControl = rsPlaceUnderWay.then(rsOldPlaceLands).expect(not(RSDrawFirst))





  action rsTailLost: bool =
    initProfile("readTail").then(rsPass("s1")).then(rsPass("s1")).then(rsPass("s2")).then(rsPass("s2")).then(wk("r1"))
      .then(tick(10 * HOUR)).then(publish("B")).then(tick(59 * HOUR)).then(publish("B")).then(r1Again)
      .then(rsCopy("s1")).then(rsCopy("s1")).then(rsCopy("s2")).then(rsCopy("s2")).then(wk("r1"))
      .then(tick(HOUR)).then(logCut(2)).then(tick(29 * HOUR)).then(rewrite("s1")).then(rewrite("s2"))
  action rsTailDrawn: bool =
    tick(HOUR).then(ageLog).then(ageLog).then(rsTailNoticed).then(rsConfirmRecovery).then(rsHears("s1"))
  run rsTailOneSliceCaseTest =
    rsTailLost.then(rsTailDrawn).expect(RSRecoveryStart and RSGapStart and rs.logRecovery.at <= 10 * HOUR
      and rsHeardStart("s1").exists(x => x._1 == Set(("log", 2))))

  run rsTailSecondSliceCaseTest =
    rsTailLost.then(rsOtherPasses(4)).then(rsTailDrawn)
      .expect(RSRecoveryStart and RSGapStart and rs.logRecovery.at == 27 * HOUR
        and rsHeardStart("s1").exists(x => x._1 == Set(("log", 2))))




  action rsLaterEntry(word: str): bool = rsFanoutStores("r1", "s1", rsEntryWith("r1", "s1", word, 1))
  action rsEntryRead(word: str): bool = initProfile("readMail").then(rsLaterEntry(word)).then(rsMail("r1", "s1a", 1))
  def rsStarts: Set[(int, bool)] = rs.last.answer.gaps.map(g => (g.since, g.openStart))
  run rsSureReasonCaseTest = rsEntryRead(RSSURE).expect(RSGapStart and rsStarts == Set((0, false)))
  run rsRowLostOpenCaseTest =
    rsEntryRead("row_lost").expect(RSGapStart and rsStarts == Set(((0 - MAXAGE) * 5000, true)))
  run rsUnknownReasonOpenCaseTest = rsEntryRead("a_later_word").expect(RSGapStart and rsStarts == Set((0, true)))
  run rsUnknownReasonNotWrittenCaseTest =
    initProfile("readMail").then(rsFanoutEntry("r1", "s1", "a_later_word", 1).fail())
  action rsTwoReasons: bool =
    initProfile("readMail").then(rsLaterEntry("stood_still")).then(rsLaterEntry(RSSURE)).then(rsMail("r1", "s1a", 1))
  run rsJoinKeepsOpenStartCaseTest = rsTwoReasons.expect(RSGapStart and rsStarts == Set((0, true)))
  run rsRowLostClosedFaultControl = rsEntryRead("row_lost").expect(not(RSGapStart))
  run rsUnknownReasonClosedFaultControl = rsEntryRead("a_later_word").expect(not(RSGapStart))
  run rsJoinLosesOpenStartFaultControl = rsTwoReasons.expect(not(RSGapStart))



  action rsThreePassed: bool =
    rsPass("s1").then(rsPass("s1")).then(rsPass("s1")).then(rsPass("s2")).then(rsPass("s2")).then(rsPass("s2"))

  action rsRowListLost: bool =
    rsListAtThree("listLoss").then(rsThreePassed).then(wk("r1"))
      .then(rsRecordCut(0)).then(logCut(2)).then(publish("A"))
      .then(rsListCall("r1", "s1b", 2, rsLeavesOut("s1b", "A")))
  run rsListRowLossCaseTest =
    rsRowListLost.expect(rsListChecks and RSGapHasCause and rs.last.answer.status == "stored"
      and rs.last.answer.gaps.size() == 1 and rs.copies.get("s1").newest.seq == 4)
  run rsRowLossIgnoredFaultControl =
    rsRowListLost.expect(rs.last.answer.status == "stored" and rs.last.answer.gaps == Set())
  run rsChainGapFirstCaseTest = rsRowListLost.then(rsPass("s1").fail())
  run rsChainGapStoredCaseTest =
    rsRowListLost.then(rsRowGap("r1", "s1")).then(rsPass("s1")).then(rsMail("r1", "s1b", 3))
      .expect(RSGapStart and GapEntryCaused and copiesOf("s1").map(c => c.reason) == Set("list_chain_broken")
        and rs.last.answer.gaps.exists(g => g.lastLost == 1 and g.openStart))

  action rsBeganAt(l: int, n: int): bool = all {
    bkt' = { ...bkt, began: (l, n) },
    env' = env, log' = log, mbox' = mbox, nodes' = nodes, wire' = wire, ghost' = ghost, keepRest,
  }
  action rsRowStored(l: int, n: int): bool =
    rsListAtThree("listRows").then(rsThreePassed).then(wk("r1")).then(rsBeganAt(l, n))
  action rsNewOwner(l: int, n: int): bool =
    rsRowStored(l, n).then(rsRowGone("s1")).then(takeover("r2")).then(publish("A"))
  def rsRowReasons: Set[str] = copiesOf("s1").filter(c => c.gapTo > 0).map(c => c.reason)
  run rsRowLostFirstCaseTest = rsNewOwner(1, 0).then(handle("r2", "s1", false).fail())
  run rsRowLostToldCaseTest =
    rsNewOwner(1, 0).then(rsRowGap("r2", "s1")).then(rsRowAnew("r2", "s1")).then(handle("r2", "s1", false))
      .expect(GapEntryCaused and rsRowReasons == Set("row_lost") and bkt.lists.get("s1").seq == 3)

  run rsSecondEntryHasNoCauseCaseTest =
    rsNewOwner(1, 0).then(rsFanoutEntry("r2", "s1", "row_lost", 3)).then(rsFanoutEntry("r2", "s1", "row_lost", 3))
      .expect(not(GapEntryCaused))

  action rsRowAbsent(l: int, n: int): bool =
    rsListAtThree("listRows").then(rsThreePassed).then(wk("r1")).then(all {
      bkt' = {
        ...bkt, began: (l, n), lists: bkt.lists.set("s1", NOROW), keys: bkt.keys.set("s1", ZERO),
      },
      env' = env, log' = log, mbox' = mbox, nodes' = nodes, wire' = wire, ghost' = ghost, keepRest,
    })
  run rsRowNeverWrittenCaseTest =
    rsRowAbsent(1, 4).then(takeover("r2")).then(publish("A"))
      .then(rsRowAnew("r2", "s1")).then(handle("r2", "s1", false))
      .expect(GapEntryCaused and RSRowLossTold and rsRowReasons == Set() and bkt.lists.get("s1").seq == 3)

  run rsRowLostAcrossLogsCaseTest = rsNewOwner(9, 100).expect(rsRowWord("r2", "s1") == "row_lost")


  action rsRenewed: bool = rsListOpen("r1", "s1", true).then(rsListWork("r1", "s1")).then(rsListGiveUp("r1", "s1"))
  run rsRowLostAfterRenewalCaseTest =
    rsListAtThree("listRows").then(rsRenewed).then(rsThreePassed).then(rsPass("s1")).then(rsPass("s2")).then(wk("r1"))
      .then(rsBeganAt(1, 4)).then(rsRowGone("s1")).then(takeover("r2")).then(rsRenewed)
      .expect(ent(5).fw == 3 and rsRowWord("r2", "s1") == "row_lost")


  action rsRunningOwnerRefused: bool =
    rsRowStored(1, 0).then(rsRowGone("s1")).then(publish("A")).then(rsRowRefused("r1", "s1"))
  run rsRunningOwnerWritesRowCaseTest =
    rsRunningOwnerRefused.then(rsRowRead("r1", "s1")).then(rsRowAgain("r1", "s1")).then(rsPass("s1"))
      .expect(GapEntryCaused and RSRowLossTold and rsRowReasons == Set() and bkt.lists.get("s1").seq == 3)
  run rsRunningOwnerReadsFirstCaseTest = rsRunningOwnerRefused.then(rsRowAgain("r1", "s1").fail())
  run rsRunningOwnerNoGapCaseTest =
    rsRowStored(1, 0).then(rsRowGone("s1")).then(publish("A")).then(rsRowGap("r1", "s1").fail())

  run rsNewOwnerHoldsNoRowCaseTest = rsNewOwner(1, 0).then(rsRowRefused("r2", "s1").fail())
  run rsRowLostUntoldFaultControl = rsNewOwner(1, 0).then(rsRowAnew("r2", "s1")).expect(not(RSRowLossTold))

  run rsMissingRowLostFaultControl =
    rsRowAbsent(1, 4).then(rsRowGone("s2")).then(takeover("r2")).then(publish("A")).then(rsRowGap("r2", "s1"))
      .expect(not(GapEntryCaused))
  run rsChainGapEachListFaultControl =
    rsRowStored(1, 0).then(rsRowGone("s2")).then(rsRenewed).then(rsRowGap("r1", "s1")).expect(not(GapEntryCaused))
  run rsStandingRowLostFaultControl =
    rsRowStored(1, 0).then(rsRowGone("s2")).then(takeover("r2")).then(publish("A")).then(rsRowGap("r2", "s1"))
      .expect(not(GapEntryCaused))
  run rsRunningOwnerGapFaultControl =
    rsRowStored(1, 0).then(rsRowGone("s1")).then(publish("A")).then(rsRowGap("r1", "s1"))
      .expect(rsRowReasons == Set("row_lost"))



  action rsLogNinety(l: int, n: int): bool =
    initProfile("listRows").then(all {
      log' = { ...log, first: 90, last: 120, ents: 1.to(130).mapBy(q =>
        if (q == 90) { ...ent(1), uid: q, fw: 90, ro: 0, before: 0, built: 0, write: 90, firstWrite: 90 }
        else if (q == 91) { ...ent(2), uid: q, fw: 91, ro: 0, before: 0, built: 0, write: 91, firstWrite: 91 }
        else if (q == 120) { ...ent(1), uid: q, fw: 90, ro: 90, before: 90, built: 90, write: 120, firstWrite: 90 }
        else msgEntry(q, if (q == 110) "B" else "C")) },
      bkt' = {
        ...bkt, pseq: 120, m: 1, began: (l, n),
        keys: bkt.keys.set("s1", { num: 1, mlog: 1, mseq: 110 }),
        lists: bkt.lists.set("s1", { logId: 1, seq: 120, write: 120 }).set("s2", { logId: 1, seq: 91, write: 91 }),
      },
      mbox' = { ...mbox, first: 2, last: 1, lead: 1, copies: Set(
        { ...NOCOPY, at: 1, sess: "s1", gen: 1, logId: 1, seq: 110, uid: 110, prev: 0, st: 0, topic: "B" }) },
      env' = { ...env, uid: 130 }, nodes' = nodes, wire' = wire, ghost' = ghost, keepRest,
    })
  action rsNinetyRowGone(l: int, n: int): bool = rsLogNinety(l, n).then(rsRowGone("s1")).then(takeover("r2"))
  def rsRowEntries: Set[(str, int)] = copiesOf("s1").filter(c => c.gapTo > 0).map(c => (c.reason, c.gapTo))


  run rsNinetyRowLostCaseTest =
    rsNinetyRowGone(1, 100).then(rsRowGap("r2", "s1")).then(rsRowAnew("r2", "s1"))
      .expect(GapEntryCaused and RSRowLossTold and rsRowEntries == Set(("row_lost", 120))
        and bkt.lists.get("s1").seq == 120)
  run rsNinetyOtherLogCaseTest = rsNinetyRowGone(9, 130).expect(rsRowWord("r2", "s1") == "row_lost")
  run rsNinetyBeganMissingCaseTest = rsNinetyRowGone(0, 0).expect(rsRowWord("r2", "s1") == "row_lost")
  run rsNinetyBeganUnreadableCaseTest = rsNinetyRowGone(-1, 0).expect(rsRowWord("r2", "s1") == "row_lost")
  run rsNinetyBeganLaterCaseTest =
    rsNinetyRowGone(1, 121).expect(rsRowWord("r2", "s1") == "" and rsRowOpen("r2", "s1"))

  action rsNinetyNextList: bool =
    rsNinetyRowGone(1, 100).then(all {
      log' = { ...log, first: 121, last: 121, ents: log.ents.put(121, {
        ...ent(120), uid: 121, fw: 121, ro: 120, before: 120, built: 120, write: 121, firstWrite: 121 }) },
      env' = env, bkt' = bkt, mbox' = mbox, nodes' = nodes, wire' = wire, ghost' = ghost, keepRest,
    })
  action rsNinetyListPassed: bool =
    handle("r2", "s1", false).then(handle("r2", "s2", false)).then(wk("r2"))
  run rsNinetyHeaderNamesLostRowCaseTest =
    rsNinetyNextList.then(rsRowGap("r2", "s1")).then(rsNinetyListPassed)
      .expect(GapEntryCaused and RSRowLossTold and rsRowEntries == Set(("row_lost", 120))
        and bkt.lists.get("s1").seq == 121)
  run rsBeganByRestsOnFaultControl =
    rsNinetyRowGone(1, 100).then(rsRowAnew("r2", "s1")).expect(not(RSRowLossTold))
  run rsBeganByFirstSeqFaultControl =
    rsNinetyRowGone(1, 100).then(rsRowAnew("r2", "s1")).expect(not(RSRowLossTold))
  run rsBeganOtherLogFaultControl = rsNinetyRowGone(9, 130).then(rsRowAnew("r2", "s1")).expect(not(RSRowLossTold))
  run rsBeganMissingFaultControl = rsNinetyRowGone(0, 0).then(rsRowAnew("r2", "s1")).expect(not(RSRowLossTold))
  run rsBeganUnreadableFaultControl = rsNinetyRowGone(-1, 0).then(rsRowAnew("r2", "s1")).expect(not(RSRowLossTold))
  run rsBeganFromLogFaultControl = rsNinetyNextList.then(rsNinetyListPassed).expect(not(RSRowLossTold))



  action rsSecondPasses: bool = handle("r2", "s1", false).then(handle("r2", "s2", false))
  action rsPlaceLost: bool = rsListAtThree("listRows").then(rsThreePassed).then(wk("r1")).then(rsPlaceGone)

  action rsPlaceLostNewOwner: bool = rsPlaceLost.then(takeover("r2")).then(rsSecondPasses).then(wk("r2"))
  run rsPlaceLostKeepsRowsCaseTest =
    rsPlaceLostNewOwner.expect(rsListChecks and GapEntryCaused and bkt.pseq == 1 and bkt.began == (1, 0)
      and bkt.lists.get("s1").seq == 3 and bkt.lists.get("s2").seq == 2 and mbox.last == 0)
  run rsRowGoesBackFaultControl = rsPlaceLostNewOwner.expect(bkt.lists.get("s1").seq == 1)

  run rsPlaceLostRunningOwnerCaseTest =
    rsPlaceLost.then(wk("r1")).expect(rsListChecks and bkt.pseq == 3 and bkt.began == (1, 0) and ghost.beganNew)

  action rsFirstRows: bool =
    initProfile("listRows").then(rsPass("s1")).then(rsPass("s1")).then(rsPass("s2")).then(rsPass("s2")).then(wk("r1"))
  action rsFirstRowsAndMail: bool =
    rsFirstRows.then(publish("A")).then(rsCopy("s1")).then(rsCopy("s2")).then(wk("r1"))
  run rsPlaceLostNoCopyTwiceCaseTest =
    rsFirstRowsAndMail.then(rsPlaceGone).then(takeover("r2")).then(rsSecondPasses).then(rsSecondPasses)
      .then(rsSecondPasses).then(wk("r2"))
      .expect(rsListChecks and AtLeastOnce and GapEntryCaused and bkt.pseq == 3 and mbox.last == 2)



  action rsRowAndPlaceGone: bool = rsRowGone("s1").then(rsPlaceGone).then(takeover("r2"))
  action rsSecondCopies: bool = handle("r2", "s1", false).then(pushAny).then(storeAny)
    .then(handle("r2", "s2", false)).then(pushAny).then(storeAny).then(wk("r2"))
  action rsRowAndPlaceLost: bool =
    rsFirstRowsAndMail.then(rsRowAndPlaceGone).then(rsSecondPasses).then(rsSecondPasses).then(rsSecondPasses)
      .then(wk("r2"))
  run rsRowAndPlaceLostCaseTest =
    rsRowAndPlaceLost.expect(wayAChecks and rsChecks and rsRowEntries == Set() and bkt.lists.get("s1").seq == 1
      and bkt.lists.get("s2").seq == 2 and bkt.keys.get("s1").num == 1 and mbox.last == 2 and ghost.noGapDue == Set(1))
  run rsRowAndPlaceLostNextCopyCaseTest =
    rsRowAndPlaceLost.then(publish("A")).then(rsSecondCopies).then(rsMail("r1", "s1a", 1))
      .expect(wayAChecks and rsChecks and rsRowEntries == Set() and mbox.last == 4 and copyAt(3).sess == "s1"
        and copyAt(3).prev == 1 and rsSeqs == [1, 3] and rs.last.answer.gaps == Set())


  run rsRowLostBelowListCaseTest =
    rsFirstRowsAndMail.then(rsPlaceGone).then(takeover("r2")).then(rsRowGone("s1")).then(rsSecondPasses)
      .then(rsRowAnew("r2", "s1")).then(wk("r2"))
      .expect(wayAChecks and rsChecks and rsRowEntries == Set() and bkt.pseq == 1 and bkt.lists.get("s1").seq == 1
        and bkt.keys.get("s1").num == 1 and ghost.noGapDue == Set(1))

  run rsRowAndPlaceLostNewCaseTest =
    rsFirstRows.then(rsRowAndPlaceGone).then(rsSecondPasses).then(wk("r2"))
      .expect(rsListChecks and GapEntryCaused and mbox.last == 0 and bkt.lists.get("s1").seq == 1
        and ghost.noGapDue == Set(1))


  action rsBucketEmptied: bool =
    rsFirstRowsAndMail.then(all {
      bkt' = {
        ...bkt, rev: bkt.rev + 1, owner: "", keys: SESSIONS.mapBy(s => ZERO), lists: SESSIONS.mapBy(s => NOROW),
        krev: SESSIONS.mapBy(s => bkt.krev.get(s) + 1), m: 0, plog: 0, pseq: 0, pw: -1, hi: NOREC, bid: bkt.bid + 1,
        pat: -1, logAt: -1, mid: 0, began: (0, 0),
      },
      env' = env, log' = log, mbox' = mbox, nodes' = nodes, wire' = wire, ghost' = ghost, keepRest,
    }).then(takeover("r2"))
  run rsBucketEmptiedNoGapCaseTest =
    rsBucketEmptied.then(rsSecondPasses).then(wk("r2"))
      .expect(rsListChecks and GapEntryCaused and bkt.began == (1, 0) and rsRowEntries == Set()
        and bkt.lists.get("s1").seq == 1 and bkt.keys.get("s1").num == 1)
  run rsCountsAtZeroFaultControl = rsBucketEmptied.then(rsRowGap("r2", "s1")).expect(not(GapEntryCaused))

  action rsNoneBeforeOtherLog: bool = rsFirstRowsAndMail.then(rsRowAndPlaceGone).then(rsBeganAt(9, 7))
  run rsNoneBeforeOtherLogCaseTest =
    rsNoneBeforeOtherLog.expect(rsRowWord("r2", "s1") == "row_lost" and rsRowLostAt("s1", 1, true) == 1)
  run rsNewDespiteMailboxFaultControl = rsNoneBeforeOtherLog.expect(rsRowWord("r2", "s1") == "")


  action rsNinetyPlaceLost: bool =
    rsLogNinety(1, 100).then(rsRowGone("s1")).then(rsPlaceGone).then(all {
      log' = { ...log, first: 121, last: 121, ents: log.ents.put(121, {
        ...ent(120), uid: 121, fw: 121, ro: 90, before: 90, built: 90, write: 121, firstWrite: 121 }) },
      env' = env, bkt' = bkt, mbox' = mbox, nodes' = nodes, wire' = wire, ghost' = ghost, keepRest,
    }).then(takeover("r2"))
  run rsNinetyPlaceLostCaseTest =
    rsNinetyPlaceLost.expect(bkt.pseq == 120 and bkt.began == (1, 0) and rsRowWord("r2", "s1") == "row_lost"
      and rsRowLostAt("s1", 121, true) == 90)
  run rsBeganFromNewPlaceFaultControl =
    rsNinetyPlaceLost.then(rsNinetyListPassed).expect(not(RSRowLossTold) and bkt.began == (1, 120))



  action rsBeganSetAnew: bool = publish("B").then(rsPass("s1")).then(rsCopy("s2")).then(wk("r1"))
  action rsBeganResetThenRowLost: bool =
    rsRowStored(0, 0).then(rsBeganSetAnew).then(rsRowGone("s1")).then(takeover("r2"))
  run rsBeganResetToZeroCaseTest =
    rsBeganResetThenRowLost.expect(bkt.began == (1, 0) and bkt.pseq == 4 and rsRowWord("r2", "s1") == "row_lost")
  run rsBeganResetEachHourCaseTest =
    rsRowStored(-1, 0).then(tick(HOUR)).expect(bkt.began == (1, 0) and ghost.beganNew and bkt.pseq == 3)

  run rsBeganSetAnewIsCauseCaseTest =
    rsRowAbsent(0, 0).then(rsBeganSetAnew).then(takeover("r2")).then(rsRowGap("r2", "s1")).then(rsRowAnew("r2", "s1"))
      .expect(GapEntryCaused and bkt.began == (1, 0) and rsRowReasons == Set("row_lost"))
  run rsBeganResetToPlaceFaultControl =
    rsBeganResetThenRowLost.then(rsRowAnew("r2", "s1")).expect(not(RSRowLossTold) and bkt.began == (1, 4))




  action rsBackInEmptyLog: bool =
    logRestore(0).then(rsConfirmRecovery).then(r1Again).then(wk("r1")).then(rsListOpen("r1", "s1", false))
      .then(rsListWork("r1", "s1"))

  action rsRenewedBackInEmptyLog: bool = initProfile("listHandover").then(rsRenewed).then(rsBackInEmptyLog)
  run rsRenewedBackNotNewCaseTest =
    rsRenewedBackInEmptyLog.expect(rsListChecks and log.last == 1 and ent(1).before == 0 and ent(1).fw == 1
      and ent(1).firstWrite != ent(1).write and rsRowWord("r1", "s1") == "row_lost")
  run rsWrittenBackIsNewFaultControl = rsRenewedBackInEmptyLog.expect(log.last == 1 and rsRowWord("r1", "s1") == "")

  run rsFirstListBackIsNewCaseTest =
    initProfile("listHandover").then(rsBackInEmptyLog)
      .expect(rsListChecks and log.last == 1 and ent(1).firstWrite == ent(1).write and rsRowWord("r1", "s1") == "")
  action rsEndBackInEmptyLog: bool =
    initProfile("listRestore").then(rsListCall("r1", "s1a", 1, rsEndsItself("s1a"))).then(rsBackInEmptyLog)
  run rsEndBackNotNewCaseTest =
    rsEndBackInEmptyLog.expect(rsListChecks and log.last == 1 and rsOwnEnd(ent(1))
      and rsRowWord("r1", "s1") == "row_lost")
  run rsEndCountsAsNewFaultControl = rsEndBackInEmptyLog.expect(rsOwnEnd(ent(1)) and rsRowWord("r1", "s1") == "")




  action rsCopyFor(s: str, q: int, prev: int): bool = tick(1).then(rsFanoutStores("r1", s,
    { ...NOCOPY, logId: log.id, seq: q, uid: ent(q).uid, topic: "B", prev: prev }))
  action rsCopyNaming(q: int, prev: int): bool = rsCopyFor("s1", q, prev)
  action rsSixMessages: bool =
    initProfile("readSide").then(publish("B")).then(publish("B")).then(publish("B"))
      .then(publish("B")).then(publish("B")).then(publish("B"))

  action rsOneBeside: bool =
    rsSixMessages.then(rsCopyNaming(3, 0)).then(rsCopyNaming(4, 1)).then(rsCopyNaming(5, 1))
      .then(rsCopyNaming(6, 2)).then(rsCopyNaming(7, 4)).then(wk("r1"))
  def rsLostStarts: Set[(int, int, bool)] = rs.last.answer.gaps.map(g => (g.lastLost, g.since, g.openStart))
  run rsLossBehindNamedCaseTest =
    rsOneBeside.then(loseCopy(2)).then(loseCopy(4)).then(rsMail("r1", "s1a", 1))
      .expect(RSGapStart and RSLostStart and rsLostStarts == Set((4, 1 * 5000, false)))

  action rsBesideHandled: bool =
    rsOneBeside.then(rsMail("r1", "s1a", 1)).then(rsReceipt("r1", "s1a", 2, Map("s1" -> rsPlaceOf(copyAt(2)))))
      .then(rsMail("r1", "s1a", 3)).then(rsReceipt("r1", "s1a", 4, Map("s1" -> rsPlaceOf(copyAt(3)))))
  run rsLossBehindReceiptCaseTest =
    rsBesideHandled.then(loseCopy(2)).then(loseCopy(4)).then(rsMail("r1", "s1a", 5))
      .expect(RSGapStart and RSLostStart and rsLostStarts == Set((4, 1 * 5000, false))
        and rs.records.get("s1").notedLost == [{ lo: 4, hi: 4 }])

  run rsLossBehindNothingCaseTest =
    rsBesideHandled.then(loseCopy(1)).then(loseCopy(2)).then(loseCopy(4)).then(rsMail("r1", "s1a", 5))
      .expect(RSGapStart and RSLostStart and rsLostStarts == Set((4, (5 - MAXAGE) * 5000, true)))
  action rsTwoBeside: bool =
    rsSixMessages.then(rsCopyNaming(3, 0)).then(rsCopyNaming(4, 1)).then(rsCopyNaming(5, 1))
      .then(rsCopyNaming(6, 3)).then(rsCopyNaming(7, 2)).then(rsCopyNaming(8, 5)).then(wk("r1"))


  run rsTwoBesideLateStartCaseTest =
    rsTwoBeside.then(loseCopy(2)).then(loseCopy(5)).then(rsMail("r1", "s1a", 1))
      .expect(RSGapStart and RSLostStart and rsLostStarts == Set((5, 3 * 5000, false)) and copyAt(2).st == 2)
  run rsStartAtLastOutputFaultControl =
    rsOneBeside.then(loseCopy(2)).then(loseCopy(4)).then(rsMail("r1", "s1a", 1))
      .expect(not(RSLostStart) and not(RSGapStart))





  action rsReadingBegins(p: str, id: int, list: Set[int], leaves: Set[int]): bool =
    rsMailPublish(p, id, 0, Map(), 0).then(rsTake("r1", p, "mail")).then(rsSettle("r1", p, "mail"))
      .then(rsReadingStart("r1", p, rsSession(p), list, leaves)).then(rsReadingSweeps).then(rsReadingSweeps)
  action rsReadingAsksNext: bool =
    if (rsReadingOpen(rs.reading) == Set()) unchangedAll
    else rsReadingAsks(rsReadingOpen(rs.reading).fold(mbox.last, (m, n) => min2(m, n)))
  action rsReadingAsksAll: bool =
    rsReadingAsksNext.then(rsReadingAsksNext).then(rsReadingAsksNext).then(rsReadingAsksNext)
  action rsReadingMail(p: str, id: int, list: Set[int], leaves: Set[int]): bool =
    rsReadingBegins(p, id, list, leaves).then(rsReadingAsksAll).then(rsReadingDecides).then(rsReadingNotes)
      .then(rsMake("r1", p, "mail")).then(rsReply(p, "mail"))
  def rsSeqs: List[int] = rs.last.answer.copies.foldl([], (l, c) => l.append(c.seq))


  action rsSevenOfTwo: bool =
    rsSixMessages.then(rsCopyFor("s2", 3, 0)).then(rsCopyFor("s2", 4, 1)).then(rsCopyFor("s1", 3, 0))
      .then(rsCopyFor("s2", 5, 2)).then(rsCopyFor("s1", 4, 3)).then(rsCopyFor("s1", 5, 3)).then(rsCopyFor("s2", 6, 4))
      .then(wk("r1"))
  action rsEightStored: bool = rsCopyFor("s1", 6, 5).then(wk("r1"))
  action rsEightDamaged: bool = rsSevenOfTwo.then(rsEightStored).then(damage("s1"))

  run rsReaderDamagedCaseTest =
    rsEightDamaged.then(rsReadingMail("s1a", 1, Set(3, 6, 8), Set(5)))
      .expect(rsReaderChecks and RSGapStart and RSLostStart and RSThroughOwnNumber and rsSeqs == [3, 6]
        and rsLostStarts == Set((8, 3 * 5000, false)) and rs.last.answer.through.get("s1").seq == 8)

  action rsSixConfirmed: bool =
    rsSevenOfTwo.then(rsReadingMail("s1a", 1, Set(3, 6), Set(5)))
      .then(rsReceipt("r1", "s1a", 2, Map("s1" -> rsPlaceOf(copyAt(6))))).then(rsEightStored).then(damage("s1"))
      .then(rsReadingMail("s1a", 3, Set(6, 8), Set(5)))
  run rsReaderAfterReceiptCaseTest =
    rsSixConfirmed.expect(rsReaderChecks and RSGapStart and rsSeqs == [] and rs.records.get("s1").place.seq == 6
      and rsLostStarts == Set((8, 3 * 5000, false)))

  run rsReaderNothingBeforeCaseTest =
    rsEightDamaged.then(loseCopy(3)).then(rsReadingMail("s1a", 1, Set(6, 8), Set(5)))
      .expect(rsReaderChecks and RSGapStart and rsSeqs == [6] and rsLostStarts == Set((8, (8 - MAXAGE) * 5000, true)))

  run rsReaderAsksForListedCaseTest =
    rsEightDamaged.then(rsReadingMail("s1a", 1, Set(3, 5, 6, 8), Set(5)))
      .expect(rsReaderChecks and RSGapStart and rsSeqs == [3, 5] and rsLostStarts == Set((8, 3 * 5000, false))
        and rs.records.get("s1").notedLost == [{ lo: 6, hi: 8 }])

  action rsEightReadable: bool = rsSevenOfTwo.then(rsEightStored)
  run rsReaderChainNamesMissedCaseTest =
    rsEightReadable.then(rsReadingMail("s1a", 1, Set(3, 6, 8), Set(5)))
      .expect(rsReaderChecks and RSGapStart and RSPageEnds and rsSeqs == [3, 5] and rs.last.answer.more
        and rs.last.answer.through.get("s1") == rsPlaceOf(copyAt(6)) and rsLostStarts == Set((6, 3 * 5000, false)))
  run rsReaderSecondPageCaseTest =
    rsEightReadable.then(rsReadingMail("s1a", 1, Set(3, 6, 8), Set(5)))
      .then(rsReceipt("r1", "s1a", 2, Map("s1" -> rsPlaceOf(copyAt(6)))))
      .then(rsReadingMail("s1a", 3, Set(8), Set()))
      .expect(rsReaderChecks and rsSeqs == [8] and rs.records.get("s1").gaps.size() == 1
        and rs.records.get("s1").notedLost == [])

  run rsReaderTwoBesideCaseTest =
    rsTwoBeside.then(damage("s1")).then(rsReadingMail("s1a", 1, Set(1, 3, 4, 6), Set(2, 5)))
      .expect(rsReaderChecks and RSGapStart and rsSeqs == [1, 3] and rs.last.answer.more
        and rsLostStarts == Set((6, 3 * 5000, false)) and copyAt(2).st == 2)
  run rsReaderHoldsEachOnceCaseTest =
    rsEightDamaged.then(rsReadingBegins("s1a", 1, Set(3, 6, 8), Set(5)))
      .expect(RSHeldOnce and rs.reading.held == 2 and rs.reading.bad == Set(8))

  run rsPageWaitsForReadingCaseTest =
    rsEightDamaged.then(rsReadingBegins("s1a", 1, Set(3, 6, 8), Set(5))).then(rsMake("r1", "s1a", "mail").fail())
  run rsMemoryKeepsPageCaseTest =
    rsEightDamaged.then(rsReadingMail("s1a", 1, Set(3, 6, 8), Set(5))).then(rsReadingFrees.fail())
  run rsMemoryFreedCaseTest =
    rsEightDamaged.then(rsReadingMail("s1a", 1, Set(3, 6, 8), Set(5))).then(tick(RSPAGEKEPT)).then(rsReadingFrees)
      .expect(RSHeldOnce and rs.reading == RSNOREADING)
  run rsReaderNamesLossFirstFaultControl =
    rsEightDamaged.then(rsReadingMail("s1a", 1, Set(3, 5, 6, 8), Set(5))).expect(not(RSReaderUsesLeader))
  run rsReaderDropsLeaderCopyFaultControl =
    rsEightDamaged.then(rsReadingMail("s1a", 1, Set(3, 5, 6, 8), Set(5))).expect(not(RSReaderUsesLeader))
  run rsReaderCountsTwiceFaultControl =
    rsEightDamaged.then(rsReadingBegins("s1a", 1, Set(3, 6, 8), Set(5))).expect(not(RSHeldOnce))
  run rsReaderStartsAtLastFaultControl =
    rsEightDamaged.then(rsReadingMail("s1a", 1, Set(3, 6, 8), Set(5)))
      .expect(not(RSReaderSkipsNothing) and not(RSGapStart))




  action rsLostInStretch: bool =
    rsTwoCopiesIn("readFull").then(rsMail("r1", "s1a", 1))
      .then(rsReceipt("r1", "s1a", 2, Map("s1" -> rsPlaceOf(copyAt(1))))).then(rsGiveAgain("s1", 3)).then(loseCopy(1))
      .then(rsMail("r1", "s1a", 4))
  run rsStretchEndsAtLostCopyCaseTest =
    rsLostInStretch.expect(RSGivenMovesOn and RSGivenAgainGoesOut and rs.records.get("s1").givenAgain == RSGIVEN
        and rs.last.answer.gaps == Set())

  action rsOneSilent: bool =
    rsTwoCopiesIn("readChain").then(rsMail("r1", "s1a", 1))
      .then(rsReceipt("r1", "s1a", 2, Map("s1" -> rsPlaceOf(copyAt(2))))).then(rsGiveAgain("s1", 3))
      .then(loseCopy(1)).then(rsServerSilent(1)).then(tick(11 * MIN)).then(rsConnectAt("r1", true, 0))
  run rsStretchWaitsForServerCaseTest =
    rsOneSilent.then(rsMail("r1", "s1a", 4))
      .expect(RSGivenMovesOn and RSGivenAgainGoesOut and rs.last.answer.status == "page"
        and rs.last.answer.givenAgain == [] and rs.last.answer.gaps == Set()
        and rs.records.get("s1").givenAgain.next == 1)
  run rsStretchGoesOnAfterAnswerCaseTest =
    rsOneSilent.then(rsServerAnswers(1)).then(rsMail("r1", "s1a", 4))
      .expect(RSGivenMovesOn and RSGivenAgainGoesOut and rs.records.get("s1").givenAgain.next == 2
        and rs.last.answer.givenAgain.length() == 1 and rs.last.answer.givenAgain[0].seq == 2)

  action rsOldMessageAgain: bool =
    initProfile("readMail").then(publish("B")).then(tick(2 * HOUR)).then(r1Again)
      .then(rsPass("s1")).then(rsPass("s1")).then(rsCopy("s1")).then(wk("r1"))
      .then(rsConnectAt("r1", true, 0)).then(rsMail("r1", "s1a", 1))
      .then(rsReceipt("r1", "s1a", 2, Map("s1" -> rsPlaceOf(copyAt(1))))).then(tick(71 * HOUR))
      .then(rsGiveAgain("s1", 3)).then(rsConnectAt("r1", true, 0)).then(rsMail("r1", "s1a", 4))
  run rsOldMessageNotGivenCaseTest =
    rsOldMessageAgain.expect(RSGivenMovesOn and RSGivenAgainGoesOut and rs.last.answer.givenAgain == []
        and rs.records.get("s1").givenAgain == RSGIVEN)

  run rsStretchStaysFaultControl = rsLostInStretch.expect(not(RSGivenMovesOn))
  run rsStretchPassesSilentFaultControl = rsOneSilent.then(rsMail("r1", "s1a", 4)).expect(not(RSGivenMovesOn))
  run rsGivenByCopyTimeFaultControl = rsOldMessageAgain.expect(not(RSGivenAgainGoesOut))



  action rsNamedThenLost: bool =
    initProfile("readDraw").then(takeBackup).then(publish("B")).then(rsPass("s1")).then(rsPass("s1")).then(rsCopy("s1"))
      .then(wk("r1")).then(logRestore(3)).then(rsConfirmRecovery).then(r1Again).then(wk("r1")).then(tick(AGE71))
      .then(mailboxesBack({ ...bkt, m: 0 }, env.now)).then(rsConfirmRecovery)
  run rsNamedTimeOutlivesLogCaseTest =
    rsNamedThenLost.expect(RSRecoveryStart and bkt.plog == 2 and rs.mailboxRecovery.at == 0 - MAXAGE)
  run rsNamedTimeClearedFaultControl = rsNamedThenLost.expect(rs.mailboxRecovery.at != 0 - MAXAGE)



  action rsHandoverLost: bool =
    initProfile("listHandover").then(rsAdoptS1).then(rsThreePassed).then(wk("r1"))
      .then(logRestore(2)).then(rsConfirmRecovery).then(r1Again).then(wk("r1"))
      .then(tick(4)).then(rsListOpen("r1", "s1", false)).then(rsListWork("r1", "s1"))
  run rsHandoverGoesBackCaseTest =
    rsHandoverLost.expect(rsListChecks and log.last == 3 and ent(3).topic == "s2" and rsLastEntry("s1").since == 0
      and rs.records.get("s1").logId == 2 and rs.records.get("s1").gaps.size() == 1)


  action rsHandoverTwice(profile: str): bool =
    initProfile(profile).then(rsAdoptS1).then(rsThreePassed).then(wk("r1")).then(rsRenewed)
  action rsHandoverBack: bool = tick(4).then(rsListOpen("r1", "s1", false)).then(rsListWork("r1", "s1"))
  action rsHandoverBackNewLog: bool =
    rsHandoverTwice("listHandover").then(logRestore(3)).then(rsConfirmRecovery).then(r1Again).then(wk("r1"))
      .then(rsHandoverBack)
  run rsHandoverKeepsNumberNewLogCaseTest =
    rsHandoverBackNewLog.expect(rsListChecks and log.id == 2 and log.last == 4 and ent(4).topic == "s2"
      and ent(4).fw == 3 and ent(4).ofSeq == 3)

  action rsHandoverBackSameLog: bool =
    rsHandoverTwice("listHandoverCut").then(logCut(3)).then(publish("A")).then(rsPass("s1")).then(rsCopy("s2"))
      .then(wk("r1")).then(rsHandoverBack)
  run rsHandoverKeepsNumberSameLogCaseTest =
    rsHandoverBackSameLog.expect(rsListChecks and log.last == 5 and ent(5).topic == "s2" and ent(5).fw == 3
      and ent(5).ofSeq == 1)

  action rsHandoverNumberTaken: bool =
    initProfile("listHandoverCut").then(rsAdoptS1).then(logCut(2)).then(publish("A")).then(rsBothPassAndCopy)
      .then(rsHandoverBack)
  run rsHandoverNumberTakenCaseTest =
    rsHandoverNumberTaken.expect(rsListChecks and log.last == 4 and ent(4).topic == "s2" and ent(4).fw == 4
      and ent(4).ofSeq == 1)
  run rsHandoverLosesNumberFaultControl = rsHandoverBackNewLog.expect(ent(4).topic == "s2" and ent(4).fw == 4)
  run rsHandoverTakenNumberFaultControl =
    rsHandoverNumberTaken.expect(ent(3).kind == "msg" and ent(4).topic == "s2" and ent(4).fw == 3)

  action rsBothPassAndCopy: bool =
    rsPass("s1").then(rsPass("s1")).then(rsCopy("s1")).then(rsPass("s2")).then(rsPass("s2")).then(rsCopy("s2"))
      .then(wk("r1"))



  action rsLostHandoverRead: bool =
    initProfile("listHandoverCut").then(rsAdoptS1).then(logCut(2)).then(publish("A")).then(rsBothPassAndCopy)
      .then(rsMail("r1", "s2a", 1)).then(rsReceipt("r1", "s2a", 2, rs.programs.get("s2a").places))
      .then(rsFinish("s1", "s2")).then(publish("A")).then(rsCopy("s1")).then(rsCopy("s2")).then(wk("r1"))
      .then(rsListOpen("r1", "s1", false)).then(rsListWork("r1", "s1")).then(rsMail("r1", "s2a", 3))
  run rsLostHandoverReadCounterexample =
    rsLostHandoverRead.expect(not(RSRestoredPredecessorRead) and log.last == 5 and ent(5).topic == "s2"
      and copiesOf("s1").size() == 2 and rs.records.get("s2").unfinished == Set())
  run rsHandoverNotBackFaultControl = rsHandoverLost.expect(log.last == 2)
  run rsHandoverBackAsListFaultControl = rsHandoverLost.expect(log.last == 3 and ent(3).topic == "")
  run rsCopyBeforeGapFaultControl =
    rsHandoverLost.expect(rs.copies.get("s1").logId == 2 and rs.records.get("s1").logId == 1)
  run rsHandoverNewTimeFaultControl = rsHandoverLost.expect(not(RSHandoverKeepsTime))



  action rsListsPassed(profile: str): bool =
    initProfile(profile).then(rsPass("s1")).then(rsPass("s1")).then(rsPass("s2")).then(rsPass("s2")).then(wk("r1"))
  action rsNextForBoth(t: str): bool = publish(t).then(rsCopy("s1")).then(rsCopy("s2"))

  action rsPlaceTakenAnew(profile: str): bool =
    rsListsPassed(profile).then(rsNextForBoth("B")).then(wk("r1")).then(logCut(2)).then(publish("A"))
  action rsNextRound(profile: str): bool = rsPlaceTakenAnew(profile).then(rsNextForBoth("B"))
  run rsPlaceShowsLossCaseTest =
    rsPlaceTakenAnew("listLoss").expect(AtLeastOnce and not(heldOrTold(3)) and rsPlaceTaken and bkt.pseq == 3
      and not(bkt.sign))
  run rsLookFindsLossCaseTest =
    rsNextRound("listLoss").then(wk("r1"))
      .expect(AtLeastOnce and RSSignHoldsPlace and SignOnlyAfterLoss and bkt.sign and bkt.pseq == 3)
  run rsNoPlaceBeforeLookCaseTest = rsNextRound("listLoss").then(writeKeys("r1").fail())
  run rsPlaceWithoutLookFaultControl =
    rsNextRound("listLoss").then(wk("r1")).expect(not(AtLeastOnce) and not(AtLeastOnceButHidden) and bkt.pseq == 4)
  run rsPlaceBeforeLookFaultControl =
    rsNextRound("listLoss").then(writeKeys("r1")).then(rsLookOr("r1"))
      .expect(not(AtLeastOnce) and not(AtLeastOnceButHidden) and not(bkt.sign) and bkt.pseq == 4)


  action rsLossDealt: bool =
    rsNextRound("listSign").then(wk("r1")).then(rsLossDealtWith).then(rsConfirmRecovery)

  run rsPageBeforeDrawCaseTest =
    rsNextRound("listSign").then(wk("r1")).then(rsLossDealtWith).then(rsMail("r1", "s1a", 1))
      .expect(RSGapStart and rs.last.answer.status == "unavailable" and rs.records.get("s1").gaps == Set())
  action rsListSeen(s: str): bool = rsListOpen("r1", s, false).then(rsListWork("r1", s))
  action rsReadAgain: bool =
    rsLossDealt.then(r1Again).then(readList("r1", false)).then(rsCopy("s1")).then(rsCopy("s1")).then(rsCopy("s2"))
      .then(rsCopy("s2")).then(wk("r1"))
  run rsLossDealtReadAgainCaseTest =
    rsReadAgain.expect(wayAChecks and rsChecks and bkt.plog == 2 and bkt.pseq == 4 and not(bkt.sign)
      and SESSIONS.forall(s => held(s, ent(3).uid)))
  action rsLossDealtRead: bool =
    rsReadAgain.then(tick(4)).then(rsListSeen("s1")).then(rsListSeen("s2")).then(rsMail("r1", "s1a", 1))
      .then(rsMail("r1", "s2a", 2))
  run rsLossDealtToldOnceCaseTest =
    rsLossDealtRead.expect(wayAChecks and rsChecks and rs.last.answer.status == "page"
      and SESSIONS.forall(s => rs.records.get(s).gaps.map(rsCauses) == Set(Set(("log", 2)))))
  run rsSignEndsInSilenceFaultControl = rsLossDealt.then(rsMail("r1", "s1a", 1)).expect(not(RSLookToldOnce))


  action rsLossInRound(profile: str): bool =
    rsListsPassed(profile).then(rsNextForBoth("B")).then(logCut(2)).then(publish("A")).then(rsNextForBoth("B"))
      .then(wk("r1"))


  val rsLossSigned: bool = AtLeastOnce and SignOnlyAfterLoss and bkt.sign and bkt.pseq == 2
  val rsLossUnseen: bool = not(AtLeastOnce) and not(bkt.sign) and bkt.pseq == 4
  run rsLeadLossListSignedSwitch = rsLossInRound("listLoss").expect(rsLossSigned)
  run rsLeadLossCutSignedSwitch = rsLossInRound("cutCases").expect(rsLossSigned)
  run rsLeadLossUnseenSwitch = rsLossInRound("listLoss").expect(rsLossUnseen)


  action rsOldDelivered(profile: str, later: int): bool =
    rsListsPassed(profile).then(publish("B")).then(logCut(2)).then(publish("A")).then(rsLookAgain("r1"))
      .then(rsReadsOld("r1", "s1")).then(rsReadsOld("r1", "s2")).then(rsNextForBoth("B"))
      .then(tick(later)).then(wk("r1"))
  run rsOldDeliveredListSignedSwitch = rsOldDelivered("listLoss", 1).expect(rsLossSigned)
  run rsOldDeliveredCutSignedSwitch = rsOldDelivered("cutCases", 1).expect(rsLossSigned)
  run rsOldDeliveredUnseenSwitch = rsOldDelivered("listLoss", 1).expect(rsLossUnseen)

  run rsLateLookSignedSwitch = rsOldDelivered("listLoss", MIN).expect(rsLossSigned)
  run rsLateLookUnseenSwitch = rsOldDelivered("listLoss", MIN).expect(rsLossUnseen)


  action rsRoundUnlooked: bool =
    rsListsPassed("cutCases").then(rsNextForBoth("B")).then(logCut(2)).then(publish("A")).then(rsNextForBoth("B"))
  action rsHandled(r: str, s: str): bool = handle(r, s, false).then(
    if (wire.exists(w => w.rep == r and w.stage == "client")) pushFrom(r).then(storeFrom(r)) else unchangedAll)
  action rsRoundOf(r: str): bool =
    rsHandled(r, "s1").then(rsHandled(r, "s1")).then(rsHandled(r, "s2")).then(rsHandled(r, "s2")).then(wk(r))
  action rsNewOwnerRound: bool = rsRoundOf("r2")
  action rsTakenOverUnlooked: bool = rsRoundUnlooked.then(r2Takes).then(rsNewOwnerRound)
  run rsTakeoverUnseenSwitch = rsTakenOverUnlooked.expect(rsLossUnseen)
  run rsTakeoverEachCopySwitch = rsRoundUnlooked.then(r2Takes).expect(rsLossSigned)
  run rsTakeoverOwnCopySwitch = rsTakenOverUnlooked.expect(rsLossSigned)


  action rsTakenOverPastM: bool =
    rsRoundUnlooked.then(writeRow("r1", "s1")).then(writeRow("r1", "s2")).then(writeM("r1")).then(r2Takes)
      .then(rsNewOwnerRound)
  run rsTakeoverPastMUnseenSwitch = rsTakenOverPastM.expect(rsLossUnseen)
  run rsTakeoverPastMOwnCopySwitch = rsTakenOverPastM.expect(rsLossSigned)


  action rsCopiesOf(r: str, s: str): bool = handle(r, s, false).then(pushAny).then(storeAny)
  action rsTakenOverOnTheWay: bool =
    rsListsPassed("cutCases").then(publish("B")).then(rsPass("s1")).then(rsPass("s2")).then(pushAny).then(pushAny)
      .then(logCut(2)).then(publish("A")).then(publish("B")).then(r2Takes).then(storeAny).then(storeAny)
      .then(followTail("r2")).then(handle("r2", "s1", false)).then(rsCopiesOf("r2", "s1"))
      .then(handle("r2", "s2", false)).then(rsCopiesOf("r2", "s2")).then(wk("r2"))
  run rsTakeoverOnTheWayUnseenSwitch = rsTakenOverOnTheWay.expect(rsLossUnseen)
  run rsTakeoverOnTheWayOwnCopySwitch = rsTakenOverOnTheWay.expect(rsLossSigned)


  action rsRefusedFor(s: str): bool =
    handle("r2", s, false).then(pushAny).then(storeFrom("r2")).then(check("r2", s))
      .then(if (nodes.get("r2").sc.get(s) == 3) rsHandled("r2", s) else unchangedAll)
  action rsTakenOverRefused: bool =
    rsListsPassed("cutCases").then(publish("B")).then(rsPass("s1")).then(rsPass("s2")).then(pushAny).then(pushAny)
      .then(logCut(2)).then(publish("A")).then(publish("B")).then(r2Takes).then(storeFrom("r1")).then(storeFrom("r1"))
      .then(rsRefusedFor("s1")).then(rsRefusedFor("s2")).then(rsHandled("r2", "s1")).then(rsHandled("r2", "s2"))
      .then(wk("r2"))
  run rsTakeoverRefusedUnseenSwitch = rsTakenOverRefused.expect(rsLossUnseen)
  run rsTakeoverRefusedSignedSwitch = rsTakenOverRefused.expect(rsLossSigned)


  action rsLossAfterTakeover: bool =
    r2Takes.then(logCut(2)).then(publish("A")).then(publish("B"))
      .then(rsHandled("r2", "s1")).then(rsHandled("r2", "s1"))
      .then(rsHandled("r2", "s2")).then(rsHandled("r2", "s2")).then(wk("r2"))
  action rsTakenOverThenLoss: bool =
    rsListsPassed("cutCases").then(rsNextForBoth("B")).then(rsLossAfterTakeover)
  run rsTakeoverThenLossUnseenSwitch = rsTakenOverThenLoss.expect(rsLossUnseen)
  run rsTakeoverThenLossSignedSwitch = rsTakenOverThenLoss.expect(rsLossSigned)


  action rsTakenOverRecordThenLoss: bool =
    rsListsPassed("cutCases").then(rsNextForBoth("B")).then(rsLookAgain("r1")).then(writeRow("r1", "s1"))
      .then(writeRow("r1", "s2")).then(writeM("r1")).then(rsLossAfterTakeover)
  run rsTakeoverRecordThenLossUnseenSwitch = rsTakenOverRecordThenLoss.expect(rsLossUnseen)
  run rsTakeoverRecordThenLossSignedSwitch = rsTakenOverRecordThenLoss.expect(rsLossSigned)



  action rsNoLostReady: bool =
    rsListsPassed("cutCases").then(rewrite("s1")).then(rsPass("s1")).then(rsPass("s2")).then(logCut(2))
      .then(publish("A")).then(rsNextForBoth("B")).then(r2Takes)
  action rsTakenOverNoLostCopy: bool = rsNoLostReady.then(rsNewOwnerRound)
  run rsTakeoverNoLostCopyUnseenSwitch = rsTakenOverNoLostCopy.expect(rsLossUnseen)
  run rsTakeoverNoLostCopySignedSwitch = rsTakenOverNoLostCopy.expect(rsLossSigned)


  val rsNoGaps: bool = not(mbox.copies.exists(c => c.gapTo > 0))
  val rsNoStop: bool = AtLeastOnce and SignOnlyAfterLoss and not(bkt.sign)
  val rsNeedlessStop: bool = not(SignOnlyAfterLoss) and bkt.sign


  action rsRestoredWhole: bool =
    rsListsPassed("cutCases").then(publish("B")).then(rsCopy("s1")).then(logRestore(3)).then(r1Again).then(wk("r1"))
  action rsRestoredLook: bool = rsRestoredWhole.then(rsLookAgain("r1"))
  run rsRestoredLookStopSwitch = rsRestoredLook.expect(rsNeedlessStop)
  run rsRestoredLookNoStopSwitch =
    rsRestoredLook.then(rsCopy("s2")).then(wk("r1")).expect(rsNoStop and rsNoGaps and bkt.plog == 2 and bkt.pseq == 3)

  action rsRestoredTaken: bool =
    rsRestoredWhole.then(reconnect("r2")).then(readIds("r2")).then(r2Takes).then(rsCopiesOf("r2", "s1"))
      .then(rsCopiesOf("r2", "s2")).then(wk("r2"))
  run rsRestoredTakeoverStopSwitch = rsRestoredTaken.expect(rsNeedlessStop)
  run rsRestoredTakeoverNoStopSwitch = rsRestoredTaken.expect(rsNoStop and rsNoGaps and bkt.plog == 2 and bkt.pseq == 3)


  action rsClosedOlderList: bool =
    rsListsPassed("closeCases").then(close).then(readList("r1", false)).then(publish("A")).then(publish("B"))
      .then(rsCopy("s1")).then(rsCopy("s1")).then(rsPass("s2")).then(rsCopy("s2")).then(readList("r2", true))
      .then(r2Takes).then(rsNewOwnerRound)
  run rsClosedOlderListStopSwitch = rsClosedOlderList.expect(rsNeedlessStop)
  run rsClosedOlderListNoStopSwitch = rsClosedOlderList.expect(rsNoStop and bkt.pseq == 4)

  def rsGapsOf(s: str): Set[Copy] = copiesOf(s).filter(c => c.reason == RSNOCOPY)
  def rsOneGapAt(s: str, p: int): bool = rsGapsOf(s).size() == 1 and rsGapsOf(s).forall(c =>
    c.gapLog == log.id and c.gapFrom == p and c.gapTo == p)
  val rsOneGapEach: bool = SESSIONS.forall(s => rsOneGapAt(s, 3))
  val rsGapTold: bool = rsNoStop and GapEntryCaused and GapOnce and NoRepeat and rsOneGapEach
  val rsReported: bool = AtLeastOnce and SignOnlyAfterLoss and (bkt.sign or not(rsNoGaps))
  run rsTakeoverToldGapOrder = rsTakenOverUnlooked.expect(rsReported)
  run rsTakeoverNoLostCopyToldGapOrder = rsTakenOverNoLostCopy.expect(rsGapTold and bkt.pseq == 4)
  run rsTakeoverOnTheWayToldGapOrder = rsTakenOverOnTheWay.expect(rsReported)
  run rsTakeoverThenLossToldGapOrder = rsTakenOverThenLoss.expect(rsReported)
  run rsClosedOlderListGapOrder = rsClosedOlderList.expect(rsNoStop and GapEntryCaused and GapOnce and NoRepeat
    and rsOneGapAt("s2", 3) and rsGapsOf("s1") == Set() and bkt.pseq == 4)


  action rsPastMBound: bool = rsRoundUnlooked.then(writeRow("r1", "s1")).then(writeRow("r1", "s2"))
    .then(mOr("r1")).then(r2Takes).then(rsNewOwnerRound)
  run rsPastMBoundSignedGapOrder = rsPastMBound.expect(rsLossSigned)
  run rsPastMBoundUnseenGapOrder = rsPastMBound.expect(rsLossUnseen)
  action rsRecordBound: bool = rsListsPassed("cutCases").then(rsNextForBoth("B")).then(rsLookAgain("r1"))
    .then(writeRow("r1", "s1")).then(writeRow("r1", "s2")).then(mOr("r1")).then(rsLossAfterTakeover)
  run rsRecordBoundSignedGapOrder = rsRecordBound.expect(rsLossSigned)
  run rsRecordBoundUnseenGapOrder = rsRecordBound.expect(rsLossUnseen)


  action rsNoLostCopyOnTheWay: bool = rsListsPassed("cutCases").then(rewrite("s1"))
    .then(rsPass("s1")).then(rsPass("s2")).then(logCut(2)).then(publish("A")).then(publish("B"))
    .then(rsPass("s1")).then(rsPass("s2")).then(pushAny).then(pushAny).then(r2Takes)
    .then(storeFrom("r1")).then(storeFrom("r1")).then(rsRefusedFor("s1")).then(rsRefusedFor("s2"))
    .then(rsHandled("r2", "s1")).then(rsHandled("r2", "s2")).then(wk("r2"))
  run rsNoLostCopyOnTheWayToldGapOrder = rsNoLostCopyOnTheWay.expect(rsGapTold and bkt.pseq == 4)
  run rsNoLostCopyOnTheWaySignedGapOrder = rsNoLostCopyOnTheWay.expect(rsLossSigned)
  run rsNoLostCopyOnTheWayUnseenGapOrder = rsNoLostCopyOnTheWay.expect(rsLossUnseen)


  action rsHalfRound: bool = rsListsPassed("cutCases").then(publish("B")).then(rsCopy("s1"))
    .then(wk("r1")).then(r2Takes).then(rsHandled("r2", "s1")).then(rsHandled("r2", "s2")).then(wk("r2"))
  run rsHalfRoundNoGapOrder = rsHalfRound.expect(rsNoStop and rsNoGaps and bkt.pseq == 3)
  run rsHalfRoundNeedlessGapOrder = rsHalfRound.expect(rsNoStop and not(GapEntryCaused)
    and rsOneGapAt("s1", 3) and rsGapsOf("s2") == Set() and bkt.pseq == 3)
  action rsHalfRoundThenLoss: bool = rsListsPassed("cutCases").then(publish("B")).then(publish("B"))
    .then(rsCopy("s1")).then(rsCopy("s1")).then(wk("r1")).then(r2Takes).then(logCut(2)).then(publish("A"))
    .then(rsHandled("r2", "s1")).then(rsHandled("r2", "s2")).then(wk("r2"))
  run rsHalfRoundThenLossSignedGapOrder = rsHalfRoundThenLoss.expect(rsLossSigned)
  run rsHalfRoundThenLossUnseenGapOrder = rsHalfRoundThenLoss.expect(not(AtLeastOnce) and not(bkt.sign)
    and bkt.pseq == 3)
  run rsHalfRoundThenLossToldGapOrder = rsHalfRoundThenLoss.expect(rsNoStop and not(GapEntryCaused)
    and NoRepeat and rsOneGapAt("s1", 3) and rsGapsOf("s2") == Set() and bkt.pseq == 3)


  action rsGapThenTakeover: bool = rsNoLostReady.then(rsHandled("r2", "s1")).then(rsHandled("r2", "s2"))
    .then(secondTakeover).then(rsRoundOf("r1"))
  run rsGapThenTakeoverGapOrder = rsGapThenTakeover.expect(rsGapTold and bkt.pseq == 4)

  action rsTwoOwnersGap: bool = rsNoLostReady.then(handle("r2", "s1", false)).then(pushFrom("r2"))
    .then(pause("r2")).then(resume("r1")).then(rsFormerLearns("r1")).then(takeover("r1"))
    .then(handle("r1", "s1", false)).then(pushFrom("r1")).then(storeFrom("r2")).then(storeFrom("r1"))
    .then(check("r1", "s1")).then(rsHandled("r1", "s1")).then(rsHandled("r1", "s1"))
    .then(rsHandled("r1", "s2")).then(rsHandled("r1", "s2")).then(wk("r1"))
  run rsTwoOwnersGapOrder = rsTwoOwnersGap.expect(rsGapTold and bkt.pseq == 4)
  action rsGapAnswerLost: bool = rsNoLostReady.then(handle("r2", "s1", false)).then(pushFrom("r2"))
    .then(storeLost).then(resolve("r2", "s1")).then(rsHandled("r2", "s1")).then(rsHandled("r2", "s1"))
    .then(rsHandled("r2", "s2")).then(rsHandled("r2", "s2")).then(wk("r2"))
  run rsGapAnswerLostGapOrder = rsGapAnswerLost.expect(rsGapTold and bkt.pseq == 4)
  action rsGapNeverLands: bool = rsNoLostReady.then(handle("r2", "s1", false)).then(pushFrom("r2"))
    .then(tick(HOLD + 1)).then(readList("r2", false)).then(resolve("r2", "s1"))
    .then(rsHandled("r2", "s1")).then(rsHandled("r2", "s1"))
    .then(rsHandled("r2", "s2")).then(rsHandled("r2", "s2")).then(wk("r2"))
  run rsGapNeverLandsGapOrder = rsGapNeverLands.expect(rsGapTold and bkt.pseq == 4)


  action rsGapAndLateCopy: bool = rsNoLostReady.then(resume("r1")).then(publish("B"))
    .then(handle("r1", "s1", false)).then(pushFrom("r1"))
    .then(handle("r1", "s2", false)).then(pushFrom("r1"))
  action rsStoreSession(r: str, s: str): bool = all {
    wire.exists(w => w.rep == r and w.sess == s and w.stage == "hub"),
    nondet w = wire.filter(x => x.rep == r and x.sess == s and x.stage == "hub").oneOf()
      storeApply(w, true, false, false),
  }
  action rsCopyAfterGapFor(s: str): bool = rsHandled("r2", s).then(rsStoreSession("r1", s))
    .then(rsHandled("r2", s)).then(rsHandled("r2", s))
  action rsCopyAfterGap: bool = rsGapAndLateCopy.then(rsCopyAfterGapFor("s1"))
    .then(rsCopyAfterGapFor("s2")).then(wk("r2"))
  run rsCopyAfterGapOrder = rsCopyAfterGap.expect(rsGapTold and bkt.pseq == 5)
  action rsCopyBeforeGapFor(s: str): bool = handle("r2", s, false).then(pushFrom("r2"))
    .then(rsStoreSession("r1", s)).then(rsStoreSession("r2", s)).then(check("r2", s))
    .then(rsHandled("r2", s)).then(rsHandled("r2", s)).then(rsHandled("r2", s))
  action rsCopyBeforeGap: bool = rsGapAndLateCopy.then(rsCopyBeforeGapFor("s1"))
    .then(rsCopyBeforeGapFor("s2")).then(wk("r2"))
  run rsCopyBeforeGapOrder = rsCopyBeforeGap.expect(rsGapTold and bkt.pseq == 5)



  action rsHandledIfAny(r: str, s: str): bool =
    if (nodes.get(r).sc.get(s) <= log.last) rsHandled(r, s) else unchangedAll
  action rsBatchHalfThere: bool = rsListsPassed("cutCases").then(publish("B")).then(publish("B"))
    .then(rsPass("s1")).then(pushFrom("r1")).then(r2Takes).then(handle("r2", "s1", true)).then(pushFrom("r2"))
    .then(storeFrom("r1")).then(storeLost).then(resolve("r2", "s1"))
    .then(if (nodes.get("r2").pend.get("s1").st == "retry")
      resend("r2", "s1").then(pushFrom("r2")).then(storeFrom("r2")) else rsHandledIfAny("r2", "s1"))
    .then(rsHandledIfAny("r2", "s1"))
  run rsBatchHalfThereTwiceGapOrder = rsBatchHalfThere.expect(not(NoRepeat) and copiesOf("s1").size() == 3)
  run rsBatchHalfThereOnceGapOrder = rsBatchHalfThere.expect(NoRepeat and AtLeastOnce and rsNoGaps
    and copiesOf("s1").map(c => (c.at, c.seq)) == Set((1, 3), (2, 4)))


  action rsBatchThenLoss: bool =
    rsListsPassed("listLoss").then(publish("B")).then(publish("B"))
      .then(handle("r1", "s1", true)).then(pushAny).then(storeAny).then(handle("r1", "s2", true)).then(pushAny)
      .then(storeAny).then(wk("r1")).then(logCut(3)).then(publish("A")).then(publish("B"))
  run rsLookAfterBatchCaseTest =
    rsBatchThenLoss.then(rsCopy("s1")).then(rsCopy("s2")).then(wk("r1"))
      .expect(AtLeastOnce and bkt.sign and bkt.pseq == 4)
  run rsLossHiddenInRoundCounterexample =
    rsLossInRound("listLoss").then(rsLookAgain("r1"))
      .expect(not(AtLeastOnce) and AtLeastOnceButHidden and not(bkt.sign) and bkt.pseq == 4
      and ent(3).kind == "msg" and SESSIONS.forall(s => toGet(s, ent(3).uid) and not(held(s, ent(3).uid))))




  action rsHalfHandledThenReplaced: bool =
    rsTwoCopies.then(rsMail("r1", "s1a", 1)).then(rsReceipt("r1", "s1a", 2, Map("s1" -> rsPlaceOf(copyAt(1)))))
      .then(rsAdoptS1).then(rsMail("r1", "s2a", 3)).then(rsReceipt("r1", "s2a", 4, Map("s1" -> rsPlaceOf(copyAt(2)))))
  run rsGiveAgainInReplacedCaseTest =
    rsHalfHandledThenReplaced.then(rsGiveAgainIn("s1", "s2", 5)).then(rsMail("r1", "s2a", 6))
      .expect(RSGivenAgainGoesOut and rs.last.answer.givenAgain.length() == 1
        and rs.last.answer.givenAgain[0].session == "s1" and rs.last.answer.givenAgain[0].seq == 2
        and rs.records.get("s1").givenAgain.next == 2 and rs.records.get("s1").givenAgain.to == 2)
  run rsGiveAgainNotReplacedCaseTest =
    rsTwoCopies.then(rsMail("r1", "s1a", 1)).then(rsReceipt("r1", "s1a", 2, Map("s1" -> rsPlaceOf(copyAt(1)))))
      .expect(rsGiveAgainAnswerIn("s1", "s2", 3) == "not_replaced" and rsGiveAgainAnswer("s1", 3) == "marked")
  run rsGiveAgainFromStartFaultControl =
    rsHalfHandledThenReplaced.then(rsGiveAgainIn("s1", "s2", 5)).expect(rs.records.get("s1").givenAgain.next == 1)
  run rsGiveAgainToOwnPlaceFaultControl =
    rsHalfHandledThenReplaced.expect(rsGiveAgainAnswerIn("s1", "s2", 5) == "nothing")

  action rsReplacedFinished: bool =
    rsBothCopies.then(rsMail("r1", "s1a", 1)).then(rsReceipt("r1", "s1a", 2, Map("s1" -> rsPlaceOf(copyAt(1)))))
      .then(rsAdoptS1).then(rsPass("s1")).then(rsPass("s2")).then(wk("r1")).then(rsMail("r1", "s2a", 3))
      .then(rsReceipt("r1", "s2a", 4, Map("s1" -> rsPlaceOf(copyAt(2)), "s2" -> rsPlaceOf(copyAt(3)))))
      .then(rsMail("r1", "s2a", 5))
      .then(rsReceipt("r1", "s2a", 6, Map("s1" -> rsPlaceOf(copyAt(2)), "s2" -> rsPlaceOf(copyAt(4)))))
      .then(rsFinish("s1", "s2"))
  run rsGiveAgainNeedsNameCaseTest = rsReplacedFinished.then(rsGiveAgainIn("s1", "s2", 7).fail())
  run rsGiveAgainNoReopenFaultControl =
    rsReplacedFinished.then(rsGiveAgainIn("s1", "s2", 7)).then(rsMail("r1", "s2a", 8))
      .expect(rs.last.answer.givenAgain == [])
  run rsGiveAgainAfterFinishCaseTest =
    rsReplacedFinished.then(rsReopens("s1", "s2")).then(rsGiveAgainIn("s1", "s2", 7)).then(rsMail("r1", "s2a", 8))
      .expect(RSGivenAgainGoesOut and rs.last.answer.givenAgain.length() == 1
        and rs.last.answer.givenAgain[0].session == "s1" and rs.last.answer.givenAgain[0].seq == 2)
}

module wayAReadServiceSim {
  import wayA.* from "./way_a"
  action init = nondet p = RSPROFILES.oneOf() initProfile(p)
  action step = systemStep
  val checks: bool = wayAChecks and rsChecks
}


module wayAListSim {
  import wayA.* from "./way_a"
  action init = nondet p = RSLISTSEARCHED.oneOf() initProfile(p)
  action step = systemStep
  val checks: bool = AtLeastOnceButHidden and wayAOtherChecks and rsChecks
}
