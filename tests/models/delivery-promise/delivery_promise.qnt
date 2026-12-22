// The delivery promise of Envoy's native delivery. README.md says what the model covers, what it
// leaves out, and the fairness, retention and message-id assumptions its properties rest on.
module promise {
  // ------------------------------------------------------------------ names and bounds

  // O and N are two contexts of session s1: N is the wider context a change of scope moves s1
  // to. R is the one context of session s2.
  pure val CONTEXTS = Set("O", "N", "R")
  // The order in which fan-out writes the mailbox messages of one source.
  pure val COPY_ORDER = ["O", "N", "R"]
  pure val SESSIONS = Set("s1", "s2")
  pure def sessionOf(c: str): str = if (c == "R") "s2" else "s1"
  // Topic "D" is direct mail to session s1. Topic "G" is a repository topic: the authority in
  // force maps its repository to project P, which R's scope sees. "A" and "B" are plain topics.
  // A client buffers at most WINDOW live frames.
  pure val WINDOW = 1
  // The owner terms: a takeover takes term 2, and a restart takes a term above the owner key's
  // and every fence's, so only the restart profiles reach term 3.
  pure val TERMS = Set(1, 2, 3)
  // Each run starts from one profile: its contexts, its starting state and the environment
  // events it may take (README.md, "Profiles").
  pure val PROFILES = Set(
    "window", "takeover", "move", "restore", "notificationsRestore", "restartRestore", "restartFanoutRestore",
    "authority", "notificationsRestoreAuthority", "absence"
  ).union(SPLITS.keys())
  pure val NEVER = 1000
  // The restored_through of a mailbox stream identity that no restore created: catch-up's tail
  // answer names none for it.
  pure val NO_RESTORE = -1
  // The epoch of the records a run starts after, which its stream leaves out: an epoch before its
  // first record, as the authority profile's set in force comes from a pass stored then.
  pure val BEFORE_RUN = -1

  // ------------------------------------------------------------------ state

  // One record of ENVOY_NOTIFICATIONS at a source position, its list index plus one.
  // kind "msg" carries topic; "follow" ctx and topic; "register" ctx, its accepted topics and rev,
  // the context-records bucket revision of its commit, for which the position it first landed at
  // stands; "retire" ctx and the position of the context record its writer read (named); "pass"
  // is a repository-authority pass record, ok when it names project P as read. term is the
  // fan-out term that wrote it under the copy fence, 0 for a record the catch-up service stores.
  // at is the retention-clock epoch a repository source or a pass record was stored in, which
  // freshness and a later pass's covered epoch read, and 0 on any other record. covered is a
  // pass's covered epoch: the at of ENVOY_NOTIFICATIONS' newest record, which the pass reads before
  // its reads of Cipher (newestAt); 0 on any other record. nid is the identity of
  // ENVOY_NOTIFICATIONS a pass names, read with its covered record (notificationsId). ok, covered
  // and nid are a pass's decided fields, which its copy in ENVOY_CONTROL carries too (decided).
  // pred is a pass's predecessor_seq, its chain field: the sequence of the record before it on the
  // pass subject of the stream that stores it, or 0. On a pass in ENVOY_NOTIFICATIONS, copy is the
  // ENVOY_CONTROL sequence of its own copy and newest that of ENVOY_CONTROL's newest copy when its
  // write was sent, which only the control store's invariants read. lost marks a record a restore
  // of the stream lost: it keeps its position, which names the publication, and no reader finds it.
  type Src = {
    kind: str, ctx: str, topic: str, topics: Set[str], rev: int, named: int, ok: bool, term: int, at: int, covered: int,
    nid: int, pred: int, copy: int, newest: int, lost: bool,
  }
  // One message of ENVOY_MAILBOXES at a mailbox sequence, its list index plus one: a "copy" of
  // the source at src, or a marker: "register" (the registration record at src),
  // "repository_withheld" (the withheld source at src), "stream_replaced" (cover holds the
  // unhandled sources whose record a restore lost together with every copy of them in its
  // session's mailboxes; its first sequence, restored_through + 1 in every mailbox, is left out)
  // or "rebuild_complete" (the rebuild after a restore passed the restore boundary). term is the
  // fan-out term that wrote it under the mailbox fence; at is the epoch a copy was stored in,
  // which expiry reads, and 0 on a marker. nid is the identity of ENVOY_NOTIFICATIONS that fan-out
  // read a repository source under, on its copy or repository_withheld marker, and 0 on any other.
  type Item = { ctx: str, kind: str, src: int, cover: Set[int], term: int, at: int, nid: int, expired: bool }
  // A fence: the term it holds and the stream length when that term installed it.
  type Fence = { term: int, at: int }
  // ENVOY_MAILBOXES under its identity sid. restoredThrough is the restored_through of the
  // restore that created sid, from its recovery record: the restored stream's last sequence, so
  // each message at or below it is one the restore kept. It is NO_RESTORE for an identity that
  // no restore created. Fence publications are represented at boundaries between mailbox items;
  // restoring a prefix keeps the fences at or below that boundary.
  type Mailboxes = { sid: int, restoredThrough: int, fences: List[Fence], items: List[Item] }
  // A fan-out process of one owner term. role: "idle", "acquiring", "active" (in its own
  // belief), "stopped" after a refused write or a restore that rolled back a version its writes
  // name, or "retired" once a restart replaced it. It handles the record at cur in two steps:
  // "copy", then "commit" with the acknowledgement. applied holds the context and authority
  // records it applied; orev is the owner-key revision its state batches are conditional on.
  // fence is the stream length at which it installed its mailbox fence: its writes to
  // ENVOY_MAILBOXES name that fence, and land only while it is the stream's newest.
  type Proc = { role: str, cur: int, step: str, applied: Set[int], orev: int, fence: int }
  type OwnerKey = { term: int, phase: str, rev: int }
  // An activation, takeover's or a restart's: the term it took, the length of ENVOY_NOTIFICATIONS
  // then and the owner-key revision it wrote.
  type Activation = { term: int, at: int, rev: int }
  type Checkpoint = { seq: int, applied: Set[int], term: int, rev: int }
  // The envoy_fanout owner key and checkpoint (one KV stream), lastOwnerRev, the revision of the
  // newest owner-key write (nextOwnerRev says how revisions are numbered); ownerLog,
  // each owner-key write, and cpRevs, the revision of the snapshot at each checkpoint (its
  // commit's, and for checkpoint 0, which no commit stores, the owner key's first write's), which
  // only a restore of envoy_fanout reads, so they are kept only while one can still happen
  // (fanoutRestoreAhead); the copy fences ENVOY_NOTIFICATIONS holds, in the order they were
  // installed; the processes, the source acknowledgement floor, and copied: the sources whose
  // copy step completed, which only ackAfterDurable reads, as it reads cpBefore: the checkpoint seq
  // before a restore of envoy_fanout returned it to an older one, 0 when none. After a restore,
  // rebuildAt is the next source the rebuild copies again and rebuildTo the restore boundary;
  // rebuildTo is 0 when no rebuild runs. contextRecordsThrough is the context-records bucket
  // revision at the restore of ENVOY_NOTIFICATIONS, the stream's length then, or NO_RESTORE.
  // activation is the latest activation, and barredFrom the mailbox position from which its term
  // may store nothing, once a restore returned ENVOY_NOTIFICATIONS or envoy_fanout to a point
  // before it, and NEVER otherwise; only rolledBackOwnerStoresNothing reads them. A restore reads
  // activation, and the property reads its term only until the next activation lifts the bar, so
  // an activation is recorded only while a restore can still happen. control is ENVOY_CONTROL's
  // pass subject: partition 0's pass copies, each at its list index plus one, which stands for its
  // sequence there. passing is the pass the writer of term passing.term holds between its copy and
  // its pass record, NO_SRC when none. witness is catch-up's newest witness on ENVOY_CONTROL, which
  // only witnessOnNewestPass reads: the copy it names, 0 for none, and the length of
  // ENVOY_NOTIFICATIONS when it passed.
  type Fanout = {
    owner: OwnerKey, ownerLog: List[OwnerKey], cp: Checkpoint, cpRevs: int -> int, lastOwnerRev: int,
    copyFences: List[Fence], procs: int -> Proc, acked: int,
    copied: Set[int], cpBefore: int, rebuildAt: int, rebuildTo: int, contextRecordsThrough: int,
    activation: Activation, barredFrom: int, control: List[Src], passing: Src, witness: Witness,
  }
  type Witness = { copy: int, through: int }
  // A context's client and its position record. st: "idle" (not started), "up", "waiting" (its
  // host handler waits), "stopped" (handler stopped by a change of scope) or "off" (session
  // away). sid, mseq, rseq, reg and srcSeq are mailbox_stream_id, mailbox_seq, read_seq, the
  // registration in force's record position and source_seq. restoredThrough is the
  // restored_through that catch-up's tail answer named with sid. reading is a catch-up read in
  // progress, which reports a retention gap when gapFlag. accAt is the epoch of its retention
  // watermark. live holds the mailbox sequences of buffered live frames.
  type Client = {
    st: str, sid: int, restoredThrough: int, mseq: int, rseq: int, reg: int, srcSeq: int,
    reading: bool, gapFlag: bool, accAt: int, offAt: int, live: List[int], streamGaps: int,
  }
  type Env = { profile: str, now: int, budget: str -> int }

  var env: Env
  var stream: List[Src]
  var mailbox: Mailboxes
  var fanout: Fanout
  var clients: str -> Client
  // The outcome of each message for each session: "delivered", or the kind of the explicit gap
  // the session received for it.
  var fate: (str, int) -> str

  // ------------------------------------------------------------------ constructors

  pure val NO_SRC: Src = {
    kind: "", ctx: "", topic: "", topics: Set(), rev: 0, named: 0, ok: false, term: 0, at: 0, covered: 0,
    nid: 0, pred: 0, copy: 0, newest: 0, lost: false,
  }
  pure def msg(topic: str): Src = { ...NO_SRC, kind: "msg", topic: topic }
  pure def follow(c: str, topic: str): Src = { ...NO_SRC, kind: "follow", ctx: c, topic: topic }
  pure def newItem(c: str, kind: str, i: int, cover: Set[int], term: int, at: int): Item =
    { ctx: c, kind: kind, src: i, cover: cover, term: term, at: if (kind == "copy") at else 0, nid: 0, expired: false }
  // A pass's decided fields that the model keeps, which its copy carries too: every field but its
  // chain field, predecessor_seq (sameDecided in store/lead.go).
  pure def decided(s: Src): { ok: bool, covered: int, nid: int } = { ok: s.ok, covered: s.covered, nid: s.nid }
  pure def max2(a: int, b: int): int = if (a > b) a else b
  // The fence of a stream that holds none: no process's writes name it.
  pure val NO_FENCE: Fence = { term: 0, at: -1 }
  pure def newestFence(fs: List[Fence]): Fence = fs.foldl(NO_FENCE, (f, g) => g)
  // Whether each fence's term is above the one before it.
  pure def rising(fs: List[Fence]): bool = fs.indices().forall(a => a == 0 or fs[a - 1].term < fs[a].term)
  pure def min2(a: int, b: int): int = if (a < b) a else b
  pure def markGap(f: (str, int) -> str, s: str, srcs: Set[int], kind: str): (str, int) -> str =
    srcs.fold(f, (g, i) => if (g.keys().contains((s, i))) g else g.put((s, i), kind))

  pure val IDLE: Client = {
    st: "idle", sid: 1, restoredThrough: NO_RESTORE, mseq: 0, rseq: 0, reg: 0, srcSeq: 0,
    reading: false, gapFlag: false, accAt: 0, offAt: 0, live: [], streamGaps: 0,
  }
  pure val UP: Client = { ...IDLE, st: "up" }
  pure val START_PROCS: int -> Proc = Map(
    1 -> { role: "active", cur: 1, step: "copy", applied: Set(), orev: 1, fence: 0 },
    2 -> { role: "idle", cur: 0, step: "copy", applied: Set(), orev: 0, fence: -1 },
    3 -> { role: "idle", cur: 0, step: "copy", applied: Set(), orev: 0, fence: -1 },
  )
  // A process a restart replaced. No rule reads its other fields, so they take one value, and no
  // two states differ in what the retired process had reached.
  pure val RETIRED: Proc = { role: "retired", cur: 0, step: "copy", applied: Set(), orev: 0, fence: -1 }
  pure val START_OWNER: OwnerKey = { term: 1, phase: "active", rev: 1 }
  pure val START_FANOUT: Fanout = {
    owner: START_OWNER, ownerLog: [START_OWNER], cp: { seq: 0, applied: Set(), term: 1, rev: 0 }, cpRevs: Map(0 -> 1), lastOwnerRev: 1,
    copyFences: [{ term: 1, at: 0 }],
    procs: START_PROCS, acked: 0, copied: Set(), cpBefore: 0, rebuildAt: 0, rebuildTo: 0, contextRecordsThrough: NO_RESTORE,
    activation: { term: 1, at: 0, rev: 1 }, barredFrom: NEVER,
    control: [], passing: NO_SRC, witness: { copy: 0, through: 0 },
  }

  // ------------------------------------------------------------------ profiles

  // The profiles that start after O handled two direct messages under stream 1 and take one
  // restore: of both streams or of envoy_fanout; of ENVOY_NOTIFICATIONS alone; or, after a
  // restart of the owner's process, the form the restart profile names.
  pure def restoreProfile(p: str): bool =
    p == "restore" or p == "notificationsRestore" or p == "restartRestore" or p == "restartFanoutRestore"

  // The profiles with partition 0's repository authority: R follows the repository topic G.
  pure def authorityProfile(p: str): bool = p == "authority" or p == "notificationsRestoreAuthority"

  pure def initialTopics(p: str, c: str): Set[str] =
    if (p == "window") (if (c == "N") Set() else Set("A"))
    else if (authorityProfile(p)) (if (c == "R") Set("G") else Set())
    else if (c == "O") Set("A")
    else Set()

  // The split profiles. Each runs as its base profile, but publishes only the message `publish`
  // names, takes only a restore of the form `form` names, and takes a restore of both streams only
  // with the snapshots the split names: where `fence` is "kept" or "older", one of ENVOY_MAILBOXES
  // that keeps the owner's mailbox fence in force, or one that puts an older fence back; where
  // `copyFence` is "kept" or "lost", one of ENVOY_NOTIFICATIONS that keeps the newest copy fence,
  // the restart's in a restart profile, or one that loses it; and one of ENVOY_MAILBOXES that keeps
  // from `keepMin` to `keepMax` messages ("any", and 0 to NEVER: as its base profile). It takes its
  // restore only before each event of `unspent` and after each event of `spent`, of which its base
  // allows one each. Each base profile's messages and restores are divided among its splits, so
  // its runs are the union of its splits' runs, and the splits divide it between manifest rows
  // whose TLC runs each fit the ci limit on CI's legs (README.md, "Rows").
  pure val SPLITS: str -> Split = Map(
    "restoreStreamsDirectUnregistered" -> { ...WHOLE, base: "restore", publish: "D", form: "streams", unspent: Set("register") },
    "restoreStreamsDirectRegistered" -> { ...WHOLE, base: "restore", publish: "D", form: "streams", spent: Set("register") },
    "restoreStreamsTopic" -> { ...WHOLE, base: "restore", publish: "B", form: "streams" },
    "restoreFanout" -> { ...WHOLE, base: "restore", form: "fanout" },
    "notificationsRestoreDirect" -> { ...WHOLE, base: "notificationsRestore", publish: "D" },
    "notificationsRestoreTopic" -> { ...WHOLE, base: "notificationsRestore", publish: "B" },
    "restartRestoreDirectKept" -> { ...WHOLE, base: "restartRestore", publish: "D", fence: "kept" },
    "restartRestoreDirectOlderUnregistered" -> { ...WHOLE, base: "restartRestore", publish: "D", fence: "older", unspent: Set("register") },
    "restartRestoreDirectOlderRegisteredCopyLost" -> { ...WHOLE, base: "restartRestore", publish: "D", fence: "older", copyFence: "lost", spent: Set("register") },
    "restartRestoreDirectOlderRegisteredCopyKeptK0" -> { ...WHOLE, base: "restartRestore", publish: "D", fence: "older", copyFence: "kept", keepMax: 0, spent: Set("register") },
    "restartRestoreDirectOlderRegisteredCopyKeptK1" -> { ...WHOLE, base: "restartRestore", publish: "D", fence: "older", copyFence: "kept", keepMin: 1, keepMax: 1, spent: Set("register") },
    "restartRestoreDirectOlderRegisteredCopyKeptK2Up" -> { ...WHOLE, base: "restartRestore", publish: "D", fence: "older", copyFence: "kept", keepMin: 2, spent: Set("register") },
    "restartRestoreTopicKept" -> { ...WHOLE, base: "restartRestore", publish: "B", fence: "kept" },
    "restartRestoreTopicOlderCopyLost" -> { ...WHOLE, base: "restartRestore", publish: "B", fence: "older", copyFence: "lost" },
    "restartRestoreTopicOlderCopyKeptK0" -> { ...WHOLE, base: "restartRestore", publish: "B", fence: "older", copyFence: "kept", keepMax: 0 },
    "restartRestoreTopicOlderCopyKeptK1Up" -> { ...WHOLE, base: "restartRestore", publish: "B", fence: "older", copyFence: "kept", keepMin: 1 },
    "restartFanoutRestoreDirect" -> { ...WHOLE, base: "restartFanoutRestore", publish: "D" },
    "restartFanoutRestoreTopic" -> { ...WHOLE, base: "restartFanoutRestore", publish: "B" }
  )

  type Split = { base: str, publish: str, form: str, fence: str, copyFence: str, keepMin: int, keepMax: int, unspent: Set[str], spent: Set[str] }
  pure val WHOLE: Split = { base: "", publish: "any", form: "any", fence: "any", copyFence: "any", keepMin: 0, keepMax: NEVER, unspent: Set(), spent: Set() }

