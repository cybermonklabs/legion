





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


  action rsTakenAfterRestore: bool = reconnect("r2").then(readIds("r2")).then(r2Takes).then(rsNewOwnerRound)




  action rsRestoredLostList: bool =
    rsRestoredWhole.then(rsCopy("s2")).then(wk("r1")).then(rewrite("s1")).then(rsPass("s1")).then(rsPass("s2"))
      .then(logCut(3)).then(publish("B")).then(rsNextForBoth("B")).then(rsTakenAfterRestore)
  run rsRestoredLostListToldOrder =
    rsRestoredLostList.expect(rsNoStop and GapEntryCaused and GapOnce and NoRepeat and log.id == 2 and bkt.pseq == 5
      and SESSIONS.forall(s => rsOneGapAt(s, 4)))
  run rsRestoredLostListUnseenOrder =
    rsRestoredLostList.expect(not(AtLeastOnce) and not(bkt.sign) and log.id == 2 and bkt.pseq == 5)




  action rsRestoredHeld: bool = rsRestoredWhole.then(publish("B")).then(rsCopy("s1")).then(rsTakenAfterRestore)
  val rsNothingLost: bool = ghost.cutLogs == Set() and held("s1", ent(3).uid)
  run rsRestoredHeldNeedlessOrder =
    rsRestoredHeld.expect(rsNoStop and rsNothingLost and GapEntryCaused and GapOnce and rsOneGapAt("s1", 3)
      and rsGapsOf("s2") == Set() and log.id == 2 and bkt.pseq == 4)
  run rsRestoredHeldNoGapOrder =
    rsRestoredHeld.expect(rsNoStop and rsNothingLost and rsNoGaps and log.id == 2 and bkt.pseq == 4)
}
