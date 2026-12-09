module delivery_model {
  const HORIZON: int
  import delivery_protocol(MAX_EVENTS = HORIZON).* from "./protocol"
  import delivery_scenarios as samples from "./scenarios"

  // At least half the samples offer every enabled input of a protocol component. The other
  // samples bias rare paths using inputs the unrestricted row can take too.
  action init = {
    nondet pick = 0.to(2 * samples::SCRIPTS.length() - 1).oneOf()
    nondet family = samples::CASES.indices().oneOf()
    reset(if (pick == 0 or pick >= samples::SCRIPTS.length()) samples::CASES.nth(family)
      else samples::SCRIPTS.nth(pick).family, if (pick >= samples::SCRIPTS.length()) 0 else pick)
  }
  action step = {
    val script = samples::SCRIPTS.nth(scenario).events
    val offered = eventsOf(w.case).filter(e => canTake(w, e)).union(Set(IDLE))
    nondet input = (if (pc >= HORIZON) Set(IDLE)
      else if (scenario != 0 and pc < script.length() and canTake(w, script.nth(pc))) Set(script.nth(pc))
      else offered).oneOf()
    take(input)
  }

  invariant everyWaitingRowHasItsBoundAndAction = not(broken.contains("everyWaitingRowHasItsBoundAndAction"))
  invariant aBoundTellsOnce = not(broken.contains("aBoundTellsOnce"))
  invariant aKeyedRowIsNotPolled = not(broken.contains("aKeyedRowIsNotPolled"))
  invariant pauseGateAndLineTimeIsNotCounted = not(broken.contains("pauseGateAndLineTimeIsNotCounted"))
  invariant eachKindKeepsItsEnd = not(broken.contains("eachKindKeepsItsEnd"))
  invariant hookPromptOnlyAfterItsPhaseStart = not(broken.contains("hookPromptOnlyAfterItsPhaseStart"))
  invariant roleMessageWaitsForAWakeUnderWay = not(broken.contains("roleMessageWaitsForAWakeUnderWay"))
  invariant onlyTheNewestGateMoveIsPublished = not(broken.contains("onlyTheNewestGateMoveIsPublished"))
  invariant aGateMoveReachesItsReleasedHolder = not(broken.contains("aGateMoveReachesItsReleasedHolder"))
  invariant aMessageWakesACheckRole = not(broken.contains("aMessageWakesACheckRole"))
  invariant aLeaveTellsOnlyARoleInATurn = not(broken.contains("aLeaveTellsOnlyARoleInATurn"))
  invariant everyReviewReachesTheBranchHolderOrTheArchitect = not(broken.contains("everyReviewReachesTheBranchHolderOrTheArchitect"))
  invariant aRefusalHoldsOnlyWhileItsHolderLives = not(broken.contains("aRefusalHoldsOnlyWhileItsHolderLives"))
  invariant aRefusedRoleSetSaysSo = not(broken.contains("aRefusedRoleSetSaysSo"))
  invariant aFrameSettlesOnlyAfterItsStoreWrite = not(broken.contains("aFrameSettlesOnlyAfterItsStoreWrite"))
  invariant aStoreFailureIsToldOnceAfterAMinute = not(broken.contains("aStoreFailureIsToldOnceAfterAMinute"))
  invariant aBurstTellsTheControllerOnce = not(broken.contains("aBurstTellsTheControllerOnce"))
  invariant aHeldMessageReachesItsCurrentLaunch = not(broken.contains("aHeldMessageReachesItsCurrentLaunch"))
  invariant aControllerNoticeReachesTheRegisteredController = not(broken.contains("aControllerNoticeReachesTheRegisteredController"))
  invariant anUnseenEndKeepsItsDoublingRetry = not(broken.contains("anUnseenEndKeepsItsDoublingRetry"))
  invariant aRetriedPublishIsStoredOnce = not(broken.contains("aRetriedPublishIsStoredOnce"))

  observation aRoleMessageWaits = w.case == "role" and w.env.claim == "released" and w.env.resume and w.rows.nth(0).waiting
  observation aRoleMessageArrivesAfterItsWake = w.case == "role" and w.rows.nth(0).forWake and w.rows.nth(0).end == "published"
  observation aRoleMessageEndsWithNoWake = w.case == "role" and w.env.claim == "released" and not(w.env.resume) and w.rows.nth(0).end == "undelivered"
  observation aRoleMessageEndsWithNoHolder = w.case == "role" and last.answer == "noholder" and w.rows.nth(0).end == "undelivered"
  observation aRoleMessageEndsRefused = w.case == "role" and last.answer == "refused" and w.rows.nth(0).end == "undelivered"
  observation aRoleMessageEndsDenied = w.case == "role" and last.answer == "denied" and w.rows.nth(0).end == "undelivered"
  observation aRoleMessageBoundTells = w.case == "role" and w.rows.nth(0).told and w.rows.nth(1).end == "published"
  observation aPauseDebtReachesItsRole = w.case == "role" and w.rows.nth(0).pauseMark and w.env.pauseStopped and w.rows.nth(0).end == "published"
  observation aRetryStoresOneCopy = w.case == "role" and w.rows.nth(0).end == "published" and w.rows.nth(0).stored == 1
  observation onlyTheGateOpeningArrives = w.case == "gate" and w.rows.nth(0).end == "unpublished" and w.rows.nth(1).end == "published"
  observation aGateCloseWaitsForItsHolder = w.case == "gate" and w.env.claim == "released" and w.rows.nth(0).waiting
  observation aGateCloseArrives = w.case == "gate" and not(w.rows.nth(0).open) and w.rows.nth(0).end == "published"
  observation anOldApprovedOpeningEnds = w.case == "gate" and w.rows.nth(1).open and w.rows.nth(1).version < w.env.gateVersion and w.rows.nth(1).end == "unpublished"
  observation aTakenOverGateHolderEndsItsRow = w.case == "gate" and w.env.claim == "suspended" and w.rows.nth(0).end == "undelivered"
  observation aPhaseExitEndsItsGateRow = w.case == "gate" and not(w.env.inPhase) and w.rows.nth(0).end == "undelivered"
  observation aGateMessageWaitsPastItsHour = w.case == "gate" and w.env.claim == "released" and w.rows.nth(0).told and w.rows.nth(0).live
  observation aHookWaitsInTheLine = w.case == "hook" and not(w.env.slot) and w.rows.nth(0).waiting and w.rows.nth(0).hour == 0
  observation aHookFollowsItsPhaseStart = w.case == "hook" and w.env.start == "given" and w.rows.nth(0).end == "published"
  observation aGoneRoundEndsItsHook = w.case == "hook" and not(w.env.inPhase) and w.rows.nth(0).end == "unpublished"
  observation aHookEndsAtItsHour = w.case == "hook" and w.rows.nth(0).hour >= HOUR and w.rows.nth(0).end == "undelivered" and w.env.toldIssue == 1
  observation aFailedClaimEndsItsHook = w.case == "hook" and w.env.claim == "failed" and w.rows.nth(0).end == "undelivered"
  observation aComingWakeKeepsItsOldHook = w.case == "hook" and w.env.resume and w.rows.nth(0).hour >= HOUR and w.rows.nth(0).live
  observation aGateHoldExcludesTime = w.case == "hook" and w.env.gate and w.rows.nth(0).waiting and w.rows.nth(0).waited == 0 and last.name == "tick"
  observation aPauseExcludesTime = w.case == "hook" and w.env.paused and w.rows.nth(0).waiting and w.rows.nth(0).waited == 0 and last.name == "tick"
  observation aRemovalWaitsBehindItsGate = w.rows.nth(0).kind == "merge_queue_removal" and w.env.claim == "released" and w.env.gate and w.rows.nth(0).waiting
  observation aRemovalReachesItsLaunch = w.rows.nth(0).kind == "merge_queue_removal" and w.rows.nth(0).end == "published"
  observation aRemovalBoundTellsAndWaits = w.rows.nth(0).kind == "merge_queue_removal" and w.rows.nth(0).told and w.rows.nth(0).live and w.rows.nth(1).end == "published"
  observation aMergingExitEndsItsRemoval = w.rows.nth(0).kind == "merge_queue_removal" and not(w.env.inPhase) and w.rows.nth(0).end == "undelivered"
  observation aRetiredClaimEndsItsRemoval = w.rows.nth(0).kind == "merge_queue_removal" and w.env.claim == "retired" and w.rows.nth(0).end == "undelivered"
  observation anotherSessionDoesNotEndItsRemoval = w.rows.nth(0).kind == "merge_queue_removal" and last.answer == "elsewhere" and w.rows.nth(0).waiting and w.rows.nth(0).live
  observation aControllerBoundOnlyLogs = w.case == "controller" and w.rows.nth(0).logged and bounds(w.rows) == 0
  observation aControllerNoticeArrives = w.case == "controller" and w.rows.nth(0).end == "published"
  observation aSupersededRequestEnds = w.case == "controller" and w.env.superseded and w.rows.nth(0).end == "unpublished"
  observation aStatusBoundNoticePassesItsOlderRow = w.case == "status" and w.rows.nth(0).live and w.rows.nth(0).told and w.rows.nth(1).end == "published"
  observation aWaitBoundNoticeOnlyLogs = w.case == "status" and w.rows.nth(1).kind == "wait_bound" and w.rows.nth(1).logged and bounds(w.rows) == 1
  observation aPermanentStatusRefusalEnds = w.case == "status" and w.rows.nth(0).end == "refused" and w.env.refusalNotices == 1
  observation aRetryReachesItsCap = w.case == "status" and w.rows.nth(0).delay == CAP
  observation aLeaveReachesItsWorkingRole = w.case == "leave" and w.rows.nth(0).end == "published"
  observation anEndedTurnDropsItsLeave = w.case == "leave" and w.env.claim == "suspended" and w.rows.nth(0).end == "undelivered"
  observation aRerunDropsItsOldLeave = w.case == "leave" and w.env.generation == 2 and w.rows.nth(0).end == "undelivered"
  observation aLeaveWithNoWorkTellsNobody = w.case == "leave" and not(w.env.inWorkflow) and kindRows(w,"leave") == 0
  observation aStaleAppReviewReachesItsHolder = w.case == "review" and w.rows.nth(0).author == "ci" and w.rows.nth(0).stale and w.rows.nth(0).end == "published"
  observation aReviewWithNoHolderReachesTheArchitect = w.case == "review" and w.rows.nth(0).to == "architect" and w.rows.nth(0).end == "published"
  observation aMessageBringsTheCheckRoleBack = w.case == "look" and w.env.messageArrived and w.env.lookAt == 1
  observation aRefusalEndsWithItsHolder = w.case == "latch" and last.name == "heartbeat" and w.latch.held and w.latch.holder == "self" and w.latch.answer == "refused"
  observation aLiveHolderKeepsTheRefusal = w.case == "latch" and last.name == "heartbeat" and w.latch.refused and w.latch.holder == "live"
  observation aReadFailureKeepsTheRefusal = w.case == "latch" and last.name == "heartbeat" and w.latch.refused and w.latch.readFails
  observation aRefusedRoleSetNamesItsHolder = w.case == "latch" and w.latch.answer == "refused" and w.latch.answerHolder == "live" and w.latch.answerRetried
  observation aSuccessfulRoleSetKeepsItsAnswer = w.case == "latch" and last.name == "set" and w.latch.answer == "holding" and w.latch.held
  observation aFlushSettlesItsFrame = w.case == "frames" and last.name == "flush" and w.frames.acked > 0 and w.frames.offered == 0
  observation aFailedFlushKeepsProgress = w.case == "frames" and w.frames.progress and w.frames.offered > 0 and w.frames.acked == 0
  observation aLaterFlushSettlesBothFrames = w.case == "frames" and last.name == "flush" and w.frames.acked == 2 and w.frames.offered == 0
  observation aManagerWithoutFlushSettlesAtMessageEnd = w.case == "frames" and not(w.frames.hasFlush) and w.frames.acked == 1
  observation aFullConsumerOffersNoMore = w.case == "frames" and last.name == "deliver" and w.frames.offered == MAX_FRAMES
  observation anEndedProcessHandsBackItsFrames = w.case == "frames" and w.frames.requeued > 0 and w.frames.offered == 0
  observation aStoreFailureTellsOnce = w.case == "report" and w.report.architectTold == 1 and w.report.claims.nth(0).told
  observation aQuickRecoveryTellsNobody = w.case == "report" and w.report.claims.nth(0).ever and not(w.report.claims.nth(0).failing) and w.report.architectTold == 0
  observation aBurstNamesSixToTheController = w.case == "report" and w.report.controllerTold == 1 and w.report.architectTold == 0 and w.report.claims.select(c => c.named).length() == 6
  observation aNewHourCanTellAgain = w.case == "report" and w.report.architectTold == 2

  run aReleasedRoleWithoutAWakeEndsTest = reset("role",0).then(take(ev("release"))).then(take(ev("write"))).then(take(attempt(0,"-")))
    .expect(aRoleMessageEndsWithNoWake and broken == Set())
  run aRefusedHolderEndsAnOrdinaryMessageTest = reset("role",0).then(take(ev("write"))).then(take(attempt(0,"refused")))
    .expect(aRoleMessageEndsRefused and broken == Set())
  run aDeniedGrantEndsAnOrdinaryMessageTest = reset("role",0).then(take(ev("write"))).then(take(attempt(0,"denied")))
    .expect(aRoleMessageEndsDenied and broken == Set())
  run aGoneRoundWakesNobodyTest = reset("hook",0).then(take(ev("move-back"))).then(take(ev("leave-phase"))).then(take(attempt(0,"-")))
    .expect(aGoneRoundEndsItsHook and not(w.env.resume) and broken == Set())
  run aTakenOverHolderEndsItsGateMoveTest = reset("gate",0).then(take(ev("close"))).then(take(ev("takeover"))).then(take(attempt(0,"-")))
    .expect(aTakenOverGateHolderEndsItsRow and broken == Set())
  run aFailedReadDoesNotClearARefusalTest = reset("latch",0).then(take(ev("other-takes"))).then(take(ev("set")))
    .then(take(ev("holder-dies"))).then(take(ev("read-fails"))).then(take(ev("heartbeat")))
    .expect(aReadFailureKeepsTheRefusal and broken == Set())
  run aFullConsumerIsANoopTest = reset("frames",0).then(take(ev("deliver"))).then(take(ev("deliver"))).then(take(ev("deliver")))
    .expect(w.frames.offered == MAX_FRAMES and broken == Set())
  run anIdleLeaveWritesNoMessageTest = reset("leave",0).then(take(ev("end-turn"))).then(take(ev("leave")))
    .expect(aLeaveWithNoWorkTellsNobody and broken == Set())
  run aQuietLeaveWritesNoMessageTest = reset("leave",0).then(take(ev("leave-quiet")))
    .expect(aLeaveWithNoWorkTellsNobody and broken == Set())
  run aLaunchCannotRegisterBeforeItStartsTest = reset("merge",0).expect(not(canTake(w,ev("register"))) and broken == Set())
  run aHeldStartCannotTakeASlotItLacksTest = reset("hook",0).then(take(ev("slot-off"))).then(take(ev("move-back")))
    .expect(not(canTake(w,ev("give-start"))) and broken == Set())
  // INFRA-6266 architect's decision e132f608: never retract a notice already sent.
  run aLateSixthFailureKeepsFiveEarlierArchitectNoticesTest = reset("report",0)
    .then(take(ev("fail-new"))).then(take(ev("fail-new"))).then(take(ev("fail-new")))
    .then(take(ev("fail-new"))).then(take(ev("fail-new"))).then(take(ev("minute")))
    .expect(w.report.architectTold == 5 and w.report.controllerTold == 0)
    .then(take(ev("minute"))).then(take(ev("fail-new")))
    .expect(w.report.architectTold == 5 and w.report.controllerTold == 1
      and w.report.claims.select(c => c.named).length() == 6
      and not(w.report.claims.nth(5).told) and broken == Set())
  run aSecondClosedStepWritesNoMessageTest = reset("gate",0)
    .then(take(ev("close"))).then(take(ev("close-other")))
    .expect(kindRows(w,"gate") == 1 and w.env.gate and w.env.otherGate and broken == Set())
  run anOpeningWithAnotherClosedStepWritesNoMessageTest = reset("gate",0)
    .then(take(ev("close"))).then(take(ev("close-other"))).then(take(ev("open")))
    .expect(kindRows(w,"gate") == 1 and not(w.env.gate) and w.env.otherGate and broken == Set())
  run theLastStepOpeningSupersedesTheAggregateCloseTest = reset("gate",0)
    .then(take(ev("close"))).then(take(ev("close-other")))
    .then(take(ev("open"))).then(take(ev("open-other")))
    .expect(kindRows(w,"gate") == 2 and w.rows.nth(1).open and w.rows.nth(1).gateStep == 1)
    .then(take(attempt(0,"-"))).then(take(attempt(1,"ok")))
    .expect(w.rows.nth(0).end == "unpublished" and w.rows.nth(1).end == "published" and broken == Set())
  run anotherStepsNewApprovalInvalidatesItsOldOpeningTest = reset("gate",0)
    .then(take(ev("close"))).then(take(ev("close-other")))
    .then(take(ev("open"))).then(take(ev("open-other"))).then(take(ev("approve-other")))
    .then(take(attempt(1,"-")))
    .expect(w.rows.nth(1).end == "unpublished" and w.env.gateVersion == 1
      and w.env.otherVersion == 2 and broken == Set())
}