  pure def splitOf(p: str): Split = if (SPLITS.keys().contains(p)) SPLITS.get(p) else { ...WHOLE, base: p }

  // The profile a split profile is of.
  pure def baseOf(p: str): str = splitOf(p).base

  // The records the environment can publish.
  pure def menu(p: str): Set[Src] =
    val b = baseOf(p)
    if (splitOf(p).publish != "any") Set(msg(splitOf(p).publish))
    else if (b == "window") Set(msg("A"))
    else if (b == "takeover") Set(follow("O", "B"), msg("B"))
    else if (b == "move") Set(msg("A"), msg("B"))
    else if (restoreProfile(b)) Set(msg("D"), msg("B"))
    else if (authorityProfile(b)) Set(msg("G"))
    else Set(msg("A"))

  // How many times the environment can take each kind of event.
  pure def budgetsOf(p: str): str -> int =
    if (p == "window") Map("publish" -> 2, "lose" -> 1, "stall" -> 1)
    else if (p == "takeover") Map("publish" -> 2, "takeover" -> 1, "pass" -> 1)
    else if (p == "move") Map("publish" -> 2, "register" -> 1, "retire" -> 1, "tick" -> 1, "expire" -> 1)
    else if (p == "restore" or p == "notificationsRestore") Map("publish" -> 1, "register" -> 1, "restore" -> 1, "tick" -> 1, "expire" -> 1)
    else if (restoreProfile(p)) Map("publish" -> 1, "register" -> 1, "restart" -> 1, "restore" -> 1, "tick" -> 1, "expire" -> 1)
    else if (p == "authority") Map("publish" -> 2, "tick" -> 1, "pass" -> 1)
    else if (p == "notificationsRestoreAuthority") Map("publish" -> 1, "pass" -> 1, "restore" -> 1)
    else Map("publish" -> 2, "off" -> 1, "tick" -> 1, "expire" -> 1, "retire" -> 1)

