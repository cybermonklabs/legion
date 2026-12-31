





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
    and not(rsLookTakes(nodes.get(bkt.owner)).exists(x => rsNotThere(x)))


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


  action rsTakesBack(r: str): bool = resume(r).then(rsFormerLearns(r)).then(takeover(r))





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









  action rsReusedGoesOn: bool =
    rsHandled("r2", "s1").then(rsHandled("r2", "s2")).then(loseCopy(1)).then(loseCopy(2))
      .then(pause("r2")).then(rsTakesBack("r1")).then(if (bkt.sign) unchangedAll else
        rsHandled("r1", "s1").then(rsHandled("r1", "s1")).then(rsHandled("r1", "s1"))
          .then(rsHandled("r1", "s2")).then(rsHandled("r1", "s2")).then(rsHandled("r1", "s2")).then(wk("r1")))
  action rsReusedNumber: bool =
    rsNoLostReadyIn("cutTwice").then(rsHandled("r2", "s1")).then(rsHandled("r2", "s1"))
      .then(rsHandled("r2", "s2")).then(rsHandled("r2", "s2"))
      .then(logCut(2)).then(publish("B")).then(rewrite("s1")).then(publish("B"))
      .then(rsAgainOr("r2")).then(if (bkt.sign) unchangedAll else rsReusedGoesOn)
  val rsNumberReused: bool =
    ent(3).kind == "msg" and ent(4).kind == "list" and SESSIONS.forall(s => not(held(s, ent(3).uid)))
  run rsReusedNumberSignedOrder =
    rsReusedNumber.expect(rsLossSigned and rsNumberReused and GapEntryCaused and GapOnce and NoRepeat
      and SESSIONS.forall(s => rsGapsOf(s).map(c => c.gapTo) == Set(3) and not(toldBefore(s, 3, mbox.last + 1))))
  run rsReusedNumberUnseenOrder = rsReusedNumber.expect(rsUnseenAt(5) and rsNumberReused)

  run rsReusedNumberEarlySignOrder =
    rsReusedNumber.expect(rsLossSigned and rsNumberReused and rsNoGaps and bkt.owner == "r2"
      and not(rsCompared(nodes.get("r2"))) and SESSIONS.forall(s => copiesOf(s).map(c => c.seq) == Set(4)))




  action rsCopyAboveAbsent(profile: str): bool =
    rsListsPassed(profile).then(rewrite("s1")).then(rsPass("s1")).then(rsPass("s2")).then(logCut(2))
      .then(publish("B")).then(publish("B")).then(rsCopy("s1")).then(r2Takes)
  action rsGapStored(profile: str): bool = rsCopyAboveAbsent(profile).then(rsHandled("r2", "s1"))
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
    rsRowNamesLost.then(if (bkt.sign) unchangedAll else
      writeRow("r2", "s1").then(secondTakeover).then(rsRoundOf("r1"))).expect(rsOnlyNewTold)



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
  action rsPassesListAs(r: str): bool =
    if (bkt.sign) unchangedAll else rsHandled(r, "s1").then(rsHandled(r, "s2")).then(wk(r))
  action rsPassesList: bool = rsPassesListAs("r2")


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



  action rsCopyOnItsWay(profile: str): bool =
    rsListsPassed(profile).then(publish("B")).then(rsPass("s1")).then(pushAny).then(r2Takes)

  action rsLatePassed: bool = rsCopyOnItsWay("cutTwice").then(rsLostToList).then(rsPassesList).then(storeAny)
  val rsSignedAtThree: bool = AtLeastOnce and SignOnlyAfterLoss and bkt.sign and bkt.pseq == 3
  run rsLateAfterLossSignedOrder = rsLatePassed.then(followTail("r2")).expect(rsSignedAtThree)
  run rsLateAfterLossUnseenOrder =
    rsLatePassed.then(followTail("r2")).then(if (bkt.sign) unchangedAll else wk("r2")).expect(rsNamedUntold)



  action rsLateUnread: bool =
    rsCopiedFirst.then(rsCopy("s2")).then(publish("B")).then(rsPass("s1")).then(pushAny).then(r2Takes)
      .then(writeRow("r2", "s1")).then(storeAny).then(logCut(3)).then(rewrite("s2"))
      .then(rsHandled("r2", "s1")).then(rsHandled("r2", "s2")).then(rsPassesList)
  val rsHalfLostAtFour: bool = bkt.pseq == 4 and rsNeverHeld("s1") == Set() and rsNeverHeld("s2").size() == 1
    and rsg.readOwes != Set()
  run rsLateUnreadOpenOrder = rsLateUnread.expect(rsNoStop and rsHalfLostAtFour and StoredReadLossTold)
  run rsLateUnreadSignedOrder =
    rsLateUnread.then(followTail("r2")).expect(AtLeastOnce and SignOnlyAfterLoss and bkt.sign and StoredReadLossTold)
  run rsLateUnreadUnseenOrder =
    rsLateUnread.then(followTail("r2")).expect(rsNoStop and rsHalfLostAtFour and not(StoredReadLossTold))


  action rsLateBeforeLoss: bool =
    rsCopyOnItsWay("cutTwice").then(storeAny).then(followTail("r2")).then(writeRow("r2", "s1")).then(rsLostToList)
      .then(rsPassesList)
  run rsLateBeforeLossSignedOrder = rsLateBeforeLoss.expect(rsLossSigned)
  run rsLateBeforeLossUnseenOrder = rsLateBeforeLoss.expect(rsNamedUntold)



  action rsLateNextOwner: bool =
    rsLatePassed.then(secondTakeover).then(if (bkt.sign) unchangedAll else wk("r1"))
  run rsLateNextOwnerSignedOrder = rsLateNextOwner.expect(rsSignedAtThree and NamedLossSigned)
  run rsLateNextOwnerUnseenOrder = rsLateNextOwner.expect(rsNamedUntold and not(NamedLossSigned))






  val rsEntryUntold: bool = rsGapsGood and bkt.pseq == 3 and ent(3).kind == "list" and rsNeverHeld("s2").size() == 2
    and rsGapsOf("s2") == Set() and rsGapsOf("s1").size() == 1
    and rsGapsOf("s1").forall(c => c.gapTo == 3 and ghost.cut.contains(c.forUid))


  action rsGapAbovePlace: bool =
    rsGapStored("cutTwice").then(loseCopy(1)).then(rsLostToList).then(secondTakeover).then(rsPassesListAs("r1"))
  run rsGapAbovePlaceSignedOrder = rsGapAbovePlace.expect(rsLossSigned and NamedLossSigned)
  run rsGapAbovePlaceUnseenOrder = rsGapAbovePlace.expect(rsEntryUntold and not(NamedLossSigned))



  action rsGapOnItsWay(profile: str): bool =
    rsCopyAboveAbsent(profile).then(handle("r2", "s1", false)).then(pushAny).then(loseIndex("s1"))
      .then(pause("r2")).then(rsTakesBack("r1"))
  action rsGapLands: bool = repair.then(storeAny).then(loseCopy(1))

  action rsLateGapBeforeLoss: bool =
    rsGapOnItsWay("cutTwice").then(rsGapLands).then(followTail("r1")).then(writeRow("r1", "s1")).then(rsLostToList)
      .then(rsPassesListAs("r1"))
  run rsLateGapBeforeLossSignedOrder = rsLateGapBeforeLoss.expect(rsLossSigned)
  run rsLateGapBeforeLossUnseenOrder = rsLateGapBeforeLoss.expect(rsEntryUntold)

  action rsLateGapNextOwner: bool =
    rsGapOnItsWay("cutTwice").then(rsLostToList).then(rsPassesListAs("r1")).then(rsGapLands).then(pause("r1"))
      .then(rsTakesBack("r2")).then(if (bkt.sign) unchangedAll else wk("r2"))
  run rsLateGapNextOwnerSignedOrder = rsLateGapNextOwner.expect(rsSignedAtThree and NamedLossSigned)
  run rsLateGapNextOwnerUnseenOrder = rsLateGapNextOwner.expect(rsEntryUntold and not(NamedLossSigned))




  action rsReadByBoth: bool = followTail("r2").then(if (bkt.sign) unchangedAll else secondTakeover)
  val rsBothWentOn: bool = rsNoStop and rsNoGaps and GapOnce and NoRepeat and NamedLossSigned and bkt.owner == "r1"


  action rsLateOldLogCopy: bool =
    rsCopyOnItsWay("cutCases").then(storeAny).then(logRestore(2)).then(reconnect("r2")).then(readIds("r2"))
      .then(wk("r2")).then(rewrite("s2")).then(rsPassesList).then(rsReadByBoth)
  val rsOldCopyStands: bool = log.id == 2 and bkt.pseq == 3 and copyAt(1).logId == 1 and copyAt(1).seq == 3
  run rsLateOldLogCopyNoStopOrder = rsLateOldLogCopy.expect(rsBothWentOn and rsOldCopyStands)
  run rsLateOldLogCopyStopOrder = rsLateOldLogCopy.expect(rsNeedlessStop and rsOldCopyStands)




  action rsLateAgedCopy: bool =
    rsCopyOnItsWay("cutCases").then(rsRefusedFor("s1")).then(rsHandled("r2", "s2"))
      .then(rewrite("s1")).then(rewrite("s2")).then(rsNewOwnerRound)
      .then(tick(MAXAGE)).then(ageLog).then(ageLog).then(ageLog).then(reconnect("r2")).then(readIds("r2"))
      .then(rsReadByBoth)
  val rsAgedCopyStands: bool = log.first == 4 and bkt.pseq == 5 and copyAt(1).logId == 1 and copyAt(1).seq == 3
  run rsLateAgedCopyNoStopOrder = rsLateAgedCopy.expect(rsBothWentOn and rsAgedCopyStands)
  run rsLateAgedCopyStopOrder = rsLateAgedCopy.expect(rsNeedlessStop and rsAgedCopyStands)



  action rsReadByNext: bool =
    followTail("r1").then(if (bkt.sign) unchangedAll else
      pause("r1").then(resume("r2")).then(reconnect("r2")).then(readIds("r2")).then(takeover("r2")))
  val rsNextWentOn: bool = rsGapsGood and NamedLossSigned and bkt.owner == "r2"
  val rsStoppedByRight: bool = bkt.sign and not(mbox.copies.exists(c => rsLostToAll(rsNamesOne(c))))

  action rsLateOldLogGap: bool =
    rsGapOnItsWay("restoredCases").then(rsGapLands).then(rsComesBack(2)).then(r1Again).then(wk("r1"))
      .then(rewrite("s2")).then(rsPassesListAs("r1")).then(rsReadByNext)
  val rsOldGapStands: bool =
    log.id == 2 and bkt.pseq == 3 and rsGapsOf("s1").map(c => (c.forLog, c.gapTo)) == Set((1, 3))
  run rsLateOldLogGapNoStopOrder = rsLateOldLogGap.expect(rsNextWentOn and rsOldGapStands)
  run rsLateOldLogGapStopOrder = rsLateOldLogGap.expect(rsStoppedByRight and rsOldGapStands)

  action rsLateAgedGap: bool =
    rsTwoOwnersGapIn("restoredCases").then(rewrite("s1")).then(rewrite("s2")).then(rsRoundOf("r1"))
      .then(tick(MAXAGE)).then(ageLog).then(ageLog).then(ageLog).then(r1Again).then(rsReadByNext)
  val rsAgedGapStands: bool = log.first == 4 and bkt.pseq == 6 and rsGapsOf("s1").map(c => c.gapTo) == Set(3)
  run rsLateAgedGapNoStopOrder = rsLateAgedGap.expect(rsNextWentOn and rsAgedGapStands)
  run rsLateAgedGapStopOrder = rsLateAgedGap.expect(rsStoppedByRight and rsAgedGapStands)






  action rsComesBack(k: int): bool = logRestore(k).then(rsConfirmLog)

  def rsOldUntold(place: int): bool = rsNoStop and rsNoGaps and GapOnce and NoRepeat and log.id == 2 and bkt.plog == 2
    and bkt.pseq == place and ent(place).kind == "list" and rsNeverHeld("s2").size() == 1

  def rsSignedUnplaced(place: int): bool =
    AtLeastOnce and SignOnlyAfterLoss and bkt.sign and log.id == 2 and bkt.plog == 1 and bkt.pseq == place
  val rsSignedPlaced: bool = rsLossSigned and log.id == 2 and bkt.plog == 2


  action rsFirstPlace: bool = rsComesBack(3).then(r1Again).then(wk("r1"))

  action rsTakenBelowLimit: bool =
    rsFirstPlace.then(rsLostToList).then(reconnect("r2")).then(readIds("r2")).then(r2Takes).then(rsPassesList)


  action rsLimitOldCopy: bool =
    rsListsPassed("restoredCases").then(publish("B")).then(rsCopy("s1")).then(rsTakenBelowLimit)
  run rsLimitOldCopySignedOrder = rsLimitOldCopy.expect(rsSignedPlaced and NamedLossSigned)
  run rsLimitOldCopyUnseenOrder = rsLimitOldCopy.expect(rsOldUntold(3) and rsNeverHeld("s1") == Set())

  action rsLimitNextOwner: bool = rsListsPassed("restoredCases").then(publish("B")).then(rsTakenBelowLimit)
  run rsLimitNextOwnerSignedOrder = rsLimitNextOwner.expect(rsSignedPlaced and NamedLossSigned)
  run rsLimitNextOwnerUnseenOrder = rsLimitNextOwner.expect(rsOldUntold(3) and not(NamedLossSigned))

  action rsLimitRunning: bool =
    rsListsPassed("restoredCases").then(publish("B")).then(rsFirstPlace).then(rsLostToList)
      .then(rsPassesListAs("r1"))
  run rsLimitRunningSignedOrder = rsLimitRunning.expect(rsSignedPlaced)
  run rsLimitRunningUnseenOrder = rsLimitRunning.expect(rsOldUntold(3))



  val rsFirstPlaceUnseen: bool =
    rsNoStop and rsNoGaps and bkt.plog == 2 and bkt.pseq == 2 and ent(3).kind == "list"

  action rsLimitLedRunning: bool =
    rsListsPassed("restoredCases").then(publish("B")).then(rsComesBack(3)).then(r1Again).then(rsLookAgain("r1"))
      .then(rsLostToList)
  run rsLimitLedRunningSignedOrder =
    rsLimitLedRunning.expect(not(rsMayPlace(nodes.get("r1")))).then(wk("r1")).expect(rsSignedUnplaced(2))
  run rsLimitLedRunningUnseenOrder = rsLimitLedRunning.then(wk("r1")).expect(rsFirstPlaceUnseen)

  action rsLimitLedNewOwner: bool =
    rsListsPassed("restoredCases").then(publish("B")).then(rsCopy("s1")).then(rsComesBack(3))
      .then(reconnect("r2")).then(readIds("r2")).then(r2Takes).then(rsLookAgain("r2")).then(writeRow("r2", "s1"))
      .then(writeM("r2")).then(rsLostToList)
  run rsLimitLedNewOwnerSignedOrder =
    rsLimitLedNewOwner.expect(not(rsMayPlace(nodes.get("r2")))).then(wk("r2")).expect(rsSignedUnplaced(2))
  run rsLimitLedNewOwnerUnseenOrder = rsLimitLedNewOwner.then(wk("r2")).expect(rsFirstPlaceUnseen)


  run rsLimitLedTwiceNoStopOrder =
    rsListsPassed("restoredCases").then(publish("B")).then(rsComesBack(3)).then(publish("B")).then(r1Again)
      .then(rsLookAgain("r1")).then(logCut(3)).then(rewrite("s2")).expect(not(rsMayPlace(nodes.get("r1"))))
      .then(rsLookAgain("r1")).then(logCut(3)).then(rewrite("s2")).expect(not(rsMayPlace(nodes.get("r1"))))
      .then(wk("r1")).expect(rsNoStop and rsNoGaps and log.lead.id == 4 and bkt.plog == 2 and bkt.pseq == 2)



  action rsGoesOnAfterLoss: bool = r1Again.then(wk("r1")).then(rsPassesListAs("r1"))
  action rsLimitAfterPlace: bool =
    rsListsPassed("restoredCases").then(publish("B")).then(rsComesBack(3)).then(rsLostToList).then(rsGoesOnAfterLoss)
  run rsLimitAfterPlaceSignedOrder = rsLimitAfterPlace.expect(rsSignedUnplaced(2))
  run rsLimitAfterPlaceUnseenOrder = rsLimitAfterPlace.expect(rsOldUntold(3))

  action rsLimitFromPlace: bool =
    rsListsPassed("restoredCases").then(rewrite("s1")).then(rsPass("s1")).then(rsPass("s2")).then(wk("r1"))
      .then(publish("B")).then(rsComesBack(4)).then(logCut(2)).then(rewrite("s1")).then(rewrite("s2"))
      .then(rsGoesOnAfterLoss)
  run rsLimitFromPlaceSignedOrder = rsLimitFromPlace.expect(rsSignedUnplaced(3))
  run rsLimitFromPlaceUnseenOrder = rsLimitFromPlace.expect(rsOldUntold(4))


  action rsPlacePastS2: bool = all {
    bkt' = { ...bkt, pseq: nodes.get("r1").sc.get("s1") - 1 },
    env' = env, log' = log, mbox' = mbox, nodes' = nodes, wire' = wire, ghost' = ghost, keepRest,
  }
  action rsLimitBelowPlace: bool =
    rsListsPassed("restoredCases").then(publish("B")).then(publish("B")).then(rsCopy("s1")).then(rsCopy("s1"))
      .then(writeRow("r1", "s1")).then(rsPlacePastS2).then(rsComesBack(3)).then(rsLostToList)
      .then(r1Again).then(wk("r1")).then(if (bkt.sign) unchangedAll else rsHandled("r1", "s2").then(wk("r1")))
  run rsLimitBelowPlaceSignedOrder = rsLimitBelowPlace.expect(rsSignedUnplaced(4))
  run rsLimitBelowPlaceUnseenOrder = rsLimitBelowPlace.expect(rsOldUntold(3) and rsNeverHeld("s1") == Set())


  action rsLimitStartLost: bool =
    rsListsPassed("restoredCases").then(publish("B")).then(rsComesBack(3)).then(loseStart).then(r1Again).then(wk("r1"))
  run rsLimitStartLostSignedOrder = rsLimitStartLost.expect(rsSignedUnplaced(2) and log.first == 4)
  run rsLimitStartLostUnseenOrder =
    rsLimitStartLost.expect(rsNoStop and rsNoGaps and bkt.plog == 2 and bkt.pseq == 2 and log.first == 4)




  action rsLimitNoLoss: bool =
    rsListsPassed("restoredCases").then(rsNextForBoth("B")).then(rsNextForBoth("B")).then(rsComesBack(3))
      .then(publish("B")).then(reconnect("r2")).then(readIds("r2")).then(r2Takes).then(rsNewOwnerRound)
  run rsLimitNoLossNoStopOrder =
    rsLimitNoLoss.expect(rsNoStop and rsNoGaps and NamedLossSigned and bkt.plog == 2 and bkt.pseq == 4)
  run rsLimitNoLossStopOrder = rsLimitNoLoss.expect(rsNeedlessStop and bkt.plog == 1)

  action rsLimitAged: bool =
    rsListsPassed("restoredCases").then(publish("B")).then(rsComesBack(3)).then(rewrite("s1")).then(rewrite("s2"))
      .then(tick(MAXAGE)).then(ageLog).then(ageLog).then(ageLog).then(r1Again).then(wk("r1"))
  run rsLimitAgedNoStopOrder = rsLimitAged.expect(rsNoStop and log.first == 4 and bkt.plog == 2 and bkt.pseq == 2)
  run rsLimitAgedStopOrder = rsLimitAged.expect(rsNeedlessStop and log.first == 4 and bkt.plog == 1)





  action rsSecondLoss: bool =
    rsListsPassed("valueCases").then(publish("B")).then(publish("B")).then(rsComesBack(4)).then(r1Again)
      .then(wk("r1")).then(rsCopy("s1")).then(rsCopy("s2")).then(wk("r1")).then(logCut(2))
      .then(publish("B")).then(publish("B")).then(wk("r1"))

  run rsSecondLossSignStandsOrder =
    rsSecondLoss.expect(bkt.sign and AtLeastOnce).then(logCut(3))
      .expect(AtLeastOnce and SignOnlyAfterLoss and bkt.sign and bkt.pseq == 3 and log.last == 3)



  action rsSecondLossRecovered: bool =
    rsSecondLoss.then(logCut(3)).then(rsComesBack(3)).then(r1Again).then(wk("r1"))
      .then(rsHandledIfAny("r1", "s1")).then(rsHandledIfAny("r1", "s2")).then(wk("r1"))
  run rsSecondLossRecoveredToldOrder =
    rsSecondLossRecovered.expect(rsNoStop and rsNoGaps and log.id == 3 and bkt.plog == 3 and bkt.pseq == 3
      and SESSIONS.forall(s => held(s, ent(3).uid)))
  run rsSecondLossRecoveredUnseenOrder = rsSecondLossRecovered.expect(rsUnseenAt(3) and log.id == 3)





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
      .expect(rsPlacesAt(2, 0)).then(rsCopy("s2")).then(wk("r1")).then(wk("r1"))
      .expect(rsPlacesAt(3, 1)).then(rsCopy("s2")).then(wk("r1")).then(wk("r1"))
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








  def silentTold(id: int, n: int, u: int): bool = not(ghost.due.keys().contains(u)) or SESSIONS.forall(s =>
    not(toGet(s, u)) or rsReadLossTold((s, id, id + 1, n, u)) or rsGapReaches((s, id, id + 1, n, u), ""))


  val silentNone: bool = AtLeastOnce and PlaceReadLossTold
    and ghost.cutNums.forall(x => silentTold(x._1, x._2, x._3))
    and rsg.lostMail.forall(x => x._1 == log.id or silentTold(x._1, 0, x._2))


  action silentPlaced(n: int): bool = all { bkt.sign or (bkt.plog == log.id and bkt.pseq >= n), unchangedAll }

  action silentGoesOn(r: str): bool = if (bkt.sign) unchangedAll else
    rsHandledIfAny(r, "s1").then(rsHandledIfAny(r, "s1")).then(rsHandledIfAny(r, "s1"))
      .then(rsHandledIfAny(r, "s2")).then(rsHandledIfAny(r, "s2")).then(rsHandledIfAny(r, "s2")).then(wk(r))



  run rsRestoredLookTold = rsRestoredLook.then(silentGoesOn("r1")).then(silentPlaced(3)).expect(silentNone)
  run rsRestoredTakeoverTold =
    rsRestoredWhole.then(reconnect("r2")).then(readIds("r2")).then(r2Takes).then(silentGoesOn("r2"))
      .then(silentPlaced(3)).expect(silentNone)
  run rsRestoredLostListTold =
    rsRestoredWhole.then(silentGoesOn("r1")).then(rewrite("s1")).then(rsPass("s1")).then(rsPass("s2"))
      .then(logCut(3)).then(publish("B")).then(rsNextForBoth("B")).then(rsTakenAfterRestore)
      .then(silentGoesOn("r2")).then(silentPlaced(5)).expect(silentNone)
  run rsRestoredHeldTold =
    rsRestoredWhole.then(publish("B")).then(rsHandledIfAny("r1", "s1")).then(rsHandledIfAny("r1", "s1"))
      .then(rsHandledIfAny("r1", "s1")).then(rsTakenAfterRestore).then(silentGoesOn("r2")).then(silentPlaced(4))
      .expect(silentNone)


  run rsLateOldLogCopyTold = rsLateOldLogCopy.then(silentGoesOn("r1")).then(silentPlaced(3)).expect(silentNone)
  run rsLateOldLogGapTold = rsLateOldLogGap.then(silentGoesOn("r2")).then(silentPlaced(3)).expect(silentNone)
  run rsLimitOldCopyTold = rsLimitOldCopy.then(silentGoesOn("r2")).then(silentPlaced(3)).expect(silentNone)
  run rsLimitNextOwnerTold = rsLimitNextOwner.then(silentGoesOn("r2")).then(silentPlaced(3)).expect(silentNone)
  run rsLimitRunningTold = rsLimitRunning.then(silentGoesOn("r1")).then(silentPlaced(3)).expect(silentNone)
  run rsLimitLedRunningTold =
    rsLimitLedRunning.then(wk("r1")).then(silentGoesOn("r1")).then(silentPlaced(3)).expect(silentNone)
  run rsLimitLedNewOwnerTold =
    rsLimitLedNewOwner.then(wk("r2")).then(silentGoesOn("r2")).then(silentPlaced(3)).expect(silentNone)
  run rsLimitLedTwiceTold =
    rsListsPassed("restoredCases").then(publish("B")).then(rsComesBack(3)).then(publish("B")).then(r1Again)
      .then(rsLookAgain("r1")).then(logCut(3)).then(rewrite("s2")).then(rsLookAgain("r1")).then(logCut(3))
      .then(rewrite("s2")).then(wk("r1")).then(silentGoesOn("r1")).then(silentPlaced(4)).expect(silentNone)
  run rsLimitAfterPlaceTold = rsLimitAfterPlace.then(silentGoesOn("r1")).then(silentPlaced(3)).expect(silentNone)
  run rsLimitFromPlaceTold = rsLimitFromPlace.then(silentGoesOn("r1")).then(silentPlaced(4)).expect(silentNone)
  run rsLimitBelowPlaceTold = rsLimitBelowPlace.then(silentGoesOn("r1")).then(silentPlaced(3)).expect(silentNone)
  run rsLimitNoLossTold = rsLimitNoLoss.then(silentGoesOn("r2")).then(silentPlaced(4)).expect(silentNone)
  run rsLimitAgedTold = rsLimitAged.then(silentGoesOn("r1")).then(silentPlaced(5)).expect(silentNone)


  action silentSecondLoss: bool =
    rsListsPassed("valueCases").then(publish("B")).then(publish("B")).then(rsComesBack(4)).then(r1Again)
      .then(wk("r1")).then(rsHandledIfAny("r1", "s1")).then(rsHandledIfAny("r1", "s1"))
      .then(rsHandledIfAny("r1", "s2")).then(rsHandledIfAny("r1", "s2")).then(wk("r1")).then(logCut(2))
      .then(publish("B")).then(publish("B")).then(wk("r1")).then(logCut(3))
  run rsSecondLossSignStandsTold = silentSecondLoss.then(silentPlaced(3)).expect(silentNone)
  run rsSecondLossRecoveredTold =
    silentSecondLoss.then(rsComesBack(3)).then(r1Again).then(wk("r1")).then(silentGoesOn("r1"))
      .then(silentPlaced(3)).expect(silentNone)


  run rsPlacePastCopyTold =
    rsGapInRow("cutTwice").then(rsHandled("r2", "s1")).then(rsHandled("r2", "s2")).then(rsHandled("r2", "s2"))
      .then(followTail("r2")).then(wk("r2")).then(wk("r2")).then(silentPlaced(4))
      .then(logCut(3)).then(publish("B")).then(secondTakeover).then(silentPlaced(4)).expect(silentNone)





  run rsPlaceShowsLossTold =
    rsNextRound("listLoss").then(wk("r1"))
      .then(if (bkt.sign) unchangedAll else tick(MIN).then(rsLookOr("r1"))).then(silentPlaced(3))
      .expect(AtLeastOnce and SESSIONS.forall(s => rsNeverHeld(s) == Set()))


  run rsNinetyHeaderNamesLostRowTold =
    rsNinetyNextList.then(rsHandled("r2", "s1"))
      .then(if (rsRowWord("r2", "s1") == "") unchangedAll else rsRowGap("r2", "s1"))
      .then(rsHandled("r2", "s1")).then(rsHandled("r2", "s2")).then(rsHandled("r2", "s2")).then(wk("r2"))
      .then(all { bkt.lists.get("s1").seq == 121, unchangedAll }).expect(RSRowLossTold)

  run rsHandoverKeepsNumberNewLogTold = rsHandoverBackNewLog.expect(silentNone)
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






