module protocol {
  import protocol_state.* from "./protocol_state"
  import protocol_stop.* from "./protocol_stop"
  import protocol_reaper.* from "./protocol_reaper"
  import protocol_gateway.* from "./protocol_gateway"
  import protocol_driver.* from "./protocol_driver"
  import protocol_executor.* from "./protocol_executor"
  export protocol_state.*
  export protocol_stop.*
  export protocol_reaper.*
  export protocol_gateway.*
  export protocol_driver.*
  export protocol_executor.*





  action init = all {
    pending' = Set(), toAck' = Set(), acked' = Set(), sends' = DELIVERIES.mapBy(_ => 0), cancelSent' = false,
    leaseEpoch' = 0, leaseLive' = false,
    drvEpoch' = DRIVERS.mapBy(_ => 0), drvPhase' = DRIVERS.mapBy(_ => "idle"),
    drvSent' = DRIVERS.mapBy(_ => Set()), drvKilled' = DRIVERS.mapBy(_ => Set()), drvMissing' = DRIVERS.mapBy(_ => Set()),
    inbox' = Set(), busyCall' = "", busyEpoch' = 0, newest' = 0, records' = CALLS.mapBy(_ => "none"),
    keptProofs' = Set(),
    inputs' = DELIVERIES.mapBy(_ => 0), unseen' = false,
    turns' = 0, turnOver' = false, cancelAsked' = false, cancelledTurns' = Set(),
    planTurn' = CALLS.mapBy(_ => 0), replyNo' = CALLS.mapBy(_ => 0),
    plannedBefore' = CALLS.mapBy(_ => Set()), doneBefore' = CALLS.mapBy(_ => Set()), plans' = 0,
    startEpoch' = CALLS.mapBy(_ => 0), startCancelled' = Set(),
    results' = CALLS.mapBy(_ => 0), statuses' = CALLS.mapBy(_ => Set()),
    unreachableSettled' = Set(),
    maxEpoch' = 0, unfenced' = false,
    checkpointed' = false, coveredReplies' = Set(), coveredResults' = Set(),
    crashes' = 0,
    reconciledAt' = CALLS.mapBy(_ => 0), starts' = CALLS.mapBy(_ => 0),
    startedAfterOutcome' = false, startedAfterNewer' = false, startedAfterCancel' = false,
    dupSeen' = Set(),
    pendingStops' = Set(), stopCount' = 0, stopCut' = 0, childrenDone' = false, completing' = false,
    waitingInputs' = Set(), stopInputs' = Set(), settlingInputs' = Set(), settledInputs' = Set(), consumedInputs' = Set(),
    retryNeeded' = false, refusedBefore' = false, completedAfterRefusal' = false,
    stoppedOnce' = false, continuedAfterCompletion' = false, badTurnAfterCut' = false,
    stopCancelledTurns' = Set(), completedWithFence' = false, fenceClosedCalls' = Set(), oldReportRedelivered' = false,
    sentAttempts' = Set(), pendingAttempts' = Set(), modelCharges' = Set(), badModelAfterStop' = false,
    currentInc' = 1, gen' = INCARNATIONS.mapBy(_ => 0), reaperAlive' = INCARNATIONS.mapBy(_ => false),
    lastStart' = INCARNATIONS.mapBy(_ => 0), usedGenerations' = Set(), lost' = Set(),
    reportsSent' = Set(), reportsDelivered' = Set(), fenced' = Set(),
    callInc' = CALLS.mapBy(_ => 0), callGeneration' = CALLS.mapBy(_ => 0),
    callInstance' = CALLS.mapBy(_ => 0), physicalLive' = Set(),
    instance' = INCARNATIONS.mapBy(_ => 1), retired' = Set(),
    retirements' = Set(),
    cgroupKilled' = Set(), cgroupEmpty' = Set(), cgroupSent' = Set(), cgroupAccepted' = Set(), badStopComplete' = false, badRetiredStart' = false,
    reservedLaunch' = Set(), claimedLaunch' = Set(), closedLaunch' = Set(), dupLaunch' = Set(),
    badLaunch' = false, badDrain' = false, drainIssued' = Set(),
    lastReserve' = INCARNATIONS.mapBy(_ => 0), drainCovers' = INCARNATIONS.mapBy(_ => 0),
    settledThrough' = INCARNATIONS.mapBy(_ => 0), settledBasis' = INCARNATIONS.mapBy(_ => ""),
    pendingDeath' = Set(),
    rowSeq' = 0, genStarts' = Set(),
    ticketEvents' = Set(), reaperDrains' = Set(), drainedGenerations' = Set(),
  }

