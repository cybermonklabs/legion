// -*- mode: Bluespec; -*-
/// How Dispatch's status changes reach the Legion daemon: Dispatch's event log and its publisher,
/// the notification stream, the daemon's durable Dispatch consumer and its stored position, the
/// give-up of a message whose handling keeps failing, the failure sweep, and the issue reconcile
/// that reads an issue again from Dispatch where the intake knows it lost an event. README.md names
/// the Go each action states and what the model leaves out.
module dispatch_intake {
  // ---------------------------------------------------------------------------------------------
  // Bounds.
  // ---------------------------------------------------------------------------------------------

  /// A parent and its one child.
  pure val PARENT = "P"
  pure val CHILD = "C"
  pure val ISSUES = Set(PARENT, CHILD)

  pure val TODO = "todo"
  pure val BACKLOG = "backlog"
  pure val DONE = "done"
  pure val STATUSES = Set(TODO, BACKLOG, DONE)

  /// What the environment may do in one behaviour.
  type Budget = {
    writes: int,     // status changes a person makes in Dispatch
    copies: int,     // events Dispatch publishes a second time (its two subject forms)
    failures: int,   // failed handlings of a delivered message
    drops: int,      // losses of the durable consumer on the server
    expiries: int,   // messages the stream's retention deletes while no consumer reads them
    restarts: int,   // daemon restarts
    replays: int,    // an operator's replays of given-up messages (GiveUps.Replay)
  }

  const BUDGET: Budget

  /// The most events the writes can commit: a reopen under a closed parent commits two.
  pure val MAX_EVENTS = 2 * BUDGET.writes

  // ---------------------------------------------------------------------------------------------
  // State.
  // ---------------------------------------------------------------------------------------------

  /// An issue's status and its sequence: Dispatch's row (dispatch.IssueSummary's Status and
  /// LastSeq), or the daemon's copy (record.Issue's DispatchStatus and LastDispatchSeq).
  type Row = { status: str, seq: int }

  /// One event of Dispatch's log: the issue it moved, and the issue as the event left it. Every
  /// event carries the whole issue (record.Issue.DispatchStatus). Its id is its index plus one.
  type Event = { issue: str, status: str, seq: int }

  /// One message of the notification stream: the event it carries, and whether the stream's
  /// retention deleted it.
  type Message = { event: int, gone: bool }

  /// A message delivered to the consumer and not yet acknowledged: its stream index, and whether
  /// one of its handlings failed (it was naked and waits for its next delivery).
  type Delivery = { at: int, naked: bool }

  /// What the daemon keeps in Postgres of its intake: the stream index of the last message it
  /// applied or gave up (recordStreamPosition; -1 for none), the event ids it applied
  /// (processed_events), the stream indexes with an open failure (intake_failures), and the given-up
  /// messages no replay has taken yet.
  type Intake = { position: int, processed: Set[int], open: Set[int], givenUp: Set[int] }

  /// A row of Dispatch the listing held for the consumer to catch up (admit's applySummary with
  /// hold set, and holdDeferred): the issue, the row, the stream index the consumer must reach, and
  /// whether the hold waits for the events the stream holds of the issue (waits). An issue
  /// reconcile's row that moves the copy waits: those events carry the move's author. A boot
  /// listing's row waits whatever it shows: the listing carries no links, so admission holds it
  /// unapplied, and the events the stream holds apply in their order before it, as live delivery
  /// applies them. An issue reconcile's level row is applied at once and waits for nothing.
  type Held = { issue: str, row: Row, target: int, waits: bool }

  /// What the issue reconcile owes (the daemon's issueReconcileOwed, kept in memory): every issue,
  /// or these; whether the read it owes is the boot's listing (boot), whose rows carry no links;
  /// and the rows admission holds for the consumer to catch up, in memory too.
  type Owed = { every: bool, issues: Set[str], boot: bool, held: Set[Held] }

  /// Observations, never daemon decisions: the highest sequence of each issue the daemon has seen
  /// Dispatch hold, by an event it applied or a read of Dispatch; how often each event changed
  /// the daemon's copy; and whether an event was applied below a sequence the daemon had seen.
  type Watch = { known: str -> int, applied: int -> int, regressed: bool }

