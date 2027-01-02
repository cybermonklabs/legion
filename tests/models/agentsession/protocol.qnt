// The agent harness's session protocol with its bounds as constants: one session's log in
// Postgres, read as its readers read it, its lease row, a gateway that commits inputs, drivers that
// take the lease in turn, one executor with its records, the tool processes and the clients.
// README.md says what each part stands for. agentsession.qnt instantiates it; the inductive check
// needs one variable per field, each over a finite set, which a log list or a record holding a set
// does not have.
module protocol {
  const DRIVERS: Set[str]
  const CALLS: Set[str]
  const DELIVERIES: Set[str]
  // How often a client sends each delivery.
  const MAX_SENDS: str -> int
  // Each acquire raises the epoch, so this bounds the lease changes of a run.
  const MAX_EPOCH: int
  // Crashes of the gateway, a driver, the executor or its machine, together, in one run. Each can
  // still happen at every step.
  const MAX_CRASHES: int

  assume SendsCoverDeliveries = MAX_SENDS.keys() == DELIVERIES

  // A command from a driver to the executor: run, kill or reconcile.
  type Cmd = { kind: str, call: str, calls: Set[str], epoch: int, driver: str }

  // The gateway's memory (requests received, commits not yet acknowledged) and what the clients
  // hold: the acknowledgements they received, how often they sent each delivery, and whether one
  // sent session/cancel.
  var pending: Set[str]
  var toAck: Set[str]
  var acked: Set[str]
  var sends: str -> int
  var cancelSent: bool
  // The lease row. leaseLive is false once the lease expired: lease_expires_at <= clock_timestamp().
  var leaseEpoch: int
  var leaseLive: bool
  // Each driver's memory. Its phase is idle (holds no lease), reconciling (waits for the
  // executor's answer), reconciled (holds the missing calls to mark) or active.
  var drvEpoch: str -> int
  var drvPhase: str -> str
  var drvSent: str -> Set[str]
  var drvKilled: str -> Set[str]
  var drvMissing: str -> Set[str]
  // The executor's memory (inbox, the Run it is starting), the newest epoch it has seen for the
  // session, which it keeps in a file, and the toolwrap or executor records. `starting` is
  // before release; `running` is after release or request issue. Terminal records remain
  // until collection, including the MCP executor's `may_have_run` and `mcp_cancelled`.
  var inbox: Set[Cmd]
  var busyCall: str
  var busyEpoch: int
  var newest: int
  var records: str -> str
  // The log, as its readers read it (README.md has the fold over the log each one stands for).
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
  // Results with evidence of an expired registration, an unconfirmed stop, or an
  // ambiguous Run followed by a missing-record answer. Ordinary recovery has no such tag.
  var unreachableSettled: Set[str]
  var maxEpoch: int
  var unfenced: bool
  var checkpointed: bool
  var coveredReplies: Set[str]
  var coveredResults: Set[str]
  var crashes: int
  // History the properties and witnesses read; no process acts on it.
  var reconciledAt: str -> int
  var starts: str -> int
  var startedAfterOutcome: bool
  var startedAfterNewer: bool
  var startedAfterCancel: bool
  var dupSeen: Set[str]

  var hooked: Set[str]
  var mcp: Set[str]
  var executorMCP: Set[str]
  var mcpDropped: Set[str]
  // A hook answer belongs to the lease that ran it, even before it is in the log.
  var hookPending: str -> (int, str)
  var hookFacts: str -> (int, str, int)
  var mcpSends: str -> int
  var mcpApplied: str -> int
  // These observations are taken at the act, not at the end of the run.
  var earlyUse: bool
  var earlySend: bool

  pure val HOOK_OUTCOMES = Set("allow", "deny", "fail")
  pure val NO_HOOK = (0, "")
  pure val NO_FACT = (0, "", 0)