  action gatewayStep = any {
    nondet u = DELIVERIES.oneOf()
    any { clientSend(u), gwCommit(u), gwAck(u) },
    gwCancel,
  }

  action driverStep =
    nondet d = DRIVERS.oneOf()
    any {
      acquire(d),
      markMayHaveRun(d),
      startTurn(d),
      reply(d),
      applyCancel(d),
      compact(d),
      nondet c = CALLS.oneOf()
      any { sendRun(d, c), sendKill(d, c), settleLostRun(d, c) },
      resendReconcile(d),
      driverFenced(d),
    }

  action executorStep = any {
    all {
      inbox != Set(),
      nondet cmd = inbox.oneOf()
      any { exRun(cmd), exRunOpensOnly(cmd), exReconcile(cmd), exReconcileFails(cmd), exKill(cmd) },
    },
    exStart,
    exReleaseFails,
    all {
      reservedLaunch != Set(),
      inbox != Set(),
      nondet t = reservedLaunch.oneOf()
      nondet cmd = inbox.oneOf()
      keepNoForkProof(t, cmd),
    },
    all {
      unfinishedStarted != Set(),
      nondet call = unfinishedStarted.oneOf()
      nondet d = DRIVERS.oneOf()
      nondet cause = UNREACHABLE_CAUSES.oneOf()
      settleUnreachable(d, call, cause),
    },
    nondet c = CALLS.oneOf()
    any { procExit(c), exCollect(c), exForget(c), keepGateProof(c), exResumeProof(c) },
  }

  action stopDriverStep =
    nondet d = DRIVERS.oneOf()
    nondet c = CALLS.oneOf()
    nondet k = REQUESTS.oneOf()
    any { cancelForStop(d), cancelUnstartedForStop(d, c), tryComplete(d), completeStop(d, k), retryStops(d) }
  action stopStep = any { stopRequest, childrenComplete, childrenBlock, completeRefused, stopDriverStep }
  action reaperStep =
    nondet i = INCARNATIONS.oneOf()
    nondet d = DRIVERS.oneOf()
    nondet k = REQUESTS.union(Set(0)).oneOf()
    any {
      reaperDies(i), processesLost(i), endProcesses(i), endIdleGeneration(i), confirmReaperDrained(i, k),
      deliverReport, deliverDrainedReport, cgroupRetired(i, k), confirmDrained(i, k), settleEvidence(i),
      cgroupKill(i, k), cgroupObserveEmpty(i, k), cgroupEnded(i, k), deliverCgroupReport, fenceExecutor(d, i),
    }

  action launchStep = any {
    nondet c = CALLS.union(Set("", HELPER)).oneOf()
    reserveLaunch(c),
    all {
      reservedLaunch != Set(),
      nondet t = reservedLaunch.oneOf()
      nondet leaf = 1.to(4).oneOf()
      any {
        all { not(dupLaunch.contains(t)), dupReserveLaunch(t) },
        claimLaunch(t), handoffLaunch(t), adoptHandoff(t), abortLaunch(t), closeExecFailed(t, leaf),
      },
    },
  }

  action modelStep =
    nondet d = DRIVERS.oneOf()
    nondet a = MODEL_ATTEMPTS.oneOf()
    nondet usage = 0.to(2).oneOf()
    nondet metered = Bool.oneOf()
    nondet estimated = Bool.oneOf()
    any { sendModel(d, a), finishStoppedAttempt(d, a, usage, metered, estimated) }
  action progress = any { gatewayStep, driverStep, executorStep, expireOrphan, stopStep, reaperStep, modelStep, launchStep }


