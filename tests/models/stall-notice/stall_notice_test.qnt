// -*- mode: Bluespec; -*-
/// Runs of the model on one issue: each claim's case, step by step, with the messages the code of
/// cybermonklabs/legion#6233 queues. Each run names the Go test of that pull request that pins the
/// same case, where one does.
module stall_notice_test {
  import stall_notice(
    ISSUES = Set("A"),
    LINE = List("implementing", "testing", "reviewing", "accepting", "retro", "merging"),
    SCENARIOS = Set({ issues: Set("A"), line: List("implementing", "testing", "reviewing", "accepting", "retro", "merging"), held: Set(false), redeliver: false, maxInflight: 2, phases: Set("admitted", "implementing", "testing", "reviewing", "accepting", "retro", "merging"), rules: Set({ unread: false, strict: false, required: true }), conflicts: Set(true, false), limits: { head: 3, base: 0, lost: 0, restarts: 0, ruleFails: 0, back: 0, close: 0, crash: 0, holds: 0, adv: 0 } }),
    MAX_HEAD = 3,
    MAX_INFLIGHT = 2,
    MAIN_RULES = false,
    ALL_ROWS = true,
  ).* from "./stall_notice"
  import stall_notice_fixtures as F from "./stall_notice_fixtures"

  pure val required: Rules = { unread: false, strict: false, required: true }
  pure val loose: Rules = { unread: false, strict: false, required: false }
  pure val strict: Rules = { unread: false, strict: true, required: false }

  action start(p: str, conflicts: bool, r: Rules): bool =
    initWith(Map("A" -> p), Map("A" -> conflicts), r)

  /// The rows of a kind the outbox holds, as (role, head): no run below delivers a row it reads here.
  def rows(kind: str): Set[(str, int)] = outbox.filter(m => m.kind == kind).map(m => (m.role, m.head))
  val safe = safety

  run deepRetainsEveryDeclaredBaseCaseTest =
    start(TESTING, true, required)
      .expect(and {
        F::baseScenarios.forall(s => F::deepScenarios.contains(s)),
        F::ciLiveScenarios.forall(s => F::deepLiveScenarios.contains(s)),
      })

  /// The opened event, and GitHub's first answer for head 0, applied.
  run opened(p: str, r: Rules): bool =
    start(p, true, r)
      .then(applyHeadEvent("A"))
      .then(compute("A"))
      .then(readWith("A", false))
      .then(applyRead("A", 0))

  /// A first CONFLICTING read, the one-minute wait, and the second read that confirms it.
  run confirmedIn(p: str, r: Rules): bool =
    opened(p, r)
      .then(tick)
      .then(tick)
      .then(confirmRowWith("A", false, false))
      .then(applyRead("A", 0))

  /// TestConflictDoesNotInterruptActiveRound/testing/required_check_missing and
  /// TestConfirmedConflictTellsTheCurrentRoleOncePerHead: the tester is told once, and asked nothing.
  run testerToldNotAskedTest =
    confirmedIn("testing", required)
      .expect(and { safe, rows(NOTICE) == Set((TESTER, 0)), rows(ASK) == Set(), rows(HOLD) == Set() })

  /// The same, on a strict base: no ask and no hold either.
  run testerToldOnStrictBaseTest =
    confirmedIn("testing", strict)
      .expect(and { safe, rows(NOTICE) == Set((TESTER, 0)), rows(ASK) == Set(), rows(HOLD) == Set() })

  /// One read answers CONFLICTING, and a second read made before the minute is up, here after a
  /// push to the base, confirms nothing and tells nobody (TestAConflictIsActedOnOnlyAfterASecondRead).
  run oneReadTellsNobodyTest =
    opened("testing", required)
      .then(tick)
      .then(pushBaseWith(Map("A" -> true), false))
      .then(applyBaseEvent)
      .then(compute("A"))
      .then(readWith("A", false))
      .then(applyRead("A", 0))
      .expect(and { safe, rows(NOTICE) == Set(), rec.get("A").conflicting == -1, rec.get("A").first.head == 0 })

  /// In implementing a required check that is not green asks the implementer, which covers the
  /// conflict: no notice (TestConfirmedConflictTellsTheCurrentRoleOncePerHead, "a merge request
  /// already covers the conflict").
  run implementerAskedNotToldTest =
    confirmedIn("implementing", required)
      .expect(and { safe, rows(ASK) == Set((IMPLEMENTER, 0)), rows(NOTICE) == Set() })

  /// In implementing with no required check and no strict rule nothing needs a merge yet: the
  /// implementer is told (on main at 824cea7ea76f nobody was).
  run implementerToldOnLooseBaseTest =
    confirmedIn("implementing", loose)
      .expect(and { safe, rows(NOTICE) == Set((IMPLEMENTER, 0)), rows(ASK) == Set() })

  /// Accepting is the architect's: it is told.
  run architectToldInAcceptingTest =
    confirmedIn("accepting", required)
      .expect(and { safe, rows(NOTICE) == Set((ARCHITECT, 0)) })

  /// Three pushes to the base at the same head, each read conflicting again: still one notice.
  run oneNoticeForThreeBasePushesTest =
    confirmedIn("testing", required)
      .then(deliver(testerNotice))
      .then(pushBaseWith(Map("A" -> true), false)).then(applyBaseEvent).then(compute("A")).then(readWith("A", false)).then(applyRead("A", 0))
      .then(pushBaseWith(Map("A" -> true), false)).then(applyBaseEvent).then(compute("A")).then(readWith("A", false)).then(applyRead("A", 0))
      .then(pushBaseWith(Map("A" -> true), false)).then(applyBaseEvent).then(compute("A")).then(readWith("A", false)).then(applyRead("A", 0))
      .expect(and { safe, rows(NOTICE) == Set(), watch.deliveries.get("A") == 1, oneNoticeAcrossBasePushes })