  /// Dispatch's issues and its event log.
  var dispatch: str -> Row
  var log: List[Event]
  /// How many events of the log Dispatch's publisher has published, in order.
  var published: int
  var stream: List[Message]
  /// The durable consumer: whether it exists on the server, and the stream index it delivers next.
  var consumer: { exists: bool, next: int }
  var deliveries: Set[Delivery]
  var intake: Intake
  /// The daemon's copy of each issue.
  var records: str -> Row
  var owed: Owed
  var spent: Budget
  var watch: Watch

  // ---------------------------------------------------------------------------------------------
  // Rules.
  // ---------------------------------------------------------------------------------------------

  pure def max(a: int, b: int): int = if (a > b) a else b

  pure val NONE_OWED: Owed = { every: false, issues: Set(), boot: false, held: Set() }

  def eventOf(id: int): Event = log[id - 1]

  def issueAt(at: int): str = eventOf(stream[at].event).issue

  /// Dispatch's rows and log after it moves issue i to status: the row's sequence goes up by one,
  /// and the log gains the event.
  pure def commit(rows: str -> Row, events: List[Event], i: str, status: str): (str -> Row, List[Event]) = {
    val row = { status: status, seq: rows.get(i).seq + 1 }
    (rows.set(i, row), events.append({ issue: i, status: status, seq: row.seq }))
  }

  /// The daemon applies event id (readDispatchFact, consume.go:1573-1638, then the engine's
  /// Outdates check, engine_dispatch.go:108): an event applied before is a duplicate; one at or
  /// below the copy's sequence is outdated and changes nothing; any other moves the copy. waited
  /// says the stream delivers the event while admission holds a row of its issue for the consumer to
  /// reach it, which is what the hold waits for: such an event may apply below a row the daemon
  /// read. Any other event that applies below a row the daemon has read of its issue moves the copy
  /// back to a state Dispatch has left (Watch.regressed).
  def applied(id: int, waited: bool): { records: str -> Row, processed: Set[int], watch: Watch } = {
    val e = eventOf(id)
    if (intake.processed.contains(id))
      { records: records, processed: intake.processed, watch: watch }
    else if (e.seq <= records.get(e.issue).seq)
      { records: records, processed: intake.processed.union(Set(id)), watch: watch }
    else
      {
        records: records.set(e.issue, { status: e.status, seq: e.seq }),
        processed: intake.processed.union(Set(id)),
        watch: {
          known: watch.known.set(e.issue, max(watch.known.get(e.issue), e.seq)),
          applied: watch.applied.set(id, watch.applied.get(id) + 1),
          regressed: watch.regressed or (e.seq < watch.known.get(e.issue) and not(waited)),
        },
      }
  }

  /// Whether the stream delivers the message at index at while admission holds a row of its issue
  /// that waits for those events: they then apply in their order before the row.
  def holdWaitsFor(at: int): bool = owed.held.exists(h => h.issue == issueAt(at) and h.waits)

  /// Whether a replay of the given-up message at index at may apply now: no row of its issue is held.
  def replayWaits(at: int): bool = not(owed.held.exists(h => h.issue == issueAt(at)))

  /// Whether admission holds a row the issue reconcile read for the consumer, rather than applying
  /// it at once: a row that moves the copy's status is held; a level row, which moves nothing an
  /// event would move and carries the read's links, is applied at once (admit's summaryLevel and
  /// LinksKnown), so the copy takes its sequence. The boot listing's rows carry no links, and every
  /// one behind the copy is held (bootHoldsRow).
  pure def holdsRow(copy: Row, row: Row): bool = row.seq > copy.seq and row.status != copy.status

  /// Whether admission holds a row the boot's listing read for the consumer: every row behind the
  /// copy, level or not (applySummary with hold set and no links).
  pure def bootHoldsRow(copy: Row, row: Row): bool = row.seq > copy.seq

  /// The give-up's wake of the issue reconcile (wakeOnGiveUps, giveup.go:524-548, which calls
  /// ConsumerSpec.DispatchGivenUp, the daemon's wakeIssueReconcile, issue_reconcile.go:56-64).
  pure def oweOnGiveUp(o: Owed, issue: str): Owed = { ...o, issues: o.issues.union(Set(issue)) }

