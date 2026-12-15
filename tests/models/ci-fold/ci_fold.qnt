// The fold of one head's CI evidence: how the record takes check-run observations and read
// answers, and how its revisions and each pull request's settlements leave it.
// tests/models/ci-fold/README.md says what the model covers and what it leaves out.
module ci_fold_core {
  const NORMALIZE: bool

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

  // The class of the one time a PR record's primary entry keeps (`observed_at`): none, the run's
  // start or its completion. With the entry's run id it names exactly the rig's empty string,
  // `startedAt(id)` or `completedAt(id)`; the model keeps no clock and no time input.
  pure val TIME_ABSENT = 0
  pure val TIME_STARTED = 1
  pure val TIME_COMPLETED = 2

  // Two check runs of one name on the head: 2 is GitHub's rerun of 1 by the same App, or, where a
  // second App runs a check of the same name (`github.shared`), App B's run beside App A's run 1.
  // Either way the higher check-run id is the newer run of the name.
  pure val IDS = Set(1, 2)
  // The pull requests that can list the head.
  pure val PULL_REQUESTS = Set(1, 2)

  // The bounds that keep the reachable states few (README, "Bounds").
  pure val MAX_SEQ = 4
  // Two reads, one after the other.
  pure val MAX_READS = 2
  pure val MAX_EXPIRIES = 2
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
  // more than once), the pull requests that list the head, and whether run 2 is a second App's.
  type GitHub = {
    runs: int -> RunState,
    changed: bool,
    inflight: Set[Observation],
    pullRequests: Set[int],
    shared: bool,
  }

  // The last full source row carried by a revision.
  type RunText = { status: int, conclusion: str, unresolved: bool }
  // Working source state includes genuine sparse facts even while held for missing full fields.
  // provenance is 0 for source-established state, or the earliest bridge version of an unknown
  // in-progress display's queued lower bound. Such a lower bound establishes no source status.
  // full retains the last full source row while held; an unknown run's full row stays ABSENT.
  // read is the resolving read time (0 for a webhook) and boundary that read's boundary; seq stamps
  // a completion or unresolved state. Guards (guard, covered) never enter revisions.
  type Run = { status: int, conclusion: str, unresolved: bool, read: int, boundary: int, seq: int,
    provenance: int, held: bool, full: RunText, guard: int, covered: bool }
  // An observation (read 0) or a read answer of one run, as CompareRun takes it.
  type Incoming = { status: int, conclusion: str, read: int, boundary: int }
  // The run a check keeps below its own (Check.Concluded): its id and conclusion, id 0 for none.
  type ConcludedRun = { id: int, conclusion: str }
  // The evidence record of the head in its current series. `named` is the name's run: the
  // highest check-run id the record holds (cievidence.NewestRunOfName), 0 for none.
  // `carriedConflicts` keeps, by run id and exact conclusion, each pull request's concluded value
  // the series took as a conflict of its run (carryConcluded), so bridging it again changes
  // nothing, also after a read settles the run. `first` is the version of the series' first commit
  // (S1). `bridged` holds each pull request whose record a committing change of the series bridged
  // or wrote: a legacy record of any other is Option X's after that first commit.
  type Record = {
    present: bool,
    series: int,
    runs: int -> Run,
    named: int,
    complete: bool,
    readAsked: bool,
    carriedConflicts: Set[ConcludedRun],
    first: int,
    bridged: Set[int],
  }
  // A read of the whole head: its read time, its snapshot boundary (the head sequence when it
  // began) and GitHub's state of each run then.
  type Read = { time: int, boundary: int, answer: int -> RunState }
  type Reads = { started: int, pending: Set[Read] }

  // One concrete leaf call, not an accumulated history or a protocol input.
  type MBTStep = {
    leaf: str,
    id: int,
    p: int,
    observation: Observation,
    read: Read,
  }

  // A revision's text: the record's projection, frozen when its version commits.
  type Text = { named: int, runs: int -> RunText }
  type Revision = { series: int, seq: int, text: Text }
  // The revision loop: the owed revisions in sequence order, and the first of them where it was
  // published and a crash came before its mark (NO_REVISION otherwise).
  type Sender = { owed: List[Revision], unmarked: Revision, published: Revision }

  // The latest source state each check reached in the record's current series: each run's
  // highest status, the ids that reached a resolved failure, and the name's highest (id, status).
  type Reached = { series: int, status: int -> int, failed: Set[int], named: int, namedStatus: int }

  // One check entry of a pull request's record: its run id, status and conclusion, and whether
  // the record's marker (`ext.unresolved_runs`) holds that run.
  type Projected = { id: int, status: int, conclusion: str, guarded: bool }
  // A pull request's persisted record of the name: the name's run (`checks[name]`) with the class
  // of its one time (`observed_at`, `timeClass`), whether the marker holds it, whether the build
  // before wrote the record last (`legacy`: no `ext`, schema 1), the other App's newest run of a
  // shared name (`ext.other_runs`), which keeps no time class: no re-arm or snapshot reads it, and
  // the concluded run the name's entry keeps (`checks[name].concluded`), stored when this build
  // writes the record; the build before neither keeps nor hashes it.
  type Projection = { id: int, status: int, conclusion: str, timeClass: int, guarded: bool, legacy: bool, other: Projected, concluded: ConcludedRun }

  // A settlement's entry for the name: the run of the highest check-run id, the name's group
  // (failed where any App's newest run of it failed), and whether the evidence held a run of the
  // entry unresolved or guarded when it was published.
  type Entry = { id: int, conclusion: str, unresolved: bool }
  type Published = { generation: int, entry: Entry }
  type Claim = { present: bool, gen: int }
  // Publication state is separate from the current persisted per-PR projection. A claim retains
  // its generation through re-arms; I1 and K=P (README) let its snapshot and fourth generation
  // register be omitted. passSafe records the emission-time group check, not a comparison of an
  // old publication against evidence that arrived after it.
  type Settlement = { generation: int, entry: Entry, claim: Claim, top: int, published: Published, passSafe: bool }
  type Emission = { pull: int, published: Published }

  type Events = { expiries: int, crashes: int }

  var github: GitHub
  var record: Record
  var seq: int
  var reached: Reached
  var reads: Reads
  var sender: Sender
  var projections: int -> Projection
  var settlements: int -> Settlement
  // The build before's last settlement of each pull request, on its own channel: this build's
  // property does not judge it.
  var legacySettlements: int -> Published
  var events: Events
  var mbtStep: MBTStep
  var settlementEmissions: List[Emission]

  pure val NOT_CREATED: RunState = { status: ABSENT, conclusion: NONE }
  pure val MBT_IDLE: MBTStep = {
    leaf: "idle",
    id: 0,
    p: 0,
    observation: { id: 0, status: ABSENT, conclusion: NONE },
    read: { time: 0, boundary: 0, answer: IDS.mapBy(_ => NOT_CREATED) },
  }
  pure val NO_RUN_TEXT: RunText = { status: ABSENT, conclusion: NONE, unresolved: false }
  pure val NOT_HELD: Run = { status: ABSENT, conclusion: NONE, unresolved: false, read: 0, boundary: 0, seq: 0,
    provenance: 0, held: false, full: NO_RUN_TEXT, guard: 0, covered: false }
  pure val NO_ENTRY: Entry = { id: 0, conclusion: NONE, unresolved: false }
  pure val NO_PROJECTED: Projected = { id: 0, status: ABSENT, conclusion: NONE, guarded: false }
  pure val NO_CONCLUDED: ConcludedRun = { id: 0, conclusion: NONE }
  pure val NO_PROJECTION: Projection = { id: 0, status: ABSENT, conclusion: NONE, timeClass: TIME_ABSENT, guarded: false, legacy: false, other: NO_PROJECTED, concluded: NO_CONCLUDED }
  pure val NO_PUBLISHED: Published = { generation: 0, entry: NO_ENTRY }
  pure val NO_CLAIM: Claim = { present: false, gen: 0 }
  pure val NO_SETTLEMENT: Settlement =
    { generation: 0, entry: NO_ENTRY, claim: NO_CLAIM, top: 0, published: NO_PUBLISHED, passSafe: true }

  pure def noRecord(series: int): Record = {
    present: false,
    series: series,
    runs: IDS.mapBy(_ => NOT_HELD),
    named: 0,
    complete: false,
    readAsked: false,
    carriedConflicts: Set(),
    first: 0,
    bridged: Set(),
  }

  pure def newRecord(series: int, first: int): Record = { ...noRecord(series), present: true, first: first }

  // A sparse source advance still counts for working source order, projection and settlement.
  // Revisions retain the whole last full row while held; without one the run stays ABSENT.
  pure def text(r: Record): Text = {
    named: IDS.fold(0, (n, id) => if (id > n and r.runs.get(id).full.status != ABSENT) id else n),
    runs: IDS.mapBy(id => r.runs.get(id).full),
  }

  pure val NO_REVISION: Revision = { series: 0, seq: 0, text: text(noRecord(0)) }

  pure def sourceStatus(held: Run): int = if (held.provenance == 0) held.status else ABSENT

  pure def runText(held: Run): RunText =
    { status: held.status, conclusion: held.conclusion, unresolved: held.unresolved }

  // The name's displayed run, NOT_HELD where the record names none.
  pure def namedRunOf(r: Record): Run = if (r.named == 0) NOT_HELD else r.runs.get(r.named)

  // ---- The order of one check run (cievidence.CompareRun) ----

  // A completed read answer against a differing or unresolved completed state: newer where the
  // record took that state at or before the read's boundary.
  pure def settledByRead(held: Run, boundary: int): int =
    if (held.seq <= boundary) NEWER else UNRESOLVED

  // Status first, whether either side is a read answer; then, of two completed states: an
  // unresolved run is settled by a read answer's boundary; the same conclusion is equal; of two
  // read answers the later read is newer; a read answer settles what the record took at or before
  // its boundary; and two differing observations are unresolved. Evidence runs keep no start or
  // completion times here: the rig gives each run one of each, so one status and conclusion is one
  // observation.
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

  // Order genuine source input, including sparse completed and pre-start legacy entries.
  // Confirming a display's lower bound establishes source provenance even at equal status. A run
  // that turns unresolved keeps only what every arrival order gives it: no conclusion, no read
  // and the version of that transition. takeRun and importRun settle its held flag and full row.
  pure def takeSource(held: Run, incoming: Incoming, at: int): Run = {
    val order = compareRun(held, incoming)
    if (order == NEWER and incoming.status < COMPLETED)
      { ...held, status: incoming.status, conclusion: NONE, unresolved: false, read: 0, boundary: 0, seq: 0, provenance: 0 }
    else if (order == NEWER)
      { ...held, status: COMPLETED, conclusion: incoming.conclusion, unresolved: false, read: incoming.read, boundary: incoming.boundary, seq: at, provenance: 0 }
    else if (order == UNRESOLVED and not(held.unresolved))
      { ...held, conclusion: NONE, unresolved: true, read: 0, boundary: 0, seq: at }
    else if (order == EQUAL and incoming.status != ABSENT and held.provenance > 0)
      { ...held, provenance: 0 }
    else held
  }

  // Newer source input and reads confirm held fields; an equal webhook confirms only a display.
  // A conflicting completion leaves the run unresolved until a covering read. Being full source
  // input, it also leaves the unresolved run full, also when it arrives after the transition, so a
  // sparse fact and a full observation give one record in either order.
  pure def takeRun(held: Run, incoming: Incoming, at: int): Run = {
    val taken = takeSource(held, incoming, at)
    val order = compareRun(held, incoming)
    if (incoming.status == ABSENT or order == OLDER) taken
    else if (order == EQUAL and incoming.read == 0 and held.provenance == 0) taken
    else if (order == NEWER or order == EQUAL) {
      val confirmed = if (held.held and incoming.read > 0 and incoming.status == COMPLETED)
        { ...taken, read: incoming.read, boundary: incoming.boundary } else taken
      { ...confirmed, held: false, full: runText(confirmed) }
    }
    else { ...taken, held: false, full: runText(taken) }
  }

  // A genuine sparse source fact can advance working source state but lacks full revision fields.
  // An unresolved run it leaves held keeps the full row it had before every one of its sparse
  // facts, which no arrival order changes; one a full observation reached is its own row.
  pure def importRun(held: Run, incoming: Incoming, at: int): Run = {
    val taken = takeSource(held, incoming, at)
    if (compareRun(held, incoming) == NEWER) { ...taken, held: true }
    else if (compareRun(held, incoming) == UNRESOLVED) { ...taken, full: if (taken.held) taken.full else runText(taken) }
    else held
  }

  // Every in-progress empty-conclusion PR entry is a display, with or without ext or a marker.
  // It is inert for a known run. An unknown run keeps only a queued lower bound stamped once.
  pure def importDisplay(held: Run, at: int): Run =
    if (held.status != ABSENT) held
    else { ...held, status: QUEUED, provenance: at, held: true }

  // The name's run after a state of run id: the higher check-run id is the newer run of the name.
  pure def namedRun(r: Record, id: int): int =
    if (id > r.named) id else r.named

  pure def anyUnresolved(runs: int -> Run): bool = IDS.exists(id => runs.get(id).unresolved)

  pure def anyGuarded(runs: int -> Run): bool = IDS.exists(id => runs.get(id).guard > 0)

  pure def anyHeld(runs: int -> Run): bool = IDS.exists(id => runs.get(id).held)

  // The series holds proof of a run where it holds the run unresolved, holds a read answer's state
  // of it at a boundary that covers the constraint's version `v`, or holds a guard record of it,
  // live or cleared: a marker or a record the build before wrote then seeds no guard of it. A read
  // below `v` began before the constraint and cannot show what it imports.
  pure def proven(held: Run, v: int): bool =
    held.unresolved or (held.read > 0 and held.boundary >= v) or held.guard > 0 or held.covered

  // A run the record holds unresolved or guarded: every projection of it is in progress, with no
  // conclusion. No run of id 0.
  pure def hiddenRun(r: Record, id: int): bool =
    id > 0 and (r.runs.get(id).unresolved or r.runs.get(id).guard > 0)

  // A webhook observation of one run at the version `at` (takeRun). A completed observation of a
  // guarded run makes it unresolved at that version, in the form two differing completions leave,
  // full since a webhook is: a later completion alone clears no guard.
  pure def observeRun(held: Run, incoming: Incoming, at: int): Run = {
    val taken = takeRun(held, incoming, at)
    val unresolved = { ...taken, conclusion: NONE, unresolved: true, read: 0, boundary: 0, seq: at, held: false }
    if (held.guard > 0 and incoming.status == COMPLETED and not(taken.unresolved))
      { ...unresolved, full: runText(unresolved) }
    else
      taken
  }

  // The record after an observation, taken at the version `at`. An unresolved run asks a read.
  pure def observeRecord(r: Record, o: Observation, at: int): Record = {
    val runs = r.runs.set(o.id, observeRun(r.runs.get(o.id), { status: o.status, conclusion: o.conclusion, read: 0, boundary: 0 }, at))
    val named = namedRun(r, o.id)
    if (runs == r.runs and named == r.named) r
    else { ...r, runs: runs, named: named, readAsked: r.readAsked or anyUnresolved(runs) or anyHeld(runs) }
  }

  // Display imports never advance known source state. Markers independently seed guards; genuine
  // sparse completed or pre-start entries remain source facts even while held for full fields.
  pure def bridgeEntry(r: Record, e: Projected, guard: bool, v: int, at: int): Record =
    if (e.id == 0) r
    else {
      val current = r.runs.get(e.id)
      val incoming: Incoming = { status: e.status, conclusion: e.conclusion, read: 0, boundary: 0 }
      val taken =
        if (e.status == IN_PROGRESS and e.conclusion == NONE) importDisplay(current, at)
        else importRun(current, incoming, at)
      val held = if (guard and not(proven(taken, v))) { ...taken, guard: at } else taken
      val named = namedRun(r, e.id)
      if (held == r.runs.get(e.id) and named == r.named) r
      else { ...r, runs: r.runs.set(e.id, held), named: named, complete: r.complete and not(held.held), readAsked: true }
    }

  // Bridge the latest persisted projection of pull request p, not the last published settlement:
  // the name's entry, then the other App's run. The marker guards each run it holds. All
  // in-progress empty-conclusion entries are displays, including a legacy carry with no marker.
  // Option X independently guards every entry of a legacy record without active evidence, and of
  // one after the series' first commit whose pull request no committing change of the series
  // bridged or wrote. A marker and the first commit's records constrain at S1; a later record
  // constrains at the version that bridges it, so only a read at or above that proves its runs.
  pure def bridgeProjection(r: Record, p: int, o: Projection, at: int, active: bool): Record = {
    val late = active and not(r.bridged.contains(p))
    val optionX = o.legacy and (not(active) or late)
    val v = if (o.legacy and late) at else r.first
    val named: Projected = { id: o.id, status: o.status, conclusion: o.conclusion, guarded: o.guarded }
    bridgeEntry(bridgeEntry(r, named, o.guarded or optionX, v, at), o.other, o.other.guarded or optionX, v, at)
  }

  // The bridge of every pull request's record of the head, in PR order 1 then 2.
  pure def bridgedRecord(r: Record, ps: int -> Projection, at: int, active: bool): Record =
    bridgeProjection(bridgeProjection(r, 1, ps.get(1), at, active), 2, ps.get(2), at, active)

  // The pull requests whose record exists: each change that reads the head's records bridges them.
  pure def withRecords(ps: int -> Projection): Set[int] = PULL_REQUESTS.filter(p => ps.get(p) != NO_PROJECTION)

  // A pull request's stored concluded value meets the series' run of its id after the change's
  // own input, so a completion of that run in the same change meets it too. It is no source
  // observation of a run the series has not seen complete, adds no run and seeds no guard. Against
  // a completed run it is a second completed observation, a sparse one since it keeps no App
  // (importRun): a different conclusion leaves the run unresolved and asks a read. The series keeps
  // each value that changed a run, and each value it met while the run was unresolved, so bridging
  // it again changes nothing.
  pure def carryConcluded(r: Record, c: ConcludedRun, at: int): Record =
    if (c.id == 0 or r.carriedConflicts.contains(c)) r
    else {
      val held = r.runs.get(c.id)
      val taken = importRun(held, { status: COMPLETED, conclusion: c.conclusion, read: 0, boundary: 0 }, at)
      if (held.unresolved) { ...r, carriedConflicts: r.carriedConflicts.union(Set(c)) }
      else if (sourceStatus(held) != COMPLETED or taken == held) r
      else { ...r, runs: r.runs.set(c.id, taken), carriedConflicts: r.carriedConflicts.union(Set(c)), readAsked: true }
    }

  // The concluded values of every pull request's record, in PR order 1 then 2.
  pure def carriedRecord(r: Record, ps: int -> Projection, at: int): Record =
    carryConcluded(carryConcluded(r, ps.get(1).concluded, at), ps.get(2).concluded, at)

