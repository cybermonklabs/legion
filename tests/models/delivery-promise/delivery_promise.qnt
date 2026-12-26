module promise {

  pure val CONTEXTS = Set("O", "N", "R")
  pure val COPY_ORDER = ["O", "N", "R"]
  pure val SESSIONS = Set("s1", "s2")
  pure def sessionOf(c: str): str = if (c == "R") "s2" else "s1"
  pure val WINDOW = 1
  pure val TERMS = Set(1, 2, 3)
  pure val PROFILES = Set(
    "window", "takeover", "move", "restore", "notificationsRestore", "restartRestore", "restartFanoutRestore",
    "authority", "notificationsRestoreAuthority", "absence", "heldRestore", "splitHalves", "repeatRestore"
  ).union(SPLITS.keys())
  pure val NEVER = 1000
  pure val NO_RESTORE = -1
  pure val BEFORE_RUN = -1


  type Src = {
    kind: str, ctx: str, topic: str, topics: Set[str], rev: int, named: int, ok: bool, term: int, at: int, covered: int,
    nid: int, pred: int, copy: int, newest: int, lost: bool,
  }
  type Item = { ctx: str, kind: str, src: int, cover: Set[int], term: int, at: int, nid: int, expired: bool, rec: int, tag: str }
  type Fence = { term: int, at: int }
  type Mailboxes = { sid: int, restoredThrough: int, fences: List[Fence], items: List[Item] }
  type Proc = { role: str, cur: int, step: str, applied: Set[int], orev: int, fence: int }
  type OwnerKey = { term: int, phase: str, rev: int }
  type Activation = { term: int, at: int, rev: int }
  type Checkpoint = { seq: int, applied: Set[int], term: int, rev: int }
  type Ack = { src: int, cp: int }
  type Fanout = {
    owner: OwnerKey, ownerLog: List[OwnerKey], cp: Checkpoint, cpRevs: int -> int, lastOwnerRev: int,
    copyFences: List[Fence], procs: int -> Proc, acked: int, ack: Ack,
    copied: Set[int], cpBefore: int, rebuildAt: int, rebuildTo: int, rebuildKept: int, progress: int, contextRecordsThrough: int,
    through: int, rebuiltTo: int, rebuildRec: int, owed: Set[str],
    activation: Activation, barredFrom: int, control: List[Src], passing: Src, witness: Witness,
  }
  type Witness = { copy: int, through: int }
  type Client = {
    st: str, sid: int, restoredThrough: int, mseq: int, rseq: int, reg: int, srcSeq: int,
    reading: bool, gapFlag: bool, accAt: int, offAt: int, live: List[int], streamGaps: int, after: int,
  }
  type Cut = { form: str, k: int, kept: bool, spent: Set[str] }
  type Env = { profile: str, now: int, budget: str -> int, unresolved: Set[int], cut: Cut, backup: Set[int] }

  var env: Env
  var stream: List[Src]
  var mailbox: Mailboxes
  var fanout: Fanout
  var clients: str -> Client
  var fate: (str, int) -> str


  pure val NO_SRC: Src = {
    kind: "", ctx: "", topic: "", topics: Set(), rev: 0, named: 0, ok: false, term: 0, at: 0, covered: 0,
    nid: 0, pred: 0, copy: 0, newest: 0, lost: false,
  }
  pure def msg(topic: str): Src = { ...NO_SRC, kind: "msg", topic: topic }
  pure def follow(c: str, topic: str): Src = { ...NO_SRC, kind: "follow", ctx: c, topic: topic }
  pure def newItem(c: str, kind: str, i: int, cover: Set[int], term: int, at: int): Item =
    { ctx: c, kind: kind, src: i, cover: cover, term: term, at: if (kind == "copy") at else 0, nid: 0, expired: false, rec: 0, tag: "" }
  pure def decided(s: Src): { ok: bool, covered: int, nid: int } = { ok: s.ok, covered: s.covered, nid: s.nid }
  pure def max2(a: int, b: int): int = if (a > b) a else b
  pure val NO_FENCE: Fence = { term: 0, at: -1 }
  pure def newestFence(fs: List[Fence]): Fence = fs.foldl(NO_FENCE, (f, g) => g)
  pure def rising(fs: List[Fence]): bool = fs.indices().forall(a => a == 0 or fs[a - 1].term < fs[a].term)
  pure def min2(a: int, b: int): int = if (a < b) a else b
  pure def markGap(f: (str, int) -> str, s: str, srcs: Set[int], kind: str): (str, int) -> str =
    srcs.fold(f, (g, i) => if (g.keys().contains((s, i))) g else g.put((s, i), kind))

  pure val IDLE: Client = {
    st: "idle", sid: 1, restoredThrough: NO_RESTORE, mseq: 0, rseq: 0, reg: 0, srcSeq: 0,
    reading: false, gapFlag: false, accAt: 0, offAt: 0, live: [], streamGaps: 0, after: NO_RESTORE,
  }
  pure val UP: Client = { ...IDLE, st: "up" }
  pure val START_PROCS: int -> Proc = Map(
    1 -> { role: "active", cur: 1, step: "copy", applied: Set(), orev: 1, fence: 0 },
    2 -> { role: "idle", cur: 0, step: "copy", applied: Set(), orev: 0, fence: -1 },
    3 -> { role: "idle", cur: 0, step: "copy", applied: Set(), orev: 0, fence: -1 },
  )
  pure val RETIRED: Proc = { role: "retired", cur: 0, step: "copy", applied: Set(), orev: 0, fence: -1 }
  pure val START_OWNER: OwnerKey = { term: 1, phase: "active", rev: 1 }
  pure val START_FANOUT: Fanout = {
    owner: START_OWNER, ownerLog: [START_OWNER], cp: { seq: 0, applied: Set(), term: 1, rev: 0 }, cpRevs: Map(0 -> 1), lastOwnerRev: 1,
    copyFences: [{ term: 1, at: 0 }],
    procs: START_PROCS, acked: 0, ack: { src: 0, cp: 0 }, copied: Set(), cpBefore: 0, rebuildAt: 0, rebuildTo: 0, rebuildKept: NO_RESTORE, progress: 0,
    contextRecordsThrough: NO_RESTORE, through: NO_RESTORE, rebuiltTo: NEVER, rebuildRec: 0, owed: Set(),
    activation: { term: 1, at: 0, rev: 1 }, barredFrom: NEVER,
    control: [], passing: NO_SRC, witness: { copy: 0, through: 0 },
  }


  pure def restoreProfile(p: str): bool =
    p == "restore" or p == "notificationsRestore" or p == "restartRestore" or p == "restartFanoutRestore" or p == "heldRestore" or
    p == "splitHalves" or p == "repeatRestore"

  pure def authorityProfile(p: str): bool = p == "authority" or p == "notificationsRestoreAuthority"

  pure def initialTopics(p: str, c: str): Set[str] =
    if (p == "window") (if (c == "N") Set() else Set("A"))
    else if (authorityProfile(p)) (if (c == "R") Set("G") else Set())
    else if (p == "heldRestore" or p == "repeatRestore") (if (c == "O") Set("A", "C") else Set())
    else if (c == "O") Set("A")
    else Set()

  pure val SPLITS: str -> Split = Map(
    "restoreStreamsDirectUnregistered" -> { ...WHOLE, base: "restore", publish: "D", form: "streams", spent: Map("register" -> false) },
    "restoreStreamsDirectRegisteredK0RecordsKept" -> { ...WHOLE, base: "restore", publish: "D", form: "streams", spent: Map("register" -> true), keepMax: 0, records: "kept" },
    "restoreStreamsDirectRegisteredK0RecordsLost" -> { ...WHOLE, base: "restore", publish: "D", form: "streams", spent: Map("register" -> true), keepMax: 0, records: "lost" },
    "restoreStreamsDirectRegisteredK1RecordsKeptBeforePublish" -> { ...WHOLE, base: "restore", publish: "D", form: "streams", keepMin: 1, keepMax: 1, records: "kept", spent: Map("register" -> true, "publish" -> false) },
    "restoreStreamsDirectRegisteredK1RecordsKeptAfterPublishBeforeTick" -> { ...WHOLE, base: "restore", publish: "D", form: "streams", keepMin: 1, keepMax: 1, records: "kept", spent: Map("register" -> true, "publish" -> true, "tick" -> false) },
    "restoreStreamsDirectRegisteredK1RecordsKeptAfterPublishAfterTick" -> { ...WHOLE, base: "restore", publish: "D", form: "streams", keepMin: 1, keepMax: 1, records: "kept", spent: Map("register" -> true, "publish" -> true, "tick" -> true) },
    "restoreStreamsDirectRegisteredK1RecordsLost" -> { ...WHOLE, base: "restore", publish: "D", form: "streams", spent: Map("register" -> true), keepMin: 1, keepMax: 1, records: "lost" },
    "restoreStreamsDirectRegisteredK2" -> { ...WHOLE, base: "restore", publish: "D", form: "streams", spent: Map("register" -> true), keepMin: 2, keepMax: 2 },
    "restoreStreamsDirectRegisteredK3UpRecordsLostBeforeTick" -> { ...WHOLE, base: "restore", publish: "D", form: "streams", keepMin: 3, records: "lost", spent: Map("register" -> true, "tick" -> false) },
    "restoreStreamsDirectRegisteredK3UpRecordsLostAfterTick" -> { ...WHOLE, base: "restore", publish: "D", form: "streams", keepMin: 3, records: "lost", spent: Map("register" -> true, "tick" -> true) },
    "restoreStreamsDirectRegisteredK3UpRecordsKeptBeforePublish" -> { ...WHOLE, base: "restore", publish: "D", form: "streams", keepMin: 3, records: "kept", spent: Map("register" -> true, "publish" -> false) },
    "restoreStreamsDirectRegisteredK3UpRecordsKeptAfterPublishBeforeTick" -> { ...WHOLE, base: "restore", publish: "D", form: "streams", keepMin: 3, records: "kept", spent: Map("register" -> true, "publish" -> true, "tick" -> false) },
    "restoreStreamsDirectRegisteredK3UpRecordsKeptAfterPublishAfterTick" -> { ...WHOLE, base: "restore", publish: "D", form: "streams", keepMin: 3, records: "kept", spent: Map("register" -> true, "publish" -> true, "tick" -> true) },
    "restoreStreamsTopicK0RecordsKept" -> { ...WHOLE, base: "restore", publish: "B", form: "streams", keepMax: 0, records: "kept" },
    "restoreStreamsTopicK0RecordsLost" -> { ...WHOLE, base: "restore", publish: "B", form: "streams", keepMax: 0, records: "lost" },
    "restoreStreamsTopicK1RecordsKept" -> { ...WHOLE, base: "restore", publish: "B", form: "streams", keepMin: 1, keepMax: 1, records: "kept" },
    "restoreStreamsTopicK1RecordsLost" -> { ...WHOLE, base: "restore", publish: "B", form: "streams", keepMin: 1, keepMax: 1, records: "lost" },
    "restoreStreamsTopicK2" -> { ...WHOLE, base: "restore", publish: "B", form: "streams", keepMin: 2, keepMax: 2 },
    "restoreStreamsTopicK3Up" -> { ...WHOLE, base: "restore", publish: "B", form: "streams", keepMin: 3 },
    "restoreFanout" -> { ...WHOLE, base: "restore", form: "fanout" },
    "notificationsRestoreDirectUnregistered" -> { ...WHOLE, base: "notificationsRestore", publish: "D", spent: Map("register" -> false) },
    "notificationsRestoreDirectRegisteredRecordsKept" -> { ...WHOLE, base: "notificationsRestore", publish: "D", spent: Map("register" -> true), records: "kept" },
    "notificationsRestoreDirectRegisteredRecordsLostBeforePublish" -> { ...WHOLE, base: "notificationsRestore", publish: "D", records: "lost", spent: Map("register" -> true, "publish" -> false) },
    "notificationsRestoreDirectRegisteredRecordsLostAfterPublishBeforeTick" -> { ...WHOLE, base: "notificationsRestore", publish: "D", records: "lost", spent: Map("register" -> true, "publish" -> true, "tick" -> false) },
    "notificationsRestoreDirectRegisteredRecordsLostAfterPublishAfterTick" -> { ...WHOLE, base: "notificationsRestore", publish: "D", records: "lost", spent: Map("register" -> true, "publish" -> true, "tick" -> true) },
    "notificationsRestoreTopicUnregistered" -> { ...WHOLE, base: "notificationsRestore", publish: "B", spent: Map("register" -> false) },
    "notificationsRestoreTopicRegistered" -> { ...WHOLE, base: "notificationsRestore", publish: "B", spent: Map("register" -> true) },
    "restartRestoreDirectKeptUnregistered" -> { ...WHOLE, base: "restartRestore", publish: "D", fence: "kept", spent: Map("register" -> false) },
    "restartRestoreDirectKeptRegisteredRecordsKeptBeforePublish" -> { ...WHOLE, base: "restartRestore", publish: "D", fence: "kept", records: "kept", spent: Map("register" -> true, "publish" -> false) },
    "restartRestoreDirectKeptRegisteredRecordsKeptAfterPublishBeforeTick" -> { ...WHOLE, base: "restartRestore", publish: "D", fence: "kept", records: "kept", spent: Map("register" -> true, "publish" -> true, "tick" -> false) },
    "restartRestoreDirectKeptRegisteredRecordsKeptAfterPublishAfterTick" -> { ...WHOLE, base: "restartRestore", publish: "D", fence: "kept", records: "kept", spent: Map("register" -> true, "publish" -> true, "tick" -> true) },
    "restartRestoreDirectKeptRegisteredRecordsLost" -> { ...WHOLE, base: "restartRestore", publish: "D", fence: "kept", spent: Map("register" -> true), records: "lost" },
    "restartRestoreDirectOlderUnregisteredK0" -> { ...WHOLE, base: "restartRestore", publish: "D", fence: "older", spent: Map("register" -> false), keepMax: 0 },
    "restartRestoreDirectOlderUnregisteredK1" -> { ...WHOLE, base: "restartRestore", publish: "D", fence: "older", spent: Map("register" -> false), keepMin: 1, keepMax: 1 },
    "restartRestoreDirectOlderUnregisteredK2" -> { ...WHOLE, base: "restartRestore", publish: "D", fence: "older", spent: Map("register" -> false), keepMin: 2, keepMax: 2 },
    "restartRestoreDirectOlderUnregisteredK3Up" -> { ...WHOLE, base: "restartRestore", publish: "D", fence: "older", spent: Map("register" -> false), keepMin: 3 },
    "restartRestoreDirectOlderRegisteredCopyLostK0" -> { ...WHOLE, base: "restartRestore", publish: "D", fence: "older", copyFence: "lost", spent: Map("register" -> true), keepMax: 0 },
    "restartRestoreDirectOlderRegisteredCopyLostK1" -> { ...WHOLE, base: "restartRestore", publish: "D", fence: "older", copyFence: "lost", spent: Map("register" -> true), keepMin: 1, keepMax: 1 },
    "restartRestoreDirectOlderRegisteredCopyLostK2Up" -> { ...WHOLE, base: "restartRestore", publish: "D", fence: "older", copyFence: "lost", spent: Map("register" -> true), keepMin: 2 },
    "restartRestoreDirectOlderRegisteredCopyKeptK0RecordsLost" -> { ...WHOLE, base: "restartRestore", publish: "D", fence: "older", copyFence: "kept", keepMax: 0, spent: Map("register" -> true), records: "lost" },
    "restartRestoreDirectOlderRegisteredCopyKeptK0RecordsKeptBeforePublish" -> { ...WHOLE, base: "restartRestore", publish: "D", fence: "older", copyFence: "kept", keepMax: 0, records: "kept", spent: Map("register" -> true, "publish" -> false) },
    "restartRestoreDirectOlderRegisteredCopyKeptK0RecordsKeptAfterPublish" -> { ...WHOLE, base: "restartRestore", publish: "D", fence: "older", copyFence: "kept", keepMax: 0, records: "kept", spent: Map("register" -> true, "publish" -> true) },
    "restartRestoreDirectOlderRegisteredCopyKeptK1RecordsLost" -> { ...WHOLE, base: "restartRestore", publish: "D", fence: "older", copyFence: "kept", keepMin: 1, keepMax: 1, spent: Map("register" -> true), records: "lost" },
    "restartRestoreDirectOlderRegisteredCopyKeptK1RecordsKeptBeforePublish" -> { ...WHOLE, base: "restartRestore", publish: "D", fence: "older", copyFence: "kept", keepMin: 1, keepMax: 1, records: "kept", spent: Map("register" -> true, "publish" -> false) },
    "restartRestoreDirectOlderRegisteredCopyKeptK1RecordsKeptAfterPublishBeforeTick" -> { ...WHOLE, base: "restartRestore", publish: "D", fence: "older", copyFence: "kept", keepMin: 1, keepMax: 1, records: "kept", spent: Map("register" -> true, "publish" -> true, "tick" -> false) },
    "restartRestoreDirectOlderRegisteredCopyKeptK1RecordsKeptAfterPublishAfterTick" -> { ...WHOLE, base: "restartRestore", publish: "D", fence: "older", copyFence: "kept", keepMin: 1, keepMax: 1, records: "kept", spent: Map("register" -> true, "publish" -> true, "tick" -> true) },
    "restartRestoreDirectOlderRegisteredCopyKeptK3Up" -> { ...WHOLE, base: "restartRestore", publish: "D", fence: "older", copyFence: "kept", spent: Map("register" -> true), keepMin: 3 },
    "restartRestoreDirectOlderRegisteredCopyKeptK2RecordsKeptBeforePublish" -> { ...WHOLE, base: "restartRestore", publish: "D", fence: "older", copyFence: "kept", keepMin: 2, keepMax: 2, records: "kept", spent: Map("register" -> true, "publish" -> false) },
    "restartRestoreDirectOlderRegisteredCopyKeptK2RecordsKeptAfterPublish" -> { ...WHOLE, base: "restartRestore", publish: "D", fence: "older", copyFence: "kept", keepMin: 2, keepMax: 2, records: "kept", spent: Map("register" -> true, "publish" -> true) },
    "restartRestoreDirectOlderRegisteredCopyKeptK2RecordsLost" -> { ...WHOLE, base: "restartRestore", publish: "D", fence: "older", copyFence: "kept", spent: Map("register" -> true), keepMin: 2, keepMax: 2, records: "lost" },
    "restartRestoreTopicKeptK0" -> { ...WHOLE, base: "restartRestore", publish: "B", fence: "kept", keepMax: 0 },
    "restartRestoreTopicKeptK1" -> { ...WHOLE, base: "restartRestore", publish: "B", fence: "kept", keepMin: 1, keepMax: 1 },
    "restartRestoreTopicKeptK2" -> { ...WHOLE, base: "restartRestore", publish: "B", fence: "kept", keepMin: 2, keepMax: 2 },
    "restartRestoreTopicKeptK3Up" -> { ...WHOLE, base: "restartRestore", publish: "B", fence: "kept", keepMin: 3 },
    "restartRestoreTopicOlderCopyLostK0" -> { ...WHOLE, base: "restartRestore", publish: "B", fence: "older", copyFence: "lost", keepMax: 0 },
    "restartRestoreTopicOlderCopyLostK1" -> { ...WHOLE, base: "restartRestore", publish: "B", fence: "older", copyFence: "lost", keepMin: 1, keepMax: 1 },
    "restartRestoreTopicOlderCopyLostK2Up" -> { ...WHOLE, base: "restartRestore", publish: "B", fence: "older", copyFence: "lost", keepMin: 2 },
    "restartRestoreTopicOlderCopyKeptK0RecordsKept" -> { ...WHOLE, base: "restartRestore", publish: "B", fence: "older", copyFence: "kept", keepMax: 0, records: "kept" },
    "restartRestoreTopicOlderCopyKeptK0RecordsLost" -> { ...WHOLE, base: "restartRestore", publish: "B", fence: "older", copyFence: "kept", keepMax: 0, records: "lost" },
    "restartRestoreTopicOlderCopyKeptK2" -> { ...WHOLE, base: "restartRestore", publish: "B", fence: "older", copyFence: "kept", keepMin: 2, keepMax: 2 },
    "restartRestoreTopicOlderCopyKeptK3Up" -> { ...WHOLE, base: "restartRestore", publish: "B", fence: "older", copyFence: "kept", keepMin: 3 },
    "restartRestoreTopicOlderCopyKeptK1RecordsKeptBeforePublish" -> { ...WHOLE, base: "restartRestore", publish: "B", fence: "older", copyFence: "kept", keepMin: 1, keepMax: 1, records: "kept", spent: Map("publish" -> false) },
    "restartRestoreTopicOlderCopyKeptK1RecordsKeptAfterPublish" -> { ...WHOLE, base: "restartRestore", publish: "B", fence: "older", copyFence: "kept", keepMin: 1, keepMax: 1, records: "kept", spent: Map("publish" -> true) },
    "restartRestoreTopicOlderCopyKeptK1RecordsLost" -> { ...WHOLE, base: "restartRestore", publish: "B", fence: "older", copyFence: "kept", keepMin: 1, keepMax: 1, records: "lost" },
    "restartFanoutRestoreDirectUnregistered" -> { ...WHOLE, base: "restartFanoutRestore", publish: "D", spent: Map("register" -> false) },
    "restartFanoutRestoreDirectRegistered" -> { ...WHOLE, base: "restartFanoutRestore", publish: "D", spent: Map("register" -> true) },
    "restartFanoutRestoreTopicUnregistered" -> { ...WHOLE, base: "restartFanoutRestore", publish: "B", spent: Map("register" -> false) },
    "restartFanoutRestoreTopicRegistered" -> { ...WHOLE, base: "restartFanoutRestore", publish: "B", spent: Map("register" -> true) }
  )

  type Split = {
    base: str, publish: str, form: str, fence: str, copyFence: str, records: str, keepMin: int, keepMax: int, spent: str -> bool,
  }
  pure val WHOLE: Split = {
    base: "", publish: "any", form: "any", fence: "any", copyFence: "any", records: "any", keepMin: 0, keepMax: NEVER, spent: Map(),
  }
  pure val NO_CUT: Cut = { form: "", k: -1, kept: true, spent: Set() }

  pure def splitOf(p: str): Split = if (SPLITS.keys().contains(p)) SPLITS.get(p) else { ...WHOLE, base: p }

  pure def baseOf(p: str): str = splitOf(p).base

  pure def menu(p: str): Set[Src] =
    val b = baseOf(p)
    if (splitOf(p).publish != "any") Set(msg(splitOf(p).publish))
    else if (b == "window") Set(msg("A"))
    else if (b == "takeover") Set(follow("O", "B"), msg("B"))
    else if (b == "move") Set(msg("A"), msg("B"))
    else if (b == "heldRestore" or b == "repeatRestore") Set(msg("C"))
    else if (b == "splitHalves") Set(msg("D"))
    else if (restoreProfile(b)) Set(msg("D"), msg("B"))
    else if (authorityProfile(b)) Set(msg("G"))
    else Set(msg("A"))

  pure def budgetsOf(p: str): str -> int =
    if (p == "window") Map("publish" -> 2, "lose" -> 1, "stall" -> 1)
    else if (p == "takeover") Map("publish" -> 2, "takeover" -> 1, "pass" -> 1)
    else if (p == "move") Map("publish" -> 2, "register" -> 1, "retire" -> 1, "tick" -> 1, "expire" -> 1)
    else if (p == "restore" or p == "notificationsRestore") Map("publish" -> 1, "register" -> 1, "restore" -> 1, "tick" -> 1, "expire" -> 1)
    else if (p == "heldRestore") Map("publish" -> 1, "register" -> 1, "reregister" -> 1, "unavailable" -> 1, "restore" -> 2)
    else if (p == "splitHalves") Map("publish" -> 1, "register" -> 1, "restore" -> 1)
    else if (p == "repeatRestore") Map("publish" -> 1, "register" -> 1, "restore" -> 3, "back" -> 1)
    else if (restoreProfile(p)) Map("publish" -> 1, "register" -> 1, "restart" -> 1, "restore" -> 1, "tick" -> 1, "expire" -> 1)
    else if (p == "authority") Map("publish" -> 2, "tick" -> 1, "pass" -> 1)
    else if (p == "notificationsRestoreAuthority") Map("publish" -> 1, "pass" -> 1, "restore" -> 1)
    else Map("publish" -> 2, "off" -> 1, "tick" -> 1, "expire" -> 1, "retire" -> 1)

  action initProfile(p: str): bool =
    val b = baseOf(p)
    all {
      PROFILES.contains(p),
      env' = { profile: p, now: 0, budget: budgetsOf(b), unresolved: Set(), cut: NO_CUT, backup: Set() },
      stream' = if (restoreProfile(b)) [msg("D"), msg("D")] else [],
      mailbox' = {
        sid: 1,
        restoredThrough: NO_RESTORE,
        fences: [{ term: 1, at: 0 }],
        items: if (restoreProfile(b)) [newItem("O", "copy", 1, Set(), 1, 0), newItem("O", "copy", 2, Set(), 1, 0)] else [],
      },
      fanout' = if (restoreProfile(b)) {
        ...START_FANOUT,
        cp: { seq: 2, applied: Set(), term: 1, rev: 2 }, cpRevs: Map(0 -> 1, 1 -> 2, 2 -> 2), acked: 2, ack: { src: 2, cp: 2 }, copied: Set(1, 2),
        procs: START_PROCS.set(1, { ...START_PROCS.get(1), cur: 3 }),
      } else START_FANOUT,
      clients' = CONTEXTS.mapBy(c =>
        if (restoreProfile(b) and c == "O") { ...UP, mseq: 2, rseq: 2, srcSeq: 2 }
        else if (initialTopics(b, c) != Set()) UP
        else IDLE),
      fate' = if (restoreProfile(b)) Map(("s1", 1) -> "delivered", ("s1", 2) -> "delivered") else Map(),
    }


  def profile: str = baseOf(env.profile)
  def now: int = env.now
  def src(i: int): Src = stream[i - 1]
  def items: List[Item] = mailbox.items
  def itemAt(q: int): Item = mailbox.items[q - 1]
  def proc(t: int): Proc = fanout.procs.get(t)
  def client(c: str): Client = clients.get(c)
  def mboxFence: Fence = newestFence(mailbox.fences)
  def fenceBefore(q: int): Fence = mailbox.fences.foldl(NO_FENCE, (f, g) => if (g.at < q) g else f)
  def holdsMboxFence(t: int): bool = mboxFence == { term: t, at: proc(t).fence }
  def copyFence: Fence = newestFence(fanout.copyFences)
  def copyFenceBefore(i: int): Fence = fanout.copyFences.foldl(NO_FENCE, (f, g) => if (g.at < i) g else f)
  def ownerAt(r: int): OwnerKey = fanout.ownerLog.foldl(fanout.ownerLog[0], (k, w) => if (w.rev <= r) w else k)
  def allowed(k: str): bool = env.budget.keys().contains(k) and env.budget.get(k) > 0
  def spend(k: str): Env = { ...env, budget: env.budget.set(k, env.budget.get(k) - 1) }
  def fanoutRestoreAhead: bool = allowed("restore") and restoreForms(env.profile).contains("fanout")
  def everything: Set[int] = 1.to(stream.length())


  pure def isContextRecord(e: Src): bool = e.kind == "register" or e.kind == "follow" or e.kind == "retire"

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

  def eligible(s: str, i: int): bool =
    src(i).kind == "msg" and CONTEXTS.exists(c => sessionOf(c) == s and acceptsMsg(everything, c, i))


  def notificationsId: int = if (fanout.contextRecordsThrough == NO_RESTORE) 1 else 2

  def deciding: Set[int] = everything.filter(j => src(j).kind == "pass" and not(src(j).lost) and src(j).nid == notificationsId)

  def freshness(i: int): str =
    val inWindow = deciding.filter(j => j < i and src(j).covered == src(i).at)
    val first = deciding.filter(j => j > i and src(j).covered >= src(i).at).fold(NEVER, (m, j) => min2(m, j))
    if (inWindow.exists(j => src(j).ok)) "fresh"
    else if (inWindow != Set()) "stale"
    else if (first == NEVER) "pending"
    else if (src(first).ok) "fresh"
    else "stale"

  def held(i: int): bool = src(i).kind == "msg" and src(i).topic == "G" and not(src(i).lost) and freshness(i) == "pending"

  def passRequired: bool = everything.exists(i => held(i))

  def newestHeld: int = everything.fold(0, (m, i) => if (src(i).lost) m else max2(m, i))

  def newestAt: int = if (newestHeld == 0) BEFORE_RUN else src(newestHeld).at

  def seqOf(i: int): int = if (src(i).lost) i else i - 1.to(i - 1).filter(j => src(j).lost).size()

  def passBefore(i: int): int = 1.to(i - 1).fold(0, (m, j) => if (src(j).kind == "pass" and not(src(j).lost)) max2(m, j) else m)

  def passTipBefore(i: int): int = if (passBefore(i) == 0) 0 else seqOf(passBefore(i))


  def recipient(p: Proc, c: str, i: int): bool = registeredIn(p.applied, c, i) and acceptsMsg(p.applied, c, i)

  def writesFor(t: int, i: int): List[Item] =
    val p = proc(t)
    val e = src(i)
    if (e.lost) []
    else if (e.kind == "register") [{ ...newItem(e.ctx, "register", i, Set(), t, now), rec: fanout.rebuildRec, tag: "own" }]
    else if (e.kind != "msg") []
    else COPY_ORDER.foldl([], (acc, c) =>
      if (not(recipient(p, c, i))) acc
      else if (e.topic != "G") acc.append(newItem(c, "copy", i, Set(), t, now))
      else if (freshness(i) == "stale") acc.append({ ...newItem(c, "repository_withheld", i, Set(), t, now), nid: notificationsId })
      else acc.append({ ...newItem(c, "copy", i, Set(), t, now), nid: notificationsId }))

  def heldInWindow(w: Item): bool =
    items.indices().exists(a =>
      items[a].ctx == w.ctx and items[a].kind == w.kind and items[a].src == w.src and items[a].rec == w.rec and
      items[a].tag == w.tag and not(items[a].expired))

  def recoveryId: int = budgetsOf(profile).get("restore") - env.budget.get("restore")

  def isRepeat(b: int): bool =
    items.indices().exists(a => a < b and items[a].ctx == items[b].ctx and items[a].kind == items[b].kind and items[a].src == items[b].src)

  def lostFor(c: str, kept: List[Item], lost: Set[int]): Set[int] =
    lost.filter(i =>
      src(i).kind == "msg" and acceptsMsg(everything, c, i) and
      not(fate.keys().contains((sessionOf(c), i))) and
      not(kept.indices().exists(a => sessionOf(kept[a].ctx) == sessionOf(c) and kept[a].src == i)))

  def affectedBy(c: str, through: int): bool =
    through != NO_RESTORE and (
      initialTopics(profile, c) != Set() or 1.to(through).exists(i => isContextRecord(src(i)) and src(i).ctx == c))

  def replacedMarkers(t: int, known: Set[int], before: int, kept: List[Item], lost: Set[int], through: int): List[Item] =
    COPY_ORDER.foldl([], (acc, c) =>
      if (not(registeredIn(known, c, before) and affectedBy(c, through))) acc
      else acc.append(newItem(c, "stream_replaced", 0, lostFor(c, kept, lost), t, now)))

  def lateReplacedMarker(t: int, i: int): List[Item] =
    val e = src(i)
    if (e.kind == "register" and not(e.lost) and affectedBy(e.ctx, fanout.contextRecordsThrough) and
        not(items.indices().exists(a => items[a].ctx == e.ctx and items[a].kind == "stream_replaced")))
      [newItem(e.ctx, "stream_replaced", 0, lostFor(e.ctx, items, everything.filter(x => src(x).lost)), t, now)]
    else []

  def appliesAt(i: int): bool = not(src(i).lost) and (isContextRecord(src(i)) or src(i).kind == "pass")

  def startRead(k: Client): Client = if (k.reading) k else { ...k, reading: true, gapFlag: now > k.accAt }

  def frame(k: Client, q: int): Client =
    if (k.st != "up" and k.st != "waiting") k
    else if (k.live.length() < WINDOW) { ...k, live: k.live.append(q) }
    else { ...startRead(k), live: [] }

  def appendItems(ws: List[Item]): (List[Item], str -> Client) =
    ws.foldl((items, clients), (acc, w) =>
      (acc._1.append(w), acc._2.set(w.ctx, frame(acc._2.get(w.ctx), acc._1.length() + 1))))

  def setProc(t: int, p: Proc): Fanout = { ...fanout, procs: fanout.procs.set(t, p) }

  def nextOwnerRev: int = fanout.lastOwnerRev + 2
  def checkpointRev: int = fanout.lastOwnerRev + 1

  def ownerWritten(term: int, phase: str): Fanout =
    val k = { term: term, phase: phase, rev: nextOwnerRev }
    { ...fanout, owner: k, ownerLog: if (fanoutRestoreAhead) fanout.ownerLog.append(k) else fanout.ownerLog, lastOwnerRev: k.rev }

  def ownerActivated(t: int): Fanout = {
    ...ownerWritten(t, "active"),
    activation: if (allowed("restore")) { term: t, at: stream.length(), rev: nextOwnerRev } else fanout.activation,
    barredFrom: NEVER,
  }

  def stepping(t: int): bool = proc(t).role == "active" and fanout.passing.term != t

  def copyWrites(t: int, i: int): List[Item] =
    writesFor(t, i).select(w => not(heldInWindow(w))).concat(lateReplacedMarker(t, i))

  def copyEnabled(t: int): bool =
    stepping(t) and proc(t).step == "copy" and proc(t).cur <= stream.length() and
    fanout.rebuildTo == 0 and fanout.owed == Set() and not(held(proc(t).cur))

  action copyStep(t: int): bool =
    val p = proc(t)
    val ws = copyWrites(t, p.cur)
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

  def commitEnabled(t: int): bool = stepping(t) and proc(t).step == "commit" and fanout.rebuildTo == 0

  action commitStep(t: int): bool =
    val p = proc(t)
    val c = { seq: p.cur, applied: p.applied, term: t, rev: checkpointRev }
    all {
      commitEnabled(t),
      fanout' = if (fanout.owner.rev == p.orev) {
        ...setProc(t, { ...p, cur: p.cur + 1, step: "copy" }),
        cp: c,
        acked: max2(fanout.acked, p.cur), ack: { src: p.cur, cp: c.seq },
        cpRevs: if (fanoutRestoreAhead) fanout.cpRevs.put(p.cur, checkpointRev) else fanout.cpRevs,
      } else setProc(t, { ...p, role: "stopped" }),
      env' = env, stream' = stream, mailbox' = mailbox, clients' = clients, fate' = fate,
    }

  def rebuildCommitEnabled(t: int): bool = stepping(t) and fanout.rebuildTo > 0 and fanout.rebuildAt - 1 > fanout.progress

  def rebuildCheckpoint(t: int, seq: int): Checkpoint =
    if (fanout.rebuildKept == NO_RESTORE) { seq: seq, applied: proc(t).applied, term: t, rev: checkpointRev }
    else { ...fanout.cp, rev: checkpointRev }

  action rebuildCommit(t: int): bool =
    val c = rebuildCheckpoint(t, fanout.rebuildAt - 1)
    val advancesAck = fanout.rebuildKept != NO_RESTORE and fanout.rebuildKept > fanout.acked
    all {
      rebuildCommitEnabled(t),
      fanout' = {
        ...fanout, cp: c, progress: fanout.rebuildAt - 1,
        acked: if (advancesAck) fanout.rebuildKept else fanout.acked,
        ack: if (advancesAck) { src: fanout.rebuildKept, cp: c.seq } else fanout.ack,
      },
      env' = env, stream' = stream, mailbox' = mailbox, clients' = clients, fate' = fate,
    }

  def acquireEnabled(t: int): bool =
    proc(t).role == "acquiring" and (
      copyFence.term < t or mboxFence.term < t or fanout.owner.rev == proc(t).orev)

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

  def newestPassCopy: int = if (passBefore(stream.length() + 1) == 0) 0 else src(passBefore(stream.length() + 1)).copy

  def lead: int = fanout.control.length() - newestPassCopy

  def restoredSinceNewestPass: bool =
    val n = passBefore(stream.length() + 1)
    if (n > 0) src(n).nid != notificationsId
    else if (fanout.control.length() == 0) false
    else fanout.control[0].nid != notificationsId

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

  def rebuildEnabled(t: int): bool =
    stepping(t) and fanout.rebuildTo > 0 and
    (if (fanout.rebuildAt < fanout.rebuildTo) not(held(fanout.rebuildAt)) else true)

  def boundary(p: Proc): int = if (p.step == "commit") p.cur + 1 else p.cur

  def rebuildFromCopy(kept: List[Item]): int =
    kept.foldl(1, (m, w) => if (w.kind == "copy" and not(w.expired)) max2(m, w.src) else m)

  def rebuildFrom(kept: List[Item]): int = kept.foldl(1, (m, w) => max2(m, w.src))

  def rebuilt(p: Proc, i: int): Proc = {
    ...p,
    cur: if (boundary(p) == i) i else p.cur,
    step: if (boundary(p) == i) "commit" else p.step,
    applied: if (appliesAt(i)) p.applied.union(Set(i)) else p.applied,
  }

  def registrationIn(known: Set[int], c: str, before: int): int =
    range(1, before).foldl(0, (m, j) => if (known.contains(j) and src(j).ctx == c and src(j).kind == "register") j else m)

  def owedRegistration(p: Proc, c: str, before: int): int = registrationIn(p.applied.filter(j => not(src(j).lost)), c, before)

  def unresolvedAt(p: Proc, c: str, before: int): bool = env.unresolved.contains(owedRegistration(p, c, before))

  def heldAt(p: Proc, c: str, before: int): bool =
    unresolvedAt(p, c, before) and registrationOf(c) == owedRegistration(p, c, before)

  def endPhase(t: int, p: Proc, before: int, cs: List[str]): List[Item] =
    val markers = cs.foldl([], (acc, c) =>
      if (unresolvedAt(p, c, before)) acc
      else acc.append({ ...newItem(c, "register", owedRegistration(p, c, before), Set(), t, now), rec: recoveryId, tag: "end" }))
    markers.select(w => not(heldInWindow(w))).concat(cs.foldl([], (acc, c) => acc.append(newItem(c, "rebuild_complete", 0, Set(), t, now))))

  action rebuildStep(t: int): bool =
    val p = proc(t)
    val at = fanout.rebuildAt
    val ws = if (at < fanout.rebuildTo) copyWrites(t, at)
      else endPhase(t, p, fanout.rebuildTo, COPY_ORDER.select(c => registeredIn(p.applied, c, fanout.rebuildTo) and not(heldAt(p, c, fanout.rebuildTo))))
    val out = appendItems(ws)
    val last = { seq: fanout.rebuildTo - 1, applied: p.applied, term: t, rev: checkpointRev }
    all {
      rebuildEnabled(t),
      if (ws.length() > 0 and not(holdsMboxFence(t))) all {
        fanout' = setProc(t, { ...p, role: "stopped" }),
        mailbox' = mailbox,
        clients' = clients,
      } else all {
        fanout' = if (at < fanout.rebuildTo) {
          ...setProc(t, rebuilt(p, at)), rebuildAt: at + 1, copied: fanout.copied.union(Set(at)),
        } else {
          ...fanout, rebuildAt: 0, rebuildTo: 0, rebuildKept: NO_RESTORE, progress: 0, rebuildRec: 0,
          through: fanout.rebuildTo - 1, rebuiltTo: items.length(),
          owed: CONTEXTS.filter(c => registeredIn(p.applied, c, fanout.rebuildTo) and heldAt(p, c, fanout.rebuildTo)),
          cp: last, acked: max2(fanout.acked, fanout.rebuildTo - 1), ack: { src: fanout.rebuildTo - 1, cp: last.seq },
          cpRevs: if (fanoutRestoreAhead) fanout.cpRevs.put(fanout.rebuildTo - 1, checkpointRev) else fanout.cpRevs,
        },
        mailbox' = { ...mailbox, items: out._1 },
        clients' = out._2,
      },
      env' = env, stream' = stream, fate' = fate,
    }

  def releasable(t: int): Set[str] = fanout.owed.filter(c => not(heldAt(proc(t), c, fanout.through + 1)))

  def releaseEnabled(t: int): bool = stepping(t) and fanout.rebuildTo == 0 and releasable(t) != Set()

  action release(t: int): bool =
    val p = proc(t)
    val ws = endPhase(t, p, fanout.through + 1, COPY_ORDER.select(c => releasable(t).contains(c)))
    val out = appendItems(ws)
    all {
      releaseEnabled(t),
      if (not(holdsMboxFence(t))) all {
        fanout' = setProc(t, { ...p, role: "stopped" }),
        mailbox' = mailbox,
        clients' = clients,
      } else all {
        fanout' = { ...fanout, owed: fanout.owed.exclude(releasable(t)) },
        mailbox' = { ...mailbox, items: out._1 },
        clients' = out._2,
      },
      env' = env, stream' = stream, fate' = fate,
    }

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

  action catchupWitness: bool = all {
    fanout.control.length() > fanout.witness.copy,
    fanout' = { ...fanout, witness: { copy: fanout.control.length(), through: stream.length() } },
    env' = env, stream' = stream, mailbox' = mailbox, clients' = clients, fate' = fate,
  }


  def floorOf(x: str): int = if (client(x).sid == mailbox.sid) client(x).mseq else 0

  def actPoint(c: str): int =
    val k = client(c)
    if (k.restoredThrough == NO_RESTORE and k.after == NO_RESTORE and k.reg == 0) 0
    else items.indices().fold(NEVER, (m, a) =>
      if (items[a].ctx == c and items[a].kind == "register" and items[a].src == k.reg and a + 1 > max2(k.restoredThrough, k.after))
        min2(m, a + 1)
      else m)

  def activated(c: str): bool = client(c).sid == mailbox.sid and client(c).rseq >= actPoint(c)

  def mergedAdmits(c: str, i: int): bool =
    val reg = client(c).reg
    val accepted = if (reg > 0) src(reg).topics else initialTopics(profile, c)
    src(i).topic == "D" or (i < reg and accepted.contains(src(i).topic)) or topicsOf(everything, c, i).contains(src(i).topic)

  def inView(c: str, q: int): bool =
    val e = itemAt(q)
    if (e.ctx == c) true
    else if (sessionOf(e.ctx) != sessionOf(c) or activated(c)) false
    else q > floorOf(e.ctx) and (
      (e.kind == "copy" and mergedAdmits(c, e.src)) or e.kind == "stream_replaced" or e.kind == "repository_withheld")

  def nextVisible(c: str): int =
    (client(c).rseq + 1).to(items.length()).fold(0, (m, q) =>
      if (m == 0 and not(itemAt(q).expired) and inView(c, q)) q
      else if (m > 0 and q < m and not(itemAt(q).expired) and inView(c, q)) q
      else m)

  def expiredBefore(c: str, upto: int): Set[int] =
    (client(c).rseq + 1).to(upto - 1).filter(q => itemAt(q).expired and inView(c, q)).map(q => itemAt(q).src)

  def handle(k: Client, c: str, q: int): Client =
    val e = itemAt(q)
    if (e.ctx == c and e.kind == "register" and e.src == k.reg and activated(c) and q > actPoint(c))
      { ...startRead(k), rseq: 0, after: q - 1, live: [] }
    else {
      ...k,
      rseq: q,
      mseq: if (e.ctx == c) max2(k.mseq, q) else k.mseq,
      srcSeq: if (e.kind == "copy") max2(k.srcSeq, e.src) else k.srcSeq,
    }

  def outcome(f: (str, int) -> str, c: str, q: int): (str, int) -> str =
    val e = itemAt(q)
    if (e.kind == "copy") f.put((sessionOf(c), e.src), "delivered")
    else if (e.kind == "repository_withheld") markGap(f, sessionOf(c), Set(e.src), "repository_withheld")
    else if (e.kind == "stream_replaced") markGap(f, sessionOf(c), e.cover, "store_loss")
    else f

  def readEnabled(c: str): bool = client(c).st == "up" and client(c).reading

  action readNext(c: str): bool =
    val k = client(c)
    val q = nextVisible(c)
    val upto = if (q == 0) items.length() + 1 else q
    val f = if (k.gapFlag) markGap(fate, sessionOf(c), expiredBefore(c, upto), "retention") else fate
    all {
      readEnabled(c),
      if (k.sid != mailbox.sid) all {
        clients' = clients.set(c, {
          ...k, sid: mailbox.sid, restoredThrough: mailbox.restoredThrough, mseq: 0, rseq: 0, after: NO_RESTORE,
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

  def pred(c: str, q: int): int = items.indices().fold(0, (m, a) => if (a + 1 < q and items[a].ctx == c) max2(m, a + 1) else m)

  def liveEnabled(c: str): bool = client(c).st == "up" and not(client(c).reading) and client(c).live.length() > 0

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

  def behind(c: str): bool = (client(c).rseq + 1).to(items.length()).exists(q => not(itemAt(q).expired) and inView(c, q))

  def heartbeatEnabled(c: str): bool =
    client(c).st == "up" and not(client(c).reading) and (
      behind(c) or retiredInForce(c) or client(c).sid != mailbox.sid or now > client(c).accAt)

  def reregistered(k: Client, c: str): (Src, Client, (str, int) -> str) =
    val g = stream.length() + 1
    val r = inForce(everything, c, g)._2
    val missed = (r + 1).to(g - 1).filter(j => src(j).kind == "msg" and acceptsMsg(everything, c, j))
    (
      { ...NO_SRC, kind: "register", ctx: c, topics: topicsOf(everything, c, g), rev: g },
      { ...startRead(k), reg: g, rseq: 0 },
      markGap(fate, sessionOf(c), missed, "context_retired"),
    )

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

  action startN: bool =
    val n = client("N")
    all {
      startNEnabled,
      clients' = clients
        .set("O", { ...client("O"), st: "stopped", reading: false, live: [] })
        .set("N", { ...n, st: "up", reading: true, gapFlag: now > n.accAt }),
      env' = env, stream' = stream, mailbox' = mailbox, fanout' = fanout, fate' = fate,
    }


  action publish(e: Src): bool = all {
    allowed("publish"), menu(env.profile).contains(e),
    stream' = stream.append({ ...e, at: if (e.topic == "G") now else 0 }),
    env' = spend("publish"), mailbox' = mailbox, fanout' = fanout, clients' = clients, fate' = fate,
  }

  action loseFrame(c: str): bool = all {
    allowed("lose"), client(c).live.length() > 0,
    clients' = clients.set(c, { ...client(c), live: client(c).live.slice(0, client(c).live.length() - 1) }),
    env' = spend("lose"), stream' = stream, mailbox' = mailbox, fanout' = fanout, fate' = fate,
  }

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

  action takeover: bool = all {
    allowed("takeover"), fanout.owner.term < 2,
    fanout' = { ...ownerWritten(2, "acquiring"), procs: fanout.procs.set(2, { ...proc(2), role: "acquiring", orev: nextOwnerRev }) },
    env' = spend("takeover"), stream' = stream, mailbox' = mailbox, clients' = clients, fate' = fate,
  }

  def stoppedProc: int = TERMS.fold(0, (m, u) => if (proc(u).role == "stopped") max2(m, u) else m)

  def fencedOut: bool = stoppedProc > 0 and TERMS.forall(u => proc(u).role != "active" and proc(u).role != "acquiring")

  def restarted(old: int, n: int, cur: int): Fanout = {
    ...ownerActivated(n),
    copyFences: fanout.copyFences.append({ term: n, at: stream.length() }),
    procs: fanout.procs.set(old, RETIRED).set(n, {
      role: "active", cur: cur, step: "copy", applied: fanout.cp.applied, orev: nextOwnerRev, fence: items.length(),
    }),
    passing: NO_SRC,
  }

  action restartOwner: bool =
    val t = fanout.owner.term
    val n = 1 + max2(t, max2(copyFence.term, mboxFence.term))
    val markers = replacedMarkers(n, fanout.cp.applied, fanout.cp.seq + 1, items, everything.filter(i => src(i).lost), fanout.contextRecordsThrough)
    val out = appendItems(markers)
    val fenced = { ...mailbox, fences: mailbox.fences.append({ term: n, at: items.length() }) }
    val from = min2(fanout.cp.seq + 1, if (mailbox.restoredThrough != NO_RESTORE) rebuildFromCopy(items) else rebuildFrom(items))
    all {
      if (fencedOut) all {
        fanout' = {
          ...restarted(stoppedProc, n, fanout.cp.seq + 1),
          rebuildAt: from, rebuildTo: stream.length() + 1, rebuildKept: NO_RESTORE, progress: from - 1,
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

  action reregisterN: bool = all {
    allowed("reregister"), registrationOf("N") > 0,
    stream' = stream.append({ ...NO_SRC, kind: "register", ctx: "N", topics: Set("A", "B", "C"), rev: stream.length() + 1 }),
    clients' = clients.set("N", { ...client("N"), reg: stream.length() + 1 }),
    env' = spend("reregister"), mailbox' = mailbox, fanout' = fanout, fate' = fate,
  }

  action unavailableN: bool = all {
    allowed("unavailable"), registrationOf("N") > 0,
    env' = { ...spend("unavailable"), unresolved: env.unresolved.union(Set(registrationOf("N"))) },
    stream' = stream, mailbox' = mailbox, fanout' = fanout, clients' = clients, fate' = fate,
  }

  action resolveN: bool = all {
    env.unresolved.contains(registrationOf("N")),
    env' = { ...env, unresolved: env.unresolved.exclude(Set(registrationOf("N"))) },
    stream' = stream, mailbox' = mailbox, fanout' = fanout, clients' = clients, fate' = fate,
  }

  action retireO: bool = all {
    allowed("retire"), profile == "move", client("O").st == "stopped",
    stream' = stream.append({ ...NO_SRC, kind: "retire", ctx: "O", named: inForce(everything, "O", stream.length() + 1)._2 }),
    env' = spend("retire"), mailbox' = mailbox, fanout' = fanout, clients' = clients, fate' = fate,
  }

  action absenceRetire(t: int, c: str, named: int): bool = all {
    allowed("retire"), profile == "absence", stepping(t),
    client(c).st == "off", now > client(c).offAt,
    if (named == 0) true else (named <= stream.length() and src(named).ctx == c and isContextRecord(src(named))),
    if (copyFence.term == t) all {
      stream' = stream.append({ ...NO_SRC, kind: "retire", ctx: c, named: named, term: t }),
      fanout' = fanout,
    } else all {
      stream' = stream, fanout' = setProc(t, { ...proc(t), role: "stopped" }),
    },
    env' = spend("retire"), mailbox' = mailbox, clients' = clients, fate' = fate,
  }

  action tick: bool = all {
    allowed("tick"), CONTEXTS.forall(c => not(client(c).reading)),
    env' = { ...spend("tick"), now: now + 1 },
    stream' = stream, mailbox' = mailbox, fanout' = fanout, clients' = clients, fate' = fate,
  }

  action expire(q: int): bool = all {
    allowed("expire"), q >= 1, q <= items.length(),
    itemAt(q).kind == "copy", not(itemAt(q).expired), itemAt(q).at < now,
    mailbox' = { ...mailbox, items: items.replaceAt(q - 1, { ...itemAt(q), expired: true }) },
    env' = spend("expire"), stream' = stream, fanout' = fanout, clients' = clients, fate' = fate,
  }

  def lastContextRecord: int = everything.fold(0, (m, i) => if (isContextRecord(src(i))) max2(m, i) else m)

  pure def restoreForms(p: str): Set[str] =
    val b = baseOf(p)
    val forms =
      if (b == "restore") Set("streams", "fanout")
      else if (b == "notificationsRestore" or b == "notificationsRestoreAuthority") Set("notifications")
      else if (b == "restartRestore" or b == "heldRestore") Set("streams")
      else if (b == "repeatRestore") Set("notifications", "fanout", "back")
      else if (b == "restartFanoutRestore") Set("fanout")
      else if (b == "splitHalves") Set("streams", "notifications", "fanout")
      else Set()
    forms.filter(f => splitOf(p).form == "any" or splitOf(p).form == f)

  pure def belowCut(k: int, last: int): bool = k <= last

  pure def keepMatches(s: Split, k: int): bool = not(belowCut(k, s.keepMin - 1)) and belowCut(k, s.keepMax)

  pure def recordsMatch(s: Split, kept: bool): bool = s.records == "any" or (s.records == "kept") == kept

  pure def spentMatches(s: Split, spent: Set[str]): bool =
    s.spent.keys().forall(e => s.spent.get(e) == spent.contains(e))

  def cutAt(form: str, k: int, j: int): Cut = {
    form: form, k: k, kept: form == "fanout" or j == stream.length(),
    spent: env.budget.keys().filter(e => not(allowed(e))),
  }

  def restoreAllowed(cut: Cut): bool =
    val split = splitOf(env.profile)
    and {
      allowed("restore"), not(allowed("restart")), restoreForms(env.profile).contains(cut.form),
      spentMatches(split, cut.spent), keepMatches(split, cut.k), recordsMatch(split, cut.kept),
    }

  def takeRestore(cut: Cut): Env = {
    ...spend("restore"), cut: if (profile == "splitHalves") cut else env.cut,
  }

  pure def kHalves(cut: Cut): bool = Set(0, 1, 2).forall(last =>
    Set(true, false).filter(first => keepMatches(
      if (first) { ...WHOLE, keepMax: last } else { ...WHOLE, keepMin: last + 1 }, cut.k)).size() == 1)

  pure def recordsHalves(cut: Cut): bool =
    Set("kept", "lost").filter(half => recordsMatch({ ...WHOLE, records: half }, cut.kept)).size() == 1

  pure def spentHalves(cut: Cut, event: str): bool =
    Set(true, false).filter(half => spentMatches({ ...WHOLE, spent: Map(event -> half) }, cut.spent)).size() == 1

  def splitHalvesHolds: bool = env.cut.k < 0 or (
    kHalves(env.cut) and recordsHalves(env.cut) and spentHalves(env.cut, "register") and spentHalves(env.cut, "publish"))

  def fenceAllowed(kept: bool): bool =
    val fence = splitOf(env.profile).fence
    fence == "any" or (fence == "kept") == kept

  def copyFenceAllowed(kept: bool): bool =
    val c = splitOf(env.profile).copyFence
    c == "any" or (c == "kept") == kept

  def restoreCutSeen(form: str): bool = env.cut.k >= 0 and env.cut.form == form

  def restoredStream(j: int): List[Src] =
    stream.foldl([], (acc, e) => acc.append(if (acc.length() < j) e else { ...e, lost: true }))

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
    val from = rebuildFromCopy(kept)
    val cut = cutAt("streams", k, j)
    all {
      restoreAllowed(cut), k >= 0, k <= items.length(), j >= lastContextRecord, j <= stream.length(),
      fenceAllowed(newestFence(fences) == { term: t, at: p.fence }), copyFenceAllowed(copyFence.at <= j),
      stream' = restoredStream(j),
      if (newestFence(fences) == { term: t, at: p.fence } and newestFence(copyFences).term == t and fanout.passing.term != t) all {
        mailbox' = { sid: mailbox.sid + 1, restoredThrough: k, fences: fences, items: written._1 },
        clients' = written._2,
        fanout' = {
          ...fanout, copyFences: copyFences, barredFrom: barredFrom,
          cp: { seq: boundary(p) - 1, applied: p.applied, term: t, rev: checkpointRev }, cpBefore: max2(fanout.cpBefore, fanout.cp.seq),
          rebuildAt: from, rebuildTo: stream.length() + 1, rebuildKept: boundary(p) - 1,
          progress: from - 1, contextRecordsThrough: stream.length(), rebuildRec: recoveryId + 1,
        },
      } else all {
        mailbox' = { sid: mailbox.sid + 1, restoredThrough: k, fences: fences, items: kept },
        clients' = cleared,
        fanout' = {
          ...setProc(t, { ...p, role: "stopped" }), copyFences: copyFences, barredFrom: barredFrom, contextRecordsThrough: stream.length(),
          rebuildRec: recoveryId + 1,
        },
      },
      env' = takeRestore(cut), fate' = fate,
    }

  action restoreNotifications(j: int, replace: bool): bool =
    val t = fanout.owner.term
    val p = proc(t)
    val copyFences = fanout.copyFences.select(f => f.at <= j)
    val barredFrom = if (fanout.activation.at > j) items.length() else fanout.barredFrom
    val out = appendItems(replacedMarkers(t, p.applied, boundary(p), items, (j + 1).to(stream.length()), stream.length()))
    val relanded = stream.slice(j, stream.length()).foldl(restoredStream(j), (acc, e) =>
      if (isContextRecord(e) and not(replace and e.ctx == "N")) acc.append(e) else acc)
    val g = relanded.length() + 1
    val landed = if (replace) relanded.append({ ...NO_SRC, kind: "register", ctx: "N", topics: topicsOf(everything, "N", stream.length() + 1), rev: g })
      else relanded
    val from = rebuildFrom(items)
    val cut = cutAt("notifications", items.length(), j)
    all {
      restoreAllowed(cut), p.role == "active", j >= 0, j <= stream.length(),
      not(replace) or (registrationOf("N") > j and client("N").st == "idle"),
      stream' = landed,
      if (newestFence(copyFences).term == t and fanout.passing.term != t) all {
        mailbox' = { ...mailbox, items: out._1 },
        clients' = if (replace) out._2.set("N", { ...out._2.get("N"), reg: g }) else out._2,
        fanout' = {
          ...fanout, copyFences: copyFences, barredFrom: barredFrom,
          cp: { seq: boundary(p) - 1, applied: p.applied, term: t, rev: checkpointRev }, cpBefore: max2(fanout.cpBefore, fanout.cp.seq),
          rebuildAt: from, rebuildTo: landed.length() + 1, rebuildKept: boundary(p) - 1,
          progress: from - 1, contextRecordsThrough: stream.length(),
        },
      } else all {
        mailbox' = mailbox,
        clients' = if (replace) clients.set("N", { ...client("N"), reg: g }) else clients,
        fanout' = { ...setProc(t, { ...p, role: "stopped" }), copyFences: copyFences, barredFrom: barredFrom, contextRecordsThrough: stream.length() },
      },
      env' = { ...takeRestore(cut), backup: if (allowed("back")) everything.filter(i => not(src(i).lost)) else env.backup },
      fate' = fate,
    }

  action restoreFanout(s: int): bool =
    val t = fanout.owner.term
    val p = proc(t)
    val applied = fanout.cp.applied.filter(i => i <= s)
    val from = s + 1
    val key = ownerAt(fanout.cpRevs.get(s))
    val restored = { seq: s, applied: applied, term: key.term, rev: fanout.cpRevs.get(s) }
    val barredFrom = if (fanout.activation.rev > restored.rev) items.length() else fanout.barredFrom
    val cut = cutAt("fanout", items.length(), stream.length())
    all {
      restoreAllowed(cut), p.role == "active", fanout.cpRevs.keys().contains(s), s < fanout.cp.seq,
      fanout' = if (key == fanout.owner) {
        ...setProc(t, { ...p, cur: from, step: "copy", applied: applied }),
        cp: { seq: boundary(p) - 1, applied: p.applied, term: t, rev: checkpointRev }, cpBefore: max2(fanout.cpBefore, fanout.cp.seq),
        rebuildAt: from, rebuildTo: stream.length() + 1, rebuildKept: boundary(p) - 1, progress: from - 1, barredFrom: barredFrom,
      } else {
        ...setProc(t, { ...p, role: "stopped" }),
        owner: key, cp: restored, cpBefore: max2(fanout.cpBefore, fanout.cp.seq), barredFrom: barredFrom,
      },
      env' = takeRestore(cut), stream' = stream, mailbox' = mailbox, clients' = clients, fate' = fate,
    }

  action restoreNotificationsBack: bool =
    val t = fanout.owner.term
    val p = proc(t)
    val j = env.backup.fold(0, (m, i) => max2(m, i))
    val restored = stream.indices().fold(stream, (acc, a) => acc.replaceAt(a, { ...stream[a], lost: not(env.backup.contains(a + 1)) }))
    val copyFences = fanout.copyFences.select(f => f.at <= j)
    val barredFrom = if (fanout.activation.at > j) items.length() else fanout.barredFrom
    val out = appendItems(replacedMarkers(t, p.applied, boundary(p), items, everything.filter(i => not(env.backup.contains(i))), stream.length()))
    val from = rebuildFrom(items)
    val cut = cutAt("back", items.length(), j)
    all {
      restoreAllowed(cut), allowed("back"), p.role == "active", env.backup != Set(),
      everything.forall(i => (isContextRecord(src(i)) and not(src(i).lost)) implies
        env.backup.exists(b => src(b).ctx == src(i).ctx and src(b).rev == src(i).rev)),
      stream' = restored,
      if (newestFence(copyFences).term == t and fanout.passing.term != t) all {
        mailbox' = { ...mailbox, items: out._1 },
        clients' = out._2,
        fanout' = {
          ...fanout, copyFences: copyFences, barredFrom: barredFrom,
          cp: { seq: boundary(p) - 1, applied: p.applied, term: t, rev: checkpointRev }, cpBefore: max2(fanout.cpBefore, fanout.cp.seq),
          rebuildAt: from, rebuildTo: stream.length() + 1, rebuildKept: boundary(p) - 1,
          progress: from - 1, contextRecordsThrough: stream.length(),
        },
      } else all {
        mailbox' = mailbox,
        clients' = clients,
        fanout' = { ...setProc(t, { ...p, role: "stopped" }), copyFences: copyFences, barredFrom: barredFrom, contextRecordsThrough: stream.length() },
      },
      env' = { ...takeRestore(cut), budget: env.budget.set("restore", env.budget.get("restore") - 1).set("back", 0) },
      fate' = fate,
    }

  action stutter: bool = all {
    env' = env, stream' = stream, mailbox' = mailbox, fanout' = fanout, clients' = clients, fate' = fate,
  }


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
    copyStep(t), commitStep(t), acquireStep(t), rebuildStep(t), rebuildCommit(t), writerPass(t),
    nondet ok = Set(true, false).oneOf()
    writerCopy(t, ok),
  }

  action clientStep: bool = any {
    nondet c = CONTEXTS.oneOf()
    any { readNext(c), handleLive(c), heartbeat(c), unstall(c), connect(c) },
    startN,
  }

  action systemStep: bool = any { environmentStep, fanoutStep, clientStep }


  def fanoutBusy: bool =
    TERMS.exists(t => copyEnabled(t) or commitEnabled(t) or acquireEnabled(t) or rebuildEnabled(t) or releaseEnabled(t)) or passRequired or
    fencedOut or TERMS.exists(t => fanout.passing.term == t and proc(t).role == "active")

  def clientBusy(c: str): bool = clientCanAct(c) or (c == "N" and startNEnabled)

  def quiescentFor(s: str): bool = not(fanoutBusy) and CONTEXTS.forall(c => sessionOf(c) == s implies not(clientBusy(c)))

  def settled: bool = SESSIONS.forall(s => quiescentFor(s))

  def promiseFor(s: str): bool = everything.forall(i => eligible(s, i) implies fate.keys().contains((s, i)))

  def fateSeen(kind: str): bool = fate.keys().exists(key => fate.get(key) == kind)

  def settledWith(kind: str): bool = settled and fateSeen(kind)

  action traceStep(reached: bool): bool = any { all { not(reached), systemStep }, all { reached, stutter } }



  def deliveredOrGapHolds: bool = settled implies SESSIONS.forall(s => promiseFor(s))

  def othersUndelayedHolds: bool = SESSIONS.forall(s => quiescentFor(s) implies promiseFor(s))

  def windowNoLossHolds: bool = CONTEXTS.forall(c =>
    client(c).sid == mailbox.sid implies items.indices().forall(a =>
      (a < client(c).mseq and items[a].ctx == c and items[a].kind == "copy") implies
        fate.keys().contains((sessionOf(c), items[a].src))))

  def quietFollowAppliesHolds: bool = TERMS.forall(t =>
    proc(t).role == "active" implies range(1, proc(t).cur).foldl(true, (ok, i) =>
      ok and (src(i).kind == "follow" implies proc(t).applied.contains(i))))

  def formerOwnerRefusedHolds: bool = and {
    fanout.cp.rev > fanout.owner.rev implies fanout.cp.term == fanout.owner.term,
    items.indices().forall(a => items[a].term > 0 implies items[a].term == fenceBefore(a + 1).term),
    1.to(stream.length()).forall(i => (src(i).term > 0 and not(src(i).lost)) implies src(i).term == copyFenceBefore(i).term),
    rising(mailbox.fences),
    rising(fanout.copyFences),
  }

  def rolledBackOwnerStoresNothingHolds: bool =
    items.indices().forall(a => a >= fanout.barredFrom implies items[a].term != fanout.activation.term)

  def ackAtCheckpointHolds: bool =
    fanout.ack.src <= fanout.ack.cp and 1.to(fanout.acked).forall(i => fanout.copied.contains(i))

  def forcedRestartRebuildOpen: bool = fanout.rebuildTo > 0 and fanout.rebuildKept == NO_RESTORE

  def ackedCoveredHolds: bool =
    fanout.acked <= max2(fanout.cp.seq, fanout.cpBefore) or (forcedRestartRebuildOpen and fanout.acked < fanout.rebuildTo)

  def rebuildProgressStoredHolds: bool = fanout.rebuildTo > 0 implies fanout.progress < fanout.rebuildAt

  def boundaryKnown: Set[int] = everything.filter(j => j <= fanout.through and not(src(j).lost))

  def resolvedMarkerBefore(c: str, b: int): bool =
    val r = registrationIn(boundaryKnown, c, fanout.through + 1)
    not(registeredIn(boundaryKnown, c, fanout.through + 1)) or env.unresolved.contains(r) or
      items.indices().exists(a =>
        a < b and items[a].ctx == c and items[a].kind == "register" and items[a].src == r and
          (a + 1 > fanout.rebuiltTo or (r > fanout.through and items[a].tag == "own")))

  def markerBeforeRebuildCompleteHolds: bool = items.indices().forall(b =>
    items[b].kind != "rebuild_complete" or b + 1 <= fanout.rebuiltTo or resolvedMarkerBefore(items[b].ctx, b))

  def sourceOrderHolds: bool = items.indices().forall(a => items.indices().forall(b =>
    (a < b and items[a].src > 0 and items[b].src > 0 and not(isRepeat(b)) and
      sessionOf(items[a].ctx) == sessionOf(items[b].ctx)) implies items[a].src <= items[b].src))

  def copiesOnceHolds: bool = items.indices().forall(a => items.indices().forall(b =>
    (a < b and items[a].src > 0 and items[a].ctx == items[b].ctx and items[a].kind == items[b].kind and
      items[a].src == items[b].src and items[a].rec == items[b].rec and items[a].tag == items[b].tag) implies items[a].expired))

  def repositoryItem(a: int): bool =
    if (items[a].kind != "copy" and items[a].kind != "repository_withheld") false else src(items[a].src).topic == "G"

  def decidesFor(j: int, a: int): bool =
    src(j).kind == "pass" and src(j).covered >= src(items[a].src).at and (src(j).ok or items[a].kind == "repository_withheld")

  def latePassDecidesNothingHolds: bool = items.indices().forall(a =>
    if (repositoryItem(a)) everything.exists(j => decidesFor(j, a)) else true)


  def controlLeadsByOnePassHolds: bool = and {
    everything.forall(i =>
      if (src(i).kind != "pass") true
      else if (src(i).newest < 1) false
      else decided(fanout.control[src(i).newest - 1]) == decided(src(i))),
    lead <= 1 or (fanout.contextRecordsThrough != NO_RESTORE and deciding == Set()),
  }

  def passChainsDecodeHolds: bool = and {
    fanout.control.indices().forall(q => fanout.control[q].pred == q),
    everything.forall(i =>
      if (src(i).kind != "pass" or src(i).lost) true
      else src(i).pred < seqOf(i) and src(i).pred == passTipBefore(i)),
  }

  def copyMatchesPassHolds: bool = everything.forall(i =>
    if (src(i).kind != "pass" or src(i).copy < 1) true
    else decided(fanout.control[src(i).copy - 1]) == decided(src(i)))

  def witnessOnNewestPassHolds: bool = everything.forall(i =>
    if (i > fanout.witness.through or src(i).kind != "pass") true else src(i).copy <= fanout.witness.copy)

  def decidedOnlyByStoredPassHolds: bool = items.indices().forall(a =>
    if (repositoryItem(a)) everything.exists(j => decidesFor(j, a) and (items[a].nid < notificationsId or not(src(j).lost)))
    else true)

  def noPassOfEarlierIdentityDecidesHolds: bool = items.indices().forall(a =>
    if (repositoryItem(a)) everything.exists(j => decidesFor(j, a) and src(j).nid == items[a].nid) else true)
}