  /// The daemon's copy of an issue after the issue reconcile reads Dispatch's row of it
  /// (reconcileIssues, issue_reconcile.go:241-360): a row past the copy that shows another status
  /// is applied as the boot's listing applies it (issueStale, :147-153); a row past the copy that
  /// shows the same status is level, and the copy takes the row's sequence, so no older event
  /// applies after it.
  pure def reread(copy: Row, row: Row): Row =
    if (row.seq <= copy.seq) copy
    else if (row.status != copy.status) row
    else { ...copy, seq: row.seq }

  // ---------------------------------------------------------------------------------------------
  // Init.
  // ---------------------------------------------------------------------------------------------

  action init = all {
    // Both issues are open and the daemon's copies are level with Dispatch.
    dispatch' = ISSUES.mapBy(_ => { status: TODO, seq: 1 }),
    log' = List(),
    published' = 0,
    stream' = List(),
    consumer' = { exists: true, next: 0 },
    deliveries' = Set(),
    intake' = { position: -1, processed: Set(), open: Set(), givenUp: Set() },
    records' = ISSUES.mapBy(_ => { status: TODO, seq: 1 }),
    owed' = NONE_OWED,
    spent' = { writes: 0, copies: 0, failures: 0, drops: 0, expiries: 0, restarts: 0, replays: 0 },
    watch' = { known: ISSUES.mapBy(_ => 1), applied: 1.to(MAX_EVENTS).mapBy(_ => 0), regressed: false },
  }

  // ---------------------------------------------------------------------------------------------
  // Dispatch.
  // ---------------------------------------------------------------------------------------------

  /// A person's status change of issue i, under the parent rule: a parent's close is refused while
  /// its child is open, and a child's reopen under a closed parent passes include_parent, which
  /// moves the parent into work first (status_change.go:312-325: each ancestor not in work is a
  /// write step of its own, before the named issue's), one event per row it changes.
  action write(i: str, status: str): bool = all {
    spent.writes < BUDGET.writes,
    dispatch.get(i).status != status,
    not(i == PARENT and status == DONE and dispatch.get(CHILD).status != DONE),
    val reopensParent = i == CHILD and dispatch.get(CHILD).status == DONE and status != DONE and
      dispatch.get(PARENT).status == DONE
    val first = if (reopensParent) commit(dispatch, log, PARENT, TODO) else (dispatch, log)
    val second = commit(first._1, first._2, i, status)
    all {
      dispatch' = second._1,
      log' = second._2,
    },
    spent' = { ...spent, writes: spent.writes + 1 },
    published' = published, stream' = stream, consumer' = consumer, deliveries' = deliveries,
    intake' = intake, records' = records, owed' = owed, watch' = watch,
  }

  /// Dispatch's publisher puts the next event of its log on the stream, once or, under its two
  /// subject forms, twice (dispatch://INFRA-3862; consume.go's logDuplicate says both copies reach
  /// the Dispatch durable).
  action publish(twice: bool): bool = all {
    published < log.length(),
    twice implies spent.copies < BUDGET.copies,
    val m = { event: published + 1, gone: false }
    stream' = if (twice) stream.append(m).append(m) else stream.append(m),
    published' = published + 1,
    spent' = if (twice) { ...spent, copies: spent.copies + 1 } else spent,
    dispatch' = dispatch, log' = log, consumer' = consumer, deliveries' = deliveries,
    intake' = intake, records' = records, owed' = owed, watch' = watch,
  }

  // ---------------------------------------------------------------------------------------------
  // The stream and the durable consumer.
  // ---------------------------------------------------------------------------------------------

  /// The consumer delivers its next message, once the message it delivered before was acknowledged
  /// or naked: the intake handles one delivery at a time (consumeConsumer, consume.go:979). A
  /// message the retention deleted is passed over.
  action deliver: bool = all {
    consumer.exists,
    consumer.next < stream.length(),
    deliveries.forall(d => d.naked),
    consumer' = { ...consumer, next: consumer.next + 1 },
    deliveries' = if (stream[consumer.next].gone) deliveries
      else deliveries.union(Set({ at: consumer.next, naked: false })),
    dispatch' = dispatch, log' = log, published' = published, stream' = stream,
    intake' = intake, records' = records, owed' = owed, spent' = spent, watch' = watch,
  }

