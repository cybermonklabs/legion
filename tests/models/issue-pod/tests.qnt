module pod_tests {
  import pod_protocol(MAX_PODS = 3, MAX_ROUNDS = 2, HORIZON = 12).* from "./protocol"
  import pod_scenarios.* from "./scenarios"
  action play(n: int): bool = SCRIPTS.nth(n).length().reps(i => take(SCRIPTS.nth(n).nth(i)))
  run zeroPermitTest = reset(0).then(play(1)).expect(broken == Set())
  run wrongTargetPermitTest = reset(0).then(play(2)).expect(broken == Set())
  run idleSilenceTest = reset(0).then(play(3)).expect(broken == Set())
  run pauseSubagentTest = reset(0).then(play(4)).expect(broken == Set())
  run pauseBackgroundJobTest = reset(0).then(play(5)).expect(broken == Set())
  run pauseBoundOwesLaunchTest = reset(0).then(play(6)).expect(s.stop.owed and s.stop.resumed and s.hang.relaunches == 1 and broken == Set())
  run pauseNextTurnEndTest = reset(0).then(play(7)).expect(s.stop.end == "stopped" and not(s.stop.bounded) and broken == Set())
  run pauseWithoutReportStopsAsTodayTest = reset(0).then(play(8)).expect(s.stop.end == "stopped" and broken == Set())
  run lateEndReportHoldsTheStopTest = reset(0).then(play(9)).expect(s.stop.active and broken == Set())
  run restartKeepsPauseFirstAskTest = reset(0).then(play(10)).expect(s.stop.asked == 0 and s.stop.bounded and broken == Set())
  run resumeDropsPauseStopTest = reset(0).then(play(11)).expect(s.stop.end == "cancelled" and broken == Set())
  run leaveAtItsBoundTellsArchitectTest = reset(0).then(play(12)).expect(s.architect == 1 and broken == Set())
  run betweenLooksHasItsOwnBoundTest = reset(0).then(play(13)).expect(s.stopped == 1 and broken == Set())
  run refreshKeepsRunningWorkTest = reset(0).then(play(14)).expect(s.stopped == 0 and broken == Set())
  run directStopKeepsItsRowTest = reset(0).then(play(15)).expect(s.stopped == 1 and broken == Set())
  run ownFailureKeepsItsRowTest = reset(0).then(play(16)).expect(s.stopped == 1 and broken == Set())
  run orphanKeepsUnpushedWorkTest = reset(0).then(play(17)).expect(s.pod == 1 and broken == Set())
  run cleanOrphanUsesPermitTest = reset(0).then(play(18)).expect(s.pod == 2 and broken == Set())
  run roomHoldSpendsNeitherLimitTest = reset(0).then(play(19)).expect(s.round.id == 0 and s.charged == 0 and broken == Set())
  run sweepWithdrawsAndSendsHeldTaskTest = reset(0).then(play(20)).expect(s.round.withdrawn == 101 and s.roles.nth(0).delivered and broken == Set())
  run oldAnswerAskAndEndCannotTouchFreshRoundTest = reset(0).then(play(21)).expect(s.round.id == 102 and not(s.roles.nth(0).answered) and broken == Set())
  run launchEndingPathWithdrawsTooTest = reset(0).then(play(22)).expect(s.round.withdrawn == 101 and s.pod == 1 and broken == Set())
  run roomBoundEndsAtThreeHoursTest = reset(0).then(play(23)).expect(s.round.id == 101 and s.now == 10800 and broken == Set())
  run roomHoldSurvivesPauseAndRestartTest = reset(0).then(play(24)).expect(s.round.id == 101 and broken == Set())
  run namedEndSurvivesShorterGraceTest = reset(0).then(play(25)).expect(s.round.end == 1800 and s.round.askEnd == 1800 and broken == Set())
  run legacyRoundKeepsTodaysReadingTest = reset(0).then(play(26)).expect(s.round.end == 600 and not(s.round.fixed) and broken == Set())
  run heldTaskWaitsForItsTurnToEndTest = reset(0).then(play(27)).expect(s.roles.nth(0).delivered and broken == Set())
  run roundWorkHoldsOnlyBeforeGraceTest = reset(0).then(play(28)).expect(s.pod == 2 and broken == Set())
  run nonbreakingRoundKeepsDirtyDiskTest = reset(0).then(play(29)).expect(s.pod == 1 and broken == Set())
  run breakingRoundCanTakeDirtyDiskTest = reset(0).then(play(30)).expect(s.pod == 2 and broken == Set())
  run newerTurnRefusesPreparedReadTest = reset(0).then(play(31)).expect(s.pod == 1 and broken == Set())
  run recordRefusalStopsNoPodTest = reset(0).then(play(32)).expect(s.pod == 1 and broken == Set())
  run committedActFinishesAcrossRestartTest = reset(0).then(play(33)).expect(s.pod == 2 and s.round.id == 0 and broken == Set())
  run remadePodBeforeHelloTest = reset(0).then(play(34)).expect(s.pod == 2 and s.lastLaunch == "keep" and broken == Set())
  run remadePodAfterHelloTest = reset(0).then(play(35)).expect(s.pod == 2 and s.lastLaunch == "keep" and broken == Set())
  run failedSecretReadLeavesPodTest = reset(0).then(play(36)).expect(s.pod == 1 and s.lastLaunch == "error" and broken == Set())
  run heldLaunchTellsOnceAndKeepsBudgetTest = reset(0).then(play(37)).expect(s.architect == 1 and s.launchCharge == 1 and not(s.deadline) and broken == Set())
  run missingSlotWaitsWithoutReplacingTest = reset(0).then(play(38)).expect(s.lastLaunch == "wait" and s.pod == 1 and broken == Set())
  run exactFiveMinuteHangBoundaryTest = reset(0).then(play(39)).expect(s.hang.deletes == 1 and s.hang.lastHang == 300 and broken == Set())
  run disconnectedLauncherHangsTooTest = reset(0).then(play(40)).expect(s.hang.deletes == 1 and broken == Set())
  run longTurnWithHeartbeatIsNotHungTest = reset(0).then(play(41)).expect(not(s.hang.detected) and broken == Set())
  run secondHangWithinSixHoursSuspendsTest = reset(0).then(play(42)).expect(s.hang.suspended and s.hang.relaunches == 2 and broken == Set())
  run hangAfterSixHoursStartsAnotherRecoveryTest = reset(0).then(play(43)).expect(not(s.hang.suspended) and s.hang.relaunches == 4 and broken == Set())
  run refusedCommentRetainsMetricsErrorAndRecordTest = reset(0).then(play(44)).expect(s.hang.noticeRecord.pod == 1 and s.hang.noticeRecord.node == "node-a" and broken == Set())
  run refusedDeleteKeepsTheDiagnosisForRetryTest = reset(0).then(play(45)).expect(s.hang.deletes == 1 and broken == Set())
  run newHelloClosesOldBeforeNewHelloTest = reset(0).then(play(46)).expect(s.hang.streamEvents == List("Closed", "Hello") and broken == Set())
  run sameGenerationHelloIsRefusedTest = reset(0).then(play(47)).expect(s.hang.refusal != "" and broken == Set())
  run servicesOutliveRoleGenerationTest = reset(0).then(play(48)).expect(s.services.pg and s.services.nats and s.services.identity == 1 and broken == Set())
  run killedNATSRestartsAtTenSecondsTest = reset(0).then(play(49)).expect(s.services.nats and broken == Set())
  run twoBinariesSerializeAndReleaseTest = reset(0).then(play(50)).expect(s.services.lock == 1 and broken == Set())
  run disabledServicesStripInheritedAddressesTest = reset(0).then(play(51)).expect(not(s.services.envPG or s.services.envNATS) and broken == Set())
  run mountedKeyChangeDrainsTest = reset(0).then(play(52)).expect(s.keys.reasons.size() == 2 and s.drift == "none" and broken == Set())
  run unchangedKeyDoesNotDriftTest = reset(0).then(play(53)).expect(s.keys.reasons == Set() and broken == Set())
  run legacyPodWithoutDigestsDoesNotDriftTest = reset(0).then(play(54)).expect(s.keys.reasons == Set() and broken == Set())
  run refusedContentReadInventsNoDigestTest = reset(0).then(play(55)).expect(s.keys.reasons == Set() and broken == Set())
  run oldContractCompletionInTurnIsStaleTest = reset(0).then(play(56)).expect(s.completion == 409 and broken == Set())
  run currentContractUnknownFieldIsBadRequestTest = reset(0).then(play(57)).expect(s.completion == 400 and broken == Set())
  run openRoundKeepsItsContractExceptionTest = reset(0).then(play(58)).expect(s.completion == 400 and broken == Set())
  run idleRefusesMissingPodTest = reset(0).then(play(59)).expect(s.pod == 1 and broken == Set())
  run leftChildCloseReadsBeforeStoppingTest = reset(0).then(play(60)).expect(s.idleDecision.act == "close" and broken == Set())
  run unownedReleaseStopsNoRolesTest = reset(0).then(play(61)).expect(s.pod == 2 and s.stopped == 0 and broken == Set())
  run pauseNeverCutsTurnAtItsBoundTest = reset(0).then(play(62)).expect(s.stop.end == "stopped" and s.stop.bounded and broken == Set())
  run roundAskNamesItsRecordedEndTest = reset(0).then(play(63)).expect(s.round.askEnd == 1800 and broken == Set())
  run lateTurnHoldsLeftCloseTest = reset(0).then(play(64)).expect(s.pod == 1 and broken == Set())

  pure val base: View = { roles: List(role(1), role(2)), pod: 1, at: 0, askedAt: 0,
    bound: 1800, disk: "clean", breaking: false, allHeads: false, allHeadsRead: true,
    room: false, paused: false, explicitHold: false, unanswered: false, launching: 0,
    secondTurnEnded: false, reportWait: false, readyRemade: false }
  pure val NINE = List(
    { ...base, roles: base.roles.map(r => { ...r, turn: true, state: "working" }) },
    { ...base, roles: base.roles.map(r => { ...r, running: true, kinds: Set("subagent") }) },
    { ...base, roles: base.roles.map(r => { ...r, running: true, kinds: Set("async-job") }) },
    { ...base, roles: base.roles.map(r => { ...r, turnAt: 1, running: true }) },
    { ...base, roles: base.roles.map(r => { ...r, reportAt: -1 }) },
    { ...base, disk: "dirty" }, { ...base, disk: "unread" }, { ...base, room: true }, base)
  // Rows, in the specification's order; columns are exactly c-gate-table's nine views.
  pure val MATRIX = List(
    { kind: "idle", answers: List("hold", "hold", "hold", "hold", "hold", "hold", "hold", "allow", "allow") },
    { kind: "round", answers: List("hold", "hold", "hold", "hold", "hold", "hold", "hold", "hold", "allow") },
    { kind: "pause", answers: List("hold", "hold", "hold", "hold", "allow", "allow", "allow", "allow", "allow") },
    { kind: "leave", answers: List("hold", "hold", "hold", "hold", "allow", "allow", "allow", "allow", "allow") },
    { kind: "look", answers: List("hold", "hold", "hold", "hold", "allow", "allow", "allow", "allow", "allow") },
    { kind: "refresh", answers: List("hold", "hold", "hold", "hold", "allow", "allow", "allow", "allow", "allow") },
    { kind: "launch", answers: List("hold", "hold", "hold", "hold", "allow", "allow", "allow", "allow", "allow") },
    { kind: "orphan", answers: List("allow", "allow", "allow", "allow", "allow", "hold", "hold", "allow", "allow") },
    { kind: "hung", answers: List("allow", "allow", "allow", "allow", "allow", "allow", "allow", "allow", "allow") },
    { kind: "direct", answers: List("allow", "allow", "allow", "allow", "allow", "allow", "allow", "allow", "allow") },
    { kind: "failure", answers: List("allow", "allow", "allow", "allow", "allow", "allow", "allow", "allow", "allow") })
  run everyStopKindOverEveryRequiredViewTest = reset(0).expect(MATRIX.forall(row =>
    NINE.indices().forall(i => disruption(NINE.nth(i), row.kind).answer == row.answers.nth(i))))
  run diskReadAndAllHeadsExceptionsTest = reset(0).expect(
    Set("idle", "round", "orphan").forall(k => disruption({ ...base, disk: "not-read" }, k).answer == "read")
    and disruption({ ...base, disk: "dirty", breaking: true }, "round").answer == "allow"
    and disruption({ ...base, disk: "dirty", breaking: true, allHeads: true }, "round").answer == "hold")
  run reportFreshnessAndLaunchIdentityTest = reset(0).expect(
    work({ ...role(1), reportAt: 3, turnAt: 3 }) == "settled"
    and work({ ...role(1), reportAt: 2, turnAt: 3 }) == "unknown"
    and work({ ...role(1), reportAt: 4, generation: 2, reportGeneration: 1 }) == "unknown"
    and disruption({ ...base, roles: List({ ...role(1), running: true, generation: 2, reportGeneration: 1 }) }, "pause").answer == "allow")
  run capacityBoundaryAndAllThreeExclusionsTest = reset(0).expect(
    not(waitsForRoom({ ...capacity, phase: "Pending", scheduled: "False", reason: "Unschedulable", now: 120 }))
    and waitsForRoom({ ...capacity, phase: "Pending", scheduled: "False", reason: "Unschedulable", now: 121 })
    and waitsForRoom({ ...capacity, phase: "Pending", scheduled: "False", reason: "Unschedulable", now: 121, transition: -1 })
    and not(waitsForRoom({ ...capacity, phase: "Pending", scheduled: "False", reason: "Other", now: 121 }))
    and not(waitsForRoom({ ...capacity, phase: "Pending", scheduled: "False", reason: "Unschedulable", now: 121, missingClaim: true }))
    and not(waitsForRoom({ ...capacity, phase: "Pending", scheduled: "False", reason: "Unschedulable", now: 121, unbound: true }))
    and not(waitsForRoom({ ...capacity, phase: "Pending", scheduled: "False", reason: "Unschedulable", now: 121, rwop: true }))
    and not(waitsForRoom({ ...capacity, phase: "Pending", scheduled: "False", reason: "Unschedulable", now: 121, ownProject: false })))
  run idleReleaseEveryRefusalInSourceOrderTest = reset(0).expect(
    idleRelease(idleView).roles == List(1, 2)
    and idleRelease({ ...idleView, found: false }).reason == "no-pod"
    and idleRelease({ ...idleView, releasing: true }).reason == "releasing"
    and idleRelease({ ...idleView, workflow: false }).reason == "tree"
    and idleRelease({ ...idleView, paused: true }).reason == "paused"
    and idleRelease({ ...idleView, pauseHeld: true }).reason == "pause-held"
    and idleRelease({ ...idleView, awaiting: true }).reason == "person"
    and idleRelease({ ...idleView, roles: List() }).reason == "no-live-claim"
    and idleRelease({ ...idleView, imageRead: false }).reason == "image"
    and idleRelease({ ...idleView, repositoryMoved: true }).reason == "repository"
    and idleRelease({ ...idleView, roles: List({ ...role(1), round: 101 }) }).reason == "round"
    and idleRelease({ ...idleView, roles: List({ ...role(1), state: "launching" }) }).reason == "turn"
    and idleRelease({ ...idleView, waiting: true }).reason == "delivery"
    and idleRelease({ ...idleView, roles: List({ ...role(1), reportAt: -1 }) }).reason == "session-work"
    and idleRelease({ ...idleView, roles: List({ ...role(1), reminder: true }) }).reason == "reminder"
    and idleRelease({ ...idleView, quiet: false }).reason == "not-idle"
    and idleRelease({ ...idleView, declineStands: true, decline: "unread" }).reason == "unread"
    and idleRelease({ ...idleView, declineStands: true, decline: "work" }).reason == "work")
  pure val child = { ...idleView, leftChild: true, workflow: false, isRoot: false }
  pure val emptyChild = { ...child, roles: List({ ...role(1), live: false, state: "retired", hasProcess: false }) }
  run leftCloseNoopAndReadBranchesTest = reset(0).expect(
    leftClose({ ...child, checkQueued: true }).reason == "releasing"
    and leftClose({ ...child, roleStop: true }).reason == "tree"
    and leftClose({ ...child, look: true }).reason == "tree"
    and leftClose({ ...child, retro: true }).reason == "tree"
    and leftClose({ ...emptyChild, issueStop: true }).reason == "tree"
    and leftClose({ ...child, roles: List({ ...role(1), live: false, hasProcess: true }) }).reason == "process"
    and leftClose({ ...child, roles: List({ ...role(1), suspension: true }) }).reason == "suspension"
    and leftClose({ ...child, quiet: false }).reason == "not-idle"
    and leftClose({ ...child, declineStands: true, decline: "unread" }).reason == "unread"
    and leftClose(emptyChild).read
    and leftAfterCheck({ ...child, newestTurn: 2 }, 1).reason == "not-idle"
    and leftAfterCheck({ ...child, newestTurn: 1 }, 1).act == "close")
  pure val unused = { ...idleView, roles: emptyChild.roles }
  run unownedReleaseEveryRefusalAndKeptDiskTest = reset(0).expect(
    unownedRelease({ ...unused, found: false }).reason == "no-claim"
    and unownedRelease({ ...unused, roles: List() }).reason == "no-claim"
    and unownedRelease(idleView).reason == "claim-live"
    and unownedRelease({ ...unused, releasing: true }).reason == "releasing"
    and unownedRelease({ ...unused, workflow: false }).reason == "tree"
    and unownedRelease({ ...unused, sandbox: false }).reason == "sandbox-gone"
    and unownedRelease({ ...unused, roles: List({ ...role(1), live: false }) }).reason == "process"
    and unownedRelease({ ...unused, pauseHeld: true }).reason == "pause-held"
    and unownedRelease({ ...unused, pauseHeld: true, pauseUnused: true }).act == "release"
    and unownedRelease({ ...unused, roles: List({ ...role(1), live: false, hasProcess: false, suspension: true }) }).reason == "suspension"
    and unownedRelease({ ...unused, waiting: true }).reason == "delivery"
    and unownedRelease({ ...unused, quiet: false }).reason == "not-idle"
    and unownedRelease({ ...unused, unpushedStands: true }).reason == "unowned-work"
    and unownedRelease({ ...unused, decline: "unread", declineStands: true }).reason == "unowned-unread"
    and unownedRelease({ ...unused, paused: true }).reason == "paused"
    and unownedRelease(unused).read and not(unownedRelease({ ...unused, keptVolume: true }).read))
  run launchDecisionEveryOriginAndRefusalTest = reset(0).expect(
    launchDecision(launchView).answer == "keep"
    and launchDecision({ ...launchView, live: false }).reason == "not-live"
    and launchDecision({ ...launchView, stuck: true }).reason == "not-live"
    and launchDecision({ ...launchView, replacement: "volume" }).reason == "disk-shape"
    and launchDecision({ ...launchView, replacement: "volume", shapeDrift: true }).answer == "keep"
    and launchDecision({ ...launchView, moved: true }).reason == "fixed-facet"
    and launchDecision({ ...launchView, covered: false, account: true }).answer == "replace"
    and launchDecision({ ...launchView, covered: false, shapeDrift: true }).answer == "replace"
    and launchDecision({ ...launchView, covered: false, installing: true, shapeDrift: true }).answer == "keep"
    and launchDecision({ ...launchView, covered: false, installing: true, image: true }).answer == "replace"
    and launchDecision({ ...launchView, binding: "missing" }).reason == "binding"
    and launchDecision({ ...launchView, binding: "error" }).answer == "error"
    and launchDecision({ ...launchView, binding: "old", olderTargetGone: true }).answer == "keep"
    and launchDecision({ ...launchView, binding: "old", olderTargetGone: false }).answer == "replace"
    and launchDecision({ ...launchView, roundEnds: true }).round
    and launchDecision({ ...launchView, lacks: true }).answer == "wait"
    and launchDecision({ ...launchView, templateRead: false }).reason == "template"
    and launchDecision({ ...launchView, reviewerFloor: false }).answer == "wait"
    and launchDecision({ ...launchView, storeMoved: true }).answer == "wait"
    and launchDecision({ ...launchView, credential: false }).answer == "wait"
    and launchDecision({ ...launchView, resumeValid: false }).answer == "error")
  run disabledAndNoopBranchesKeepEveryHoldTest = reset(0)
    .expect(not(enabled(s, "end-turn")) and not(enabled(s, "answer")) and not(enabled(s, "ask-pause")))
    .then(take("decide-stop")).then(take("late-ask")).then(take("late-end")).then(take("finish-act"))
    .expect(s == initial and broken == Set())
  run duplicateAskKeepsFirstTimestampTest = reset(0).then(take("running")).then(take("pause"))
    .then(take("ask-pause")).then(take("tick")).then(take("ask-pause"))
    .expect(s.stop.asked == 0 and broken == Set())
  run splitUnreadGoneAndDrainingBranchesTest = reset(0).then(take("breaking-drift"))
    .then(take("split-pods")).then(take("sweep")).expect(s.round.id == 0 and broken == Set())
    .then(take("one-pod")).then(take("pod-unread")).then(take("sweep")).expect(s.round.id == 0 and broken == Set())
    .then(take("pod-read")).then(take("draining-drift")).then(take("sweep")).expect(s.round.id == 0 and broken == Set())
    .then(take("breaking-drift")).then(take("sweep")).then(take("pod-gone")).then(take("sweep"))
    .expect(s.round.id == 0 and broken == Set())
  run stoppedAndRetiredClaimsEndTheirPauseRowsWithoutAnotherStopTest = reset(0)
    .then(take("direct")).then(take("direct")).then(take("pause")).then(take("ask-pause")).then(take("decide-stop"))
    .expect(s.stopped == 1 and s.stop.end == "taken_over" and broken == Set())
    .then(reset(0)).then(take("retire-roles")).then(take("pause")).then(take("ask-pause")).then(take("decide-stop"))
    .expect(s.stopped == 0 and s.stop.end == "failed" and broken == Set())
  run noOwnerAndExhaustedLimitsOpenNothingTest = reset(0)
    .then(take("breaking-drift")).then(take("no-owner")).then(take("sweep"))
    .expect(s.round.id == 0 and broken == Set())
    .then(take("one-pod")).then(take("limit-zero")).then(take("sweep"))
    .expect(s.round.id == 0 and broken == Set())
  run oldGenerationAndOlderActivityReportsAreNoopsTest = reset(0)
    .then(take("running")).then(take("tick")).then(take("old-launch-report")).then(take("stale-report"))
    .expect(s.roles.nth(0).running and s.roles.nth(0).reportAt == 0 and broken == Set())
  pure val changedDiagnosticInput = { ...initial, hang: { ...noHang,
    facts: { ...diagnosticFacts, node: "node-b", cpu: 42, memory: 1024, execNeighbour: "refused" } } }
  run diagnosticValuesAreCopiedRatherThanFilledWithConstantsTest = reset(0).expect(
    diagnose(changedDiagnosticInput).hang.diagnostics.node == "node-b"
    and diagnose(changedDiagnosticInput).hang.diagnostics.cpu == 42
    and diagnose(changedDiagnosticInput).hang.diagnostics.execNeighbour == "refused"
    and monitor(changedDiagnosticInput, "diagnose", diagnose(changedDiagnosticInput)) == Set())
  run aHungPodsDiagnosisCannotDeleteAControllerRemakeTest = reset(0)
    .then(take("five-minutes")).then(take("detect-hang")).then(take("diagnose")).then(take("remake-pod"))
    .expect(s.pod == 2 and not(enabled(s, "replace-hung")) and broken == Set())
  run anOldRoundNeverReplacesTheControllerRemadePodTest = reset(0)
    .then(take("breaking-drift")).then(take("sweep")).then(take("remake-pod")).then(take("half-hour"))
    .then(take("end-round")).expect(s.pod == 2 and s.replacements == 0 and s.round.id == 101 and broken == Set())
    .then(take("sweep")).expect(s.pod == 2 and s.round.id == 0 and s.replacements == 0 and broken == Set())
  run aRemadePodStartsItsOwnRoomHoldTest = reset(0)
    .then(take("breaking-drift")).then(take("room-on")).then(take("sweep")).then(take("three-hours"))
    .then(take("remake-pod")).then(take("sweep"))
    .expect(s.pod == 2 and s.round.id == 0 and s.round.heldFor == 0 and s.round.heldAt == 10800 and broken == Set())
  run eachOpeningLimitCanRefuseIndependentlyTest = reset(0)
    .then(take("slots-full")).then(take("breaking-drift")).then(take("sweep"))
    .expect(s.round.id == 0 and s.minuteBudget == 2 and broken == Set())
    .then(reset(0)).then(take("minute-empty")).then(take("breaking-drift")).then(take("sweep"))
    .expect(s.round.id == 0 and s.openSlots == 2 and broken == Set())
    .then(take("five-minutes")).then(take("sweep"))
    .expect(s.round.id == 101 and s.openSlots == 1 and s.minuteBudget == 1 and broken == Set())
  run withdrawalReleasesItsSlotWithoutSpendingAnotherMinuteOpeningTest = reset(0)
    .then(take("breaking-drift")).then(take("sweep")).then(take("room-on")).then(take("half-hour")).then(take("sweep"))
    .expect(s.round.id == 0 and s.openSlots == 2 and s.minuteBudget == 2 and s.charged == 1 and broken == Set())
  run anOpenRoundIsRepostedEvenWhenBothLimitsAreExhaustedTest = reset(0)
    .then(take("breaking-drift")).then(take("sweep")).then(take("limit-zero")).then(take("sweep"))
    .expect(s.round.id == 101 and s.charged == 1 and broken == Set())
  run aRefusedRuntimeCallKeepsItsPreCallRecordWithoutClaimingTheActTest = reset(0)
    .then(take("runtime-refused")).then(take("orphan"))
    .expect(s.pod == 1 and s.recordedAct == 1 and not(s.actTaken) and broken == Set())
}
