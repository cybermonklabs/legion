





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










  pure def scriptEnd(x: str): int = if (x == "refilled") 15 else if (x == "late") 13
    else if (x == "lateRead") 16 else if (x == "recovers") 8 else if (x == "belowLimit") 18
    else if (x == "usedAgain") 20 else 21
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


  action goesOn: bool =
    val r = bkt.owner
    val me = nodes.get(r)
    val due = SESSIONS.filter(s => me.pend.get(s).st == "idle" and me.sc.get(s) <= log.last)
    val low = due.filter(s => due.forall(x => me.sc.get(s) <= me.sc.get(x)))
    val refused = SESSIONS.filter(s => me.pend.get(s).st == "check")
    if (not(rsCompared(me))) rsLookAgain(r)
    else if (wire.exists(w => w.rep == r and w.stage == "client")) nearPush(r)
    else if (wire.exists(w => w.rep == r)) nearStore(r)
    else if (refused != Set()) all { refused != Set(), nondet s = refused.oneOf() check(r, s) }
    else if (low != Set()) all { low != Set(), nondet s = low.oneOf() handle(r, s, false) }
    else if (not(me.looked)) rsLookAgain(r)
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

  val takeoverSignSeen: bool =
    bkt.sign and ghost.signPlace < 0 and bkt.owner != "" and nodes.get(bkt.owner).namedLead != 0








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

  val limitSignSeen: bool = bkt.sign and rsRestoredLost != Set()
}





module wayALossNearValueOrders {
  import waFault.* from "./way_a"
  import wayA.* from "./way_a"
  import wayARuns.* from "./way_a"
  import wayAReadService.* from "./way_a"
  import wayALossNearOrders.*

  action valuePlaced(r: str): bool = if (bkt.sign) unchangedAll else wk(r)

  action valueRound(r: str): bool = if (bkt.sign) unchangedAll else
    rsHandledIfAny(r, "s1").then(rsHandledIfAny(r, "s1")).then(rsHandledIfAny(r, "s1"))
      .then(rsHandledIfAny(r, "s2")).then(rsHandledIfAny(r, "s2")).then(rsHandledIfAny(r, "s2")).then(wk(r))
  action valueAgain(r: str): bool = if (alive(nodes.get(r))) unchangedAll else reconnect(r).then(readIds(r))

  action valueGoesOn: bool = r1Again.then(valuePlaced("r1"))

  action valueDraw: bool = rsKeyAnew(false).then(rsDrawReadBack)

  action valueLands: bool =
    rsFormerLearns("r1").then(valueAgain("r2")).then(takeover("r2")).then(valuePlaced("r2")).then(valueRound("r2"))
  val valueNothingTold: bool = rsNoStop and rsNoGaps and GapOnce and NoRepeat and LostKeyTold and NoNeedlessValue

  def valueHeard(s: str, at: int, open: bool): bool = rsHeardStart(s) == Set((Set(("log", 2)), at * 5000, open))





  action valueBefore(signed: bool, known: int): bool =
    rsListsPassed("valueCases").then(rsNextForBoth("B")).then(wk("r1")).then(logCut(2)).then(publish("B"))
      .then(if (signed) rsLookAgain("r1") else unchangedAll)
      .then(rsLogRecovers(3, known)).then(rsDrawLog(false)).then(rsDrawReadBack).then(r1Again)
      .then(valuePlaced("r1")).then(valueRound("r1"))
  val valueLossTold: bool = rsNoStop and rsNoGaps and LostAboveThrough and StoredReadLossTold and rs.cutTo == -1
    and log.id == 2 and bkt.pseq == 3

  val valueLossUnseen: bool =
    not(AtLeastOnce) and not(LostAboveThrough) and rsNoGaps and not(bkt.sign) and log.id == 2 and bkt.pseq == 3
  run valueBeforeToldOrder = valueBefore(false, 2).expect(valueLossTold and rs.logRecovery.through == 2)
  run valueBeforeZeroToldOrder = valueBefore(false, 0).expect(valueLossTold and rs.logRecovery.through == 0)
  run valueBeforeUnseenOrder = valueBefore(false, 2).expect(valueLossUnseen)
  run valueSignedGoesOnOrder = valueBefore(true, 2).expect(valueLossTold and OldSignEnds and ghost.signLog == 1)
  run valueSignedUnseenOrder = valueBefore(true, 2).expect(valueLossUnseen and ghost.signLog == 1)
  run valueSignedStaysOrder =
    valueBefore(true, 2).expect(bkt.sign and not(OldSignEnds) and ghost.signLog == 1 and log.id == 2)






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