  /// The consumer goes from the server (a hub move, a stream made again): it is made again from the
  /// daemon's stored position (createConsumer).
  action dropConsumer: bool = all {
    consumer.exists,
    spent.drops < BUDGET.drops,
    consumer' = { ...consumer, exists: false },
    deliveries' = Set(),
    spent' = { ...spent, drops: spent.drops + 1 },
    dispatch' = dispatch, log' = log, published' = published, stream' = stream,
    intake' = intake, records' = records, owed' = owed, watch' = watch,
  }

  /// The stream's retention deletes its oldest message while no consumer reads it. README.md
  /// states the assumption that a consumer that exists never falls 72 hours behind.
  action expire: bool = all {
    not(consumer.exists),
    spent.expiries < BUDGET.expiries,
    val alive = stream.indices().filter(k => not(stream[k].gone))
    all {
      alive != Set(),
      val k = alive.fold(stream.length(), (a, b) => if (b < a) b else a)
      stream' = stream.replaceAt(k, { ...stream[k], gone: true }),
    },
    spent' = { ...spent, expiries: spent.expiries + 1 },
    dispatch' = dispatch, log' = log, published' = published, consumer' = consumer,
    deliveries' = deliveries, intake' = intake, records' = records, owed' = owed, watch' = watch,
  }

  /// The daemon makes the missing consumer (createConsumer, consume.go:622-659): at its stored
  /// position, delivering that message again, or at the next message where it stores none. A
  /// consumer made at the next message, or at a position the stream has deleted, may have passed
  /// events it never delivered, so it tells the issue reconcile to read every issue (toldOfGap,
  /// consume.go:632 and :656, which calls the daemon's wakeIssueRelist, issue_reconcile.go:69-74).
  action createConsumer: bool = all {
    not(consumer.exists),
    val gap = if (intake.position < 0) true else stream[intake.position].gone
    all {
      consumer' = { exists: true, next: if (intake.position < 0) stream.length() else intake.position },
      owed' = if (gap) { ...owed, every: true } else owed,
    },
    dispatch' = dispatch, log' = log, published' = published, stream' = stream,
    deliveries' = deliveries, intake' = intake, records' = records, spent' = spent, watch' = watch,
  }

  // ---------------------------------------------------------------------------------------------
  // The daemon's intake.
  // ---------------------------------------------------------------------------------------------

