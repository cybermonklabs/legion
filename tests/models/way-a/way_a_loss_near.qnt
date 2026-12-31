





module wayALossNear {
  import wayA.* from "./way_a"

  action work: bool = all {
    bkt.owner != "",
    any {
      nondet s = SESSIONS.oneOf() nondet two = Set(false, true).oneOf()
      any {
        handle(bkt.owner, s, two), rsReadsOld(bkt.owner, s), check(bkt.owner, s), resolve(bkt.owner, s),
        writeRow(bkt.owner, s),
      },
      all { wire != Set(), nondet w = wire.oneOf() any { push(w), storeApply(w, true, false, false) } },
      followTail(bkt.owner), rsLookAgain(bkt.owner), writeKeys(bkt.owner), writeM(bkt.owner), writePlace(bkt.owner),
    },
  }

  action newMessage: bool = all {
    rs.cutTo >= 0 or log.last < 4,
    nondet t = TOPICS.oneOf() publish(t),
  }


  action loses: bool = all {
    bkt.owner != "", log.last > 2,
    nondet k = 2.to(log.last - 1).oneOf() logCut(k),
  }
  action timePasses: bool = nondet d = Set(1, OLDLEAD, MIN).oneOf() tick(d)

  action timeWithinMinute: bool =
    nondet d = Set(1, OLDLEAD).oneOf() all { rs.cutTo < 0 or env.now + d < log.lead.since + MIN, tick(d) }


  val numbersSignSeen: bool = bkt.sign and ghost.signPlace >= 0 and not(ghost.placeShown)

  action init = initProfile("listLoss")
  action step = any { work, work, work, work, newMessage, loses, timePasses }
  action stepSoon = any { work, work, work, work, newMessage, loses, timeWithinMinute }
  action stepTaken = any { step, step, step, nondet r = REPLICAS.oneOf() takeover(r) }







  action restores: bool = all {
    rs.cutTo < 0, bkt.owner != "", log.last > 2,
    nondet k = 2.to(log.last).oneOf() logRestore(k),
  }
  action comesBack: bool = nondet r = REPLICAS.oneOf() any { reconnect(r), readIds(r) }
  action placeFirst: bool = all {
    bkt.plog != log.id, bkt.owner != "",
    any { rsLookAgain(bkt.owner), writeKeys(bkt.owner), writePlace(bkt.owner) },
  }
  action workRestored: bool = any { all { bkt.plog == log.id, work }, placeFirst }
  action newEntry: bool = any {
    newMessage,
    all { rs.cutTo >= 0 or log.last < 4, nondet s = SESSIONS.oneOf() rewrite(s) },
  }
  action losesRestored: bool = all { bkt.plog == log.id, loses }
  action stepRestored = any {
    workRestored, workRestored, workRestored, workRestored, comesBack, newEntry, losesRestored, restores, timePasses,
    nondet r = REPLICAS.oneOf() takeover(r),
  }


  val keptSignSeen: bool = bkt.sign and ghost.signPlace >= 0 and bkt.owner != "" and rsKeptOther(nodes.get(bkt.owner))
    and not(rsLookTakes(nodes.get(bkt.owner)).exists(n => rsReadOther(nodes.get(bkt.owner), n)))


  action formerLearns: bool = nondet r = REPLICAS.oneOf() rsFormerLearns(r)


  action workWide: bool = any {
    work,
    all { bkt.owner != "", readList(bkt.owner, false) },
    all { bkt.owner != "", nondet s = SESSIONS.oneOf() resend(bkt.owner, s) },
    all { wire != Set(), nondet w = wire.oneOf() storeApply(w, false, false, false) },
  }
  action stepTwice = any {
    workWide, workWide, workWide, workWide, formerLearns, newEntry, loses, timePasses,
    nondet r = REPLICAS.oneOf() takeover(r),
  }
  action workRestoredWide: bool = any { all { bkt.plog == log.id, workWide }, placeFirst }
  action stepRestoredTwice = any {
    workRestoredWide, workRestoredWide, workRestoredWide, workRestoredWide, formerLearns, comesBack,
    newEntry, losesRestored, restores, timePasses, nondet r = REPLICAS.oneOf() takeover(r),
  }
  val gapWrittenSeen: bool = mbox.copies.exists(c => c.reason == RSNOCOPY)
  val secondTakeoverSeen: bool = bkt.rev >= 3
  val copySignSeen: bool =
    bkt.sign and ghost.signPlace >= 0 and bkt.owner != "" and rsUnsaid(nodes.get(bkt.owner))
  val restoredSeen: bool = log.id > 1
  val restoredLossSeen: bool = log.id > 1 and rs.cutTo >= 0
}




