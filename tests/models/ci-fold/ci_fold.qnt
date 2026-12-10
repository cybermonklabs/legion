// The fold of one head's CI evidence: how the record takes check-run observations and read
// answers, and how its revisions and each pull request's settlements leave it.
// tests/models/ci-fold/README.md says what the model covers and what it leaves out.
module ci_fold {
  // A check run's status, in its source's order. ABSENT is a run that GitHub has not created, or
  // that the record does not hold.
  pure val ABSENT = -1
  pure val QUEUED = 0
  pure val IN_PROGRESS = 1
  pure val COMPLETED = 2

  // A run completes with SUCCESS; the one conclusion change makes it FAILURE, a later source
  // state of that same id. NONE is the conclusion of a run that has not completed.
  pure val NONE = ""
  pure val SUCCESS = "success"
  pure val FAILURE = "failure"

  // Two check runs of one name on the head: 2 is GitHub's rerun of 1, and the higher check-run id
  // is the newer run of the name.
  pure val IDS = Set(1, 2)
  // The pull requests that can list the head.
  pure val PULL_REQUESTS = Set(1, 2)

  // The bounds that keep the reachable states few (README, "Bounds").
  pure val MAX_SEQ = 3
  // Two reads, one after the other.
  pure val MAX_READS = 2
  pure val MAX_EXPIRIES = 1
  pure val MAX_CRASHES = 1
  // A head owes at most two revisions: a third change waits before it commits.
  pure val SLOTS = 2

  // How an incoming observation or read answer stands against the state the record holds of the
  // same run (cievidence.Order).
  pure val EQUAL = 0
  pure val OLDER = 1
  pure val NEWER = 2
  pure val UNRESOLVED = 3

  // GitHub's state of one check run.
  type RunState = { status: int, conclusion: str }
  // A check-run observation: GitHub's state of one run when it changed.
  type Observation = { id: int, status: int, conclusion: str }
  // GitHub's side: each run's state, whether the one conclusion change has happened, every
  // observation it ever sent (a set that never shrinks, so each arrives late, in any order and
  // more than once) and the pull requests that list the head.
  type GitHub = {
    runs: int -> RunState,
    changed: bool,
    inflight: Set[Observation],
    pullRequests: Set[int],
  }

  // The state of one run the record holds (cievidence.CheckRun). For a completed state, `read`
  // is the read time of the read answer it came from (0 for an observation) and `seq` is the head
  // sequence of the version that took it, or that marked it unresolved; both are 0 before the run
  // completes, where CompareRun reads neither.
  type Run = { status: int, conclusion: str, unresolved: bool, read: int, seq: int }
  // An observation (read 0) or a read answer of one run, as CompareRun takes it.
  type Incoming = { status: int, conclusion: str, read: int, boundary: int }
  // The evidence record of the head in its current series. `named` is the name's run: the
  // highest check-run id the record holds (cievidence.NewestRunOfName), 0 for none.
  type Record = {
    present: bool,
    series: int,
    runs: int -> Run,
    named: int,
    complete: bool,
    readAsked: bool,
  }
  // A read of the whole head: its read time, its snapshot boundary (the head sequence when it
  // began) and GitHub's state of each run then.
  type Read = { time: int, boundary: int, answer: int -> RunState }
  type Reads = { started: int, pending: Set[Read] }

  // A revision's text: the record's projection, frozen when its version commits.
  type RunText = { status: int, conclusion: str, unresolved: bool }
  type Text = { named: int, runs: int -> RunText }
  type Revision = { series: int, seq: int, text: Text }
  // The revision loop: the owed revisions in sequence order, and the first of them where it was
  // published and a crash came before its mark (NO_REVISION otherwise).
  type Sender = { owed: List[Revision], unmarked: Revision }

  // The latest source state each check reached in the record's current series: each run's
  // highest status, the ids that reached a resolved failure, and the name's highest (id, status).
  type Reached = { series: int, status: int -> int, failed: Set[int], named: int, namedStatus: int }

  // A settlement's entry for the name: the whole run of the highest check-run id.
  type Entry = { id: int, conclusion: str, unresolved: bool }
  type Published = { generation: int, entry: Entry }
  // Publication state is separate from the current persisted per-PR projection. `entry` is the
  // claimed/published snapshot, not the bridge's input. A projection change re-arms a published
  // or claimed generation; changes before its first claim keep that generation.
  type Settlement = { generation: int, entry: Entry, marked: bool, top: int, published: Published }

  type Events = { expiries: int, crashes: int }

  var github: GitHub
  var record: Record
  var seq: int
  var reached: Reached
  var reads: Reads
  var sender: Sender
  var projections: int -> Observation
  var settlements: int -> Settlement
  var events: Events

  pure val NOT_CREATED: RunState = { status: ABSENT, conclusion: NONE }
  pure val NOT_HELD: Run = { status: ABSENT, conclusion: NONE, unresolved: false, read: 0, seq: 0 }
  pure val NO_ENTRY: Entry = { id: 0, conclusion: NONE, unresolved: false }
  pure val NO_PROJECTION: Observation = { id: 0, status: ABSENT, conclusion: NONE }
  pure val NO_SETTLEMENT: Settlement =
    { generation: 0, entry: NO_ENTRY, marked: true, top: 0, published: { generation: 0, entry: NO_ENTRY } }

