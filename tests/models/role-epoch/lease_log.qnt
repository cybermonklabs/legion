// The lease bucket of one role, its mailbox, the parties outside Envoy and the history that the
// lease properties read. Every lease concern reads and writes these variables, and later corpora
// add their keys and steps over them.
module lease_log {
  import role_epoch.* from "./role_epoch"

  // The role whose claims move to the lease.
  pure val LEASE_ROLE = "r1"
  pure val PROJECTS = Set("a", "b")
  // The order of the projects' names, which the service's sorted reads follow.
  pure val PROJECT_RANK: str -> int = Map("a" -> 1, "b" -> 2)
  pure val LEASE_SESSIONS = Set("s1", "s2")
  pure val LEASE_PROCESS = "p1"
  // The projects that each session's token sees.
  pure val SEES: str -> Set[str] = Map("s1" -> Set("a", "b"), "s2" -> Set("a"))
  // The native attempt ids, in the order a host uses them.
  pure val ATTEMPTS = ["x1", "x2", "x3"]
  // The highest mailbox sequence, which keeps the state space finite.
  pure val MAX_SEQ = 10
  // The counts that the lease has in one generation: in generation g they start at g * COUNTS. Each change
  // of the holder is a step of its own, so no trace of 40 steps uses them up. The code has 2^24.
  pure val COUNTS = 100