module wayALossNearOrders {
  import wayA.* from "./way_a"
  import wayARuns.* from "./way_a"
  import wayAReadService.* from "./way_a"

  def rsUnseenAt(place: int): bool = not(AtLeastOnce) and not(bkt.sign) and bkt.pseq == place
  val rsGapsGood: bool = rsNoStop and GapEntryCaused and GapOnce and NoRepeat





  action rsTakenAfterRestore: bool = reconnect("r2").then(readIds("r2")).then(r2Takes).then(rsNewOwnerRound)




  action rsRestoredLostList: bool =
    rsRestoredWhole.then(rsHandledIfAny("r1", "s1")).then(rsCopy("s2")).then(wk("r1")).then(rewrite("s1"))
      .then(rsPass("s1")).then(rsPass("s2")).then(logCut(3)).then(publish("B")).then(rsNextForBoth("B"))
      .then(rsTakenAfterRestore)
  run rsRestoredLostListToldOrder =
    rsRestoredLostList.expect(rsGapsGood and log.id == 2 and bkt.pseq == 5 and SESSIONS.forall(s => rsOneGapAt(s, 4)))
  run rsRestoredLostListUnseenOrder = rsRestoredLostList.expect(rsUnseenAt(5) and log.id == 2)






  action rsRestoredHeld: bool =
    rsRestoredWhole.then(publish("B")).then(rsCopy("s1")).then(rsHandledIfAny("r1", "s1")).then(rsTakenAfterRestore)
  val rsNothingLost: bool = ghost.cutLogs == Set() and held("s1", ent(3).uid)
  run rsRestoredHeldNoGapOrder =
    rsRestoredHeld.expect(rsGapsGood and rsNothingLost and rsNoGaps and log.id == 2 and bkt.pseq == 4)
  run rsRestoredHeldNeedlessOrder =
    rsRestoredHeld.expect(rsNoStop and rsNothingLost and GapEntryCaused and not(GapOnce) and rsOneGapAt("s1", 3)
      and rsGapsOf("s2") == Set() and log.id == 2 and bkt.pseq == 4)







  action rsReusedNumber: bool =
    rsNoLostReadyIn("cutTwice").then(rsHandled("r2", "s1")).then(rsHandled("r2", "s1"))
      .then(rsHandled("r2", "s2")).then(rsHandled("r2", "s2"))
      .then(logCut(2)).then(publish("B")).then(rewrite("s1")).then(publish("B"))
      .then(rsHandled("r2", "s1")).then(rsHandled("r2", "s2")).then(loseCopy(1)).then(loseCopy(2))
      .then(pause("r2")).then(resume("r1")).then(rsFormerLearns("r1")).then(takeover("r1"))
      .then(rsHandled("r1", "s1")).then(rsHandled("r1", "s1")).then(rsHandled("r1", "s1"))
      .then(rsHandled("r1", "s2")).then(rsHandled("r1", "s2")).then(rsHandled("r1", "s2")).then(wk("r1"))
  val rsNumberReused: bool =
    ent(3).kind == "msg" and ent(4).kind == "list" and SESSIONS.forall(s => not(held(s, ent(3).uid)))
  run rsReusedNumberSignedOrder =
    rsReusedNumber.expect(rsLossSigned and rsNumberReused and GapEntryCaused and GapOnce and NoRepeat
      and SESSIONS.forall(s => rsGapsOf(s).map(c => c.gapTo) == Set(3) and not(toldBefore(s, 3, mbox.last + 1))))
  run rsReusedNumberUnseenOrder = rsReusedNumber.expect(rsUnseenAt(5) and rsNumberReused)