  action runCrash = all {
    inbox != Set(),
    nondet cmd = inbox.oneOf()
    nondet dropped = runCrashPicks(cmd).oneOf()
    exRunCrash(cmd, dropped),
  }

  action driverFault =
    nondet d = DRIVERS.oneOf()
    any { pause(d), driverCrash(d) }

  action toolwrapFault =
    nondet c = CALLS.oneOf()
    any { toolwrapGateClosed(c), toolwrapDie(c) }

  action fault = any { gwCrash, driverFault, exCrash, runCrash, machineLost, toolwrapFault }

  action faultWeighted = any { gwCrash, driverFault, exCrash, exCrash, runCrash, machineLost, toolwrapFault }

  action stepOnce = any { progress, fault }

  action stepWeighted = any { progress, progress, progress, progress, progress, progress, progress, faultWeighted }


  val NoLostInput = DELIVERIES.forall(u => inputs.get(u) <= 1 and (acked.contains(u) implies inputs.get(u) == 1)) and
    DELIVERIES.filter(u => inputs.get(u) == 1).subseteq(waitingInputs.union(settlingInputs).union(settledInputs).union(consumedInputs))

  val OneResultPerCall = CALLS.forall(c => results.get(c) <= 1)

  val NoStartAfterResult = not(startedAfterOutcome)
  val NoSecondStart = CALLS.forall(c => starts.get(c) <= 1) and NoStartAfterResult

  val FencedWrites = not(unfenced)

  val CheckpointKeepsPairs = coveredReplies.subseteq(coveredResults)

  val MayHaveRunOnlyWithoutRecord = CALLS.forall(c => statuses.get(c).contains("may_have_run") implies
    ((startedIn(c) or unreachableSettled.contains(c)) and (records.get(c) == "none" or unreachableSettled.contains(c))))

  val NoStartAfterNewerReconcile = not(startedAfterNewer)

  val NoStartAfterCancel = not(startedAfterCancel)

  val NotStartedOnlyWithoutStart = CALLS.forall(c => statuses.get(c).contains("not_started") implies starts.get(c) == 0)

  val NoTurnFromInputAfterStop = not(badTurnAfterCut or badModelAfterStop)
  val ChargesOnce = MODEL_ATTEMPTS.forall(a => modelCharges.filter(c => c.attempt == a).size() <= 1) and
    modelCharges.forall(c => sentAttempts.contains(c.attempt) and c.usage > 0)

  val NoLiveProcessAtStopComplete = not(badStopComplete)
  val NoStartInRetiredInstance = not(badRetiredStart)
  val GenerationAdmissionFollowsEvidence = INCARNATIONS.forall(i => {
    val g = gen.get(i)
    if (g == 0) nextGeneration(i) == 1 and nextGenerationAllowed(i)
    else if (generationLost(i)) nextGeneration(i) == g + 1 and nextGenerationAllowed(i)
    else if (generationDrained(i)) nextGeneration(i) == g + 1
    else nextGeneration(i) == g and (canSpawn(i) implies reaperAlive.get(i))
  })
  // A lost generation can still owe evidence. A successor admitted on discharge or a drain
  // leaves no actual tool running in the predecessor, even if the old reaper is still tracked.
  val NoToolLeftByDischargedGeneration = physicalLive.forall(p =>
    (CALLS.contains(p.call) and p.generation < gen.get(p.inc)) implies
      lost.contains({ inc: p.inc, generation: p.generation, instance: p.instance }))
  val FenceClosesOpenCalls = CALLS.forall(c =>
    (fenced.contains(callInc.get(c)) and planned(c)) implies finished(c))

  // Every process the model knows of came from a fork right that one launcher consumed once.
  val NoUnticketedFork = physicalLive.subseteq(claimedLaunch)

  // No admission after the seal, and no second right from one reservation.
  val NoLaunchAfterSeal = not(badLaunch)

  // No drain challenge while a fork right is open, and no empty observation that predates one.
  val NoUnchallengedDrain = not(badDrain)

  // Every recorded empty observation was taken after the challenge that names it.
  val EmptyAfterChallenge = cgroupEmpty.subseteq(drainIssued)