module wayALossNearNamed {
  import wayA.* from "./way_a"
  import wayALossNear.*

  var script: int
  var start: str

  action nearPush(r: str): bool = all {
    wire.exists(w => w.rep == r and w.stage == "client"),
    nondet w = wire.filter(x => x.rep == r and x.stage == "client").oneOf() push(w),
  }
  action nearStore(r: str): bool = all {
    wire.exists(w => w.rep == r and w.stage != "client"),
    nondet w = wire.filter(x => x.rep == r and x.stage != "client").oneOf() storeApply(w, true, false, false),
  }











  pure def scriptEnd(x: str): int = if (x == "refilled") 15 else if (x == "nearRestored") 24 else if (x == "late") 13
    else if (x == "lateRead") 16 else if (x == "recovers") 8 else if (x == "belowLimit") 18
    else if (x == "usedAgain") 20 else if (x == "behindWide") 9 else if (x == "behindPass") 22
    else if (x == "behindOwed") 31 else if (x == "behindAged") 50 else 21
  action both: bool = any {
    all { script < 2, handle("r1", "s1", false) },
    all { script == 2 or script == 3, handle("r1", "s2", false) },
    all { script == 4, rsLookAgain("r1") },
    all { script == 5, writeRow("r1", "s1") },
    all { script == 6, writeRow("r1", "s2") },
    all { script == 7, writePlace("r1") },
  }
  action oneCopy: bool = any {
    all { script == 8, publish("B") },
    all { script == 9, handle("r1", "s1", false) },
    all { script == 10, nearPush("r1") },
  }
  action refilled: bool = any {
    all { script == 11, nearStore("r1") },
    all { script == 12, logCut(2) },
    all { script > 12, publish("B") },
  }
  action late: bool = any {
    all { script == 11, takeover("r2") },
    all { script == 12, rsFormerLearns("r1") },
    all { script == 13, nearStore("r1") },
    all { script == 14, followTail("r2") },
    all { script == 15, writeRow("r2", "s1") },
  }
  action gapMade: bool = any {
    all { script == 8, rewrite("s1") },
    all { script == 9 or script == 14, handle("r1", "s1", false) },
    all { script == 10, handle("r1", "s2", false) },
    all { script == 11, logCut(2) },
    all { script == 12 or script == 13, publish("B") },
    all { script == 15, nearPush("r1") },
    all { script == 16, nearStore("r1") },
    all { script == 17, takeover("r2") },
    all { script == 18, rsFormerLearns("r1") },
    all { script == 19, handle("r2", "s1", false) },
    all { script == 20, nearPush("r2") },
  }
  action belowLimit: bool = any {
    all { script < 10, publish("B") },
    all { script == 10, logRestore(4) },
    all { script == 11, rsConfirmLog },
    all { script == 12, reconnect("r1") },
    all { script == 13, readIds("r1") },
    all { script == 14, rsLookAgain("r1") },
    all { script == 15, writePlace("r1") },
    all { script == 16, reconnect("r2") },
    all { script == 17, readIds("r2") },
  }
  action usedAgain: bool = any {
    all { script < 10 or script == 19, publish("B") },
    all { script == 10 or script == 13, handle("r1", "s1", false) },
    all { script == 11 or script == 14, nearPush("r1") },
    all { script == 12 or script == 15, nearStore("r1") },
    all { script == 16, logRestore(4) },
    all { script == 17, tick(1) },
    all { script == 18, logCut(2) },
  }
  action scripted: bool =
    if (script < 8) both else if (start == "gap") gapMade else if (start == "belowLimit") belowLimit
    else if (start == "usedAgain") usedAgain
    else if (script < 11) oneCopy
    else if (start == "refilled") refilled else late


