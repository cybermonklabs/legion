// The agent harness's session protocol at the bounds its checks use. protocol.qnt holds the
// protocol with its bounds as constants; README.md says what each part stands for and which
// module each check reads.

// The instance every check reads: 2 drivers, 2 tool calls, 2 deliveries (u1 is sent twice; u2
// once), 2 lease epochs and 2 crashes of any part in one run.
module bounds {
  pure val DRIVERS = Set("d1", "d2")
  pure val CALLS = Set("c1", "c2")
  pure val CALL_ORDER = List("c1", "c2")
  pure val DELIVERIES = Set("u1", "u2")
  pure val MAX_SENDS = Map("u1" -> 2, "u2" -> 1)
  pure val MAX_EPOCH = 2
  pure val MAX_CRASHES = 2
}

// The scripted runs and extension replay read this module. It keeps the ordered log and tool
// starts beside the protocol summary. The sampled core replay uses agentsessionCoreReplay.
// Actions append the events that the protocol commits, so Agrees can compare the summary
// with a fold over the log.
module agentsession {
  import bounds.*
  import protocol(DRIVERS = DRIVERS, CALLS = CALLS, DELIVERIES = DELIVERIES, MAX_SENDS = MAX_SENDS, MAX_EPOCH = MAX_EPOCH, MAX_CRASHES = MAX_CRASHES) as P from "./protocol"

  // One committed log event. A field a kind does not use keeps its NO_ENTRY value. headEpoch
  // and headLive are the lease row at the commit of a driver's write, which FencedWrites reads.
  type Entry = {
    kind: str,
    author: str,
    delivery: str,
    turn: int,
    call: str,
    status: str,
    epoch: int,
    covers: int,
    headEpoch: int,
    headLive: bool,
    hooked: bool,
    mcp: bool,
    executorMCP: bool,
    // Trace evidence for R2, not a field of the persisted tool_result.
    unreachableCause: str,
  }

  // A process release or driver-side MCP send, with the facts visible at that moment.
  type Start = { call: str, epoch: int, afterOutcome: bool, afterNewer: bool, afterCancel: bool, mcp: bool, allow: bool, committedStart: bool }

  // protocol's command type, which this module's actions name.
  type Cmd = { kind: str, call: str, calls: Set[str], epoch: int, driver: str }

  pure val NO_ENTRY: Entry = {
    kind: "",
    author: "",
    delivery: "",
    turn: 0,
    call: "",
    status: "",
    epoch: 0,
    covers: 0,
    headEpoch: 0,
    headLive: false,
    hooked: false,
    mcp: false,
    executorMCP: false,
    unreachableCause: "",
  }

  var log: List[Entry]
  var startList: List[Start]

  // Reads of the log, each named with an o.

  pure def firstIdx(l: List[Entry], p: Entry => bool): int =
    l.foldl({ i: 0, found: -1 }, (a, e) => { i: a.i + 1, found: if (a.found < 0 and p(e)) a.i else a.found }).found

  pure def lastIdx(l: List[Entry], p: Entry => bool): int =
    l.foldl({ i: 0, found: -1 }, (a, e) => { i: a.i + 1, found: if (p(e)) a.i else a.found }).found

  pure def countIn(l: List[Entry], p: Entry => bool): int =
    l.foldl(0, (n, e) => if (p(e)) n + 1 else n)

  pure def anyIn(l: List[Entry], p: Entry => bool): bool =
    l.foldl(false, (b, e) => b or p(e))

  def oInputCount(u: str): int = countIn(log, e => e.kind == "input" and e.delivery == u)

  def oTurns: int = countIn(log, e => e.kind == "turn_started")

  def oTurnEnded(t: int): bool = anyIn(log, e => e.kind == "turn_ended" and e.turn == t)

  def oRunning: int = if (oTurns > 0 and not(oTurnEnded(oTurns))) oTurns else 0

  def oCancelled(t: int): bool = anyIn(log, e => e.kind == "cancel_applied" and e.turn == t)

  def oPlannedIdx(c: str): int = firstIdx(log, e => e.kind == "tool_planned" and e.call == c)

  def oPlanned(c: str): bool = oPlannedIdx(c) >= 0

  def oTurnOf(c: str): int = log.foldl(0, (t, e) => if (e.kind == "tool_planned" and e.call == c) e.turn else t)

  def oStartedIn(c: str): bool = anyIn(log, e => e.kind == "tool_started" and e.call == c)

  def oStartedEpoch(c: str): int = log.foldl(0, (n, e) => if (e.kind == "tool_started" and e.call == c) e.epoch else n)

  def oHook(c: str): bool = anyIn(log, e => e.kind == "tool_planned" and e.call == c and e.hooked)

  def oMCP(c: str): bool = anyIn(log, e => e.kind == "tool_planned" and e.call == c and e.mcp)

  def oExecutorMCP(c: str): bool = anyIn(log, e => e.kind == "tool_planned" and e.call == c and e.executorMCP)

  def oHookCount(c: str): int = countIn(log, e => e.kind == "hook_ran" and e.call == c)

  def oHookAnswer(c: str): str = log.foldl("", (s, e) => if (e.kind == "hook_ran" and e.call == c) e.status else s)

  def oHookEpoch(c: str): int = log.foldl(0, (n, e) => if (e.kind == "hook_ran" and e.call == c) e.epoch else n)

  def oActCount(c: str, mcp: bool): int = startList.select(s => s.call == c and s.mcp == mcp).length()

  def oResultIdx(c: str): int = firstIdx(log, e => e.kind == "tool_result" and e.call == c)

  def oFinished(c: str): bool = oResultIdx(c) >= 0

  def oResults(c: str): int = countIn(log, e => e.kind == "tool_result" and e.call == c)

  def oStatuses(c: str): Set[str] =
    log.foldl(Set(), (s, e) =>
      if (e.kind != "tool_result" or e.call != c) s
      else if (e.author == "executor" and e.status == "may_have_run") s.union(Set(P::EXECUTOR_MAY_HAVE_RUN))
      else s.union(Set(e.status)))

  // An input that no turn start and no model reply has seen yet.
  def oUnseenInput: bool =
    lastIdx(log, e => e.kind == "input") > lastIdx(log, e => e.kind == "turn_started" or e.kind == "model_reply")

  // applyCancel's guard: a cancel_requested after turn t's turn_started.
  def oCancelAsked(t: int): bool =
    lastIdx(log, e => e.kind == "cancel_requested") > firstIdx(log, e => e.kind == "turn_started" and e.turn == t)

  // The model_reply that carries call c's item: the last reply before its tool_planned, in the
  // same Write.
  def oReplyIdx(c: str): int =
    if (oPlanned(c)) lastIdx(log.slice(0, oPlannedIdx(c)), e => e.kind == "model_reply") else -1

  // True when a checkpoint that covers seqs 1..k (log indexes 0..k-1) keeps each call, from the
  // reply that made it to its result, on one side.
  def oPairsKept(k: int): bool =
    CALLS.forall(c => {
      val p = oReplyIdx(c)
      val r = oResultIdx(c)
      (p >= 0 and p < k) implies (r >= 0 and r < k)
    })

  // The exchange boundary a compaction covers to: the newest one that splits no pair.
  def oBoundary: int = log.indices().map(i => i + 1).filter(k => oPairsKept(k)).fold(0, (m, k) => if (k > m) k else m)

  // The newest checkpoint's covers, or 0.
  def oCovers: int = log.foldl(0, (n, e) => if (e.kind == "checkpoint") e.covers else n)

  def oNewerThan(c: str, e: int): bool =
    P::reconciledAt.get(c) > e or anyIn(log, x => (x.author == "driver" or x.kind == "tool_started") and x.epoch > e)

  def oDriverEntry(kind: str, epoch: int): Entry =
    { ...NO_ENTRY, kind: kind, author: "driver", epoch: epoch, headEpoch: P::leaseEpoch, headLive: P::leaseLive }

  def oCallEntries(calls: Set[str], e: Entry): List[Entry] =
    CALL_ORDER.select(c => calls.contains(c)).foldl([], (l, c) => l.append({ ...e, call: c }))

  // A process release under the Run's epoch e, or an MCP send under the sender's epoch e.
  // afterCancel asks whether the call's start record committed after its turn's cancel_applied.
  def oStartOf(c: str, e: int): Start = {
    val cancelIdx = firstIdx(log, x => x.kind == "cancel_applied" and x.turn == oTurnOf(c))
    {
      call: c,
      epoch: e,
      afterOutcome: oFinished(c),
      afterNewer: oNewerThan(c, e),
      afterCancel: cancelIdx >= 0 and cancelIdx < lastIdx(log, x => x.kind == "tool_started" and x.call == c),
      mcp: false,
      allow: not(oHook(c)) or oHookAnswer(c) == "allow",
      committedStart: oStartedIn(c) and oStartedEpoch(c) == e,
    }
  }

  // The properties and witnesses over the log and the starts.

  val oNoLostInput = DELIVERIES.forall(u => oInputCount(u) <= 1 and (P::acked.contains(u) implies oInputCount(u) == 1))

  val oOneResultPerCall = CALLS.forall(c => oResults(c) <= 1)

  val oNoSecondStart =
    CALLS.forall(c => oActCount(c, false) <= 1) and
    startList.foldl(true, (b, s) => b and (s.mcp or not(s.afterOutcome)))

  val oFencedWrites = log.foldl(true, (b, e) => b and (e.author == "driver" implies (e.epoch == e.headEpoch and e.headLive)))