  /// A new head that conflicts is told again.
  run newHeadToldAgainTest =
    confirmedIn("testing", required)
      .then(deliver(testerNotice))
      .then(pushHeadWith("A", true, false))
      .then(applyHeadEvent("A"))
      .then(compute("A"))
      .then(readWith("A", false))
      .then(applyRead("A", 0))
      .then(tick)
      .then(tick)
      .then(confirmRowWith("A", false, false))
      .then(applyRead("A", 0))
      .then(deliver({ ...testerNotice, head: 1 }))
      .expect(and { safe, rows(NOTICE) == Set(), watch.delivered == Set(("A", 0, TESTER, TESTING), ("A", 1, TESTER, TESTING)), toldTwoHeads })

  /// A conflict that a MERGEABLE read clears and that returns on the same head is confirmed again,
  /// and tells nobody again.
  run clearedConflictReturnsUntoldTest =
    confirmedIn("testing", required)
      .then(deliver(testerNotice))
      .then(pushBaseWith(Map("A" -> false), false)).then(applyBaseEvent).then(compute("A")).then(readWith("A", false)).then(applyRead("A", 0))
      .then(pushBaseWith(Map("A" -> true), false)).then(applyBaseEvent).then(compute("A")).then(readWith("A", false)).then(applyRead("A", 0))
      .then(tick)
      .then(tick)
      .then(confirmRowWith("A", false, false))
      .then(applyRead("A", 0))
      .expect(and { safe, clearedAndReturned, watch.noticed.get("A") == Set(0) })

  /// A restart between the two reads loses the reads held in memory; the read at start confirms.
  run confirmationAcrossARestartTest =
    opened("testing", required)
      .then(restart)
      .then(tick)
      .then(tick)
      .then(readWith("A", false))
      .then(applyRead("A", 0))
      .expect(and { safe, confirmedAcrossRestart, rows(NOTICE) == Set((TESTER, 0)) })

  /// GitHub answers `unknown` first; the ladder reads again until it answers.
  run unknownThenAnsweredTest =
    start("testing", true, required)
      .then(applyHeadEvent("A"))
      .then(readWith("A", false))
      .then(applyRead("A", 0))
      .then(compute("A"))
      .then(readWith("A", false))
      .then(applyRead("A", 0))
      .then(tick)
      .then(tick)
      .then(confirmRowWith("A", false, false))
      .then(applyRead("A", 0))
      .expect(and { safe, unknownThenConfirmed })

  /// A MERGEABLE answer read before a conflicting one and applied after it is dropped.
  run lateMergeableReadDroppedTest =
    start("testing", false, required)
      .then(applyHeadEvent("A"))
      .then(compute("A"))
      .then(readWith("A", false))
      .then(pushBaseWith(Map("A" -> true), false))
      .then(compute("A"))
      .then(applyBaseEvent)
      .then(readWith("A", false))
      .then(applyRead("A", 1))
      .expect(and { safe, lateReadDropped, rec.get("A").first.head == 0, mem.get("A").inflight == List() })

  /// classify.technicalReviewNeedsMerge asks only once GitHub concludes that the required run is
  /// absent (TestReviewFinishesBeforeAConflictBlocksApproval).
  run askAfterTheTechnicalReviewTest =
    start("reviewing", true, required)
      .then(applyHeadEvent("A"))
      .then(review("A"))
      .then(compute("A"))
      .then(runCIWith("A", CI_MISSING))
      .then(readWith("A", false))
      .then(applyRead("A", 0))
      .then(tick)
      .then(tick)
      .then(confirmRowWith("A", false, false))
      .then(applyRead("A", 0))
      .expect(and { safe, askAfterReview, rows(ASK) == Set((IMPLEMENTER, 0)), rows(HOLD) == Set((REVIEWER, 0)) })

  /// The implementer's ask is withdrawn on the move into testing, and the tester is told
  /// (TestTestingWithdrawsTheImplementersMergeRequest).
  run askWithdrawnOnTestingTest =
    confirmedIn("implementing", required)
      .then(advance("A"))
      .expect(and { safe, askWithdrawnOnEntry, rows(WITHDRAWN) == Set((IMPLEMENTER, 0)), rows(NOTICE) == Set((TESTER, 0)) })

  /// A confirmed conflict carried into merging asks the merger (TestMainConflictsDoNotInterruptTesting).
  run mergerAskedOnItsEntryTest =
    confirmedIn("retro", required)
      .then(advance("A"))
      .expect(and { safe, rows(ASK) == Set((MERGER, 0)), rows(NOTICE) == Set((IMPLEMENTER, 0)) })
      .then(launchWith("A", MERGER))
      .then(deliver({ issue: "A", kind: ASK, role: MERGER, head: 0, phase: MERGING }))
      .expect(and { safe, mergerAskedOnEntry })

  /// workflow.mergeForwardLanded: a forward merge after approval tells the merger,
  /// but asks the reviewer for no new review of the landed head.
  run aForwardMergeAfterApprovalAsksNoNewReviewTest =
    confirmedIn(MERGING, required)
      .then(pushHeadWith("A", false, false)).then(applyHeadEvent("A"))
      .expect(and { safe, rec.get("A").ask.landed, rows(LANDED) == Set((MERGER, 0)), rows(REVIEW_ASK) == Set() })

  pure val testerNotice: Row = { issue: "A", kind: NOTICE, role: TESTER, head: 0, phase: TESTING }

  /// A notice to an owner with no live session waits for its launch and reaches it
  /// (TestConflictNoticeWaitsForThePhaseOwner): the row cannot run before the launch.
  run noticeWaitsForTheSessionTest =
    start("testing", true, required)
      .then(crashWith("A", TESTER))
      .then(applyHeadEvent("A")).then(compute("A")).then(readWith("A", false)).then(applyRead("A", 0))
      .then(tick).then(tick).then(confirmRowWith("A", false, false)).then(applyRead("A", 0))
      .then(launchWith("A", TESTER))
      .then(deliver(testerNotice))
      .expect(and { safe, watch.told.get("A") == Set(0), toldInTesting })