  def lookDue(me: Rep): bool =
    if (rsSumFirst(me)) rsRecordGone(me) else not(me.looked) or (rsStores and rsGoodLookDue(me))


  action tellsSince(r: str): bool =
    all { SESSIONS.exists(s => rsSinceNext(nodes.get(r), s)), nondet s = SESSIONS.oneOf() rsTellsSince(r, s) }

  def sinceUnheard(me: Rep): Set[str] = SESSIONS.filter(s => rsSinceOut(me, s) and me.pend.get(s).st != "check")
  action hearsSince(r: str): bool = all {
    sinceUnheard(nodes.get(r)) != Set(),
    nondet s = sinceUnheard(nodes.get(r)).oneOf()
    if (nodes.get(r).pend.get(s).st == "retry") resend(r, s) else resolve(r, s),
  }


  action goesOn: bool =
    val r = bkt.owner
    val me = nodes.get(r)
    val due = SESSIONS.filter(s =>
      me.pend.get(s).st == "idle" and me.sc.get(s) <= log.last and not(rsMarkOwes(me, s)))
    val low = due.filter(s => due.forall(x => me.sc.get(s) <= me.sc.get(x)))
    val refused = SESSIONS.filter(s => me.pend.get(s).st == "check")
    if (not(rsCompared(me))) rsLookAgain(r)
    else if (wire.exists(w => w.rep == r and w.stage == "client")) nearPush(r)
    else if (wire.exists(w => w.rep == r)) nearStore(r)
    else if (refused != Set()) all { refused != Set(), nondet s = refused.oneOf() check(r, s) }
    else if (sinceUnheard(me) != Set()) hearsSince(r)
    else if (low != Set()) all { low != Set(), nondet s = low.oneOf() handle(r, s, false) }
    else if (SESSIONS.exists(s => rsSinceNext(me, s))) tellsSince(r)
    else if (rsSumDue(me)) rsSumCompared(r)
    else if (lookDue(me)) rsLookAgain(r)
    else if (me.dirty != Set()) all { me.dirty != Set(), nondet s = me.dirty.oneOf() writeRow(r, s) }
    else writePlace(r)

  action formerLands: bool = nondet r = REPLICAS.oneOf() all { r != bkt.owner, nearStore(r) }
  action copyLost: bool = all { mbox.copies != Set(), nondet c = mbox.copies.oneOf() loseCopy(c.at) }
  action random: bool = any {
    goesOn, goesOn, goesOn, goesOn, workWide, followTail(bkt.owner), formerLearns, formerLands, newEntry, loses,
    copyLost, timePasses, nondet r = REPLICAS.oneOf() takeover(r),
  }
  action startIn(profile: str, x: str): bool = all { initProfile(profile), script' = 0, start' = x }
  action startAs(x: str): bool = startIn("cutTwice", x)
  action startRefilled: bool = startAs("refilled")
  action startLate: bool = startAs("late")
  action startLateRead: bool = startAs("lateRead")
  action startGap: bool = startAs("gap")
  action stepNamed: bool = all {
    if (script < scriptEnd(start)) scripted else random,
    script' = script + 1, start' = start,
  }




  val NamedLossNotPassed: bool =
    bkt.sign or bkt.owner == "" or bkt.plog != log.id or rsPlaceTaken or not(mbox.copies.exists(c =>
      c.at <= nodes.get(bkt.owner).fpos and not(hidden(c)) and rsNamesOne(c)._2 <= bkt.pseq
        and rsLostToAll(rsNamesOne(c))))


  val takeoverSignSeen: bool = script > scriptEnd(start)
    and bkt.sign and ghost.signPlace < 0 and bkt.owner != "" and nodes.get(bkt.owner).namedLead != 0








  action recovers: bool = all { log.last > 2, nondet k = 3.to(log.last).oneOf() logRestore(k) }
  action takes: bool = nondet r = REPLICAS.oneOf() takeover(r)
  action beforeRecovery: bool = any {
    goesOn, goesOn, goesOn, followTail(bkt.owner), formerLearns, formerLands, recovers, takes,
    all { log.last < 5, nondet t = TOPICS.oneOf() publish(t) },
    all { log.last < 5, nondet s = SESSIONS.oneOf() rewrite(s) },
  }

  action beforeDraw: bool = any { rsConfirmLog, rsConfirmLog, loses, newEntry, timePasses }
  action afterRecovery: bool = any {
    placedGoesOn, placedGoesOn, placedGoesOn, placedGoesOn, all { bkt.plog == log.id, workWide },
    followTail(bkt.owner), formerLearns, formerLands, comesBack, comesBack, newEntry, loses, timePasses, takes,
  }
  action placedGoesOn: bool = if (bkt.plog == log.id) goesOn else placeFirst
  action startRecovers: bool = startIn("restoredCases", "recovers")
  action startBelowLimit: bool = startIn("restoredCases", "belowLimit")
  action startUsedAgain: bool = startIn("restoredCases", "usedAgain")
  action stepRecovered: bool = all {
    if (script < scriptEnd(start)) scripted else if (log.id == 1) beforeRecovery
    else if (not(rs.logRecovery.drawn)) beforeDraw else afterRecovery,
    script' = script + 1, start' = start,
  }




  val RestoredLossNotPassed: bool =
    bkt.sign or bkt.owner == "" or bkt.plog != log.id or rsPlaceTaken or not(rsRestoredLost.exists(x =>
      x._2 <= bkt.pseq and ghost.due.keys().contains(x._3) and SESSIONS.exists(s => toGet(s, x._3)
        and not(held(s, x._3)) and not(mbox.copies.exists(c => c.sess == s and c.forUid == x._3)))))


  val recoveredSignSeen: bool = script > scriptEnd(start) and bkt.sign and log.id > 1
    and ghost.cutNums.exists(x => x._1 == log.id)

  val usedAgainSeen: bool = script > scriptEnd(start) and rs.logRecovery.drawn and log.id > 1
    and bkt.plog == log.id and bkt.pseq >= 3

  val secondLossSeen: bool = script > scriptEnd(start) and not(allowed("cut"))

















  action nearBehind: bool = any {
    all { script == 8, addRecord("rewrite", "s1", Set("A"), ses.get("s1")) },
    all { script == 9 or script == 16 or script == 20, handle("r1", "s1", false) },
    all { script == 10, handle("r1", "s2", false) },
    all { script == 11, rsLookAgain("r1") },
    all { script == 12, writeRow("r1", "s1") },
    all { script == 13, writePlace("r1") },
    all { script == 14, rsFallsBehind("r1", "s2") },
    all { script == 15 or script == 18 or script == 19, publish("B") },
    all { script == 17, logCut(3) },
  }
  action passBehind: bool = any {
    all { script == 8, rsFallsBehind("r1", "s2") },
    all { script == 9, rewrite("s1") },
    all { script == 11 or script == 12, publish("B") },
    all { script == 10, logCut(2) },
    all { script == 13 or script == 16, handle("r1", "s1", false) },
    all { script == 14 or script == 17, nearPush("r1") },
    all { script == 15 or script == 18, nearStore("r1") },
    all { script == 19, rsLookAgain("r1") },
    all { script == 20, writeRow("r1", "s1") },
    all { script == 21, writePlace("r1") },
  }
  action nothing: bool = setNode("r1", nodes.get("r1"))
  action passOwes: bool = any {
    all { script == 22, rsReadsOld("r1", "s2") },
    all { script == 23, handle("r1", "s2", false) },
    all { script == 24, nearPush("r1") },
    all { script == 25, any { nearStore("r1"), nothing } },
    all { script == 26,
      if (start != "behindAged" and nodes.get("r1").dirty.contains("s2")) writeRow("r1", "s2") else nothing },
    all { script == 27, any {
      all { start != "behindAged", any { rsMarkMoves("r1", "s2"), rsMarkEnds("r1", "s2") } }, nothing } },
    all { script == 28, takeover("r2") },
    all { script == 29, rsFormerLearns("r1") },
    all { script == 30, tick(MIN) },
  }
  action passAged: bool = any {
    all { script == 31 or script == 32, handle("r2", "s1", false) },
    all { script == 33, if (wire.exists(w => w.rep == "r1")) nearStore("r1") else nothing },
    all { script == 34, if (nodes.get("r2").dirty.contains("s2")) nothing else followTail("r2") },
    all { script == 35, writeRow("r2", "s2") },
    all { script == 36, rsSumCompared("r2") },
    all { script == 37, rsLookAgain("r2") },
    all { script == 38, writePlace("r2") },
    all { script == 39, tick(MAXAGE) },
    all { script == 40, rewrite("s1") },
    all { script == 41, rewrite("s2") },
    all { script > 41 and script < 46, ageLog },
    all { script == 46, reconnect("r2") },
    all { script == 47, readIds("r2") },
    all { script == 48, reconnect("r1") },
    all { script == 49, readIds("r1") },
  }
  val owesS2: bool = Set("behindOwed", "behindAged").contains(start)
  action behindScripted: bool = if (script < 8) both else if (start == "behindNear") nearBehind
    else if (start == "behindPass" or (owesS2 and script < 22)) passBehind
    else if (owesS2) (if (script < 31) passOwes else passAged) else rsFallsBehind("r1", "s2")
  action behindLoses: bool = if (start != "behindAged") loses else all {
    bkt.owner != "", log.last > 6, nondet k = 6.to(log.last - 1).oneOf() logCut(k),
  }


  action mainReads: bool = nondet s = SESSIONS.oneOf() all { not(rsIsBehind(s)), handle(bkt.owner, s, false) }
  action minuteGoesOn: bool =
    val me = nodes.get(bkt.owner)
    if (SESSIONS.exists(s => rsSinceNext(me, s))) tellsSince(bkt.owner)
    else if (rsSumDue(me)) rsSumCompared(bkt.owner)
    else if (lookDue(me)) rsLookAgain(bkt.owner)
    else writePlace(bkt.owner)
  action behindRandom: bool = any {
    goesOn, goesOn, goesOn, goesOn, workWide, writePlace(bkt.owner), followTail(bkt.owner), formerLearns, formerLands,
    newEntry, behindLoses, timePasses, all { log.lead.id < 4, rsLeadMoves }, rsLooksStale(bkt.owner), takes,
    mainReads, mainReads, minuteGoesOn, minuteGoesOn, minuteGoesOn, rsLookAgain(bkt.owner), rsSumCompared(bkt.owner),
    writeM(bkt.owner), nondet s = SESSIONS.oneOf() any { rsMarkMoves(bkt.owner, s), rsMarkTakes(bkt.owner, s) },
    nondet r = REPLICAS.oneOf() all { env.now < log.lead.since + OLDLEAD, rsTakesStale(r) },
    nondet s = SESSIONS.oneOf() any { rsReadsOld(bkt.owner, s), rsReceivesOld(bkt.owner, s) },
    nondet s = SESSIONS.oneOf() any { rsFallsBehind(bkt.owner, s), rsMarkEnds(bkt.owner, s) },

    all { start == "behindAged", nondet s = SESSIONS.oneOf() missingRowGap(bkt.owner, s) },
  }
  action startBehindWide: bool = startAs("behindWide")
  action startBehindNear: bool = startAs("behindNear")
  action startBehindPass: bool = startAs("behindPass")
  action startBehindOwed: bool = startAs("behindOwed")
  action startBehindAged: bool = startIn("agedPass", "behindAged")
  action stepBehind: bool = all {
    if (script < scriptEnd(start)) behindScripted else behindRandom,
    script' = script + 1, start' = start,
  }
  val behindSignSeen: bool = script > scriptEnd(start) and bkt.sign





  action restoredBehindScript: bool = any {
    all { script == 18, tick(1) },
    all { script == 19 or script == 20, publish("B") },
    all { script == 21, handle("r1", "s1", false) },
    all { script == 22, rsLooksStale("r1") },
    all { script == 23, writePlace("r1") },
  }
  action beforeNearRecovery: bool = any {
    goesOn, goesOn, minuteGoesOn, followTail(bkt.owner), formerLearns, formerLands, recovers, recovers, takes,
    timePasses,
  }
  action startNearRestored: bool = startIn("restoredBehind", "nearRestored")
  action stepNearRestored: bool = all {
    if (script < 8) both else if (script < 18) nearBehind else if (script < scriptEnd(start)) restoredBehindScript
    else if (log.id == 1) beforeNearRecovery else if (not(rs.logRecovery.drawn)) beforeDraw else afterRecovery,
    script' = script + 1, start' = start,
  }

  val nearRestoredSeen: bool = script > scriptEnd(start) and log.id > 1 and rs.logRecovery.drawn and bkt.plog == log.id




  val staleReadSeen: bool = rsg.oldRead != Set()
  val staleInPassSeen: bool = rsg.oldInPass
  val needlessStopSeen: bool = bkt.sign and rsg.oldSign.contains(ghost.signLog)
}





module wayALossNearStartOrders {
  import wayA.* from "./way_a"
  import wayARuns.* from "./way_a"
  import wayAReadService.* from "./way_a"
  import wayALossNearOrders.*


  action ownerReads(r: str, s: str): bool = if (bkt.sign or bkt.owner != r) unchangedAll else
    rsHandledIfAny(r, s).then(rsHandledIfAny(r, s)).then(rsHandledIfAny(r, s))
  action ownerReadsBoth(r: str): bool = ownerReads(r, "s1").then(ownerReads(r, "s2"))
  action ownerWrites(r: str): bool = if (bkt.sign or bkt.owner != r) unchangedAll else wk(r)
  action ownerEndsMark(r: str, s: str): bool = if (bkt.sign or not(rsIsBehind(s))) unchangedAll else rsMarkEnds(r, s)

  def rsStartSigned(place: int): bool =
    AtLeastOnce and SignOnlyAfterLoss and PlaceReadLossTold and bkt.sign and bkt.pseq == place


  def rsStartUntold(place: int): bool = rsNoStop and rsNoGaps and not(PlaceReadLossTold) and bkt.pseq == place

  def rsStartMoved(place: int): bool = rsNoStop and rsNoGaps and NoRepeat and PlaceReadLossTold and bkt.pseq == place
    and bkt.look._1 == place and bkt.stretch == Set()





  action rsOnlyS2In(profile: str): bool =
    rsListsPassed(profile).then(addRecord("rewrite", "s1", Set("A"), ses.get("s1"))).then(rsPass("s1"))
      .then(rsPass("s2")).then(wk("r1")).then(rsFallsBehind("r1", "s2"))
  action rsOnlyS2: bool = rsOnlyS2In("cutTwice")



  action rsUntoldPlaced(lost: bool): bool =
    rsOnlyS2.then(publish("B")).then(rsPass("s1")).then(if (lost) logCut(3).then(publish("B")) else rsLeadMoves)
      .then(publish("B")).then(rsPass("s1")).then(if (lost) rsLooksStale("r1") else rsLookAgain("r1"))
      .then(writePlace("r1"))

  action rsUntoldRead(lost: bool): bool =
    rsUntoldPlaced(lost).then(r2Takes).then(ownerReadsBoth("r2")).then(ownerWrites("r2")).then(tick(MIN))
      .then(ownerWrites("r2"))
  run rsUntoldReadSignedOrder = rsUntoldRead(true).expect(rsStartSigned(5))
  run rsUntoldReadUntoldOrder = rsUntoldRead(true).expect(rsStartUntold(5))
  run rsUntoldReadNoStopOrder = rsUntoldRead(false).expect(rsStartMoved(5))

  run rsUndatedSignOrder =
    rsUntoldRead(true).expect(bkt.sign and bkt.note < 0 and not(PlaceReadLossTold) and bkt.pseq == 5)



