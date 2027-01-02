module protocol_state {
  const DRIVERS: Set[str]
  const CALLS: Set[str]
  const DELIVERIES: Set[str]
  const MAX_SENDS: str -> int
  const MAX_EPOCH: int
  const MAX_CRASHES: int

  assume SendsCoverDeliveries = MAX_SENDS.keys() == DELIVERIES

  type Cmd = { kind: str, call: str, calls: Set[str], epoch: int, driver: str }

  var pending: Set[str]
  var toAck: Set[str]
  var acked: Set[str]
  var sends: str -> int
  var cancelSent: bool
  var leaseEpoch: int
  var leaseLive: bool
  var drvEpoch: str -> int
  var drvPhase: str -> str
  var drvSent: str -> Set[str]
  var drvKilled: str -> Set[str]
  var drvMissing: str -> Set[str]
  var inbox: Set[Cmd]
  var busyCall: str
  var busyEpoch: int
  var newest: int
  var records: str -> str
  var inputs: str -> int
  var unseen: bool
  var turns: int
  var turnOver: bool
  var cancelAsked: bool
  var cancelledTurns: Set[int]
  var planTurn: str -> int
  var replyNo: str -> int
  var plannedBefore: str -> Set[str]
  var doneBefore: str -> Set[str]
  var plans: int
  var startEpoch: str -> int
  var startCancelled: Set[str]
  var results: str -> int
  var statuses: str -> Set[str]
  var unreachableSettled: Set[str]
  var maxEpoch: int
  var unfenced: bool
  var checkpointed: bool
  var coveredReplies: Set[str]
  var coveredResults: Set[str]
  var crashes: int
  var reconciledAt: str -> int
  var starts: str -> int
  var startedAfterOutcome: bool
  var startedAfterNewer: bool
  var startedAfterCancel: bool
  var dupSeen: Set[str]
  // The Stop requests the log holds pending, by request number. The gateway appends a request
  // whether or not another one is pending (`stoptree.go`, `requestStop`), and each completion
  // names the one request it completes (`completeStop`, `settleStop`).
  var pendingStops: Set[int]
  def stopPending: bool = pendingStops != Set()
  // The request numbers one run can reach: `stopRequest` stops at two.
  pure val REQUESTS = 1.to(2)
  var stopCount: int
  var stopCut: int
  var childrenDone: bool
  var completing: bool
  var waitingInputs: Set[str]
  var stopInputs: Set[str]
  var settlingInputs: Set[str]
  var settledInputs: Set[str]
  var consumedInputs: Set[str]
  var retryNeeded: bool
  var refusedBefore: bool
  var completedAfterRefusal: bool
  var stoppedOnce: bool
  var continuedAfterCompletion: bool
  var badTurnAfterCut: bool
  var stopCancelledTurns: Set[int]
  var completedWithFence: bool
  var fenceClosedCalls: Set[str]
  var oldReportRedelivered: bool
  pure val MODEL_ATTEMPTS = Set("a1", "a2")
  type ModelCharge = { attempt: str, usage: int, metered: bool, estimated: bool }
  var sentAttempts: Set[str]
  var pendingAttempts: Set[str]
  var modelCharges: Set[ModelCharge]
  var badModelAfterStop: bool
  pure val INCARNATIONS = 1.to(MAX_CRASHES + 1)
  pure val GENERATIONS = 1.to(CALLS.size() + MAX_CRASHES)
  type Generation = { inc: int, generation: int, instance: int }
  type Process = { call: str, inc: int, generation: int, instance: int }
  pure val HELPER = "helper"
  type TicketEvent = { ticket: Process, kind: str, seq: int, leaf: int }
  // A reaper challenge is one `stop_drains` row: the Stop request it was issued for, the
  // incarnation and the generation. Its report carries all three.
  type ReaperReport = { inc: int, generation: int, request: int, cutoff: int }
  type ReaperDrain = { report: ReaperReport, covers: int, answered: bool }
  type CgroupReport = { inc: int, instance: int, request: int, cutoff: int }
  type Death = { inc: int, instance: int }
  var currentInc: int
  var gen: int -> int
  var reaperAlive: int -> bool
  var lastStart: int -> int
  var usedGenerations: Set[Generation]
  var lost: Set[Generation]
  var reportsSent: Set[ReaperReport]
  var reportsDelivered: Set[ReaperReport]
  var fenced: Set[int]
  var callInc: str -> int
  var callGeneration: str -> int
  var callInstance: str -> int
  var physicalLive: Set[Process]
  var keptProofs: Set[Process]
  var instance: int -> int
  var retired: Set[int]
  // One `cgroup_retired` row per Stop request that retired an instance: the incarnation, the
  // instance, the request and the log head at that retirement, which is the cutoff that request's
  // group challenge must carry. A second request retires the same instance again, under its own
  // request and its own head (`retired_cgroup_ids[cgroup]` lists the requests).
  var retirements: Set[CgroupReport]
  var cgroupKilled: Set[CgroupReport]
  var cgroupEmpty: Set[CgroupReport]
  var cgroupSent: Set[CgroupReport]
  var cgroupAccepted: Set[CgroupReport]
  var badStopComplete: bool
  var badRetiredStart: bool
  var reservedLaunch: Set[Process]
  var claimedLaunch: Set[Process]
  var closedLaunch: Set[Process]
  var dupLaunch: Set[Process]
  var badLaunch: bool
  var badDrain: bool
  var drainIssued: Set[CgroupReport]
  // Only a committed launch_reserved advances this; only a committed tool_started advances
  // lastStart. The drain's coverage is private: ConfirmDrained snapshots it once the outside
  // rights are closed, and no row carries it.
  var lastReserve: int -> int
  var drainCovers: int -> int
  var settledThrough: int -> int
  var settledBasis: int -> str
  // A death names the incarnation and the cgroup instance it happened in, so a report about
  // another generation's instance cannot answer it. A death the gate proves never ran, because
  // the tool never execed, leaves no mark: there is nothing left to observe.
  var pendingDeath: Set[Death]

  // The session log's own sequence: the number of rows committed so far, so the sequence of the
  // last row of a transaction is `rowSeq` after it. The wrapper holds the rows themselves and
  // `Agrees` ties the two together, multirow transactions included.
  var rowSeq: int
  // The log sequence of each generation's last committed `tool_started`, written in the same
  // transaction as the start and keyed by the generation's own immutable identity, so a retry of
  // the same call in a later generation cannot move an earlier generation's figure.
  type StartMark = { gen: Generation, seq: int }
  var genStarts: Set[StartMark]
  var ticketEvents: Set[TicketEvent]
  var reaperDrains: Set[ReaperDrain]
  var drainedGenerations: Set[Generation]

  // A generation that committed no start reports 0; that answer is recorded, not dropped.
  def startSeqOf(g: Generation): int =
    genStarts.filter(m => m.gen == g).fold(0, (acc, m) => max(acc, m.seq))


  // The cutoff a report about one generation must carry: the sequence that generation's own
  // record holds, found through the identity the log opened it with rather than through whatever
  // instance the incarnation is on now.
  def cutoffOf(i: int, g: int): int =
    usedGenerations.filter(x => x.inc == i and x.generation == g).fold(0, (acc, x) => max(acc, startSeqOf(x)))

  // The incarnation's last committed `tool_started`, as a log sequence. The aggregate's
  // `lastStart` counts starts instead, so the two are never compared.
  def lastStartSeqOf(i: int): int =
    usedGenerations.filter(g => g.inc == i).fold(0, (acc, g) => max(acc, startSeqOf(g)))
  action keepSeq = advanceLog(0)

  action advanceLog(k: int): bool = writeRows(k, Set())

  action writeRows(k: int, events: Set[TicketEvent]): bool = all {
    rowSeq' = rowSeq + k, genStarts' = genStarts,
    ticketEvents' = ticketEvents.union(events),
    reaperDrains' = reaperDrains, drainedGenerations' = drainedGenerations,
  }

  action reserveRow(t: Process): bool = writeRows(1, Set(reservationEvent(t)))

  def reservationEvent(t: Process): TicketEvent =
    { ticket: t, kind: "reserved", seq: rowSeq + 1, leaf: 0 }

  action advanceLogStart(k: int, g: Generation): bool = all {
    rowSeq' = rowSeq + k,
    genStarts' = if (k == 0) genStarts else genStarts.union(Set({ gen: g, seq: rowSeq + k })),
    reaperDrains' = reaperDrains, drainedGenerations' = drainedGenerations,
  }

  def coveredBy(ts: Set[Process]): int =
    ticketEvents.filter(e => e.kind == "reserved" and ts.contains(e.ticket))
      .fold(0, (n, e) => max(n, e.seq))

  def dischargeMarks(ts: Set[Process], covers: int): Set[TicketEvent] =
    ticketEvents.filter(e => e.kind == "reserved" and ts.contains(e.ticket) and
      e.seq <= covers and e.ticket.call != "" and launchOpen(e.ticket))
      .map(e => { ticket: e.ticket, kind: "discharged", seq: rowSeq + 1, leaf: 0 })

  def fenceMarks(i: int): Set[TicketEvent] =
    reservedLaunch.filter(t => t.inc == i and not(closedLaunch.contains(t)))
      .map(t => { ticket: t, kind: if (claimedLaunch.contains(t)) "discharged" else "revoked",
        seq: rowSeq + 1, leaf: 0 })

  def deathsIn(i: int): Set[Death] = pendingDeath.filter(d => d.inc == i)

  // A reaper report answers the deaths of its own generation's instance, never another's.
  def answeredBy(d: Death, r: ReaperReport): bool =
    d.inc == r.inc and usedGenerations.contains({ inc: r.inc, generation: r.generation, instance: d.instance })

  pure def max(a: int, b: int): int = if (a > b) a else b

  action keepGw = all { pending' = pending, toAck' = toAck, acked' = acked, sends' = sends, cancelSent' = cancelSent }
  action keepLease = all { leaseEpoch' = leaseEpoch, leaseLive' = leaseLive }
  action keepDrivers = all { drvEpoch' = drvEpoch, drvPhase' = drvPhase, drvSent' = drvSent, drvKilled' = drvKilled, drvMissing' = drvMissing }
  action keepExCore = all { inbox' = inbox, busyCall' = busyCall, busyEpoch' = busyEpoch, newest' = newest, records' = records }
  action keepEx = all { keepExCore, keptProofs' = keptProofs }
  action keepStopCore = all { pendingStops' = pendingStops, stopCount' = stopCount, stopCut' = stopCut, childrenDone' = childrenDone, completing' = completing }
  action keepStopInputs = all { waitingInputs' = waitingInputs, stopInputs' = stopInputs, settlingInputs' = settlingInputs, settledInputs' = settledInputs, consumedInputs' = consumedInputs, retryNeeded' = retryNeeded }
  action keepModel = all { sentAttempts' = sentAttempts, pendingAttempts' = pendingAttempts, modelCharges' = modelCharges, badModelAfterStop' = badModelAfterStop }
  action keepStopNonModelHistory = all { refusedBefore' = refusedBefore, completedAfterRefusal' = completedAfterRefusal, stoppedOnce' = stoppedOnce, continuedAfterCompletion' = continuedAfterCompletion, badTurnAfterCut' = badTurnAfterCut, stopCancelledTurns' = stopCancelledTurns, completedWithFence' = completedWithFence, fenceClosedCalls' = fenceClosedCalls, oldReportRedelivered' = oldReportRedelivered }
  action keepStopHistory = all { keepStopNonModelHistory, keepModel }
  action keepStop = all { keepStopCore, keepStopInputs, keepStopHistory }
  action keepLaunchExceptClosed = all {
    reservedLaunch' = reservedLaunch, claimedLaunch' = claimedLaunch,
    dupLaunch' = dupLaunch, badLaunch' = badLaunch, badDrain' = badDrain, drainIssued' = drainIssued,
    lastReserve' = lastReserve, drainCovers' = drainCovers,
  }
  action keepLaunchCore = all { keepLaunchExceptClosed, closedLaunch' = closedLaunch }
  action keepLaunchWithoutSettled = all { keepLaunchCore, pendingDeath' = pendingDeath }
  action keepLaunch = all {
    keepLaunchWithoutSettled,
    settledThrough' = settledThrough, settledBasis' = settledBasis,
  }
  action keepReaperCore = all {
    currentInc' = currentInc, gen' = gen, reaperAlive' = reaperAlive, lastStart' = lastStart,
    usedGenerations' = usedGenerations, lost' = lost, reportsSent' = reportsSent, reportsDelivered' = reportsDelivered,
    fenced' = fenced, callInc' = callInc, callGeneration' = callGeneration, callInstance' = callInstance,
    instance' = instance, retired' = retired, retirements' = retirements,
    cgroupKilled' = cgroupKilled, cgroupEmpty' = cgroupEmpty, cgroupSent' = cgroupSent, cgroupAccepted' = cgroupAccepted,
  }
  action keepReaperWithoutPhysical = all { keepReaperCore, keepLaunch }
  action keepReaperState = all { keepReaperWithoutPhysical, physicalLive' = physicalLive }
  action keepReaper = all { keepReaperState, badStopComplete' = badStopComplete, badRetiredStart' = badRetiredStart }
  action setPhysical(live: Set[Process]): bool = all {
    keepReaperWithoutPhysical, physicalLive' = live,
    badStopComplete' = badStopComplete, badRetiredStart' = badRetiredStart,
  }

  // A death of a process the system was tracking: the incarnation now owes a later durable
  // positive observation. `marks` is empty where the gate proves the tool never ran.
  action setPhysicalDying(live: Set[Process], marks: Set[Death]): bool = all {
    keepReaperCore, keepLaunchCore,
    settledThrough' = settledThrough, settledBasis' = settledBasis,
    pendingDeath' = pendingDeath.union(marks),
    physicalLive' = live,
    badStopComplete' = badStopComplete, badRetiredStart' = badRetiredStart,
  }

  action keepReaperFixedNoLaunch = all {
    currentInc' = currentInc, gen' = gen, lastStart' = lastStart, usedGenerations' = usedGenerations,
    fenced' = fenced, callInc' = callInc, callGeneration' = callGeneration, callInstance' = callInstance,
    instance' = instance, retired' = retired, retirements' = retirements,
    cgroupKilled' = cgroupKilled, cgroupEmpty' = cgroupEmpty, cgroupSent' = cgroupSent, cgroupAccepted' = cgroupAccepted,
    badStopComplete' = badStopComplete, badRetiredStart' = badRetiredStart,
  }
  action keepReaperFixed = all { keepReaperFixedNoLaunch, keepLaunch }
  action keepInputs = all { inputs' = inputs, unseen' = unseen }
  action keepTurns = all { turns' = turns, turnOver' = turnOver, cancelAsked' = cancelAsked, cancelledTurns' = cancelledTurns }
  action keepPlans = all { planTurn' = planTurn, replyNo' = replyNo, plannedBefore' = plannedBefore, doneBefore' = doneBefore, plans' = plans }
  action keepStarted = all { startEpoch' = startEpoch, startCancelled' = startCancelled }
  action keepResults = all { results' = results, statuses' = statuses, unreachableSettled' = unreachableSettled }
  action keepWriter = all { maxEpoch' = maxEpoch, unfenced' = unfenced }
  action keepCheckpoint = all { checkpointed' = checkpointed, coveredReplies' = coveredReplies, coveredResults' = coveredResults }
  action keepLog = all { keepInputs, keepTurns, keepPlans, keepStarted, keepResults, keepWriter, keepCheckpoint }
  action keepStarts = all { starts' = starts, startedAfterOutcome' = startedAfterOutcome, startedAfterNewer' = startedAfterNewer, startedAfterCancel' = startedAfterCancel }
  action keepGhostOnly = all { reconciledAt' = reconciledAt, dupSeen' = dupSeen, keepStarts }
  action keepGhost = all { keepGhostOnly, keepStop, keepReaper }
  action keepCrashes = crashes' = crashes


  def running: int = if (turns > 0 and not(turnOver)) turns else 0

  def turnEnded(t: int): bool = t >= 1 and (t < turns or (t == turns and turnOver))

  def cancelled(t: int): bool = cancelledTurns.contains(t)

  def planned(c: str): bool = planTurn.get(c) > 0

  def turnOf(c: str): int = planTurn.get(c)

  def startedIn(c: str): bool = startEpoch.get(c) > 0

  def finished(c: str): bool = results.get(c) > 0

  def unfinishedStarted: Set[str] = CALLS.filter(c => startedIn(c) and not(finished(c)))

  def fenceOk(e: int): bool = leaseEpoch == e and leaseLive

  def newerThan(c: str, e: int): bool = reconciledAt.get(c) > e or maxEpoch > e

  def trackedProcess(p: Process, c: str): bool =
    p.call == c and p.inc == callInc.get(c) and p.generation == callGeneration.get(c) and p.instance == callInstance.get(c)

  def withoutTracked(calls: Set[str]): Set[Process] =
    physicalLive.filter(p => not(calls.contains(p.call) and trackedProcess(p, p.call)))

  def hasPhysical(c: str): bool = physicalLive.exists(p => p.call == c)

  // A launch ticket is identified by the admission it binds: the call (empty for a reaper or
  // helper launch), the executor incarnation, and the generation and cgroup instance it may fork
  // into. Reserving an identical admission again is a duplicate: the same receipt, no new right.
  def launchOpen(t: Process): bool = claimedLaunch.contains(t) and not(closedLaunch.contains(t))

  def handedOffAttempt(t: Process): bool =
    ticketEvents.exists(e => e.ticket == t and e.kind == "handoff")

  def attemptMayHaveChild(t: Process): bool =
    not(closedLaunch.contains(t)) or handedOffAttempt(t)

  def handoffMark(t: Process): TicketEvent =
    { ticket: t, kind: "handoff", seq: rowSeq, leaf: 0 }

  // A call that forked has a tracked child. Its inside right can still be unresolved for another
  // reservation, while the drain already knows which process it must cover.
  def callChildTracked(t: Process): bool =
    if (CALLS.contains(t.call)) trackedProcess(t, t.call) else false

  def outsideLaunchOpen(t: Process): bool =
    launchOpen(t) and not(callChildTracked(t))

  def openRights(i: int, n: int): Set[Process] =
    reservedLaunch.filter(t => t.inc == i and t.instance == n and t.call == "" and not(closedLaunch.contains(t)))

  def sealedAdmission(i: int): bool = stopPending and retired.contains(i)

  def ticketFor(p: Process): bool = claimedLaunch.contains(p)

  // The sequence an incarnation's evidence must reach. It counts every reservation the log
  // accepted, revoked ones included, beside the committed starts.
  def watermarkOf(i: int): int = max(lastStart.get(i), lastReserve.get(i))

  def openRightsIn(i: int): Set[Process] =
    claimedLaunch.filter(t => t.inc == i and outsideLaunchOpen(t))

  // The discharge of one incarnation, read against a given evidence and closure state, so that
  // the transition which completes it can settle in the same step.
  def genCoveredIn(g: Generation, rd: Set[ReaperReport], ca: Set[CgroupReport]): bool =
    rd.exists(r => r.inc == g.inc and r.generation == g.generation) or
    ca.exists(r => r.inc == g.inc and r.instance == g.instance)

  def generationsOf(i: int): Set[Generation] = usedGenerations.filter(g => g.inc == i)

  // The starts of one generation, not of the whole incarnation: a reaper reports the cutoff of
  // the generation it watched.
  def startsInGeneration(g: Generation): int =
    CALLS.filter(c => callInc.get(c) == g.inc and callGeneration.get(c) == g.generation and startedIn(c)).size()

  // The rights of incarnation i handed off to a child. The child is a process the log cannot see
  // end, so only an authenticated empty that answers a drain challenge of the right's generation,
  // or group evidence for its instance, discharges it; a report that answers no challenge does not
  // (`agentsession_settle_reaper`, #21936 at e0f869fc, stop.up.sql lines 1833-1855). A fence
  // discharges it through `fenced`.
  def handedOffOf(i: int): Set[Process] =
    ticketEvents.filter(e => e.kind == "handoff" and e.ticket.inc == i).map(e => e.ticket)

  def handoffCoveredIn(t: Process, rd: Set[ReaperReport], ca: Set[CgroupReport]): bool =
    rd.exists(r => r.inc == t.inc and r.generation == t.generation and reaperDrains.exists(d => d.report == r)) or
      ca.exists(r => r.inc == t.inc and r.instance == t.instance)

  def dischargedAfter(i: int, rd: Set[ReaperReport], ca: Set[CgroupReport], cl: Set[Process], live: Set[Process], pd: Set[Death]): bool = all {
    watermarkOf(i) > 0,
    generationsOf(i).forall(g => genCoveredIn(g, rd, ca)),
    handedOffOf(i).forall(t => handoffCoveredIn(t, rd, ca)),
    reservedLaunch.filter(t => t.inc == i and not(cl.contains(t))) == Set(),
    not(live.exists(p => p.inc == i)),
    // A death is an operating system event, not evidence. While one of this incarnation's
    // instances is unanswered the discharge needs a later durable positive observation of that
    // same instance.
    pd.filter(d => d.inc == i) == Set(),
    // A group this incarnation killed is answered only by a group report of its own: a reaper
    // report carries an observation its generation made before the kill, not after it.
    cgroupKilled.filter(r => r.inc == i).subseteq(ca),
  }

  def dischargedWith(i: int, rd: Set[ReaperReport], ca: Set[CgroupReport]): bool =
    dischargedAfter(i, rd, ca, closedLaunch, physicalLive, pendingDeath)

  // Real group evidence that covered a lost generation keeps the session_cgroup scope, whatever
  // the other generations of the incarnation needed.
  def basisWith(i: int, ca: Set[CgroupReport]): str =
    if (ca.exists(r => r.inc == i and lost.exists(g => g.inc == i and g.instance == r.instance)))
      "session_cgroup"
    else "generations"

  def trackedAttempt(c: str): Process =
    { call: c, inc: callInc.get(c), generation: callGeneration.get(c), instance: callInstance.get(c) }

  def gateDeaths(c: str): Set[Death] =
    if (physicalLive.contains(trackedAttempt(c))) Set({ inc: callInc.get(c), instance: callInstance.get(c) }) else Set()

  def proofAllowed(t: Process, epoch: int): bool = {
    val c = t.call
    val authorized = planned(c) and reservedLaunch.contains(t) and
      t.inc <= currentInc and not(fenced.contains(currentInc))
    val mayWrite = if (finished(c)) true
      else if (starts.get(c) != 0) false
      else if (startedIn(c)) true
      else (fenceOk(epoch) or launchOpen(t) or handedOffAttempt(t)) and
        not(reservedLaunch.exists(other => other.call == c and other != t and attemptMayHaveChild(other)))
    // A restart on this host can speak for its predecessor's file. A committed start binds
    // the call to the same attempt even when it already has a result.
    authorized and (not(startedIn(c)) or trackedProcess(t, c)) and mayWrite
  }

  // A gate proof is the executor's word. It writes the call's not_started result and closes a
  // right never consumed (no_fork), but never a consumed right: that one became a child, and it
  // closes only by a handoff, which owes the drain's evidence, or by the drain or a fence. This
  // follows the decision that no gate proof closes a consumed right, and `supervisor.handoff` in
  // executor/executor.go at #21936 e0f869fc ("The log never closes a consumed right on the gate's
  // proof, which is this executor's word").
  def proofCloses(ps: Set[Process]): Set[Process] = ps.filter(t => not(claimedLaunch.contains(t)))

  def proofSettlements(calls: Set[str], epoch: int): Set[Process] =
    keptProofs.filter(t => calls.contains(t.call) and records.get(t.call) == "none" and proofAllowed(t, epoch))

  def proofResults(ps: Set[Process]): Set[str] = ps.map(t => t.call).filter(c => not(finished(c)))

  def settlesOnClose(i: int, closed: Set[Process]): bool =
    closed.exists(t => t.inc == i and not(closedLaunch.contains(t))) and
      settledThrough.get(i) < watermarkOf(i) and
      dischargedAfter(i, reportsDelivered, cgroupAccepted, closedLaunch.union(closed), physicalLive, pendingDeath)

  action settleProofs(ps: Set[Process], deaths: Set[Death]): bool = settleProofsHandingOff(ps, Set(), deaths)

  // The proofs' results, and the rights `handedOff` closed as handoffs in the same transaction.
  action settleProofsHandingOff(ps: Set[Process], handedOff: Set[Process], deaths: Set[Death]): bool =
    if (ps == Set() and handedOff == Set()) all {
      keptProofs' = keptProofs, keepLog, keepLaunchCore, keepSeq,
      settledThrough' = settledThrough, settledBasis' = settledBasis, pendingDeath' = deaths,
    }
    else {
      val writes = proofResults(ps)
      val closes = proofCloses(ps).union(handedOff)
      val settles = closes.map(t => t.inc).filter(i => settlesOnClose(i, closes))
      all {
        keptProofs' = keptProofs.exclude(ps),
        results' = CALLS.mapBy(c => results.get(c) + (if (writes.contains(c)) 1 else 0)),
        statuses' = CALLS.mapBy(c => if (writes.contains(c)) Set("not_started") else statuses.get(c)),
        unreachableSettled' = unreachableSettled,
        keepInputs, keepTurns, keepPlans, keepStarted, keepWriter, keepCheckpoint,
        closedLaunch' = closedLaunch.union(closes),
        settledThrough' = INCARNATIONS.mapBy(i => if (settles.contains(i)) watermarkOf(i) else settledThrough.get(i)),
        settledBasis' = INCARNATIONS.mapBy(i => if (settles.contains(i)) basisWith(i, cgroupAccepted) else settledBasis.get(i)),
        reservedLaunch' = reservedLaunch, claimedLaunch' = claimedLaunch, dupLaunch' = dupLaunch,
        badLaunch' = badLaunch, badDrain' = badDrain, drainIssued' = drainIssued,
        lastReserve' = lastReserve, drainCovers' = drainCovers, pendingDeath' = deaths,
        writeRows(writes.size() + settles.size(), handedOff.map(t => handoffMark(t))),
      }
    }

  def logEmpty: bool = rowSeq == 0

  action noteWrite(e: int): bool = all { maxEpoch' = max(maxEpoch, e), unfenced' = (unfenced or not(fenceOk(e))) }

  action setDriver(d: str, e: int, ph: str, sent: Set[str], killed: Set[str], missing: Set[str]): bool = all {
    drvEpoch' = drvEpoch.set(d, e),
    drvPhase' = drvPhase.set(d, ph),
    drvSent' = drvSent.set(d, sent),
    drvKilled' = drvKilled.set(d, killed),
    drvMissing' = drvMissing.set(d, missing),
  }

  action idleDriver(d: str): bool = setDriver(d, 0, "idle", Set(), Set(), Set())

}