  val oCheckpointKeepsPairs = log.foldl(true, (b, e) => b and (e.kind == "checkpoint" implies oPairsKept(e.covers)))

  pure def oUnreachable(e: Entry): bool =
    e.unreachableCause == "registration_expired" or e.unreachableCause == "stop_unconfirmed" or e.unreachableCause == "lost_run"

  val oMayHaveRunOnlyWithoutRecord = log.indices().forall(i => {
    val e = log[i]
    (e.kind == "tool_result" and e.author == "driver" and e.status == "may_have_run") implies
      ((e.unreachableCause == "lost_run" or anyIn(log.slice(0, i), x => x.kind == "tool_started" and x.call == e.call)) and
        (P::records.get(e.call) == "none" or oUnreachable(e)))
  })

  pure def executorInDoubt(e: Entry): bool = e.kind == "tool_result" and e.author == "executor" and e.status == "may_have_run"

  val oExecutorMayHaveRunOnlyAfterStart = CALLS.forall(c => {
    val result = firstIdx(log, e => executorInDoubt(e) and e.call == c)
    val started = firstIdx(log, e => e.kind == "tool_started" and e.author == "executor" and e.call == c)
    (result >= 0) implies (oExecutorMCP(c) and started >= 0 and started < result and oActCount(c, false) == 1)
  })

  val oExecutorMayHaveRunWithRecord = CALLS.exists(c =>
    anyIn(log, e => executorInDoubt(e) and e.call == c) and P::records.get(c) == "may_have_run")

  val oNoStartAfterNewerReconcile = startList.foldl(true, (b, s) => b and (s.mcp or not(s.afterNewer)))

  val oNoStartAfterCancel = startList.foldl(true, (b, s) => b and (s.mcp or not(s.afterCancel)))

  val oNotStartedOnlyWithoutStart =
    log.foldl(true, (b, e) => b and ((e.kind == "tool_result" and e.status == "not_started") implies oActCount(e.call, false) == 0))

  val oEndsTurnAfterAllResults =
    (oTurnEnded(oTurns) and not(oCancelled(oTurns))) implies
      CALLS.forall(c => oTurnOf(c) == oTurns implies oFinished(c))

  // dupSeen read as one flag, some delivery committed again, beside u1's acknowledgement: u1 is the
  // one delivery sent twice.
  val oDuplicateAcknowledged = P::dupSeen != Set() and P::acked.contains("u1")

  val oAttachedAfterReconcile = CALLS.exists(c => P::reconciledAt.get(c) > oStartedEpoch(c) and anyIn(log, e => e.kind == "tool_result" and e.author == "executor" and e.call == c))

  val oMayHaveRunMarked = anyIn(log, e => e.kind == "tool_result" and e.author == "driver" and e.status == "may_have_run")

  val oCheckpointCoversCall = anyIn(log, e => e.kind == "checkpoint" and CALLS.exists(c => oPlanned(c) and oPlannedIdx(c) < e.covers))

  val oCancelKilledRunning = anyIn(log, e => e.kind == "tool_result" and e.status == "cancelled")

  val oAttachedWhileStarting = CALLS.exists(c => P::records.get(c) == "starting" and P::reconciledAt.get(c) > oStartedEpoch(c))

  val oNotStartedReported = anyIn(log, e => e.kind == "tool_result" and e.status == "not_started")

  // The properties and witnesses the checks read.

  val NoLostInput = P::NoLostInput
  val OneResultPerCall = P::OneResultPerCall
  val NoSecondStart = P::NoSecondStart
  val FencedWrites = P::FencedWrites
  val CheckpointKeepsPairs = P::CheckpointKeepsPairs
  val MayHaveRunOnlyWithoutRecord = P::MayHaveRunOnlyWithoutRecord
  val NoStartAfterNewerReconcile = P::NoStartAfterNewerReconcile
  val NoStartAfterCancel = P::NoStartAfterCancel
  val NotStartedOnlyWithoutStart = P::NotStartedOnlyWithoutStart
  val NoStartWithoutAllow = P::NoStartWithoutAllow
  val DeniedNeverStarts = P::DeniedNeverStarts
  val OneHookFact = P::OneHookFact
  val NoMCPResend = P::NoMCPResend
  val NoSendWithoutStarted = P::NoSendWithoutStarted
  val ExecutorMayHaveRunOnlyAfterStart = P::ExecutorMayHaveRunOnlyAfterStart
  val EndsTurnAfterAllResults = P::EndsTurnAfterAllResults
  val duplicateAcknowledged = P::duplicateAcknowledged
  val staleDriverActive = P::staleDriverActive
  val attachedAfterReconcile = P::attachedAfterReconcile
  val mayHaveRunMarked = P::mayHaveRunMarked
  val checkpointCoversCall = P::checkpointCoversCall
  val cancelKilledRunning = P::cancelKilledRunning
  val attachedWhileStarting = P::attachedWhileStarting
  val notStartedReported = P::notStartedReported
  val executorMayHaveRunWithRecord = P::executorMayHaveRunWithRecord
  val executorMCPCancelInDoubt = P::executorMCPCancelInDoubt
  val executorMCPRestartInDoubt = P::executorMCPRestartInDoubt

  // Every summary variable is its fold over the log, every read a guard makes equals the read over
  // the log it stands for, and every property and witness equals its definition over the log.
  val Agrees = all {
    P::inputs == DELIVERIES.mapBy(u => oInputCount(u)),
    P::unseen == oUnseenInput,
    P::turns == oTurns,
    P::running == oRunning,
    1.to(P::turns).forall(t => P::turnEnded(t) == oTurnEnded(t)),
    P::cancelledTurns == 1.to(oTurns).filter(t => oCancelled(t)),
    P::running > 0 implies P::cancelAsked == oCancelAsked(P::running),
    P::planTurn == CALLS.mapBy(c => oTurnOf(c)),
    CALLS.forall(c => P::planned(c) == oPlanned(c)),
    P::startEpoch == CALLS.mapBy(c => oStartedEpoch(c)),
    CALLS.forall(c => P::startedIn(c) == oStartedIn(c)),
    P::results == CALLS.mapBy(c => oResults(c)),
    P::statuses == CALLS.mapBy(c => oStatuses(c)),
    P::unreachableSettled == CALLS.filter(c => anyIn(log, e =>
      e.kind == "tool_result" and e.status == "may_have_run" and e.call == c and oUnreachable(e))),
    CALLS.forall(c => P::finished(c) == oFinished(c)),
    P::unfinishedExecutor == CALLS.filter(c => not(oMCP(c)) and oStartedIn(c) and not(oFinished(c))),
    P::unfinishedMCP == CALLS.filter(c => oMCP(c) and oStartedIn(c) and not(oFinished(c))),
    CALLS.forall(c => 0.to(MAX_EPOCH).forall(e => P::newerThan(c, e) == oNewerThan(c, e))),
    CALLS.forall(c => P::startCancelled.contains(c) == (oStartedIn(c) and oStartOf(c, 0).afterCancel)),
    P::unfenced == not(oFencedWrites),
    P::checkpointed == anyIn(log, e => e.kind == "checkpoint"),
    P::coveredReplies == CALLS.filter(c => oReplyIdx(c) >= 0 and oReplyIdx(c) < oCovers),
    P::coveredResults == CALLS.filter(c => oResultIdx(c) >= 0 and oResultIdx(c) < oCovers),
    // compact's guard, and what it would cover, in every state.
    not(P::logEmpty) == (oBoundary > 0),
    P::coverNow._1 == CALLS.filter(c => oReplyIdx(c) >= 0 and oReplyIdx(c) < oBoundary),
    P::coverNow._2 == CALLS.filter(c => oResultIdx(c) >= 0 and oResultIdx(c) < oBoundary),
    P::starts == CALLS.mapBy(c => oActCount(c, false)),
    P::hooked == CALLS.filter(c => oHook(c)),
    P::mcp == CALLS.filter(c => oMCP(c)),
    P::executorMCP == CALLS.filter(c => oExecutorMCP(c)),
    P::hookFacts == CALLS.mapBy(c => (oHookCount(c), oHookAnswer(c), oHookEpoch(c))),
    P::mcpSends == CALLS.mapBy(c => oActCount(c, true)),
    NoStartWithoutAllow == startList.foldl(true, (ok, s) => ok and s.allow),
    DeniedNeverStarts == CALLS.forall(c => oHookAnswer(c).in(Set("deny", "fail")) implies (oActCount(c, false) + oActCount(c, true) == 0)),
    OneHookFact == CALLS.forall(c => oHookCount(c) <= 1),
    NoMCPResend == CALLS.forall(c => oActCount(c, true) + oActCount(c, false) <= 1),
    NoSendWithoutStarted == startList.foldl(true, (ok, s) => ok and (s.mcp implies s.committedStart)),
    NoLostInput == oNoLostInput,
    OneResultPerCall == oOneResultPerCall,
    NoSecondStart == oNoSecondStart,
    FencedWrites == oFencedWrites,
    CheckpointKeepsPairs == oCheckpointKeepsPairs,
    MayHaveRunOnlyWithoutRecord == oMayHaveRunOnlyWithoutRecord,
    ExecutorMayHaveRunOnlyAfterStart == oExecutorMayHaveRunOnlyAfterStart,
    NoStartAfterNewerReconcile == oNoStartAfterNewerReconcile,
    NoStartAfterCancel == oNoStartAfterCancel,
    NotStartedOnlyWithoutStart == oNotStartedOnlyWithoutStart,
    EndsTurnAfterAllResults == oEndsTurnAfterAllResults,
    duplicateAcknowledged == oDuplicateAcknowledged,
    attachedAfterReconcile == oAttachedAfterReconcile,
    mayHaveRunMarked == oMayHaveRunMarked,
    checkpointCoversCall == oCheckpointCoversCall,
    cancelKilledRunning == oCancelKilledRunning,
    attachedWhileStarting == oAttachedWhileStarting,
    notStartedReported == oNotStartedReported,
    executorMayHaveRunWithRecord == oExecutorMayHaveRunWithRecord,
    executorMCPCancelInDoubt == CALLS.exists(c => oExecutorMCP(c) and P::records.get(c) == "mcp_cancelled" and anyIn(log, e => executorInDoubt(e) and e.call == c)),
    executorMCPRestartInDoubt == anyIn(log, e => e.kind == "tool_result" and e.author == "driver" and e.status == "may_have_run" and P::mcpDropped.contains(e.call)),
  }

