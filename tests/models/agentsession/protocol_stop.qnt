module protocol_stop {
  import protocol_state.* from "./protocol_state"
  export protocol_state.* // Quint 0.35.0 needs this export: README, "Files and modules".

  // The gateway appends a Stop request whether or not another is pending (`stoptree.go`,
  // `requestStop`): it never refuses one for overlap. The first request's cut stays the admission
  // cut. A later request joins the completion already under way: it keeps the inputs a driver has
  // begun to settle, and the inputs waiting now become stop inputs too. Each request revokes the
  // reservations no launcher has consumed, and asks the children again.
  action stopRequest: bool = all {
    stopCount < 2,
    stopCut' = if (stopPending) stopCut else DELIVERIES.fold(0, (n, u) => n + inputs.get(u)),
    childrenDone' = false, completing' = completing,
    stopInputs' = stopInputs.union(waitingInputs), waitingInputs' = waitingInputs,
    settlingInputs' = settlingInputs, settledInputs' = settledInputs, consumedInputs' = consumedInputs,
    retryNeeded' = retryNeeded,
    refusedBefore' = if (stopPending) refusedBefore else false, completedAfterRefusal' = completedAfterRefusal,
    stoppedOnce' = stoppedOnce, continuedAfterCompletion' = continuedAfterCompletion,
    badTurnAfterCut' = badTurnAfterCut, stopCancelledTurns' = stopCancelledTurns, completedWithFence' = completedWithFence,
    fenceClosedCalls' = fenceClosedCalls, oldReportRedelivered' = oldReportRedelivered,
    pendingStops' = pendingStops.union(Set(stopCount + 1)), stopCount' = stopCount + 1,
    keepModel,
    keepReaperFixedNoLaunch,
    reaperAlive' = reaperAlive, lost' = lost, reportsSent' = reportsSent, reportsDelivered' = reportsDelivered,
    physicalLive' = physicalLive,
    // The Stop itself revokes every reservation no launcher has consumed.
    closedLaunch' = closedLaunch.union(reservedLaunch.filter(t => not(claimedLaunch.contains(t)))),
    reservedLaunch' = reservedLaunch, claimedLaunch' = claimedLaunch, dupLaunch' = dupLaunch,
    badLaunch' = badLaunch, badDrain' = badDrain, drainIssued' = drainIssued,
    lastReserve' = lastReserve, drainCovers' = drainCovers, pendingDeath' = pendingDeath,
    settledThrough' = settledThrough, settledBasis' = settledBasis,
    keepGw, keepLease, keepDrivers, keepEx, keepLog, keepCrashes, keepGhostOnly,
    // One transaction, two rows: the request and the roster of children it covers.
    rowSeq' = rowSeq + 2, genStarts' = genStarts, drainedGenerations' = drainedGenerations,
    reaperDrains' = reaperDrains.filter(d => d.report.request != 0 or d.answered),
    ticketEvents' = ticketEvents.union(reservedLaunch.filter(t => not(claimedLaunch.contains(t)) and
      not(closedLaunch.contains(t))).map(t => { ticket: t, kind: "revoked", seq: rowSeq + 1, leaf: 0 })),
  }

  action childrenComplete: bool = all {
    stopPending, not(childrenDone),
    childrenDone' = true,
    pendingStops' = pendingStops, stopCount' = stopCount, stopCut' = stopCut, completing' = completing,
    keepStopInputs, keepStopHistory, keepReaper,
    keepGw, keepLease, keepDrivers, keepEx, keepLog, keepCrashes, keepGhostOnly, keepSeq,
  }

  action childrenBlock: bool = all {
    stopPending, childrenDone,
    childrenDone' = false,
    pendingStops' = pendingStops, stopCount' = stopCount, stopCut' = stopCut, completing' = completing,
    keepStopInputs, keepStopHistory, keepReaper,
    keepGw, keepLease, keepDrivers, keepEx, keepLog, keepCrashes, keepGhostOnly, keepSeq,
  }

  action cancelForStop(d: str): bool = all {
    stopPending, running > 0, drvPhase.get(d) == "active", fenceOk(drvEpoch.get(d)),
    val taking = waitingInputs.intersect(stopInputs)
    all {
      stopCancelledTurns' = stopCancelledTurns.union(Set(running)),
      cancelledTurns' = cancelledTurns.union(Set(running)),
      waitingInputs' = waitingInputs.exclude(taking), stopInputs' = stopInputs.exclude(taking), consumedInputs' = consumedInputs.union(taking),
      unseen' = waitingInputs.exclude(taking) != Set(),
    },
    turnOver' = true, turns' = turns, cancelAsked' = cancelAsked, inputs' = inputs,
    pendingStops' = pendingStops, stopCount' = stopCount, stopCut' = stopCut, childrenDone' = childrenDone, completing' = completing,
    settlingInputs' = settlingInputs, settledInputs' = settledInputs, retryNeeded' = retryNeeded,
    refusedBefore' = refusedBefore, completedAfterRefusal' = completedAfterRefusal, stoppedOnce' = stoppedOnce,
    continuedAfterCompletion' = continuedAfterCompletion, badTurnAfterCut' = badTurnAfterCut, completedWithFence' = completedWithFence,
    fenceClosedCalls' = fenceClosedCalls, oldReportRedelivered' = oldReportRedelivered,
    keepModel,
    noteWrite(drvEpoch.get(d)), keepPlans, keepStarted, keepResults, keepCheckpoint,
    keepGw, keepLease, keepDrivers, keepEx, keepCrashes, keepGhostOnly, keepReaper, advanceLog(2),
  }

  action cancelUnstartedForStop(d: str, c: str): bool = all {
    stopPending, drvPhase.get(d) == "active", fenceOk(drvEpoch.get(d)),
    planned(c), cancelled(turnOf(c)), not(startedIn(c)), not(finished(c)),
    results' = results.set(c, results.get(c) + 1),
    statuses' = statuses.set(c, statuses.get(c).union(Set("cancelled"))),
    unreachableSettled' = unreachableSettled,
    noteWrite(drvEpoch.get(d)), keepInputs, keepTurns, keepPlans, keepStarted, keepCheckpoint,
    keepGw, keepLease, keepDrivers, keepEx, keepCrashes, keepGhost, advanceLog(1),
  }

  def quiescent: bool = running == 0 and CALLS.forall(c => not(planned(c)) or finished(c)) and busyCall == "" and pendingAttempts == Set()

  def liveProcess: bool = physicalLive != Set()

  // A ticketed report never clears the wait by itself. Only the aggregate the log writes once an
  // incarnation's obligations are discharged, or an authenticated fence, does.
  def settledIn(i: int): bool = settledThrough.get(i) >= watermarkOf(i) and settledBasis.get(i) != ""

  def covered(g: Generation): bool = fenced.contains(g.inc) or settledIn(g.inc)

  def exitEvidence: bool = usedGenerations.forall(g => covered(g))

  def completionReady(d: str): bool =
    drvPhase.get(d) == "active" and fenceOk(drvEpoch.get(d)) and
    childrenDone and quiescent and exitEvidence

  action beginCompletion(d: str): bool = all {
    stopPending, not(completing), completionReady(d),
    val taking = waitingInputs.intersect(stopInputs)
    all {
      completing' = true, waitingInputs' = waitingInputs.exclude(taking),
      settlingInputs' = taking, unseen' = waitingInputs.exclude(taking) != Set(),
    },
    pendingStops' = pendingStops, stopCount' = stopCount, stopCut' = stopCut, childrenDone' = childrenDone,
    stopInputs' = stopInputs, settledInputs' = settledInputs, consumedInputs' = consumedInputs, retryNeeded' = false,
    inputs' = inputs, keepTurns, keepPlans, keepStarted, keepResults, keepWriter, keepCheckpoint,
    keepStopHistory, keepReaper, keepGw, keepLease, keepDrivers, keepEx, keepCrashes, keepGhostOnly, keepSeq,
  }

  action tryComplete(d: str): bool = all { not(retryNeeded), beginCompletion(d) }

  // A completion names the one pending request it completes (`completeStop`, `settleStop`), and
  // any pending request may go first. The others stay pending with the stop inputs this
  // completion did not settle; the last one leaves none.
  action completeStop(d: str, k: int): bool = all {
    pendingStops.contains(k), completing, completionReady(d),
    val rest = pendingStops.exclude(Set(k))
    all {
      pendingStops' = rest,
      stopInputs' = if (rest == Set()) Set() else stopInputs.exclude(settlingInputs),
    },
    stopCount' = stopCount, stopCut' = stopCut, childrenDone' = childrenDone, completing' = false,
    waitingInputs' = waitingInputs, settlingInputs' = Set(),
    settledInputs' = settledInputs.union(settlingInputs), consumedInputs' = consumedInputs, retryNeeded' = false,
    stoppedOnce' = true, completedAfterRefusal' = (completedAfterRefusal or refusedBefore),
    refusedBefore' = refusedBefore, continuedAfterCompletion' = continuedAfterCompletion, badTurnAfterCut' = badTurnAfterCut,
    stopCancelledTurns' = stopCancelledTurns, completedWithFence' = (completedWithFence or fenced != Set()),
    fenceClosedCalls' = fenceClosedCalls, oldReportRedelivered' = oldReportRedelivered,
    keepModel,
    noteWrite(drvEpoch.get(d)),
    keepInputs, keepTurns, keepPlans, keepStarted, keepResults, keepCheckpoint,
    keepReaperState, badRetiredStart' = badRetiredStart,
    badStopComplete' = (badStopComplete or liveProcess or not(quiescent)),
    keepGw, keepLease, keepDrivers, keepEx, keepCrashes, keepGhostOnly, advanceLog(1),
  }

  action completeRefused: bool = all {
    stopPending, completing,
    pendingStops' = pendingStops, stopCount' = stopCount, stopCut' = stopCut, childrenDone' = childrenDone, completing' = false,
    waitingInputs' = waitingInputs.union(settlingInputs), stopInputs' = stopInputs,
    settlingInputs' = Set(), settledInputs' = settledInputs, consumedInputs' = consumedInputs, retryNeeded' = true,
    refusedBefore' = true, completedAfterRefusal' = completedAfterRefusal, stoppedOnce' = stoppedOnce,
    continuedAfterCompletion' = continuedAfterCompletion, badTurnAfterCut' = badTurnAfterCut,
    stopCancelledTurns' = stopCancelledTurns, completedWithFence' = completedWithFence,
    fenceClosedCalls' = fenceClosedCalls, oldReportRedelivered' = oldReportRedelivered,
    keepModel,
    inputs' = inputs, unseen' = waitingInputs.union(settlingInputs) != Set(),
    keepTurns, keepPlans, keepStarted, keepResults, keepWriter, keepCheckpoint,
    keepReaper, keepGw, keepLease, keepDrivers, keepEx, keepCrashes, keepGhostOnly, keepSeq,
  }

  action retryStops(d: str): bool = all {
    stopPending, not(completing), retryNeeded, drvPhase.get(d) == "active", fenceOk(drvEpoch.get(d)),
    if (completionReady(d)) beginCompletion(d) else all {
      retryNeeded' = false,
      pendingStops' = pendingStops, stopCount' = stopCount, stopCut' = stopCut, childrenDone' = childrenDone, completing' = completing,
      waitingInputs' = waitingInputs, stopInputs' = stopInputs, settlingInputs' = settlingInputs, settledInputs' = settledInputs, consumedInputs' = consumedInputs,
      keepStopHistory, keepReaper,
      keepGw, keepLease, keepDrivers, keepEx, keepLog, keepCrashes, keepGhostOnly, keepSeq,
    },
  }

}
