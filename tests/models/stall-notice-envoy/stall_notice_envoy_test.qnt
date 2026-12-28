// -*- mode: Bluespec; -*-
module stall_notice_envoy_test {
  import stall_notice_envoy(
    PRS = Set("4206", "4230", "4209", "6058", "6204"),
    READS = Set(false, true),
    MAX_HEAD = 16,
    MAX_BASE = 40,
    MAX_LOST = 1,
    MAX_REPEAT = 1,
    MAX_CLOSE = 1,
    MAX_OFFLINE = 1,
    MAX_LEAVE = 1,
    MAX_SUBSCRIBE = 1,
    MAX_CRASH = 1,
  ).* from "./stall_notice_envoy"

  action start(opened: Set[str], conflicts: Set[str], reads: bool): bool =
    initWith(PRS.mapBy(i => opened.contains(i)), PRS.mapBy(i => conflicts.contains(i)), PRS.mapBy(i => opened.contains(i)), reads)

  action startUnsubscribed(opened: Set[str], conflicts: Set[str], reads: bool): bool =
    initWith(PRS.mapBy(i => opened.contains(i)), PRS.mapBy(i => conflicts.contains(i)), PRS.mapBy(i => false), reads)

  val safe = safety

  run readNow(i: str): bool = readStart(i).then(applyAnswer(i))

  run settle(i: str, reads: bool): bool = if (reads) compute(i).then(readNow(i)) else compute(i)

  run reread(i: str, reads: bool): bool = if (reads) readNow(i) else stutter

  run settleConflict(i: str, h: int, reads: bool): bool =
    if (reads) compute(i).then(readNow(i)).then(tick).then(tick).then(readNow(i)).then(publish(i)).then(deliverWith(i, h))
    else compute(i)

  run headPush(i: str, c: bool, reads: bool): bool =
    pushHeadWith(i, c, false).then(applyHeadEvent(i)).then(
      if (c) settleConflict(i, gh.get(i).head, reads) else settle(i, reads))

  run basePush(c: str -> bool): bool = pushBaseWith(PRS.mapBy(i => c.keys().contains(i) and c.get(i)), false).then(applyBaseEvent)

  /// The scan that follows a pull request's first webhook: only the scan grants its read.
  run scanned(i: str, reads: bool): bool = if (reads) scan(i) else stutter

  run opened(i: str, c: bool, reads: bool): bool =
    applyHeadEvent(i).then(scanned(i, reads)).then(if (c) settleConflict(i, 0, reads) else settle(i, reads))

  def toldOf(i: str): Set[int] = watch.told.get(i)
  def streamOf(i: str): Set[int] = stream.get(i).map(pair => pair._1)


  run toldOnceTest =
    start(Set("6204"), Set("6204"), true)
      .then(opened("6204", true, true))
      .expect(and { safe, toldOf("6204") == Set(0), streamOf("6204") == Set(0), toldOnce })

  run oneReadTellsNobodyTest =
    start(Set("6204"), Set("6204"), true)
      .then(applyHeadEvent("6204")).then(scan("6204")).then(compute("6204")).then(readNow("6204"))
      .then(tick)
      .then(basePush(Map("6204" -> true))).then(compute("6204")).then(readNow("6204"))
      .expect(and { safe, rec.get("6204").pending == -1, rec.get("6204").first.head == 0, watch.decided.get("6204") == Set() })

  run clearedBeforeConfirmationTest =
    start(Set("6204"), Set("6204"), true)
      .then(applyHeadEvent("6204")).then(scan("6204")).then(compute("6204")).then(readNow("6204"))
      .then(basePush(Map("6204" -> false))).then(compute("6204")).then(readNow("6204"))
      .then(basePush(Map("6204" -> true))).then(compute("6204")).then(readNow("6204"))
      .then(tick)
      .expect(and { safe, rec.get("6204").first == { head: 0, age: 1 }, watch.decided.get("6204") == Set() })

  run oneEventForThreeBasePushesTest =
    start(Set("6058"), Set("6058"), true)
      .then(opened("6058", true, true))
      .then(basePush(Map("6058" -> true))).then(compute("6058")).then(readNow("6058"))
      .then(basePush(Map("6058" -> true))).then(compute("6058")).then(readNow("6058"))
      .then(basePush(Map("6058" -> true))).then(compute("6058")).then(readNow("6058"))
      .expect(and { safe, toldOf("6058") == Set(0), streamOf("6058") == Set(0), rec.get("6058").pending == -1, oneEventAcrossBasePushes })