  // The actions. Each runs protocol's action of its name and appends what it commits, read from
  // the log.

  action keepHistory = all { log' = log, startList' = startList }

  action clientSend(u: str): bool = all { P::clientSend(u), keepHistory }

  action gwCommit(u: str): bool = all {
    P::gwCommit(u),
    log' = if (oInputCount(u) > 0) log else log.append({ ...NO_ENTRY, kind: "input", author: "gateway", delivery: u }),
    startList' = startList,
  }

  action gwAck(u: str): bool = all { P::gwAck(u), keepHistory }

  action gwCancel: bool = all {
    P::gwCancel,
    log' = log.append({ ...NO_ENTRY, kind: "cancel_requested", author: "gateway" }),
    startList' = startList,
  }

  action gwCrash: bool = all { P::gwCrash, keepHistory }

  action acquire(d: str): bool = all { P::acquire(d), keepHistory }

  action markMayHaveRun(d: str): bool = all {
    P::markMayHaveRun(d),
    val e = P::drvEpoch.get(d)
    log' = log.concat(oCallEntries(P::drvMissing.get(d).filter(c => not(oFinished(c))), { ...oDriverEntry("tool_result", e), status: "may_have_run" })),
    startList' = startList,
  }

  action settleUnreachable(d: str, c: str, cause: str): bool = all {
    P::settleUnreachable(d, c, cause),
    log' = log.append({ ...oDriverEntry("tool_result", P::drvEpoch.get(d)), call: c, status: "may_have_run", unreachableCause: cause }),
    startList' = startList,
  }

  action settleLostRun(d: str, c: str): bool = all {
    P::settleLostRun(d, c),
    log' = log.append({ ...oDriverEntry("tool_result", P::drvEpoch.get(d)), call: c, status: "may_have_run", unreachableCause: "lost_run" }),
    startList' = startList,
  }

  action startTurn(d: str): bool = all {
    P::startTurn(d),
    log' = log.append({ ...oDriverEntry("turn_started", P::drvEpoch.get(d)), turn: oTurns + 1 }),
    startList' = startList,
  }

  action replyWithEnding(d: str, calls: Set[str], ending: str): bool =
    replyWithPlan(d, calls, Set(), Set(), Set(), ending)

  action replyWithPlacement(d: str, calls: Set[str], beforeHooks: Set[str], driverMCP: Set[str], executorCalls: Set[str]): bool =
    replyWithPlan(d, calls, beforeHooks, driverMCP, executorCalls, "")

  action replyWithPlan(d: str, calls: Set[str], beforeHooks: Set[str], driverMCP: Set[str], executorCalls: Set[str], ending: str): bool = all {
    P::reply(d, calls, beforeHooks, driverMCP, executorCalls),
    val e = P::drvEpoch.get(d)
    val t = oRunning
    val plans = CALL_ORDER.select(c => calls.contains(c)).foldl([], (l, c) =>
      l.append({
        ...oDriverEntry("tool_planned", e),
        turn: t,
        call: c,
        status: if (c == ending) "ends_turn" else "",
        hooked: beforeHooks.contains(c),
        mcp: driverMCP.contains(c),
        executorMCP: executorCalls.contains(c),
      }))
    val end = if (calls == Set()) [{ ...oDriverEntry("turn_ended", e), turn: t, status: "done" }] else []
    log' = log.append({ ...oDriverEntry("model_reply", e), turn: t }).concat(plans).concat(end),
    startList' = startList,
  }

  action replyWithExtensions(d: str, calls: Set[str], beforeHooks: Set[str], driverMCP: Set[str]): bool =
    replyWithPlacement(d, calls, beforeHooks, driverMCP, Set())

  action replyWith(d: str, calls: Set[str]): bool = replyWithExtensions(d, calls, Set(), Set())

  // The append needs the pick, so the pick is made here, from protocol's domain.
  action reply(d: str): bool =
    nondet calls = P::replyPicks.oneOf()
    nondet plain = Bool.oneOf()
    if (plain) replyWith(d, calls)
    else {
      nondet beforeHooks = calls.powerset().oneOf()
      nondet driverMCP = calls.powerset().oneOf()
      nondet executorCalls = calls.exclude(driverMCP).powerset().oneOf()
      replyWithPlacement(d, calls, beforeHooks, driverMCP, executorCalls)
    }

  action sendRun(d: str, c: str): bool = all { P::sendRun(d, c), keepHistory }

  action runHook(d: str, c: str, outcome: str): bool = all { P::runHook(d, c, outcome), keepHistory }

  action writeHookFact(d: str, c: str): bool = all {
    P::writeHookFact(d, c),
    val e = P::drvEpoch.get(d)
    val answer = P::hookAnswer(c)
    val facts = log.append({ ...oDriverEntry("hook_ran", e), call: c, status: answer })
    all {
      log' = if (answer == "allow") facts else facts.append({ ...oDriverEntry("tool_result", e), call: c, status: "error" }),
    },
    startList' = startList,
  }

  action writeDriverStarted(d: str, c: str): bool = all {
    P::writeDriverStarted(d, c),
    log' = log.append({ ...oDriverEntry("tool_started", P::drvEpoch.get(d)), call: c }),
    startList' = startList,
  }

  action sendMCP(d: str, c: str): bool = all {
    P::sendMCP(d, c),
    log' = log,
    startList' = startList.append({ ...oStartOf(c, P::drvEpoch.get(d)), mcp: true }),
  }

  action applyMCP(c: str): bool = all { P::applyMCP(c), keepHistory }

  action writeMCPResult(d: str, c: str): bool = all {
    P::writeMCPResult(d, c),
    log' = log.append({ ...oDriverEntry("tool_result", P::drvEpoch.get(d)), call: c, status: "ok" }),
    startList' = startList,
  }

  action extensionDriverStep(d: str, c: str): bool = any {
    nondet outcome = P::HOOK_OUTCOMES.oneOf()
    runHook(d, c, outcome),
    writeHookFact(d, c),
    writeDriverStarted(d, c),
    sendMCP(d, c),
    writeMCPResult(d, c),
  }

  action mcpServerStep =
    nondet c = CALLS.oneOf()
    if (oMCP(c)) applyMCP(c) else exMCPLostResponse(c)

  action applyCancel(d: str): bool = all {
    P::applyCancel(d),
    val e = P::drvEpoch.get(d)
    log' = log
      .append({ ...oDriverEntry("cancel_applied", e), turn: oRunning })
      .append({ ...oDriverEntry("turn_ended", e), turn: oRunning, status: "cancelled" }),
    startList' = startList,
  }

  action sendKill(d: str, c: str): bool = all { P::sendKill(d, c), keepHistory }

  action compact(d: str): bool = all {
    P::compact(d),
    log' = log.append({ ...oDriverEntry("checkpoint", P::drvEpoch.get(d)), covers: oBoundary }),
    startList' = startList,
  }

  action pause(d: str): bool = all { P::pause(d), keepHistory }

  action resendReconcile(d: str): bool = all { P::resendReconcile(d), keepHistory }

  action driverFenced(d: str): bool = all { P::driverFenced(d), keepHistory }

  action driverCrash(d: str): bool = all { P::driverCrash(d), keepHistory }

  action expireOrphan: bool = all { P::expireOrphan, keepHistory }

  action exRun(cmd: Cmd): bool = all {
    P::exRun(cmd),
    val c = cmd.call
    val writes = not(P::stale(cmd)) and P::records.get(c) == "none" and P::fenceOk(cmd.epoch) and
      not(oCancelled(oTurnOf(c))) and not(oStartedIn(c)) and not(oFinished(c))
    log' = if (writes) log.append({ ...NO_ENTRY, kind: "tool_started", author: "executor", call: c, epoch: cmd.epoch }) else log,
    startList' = startList,
  }

  action exStart: bool = all {
    P::exStart,
    log' = log,
    startList' = startList.append(oStartOf(P::busyCall, P::busyEpoch)),
  }

  action toolwrapGateClosed(c: str): bool = all { P::toolwrapGateClosed(c), keepHistory }

  action toolwrapDie(c: str): bool = all { P::toolwrapDie(c), keepHistory }

  action exReconcile(cmd: Cmd): bool = all { P::exReconcile(cmd), keepHistory }

  action exKill(cmd: Cmd): bool = all { P::exKill(cmd), keepHistory }

  action procExit(c: str): bool = all { P::procExit(c), keepHistory }