module deliveryPromise {
  import promise.*

  action init = nondet p = Set("window", "takeover", "move", "authority", "absence").oneOf() initProfile(p)
  action step = systemStep

  invariant deliveredOrGap = deliveredOrGapHolds
  invariant othersUndelayed = othersUndelayedHolds
  invariant windowNoLoss = windowNoLossHolds
  invariant quietFollowApplies = quietFollowAppliesHolds
  invariant formerOwnerRefused = formerOwnerRefusedHolds
  invariant ackAtCheckpoint = ackAtCheckpointHolds
  invariant ackedCovered = ackedCoveredHolds
  invariant sourceOrder = sourceOrderHolds
  invariant copiesOnce = copiesOnceHolds
  invariant rolledBackOwnerStoresNothing = rolledBackOwnerStoresNothingHolds
  invariant rebuildProgressStored = rebuildProgressStoredHolds
  invariant markerBeforeRebuildComplete = markerBeforeRebuildCompleteHolds
  invariant latePassDecidesNothing = latePassDecidesNothingHolds
  invariant controlLeadsByOnePass = controlLeadsByOnePassHolds
  invariant passChainsDecode = passChainsDecodeHolds
  invariant copyMatchesPass = copyMatchesPassHolds
  invariant witnessOnNewestPass = witnessOnNewestPassHolds
  invariant decidedOnlyByStoredPass = decidedOnlyByStoredPassHolds
  invariant noPassOfEarlierIdentityDecides = noPassOfEarlierIdentityDecidesHolds