  action initProfile(p: str): bool =
    val b = baseOf(p)
    all {
      PROFILES.contains(p),
      env' = { profile: p, now: 0, budget: budgetsOf(b) },
      stream' = if (restoreProfile(b)) [msg("D"), msg("D")] else [],
      mailbox' = {
        sid: 1,
        restoredThrough: NO_RESTORE,
        fences: [{ term: 1, at: 0 }],
        items: if (restoreProfile(b)) [newItem("O", "copy", 1, Set(), 1, 0), newItem("O", "copy", 2, Set(), 1, 0)] else [],
      },
      fanout' = if (restoreProfile(b)) {
        ...START_FANOUT,
        cp: { seq: 2, applied: Set(), term: 1, rev: 2 }, cpRevs: Map(0 -> 1, 1 -> 2, 2 -> 2), acked: 2, copied: Set(1, 2),
        procs: START_PROCS.set(1, { ...START_PROCS.get(1), cur: 3 }),
      } else START_FANOUT,
      clients' = CONTEXTS.mapBy(c =>
        if (restoreProfile(b) and c == "O") { ...UP, mseq: 2, rseq: 2, srcSeq: 2 }
        else if (initialTopics(b, c) != Set()) UP
        else IDLE),
      fate' = if (restoreProfile(b)) Map(("s1", 1) -> "delivered", ("s1", 2) -> "delivered") else Map(),
    }

  // ------------------------------------------------------------------ reads

  // The base profile of the run, which every rule reads; only the menu, restoreAllowed and
  // fenceAllowed read the split's own limits (SPLITS).
  def profile: str = baseOf(env.profile)
  def now: int = env.now
  def src(i: int): Src = stream[i - 1]
  def items: List[Item] = mailbox.items
  def itemAt(q: int): Item = mailbox.items[q - 1]
  def proc(t: int): Proc = fanout.procs.get(t)
  def client(c: str): Client = clients.get(c)
  // The mailbox fence in force: the newest fence ENVOY_MAILBOXES holds.
  def mboxFence: Fence = newestFence(mailbox.fences)
  // The mailbox fence in force where mailbox message q landed: the newest one installed before it.
  def fenceBefore(q: int): Fence = mailbox.fences.foldl(NO_FENCE, (f, g) => if (g.at < q) g else f)
  def holdsMboxFence(t: int): bool = mboxFence == { term: t, at: proc(t).fence }
  // The copy fence in force: the newest fence ENVOY_NOTIFICATIONS holds.
  def copyFence: Fence = newestFence(fanout.copyFences)
  // The copy fence in force where record i landed: the newest one installed before it.
  def copyFenceBefore(i: int): Fence = fanout.copyFences.foldl(NO_FENCE, (f, g) => if (g.at < i) g else f)
  // The owner key of envoy_fanout's snapshot at revision r: the newest owner-key write at or below it.
  def ownerAt(r: int): OwnerKey = fanout.ownerLog.foldl(fanout.ownerLog[0], (k, w) => if (w.rev <= r) w else k)
  def allowed(k: str): bool = env.budget.keys().contains(k) and env.budget.get(k) > 0
  def spend(k: str): Env = { ...env, budget: env.budget.set(k, env.budget.get(k) - 1) }
  // Whether this run can still restore envoy_fanout, which alone reads the owner-key log and the
  // checkpoints' revisions.
  def fanoutRestoreAhead: bool = allowed("restore") and restoreForms(env.profile).contains("fanout")
  def everything: Set[int] = 1.to(stream.length())

  // ------------------------------------------------------------------ context records

  pure def isContextRecord(e: Src): bool = e.kind == "register" or e.kind == "follow" or e.kind == "retire"

  // The record in force on c's context subject among the records at positions in known below
  // before, with its position: ("none", 0) for a context never registered and ("init", 0) for
  // a registration at the start. An owner's retirement takes no effect unless it names the
  // record just before it.
  def inForce(known: Set[int], c: str, before: int): (str, int) =
    val start = if (initialTopics(profile, c) != Set()) "init" else "none"
    val walk = range(1, before).foldl((start, 0, 0), (acc, j) =>
      if (not(known.contains(j) and src(j).ctx == c and isContextRecord(src(j)))) acc
      else if (src(j).kind == "retire" and src(j).term > 0 and src(j).named != acc._3) (acc._1, acc._2, j)
      else (src(j).kind, j, j))
    (walk._1, walk._2)

  def registeredIn(known: Set[int], c: str, before: int): bool =
    val k = inForce(known, c, before)._1
    k != "none" and k != "retire"

  def retiredInForce(c: str): bool = inForce(everything, c, stream.length() + 1)._1 == "retire"

  // The topics c accepts at position before by the records in known, retirements aside.
  def topicsOf(known: Set[int], c: str, before: int): Set[str] =
    1.to(before - 1).fold(initialTopics(profile, c), (acc, j) =>
      if (not(known.contains(j)) or src(j).ctx != c) acc
      else if (src(j).kind == "register") acc.union(src(j).topics)
      else if (src(j).kind == "follow") acc.union(Set(src(j).topic))
      else acc)

  def everRegistered(known: Set[int], c: str, before: int): bool =
    initialTopics(profile, c) != Set() or
    1.to(before - 1).exists(j => known.contains(j) and src(j).kind == "register" and src(j).ctx == c)

  def acceptsMsg(known: Set[int], c: str, i: int): bool =
    if (src(i).topic == "D") sessionOf(c) == "s1" and everRegistered(known, c, i)
    else topicsOf(known, c, i).contains(src(i).topic)

  // A message is eligible for a session when one of its contexts accepts it at its position:
  // registered before it and following its topic, or it is direct mail. A context that was
  // retired at that position still makes it eligible, and its gap accounts for it.
  def eligible(s: str, i: int): bool =
    src(i).kind == "msg" and CONTEXTS.exists(c => sessionOf(c) == s and acceptsMsg(everything, c, i))

  // ------------------------------------------------------------------ repository authority

  // The identity of ENVOY_NOTIFICATIONS: 1, and 2 after the run's one restore of it. Fan-out reads
  // each source under the identity in force, a source the restore kept too.
  def notificationsId: int = if (fanout.contextRecordsThrough == NO_RESTORE) 1 else 2

  // The passes that decide for a source fan-out reads now: those ENVOY_NOTIFICATIONS holds that
  // name its identity in force, since a pass of an earlier identity decides nothing.
  def deciding: Set[int] = everything.filter(j => src(j).kind == "pass" and not(src(j).lost) and src(j).nid == notificationsId)

  // P's freshness for the repository source at i, by the epoch each deciding pass covered, not the
  // one it landed in, so a pass that lands late decides nothing where its reads are stale: a pass
  // naming P as read before the source that covered a record of the source's epoch; else, when no
  // pass before it covered one, the first pass after it that covered the source's epoch or a later
  // one. A pass can land after the source and have covered an older epoch, its copy stored first.
  def freshness(i: int): str =
    val inWindow = deciding.filter(j => j < i and src(j).covered == src(i).at)
    val first = deciding.filter(j => j > i and src(j).covered >= src(i).at).fold(NEVER, (m, j) => min2(m, j))
    if (inWindow.exists(j => src(j).ok)) "fresh"
    else if (inWindow != Set()) "stale"
    else if (first == NEVER) "pending"
    else if (src(first).ok) "fresh"
    else "stale"

  def held(i: int): bool = src(i).kind == "msg" and src(i).topic == "G" and not(src(i).lost) and freshness(i) == "pending"

  // A pass is required while a repository source waits for one.
  def passRequired: bool = everything.exists(i => held(i))

  // The newest record ENVOY_NOTIFICATIONS holds, 0 for none.
  def newestHeld: int = everything.fold(0, (m, i) => if (src(i).lost) m else max2(m, i))

  // The epoch a pass covers: that of ENVOY_NOTIFICATIONS' newest record, which it reads before its
  // reads of Cipher.
  def newestAt: int = if (newestHeld == 0) BEFORE_RUN else src(newestHeld).at

  // The sequence ENVOY_NOTIFICATIONS stores the record at i under. A restored stream goes on from
  // its snapshot's last sequence, so a record stored after the restore takes the sequence of one
  // the restore lost.
  def seqOf(i: int): int = if (src(i).lost) i else i - 1.to(i - 1).filter(j => src(j).lost).size()

  // The newest pass ENVOY_NOTIFICATIONS holds before position i, 0 for none.
  def passBefore(i: int): int = 1.to(i - 1).fold(0, (m, j) => if (src(j).kind == "pass" and not(src(j).lost)) max2(m, j) else m)

  // The sequence of the pass subject's last record before position i, which a pass stored there
  // names as its predecessor_seq, or 0.
  def passTipBefore(i: int): int = if (passBefore(i) == 0) 0 else seqOf(passBefore(i))

  // ------------------------------------------------------------------ fan-out

  def recipient(p: Proc, c: str, i: int): bool = registeredIn(p.applied, c, i) and acceptsMsg(p.applied, c, i)

  // The mailbox messages fan-out writes for the record at i, before the mailbox stream drops one
  // whose id its duplicate window holds (heldInWindow). A lost record gives none: fan-out cannot
  // read it.
  def writesFor(t: int, i: int): List[Item] =
    val p = proc(t)
    val e = src(i)
    if (e.lost) []
    else if (e.kind == "register") [newItem(e.ctx, "register", i, Set(), t, now)]
    else if (e.kind != "msg") []
    else COPY_ORDER.foldl([], (acc, c) =>
      if (not(recipient(p, c, i))) acc
      else if (e.topic != "G") acc.append(newItem(c, "copy", i, Set(), t, now))
      else if (freshness(i) == "stale") acc.append({ ...newItem(c, "repository_withheld", i, Set(), t, now), nid: notificationsId })
      else acc.append({ ...newItem(c, "copy", i, Set(), t, now), nid: notificationsId }))

  // Whether the mailbox stream's duplicate window holds w's id: an unexpired message of the same
  // mailbox, kind and source. Normal copying and the rebuild alike store a write only where it
  // does not, so a copy that expired is stored again. A copy expires by its Nats-TTL as the window
  // passes, and the window holds across a restore: nats-server answers a publish with a restored
  // message's Nats-Msg-Id as a duplicate at that message's sequence
  // (TestTheDuplicateWindowHoldsAcrossASnapshotRestore in packages/envoy/internal/testnats).
  def heldInWindow(w: Item): bool =
    items.indices().exists(a => items[a].ctx == w.ctx and items[a].kind == w.kind and items[a].src == w.src and not(items[a].expired))

  // Whether the mailbox message at list index b repeats an earlier message of its mailbox: the
  // same kind for the same source, which fan-out stores again once the earlier one expired.
  def isRepeat(b: int): bool =
    items.indices().exists(a => a < b and items[a].ctx == items[b].ctx and items[a].kind == items[b].kind and items[a].src == items[b].src)

  // The messages a restore lost for context c, where kept holds the mailbox messages the restore
  // kept: the unhandled messages among the lost records that c accepts, of which no mailbox of c's
  // session keeps a copy. A context reads a copy kept in another mailbox of its session through
  // its merged view, which it leaves only at an activation point above restored_through, so the
  // loss of its own copy is no store loss.
  def lostFor(c: str, kept: List[Item], lost: Set[int]): Set[int] =
    lost.filter(i =>
      src(i).kind == "msg" and acceptsMsg(everything, c, i) and
      not(fate.keys().contains((sessionOf(c), i))) and
      not(kept.indices().exists(a => sessionOf(kept[a].ctx) == sessionOf(c) and kept[a].src == i)))

  // Whether a restore of ENVOY_NOTIFICATIONS whose context_records_through is through affects
  // context c: whether c's head key held a value other than a creation record when fan-out read
  // the head keys as it adopted the restored stream's identity. That read decides the set, so a
  // replacing registration neither adds nor removes a context. The head holds a value for a
  // context registered at the start and for one with any context record stored at or below
  // through, which the restore kept or lost; the bucket keeps every record. The model takes that
  // read in the restore's own step, so no context registers between the restore and the read.
  def affectedBy(c: str, through: int): bool =
    through != NO_RESTORE and (
      initialTopics(profile, c) != Set() or 1.to(through).exists(i => isContextRecord(src(i)) and src(i).ctx == c))

  // The stream_replaced markers fan-out stores after a restore that kept the mailbox messages
  // kept and lost the source records lost, whose context_records_through is through: one in the
  // mailbox of each context that the records in known register before position before and that
  // the restore affects, covering what the restore lost for that context.
  def replacedMarkers(t: int, known: Set[int], before: int, kept: List[Item], lost: Set[int], through: int): List[Item] =
    COPY_ORDER.foldl([], (acc, c) =>
      if (not(registeredIn(known, c, before) and affectedBy(c, through))) acc
      else acc.append(newItem(c, "stream_replaced", 0, lostFor(c, kept, lost), t, now)))

  // The stream_replaced marker fan-out stores right after the registration marker of the record
  // at i, when the restore of ENVOY_NOTIFICATIONS affects its context, judged by whether its head
  // held a value at the restore rather than by this registration, and its context has no marker
  // of the restore yet, because fan-out had not applied it then.
  def lateReplacedMarker(t: int, i: int): List[Item] =
    val e = src(i)
    if (e.kind == "register" and not(e.lost) and affectedBy(e.ctx, fanout.contextRecordsThrough) and
        not(items.indices().exists(a => items[a].ctx == e.ctx and items[a].kind == "stream_replaced")))
      [newItem(e.ctx, "stream_replaced", 0, lostFor(e.ctx, items, everything.filter(x => src(x).lost)), t, now)]
    else []

  // Whether fan-out applies the record at i to its context and authority state, which it cannot
  // do for a record a restore lost.
  def appliesAt(i: int): bool = not(src(i).lost) and (isContextRecord(src(i)) or src(i).kind == "pass")

  def startRead(k: Client): Client = if (k.reading) k else { ...k, reading: true, gapFlag: now > k.accAt }

  // The live subject republishes mailbox message q to its context. A subscribed client buffers
  // it; on a full window it discards its buffer and repeats catch-up from its durable position.
  def frame(k: Client, q: int): Client =
    if (k.st != "up" and k.st != "waiting") k
    else if (k.live.length() < WINDOW) { ...k, live: k.live.append(q) }
    else { ...startRead(k), live: [] }

  def appendItems(ws: List[Item]): (List[Item], str -> Client) =
    ws.foldl((items, clients), (acc, w) =>
      (acc._1.append(w), acc._2.set(w.ctx, frame(acc._2.get(w.ctx), acc._1.length() + 1))))

  def setProc(t: int, p: Proc): Fanout = { ...fanout, procs: fanout.procs.set(t, p) }

  // Revisions keep each comparison fan-out makes, not NATS's count of KV writes: an owner-key write
  // takes the next odd revision and a checkpoint the newest owner-key write's revision + 1, so a
  // checkpoint's revision is above each owner-key write before it and below each one after it,
  // and the checkpoints between two owner-key writes share one, which no rule compares.
  def nextOwnerRev: int = fanout.lastOwnerRev + 2
  def checkpointRev: int = fanout.lastOwnerRev + 1

  // The owner key written at the next revision, which the owner-key log records while a restore
  // of envoy_fanout can still read it.
  def ownerWritten(term: int, phase: str): Fanout =
    val k = { term: term, phase: phase, rev: nextOwnerRev }
    { ...fanout, owner: k, ownerLog: if (fanoutRestoreAhead) fanout.ownerLog.append(k) else fanout.ownerLog, lastOwnerRev: k.rev }

  // Term t activates: the owner key written active at the next revision, the activation recorded
  // while a restore can still read it, and any bar on the term's stores lifted.
  def ownerActivated(t: int): Fanout = {
    ...ownerWritten(t, "active"),
    activation: if (allowed("restore")) { term: t, at: stream.length(), rev: nextOwnerRev } else fanout.activation,
    barredFrom: NEVER,
  }

  // Whether term t's process can take a step: it runs, and holds no pass in flight, its copy stored
  // and its pass record not, since one goroutine runs the owner's pass and its other steps.
  def stepping(t: int): bool = proc(t).role == "active" and fanout.passing.term != t

  // New records wait while a rebuild runs, so each mailbox keeps source order.
  def copyEnabled(t: int): bool =
    stepping(t) and proc(t).step == "copy" and proc(t).cur <= stream.length() and
    fanout.rebuildTo == 0 and not(held(proc(t).cur))

  // Copies, and markers, under the mailbox fence; the mailbox stream drops a write whose id its
  // duplicate window holds, and a refused write stops the process.
  action copyStep(t: int): bool =
    val p = proc(t)
    val ws = writesFor(t, p.cur).select(w => not(heldInWindow(w))).concat(lateReplacedMarker(t, p.cur))
    val out = appendItems(ws)
    all {
      copyEnabled(t),
      if (ws.length() > 0 and not(holdsMboxFence(t))) all {
        fanout' = setProc(t, { ...p, role: "stopped" }),
        mailbox' = mailbox,
        clients' = clients,
      } else all {
        fanout' = {
          ...setProc(t, { ...p, step: "commit", applied: if (appliesAt(p.cur)) p.applied.union(Set(p.cur)) else p.applied }),
          copied: fanout.copied.union(Set(p.cur)),
        },
        mailbox' = { ...mailbox, items: out._1 },
        clients' = out._2,
      },
      env' = env, stream' = stream, fate' = fate,
    }

  def commitEnabled(t: int): bool = stepping(t) and proc(t).step == "commit"

  // The state batch with the checkpoint, conditional on the owner key's revision, then the
  // source acknowledgement, which so never passes the process's last accepted checkpoint.
  action commitStep(t: int): bool =
    val p = proc(t)
    all {
      commitEnabled(t),
      fanout' = if (fanout.owner.rev == p.orev) {
        ...setProc(t, { ...p, cur: p.cur + 1, step: "copy" }),
        cp: { seq: p.cur, applied: p.applied, term: t, rev: checkpointRev },
        acked: max2(fanout.acked, p.cur),
        cpRevs: if (fanoutRestoreAhead) fanout.cpRevs.put(p.cur, checkpointRev) else fanout.cpRevs,
      } else setProc(t, { ...p, role: "stopped" }),
      env' = env, stream' = stream, mailbox' = mailbox, clients' = clients, fate' = fate,
    }

  def acquireEnabled(t: int): bool =
    proc(t).role == "acquiring" and (
      copyFence.term < t or mboxFence.term < t or fanout.owner.rev == proc(t).orev)

  // Acquisition after the owner key's compare-and-set: both fences, in either order, then the
  // owner key active and recovery from the checkpoint.
  action installCopyFence(t: int): bool = all {
    proc(t).role == "acquiring", copyFence.term < t,
    fanout' = { ...fanout, copyFences: fanout.copyFences.append({ term: t, at: stream.length() }) },
    env' = env, stream' = stream, mailbox' = mailbox, clients' = clients, fate' = fate,
  }

  action installMailboxFence(t: int): bool = all {
    proc(t).role == "acquiring", mboxFence.term < t,
    mailbox' = { ...mailbox, fences: mailbox.fences.append({ term: t, at: items.length() }) },
    fanout' = setProc(t, { ...proc(t), fence: items.length() }),
    env' = env, stream' = stream, clients' = clients, fate' = fate,
  }

  // The ENVOY_CONTROL sequence of the copy of ENVOY_NOTIFICATIONS' newest pass, 0 for none.
  def newestPassCopy: int = if (passBefore(stream.length() + 1) == 0) 0 else src(passBefore(stream.length() + 1)).copy

  // How many passes ENVOY_CONTROL leads ENVOY_NOTIFICATIONS by: its copies past the newest pass's.
  def lead: int = fanout.control.length() - newestPassCopy

  // Whether a restore of ENVOY_NOTIFICATIONS came since its newest pass: that pass names an earlier
  // identity, or, where the stream holds none, ENVOY_CONTROL's oldest copy does.
  def restoredSinceNewestPass: bool =
    val n = passBefore(stream.length() + 1)
    if (n > 0) src(n).nid != notificationsId
    else if (fanout.control.length() == 0) false
    else fanout.control[0].nid != notificationsId

  // ENVOY_NOTIFICATIONS once the new owner of term t took the writer's lead over at its activation,
  // before its first pass (takeOverLocked in store/lead.go). Where ENVOY_CONTROL leads by one pass
  // and no restore of ENVOY_NOTIFICATIONS came since its newest pass, the owner stores that copy's
  // pass under its own term, naming the pass subject's last record. After such a restore it stores
  // none, since the copy names the earlier identity. A lead of more than one pass with no restore,
  // which stops the owner at damage, is what controlLeadsByOnePass rules out.
  def ledStream(t: int): List[Src] =
    val c = fanout.control.length()
    if (lead != 1 or restoredSinceNewestPass) stream
    else stream.append({ ...fanout.control[c - 1], term: t, at: now, pred: passTipBefore(stream.length() + 1), copy: c, newest: c })

  action activate(t: int): bool = all {
    proc(t).role == "acquiring", copyFence.term == t, mboxFence.term == t, fanout.owner.rev == proc(t).orev,
    fanout' = {
      ...ownerActivated(t),
      procs: fanout.procs.set(t, { role: "active", cur: fanout.cp.seq + 1, step: "copy", applied: fanout.cp.applied, orev: nextOwnerRev, fence: proc(t).fence }),
    },
    env' = env, stream' = ledStream(t), mailbox' = mailbox, clients' = clients, fate' = fate,
  }

  action acquireStep(t: int): bool = any { installCopyFence(t), installMailboxFence(t), activate(t) }

  // A rebuild of a repository source waits for the pass that decides it, as normal copying does.
  def rebuildEnabled(t: int): bool =
    stepping(t) and fanout.rebuildTo > 0 and
    (if (fanout.rebuildAt < fanout.rebuildTo) not(held(fanout.rebuildAt)) else true)

  // The records a process has passed: those before cur, and cur too once its copy step ran.
  def boundary(p: Proc): int = if (p.step == "commit") p.cur + 1 else p.cur

  // Where a rebuild after a restore starts: at or before the oldest source whose copies the mailbox
  // stream may lack. One partition writes every copy in source order, so the stream holds every
  // copy of each source older than the one a rule below names, and a rebuild from it misses none;
  // each rule gives 1 where it finds none.
  // After a restore of ENVOY_MAILBOXES (restore, and the forced restart that follows one), fan-out
  // reads the restored stream for the partition's newest copy (newestCopy in store/recovery.go),
  // which reads only the partition's copies, never a marker (partitionCopy), and an expired copy is
  // gone, so the source of the newest unexpired copy is the newest one it can know.
  def rebuildFromCopy(kept: List[Item]): int =
    kept.foldl(1, (m, w) => if (w.kind == "copy" and not(w.expired)) max2(m, w.src) else m)

  // Where ENVOY_MAILBOXES keeps its identity and every message, as after a restore of
  // ENVOY_NOTIFICATIONS alone and the forced restart after one of envoy_fanout, no newest copy is
  // read: the rebuild starts from the newest source any of its messages names.
  def rebuildFrom(kept: List[Item]): int = kept.foldl(1, (m, w) => max2(m, w.src))

  // The process after the rebuild passed the record at i: that record applied, and cur past it
  // where the process starts again at the rebuild's position after a restore of envoy_fanout.
  def rebuilt(p: Proc, i: int): Proc = {
    ...p,
    cur: if (p.step == "copy" and p.cur == i) i + 1 else p.cur,
    applied: if (appliesAt(i)) p.applied.union(Set(i)) else p.applied,
  }

  // One step of the rebuild after a restore, under the mailbox fence: the copies and markers of
  // the source at rebuildAt, or, once rebuildAt reaches the restore boundary, a rebuild_complete
  // marker in each registered mailbox. The rebuild writes no registration marker again, so after
  // a restore of ENVOY_MAILBOXES a context whose registration fan-out applied before the restore
  // activates at rebuild_complete, whether the restore kept its marker or lost it. The mailbox
  // stream drops a copy whose id its duplicate window holds, so the rebuild stores again only a
  // copy that the restore lost, or one that expired, which is then a repeat.
  action rebuildStep(t: int): bool =
    val p = proc(t)
    val at = fanout.rebuildAt
    val ws = if (at < fanout.rebuildTo) writesFor(t, at).select(w => w.kind != "register" and not(heldInWindow(w)))
      else COPY_ORDER.foldl([], (acc, c) =>
        if (registeredIn(p.applied, c, fanout.rebuildTo)) acc.append(newItem(c, "rebuild_complete", 0, Set(), t, now)) else acc)
    val out = appendItems(ws)
    all {
      rebuildEnabled(t),
      if (ws.length() > 0 and not(holdsMboxFence(t))) all {
        fanout' = setProc(t, { ...p, role: "stopped" }),
        mailbox' = mailbox,
        clients' = clients,
      } else all {
        fanout' = if (at < fanout.rebuildTo) { ...setProc(t, rebuilt(p, at)), rebuildAt: at + 1 } else { ...fanout, rebuildAt: 0, rebuildTo: 0 },
        mailbox' = { ...mailbox, items: out._1 },
        clients' = out._2,
      },
      env' = env, stream' = stream, fate' = fate,
    }

  // The repository-authority writer's pass begins: it reads the pass's names, ENVOY_NOTIFICATIONS'
  // identity and its newest record, then reads Cipher, and stores the pass first as its copy in
  // ENVOY_CONTROL, naming the copy before it there, under the control fence, for which the copy
  // fence stands, since one acquisition installs both. It holds the pass, which names the pass
  // subject's last record in ENVOY_NOTIFICATIONS, until it stores it there (writerPass), and
  // begins the next only after (storePass in store/lead.go). The model takes the names' read and
  // the copy in one step, so a pass lands late where the clock ticked after the newest record it
  // covered.
  action writerCopy(t: int, ok: bool): bool =
    val pass = { ...NO_SRC, kind: "pass", ok: ok, term: t, covered: newestAt, nid: notificationsId }
    all {
      stepping(t),
      passRequired or allowed("pass"),
      if (copyFence.term == t) all {
        fanout' = {
          ...fanout,
          control: fanout.control.append({ ...pass, pred: fanout.control.length() }),
          passing: { ...pass, pred: passTipBefore(stream.length() + 1), copy: fanout.control.length() + 1 },
        },
        env' = if (passRequired) env else spend("pass"),
      } else all {
        fanout' = setProc(t, { ...proc(t), role: "stopped" }), env' = env,
      },
      stream' = stream, mailbox' = mailbox, clients' = clients, fate' = fate,
    }

  // The pass record the writer holds lands in ENVOY_NOTIFICATIONS under the copy fence, once its
  // copy is stored.
  action writerPass(t: int): bool = all {
    proc(t).role == "active", fanout.passing.term == t,
    if (copyFence.term == t) all {
      stream' = stream.append({ ...fanout.passing, at: now, newest: fanout.control.length() }),
      fanout' = { ...fanout, passing: NO_SRC },
    } else all {
      stream' = stream,
      fanout' = setProc(t, { ...proc(t), role: "stopped" }),
    },
    env' = env, mailbox' = mailbox, clients' = clients, fate' = fate,
  }

  // Catch-up's witness on a new sending connection: it reads ENVOY_CONTROL's newest copy and stores
  // its witness there conditional on the pass subject's last record, so it passes only while that
  // copy is the newest. It changes nothing of fan-out.
  action catchupWitness: bool = all {
    fanout.control.length() > fanout.witness.copy,
    fanout' = { ...fanout, witness: { copy: fanout.control.length(), through: stream.length() } },
    env' = env, stream' = stream, mailbox' = mailbox, clients' = clients, fate' = fate,
  }

  // ------------------------------------------------------------------ clients

  def floorOf(x: str): int = if (client(x).sid == mailbox.sid) client(x).mseq else 0

  // c's activation point. Under an identity that a restore of ENVOY_MAILBOXES created, whose
  // restored_through the client took with it from catch-up's tail answer: the marker of its
  // registration in force when that marker is stored above restored_through, as for a
  // registration that fan-out applies after the rebuild; otherwise the first rebuild_complete
  // marker above restored_through, and none until the rebuild writes it. A kept marker, at or
  // below restored_through, activates no context. Under an identity that no restore created: the
  // marker of its registration in force, or 0 for a context registered at the start and not
  // since.
  def actPoint(c: str): int =
    val k = client(c)
    val marks = items.indices().filter(a => items[a].ctx == c)
    val regMark = marks.fold(0, (m, a) => if (items[a].kind == "register" and items[a].src == k.reg) max2(m, a + 1) else m)
    val done = marks.fold(NEVER, (m, a) =>
      if (items[a].kind == "rebuild_complete" and a + 1 > k.restoredThrough) min2(m, a + 1) else m)
    if (k.restoredThrough == NO_RESTORE) (if (k.reg == 0) 0 else if (regMark == 0) NEVER else regMark)
    else if (regMark > k.restoredThrough) regMark
    else done

  def activated(c: str): bool = client(c).sid == mailbox.sid and client(c).rseq >= actPoint(c)

  // Whether the merged view of c admits a copy of the source at i from another mailbox.
  def mergedAdmits(c: str, i: int): bool =
    val reg = client(c).reg
    val accepted = if (reg > 0) src(reg).topics else initialTopics(profile, c)
    src(i).topic == "D" or (i < reg and accepted.contains(src(i).topic)) or topicsOf(everything, c, i).contains(src(i).topic)

  // Whether mailbox message q is in c's view: its own messages; and before its activation point
  // the copies and gap markers above the floor of each other mailbox of its session.
  def inView(c: str, q: int): bool =
    val e = itemAt(q)
    if (e.ctx == c) true
    else if (sessionOf(e.ctx) != sessionOf(c) or activated(c)) false
    else q > floorOf(e.ctx) and (
      (e.kind == "copy" and mergedAdmits(c, e.src)) or e.kind == "stream_replaced" or e.kind == "repository_withheld")

  // The first unexpired message of c's view above its cursor, or 0.
  def nextVisible(c: str): int =
    (client(c).rseq + 1).to(items.length()).fold(0, (m, q) =>
      if (m == 0 and not(itemAt(q).expired) and inView(c, q)) q
      else if (m > 0 and q < m and not(itemAt(q).expired) and inView(c, q)) q
      else m)

  // The sources of the expired copies of c's view in (rseq, upto).
  def expiredBefore(c: str, upto: int): Set[int] =
    (client(c).rseq + 1).to(upto - 1).filter(q => itemAt(q).expired and inView(c, q)).map(q => itemAt(q).src)

  // The position after handling mailbox message q, and the outcome it records.
  def handle(k: Client, c: str, q: int): Client =
    val e = itemAt(q)
    {
      ...k,
      rseq: q,
      mseq: if (e.ctx == c) q else k.mseq,
      srcSeq: if (e.kind == "copy") max2(k.srcSeq, e.src) else k.srcSeq,
    }

  def outcome(f: (str, int) -> str, c: str, q: int): (str, int) -> str =
    val e = itemAt(q)
    if (e.kind == "copy") f.put((sessionOf(c), e.src), "delivered")
    else if (e.kind == "repository_withheld") markGap(f, sessionOf(c), Set(e.src), "repository_withheld")
    else if (e.kind == "stream_replaced") markGap(f, sessionOf(c), e.cover, "store_loss")
    else f

  def readEnabled(c: str): bool = client(c).st == "up" and client(c).reading

  // One step of a catch-up read: a new mailbox_stream_id is a stream_replaced gap, whose
  // store_loss covers what the restore lost for c, and restarts the view at the new stream's first
  // message, and the tail answer that names it names its restored_through too; otherwise the read
  // handles the next message of the view, or ends at the tail and moves the retention watermark.
  // Expired copies the read passes get the read's retention gap.
  action readNext(c: str): bool =
    val k = client(c)
    val q = nextVisible(c)
    val upto = if (q == 0) items.length() + 1 else q
    val f = if (k.gapFlag) markGap(fate, sessionOf(c), expiredBefore(c, upto), "retention") else fate
    all {
      readEnabled(c),
      if (k.sid != mailbox.sid) all {
        clients' = clients.set(c, {
          ...k, sid: mailbox.sid, restoredThrough: mailbox.restoredThrough, mseq: 0, rseq: 0,
          srcSeq: 0, accAt: -1, gapFlag: true, live: [], streamGaps: k.streamGaps + 1,
        }),
        fate' = markGap(fate, sessionOf(c),
          lostFor(c, items.slice(0, mailbox.restoredThrough), everything.filter(i => src(i).lost)), "store_loss"),
      } else if (q == 0) all {
        clients' = clients.set(c, { ...k, rseq: items.length(), reading: false, gapFlag: false, accAt: now, live: [] }),
        fate' = f,
      } else all {
        clients' = clients.set(c, handle(k, c, q)),
        fate' = outcome(f, c, q),
      },
      env' = env, stream' = stream, mailbox' = mailbox, fanout' = fanout,
    }

  // The sequence of the message before q in c's own mailbox, or 0.
  def pred(c: str, q: int): int = items.indices().fold(0, (m, a) => if (a + 1 < q and items[a].ctx == c) max2(m, a + 1) else m)

  def liveEnabled(c: str): bool = client(c).st == "up" and not(client(c).reading) and client(c).live.length() > 0

  // The first buffered live frame. A frame names the current mailbox_stream_id, since a restore
  // discards the old stream's frames; while the client holds another identity, the frame only
  // waits in the buffer and starts a read, which takes the new identity, and its sequence is
  // compared with no position of the old stream. Before the activation point a frame only starts
  // a merged read; after it, the predecessor check alone admits it, and a failed check starts
  // catch-up.
  action handleLive(c: str): bool =
    val k = client(c)
    val q = k.live[0]
    val rest = { ...k, live: k.live.slice(1, k.live.length()) }
    all {
      liveEnabled(c),
      if (k.sid != mailbox.sid) all { clients' = clients.set(c, startRead(k)), fate' = fate }
      else if (q <= k.rseq) all { clients' = clients.set(c, rest), fate' = fate }
      else if (not(activated(c))) all { clients' = clients.set(c, startRead(k)), fate' = fate }
      else if (pred(c, q) == k.mseq) all { clients' = clients.set(c, handle(rest, c, q)), fate' = outcome(fate, c, q) }
      else all { clients' = clients.set(c, startRead(k)), fate' = fate },
      env' = env, stream' = stream, mailbox' = mailbox, fanout' = fanout,
    }

  // Whether the tail check finds an unexpired message of c's view above its cursor.
  def behind(c: str): bool = (client(c).rseq + 1).to(items.length()).exists(q => not(itemAt(q).expired) and inView(c, q))

  def heartbeatEnabled(c: str): bool =
    client(c).st == "up" and not(client(c).reading) and (
      behind(c) or retiredInForce(c) or client(c).sid != mailbox.sid or now > client(c).accAt)

  // Registration again after the tail check answers retired: catch-up reports one
  // context_retired gap from the retirement record's position, and read_seq starts again at 0.
  def reregistered(k: Client, c: str): (Src, Client, (str, int) -> str) =
    val g = stream.length() + 1
    val r = inForce(everything, c, g)._2
    val missed = (r + 1).to(g - 1).filter(j => src(j).kind == "msg" and acceptsMsg(everything, c, j))
    (
      { ...NO_SRC, kind: "register", ctx: c, topics: topicsOf(everything, c, g), rev: g },
      { ...startRead(k), reg: g, rseq: 0 },
      markGap(fate, sessionOf(c), missed, "context_retired"),
    )

  // The heartbeat tail check, itself a read: it starts catch-up when the view has messages above
  // the cursor, the stream identity changed or the watermark is older than the retention clock,
  // and registers the context again when its record in force is a retirement.
  action heartbeat(c: str): bool =
    val r = reregistered(client(c), c)
    all {
      heartbeatEnabled(c),
      if (retiredInForce(c)) all {
        stream' = stream.append(r._1), clients' = clients.set(c, r._2), fate' = r._3,
      } else all {
        stream' = stream, clients' = clients.set(c, startRead(client(c))), fate' = fate,
      },
      env' = env, mailbox' = mailbox, fanout' = fanout,
    }

  // A session that went away comes back: catch-up from its durable position, after
  // registering again if its context was retired meanwhile.
  action connect(c: str): bool =
    val k = { ...client(c), st: "up" }
    val r = reregistered(k, c)
    all {
      client(c).st == "off",
      if (retiredInForce(c)) all {
        stream' = stream.append(r._1), clients' = clients.set(c, r._2), fate' = r._3,
      } else all {
        stream' = stream, clients' = clients.set(c, startRead(k)), fate' = fate,
      },
      env' = env, mailbox' = mailbox, fanout' = fanout,
    }

  action unstall(c: str): bool = all {
    client(c).st == "waiting",
    clients' = clients.set(c, { ...client(c), st: "up" }),
    env' = env, stream' = stream, mailbox' = mailbox, fanout' = fanout, fate' = fate,
  }

  def registrationOf(c: str): int = everything.fold(0, (m, j) => if (src(j).kind == "register" and src(j).ctx == c) max2(m, j) else m)

  def startNEnabled: bool = client("N").st == "idle" and registrationOf("N") > 0

  // Steps 2 and 3 of a change of scope, once N is registered: O's handler stops with its last
  // receipt durable, and N starts reading its merged view from the position its registration
  // wrote.
  action startN: bool =
    val n = client("N")
    all {
      startNEnabled,
      clients' = clients
        .set("O", { ...client("O"), st: "stopped", reading: false, live: [] })
        .set("N", { ...n, st: "up", reading: true, gapFlag: now > n.accAt }),
      env' = env, stream' = stream, mailbox' = mailbox, fanout' = fanout, fate' = fate,
    }

  // ------------------------------------------------------------------ environment

  action publish(e: Src): bool = all {
    allowed("publish"), menu(env.profile).contains(e),
    stream' = stream.append({ ...e, at: if (e.topic == "G") now else 0 }),
    env' = spend("publish"), mailbox' = mailbox, fanout' = fanout, clients' = clients, fate' = fate,
  }

  // The live republish of the newest buffered frame is lost.
  action loseFrame(c: str): bool = all {
    allowed("lose"), client(c).live.length() > 0,
    clients' = clients.set(c, { ...client(c), live: client(c).live.slice(0, client(c).live.length() - 1) }),
    env' = spend("lose"), stream' = stream, mailbox' = mailbox, fanout' = fanout, fate' = fate,
  }

  // The host handler waits, as on an unavailable authority, while its window fills.
  action stall(c: str): bool = all {
    allowed("stall"), client(c).st == "up",
    clients' = clients.set(c, { ...client(c), st: "waiting" }),
    env' = spend("stall"), stream' = stream, mailbox' = mailbox, fanout' = fanout, fate' = fate,
  }

  action goOff(c: str): bool = all {
    allowed("off"), client(c).st == "up",
    clients' = clients.set(c, { ...client(c), st: "off", offAt: now, reading: false, live: [] }),
    env' = spend("off"), stream' = stream, mailbox' = mailbox, fanout' = fanout, fate' = fate,
  }

  // Term 2 wins the owner key's compare-and-set, in the acquiring phase.
  action takeover: bool = all {
    allowed("takeover"), fanout.owner.term < 2,
    fanout' = { ...ownerWritten(2, "acquiring"), procs: fanout.procs.set(2, { ...proc(2), role: "acquiring", orev: nextOwnerRev }) },
    env' = spend("takeover"), stream' = stream, mailbox' = mailbox, clients' = clients, fate' = fate,
  }

  // The process that a refused write, or a restore that rolled back a version its writes name,
  // stopped, or 0.
  def stoppedProc: int = TERMS.fold(0, (m, u) => if (proc(u).role == "stopped") max2(m, u) else m)

  // Whether the owner's process stopped and no process is active or acquiring, as where a restore
  // rolled back the owner's mailbox fence, its copy fence or the owner key. A former owner that a
  // takeover's fences or owner key refused stops while the new term acquires or is active.
  def fencedOut: bool = stoppedProc > 0 and TERMS.forall(u => proc(u).role != "active" and proc(u).role != "acquiring")

  // A restart from the checkpoint under term n, which is an activation: the owner key at the next
  // revision with term n, active, and a copy fence of term n, and term n's process active at cur
  // with the checkpoint's context and follow state, its state batches conditional on that
  // revision and its writes to ENVOY_MAILBOXES naming the mailbox fence its caller installs at the
  // stream's length. Process old, which it replaces, is retired, and so is any pass it held.
  def restarted(old: int, n: int, cur: int): Fanout = {
    ...ownerActivated(n),
    copyFences: fanout.copyFences.append({ term: n, at: stream.length() }),
    procs: fanout.procs.set(old, RETIRED).set(n, {
      role: "active", cur: cur, step: "copy", applied: fanout.cp.applied, orev: nextOwnerRev, fence: items.length(),
    }),
    passing: NO_SRC,
  }

  // The owner's process restarts and takes a new term, above the owner key's and every fence's,
  // as each activation of fan-out does: it writes the owner key, installs a copy fence and a
  // mailbox fence, starts that term's process (restarted) and takes the writer's lead over
  // (ledStream). It knows no position beyond its checkpoint, so it goes on from there with the
  // checkpoint's context and follow state, and handles again each source it had passed after the
  // checkpoint.
  // A restart with the streams kept is optional, and happens only where the process had passed a
  // source after the checkpoint: anywhere else its position and state are the checkpoint's. The
  // mailbox stream drops each copy whose id its duplicate window holds, and a later restore
  // rebuilds only up to the checkpoint, leaving those sources to normal copying after
  // rebuild_complete.
  // A forced restart follows a restore that rolled back the owner's mailbox fence, its copy fence
  // or the owner key, or that met its pass in flight, which stopped the owner (fencedOut). The
  // contexts its checkpoint registers get the restore's stream_replaced markers at once, and the
  // rebuild runs up to the checkpoint; normal copying then handles every source above it again,
  // and each registration among them gets its marker after its registration marker
  // (lateReplacedMarker).
  action restartOwner: bool =
    val t = fanout.owner.term
    val n = 1 + max2(t, max2(copyFence.term, mboxFence.term))
    val markers = replacedMarkers(n, fanout.cp.applied, fanout.cp.seq + 1, items, everything.filter(i => src(i).lost), fanout.contextRecordsThrough)
    val out = appendItems(markers)
    val fenced = { ...mailbox, fences: mailbox.fences.append({ term: n, at: items.length() }) }
    all {
      if (fencedOut) all {
        fanout' = {
          ...restarted(stoppedProc, n, fanout.cp.seq + 1),
          rebuildAt: if (mailbox.restoredThrough != NO_RESTORE) rebuildFromCopy(items) else rebuildFrom(items),
          rebuildTo: fanout.cp.seq + 1,
        },
        mailbox' = { ...fenced, items: out._1 },
        env' = env, clients' = out._2,
      } else all {
        allowed("restart"), proc(t).role == "active", boundary(proc(t)) > fanout.cp.seq + 1,
        fanout' = restarted(t, n, fanout.cp.seq + 1),
        mailbox' = fenced,
        env' = spend("restart"), clients' = clients,
      },
      stream' = ledStream(n), fate' = fate,
    }

  // Step 1 of a change of scope: the library registers N, wider than O, and writes N's position
  // from its registration on: read_seq 0 under the mailbox_stream_id current then, with its
  // restored_through, and N's first watermark, the older of its registration's and O's, or none
  // when O's names an old stream.
  action registerN: bool =
    val o = client("O")
    val acc = if (o.sid == mailbox.sid) min2(now, o.accAt) else -1
    all {
      allowed("register"),
      stream' = stream.append({ ...NO_SRC, kind: "register", ctx: "N", topics: Set("A", "B"), rev: stream.length() + 1 }),
      clients' = clients.set("N", {
        ...client("N"), sid: mailbox.sid, restoredThrough: mailbox.restoredThrough, reg: stream.length() + 1, accAt: acc,
      }),
      env' = spend("register"), mailbox' = mailbox, fanout' = fanout, fate' = fate,
    }

  // Step 4: the library retires O on O's connection.
  action retireO: bool = all {
    allowed("retire"), profile == "move", client("O").st == "stopped",
    stream' = stream.append({ ...NO_SRC, kind: "retire", ctx: "O", named: inForce(everything, "O", stream.length() + 1)._2 }),
    env' = spend("retire"), mailbox' = mailbox, fanout' = fanout, clients' = clients, fate' = fate,
  }

  // The partition owner's absence retirement of a context whose session has been away for the
  // retention period, under the copy fence. It names the context record its writer read.
  action absenceRetire(t: int, c: str, named: int): bool = all {
    allowed("retire"), profile == "absence", stepping(t),
    client(c).st == "off", now > client(c).offAt,
    // TLC expands every disjunct of an action, also after an earlier one holds, so this guard reads
    // src(named) only behind an if, never as the second operand of an or.
    if (named == 0) true else (named <= stream.length() and src(named).ctx == c and isContextRecord(src(named))),
    if (copyFence.term == t) all {
      stream' = stream.append({ ...NO_SRC, kind: "retire", ctx: c, named: named, term: t }),
      fanout' = fanout,
    } else all {
      stream' = stream, fanout' = setProc(t, { ...proc(t), role: "stopped" }),
    },
    env' = spend("retire"), mailbox' = mailbox, clients' = clients, fate' = fate,
  }

  // The retention clock passes the mailbox retention. A read spans no tick: the margins D and 2S
  // make a read behave as if it happened at one instant.
  action tick: bool = all {
    allowed("tick"), CONTEXTS.forall(c => not(client(c).reading)),
    env' = { ...spend("tick"), now: now + 1 },
    stream' = stream, mailbox' = mailbox, fanout' = fanout, clients' = clients, fate' = fate,
  }

  // A copy stored before the last tick expires by its Nats-TTL.
  action expire(q: int): bool = all {
    allowed("expire"), q >= 1, q <= items.length(),
    itemAt(q).kind == "copy", not(itemAt(q).expired), itemAt(q).at < now,
    mailbox' = { ...mailbox, items: items.replaceAt(q - 1, { ...itemAt(q), expired: true }) },
    env' = spend("expire"), stream' = stream, fanout' = fanout, clients' = clients, fate' = fate,
  }

  def lastContextRecord: int = everything.fold(0, (m, i) => if (isContextRecord(src(i))) max2(m, i) else m)

  // The restore forms, "streams", "notifications" or "fanout", that profile p takes: those of its
  // base profile that its split names.
  pure def restoreForms(p: str): Set[str] =
    val b = baseOf(p)
    val forms =
      if (b == "restore") Set("streams", "fanout")
      else if (b == "notificationsRestore" or b == "notificationsRestoreAuthority") Set("notifications")
      else if (b == "restartRestore") Set("streams")
      else if (b == "restartFanoutRestore") Set("fanout")
      else Set()
    forms.filter(f => splitOf(p).form == "any" or splitOf(p).form == f)

  // Whether the profile allows a restore of the form now: within its budget, in a restart profile
  // only after the restart, only in a form the profile takes, and only before and after the
  // events its split names.
  def restoreAllowed(form: str): bool =
    val split = splitOf(env.profile)
    and {
      allowed("restore"), not(allowed("restart")), restoreForms(env.profile).contains(form),
      split.unspent.forall(e => allowed(e)), split.spent.forall(e => not(allowed(e))),
    }

  // Whether the split allows a restore of both streams whose snapshot keeps the owner's mailbox
  // fence in force (kept) or puts an older fence back, or none (not kept).
  def fenceAllowed(kept: bool): bool =
    val fence = splitOf(env.profile).fence
    fence == "any" or (fence == "kept") == kept

  // Whether the split allows a restore of both streams whose snapshot of ENVOY_NOTIFICATIONS keeps
  // the newest copy fence (kept) or loses it (not kept).
  def copyFenceAllowed(kept: bool): bool =
    val c = splitOf(env.profile).copyFence
    c == "any" or (c == "kept") == kept

  // Whether the split allows a restore of both streams whose snapshot of ENVOY_MAILBOXES keeps k
  // messages.
  def keepAllowed(k: int): bool = splitOf(env.profile).keepMin <= k and k <= splitOf(env.profile).keepMax

  // ENVOY_NOTIFICATIONS restored from a snapshot of its first j records: each later record is lost.
  def restoredStream(j: int): List[Src] =
    stream.foldl([], (acc, e) => acc.append(if (acc.length() < j) e else { ...e, lost: true }))

  // ENVOY_MAILBOXES is restored from a snapshot of its first k messages under a new
  // mailbox_stream_id, whose next messages reuse the lost sequences, and whose recovery record
  // names k as restored_through; the snapshot holds the mailbox fences installed at or below k, so
  // the fence in force becomes the newest of them, or none. ENVOY_NOTIFICATIONS is restored from a
  // snapshot of its first j records, which loses the later ones and the copy fences installed
  // above j; j is at or after the last context record (README.md, "What it leaves out"). Fan-out
  // stores a stream_replaced marker in the mailbox of each context that its applied records
  // register before the source it had reached, before any later copy (replacedMarkers), and one in
  // the mailbox of each other context whose registration committed before the restore once it
  // applies that registration (lateReplacedMarker). It rebuilds from the newest unexpired copy the
  // restored mailbox stream holds (rebuildFromCopy), never from its own newer checkpoint, up to the
  // source it had reached.
  // Its writes land only under the fences its term installed: where either snapshot puts back an
  // older fence, or none, the owner stops with no marker stored, and restartOwner restarts it from
  // its checkpoint under a new term. So it stops too where its writer holds a pass whose copy is
  // stored: the pass write meets the restore's writer hold and gets no answer (ErrUnanswered). The
  // live frames of the old stream are discarded.
  action restore(k: int, j: int): bool =
    val t = fanout.owner.term
    val p = proc(t)
    val kept = items.slice(0, k)
    val fences = mailbox.fences.select(f => f.at <= k)
    val copyFences = fanout.copyFences.select(f => f.at <= j)
    val barredFrom = if (fanout.activation.at > j) k else fanout.barredFrom
    val markers = replacedMarkers(t, p.applied, boundary(p), kept, (j + 1).to(stream.length()), stream.length())
    val cleared = CONTEXTS.mapBy(c => { ...client(c), live: [] })
    val written = markers.foldl((kept, cleared), (acc, w) =>
      (acc._1.append(w), acc._2.set(w.ctx, frame(acc._2.get(w.ctx), acc._1.length() + 1))))
    all {
      restoreAllowed("streams"), k >= 0, k <= items.length(), j >= lastContextRecord, j <= stream.length(),
      fenceAllowed(newestFence(fences) == { term: t, at: p.fence }), copyFenceAllowed(copyFence.at <= j), keepAllowed(k),
      stream' = restoredStream(j),
      if (newestFence(fences) == { term: t, at: p.fence } and newestFence(copyFences).term == t and fanout.passing.term != t) all {
        mailbox' = { sid: mailbox.sid + 1, restoredThrough: k, fences: fences, items: written._1 },
        clients' = written._2,
        fanout' = {
          ...fanout, copyFences: copyFences, barredFrom: barredFrom,
          rebuildAt: rebuildFromCopy(kept), rebuildTo: boundary(p), contextRecordsThrough: stream.length(),
        },
      } else all {
        mailbox' = { sid: mailbox.sid + 1, restoredThrough: k, fences: fences, items: kept },
        clients' = cleared,
        fanout' = { ...setProc(t, { ...p, role: "stopped" }), copyFences: copyFences, barredFrom: barredFrom, contextRecordsThrough: stream.length() },
      },
      env' = spend("restore"), fate' = fate,
    }

  // ENVOY_NOTIFICATIONS alone is restored from a snapshot of its first j records under a new
  // identity. The context-records bucket keeps every context record, so the source lands each
  // context record the snapshot lost again, in order, above restored_through. ENVOY_MAILBOXES
  // keeps its identity, its messages and its fences, so the owner keeps the mailbox fence and no
  // client sees a new mailbox_stream_id. The snapshot holds the copy fences installed at or below
  // j. Fan-out stores the restore's stream_replaced markers as after a restore of both streams,
  // and rebuilds from the newest source the mailbox stream holds up to the source it had reached;
  // where the snapshot puts back an older copy fence, or the owner's writer holds a pass whose copy
  // is stored, whose write gets no answer under the restore's writer hold (ErrUnanswered), the
  // owner stops with no marker stored, and restartOwner restarts it under a new term.
  // With replace, the library registers N again after the restore and before the source lands
  // N's lost records again, so the source lands N's head alone: the replacing registration, at a
  // revision of its own above context_records_through. N's head held a value at the restore, so
  // the restore affects N still. It is allowed where the restore lost N's registration and N has
  // not started, and N then reads from the replacing registration. The model tells registrations
  // apart by revision alone, so the replacement keeps N's topics.
  action restoreNotifications(j: int, replace: bool): bool =
    val t = fanout.owner.term
    val p = proc(t)
    val copyFences = fanout.copyFences.select(f => f.at <= j)
    val barredFrom = if (fanout.activation.at > j) items.length() else fanout.barredFrom
    val out = appendItems(replacedMarkers(t, p.applied, boundary(p), items, (j + 1).to(stream.length()), stream.length()))
    val relanded = stream.slice(j, stream.length()).foldl(restoredStream(j), (acc, e) =>
      if (isContextRecord(e) and not(replace and e.ctx == "N")) acc.append(e) else acc)
    val g = relanded.length() + 1
    all {
      restoreAllowed("notifications"), p.role == "active", j >= 0, j <= stream.length(),
      not(replace) or (registrationOf("N") > j and client("N").st == "idle"),
      stream' = if (replace) relanded.append({ ...NO_SRC, kind: "register", ctx: "N", topics: topicsOf(everything, "N", stream.length() + 1), rev: g })
        else relanded,
      if (newestFence(copyFences).term == t and fanout.passing.term != t) all {
        mailbox' = { ...mailbox, items: out._1 },
        clients' = if (replace) out._2.set("N", { ...out._2.get("N"), reg: g }) else out._2,
        fanout' = {
          ...fanout, copyFences: copyFences, barredFrom: barredFrom,
          rebuildAt: rebuildFrom(items), rebuildTo: boundary(p), contextRecordsThrough: stream.length(),
        },
      } else all {
        mailbox' = mailbox,
        clients' = if (replace) clients.set("N", { ...client("N"), reg: g }) else clients,
        fanout' = { ...setProc(t, { ...p, role: "stopped" }), copyFences: copyFences, barredFrom: barredFrom, contextRecordsThrough: stream.length() },
      },
      env' = spend("restore"), fate' = fate,
    }

  // envoy_fanout is restored from the snapshot taken at the commit of the checkpoint at s, one a
  // commit stored (cpRevs), which holds that checkpoint, the context and follow state applied by
  // then and the owner key in force then: the newest owner-key write at or below the checkpoint's
  // revision (ownerAt). Where that key is the one in force, the restore stops the old writers, and
  // the owner's process starts again from the restored state: it rebuilds from the source after s,
  // at or before the oldest source whose copies the mailbox stream may lack, up to the source it
  // had reached, never from that newer position. Where it is an older key, as after a restart, the
  // owner's state batches name a revision the key no longer holds, so the owner stops with no
  // write, and restartOwner restarts it under a new term.
  action restoreFanout(s: int): bool =
    val t = fanout.owner.term
    val p = proc(t)
    val applied = fanout.cp.applied.filter(i => i <= s)
    val from = s + 1
    val key = ownerAt(fanout.cpRevs.get(s))
    val restored = { seq: s, applied: applied, term: key.term, rev: fanout.cpRevs.get(s) }
    val barredFrom = if (fanout.activation.rev > restored.rev) items.length() else fanout.barredFrom
    all {
      restoreAllowed("fanout"), p.role == "active", fanout.cpRevs.keys().contains(s), s < fanout.cp.seq,
      fanout' = if (key == fanout.owner) {
        ...setProc(t, { ...p, cur: from, step: "copy", applied: applied }),
        cp: restored, cpBefore: fanout.cp.seq, rebuildAt: from, rebuildTo: boundary(p), barredFrom: barredFrom,
      } else {
        ...setProc(t, { ...p, role: "stopped" }),
        owner: key, cp: restored, cpBefore: fanout.cp.seq, barredFrom: barredFrom,
      },
      env' = spend("restore"), stream' = stream, mailbox' = mailbox, clients' = clients, fate' = fate,
    }

  action stutter: bool = all {
    env' = env, stream' = stream, mailbox' = mailbox, fanout' = fanout, clients' = clients, fate' = fate,
  }

  // ------------------------------------------------------------------ steps

  def clientCanAct(c: str): bool =
    readEnabled(c) or liveEnabled(c) or heartbeatEnabled(c) or client(c).st == "waiting" or client(c).st == "off"

  action environmentStep: bool = any {
    nondet e = menu(env.profile).oneOf()
    publish(e),
    nondet c = CONTEXTS.oneOf()
    any { loseFrame(c), stall(c), goOff(c) },
    nondet named = 0.to(stream.length()).oneOf()
    absenceRetire(fanout.owner.term, "O", named),
    any { takeover, restartOwner, registerN, retireO, tick, catchupWitness },
    nondet k = 0.to(items.length()).oneOf()
    any { nondet j = 0.to(stream.length()).oneOf() restore(k, j), expire(k) },
    nondet s = 0.to(stream.length()).oneOf()
    any { restoreFanout(s), restoreNotifications(s, false), restoreNotifications(s, true) },
  }

  action fanoutStep: bool = nondet t = TERMS.oneOf() any {
    copyStep(t), commitStep(t), acquireStep(t), rebuildStep(t), writerPass(t),
    nondet ok = Set(true, false).oneOf()
    writerCopy(t, ok),
  }

  action clientStep: bool = any {
    nondet c = CONTEXTS.oneOf()
    any { readNext(c), handleLive(c), heartbeat(c), unstall(c), connect(c) },
    startN,
  }

  action systemStep: bool = any { environmentStep, fanoutStep, clientStep }

  // ------------------------------------------------------------------ fairness and the promise

  // Fairness: every action below is weakly fair, so a run stops only where none is enabled.
  // Environment events (publishing, frame loss, stalls, absence, takeover, restart, restore,
  // expiry, the clock, optional passes, catch-up's witness, N's registration and O's retirement by
  // the library) are not; a stalled handler and an absent session come back, an owner that a
  // refused write or a restore stopped restarts once no process is active or acquiring, and a pass
  // whose copy is stored lands while its writer's process runs.
  def fanoutBusy: bool =
    TERMS.exists(t => copyEnabled(t) or commitEnabled(t) or acquireEnabled(t) or rebuildEnabled(t)) or passRequired or
    fencedOut or TERMS.exists(t => fanout.passing.term == t and proc(t).role == "active")

  def clientBusy(c: str): bool = clientCanAct(c) or (c == "N" and startNEnabled)

  // A session is quiescent when fan-out and its own clients have nothing left to do, whatever
  // another session's clients do.
  def quiescentFor(s: str): bool = not(fanoutBusy) and CONTEXTS.forall(c => sessionOf(c) == s implies not(clientBusy(c)))

  def settled: bool = SESSIONS.forall(s => quiescentFor(s))

  // Each message eligible for s is delivered to s or has an explicit gap at s.
  def promiseFor(s: str): bool = everything.forall(i => eligible(s, i) implies fate.keys().contains((s, i)))

  def fateSeen(kind: str): bool = fate.keys().exists(key => fate.get(key) == kind)

  def settledWith(kind: str): bool = settled and fateSeen(kind)

  // The step of a trace module: the system's step until reached holds, then that state again.
  action traceStep(reached: bool): bool = any { all { not(reached), systemStep }, all { reached, stutter } }

  // ------------------------------------------------------------------ properties

  // The body of each property. Each row's main module declares the property under its own name
  // as one of these (README.md, "Rows"), so that no row's module imports another row's module.

  // Under the fairness of fanoutBusy and clientBusy, each eligible message is delivered or has an
  // explicit gap: retention, store_loss, context_retired or repository_withheld.
  def deliveredOrGapHolds: bool = settled implies SESSIONS.forall(s => promiseFor(s))

  // A full or stalled client window delays no other recipient: a session's promise holds once
  // fan-out and that session's own clients are done, whatever another session's client does.
  def othersUndelayedHolds: bool = SESSIONS.forall(s => quiescentFor(s) implies promiseFor(s))

  // A full client window causes no loss: no context's mailbox_seq passes a copy of its own
  // mailbox that its session neither handled nor has a gap for.
  def windowNoLossHolds: bool = CONTEXTS.forall(c =>
    client(c).sid == mailbox.sid implies items.indices().forall(a =>
      (a < client(c).mseq and items[a].ctx == c and items[a].kind == "copy") implies
        fate.keys().contains((sessionOf(c), items[a].src))))

  // An accepted quiet follow applies after takeover: a process that believes it is active holds
  // every follow record below its position in its eligibility state.
  def quietFollowAppliesHolds: bool = TERMS.forall(t =>
    proc(t).role == "active" implies range(1, proc(t).cur).foldl(true, (ok, i) =>
      ok and (src(i).kind == "follow" implies proc(t).applied.contains(i))))

  // A former owner's writes are refused: the checkpoint stored after the owner key's last write
  // is the owner's, each fan-out write in either stream carries the term of the fence in force
  // where it landed, and each stream's fences rise, each fence's term above the one before it,
  // since every activation, a restart's included, takes a new term.
  def formerOwnerRefusedHolds: bool = and {
    fanout.cp.rev > fanout.owner.rev implies fanout.cp.term == fanout.owner.term,
    items.indices().forall(a => items[a].term > 0 implies items[a].term == fenceBefore(a + 1).term),
    1.to(stream.length()).forall(i => (src(i).term > 0 and not(src(i).lost)) implies src(i).term == copyFenceBefore(i).term),
    rising(mailbox.fences),
    rising(fanout.copyFences),
  }

  // An owner that activated after the point to which a restore returned envoy_fanout or
  // ENVOY_NOTIFICATIONS stores no copy or marker until it activates again: no mailbox message
  // stored from that restore on carries the term of that activation.
  def rolledBackOwnerStoresNothingHolds: bool =
    items.indices().forall(a => a >= fanout.barredFrom implies items[a].term != fanout.activation.term)

  // A source is acknowledged only after its copies and its checkpoint are durable: no
  // acknowledgement passes the newest checkpoint stored, which a restore of envoy_fanout can
  // return to an older one, and each acknowledged source's copy step completed.
  def ackAfterDurableHolds: bool =
    fanout.acked <= max2(fanout.cp.seq, fanout.cpBefore) and 1.to(fanout.acked).forall(i => fanout.copied.contains(i))

  // Order: one partition writes each session's copies and source markers in source order; the
  // restore's markers name no source, and a repeat stored once the earlier copy expired is no new
  // copy.
  def sourceOrderHolds: bool = items.indices().forall(a => items.indices().forall(b =>
    (a < b and items[a].src > 0 and items[b].src > 0 and not(isRepeat(b)) and
      sessionOf(items[a].ctx) == sessionOf(items[b].ctx)) implies items[a].src <= items[b].src))

  // Each copy once: the mailbox stream drops a write whose id its duplicate window holds, and the
  // window holds across a restore, so no mailbox holds two unexpired messages of one kind for one
  // source; only a copy that expired is stored again, as a repeat.
  def copiesOnceHolds: bool = items.indices().forall(a => items.indices().forall(b =>
    (a < b and items[a].src > 0 and items[a].ctx == items[b].ctx and items[a].kind == items[b].kind and
      items[a].src == items[b].src) implies items[a].expired))

  // Whether mailbox message a is a repository source's copy or repository_withheld marker.
  def repositoryItem(a: int): bool =
    if (items[a].kind != "copy" and items[a].kind != "repository_withheld") false else src(items[a].src).topic == "G"

  // Whether the record at j is a pass that can decide repository message a: it covered a record of
  // the source's epoch or a later one, and names P as read, or a marker's pass names P either way.
  def decidesFor(j: int, a: int): bool =
    src(j).kind == "pass" and src(j).covered >= src(items[a].src).at and (src(j).ok or items[a].kind == "repository_withheld")

  // No late pass decides: fan-out copies a repository source only once a pass naming P as read
  // covered a record of the source's epoch or a later one, and withholds it only once a pass
  // covered such a record. A pass that covered only records of an older epoch read its names more
  // than 60 seconds before the source, whenever it landed. It accepts such a pass anywhere in the
  // stream, so it is sound only as an invariant of each state, where the stream holds only the
  // passes stored before the message: a check of the end state would let a later pass excuse it.
  def latePassDecidesNothingHolds: bool = items.indices().forall(a =>
    if (repositoryItem(a)) everything.exists(j => decidesFor(j, a)) else true)

  // The control store's invariants (README.md, "Properties"). ENVOY_CONTROL keeps one identity,
  // since no profile restores it, so its identity is current at every write.

  // ENVOY_CONTROL leads: each pass ENVOY_NOTIFICATIONS stores had, when its write was sent, the
  // decided fields of ENVOY_CONTROL's newest copy, and ENVOY_CONTROL leads by at most one pass,
  // except after a restore of ENVOY_NOTIFICATIONS, until the first pass under its new identity.
  def controlLeadsByOnePassHolds: bool = and {
    everything.forall(i =>
      if (src(i).kind != "pass") true
      else if (src(i).newest < 1) false
      else decided(fanout.control[src(i).newest - 1]) == decided(src(i))),
    lead <= 1 or (fanout.contextRecordsThrough != NO_RESTORE and deciding == Set()),
  }

  // Each record on a pass subject decodes as a link of its chain in the stream that stores it: its
  // predecessor_seq is below its own sequence and names the subject's record before it there.
  def passChainsDecodeHolds: bool = and {
    fanout.control.indices().forall(q => fanout.control[q].pred == q),
    everything.forall(i =>
      if (src(i).kind != "pass" or src(i).lost) true
      else src(i).pred < seqOf(i) and src(i).pred == passTipBefore(i)),
  }

  // Each copy's decided fields equal its pass's, so catch-up, which reads the copies, and fan-out,
  // which reads the passes, decide alike.
  def copyMatchesPassHolds: bool = everything.forall(i =>
    if (src(i).kind != "pass" or src(i).copy < 1) true
    else decided(fanout.control[src(i).copy - 1]) == decided(src(i)))

  // No witness passes against a pass that a later pass in either store supersedes: catch-up's
  // newest witness names ENVOY_CONTROL's newest copy then, and no pass ENVOY_NOTIFICATIONS stored
  // before it has a later copy.
  def witnessOnNewestPassHolds: bool = everything.forall(i =>
    if (i > fanout.witness.through or src(i).kind != "pass") true else src(i).copy <= fanout.witness.copy)

  // No source is decided against a pass that ENVOY_NOTIFICATIONS lacks: a pass of the stream
  // decides each repository message, one the stream still holds where fan-out decided under the
  // identity in force. Like latePassDecidesNothing, it is sound only as an invariant of each state.
  def decidedOnlyByStoredPassHolds: bool = items.indices().forall(a =>
    if (repositoryItem(a)) everything.exists(j => decidesFor(j, a) and (items[a].nid < notificationsId or not(src(j).lost)))
    else true)

  // No pass decides under an earlier identity: a pass naming the identity of ENVOY_NOTIFICATIONS
  // that fan-out read a repository source under decides each repository message. Like
  // latePassDecidesNothing, it is sound only as an invariant of each state.
  def noPassOfEarlierIdentityDecidesHolds: bool = items.indices().forall(a =>
    if (repositoryItem(a)) everything.exists(j => decidesFor(j, a) and src(j).nid == items[a].nid) else true)
}