  action exCollect(c: str): bool = {
    val t = oRunning
    val ends = t > 0 and oTurnOf(c) == t and
      anyIn(log, e => e.kind == "tool_planned" and e.turn == t and e.status == "ends_turn" and
        (if (e.call == c) P::records.get(c) == "ok" else oStatuses(e.call).contains("ok"))) and
      CALLS.forall(other => oTurnOf(other) != t or other == c or oFinished(other))
    val result = { ...NO_ENTRY, kind: "tool_result", author: "executor", call: c, status: P::records.get(c), epoch: oStartedEpoch(c) }
    val ending = if (ends) [{ ...oDriverEntry("turn_ended", P::leaseEpoch), turn: t, status: "done" }] else []
    all {
      ends implies P::leaseLive,
      P::exCollectEnding(c, ends),
      log' = log.append(result).concat(ending),
      startList' = startList,
    }
  }

  action exMCPLostResponse(c: str): bool = all {
    P::exMCPLostResponse(c),
    log' = log.append({ ...NO_ENTRY, kind: "tool_result", author: "executor", call: c, status: "may_have_run", epoch: oStartedEpoch(c) }),
    startList' = startList,
  }

  action exForget(c: str): bool = all { P::exForget(c), keepHistory }

  action exCrashWith(released: bool, dropped: Set[str]): bool = all {
    P::exCrashWith(released, dropped),
    log' = log,
    startList' = if (released) startList.append(oStartOf(P::busyCall, P::busyEpoch)) else startList,
  }

  action exCrash: bool =
    nondet released = P::RELEASED.oneOf()
    nondet dropped = P::crashPicks(released).oneOf()
    exCrashWith(released, dropped)

  action exRunCrash(cmd: Cmd, dropped: Set[str]): bool = all { P::exRunCrash(cmd, dropped), keepHistory }

  action machineLost: bool = all { P::machineLost, keepHistory }

  action init = all { P::init, log' = [], startList' = [] }