  // The latest input-claim owner O of a project: its attempt, session and sequence.
  type Owner = { attempt: str, session: str, seq: int }
  // Who refused a copy: the holder and the epoch pair it refused under, or none ("").
  type Refuser = { holder: str, pair: Pair }
  // A project's pending decision: kind "expired", "lost" or "refused" ("" when empty), the
  // publication and sequence it names, the frozen read state, the nonce of its notice id, whether
  // its marker (or dead-letter record) and its sender notice are stored, which the mailbox shows and
  // the lease does not record, and who refused the copy.
  type Slot = { kind: str, seq: int, pub: int, readState: str, nonce: int, marker: bool, notice: bool, by: Refuser }
  // A retention range (from, through] of one stream history.
  type Range = { from: int, through: int, history: int }
  // A retention descriptor and its range identity ("through" 0 when the project has none).
  type Descriptor = { from: int, through: int, identity: Range }
  // A project's state on the lease: handled position, expiry floor, E, K, O, pending slot and
  // retention descriptor.
  type Project = { handled: int, floor: int, exposed: int, uncertain: int, owner: Owner, slot: Slot, range: Descriptor }
  // An Activating record: its activation id, phase "prepared" or "quiesced", the legacy-base
  // reference that quiescence read, and whether its deadline passed.
  type Activation = { id: int, phase: str, base: RoleRecord, expired: bool }
  // The lease key of the current generation: state "absent", "activating" or "active", holder
  // session and process ("" when vacant), epoch pair, projects, adapter side and SideSeq, hand-back
  // mark, legacy conservatism, whether the pending boundary records the exposure gate closed, its
  // captured L, the Activating record and the key's revision.
  type Lease = {
    state: str,
    holder: str,
    process: str,
    pair: Pair,
    projects: str -> Project,
    side: str,
    sideSeq: int,
    marked: bool,
    conservative: bool,
    gated: bool,
    boundary: int,
    activation: Activation,
    rev: int,
  }
  // A place in the mailbox's stored order: a sequence, or the tail at the time of another store's
  // write, and the stream history that held it.
  type Position = { seq: int, history: int }
  // A send's admission record: project, the mailbox sequence and history that its decision names,
  // which are its copy's until a recovery moves them to a lost marker, the copy's own position, the
  // generation that admitted it, its state, whether a lossy recovery left its read state unknown,
  // whether its sender was answered, whether its decision still owes a write, which a pass makes
  // through its project's slot, and whether the record is ended, which a lossy recovery leaves as it
  // is. The state is "accepting" until the send is completed from its stored copy, then "open", then
  // the kind of its decision. bound marks a record that never named its own copy: a recovery found
  // the decision of an accepting record whose copy was gone, and its place is the marker alone.
  // origin is what decided a loss, "old_record" or "recovery", and "" for every other state. rebuilt
  // marks a record that the running recovery made from its copy's wrapper: whether its sender was answered
  // is unknown, so it counts as answered from the recovery's end.
  type Record = {
    project: str, seq: int, history: int, original: Position, generation: int, state: str, uncertain: bool, answered: bool, owed: bool, ended: bool, bound: bool, origin: str, rebuilt: bool,
  }
  // A stamp value: kind "none", "moving" (with its generation) or "serving" (with its generation
  // and the nonce of the attempt that put it).
  type Stamp = { kind: str, gen: int, nonce: int }
  // The keys of one generation in the bucket: whether its lease key and complete key are present,
  // the answered writes it holds, and the revision its lease key had when a move copied past it.
  type Keys = { lease: bool, complete: bool, writes: Set[int], rev: int }
  // The lease bucket's records and generation keys, its stamp and the sequence that the stamp's last
  // put took, the last sequence of its stream (which a restore rolls back), the counters of nonces
  // and publication ids, the publications whose records were purged, whose keys show it, those whose
  // record a move left in an earlier generation, where it answers for 72 hours after its first answer, and
  // those whose left record is silent since: it answers no retry, and only a recovery still reads it.
  type Bucket = { purged: Set[int], left: Set[int], silent: Set[int], records: int -> Record, generations: int -> Keys, stamp: Stamp, stampRev: int, seq: int, nonce: int, pubs: int }
  // A stored message on the role's mailbox subject: kind "data" (a copy), "marker" (an expiry
  // gap marker), "bound" (a current-history lost marker under an expiry's own id) or "loss" (one
  // under the id of a loss or of a refusal whose copy is gone), with its project and publication, its
  // age (0 fresh, 1 past its fixed deadline, 2 more than 72 hours past it, 3 eligible beyond the
  // compaction lag), its TTL, whether it is still stored, whether its index key exists, the
  // sequence a loss marker's GapDigest uses, and the stream history that stored it, which a restore
  // keeps.
  type Entry = { kind: str, project: str, pub: int, age: int, ttl: str, present: bool, indexed: bool, gapSeq: int, history: int }
  // A sender notice, with the place of the send's own copy that it states, or NOWHERE.
  type Notice = { pub: int, nonce: int, reason: str, readState: str, original: Position }
  // A refusal's dead-letter record, which names the refused copy itself and who refused it.
  type DeadLetter = { pub: int, seq: int, history: int, by: Refuser }
  // The role's mailbox subject: its stream history, the tail that history started from (0 for the
  // first, the recovered tail after a restore), its tail, its messages, and the sender notices
  // and dead-letter records.
  type Mailbox = { history: int, base: int, tail: int, entries: int -> Entry, notices: Set[Notice], deadLetters: Set[DeadLetter] }
  // A copy under a forward's message id on the holder's agent subject: the forward whose id it has,
  // and whether it is that forward's own copy or another writer's.
  type Frame = { id: int, own: bool }
  // What a move decided for an open forward: the copy that settles it, and the reading at which the
  // move saw that this copy is another writer's, 0 for the forward's own.
  type Moved = { frame: int, seen: int }
  // A forwarded send: its id form, "legacy" or "prefixed", its state, "accepting" or "stored", the
  // copy that it settled on (0 before) and the move's decision for it.
  type ForwardSend = { form: str, state: str, frame: int, moved: Moved }
  // The generation's forward record: whether the trace starts it, the barrier as the reading of the
  // step that set it, the count of outstanding legacy-form forwards, and whether the generation took
  // the prefixed id form. turn is the reading that each forward step raises. observed is history:
  // the forwards and the readings at which a writer or a move saw another writer's copy.
  type Forward = {
    started: bool, turn: int, barrier: int, count: int, switched: bool, sends: int -> ForwardSend, frames: int -> Frame,
    observed: Set[{ pub: int, at: int }],
  }
  // The generation object outside the bucket.
  type GenObject = { generation: int, state: str, from: int, stamp: Stamp }
  // A copy of the lease bucket that a restore brings back, with the decisions it holds.
  type Snapshot = { lease: Lease, bucket: Bucket, decisions: Set[Decision] }
  // A native attempt with its immutable binding: owner session, the pair it claimed under,
  // publication, sequence, project, and state "authorized", "admitted", "ended" (it cannot
  // commit) or "stopped" (a local stop, which leaves its admission unknown).
  type Attempt = { session: str, pair: Pair, pub: int, seq: int, project: str, state: str }
  type Delivery = { pub: int, project: str, kind: str }
  // What the holder's host received, in order, and the retention range identities it accepted.
  type Host = { position: str -> int, log: List[Delivery], ranges: Set[Range] }
  // The parties outside the lease bucket: the generation object, its token (each write of the
  // object takes a new one, never given twice) and every value it held, the bucket snapshot,
  // native attempts, the legacy exposure gate and what legacy paths showed, the listener's legacy
  // gate for the role, which outside event the trace had ("rollback" of the object or "loss" of
  // the bucket, which the protocol excludes together), and the host.
  type World = {
    object: GenObject,
    token: int,
    objects: Set[GenObject],
    snapshot: Snapshot,
    attempts: str -> Attempt,
    gate: str,
    exposed: Set[int],
    listener: str,
    outside: str,
    host: Host,
  }
  // A decision on one publication of a project: "handled", "cancelled", "expired", "lost" or
  // "refused", which names who refused it.
  type Decision = { pub: int, project: str, kind: str, readState: str, nonce: int, by: Refuser }
  type Answer = { seq: int, history: int, generation: int, project: str }
  // The history the properties read: every decision (and those whose lease state a lossy
  // recovery erased or a new send under the same id ended, and those made before the current stream
  // history), every epoch pair the
  // lease granted, the answers senders hold, the writes answered to their callers, and the pages
  // a prefix continuation scanned against the pages its prefix spans.
  type Ledger = {
    decisions: Set[Decision],
    erased: Set[Decision],
    older: Set[Decision],
    pairs: List[Pair],
    answers: int -> Answer,
    answered: Set[int],
    pages: int,
    span: int,
  }
  // The last lease action and what it answered, with the facts its properties compare: the
  // caller and its pair, the holder and pair it decided against, the project, sequence and
  // publication, the generation, the handled position before and after, the position that a receipt's
  // success names, and four flags: whether a receipt earned delivery credit, whether the copy was
  // decided, covered by committed expiry, and whether the request was otherwise valid.
  // It names each argument of the action that those facts leave out: the native attempt, the proof
  // of a cancellation, the move helper and the value an outside writer puts back in the object.
  // refused marks a step that a schedule asks for and the model refuses, so the state stays: result
  // is then the answer that the step would give.
  type Outcome = {
    name: str,
    result: str,
    who: str,
    pair: Pair,
    holder: str,
    leasePair: Pair,
    project: str,
    seq: int,
    pub: int,
    generation: int,
    before: int,
    after: int,
    position: int,
    credit: bool,
    decided: bool,
    covered: bool,
    valid: bool,
    attempt: str,
    proof: str,
    helper: int,
    copy: GenObject,
    refused: bool,
  }