  // Report identity. The map cutover keys each report by the identity of the challenge it answers
  // and moves the cutoff into a map, so it is sound only while one identity names one report. A
  // challenge is one `stop_drains` row: a reaper one is `{inc, generation, request}` and a group
  // one is `{inc, instance, request}`. Two members that agree on the identity and differ anywhere
  // else would be lost by the map.
  def sameReaperIdentity(a: ReaperReport, b: ReaperReport): bool =
    a.inc == b.inc and a.generation == b.generation and a.request == b.request
  def sameGroupIdentity(a: CgroupReport, b: CgroupReport): bool =
    a.inc == b.inc and a.instance == b.instance and a.request == b.request
  val ReportIdentityUnique = all {
    reportsSent.forall(a => reportsSent.forall(b => sameReaperIdentity(a, b) implies a == b)),
    reportsDelivered.subseteq(reportsSent),
    val groups = drainIssued.union(cgroupKilled).union(cgroupEmpty).union(cgroupSent).union(cgroupAccepted)
    groups.forall(a => groups.forall(b => sameGroupIdentity(a, b) implies a == b)),
  }

  val Holds = all {
    NoLostInput, OneResultPerCall, NoSecondStart, FencedWrites, CheckpointKeepsPairs,
    MayHaveRunOnlyWithoutRecord, NoStartAfterNewerReconcile, NoStartAfterCancel, NotStartedOnlyWithoutStart,
    NoTurnFromInputAfterStop, NoLiveProcessAtStopComplete, NoStartInRetiredInstance, FenceClosesOpenCalls, ChargesOnce,
    NoUnticketedFork, NoLaunchAfterSeal, NoUnchallengedDrain, EmptyAfterChallenge, ReportIdentityUnique,
    NoToolLeftByDischargedGeneration,
  }


  val InvGateway = all {
    toAck.forall(u => inputs.get(u) == 1),
    DELIVERIES.forall(u => sends.get(u) <= MAX_SENDS.get(u)),
  }

  val InvTurns = all {
    turns == 0 implies (not(turnOver) and not(cancelAsked)),
    cancelledTurns.forall(t => 1 <= t and t <= turns),
    cancelled(turns) implies turnOver,
  }

  val InvCalls = all {
    CALLS.forall(c => planTurn.get(c) <= turns),
    CALLS.forall(c => planned(c) iff replyNo.get(c) > 0),
    CALLS.forall(c => replyNo.get(c) <= plans),
    CALLS.forall(c => startedIn(c) implies planned(c)),
    CALLS.forall(c => finished(c) implies planned(c)),
    CALLS.forall(c => records.get(c) != "none" implies planned(c)),
    CALLS.forall(c => startEpoch.get(c) <= leaseEpoch),
    CALLS.forall(c => (results.get(c) == 0) iff (statuses.get(c) == Set())),
    CALLS.forall(c => starts.get(c) >= 1 implies startedIn(c)),
    CALLS.forall(c => (records.get(c) == "starting" or records.get(c) == "not_started") implies starts.get(c) == 0),
    CALLS.forall(c => statuses.get(c).contains("not_started") implies starts.get(c) == 0),
    CALLS.forall(c => statuses.get(c).contains("may_have_run") implies (startedIn(c) or unreachableSettled.contains(c))),
    unreachableSettled.forall(c => statuses.get(c).contains("may_have_run")),
    CALLS.forall(c => (records.get(c) == "running" or records.get(c) == "ok" or records.get(c) == "cancelled") implies starts.get(c) == 1),
    startCancelled == Set(),
    maxEpoch <= leaseEpoch,
    CALLS.forall(c => reconciledAt.get(c) <= leaseEpoch),
  }