  observation deliveredSeen = settledWith("delivered")
  observation retentionGapSeen = settledWith("retention")
  observation contextRetiredGapSeen = settledWith("context_retired")
  observation repositoryWithheldGapSeen = settledWith("repository_withheld")
  observation quietFollowAfterTakeoverSeen = settled and fanout.owner.term == 2 and
    items.indices().exists(a => items[a].term == 2 and items[a].kind == "copy" and
      src(items[a].src).topic == "B" and fate.keys().contains(("s1", items[a].src)))
  observation mergedViewSeen = settled and activated("N") and client("O").st == "stopped" and
    items.indices().exists(a =>
      items[a].ctx == "O" and items[a].kind == "copy" and a + 1 > client("O").mseq and
      fate.keys().contains(("s1", items[a].src)) and fate.get(("s1", items[a].src)) == "delivered" and
      items.indices().forall(b => not(items[b].ctx == "N" and items[b].src == items[a].src)))

  run fullWindowTest = initProfile("window")
    .then(publish(msg("A"))).then(publish(msg("A"))).then(stall("R"))
    .then(copyStep(1)).then(commitStep(1)).then(copyStep(1)).then(commitStep(1))
    .then(readNext("O")).then(readNext("O")).then(readNext("O"))
    .expect(quiescentFor("s1") and promiseFor("s1") and not(quiescentFor("s2")) and windowNoLoss)