  action keepExtensionPlacement = all { hooked' = hooked, mcp' = mcp, executorMCP' = executorMCP }
  action keepHookConfig = all { keepExtensionPlacement, mcpDropped' = mcpDropped }
  action keepHooks = all { keepHookConfig, hookPending' = hookPending, hookFacts' = hookFacts }
  action keepMCP = all { mcpSends' = mcpSends, mcpApplied' = mcpApplied, earlySend' = earlySend }
  action keepExtensions = all { keepHooks, keepMCP, earlyUse' = earlyUse }

  def hookAllows(c: str): bool = not(hooked.contains(c)) or hookFacts.get(c)._2 == "allow"

  def openCall(c: str): bool = planned(c) and not(finished(c)) and not(cancelled(turnOf(c)))

  def active(d: str): bool = drvPhase.get(d) == "active"

  def activeLease(d: str): bool = active(d) and fenceOk(drvEpoch.get(d))

  def hookAnswer(c: str): str = hookPending.get(c)._2

  action runHook(d: str, c: str, outcome: str): bool = all {
    activeLease(d),
    hooked.contains(c),
    openCall(c),
    not(startedIn(c)),
    hookFacts.get(c)._1 == 0,
    hookPending.get(c)._1 != drvEpoch.get(d),
    HOOK_OUTCOMES.contains(outcome),
    hookPending' = hookPending.set(c, (drvEpoch.get(d), outcome)),
    keepHookConfig, hookFacts' = hookFacts, keepMCP, earlyUse' = earlyUse,
    keepGateway, keepLease, keepDrivers, keepEx, keepLog, keepCrashes, keepGhost,
  }

  action writeHookFact(d: str, c: str): bool = all {
    activeLease(d),
    openCall(c),
    not(startedIn(c)),
    hookPending.get(c)._1 == drvEpoch.get(d),
    hookFacts.get(c)._1 == 0,
    val answer = hookAnswer(c)
    all {
      hookFacts' = hookFacts.set(c, (hookFacts.get(c)._1 + 1, answer, drvEpoch.get(d))),
      hookPending' = hookPending.set(c, NO_HOOK),
      if (answer == "allow") keepResults else all {
        results' = results.set(c, results.get(c) + 1),
        statuses' = statuses.set(c, Set("error")),
        unreachableSettled' = unreachableSettled,
      },
    },
    noteWrite(drvEpoch.get(d)),
    keepHookConfig, keepMCP, earlyUse' = earlyUse,
    keepInputs, keepTurns, keepPlans, keepStarted, keepCheckpoint,
    keepGateway, keepLease, keepDrivers, keepEx, keepCrashes, keepGhost,
  }

  action writeDriverStarted(d: str, c: str): bool = all {
    activeLease(d),
    mcp.contains(c),
    openCall(c),
    hookAllows(c),
    not(startedIn(c)),
    startEpoch' = startEpoch.set(c, drvEpoch.get(d)),
    startCancelled' = startCancelled,
    noteWrite(drvEpoch.get(d)),
    keepInputs, keepTurns, keepPlans, keepResults, keepCheckpoint,
    keepGw, keepLease, keepDrivers, keepEx, keepCrashes, keepGhost,
  }

  action sendMCP(d: str, c: str): bool = all {
    active(d),
    mcp.contains(c),
    openCall(c),
    startEpoch.get(c) == drvEpoch.get(d),
    not(drvSent.get(d).contains(c)),
    drvSent' = drvSent.set(d, drvSent.get(d).union(Set(c))),
    drvEpoch' = drvEpoch, drvPhase' = drvPhase, drvKilled' = drvKilled, drvMissing' = drvMissing,
    mcpSends' = mcpSends.set(c, mcpSends.get(c) + 1),
    mcpApplied' = mcpApplied,
    earlyUse' = (earlyUse or not(hookAllows(c))),
    earlySend' = (earlySend or startEpoch.get(c) != drvEpoch.get(d)),
    keepHooks, keepGateway, keepLease, keepEx, keepLog, keepCrashes, keepGhost,
  }

  action applyMCP(c: str): bool = all {
    mcpApplied.get(c) < mcpSends.get(c),
    mcpApplied' = mcpApplied.set(c, mcpApplied.get(c) + 1),
    mcpSends' = mcpSends, earlySend' = earlySend, earlyUse' = earlyUse,
    keepHooks, keepGateway, keepLease, keepDrivers, keepEx, keepLog, keepCrashes, keepGhost,
  }

  action writeMCPResult(d: str, c: str): bool = all {
    activeLease(d),
    mcpApplied.get(c) > 0,
    not(finished(c)),
    startEpoch.get(c) == drvEpoch.get(d),
    results' = results.set(c, results.get(c) + 1),
    statuses' = statuses.set(c, Set("ok")),
    unreachableSettled' = unreachableSettled,
    noteWrite(drvEpoch.get(d)),
    keepInputs, keepTurns, keepPlans, keepStarted, keepCheckpoint,
    keepGw, keepLease, keepDrivers, keepEx, keepCrashes, keepGhost,
  }

  action extensionDriverStep(d: str, c: str): bool = any {
    nondet outcome = HOOK_OUTCOMES.oneOf()
    runHook(d, c, outcome),
    writeHookFact(d, c),
    writeDriverStarted(d, c),
    sendMCP(d, c),
    writeMCPResult(d, c),
  }

  action mcpServerStep =
    nondet c = CALLS.oneOf()
    if (mcp.contains(c)) applyMCP(c) else exMCPLostResponse(c)

  val NoStartWithoutAllow = not(earlyUse)
  pure def refuses(answer: str): bool = answer == "deny" or answer == "fail"

  val DeniedNeverStarts = CALLS.forall(c =>
    refuses(hookFacts.get(c)._2) implies (starts.get(c) == 0 and mcpSends.get(c) == 0))
  val OneHookFact = CALLS.forall(c => hookFacts.get(c)._1 <= 1)
  val NoMCPResend = CALLS.forall(c => mcpSends.get(c) + starts.get(c) <= 1)
  val NoSendWithoutStarted = not(earlySend)

  pure val EXECUTOR_MAY_HAVE_RUN = "executor_may_have_run"

  val ExecutorMayHaveRunOnlyAfterStart = CALLS.forall(c =>
    statuses.get(c).contains(EXECUTOR_MAY_HAVE_RUN) implies (starts.get(c) == 1 and executorMCP.contains(c)))

  val InvExtensions = all {
    hooked.union(mcp).union(executorMCP).forall(c => planned(c)),
    mcp.intersect(executorMCP) == Set(),
    mcpDropped.subseteq(executorMCP),
    CALLS.forall(c => statuses.get(c).contains(EXECUTOR_MAY_HAVE_RUN) implies (executorMCP.contains(c) and starts.get(c) == 1)),
    CALLS.forall(c => records.get(c) == "mcp_cancelled" implies (executorMCP.contains(c) and starts.get(c) == 1)),
    CALLS.forall(c => all {
      (hookPending.get(c) != NO_HOOK or hookFacts.get(c) != NO_FACT) implies hooked.contains(c),
      hookPending.get(c)._1 <= leaseEpoch,
      (hookPending.get(c)._1 == 0) iff (hookAnswer(c) == ""),
      (hookFacts.get(c)._1 == 0) iff (hookFacts.get(c)._2 == ""),
      (hookFacts.get(c)._1 == 0) iff (hookFacts.get(c)._3 == 0),
      hookFacts.get(c)._3 <= leaseEpoch,
      refuses(hookFacts.get(c)._2) implies finished(c),
      startedIn(c) implies hookAllows(c),
      mcp.contains(c) implies (records.get(c) == "none" and starts.get(c) == 0),
      mcpApplied.get(c) <= mcpSends.get(c),
      mcpSends.get(c) > 0 implies all {
        mcp.contains(c),
        startedIn(c),
        DRIVERS.forall(d => (drvEpoch.get(d) == startEpoch.get(c)) implies drvSent.get(d).contains(c)),
      },
    }),
    inbox.forall(cmd => cmd.kind == "run" implies (not(mcp.contains(cmd.call)) and hookAllows(cmd.call))),
    busyCall != "" implies not(mcp.contains(busyCall)),
    not(earlyUse),
    not(earlySend),
  }

  pure val HOOK_VERDICTS = HOOK_OUTCOMES.union(Set(""))
  val ExtensionTypes = all {
    hooked.in(CALLS.powerset()), mcp.in(CALLS.powerset()),
    executorMCP.in(CALLS.powerset()), mcpDropped.in(CALLS.powerset()),
    hookPending.in(CALLS.setOfMaps(tuples(0.to(MAX_EPOCH), HOOK_VERDICTS))),
    hookFacts.in(CALLS.setOfMaps(tuples(0.to(1), HOOK_VERDICTS, 0.to(MAX_EPOCH)))),
    mcpSends.in(CALLS.setOfMaps(0.to(1))),
    mcpApplied.in(CALLS.setOfMaps(0.to(1))),
    earlyUse.in(Bool), earlySend.in(Bool),
  }

  action initExtensions = all {
    hooked' = Set(), mcp' = Set(),
    executorMCP' = Set(), mcpDropped' = Set(),
    hookPending' = CALLS.mapBy(_ => NO_HOOK), hookFacts' = CALLS.mapBy(_ => NO_FACT),
    mcpSends' = CALLS.mapBy(_ => 0), mcpApplied' = CALLS.mapBy(_ => 0),
    earlyUse' = false, earlySend' = false,
  }

  action keepGateway = all { pending' = pending, toAck' = toAck, acked' = acked, sends' = sends, cancelSent' = cancelSent }

  def mayReconcile(c: str): bool = startedIn(c) and not(finished(c))

  def unfinishedMCP: Set[str] = mcp.filter(c => mayReconcile(c))

  def unfinishedExecutor: Set[str] = CALLS.exclude(mcp).filter(c => mayReconcile(c))

  def recoveryPhase(ex: Set[str], local: Set[str]): str =
    if (ex != Set()) "reconciling" else if (local != Set()) "reconciled" else "active"

  def localMissing(e: int): Set[str] = unfinishedMCP.filter(c => startEpoch.get(c) < e)

  // Preserve the placement chosen at planning, including across a lease change.
  action addExtensions(beforeHooks: Set[str], driverMCP: Set[str], executorCalls: Set[str]): bool = all {
    hooked' = hooked.union(beforeHooks),
    mcp' = mcp.union(driverMCP),
    executorMCP' = executorMCP.union(executorCalls), mcpDropped' = mcpDropped,
    hookPending' = hookPending, hookFacts' = hookFacts,
    keepMCP, earlyUse' = earlyUse,
  }

  pure def max(a: int, b: int): int = if (a > b) a else b

  // What an action leaves unchanged.
  action keepGw = all { keepGateway, keepExtensions }
  action keepLease = all { leaseEpoch' = leaseEpoch, leaseLive' = leaseLive }
  action keepDrivers = all { drvEpoch' = drvEpoch, drvPhase' = drvPhase, drvSent' = drvSent, drvKilled' = drvKilled, drvMissing' = drvMissing }
  action keepEx = all { inbox' = inbox, busyCall' = busyCall, busyEpoch' = busyEpoch, newest' = newest, records' = records }
  action keepInputs = all { inputs' = inputs, unseen' = unseen }
  action keepTurns = all { turns' = turns, turnOver' = turnOver, cancelAsked' = cancelAsked, cancelledTurns' = cancelledTurns }
  action keepPlans = all { planTurn' = planTurn, replyNo' = replyNo, plannedBefore' = plannedBefore, doneBefore' = doneBefore, plans' = plans }
  action keepStarted = all { startEpoch' = startEpoch, startCancelled' = startCancelled }
  action keepResults = all { results' = results, statuses' = statuses, unreachableSettled' = unreachableSettled }
  action keepWriter = all { maxEpoch' = maxEpoch, unfenced' = unfenced }
  action keepCheckpoint = all { checkpointed' = checkpointed, coveredReplies' = coveredReplies, coveredResults' = coveredResults }
  action keepLog = all { keepInputs, keepTurns, keepPlans, keepStarted, keepResults, keepWriter, keepCheckpoint }
  action keepStarts = all { starts' = starts, startedAfterOutcome' = startedAfterOutcome, startedAfterNewer' = startedAfterNewer, startedAfterCancel' = startedAfterCancel }
  action keepGhost = all { reconciledAt' = reconciledAt, dupSeen' = dupSeen, keepStarts }
  action keepCrashes = crashes' = crashes

  // Log reads.

  // The turn in progress, or 0. Every turn before the newest has its turn_ended: a turn starts only
  // when none runs.
  def running: int = if (turns > 0 and not(turnOver)) turns else 0

  def turnEnded(t: int): bool = t >= 1 and (t < turns or (t == turns and turnOver))

  def cancelled(t: int): bool = cancelledTurns.contains(t)

  def planned(c: str): bool = planTurn.get(c) > 0

  def turnOf(c: str): int = planTurn.get(c)

  def startedIn(c: str): bool = startEpoch.get(c) > 0

  def finished(c: str): bool = results.get(c) > 0

  // Postgres's fenced-write predicate: lease_epoch = epoch and lease_expires_at > clock_timestamp().
  def fenceOk(e: int): bool = leaseEpoch == e and leaseLive

  // A fenced write or a reconcile of epoch newer than e has reached the session.
  def newerThan(c: str, e: int): bool = reconciledAt.get(c) > e or maxEpoch > e

  // The log's first entry is always an input.
  def logEmpty: bool = DELIVERIES.forall(u => inputs.get(u) == 0)

  // A driver write of epoch e commits: the newest writer epoch, and whether the fence held.
  action noteWrite(e: int): bool = all { maxEpoch' = max(maxEpoch, e), unfenced' = (unfenced or not(fenceOk(e))) }

  action setDriver(d: str, e: int, ph: str, sent: Set[str], killed: Set[str], missing: Set[str]): bool = all {
    drvEpoch' = drvEpoch.set(d, e),
    drvPhase' = drvPhase.set(d, ph),
    drvSent' = drvSent.set(d, sent),
    drvKilled' = drvKilled.set(d, killed),
    drvMissing' = drvMissing.set(d, missing),
  }

  action idleDriver(d: str): bool = setDriver(d, 0, "idle", Set(), Set(), Set())

  // Clients and the gateway.

  action clientSend(u: str): bool = all {
    sends.get(u) < MAX_SENDS.get(u),
    pending' = pending.union(Set(u)), sends' = sends.set(u, sends.get(u) + 1),
    toAck' = toAck, acked' = acked, cancelSent' = cancelSent,
    keepLease, keepDrivers, keepEx, keepLog, keepCrashes, keepGhost, keepExtensions,
  }

  // AppendInput: one entry per delivery id; a repeat commits nothing and is acknowledged too.
  action gwCommit(u: str): bool = all {
    pending.contains(u),
    val dup = inputs.get(u) > 0
    all {
      inputs' = if (dup) inputs else inputs.set(u, inputs.get(u) + 1),
      unseen' = if (dup) unseen else true,
      dupSeen' = if (dup) dupSeen.union(Set(u)) else dupSeen,
    },
    pending' = pending.exclude(Set(u)), toAck' = toAck.union(Set(u)),
    acked' = acked, sends' = sends, cancelSent' = cancelSent,
    keepTurns, keepPlans, keepStarted, keepResults, keepWriter, keepCheckpoint,
    keepLease, keepDrivers, keepEx, keepCrashes,
    reconciledAt' = reconciledAt, keepStarts,
    keepExtensions,
  }

  action gwAck(u: str): bool = all {
    toAck.contains(u),
    toAck' = toAck.exclude(Set(u)), acked' = acked.union(Set(u)),
    pending' = pending, sends' = sends, cancelSent' = cancelSent,
    keepLease, keepDrivers, keepEx, keepLog, keepCrashes, keepGhost, keepExtensions,
  }

  // session/cancel from a client that sees a turn running. cancel_requested {} names no turn; a
  // driver applies it to the turn running when it reads it.
  action gwCancel: bool = all {
    not(cancelSent),
    running > 0,
    cancelAsked' = true, cancelSent' = true,
    turns' = turns, turnOver' = turnOver, cancelledTurns' = cancelledTurns,
    pending' = pending, toAck' = toAck, acked' = acked, sends' = sends,
    keepInputs, keepPlans, keepStarted, keepResults, keepWriter, keepCheckpoint,
    keepLease, keepDrivers, keepEx, keepCrashes, keepGhost, keepExtensions,
  }

  action gwCrash: bool = all {
    crashes < MAX_CRASHES,
    pending != Set() or toAck != Set(),
    pending' = Set(), toAck' = Set(), crashes' = crashes + 1,
    acked' = acked, sends' = sends, cancelSent' = cancelSent,
    keepLease, keepDrivers, keepEx, keepLog, keepGhost, keepExtensions,
  }

  // Drivers.

  // Acquire, then Load: a driver with unfinished executor starts asks the executor about them
  // and writes nothing until it has the answer.
  action acquire(d: str): bool = all {
    drvPhase.get(d) == "idle",
    not(leaseLive),
    leaseEpoch < MAX_EPOCH,
    val e = leaseEpoch + 1
    val u = unfinishedExecutor
    val local = unfinishedMCP
    all {
      leaseEpoch' = e, leaseLive' = true,
      setDriver(d, e, recoveryPhase(u, local), Set(), Set(), local),
      inbox' = if (u == Set()) inbox else inbox.union(Set({ kind: "reconcile", call: "", calls: u, epoch: e, driver: d })),
    },
    busyCall' = busyCall, busyEpoch' = busyEpoch, newest' = newest, records' = records,
    keepGw, keepLog, keepCrashes, keepGhost,
  }

  // Recovered: each missing call becomes a may-have-run result. An empty set
  // writes no entry, so it raises no writer epoch.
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
  }

  pure val UNREACHABLE_CAUSES = Set("registration_expired", "stop_unconfirmed")

  // Observe a registration expiry or the failure to confirm a queued stop, and commit the
  // terminal result in one step. This abstracts the routing/retry outcome, not loss of disk.
  // The failed stop consumes its command but does not claim to have changed the process.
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
    keepGw, keepLease, keepDrivers, keepInputs, keepTurns, keepPlans, keepStarted,
    keepCheckpoint, keepCrashes, keepGhost,
  }

  // afterFailedRun: the submitting driver reconciles a lost Run and the executor reports
  // no record. A missing record is not a new permission to run the same call in this epoch.
  // The command can still be in flight: leave it in the inbox so its late start is checked.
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
    keepGw, keepLease, keepDrivers, keepInputs, keepTurns, keepPlans, keepStarted,
    keepCheckpoint, keepCrashes, keepGhost,
  }

  action startTurn(d: str): bool = all {
    drvPhase.get(d) == "active",
    fenceOk(drvEpoch.get(d)),
    running == 0,
    unseen,
    turns' = turns + 1, turnOver' = false, cancelAsked' = false, cancelledTurns' = cancelledTurns,
    unseen' = false, inputs' = inputs,
    noteWrite(drvEpoch.get(d)),
    keepPlans, keepStarted, keepResults, keepCheckpoint,
    keepGw, keepLease, keepDrivers, keepEx, keepCrashes, keepGhost,
  }

  // One model call's reply, saved with its planned calls in one fenced Write. A reply that plans
  // no call is final and ends the turn in the same Write. Each planned call keeps which reply made
  // it, and the calls planned and finished before that reply, which compact reads.
  action reply(d: str, calls: Set[str], beforeHooks: Set[str], driverMCP: Set[str], executorCalls: Set[str]): bool = all {
    beforeHooks.subseteq(calls),
    driverMCP.subseteq(calls),
    executorCalls.subseteq(calls.exclude(driverMCP)),
    drvPhase.get(d) == "active",
    fenceOk(drvEpoch.get(d)),
    val t = running
    all {
      t > 0,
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
    addExtensions(beforeHooks, driverMCP, executorCalls),
    keepGateway, keepLease, keepDrivers, keepEx, keepCrashes, keepGhost,
  }

  // The calls a reply may plan.
  def replyPicks: Set[Set[str]] = CALLS.filter(c => not(planned(c))).powerset()

  action chooseReply(d: str): bool =
    nondet calls = replyPicks.oneOf()
    nondet plain = Bool.oneOf()
    if (plain) reply(d, calls, Set(), Set(), Set())
    else {
      nondet beforeHooks = calls.powerset().oneOf()
      nondet driverMCP = calls.powerset().oneOf()
      nondet executorCalls = calls.exclude(driverMCP).powerset().oneOf()
      reply(d, calls, beforeHooks, driverMCP, executorCalls)
    }

  // RunTool: a planned call that never started, at most once per epoch. The driver does not read
  // its lease here; the executor's fenced write does.
  action sendRun(d: str, c: str): bool = all {
    drvPhase.get(d) == "active",
    planned(c),
    not(mcp.contains(c)),
    hookAllows(c),
    not(startedIn(c)),
    not(finished(c)),
    not(cancelled(turnOf(c))),
    not(drvSent.get(d).contains(c)),
    inbox' = inbox.union(Set({ kind: "run", call: c, calls: Set(), epoch: drvEpoch.get(d), driver: d })),
    drvSent' = drvSent.set(d, drvSent.get(d).union(Set(c))),
    drvEpoch' = drvEpoch, drvPhase' = drvPhase, drvKilled' = drvKilled, drvMissing' = drvMissing,
    busyCall' = busyCall, busyEpoch' = busyEpoch, newest' = newest, records' = records,
    keepGw, keepLease, keepLog, keepCrashes, keepGhost,
  }

  // cancel_applied and turn_ended, for a cancel_requested after the running turn's turn_started.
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
    keepGw, keepLease, keepDrivers, keepEx, keepCrashes, keepGhost,
  }

  // KillTool for each call of a cancelled turn that has no result.
  action sendKill(d: str, c: str): bool = all {
    drvPhase.get(d) == "active",
    planned(c),
    not(mcp.contains(c)),
    cancelled(turnOf(c)),
    not(finished(c)),
    not(drvKilled.get(d).contains(c)),
    inbox' = inbox.union(Set({ kind: "kill", call: c, calls: Set(), epoch: drvEpoch.get(d), driver: d })),
    drvKilled' = drvKilled.set(d, drvKilled.get(d).union(Set(c))),
    drvEpoch' = drvEpoch, drvPhase' = drvPhase, drvSent' = drvSent, drvMissing' = drvMissing,
    busyCall' = busyCall, busyEpoch' = busyEpoch, newest' = newest, records' = records,
    keepGw, keepLease, keepLog, keepCrashes, keepGhost,
  }

  // The calls whose reply, and whose result, a checkpoint written now covers: the whole log when
  // every planned call has its result; else up to the reply of the newest call before whose reply
  // every call planned earlier had its result. No other position can be the newest exchange
  // boundary (README.md, "The boundary rule").
  def coverNow: (Set[str], Set[str]) = {
    val P = CALLS.filter(c => planned(c))
    val F = CALLS.filter(c => finished(c))
    val good = P.filter(c => plannedBefore.get(c).subseteq(doneBefore.get(c)))
    val latest = good.filter(c => good.forall(c2 => replyNo.get(c2) <= replyNo.get(c)))
    if (P.subseteq(F)) (P, F)
    else (CALLS.filter(x => latest.exists(c => plannedBefore.get(c).contains(x))),
          CALLS.filter(x => latest.exists(c => doneBefore.get(c).contains(x))))
  }

  // One checkpoint, at the newest exchange boundary.
  action compact(d: str): bool = all {
    drvPhase.get(d) == "active",
    fenceOk(drvEpoch.get(d)),
    not(checkpointed),
    not(logEmpty),
    coveredReplies' = coverNow._1, coveredResults' = coverNow._2,
    checkpointed' = true,
    noteWrite(drvEpoch.get(d)),
    keepInputs, keepTurns, keepPlans, keepStarted, keepResults,
    keepGw, keepLease, keepDrivers, keepEx, keepCrashes, keepGhost,
  }

  // The holder stops renewing (a pause, a slow disk, a partition) and its lease runs out while
  // it still thinks it holds the session.
  action pause(d: str): bool = all {
    drvPhase.get(d) != "idle",
    fenceOk(drvEpoch.get(d)),
    leaseLive' = false, leaseEpoch' = leaseEpoch,
    keepGw, keepDrivers, keepEx, keepLog, keepCrashes, keepGhost,
  }

  // A driver still waiting for its Reconcile asks again once the executor holds none of its
  // epoch: a restarted executor dropped the first.
  action resendReconcile(d: str): bool = all {
    drvPhase.get(d) == "reconciling",
    not(inbox.exists(c => c.kind == "reconcile" and c.driver == d and c.epoch == drvEpoch.get(d))),
    inbox' = inbox.union(Set({ kind: "reconcile", call: "", calls: unfinishedExecutor, epoch: drvEpoch.get(d), driver: d })),
    busyCall' = busyCall, busyEpoch' = busyEpoch, newest' = newest, records' = records,
    keepGw, keepLease, keepDrivers, keepLog, keepCrashes, keepGhost,
  }

  // A refused write or renewal tells the driver it lost the lease; it drops the session.
  action driverFenced(d: str): bool = all {
    drvPhase.get(d) != "idle",
    not(fenceOk(drvEpoch.get(d))),
    idleDriver(d),
    keepGw, keepLease, keepEx, keepLog, keepCrashes, keepGhost,
  }

  action driverCrash(d: str): bool = all {
    crashes < MAX_CRASHES,
    drvPhase.get(d) != "idle",
    idleDriver(d),
    crashes' = crashes + 1,
    keepGw, keepLease, keepEx, keepLog, keepGhost,
  }

  // The lease of a crashed holder runs out.
  action expireOrphan: bool = all {
    leaseLive,
    DRIVERS.forall(d => drvPhase.get(d) == "idle" or drvEpoch.get(d) != leaseEpoch),
    leaseLive' = false, leaseEpoch' = leaseEpoch,
    keepGw, keepDrivers, keepEx, keepLog, keepCrashes, keepGhost,
  }

  // The executor. It handles one command at a time per session: a Run holds the session from its
  // fenced write until it releases the tool. Each command first meets the session's newest epoch:
  // one older than the newest the executor has seen is refused, and a newer one becomes the newest.

  def stale(cmd: Cmd): bool = cmd.epoch < newest

  def newestWith(cmd: Cmd): int = max(cmd.epoch, newest)

  // Run, first step: a starting record, toolwrap with the tool held at its gate, then the fenced
  // tool_started, refused when the lease moved, the call's turn has cancel_applied, or the log
  // already holds the call's tool_started or result. If the write fails, the tool never runs and
  // the record goes. A stale Run, and a Run of a call with a record, are refused before any of it;
  // only the stale one leaves the newest epoch as it was.
  action exRun(cmd: Cmd): bool = all {
    cmd.kind == "run",
    inbox.contains(cmd),
    busyCall == "",
    val c = cmd.call
    val writes = all {
      not(stale(cmd)),
      records.get(c) == "none",
      fenceOk(cmd.epoch),
      not(cancelled(turnOf(c))),
      not(startedIn(c)),
      not(finished(c)),
    }
    all {
      inbox' = inbox.exclude(Set(cmd)),
      newest' = if (stale(cmd)) newest else newestWith(cmd),
      busyCall' = if (writes) c else busyCall,
      busyEpoch' = if (writes) cmd.epoch else busyEpoch,
      records' = if (writes) records.set(c, "starting") else records,
      startEpoch' = if (writes) startEpoch.set(c, cmd.epoch) else startEpoch,
      startCancelled' =
        if (writes and cancelled(turnOf(c))) startCancelled.union(Set(c))
        else if (writes) startCancelled.exclude(Set(c))
        else startCancelled,
      maxEpoch' = if (writes) max(maxEpoch, cmd.epoch) else maxEpoch,
    },
    unfenced' = unfenced,
    keepInputs, keepTurns, keepPlans, keepResults, keepCheckpoint,
    keepGw, keepLease, keepDrivers, keepCrashes, keepGhost,
  }

  // The start of call c's tool under a Run of epoch e: what the log and the executor held when the
  // executor released it, after which toolwrap runs it whatever happens to the executor.
  action recordStart(c: str, e: int): bool = all {
    starts' = starts.set(c, starts.get(c) + 1),
    startedAfterOutcome' = (startedAfterOutcome or finished(c)),
    startedAfterNewer' = (startedAfterNewer or newerThan(c, e)),
    startedAfterCancel' = (startedAfterCancel or startCancelled.contains(c)),
  }

  // Run, second step: the executor releases the tool, and toolwrap makes the record running.
  action exStart: bool = all {
    busyCall != "",
    busyCall' = "", busyEpoch' = 0, records' = records.set(busyCall, "running"),
    recordStart(busyCall, busyEpoch),
    inbox' = inbox, newest' = newest,
    reconciledAt' = reconciledAt, dupSeen' = dupSeen,
    earlyUse' = (earlyUse or not(hookAllows(busyCall))),
    keepGateway, keepHooks, keepMCP, keepLease, keepDrivers, keepLog, keepCrashes,
  }

  // A toolwrap that holds its tool at the gate after its executor died reads the end of its
  // standard input with no go line, and records the call not_started: the tool never ran.
  action toolwrapGateClosed(c: str): bool = all {
    records.get(c) == "starting",
    busyCall != c,
    records' = records.set(c, "not_started"),
    inbox' = inbox, busyCall' = busyCall, busyEpoch' = busyEpoch, newest' = newest,
    keepGw, keepLease, keepDrivers, keepLog, keepCrashes, keepGhost,
  }

  // Such a toolwrap dies instead, while the restarted executor follows it: the follower's
  // markLost records the call not_started, since the record never said running.
  action toolwrapDie(c: str): bool = all {
    records.get(c) == "starting",
    busyCall != c,
    records' = records.set(c, "not_started"),
    inbox' = inbox, busyCall' = busyCall, busyEpoch' = busyEpoch, newest' = newest,
    keepGw, keepLease, keepDrivers, keepLog, keepCrashes, keepGhost,
  }

  // Reconcile: a call with no record is missing; any other, a starting record (whose toolwrap
  // lives: the restart drops one whose toolwrap died while the executor was down, and a follower
  // ends one whose toolwrap dies later) included, is live or exited, and its result comes from the
  // record. A stale Reconcile is refused, and the driver that sent it has lost its lease.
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
      drvMissing' = if (mine) drvMissing.set(d, if (refused) Set() else missing.union(localMissing(cmd.epoch))) else drvMissing,
      reconciledAt' = if (refused) reconciledAt else CALLS.mapBy(c =>
        if (cmd.calls.contains(c) and cmd.epoch > reconciledAt.get(c)) cmd.epoch else reconciledAt.get(c)),
    },
    busyCall' = busyCall, busyEpoch' = busyEpoch, records' = records,
    dupSeen' = dupSeen, keepStarts,
    keepGw, keepLease, keepLog, keepCrashes,
  }

  // Kill, for a cancel: a running call's group is stopped and the call recorded cancelled; a call
  // whose record says starting has its toolwrap killed, which keeps the gate shut, and is recorded
  // not_started. A stale Kill is refused.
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
        else if (r == "running") records.set(cmd.call, if (executorMCP.contains(cmd.call)) "mcp_cancelled" else "cancelled")
        else if (r == "starting") records.set(cmd.call, "not_started")
        else records,
    },
    busyCall' = busyCall, busyEpoch' = busyEpoch,
    keepGw, keepLease, keepDrivers, keepLog, keepCrashes, keepGhost,
  }

  action procExit(c: str): bool = all {
    records.get(c) == "running",
    records' = records.set(c, "ok"),
    inbox' = inbox, busyCall' = busyCall, busyEpoch' = busyEpoch, newest' = newest,
    keepGw, keepLease, keepDrivers, keepLog, keepCrashes, keepGhost,
  }

  pure def exited(r: str): bool = r == "ok" or r == "cancelled" or r == "not_started"

  // AppendResult from an exited record, unfenced: a fact about what a process did, or that the
  // tool never ran. The log keeps one result per call.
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
    keepGw, keepLease, keepDrivers, keepEx, keepCrashes, keepGhost,
  }

  // An executor-side MCP request went out but was cancelled or lost its response.
  // Unlike driver recovery, the executor can report this before discarding the terminal record.
  action exMCPLostResponse(c: str): bool = all {
    executorMCP.contains(c),
    records.get(c).in(Set("running", "mcp_cancelled")),
    not(finished(c)),
    records' = records.set(c, if (records.get(c) == "mcp_cancelled") "mcp_cancelled" else "may_have_run"),
    results' = results.set(c, results.get(c) + 1),
    statuses' = statuses.set(c, Set(EXECUTOR_MAY_HAVE_RUN)),
    unreachableSettled' = unreachableSettled,
    inbox' = inbox, busyCall' = busyCall, busyEpoch' = busyEpoch, newest' = newest,
    keepInputs, keepTurns, keepPlans, keepStarted, keepWriter, keepCheckpoint,
    keepGw, keepLease, keepDrivers, keepCrashes, keepGhost,
  }

  // The executor deletes its exited record once the log holds a result. For a late result
  // after a terminal may-have-run, this includes collecting it locally without another entry.
  action exForget(c: str): bool = all {
    exited(records.get(c)) or records.get(c).in(Set("may_have_run", "mcp_cancelled")),
    finished(c),
    records' = records.set(c, "none"),
    inbox' = inbox, busyCall' = busyCall, busyEpoch' = busyEpoch, newest' = newest,
    keepGw, keepLease, keepDrivers, keepLog, keepCrashes, keepGhost,
  }

  // The calls whose records say starting.
  def startingIn(recs: str -> str): Set[str] = CALLS.filter(c => recs.get(c) == "starting")

  // recs with each call of dropped set to none.
  def without(recs: str -> str, dropped: Set[str]): str -> str =
    CALLS.mapBy(c => if (dropped.contains(c)) "none" else recs.get(c))

  // The records an executor crash leaves, before the restart's scan: a Run between its fenced write
  // and its release had either written the go line (released: toolwrap releases the tool and makes
  // the record running) or not, and its toolwrap holds the tool at the gate.
  def crashRecords(released: bool): str -> str =
    if (released and busyCall != "") records.set(busyCall, "running") else records

  def interruptedMCP(rs: str -> str): Set[str] =
    executorMCP.filter(c => rs.get(c).in(Set("starting", "running", "mcp_cancelled")) and not(finished(c)))

  action rememberMCPDrop(calls: Set[str]): bool = all {
    mcpDropped' = mcpDropped.union(calls),
    keepExtensionPlacement, hookPending' = hookPending, hookFacts' = hookFacts,
  }

  // The executor process dies and restarts: its memory goes; toolwrap, the records and the file of
  // the newest epoch stay. At the restart the executor follows each starting record whose toolwrap
  // lives, and drops each one whose toolwrap died while it was down (dropped), which then counts
  // as none.
  action exCrashWith(released: bool, dropped: Set[str]): bool = all {
    crashes < MAX_CRASHES,
    inbox != Set() or busyCall != "" or interruptedMCP(records) != Set(),
    released implies busyCall != "",
    dropped.subseteq(startingIn(crashRecords(released))),
    inbox' = Set(), busyCall' = "", busyEpoch' = 0, newest' = newest,
    val gone = interruptedMCP(crashRecords(released))
    all {
      records' = without(crashRecords(released), dropped.union(gone)),
      rememberMCPDrop(gone),
    },
    if (released) recordStart(busyCall, busyEpoch) else keepStarts,
    reconciledAt' = reconciledAt, dupSeen' = dupSeen,
    crashes' = crashes + 1,
    earlyUse' = (earlyUse or (if (released) not(hookAllows(busyCall)) else false)),
    keepGateway, keepMCP, keepLease, keepDrivers, keepLog,
  }

  // Whether a crash inside a Run's release window came after the go line, and the starting records
  // whose toolwrap died while the executor was down.
  pure val RELEASED = Set(false, true)

  def crashPicks(released: bool): Set[Set[str]] = startingIn(crashRecords(released)).powerset()

  action exCrash: bool =
    nondet released = RELEASED.oneOf()
    nondet dropped = crashPicks(released).oneOf()
    exCrashWith(released, dropped)

  // The records a crash inside a Run leaves after the spawn and before the fenced write.
  def runCrashRecords(cmd: Cmd): str -> str =
    if (cmd.kind == "run") records.set(cmd.call, "starting") else records

  def runCrashPicks(cmd: Cmd): Set[Set[str]] = startingIn(runCrashRecords(cmd)).powerset()

  // The executor dies inside a Run, after it spawned toolwrap and before the fenced write: the log
  // has no tool_started, and toolwrap holds the tool at its gate. The restart drops each starting
  // record whose toolwrap died while the executor was down (dropped).
  action exRunCrash(cmd: Cmd, dropped: Set[str]): bool = all {
    crashes < MAX_CRASHES,
    cmd.kind == "run",
    inbox.contains(cmd),
    busyCall == "",
    not(stale(cmd)),
    records.get(cmd.call) == "none",
    dropped.subseteq(startingIn(runCrashRecords(cmd))),
    inbox' = Set(), busyCall' = "", busyEpoch' = 0, newest' = newestWith(cmd),
    val gone = interruptedMCP(runCrashRecords(cmd))
    all {
      records' = without(runCrashRecords(cmd), dropped.union(gone)),
      rememberMCPDrop(gone),
    },
    crashes' = crashes + 1,
    keepGateway, keepMCP, earlyUse' = earlyUse, keepLease, keepDrivers, keepLog, keepGhost,
  }

  // The executor's machine dies: the processes, the records and the file of the newest epoch go
  // with it.
  action machineLost: bool = all {
    crashes < MAX_CRASHES,
    inbox != Set() or busyCall != "" or CALLS.exists(c => records.get(c) != "none"),
    inbox' = Set(), busyCall' = "", busyEpoch' = 0, newest' = 0, records' = CALLS.mapBy(_ => "none"),
    crashes' = crashes + 1,
    keepGw, keepLease, keepDrivers, keepLog, keepGhost,
  }

  action init = all {
    pending' = Set(), toAck' = Set(), acked' = Set(), sends' = DELIVERIES.mapBy(_ => 0), cancelSent' = false,
    leaseEpoch' = 0, leaseLive' = false,
    drvEpoch' = DRIVERS.mapBy(_ => 0), drvPhase' = DRIVERS.mapBy(_ => "idle"),
    drvSent' = DRIVERS.mapBy(_ => Set()), drvKilled' = DRIVERS.mapBy(_ => Set()), drvMissing' = DRIVERS.mapBy(_ => Set()),
    inbox' = Set(), busyCall' = "", busyEpoch' = 0, newest' = 0, records' = CALLS.mapBy(_ => "none"),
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
    initExtensions,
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
      chooseReply(d),
      applyCancel(d),
      compact(d),
      nondet c = CALLS.oneOf()
      any { sendRun(d, c), sendKill(d, c), settleLostRun(d, c), extensionDriverStep(d, c) },
      resendReconcile(d),
      driverFenced(d),
    }

  action executorStep = any {
    all {
      inbox != Set(),
      nondet cmd = inbox.oneOf()
      any { exRun(cmd), exReconcile(cmd), exKill(cmd) },
    },
    exStart,
    all {
      unfinishedExecutor != Set(),
      nondet call = unfinishedExecutor.oneOf()
      nondet d = DRIVERS.oneOf()
      nondet cause = UNREACHABLE_CAUSES.oneOf()
      settleUnreachable(d, call, cause),
    },
    nondet c = CALLS.oneOf()
    any { procExit(c), exCollect(c), exForget(c) },
  }

  action progress = any { gatewayStep, driverStep, executorStep, mcpServerStep, expireOrphan }

  // Crashes, lease losses, and what an orphan toolwrap does after its executor crashed.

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

  // The proved step and the sampled step take the same branches; a branch listed twice adds no
  // transition, only weight in sampled runs. steps-agree.sh holds the four lists to that, so each
  // stays one line of names.
  action fault = any { gwCrash, driverFault, exCrash, runCrash, machineLost, toolwrapFault }

  // exCrash twice, and the toolwrap faults beside the crashes, so that an executor crash lands
  // inside a Run's release window and its orphan toolwrap stays starting long enough for a new
  // driver to reconcile it.
  action faultWeighted = any { gwCrash, driverFault, exCrash, exCrash, runCrash, machineLost, toolwrapFault }

  // Apalache and TLC read this step.
  action stepOnce = any { progress, fault }

  // progress seven times, so a sampled run takes a fault on about one step in eight and reaches the
  // long recovery paths before both leases are spent.
  action stepWeighted = any { progress, progress, progress, progress, progress, progress, progress, faultWeighted }

  // Properties.

  // An acknowledged input is in the log exactly once, and no delivery is in it twice.
  val NoLostInput = DELIVERIES.forall(u => inputs.get(u) <= 1 and (acked.contains(u) implies inputs.get(u) == 1))

  // The log holds at most one tool_result per call. The executor deletes a call's record once the
  // log holds its result, so a later Reconcile of that call answers missing; the driver marks only
  // calls with no result, and that rule keeps this property.
  val OneResultPerCall = CALLS.forall(c => results.get(c) <= 1)

  // Each call's process starts at most once, and never after the log holds the call's outcome:
  // a may-have-run result is the call's one possible run.
  val NoStartAfterResult = not(startedAfterOutcome)
  val NoSecondStart = CALLS.forall(c => starts.get(c) <= 1) and NoStartAfterResult

  // Every driver write committed while the lease row held the writer's epoch, unexpired.
  val FencedWrites = not(unfenced)

  // No checkpoint covers the reply that made a call without the call's result.
  val CheckpointKeepsPairs = coveredReplies.subseteq(coveredResults)

  // R2: normal recovery can mark only a missing record. A still-present record requires
  // evidence that the driver settled without access to the outcome. Keep the property name
  // used by the manifest and its fault controls.
  val MayHaveRunOnlyWithoutRecord = CALLS.forall(c => statuses.get(c).contains("may_have_run") implies
    ((startedIn(c) or unreachableSettled.contains(c)) and (records.get(c) == "none" or unreachableSettled.contains(c))))

  // No process starts after a newer epoch reconciled its call or wrote in the session.
  val NoStartAfterNewerReconcile = not(startedAfterNewer)

  // No tool process starts whose tool_started committed after its turn's cancel_applied. A call
  // whose tool_started came first was running at the cancel; its Kill waits behind its Run.
  val NoStartAfterCancel = not(startedAfterCancel)

  // An executor result says not_started only for a call whose tool was never released: the model
  // is never told that a tool which may have run did not.
  val NotStartedOnlyWithoutStart = CALLS.forall(c => statuses.get(c).contains("not_started") implies starts.get(c) == 0)

  // The newest turn cannot end normally while one of its calls has no result.
  val EndsTurnAfterAllResults =
    (turnOver and not(cancelled(turns))) implies
      CALLS.forall(c => turnOf(c) == turns implies finished(c))

  val Holds = all {
    NoLostInput, OneResultPerCall, NoSecondStart, FencedWrites, CheckpointKeepsPairs,
    MayHaveRunOnlyWithoutRecord, NoStartAfterNewerReconcile, NoStartAfterCancel, NotStartedOnlyWithoutStart,
    NoStartWithoutAllow, DeniedNeverStarts, OneHookFact, NoMCPResend, NoSendWithoutStarted,
    ExecutorMayHaveRunOnlyAfterStart,
  }

  // The inductive invariant's clauses: what every reachable state has, so that each step keeps
  // them. Inv names no property, so that the check that it implies each one can fail.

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
    // A lost Run can have an unknown outcome without a recorded start.
    CALLS.forall(c => statuses.get(c).contains("may_have_run") implies (startedIn(c) or unreachableSettled.contains(c))),
    unreachableSettled.forall(c => statuses.get(c).contains("may_have_run")),
    // The executor's in-doubt result requires a start; its in-doubt record also needs a release.
    CALLS.forall(c => statuses.get(c).contains(EXECUTOR_MAY_HAVE_RUN) implies startedIn(c)),
    CALLS.forall(c => records.get(c).in(Set("running", "ok", "cancelled", "may_have_run")) implies starts.get(c) == 1),
    // The write refuses a call of a cancelled turn, so no tool_started follows a cancel_applied.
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

  // One driver holds each epoch and sends a call's Run or Kill once in it; a Run of a started call is
  // older than the Run that started it, so the executor refuses it as stale (one start per epoch).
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

  // A Run between its fenced write and the release: nothing newer reached the session, and no newer
  // driver has its Reconcile answer.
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

  // The facts of the properties that no other clause implies: five are a property's whole fact (a
  // history flag, the covered sets), and two are half of one.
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

  val Inv = all { InvGateway, InvTurns, InvCalls, InvDrivers, InvInbox, InvBusy, InvSafety }

  // Witnesses: states each property must reach to say anything.

  val duplicateAcknowledged = DELIVERIES.exists(u => dupSeen.contains(u) and acked.contains(u))

  val staleDriverActive = DRIVERS.exists(d => drvPhase.get(d) == "active" and drvEpoch.get(d) < leaseEpoch)

  // A newer epoch reconciled a call; the executor then logged its terminal result.
  val attachedAfterReconcile = CALLS.exists(c => reconciledAt.get(c) > startEpoch.get(c) and
    statuses.get(c).exists(s => s == "ok" or s == "cancelled" or s == "not_started" or s == EXECUTOR_MAY_HAVE_RUN))

  val mayHaveRunMarked = CALLS.exists(c => statuses.get(c).contains("may_have_run"))

  val checkpointCoversCall = coveredReplies != Set()

  val cancelKilledRunning = CALLS.exists(c => statuses.get(c).contains("cancelled"))

  // A newer epoch reconciled a call whose toolwrap holds its tool at the gate after its executor
  // crashed.
  val attachedWhileStarting = CALLS.exists(c => records.get(c) == "starting" and reconciledAt.get(c) > startEpoch.get(c))

  val notStartedReported = CALLS.exists(c => statuses.get(c).contains("not_started"))

  val executorMayHaveRunWithRecord = CALLS.exists(c =>
    statuses.get(c).contains(EXECUTOR_MAY_HAVE_RUN) and records.get(c) == "may_have_run")

  val executorMCPCancelInDoubt = executorMCP.exists(c =>
    records.get(c) == "mcp_cancelled" and statuses.get(c).contains(EXECUTOR_MAY_HAVE_RUN))

  val executorMCPRestartInDoubt = mcpDropped.exists(c => statuses.get(c).contains("may_have_run"))
}