  run newHeadToldAgainTest =
    start(Set("6058"), Set("6058"), true)
      .then(opened("6058", true, true))
      .then(headPush("6058", true, true))
      .expect(and { safe, toldOf("6058") == Set(0, 1), toldTwoHeads })

  run toldAfterABasePushTest =
    start(Set("6058"), Set(), true)
      .then(opened("6058", false, true))
      .then(basePush(Map("6058" -> true)))
      .then(settleConflict("6058", 0, true))
      .expect(and { safe, toldOf("6058") == Set(0), toldAfterABasePush })

  run unknownThenConfirmedTest =
    start(Set("6204"), Set("6204"), true)
      .then(applyHeadEvent("6204")).expect(not(due(rec.get("6204"))))
      .then(scan("6204")).then(readNow("6204"))
      .expect(rec.get("6204").ladder and not(due(rec.get("6204"))))
      .then(tick).then(compute("6204")).then(readNow("6204"))
      .then(tick).then(tick).then(readNow("6204"))
      .expect(and { safe, unknownThenConfirmed, rec.get("6204").pending == 0 })

  run noSubscriberNoReadTest =
    startUnsubscribed(Set("4209"), Set("4209"), true)
      .then(applyHeadEvent("4209"))
      .then(basePush(Map("4209" -> true)))
      .expect(and { safe, rec.get("4209") == noRecord, not(due(rec.get("4209"))) })

  run foundByTheScanTest =
    startUnsubscribed(Set("6204"), Set("6204"), true)
      .then(applyHeadEvent("6204"))
      .then(subscribe("6204"))
      .then(scan("6204"))
      .then(settleConflict("6204", 0, true))
      .expect(and { safe, foundByScan, toldOf("6204") == Set(0) })

  run staleAnswerKeepsTheReadOwedTest =
    start(Set("4206"), Set(), true)
      .then(applyHeadEvent("4206")).then(scan("4206")).then(compute("4206"))
      .then(readStart("4206"))
      .then(pushBaseWith(PRS.mapBy(i => i == "4206"), false)).then(applyBaseEvent)
      .then(applyAnswer("4206"))
      .expect(and { safe, rec.get("4206").owed, staleAnswerKeptOwed })

  run republishDedupedTest =
    start(Set("6204"), Set("6204"), true)
      .then(applyHeadEvent("6204")).then(scan("6204")).then(compute("6204")).then(readNow("6204")).then(tick).then(tick).then(readNow("6204"))
      .then(crashOnPublish("6204")).then(deliverWith("6204", 0))
      .then(publish("6204"))
      .expect(and { safe, republishDeduped, toldOf("6204") == Set(0), inbox.get("6204") == Set(), rec.get("6204").pending == -1 })

  run offlineSessionToldOnReturnTest =
    start(Set("6204"), Set("6204"), true)
      .then(applyHeadEvent("6204")).then(scan("6204")).then(compute("6204")).then(readNow("6204")).then(tick).then(tick).then(readNow("6204"))
      .then(offline("6204"))
      .then(publish("6204"))
      .then(online("6204"))
      .then(deliverWith("6204", 0))
      .expect(and { safe, toldAfterOffline, toldOf("6204") == Set(0) })

  run lateSubscriberToldByACopyTest =
    start(Set("6204"), Set("6204"), true)
      .then(applyHeadEvent("6204")).then(scan("6204")).then(compute("6204")).then(readNow("6204")).then(tick).then(tick).then(readNow("6204"))
      .then(publish("6204")).then(deliverWith("6204", 0))
      .then(leave("6204"))
      .then(subscribe("6204"))
      .expect(toldOf("6204") == Set())
      .then(copyToLateSubscriber("6204"))
      .then(deliverWith("6204", 0))
      .then(basePush(Map("6204" -> true))).then(compute("6204")).then(readNow("6204"))
      .expect(and { safe, lateSubscriberTold, toldOf("6204") == Set(0), streamOf("6204") == Set(0), inbox.get("6204") == Set() })

  run eventWithNoSubscriberReachesTheNextTest =
    start(Set("6204"), Set("6204"), true)
      .then(applyHeadEvent("6204")).then(scan("6204")).then(compute("6204")).then(readNow("6204")).then(tick).then(tick).then(readNow("6204"))
      .then(leave("6204"))
      .then(publish("6204"))
      .then(subscribe("6204"))
      .then(copyToLateSubscriber("6204"))
      .then(deliverWith("6204", 0))
      .expect(and { safe, toldOf("6204") == Set(0), rec.get("6204").reached == Set(2) })

