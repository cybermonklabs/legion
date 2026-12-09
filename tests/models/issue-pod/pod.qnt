module pod_model {
  const PODS: int
  const ROUNDS: int
  const EVENTS_BOUND: int
  import pod_protocol(MAX_PODS = PODS, MAX_ROUNDS = ROUNDS, HORIZON = EVENTS_BOUND).* from "./protocol"
  import pod_scenarios.* from "./scenarios"
  action init = {
    nondet pick = 0.to(2 * SCRIPTS.length() - 1).oneOf()
    reset(if (pick < SCRIPTS.length()) pick else 0)
  }
  action step = {
    nondet e = (if (pc >= EVENTS_BOUND) Set("stutter")
      else if (scenario == 0) EVENTS.union(IDLE_INPUTS).union(Set("retire-roles")).filter(x => enabled(s, x))
      else if (pc < SCRIPTS.nth(scenario).length()) Set(SCRIPTS.nth(scenario).nth(pc))
      else Set("stutter")).oneOf()
    take(e)
  }
  invariant noVoluntaryStopWithoutThePermit = not(broken.contains("noVoluntaryStopWithoutThePermit"))
  invariant eachStopFollowsItsRow = not(broken.contains("eachStopFollowsItsRow"))
  invariant pauseStopHeldByRunningWork = not(broken.contains("pauseStopHeldByRunningWork"))
  invariant pauseStopAtItsBound = not(broken.contains("pauseStopAtItsBound"))
  invariant pauseCauseNamesItsPause = not(broken.contains("pauseCauseNamesItsPause"))
  invariant aStopKeepsItsFirstAsk = not(broken.contains("aStopKeepsItsFirstAsk"))
  invariant resumeCancelsAHeldPauseStop = not(broken.contains("resumeCancelsAHeldPauseStop"))
  invariant requestedStopsReadNoDisk = not(broken.contains("requestedStopsReadNoDisk"))
  invariant noRoundOpensWhileAPodWaitsForRoom = not(broken.contains("noRoundOpensWhileAPodWaitsForRoom"))
  invariant aRoundAtItsEndIsWithdrawnWhileAPodWaits = not(broken.contains("aRoundAtItsEndIsWithdrawnWhileAPodWaits"))
  invariant theWaitForRoomEndsAtThreeHours = not(broken.contains("theWaitForRoomEndsAtThreeHours"))
  invariant roomHoldsAreDurableUnchargedAndExcludePause = not(broken.contains("roomHoldsAreDurableUnchargedAndExcludePause"))
  invariant aWithdrawnRoundCannotAffectTheNext = not(broken.contains("aWithdrawnRoundCannotAffectTheNext"))
  invariant aRoundsEndSendsItsHeldTask = not(broken.contains("aRoundsEndSendsItsHeldTask"))
  invariant aRoundEndsAtTheEndItsAskNamed = not(broken.contains("aRoundEndsAtTheEndItsAskNamed"))
  invariant legacyRoundsKeepTodaysGraceReading = not(broken.contains("legacyRoundsKeepTodaysGraceReading"))
  invariant roundsReadWorkAndKeepDirtyDisks = not(broken.contains("roundsReadWorkAndKeepDirtyDisks"))
  invariant aNewTurnVoidsTheWorkspaceRead = not(broken.contains("aNewTurnVoidsTheWorkspaceRead"))
  invariant aReplacementIsRecordedBeforeItActs = not(broken.contains("aReplacementIsRecordedBeforeItActs"))
  invariant aLaunchKeepsTheReadyPodItsSandboxMade = not(broken.contains("aLaunchKeepsTheReadyPodItsSandboxMade"))
  invariant aLaunchWaitsUnchargedForItsSibling = not(broken.contains("aLaunchWaitsUnchargedForItsSibling"))
  invariant aHeldLaunchTellsOnceAtThirtyMinutes = not(broken.contains("aHeldLaunchTellsOnceAtThirtyMinutes"))
  invariant aFailedBindingReadLeavesThePod = not(broken.contains("aFailedBindingReadLeavesThePod"))
  invariant aHungPodIsReplacedAfterFiveMinutes = not(broken.contains("aHungPodIsReplacedAfterFiveMinutes"))
  invariant aHangRecordsWhatItDestroys = not(broken.contains("aHangRecordsWhatItDestroys"))
  invariant aSecondHangSuspends = not(broken.contains("aSecondHangSuspends"))
  invariant hungRecoveryKeepsEachSession = not(broken.contains("hungRecoveryKeepsEachSession"))
  invariant aNewerHelloClosesBeforeItBinds = not(broken.contains("aNewerHelloClosesBeforeItBinds"))
  invariant aSameGenerationHelloIsRefused = not(broken.contains("aSameGenerationHelloIsRefused"))
  invariant testServicesOutliveARolesReplacement = not(broken.contains("testServicesOutliveARolesReplacement"))
  invariant testNATSRestartsWithinTenSeconds = not(broken.contains("testNATSRestartsWithinTenSeconds"))
  invariant testBinariesTakeTurnsOnOneServer = not(broken.contains("testBinariesTakeTurnsOnOneServer"))
  invariant testServiceEnvironmentNamesItsLauncher = not(broken.contains("testServiceEnvironmentNamesItsLauncher"))
  invariant aChangedKeyIsDrift = not(broken.contains("aChangedKeyIsDrift"))
  invariant contentDriftDrainsWithoutOpeningARound = not(broken.contains("contentDriftDrainsWithoutOpeningARound"))
  invariant aStaleCompletionIsRefusedBeforeItsBody = not(broken.contains("aStaleCompletionIsRefusedBeforeItsBody"))
  invariant everyGateDecisionAndStopIsRecorded = not(broken.contains("everyGateDecisionAndStopIsRecorded"))
  invariant idlePolicyKeepsItsRefusals = not(broken.contains("idlePolicyKeepsItsRefusals"))

  observation aPermittedStopRuns = last == "direct" and s.stopped > 0 and s.permit.kind == "direct"
  observation aDirectStopIgnoresRunningWork = last == "direct" and s.stopped > 0 and s.roles.nth(0).running
  observation aPauseWaitsForASubagent = last == "decide-stop" and s.stop.active and s.stop.kind == "pause" and s.stop.waitedKinds.contains("subagent")
  observation aPauseWaitsForABackgroundJob = last == "decide-stop" and s.stop.active and s.stop.waitedKinds.contains("async-job")
  observation aPauseBoundOwesALaunch = last == "decide-stop" and s.stop.end == "stopped" and s.stop.bounded and s.stop.owed
  observation theNextTurnEndsAPauseWait = last == "decide-stop" and s.stop.end == "stopped" and s.stop.next and not(s.stop.bounded)
  observation aPausedProcessNamesPauseThree = s.stop.end == "stopped" and s.stop.pause == 3 and s.stop.cause == "pause"
  observation aRestartKeepsTheStopAsk = last == "restart" and s.stop.active and s.now > s.stop.asked
  observation aResumeDropsTheStop = last == "resume" and s.stop.end == "cancelled" and not(s.stop.active)
  observation aLeaveStopsWithoutADiskRead = last == "decide-stop" and s.stop.kind == "leave" and s.stop.end == "stopped" and s.architect == 1
  observation roomPreventsAnOpening = last == "sweep" and s.round.id == 0 and s.round.heldAt >= 0 and s.charged == 0
  observation roomWithdrawsARound = s.round.withdrawn != 0 and s.round.id == 0 and s.pod == 1
  observation roomBoundAllowsAnOpening = last == "sweep" and s.round.id != 0 and s.round.heldFor == 10800
  observation aPauseExcludesRoomTime = last == "three-hours" and s.paused and s.round.heldAt >= 0 and s.round.heldFor == 300
  observation aFreshRoundIgnoresOldMessages = last == "late-end" and s.round.id == 102 and not(s.roles.nth(0).answered) and s.round.published != s.round.old
  observation aWithdrawnRoundsTaskIsSent = s.round.withdrawn != 0 and s.roles.nth(0).pending and s.roles.nth(0).delivered
  observation aShorterGraceKeepsTheNamedEnd = last == "sweep" and s.grace == 600 and s.round.fixed and s.round.end == 1800 and s.round.askEnd == 1800
  observation aLegacyRoundReadsTheNewGrace = last == "sweep" and not(s.round.fixed) and s.round.end == 600 and s.round.askEnd == 1800
  observation aDirtyRoundDiskIsKept = last == "sweep" and s.drift == "waiting" and s.disk == "dirty" and s.round.id != 0 and s.now >= 1800 and s.pod == 1
  observation aTurnAfterTheReadKeepsThePod = last == "sweep" and s.diskAt >= 0 and s.roles.nth(0).turnAt > s.diskAt and s.now >= 1800 and s.pod == 1
  observation aRecordedSuspensionFinishesAfterRestart = last == "finish-act" and s.recordedAct == 1 and s.actTaken and s.pod == 2
  observation aRemadePodIsKeptBeforeHello = last == "launch" and s.launch.binding == "old" and s.lastLaunch == "keep" and s.pod == 2
  observation aSiblingHoldsALaunch = last == "launch" and s.lastLaunch == "held" and s.roles.nth(1).running and s.launchCharge == 1
  observation aLaunchTellsOnceAfterThirtyMinutes = last == "launch" and s.launchTold and s.architect == 1 and s.now >= 1800
  observation aBindingReadErrorKeepsThePod = last == "launch" and s.lastLaunch == "error" and s.pod == 1
  observation aHungPodIsReplaced = last == "replace-hung" and s.hang.deletes == 1 and s.pod == 2 and s.hang.lastHang == 300
  observation aFailedCommentKeepsTheDiagnosticRecord = last == "replace-hung" and s.hang.noticeRecord.pod == 1 and s.hang.noticeRecord.node == "node-a" and s.hang.metrics == "metrics-404" and s.hang.grace == 0
  observation aSecondHangSuspendsEveryRole = last == "replace-hung" and s.hang.deletes == 2 and s.hang.suspended and s.hang.relaunches == 2
  observation aHungReplacementKeepsBothSessions = last == "replace-hung" and s.roles.nth(0).session == 1 and s.roles.nth(1).session == 2 and s.hang.deletes > 0
  observation aNewHelloDisplacesTheOldConnection = last == "worker-hello" and s.hang.boundConnection == 2 and s.hang.oldConnection == 1 and s.hang.streamEvents == List("Closed", "Hello")
  observation aDuplicateHelloIsRefused = last == "worker-hello" and s.hang.boundConnection == 1 and s.hang.refusal != ""
  observation bothTestServicesSurviveARole = last == "role-replace" and s.services.pg and s.services.nats and s.services.identity == 1
  observation aKilledNATSIsServingAgain = last == "ten-seconds" and s.services.nats and s.services.downAt == 0 and s.services.identity == 1
  observation aSecondBinaryWaitsForTheLock = last == "lock-second" and s.services.lock == 0
  observation aLauncherGivesItsServiceAddresses = last == "services-on" and s.services.envPG and s.services.envNATS
  observation aChangedMountedKeyDrifts = last == "drift-sweep" and s.keys.reasons == Set("ConfigMap/config:key", "Secret/secret:key")
  observation changedKeysOpenNoRoundAndCostOneReadEach = last == "drift-sweep" and s.keys.reasons.size() == 2 and s.round.id == 0 and s.drift == "none" and s.keys.readCalls == 2
  observation anOldContractBodyIsStale = last == "completion" and s.stale and s.unknownField and s.completion == 409 and s.roles.nth(0).turn
  observation aDecisionHasItsLogAndEndedProcess = last == "direct" and s.logs == 1 and s.lastEndedPod == 1 and s.lastEndedGeneration == 1
  observation aMissingPodIsNotReleased = last == "idle" and not(s.idle.found) and s.idleDecision.reason == "no-pod" and s.pod == 1
}