  run widenedMoveTest = initProfile("move")
    .then(registerN).then(publish(msg("B"))).then(publish(msg("A")))
    .then(copyStep(1)).then(commitStep(1)).then(copyStep(1)).then(commitStep(1))
    .then(copyStep(1)).then(commitStep(1))
    .then(handleLive("O")).then(startN)
    .then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .expect(settled and promiseFor("s1") and fate.get(("s1", 2)) == "delivered")

  run activationTest = initProfile("move")
    .then(publish(msg("A"))).then(registerN).then(startN).then(readNext("N"))
    .then(copyStep(1)).then(commitStep(1)).then(copyStep(1)).then(commitStep(1))
    .then(handleLive("N")).then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .expect(settled and promiseFor("s1") and fate.get(("s1", 1)) == "delivered")

  run restoredFloorTest = initProfile("restore")
    .then(publish(msg("D"))).then(restore(0, 2))
    .then(rebuildStep(1)).then(rebuildStep(1)).then(rebuildStep(1)).then(rebuildStep(1))
    .then(registerN).then(commitStep(1)).then(copyStep(1)).then(commitStep(1))
    .then(startN)
    .then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .expect(settled and promiseFor("s1") and fate.get(("s1", 3)) == "store_loss" and copiesOnce)

  run restoredFrameWaitsTest = initProfile("restore")
    .then(publish(msg("D"))).then(restore(0, 2))
    .then(handleLive("O"))
    .expect(client("O").reading and client("O").live == [1] and client("O").rseq == 2)
    .then(rebuildStep(1)).then(rebuildStep(1)).then(rebuildStep(1)).then(rebuildStep(1)).then(commitStep(1))
    .then(readNext("O")).then(readNext("O")).then(readNext("O")).then(readNext("O")).then(readNext("O"))
    .then(readNext("O")).then(readNext("O"))
    .expect(settled and promiseFor("s1") and fate.get(("s1", 3)) == "store_loss" and copiesOnce)