// The model of the manifest's row delivery-promise: its initial states over the profiles without
// a restore, its step, its properties and the scenario tests. Each other row below checks these
// properties, or the first nine of them, over the profiles of one restore form (README.md, "Rows").
module deliveryPromise {
  import promise.*

  action init = nondet p = Set("window", "takeover", "move", "authority", "absence").oneOf() initProfile(p)
  action step = systemStep

  // The sixteen hold properties, whose bodies module promise defines. The last seven, of the
  // repository authority and the control store, are this row's and the authority restore row's
  // alone: only their profiles write a pass or publish a repository source.
  invariant deliveredOrGap = deliveredOrGapHolds
  invariant othersUndelayed = othersUndelayedHolds
  invariant windowNoLoss = windowNoLossHolds
  invariant quietFollowApplies = quietFollowAppliesHolds
  invariant formerOwnerRefused = formerOwnerRefusedHolds
  invariant ackAfterDurable = ackAfterDurableHolds
  invariant sourceOrder = sourceOrderHolds
  invariant copiesOnce = copiesOnceHolds
  invariant rolledBackOwnerStoresNothing = rolledBackOwnerStoresNothingHolds
  invariant latePassDecidesNothing = latePassDecidesNothingHolds
  invariant controlLeadsByOnePass = controlLeadsByOnePassHolds
  invariant passChainsDecode = passChainsDecodeHolds
  invariant copyMatchesPass = copyMatchesPassHolds
  invariant witnessOnNewestPass = witnessOnNewestPassHolds
  invariant decidedOnlyByStoredPass = decidedOnlyByStoredPassHolds
  invariant noPassOfEarlierIdentityDecides = noPassOfEarlierIdentityDecidesHolds

