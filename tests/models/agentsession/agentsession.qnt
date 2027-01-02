// The agent harness's session protocol at the bounds its checks use. protocol.qnt holds the
// protocol with its bounds as constants, bounds.qnt the instance these checks read and
// agentsession_ind.qnt the inductive check; README.md says what each part stands for and which
// module each check reads.

// The module the scripted runs and TestSimulation's replay read: the protocol, with the session's
// ordered log and its tool starts kept as history no guard reads. Each action runs protocol's
// action of its name and appends what that action commits, so a trace names the log's actions and
// holds the log, and Agrees can check that the summary is the log's fold.
module agentsession {
  import bounds.* from "./bounds"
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
    taken: Set[str],
    attempt: str,
    usage: int,
    metered: bool,
    estimated: bool,
    covers: int,
    headEpoch: int,
    headLive: bool,
    // Trace evidence for R2, not a field of the persisted tool_result.
    unreachableCause: str,
    // The stop request this row belongs to, and the executor identity an evidence row names.
    request: int,
    inc: int,
    generation: int,
    instance: int,
    cutoff: int,
    // A challenged observation names its drain; 0 is a historical, unchallenged row.
    drainId: int,
    coveredThrough: int,
    basis: str,
  }

  // A tool process start, with what the log and the executor held at that moment.
  type Start = { call: str, epoch: int, afterOutcome: bool, afterNewer: bool, afterCancel: bool }

  // protocol's command type, which this module's actions name.
  type Cmd = { kind: str, call: str, calls: Set[str], epoch: int, driver: str }
  type ReaperReport = { inc: int, generation: int, request: int, cutoff: int }
  type CgroupReport = { inc: int, instance: int, request: int, cutoff: int }
  type Process = { call: str, inc: int, generation: int, instance: int }

  pure val NO_ENTRY: Entry = {
    kind: "",
    author: "",
    delivery: "",
    turn: 0,
    call: "",
    status: "",
    taken: Set(),
    attempt: "", usage: 0, metered: false, estimated: false,
    epoch: 0,
    covers: 0,
    headEpoch: 0,
    headLive: false,
    unreachableCause: "",
    request: 0, inc: 0, generation: 0, instance: 0, cutoff: 0,
    drainId: 0, coveredThrough: 0, basis: "",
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

  def oCancelled(t: int): bool = anyIn(log, e => e.turn == t and
    (e.kind == "cancel_applied" or (e.kind == "turn_ended" and e.status == "cancelled")))

  def oPlannedIdx(c: str): int = firstIdx(log, e => e.kind == "tool_planned" and e.call == c)

  def oPlanned(c: str): bool = oPlannedIdx(c) >= 0

  def oTurnOf(c: str): int = log.foldl(0, (t, e) => if (e.kind == "tool_planned" and e.call == c) e.turn else t)

  def oStartedIn(c: str): bool = anyIn(log, e => e.kind == "tool_started" and e.call == c)

  def oStartedEpoch(c: str): int = log.foldl(0, (n, e) => if (e.kind == "tool_started" and e.call == c) e.epoch else n)

  def oResultIdx(c: str): int = firstIdx(log, e => e.kind == "tool_result" and e.call == c)

  def oFinished(c: str): bool = oResultIdx(c) >= 0

  def oResults(c: str): int = countIn(log, e => e.kind == "tool_result" and e.call == c)

  def oStatuses(c: str): Set[str] =
    log.foldl(Set(), (s, e) => if (e.kind == "tool_result" and e.call == c) s.union(Set(e.status)) else s)

  // The log, not the protocol summary, decides which deliveries are still waiting. Stop requests
  // can overlap: each `stop_requested` makes every waiting input a stop input, and a
  // `stop_complete` takes its own inputs, leaving the others to the requests still pending.
  def oInputState = log.foldl({ waiting: Set(), atStop: Set(), settled: Set(), consumed: Set(), pending: Set() }, (s, e) =>
    if (e.kind == "input") { ...s, waiting: s.waiting.union(Set(e.delivery)) }
    else if (e.kind == "stop_requested") { ...s, atStop: s.waiting, pending: s.pending.union(Set(e.request)) }
    else if (e.kind == "stop_complete") {
      ...s, waiting: s.waiting.exclude(e.taken), settled: s.settled.union(e.taken),
      atStop: if (s.pending.exclude(Set(e.request)) == Set()) Set() else s.atStop.exclude(e.taken),
      pending: s.pending.exclude(Set(e.request)),
    }
    else if (e.kind == "turn_started" or e.kind == "turn_ended" or e.kind == "model_reply")
      { ...s, waiting: s.waiting.exclude(e.taken), atStop: s.atStop.exclude(e.taken), consumed: s.consumed.union(e.taken) }
    else s)


  def oModelCharges = log.foldl(Set(), (charges, e) =>
    if (e.kind == "model_charge") charges.union(Set({ attempt: e.attempt, usage: e.usage, metered: e.metered, estimated: e.estimated }))
    else charges)
  def oUnseenInput: bool = oInputState.waiting.exclude(P::settlingInputs) != Set()

  def oUnfinishedStarted: Set[str] = CALLS.filter(c => oStartedIn(c) and not(oFinished(c)))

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

  def oEvidenceEntry(i: int): Entry =
    { ...NO_ENTRY, kind: "evidence_settled", author: "executor",
      inc: i, coveredThrough: P::watermarkOf(i), basis: P::basisIn(i) }

  def oProofRows(proofs: Set[Process]): List[Entry] =
    CALL_ORDER.foldl({ closed: Set(), rows: [] }, (acc, c) => {
      val selected = proofs.filter(t => t.call == c)
      val closed = acc.closed.union(P::proofCloses(selected))
      val result = oCallEntries(P::proofResults(selected), { ...NO_ENTRY, kind: "tool_result",
        author: "executor", status: "not_started" })
      val evidence = selected.fold([], (rows, t) =>
        if (P::settlesOnClose(t.inc, closed) and not(P::settlesOnClose(t.inc, acc.closed)))
          rows.append(oEvidenceEntry(t.inc)) else rows)
      { closed: closed, rows: acc.rows.concat(result).concat(evidence) }
    }).rows

  // The durable reservation of one admission. A Run writes it in its own transaction under the
  // Run's epoch. A standalone reservation uses the current lease epoch.
  def oLaunchRow(c: str, g: int, inst: int, epoch: int): Entry =
    { ...NO_ENTRY, kind: "launch_reserved", author: "executor", call: c, epoch: epoch,
      inc: P::currentInc, generation: g, instance: inst }

  def oRunReservations(cmd: Cmd): List[Entry] =
    val i = P::currentInc
    val g = P::nextGeneration(i)
    val inst = P::nextInstance(i)
    val reaper = if (P::runOpensGeneration(cmd)) [oLaunchRow("", g, inst, cmd.epoch)] else []
    if (P::runTicketUnreserved(cmd.call)) reaper.append(oLaunchRow(cmd.call, g, inst, cmd.epoch)) else reaper

  // The start of call c's tool under a Run of epoch e. afterCancel: the tool_started this start
  // follows committed after its turn's cancel_applied.
  def oStartOf(c: str, e: int): Start = {
    val cancelIdx = firstIdx(log, x => x.kind == "cancel_applied" and x.turn == oTurnOf(c))
    {
      call: c,
      epoch: e,
      afterOutcome: oFinished(c),
      afterNewer: oNewerThan(c, e),
      afterCancel: cancelIdx >= 0 and cancelIdx < lastIdx(log, x => x.kind == "tool_started" and x.call == c),
    }
  }

  // The properties and witnesses over the log and the starts.

  val oNoLostInput = DELIVERIES.forall(u => oInputCount(u) <= 1 and (P::acked.contains(u) implies oInputCount(u) == 1))

  val oOneResultPerCall = CALLS.forall(c => oResults(c) <= 1)

  val oNoSecondStart =
    CALLS.forall(c => startList.select(s => s.call == c).length() <= 1) and
    startList.foldl(true, (b, s) => b and not(s.afterOutcome))

  val oFencedWrites = log.foldl(true, (b, e) => b and (e.author == "driver" implies (e.epoch == e.headEpoch and e.headLive)))

  val oCheckpointKeepsPairs = log.foldl(true, (b, e) => b and (e.kind == "checkpoint" implies oPairsKept(e.covers)))

  pure def oUnreachable(e: Entry): bool =
    e.unreachableCause == "registration_expired" or e.unreachableCause == "stop_unconfirmed" or e.unreachableCause == "lost_run" or e.unreachableCause == "fenced"

  val oMayHaveRunOnlyWithoutRecord = log.indices().forall(i => {
    val e = log[i]
    (e.kind == "tool_result" and e.status == "may_have_run") implies
      ((e.unreachableCause == "lost_run" or e.unreachableCause == "fenced" or anyIn(log.slice(0, i), x => x.kind == "tool_started" and x.call == e.call)) and
        (P::records.get(e.call) == "none" or oUnreachable(e)))
  })

  val oNoStartAfterNewerReconcile = startList.foldl(true, (b, s) => b and not(s.afterNewer))

  val oNoStartAfterCancel = startList.foldl(true, (b, s) => b and not(s.afterCancel))

  val oNotStartedOnlyWithoutStart =
    log.foldl(true, (b, e) => b and ((e.kind == "tool_result" and e.status == "not_started") implies startList.select(s => s.call == e.call).length() == 0))

  val oNoTurnFromInputAfterStop = log.foldl(
    { waiting: Set(), atStop: Set(), pending: Set(), stopping: false, valid: true }, (s, e) =>
      if (e.kind == "input") { ...s, waiting: s.waiting.union(Set(e.delivery)) }
      else if (e.kind == "stop_requested") { ...s, atStop: s.waiting, pending: s.pending.union(Set(e.request)), stopping: true }
      else if (e.kind == "stop_complete") {
        ...s, waiting: s.waiting.exclude(e.taken),
        atStop: if (s.pending.exclude(Set(e.request)) == Set()) Set() else s.atStop.exclude(e.taken),
        pending: s.pending.exclude(Set(e.request)), stopping: s.pending.exclude(Set(e.request)) != Set(),
      }
      else if (e.kind == "turn_started") {
        ...s, waiting: s.waiting.exclude(e.taken), atStop: s.atStop.exclude(e.taken),
        valid: s.valid and (not(s.stopping) or e.taken.subseteq(s.atStop)),
      }
      else if (e.kind == "model_reply") {
        ...s, waiting: s.waiting.exclude(e.taken), atStop: s.atStop.exclude(e.taken), valid: s.valid and not(s.stopping),
      }
      else if (e.kind == "turn_ended") { ...s, waiting: s.waiting.exclude(e.taken), atStop: s.atStop.exclude(e.taken) }
      else s).valid

  // dupSeen read as one flag, some delivery committed again, beside u1's acknowledgement: u1 is the
  // one delivery sent twice.
  val oDuplicateAcknowledged = P::dupSeen != Set() and P::acked.contains("u1")

  val oAttachedAfterReconcile = CALLS.exists(c => P::reconciledAt.get(c) > oStartedEpoch(c) and anyIn(log, e => e.kind == "tool_result" and e.author == "executor" and e.call == c))

  val oMayHaveRunMarked = anyIn(log, e => e.kind == "tool_result" and e.status == "may_have_run")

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
  val NoTurnFromInputAfterStop = P::NoTurnFromInputAfterStop
  val NoLiveProcessAtStopComplete = P::NoLiveProcessAtStopComplete
  val NoStartInRetiredInstance = P::NoStartInRetiredInstance
  val GenerationAdmissionFollowsEvidence = P::GenerationAdmissionFollowsEvidence
  val NoToolLeftByDischargedGeneration = P::NoToolLeftByDischargedGeneration
  val NoUnticketedFork = P::NoUnticketedFork
  val NoLaunchAfterSeal = P::NoLaunchAfterSeal
  val NoUnchallengedDrain = P::NoUnchallengedDrain
  val EmptyAfterChallenge = P::EmptyAfterChallenge
  val FenceClosesOpenCalls = P::FenceClosesOpenCalls
  val ChargesOnce = P::ChargesOnce
  val continuedAfterStop = P::continuedAfterStop
  val stopCompletedAfterFence = P::stopCompletedAfterFence
  val startedThenCancelledByStop = P::startedThenCancelledByStop
  val fenceClosedOpenCall = P::fenceClosedOpenCall
  val refusedThenCompleted = P::refusedThenCompleted
  val twoCyclesOnOneExecutor = P::twoCyclesOnOneExecutor
  val EndsTurnAfterAllResults = P::EndsTurnAfterAllResults
  val duplicateAcknowledged = P::duplicateAcknowledged
  val staleDriverActive = P::staleDriverActive
  val attachedAfterReconcile = P::attachedAfterReconcile
  val mayHaveRunMarked = P::mayHaveRunMarked
  val checkpointCoversCall = P::checkpointCoversCall
  val cancelKilledRunning = P::cancelKilledRunning
  val attachedWhileStarting = P::attachedWhileStarting
  val launchRightOpen = P::launchRightOpen
  val drainChallenged = P::drainChallenged
  val notStartedReported = P::notStartedReported

  // Every summary variable is its fold over the log, every read a guard makes equals the read over
  // the log it stands for, and every property and witness equals its definition over the log.
  val Agrees = all {
    // The sequence is the log's own: every transaction's rows, multirow ones included.
    P::rowSeq == log.length(),
    // A generation's cutoff is the position of its last committed `tool_started` in these rows,
    // and 0 where it committed none.
    P::genStarts.forall(m => m.seq > 0 and m.seq <= log.length() and log[m.seq - 1].kind == "tool_started"),
    P::inputs == DELIVERIES.mapBy(u => oInputCount(u)),
    P::waitingInputs.union(P::settlingInputs) == oInputState.waiting,
    P::stopInputs == oInputState.atStop,
    P::settledInputs == oInputState.settled,
    P::consumedInputs == oInputState.consumed,
    P::modelCharges == oModelCharges,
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
    P::fenceClosedCalls == CALLS.filter(c => anyIn(log, e => e.kind == "tool_result" and e.call == c and e.unreachableCause == "fenced")),
    CALLS.forall(c => P::finished(c) == oFinished(c)),
    P::unfinishedStarted == oUnfinishedStarted,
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
    P::starts == CALLS.mapBy(c => startList.select(s => s.call == c).length()),
    NoLostInput == oNoLostInput,
    OneResultPerCall == oOneResultPerCall,
    NoSecondStart == oNoSecondStart,
    FencedWrites == oFencedWrites,
    CheckpointKeepsPairs == oCheckpointKeepsPairs,
    MayHaveRunOnlyWithoutRecord == oMayHaveRunOnlyWithoutRecord,
    NoStartAfterNewerReconcile == oNoStartAfterNewerReconcile,
    NoStartAfterCancel == oNoStartAfterCancel,
    NotStartedOnlyWithoutStart == oNotStartedOnlyWithoutStart,
    NoTurnFromInputAfterStop == oNoTurnFromInputAfterStop,
    duplicateAcknowledged == oDuplicateAcknowledged,
    attachedAfterReconcile == oAttachedAfterReconcile,
    mayHaveRunMarked == oMayHaveRunMarked,
    checkpointCoversCall == oCheckpointCoversCall,
    cancelKilledRunning == oCancelKilledRunning,
    attachedWhileStarting == oAttachedWhileStarting,
    notStartedReported == oNotStartedReported,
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
    val e = P::drvEpoch.get(d)
    val taking = if (P::stopPending) oInputState.waiting.intersect(oInputState.atStop) else oInputState.waiting
    val end = if (P::stopPending) [{ ...oDriverEntry("turn_ended", e), turn: oTurns + 1, status: "cancelled" }] else []
    log' = log.append({ ...oDriverEntry("turn_started", e), turn: oTurns + 1, taken: taking }).concat(end),
    startList' = startList,
  }

  action replyWith(d: str, calls: Set[str]): bool = replyWithEnding(d, calls, "")

  action replyWithEnding(d: str, calls: Set[str], ending: str): bool = all {
    P::replyWith(d, calls),
    val e = P::drvEpoch.get(d)
    val t = oRunning
    val plans = oCallEntries(calls, { ...oDriverEntry("tool_planned", e), turn: t })
      .foldl([], (l, p) => l.append(if (p.call == ending) { ...p, status: "ends_turn" } else p))
    val end = if (calls == Set()) [{ ...oDriverEntry("turn_ended", e), turn: t, status: "done" }] else []
    log' = log.append({ ...oDriverEntry("model_reply", e), turn: t, taken: oInputState.waiting }).concat(plans).concat(end),
    startList' = startList,
  }

  // The append needs the pick, so the pick is made here, from protocol's domain.
  action reply(d: str): bool =
    nondet calls = P::replyPicks.oneOf()
    replyWith(d, calls)

  action sendRun(d: str, c: str): bool = all { P::sendRun(d, c), keepHistory }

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
      not(oCancelled(oTurnOf(c))) and not(oStartedIn(c)) and not(oFinished(c)) and
      not(P::stopPending) and P::canSpawn(P::currentInc) and P::runTicketAvailable(c) and P::runHasReaper(cmd)
    log' = if (writes) log.concat(oRunReservations(cmd))
      .append({ ...NO_ENTRY, kind: "tool_started", author: "executor", call: c, epoch: cmd.epoch })
      else log.concat(oProofRows(P::runRecoveryProofs(cmd))),
    startList' = startList,
  }

  // The refused Run that opened the generation first: its one reaper-kind reservation, under the
  // Run's epoch, and nothing for the call.
  action exRunOpensOnly(cmd: Cmd): bool = all {
    P::exRunOpensOnly(cmd),
    log' = log.append(oLaunchRow("", P::nextGeneration(P::currentInc), P::nextInstance(P::currentInc), cmd.epoch))
      .concat(oProofRows(P::runRecoveryProofs(cmd))),
    startList' = startList,
  }

  action exStart: bool = all {
    P::exStart,
    log' = log,
    startList' = startList.append(oStartOf(P::busyCall, P::busyEpoch)),
  }

  action toolwrapGateClosed(c: str): bool = all { P::toolwrapGateClosed(c), keepHistory }

  action toolwrapDie(c: str): bool = all { P::toolwrapDie(c), keepHistory }

  action keepGateProof(c: str): bool = all { P::keepGateProof(c), keepHistory }

  action keepNoForkProof(t: Process, cmd: Cmd): bool = all { P::keepNoForkProof(t, cmd), keepHistory }

  action exResumeProof(c: str): bool = all {
    P::exResumeProof(c),
    log' = log.concat(oProofRows(P::proofSettlements(Set(c), P::newest))),
    startList' = startList,
  }

  action exReleaseFails: bool = all {
    P::exReleaseFails,
    log' = log.concat(oProofRows(Set(P::trackedAttempt(P::busyCall)))),
    startList' = startList,
  }

  action exReconcile(cmd: Cmd): bool = all {
    P::exReconcile(cmd),
    log' = if (P::keptProofs == Set()) log else log.concat(oProofRows(P::reconcileProofs(cmd))),
    startList' = startList,
  }

  action exReconcileFails(cmd: Cmd): bool = all { P::exReconcileFails(cmd), keepHistory }

  action exKill(cmd: Cmd): bool = all { P::exKill(cmd), keepHistory }

  action procExit(c: str): bool = all { P::procExit(c), keepHistory }

  action exCollect(c: str): bool = {
    val t = oRunning
    val ends = t > 0 and oTurnOf(c) == t and
      anyIn(log, e => e.kind == "tool_planned" and e.turn == t and e.status == "ends_turn" and
        (if (e.call == c) P::records.get(c) == "ok" else oStatuses(e.call).contains("ok"))) and
      CALLS.forall(other => oTurnOf(other) != t or other == c or oFinished(other))
    val result = { ...NO_ENTRY, kind: "tool_result", author: "executor", call: c, status: P::records.get(c), epoch: oStartedEpoch(c) }
    val ending = oCollectionEvidence(c).concat(
      if (ends) [{ ...oDriverEntry("turn_ended", P::leaseEpoch), turn: t, status: "done" }] else [])
    all {
      ends implies P::leaseLive,
      P::exCollectEnding(c, ends),
      log' = log.append(result).concat(ending),
      startList' = startList,
    }
  }

  def oCollectionEvidence(c: str): List[Entry] = {
    val i = P::callInc.get(c)
    if (P::settlesOnClose(i, P::proofCloses(P::collectedProof(c)))) [oEvidenceEntry(i)] else []
  }

  action exForget(c: str): bool = all {
    P::exForget(c),
    log' = log.concat(oCollectionEvidence(c)),
    startList' = startList,
  }

  action exCrashWith(released: bool, dropped: Set[str]): bool = all {
    P::exCrashWith(released, dropped),
    log' = log,
    startList' = if (released) startList.append(oStartOf(P::busyCall, P::busyEpoch)) else startList,
  }

  action exCrash: bool =
    nondet released = P::RELEASED.oneOf()
    nondet dropped = P::crashPicks(released).oneOf()
    exCrashWith(released, dropped)

  // A crash after the reservation and before the start: the reservation row stays committed.
  action exRunCrash(cmd: Cmd, dropped: Set[str]): bool = all {
    P::exRunCrash(cmd, dropped),
    log' = log.concat(oRunReservations(cmd)),
    startList' = startList,
  }

  action machineLost: bool = all { P::machineLost, keepHistory }

  action sendModel(d: str, a: str): bool = all { P::sendModel(d, a), keepHistory }
  action finishStoppedAttempt(d: str, a: str, usage: int, metered: bool, estimated: bool): bool = all {
    P::finishStoppedAttempt(d, a, usage, metered, estimated),
    log' = if (usage == 0) log else log.append({ ...oDriverEntry("model_charge", P::drvEpoch.get(d)), attempt: a, usage: usage, metered: metered, estimated: estimated }),
    startList' = startList,
  }
  // One transaction, two ordered rows for this session: the request, then the roster of the
  // children it covers. This session model holds no child, so the roster is always empty.
  action stopRequest: bool = all {
    P::stopRequest,
    log' = log
      .append({ ...NO_ENTRY, kind: "stop_requested", author: "gateway", request: P::stopCount + 1 })
      .append({ ...NO_ENTRY, kind: "stop_children", author: "gateway", request: P::stopCount + 1, taken: Set() }),
    startList' = startList,
  }
  action childrenComplete: bool = all { P::childrenComplete, keepHistory }
  action childrenBlock: bool = all { P::childrenBlock, keepHistory }
  action tryComplete(d: str): bool = all { P::tryComplete(d), keepHistory }
  action completeRefused: bool = all { P::completeRefused, keepHistory }
  action retryStops(d: str): bool = all { P::retryStops(d), keepHistory }
  // The completion names its request, and its row carries the inputs the driver chose to settle
  // when it began; a request that arrived since adds stop inputs this completion does not take.
  action completeStop(d: str, k: int): bool = all {
    P::completeStop(d, k),
    log' = log.append({ ...oDriverEntry("stop_complete", P::drvEpoch.get(d)), request: k, taken: P::settlingInputs }),
    startList' = startList,
  }

  action cancelForStop(d: str): bool = all {
    P::cancelForStop(d),
    val e = P::drvEpoch.get(d)
    all {
      log' = log
        .append({ ...oDriverEntry("cancel_applied", e), turn: oRunning })
        .append({ ...oDriverEntry("turn_ended", e), turn: oRunning, status: "cancelled", taken: oInputState.waiting.intersect(oInputState.atStop) }),
      startList' = startList,
    },
  }
  action cancelUnstartedForStop(d: str, c: str): bool = all {
    P::cancelUnstartedForStop(d, c),
    log' = log.append({ ...oDriverEntry("tool_result", P::drvEpoch.get(d)), call: c, status: "cancelled" }),
    startList' = startList,
  }
  action reaperDies(i: int): bool = all { P::reaperDies(i), keepHistory }
  // The reaper's answers commit when the executor accepts them, so each writes its own row.
  action processesLost(i: int): bool = all {
    P::processesLost(i),
    log' = log.append({ ...NO_ENTRY, kind: "processes_lost", author: "executor",
      inc: i, generation: P::gen.get(i), request: P::stopCount }),
    startList' = startList,
  }
  action endProcesses(i: int): bool = all {
    P::endProcesses(i),
    log' = log.concat(oProofRows(P::proofSettlements(CALLS, P::newest))),
    startList' = startList,
  }
  action confirmReaperDrained(i: int, k: int): bool = all { P::confirmReaperDrained(i, k), keepHistory }

  action endIdleGeneration(i: int): bool = all {
    P::endIdleGeneration(i),
    log' = log.concat(oProofRows(P::proofSettlements(CALLS, P::newest))),
    startList' = startList,
  }

  action deliverDrainedReportOne(r: ReaperReport): bool = all {
    P::deliverDrainedReportOne(r),
    val marks = P::drainedReportMarks(r)
    val closes = P::closedLaunch.union(marks.map(e => e.ticket))
    val cleared = P::pendingDeath.filter(d => not(P::answeredBy(d, r)))
    val settles = marks != Set() and P::settledThrough.get(r.inc) < P::watermarkOf(r.inc) and
      P::dischargedAfter(r.inc, P::reportsDelivered.union(Set(r)), P::cgroupAccepted, closes, P::physicalLive, cleared)
    all {
      log' = log.append({ ...NO_ENTRY, kind: "processes_ended", author: "executor",
        inc: r.inc, generation: r.generation, cutoff: r.cutoff, request: r.request,
        drainId: if (r.request == 0) 3 else r.request,
      }).concat(if (settles) [oEvidenceEntry(r.inc)] else []),
      startList' = startList,
    },
  }

  action deliverDrainedReport: bool = all {
    P::reaperDrains != Set(),
    nondet d = P::reaperDrains.oneOf()
    deliverDrainedReportOne(d.report),
  }
  action deliverReport: bool = all {
    P::reportsSent != Set(),
    nondet r = P::reportsSent.oneOf()
    deliverReportOne(r),
  }
  action deliverReportOne(r: ReaperReport): bool = all {
    P::deliverReportOne(r),
    // A refused report is an error and commits nothing; an accepted one commits its answer once.
    log' = if (P::reportsDelivered.contains(r) or not(P::reportAccepted(r))) log else
      log.append({ ...NO_ENTRY, kind: "processes_ended", author: "executor",
        inc: r.inc, generation: r.generation, cutoff: r.cutoff, request: r.request }),
    startList' = startList,
  }
  action cgroupRetired(i: int, k: int): bool = all {
    P::cgroupRetired(i, k),
    log' = log.append({ ...NO_ENTRY, kind: "cgroup_retired", author: "executor",
      inc: i, instance: P::instance.get(i), request: k, cutoff: log.length() }),
    startList' = startList,
  }
  action cgroupKill(i: int, k: int): bool = all { P::cgroupKill(i, k), keepHistory }
  action cgroupObserveEmpty(i: int, k: int): bool = all { P::cgroupObserveEmpty(i, k), keepHistory }
  action cgroupEnded(i: int, k: int): bool = all { P::cgroupEnded(i, k), keepHistory }
  action deliverCgroupReport: bool = all {
    P::cgroupSent != Set(),
    nondet r = P::cgroupSent.oneOf()
    deliverCgroupReportOne(r),
  }
  action deliverCgroupReportOne(r: CgroupReport): bool = all {
    P::deliverCgroupReportOne(r),
    val marks = P::groupDischargeMarks(r)
    val ca = P::cgroupAccepted.union(Set(r))
    val closes = P::closedLaunch.union(marks.map(e => e.ticket))
    val cleared = P::pendingDeath.exclude(Set({ inc: r.inc, instance: r.instance }))
    val settles = marks != Set() and P::settledThrough.get(r.inc) < P::watermarkOf(r.inc) and
      P::dischargedAfter(r.inc, P::reportsDelivered, ca, closes, P::physicalLive, cleared)
    all {
      log' = if (P::cgroupAccepted.contains(r) or not(P::cgroupReportAccepted(r))) log else
        log.append({ ...NO_ENTRY, kind: "processes_ended", author: "executor",
          inc: r.inc, instance: r.instance, request: r.request, cutoff: r.cutoff,
          drainId: r.request,
        }).concat(if (settles) [{ ...oEvidenceEntry(r.inc), basis: P::basisWith(r.inc, ca) }] else []),
      startList' = startList,
    },
  }
  // The challenge is a private row of the drain, so the log carries none of it. Its only public
  // trace is the drain id a challenged observation echoes.
  action confirmDrained(i: int, k: int): bool = all { P::confirmDrained(i, k), keepHistory }
  // The aggregate: written once every obligation of the session on this incarnation through its
  // watermark is discharged. Only this row, or an authenticated fence, clears the core's wait.
  action settleEvidence(i: int): bool = all {
    P::settleEvidence(i),
    log' = log.append(oEvidenceEntry(i)),
    startList' = startList,
  }
  // Every accepted admission commits its reservation before anything forks. The ticket's later
  // transitions are row updates of that reservation, not events of their own.
  action reserveLaunch(c: str): bool = reserveLaunchAt(c, P::launchGeneration(c))

  action reserveLaunchAt(c: str, g: int): bool = all {
    P::reserveLaunchAt(c, g),
    log' = log.append(oLaunchRow(if (c == P::HELPER) "" else c, g, P::launchInstance(c), P::leaseEpoch)),
    startList' = startList,
  }
  action reserveLaunchIn(c: str, g: int, id: P::Death): bool = all {
    P::reserveLaunchIn(c, g, id),
    log' = log.append(oLaunchRow(if (c == P::HELPER) "" else c, g, P::launchInstance(c), P::leaseEpoch)),
    startList' = startList,
  }
  action dupReserveLaunch(t: Process): bool = dupReserveLaunchWithWorkspace(t, true)
  action dupReserveLaunchWithWorkspace(t: Process, matches: bool): bool =
    all { P::dupReserveLaunchWithWorkspace(t, matches), keepHistory }
  action claimLaunch(t: Process): bool = all { P::claimLaunch(t), keepHistory }
  action handoffLaunch(t: Process): bool = handoffLaunchWithChild(t, true)
  action handoffLaunchWithChild(t: Process, valid: bool): bool =
    all { P::handoffLaunchWithChild(t, valid), keepHistory }
  action adoptHandoff(t: Process): bool = all { P::adoptHandoff(t), keepHistory }
  action abortLaunch(t: Process): bool = all {
    P::abortLaunch(t),
    log' = if (P::settlesOnClose(t.inc, Set(t))) log.append(oEvidenceEntry(t.inc)) else log,
    startList' = startList,
  }
  action closeExecFailed(t: Process, leaf: int): bool = all {
    P::closeExecFailed(t, leaf),
    log' = if (P::settlesOnClose(t.inc, Set(t))) log.append(oEvidenceEntry(t.inc)) else log,
    startList' = startList,
  }
  action fenceExecutor(d: str, i: int): bool = all {
    P::fenceExecutor(d, i),
    val closed = CALLS.filter(c => P::callInc.get(c) == i and oPlanned(c) and not(oFinished(c)))
    all {
      log' = log
        .append({ ...oDriverEntry("calls_fenced", P::drvEpoch.get(d)), inc: i, request: P::stopCount })
        .concat(oCallEntries(closed, { ...oDriverEntry("tool_result", P::drvEpoch.get(d)), status: "may_have_run", unreachableCause: "fenced" })),
      startList' = startList,
    },
  }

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
      any { sendRun(d, c), sendKill(d, c), settleLostRun(d, c) },
      resendReconcile(d),
      driverFenced(d),
    }

  action executorStep = any {
    all {
      P::inbox != Set(),
      nondet cmd = P::inbox.oneOf()
      any { exRun(cmd), exRunOpensOnly(cmd), exReconcile(cmd), exKill(cmd) },
    },
    exStart,
    all {
      oUnfinishedStarted != Set(),
      nondet call = oUnfinishedStarted.oneOf()
      nondet d = DRIVERS.oneOf()
      nondet cause = P::UNREACHABLE_CAUSES.oneOf()
      settleUnreachable(d, call, cause),
    },
    nondet c = CALLS.oneOf()
    any { procExit(c), exCollect(c), exForget(c) },
  }

  action stopDriverStep =
    nondet d = DRIVERS.oneOf()
    nondet c = CALLS.oneOf()
    nondet k = P::REQUESTS.oneOf()
    any { cancelForStop(d), cancelUnstartedForStop(d, c), tryComplete(d), completeStop(d, k), retryStops(d) }
  action stopStep = any { stopRequest, childrenComplete, childrenBlock, completeRefused, stopDriverStep }
  action reaperStep =
    nondet i = P::INCARNATIONS.oneOf()
    nondet d = DRIVERS.oneOf()
    nondet k = P::REQUESTS.union(Set(0)).oneOf()
    any {
      reaperDies(i), processesLost(i), endProcesses(i), endIdleGeneration(i), confirmReaperDrained(i, k),
      deliverReport, deliverDrainedReport, cgroupRetired(i, k), confirmDrained(i, k), settleEvidence(i),
      cgroupKill(i, k), cgroupObserveEmpty(i, k), cgroupEnded(i, k), deliverCgroupReport, fenceExecutor(d, i),
    }

  action launchStep = any {
    nondet c = CALLS.union(Set("", P::HELPER)).oneOf()
    reserveLaunch(c),
    all {
      P::reservedLaunch != Set(),
      nondet t = P::reservedLaunch.oneOf()
      nondet leaf = 1.to(4).oneOf()
      any {
        all { not(P::dupLaunch.contains(t)), dupReserveLaunch(t) },
        claimLaunch(t), handoffLaunch(t), adoptHandoff(t), abortLaunch(t), closeExecFailed(t, leaf),
      },
    },
  }
  action modelStep =
    nondet d = DRIVERS.oneOf()
    nondet a = P::MODEL_ATTEMPTS.oneOf()
    nondet usage = 0.to(2).oneOf()
    nondet metered = Bool.oneOf()
    nondet estimated = Bool.oneOf()
    any { sendModel(d, a), finishStoppedAttempt(d, a, usage, metered, estimated) }
  action proofRecoveryStep = any {
    exReleaseFails,
    all {
      P::inbox != Set(),
      nondet cmd = P::inbox.oneOf()
      exReconcileFails(cmd),
    },
    all {
      P::reservedLaunch != Set(),
      P::inbox != Set(),
      nondet t = P::reservedLaunch.oneOf()
      nondet cmd = P::inbox.oneOf()
      keepNoForkProof(t, cmd),
    },
    nondet c = CALLS.oneOf()
    any { keepGateProof(c), exResumeProof(c) },
  }
  action progress = any { gatewayStep, driverStep, executorStep, proofRecoveryStep, expireOrphan, stopStep, reaperStep, modelStep, launchStep }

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

  // The steps ImplA9's replay can drive: the gateway, driver, executor, lease-expiry and fault
  // actions, weighted as `step` weights them. Every transition here is also a transition of
  // `step`, so a walk of it reaches only states `step` reaches.
  action replayProgress = any { gatewayStep, driverStep, executorStep, expireOrphan }
  action replayStep = any { replayProgress, replayProgress, replayProgress, replayProgress, replayProgress, replayProgress, replayProgress, fault }

  def isIdle(d: str): bool = all {
    P::drvEpoch.get(d) == 0,
    P::drvPhase.get(d) == "idle",
    P::drvSent.get(d) == Set(),
    P::drvKilled.get(d) == Set(),
    P::drvMissing.get(d) == Set(),
  }

  // Scripted runs. Each checks its path over the log, and ends with Agrees.

  // Deliver a second input during a turn so the reply must clear the unseen flag.
  action summaryWitness =
    if (P::leaseEpoch == 0) acquire("d1")
    else if (P::sends.get("u1") == 0) clientSend("u1")
    else if (P::inputs.get("u1") == 0) gwCommit("u1")
    else if (P::turns == 0) startTurn("d1")
    else if (P::sends.get("u2") == 0) clientSend("u2")
    else if (P::inputs.get("u2") == 0) gwCommit("u2")
    else replyWith("d1", Set())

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
      .then(bookReaper(1, 1))
      .then(pause("d1"))
      .then(acquire("d2"))
      .then(exRun({ kind: "run", call: "c1", calls: Set(), epoch: 1, driver: "d1" }))
      .then(sendRun("d2", "c1"))
      .then(exRun({ kind: "run", call: "c1", calls: Set(), epoch: 2, driver: "d2" }))
      .then(exStart)
      .expect(startList == [{ call: "c1", epoch: 2, afterOutcome: false, afterNewer: false, afterCancel: false }])
      .expect(Agrees)

  // A Run stays in flight while reconciliation reports it missing. The committed
  // result fences the late tool_started even under the current lease. The late Run still opened
  // the session's generation first, since none was open: one reaper-kind reservation under the
  // Run's epoch, and nothing for the call.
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
      .then(exRunOpensOnly({ kind: "run", call: "c1", calls: Set(), epoch: 1, driver: "d1" }))
      .expect(not(oStartedIn("c1")) and P::inbox == Set() and P::busyCall == "" and P::NoStartAfterResult)
      .expect(oStatuses("c1") == Set("may_have_run") and Agrees)
      .expect(all {
        P::gen.get(1) == 1, P::reaperAlive.get(1), P::records.get("c1") == "none",
        P::lastReserve.get(1) == 1, P::lastStart.get(1) == 0, P::cutoffOf(1, 1) == 0,
        log[log.length() - 1] == { ...NO_ENTRY, kind: "launch_reserved", author: "executor", call: "", epoch: 1,
          inc: 1, generation: 1, instance: 1 },
        countIn(log, e => e.kind == "launch_reserved" and e.call == "c1") == 0,
      })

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
  // is refused and nothing starts. The Run opened the generation before the refusal.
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
      .then(exRunOpensOnly({ kind: "run", call: "c1", calls: Set(), epoch: 1, driver: "d1" }))
      .expect(not(oStartedIn("c1")) and P::busyCall == "" and P::inbox == Set())
      .expect(Agrees and P::gen.get(1) == 1 and P::records.get("c1") == "none")

  // A refused Run opens nothing when the session already has an open generation: c2's Run, queued
  // before the cancel, finds c1's generation open and writes no row at all.
  run refusedRunWithOpenGenerationWritesNothingTest =
    init
      .then(acquire("d1"))
      .then(clientSend("u1"))
      .then(gwCommit("u1"))
      .then(startTurn("d1"))
      .then(replyWith("d1", Set("c1", "c2")))
      .then(sendRun("d1", "c1"))
      .then(exRun({ kind: "run", call: "c1", calls: Set(), epoch: 1, driver: "d1" }))
      .then(exStart)
      .then(sendRun("d1", "c2"))
      .then(gwCancel)
      .then(applyCancel("d1"))
      .then(exRun({ kind: "run", call: "c2", calls: Set(), epoch: 1, driver: "d1" }))
      .expect(not(oStartedIn("c2")) and P::records.get("c2") == "none" and P::lastReserve.get(1) == 2 and
        P::gen.get(1) == 1 and countIn(log, e => e.kind == "launch_reserved") == 2 and Agrees)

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
  // restarted executor, incarnation 2, which has no open generation: the Run opens one, and then
  // its fenced write is refused, because the log already holds c1's result, so the tool never
  // runs. Without that refusal the tool starts after its not_started result.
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
      .then(exRunOpensOnly({ kind: "run", call: "c1", calls: Set(), epoch: 2, driver: "d2" }))
      .expect(all {
        not(oStartedIn("c1")),
        P::busyCall == "",
        P::records.get("c1") == "none",
        startList.length() == 0,
        oNoSecondStart,
        oNotStartedOnlyWithoutStart,
        oOneResultPerCall,
        P::gen.get(2) == 1,
        log[log.length() - 1].kind == "launch_reserved" and log[log.length() - 1].call == "" and
          log[log.length() - 1].inc == 2 and log[log.length() - 1].epoch == 2,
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
      .expect(oCheckpointCoversCall and oCheckpointKeepsPairs and log[8].covers == 8)
      .expect(Agrees)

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

  run refusalRestoresInputsThenRetriesTest =
    init
      .then(acquire("d1"))
      .then(clientSend("u1"))
      .then(gwCommit("u1"))
      .then(stopRequest)
      .then(childrenComplete)
      .then(tryComplete("d1"))
      .expect(P::completing and P::waitingInputs == Set() and P::settlingInputs == Set("u1"))
      .then(completeRefused)
      .expect(not(P::completing) and P::waitingInputs == Set("u1") and P::settlingInputs == Set() and P::retryNeeded)
      .then(retryStops("d1"))
      .expect(P::completing and not(P::retryNeeded) and P::waitingInputs == Set() and P::settlingInputs == Set("u1"))
      .then(completeStop("d1", P::stopCount))
      .expect(not(P::stopPending) and P::settledInputs == Set("u1") and P::completedAfterRefusal)

  run refusalWithOutstandingChildTest =
    init
      .then(acquire("d1"))
      .then(clientSend("u1"))
      .then(gwCommit("u1"))
      .then(stopRequest)
      .then(childrenComplete)
      .then(tryComplete("d1"))
      .then(childrenBlock)
      .then(completeRefused)
      .then(retryStops("d1"))
      .expect(not(P::completing) and P::waitingInputs == Set("u1") and P::settlingInputs == Set())
      .then(childrenComplete)
      .then(tryComplete("d1"))
      .then(completeStop("d1", P::stopCount))
      .expect(not(P::stopPending) and P::settledInputs == Set("u1") and P::completedAfterRefusal)

  run preCutEndsAndPostCutContinuesTest =
    init
      .then(acquire("d1"))
      .then(clientSend("u1"))
      .then(gwCommit("u1"))
      .then(stopRequest)
      .then(clientSend("u2"))
      .then(gwCommit("u2"))
      .then(startTurn("d1"))
      .expect(P::turnOver and P::cancelledTurns.contains(1) and P::waitingInputs == Set("u2") and P::NoTurnFromInputAfterStop and Agrees)
      .then(childrenComplete)
      .then(tryComplete("d1"))
      .then(completeStop("d1", P::stopCount))
      .then(startTurn("d1"))
      .expect(P::continuedAfterStop and P::running == 2 and P::waitingInputs == Set() and Agrees)

  run stoppedTurnRefusesModelReplyTest =
    init
      .then(acquire("d1"))
      .then(clientSend("u1"))
      .then(gwCommit("u1"))
      .then(startTurn("d1"))
      .then(stopRequest)
      .then(replyWith("d1", Set()).fail())

  run stoppedTurnRefusesModelRequestTest =
    init
      .then(acquire("d1"))
      .then(clientSend("u1"))
      .then(gwCommit("u1"))
      .then(startTurn("d1"))
      .then(stopRequest)
      .then(sendModel("d1", "a1").fail())

  run stoppedAttemptRecordsAggregateChargeTest =
    init
      .then(acquire("d1"))
      .then(clientSend("u1"))
      .then(gwCommit("u1"))
      .then(startTurn("d1"))
      .then(sendModel("d1", "a1"))
      .then(stopRequest)
      .then(cancelForStop("d1"))
      .then(finishStoppedAttempt("d1", "a1", 2, true, true))
      .expect(P::modelCharges == Set({ attempt: "a1", usage: 2, metered: true, estimated: true }) and
        P::pendingAttempts == Set() and P::ChargesOnce and NoTurnFromInputAfterStop and Agrees)
      .then(childrenComplete)
      .then(tryComplete("d1"))
      .then(completeStop("d1", P::stopCount))
      .expect(not(P::stopPending) and P::ChargesOnce and Agrees)

  run zeroUsageHasNoStopChargeTest =
    init
      .then(acquire("d1"))
      .then(clientSend("u1"))
      .then(gwCommit("u1"))
      .then(startTurn("d1"))
      .then(sendModel("d1", "a1"))
      .then(stopRequest)
      .then(cancelForStop("d1"))
      .then(finishStoppedAttempt("d1", "a1", 0, false, false))
      .expect(P::modelCharges == Set() and P::pendingAttempts == Set() and P::ChargesOnce and Agrees)

  run duplicateStoppedChargeRefusedTest =
    init
      .then(acquire("d1"))
      .then(clientSend("u1"))
      .then(gwCommit("u1"))
      .then(startTurn("d1"))
      .then(sendModel("d1", "a1"))
      .then(stopRequest)
      .then(cancelForStop("d1"))
      .then(finishStoppedAttempt("d1", "a1", 2, true, false))
      .then(finishStoppedAttempt("d1", "a1", 2, true, false).fail())

  run unsentAttemptCannotBeChargedTest =
    init
      .then(acquire("d1"))
      .then(stopRequest)
      .then(finishStoppedAttempt("d1", "a1", 2, true, false).fail())

  run resultIsNotProcessEvidenceTest =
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
      .then(stopRequest)
      .then(cancelForStop("d1"))
      .then(childrenComplete)
      .expect(P::hasPhysical("c1") and not(P::exitEvidence))
      .then(tryComplete("d1").fail())

  run reaperLossThenFenceClosesCallTest =
    init
      .then(acquire("d1"))
      .then(clientSend("u1"))
      .then(gwCommit("u1"))
      .then(startTurn("d1"))
      .then(replyWith("d1", Set("c1")))
      .then(sendRun("d1", "c1"))
      .then(exRun({ kind: "run", call: "c1", calls: Set(), epoch: 1, driver: "d1" }))
      .then(exStart)
      .then(stopRequest)
      .then(cancelForStop("d1"))
      .then(reaperDies(1))
      .expect(P::hasPhysical("c1") and not(P::exitEvidence))
      .then(processesLost(1))
      .then(fenceExecutor("d1", 1))
      .expect(not(P::hasPhysical("c1")) and P::finished("c1") and P::statuses.get("c1").contains("may_have_run"))
      .then(childrenComplete)
      .then(tryComplete("d1"))
      .then(completeStop("d1", P::stopCount))
      .expect(P::stopCompletedAfterFence and P::fenceClosedOpenCall and P::startedThenCancelledByStop and P::NoLiveProcessAtStopComplete and Agrees)

  run cgroupCoversLostGenerationTest =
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
      .expect(P::hasPhysical("c1") and not(P::exitEvidence))
      .then(stopRequest)
      .then(cancelForStop("d1"))
      .then(reaperDies(1))
      .then(processesLost(1))
      .then(cgroupRetired(1, P::stopCount))
      .then(confirmDrained(1, P::stopCount))
      .then(cgroupKill(1, P::stopCount))
      .then(cgroupObserveEmpty(1, P::stopCount))
      .then(cgroupEnded(1, P::stopCount))
      .then(deliverCgroupReportOne(P::cgroupReceipt(1, P::stopCount)))
      .expect(not(P::hasPhysical("c1")) and P::exitEvidence and P::settledBasis.get(1) == "session_cgroup")
      .then(childrenComplete)
      .then(tryComplete("d1"))
      .then(completeStop("d1", P::stopCount))
      .expect(not(P::stopPending) and P::NoLiveProcessAtStopComplete and Agrees)

  run oldReportCannotCoverSecondCycleTest =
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
      .then(stopRequest)
      .then(cancelForStop("d1"))
      .then(confirmReaperDrained(1, 1))
      .then(endProcesses(1))
      .then(deliverDrainedReportOne({ inc: 1, generation: 1, request: 1, cutoff: P::cutoffOf(1, 1) }))
      .then(childrenComplete)
      .then(tryComplete("d1"))
      .then(completeStop("d1", P::stopCount))
      .then(clientSend("u2"))
      .then(gwCommit("u2"))
      .then(startTurn("d1"))
      .then(replyWith("d1", Set("c2")))
      .then(sendRun("d1", "c2"))
      .then(exRun({ kind: "run", call: "c2", calls: Set(), epoch: 1, driver: "d1" }))
      .then(exStart)
      .then(stopRequest)
      .then(cancelForStop("d1"))
      .then(deliverReportOne({ inc: 1, generation: 1, request: 1, cutoff: P::cutoffOf(1, 1) }))
      .expect(P::twoCyclesOnOneExecutor and P::hasPhysical("c2") and not(P::exitEvidence) and P::NoLiveProcessAtStopComplete and Agrees)

  run oldCgroupReceiptCannotCoverNewInstanceTest =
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
      .then(stopRequest)
      .then(cancelForStop("d1"))
      // The reaper runs outside the instance, so the group kill below cannot end it: this
      // generation's own report is what ends it.
      .then(endProcesses(1))
      .then(cgroupRetired(1, P::stopCount))
      .then(confirmDrained(1, P::stopCount))
      .then(cgroupKill(1, P::stopCount))
      .then(cgroupObserveEmpty(1, P::stopCount))
      .then(cgroupEnded(1, P::stopCount))
      .then(deliverCgroupReportOne(P::cgroupReceipt(1, P::stopCount)))
      .then(childrenComplete)
      .then(tryComplete("d1"))
      .then(completeStop("d1", P::stopCount))
      .then(reserveLaunch(""))
      .then(claimLaunch({ call: "", inc: 1, generation: 2, instance: 2 }))
      .then(handoffLaunch({ call: "", inc: 1, generation: 2, instance: 2 }))
      .then(clientSend("u2"))
      .then(gwCommit("u2"))
      .then(startTurn("d1"))
      .then(replyWith("d1", Set("c2")))
      .then(sendRun("d1", "c2"))
      .then(exRun({ kind: "run", call: "c2", calls: Set(), epoch: 1, driver: "d1" }))
      .then(exStart)
      .then(stopRequest)
      .then(cancelForStop("d1"))
      // The receipt the first stop issued, at the log head retirement then stood on. The second
      // stop's instance is 2, so this one covers nothing.
      .then(deliverCgroupReportOne({ inc: 1, instance: 1, request: 1, cutoff: 12 }))
      .expect(P::instance.get(1) == 2 and P::hasPhysical("c2") and not(P::exitEvidence) and P::NoLiveProcessAtStopComplete and Agrees)

  run replacementReaperCannotCoverLostGenerationTest =
    init
      .then(acquire("d1"))
      .then(clientSend("u1"))
      .then(gwCommit("u1"))
      .then(startTurn("d1"))
      .then(replyWith("d1", Set("c1")))
      .then(sendRun("d1", "c1"))
      .then(exRun({ kind: "run", call: "c1", calls: Set(), epoch: 1, driver: "d1" }))
      .then(exStart)
      .then(reaperDies(1))
      .then(processesLost(1))
      .then(settleUnreachable("d1", "c1", "registration_expired"))
      .then(replyWith("d1", Set("c2")))
      .then(sendRun("d1", "c2"))
      .then(exRun({ kind: "run", call: "c2", calls: Set(), epoch: 1, driver: "d1" }))
      .then(exStart)
      .then(procExit("c2"))
      .then(exCollect("c2"))
      .then(stopRequest)
      .then(cancelForStop("d1"))
      .then(endProcesses(1))
      .then(deliverReportOne({ inc: 1, generation: 2, request: 1, cutoff: P::cutoffOf(1, 2) }))
      .expect(P::hasPhysical("c1") and not(P::exitEvidence) and P::NoLiveProcessAtStopComplete and Agrees)
      .then(cgroupRetired(1, P::stopCount))
      .then(confirmDrained(1, P::stopCount))
      .then(cgroupKill(1, P::stopCount))
      .then(cgroupObserveEmpty(1, P::stopCount))
      .then(cgroupEnded(1, P::stopCount))
      .then(deliverCgroupReportOne(P::cgroupReceipt(1, P::stopCount)))
      .expect(P::physicalLive == Set() and P::exitEvidence)

  run gatedProcessesRemainDistinctAcrossIncarnationsTest =
    init
      .then(acquire("d1"))
      .then(clientSend("u1"))
      .then(gwCommit("u1"))
      .then(startTurn("d1"))
      .then(replyWith("d1", Set("c1", "c2")))
      .then(sendRun("d1", "c1"))
      .then(exRunCrash({ kind: "run", call: "c1", calls: Set(), epoch: 1, driver: "d1" }, Set()))
      .then(machineLost)
      .then(pause("d1"))
      .then(acquire("d2"))
      .then(sendRun("d2", "c2"))
      .then(exRun({ kind: "run", call: "c2", calls: Set(), epoch: 2, driver: "d2" }))
      .expect(P::physicalLive == Set({ call: "", inc: 1, generation: 1, instance: 1 },
        { call: "", inc: 3, generation: 1, instance: 1 }, { call: "c1", inc: 1, generation: 1, instance: 1 },
        { call: "c2", inc: 3, generation: 1, instance: 1 }) and Agrees)

  run toolStartRecordsReaperTest =
    init
      .then(acquire("d1"))
      .then(clientSend("u1"))
      .then(gwCommit("u1"))
      .then(startTurn("d1"))
      .then(replyWith("d1", Set("c1")))
      .then(sendRun("d1", "c1"))
      .then(exRun({ kind: "run", call: "c1", calls: Set(), epoch: 1, driver: "d1" }))
      .expect(P::gen.get(1) == 1 and P::lastStart.get(1) == 1 and P::hasPhysical("c1") and
        P::claimedLaunch == Set(callRight, { ...callRight, call: "" }) and P::NoUnticketedFork)

  // The executor crashes after the fork and before the start record commits. The child stays
  // alive and unaccounted: only the kill, not the record loss, ends it.
  run preStartCrashKeepsChildTest =
    init
      .then(acquire("d1"))
      .then(clientSend("u1"))
      .then(gwCommit("u1"))
      .then(startTurn("d1"))
      .then(replyWith("d1", Set("c1")))
      .then(sendRun("d1", "c1"))
      .then(exRunCrash({ kind: "run", call: "c1", calls: Set(), epoch: 1, driver: "d1" }, Set("c1")))
      .expect(P::records.get("c1") == "none" and P::hasPhysical("c1") and
        P::claimedLaunch == Set(callRight, { ...callRight, call: "" }) and P::NoUnticketedFork)
      .then(stopRequest)
      .then(cancelForStop("d1"))
      .then(cgroupRetired(1, P::stopCount))
      .then(confirmDrained(1, P::stopCount))
      .then(cgroupKill(1, P::stopCount))
      .then(cgroupObserveEmpty(1, P::stopCount))
      .then(cgroupEnded(1, P::stopCount))
      .then(deliverCgroupReportOne(P::cgroupReceipt(1, P::stopCount)))
      // The kill ends the call's process in the instance and leaves the reaper, which the
      // executor starts outside it, so only the fence below ends this incarnation's own reaper.
      .expect(P::physicalLive == Set({ ...callRight, call: "" }) and P::callAttemptOpen("c1") and
        not(P::exitEvidence))
      .then(fenceExecutor("d1", 1))
      .expect(P::physicalLive == Set() and P::exitEvidence and P::Holds)

  // The same crash, read from the driver: a lost record settles nothing while that child lives.
  run preStartCrashBlocksCompletionTest =
    init
      .then(acquire("d1"))
      .then(clientSend("u1"))
      .then(gwCommit("u1"))
      .then(startTurn("d1"))
      .then(replyWith("d1", Set("c1")))
      .then(sendRun("d1", "c1"))
      .then(exRunCrash({ kind: "run", call: "c1", calls: Set(), epoch: 1, driver: "d1" }, Set("c1")))
      .then(stopRequest)
      .then(cancelForStop("d1"))
      .then(childrenComplete)
      .expect(P::hasPhysical("c1") and not(P::exitEvidence))
      .then(tryComplete("d1").fail())

  // A reservation the launcher never consumed is revoked by retirement, and the drain opens
  // without it.
  run sealedReservationDrainsTest =
    init
      .then(acquire("d1"))
      .then(clientSend("u1"))
      .then(gwCommit("u1"))
      .then(startTurn("d1"))
      .then(replyWith("d1", Set("c1")))
      .then(sendRun("d1", "c1"))
      .then(bookReaper(1, 1))
      .then(reserveLaunch("c1"))
      .expect(P::lastReserve.get(1) == 2 and P::lastStart.get(1) == 0 and
        P::reservedLaunch == Set(callRight, { ...callRight, call: "" }) and
        P::claimedLaunch == Set({ ...callRight, call: "" }))
      .then(stopRequest)
      .then(cancelForStop("d1"))
      .then(cgroupRetired(1, P::stopCount))
      .then(confirmDrained(1, P::stopCount))
      // The public cutoff is the last tool_started, which is none here; the reservation coverage
      // stays private to the drain.
      .expect(P::drainIssued == Set(P::cgroupReceipt(1, P::stopCount)) and
        P::drainCovers.get(1) == 2 and P::NoLaunchAfterSeal and P::NoUnchallengedDrain and P::Holds)

  // No launcher takes a fork right after the seal.
  run lateForkRefusedAfterSealTest =
    init
      .then(acquire("d1"))
      .then(clientSend("u1"))
      .then(gwCommit("u1"))
      .then(startTurn("d1"))
      .then(replyWith("d1", Set("c1")))
      .then(sendRun("d1", "c1"))
      .then(bookReaper(1, 1))
      .then(reserveLaunch("c1"))
      .then(stopRequest)
      .then(cancelForStop("d1"))
      .then(cgroupRetired(1, P::stopCount))
      .expect(P::sealedAdmission(1) and P::claimedLaunch == Set({ ...callRight, call: "" }))
      .then(claimLaunch({ call: "c1", inc: 1, generation: 1, instance: 1 }).fail())

  // The same admission reserved twice returns the receipt the log already holds: no second
  // watermark, and no second fork right.
  run duplicateReservationGivesNoNewRightTest =
    init
      .then(acquire("d1"))
      .then(clientSend("u1"))
      .then(gwCommit("u1"))
      .then(startTurn("d1"))
      .then(replyWith("d1", Set("c1")))
      .then(sendRun("d1", "c1"))
      .then(bookReaper(1, 1))
      .then(reserveLaunch("c1"))
      .then(dupReserveLaunch({ call: "c1", inc: 1, generation: 1, instance: 1 }))
      .expect(P::lastReserve.get(1) == 2 and P::lastStart.get(1) == 0 and
        P::claimedLaunch == Set({ ...callRight, call: "" }) and
        P::dupLaunch == Set({ call: "c1", inc: 1, generation: 1, instance: 1 }) and P::Holds)
      .then(claimLaunch({ call: "c1", inc: 1, generation: 1, instance: 1 }))
      .expect(P::claimedLaunch == Set(callRight, { ...callRight, call: "" }) and P::NoLaunchAfterSeal)
      .then(claimLaunch({ call: "c1", inc: 1, generation: 1, instance: 1 }).fail())

  // A reaper's outside right still belongs to a launcher that could fork through the drain.
  run openRightBlocksDrainTest =
    init
      .then(acquire("d1"))
      .then(reserveLaunch(""))
      .then(claimLaunch({ call: "", inc: 1, generation: 1, instance: 1 }))
      .then(stopRequest)
      .then(cgroupRetired(1, P::stopCount))
      .expect(P::openRights(1, 1) == Set({ call: "", inc: 1, generation: 1, instance: 1 }))
      .then(confirmDrained(1, P::stopCount).fail())

  // The kill and the observation cannot run before their challenge.
  run emptyWithoutChallengeRefusedTest =
    init
      .then(acquire("d1"))
      .then(clientSend("u1"))
      .then(gwCommit("u1"))
      .then(startTurn("d1"))
      .then(replyWith("d1", Set("c1")))
      .then(sendRun("d1", "c1"))
      .then(bookReaper(1, 1))
      .then(reserveLaunch("c1"))
      .then(claimLaunch({ call: "c1", inc: 1, generation: 1, instance: 1 }))
      .then(stopRequest)
      .then(cancelForStop("d1"))
      .then(cgroupRetired(1, P::stopCount))
      .then(cgroupKill(1, P::stopCount).fail())

  // Once the right is closed by a proven abort, the challenge issues and the observation it
  // covers is the one the log accepts.
  run abortedRightOpensDrainTest =
    init
      .then(acquire("d1"))
      .then(clientSend("u1"))
      .then(gwCommit("u1"))
      .then(startTurn("d1"))
      .then(replyWith("d1", Set("c1")))
      .then(sendRun("d1", "c1"))
      .then(bookReaper(1, 1))
      .then(reserveLaunch("c1"))
      .then(claimLaunch({ call: "c1", inc: 1, generation: 1, instance: 1 }))
      .then(stopRequest)
      .then(cancelForStop("d1"))
      .then(cgroupRetired(1, P::stopCount))
      .then(abortLaunch({ call: "c1", inc: 1, generation: 1, instance: 1 }))
      .then(confirmDrained(1, P::stopCount))
      .then(cgroupKill(1, P::stopCount))
      .then(cgroupObserveEmpty(1, P::stopCount))
      .expect(P::cgroupEmpty == Set(P::cgroupReceipt(1, P::stopCount)) and
        P::EmptyAfterChallenge and P::NoUnchallengedDrain and P::Holds)

  // A second stop over the same instance gets no evidence from the first stop's challenge.
  run overlappingStopsRefuseOldChallengeTest =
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
      .then(stopRequest)
      .then(cancelForStop("d1"))
      .then(endProcesses(1))
      .then(cgroupRetired(1, P::stopCount))
      .then(confirmDrained(1, P::stopCount))
      .then(cgroupKill(1, P::stopCount))
      .then(cgroupObserveEmpty(1, P::stopCount))
      .then(cgroupEnded(1, P::stopCount))
      .then(deliverCgroupReportOne(P::cgroupReceipt(1, P::stopCount)))
      .then(childrenComplete)
      .then(tryComplete("d1"))
      .then(completeStop("d1", P::stopCount))
      .then(stopRequest)
      .expect(P::stopCount == 2 and
        P::drainIssued == Set(P::cgroupReceipt(1, 1)) and P::Holds)
      // Request 2 has not retired the instance, so request 1's retirement gives it no challenge.
      .then(confirmDrained(1, 2).fail())

  // The older loss discharges last. A report for the newer generation is accepted and clears
  // nothing, because the lost first generation is still owed; the group evidence that covers it
  // completes the discharge, and the basis carries that group coverage.
  run olderLossDischargesLastTest =
    init
      .then(acquire("d1"))
      .then(clientSend("u1"))
      .then(gwCommit("u1"))
      .then(startTurn("d1"))
      .then(replyWith("d1", Set("c1")))
      .then(sendRun("d1", "c1"))
      .then(exRun({ kind: "run", call: "c1", calls: Set(), epoch: 1, driver: "d1" }))
      .then(exStart)
      .then(reaperDies(1))
      .then(processesLost(1))
      .then(settleUnreachable("d1", "c1", "registration_expired"))
      .then(replyWith("d1", Set("c2")))
      .then(sendRun("d1", "c2"))
      .then(exRun({ kind: "run", call: "c2", calls: Set(), epoch: 1, driver: "d1" }))
      .then(exStart)
      .then(procExit("c2"))
      .then(exCollect("c2"))
      .then(compact("d1"))
      .then(stopRequest)
      .then(cancelForStop("d1"))
      .then(endProcesses(1))
      .then(deliverReportOne({ inc: 1, generation: 2, request: 1, cutoff: P::cutoffOf(1, 2) }))
      .expect(P::reportsDelivered != Set() and not(P::exitEvidence) and P::settledThrough.get(1) == 0)
      .then(childrenComplete)
      .then(tryComplete("d1").fail())

  // The same run carried to its end: the group evidence that covers the lost first generation is
  // the final discharge, it carries the aggregate in that transition, and the scope keeps the
  // group coverage although the newer generation needed only a reaper report.
  run olderLossThenGroupEvidenceTest =
    init
      .then(acquire("d1"))
      .then(clientSend("u1"))
      .then(gwCommit("u1"))
      .then(startTurn("d1"))
      .then(replyWith("d1", Set("c1")))
      .then(sendRun("d1", "c1"))
      .then(exRun({ kind: "run", call: "c1", calls: Set(), epoch: 1, driver: "d1" }))
      .then(exStart)
      .then(reaperDies(1))
      .then(processesLost(1))
      .then(settleUnreachable("d1", "c1", "registration_expired"))
      .then(replyWith("d1", Set("c2")))
      .then(sendRun("d1", "c2"))
      .then(exRun({ kind: "run", call: "c2", calls: Set(), epoch: 1, driver: "d1" }))
      .then(exStart)
      .then(procExit("c2"))
      .then(exCollect("c2"))
      .then(stopRequest)
      .then(cancelForStop("d1"))
      .then(endProcesses(1))
      .then(deliverReportOne({ inc: 1, generation: 2, request: 1, cutoff: P::cutoffOf(1, 2) }))
      .expect(not(P::exitEvidence) and P::settledThrough.get(1) == 0)
      .then(cgroupRetired(1, P::stopCount))
      .then(confirmDrained(1, P::stopCount))
      .then(cgroupKill(1, P::stopCount))
      .then(cgroupObserveEmpty(1, P::stopCount))
      .then(cgroupEnded(1, P::stopCount))
      .then(deliverCgroupReportOne(P::cgroupReceipt(1, P::stopCount)))
      .expect(P::exitEvidence and P::settledThrough.get(1) == 4 and
        P::settledBasis.get(1) == "session_cgroup" and P::Holds)
      .then(childrenComplete)
      .then(tryComplete("d1"))
      .then(completeStop("d1", P::stopCount))
      .expect(not(P::stopPending) and P::NoLiveProcessAtStopComplete and Agrees)

  // A child that was forked and whose gate then closed never execed, and still owes evidence that
  // it exited. The call's own result settles nothing about the process.
  run gatedChildStillOwesExitTest =
    init
      .then(acquire("d1"))
      .then(clientSend("u1"))
      .then(gwCommit("u1"))
      .then(startTurn("d1"))
      .then(replyWith("d1", Set("c1")))
      .then(sendRun("d1", "c1"))
      .then(exRun({ kind: "run", call: "c1", calls: Set(), epoch: 1, driver: "d1" }))
      .expect(P::hasPhysical("c1"))
      .then(exCrashWith(false, Set()))
      .expect(P::hasPhysical("c1") and P::records.get("c1") == "starting")
      .then(toolwrapGateClosed("c1"))
      .expect(not(P::hasPhysical("c1")) and P::records.get("c1") == "not_started" and
        P::pendingDeath == Set({ inc: 1, instance: 1 }))
      .then(stopRequest)
      .then(cancelForStop("d1"))
      .then(childrenComplete)
      .expect(not(P::exitEvidence) and P::settledThrough.get(1) == 0)
      .then(tryComplete("d1").fail())

  // A reaper launch opens the next generation and is refused while the one before it still owes
  // evidence: ErrStaleGeneration. The generation the call ran in has neither a report nor a loss.
  run staleGenerationRefusedTest =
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
      .expect(P::gen.get(1) == 1 and P::usedGenerations.size() == 1 and
        P::reportsDelivered == Set() and P::lost == Set())
      .then(reserveLaunch("").fail())

  // The whole sequence. Generation 1 runs its call, the advance is refused while it owes
  // evidence, the stop takes its cut, the reaper's report and the aggregate discharge it, the
  // stop completes, and only then does generation 2 open.
  run coveredGenerationAdvancesTest =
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
      .then(stopRequest)
      .then(cancelForStop("d1"))
      .then(confirmReaperDrained(1, 1))
      .then(endProcesses(1))
      .then(deliverDrainedReportOne({ inc: 1, generation: 1, request: 1, cutoff: P::cutoffOf(1, 1) }))
      .expect(P::reportsDelivered != Set() and P::exitEvidence and P::settledThrough.get(1) == 2)
      .then(childrenComplete)
      .then(tryComplete("d1"))
      .then(completeStop("d1", P::stopCount))
      .expect(not(P::stopPending) and P::gen.get(1) == 1 and not(P::reaperAlive.get(1)))
      .then(reserveLaunch(""))
      .expect(P::reservedLaunch.contains({ call: "", inc: 1, generation: 2, instance: 1 }))
      .then(claimLaunch({ call: "", inc: 1, generation: 2, instance: 1 }))
      .then(handoffLaunch({ call: "", inc: 1, generation: 2, instance: 1 }))
      .expect(P::gen.get(1) == 2 and P::reaperAlive.get(1))
      .then(clientSend("u2"))
      .then(gwCommit("u2"))
      .then(startTurn("d1"))
      .then(replyWith("d1", Set("c2")))
      .then(sendRun("d1", "c2"))
      .then(exRun({ kind: "run", call: "c2", calls: Set(), epoch: 1, driver: "d1" }))
      .expect(P::physicalLive.exists(p => p.call == "c2" and p.inc == 1 and p.generation == 2) and P::Holds)

  // The same sequence, stopped at its cut: the report is in and the advance is still refused,
  // because no admission is accepted while the stop is pending.
  run reserveRefusedDuringStopTest =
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
      .then(stopRequest)
      .then(cancelForStop("d1"))
      .then(endProcesses(1))
      .then(deliverReportOne({ inc: 1, generation: 1, request: 1, cutoff: P::cutoffOf(1, 1) }))
      .expect(P::stopPending and P::reportsDelivered != Set())
      .then(reserveLaunch("").fail())

  // A cutoff is a log sequence, not a count of starts. Rows from the input, the turn, the reply,
  // the plans, a result and a checkpoint sit between the generation's two starts, so the number
  // the reaper reports (11) is the position of the last `tool_started` in the log, while the
  // aggregate's own watermark has counted 2 starts. A report carrying the count is a report the
  // log never issued.
  run cutoffIsALogSequenceTest =
    init
      .then(acquire("d1"))
      .then(clientSend("u1"))
      .then(gwCommit("u1"))
      .then(startTurn("d1"))
      .then(replyWith("d1", Set("c1", "c2")))
      .then(sendRun("d1", "c1"))
      .then(exRun({ kind: "run", call: "c1", calls: Set(), epoch: 1, driver: "d1" }))
      .expect(P::cutoffOf(1, 1) == 8 and P::rowSeq == 8)
      .then(exStart)
      .then(procExit("c1"))
      .then(exCollect("c1"))
      .then(compact("d1"))
      .then(sendRun("d1", "c2"))
      .then(exRun({ kind: "run", call: "c2", calls: Set(), epoch: 1, driver: "d1" }))
      .then(exStart)
      .expect(P::cutoffOf(1, 1) == 12 and P::lastStart.get(1) == 2 and P::rowSeq == log.length())
      .then(stopRequest)
      .then(cancelForStop("d1"))
      .then(endProcesses(1))
      .expect(P::reportsSent == Set({ inc: 1, generation: 1, request: 1, cutoff: 12 }))
      // The start count is not a cutoff, and neither is a number above every row the log holds.
      // The log issued no such challenge, so neither is a report anyone can deliver.
      .expect(not(P::reportsSent.contains({ inc: 1, generation: 1, request: 1, cutoff: 2 })) and
        not(P::reportsSent.contains({ inc: 1, generation: 1, request: 1, cutoff: 16 })))
      .then(deliverReportOne({ inc: 1, generation: 1, request: 1, cutoff: 12 }))
      .expect(P::reportsDelivered == Set({ inc: 1, generation: 1, request: 1, cutoff: 12 }) and Agrees)

  // Each generation keeps its own last start. Generation 2 starts `c2` at sequence 21 long after
  // generation 1 started `c1` at 7, and generation 1's number does not move with it: the record
  // is keyed by the generation's identity, not by where a call sits now.
  run eachGenerationKeepsItsOwnStartTest =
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
      .then(stopRequest)
      .then(cancelForStop("d1"))
      .then(confirmReaperDrained(1, 1))
      .then(endProcesses(1))
      .then(deliverDrainedReportOne({ inc: 1, generation: 1, request: 1, cutoff: 7 }))
      .then(childrenComplete)
      .then(tryComplete("d1"))
      .then(completeStop("d1", P::stopCount))
      .then(reserveLaunch(""))
      .then(claimLaunch({ call: "", inc: 1, generation: 2, instance: 1 }))
      .then(handoffLaunch({ call: "", inc: 1, generation: 2, instance: 1 }))
      .expect(P::gen.get(1) == 2 and P::cutoffOf(1, 2) == 0 and P::cutoffOf(1, 1) == 7)
      .then(clientSend("u2"))
      .then(gwCommit("u2"))
      .then(startTurn("d1"))
      .then(replyWith("d1", Set("c2")))
      .then(sendRun("d1", "c2"))
      .then(exRun({ kind: "run", call: "c2", calls: Set(), epoch: 1, driver: "d1" }))
      .expect(P::cutoffOf(1, 2) == 21 and P::cutoffOf(1, 1) == 7 and
        P::callGeneration.get("c2") == 2 and Agrees)

  // A generation that started nothing answers 0, and that answer is recorded rather than dropped.
  // Generation 2 is a reaper launch with no call of its own; its report carries 0 while
  // generation 1 ended at 6, and a report of generation 1's number is one the log never issued.
  run generationWithoutAStartReportsZeroTest =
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
      .then(stopRequest)
      .then(cancelForStop("d1"))
      .then(confirmReaperDrained(1, 1))
      .then(endProcesses(1))
      .then(deliverDrainedReportOne({ inc: 1, generation: 1, request: 1, cutoff: 7 }))
      .then(childrenComplete)
      .then(tryComplete("d1"))
      .then(completeStop("d1", P::stopCount))
      .then(reserveLaunch(""))
      .then(claimLaunch({ call: "", inc: 1, generation: 2, instance: 1 }))
      .then(handoffLaunch({ call: "", inc: 1, generation: 2, instance: 1 }))
      .then(stopRequest)
      .then(endProcesses(1))
      .expect(P::reportsSent.contains({ inc: 1, generation: 2, request: 2, cutoff: 0 }))
      // Generation 1's number answers nothing for generation 2: the log never issued it here.
      .expect(not(P::reportsSent.contains({ inc: 1, generation: 2, request: 2, cutoff: 7 })))
      .then(deliverReportOne({ inc: 1, generation: 2, request: 2, cutoff: 0 }))
      .expect(P::reportsDelivered.contains({ inc: 1, generation: 2, request: 2, cutoff: 0 }) and Agrees)

  // A crash restart registers a new incarnation over the same record directory. Incarnation 1
  // keeps its generation, its reaper, its live child and the record of `c1`; the next Run is
  // admitted under incarnation 2, generation 1, and its reservation row says so. A credential
  // from the old incarnation no longer returns a receipt.
  run restartOpensNewIncarnationTest =
    init
      .then(acquire("d1"))
      .then(clientSend("u1"))
      .then(gwCommit("u1"))
      .then(startTurn("d1"))
      .then(replyWith("d1", Set("c1", "c2")))
      .then(sendRun("d1", "c1"))
      .then(exRun({ kind: "run", call: "c1", calls: Set(), epoch: 1, driver: "d1" }))
      .then(exCrashWith(false, Set()))
      .expect(P::currentInc == 2 and P::reaperAlive.get(1) and P::gen.get(1) == 1 and
        P::usedGenerations == Set({ inc: 1, generation: 1, instance: 1 }) and
        P::physicalLive == Set(callRight, { ...callRight, call: "" }) and
        P::records.get("c1") == "starting")
      .then(sendRun("d1", "c2"))
      .then(exRun({ kind: "run", call: "c2", calls: Set(), epoch: 1, driver: "d1" }))
      .expect(P::physicalLive.contains({ call: "c2", inc: 2, generation: 1, instance: 1 }) and
        P::physicalLive.contains({ call: "c1", inc: 1, generation: 1, instance: 1 }) and
        log[log.length() - 2].kind == "launch_reserved" and log[log.length() - 2].inc == 2 and
        P::Holds and Agrees)
      .expect(P::currentInc == 2 and P::lastReserve.get(1) == 2 and P::lastReserve.get(2) == 2 and
        P::gen.get(1) == 1 and P::gen.get(2) == 1 and log[log.length() - 1].kind == "tool_started" and
        P::Holds and Agrees)
      .then(dupReserveLaunch(callRight).fail())

  // Two Stop requests on one generation. Stop 1's challenge is answered and its stop completes.
  // Stop 2 is a new request, but the generation's reaper is gone and nothing started since, so no
  // second reaper answer exists to issue and none is invented: Stop 2 completes on the evidence
  // the incarnation already settled, and the one report keeps its own request.
  run twoStopsOneGenerationTest =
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
      .then(stopRequest)
      .then(cancelForStop("d1"))
      // The release handed c1's right off to its child, so only the drain's answer settles it.
      .then(confirmReaperDrained(1, 1))
      .then(endProcesses(1))
      // The one point a second report under the same identity could appear: checked on its own so
      // a failure here names the identity check and nothing else.
      .expect(P::ReportIdentityUnique)
      .then(deliverDrainedReportOne({ inc: 1, generation: 1, request: 1, cutoff: 7 }))
      .then(childrenComplete)
      .then(tryComplete("d1"))
      .then(completeStop("d1", P::stopCount))
      .then(stopRequest)
      // `endProcesses` needs a live reaper, and the generation's reaper is gone: Stop 2 can issue
      // no second reaper answer. A `.fail()` step leaves the state unset, so the refusal is stated
      // by the guard it rests on rather than as a step the run then continues past.
      .expect(P::stopCount == 2 and P::gen.get(1) == 1 and not(P::reaperAlive.get(1)))
      .then(childrenComplete)
      .then(tryComplete("d1"))
      .then(completeStop("d1", P::stopCount))
      .expect(not(P::stopPending) and P::reportsSent == Set({ inc: 1, generation: 1, request: 1, cutoff: 7 }) and
        P::ReportIdentityUnique and P::Holds and Agrees)

  // Two Stops pending at once (`stoptree.go`, `requestStop` appends to `stop_pending`). Each
  // request has its own challenge, so the one generation's reaper answers both, each under its
  // own identity and with the one cutoff. The later request's answer arrives first and settles
  // the incarnation; the earlier one's is accepted after it and settles nothing again. The later
  // Stop completes first and the earlier one after it, on the same evidence: one launch, one
  // settlement.
  run overlappingStopsLaterAnswerFirstTest =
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
      .then(stopRequest)
      .then(cancelForStop("d1"))
      // u2 arrives after the cancelled turn took the waiting inputs, so only a later request can
      // make it a stop input.
      .then(clientSend("u2"))
      .then(gwCommit("u2"))
      .then(stopRequest)
      // The second request keeps the first one's cut and takes the input that waited since.
      .expect(P::pendingStops == Set(1, 2) and P::stopInputs == Set("u2") and Agrees)
      // The release handed c1's right off to its child: each request challenges the reaper.
      .then(confirmReaperDrained(1, 1))
      .then(confirmReaperDrained(1, 2))
      .then(endProcesses(1))
      .expect(P::reportsSent == Set({ inc: 1, generation: 1, request: 1, cutoff: 7 },
          { inc: 1, generation: 1, request: 2, cutoff: 7 }) and P::ReportIdentityUnique)
      .then(deliverDrainedReportOne({ inc: 1, generation: 1, request: 2, cutoff: 7 }))
      .expect(P::exitEvidence and P::settledThrough.get(1) == 2)
      .then(deliverDrainedReportOne({ inc: 1, generation: 1, request: 1, cutoff: 7 }))
      .expect(P::settledThrough.get(1) == 2 and countIn(log, e => e.kind == "processes_ended") == 2)
      .then(childrenComplete)
      .then(tryComplete("d1"))
      .then(completeStop("d1", 2))
      .expect(P::pendingStops == Set(1) and P::settledInputs.contains("u2") and Agrees)
      .then(tryComplete("d1"))
      .then(completeStop("d1", 1))
      .expect(not(P::stopPending) and P::lastReserve.get(1) == 2 and
        countIn(log, e => e.kind == "launch_reserved") == 2 and P::ReportIdentityUnique and P::Holds and Agrees)

  // The other order. The earlier request's answer settles the incarnation, and both Stops
  // complete on it, the earlier first. The later request's answer keeps its own identity while it
  // waits: a replay under that identity with another cutoff is refused and leaves it outstanding,
  // and the answer itself is then accepted and settles nothing again.
  run overlappingStopsEarlierAnswerFirstTest =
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
      .then(stopRequest)
      .then(stopRequest)
      .then(cancelForStop("d1"))
      // The release handed c1's right off to its child, so the earlier request challenges the
      // reaper and its answer settles the incarnation. The later request's answer stays the
      // unchallenged observation below.
      .then(confirmReaperDrained(1, 1))
      .then(endProcesses(1))
      .then(deliverDrainedReportOne({ inc: 1, generation: 1, request: 1, cutoff: 7 }))
      .expect(P::exitEvidence and P::settledThrough.get(1) == 2)
      .then(childrenComplete)
      .then(tryComplete("d1"))
      .then(completeStop("d1", 1))
      .expect(P::pendingStops == Set(2) and Agrees)
      .then(tryComplete("d1"))
      .then(completeStop("d1", 2))
      .expect(not(P::stopPending) and
        P::reportsSent.contains({ inc: 1, generation: 1, request: 2, cutoff: 7 }) and
        not(P::reportsDelivered.contains({ inc: 1, generation: 1, request: 2, cutoff: 7 })) and
        // An observation with the wrong cutoff cannot answer the generation's start at 7.
        not(P::reportAccepted({ inc: 1, generation: 1, request: 2, cutoff: 6 })) and
        P::reportAccepted({ inc: 1, generation: 1, request: 2, cutoff: 7 }))
      .then(deliverReportOne({ inc: 1, generation: 1, request: 2, cutoff: 7 }))
      .expect(P::settledThrough.get(1) == 2 and countIn(log, e => e.kind == "processes_ended") == 2 and
        P::lastReserve.get(1) == 2 and countIn(log, e => e.kind == "launch_reserved") == 2 and
        P::ReportIdentityUnique and P::Holds and Agrees)

  // Each pending request retires the instance under its own head, so the two group challenges
  // carry their own cutoffs. Request 2's challenge is answered first; a replay of that answer
  // with request 1's cut is refused and leaves it outstanding. Request 1's answer after it is
  // accepted and settles nothing again.
  run overlappingStopsGroupChallengesTest =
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
      .then(stopRequest)
      .then(cancelForStop("d1"))
      .then(endProcesses(1))
      .then(cgroupRetired(1, 1))
      .then(stopRequest)
      .then(cgroupRetired(1, 2))
      .expect(P::pendingStops == Set(1, 2) and
        P::cgroupReceipt(1, 1).cutoff < P::cgroupReceipt(1, 2).cutoff and Agrees)
      .then(confirmDrained(1, 2))
      .then(confirmDrained(1, 1))
      .expect(P::drainIssued == Set(P::cgroupReceipt(1, 1), P::cgroupReceipt(1, 2)))
      .then(cgroupKill(1, 2))
      .then(cgroupObserveEmpty(1, 2))
      .then(cgroupEnded(1, 2))
      .expect(not(P::cgroupReportAccepted({ ...P::cgroupReceipt(1, 2), cutoff: P::cgroupReceipt(1, 1).cutoff })) and
        P::cgroupReportAccepted(P::cgroupReceipt(1, 2)))
      .then(deliverCgroupReportOne(P::cgroupReceipt(1, 2)))
      .expect(P::exitEvidence and P::settledThrough.get(1) == 2 and P::settledBasis.get(1) == "generations")
      .then(cgroupKill(1, 1))
      .then(cgroupObserveEmpty(1, 1))
      .then(cgroupEnded(1, 1))
      .then(deliverCgroupReportOne(P::cgroupReceipt(1, 1)))
      .expect(P::settledThrough.get(1) == 2 and countIn(log, e => e.kind == "processes_ended") == 2)
      .then(childrenComplete)
      .then(tryComplete("d1"))
      .then(completeStop("d1", 1))
      .then(tryComplete("d1"))
      .then(completeStop("d1", 2))
      .expect(not(P::stopPending) and P::lastReserve.get(1) == 2 and
        countIn(log, e => e.kind == "launch_reserved") == 2 and P::Holds and Agrees)

  // A crash during a Run admits in the step itself, so a pending Stop refuses it (P1006) even
  // where the generation rule would admit: here generation 1's reaper is alive. The refusal is
  // the last step, because a `.fail()` step leaves the state unset.
  run runCrashDuringStopAdmitsNothingTest =
    init
      .then(acquire("d1"))
      .then(clientSend("u1"))
      .then(gwCommit("u1"))
      .then(startTurn("d1"))
      .then(replyWith("d1", Set("c1", "c2")))
      .then(sendRun("d1", "c1"))
      .then(exRun({ kind: "run", call: "c1", calls: Set(), epoch: 1, driver: "d1" }))
      .then(exStart)
      .then(sendRun("d1", "c2"))
      .then(stopRequest)
      .expect(P::canSpawn(1) and P::reaperAlive.get(1) and P::records.get("c2") == "none" and
        P::inbox.contains({ kind: "run", call: "c2", calls: Set(), epoch: 1, driver: "d1" }) and P::Holds)
      .then(exRunCrash({ kind: "run", call: "c2", calls: Set(), epoch: 1, driver: "d1" }, Set()).fail())

  // Work admitted before the Stop keeps its identity. A right consumed before the Stop stays
  // open through it, and the replayed reservation of that attempt during the Stop returns its
  // receipt: no row, no watermark, no second right.
  run consumedRightSurvivesStopTest =
    init
      .then(acquire("d1"))
      .then(clientSend("u1"))
      .then(gwCommit("u1"))
      .then(startTurn("d1"))
      .then(replyWith("d1", Set("c1", "c2")))
      .then(sendRun("d1", "c1"))
      .then(exRun({ kind: "run", call: "c1", calls: Set(), epoch: 1, driver: "d1" }))
      .then(exStart)
      .then(reserveLaunch("c2"))
      .then(claimLaunch({ call: "c2", inc: 1, generation: 1, instance: 1 }))
      .then(stopRequest)
      .expect(P::openRightsIn(1) == Set({ call: "c2", inc: 1, generation: 1, instance: 1 }))
      .then(dupReserveLaunch({ call: "c2", inc: 1, generation: 1, instance: 1 }))
      .expect(P::lastReserve.get(1) == 3 and countIn(log, e => e.kind == "launch_reserved") == 3 and
        P::openRightsIn(1) == Set({ call: "c2", inc: 1, generation: 1, instance: 1 }) and P::Holds and Agrees)

  // A reservation no launcher consumed before the Stop is revoked by it. Its replay during the
  // Stop returns the same receipt and reopens nothing, and its consume is refused.
  run unconsumedReservationRevokedByStopTest =
    init
      .then(acquire("d1"))
      .then(clientSend("u1"))
      .then(gwCommit("u1"))
      .then(startTurn("d1"))
      .then(replyWith("d1", Set("c1", "c2")))
      .then(sendRun("d1", "c1"))
      .then(exRun({ kind: "run", call: "c1", calls: Set(), epoch: 1, driver: "d1" }))
      .then(exStart)
      .then(reserveLaunch("c2"))
      .then(stopRequest)
      .expect(P::closedLaunch.contains({ call: "c2", inc: 1, generation: 1, instance: 1 }) and
        not(P::claimedLaunch.contains({ call: "c2", inc: 1, generation: 1, instance: 1 })))
      .then(dupReserveLaunch({ call: "c2", inc: 1, generation: 1, instance: 1 }))
      .expect(P::lastReserve.get(1) == 3 and countIn(log, e => e.kind == "launch_reserved") == 3 and
        P::closedLaunch.contains({ call: "c2", inc: 1, generation: 1, instance: 1 }) and P::openRightsIn(1) == Set() and
        P::Holds and Agrees)
      .then(claimLaunch({ call: "c2", inc: 1, generation: 1, instance: 1 }).fail())

  // The refusal lifts on a loss: the generation before it owes nothing of its own once it is
  // lost, and the reaper launch opens the next one. The lost generation's child may still be
  // running in that same instance, and its obligation moves to the group evidence, which
  // `lostChildCoveredBeforeCompletionTest` carries to its end.
  run lostGenerationAdvancesTest =
    init
      .then(acquire("d1"))
      .then(clientSend("u1"))
      .then(gwCommit("u1"))
      .then(startTurn("d1"))
      .then(replyWith("d1", Set("c1")))
      .then(sendRun("d1", "c1"))
      .then(exRun({ kind: "run", call: "c1", calls: Set(), epoch: 1, driver: "d1" }))
      .then(exStart)
      .then(reaperDies(1))
      .then(processesLost(1))
      .expect(P::lost.exists(g => g.inc == 1 and g.generation == 1))
      .then(reserveLaunch(""))
      .expect(P::reservedLaunch.exists(t => t.call == "" and t.inc == 1) and P::Holds)

  // That still-running lost child is covered before the stop completes: the group evidence for
  // its instance discharges it, the revoked generation-2 reservation owes nothing, and the
  // aggregate covers both reservations.
  run lostChildCoveredBeforeCompletionTest =
    init
      .then(acquire("d1"))
      .then(clientSend("u1"))
      .then(gwCommit("u1"))
      .then(startTurn("d1"))
      .then(replyWith("d1", Set("c1")))
      .then(sendRun("d1", "c1"))
      .then(exRun({ kind: "run", call: "c1", calls: Set(), epoch: 1, driver: "d1" }))
      .then(exStart)
      .then(reaperDies(1))
      .then(processesLost(1))
      .then(settleUnreachable("d1", "c1", "registration_expired"))
      .then(reserveLaunch(""))
      .expect(P::physicalLive.exists(p => p.call == "c1" and p.inc == 1 and p.generation == 1))
      .then(stopRequest)
      .then(cancelForStop("d1"))
      .then(cgroupRetired(1, P::stopCount))
      .then(confirmDrained(1, P::stopCount))
      .then(cgroupKill(1, P::stopCount))
      .then(cgroupObserveEmpty(1, P::stopCount))
      .then(cgroupEnded(1, P::stopCount))
      .then(deliverCgroupReportOne(P::cgroupReceipt(1, P::stopCount)))
      .expect(P::physicalLive == Set() and P::exitEvidence and
        P::settledThrough.get(1) == 3 and P::settledBasis.get(1) == "session_cgroup")
      .then(childrenComplete)
      .then(tryComplete("d1"))
      .then(completeStop("d1", P::stopCount))
      .expect(not(P::stopPending) and P::NoLiveProcessAtStopComplete and Agrees)

  // The call is settled and the children are done, but the lost generation's child is still live
  // and nothing covers it: the stop cannot complete. Under `complete-without-evidence` the same
  // prefix completes with that child alive, which is the trace a replay check needs.
  run completesOverLiveChildRefusedTest =
    init
      .then(acquire("d1"))
      .then(clientSend("u1"))
      .then(gwCommit("u1"))
      .then(startTurn("d1"))
      .then(replyWith("d1", Set("c1")))
      .then(sendRun("d1", "c1"))
      .then(exRun({ kind: "run", call: "c1", calls: Set(), epoch: 1, driver: "d1" }))
      .then(exStart)
      .then(reaperDies(1))
      .then(processesLost(1))
      .then(settleUnreachable("d1", "c1", "registration_expired"))
      .then(stopRequest)
      .then(cancelForStop("d1"))
      .then(childrenComplete)
      .expect(P::hasPhysical("c1"))
      .then(tryComplete("d1").fail())

  // The production path to a `not_started` result: the gate refuses before the clone, the
  // executor's record says the tool never ran, and the driver collects that status. This shows
  // the witness `notStartedReported` is reachable; it is not a substitute for its CI shard.
  run notStartedReportedReachableTest =
    init
      .then(acquire("d1"))
      .then(clientSend("u1"))
      .then(gwCommit("u1"))
      .then(startTurn("d1"))
      .then(replyWith("d1", Set("c1")))
      .then(sendRun("d1", "c1"))
      .then(exRun({ kind: "run", call: "c1", calls: Set(), epoch: 1, driver: "d1" }))
      .then(exCrashWith(false, Set()))
      .then(toolwrapGateClosed("c1"))
      .expect(P::records.get("c1") == "not_started")
      .then(exCollect("c1"))
      .expect(P::statuses.get("c1").contains("not_started") and P::notStartedReported)

  // The mixed case: generation 1 is lost and later covered by real group evidence, while a second
  // admission holds only a reservation the stop revoked and never consumed. Every obligation is
  // discharged, one of them without any report, and the scope still carries the group coverage.
  run revokedBesideGroupCoveredLossTest =
    init
      .then(acquire("d1"))
      .then(clientSend("u1"))
      .then(gwCommit("u1"))
      .then(startTurn("d1"))
      .then(replyWith("d1", Set("c1", "c2")))
      .then(sendRun("d1", "c1"))
      .then(exRun({ kind: "run", call: "c1", calls: Set(), epoch: 1, driver: "d1" }))
      .then(exStart)
      .then(reaperDies(1))
      .then(processesLost(1))
      .then(settleUnreachable("d1", "c1", "registration_expired"))
      .then(reserveLaunch(""))
      .then(reserveLaunch("c2"))
      .expect(P::lastReserve.get(1) == 4 and P::lastStart.get(1) == 1 and P::lost != Set())
      .then(stopRequest)
      .then(cancelForStop("d1"))
      .then(cgroupRetired(1, P::stopCount))
      .expect(P::closedLaunch.contains({ call: "c2", inc: 1, generation: 2, instance: 1 }) and
        P::openRightsIn(1) == Set())
      .then(confirmDrained(1, P::stopCount))
      .then(cgroupKill(1, P::stopCount))
      .then(cgroupObserveEmpty(1, P::stopCount))
      .then(cgroupEnded(1, P::stopCount))
      .then(deliverCgroupReportOne(P::cgroupReceipt(1, P::stopCount)))
      .expect(P::exitEvidence and P::settledThrough.get(1) == 4 and
        P::settledBasis.get(1) == "session_cgroup" and P::Holds)

  // The same run, carried past the aggregate: it clears the wait and the stop completes.
  run aggregateClearsTheWaitTest =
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
      .then(stopRequest)
      .then(cancelForStop("d1"))
      .then(endProcesses(1))
      .then(cgroupRetired(1, P::stopCount))
      .then(confirmDrained(1, P::stopCount))
      .then(cgroupKill(1, P::stopCount))
      .then(cgroupObserveEmpty(1, P::stopCount))
      .then(cgroupEnded(1, P::stopCount))
      .then(deliverCgroupReportOne(P::cgroupReceipt(1, P::stopCount)))
      .expect(P::exitEvidence and P::settledThrough.get(1) == 2 and
        P::settledBasis.get(1) == "generations" and P::Holds)
      .then(childrenComplete)
      .then(tryComplete("d1"))
      .then(completeStop("d1", P::stopCount))
      .expect(not(P::stopPending) and P::NoLiveProcessAtStopComplete and Agrees)

  // After the drain, a crash admits nothing into the drained instance, and the evidence the
  // challenge covered stays good.
  run crashAfterDrainAdmitsNothingTest =
    init
      .then(acquire("d1"))
      .then(clientSend("u1"))
      .then(gwCommit("u1"))
      .then(startTurn("d1"))
      .then(replyWith("d1", Set("c1")))
      .then(sendRun("d1", "c1"))
      .then(bookReaper(1, 1))
      .then(reserveLaunch("c1"))
      .then(stopRequest)
      .then(cancelForStop("d1"))
      .then(cgroupRetired(1, P::stopCount))
      .then(confirmDrained(1, P::stopCount))
      .then(cgroupKill(1, P::stopCount))
      .then(cgroupObserveEmpty(1, P::stopCount))
      .then(exCrashWith(false, Set()))
      .expect(P::physicalLive == Set({ call: "", inc: 1, generation: 1, instance: 1 }) and
        P::EmptyAfterChallenge and P::NoLaunchAfterSeal and P::Holds)
      .then(reserveLaunch("c2").fail())

  // The group chain of a stop whose reaper the log cannot reach. A reaper that still answers
  // ends through its own report (`stopLiveReaperGroup`): it is outside the instance the kill ends.
  action stopReaperGroup = stopRequest
    .then(cgroupRetired(1, 1))
    .then(confirmDrained(1, 1))
    .then(cgroupKill(1, 1))
    .then(cgroupObserveEmpty(1, 1))
    .then(cgroupEnded(1, 1))
    .then(deliverCgroupReportOne(P::cgroupReceipt(1, 1)))
    .then(childrenComplete)
    .then(tryComplete("d1"))
    .then(completeStop("d1", 1))
    .expect(P::Inv and Agrees and not(P::stopPending) and P::retired.contains(1))

  action stopLiveReaperGroup = stopRequest
    .then(endProcesses(1))
    .then(cgroupRetired(1, 1))
    .then(confirmDrained(1, 1))
    .then(cgroupKill(1, 1))
    .then(cgroupObserveEmpty(1, 1))
    .then(cgroupEnded(1, 1))
    .then(deliverCgroupReportOne(P::cgroupReceipt(1, 1)))
    .then(childrenComplete)
    .then(tryComplete("d1"))
    .then(completeStop("d1", 1))
    .expect(P::Inv and Agrees and not(P::stopPending) and P::retired.contains(1))

  action reaperGroupStopped = init
    .then(acquire("d1"))
    .then(reserveLaunch(""))
    .then(claimLaunch({ call: "", inc: 1, generation: 1, instance: 1 }))
    .then(handoffLaunch({ call: "", inc: 1, generation: 1, instance: 1 }))
    .then(stopLiveReaperGroup)

  run retiredUnstartedReaperAdvancesGenerationTest = init
    .then(acquire("d1"))
    .then(reserveLaunch(""))
    .then(stopReaperGroup)
    .expect(P::closedLaunch.contains({ call: "", inc: 1, generation: 1, instance: 1 }) and
      not(P::reaperAlive.get(1)) and P::usedGenerations == Set())
    .then(reserveLaunch(""))
    .expect(all {
      val receipt = log[log.length() - 1]
      receipt.kind == "launch_reserved" and receipt.inc == 1 and receipt.generation == 2 and receipt.instance == 2,
      P::gen.get(1) == 2,
    })
    .then(claimLaunch({ call: "", inc: 1, generation: 2, instance: 2 }))
    .then(handoffLaunch({ call: "", inc: 1, generation: 2, instance: 2 }))
    .expect(P::Inv and Agrees and P::physicalLive == Set({ call: "", inc: 1, generation: 2, instance: 2 }))

  run retiredReaperInstanceRefusesClaimTest = reaperGroupStopped
    .then(reserveLaunch(""))
    .expect(P::Inv and Agrees and P::reservedLaunch.contains({ call: "", inc: 1, generation: 2, instance: 2 }))
    .then(claimLaunch({ call: "", inc: 1, generation: 2, instance: 1 }).fail())

  run continuedReaperUsesFreshInstanceTest = reaperGroupStopped
    .then(reserveLaunch(""))
    .expect(all {
      val receipt = log[log.length() - 1]
      receipt.kind == "launch_reserved" and receipt.inc == 1 and receipt.generation == 2 and receipt.instance == 2,
    })
    .then(claimLaunch({ call: "", inc: 1, generation: 2, instance: 2 }))
    .then(handoffLaunch({ call: "", inc: 1, generation: 2, instance: 2 }))
    .expect(all {
      P::Inv, Agrees, P::instance.get(1) == 2,
      P::cgroupKilled.exists(r => r.inc == 1 and r.instance == 1),
      P::physicalLive == Set({ call: "", inc: 1, generation: 2, instance: 2 }),
    })

  run retiredInstanceRefusesCallReservationTest = reaperGroupStopped
    .then(clientSend("u1"))
    .then(gwCommit("u1"))
    .then(startTurn("d1"))
    .then(replyWith("d1", Set("c1")))
    .expect(P::Inv and Agrees and P::retired.contains(1) and P::planned("c1") and not(P::finished("c1")))
    .then(reserveLaunch("c1").fail())

  run replacementRejectsRetiredKernelCgroupIDTest = reaperGroupStopped
    .then(clientSend("u1"))
    .then(gwCommit("u1"))
    .then(startTurn("d1"))
    .then(replyWith("d1", Set("c1")))
    .then(sendRun("d1", "c1"))
    .then(exCrashWith(false, Set()))
    .expect(P::currentInc == 2 and P::gen.get(2) == 0 and P::leaseLive and not(P::retired.contains(2)) and Agrees)
    .then(reserveLaunchIn("", 1, { inc: 1, instance: 1 }).fail())

  // Stop CI run 53211088016, trace_3, before its rejected step 20.
  action cancelledRunWithOpenGeneration =
    init
      .then(acquire("d1"))
      .then(clientSend("u2"))
      .then(pause("d1"))
      .then(driverFenced("d1"))
      .then(gwCrash)
      .then(clientSend("u1"))
      .then(clientSend("u1"))
      .then(acquire("d1"))
      .then(gwCommit("u1"))
      .then(gwAck("u1"))
      .then(startTurn("d1"))
      .then(compact("d1"))
      .then(replyWith("d1", Set("c1", "c2")))
      .then(sendRun("d1", "c2"))
      .then(exRun({ kind: "run", call: "c2", calls: Set(), epoch: 2, driver: "d1" }))
      .then(sendRun("d1", "c1"))
      .then(gwCancel)
      .then(exStart)
      .then(applyCancel("d1"))
      .expect(oCancelled(1) and P::reaperAlive.get(1) and P::fenceOk(2) and Agrees)

  run cancelledRunCrashWithOpenGenerationRefusesReservationTest =
    cancelledRunWithOpenGeneration
      .then(exRunCrash({ kind: "run", call: "c1", calls: Set(), epoch: 2, driver: "d1" }, Set()).fail())

  run cancelledRunWithOpenGenerationWritesNoReservationTest =
    cancelledRunWithOpenGeneration
      .then(exRun({ ...firstRun, epoch: 2 }))
      .expect(oCancelled(1) and not(oStartedIn("c1")) and P::records.get("c1") == "none" and
        P::lastReserve.get(1) == 2 and not(P::reservedLaunch.contains(callRight)) and Agrees)

  run cancelledCallRefusesStandaloneReservationTest =
    cancelledRunWithOpenGeneration
      .then(reserveLaunch("c1").fail())

  // Stop CI run 53211088016, trace_9, before its rejected step 17.
  action cancelledRunWithoutOpenGeneration =
    init
      .then(acquire("d1"))
      .then(clientSend("u2"))
      .then(clientSend("u1"))
      .then(clientSend("u1"))
      .then(gwCommit("u1"))
      .then(compact("d1"))
      .then(startTurn("d1"))
      .then(replyWith("d1", Set()))
      .then(gwAck("u1"))
      .then(gwCommit("u2"))
      .then(gwAck("u2"))
      .then(startTurn("d1"))
      .then(replyWith("d1", Set("c1", "c2")))
      .then(gwCancel)
      .then(sendRun("d1", "c2"))
      .then(applyCancel("d1"))
      .expect(oCancelled(2) and not(P::reaperAlive.get(1)) and P::fenceOk(1) and Agrees)

  run cancelledRunCrashWithoutOpenGenerationRefusesCallReservationTest =
    cancelledRunWithoutOpenGeneration
      .then(exRunCrash({ kind: "run", call: "c2", calls: Set(), epoch: 1, driver: "d1" }, Set()).fail())

  run cancelledRunWithoutOpenGenerationWritesOnlyReaperReservationTest =
    cancelledRunWithoutOpenGeneration
      .then(exRunOpensOnly({ ...firstRun, call: "c2" }))
      .expect(oCancelled(2) and not(oStartedIn("c2")) and P::records.get("c2") == "none" and
        P::reservedLaunch == Set({ ...callRight, call: "" }) and P::lastReserve.get(1) == 1 and Agrees)

  action queuedRunBeforeReservation =
    init
      .then(acquire("d1"))
      .then(clientSend("u1"))
      .then(gwCommit("u1"))
      .then(startTurn("d1"))
      .then(replyWith("d1", Set("c1")))
      .then(sendRun("d1", "c1"))

  run expiredLeaseRefusesRunCrashReservationTest =
    queuedRunBeforeReservation
      .then(bookReaper(1, 1))
      .then(pause("d1"))
      .then(exRunCrash({ kind: "run", call: "c1", calls: Set(), epoch: 1, driver: "d1" }, Set()).fail())

  run cancelledRunCrashCanConsumeAnExactUnspentReceiptTest =
    reservedProofPrefix
      .then(gwCancel)
      .then(applyCancel("d1"))
      .expect(oCancelled(1) and not(P::claimedLaunch.contains(callRight)))
      .then(exRunCrash(firstRun, Set()))
      .expect(P::currentInc == 2 and P::lastReserve.get(1) == 2 and P::launchOpen(callRight) and
        not(oStartedIn("c1")) and countIn(log, r => r.kind == "launch_reserved" and r.call == "c1") == 1 and Agrees)

  run expiredLeaseRefusesStandaloneReaperReservationTest =
    queuedRunBeforeReservation
      .then(pause("d1"))
      .then(reserveLaunch("").fail())

  run settledRunRefusesCrashReservationTest =
    queuedRunBeforeReservation
      .then(settleLostRun("d1", "c1"))
      .then(exRunCrash({ kind: "run", call: "c1", calls: Set(), epoch: 1, driver: "d1" }, Set()).fail())

  run duplicateTicketCountedByCrashProbeTest =
    queuedRunBeforeReservation
      .then(bookReaper(1, 1))
      .then(reserveLaunch("c1"))
      .then(claimLaunch({ call: "c1", inc: 1, generation: 1, instance: 1 }))
      .expect(P::lastReserve.get(1) == 2 and Agrees)
      .then(exRunCrash({ kind: "run", call: "c1", calls: Set(), epoch: 1, driver: "d1" }, Set()).fail())

  action queuedRunWithReservedTicket =
    init
      .then(acquire("d1"))
      .then(clientSend("u1"))
      .then(gwCommit("u1"))
      .then(startTurn("d1"))
      .then(replyWith("d1", Set("c1", "c2")))
      .then(sendRun("d1", "c1"))
      .then(exRun({ kind: "run", call: "c1", calls: Set(), epoch: 1, driver: "d1" }))
      .then(exStart)
      .then(sendRun("d1", "c2"))
      .then(reserveLaunch("c2"))

  run duplicateTicketCountedByRunProbeTest =
    queuedRunWithReservedTicket
      .then(claimLaunch({ call: "c2", inc: 1, generation: 1, instance: 1 }))
      .then(exRun({ kind: "run", call: "c2", calls: Set(), epoch: 1, driver: "d1" }))
      .expect(P::lastReserve.get(1) == 3 and not(oStartedIn("c2")) and
        countIn(log, r => r.kind == "launch_reserved" and r.call == "c2") == 1 and Agrees)

  run duplicateCallCanOpenOnlyReaperTest =
    queuedRunBeforeReservation
      .then(exRunCrash(firstRun, Set("c1")))
      .then(pause("d1"))
      .then(acquire("d2"))
      .then(sendRun("d2", "c1"))
      .then(exRunOpensOnly({ ...firstRun, epoch: 2, driver: "d2" }))
      .expect(P::lastReserve.get(1) == 2 and P::lastReserve.get(2) == 1 and
        P::reaperAlive.get(2) and not(oStartedIn("c1")) and
        countIn(log, r => r.kind == "launch_reserved" and r.call == "c1") == 1 and
        log[log.length() - 1].kind == "launch_reserved" and log[log.length() - 1].call == "" and Agrees)

  run runConsumesUnusedReceiptTest =
    queuedRunWithReservedTicket
      .then(exRun({ kind: "run", call: "c2", calls: Set(), epoch: 1, driver: "d1" }))
      .expect(P::lastReserve.get(1) == 3 and oStartedIn("c2") and
        P::callAttemptOpen("c2") and
        countIn(log, r => r.kind == "launch_reserved" and r.call == "c2") == 1 and Agrees)
      .then(exStart)
      .expect(P::records.get("c2") == "running" and
        P::closedLaunch.contains({ call: "c2", inc: 1, generation: 1, instance: 1 }) and Agrees)

  run runCrashConsumesUnusedReceiptTest =
    queuedRunWithReservedTicket
      .then(exRunCrash({ kind: "run", call: "c2", calls: Set(), epoch: 1, driver: "d1" }, Set()))
      .expect(P::lastReserve.get(1) == 3 and not(oStartedIn("c2")) and P::currentInc == 2 and
        P::claimedLaunch.contains({ call: "c2", inc: 1, generation: 1, instance: 1 }) and P::callAttemptOpen("c2") and
        countIn(log, r => r.kind == "launch_reserved" and r.call == "c2") == 1 and Agrees)

  run runRefusesRevokedReceiptTest =
    queuedRunWithReservedTicket
      .then(stopRequest)
      .expect(P::closedLaunch.contains({ call: "c2", inc: 1, generation: 1, instance: 1 }) and
        not(P::claimedLaunch.contains({ call: "c2", inc: 1, generation: 1, instance: 1 })))
      .then(exRun({ kind: "run", call: "c2", calls: Set(), epoch: 1, driver: "d1" }))
      .expect(P::lastReserve.get(1) == 3 and not(oStartedIn("c2")) and
        not(P::claimedLaunch.contains({ call: "c2", inc: 1, generation: 1, instance: 1 })) and Agrees)

  run runWaitsForReaperHandoffTest =
    queuedRunBeforeReservation
      .then(reserveLaunch(""))
      .then(exRun({ kind: "run", call: "c1", calls: Set(), epoch: 1, driver: "d1" }))
      .expect(not(oStartedIn("c1")) and P::reservedLaunch == Set({ call: "", inc: 1, generation: 1, instance: 1 }) and Agrees)
      .then(claimLaunch({ call: "", inc: 1, generation: 1, instance: 1 }))
      .then(handoffLaunch({ call: "", inc: 1, generation: 1, instance: 1 }))
      .then(pause("d1"))
      .then(acquire("d2"))
      .then(sendRun("d2", "c1"))
      .then(exRun({ kind: "run", call: "c1", calls: Set(), epoch: 2, driver: "d2" }))
      .expect(oStartedIn("c1") and P::reservedLaunch.contains({ call: "c1", inc: 1, generation: 1, instance: 1 }) and Agrees)

  run standaloneReservationRecordsLeaseEpochTest = init
    .then(acquire("d1"))
    .then(pause("d1"))
    .then(acquire("d2"))
    .then(reserveLaunch(""))
    .expect(log[log.length() - 1] == { ...NO_ENTRY, kind: "launch_reserved", author: "executor",
      epoch: 2, inc: 1, generation: 1, instance: 1 } and Agrees)

  action launchEndingToolInFirstGeneration = init
    .then(acquire("d1"))
    .then(clientSend("u1"))
    .then(gwCommit("u1"))
    .then(startTurn("d1"))
    .then(replyWithEnding("d1", Set("c1"), "c1"))
    .then(sendRun("d1", "c1"))
    .then(exRun({ kind: "run", call: "c1", calls: Set(), epoch: 1, driver: "d1" }))
    .then(exStart)

  action finishTurnThenLoseReaper = procExit("c1")
    .then(exCollect("c1"))
    .expect(oStatuses("c1") == Set("ok") and oTurnEnded(1) and oRunning == 0 and
      P::gen.get(1) == 1 and P::reaperAlive.get(1) and not(P::stopPending) and
      P::reservedLaunch != Set() and P::reservedLaunch == P::closedLaunch and Agrees)
    .then(reaperDies(1))
    .expect(not(P::reaperAlive.get(1)) and P::gen.get(1) == 1 and
      P::lost == Set() and P::reportsSent == Set() and Agrees)

  run replacementAfterClosedTurnStillRequiresFenceTest =
    launchEndingToolInFirstGeneration
      .then(finishTurnThenLoseReaper)
      .then(processesLost(1))
      .expect(not(P::stopPending) and P::lost == Set({ inc: 1, generation: 1, instance: 1 }) and
        countIn(log, r => r.kind == "processes_lost" and r.inc == 1 and r.generation == 1 and r.request == 0) == 1 and Agrees)
      .then(clientSend("u2"))
      .then(gwCommit("u2"))
      .then(startTurn("d1"))
      .then(replyWith("d1", Set("c2")))
      .then(sendRun("d1", "c2"))
      .then(exRun({ kind: "run", call: "c2", calls: Set(), epoch: 1, driver: "d1" }))
      .then(exStart)
      .expect(P::currentInc == 1 and P::gen.get(1) == 2 and P::reaperAlive.get(1) and
        P::physicalLive.contains({ call: "c2", inc: 1, generation: 2, instance: 1 }) and Agrees)
      .then(stopRequest)
      .then(cancelForStop("d1"))
      // A shared scope cannot supply cgroup evidence for generation 1.
      .expect(P::stopPending and P::reaperAlive.get(1) and P::lost == Set({ inc: 1, generation: 1, instance: 1 }) and
        not(P::exitEvidence) and not(P::settledIn(1)) and P::reportsSent == Set() and P::cgroupAccepted == Set() and Agrees)
      .then(fenceExecutor("d1", 1))
      .expect(P::fenced.contains(1) and P::physicalLive == Set() and P::exitEvidence and
        not(P::reaperAlive.get(1)) and P::reportsDelivered == Set() and Agrees)
      .then(childrenComplete)
      .then(tryComplete("d1"))
      .then(completeStop("d1", 1))
      .expect(not(P::stopPending) and P::stopCompletedAfterFence and P::NoLiveProcessAtStopComplete and Agrees)

  run crashBeforeReaperLossRecordedStillRequiresFenceTest =
    launchEndingToolInFirstGeneration
      // A pending Reconcile lets the executor crash after the result commits and the reaper dies.
      .then(pause("d1"))
      .then(acquire("d2"))
      .then(finishTurnThenLoseReaper)
      .expect(P::inbox.contains({ kind: "reconcile", call: "", calls: Set("c1"), epoch: 2, driver: "d2" }))
      .then(exCrashWith(false, Set()))
      .expect(P::currentInc == 2 and not(P::reaperAlive.get(1)) and not(P::reaperAlive.get(2)) and
        P::gen.get(2) == 0 and P::lost == Set() and P::reportsSent == Set() and Agrees)
      .then(resendReconcile("d2"))
      .then(exReconcile({ kind: "reconcile", call: "", calls: Set(), epoch: 2, driver: "d2" }))
      .then(markMayHaveRun("d2"))
      .expect(P::drvPhase.get("d2") == "active" and P::results.get("c1") == 1 and Agrees)
      .then(stopRequest)
      .expect(P::stopPending and not(P::reaperAlive.get(1)) and P::lost == Set() and not(P::exitEvidence))
      // This is the durable loss record written by the next executor's coverLost path.
      .then(processesLost(1))
      .expect(P::lost == Set({ inc: 1, generation: 1, instance: 1 }) and
        countIn(log, r => r.kind == "processes_lost" and r.inc == 1 and r.generation == 1 and r.request == 1) == 1 and
        P::reportsSent == Set() and P::cgroupAccepted == Set() and not(P::exitEvidence) and Agrees)
      .then(childrenComplete)
      .expect(P::quiescent and not(P::completionReady("d2")))
      .then(fenceExecutor("d2", 1))
      .expect(P::fenced.contains(1) and P::physicalLive == Set() and P::exitEvidence and P::results.get("c1") == 1 and Agrees)
      .then(tryComplete("d2"))
      .then(completeStop("d2", 1))
      .expect(not(P::stopPending) and P::stopCompletedAfterFence and P::NoLiveProcessAtStopComplete and Agrees)

  run unresolvedAttemptAfterMachineLossRefusesNewRunTest =
    queuedRunBeforeReservation
      .then(exRunCrash({ kind: "run", call: "c1", calls: Set(), epoch: 1, driver: "d1" }, Set()))
      .then(machineLost)
      .then(pause("d1"))
      .then(acquire("d2"))
      .then(sendRun("d2", "c1"))
      .expect(P::currentInc == 3 and P::records.get("c1") == "none" and P::fenceOk(2) and not(P::stopPending) and Agrees)
      .then(exRunOpensOnly({ kind: "run", call: "c1", calls: Set(), epoch: 2, driver: "d2" }))
      .expect(not(oStartedIn("c1")) and not(oFinished("c1")) and
        countIn(log, r => r.kind == "launch_reserved" and r.call == "c1") == 1 and
        log[log.length() - 1].kind == "launch_reserved" and log[log.length() - 1].call == "" and
        P::callAttemptOpen("c1") and P::reaperAlive.get(3) and Agrees)
      .then(settleLostRun("d2", "c1"))
      .expect(oStatuses("c1") == Set("may_have_run") and P::callAttemptOpen("c1") and not(P::stopPending) and Agrees)
      .then(replyWith("d2", Set()))
      .expect(oTurnEnded(1) and P::callAttemptOpen("c1") and Agrees)

  run abortedAttemptAllowsRunInNewIncarnationTest =
    queuedRunBeforeReservation
      .then(reserveLaunch(""))
      .then(claimLaunch({ call: "", inc: 1, generation: 1, instance: 1 }))
      .then(handoffLaunch({ call: "", inc: 1, generation: 1, instance: 1 }))
      .then(reserveLaunch("c1"))
      .then(claimLaunch({ call: "c1", inc: 1, generation: 1, instance: 1 }))
      .then(abortLaunch({ call: "c1", inc: 1, generation: 1, instance: 1 }))
      .expect(P::closedLaunch.contains({ call: "c1", inc: 1, generation: 1, instance: 1 }) and not(P::hasPhysical("c1")) and Agrees)
      .then(exCrashWith(false, Set()))
      .then(pause("d1"))
      .then(acquire("d2"))
      .then(sendRun("d2", "c1"))
      .then(exRun({ kind: "run", call: "c1", calls: Set(), epoch: 2, driver: "d2" }))
      .expect(P::currentInc == 2 and oStartedIn("c1") and P::physicalLive.contains({ call: "c1", inc: 2, generation: 1, instance: 1 }) and
        countIn(log, r => r.kind == "launch_reserved" and r.call == "c1") == 2 and Agrees)

  action runHeldBeforeRelease =
    queuedRunBeforeReservation
      .then(exRun({ kind: "run", call: "c1", calls: Set(), epoch: 1, driver: "d1" }))

  run keptProofOnResumeTest =
    queuedRunBeforeReservation
      .then(exRunCrash({ kind: "run", call: "c1", calls: Set(), epoch: 1, driver: "d1" }, Set()))
      .then(keepGateProof("c1"))
      .then(pause("d1"))
      .expect(P::records.get("c1") == "none" and P::callAttemptOpen("c1") and not(P::leaseLive))
      .then(exResumeProof("c1"))
      // The proof writes not_started and closes nothing: the consumed right became a child, and
      // it stays open for the adoption, the drain or a fence.
      .expect(oStatuses("c1") == Set("not_started") and P::callAttemptOpen("c1") and P::keptProofs == Set() and
        not(oStartedIn("c1")) and startList.length() == 0 and Agrees)

  run keptProofOnReconcileTest =
    runHeldBeforeRelease
      .then(exCrashWith(false, Set()))
      .then(keepGateProof("c1"))
      .then(pause("d1"))
      .then(acquire("d2"))
      .then(exReconcile({ kind: "reconcile", call: "", calls: Set("c1"), epoch: 2, driver: "d2" }))
      .expect(P::drvMissing.get("d2") == Set() and P::records.get("c1") == "none" and
        oStatuses("c1") == Set("not_started") and log[log.length() - 1].epoch == 0 and Agrees)
      .then(markMayHaveRun("d2"))
      .expect(oResults("c1") == 1 and oStatuses("c1") == Set("not_started"))

  run keptProofOnEndProcessesTest =
    queuedRunBeforeReservation
      .then(exRunCrash({ kind: "run", call: "c1", calls: Set(), epoch: 1, driver: "d1" }, Set()))
      .then(keepGateProof("c1"))
      .then(stopRequest)
      .then(endProcesses(1))
      .expect(oStatuses("c1") == Set("not_started") and P::callAttemptOpen("c1") and
        P::reportsSent != Set() and not(P::exitEvidence) and Agrees)
      // The surviving reaper's report is relayed for an earlier incarnation and discharges
      // nothing (stop.up.sql 1146-1148); the fence of that incarnation closes the right.
      .then(fenceExecutor("d1", 1))
      .expect(not(P::callAttemptOpen("c1")) and P::fenced.contains(1) and P::exitEvidence and Agrees)

  pure val callRight = { call: "c1", inc: 1, generation: 1, instance: 1 }

  action reservedProofPrefix =
    queuedRunBeforeReservation.then(bookReaper(1, 1)).then(reserveLaunch("c1"))

  pure val firstRun: Cmd = { kind: "run", call: "c1", calls: Set(), epoch: 1, driver: "d1" }

  run keptReservedProofNeedsLiveLeaseTest =
    reservedProofPrefix
      .then(keepNoForkProof(callRight, firstRun))
      .then(pause("d1"))
      .expect(P::callAttemptOpen("c1") and not(oFinished("c1")))
      .then(exResumeProof("c1").fail())

  run keptReservedProofNeedsCurrentEpochTest =
    reservedProofPrefix
      .then(keepNoForkProof(callRight, firstRun))
      .then(pause("d1"))
      .then(acquire("d2"))
      .expect(P::leaseLive and P::leaseEpoch == 2 and P::newest == 1)
      .then(exResumeProof("c1").fail())

  run keptReservedProofWithLiveLeaseTest =
    reservedProofPrefix
      .then(keepNoForkProof(callRight, firstRun))
      .then(exResumeProof("c1"))
      .expect(not(oStartedIn("c1")) and P::closedLaunch.contains(callRight) and
        oStatuses("c1") == Set("not_started") and Agrees)

  // The follower forgets the record under the existing result, and the gate's proof closes no
  // consumed right: the right stays open until the fence of its incarnation.
  run followerKeepsConsumedRightUnderExistingResultTest =
    runHeldBeforeRelease
      .then(exCrashWith(false, Set()))
      .then(toolwrapGateClosed("c1"))
      .then(settleUnreachable("d1", "c1", "registration_expired"))
      .expect(P::callAttemptOpen("c1") and oStatuses("c1") == Set("may_have_run"))
      .then(exForget("c1"))
      .expect(P::callAttemptOpen("c1") and P::records.get("c1") == "none" and
        oStatuses("c1") == Set("may_have_run") and oResults("c1") == 1 and Agrees)
      .then(stopRequest)
      .then(fenceExecutor("d1", 1))
      .expect(not(P::callAttemptOpen("c1")) and oResults("c1") == 1 and P::exitEvidence and Agrees)

  run retryingRunSettlesOlderGateProofTest =
    queuedRunBeforeReservation
      .then(exRunCrash(firstRun, Set()))
      .then(keepGateProof("c1"))
      .then(pause("d1"))
      .then(acquire("d2"))
      .then(sendRun("d2", "c1"))
      .then(exRunOpensOnly({ ...firstRun, epoch: 2, driver: "d2" }))
      .expect(P::callAttemptOpen("c1") and oStatuses("c1") == Set("not_started") and
        P::keptProofs == Set() and P::lastReserve.get(2) == 1 and Agrees)
      // The earlier attempt's consumed right stays open; the fence of its incarnation closes it.
      .then(stopRequest)
      .then(fenceExecutor("d2", 1))
      .expect(not(P::callAttemptOpen("c1")) and P::fenced.contains(1) and Agrees)

  run reconcileRetriesProofSettlementErrorTest =
    runHeldBeforeRelease
      .then(exCrashWith(false, Set()))
      .then(keepGateProof("c1"))
      .then(pause("d1"))
      .then(acquire("d2"))
      .then(exReconcileFails({ kind: "reconcile", call: "", calls: Set("c1"), epoch: 2, driver: "d2" }))
      .expect(P::drvPhase.get("d2") == "reconciling" and P::drvMissing.get("d2") == Set() and
        P::keptProofs == Set(callRight) and not(oFinished("c1")) and Agrees)
      .then(exReconcile({ kind: "reconcile", call: "", calls: Set("c1"), epoch: 2, driver: "d2" }))
      .expect(P::drvMissing.get("d2") == Set() and P::keptProofs == Set() and oStatuses("c1") == Set("not_started") and Agrees)

  run endProcessesSettlesProofWithNoDrainTest =
    queuedRunBeforeReservation
      .then(exRunCrash(firstRun, Set()))
      .then(keepGateProof("c1"))
      .then(reaperDies(1))
      .expect(not(P::stopPending) and not(P::reaperAlive.get(1)) and P::callAttemptOpen("c1"))
      .then(endProcesses(1))
      .expect(P::reportsSent == Set() and P::keptProofs == Set() and P::callAttemptOpen("c1") and
        oStatuses("c1") == Set("not_started") and Agrees)
      .then(stopRequest)
      .then(fenceExecutor("d1", 1))
      .expect(not(P::callAttemptOpen("c1")) and P::exitEvidence and Agrees)

  run adoptedHandoffStillBlocksRetryTest =
    queuedRunBeforeReservation
      .then(exRunCrash(firstRun, Set("c1")))
      .then(adoptHandoff(callRight))
      .expect(P::closedLaunch.contains(callRight) and not(oStartedIn("c1")) and not(oFinished("c1")))
      .then(bookReaper(2, 1))
      .then(reserveLaunch("c1").fail())

  run adoptedHandoffSettlesAfterLeaseExpiresTest =
    queuedRunBeforeReservation
      .then(exRunCrash(firstRun, Set()))
      .then(adoptHandoff(callRight))
      .then(keepGateProof("c1"))
      .then(pause("d1"))
      .expect(P::keptProofs == Set(callRight) and P::closedLaunch.contains(callRight) and
        not(P::leaseLive) and not(oStartedIn("c1")) and not(oFinished("c1")) and Agrees)
      .then(exResumeProof("c1"))
      .expect(P::keptProofs == Set() and oStatuses("c1") == Set("not_started") and P::Inv and Agrees)

  action preForkStop =
    queuedRunBeforeReservation
      .then(reserveLaunch(""))
      .then(claimLaunch({ ...callRight, call: "" }))
      .then(handoffLaunch({ ...callRight, call: "" }))
      .then(reserveLaunch("c1"))
      .then(claimLaunch(callRight))

  action reaperReportBeforeForkProof =
    stopRequest
      .then(endProcesses(1))
      .then(deliverReportOne({ inc: 1, generation: 1, request: 1, cutoff: 0 }))
      .expect(P::callAttemptOpen("c1") and P::settledThrough.get(1) == 0)

  // A kept proof under an existing result writes nothing and closes no consumed right. The
  // launcher's abort, which proves no clone was made, closes it and settles the incarnation.
  run keptProofKeepsConsumedRightUnderExistingResultTest =
    preForkStop
      .then(settleLostRun("d1", "c1"))
      .then(reaperReportBeforeForkProof)
      .then(keepNoForkProof(callRight, firstRun))
      .then(pause("d1"))
      .then(exResumeProof("c1"))
      .expect(oResults("c1") == 1 and oStatuses("c1") == Set("may_have_run") and P::keptProofs == Set() and
        P::settledThrough.get(1) == 0 and P::callAttemptOpen("c1") and
        countIn(log, e => e.kind == "evidence_settled") == 0 and Agrees)
      .then(abortLaunch(callRight))
      .expect(oResults("c1") == 1 and P::settledThrough.get(1) == 2 and P::closedLaunch.contains(callRight) and
        log[log.length() - 1].kind == "evidence_settled" and Agrees)

  run keptProofCommitsResultBeforeEvidenceTest =
    preForkStop
      .then(reaperReportBeforeForkProof)
      .then(keepNoForkProof(callRight, firstRun))
      .then(exResumeProof("c1"))
      .expect(oResults("c1") == 1 and oStatuses("c1") == Set("not_started") and
        P::settledThrough.get(1) == 0 and P::callAttemptOpen("c1") and
        log[log.length() - 1].kind == "tool_result" and Agrees)
      // The launcher's abort closes the right; the evidence row follows the committed result.
      .then(abortLaunch(callRight))
      .expect(P::settledThrough.get(1) == 2 and P::closedLaunch.contains(callRight) and
        log[log.length() - 2].kind == "tool_result" and
        log[log.length() - 1].kind == "evidence_settled" and Agrees)

  run releaseFailsAfterToolStartedTest =
    runHeldBeforeRelease
      .expect(P::claimedLaunch.contains(callRight) and P::callAttemptOpen("c1"))
      .then(exReleaseFails)
      .expect(oStartedIn("c1") and oStatuses("c1") == Set("not_started") and
        startList.length() == 0 and P::busyCall == "" and P::records.get("c1") == "none" and
        not(P::callAttemptOpen("c1")) and P::pendingDeath == Set({ inc: 1, instance: 1 }) and Agrees)

  // The supervisor's end hands the consumed right off to the child the reaper made, and its gate
  // proof writes not_started and closes nothing (executor/executor.go at #21936 e0f869fc). The
  // handoff owes the drain's evidence for that child's generation: a report that answers no
  // challenge leaves the incarnation owed and the stop waiting (`agentsession_settle_reaper`,
  // stop.up.sql lines 1833-1855).
  run handedOffCallWaitsForDrainTest =
    runHeldBeforeRelease
      .then(exReleaseFails)
      .expect(P::handedOffAttempt(callRight) and P::closedLaunch.contains(callRight) and
        oStatuses("c1") == Set("not_started") and P::settledThrough.get(1) == 0 and Agrees)
      .then(stopRequest)
      .then(cancelForStop("d1"))
      .then(endProcesses(1))
      .then(deliverReportOne(P::reaperReceipt(1, 1)))
      .expect(P::reportsDelivered.contains(P::reaperReceipt(1, 1)) and P::pendingDeath == Set() and
        P::physicalLive == Set() and P::settledThrough.get(1) == 0 and not(P::exitEvidence) and Agrees)

  run handedOffCallSettlesOnDrainTest =
    runHeldBeforeRelease
      .then(exReleaseFails)
      .then(stopRequest)
      .then(cancelForStop("d1"))
      .then(confirmReaperDrained(1, 1))
      .expect(not(P::exitEvidence))
      .then(endProcesses(1))
      .then(deliverDrainedReportOne(P::reaperReceipt(1, 1)))
      .expect(P::settledThrough.get(1) > 0 and P::exitEvidence and Agrees)
      .then(childrenComplete)
      .then(tryComplete("d1"))
      .then(completeStop("d1", 1))
      .expect(not(P::stopPending) and P::NoLiveProcessAtStopComplete and Agrees)

  run keptProofSurvivesAnotherRestartTest =
    runHeldBeforeRelease
      .then(exCrashWith(false, Set()))
      .then(keepGateProof("c1"))
      .then(pause("d1"))
      .then(acquire("d2"))
      .then(exCrashWith(false, Set()))
      .expect(P::currentInc == 3 and P::records.get("c1") == "none")
      .then(exResumeProof("c1"))
      .expect(oStatuses("c1") == Set("not_started") and Agrees)

  run keptProofLostWithDirectoryTest =
    runHeldBeforeRelease
      .then(exCrashWith(false, Set()))
      .then(keepGateProof("c1"))
      .then(machineLost)
      .expect(P::keptProofs == Set() and not(oFinished("c1")))
      .then(exResumeProof("c1").fail())

  run callHandoffFollowsToolStartedTest =
    runHeldBeforeRelease
      .expect(oStartedIn("c1") and P::claimedLaunch.contains(callRight) and P::callAttemptOpen("c1"))
      .then(exStart)
      .expect(P::closedLaunch.contains(callRight) and startList.length() == 1 and Agrees)

  run closeDuringRunKeepsConsumedRightTest =
    runHeldBeforeRelease
      .then(exCrashWith(false, Set()))
      .expect(P::callAttemptOpen("c1") and startList.length() == 0 and oStartedIn("c1") and Agrees)

  run unknownGenerationRetriesOriginalAttemptTest =
    openFirstReaper
      .then(reaperDies(1))
      .expect(P::runReaperTicket == { ...callRight, call: "" } and
        P::nextGeneration(1) == 1 and P::nextGenerationAllowed(1) and not(P::canSpawn(1)))
      .then(dupReserveLaunch({ ...callRight, call: "" }))
      .expect(P::lastReserve.get(1) == 1 and Agrees)

  run legacyReportDoesNotAdvanceGenerationTest =
    launchEndingToolInFirstGeneration
      .then(procExit("c1"))
      .then(exCollect("c1"))
      .then(stopRequest)
      .then(endProcesses(1))
      .then(deliverReportOne({ inc: 1, generation: 1, request: 1, cutoff: P::cutoffOf(1, 1) }))
      .expect(P::reportsDelivered != Set() and P::nextGeneration(1) == 1 and
        P::nextGenerationAllowed(1) and not(P::canSpawn(1)) and Agrees)

  run drainedGenerationRetiresWithoutLossTest =
    launchEndingToolInFirstGeneration
      .then(procExit("c1"))
      .then(exCollect("c1"))
      .then(stopRequest)
      .then(confirmReaperDrained(1, 1))
      .then(endProcesses(1))
      .then(deliverDrainedReportOne({ inc: 1, generation: 1, request: 1, cutoff: P::cutoffOf(1, 1) }))
      .expect(P::lost == Set() and P::nextGeneration(1) == 2 and P::nextGenerationAllowed(1) and Agrees)
      .then(processesLost(1).fail())

  run challengedReaperReportClosesInsideRightTest =
    preForkStop
      .then(stopRequest)
      .then(confirmReaperDrained(1, 1))
      .then(endProcesses(1))
      .then(deliverDrainedReportOne({ inc: 1, generation: 1, request: 1, cutoff: 0 }))
      .expect(P::closedLaunch.contains(callRight) and
        P::ticketEvents.exists(e => e.ticket == callRight and e.kind == "discharged" and
          log[e.seq - 1].kind == "processes_ended") and P::settledThrough.get(1) == 2 and Agrees)

  run unchallengedReaperReportDoesNotCloseRightTest =
    preForkStop
      .then(reaperReportBeforeForkProof)
      .expect(P::callAttemptOpen("c1") and not(P::nextGenerationAllowed(1)) and Agrees)

  // Loss, retirement and a report that answers no challenge discharge nothing (#21936 at
  // a5eecd74, stop.up.sql lines 1146-1152): the inside right stays owed through each.
  run lossPreservesInsideRightTest =
    preForkStop
      .then(reaperDies(1))
      .then(processesLost(1))
      .expect(P::lost == Set({ inc: 1, generation: 1, instance: 1 }) and P::callAttemptOpen("c1") and
        not(P::ticketEvents.exists(e => e.ticket == callRight and e.kind == "discharged")) and Agrees)

  run retirementPreservesInsideRightTest =
    preForkStop
      .then(stopRequest)
      .then(cgroupRetired(1, 1))
      .expect(P::retired.contains(1) and P::callAttemptOpen("c1") and
        not(P::ticketEvents.exists(e => e.ticket == callRight and e.kind == "discharged")) and Agrees)

  // An idle drain (request 0) names no stop, so it covers nothing that is still open: the log
  // refuses its challenge while an inside right of the generation is open, and issues it once
  // that right has closed through its own abort.
  run idleDrainRefusesOpenInsideRightTest =
    preForkStop
      .expect(P::callAttemptOpen("c1") and not(P::stopPending) and P::reaperAlive.get(1))
      .then(confirmReaperDrained(1, 0).fail())

  run idleDrainAfterInsideRightClosesTest =
    preForkStop
      .then(abortLaunch(callRight))
      .then(confirmReaperDrained(1, 0))
      .expect(P::reaperDrains.exists(d => d.report == P::reaperReceipt(1, 0)) and
        not(P::callAttemptOpen("c1")) and Agrees)

  run challengedCgroupReportPreservesInsideRightTest =
    preForkStop
      .then(stopRequest)
      .then(endProcesses(1))
      .then(cgroupRetired(1, 1))
      .then(confirmDrained(1, 1))
      .then(cgroupKill(1, 1))
      .then(cgroupObserveEmpty(1, 1))
      .then(cgroupEnded(1, 1))
      .then(deliverCgroupReportOne(P::cgroupReceipt(1, 1)))
      .expect(P::callAttemptOpen("c1") and P::settledThrough.get(1) == 0 and
        not(P::ticketEvents.exists(e => e.ticket == callRight and e.kind == "discharged")) and Agrees)
      .then(abortLaunch(callRight))
      .expect(not(P::callAttemptOpen("c1")) and P::settledThrough.get(1) == 2 and Agrees)

  run relayedReaperReportPreservesInsideRightTest =
    preForkStop
      .then(exCrashWith(false, Set()))
      .then(stopRequest)
      .then(confirmReaperDrained(1, 1))
      .then(endProcesses(1))
      .then(deliverDrainedReportOne({ inc: 1, generation: 1, request: 1, cutoff: 0 }))
      .expect(P::reportsDelivered != Set() and P::callAttemptOpen("c1") and P::settledThrough.get(1) == 0 and Agrees)

  run handoffRefusesUnconsumedTicketTest =
    init
      .then(acquire("d1"))
      .then(reserveLaunch(""))
      .then(handoffLaunch({ ...callRight, call: "" }).fail())

  run handoffRequiresChildIdentityTest =
    init
      .then(acquire("d1"))
      .then(reserveLaunch(""))
      .then(claimLaunch({ ...callRight, call: "" }))
      .then(handoffLaunchWithChild({ ...callRight, call: "" }, false).fail())

  run fenceDischargesConsumedTicketTest =
    preForkStop
      .then(stopRequest)
      .then(endProcesses(1))
      .then(fenceExecutor("d1", 1))
      .expect(P::closedLaunch.contains(callRight) and
        P::ticketEvents.exists(e => e.ticket == callRight and e.kind == "discharged" and
          log[e.seq - 1].kind == "calls_fenced") and Agrees)

  run fenceDischargesReaperBeforeHandoffTest =
    init
      .then(acquire("d1"))
      .then(reserveLaunch(""))
      .then(claimLaunch({ ...callRight, call: "" }))
      .then(stopRequest)
      .expect(P::usedGenerations == Set() and P::openRights(1, 1) != Set())
      .then(fenceExecutor("d1", 1))
      .expect(P::openRights(1, 1) == Set() and P::nextGeneration(2) == 1 and
        P::ticketEvents.exists(e => e.ticket == { ...callRight, call: "" } and e.kind == "discharged" and
          log[e.seq - 1].kind == "calls_fenced") and Agrees)

  run cloneWithReapedLeafClosesTicketTest =
    preForkStop
      .then(closeExecFailed(callRight, 2))
      .expect(P::closedLaunch.contains(callRight) and
        P::ticketEvents.exists(e => e.ticket == callRight and e.kind == "exec_failed" and e.leaf == 2) and
        not(oFinished("c1")) and Agrees)

  run standaloneFailedExecLeavesTicketOpenTest =
    preForkStop
      .expect(P::callAttemptOpen("c1"))
      .then(closeExecFailed(callRight, 0).fail())

  run instanceItselfIsNotAReapedLeafTest =
    preForkStop
      .expect(P::callAttemptOpen("c1"))
      .then(closeExecFailed(callRight, 1).fail())

  run firstGenerationStartsAtOneTest =
    init
      .then(acquire("d1"))
      .expect(P::gen.get(1) == 0 and P::nextGeneration(1) == 1 and P::nextGenerationAllowed(1))
      .then(reserveLaunch(""))
      .expect(P::reservedLaunch == Set({ ...callRight, call: "" }) and Agrees)

  run lostGenerationSelectsSuccessorTest =
    launchEndingToolInFirstGeneration
      .then(finishTurnThenLoseReaper)
      .then(processesLost(1))
      .expect(P::nextGeneration(1) == 2 and P::nextGenerationAllowed(1) and Agrees)
      .then(reserveLaunch(""))
      .expect(P::reservedLaunch.contains({ ...callRight, call: "", generation: 2 }) and Agrees)

  action openFirstReaper =
    init
      .then(acquire("d1"))
      .then(reserveLaunch(""))
      .then(claimLaunch({ ...callRight, call: "" }))
      .then(handoffLaunch({ ...callRight, call: "" }))

  run dischargedPathRefusesUnreportedToolTest =
    runHeldBeforeRelease
      .then(exStart)
      .expect(P::physicalLive.contains(callRight) and P::closedLaunch.contains(callRight) and
        P::reportsDelivered == Set() and P::nextGeneration(1) == 1 and Agrees)
      .then(reserveLaunchAt("", 2).fail())

  run dischargedGenerationLogAcceptsSuccessorTest =
    openFirstReaper
      .expect(P::nextGeneration(1) == 1 and not(P::generationLost(1)) and
        not(P::generationDrained(1)) and P::physicalLive == Set({ ...callRight, call: "" }))
      .then(reserveLaunchAt("", 2))
      .expect(P::gen.get(1) == 2 and P::NoToolLeftByDischargedGeneration and P::Inv and Agrees)
      .then(reserveLaunchAt(P::HELPER, 1).fail())

  run retiredUnstartedReaperAllowsThirdReservationTest =
    init
      .then(acquire("d1"))
      .then(reserveLaunch(""))
      .then(stopReaperGroup)
      .then(reserveLaunch(""))
      .then(claimLaunch({ ...callRight, call: "", generation: 2, instance: 2 }))
      .then(handoffLaunch({ ...callRight, call: "", generation: 2, instance: 2 }))
      .then(clientSend("u1"))
      .then(gwCommit("u1"))
      .then(startTurn("d1"))
      .then(replyWith("d1", Set("c1")))
      .then(sendRun("d1", "c1"))
      .then(exRun(firstRun))
      .expect(P::lastReserve.get(1) == 3 and oStartedIn("c1") and P::Inv and Agrees)

  run helperCannotForkAfterGenerationReportedTest =
    openFirstReaper
      .then(reserveLaunch(P::HELPER))
      .then(claimLaunch({ ...callRight, call: P::HELPER }))
      .then(stopRequest)
      .then(endProcesses(1))
      .expect(P::Inv and Agrees and P::launchOpen({ ...callRight, call: P::HELPER }))
      .then(handoffLaunch({ ...callRight, call: P::HELPER }).fail())

  run helperCanForkAfterCgroupReportTest =
    openFirstReaper
      .then(reserveLaunch(P::HELPER))
      .then(claimLaunch({ ...callRight, call: P::HELPER }))
      .then(stopRequest)
      .then(cgroupRetired(1, 1))
      .then(confirmDrained(1, 1))
      .then(cgroupKill(1, 1))
      .then(cgroupObserveEmpty(1, 1))
      .then(cgroupEnded(1, 1))
      .then(deliverCgroupReportOne(P::cgroupReceipt(1, 1)))
      .expect(P::Inv and Agrees and P::reaperAlive.get(1) and
        P::launchOpen({ ...callRight, call: P::HELPER }) and not(P::exitEvidence))
      .then(handoffLaunch({ ...callRight, call: P::HELPER }))
      .expect(P::physicalLive.contains({ ...callRight, call: P::HELPER }) and
        P::closedLaunch.contains({ ...callRight, call: P::HELPER }) and not(P::exitEvidence) and P::Inv and Agrees)

  action bookReaper(i: int, g: int): bool =
    reserveLaunch("")
      .then(claimLaunch({ call: "", inc: i, generation: g, instance: 1 }))
      .then(handoffLaunch({ call: "", inc: i, generation: g, instance: 1 }))

  action replaceIdleReaper(i: int, g: int): bool =
    confirmReaperDrained(i, 0)
      .then(endIdleGeneration(i))
      .then(deliverDrainedReportOne({ inc: i, generation: g, request: 0, cutoff: P::cutoffOf(i, g) }))
      .then(bookReaper(i, g + 1))

  action reportForOverlappingStop(i: int, k: int): bool =
    deliverDrainedReportOne(P::reaperReceipt(i, k))
      .then(deliverReportOne(P::reaperReceipt(i, k)))
      .then(cgroupRetired(i, k))
      .then(confirmDrained(i, k))
      .then(cgroupKill(i, k))
      .then(cgroupObserveEmpty(i, k))
      .then(cgroupEnded(i, k))
      .then(deliverCgroupReportOne(P::cgroupReceipt(i, k)))

  action drainForOverlappingStops(i: int): bool =
    confirmReaperDrained(i, 1)
      .then(confirmReaperDrained(i, 2))
      .then(endProcesses(i))
      .then(reportForOverlappingStop(i, 1))
      .then(reportForOverlappingStop(i, 2))
      .then(fenceExecutor("d2", i))

  action overlappingStopReportPrefix =
    openFirstReaper
      .then(replaceIdleReaper(1, 1))
      .then(clientSend("u1"))
      .then(gwCommit("u1"))
      .then(startTurn("d1"))
      .then(replyWith("d1", Set("c1")))
      .then(sendRun("d1", "c1"))
      .then(exRun(firstRun))
      .then(exStart)
      .then(procExit("c1"))
      .then(exCollect("c1"))
      .then(replyWith("d1", Set()))
      .then(compact("d1"))
      .then(confirmReaperDrained(1, 0))
      .then(endIdleGeneration(1))
      .then(deliverDrainedReportOne({ inc: 1, generation: 2, request: 0, cutoff: P::cutoffOf(1, 2) }))
      .then(clientSend("u2"))
      .then(gwCommit("u2"))
      .then(startTurn("d1"))
      .then(replyWith("d1", Set("c2")))
      .then(sendModel("d1", "a1"))
      .then(sendRun("d1", "c2"))

  run duplicateReportsCommitOneRowPerChallengeTest =
    overlappingStopReportPrefix
      .then(exRun({ ...firstRun, call: "c2" }))
      .then(exCrashWith(false, Set()))
      .then(gwCancel)
      .then(applyCancel("d1"))
      .then(bookReaper(2, 1))
      .then(replaceIdleReaper(2, 1))
      .then(pause("d1"))
      .then(acquire("d2"))
      .then(exCrashWith(false, Set()))
      .then(resendReconcile("d2"))
      .then(exReconcile({ kind: "reconcile", call: "", calls: Set("c2"), epoch: 2, driver: "d2" }))
      .then(markMayHaveRun("d2"))
      .then(bookReaper(3, 1))
      .then(replaceIdleReaper(3, 1))
      .then(stopRequest)
      .then(stopRequest)
      .then(finishStoppedAttempt("d2", "a1", 1, true, false))
      .then(drainForOverlappingStops(1))
      .then(drainForOverlappingStops(2))
      .then(drainForOverlappingStops(3))
      .then(childrenComplete)
      .then(tryComplete("d2"))
      .then(completeStop("d2", 1))
      .then(tryComplete("d2"))
      .then(completeStop("d2", 2))
      .expect(countIn(log, r => r.kind == "processes_ended" and r.request != 0 and r.instance == 0) == 6 and
        P::pendingStops == Set() and P::Inv and Agrees)

  run refusesLegacyBeforeChallengedDeliveryTest =
    preForkStop
      .then(stopRequest)
      .then(confirmReaperDrained(1, 1))
      .then(endProcesses(1))
      .then(deliverReportOne(P::reaperReceipt(1, 1)).fail())

  run noCallReservationWithoutRecordedGenerationTest =
    queuedRunBeforeReservation
      .then(reserveLaunch("c1").fail())

  run claimRefusesPriorIncarnationReaperTest =
    queuedRunBeforeReservation
      .then(reserveLaunch(""))
      .then(exCrashWith(false, Set()))
      .then(claimLaunch({ ...callRight, call: "" }).fail())

  run insideRightNeedsHandedOffReaperTest =
    queuedRunBeforeReservation
      .then(reserveLaunch(""))
      .then(reserveLaunch("c1"))
      .then(claimLaunch(callRight).fail())

  run replayReceiptRefusesPriorIncarnationTest =
    queuedRunBeforeReservation
      .then(reserveLaunch(""))
      .then(exCrashWith(false, Set()))
      .then(dupReserveLaunch({ ...callRight, call: "" }).fail())

  run receiptRechecksCallWorkspaceAfterLeaseExpiresTest =
    reservedProofPrefix
      .then(pause("d1"))
      .then(dupReserveLaunch(callRight))
      .then(dupReserveLaunch(callRight))
      .expect(P::lastReserve.get(1) == 2 and not(P::leaseLive) and P::dupLaunch == Set(callRight) and Agrees)
      .then(dupReserveLaunchWithWorkspace(callRight, false).fail())

  run firstRunRecordsReaperBeforeCallTest =
    runHeldBeforeRelease
      .expect(P::closedLaunch.contains({ ...callRight, call: "" }) and P::callAttemptOpen("c1") and
        log[log.length() - 3].kind == "launch_reserved" and log[log.length() - 3].call == "" and
        log[log.length() - 2].kind == "launch_reserved" and log[log.length() - 2].call == "c1" and Agrees)

  run firstRunCrashRecordsReaperBeforeCallTest =
    queuedRunBeforeReservation
      .then(exRunCrash(firstRun, Set()))
      .expect(P::closedLaunch.contains({ ...callRight, call: "" }) and P::callAttemptOpen("c1") and
        log[log.length() - 2].kind == "launch_reserved" and log[log.length() - 2].call == "" and
        log[log.length() - 1].kind == "launch_reserved" and log[log.length() - 1].call == "c1" and Agrees)

  // The follower collects the gate's not_started, and the proof closes no consumed right: the
  // right stays open until the fence of its incarnation.
  run followerKeepsConsumedRightWhenCollectingTest =
    queuedRunBeforeReservation
      .then(exRunCrash(firstRun, Set()))
      .then(toolwrapGateClosed("c1"))
      .expect(P::callAttemptOpen("c1"))
      .then(exCollect("c1"))
      .expect(P::callAttemptOpen("c1") and oStatuses("c1") == Set("not_started") and Agrees)
      .then(stopRequest)
      .then(fenceExecutor("d1", 1))
      .expect(not(P::callAttemptOpen("c1")) and oStatuses("c1") == Set("not_started") and P::exitEvidence and Agrees)

  run idleDrainSelectsSuccessorOnlyAfterDeliveryTest =
    openFirstReaper
      .then(confirmReaperDrained(1, 0))
      .then(endIdleGeneration(1))
      .expect(P::nextGeneration(1) == 1 and not(P::canSpawn(1)))
      .then(deliverDrainedReportOne({ inc: 1, generation: 1, request: 0, cutoff: 0 }))
      .expect(P::nextGeneration(1) == 2 and P::generationDrained(1) and P::lost == Set() and Agrees)

  run drainedCachedGenerationRefusesCallReservationTest =
    openFirstReaper
      .then(confirmReaperDrained(1, 0))
      .then(endIdleGeneration(1))
      .then(deliverDrainedReportOne({ inc: 1, generation: 1, request: 0, cutoff: 0 }))
      .then(clientSend("u1"))
      .then(gwCommit("u1"))
      .then(startTurn("d1"))
      .then(replyWith("d1", Set("c1")))
      .expect(P::leaseLive and P::reservableCall("c1") and P::canSpawn(1))
      .then(reserveLaunch("c1").fail())

  run stopSupersedesIdleDrainTest =
    openFirstReaper
      .then(confirmReaperDrained(1, 0))
      .then(endIdleGeneration(1))
      .then(stopRequest)
      .expect(P::reaperDrains == Set() and P::nextGeneration(1) == 1 and Agrees)
      .then(deliverDrainedReportOne({ inc: 1, generation: 1, request: 0, cutoff: 0 }).fail())

  run clonedHelperCanCloseOnEmptyLeafTest =
    init
      .then(acquire("d1"))
      .then(reserveLaunch(""))
      .then(claimLaunch({ ...callRight, call: "" }))
      .then(handoffLaunch({ ...callRight, call: "" }))
      .then(reserveLaunch(P::HELPER))
      .then(claimLaunch({ ...callRight, call: P::HELPER }))
      .then(closeExecFailed({ ...callRight, call: P::HELPER }, 2))
      .expect(P::closedLaunch.contains({ ...callRight, call: P::HELPER }) and Agrees)
}

// The module of the sampled runs: the witnesses, the holds again on Quint's evaluator, and the
// planted faults' searches. They need no log, which made the witness run cost 1.6 times as much.
module agentsessionSim {
  import bounds.* from "./bounds"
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
  val NoTurnFromInputAfterStop = P::NoTurnFromInputAfterStop
  val NoLiveProcessAtStopComplete = P::NoLiveProcessAtStopComplete
  val NoStartInRetiredInstance = P::NoStartInRetiredInstance
  val GenerationAdmissionFollowsEvidence = P::GenerationAdmissionFollowsEvidence
  val NoToolLeftByDischargedGeneration = P::NoToolLeftByDischargedGeneration
  val NoUnticketedFork = P::NoUnticketedFork
  val NoLaunchAfterSeal = P::NoLaunchAfterSeal
  val NoUnchallengedDrain = P::NoUnchallengedDrain
  val EmptyAfterChallenge = P::EmptyAfterChallenge
  val FenceClosesOpenCalls = P::FenceClosesOpenCalls
  val ChargesOnce = P::ChargesOnce
  val EndsTurnAfterAllResults = P::EndsTurnAfterAllResults
  val duplicateAcknowledged = P::duplicateAcknowledged
  val staleDriverActive = P::staleDriverActive
  val attachedAfterReconcile = P::attachedAfterReconcile
  val mayHaveRunMarked = P::mayHaveRunMarked
  val checkpointCoversCall = P::checkpointCoversCall
  val cancelKilledRunning = P::cancelKilledRunning
  val attachedWhileStarting = P::attachedWhileStarting
  val launchRightOpen = P::launchRightOpen
  val drainChallenged = P::drainChallenged
  val notStartedReported = P::notStartedReported
  val continuedAfterStop = P::continuedAfterStop
  val stopCompletedAfterFence = P::stopCompletedAfterFence
  val startedThenCancelledByStop = P::startedThenCancelledByStop
  val refusedThenCompleted = P::refusedThenCompleted
  val fenceClosedOpenCall = P::fenceClosedOpenCall
  val twoCyclesOnOneExecutor = P::twoCyclesOnOneExecutor
}

// The module TLC searches, with each branch once. ViewSym counts a state and its swap of the two
// drivers as one: no definition of protocol names a driver, and every property quantifies over
// them.
module agentsessionTlc {
  import bounds.* from "./bounds"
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
  val NoTurnFromInputAfterStop = P::NoTurnFromInputAfterStop
  val NoLiveProcessAtStopComplete = P::NoLiveProcessAtStopComplete
  val NoStartInRetiredInstance = P::NoStartInRetiredInstance
  val GenerationAdmissionFollowsEvidence = P::GenerationAdmissionFollowsEvidence
  val NoToolLeftByDischargedGeneration = P::NoToolLeftByDischargedGeneration
  val NoUnticketedFork = P::NoUnticketedFork
  val NoLaunchAfterSeal = P::NoLaunchAfterSeal
  val NoUnchallengedDrain = P::NoUnchallengedDrain
  val EmptyAfterChallenge = P::EmptyAfterChallenge
  val FenceClosesOpenCalls = P::FenceClosesOpenCalls
  val ChargesOnce = P::ChargesOnce
  val duplicateAcknowledged = P::duplicateAcknowledged
  val staleDriverActive = P::staleDriverActive
  val attachedAfterReconcile = P::attachedAfterReconcile
  val mayHaveRunMarked = P::mayHaveRunMarked
  val checkpointCoversCall = P::checkpointCoversCall
  val cancelKilledRunning = P::cancelKilledRunning
  val attachedWhileStarting = P::attachedWhileStarting
  val launchRightOpen = P::launchRightOpen
  val drainChallenged = P::drainChallenged
  val notStartedReported = P::notStartedReported
  val continuedAfterStop = P::continuedAfterStop
  val stopCompletedAfterFence = P::stopCompletedAfterFence
  val startedThenCancelledByStop = P::startedThenCancelledByStop
  val refusedThenCompleted = P::refusedThenCompleted
  val fenceClosedOpenCall = P::fenceClosedOpenCall
  val twoCyclesOnOneExecutor = P::twoCyclesOnOneExecutor

  pure def swap(d: str): str = if (d == "d1") "d2" else if (d == "d2") "d1" else d

  val View = (
    (P::pending, P::toAck, P::acked, P::sends, P::cancelSent, P::leaseEpoch, P::leaseLive),
    (P::drvEpoch, P::drvPhase, P::drvSent, P::drvKilled, P::drvMissing),
    (P::inbox, P::busyCall, P::busyEpoch, P::newest, P::records, P::keptProofs),
    (P::inputs, P::unseen, P::turns, P::turnOver, P::cancelAsked, P::cancelledTurns),
    (P::planTurn, P::replyNo, P::plannedBefore, P::doneBefore, P::plans),
    (P::startEpoch, P::startCancelled, P::results, P::statuses, P::maxEpoch, P::unfenced, P::unreachableSettled),
    (P::checkpointed, P::coveredReplies, P::coveredResults, P::crashes),
    (P::reconciledAt, P::starts, P::startedAfterOutcome, P::startedAfterNewer, P::startedAfterCancel, P::dupSeen,
     (P::pendingStops, P::stopCount, P::stopCut, P::childrenDone, P::completing),
     (P::waitingInputs, P::stopInputs, P::settlingInputs, P::settledInputs, P::consumedInputs, P::retryNeeded),
     (P::refusedBefore, P::completedAfterRefusal, P::stoppedOnce, P::continuedAfterCompletion, P::badTurnAfterCut, P::stopCancelledTurns, P::completedWithFence, P::fenceClosedCalls, P::oldReportRedelivered),
     (P::sentAttempts, P::pendingAttempts, P::modelCharges, P::badModelAfterStop),
     (P::currentInc, P::gen, P::reaperAlive, P::lastStart, P::usedGenerations, P::lost),
     (P::reportsSent, P::reportsDelivered, P::fenced, P::callInc, P::callGeneration, P::callInstance, P::physicalLive),
     (P::instance, P::retired, P::retirements, P::cgroupKilled, P::cgroupEmpty, P::cgroupSent, P::cgroupAccepted, P::badStopComplete, P::badRetiredStart),
     (P::reservedLaunch, P::claimedLaunch, P::closedLaunch, P::dupLaunch, P::badLaunch, P::badDrain, P::drainIssued),
     (P::lastReserve, P::drainCovers, P::settledThrough, P::settledBasis, P::rowSeq, P::genStarts,
      P::ticketEvents, P::reaperDrains, P::drainedGenerations)),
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
    (P::inbox.map(m => { ...m, driver: swap(m.driver) }), P::busyCall, P::busyEpoch, P::newest, P::records, P::keptProofs),
    View._4, View._5, View._6, View._7, View._8,
  )

  val ViewSym = Set(View, Swapped)
}