  action valuePlaceOnly: bool =
    rsListsPassed("valueCases").then(rsNextForBoth("B")).then(wk("r1")).then(rsComesBack(3)).then(valueGoesOn)
      .then(takeBackup).then(rsNextForBoth("B")).then(rsBucketBack).then(valueLands)
  run valuePlaceOnlyNoGapOrder =
    valuePlaceOnly.expect(valueNothingTold and log.id == 2 and rs.logRecovery.through == 3 and bkt.pseq == 4)



  action valueEnded: bool =
    rsListsPassed("valueCases").then(rsNextForBoth("B")).then(wk("r1")).then(takeBackup)
      .then(rsComesBack(3)).then(valueGoesOn).then(rsNextForBoth("B")).then(rewrite("s1")).then(rewrite("s2"))
      .then(tick(MAXAGE)).then(ageLog).then(ageLog).then(ageLog).then(rsBucketBack).then(valueDraw)
  run valueEndedKeepsOrder =
    valueEnded.expect(NoNeedlessValue and log.id == 2 and rs.logRecovery.through == 0 and log.first == 4)
  run valueEndedDrawsOrder = valueEnded.expect(not(NoNeedlessValue) and log.id == 3 and log.first == 4)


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



  action valuePlacePastS2: bool =
    val place = nodes.get("r1").sc.get("s1") - 1
    all {
      bkt' = { ...bkt, pseq: place, entry: ent(place).uid, logAt: placeLogAt(place) },
      env' = env, log' = log, mbox' = mbox, nodes' = nodes, wire' = wire, ghost' = ghost, keepRest,
    }




  action valueOwed(refilled: bool): bool =
    rsListsPassed("valueCases").then(publish("B")).then(rsCopy("s1")).then(writeRow("r1", "s1"))
      .then(valuePlacePastS2).then(takeBackup).then(rsComesBack(3)).then(valueGoesOn).then(rsSignIn("s2"))
      .then(publish("B")).then(rsCopy("s1")).then(logCut(2)).then(if (refilled) publish("B") else unchangedAll)
      .then(rsBucketBack).then(valueDraw)
  val valueOwedTold: bool = LostKeyTold and StoredReadLossTold and log.id == 3 and rs.logRecovery.through == 0
  run valueOwedToldOrder = valueOwed(true).expect(valueOwedTold)
  run valueOwedEmptyToldOrder = valueOwed(false).expect(valueOwedTold)
  run valueOwedUnseenOrder = valueOwed(true).expect(not(LostKeyTold) and log.id == 2)
  run valueOwedEmptyUnseenOrder = valueOwed(false).expect(not(LostKeyTold) and log.id == 2)


  action valueNextOwner: bool =
    valueOwed(true).then(if (FAULT == "copy-value-wins") rsValueBack else unchangedAll)
  run valueKeyStaysOrder = valueNextOwner.expect(valueOwedTold and rs.logRecovery.before == 2)
  run valueCopyWinsOrder = valueNextOwner.expect(not(LostKeyTold) and log.id == 2)




  action valueAbovePlace(placed: bool): bool =
    rsListsPassed("valueCases").then(publish("B")).then(tick(1)).then(publish("B")).then(rsCopy("s1"))
      .then(if (placed) valuePlacePastS2 else unchangedAll).then(takeBackup).then(rsComesBack(4))
      .then(valueGoesOn).then(rsSignIn("s2")).then(tick(1)).then(logCut(2)).then(publish("B")).then(publish("B"))
      .then(rsCopy("s1")).then(rsBucketBack).then(valueDraw)



  run valueAbovePlaceCounterexample =
    valueAbovePlace(false).then(valueLands).expect(rsNoStop and rsNoGaps and LostKeyTold and not(StoredReadLossTold)
      and log.id == 2 and rs.logRecovery.through == 2 and bkt.pseq == 4 and valueHeard("s2", 1, false))