  def rsSignUntold(place: int): bool = bkt.sign and AtLeastOnce and not(PlaceReadLossTold) and bkt.pseq == place
  action rsNoteStart: bool = rsUntoldPlaced(true).then(logCut(4)).then(r2Takes)
  run rsNoteStartSignedOrder = rsNoteStart.expect(rsStartSigned(5))
  run rsNoteStartUntoldOrder = rsNoteStart.expect(rsSignUntold(5))


  action rsNoteThird: bool =
    rsUntoldPlaced(true).then(r2Takes).then(rsHandled("r2", "s2")).then(rsHandled("r2", "s2")).then(publish("B"))
      .then(rsHandled("r2", "s2")).then(logCut(5)).then(secondTakeover)
  run rsNoteThirdSignedOrder = rsNoteThird.expect(rsStartSigned(5))
  run rsNoteThirdUntoldOrder = rsNoteThird.expect(rsSignUntold(5))





  action rsReadsUpTo(r: str, s: str, n: int): bool =
    if (nodes.get(r).sc.get(s) <= n) rsHandled(r, s) else unchangedAll
  action rsTwoLosses(older: bool): bool =
    rsListsPassed("restoredCases").then(r2Takes).then(publish("B")).then(publish("B"))
      .then(if (older) rsHandled("r2", "s1") else unchangedAll).then(rsComesBack(4)).then(rsAlive("r2")).then(wk("r2"))
      .then(if (older) unchangedAll else rsReadsUpTo("r2", "s1", 4).then(rsReadsUpTo("r2", "s1", 4))
        .then(rsReadsUpTo("r2", "s1", 4)).then(rsReadsUpTo("r2", "s2", 3)).then(rsReadsUpTo("r2", "s2", 3)))
      .then(followTail("r2")).then(logCut(if (older) 2 else 3)).then(publish("B")).then(publish("B"))
      .then(if (older) rsReadsUpTo("r2", "s1", 3).then(rsReadsUpTo("r2", "s1", 3)) else unchangedAll)
      .then(ownerSends("r2", "s1")).then(logCut(if (older) 3 else 4)).then(storeFrom("r2")).then(followTail("r2"))
  val rsLaterNoted: bool = bkt.sign and SignOnlyAfterLoss and log.id == 2 and bkt.note == utime(6)
  run rsNoteOlderSignedOrder = rsTwoLosses(true).expect(rsLaterNoted and PlaceReadLossTold)
  run rsNoteOlderUntoldOrder = rsTwoLosses(true).expect(rsLaterNoted and not(StoredReadLossTold))
  run rsNoteNewerSignedOrder = rsTwoLosses(false).expect(rsLaterNoted and PlaceReadLossTold)
  run rsNoteNewerUntoldOrder = rsTwoLosses(false).expect(rsLaterNoted and not(StoredReadLossTold))


  action rsUntoldTwice: bool =
    rsUntoldPlaced(true).then(r2Takes).then(rsReadsOld("r2", "s1")).then(rsHandled("r2", "s1")).then(publish("B"))
      .then(rsHandled("r2", "s1")).then(rsLooksStale("r2")).then(rsSumOr("r2")).then(writePlace("r2"))
      .then(secondTakeover).then(ownerReadsBoth("r1")).then(ownerWrites("r1"))
  run rsUntoldTwiceSignedOrder = rsUntoldTwice.expect(rsStartSigned(6))
  run rsUntoldTwiceUntoldOrder = rsUntoldTwice.expect(rsStartUntold(6))




  action rsSumOther(lookFirst: bool): bool =
    rsOnlyS2.then(publish("B")).then(logCut(3)).then(publish("B")).then(publish("B")).then(rsPass("s1"))
      .then(rsPass("s1")).then(wk("r1")).then(r2Takes).then(rsReadsOld("r2", "s1")).then(rsHandled("r2", "s1"))
      .then(tick(MIN)).then(if (lookFirst) rsLookOr("r2").then(rsSumOr("r2")) else rsSumCompared("r2"))
      .then(ownerReadsBoth("r2")).then(ownerWrites("r2"))
  run rsSumAgainNoStopOrder = rsSumOther(false).expect(rsStartMoved(5))
  run rsSumAfterLookStopOrder = rsSumOther(true).expect(rsStartSigned(5))
  run rsSumAfterLookNoStopOrder = rsSumOther(true).expect(rsStartMoved(5))






  action rsPlaceGoneBetween(stale: bool): bool =
    rsOnlyS2.then(rsLeadMoves).then(publish("B")).then(rsPass("s1")).then(wk("r1")).then(logCut(3)).then(publish("B"))
      .then(if (stale) pause("r1").then(rsTakesStale("r2")) else r2Takes)
      .then(ownerReadsBoth("r2")).then(publish("B")).then(ownerReadsBoth("r2")).then(ownerWrites("r2"))
  run rsPlaceCheckedSignedOrder = rsPlaceGoneBetween(false).expect(rsStartSigned(4))
  run rsPlaceCheckedUntoldOrder = rsPlaceGoneBetween(false).expect(rsStartUntold(5))
  run rsPlaceConfirmedSignedOrder = rsPlaceGoneBetween(true).expect(rsStartSigned(4))
  run rsPlaceConfirmedUntoldOrder = rsPlaceGoneBetween(true).expect(rsStartUntold(5))






  action rsBehindPlacedIn(profile: str): bool =
    rsListsPassed(profile).then(rsFallsBehind("r1", "s2")).then(rewrite("s1")).then(logCut(2)).then(publish("B"))
      .then(publish("B")).then(rsCopy("s1")).then(rsCopy("s1")).then(wk("r1"))
  action rsBehindPlaced: bool = rsBehindPlacedIn("cutTwice")
  action rsOldInPass(r: str): bool = rsReadsOld(r, "s2").then(rsHandled(r, "s2"))


  action rsPassNextOwner: bool =
    rsBehindPlaced.then(r2Takes).then(rsOldInPass("r2")).then(ownerReads("r2", "s1")).then(tick(MIN))
      .then(ownerWrites("r2")).then(ownerEndsMark("r2", "s2"))
  run rsPassNextOwnerSignedOrder = rsPassNextOwner.expect(rsStartSigned(4))
  run rsPassNextOwnerUnseenOrder = rsPassNextOwner.expect(rsUnseenAt(4))

  action rsPassByOldIn(profile: str, moves: bool): bool =
    rsBehindPlacedIn(profile).then(rsOldInPass("r1")).then(writeRow("r1", "s2"))
      .then(if (moves) rsMarkMoves("r1", "s2") else rsMarkEnds("r1", "s2")).then(r2Takes)
  action rsPassByOld(moves: bool): bool = rsPassByOldIn("cutTwice", moves)
  action rsPassOldOwner(moves: bool): bool =
    rsPassByOld(moves).then(tick(MIN)).then(ownerReadsBoth("r2")).then(ownerWrites("r2"))

  val rsPassTold: bool = rsNoStop and GapEntryCaused and GapOnce and NoRepeat and rsOneGapAt("s2", 3)
    and rsGapsOf("s1") == Set() and bkt.pseq == 4
  run rsPassOldOwnerToldOrder = rsPassOldOwner(false).expect(rsPassTold)
  run rsPassOldOwnerUnseenOrder = rsPassOldOwner(false).expect(rsUnseenAt(4))
  run rsPassMarkMovedToldOrder = rsPassOldOwner(true).expect(rsPassTold)
  run rsPassMarkMovedUnseenOrder = rsPassOldOwner(true).expect(rsUnseenAt(4))

  action rsPassTwoOwners: bool =
    rsPassByOld(false).then(ownerWrites("r2")).then(secondTakeover).then(ownerReadsBoth("r1")).then(ownerWrites("r1"))
  run rsPassTwoOwnersToldOrder = rsPassTwoOwners.expect(rsPassTold)
  run rsPassTwoOwnersUnseenOrder = rsPassTwoOwners.expect(rsUnseenAt(4))

  action rsPassRunning: bool =
    rsBehindPlaced.then(rsOldInPass("r1")).then(tick(MIN)).then(ownerWrites("r1")).then(ownerEndsMark("r1", "s2"))
  run rsPassRunningSignedOrder = rsPassRunning.expect(rsStartSigned(4))
  run rsPassRunningUnseenOrder = rsPassRunning.expect(rsUnseenAt(4))

  action rsPassReceived: bool =
    rsBehindPlaced.then(rsReceivesOld("r1", "s2")).then(tick(MIN)).then(ownerWrites("r1"))
      .then(if (bkt.sign) unchangedAll else
        rsOldInPass("r1").then(writeRow("r1", "s2")).then(rsMarkEnds("r1", "s2")))
  run rsPassReceivedSignedOrder = rsPassReceived.expect(rsStartSigned(4))
  run rsPassReceivedUnseenOrder = rsPassReceived.expect(rsUnseenAt(4))




  action rsOldListLost: bool = rsListsPassed("cutTwice").then(rewrite("s1")).then(logCut(2)).then(publish("B"))

  action rsOldReadLower: bool =
    rsOldListLost.then(publish("B")).then(rsCopy("s1")).then(rsCopy("s1")).then(r2Takes)
      .then(rsReadsOld("r2", "s2")).then(ownerReadsBoth("r2")).then(ownerWrites("r2"))
  run rsOldReadLowerSignedOrder = rsOldReadLower.expect(rsLossSigned and PlaceReadLossTold)
  run rsOldReadLowerUnseenOrder = rsOldReadLower.expect(rsUnseenAt(4))

  action rsOldReadCompared: bool =
    rsOldListLost.then(rsCopy("s1")).then(r2Takes).then(rsReadsOld("r2", "s2")).then(publish("B"))
      .then(ownerReadsBoth("r2")).then(ownerWrites("r2"))
  run rsOldReadComparedSignedOrder = rsOldReadCompared.expect(rsLossSigned and PlaceReadLossTold)
  run rsOldReadComparedUnseenOrder = rsOldReadCompared.expect(rsUnseenAt(4))


  action rsOldReadDue: bool =
    rsOldListLost.then(rsReadsOld("r1", "s2")).then(rsCopy("s1")).then(publish("B")).then(rsCopy("s1"))
      .then(rsCopy("s2")).then(r2Takes).then(rsReadsOld("r2", "s2")).then(ownerReadsBoth("r2")).then(ownerWrites("r2"))
  run rsOldReadDueSignedOrder = rsOldReadDue.expect(rsLossSigned and PlaceReadLossTold)
  run rsOldReadDueUnseenOrder = rsOldReadDue.expect(rsUnseenAt(4) and rsNoGaps)

  run rsOldReadNoLossOrder =
    rsListsPassed("cutTwice").then(rewrite("s1")).then(rsLeadMoves).then(rsPass("s1")).then(rsPass("s2"))
      .then(publish("B")).then(publish("B")).then(rsCopy("s1")).then(rsCopy("s1")).then(r2Takes)
      .then(ownerReadsBoth("r2")).then(ownerWrites("r2"))
      .expect(rsNoStop and rsNoGaps and NoRepeat and PlaceReadLossTold and bkt.pseq == 5)







  action ownerSends(r: str, s: str): bool = handle(r, s, false).then(
    if (wire.exists(w => w.rep == r and w.stage == "client")) pushFrom(r) else unchangedAll)
  action rsNextOwnerEnds: bool = secondTakeover.then(ownerReadsBoth("r1")).then(ownerWrites("r1"))

  action rsOwedMark: bool =
    rsPassByOld(true).then(tick(MIN)).then(ownerReads("r2", "s1")).then(ownerWrites("r2")).then(rsNextOwnerEnds)
  run rsOwedMarkToldOrder = rsOwedMark.expect(rsPassTold)
  run rsOwedMarkUnseenOrder = rsOwedMark.expect(rsUnseenAt(4))

  action rsOwedGap: bool =
    rsPassByOld(false).then(tick(MIN)).then(ownerReads("r2", "s1")).then(ownerSends("r2", "s2"))
      .then(ownerWrites("r2")).then(rsNextOwnerEnds)
  run rsOwedGapToldOrder = rsOwedGap.expect(rsPassTold)
  run rsOwedGapUnseenOrder = rsOwedGap.expect(rsUnseenAt(4))


  action rsOwedLostCopy: bool =
    rsListsPassed("cutTwice").then(rsLeadMoves).then(rsNextForBoth("B")).then(rsNextForBoth("B")).then(wk("r1"))
      .then(loseCopy(2)).then(r2Takes).then(tick(MIN)).then(ownerReads("r2", "s1")).then(ownerSends("r2", "s2"))
      .then(ownerWrites("r2")).then(rsNextOwnerEnds)
  run rsOwedLostCopyToldOrder = rsOwedLostCopy.expect(rsNoStop and rsOneGapAt("s2", 3) and bkt.pseq == 4)
  run rsOwedLostCopyUnseenOrder = rsOwedLostCopy.expect(rsNoStop and rsNoGaps and bkt.pseq == 4)

  action rsOwedCopy: bool =
    rsListsPassed("cutTwice").then(rsFallsBehind("r1", "s2")).then(rewrite("s1")).then(rewrite("s1")).then(logCut(2))
      .then(publish("B")).then(publish("B")).then(rsCopy("s1")).then(rsCopy("s1")).then(wk("r1"))
      .then(rsReadsOld("r1", "s2")).then(rsReadsOld("r1", "s2")).then(rsMarkEnds("r1", "s2")).then(r2Takes)
      .then(tick(MIN)).then(ownerReads("r2", "s1")).then(ownerSends("r2", "s2")).then(ownerWrites("r2"))
      .then(rsNextOwnerEnds)
  val rsBothCopied: bool = rsNoStop and NoRepeat and rsGapsOf("s2") == Set() and bkt.pseq == 4
    and held("s2", ent(3).uid) and held("s2", ent(4).uid)
  run rsOwedCopyToldOrder = rsOwedCopy.expect(rsBothCopied and rsNoGaps)
  run rsOwedCopyUnseenOrder = rsOwedCopy.expect(rsUnseenAt(4))




  action rsOwedBelowCopy: bool =
    rsBehindPlaced.then(rsOldInPass("r1")).then(writeRow("r1", "s2")).then(r2Takes).then(tick(MIN))
      .then(ownerReads("r2", "s1")).then(ownerSends("r2", "s2")).then(ownerWrites("r2")).then(rsNextOwnerEnds)
  run rsOwedBelowCopyToldOrder = rsOwedBelowCopy.expect(rsPassTold)
  run rsOwedBelowCopyUnseenOrder = rsOwedBelowCopy.expect(rsUnseenAt(4))



  action ownerPassEnds(r: str, s: str): bool = if (nodes.get(r).pend.get(s).st != "idle") unchangedAll
    else ownerReads(r, s).then(if (nodes.get(r).sc.get(s) - 1 > bkt.marks.get(s)) rsMarkMoves(r, s) else unchangedAll)
  action rsOwedFull: bool =
    rsBehindPlaced.then(rsOldInPass("r1")).then(writeRow("r1", "s2")).then(rewrite("s1")).then(r2Takes)
      .then(tick(MIN)).then(fill).then(ownerReads("r2", "s1")).then(ownerSends("r2", "s2")).then(storeFrom("r2"))
      .then(ownerPassEnds("r2", "s2")).then(ownerWrites("r2")).then(secondTakeover).then(room)
      .then(ownerReadsBoth("r1")).then(ownerWrites("r1"))
  run rsOwedFullToldOrder =
    rsOwedFull.expect(rsNoStop and GapEntryCaused and GapOnce and NoRepeat and rsOneGapAt("s2", 3) and bkt.pseq == 5)
  run rsOwedFullUnseenOrder = rsOwedFull.expect(rsUnseenAt(5))