  action rsGapStored(profile: str): bool =
    rsListsPassed(profile).then(rewrite("s1")).then(rsPass("s1")).then(rsPass("s2")).then(logCut(2))
      .then(publish("B")).then(publish("B")).then(rsCopy("s1")).then(r2Takes).then(rsHandled("r2", "s1"))
  action rsGapInRow(profile: str): bool =
    rsGapStored(profile).then(writeRow("r2", "s1")).then(all { bkt.keys.get("s1").mseq == 4, unchangedAll })
  action rsGapThenRow: bool = rsGapInRow("cutCases").then(secondTakeover)
  action rsGapBelowRow: bool = rsGapThenRow.then(rsRoundOf("r1"))
  run rsGapBelowRowToldOrder =
    rsGapBelowRow.expect(rsGapsGood and rsOneGapAt("s1", 3) and rsGapsOf("s2") == Set() and bkt.pseq == 4)
  run rsGapBelowRowStopOrder =
    rsGapThenRow.expect(bkt.sign and bkt.pseq == 2 and utime(ent(4).uid) == stime(copyAt(1)))
  run rsGapBelowRowUnseenOrder = rsGapBelowRow.expect(rsUnseenAt(4) and rsNoGaps)




  action rsTwoAbsent: bool =
    rsListsPassed("cutCases").then(rewrite("s1")).then(rewrite("s2")).then(rsPass("s1")).then(rsPass("s1"))
      .then(rsPass("s2")).then(rsPass("s2")).then(logCut(2)).then(publish("B")).then(publish("B"))
      .then(rsNextForBoth("B")).then(r2Takes)
      .then(rsHandled("r2", "s1")).then(rsHandled("r2", "s1")).then(rsHandled("r2", "s1"))
      .then(rsHandled("r2", "s2")).then(rsHandled("r2", "s2")).then(rsHandled("r2", "s2")).then(wk("r2"))
  run rsTwoAbsentToldOrder =
    rsTwoAbsent.expect(rsGapsGood and bkt.pseq == 5 and SESSIONS.forall(s =>
      rsGapsOf(s).map(c => (c.forLog, c.gapTo, c.forUid)) == Set((1, 3, ent(3).uid), (1, 4, ent(4).uid))))
  run rsTwoAbsentOneIdOrder = rsTwoAbsent.expect(rsUnseenAt(5) and SESSIONS.forall(s => rsOneGapAt(s, 3)))
  run rsTwoAbsentUnseenOrder = rsTwoAbsent.expect(rsUnseenAt(5) and rsNoGaps)





  def rsNeverHeld(s: str): Set[int] =
    ghost.cut.filter(u => ghost.due.keys().contains(u) and toGet(s, u) and not(held(s, u)))




  action rsLossAfterGap: bool = logCut(3).then(rewrite("s2")).then(secondTakeover)
  action rsLostUnderRow: bool = rsGapInRow("cutTwice").then(rsLossAfterGap)

  action rsCopyWithoutRow: bool = rsGapStored("cutTwice").then(rsLossAfterGap)



  action rsUnreadCopy: bool = rsGapInRow("cutTwice").then(loseIndex("s1")).then(rsLossAfterGap)
  val rsHalfLost: bool = rsNeverHeld("s1") == Set() and rsNeverHeld("s2").size() == 1
    and rsGapsOf("s1").size() == 1 and rsGapsOf("s2") == Set()
  val rsHalfLostUnseen: bool = rsGapsGood and rsHalfLost and bkt.pseq == 4
  run rsLostUnderRowSignedOrder = rsLostUnderRow.expect(rsLossSigned and rsHalfLost)
  run rsLostUnderRowUnseenOrder = rsLostUnderRow.then(rsRoundOf("r1")).expect(rsHalfLostUnseen)
  run rsCopyWithoutRowSignedOrder = rsCopyWithoutRow.expect(rsLossSigned and rsHalfLost)
  run rsCopyWithoutRowUnseenOrder = rsCopyWithoutRow.then(rsRoundOf("r1")).expect(rsHalfLostUnseen)
  run rsUnreadCopySignedOrder = rsUnreadCopy.expect(rsLossSigned and rsHalfLost)
  run rsUnreadCopyUnseenOrder = rsUnreadCopy.then(repair).then(rsRoundOf("r1")).expect(rsHalfLostUnseen)