  run rebuiltCopyTest = initProfile("restore")
    .then(publish(msg("D"))).then(copyStep(1)).then(commitStep(1)).then(restore(2, 3))
    .then(rebuildStep(1)).then(rebuildStep(1)).then(rebuildStep(1))
    .then(readNext("O")).then(readNext("O")).then(readNext("O")).then(readNext("O"))
    .then(readNext("O")).then(readNext("O")).then(readNext("O")).then(readNext("O"))
    .expect(settled and promiseFor("s1") and fate.get(("s1", 3)) == "delivered" and copiesOnce)

  run keptMarkerActivationTest = initProfile("restore")
    .then(registerN).then(copyStep(1)).then(commitStep(1)).then(startN)
    .then(publish(msg("D"))).then(copyStep(1)).then(commitStep(1))
    .then(restore(4, 3)).then(rebuildStep(1)).then(rebuildStep(1))
    .then(readNext("N"))
    .expect(client("N").restoredThrough == 4 and itemAt(3).ctx == "N" and itemAt(3).kind == "register" and
      actPoint("N") == 8 and itemAt(8).ctx == "N" and itemAt(8).kind == "register" and itemAt(8).src == 3 and
      itemAt(10).ctx == "N" and itemAt(10).kind == "rebuild_complete" and markerBeforeRebuildComplete and copiesOnce)
    .then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .expect(client("N").rseq == 3 and not(activated("N")))
    .then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .expect(settled and promiseFor("s1") and fate.get(("s1", 4)) == "delivered" and activated("N") and copiesOnce)

  run markerAboveRestoreActivationTest = initProfile("restore")
    .then(registerN).then(publish(msg("B"))).then(restore(2, 3))
    .expect(fanout.rebuildAt == 2 and fanout.rebuildTo == 5 and proc(1).cur == 3)
    .then(rebuildStep(1)).then(rebuildStep(1)).then(rebuildStep(1)).then(rebuildStep(1)).then(commitStep(1)).then(startN)
    .expect(client("N").sid == 1 and itemAt(3).ctx == "O" and itemAt(3).kind == "stream_replaced" and itemAt(3).cover == Set() and
      itemAt(4).ctx == "N" and itemAt(4).kind == "register" and
      itemAt(5).ctx == "N" and itemAt(5).kind == "stream_replaced" and itemAt(5).cover == Set(4) and
      itemAt(6).ctx == "O" and itemAt(6).kind == "register" and itemAt(6).src == 0 and
      itemAt(7).ctx == "N" and itemAt(7).kind == "register" and itemAt(7).src == 3 and
      itemAt(8).ctx == "O" and itemAt(8).kind == "rebuild_complete" and
      itemAt(9).ctx == "N" and itemAt(9).kind == "rebuild_complete" and fanout.cp.seq == 4)
    .then(readNext("N"))
    .expect(client("N").restoredThrough == 2 and client("N").streamGaps == 1 and fate.get(("s1", 4)) == "store_loss" and
      actPoint("N") == 4)
    .then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .expect(client("N").rseq == 3 and not(activated("N")))
    .then(readNext("N"))
    .expect(client("N").rseq == 4 and activated("N"))
    .then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .expect(client("N").rseq == 2 and client("N").after == 6 and actPoint("N") == 7 and not(activated("N")))
    .then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .expect(settled and promiseFor("s1") and copiesOnce)

  run notificationsRestoreTest = initProfile("notificationsRestore")
    .then(registerN).then(copyStep(1)).then(commitStep(1)).then(publish(msg("D")))
    .then(restoreNotifications(3, false))
    .expect(mailbox.sid == 1 and fanout.rebuildAt == 3 and fanout.rebuildTo == 5 and
      itemAt(5).ctx == "N" and itemAt(5).kind == "stream_replaced" and itemAt(5).cover == Set(4))
    .then(rebuildStep(1)).then(rebuildStep(1)).then(rebuildStep(1)).then(commitStep(1))
    .then(startN).then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .expect(client("N").rseq == 4 and client("N").after == 6 and actPoint("N") == 7 and not(activated("N")))
    .then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .expect(settled and promiseFor("s1") and fate.get(("s1", 4)) == "store_loss" and
      client("N").streamGaps == 0 and sourceOrder and copiesOnce)

  run notificationsOnlyPathTest = initProfile("notificationsRestore")
    .then(registerN).then(publish(msg("B"))).then(restoreNotifications(3, false))
    .expect(fanout.rebuildAt == 2 and fanout.rebuildTo == 5)
    .then(rebuildStep(1)).then(rebuildStep(1)).then(rebuildStep(1)).then(rebuildStep(1)).then(commitStep(1))
    .then(startN)
    .then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .expect(client("N").rseq == 4 and client("N").after == 6 and actPoint("N") == 7 and not(activated("N")))
    .then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .expect(settled and promiseFor("s1") and fate.get(("s1", 4)) == "store_loss" and mailbox.sid == 1 and
      client("N").streamGaps == 0 and itemAt(3).ctx == "O" and itemAt(3).kind == "stream_replaced" and
      itemAt(3).cover == Set() and itemAt(4).ctx == "N" and itemAt(4).kind == "register" and
      itemAt(5).ctx == "N" and itemAt(5).kind == "stream_replaced" and itemAt(5).cover == Set(4) and
      itemAt(6).ctx == "O" and itemAt(6).kind == "register" and itemAt(6).src == 0 and
      itemAt(7).ctx == "N" and itemAt(7).kind == "register" and itemAt(7).src == 3 and
      itemAt(9).ctx == "N" and itemAt(9).kind == "rebuild_complete" and copiesOnce)