  /// A later launch of the owner is told again while the conflict stands at that head.
  run noticeAgainAtALaterLaunchTest =
    confirmedIn("testing", required)
      .then(deliver(testerNotice))
      .then(crashWith("A", TESTER))
      .then(launchWith("A", TESTER))
      .expect(and { safe, outbox.contains(testerNotice), watch.told.get("A") == Set(0) })
      .then(readyAgain("A", TESTER)).then(deliver(testerNotice))
      .then(readyAgain("A", TESTER))
      .expect(and { safe, rows(NOTICE) == Set(), rec.get("A").notice.sentLaunch == 2, watch.deliveries.get("A") == 2 })

  /// A notice whose phase ends before it reaches the owner ends undelivered, and the move gives
  /// the notice of that head to the next phase's owner (carryConflictNotice,
  /// TestUndeliveredConflictNoticeFollowsThePhase).
  run noticeFollowsThePhaseTest =
    confirmedIn("testing", required)
      .then(advance("A"))
      .then(deliver(testerNotice))
      .expect(and { safe, noticeDropped, watch.told.get("A") == Set(), rows(NOTICE) == Set((REVIEWER, 0)) })

  /// A notice that reached one owner reaches no other: the tester's notice waits with no session,
  /// a fail carries it to the implementer, who is told, and the tester's old row, which applies
  /// again when testing comes back, ends undelivered (conflictNoticeMayDeliver).
  run aNoticeReachesOneOwnerTest =
    start("testing", true, required)
      .then(crashWith("A", TESTER))
      .then(applyHeadEvent("A")).then(compute("A")).then(readWith("A", false)).then(applyRead("A", 0))
      .then(tick).then(tick).then(confirmRowWith("A", false, false)).then(applyRead("A", 0))
      .then(launchWith("A", TESTER))
      .then(moveBack("A"))
      .then(launchWith("A", IMPLEMENTER))
      .then(deliver({ issue: "A", kind: NOTICE, role: IMPLEMENTER, head: 0, phase: IMPLEMENTING }))
      .then(advance("A"))
      .then(launchWith("A", TESTER))
      .then(deliver(testerNotice))
      .expect(and { safe, noticeDropped, watch.told.get("A") == Set(0), rec.get("A").notice == { head: 0, role: IMPLEMENTER, phase: IMPLEMENTING, delivered: true, sentLaunch: 1 } })

  /// A request for changes drops the merge ask of a confirmed conflict, and the move tells the
  /// implementer with no read in between (TestDroppingAMergeRequestTellsTheImplementerOfTheConflict;
  /// the third finding on cybermonklabs/legion#6233).
  run aDroppedAskTellsTheImplementerTest =
    start("reviewing", true, required)
      .then(applyHeadEvent("A"))
      .then(review("A"))
      .then(compute("A")).then(runCIWith("A", CI_MISSING)).then(readWith("A", false)).then(applyRead("A", 0))
      .then(tick).then(tick).then(confirmRowWith("A", false, false)).then(applyRead("A", 0))
      .then(moveBack("A"))
      .expect(and {
        safe,
        rec.get("A").ask == noAsk,
        rows(NOTICE) == Set((IMPLEMENTER, 0)),
        rec.get("A").notice == { head: 0, role: IMPLEMENTER, phase: IMPLEMENTING, delivered: false, sentLaunch: 0 },
      })

  /// An outbox row is not a receipt: these delivery witnesses stay false while it waits.
  run queuedIsNotDeliveredTest =
    confirmedIn("testing", required)
      .then(pushBaseWith(Map("A" -> true), false)).then(applyBaseEvent).then(compute("A")).then(readWith("A", false)).then(applyRead("A", 0))
      .then(pushBaseWith(Map("A" -> true), false)).then(applyBaseEvent).then(compute("A")).then(readWith("A", false)).then(applyRead("A", 0))
      .expect(and { rows(NOTICE) == Set((TESTER, 0)), not(oneNoticeAcrossBasePushes), not(toldTwoHeads), not(toldInTesting) })

  /// An unknown answer after confirmation is not the unknown-before-confirmation witness.
  run unknownAfterConfirmationIsNotTheWitnessTest =
    confirmedIn("testing", required)
      .then(pushBaseWith(Map("A" -> true), false)).then(applyBaseEvent)
      .then(readWith("A", false)).then(applyRead("A", 0))
      .expect(and { safe, watch.unknown.get("A") == Set(0), not(unknownThenConfirmed) })

  /// Repeated readiness of one launch is a no-op before and after its notice is delivered.
  run repeatedReadyDoesNotTellOneLaunchTwiceTest =
    confirmedIn("testing", required)
      .then(readyAgain("A", TESTER)).then(deliver(testerNotice))
      .then(readyAgain("A", TESTER)).then(readyAgain("A", TESTER))
      .expect(and { safe, rows(NOTICE) == Set(), rec.get("A").notice.sentLaunch == 1, watch.deliveries.get("A") == 1 })

  /// Copies of a synchronize may arrive behind the newer head. The lifecycle clock/head fence
  /// keeps the record at head 1, but even a repeated synchronize still owes the code's read.
  run duplicateAndReorderedSynchronizeTest =
    initScenario(Map("A" -> TESTING), Map("A" -> true), required, freeLimits(3), LINE, Map("A" -> false), true, 2, true)
      .then(pushHeadWith("A", true, false))
      .then(applyHeadEventAt("A", 3)).then(applyHeadEventAt("A", 0))
      .then(applyHeadEventAt("A", 1)).then(applyHeadEventAt("A", 0))
      .expect(and { safe, rec.get("A").head == 1, net.heads.get("A") == List(), mem.get("A").owed == Set(LADDER) })