  action rsLostCopyUnderRow: bool = rsGapInRow("cutTwice").then(loseCopy(1)).then(rsLossAfterGap)
  run rsLostCopyUnderRowSignedOrder = rsLostCopyUnderRow.expect(rsLossSigned and rsHalfLost)
  run rsLostCopyUnderRowUnseenOrder = rsLostCopyUnderRow.then(rsRoundOf("r1")).expect(rsHalfLostUnseen)





  action rsLowerLost: bool = logCut(2).then(publish("B")).then(publish("B")).then(rsCopy("s1"))
  action rsCopiedFirst: bool = rsListsPassed("cutTwice").then(publish("B")).then(rsCopy("s1"))

  val rsHalfUntold: bool = rsNoStop and GapOnce and NoRepeat and bkt.pseq == 4 and rsNeverHeld("s1") == Set()
    and rsNeverHeld("s2").size() == 1 and rsGapsOf("s2") == Set()


  val rsOnlyNewTold: bool = rsHalfUntold and rsOneGapAt("s1", 3) and not(GapEntryCaused)


  run rsCopyNamesLostSignedOrder =
    rsCopiedFirst.then(rsLowerLost).then(r2Takes).then(rsNewOwnerRound).expect(rsLossSigned)

  action rsRowNamesLost: bool =
    rsCopiedFirst.then(writeRow("r1", "s1")).then(rsLowerLost).then(loseCopy(1)).then(r2Takes)
  run rsRowNamesLostSignedOrder = rsRowNamesLost.then(rsNewOwnerRound).expect(rsLossSigned)
  run rsRowNamesLostUnseenOrder = rsRowNamesLost.then(rsNewOwnerRound).expect(rsOnlyNewTold)



  run rsRowReplacedSignedOrder = rsRowNamesLost.expect(rsLossSigned)
  run rsRowReplacedUnseenOrder =
    rsRowNamesLost.then(writeRow("r2", "s1")).then(secondTakeover).then(rsRoundOf("r1")).expect(rsOnlyNewTold)



  run rsLostCopyAndLogLimitOrder =
    rsCopiedFirst.then(rsLowerLost).then(loseCopy(1)).then(r2Takes).then(rsNewOwnerRound).expect(rsOnlyNewTold)


  run rsLostCopyAndLogNoGapLimitOrder =
    rsCopiedFirst.then(logCut(2)).then(rewrite("s2")).then(publish("B")).then(rsCopy("s1")).then(loseCopy(1))
      .then(r2Takes).then(rsNewOwnerRound).expect(rsHalfUntold and rsNoGaps and GapEntryCaused)




  run rsLostCopyTakenOverNeedlessOrder =
    rsCopiedFirst.then(publish("B")).then(rsCopy("s1")).then(loseCopy(1)).then(r2Takes).then(rsNewOwnerRound)
      .expect(rsNoStop and NoRepeat and not(GapEntryCaused) and not(GapOnce) and bkt.pseq == 4 and rsOneGapAt("s1", 3)
        and rsGapsOf("s2") == Set() and SESSIONS.forall(s => rsNeverHeld(s) == Set()))


  run rsNamedLossSignedOrder = rsRowNamesLost.expect(NamedLossSigned and bkt.sign)
  run rsNamedLossUnsignedOrder = rsRowNamesLost.expect(not(NamedLossSigned) and not(bkt.sign))








  val rsNamedUntold: bool = rsNoStop and rsNoGaps and GapOnce and NoRepeat and bkt.pseq == 3 and ent(3).kind == "list"
    and rsNeverHeld("s1") == Set() and rsNeverHeld("s2").size() == 1
    and mbox.copies.exists(c => c.logId == log.id and c.seq <= bkt.pseq and ghost.cut.contains(c.uid))
  action rsLostToList: bool = logCut(2).then(rewrite("s2"))
  action rsPassesList: bool = rsHandled("r2", "s1").then(rsHandled("r2", "s2")).then(wk("r2"))


  action rsLedBeforeWrite: bool = rsCopiedFirst.then(r2Takes).then(rsLostToList).then(rsPassesList)
  run rsLedBeforeWriteSignedOrder = rsLedBeforeWrite.expect(rsLossSigned)
  run rsLedBeforeWriteUnseenOrder = rsLedBeforeWrite.expect(rsNamedUntold)