  run cleanHeadIsNotCopiedTest =
    start(Set("6204"), Set("6204"), true)
      .then(applyHeadEvent("6204")).then(scan("6204")).then(compute("6204")).then(readNow("6204")).then(tick).then(tick).then(readNow("6204"))
      .then(publish("6204"))
      .then(basePush(Map("6204" -> false))).then(compute("6204")).then(readNow("6204"))
      .then(leave("6204"))
      .then(subscribe("6204"))
      .expect(and { safe, rec.get("6204").standing == -1, rec.get("6204").reached == Set(1), inbox.get("6204") == Set() })

  run lostDeliveryLeavesTheHeadUnreadTest =
    start(Set("4230"), Set(), true)
      .then(opened("4230", false, true))
      .then(pushHeadWith("4230", true, true))
      .then(compute("4230"))
      .expect(and { safe, not(due(rec.get("4230"))), gh.get("4230").conflicts, toldOf("4230") == Set() })

  run closedPullRequestIsNotReadTest =
    start(Set("4209"), Set("4209"), true)
      .then(applyHeadEvent("4209")).then(scan("4209"))
      .then(close("4209"))
      .then(readNow("4209"))
      .then(basePush(Map()))
      .expect(and { safe, rec.get("4209").closed, not(due(rec.get("4209"))) })


  run case6204(reads: bool): bool =
    start(Set("6204"), Set("6204"), reads)
      .then(opened("6204", true, reads))
      .then(sameHeadEvent("6204")).then(applyHeadEvent("6204")).then(reread("6204", reads))
      .then(headPush("6204", false, reads))
      .then(headPush("6204", false, reads))

  run case6204BeforeTheChangeTest =
    case6204(false).expect(and { safe, toldOf("6204") == Set(), streamOf("6204") == Set() })
  run case6204WithTheChangeTest =
    case6204(true).expect(and { safe, toldOf("6204") == Set(0), streamOf("6204") == Set(0) })

  run case6058(reads: bool): bool =
    start(Set("6058"), Set(), reads)
      .then(opened("6058", false, reads))
      .then(headPush("6058", false, reads))
      .then(basePush(Map("6058" -> true))).then(settleConflict("6058", 1, reads))
      .then(basePush(Map("6058" -> true))).then(settle("6058", reads))
      .then(basePush(Map("6058" -> true))).then(settle("6058", reads))
      .then(headPush("6058", false, reads))
      .then(basePush(Map("6058" -> true))).then(settleConflict("6058", 2, reads))
      .then(basePush(Map("6058" -> true))).then(settle("6058", reads))
      .then(basePush(Map("6058" -> true))).then(settle("6058", reads))
      .then(headPush("6058", false, reads))

  run case6058BeforeTheChangeTest =
    case6058(false).expect(and { safe, toldOf("6058") == Set(), streamOf("6058") == Set() })
  run case6058WithTheChangeTest =
    case6058(true).expect(and { safe, toldOf("6058") == Set(1, 2), streamOf("6058") == Set(1, 2) })

  run case4206(reads: bool): bool =
    start(Set("4206"), Set(), reads)
      .then(opened("4206", false, reads))
      .then(headPush("4206", false, reads))
      .then(basePush(Map("4206" -> true))).then(settleConflict("4206", 1, reads))
      .then(basePush(Map("4206" -> true))).then(settle("4206", reads))
      .then(basePush(Map("4206" -> true))).then(settle("4206", reads))
      .then(headPush("4206", false, reads))
      .then(headPush("4206", false, reads))

  run case4206BeforeTheChangeTest =
    case4206(false).expect(and { safe, toldOf("4206") == Set(), streamOf("4206") == Set() })
  run case4206WithTheChangeTest =
    case4206(true).expect(and { safe, toldOf("4206") == Set(1), streamOf("4206") == Set(1) })

  run case4206Long(reads: bool): bool =
    start(Set("4206"), Set(), reads)
      .then(opened("4206", false, reads))
      .then(basePush(Map("4206" -> true))).then(settleConflict("4206", 0, reads))
      .then(basePush(Map("4206" -> true))).then(settle("4206", reads))
      .then(headPush("4206", true, reads))
      .then(basePush(Map("4206" -> true))).then(settle("4206", reads))
      .then(basePush(Map("4206" -> true))).then(settle("4206", reads))
      .then(headPush("4206", false, reads))

