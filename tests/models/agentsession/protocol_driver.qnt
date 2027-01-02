module protocol_driver {
  import protocol_state.* from "./protocol_state"
  export protocol_state.* // Quint 0.35.0 needs this export: README, "Files and modules".
  action acquire(d: str): bool = all {
    drvPhase.get(d) == "idle",
    not(leaseLive),
    leaseEpoch < MAX_EPOCH,
    val e = leaseEpoch + 1
    val u = unfinishedStarted
    all {
      leaseEpoch' = e, leaseLive' = true,
      setDriver(d, e, if (u == Set()) "active" else "reconciling", Set(), Set(), Set()),
      inbox' = if (u == Set()) inbox else inbox.union(Set({ kind: "reconcile", call: "", calls: u, epoch: e, driver: d })),
    },
    busyCall' = busyCall, busyEpoch' = busyEpoch, newest' = newest, records' = records,
    keepGw, keepLog, keepCrashes, keepGhost, keepSeq,
    keptProofs' = keptProofs,
  }

  action markMayHaveRun(d: str): bool = all {
    drvPhase.get(d) == "reconciled",
    fenceOk(drvEpoch.get(d)),
    val marked = drvMissing.get(d).filter(c => not(finished(c)))
    all {
      results' = CALLS.mapBy(c => if (marked.contains(c)) results.get(c) + 1 else results.get(c)),
      statuses' = CALLS.mapBy(c => if (marked.contains(c)) statuses.get(c).union(Set("may_have_run")) else statuses.get(c)),
      if (marked != Set()) noteWrite(drvEpoch.get(d)) else keepWriter,
    },
    drvPhase' = drvPhase.set(d, "active"), drvMissing' = drvMissing.set(d, Set()),
    unreachableSettled' = unreachableSettled,
    drvEpoch' = drvEpoch, drvSent' = drvSent, drvKilled' = drvKilled,
    keepInputs, keepTurns, keepPlans, keepStarted, keepCheckpoint,
    keepGw, keepLease, keepEx, keepCrashes, keepGhost,
    // One `tool_result` row for each call this reconcile marks.
    advanceLog(drvMissing.get(d).filter(c => not(finished(c))).size()),
  }

  pure val UNREACHABLE_CAUSES = Set("registration_expired", "stop_unconfirmed")

  action settleUnreachable(d: str, c: str, cause: str): bool = all {
    drvPhase.get(d) == "active",
    val e = drvEpoch.get(d)
    val stop = { kind: "kill", call: c, calls: Set(), epoch: e, driver: d }
    all {
      fenceOk(e),
      busyCall == "",
      startedIn(c),
      not(finished(c)),
      cause == "registration_expired" or
        (cause == "stop_unconfirmed" and cancelled(turnOf(c)) and inbox.contains(stop)),
      inbox' = if (cause == "stop_unconfirmed") inbox.exclude(Set(stop)) else inbox,
      noteWrite(e),
    },
    results' = results.set(c, results.get(c) + 1),
    statuses' = statuses.set(c, statuses.get(c).union(Set("may_have_run"))),
    unreachableSettled' = unreachableSettled.union(Set(c)),
    busyCall' = busyCall, busyEpoch' = busyEpoch, newest' = newest, records' = records,
    keptProofs' = keptProofs,
    keepGw, keepLease, keepDrivers, keepInputs, keepTurns, keepPlans, keepStarted,
    keepCheckpoint, keepCrashes, keepGhost, advanceLog(1),
  }

  action settleLostRun(d: str, c: str): bool = all {
    drvPhase.get(d) == "active",
    val e = drvEpoch.get(d)
    all {
      fenceOk(e), drvSent.get(d).contains(c),
      planned(c), not(startedIn(c)), not(finished(c)),
      busyCall == "", records.get(c) == "none",
      newest' = max(newest, e),
      noteWrite(e),
    },
    results' = results.set(c, results.get(c) + 1),
    statuses' = statuses.set(c, Set("may_have_run")),
    unreachableSettled' = unreachableSettled.union(Set(c)),
    inbox' = inbox, busyCall' = busyCall, busyEpoch' = busyEpoch, records' = records,
    keptProofs' = keptProofs,
    keepGw, keepLease, keepDrivers, keepInputs, keepTurns, keepPlans, keepStarted,
    keepCheckpoint, keepCrashes, keepGhost, advanceLog(1),
  }

  action startTurn(d: str): bool = all {
    drvPhase.get(d) == "active",
    fenceOk(drvEpoch.get(d)),
    running == 0,
    val taking = if (stopPending) waitingInputs.intersect(stopInputs) else waitingInputs
    all {
      taking != Set(),
      turns' = turns + 1, turnOver' = stopPending, cancelAsked' = false,
      cancelledTurns' = if (stopPending) cancelledTurns.union(Set(turns + 1)) else cancelledTurns,
      waitingInputs' = waitingInputs.exclude(taking),
      stopInputs' = stopInputs.exclude(taking), settlingInputs' = settlingInputs, settledInputs' = settledInputs,
      consumedInputs' = consumedInputs.union(taking),
      unseen' = waitingInputs.exclude(taking) != Set(), inputs' = inputs,
      badTurnAfterCut' = (badTurnAfterCut or (stopPending and not(taking.subseteq(stopInputs)))),
      continuedAfterCompletion' = (continuedAfterCompletion or (stoppedOnce and not(stopPending))),
      stopCancelledTurns' = stopCancelledTurns, completedWithFence' = completedWithFence, fenceClosedCalls' = fenceClosedCalls, oldReportRedelivered' = oldReportRedelivered,
      keepModel,
    },
    noteWrite(drvEpoch.get(d)),
    keepPlans, keepStarted, keepResults, keepCheckpoint,
    keepGw, keepLease, keepDrivers, keepEx, keepCrashes, keepGhostOnly, keepReaper,
    // `turn_started`, and the `turn_ended` that a pending stop writes with it.
    advanceLog(if (stopPending) 2 else 1),
    keepStopCore, retryNeeded' = retryNeeded, refusedBefore' = refusedBefore,
    completedAfterRefusal' = completedAfterRefusal, stoppedOnce' = stoppedOnce,
  }

  action replyWith(d: str, calls: Set[str]): bool = all {
    drvPhase.get(d) == "active",
    fenceOk(drvEpoch.get(d)),
    val t = running
    all {
      t > 0,
      not(stopPending),
      not(cancelled(t)),
      CALLS.forall(c => (planned(c) and turnOf(c) == t) implies finished(c)),
      calls.forall(c => not(planned(c))),
      val plannedNow = CALLS.filter(c => planned(c))
      val doneNow = CALLS.filter(c => finished(c))
      all {
        planTurn' = CALLS.mapBy(c => if (calls.contains(c)) t else planTurn.get(c)),
        replyNo' = CALLS.mapBy(c => if (calls.contains(c)) plans + 1 else replyNo.get(c)),
        plannedBefore' = CALLS.mapBy(c => if (calls.contains(c)) plannedNow else plannedBefore.get(c)),
        doneBefore' = CALLS.mapBy(c => if (calls.contains(c)) doneNow else doneBefore.get(c)),
        plans' = if (calls == Set()) plans else plans + 1,
        turnOver' = if (calls == Set()) true else turnOver,
      },
    },
    unseen' = false, inputs' = inputs,
    turns' = turns, cancelAsked' = cancelAsked, cancelledTurns' = cancelledTurns,
    noteWrite(drvEpoch.get(d)),
    keepStarted, keepResults, keepCheckpoint,
    waitingInputs' = Set(),
    keepGw, keepLease, keepDrivers, keepEx, keepCrashes, keepGhostOnly, keepReaper,
    // The reply, one `tool_planned` for each call it plans, and `turn_ended` when it plans none.
    advanceLog(1 + calls.size() + (if (calls == Set()) 1 else 0)),
    keepStopCore,
    refusedBefore' = refusedBefore, completedAfterRefusal' = completedAfterRefusal,
    stoppedOnce' = stoppedOnce, continuedAfterCompletion' = continuedAfterCompletion,
    badTurnAfterCut' = (badTurnAfterCut or stopPending),
    stopCancelledTurns' = stopCancelledTurns, completedWithFence' = completedWithFence, fenceClosedCalls' = fenceClosedCalls, oldReportRedelivered' = oldReportRedelivered,
    sentAttempts' = sentAttempts, pendingAttempts' = Set(), modelCharges' = modelCharges, badModelAfterStop' = badModelAfterStop,
    stopInputs' = stopInputs, settlingInputs' = settlingInputs, settledInputs' = settledInputs, consumedInputs' = consumedInputs.union(waitingInputs), retryNeeded' = retryNeeded,
  }

  def replyPicks: Set[Set[str]] = CALLS.filter(c => not(planned(c))).powerset()

  action reply(d: str): bool =
    nondet calls = replyPicks.oneOf()
    replyWith(d, calls)

  action sendModel(d: str, a: str): bool = all {
    MODEL_ATTEMPTS.contains(a), not(sentAttempts.contains(a)), pendingAttempts == Set(),
    drvPhase.get(d) == "active", fenceOk(drvEpoch.get(d)), running > 0, not(stopPending),
    sentAttempts' = sentAttempts.union(Set(a)), pendingAttempts' = pendingAttempts.union(Set(a)),
    modelCharges' = modelCharges, badModelAfterStop' = (badModelAfterStop or stopPending),
    keepStopCore, keepStopInputs, keepStopNonModelHistory, keepReaper,
    keepGw, keepLease, keepDrivers, keepEx, keepLog, keepCrashes, keepGhostOnly, keepSeq,
  }

  action finishStoppedAttempt(d: str, a: str, usage: int, metered: bool, estimated: bool): bool = all {
    stopPending, pendingAttempts.contains(a), usage.in(0.to(2)),
    drvPhase.get(d) == "active", fenceOk(drvEpoch.get(d)),
    sentAttempts' = sentAttempts, pendingAttempts' = pendingAttempts.exclude(Set(a)),
    modelCharges' = if (usage == 0) modelCharges else modelCharges.union(Set({ attempt: a, usage: usage, metered: metered, estimated: estimated })),
    badModelAfterStop' = badModelAfterStop,
    maxEpoch' = if (usage == 0) maxEpoch else max(maxEpoch, drvEpoch.get(d)), unfenced' = unfenced,
    keepInputs, keepTurns, keepPlans, keepStarted, keepResults, keepCheckpoint,
    keepStopCore, keepStopInputs, keepStopNonModelHistory, keepReaper,
    keepGw, keepLease, keepDrivers, keepEx, keepCrashes, keepGhostOnly,
    advanceLog(if (usage == 0) 0 else 1),
  }

  action sendRun(d: str, c: str): bool = all {
    drvPhase.get(d) == "active",
    planned(c),
    not(startedIn(c)),
    not(finished(c)),
    not(cancelled(turnOf(c))),
    not(drvSent.get(d).contains(c)),
    inbox' = inbox.union(Set({ kind: "run", call: c, calls: Set(), epoch: drvEpoch.get(d), driver: d })),
    drvSent' = drvSent.set(d, drvSent.get(d).union(Set(c))),
    drvEpoch' = drvEpoch, drvPhase' = drvPhase, drvKilled' = drvKilled, drvMissing' = drvMissing,
    busyCall' = busyCall, busyEpoch' = busyEpoch, newest' = newest, records' = records,
    keptProofs' = keptProofs,
    keepGw, keepLease, keepLog, keepCrashes, keepGhost, keepSeq,
  }

  action applyCancel(d: str): bool = all {
    drvPhase.get(d) == "active",
    fenceOk(drvEpoch.get(d)),
    val t = running
    all {
      t > 0,
      not(cancelled(t)),
      cancelAsked,
      cancelledTurns' = cancelledTurns.union(Set(t)),
    },
    turnOver' = true, turns' = turns, cancelAsked' = cancelAsked,
    noteWrite(drvEpoch.get(d)),
    keepInputs, keepPlans, keepStarted, keepResults, keepCheckpoint,
    keepGw, keepLease, keepDrivers, keepEx, keepCrashes, keepGhost, advanceLog(2),
  }

  action sendKill(d: str, c: str): bool = all {
    drvPhase.get(d) == "active",
    planned(c),
    cancelled(turnOf(c)),
    not(finished(c)),
    not(drvKilled.get(d).contains(c)),
    inbox' = inbox.union(Set({ kind: "kill", call: c, calls: Set(), epoch: drvEpoch.get(d), driver: d })),
    drvKilled' = drvKilled.set(d, drvKilled.get(d).union(Set(c))),
    drvEpoch' = drvEpoch, drvPhase' = drvPhase, drvSent' = drvSent, drvMissing' = drvMissing,
    busyCall' = busyCall, busyEpoch' = busyEpoch, newest' = newest, records' = records,
    keptProofs' = keptProofs,
    keepGw, keepLease, keepLog, keepCrashes, keepGhost, keepSeq,
  }

  def coverNow: (Set[str], Set[str]) = {
    val P = CALLS.filter(c => planned(c))
    val F = CALLS.filter(c => finished(c))
    val good = P.filter(c => plannedBefore.get(c).subseteq(doneBefore.get(c)))
    val latest = good.filter(c => good.forall(c2 => replyNo.get(c2) <= replyNo.get(c)))
    if (P.subseteq(F)) (P, F)
    else (CALLS.filter(x => latest.exists(c => plannedBefore.get(c).contains(x))),
          CALLS.filter(x => latest.exists(c => doneBefore.get(c).contains(x))))
  }

  action compact(d: str): bool = all {
    drvPhase.get(d) == "active",
    fenceOk(drvEpoch.get(d)),
    not(checkpointed),
    not(stopPending),
    not(logEmpty),
    coveredReplies' = coverNow._1, coveredResults' = coverNow._2,
    checkpointed' = true,
    noteWrite(drvEpoch.get(d)),
    keepInputs, keepTurns, keepPlans, keepStarted, keepResults,
    keepGw, keepLease, keepDrivers, keepEx, keepCrashes, keepGhost, advanceLog(1),
  }

  action pause(d: str): bool = all {
    drvPhase.get(d) != "idle",
    fenceOk(drvEpoch.get(d)),
    leaseLive' = false, leaseEpoch' = leaseEpoch,
    keepGw, keepDrivers, keepEx, keepLog, keepCrashes, keepGhost, keepSeq,
  }

  action resendReconcile(d: str): bool = all {
    drvPhase.get(d) == "reconciling",
    not(inbox.exists(c => c.kind == "reconcile" and c.driver == d and c.epoch == drvEpoch.get(d))),
    inbox' = inbox.union(Set({ kind: "reconcile", call: "", calls: unfinishedStarted, epoch: drvEpoch.get(d), driver: d })),
    busyCall' = busyCall, busyEpoch' = busyEpoch, newest' = newest, records' = records,
    keptProofs' = keptProofs,
    keepGw, keepLease, keepDrivers, keepLog, keepCrashes, keepGhost, keepSeq,
  }

  action driverFenced(d: str): bool = all {
    drvPhase.get(d) != "idle",
    not(fenceOk(drvEpoch.get(d))),
    idleDriver(d),
    keepGw, keepLease, keepEx, keepLog, keepCrashes, keepGhost, keepSeq,
  }

  action driverCrash(d: str): bool = all {
    crashes < MAX_CRASHES,
    drvPhase.get(d) != "idle",
    idleDriver(d),
    crashes' = crashes + 1,
    keepGw, keepLease, keepEx, keepLog, keepGhost, keepSeq,
  }

  action expireOrphan: bool = all {
    leaseLive,
    DRIVERS.forall(d => drvPhase.get(d) == "idle" or drvEpoch.get(d) != leaseEpoch),
    leaseLive' = false, leaseEpoch' = leaseEpoch,
    keepGw, keepDrivers, keepEx, keepLog, keepCrashes, keepGhost, keepSeq,
  }

}