  // protocol's stepWeighted, branch for branch and weight for weight, over these actions. A trace
  // records the first action a step enters after its last any, so a branch with no any of its
  // own stays unnamed: fault's run crash, or traces would record runCrash.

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
      any { sendRun(d, c), sendKill(d, c), settleLostRun(d, c), extensionDriverStep(d, c) },
      resendReconcile(d),
      driverFenced(d),
    }

  action executorStep = any {
    all {
      P::inbox != Set(),
      nondet cmd = P::inbox.oneOf()
      any { exRun(cmd), exReconcile(cmd), exKill(cmd) },
    },
    exStart,
    all {
      val unfinished = CALLS.filter(c => not(oMCP(c)) and oStartedIn(c) and not(oFinished(c)))
      unfinished != Set(),
      nondet call = unfinished.oneOf()
      nondet d = DRIVERS.oneOf()
      nondet cause = P::UNREACHABLE_CAUSES.oneOf()
      settleUnreachable(d, call, cause),
    },
    nondet c = CALLS.oneOf()
    any { procExit(c), exCollect(c), exForget(c) },
  }

  action progress = any { gatewayStep, driverStep, executorStep, mcpServerStep, expireOrphan }

  action fault = any {
    gwCrash,
    nondet d = DRIVERS.oneOf()
    any { pause(d), driverCrash(d) },
    exCrash,
    exCrash,
    all {
      P::inbox != Set(),
      nondet cmd = P::inbox.oneOf()
      nondet dropped = P::runCrashPicks(cmd).oneOf()
      exRunCrash(cmd, dropped),
    },
    machineLost,
    nondet c = CALLS.oneOf()
    any { toolwrapGateClosed(c), toolwrapDie(c) },
  }

  action step = any { progress, progress, progress, progress, progress, progress, progress, fault }

  def isIdle(d: str): bool = all {
    P::drvEpoch.get(d) == 0,
    P::drvPhase.get(d) == "idle",
    P::drvSent.get(d) == Set(),
    P::drvKilled.get(d) == Set(),
    P::drvMissing.get(d) == Set(),
  }

  // Scripted runs. Each checks its path over the log, and ends with Agrees.

  run duplicateDeliveryTest =
    init
      .then(clientSend("u1"))
      .then(gwCommit("u1"))
      .then(gwAck("u1"))
      .then(clientSend("u1"))
      .then(gwCommit("u1"))
      .then(gwAck("u1"))
      .expect(oInputCount("u1") == 1 and oDuplicateAcknowledged and oNoLostInput)
      .expect(Agrees)

  // d1 starts c1, pauses past its lease, d2 attaches the running process and collects its result;
  // d1 wakes and can write nothing.
  run attachAfterLeaseLossTest =
    init
      .then(acquire("d1"))
      .then(clientSend("u1"))
      .then(gwCommit("u1"))
      .then(startTurn("d1"))
      .then(replyWith("d1", Set("c1")))
      .then(sendRun("d1", "c1"))
      .then(exRun({ kind: "run", call: "c1", calls: Set(), epoch: 1, driver: "d1" }))
      .then(exStart)
      .then(pause("d1"))
      .then(acquire("d2"))
      .then(exReconcile({ kind: "reconcile", call: "", calls: Set("c1"), epoch: 2, driver: "d2" }))
      .then(markMayHaveRun("d2"))
      .then(procExit("c1"))
      .then(exCollect("c1"))
      .expect(staleDriverActive and not(P::fenceOk(P::drvEpoch.get("d1"))))
      .then(driverFenced("d1"))
      .expect(all {
        not(oMayHaveRunMarked),
        oAttachedAfterReconcile,
        isIdle("d1"),
        startList.length() == 1,
        oNoSecondStart,
        oNoStartAfterNewerReconcile,
      })
      .expect(Agrees)

  // The machine that ran c1 dies with its record; the next driver marks c1 may-have-run.
  run mayHaveRunAfterRecordLossTest =
    init
      .then(acquire("d1"))
      .then(clientSend("u1"))
      .then(gwCommit("u1"))
      .then(startTurn("d1"))
      .then(replyWith("d1", Set("c1")))
      .then(sendRun("d1", "c1"))
      .then(exRun({ kind: "run", call: "c1", calls: Set(), epoch: 1, driver: "d1" }))
      .then(exStart)
      .then(machineLost)
      .then(driverCrash("d1"))
      .then(expireOrphan)
      .then(acquire("d2"))
      .then(exReconcile({ kind: "reconcile", call: "", calls: Set("c1"), epoch: 2, driver: "d2" }))
      .then(markMayHaveRun("d2"))
      .expect(oMayHaveRunMarked and oMayHaveRunOnlyWithoutRecord and oNoSecondStart)
      .expect(Agrees)

  // The first driver loses its lease, not the record. The next driver attaches
  // normally, then loses its route when the executor registration expires.
  run mayHaveRunAfterRegistrationExpiryTest =
    init
      .then(acquire("d1"))
      .then(clientSend("u1"))
      .then(gwCommit("u1"))
      .then(startTurn("d1"))
      .then(replyWith("d1", Set("c1")))
      .then(sendRun("d1", "c1"))
      .then(exRun({ kind: "run", call: "c1", calls: Set(), epoch: 1, driver: "d1" }))
      .then(exStart)
      .then(pause("d1"))
      .then(acquire("d2"))
      .then(exReconcile({ kind: "reconcile", call: "", calls: Set("c1"), epoch: 2, driver: "d2" }))
      .then(markMayHaveRun("d2"))
      .expect(not(oMayHaveRunMarked) and P::records.get("c1") == "running")
      .then(settleUnreachable("d2", "c1", "registration_expired"))
      .expect(all {
        P::records.get("c1") == "running",
        oStatuses("c1") == Set("may_have_run"),
        oMayHaveRunOnlyWithoutRecord,
        oFencedWrites,
        Agrees,
      })
      .then(procExit("c1"))
      .expect(P::records.get("c1") == "ok")
      .then(exForget("c1"))
      .expect(all {
        P::records.get("c1") == "none",
        oStatuses("c1") == Set("may_have_run"),
        oOneResultPerCall,
        startList.length() == 1,
        oNoSecondStart,
      })
      .expect(Agrees)

  // The cancel's stop could not be confirmed. A new driver sees the terminal
  // result, not a call to reconcile or run. The old tool still exits normally.
  run mayHaveRunAfterFailedStopTest =
    init
      .then(acquire("d1"))
      .then(clientSend("u1"))
      .then(gwCommit("u1"))
      .then(startTurn("d1"))
      .then(replyWith("d1", Set("c1")))
      .then(sendRun("d1", "c1"))
      .then(exRun({ kind: "run", call: "c1", calls: Set(), epoch: 1, driver: "d1" }))
      .then(exStart)
      .then(gwCancel)
      .then(applyCancel("d1"))
      .then(sendKill("d1", "c1"))
      .then(settleUnreachable("d1", "c1", "stop_unconfirmed"))
      .expect(P::records.get("c1") == "running" and oStatuses("c1") == Set("may_have_run"))
      .then(pause("d1"))
      .then(acquire("d2"))
      .expect(P::drvPhase.get("d2") == "active" and P::inbox == Set())
      .then(procExit("c1"))
      .then(exForget("c1"))
      .expect(all {
        P::records.get("c1") == "none",
        oStatuses("c1") == Set("may_have_run"),
        oOneResultPerCall,
        oNoSecondStart,
        startList.length() == 1,
        oFencedWrites,
      })
      .expect(Agrees)

  // d1's Run reaches the executor after d2 took the lease: its fenced write fails and nothing
  // starts; d2 runs the never-started call once.
  run staleRunStartsNothingTest =
    init
      .then(acquire("d1"))
      .then(clientSend("u1"))
      .then(gwCommit("u1"))
      .then(startTurn("d1"))
      .then(replyWith("d1", Set("c1")))
      .then(sendRun("d1", "c1"))
      .then(pause("d1"))
      .then(acquire("d2"))
      .then(exRun({ kind: "run", call: "c1", calls: Set(), epoch: 1, driver: "d1" }))
      .then(sendRun("d2", "c1"))
      .then(exRun({ kind: "run", call: "c1", calls: Set(), epoch: 2, driver: "d2" }))
      .then(exStart)
      .expect(startList.length() == 1 and startList[0].call == "c1" and startList[0].epoch == 2 and oNoSecondStart and oNoStartAfterNewerReconcile and oNoStartAfterCancel)
      .expect(Agrees)

  // A Run stays in flight while reconciliation reports it missing. The committed
  // result fences the late tool_started even under the current lease.
  run lostRunResultRefusesLateStartTest =
    init
      .then(acquire("d1"))
      .then(clientSend("u1"))
      .then(gwCommit("u1"))
      .then(startTurn("d1"))
      .then(replyWith("d1", Set("c1")))
      .then(sendRun("d1", "c1"))
      .then(settleLostRun("d1", "c1"))
      .expect(all {
        oStatuses("c1") == Set("may_have_run"),
        not(oStartedIn("c1")),
        P::inbox.exists(cmd => cmd.kind == "run" and cmd.call == "c1"),
        Agrees,
      })
      .then(exRun({ kind: "run", call: "c1", calls: Set(), epoch: 1, driver: "d1" }))
      .expect(not(oStartedIn("c1")) and P::inbox == Set() and P::busyCall == "" and P::NoStartAfterResult)
      .expect(oStatuses("c1") == Set("may_have_run") and Agrees)

  // A cancel during a running tool: the driver applies it, kills the process and the executor
  // logs the cancelled result.
  run cancelKillsRunningTest =
    init
      .then(acquire("d1"))
      .then(clientSend("u1"))
      .then(gwCommit("u1"))
      .then(startTurn("d1"))
      .then(replyWith("d1", Set("c1")))
      .then(sendRun("d1", "c1"))
      .then(exRun({ kind: "run", call: "c1", calls: Set(), epoch: 1, driver: "d1" }))
      .then(exStart)
      .then(gwCancel)
      .then(applyCancel("d1"))
      .then(sendKill("d1", "c1"))
      .then(exKill({ kind: "kill", call: "c1", calls: Set(), epoch: 1, driver: "d1" }))
      .then(exCollect("c1"))
      .expect(oCancelKilledRunning and oTurnEnded(1) and oNoStartAfterCancel)
      .expect(Agrees)

  // A Run queued before the cancel reaches the executor after cancel_applied: its fenced write
  // is refused and nothing starts.
  run cancelRefusesQueuedRunTest =
    init
      .then(acquire("d1"))
      .then(clientSend("u1"))
      .then(gwCommit("u1"))
      .then(startTurn("d1"))
      .then(replyWith("d1", Set("c1")))
      .then(sendRun("d1", "c1"))
      .then(gwCancel)
      .then(applyCancel("d1"))
      .then(exRun({ kind: "run", call: "c1", calls: Set(), epoch: 1, driver: "d1" }))
      .expect(not(oStartedIn("c1")) and P::busyCall == "" and P::inbox == Set())
      .expect(Agrees)

  // The executor crashes after it wrote the go line for c1 and before the Run ended. toolwrap
  // releases the tool; the next driver's Reconcile reports c1 live, and its result comes; c1 is
  // never marked may-have-run.
  run releasedToolAttachedTest =
    init
      .then(acquire("d1"))
      .then(clientSend("u1"))
      .then(gwCommit("u1"))
      .then(startTurn("d1"))
      .then(replyWith("d1", Set("c1")))
      .then(sendRun("d1", "c1"))
      .then(exRun({ kind: "run", call: "c1", calls: Set(), epoch: 1, driver: "d1" }))
      .then(exCrashWith(true, Set()))
      .then(pause("d1"))
      .then(acquire("d2"))
      .then(exReconcile({ kind: "reconcile", call: "", calls: Set("c1"), epoch: 2, driver: "d2" }))
      .then(markMayHaveRun("d2"))
      .then(procExit("c1"))
      .then(exCollect("c1"))
      .then(exForget("c1"))
      .expect(all {
        not(oMayHaveRunMarked),
        oAttachedAfterReconcile,
        startList.length() == 1,
        P::records.get("c1") == "none",
        oNoSecondStart,
        oNoStartAfterNewerReconcile,
        oMayHaveRunOnlyWithoutRecord,
      })
      .expect(Agrees)

  // The executor crashes before it released c1: toolwrap holds the tool at its gate. The next
  // driver's Reconcile reports c1 live, toolwrap reads the end of its input, and the result says
  // not_started; the tool never ran and c1 is never marked may-have-run.
  run heldToolwrapNeverStartsTest =
    init
      .then(acquire("d1"))
      .then(clientSend("u1"))
      .then(gwCommit("u1"))
      .then(startTurn("d1"))
      .then(replyWith("d1", Set("c1")))
      .then(sendRun("d1", "c1"))
      .then(exRun({ kind: "run", call: "c1", calls: Set(), epoch: 1, driver: "d1" }))
      .then(exCrashWith(false, Set()))
      .then(pause("d1"))
      .then(acquire("d2"))
      .expect(not(attachedWhileStarting))
      .then(exReconcile({ kind: "reconcile", call: "", calls: Set("c1"), epoch: 2, driver: "d2" }))
      .expect(attachedWhileStarting and Agrees)
      .then(markMayHaveRun("d2"))
      .then(toolwrapGateClosed("c1"))
      .then(exCollect("c1"))
      .expect(all {
        oNotStartedReported,
        not(oMayHaveRunMarked),
        startList.length() == 0,
        oNotStartedOnlyWithoutStart,
        oMayHaveRunOnlyWithoutRecord,
      })
      .expect(Agrees)

  // The same crash, but toolwrap dies while the executor is down: the restart drops the starting
  // record, the next driver's Reconcile reports c1 missing, and the driver marks it may-have-run.
  run orphanToolwrapDiedTest =
    init
      .then(acquire("d1"))
      .then(clientSend("u1"))
      .then(gwCommit("u1"))
      .then(startTurn("d1"))
      .then(replyWith("d1", Set("c1")))
      .then(sendRun("d1", "c1"))
      .then(exRun({ kind: "run", call: "c1", calls: Set(), epoch: 1, driver: "d1" }))
      .then(exCrashWith(false, Set("c1")))
      .then(pause("d1"))
      .then(acquire("d2"))
      .then(exReconcile({ kind: "reconcile", call: "", calls: Set("c1"), epoch: 2, driver: "d2" }))
      .then(markMayHaveRun("d2"))
      .expect(oMayHaveRunMarked and oMayHaveRunOnlyWithoutRecord and oNoSecondStart)
      .expect(Agrees)

  // The same crash, and toolwrap dies after the restart, while the executor follows it: the
  // follower records c1 not_started, and its result ends the call; nothing marks it may-have-run.
  run followedToolwrapDiesTest =
    init
      .then(acquire("d1"))
      .then(clientSend("u1"))
      .then(gwCommit("u1"))
      .then(startTurn("d1"))
      .then(replyWith("d1", Set("c1")))
      .then(sendRun("d1", "c1"))
      .then(exRun({ kind: "run", call: "c1", calls: Set(), epoch: 1, driver: "d1" }))
      .then(exCrashWith(false, Set()))
      .then(toolwrapDie("c1"))
      .then(pause("d1"))
      .then(acquire("d2"))
      .then(exReconcile({ kind: "reconcile", call: "", calls: Set("c1"), epoch: 2, driver: "d2" }))
      .then(markMayHaveRun("d2"))
      .then(exCollect("c1"))
      .expect(oNotStartedReported and not(oMayHaveRunMarked) and startList.length() == 0 and oNotStartedOnlyWithoutStart)
      .expect(Agrees)

  // A cancel reaches a call whose toolwrap holds the tool at its gate after an executor crash: the
  // Kill kills toolwrap and records the call not_started, whose result ends the call.
  run killStartingRecordsNotStartedTest =
    init
      .then(acquire("d1"))
      .then(clientSend("u1"))
      .then(gwCommit("u1"))
      .then(startTurn("d1"))
      .then(replyWith("d1", Set("c1")))
      .then(sendRun("d1", "c1"))
      .then(exRun({ kind: "run", call: "c1", calls: Set(), epoch: 1, driver: "d1" }))
      .then(exCrashWith(false, Set()))
      .then(gwCancel)
      .then(applyCancel("d1"))
      .then(sendKill("d1", "c1"))
      .then(exKill({ kind: "kill", call: "c1", calls: Set(), epoch: 1, driver: "d1" }))
      .then(exCollect("c1"))
      .expect(oNotStartedReported and oFinished("c1") and oTurnEnded(1) and startList.length() == 0 and oNotStartedOnlyWithoutStart)
      .expect(Agrees)

  // The executor deletes c1's record once the log holds its result. A Reconcile that names c1
  // afterwards answers missing, and the driver marks nothing: c1 has its result.
  run forgottenRecordNotMarkedTest =
    init
      .then(acquire("d1"))
      .then(clientSend("u1"))
      .then(gwCommit("u1"))
      .then(startTurn("d1"))
      .then(replyWith("d1", Set("c1")))
      .then(sendRun("d1", "c1"))
      .then(exRun({ kind: "run", call: "c1", calls: Set(), epoch: 1, driver: "d1" }))
      .then(exStart)
      .then(pause("d1"))
      .then(acquire("d2"))
      .then(procExit("c1"))
      .then(exCollect("c1"))
      .then(exForget("c1"))
      .then(exReconcile({ kind: "reconcile", call: "", calls: Set("c1"), epoch: 2, driver: "d2" }))
      .expect(P::drvMissing.get("d2") == Set("c1"))
      .then(markMayHaveRun("d2"))
      .expect(not(oMayHaveRunMarked) and oMayHaveRunOnlyWithoutRecord and oNoSecondStart)
      .expect(Agrees)

  // d1's Kill reaches the executor after d2's Reconcile: the executor refuses the stale Kill, and
  // d2's own Kill stops the call.
  run staleKillRefusedTest =
    init
      .then(acquire("d1"))
      .then(clientSend("u1"))
      .then(gwCommit("u1"))
      .then(startTurn("d1"))
      .then(replyWith("d1", Set("c1")))
      .then(sendRun("d1", "c1"))
      .then(exRun({ kind: "run", call: "c1", calls: Set(), epoch: 1, driver: "d1" }))
      .then(exStart)
      .then(gwCancel)
      .then(applyCancel("d1"))
      .then(sendKill("d1", "c1"))
      .then(pause("d1"))
      .then(acquire("d2"))
      .then(exReconcile({ kind: "reconcile", call: "", calls: Set("c1"), epoch: 2, driver: "d2" }))
      .then(exKill({ kind: "kill", call: "c1", calls: Set(), epoch: 1, driver: "d1" }))
      .expect(P::records.get("c1") == "running" and P::newest == 2)
      .then(markMayHaveRun("d2"))
      .then(sendKill("d2", "c1"))
      .then(exKill({ kind: "kill", call: "c1", calls: Set(), epoch: 2, driver: "d2" }))
      .expect(P::records.get("c1") == "cancelled")
      .expect(Agrees)

  // The executor dies inside c1's Run before the fenced write: no tool_started reaches the log,
  // toolwrap reads the end of its input, and c1 ends with a not_started result.
  run runCrashBeforeFenceTest =
    init
      .then(acquire("d1"))
      .then(clientSend("u1"))
      .then(gwCommit("u1"))
      .then(startTurn("d1"))
      .then(replyWith("d1", Set("c1")))
      .then(sendRun("d1", "c1"))
      .then(exRunCrash({ kind: "run", call: "c1", calls: Set(), epoch: 1, driver: "d1" }, Set()))
      .then(toolwrapGateClosed("c1"))
      .then(exCollect("c1"))
      .expect(not(oStartedIn("c1")) and oNotStartedReported and startList.length() == 0 and oNotStartedOnlyWithoutStart)
      .expect(Agrees)

  // Random runs do not reach this path (README.md). d1's Run of c1 dies before its fenced write,
  // and d2 takes the session with c1 not started and sends its own Run. toolwrap records c1
  // not_started, its result reaches the log and the record goes. d2's Run then reaches the
  // executor: its fenced write is refused, because the log already holds c1's result, so the tool
  // never runs. Without that refusal the tool starts after its not_started result.
  run runAfterResultRefusedTest =
    init
      .then(acquire("d1"))
      .then(clientSend("u1"))
      .then(gwCommit("u1"))
      .then(startTurn("d1"))
      .then(replyWith("d1", Set("c1")))
      .then(sendRun("d1", "c1"))
      .then(exRunCrash({ kind: "run", call: "c1", calls: Set(), epoch: 1, driver: "d1" }, Set()))
      .then(pause("d1"))
      .then(acquire("d2"))
      .expect(P::drvPhase.get("d2") == "active")
      .then(sendRun("d2", "c1"))
      .then(toolwrapGateClosed("c1"))
      .then(exCollect("c1"))
      .then(exForget("c1"))
      .then(exRun({ kind: "run", call: "c1", calls: Set(), epoch: 2, driver: "d2" }))
      .expect(all {
        not(oStartedIn("c1")),
        P::busyCall == "",
        P::records.get("c1") == "none",
        startList.length() == 0,
        oNoSecondStart,
        oNotStartedOnlyWithoutStart,
        oOneResultPerCall,
      })
      .expect(Agrees)

  // A compaction while c1 runs stops before the reply that made c1, not only before its
  // tool_planned: the log is input, turn_started, model_reply, tool_planned.
  run checkpointStopsBeforeReplyTest =
    init
      .then(acquire("d1"))
      .then(clientSend("u1"))
      .then(gwCommit("u1"))
      .then(startTurn("d1"))
      .then(replyWith("d1", Set("c1")))
      .then(compact("d1"))
      .expect(log[2].kind == "model_reply" and log[4].covers == 2 and oCheckpointKeepsPairs)
      .expect(Agrees)

  // A compaction after c1's result covers c1's reply and its result.
  run checkpointCoversCallTest =
    init
      .then(acquire("d1"))
      .then(clientSend("u1"))
      .then(gwCommit("u1"))
      .then(startTurn("d1"))
      .then(replyWith("d1", Set("c1")))
      .then(sendRun("d1", "c1"))
      .then(exRun({ kind: "run", call: "c1", calls: Set(), epoch: 1, driver: "d1" }))
      .then(exStart)
      .then(procExit("c1"))
      .then(exCollect("c1"))
      .then(compact("d1"))
      .expect(oCheckpointCoversCall and oCheckpointKeepsPairs and log[6].covers == 6)
      .expect(Agrees)

  action extensionTurn = init
    .then(acquire("d1"))
    .then(clientSend("u1"))
    .then(gwCommit("u1"))
    .then(startTurn("d1"))

  run hookRefusesBothPlacementsTest = extensionTurn
    .then(replyWithExtensions("d1", Set("c1", "c2"), Set("c1", "c2"), Set("c2")))
    .then(runHook("d1", "c1", "deny"))
    .then(writeHookFact("d1", "c1"))
    .then(runHook("d1", "c2", "fail"))
    .then(writeHookFact("d1", "c2"))
    .expect(log[5].kind == "hook_ran" and log[6].kind == "tool_result")
    .expect(log[7].kind == "hook_ran" and log[8].kind == "tool_result")
    .expect(oStatuses("c1") == Set("error") and oStatuses("c2") == Set("error"))
    .expect(startList == [] and not(oStartedIn("c1")) and not(oStartedIn("c2")))
    .expect(DeniedNeverStarts and OneHookFact and Agrees)

  action hookAllowRecovery = extensionTurn
    .then(replyWithExtensions("d1", Set("c1"), Set("c1"), Set()))
    .then(runHook("d1", "c1", "allow"))
    .then(writeHookFact("d1", "c1"))
    .then(driverCrash("d1"))
    .then(expireOrphan)
    .then(acquire("d2"))

  run hookNotRepeatedTest = hookAllowRecovery
    .expect(Agrees)
    .then(runHook("d2", "c1", "allow").fail())

  run hookAllowSurvivesCrashTest = hookAllowRecovery
    .then(sendRun("d2", "c1"))
    .then(exRun({ kind: "run", call: "c1", calls: Set(), epoch: 2, driver: "d2" }))
    .then(exStart)
    .expect(oHookCount("c1") == 1 and oActCount("c1", false) == 1)
    .expect(NoStartWithoutAllow and Agrees)

  action mcpInDoubtRecovery = extensionTurn
    .then(replyWithExtensions("d1", Set("c1"), Set("c1"), Set("c1")))
    .then(runHook("d1", "c1", "allow"))
    .then(writeHookFact("d1", "c1"))
    .then(writeDriverStarted("d1", "c1"))
    .then(sendMCP("d1", "c1"))
    .then(applyMCP("c1"))
    .then(pause("d1"))
    .then(acquire("d2"))

  run mcpNotResentTest = mcpInDoubtRecovery
    .expect(Agrees)
    .then(sendMCP("d2", "c1").fail())

  run mcpInDoubtAfterApplyTest = mcpInDoubtRecovery
    .then(markMayHaveRun("d2"))
    .expect(oStatuses("c1") == Set("may_have_run") and oActCount("c1", true) == 1)
    .expect(NoMCPResend and NoSendWithoutStarted and NoStartWithoutAllow and Agrees)

  run executorMayHaveRunWithRecordTest = extensionTurn
    .then(replyWithPlacement("d1", Set("c1"), Set(), Set(), Set("c1")))
    .then(sendRun("d1", "c1"))
    .then(exRun({ kind: "run", call: "c1", calls: Set(), epoch: 1, driver: "d1" }))
    .then(exStart)
    .then(pause("d1"))
    .then(exMCPLostResponse("c1"))
    .expect(executorMayHaveRunWithRecord and ExecutorMayHaveRunOnlyAfterStart)
    .expect(OneResultPerCall and NoMCPResend and NoSecondStart and Agrees)
    .then(exForget("c1"))
    .expect(oResults("c1") == 1 and not(executorMayHaveRunWithRecord) and Agrees)

  run executorRefusesInDoubtBeforeStartTest = extensionTurn
    .then(replyWithPlacement("d1", Set("c1"), Set(), Set(), Set("c1")))
    .then(sendRun("d1", "c1"))
    .then(exRunCrash({ kind: "run", call: "c1", calls: Set(), epoch: 1, driver: "d1" }, Set()))
    .expect(not(oStartedIn("c1")) and Agrees)
    .then(exMCPLostResponse("c1").fail())

  action executorMCPIssued = extensionTurn
    .then(replyWithPlacement("d1", Set("c1"), Set(), Set(), Set("c1")))
    .then(sendRun("d1", "c1"))
    .then(exRun({ kind: "run", call: "c1", calls: Set(), epoch: 1, driver: "d1" }))
    .then(exStart)

  run executorMCPCancelInDoubtTest = executorMCPIssued
    .then(gwCancel)
    .then(applyCancel("d1"))
    .then(sendKill("d1", "c1"))
    .then(exKill({ kind: "kill", call: "c1", calls: Set(), epoch: 1, driver: "d1" }))
    .then(exMCPLostResponse("c1"))
    .expect(executorMCPCancelInDoubt and OneResultPerCall and NoMCPResend and Agrees)

  run executorMCPRestartInDoubtTest = executorMCPIssued
    .then(exCrashWith(false, Set()))
    .then(pause("d1"))
    .then(acquire("d2"))
    .then(exReconcile({ kind: "reconcile", call: "", calls: Set("c1"), epoch: 2, driver: "d2" }))
    .then(markMayHaveRun("d2"))
    .expect(executorMCPRestartInDoubt and OneResultPerCall and NoMCPResend and Agrees)

  run mcpReusesCommittedHookTest = extensionTurn
    .then(replyWithExtensions("d1", Set("c1"), Set("c1"), Set("c1")))
    .then(runHook("d1", "c1", "allow"))
    .then(writeHookFact("d1", "c1"))
    .then(driverCrash("d1"))
    .then(expireOrphan)
    .then(acquire("d2"))
    .then(writeDriverStarted("d2", "c1"))
    .then(sendMCP("d2", "c1"))
    .then(applyMCP("c1"))
    .then(writeMCPResult("d2", "c1"))
    .expect(oHookCount("c1") == 1 and oStatuses("c1") == Set("ok") and Agrees)

  run mcpCompletesTest = extensionTurn
    .then(replyWithExtensions("d1", Set("c1"), Set(), Set("c1")))
    .then(writeDriverStarted("d1", "c1"))
    .then(sendMCP("d1", "c1"))
    .then(applyMCP("c1"))
    .then(writeMCPResult("d1", "c1"))
    .expect(oStatuses("c1") == Set("ok") and oActCount("c1", true) == 1)
    .expect(NoMCPResend and NoSendWithoutStarted and Agrees)

  action twoEndingResults =
    init
      .then(acquire("d1"))
      .then(clientSend("u1"))
      .then(gwCommit("u1"))
      .then(startTurn("d1"))
      .then(replyWithEnding("d1", Set("c1", "c2"), "c1"))
      .then(sendRun("d1", "c1"))
      .then(exRun({ kind: "run", call: "c1", calls: Set(), epoch: 1, driver: "d1" }))
      .then(exStart)
      .then(sendRun("d1", "c2"))
      .then(exRun({ kind: "run", call: "c2", calls: Set(), epoch: 1, driver: "d1" }))
      .then(exStart)
      .then(procExit("c1"))
      .then(exCollect("c1"))
      .expect(oRunning == 1 and oFinished("c1") and not(oFinished("c2")) and not(oTurnEnded(1)))
      .then(procExit("c2"))
      .then(exCollect("c2"))
      .expect(all {
        oFinished("c2"),
        oRunning == 0,
        countIn(log, e => e.kind == "turn_ended" and e.turn == 1) == 1,
        log[log.length() - 1].kind == "turn_ended",
        log[log.length() - 1].status == "done",
        countIn(log, e => e.kind == "model_call") == 0,
        countIn(log, e => e.kind == "model_reply" and e.turn == 1) == 1,
        EndsTurnAfterAllResults,
        Agrees,
      })

  run endsTurnTwoResults = twoEndingResults
  run endsTurnTwoResultsTest = twoEndingResults

  run failedEndingToolKeepsTurnOpenTest =
    init
      .then(acquire("d1"))
      .then(clientSend("u1"))
      .then(gwCommit("u1"))
      .then(startTurn("d1"))
      .then(replyWithEnding("d1", Set("c1"), "c1"))
      .then(sendRun("d1", "c1"))
      .then(exRunCrash({ kind: "run", call: "c1", calls: Set(), epoch: 1, driver: "d1" }, Set()))
      .then(toolwrapGateClosed("c1"))
      .then(exCollect("c1"))
      .expect(oStatuses("c1") == Set("not_started") and oRunning == 1 and not(oTurnEnded(1)))
      .expect(Agrees)
}