  // Witnesses that each outcome, and the mechanisms the faults break, are reachable.
  observation deliveredSeen = settledWith("delivered")
  observation retentionGapSeen = settledWith("retention")
  observation contextRetiredGapSeen = settledWith("context_retired")
  observation repositoryWithheldGapSeen = settledWith("repository_withheld")
  // After a takeover, the new owner copied a B message, which reaches O only through the quiet
  // follow accepted before the takeover, and s1 holds it.
  observation quietFollowAfterTakeoverSeen = settled and fanout.owner.term == 2 and
    items.indices().exists(a => items[a].term == 2 and items[a].kind == "copy" and
      src(items[a].src).topic == "B" and fate.keys().contains(("s1", items[a].src)))
  // N delivered, through its merged view, a copy that only O's mailbox holds and O never handled.
  observation mergedViewSeen = settled and activated("N") and client("O").st == "stopped" and
    items.indices().exists(a =>
      items[a].ctx == "O" and items[a].kind == "copy" and a + 1 > client("O").mseq and
      fate.keys().contains(("s1", items[a].src)) and fate.get(("s1", items[a].src)) == "delivered" and
      items.indices().forall(b => not(items[b].ctx == "N" and items[b].src == items[a].src)))

  // A full window discards O's buffer and repeats catch-up, while R's stalled window holds up
  // nothing of s1.
  run fullWindowTest = initProfile("window")
    .then(publish(msg("A"))).then(publish(msg("A"))).then(stall("R"))
    .then(copyStep(1)).then(commitStep(1)).then(copyStep(1)).then(commitStep(1))
    .then(readNext("O")).then(readNext("O")).then(readNext("O"))
    .expect(quiescentFor("s1") and promiseFor("s1") and not(quiescentFor("s2")) and windowNoLoss)