  action rsTellsTo(r: str, s: str, upTo: int): bool =
    val me = nodes.get(r)
    val n = me.key.get(s).num
    val gi = {
      logId: 0, seq: 0, uid: 0, gapLog: log.id, gapFrom: me.sc.get(s), gapTo: upTo, topic: "",
      reason: "list_chain_broken", forLog: 0, forUid: 0,
    }
    all {
      active(me), me.role == "owner", me.pend.get(s).st == "idle",
      nodes' = nodes.set(r, { ...me, pend: me.pend.set(s, {
        st: "out", wid: env.wid + 1, items: [gi], cond: n, prev: n, gen: me.lst.get(s).gen, cend: me.end, named: 0,
        since: -1, mfl: me.mseen,
      }) }),
      wire' = wire.union(Set({
        wid: env.wid + 1, rep: r, conn: me.conn, sess: s, gen: me.lst.get(s).gen, items: [gi], cond: n, prev: n,
        sentAt: -1, stage: "client",
      })),
      env' = { ...env, wid: env.wid + 1 },
      log' = log, mbox' = mbox, bkt' = bkt, ghost' = ghost, keepRest,
    }
  action rsNumberFromGap: bool =
    rsListsPassed("cutTwice").then(rsFallsBehind("r1", "s2")).then(publish("B")).then(publish("B"))
      .then(rsTellsTo("r1", "s2", 4)).then(pushFrom("r1")).then(storeFrom("r1")).then(writeRow("r1", "s2"))
      .then(tick(1)).then(logCut(2)).then(publish("B")).then(publish("B")).then(rsCopy("s1")).then(rsCopy("s1"))
      .then(wk("r1")).then(r2Takes).then(tick(MIN)).then(ownerReadsBoth("r2")).then(ownerWrites("r2"))
  run rsGapNumberToldOrder =
    rsNumberFromGap.expect(rsNoStop and NoRepeat and bkt.pseq == 4 and rsGapsOf("s2").map(c => c.gapTo) == Set(3, 4))
  run rsGapNumberCopiedOrder = rsNumberFromGap.expect(rsBothCopied)
  run rsGapNumberUnseenOrder = rsNumberFromGap.expect(rsUnseenAt(4))


  action rsTwoDays: bool =
    rsListsPassed("cutTwice").then(rsFallsBehind("r1", "s2")).then(tick(48 * HOUR)).then(r1Again).then(publish("B"))
      .then(rsCopy("s1")).then(wk("r1"))
  run rsTwoDaysStartOrder = rsTwoDays.expect(rsNoStop and rsNoGaps and bkt.pseq == 3 and bkt.look._1 == 3)
  run rsTwoDaysWaitsOrder = rsTwoDays.expect(rsNoStop and rsNoGaps and bkt.pseq == 3 and bkt.look._1 == 2)





  action rsLateLanded: bool =
    rsBehindPlaced.then(rsReadsOld("r1", "s2")).then(ownerSends("r1", "s2")).then(r2Takes).then(tick(MIN))
      .then(ownerReads("r2", "s1")).then(ownerWrites("r2")).then(storeFrom("r1"))
  action rsLateLands: bool = rsLateLanded.then(rsNextOwnerEnds)
  run rsLateLandsToldOrder = rsLateLands.expect(rsPassTold)
  run rsLateLandsUnseenOrder = rsLateLands.expect(rsUnseenAt(4))


  action thirdTakeover: bool =
    pause("r1").then(resume("r2")).then(tick(LIFE)).then(reconnect("r2")).then(readIds("r2")).then(takeover("r2"))
  action rsShortCut: bool =
    rsLateLanded.then(secondTakeover).then(rowOr("r1", "s2")).then(mOr("r1")).then(ownerSends("r1", "s2"))
      .then(thirdTakeover).then(ownerReadsBoth("r2")).then(ownerWrites("r2"))
  run rsShortCutToldOrder = rsShortCut.expect(rsPassTold)
  run rsShortCutUnseenOrder = rsShortCut.expect(rsUnseenAt(4))


  action rsLaterPass: bool =
    rsBehindPlaced.then(rsReadsOld("r1", "s2")).then(ownerSends("r1", "s2")).then(r2Takes).then(fill)
      .then(ownerSends("r2", "s2")).then(storeFrom("r2")).then(tick(1)).then(room).then(storeFrom("r1"))
      .then(followTail("r2")).then(resend("r2", "s2")).then(ownerReadsBoth("r2")).then(tick(MIN))
      .then(ownerWrites("r2"))
  run rsLaterPassToldOrder = rsLaterPass.expect(rsPassTold)
  run rsLaterPassUnseenOrder = rsLaterPass.expect(rsUnseenAt(4))


  action rsFloor: bool =
    rsOldListLost.then(publish("B")).then(rsReadsOld("r1", "s2")).then(ownerSends("r1", "s2")).then(r2Takes)
      .then(ownerSends("r2", "s2")).then(storeFrom("r1")).then(storeFrom("r2")).then(check("r2", "s2"))
      .then(ownerReadsBoth("r2")).then(ownerWrites("r2"))
  run rsFloorToldOrder = rsFloor.expect(rsPassTold)
  run rsFloorUnseenOrder = rsFloor.expect(rsUnseenAt(4))


  action rsWalkPastGap: bool =
    rsBehindPlaced.then(rsOldInPass("r1")).then(writeRow("r1", "s2")).then(r2Takes).then(rsHandled("r2", "s2"))
      .then(writeRow("r2", "s2")).then(rsMarkMoves("r2", "s2")).then(tick(MIN)).then(ownerReads("r2", "s1"))
      .then(ownerWrites("r2")).then(rsNextOwnerEnds)
  run rsWalkPastGapToldOrder = rsWalkPastGap.expect(rsPassTold)
  run rsWalkPastGapNeedlessOrder = rsWalkPastGap.expect(not(GapEntryCaused) and rsGapsOf("s2").size() == 2)


  action rsSignLate: bool =
    rsListsPassed("cutTwice").then(publish("B")).then(ownerSends("r1", "s1")).then(r2Takes).then(logCut(2))
      .then(publish("B")).then(publish("B")).then(rsAgainOr("r2")).then(rsHandled("r2", "s2"))
      .then(rsHandled("r2", "s2")).then(logCut(3)).then(rsLookAgain("r2")).then(storeFrom("r1")).then(followTail("r2"))
  run rsSignLateNotedOrder = rsSignLate.expect(bkt.sign and bkt.note == utime(3) and PlaceReadLossTold)
  run rsSignLateUnnotedOrder = rsSignLate.expect(bkt.sign and bkt.note == utime(5) and not(PlaceReadLossTold))






  action rsLimitPlaced: bool =
    rsListsPassed("restoredCases").then(rsNextForBoth("B")).then(rsNextForBoth("B")).then(wk("r1"))
      .then(rsComesBack(3)).then(logCut(2)).then(publish("B")).then(r1Again).then(rsLooksStale("r1"))
      .then(writePlace("r1"))
  action rsLimitStart: bool = rsLimitPlaced.then(tick(MIN)).then(wk("r1"))
  run rsLimitStartSignedOrder = rsLimitStart.expect(rsStartSigned(3) and log.id == 2)
  run rsLimitStartUnseenOrder = rsLimitStart.expect(rsUnseenAt(3) and log.id == 2)

  action rsLimitStartNext: bool =
    rsLimitPlaced.then(reconnect("r2")).then(readIds("r2")).then(r2Takes).then(ownerReadsBoth("r2"))
      .then(ownerWrites("r2"))
  run rsLimitStartNextSignedOrder = rsLimitStartNext.expect(rsStartSigned(3) and log.id == 2)
  run rsLimitStartNextUnseenOrder = rsLimitStartNext.expect(rsUnseenAt(3) and log.id == 2)



  action rsSlowRecovery: bool =
    rsListsPassed("restoredCases").then(rsNextForBoth("B")).then(wk("r1")).then(logCut(2)).then(publish("B"))
      .then(publish("B")).then(rsLogRecovers(4, 4)).then(rsConfirmLog).then(tick(MIN)).then(r1Again).then(wk("r1"))
      .then(ownerReadsBoth("r1")).then(ownerWrites("r1"))
  run rsSlowRecoverySignedOrder =
    rsSlowRecovery.expect(bkt.sign and log.id == 2 and bkt.plog == 2 and bkt.pseq == 3 and bkt.note == utime(3))
  run rsSlowRecoveryUnseenOrder = rsSlowRecovery.expect(rsUnseenAt(4) and log.id == 2)

  run rsSlowRecoveryToldOrder =
    rsSlowRecovery.expect(rsBothCopied and rsNoGaps and log.id == 2 and rs.logRecovery.through == 2)



  action rsLateOwed: bool =
    rsListsPassed("restoredCases").then(publish("B")).then(ownerSends("r1", "s1")).then(logCut(2)).then(tick(1))
      .then(publish("B")).then(storeFrom("r1")).then(rsLogRecovers(3, 3)).then(rsConfirmLog)
  run rsLateOwedToldOrder = rsLateOwed.expect(PlaceReadLossTold and log.id == 2 and rs.logRecovery.through == 1)
  run rsLateOwedUntoldOrder = rsLateOwed.expect(not(PlaceReadLossTold) and log.id == 2 and rs.logRecovery.through == 3)




  action rsFourEnd: bool = ageLog.then(ageLog).then(ageLog).then(ageLog)
  action rsAges: bool = rewrite("s1").then(rewrite("s2")).then(rsFourEnd)
  action rsAlive(r: str): bool = reconnect(r).then(readIds(r))

  def rsAgedGaps(s: str): Set[Copy] = copiesOf(s).filter(c => c.reason == "stood_still" and c.gapLog != 0)
  def rsAgedOnce(s: str, low: int): bool =
    rsAgedGaps(s).size() == 1 and rsAgedGaps(s).forall(c => c.gapFrom == low and c.gapTo == 4)
  def rsOpenGapsOf(s: str): Set[Copy] = copiesOf(s).filter(c => rsOpenGap(c))


  action rsOldRow(r: str, s: str): bool =
    if (owns(r) and not(bkt.sign) and compared(nodes.get(r), s).owe.contains(s)) missingRowGap(r, s) else unchangedAll
  action rsOldRows(r: str): bool = rsOldRow(r, "s1").then(rsOldRow(r, "s2"))
  def rsOldRowGaps(s: str): Set[Copy] = copiesOf(s).filter(c => c.reason == "row_lost")
  val rsAgedGood: bool = rsNoStop and GapEntryCaused and GapOnce and NoRepeat



  action rsAgedPass: bool =
    rsBehindPlacedIn("agedPass").then(rsOldInPass("r1")).then(r2Takes).then(tick(MIN)).then(ownerReads("r2", "s1"))
      .then(ownerWrites("r2")).then(tick(MAXAGE)).then(rsAges).then(rsAlive("r2")).then(ownerReads("r2", "s2"))
      .then(ownerReads("r2", "s1")).then(ownerWrites("r2"))
  run rsAgedPassToldOrder = rsAgedPass.expect(rsAgedGood and rsAgedOnce("s2", 3) and rsAgedGaps("s1") == Set()
    and SESSIONS.forall(s => rsOpenGapsOf(s) == Set() and rsOldRowGaps(s) == Set()) and bkt.pseq == 6)
  run rsAgedPassUnseenOrder = rsAgedPass.expect(rsUnseenAt(6))





  action rsAgedPlace: bool =
    rsBehindPlacedIn("agedPass").then(rsOldInPass("r1")).then(writeRow("r1", "s2")).then(rsMarkEnds("r1", "s2"))
      .then(pause("r1")).then(tick(MAXAGE)).then(rsAges).then(rsAlive("r2")).then(takeover("r2"))
      .then(rsOldRows("r2")).then(ownerReadsBoth("r2")).then(ownerWrites("r2"))
  val rsOpenEach: bool = SESSIONS.forall(s => rsOpenGapsOf(s).size() == 1)
  run rsAgedPlaceToldOrder =
    rsAgedPlace.expect(rsAgedGood and SESSIONS.forall(s => rsAgedOnce(s, 3)) and rsOpenEach and bkt.pseq == 6)
  run rsAgedPlaceOpenOrder = rsAgedPlace.expect(rsAgedGood and SESSIONS.forall(s => rsAgedGaps(s) == Set())
    and rsOpenEach and bkt.pseq == 6)
  run rsAgedPlaceRowOrder = rsAgedPlace.expect(rsUnseenAt(6)
    and SESSIONS.forall(s => rsAgedGaps(s) == Set() and rsOpenGapsOf(s) == Set() and rsOldRowGaps(s).size() == 1))






  action rsEndedRecord: bool =
    rsOnlyS2In("agedPass").then(publish("B")).then(rsPass("s1")).then(publish("B")).then(rsPass("s1")).then(logCut(4))
      .then(publish("B")).then(publish("B")).then(rsPass("s1")).then(rsLooksStale("r1")).then(writePlace("r1"))
  action rsEndedTaken: bool =
    rsEndedRecord.then(pause("r1")).then(tick(MAXAGE)).then(rsAges).then(rsAlive("r2")).then(takeover("r2"))
      .then(rsOldRows("r2"))
  action rsEndedNext: bool =
    secondTakeover.then(rsOldRows("r1")).then(ownerReadsBoth("r1")).then(ownerReadsBoth("r1")).then(ownerWrites("r1"))
  action rsEnded: bool =
    rsEndedTaken.then(rsHandled("r2", "s1")).then(rsHandled("r2", "s2")).then(rsHandled("r2", "s2")).then(rsEndedNext)

  run rsEndedToldOrder = rsEnded.expect(rsAgedGood and PlaceReadLossTold and SESSIONS.forall(s => rsAgedOnce(s, 4))
    and rsOpenEach and bkt.pseq == 8 and bkt.look._1 == 8 and Set(5, 6).forall(q => held("s2", ent(q).uid)))
  run rsEndedSignedOrder = rsEnded.expect(rsStartSigned(6))
  run rsEndedUntoldOrder = rsEnded.expect(rsNoStop and not(PlaceReadLossTold) and bkt.pseq == 8)
  run rsEndedStaysOrder =
    rsEnded.expect(rsNoStop and bkt.pseq == 6 and bkt.look._1 == 3 and nodes.get("r1").stretch != Set())
  run rsEndedTwiceOrder = rsEnded.expect(rsNoStop and not(GapOnce) and rsAgedGaps("s2").size() == 2)



  action rsSinceAgain: bool =
    rsEndedTaken.then(rsSinceOr("r2", "s1")).then(rsSinceOr("r2", "s2")).then(rsHandled("r2", "s2"))
      .then(rsHandled("r2", "s2")).then(rsEndedNext)
  run rsSinceAgainToldOrder = rsSinceAgain.expect(rsAgedGood and PlaceReadLossTold and rsOpenGapsOf("s1").size() == 1
    and rsOpenGapsOf("s2").size() == 2 and bkt.pseq == 8)
  run rsSinceAgainTwiceOrder =
    rsSinceAgain.expect(rsNoStop and not(GapOnce) and rsOpenGapsOf("s1").size() == 2 and bkt.pseq == 8)




  action rsSinceOnWay: bool =
    rsEndedTaken.then(ownerReadsBoth("r2")).then(ownerReadsBoth("r2"))
      .then(if (bkt.sign) unchangedAll else rowOr("r2", "s2").then(ownerEndsMark("r2", "s2")))
      .then(rsSinceOr("r2", "s1")).then(rsSinceSent("r2", "s2"))
  action rsPushOr(r: str): bool =
    if (wire.exists(w => w.rep == r and w.stage == "client")) pushFrom(r) else unchangedAll
  action rsStoreOr(r: str): bool =
    if (wire.exists(w => w.rep == r and w.stage != "client")) storeFrom(r) else unchangedAll


  action rsSinceUnsent: bool =
    rsSinceOnWay.then(ownerWrites("r2")).then(if (bkt.sign) unchangedAll else rsEndedNext)
  run rsSinceUnsentToldOrder =
    rsSinceUnsent.expect(rsAgedGood and PlaceReadLossTold and rsOpenEach and bkt.pseq == 8 and bkt.look._1 == 8)
  run rsSinceUnsentUntoldOrder =
    rsSinceUnsent.expect(rsNoStop and not(PlaceReadLossTold) and rsOpenGapsOf("s2") == Set() and bkt.pseq == 8)

  action rsSinceUnanswered: bool =
    rsSinceOnWay.then(rsPushOr("r2")).then(if (wire.exists(w => w.rep == "r2" and w.stage != "client")) storeLost
      else unchangedAll).then(ownerWrites("r2"))
  run rsSinceUnansweredStaysOrder =
    rsSinceUnanswered.expect(rsAgedGood and rsOpenEach and bkt.pseq == 6 and bkt.look._1 == 3)
  run rsSinceUnansweredPassedOrder = rsSinceUnanswered.expect(rsAgedGood and rsOpenEach and bkt.pseq == 8)
  run rsSinceReadBackOrder =
    rsSinceUnanswered.then(if (nodes.get("r2").pend.get("s2").st == "out") resolve("r2", "s2") else unchangedAll)
      .then(ownerWrites("r2")).expect(rsAgedGood and PlaceReadLossTold and rsOpenEach and bkt.pseq == 8)


  action rsSinceBoth: bool =
    rsSinceOnWay.then(rsPushOr("r2")).then(if (bkt.sign) unchangedAll else secondTakeover.then(rsOldRows("r1")))
      .then(ownerReadsBoth("r1")).then(ownerReadsBoth("r1")).then(rsSinceSent("r1", "s2")).then(rsPushOr("r1"))
      .then(rsStoreOr("r2")).then(rsStoreOr("r1"))
      .then(if (nodes.get("r1").pend.get("s2").st == "check") check("r1", "s2") else unchangedAll)
      .then(ownerWrites("r1"))
  run rsSinceBothOnceOrder = rsSinceBoth.expect(rsAgedGood and PlaceReadLossTold and rsOpenEach and bkt.pseq == 8)
  run rsSinceBothTwiceOrder =
    rsSinceBoth.expect(rsNoStop and not(GapOnce) and rsOpenGapsOf("s2").size() == 2 and bkt.pseq == 8)





  action rsMarkTakesOr(r: str, s: str): bool = if (rsMarkMayTake(nodes.get(r), s)) rsMarkTakes(r, s) else unchangedAll
  action rsMarkFullTaken: bool =
    rsEndedTaken.then(ownerReads("r2", "s1")).then(ownerReads("r2", "s1")).then(rsSinceOr("r2", "s1")).then(fill)
      .then(rsSinceSent("r2", "s2")).then(rsPushOr("r2")).then(rsStoreOr("r2")).then(rsMarkTakesOr("r2", "s2"))
      .then(ownerWrites("r2"))
  action rsMarkFull: bool =
    rsMarkFullTaken.then(room).then(if (bkt.sign) unchangedAll else secondTakeover.then(rsOldRows("r1"))
      .then(rsSinceOr("r1", "s2")).then(ownerReads("r1", "s2")).then(ownerReads("r1", "s2")).then(ownerWrites("r1"))
      .then(ownerEndsMark("r1", "s2")))
  run rsMarkFullTakenOrder = rsMarkFullTaken.expect(rsAgedGood and PlaceReadLossTold and rsOpenGapsOf("s2") == Set()
    and bkt.pseq == 8 and bkt.look._1 == 8 and bkt.marks.get("s2") == 3 and bkt.owes.get("s2").since == ent(3).uid)
  run rsMarkFullStaysOrder =
    rsMarkFullTaken.expect(rsNoStop and rsOpenGapsOf("s2") == Set() and bkt.pseq == 6 and bkt.look._1 == 3)
  run rsMarkFullToldOrder = rsMarkFull.expect(rsAgedGood and PlaceReadLossTold and rsOpenEach and bkt.pseq == 8
    and not(rsIsBehind("s2")) and Set(5, 6).forall(q => held("s2", ent(q).uid)))
  run rsMarkFullUntoldOrder = rsMarkFull.expect(rsNeverHeardOf(8) and rsOpenGapsOf("s2") == Set())





  val rsNoCopyOnce: bool = rsNoStop and GapEntryCaused and GapOnce and NoCopyToldOnce and NoRepeat and bkt.pseq == 4
    and bkt.plog == log.id and SESSIONS.forall(s => rsGapsOf(s).size() == 1 and copiesOf(s).exists(c =>
      c.uid == ent(4).uid and rsGapsOf(s).forall(g => g.at < c.at and g.gapTo == 3 and g.forUid == ent(3).uid)))
  def rsNoCopyTwice(told: Set[str]): bool = rsNoStop and not(NoCopyToldOnce) and bkt.pseq == 4
    and bkt.plog == log.id and told.forall(s => rsGapsOf(s).size() == 2)

  def rsNoCopyPassed(told: Set[str]): bool =
    told.forall(s => rsGapsOf(s).forall(g => g.at <= nodes.get("r2").tailFrom))

  action rsNoCopyNext: bool =
    rsListsPassed("cutTwice").then(publish("B")).then(uncopyable(3)).then(rsHandled("r1", "s1"))
      .then(rsHandled("r1", "s2")).then(r2Takes).then(publish("B")).then(ownerReadsBoth("r2")).then(ownerWrites("r2"))
  run rsNoCopyNextToldOrder = rsNoCopyNext.expect(rsNoCopyOnce)
  run rsNoCopyNextTwiceOrder = rsNoCopyNext.expect(rsNoCopyTwice(SESSIONS))
  run rsNoCopyNextUnseenOrder = rsNoCopyNext.expect(rsUnseenAt(4) and rsNoGaps)


  action rsNoCopyBehind: bool =
    rsListsPassed("cutTwice").then(rsFallsBehind("r1", "s2")).then(publish("B")).then(uncopyable(3))
      .then(rsHandled("r1", "s1")).then(ownerWrites("r1")).then(rsHandled("r1", "s2")).then(ownerWrites("r1"))
      .then(r2Takes).then(publish("B")).then(ownerReadsBoth("r2")).then(ownerWrites("r2"))
      .then(ownerEndsMark("r2", "s2"))
  run rsNoCopyBehindToldOrder =
    rsNoCopyBehind.expect(rsNoCopyOnce and rsNoCopyPassed(Set("s2")) and not(rsIsBehind("s2")))
  run rsNoCopyBehindTwiceOrder = rsNoCopyBehind.expect(rsNoCopyTwice(Set("s2")))


  action rsNoCopyBack: bool =
    rsListsPassed("restoredCases").then(publish("B")).then(uncopyable(3)).then(rsHandled("r1", "s1"))
      .then(rsHandled("r1", "s2")).then(ownerWrites("r1")).then(ownerWrites("r1")).then(rsLogRecovers(3, 2))
      .then(rsConfirmLog).then(rsAlive("r2")).then(r2Takes).then(ownerWrites("r2")).then(publish("B"))
      .then(ownerReadsBoth("r2")).then(ownerWrites("r2"))
  run rsNoCopyBackToldOrder = rsNoCopyBack.expect(rsNoCopyOnce and rsNoCopyPassed(SESSIONS) and log.id == 2)
  run rsNoCopyBackTwiceOrder = rsNoCopyBack.expect(rsNoCopyTwice(SESSIONS) and log.id == 2)



  action rsEndedDone(r: str): bool =
    val me = nodes.get(r)
    if (owns(r) and not(bkt.sign) and rsListEnded(me) and rsSumDue(me)) rsSumCompared(r) else unchangedAll
  def rsHeardOf(place: int): bool = AtLeastOnce and PlaceReadLossTold and bkt.pseq >= place
  def rsNeverHeardOf(place: int): bool = rsNoStop and not(PlaceReadLossTold) and bkt.pseq == place





  action rsOlderGap: bool =
    rsListsPassed("agedPass").then(addRecord("rewrite", "s1", Set("A"), ses.get("s1"))).then(rsPass("s1"))
      .then(rsPass("s2")).then(wk("r1")).then(rsLeadMoves).then(publish("B")).then(rsPass("s1")).then(rsCopy("s2"))
      .then(wk("r1")).then(pause("r1")).then(tick(MAXAGE)).then(rsAges).then(rsLeadMoves).then(rsAlive("r2"))
      .then(takeover("r2")).then(rsOldRows("r2")).then(ownerReadsBoth("r2")).then(ownerWrites("r2"))
      .then(rsFallsBehind("r2", "s2")).then(tick(1)).then(publish("B")).then(logCut(6)).then(publish("B"))
      .then(publish("B")).then(rsReadsOld("r2", "s1")).then(rsHandled("r2", "s1")).then(rsLooksStale("r2"))
      .then(writePlace("r2")).then(secondTakeover).then(rsEndedDone("r1")).then(ownerReadsBoth("r1"))
      .then(ownerReadsBoth("r1")).then(ownerWrites("r1"))
  run rsOlderGapToldOrder = rsOlderGap.expect(rsHeardOf(8))
  run rsOlderGapUntoldOrder = rsOlderGap.expect(rsNeverHeardOf(8))




  action rsNextPass: bool =
    pause("r1").then(resume("r2")).then(tick(LIFE)).then(rsAlive("r2")).then(takeover("r2"))
      .then(ownerReads("r2", "s2")).then(ownerReads("r2", "s2")).then(ownerWrites("r2")).then(ownerEndsMark("r2", "s2"))
  action rsMarkStandsIn: bool =
    rsEndedRecord.then(pause("r1")).then(tick(AGE71 - HOUR)).then(rewrite("s1")).then(rewrite("s2"))
      .then(rsLeadMoves).then(rsAlive("r2")).then(takeover("r2")).then(ownerReadsBoth("r2")).then(ownerReadsBoth("r2"))
      .then(rowOr("r2", "s1")).then(rowOr("r2", "s2")).then(pause("r2")).then(tick(MAXAGE - AGE71 + HOUR))
      .then(rsFourEnd).then(resume("r1")).then(rsAlive("r1")).then(takeover("r1")).then(ownerReads("r1", "s1"))
      .then(ownerReads("r1", "s1")).then(rsSinceOr("r1", "s1")).then(rsEndedDone("r1")).then(ownerWrites("r1"))
      .then(if (bkt.sign) unchangedAll else rsNextPass)
  run rsMarkStandsInToldOrder = rsMarkStandsIn.expect(rsHeardOf(6))
  run rsMarkStandsInUntoldOrder = rsMarkStandsIn.expect(rsNeverHeardOf(8) and rsOpenGapsOf("s2") == Set())


  action rsStartEnded: bool =
    rsOnlyS2In("agedPass").then(tick(HOUR)).then(rsAlive("r1")).then(publish("B")).then(rsPass("s1")).then(logCut(3))
      .then(publish("B")).then(publish("B")).then(rsPass("s1")).then(rsLooksStale("r1")).then(writePlace("r1"))
      .then(pause("r1")).then(tick(MAXAGE - HOUR)).then(rewrite("s1")).then(rewrite("s2"))
      .then(ageLog).then(ageLog).then(ageLog).then(rsAlive("r2")).then(takeover("r2")).then(rsOldRows("r2"))
      .then(ownerReadsBoth("r2")).then(ownerReadsBoth("r2")).then(ownerWrites("r2")).then(tick(MIN))
      .then(ownerWrites("r2"))
  run rsStartEndedSignedOrder = rsStartEnded.expect(rsStartSigned(5))
  run rsStartEndedUntoldOrder = rsStartEnded.expect(rsNeverHeardOf(7))






  action rsNextStays(from: str, other: str, d: int): bool = pause(from).then(resume(other)).then(tick(d))
    .then(rsAlive(other)).then(takeover(other)).then(ownerReads(other, "s1")).then(ownerWrites(other))
  action rsMarkAgain: bool =
    rsPassByOldIn("agedPass", true).then(tick(MIN)).then(ownerReads("r2", "s1")).then(ownerWrites("r2"))
      .then(tick(MAXAGE)).then(rsAges).then(rsAlive("r2")).then(ownerReads("r2", "s1")).then(ownerWrites("r2"))
      .then(rsNextStays("r2", "r1", 1)).then(tick(HOUR)).then(rewrite("s1")).then(rsAlive("r1"))
      .then(ownerReads("r1", "s1")).then(ownerWrites("r1")).then(rsNextStays("r1", "r2", AGE71 - 1))
  def rsNoneFor(s: str): bool = not(copiesOf(s).exists(c => c.gapTo > 0))
  run rsMarkAgainSparedOrder = rsMarkAgain.expect(rsAgedGood and rsNoneFor("s1") and bkt.pseq == 7)
  run rsMarkAgainNeedlessOrder = rsMarkAgain.expect(rsNoStop and not(GapOnce) and rsAgedGaps("s1").size() == 2)


  action rsSecondRead: bool =
    rsPassByOld(false).then(rsReadsOld("r2", "s1")).then(rsReadsOld("r2", "s2")).then(ownerReadsBoth("r2"))
      .then(tick(MIN)).then(ownerWrites("r2")).then(ownerReadsBoth("r2")).then(ownerWrites("r2"))
  run rsSecondReadToldOrder = rsSecondRead.expect(rsPassTold)
  run rsSecondReadStopOrder = rsSecondRead.expect(rsStartSigned(4))


  action rsStartGone: bool =
    rsListsPassed("cutTwice").then(rewrite("s1")).then(rsPass("s1")).then(rsPass("s2")).then(wk("r1")).then(logCut(2))
      .then(publish("B")).then(publish("B")).then(rsCopy("s1")).then(rsCopy("s2")).then(rsLooksStale("r1"))
      .then(rowOr("r1", "s1")).then(rowOr("r1", "s2")).then(writePlace("r1")).then(r2Takes)
  run rsStartGoneSignedOrder = rsStartGone.expect(rsStartSigned(4))
  run rsStartGoneLaterOrder =
    rsStartGone.expect(not(bkt.sign)).then(ownerWrites("r2")).expect(rsStartSigned(4))





  action rsRowBetween: bool =
    initProfile("listRows").then(rsPass("s1")).then(rsPass("s2")).then(wk("r1")).then(rsLeadMoves).then(rsPass("s1"))
      .then(rsPass("s2")).then(publish("B")).then(rsCopy("s1")).then(rsCopy("s2")).then(wk("r1"))
      .then(rsRowGone("s2")).then(takeover("r2"))
      .then(if (rsRowWord("r2", "s2") != "") rsRowGap("r2", "s2") else handle("r2", "s2", false))
  val rsRowWordSaid: bool = copiesOf("s2").exists(c => c.reason == "row_lost")
  run rsRowBetweenToldOrder = rsRowBetween.expect(rsRowWordSaid and GapEntryCaused and bkt.pseq == 3)
  run rsRowBetweenUntoldOrder =
    rsRowBetween.expect(not(rsRowWordSaid) and nodes.get("r2").sc.get("s2") == 3 and bkt.pseq == 3)
}