  pure def noRecord(series: int): Record = {
    present: false,
    series: series,
    runs: IDS.mapBy(_ => NOT_HELD),
    named: 0,
    complete: false,
    readAsked: false,
  }

  pure def newRecord(series: int): Record = { ...noRecord(series), present: true }

  pure def text(r: Record): Text = {
    named: r.named,
    runs: IDS.mapBy(id => {
      status: r.runs.get(id).status,
      conclusion: r.runs.get(id).conclusion,
      unresolved: r.runs.get(id).unresolved,
    }),
  }

  pure val NO_REVISION: Revision = { series: 0, seq: 0, text: text(noRecord(0)) }

  // The run of the name, NOT_HELD where the record names none.
  pure def namedRunOf(r: Record): Run = if (r.named == 0) NOT_HELD else r.runs.get(r.named)

  // ---- The order of one check run (cievidence.CompareRun) ----

  // A completed read answer against a differing or unresolved completed state: newer where the
  // record took that state at or before the read's boundary.
  pure def settledByRead(held: Run, boundary: int): int =
    if (held.seq <= boundary) NEWER else UNRESOLVED

  // Status first, whether either side is a read answer; then, of two completed states: an
  // unresolved run is settled by a read answer's boundary; the same conclusion is equal; of two
  // read answers the later read is newer; a read answer settles what the record took at or before
  // its boundary; and two differing observations are unresolved. The model has no start or
  // completion times, so one status and conclusion is one observation.
  pure def compareRun(held: Run, incoming: Incoming): int =
    if (incoming.status > held.status) NEWER
    else if (incoming.status < held.status) OLDER
    else if (held.status < COMPLETED) EQUAL
    else if (held.unresolved and incoming.read > 0) settledByRead(held, incoming.boundary)
    else if (held.conclusion == incoming.conclusion) EQUAL
    else if (held.read > 0 and incoming.read > 0)
      if (incoming.read > held.read) NEWER else if (incoming.read < held.read) OLDER else UNRESOLVED
    else if (incoming.read > 0) settledByRead(held, incoming.boundary)
    else UNRESOLVED

  // The fold of one run at the version `at`: a newer state replaces the held one; an unresolved
  // order marks the held state unresolved, at the version that marks it, since the differing
  // state came then; equal and older change nothing.
  pure def takeRun(held: Run, incoming: Incoming, at: int): Run = {
    val order = compareRun(held, incoming)
    if (order == NEWER and incoming.status < COMPLETED)
      { status: incoming.status, conclusion: NONE, unresolved: false, read: 0, seq: 0 }
    else if (order == NEWER)
      { status: COMPLETED, conclusion: incoming.conclusion, unresolved: false, read: incoming.read, seq: at }
    else if (order == UNRESOLVED and not(held.unresolved))
      { ...held, unresolved: true, seq: at }
    else
      held
  }

  // The name's run after a state of run id: the higher check-run id is the newer run of the name.
  pure def namedRun(r: Record, id: int): int =
    if (id > r.named) id else r.named

  pure def anyUnresolved(runs: int -> Run): bool = IDS.exists(id => runs.get(id).unresolved)

  // The record after an observation, taken at the version `at`. An unresolved run asks a read.
  pure def observeRecord(r: Record, o: Observation, at: int): Record = {
    val runs = r.runs.set(o.id, takeRun(r.runs.get(o.id), { status: o.status, conclusion: o.conclusion, read: 0, boundary: 0 }, at))
    { ...r, runs: runs, named: namedRun(r, o.id), readAsked: r.readAsked or anyUnresolved(runs) }
  }

  // Bridge the latest persisted projection, not the last published settlement. Its status and
  // conclusion survive evidence expiry, but its missing metadata is abstracted by asking a read.
  // Equal/older projections change nothing, including an unresolved run already held.
  pure def bridgeEntry(r: Record, o: Observation, at: int): Record =
    if (o.id == 0) r
    else {
      val held = observeRecord(r, o, at)
      if (held == r) r else { ...held, readAsked: true }
    }

  pure def bridgedRecord(r: Record, ps: int -> Observation, at: int): Record =
    bridgeEntry(bridgeEntry(r, ps.get(1), at), ps.get(2), at)

  // The highest check-run id that runs holds, or named where that is higher.
  pure def highest(runs: int -> Run, named: int): int =
    IDS.fold(named, (n, id) => if (id > n and runs.get(id).status != ABSENT) id else n)

  // The record after a read answer, taken at the version `at`: each run of the answer ordered
  // against the record's, and the record complete. A read answer where the store holds no record
  // starts a new series. A run it leaves unresolved asks another read.
  pure def answerRecord(r: Record, rd: Read, ps: int -> Observation, at: int): Record = {
    val base = bridgedRecord(if (r.present) r else newRecord(r.series + 1), ps, at)
    val runs = IDS.mapBy(id => takeRun(base.runs.get(id), {
      status: rd.answer.get(id).status,
      conclusion: rd.answer.get(id).conclusion,
      read: rd.time,
      boundary: rd.boundary,
    }, at))
    { ...base, runs: runs, named: highest(runs, base.named), complete: true, readAsked: anyUnresolved(runs) }
  }