// The module of the sampled runs: the witnesses, the holds again on Quint's evaluator, and the
// planted faults' searches. They need no log, which made the witness run cost 1.6 times as much.
module agentsessionSim {
  import bounds.*
  import protocol(DRIVERS = DRIVERS, CALLS = CALLS, DELIVERIES = DELIVERIES, MAX_SENDS = MAX_SENDS, MAX_EPOCH = MAX_EPOCH, MAX_CRASHES = MAX_CRASHES) as P from "./protocol"

  action init = P::init
  action step = P::stepWeighted

  val NoLostInput = P::NoLostInput
  val OneResultPerCall = P::OneResultPerCall
  val NoSecondStart = P::NoSecondStart
  val FencedWrites = P::FencedWrites
  val CheckpointKeepsPairs = P::CheckpointKeepsPairs
  val MayHaveRunOnlyWithoutRecord = P::MayHaveRunOnlyWithoutRecord
  val NoStartAfterNewerReconcile = P::NoStartAfterNewerReconcile
  val NoStartAfterCancel = P::NoStartAfterCancel
  val NotStartedOnlyWithoutStart = P::NotStartedOnlyWithoutStart
  val NoStartWithoutAllow = P::NoStartWithoutAllow
  val DeniedNeverStarts = P::DeniedNeverStarts
  val OneHookFact = P::OneHookFact
  val NoMCPResend = P::NoMCPResend
  val NoSendWithoutStarted = P::NoSendWithoutStarted
  val ExecutorMayHaveRunOnlyAfterStart = P::ExecutorMayHaveRunOnlyAfterStart
  val EndsTurnAfterAllResults = P::EndsTurnAfterAllResults
  val duplicateAcknowledged = P::duplicateAcknowledged
  val staleDriverActive = P::staleDriverActive
  val attachedAfterReconcile = P::attachedAfterReconcile
  val mayHaveRunMarked = P::mayHaveRunMarked
  val checkpointCoversCall = P::checkpointCoversCall
  val cancelKilledRunning = P::cancelKilledRunning
  val attachedWhileStarting = P::attachedWhileStarting
  val notStartedReported = P::notStartedReported
  val executorMayHaveRunWithRecord = P::executorMayHaveRunWithRecord
  val executorMCPCancelInDoubt = P::executorMCPCancelInDoubt
  val executorMCPRestartInDoubt = P::executorMCPRestartInDoubt
}