  run relandedRegistrationTest = initProfile("notificationsRestore")
    .then(registerN).then(publish(msg("B"))).then(restoreNotifications(2, false))
    .expect(src(3).lost and src(4).lost and src(5).kind == "register" and src(5).rev == 3 and not(src(5).lost) and
      fanout.rebuildAt == 2 and fanout.rebuildTo == 6)
    .then(rebuildStep(1)).then(rebuildStep(1)).then(rebuildStep(1)).then(rebuildStep(1)).then(rebuildStep(1))
    .then(commitStep(1))
    .expect(itemAt(4).ctx == "N" and itemAt(4).kind == "register" and itemAt(4).src == 5 and
      itemAt(5).ctx == "N" and itemAt(5).kind == "stream_replaced" and itemAt(5).cover == Set(4) and
      itemAt(7).ctx == "N" and itemAt(7).kind == "register" and itemAt(7).src == 5 and
      itemAt(9).ctx == "N" and itemAt(9).kind == "rebuild_complete")
    .then(startN)
    .then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .expect(settled and promiseFor("s1") and fate.get(("s1", 4)) == "store_loss" and client("N").reg == 3 and copiesOnce)

  run replacedRegistrationTest = initProfile("notificationsRestore")
    .then(registerN).then(publish(msg("B"))).then(restoreNotifications(2, true))
    .expect(src(3).lost and src(4).lost and src(5).kind == "register" and src(5).rev == 5 and
      not(src(5).lost) and stream.length() == 5 and affectedBy("N", 4) and fanout.contextRecordsThrough == 4 and
      fanout.rebuildTo == 6)
    .then(rebuildStep(1)).then(rebuildStep(1)).then(rebuildStep(1)).then(rebuildStep(1)).then(rebuildStep(1))
    .then(commitStep(1))
    .expect(itemAt(4).ctx == "N" and itemAt(4).kind == "register" and itemAt(4).src == 5 and
      itemAt(5).ctx == "N" and itemAt(5).kind == "stream_replaced" and itemAt(5).cover == Set(4) and
      itemAt(7).ctx == "N" and itemAt(7).kind == "register" and itemAt(7).src == 5 and
      itemAt(9).ctx == "N" and itemAt(9).kind == "rebuild_complete")
    .then(startN)
    .then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .expect(client("N").rseq == 4 and client("N").after == 6 and actPoint("N") == 7 and not(activated("N")))
    .then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .expect(settled and promiseFor("s1") and fate.get(("s1", 4)) == "store_loss" and client("N").reg == 5 and copiesOnce)

  run fanoutRestoreTest = initProfile("restore")
    .then(registerN).then(copyStep(1)).then(commitStep(1))
    .then(restoreFanout(1)).then(rebuildStep(1)).then(rebuildStep(1)).then(rebuildStep(1)).then(commitStep(1))
    .then(publish(msg("D"))).then(copyStep(1)).then(commitStep(1))
    .then(startN).then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .expect(client("N").rseq == 7 and client("N").after == 4 and actPoint("N") == 5 and activated("N"))
    .then(readNext("N")).then(readNext("N"))
    .expect(settled and promiseFor("s1") and fate.get(("s1", 4)) == "delivered" and sourceOrder and
      not(items.indices().exists(b => isRepeat(b) and items[b].kind != "register")) and copiesOnce)

  run restartRestoreTest = initProfile("restartRestore")
    .then(publish(msg("D"))).then(copyStep(1)).then(restartOwner).then(restore(2, 3))
    .expect(proc(2).role == "stopped" and items.length() == 2)
    .then(restartOwner)
    .expect(fanout.owner.term == 3 and fanout.rebuildAt == 2 and fanout.rebuildTo == 4)
    .then(rebuildStep(3)).then(rebuildStep(3)).then(rebuildStep(3)).then(commitStep(3))
    .then(readNext("O")).then(readNext("O")).then(readNext("O")).then(readNext("O"))
    .then(readNext("O")).then(readNext("O")).then(readNext("O")).then(readNext("O"))
    .expect(settled and promiseFor("s1") and fate.get(("s1", 3)) == "delivered" and sourceOrder and copiesOnce)