  val InvDrivers = all {
    DRIVERS.forall(d => (drvPhase.get(d) == "idle") iff (drvEpoch.get(d) == 0)),
    DRIVERS.forall(d => drvEpoch.get(d) <= leaseEpoch),
    DRIVERS.forall(d => DRIVERS.forall(d2 => (d != d2 and drvEpoch.get(d) > 0) implies drvEpoch.get(d) != drvEpoch.get(d2))),
    DRIVERS.forall(d => drvSent.get(d).forall(c => planned(c))),
    DRIVERS.forall(d => drvKilled.get(d).forall(c => planned(c))),
    DRIVERS.forall(d => drvPhase.get(d) == "reconciled" implies drvMissing.get(d).forall(c => records.get(c) == "none" and startedIn(c))),
  }

  val InvInbox = all {
    inbox.forall(m => m.epoch >= 1 and m.epoch <= leaseEpoch),
    inbox.forall(m => m.kind == "reconcile" or planned(m.call)),
    inbox.forall(m => m.kind == "reconcile" implies m.calls.forall(c => startedIn(c))),
    inbox.forall(m => (m.kind == "run" and startedIn(m.call)) implies (m.epoch < startEpoch.get(m.call) and startEpoch.get(m.call) <= newest)),
    inbox.forall(m => inbox.forall(m2 => m.epoch == m2.epoch implies m.driver == m2.driver)),
    inbox.forall(m => DRIVERS.forall(d => drvEpoch.get(d) == m.epoch implies m.driver == d)),
    inbox.forall(m => drvEpoch.get(m.driver) == 0 or drvEpoch.get(m.driver) >= m.epoch),
    inbox.forall(m => (m.kind == "run" and drvEpoch.get(m.driver) == m.epoch) implies drvSent.get(m.driver).contains(m.call)),
    inbox.forall(m => (m.kind == "kill" and drvEpoch.get(m.driver) == m.epoch) implies drvKilled.get(m.driver).contains(m.call)),
  }

  val InvBusy = busyCall != "" implies all {
    records.get(busyCall) == "starting",
    startEpoch.get(busyCall) == busyEpoch,
    busyEpoch >= 1,
    not(finished(busyCall)),
    starts.get(busyCall) == 0,
    maxEpoch <= busyEpoch,
    reconciledAt.get(busyCall) <= busyEpoch,
    DRIVERS.forall(d => drvEpoch.get(d) > busyEpoch implies (drvPhase.get(d) == "idle" or drvPhase.get(d) == "reconciling")),
  }

  val InvSafety = all {
    acked.forall(u => inputs.get(u) == 1),
    CALLS.forall(c => statuses.get(c).contains("may_have_run") implies
      (records.get(c) == "none" or unreachableSettled.contains(c))),
    not(startedAfterOutcome),
    not(startedAfterNewer),
    not(startedAfterCancel),
    not(unfenced),
    coveredReplies.subseteq(coveredResults),
  }

  val InvStop = all {
    unseen iff waitingInputs != Set(),
    DELIVERIES.filter(u => inputs.get(u) == 1).subseteq(waitingInputs.union(settlingInputs).union(settledInputs).union(consumedInputs)),
    waitingInputs.intersect(settlingInputs) == Set(), waitingInputs.intersect(settledInputs) == Set(),
    waitingInputs.intersect(consumedInputs) == Set(), settlingInputs.intersect(settledInputs) == Set(),
    settlingInputs.intersect(consumedInputs) == Set(), settledInputs.intersect(consumedInputs) == Set(),
    stopInputs.subseteq(waitingInputs.union(settlingInputs)),
    settlingInputs.subseteq(stopInputs),
    stopPending implies stopCount > 0,
    stoppedOnce implies stopCount > 0,
    completedWithFence implies stoppedOnce,
    not(stopPending) implies (stopInputs == Set() and settlingInputs == Set() and not(completing) and not(retryNeeded)),
    completing implies (stopPending and not(retryNeeded)),
    not(completing) implies settlingInputs == Set(),
    pendingAttempts.subseteq(sentAttempts),
    pendingAttempts.forall(a => not(modelCharges.exists(c => c.attempt == a))),
    modelCharges.forall(c => sentAttempts.contains(c.attempt) and c.usage > 0),
    MODEL_ATTEMPTS.forall(a => modelCharges.filter(c => c.attempt == a).size() <= 1),
    not(badModelAfterStop),
    completedAfterRefusal implies stoppedOnce,
    continuedAfterCompletion implies stoppedOnce,
    stopCancelledTurns.subseteq(cancelledTurns),
    not(badTurnAfterCut),
  }