  /// BaseMoved fences equal deliveries, not older commits. An old base push after a newer one
  /// really does owe a read in the code; it still cannot create a second notice for this head.
  run duplicateAndReorderedBasePushTest =
    initScenario(Map("A" -> TESTING), Map("A" -> true), required, freeLimits(3), LINE, Map("A" -> false), true, 2, true)
      .then(applyHeadEvent("A")).then(applyHeadEvent("A")).then(compute("A"))
      .then(readWith("A", false)).then(applyRead("A", 0))
      .then(tick).then(tick).then(confirmRowWith("A", false, false)).then(applyRead("A", 0))
      .then(deliver(testerNotice))
      .then(pushBaseWith(Map("A" -> true), false)).then(pushBaseWith(Map("A" -> true), false))
      .then(applyBaseEventAt(3)).then(compute("A")).then(readWith("A", false)).then(applyRead("A", 0))
      .then(applyBaseEventAt(2))
      .expect(and { rec.get("A").baseMoved == 2, mem.get("A").owed == Set() })
      .then(applyBaseEventAt(0)).then(readWith("A", false)).then(applyRead("A", 0))
      .expect(and { safe, rec.get("A").baseMoved == 1, watch.deliveries.get("A") == 1, rows(NOTICE) == Set(), oneNoticeAcrossBasePushes })

  /// A held tester still stands in testing, and is the notice's owner (record.StandsAt).
  run heldOwnerIsTheStandingPhaseTest =
    start(TESTING, true, required).then(holdWith("A", true))
      .then(applyHeadEvent("A")).then(compute("A")).then(readWith("A", false)).then(applyRead("A", 0))
      .then(tick).then(tick).then(confirmRowWith("A", false, false)).then(applyRead("A", 0))
      .then(deliver(testerNotice))
      .expect(and { safe, rec.get("A").held, toldInTesting, rows(ASK) == Set() })

  run noticeInAwaitingChildrenTest =
    confirmedIn(AWAITING_CHILDREN, required)
      .then(deliver({ ...testerNotice, role: ARCHITECT, phase: AWAITING_CHILDREN }))
      .expect(and { safe, toldInAwaitingChildren })

  run plannerBeforeImplementerTest =
    initScenario(Map("A" -> PLANNING), Map("A" -> true), required, freeLimits(3), List(PLANNING, IMPLEMENTING, TESTING, REVIEWING, ACCEPTING, RETRO, MERGING), Map("A" -> false), false, 2, true)
      .then(applyHeadEvent("A")).then(compute("A")).then(readWith("A", false)).then(applyRead("A", 0))
      .then(tick).then(tick).then(confirmRowWith("A", false, false)).then(applyRead("A", 0))
      .then(deliver({ ...testerNotice, role: PLANNER, phase: PLANNING }))
      .expect(and { safe, toldInPlanning, rows(ASK) == Set() })

  run plannerAfterImplementerTest =
    initScenario(Map("A" -> PLANNING), Map("A" -> true), required, freeLimits(3), List(IMPLEMENTING, TESTING, REVIEWING, ACCEPTING, PLANNING, RETRO, MERGING), Map("A" -> false), false, 2, true)
      .then(applyHeadEvent("A")).then(compute("A")).then(readWith("A", false)).then(applyRead("A", 0))
      .then(tick).then(tick).then(confirmRowWith("A", false, false)).then(applyRead("A", 0))
      .expect(and { safe, rows(ASK) == Set((IMPLEMENTER, 0)), rows(HOLD) == Set((PLANNER, 0)), rows(NOTICE) == Set() })

  /// Before a later planner, the architect's conflict-bearing checks-red notice is its receipt.
  run checksRedTellsNonfinalAcceptanceArchitectTest =
    initScenario(Map("A" -> ACCEPTING), Map("A" -> true), required, freeLimits(3), List(IMPLEMENTING, TESTING, REVIEWING, ACCEPTING, PLANNING, RETRO, MERGING), Map("A" -> false), false, 2, true)
      .then(applyHeadEvent("A")).then(compute("A")).then(readWith("A", false)).then(applyRead("A", 0))
      .then(tick).then(tick).then(confirmRowWith("A", false, false)).then(applyRead("A", 0))
      .expect(and { safe, rows(NOTICE) == Set(), rows(HOLD) == Set(), rows(CONFLICT_NOTICE) == Set((ARCHITECT, 0)), not(ownerTold("A", 0)) })
      .then(deliver({ issue: "A", kind: CONFLICT_NOTICE, role: ARCHITECT, head: 0, phase: ACCEPTING }))
      .expect(and { safe, ownerTold("A", 0) })

  /// A second read in the same phase, with no push or move, must not queue another notice.
  /// The missing-mark control removes only tellConfirmedConflict's mark guard and breaks this.
  run repeatedReadInOnePhaseQueuesNoSecondNoticeTest =
    confirmedIn(TESTING, required).then(deliver(testerNotice))
      .then(restart).then(readWith("A", false)).then(applyRead("A", 0))
      .expect(and { safe, rows(NOTICE) == Set(), watch.deliveries.get("A") == 1 })

  /// ClaimReady repeats the merge-forward hold even when no new notice is owed.
  run repeatedReadyReplaysTheReviewHoldTest =
    start(REVIEWING, true, required).then(applyHeadEvent("A")).then(review("A"))
      .then(compute("A")).then(runCIWith("A", CI_MISSING)).then(readWith("A", false)).then(applyRead("A", 0))
      .then(tick).then(tick).then(confirmRowWith("A", false, false)).then(applyRead("A", 0))
      .then(deliver({ issue: "A", kind: HOLD, role: REVIEWER, head: 0, phase: REVIEWING }))
      .then(readyAgain("A", REVIEWER))
      .expect(and { safe, rows(HOLD) == Set((REVIEWER, 0)), rec.get("A").launches.get(REVIEWER) == 1 })