  // The highest check-run id that runs holds, or named where that is higher.
  pure def highest(runs: int -> Run, named: int): int =
    IDS.fold(named, (n, id) => if (id > n and runs.get(id).status != ABSENT) id else n)

  // A read answer clears a live guard of a run only where the answer holds the run and its
  // boundary is at or above the guard's version; the cleared record stays as the series' proof.
  pure def clearGuard(held: Run, answer: RunState, boundary: int): Run =
    if (held.guard > 0 and answer.status != ABSENT and boundary >= held.guard)
      { ...held, guard: 0, covered: true }
    else
      held

  // The record after a read answer, taken at the version `at`: each run of the answer ordered
  // against the record's, and each guard the answer qualifies for cleared. A whole answer makes
  // the record complete; a partial one, which read the runs whole and another list not
  // (RecordPartialAnswer), leaves it not complete. A read answer where the store holds no record
  // starts a new series. A run it leaves unresolved or guarded asks another read.
  pure def answerRecord(r: Record, rd: Read, ps: int -> Projection, at: int, whole: bool): Record = {
    val base = bridgedRecord(if (r.present) r else newRecord(r.series + 1, at), ps, at, r.present)
    val runs = IDS.mapBy(id => clearGuard(takeRun(base.runs.get(id), {
      status: rd.answer.get(id).status,
      conclusion: rd.answer.get(id).conclusion,
      read: rd.time,
      boundary: rd.boundary,
    }, at), rd.answer.get(id), rd.boundary))
    val taken = carriedRecord({ ...base, runs: runs }, ps, at)
    { ...taken, named: highest(taken.runs, base.named), complete: whole and not(anyHeld(taken.runs)),
      readAsked: anyUnresolved(taken.runs) or anyGuarded(taken.runs) or anyHeld(taken.runs) }
  }

  // The record after an answer of a read that read GitHub not whole (RecordUnreadable), at the
  // version `at`: it bridges, starting a series where the store holds no record, takes no run's
  // state and clears no guard, and leaves the record not complete. It asks a read again only for
  // a cause newer than its boundary: what its own bridge took in, or a version committed after the
  // read began (`last`, the head sequence before this change).
  pure def unreadableRecord(r: Record, rd: Read, ps: int -> Projection, last: int, at: int): Record = {
    val before = if (r.present) r else newRecord(r.series + 1, at)
    val base = carriedRecord(bridgedRecord(before, ps, at, r.present), ps, at)
    val newer = base != before or last > rd.boundary
    { ...base, complete: false, readAsked: newer and base.readAsked }
  }

  pure def namedStatusOf(r: Record): int = if (r.named == 0) ABSENT else sourceStatus(r.runs.get(r.named))

  pure def resolvedFailure(held: Run): bool =
    sourceStatus(held) == COMPLETED and not(held.unresolved) and held.conclusion == FAILURE

  // The latest source state of each check after version r of the series.
  pure def reach(before: Reached, r: Record): Reached =
    if (before.series != r.series)
      { series: r.series, status: IDS.mapBy(id => sourceStatus(r.runs.get(id))), failed: IDS.filter(id => resolvedFailure(r.runs.get(id))), named: r.named, namedStatus: namedStatusOf(r) }
    else {
      val higherName = r.named > before.named or (r.named == before.named and namedStatusOf(r) > before.namedStatus)
      {
        series: r.series,
        status: IDS.mapBy(id => if (sourceStatus(r.runs.get(id)) > before.status.get(id)) sourceStatus(r.runs.get(id)) else before.status.get(id)),
        failed: before.failed.union(IDS.filter(id => resolvedFailure(r.runs.get(id)))),
        named: if (higherName) r.named else before.named,
        namedStatus: if (higherName) namedStatusOf(r) else before.namedStatus,
      }
    }

  // The record's named run has finished and is neither unresolved nor guarded: an unresolved or
  // guarded run is projected in progress, so it never passes.
  pure def ready(r: Record): bool = and {
    r.present,
    namedRunOf(r).status == COMPLETED,
    not(hiddenRun(r, r.named)),
  }

  // Check-run id first; within one id, GitHub changes SUCCESS to FAILURE and never back.
  pure def entryRank(e: Entry): int = 2 * e.id + (if (e.conclusion == FAILURE) 1 else 0)

  // The other App's newest run of a shared name, which `ext.other_runs` holds: run 1 beside App
  // B's run 2 where the record names run 2. For one App the older run is not projected.
  pure def otherOf(r: Record, shared: bool): int =
    if (shared and r.named == 2 and r.runs.get(1).status != ABSENT) 1 else 0

  // One run of the record as a check entry: in progress with no conclusion where `hidden`, and
  // held by the marker where the record holds it unresolved or guarded.
  pure def projectedRun(r: Record, id: int, hidden: bool): Projected =
    if (id == 0) NO_PROJECTED
    else {
      id: id,
      status: if (hidden) IN_PROGRESS else r.runs.get(id).status,
      conclusion: if (hidden) NONE else r.runs.get(id).conclusion,
      guarded: hiddenRun(r, id),
    }

  // The one time a run's state carries (evidenceCheck, as the rig's observationOf stamps it): none
  // while absent or queued, the run's start while in progress, and its completion once completed,
  // also while unresolved. Masking changes a status and conclusion, never this class.
  pure def timeClassOf(status: int): int =
    if (status == COMPLETED) TIME_COMPLETED else if (status == IN_PROGRESS) TIME_STARTED else TIME_ABSENT

  // A run that concludes below a newer entry of its name (concludes): completed, and neither
  // unresolved nor guarded. A display's lower bound is queued, so never one.
  pure def readable(held: Run): bool = sourceStatus(held) == COMPLETED and not(held.unresolved) and held.guard == 0

  // The concluded run of the name's entry (Check.Concluded, as main's applyCheckRun keeps it). An
  // entry shown completed concludes and keeps none; one shown in progress, also for a hidden run,
  // keeps the higher id of the highest readable run below it and the value its record carries. A
  // carried value counts only below the entry, where its run is neither unresolved nor guarded and
  // the series holds that run not completed or completed with the carried conclusion.
  pure def concludedOf(r: Record, primary: Projected, carried: ConcludedRun): ConcludedRun =
    if (primary.id == 0 or primary.status == COMPLETED) NO_CONCLUDED
    else {
      val lower = IDS.fold(NO_CONCLUDED, (c, id) =>
        if (id < primary.id and id > c.id and readable(r.runs.get(id))) { id: id, conclusion: r.runs.get(id).conclusion } else c)
      val candidate = carried.id > 0 and carried.id < primary.id and not(hiddenRun(r, carried.id))
        and (sourceStatus(r.runs.get(carried.id)) != COMPLETED or r.runs.get(carried.id).conclusion == carried.conclusion)
      if (candidate and carried.id > lower.id) carried else lower
    }

  // evidenceCheck loses an unresolved or guarded completion's conclusion: the persisted PR entry is
  // in_progress with no conclusion, and the marker holds the run's id with no conclusion. For a
  // shared name the name's entry projects so while either App's newest run of it is unresolved or
  // guarded. The entry's time class is the named run's own, from its unmasked status, and none
  // while that run is unresolved, since two differing completions disagree on it. `carried` is the
  // concluded value of the record this write replaces. A bare read answer changes no PR projection.
  pure def projectionOf(r: Record, shared: bool, carried: ConcludedRun): Projection = {
    val other = otherOf(r, shared)
    val named = projectedRun(r, r.named, hiddenRun(r, r.named) or hiddenRun(r, other))
    {
      id: named.id,
      status: named.status,
      conclusion: named.conclusion,
      timeClass: if (namedRunOf(r).unresolved) TIME_ABSENT else timeClassOf(namedRunOf(r).status),
      guarded: named.guarded,
      legacy: false,
      other: projectedRun(r, other, hiddenRun(r, other)),
      concluded: concludedOf(r, named, carried),
    }
  }

  pure def project(ps: int -> Projection, prs: Set[int], r: Record, shared: bool): int -> Projection =
    PULL_REQUESTS.mapBy(p => if (prs.contains(p)) projectionOf(r, shared, ps.get(p).concluded) else ps.get(p))

  // The snapshot's entries of a projection: the name's entry, and the other App's run.
  pure def checkOf(o: Projection): Observation = { id: o.id, status: o.status, conclusion: o.conclusion }
  pure def otherCheckOf(o: Projection): Observation = { id: o.other.id, status: o.other.status, conclusion: o.other.conclusion }

  // The summary waits for every check of the record to finish: the name's entry and the other
  // App's run of it (terminal).
  pure def settles(o: Projection): bool =
    o.status == COMPLETED and (o.other.id == 0 or o.other.status == COMPLETED)

  // The name's group: failed where its entry or the other App's newest run of it failed
  // (settledPlacement), so one App's pass never hides another App's failure.
  pure def groupOf(o: Projection): str =
    if (o.other.id > 0 and o.other.conclusion == FAILURE) FAILURE else o.conclusion

  // This build's settlement entry of projection o, with whether the evidence record r holds a run
  // of the entry unresolved or guarded, read live from r.
  pure def entryOf(o: Projection, r: Record): Entry =
    { id: o.id, conclusion: groupOf(o), unresolved: r.present and (hiddenRun(r, o.id) or hiddenRun(r, o.other.id)) }

  // Each App's newest run of this name, in the live evidence, not just the entries a possibly stale
  // PR record still holds. Older reruns of one App cannot decide that App's current group.
  pure def evidenceBlocksPass(r: Record, shared: bool): bool =
    r.present and IDS.exists(id =>
      (id == r.named or id == otherOf(r, shared)) and
      (hiddenRun(r, id) or resolvedFailure(r.runs.get(id))))

  // The build before settled the current generation of a record (its claim and mark).
  pure def legacySettled(s: Settlement, l: Published): bool = l.entry.id > 0 and l.generation == s.generation

  // Both builds share SettledEmitted, including after a non-rearming derived restoration.
  pure def settled(s: Settlement, l: Published): bool =
    not(s.claim.present) and ((s.published.entry.id > 0 and s.published.generation == s.generation) or legacySettled(s, l))

  // Whether a write of a pull request's record re-arms it: a change of the time-free snapshot's
  // entries. The marker alone changes no snapshot. Where the build before wrote the record last, or
  // writes it, only the name's entry counts, since that build keeps no other runs; this build's
  // write that restores `ext` there re-arms only where the build before settled the current
  // generation and its group differs (buildBeforesGroupsDiffer).
  pure def rearms(before: Projection, after: Projection, settledBefore: bool): bool =
    if (before.legacy or after.legacy)
      checkOf(before) != checkOf(after) or (before.legacy and not(after.legacy) and settledBefore and groupOf(before) != groupOf(after))
    else
      checkOf(before) != checkOf(after) or otherCheckOf(before) != otherCheckOf(after)

  // A change of the name's entry's time class alone, at the same id, status and conclusion. Its
  // write re-arms (diffChecks compares the whole entry) and so loses the restore-only exemption,
  // but the time-free snapshot moves only where it restores a legacy record with another App's
  // entry. It advances C where that hash moves, where the record is settled, or where the current
  // generation's claim holds it (rearm, sealRecord); otherwise C stays, though the write happens.
  // The build before's write hashes neither side's `ext`, so its own hash never moves here.
  pure def classRearms(before: Projection, after: Projection, s: Settlement, l: Published): bool = and {
    checkOf(before) == checkOf(after),
    before.timeClass != after.timeClass,
    or {
      before.legacy and not(after.legacy) and after.other.id > 0,
      settled(s, l),
      s.claim.present and s.claim.gen == s.generation,
    },
  }

  // A change of the concluded value, which this build's snapshot hashes (State.Hash) and the build
  // before neither keeps nor hashes. This build's write that regains a value the build before
  // dropped re-arms too: the model's records that keep one never stand settled or claimed at that
  // snapshot, so sealRecord's restore exemption never applies to them.
  pure def concludedRearms(before: Projection, after: Projection): bool =
    not(after.legacy) and before.concluded != after.concluded

  // Each snapshot-changing write of an existing record advances generation by one, except a
  // restoring-only write; a class-only write advances it where classRearms holds, and no write
  // advances it twice. Creation is 0 to 1; the build before's snapshot hash ignores `ext`.
  pure def rearmProjections(ss: int -> Settlement, before: int -> Projection, after: int -> Projection, ls: int -> Published): int -> Settlement =
    PULL_REQUESTS.mapBy(p => {
      val s = ss.get(p)
      val settledBefore = legacySettled(s, ls.get(p))
      if (not(rearms(before.get(p), after.get(p), settledBefore) or concludedRearms(before.get(p), after.get(p))
        or classRearms(before.get(p), after.get(p), s, ls.get(p)))) s
      else { ...s, generation: s.generation + 1 }
    })

  // Count distinct positive names at or below g once, at their first occurrence in (C, P, L).
  // Zero stays zero; the original tuple need not be ordered or canonical.
  pure def generationRank(g: int, c: int, pub: int, leg: int): int =
    if (g == 0) 0 else
      (if (c > 0 and c <= g) 1 else 0) +
      (if (pub > 0 and pub <= g and pub != c) 1 else 0) +
      (if (leg > 0 and leg <= g and leg != c and leg != pub) 1 else 0)

  type GenerationState = {
    settlements: int -> Settlement,
    legacySettlements: int -> Published,
  }

  pure def normalizeGenerations(ss: int -> Settlement, ls: int -> Published): GenerationState =
    if (not(NORMALIZE)) { settlements: ss, legacySettlements: ls }
    else {
      val ranked = PULL_REQUESTS.mapBy(p => {
        val s = ss.get(p)
        val l = ls.get(p)
        {
          settlement: { ...s, generation: generationRank(s.generation, s.generation, s.published.generation, l.generation),
            claim: if (s.claim.present) { ...s.claim, gen: generationRank(s.claim.gen, s.generation, s.published.generation, l.generation) } else NO_CLAIM,
            published: { ...s.published, generation: generationRank(s.published.generation, s.generation, s.published.generation, l.generation) } },
          legacy: { ...l, generation: generationRank(l.generation, s.generation, s.published.generation, l.generation) },
        }
      })
      {
        settlements: PULL_REQUESTS.mapBy(p => ranked.get(p).settlement),
        legacySettlements: PULL_REQUESTS.mapBy(p => ranked.get(p).legacy),
      }
    }

  // ---- Actions ----