  var lease: Lease
  var bucket: Bucket
  var mailbox: Mailbox
  var world: World
  var ledger: Ledger
  var outcome: Outcome
  var forward: Forward

  pure val NOWHERE: Position = { seq: 0, history: 0 }
  pure val NOT_MOVED: Moved = { frame: 0, seen: 0 }
  pure val NO_FORWARD: Forward = { started: false, turn: 0, barrier: 0, count: 0, switched: false, sends: Map(), frames: Map(), observed: Set() }
  pure val NO_OWNER: Owner = { attempt: "", session: "", seq: 0 }
  pure val NOBODY: Refuser = { holder: "", pair: NO_PAIR }
  pure val EMPTY_SLOT: Slot = { kind: "", seq: 0, pub: 0, readState: "", nonce: 0, marker: false, notice: false, by: NOBODY }
  pure val NO_RANGE: Range = { from: 0, through: 0, history: 0 }
  pure val NO_DESCRIPTOR: Descriptor = { from: 0, through: 0, identity: NO_RANGE }
  pure val FRESH_PROJECT: Project = {
    handled: 0, floor: 0, exposed: 0, uncertain: 0, owner: NO_OWNER, slot: EMPTY_SLOT, range: NO_DESCRIPTOR,
  }
  pure val NO_ACTIVATION: Activation = { id: 0, phase: "", base: NOTHING, expired: false }
  pure val NO_STAMP: Stamp = { kind: "none", gen: 0, nonce: 0 }
  pure val NO_ANSWER: Answer = { seq: 0, history: 0, generation: 0, project: "" }
  pure val NO_OBJECT: GenObject = { generation: 0, state: "", from: 0, stamp: NO_STAMP }
  pure val NO_OUTCOME: Outcome = {
    name: "", result: "", who: "", pair: NO_PAIR, holder: "", leasePair: NO_PAIR, project: "", seq: 0, pub: 0,
    generation: 0, before: 0, after: 0, position: 0, credit: false, decided: false, covered: false, valid: false,
    attempt: "", proof: "", helper: 0, copy: NO_OBJECT, refused: false,
  }