  /// A delivered message's handling succeeds: the daemon reads the event back from Dispatch
  /// (readDispatchFact), applies the fact as Dispatch stores it, deletes any open failure of the
  /// message, and acknowledges it.
  action handle(d: Delivery): bool = all {
    deliveries.contains(d),
    val after = applied(stream[d.at].event, holdWaitsFor(d.at))
    all {
      records' = after.records,
      watch' = after.watch,
      intake' = { ...intake, position: max(intake.position, d.at), processed: after.processed,
        open: intake.open.exclude(Set(d.at)) },
    },
    deliveries' = deliveries.exclude(Set(d)),
    dispatch' = dispatch, log' = log, published' = published, stream' = stream,
    consumer' = consumer, owed' = owed, spent' = spent,
  }

  /// A delivered message's handling fails (a read-back Dispatch does not answer, a decode that
  /// fails): its failure is recorded (recordFailure, giveup.go:423), and the message is naked for a
  /// later delivery.
  action handlingFails(d: Delivery): bool = all {
    deliveries.contains(d),
    not(d.naked),
    spent.failures < BUDGET.failures,
    deliveries' = deliveries.exclude(Set(d)).union(Set({ ...d, naked: true })),
    intake' = { ...intake, open: intake.open.union(Set(d.at)) },
    spent' = { ...spent, failures: spent.failures + 1 },
    dispatch' = dispatch, log' = log, published' = published, stream' = stream,
    consumer' = consumer, records' = records, owed' = owed, watch' = watch,
  }

  /// A message that failed to the bound is given up at its next delivery (consumerRun.failed,
  /// giveup.go:371; the model gives up at the first failure's next delivery, giveUpDue counts
  /// deliveries and an hour): it is recorded for a replay, acknowledged, and the issue reconcile
  /// is told its issue.
  action giveUp(d: Delivery): bool = all {
    deliveries.contains(d),
    d.naked,
    deliveries' = deliveries.exclude(Set(d)),
    intake' = { ...intake, position: max(intake.position, d.at), open: intake.open.exclude(Set(d.at)),
      givenUp: intake.givenUp.union(Set(d.at)) },
    owed' = oweOnGiveUp(owed, issueAt(d.at)),
    dispatch' = dispatch, log' = log, published' = published, stream' = stream,
    consumer' = consumer, records' = records, spent' = spent, watch' = watch,
  }

  /// The failure sweep gives up an open failure the consumer moved past without delivering it
  /// again, as a consumer made again past it does (failureSweep, giveup.go:584-700), and tells the
  /// issue reconcile its issue as every give-up does.
  action sweep(at: int): bool = all {
    intake.open.contains(at),
    consumer.exists,
    at < consumer.next,
    not(deliveries.exists(d => d.at == at)),
    intake' = { ...intake, open: intake.open.exclude(Set(at)), givenUp: intake.givenUp.union(Set(at)) },
    owed' = oweOnGiveUp(owed, issueAt(at)),
    dispatch' = dispatch, log' = log, published' = published, stream' = stream,
    consumer' = consumer, deliveries' = deliveries, records' = records, spent' = spent, watch' = watch,
  }

  /// An operator's or the controller's replay of a given-up message (GiveUps.Replay): the same
  /// read-back and apply as a delivery's. A replay of a message whose issue admission holds a row of
  /// waits for that row's release (replayWaits): the held row is newer than the replayed event, and
  /// the hold waits only for what the stream delivers. GiveUps.Replay answers such a replay failed
  /// with intake.ReplayHeldError and leaves the give-up open (cybermonklabs/legion#10366).
  action replay(at: int): bool = all {
    intake.givenUp.contains(at),
    spent.replays < BUDGET.replays,
    replayWaits(at),
    val after = applied(stream[at].event, false)
    all {
      records' = after.records,
      watch' = after.watch,
      intake' = { ...intake, processed: after.processed, givenUp: intake.givenUp.exclude(Set(at)) },
    },
    spent' = { ...spent, replays: spent.replays + 1 },
    dispatch' = dispatch, log' = log, published' = published, stream' = stream,
    consumer' = consumer, deliveries' = deliveries, owed' = owed,
  }

  /// The consumer has caught up to stream index target: every message before it was delivered
  /// and acknowledged (intake.DispatchConsumerPosition.Reached).
  def caughtUpTo(target: int): bool = and {
    consumer.exists,
    consumer.next >= target,
    deliveries.forall(d => d.at >= target),
  }

  /// The daemon's copy of i after it applies row, a row of Dispatch it read, and what it has seen.
  def readApplied(i: str, row: Row): { records: str -> Row, watch: Watch } = {
    records: records.set(i, reread(records.get(i), row)),
    watch: { ...watch, known: watch.known.set(i, max(watch.known.get(i), row.seq)) },
  }

  /// One pass of the issue reconcile over what it owes (reconcileOwed, issue_reconcile.go:98-135):
  /// it reads each owed issue's row from Dispatch, or every issue's, and applies each row past the
  /// copy through the listing (reconcileListing, workflow.go:832). Admission applies a row at once
  /// where the consumer has caught up to the stream's last message (DispatchTarget). Otherwise it
  /// applies a level row at once and holds a row that moves the copy's status until the consumer
  /// catches up (admit's applySummary with hold set, and summaryLevel), so the events the stream
  /// holds of that issue apply first. The daemon has read every row it read, held or not.
  action reconcile: bool = all {
    owed.every or owed.issues != Set(),
    consumer.exists,
    val read = if (owed.every) ISSUES else owed.issues
    val target = stream.length()
    val caught = caughtUpTo(target)
    val held = read.filter(i => not(caught) and
      (if (owed.boot) bootHoldsRow(records.get(i), dispatch.get(i)) else holdsRow(records.get(i), dispatch.get(i))))
    all {
      records' = records.keys().mapBy(i =>
        if (read.contains(i) and not(held.contains(i))) reread(records.get(i), dispatch.get(i)) else records.get(i)),
      watch' = { ...watch, known: watch.known.keys().mapBy(i =>
        if (read.contains(i)) max(watch.known.get(i), dispatch.get(i).seq) else watch.known.get(i)) },
      owed' = { ...NONE_OWED, held: owed.held.union(held.map(i =>
        { issue: i, row: dispatch.get(i), target: target, waits: owed.boot or dispatch.get(i).status != records.get(i).status })) },
    },
    dispatch' = dispatch, log' = log, published' = published, stream' = stream,
    consumer' = consumer, deliveries' = deliveries, intake' = intake, spent' = spent,
  }

  /// Admission releases a held row once the consumer has caught up to it (admit's holdDeferred and
  /// its release), and applies it as the listing would have.
  action release(h: Held): bool = all {
    owed.held.contains(h),
    caughtUpTo(h.target),
    val after = readApplied(h.issue, h.row)
    all { records' = after.records, watch' = after.watch },
    owed' = { ...owed, held: owed.held.exclude(Set(h)) },
    dispatch' = dispatch, log' = log, published' = published, stream' = stream,
    consumer' = consumer, deliveries' = deliveries, intake' = intake, spent' = spent,
  }

  /// A daemon restart: what the reconcile owed and admission held was in memory and is lost, and
  /// the boot's own listing reads every issue (relistCovered, issue_reconcile.go:79-83), which the
  /// model states as a read of every issue owed. The server keeps the consumer and its
  /// unacknowledged deliveries. What the daemon has seen of each issue is what its record holds: a
  /// row it read and held was in memory, and the restarted daemon has not seen it.
  action restart: bool = all {
    spent.restarts < BUDGET.restarts,
    owed' = { every: true, issues: Set(), boot: true, held: Set() },
    spent' = { ...spent, restarts: spent.restarts + 1 },
    watch' = { ...watch, known: records.keys().mapBy(i => records.get(i).seq) },
    dispatch' = dispatch, log' = log, published' = published, stream' = stream,
    consumer' = consumer, deliveries' = deliveries, intake' = intake, records' = records,
  }

  action environment = any {
    nondet i = ISSUES.oneOf()
    nondet s = STATUSES.oneOf()
    write(i, s),
    nondet twice = Set(false, true).oneOf()
    publish(twice),
    dropConsumer,
    expire,
    restart,
    nondet at = intake.givenUp.oneOf()
    replay(at),
  }

  action daemon = any {
    deliver,
    createConsumer,
    nondet d = deliveries.oneOf()
    any { handle(d), handlingFails(d), giveUp(d) },
    nondet at = intake.open.oneOf()
    sweep(at),
    reconcile,
    nondet h = owed.held.oneOf()
    release(h),
  }

  action step = any { environment, daemon }

  // ---------------------------------------------------------------------------------------------
  // Properties.
  // ---------------------------------------------------------------------------------------------

  /// Nothing the daemon could still read is waiting: Dispatch published its whole log, the
  /// consumer exists and delivered every message, none is unacknowledged, no open failure waits for
  /// the sweep, and the reconcile owes no read. A given-up message that waits for a replay nobody
  /// owes does not count.
  val quiet: bool = and {
    published == log.length(),
    consumer.exists,
    consumer.next == stream.length(),
    deliveries == Set(),
    intake.open == Set(),
    not(owed.every),
    owed.issues == Set(),
    owed.held == Set(),
  }

  /// Every status change Dispatch commits, a reopen's ancestors included, reaches the daemon:
  /// once nothing is left to read, the daemon's copy of each issue shows Dispatch's status.
  val everyChangeReaches: bool =
    quiet implies ISSUES.forall(i => records.get(i).status == dispatch.get(i).status)

  /// Every status change is applied once: no event changes the daemon's copy twice, and no event
  /// changes it after the daemon has seen Dispatch hold a later sequence of the issue.
  val appliedOnce: bool = and {
    watch.applied.keys().forall(id => watch.applied.get(id) <= 1),
    not(watch.regressed),
  }

  /// Witness: a reopen of the child under its closed parent moved both rows, and once nothing is
  /// left to read both of the daemon's copies show them open again.
  val reopenReached: bool = and {
    quiet,
    log.indices().exists(k => k + 1 < log.length() and log[k].issue == PARENT and log[k].status == TODO and
      log[k + 1].issue == CHILD and log[k + 1].status != DONE),
    ISSUES.forall(i => records.get(i).status == dispatch.get(i).status and dispatch.get(i).status != DONE),
  }

  /// Witness: the reconcile repaired the daemon's copy after a give-up: a message was given up, and
  /// once nothing is left to read each copy is level with Dispatch's row.
  val giveUpRepaired: bool = and {
    intake.givenUp != Set(),
    quiet,
    ISSUES.forall(i => records.get(i) == dispatch.get(i)),
    dispatch.get(CHILD).seq >= 3,
  }
}