  action init = all {
    github' = {
      runs: IDS.mapBy(id => if (id == 1) { status: QUEUED, conclusion: NONE } else NOT_CREATED),
      changed: false,
      inflight: Set({ id: 1, status: QUEUED, conclusion: NONE }),
      pullRequests: Set(1),
      shared: false,
    },
    record' = noRecord(0),
    seq' = 0,
    reached' = { series: 0, status: IDS.mapBy(_ => ABSENT), failed: Set(), named: 0, namedStatus: ABSENT },
    reads' = { started: 0, pending: Set() },
    sender' = { owed: List(), unmarked: NO_REVISION, published: NO_REVISION },
    projections' = PULL_REQUESTS.mapBy(_ => NO_PROJECTION),
    settlements' = PULL_REQUESTS.mapBy(_ => NO_SETTLEMENT),
    legacySettlements' = PULL_REQUESTS.mapBy(_ => NO_PUBLISHED),
    events' = { expiries: 0, crashes: 0 },
    settlementEmissions' = List(),
    mbtStep' = if (NORMALIZE) MBT_IDLE else { ...MBT_IDLE, leaf: "init" },
  }

  // GitHub changes only before the record's first expiry, which comes seven days after its last
  // change (README, "Bounds"); what it sent before still arrives after it.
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
    legacySettlements' = legacySettlements,
    events' = events,
    settlementEmissions' = List(),
  }

  // A run moves from queued to in progress, and from in progress to completed.
  action advance(id: int): bool = {
    val now = github.runs.get(id)
    all {
      now.status == QUEUED or now.status == IN_PROGRESS,
      change(id, if (now.status == QUEUED) { status: IN_PROGRESS, conclusion: NONE } else { status: COMPLETED, conclusion: SUCCESS }, github.changed),
      mbtStep' = if (NORMALIZE) MBT_IDLE else { ...MBT_IDLE, leaf: "advance", id: id },
    }
  }

  // The run's App changes the conclusion of a completed run, once in the model.
  action changeConclusion(id: int): bool = all {
    not(github.changed),
    github.runs.get(id).status == COMPLETED,
    change(id, { status: COMPLETED, conclusion: FAILURE }, true),
    mbtStep' = if (NORMALIZE) MBT_IDLE else { ...MBT_IDLE, leaf: "changeConclusion", id: id },
  }

  // A rerun on one SHA: GitHub makes check run 2, of the same name, once run 1 has completed.
  action rerun = all {
    github.runs.get(1).status == COMPLETED,
    github.runs.get(2).status == ABSENT,
    change(2, { status: QUEUED, conclusion: NONE }, github.changed),
    mbtStep' = if (NORMALIZE) MBT_IDLE else { ...MBT_IDLE, leaf: "rerun" },
  }

  // One name, two Apps: App B makes check run 2 of the name beside App A's run 1, in place of a
  // rerun.
  action secondApp = all {
    changing(events),
    github.runs.get(2).status == ABSENT,
    github' = {
      ...github,
      runs: github.runs.set(2, { status: QUEUED, conclusion: NONE }),
      inflight: github.inflight.union(Set({ id: 2, status: QUEUED, conclusion: NONE })),
      shared: true,
    },
    record' = record,
    seq' = seq,
    reached' = reached,
    reads' = reads,
    sender' = sender,
    projections' = projections,
    settlements' = settlements,
    legacySettlements' = legacySettlements,
    events' = events,
    settlementEmissions' = List(),
    mbtStep' = if (NORMALIZE) MBT_IDLE else { ...MBT_IDLE, leaf: "secondApp" },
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
    legacySettlements' = legacySettlements,
    events' = events,
    settlementEmissions' = List(),
    mbtStep' = if (NORMALIZE) MBT_IDLE else { ...MBT_IDLE, leaf: "listOnSecondPullRequest" },
  }

  // Commits r as the head's next version: the head sequence grows by one and never restarts, and
  // the version's text is frozen in an owed revision. A change waits while two are owed. The series
  // counts each pull request whose record the change bridged, and the lowest-numbered one it names:
  // a webhook's change writes one record for each listed pull request, and only the first commits.
  action commit(r: Record, rs: Reads, prs: Set[int]): bool = {
    val ps = project(projections, prs, r, github.shared)
    val generations = normalizeGenerations(rearmProjections(settlements, projections, ps, legacySettlements), legacySettlements)
    val written = prs.filter(p => prs.forall(q => p <= q))
    all {
      seq < MAX_SEQ,
      sender.owed.length() < SLOTS,
      github' = github,
      record' = { ...r, bridged: r.bridged.union(withRecords(projections)).union(written) },
      seq' = seq + 1,
      reached' = reach(reached, r),
      reads' = rs,
      sender' = { ...sender, owed: sender.owed.append({ series: r.series, seq: seq + 1, text: text(r) }) },
      projections' = ps,
      settlements' = generations.settlements,
      legacySettlements' = generations.legacySettlements,
      events' = events,
      settlementEmissions' = List(),
    }
  }

  // Every observation-created series is incomplete and asks a whole read, including queued.
  action recreate(o: Observation): bool = {
    val r = carriedRecord(observeRecord(bridgedRecord(newRecord(record.series + 1, seq + 1), projections, seq + 1, false), o, seq + 1), projections, seq + 1)
    all {
      not(record.present),
      github.inflight.contains(o),
      commit({ ...r, readAsked: true }, reads, github.pullRequests),
      mbtStep' = if (NORMALIZE) MBT_IDLE else { ...MBT_IDLE, leaf: "recreate", observation: o },
    }
  }

  // The webhook names every listed PR. Even an equal/older input writes those projections,
  // while committing no evidence version unless the bridge or observation changes it.
  action observe(o: Observation): bool = {
    val r = carriedRecord(observeRecord(bridgedRecord(record, projections, seq + 1, true), o, seq + 1), projections, seq + 1)
    val ps = project(projections, github.pullRequests, r, github.shared)
    val generations = normalizeGenerations(rearmProjections(settlements, projections, ps, legacySettlements), legacySettlements)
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
        settlements' = generations.settlements,
        legacySettlements' = generations.legacySettlements,
        events' = events,
        settlementEmissions' = List(),
      },
      mbtStep' = if (NORMALIZE) MBT_IDLE else { ...MBT_IDLE, leaf: "observe", observation: o },
    }
  }

  // The record's seven-day expiry: the record goes, and its owed revisions and guard records with
  // it. The head sequence and each pull request's record and settlement state stay.
  action expire = all {
    record.present,
    events.expiries < MAX_EXPIRIES,
    github' = github,
    record' = noRecord(record.series),
    seq' = seq,
    reached' = reached,
    reads' = reads,
    sender' = { ...sender, owed: List(), unmarked: NO_REVISION },
    projections' = projections,
    settlements' = settlements,
    legacySettlements' = legacySettlements,
    events' = { ...events, expiries: events.expiries + 1 },
    settlementEmissions' = List(),
    mbtStep' = if (NORMALIZE) MBT_IDLE else { ...MBT_IDLE, leaf: "expire" },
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
    legacySettlements' = legacySettlements,
    events' = events,
    settlementEmissions' = List(),
    mbtStep' = if (NORMALIZE) MBT_IDLE else { ...MBT_IDLE, leaf: "startRead" },
  }

  // The answer of a read, in any order: it always commits a version and makes the record complete.
  action answerRead(rd: Read): bool = all {
    reads.pending.contains(rd),
    commit(answerRecord(record, rd, projections, seq + 1, true), { ...reads, pending: reads.pending.exclude(Set(rd)) }, Set()),
    mbtStep' = if (NORMALIZE) MBT_IDLE else { ...MBT_IDLE, leaf: "answerRead", read: rd },
  }

  // A partial answer of a read: the runs read whole, another list not. It commits a version, as a
  // whole answer does, and leaves the record not complete.
  action answerPartialRead(rd: Read): bool = all {
    reads.pending.contains(rd),
    commit(answerRecord(record, rd, projections, seq + 1, false), { ...reads, pending: reads.pending.exclude(Set(rd)) }, Set()),
    mbtStep' = if (NORMALIZE) MBT_IDLE else { ...MBT_IDLE, leaf: "answerPartialRead", read: rd },
  }

  // An answer of a read that read GitHub not whole: it commits a version, which answers the read,
  // and clears no guard.
  action answerUnreadable(rd: Read): bool = all {
    reads.pending.contains(rd),
    commit(unreadableRecord(record, rd, projections, seq, seq + 1), { ...reads, pending: reads.pending.exclude(Set(rd)) }, Set()),
    mbtStep' = if (NORMALIZE) MBT_IDLE else { ...MBT_IDLE, leaf: "answerUnreadable", read: rd },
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
    sender' = { owed: sender.owed.tail(), unmarked: NO_REVISION, published: sender.owed[0] },
    projections' = projections,
    settlements' = settlements,
    legacySettlements' = legacySettlements,
    events' = events,
    settlementEmissions' = List(),
    mbtStep' = if (NORMALIZE) MBT_IDLE else { ...MBT_IDLE, leaf: "publishRevision" },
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
    sender' = { ...sender, unmarked: sender.owed[0], published: sender.owed[0] },
    projections' = projections,
    settlements' = settlements,
    legacySettlements' = legacySettlements,
    events' = { ...events, crashes: events.crashes + 1 },
    settlementEmissions' = List(),
    mbtStep' = if (NORMALIZE) MBT_IDLE else { ...MBT_IDLE, leaf: "crashBeforeRevisionMark" },
  }

  // The build before's rank of a status at an equal time (statusRank): a completion above the rest.
  pure def statusRank(status: int): int = if (status == COMPLETED) 1 else 0

  // Whether the build before lets observation o replace entry e of the same run by their times
  // (observationMayReplace), o's time being its own state's class: an entry with no time takes any
  // time; o with no time never displaces a timed entry; a later time replaces an earlier one and an
  // earlier one never replaces a later; at an equal time the status rank decides.
  pure def observationMayReplace(e: Projection, o: Observation): bool = {
    val at = timeClassOf(o.status)
    if (e.timeClass == TIME_ABSENT) true
    else if (at == TIME_ABSENT) false
    else if (at != e.timeClass) at > e.timeClass
    else statusRank(o.status) >= statusRank(e.status)
  }

  // The build before's fold of observation o into pull request p's record (applyCheckRun): a lower
  // check-run id changes nothing; a higher one replaces the entry; and the same id is replaced where
  // observationMayReplace admits o. So a masked in-progress entry with no time takes both an
  // in-progress observation, which supplies its start, and a queued one. A state the record holds
  // already, with its time, changes nothing, and writes nothing.
  pure def legacyReplaces(e: Projection, o: Observation): bool =
    o.id > e.id or (o.id == e.id and observationMayReplace(e, o)
      and (o.status != e.status or o.conclusion != e.conclusion or timeClassOf(o.status) != e.timeClass))

  // The build before writes pull request p's record from a webhook observation that names p, with
  // the observation's own time class. Its write drops `ext`, the marker and the other App's run with
  // it, and stores schema 1. A change of the entry's id, status or conclusion re-arms the record; a
  // change of its time alone advances the generation only where rearm does (classRearms). It never
  // writes the evidence record.
  action legacyWrite(p: int, o: Observation): bool = {
    val ps = projections.set(p, { id: o.id, status: o.status, conclusion: o.conclusion, timeClass: timeClassOf(o.status), guarded: false, legacy: true, other: NO_PROJECTED, concluded: NO_CONCLUDED })
    val generations = normalizeGenerations(rearmProjections(settlements, projections, ps, legacySettlements), legacySettlements)
    all {
      github.pullRequests.contains(p),
      github.inflight.contains(o),
      legacyReplaces(projections.get(p), o),
      github' = github,
      record' = record,
      seq' = seq,
      reached' = reached,
      reads' = reads,
      sender' = sender,
      projections' = ps,
      settlements' = generations.settlements,
      legacySettlements' = generations.legacySettlements,
      events' = events,
      settlementEmissions' = List(),
      mbtStep' = if (NORMALIZE) MBT_IDLE else { ...MBT_IDLE, leaf: "legacyWrite", p: p, observation: o },
    }
  }

  // The build before's metadata-only MarkVerified rewrite drops `ext` while carrying the masked
  // primary CI entry unchanged, its time class included. It changes no generation and supplies no
  // evidence input.
  action legacyCarryMasked(p: int): bool = {
    val o = projections.get(p)
    all {
      github.pullRequests.contains(p),
      not(o.legacy),
      o.status == IN_PROGRESS and o.conclusion == NONE and (o.guarded or o.other.guarded),
      github' = github,
      record' = record,
      seq' = seq,
      reached' = reached,
      reads' = reads,
      sender' = sender,
      projections' = projections.set(p, { ...o, guarded: false, legacy: true, other: NO_PROJECTED, concluded: NO_CONCLUDED }),
      settlements' = settlements,
      legacySettlements' = legacySettlements,
      events' = events,
      settlementEmissions' = List(),
      mbtStep' = if (NORMALIZE) MBT_IDLE else { ...MBT_IDLE, leaf: "legacyCarryMasked", p: p },
    }
  }

  // Frozen main refuses settled records. An unclaimed record claims and marks at C; an existing
  // claim is reclaimed only, advancing C and dropping ext without a publication or a new claim.
  // Either branch keeps the primary entry and its time class.
  action legacyObserve(p: int): bool = {
    val o = projections.get(p)
    val s = settlements.get(p)
    val published: Published = { generation: s.generation, entry: { id: o.id, conclusion: o.conclusion, unresolved: false } }
    val ss = if (s.claim.present) settlements.set(p, { ...s, generation: s.generation + 1, claim: NO_CLAIM }) else settlements
    val ls = if (s.claim.present) legacySettlements else legacySettlements.set(p, published)
    val generations = normalizeGenerations(ss, ls)
    all {
      o.status == COMPLETED,
      not(settled(s, legacySettlements.get(p))),
      github' = github,
      record' = record,
      seq' = seq,
      reached' = reached,
      reads' = reads,
      sender' = sender,
      projections' = projections.set(p, { ...o, guarded: false, legacy: true, other: NO_PROJECTED, concluded: NO_CONCLUDED }),
      settlements' = generations.settlements,
      legacySettlements' = generations.legacySettlements,
      events' = events,
      settlementEmissions' = List(),
      mbtStep' = if (NORMALIZE) MBT_IDLE else { ...MBT_IDLE, leaf: "legacyObserve", p: p },
    }
  }

  // One authorization decision supplies both the protocol update and the emission diagnostic.
  // An identical renewed claim emits even when its persisted publication fields do not change.
  pure def settle(s: Settlement, o: Projection, marked: bool, r: Record, shared: bool, authorized: bool): { settlement: Settlement, emits: bool } = {
    val e = if (s.claim.present) s.entry else entryOf(o, r)
    if (not(authorized)) { settlement: s, emits: false }
    else {
      settlement: {
        generation: s.generation,
        entry: e,
        claim: if (marked) NO_CLAIM else { present: true, gen: s.generation },
        top: if (entryRank(e) > s.top) entryRank(e) else s.top,
        published: { generation: s.generation, entry: e },
        passSafe: e.conclusion != SUCCESS or not(evidenceBlocksPass(r, shared)),
      },
      emits: true,
    }
  }

  // The bridge is shared by pre-claim and pre-publish authorization. A write defers an unclaimed
  // pass; a renewed claim instead rechecks its generation and snapshot after this same bridge.
  type SummaryPass = {
    evidence: Record,
    sequence: int,
    reached: Reached,
    sender: Sender,
    projections: int -> Projection,
    settlements: int -> Settlement,
    valid: bool,
  }
  type SummaryResult = { pass: SummaryPass, emissions: List[Emission] }

  // The publish gate (bridgeRead): a completed entry of the record whose run the evidence holds
  // unresolved or guarded. It is kept out of the accounting, so a write from the evidence ends it.
  pure def gated(r: Record, o: Projection): bool =
    (o.status == COMPLETED and hiddenRun(r, o.id)) or (o.other.status == COMPLETED and hiddenRun(r, o.other.id))

  pure def requiresRestore(r: Record, o: Projection, shared: bool): bool = {
    val derived = projectionOf(r, shared, o.concluded)
    val differs =
    r.present and (checkOf(o) != checkOf(derived) or otherCheckOf(o) != otherCheckOf(derived))
    (r.present and o.legacy) or differs
  }

  // Apply bridgeRead once, retaining whether it wrote even on a restore-only conversion.
  pure def restorePull(pass: SummaryPass, p: int, shared: bool, ls: int -> Published): { pass: SummaryPass, wrote: bool } = {
    val o = pass.projections.get(p)
    if (not(pass.valid)) { pass: pass, wrote: false }
    else {
      val active = pass.evidence.present
      val base = if (active) pass.evidence else newRecord(pass.evidence.series + 1, pass.sequence + 1)
      val trial = carryConcluded(bridgeProjection(base, p, o, pass.sequence + 1, active), o.concluded, pass.sequence + 1)
      if (trial != pass.evidence or gated(pass.evidence, o) or requiresRestore(pass.evidence, o, shared)) {
        val r = carriedRecord(bridgedRecord(base, pass.projections, pass.sequence + 1, active), pass.projections, pass.sequence + 1)
        val ps = project(pass.projections, Set(p), r, shared)
        val ss = rearmProjections(pass.settlements, pass.projections, ps, ls)
        // A rewrite the evidence already accounts for commits no evidence version.
        val nextPass =
          if (r == pass.evidence) { ...pass, projections: ps, settlements: ss }
          else {
            evidence: { ...r, bridged: r.bridged.union(withRecords(pass.projections)) },
            sequence: pass.sequence + 1,
            reached: reach(pass.reached, r),
            sender: { ...pass.sender, owed: pass.sender.owed.append({ series: r.series, seq: pass.sequence + 1, text: text(r) }) },
            projections: ps,
            settlements: ss,
            valid: pass.valid and pass.sequence < MAX_SEQ and pass.sender.owed.length() < SLOTS,
          }
        { pass: nextPass, wrote: true }
      } else { pass: pass, wrote: false }
    }
  }

  // One native pass skips, renews, reclaims, or claims, in the summary loop's order. Reclaim
  // precedes bridgeBeforeClaim but its generation bump makes the cached generation CAS fail.
  pure def summarizePull(result: SummaryResult, p: int, marked: bool, shared: bool, ls: int -> Published): SummaryResult = {
    val pass = result.pass
    val o = pass.projections.get(p)
    val s = pass.settlements.get(p)
    if (not(settles(o)) or settled(s, ls.get(p))) result
    else {
      val renew = s.claim.present and s.claim.gen == s.generation
      val reclaim = s.claim.present and s.claim.gen < s.generation
      val ss = if (reclaim) pass.settlements.set(p, { ...s, generation: s.generation + 1, claim: NO_CLAIM }) else pass.settlements
      val restored = restorePull({ ...pass, settlements: ss }, p, shared, ls)
      val after = restored.pass
      val current = after.settlements.get(p)
      val projection = after.projections.get(p)
      val authorized = not(reclaim) and
        (if (renew) current.generation == s.generation and checkOf(projection) == checkOf(o) and otherCheckOf(projection) == otherCheckOf(o)
         else not(restored.wrote))
      val decision = settle(current, projection, marked, after.evidence, shared, authorized)
      {
        pass: { ...after, settlements: after.settlements.set(p, decision.settlement) },
        emissions: if (decision.emits)
          result.emissions.append({ pull: p, published: decision.settlement.published })
          else result.emissions,
      }
    }
  }

  // A crash compares the raw protocol pass, never normalized names or diagnostic carriers.
  action summary(marked: bool): bool = {
    val before: SummaryPass = {
      evidence: record, sequence: seq, reached: reached, sender: sender,
      projections: projections, settlements: settlements, valid: true,
    }
    val after = summarizePull(summarizePull({ pass: before, emissions: List() }, 1, marked, github.shared, legacySettlements), 2, marked, github.shared, legacySettlements)
    val generations = normalizeGenerations(after.pass.settlements, legacySettlements)
    all {
      after.pass.valid,
      marked or after.pass != before,
      github' = github,
      record' = after.pass.evidence,
      seq' = after.pass.sequence,
      reached' = after.pass.reached,
      reads' = reads,
      sender' = after.pass.sender,
      projections' = after.pass.projections,
      settlements' = generations.settlements,
      legacySettlements' = generations.legacySettlements,
      events' = if (marked) events else { ...events, crashes: events.crashes + 1 },
      settlementEmissions' = if (NORMALIZE) List() else after.emissions,
    }
  }

  action publishSettlements = all {
    summary(true),
    mbtStep' = if (NORMALIZE) MBT_IDLE else { ...MBT_IDLE, leaf: "publishSettlements" },
  }

  // Replica instances may each stop after publication and before marking. Recovery retains
  // both generations and snapshots; the replay must control claim freshness explicitly.
  action crashBeforeSettlementMark = all {
    events.crashes < MAX_CRASHES,
    summary(false),
    mbtStep' = if (NORMALIZE) MBT_IDLE else { ...MBT_IDLE, leaf: "crashBeforeSettlementMark" },
  }

  action step = any {
    {
      nondet id = IDS.oneOf()
      any { advance(id), changeConclusion(id) }
    },
    any { rerun, secondApp },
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
      any { answerRead(rd), answerPartialRead(rd), answerUnreadable(rd) }
    },
    {
      nondet p = PULL_REQUESTS.oneOf()
      nondet o = github.inflight.oneOf()
      any { legacyWrite(p, o), legacyObserve(p), legacyCarryMasked(p) }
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
      IDS.forall(id => sourceStatus(record.runs.get(id)) >= reached.status.get(id)),
      reached.failed.forall(id => {
        val held = record.runs.get(id)
        not(held.status == COMPLETED and not(held.unresolved) and held.conclusion == SUCCESS)
      }),
      record.named > reached.named or (record.named == reached.named and namedStatusOf(record) >= reached.namedStatus),
    }

  // The owed revisions, in the loop's order of publishing: within a series, each has a higher
  // sequence than the one before it and a text forward of its text; a revision published before a
  // crash is sent again as the first owed one, with its sequence and text.
  invariant revisionsNeverBackward = and {
    1.to(sender.owed.length() - 1).forall(i => {
      val a = sender.owed[i - 1]
      val b = sender.owed[i]
      a.series != b.series or (a.seq < b.seq and forward(a.text, b.text))
    }),
    sender.unmarked.seq > 0 implies (sender.owed.length() > 0 and sender.owed[0] == sender.unmarked),
    (record.present and sender.published.series == record.series) implies
      forward(sender.published.text, text(record)),
  }

  // Each pull request's settlements in generation order never name a lower check-run id or move
  // the same id from failure back to success. A resend carries its generation's entry, and no
  // settlement passes a run the evidence held unresolved or guarded when it was published.
  invariant settlementsNeverBackward = PULL_REQUESTS.forall(p => {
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

  // Imported displays and unconfirmed held lower bounds are not source-established statuses.
  invariant sourceNeverAhead = IDS.forall(id => sourceStatus(record.runs.get(id)) <= github.runs.get(id).status)

  // A name's group cannot pass at emission time while the live evidence holds any App's newest
  // run of it failed, unresolved or guarded. Old publications are not rejudged against later input.
  invariant settlementGroupsSafe = PULL_REQUESTS.forall(p => settlements.get(p).passSafe)

  // ---- The witnesses ----

  // The record expired and an observation or a read answer made it again.
  observation expiredAndMadeAgain = record.present and record.series == 2

  // A read answer made the record complete.
  observation readAnswered = record.present and record.complete

  // The revision loop published a revision and crashed before its mark: it is still owed and waits
  // to be sent again.
  observation crashBetweenPublishAndMark = sender.unmarked.seq > 0

  // The one record holds both runs of the name and names the rerun, of the same App.
  observation rerunOnOneSHA = and {
    record.present,
    not(github.shared),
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

  // The partial answer of the read begun at time t.
  action answerPartialReadOf(t: int): bool = {
    nondet rd = reads.pending.filter(r => r.time == t).oneOf()
    answerPartialRead(rd)
  }

  // The unreadable answer of the read begun at time t.
  action answerUnreadableOf(t: int): bool = {
    nondet rd = reads.pending.filter(r => r.time == t).oneOf()
    answerUnreadable(rd)
  }
}

// Exact generations and the original scripted schedules belong to this concrete instance.
module ci_fold {
  import ci_fold_core(NORMALIZE = false) as core

  action init = core::init
  action step = core::step
  invariant neverBackward = core::neverBackward
  invariant sourceNeverAhead = core::sourceNeverAhead
  invariant settlementsNeverBackward = core::settlementsNeverBackward
  invariant revisionsNeverBackward = core::revisionsNeverBackward
  invariant settlementGroupsSafe = core::settlementGroupsSafe
  observation expiredAndMadeAgain = core::expiredAndMadeAgain
  observation readAnswered = core::readAnswered
  observation crashBetweenPublishAndMark = core::crashBetweenPublishAndMark
  observation rerunOnOneSHA = core::rerunOnOneSHA
  observation oneSHAOnTwoPullRequests = core::oneSHAOnTwoPullRequests

  run expiredAndMadeAgainTest =
    core::init
      .then(core::recreate(core::QUEUED_1))
      .then(core::expire)
      .then(core::recreate(core::QUEUED_1))
      .expect(core::expiredAndMadeAgain and core::neverBackward and core::seq == 2 and not(core::record.complete))

  run readAnsweredTest =
    core::init
      .then(core::recreate(core::QUEUED_1))
      .then(core::startRead)
      .then(core::answerReadOf(1))
      .expect(core::readAnswered and core::neverBackward and core::seq == 2)

  run crashBetweenPublishAndMarkTest =
    core::init
      .then(core::recreate(core::QUEUED_1))
      .then(core::crashBeforeRevisionMark)
      .expect(core::crashBetweenPublishAndMark and core::neverBackward and core::sender.owed[0].seq == 1)
      .then(core::publishRevision)
      .expect(core::sender.owed.length() == 0 and not(core::crashBetweenPublishAndMark) and core::neverBackward)

  run rerunOnOneSHATest =
    core::init
      .then(core::recreate(core::QUEUED_1))
      .then(core::advance(1))
      .then(core::advance(1))
      .then(core::rerun)
      .then(core::observe(core::QUEUED_2))
      .expect(core::rerunOnOneSHA and core::neverBackward)

  run oneSHAOnTwoPullRequestsTest =
    core::init
      .then(core::advance(1))
      .then(core::advance(1))
      .then(core::listOnSecondPullRequest)
      .then(core::recreate(core::completed(1, core::SUCCESS)))
      .then(core::publishSettlements)
      .expect(core::oneSHAOnTwoPullRequests and core::neverBackward)

  // A record made by a late completion is not complete and asks a read, and it settles; a queued
  // observation after it moves nothing back.
  run aLateCompletionAsksAReadTest =
    core::init
      .then(core::advance(1))
      .then(core::advance(1))
      .then(core::recreate(core::completed(1, core::SUCCESS)))
      .expect(core::record.readAsked and not(core::record.complete) and core::ready(core::record))
      .then(core::observe(core::QUEUED_1))
      .expect(core::seq == 1 and core::record.runs.get(1).status == core::COMPLETED)

  // Two different completions are unresolved and never ready; a read that began after both settles
  // them.
  run aReadSettlesTwoCompletionsTest =
    core::init
      .then(core::advance(1))
      .then(core::advance(1))
      .then(core::changeConclusion(1))
      .then(core::recreate(core::completed(1, core::SUCCESS)))
      .then(core::observe(core::completed(1, core::FAILURE)))
      .expect(core::record.runs.get(1).unresolved and core::record.readAsked and not(core::ready(core::record)))
      .then(core::startRead)
      .then(core::publishRevision)
      .then(core::answerReadOf(1))
      .expect(not(core::record.runs.get(1).unresolved) and core::record.runs.get(1).conclusion == core::FAILURE and core::ready(core::record))

  // Of two read answers that differ, the later read wins; an observation that differs from the
  // read answer the record holds is a stale one and makes the run unresolved again.
  run theLaterReadWinsTest =
    core::init
      .then(core::advance(1))
      .then(core::advance(1))
      .then(core::startRead)
      .then(core::answerReadOf(1))
      .then(core::changeConclusion(1))
      .then(core::startRead)
      .then(core::answerReadOf(2))
      .expect(core::record.runs.get(1).conclusion == core::FAILURE and core::record.runs.get(1).read == 2 and core::neverBackward)
      .then(core::publishRevision)
      .then(core::observe(core::completed(1, core::SUCCESS)))
      .expect(core::record.runs.get(1).unresolved and core::record.readAsked and not(core::ready(core::record)) and core::neverBackward)

  // A completion taken after a read began, which differs from its answer, leaves the run
  // unresolved.
  run aCompletionAfterTheBoundaryStaysUnresolvedTest =
    core::init
      .then(core::advance(1))
      .then(core::advance(1))
      .then(core::startRead)
      .then(core::changeConclusion(1))
      .then(core::recreate(core::completed(1, core::FAILURE)))
      .then(core::answerReadOf(1))
      .expect(core::record.runs.get(1).unresolved and core::record.readAsked and core::record.complete and not(core::ready(core::record)))

  // A crash after the summary loop published leaves the settlement unmarked; the next pass
  // publishes it again with the same generation and entry.
  run aSettlementIsPublishedAgainAfterACrashTest =
    core::init
      .then(core::advance(1))
      .then(core::advance(1))
      .then(core::recreate(core::completed(1, core::SUCCESS)))
      .then(core::crashBeforeSettlementMark)
      .expect(core::settlements.get(1).claim.present and core::settlements.get(1).published.generation == 1)
      .then(core::publishSettlements)
      .expect(not(core::settlements.get(1).claim.present) and core::settlements.get(1).generation == 1 and core::neverBackward)

  // After expiry the bridge keeps a settled failure. A late success makes it unresolved; a read
  // begun after that version settles it, so the old success never makes another generation.
  run theBridgeKeepsASettledFailureTest =
    core::init
      .then(core::advance(1))
      .then(core::advance(1))
      .then(core::changeConclusion(1))
      .then(core::recreate(core::completed(1, core::FAILURE)))
      .then(core::publishSettlements)
      .then(core::expire)
      .then(core::recreate(core::completed(1, core::SUCCESS)))
      .expect(core::record.runs.get(1).conclusion == core::NONE and core::record.runs.get(1).unresolved and core::record.readAsked and not(core::ready(core::record)) and core::neverBackward)
      .then(core::startRead)
      .then(core::answerReadOf(1))
      .expect(core::record.runs.get(1).conclusion == core::FAILURE and not(core::record.runs.get(1).unresolved) and core::ready(core::record) and core::neverBackward)

  // A read that spans expiry cannot settle a differing conclusion that the bridge takes after
  // its boundary.
  run aReadAcrossExpiryBridgesBeforeItsAnswerTest =
    core::init
      .then(core::advance(1))
      .then(core::advance(1))
      .then(core::startRead)
      .then(core::changeConclusion(1))
      .then(core::recreate(core::completed(1, core::FAILURE)))
      .then(core::publishSettlements)
      .then(core::expire)
      .then(core::answerReadOf(1))
      .expect(core::record.runs.get(1).conclusion == core::NONE and core::record.runs.get(1).unresolved and core::record.readAsked and not(core::ready(core::record)) and core::record.complete
        and not(core::record.runs.get(1).held) and core::neverBackward)

  // A read begun before the rerun existed cannot discard its higher id after expiry. The bridge
  // alone keeps the settlement forward; the summary loop has no lower-id guard.
  run aReadAcrossExpiryKeepsTheSettledRerunTest =
    core::init
      .then(core::advance(1))
      .then(core::advance(1))
      .then(core::startRead)
      .then(core::rerun)
      .then(core::advance(2))
      .then(core::advance(2))
      .then(core::recreate(core::completed(2, core::SUCCESS)))
      .then(core::publishSettlements)
      .then(core::expire)
      .then(core::answerReadOf(1))
      .expect(core::record.named == 2 and core::ready(core::record) and core::settlements.get(1).entry.id == 2 and core::neverBackward)

  // Preserved bridge replay prefixes, through each formerly disagreeing state.
  // Seed 0x51a9, trace_11, state 6: an older observation does not replace the PR's projection.
  run anUnsettledProjectionSurvivesExpiryTest =
    core::init
      .then(core::advance(1))
      .then(core::recreate({ id: 1, status: core::IN_PROGRESS, conclusion: core::NONE }))
      .then(core::observe(core::QUEUED_1))
      .then(core::publishRevision)
      .then(core::expire)
      .then(core::recreate(core::QUEUED_1))
      .expect(core::record.runs.get(1).status == core::QUEUED and core::record.runs.get(1).provenance == 0 and core::record.readAsked and core::projections.get(1).status == core::QUEUED and core::neverBackward)

  // Seed 0x51a7, trace_6, state 7: the read is equal to the bridged, unpublished completion.
  run aReadAcrossExpiryKeepsAnUnpublishedCompletionTest =
    core::init
      .then(core::advance(1))
      .then(core::advance(1))
      .then(core::recreate(core::completed(1, core::SUCCESS)))
      .then(core::observe(core::QUEUED_1))
      .then(core::startRead)
      .then(core::expire)
      .then(core::answerReadOf(1))
      .expect(core::record.runs.get(1).status == core::COMPLETED and not(core::record.runs.get(1).held) and core::record.runs.get(1).provenance == 0 and core::record.runs.get(1).read == 1 and core::record.runs.get(1).seq == 2 and core::neverBackward)

  // Seed 0x51a7, trace_7, state 15: an equal observation creates both PR projections.
  run aReadAcrossExpiryKeepsTheUnsettledQueuedRerunTest =
    core::init
      .then(core::startRead)
      .then(core::listOnSecondPullRequest)
      .then(core::answerReadOf(1))
      .then(core::observe(core::QUEUED_1))
      .then(core::observe(core::QUEUED_1))
      .then(core::observe(core::QUEUED_1))
      .then(core::crashBeforeRevisionMark)
      .then(core::advance(1))
      .then(core::publishRevision)
      .then(core::advance(1))
      .then(core::startRead)
      .then(core::rerun)
      .then(core::observe(core::QUEUED_2))
      .then(core::expire)
      .then(core::answerReadOf(2))
      .expect(core::record.named == 2 and core::record.runs.get(2).status == core::QUEUED and core::record.runs.get(2).held and core::record.runs.get(2).provenance == 0 and core::projections.get(1).id == 2 and core::projections.get(2).id == 2 and not(core::record.complete) and core::record.readAsked and core::neverBackward)

  // Seed 0x51a9, trace_2, state 8: taking the run whole does not clear the series' read ask.
  run aBridgeReadAskSurvivesANewerObservationTest =
    core::init
      .then(core::recreate(core::QUEUED_1))
      .then(core::advance(1))
      .then(core::listOnSecondPullRequest)
      .then(core::observe(core::QUEUED_1))
      .then(core::expire)
      .then(core::startRead)
      .then(core::recreate(core::QUEUED_1))
      .then(core::observe({ id: 1, status: core::IN_PROGRESS, conclusion: core::NONE }))
      .expect(core::record.readAsked and core::record.runs.get(1).status == core::IN_PROGRESS and core::neverBackward)

  // Seed 0x51a9, trace_3, state 10: a bare answer creates no PR projection.
  run aReadCreatedSeriesLaterProjectsItsNamedObservationTest =
    core::init
      .then(core::startRead)
      .then(core::listOnSecondPullRequest)
      .then(core::answerReadOf(1))
      .expect(core::projections.get(1) == core::NO_PROJECTION and core::projections.get(2) == core::NO_PROJECTION)
      .then(core::publishRevision)
      .then(core::advance(1))
      .then(core::observe({ id: 1, status: core::IN_PROGRESS, conclusion: core::NONE }))
      .then(core::advance(1))
      .then(core::expire)
      .then(core::startRead)
      .then(core::recreate(core::QUEUED_1))
      .expect(core::record.runs.get(1).status == core::QUEUED and core::record.runs.get(1).provenance == 0 and core::record.readAsked and core::neverBackward)

  // Seed 0x51a9, trace_8, state 12: run 2's latest projection, not a settlement, seeds it.
  run theUnsettledRerunsProjectionSurvivesExpiryTest =
    core::init
      .then(core::advance(1))
      .then(core::advance(1))
      .then(core::rerun)
      .then(core::listOnSecondPullRequest)
      .then(core::advance(2))
      .then(core::startRead)
      .then(core::answerReadOf(1))
      .then(core::changeConclusion(1))
      .then(core::advance(2))
      .then(core::observe({ id: 2, status: core::IN_PROGRESS, conclusion: core::NONE }))
      .then(core::expire)
      .then(core::recreate(core::QUEUED_2))
      .expect(core::record.named == 2 and core::record.runs.get(2).status == core::QUEUED and core::record.runs.get(2).provenance == 0 and core::record.readAsked and core::neverBackward)

  // Seed 0x51a7, trace_0, state 5, reconstructed from the unchanged model and matching
  // the preserved action list: queued recreation asks even while a read is already pending.
  run aQueuedRecreationAsksWhileAReadWaitsTest =
    core::init
      .then(core::recreate(core::QUEUED_1))
      .expect(core::record.readAsked)
      .then(core::crashBeforeRevisionMark)
      .then(core::expire)
      .then(core::startRead)
      .then(core::recreate(core::QUEUED_1))
      .expect(core::record.readAsked and not(core::record.complete) and core::record.series == 2 and core::neverBackward)

  // Seed 0x51a7, trace_11, state 6: a read begun before expiry does not suppress the ask.
  run aQueuedRecreationAsksAfterAPublishedRevisionTest =
    core::init
      .then(core::recreate(core::QUEUED_1))
      .expect(core::record.readAsked)
      .then(core::startRead)
      .then(core::crashBeforeRevisionMark)
      .then(core::publishRevision)
      .then(core::expire)
      .then(core::recreate(core::QUEUED_1))
      .expect(core::record.readAsked and not(core::record.complete) and core::record.series == 2 and core::neverBackward)

  // Source-derived candidate: preserve the safety assertion even if the faithful fold fails it.
  run aSettledFailureCannotPassAfterAnUnresolvedIntervalAndExpiryTest =
    core::init
      .then(core::advance(1))
      .then(core::advance(1))
      .then(core::changeConclusion(1))
      .then(core::recreate(core::completed(1, core::FAILURE)))
      .then(core::publishSettlements)
      .expect(core::settlements.get(1).published.entry.conclusion == core::FAILURE and core::neverBackward)
      .then(core::observe(core::completed(1, core::SUCCESS)))
      .expect(core::record.runs.get(1).unresolved and core::projections.get(1).status == core::IN_PROGRESS and core::projections.get(1).conclusion == core::NONE and core::neverBackward)
      .then(core::expire)
      .then(core::recreate(core::completed(1, core::SUCCESS)))
      .then(core::publishSettlements)
      .expect(core::settlementsNeverBackward and core::neverBackward)

  // ---- Recovery of unresolved ordering across expiry and the build before ----

  // The settled failure of run 1, then its stale success: the run is unresolved, and the pull
  // request's record holds it in progress, with the marker.
  run anUnresolvedRunAfterAPublishedFailure =
    core::init
      .then(core::advance(1))
      .then(core::advance(1))
      .then(core::changeConclusion(1))
      .then(core::recreate(core::completed(1, core::FAILURE)))
      .then(core::publishSettlements)
      .then(core::observe(core::completed(1, core::SUCCESS)))

  // The build before writes the stale success over the in-progress entry after expiry, and settles
  // it on its own channel. This build's next write bridges the record with no active evidence:
  // Option X guards the completed run, the stale success makes it unresolved, a read is asked, and
  // no pass is published until a read settles the run.
  run aBuildBeforeWriteAfterExpiryIsGuardedTest =
    anUnresolvedRunAfterAPublishedFailure
      .expect(core::projections.get(1).guarded and not(core::projections.get(1).legacy))
      .then(core::expire)
      .then(core::legacyWrite(1, core::completed(1, core::SUCCESS)))
      .expect(core::projections.get(1).legacy and core::projections.get(1).status == core::COMPLETED and core::projections.get(1).conclusion == core::SUCCESS and not(core::projections.get(1).guarded))
      .then(core::legacyObserve(1))
      .expect(core::legacySettlements.get(1).entry.conclusion == core::SUCCESS and core::settlements.get(1).published.entry.conclusion == core::FAILURE and core::neverBackward)
      .then(core::publishSettlements)
      .expect(core::settlements.get(1).published.entry.conclusion == core::FAILURE and core::seq == 2)
      .then(core::recreate(core::completed(1, core::SUCCESS)))
      .expect(core::record.runs.get(1).guard == 3 and core::record.runs.get(1).unresolved and core::record.readAsked and core::projections.get(1).status == core::IN_PROGRESS and core::projections.get(1).guarded and not(core::projections.get(1).legacy) and core::neverBackward)
      .then(core::publishSettlements)
      .expect(core::settlements.get(1).published.entry.conclusion == core::FAILURE and core::neverBackward)
      .then(core::startRead)
      .then(core::answerReadOf(1))
      .expect(core::record.runs.get(1).guard == 0 and core::record.runs.get(1).covered and core::record.runs.get(1).conclusion == core::FAILURE and not(core::record.runs.get(1).unresolved) and core::neverBackward)
      .then(core::observe(core::completed(1, core::FAILURE)))
      .then(core::publishSettlements)
      .expect(core::settlements.get(1).published.entry == { id: 1, conclusion: core::FAILURE, unresolved: false } and core::settlements.get(1).generation > core::legacySettlements.get(1).generation and core::neverBackward)

  // The build before writes the stale success while the evidence holds the run unresolved, and
  // this build writes nothing before the expiry: after it, Option X guards the record's run.
  run aBuildBeforeWriteBeforeExpiryIsGuardedAfterItTest =
    anUnresolvedRunAfterAPublishedFailure
      .then(core::legacyWrite(1, core::completed(1, core::SUCCESS)))
      .expect(core::projections.get(1).legacy and core::projections.get(1).conclusion == core::SUCCESS and core::record.runs.get(1).unresolved and core::neverBackward)
      .then(core::expire)
      .then(core::recreate(core::completed(1, core::SUCCESS)))
      .expect(core::record.runs.get(1).guard == 3 and core::record.runs.get(1).unresolved and core::projections.get(1).status == core::IN_PROGRESS and core::neverBackward)
      .then(core::publishSettlements)
      .expect(core::settlements.get(1).published.entry.conclusion == core::FAILURE and core::neverBackward)

  // The same write, then this build's summary pass before the expiry: the publish gate writes the
  // record again from the live evidence, which restores the marker with no evidence version, and
  // after the expiry the marker re-stamps a guard.
  run aBuildBeforeWriteBeforeExpiryIsRestoredByANewWriteTest =
    anUnresolvedRunAfterAPublishedFailure
      .then(core::legacyWrite(1, core::completed(1, core::SUCCESS)))
      .then(core::publishSettlements)
      .expect(core::seq == 2 and not(core::projections.get(1).legacy) and core::projections.get(1).guarded and core::projections.get(1).status == core::IN_PROGRESS and core::settlements.get(1).published.entry.conclusion == core::FAILURE and core::neverBackward)
      .then(core::expire)
      .then(core::recreate(core::completed(1, core::SUCCESS)))
      .expect(core::record.runs.get(1).guard == 3 and core::record.runs.get(1).unresolved and core::neverBackward)
      .then(core::publishSettlements)
      .expect(core::settlements.get(1).published.entry.conclusion == core::FAILURE and core::neverBackward)

  // A rollback writes the stale success after the first expiry; this build's next pass makes a
  // series and guards the run, and its write restores the marker; after the second expiry the
  // marker re-stamps the guard at the new series' first version, above the boundary of a read
  // begun before that expiry, which cannot clear it.
  run aNewWriteBetweenTwoExpiriesKeepsTheGuardTest =
    anUnresolvedRunAfterAPublishedFailure
      .then(core::expire)
      .then(core::legacyWrite(1, core::completed(1, core::SUCCESS)))
      .then(core::publishSettlements)
      .expect(core::record.series == 2 and core::record.runs.get(1).guard == 3 and core::projections.get(1).guarded and not(core::projections.get(1).legacy) and core::settlements.get(1).published.entry.conclusion == core::FAILURE and core::neverBackward)
      .then(core::startRead)
      .then(core::expire)
      .then(core::answerReadOf(1))
      .expect(core::record.series == 3 and core::record.runs.get(1).guard == 4 and core::record.readAsked and core::record.runs.get(1).conclusion == core::FAILURE and core::projections.get(1).status == core::IN_PROGRESS and core::neverBackward)
      .then(core::publishSettlements)
      .expect(core::settlements.get(1).published.entry.conclusion == core::FAILURE and core::neverBackward)

  // Residual A: a failure never published, a differing success makes it unresolved, the evidence
  // expires, and the build before writes the stale success over the in-progress entry at an equal
  // time. Option X guards the completed run, and no pass is published until a read whose boundary
  // covers the guard returns the failure.
  run residualAAPassWaitsForAQualifyingReadTest =
    core::init
      .then(core::advance(1))
      .then(core::advance(1))
      .then(core::changeConclusion(1))
      .then(core::recreate(core::completed(1, core::FAILURE)))
      .then(core::observe(core::completed(1, core::SUCCESS)))
      .expect(core::settlements.get(1).published.generation == 0 and core::projections.get(1).status == core::IN_PROGRESS and core::projections.get(1).guarded)
      .then(core::expire)
      .then(core::legacyWrite(1, core::completed(1, core::SUCCESS)))
      .expect(core::projections.get(1).legacy and core::projections.get(1).status == core::COMPLETED and core::projections.get(1).conclusion == core::SUCCESS)
      .then(core::publishSettlements)
      .expect(core::record.runs.get(1).guard == 3 and core::record.runs.get(1).status == core::COMPLETED and core::record.runs.get(1).conclusion == core::SUCCESS and core::record.runs.get(1).held and core::record.runs.get(1).provenance == 0 and not(core::record.runs.get(1).unresolved) and core::record.readAsked and core::projections.get(1).status == core::IN_PROGRESS and core::settlements.get(1).published.generation == 0 and core::neverBackward)
      .then(core::startRead)
      .then(core::answerReadOf(1))
      .expect(core::record.runs.get(1).conclusion == core::FAILURE and core::record.runs.get(1).guard == 0 and core::neverBackward)
      .then(core::observe(core::completed(1, core::FAILURE)))
      .then(core::publishSettlements)
      .expect(core::settlements.get(1).published.entry == { id: 1, conclusion: core::FAILURE, unresolved: false } and core::neverBackward)

  // Residual B: a shared name. App A's lower-id run fails and settles, App B's higher-id run
  // passes, the evidence expires, and the build before settles App B's pass alone and drops
  // `other_runs`. Option X guards App B's run and asks a read; a whole read restores App A's
  // failure, and the name settles failed.
  run residualBASharedNameSettlesFailedAfterAWholeReadTest =
    core::init
      .then(core::advance(1))
      .then(core::advance(1))
      .then(core::changeConclusion(1))
      .then(core::recreate(core::completed(1, core::FAILURE)))
      .then(core::publishSettlements)
      .expect(core::settlements.get(1).published.entry == { id: 1, conclusion: core::FAILURE, unresolved: false })
      .then(core::secondApp)
      .then(core::advance(2))
      .then(core::advance(2))
      .then(core::observe(core::completed(2, core::SUCCESS)))
      .expect(core::projections.get(1).id == 2 and core::projections.get(1).conclusion == core::SUCCESS and core::projections.get(1).other.id == 1 and core::projections.get(1).other.conclusion == core::FAILURE)
      .then(core::expire)
      .then(core::legacyObserve(1))
      .expect(core::legacySettlements.get(1).entry == { id: 2, conclusion: core::SUCCESS, unresolved: false } and core::projections.get(1).legacy and core::projections.get(1).other == core::NO_PROJECTED and core::neverBackward)
      .then(core::recreate(core::completed(2, core::SUCCESS)))
      .expect(core::record.runs.get(2).guard == 3 and core::record.readAsked and core::projections.get(1).status == core::IN_PROGRESS and core::neverBackward)
      .then(core::publishSettlements)
      .expect(core::settlements.get(1).published.entry.conclusion == core::FAILURE and core::neverBackward)
      .then(core::startRead)
      .then(core::answerReadOf(1))
      .expect(core::record.runs.get(1).conclusion == core::FAILURE and core::record.runs.get(2).guard == 0 and core::neverBackward)
      .then(core::observe(core::completed(2, core::SUCCESS)))
      .expect(core::projections.get(1).other.conclusion == core::FAILURE and core::seq == 4)
      .then(core::publishSettlements)
      .expect(core::settlements.get(1).published.entry == { id: 2, conclusion: core::FAILURE, unresolved: false } and core::settlements.get(1).generation > core::legacySettlements.get(1).generation and core::neverBackward)

  // The marker re-stamps a guard after the expiry, above the boundary of a read begun before it:
  // that read's answer, which holds the run, leaves the guard and the unresolved run.
  run aLowBoundaryReadLeavesTheGuardTest =
    anUnresolvedRunAfterAPublishedFailure
      .then(core::startRead)
      .then(core::expire)
      .then(core::recreate(core::completed(1, core::SUCCESS)))
      .then(core::answerReadOf(1))
      .expect(core::record.runs.get(1).guard == 3 and core::record.runs.get(1).unresolved and core::record.readAsked and core::neverBackward)
      .then(core::publishSettlements)
      .expect(core::settlements.get(1).published.entry.conclusion == core::FAILURE and core::neverBackward)

  // An answer that read GitHub not whole, whose boundary covers the guard, clears no guard and
  // asks no read again; the record is not complete.
  run anUnreadableAnswerLeavesTheGuardTest =
    anUnresolvedRunAfterAPublishedFailure
      .then(core::expire)
      .then(core::recreate(core::completed(1, core::SUCCESS)))
      .then(core::startRead)
      .then(core::answerUnreadableOf(1))
      .expect(core::record.runs.get(1).guard == 3 and core::record.runs.get(1).unresolved and not(core::record.complete) and not(core::record.readAsked) and core::neverBackward)
      .then(core::publishSettlements)
      .expect(core::settlements.get(1).published.entry.conclusion == core::FAILURE and core::neverBackward)

  // A partial answer that holds the run, with a boundary that covers the guard, clears it while
  // the record stays not complete; an explicit write then settles the read's failure.
  run aPartialAnswerHoldingTheRunClearsTheGuardTest =
    anUnresolvedRunAfterAPublishedFailure
      .then(core::expire)
      .then(core::recreate(core::completed(1, core::SUCCESS)))
      .then(core::startRead)
      .then(core::answerPartialReadOf(1))
      .expect(core::record.runs.get(1).guard == 0 and core::record.runs.get(1).covered and core::record.runs.get(1).conclusion == core::FAILURE and not(core::record.runs.get(1).unresolved) and not(core::record.complete) and core::neverBackward)
      .then(core::observe(core::completed(1, core::FAILURE)))
      .then(core::publishSettlements)
      .expect(core::settlements.get(1).published.entry == { id: 1, conclusion: core::FAILURE, unresolved: false } and core::neverBackward)

  // Within one series a bare answer settles the unresolved run and leaves the marker in the
  // record: the stale marker seeds no guard, commits nothing and asks nothing, and the explicit
  // write that bridges it settles the projection with the read's failure.
  run aStaleMarkerAfterABareAnswerIsInertTest =
    anUnresolvedRunAfterAPublishedFailure
      .then(core::startRead)
      .then(core::publishRevision)
      .then(core::answerReadOf(1))
      .expect(not(core::record.runs.get(1).unresolved) and core::record.runs.get(1).guard == 0 and core::projections.get(1).guarded and not(core::record.readAsked))
      .then(core::publishSettlements)
      .expect(core::seq == 3)
      .then(core::observe(core::completed(1, core::FAILURE)))
      .expect(core::seq == 3 and core::record.runs.get(1).guard == 0 and not(core::record.readAsked) and core::projections.get(1) == { id: 1, status: core::COMPLETED, conclusion: core::FAILURE, timeClass: core::TIME_COMPLETED, guarded: false, legacy: false, other: core::NO_PROJECTED, concluded: core::NO_CONCLUDED })
      .then(core::publishSettlements)
      .expect(core::settlements.get(1).published.entry == { id: 1, conclusion: core::FAILURE, unresolved: false } and core::settlements.get(1).published.generation > 1 and core::neverBackward)

  // A read begun before the stale success took it leaves the run unresolved while the pull
  // request's record still passes it: the publish gate writes the record again from the evidence,
  // with no evidence version, and publishes nothing.
  run thePublishGateHoldsALowBoundaryReadConflictTest =
    core::init
      .then(core::advance(1))
      .then(core::advance(1))
      .then(core::changeConclusion(1))
      .then(core::startRead)
      .then(core::recreate(core::completed(1, core::SUCCESS)))
      .expect(core::projections.get(1).status == core::COMPLETED and core::projections.get(1).conclusion == core::SUCCESS)
      .then(core::answerReadOf(1))
      .expect(core::record.runs.get(1).unresolved and core::projections.get(1).conclusion == core::SUCCESS)
      .then(core::publishSettlements)
      .expect(core::seq == 2 and core::projections.get(1).status == core::IN_PROGRESS and core::projections.get(1).guarded and core::settlements.get(1).published.generation == 0 and core::neverBackward)

  // Two pull requests: the build before writes one of them after the expiry. Its record guards
  // the run, the other's marker finds the guard as proof, and both settle failed after the read.
  run twoPullRequestsKeepTheGuardTest =
    core::init
      .then(core::advance(1))
      .then(core::advance(1))
      .then(core::changeConclusion(1))
      .then(core::listOnSecondPullRequest)
      .then(core::recreate(core::completed(1, core::FAILURE)))
      .then(core::publishSettlements)
      .expect(core::oneSHAOnTwoPullRequests)
      .then(core::observe(core::completed(1, core::SUCCESS)))
      .then(core::expire)
      .then(core::legacyWrite(1, core::completed(1, core::SUCCESS)))
      .expect(core::projections.get(1).legacy and core::projections.get(2).guarded)
      .then(core::recreate(core::completed(1, core::SUCCESS)))
      .expect(core::record.runs.get(1).guard == 3 and core::record.runs.get(1).unresolved and core::PULL_REQUESTS.forall(p => core::projections.get(p).status == core::IN_PROGRESS and core::projections.get(p).guarded) and core::neverBackward)
      .then(core::publishSettlements)
      .expect(core::PULL_REQUESTS.forall(p => core::settlements.get(p).published.entry.conclusion == core::FAILURE) and core::neverBackward)
      .then(core::startRead)
      .then(core::answerReadOf(1))
      .then(core::observe(core::completed(1, core::FAILURE)))
      .then(core::publishSettlements)
      .expect(core::PULL_REQUESTS.forall(p => core::settlements.get(p).published.entry == { id: 1, conclusion: core::FAILURE, unresolved: false }) and core::neverBackward)

  // A shared name: while App A's run is unresolved the name's entry is in progress with no
  // conclusion, the marker holding App A's run alone; a read settles App A's failure, and the
  // name settles failed at App B's run.
  run aSharedNameIsInProgressWhileEitherAppsRunIsUnresolvedTest =
    core::init
      .then(core::advance(1))
      .then(core::advance(1))
      .then(core::changeConclusion(1))
      .then(core::secondApp)
      .then(core::advance(2))
      .then(core::advance(2))
      .then(core::recreate(core::completed(1, core::SUCCESS)))
      .then(core::observe(core::completed(2, core::SUCCESS)))
      .expect(core::projections.get(1).status == core::COMPLETED and core::projections.get(1).other.id == 1)
      .then(core::publishSettlements)
      .expect(core::settlements.get(1).published.entry == { id: 2, conclusion: core::SUCCESS, unresolved: false })
      .then(core::publishRevision)
      .then(core::observe(core::completed(1, core::FAILURE)))
      .expect(core::projections.get(1).id == 2 and core::projections.get(1).status == core::IN_PROGRESS and core::projections.get(1).conclusion == core::NONE and not(core::projections.get(1).guarded) and core::projections.get(1).other.guarded and core::projections.get(1).other.status == core::IN_PROGRESS and core::neverBackward)
      .then(core::publishSettlements)
      .expect(core::settlements.get(1).published.entry.conclusion == core::SUCCESS and core::neverBackward)
      .then(core::startRead)
      .then(core::publishRevision)
      .then(core::answerReadOf(1))
      .then(core::observe(core::completed(2, core::SUCCESS)))
      .then(core::publishSettlements)
      .expect(core::settlements.get(1).published.entry == { id: 2, conclusion: core::FAILURE, unresolved: false } and core::neverBackward)

  // A shared name with live evidence: App A's run 1 settles failed beside App B's passing run 2,
  // a stale success makes run 1 unresolved so the name's entry is in progress, and the build
  // before writes run 2's completion over that entry at an equal time, dropping `other_runs`.
  // The restore path writes the guarded projection again before a claim; the per-run gate stays.
  run aSharedNameFailureCannotPassAfterABuildBeforeWriteTest =
    core::init
      .then(core::advance(1))
      .then(core::advance(1))
      .then(core::changeConclusion(1))
      .then(core::secondApp)
      .then(core::advance(2))
      .then(core::advance(2))
      .then(core::recreate(core::completed(1, core::FAILURE)))
      .then(core::observe(core::completed(2, core::SUCCESS)))
      .then(core::publishSettlements)
      .expect(core::settlements.get(1).published.entry == { id: 2, conclusion: core::FAILURE, unresolved: false } and core::neverBackward)
      .then(core::publishRevision)
      .then(core::observe(core::completed(1, core::SUCCESS)))
      .expect(core::neverBackward)
      .expect(core::record.runs.get(1).unresolved and core::projections.get(1).status == core::IN_PROGRESS and core::neverBackward)
      .then(core::legacyWrite(1, core::completed(2, core::SUCCESS)))
      .expect(core::projections.get(1).legacy and core::projections.get(1).status == core::COMPLETED and core::neverBackward)
      .then(core::publishSettlements)
      .expect(core::neverBackward)
      .expect(core::neverBackward and core::settlementGroupsSafe and core::seq == 3 and not(core::projections.get(1).legacy)
        and core::projections.get(1).status == core::IN_PROGRESS and core::settlements.get(1).published.generation == 2)

  // The same unresolved sibling is unsafe even when this build has never published the name.
  run anUnpublishedSharedNameUnresolvedRunCannotPassAfterALegacyWriteTest =
    core::init
      .then(core::advance(1))
      .then(core::advance(1))
      .then(core::changeConclusion(1))
      .then(core::secondApp)
      .then(core::advance(2))
      .then(core::advance(2))
      .then(core::recreate(core::completed(1, core::FAILURE)))
      .then(core::observe(core::completed(2, core::SUCCESS)))
      .then(core::publishRevision)
      .then(core::observe(core::completed(1, core::SUCCESS)))
      .expect(core::record.runs.get(1).unresolved and core::projections.get(1).status == core::IN_PROGRESS
        and core::settlements.get(1).published.generation == 0)
      .then(core::legacyWrite(1, core::completed(2, core::SUCCESS)))
      .expect(core::projections.get(1).legacy and core::projections.get(1).status == core::COMPLETED)
      .then(core::publishSettlements)
      .expect(core::settlementGroupsSafe)
      .expect(core::neverBackward and core::seq == 3 and not(core::projections.get(1).legacy)
        and core::projections.get(1).status == core::IN_PROGRESS and core::settlements.get(1).published.generation == 0)

  // The PR record is derived, not legacy. A bare answer adds App A's failure beside App B's
  // completed pass without writing the PR. Restore must happen before a claim or a publication.
  run aBareReadAnswerCannotHideAnotherAppsFailureInADerivedRecordTest =
    core::init
      .then(core::advance(1))
      .then(core::advance(1))
      .then(core::changeConclusion(1))
      .then(core::secondApp)
      .then(core::advance(2))
      .then(core::advance(2))
      .then(core::recreate(core::completed(2, core::SUCCESS)))
      .expect(not(core::projections.get(1).legacy) and core::projections.get(1).other == core::NO_PROJECTED
        and core::projections.get(1).conclusion == core::SUCCESS and core::settlements.get(1).generation == 1)
      .then(core::startRead)
      .then(core::answerReadOf(1))
      .expect(core::record.runs.get(1).conclusion == core::FAILURE and core::projections.get(1).other == core::NO_PROJECTED
        and not(core::projections.get(1).legacy) and core::seq == 2 and core::settlements.get(1).generation == 1)
      .then(core::publishSettlements)
      .expect(core::settlementGroupsSafe)
      .expect(core::neverBackward and core::settlementGroupsSafe and core::seq == 2
        and core::projections.get(1).other.conclusion == core::FAILURE and core::settlements.get(1).generation == 2
        and core::settlements.get(1).published.generation == 0)
      .then(core::publishSettlements)
      .expect(core::neverBackward and core::settlementGroupsSafe and core::settlements.get(1).published.generation == 2
        and core::settlements.get(1).published.entry == { id: 2, conclusion: core::FAILURE, unresolved: false })

  // A legacy write drops another App's resolved failure. Rank alone cannot see this missing group:
  // the emission-time property must judge the whole name against the live evidence.
  run aResolvedSharedNameFailureCannotPassAfterALegacyWriteTest =
    core::init
      .then(core::advance(1))
      .then(core::advance(1))
      .then(core::changeConclusion(1))
      .then(core::secondApp)
      .then(core::advance(2))
      .then(core::recreate(core::completed(1, core::FAILURE)))
      .then(core::observe({ id: 2, status: core::IN_PROGRESS, conclusion: core::NONE }))
      .then(core::advance(2))
      .then(core::startRead)
      .then(core::publishRevision)
      .then(core::answerReadOf(1))
      .then(core::legacyWrite(1, core::completed(2, core::SUCCESS)))
      .expect(core::projections.get(1).legacy and core::projections.get(1).other == core::NO_PROJECTED
        and core::record.runs.get(1).conclusion == core::FAILURE and not(core::record.runs.get(1).unresolved))
      .then(core::publishSettlements)
      .expect(core::seq == 3 and core::projections.get(1).other.conclusion == core::FAILURE
        and core::settlements.get(1).published.generation == 0 and core::settlementGroupsSafe)
      .then(core::publishSettlements)
      .expect(core::neverBackward and core::settlementGroupsSafe
        and core::settlements.get(1).published.entry == { id: 2, conclusion: core::FAILURE, unresolved: false })

  // A bare answer learns the same App's newer failing rerun without refreshing its older pass.
  run aBareReadAnswerCannotHideASameAppRerunFailureTest =
    core::init
      .then(core::advance(1))
      .then(core::advance(1))
      .then(core::recreate(core::completed(1, core::SUCCESS)))
      .then(core::rerun)
      .then(core::advance(2))
      .then(core::advance(2))
      .then(core::changeConclusion(2))
      .then(core::startRead)
      .then(core::answerReadOf(1))
      .expect(not(core::github.shared) and core::record.named == 2 and core::record.runs.get(2).conclusion == core::FAILURE
        and core::projections.get(1).id == 1 and core::projections.get(1).conclusion == core::SUCCESS and core::seq == 2)
      .then(core::publishSettlements)
      .expect(core::settlementGroupsSafe)
      .expect(core::neverBackward and core::projections.get(1).id == 2 and core::projections.get(1).conclusion == core::FAILURE
        and core::settlements.get(1).generation == 2 and core::settlements.get(1).published.generation == 0 and core::seq == 2)
      .then(core::publishSettlements)
      .expect(core::settlementGroupsSafe and core::neverBackward and core::settlements.get(1).published.generation == 2
        and core::settlements.get(1).published.entry == { id: 2, conclusion: core::FAILURE, unresolved: false })

  // Only the same App's newest run decides its current group; its older failure cannot block it.
  run aSameAppRerunCanPassAfterItsOlderFailureTest =
    core::init
      .then(core::advance(1))
      .then(core::advance(1))
      .then(core::changeConclusion(1))
      .then(core::recreate(core::completed(1, core::FAILURE)))
      .then(core::publishSettlements)
      .then(core::rerun)
      .then(core::advance(2))
      .then(core::advance(2))
      .then(core::observe(core::completed(2, core::SUCCESS)))
      .then(core::publishSettlements)
      .expect(not(core::github.shared) and core::record.runs.get(1).conclusion == core::FAILURE
        and core::projections.get(1).other == core::NO_PROJECTED and core::settlements.get(1).published.generation == 2
        and core::settlements.get(1).published.entry == { id: 2, conclusion: core::SUCCESS, unresolved: false }
        and core::settlementGroupsSafe and core::neverBackward and core::sourceNeverAhead)

  // Group safety is latched at emission, not rejudged when later evidence makes the run unresolved.
  run aValidPublishedPassRemainsValidAfterLaterEvidenceTest =
    core::init
      .then(core::advance(1))
      .then(core::advance(1))
      .then(core::recreate(core::completed(1, core::SUCCESS)))
      .then(core::publishSettlements)
      .expect(core::settlements.get(1).published.entry == { id: 1, conclusion: core::SUCCESS, unresolved: false }
        and core::settlementGroupsSafe)
      .then(core::changeConclusion(1))
      .then(core::observe(core::completed(1, core::FAILURE)))
      .expect(core::evidenceBlocksPass(core::record, core::github.shared) and core::projections.get(1).status == core::IN_PROGRESS
        and core::settlements.get(1).published.generation == 1 and core::settlementGroupsSafe and core::neverBackward)
      .then(core::publishSettlements)
      .expect(core::settlements.get(1).published.generation == 1
        and core::settlements.get(1).published.entry == { id: 1, conclusion: core::SUCCESS, unresolved: false }
        and core::settlementGroupsSafe and core::neverBackward)

  // A live queued source is displayed in progress while guarded. Re-importing that mask must not
  // fabricate progress that would make the covering queued read look older.
  run aMaskedQueuedProjectionNeverAdvancesKnownSourceProgressTest =
    core::init
      .then(core::legacyWrite(1, core::QUEUED_1))
      .then(core::startRead)
      .then(core::recreate(core::QUEUED_1))
      .expect(core::record.runs.get(1).status == core::QUEUED and core::record.runs.get(1).guard == 1
        and core::projections.get(1).status == core::IN_PROGRESS and core::projections.get(1).guarded)
      .then(core::answerReadOf(1))
      .expect(core::sourceNeverAhead)
      .expect(core::seq == 2 and core::record.runs.get(1).status == core::QUEUED and core::record.runs.get(1).guard == 1
        and core::record.runs.get(1).provenance == 0 and not(core::record.runs.get(1).held) and core::record.readAsked and core::neverBackward)
      .then(core::observe(core::QUEUED_1))
      .expect(core::seq == 2 and core::record.runs.get(1).status == core::QUEUED and core::record.runs.get(1).provenance == 0
        and core::projections.get(1).guarded and core::record.readAsked and core::neverBackward)
      .then(core::startRead)
      .then(core::publishRevision)
      .then(core::answerReadOf(2))
      .expect(core::seq == 3 and core::record.runs.get(1).status == core::QUEUED and core::record.runs.get(1).guard == 0
        and core::record.complete and not(core::record.readAsked) and core::neverBackward and core::settlementGroupsSafe and core::sourceNeverAhead)

  // An actual legacy in-progress entry has no marker, but is still only a display. Against a
  // known run it changes no source state, provenance, hold or version; only source input advances it.
  run aLegacyProgressEntryIsNotMistakenForAMaskTest =
    core::init
      .then(core::recreate(core::QUEUED_1))
      .then(core::advance(1))
      .then(core::legacyWrite(1, { id: 1, status: core::IN_PROGRESS, conclusion: core::NONE }))
      .then(core::observe(core::QUEUED_1))
      .expect(core::seq == 1 and core::record.runs.get(1).status == core::QUEUED
        and core::record.runs.get(1).provenance == 0 and not(core::record.runs.get(1).held) and not(core::projections.get(1).guarded)
        and core::text(core::record).runs.get(1).status == core::QUEUED and core::record.readAsked and core::neverBackward)
      .then(core::publishRevision)
      .then(core::observe({ id: 1, status: core::IN_PROGRESS, conclusion: core::NONE }))
      .expect(core::seq == 2 and core::record.runs.get(1).status == core::IN_PROGRESS
        and core::record.runs.get(1).provenance == 0 and not(core::record.runs.get(1).held) and core::neverBackward)
      .then(core::observe({ id: 1, status: core::IN_PROGRESS, conclusion: core::NONE }))
      .expect(core::seq == 2 and core::neverBackward and core::settlementGroupsSafe)

  // Only a masked PR entry survives expiry. It imports no genuine source status and no invented
  // in-progress state: a held queued lower bound is omitted from revisions until the read returns.
  run aMaskedProjectionAfterExpiryAcceptsAQueuedReadTest =
    core::init
      .then(core::legacyWrite(1, core::QUEUED_1))
      .then(core::recreate(core::QUEUED_1))
      .then(core::startRead)
      .then(core::expire)
      .then(core::answerUnreadableOf(1))
      .expect(core::seq == 2 and core::record.runs.get(1).status == core::QUEUED
        and core::record.runs.get(1).provenance == 2 and core::record.runs.get(1).held
        and core::text(core::record).runs.get(1).status == core::ABSENT and core::text(core::record).named == 0
        and core::record.runs.get(1).guard == 2 and core::projections.get(1).status == core::IN_PROGRESS
        and core::record.readAsked and not(core::record.complete) and core::neverBackward)
      .then(core::startRead)
      .then(core::answerReadOf(2))
      .expect(core::seq == 3 and core::record.runs.get(1).status == core::QUEUED and core::record.runs.get(1).provenance == 0 and not(core::record.runs.get(1).held)
        and core::record.runs.get(1).guard == 0 and core::record.complete and not(core::record.readAsked)
        and core::neverBackward and core::settlementGroupsSafe and core::sourceNeverAhead)

  // The highest-id primary entry is masked only by another App's marker. It too imports an
  // unknown queued lower bound, never the raw in-progress placeholder or genuine progress.
  run aSharedNameMaskImportsNoSourceProgressTest =
    core::init
      .then(core::advance(1))
      .then(core::advance(1))
      .then(core::changeConclusion(1))
      .then(core::secondApp)
      .then(core::advance(2))
      .then(core::advance(2))
      .then(core::recreate(core::completed(1, core::FAILURE)))
      .then(core::observe(core::completed(2, core::SUCCESS)))
      .then(core::publishRevision)
      .then(core::observe(core::completed(1, core::SUCCESS)))
      .then(core::startRead)
      .expect(not(core::projections.get(1).guarded) and core::projections.get(1).other.guarded)
      .then(core::expire)
      .then(core::answerUnreadableOf(1))
      .expect(core::seq == 4 and core::record.named == 2 and core::text(core::record).named == 0
        and core::IDS.forall(id => core::record.runs.get(id).status == core::QUEUED
          and core::record.runs.get(id).provenance == 4 and core::record.runs.get(id).held)
        and core::record.runs.get(1).guard == 4 and core::record.runs.get(2).guard == 0
        and core::neverBackward and core::settlementGroupsSafe)

  // A sparse legacy completion retains a published full in-progress row. Equal webhooks and
  // duplicates commit nothing; an equal read begun below the sparse boundary supplies the full row.
  run aCarriedRevisionRunStaysVisibleUnderASparseLegacyUpdateTest =
    core::init
      .then(core::advance(1))
      .then(core::recreate({ id: 1, status: core::IN_PROGRESS, conclusion: core::NONE }))
      .then(core::publishRevision)
      .expect(core::seq == 1 and core::sender.published.seq == 1 and core::sender.owed.length() == 0
        and core::record.runs.get(1).status == core::IN_PROGRESS and core::record.runs.get(1).conclusion == core::NONE
        and not(core::record.runs.get(1).held) and core::record.runs.get(1).provenance == 0
        and core::record.runs.get(1).full == { status: core::IN_PROGRESS, conclusion: core::NONE, unresolved: false }
        and core::sender.published.text == core::text(core::record) and core::record.readAsked and not(core::record.complete) and core::neverBackward)
      .then(core::advance(1))
      .then(core::startRead)
      .then(core::legacyWrite(1, core::completed(1, core::SUCCESS)))
      .then(core::observe(core::QUEUED_1))
      .expect(core::seq == 2 and core::record.runs.get(1).seq == 2 and core::record.runs.get(1).read == 0
        and core::record.runs.get(1).status == core::COMPLETED and core::record.runs.get(1).conclusion == core::SUCCESS
        and not(core::record.runs.get(1).unresolved) and core::record.runs.get(1).guard == 0
        and core::record.runs.get(1).held and core::record.runs.get(1).provenance == 0
        and core::record.runs.get(1).full == { status: core::IN_PROGRESS, conclusion: core::NONE, unresolved: false }
        and core::text(core::record) == core::sender.published.text
        and core::sender.owed.length() == 1 and core::sender.owed[0].seq == 2 and core::sender.owed[0].text == core::text(core::record)
        and core::reads.pending == Set({ time: 1, boundary: 1, answer: core::github.runs })
        and core::record.readAsked and not(core::record.complete) and core::sourceNeverAhead and core::neverBackward)
      .then(core::publishRevision)
      .expect(core::seq == 2 and core::sender.published.seq == 2 and core::sender.owed.length() == 0
        and core::record.runs.get(1).status == core::COMPLETED and core::record.runs.get(1).conclusion == core::SUCCESS
        and core::record.runs.get(1).held and core::record.runs.get(1).provenance == 0
        and core::record.runs.get(1).full == { status: core::IN_PROGRESS, conclusion: core::NONE, unresolved: false }
        and core::sender.published.text == core::text(core::record) and core::record.readAsked and not(core::record.complete) and core::neverBackward)
      .then(core::observe(core::completed(1, core::SUCCESS)))
      .expect(core::seq == 2 and core::record.runs.get(1).seq == 2 and core::record.runs.get(1).read == 0
        and core::record.runs.get(1).status == core::COMPLETED and core::record.runs.get(1).conclusion == core::SUCCESS
        and not(core::record.runs.get(1).unresolved) and core::record.runs.get(1).guard == 0
        and core::record.runs.get(1).held and core::record.runs.get(1).provenance == 0
        and core::record.runs.get(1).full == { status: core::IN_PROGRESS, conclusion: core::NONE, unresolved: false }
        and core::sender.owed.length() == 0 and core::sender.published.seq == 2 and core::sender.published.text == core::text(core::record)
        and core::reads.pending == Set({ time: 1, boundary: 1, answer: core::github.runs })
        and core::record.readAsked and not(core::record.complete) and core::neverBackward)
      .then(core::observe(core::completed(1, core::SUCCESS)))
      .expect(core::seq == 2 and core::record.runs.get(1).seq == 2 and core::record.runs.get(1).read == 0
        and core::record.runs.get(1).status == core::COMPLETED and core::record.runs.get(1).conclusion == core::SUCCESS
        and not(core::record.runs.get(1).unresolved) and core::record.runs.get(1).guard == 0
        and core::record.runs.get(1).held and core::record.runs.get(1).provenance == 0
        and core::record.runs.get(1).full == { status: core::IN_PROGRESS, conclusion: core::NONE, unresolved: false }
        and core::sender.owed.length() == 0 and core::sender.published.seq == 2 and core::sender.published.text == core::text(core::record)
        and core::reads.pending == Set({ time: 1, boundary: 1, answer: core::github.runs })
        and core::compareRun(core::record.runs.get(1), { status: core::COMPLETED, conclusion: core::SUCCESS, read: 1, boundary: 1 }) == core::EQUAL
        and core::record.readAsked and not(core::record.complete) and core::neverBackward and core::settlementGroupsSafe)
      .then(core::answerReadOf(1))
      .expect(core::seq == 3 and core::record.runs.get(1).seq == 2 and core::record.runs.get(1).read == 1
        and core::record.runs.get(1).status == core::COMPLETED and core::record.runs.get(1).conclusion == core::SUCCESS
        and not(core::record.runs.get(1).unresolved) and core::record.runs.get(1).guard == 0
        and not(core::record.runs.get(1).held) and core::record.runs.get(1).provenance == 0
        and core::record.runs.get(1).full == { status: core::COMPLETED, conclusion: core::SUCCESS, unresolved: false }
        and core::text(core::record).runs.get(1) == core::record.runs.get(1).full and core::text(core::record).named == 1
        and core::sender.owed.length() == 1 and core::sender.owed[0].seq == 3 and core::sender.owed[0].text == core::text(core::record)
        and core::sender.published.seq == 2
        and core::sender.published.text.runs.get(1) == { status: core::IN_PROGRESS, conclusion: core::NONE, unresolved: false }
        and core::reads.pending == Set() and core::record.complete and not(core::record.readAsked)
        and core::sourceNeverAhead and core::neverBackward and core::settlementGroupsSafe)

  // Genuine sparse completed-with-conclusion facts advance source order even while full fields
  // are held. The prior full queued row remains visible to revisions.
  run aLegacyCompletedEntryStillAdvancesAKnownRunTest =
    core::init
      .then(core::recreate(core::QUEUED_1))
      .then(core::advance(1))
      .then(core::advance(1))
      .then(core::legacyWrite(1, core::completed(1, core::SUCCESS)))
      .then(core::observe(core::QUEUED_1))
      .expect(core::seq == 2 and core::record.runs.get(1).status == core::COMPLETED
        and core::record.runs.get(1).conclusion == core::SUCCESS and core::record.runs.get(1).provenance == 0
        and core::record.runs.get(1).held and core::reached.status.get(1) == core::COMPLETED
        and core::text(core::record).runs.get(1).status == core::QUEUED and core::sourceNeverAhead and core::neverBackward)
      .then(core::publishSettlements)
      .expect(core::seq == 2 and core::settlements.get(1).published.entry == { id: 1, conclusion: core::SUCCESS, unresolved: false }
        and core::sourceNeverAhead and core::settlementGroupsSafe and core::neverBackward)

  // Dropping ext carries no source progress. A genuine sparse queued source stays held with no
  // prior full row; after expiry the carried display is unconfirmed until the qualifying read.
  run aCarryOfAMaskedEntryIsNotGenuineProgressTest =
    core::init
      .then(core::legacyWrite(1, core::QUEUED_1))
      .expect(core::seq == 0 and not(core::record.present) and core::record.runs.get(1) == core::NOT_HELD
        and core::text(core::record).named == 0 and core::text(core::record).runs.get(1) == core::NO_RUN_TEXT
        and core::sender.owed.length() == 0 and not(core::record.readAsked) and core::settlements.get(1).generation == 1)
      .then(core::recreate(core::QUEUED_1))
      .expect(core::seq == 1 and core::projections.get(1).status == core::IN_PROGRESS and core::settlements.get(1).generation == 2
        and core::record.runs.get(1).status == core::QUEUED and core::record.runs.get(1).conclusion == core::NONE
        and core::record.runs.get(1).held and core::record.runs.get(1).provenance == 0 and core::record.runs.get(1).guard == 1
        and core::record.runs.get(1).full == core::NO_RUN_TEXT and core::text(core::record).named == 0
        and core::sender.owed.length() == 1 and core::sender.owed[0].seq == 1 and core::sender.owed[0].text == core::text(core::record)
        and core::record.readAsked and not(core::record.complete) and core::sourceNeverAhead and core::neverBackward)
      .then(core::legacyCarryMasked(1))
      .expect(core::seq == 1 and core::projections.get(1).legacy and core::projections.get(1).status == core::IN_PROGRESS
        and core::settlements.get(1).generation == 2 and core::record.runs.get(1).status == core::QUEUED
        and core::record.runs.get(1).conclusion == core::NONE and core::record.runs.get(1).provenance == 0
        and core::record.runs.get(1).held and core::record.runs.get(1).guard == 1
        and core::record.runs.get(1).full == core::NO_RUN_TEXT and core::text(core::record).named == 0
        and core::sender.owed.length() == 1 and core::sender.owed[0].seq == 1 and core::sender.owed[0].text == core::text(core::record)
        and core::record.readAsked and not(core::record.complete) and core::sourceNeverAhead and core::neverBackward)
      .then(core::observe(core::QUEUED_1))
      .expect(core::seq == 1 and core::settlements.get(1).generation == 2
        and core::record.runs.get(1).status == core::QUEUED and core::record.runs.get(1).conclusion == core::NONE
        and core::record.runs.get(1).provenance == 0 and core::record.runs.get(1).held and core::record.runs.get(1).guard == 1
        and core::record.runs.get(1).full == core::NO_RUN_TEXT and core::text(core::record).named == 0
        and core::sender.owed.length() == 1 and core::sender.owed[0].seq == 1 and core::sender.owed[0].text == core::text(core::record)
        and core::record.readAsked and not(core::record.complete) and core::sourceNeverAhead and core::neverBackward)
      .then(core::advance(1))
      .then(core::advance(1))
      .then(core::legacyWrite(1, core::completed(1, core::SUCCESS)))
      .then(core::observe(core::completed(1, core::SUCCESS)))
      .expect(core::seq == 2 and core::record.runs.get(1).seq == 2 and core::record.runs.get(1).read == 0
        and core::record.runs.get(1).status == core::COMPLETED and core::record.runs.get(1).conclusion == core::NONE
        and core::record.runs.get(1).provenance == 0 and not(core::record.runs.get(1).held)
        and core::record.runs.get(1).guard == 1 and core::record.runs.get(1).unresolved
        and core::record.runs.get(1).full == { status: core::COMPLETED, conclusion: core::NONE, unresolved: true } and core::text(core::record).named == 1
        and core::sender.owed.length() == 2 and core::sender.owed[1].seq == 2 and core::sender.owed[1].text == core::text(core::record)
        and core::projections.get(1).status == core::IN_PROGRESS and core::projections.get(1).guarded
        and core::record.readAsked and not(core::record.complete) and core::sourceNeverAhead and core::neverBackward and core::settlementGroupsSafe)
      .then(core::legacyCarryMasked(1))
      .then(core::expire)
      .then(core::startRead)
      .then(core::answerUnreadableOf(1))
      .expect(core::seq == 3 and core::record.runs.get(1).status == core::QUEUED and core::record.runs.get(1).conclusion == core::NONE
        and core::record.runs.get(1).provenance == 3 and core::record.runs.get(1).held and core::record.runs.get(1).guard == 3
        and core::record.runs.get(1).full == core::NO_RUN_TEXT and core::text(core::record).named == 0
        and core::sender.owed.length() == 1 and core::sender.owed[0].seq == 3 and core::sender.owed[0].text == core::text(core::record)
        and core::record.readAsked and not(core::record.complete) and core::sourceNeverAhead and core::neverBackward)
      .then(core::startRead)
      .then(core::answerReadOf(2))
      .expect(core::seq == 4 and core::record.runs.get(1).status == core::COMPLETED and core::record.runs.get(1).conclusion == core::SUCCESS
        and core::record.runs.get(1).provenance == 0 and not(core::record.runs.get(1).held) and core::record.runs.get(1).guard == 0
        and not(core::record.runs.get(1).unresolved) and core::record.runs.get(1).read == 2
        and core::record.runs.get(1).full == { status: core::COMPLETED, conclusion: core::SUCCESS, unresolved: false }
        and core::text(core::record).runs.get(1) == core::record.runs.get(1).full and core::text(core::record).named == 1
        and core::sender.owed.length() == 2 and core::sender.owed[1].seq == 4 and core::sender.owed[1].text == core::text(core::record)
        and core::record.complete and not(core::record.readAsked) and core::sourceNeverAhead and core::neverBackward)
      .then(core::observe(core::completed(1, core::SUCCESS)))
      .expect(core::seq == 4 and core::record.runs.get(1).status == core::COMPLETED and core::record.runs.get(1).conclusion == core::SUCCESS
        and core::record.runs.get(1).provenance == 0 and not(core::record.runs.get(1).held) and core::record.runs.get(1).guard == 0
        and core::record.runs.get(1).full == { status: core::COMPLETED, conclusion: core::SUCCESS, unresolved: false }
        and core::text(core::record).runs.get(1) == core::record.runs.get(1).full and core::text(core::record).named == 1
        and core::sender.owed.length() == 2 and core::sender.owed[1].seq == 4 and core::sender.owed[1].text == core::text(core::record)
        and core::record.complete and not(core::record.readAsked) and core::sourceNeverAhead and core::settlementGroupsSafe and core::neverBackward)
      .then(core::observe(core::completed(1, core::SUCCESS)))
      .expect(core::seq == 4 and core::record.runs.get(1).status == core::COMPLETED and core::record.runs.get(1).conclusion == core::SUCCESS
        and core::record.runs.get(1).provenance == 0 and not(core::record.runs.get(1).held) and core::record.runs.get(1).guard == 0
        and core::record.runs.get(1).full == { status: core::COMPLETED, conclusion: core::SUCCESS, unresolved: false }
        and core::text(core::record).runs.get(1) == core::record.runs.get(1).full and core::text(core::record).named == 1
        and core::sender.owed.length() == 2 and core::sender.owed[1].seq == 4 and core::sender.owed[1].text == core::text(core::record)
        and core::record.complete and not(core::record.readAsked) and core::sourceNeverAhead and core::settlementGroupsSafe and core::neverBackward)

  // An actual unconfirmed display lower bound is omitted from revisions. Its first equal source
  // observation commits one version; duplicate observations commit none and leave the guard/read owed.
  run aProvenanceConfirmationCommitsOneVersionAndDuplicatesCommitNoneTest =
    core::init
      .then(core::advance(1))
      .then(core::legacyWrite(1, { id: 1, status: core::IN_PROGRESS, conclusion: core::NONE }))
      .then(core::startRead)
      .then(core::answerUnreadableOf(1))
      .expect(core::seq == 1 and core::record.runs.get(1).status == core::QUEUED and core::record.runs.get(1).conclusion == core::NONE
        and core::record.runs.get(1).held and core::record.runs.get(1).provenance == 1 and core::record.runs.get(1).guard == 1
        and core::sourceStatus(core::record.runs.get(1)) == core::ABSENT and core::record.runs.get(1).full == core::NO_RUN_TEXT
        and core::text(core::record).named == 0 and core::text(core::record).runs.get(1) == core::NO_RUN_TEXT
        and core::sender.owed.length() == 1 and core::sender.owed[0].seq == 1 and core::sender.owed[0].text == core::text(core::record)
        and core::record.readAsked and not(core::record.complete) and core::sourceNeverAhead and core::neverBackward)
      .then(core::observe(core::QUEUED_1))
      .expect(core::seq == 2 and core::record.runs.get(1).status == core::QUEUED and core::record.runs.get(1).conclusion == core::NONE
        and not(core::record.runs.get(1).held) and core::record.runs.get(1).provenance == 0 and core::record.runs.get(1).guard == 1
        and core::record.runs.get(1).full == { status: core::QUEUED, conclusion: core::NONE, unresolved: false }
        and core::text(core::record).named == 1 and core::text(core::record).runs.get(1) == core::record.runs.get(1).full
        and core::sender.owed.length() == 2 and core::sender.owed[1].seq == 2 and core::sender.owed[1].text == core::text(core::record)
        and core::record.readAsked and not(core::record.complete) and core::sourceNeverAhead and core::neverBackward and core::settlementGroupsSafe)
      .then(core::observe(core::QUEUED_1))
      .expect(core::seq == 2 and core::record.runs.get(1).status == core::QUEUED and core::record.runs.get(1).conclusion == core::NONE
        and not(core::record.runs.get(1).held) and core::record.runs.get(1).provenance == 0 and core::record.runs.get(1).guard == 1
        and core::record.runs.get(1).full == { status: core::QUEUED, conclusion: core::NONE, unresolved: false }
        and core::text(core::record).named == 1 and core::text(core::record).runs.get(1) == core::record.runs.get(1).full
        and core::sender.owed.length() == 2 and core::sender.owed[1].seq == 2 and core::sender.owed[1].text == core::text(core::record)
        and core::record.readAsked and not(core::record.complete) and core::sourceNeverAhead and core::neverBackward and core::settlementGroupsSafe)
      .then(core::observe(core::QUEUED_1))
      .expect(core::seq == 2 and core::record.runs.get(1).status == core::QUEUED and core::record.runs.get(1).conclusion == core::NONE
        and not(core::record.runs.get(1).held) and core::record.runs.get(1).provenance == 0 and core::record.runs.get(1).guard == 1
        and core::record.runs.get(1).full == { status: core::QUEUED, conclusion: core::NONE, unresolved: false }
        and core::text(core::record).named == 1 and core::text(core::record).runs.get(1) == core::record.runs.get(1).full
        and core::sender.owed.length() == 2 and core::sender.owed[1].seq == 2 and core::sender.owed[1].text == core::text(core::record)
        and core::record.readAsked and not(core::record.complete) and core::sourceNeverAhead and core::neverBackward and core::settlementGroupsSafe)

  // Active evidence restores at g+1 and crashes after publication. Frozen main then reclaims and
  // settles in two passes; Option X guards at that L+1 and completes at L+2, with stable repeats.
  run optionXGenerationsMatchBothEvidenceBranchesTest =
    core::init
      .then(core::advance(1))
      .then(core::advance(1))
      .then(core::changeConclusion(1))
      .then(core::secondApp)
      .then(core::advance(2))
      .then(core::advance(2))
      .then(core::recreate(core::completed(1, core::FAILURE)))
      .then(core::observe(core::completed(2, core::SUCCESS)))
      .then(core::legacyObserve(1))
      .expect(core::legacySettlements.get(1).generation == 2 and core::settlements.get(1).generation == 2)
      .then(core::observe(core::completed(2, core::SUCCESS)))
      .expect(core::seq == 2 and core::settlements.get(1).generation == 3 and core::projections.get(1).other.conclusion == core::FAILURE)
      .then(core::observe(core::completed(2, core::SUCCESS)))
      .expect(core::seq == 2 and core::settlements.get(1).generation == 3)
      .then(core::crashBeforeSettlementMark)
      .expect(core::settlements.get(1).published.generation == core::legacySettlements.get(1).generation + 1
        and core::settlements.get(1).published.generation == 3 and core::legacySettlements.get(1).generation == 2
        and core::settlements.get(1).claim == { present: true, gen: 3 }
        and core::settlements.get(1).published.entry.conclusion == core::FAILURE and core::neverBackward and core::settlementGroupsSafe)
      .then(core::expire)
      .then(core::legacyObserve(1))
      .expect(core::settlements.get(1).generation == 4 and not(core::settlements.get(1).claim.present)
        and core::legacySettlements.get(1).generation == 2 and core::settlements.get(1).published.generation == 3
        and core::projections.get(1).legacy and core::projections.get(1).other == core::NO_PROJECTED
        and not(core::record.present))
      .then(core::legacyObserve(1))
      .expect(core::settlements.get(1).generation == 4 and core::legacySettlements.get(1).generation == 4
        and core::legacySettled(core::settlements.get(1), core::legacySettlements.get(1))
        and core::projections.get(1).legacy and core::projections.get(1).other == core::NO_PROJECTED
        and not(core::record.present))
      .then(core::recreate(core::completed(2, core::SUCCESS)))
      .expect(core::seq == 3 and core::settlements.get(1).generation == 5
        and core::settlements.get(1).generation == core::legacySettlements.get(1).generation + 1
        and core::record.runs.get(2).guard == 3 and core::projections.get(1).status == core::IN_PROGRESS)
      .then(core::observe(core::completed(2, core::SUCCESS)))
      .expect(core::seq == 3 and core::settlements.get(1).generation == 5)
      .then(core::startRead)
      .then(core::answerReadOf(1))
      .expect(core::seq == 4 and core::settlements.get(1).generation == 5 and core::record.runs.get(2).guard == 0)
      .then(core::observe(core::completed(2, core::SUCCESS)))
      .expect(core::seq == 4 and core::settlements.get(1).generation == 6)
      .then(core::observe(core::completed(2, core::SUCCESS)))
      .expect(core::seq == 4 and core::settlements.get(1).generation == 6)
      .then(core::publishSettlements)
      .expect(core::settlements.get(1).published.generation == core::legacySettlements.get(1).generation + 2
        and core::settlements.get(1).published.generation == 6
        and core::settlements.get(1).published.entry.conclusion == core::FAILURE and core::neverBackward and core::settlementGroupsSafe)

  // Test-only views of the raw traversal; neither diagnostic participates in crash enablement.
  val rawSummaryBefore = {
    evidence: core::record, sequence: core::seq, reached: core::reached, sender: core::sender,
    projections: core::projections, settlements: core::settlements, valid: true,
  }
  val rawCrashResult = core::summarizePull(
    core::summarizePull({ pass: rawSummaryBefore, emissions: List() },
      1, false, core::github.shared, core::legacySettlements),
    2, false, core::github.shared, core::legacySettlements)

  // A resend can emit identical publications without changing any raw protocol field.
  // Comparing the diagnostic wrapper instead would incorrectly enable another crash.
  run identicalUnmarkedResendsDoNotEnableACrashTest =
    core::init
      .expect(rawCrashResult.pass == rawSummaryBefore and rawCrashResult.emissions == List()
        and core::mbtStep == { ...core::MBT_IDLE, leaf: "init" })
      .then(core::advance(1))
      .then(core::advance(1))
      .then(core::listOnSecondPullRequest)
      .then(core::recreate(core::completed(1, core::SUCCESS)))
      .expect(rawCrashResult.pass != rawSummaryBefore and rawCrashResult.pass.valid)
      .then(core::crashBeforeSettlementMark)
      .expect(core::PULL_REQUESTS.forall(p => core::settlements.get(p).claim.present
          and core::settlements.get(p).published ==
            { generation: 1, entry: { id: 1, conclusion: core::SUCCESS, unresolved: false } })
        and core::settlementEmissions == List(
          { pull: 1, published: { generation: 1, entry: { id: 1, conclusion: core::SUCCESS, unresolved: false } } },
          { pull: 2, published: { generation: 1, entry: { id: 1, conclusion: core::SUCCESS, unresolved: false } } })
        and rawCrashResult.pass == rawSummaryBefore
        and rawCrashResult.emissions == core::settlementEmissions
        and rawCrashResult != { pass: rawSummaryBefore, emissions: List() })
      .then(core::publishSettlements)
      .expect(core::PULL_REQUESTS.forall(p => not(core::settlements.get(p).claim.present)
          and core::settlements.get(p).published ==
            { generation: 1, entry: { id: 1, conclusion: core::SUCCESS, unresolved: false } })
        and core::settlementEmissions == List(
          { pull: 1, published: { generation: 1, entry: { id: 1, conclusion: core::SUCCESS, unresolved: false } } },
          { pull: 2, published: { generation: 1, entry: { id: 1, conclusion: core::SUCCESS, unresolved: false } } })
        and rawCrashResult.pass == rawSummaryBefore and rawCrashResult.emissions == List())
      .then(core::observe(core::completed(1, core::SUCCESS)))
      .expect(core::settlementEmissions == List()
        and core::mbtStep == { ...core::MBT_IDLE, leaf: "observe", observation: core::completed(1, core::SUCCESS) }
        and rawCrashResult.pass == rawSummaryBefore and core::neverBackward)

  // Restoration alone changes the raw pass and therefore still enables summary(false).
  // It emits nothing, even when re-arming advances the concrete generation.
  run aRestorationOnlyCrashPassEmitsNothingTest =
    core::init
      .then(core::advance(1))
      .then(core::advance(1))
      .then(core::recreate(core::completed(1, core::SUCCESS)))
      .then(core::rerun)
      .then(core::advance(2))
      .then(core::advance(2))
      .then(core::changeConclusion(2))
      .then(core::startRead)
      .then(core::answerReadOf(1))
      .expect(core::projections.get(1).id == 1 and core::settlements.get(1).generation == 1
        and rawCrashResult.pass.valid and rawCrashResult.pass != rawSummaryBefore
        and rawCrashResult.emissions == List())
      .then(core::crashBeforeSettlementMark)
      .expect(core::events.crashes == 1 and core::seq == 2 and core::projections.get(1).id == 2
        and core::settlements.get(1).generation == 2 and core::settlements.get(1).published.generation == 0
        and core::settlementEmissions == List()
        and core::mbtStep == { ...core::MBT_IDLE, leaf: "crashBeforeSettlementMark" })
      .then(core::publishSettlements)
      .expect(core::settlementEmissions == List(
          { pull: 1, published: { generation: 2, entry: { id: 2, conclusion: core::FAILURE, unresolved: false } } })
        and core::settlements.get(1).published.generation == 2 and core::neverBackward)

  // Equal legacy entries still need one deferred schema/ext restoration under active evidence. The
  // series' first commit writes PR 1's record, so the build before's later write of it is no late
  // record for Option X.
  run anEqualLegacyRestoreDefersWithoutRearmingTest =
    core::init
      .then(core::recreate(core::QUEUED_1))
      .then(core::advance(1))
      .then(core::advance(1))
      .then(core::startRead)
      .then(core::answerReadOf(1))
      .then(core::legacyWrite(1, core::completed(1, core::SUCCESS)))
      .expect(core::settlements.get(1).generation == 2)
      .then(core::publishSettlements)
      .expect(core::seq == 2 and not(core::projections.get(1).legacy)
        and core::settlements.get(1).generation == 2 and not(core::settlements.get(1).claim.present)
        and core::settlements.get(1).published == core::NO_PUBLISHED and core::settlementEmissions == List())
      .then(core::publishSettlements)
      .expect(core::settlements.get(1).published.generation == 2 and core::neverBackward)

  // A renewed claim rechecks authorization after an expiry bridge; a preserved H/C still emits.
  run aRenewedClaimPublishesAfterAHashPreservingBridgeTest =
    core::init
      .then(core::advance(1))
      .then(core::advance(1))
      .then(core::recreate(core::completed(1, core::SUCCESS)))
      .then(core::crashBeforeSettlementMark)
      .then(core::expire)
      .then(core::publishSettlements)
      .expect(core::record.present and core::record.series == 2 and core::seq == 2
        and core::settlements.get(1).generation == 1 and not(core::settlements.get(1).claim.present)
        and core::settlementEmissions == List(
          { pull: 1, published: { generation: 1, entry: { id: 1, conclusion: core::SUCCESS, unresolved: false } } })
        and core::neverBackward)

  // Refusal keeps the old claim. The next pass reclaims only; a third pass can emit at new C.
  run aRenewedClaimRefusalRetainsItsGenerationUntilReclaimTest =
    core::init
      .then(core::advance(1))
      .then(core::advance(1))
      .then(core::recreate(core::completed(1, core::SUCCESS)))
      .then(core::crashBeforeSettlementMark)
      .then(core::rerun)
      .then(core::advance(2))
      .then(core::advance(2))
      .then(core::changeConclusion(2))
      .then(core::startRead)
      .then(core::answerReadOf(1))
      .then(core::publishSettlements)
      .expect(core::settlements.get(1).generation == 2
        and core::settlements.get(1).claim == { present: true, gen: 1 }
        and core::settlements.get(1).published.generation == 1 and core::settlementEmissions == List())
      .then(core::publishSettlements)
      .expect(core::settlements.get(1).generation == 3 and not(core::settlements.get(1).claim.present)
        and core::settlements.get(1).published.generation == 1 and core::settlementEmissions == List())
      .then(core::publishSettlements)
      .expect(core::settlements.get(1).published.generation == 3
        and core::settlements.get(1).published.entry.conclusion == core::FAILURE and core::neverBackward)

  // Reclaim + restore-only legacy conversion adds one generation, not two.
  run aReclaimBeforeAnEqualLegacyRestoreAdvancesOnceTest =
    core::init
      .then(core::advance(1))
      .then(core::advance(1))
      .then(core::recreate(core::completed(1, core::SUCCESS)))
      .then(core::crashBeforeSettlementMark)
      .then(core::changeConclusion(1))
      .then(core::startRead)
      .then(core::answerReadOf(1))
      .then(core::legacyWrite(1, core::completed(1, core::FAILURE)))
      .then(core::publishSettlements)
      .expect(core::settlements.get(1).generation == 3 and not(core::settlements.get(1).claim.present)
        and not(core::projections.get(1).legacy) and core::projections.get(1).conclusion == core::FAILURE
        and core::settlements.get(1).published.generation == 1 and core::settlementEmissions == List()
        and core::seq == 2 and core::neverBackward)

  // Reclaim + a hash-changing bridge adds two generations and leaves no new claim or emission.
  run aReclaimBeforeARearmingBridgeAdvancesTwiceTest =
    core::init
      .then(core::advance(1))
      .then(core::advance(1))
      .then(core::recreate(core::completed(1, core::SUCCESS)))
      .then(core::crashBeforeSettlementMark)
      .then(core::changeConclusion(1))
      .then(core::legacyWrite(1, core::completed(1, core::FAILURE)))
      .then(core::publishSettlements)
      .expect(core::settlements.get(1).generation == 4 and not(core::settlements.get(1).claim.present)
        and core::projections.get(1).status == core::IN_PROGRESS and core::record.runs.get(1).unresolved
        and core::settlements.get(1).published.generation == 1 and core::settlementEmissions == List()
        and core::seq == 2 and core::neverBackward)

  // Frozen main reclaims a claim without publishing; its following unclaimed pass can mark C.
  run aClaimedLegacyObserveOnlyReclaimsTest =
    core::init
      .then(core::advance(1))
      .then(core::advance(1))
      .then(core::recreate(core::completed(1, core::SUCCESS)))
      .then(core::crashBeforeSettlementMark)
      .then(core::legacyObserve(1))
      .expect(core::settlements.get(1).generation == 2 and not(core::settlements.get(1).claim.present)
        and core::projections.get(1).legacy and core::legacySettlements.get(1) == core::NO_PUBLISHED
        and core::settlements.get(1).published.generation == 1 and core::settlementEmissions == List())
      .then(core::legacyObserve(1))
      .expect(core::legacySettlements.get(1).generation == 2
        and core::settled(core::settlements.get(1), core::legacySettlements.get(1)) and core::neverBackward)

  // A legacy in-progress write after expiry leaves a start time; recreation restores the derived
  // record with another App's run, clears that time and advances the generation once.
  run aLegacyPrimaryTimestampClearsOnRecreationTest =
    core::init
      .then(core::listOnSecondPullRequest)
      .then(core::recreate(core::QUEUED_1))
      .then(core::observe(core::QUEUED_1))
      .then(core::advance(1))
      .then(core::secondApp)
      .then(core::publishSettlements)
      .then(core::publishRevision)
      .then(core::advance(1))
      .then(core::changeConclusion(1))
      .then(core::startRead)
      .then(core::advance(2))
      .then(core::publishSettlements)
      .then(core::answerPartialReadOf(1))
      .then(core::advance(2))
      .then(core::publishRevision)
      .then(core::legacyWrite(2, { id: 2, status: core::IN_PROGRESS, conclusion: core::NONE }))
      .then(core::observe(core::QUEUED_2))
      .then(core::expire)
      .then(core::legacyWrite(1, { id: 2, status: core::IN_PROGRESS, conclusion: core::NONE }))
      .expect(core::projections.get(1) == { id: 2, status: core::IN_PROGRESS, conclusion: core::NONE,
          timeClass: core::TIME_STARTED, guarded: false, legacy: true, other: core::NO_PROJECTED, concluded: core::NO_CONCLUDED }
        and core::settlements.get(1).generation == 3 and not(core::settlements.get(1).claim.present)
        and not(core::settled(core::settlements.get(1), core::legacySettlements.get(1))))
      .then(core::recreate(core::completed(1, core::SUCCESS)))
      .expect(core::projections.get(1) == { id: 2, status: core::IN_PROGRESS, conclusion: core::NONE,
          timeClass: core::TIME_ABSENT, guarded: true, legacy: false,
          other: { id: 1, status: core::IN_PROGRESS, conclusion: core::NONE, guarded: true }, concluded: core::NO_CONCLUDED }
        and core::settlements.get(1).generation == 4)

  // GitHub completes run 1 and creates its rerun 2; the record is made from queued run 2, then the
  // older completed run 1 arrives. The primary stays queued, but it keeps run 1 as its concluded
  // run, which moves its snapshot and generation as main's applyCheckRun does; the same run again
  // changes nothing. After expiry the bridge carries that value, so the queued primary keeps its
  // snapshot and generation, also when run 1 arrives again.
  run aConcludedOlderRunRearmsAQueuedPrimaryTest =
    core::init
      .then(core::advance(1))
      .then(core::advance(1))
      .then(core::rerun)
      .then(core::recreate(core::QUEUED_2))
      .expect(core::seq == 1 and core::projections.get(1) == { id: 2, status: core::QUEUED, conclusion: core::NONE,
          timeClass: core::TIME_ABSENT, guarded: false, legacy: false, other: core::NO_PROJECTED, concluded: core::NO_CONCLUDED }
        and core::settlements.get(1).generation == 1)
      .then(core::observe(core::completed(1, core::SUCCESS)))
      .expect(core::seq == 2 and core::projections.get(1) == { id: 2, status: core::QUEUED, conclusion: core::NONE,
          timeClass: core::TIME_ABSENT, guarded: false, legacy: false, other: core::NO_PROJECTED,
          concluded: { id: 1, conclusion: core::SUCCESS } }
        and core::settlements.get(1).generation == 2)
      .then(core::observe(core::completed(1, core::SUCCESS)))
      .expect(core::seq == 2 and core::projections.get(1).concluded == { id: 1, conclusion: core::SUCCESS }
        and core::settlements.get(1).generation == 2)
      .then(core::expire)
      .then(core::recreate(core::QUEUED_2))
      .expect(core::seq == 3 and core::record.runs.get(1) == core::NOT_HELD and core::record.carriedConflicts == Set()
        and core::projections.get(1).status == core::QUEUED
        and core::projections.get(1).concluded == { id: 1, conclusion: core::SUCCESS }
        and core::settlements.get(1).generation == 2)
      .then(core::observe(core::completed(1, core::SUCCESS)))
      .expect(core::seq == 4 and core::record.runs.get(1).status == core::COMPLETED and not(core::record.runs.get(1).unresolved)
        and core::record.carriedConflicts == Set() and core::projections.get(1).concluded == { id: 1, conclusion: core::SUCCESS }
        and core::settlements.get(1).generation == 2 and core::neverBackward)

  // A read answer makes the series and bridges no pull request's record, since none exists. The
  // build before then writes PR 1's record, which no committing change of the series bridged or
  // wrote, so the next commit that bridges it guards its run (Option X) and asks a read, although
  // the series holds active evidence. The guard enters at g+1; the covering read and the next
  // write complete it at g+2, and the run passes then.
  run aLegacyRecordFirstBridgedAfterTheFirstCommitIsGuardedTest =
    core::init
      .then(core::startRead)
      .then(core::answerReadOf(1))
      .expect(core::seq == 1 and core::record.present and core::record.runs.get(1).status == core::QUEUED
        and core::record.runs.get(1).read == 0 and core::projections.get(1) == core::NO_PROJECTION
        and core::record.first == 1 and core::record.bridged == Set())
      .then(core::advance(1))
      .then(core::advance(1))
      .then(core::legacyWrite(1, core::completed(1, core::SUCCESS)))
      .expect(core::projections.get(1).legacy and core::settlements.get(1).generation == 1)
      .then(core::observe(core::QUEUED_1))
      .expect(core::seq == 2 and core::record.runs.get(1).guard == 2 and core::record.runs.get(1).status == core::COMPLETED
        and core::record.runs.get(1).held and core::record.readAsked
        and core::projections.get(1).status == core::IN_PROGRESS and core::projections.get(1).guarded
        and not(core::projections.get(1).legacy) and core::settlements.get(1).generation == 2
        and core::record.bridged == Set(1))
      .then(core::publishRevision)
      .then(core::startRead)
      .then(core::answerReadOf(2))
      .expect(core::seq == 3 and core::record.runs.get(1).guard == 0 and core::record.runs.get(1).covered
        and not(core::record.runs.get(1).held) and not(core::record.readAsked) and core::settlements.get(1).generation == 2)
      .then(core::observe(core::completed(1, core::SUCCESS)))
      .expect(core::seq == 3 and core::projections.get(1).status == core::COMPLETED and core::settlements.get(1).generation == 3)
      .then(core::publishSettlements)
      .expect(core::settlements.get(1).published == { generation: 3, entry: { id: 1, conclusion: core::SUCCESS, unresolved: false } }
        and core::neverBackward and core::settlementGroupsSafe)

  // The series' first commit writes PR 1's record; a read begun at that version answers run 1's
  // completion, at a boundary at or above S1 but below the version that later bridges PR 2's
  // record. The build before writes that record, the run's first constraint after the read: the
  // read is no proof of it, so the bridge guards the run and asks a read, and only a read whose
  // boundary covers the guard clears it.
  run anOldReadIsNoProofForALateRecordTest =
    core::init
      .then(core::recreate(core::QUEUED_1))
      .then(core::advance(1))
      .then(core::advance(1))
      .then(core::startRead)
      .then(core::answerReadOf(1))
      .expect(core::seq == 2 and core::record.runs.get(1).status == core::COMPLETED and core::record.runs.get(1).read == 1
        and core::record.runs.get(1).guard == 0 and not(core::record.readAsked)
        and core::record.runs.get(1).boundary == 1 and core::record.first == 1 and core::record.bridged == Set(1))
      .then(core::listOnSecondPullRequest)
      .then(core::legacyWrite(2, core::completed(1, core::SUCCESS)))
      .then(core::publishRevision)
      .then(core::observe(core::QUEUED_1))
      .expect(core::seq == 3 and core::record.runs.get(1).guard == 3 and core::record.readAsked
        and core::PULL_REQUESTS.forall(p => core::projections.get(p).status == core::IN_PROGRESS and core::projections.get(p).guarded)
        and core::record.bridged == Set(1, 2) and core::neverBackward)
      .then(core::publishRevision)
      .then(core::startRead)
      .then(core::answerReadOf(2))
      .expect(core::seq == 4 and core::record.runs.get(1).guard == 0 and core::record.runs.get(1).covered
        and not(core::record.readAsked) and core::neverBackward)

  // Two differing completions of run 1 leave it unresolved with no conclusion and no time, in
  // whichever order a fresh store takes them, so both orders keep one record (R6); a covering read
  // then settles the run.
  pure val UNRESOLVED_RUN_1: core::Run = { status: core::COMPLETED, conclusion: core::NONE, unresolved: true, read: 0,
    boundary: 0, seq: 2, provenance: 0, held: false, full: { status: core::COMPLETED, conclusion: core::NONE, unresolved: true },
    guard: 0, covered: false }
  pure val UNRESOLVED_PROJECTION_1: core::Projection = { id: 1, status: core::IN_PROGRESS, conclusion: core::NONE,
    timeClass: core::TIME_ABSENT, guarded: true, legacy: false, other: core::NO_PROJECTED, concluded: core::NO_CONCLUDED }

  run aSuccessThenAFailureLeaveOneUnresolvedRunTest =
    core::init
      .then(core::advance(1))
      .then(core::advance(1))
      .then(core::changeConclusion(1))
      .then(core::recreate(core::completed(1, core::SUCCESS)))
      .then(core::observe(core::completed(1, core::FAILURE)))
      .expect(core::seq == 2 and core::record.runs.get(1) == UNRESOLVED_RUN_1 and core::record.readAsked
        and core::projections.get(1) == UNRESOLVED_PROJECTION_1 and core::settlements.get(1).generation == 2)
      .then(core::observe(core::completed(1, core::SUCCESS)))
      .expect(core::seq == 2 and core::record.runs.get(1) == UNRESOLVED_RUN_1)
      .then(core::publishRevision)
      .then(core::startRead)
      .then(core::answerReadOf(1))
      .expect(core::seq == 3 and core::record.runs.get(1).conclusion == core::FAILURE and not(core::record.runs.get(1).unresolved)
        and core::neverBackward)

  run aFailureThenASuccessLeaveOneUnresolvedRunTest =
    core::init
      .then(core::advance(1))
      .then(core::advance(1))
      .then(core::changeConclusion(1))
      .then(core::recreate(core::completed(1, core::FAILURE)))
      .then(core::observe(core::completed(1, core::SUCCESS)))
      .expect(core::seq == 2 and core::record.runs.get(1) == UNRESOLVED_RUN_1 and core::record.readAsked
        and core::projections.get(1) == UNRESOLVED_PROJECTION_1 and core::settlements.get(1).generation == 2)
      .then(core::observe(core::completed(1, core::FAILURE)))
      .expect(core::seq == 2 and core::record.runs.get(1) == UNRESOLVED_RUN_1)
      .then(core::publishRevision)
      .then(core::startRead)
      .then(core::answerReadOf(1))
      .expect(core::seq == 3 and core::record.runs.get(1).conclusion == core::FAILURE and not(core::record.runs.get(1).unresolved)
        and core::neverBackward)

  // Run 1 completes by webhook and takes two read answers equal to it, then a differing completion.
  // An equal answer of a resolved run that is not held changes none of its state, so the run keeps
  // the webhook's; the differing completion then makes it unresolved. Go keeps the later equal
  // answer, and keeps it when the run turns unresolved, so the replay checks both against Go.
  pure val SUCCESS_RUN_1: core::Run = { status: core::COMPLETED, conclusion: core::SUCCESS, unresolved: false, read: 0,
    boundary: 0, seq: 1, provenance: 0, held: false, full: { status: core::COMPLETED, conclusion: core::SUCCESS, unresolved: false },
    guard: 0, covered: false }

  run twoEqualReadsThenADifferingCompletionTest =
    core::init
      .then(core::advance(1))
      .then(core::advance(1))
      .then(core::recreate(core::completed(1, core::SUCCESS)))
      .then(core::startRead)
      .then(core::answerReadOf(1))
      .expect(core::seq == 2 and core::record.runs.get(1) == SUCCESS_RUN_1 and core::record.complete and not(core::record.readAsked))
      .then(core::publishRevision)
      .then(core::startRead)
      .then(core::answerReadOf(2))
      .expect(core::seq == 3 and core::record.runs.get(1) == SUCCESS_RUN_1 and core::record.complete and not(core::record.readAsked))
      .then(core::publishRevision)
      .then(core::changeConclusion(1))
      .then(core::observe(core::completed(1, core::FAILURE)))
      .expect(core::seq == 4 and core::record.runs.get(1) == { ...UNRESOLVED_RUN_1, seq: 4 } and core::record.readAsked
        and core::projections.get(1) == UNRESOLVED_PROJECTION_1 and core::settlements.get(1).generation == 2 and core::neverBackward)

  // The build before writes PR 1's completed record while no series exists; a read begun then
  // makes the series, and its answer equals the run its own step bridged from that record (Go keeps
  // it as an equal read). It supplies the sparse fact's fields, but below the Option X guard's
  // version it clears no guard; a covering read does, and the run then settles and passes.
  run aReadEqualToTheRunItsOwnBridgeImportsTest =
    core::init
      .then(core::advance(1))
      .then(core::advance(1))
      .then(core::legacyWrite(1, core::completed(1, core::SUCCESS)))
      .then(core::startRead)
      .then(core::answerReadOf(1))
      .expect(core::seq == 1 and core::record.first == 1 and core::record.runs.get(1).status == core::COMPLETED
        and core::record.runs.get(1).conclusion == core::SUCCESS and not(core::record.runs.get(1).held)
        and core::record.runs.get(1).read == 1 and core::record.runs.get(1).boundary == 0 and core::record.runs.get(1).guard == 1
        and core::record.readAsked and core::projections.get(1).legacy and core::settlements.get(1).generation == 1)
      .then(core::startRead)
      .then(core::answerReadOf(2))
      .expect(core::seq == 2 and core::record.runs.get(1).guard == 0 and core::record.runs.get(1).covered
        and core::record.runs.get(1).read == 1 and core::record.complete and not(core::record.readAsked))
      .then(core::observe(core::completed(1, core::SUCCESS)))
      .expect(core::seq == 2 and not(core::projections.get(1).legacy) and core::projections.get(1).status == core::COMPLETED
        and core::settlements.get(1).generation == 1)
      .then(core::publishSettlements)
      .expect(core::settlements.get(1).published == { generation: 1, entry: { id: 1, conclusion: core::SUCCESS, unresolved: false } }
        and core::neverBackward and core::settlementGroupsSafe)
}

// TLC sees only this instance, with jointly ranked live names and constant diagnostics.
module ci_fold_finite {
  import ci_fold_core(NORMALIZE = true) as core

  action init = core::init
  action step = core::step
  invariant neverBackward = core::neverBackward
  invariant sourceNeverAhead = core::sourceNeverAhead
  invariant settlementsNeverBackward = core::settlementsNeverBackward
  invariant revisionsNeverBackward = core::revisionsNeverBackward
  invariant settlementGroupsSafe = core::settlementGroupsSafe
  observation expiredAndMadeAgain = core::expiredAndMadeAgain
  observation readAnswered = core::readAnswered
  observation crashBetweenPublishAndMark = core::crashBetweenPublishAndMark
  observation rerunOnOneSHA = core::rerunOnOneSHA
  observation oneSHAOnTwoPullRequests = core::oneSHAOnTwoPullRequests
}