  val InvReaper = all {
    lost.subseteq(usedGenerations),
    reportsDelivered.subseteq(reportsSent),
    reportsSent.forall(r => physicalLive.forall(p => p.inc != r.inc or p.generation != r.generation)),
    reportsSent.forall(r => r.generation == gen.get(r.inc) implies not(reaperAlive.get(r.inc))),
    cgroupAccepted.subseteq(cgroupSent),
    cgroupEmpty.subseteq(cgroupKilled), cgroupSent.subseteq(cgroupEmpty),
    cgroupKilled.forall(r => physicalLive.forall(p => p.inc != r.inc or p.instance != r.instance)),
    usedGenerations.forall(g => g.generation <= gen.get(g.inc)),
    physicalLive.forall(p =>
      INCARNATIONS.contains(p.inc) and (p.call == "" or p.call == HELPER or CALLS.contains(p.call)) and
      usedGenerations.contains({ inc: p.inc, generation: p.generation, instance: p.instance }) and
      not(covered({ inc: p.inc, generation: p.generation, instance: p.instance }))),
    CALLS.forall(c => (fenced.contains(callInc.get(c)) and planned(c)) implies finished(c)),
    not(badStopComplete), not(badRetiredStart),
    claimedLaunch.subseteq(reservedLaunch),
    closedLaunch.subseteq(reservedLaunch),
    dupLaunch.subseteq(reservedLaunch),
    physicalLive.subseteq(claimedLaunch),
    keptProofs.subseteq(reservedLaunch),
    keptProofs.forall(t => CALLS.contains(t.call)),
    CALLS.forall(c => keptProofs.filter(t => t.call == c).size() <= 1),
    cgroupEmpty.subseteq(drainIssued),
    not(badLaunch), not(badDrain),
    reservedLaunch.forall(t => INCARNATIONS.contains(t.inc) and (t.call == "" or t.call == HELPER or CALLS.contains(t.call))),
    drainedGenerations.subseteq(usedGenerations),
    drainIssued.forall(r => INCARNATIONS.contains(r.inc)),
  }

  val Inv = all { InvGateway, InvTurns, InvCalls, InvDrivers, InvInbox, InvBusy, InvSafety, InvStop, InvReaper }


  val duplicateAcknowledged = DELIVERIES.exists(u => dupSeen.contains(u) and acked.contains(u))

  val staleDriverActive = DRIVERS.exists(d => drvPhase.get(d) == "active" and drvEpoch.get(d) < leaseEpoch)

  val attachedAfterReconcile = CALLS.exists(c => reconciledAt.get(c) > startEpoch.get(c) and
    statuses.get(c).exists(s => s == "ok" or s == "cancelled" or s == "not_started"))

  val mayHaveRunMarked = CALLS.exists(c => statuses.get(c).contains("may_have_run"))

  val checkpointCoversCall = coveredReplies != Set()

  val cancelKilledRunning = CALLS.exists(c => statuses.get(c).contains("cancelled"))

  val attachedWhileStarting = CALLS.exists(c => records.get(c) == "starting" and reconciledAt.get(c) > startEpoch.get(c))

  // A consumed fork right whose outcome nobody has proved yet: the state the drain must wait on.
  val launchRightOpen = claimedLaunch.exists(t => outsideLaunchOpen(t))

  // A challenge the log minted, which every accepted drained observation names.
  val drainChallenged = drainIssued != Set()


  val continuedAfterStop = continuedAfterCompletion
  val stopCompletedAfterFence = completedWithFence
  val startedThenCancelledByStop = stopCancelledTurns.exists(t => CALLS.exists(c => turnOf(c) == t and startedIn(c)))
  val refusedThenCompleted = completedAfterRefusal
  val fenceClosedOpenCall = fenceClosedCalls != Set()
  val twoCyclesOnOneExecutor = oldReportRedelivered
  val notStartedReported = CALLS.exists(c => statuses.get(c).contains("not_started"))
}