  pure def namedStatusOf(r: Record): int = namedRunOf(r).status

  pure def resolvedFailure(held: Run): bool =
    held.status == COMPLETED and not(held.unresolved) and held.conclusion == FAILURE

  // The latest source state of each check after version r of the series.
  pure def reach(before: Reached, r: Record): Reached =
    if (before.series != r.series)
      { series: r.series, status: IDS.mapBy(id => r.runs.get(id).status), failed: IDS.filter(id => resolvedFailure(r.runs.get(id))), named: r.named, namedStatus: namedStatusOf(r) }
    else {
      val higherName = r.named > before.named or (r.named == before.named and namedStatusOf(r) > before.namedStatus)
      {
        series: r.series,
        status: IDS.mapBy(id => if (r.runs.get(id).status > before.status.get(id)) r.runs.get(id).status else before.status.get(id)),
        failed: before.failed.union(IDS.filter(id => resolvedFailure(r.runs.get(id)))),
        named: if (higherName) r.named else before.named,
        namedStatus: if (higherName) namedStatusOf(r) else before.namedStatus,
      }
    }

  // A pull request's settlement waits for its named run to finish: an unresolved run is projected
  // in progress, so it never passes.
  pure def ready(r: Record): bool = and {
    r.present,
    namedRunOf(r).status == COMPLETED,
    not(namedRunOf(r).unresolved),
  }

  // Check-run id first; within one id, GitHub changes SUCCESS to FAILURE and never back.
  pure def entryRank(e: Entry): int = 2 * e.id + (if (e.conclusion == FAILURE) 1 else 0)

  // evidenceCheck loses the unresolved completion's conclusion: the persisted PR entry is
  // in_progress with no conclusion. A bare read answer changes no PR projection.
  pure def projectionOf(r: Record): Observation = {
    val held = namedRunOf(r)
    {
      id: r.named,
      status: if (held.unresolved) IN_PROGRESS else held.status,
      conclusion: if (held.unresolved) NONE else held.conclusion,
    }
  }

  pure def project(ps: int -> Observation, prs: Set[int], r: Record): int -> Observation =
    PULL_REQUESTS.mapBy(p => if (prs.contains(p)) projectionOf(r) else ps.get(p))

  // As rearm does, invalidate a published or claimed snapshot only once before the next claim.
  pure def rearmProjections(ss: int -> Settlement, before: int -> Observation, after: int -> Observation): int -> Settlement =
    PULL_REQUESTS.mapBy(p => {
      val s = ss.get(p)
      if (before.get(p) == after.get(p)) s
      else {
        val claimed = not(s.marked) or (s.entry.id > 0 and s.published.generation == s.generation)
        { ...s, generation: if (s.generation == 0) 1 else s.generation + (if (claimed) 1 else 0), marked: true }
      }
    })

  // ---- Actions ----

