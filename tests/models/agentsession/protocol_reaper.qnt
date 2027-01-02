module protocol_reaper {
  import protocol_state.* from "./protocol_state"
  export protocol_state.* // Quint 0.35.0 needs this export: README, "Files and modules".
  action reaperDies(i: int): bool = all {
    INCARNATIONS.contains(i), reaperAlive.get(i), gen.get(i) > 0,
    reaperAlive' = reaperAlive.set(i, false),
    lost' = lost, reportsSent' = reportsSent, reportsDelivered' = reportsDelivered, physicalLive' = physicalLive,
    keepReaperFixed, keepStop,
    keepGw, keepLease, keepDrivers, keepEx, keepLog, keepCrashes, keepGhostOnly, keepSeq,
  }

  action processesLost(i: int): bool = all {
    INCARNATIONS.contains(i), gen.get(i) > 0, not(reaperAlive.get(i)),
    val current = usedGenerations.filter(g => g.inc == i and g.generation == gen.get(i))
    all {
      current != Set(), current.intersect(lost) == Set(),
      not(reportsSent.exists(r => r.inc == i and r.generation == gen.get(i))),
      lost' = lost.union(current),
    },
    reaperAlive' = reaperAlive, reportsSent' = reportsSent, reportsDelivered' = reportsDelivered, physicalLive' = physicalLive,
    keepReaperFixed, keepStop,
    keepGw, keepLease, keepDrivers, keepEx, keepLog, keepCrashes, keepGhostOnly, advanceLog(1),
  }

  action endProcesses(i: int): bool = any {
    all { stopPending, endReaperGeneration(i, pendingStops) },
    all {
      INCARNATIONS.contains(i), busyCall == "",
      not(stopPending) or not(reaperAlive.get(i)),
      val proofs = proofSettlements(CALLS, newest)
      all {
        proofs != Set(),
        settleProofs(proofs, pendingDeath),
      },
      reaperAlive' = reaperAlive, lost' = lost, reportsSent' = reportsSent, reportsDelivered' = reportsDelivered,
      physicalLive' = physicalLive, keepReaperFixedNoLaunch,
      keepGw, keepLease, keepDrivers, keepExCore, keepCrashes, keepGhostOnly, keepStop,
    },
  }

  action endIdleGeneration(i: int): bool = all {
    not(stopPending), i == currentInc, running == 0,
    reaperDrains.exists(d => d.report.inc == i and d.report.generation == gen.get(i) and
      d.report.request == 0 and not(d.answered)),
    not(reservedLaunch.exists(t => t.inc == i and t.generation == gen.get(i) and not(closedLaunch.contains(t)))),
    endReaperGeneration(i, Set(0)),
  }

  action endReaperGeneration(i: int, requests: Set[int]): bool = all {
    INCARNATIONS.contains(i), reaperAlive.get(i), gen.get(i) > 0, busyCall == "",
    reaperAlive' = reaperAlive.set(i, false),
    physicalLive' = physicalLive.filter(p => p.inc != i or p.generation != gen.get(i)),
    // The cutoff is the log sequence of the last `tool_started` this exact generation committed,
    // and 0 where it started none. It is read from the generation's own record, never from the
    // incarnation's watermark and never from a call's latest placement. Each pending request has
    // its own challenge (`stop_drains` is unique on the request, the incarnation and the
    // generation), so the reaper answers each under that request, all with the one cutoff.
    reportsSent' = reportsSent.union(requests.map(k => reaperReceipt(i, k))),
    reportsDelivered' = reportsDelivered, lost' = lost,
    // The recovery pass writes before the reaper starts ending processes. In particular, the
    // process removals of this step do not help the proof's own evidence transaction settle.
    settleProofs(proofSettlements(CALLS, newest), pendingDeath),
    keepReaperFixedNoLaunch, keepStop,
    keepGw, keepLease, keepDrivers, keepExCore, keepCrashes, keepGhostOnly,
  }

  // A reaper report is accepted only for the incarnation's current generation, with exactly the
  // cutoff that generation's own record holds, and never for a generation recorded lost.
  def reportAccepted(r: ReaperReport): bool =
    r.generation == gen.get(r.inc) and r.cutoff == cutoffOf(r.inc, r.generation) and
    not(lost.exists(g => g.inc == r.inc and g.generation == r.generation))

  action deliverReportOne(r: ReaperReport): bool = all {
    reportsSent.contains(r),
    r.request != 0,
    // An observation answering a pending challenge uses the authenticated route. Keep the
    // legacy route for unchallenged observations and replays without a new row.
    pendingReaperDrain(r) == Set(),
    deliverReaperReport(r, false),
  }

  action deliverReaperReport(r: ReaperReport, drained: bool): bool = all {
    val accepted = reportAccepted(r)
    val rd = if (accepted) reportsDelivered.union(Set(r)) else reportsDelivered
    // The aggregate commits with the discharge that completes it, and an accepted report is the
    // durable positive observation that answers an unanswered death.
    val cleared = if (accepted) pendingDeath.filter(d => not(answeredBy(d, r))) else pendingDeath
    val marks = if (drained) drainedReportMarks(r) else Set()
    val closed = closedLaunch.union(marks.map(e => e.ticket))
    val settles = dischargedAfter(r.inc, rd, cgroupAccepted, closed, physicalLive, cleared) and
      settledThrough.get(r.inc) < watermarkOf(r.inc)
    all {
      pendingDeath' = cleared,
      reportsDelivered' = rd,
      closedLaunch' = closed,
      settledThrough' = if (settles) settledThrough.set(r.inc, watermarkOf(r.inc)) else settledThrough,
      settledBasis' = if (settles) settledBasis.set(r.inc, basisWith(r.inc, cgroupAccepted)) else settledBasis,
      if (drained) all {
        val pending = pendingReaperDrain(r)
        all {
          reaperDrains' = reaperDrains.exclude(pending).union(pending.map(d => { ...d, answered: true })),
          drainedGenerations' = drainedGenerations.union(usedGenerations.filter(g =>
            g.inc == r.inc and g.generation == r.generation)),
          ticketEvents' = ticketEvents.union(marks),
          rowSeq' = rowSeq + 1 + (if (settles and marks != Set()) 1 else 0),
          genStarts' = genStarts,
        },
      } else advanceLog(if (not(reportsDelivered.contains(r)) and accepted) 1 else 0),
    },
    reaperAlive' = reaperAlive, lost' = lost, reportsSent' = reportsSent, physicalLive' = physicalLive,
    keepReaperFixedNoLaunch, keepLaunchExceptClosed, keepStopCore, keepStopInputs,
    refusedBefore' = refusedBefore, completedAfterRefusal' = completedAfterRefusal, stoppedOnce' = stoppedOnce,
    continuedAfterCompletion' = continuedAfterCompletion, badTurnAfterCut' = badTurnAfterCut,
    stopCancelledTurns' = stopCancelledTurns, completedWithFence' = completedWithFence, fenceClosedCalls' = fenceClosedCalls,
    oldReportRedelivered' = (oldReportRedelivered or
      (stopPending and stopCount >= 2 and reportsDelivered.contains(r) and r.generation < gen.get(r.inc) and r.cutoff < lastStartSeqOf(r.inc))),
    keepModel,
    keepGw, keepLease, keepDrivers, keepEx, keepLog, keepCrashes, keepGhostOnly,
  }

  action deliverReport: bool = all {
    reportsSent != Set(),
    nondet r = reportsSent.oneOf()
    deliverReportOne(r),
  }

  action deliverDrainedReport: bool = all {
    reaperDrains != Set(),
    nondet drain = reaperDrains.oneOf()
    deliverDrainedReportOne(drain.report),
  }

  def reaperReceipt(i: int, k: int): ReaperReport =
    { inc: i, generation: gen.get(i), request: k, cutoff: cutoffOf(i, gen.get(i)) }

  def reaperTickets(r: ReaperReport): Set[Process] =
    reservedLaunch.filter(t => t.inc == r.inc and t.generation == r.generation)

  action confirmReaperDrained(i: int, k: int): bool = all {
    INCARNATIONS.contains(i), gen.get(i) > 0, reaperAlive.get(i), not(fenced.contains(i)),
    val r = reaperReceipt(i, k)
    val tickets = reaperTickets(r)
    all {
      not(reaperDrains.exists(d => d.report == r)),
      if (k == 0) i == currentInc and not(stopPending) and tickets.subseteq(closedLaunch)
      else pendingStops.contains(k) and
        tickets.filter(t => t.call == "").subseteq(closedLaunch),
      reaperDrains' = reaperDrains.union(Set({ report: r, covers: coveredBy(tickets), answered: false })),
    },
    rowSeq' = rowSeq, genStarts' = genStarts, ticketEvents' = ticketEvents, drainedGenerations' = drainedGenerations,
    keepGw, keepLease, keepDrivers, keepEx, keepLog, keepCrashes, keepGhost,
  }

  def pendingReaperDrain(r: ReaperReport): Set[ReaperDrain] =
    reaperDrains.filter(d => d.report == r and not(d.answered))

  def drainedReportMarks(r: ReaperReport): Set[TicketEvent] =
    if (r.inc != currentInc) Set()
    else pendingReaperDrain(r).fold(Set(), (acc, d) => acc.union(dischargeMarks(reaperTickets(r), d.covers)))

  action deliverDrainedReportOne(r: ReaperReport): bool = all {
    reportsSent.contains(r),
    pendingReaperDrain(r) != Set(), reportAccepted(r), not(fenced.contains(r.inc)),
    if (r.request == 0) not(stopPending) and reaperTickets(r).subseteq(closedLaunch)
    else pendingStops.contains(r.request),
    deliverReaperReport(r, true),
  }

  // Whether request k retired incarnation i's current instance.
  def retiredFor(i: int, k: int): bool =
    retirements.exists(x => x.inc == i and x.instance == instance.get(i) and x.request == k)

  // A retirement names its request, which must be pending (`cgroup_retired`: "no pending stop
  // names this retirement"). A second request retires the instance again under its own request
  // and head; the instance stays the one the first retirement sealed.
  action cgroupRetired(i: int, k: int): bool = all {
    // A cgroup exists once an admission was accepted, with or without a fork.
    INCARNATIONS.contains(i), pendingStops.contains(k), not(retiredFor(i, k)),
    gen.get(i) > 0 or reservedLaunch.exists(t => t.inc == i),
    retired' = retired.union(Set(i)),
    // The retirement head: where the log stood when this request sealed admission, not the
    // aggregate's start count.
    retirements' = retirements.union(Set({ inc: i, instance: instance.get(i), request: k, cutoff: rowSeq })),
    currentInc' = currentInc, gen' = gen, reaperAlive' = reaperAlive, lastStart' = lastStart,
    usedGenerations' = usedGenerations, lost' = lost, reportsSent' = reportsSent, reportsDelivered' = reportsDelivered,
    fenced' = fenced, callInc' = callInc, callGeneration' = callGeneration, callInstance' = callInstance, physicalLive' = physicalLive,
    instance' = instance, cgroupKilled' = cgroupKilled, cgroupEmpty' = cgroupEmpty, cgroupSent' = cgroupSent, cgroupAccepted' = cgroupAccepted,
    badStopComplete' = badStopComplete, badRetiredStart' = badRetiredStart, keepStop,
    // Retirement seals admission: every reservation that no launcher has consumed is revoked.
    closedLaunch' = closedLaunch.union(reservedLaunch.filter(t => t.inc == i and not(claimedLaunch.contains(t)))),
    reservedLaunch' = reservedLaunch, claimedLaunch' = claimedLaunch, dupLaunch' = dupLaunch,
    badLaunch' = badLaunch, badDrain' = badDrain, drainIssued' = drainIssued,
    lastReserve' = lastReserve, drainCovers' = drainCovers, pendingDeath' = pendingDeath, settledThrough' = settledThrough, settledBasis' = settledBasis,
    keepGw, keepLease, keepDrivers, keepEx, keepLog, keepCrashes, keepGhostOnly, advanceLog(1),
  }

  // Request k's retirement of incarnation i's current instance, as the receipt its group challenge
  // and report carry: that retirement's own head is the cutoff.
  def cgroupReceipt(i: int, k: int): CgroupReport =
    { inc: i, instance: instance.get(i), request: k,
      cutoff: retirements.filter(x => x.inc == i and x.instance == instance.get(i) and x.request == k)
        .fold(0, (acc, x) => max(acc, x.cutoff)) }

  def groupProcess(p: Process, r: CgroupReport): bool =
    p.call != "" and p.inc == r.inc and p.instance == r.instance

  def groupHasProcesses(r: CgroupReport): bool =
    physicalLive.exists(p => groupProcess(p, r))

  action keepCgroupFixedNoLaunch = all {
    currentInc' = currentInc, gen' = gen, lastStart' = lastStart,
    usedGenerations' = usedGenerations, lost' = lost, reportsSent' = reportsSent, reportsDelivered' = reportsDelivered,
    fenced' = fenced, callInc' = callInc, callGeneration' = callGeneration, callInstance' = callInstance,
    instance' = instance, retired' = retired, retirements' = retirements,
    badStopComplete' = badStopComplete, badRetiredStart' = badRetiredStart, keepStop,
    keepGw, keepLease, keepDrivers, keepEx, keepLog, keepCrashes, keepGhostOnly,
  }

  action keepCgroupFixed = all { keepCgroupFixedNoLaunch, keepLaunch }

  // ConfirmDrained. Under the stop's own serialization, after request k's retirement has sealed
  // admission and every matching fork right is closed, the log issues one challenge bound to this
  // incarnation, instance, pending request and that retirement's cutoff. Each pending request has
  // its own. The observer gets it before it looks.
  action confirmDrained(i: int, k: int): bool = all {
    INCARNATIONS.contains(i), pendingStops.contains(k), retired.contains(i), retiredFor(i, k),
    val r = cgroupReceipt(i, k)
    all {
      not(drainIssued.contains(r)),
      openRights(i, r.instance) == Set(),
      drainIssued' = drainIssued.union(Set(r)),
      // The coverage is private to the drain: it snapshots every sealed reservation of this
      // incarnation once its outside rights are closed, and no row carries it.
      drainCovers' = drainCovers.set(i, lastReserve.get(i)),
      badDrain' = (badDrain or openRights(i, r.instance) != Set()),
    },
    reservedLaunch' = reservedLaunch, claimedLaunch' = claimedLaunch, closedLaunch' = closedLaunch,
    dupLaunch' = dupLaunch, badLaunch' = badLaunch,
    lastReserve' = lastReserve, pendingDeath' = pendingDeath,
    settledThrough' = settledThrough, settledBasis' = settledBasis,
    reaperAlive' = reaperAlive, physicalLive' = physicalLive, cgroupKilled' = cgroupKilled,
    cgroupEmpty' = cgroupEmpty, cgroupSent' = cgroupSent, cgroupAccepted' = cgroupAccepted,
    keepCgroupFixedNoLaunch, keepSeq,
  }

  // The aggregate discharge reads `protocol_state`'s shared definitions, so every transition that
  // can complete a discharge settles in the same step.

  def dischargedIn(i: int): bool = dischargedWith(i, reportsDelivered, cgroupAccepted)

  def basisIn(i: int): str = basisWith(i, cgroupAccepted)

  // The aggregate commits with the discharge that completes it, so no state stands between them.
  // This action covers the discharges that write no evidence row of their own.
  action settleEvidence(i: int): bool = all {
    INCARNATIONS.contains(i),
    dischargedIn(i),
    settledThrough.get(i) < watermarkOf(i),
    settledThrough' = settledThrough.set(i, watermarkOf(i)),
    settledBasis' = settledBasis.set(i, basisIn(i)),
    reservedLaunch' = reservedLaunch, claimedLaunch' = claimedLaunch, closedLaunch' = closedLaunch,
    dupLaunch' = dupLaunch, badLaunch' = badLaunch, badDrain' = badDrain, drainIssued' = drainIssued,
    lastReserve' = lastReserve, drainCovers' = drainCovers, pendingDeath' = pendingDeath,
    reaperAlive' = reaperAlive, physicalLive' = physicalLive, cgroupKilled' = cgroupKilled,
    cgroupEmpty' = cgroupEmpty, cgroupSent' = cgroupSent, cgroupAccepted' = cgroupAccepted,
    keepCgroupFixedNoLaunch, advanceLog(1),
  }

  action cgroupKill(i: int, k: int): bool = all {
    INCARNATIONS.contains(i), pendingStops.contains(k), retired.contains(i), retiredFor(i, k),
    val r = cgroupReceipt(i, k)
    all {
      drainIssued.contains(r),
      not(cgroupKilled.contains(r)),
      cgroupKilled' = cgroupKilled.union(Set(r)),
      physicalLive' = physicalLive.filter(p => not(groupProcess(p, r))),
      // The kill ends processes; only an observation of this same instance answers for them.
      pendingDeath' = pendingDeath.union(Set({ inc: i, instance: r.instance })),
    },
    reaperAlive' = reaperAlive, cgroupEmpty' = cgroupEmpty, cgroupSent' = cgroupSent, cgroupAccepted' = cgroupAccepted,
    reservedLaunch' = reservedLaunch, claimedLaunch' = claimedLaunch, closedLaunch' = closedLaunch,
    dupLaunch' = dupLaunch, badLaunch' = badLaunch, badDrain' = badDrain, drainIssued' = drainIssued,
    lastReserve' = lastReserve, drainCovers' = drainCovers,
    settledThrough' = settledThrough, settledBasis' = settledBasis,
    keepCgroupFixedNoLaunch, keepSeq,
  }

  action cgroupObserveEmpty(i: int, k: int): bool = all {
    INCARNATIONS.contains(i), pendingStops.contains(k), retired.contains(i), retiredFor(i, k),
    val r = cgroupReceipt(i, k)
    all {
      cgroupKilled.contains(r), not(cgroupEmpty.contains(r)), not(groupHasProcesses(r)),
      drainIssued.contains(r),
      cgroupEmpty' = cgroupEmpty.union(Set(r)),
      badDrain' = (badDrain or not(drainIssued.contains(r)) or openRights(r.inc, r.instance) != Set()),
    },
    reservedLaunch' = reservedLaunch, claimedLaunch' = claimedLaunch, closedLaunch' = closedLaunch,
    dupLaunch' = dupLaunch, badLaunch' = badLaunch, drainIssued' = drainIssued,
    lastReserve' = lastReserve, drainCovers' = drainCovers, pendingDeath' = pendingDeath, settledThrough' = settledThrough, settledBasis' = settledBasis,
    reaperAlive' = reaperAlive, physicalLive' = physicalLive, cgroupKilled' = cgroupKilled,
    cgroupSent' = cgroupSent, cgroupAccepted' = cgroupAccepted, keepCgroupFixedNoLaunch, keepSeq,
  }

  action cgroupEnded(i: int, k: int): bool = all {
    INCARNATIONS.contains(i), pendingStops.contains(k), retired.contains(i), retiredFor(i, k),
    val r = cgroupReceipt(i, k)
    all {
      cgroupEmpty.contains(r), not(cgroupSent.contains(r)),
      cgroupSent' = cgroupSent.union(Set(r)),
    },
    reaperAlive' = reaperAlive, physicalLive' = physicalLive, cgroupKilled' = cgroupKilled,
    cgroupEmpty' = cgroupEmpty, cgroupAccepted' = cgroupAccepted, keepCgroupFixed, keepSeq,
  }

  // The report validates against its own challenge: its request is still pending and retired
  // this instance (`processes_ended`, scope `session_cgroup`), the public cutoff is the log head
  // where that request's retirement sealed admission, and that head still has to sit at or above
  // every start this incarnation committed. The drain's private coverage must hold every sealed
  // reservation.
  def cgroupReportAccepted(r: CgroupReport): bool =
    cgroupEmpty.contains(r) and pendingStops.contains(r.request) and retired.contains(r.inc) and
    retirements.contains(r) and r.instance == instance.get(r.inc) and
    drainIssued.contains(r) and drainCovers.get(r.inc) >= lastReserve.get(r.inc) and
    r.cutoff >= lastStartSeqOf(r.inc)

  action deliverCgroupReportOne(r: CgroupReport): bool = all {
    cgroupSent.contains(r),
    val accepted = cgroupReportAccepted(r)
    val ca = if (accepted) cgroupAccepted.union(Set(r)) else cgroupAccepted
    // The aggregate commits with the discharge that completes it, and an accepted group report is
    // the durable positive observation that answers the kill.
    val cleared = if (accepted) pendingDeath.exclude(Set({ inc: r.inc, instance: r.instance })) else pendingDeath
    val marks = if (accepted and not(cgroupAccepted.contains(r))) groupDischargeMarks(r) else Set()
    val closed = closedLaunch.union(marks.map(e => e.ticket))
    // The reading covers the lost generations of the instance it names: their reaper is the one
    // that did not answer, which is why this evidence was collected at all, and the log clears
    // their loss against this exact instance (`agentsession_reaper_apply`, the session_cgroup
    // branch, and `agentsession_settle_reaper`, which takes a group report for the instance as
    // the discharge of its handed-off rights). A reaper that still answers is outside the
    // instance and no reading of it covers that reaper: its own generation's report ends it.
    val live = physicalLive.filter(p => not(accepted) or p.call != "" or p.inc != r.inc or
      p.instance != r.instance or not(lost.contains({ inc: p.inc, generation: p.generation, instance: p.instance })))
    val settles = dischargedAfter(r.inc, reportsDelivered, ca, closed, live, cleared) and
      settledThrough.get(r.inc) < watermarkOf(r.inc)
    all {
      cgroupAccepted' = ca,
      pendingDeath' = cleared,
      closedLaunch' = closed,
      physicalLive' = live,
      settledThrough' = if (settles) settledThrough.set(r.inc, watermarkOf(r.inc)) else settledThrough,
      settledBasis' = if (settles) settledBasis.set(r.inc, basisWith(r.inc, ca)) else settledBasis,
      writeRows(if (not(cgroupAccepted.contains(r)) and accepted)
        1 + (if (settles and marks != Set()) 1 else 0) else 0, marks),
    },
    reaperAlive' = reaperAlive, cgroupKilled' = cgroupKilled,
    cgroupEmpty' = cgroupEmpty, cgroupSent' = cgroupSent,
    keepCgroupFixedNoLaunch, keepLaunchExceptClosed,
  }

  // The cgroup observation does not cover a fork held by an outside reaper.
  def groupDischargeMarks(_r: CgroupReport): Set[TicketEvent] = Set()

  action deliverCgroupReport: bool = all {
    cgroupSent != Set(),
    nondet r = cgroupSent.oneOf()
    deliverCgroupReportOne(r),
  }

  action fenceExecutor(d: str, i: int): bool = all {
    INCARNATIONS.contains(i), stopPending, drvPhase.get(d) == "active", fenceOk(drvEpoch.get(d)),
    not(fenced.contains(i)), usedGenerations.exists(g => g.inc == i) or reservedLaunch.exists(t => t.inc == i),
    i < currentInc or lost.exists(g => g.inc == i) or not(reaperAlive.get(i)),
    val closed = CALLS.filter(c => callInc.get(c) == i and planned(c) and not(finished(c)))
    all {
      results' = CALLS.mapBy(c => if (closed.contains(c)) results.get(c) + 1 else results.get(c)),
      statuses' = CALLS.mapBy(c => if (closed.contains(c)) statuses.get(c).union(Set("may_have_run")) else statuses.get(c)),
      unreachableSettled' = unreachableSettled.union(closed),
      fenceClosedCalls' = fenceClosedCalls.union(closed),
      busyCall' = if (closed.contains(busyCall)) "" else busyCall,
      busyEpoch' = if (closed.contains(busyCall)) 0 else busyEpoch,
    },
    inbox' = inbox, newest' = newest,
    records' = CALLS.mapBy(c => if (callInc.get(c) == i) "none" else records.get(c)),
    keptProofs' = keptProofs,
    fenced' = fenced.union(Set(i)), physicalLive' = physicalLive.filter(p => p.inc != i),
    currentInc' = if (i == currentInc and currentInc < MAX_CRASHES + 1) currentInc + 1 else currentInc,
    reaperAlive' = reaperAlive.set(i, false),
    gen' = gen, lastStart' = lastStart, usedGenerations' = usedGenerations, lost' = lost,
    reportsSent' = reportsSent, reportsDelivered' = reportsDelivered, callInc' = callInc,
    callGeneration' = callGeneration, callInstance' = callInstance, instance' = instance,
    retired' = retired, retirements' = retirements,
    cgroupKilled' = cgroupKilled, cgroupEmpty' = cgroupEmpty, cgroupSent' = cgroupSent, cgroupAccepted' = cgroupAccepted,
    badStopComplete' = badStopComplete, badRetiredStart' = badRetiredStart,
    // A fence closes every fork right the fenced incarnation still holds.
    closedLaunch' = closedLaunch.union(claimedLaunch.filter(t => t.inc == i)).union(reservedLaunch.filter(t => t.inc == i)),
    reservedLaunch' = reservedLaunch, claimedLaunch' = claimedLaunch, dupLaunch' = dupLaunch,
    badLaunch' = badLaunch, badDrain' = badDrain, drainIssued' = drainIssued,
    lastReserve' = lastReserve, drainCovers' = drainCovers, pendingDeath' = pendingDeath, settledThrough' = settledThrough, settledBasis' = settledBasis,
    noteWrite(drvEpoch.get(d)), keepStopCore, keepStopInputs, keepInputs, keepTurns, keepPlans, keepStarted, keepCheckpoint,
    refusedBefore' = refusedBefore, completedAfterRefusal' = completedAfterRefusal, stoppedOnce' = stoppedOnce,
    continuedAfterCompletion' = continuedAfterCompletion, badTurnAfterCut' = badTurnAfterCut,
    stopCancelledTurns' = stopCancelledTurns, completedWithFence' = completedWithFence, oldReportRedelivered' = oldReportRedelivered,
    keepModel,
    keepGw, keepLease, keepDrivers, keepCrashes, keepGhostOnly,
    // The fence row, and one `tool_result` for each call it closes.
    writeRows(1 + CALLS.filter(c => callInc.get(c) == i and planned(c) and not(finished(c))).size(), fenceMarks(i)),
  }

}
