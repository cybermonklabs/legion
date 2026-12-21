// The agent harness's session protocol: one session's log in Postgres, its lease
// row, a gateway that commits inputs, two drivers that take the lease in turn, one executor with
// its records, the tool processes and the clients. README.md says what each part stands for.
module agentsession {
  pure val DRIVERS = Set("d1", "d2")
  pure val CALLS = Set("c1", "c2")
  pure val CALL_ORDER = List("c1", "c2")
  // u1 is sent twice; u2 once.
  pure val DELIVERIES = Set("u1", "u2")
  pure val MAX_SENDS = Map("u1" -> 2, "u2" -> 1)
  // Each acquire raises the epoch, so this bounds the lease changes of a run.
  pure val MAX_EPOCH = 2
  // Crashes of the gateway, a driver, the executor or its machine, together, in one run. Each can
  // still happen at every step.
  pure val MAX_CRASHES = 2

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
  }

  // A command from a driver to the executor: run, kill or reconcile.
  type Cmd = { kind: str, call: str, calls: Set[str], epoch: int, driver: str }

  // The lease row. live is false once the lease expired: lease_expires_at <= clock_timestamp().
  type Lease = { epoch: int, live: bool }

  // A driver's memory for this session. phase is idle (holds no lease), reconciling (waits for
  // the executor's answer), reconciled (holds the missing calls to mark) or active.
  type Driver = { epoch: int, phase: str, sent: Set[str], killed: Set[str], missing: Set[str] }

  // The executor's memory (inbox, the Run it is starting), the newest epoch it has seen for the
  // session, which it keeps in a file, and its records, which toolwrap keeps on disk: none;
  // starting (toolwrap holds the tool at its gate); running (released); or exited as ok,
  // cancelled or not_started (toolwrap ended before it released the tool).
  type Executor = { inbox: Set[Cmd], busyCall: str, busyEpoch: int, newest: int, records: str -> str }

  // The gateway's memory (requests received, commits not yet acknowledged) and what the clients
  // hold: the acknowledgements they received and how often they sent each delivery.
  type Gateway = { pending: Set[str], toAck: Set[str], acked: Set[str], sends: str -> int, cancelSent: bool }

  // A tool process start, with what the log and the executor held at that moment.
  type Start = { call: str, epoch: int, afterOutcome: bool, afterNewer: bool, afterCancel: bool }

  // History the properties and witnesses read; no process acts on it.
  type Ghost = { reconciledAt: str -> int, starts: List[Start], dupSeen: bool }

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
  }

  pure val IDLE: Driver = { epoch: 0, phase: "idle", sent: Set(), killed: Set(), missing: Set() }

  var log: List[Entry]
  var lease: Lease
  var drivers: str -> Driver
  var ex: Executor
  var gw: Gateway
  var crashes: int
  var ghost: Ghost

  // Log reads.

  pure def firstIdx(l: List[Entry], p: Entry => bool): int =
    l.foldl({ i: 0, found: -1 }, (a, e) => { i: a.i + 1, found: if (a.found < 0 and p(e)) a.i else a.found }).found

  pure def lastIdx(l: List[Entry], p: Entry => bool): int =
    l.foldl({ i: 0, found: -1 }, (a, e) => { i: a.i + 1, found: if (p(e)) a.i else a.found }).found

  pure def countIn(l: List[Entry], p: Entry => bool): int =
    l.foldl(0, (n, e) => if (p(e)) n + 1 else n)

  pure def anyIn(l: List[Entry], p: Entry => bool): bool =
    l.foldl(false, (b, e) => b or p(e))

  def inputCount(u: str): int = countIn(log, e => e.kind == "input" and e.delivery == u)

  def turns: int = countIn(log, e => e.kind == "turn_started")

  def turnEnded(t: int): bool = anyIn(log, e => e.kind == "turn_ended" and e.turn == t)

  // The turn in progress, or 0.
  def running: int = if (turns > 0 and not(turnEnded(turns))) turns else 0

  def cancelled(t: int): bool = anyIn(log, e => e.kind == "cancel_applied" and e.turn == t)

  def plannedIdx(c: str): int = firstIdx(log, e => e.kind == "tool_planned" and e.call == c)

  def planned(c: str): bool = plannedIdx(c) >= 0

  def turnOf(c: str): int = log.foldl(0, (t, e) => if (e.kind == "tool_planned" and e.call == c) e.turn else t)

  def startedIn(c: str): bool = anyIn(log, e => e.kind == "tool_started" and e.call == c)

  def startedEpoch(c: str): int = log.foldl(0, (n, e) => if (e.kind == "tool_started" and e.call == c) e.epoch else n)

  def resultIdx(c: str): int = firstIdx(log, e => e.kind == "tool_result" and e.call == c)

  def finished(c: str): bool = resultIdx(c) >= 0

  // An input that no turn start and no model reply has seen yet.
  def unseenInput: bool =
    lastIdx(log, e => e.kind == "input") > lastIdx(log, e => e.kind == "turn_started" or e.kind == "model_reply")

  // Calls that the log shows started and not finished: the calls a new driver reconciles.
  def unfinishedStarted: Set[str] = CALLS.filter(c => startedIn(c) and not(finished(c)))

  // The model_reply that carries call c's item: the last reply before its tool_planned, in the
  // same Write.
  def replyIdx(c: str): int =
    if (planned(c)) lastIdx(log.slice(0, plannedIdx(c)), e => e.kind == "model_reply") else -1

  // True when a checkpoint that covers seqs 1..k (log indexes 0..k-1) keeps each call, from the
  // reply that made it to its result, on one side.
  def pairsKept(k: int): bool =
    CALLS.forall(c => {
      val p = replyIdx(c)
      val r = resultIdx(c)
      (p >= 0 and p < k) implies (r >= 0 and r < k)
    })

  // The exchange boundary a compaction covers to: the newest one that splits no pair.
  def boundary: int =
    log.indices().map(i => i + 1).filter(k => pairsKept(k)).fold(0, (m, k) => if (k > m) k else m)

  // Postgres's fenced-write predicate: lease_epoch = epoch and lease_expires_at > clock_timestamp().
  def fenceOk(e: int): bool = lease.epoch == e and lease.live

  def driverEntry(kind: str, epoch: int): Entry =
    { ...NO_ENTRY, kind: kind, author: "driver", epoch: epoch, headEpoch: lease.epoch, headLive: lease.live }

  def callEntries(calls: Set[str], e: Entry): List[Entry] =
    CALL_ORDER.select(c => calls.contains(c)).foldl([], (l, c) => l.append({ ...e, call: c }))

  // A fenced write or a reconcile of epoch newer than e has reached the session.
  def newerThan(c: str, e: int): bool =
    ghost.reconciledAt.get(c) > e or
    anyIn(log, x => (x.author == "driver" or x.kind == "tool_started") and x.epoch > e)

  // Clients and the gateway.

  action clientSend(u: str): bool = all {
    gw.sends.get(u) < MAX_SENDS.get(u),
    gw' = { ...gw, pending: gw.pending.union(Set(u)), sends: gw.sends.set(u, gw.sends.get(u) + 1) },
    log' = log,
    lease' = lease,
    drivers' = drivers,
    ex' = ex,
    crashes' = crashes,
    ghost' = ghost,
  }

  // AppendInput: one entry per delivery id; a repeat commits nothing and is acknowledged too.
  action gwCommit(u: str): bool = all {
    gw.pending.contains(u),
    val dup = inputCount(u) > 0
    all {
      log' = if (dup) log else log.append({ ...NO_ENTRY, kind: "input", author: "gateway", delivery: u }),
      gw' = { ...gw, pending: gw.pending.exclude(Set(u)), toAck: gw.toAck.union(Set(u)) },
      ghost' = { ...ghost, dupSeen: ghost.dupSeen or dup },
    },
    lease' = lease,
    drivers' = drivers,
    ex' = ex,
    crashes' = crashes,
  }

  action gwAck(u: str): bool = all {
    gw.toAck.contains(u),
    gw' = { ...gw, toAck: gw.toAck.exclude(Set(u)), acked: gw.acked.union(Set(u)) },
    log' = log,
    lease' = lease,
    drivers' = drivers,
    ex' = ex,
    crashes' = crashes,
    ghost' = ghost,
  }

  // session/cancel from a client that sees a turn running. cancel_requested {} names no turn; a
  // driver applies it to the turn running when it reads it.
  action gwCancel: bool = all {
    not(gw.cancelSent),
    running > 0,
    log' = log.append({ ...NO_ENTRY, kind: "cancel_requested", author: "gateway" }),
    gw' = { ...gw, cancelSent: true },
    lease' = lease,
    drivers' = drivers,
    ex' = ex,
    crashes' = crashes,
    ghost' = ghost,
  }

  action gwCrash: bool = all {
    crashes < MAX_CRASHES,
    gw.pending != Set() or gw.toAck != Set(),
    gw' = { ...gw, pending: Set(), toAck: Set() },
    crashes' = crashes + 1,
    log' = log,
    lease' = lease,
    drivers' = drivers,
    ex' = ex,
    ghost' = ghost,
  }

  // Drivers.

  // Acquire, then Load: a driver that finds started calls with no result asks the executor about
  // them and writes nothing until it has the answer.
  action acquire(d: str): bool = all {
    drivers.get(d).phase == "idle",
    not(lease.live),
    lease.epoch < MAX_EPOCH,
    val e = lease.epoch + 1
    val u = unfinishedStarted
    all {
      lease' = { epoch: e, live: true },
      drivers' = drivers.set(d, { ...IDLE, epoch: e, phase: if (u == Set()) "active" else "reconciling" }),
      ex' = if (u == Set()) ex else { ...ex, inbox: ex.inbox.union(Set({ kind: "reconcile", call: "", calls: u, epoch: e, driver: d })) },
    },
    log' = log,
    gw' = gw,
    crashes' = crashes,
    ghost' = ghost,
  }

  // Recovered: each call the executor reported missing becomes a may-have-run result.
  action markMayHaveRun(d: str): bool = all {
    val dr = drivers.get(d)
    all {
      dr.phase == "reconciled",
      fenceOk(dr.epoch),
      log' = log.concat(callEntries(dr.missing.filter(c => not(finished(c))), { ...driverEntry("tool_result", dr.epoch), status: "may_have_run" })),
      drivers' = drivers.set(d, { ...dr, phase: "active", missing: Set() }),
    },
    lease' = lease,
    ex' = ex,
    gw' = gw,
    crashes' = crashes,
    ghost' = ghost,
  }

  action startTurn(d: str): bool = all {
    val dr = drivers.get(d)
    all {
      dr.phase == "active",
      fenceOk(dr.epoch),
      running == 0,
      unseenInput,
      log' = log.append({ ...driverEntry("turn_started", dr.epoch), turn: turns + 1 }),
    },
    lease' = lease,
    drivers' = drivers,
    ex' = ex,
    gw' = gw,
    crashes' = crashes,
    ghost' = ghost,
  }

  // One model call's reply, saved with its planned calls in one fenced Write. A reply that plans
  // no call is final and ends the turn in the same Write.
  action replyWith(d: str, calls: Set[str]): bool = all {
    val dr = drivers.get(d)
    val t = running
    all {
      dr.phase == "active",
      fenceOk(dr.epoch),
      t > 0,
      not(cancelled(t)),
      CALLS.forall(c => (planned(c) and turnOf(c) == t) implies finished(c)),
      calls.forall(c => not(planned(c))),
      val plans = callEntries(calls, { ...driverEntry("tool_planned", dr.epoch), turn: t })
      val end = if (calls == Set()) [{ ...driverEntry("turn_ended", dr.epoch), turn: t, status: "done" }] else []
      log' = log.append({ ...driverEntry("model_reply", dr.epoch), turn: t }).concat(plans).concat(end),
    },
    lease' = lease,
    drivers' = drivers,
    ex' = ex,
    gw' = gw,
    crashes' = crashes,
    ghost' = ghost,
  }

  action reply(d: str): bool =
    nondet calls = CALLS.filter(c => not(planned(c))).powerset().oneOf()
    replyWith(d, calls)

  // RunTool: a planned call that never started, at most once per epoch. The driver does not read
  // its lease here; the executor's fenced write does.
  action sendRun(d: str, c: str): bool = all {
    val dr = drivers.get(d)
    all {
      dr.phase == "active",
      planned(c),
      not(startedIn(c)),
      not(finished(c)),
      not(cancelled(turnOf(c))),
      not(dr.sent.contains(c)),
      ex' = { ...ex, inbox: ex.inbox.union(Set({ kind: "run", call: c, calls: Set(), epoch: dr.epoch, driver: d })) },
      drivers' = drivers.set(d, { ...dr, sent: dr.sent.union(Set(c)) }),
    },
    log' = log,
    lease' = lease,
    gw' = gw,
    crashes' = crashes,
    ghost' = ghost,
  }

  action applyCancel(d: str): bool = all {
    val dr = drivers.get(d)
    val t = running
    all {
      dr.phase == "active",
      fenceOk(dr.epoch),
      t > 0,
      not(cancelled(t)),
      lastIdx(log, e => e.kind == "cancel_requested") > firstIdx(log, e => e.kind == "turn_started" and e.turn == t),
      log' = log
        .append({ ...driverEntry("cancel_applied", dr.epoch), turn: t })
        .append({ ...driverEntry("turn_ended", dr.epoch), turn: t, status: "cancelled" }),
    },
    lease' = lease,
    drivers' = drivers,
    ex' = ex,
    gw' = gw,
    crashes' = crashes,
    ghost' = ghost,
  }

  // KillTool for each call of a cancelled turn that has no result.
  action sendKill(d: str, c: str): bool = all {
    val dr = drivers.get(d)
    all {
      dr.phase == "active",
      planned(c),
      cancelled(turnOf(c)),
      not(finished(c)),
      not(dr.killed.contains(c)),
      ex' = { ...ex, inbox: ex.inbox.union(Set({ kind: "kill", call: c, calls: Set(), epoch: dr.epoch, driver: d })) },
      drivers' = drivers.set(d, { ...dr, killed: dr.killed.union(Set(c)) }),
    },
    log' = log,
    lease' = lease,
    gw' = gw,
    crashes' = crashes,
    ghost' = ghost,
  }

  action compact(d: str): bool = all {
    val dr = drivers.get(d)
    val k = boundary
    all {
      dr.phase == "active",
      fenceOk(dr.epoch),
      not(anyIn(log, e => e.kind == "checkpoint")),
      k > 0,
      log' = log.append({ ...driverEntry("checkpoint", dr.epoch), covers: k }),
    },
    lease' = lease,
    drivers' = drivers,
    ex' = ex,
    gw' = gw,
    crashes' = crashes,
    ghost' = ghost,
  }

  // The holder stops renewing (a pause, a slow disk, a partition) and its lease runs out while
  // it still thinks it holds the session.
  action pause(d: str): bool = all {
    val dr = drivers.get(d)
    all {
      dr.phase != "idle",
      fenceOk(dr.epoch),
      lease' = { ...lease, live: false },
    },
    log' = log,
    drivers' = drivers,
    ex' = ex,
    gw' = gw,
    crashes' = crashes,
    ghost' = ghost,
  }

  // A driver still waiting for its Reconcile asks again once the executor holds none of its
  // epoch: a restarted executor dropped the first.
  action resendReconcile(d: str): bool = all {
    val dr = drivers.get(d)
    all {
      dr.phase == "reconciling",
      not(ex.inbox.exists(c => c.kind == "reconcile" and c.driver == d and c.epoch == dr.epoch)),
      ex' = { ...ex, inbox: ex.inbox.union(Set({ kind: "reconcile", call: "", calls: unfinishedStarted, epoch: dr.epoch, driver: d })) },
    },
    log' = log,
    lease' = lease,
    drivers' = drivers,
    gw' = gw,
    crashes' = crashes,
    ghost' = ghost,
  }

  // A refused write or renewal tells the driver it lost the lease; it drops the session.
  action driverFenced(d: str): bool = all {
    val dr = drivers.get(d)
    all {
      dr.phase != "idle",
      not(fenceOk(dr.epoch)),
      drivers' = drivers.set(d, IDLE),
    },
    log' = log,
    lease' = lease,
    ex' = ex,
    gw' = gw,
    crashes' = crashes,
    ghost' = ghost,
  }

  action driverCrash(d: str): bool = all {
    crashes < MAX_CRASHES,
    drivers.get(d).phase != "idle",
    drivers' = drivers.set(d, IDLE),
    crashes' = crashes + 1,
    log' = log,
    lease' = lease,
    ex' = ex,
    gw' = gw,
    ghost' = ghost,
  }

  // The lease of a crashed holder runs out.
  action expireOrphan: bool = all {
    lease.live,
    DRIVERS.forall(d => drivers.get(d).phase == "idle" or drivers.get(d).epoch != lease.epoch),
    lease' = { ...lease, live: false },
    log' = log,
    drivers' = drivers,
    ex' = ex,
    gw' = gw,
    crashes' = crashes,
    ghost' = ghost,
  }

  // The executor. It handles one command at a time per session: a Run holds the session from its
  // fenced write until it releases the tool. Each command first meets the session's newest epoch:
  // one older than the newest the executor has seen is refused, and a newer one becomes the newest.

  def stale(cmd: Cmd): bool = cmd.epoch < ex.newest

  def newestWith(cmd: Cmd): int = if (cmd.epoch > ex.newest) cmd.epoch else ex.newest

  // Run, first step: a starting record, toolwrap with the tool held at its gate, then the fenced
  // tool_started, refused when the lease moved, the call's turn has cancel_applied, or the log
  // already holds the call's tool_started or result. If the write fails, the tool never runs and
  // the record goes. A stale Run, and a Run of a call with a record, are refused before any of it.
  action exRun(cmd: Cmd): bool = all {
    cmd.kind == "run",
    ex.inbox.contains(cmd),
    ex.busyCall == "",
    val inbox = ex.inbox.exclude(Set(cmd))
    if (stale(cmd)) all {
      log' = log,
      ex' = { ...ex, inbox: inbox },
    } else if (ex.records.get(cmd.call) != "none") all {
      log' = log,
      ex' = { ...ex, inbox: inbox, newest: newestWith(cmd) },
    } else if (fenceOk(cmd.epoch) and not(cancelled(turnOf(cmd.call))) and not(startedIn(cmd.call)) and not(finished(cmd.call))) all {
      log' = log.append({ ...NO_ENTRY, kind: "tool_started", author: "executor", call: cmd.call, epoch: cmd.epoch }),
      ex' = { ...ex,
        inbox: inbox,
        busyCall: cmd.call,
        busyEpoch: cmd.epoch,
        newest: newestWith(cmd),
        records: ex.records.set(cmd.call, "starting"),
      },
    } else all {
      log' = log,
      ex' = { ...ex, inbox: inbox, newest: newestWith(cmd) },
    },
    lease' = lease,
    drivers' = drivers,
    gw' = gw,
    crashes' = crashes,
    ghost' = ghost,
  }

  // The start of call c's tool under a Run of epoch e: what the log and the executor held when the
  // executor released it, after which toolwrap runs it whatever happens to the executor.
  // afterCancel: the tool_started this start follows committed after its turn's cancel_applied.
  def startOf(c: str, e: int): Start = {
    val cancelIdx = firstIdx(log, x => x.kind == "cancel_applied" and x.turn == turnOf(c))
    {
      call: c,
      epoch: e,
      afterOutcome: finished(c),
      afterNewer: newerThan(c, e),
      afterCancel: cancelIdx >= 0 and cancelIdx < lastIdx(log, x => x.kind == "tool_started" and x.call == c),
    }
  }

  // Run, second step: the executor releases the tool, and toolwrap makes the record running.
  action exStart: bool = all {
    ex.busyCall != "",
    ex' = { ...ex, busyCall: "", busyEpoch: 0, records: ex.records.set(ex.busyCall, "running") },
    ghost' = { ...ghost, starts: ghost.starts.append(startOf(ex.busyCall, ex.busyEpoch)) },
    log' = log,
    lease' = lease,
    drivers' = drivers,
    gw' = gw,
    crashes' = crashes,
  }

  // A toolwrap that holds its tool at the gate after its executor died reads the end of its
  // standard input with no go line, and records the call not_started: the tool never ran.
  action toolwrapGateClosed(c: str): bool = all {
    ex.records.get(c) == "starting",
    ex.busyCall != c,
    ex' = { ...ex, records: ex.records.set(c, "not_started") },
    log' = log,
    lease' = lease,
    drivers' = drivers,
    gw' = gw,
    crashes' = crashes,
    ghost' = ghost,
  }

  // Such a toolwrap dies instead, while the restarted executor follows it: the follower's
  // markLost records the call not_started, since the record never said running.
  action toolwrapDie(c: str): bool = all {
    ex.records.get(c) == "starting",
    ex.busyCall != c,
    ex' = { ...ex, records: ex.records.set(c, "not_started") },
    log' = log,
    lease' = lease,
    drivers' = drivers,
    gw' = gw,
    crashes' = crashes,
    ghost' = ghost,
  }

  // Reconcile: a call with no record is missing; any other, a starting record (whose toolwrap
  // lives: the restart drops one whose toolwrap died while the executor was down, and a follower
  // ends one whose toolwrap dies later) included, is live or exited, and its result comes from the
  // record. A stale Reconcile is refused, and the driver that sent it has lost its lease.
  action exReconcile(cmd: Cmd): bool = all {
    cmd.kind == "reconcile",
    ex.inbox.contains(cmd),
    ex.busyCall == "",
    val dr = drivers.get(cmd.driver)
    val mine = dr.phase == "reconciling" and dr.epoch == cmd.epoch
    val missing = cmd.calls.filter(c => ex.records.get(c) == "none")
    if (stale(cmd)) all {
      ex' = { ...ex, inbox: ex.inbox.exclude(Set(cmd)) },
      drivers' = if (mine) drivers.set(cmd.driver, IDLE) else drivers,
      ghost' = ghost,
    } else all {
      ex' = { ...ex, inbox: ex.inbox.exclude(Set(cmd)), newest: newestWith(cmd) },
      drivers' = if (mine) drivers.set(cmd.driver, { ...dr, phase: "reconciled", missing: missing }) else drivers,
      ghost' = { ...ghost, reconciledAt: CALLS.mapBy(c =>
        if (cmd.calls.contains(c) and cmd.epoch > ghost.reconciledAt.get(c)) cmd.epoch else ghost.reconciledAt.get(c)) },
    },
    log' = log,
    lease' = lease,
    gw' = gw,
    crashes' = crashes,
  }

  // Kill, for a cancel: a running call's group is stopped and the call recorded cancelled; a call
  // whose record says starting has its toolwrap killed, which keeps the gate shut, and is recorded
  // not_started. A stale Kill is refused.
  action exKill(cmd: Cmd): bool = all {
    cmd.kind == "kill",
    ex.inbox.contains(cmd),
    ex.busyCall == "",
    val r = ex.records.get(cmd.call)
    ex' = if (stale(cmd)) { ...ex, inbox: ex.inbox.exclude(Set(cmd)) } else { ...ex,
      inbox: ex.inbox.exclude(Set(cmd)),
      newest: newestWith(cmd),
      records:
        if (r == "running") ex.records.set(cmd.call, "cancelled")
        else if (r == "starting") ex.records.set(cmd.call, "not_started")
        else ex.records,
    },
    log' = log,
    lease' = lease,
    drivers' = drivers,
    gw' = gw,
    crashes' = crashes,
    ghost' = ghost,
  }

  action procExit(c: str): bool = all {
    ex.records.get(c) == "running",
    ex' = { ...ex, records: ex.records.set(c, "ok") },
    log' = log,
    lease' = lease,
    drivers' = drivers,
    gw' = gw,
    crashes' = crashes,
    ghost' = ghost,
  }

  def exited(r: str): bool = r == "ok" or r == "cancelled" or r == "not_started"

  // AppendResult from an exited record, unfenced: a fact about what a process did, or that the
  // tool never ran. The log keeps one result per call.
  action exCollect(c: str): bool = all {
    val r = ex.records.get(c)
    all {
      exited(r),
      not(finished(c)),
      log' = log.append({ ...NO_ENTRY, kind: "tool_result", author: "executor", call: c, status: r, epoch: startedEpoch(c) }),
    },
    lease' = lease,
    drivers' = drivers,
    ex' = ex,
    gw' = gw,
    crashes' = crashes,
    ghost' = ghost,
  }

  // Once the log holds a call's result, the executor deletes the call's record.
  action exForget(c: str): bool = all {
    exited(ex.records.get(c)),
    finished(c),
    ex' = { ...ex, records: ex.records.set(c, "none") },
    log' = log,
    lease' = lease,
    drivers' = drivers,
    gw' = gw,
    crashes' = crashes,
    ghost' = ghost,
  }

  // The calls whose records say starting.
  pure def startingIn(records: str -> str): Set[str] = CALLS.filter(c => records.get(c) == "starting")

  // records with each call of dropped set to none.
  pure def without(records: str -> str, dropped: Set[str]): str -> str =
    CALLS.mapBy(c => if (dropped.contains(c)) "none" else records.get(c))

  // The records an executor crash leaves, before the restart's scan: a Run between its fenced write
  // and its release had either written the go line (released: toolwrap releases the tool and makes
  // the record running) or not, and its toolwrap holds the tool at the gate.
  def crashRecords(released: bool): str -> str =
    if (released and ex.busyCall != "") ex.records.set(ex.busyCall, "running") else ex.records

  // The executor process dies and restarts: its memory goes; toolwrap, the records and the file of
  // the newest epoch stay. At the restart the executor follows each starting record whose toolwrap
  // lives, and drops each one whose toolwrap died while it was down (dropped), which then counts
  // as none.
  action exCrashWith(released: bool, dropped: Set[str]): bool = all {
    crashes < MAX_CRASHES,
    ex.inbox != Set() or ex.busyCall != "",
    released implies ex.busyCall != "",
    dropped.subseteq(startingIn(crashRecords(released))),
    ex' = { ...ex, inbox: Set(), busyCall: "", busyEpoch: 0, records: without(crashRecords(released), dropped) },
    ghost' = if (released) { ...ghost, starts: ghost.starts.append(startOf(ex.busyCall, ex.busyEpoch)) } else ghost,
    crashes' = crashes + 1,
    log' = log,
    lease' = lease,
    drivers' = drivers,
    gw' = gw,
  }

  action exCrash: bool =
    nondet released = Set(false, true).oneOf()
    nondet dropped = startingIn(crashRecords(released)).powerset().oneOf()
    exCrashWith(released, dropped)

  // The records a crash inside a Run leaves after the spawn and before the fenced write.
  def runCrashRecords(cmd: Cmd): str -> str =
    if (cmd.kind == "run") ex.records.set(cmd.call, "starting") else ex.records

  // The executor dies inside a Run, after it spawned toolwrap and before the fenced write: the log
  // has no tool_started, and toolwrap holds the tool at its gate. The restart drops each starting
  // record whose toolwrap died while the executor was down (dropped).
  action exRunCrash(cmd: Cmd, dropped: Set[str]): bool = all {
    crashes < MAX_CRASHES,
    cmd.kind == "run",
    ex.inbox.contains(cmd),
    ex.busyCall == "",
    not(stale(cmd)),
    ex.records.get(cmd.call) == "none",
    dropped.subseteq(startingIn(runCrashRecords(cmd))),
    ex' = { inbox: Set(), busyCall: "", busyEpoch: 0, newest: newestWith(cmd), records: without(runCrashRecords(cmd), dropped) },
    crashes' = crashes + 1,
    log' = log,
    lease' = lease,
    drivers' = drivers,
    gw' = gw,
    ghost' = ghost,
  }

  // The executor's machine dies: the processes, the records and the file of the newest epoch go
  // with it.
  action machineLost: bool = all {
    crashes < MAX_CRASHES,
    ex.inbox != Set() or ex.busyCall != "" or CALLS.exists(c => ex.records.get(c) != "none"),
    ex' = { inbox: Set(), busyCall: "", busyEpoch: 0, newest: 0, records: CALLS.mapBy(_ => "none") },
    crashes' = crashes + 1,
    log' = log,
    lease' = lease,
    drivers' = drivers,
    gw' = gw,
    ghost' = ghost,
  }

  action init = all {
    log' = [],
    lease' = { epoch: 0, live: false },
    drivers' = DRIVERS.mapBy(_ => IDLE),
    ex' = { inbox: Set(), busyCall: "", busyEpoch: 0, newest: 0, records: CALLS.mapBy(_ => "none") },
    gw' = { pending: Set(), toAck: Set(), acked: Set(), sends: DELIVERIES.mapBy(_ => 0), cancelSent: false },
    crashes' = 0,
    ghost' = { reconciledAt: CALLS.mapBy(_ => 0), starts: [], dupSeen: false },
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
      reply(d),
      applyCancel(d),
      compact(d),
      nondet c = CALLS.oneOf()
      any { sendRun(d, c), sendKill(d, c) },
      resendReconcile(d),
      driverFenced(d),
    }

  action executorStep = any {
    all {
      ex.inbox != Set(),
      nondet cmd = ex.inbox.oneOf()
      any { exRun(cmd), exReconcile(cmd), exKill(cmd) },
    },
    exStart,
    nondet c = CALLS.oneOf()
    any { procExit(c), exCollect(c), exForget(c) },
  }

  action progress = any { gatewayStep, driverStep, executorStep, expireOrphan }

  // Crashes, lease losses, and what an orphan toolwrap does after its executor crashed.
  action fault = any {
    gwCrash,
    nondet d = DRIVERS.oneOf()
    any { pause(d), driverCrash(d) },
    exCrash,
    exCrash,
    all {
      ex.inbox != Set(),
      nondet cmd = ex.inbox.oneOf()
      nondet dropped = startingIn(runCrashRecords(cmd)).powerset().oneOf()
      exRunCrash(cmd, dropped),
    },
    machineLost,
    nondet c = CALLS.oneOf()
    any { toolwrapGateClosed(c), toolwrapDie(c) },
  }

  // Each disjunct listed twice is the same disjunct, so TLC explores the same behaviours; the
  // copies only weight sampled runs. progress is listed seven times, so a run takes a fault on
  // about one step in eight and reaches the long recovery paths before both leases are spent.
  // exCrash is listed twice, and toolwrapGateClosed and toolwrapDie sit with the faults, so that an
  // executor crash inside a Run's release window happens, and its orphan toolwrap stays starting
  // long enough for a new driver to reconcile it.
  action step = any { progress, progress, progress, progress, progress, progress, progress, fault }

  // Properties.

  // An acknowledged input is in the log exactly once, and no delivery is in it twice.
  val NoLostInput = DELIVERIES.forall(u => inputCount(u) <= 1 and (gw.acked.contains(u) implies inputCount(u) == 1))

  // The log holds at most one tool_result per call. The executor deletes a call's record once the
  // log holds its result, so a later Reconcile of that call answers missing; the driver marks only
  // calls with no result, and that rule keeps this property.
  val OneResultPerCall = CALLS.forall(c => countIn(log, e => e.kind == "tool_result" and e.call == c) <= 1)

  // Each call's process starts at most once, and never after the log holds the call's outcome:
  // a may-have-run result is the call's one possible run.
  val NoSecondStart =
    CALLS.forall(c => ghost.starts.select(s => s.call == c).length() <= 1) and
    ghost.starts.foldl(true, (b, s) => b and not(s.afterOutcome))

  // Every driver write committed while the lease row held the writer's epoch, unexpired.
  val FencedWrites = log.foldl(true, (b, e) => b and (e.author == "driver" implies (e.epoch == e.headEpoch and e.headLive)))

  // No checkpoint covers a planned call without its result.
  val CheckpointKeepsPairs = log.foldl(true, (b, e) => b and (e.kind == "checkpoint" implies pairsKept(e.covers)))

  // A call is marked may-have-run only while the executor holds no record of its process.
  val MayHaveRunOnlyWithoutRecord =
    log.foldl(true, (b, e) => b and ((e.kind == "tool_result" and e.status == "may_have_run") implies ex.records.get(e.call) == "none"))

  // No process starts after a newer epoch reconciled its call or wrote in the session.
  val NoStartAfterNewerReconcile = ghost.starts.foldl(true, (b, s) => b and not(s.afterNewer))

  // No tool process starts whose tool_started committed after its turn's cancel_applied. A call
  // whose tool_started came first was running at the cancel; its Kill waits behind its Run.
  val NoStartAfterCancel = ghost.starts.foldl(true, (b, s) => b and not(s.afterCancel))

  // An executor result says not_started only for a call whose tool was never released: the model
  // is never told that a tool which may have run did not.
  val NotStartedOnlyWithoutStart =
    log.foldl(true, (b, e) => b and ((e.kind == "tool_result" and e.status == "not_started") implies ghost.starts.select(s => s.call == e.call).length() == 0))

  // Witnesses: states each property must reach to say anything.

  val duplicateAcknowledged = ghost.dupSeen and gw.acked.contains("u1")

  val staleDriverActive = DRIVERS.exists(d => drivers.get(d).phase == "active" and drivers.get(d).epoch < lease.epoch)

  // A newer epoch reconciled a running call and the executor then logged its real result.
  val attachedAfterReconcile = CALLS.exists(c => ghost.reconciledAt.get(c) > startedEpoch(c) and anyIn(log, e => e.kind == "tool_result" and e.author == "executor" and e.call == c))

  val mayHaveRunMarked = anyIn(log, e => e.kind == "tool_result" and e.status == "may_have_run")

  val checkpointCoversCall = anyIn(log, e => e.kind == "checkpoint" and CALLS.exists(c => planned(c) and plannedIdx(c) < e.covers))

  val cancelKilledRunning = anyIn(log, e => e.kind == "tool_result" and e.status == "cancelled")

  // A newer epoch reconciled a call whose toolwrap holds its tool at the gate after its executor
  // crashed.
  val attachedWhileStarting = CALLS.exists(c => ex.records.get(c) == "starting" and ghost.reconciledAt.get(c) > startedEpoch(c))

  val notStartedReported = anyIn(log, e => e.kind == "tool_result" and e.status == "not_started")

  // Scripted runs.

  run duplicateDeliveryTest =
    init
      .then(clientSend("u1"))
      .then(gwCommit("u1"))
      .then(gwAck("u1"))
      .then(clientSend("u1"))
      .then(gwCommit("u1"))
      .then(gwAck("u1"))
      .expect(inputCount("u1") == 1 and duplicateAcknowledged and NoLostInput)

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
      .expect(staleDriverActive and not(fenceOk(drivers.get("d1").epoch)))
      .then(driverFenced("d1"))
      .expect(all {
        not(mayHaveRunMarked),
        attachedAfterReconcile,
        drivers.get("d1") == IDLE,
        ghost.starts.length() == 1,
        NoSecondStart,
        NoStartAfterNewerReconcile,
      })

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
      .expect(mayHaveRunMarked and MayHaveRunOnlyWithoutRecord and NoSecondStart)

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
      .expect(ghost.starts == [{ call: "c1", epoch: 2, afterOutcome: false, afterNewer: false, afterCancel: false }])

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
      .expect(cancelKilledRunning and turnEnded(1) and NoStartAfterCancel)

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
      .expect(not(startedIn("c1")) and ex.busyCall == "" and ex.inbox == Set())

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
        not(mayHaveRunMarked),
        attachedAfterReconcile,
        ghost.starts.length() == 1,
        ex.records.get("c1") == "none",
        NoSecondStart,
        NoStartAfterNewerReconcile,
        MayHaveRunOnlyWithoutRecord,
      })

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
      .then(exReconcile({ kind: "reconcile", call: "", calls: Set("c1"), epoch: 2, driver: "d2" }))
      .expect(attachedWhileStarting)
      .then(markMayHaveRun("d2"))
      .then(toolwrapGateClosed("c1"))
      .then(exCollect("c1"))
      .expect(all {
        notStartedReported,
        not(mayHaveRunMarked),
        ghost.starts.length() == 0,
        NotStartedOnlyWithoutStart,
        MayHaveRunOnlyWithoutRecord,
      })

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
      .expect(mayHaveRunMarked and MayHaveRunOnlyWithoutRecord and NoSecondStart)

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
      .expect(notStartedReported and not(mayHaveRunMarked) and ghost.starts.length() == 0 and NotStartedOnlyWithoutStart)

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
      .expect(notStartedReported and finished("c1") and turnEnded(1) and ghost.starts.length() == 0 and NotStartedOnlyWithoutStart)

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
      .expect(drivers.get("d2").missing == Set("c1"))
      .then(markMayHaveRun("d2"))
      .expect(not(mayHaveRunMarked) and MayHaveRunOnlyWithoutRecord and NoSecondStart)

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
      .expect(ex.records.get("c1") == "running" and ex.newest == 2)
      .then(markMayHaveRun("d2"))
      .then(sendKill("d2", "c1"))
      .then(exKill({ kind: "kill", call: "c1", calls: Set(), epoch: 2, driver: "d2" }))
      .expect(ex.records.get("c1") == "cancelled")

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
      .expect(not(startedIn("c1")) and notStartedReported and ghost.starts.length() == 0 and NotStartedOnlyWithoutStart)

  // Found by PlanA13; the ci leg's random runs did not find it. d1's Run of c1 dies before its
  // fenced write, and d2 takes the session with c1 not started and sends its own Run. toolwrap
  // records c1 not_started, its result reaches the log and the record goes. d2's Run then reaches
  // the executor: its fenced write is refused, because the log already holds c1's result, so the
  // tool never runs. Without that refusal the tool starts after its not_started result.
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
      .expect(drivers.get("d2").phase == "active")
      .then(sendRun("d2", "c1"))
      .then(toolwrapGateClosed("c1"))
      .then(exCollect("c1"))
      .then(exForget("c1"))
      .then(exRun({ kind: "run", call: "c1", calls: Set(), epoch: 2, driver: "d2" }))
      .expect(all {
        not(startedIn("c1")),
        ex.busyCall == "",
        ex.records.get("c1") == "none",
        ghost.starts.length() == 0,
        NoSecondStart,
        NotStartedOnlyWithoutStart,
        OneResultPerCall,
      })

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
      .expect(log[2].kind == "model_reply" and log[4].covers == 2 and CheckpointKeepsPairs)
}