  // N reads its own copy of B, which O never followed, although O handled a later source:
  // the inherited source_seq skip would lose it.
  run widenedMoveTest = initProfile("move")
    .then(registerN).then(publish(msg("B"))).then(publish(msg("A")))
    .then(copyStep(1)).then(commitStep(1)).then(copyStep(1)).then(commitStep(1))
    .then(copyStep(1)).then(commitStep(1))
    .then(handleLive("O")).then(startN)
    .then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .expect(settled and promiseFor("s1") and fate.get(("s1", 2)) == "delivered")

  // A live frame before N's activation point only starts a merged read, which handles O's
  // unhandled copy before N's registration marker.
  run activationTest = initProfile("move")
    .then(publish(msg("A"))).then(registerN).then(startN).then(readNext("N"))
    .then(copyStep(1)).then(commitStep(1)).then(copyStep(1)).then(commitStep(1))
    .then(handleLive("N")).then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .expect(settled and promiseFor("s1") and fate.get(("s1", 1)) == "delivered")

  // A restore lost D3's record before fan-out copied it: O's stream_replaced marker covers it as
  // store_loss, and N's merged view reads that marker, since O's floor under the old
  // mailbox_stream_id is 0.
  run restoredFloorTest = initProfile("restore")
    .then(publish(msg("D"))).then(restore(0, 2))
    .then(rebuildStep(1)).then(rebuildStep(1)).then(rebuildStep(1))
    .then(registerN).then(copyStep(1)).then(commitStep(1)).then(copyStep(1)).then(commitStep(1))
    .then(startN)
    .then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .expect(settled and promiseFor("s1") and fate.get(("s1", 3)) == "store_loss" and copiesOnce)

  // A restore lost D3's record, and O's frame of the new stream's stream_replaced marker, at a
  // sequence below O's read_seq on the old stream, waits in O's buffer and starts a read: no
  // sequence is compared across two stream identities. The read takes the new identity and
  // reads the marker's store_loss gap.
  run restoredFrameWaitsTest = initProfile("restore")
    .then(publish(msg("D"))).then(restore(0, 2))
    .then(handleLive("O"))
    .expect(client("O").reading and client("O").live == [1] and client("O").rseq == 2)
    .then(rebuildStep(1)).then(rebuildStep(1)).then(rebuildStep(1)).then(copyStep(1)).then(commitStep(1))
    .then(readNext("O")).then(readNext("O")).then(readNext("O")).then(readNext("O")).then(readNext("O"))
    .then(readNext("O"))
    .expect(settled and promiseFor("s1") and fate.get(("s1", 3)) == "store_loss" and copiesOnce)

  // A restore lost D3's copy, which O had not handled, and kept its record: the rebuild from the
  // newest unexpired copy the restored mailbox stream holds, D2's, stores no copy of D2 again, since
  // the stream still holds O's, copies D3 again, and O delivers it.
  run rebuiltCopyTest = initProfile("restore")
    .then(publish(msg("D"))).then(copyStep(1)).then(commitStep(1)).then(restore(2, 3))
    .then(rebuildStep(1)).then(rebuildStep(1)).then(rebuildStep(1))
    .then(readNext("O")).then(readNext("O")).then(readNext("O")).then(readNext("O"))
    .then(readNext("O")).then(readNext("O")).then(readNext("O"))
    .expect(settled and promiseFor("s1") and fate.get(("s1", 3)) == "delivered" and copiesOnce)

  // N's registration marker, stored before the restore, is kept at sequence 3, at or below
  // restored_through 4, and activates no context. The restore also keeps O's copy of D4 and loses
  // N's copy and D4's record, so no store_loss covers D4. N activates at the first
  // rebuild_complete above restored_through, and its merged view reads O's kept copy of D4 on the
  // way; activated at its kept marker, N would leave its merged view before that copy.
  run keptMarkerActivationTest = initProfile("restore")
    .then(registerN).then(copyStep(1)).then(commitStep(1)).then(startN)
    .then(publish(msg("D"))).then(copyStep(1)).then(commitStep(1))
    .then(restore(4, 3)).then(rebuildStep(1)).then(rebuildStep(1))
    .then(readNext("N"))
    .expect(client("N").restoredThrough == 4 and itemAt(3).ctx == "N" and itemAt(3).kind == "register" and
      actPoint("N") == 8 and itemAt(8).kind == "rebuild_complete")
    .then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .expect(client("N").rseq == 3 and not(activated("N")))
    .then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .expect(settled and promiseFor("s1") and fate.get(("s1", 4)) == "delivered" and activated("N") and copiesOnce)

  // N registers, writing its position under mailbox_stream_id 1, and B follows. The restore loses
  // B's record before fan-out applies N's registration, so O's marker covers nothing, since O does
  // not accept B, and N's mailbox gets no rebuild_complete. N's first read under the new identity
  // is its stream_replaced gap, which covers B as store_loss. Fan-out stores N's registration
  // marker after the rebuild, at sequence 5, above restored_through 2, and N's own
  // stream_replaced marker right after it, since N's registration committed before the restore;
  // N activates at its registration marker.
  run markerAboveRestoreActivationTest = initProfile("restore")
    .then(registerN).then(publish(msg("B"))).then(restore(2, 3)).then(rebuildStep(1)).then(rebuildStep(1))
    .then(copyStep(1)).then(commitStep(1)).then(copyStep(1)).then(commitStep(1)).then(startN)
    .expect(client("N").sid == 1 and itemAt(3).ctx == "O" and itemAt(3).kind == "stream_replaced" and itemAt(3).cover == Set() and
      itemAt(6).ctx == "N" and itemAt(6).kind == "stream_replaced" and itemAt(6).cover == Set(4))
    .then(readNext("N"))
    .expect(client("N").restoredThrough == 2 and client("N").streamGaps == 1 and fate.get(("s1", 4)) == "store_loss" and
      actPoint("N") == 5 and itemAt(5).kind == "register")
    .then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .expect(client("N").rseq == 3 and not(activated("N")))
    .then(readNext("N"))
    .expect(client("N").rseq == 5 and activated("N"))
    .then(readNext("N")).then(readNext("N"))
    .expect(settled and promiseFor("s1") and copiesOnce)

  // A restore of ENVOY_NOTIFICATIONS alone loses D4's record after fan-out applied N's
  // registration. The mailbox stream keeps its identity, so no client sees a new one; the
  // stream_replaced markers in O's and N's mailboxes cover D4, and the rebuild from N's
  // registration, the newest source the mailbox stream holds, writes rebuild_complete in both.
  run notificationsRestoreTest = initProfile("notificationsRestore")
    .then(registerN).then(copyStep(1)).then(commitStep(1)).then(publish(msg("D")))
    .then(restoreNotifications(3, false))
    .expect(mailbox.sid == 1 and fanout.rebuildAt == 3 and fanout.rebuildTo == 4 and
      itemAt(5).ctx == "N" and itemAt(5).kind == "stream_replaced" and itemAt(5).cover == Set(4))
    .then(rebuildStep(1)).then(rebuildStep(1)).then(copyStep(1)).then(commitStep(1))
    .then(startN).then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .expect(settled and promiseFor("s1") and fate.get(("s1", 4)) == "store_loss" and
      client("N").streamGaps == 0 and sourceOrder and copiesOnce)

  // A restore of ENVOY_NOTIFICATIONS alone loses B, which only N accepts, before fan-out applies
  // N's registration: O's marker covers nothing, and N sees no new mailbox_stream_id. N's
  // registration committed before the restore, so fan-out stores N's stream_replaced marker right
  // after its registration marker, and it covers B.
  run notificationsOnlyPathTest = initProfile("notificationsRestore")
    .then(registerN).then(publish(msg("B"))).then(restoreNotifications(3, false))
    .then(rebuildStep(1)).then(rebuildStep(1))
    .then(copyStep(1)).then(commitStep(1)).then(copyStep(1)).then(commitStep(1))
    .then(startN)
    .then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .expect(settled and promiseFor("s1") and fate.get(("s1", 4)) == "store_loss" and mailbox.sid == 1 and
      client("N").streamGaps == 0 and itemAt(3).ctx == "O" and itemAt(3).kind == "stream_replaced" and
      itemAt(3).cover == Set() and itemAt(5).ctx == "N" and itemAt(5).kind == "register" and
      itemAt(6).ctx == "N" and itemAt(6).kind == "stream_replaced" and itemAt(6).cover == Set(4) and copiesOnce)

  // A restore of ENVOY_NOTIFICATIONS alone loses N's registration record and B after it, before
  // fan-out applies the registration; the source lands the record again at 5, above
  // restored_through 2. The registration committed before the restore, so fan-out stores N's
  // stream_replaced marker right after the registration marker of the record at 5, and it covers
  // B. N keeps its first pair (README.md, "What it leaves out"), so it reads its merged view.
  run relandedRegistrationTest = initProfile("notificationsRestore")
    .then(registerN).then(publish(msg("B"))).then(restoreNotifications(2, false))
    .expect(src(3).lost and src(4).lost and src(5).kind == "register" and src(5).rev == 3 and not(src(5).lost))
    .then(rebuildStep(1)).then(rebuildStep(1))
    .then(copyStep(1)).then(commitStep(1)).then(copyStep(1)).then(commitStep(1)).then(copyStep(1)).then(commitStep(1))
    .expect(itemAt(5).ctx == "N" and itemAt(5).kind == "register" and itemAt(5).src == 5 and
      itemAt(6).ctx == "N" and itemAt(6).kind == "stream_replaced" and itemAt(6).cover == Set(4))
    .then(startN)
    .then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .expect(settled and promiseFor("s1") and fate.get(("s1", 4)) == "store_loss" and client("N").reg == 3 and copiesOnce)

  // The same restore loses N's registration R1 and B, but the library registers N again before
  // the source lands R1 again, so the source lands the replacing registration alone, at 5 with
  // revision 5, above context_records_through 4, and fan-out never applies R1. N's head held R1
  // at the restore, so the restore affects N: fan-out stores N's stream_replaced marker right
  // after the registration marker of the replacement, and it covers B. Judged by the
  // replacement's own revision, N would get no marker and B no gap.
  run replacedRegistrationTest = initProfile("notificationsRestore")
    .then(registerN).then(publish(msg("B"))).then(restoreNotifications(2, true))
    .expect(src(3).lost and src(4).lost and src(5).kind == "register" and src(5).rev == 5 and
      not(src(5).lost) and stream.length() == 5 and affectedBy("N", 4) and fanout.contextRecordsThrough == 4)
    .then(rebuildStep(1)).then(rebuildStep(1))
    .then(copyStep(1)).then(commitStep(1)).then(copyStep(1)).then(commitStep(1)).then(copyStep(1)).then(commitStep(1))
    .expect(itemAt(5).ctx == "N" and itemAt(5).kind == "register" and itemAt(5).src == 5 and
      itemAt(6).ctx == "N" and itemAt(6).kind == "stream_replaced" and itemAt(6).cover == Set(4))
    .then(startN)
    .then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .expect(settled and promiseFor("s1") and fate.get(("s1", 4)) == "store_loss" and client("N").reg == 5 and copiesOnce)

  // A restore of envoy_fanout returns its checkpoint and context state to before N's
  // registration: the rebuild stores no copy of D2 again, since the mailbox stream holds O's,
  // applies N's registration again, and N gets its own copy of D4.
  run fanoutRestoreTest = initProfile("restore")
    .then(registerN).then(copyStep(1)).then(commitStep(1))
    .then(restoreFanout(1)).then(rebuildStep(1)).then(rebuildStep(1)).then(rebuildStep(1))
    .then(publish(msg("D"))).then(copyStep(1)).then(commitStep(1))
    .then(startN).then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .expect(settled and promiseFor("s1") and fate.get(("s1", 4)) == "delivered" and sourceOrder and
      not(items.indices().exists(b => isRepeat(b))) and copiesOnce)

  // The owner copied D3 past its checkpoint, then restarted under term 2, installing new fences:
  // its position returns to the checkpoint. A restore that keeps two messages loses O's copy of
  // D3, keeps its record and puts back the mailbox fence from before the restart, so the owner
  // stops, and the forced restart takes term 3 from its checkpoint. The rebuild stores no copy of
  // D2 again, since the restored stream holds O's, and stops at the checkpoint, not at the
  // position the owner had reached before the restart; normal copying after rebuild_complete
  // copies D3 again.
  run restartRestoreTest = initProfile("restartRestore")
    .then(publish(msg("D"))).then(copyStep(1)).then(restartOwner).then(restore(2, 3))
    .expect(proc(2).role == "stopped" and items.length() == 2)
    .then(restartOwner)
    .expect(fanout.owner.term == 3 and fanout.rebuildAt == 2 and fanout.rebuildTo == 3)
    .then(rebuildStep(3)).then(rebuildStep(3)).then(copyStep(3)).then(commitStep(3))
    .then(readNext("O")).then(readNext("O")).then(readNext("O")).then(readNext("O"))
    .then(readNext("O")).then(readNext("O")).then(readNext("O"))
    .expect(settled and promiseFor("s1") and fate.get(("s1", 3)) == "delivered" and sourceOrder and copiesOnce)

  // The owner stored N's registration marker and restarted under term 2 before its checkpoint
  // took the registration: its position and context state return to the checkpoint. The restore
  // of envoy_fanout to checkpoint 1, whose snapshot predates the restart, puts back the owner key
  // of term 1, so the owner stops, and the forced restart takes term 3 from the restored
  // checkpoint, not from the position the owner had reached before the restart. Normal copying
  // after rebuild_complete applies N's registration again, dropping the marker the mailbox stream
  // holds, and N gets its own copy of D4.
  run restartFanoutRestoreTest = initProfile("restartFanoutRestore")
    .then(registerN).then(copyStep(1)).then(restartOwner).then(restoreFanout(1))
    .expect(proc(2).role == "stopped" and fanout.owner == START_OWNER and fanout.cp.seq == 1)
    .then(restartOwner)
    .expect(fanout.owner.term == 3 and proc(3).cur == 2 and fanout.rebuildAt == 3 and fanout.rebuildTo == 2)
    .then(rebuildStep(3)).then(copyStep(3)).then(commitStep(3)).then(copyStep(3)).then(commitStep(3))
    .then(publish(msg("D"))).then(copyStep(3)).then(commitStep(3))
    .then(startN).then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .expect(settled and promiseFor("s1") and fate.get(("s1", 4)) == "delivered" and sourceOrder and
      not(items.indices().exists(b => isRepeat(b))) and copiesOnce)

  // Fan-out's restartTrace path. N registers and D4 follows; the owner stores N's registration
  // marker, then restarts, an activation under a new term, 2, whose copy fence sits after record 4
  // and whose mailbox fence at sequence 3, and term 2's process passes the registration again
  // while term 1's is retired. A restore that keeps three messages and three records returns
  // ENVOY_NOTIFICATIONS to before that activation: it keeps the restart's mailbox fence but loses
  // its copy fence, so the owner stops with no stream_replaced marker stored. The forced restart
  // activates term 3, above every fence: it marks O, which its checkpoint registers, at once, and
  // normal copying marks N right after it applies N's registration again. Its rebuild starts at D2,
  // the newest copy the restored stream holds, since fan-out reads only the partition's copies, not
  // N's registration marker, and drops D2's copy, which O's mailbox holds, before rebuild_complete.
  // A restart that kept term 1 would keep its copy fence's term across the restore and go on
  // marking O and N.
  run restoredCopyFenceTest = initProfile("restartRestore")
    .then(registerN).then(publish(msg("D"))).then(copyStep(1)).then(restartOwner)
    .expect(fanout.owner == { term: 2, phase: "active", rev: 3 } and proc(1).role == "retired" and
      proc(2).role == "active" and proc(2).cur == 3 and copyFence == { term: 2, at: 4 } and
      mboxFence == { term: 2, at: 3 } and formerOwnerRefused)
    .then(copyStep(2)).then(startN).then(restore(3, 3))
    .expect(proc(2).role == "stopped" and items.length() == 3 and mboxFence == { term: 2, at: 3 } and
      copyFence == { term: 1, at: 0 } and fanout.barredFrom == 3 and fencedOut and rolledBackOwnerStoresNothing)
    .then(restartOwner)
    .expect(fanout.owner.term == 3 and proc(3).role == "active" and copyFence == { term: 3, at: 4 } and
      mboxFence == { term: 3, at: 3 } and itemAt(4).ctx == "O" and itemAt(4).kind == "stream_replaced" and
      itemAt(4).cover == Set(4) and fanout.rebuildAt == 2 and fanout.rebuildTo == 3 and formerOwnerRefused and
      rolledBackOwnerStoresNothing)
    .then(rebuildStep(3)).then(rebuildStep(3)).then(copyStep(3)).then(commitStep(3)).then(copyStep(3)).then(commitStep(3))
    .expect(itemAt(6).ctx == "N" and itemAt(6).kind == "stream_replaced" and itemAt(6).cover == Set(4))
    .then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .expect(settled and promiseFor("s1") and fate.get(("s1", 4)) == "store_loss" and formerOwnerRefused and
      rolledBackOwnerStoresNothing and copiesOnce)