  /// askAgain has its own SentLaunch credit: a ready of the same merger launch repeats no ask,
  /// while a later launch is asked once. The worker's hold replay is independent of this credit.
  run repeatedReadyDoesNotAskOneMergerLaunchTwiceTest =
    confirmedIn(MERGING, required)
      .then(deliver({ issue: "A", kind: ASK, role: MERGER, head: 0, phase: MERGING }))
      .then(readyAgain("A", MERGER))
      .expect(and { safe, rows(ASK) == Set(), rec.get("A").launches.get(MERGER) == 1 })
      .then(crashWith("A", MERGER)).then(launchWith("A", MERGER))
      .then(readyAgain("A", MERGER))
      .expect(rows(ASK) == Set((MERGER, 0)))
      .then(deliver({ issue: "A", kind: ASK, role: MERGER, head: 0, phase: MERGING }))
      .then(readyAgain("A", MERGER))
      .expect(and { safe, rows(ASK) == Set(), rec.get("A").launches.get(MERGER) == 2 })

  run aWorkerCanFinishBeforeThePullRequestIsRecordedTest =
    start(TESTING, true, required).then(advance("A"))
      .expect(and { safe, rec.get("A").phase == REVIEWING, rec.get("A").head == -1,
        rec.get("A").first == noFirst, rec.get("A").conflicting == -1,
        rec.get("A").ask == noAsk, rec.get("A").notice == noNotice, outbox == Set() })

  run aTesterCanFailBeforeThePullRequestIsRecordedTest =
    start(TESTING, true, required).then(moveBack("A"))
      .expect(and { safe, rec.get("A").phase == IMPLEMENTING, rec.get("A").head == -1,
        rec.get("A").first == noFirst, rec.get("A").conflicting == -1,
        rec.get("A").ask == noAsk, rec.get("A").notice == noNotice, outbox == Set() })

  run aMergedHeldIssueLeavesNoHoldTest =
    start(MERGING, false, required).then(holdWith("A", true))
      .then(applyHeadEvent("A")).then(compute("A"))
      .then(runCIWith("A", CI_RUNNING)).then(runCIWith("A", CI_GREEN)).then(merge("A"))
      .expect(and { safe, rec.get("A").phase == DONE, not(rec.get("A").held), rec.get("A").prState == MERGED })

  run anOwnerCanSignOffBeforeThePullRequestIsRecordedTest =
    start(ACCEPTING, true, required).then(advance("A"))
      .expect(and { safe, rec.get("A").phase == RETRO, rec.get("A").head == -1,
        rec.get("A").ask == noAsk, rec.get("A").notice == noNotice, outbox == Set() })

  run anUnknownReadRetiresMergeableApprovalEvidenceTest =
    start(REVIEWING, false, required).then(applyHeadEvent("A")).then(compute("A"))
      .then(readWith("A", false)).then(applyRead("A", 0)).then(review("A"))
      .then(pushBaseWith(Map("A" -> true), false)).then(applyBaseEvent)
      .then(readWith("A", false)).then(applyRead("A", 0))
      .expect(and { safe, rec.get("A").mergeableAt == -1, rec.get("A").reviewed == 0, rec.get("A").phase == REVIEWING })

  run aConflictingReadRetiresMergeableApprovalEvidenceTest =
    start(REVIEWING, false, required).then(applyHeadEvent("A")).then(compute("A"))
      .then(readWith("A", false)).then(applyRead("A", 0)).then(review("A"))
      .then(pushBaseWith(Map("A" -> true), false)).then(applyBaseEvent).then(compute("A"))
      .then(readWith("A", false)).then(applyRead("A", 0))
      .expect(and { safe, rec.get("A").mergeableAt == -1, rec.get("A").reviewed == 0, rec.get("A").phase == REVIEWING })

  /// Unknown checks postpone the merge decision, not the confirmed-head notice (R3).
  run technicalReviewUnknownChecksStillTellsReviewerTest =
    start(REVIEWING, true, required).then(applyHeadEvent("A")).then(review("A"))
      .then(compute("A")).then(readWith("A", false)).then(applyRead("A", 0))
      .then(tick).then(tick).then(confirmRowWith("A", false, false)).then(applyRead("A", 0))
      .expect(and { safe, rec.get("A").ci == CI_NONE, rows(ASK) == Set(), rows(HOLD) == Set(), rows(NOTICE) == Set((REVIEWER, 0)) })
      .then(deliver({ ...testerNotice, role: REVIEWER, phase: REVIEWING }))
      .expect(and { safe, toldInReviewing })

  /// A failed result is present at the head: technicalReviewNeedsMerge does not call it missing.
  run technicalReviewConcludedRedCheckDoesNotAskTest =
    start(REVIEWING, false, required).then(applyHeadEvent("A")).then(compute("A"))
      .then(runCIWith("A", CI_RUNNING)).then(runCIWith("A", CI_RED))
      .then(pushBaseWith(Map("A" -> true), false)).then(applyBaseEvent).then(compute("A")).then(review("A"))
      .then(readWith("A", false)).then(applyRead("A", 0))
      .then(tick).then(tick).then(confirmRowWith("A", false, false)).then(applyRead("A", 0))
      .expect(and { safe, rows(ASK) == Set(), rows(HOLD) == Set(), rows(NOTICE) == Set((REVIEWER, 0)) })

