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

  // An imported PR display is not a source observation. It can keep an uncertain state pending
  // a read, but cannot advance or replace the source fields of a known run.
  type Imported = { state: RunState, unresolved: bool, seq: int }
  // A run's established source state (status, conclusion, unresolved, read, seq), its separate
  // imported display, and its per-series guard record (guard, covered). A source status of ABSENT
  // means only the imported display is known: revisions omit that run until a source confirms it.
  // read is the resolving read time (0 for a webhook); seq is the version that took a completed
  // source state or marked it unresolved. The guard record is never part of a revision.
  type Run = { status: int, conclusion: str, unresolved: bool, read: int, seq: int, imported: Imported, guard: int, covered: bool }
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
  type Sender = { owed: List[Revision], unmarked: Revision, published: Revision }

  // The latest source state each check reached in the record's current series: each run's
  // highest status, the ids that reached a resolved failure, and the name's highest (id, status).
  type Reached = { series: int, status: int -> int, failed: Set[int], named: int, namedStatus: int }

  // One check entry of a pull request's record: its run id, status and conclusion, and whether
  // the record's marker (`ext.unresolved_runs`) holds that run.
  type Projected = { id: int, status: int, conclusion: str, guarded: bool }
  // A pull request's persisted record of the name: the name's run (`checks[name]`), whether the
  // marker holds it, whether the build before wrote the record last (`legacy`: no `ext`, schema 1),
  // and the other App's newest run of a shared name (`ext.other_runs`).
  type Projection = { id: int, status: int, conclusion: str, guarded: bool, legacy: bool, other: Projected }

  // A settlement's entry for the name: the run of the highest check-run id, the name's group
  // (failed where any App's newest run of it failed), and whether the evidence held a run of the
  // entry unresolved or guarded when it was published.
  type Entry = { id: int, conclusion: str, unresolved: bool }
  type Published = { generation: int, entry: Entry }
  // Publication state is separate from the current persisted per-PR projection. `entry` is the
  // claimed/published snapshot, not the bridge's input. Each changed snapshot advances generation,
  // including one not claimed yet (sealRecord). passSafe records the emission-time group check,
  // not a comparison of an old publication against evidence that arrived after it.
  type Settlement = { generation: int, entry: Entry, marked: bool, top: int, published: Published, passSafe: bool }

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

  pure val NOT_CREATED: RunState = { status: ABSENT, conclusion: NONE }
  pure val NO_IMPORT: Imported = { state: NOT_CREATED, unresolved: false, seq: 0 }
  pure val NOT_HELD: Run = { status: ABSENT, conclusion: NONE, unresolved: false, read: 0, seq: 0, imported: NO_IMPORT, guard: 0, covered: false }
  pure val NO_ENTRY: Entry = { id: 0, conclusion: NONE, unresolved: false }
  pure val NO_PROJECTED: Projected = { id: 0, status: ABSENT, conclusion: NONE, guarded: false }
  pure val NO_PROJECTION: Projection = { id: 0, status: ABSENT, conclusion: NONE, guarded: false, legacy: false, other: NO_PROJECTED }
  pure val NO_PUBLISHED: Published = { generation: 0, entry: NO_ENTRY }
  pure val NO_SETTLEMENT: Settlement =
    { generation: 0, entry: NO_ENTRY, marked: true, top: 0, published: NO_PUBLISHED, passSafe: true }

  pure def noRecord(series: int): Record = {
    present: false,
    series: series,
    runs: IDS.mapBy(_ => NOT_HELD),
    named: 0,
    complete: false,
    readAsked: false,
  }

  pure def newRecord(series: int): Record = { ...noRecord(series), present: true }

  // Revisions carry source-established runs, not imported displays. A display arriving for a
  // known run cannot erase that run's established state or fields from a later revision.
  pure def text(r: Record): Text = {
    named: IDS.fold(0, (n, id) => if (id > n and r.runs.get(id).status != ABSENT) id else n),
    runs: IDS.mapBy(id => {
      status: r.runs.get(id).status,
      conclusion: r.runs.get(id).conclusion,
      unresolved: r.runs.get(id).unresolved,
    }),
  }

  pure val NO_REVISION: Revision = { series: 0, seq: 0, text: text(noRecord(0)) }

  // The state used by PR projections: an imported display may still hold a later uncertain state,
  // separately from the source fields of the run. The source fields alone enter revisions.
  pure def displayed(held: Run): Run =
    if (held.imported.state.status == ABSENT) held
    else { ...held, status: held.imported.state.status, conclusion: held.imported.state.conclusion,
      unresolved: held.unresolved or held.imported.unresolved, read: 0, seq: held.imported.seq }

  // The name's displayed run, NOT_HELD where the record names none.
  pure def namedRunOf(r: Record): Run = if (r.named == 0) NOT_HELD else displayed(r.runs.get(r.named))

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

  // Order genuine source input without consulting a display. Equal source observations change
  // nothing; the first source input confirming an imported run changes its provenance once.
  pure def takeSource(held: Run, incoming: Incoming, at: int): Run = {
    val order = compareRun(held, incoming)
    if (order == NEWER and incoming.status < COMPLETED)
      { ...held, status: incoming.status, conclusion: NONE, unresolved: false, read: 0, seq: 0 }
    else if (order == NEWER)
      { ...held, status: COMPLETED, conclusion: incoming.conclusion, unresolved: false, read: incoming.read, seq: at }
    else if (order == UNRESOLVED and not(held.unresolved))
      { ...held, unresolved: true, seq: at }
    else
      held
  }

  // Fold a source observation or read answer, then order it against the pending imported display.
  // A confirming input clears that display. A conflicting completion keeps the source result
  // unresolved until a read covers the conflicting state; an earlier source status cannot clear
  // a later display. None of these operations lets a display replace established source fields.
  pure def takeRun(held: Run, incoming: Incoming, at: int): Run = {
    val taken = takeSource(held, incoming, at)
    val shown = displayed(held)
    val order = compareRun(shown, incoming)
    if (held.imported.state.status == ABSENT or incoming.status == ABSENT) taken
    else if (order == NEWER or order == EQUAL)
      { ...taken, imported: NO_IMPORT }
    else if (order == UNRESOLVED) {
      val conflict = if (shown.unresolved) shown.seq else at
      { ...taken, unresolved: true, seq: conflict,
        imported: { ...held.imported, unresolved: true, seq: conflict } }
    } else taken
  }

  // Import an unmasked display without making it a source observation. For a known run, preserve
  // its established source fields even when a sparse legacy entry reports a later state.
  pure def importRun(held: Run, incoming: Incoming, at: int): Run = {
    val shown = displayed(held)
    val order = compareRun(shown, incoming)
    if (order == NEWER)
      { ...held, imported: { state: { status: incoming.status, conclusion: incoming.conclusion }, unresolved: false, seq: at } }
    else if (order == UNRESOLVED and not(shown.unresolved))
      if (held.status == COMPLETED) { ...held, unresolved: true, seq: at }
      else { ...held, imported: { ...held.imported, unresolved: true, seq: at } }
    else held
  }

  // The name's run after a state of run id: the higher check-run id is the newer run of the name.
  pure def namedRun(r: Record, id: int): int =
    if (id > r.named) id else r.named

  pure def anyUnresolved(runs: int -> Run): bool = IDS.exists(id => runs.get(id).unresolved)

  pure def anyGuarded(runs: int -> Run): bool = IDS.exists(id => runs.get(id).guard > 0)

  pure def anyImported(runs: int -> Run): bool =
    IDS.exists(id => runs.get(id).imported.state.status != ABSENT)

  // The series holds proof of a run where it holds the run unresolved, holds a read answer's state
  // of it, or holds a guard record of it, live or cleared: a marker or a record the build before
  // wrote then seeds no guard of it.
  pure def proven(held: Run): bool = displayed(held).unresolved or held.read > 0 or held.guard > 0 or held.covered

  // A run the record holds unresolved or guarded: every projection of it is in progress, with no
  // conclusion. No run of id 0.
  pure def hiddenRun(r: Record, id: int): bool =
    id > 0 and (displayed(r.runs.get(id)).unresolved or r.runs.get(id).guard > 0)

  // A webhook observation of one run at the version `at` (takeRun). A completed observation of a
  // guarded run makes it unresolved, at that version: a later completion alone clears no guard.
  pure def observeRun(held: Run, incoming: Incoming, at: int): Run = {
    val taken = takeRun(held, incoming, at)
    if (held.guard > 0 and incoming.status == COMPLETED and not(taken.unresolved))
      { ...taken, unresolved: true, seq: at }
    else
      taken
  }

  // The record after an observation, taken at the version `at`. An unresolved run asks a read.
  pure def observeRecord(r: Record, o: Observation, at: int): Record = {
    val runs = r.runs.set(o.id, observeRun(r.runs.get(o.id), { status: o.status, conclusion: o.conclusion, read: 0, boundary: 0 }, at))
    val named = namedRun(r, o.id)
    if (runs == r.runs and named == r.named) r
    else { ...r, runs: runs, named: named, readAsked: r.readAsked or anyUnresolved(runs) or anyImported(runs) }
  }

  // The bridge imports a display separately from source state. A masked display cannot even
  // establish a displayed status: preserve a known run, or import only an unknown queued lower
  // bound. Its marker independently seeds a guard, so only a qualifying read can release it.
  pure def bridgeEntry(r: Record, e: Projected, guard: bool, masked: bool, at: int): Record =
    if (e.id == 0) r
    else {
      val current = r.runs.get(e.id)
      val incoming: Incoming = { status: e.status, conclusion: e.conclusion, read: 0, boundary: 0 }
      val taken =
        if (not(masked)) importRun(current, incoming, at)
        else if (displayed(current).status != ABSENT) current
        else importRun(current, { ...incoming, status: QUEUED, conclusion: NONE }, at)
      val held = if (guard and not(proven(taken))) { ...taken, guard: at } else taken
      val named = namedRun(r, e.id)
      if (held == r.runs.get(e.id) and named == r.named) r
      else { ...r, runs: r.runs.set(e.id, held), named: named, readAsked: true }
    }

  // Bridge the latest persisted projection of one pull request, not the last published
  // settlement: the name's entry, then the other App's run. The marker guards each run it holds.
  // A masked primary entry can be masked by another App's marked run of the same name, even when
  // the primary's own id is not marked. A legacy record keeps no marker, so where the change has
  // no active evidence it guards every run of that record, completed runs included (Option X).
  pure def bridgeProjection(r: Record, o: Projection, at: int, active: bool): Record = {
    val optionX = o.legacy and not(active)
    val named: Projected = { id: o.id, status: o.status, conclusion: o.conclusion, guarded: o.guarded }
    val masked = not(o.legacy) and o.status == IN_PROGRESS and o.conclusion == NONE and (o.guarded or o.other.guarded)
    val otherMasked = not(o.legacy) and o.other.status == IN_PROGRESS and o.other.conclusion == NONE and o.other.guarded
    bridgeEntry(bridgeEntry(r, named, o.guarded or optionX, masked, at), o.other, o.other.guarded or optionX, otherMasked, at)
  }

  // The bridge of every pull request's record of the head, in PR order 1 then 2.
  pure def bridgedRecord(r: Record, ps: int -> Projection, at: int, active: bool): Record =
    bridgeProjection(bridgeProjection(r, ps.get(1), at, active), ps.get(2), at, active)

  // The highest check-run id that runs holds, or named where that is higher.
  pure def highest(runs: int -> Run, named: int): int =
    IDS.fold(named, (n, id) => if (id > n and displayed(runs.get(id)).status != ABSENT) id else n)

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
    val base = bridgedRecord(if (r.present) r else newRecord(r.series + 1), ps, at, r.present)
    val runs = IDS.mapBy(id => clearGuard(takeRun(base.runs.get(id), {
      status: rd.answer.get(id).status,
      conclusion: rd.answer.get(id).conclusion,
      read: rd.time,
      boundary: rd.boundary,
    }, at), rd.answer.get(id), rd.boundary))
    { ...base, runs: runs, named: highest(runs, base.named), complete: whole and not(anyImported(runs)),
      readAsked: anyUnresolved(runs) or anyGuarded(runs) or anyImported(runs) }
  }

  // The record after an answer of a read that read GitHub not whole (RecordUnreadable), at the
  // version `at`: it bridges, starting a series where the store holds no record, takes no run's
  // state and clears no guard, and leaves the record not complete. It asks a read again only for
  // a cause newer than its boundary: what its own bridge took in, or a version committed after the
  // read began (`last`, the head sequence before this change).
  pure def unreadableRecord(r: Record, rd: Read, ps: int -> Projection, last: int, at: int): Record = {
    val before = if (r.present) r else newRecord(r.series + 1)
    val base = bridgedRecord(before, ps, at, r.present)
    val newer = base != before or last > rd.boundary
    { ...base, complete: false, readAsked: newer and base.readAsked }
  }

  pure def namedStatusOf(r: Record): int = if (r.named == 0) ABSENT else r.runs.get(r.named).status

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
    if (shared and r.named == 2 and displayed(r.runs.get(1)).status != ABSENT) 1 else 0

  // One run of the record as a check entry: in progress with no conclusion where `hidden`, and
  // held by the marker where the record holds it unresolved or guarded.
  pure def projectedRun(r: Record, id: int, hidden: bool): Projected =
    if (id == 0) NO_PROJECTED
    else {
      id: id,
      status: if (hidden) IN_PROGRESS else displayed(r.runs.get(id)).status,
      conclusion: if (hidden) NONE else displayed(r.runs.get(id)).conclusion,
      guarded: hiddenRun(r, id),
    }

  // evidenceCheck loses an unresolved or guarded completion's conclusion: the persisted PR entry is
  // in_progress with no conclusion, and the marker holds the run's id with no conclusion. For a
  // shared name the name's entry projects so while either App's newest run of it is unresolved or
  // guarded. A bare read answer changes no PR projection.
  pure def projectionOf(r: Record, shared: bool): Projection = {
    val other = otherOf(r, shared)
    val named = projectedRun(r, r.named, hiddenRun(r, r.named) or hiddenRun(r, other))
    {
      id: named.id,
      status: named.status,
      conclusion: named.conclusion,
      guarded: named.guarded,
      legacy: false,
      other: projectedRun(r, other, hiddenRun(r, other)),
    }
  }

  pure def project(ps: int -> Projection, prs: Set[int], r: Record, shared: bool): int -> Projection =
    PULL_REQUESTS.mapBy(p => if (prs.contains(p)) projectionOf(r, shared) else ps.get(p))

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
      (hiddenRun(r, id) or resolvedFailure(displayed(r.runs.get(id)))))

  // The build before settled the current generation of a record (its claim and mark).
  pure def legacySettled(s: Settlement, l: Published): bool = l.entry.id > 0 and l.generation == s.generation

  // Whether a write of a pull request's record re-arms it: a change of the snapshot's entries.
  // The marker alone changes no snapshot. Where the build before wrote the record last, or writes
  // it, only the name's entry counts, since that build keeps no other runs; this build's write that
  // restores `ext` there re-arms only where the build before settled the current generation and
  // its group differs (buildBeforesGroupsDiffer).
  pure def rearms(before: Projection, after: Projection, settledBefore: bool): bool =
    if (before.legacy or after.legacy)
      checkOf(before) != checkOf(after) or (before.legacy and not(after.legacy) and settledBefore and groupOf(before) != groupOf(after))
    else
      checkOf(before) != checkOf(after) or otherCheckOf(before) != otherCheckOf(after)

  // rearm and sealRecord together advance a changed snapshot exactly once per write. Restoring
  // matching legacy groups and changing only marker/schema metadata advances it zero times.
  pure def rearmProjections(ss: int -> Settlement, before: int -> Projection, after: int -> Projection, ls: int -> Published): int -> Settlement =
    PULL_REQUESTS.mapBy(p => {
      val s = ss.get(p)
      val settledBefore = legacySettled(s, ls.get(p))
      if (not(rearms(before.get(p), after.get(p), settledBefore))) s
      else { ...s, generation: s.generation + 1, marked: true }
    })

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
  }

  // Commits r as the head's next version: the head sequence grows by one and never restarts, and
  // the version's text is frozen in an owed revision. A change waits while two are owed.
  action commit(r: Record, rs: Reads, prs: Set[int]): bool = {
    val ps = project(projections, prs, r, github.shared)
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
      settlements' = rearmProjections(settlements, projections, ps, legacySettlements),
      legacySettlements' = legacySettlements,
      events' = events,
    }
  }

  // Every observation-created series is incomplete and asks a whole read, including queued.
  action recreate(o: Observation): bool = {
    val r = observeRecord(bridgedRecord(newRecord(record.series + 1), projections, seq + 1, false), o, seq + 1)
    all {
      not(record.present),
      github.inflight.contains(o),
      commit({ ...r, readAsked: true }, reads, github.pullRequests),
    }
  }

  // The webhook names every listed PR. Even an equal/older input writes those projections,
  // while committing no evidence version unless the bridge or observation changes it.
  action observe(o: Observation): bool = {
    val r = observeRecord(bridgedRecord(record, projections, seq + 1, true), o, seq + 1)
    val ps = project(projections, github.pullRequests, r, github.shared)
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
        settlements' = rearmProjections(settlements, projections, ps, legacySettlements),
        legacySettlements' = legacySettlements,
        events' = events,
      },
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
  }

  // The answer of a read, in any order: it always commits a version and makes the record complete.
  action answerRead(rd: Read): bool = all {
    reads.pending.contains(rd),
    commit(answerRecord(record, rd, projections, seq + 1, true), { ...reads, pending: reads.pending.exclude(Set(rd)) }, Set()),
  }

  // A partial answer of a read: the runs read whole, another list not. It commits a version, as a
  // whole answer does, and leaves the record not complete.
  action answerPartialRead(rd: Read): bool = all {
    reads.pending.contains(rd),
    commit(answerRecord(record, rd, projections, seq + 1, false), { ...reads, pending: reads.pending.exclude(Set(rd)) }, Set()),
  }

  // An answer of a read that read GitHub not whole: it commits a version, which answers the read,
  // and clears no guard.
  action answerUnreadable(rd: Read): bool = all {
    reads.pending.contains(rd),
    commit(unreadableRecord(record, rd, projections, seq, seq + 1), { ...reads, pending: reads.pending.exclude(Set(rd)) }, Set()),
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
  }

  // The build before's fold of observation o into pull request p's record (applyCheckRun): a lower
  // check-run id changes nothing; a higher one replaces the entry; and the same id is replaced by
  // a state of an equal or higher status, since the model has no times and the build before
  // replaces an in-progress entry with a completion at an equal time (observationMayReplace). A
  // state the record holds already changes nothing, and writes nothing.
  pure def legacyReplaces(e: Projection, o: Observation): bool =
    o.id > e.id or (o.id == e.id and o.status >= e.status and (o.status != e.status or o.conclusion != e.conclusion))

  // The build before writes pull request p's record from a webhook observation that names p. Its
  // write drops `ext`, the marker and the other App's run with it, and stores schema 1. A change of
  // the entry re-arms the record. It never writes the evidence record.
  action legacyWrite(p: int, o: Observation): bool = {
    val ps = projections.set(p, { id: o.id, status: o.status, conclusion: o.conclusion, guarded: false, legacy: true, other: NO_PROJECTED })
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
      settlements' = rearmProjections(settlements, projections, ps, legacySettlements),
      legacySettlements' = legacySettlements,
      events' = events,
    }
  }

  // The build before's summary loop settles pull request p from its record by its own rules, the
  // name's entry alone, and publishes on its own channel, which this build's property does not
  // judge. Its claim and its mark write the record: they drop `ext`, the marker and the other App's
  // run with it, and move no generation. It settles no in-progress entry, so a run this build
  // projects unresolved or guarded never passes there.
  action legacyObserve(p: int): bool = {
    val o = projections.get(p)
    val published: Published = { generation: settlements.get(p).generation, entry: { id: o.id, conclusion: o.conclusion, unresolved: false } }
    all {
      o.status == COMPLETED,
      legacySettlements.get(p) != published,
      github' = github,
      record' = record,
      seq' = seq,
      reached' = reached,
      reads' = reads,
      sender' = sender,
      projections' = projections.set(p, { ...o, guarded: false, legacy: true, other: NO_PROJECTED }),
      settlements' = settlements,
      legacySettlements' = legacySettlements.set(p, published),
      events' = events,
    }
  }

  // Settle the persisted projections as they stand. No synthetic observation refreshes them
  // from the newer evidence record. `entry` keeps the exact generation's publication snapshot, and
  // whether the evidence record r holds a run of it unresolved or guarded.
  pure def settle(ss: int -> Settlement, ps: int -> Projection, prs: Set[int], marked: bool, r: Record, shared: bool): int -> Settlement =
    PULL_REQUESTS.mapBy(p => {
      val s = ss.get(p)
      val o = ps.get(p)
      val e = entryOf(o, r)
      if (not(prs.contains(p)) or not(settles(o))) s
      else if (not(s.marked))
        { ...s, marked: marked, published: { generation: s.generation, entry: s.entry },
          passSafe: s.entry.conclusion != SUCCESS or not(evidenceBlocksPass(r, shared)) }
      else if (e != s.entry or s.published.generation != s.generation)
        {
          generation: s.generation,
          entry: e,
          marked: marked,
          top: if (entryRank(e) > s.top) entryRank(e) else s.top,
          published: { generation: s.generation, entry: e },
          passSafe: e.conclusion != SUCCESS or not(evidenceBlocksPass(r, shared)),
        }
      else s
    })

  // One summary pass visits PRs in order. Before a claim or publish, the same restore path
  // refreshes legacy and derived PR records whose readiness, groups or snapshot differ from the
  // live evidence's projection. Marker/schema and sequence/listing metadata alone do not defer it.
  type SummaryPass = {
    evidence: Record,
    sequence: int,
    reached: Reached,
    sender: Sender,
    projections: int -> Projection,
    settlements: int -> Settlement,
    valid: bool,
  }

  // The publish gate (bridgeRead): a completed entry of the record whose run the evidence holds
  // unresolved or guarded. It is kept out of the accounting, so a write from the evidence ends it.
  pure def gated(r: Record, o: Projection): bool =
    (o.status == COMPLETED and hiddenRun(r, o.id)) or (o.other.status == COMPLETED and hiddenRun(r, o.other.id))

  pure def requiresRestore(r: Record, o: Projection, shared: bool): bool = {
    val derived = projectionOf(r, shared)
    r.present and (checkOf(o) != checkOf(derived) or otherCheckOf(o) != otherCheckOf(derived))
  }

  pure def summarizePull(pass: SummaryPass, p: int, marked: bool, shared: bool, ls: int -> Published): SummaryPass = {
    val o = pass.projections.get(p)
    val s = pass.settlements.get(p)
    val e = entryOf(o, pass.evidence)
    val pending = not(s.marked) or s.entry.id != e.id or s.entry.conclusion != e.conclusion or s.published.generation != s.generation
    // The build before's mark stands on a record it wrote last and settled at this generation.
    if (not(settles(o)) or not(pending) or (o.legacy and legacySettled(s, ls.get(p)))) pass
    else {
      val active = pass.evidence.present
      val base = if (active) pass.evidence else newRecord(pass.evidence.series + 1)
      val trial = bridgeProjection(base, o, pass.sequence + 1, active)
      if (trial != pass.evidence or gated(pass.evidence, o) or requiresRestore(pass.evidence, o, shared)) {
        val r = bridgedRecord(base, pass.projections, pass.sequence + 1, active)
        val ps = project(pass.projections, Set(p), r, shared)
        val ss = rearmProjections(pass.settlements, pass.projections, ps, ls)
        // A rewrite the evidence already accounts for commits no evidence version.
        if (r == pass.evidence) { ...pass, projections: ps, settlements: ss }
        else {
          evidence: r,
          sequence: pass.sequence + 1,
          reached: reach(pass.reached, r),
          sender: { ...pass.sender, owed: pass.sender.owed.append({ series: r.series, seq: pass.sequence + 1, text: text(r) }) },
          projections: ps,
          settlements: ss,
          valid: pass.valid and pass.sequence < MAX_SEQ and pass.sender.owed.length() < SLOTS,
        }
      } else
        { ...pass, settlements: settle(pass.settlements, pass.projections, Set(p), marked, pass.evidence, shared) }
    }
  }

  // A pass with nothing to publish changes nothing; a crash needs a pass that published.
  action summary(marked: bool): bool = {
    val before: SummaryPass = {
      evidence: record, sequence: seq, reached: reached, sender: sender,
      projections: projections, settlements: settlements, valid: true,
    }
    val after = summarizePull(summarizePull(before, 1, marked, github.shared, legacySettlements), 2, marked, github.shared, legacySettlements)
    all {
      after.valid,
      marked or after != before,
      github' = github,
      record' = after.evidence,
      seq' = after.sequence,
      reached' = after.reached,
      reads' = reads,
      sender' = after.sender,
      projections' = after.projections,
      settlements' = after.settlements,
      legacySettlements' = legacySettlements,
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
      any { legacyWrite(p, o), legacyObserve(p) }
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
    (record.present and sender.published.series == record.series) implies
      forward(sender.published.text, text(record)),
  }

  // Each pull request's settlements in generation order never name a lower check-run id or move
  // the same id from failure back to success. A resend carries its generation's entry, and no
  // settlement passes a run the evidence held unresolved or guarded when it was published.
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

  // A name's group cannot pass at emission time while the live evidence holds any App's newest
  // run of it failed, unresolved or guarded. Old publications are not rejudged against later input.
  invariant passNeverHidesEvidence = PULL_REQUESTS.forall(p => settlements.get(p).passSafe)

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
      .expect(record.runs.get(1).conclusion == SUCCESS and displayed(record.runs.get(1)).conclusion == FAILURE and record.runs.get(1).unresolved and record.readAsked and not(ready(record)) and neverBackward)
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
      .expect(record.runs.get(1).conclusion == SUCCESS and displayed(record.runs.get(1)).conclusion == FAILURE and record.runs.get(1).unresolved and record.readAsked and not(ready(record)) and not(record.complete) and neverBackward)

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
      .expect(record.runs.get(1).status == QUEUED and displayed(record.runs.get(1)).status == IN_PROGRESS and record.readAsked and projections.get(1).status == IN_PROGRESS and neverBackward)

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
      .expect(record.runs.get(1).status == COMPLETED and record.runs.get(1).imported == NO_IMPORT and record.runs.get(1).read == 1 and record.runs.get(1).seq == 2 and neverBackward)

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
      .expect(record.named == 2 and record.runs.get(2).status == ABSENT and displayed(record.runs.get(2)).status == QUEUED and projections.get(1).id == 2 and projections.get(2).id == 2 and not(record.complete) and record.readAsked and neverBackward)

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
      .expect(record.runs.get(1).status == QUEUED and displayed(record.runs.get(1)).status == IN_PROGRESS and record.readAsked and neverBackward)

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
      .expect(record.named == 2 and record.runs.get(2).status == QUEUED and displayed(record.runs.get(2)).status == IN_PROGRESS and record.readAsked and neverBackward)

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

  // ---- Recovery of unresolved ordering across expiry and the build before ----

  // The settled failure of run 1, then its stale success: the run is unresolved, and the pull
  // request's record holds it in progress, with the marker.
  run anUnresolvedRunAfterAPublishedFailure =
    init
      .then(advance(1))
      .then(advance(1))
      .then(changeConclusion(1))
      .then(recreate(completed(1, FAILURE)))
      .then(publishSettlements)
      .then(observe(completed(1, SUCCESS)))

  // The build before writes the stale success over the in-progress entry after expiry, and settles
  // it on its own channel. This build's next write bridges the record with no active evidence:
  // Option X guards the completed run, the stale success makes it unresolved, a read is asked, and
  // no pass is published until a read settles the run.
  run aBuildBeforeWriteAfterExpiryIsGuardedTest =
    anUnresolvedRunAfterAPublishedFailure
      .expect(projections.get(1).guarded and not(projections.get(1).legacy))
      .then(expire)
      .then(legacyWrite(1, completed(1, SUCCESS)))
      .expect(projections.get(1).legacy and projections.get(1).status == COMPLETED and projections.get(1).conclusion == SUCCESS and not(projections.get(1).guarded))
      .then(legacyObserve(1))
      .expect(legacySettlements.get(1).entry.conclusion == SUCCESS and settlements.get(1).published.entry.conclusion == FAILURE and neverBackward)
      .then(publishSettlements)
      .expect(settlements.get(1).published.entry.conclusion == FAILURE and seq == 2)
      .then(recreate(completed(1, SUCCESS)))
      .expect(record.runs.get(1).guard == 3 and record.runs.get(1).unresolved and record.readAsked and projections.get(1).status == IN_PROGRESS and projections.get(1).guarded and not(projections.get(1).legacy) and neverBackward)
      .then(publishSettlements)
      .expect(settlements.get(1).published.entry.conclusion == FAILURE and neverBackward)
      .then(startRead)
      .then(answerReadOf(1))
      .expect(record.runs.get(1).guard == 0 and record.runs.get(1).covered and record.runs.get(1).conclusion == FAILURE and not(record.runs.get(1).unresolved) and neverBackward)
      .then(observe(completed(1, FAILURE)))
      .then(publishSettlements)
      .expect(settlements.get(1).published.entry == { id: 1, conclusion: FAILURE, unresolved: false } and settlements.get(1).generation > legacySettlements.get(1).generation and neverBackward)

  // The build before writes the stale success while the evidence holds the run unresolved, and
  // this build writes nothing before the expiry: after it, Option X guards the record's run.
  run aBuildBeforeWriteBeforeExpiryIsGuardedAfterItTest =
    anUnresolvedRunAfterAPublishedFailure
      .then(legacyWrite(1, completed(1, SUCCESS)))
      .expect(projections.get(1).legacy and projections.get(1).conclusion == SUCCESS and record.runs.get(1).unresolved and neverBackward)
      .then(expire)
      .then(recreate(completed(1, SUCCESS)))
      .expect(record.runs.get(1).guard == 3 and record.runs.get(1).unresolved and projections.get(1).status == IN_PROGRESS and neverBackward)
      .then(publishSettlements)
      .expect(settlements.get(1).published.entry.conclusion == FAILURE and neverBackward)

  // The same write, then this build's summary pass before the expiry: the publish gate writes the
  // record again from the live evidence, which restores the marker with no evidence version, and
  // after the expiry the marker re-stamps a guard.
  run aBuildBeforeWriteBeforeExpiryIsRestoredByANewWriteTest =
    anUnresolvedRunAfterAPublishedFailure
      .then(legacyWrite(1, completed(1, SUCCESS)))
      .then(publishSettlements)
      .expect(seq == 2 and not(projections.get(1).legacy) and projections.get(1).guarded and projections.get(1).status == IN_PROGRESS and settlements.get(1).published.entry.conclusion == FAILURE and neverBackward)
      .then(expire)
      .then(recreate(completed(1, SUCCESS)))
      .expect(record.runs.get(1).guard == 3 and record.runs.get(1).unresolved and neverBackward)
      .then(publishSettlements)
      .expect(settlements.get(1).published.entry.conclusion == FAILURE and neverBackward)

  // A rollback writes the stale success after the first expiry; this build's next pass makes a
  // series and guards the run, and its write restores the marker; after the second expiry the
  // marker re-stamps the guard at the new series' first version, above the boundary of a read
  // begun before that expiry, which cannot clear it.
  run aNewWriteBetweenTwoExpiriesKeepsTheGuardTest =
    anUnresolvedRunAfterAPublishedFailure
      .then(expire)
      .then(legacyWrite(1, completed(1, SUCCESS)))
      .then(publishSettlements)
      .expect(record.series == 2 and record.runs.get(1).guard == 3 and projections.get(1).guarded and not(projections.get(1).legacy) and settlements.get(1).published.entry.conclusion == FAILURE and neverBackward)
      .then(startRead)
      .then(expire)
      .then(answerReadOf(1))
      .expect(record.series == 3 and record.runs.get(1).guard == 4 and record.readAsked and record.runs.get(1).conclusion == FAILURE and projections.get(1).status == IN_PROGRESS and neverBackward)
      .then(publishSettlements)
      .expect(settlements.get(1).published.entry.conclusion == FAILURE and neverBackward)

  // Residual A: a failure never published, a differing success makes it unresolved, the evidence
  // expires, and the build before writes the stale success over the in-progress entry at an equal
  // time. Option X guards the completed run, and no pass is published until a read whose boundary
  // covers the guard returns the failure.
  run residualAAPassWaitsForAQualifyingReadTest =
    init
      .then(advance(1))
      .then(advance(1))
      .then(changeConclusion(1))
      .then(recreate(completed(1, FAILURE)))
      .then(observe(completed(1, SUCCESS)))
      .expect(settlements.get(1).published.generation == 0 and projections.get(1).status == IN_PROGRESS and projections.get(1).guarded)
      .then(expire)
      .then(legacyWrite(1, completed(1, SUCCESS)))
      .expect(projections.get(1).legacy and projections.get(1).status == COMPLETED and projections.get(1).conclusion == SUCCESS)
      .then(publishSettlements)
      .expect(record.runs.get(1).guard == 3 and record.runs.get(1).status == ABSENT and displayed(record.runs.get(1)).conclusion == SUCCESS and not(record.runs.get(1).unresolved) and record.readAsked and projections.get(1).status == IN_PROGRESS and settlements.get(1).published.generation == 0 and neverBackward)
      .then(startRead)
      .then(answerReadOf(1))
      .expect(record.runs.get(1).conclusion == FAILURE and record.runs.get(1).guard == 0 and neverBackward)
      .then(observe(completed(1, FAILURE)))
      .then(publishSettlements)
      .expect(settlements.get(1).published.entry == { id: 1, conclusion: FAILURE, unresolved: false } and neverBackward)

  // Residual B: a shared name. App A's lower-id run fails and settles, App B's higher-id run
  // passes, the evidence expires, and the build before settles App B's pass alone and drops
  // `other_runs`. Option X guards App B's run and asks a read; a whole read restores App A's
  // failure, and the name settles failed.
  run residualBASharedNameSettlesFailedAfterAWholeReadTest =
    init
      .then(advance(1))
      .then(advance(1))
      .then(changeConclusion(1))
      .then(recreate(completed(1, FAILURE)))
      .then(publishSettlements)
      .expect(settlements.get(1).published.entry == { id: 1, conclusion: FAILURE, unresolved: false })
      .then(secondApp)
      .then(advance(2))
      .then(advance(2))
      .then(observe(completed(2, SUCCESS)))
      .expect(projections.get(1).id == 2 and projections.get(1).conclusion == SUCCESS and projections.get(1).other.id == 1 and projections.get(1).other.conclusion == FAILURE)
      .then(publishSettlements)
      .expect(settlements.get(1).published.entry == { id: 2, conclusion: FAILURE, unresolved: false } and neverBackward)
      .then(expire)
      .then(legacyObserve(1))
      .expect(legacySettlements.get(1).entry == { id: 2, conclusion: SUCCESS, unresolved: false } and projections.get(1).legacy and projections.get(1).other == NO_PROJECTED and neverBackward)
      .then(recreate(completed(2, SUCCESS)))
      .expect(record.runs.get(2).guard == 3 and record.readAsked and projections.get(1).status == IN_PROGRESS and neverBackward)
      .then(publishSettlements)
      .expect(settlements.get(1).published.entry.conclusion == FAILURE and neverBackward)
      .then(startRead)
      .then(answerReadOf(1))
      .expect(record.runs.get(1).conclusion == FAILURE and record.runs.get(2).guard == 0 and neverBackward)
      .then(observe(completed(2, SUCCESS)))
      .expect(projections.get(1).other.conclusion == FAILURE and seq == 4)
      .then(publishSettlements)
      .expect(settlements.get(1).published.entry == { id: 2, conclusion: FAILURE, unresolved: false } and settlements.get(1).generation > legacySettlements.get(1).generation and neverBackward)

  // The marker re-stamps a guard after the expiry, above the boundary of a read begun before it:
  // that read's answer, which holds the run, leaves the guard and the unresolved run.
  run aLowBoundaryReadLeavesTheGuardTest =
    anUnresolvedRunAfterAPublishedFailure
      .then(startRead)
      .then(expire)
      .then(recreate(completed(1, SUCCESS)))
      .then(answerReadOf(1))
      .expect(record.runs.get(1).guard == 3 and record.runs.get(1).unresolved and record.readAsked and neverBackward)
      .then(publishSettlements)
      .expect(settlements.get(1).published.entry.conclusion == FAILURE and neverBackward)

  // An answer that read GitHub not whole, whose boundary covers the guard, clears no guard and
  // asks no read again; the record is not complete.
  run anUnreadableAnswerLeavesTheGuardTest =
    anUnresolvedRunAfterAPublishedFailure
      .then(expire)
      .then(recreate(completed(1, SUCCESS)))
      .then(startRead)
      .then(answerUnreadableOf(1))
      .expect(record.runs.get(1).guard == 3 and record.runs.get(1).unresolved and not(record.complete) and not(record.readAsked) and neverBackward)
      .then(publishSettlements)
      .expect(settlements.get(1).published.entry.conclusion == FAILURE and neverBackward)

  // A partial answer that holds the run, with a boundary that covers the guard, clears it while
  // the record stays not complete; an explicit write then settles the read's failure.
  run aPartialAnswerHoldingTheRunClearsTheGuardTest =
    anUnresolvedRunAfterAPublishedFailure
      .then(expire)
      .then(recreate(completed(1, SUCCESS)))
      .then(startRead)
      .then(answerPartialReadOf(1))
      .expect(record.runs.get(1).guard == 0 and record.runs.get(1).covered and record.runs.get(1).conclusion == FAILURE and not(record.runs.get(1).unresolved) and not(record.complete) and neverBackward)
      .then(observe(completed(1, FAILURE)))
      .then(publishSettlements)
      .expect(settlements.get(1).published.entry == { id: 1, conclusion: FAILURE, unresolved: false } and neverBackward)

  // Within one series a bare answer settles the unresolved run and leaves the marker in the
  // record: the stale marker seeds no guard, commits nothing and asks nothing, and the explicit
  // write that bridges it settles the projection with the read's failure.
  run aStaleMarkerAfterABareAnswerIsInertTest =
    anUnresolvedRunAfterAPublishedFailure
      .then(startRead)
      .then(publishRevision)
      .then(answerReadOf(1))
      .expect(not(record.runs.get(1).unresolved) and record.runs.get(1).guard == 0 and projections.get(1).guarded and not(record.readAsked))
      .then(publishSettlements)
      .expect(seq == 3)
      .then(observe(completed(1, FAILURE)))
      .expect(seq == 3 and record.runs.get(1).guard == 0 and not(record.readAsked) and projections.get(1) == { id: 1, status: COMPLETED, conclusion: FAILURE, guarded: false, legacy: false, other: NO_PROJECTED })
      .then(publishSettlements)
      .expect(settlements.get(1).published.entry == { id: 1, conclusion: FAILURE, unresolved: false } and settlements.get(1).published.generation > 1 and neverBackward)

  // A read begun before the stale success took it leaves the run unresolved while the pull
  // request's record still passes it: the publish gate writes the record again from the evidence,
  // with no evidence version, and publishes nothing.
  run thePublishGateHoldsALowBoundaryReadConflictTest =
    init
      .then(advance(1))
      .then(advance(1))
      .then(changeConclusion(1))
      .then(startRead)
      .then(recreate(completed(1, SUCCESS)))
      .expect(projections.get(1).status == COMPLETED and projections.get(1).conclusion == SUCCESS)
      .then(answerReadOf(1))
      .expect(record.runs.get(1).unresolved and projections.get(1).conclusion == SUCCESS)
      .then(publishSettlements)
      .expect(seq == 2 and projections.get(1).status == IN_PROGRESS and projections.get(1).guarded and settlements.get(1).published.generation == 0 and neverBackward)

  // Two pull requests: the build before writes one of them after the expiry. Its record guards
  // the run, the other's marker finds the guard as proof, and both settle failed after the read.
  run twoPullRequestsKeepTheGuardTest =
    init
      .then(advance(1))
      .then(advance(1))
      .then(changeConclusion(1))
      .then(listOnSecondPullRequest)
      .then(recreate(completed(1, FAILURE)))
      .then(publishSettlements)
      .expect(oneSHAOnTwoPullRequests)
      .then(observe(completed(1, SUCCESS)))
      .then(expire)
      .then(legacyWrite(1, completed(1, SUCCESS)))
      .expect(projections.get(1).legacy and projections.get(2).guarded)
      .then(recreate(completed(1, SUCCESS)))
      .expect(record.runs.get(1).guard == 3 and record.runs.get(1).unresolved and PULL_REQUESTS.forall(p => projections.get(p).status == IN_PROGRESS and projections.get(p).guarded) and neverBackward)
      .then(publishSettlements)
      .expect(PULL_REQUESTS.forall(p => settlements.get(p).published.entry.conclusion == FAILURE) and neverBackward)
      .then(startRead)
      .then(answerReadOf(1))
      .then(observe(completed(1, FAILURE)))
      .then(publishSettlements)
      .expect(PULL_REQUESTS.forall(p => settlements.get(p).published.entry == { id: 1, conclusion: FAILURE, unresolved: false }) and neverBackward)

  // A shared name: while App A's run is unresolved the name's entry is in progress with no
  // conclusion, the marker holding App A's run alone; a read settles App A's failure, and the
  // name settles failed at App B's run.
  run aSharedNameIsInProgressWhileEitherAppsRunIsUnresolvedTest =
    init
      .then(advance(1))
      .then(advance(1))
      .then(changeConclusion(1))
      .then(secondApp)
      .then(advance(2))
      .then(advance(2))
      .then(recreate(completed(1, SUCCESS)))
      .then(observe(completed(2, SUCCESS)))
      .expect(projections.get(1).status == COMPLETED and projections.get(1).other.id == 1)
      .then(publishSettlements)
      .expect(settlements.get(1).published.entry == { id: 2, conclusion: SUCCESS, unresolved: false })
      .then(publishRevision)
      .then(observe(completed(1, FAILURE)))
      .expect(projections.get(1).id == 2 and projections.get(1).status == IN_PROGRESS and projections.get(1).conclusion == NONE and not(projections.get(1).guarded) and projections.get(1).other.guarded and projections.get(1).other.status == IN_PROGRESS and neverBackward)
      .then(publishSettlements)
      .expect(settlements.get(1).published.entry.conclusion == SUCCESS and neverBackward)
      .then(startRead)
      .then(publishRevision)
      .then(answerReadOf(1))
      .then(observe(completed(2, SUCCESS)))
      .then(publishSettlements)
      .expect(settlements.get(1).published.entry == { id: 2, conclusion: FAILURE, unresolved: false } and neverBackward)

  // A shared name with live evidence: App A's run 1 settles failed beside App B's passing run 2,
  // a stale success makes run 1 unresolved so the name's entry is in progress, and the build
  // before writes run 2's completion over that entry at an equal time, dropping `other_runs`.
  // The restore path writes the guarded projection again before a claim; the per-run gate stays.
  run aSharedNameFailureCannotPassAfterABuildBeforeWriteTest =
    init
      .then(advance(1))
      .then(advance(1))
      .then(changeConclusion(1))
      .then(secondApp)
      .then(advance(2))
      .then(advance(2))
      .then(recreate(completed(1, FAILURE)))
      .then(observe(completed(2, SUCCESS)))
      .then(publishSettlements)
      .expect(settlements.get(1).published.entry == { id: 2, conclusion: FAILURE, unresolved: false } and neverBackward)
      .then(publishRevision)
      .then(observe(completed(1, SUCCESS)))
      .expect(record.runs.get(1).unresolved and projections.get(1).status == IN_PROGRESS and neverBackward)
      .then(legacyWrite(1, completed(2, SUCCESS)))
      .expect(projections.get(1).legacy and projections.get(1).status == COMPLETED and neverBackward)
      .then(publishSettlements)
      .expect(neverBackward and passNeverHidesEvidence and seq == 3 and not(projections.get(1).legacy)
        and projections.get(1).status == IN_PROGRESS and settlements.get(1).published.generation == 2)

  // The PR record is derived, not legacy. A bare answer adds App A's failure beside App B's
  // completed pass without writing the PR. Restore must happen before a claim or a publication.
  run aBareAnswerAddingAnotherAppsFailureRestoresADerivedRecordTest =
    init
      .then(advance(1))
      .then(advance(1))
      .then(changeConclusion(1))
      .then(secondApp)
      .then(advance(2))
      .then(advance(2))
      .then(recreate(completed(2, SUCCESS)))
      .expect(not(projections.get(1).legacy) and projections.get(1).other == NO_PROJECTED
        and projections.get(1).conclusion == SUCCESS and settlements.get(1).generation == 1)
      .then(startRead)
      .then(answerReadOf(1))
      .expect(record.runs.get(1).conclusion == FAILURE and projections.get(1).other == NO_PROJECTED
        and not(projections.get(1).legacy) and seq == 2 and settlements.get(1).generation == 1)
      .then(publishSettlements)
      .expect(passNeverHidesEvidence)
      .expect(neverBackward and passNeverHidesEvidence and seq == 2
        and projections.get(1).other.conclusion == FAILURE and settlements.get(1).generation == 2
        and settlements.get(1).published.generation == 0)
      .then(publishSettlements)
      .expect(neverBackward and passNeverHidesEvidence and settlements.get(1).published.generation == 2
        and settlements.get(1).published.entry == { id: 2, conclusion: FAILURE, unresolved: false })

  // A legacy write drops another App's resolved failure. Rank alone cannot see this missing group:
  // the emission-time property must judge the whole name against the live evidence.
  run aSharedNameResolvedFailureCannotBeHiddenByALegacyWriteTest =
    init
      .then(advance(1))
      .then(advance(1))
      .then(changeConclusion(1))
      .then(secondApp)
      .then(advance(2))
      .then(recreate(completed(1, FAILURE)))
      .then(observe({ id: 2, status: IN_PROGRESS, conclusion: NONE }))
      .then(advance(2))
      .then(startRead)
      .then(publishRevision)
      .then(answerReadOf(1))
      .then(legacyWrite(1, completed(2, SUCCESS)))
      .expect(projections.get(1).legacy and projections.get(1).other == NO_PROJECTED
        and record.runs.get(1).conclusion == FAILURE and not(record.runs.get(1).unresolved))
      .then(publishSettlements)
      .expect(seq == 3 and projections.get(1).other.conclusion == FAILURE
        and settlements.get(1).published.generation == 0 and passNeverHidesEvidence)
      .then(publishSettlements)
      .expect(neverBackward and passNeverHidesEvidence
        and settlements.get(1).published.entry == { id: 2, conclusion: FAILURE, unresolved: false })

  // A live queued source is displayed in progress while guarded. Re-importing that mask must not
  // fabricate progress that would make the covering queued read look older.
  run aMaskedDisplayDoesNotAdvanceAKnownQueuedSourceTest =
    init
      .then(legacyWrite(1, QUEUED_1))
      .then(startRead)
      .then(recreate(QUEUED_1))
      .expect(record.runs.get(1).status == QUEUED and record.runs.get(1).guard == 1
        and projections.get(1).status == IN_PROGRESS and projections.get(1).guarded)
      .then(answerReadOf(1))
      .expect(seq == 2 and record.runs.get(1).status == QUEUED and record.runs.get(1).guard == 1
        and record.runs.get(1).imported == NO_IMPORT and record.readAsked and neverBackward)
      .then(observe(QUEUED_1))
      .expect(seq == 2 and record.runs.get(1).status == QUEUED and record.runs.get(1).imported == NO_IMPORT
        and projections.get(1).guarded and record.readAsked and neverBackward)
      .then(startRead)
      .then(publishRevision)
      .then(answerReadOf(2))
      .expect(seq == 3 and record.runs.get(1).status == QUEUED and record.runs.get(1).guard == 0
        and record.complete and not(record.readAsked) and neverBackward and passNeverHidesEvidence)

  // An actual legacy in-progress entry is not a masked placeholder. Keep its reported progress
  // as a separate pending display until genuine source input confirms it, without losing queued.
  run aLegacyProgressEntryIsNotMistakenForAMaskTest =
    init
      .then(recreate(QUEUED_1))
      .then(advance(1))
      .then(legacyWrite(1, { id: 1, status: IN_PROGRESS, conclusion: NONE }))
      .then(observe(QUEUED_1))
      .expect(seq == 2 and record.runs.get(1).status == QUEUED
        and displayed(record.runs.get(1)).status == IN_PROGRESS and not(projections.get(1).guarded)
        and text(record).runs.get(1).status == QUEUED and record.readAsked and neverBackward)
      .then(publishRevision)
      .then(observe({ id: 1, status: IN_PROGRESS, conclusion: NONE }))
      .expect(seq == 3 and record.runs.get(1).status == IN_PROGRESS
        and record.runs.get(1).imported == NO_IMPORT and neverBackward)
      .then(observe({ id: 1, status: IN_PROGRESS, conclusion: NONE }))
      .expect(seq == 3 and neverBackward and passNeverHidesEvidence)

  // Only a masked PR entry survives expiry. It imports no genuine source status and no invented
  // in-progress state: a held queued lower bound is omitted from revisions until the read returns.
  run aMaskedEntryAloneAfterExpiryWaitsForAQueuedAnswerTest =
    init
      .then(legacyWrite(1, QUEUED_1))
      .then(recreate(QUEUED_1))
      .then(startRead)
      .then(expire)
      .then(answerUnreadableOf(1))
      .expect(seq == 2 and record.runs.get(1).status == ABSENT
        and record.runs.get(1).imported.state == { status: QUEUED, conclusion: NONE }
        and text(record).runs.get(1).status == ABSENT and text(record).named == 0
        and record.runs.get(1).guard == 2 and projections.get(1).status == IN_PROGRESS
        and record.readAsked and not(record.complete) and neverBackward)
      .then(startRead)
      .then(answerReadOf(2))
      .expect(seq == 3 and record.runs.get(1).status == QUEUED and record.runs.get(1).imported == NO_IMPORT
        and record.runs.get(1).guard == 0 and record.complete and not(record.readAsked)
        and neverBackward and passNeverHidesEvidence)

  // The highest-id primary entry is masked only by another App's marker. It too imports an
  // unknown queued lower bound, never the raw in-progress placeholder or genuine progress.
  run aSharedNameMaskImportsNoSourceProgressTest =
    init
      .then(advance(1))
      .then(advance(1))
      .then(changeConclusion(1))
      .then(secondApp)
      .then(advance(2))
      .then(advance(2))
      .then(recreate(completed(1, FAILURE)))
      .then(observe(completed(2, SUCCESS)))
      .then(publishRevision)
      .then(observe(completed(1, SUCCESS)))
      .then(startRead)
      .expect(not(projections.get(1).guarded) and projections.get(1).other.guarded)
      .then(expire)
      .then(answerUnreadableOf(1))
      .expect(seq == 4 and record.named == 2 and text(record).named == 0
        and IDS.forall(id => record.runs.get(id).status == ABSENT
          and record.runs.get(id).imported.state == { status: QUEUED, conclusion: NONE })
        and record.runs.get(1).guard == 4 and record.runs.get(2).guard == 0
        and neverBackward and passNeverHidesEvidence)

  // A sparse legacy completion arrives after a revision carried the genuine queued source.
  // Keep that source in the next revision; the imported completion remains separate uncertainty.
  run aPublishedSourceRunSurvivesALaterImportedDisplayTest =
    init
      .then(recreate(QUEUED_1))
      .then(publishRevision)
      .expect(sender.published.seq == 1 and sender.published.text.runs.get(1).status == QUEUED)
      .then(advance(1))
      .then(advance(1))
      .then(legacyWrite(1, completed(1, SUCCESS)))
      .then(observe(QUEUED_1))
      .expect(seq == 2 and record.runs.get(1).status == QUEUED
        and record.runs.get(1).imported.state == { status: COMPLETED, conclusion: SUCCESS }
        and sender.owed[0].text.runs.get(1).status == QUEUED and neverBackward)
      .then(publishRevision)
      .expect(sender.published.seq == 2 and sender.published.text.runs.get(1).status == QUEUED)
      .then(observe(completed(1, SUCCESS)))
      .expect(seq == 3 and record.runs.get(1).status == COMPLETED
        and record.runs.get(1).imported == NO_IMPORT
        and sender.owed[0].text.runs.get(1).status == COMPLETED and neverBackward)
      .then(observe(completed(1, SUCCESS)))
      .expect(seq == 3 and neverBackward and passNeverHidesEvidence)

  // A new imported run is omitted from revisions. Its first full source confirmation commits
  // exactly one version even at the same visible status; duplicate confirmations commit none.
  run aSourceConfirmationCommitsOneVersionTest =
    init
      .then(recreate(QUEUED_1))
      .then(advance(1))
      .then(advance(1))
      .then(rerun)
      .then(advance(2))
      .then(advance(2))
      .then(legacyWrite(1, completed(2, SUCCESS)))
      .then(publishSettlements)
      .expect(seq == 2 and record.runs.get(2).status == ABSENT
        and displayed(record.runs.get(2)).status == COMPLETED
        and sender.owed[1].text.runs.get(2).status == ABSENT
        and sender.owed[1].text.runs.get(1).status == QUEUED and neverBackward)
      .then(publishRevision)
      .then(observe(completed(2, SUCCESS)))
      .expect(seq == 3 and record.runs.get(2).status == COMPLETED
        and record.runs.get(2).imported == NO_IMPORT
        and sender.owed[1].text.runs.get(2).status == COMPLETED)
      .then(observe(completed(2, SUCCESS)))
      .expect(seq == 3 and neverBackward and passNeverHidesEvidence)

  // Active evidence: the build before publishes run 2's pass alone at generation 2. Restoring
  // the missing failure changes groups once, so this build publishes exactly prior + 1.
  run anActiveEvidenceRestoreAdvancesOneGenerationTest =
    init
      .then(advance(1))
      .then(advance(1))
      .then(changeConclusion(1))
      .then(secondApp)
      .then(advance(2))
      .then(advance(2))
      .then(recreate(completed(1, FAILURE)))
      .then(observe(completed(2, SUCCESS)))
      .then(legacyObserve(1))
      .expect(legacySettlements.get(1).generation == 2 and settlements.get(1).generation == 2)
      .then(observe(completed(2, SUCCESS)))
      .expect(seq == 2 and settlements.get(1).generation == 3 and projections.get(1).other.conclusion == FAILURE)
      .then(observe(completed(2, SUCCESS)))
      .expect(seq == 2 and settlements.get(1).generation == 3)
      .then(publishSettlements)
      .expect(settlements.get(1).published.generation == legacySettlements.get(1).generation + 1
        and settlements.get(1).published.entry.conclusion == FAILURE and neverBackward and passNeverHidesEvidence)

  // No active evidence: the build before published generation 2. Guard entry is exactly prior + 1;
  // repeated guarded writes and a bare answer leave it there; release is exactly prior + 2.
  run aNoEvidenceGuardAndReleaseAdvanceTwoGenerationsTest =
    init
      .then(advance(1))
      .then(advance(1))
      .then(changeConclusion(1))
      .then(secondApp)
      .then(advance(2))
      .then(advance(2))
      .then(legacyWrite(1, completed(1, FAILURE)))
      .then(legacyWrite(1, completed(2, SUCCESS)))
      .then(legacyObserve(1))
      .expect(legacySettlements.get(1).generation == 2 and not(record.present))
      .then(recreate(completed(2, SUCCESS)))
      .expect(seq == 1 and settlements.get(1).generation == 3
        and record.runs.get(2).guard == 1 and projections.get(1).status == IN_PROGRESS)
      .then(observe(completed(2, SUCCESS)))
      .expect(seq == 1 and settlements.get(1).generation == 3)
      .then(startRead)
      .then(answerReadOf(1))
      .expect(seq == 2 and settlements.get(1).generation == 3 and record.runs.get(2).guard == 0)
      .then(observe(completed(2, SUCCESS)))
      .expect(seq == 2 and settlements.get(1).generation == 4)
      .then(observe(completed(2, SUCCESS)))
      .expect(seq == 2 and settlements.get(1).generation == 4)
      .then(publishSettlements)
      .expect(settlements.get(1).published.generation == legacySettlements.get(1).generation + 2
        and settlements.get(1).published.entry.conclusion == FAILURE and neverBackward and passNeverHidesEvidence)
}