  action rsLedAfterWrite: bool =
    rsCopiedFirst.then(r2Takes).then(writeRow("r2", "s1")).then(rsLostToList).then(rsPassesList)
  run rsLedAfterWriteSignedOrder = rsLedAfterWrite.expect(rsLossSigned)
  run rsLedAfterWriteUnseenOrder = rsLedAfterWrite.expect(rsNamedUntold)


  action rsStaleTakeover: bool =
    rsCopiedFirst.then(rsLostToList).then(pause("r1")).then(rsTakesStale("r2")).then(rsPassesList)
  run rsStaleTakeoverSignedOrder = rsStaleTakeover.expect(rsLossSigned)
  run rsStaleTakeoverUnseenOrder = rsStaleTakeover.expect(rsNamedUntold)



  action rsCopyOnItsWay: bool =
    rsListsPassed("cutTwice").then(publish("B")).then(rsPass("s1")).then(pushAny).then(r2Takes)

  action rsLatePassed: bool = rsCopyOnItsWay.then(rsLostToList).then(rsPassesList).then(storeAny)
  val rsSignedAtThree: bool = AtLeastOnce and SignOnlyAfterLoss and bkt.sign and bkt.pseq == 3
  run rsLateAfterLossSignedOrder = rsLatePassed.then(followTail("r2")).expect(rsSignedAtThree)
  run rsLateAfterLossUnseenOrder =
    rsLatePassed.then(followTail("r2")).then(if (bkt.sign) unchangedAll else wk("r2")).expect(rsNamedUntold)


  action rsLateBeforeLoss: bool =
    rsCopyOnItsWay.then(storeAny).then(followTail("r2")).then(writeRow("r2", "s1")).then(rsLostToList)
      .then(rsPassesList)
  run rsLateBeforeLossSignedOrder = rsLateBeforeLoss.expect(rsLossSigned)
  run rsLateBeforeLossUnseenOrder = rsLateBeforeLoss.expect(rsNamedUntold)


  action rsLateNextOwner: bool =
    rsLatePassed.then(secondTakeover).then(if (bkt.sign) unchangedAll else wk("r1"))
  run rsLateNextOwnerSignedOrder = rsLateNextOwner.expect(rsSignedAtThree and NamedLossSigned)
  run rsLateNextOwnerUnseenOrder = rsLateNextOwner.expect(rsNamedUntold and not(NamedLossSigned))





  action rsPlaceLostAfterCopy: bool =
    pause("r1").then(rsPlaceGone).then(takeover("r2")).then(rsNewOwnerRound).then(rsNewOwnerRound)
  action rsLowerThenCopied: bool =
    rsCopiedFirst.then(rsLostToList).then(publish("B")).then(rsPass("s2")).then(rsCopy("s2"))
  val rsPlaceLossUntold: bool = rsNoStop and rsNoGaps and GapOnce and NoRepeat and bkt.pseq == 4 and ghost.alerts == 1
    and rsNeverHeld("s1") == Set() and rsNeverHeld("s2").size() == 1
  action rsNewestNamesLost: bool = rsLowerThenCopied.then(rsPlaceLostAfterCopy)
  run rsPlaceLossNamedSignedOrder =
    rsNewestNamesLost.expect(AtLeastOnce and SignOnlyAfterLoss and bkt.sign and bkt.pseq < 3 and ghost.alerts == 1)
  run rsPlaceLossNamedUnseenOrder = rsNewestNamesLost.expect(rsPlaceLossUntold and not(NamedLossSigned))


  run rsPlaceLossOlderCopyLimitOrder =
    rsLowerThenCopied.then(rsCopy("s1")).then(rsPlaceLostAfterCopy).expect(rsPlaceLossUntold and NamedLossSigned)