  /// workflow.mergeability retires the undelivered state, not a receipt that already reached a role.
  run mergeableRetiresAnUndeliveredNoticeTest =
    confirmedIn(TESTING, required)
      .then(pushBaseWith(Map("A" -> false), false)).then(applyBaseEvent).then(compute("A"))
      .then(readWith("A", false)).then(applyRead("A", 0))
      .expect(and { safe, rec.get("A").notice == noNotice, watch.delivered == Set() })
  /// finishDeferredReview waits for the first decisive read, then tells the architect once.
  run aDecisiveReadFinishesTheDeferredReviewTest =
    confirmedIn(REVIEWING, loose).then(review("A"))
      .expect(rows("review-stuck") == Set())
      .then(runCIWith("A", CI_MISSING)).then(readWith("A", false)).then(applyRead("A", 0))
      .expect(and { safe, rows(ASK) == Set(), rows("review-stuck") == Set((ARCHITECT, 0)) })

  run deferredReviewSurvivesRestartAndUnknownUntilItsDeadlineTest =
    confirmedIn(REVIEWING, loose).then(review("A"))
      .then(restart).then(pushBaseWith(Map("A" -> true), false)).then(applyBaseEvent)
      .then(readWith("A", false)).then(applyRead("A", 0))
      .expect(and { safe, rec.get("A").deferred == 0, rows(REVIEW_STUCK) == Set() })
      .then(expireReviews)
      .expect(and { safe, rec.get("A").deferred == -1, rows(REVIEW_STUCK) == Set((ARCHITECT, 0)) })

  run anOwedAskConsumesTheDeferredReviewWithoutAnotherNoticeTest =
    confirmedIn(REVIEWING, required).then(review("A"))
      .then(runCIWith("A", CI_MISSING)).then(readWith("A", false)).then(applyRead("A", 0))
      .expect(and { safe, rec.get("A").deferred == -1, rows(ASK) == Set((IMPLEMENTER, 0)), rows(REVIEW_STUCK) == Set() })

  /// An ask reaching a role is not evidence that a phase's owner received it.
  run aReviewHoldTellsTheReviewOwnerTest =
    confirmedIn(REVIEWING, required).then(review("A"))
      .then(runCIWith("A", CI_MISSING)).then(readWith("A", false)).then(applyRead("A", 0))
      .then(launchWith("A", IMPLEMENTER))
      .then(deliver({ issue: "A", kind: ASK, role: IMPLEMENTER, head: 0, phase: REVIEWING }))
      .expect(and { safe, watch.told.get("A") == Set(0), not(ownerTold("A", 0)),
        rec.get("A").ask.sentLaunch == rec.get("A").launches.get(IMPLEMENTER) })
      .then(deliver({ issue: "A", kind: HOLD, role: REVIEWER, head: 0, phase: REVIEWING }))
      .expect(and { safe, ownerTold("A", 0), not(ownerToldWithoutHolds("A", 0)),
        watch.ownerHeld.contains(("A", 0)) })

  run anAskInAnInitiallyMergingIssueIsNotAnEntryWitnessTest =
    confirmedIn(MERGING, required)
      .then(deliver({ issue: "A", kind: ASK, role: MERGER, head: 0, phase: MERGING }))
      .expect(and { safe, ownerTold("A", 0), not(mergerAskedOnEntry) })

  run anOldConfirmationBeforeRestartIsNotTheRestartWitnessTest =
    confirmedIn(TESTING, required)
      .then(pushBaseWith(Map("A" -> false), false)).then(applyBaseEvent)
      .then(compute("A")).then(readWith("A", false)).then(applyRead("A", 0))
      .then(pushBaseWith(Map("A" -> true), false)).then(applyBaseEvent)
      .then(compute("A")).then(readWith("A", false)).then(applyRead("A", 0))
      .then(restart)
      .expect(and { safe, not(confirmedAcrossRestart) })

  run aPauseKeepsTheNoticeUntilResumeTest =
    confirmedIn(TESTING, required).then(pauseProject)
      .expect(and { safe, env.paused, rows(NOTICE) == Set((TESTER, 0)), not(ownerTold("A", 0)) })
      .then(restart)
      .expect(and { safe, env.paused, rows(NOTICE) == Set((TESTER, 0)) })
      .then(resumeProject).then(deliver(testerNotice))
      .expect(and { safe, not(env.paused), ownerTold("A", 0) })

  /// Two held answers in the same phase: the third read must not queue the head again.
  run aRepeatedReadInOnePhaseKeepsTheNoticeQueueMarkTest =
    opened(TESTING, required).then(tick).then(tick)
      .then(confirmRowWith("A", false, false))
      .then(pushBaseWith(Map("A" -> true), false)).then(applyBaseEvent).then(compute("A"))
      .then(readWith("A", false))
      .then(applyRead("A", 0)).then(deliver(testerNotice))
      .expect(and { safe, rows(NOTICE) == Set(), watch.deliveries.get("A") == 1 })
      .then(applyRead("A", 0))
      .expect(and { safe, rows(NOTICE) == Set(), watch.deliveries.get("A") == 1 })

  /// askAgain preserves the original ask phase, but mergeForwardMessageOf uses the standing phase.
  run aReplayedAskInTheStandingPhaseStillCoversTimingTest =
    plannerAfterImplementerTest
      .then(launchWith("A", IMPLEMENTER))
      .then(deliver({ ...testerNotice, kind: ASK, role: IMPLEMENTER, phase: PLANNING }))
      .then(advance("A")).then(launchWith("A", IMPLEMENTER))
      .expect(and {
        safe, rec.get("A").phase == RETRO, rec.get("A").ask.phase == PLANNING,
        outbox.contains({ ...testerNotice, kind: ASK, role: IMPLEMENTER, phase: RETRO }),
        not(ownerTold("A", 0)),
      })
      .then(deliver({ ...testerNotice, kind: ASK, role: IMPLEMENTER, phase: RETRO }))
      .expect(and { safe, ownerTold("A", 0), rows(ASK) == Set(), watch.askNow.contains(("A", 0, IMPLEMENTER)) })