  run case4206LongBeforeTheChangeTest =
    case4206Long(false).expect(and { safe, toldOf("4206") == Set() })
  run case4206LongWithTheChangeTest =
    case4206Long(true).expect(and { safe, toldOf("4206") == Set(0, 1), streamOf("4206") == Set(0, 1) })

  run conflictingPush4230(reads: bool): bool =
    headPush("4230", true, reads).then(basePush(Map("4230" -> true))).then(settle("4230", reads))

  run case4230(reads: bool): bool =
    start(Set("4230"), Set(), reads)
      .then(opened("4230", false, reads))
      .then(basePush(Map("4230" -> true))).then(settleConflict("4230", 0, reads))
      .then(conflictingPush4230(reads)).then(conflictingPush4230(reads)).then(conflictingPush4230(reads))
      .then(conflictingPush4230(reads)).then(conflictingPush4230(reads)).then(conflictingPush4230(reads))
      .then(conflictingPush4230(reads)).then(conflictingPush4230(reads)).then(conflictingPush4230(reads))
      .then(conflictingPush4230(reads)).then(conflictingPush4230(reads)).then(conflictingPush4230(reads))
      .then(conflictingPush4230(reads))
      .then(headPush("4230", false, reads))

  run case4230BeforeTheChangeTest =
    case4230(false).expect(and { safe, toldOf("4230") == Set(), streamOf("4230") == Set(), env.spent.base == 14 })
  run case4230WithTheChangeTest =
    case4230(true).expect(and { safe, toldOf("4230") == 0.to(13), streamOf("4230") == 0.to(13), env.spent.base == 14 })

  run case4209(reads: bool): bool =
    start(Set("4209"), Set(), reads)
      .then(opened("4209", false, reads))
      .then(basePush(Map("4209" -> true))).then(settleConflict("4209", 0, reads))
      .then(headPush("4209", true, reads))
      .then(headPush("4209", false, reads))
      .then(basePush(Map("4209" -> true))).then(settleConflict("4209", 2, reads))
      .then(basePush(Map("4209" -> true))).then(settle("4209", reads))
      .then(headPush("4209", false, reads))
      .then(basePush(Map("4209" -> true))).then(settleConflict("4209", 3, reads))
      .then(basePush(Map("4209" -> true))).then(settle("4209", reads))
      .then(headPush("4209", false, reads))

  run case4209BeforeTheChangeTest =
    case4209(false).expect(and { safe, toldOf("4209") == Set(), streamOf("4209") == Set() })
  run case4209WithTheChangeTest =
    case4209(true).expect(and { safe, toldOf("4209") == Set(0, 1, 2, 3), streamOf("4209") == Set(0, 1, 2, 3) })

  run settleThree(reads: bool): bool = settle("4206", reads).then(settle("4230", reads)).then(settle("6058", reads))

  run case6082(reads: bool): bool =
    start(Set("4206", "4230", "6058"), Set(), reads)
      .then(opened("4206", false, reads)).then(opened("4230", false, reads)).then(opened("6058", false, reads))
      .then(basePush(Map("4206" -> true, "4230" -> true, "6058" -> true)))
      .then(if (reads) compute("4206").then(compute("4230")).then(compute("6058"))
              .then(readNow("4206")).then(readNow("4230")).then(readNow("6058"))
              .then(tick).then(tick)
              .then(readNow("4206")).then(readNow("4230")).then(readNow("6058"))
              .then(publish("4206")).then(publish("4230")).then(publish("6058"))
              .then(deliverWith("4206", 0)).then(deliverWith("4230", 0)).then(deliverWith("6058", 0))
            else compute("4206").then(compute("4230")).then(compute("6058")))
      .then(basePush(Map("4206" -> true, "4230" -> true, "6058" -> true))).then(settleThree(reads))
      .then(basePush(Map("4206" -> true, "4230" -> true, "6058" -> true))).then(settleThree(reads))
      .then(headPush("4230", false, reads))
      .then(basePush(Map("4206" -> true, "4230" -> false, "6058" -> true))).then(settleThree(reads))
      .then(headPush("4206", false, reads))
      .then(headPush("6058", false, reads))

  run case6082BeforeTheChangeTest =
    case6082(false).expect(and { safe, PRS.forall(i => toldOf(i) == Set() and streamOf(i) == Set()) })
  run case6082WithTheChangeTest =
    case6082(true).expect(and {
      safe,
      toldOf("4206") == Set(0), toldOf("4230") == Set(0), toldOf("6058") == Set(0),
      PRS.forall(i => streamOf(i) == toldOf(i)),
    })
}