// The module TLC searches, with each branch once. ViewSym counts a state and its swap of the two
// drivers as one: no definition of protocol names a driver, and every property quantifies over
// them.
module agentsessionTlc {
  import bounds.*
  import protocol(DRIVERS = DRIVERS, CALLS = CALLS, DELIVERIES = DELIVERIES, MAX_SENDS = MAX_SENDS, MAX_EPOCH = MAX_EPOCH, MAX_CRASHES = MAX_CRASHES) as P from "./protocol"

  action init = P::init
  action step = P::stepOnce

  val NoLostInput = P::NoLostInput
  val OneResultPerCall = P::OneResultPerCall
  val NoSecondStart = P::NoSecondStart
  val FencedWrites = P::FencedWrites
  val CheckpointKeepsPairs = P::CheckpointKeepsPairs
  val MayHaveRunOnlyWithoutRecord = P::MayHaveRunOnlyWithoutRecord
  val NoStartAfterNewerReconcile = P::NoStartAfterNewerReconcile
  val NoStartAfterCancel = P::NoStartAfterCancel
  val NotStartedOnlyWithoutStart = P::NotStartedOnlyWithoutStart
  val NoStartWithoutAllow = P::NoStartWithoutAllow
  val DeniedNeverStarts = P::DeniedNeverStarts
  val OneHookFact = P::OneHookFact
  val NoMCPResend = P::NoMCPResend
  val NoSendWithoutStarted = P::NoSendWithoutStarted
  val ExecutorMayHaveRunOnlyAfterStart = P::ExecutorMayHaveRunOnlyAfterStart
  val duplicateAcknowledged = P::duplicateAcknowledged
  val staleDriverActive = P::staleDriverActive
  val attachedAfterReconcile = P::attachedAfterReconcile
  val mayHaveRunMarked = P::mayHaveRunMarked
  val checkpointCoversCall = P::checkpointCoversCall
  val cancelKilledRunning = P::cancelKilledRunning
  val attachedWhileStarting = P::attachedWhileStarting
  val notStartedReported = P::notStartedReported
  val executorMayHaveRunWithRecord = P::executorMayHaveRunWithRecord
  val executorMCPCancelInDoubt = P::executorMCPCancelInDoubt
  val executorMCPRestartInDoubt = P::executorMCPRestartInDoubt

  pure def swap(d: str): str = if (d == "d1") "d2" else if (d == "d2") "d1" else d