  /// Pending witness history is canonical; accepted witnesses and actual receipts stay exact.
  run canonicalHistoryKeepsItsReadersTest = start(TESTING, true, required).expect({
    val w = { ...watch,
      noticed: Map("A" -> Set(0, 1)), cleared: Map("A" -> Set(0, 1)), unknown: Map("A" -> Set(0, 1)),
      gotNow: Set(("A", 0, TESTER), ("A", 1, TESTER)),
      askNow: Set(("A", 0, IMPLEMENTER), ("A", 1, IMPLEMENTER)),
      mergingEntries: Set(("A", 0), ("A", 1)), rechecked: Set(("A", 0), ("A", 1)),
      delivered: Set(("A", 0, TESTER, TESTING), ("A", 1, TESTER, TESTING)),
      received: Set(("A", 0, TESTER, TESTING), ("A", 1, TESTER, TESTING)),
      deliveries: Map("A" -> 1),
    }
    val c = canonicalWatch(w, "A", 1, 0, 0)
    and {
      c == canonicalWatch(c, "A", 1, 0, 0),
      c.delivered == w.delivered, c.confirmed == w.confirmed, c.told == w.told,
      c.bad == w.bad, c.seen == w.seen,
      0.to(MAX_HEAD).forall(h => and {
        c.ownerReceived.contains(("A", h)) == w.received.exists(d => d._1 == "A" and d._2 == h
          and ownerOf(d._4) == d._3 and w.stood.contains(("A", h, d._4))),
        (c.ownerReceived.contains(("A", h)) or c.ownerHeld.contains(("A", h))) ==
          w.received.union(w.holdsReceived).exists(d => d._1 == "A" and d._2 == h
            and ownerOf(d._4) == d._3 and w.stood.contains(("A", h, d._4))),
      }),
      c.noticed.get("A") == Set(),
      // The only consumer of noticed can still see that the recheck already happened.
      c.rechecked.contains(("A", 1)),
      1.to(MAX_HEAD).forall(h => and {
        c.cleared.get("A").contains(h) == w.cleared.get("A").contains(h),
        c.unknown.get("A").contains(h) == w.unknown.get("A").contains(h),
        c.gotNow.contains(("A", h, TESTER)) == w.gotNow.contains(("A", h, TESTER)),
        c.askNow.contains(("A", h, IMPLEMENTER)) == w.askNow.contains(("A", h, IMPLEMENTER)),
        c.mergingEntries.contains(("A", h)) == w.mergingEntries.contains(("A", h)),
        c.rechecked.contains(("A", h)) == w.rechecked.contains(("A", h)),
      }),
    }
  })

  /// Every allowed future restart sees the same "started before this restart" predicate.
  run canonicalRestartEpochKeepsEveryFutureComparisonTest = start(TESTING, true, required).expect(
    0.to(3).forall(limit => 0.to(limit).forall(epoch => (-1).to(epoch).forall(first => {
      val w = { ...watch, firstEpoch: Map("A" -> first) }
      val c = canonicalWatch(w, "A", 0, epoch, limit)
      epoch.to(limit).forall(future =>
        (first >= 0 and first < future) == (c.firstEpoch.get("A") >= 0 and c.firstEpoch.get("A") < future))
    }))))

  run acceptedWitnessesNeedNoPendingHistoryTest = start(TESTING, true, required).expect({
    val w = { ...watch,
      seen: Set("unknownThenConfirmed", "confirmedAcrossRestart"),
      unknown: Map("A" -> Set(0)), firstEpoch: Map("A" -> 0),
      noticed: Map("A" -> Set(0)), rechecked: Set(("A", 0)), deliveries: Map("A" -> 2),
    }
    val c = canonicalWatch(w, "A", 0, 1, 2)
    and {
      c.seen == w.seen, c.unknown.get("A") == Set(), c.firstEpoch.get("A") == -1,
      c.rechecked == Set(), c.noticed.get("A") == Set(), c.deliveries == w.deliveries,
      // A second delivery permanently excludes exactly one, without losing the delivery count.
      (c.deliveries.get("A") == 1 and c.rechecked.contains(("A", 0))) ==
        (w.deliveries.get("A") == 1 and w.rechecked.contains(("A", 0))),
    }
  })

  run initialReadTimesHaveCanonicalOriginTest = start(TESTING, true, required)
    .expect(watch.lastApplied.get("A") == 0)
    .then(applyHeadEvent("A")).then(readWith("A", false))
    .expect(and { watch.lastApplied.get("A") < mem.get("A").inflight[0].readAt, safe })

  /// A receipt before a conflicting visit is kept, not credited early or lost when compacted.
  run anOwnerReceiptCanMatchALaterConflictingVisitTest = start(TESTING, false, required).expect({
    val w = settleOwnerReceipts({ ...watch, received: Set(("A", 0, REVIEWER, REVIEWING)) })
    val clean = stoodWhileConflicting(w, "A", 0, REVIEWING, false)
    val matched = stoodWhileConflicting(w, "A", 0, REVIEWING, true)
    val nonOwner = stoodWhileConflicting(settleOwnerReceipts({ ...watch,
      received: Set(("A", 0, IMPLEMENTER, REVIEWING)) }), "A", 0, REVIEWING, true)
    and {
      w.received.contains(("A", 0, REVIEWER, REVIEWING)), w.ownerReceived == Set(),
      clean.ownerReceived == Set(), matched.ownerReceived == Set(("A", 0)),
      matched.received == Set(), matched.stood == Set(), nonOwner.ownerReceived == Set(),
    }
  })

  /// The merger-entry witness retains its receipt independently of the standing-phase join.
  run aMergerReceiptDoesNotNeedAConflictingVisitTest = start(MERGING, false, required).expect({
    val w = settleOwnerReceipts({ ...watch, received: Set(("A", 0, MERGER, MERGING)) })
    and {
      w.mergerReceived == Set(("A", 0)), w.ownerReceived == Set(),
      stoodWhileConflicting(w, "A", 0, MERGING, true).ownerReceived == Set(("A", 0)),
    }
  })