  // The pair of the lease as generation g takes it in: a new one, the one that a move commits, and each one
  // carried over from an earlier generation, also where its holder stays.
  pure def firstPair(g: int, occupied: bool): Pair = { generation: g, count: g * COUNTS + (if (occupied) 1 else 0) }

  pure def max2(a: int, b: int): int = if (a > b) a else b
  pure def minOf(s: Set[int]): int = s.fold(MAX_SEQ + 1, (lowest, e) => if (e < lowest) e else lowest)

  pure def activeLease(holder: str, pair: Pair): Lease = {
    state: "active",
    holder: holder,
    process: if (holder == "") "" else LEASE_PROCESS,
    pair: pair,
    projects: PROJECTS.mapBy(_ => FRESH_PROJECT),
    side: "service",
    sideSeq: 0,
    marked: false,
    conservative: false,
    gated: false,
    boundary: 0,
    activation: NO_ACTIVATION,
    rev: 1,
  }
  pure val ABSENT_LEASE: Lease = { ...activeLease("", NO_PAIR), state: "absent", rev: 0 }
  // The vacant lease that a recovery rebuilds at generation g for a role whose streams prove an
  // earlier lease: on the listener side, legacy conservative, with zero project states.
  pure def recoveredLease(g: int): Lease = { ...activeLease("", firstPair(g, false)), side: "listener", conservative: true }
  // The lease l as generation g takes it over.
  pure def takenOver(l: Lease, g: int): Lease = { ...l, pair: firstPair(g, l.holder != "") }