module wayALossNearValueOrders {
  import waFault.* from "./way_a"
  import wayA.* from "./way_a"
  import wayARuns.* from "./way_a"
  import wayAReadService.* from "./way_a"
  import wayALossNearOrders.*

  action valuePlaced(r: str): bool = if (bkt.sign or bkt.owner != r) unchangedAll else wk(r)

  action valueReads(r: str): bool = if (bkt.sign or bkt.owner != r) unchangedAll else
    rsHandledIfAny(r, "s1").then(rsHandledIfAny(r, "s1")).then(rsHandledIfAny(r, "s1"))
      .then(rsHandledIfAny(r, "s2")).then(rsHandledIfAny(r, "s2")).then(rsHandledIfAny(r, "s2"))
  action valueRound(r: str): bool = valueReads(r).then(valuePlaced(r))
  action valueAgain(r: str): bool = if (alive(nodes.get(r))) unchangedAll else reconnect(r).then(readIds(r))

  action valueGoesOn: bool = r1Again.then(valuePlaced("r1"))

  action valueDraw: bool = rsKeyAnew(false).then(rsDrawReadBack)

  action valueLearns: bool = if (owns("r1")) rsFormerLearns("r1") else unchangedAll
  action valueLands: bool =
    valueLearns.then(valueAgain("r2")).then(takeover("r2")).then(valuePlaced("r2")).then(valueRound("r2"))
  val valueNothingTold: bool = rsNoStop and rsNoGaps and GapOnce and NoRepeat and LostKeyTold and NoNeedlessValue