  run onlyTheHeadBoundConflictNoticeTellsItsOwnerTest = start(ACCEPTING, true, required).expect({
    val m = { issue: "A", kind: CONFLICT_NOTICE, role: ARCHITECT, head: 0, phase: ACCEPTING }
    and {
      conflictNoticeForOwner(m, watch),
      not(conflictNoticeForOwner({ ...m, kind: "checks-red" }, watch)),
      not(conflictNoticeForOwner({ ...m, head: 1 }, watch)),
      not(conflictNoticeForOwner({ ...m, role: IMPLEMENTER }, watch)),
      not(conflictNoticeForOwner({ ...m, phase: ADMITTED }, watch)),
    }
  })

  run aRefusedFirstForwardMissesTheNextRunBoundTest =
    confirmedIn(TESTING, required)
      .then(stopAccepting)
      .then(refuseWith(testerNotice, "delivery-failed"))
      .expect(and { safe, outbox.contains(testerNotice), not(ownerTold("A", 0)), watch.refused == Set(testerNotice) })
      .then(acceptForwards).then(deliver(testerNotice))
      .expect(and { safe, ownerTold("A", 0), not(toldInTimeWithoutAcceptance), watch.refused == Set() })

  /// A scenario outside INTERRUPTIONS starts with its one stretch of refusals and its one pause
  /// spent: the listener accepts every forward, and the project never pauses.
  run aScenarioWithoutInterruptionsAcceptsEveryForwardTest =
    initScenario(Map("A" -> TESTING), Map("A" -> true), required, freeLimits(3), LINE, Map("A" -> false), false, 2, false)
      .then(stopAccepting)
      .fail()

  run aScenarioWithoutInterruptionsNeverPausesTest =
    initScenario(Map("A" -> TESTING), Map("A" -> true), required, freeLimits(3), LINE, Map("A" -> false), false, 2, false)
      .then(pauseProject)
      .fail()

  /// A push to the base of an issue in merging owes one read. Its `unknown` answer hands the head
  /// to the base's follow reads, so the conflict GitHub computes afterwards is read, confirmed and
  /// asked of the merger.
  run aMergingBaseReadFollowsAnUnknownAnswerTest =
    start(MERGING, false, required).then(applyHeadEvent("A")).then(compute("A"))
      .then(readWith("A", false)).then(applyRead("A", 0))
      .then(pushBaseWith(Map("A" -> true), false)).then(applyBaseEvent)
      .expect(mem.get("A").owed == Set(ONCE))
      .then(readWith("A", false)).then(applyRead("A", 0))
      .expect(mem.get("A").owed == Set(LADDER))
      .then(compute("A")).then(readWith("A", false)).then(applyRead("A", 0))
      .then(tick).then(tick).then(confirmRowWith("A", false, false)).then(applyRead("A", 0))
      .then(deliver({ issue: "A", kind: ASK, role: MERGER, head: 0, phase: MERGING }))
      .expect(and { safe, ownerTold("A", 0) })

  pure val architectConflictNotice: Row = { issue: "A", kind: CONFLICT_NOTICE, role: ARCHITECT, head: 0, phase: ACCEPTING }

  /// In accepting before a later planner, a confirmed conflict asks the implementer and tells the
  /// architect, the phase's owner, by the merge forward's checks-red notice alone. A refusal keeps
  /// that notice while the conflict it tells is owed, so the architect is told once the listener
  /// takes it again; the implementer's ask, delivered meanwhile, leaves the conflict owed.
  run aRefusedArchitectConflictNoticeIsKeptWhileItsConflictIsOwedTest =
    initScenario(Map("A" -> ACCEPTING), Map("A" -> true), required, freeLimits(3),
      List(IMPLEMENTING, TESTING, REVIEWING, ACCEPTING, PLANNING, RETRO, MERGING), Map("A" -> false), false, 2, true)
      .then(applyHeadEvent("A")).then(compute("A")).then(readWith("A", false)).then(applyRead("A", 0))
      .then(tick).then(tick).then(confirmRowWith("A", false, false)).then(applyRead("A", 0))
      .then(stopAccepting)
      .then(refuseWith(architectConflictNotice, "capability"))
      .then(refuseWith(architectConflictNotice, "publish-denied"))
      .expect(and { safe, outbox.contains(architectConflictNotice), not(ownerTold("A", 0)) })
      .then(acceptForwards).then(launchWith("A", IMPLEMENTER))
      .then(deliver({ issue: "A", kind: ASK, role: IMPLEMENTER, head: 0, phase: ACCEPTING }))
      .then(deliver(architectConflictNotice))
      .expect(and { safe, ownerTold("A", 0) })

  /// The kept notice ends unread once a new head leaves the conflict it tells unowed.
  run aKeptArchitectConflictNoticeEndsOnceANewHeadLeavesItUnowedTest =
    initScenario(Map("A" -> ACCEPTING), Map("A" -> true), required, freeLimits(3),
      List(IMPLEMENTING, TESTING, REVIEWING, ACCEPTING, PLANNING, RETRO, MERGING), Map("A" -> false), false, 2, true)
      .then(applyHeadEvent("A")).then(compute("A")).then(readWith("A", false)).then(applyRead("A", 0))
      .then(tick).then(tick).then(confirmRowWith("A", false, false)).then(applyRead("A", 0))
      .then(stopAccepting)
      .then(refuseWith(architectConflictNotice, "capability"))
      .then(acceptForwards)
      .then(pushHeadWith("A", false, false)).then(applyHeadEvent("A"))
      .then(deliver(architectConflictNotice))
      .expect(and { safe, not(outbox.contains(architectConflictNotice)), not(watch.ownerConflictNoticed.contains(("A", 0))) })

}