  val View = (
    (P::pending, P::toAck, P::acked, P::sends, P::cancelSent, P::leaseEpoch, P::leaseLive),
    (P::drvEpoch, P::drvPhase, P::drvSent, P::drvKilled, P::drvMissing),
    (P::inbox, P::busyCall, P::busyEpoch, P::newest, P::records),
    (P::inputs, P::unseen, P::turns, P::turnOver, P::cancelAsked, P::cancelledTurns),
    (P::planTurn, P::replyNo, P::plannedBefore, P::doneBefore, P::plans),
    (P::startEpoch, P::startCancelled, P::results, P::statuses, P::maxEpoch, P::unfenced, P::unreachableSettled),
    (P::checkpointed, P::coveredReplies, P::coveredResults, P::crashes),
    (P::reconciledAt, P::starts, P::startedAfterOutcome, P::startedAfterNewer, P::startedAfterCancel, P::dupSeen),
    (P::hooked, P::mcp, P::hookPending, P::hookFacts, P::mcpSends, P::mcpApplied, P::earlyUse, P::earlySend, P::executorMCP, P::mcpDropped),
  )

  // Every driver-keyed map, and each command's driver, with d1 and d2 swapped.
  val Swapped = (
    View._1,
    (
      P::drvEpoch.keys().mapBy(d => P::drvEpoch.get(swap(d))),
      P::drvPhase.keys().mapBy(d => P::drvPhase.get(swap(d))),
      P::drvSent.keys().mapBy(d => P::drvSent.get(swap(d))),
      P::drvKilled.keys().mapBy(d => P::drvKilled.get(swap(d))),
      P::drvMissing.keys().mapBy(d => P::drvMissing.get(swap(d))),
    ),
    (P::inbox.map(m => { ...m, driver: swap(m.driver) }), P::busyCall, P::busyEpoch, P::newest, P::records),
    View._4, View._5, View._6, View._7, View._8, View._9,
  )

  val ViewSym = Set(View, Swapped)
}

// The module of the inductive check: IndInv holds initially, every step keeps it, and it implies
// each property. TypeOK gives each variable a finite set, which Apalache needs because it starts
// the step check from any state IndInv allows.
module agentsessionInd {
  import bounds.*
  import protocol(DRIVERS = DRIVERS, CALLS = CALLS, DELIVERIES = DELIVERIES, MAX_SENDS = MAX_SENDS, MAX_EPOCH = MAX_EPOCH, MAX_CRASHES = MAX_CRASHES) as P from "./protocol"

  action init = P::init
  action step = P::stepOnce

  val NoLostInput = P::NoLostInput
  val OneResultPerCall = P::OneResultPerCall
  val NoSecondStart = P::NoSecondStart
  val FencedWrites = P::FencedWrites
  val CheckpointKeepsPairs = P::CheckpointKeepsPairs
  val MayHaveRunOnlyWithoutRecord = P::MayHaveRunOnlyWithoutRecord
  val NoStartAfterNewerReconcile = P::NoStartAfterNewerReconcile
  val NoStartAfterCancel = P::NoStartAfterCancel
  val NotStartedOnlyWithoutStart = P::NotStartedOnlyWithoutStart
  val NoStartWithoutAllow = P::NoStartWithoutAllow
  val DeniedNeverStarts = P::DeniedNeverStarts
  val OneHookFact = P::OneHookFact
  val NoMCPResend = P::NoMCPResend
  val NoSendWithoutStarted = P::NoSendWithoutStarted
  val ExecutorMayHaveRunOnlyAfterStart = P::ExecutorMayHaveRunOnlyAfterStart

  pure val EPOCHS = 0.to(MAX_EPOCH)
  // Bounds keeps turns within the deliveries and call-planning replies within the calls: 2 each.
  pure val TURNS = 0.to(2)
  pure val PHASES = Set("idle", "reconciling", "reconciled", "active")
  pure val RECORDS = Set("none", "starting", "running", "ok", "cancelled", "not_started", "may_have_run", "mcp_cancelled")
  pure val STATUSES = Set("ok", "cancelled", "not_started", "may_have_run", "error", P::EXECUTOR_MAY_HAVE_RUN)
  pure val CMDS =
    tuples(Set("run", "kill"), CALLS, 1.to(MAX_EPOCH), DRIVERS).map(t => { kind: t._1, call: t._2, calls: Set(), epoch: t._3, driver: t._4 })
      .union(tuples(CALLS.powerset(), 1.to(MAX_EPOCH), DRIVERS).map(t => { kind: "reconcile", call: "", calls: t._1, epoch: t._2, driver: t._3 }))

  val TypeOK = all {
    P::pending.in(DELIVERIES.powerset()),
    P::toAck.in(DELIVERIES.powerset()),
    P::acked.in(DELIVERIES.powerset()),
    P::sends.in(DELIVERIES.setOfMaps(0.to(2))),
    P::cancelSent.in(Bool),
    P::leaseEpoch.in(EPOCHS),
    P::leaseLive.in(Bool),
    P::drvEpoch.in(DRIVERS.setOfMaps(EPOCHS)),
    P::drvPhase.in(DRIVERS.setOfMaps(PHASES)),
    P::drvSent.in(DRIVERS.setOfMaps(CALLS.powerset())),
    P::drvKilled.in(DRIVERS.setOfMaps(CALLS.powerset())),
    P::drvMissing.in(DRIVERS.setOfMaps(CALLS.powerset())),
    P::inbox.in(CMDS.powerset()),
    P::busyCall.in(CALLS.union(Set(""))),
    P::busyEpoch.in(EPOCHS),
    P::newest.in(EPOCHS),
    P::records.in(CALLS.setOfMaps(RECORDS)),
    P::inputs.in(DELIVERIES.setOfMaps(0.to(1))),
    P::unseen.in(Bool),
    P::turns.in(TURNS),
    P::turnOver.in(Bool),
    P::cancelAsked.in(Bool),
    P::cancelledTurns.in(1.to(2).powerset()),
    P::planTurn.in(CALLS.setOfMaps(TURNS)),
    P::replyNo.in(CALLS.setOfMaps(0.to(2))),
    P::plannedBefore.in(CALLS.setOfMaps(CALLS.powerset())),
    P::doneBefore.in(CALLS.setOfMaps(CALLS.powerset())),
    P::plans.in(0.to(2)),
    P::startEpoch.in(CALLS.setOfMaps(EPOCHS)),
    P::startCancelled.in(CALLS.powerset()),
    P::results.in(CALLS.setOfMaps(0.to(1))),
    P::statuses.in(CALLS.setOfMaps(STATUSES.powerset())),
    P::unreachableSettled.in(CALLS.powerset()),
    P::maxEpoch.in(EPOCHS),
    P::unfenced.in(Bool),
    P::checkpointed.in(Bool),
    P::coveredReplies.in(CALLS.powerset()),
    P::coveredResults.in(CALLS.powerset()),
    P::crashes.in(0.to(MAX_CRASHES)),
    P::reconciledAt.in(CALLS.setOfMaps(EPOCHS)),
    P::starts.in(CALLS.setOfMaps(0.to(1))),
    P::startedAfterOutcome.in(Bool),
    P::startedAfterNewer.in(Bool),
    P::startedAfterCancel.in(Bool),
    P::dupSeen.in(DELIVERIES.powerset()),
  }

  // Each turn starts on an input no earlier turn saw, and each counted reply plans calls of its
  // own, so turns and plans stay within TypeOK's ranges under every step.
  val Bounds = all {
    P::turns + (if (P::unseen) 1 else 0) <= DELIVERIES.filter(u => P::inputs.get(u) == 1).size(),
    P::plans <= CALLS.filter(c => P::planned(c)).size(),
  }

  val IndInv = TypeOK and Bounds and P::Inv and P::ExtensionTypes and P::InvExtensions

  // CI checks preservation on these disjoint disjunctions. steps-agree.sh checks that
  // their union is exactly stepOnce; the unsplit proof and TLC still take step.
  action proofAssume = IndInv
  action proofGateway = any { P::gatewayStep, P::expireOrphan }
  action proofDriverLog =
    nondet d = DRIVERS.oneOf()
    any {
      P::markMayHaveRun(d),
      P::startTurn(d),
      P::chooseReply(d),
      P::applyCancel(d),
      P::compact(d),
    }
  action proofDriverLease =
    nondet d = DRIVERS.oneOf()
    any {
      P::acquire(d),
      nondet c = CALLS.oneOf()
      any { P::sendRun(d, c), P::sendKill(d, c), P::settleLostRun(d, c), P::extensionDriverStep(d, c) },
      P::resendReconcile(d),
      P::driverFenced(d),
    }
  action proofExecutor = any { P::executorStep, P::mcpServerStep }
  action proofFaults = any { P::gwCrash, P::driverFault, P::machineLost, P::toolwrapFault }
  action proofCrash = any { P::exCrash, P::runCrash }
}

// The core replay samples plain executor calls. The scripted extension schedules drive
// the real driver instead of issuing its writes on the driver's behalf.
module agentsessionCoreReplay {
  import bounds.*
  import agentsession as A

  action init = A::init

  action reply(d: str): bool =
    nondet calls = CALLS.filter(c => not(A::oPlanned(c))).powerset().oneOf()
    A::replyWith(d, calls)

  action driverStep =
    nondet d = DRIVERS.oneOf()
    any {
      A::acquire(d), A::markMayHaveRun(d), A::startTurn(d), reply(d), A::applyCancel(d), A::compact(d),
      nondet c = CALLS.oneOf()
      any { A::sendRun(d, c), A::sendKill(d, c), A::settleLostRun(d, c) },
      A::resendReconcile(d), A::driverFenced(d),
    }

  action progress = any { A::gatewayStep, driverStep, A::executorStep, A::expireOrphan }
  action step = any { progress, progress, progress, progress, progress, progress, progress, A::fault }
}