  pure def covers(d: Descriptor, s: int): bool = d.through > 0 and d.from < s and s <= d.through
  // Committed expiry covers s: the floor, the descriptor or a pending expiry or loss decision.
  pure def expiryCovers(pr: Project, s: int): bool =
    s <= pr.floor or covers(pr.range, s) or (pr.slot.seq == s and (pr.slot.kind == "expired" or pr.slot.kind == "lost"))
  pure def hasEntry(m: Mailbox, s: int): bool = m.entries.keys().contains(s)
  pure def isData(m: Mailbox, s: int): bool = hasEntry(m, s) and m.entries.get(s).kind == "data"
  pure def dataOf(m: Mailbox, p: str): Set[int] = m.entries.keys().filter(s => isData(m, s) and m.entries.get(s).project == p)
  pure def presentData(m: Mailbox, p: str): Set[int] = dataOf(m, p).filter(s => m.entries.get(s).present)
  // What an earlier lease leaves in the streams once the bucket is lost: a data copy, an expiry's
  // marker or a dead letter that names the lease's holder. A loss's marker proves none, since a send
  // of a role with no lease leaves one too.
  pure def leaseEvidence(m: Mailbox): bool =
    m.entries.keys().exists(s => m.entries.get(s).present and m.entries.get(s).kind != "loss") or m.deadLetters.exists(x => x.by != NOBODY)
  // The sequence of a publication's copy in the current history, or 0.
  pure def seqOf(m: Mailbox, pub: int): int = maxOf(m.entries.keys().filter(s => isData(m, s) and m.entries.get(s).pub == pub))
  // The entry kinds that lie under the marker id of a decision of kind.
  pure def markerKinds(kind: str): Set[str] = if (kind == "expired") Set("marker", "bound") else Set("loss")
  // p is at or after q in stored order. A restored history keeps its older messages' positions and
  // stores new ones above them.
  pure def notBefore(p: Position, q: Position): bool = p.history > q.history or (p.history == q.history and p.seq >= q.seq)
  // The stored markers under the id of a decision of kind on pub that are no older than the send
  // whose copy lay at original: a publication id serves another send once a recovery lost the one
  // before it.
  pure def markersOf(m: Mailbox, pub: int, kind: str, original: Position): Set[int] = m.entries.keys().filter(s => {
    val e = m.entries.get(s)
    all { e.present, e.pub == pub, markerKinds(kind).contains(e.kind), notBefore({ seq: s, history: e.history }, original) }
  })
  // A marker under the id of a decision of kind on pub is stored, of this send or of an earlier one:
  // the stream answers another one under that id as its duplicate.
  pure def markedAs(m: Mailbox, pub: int, kind: str): bool = markersOf(m, pub, kind, NOWHERE) != Set()
  // The sender notices of pub that state the copy at original. A notice that states another copy, or
  // none, is of no known send.
  pure def noticesOf(m: Mailbox, pub: int, original: Position): Set[Notice] = m.notices.filter(n => n.pub == pub and n.original == original and original != NOWHERE)
  // The place of pub's own copy, or NOWHERE where the bucket holds no record that names it.
  pure def originalOf(b: Bucket, pub: int): Position = if (b.records.keys().contains(pub) and not(b.records.get(pub).bound)) b.records.get(pub).original else NOWHERE
  // The dead-letter records of pub's copy that lay at original: one at most.
  pure def deadLettersOf(m: Mailbox, pub: int, original: Position): Set[DeadLetter] =
    m.deadLetters.filter(x => x.pub == pub and x.seq == original.seq and x.history == original.history)
  // The last stored record of project p's role mailbox subject: the anchor that compaction keeps.
  pure def anchor(m: Mailbox, p: str): int = maxOf(m.entries.keys().filter(s => m.entries.get(s).project == p and m.entries.get(s).present))
  pure def handledOf(l: Lease, p: str): int = if (PROJECTS.contains(p)) l.projects.get(p).handled else 0
  // The lease's own value written again, so a write that was decided on an older read of it loses.
  pure def rewritten(l: Lease): Lease = { ...l, rev: l.rev + 1 }
  pure def setProject(l: Lease, p: str, pr: Project): Lease = { ...l, projects: l.projects.set(p, pr), rev: l.rev + 1 }
  // The lease once the mailbox stores what p's pending slot waits for, which writes no lease key.
  pure def slotSeen(l: Lease, p: str, sl: Slot): Lease = { ...l, projects: l.projects.setBy(p, pr => { ...pr, slot: sl }) }
  // What the lease key itself holds of a project's state.
  pure def written(pr: Project): Project = { ...pr, slot: { ...pr.slot, marker: false, notice: false } }
  pure def keyGenerations(b: Bucket): Set[int] = b.generations.keys()
  pure def keysOf(b: Bucket, g: int): Keys =
    if (b.generations.keys().contains(g)) b.generations.get(g) else { lease: false, complete: false, writes: Set(), rev: 0 }
  pure def recordUncertain(b: Bucket, pub: int): bool = b.records.keys().contains(pub) and b.records.get(pub).uncertain
  // The send of pub is not completed yet: its copy may be stored, and no answer reached its sender.
  pure def accepting(b: Bucket, pub: int): bool = b.records.keys().contains(pub) and b.records.get(pub).state == "accepting"
  // The record of pub once a decision of kind is made on it. A receipt's or a cancellation's ends it at
  // once, and an expiry's, a loss's or a refusal's with the clear of its slot. A record that owes the
  // decision of an earlier copy under the same id keeps it.
  pure def recordDecided(b: Bucket, pub: int, kind: str): Bucket =
    if (b.records.keys().contains(pub)) { ...b, records: b.records.setBy(pub, r => if (r.owed) r else { ...r, state: kind, ended: Set("handled", "cancelled").contains(kind) }) } else b
  // The record of pub once its decision names the message at place.
  pure def recordPlacedAt(b: Bucket, pub: int, place: Position): Bucket =
    if (b.records.keys().contains(pub)) { ...b, records: b.records.setBy(pub, r => { ...r, seq: place.seq, history: place.history }) } else b
  // The record of pub once its decision owes nothing.
  pure def recordSettled(b: Bucket, pub: int, kind: str): Bucket =
    if (b.records.keys().contains(pub)) { ...b, records: b.records.setBy(pub, r => if (r.state == kind) { ...r, owed: false, ended: true } else r) } else b
  // A move to lease l's generation takes along each record that is not finished, that owes a write, that
  // was not answered yet or that a pending decision names. It leaves every other one behind, and one that
  // was silent stays so.
  pure def leftBehind(b: Bucket, l: Lease): Bucket = {
    val ones = b.records.keys().filter(pub => {
      val r = b.records.get(pub)
      r.ended and r.answered and not(r.owed) and PROJECTS.forall(p => l.projects.get(p).slot.pub != pub)
    })
    { ...b, left: ones.exclude(b.silent), silent: b.silent.intersect(ones) }
  }
  // The bucket once 72 hours passed.
  pure def windowPassed(b: Bucket): Bucket = { ...b, left: Set(), silent: b.silent.union(b.left) }
  // The bucket once the record of pub is one of the generation that serves.
  pure def heard(b: Bucket, pub: int): Bucket = { ...b, left: b.left.exclude(Set(pub)), silent: b.silent.exclude(Set(pub)) }
  // The kind of the owed decision that a record holds of the copy at s, or "".
  pure def owedKind(b: Bucket, m: Mailbox, s: int): str = {
    val pub = if (isData(m, s)) m.entries.get(s).pub else 0
    if (b.records.keys().contains(pub) and b.records.get(pub).owed and b.records.get(pub).seq == s) b.records.get(pub).state else ""
  }
  pure def decision(pub: int, p: str, kind: str, readState: str, nonce: int): Decision =
    { pub: pub, project: p, kind: kind, readState: readState, nonce: nonce, by: NOBODY }
  // The ledger with decision d; one equal to a decision a lossy recovery erased is live again.
  pure def decidedAs(g: Ledger, d: Decision): Ledger = { ...g, decisions: g.decisions.union(Set(d)), erased: g.erased.exclude(Set(d)) }
  pure def decide(g: Ledger, pub: int, p: str, kind: str, readState: str, nonce: int): Ledger =
    decidedAs(g, decision(pub, p, kind, readState, nonce))
  pure def liveDecisions(g: Ledger): Set[Decision] = g.decisions.exclude(g.erased)
  pure def decidedPub(g: Ledger, pub: int): bool = liveDecisions(g).exists(d => d.pub == pub)
  // The live decision on pub, or one of no kind.
  pure def decisionOn(g: Ledger, pub: int): Decision =
    liveDecisions(g).filter(d => d.pub == pub).fold(decision(pub, "", "", "", 0), (_, d) => d)
  pure def outcomeOf(name: str, result: str, l: Lease): Outcome =
    { ...NO_OUTCOME, name: name, result: result, holder: l.holder, leasePair: l.pair, generation: l.pair.generation }
  pure def copyEntry(p: str, pub: int, age: int): Entry =
    { kind: "data", project: p, pub: pub, age: age, ttl: "never", present: true, indexed: true, gapSeq: 0, history: 1 }
  pure def markerEntry(p: str, pub: int, kind: str, gapSeq: int, history: int): Entry =
    { kind: kind, project: p, pub: pub, age: 0, ttl: "never", present: true, indexed: true, gapSeq: gapSeq, history: history }
  pure def openRecord(p: str, s: int, history: int): Record =
    { project: p, seq: s, history: history, original: { seq: s, history: history }, generation: 1, state: "open", uncertain: false, answered: false, owed: false, ended: false, bound: false, origin: "", rebuilt: false }
}