  action rsPlacePastCopy: bool =
    rsGapInRow("cutTwice").then(rsHandled("r2", "s1")).then(rsHandled("r2", "s2")).then(rsHandled("r2", "s2"))
      .then(followTail("r2")).then(wk("r2")).then(wk("r2"))
      .then(all { rsPlacesAt(4, mbox.last), unchangedAll })
      .then(logCut(3)).then(publish("B")).then(secondTakeover)
  run rsPlacePastCopySignedOrder =
    rsPlacePastCopy.expect(AtLeastOnce and SignOnlyAfterLoss and bkt.sign and bkt.pseq == 4 and not(heldOrTold(4)))



  def rsPlacesAt(place: int, mailbox: int): bool = rsMailboxPlaceKept and bkt.pseq == place and bkt.m == mailbox
  run rsMailboxPlaceKeptOrder =
    rsListsPassed("cutCases").then(publish("B")).then(publish("B")).then(rsCopy("s1")).then(rsCopy("s1")).then(wk("r1"))
      .then(all { rsPlacesAt(2, 0), unchangedAll }).then(rsCopy("s2")).then(wk("r1")).then(wk("r1"))
      .then(all { rsPlacesAt(3, 1), unchangedAll }).then(rsCopy("s2")).then(wk("r1")).then(wk("r1"))
      .expect(rsPlacesAt(4, 4) and rsGapsGood and rsNoGaps)






  def rsGapTells(s: str, u: int): bool = rsGapsOf(s).exists(c => utime(c.forUid) <= utime(u))
  val rsLostInSilence: bool = not(bkt.sign) and SESSIONS.forall(s =>
    rsNeverHeld(s).size() == 1 and rsNeverHeld(s).forall(u => not(rsGapTells(s, u))))


  action rsLostListRead: bool = rsListsPassed("cutCases").then(rewrite("s1")).then(rsPass("s1")).then(rsPass("s2"))

  action rsUnreadLost: bool = publish("B").then(logCut(2)).then(publish("B"))

  action rsNextCopied: bool = rsUnreadLost.then(rsNextForBoth("B"))



  action rsLostBesideGap: bool = rsLostListRead.then(rsNextCopied).then(r2Takes).then(rsNewOwnerRound)
  run rsLostBesideGapLimitOrder = rsLostBesideGap.expect(rsGapTold and bkt.pseq == 4 and rsLostInSilence)
  run rsLostBesideGapUnseenOrder = rsLostBesideGap.expect(rsUnseenAt(4) and rsNoGaps and rsLostInSilence)

  action rsLostBesideRow: bool =
    rsLostListRead.then(writeRow("r1", "s1")).then(all { bkt.keys.get("s1").e == ent(3).uid, unchangedAll })
      .then(rsNextCopied).then(r2Takes).then(rsNewOwnerRound)
  run rsLostBesideRowSignedOrder = rsLostBesideRow.expect(rsLossSigned)
  run rsLostBesideRowUnseenOrder = rsLostBesideRow.expect(rsGapTold and bkt.pseq == 4 and rsLostInSilence)

  run rsLostWithoutGapLimitOrder =
    rsLostListRead.then(rsUnreadLost).then(publish("B")).then(r2Takes).then(rsNewOwnerRound)
      .expect(rsGapsGood and rsNoGaps and bkt.pseq == 4 and rsLostInSilence)

  run rsLostAloneLimitOrder =
    rsListsPassed("cutCases").then(publish("B")).then(logCut(2)).then(rsNextForBoth("B")).then(wk("r1"))
      .expect(rsGapsGood and rsNoGaps and bkt.pseq == 3 and rsLostInSilence)


  action rsLostAtPlace: bool =
    rsLostListRead.then(wk("r1")).then(rsNextCopied).then(r2Takes)
      .then(if (bkt.sign) unchangedAll else
        rsHandledIfAny("r2", "s1").then(rsHandledIfAny("r2", "s2")).then(wk("r2")))

  run rsLostAtPlaceTakeoverOrder =
    rsLostListRead.then(wk("r1")).then(rsNextCopied).then(r2Takes)
      .expect(AtLeastOnce and SignOnlyAfterLoss and bkt.sign and bkt.pseq == 3)
  run rsLostAtPlaceSignedOrder =
    rsLostAtPlace.expect(AtLeastOnce and SignOnlyAfterLoss and bkt.sign and bkt.pseq == 3 and rsNoGaps)
  run rsLostAtPlaceUnseenOrder = rsLostAtPlace.expect(rsUnseenAt(4) and rsNoGaps)