  run valueAtPlaceToldOrder =
    valueAbovePlace(true).then(rsSignIn("s1")).then(rsSignIn("s2")).expect(LostKeyTold and StoredReadLossTold
      and log.id == 3 and rs.logRecovery.through == 0 and SESSIONS.forall(s =>
        rs.records.get(s).gaps.exists(g => rsCauses(g).contains(("log", 3)) and g.openStart)))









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
  run valueRenewedClosedOrder = valueRenewed(true).expect(not(RSGapStart) and valueHeard("s1", 0, false))
  run valueKeptClosedOrder = valueRenewed(false).expect(RSGapStart and valueHeard("s1", 0, false))
  run valueKeptOpenOrder = valueRenewed(false).expect(not(RSGapStart) and valueHeard("s1", 0, true))
}






module wayALossNearValue {
  import wayA.* from "./way_a"
  import wayALossNear.*
  import wayALossNearNamed.*










  action startValueBefore: bool = startIn("valueCases", "valueBefore")
  action startValueSigned: bool = startIn("valueCases", "valueSigned")
  action startValueBucket: bool = startIn("valueCases", "valueBucket")
  action startValueTable: bool = startIn("valueCases", "valueTable")
  action startValueNoList: bool = startIn("listGone", "valueNoList")
  val valueBucketBack: bool = start == "valueBucket" or start == "valueTable"
  val valueScriptEnd: int = if (valueBucketBack) 35 else 16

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
    all { script == 16 or script == 26, rsLookAgain("r1") },
    all { script == 17, writeRow("r1", "s1") },
    all { script == 18, writeRow("r1", "s2") },
    all { script == 19 or script == 27, writePlace("r1") },
    all { script == 20, if (start == "valueTable") takeBackup else valueWaits },
    all { script == 21, logRestore(3) },
    all { script == 22, rsDrawLog(false) },
    all { script == 23, rsDrawReadBack },
    all { script == 24, reconnect("r1") },
    all { script == 25, readIds("r1") },
    all { script == 32, if (start == "valueTable") logCut(2) else valueWaits },
    all { script == 33, any { all { start == "valueTable", publish("B") }, valueWaits } },
    all { script == 34, rsBucketBack },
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
    start != "valueBucket", log.last > 2,
    nondet k = 2.to(log.last - 1).oneOf() logCut(k),
  }

  action valueKeys: bool = any {
    nondet answered = Set(false, true).oneOf() any { rsDrawLog(answered), rsKeyAnew(answered) },
    rsDrawReadBack, rsValueBack,
  }
  action valueRandom: bool = any {
    valueOwner, valueOwner, valueOwner, valueOwner, all { bkt.plog == log.id, workWide },
    all { bkt.owner != "", followTail(bkt.owner) },
    formerLearns, formerLands, comesBack, comesBack, takes, valueEntry, valueLoses, valueKeys, valueKeys, timePasses,
    nondet s = SESSIONS.oneOf() rsSignIn(s),
  }
  action stepValue: bool = all {
    if (script < 8) both else if (script >= valueScriptEnd) valueRandom
    else if (valueBucketBack) valueGoesBack
    else if (start == "valueNoList") valueListsGo else valueLossFirst,
    script' = script + 1, start' = start,
  }


  val NoGapWithoutLogLoss: bool = start != "valueBucket" or not(mbox.copies.exists(c => c.gapTo > 0))

  val NoListRecoveryTold: bool = start != "valueNoList" or SESSIONS.forall(s =>
    val a = rs.records.get(s)
    log.id == 1 or a.logId != log.id or a.gaps.exists(g => rsg.tells.get(g.gapId).causes.contains(("log", log.id))
      and (g.openStart or g.since <= env.stored.get(ent(3).uid) / SUB * 5000)))



  val valueSeen: bool = script > valueScriptEnd and rs.logRecovery.drawn and log.id > 1
    and (if (start == "valueNoList") SESSIONS.forall(s => rs.records.get(s).logId == log.id)
      else bkt.plog == log.id and (start == "valueTable" or bkt.pseq >= 3))
}
