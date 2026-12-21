module protocol {
  const DRIVERS: Set[str]
  const MAX_INPUTS: int
  const MAX_CALLS: int
  const MAX_CHILDREN: int
  const MAX_FORKS: int
  const MAX_REWINDS: int
  const MAX_CRASHES: int

  // Copies can wait through multiple cuts but only the final delivery can start a turn.
  val TURNS = 0.to(MAX_INPUTS)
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
  var fLog: int -> Event
  var kLog: int -> Event
  var pHead: int
  var lineAt: int -> Set[int]
  var treeAt: int -> Set[int]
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
  var acknowledged: Set[int]
  var pendingInputs: Set[int]
  var activeInputs: Set[int]
  var sources: int -> str
  var originalSeq: int -> int
  var previousSeq: int -> int
  var listed: int -> int
  var lateInput: bool
  var badCopies: bool

  var turns: int
  var turnStatus: int -> str
  var turnAt: int -> int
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
  var cutTail: Set[int]
  var cutKept: Set[int]

  var requests: int
  var pendingRewinds: Set[int]
  var targets: int -> int
  var cutOpenTurn: int -> int
  var written: Set[int]
  var rewritten: bool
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

  action init = all {
    pLog' = EMPTY_LOG.set(1, event("open")), fLog' = EMPTY_LOG, kLog' = 0.to(3).mapBy(_ => event("")), pHead' = 1,
    lineAt' = SEQS.mapBy(_ => Set()), treeAt' = SEQS.mapBy(_ => Set()), gaps' = Set(),
    forkSeq' = 0, forkPrefix' = Set(), childParentSeq' = 0, childHead' = 0, childPublished' = false,
    childClosed' = false, childEnded' = false, outbox' = false, closeOwed' = false, missedClose' = false,
    originals' = 0, lastOriginal' = 0, acknowledged' = Set(), pendingInputs' = Set(), activeInputs' = Set(),
    sources' = SEQS.mapBy(_ => ""), originalSeq' = SEQS.mapBy(_ => 0), previousSeq' = SEQS.mapBy(_ => 0),
    listed' = SEQS.mapBy(_ => 0), lateInput' = false, badCopies' = false,
    turns' = 0, turnStatus' = TURNS.mapBy(_ => "none"), turnAt' = SEQS.mapBy(_ => 0), running' = 0,
    replied' = false, stopping' = false, cancelled' = false, callTurn' = 0, callStatus' = "none",
    runEpoch' = 0, afterRequestStart' = false, afterCutTurn' = false, cutUnsafe' = false,
    cutTail' = Set(), cutKept' = Set(),
    requests' = 0, pendingRewinds' = Set(), targets' = SEQS.mapBy(_ => 0),
    cutOpenTurn' = SEQS.mapBy(_ => 0),
    written' = Set(), rewritten' = false, lastRequest' = 0, newestTo' = 0, newestCoversTo' = 0,
    retryAfterCrash' = false, holder' = "", leaseEpoch' = 0, leaseLive' = false, crashes' = 0,
    forkedMidTurn' = false, rewoundWhileRunning' = false, rewoundInsideRunningTurn' = false,
    rewoundToAbandoned' = false, inputRefusedDuringRewind' = false,
  }

  action keepLine = all { pHead' = pHead, pLog' = pLog, lineAt' = lineAt, treeAt' = treeAt }
  action keepTurnEvidence = all {
    turnAt' = turnAt, afterCutTurn' = afterCutTurn,
  }
  action keepFork = all { fLog' = fLog, forkSeq' = forkSeq, forkPrefix' = forkPrefix, forkedMidTurn' = forkedMidTurn }
  action keepChildState = all {
    kLog' = kLog, childParentSeq' = childParentSeq, childHead' = childHead,
    childClosed' = childClosed, childEnded' = childEnded,
    outbox' = outbox, closeOwed' = closeOwed, missedClose' = missedClose,
  }
  action keepChild = all { keepChildState, childPublished' = childPublished }
  action keepInputRecords = all {
    originals' = originals, lastOriginal' = lastOriginal, acknowledged' = acknowledged, sources' = sources,
    originalSeq' = originalSeq, previousSeq' = previousSeq,
  }
  action keepInputAudit = all { lateInput' = lateInput, badCopies' = badCopies }
  action keepInputs = all {
    keepInputRecords, keepInputAudit, pendingInputs' = pendingInputs, activeInputs' = activeInputs,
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
    gaps' = gaps, cutUnsafe' = cutUnsafe, cutTail' = cutTail, cutKept' = cutKept,
    written' = written, rewritten' = rewritten, lastRequest' = lastRequest,
    newestTo' = newestTo, newestCoversTo' = newestCoversTo,
  }
  action keepQueue = all {
    requests' = requests, pendingRewinds' = pendingRewinds, targets' = targets, cutOpenTurn' = cutOpenTurn,
  }
  action keepLease = all { holder' = holder, leaseLive' = leaseLive, leaseEpoch' = leaseEpoch, crashes' = crashes }
  action keepWitnesses = all {
    rewoundWhileRunning' = rewoundWhileRunning, rewoundInsideRunningTurn' = rewoundInsideRunningTurn,
    rewoundToAbandoned' = rewoundToAbandoned, inputRefusedDuringRewind' = inputRefusedDuringRewind,
  }
  action keepRecovery = all { keepCut, keepQueue, retryAfterCrash' = retryAfterCrash, keepWitnesses }
  action keepLog = all { keepLine, keepTurnEvidence, keepFork, keepInputs, keepChild }

  action extendLine(entry: str): bool = all {
    pHead' = pHead + 1, pLog' = pLog.set(pHead + 1, event(entry)),
    lineAt' = lineAt.set(pHead + 1, lineAt.get(pHead).union(Set(pHead + 1))),
    treeAt' = treeAt.set(pHead + 1, treeAt.get(pHead).union(Set(pHead + 1))),
  }

  action extendTurn(turn: int): bool = all {
    turnAt' = turnAt.set(pHead + 1, turn),
    afterCutTurn' = (afterCutTurn or (cutUnsafe and stopping)),
  }

  action keepDuringTurn = all { keepFork, keepChild, keepLease, keepRecovery }

  action gwInputFrom(source: str): bool = all {
    hasRoom,
    admitsDelivery,
    canAskInput and (source != "child_end" or (childEnded and not(childPublished))),
    extendLine("input"), keepTurnEvidence, keepChildState, keepFork, keepTurn, keepCall, keepLease, keepRecovery,
    keepInputAudit, activeInputs' = activeInputs,
    val i = pHead + 1
    all {
      originals' = originals + 1, lastOriginal' = i, childPublished' = (childPublished or source == "child_end"),
      pendingInputs' = pendingInputs.union(Set(i)), acknowledged' = acknowledged.union(Set(i)),
      sources' = sources.set(i, source), originalSeq' = originalSeq.set(i, i),
      previousSeq' = previousSeq.set(i, 0), listed' = listed.set(i, 0),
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
      requests' = requests + 1, pendingRewinds' = pendingRewinds.union(Set(at)),
      targets' = targets.set(at, target), cutOpenTurn' = cutOpenTurn.set(at, running),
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
      forkSeq' = s, forkPrefix' = treeAt.get(s),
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
    turns < MAX_INPUTS, pendingInputs != Set(),
    keepDuringTurn, keepCall, keepInputRecords, keepInputAudit, listed' = listed,
    extendLine("turn_started"), extendTurn(turns + 1),
    activeInputs' = pendingInputs, pendingInputs' = Set(),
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
    SEQS.mapBy(i => listed.get(i) + (if (ids.contains(i)) 1 else 0))

  action endTurn = all {
    lease, hasRoom, running != 0,
    if (stopping) cancelled else replied,
    callTurn != running or callStatus == "finished" or (cancelled and callStatus == "planned"),
    keepDuringTurn, keepInputRecords, keepInputAudit, extendLine("turn_ended"), extendTurn(running),
    listed' = listInputs(activeInputs), activeInputs' = Set(), pendingInputs' = pendingInputs,
    turns' = turns, replied' = replied, running' = 0, stopping' = false, cancelled' = false,
    turnStatus' = turnStatus.set(running, "ended"),
    callTurn' = callTurn, runEpoch' = runEpoch, afterRequestStart' = afterRequestStart,
    callStatus' = if (cancelled and callStatus == "planned") "cancelled" else callStatus,
  }

  // A task call is distinct from the bounded executor call. It is started by the driver;
  // K's parentSeq is the resulting tool_started, not the reply that requested the task.
  action startChild = all {
    lease, hasRoom, MAX_CHILDREN > 0, childParentSeq == 0,
    running != 0, not(stopping), pendingRewinds == Set(),
    keepFork, keepInputs, keepTurn, keepCall, keepLease, keepRecovery,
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
    pendingRewinds != Set(), hasRoom, kind(pHead) != "workspace_set",
    extendLine("workspace_set"), keepTurnEvidence, keepFork, keepChild, keepInputs,
    keepTurn, keepCall, keepLease, keepRecovery,
  }

  // A transaction can append at most two replacements at this instance. Use the same
  // two slots for the log, delivery provenance and both historical line indexes.
  pure def putCopies(m, at, a, b, x, y) = {
    val first = if (a == 0) m else m.set(at + 1, x)
    if (b == 0) first else first.set(at + 2, y)
  }

  pure def cutLine(m, base, at, a, b) =
    putCopies(m.set(at, base), at, a, b, base.union(Set(at + 1)), base.union(Set(at + 1, at + 2)))

  action writeRewindFor(request: int): bool = {
    val target = targets.get(request)
    val at = pHead + 1
    val covers = if (kind(pHead) == "workspace_set") pHead - 1 else pHead
    val cleared = pendingInputs
    val replacements = cleared.filter(i => sources.get(i) != "prompt")
    val copied = replacements
    nondet a = oneOf(if (copied == Set()) Set(0) else copied.filter(i => not(copied.exists(j => j < i))))
    val rest = copied.exclude(Set(a))
    nondet b = oneOf(if (rest == Set()) Set(0) else rest)
    val n = if (a == 0) 0 else if (b == 0) 1 else 2
    all {
      rest.size() <= 1,
      at + n <= MAX_SEQ,
      val newInputs = if (a == 0) Set() else if (b == 0) Set(at + 1) else Set(at + 1, at + 2)
      val openTurn = cutOpenTurn.get(request)
      val wasOpen = openTurn != 0
      val turnEvents = interval(0, pHead).filter(i => wasOpen and turnAt.get(i) == openTurn)
      val inTurn = turnEvents.contains(target)
      val prefix = interval(0, target)
      val nowOn = lineAt.get(target).intersect(prefix)
      val uncovered = if (covers == pHead or (covers == pHead - 1 and kind(pHead) == "workspace_set"))
        Set() else interval(covers, pHead).filter(i => kind(i) != "rewind" and kind(i) != "workspace_set")
      val window = treeAt.get(target).intersect(prefix).union(uncovered)
      val needClose = childParentSeq != 0 and not(nowOn.contains(childParentSeq)) and not(childEnded)
      all {
        keepFork, keepTurn, keepCall, keepTurnEvidence, keepLease,
        childParentSeq' = childParentSeq, childHead' = childHead, kLog' = kLog,
        childClosed' = childClosed, childEnded' = childEnded, childPublished' = childPublished,
        missedClose' = missedClose, outbox' = true, closeOwed' = (closeOwed or needClose),
        pHead' = at + n, gaps' = gaps.union(interval(covers, pHead)),
        pLog' = putCopies(pLog.set(at, event("rewind")), at, a, b, event("input"), event("input")),
        lineAt' = cutLine(lineAt, nowOn, at, a, b),
        treeAt' = cutLine(treeAt, window, at, a, b),
        originals' = originals, lastOriginal' = lastOriginal, activeInputs' = activeInputs,
        pendingInputs' = newInputs, acknowledged' = acknowledged.union(newInputs),
        sources' = putCopies(sources, at, a, b, sources.get(a), sources.get(b)),
        previousSeq' = putCopies(previousSeq, at, a, b, a, b),
        originalSeq' = putCopies(originalSeq, at, a, b, originalSeq.get(a), originalSeq.get(b)),
        listed' = putCopies(listInputs(cleared), at, a, b, 0, 0),
        lateInput' = (lateInput or cleared.exists(i => originalSeq.get(i) >= request)),
        badCopies' = (badCopies or copied != pendingInputs.filter(i => sources.get(i) != "prompt")),
        requests' = requests, targets' = targets, cutOpenTurn' = cutOpenTurn,
        pendingRewinds' = pendingRewinds.exclude(Set(request)),
        written' = written.union(Set(request)), rewritten' = (rewritten or written.contains(request)),
        lastRequest' = request, newestTo' = target, newestCoversTo' = covers, retryAfterCrash' = false,
        cutUnsafe' = (cutUnsafe or (wasOpen and openTurn == running)),
        cutTail' = turnEvents.intersect(interval(target, pHead)),
        cutKept' = turnEvents.intersect(nowOn),
        rewoundWhileRunning' = (rewoundWhileRunning or wasOpen),
        rewoundInsideRunningTurn' = (rewoundInsideRunningTurn or inTurn),
        rewoundToAbandoned' = (rewoundToAbandoned or (not(lineAt.get(pHead).contains(target)) and kind(target) != "rewind" and kind(target) != "open")),
        inputRefusedDuringRewind' = inputRefusedDuringRewind,
      },
    }
  }

  action writeOldest(request: int): bool = all {
    lease, hasRoom, running == 0,
    pendingRewinds.contains(request) and not(pendingRewinds.exists(r => r < request)),
    writeRewindFor(request),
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

  val ForkReadsFixedPrefix = forkSeq == 0 or forkPrefix == lineAt.get(forkSeq)
  val NoStartAfterRewind = not(afterRequestStart)
  val LineMatchesTree = treeAt.get(pHead) == lineAt.get(pHead)
  val AbandonedTurnOffLine = all {
    not(cutUnsafe), not(afterCutTurn), not(afterRequestStart),
    cutTail.intersect(treeAt.get(pHead)) == Set(),
    cutKept.subseteq(treeAt.get(pHead)),
  }
  val RewindStopsChildren = not(missedClose) and (childClosed implies kindOfChildClose)
  val kindOfChildClose = kLog.get(2).kind == "close_requested"
  val InputsSurviveRewind = all {
    not(lateInput), not(badCopies),
    acknowledged.forall(i =>
      (pendingInputs.contains(i) or activeInputs.contains(i)) == (listed.get(i) == 0)),
    acknowledged.forall(i => listed.get(i) <= 1),
  }
  val OneRewindPerRequest = not(rewritten)

  val TypeOK = all {
    pLog.in(SEQS.setOfMaps(KINDS.map(event))),
    fLog.in(SEQS.setOfMaps(KINDS.map(event))),
    kLog.in(0.to(3).setOfMaps(KINDS.map(event))),
    pHead.in(SEQS), forkSeq.in(SEQS), childParentSeq.in(SEQS), childHead.in(SEQS),
    lineAt.in(SEQS.setOfMaps(SEQS.powerset())),
    gaps.in(SEQS.powerset()),
    childPublished.in(Bool), childClosed.in(Bool), childEnded.in(Bool),
    outbox.in(Bool), closeOwed.in(Bool), missedClose.in(Bool),
    originals.in(0.to(MAX_INPUTS)), lastOriginal.in(SEQS), acknowledged.in(SEQS.powerset()),
    pendingInputs.in(SEQS.powerset()), activeInputs.in(SEQS.powerset()),
    sources.in(SEQS.setOfMaps(SOURCES.union(Set("")))),
    originalSeq.in(SEQS.setOfMaps(SEQS)), previousSeq.in(SEQS.setOfMaps(SEQS)),
    lateInput.in(Bool), badCopies.in(Bool),
    turns.in(TURNS), running.in(TURNS), turnStatus.in(TURNS.setOfMaps(Set("none", "open", "ended"))),
    turnAt.in(SEQS.setOfMaps(TURNS)), replied.in(Bool), stopping.in(Bool), cancelled.in(Bool),
    callTurn.in(TURNS), callStatus.in(Set("none", "planned", "running", "exited", "finished", "cancelled")),
    runEpoch.in(EPOCHS), afterRequestStart.in(Bool), afterCutTurn.in(Bool), cutUnsafe.in(Bool),
    cutTail.in(SEQS.powerset()), cutKept.in(SEQS.powerset()),
    requests.in(0.to(MAX_REWINDS)), pendingRewinds.in(SEQS.powerset()),
    targets.in(SEQS.setOfMaps(SEQS)), cutOpenTurn.in(SEQS.setOfMaps(TURNS)),
    written.in(SEQS.powerset()),
    rewritten.in(Bool), lastRequest.in(SEQS), newestTo.in(SEQS), newestCoversTo.in(SEQS),
    retryAfterCrash.in(Bool), holder.in(DRIVERS.union(Set(""))), leaseEpoch.in(EPOCHS),
    leaseLive.in(Bool), crashes.in(0.to(MAX_CRASHES)),
    forkedMidTurn.in(Bool), rewoundWhileRunning.in(Bool), rewoundInsideRunningTurn.in(Bool),
    rewoundToAbandoned.in(Bool), inputRefusedDuringRewind.in(Bool),
  }

  val Bounds = all {
    pHead > 0, forkSeq <= pHead, childParentSeq <= pHead,
    childHead == (if (childParentSeq == 0) 0 else
      1 + (if (childClosed) 1 else 0) + (if (childEnded) 1 else 0)),
    childParentSeq == 0 implies not(childEnded or childClosed),
    closeOwed implies outbox and childParentSeq > 0,
    running <= turns,
    running == 0 implies activeInputs == Set(),
    acknowledged.forall(i => i > 0 and i <= pHead),
    lastOriginal <= pHead,
    acknowledged.forall(i => originalSeq.get(i) > 0 and originalSeq.get(i) <= lastOriginal),
    pendingInputs.union(activeInputs).subseteq(acknowledged),
    pendingInputs.intersect(activeInputs) == Set(),
    pendingInputs.union(activeInputs).size() <= originals,
    pendingRewinds.union(written).forall(i => i > 0 and i <= pHead),
    pendingRewinds.intersect(written) == Set(),
    pendingRewinds.forall(r => targets.get(r) > 0 and targets.get(r) < r),
  }

  val InvHistory = all {
    treeAt == lineAt,
    forkPrefix == (if (forkSeq == 0) Set() else lineAt.get(forkSeq)),
  }

  val InvTurnCut = all {
    not(afterRequestStart), not(cutUnsafe), not(afterCutTurn),
    cutTail.forall(i => i > newestTo and i <= pHead),
    cutTail.intersect(lineAt.get(pHead)) == Set(),
    cutKept.subseteq(lineAt.get(pHead)),
  }

  val InvOutbox = not(missedClose) and (childClosed implies kLog.get(2) == event("close_requested"))

  val InvInputs = all {
    not(lateInput), not(badCopies),
    listed == SEQS.mapBy(i =>
      if (acknowledged.contains(i) and not(pendingInputs.contains(i) or activeInputs.contains(i)))
        1 else 0),
    pendingRewinds.forall(r => lastOriginal < r),
  }

  val InvRequests = not(rewritten)
}