  run restartFanoutRestoreTest = initProfile("restartFanoutRestore")
    .then(registerN).then(copyStep(1)).then(restartOwner).then(restoreFanout(1))
    .expect(proc(2).role == "stopped" and fanout.owner == START_OWNER and fanout.cp.seq == 1)
    .then(restartOwner)
    .expect(fanout.owner.term == 3 and proc(3).cur == 2 and fanout.rebuildAt == 2 and fanout.rebuildTo == 4)
    .then(rebuildStep(3)).then(rebuildStep(3)).then(rebuildStep(3)).then(commitStep(3))
    .expect(itemAt(4).ctx == "O" and itemAt(4).kind == "register" and itemAt(4).src == 0 and
      itemAt(5).ctx == "N" and itemAt(5).kind == "register" and itemAt(5).src == 3 and
      itemAt(6).ctx == "O" and itemAt(6).kind == "rebuild_complete" and
      itemAt(7).ctx == "N" and itemAt(7).kind == "rebuild_complete" and fanout.cp.seq == 3)
    .then(publish(msg("D"))).then(copyStep(3)).then(commitStep(3))
    .then(startN).then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .expect(client("N").rseq == 7 and client("N").after == 4 and actPoint("N") == 5 and activated("N"))
    .then(readNext("N")).then(readNext("N"))
    .expect(settled and promiseFor("s1") and fate.get(("s1", 4)) == "delivered" and sourceOrder and
      not(items.indices().exists(b => isRepeat(b) and items[b].kind != "register")) and copiesOnce)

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
      itemAt(4).cover == Set(4) and fanout.rebuildAt == 2 and fanout.rebuildTo == 5 and formerOwnerRefused and
      rolledBackOwnerStoresNothing)
    .then(rebuildStep(3)).then(rebuildStep(3)).then(rebuildStep(3)).then(rebuildStep(3)).then(commitStep(3))
    .expect(itemAt(5).ctx == "N" and itemAt(5).kind == "register" and itemAt(5).src == 3 and itemAt(5).tag == "own" and
      itemAt(5).rec == 1 and itemAt(6).ctx == "N" and itemAt(6).kind == "stream_replaced" and itemAt(6).cover == Set(4) and
      itemAt(8).ctx == "N" and itemAt(8).kind == "register" and itemAt(8).src == 3 and itemAt(8).tag == "end" and
      itemAt(10).ctx == "N" and itemAt(10).kind == "rebuild_complete" and fanout.rebuiltTo == 6)
    .then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .expect(settled and promiseFor("s1") and fate.get(("s1", 4)) == "store_loss" and formerOwnerRefused and
      rolledBackOwnerStoresNothing and copiesOnce)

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
    .expect(fanout.cpBefore == 0 and fanout.acked == 4 and fanout.ack == { src: 4, cp: 4 } and
      fanout.copied == Set(1, 2, 3, 4) and ackAtCheckpoint and ackedCovered)
    .then(restoreFanout(1))
    .expect(proc(2).role == "stopped" and fanout.owner == START_OWNER and proc(2).orev != fanout.owner.rev and
      fanout.cp == { seq: 1, applied: Set(), term: 1, rev: 2 } and fanout.cp.rev > fanout.owner.rev and
      fanout.cp.term == fanout.owner.term and items.length() == 5 and fencedOut and
      fanout.barredFrom == 5 and rolledBackOwnerStoresNothing)
    .expect(fanout.cpBefore == 4 and fanout.acked == 4 and fanout.ack == { src: 4, cp: 4 } and
      proc(2).cur == 5 and proc(2).step == "copy" and proc(2).applied == Set(3) and
      fanout.rebuildAt == 0 and fanout.rebuildTo == 0 and fanout.rebuildKept == NO_RESTORE and
      fanout.progress == 0 and fanout.copied == Set(1, 2, 3, 4) and ackAtCheckpoint and ackedCovered)
    .then(restartOwner)
    .expect(fanout.owner == { term: 3, phase: "active", rev: 5 } and proc(3).orev == fanout.owner.rev and
      not(fanout.cp.rev > fanout.owner.rev) and proc(3).cur == 2 and
      copyFence.term == 3 and mboxFence.term == 3 and formerOwnerRefused and rolledBackOwnerStoresNothing)
    .expect(fanout.cpBefore == 4 and fanout.cp == { seq: 1, applied: Set(), term: 1, rev: 2 } and
      proc(3).applied == Set() and fanout.acked == 4 and fanout.ack == { src: 4, cp: 4 } and
      ackAtCheckpoint and ackedCovered)
    .then(rebuildStep(3)).then(rebuildStep(3)).then(rebuildStep(3)).then(rebuildStep(3)).then(commitStep(3))
    .then(startN).then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .expect(client("N").after == 6 and actPoint("N") == 7 and client("N").rseq == 4)
    .then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .expect(settled and promiseFor("s1") and fate.get(("s1", 4)) == "delivered" and sourceOrder and
      not(items.indices().exists(b => isRepeat(b) and items[b].kind != "register")) and formerOwnerRefused and
      rolledBackOwnerStoresNothing and copiesOnce)
    .expect(fanout.cpBefore == 4 and fanout.cp == { seq: 4, applied: Set(3), term: 3, rev: 6 } and
      fanout.acked == 4 and fanout.ack == { src: 4, cp: 4 } and ackAtCheckpoint and ackedCovered)

  run expiredCopyStoredAgainTest = initProfile("restartFanoutRestore")
    .then(registerN).then(tick).then(copyStep(1)).then(restartOwner).then(copyStep(2)).then(startN)
    .then(commitStep(2)).then(readNext("N")).then(restoreFanout(0)).then(restartOwner).then(readNext("N"))
    .then(expire(1)).then(publish(msg("D"))).then(rebuildStep(3))
    .expect(fanout.owner.term == 3 and proc(3).cur == 1 and itemAt(1).expired and items.length() == 4 and
      itemAt(4).ctx == "O" and itemAt(4).kind == "copy" and itemAt(4).src == 1 and not(itemAt(4).expired) and
      isRepeat(3) and copiesOnce)
    .then(rebuildStep(3)).then(rebuildStep(3)).then(rebuildStep(3)).then(commitStep(3))
    .expect(items.length() == 8)
    .then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .expect(not(client("N").reading) and client("N").after == 5 and actPoint("N") == 6)
    .then(copyStep(3)).then(commitStep(3)).then(handleLive("N"))
    .expect(settled and promiseFor("s1") and fate.get(("s1", 4)) == "delivered" and copiesOnce and deliveredOrGap and
      sourceOrder)

  run forcedRestartTest = initProfile("restartRestore")
    .then(registerN).then(startN).then(copyStep(1)).then(restartOwner).then(copyStep(2)).then(restore(2, 3))
    .expect(proc(2).role == "stopped" and items.length() == 2 and
      mboxFence == { term: 1, at: 0 } and proc(2).fence == 3 and formerOwnerRefused)
    .then(restartOwner)
    .expect(proc(3).cur == 3 and fanout.rebuildAt == 2 and fanout.rebuildTo == 4 and
      itemAt(3).ctx == "O" and itemAt(3).kind == "stream_replaced")
    .then(rebuildStep(3)).then(rebuildStep(3)).then(rebuildStep(3)).then(commitStep(3))
    .then(publish(msg("D"))).then(copyStep(3)).then(commitStep(3))
    .expect(itemAt(4).ctx == "N" and itemAt(4).kind == "register" and
      itemAt(5).ctx == "N" and itemAt(5).kind == "stream_replaced" and
      itemAt(6).ctx == "O" and itemAt(6).kind == "register" and itemAt(6).src == 0 and
      itemAt(7).ctx == "N" and itemAt(7).kind == "register" and itemAt(7).src == 3 and
      itemAt(8).ctx == "O" and itemAt(8).kind == "rebuild_complete" and
      itemAt(9).ctx == "N" and itemAt(9).kind == "rebuild_complete" and
      itemAt(11).ctx == "N" and itemAt(11).kind == "copy" and itemAt(11).src == 4)
    .then(readNext("N"))
    .expect(client("N").sid == mailbox.sid and client("N").restoredThrough == 2 and
      client("N").rseq == 0 and client("N").mseq == 0 and client("N").srcSeq == 0 and
      client("N").accAt == -1 and client("N").streamGaps == 1 and actPoint("N") == 4)
    .then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .expect(client("N").rseq == 4 and activated("N"))
    .then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .expect(client("N").after == 6 and actPoint("N") == 7 and client("N").rseq == 3)
    .then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .expect(settled and promiseFor("s1") and fate.get(("s1", 4)) == "delivered" and sourceOrder and formerOwnerRefused and
      copiesOnce)

  run keptFenceTest = initProfile("restartRestore")
    .then(publish(msg("D"))).then(copyStep(1)).then(restartOwner).then(restore(3, 3))
    .expect(proc(2).role == "active" and mboxFence == { term: 2, at: 3 } and holdsMboxFence(2) and
      copyFence == { term: 2, at: 3 } and formerOwnerRefused and copiesOnce)

  run quietFollowTest = initProfile("takeover")
    .then(publish(follow("O", "B"))).then(copyStep(1)).then(commitStep(1))
    .then(takeover).then(installCopyFence(2)).then(installMailboxFence(2)).then(activate(2))
    .then(publish(msg("B"))).then(copyStep(2)).then(commitStep(2)).then(handleLive("O"))
    .then(copyStep(1)).then(commitStep(1))
    .expect(settled and promiseFor("s1") and proc(1).role == "stopped" and quietFollowApplies and formerOwnerRefused)

  run withheldTest = initProfile("authority")
    .then(publish(msg("G"))).then(writerCopy(1, false)).then(writerPass(1))
    .then(copyStep(1)).then(commitStep(1)).then(copyStep(1)).then(commitStep(1))
    .then(handleLive("R"))
    .expect(settled and promiseFor("s2") and fate.get(("s2", 1)) == "repository_withheld")

  run earlierPassWithheldTest = initProfile("authority")
    .then(publish(msg("G"))).then(writerCopy(1, false)).then(writerPass(1)).then(publish(msg("G")))
    .expect(src(2).covered == 0 and src(3).at == 0 and not(held(3)))
    .then(copyStep(1)).then(commitStep(1)).then(handleLive("R"))
    .then(copyStep(1)).then(commitStep(1)).then(copyStep(1)).then(commitStep(1)).then(handleLive("R"))
    .expect(settled and promiseFor("s2") and fate.get(("s2", 3)) == "repository_withheld")

  run latePassTest = initProfile("authority")
    .then(writerCopy(1, true)).then(writerPass(1)).then(publish(msg("G"))).then(copyStep(1)).then(commitStep(1))
    .expect(held(2) and passRequired)
    .then(tick).then(writerCopy(1, true)).then(writerPass(1)).then(publish(msg("G")))
    .expect(src(3).at == 1 and src(3).covered == 0 and not(held(2)) and held(4))
    .then(copyStep(1)).then(commitStep(1)).then(copyStep(1)).then(commitStep(1))
    .expect(proc(1).cur == 4 and not(copyEnabled(1)) and passRequired and latePassDecidesNothing)

  run leadRepairTest = initProfile("takeover")
    .then(writerCopy(1, true)).then(takeover).then(installCopyFence(2)).then(writerPass(1))
    .expect(proc(1).role == "stopped" and stream.length() == 0 and fanout.control.length() == 1)
    .then(installMailboxFence(2)).then(activate(2))
    .expect(stream.length() == 1 and src(1).kind == "pass" and src(1).term == 2 and src(1).ok and src(1).copy == 1 and
      controlLeadsByOnePass and passChainsDecode and copyMatchesPass)
    .then(catchupWitness)
    .expect(fanout.witness == { copy: 1, through: 1 } and witnessOnNewestPass)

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

  run restoredPassDecidesNothingTest = initProfile("notificationsRestoreAuthority")
    .then(publish(msg("G"))).then(writerCopy(1, true)).then(writerPass(1)).then(restoreNotifications(2, false))
    .expect(not(src(2).lost) and src(2).nid == 1 and held(1))
    .then(writerCopy(1, true)).then(writerPass(1))
    .expect(fanout.rebuildAt == 1 and fanout.rebuildTo == 3 and not(held(1)))
    .then(rebuildStep(1)).then(rebuildStep(1)).then(rebuildStep(1)).then(commitStep(1))
    .expect(itemAt(1).kind == "stream_replaced" and itemAt(2).kind == "copy" and itemAt(2).src == 1 and itemAt(2).nid == 2 and
      itemAt(3).kind == "register" and itemAt(3).src == 0 and itemAt(4).kind == "rebuild_complete" and
      noPassOfEarlierIdentityDecides and decidedOnlyByStoredPass)

  run absenceTest = initProfile("absence")
    .then(publish(msg("A"))).then(copyStep(1)).then(commitStep(1))
    .then(goOff("O")).then(tick).then(expire(1)).then(absenceRetire(1, "O", 0))
    .then(publish(msg("A"))).then(copyStep(1)).then(commitStep(1)).then(copyStep(1)).then(commitStep(1))
    .then(connect("O")).then(readNext("O")).then(copyStep(1)).then(commitStep(1))
    .then(handleLive("O")).then(readNext("O")).then(readNext("O"))
    .expect(settled and promiseFor("s1") and fate.get(("s1", 1)) == "retention" and fate.get(("s1", 3)) == "context_retired")

  run scopeWatermarkTest = initProfile("move")
    .then(publish(msg("A"))).then(copyStep(1)).then(commitStep(1)).then(tick).then(expire(1))
    .then(registerN).then(copyStep(1)).then(commitStep(1)).then(startN)
    .then(readNext("N")).then(readNext("N"))
    .expect(settled and promiseFor("s1") and fate.get(("s1", 1)) == "retention")

  run restoredWatermarkTest = initProfile("restore")
    .then(publish(msg("D"))).then(copyStep(1)).then(commitStep(1)).then(tick).then(expire(3))
    .then(restore(3, 2))
    .expect(fanout.rebuildAt == 2 and fanout.rebuildTo == 4)
    .then(rebuildStep(1)).then(rebuildStep(1)).then(rebuildStep(1))
    .then(readNext("O")).then(readNext("O")).then(readNext("O")).then(readNext("O")).then(readNext("O"))
    .then(readNext("O")).then(readNext("O"))
    .expect(settled and promiseFor("s1") and fate.get(("s1", 3)) == "retention" and copiesOnce)

  run heldUntilResolvedTest = initProfile("heldRestore")
    .then(registerN).then(copyStep(1)).then(commitStep(1)).then(restore(3, 3)).then(unavailableN)
    .then(rebuildStep(1)).then(rebuildStep(1)).then(rebuildStep(1))
    .expect(itemAt(3).ctx == "N" and itemAt(3).kind == "register" and mailbox.restoredThrough == 3 and
      fanout.rebuildTo == 0 and fanout.owed == Set("N") and items.length() == 8 and
      itemAt(6).ctx == "N" and itemAt(6).kind == "register" and itemAt(6).src == 3 and itemAt(6).tag == "own" and
      itemAt(7).ctx == "O" and itemAt(7).kind == "register" and itemAt(7).src == 0 and
      itemAt(8).ctx == "O" and itemAt(8).kind == "rebuild_complete" and not(releaseEnabled(1)) and markerBeforeRebuildComplete)
    .then(resolveN).then(release(1))
    .expect(itemAt(9).ctx == "N" and itemAt(9).kind == "register" and itemAt(9).src == 3 and itemAt(9).tag == "end" and
      itemAt(10).ctx == "N" and itemAt(10).kind == "rebuild_complete" and fanout.owed == Set() and
      markerBeforeRebuildComplete and copiesOnce)
    .then(startN).then(readNext("N"))
    .expect(client("N").restoredThrough == 3 and actPoint("N") == 6)
    .then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .expect(client("N").rseq == 1 and client("N").after == 8 and actPoint("N") == 9 and not(activated("N")))
    .then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .expect(settled and promiseFor("s1") and activated("N") and markerBeforeRebuildComplete and copiesOnce)

  run replacedWhileHeldTest = initProfile("heldRestore")
    .then(registerN).then(copyStep(1)).then(commitStep(1)).then(unavailableN).then(restore(3, 3))
    .then(rebuildStep(1)).then(rebuildStep(1)).then(rebuildStep(1))
    .expect(fanout.owed == Set("N") and items.length() == 8 and
      itemAt(6).ctx == "N" and itemAt(6).kind == "register" and itemAt(6).src == 3 and itemAt(6).tag == "own")
    .then(reregisterN)
    .expect(src(4).kind == "register" and src(4).rev == 4 and client("N").reg == 4 and releaseEnabled(1))
    .then(release(1))
    .expect(items.length() == 9 and itemAt(9).ctx == "N" and itemAt(9).kind == "rebuild_complete" and
      fanout.owed == Set() and markerBeforeRebuildComplete)
    .then(copyStep(1)).then(commitStep(1))
    .expect(itemAt(10).ctx == "N" and itemAt(10).kind == "register" and itemAt(10).src == 4 and
      markerBeforeRebuildComplete and copiesOnce)
    .then(startN).then(readNext("N"))
    .expect(actPoint("N") == 10)
    .then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .then(readNext("N"))
    .expect(settled and promiseFor("s1") and activated("N") and markerBeforeRebuildComplete)

  run siblingCopyBeforeRegistrationTest = initProfile("heldRestore")
    .then(registerN).then(copyStep(1)).then(commitStep(1)).then(unavailableN).then(restore(3, 3))
    .then(rebuildStep(1)).then(rebuildStep(1)).then(rebuildStep(1))
    .then(publish(msg("C"))).then(reregisterN).then(release(1))
    .expect(items.length() == 9 and itemAt(9).ctx == "N" and itemAt(9).kind == "rebuild_complete" and
      markerBeforeRebuildComplete)
    .then(copyStep(1)).then(commitStep(1)).then(copyStep(1)).then(commitStep(1))
    .expect(itemAt(10).ctx == "O" and itemAt(10).kind == "copy" and itemAt(10).src == 4 and
      itemAt(11).ctx == "N" and itemAt(11).kind == "register" and itemAt(11).src == 5 and markerBeforeRebuildComplete)
    .then(startN).then(readNext("N"))
    .expect(actPoint("N") == 11)
    .then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .then(readNext("N"))
    .expect(settled and promiseFor("s1") and fate.get(("s1", 4)) == "delivered" and activated("N"))

  run registrationAboveBoundaryTest = initProfile("heldRestore")
    .then(registerN).then(copyStep(1)).then(commitStep(1)).then(restore(3, 3))
    .then(rebuildStep(1)).then(rebuildStep(1)).then(reregisterN).then(rebuildStep(1))
    .expect(fanout.owed == Set() and
      itemAt(6).ctx == "N" and itemAt(6).kind == "register" and itemAt(6).src == 3 and itemAt(6).tag == "own" and
      itemAt(7).ctx == "O" and itemAt(7).kind == "register" and itemAt(7).src == 0 and
      itemAt(8).ctx == "N" and itemAt(8).kind == "register" and itemAt(8).src == 3 and itemAt(8).tag == "end" and
      itemAt(9).ctx == "O" and itemAt(9).kind == "rebuild_complete" and
      itemAt(10).ctx == "N" and itemAt(10).kind == "rebuild_complete" and markerBeforeRebuildComplete and copiesOnce)
    .then(copyStep(1)).then(commitStep(1))
    .expect(itemAt(11).ctx == "N" and itemAt(11).kind == "register" and itemAt(11).src == 4 and markerBeforeRebuildComplete)
    .then(startN).then(readNext("N"))
    .expect(actPoint("N") == 11)
    .then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .then(readNext("N"))
    .expect(settled and promiseFor("s1") and activated("N") and copiesOnce)

  run laterRestoreReplacesOwedTest = initProfile("heldRestore")
    .then(registerN).then(copyStep(1)).then(commitStep(1)).then(unavailableN).then(restore(3, 3))
    .then(rebuildStep(1)).then(rebuildStep(1)).then(rebuildStep(1))
    .expect(fanout.owed == Set("N") and items.length() == 8 and
      itemAt(6).ctx == "N" and itemAt(6).kind == "register" and itemAt(6).src == 3 and itemAt(6).tag == "own" and
      itemAt(7).ctx == "O" and itemAt(7).kind == "register" and itemAt(7).src == 0 and
      itemAt(8).ctx == "O" and itemAt(8).kind == "rebuild_complete")
    .then(restore(8, 3))
    .expect(mailbox.restoredThrough == 8 and fanout.rebuildTo == 4)
    .then(resolveN)
    .expect(not(releaseEnabled(1)))
    .then(rebuildStep(1)).then(rebuildStep(1)).then(rebuildStep(1))
    .expect(fanout.owed == Set() and
      itemAt(11).ctx == "N" and itemAt(11).kind == "register" and itemAt(11).src == 3 and itemAt(11).tag == "own" and
      itemAt(12).ctx == "O" and itemAt(12).kind == "register" and itemAt(12).src == 0 and
      itemAt(13).ctx == "N" and itemAt(13).kind == "register" and itemAt(13).src == 3 and itemAt(13).tag == "end" and
      itemAt(14).ctx == "O" and itemAt(14).kind == "rebuild_complete" and
      itemAt(15).ctx == "N" and itemAt(15).kind == "rebuild_complete" and
      items.indices().filter(a => items[a].ctx == "N" and items[a].kind == "rebuild_complete").size() == 1 and
      markerBeforeRebuildComplete and copiesOnce)
    .then(startN).then(readNext("N"))
    .expect(client("N").restoredThrough == 8 and actPoint("N") == 11)
    .then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .expect(client("N").rseq == 0 and client("N").after == 12 and actPoint("N") == 13 and not(activated("N")))
    .then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .expect(settled and promiseFor("s1") and activated("N") and markerBeforeRebuildComplete)

  run ownPlaceMarkerAfterRestoreTest = initProfile("restartRestore")
    .then(registerN).then(publish(msg("D"))).then(copyStep(1)).then(restartOwner).then(copyStep(2)).then(restore(3, 3))
    .expect(itemAt(3).ctx == "N" and itemAt(3).kind == "register" and itemAt(3).src == 3 and mailbox.restoredThrough == 3 and
      proc(2).role == "stopped" and fanout.rebuildRec == 1)
    .then(restartOwner)
    .then(rebuildStep(3)).then(rebuildStep(3)).then(rebuildStep(3)).then(rebuildStep(3)).then(commitStep(3))
    .expect(fanout.rebuildTo == 0 and fanout.rebuildRec == 0 and
      items.indices().exists(a => a + 1 > mailbox.restoredThrough and a + 1 <= fanout.rebuiltTo and items[a].ctx == "N" and
        items[a].kind == "register" and items[a].src == 3 and items[a].tag == "own" and items[a].rec == 1) and
      items.indices().exists(a => a + 1 > fanout.rebuiltTo and items[a].ctx == "N" and items[a].kind == "register" and
        items[a].src == 3 and items[a].tag == "end") and
      markerBeforeRebuildComplete and copiesOnce)

  run bothPlacesLandTest = initProfile("restore")
    .then(registerN).then(copyStep(1)).then(commitStep(1))
    .expect(fanout.cp == { seq: 3, applied: Set(3), term: 1, rev: 2 } and fanout.cpBefore == 0 and
      proc(1).cur == 4 and proc(1).step == "copy" and proc(1).applied == Set(3) and
      fanout.acked == 3 and fanout.ack == { src: 3, cp: 3 })
    .then(restore(3, 3))
    .expect(itemAt(3).ctx == "N" and itemAt(3).kind == "register" and itemAt(3).src == 3 and mailbox.restoredThrough == 3)
    .expect(fanout.cpBefore == 3 and fanout.cp == { seq: 3, applied: Set(3), term: 1, rev: 2 } and
      proc(1).role == "active" and proc(1).cur == 4 and proc(1).step == "copy" and proc(1).applied == Set(3) and
      fanout.owner == START_OWNER and fanout.owner.rev == proc(1).orev and
      mailbox.sid == 2 and items.length() == 5 and
      fanout.rebuildAt == 2 and fanout.rebuildTo == 4 and fanout.rebuildKept == 3 and fanout.progress == 1 and
      fanout.acked == 3 and fanout.ack == { src: 3, cp: 3 } and fanout.copied == Set(1, 2, 3) and
      ackAtCheckpoint and ackedCovered)
    .then(rebuildStep(1)).then(rebuildStep(1)).then(rebuildStep(1))
    .expect(fanout.rebuildTo == 0 and
      items.indices().exists(a => a + 1 > mailbox.restoredThrough and a + 1 <= fanout.rebuiltTo and items[a].ctx == "N" and
        items[a].kind == "register" and items[a].src == 3 and items[a].tag == "own" and items[a].rec == 1) and
      items.indices().exists(a => a + 1 > fanout.rebuiltTo and items[a].ctx == "N" and items[a].kind == "register" and
        items[a].src == 3 and items[a].tag == "end" and items[a].rec == 1) and
      markerBeforeRebuildComplete and copiesOnce)
    .expect(fanout.cpBefore == 3 and fanout.cp == { seq: 3, applied: Set(3), term: 1, rev: 2 } and
      fanout.acked == 3 and fanout.ack == { src: 3, cp: 3 } and ackAtCheckpoint and ackedCovered)
    .then(startN).then(readNext("N"))
    .expect(client("N").restoredThrough == 3 and actPoint("N") == 6)
    .then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .expect(client("N").rseq == 6 and activated("N"))
    .then(readNext("N"))
    .expect(client("N").rseq == 0 and client("N").after == 7 and actPoint("N") == 8 and not(activated("N")))
    .then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .expect(settled and promiseFor("s1") and activated("N") and markerBeforeRebuildComplete and copiesOnce)

  run threeRestoresTest = initProfile("repeatRestore")
    .then(registerN).then(copyStep(1)).then(commitStep(1))
    .then(restoreNotifications(3, false)).then(rebuildStep(1)).then(rebuildStep(1))
    .expect(fanout.rebuildTo == 0 and items.indices().exists(a => items[a].ctx == "N" and items[a].kind == "register" and
      items[a].src == 3 and items[a].tag == "end" and items[a].rec == 1))
    .then(restoreNotifications(2, false)).then(rebuildStep(1)).then(rebuildStep(1)).then(rebuildStep(1)).then(commitStep(1))
    .then(publish(msg("C"))).then(copyStep(1)).then(commitStep(1))
    .expect(items[items.length() - 1].ctx == "O" and items[items.length() - 1].kind == "copy" and items[items.length() - 1].src == 5)
    .expect(fanout.cp == { seq: 5, applied: Set(3, 4), term: 1, rev: 2 } and
      proc(1).cur == 6 and proc(1).step == "copy" and proc(1).applied == Set(3, 4) and
      fanout.acked == 5 and fanout.ack == { src: 5, cp: 5 } and
      env.backup == Set(1, 2, 3) and allowed("restore") and allowed("back"))
    .then(restoreNotificationsBack)
    .expect(fanout.cpBefore == 5 and fanout.cp == { seq: 5, applied: Set(3, 4), term: 1, rev: 2 } and
      proc(1).role == "active" and proc(1).cur == 6 and proc(1).step == "copy" and proc(1).applied == Set(3, 4) and
      fanout.owner == START_OWNER and fanout.owner.rev == proc(1).orev and
      mailbox.sid == 1 and not(src(3).lost) and src(4).lost and src(5).lost and
      fanout.rebuildAt == 5 and fanout.rebuildTo == 6 and fanout.rebuildKept == 5 and fanout.progress == 4 and
      fanout.acked == 5 and fanout.ack == { src: 5, cp: 5 } and
      not(allowed("restore")) and not(allowed("back")) and ackAtCheckpoint and ackedCovered)
    .then(rebuildStep(1)).then(rebuildStep(1))
    .expect(fanout.rebuildTo == 0 and markerBeforeRebuildComplete and
      items.indices().exists(a => a + 1 > fanout.rebuiltTo and items[a].ctx == "N" and items[a].kind == "register" and
        items[a].src == 3 and items[a].tag == "end" and items[a].rec == 3))
    .expect(fanout.cpBefore == 5 and fanout.cp == { seq: 5, applied: Set(3, 4), term: 1, rev: 2 } and
      fanout.acked == 5 and fanout.ack == { src: 5, cp: 5 } and ackAtCheckpoint and ackedCovered)

  run fanoutAfterNotificationsTest = initProfile("repeatRestore")
    .then(registerN).then(copyStep(1)).then(commitStep(1))
    .then(restoreNotifications(3, false)).then(rebuildStep(1)).then(rebuildStep(1))
    .expect(fanout.rebuildTo == 0 and items.indices().exists(a => items[a].ctx == "N" and items[a].kind == "register" and
      items[a].src == 3 and items[a].tag == "end" and items[a].rec == 1))
    .then(restoreFanout(0)).then(rebuildStep(1)).then(rebuildStep(1)).then(rebuildStep(1)).then(rebuildStep(1))
    .expect(fanout.rebuildTo == 0 and markerBeforeRebuildComplete and
      items.indices().exists(a => a + 1 > fanout.rebuiltTo and items[a].ctx == "N" and items[a].kind == "register" and
        items[a].src == 3 and items[a].tag == "end" and items[a].rec == 2))

  run splitWithoutRegistrationTest = initProfile("splitHalves")
    .then(restore(2, 2))
    .expect(registrationOf("N") == 0 and not(env.cut.spent.contains("register")) and
      spentMatches({ ...WHOLE, spent: Map("register" -> false) }, env.cut.spent) and
      not(spentMatches({ ...WHOLE, spent: Map("register" -> true) }, env.cut.spent)) and splitHalvesHolds)

  run rebuildCommitAcknowledgesKeptCheckpointTest = initProfile("restoreStreamsDirectRegisteredK1RecordsKeptAfterPublishAfterTick")
    .then(publish(msg("D"))).then(tick).then(copyStep(1)).then(registerN).then(restore(1, 4))
    .expect(fanout.acked == 2 and fanout.ack == { src: 2, cp: 2 } and
      fanout.rebuildKept == 3 and fanout.cp.seq == 3 and fanout.cp.applied == Set() and
      fanout.copied == Set(1, 2, 3) and fanout.rebuildAt == 1 and fanout.rebuildTo == 5 and fanout.progress == 0)
    .then(rebuildStep(1)).then(rebuildStep(1)).then(rebuildStep(1))
    .expect(fanout.acked == 2 and fanout.ack == { src: 2, cp: 2 } and
      fanout.rebuildAt == 4 and fanout.rebuildTo == 5 and fanout.progress == 0 and
      fanout.copied == Set(1, 2, 3) and fanout.owner.rev == proc(1).orev and rebuildCommitEnabled(1))
    .then(rebuildCommit(1))
    .expect(fanout.acked == 3 and fanout.ack == { src: 3, cp: 3 } and fanout.ack.cp == fanout.cp.seq and
      fanout.cp.seq == 3 and fanout.cp.applied == Set() and fanout.progress == 3 and fanout.rebuildTo == 5 and
      fanout.owner.rev == proc(1).orev and ackAtCheckpoint and ackedCovered and rebuildProgressStored)

  run rebuildCommitKeepsCheckpointAppliedTest = initProfile("restore")
    .then(publish(msg("D"))).then(copyStep(1)).then(commitStep(1)).then(registerN).then(restore(1, 4))
    .then(rebuildStep(1))
    .expect(fanout.rebuildAt == 2 and fanout.rebuildKept == 3 and fanout.progress == 0 and
      fanout.acked == 3 and fanout.ack == { src: 3, cp: 3 } and
      fanout.cp.seq == 3 and fanout.cp.applied == Set() and rebuildCommitEnabled(1))
    .then(rebuildCommit(1))
    .expect(fanout.progress == 1 and fanout.progress < fanout.rebuildKept and
      fanout.cp.seq == 3 and fanout.cp.applied == Set() and
      fanout.acked == 3 and fanout.ack == { src: 3, cp: 3 } and
      fanout.owner.rev == proc(1).orev and ackAtCheckpoint and ackedCovered and rebuildProgressStored)
    .then(rebuildStep(1)).then(rebuildStep(1)).then(rebuildStep(1))
    .expect(fanout.rebuildAt == 5 and fanout.rebuildTo == 5 and fanout.rebuildKept == 3 and
      src(4).kind == "register" and proc(1).applied == Set(4) and fanout.cp.applied == Set() and
      fanout.acked == 3 and fanout.ack == { src: 3, cp: 3 } and rebuildCommitEnabled(1))
    .then(rebuildCommit(1))
    .expect(fanout.progress == 4 and fanout.progress > fanout.rebuildKept and
      fanout.cp.seq == 3 and fanout.cp.applied == Set() and proc(1).applied == Set(4) and
      fanout.acked == 3 and fanout.acked == fanout.rebuildKept and fanout.ack == { src: 3, cp: 3 } and
      fanout.rebuildTo == 5 and fanout.owner.rev == proc(1).orev and
      ackAtCheckpoint and ackedCovered and rebuildProgressStored)

  run rebuildCommitForcedRestartKeepsAckTest = initProfile("restartRestore")
    .then(registerN).then(copyStep(1)).then(restartOwner).then(restore(0, 3))
    .expect(proc(2).role == "stopped" and fencedOut and fanout.acked == 2 and fanout.ack == { src: 2, cp: 2 })
    .then(restartOwner)
    .expect(fanout.owner.term == 3 and fanout.owner.rev == proc(3).orev and
      fanout.rebuildKept == NO_RESTORE and fanout.rebuildAt == 1 and fanout.rebuildTo == 4 and
      fanout.cp.seq == 2 and fanout.acked == 2 and fanout.ack == { src: 2, cp: 2 })
    .then(rebuildStep(3)).then(rebuildCommit(3))
    .expect(fanout.cp.seq == 1 and fanout.progress == 1 and fanout.rebuildKept == NO_RESTORE and
      fanout.acked == 2 and fanout.ack == { src: 2, cp: 2 } and
      ackAtCheckpoint and ackedCovered and rebuildProgressStored and not(rebuildCommitEnabled(3)))
    .then(rebuildStep(3)).then(rebuildCommit(3))
    .expect(fanout.cp.seq == 2 and fanout.progress == 2 and
      fanout.acked == 2 and fanout.ack == { src: 2, cp: 2 } and
      ackAtCheckpoint and ackedCovered and rebuildProgressStored and not(rebuildCommitEnabled(3)))
    .then(rebuildStep(3))
    .expect(fanout.rebuildAt == 4 and fanout.rebuildTo == 4 and proc(3).applied == Set(3) and rebuildCommitEnabled(3))
    .then(rebuildCommit(3))
    .expect(fanout.cp.seq == 3 and fanout.cp.applied == Set(3) and fanout.progress == 3 and
      fanout.rebuildKept == NO_RESTORE and fanout.rebuildTo == 4 and
      fanout.acked == 2 and fanout.ack == { src: 2, cp: 2 } and fanout.owner.rev == proc(3).orev and
      ackAtCheckpoint and ackedCovered and rebuildProgressStored)

  run rebuildCommitRepeatedKeptAckIsUnchangedTest = initProfile("restore")
    .then(restore(0, 2))
    .expect(fanout.rebuildKept == 2 and fanout.acked == 2 and fanout.ack == { src: 2, cp: 2 } and
      fanout.rebuildAt == 1 and fanout.rebuildTo == 3 and fanout.progress == 0)
    .then(rebuildStep(1)).then(rebuildCommit(1))
    .expect(fanout.progress == 1 and fanout.rebuildAt == 2 and fanout.rebuildKept == fanout.acked and
      fanout.acked == 2 and fanout.ack == { src: 2, cp: 2 } and fanout.cp.seq == 2 and
      ackAtCheckpoint and ackedCovered and rebuildProgressStored and not(rebuildCommitEnabled(1)))
    .then(rebuildStep(1))
    .expect(fanout.rebuildAt == 3 and fanout.rebuildTo == 3 and rebuildCommitEnabled(1))
    .then(rebuildCommit(1))
    .expect(fanout.progress == 2 and fanout.rebuildTo == 3 and fanout.rebuildKept == fanout.acked and
      fanout.acked == 2 and fanout.ack == { src: 2, cp: 2 } and fanout.cp.seq == 2 and
      fanout.owner.rev == proc(1).orev and ackAtCheckpoint and ackedCovered and rebuildProgressStored and
      not(rebuildCommitEnabled(1)))

  run rebuildCommitKeptBelowAckPreservesFactTest = initProfile("repeatRestore")
    .then(restoreFanout(0)).then(rebuildStep(1)).then(restoreNotifications(2, false))
    .expect(fanout.rebuildKept == 1 and fanout.cp.seq == 1 and fanout.cpBefore == 2 and
      fanout.acked == 2 and fanout.ack == { src: 2, cp: 2 } and ackedCovered)
    .then(rebuildStep(1))
    .expect(fanout.rebuildAt == 3 and fanout.rebuildTo == 3 and fanout.progress == 1 and rebuildCommitEnabled(1))
    .then(rebuildCommit(1))
    .expect(fanout.rebuildKept == 1 and fanout.cp.seq == 1 and fanout.cpBefore == 2 and
      fanout.progress == 2 and fanout.rebuildTo == 3 and
      fanout.acked == 2 and fanout.ack == { src: 2, cp: 2 } and fanout.owner.rev == proc(1).orev and
      ackAtCheckpoint and ackedCovered and rebuildProgressStored)

  run repeatedRestoreCheckpointHistoryTest = initProfile("repeatRestore")
    .expect(fanout.acked == 2 and fanout.ack == { src: 2, cp: 2 } and
      fanout.cp.seq == 2 and fanout.cpBefore == 0 and ackedCovered)
    .then(restoreFanout(0))
    .expect(fanout.cp.seq == 2 and fanout.cpBefore == 2 and fanout.rebuildKept == 2 and
      fanout.rebuildAt == 1 and fanout.rebuildTo == 3 and fanout.progress == 0 and
      proc(1).cur == 1 and proc(1).step == "copy" and ackedCovered)
    .then(rebuildStep(1))
    .expect(fanout.rebuildAt == 2 and proc(1).cur == 1 and proc(1).step == "commit" and
      fanout.acked == 2 and fanout.ack == { src: 2, cp: 2 } and ackedCovered)
    .then(restoreNotifications(2, false))
    .expect(fanout.cp.seq == 1 and fanout.cpBefore == 2 and fanout.rebuildKept == 1 and
      fanout.rebuildAt == 2 and fanout.rebuildTo == 3 and fanout.progress == 1 and
      fanout.acked == 2 and fanout.ack == { src: 2, cp: 2 } and ackedCovered)
    .then(restoreFanout(0))
    .expect(fanout.cp.seq == 1 and fanout.cpBefore == 2 and fanout.rebuildKept == 1 and
      fanout.rebuildAt == 1 and fanout.rebuildTo == 3 and fanout.progress == 0 and
      fanout.acked == 2 and fanout.ack == { src: 2, cp: 2 } and
      fanout.owner.rev == proc(1).orev and not(forcedRestartRebuildOpen) and ackAtCheckpoint and ackedCovered)

  run notificationsRestoreCheckpointHistoryTest = initProfile("repeatRestore")
    .expect(fanout.cp == { seq: 2, applied: Set(), term: 1, rev: 2 } and fanout.cpBefore == 0 and
      fanout.acked == 2 and fanout.ack == { src: 2, cp: 2 } and
      proc(1).cur == 3 and proc(1).step == "copy" and allowed("publish"))
    .then(publish(msg("C")))
    .expect(stream.length() == 3 and src(3).topic == "C" and not(src(3).lost) and copyEnabled(1))
    .then(copyStep(1))
    .expect(proc(1).cur == 3 and proc(1).step == "commit" and proc(1).applied == Set() and
      fanout.cp.seq == 2 and fanout.copied == Set(1, 2, 3) and
      items.length() == 3 and itemAt(3).ctx == "O" and itemAt(3).kind == "copy" and itemAt(3).src == 3)
    .then(restoreFanout(0))
    .expect(fanout.cp == { seq: 3, applied: Set(), term: 1, rev: 2 } and fanout.cpBefore == 2 and
      proc(1).cur == 1 and proc(1).step == "copy" and proc(1).applied == Set() and
      fanout.rebuildAt == 1 and fanout.rebuildTo == 4 and fanout.rebuildKept == 3 and fanout.progress == 0 and
      fanout.acked == 2 and fanout.ack == { src: 2, cp: 2 } and allowed("restore"))
    .then(restoreNotifications(3, false))
    .expect(fanout.cp == { seq: 0, applied: Set(), term: 1, rev: 2 } and fanout.cpBefore == 3 and
      proc(1).role == "active" and proc(1).cur == 1 and proc(1).step == "copy" and
      fanout.owner == START_OWNER and fanout.owner.rev == proc(1).orev and
      mailbox.sid == 1 and items.length() == 4 and
      itemAt(4).ctx == "O" and itemAt(4).kind == "stream_replaced" and
      fanout.rebuildAt == 3 and fanout.rebuildTo == 4 and fanout.rebuildKept == 0 and fanout.progress == 2 and
      fanout.acked == 2 and fanout.ack == { src: 2, cp: 2 } and rebuildEnabled(1))
    .then(rebuildStep(1))
    .expect(fanout.rebuildAt == 4 and fanout.rebuildTo == 4 and fanout.progress == 2 and
      fanout.cp.seq == 0 and proc(1).cur == 1 and proc(1).step == "copy" and items.length() == 4 and rebuildEnabled(1))
    .then(rebuildStep(1))
    .expect(fanout.cp == { seq: 3, applied: Set(), term: 1, rev: 2 } and fanout.cpBefore == 3 and
      fanout.acked == 3 and fanout.ack == { src: 3, cp: 3 } and
      fanout.rebuildAt == 0 and fanout.rebuildTo == 0 and fanout.rebuildKept == NO_RESTORE and fanout.progress == 0 and
      fanout.through == 3 and fanout.rebuiltTo == 4 and fanout.owed == Set() and
      proc(1).cur == 1 and proc(1).step == "copy" and items.length() == 6 and copyEnabled(1))
    .then(copyStep(1))
    .expect(proc(1).cur == 1 and proc(1).step == "commit" and items.length() == 6 and commitEnabled(1))
    .then(commitStep(1))
    .expect(fanout.cpBefore == 3 and fanout.cp == { seq: 1, applied: Set(), term: 1, rev: 2 } and
      fanout.acked == 3 and fanout.ack == { src: 1, cp: 1 } and fanout.copied == Set(1, 2, 3) and
      proc(1).cur == 2 and proc(1).step == "copy" and proc(1).applied == Set() and
      fanout.owner.rev == proc(1).orev and fanout.rebuildTo == 0 and not(forcedRestartRebuildOpen) and
      ackAtCheckpoint and ackedCovered)
}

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

module restartTrace {
  import promise.*
  action init = initProfile("restartRestore")
  action step = traceStep(settledWith("delivered") and mailbox.sid > 1)
}

module forcedRestartTrace {
  import promise.*
  var fencedOutSeen: bool
  action init = all { initProfile("restartRestore"), fencedOutSeen' = false }
  action step = all {
    traceStep(fencedOutSeen and settledWith("delivered") and mailbox.sid > 1 and mailbox.restoredThrough <= 2),
    fencedOutSeen' = (fencedOutSeen or fencedOut),
  }
}