  def valueHeard(s: str, at: int, open: bool): bool = rsHeardStart(s) == Set((Set(("log", 2)), at * 5000, open))





  action valueBefore(signed: bool, known: int): bool =
    rsListsPassed("valueCases").then(rsNextForBoth("B")).then(wk("r1")).then(logCut(2)).then(publish("B"))
      .then(if (signed) rsLookAgain("r1") else unchangedAll)
      .then(rsLogRecovers(3, known)).then(rsDrawLog(false)).then(rsDrawReadBack).then(r1Again)
      .then(valuePlaced("r1")).then(valueRound("r1"))
  def valueLossTold(place: int): bool = rsNoStop and rsNoGaps and LostAboveThrough and StoredReadLossTold
    and rs.cutTo == -1 and log.id == 2 and bkt.pseq == place

  val valueLossUnseen: bool =
    not(AtLeastOnce) and not(LostAboveThrough) and rsNoGaps and not(bkt.sign) and log.id == 2 and bkt.pseq == 3
  run valueBeforeToldOrder = valueBefore(false, 2).expect(valueLossTold(3) and rs.logRecovery.through == 2)
  run valueBeforeZeroToldOrder = valueBefore(false, 0).expect(valueLossTold(3) and rs.logRecovery.through == 0)
  run valueBeforeUnseenOrder = valueBefore(false, 2).expect(valueLossUnseen)
  run valueSignedGoesOnOrder = valueBefore(true, 2).expect(valueLossTold(3) and OldSignEnds and ghost.signLog == 1)
  run valueSignedUnseenOrder = valueBefore(true, 2).expect(valueLossUnseen and ghost.signLog == 1)
  run valueSignedStaysOrder =
    valueBefore(true, 2).expect(bkt.sign and not(OldSignEnds) and ghost.signLog == 1 and log.id == 2)



  action valueSignedHour: bool =
    rsListsPassed("valueCases").then(rsNextForBoth("B")).then(wk("r1")).then(logCut(2)).then(publish("B"))
      .then(rsLookAgain("r1")).then(tick(HOUR)).then(publish("B")).then(rsLogRecovers(4, 4)).then(rsConfirmLog)
      .then(r1Again).then(valuePlaced("r1")).then(valueRound("r1"))
  run valueSignedHourToldOrder = valueSignedHour.expect(valueLossTold(4) and rs.logRecovery.through == 2)
  run valueSignedHourUnseenOrder =
    valueSignedHour.expect(rsUnseenAt(4) and rsNoGaps and not(LostAboveThrough) and log.id == 2)






  action valueUsedAgain: bool =
    rsListsPassed("valueCases").then(publish("B")).then(publish("B")).then(rsCopy("s1")).then(rsCopy("s1"))
      .then(logRestore(4)).then(tick(1)).then(logCut(2)).then(publish("B")).then(rsDrawLog(true))
      .then(valueGoesOn).then(valueRound("r1")).then(rsSignIn("s2"))
  run valueUsedAgainToldOrder =
    valueUsedAgain.expect(rsNoStop and StoredReadLossTold and RSRecoveryStart and RSGapStart and bkt.pseq == 3
      and rs.logRecovery.through == 2 and rs.limit == (2, 2, ent(2).uid) and valueHeard("s2", 0, false))
  run valueUsedAgainUntoldOrder =
    valueUsedAgain.expect(rsNoStop and not(StoredReadLossTold) and not(RSRecoveryStart) and bkt.pseq == 3
      and rs.logRecovery.through == 3 and valueHeard("s2", 1, false))





  action valueCarried(moved: bool): bool =
    rsListsPassed("valueCases").then(if (moved) unchangedAll else takeBackup)
      .then(rsNextForBoth("B")).then(if (moved) wk("r1").then(wk("r1")).then(takeBackup) else unchangedAll)
      .then(rsNextForBoth("B")).then(wk("r1")).then(rsComesBack(4)).then(valueGoesOn)
      .then(rsNextForBoth("B")).then(rsBucketBack).then(valueDraw).then(valueLands)
  run valueCarriedNoGapOrder =
    valueCarried(false).expect(valueNothingTold and log.id == 2 and rs.logRecovery.through == 2 and bkt.pseq == 5)
  run valueCarriedMovedNoGapOrder =
    valueCarried(true).expect(valueNothingTold and log.id == 2 and rs.logRecovery.through == 3 and bkt.pseq == 5)
  run valueCarriedNeedlessGapOrder =
    valueCarried(false).expect(rsNoStop and not(GapOnce) and not(rsNoGaps) and log.id == 2 and bkt.pseq == 5)
  run valueCarriedNeedlessValueOrder = valueCarried(false).expect(rsNoStop and not(NoNeedlessValue) and log.id == 3)




  action valueTime: bool =
    rsListsPassed("valueCases").then(rsNextForBoth("B")).then(rsNextForBoth("B")).then(wk("r1")).then(wk("r1"))
      .then(rsLogRecovers(4, 3)).then(rsConfirmLog).then(valueGoesOn).then(rsCopy("s1")).then(publish("B"))
      .then(rsCopy("s1")).then(loseCopy(5)).then(valueAgain("r2")).then(r2Takes).then(valuePlaced("r2"))
      .then(valueRound("r2"))
  val valueTimeStands: bool = rsNoStop and log.id == 2 and bkt.pseq == 5 and bkt.m >= 4 and mbox.lost == Set(5)
  run valueTimeNoGapOrder = valueTime.expect(valueTimeStands and rsNoGaps and GapOnce)
  run valueTimeNeedlessGapOrder =
    valueTime.expect(valueTimeStands and not(GapOnce) and rsOneGapAt("s1", 4) and rsGapsOf("s2") == Set())




  action valueLaterLoss: bool =
    valueCarried(false).then(publish("B")).then(rsHandled("r2", "s1")).then(logCut(5)).then(publish("B"))
      .then(rsHandled("r2", "s2")).then(valuePlaced("r2")).then(publish("B")).then(valueRound("r2"))
  def valueLossSigned(place: int): bool = AtLeastOnce and SignOnlyAfterLoss and StoredReadLossTold and bkt.sign
    and log.id == 2 and bkt.plog == 2 and bkt.pseq == place
  def valueLossSilent(place: int): bool = rsUnseenAt(place) and rsNoGaps and not(StoredReadLossTold) and log.id == 2
  run valueLaterLossSignedOrder = valueLaterLoss.expect(valueLossSigned(5))


  run valueLaterLossLateOrder =
    valueLaterLoss.expect(rsUnseenAt(7) and rsNoGaps and log.id == 2).then(followTail("r2")).expect(valueLossSigned(7))









  action valueFollows(r: str): bool =
    val me = nodes.get(r)
    if (mbox.copies.exists(c => c.at > me.fpos and c.st <= me.funtil and not(hidden(c)))) followTail(r)
    else unchangedAll
  action valueGapLater(s: str): bool =
    val a = rs.records.get(s)
    val moved = a.gaps.map(g => { ...g, since: g.since + 5000, openStart: false })
    all {
      rs' = { ...rs, records: rs.records.set(s, { ...a, gaps: moved }) },
      env' = env, log' = log, mbox' = mbox, bkt' = bkt, nodes' = nodes, wire' = wire, ghost' = ghost,
      backup' = backup, rsg' = rsg, ses' = ses, priv' = priv,
    }
  action valueReached(form: str): bool =
    rsListsPassed("valueCases").then(rsNextForBoth("B")).then(wk("r1")).then(rsComesBack(3)).then(valueGoesOn)
      .then(if (form == "younger") rsSignIn("s2") else unchangedAll).then(publish("B")).then(rsCopy("s1"))
      .then(if (form == "younger") unchangedAll else rsSignIn("s2"))
      .then(if (form == "later") valueGapLater("s2") else unchangedAll).then(valueFollows("r1")).then(logCut(3))
      .then(rewrite("s1")).then(rsHandled("r1", "s2")).then(valuePlaced("r1")).then(publish("B")).then(valueRound("r1"))
  action valueReachedLow: bool =
    rsListsPassed("valueCases").then(publish("B")).then(rsCopy("s1")).then(publish("B")).then(rsCopy("s1"))
      .then(rsComesBack(4)).then(valueGoesOn).then(rsSignIn("s2")).then(valueFollows("r1")).then(logCut(2))
      .then(publish("B")).then(publish("B")).then(publish("B")).then(valueRound("r1"))
  val valueReachEnd: bool = not(bkt.sign) and log.id == 2 and bkt.pseq == 5
  def valueReachesNot(form: str): bool = valueReachEnd and not(StoredReadLossTold) and rsReadsTold(form)
  run valueReachedToldOrder = valueReached("told").expect(
    valueReachEnd and StoredReadLossTold and rsg.readOwes.exists(x => not(rsReadLossTold(x))))
  run valueReachedYoungerOrder = valueReached("younger").expect(valueReachesNot("by-time"))
  run valueReachedLaterOrder = valueReached("later").expect(valueReachesNot("any-start"))
  run valueReachedBelowOrder = valueReachedLow.expect(valueReachesNot("any-number"))


  action valuePlaceOnly: bool =
    rsListsPassed("valueCases").then(rsNextForBoth("B")).then(wk("r1")).then(rsComesBack(3)).then(valueGoesOn)
      .then(takeBackup).then(rsNextForBoth("B")).then(rsBucketBack).then(valueLands)
  run valuePlaceOnlyNoGapOrder =
    valuePlaceOnly.expect(valueNothingTold and log.id == 2 and rs.logRecovery.through == 3 and bkt.pseq == 4)





  action valueReturned: bool =
    rsListsPassed("valueCases").then(publish("B")).then(rsCopy("s1")).then(writeRow("r1", "s1"))
      .then(valuePlacePastS2).then(rsComesBack(3)).then(valueGoesOn).then(valuePlacePastS2).then(rsSignIn("s2"))
      .then(takeBackup).then(logCut(2)).then(publish("B")).then(rsBucketBack).then(publish("B")).then(valueLands)
  run valueReturnedSignedOrder = valueReturned.expect(valueLossSigned(3))
  run valueReturnedUnseenOrder = valueReturned.expect(valueLossSilent(4))



  action valueEnded: bool =
    rsListsPassed("valueCases").then(rsNextForBoth("B")).then(wk("r1")).then(takeBackup)
      .then(rsComesBack(3)).then(valueGoesOn).then(rsNextForBoth("B")).then(rewrite("s1")).then(rewrite("s2"))
      .then(tick(MAXAGE)).then(ageLog).then(ageLog).then(ageLog).then(rsBucketBack).then(valueDraw)
  run valueEndedKeepsOrder =
    valueEnded.expect(NoNeedlessValue and log.id == 2 and rs.logRecovery.through == 0 and log.first == 4)
  run valueEndedDrawsOrder = valueEnded.expect(not(NoNeedlessValue) and log.id == 3 and log.first == 4)



  action valueUnplaced: bool =
    initProfile("valueCases").then(takeBackup).then(rsPass("s1")).then(rsPass("s1")).then(rsPass("s2"))
      .then(rsPass("s2")).then(wk("r1")).then(rsNextForBoth("B")).then(wk("r1")).then(rsComesBack(3))
      .then(valueGoesOn).then(rsNextForBoth("B")).then(rsBucketBack).then(valueDraw).then(valueLands)
      .then(valueRound("r2"))
  run valueUnplacedKeepsOrder =
    valueUnplaced.expect(valueNothingTold and log.id == 2 and rs.logRecovery.through == 0 and bkt.pseq == 4)
  run valueUnplacedDrawsOrder = valueUnplaced.expect(not(NoNeedlessValue) and log.id == 3)


  run valueNoCopyNewValueOrder =
    rsListsPassed("valueCases").then(takeBackup).then(rsComesBack(2)).then(rsBucketBack).then(valueDraw)
      .expect(NoNeedlessValue and log.id == 3 and rs.logRecovery.before == 1 and rs.logRecovery.through == 0)






  action valueReused: bool =
    rsListsPassed("valueCases").then(rsNextForBoth("B")).then(rsNextForBoth("B")).then(wk("r1")).then(wk("r1"))
      .then(rsComesBack(3)).then(valueGoesOn).then(rewrite("s1")).then(rsPass("s1")).then(rsPass("s2"))
      .then(logCut(3)).then(publish("B")).then(rsNextForBoth("B")).then(valueAgain("r2")).then(r2Takes)
      .then(valuePlaced("r2")).then(valueRound("r2"))
  run valueReusedGapOrder =
    valueReused.expect(rsGapsGood and log.id == 2 and bkt.pseq == 5 and SESSIONS.forall(s => rsOneGapAt(s, 4)))
  run valueReusedUnseenOrder = valueReused.expect(rsUnseenAt(5) and rsNoGaps and log.id == 2)

  action valueNumber: bool =
    rsListsPassed("valueCases").then(rsNextForBoth("B")).then(rsNextForBoth("B")).then(wk("r1")).then(wk("r1"))
      .then(rsComesBack(3)).then(valueGoesOn).then(publish("B")).then(valueAgain("r2")).then(r2Takes)
      .then(valuePlaced("r2")).then(valueRound("r2"))
  run valueNumberNoStopOrder = valueNumber.expect(rsNoStop and rsNoGaps and log.id == 2 and bkt.pseq == 4)
  run valueNumberStopOrder = valueNumber.expect(rsNeedlessStop and log.id == 2)







  action valueOwed(there: str): bool =
    rsListsPassed("valueCases").then(publish("B")).then(publish("B")).then(rsCopy("s1")).then(rsCopy("s1"))
      .then(writeRow("r1", "s1")).then(valuePlacePastS2).then(takeBackup).then(rsComesBack(4)).then(valueGoesOn)
      .then(rsCopy("s2")).then(rsSignIn("s2")).then(if (there == "start") loseStart else logCut(3))
      .then(if (there == "another") publish("B") else unchangedAll).then(rsBucketBack).then(valueDraw)
  val valueOwedTold: bool = LostKeyTold and LostKeyNew and StoredReadLossTold and log.id == 3
    and rs.logRecovery.before == 2 and rs.logRecovery.through == 0
  run valueOwedToldOrder = valueOwed("another").expect(valueOwedTold)
  run valueOwedEmptyToldOrder = valueOwed("none").expect(valueOwedTold)
  run valueOwedStartToldOrder = valueOwed("start").expect(valueOwedTold and log.first == 5)

  run valueOwedStartKeptOrder = valueOwed("start").expect(not(LostKeyNew) and log.id == 2 and log.first == 5)



  action valueOwedGoesOn(there: str): bool =
    valueOwed(there).then(if (log.last < 4) publish("B") else unchangedAll).then(valueLands).then(valueRound("r2"))
  val valueOwedUntold: bool = rsNoStop and rsNoGaps and not(LostKeyTold) and not(StoredReadLossTold) and log.id == 2
    and bkt.pseq == 4
  run valueOwedUnseenOrder = valueOwedGoesOn("another").expect(valueOwedUntold)
  run valueOwedEmptyUnseenOrder = valueOwedGoesOn("none").expect(valueOwedUntold)
  val valueOwedSigned: bool = AtLeastOnce and SignOnlyAfterLoss and bkt.sign and LostKeyTold and StoredReadLossTold
    and not(LostKeyNew) and log.id == 2
  run valueOwedSignedOrder = valueOwedGoesOn("another").expect(valueOwedSigned)
  run valueOwedEmptySignedOrder = valueOwedGoesOn("none").expect(valueOwedSigned)