  // N registers and D4 follows; the owner commits N's registration as checkpoint 3, copies D4,
  // restarts under term 2 and commits D4 as checkpoint 4. A restore of envoy_fanout to checkpoint
  // 1, whose snapshot predates the restart's owner-key write, puts back the owner key of term 1,
  // so the owner stops with no write, and the forced restart takes term 3, above every fence,
  // from the restored checkpoint: normal copying applies N's registration again and drops each
  // copy the mailbox stream holds. On the way it checks each comparison the revisions keep: the
  // live process's orev equals the owner key's revision, so its compare-and-set lands, and the
  // stopped one's does not; a checkpoint is above the owner key's revision exactly when it was
  // stored after that write; the restore puts back the newest owner key at or below the restored
  // checkpoint's revision; and the restart's activation is above checkpoint 1's revision and not
  // above checkpoint 4's.
  run restoredOwnerKeyTest = initProfile("restartFanoutRestore")
    .then(registerN).then(publish(msg("D"))).then(copyStep(1)).then(commitStep(1)).then(copyStep(1))
    .expect(fanout.cp == { seq: 3, applied: Set(3), term: 1, rev: 2 } and fanout.cp.rev > fanout.owner.rev and
      proc(1).orev == fanout.owner.rev)
    .then(restartOwner)
    .expect(fanout.owner == { term: 2, phase: "active", rev: 3 } and proc(2).orev == fanout.owner.rev and
      not(fanout.cp.rev > fanout.owner.rev))
    .then(copyStep(2)).then(commitStep(2))
    .expect(fanout.cp == { seq: 4, applied: Set(3), term: 2, rev: 4 } and fanout.cp.rev > fanout.owner.rev and
      ownerAt(fanout.cpRevs.get(3)) == START_OWNER and ownerAt(fanout.cpRevs.get(4)) == fanout.owner and
      fanout.activation.rev > fanout.cpRevs.get(1) and not(fanout.activation.rev > fanout.cpRevs.get(4)))
    .then(restoreFanout(1))
    .expect(proc(2).role == "stopped" and fanout.owner == START_OWNER and proc(2).orev != fanout.owner.rev and
      fanout.cp == { seq: 1, applied: Set(), term: 1, rev: 2 } and fanout.cp.rev > fanout.owner.rev and
      fanout.cp.term == fanout.owner.term and items.length() == 5 and fencedOut and
      fanout.barredFrom == 5 and rolledBackOwnerStoresNothing)
    .then(restartOwner)
    .expect(fanout.owner == { term: 3, phase: "active", rev: 5 } and proc(3).orev == fanout.owner.rev and
      not(fanout.cp.rev > fanout.owner.rev) and proc(3).cur == 2 and
      copyFence.term == 3 and mboxFence.term == 3 and formerOwnerRefused and rolledBackOwnerStoresNothing)
    .then(rebuildStep(3)).then(copyStep(3)).then(commitStep(3)).then(copyStep(3)).then(commitStep(3))
    .then(copyStep(3)).then(commitStep(3))
    .then(startN).then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .expect(settled and promiseFor("s1") and fate.get(("s1", 4)) == "delivered" and sourceOrder and
      not(items.indices().exists(b => isRepeat(b))) and formerOwnerRefused and rolledBackOwnerStoresNothing and copiesOnce)

  // N registers and the owner stores N's registration marker, restarts under term 2 and commits
  // the registration. A restore of envoy_fanout to checkpoint 0 puts back the owner key of term 1,
  // so the owner stops, and the forced restart takes term 3 from checkpoint 0 with nothing to
  // rebuild. O's copy of D1 expires by its TTL before normal copying reaches D1 again: the
  // duplicate window holds no expired copy's id, so the copy is stored again, as a repeat that
  // s1's digest record answers as already applied, while D2's unexpired copy and N's marker are
  // dropped.
  run expiredCopyStoredAgainTest = initProfile("restartFanoutRestore")
    .then(registerN).then(tick).then(copyStep(1)).then(restartOwner).then(copyStep(2)).then(startN)
    .then(commitStep(2)).then(readNext("N")).then(restoreFanout(0)).then(restartOwner).then(readNext("N"))
    .then(expire(1)).then(publish(msg("D"))).then(rebuildStep(3))
    .expect(fanout.owner.term == 3 and proc(3).cur == 1 and itemAt(1).expired and items.length() == 4)
    .then(copyStep(3))
    .expect(items.length() == 5 and itemAt(5).ctx == "O" and itemAt(5).kind == "copy" and itemAt(5).src == 1 and
      not(itemAt(5).expired) and isRepeat(4) and copiesOnce)
    .then(commitStep(3)).then(copyStep(3)).then(commitStep(3)).then(copyStep(3)).then(commitStep(3))
    .expect(items.length() == 5)
    .then(copyStep(3)).then(commitStep(3)).then(handleLive("N"))
    .expect(settled and promiseFor("s1") and fate.get(("s1", 4)) == "delivered" and copiesOnce and deliveredOrGap and
      sourceOrder)

  // N registered above the checkpoint, and the owner restarted under term 2 after it stored N's
  // registration marker, then passed the registration again. A restore that keeps two messages
  // puts back the mailbox fence from before the restart, so the owner stops. The forced restart
  // takes term 3 from its checkpoint, which registers only O, so only O's mailbox gets a
  // stream_replaced marker at once and a rebuild_complete. Normal copying stores N's registration
  // marker again, above restored_through, N's stream_replaced marker right after it, since N's
  // registration committed before the restore, and N's copy of D4 after them. N's first read
  // under the new mailbox_stream_id starts its view again from the new stream's first message, and
  // N reads its merged view up to that marker, its activation point, then its own mailbox.
  run forcedRestartTest = initProfile("restartRestore")
    .then(registerN).then(startN).then(copyStep(1)).then(restartOwner).then(copyStep(2)).then(restore(2, 3))
    .expect(proc(2).role == "stopped" and items.length() == 2 and
      mboxFence == { term: 1, at: 0 } and proc(2).fence == 3 and formerOwnerRefused)
    .then(restartOwner)
    .expect(proc(3).cur == 3 and fanout.rebuildAt == 2 and fanout.rebuildTo == 3 and
      itemAt(3).ctx == "O" and itemAt(3).kind == "stream_replaced")
    .then(rebuildStep(3)).then(rebuildStep(3)).then(copyStep(3)).then(commitStep(3))
    .then(publish(msg("D"))).then(copyStep(3)).then(commitStep(3))
    .expect(itemAt(5).ctx == "N" and itemAt(5).kind == "register" and
      itemAt(6).ctx == "N" and itemAt(6).kind == "stream_replaced" and
      itemAt(8).ctx == "N" and itemAt(8).kind == "copy" and itemAt(8).src == 4)
    .then(readNext("N"))
    .expect(client("N").sid == mailbox.sid and client("N").restoredThrough == 2 and
      client("N").rseq == 0 and client("N").mseq == 0 and client("N").srcSeq == 0 and
      client("N").accAt == -1 and client("N").streamGaps == 1 and actPoint("N") == 5)
    .then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .expect(client("N").rseq == 5 and activated("N"))
    .then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .expect(settled and promiseFor("s1") and fate.get(("s1", 4)) == "delivered" and sourceOrder and formerOwnerRefused and
      copiesOnce)

  // A restore that keeps the fences the restart installed, its mailbox fence at sequence 3 and
  // its copy fence after record 3, leaves the owner's writes landing: it stores O's
  // stream_replaced marker at once and stays active.
  run keptFenceTest = initProfile("restartRestore")
    .then(publish(msg("D"))).then(copyStep(1)).then(restartOwner).then(restore(3, 3))
    .expect(proc(2).role == "active" and mboxFence == { term: 2, at: 3 } and holdsMboxFence(2) and
      copyFence == { term: 2, at: 3 } and formerOwnerRefused and copiesOnce)

  // The new owner recovers a quiet follow from the checkpoint and copies the next B message;
  // the former owner's next state batch is refused.
  run quietFollowTest = initProfile("takeover")
    .then(publish(follow("O", "B"))).then(copyStep(1)).then(commitStep(1))
    .then(takeover).then(installCopyFence(2)).then(installMailboxFence(2)).then(activate(2))
    .then(publish(msg("B"))).then(copyStep(2)).then(commitStep(2)).then(handleLive("O"))
    .then(copyStep(1)).then(commitStep(1))
    .expect(settled and promiseFor("s1") and proc(1).role == "stopped" and quietFollowApplies and formerOwnerRefused)

  // A repository source waits for the first pass after it, which names P as failed: P is stale
  // for the source, which R gets as a repository_withheld gap.
  run withheldTest = initProfile("authority")
    .then(publish(msg("G"))).then(writerCopy(1, false)).then(writerPass(1))
    .then(copyStep(1)).then(commitStep(1)).then(copyStep(1)).then(commitStep(1))
    .then(handleLive("R"))
    .expect(settled and promiseFor("s2") and fate.get(("s2", 1)) == "repository_withheld")

  // A pass before a repository source that covered a record of the source's epoch decides for it:
  // the pass after G1 covers G1 and names P as failed, so P is stale for G3 with no pass after it,
  // and R gets G3's repository_withheld gap.
  run earlierPassWithheldTest = initProfile("authority")
    .then(publish(msg("G"))).then(writerCopy(1, false)).then(writerPass(1)).then(publish(msg("G")))
    .expect(src(2).covered == 0 and src(3).at == 0 and not(held(3)))
    .then(copyStep(1)).then(commitStep(1)).then(handleLive("R"))
    .then(copyStep(1)).then(commitStep(1)).then(copyStep(1)).then(commitStep(1)).then(handleLive("R"))
    .expect(settled and promiseFor("s2") and fate.get(("s2", 3)) == "repository_withheld")

  // The run's first pass covers the set in force's pass, an epoch before the run, so it decides
  // nothing for G2 in its own epoch, and G2 waits for the next pass. That pass covers G2 but lands
  // after the tick, in G4's epoch: it landed late, decides nothing for G4, and G4 waits again.
  run latePassTest = initProfile("authority")
    .then(writerCopy(1, true)).then(writerPass(1)).then(publish(msg("G"))).then(copyStep(1)).then(commitStep(1))
    .expect(held(2) and passRequired)
    .then(tick).then(writerCopy(1, true)).then(writerPass(1)).then(publish(msg("G")))
    .expect(src(3).at == 1 and src(3).covered == 0 and not(held(2)) and held(4))
    .then(copyStep(1)).then(commitStep(1)).then(copyStep(1)).then(commitStep(1))
    .expect(proc(1).cur == 4 and not(copyEnabled(1)) and passRequired and latePassDecidesNothing)

  // A pass is stored first as its copy in ENVOY_CONTROL. Term 1 stores its copy, and the
  // takeover's copy fence refuses its pass record, which stops it, so ENVOY_CONTROL leads by that
  // pass; term 2's activation takes the lead over and stores the copy's pass under its own term.
  run leadRepairTest = initProfile("takeover")
    .then(writerCopy(1, true)).then(takeover).then(installCopyFence(2)).then(writerPass(1))
    .expect(proc(1).role == "stopped" and stream.length() == 0 and fanout.control.length() == 1)
    .then(installMailboxFence(2)).then(activate(2))
    .expect(stream.length() == 1 and src(1).kind == "pass" and src(1).term == 2 and src(1).ok and src(1).copy == 1 and
      controlLeadsByOnePass and passChainsDecode and copyMatchesPass)
    .then(catchupWitness)
    .expect(fanout.witness == { copy: 1, through: 1 } and witnessOnNewestPass)

  // A restore of ENVOY_NOTIFICATIONS that loses P2 meets the owner's next pass in flight, whose
  // copy ENVOY_CONTROL stores: its pass write gets no answer under the restore's writer hold, and
  // the owner stops, with ENVOY_CONTROL two passes ahead. The forced restart's owner stores no copy
  // of the earlier identity, and G1 waits for its first pass under the new one, which names no
  // predecessor, since the restored stream holds no pass, and takes P2's sequence.
  run restoredLeadTest = initProfile("notificationsRestoreAuthority")
    .then(publish(msg("G"))).then(writerCopy(1, true)).then(writerPass(1))
    .then(copyStep(1)).then(commitStep(1)).then(copyStep(1)).then(commitStep(1))
    .then(writerCopy(1, true)).then(restoreNotifications(1, false))
    .expect(proc(1).role == "stopped" and src(2).lost and fanout.control.length() == 2 and controlLeadsByOnePass)
    .then(restartOwner)
    .expect(stream.length() == 2 and held(1))
    .then(writerCopy(2, true)).then(writerPass(2))
    .expect(seqOf(3) == 2 and src(3).pred == 0 and src(3).nid == 2 and not(held(1)) and
      controlLeadsByOnePass and passChainsDecode)

  // The restore keeps P2, a pass of the earlier identity, which decides nothing under the new one:
  // G1 waits for the first pass under the new identity, and its copy names that identity.
  run restoredPassDecidesNothingTest = initProfile("notificationsRestoreAuthority")
    .then(publish(msg("G"))).then(writerCopy(1, true)).then(writerPass(1)).then(restoreNotifications(2, false))
    .expect(not(src(2).lost) and src(2).nid == 1 and held(1))
    .then(rebuildStep(1)).then(writerCopy(1, true)).then(writerPass(1)).then(copyStep(1)).then(commitStep(1))
    .expect(itemAt(items.length()).kind == "copy" and itemAt(items.length()).src == 1 and
      itemAt(items.length()).nid == 2 and noPassOfEarlierIdentityDecides and decidedOnlyByStoredPass)

  // O returns after the retention period: its expired copy gets a retention gap, and the source
  // published while its context was retired gets a context_retired gap.
  run absenceTest = initProfile("absence")
    .then(publish(msg("A"))).then(copyStep(1)).then(commitStep(1))
    .then(goOff("O")).then(tick).then(expire(1)).then(absenceRetire(1, "O", 0))
    .then(publish(msg("A"))).then(copyStep(1)).then(commitStep(1)).then(copyStep(1)).then(commitStep(1))
    .then(connect("O")).then(readNext("O")).then(copyStep(1)).then(commitStep(1))
    .then(handleLive("O")).then(readNext("O")).then(readNext("O"))
    .expect(settled and promiseFor("s1") and fate.get(("s1", 1)) == "retention" and fate.get(("s1", 3)) == "context_retired")

  // A copy of O's expired unread before N registered: N's first watermark is the older of its
  // registration's and O's, so N's first read reports the retention gap its merged view passes.
  run scopeWatermarkTest = initProfile("move")
    .then(publish(msg("A"))).then(copyStep(1)).then(commitStep(1)).then(tick).then(expire(1))
    .then(registerN).then(copyStep(1)).then(commitStep(1)).then(startN)
    .then(readNext("N")).then(readNext("N"))
    .expect(settled and promiseFor("s1") and fate.get(("s1", 1)) == "retention")

  // O's copy of D3 expired unread, and a restore keeps it and loses D3's record, so no marker
  // covers D3. The new mailbox_stream_id voids O's watermark, so O's first read under it reports
  // the retention gap of the kept copy. The rebuild starts at D2, the newest unexpired copy the
  // restored stream holds, so it passes D2, whose copy the stream holds, and D3, whose record the
  // restore lost, before rebuild_complete.
  run restoredWatermarkTest = initProfile("restore")
    .then(publish(msg("D"))).then(copyStep(1)).then(commitStep(1)).then(tick).then(expire(3))
    .then(restore(3, 2))
    .expect(fanout.rebuildAt == 2 and fanout.rebuildTo == 4)
    .then(rebuildStep(1)).then(rebuildStep(1)).then(rebuildStep(1))
    .then(readNext("O")).then(readNext("O")).then(readNext("O")).then(readNext("O")).then(readNext("O"))
    .then(readNext("O"))
    .expect(settled and promiseFor("s1") and fate.get(("s1", 3)) == "retention" and copiesOnce)
}

// The rows of the restore profiles: each declares deliveryPromise's first nine properties, since a
// restore profile writes no pass and publishes no repository source, over one split
// profile (SPLITS), with the witnesses that split reaches, so that each row's TLC run fits the ci
// limit on CI's legs. Each takes the bodies from module promise, as deliveryPromise does, and
// imports no other row's module: `quint compile --target=tlaplus`, which TLC reads, fails to
// flatten a module that imports deliveryPromise under a name.

module restoreStreamsDirectUnregisteredRow {
  import promise.*

  action init = initProfile("restoreStreamsDirectUnregistered")
  action step = systemStep

  invariant deliveredOrGap = deliveredOrGapHolds
  invariant othersUndelayed = othersUndelayedHolds
  invariant windowNoLoss = windowNoLossHolds
  invariant quietFollowApplies = quietFollowAppliesHolds
  invariant formerOwnerRefused = formerOwnerRefusedHolds
  invariant ackAfterDurable = ackAfterDurableHolds
  invariant sourceOrder = sourceOrderHolds
  invariant copiesOnce = copiesOnceHolds
  invariant rolledBackOwnerStoresNothing = rolledBackOwnerStoresNothingHolds
  observation deliveredSeen = settledWith("delivered")
  observation retentionGapSeen = settledWith("retention")
  observation storeLossGapSeen = settledWith("store_loss")
}

module restoreStreamsDirectRegisteredRow {
  import promise.*

  action init = initProfile("restoreStreamsDirectRegistered")
  action step = systemStep

  invariant deliveredOrGap = deliveredOrGapHolds
  invariant othersUndelayed = othersUndelayedHolds
  invariant windowNoLoss = windowNoLossHolds
  invariant quietFollowApplies = quietFollowAppliesHolds
  invariant formerOwnerRefused = formerOwnerRefusedHolds
  invariant ackAfterDurable = ackAfterDurableHolds
  invariant sourceOrder = sourceOrderHolds
  invariant copiesOnce = copiesOnceHolds
  invariant rolledBackOwnerStoresNothing = rolledBackOwnerStoresNothingHolds
  observation deliveredSeen = settledWith("delivered")
  observation retentionGapSeen = settledWith("retention")
  observation storeLossGapSeen = settledWith("store_loss")
}