  run rsLostEarlyLookSignedOrder = rsLostListRead.then(rsUnreadLost).then(wk("r1")).expect(rsLossSigned)

  action rsLostLateLook: bool = rsLostListRead.then(rsNextCopied).then(wk("r1"))
  run rsLostLateLookSignedOrder = rsLostLateLook.expect(rsLossSigned)
  run rsLostLateLookUnseenOrder = rsLostLateLook.expect(rsUnseenAt(4) and rsNoGaps)


  run rsNumberLeftEmptySignedOrder =
    rsListsPassed("cutCases").then(rsNextForBoth("B")).then(logCut(2)).then(wk("r1")).expect(rsLossSigned)
}





module wayALossNearOldLog {
  import wayA.* from "./way_a"
  import wayARuns.* from "./way_a"
  import wayAReadService.* from "./way_a"


  action rsReplaced(k: int): bool =
    rsListsPassed("oldLog").then(rsNextForBoth("B")).then(rsNextForBoth("B")).then(wk("r1"))
      .then(logRestore(k)).then(reconnect("r2")).then(readIds("r2")).then(r2Takes)
  action rsThreeNew: bool = publish("B").then(publish("B")).then(publish("B"))
  action rsBothOnce: bool = rsHandled("r2", "s1").then(rsHandled("r2", "s2"))

  action rsListStands: bool =
    rsReplaced(2).then(rsThreeNew).then(rsBothOnce).then(rsBothOnce).then(rsBothOnce).then(wk("r2"))

  action rsListReturns(s: str): bool =
    val q = log.last + 1
    val e = rsListAgain(s)
    all {
      allowed("rewrite"), rsTaken(s),
      log' = { ...log, last: q, ents: log.ents.put(q, e) }, env' = { ...spend("rewrite"), uid: e.uid },
      rs' = { ...rs, copies: rs.copies.set(s, rsCopyNow(s, q, e)) },
      mbox' = mbox, bkt' = bkt, nodes' = nodes, wire' = wire, ghost' = ghost,
      backup' = backup, rsg' = rsg, ses' = ses, priv' = priv,
    }

  action rsListArrives: bool =
    rsReplaced(0).then(all { SESSIONS.forall(s => nodes.get("r2").key.get(s).mlog == 1), unchangedAll })
      .then(rsListReturns("s1")).then(rsListReturns("s2")).then(rsThreeNew)
      .then(rsBothOnce).then(rsBothOnce).then(rsBothOnce).then(rsBothOnce).then(rsBothOnce).then(wk("r2"))

  def rsNewCopies(s: str): Set[Copy] = copiesOf(s).filter(c => c.logId == 2 and c.gapTo == 0)
  def rsEachGets(numbers: Set[int]): bool = log.id == 2 and bkt.plog == 2 and bkt.pseq == 5 and Order and NoRepeat
    and not(bkt.sign) and SESSIONS.forall(s =>
      rsNewCopies(s).size() == numbers.size() and rsNewCopies(s).map(c => c.seq) == numbers)


  val rsOldLogKept: bool = rsEachGets(Set(3, 4, 5)) and AtLeastOnce and rsNoGaps
  val rsOldLogSilent: bool = rsEachGets(Set(5)) and not(AtLeastOnce) and rsNoGaps
  val rsOldLogTold: bool = rsEachGets(Set(5)) and AtLeastOnce and GapEntryCaused and GapOnce and SESSIONS.forall(s =>
    rsGapsOf(s).map(c => (c.forLog, c.gapTo, c.forUid)) == Set((2, 3, ent(3).uid), (2, 4, ent(4).uid)))
  run rsListStandsKeptOrder = rsListStands.expect(rsOldLogKept)
  run rsListStandsSilentOrder = rsListStands.expect(rsOldLogSilent)
  run rsListStandsToldOrder = rsListStands.expect(rsOldLogTold)
  run rsListArrivesKeptOrder = rsListArrives.expect(rsOldLogKept)
  run rsListArrivesSilentOrder = rsListArrives.expect(rsOldLogSilent)
  run rsListArrivesToldOrder = rsListArrives.expect(rsOldLogTold)
}
