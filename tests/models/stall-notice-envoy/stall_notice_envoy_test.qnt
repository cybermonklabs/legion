// -*- mode: Bluespec; -*-
/// Runs of the model: each claim's case step by step, then the five pull requests of the Problem
/// that belong to sessions outside Legion (#4206, #4230, #4209, #6058, #6204), each replayed from
/// dispatch://INFRA-6565/artifact/real-conflict-cases-md once under Envoy before the change (READS
/// false: no event, the session is never told) and once with it (told once for each conflicting
/// head, never for a clean one). A replay keeps every head push and every push to the base that
/// changes whether the head conflicts; a long run of base pushes that changes nothing is condensed
/// to one or two, and each run says which it condensed.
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

  /// A behaviour whose open pull requests are opened, each with its subscribed session, and whose
  /// heads conflict as conflicts says.
  action start(opened: Set[str], conflicts: Set[str], reads: bool): bool =
    initWith(PRS.mapBy(i => opened.contains(i)), PRS.mapBy(i => conflicts.contains(i)), PRS.mapBy(i => opened.contains(i)), reads)

  /// The same, with no subscribed session yet.
  action startUnsubscribed(opened: Set[str], conflicts: Set[str], reads: bool): bool =
    initWith(PRS.mapBy(i => opened.contains(i)), PRS.mapBy(i => conflicts.contains(i)), PRS.mapBy(i => false), reads)

  val safe = safety

  /// One read of GitHub by Dispatch's reader, written to the record.
  run readNow(i: str): bool = readStart(i).then(applyAnswer(i))

  /// GitHub computes the head, and Envoy reads it once, if it reads at all.
  run settle(i: str, reads: bool): bool = if (reads) compute(i).then(readNow(i)) else compute(i)

  /// Envoy reads a head GitHub has already computed, if it reads at all.
  run reread(i: str, reads: bool): bool = if (reads) readNow(i) else stutter

  /// GitHub computes a conflicting head that Envoy has not told: the first read, the minute, the
  /// second read that confirms it, the publish, and the delivery to the session. Before the change
  /// GitHub computes, and nothing reads.
  run settleConflict(i: str, h: int, reads: bool): bool =
    if (reads) compute(i).then(readNow(i)).then(tick).then(tick).then(readNow(i)).then(publish(i)).then(deliverWith(i, h))
    else compute(i)

  /// A push to the head, delivered, and settled: c says whether the new head conflicts.
  run headPush(i: str, c: bool, reads: bool): bool =
    pushHeadWith(i, c, false).then(applyHeadEvent(i)).then(
      if (c) settleConflict(i, gh.get(i).head, reads) else settle(i, reads))

  /// A push to the base, delivered: c says which open heads conflict after it.
  run basePush(c: str -> bool): bool = pushBaseWith(PRS.mapBy(i => c.keys().contains(i) and c.get(i)), false).then(applyBaseEvent)

  /// The opened delivery of pull request i, settled: c says whether head 0 conflicts.
  run opened(i: str, c: bool, reads: bool): bool =
    applyHeadEvent(i).then(if (c) settleConflict(i, 0, reads) else settle(i, reads))

  def toldOf(i: str): Set[int] = watch.told.get(i)
  def streamOf(i: str): Set[int] = stream.get(i).map(pair => pair._1)

  // ---------------------------------------------------------------------------------------------
  // The claims.
  // ---------------------------------------------------------------------------------------------

  /// A head that conflicts from its first push is told once, after two reads a minute apart.
  run toldOnceTest =
    start(Set("6204"), Set("6204"), true)
      .then(opened("6204", true, true))
      .expect(and { safe, toldOf("6204") == Set(0), streamOf("6204") == Set(0), toldOnce })

  /// One CONFLICTING read, and a second read before the minute is up (a push to the base owed it),
  /// decide nothing.
  run oneReadTellsNobodyTest =
    start(Set("6204"), Set("6204"), true)
      .then(applyHeadEvent("6204")).then(compute("6204")).then(readNow("6204"))
      .then(tick)
      .then(basePush(Map("6204" -> true))).then(compute("6204")).then(readNow("6204"))
      .expect(and { safe, rec.get("6204").pending == -1, rec.get("6204").first.head == 0, watch.decided.get("6204") == Set() })

  /// A MERGEABLE read between two CONFLICTING reads ends the first read: the conflict needs two
  /// fresh reads a minute apart.
  run clearedBeforeConfirmationTest =
    start(Set("6204"), Set("6204"), true)
      .then(applyHeadEvent("6204")).then(compute("6204")).then(readNow("6204"))
      .then(basePush(Map("6204" -> false))).then(compute("6204")).then(readNow("6204"))
      .then(basePush(Map("6204" -> true))).then(compute("6204")).then(readNow("6204"))
      .then(tick)
      .expect(and { safe, rec.get("6204").first == { head: 0, age: 1 }, watch.decided.get("6204") == Set() })

  /// Three pushes to the base at a told head, each read CONFLICTING again: still one event.
  run oneEventForThreeBasePushesTest =
    start(Set("6058"), Set("6058"), true)
      .then(opened("6058", true, true))
      .then(basePush(Map("6058" -> true))).then(compute("6058")).then(readNow("6058"))
      .then(basePush(Map("6058" -> true))).then(compute("6058")).then(readNow("6058"))
      .then(basePush(Map("6058" -> true))).then(compute("6058")).then(readNow("6058"))
      .expect(and { safe, toldOf("6058") == Set(0), streamOf("6058") == Set(0), rec.get("6058").pending == -1, oneEventAcrossBasePushes })

  /// A new head that conflicts is told again.
  run newHeadToldAgainTest =
    start(Set("6058"), Set("6058"), true)
      .then(opened("6058", true, true))
      .then(headPush("6058", true, true))
      .expect(and { safe, toldOf("6058") == Set(0, 1), toldTwoHeads })

  /// A head read clean, made to conflict by a push to its base, is told (#6058's shape).
  run toldAfterABasePushTest =
    start(Set("6058"), Set(), true)
      .then(opened("6058", false, true))
      .then(basePush(Map("6058" -> true)))
      .then(settleConflict("6058", 0, true))
      .expect(and { safe, toldOf("6058") == Set(0), toldAfterABasePush })

  /// GitHub answers `unknown` first; the read waits 30 seconds and reads again.
  run unknownThenConfirmedTest =
    start(Set("6204"), Set("6204"), true)
      .then(applyHeadEvent("6204")).then(readNow("6204"))
      .expect(rec.get("6204").ladder and not(due(rec.get("6204"))))
      .then(tick).then(scan("6204")).then(compute("6204")).then(readNow("6204"))
      .then(tick).then(tick).then(readNow("6204"))
      .expect(and { safe, unknownThenConfirmed, rec.get("6204").pending == 0 })

  /// A pull request with no subscriber is never read: no record, nothing owed.
  run noSubscriberNoReadTest =
    startUnsubscribed(Set("4209"), Set("4209"), true)
      .then(applyHeadEvent("4209"))
      .then(basePush(Map("4209" -> true)))
      .expect(and { safe, rec.get("4209") == noRecord, not(due(rec.get("4209"))) })

  /// A session that subscribes after the opened delivery: the listener's scan finds it and owes
  /// the read, and the conflict is told.
  run foundByTheScanTest =
    startUnsubscribed(Set("6204"), Set("6204"), true)
      .then(applyHeadEvent("6204"))
      .then(subscribe("6204"))
      .then(scan("6204"))
      .then(settleConflict("6204", 0, true))
      .expect(and { safe, foundByScan, toldOf("6204") == Set(0) })

  /// A push to the base while a read is under way: the answer, read before the push, leaves the
  /// push's read owed.
  run staleAnswerKeepsTheReadOwedTest =
    start(Set("4206"), Set(), true)
      .then(applyHeadEvent("4206")).then(compute("4206"))
      .then(readStart("4206"))
      .then(pushBaseWith(PRS.mapBy(i => i == "4206"), false)).then(applyBaseEvent)
      .then(applyAnswer("4206"))
      .expect(and { safe, rec.get("4206").owed, staleAnswerKeptOwed })

  /// The listener crashes after it published and before it cleared the pending event; the publish
  /// after the restart is the same message, which the stream drops, so the session is told once.
  run republishDedupedTest =
    start(Set("6204"), Set("6204"), true)
      .then(applyHeadEvent("6204")).then(compute("6204")).then(readNow("6204")).then(tick).then(tick).then(readNow("6204"))
      .then(crashOnPublish("6204")).then(deliverWith("6204", 0))
      .then(publish("6204"))
      .expect(and { safe, republishDeduped, toldOf("6204") == Set(0), inbox.get("6204") == Set(), rec.get("6204").pending == -1 })

  /// A session that is offline when the event is published receives it when it connects again.
  run offlineSessionToldOnReturnTest =
    start(Set("6204"), Set("6204"), true)
      .then(applyHeadEvent("6204")).then(compute("6204")).then(readNow("6204")).then(tick).then(tick).then(readNow("6204"))
      .then(offline("6204"))
      .then(publish("6204"))
      .then(online("6204"))
      .then(deliverWith("6204", 0))
      .expect(and { safe, toldAfterOffline, toldOf("6204") == Set(0) })

  /// A late subscriber: head 0's event was published to an earlier session, which left; a session
  /// that subscribes after it gets a copy of head 0 on its own topic from the listener's scan, and
  /// a push to the base that reads head 0 conflicting again publishes nothing.
  run lateSubscriberToldByACopyTest =
    start(Set("6204"), Set("6204"), true)
      .then(applyHeadEvent("6204")).then(compute("6204")).then(readNow("6204")).then(tick).then(tick).then(readNow("6204"))
      .then(publish("6204")).then(deliverWith("6204", 0))
      .then(leave("6204"))
      .then(subscribe("6204"))
      .expect(toldOf("6204") == Set())
      .then(copyToLateSubscriber("6204"))
      .then(deliverWith("6204", 0))
      .then(basePush(Map("6204" -> true))).then(compute("6204")).then(readNow("6204"))
      .expect(and { safe, lateSubscriberTold, toldOf("6204") == Set(0), streamOf("6204") == Set(0), inbox.get("6204") == Set() })

  /// An event published while no session was subscribed reaches the first session that subscribes.
  run eventWithNoSubscriberReachesTheNextTest =
    start(Set("6204"), Set("6204"), true)
      .then(applyHeadEvent("6204")).then(compute("6204")).then(readNow("6204")).then(tick).then(tick).then(readNow("6204"))
      .then(leave("6204"))
      .then(publish("6204"))
      .then(subscribe("6204"))
      .then(copyToLateSubscriber("6204"))
      .then(deliverWith("6204", 0))
      .expect(and { safe, toldOf("6204") == Set(0), rec.get("6204").reached == Set(2) })

  /// A standing conflict that a read finds clean is copied to nobody.
  run cleanHeadIsNotCopiedTest =
    start(Set("6204"), Set("6204"), true)
      .then(applyHeadEvent("6204")).then(compute("6204")).then(readNow("6204")).then(tick).then(tick).then(readNow("6204"))
      .then(publish("6204"))
      .then(basePush(Map("6204" -> false))).then(compute("6204")).then(readNow("6204"))
      .then(leave("6204"))
      .then(subscribe("6204"))
      .expect(and { safe, rec.get("6204").standing == -1, rec.get("6204").reached == Set(1), inbox.get("6204") == Set() })

  /// The gap of a lost delivery: the synchronize delivery of a conflicting head is lost for good,
  /// and nothing owes a read of it until a later push.
  run lostDeliveryLeavesTheHeadUnreadTest =
    start(Set("4230"), Set(), true)
      .then(opened("4230", false, true))
      .then(pushHeadWith("4230", true, true))
      .then(compute("4230"))
      .expect(and { safe, not(due(rec.get("4230"))), gh.get("4230").conflicts, toldOf("4230") == Set() })

  /// A closed pull request: the read finds it closed, and nothing reads it again.
  run closedPullRequestIsNotReadTest =
    start(Set("4209"), Set("4209"), true)
      .then(applyHeadEvent("4209"))
      .then(close("4209"))
      .then(readNow("4209"))
      .then(basePush(Map()))
      .expect(and { safe, rec.get("4209").closed, not(due(rec.get("4209"))) })

  // ---------------------------------------------------------------------------------------------
  // The five pull requests of the Problem outside Legion, from
  // dispatch://INFRA-6565/artifact/real-conflict-cases-md. Head k is the k-th push the replay keeps.
  // ---------------------------------------------------------------------------------------------

  /// #6204: head 0 (012151780c, pushed 05:02:42Z, opened 05:03:05Z) conflicts from its first push,
  /// with no CI; ready for review at 05:35:02Z (a delivery of the same head); head 1 (dc0d6671f3,
  /// 05:43:18Z, a merge of main) is clean. Condensed: the four later clean heads (016f3ce04b,
  /// 5c486903d0, 1bf63b60c1, 4f0293d6ee) to one, head 2.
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

  /// #6058: head 0 (13d6de8d84, 15:18:45Z) clean; condensed: the twelve clean heads to 1a7cf058dc
  /// (01:09:11Z) to one, head 1; #6055 (01:32:52Z) makes head 1 conflict; condensed: its seven
  /// later main moves to two; head 2 (8f59019a90, 02:44:52Z, a merge of main) is clean, its CI
  /// green; #6082 (03:54:33Z) makes head 2 conflict with its 82 runs still green; condensed: its 14
  /// later main moves to two; head 3 (6147380a04, 07:13:09Z) is clean.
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

  /// #4206, the incident's window (2026-11-28 23:00Z to 2026-11-29 10:30Z): head 0 (16ba07808c,
  /// 23:28:58Z) and head 1 (d03c37e174, 01:06:29Z) are clean; #6082 (03:54:33Z) makes head 1
  /// conflict; condensed: its eleven later main moves to two; head 2 (dea6f03db1, 06:06:21Z, a
  /// merge of main) and head 3 (5756828ec7, 09:00:55Z) are clean.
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

  /// #4206's longest interval: #3659 (2026-11-20 20:38:08Z) makes head 0 conflict, for 171 hours
  /// and 941 main moves, condensed to three; one head push during it conflicts again (head 1; the
  /// table names its count, not its time); the force push to d1c877c5ae (2026-11-27 23:38:57Z) is
  /// clean (head 2). Two events, not 941.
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

  /// One head push while a conflict stands, then a condensed main move between it and the next:
  /// the 13 head pushes of #4230's 130-hour conflict each conflict again.
  run conflictingPush4230(reads: bool): bool =
    headPush("4230", true, reads).then(basePush(Map("4230" -> true))).then(settle("4230", reads))

  /// #4230: head 0, clean after the conflict that ended 2026-11-22 08:12:45Z; #4877
  /// (2026-11-22 13:28:10Z, .github/ci-filters.yaml) makes it conflict; 13 head pushes during the
  /// 130.5 hours each conflict (heads 1 to 13); the conflict ends at 2026-11-28 00:00:27Z with a
  /// clean head (14). Condensed: the 777 main moves to one after each conflicting head. Fourteen
  /// events, one for each conflicting head, not 777.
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

  /// #4209 on 2026-11-28, conflicting twice in one hour: head 0 clean; #5988 (18:40:53Z) makes it
  /// conflict; one head push during it conflicts again (head 1); a clean head (2) at 19:15:03Z;
  /// #5955 (19:49:47Z) makes head 2 conflict; condensed: its four main moves to one; a clean head
  /// (3) at 20:41:15Z; #6102 (20:51:41Z), 62 minutes after #5955, makes head 3 conflict; condensed:
  /// its two main moves to one; a clean head (4) at 21:28:21Z.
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

  /// #6082 (2026-11-29 03:54:33Z): one push to main makes #4206, #4230 and #6058 conflict at the
  /// same instant. Each head is read in the batch the push owes and told once. Condensed: the main
  /// moves after it to two while all three conflict and one while #4206 and #6058 still do; #4230
  /// gets a clean head at 05:31:17Z, #4206 at 06:06:21Z, #6058 at 07:13:09Z.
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