  action valueNextOwner: bool =
    valueOwed("another").then(valueLands).then(if (bkt.owner == "r2") unchangedAll else valueLands)
      .then(valueRound("r2"))
  run valueKeyStaysOrder = valueNextOwner.expect(valueOwedTold and rsNoStop and bkt.owner == "r2" and bkt.pseq == 4)
  run valueCopyWinsOrder = valueNextOwner.expect(valueOwedUntold and bkt.owner == "r2")




  action valueOldRead(read: bool): bool =
    valueOwed("none").then(valueLands)
      .then(if (read) rsReadsOld("r2", "s1").then(rsReadsOld("r2", "s2")) else unchangedAll).then(valuePlaced("r2"))
  run valueOldReadNeedlessStopOrder =
    valueOldRead(true).expect(bkt.sign and log.id == 3 and ghost.signLog == 3 and not(ghost.cutLogs.contains(3))
      and rsg.oldSign == Set(3) and SignOnlyAfterLoss)
  run valueNoReadNoStopOrder = valueOldRead(false).expect(rsNoStop and log.id == 3)
  run valueNoReadNeedlessSignOrder = valueOldRead(false).expect(rsNeedlessStop and log.id == 3)







  action valueAboveBack(place: str): bool =
    rsListsPassed("valueCases").then(publish("B")).then(tick(1)).then(publish("B")).then(rsCopy("s1"))
      .then(if (place == "young") rsLeadMoves.then(valuePlaceYoung) else if (place == "at") valuePlacePastS2
        else unchangedAll).then(takeBackup)
      .then(if (place == "young" and rsByStart) rsCopy("s1").then(valuePlacePastS2) else unchangedAll)
      .then(rsComesBack(4)).then(valueGoesOn).then(rsSignIn("s2")).then(tick(1)).then(logCut(2))
      .then(publish("B")).then(publish("B"))
      .then(if (nodes.get("r1").sc.get("s1") < 3) rsPass("s1") else unchangedAll).then(rsCopy("s1")).then(rsBucketBack)
  action valueAbovePlace(place: str): bool = valueAboveBack(place).then(valueDraw)




  run valueAbovePlaceCounterexample =
    valueAbovePlace("below").then(valueLands).expect(rsNoStop and rsNoGaps and LostKeyTold and not(StoredReadLossTold)
      and log.id == 2 and rs.logRecovery.through == 2 and bkt.pseq == 4 and valueHeard("s2", 1, false))

  val valueBothTold: bool = LostKeyTold and StoredReadLossTold and log.id == 3 and rs.logRecovery.through == 0
    and SESSIONS.forall(s => rs.records.get(s).gaps.exists(g => rsCauses(g).contains(("log", 3)) and g.openStart))
  run valueAtPlaceToldOrder =
    valueAbovePlace("at").then(rsSignIn("s1")).then(rsSignIn("s2")).expect(valueBothTold)


  run valueBetweenToldOrder =
    valueAbovePlace("young").then(rsSignIn("s1")).then(rsSignIn("s2")).expect(valueBothTold)
  def valueKeptUntold(through: int): bool = rsNoStop and not(LostKeyTold) and not(StoredReadLossTold) and log.id == 2
    and rs.logRecovery.through == through and bkt.pseq == 4
  run valueBetweenUntoldOrder = valueAbovePlace("young").then(valueLands).expect(valueKeptUntold(2))



  action valueKeyStale(newTaker: bool): bool =
    valueAboveBack("young").then(rsKeyStale(false)).then(rsDrawReadBack).then(valueLearns).then(valueAgain("r2"))
      .then(rsTakesStale("r2")).then(valueReads("r2")).then(rowOr("r2", "s1")).then(rowOr("r2", "s2"))
      .then(rsLooksStale("r2")).then(writePlace("r2"))
      .then(if (newTaker) pause("r2").then(valueAgain("r1")).then(takeover("r1")).then(valueReads("r1")) else unchangedAll)
      .then(tick(MIN)).then(valuePlaced(if (newTaker) "r1" else "r2"))
  val valueKeptSigned: bool = AtLeastOnce and SignOnlyAfterLoss and bkt.sign and LostKeyTold and StoredReadLossTold
    and log.id == 2 and rs.logRecovery.through == 3 and bkt.pseq == 4
  run valueKeyStaleSignedOrder = valueKeyStale(false).expect(valueKeptSigned)
  run valueKeyStaleUntoldOrder = valueKeyStale(false).expect(valueKeptUntold(3))
  run valueKeyStaleNextSignedOrder = valueKeyStale(true).expect(valueKeptSigned)
  run valueKeyStaleNextUntoldOrder = valueKeyStale(true).expect(valueKeptUntold(3))









  action valueNoLists(kept: int, aged: bool, delay: int): bool =
    rsListsPassed("listGone").then(publish("B")).then(rewrite("s1")).then(rewrite("s2"))
      .then(if (aged) tick(MAXAGE).then(ageLog).then(ageLog).then(ageLog) else unchangedAll)
      .then(rsComesBack(kept)).then(tick(delay)).then(rsSignIn("s1")).then(rsSignIn("s2"))
  val valueStartsRight: bool = RSGapStart and RSRecoveryStart
  def valueBothHeard(at: int): bool = valueStartsRight and SESSIONS.forall(s => valueHeard(s, at, true))

  run valueNoListsToldOrder = valueNoLists(3, true, 0).expect(valueBothHeard(0 - MAXAGE))
  run valueNoListsLateToldOrder = valueNoLists(3, true, 2 * MAXAGE).expect(valueBothHeard(0 - MAXAGE))

  run valueNoListsYoungToldOrder = valueNoLists(3, false, 0).expect(valueBothHeard(0))
  run valueOneListToldOrder =
    valueNoLists(4, true, 0).expect(valueStartsRight and valueHeard("s1", 0, false) and valueHeard("s2", 0, true))
  def valueSilent(s: str): bool = rs.records.get(s).logId == log.id and rs.records.get(s).gaps == Set()
  run valueNoListsSilentOrder = valueNoLists(3, true, 0).expect(SESSIONS.forall(s => valueSilent(s)))
  run valueOneListSilentOrder = valueNoLists(4, true, 0).expect(valueHeard("s1", 0, false) and valueSilent("s2"))



  action valueRenewed(renewed: bool): bool =
    rsListsPassed("listGone").then(publish("B")).then(if (renewed) rewrite("s1") else unchangedAll)
      .then(rsComesBack(3)).then(rsSignIn("s1"))
  run valueRenewedOpenOrder = valueRenewed(true).expect(RSGapStart and valueHeard("s1", 0, true))
  run valueRenewedClosedOrder = valueRenewed(true).expect(valueHeard("s1", 0, false))
  run valueKeptClosedOrder = valueRenewed(false).expect(RSGapStart and valueHeard("s1", 0, false))
  run valueKeptOpenOrder = valueRenewed(false).expect(valueHeard("s1", 0, true))



  action valueOlderMissed: bool =
    rsListsPassed("listGone").then(tick(MAXAGE)).then(publish("B")).then(tick(1)).then(publish("B"))
      .then(rewrite("s1")).then(rewrite("s2")).then(ageLog).then(ageLog).then(rsComesBack(4)).then(rsSignIn("s1"))
  run valueOlderMissedOpenOrder =
    valueOlderMissed.expect(valueStartsRight and valueHeard("s1", MAXAGE + 1, true))
  run valueOlderMissedLateOrder =
    valueOlderMissed.expect(not(RSGapStart) and valueHeard("s1", MAXAGE + 1, false))



  run valueRenewedTwiceClosedOrder =
    rsListsPassed("valueCases").then(publish("B")).then(tick(1)).then(publish("B")).then(rewrite("s1"))
      .then(rsComesBack(3)).then(rewrite("s1")).then(rewrite("s1")).then(rsSignIn("s1"))
      .expect(valueStartsRight and valueHeard("s1", 0, false))
}







module wayALossNearValue {
  import wayA.* from "./way_a"
  import wayALossNear.*
  import wayALossNearNamed.*
















  action startValueBefore: bool = startIn("valueCases", "valueBefore")
  action startValueSigned: bool = startIn("valueCases", "valueSigned")
  action startValueBucket: bool = startIn("valueCases", "valueBucket")
  action startValueAfter: bool = startIn("valueCases", "valueAfter")
  action startValueTable: bool = startIn("valueCases", "valueTable")
  action startValueNoList: bool = startIn("listGone", "valueNoList")
  action startValueBetween: bool = startIn("valueCases", "valueBetween")
  val valueBucketBack: bool = Set("valueBucket", "valueAfter", "valueTable", "valueBetween").contains(start)
  val valueScriptEnd: int = if (start == "valueTable") 33 else if (start == "valueBetween") 35
    else if (valueBucketBack) 34 else 16

  action valueWaits: bool = all {
    env' = env, log' = log, mbox' = mbox, bkt' = bkt, nodes' = nodes, wire' = wire, ghost' = ghost, keepRest,
  }
  action valueCopy(from: int, s: str): bool = any {
    all { script == from, handle("r1", s, false) },
    all { script == from + 1, nearPush("r1") },
    all { script == from + 2, nearStore("r1") },
  }
  action valueLossFirst: bool = any {
    all { script == 8 or script == 13, publish("B") },
    valueCopy(9, "s1"),
    all { script == 12, logCut(2) },
    all { script == 14, if (start == "valueSigned") rsLookAgain("r1") else valueWaits },
    all { script == 15, nondet known = 0.to(2).oneOf() rsLogRecovers(3, known) },
  }
  action valueGoesBack: bool = any {
    all { script == 8, if (start == "valueBucket") takeBackup else valueWaits },
    all { script == 9 or script == 28, publish("B") },
    valueCopy(10, "s1"), valueCopy(13, "s2"), valueCopy(29, "s1"),
    all { script == 16 or script == 25, rsLookAgain("r1") },
    all { script == 17, writeRow("r1", "s1") },
    all { script == 18, writeRow("r1", "s2") },
    all { script == 19 or script == 26, writePlace("r1") },
    all { script == 20, logRestore(3) },
    all { script == 21, rsDrawLog(false) },
    all { script == 22, rsDrawReadBack },
    all { script == 23, reconnect("r1") },
    all { script == 24, readIds("r1") },
    all { script == 27,
      if (start == "valueAfter") takeBackup else if (start == "valueBucket") rsSignIn("s2") else valueWaits },
    all { script == 32, any { all { start == "valueAfter", logCut(3) }, valueWaits } },
    all { script == 33, rsBucketBack },
  }
  action valueTableBack: bool = any {
    all { script == 8 or script == 9, publish("B") },
    valueCopy(10, "s1"), valueCopy(13, "s1"), valueCopy(26, "s2"),
    all { script == 16, writeRow("r1", "s1") },
    all { script == 17, valuePlacePastS2 },
    all { script == 18, takeBackup },
    all { script == 19, logRestore(4) },
    all { script == 20, rsDrawLog(false) },
    all { script == 21, rsDrawReadBack },
    all { script == 22, reconnect("r1") },
    all { script == 23, readIds("r1") },
    all { script == 24, rsLookAgain("r1") },
    all { script == 25, writePlace("r1") },
    all { script == 29, rsSignIn("s2") },
    all { script == 30, logCut(3) },
    all { script == 31, any { publish("B"), valueWaits } },
    all { script == 32, rsBucketBack },
  }
  action valueListsGo: bool = any {
    all { script == 8, publish("B") },
    all { script == 9, rewrite("s1") },
    all { script == 10, rewrite("s2") },
    all { script == 11, tick(MAXAGE) },
    all { script > 11 and script < 15, ageLog },
    all { script == 15, logRestore(3) },
  }


  action valueOwner: bool = all { bkt.owner != "", placedGoesOn }
  action valueEntry: bool = all {
    log.last < 6,
    any { nondet t = TOPICS.oneOf() publish(t), nondet s = SESSIONS.oneOf() rewrite(s) },
  }

  action valueLoses: bool = all {
    start != "valueBucket" or rs.keyBack == 0, log.last > 2,
    nondet k = 2.to(log.last - 1).oneOf() logCut(k),
  }

  action valueKeys: bool = any {
    nondet answered = Set(false, true).oneOf() any { rsDrawLog(answered), rsKeyAnew(answered) },
    rsDrawReadBack,
  }
  action valueRandom: bool = any {
    valueOwner, valueOwner, valueOwner, valueOwner, all { bkt.plog == log.id, workWide },
    all { bkt.owner != "", followTail(bkt.owner) },
    formerLearns, formerLands, comesBack, comesBack, takes, valueEntry, valueLoses, valueKeys, valueKeys, timePasses,
    nondet s = SESSIONS.oneOf() rsSignIn(s),
  }
  action stepValue: bool = all {
    if (script < 8) both else if (script >= valueScriptEnd) valueRandom
    else if (start == "valueTable") valueTableBack else if (valueBucketBack) valueGoesBack
    else if (start == "valueNoList") valueListsGo else valueLossFirst,
    script' = script + 1, start' = start,
  }

  action valueBetweenBack: bool = any {
    all { script == 8 or script == 10 or script == 28 or script == 29, publish("B") },
    all { script == 9 or script == 26, tick(1) },
    valueCopy(11, "s1"), valueCopy(31, "s1"),

    all { script == 30, if (nodes.get("r1").sc.get("s1") < 3) handle("r1", "s1", false) else valueWaits },
    all { script == 14, writeRow("r1", "s1") },
    all { script == 15, rsLeadMoves },
    all { script == 16, valuePlaceYoung },
    all { script == 17, takeBackup },
    all { script == 18, logRestore(4) },
    all { script == 19, rsDrawLog(false) },
    all { script == 20, rsDrawReadBack },
    all { script == 21, reconnect("r1") },
    all { script == 22, readIds("r1") },
    all { script == 23, rsLookAgain("r1") },
    all { script == 24, writePlace("r1") },
    all { script == 25, rsSignIn("s2") },
    all { script == 27, logCut(2) },
    all { script == 34, rsBucketBack },
  }

  action stepBetween: bool = all {
    if (script < 8) both else if (script < valueScriptEnd) valueBetweenBack else any {
      valueRandom, valueRandom, valueRandom, valueRandom, valueRandom,
      nondet answered = Set(false, true).oneOf() rsKeyStale(answered),
      all { bkt.owner != "", rsLooksStale(bkt.owner) },
      nondet r = REPLICAS.oneOf() all { env.now < log.lead.since + OLDLEAD, rsTakesStale(r) },
    },
    script' = script + 1, start' = start,
  }


  val LostKeyNewOrOpen: bool = rsLimitLost(false) or (LostKeyNew and RestoredLossNotPassed)

  val staleKeySeen: bool = script > valueScriptEnd and rs.limit._1 == log.id and rs.limit._2 > 2


  val NoGapWithoutLogLoss: bool = start != "valueBucket" or ghost.cutNums != Set()
    or not(mbox.copies.exists(c => c.gapTo > 0))


  val AtLeastOnceFromEnd: bool = script < valueScriptEnd or AtLeastOnce

  val NoListRecoveryTold: bool = start != "valueNoList" or SESSIONS.forall(s =>
    val a = rs.records.get(s)
    log.id == 1 or a.logId != log.id or a.gaps.exists(g => rsg.tells.get(g.gapId).causes.contains(("log", log.id))
      and (g.openStart or g.since <= env.stored.get(ent(3).uid) / SUB * 5000)))



  val valueSeen: bool = script > valueScriptEnd and rs.logRecovery.drawn and log.id > 1
    and (if (start == "valueNoList") SESSIONS.forall(s => rs.records.get(s).logId == log.id)
      else bkt.plog == log.id and (start == "valueTable" or bkt.pseq >= 3)
        and (not(valueBucketBack) or bkt.owner != ""))
}