module restoreStreamsTopicRow {
  import promise.*

  action init = initProfile("restoreStreamsTopic")
  action step = systemStep

  invariant deliveredOrGap = deliveredOrGapHolds
  invariant othersUndelayed = othersUndelayedHolds
  invariant windowNoLoss = windowNoLossHolds
  invariant quietFollowApplies = quietFollowAppliesHolds
  invariant formerOwnerRefused = formerOwnerRefusedHolds
  invariant ackAfterDurable = ackAfterDurableHolds
  invariant sourceOrder = sourceOrderHolds
  invariant copiesOnce = copiesOnceHolds
  invariant rolledBackOwnerStoresNothing = rolledBackOwnerStoresNothingHolds
  observation deliveredSeen = settledWith("delivered")
  observation retentionGapSeen = settledWith("retention")
  observation storeLossGapSeen = settledWith("store_loss")
}

// A restore of envoy_fanout loses no record, so the rows that restore it reach no store_loss gap.
module restoreFanoutRow {
  import promise.*

  action init = initProfile("restoreFanout")
  action step = systemStep

  invariant deliveredOrGap = deliveredOrGapHolds
  invariant othersUndelayed = othersUndelayedHolds
  invariant windowNoLoss = windowNoLossHolds
  invariant quietFollowApplies = quietFollowAppliesHolds
  invariant formerOwnerRefused = formerOwnerRefusedHolds
  invariant ackAfterDurable = ackAfterDurableHolds
  invariant sourceOrder = sourceOrderHolds
  invariant copiesOnce = copiesOnceHolds
  invariant rolledBackOwnerStoresNothing = rolledBackOwnerStoresNothingHolds
  observation deliveredSeen = settledWith("delivered")
  observation retentionGapSeen = settledWith("retention")
}

module notificationsRestoreDirectRow {
  import promise.*

  action init = initProfile("notificationsRestoreDirect")
  action step = systemStep

  invariant deliveredOrGap = deliveredOrGapHolds
  invariant othersUndelayed = othersUndelayedHolds
  invariant windowNoLoss = windowNoLossHolds
  invariant quietFollowApplies = quietFollowAppliesHolds
  invariant formerOwnerRefused = formerOwnerRefusedHolds
  invariant ackAfterDurable = ackAfterDurableHolds
  invariant sourceOrder = sourceOrderHolds
  invariant copiesOnce = copiesOnceHolds
  invariant rolledBackOwnerStoresNothing = rolledBackOwnerStoresNothingHolds
  observation deliveredSeen = settledWith("delivered")
  observation retentionGapSeen = settledWith("retention")
  observation storeLossGapSeen = settledWith("store_loss")
}

module notificationsRestoreTopicRow {
  import promise.*

  action init = initProfile("notificationsRestoreTopic")
  action step = systemStep

  invariant deliveredOrGap = deliveredOrGapHolds
  invariant othersUndelayed = othersUndelayedHolds
  invariant windowNoLoss = windowNoLossHolds
  invariant quietFollowApplies = quietFollowAppliesHolds
  invariant formerOwnerRefused = formerOwnerRefusedHolds
  invariant ackAfterDurable = ackAfterDurableHolds
  invariant sourceOrder = sourceOrderHolds
  invariant copiesOnce = copiesOnceHolds
  invariant rolledBackOwnerStoresNothing = rolledBackOwnerStoresNothingHolds
  observation deliveredSeen = settledWith("delivered")
  observation retentionGapSeen = settledWith("retention")
  observation storeLossGapSeen = settledWith("store_loss")
}

module restartRestoreDirectKeptRow {
  import promise.*

  action init = initProfile("restartRestoreDirectKept")
  action step = systemStep

  invariant deliveredOrGap = deliveredOrGapHolds
  invariant othersUndelayed = othersUndelayedHolds
  invariant windowNoLoss = windowNoLossHolds
  invariant quietFollowApplies = quietFollowAppliesHolds
  invariant formerOwnerRefused = formerOwnerRefusedHolds
  invariant ackAfterDurable = ackAfterDurableHolds
  invariant sourceOrder = sourceOrderHolds
  invariant copiesOnce = copiesOnceHolds
  invariant rolledBackOwnerStoresNothing = rolledBackOwnerStoresNothingHolds
  observation deliveredSeen = settledWith("delivered")
  observation retentionGapSeen = settledWith("retention")
  observation storeLossGapSeen = settledWith("store_loss")
}

module restartRestoreDirectOlderUnregisteredRow {
  import promise.*

  action init = initProfile("restartRestoreDirectOlderUnregistered")
  action step = systemStep

  invariant deliveredOrGap = deliveredOrGapHolds
  invariant othersUndelayed = othersUndelayedHolds
  invariant windowNoLoss = windowNoLossHolds
  invariant quietFollowApplies = quietFollowAppliesHolds
  invariant formerOwnerRefused = formerOwnerRefusedHolds
  invariant ackAfterDurable = ackAfterDurableHolds
  invariant sourceOrder = sourceOrderHolds
  invariant copiesOnce = copiesOnceHolds
  invariant rolledBackOwnerStoresNothing = rolledBackOwnerStoresNothingHolds
  observation deliveredSeen = settledWith("delivered")
  observation retentionGapSeen = settledWith("retention")
  observation storeLossGapSeen = settledWith("store_loss")
}

module restartRestoreDirectOlderRegisteredCopyLostRow {
  import promise.*

  action init = initProfile("restartRestoreDirectOlderRegisteredCopyLost")
  action step = systemStep

  invariant deliveredOrGap = deliveredOrGapHolds
  invariant othersUndelayed = othersUndelayedHolds
  invariant windowNoLoss = windowNoLossHolds
  invariant quietFollowApplies = quietFollowAppliesHolds
  invariant formerOwnerRefused = formerOwnerRefusedHolds
  invariant ackAfterDurable = ackAfterDurableHolds
  invariant sourceOrder = sourceOrderHolds
  invariant copiesOnce = copiesOnceHolds
  invariant rolledBackOwnerStoresNothing = rolledBackOwnerStoresNothingHolds
  observation deliveredSeen = settledWith("delivered")
  observation retentionGapSeen = settledWith("retention")
  observation storeLossGapSeen = settledWith("store_loss")
}

module restartRestoreDirectOlderRegisteredCopyKeptK0Row {
  import promise.*

  action init = initProfile("restartRestoreDirectOlderRegisteredCopyKeptK0")
  action step = systemStep

  invariant deliveredOrGap = deliveredOrGapHolds
  invariant othersUndelayed = othersUndelayedHolds
  invariant windowNoLoss = windowNoLossHolds
  invariant quietFollowApplies = quietFollowAppliesHolds
  invariant formerOwnerRefused = formerOwnerRefusedHolds
  invariant ackAfterDurable = ackAfterDurableHolds
  invariant sourceOrder = sourceOrderHolds
  invariant copiesOnce = copiesOnceHolds
  invariant rolledBackOwnerStoresNothing = rolledBackOwnerStoresNothingHolds
  observation deliveredSeen = settledWith("delivered")
  observation retentionGapSeen = settledWith("retention")
  observation storeLossGapSeen = settledWith("store_loss")
}

module restartRestoreDirectOlderRegisteredCopyKeptK1Row {
  import promise.*

  action init = initProfile("restartRestoreDirectOlderRegisteredCopyKeptK1")
  action step = systemStep

  invariant deliveredOrGap = deliveredOrGapHolds
  invariant othersUndelayed = othersUndelayedHolds
  invariant windowNoLoss = windowNoLossHolds
  invariant quietFollowApplies = quietFollowAppliesHolds
  invariant formerOwnerRefused = formerOwnerRefusedHolds
  invariant ackAfterDurable = ackAfterDurableHolds
  invariant sourceOrder = sourceOrderHolds
  invariant copiesOnce = copiesOnceHolds
  invariant rolledBackOwnerStoresNothing = rolledBackOwnerStoresNothingHolds
  observation deliveredSeen = settledWith("delivered")
  observation retentionGapSeen = settledWith("retention")
  observation storeLossGapSeen = settledWith("store_loss")
}

module restartRestoreDirectOlderRegisteredCopyKeptK2UpRow {
  import promise.*

  action init = initProfile("restartRestoreDirectOlderRegisteredCopyKeptK2Up")
  action step = systemStep

  invariant deliveredOrGap = deliveredOrGapHolds
  invariant othersUndelayed = othersUndelayedHolds
  invariant windowNoLoss = windowNoLossHolds
  invariant quietFollowApplies = quietFollowAppliesHolds
  invariant formerOwnerRefused = formerOwnerRefusedHolds
  invariant ackAfterDurable = ackAfterDurableHolds
  invariant sourceOrder = sourceOrderHolds
  invariant copiesOnce = copiesOnceHolds
  invariant rolledBackOwnerStoresNothing = rolledBackOwnerStoresNothingHolds
  observation deliveredSeen = settledWith("delivered")
  observation retentionGapSeen = settledWith("retention")
  observation storeLossGapSeen = settledWith("store_loss")
}

module restartRestoreTopicKeptRow {
  import promise.*

  action init = initProfile("restartRestoreTopicKept")
  action step = systemStep

  invariant deliveredOrGap = deliveredOrGapHolds
  invariant othersUndelayed = othersUndelayedHolds
  invariant windowNoLoss = windowNoLossHolds
  invariant quietFollowApplies = quietFollowAppliesHolds
  invariant formerOwnerRefused = formerOwnerRefusedHolds
  invariant ackAfterDurable = ackAfterDurableHolds
  invariant sourceOrder = sourceOrderHolds
  invariant copiesOnce = copiesOnceHolds
  invariant rolledBackOwnerStoresNothing = rolledBackOwnerStoresNothingHolds
  observation deliveredSeen = settledWith("delivered")
  observation retentionGapSeen = settledWith("retention")
  observation storeLossGapSeen = settledWith("store_loss")
}

module restartRestoreTopicOlderCopyLostRow {
  import promise.*

  action init = initProfile("restartRestoreTopicOlderCopyLost")
  action step = systemStep

  invariant deliveredOrGap = deliveredOrGapHolds
  invariant othersUndelayed = othersUndelayedHolds
  invariant windowNoLoss = windowNoLossHolds
  invariant quietFollowApplies = quietFollowAppliesHolds
  invariant formerOwnerRefused = formerOwnerRefusedHolds
  invariant ackAfterDurable = ackAfterDurableHolds
  invariant sourceOrder = sourceOrderHolds
  invariant copiesOnce = copiesOnceHolds
  invariant rolledBackOwnerStoresNothing = rolledBackOwnerStoresNothingHolds
  observation deliveredSeen = settledWith("delivered")
  observation retentionGapSeen = settledWith("retention")
  observation storeLossGapSeen = settledWith("store_loss")
}

module restartRestoreTopicOlderCopyKeptK0Row {
  import promise.*

  action init = initProfile("restartRestoreTopicOlderCopyKeptK0")
  action step = systemStep

  invariant deliveredOrGap = deliveredOrGapHolds
  invariant othersUndelayed = othersUndelayedHolds
  invariant windowNoLoss = windowNoLossHolds
  invariant quietFollowApplies = quietFollowAppliesHolds
  invariant formerOwnerRefused = formerOwnerRefusedHolds
  invariant ackAfterDurable = ackAfterDurableHolds
  invariant sourceOrder = sourceOrderHolds
  invariant copiesOnce = copiesOnceHolds
  invariant rolledBackOwnerStoresNothing = rolledBackOwnerStoresNothingHolds
  observation deliveredSeen = settledWith("delivered")
  observation retentionGapSeen = settledWith("retention")
  observation storeLossGapSeen = settledWith("store_loss")
}

module restartRestoreTopicOlderCopyKeptK1UpRow {
  import promise.*

  action init = initProfile("restartRestoreTopicOlderCopyKeptK1Up")
  action step = systemStep

  invariant deliveredOrGap = deliveredOrGapHolds
  invariant othersUndelayed = othersUndelayedHolds
  invariant windowNoLoss = windowNoLossHolds
  invariant quietFollowApplies = quietFollowAppliesHolds
  invariant formerOwnerRefused = formerOwnerRefusedHolds
  invariant ackAfterDurable = ackAfterDurableHolds
  invariant sourceOrder = sourceOrderHolds
  invariant copiesOnce = copiesOnceHolds
  invariant rolledBackOwnerStoresNothing = rolledBackOwnerStoresNothingHolds
  observation deliveredSeen = settledWith("delivered")
  observation retentionGapSeen = settledWith("retention")
  observation storeLossGapSeen = settledWith("store_loss")
}

module restartFanoutRestoreDirectRow {
  import promise.*

  action init = initProfile("restartFanoutRestoreDirect")
  action step = systemStep

  invariant deliveredOrGap = deliveredOrGapHolds
  invariant othersUndelayed = othersUndelayedHolds
  invariant windowNoLoss = windowNoLossHolds
  invariant quietFollowApplies = quietFollowAppliesHolds
  invariant formerOwnerRefused = formerOwnerRefusedHolds
  invariant ackAfterDurable = ackAfterDurableHolds
  invariant sourceOrder = sourceOrderHolds
  invariant copiesOnce = copiesOnceHolds
  invariant rolledBackOwnerStoresNothing = rolledBackOwnerStoresNothingHolds
  observation deliveredSeen = settledWith("delivered")
  observation retentionGapSeen = settledWith("retention")
}

module restartFanoutRestoreTopicRow {
  import promise.*

  action init = initProfile("restartFanoutRestoreTopic")
  action step = systemStep

  invariant deliveredOrGap = deliveredOrGapHolds
  invariant othersUndelayed = othersUndelayedHolds
  invariant windowNoLoss = windowNoLossHolds
  invariant quietFollowApplies = quietFollowAppliesHolds
  invariant formerOwnerRefused = formerOwnerRefusedHolds
  invariant ackAfterDurable = ackAfterDurableHolds
  invariant sourceOrder = sourceOrderHolds
  invariant copiesOnce = copiesOnceHolds
  invariant rolledBackOwnerStoresNothing = rolledBackOwnerStoresNothingHolds
  observation deliveredSeen = settledWith("delivered")
  observation retentionGapSeen = settledWith("retention")
}

// The row of the repository authority's restore of ENVOY_NOTIFICATIONS: its owner writes passes
// before and after the restore, so it checks every property deliveryPromise declares, the
// control store's restore cases among them.
module notificationsRestoreAuthorityRow {
  import promise.*

  action init = initProfile("notificationsRestoreAuthority")
  action step = systemStep

  invariant deliveredOrGap = deliveredOrGapHolds
  invariant othersUndelayed = othersUndelayedHolds
  invariant windowNoLoss = windowNoLossHolds
  invariant quietFollowApplies = quietFollowAppliesHolds
  invariant formerOwnerRefused = formerOwnerRefusedHolds
  invariant ackAfterDurable = ackAfterDurableHolds
  invariant sourceOrder = sourceOrderHolds
  invariant copiesOnce = copiesOnceHolds
  invariant rolledBackOwnerStoresNothing = rolledBackOwnerStoresNothingHolds
  invariant latePassDecidesNothing = latePassDecidesNothingHolds
  invariant controlLeadsByOnePass = controlLeadsByOnePassHolds
  invariant passChainsDecode = passChainsDecodeHolds
  invariant copyMatchesPass = copyMatchesPassHolds
  invariant witnessOnNewestPass = witnessOnNewestPassHolds
  invariant decidedOnlyByStoredPass = decidedOnlyByStoredPassHolds
  invariant noPassOfEarlierIdentityDecides = noPassOfEarlierIdentityDecidesHolds
  observation deliveredSeen = settledWith("delivered")
  observation repositoryWithheldGapSeen = settledWith("repository_withheld")
  observation storeLossGapSeen = settledWith("store_loss")
}

// The trace modules of the Go test in packages/envoy/modelreplay/deliverypromise. Each starts
// from one profile and stops the system once a settled session holds a message with its outcome,
// then repeats that state, so the longest sampled trace is one that reached the outcome.
module deliveredTrace {
  import promise.*
  action init = initProfile("window")
  action step = traceStep(settledWith("delivered"))
}

module retentionTrace {
  import promise.*
  action init = initProfile("absence")
  action step = traceStep(settledWith("retention"))
}

module storeLossTrace {
  import promise.*
  action init = initProfile("restore")
  action step = traceStep(settledWith("store_loss"))
}

module contextRetiredTrace {
  import promise.*
  action init = initProfile("absence")
  action step = traceStep(settledWith("context_retired"))
}

module repositoryWithheldTrace {
  import promise.*
  action init = initProfile("authority")
  action step = traceStep(settledWith("repository_withheld"))
}

// restartRestore starts with D1 and D2 delivered, so its trace stops only once the restore of both
// streams, which comes after the restart, is behind a settled state.
module restartTrace {
  import promise.*
  action init = initProfile("restartRestore")
  action step = traceStep(settledWith("delivered") and mailbox.sid > 1)
}

// A restore in restartRestore that keeps at most two messages, below the mailbox fence the restart
// installed after a copy step stored a third, puts back the mailbox fence from before the restart:
// the owner stops (fencedOut), and its forced restart from the checkpoint and the rebuild follow.
// A restart whose copy step stored no third message installs its mailbox fence at the second,
// which such a restore keeps, and a restore that keeps every record keeps its copy fence, so the
// other conditions hold with no forced restart; fencedOutSeen records the stop, and this trace
// stops only after it.
module forcedRestartTrace {
  import promise.*
  // Whether the owner was stopped in some earlier state of the run.
  var fencedOutSeen: bool
  action init = all { initProfile("restartRestore"), fencedOutSeen' = false }
  action step = all {
    traceStep(fencedOutSeen and settledWith("delivered") and mailbox.sid > 1 and mailbox.restoredThrough <= 2),
    fencedOutSeen' = (fencedOutSeen or fencedOut),
  }
}
