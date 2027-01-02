module protocol_executor {
  import protocol_state.* from "./protocol_state"
  export protocol_state.* // Quint 0.35.0 needs this export: README, "Files and modules".
  def stale(cmd: Cmd): bool = cmd.epoch < newest

  def newestWith(cmd: Cmd): int = max(cmd.epoch, newest)

  def generationLost(i: int): bool =
    lost.exists(g => g.inc == i and g.generation == gen.get(i))

  def generationDrained(i: int): bool =
    drainedGenerations.exists(g => g.inc == i and g.generation == gen.get(i))

  def nextGeneration(i: int): int =
    if (gen.get(i) == 0) 1
    else if (generationLost(i) or generationDrained(i)) gen.get(i) + 1
    else gen.get(i)
  def nextInstance(i: int): int = if (retired.contains(i)) instance.get(i) + 1 else instance.get(i)
  // The admission a Run command would take: one call, this incarnation, and the generation and
  // cgroup instance its fork would land in.
  def runTicket(c: str): Process =
    { call: c, inc: currentInc, generation: nextGeneration(currentInc), instance: nextInstance(currentInc) }

  def generationHasUnclosedTicket(i: int): bool =
    reservedLaunch.exists(t => t.inc == i and t.generation == gen.get(i) and not(closedLaunch.contains(t)))

  def handedOffReaper(t: Process): bool =
    val reaper = { ...t, call: "" }
    t.generation == gen.get(t.inc) and reaperAlive.get(t.inc) and
      physicalLive.contains(reaper) and closedLaunch.contains(reaper)

  def canSpawn(i: int): bool =
    not(fenced.contains(i)) and nextGeneration(i) <= GENERATIONS.size() and
    ((reaperAlive.get(i) and not(generationDrained(i))) or
      (nextGeneration(i) == gen.get(i) + 1 and nextGenerationAllowed(i)))

  def lastDrainedCutoff(i: int): int = {
    val reaperCutoff = reportsDelivered.filter(r => r.inc == i).fold(0, (last, r) => max(last, r.cutoff))
    val groupCutoff = cgroupAccepted.filter(r => r.inc == i and r.instance == instance.get(i))
      .fold(0, (last, r) => max(last, r.cutoff))
    max(reaperCutoff, groupCutoff)
  }

  def generationDischarged(i: int): bool =
    not(generationHasUnclosedTicket(i)) and cutoffOf(i, gen.get(i)) <= lastDrainedCutoff(i)

  // The log can also accept a successor once every right of the predecessor is closed and no
  // start falls after its last drain. The executor asks for a successor only on its own evidence.
  def nextGenerationAllowed(i: int): bool =
    gen.get(i) == 0 or generationLost(i) or generationDrained(i) or generationDischarged(i)

  // The reaper a Run opens when the session has no open generation on this incarnation.
  def runReaperTicket: Process =
    { call: "", inc: currentInc, generation: nextGeneration(currentInc), instance: nextInstance(currentInc) }

  // A Run opens the session's generation before the log decides the call's own reservation
  // (`executor/admit.go`, `openGeneration`: the reaper-kind reservation, its consume, the reaper's
  // fork and its handoff; then `admitLaunch`). The executor's own checks come first and write
  // nothing: a stale epoch, an existing record. The reaper-kind reservation's refusals open
  // nothing either: a lease that is not live, a pending Stop, the spawn rules and
  // ErrStaleGeneration. So a Run whose call the log then refuses (a result exists, the call
  // started, its turn was cancelled) may already have opened the generation, and nothing else.
  def runOpensGeneration(cmd: Cmd): bool = all {
    not(stale(cmd)),
    records.get(cmd.call) == "none",
    fenceOk(cmd.epoch),
    not(reaperAlive.get(currentInc)),
    not(stopPending),
    canSpawn(currentInc),
    not(reservedLaunch.contains(runReaperTicket)),
    nextGeneration(currentInc) == gen.get(currentInc) + 1,
    not(cgroupIDRetired({ inc: currentInc, instance: nextInstance(currentInc) })),
  }

  def runHasReaper(cmd: Cmd): bool =
    handedOffReaper(runReaperTicket) or runOpensGeneration(cmd)

  def runReservations(opens: bool, reserves: bool, t: Process): Set[TicketEvent] =
    (if (opens) Set(reservationEvent(runReaperTicket)) else Set()).union(
      if (reserves) Set({ ...reservationEvent(t), seq: rowSeq + (if (opens) 2 else 1) }) else Set())

  // The log's decision on the Run's own call: the executor's checks first, then the call's
  // reservation and fenced `tool_started`, which refuse a call whose turn was cancelled, which
  // started or which has a result, under the lease, a pending Stop and the spawn rules.
  def runAdmits(cmd: Cmd): bool =
    val c = cmd.call
    runTicketAvailable(c) and
    all {
      not(stale(cmd)),
      records.get(c) == "none",
      fenceOk(cmd.epoch),
      not(cancelled(turnOf(c))),
      not(startedIn(c)),
      not(finished(c)),
      not(stopPending), canSpawn(currentInc),
      runHasReaper(cmd),
    }

  action exRun(cmd: Cmd): bool = all {
    cmd.kind == "run",
    inbox.contains(cmd),
    busyCall == "",
    val c = cmd.call
    val writes = runAdmits(cmd)
    val tkt = runTicket(c)
    val reserves = writes and runTicketUnreserved(c)
    val opens = writes and runOpensGeneration(cmd)
    val reservations = runReservations(opens, reserves, tkt)
    val proofs = if (writes) Set() else runRecoveryProofs(cmd)
    all {
      // A Run that opens the generation and then has its call refused is `exRunOpensOnly`.
      writes or not(runOpensGeneration(cmd)),
      inbox' = inbox.exclude(Set(cmd)),
      newest' = if (stale(cmd)) newest else newestWith(cmd),
      gen' = if (writes) gen.set(currentInc, nextGeneration(currentInc)) else gen,
      reaperAlive' = if (writes) reaperAlive.set(currentInc, true) else reaperAlive,
      lastStart' = if (writes) lastStart.set(currentInc, lastStart.get(currentInc) + 1) else lastStart,
      lastReserve' = lastReserve.set(currentInc, lastReserve.get(currentInc) + reservations.size()),
      usedGenerations' = if (writes) usedGenerations.union(Set({ inc: currentInc, generation: nextGeneration(currentInc), instance: nextInstance(currentInc) })) else usedGenerations,
      callInc' = if (writes) callInc.set(c, currentInc) else callInc,
      callGeneration' = if (writes) callGeneration.set(c, nextGeneration(currentInc)) else callGeneration,
      callInstance' = if (writes) callInstance.set(c, nextInstance(currentInc)) else callInstance,
      physicalLive' = (if (writes) physicalLive.union(Set(tkt)) else physicalLive)
        .union(if (opens) Set(runReaperTicket) else Set()),
      instance' = if (writes) instance.set(currentInc, nextInstance(currentInc)) else instance,
      retired' = if (writes) retired.exclude(Set(currentInc)) else retired,
      reservedLaunch' = reservedLaunch.union(reservations.map(e => e.ticket)),
      claimedLaunch' = (if (writes) claimedLaunch.union(Set(tkt)) else claimedLaunch)
        .union(if (opens) Set(runReaperTicket) else Set()),
      applyRunProofs(proofs, if (opens) Set(runReaperTicket) else Set()),
      badLaunch' = (badLaunch or (writes and sealedAdmission(currentInc))),
      badRetiredStart' = (badRetiredStart or (writes and retired.contains(currentInc) and nextInstance(currentInc) == instance.get(currentInc))),
      busyCall' = if (writes) c else busyCall,
      busyEpoch' = if (writes) cmd.epoch else busyEpoch,
      records' = if (writes) records.set(c, "starting") else records,
      startEpoch' = if (writes) startEpoch.set(c, cmd.epoch) else startEpoch,
      startCancelled' =
        if (writes and cancelled(turnOf(c))) startCancelled.union(Set(c))
        else if (writes) startCancelled.exclude(Set(c))
        else startCancelled,
      maxEpoch' = if (writes) max(maxEpoch, cmd.epoch) else maxEpoch,
      if (writes) all {
        advanceLogStart(reservations.size() + 1, { inc: tkt.inc, generation: tkt.generation, instance: tkt.instance }),
        ticketEvents' = ticketEvents.union(reservations),
      } else advanceLog(proofRowCount(proofs)),
      dupLaunch' = if (writes and not(reserves)) dupLaunch.union(Set(tkt)) else dupLaunch,
      keptProofs' = if (writes) keptProofs.filter(p => p.call != c) else keptProofs.exclude(proofs),
    },
    unfenced' = unfenced,
    keepInputs, keepTurns, keepPlans, keepCheckpoint,
    keepGw, keepLease, keepDrivers, keepCrashes, keepGhostOnly, keepStop,
    currentInc' = currentInc, lost' = lost, reportsSent' = reportsSent, reportsDelivered' = reportsDelivered, fenced' = fenced,
    retirements' = retirements, cgroupKilled' = cgroupKilled, cgroupEmpty' = cgroupEmpty, cgroupSent' = cgroupSent, cgroupAccepted' = cgroupAccepted,
    badStopComplete' = badStopComplete,
    badDrain' = badDrain, drainIssued' = drainIssued,
    drainCovers' = drainCovers, pendingDeath' = pendingDeath,
  }

  def runRecoveryProofs(cmd: Cmd): Set[Process] =
    if (keptProofs == Set() or stale(cmd) or records.get(cmd.call) != "none" or stopPending or not(runHasReaper(cmd))) Set()
    else {
      val tkt = runTicket(cmd.call)
      val retryConsumed = launchOpen(tkt)
      val earlierAttempt = runTicketUnreserved(cmd.call) and fenceOk(cmd.epoch) and
        reservableCall(cmd.call) and callAttemptBlocksAnother(cmd.call)
      proofSettlements(Set(cmd.call), cmd.epoch).filter(t => earlierAttempt or (retryConsumed and t == tkt))
    }

  def proofSettledIncarnations(proofs: Set[Process]): Set[int] =
    proofCloses(proofs).map(t => t.inc).filter(i => settlesOnClose(i, proofCloses(proofs)))

  def proofRowCount(proofs: Set[Process]): int =
    proofResults(proofs).size() + proofSettledIncarnations(proofs).size()

  action applyRunProofs(proofs: Set[Process], handedOff: Set[Process]): bool =
    val writes = proofResults(proofs)
    val settles = proofSettledIncarnations(proofs)
    all {
      results' = CALLS.mapBy(c => results.get(c) + (if (writes.contains(c)) 1 else 0)),
      statuses' = CALLS.mapBy(c => if (writes.contains(c)) Set("not_started") else statuses.get(c)),
      unreachableSettled' = unreachableSettled,
      closedLaunch' = closedLaunch.union(proofCloses(proofs)).union(handedOff),
      settledThrough' = INCARNATIONS.mapBy(i => if (settles.contains(i)) watermarkOf(i) else settledThrough.get(i)),
      settledBasis' = INCARNATIONS.mapBy(i => if (settles.contains(i)) basisWith(i, cgroupAccepted) else settledBasis.get(i)),
    }

  // A Run whose call the log refuses after the Run opened the session's generation: one
  // reaper-kind `launch_reserved` under the Run's epoch, consumed and handed off to the reaper,
  // and nothing for the call: no ticket, no record, no `tool_started`. The generation drains at
  // the next Stop with cutoff 0, since it started nothing.
  action exRunOpensOnly(cmd: Cmd): bool = all {
    cmd.kind == "run",
    inbox.contains(cmd),
    busyCall == "",
    not(runAdmits(cmd)),
    runOpensGeneration(cmd),
    val rt = runReaperTicket
    val proofs = runRecoveryProofs(cmd)
    all {
      inbox' = inbox.exclude(Set(cmd)),
      newest' = newestWith(cmd),
      gen' = gen.set(currentInc, rt.generation),
      reaperAlive' = reaperAlive.set(currentInc, true),
      lastReserve' = lastReserve.set(currentInc, lastReserve.get(currentInc) + 1),
      usedGenerations' = usedGenerations.union(Set({ inc: rt.inc, generation: rt.generation, instance: rt.instance })),
      physicalLive' = physicalLive.union(Set(rt)),
      instance' = instance.set(currentInc, rt.instance),
      retired' = retired.exclude(Set(currentInc)),
      reservedLaunch' = reservedLaunch.union(Set(rt)),
      claimedLaunch' = claimedLaunch.union(Set(rt)),
      applyRunProofs(proofs, Set(rt)),
      keptProofs' = keptProofs.exclude(proofs),
      writeRows(1 + proofRowCount(proofs), Set(reservationEvent(rt))),
    },
    busyCall' = busyCall, busyEpoch' = busyEpoch, records' = records,
    lastStart' = lastStart, callInc' = callInc, callGeneration' = callGeneration, callInstance' = callInstance,
    badLaunch' = badLaunch, badRetiredStart' = badRetiredStart,
    keepInputs, keepTurns, keepPlans, keepStarted, keepWriter, keepCheckpoint,
    keepGw, keepLease, keepDrivers, keepCrashes, keepGhostOnly, keepStop,
    currentInc' = currentInc, lost' = lost, reportsSent' = reportsSent, reportsDelivered' = reportsDelivered, fenced' = fenced,
    retirements' = retirements, cgroupKilled' = cgroupKilled, cgroupEmpty' = cgroupEmpty, cgroupSent' = cgroupSent, cgroupAccepted' = cgroupAccepted,
    badStopComplete' = badStopComplete,
    dupLaunch' = dupLaunch, badDrain' = badDrain, drainIssued' = drainIssued,
    drainCovers' = drainCovers, pendingDeath' = pendingDeath,
  }

  action recordStart(c: str, e: int): bool = all {
    starts' = starts.set(c, starts.get(c) + 1),
    startedAfterOutcome' = (startedAfterOutcome or finished(c)),
    startedAfterNewer' = (startedAfterNewer or newerThan(c, e)),
    startedAfterCancel' = (startedAfterCancel or startCancelled.contains(c)),
  }

  action exStart: bool = all {
    busyCall != "",
    busyCall' = "", busyEpoch' = 0, records' = records.set(busyCall, "running"),
    recordStart(busyCall, busyEpoch),
    inbox' = inbox, newest' = newest,
    reconciledAt' = reconciledAt, dupSeen' = dupSeen,
    keepGw, keepLease, keepDrivers, keepLog, keepCrashes, keepStop,
    writeRows(0, Set(handoffMark(trackedAttempt(busyCall)))),
    keepReaperCore, keepLaunchExceptClosed,
    pendingDeath' = pendingDeath, settledThrough' = settledThrough, settledBasis' = settledBasis,
    physicalLive' = physicalLive, badStopComplete' = badStopComplete, badRetiredStart' = badRetiredStart,
    closedLaunch' = closedLaunch.union(Set(trackedAttempt(busyCall))),
    keptProofs' = keptProofs,
  }

  action toolwrapGateClosed(c: str): bool = all {
    records.get(c) == "starting",
    busyCall != c,
    keptProofs' = keptProofs,
    records' = records.set(c, "not_started"),
    inbox' = inbox, busyCall' = busyCall, busyEpoch' = busyEpoch, newest' = newest,
    keepGw, keepLease, keepDrivers, keepLog, keepCrashes, keepGhostOnly, keepStop, keepSeq,
    // The gate proves the tool never execed. It does not prove there was no child: one that was
    // forked still owes positive evidence that it exited.
    setPhysicalDying(withoutTracked(Set(c)),
      if (hasPhysical(c)) Set({ inc: callInc.get(c), instance: callInstance.get(c) }) else Set()),
  }

  action toolwrapDie(c: str): bool = all {
    records.get(c) == "starting",
    busyCall != c,
    keptProofs' = keptProofs,
    records' = records.set(c, "not_started"),
    inbox' = inbox, busyCall' = busyCall, busyEpoch' = busyEpoch, newest' = newest,
    keepGw, keepLease, keepDrivers, keepLog, keepCrashes, keepGhostOnly, keepStop, keepSeq,
    // The wrapper died before the exec. A child that was forked still owes exit evidence.
    setPhysicalDying(withoutTracked(Set(c)),
      if (hasPhysical(c)) Set({ inc: callInc.get(c), instance: callInstance.get(c) }) else Set()),
  }

  action exReconcile(cmd: Cmd): bool = all {
    cmd.kind == "reconcile",
    inbox.contains(cmd),
    busyCall == "",
    val d = cmd.driver
    val mine = drvPhase.get(d) == "reconciling" and drvEpoch.get(d) == cmd.epoch
    val missing = cmd.calls.filter(c => records.get(c) == "none")
    val refused = stale(cmd)
    all {
      inbox' = inbox.exclude(Set(cmd)),
      newest' = if (refused) newest else newestWith(cmd),
      drvEpoch' = if (refused and mine) drvEpoch.set(d, 0) else drvEpoch,
      drvPhase' = if (mine) drvPhase.set(d, if (refused) "idle" else "reconciled") else drvPhase,
      drvSent' = if (refused and mine) drvSent.set(d, Set()) else drvSent,
      drvKilled' = if (refused and mine) drvKilled.set(d, Set()) else drvKilled,
      drvMissing' = if (mine) drvMissing.set(d,
        if (refused) Set() else missing.exclude(reconcileProofs(cmd).map(t => t.call))) else drvMissing,
      reconciledAt' = if (refused) reconciledAt else CALLS.mapBy(c =>
        if (cmd.calls.contains(c) and cmd.epoch > reconciledAt.get(c)) cmd.epoch else reconciledAt.get(c)),
    },
    busyCall' = busyCall, busyEpoch' = busyEpoch, records' = records,
    dupSeen' = dupSeen, keepStarts,
    settleProofs(reconcileProofs(cmd), pendingDeath),
    reaperAlive' = reaperAlive, lost' = lost, reportsSent' = reportsSent, reportsDelivered' = reportsDelivered,
    physicalLive' = physicalLive, keepReaperFixedNoLaunch,
    keepGw, keepLease, keepCrashes, keepStop,
  }

  action exReconcileFails(cmd: Cmd): bool = all {
    cmd.kind == "reconcile", inbox.contains(cmd), busyCall == "",
    reconcileProofs(cmd) != Set(),
    // The caller resends the same request after a transport error. Keep it queued while the
    // driver still needs an answer so repeated errors cannot count as progress.
    inbox' = inbox,
    newest' = newestWith(cmd),
    busyCall' = busyCall, busyEpoch' = busyEpoch, records' = records, keptProofs' = keptProofs,
    keepGw, keepLease, keepDrivers, keepLog, keepCrashes, keepGhost, keepSeq,
  }

  action keepGateProof(c: str): bool = all {
    records.get(c) == "starting", busyCall != c,
    val t = trackedAttempt(c)
    all {
      claimedLaunch.contains(t),
      keptProofs' = keptProofs.filter(p => p.call != c).union(Set(t)),
      records' = records.set(c, "none"),
    },
    inbox' = inbox, busyCall' = busyCall, busyEpoch' = busyEpoch, newest' = newest,
    keepGw, keepLease, keepDrivers, keepLog, keepCrashes, keepGhostOnly, keepStop, keepSeq,
    setPhysicalDying(withoutTracked(Set(c)), gateDeaths(c)),
  }

  action keepNoForkProof(t: Process, cmd: Cmd): bool = all {
    CALLS.contains(t.call), t.inc == currentInc, busyCall == "", records.get(t.call) == "none",
    reservedLaunch.contains(t), not(closedLaunch.contains(t)),
    not(callChildTracked(t)), not(physicalLive.contains(t)),
    cmd.kind == "run", cmd.call == t.call, inbox.contains(cmd), not(stale(cmd)),
    inbox' = inbox.exclude(Set(cmd)),
    newest' = newestWith(cmd),
    keptProofs' = keptProofs.filter(p => p.call != t.call).union(Set(t)),
    busyCall' = busyCall, busyEpoch' = busyEpoch, records' = records,
    keepGw, keepLease, keepDrivers, keepLog, keepCrashes, keepGhost, keepSeq,
  }

  action exResumeProof(c: str): bool = all {
    busyCall == "",
    val proofs = proofSettlements(Set(c), newest)
    all {
      proofs != Set(),
      settleProofs(proofs, pendingDeath),
    },
    reaperAlive' = reaperAlive, lost' = lost, reportsSent' = reportsSent, reportsDelivered' = reportsDelivered,
    physicalLive' = physicalLive, keepReaperFixedNoLaunch,
    keepGw, keepLease, keepDrivers, keepExCore, keepCrashes, keepGhostOnly, keepStop,
  }

  // A release the helper refuses, or an abort: the supervisor shuts the gate and hands the
  // consumed right off to the child the reaper made (`supervisor.abort` and `handoff`,
  // executor/executor.go at #21936 e0f869fc). The handoff owes the drain's evidence that the
  // child is gone, as any handoff does.
  action exReleaseFails: bool = all {
    busyCall != "",
    val t = trackedAttempt(busyCall)
    all {
      proofAllowed(t, busyEpoch),
      settleProofsHandingOff(Set(t), Set(t).filter(x => launchOpen(x)), pendingDeath.union(gateDeaths(busyCall))),
      records' = records.set(busyCall, "none"),
      physicalLive' = withoutTracked(Set(busyCall)),
    },
    inbox' = inbox, newest' = newest, busyCall' = "", busyEpoch' = 0,
    reaperAlive' = reaperAlive, lost' = lost, reportsSent' = reportsSent, reportsDelivered' = reportsDelivered,
    keepReaperFixedNoLaunch,
    keepGw, keepLease, keepDrivers, keepCrashes, keepGhostOnly, keepStop,
  }

  def reconcileProofs(cmd: Cmd): Set[Process] =
    if (stale(cmd)) Set() else proofSettlements(cmd.calls, cmd.epoch)

  action exKill(cmd: Cmd): bool = all {
    cmd.kind == "kill",
    inbox.contains(cmd),
    busyCall == "",
    val r = records.get(cmd.call)
    all {
      inbox' = inbox.exclude(Set(cmd)),
      newest' = if (stale(cmd)) newest else newestWith(cmd),
      records' =
        if (stale(cmd)) records
        else if (r == "running") records.set(cmd.call, "cancelled")
        else if (r == "starting") records.set(cmd.call, "not_started")
        else records,
    },
    busyCall' = busyCall, busyEpoch' = busyEpoch,
    keptProofs' = keptProofs,
    keepGw, keepLease, keepDrivers, keepLog, keepCrashes, keepGhostOnly, keepStop, keepSeq,
    setPhysicalDying(
      if (not(stale(cmd)) and (records.get(cmd.call) == "running" or records.get(cmd.call) == "starting"))
        withoutTracked(Set(cmd.call)) else physicalLive,
      // A running call's kill ends a real process; a starting one dies at its gate, which proves it.
      if (not(stale(cmd)) and records.get(cmd.call) == "running")
        Set({ inc: callInc.get(cmd.call), instance: callInstance.get(cmd.call) }) else Set()),
  }

  action procExit(c: str): bool = all {
    records.get(c) == "running",
    records' = records.set(c, "ok"),
    keptProofs' = keptProofs,
    inbox' = inbox, busyCall' = busyCall, busyEpoch' = busyEpoch, newest' = newest,
    keepGw, keepLease, keepDrivers, keepLog, keepCrashes, keepGhost, keepSeq,
  }

  pure def exited(r: str): bool = r == "ok" or r == "cancelled" or r == "not_started"

  action exCollect(c: str): bool = exCollectEnding(c, false)

  action exCollectEnding(c: str, ends: bool): bool = all {
    exited(records.get(c)),
    not(finished(c)),
    results' = results.set(c, results.get(c) + 1),
    statuses' = statuses.set(c, statuses.get(c).union(Set(records.get(c)))),
    unreachableSettled' = unreachableSettled,
    turns' = turns,
    turnOver' = (turnOver or ends),
    cancelAsked' = cancelAsked,
    cancelledTurns' = cancelledTurns,
    keepInputs, keepPlans, keepStarted, keepCheckpoint,
    if (ends) noteWrite(leaseEpoch) else keepWriter,
    keepGw, keepLease, keepDrivers, keepEx, keepCrashes, keepGhostOnly, keepStop,
    keepReaperCore, keepLaunchExceptClosed,
    physicalLive' = physicalLive, badStopComplete' = badStopComplete, badRetiredStart' = badRetiredStart,
    pendingDeath' = pendingDeath,
    val closes = proofCloses(collectedProof(c))
    val i = callInc.get(c)
    val settles = settlesOnClose(i, closes)
    all {
      collectedProof(c).forall(t => proofAllowed(t, newest)),
      closedLaunch' = closedLaunch.union(closes),
      settledThrough' = if (settles) settledThrough.set(i, watermarkOf(i)) else settledThrough,
      settledBasis' = if (settles) settledBasis.set(i, basisWith(i, cgroupAccepted)) else settledBasis,
      advanceLog(1 + (if (ends) 1 else 0) + (if (settles) 1 else 0)),
    },
  }

  def collectedProof(c: str): Set[Process] =
    if (records.get(c) == "not_started") Set(trackedAttempt(c)) else Set()

  val EndsTurnAfterAllResults =
    (turnOver and not(cancelled(turns))) implies
      CALLS.forall(c => turnOf(c) == turns implies finished(c))

  action exForget(c: str): bool = all {
    exited(records.get(c)),
    finished(c),
    records' = records.set(c, "none"),
    inbox' = inbox, busyCall' = busyCall, busyEpoch' = busyEpoch, newest' = newest,
    val proofs = collectedProof(c)
    all {
      proofs.forall(t => proofAllowed(t, newest)),
      settleProofs(proofs, pendingDeath),
    },
    reaperAlive' = reaperAlive, lost' = lost, reportsSent' = reportsSent, reportsDelivered' = reportsDelivered,
    physicalLive' = physicalLive, keepReaperFixedNoLaunch,
    keepGw, keepLease, keepDrivers, keepCrashes, keepGhostOnly, keepStop,
  }

  def startingIn(recs: str -> str): Set[str] = CALLS.filter(c => recs.get(c) == "starting")

  def without(recs: str -> str, dropped: Set[str]): str -> str =
    CALLS.mapBy(c => if (dropped.contains(c)) "none" else recs.get(c))

  def crashRecords(released: bool): str -> str =
    if (released and busyCall != "") records.set(busyCall, "running") else records

  // An executor crash and its restart over the same record directory. The restart registers a
  // fresh incarnation (`executor/prepared.go`: every start gets a new `Incarnation`, the record
  // directory carries over), so `currentInc` advances. The old incarnation keeps every obligation
  // it had: its generations, its reaper, which is a child and survives, its live children and the
  // records the directory still holds. A crash loses records, not children.
  action exCrashWith(released: bool, dropped: Set[str]): bool = all {
    crashes < MAX_CRASHES,
    currentInc < MAX_CRASHES + 1,
    inbox != Set() or busyCall != "",
    released implies busyCall != "",
    dropped.subseteq(startingIn(crashRecords(released))),
    inbox' = Set(), busyCall' = "", busyEpoch' = 0, newest' = newest,
    records' = without(crashRecords(released), dropped),
    if (released) recordStart(busyCall, busyEpoch) else keepStarts,
    reconciledAt' = reconciledAt, dupSeen' = dupSeen,
    crashes' = crashes + 1,
    keepGw, keepLease, keepDrivers, keepLog, keepStop,
    writeRows(0, if (released) Set(handoffMark(trackedAttempt(busyCall))) else Set()),
    currentInc' = currentInc + 1,
    gen' = gen, reaperAlive' = reaperAlive, lastStart' = lastStart, usedGenerations' = usedGenerations, lost' = lost,
    reportsSent' = reportsSent, reportsDelivered' = reportsDelivered, fenced' = fenced,
    callInc' = callInc, callGeneration' = callGeneration, callInstance' = callInstance, physicalLive' = physicalLive,
    instance' = instance, retired' = retired, retirements' = retirements,
    cgroupKilled' = cgroupKilled, cgroupEmpty' = cgroupEmpty, cgroupSent' = cgroupSent, cgroupAccepted' = cgroupAccepted,
    badStopComplete' = badStopComplete, badRetiredStart' = badRetiredStart, keepLaunchExceptClosed,
    pendingDeath' = pendingDeath, settledThrough' = settledThrough, settledBasis' = settledBasis,
    closedLaunch' = if (released) closedLaunch.union(Set(trackedAttempt(busyCall))) else closedLaunch,
    keptProofs' = keptProofs,
  }

  pure val RELEASED = Set(false, true)

  def crashPicks(released: bool): Set[Set[str]] = startingIn(crashRecords(released)).powerset()

  action exCrash: bool =
    nondet released = RELEASED.oneOf()
    nondet dropped = crashPicks(released).oneOf()
    exCrashWith(released, dropped)

  def runCrashRecords(cmd: Cmd): str -> str =
    if (cmd.kind == "run") records.set(cmd.call, "starting") else records

  def runCrashPicks(cmd: Cmd): Set[Set[str]] = startingIn(runCrashRecords(cmd)).powerset()

  def reservableCall(c: str): bool =
    planned(c) and not(cancelled(turnOf(c))) and not(startedIn(c)) and not(finished(c))

  // An unresolved right may still fork. A handed-off child can have an unopened gate.
  def callAttemptOpen(c: str): bool =
    reservedLaunch.exists(t => t.call == c and not(closedLaunch.contains(t)))

  def callAttemptBlocksAnother(c: str): bool =
    reservedLaunch.exists(t => t.call == c and attemptMayHaveChild(t))

  // The receipt survives its first consume. Only a reserved right that is still open can fork.
  def runTicketAvailable(c: str): bool =
    val tkt = runTicket(c)
    not(claimedLaunch.contains(tkt)) and not(closedLaunch.contains(tkt)) and
      (reservedLaunch.contains(tkt) or not(callAttemptBlocksAnother(c)))

  def runTicketUnreserved(c: str): bool =
    not(reservedLaunch.contains(runTicket(c)))

  // A crash after the reservation committed and before the start. The reservation belongs to the
  // incarnation that wrote it; the restart then registers the next one.
  //
  // This step takes a fork right. A fresh admission commits a reservation first. A Stop
  // closes admission (a new reservation and a consume are refused, P1006), so the
  // step needs no Stop pending. Work admitted before the Stop keeps its crashes: this step taken
  // before `stopRequest` reaches the same state as a reservation, the Stop and then the crash,
  // because the Stop revokes only unconsumed tickets and this one is consumed in the step;
  // `exCrashWith` crashes a busy Run during the Stop; and a replayed reservation of an attempt
  // admitted before the Stop is `dupReserveLaunch`, which writes nothing and checks no Stop.
  action exRunCrash(cmd: Cmd, dropped: Set[str]): bool = all {
    crashes < MAX_CRASHES,
    currentInc < MAX_CRASHES + 1,
    cmd.kind == "run",
    inbox.contains(cmd),
    val reserves = runTicketUnreserved(cmd.call)
    reserves implies (fenceOk(cmd.epoch) and reservableCall(cmd.call)),
    runTicketAvailable(cmd.call),
    busyCall == "",
    not(stale(cmd)),
    records.get(cmd.call) == "none",
    canSpawn(currentInc), not(stopPending),
    runHasReaper(cmd),
    val opens = runOpensGeneration(cmd)
    val tkt = runTicket(cmd.call)
    val reservations = runReservations(opens, runTicketUnreserved(cmd.call), tkt)
    all {
      dropped.subseteq(startingIn(runCrashRecords(cmd))),
      inbox' = Set(), busyCall' = "", busyEpoch' = 0, newest' = newestWith(cmd),
      records' = without(runCrashRecords(cmd), dropped),
      keptProofs' = keptProofs.filter(p => p.call != cmd.call),
      crashes' = crashes + 1,
      keepGw, keepLease, keepDrivers, keepLog, keepGhostOnly, keepStop,
      writeRows(reservations.size(), reservations),
      currentInc' = currentInc + 1,
      gen' = gen.set(currentInc, nextGeneration(currentInc)), reaperAlive' = reaperAlive.set(currentInc, true),
      lastStart' = lastStart,
      lastReserve' = lastReserve.set(currentInc, lastReserve.get(currentInc) + reservations.size()),
      usedGenerations' = usedGenerations.union(Set({ inc: currentInc, generation: nextGeneration(currentInc), instance: nextInstance(currentInc) })),
      callInc' = callInc.set(cmd.call, currentInc), callGeneration' = callGeneration.set(cmd.call, nextGeneration(currentInc)),
      callInstance' = callInstance.set(cmd.call, nextInstance(currentInc)),
      physicalLive' = physicalLive.union(Set(tkt)).union(if (opens) Set(runReaperTicket) else Set()),
      reservedLaunch' = reservedLaunch.union(reservations.map(e => e.ticket)),
      claimedLaunch' = claimedLaunch.union(Set(tkt)).union(if (opens) Set(runReaperTicket) else Set()),
      // A tracked child can remain at its gate without resolving the consumed attempt.
      closedLaunch' = if (opens) closedLaunch.union(Set(runReaperTicket)) else closedLaunch,
      dupLaunch' = if (runTicketUnreserved(cmd.call)) dupLaunch else dupLaunch.union(Set(tkt)),
      // Its consume is a launch, which a Stop forbids as `claimLaunch` does.
      badLaunch' = (badLaunch or stopPending), badDrain' = badDrain, drainIssued' = drainIssued,
      instance' = instance.set(currentInc, nextInstance(currentInc)), retired' = retired.exclude(Set(currentInc)),
      badRetiredStart' = (badRetiredStart or (retired.contains(currentInc) and nextInstance(currentInc) == instance.get(currentInc))),
      lost' = lost, reportsSent' = reportsSent, reportsDelivered' = reportsDelivered, fenced' = fenced,
      retirements' = retirements, cgroupKilled' = cgroupKilled, cgroupEmpty' = cgroupEmpty, cgroupSent' = cgroupSent, cgroupAccepted' = cgroupAccepted,
      badStopComplete' = badStopComplete,
      drainCovers' = drainCovers, pendingDeath' = pendingDeath, settledThrough' = settledThrough, settledBasis' = settledBasis,
    },
  }

  action machineLost: bool = all {
    crashes < MAX_CRASHES,
    currentInc < MAX_CRASHES + 1,
    inbox != Set() or busyCall != "" or keptProofs != Set() or CALLS.exists(c => records.get(c) != "none"),
    inbox' = Set(), busyCall' = "", busyEpoch' = 0, newest' = 0, records' = CALLS.mapBy(_ => "none"),
    keptProofs' = Set(),
    crashes' = crashes + 1,
    keepGw, keepLease, keepDrivers, keepLog, keepGhostOnly, keepStop, keepSeq,
    currentInc' = currentInc + 1, reaperAlive' = reaperAlive.set(currentInc, false),
    gen' = gen, lastStart' = lastStart, usedGenerations' = usedGenerations, lost' = lost,
    reportsSent' = reportsSent, reportsDelivered' = reportsDelivered, fenced' = fenced,
    callInc' = callInc, callGeneration' = callGeneration, callInstance' = callInstance, physicalLive' = physicalLive,
    instance' = instance, retired' = retired, retirements' = retirements,
    cgroupKilled' = cgroupKilled, cgroupEmpty' = cgroupEmpty, cgroupSent' = cgroupSent, cgroupAccepted' = cgroupAccepted, badStopComplete' = badStopComplete, badRetiredStart' = badRetiredStart, keepLaunch,
  }

  // --- Launch tickets ---
  // An accepted reservation is durable before any fork. It binds one admission to the executor
  // incarnation, the generation and the cgroup instance it may fork into, and it advances the
  // evidence watermark, so a report whose cutoff predates it cannot settle the session. An empty
  // call names a reaper or helper launch, which has no planned call and no start record.
  // A replacement reaper can select a fresh instance. A helper uses the open reaper's instance.
  def launchInstance(c: str): int =
    if (c == "") nextInstance(currentInc) else instance.get(currentInc)

  def launchGeneration(c: str): int =
    if (c == "") gen.get(currentInc) + 1 else max(1, gen.get(currentInc))

  action reserveLaunch(c: str): bool = reserveLaunchAt(c, launchGeneration(c))

  // For a requested kernel cgroup ID, use the incarnation and local instance where the ID was
  // first recorded. A later same-host registration can still name that ID in its request.
  def cgroupIDRetired(id: Death): bool =
    retirements.exists(r => r.inc == id.inc and r.instance == id.instance)

  action reserveLaunchAt(c: str, requested: int): bool =
    reserveLaunchIn(c, requested, { inc: currentInc, instance: launchInstance(c) })

  action reserveLaunchIn(c: str, requested: int, id: Death): bool = all {
    not(cgroupIDRetired(id)),
    c == "" or c == HELPER or CALLS.contains(c),
    // A standalone reservation uses the current lease epoch.
    leaseLive,
    not(fenced.contains(currentInc)),
    requested.in(GENERATIONS),
    not(stopPending), c == "" or not(retired.contains(currentInc)),
    if (c == "") requested == gen.get(currentInc) + 1 and nextGenerationAllowed(currentInc)
    else gen.get(currentInc) > 0 and requested == launchGeneration(c) and not(generationDrained(currentInc)),
    val tkt = { call: c, inc: currentInc, generation: requested, instance: launchInstance(c) }
    all {
      not(reservedLaunch.contains(tkt)),
      // A call admission comes from a Run of a call the log planned; a reaper or helper launch
      // plans no call.
      CALLS.contains(c) implies (reservableCall(c) and records.get(c) == "none" and not(callAttemptBlocksAnother(c))),
      gen' = if (c == "") gen.set(currentInc, requested) else gen,
      reservedLaunch' = reservedLaunch.union(Set(tkt)),
      badLaunch' = (badLaunch or sealedAdmission(currentInc)),
    },
    lastStart' = lastStart,
    lastReserve' = lastReserve.set(currentInc, lastReserve.get(currentInc) + 1),
    drainCovers' = drainCovers, pendingDeath' = pendingDeath, settledThrough' = settledThrough, settledBasis' = settledBasis,
    claimedLaunch' = claimedLaunch, closedLaunch' = closedLaunch, dupLaunch' = dupLaunch,
    badDrain' = badDrain, drainIssued' = drainIssued,
    currentInc' = currentInc, reaperAlive' = if (c == "") reaperAlive.set(currentInc, false) else reaperAlive,
    usedGenerations' = usedGenerations, lost' = lost, reportsSent' = reportsSent, reportsDelivered' = reportsDelivered,
    fenced' = fenced, callInc' = callInc, callGeneration' = callGeneration, callInstance' = callInstance,
    physicalLive' = physicalLive, instance' = instance.set(currentInc, launchInstance(c)), retired' = retired.exclude(Set(currentInc)),
    retirements' = retirements,
    cgroupKilled' = cgroupKilled, cgroupEmpty' = cgroupEmpty, cgroupSent' = cgroupSent, cgroupAccepted' = cgroupAccepted,
    badStopComplete' = badStopComplete, badRetiredStart' = badRetiredStart,
    keepGw, keepLease, keepDrivers, keepEx, keepLog, keepCrashes, keepGhostOnly, keepStop,
    reserveRow({ call: c, inc: currentInc, generation: requested, instance: launchInstance(c) }),
  }

  // The same reservation again returns the receipt the log already holds: no second fork right,
  // and no new watermark.
  action dupReserveLaunch(t: Process): bool = dupReserveLaunchWithWorkspace(t, true)

  action dupReserveLaunchWithWorkspace(t: Process, workspaceMatches: bool): bool = all {
    CALLS.contains(t.call) implies workspaceMatches,
    reservedLaunch.contains(t),
    t.inc == currentInc, not(fenced.contains(t.inc)),
    dupLaunch' = dupLaunch.union(Set(t)),
    reservedLaunch' = reservedLaunch, claimedLaunch' = claimedLaunch, closedLaunch' = closedLaunch,
    badLaunch' = badLaunch, badDrain' = badDrain, drainIssued' = drainIssued,
    lastReserve' = lastReserve, drainCovers' = drainCovers, pendingDeath' = pendingDeath, settledThrough' = settledThrough, settledBasis' = settledBasis,
    reaperAlive' = reaperAlive, lost' = lost, reportsSent' = reportsSent, reportsDelivered' = reportsDelivered,
    physicalLive' = physicalLive, keepReaperFixedNoLaunch,
    keepGw, keepLease, keepDrivers, keepEx, keepLog, keepCrashes, keepGhostOnly, keepStop, keepSeq,
  }

  // The single-use consume. One designated launcher takes the fork right once; a sealed admission
  // or a revoked ticket refuses it.
  action claimLaunch(t: Process): bool = all {
    reservedLaunch.contains(t),
    not(claimedLaunch.contains(t)),
    not(closedLaunch.contains(t)),
    // A stop, a hold or an ancestor block refuses the consume, not only a retirement.
    not(stopPending),
    not(sealedAdmission(t.inc)),
    not(fenced.contains(t.inc)),
    t.inc == currentInc,
    t.call == "" or handedOffReaper(t),
    claimedLaunch' = claimedLaunch.union(Set(t)),
    badLaunch' = (badLaunch or claimedLaunch.contains(t) or closedLaunch.contains(t) or stopPending),
    reservedLaunch' = reservedLaunch, closedLaunch' = closedLaunch, dupLaunch' = dupLaunch,
    badDrain' = badDrain, drainIssued' = drainIssued,
    lastReserve' = lastReserve, drainCovers' = drainCovers, pendingDeath' = pendingDeath, settledThrough' = settledThrough, settledBasis' = settledBasis,
    reaperAlive' = reaperAlive, lost' = lost, reportsSent' = reportsSent, reportsDelivered' = reportsDelivered,
    physicalLive' = physicalLive, keepReaperFixedNoLaunch,
    keptProofs' = keptProofs.exclude(Set(t)),
    keepGw, keepLease, keepDrivers, keepExCore, keepLog, keepCrashes, keepGhostOnly, keepStop, keepSeq,
  }

  // A tracked handoff closes the right: the launcher proves the child exists and hands it over.
  // Only a reaper or helper launch takes this path; a call's fork carries its own start record.
  action handoffLaunch(t: Process): bool = handoffLaunchWithChild(t, true)

  action handoffLaunchWithChild(t: Process, validChild: bool): bool = all {
    reservedLaunch.contains(t),
    claimedLaunch.contains(t),
    not(closedLaunch.contains(t)),
    validChild,
    t.call == "" or t.call == HELPER,
    t.inc == currentInc,
    gen.get(t.inc) == t.generation,
    instance.get(t.inc) == t.instance,
    // This action includes the fork. A helper cannot use a sealed or departed reaper, even
    // when the log has yet to discharge its consumed right with the report.
    t.call != HELPER or handedOffReaper(t),
    not(physicalLive.contains(t)),
    closedLaunch' = closedLaunch.union(Set(t)),
    physicalLive' = physicalLive.union(Set(t)),
    usedGenerations' = usedGenerations.union(Set({ inc: t.inc, generation: t.generation, instance: t.instance })),
    gen' = gen, reaperAlive' = reaperAlive.set(t.inc, true),
    reservedLaunch' = reservedLaunch, claimedLaunch' = claimedLaunch, dupLaunch' = dupLaunch,
    badLaunch' = badLaunch, badDrain' = badDrain, drainIssued' = drainIssued,
    currentInc' = currentInc, lastStart' = lastStart, lost' = lost,
    lastReserve' = lastReserve, drainCovers' = drainCovers, pendingDeath' = pendingDeath, settledThrough' = settledThrough, settledBasis' = settledBasis,
    reportsSent' = reportsSent, reportsDelivered' = reportsDelivered, fenced' = fenced,
    callInc' = callInc, callGeneration' = callGeneration, callInstance' = callInstance,
    instance' = instance, retired' = retired, retirements' = retirements,
    cgroupKilled' = cgroupKilled, cgroupEmpty' = cgroupEmpty, cgroupSent' = cgroupSent, cgroupAccepted' = cgroupAccepted,
    badStopComplete' = badStopComplete, badRetiredStart' = badRetiredStart,
    keepGw, keepLease, keepDrivers, keepEx, keepLog, keepCrashes, keepGhostOnly, keepStop, keepSeq,
  }

  // The replacement can record the child the surviving reaper cloned before the Run crashed.
  // The child's wrapper may still hold its gate with no committed tool_started.
  action adoptHandoff(t: Process): bool = all {
    CALLS.contains(t.call), t.inc < currentInc, not(fenced.contains(currentInc)), not(fenced.contains(t.inc)),
    launchOpen(t), physicalLive.contains(t),
    closedLaunch' = closedLaunch.union(Set(t)),
    keepReaperCore, keepLaunchExceptClosed,
    physicalLive' = physicalLive, badStopComplete' = badStopComplete, badRetiredStart' = badRetiredStart,
    pendingDeath' = pendingDeath, settledThrough' = settledThrough, settledBasis' = settledBasis,
    keepGw, keepLease, keepDrivers, keepEx, keepLog, keepCrashes, keepGhostOnly, keepStop,
    writeRows(0, Set(handoffMark(t))),
  }

  // An abort closes the right only where no process was forked. A disconnected launcher that
  // cannot prove this leaves the right open.
  action abortLaunch(t: Process): bool = all {
    launchOpen(t),
    not(physicalLive.contains(t)), not(callChildTracked(t)),
    closeBeforeRelease(t, Set()),
  }

  action closeExecFailed(t: Process, leaf: int): bool = all {
    launchOpen(t), t.inc == currentInc, not(fenced.contains(currentInc)),
    t.call == HELPER or CALLS.contains(t.call),
    not(physicalLive.contains(t)), not(callChildTracked(t)),
    leaf > 0, leaf != t.instance,
    closeBeforeRelease(t, Set({ ticket: t, kind: "exec_failed", seq: 0, leaf: leaf })),
  }

  action closeBeforeRelease(t: Process, events: Set[TicketEvent]): bool = all {
    val cl = closedLaunch.union(Set(t))
    // An abort that closes the last open right is itself a final discharge, so it carries the
    // aggregate in the same transition.
    val settles = settlesOnClose(t.inc, Set(t))
    all {
      closedLaunch' = cl,
      settledThrough' = if (settles) settledThrough.set(t.inc, watermarkOf(t.inc)) else settledThrough,
      settledBasis' = if (settles) settledBasis.set(t.inc, basisWith(t.inc, cgroupAccepted)) else settledBasis,
      writeRows(if (settles) 1 else 0, events),
    },
    reservedLaunch' = reservedLaunch, claimedLaunch' = claimedLaunch, dupLaunch' = dupLaunch,
    badLaunch' = badLaunch, badDrain' = badDrain, drainIssued' = drainIssued,
    lastReserve' = lastReserve, drainCovers' = drainCovers, pendingDeath' = pendingDeath,
    reaperAlive' = reaperAlive, lost' = lost, reportsSent' = reportsSent, reportsDelivered' = reportsDelivered,
    physicalLive' = physicalLive, keepReaperFixedNoLaunch,
    keepGw, keepLease, keepDrivers, keepEx, keepLog, keepCrashes, keepGhostOnly, keepStop,
  }
}