  action init = all {
    github' = {
      runs: IDS.mapBy(id => if (id == 1) { status: QUEUED, conclusion: NONE } else NOT_CREATED),
      changed: false,
      inflight: Set({ id: 1, status: QUEUED, conclusion: NONE }),
      pullRequests: Set(1),
    },
    record' = noRecord(0),
    seq' = 0,
    reached' = { series: 0, status: IDS.mapBy(_ => ABSENT), failed: Set(), named: 0, namedStatus: ABSENT },
    reads' = { started: 0, pending: Set() },
    sender' = { owed: List(), unmarked: NO_REVISION },
    projections' = PULL_REQUESTS.mapBy(_ => NO_PROJECTION),
    settlements' = PULL_REQUESTS.mapBy(_ => NO_SETTLEMENT),
    events' = { expiries: 0, crashes: 0 },
  }

  // GitHub changes only before the record's expiry, which comes seven days after its last change
  // (README, "Bounds"); what it sent before still arrives after it.
  pure def changing(e: Events): bool = e.expiries == 0

  // GitHub gives run id the state s and sends an observation of it.
  action change(id: int, s: RunState, changed: bool): bool = all {
    changing(events),
    github' = {
      ...github,
      runs: github.runs.set(id, s),
      changed: changed,
      inflight: github.inflight.union(Set({ id: id, status: s.status, conclusion: s.conclusion })),
    },
    record' = record,
    seq' = seq,
    reached' = reached,
    reads' = reads,
    sender' = sender,
    projections' = projections,
    settlements' = settlements,
    events' = events,
  }

  // A run moves from queued to in progress, and from in progress to completed.
  action advance(id: int): bool = {
    val now = github.runs.get(id)
    all {
      now.status == QUEUED or now.status == IN_PROGRESS,
      change(id, if (now.status == QUEUED) { status: IN_PROGRESS, conclusion: NONE } else { status: COMPLETED, conclusion: SUCCESS }, github.changed),
    }
  }

  // The run's App changes the conclusion of a completed run, once in the model.
  action changeConclusion(id: int): bool = all {
    not(github.changed),
    github.runs.get(id).status == COMPLETED,
    change(id, { status: COMPLETED, conclusion: FAILURE }, true),
  }

  // A rerun on one SHA: GitHub makes check run 2, of the same name, once run 1 has completed.
  action rerun = all {
    github.runs.get(1).status == COMPLETED,
    github.runs.get(2).status == ABSENT,
    change(2, { status: QUEUED, conclusion: NONE }, github.changed),
  }

  // One SHA on two pull requests: the head becomes listed by pull request 2.
  action listOnSecondPullRequest = all {
    changing(events),
    not(github.pullRequests.contains(2)),
    github' = { ...github, pullRequests: github.pullRequests.union(Set(2)) },
    record' = record,
    seq' = seq,
    reached' = reached,
    reads' = reads,
    sender' = sender,
    projections' = projections,
    settlements' = settlements,
    events' = events,
  }

  // Commits r as the head's next version: the head sequence grows by one and never restarts, and
  // the version's text is frozen in an owed revision. A change waits while two are owed.
  action commit(r: Record, rs: Reads, prs: Set[int]): bool = {
    val ps = project(projections, prs, r)
    all {
      seq < MAX_SEQ,
      sender.owed.length() < SLOTS,
      github' = github,
      record' = r,
      seq' = seq + 1,
      reached' = reach(reached, r),
      reads' = rs,
      sender' = { ...sender, owed: sender.owed.append({ series: r.series, seq: seq + 1, text: text(r) }) },
      projections' = ps,
      settlements' = rearmProjections(settlements, projections, ps),
      events' = events,
    }
  }

  // Every observation-created series is incomplete and asks a whole read, including queued.
  action recreate(o: Observation): bool = {
    val r = observeRecord(bridgedRecord(newRecord(record.series + 1), projections, seq + 1), o, seq + 1)
    all {
      not(record.present),
      github.inflight.contains(o),
      commit({ ...r, readAsked: true }, reads, github.pullRequests),
    }
  }

  // The webhook names every listed PR. Even an equal/older input writes those projections,
  // while committing no evidence version unless the bridge or observation changes it.
  action observe(o: Observation): bool = {
    val r = observeRecord(bridgedRecord(record, projections, seq + 1), o, seq + 1)
    val ps = project(projections, github.pullRequests, r)
    all {
      record.present,
      github.inflight.contains(o),
      if (r != record) commit(r, reads, github.pullRequests)
      else all {
        github' = github,
        record' = record,
        seq' = seq,
        reached' = reached,
        reads' = reads,
        sender' = sender,
        projections' = ps,
        settlements' = rearmProjections(settlements, projections, ps),
        events' = events,
      },
    }
  }

  // The record's seven-day expiry: the record goes, and its owed revisions with it. The head
  // sequence and each pull request's settlement record stay.
  action expire = all {
    record.present,
    events.expiries < MAX_EXPIRIES,
    github' = github,
    record' = noRecord(record.series),
    seq' = seq,
    reached' = reached,
    reads' = reads,
    sender' = { owed: List(), unmarked: NO_REVISION },
    projections' = projections,
    settlements' = settlements,
    events' = { ...events, expiries: events.expiries + 1 },
  }

  // A read of the whole head begins, once the read before it has its answer: its boundary is the
  // head sequence now, and its answer is GitHub's state now.
  action startRead = all {
    reads.started < MAX_READS,
    reads.pending == Set(),
    github' = github,
    record' = record,
    seq' = seq,
    reached' = reached,
    reads' = {
      started: reads.started + 1,
      pending: reads.pending.union(Set({ time: reads.started + 1, boundary: seq, answer: github.runs })),
    },
    sender' = sender,
    projections' = projections,
    settlements' = settlements,
    events' = events,
  }

  // The answer of a read, in any order: it always commits a version and makes the record complete.
  action answerRead(rd: Read): bool = all {
    reads.pending.contains(rd),
    commit(answerRecord(record, rd, projections, seq + 1), { ...reads, pending: reads.pending.exclude(Set(rd)) }, Set()),
  }

  // The revision loop sends the first owed revision, with its frozen sequence and text, and marks
  // the stream's acknowledgement: after a crash it sends the same revision again.
  action publishRevision = all {
    sender.owed.length() > 0,
    github' = github,
    record' = record,
    seq' = seq,
    reached' = reached,
    reads' = reads,
    sender' = { owed: sender.owed.tail(), unmarked: NO_REVISION },
    projections' = projections,
    settlements' = settlements,
    events' = events,
  }

  // The revision loop sends the first owed revision and crashes before its mark: it stays owed.
  action crashBeforeRevisionMark = all {
    events.crashes < MAX_CRASHES,
    sender.owed.length() > 0,
    github' = github,
    record' = record,
    seq' = seq,
    reached' = reached,
    reads' = reads,
    sender' = { ...sender, unmarked: sender.owed[0] },
    projections' = projections,
    settlements' = settlements,
    events' = { ...events, crashes: events.crashes + 1 },
  }

  // Settle the persisted projections as they stand. No synthetic observation refreshes them
  // from the newer evidence record. `entry` keeps the exact generation's publication snapshot.
  pure def settle(ss: int -> Settlement, ps: int -> Observation, prs: Set[int], marked: bool): int -> Settlement =
    PULL_REQUESTS.mapBy(p => {
      val s = ss.get(p)
      val o = ps.get(p)
      val e: Entry = { id: o.id, conclusion: o.conclusion, unresolved: false }
      if (not(prs.contains(p)) or o.status != COMPLETED) s
      else if (not(s.marked))
        { ...s, marked: marked, published: { generation: s.generation, entry: s.entry } }
      else if (e != s.entry or s.published.generation != s.generation)
        {
          generation: s.generation,
          entry: e,
          marked: marked,
          top: if (entryRank(e) > s.top) entryRank(e) else s.top,
          published: { generation: s.generation, entry: e },
        }
      else s
    })

  // One summary pass visits PRs in order. bridgeRead refreshes only a PR whose own projection
  // the evidence does not account for; newer evidence alone never refreshes a stale projection.
  type SummaryPass = {
    evidence: Record,
    sequence: int,
    reached: Reached,
    sender: Sender,
    projections: int -> Observation,
    settlements: int -> Settlement,
    valid: bool,
  }

  pure def summarizePull(pass: SummaryPass, p: int, marked: bool): SummaryPass = {
    val o = pass.projections.get(p)
    val s = pass.settlements.get(p)
    val pending = not(s.marked) or s.entry.id != o.id or s.entry.conclusion != o.conclusion or s.published.generation != s.generation
    if (o.status != COMPLETED or not(pending)) pass
    else {
      val base = if (pass.evidence.present) pass.evidence else newRecord(pass.evidence.series + 1)
      val trial = bridgeEntry(base, o, pass.sequence + 1)
      if (trial != pass.evidence) {
        val r = bridgedRecord(base, pass.projections, pass.sequence + 1)
        val ps = project(pass.projections, Set(p), r)
        {
          evidence: r,
          sequence: pass.sequence + 1,
          reached: reach(pass.reached, r),
          sender: { ...pass.sender, owed: pass.sender.owed.append({ series: r.series, seq: pass.sequence + 1, text: text(r) }) },
          projections: ps,
          settlements: rearmProjections(pass.settlements, pass.projections, ps),
          valid: pass.valid and pass.sequence < MAX_SEQ and pass.sender.owed.length() < SLOTS,
        }
      } else
        { ...pass, settlements: settle(pass.settlements, pass.projections, Set(p), marked) }
    }
  }

  action summary(marked: bool): bool = {
    val before: SummaryPass = {
      evidence: record, sequence: seq, reached: reached, sender: sender,
      projections: projections, settlements: settlements, valid: true,
    }
    val after = summarizePull(summarizePull(before, 1, marked), 2, marked)
    all {
      after.valid,
      after != before,
      github' = github,
      record' = after.evidence,
      seq' = after.sequence,
      reached' = after.reached,
      reads' = reads,
      sender' = after.sender,
      projections' = after.projections,
      settlements' = after.settlements,
      events' = if (marked) events else { ...events, crashes: events.crashes + 1 },
    }
  }

  action publishSettlements = summary(true)

  // Replica instances may each stop after publication and before marking. Recovery retains
  // both generations and snapshots; the replay must control claim freshness explicitly.
  action crashBeforeSettlementMark = all {
    events.crashes < MAX_CRASHES,
    summary(false),
  }

  action step = any {
    {
      nondet id = IDS.oneOf()
      any { advance(id), changeConclusion(id) }
    },
    rerun,
    listOnSecondPullRequest,
    {
      nondet o = github.inflight.oneOf()
      any { recreate(o), observe(o) }
    },
    expire,
    startRead,
    all {
      reads.pending != Set(),
      nondet rd = reads.pending.oneOf()
      answerRead(rd)
    },
    publishRevision,
    crashBeforeRevisionMark,
    publishSettlements,
    crashBeforeSettlementMark,
  }

  // ---- The property ----

  // The status of the name's run in a text.
  pure def namedStatus(t: Text): int = if (t.named == 0) ABSENT else t.runs.get(t.named).status

  // No check is at an earlier source state in b than in a: no run's status goes down, and the
  // name's run, compared as (check-run id, status), does not go down either. A resolved completed
  // failure of one id cannot become a resolved success.
  pure def forward(a: Text, b: Text): bool = and {
    IDS.forall(id => a.runs.get(id).status <= b.runs.get(id).status),
    IDS.forall(id => {
      val before = a.runs.get(id)
      val after = b.runs.get(id)
      (before.status == COMPLETED and not(before.unresolved) and before.conclusion == FAILURE)
        implies not(after.status == COMPLETED and not(after.unresolved) and after.conclusion == SUCCESS)
    }),
    a.named < b.named or (a.named == b.named and namedStatus(a) <= namedStatus(b)),
  }

  // Within a series, the record holds each check at the latest source state it reached.
  val recordNeverBackward: bool =
    (record.present and reached.series == record.series) implies and {
      IDS.forall(id => record.runs.get(id).status >= reached.status.get(id)),
      reached.failed.forall(id => {
        val held = record.runs.get(id)
        not(held.status == COMPLETED and not(held.unresolved) and held.conclusion == SUCCESS)
      }),
      record.named > reached.named or (record.named == reached.named and namedStatusOf(record) >= reached.namedStatus),
    }

  // The owed revisions, in the loop's order of publishing: within a series, each has a higher
  // sequence than the one before it and a text forward of its text; a revision published before a
  // crash is sent again as the first owed one, with its sequence and text.
  val revisionsNeverBackward: bool = and {
    1.to(sender.owed.length() - 1).forall(i => {
      val a = sender.owed[i - 1]
      val b = sender.owed[i]
      a.series != b.series or (a.seq < b.seq and forward(a.text, b.text))
    }),
    sender.unmarked.seq > 0 implies (sender.owed.length() > 0 and sender.owed[0] == sender.unmarked),
  }

  // Each pull request's settlements in generation order never name a lower check-run id or move
  // the same id from failure back to success. A resend carries its generation's entry, and no
  // settlement passes an unresolved run.
  val settlementsNeverBackward: bool = PULL_REQUESTS.forall(p => {
    val s = settlements.get(p)
    and {
      entryRank(s.entry) >= s.top,
      s.published.generation <= s.generation,
      s.published.generation == s.generation implies s.published.entry == s.entry,
      not(s.entry.unresolved and s.entry.conclusion == SUCCESS),
    }
  })

  invariant neverBackward = and {
    recordNeverBackward,
    revisionsNeverBackward,
    settlementsNeverBackward,
  }

  // ---- The witnesses ----

  // The record expired and an observation or a read answer made it again.
  observation expiredAndMadeAgain = record.present and record.series == 2

  // A read answer made the record complete.
  observation readAnswered = record.present and record.complete

  // The revision loop published a revision and crashed before its mark: it is still owed and waits
  // to be sent again.
  observation crashBetweenPublishAndMark = sender.unmarked.seq > 0

  // The one record holds both runs of the name and names the rerun.
  observation rerunOnOneSHA = and {
    record.present,
    record.runs.get(1).status != ABSENT,
    record.runs.get(2).status != ABSENT,
    record.named == 2,
  }

  // Both pull requests that list the head got a settlement from its one record.
  observation oneSHAOnTwoPullRequests = PULL_REQUESTS.forall(p => settlements.get(p).published.generation > 0)

  // ---- Tests ----

  pure val QUEUED_1: Observation = { id: 1, status: QUEUED, conclusion: NONE }
  pure val QUEUED_2: Observation = { id: 2, status: QUEUED, conclusion: NONE }
  pure def completed(id: int, conclusion: str): Observation = { id: id, status: COMPLETED, conclusion: conclusion }

  // The answer of the read begun at time t.
  action answerReadOf(t: int): bool = {
    nondet rd = reads.pending.filter(r => r.time == t).oneOf()
    answerRead(rd)
  }

  run expiredAndMadeAgainTest =
    init
      .then(recreate(QUEUED_1))
      .then(expire)
      .then(recreate(QUEUED_1))
      .expect(expiredAndMadeAgain and neverBackward and seq == 2 and not(record.complete))

  run readAnsweredTest =
    init
      .then(recreate(QUEUED_1))
      .then(startRead)
      .then(answerReadOf(1))
      .expect(readAnswered and neverBackward and seq == 2)

  run crashBetweenPublishAndMarkTest =
    init
      .then(recreate(QUEUED_1))
      .then(crashBeforeRevisionMark)
      .expect(crashBetweenPublishAndMark and neverBackward and sender.owed[0].seq == 1)
      .then(publishRevision)
      .expect(sender.owed.length() == 0 and not(crashBetweenPublishAndMark) and neverBackward)

  run rerunOnOneSHATest =
    init
      .then(recreate(QUEUED_1))
      .then(advance(1))
      .then(advance(1))
      .then(rerun)
      .then(observe(QUEUED_2))
      .expect(rerunOnOneSHA and neverBackward)

  run oneSHAOnTwoPullRequestsTest =
    init
      .then(advance(1))
      .then(advance(1))
      .then(listOnSecondPullRequest)
      .then(recreate(completed(1, SUCCESS)))
      .then(publishSettlements)
      .expect(oneSHAOnTwoPullRequests and neverBackward)

  // A record made by a late completion is not complete and asks a read, and it settles; a queued
  // observation after it moves nothing back.
  run aLateCompletionAsksAReadTest =
    init
      .then(advance(1))
      .then(advance(1))
      .then(recreate(completed(1, SUCCESS)))
      .expect(record.readAsked and not(record.complete) and ready(record))
      .then(observe(QUEUED_1))
      .expect(seq == 1 and record.runs.get(1).status == COMPLETED)

  // Two different completions are unresolved and never ready; a read that began after both settles
  // them.
  run aReadSettlesTwoCompletionsTest =
    init
      .then(advance(1))
      .then(advance(1))
      .then(changeConclusion(1))
      .then(recreate(completed(1, SUCCESS)))
      .then(observe(completed(1, FAILURE)))
      .expect(record.runs.get(1).unresolved and record.readAsked and not(ready(record)))
      .then(startRead)
      .then(publishRevision)
      .then(answerReadOf(1))
      .expect(not(record.runs.get(1).unresolved) and record.runs.get(1).conclusion == FAILURE and ready(record))

  // Of two read answers that differ, the later read wins; an observation that differs from the
  // read answer the record holds is a stale one and makes the run unresolved again.
  run theLaterReadWinsTest =
    init
      .then(advance(1))
      .then(advance(1))
      .then(startRead)
      .then(answerReadOf(1))
      .then(changeConclusion(1))
      .then(startRead)
      .then(answerReadOf(2))
      .expect(record.runs.get(1).conclusion == FAILURE and record.runs.get(1).read == 2 and neverBackward)
      .then(publishRevision)
      .then(observe(completed(1, SUCCESS)))
      .expect(record.runs.get(1).unresolved and record.readAsked and not(ready(record)) and neverBackward)

  // A completion taken after a read began, which differs from its answer, leaves the run
  // unresolved.
  run aCompletionAfterTheBoundaryStaysUnresolvedTest =
    init
      .then(advance(1))
      .then(advance(1))
      .then(startRead)
      .then(changeConclusion(1))
      .then(recreate(completed(1, FAILURE)))
      .then(answerReadOf(1))
      .expect(record.runs.get(1).unresolved and record.readAsked and record.complete and not(ready(record)))

  // A crash after the summary loop published leaves the settlement unmarked; the next pass
  // publishes it again with the same generation and entry.
  run aSettlementIsPublishedAgainAfterACrashTest =
    init
      .then(advance(1))
      .then(advance(1))
      .then(recreate(completed(1, SUCCESS)))
      .then(crashBeforeSettlementMark)
      .expect(not(settlements.get(1).marked) and settlements.get(1).published.generation == 1)
      .then(publishSettlements)
      .expect(settlements.get(1).marked and settlements.get(1).generation == 1 and neverBackward)

  // After expiry the bridge keeps a settled failure. A late success makes it unresolved; a read
  // begun after that version settles it, so the old success never makes another generation.
  run theBridgeKeepsASettledFailureTest =
    init
      .then(advance(1))
      .then(advance(1))
      .then(changeConclusion(1))
      .then(recreate(completed(1, FAILURE)))
      .then(publishSettlements)
      .then(expire)
      .then(recreate(completed(1, SUCCESS)))
      .expect(record.runs.get(1).conclusion == FAILURE and record.runs.get(1).unresolved and record.readAsked and not(ready(record)) and neverBackward)
      .then(startRead)
      .then(answerReadOf(1))
      .expect(record.runs.get(1).conclusion == FAILURE and not(record.runs.get(1).unresolved) and ready(record) and neverBackward)

  // A read that spans expiry cannot settle a differing conclusion that the bridge takes after
  // its boundary.
  run aReadAcrossExpiryBridgesBeforeItsAnswerTest =
    init
      .then(advance(1))
      .then(advance(1))
      .then(startRead)
      .then(changeConclusion(1))
      .then(recreate(completed(1, FAILURE)))
      .then(publishSettlements)
      .then(expire)
      .then(answerReadOf(1))
      .expect(record.runs.get(1).conclusion == FAILURE and record.runs.get(1).unresolved and record.readAsked and not(ready(record)) and record.complete and neverBackward)

  // A read begun before the rerun existed cannot discard its higher id after expiry. The bridge
  // alone keeps the settlement forward; the summary loop has no lower-id guard.
  run aReadAcrossExpiryKeepsTheSettledRerunTest =
    init
      .then(advance(1))
      .then(advance(1))
      .then(startRead)
      .then(rerun)
      .then(advance(2))
      .then(advance(2))
      .then(recreate(completed(2, SUCCESS)))
      .then(publishSettlements)
      .then(expire)
      .then(answerReadOf(1))
      .expect(record.named == 2 and ready(record) and settlements.get(1).entry.id == 2 and neverBackward)

  // Preserved bridge replay prefixes, through each formerly disagreeing state.
  // Seed 0x51a9, trace_11, state 6: an older observation does not replace the PR's projection.
  run anUnsettledProjectionSurvivesExpiryTest =
    init
      .then(advance(1))
      .then(recreate({ id: 1, status: IN_PROGRESS, conclusion: NONE }))
      .then(observe(QUEUED_1))
      .then(publishRevision)
      .then(expire)
      .then(recreate(QUEUED_1))
      .expect(record.runs.get(1).status == IN_PROGRESS and record.readAsked and projections.get(1).status == IN_PROGRESS and neverBackward)

  // Seed 0x51a7, trace_6, state 7: the read is equal to the bridged, unpublished completion.
  run aReadAcrossExpiryKeepsAnUnpublishedCompletionTest =
    init
      .then(advance(1))
      .then(advance(1))
      .then(recreate(completed(1, SUCCESS)))
      .then(observe(QUEUED_1))
      .then(startRead)
      .then(expire)
      .then(answerReadOf(1))
      .expect(record.runs.get(1).status == COMPLETED and record.runs.get(1).read == 0 and record.runs.get(1).seq == 2 and neverBackward)

  // Seed 0x51a7, trace_7, state 15: an equal observation creates both PR projections.
  run aReadAcrossExpiryKeepsTheUnsettledQueuedRerunTest =
    init
      .then(startRead)
      .then(listOnSecondPullRequest)
      .then(answerReadOf(1))
      .then(observe(QUEUED_1))
      .then(observe(QUEUED_1))
      .then(observe(QUEUED_1))
      .then(crashBeforeRevisionMark)
      .then(advance(1))
      .then(publishRevision)
      .then(advance(1))
      .then(startRead)
      .then(rerun)
      .then(observe(QUEUED_2))
      .then(expire)
      .then(answerReadOf(2))
      .expect(record.named == 2 and record.runs.get(2).status == QUEUED and projections.get(1).id == 2 and projections.get(2).id == 2 and neverBackward)

  // Seed 0x51a9, trace_2, state 8: taking the run whole does not clear the series' read ask.
  run aBridgeReadAskSurvivesANewerObservationTest =
    init
      .then(recreate(QUEUED_1))
      .then(advance(1))
      .then(listOnSecondPullRequest)
      .then(observe(QUEUED_1))
      .then(expire)
      .then(startRead)
      .then(recreate(QUEUED_1))
      .then(observe({ id: 1, status: IN_PROGRESS, conclusion: NONE }))
      .expect(record.readAsked and record.runs.get(1).status == IN_PROGRESS and neverBackward)

  // Seed 0x51a9, trace_3, state 10: a bare answer creates no PR projection.
  run aReadCreatedSeriesLaterProjectsItsNamedObservationTest =
    init
      .then(startRead)
      .then(listOnSecondPullRequest)
      .then(answerReadOf(1))
      .expect(projections.get(1) == NO_PROJECTION and projections.get(2) == NO_PROJECTION)
      .then(publishRevision)
      .then(advance(1))
      .then(observe({ id: 1, status: IN_PROGRESS, conclusion: NONE }))
      .then(advance(1))
      .then(expire)
      .then(startRead)
      .then(recreate(QUEUED_1))
      .expect(record.runs.get(1).status == IN_PROGRESS and record.readAsked and neverBackward)

  // Seed 0x51a9, trace_8, state 12: run 2's latest projection, not a settlement, seeds it.
  run theUnsettledRerunsProjectionSurvivesExpiryTest =
    init
      .then(advance(1))
      .then(advance(1))
      .then(rerun)
      .then(listOnSecondPullRequest)
      .then(advance(2))
      .then(startRead)
      .then(answerReadOf(1))
      .then(changeConclusion(1))
      .then(advance(2))
      .then(observe({ id: 2, status: IN_PROGRESS, conclusion: NONE }))
      .then(expire)
      .then(recreate(QUEUED_2))
      .expect(record.named == 2 and record.runs.get(2).status == IN_PROGRESS and record.readAsked and neverBackward)

  // Seed 0x51a7, trace_0, state 5, reconstructed from the unchanged model and matching
  // the preserved action list: queued recreation asks even while a read is already pending.
  run aQueuedRecreationAsksWhileAReadWaitsTest =
    init
      .then(recreate(QUEUED_1))
      .expect(record.readAsked)
      .then(crashBeforeRevisionMark)
      .then(expire)
      .then(startRead)
      .then(recreate(QUEUED_1))
      .expect(record.readAsked and not(record.complete) and record.series == 2 and neverBackward)

  // Seed 0x51a7, trace_11, state 6: a read begun before expiry does not suppress the ask.
  run aQueuedRecreationAsksAfterAPublishedRevisionTest =
    init
      .then(recreate(QUEUED_1))
      .expect(record.readAsked)
      .then(startRead)
      .then(crashBeforeRevisionMark)
      .then(publishRevision)
      .then(expire)
      .then(recreate(QUEUED_1))
      .expect(record.readAsked and not(record.complete) and record.series == 2 and neverBackward)

  // Source-derived candidate: preserve the safety assertion even if the faithful fold fails it.
  run aSettledFailureCannotPassAfterAnUnresolvedIntervalAndExpiryTest =
    init
      .then(advance(1))
      .then(advance(1))
      .then(changeConclusion(1))
      .then(recreate(completed(1, FAILURE)))
      .then(publishSettlements)
      .expect(settlements.get(1).published.entry.conclusion == FAILURE and neverBackward)
      .then(observe(completed(1, SUCCESS)))
      .expect(record.runs.get(1).unresolved and projections.get(1).status == IN_PROGRESS and projections.get(1).conclusion == NONE and neverBackward)
      .then(expire)
      .then(recreate(completed(1, SUCCESS)))
      .then(publishSettlements)
      .expect(settlementsNeverBackward and neverBackward)
}
