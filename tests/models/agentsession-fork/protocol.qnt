module protocol {
  const DRIVERS: Set[str]
  const MAX_INPUTS: int
  const MAX_CALLS: int
  const MAX_CHILDREN: int
  const MAX_FORKS: int
  const MAX_REWINDS: int
  const MAX_CRASHES: int
  const TRACE_PARENT: bool

  // Copies can wait through multiple cuts but only the final delivery can start a turn.
  val TURNS = 0.to(MAX_INPUTS)
  val MAX_DELIVERIES = MAX_INPUTS * (1 + MAX_REWINDS)
  val INPUT_SLOTS = 0.to(MAX_DELIVERIES)
  val REQUEST_SLOTS = 0.to(MAX_REWINDS)
  // Open, deliveries/copies, three events per turn, two executor records per call,
  // the child's task start, and up to eight request/stop/gap/checkpoint events per cut.
  val MAX_SEQ = 1 + MAX_INPUTS * (1 + MAX_REWINDS) + 3 * MAX_INPUTS + 2 * MAX_CALLS + MAX_CHILDREN + 8 * MAX_REWINDS
  val SEQS = 0.to(MAX_SEQ)
  val EPOCHS = 0.to(DRIVERS.size() + MAX_CRASHES)
  pure val SOURCES = Set("prompt", "submit", "envoy", "dispatch", "child_end")
  pure val KINDS = Set("", "open", "input", "rewind_requested", "rewind", "workspace_set", "turn_started", "model_reply", "cancel_applied", "turn_ended", "tool_started", "tool_result", "fork", "close_requested", "session_ended")
  type Event = { kind: str }
  pure def event(kind: str): Event = { kind: kind }
  val EMPTY_LOG = SEQS.mapBy(_ => event(""))

  var pLog: int -> Event
  var workspaces: Set[int]
  var fLog: int -> Event
  var kLog: int -> Event
  var pHead: int
  var firstCut: int
  var firstTo: int
  var firstExtra: Set[int]
  var newestCut: int
  var newestExtra: Set[int]
  var newestCutTurn: int
  var gaps: Set[int]
  var forkSeq: int
  var forkPrefix: Set[int]
  var childParentSeq: int
  var childHead: int
  var childPublished: bool
  var childClosed: bool
  var childEnded: bool
  var outbox: bool
  var closeOwed: bool
  var missedClose: bool

  var originals: int
  var lastOriginal: int
  var inputCount: int
  var inputSeq: int -> int
  var pendingSlots: Set[int]
  var activeSlots: Set[int]
  var sources: int -> str
  var originalSeq: int -> int
  var previousSeq: int -> int
  var listed: int -> int
  var lateInput: bool

  var turns: int
  var turnStatus: int -> str
  var turnEventSeqs: int -> Set[int]
  var running: int
  var replied: bool
  var stopping: bool
  var cancelled: bool
  var callTurn: int
  var callStatus: str
  var runEpoch: int
  var afterRequestStart: bool
  var afterCutTurn: bool
  var cutUnsafe: bool

  var requests: int
  var rewindQueue: Set[int]
  var requestSeq: int -> int
  var targets: int -> int
  var cutOpenTurn: int -> int
  var completed: Set[int]
  var rewritten: bool
  var newestCleared: Set[int]
  var newestCopies: Set[int]
  var lastRequest: int
  var newestTo: int
  var newestCoversTo: int
  var retryAfterCrash: bool

  var holder: str
  var leaseEpoch: int
  var leaseLive: bool
  var crashes: int
  var forkedMidTurn: bool
  var rewoundWhileRunning: bool
  var rewoundInsideRunningTurn: bool
  var rewoundToAbandoned: bool
  var inputRefusedDuringRewind: bool
  val childClosedByRewind = childClosed
  val lease = leaseLive and holder != ""
  val hasRoom = pHead < MAX_SEQ
  val canAskInput = originals < MAX_INPUTS
  val admitsDelivery = pendingRewinds == Set()
  def point(s: int): bool = s > 0 and s <= pHead and not(gaps.contains(s))
  def interval(lo: int, hi: int): Set[int] = SEQS.filter(i => lo < i and i <= hi)
  def kind(s: int): str = pLog.get(s).kind

  // Rewinds can create at most one copy per outstanding delivery. Index input
  // accounting by delivery slot, not by every possible event sequence number.
  val acknowledged = INPUT_SLOTS.filter(i => i > 0 and i <= inputCount)
  val pendingInputs = pendingSlots.map(i => inputSeq.get(i))
  val pendingRewinds = rewindQueue.map(i => requestSeq.get(i))
  def requestSlot(seq: int): int = if (seq == requestSeq.get(1)) 1 else 2

  // Ordinary appends extend the last physical segment. Only a checkpoint creates a
  // new edge, so the two cuts determine the immutable line at every committed point.
  def beforeSecond(s: int, extra: Set[int]): Set[int] =
    if (firstCut == 0 or s < firstCut) interval(1, s)
    else interval(1, firstTo).union(extra).union(interval(firstCut, s))

  def historyAt(s: int, extra1: Set[int], extra2: Set[int]): Set[int] =
    if (newestCut == firstCut or s < newestCut) beforeSecond(s, extra1)
    else beforeSecond(newestTo, extra1).union(extra2).union(interval(newestCut, s))

  def lineAt(s: int): Set[int] = historyAt(s, Set(), Set())
  def treeAt(s: int): Set[int] = historyAt(s, firstExtra, newestExtra)
  val stoppedTurn = if (newestCutTurn == 0) Set() else turnEventSeqs.get(newestCutTurn)

  action init = all {
    pLog' = if (TRACE_PARENT) EMPTY_LOG.set(1, event("open")) else EMPTY_LOG,
    workspaces' = Set(), fLog' = EMPTY_LOG, kLog' = 0.to(3).mapBy(_ => event("")), pHead' = 1,
    firstCut' = 0, firstTo' = 0, firstExtra' = Set(), newestCut' = 0,
    newestExtra' = Set(), newestCutTurn' = 0, gaps' = Set(),
    forkSeq' = 0, forkPrefix' = Set(), childParentSeq' = 0, childHead' = 0, childPublished' = false,
    childClosed' = false, childEnded' = false, outbox' = false, closeOwed' = false, missedClose' = false,
    originals' = 0, lastOriginal' = 0, inputCount' = 0, pendingSlots' = Set(), activeSlots' = Set(),
    inputSeq' = INPUT_SLOTS.mapBy(_ => 0), sources' = INPUT_SLOTS.mapBy(_ => ""),
    originalSeq' = INPUT_SLOTS.mapBy(_ => 0), previousSeq' = INPUT_SLOTS.mapBy(_ => 0),
    listed' = INPUT_SLOTS.mapBy(_ => 0), lateInput' = false,
    turns' = 0, turnStatus' = TURNS.mapBy(_ => "none"), turnEventSeqs' = TURNS.mapBy(_ => Set()), running' = 0,
    replied' = false, stopping' = false, cancelled' = false, callTurn' = 0, callStatus' = "none",
    runEpoch' = 0, afterRequestStart' = false, afterCutTurn' = false, cutUnsafe' = false,
    requests' = 0, rewindQueue' = Set(), requestSeq' = REQUEST_SLOTS.mapBy(_ => 0),
    targets' = REQUEST_SLOTS.mapBy(_ => 0), cutOpenTurn' = REQUEST_SLOTS.mapBy(_ => 0),
    completed' = Set(), rewritten' = false, lastRequest' = 0, newestTo' = 0, newestCoversTo' = 0,
    newestCleared' = Set(), newestCopies' = Set(),
    retryAfterCrash' = false, holder' = "", leaseEpoch' = 0, leaseLive' = false, crashes' = 0,
    forkedMidTurn' = false, rewoundWhileRunning' = false, rewoundInsideRunningTurn' = false,
    rewoundToAbandoned' = false, inputRefusedDuringRewind' = false,
  }

  action keepLine = all { pHead' = pHead, pLog' = pLog, workspaces' = workspaces }
  action keepTurnEvidence = all {
    turnEventSeqs' = turnEventSeqs, afterCutTurn' = afterCutTurn,
  }
  action keepFork = all { fLog' = fLog, forkSeq' = forkSeq, forkPrefix' = forkPrefix, forkedMidTurn' = forkedMidTurn }
  action keepChildState = all {
    kLog' = kLog, childParentSeq' = childParentSeq, childHead' = childHead,
    childClosed' = childClosed, childEnded' = childEnded,
    outbox' = outbox, closeOwed' = closeOwed, missedClose' = missedClose,
  }
  action keepChild = all { keepChildState, childPublished' = childPublished }
  action keepInputRecords = all {
    originals' = originals, lastOriginal' = lastOriginal, inputCount' = inputCount,
    inputSeq' = inputSeq, sources' = sources, originalSeq' = originalSeq, previousSeq' = previousSeq,
  }
  action keepInputAudit = lateInput' = lateInput
  action keepInputs = all {
    keepInputRecords, keepInputAudit, pendingSlots' = pendingSlots, activeSlots' = activeSlots,
    listed' = listed,
  }
  action keepTurn = all {
    turns' = turns, turnStatus' = turnStatus, running' = running, replied' = replied,
    stopping' = stopping, cancelled' = cancelled,
  }
  action keepCall = all {
    callTurn' = callTurn, callStatus' = callStatus, runEpoch' = runEpoch,
    afterRequestStart' = afterRequestStart,
  }
  action keepCut = all {
    gaps' = gaps, cutUnsafe' = cutUnsafe,
    firstCut' = firstCut, firstTo' = firstTo, firstExtra' = firstExtra,
    newestCut' = newestCut, newestExtra' = newestExtra, newestCutTurn' = newestCutTurn,
    completed' = completed, rewritten' = rewritten, lastRequest' = lastRequest,
    newestCleared' = newestCleared, newestCopies' = newestCopies,
    newestTo' = newestTo, newestCoversTo' = newestCoversTo,
  }
  action keepQueue = all {
    requests' = requests, rewindQueue' = rewindQueue, requestSeq' = requestSeq,
    targets' = targets, cutOpenTurn' = cutOpenTurn,
  }
  action keepLease = all { holder' = holder, leaseLive' = leaseLive, leaseEpoch' = leaseEpoch, crashes' = crashes }
  action keepWitnesses = all {
    rewoundWhileRunning' = rewoundWhileRunning, rewoundInsideRunningTurn' = rewoundInsideRunningTurn,
    rewoundToAbandoned' = rewoundToAbandoned, inputRefusedDuringRewind' = inputRefusedDuringRewind,
  }
  action keepRecovery = all { keepCut, keepQueue, retryAfterCrash' = retryAfterCrash, keepWitnesses }
  action keepLog = all { keepLine, keepTurnEvidence, keepFork, keepInputs, keepChild }

  action extendLine(entry: str): bool = all {
    pHead' = pHead + 1,
    pLog' = if (TRACE_PARENT) pLog.set(pHead + 1, event(entry)) else pLog,
    workspaces' = if (entry == "workspace_set") workspaces.union(Set(pHead + 1)) else workspaces,
  }

  action extendTurn(turn: int): bool = all {
    turnEventSeqs' = turnEventSeqs.set(turn, turnEventSeqs.get(turn).union(Set(pHead + 1))),
    afterCutTurn' = (afterCutTurn or (cutUnsafe and stopping)),
  }

  action keepDuringTurn = all { keepFork, keepChild, keepLease, keepRecovery }

  action gwInputFrom(source: str): bool = all {
    hasRoom,
    admitsDelivery,
    inputCount < MAX_DELIVERIES,
    canAskInput and (source != "child_end" or (childEnded and not(childPublished))),
    extendLine("input"), keepTurnEvidence, keepChildState, keepFork, keepTurn, keepCall, keepLease, keepRecovery,
    keepInputAudit, activeSlots' = activeSlots,
    val i = pHead + 1
    val slot = inputCount + 1
    all {
      originals' = originals + 1, lastOriginal' = i, childPublished' = (childPublished or source == "child_end"),
      pendingSlots' = pendingSlots.union(Set(slot)), inputCount' = slot,
      inputSeq' = inputSeq.set(slot, i), sources' = sources.set(slot, source),
      originalSeq' = originalSeq.set(slot, i), previousSeq' = previousSeq.set(slot, 0),
      listed' = listed.set(slot, 0),
    },
  }

  action gwInput = {
    nondet source = oneOf(SOURCES)
    gwInputFrom(source)
  }

  action refuseInput = all {
    not(admitsDelivery), canAskInput, not(inputRefusedDuringRewind),
    keepLog, keepTurn, keepCall, keepLease, keepCut, keepQueue,
    retryAfterCrash' = retryAfterCrash, inputRefusedDuringRewind' = true,
    rewoundWhileRunning' = rewoundWhileRunning, rewoundInsideRunningTurn' = rewoundInsideRunningTurn,
    rewoundToAbandoned' = rewoundToAbandoned,
  }

  action gwRewindTo(target: int): bool = all {
    point(target), requests < MAX_REWINDS, hasRoom,
    extendLine("rewind_requested"), keepFork, keepChild, keepInputs, keepCall, keepLease, keepCut, keepWitnesses,
    retryAfterCrash' = retryAfterCrash, turns' = turns, turnStatus' = turnStatus,
    running' = running, replied' = replied, cancelled' = cancelled, stopping' = (running != 0),
    keepTurnEvidence,
    val at = pHead + 1
    all {
      requests' = requests + 1, rewindQueue' = rewindQueue.union(Set(requests + 1)),
      requestSeq' = requestSeq.set(requests + 1, at),
      targets' = targets.set(requests + 1, target), cutOpenTurn' = cutOpenTurn.set(requests + 1, running),
    },
  }

  action gwRewind = {
    nondet target = oneOf(SEQS.filter(point))
    gwRewindTo(target)
  }

  action gwFork = {
    nondet s = oneOf(SEQS.filter(i => point(i) and i < MAX_SEQ))
    all {
      MAX_FORKS > 0, forkSeq == 0,
      keepLine, keepTurnEvidence, keepChild, keepInputs, keepTurn, keepCall, keepLease, keepRecovery,
      forkSeq' = s, forkPrefix' = treeAt(s),
      fLog' = fLog.set(s + 1, event("fork")), forkedMidTurn' = (running != 0),
    }
  }

  action acquire = {
    nondet d = oneOf(DRIVERS)
    all {
      not(leaseLive), leaseEpoch < DRIVERS.size() + MAX_CRASHES,
      keepLog, keepTurn, keepCall, keepRecovery,
      holder' = d, leaseEpoch' = leaseEpoch + 1, leaseLive' = true, crashes' = crashes,
    }
  }

  action pause = all {
    lease,
    keepLog, keepTurn, keepCall, keepRecovery,
    holder' = holder, leaseEpoch' = leaseEpoch, leaseLive' = false, crashes' = crashes,
  }

  action driverCrash = all {
    lease, crashes < MAX_CRASHES,
    keepLog, keepTurn, keepCall, keepCut, keepQueue, keepWitnesses,
    crashes' = crashes + 1, holder' = "", leaseLive' = false, leaseEpoch' = leaseEpoch,
    retryAfterCrash' = (lastRequest != 0),
  }

  action startTurn = all {
    lease, hasRoom, pendingRewinds == Set(), running == 0,
    turns < MAX_INPUTS, pendingSlots != Set(),
    keepDuringTurn, keepCall, keepInputRecords, keepInputAudit, listed' = listed,
    extendLine("turn_started"), extendTurn(turns + 1),
    activeSlots' = pendingSlots, pendingSlots' = Set(),
    running' = turns + 1, turns' = turns + 1, turnStatus' = turnStatus.set(turns + 1, "open"),
    replied' = false, stopping' = false, cancelled' = false,
  }

  action reply = {
    nondet tool = oneOf(Set(false, true))
    all {
      lease, hasRoom, running != 0, not(stopping), not(replied),
      not(tool) or (MAX_CALLS > 0 and callStatus == "none"),
      keepDuringTurn, keepInputs, extendLine("model_reply"), extendTurn(running),
      turns' = turns, turnStatus' = turnStatus, running' = running,
      stopping' = stopping, cancelled' = cancelled, replied' = true,
      callTurn' = if (tool) running else callTurn,
      callStatus' = if (tool) "planned" else callStatus,
      runEpoch' = runEpoch, afterRequestStart' = afterRequestStart,
    }
  }

  action sendRun = all {
    lease, running != 0, not(stopping), callTurn == running, callStatus == "planned",
    runEpoch != leaseEpoch,
    keepLog, keepTurn, keepLease, keepRecovery,
    callTurn' = callTurn, callStatus' = callStatus, afterRequestStart' = afterRequestStart,
    runEpoch' = leaseEpoch,
  }

  action executorRun = all {
    lease, hasRoom, runEpoch == leaseEpoch, callStatus == "planned", callTurn == running,
    not(cancelled) and pendingRewinds == Set(),
    keepDuringTurn, keepInputs, keepTurn, extendLine("tool_started"), extendTurn(running),
    callTurn' = callTurn, callStatus' = "running", runEpoch' = runEpoch,
    afterRequestStart' = (afterRequestStart or pendingRewinds != Set()),
  }

  action applyCancel = all {
    lease, hasRoom, running != 0, stopping, not(cancelled),
    keepDuringTurn, keepInputs, keepCall, extendLine("cancel_applied"), extendTurn(running),
    turns' = turns, turnStatus' = turnStatus, running' = running, replied' = replied,
    stopping' = stopping, cancelled' = true,
  }

  action kill = all {
    lease, callStatus == "running", cancelled, callTurn == running,
    exitCall,
  }

  action exit = all {
    callStatus == "running",
    exitCall,
  }

  action exitCall = all {
    keepLog, keepTurn, keepLease, keepRecovery,
    callTurn' = callTurn, callStatus' = "exited", runEpoch' = runEpoch,
    afterRequestStart' = afterRequestStart,
  }

  action appendResult = all {
    hasRoom, callStatus == "exited",
    keepDuringTurn, keepInputs, keepTurn, extendLine("tool_result"), extendTurn(callTurn),
    callTurn' = callTurn, callStatus' = "finished", runEpoch' = runEpoch,
    afterRequestStart' = afterRequestStart,
  }

  def listInputs(ids: Set[int]): int -> int =
    INPUT_SLOTS.mapBy(i => listed.get(i) + (if (ids.contains(i)) 1 else 0))

  action endTurn = all {
    lease, hasRoom, running != 0,
    if (stopping) cancelled else replied,
    callTurn != running or callStatus == "finished" or (cancelled and callStatus == "planned"),
    keepDuringTurn, keepInputRecords, keepInputAudit, extendLine("turn_ended"), extendTurn(running),
    listed' = listInputs(activeSlots), activeSlots' = Set(), pendingSlots' = pendingSlots,
    turns' = turns, replied' = replied, running' = 0, stopping' = false, cancelled' = false,
    turnStatus' = turnStatus.set(running, "ended"),
    callTurn' = callTurn, runEpoch' = runEpoch, afterRequestStart' = afterRequestStart,
    callStatus' = if (cancelled and callStatus == "planned") "cancelled" else callStatus,
  }

  pure def taskWriteAllowed(writer: int, current: int, live: bool): bool =
    writer == current and live

  type TaskRecords = { created: bool, delivered: bool }
  pure val noTask = { created: false, delivered: false }
  pure val createdTask = { created: true, delivered: false }

  pure def createTask(records: TaskRecords, writer: int, current: int, live: bool): TaskRecords =
    if (not(records.created) and taskWriteAllowed(writer, current, live)) createdTask else records

  pure def deliverTask(records: TaskRecords, writer: int, current: int, live: bool): TaskRecords =
    if (records.created and taskWriteAllowed(writer, current, live))
      { created: true, delivered: true }
    else records

  // A task call is distinct from the bounded executor call. It is started by the driver;
  // K's parentSeq is the resulting tool_started, not the reply that requested the task.
  action startChild = all {
    lease, hasRoom, MAX_CHILDREN > 0, childParentSeq == 0,
    deliverTask(createTask(noTask, leaseEpoch, leaseEpoch, leaseLive), leaseEpoch, leaseEpoch, leaseLive).delivered,
    running != 0, not(stopping), pendingRewinds == Set(),
    keepFork, keepInputs, keepTurn, keepLease, keepRecovery,
    callTurn' = callTurn, callStatus' = callStatus, runEpoch' = runEpoch,
    afterRequestStart' = (afterRequestStart or pendingRewinds != Set()),
    extendLine("tool_started"), extendTurn(running),
    childParentSeq' = pHead + 1, kLog' = kLog.set(1, event("input")), childHead' = 1,
    childClosed' = childClosed, childEnded' = childEnded, childPublished' = childPublished,
    outbox' = outbox, closeOwed' = closeOwed, missedClose' = missedClose,
  }

  action endChild = all {
    childParentSeq != 0, not(childEnded),
    keepLine, keepTurnEvidence, keepFork, keepInputs, keepTurn, keepCall, keepLease, keepRecovery,
    childParentSeq' = childParentSeq, childPublished' = childPublished, childClosed' = childClosed,
    outbox' = outbox, closeOwed' = closeOwed, missedClose' = missedClose,
    childEnded' = true, childHead' = childHead + 1,
    kLog' = kLog.set(childHead + 1, event("session_ended")),
  }

  action closeChild = all {
    lease, outbox,
    val send = closeOwed and not(childClosed) and not(childEnded)
    all {
      keepLine, keepTurnEvidence, keepFork, keepInputs, keepTurn, keepCall, keepLease, keepRecovery,
      childParentSeq' = childParentSeq, childPublished' = childPublished, childEnded' = childEnded,
      outbox' = false, closeOwed' = false,
      missedClose' = (missedClose or (closeOwed and not(childEnded) and not(childClosed or send))),
      childClosed' = (childClosed or send),
      childHead' = childHead + (if (send) 1 else 0),
      kLog' = if (send) kLog.set(childHead + 1, event("close_requested")) else kLog,
    },
  }

  // An administrative request can commit after the driver has read the old head. It
  // belongs to neither continuation and forms a gap if the checkpoint covers the prior seq.
  action administrativeRequest = all {
    pendingRewinds != Set(), hasRoom, not(workspaces.contains(pHead)),
    extendLine("workspace_set"), keepTurnEvidence, keepFork, keepChild, keepInputs,
    keepTurn, keepCall, keepLease, keepRecovery,
  }

  // At most two original deliveries can be outstanding when the checkpoint clears them.
  pure def putCopies(m, at, a, b, x, y) = {
    val first = if (a == 0) m else m.set(at + 1, x)
    if (b == 0) first else first.set(at + 2, y)
  }

  action writeRewindFor(request: int): bool = {
    val slot = requestSlot(request)
    val target = targets.get(slot)
    val at = pHead + 1
    val covers = if (workspaces.contains(pHead)) pHead - 1 else pHead
    val cleared = pendingSlots
    val replacements = cleared.filter(i => sources.get(i) != "prompt")
    val copied = replacements
    nondet a = oneOf(if (copied == Set()) Set(0) else copied.filter(i => not(copied.exists(j => j < i))))
    val rest = copied.exclude(Set(a))
    nondet b = oneOf(if (rest == Set()) Set(0) else rest)
    val n = if (a == 0) 0 else if (b == 0) 1 else 2
    all {
      rest.size() <= 1,
      at + n <= MAX_SEQ, inputCount + n <= MAX_DELIVERIES,
      val newSlots = if (a == 0) Set() else if (b == 0) Set(inputCount + 1) else Set(inputCount + 1, inputCount + 2)
      val openTurn = cutOpenTurn.get(slot)
      val wasOpen = openTurn != 0
      val inTurn = wasOpen and turnEventSeqs.get(openTurn).contains(target)
      val nowOn = lineAt(target)
      val uncovered = if (covers == pHead or (covers == pHead - 1 and workspaces.contains(pHead)))
        Set() else interval(covers, pHead).exclude(workspaces.union(Set(firstCut, newestCut)))
      val needClose = childParentSeq != 0 and not(nowOn.contains(childParentSeq)) and not(childEnded)
      all {
        keepFork, keepTurn, keepCall, keepTurnEvidence, keepLease,
        childParentSeq' = childParentSeq, childHead' = childHead, kLog' = kLog,
        childClosed' = childClosed, childEnded' = childEnded, childPublished' = childPublished,
        missedClose' = missedClose, outbox' = true, closeOwed' = (closeOwed or needClose),
        pHead' = at + n, gaps' = gaps.union(interval(covers, pHead)),
        workspaces' = workspaces,
        pLog' = if (TRACE_PARENT)
          putCopies(pLog.set(at, event("rewind")), at, a, b, event("input"), event("input"))
          else pLog,
        firstCut' = if (firstCut == 0) at else firstCut,
        firstTo' = if (firstCut == 0) target else firstTo,
        firstExtra' = if (firstCut == 0) uncovered else firstExtra,
        newestCut' = at, newestExtra' = uncovered, newestCutTurn' = openTurn,
        originals' = originals, lastOriginal' = lastOriginal, activeSlots' = activeSlots,
        pendingSlots' = newSlots, inputCount' = inputCount + n,
        inputSeq' = putCopies(inputSeq, inputCount, a, b, at + 1, at + 2),
        sources' = putCopies(sources, inputCount, a, b, sources.get(a), sources.get(b)),
        previousSeq' = putCopies(previousSeq, inputCount, a, b, inputSeq.get(a), inputSeq.get(b)),
        originalSeq' = putCopies(originalSeq, inputCount, a, b, originalSeq.get(a), originalSeq.get(b)),
        listed' = putCopies(listInputs(cleared), inputCount, a, b, 0, 0),
        lateInput' = (lateInput or cleared.exists(i => originalSeq.get(i) >= request)),
        newestCleared' = cleared, newestCopies' = newSlots,
        requests' = requests, requestSeq' = requestSeq, targets' = targets, cutOpenTurn' = cutOpenTurn,
        rewindQueue' = rewindQueue.exclude(Set(slot)),
        completed' = completed.union(Set(slot)), rewritten' = (rewritten or completed.contains(slot)),
        lastRequest' = request, newestTo' = target, newestCoversTo' = covers, retryAfterCrash' = false,
        cutUnsafe' = (cutUnsafe or (wasOpen and openTurn == running)),
        rewoundWhileRunning' = (rewoundWhileRunning or wasOpen),
        rewoundInsideRunningTurn' = (rewoundInsideRunningTurn or inTurn),
        rewoundToAbandoned' = (rewoundToAbandoned or
          (not(lineAt(pHead).contains(target)) and target != firstCut and target != newestCut and target > 1)),
        inputRefusedDuringRewind' = inputRefusedDuringRewind,
      },
    }
  }

  action writeOldest(request: int): bool = all {
    lease, hasRoom, running == 0,
    newestCut == firstCut,
    val slot = requestSlot(request)
    all {
      rewindQueue.contains(slot), requestSeq.get(slot) == request,
      not(rewindQueue.exists(r => r < slot)),
      writeRewindFor(request),
    },
  }

  action writePending = {
    nondet request = oneOf(pendingRewinds)
    writeOldest(request)
  }

  action writeRewind = writePending

  action progress = any { gwInput, gwRewind, gwFork, refuseInput, acquire, startTurn, reply, sendRun, executorRun, applyCancel, kill, exit, appendResult, endTurn, startChild, endChild, writeRewind, closeChild, administrativeRequest }
  action fault = any { driverCrash, pause }
  action faultWeighted = any { driverCrash, pause }
  action stepOnce = any { progress, fault }
  action stepWeighted = any { progress, progress, progress, progress, progress, progress, progress, faultWeighted }

  val ForkReadsFixedPrefix = forkSeq == 0 or forkPrefix == lineAt(forkSeq)
  val NoStartAfterRewind = not(afterRequestStart)
  val FencedTaskWrites = EPOCHS.forall(current => EPOCHS.forall(writer => Bool.forall(live =>
    (writer != current or not(live)) implies
      createTask(noTask, writer, current, live) == noTask and
      deliverTask(createdTask, writer, current, live) == createdTask)))
  val LineMatchesTree = treeAt(pHead) == lineAt(pHead)
  val AbandonedTurnOffLine = all {
    not(cutUnsafe), not(afterCutTurn), not(afterRequestStart),
    stoppedTurn.intersect(interval(newestTo, MAX_SEQ)).intersect(treeAt(pHead)) == Set(),
    stoppedTurn.intersect(lineAt(newestTo)).subseteq(treeAt(pHead)),
  }
  val childOffLine = newestCut != 0 and childParentSeq != 0 and not(childEnded) and
    not(lineAt(pHead).contains(childParentSeq))
  val RewindStopsChildren = all {
    not(missedClose), childClosed implies kindOfChildClose,
    childOffLine and not(outbox) implies childClosed,
  }
  val kindOfChildClose = kLog.get(2).kind == "close_requested"
  val expectedCopies = newestCleared.filter(i => sources.get(i) != "prompt").map(i => inputSeq.get(i))
  val copiesAgree = all {
    newestCopies.map(i => previousSeq.get(i)) == expectedCopies,
    newestCopies.size() == expectedCopies.size(),
  }
  val InputsSurviveRewind = all {
    not(lateInput), copiesAgree,
    acknowledged.forall(i =>
      (pendingSlots.contains(i) or activeSlots.contains(i)) == (listed.get(i) == 0)),
    acknowledged.forall(i => listed.get(i) <= 1),
  }
  val OneRewindPerRequest = not(rewritten)

  val LogAgrees = all {
    pLog.get(1) == event("open"),
    workspaces == SEQS.filter(i => kind(i) == "workspace_set"),
    Set(firstCut, newestCut).exclude(Set(0)) == SEQS.filter(i => kind(i) == "rewind"),
    acknowledged.map(i => inputSeq.get(i)) == SEQS.filter(i => kind(i) == "input"),
  }

  val TypeOK = all {
    if (TRACE_PARENT) pLog.in(SEQS.setOfMaps(KINDS.map(event))) else pLog == EMPTY_LOG,
    workspaces.in(SEQS.powerset()),
    kLog.in(0.to(3).setOfMaps(KINDS.map(event))),
    pHead.in(SEQS), forkSeq.in(SEQS), childParentSeq.in(SEQS), childHead.in(SEQS),
    firstCut.in(SEQS), firstTo.in(SEQS), newestCut.in(SEQS), newestCutTurn.in(TURNS),
    gaps.in(SEQS.powerset()),
    childPublished.in(Bool), childClosed.in(Bool), childEnded.in(Bool),
    outbox.in(Bool), closeOwed.in(Bool), missedClose.in(Bool),
    originals.in(0.to(MAX_INPUTS)), lastOriginal.in(SEQS), inputCount.in(INPUT_SLOTS),
    pendingSlots.in(INPUT_SLOTS.powerset()), activeSlots.in(INPUT_SLOTS.powerset()),
    inputSeq.in(INPUT_SLOTS.setOfMaps(SEQS)), sources.in(INPUT_SLOTS.setOfMaps(SOURCES.union(Set("")))),
    originalSeq.in(INPUT_SLOTS.setOfMaps(SEQS)), previousSeq.in(INPUT_SLOTS.setOfMaps(SEQS)),
    lateInput.in(Bool), newestCleared.in(INPUT_SLOTS.powerset()), newestCopies.in(INPUT_SLOTS.powerset()),
    turns.in(TURNS), running.in(TURNS), turnStatus.in(TURNS.setOfMaps(Set("none", "open", "ended"))),
    turnEventSeqs.in(TURNS.setOfMaps(SEQS.powerset())), replied.in(Bool), stopping.in(Bool), cancelled.in(Bool),
    callTurn.in(TURNS), callStatus.in(Set("none", "planned", "running", "exited", "finished", "cancelled")),
    runEpoch.in(EPOCHS), afterRequestStart.in(Bool), afterCutTurn.in(Bool), cutUnsafe.in(Bool),
    requests.in(REQUEST_SLOTS), rewindQueue.in(REQUEST_SLOTS.powerset()),
    requestSeq.in(REQUEST_SLOTS.setOfMaps(SEQS)), targets.in(REQUEST_SLOTS.setOfMaps(SEQS)),
    cutOpenTurn.in(REQUEST_SLOTS.setOfMaps(TURNS)), completed.in(REQUEST_SLOTS.powerset()),
    rewritten.in(Bool), lastRequest.in(SEQS), newestTo.in(SEQS), newestCoversTo.in(SEQS),
    retryAfterCrash.in(Bool), holder.in(DRIVERS.union(Set(""))), leaseEpoch.in(EPOCHS),
    leaseLive.in(Bool), crashes.in(0.to(MAX_CRASHES)),
    forkedMidTurn.in(Bool), rewoundWhileRunning.in(Bool), rewoundInsideRunningTurn.in(Bool),
    rewoundToAbandoned.in(Bool), inputRefusedDuringRewind.in(Bool),
  }

  val Bounds = all {
    MAX_INPUTS <= 2, MAX_REWINDS <= 2,
    pHead > 0, forkSeq <= pHead, forkSeq < MAX_SEQ, childParentSeq <= pHead,
    childHead == (if (childParentSeq == 0) 0 else
      1 + (if (childClosed) 1 else 0) + (if (childEnded) 1 else 0)),
    childParentSeq == 0 implies not(childEnded or childClosed),
    closeOwed implies outbox and childParentSeq > 0,
    running <= turns,
    running == 0 or running == turns,
    Set("planned", "running", "exited").contains(callStatus) implies (callTurn == running and running != 0),
    cutOpenTurn.keys().forall(i => cutOpenTurn.get(i) <= turns),
    running == 0 implies activeSlots == Set(),
    acknowledged.forall(i => inputSeq.get(i) > 0 and inputSeq.get(i) <= pHead),
    acknowledged.forall(i => i > 1 implies inputSeq.get(i - 1) < inputSeq.get(i)),
    lastOriginal <= pHead,
    acknowledged.forall(i => originalSeq.get(i) > 0 and originalSeq.get(i) <= lastOriginal),
    pendingSlots.union(activeSlots).subseteq(acknowledged),
    pendingSlots.intersect(activeSlots) == Set(),
    pendingSlots.union(activeSlots).size() <= originals,
    newestCleared.union(newestCopies).subseteq(acknowledged),
    rewindQueue.union(completed) == REQUEST_SLOTS.filter(i => i > 0 and i <= requests),
    rewindQueue.intersect(completed) == Set(),
    rewindQueue.union(completed).forall(i => requestSeq.get(i) > 0 and requestSeq.get(i) <= pHead),
    requests == 2 implies requestSeq.get(1) < requestSeq.get(2),
    rewindQueue.forall(i => targets.get(i) > 0 and targets.get(i) < requestSeq.get(i)),
  }

  val InvHistory = all {
    firstCut <= newestCut and newestCut <= pHead,
    if (firstCut == 0) newestCut == 0 and firstTo == 0 and newestTo == 0
    else firstTo < firstCut and newestTo < newestCut,
    newestCut == firstCut implies firstTo == newestTo,
    firstExtra == Set(), newestExtra == Set(),
    fLog == (if (forkSeq == 0) EMPTY_LOG else EMPTY_LOG.set(forkSeq + 1, event("fork"))),
    forkPrefix == (if (forkSeq == 0) Set() else lineAt(forkSeq)),
  }

  val InvTurnCut = all {
    not(afterRequestStart), not(cutUnsafe), not(afterCutTurn),
    newestCutTurn <= turns, running == 0 or running > newestCutTurn,
    stoppedTurn.forall(i => i < newestCut),
    TURNS.forall(t => turnEventSeqs.get(t).forall(i => i <= pHead)),
  }

  val InvOutbox = all {
    not(missedClose), childClosed implies kindOfChildClose,
    childOffLine implies (childClosed or closeOwed),
  }

  val InvInputs = all {
    not(lateInput), copiesAgree,
    listed == INPUT_SLOTS.mapBy(i =>
      if (acknowledged.contains(i) and not(pendingSlots.contains(i) or activeSlots.contains(i)))
        1 else 0),
    rewindQueue.forall(i => lastOriginal < requestSeq.get(i)),
  }

  val InvRequests = not(rewritten)
}