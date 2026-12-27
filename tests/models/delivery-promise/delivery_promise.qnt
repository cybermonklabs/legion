module promise {

  pure val CONTEXTS = Set("O", "N", "R")
  pure val COPY_ORDER = ["O", "N", "R"]
  pure val SESSIONS = Set("s1", "s2")
  pure def sessionOf(c: str): str = if (c == "R") "s2" else "s1"
  pure val WINDOW = 1
  pure val TERMS = Set(1, 2, 3)
  pure val PROFILES = Set(
    "window", "takeover", "move", "restore", "notificationsRestore", "restartRestore", "restartFanoutRestore",
    "authority", "absence"
  ).union(SPLITS.keys())
  pure val NEVER = 1000
  pure val NO_RESTORE = -1
  pure val NO_PAIR = -1


  type Src = { kind: str, ctx: str, topic: str, topics: Set[str], rev: int, named: int, ok: bool, term: int, at: int, lost: bool }
  type Item = { ctx: str, kind: str, src: int, cover: Set[int], term: int, at: int, expired: bool }
  type Fence = { term: int, at: int }
  type Mailboxes = { sid: int, restoredThrough: int, fences: List[Fence], items: List[Item] }
  type Proc = { role: str, cur: int, step: str, applied: Set[int], orev: int, fence: int }
  type OwnerKey = { term: int, phase: str, rev: int }
  type Activation = { term: int, at: int, rev: int }
  type Checkpoint = { seq: int, applied: Set[int], term: int, rev: int }
  type Fanout = {
    owner: OwnerKey, ownerLog: List[OwnerKey], cp: Checkpoint, cpRevs: int -> int, lastOwnerRev: int,
    copyFences: List[Fence], procs: int -> Proc, acked: int,
    copied: Set[int], cpBefore: int, rebuildAt: int, rebuildTo: int, rebuiltTo: int, contextRecordsThrough: int,
    activation: Activation, barredFrom: int,
  }
  type Client = {
    st: str, sid: int, restoredThrough: int, floor: int, mseq: int, rseq: int, reg: int, regAt: int, srcSeq: int,
    reading: bool, whole: bool, gapFlag: bool, accAt: int, offAt: int, live: List[int], streamGaps: int,
  }
  type Env = { profile: str, now: int, budget: str -> int }

  var env: Env
  var stream: List[Src]
  var mailbox: Mailboxes
  var fanout: Fanout
  var clients: str -> Client
  var fate: (str, int) -> str


  pure val NO_SRC: Src = { kind: "", ctx: "", topic: "", topics: Set(), rev: 0, named: 0, ok: false, term: 0, at: 0, lost: false }
  pure def msg(topic: str): Src = { ...NO_SRC, kind: "msg", topic: topic }
  pure def follow(c: str, topic: str): Src = { ...NO_SRC, kind: "follow", ctx: c, topic: topic }
  pure def newItem(c: str, kind: str, i: int, cover: Set[int], term: int, at: int): Item =
    { ctx: c, kind: kind, src: i, cover: cover, term: term, at: if (kind == "copy") at else 0, expired: false }
  pure def max2(a: int, b: int): int = if (a > b) a else b
  pure val NO_FENCE: Fence = { term: 0, at: -1 }
  pure def newestFence(fs: List[Fence]): Fence = fs.foldl(NO_FENCE, (f, g) => g)
  pure def rising(fs: List[Fence]): bool = fs.indices().forall(a => a == 0 or fs[a - 1].term < fs[a].term)
  pure def min2(a: int, b: int): int = if (a < b) a else b
  pure def markGap(f: (str, int) -> str, s: str, srcs: Set[int], kind: str): (str, int) -> str =
    srcs.fold(f, (g, i) => if (g.keys().contains((s, i))) g else g.put((s, i), kind))

  pure val IDLE: Client = {
    st: "idle", sid: 1, restoredThrough: NO_RESTORE, floor: NO_RESTORE, mseq: 0, rseq: 0, reg: 0, regAt: 0, srcSeq: 0,
    reading: false, whole: false, gapFlag: false, accAt: 0, offAt: 0, live: [], streamGaps: 0,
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
    procs: START_PROCS, acked: 0, copied: Set(), cpBefore: 0, rebuildAt: 0, rebuildTo: 0, rebuiltTo: 0, contextRecordsThrough: NO_RESTORE,
    activation: { term: 1, at: 0, rev: 1 }, barredFrom: NEVER,
  }


  pure def restoreProfile(p: str): bool =
    p == "restore" or p == "notificationsRestore" or p == "restartRestore" or p == "restartFanoutRestore"

  pure def initialTopics(p: str, c: str): Set[str] =
    if (p == "window") (if (c == "N") Set() else Set("A"))
    else if (p == "authority") (if (c == "R") Set("G") else Set())
    else if (c == "O") Set("A")
    else Set()

  pure val SPLITS: str -> Split = Map(
    "restoreStreamsDirectUnregistered" -> { ...WHOLE, base: "restore", publish: "D", form: "streams", unspent: Set("register") },
    "restoreStreamsDirectRegisteredK0" -> { ...WHOLE, base: "restore", publish: "D", form: "streams", spent: Set("register"), keepMax: 0 },
    "restoreStreamsDirectRegisteredK1" -> { ...WHOLE, base: "restore", publish: "D", form: "streams", spent: Set("register"), keepMin: 1, keepMax: 1 },
    "restoreStreamsDirectRegisteredK2" -> { ...WHOLE, base: "restore", publish: "D", form: "streams", spent: Set("register"), keepMin: 2, keepMax: 2 },
    "restoreStreamsDirectRegisteredK3Up" -> { ...WHOLE, base: "restore", publish: "D", form: "streams", spent: Set("register"), keepMin: 3 },
    "restoreStreamsTopicUnregistered" -> { ...WHOLE, base: "restore", publish: "B", form: "streams", unspent: Set("register") },
    "restoreStreamsTopicRegistered" -> { ...WHOLE, base: "restore", publish: "B", form: "streams", spent: Set("register") },
    "restoreFanout" -> { ...WHOLE, base: "restore", form: "fanout" },
    "notificationsRestoreDirectUnregistered" -> { ...WHOLE, base: "notificationsRestore", publish: "D", unspent: Set("register") },
    "notificationsRestoreDirectRegisteredTickUnspent" -> { ...WHOLE, base: "notificationsRestore", publish: "D", spent: Set("register"), unspent: Set("tick") },
    "notificationsRestoreDirectRegisteredTickSpent" -> { ...WHOLE, base: "notificationsRestore", publish: "D", spent: Set("register", "tick") },
    "notificationsRestoreTopicUnregistered" -> { ...WHOLE, base: "notificationsRestore", publish: "B", unspent: Set("register") },
    "notificationsRestoreTopicRegisteredTickUnspent" -> { ...WHOLE, base: "notificationsRestore", publish: "B", spent: Set("register"), unspent: Set("tick") },
    "notificationsRestoreTopicRegisteredTickSpent" -> { ...WHOLE, base: "notificationsRestore", publish: "B", spent: Set("register", "tick") },
    "restartRestoreDirectKeptUnregistered" -> { ...WHOLE, base: "restartRestore", publish: "D", fence: "kept", unspent: Set("register") },
    "restartRestoreDirectKeptRegistered" -> { ...WHOLE, base: "restartRestore", publish: "D", fence: "kept", spent: Set("register") },
    "restartRestoreDirectOlderUnregistered" -> { ...WHOLE, base: "restartRestore", publish: "D", fence: "older", unspent: Set("register") },
    "restartRestoreDirectOlderRegisteredCopyLost" -> { ...WHOLE, base: "restartRestore", publish: "D", fence: "older", copyFence: "lost", spent: Set("register") },
    "restartRestoreDirectOlderRegisteredCopyKeptK0" -> { ...WHOLE, base: "restartRestore", publish: "D", fence: "older", copyFence: "kept", keepMax: 0, spent: Set("register") },
    "restartRestoreDirectOlderRegisteredCopyKeptK1" -> { ...WHOLE, base: "restartRestore", publish: "D", fence: "older", copyFence: "kept", keepMin: 1, keepMax: 1, spent: Set("register") },
    "restartRestoreDirectOlderRegisteredCopyKeptK2" -> { ...WHOLE, base: "restartRestore", publish: "D", fence: "older", copyFence: "kept", keepMin: 2, keepMax: 2, spent: Set("register") },
    "restartRestoreDirectOlderRegisteredCopyKeptK3Up" -> { ...WHOLE, base: "restartRestore", publish: "D", fence: "older", copyFence: "kept", keepMin: 3, spent: Set("register") },
    "restartRestoreTopicKept" -> { ...WHOLE, base: "restartRestore", publish: "B", fence: "kept" },
    "restartRestoreTopicOlderCopyLost" -> { ...WHOLE, base: "restartRestore", publish: "B", fence: "older", copyFence: "lost" },
    "restartRestoreTopicOlderCopyKeptK0" -> { ...WHOLE, base: "restartRestore", publish: "B", fence: "older", copyFence: "kept", keepMax: 0 },
    "restartRestoreTopicOlderCopyKeptK1Up" -> { ...WHOLE, base: "restartRestore", publish: "B", fence: "older", copyFence: "kept", keepMin: 1 },
    "restartFanoutRestoreDirectUnregistered" -> { ...WHOLE, base: "restartFanoutRestore", publish: "D", unspent: Set("register") },
    "restartFanoutRestoreDirectRegisteredTickUnspent" -> { ...WHOLE, base: "restartFanoutRestore", publish: "D", spent: Set("register"), unspent: Set("tick") },
    "restartFanoutRestoreDirectRegisteredTickSpent" -> { ...WHOLE, base: "restartFanoutRestore", publish: "D", spent: Set("register", "tick") },
    "restartFanoutRestoreTopic" -> { ...WHOLE, base: "restartFanoutRestore", publish: "B" },
    "restoreStreamsAgain" -> { ...WHOLE, base: "restore", publish: "A", form: "streams", spent: Set("register"), again: true },
    "restoreStreamsAgainTickUnspent" -> { ...WHOLE, base: "restore", publish: "A", form: "streams", spent: Set("register"), unspent: Set("tick"), again: true },
    "restoreStreamsAgainTickSpent" -> { ...WHOLE, base: "restore", publish: "A", form: "streams", spent: Set("register", "tick"), again: true },
    "restoreStreamsAgainTickUnspentK0" -> { ...WHOLE, base: "restore", publish: "A", form: "streams", spent: Set("register"), unspent: Set("tick"), again: true, keepMax: 0 },
    "restoreStreamsAgainTickUnspentK1" -> { ...WHOLE, base: "restore", publish: "A", form: "streams", spent: Set("register"), unspent: Set("tick"), again: true, keepMin: 1, keepMax: 1 },
    "restoreStreamsAgainTickUnspentK2" -> { ...WHOLE, base: "restore", publish: "A", form: "streams", spent: Set("register"), unspent: Set("tick"), again: true, keepMin: 2, keepMax: 2 },
    "restoreStreamsAgainTickUnspentK3Up" -> { ...WHOLE, base: "restore", publish: "A", form: "streams", spent: Set("register"), unspent: Set("tick"), again: true, keepMin: 3 },
    "restoreStreamsAgainTickSpentK0" -> { ...WHOLE, base: "restore", publish: "A", form: "streams", spent: Set("register", "tick"), again: true, keepMax: 0 },
    "restoreStreamsAgainTickSpentK1" -> { ...WHOLE, base: "restore", publish: "A", form: "streams", spent: Set("register", "tick"), again: true, keepMin: 1, keepMax: 1 },
    "restoreStreamsAgainTickSpentK2" -> { ...WHOLE, base: "restore", publish: "A", form: "streams", spent: Set("register", "tick"), again: true, keepMin: 2, keepMax: 2 },
    "restoreStreamsAgainTickSpentK3Up" -> { ...WHOLE, base: "restore", publish: "A", form: "streams", spent: Set("register", "tick"), again: true, keepMin: 3 }
  )

  type Split = {
    base: str, publish: str, form: str, fence: str, copyFence: str, keepMin: int, keepMax: int, unspent: Set[str], spent: Set[str],
    again: bool,
  }
  pure val WHOLE: Split = {
    base: "", publish: "any", form: "any", fence: "any", copyFence: "any", keepMin: 0, keepMax: NEVER, unspent: Set(), spent: Set(),
    again: false,
  }

  pure def splitOf(p: str): Split = if (SPLITS.keys().contains(p)) SPLITS.get(p) else { ...WHOLE, base: p }

  pure def baseOf(p: str): str = splitOf(p).base

  pure def menu(p: str): Set[Src] =
    val b = baseOf(p)
    if (splitOf(p).publish != "any") Set(msg(splitOf(p).publish))
    else if (b == "window") Set(msg("A"))
    else if (b == "takeover") Set(follow("O", "B"), msg("B"))
    else if (b == "move") Set(msg("A"), msg("B"))
    else if (restoreProfile(b)) Set(msg("D"), msg("B"))
    else if (b == "authority") Set(msg("G"))
    else Set(msg("A"))

  pure def budgetsOf(p: str): str -> int =
    if (p == "window") Map("publish" -> 2, "lose" -> 1, "stall" -> 1)
    else if (p == "takeover") Map("publish" -> 2, "takeover" -> 1, "pass" -> 1)
    else if (p == "move") Map("publish" -> 2, "register" -> 1, "retire" -> 1, "tick" -> 1, "expire" -> 1)
    else if (p == "restore" or p == "notificationsRestore") Map("publish" -> 1, "register" -> 1, "restore" -> 1, "tick" -> 1, "expire" -> 1)
    else if (restoreProfile(p)) Map("publish" -> 1, "register" -> 1, "restart" -> 1, "restore" -> 1, "tick" -> 1, "expire" -> 1)
    else if (p == "authority") Map("publish" -> 2, "tick" -> 1, "pass" -> 1)
    else Map("publish" -> 2, "off" -> 1, "tick" -> 1, "expire" -> 1, "retire" -> 1)

  action initProfile(p: str): bool =
    val b = baseOf(p)
    all {
      PROFILES.contains(p),
      env' = { profile: p, now: 0, budget: if (splitOf(p).again) budgetsOf(b).put("registerAgain", 1) else budgetsOf(b) },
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


  def freshness(i: int): str =
    val inWindow = 1.to(i - 1).filter(j => src(j).kind == "pass" and src(j).at == src(i).at)
    val later = (i + 1).to(stream.length()).filter(j => src(j).kind == "pass")
    val first = later.fold(NEVER, (m, j) => min2(m, j))
    if (inWindow.exists(j => src(j).ok)) "fresh"
    else if (inWindow != Set()) "stale"
    else if (first == NEVER) "pending"
    else if (src(first).ok) "fresh"
    else "stale"

  def held(i: int): bool = src(i).kind == "msg" and src(i).topic == "G" and freshness(i) == "pending"

  def passRequired: bool = everything.exists(i => held(i))


  def recipient(p: Proc, c: str, i: int): bool = registeredIn(p.applied, c, i) and acceptsMsg(p.applied, c, i)

  def writesFor(t: int, i: int): List[Item] =
    val p = proc(t)
    val e = src(i)
    if (e.lost) []
    else if (e.kind == "register") [newItem(e.ctx, "register", i, Set(), t, now)]
    else if (e.kind != "msg") []
    else COPY_ORDER.foldl([], (acc, c) =>
      if (not(recipient(p, c, i))) acc
      else if (e.topic == "G" and freshness(i) == "stale") acc.append(newItem(c, "repository_withheld", i, Set(), t, now))
      else acc.append(newItem(c, "copy", i, Set(), t, now)))

  // A rebuild's end-phase marker has an id of its own, apart from the registration's own marker.
  def endMarker(b: int): bool =
    items[b].kind == "register" and b + 1 < items.length() and items[b + 1].ctx == items[b].ctx and items[b + 1].kind == "rebuild_complete"

  // A registration marker's id takes in the mailbox identity's recovery, so one that the restore
  // kept, at or below restored_through, holds no store of it.
  def heldInWindow(w: Item): bool =
    items.indices().exists(a => items[a].ctx == w.ctx and items[a].kind == w.kind and items[a].src == w.src and not(items[a].expired) and
      (w.kind != "register" or (a + 1 > mailbox.restoredThrough and not(endMarker(a)))))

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

  def startRead(k: Client, c: str): Client =
    if (k.reading) k else { ...k, reading: true, whole: not(activated(c)), gapFlag: now > k.accAt }

  def frame(k: Client, c: str, q: int): Client =
    if (k.st != "up" and k.st != "waiting") k
    else if (k.live.length() < WINDOW) { ...k, live: k.live.append(q) }
    else { ...startRead(k, c), live: [] }

  def appendItems(ws: List[Item]): (List[Item], str -> Client) =
    ws.foldl((items, clients), (acc, w) =>
      (acc._1.append(w), acc._2.set(w.ctx, frame(acc._2.get(w.ctx), w.ctx, acc._1.length() + 1))))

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

  def copyEnabled(t: int): bool =
    proc(t).role == "active" and proc(t).step == "copy" and proc(t).cur <= stream.length() and
    fanout.rebuildTo == 0 and not(held(proc(t).cur))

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

  def commitEnabled(t: int): bool = proc(t).role == "active" and proc(t).step == "commit"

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

  action activate(t: int): bool = all {
    proc(t).role == "acquiring", copyFence.term == t, mboxFence.term == t, fanout.owner.rev == proc(t).orev,
    fanout' = {
      ...ownerActivated(t),
      procs: fanout.procs.set(t, { role: "active", cur: fanout.cp.seq + 1, step: "copy", applied: fanout.cp.applied, orev: nextOwnerRev, fence: proc(t).fence }),
    },
    env' = env, stream' = stream, mailbox' = mailbox, clients' = clients, fate' = fate,
  }

  action acquireStep(t: int): bool = any { installCopyFence(t), installMailboxFence(t), activate(t) }

  def rebuildEnabled(t: int): bool = proc(t).role == "active" and fanout.rebuildTo > 0

  def boundary(p: Proc): int = if (p.step == "commit") p.cur + 1 else p.cur

  def rebuildFrom(kept: List[Item]): int = kept.foldl(1, (m, w) => max2(m, w.src))

  def rebuilt(p: Proc, i: int): Proc = {
    ...p,
    cur: if (p.step == "copy" and p.cur == i) i + 1 else p.cur,
    applied: if (appliesAt(i)) p.applied.union(Set(i)) else p.applied,
  }

  // A record that a restore of ENVOY_NOTIFICATIONS lost resolves where the source lands it again,
  // and never where the source landed only a registration that replaced it.
  def resolvedPair(j: int): int =
    if (not(src(j).lost)) j
    else everything.fold(NO_PAIR, (m, i) =>
      if (src(i).kind == "register" and not(src(i).lost) and src(i).ctx == src(j).ctx and src(i).rev == src(j).rev) i else m)

  def boundaryPair(known: Set[int], c: str, before: int): int =
    val r = inForce(known, c, before)
    if (r._1 == "init") 0 else if (r._1 == "register") resolvedPair(r._2) else NO_PAIR

  // A pair that lies above the boundary gets its marker only at its own place.
  def completion(t: int, c: str, pair: int): List[Item] =
    val done = newItem(c, "rebuild_complete", 0, Set(), t, now)
    if (pair == NO_PAIR or pair >= fanout.rebuildTo) [done] else [newItem(c, "register", pair, Set(), t, now), done]

  action rebuildStep(t: int): bool =
    val p = proc(t)
    val at = fanout.rebuildAt
    val ws = if (at < fanout.rebuildTo) writesFor(t, at).select(w => not(heldInWindow(w)))
      else COPY_ORDER.foldl([], (acc, c) =>
        if (registeredIn(p.applied, c, fanout.rebuildTo)) acc.concat(completion(t, c, boundaryPair(p.applied, c, fanout.rebuildTo))) else acc)
    val out = appendItems(ws)
    all {
      rebuildEnabled(t),
      if (ws.length() > 0 and not(holdsMboxFence(t))) all {
        fanout' = setProc(t, { ...p, role: "stopped" }),
        mailbox' = mailbox,
        clients' = clients,
      } else all {
        fanout' = if (at < fanout.rebuildTo) { ...setProc(t, rebuilt(p, at)), rebuildAt: at + 1 }
          else { ...fanout, rebuildAt: 0, rebuildTo: 0, rebuiltTo: fanout.rebuildTo },
        mailbox' = { ...mailbox, items: out._1 },
        clients' = out._2,
      },
      env' = env, stream' = stream, fate' = fate,
    }

  action writerPass(t: int, ok: bool): bool = all {
    proc(t).role == "active",
    passRequired or allowed("pass"),
    if (copyFence.term == t) all {
      stream' = stream.append({ ...NO_SRC, kind: "pass", ok: ok, term: t, at: now }),
      env' = if (passRequired) env else spend("pass"),
      fanout' = fanout,
    } else all {
      stream' = stream, env' = env,
      fanout' = setProc(t, { ...proc(t), role: "stopped" }),
    },
    mailbox' = mailbox, clients' = clients, fate' = fate,
  }


  def floorOf(x: str): int = if (client(x).sid == mailbox.sid) client(x).mseq else 0

  def actPoint(c: str): int =
    val k = client(c)
    val bound = max2(k.restoredThrough, k.floor)
    val marks = items.indices().filter(a => items[a].ctx == c)
    val regMark = marks.fold(NEVER, (m, a) =>
      if (items[a].kind == "register" and items[a].src == k.reg and a + 1 > bound) min2(m, a + 1) else m)
    if (bound == NO_RESTORE and k.reg == 0) 0 else regMark

  def activated(c: str): bool = client(c).sid == mailbox.sid and client(c).rseq >= actPoint(c)

  def pairInForce(c: str): int = boundaryPair(everything, c, stream.length() + 1)

  // A registration marker of the context's own mailbox starts its view again where it is a second
  // marker of its own pair while it is activated, or where the tail check it holds the marker for
  // finds another pair in force.
  def startsAgain(c: str, q: int): bool =
    val e = itemAt(q)
    e.ctx == c and e.kind == "register" and pairInForce(c) != NO_PAIR and
      (if (e.src == client(c).reg) activated(c) else pairInForce(c) != client(c).reg)

  def registrationRevision(c: str): int =
    val g = registrationOf(c)
    if (g == 0) 0 else src(g).rev

  def registeredBefore(o: str, c: str, g: int, rev: int): bool =
    (o != c and everRegistered(everything, o, stream.length() + 1) and registrationRevision(o) < rev) or
    (g > 0 and initialTopics(profile, o) != Set()) or
    1.to(g - 1).exists(j => src(j).ctx == o and isContextRecord(src(j)) and not(src(j).lost))

  def watermarkFrom(c: str, g: int, rev: int, capturedAt: int, sid: int): int =
    CONTEXTS.fold(capturedAt, (at, o) =>
      if (sessionOf(o) != sessionOf(c) or not(registeredBefore(o, c, g, rev))) at
      else if (client(o).sid != sid) -1 else min2(at, client(o).accAt))

  def firstWatermark(c: str, g: int): int =
    watermarkFrom(c, g, if (g == 0) 0 else src(g).rev, client(c).regAt, client(c).sid)

  def startAgain(k: Client, c: str): Client =
    val at = firstWatermark(c, pairInForce(c))
    { ...k, reg: pairInForce(c), rseq: 0, floor: k.mseq, accAt: at, reading: true, whole: true, gapFlag: now > at }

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
    val movesOwn = activated(c) or q == actPoint(c) or
      e.kind == "copy" or e.kind == "stream_replaced" or e.kind == "repository_withheld"
    {
      ...k,
      rseq: q,
      mseq: if (e.ctx == c and movesOwn) max2(k.mseq, q) else k.mseq,
      srcSeq: if (e.kind == "copy") max2(k.srcSeq, e.src) else k.srcSeq,
    }

  def outcome(f: (str, int) -> str, c: str, q: int): (str, int) -> str =
    val e = itemAt(q)
    if (e.kind == "copy") f.put((sessionOf(c), e.src), "delivered")
    else if (e.kind == "repository_withheld") markGap(f, sessionOf(c), Set(e.src), "repository_withheld")
    else if (e.kind == "stream_replaced") markGap(f, sessionOf(c), e.cover, "store_loss")
    else f

  // Activation can occur during a merged read, so its selected mailboxes stay fixed until that read ends.
  def newestIn(c: str, whole: bool): int = items.indices().fold(0, (m, a) =>
    if (not(items[a].expired) and (items[a].ctx == c or (whole and sessionOf(items[a].ctx) == sessionOf(c)))) max2(m, a + 1) else m)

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
          ...k, sid: mailbox.sid, restoredThrough: mailbox.restoredThrough, floor: NO_RESTORE, mseq: 0, rseq: 0,
          srcSeq: 0, accAt: -1, regAt: -1, whole: true, gapFlag: true, live: [], streamGaps: k.streamGaps + 1,
        }),
        fate' = markGap(fate, sessionOf(c),
          lostFor(c, items.slice(0, mailbox.restoredThrough), everything.filter(i => src(i).lost)), "store_loss"),
      } else if (q == 0) all {
        clients' = clients.set(c, {
          ...k, rseq: max2(k.rseq, newestIn(c, k.whole)), reading: false, whole: false, gapFlag: false, accAt: now, live: [],
        }),
        fate' = f,
      } else if (startsAgain(c, q)) all {
        clients' = clients.set(c, startAgain(k, c)),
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
      if (k.sid != mailbox.sid) all { clients' = clients.set(c, startRead(k, c)), fate' = fate }
      else if (q <= k.rseq) all { clients' = clients.set(c, rest), fate' = fate }
      else if (not(activated(c))) all { clients' = clients.set(c, startRead(k, c)), fate' = fate }
      else if (pred(c, q) == k.mseq and startsAgain(c, q)) all { clients' = clients.set(c, startAgain(rest, c)), fate' = fate }
      else if (pred(c, q) == k.mseq) all { clients' = clients.set(c, handle(rest, c, q)), fate' = outcome(fate, c, q) }
      else all { clients' = clients.set(c, startRead(k, c)), fate' = fate },
      env' = env, stream' = stream, mailbox' = mailbox, fanout' = fanout,
    }

  def behind(c: str): bool = newestIn(c, not(activated(c))) > client(c).rseq

  def heartbeatEnabled(c: str): bool =
    client(c).st == "up" and not(client(c).reading) and (
      behind(c) or retiredInForce(c) or client(c).sid != mailbox.sid or now > client(c).accAt)

  def reregistered(k: Client, c: str): (Src, Client, (str, int) -> str) =
    val g = stream.length() + 1
    val r = inForce(everything, c, g)._2
    val missed = (r + 1).to(g - 1).filter(j => src(j).kind == "msg" and acceptsMsg(everything, c, j))
    val acc = watermarkFrom(c, g, g, now, mailbox.sid)
    (
      { ...NO_SRC, kind: "register", ctx: c, topics: topicsOf(everything, c, g), rev: g },
      {
        ...startRead(k, c), sid: mailbox.sid, restoredThrough: mailbox.restoredThrough, whole: true,
        reg: g, regAt: now, accAt: acc, gapFlag: now > acc, rseq: 0, floor: k.mseq,
      },
      markGap(fate, sessionOf(c), missed, "context_retired"),
    )

  action heartbeat(c: str): bool =
    val r = reregistered(client(c), c)
    all {
      heartbeatEnabled(c),
      if (retiredInForce(c)) all {
        stream' = stream.append(r._1), clients' = clients.set(c, r._2), fate' = r._3,
      } else all {
        stream' = stream, clients' = clients.set(c, startRead(client(c), c)), fate' = fate,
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
        stream' = stream, clients' = clients.set(c, startRead(k, c)), fate' = fate,
      },
      env' = env, mailbox' = mailbox, fanout' = fanout,
    }

  action unstall(c: str): bool = all {
    client(c).st == "waiting",
    clients' = clients.set(c, { ...client(c), st: "up" }),
    env' = env, stream' = stream, mailbox' = mailbox, fanout' = fanout, fate' = fate,
  }

  def registrationOf(c: str): int = everything.fold(0, (m, j) => if (src(j).kind == "register" and src(j).ctx == c) max2(m, j) else m)

  // A scope change only widens scope, so N starts only on a registration that covers O's topic A.
  def startNEnabled: bool =
    client("N").st == "idle" and registrationOf("N") > 0 and src(registrationOf("N")).topics.contains("A")

  action startN: bool =
    val n = client("N")
    val pair = if (pairInForce("N") == NO_PAIR) n.reg else pairInForce("N")
    val at = if (pair == n.reg) n.accAt else firstWatermark("N", pair)
    all {
      startNEnabled,
      clients' = clients
        .set("O", { ...client("O"), st: "stopped", reading: false, whole: false, live: [] })
        .set("N", { ...n, st: "up", reading: true, whole: true, accAt: at, gapFlag: now > at, reg: pair }),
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
    clients' = clients.set(c, { ...client(c), st: "off", offAt: now, reading: false, whole: false, live: [] }),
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
  }

  action restartOwner: bool =
    val t = fanout.owner.term
    val n = 1 + max2(t, max2(copyFence.term, mboxFence.term))
    val markers = replacedMarkers(n, fanout.cp.applied, fanout.cp.seq + 1, items, everything.filter(i => src(i).lost), fanout.contextRecordsThrough)
    val out = appendItems(markers)
    val fenced = { ...mailbox, fences: mailbox.fences.append({ term: n, at: items.length() }) }
    all {
      if (fencedOut) all {
        fanout' = { ...restarted(stoppedProc, n, fanout.cp.seq + 1), rebuildAt: rebuildFrom(items), rebuildTo: fanout.cp.seq + 1 },
        mailbox' = { ...fenced, items: out._1 },
        env' = env, clients' = out._2,
      } else all {
        allowed("restart"), proc(t).role == "active", boundary(proc(t)) > fanout.cp.seq + 1,
        fanout' = restarted(t, n, fanout.cp.seq + 1),
        mailbox' = fenced,
        env' = spend("restart"), clients' = clients,
      },
      stream' = stream, fate' = fate,
    }

  action registerN: bool =
    val g = stream.length() + 1
    val acc = watermarkFrom("N", g, g, now, mailbox.sid)
    val again = registrationOf("N") > 0
    val budget = if (again) "registerAgain" else "register"
    all {
      allowed(budget),
      not(again) or (not(allowed("restore")) and client("N").st == "idle"),
      stream' = stream.append({
        ...NO_SRC, kind: "register", ctx: "N", rev: stream.length() + 1,
        topics: if (splitOf(env.profile).again and not(again)) Set("B") else Set("A", "B"),
      }),
      clients' = clients.set("N", {
        ...client("N"), sid: mailbox.sid, restoredThrough: mailbox.restoredThrough, floor: NO_RESTORE, reg: stream.length() + 1,
        regAt: now, accAt: acc,
      }),
      env' = spend(budget), mailbox' = mailbox, fanout' = fanout, fate' = fate,
    }

  action retireO: bool = all {
    allowed("retire"), profile == "move", client("O").st == "stopped",
    stream' = stream.append({ ...NO_SRC, kind: "retire", ctx: "O", named: inForce(everything, "O", stream.length() + 1)._2 }),
    env' = spend("retire"), mailbox' = mailbox, fanout' = fanout, clients' = clients, fate' = fate,
  }

  action absenceRetire(t: int, c: str, named: int): bool = all {
    allowed("retire"), profile == "absence", proc(t).role == "active",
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
      else if (b == "notificationsRestore") Set("notifications")
      else if (b == "restartRestore") Set("streams")
      else if (b == "restartFanoutRestore") Set("fanout")
      else Set()
    forms.filter(f => splitOf(p).form == "any" or splitOf(p).form == f)

  def restoreAllowed(form: str): bool =
    val split = splitOf(env.profile)
    and {
      allowed("restore"), not(allowed("restart")), restoreForms(env.profile).contains(form),
      split.unspent.forall(e => allowed(e)), split.spent.forall(e => not(allowed(e))),
    }

  def fenceAllowed(kept: bool): bool =
    val fence = splitOf(env.profile).fence
    fence == "any" or (fence == "kept") == kept

  def copyFenceAllowed(kept: bool): bool =
    val c = splitOf(env.profile).copyFence
    c == "any" or (c == "kept") == kept

  def keepAllowed(k: int): bool = splitOf(env.profile).keepMin <= k and k <= splitOf(env.profile).keepMax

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
      (acc._1.append(w), acc._2.set(w.ctx, frame(acc._2.get(w.ctx), w.ctx, acc._1.length() + 1))))
    all {
      restoreAllowed("streams"), k >= 0, k <= items.length(), j >= lastContextRecord, j <= stream.length(),
      fenceAllowed(newestFence(fences) == { term: t, at: p.fence }), copyFenceAllowed(copyFence.at <= j), keepAllowed(k),
      stream' = restoredStream(j),
      if (newestFence(fences) == { term: t, at: p.fence } and newestFence(copyFences).term == t) all {
        mailbox' = { sid: mailbox.sid + 1, restoredThrough: k, fences: fences, items: written._1 },
        clients' = written._2,
        fanout' = {
          ...fanout, copyFences: copyFences, barredFrom: barredFrom,
          rebuildAt: rebuildFrom(kept), rebuildTo: boundary(p), contextRecordsThrough: stream.length(),
        },
      } else all {
        mailbox' = { sid: mailbox.sid + 1, restoredThrough: k, fences: fences, items: kept },
        clients' = cleared,
        fanout' = { ...setProc(t, { ...p, role: "stopped" }), copyFences: copyFences, barredFrom: barredFrom, contextRecordsThrough: stream.length() },
      },
      env' = spend("restore"), fate' = fate,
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
    val acc = if (client("O").sid == mailbox.sid) min2(now, client("O").accAt) else -1
    all {
      restoreAllowed("notifications"), p.role == "active", j >= 0, j <= stream.length(),
      not(replace) or (registrationOf("N") > j and client("N").st == "idle"),
      stream' = if (replace) relanded.append({ ...NO_SRC, kind: "register", ctx: "N", topics: topicsOf(everything, "N", stream.length() + 1), rev: g })
        else relanded,
      if (newestFence(copyFences).term == t) all {
        mailbox' = { ...mailbox, items: out._1 },
        clients' = if (replace) out._2.set("N", { ...out._2.get("N"), reg: g, regAt: now, accAt: acc }) else out._2,
        fanout' = {
          ...fanout, copyFences: copyFences, barredFrom: barredFrom,
          rebuildAt: rebuildFrom(items), rebuildTo: boundary(p), contextRecordsThrough: stream.length(),
        },
      } else all {
        mailbox' = mailbox,
        clients' = if (replace) clients.set("N", { ...client("N"), reg: g, regAt: now, accAt: acc }) else clients,
        fanout' = { ...setProc(t, { ...p, role: "stopped" }), copyFences: copyFences, barredFrom: barredFrom, contextRecordsThrough: stream.length() },
      },
      env' = spend("restore"), fate' = fate,
    }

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


  def clientCanAct(c: str): bool =
    readEnabled(c) or liveEnabled(c) or heartbeatEnabled(c) or client(c).st == "waiting" or client(c).st == "off"

  action environmentStep: bool = any {
    nondet e = menu(env.profile).oneOf()
    publish(e),
    nondet c = CONTEXTS.oneOf()
    any { loseFrame(c), stall(c), goOff(c) },
    nondet named = 0.to(stream.length()).oneOf()
    absenceRetire(fanout.owner.term, "O", named),
    any { takeover, restartOwner, registerN, retireO, tick },
    nondet k = 0.to(items.length()).oneOf()
    any { nondet j = 0.to(stream.length()).oneOf() restore(k, j), expire(k) },
    nondet s = 0.to(stream.length()).oneOf()
    any { restoreFanout(s), restoreNotifications(s, false), restoreNotifications(s, true) },
  }

  action fanoutStep: bool = nondet t = TERMS.oneOf() any {
    copyStep(t), commitStep(t), acquireStep(t), rebuildStep(t),
    nondet ok = Set(true, false).oneOf()
    writerPass(t, ok),
  }

  action clientStep: bool = any {
    nondet c = CONTEXTS.oneOf()
    any { readNext(c), handleLive(c), heartbeat(c), unstall(c), connect(c) },
    startN,
  }

  action systemStep: bool = any { environmentStep, fanoutStep, clientStep }


  def fanoutBusy: bool =
    TERMS.exists(t => copyEnabled(t) or commitEnabled(t) or acquireEnabled(t) or rebuildEnabled(t)) or passRequired or
    fencedOut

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

  def ackAfterDurableHolds: bool =
    fanout.acked <= max2(fanout.cp.seq, fanout.cpBefore) and 1.to(fanout.acked).forall(i => fanout.copied.contains(i))

  def sourceOrderHolds: bool = items.indices().forall(a => items.indices().forall(b =>
    (a < b and items[a].src > 0 and items[b].src > 0 and not(isRepeat(b)) and
      sessionOf(items[a].ctx) == sessionOf(items[b].ctx)) implies items[a].src <= items[b].src))

  // A registration marker counts as stored only above restored_through, at its own place too, and
  // the rebuild's end-phase marker has a place of its own.
  def markersApart(a: int, b: int): bool =
    items[b].kind == "register" and (endMarker(a) != endMarker(b) or (a + 1 <= mailbox.restoredThrough and b + 1 > mailbox.restoredThrough))

  def copiesOnceHolds: bool = items.indices().forall(a => items.indices().forall(b =>
    (a < b and (items[a].src > 0 or items[a].kind == "register") and items[a].ctx == items[b].ctx and items[a].kind == items[b].kind and
      items[a].src == items[b].src and not(markersApart(a, b))) implies items[a].expired))

  def markedBefore(b: int): bool =
    val pair = boundaryPair(everything, items[b].ctx, fanout.rebuiltTo)
    pair == NO_PAIR or pair >= fanout.rebuiltTo or
      (b > 0 and items[b - 1].ctx == items[b].ctx and items[b - 1].kind == "register" and items[b - 1].src == pair)

  def markerBeforeCompletionHolds: bool = items.indices().forall(b => items[b].kind == "rebuild_complete" implies markedBefore(b))

  // A client reads its mailboxes in order within a read, so only a read from 0 can meet its own
  // copies below its mailbox_seq, and each start of a read from 0 keeps mailbox_seq as its floor.
  def mailboxSeqKeptHolds: bool = CONTEXTS.forall(c => client(c).mseq >= client(c).floor)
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
  invariant ackAfterDurable = ackAfterDurableHolds
  invariant sourceOrder = sourceOrderHolds
  invariant copiesOnce = copiesOnceHolds
  invariant rolledBackOwnerStoresNothing = rolledBackOwnerStoresNothingHolds
  invariant markerBeforeCompletion = markerBeforeCompletionHolds
  invariant mailboxSeqKept = mailboxSeqKeptHolds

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
    .then(rebuildStep(1)).then(rebuildStep(1)).then(rebuildStep(1))
    .then(registerN).then(copyStep(1)).then(commitStep(1)).then(copyStep(1)).then(commitStep(1))
    .then(startN)
    .then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .expect(settled and promiseFor("s1") and fate.get(("s1", 3)) == "store_loss" and copiesOnce)

  run restoredFrameWaitsTest = initProfile("restore")
    .then(publish(msg("D"))).then(restore(0, 2))
    .then(handleLive("O"))
    .expect(client("O").reading and client("O").live == [1] and client("O").rseq == 2)
    .then(rebuildStep(1)).then(rebuildStep(1)).then(rebuildStep(1)).then(copyStep(1)).then(commitStep(1))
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
      actPoint("N") == 9 and itemAt(9).ctx == "N" and itemAt(9).kind == "register" and itemAt(9).src == 3 and
      itemAt(10).kind == "rebuild_complete")
    .then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .expect(client("N").rseq == 3 and client("N").mseq == 0 and not(activated("N")))
    .then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .expect(settled and promiseFor("s1") and fate.get(("s1", 4)) == "delivered" and activated("N") and copiesOnce)

  run markerAboveRestoreActivationTest = initProfile("restore")
    .then(registerN).then(publish(msg("B"))).then(restore(2, 3)).then(rebuildStep(1)).then(rebuildStep(1))
    .then(copyStep(1)).then(commitStep(1)).then(copyStep(1)).then(commitStep(1)).then(startN)
    .expect(client("N").sid == 1 and itemAt(3).ctx == "O" and itemAt(3).kind == "stream_replaced" and itemAt(3).cover == Set() and
      itemAt(7).ctx == "N" and itemAt(7).kind == "stream_replaced" and itemAt(7).cover == Set(4))
    .then(readNext("N"))
    .expect(client("N").restoredThrough == 2 and client("N").streamGaps == 1 and fate.get(("s1", 4)) == "store_loss" and
      actPoint("N") == 6 and itemAt(4).ctx == "O" and itemAt(4).kind == "register" and itemAt(6).kind == "register")
    .then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .expect(client("N").rseq == 3 and not(activated("N")))
    .then(readNext("N"))
    .expect(client("N").rseq == 6 and client("N").mseq == 6 and activated("N"))
    .then(readNext("N")).then(readNext("N"))
    .expect(settled and promiseFor("s1") and copiesOnce)

  run registeredAgainAboveBoundaryTest = initProfile("restoreStreamsAgain")
    .then(registerN).then(copyStep(1)).then(commitStep(1)).then(restore(3, 3))
    .then(publish(msg("A"))).then(registerN)
    .expect(fanout.rebuildTo == 4 and src(3).topics == Set("B") and src(5).topics == Set("A", "B") and client("N").reg == 5)
    .then(rebuildStep(1)).then(rebuildStep(1))
    .then(copyStep(1)).then(commitStep(1)).then(copyStep(1)).then(commitStep(1))
    .then(startN)
    .then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .expect(fate.keys().contains(("s1", 4)) and fate.get(("s1", 4)) == "delivered" and not(activated("N")))
    .then(readNext("N")).then(readNext("N"))
    .expect(settled and promiseFor("s1") and activated("N") and actPoint("N") == 12 and
      itemAt(6).ctx == "N" and itemAt(6).kind == "register" and itemAt(6).src == 3 and
      itemAt(9).ctx == "N" and itemAt(9).kind == "register" and itemAt(9).src == 3 and
      itemAt(10).ctx == "N" and itemAt(10).kind == "rebuild_complete" and
      itemAt(11).ctx == "O" and itemAt(11).src == 4 and itemAt(12).ctx == "N" and itemAt(12).kind == "register" and
      itemAt(12).src == 5 and markerBeforeCompletion and sourceOrder and copiesOnce)

  run notificationsRestoreTest = initProfile("notificationsRestore")
    .then(registerN).then(copyStep(1)).then(commitStep(1)).then(publish(msg("D")))
    .then(restoreNotifications(3, false))
    .expect(mailbox.sid == 1 and fanout.rebuildAt == 3 and fanout.rebuildTo == 4 and
      itemAt(5).ctx == "N" and itemAt(5).kind == "stream_replaced" and itemAt(5).cover == Set(4))
    .then(rebuildStep(1)).then(rebuildStep(1)).then(copyStep(1)).then(commitStep(1))
    .then(startN).then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .expect(client("N").rseq == 0 and client("N").floor == 5 and actPoint("N") == 8)
    .then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .then(readNext("N"))
    .expect(settled and promiseFor("s1") and fate.get(("s1", 4)) == "store_loss" and activated("N") and
      client("N").streamGaps == 0 and sourceOrder and copiesOnce)

  run activatedContextStartsAgainTest = initProfile("notificationsRestore")
    .then(registerN).then(copyStep(1)).then(commitStep(1)).then(startN).then(readNext("N")).then(readNext("N"))
    .expect(activated("N") and actPoint("N") == 3 and not(client("N").reading))
    .then(publish(msg("D"))).then(copyStep(1)).then(commitStep(1)).then(handleLive("N"))
    .then(restoreNotifications(4, false)).then(rebuildStep(1)).then(rebuildStep(1))
    .expect(itemAt(10).ctx == "N" and itemAt(10).kind == "register" and itemAt(10).src == 3 and
      itemAt(11).ctx == "N" and itemAt(11).kind == "rebuild_complete" and markerBeforeCompletion and copiesOnce)
    .then(readNext("N")).then(readNext("N"))
    .expect(client("N").rseq == 0 and client("N").floor == 7 and client("N").reg == 3 and not(activated("N")) and
      actPoint("N") == 10)
    .then(readNext("N"))
    .expect(client("N").rseq == 3 and client("N").mseq == 7 and mailboxSeqKept)
    .then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .expect(settled and promiseFor("s1") and activated("N") and actPoint("N") == 10 and client("N").rseq == 11 and copiesOnce)

  run notificationsOnlyPathTest = initProfile("notificationsRestore")
    .then(registerN).then(publish(msg("B"))).then(restoreNotifications(3, false))
    .then(rebuildStep(1)).then(rebuildStep(1))
    .then(copyStep(1)).then(commitStep(1)).then(copyStep(1)).then(commitStep(1))
    .then(startN)
    .then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .expect(settled and promiseFor("s1") and fate.get(("s1", 4)) == "store_loss" and mailbox.sid == 1 and
      client("N").streamGaps == 0 and itemAt(3).ctx == "O" and itemAt(3).kind == "stream_replaced" and
      itemAt(3).cover == Set() and itemAt(6).ctx == "N" and itemAt(6).kind == "register" and
      itemAt(7).ctx == "N" and itemAt(7).kind == "stream_replaced" and itemAt(7).cover == Set(4) and copiesOnce)

  run relandedRegistrationTest = initProfile("notificationsRestore")
    .then(registerN).then(publish(msg("B"))).then(restoreNotifications(2, false))
    .expect(src(3).lost and src(4).lost and src(5).kind == "register" and src(5).rev == 3 and not(src(5).lost))
    .then(rebuildStep(1)).then(rebuildStep(1))
    .then(copyStep(1)).then(commitStep(1)).then(copyStep(1)).then(commitStep(1)).then(copyStep(1)).then(commitStep(1))
    .expect(itemAt(6).ctx == "N" and itemAt(6).kind == "register" and itemAt(6).src == 5 and
      itemAt(7).ctx == "N" and itemAt(7).kind == "stream_replaced" and itemAt(7).cover == Set(4))
    .then(startN)
    .then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .expect(settled and promiseFor("s1") and fate.get(("s1", 4)) == "store_loss" and client("N").reg == 5 and activated("N") and
      copiesOnce)

  run replacedRegistrationTest = initProfile("notificationsRestore")
    .then(registerN).then(publish(msg("B"))).then(restoreNotifications(2, true))
    .expect(src(3).lost and src(4).lost and src(5).kind == "register" and src(5).rev == 5 and
      not(src(5).lost) and stream.length() == 5 and affectedBy("N", 4) and fanout.contextRecordsThrough == 4)
    .then(rebuildStep(1)).then(rebuildStep(1))
    .then(copyStep(1)).then(commitStep(1)).then(copyStep(1)).then(commitStep(1)).then(copyStep(1)).then(commitStep(1))
    .expect(itemAt(6).ctx == "N" and itemAt(6).kind == "register" and itemAt(6).src == 5 and
      itemAt(7).ctx == "N" and itemAt(7).kind == "stream_replaced" and itemAt(7).cover == Set(4))
    .then(startN)
    .then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .expect(settled and promiseFor("s1") and fate.get(("s1", 4)) == "store_loss" and client("N").reg == 5 and copiesOnce)

  run fanoutRestoreTest = initProfile("restore")
    .then(registerN).then(copyStep(1)).then(commitStep(1))
    .then(restoreFanout(1)).then(rebuildStep(1)).then(rebuildStep(1)).then(rebuildStep(1))
    .then(publish(msg("D"))).then(copyStep(1)).then(commitStep(1))
    .then(startN).then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .expect(settled and promiseFor("s1") and fate.get(("s1", 4)) == "delivered" and sourceOrder and activated("N") and
      items.indices().forall(b => isRepeat(b) implies endMarker(b)) and copiesOnce)

  run restartRestoreTest = initProfile("restartRestore")
    .then(publish(msg("D"))).then(copyStep(1)).then(restartOwner).then(restore(2, 3))
    .expect(proc(2).role == "stopped" and items.length() == 2)
    .then(restartOwner)
    .expect(fanout.owner.term == 3 and fanout.rebuildAt == 2 and fanout.rebuildTo == 3)
    .then(rebuildStep(3)).then(rebuildStep(3)).then(copyStep(3)).then(commitStep(3))
    .then(readNext("O")).then(readNext("O")).then(readNext("O")).then(readNext("O"))
    .then(readNext("O")).then(readNext("O")).then(readNext("O")).then(readNext("O"))
    .expect(settled and promiseFor("s1") and fate.get(("s1", 3)) == "delivered" and sourceOrder and copiesOnce)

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
      itemAt(4).cover == Set(4) and formerOwnerRefused and rolledBackOwnerStoresNothing)
    .then(rebuildStep(3)).then(copyStep(3)).then(commitStep(3)).then(copyStep(3)).then(commitStep(3))
    .expect(itemAt(7).ctx == "N" and itemAt(7).kind == "register" and itemAt(7).src == 3 and
      itemAt(8).ctx == "N" and itemAt(8).kind == "stream_replaced" and itemAt(8).cover == Set(4) and copiesOnce)
    .then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .expect(settled and promiseFor("s1") and fate.get(("s1", 4)) == "store_loss" and actPoint("N") == 7 and activated("N") and
      formerOwnerRefused and rolledBackOwnerStoresNothing and copiesOnce)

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

  run expiredCopyStoredAgainTest = initProfile("restartFanoutRestore")
    .then(registerN).then(tick).then(copyStep(1)).then(restartOwner).then(copyStep(2)).then(startN)
    .then(commitStep(2)).then(readNext("N")).then(restoreFanout(0)).then(restartOwner).then(readNext("N"))
    .then(expire(1)).then(publish(msg("D"))).then(rebuildStep(3))
    .expect(fanout.owner.term == 3 and proc(3).cur == 1 and itemAt(1).expired and items.length() == 5 and
      itemAt(4).ctx == "O" and itemAt(4).kind == "register" and itemAt(4).src == 0)
    .then(copyStep(3))
    .expect(items.length() == 6 and itemAt(6).ctx == "O" and itemAt(6).kind == "copy" and itemAt(6).src == 1 and
      not(itemAt(6).expired) and isRepeat(5) and copiesOnce)
    .then(commitStep(3)).then(copyStep(3)).then(commitStep(3)).then(copyStep(3)).then(commitStep(3))
    .expect(items.length() == 6)
    .then(copyStep(3)).then(commitStep(3)).then(handleLive("N"))
    .expect(settled and promiseFor("s1") and fate.get(("s1", 4)) == "delivered" and copiesOnce and deliveredOrGap and
      sourceOrder)

  run forcedRestartTest = initProfile("restartRestore")
    .then(registerN).then(startN).then(copyStep(1)).then(restartOwner).then(copyStep(2)).then(restore(2, 3))
    .expect(proc(2).role == "stopped" and items.length() == 2 and
      mboxFence == { term: 1, at: 0 } and proc(2).fence == 3 and formerOwnerRefused)
    .then(restartOwner)
    .expect(proc(3).cur == 3 and fanout.rebuildAt == 2 and fanout.rebuildTo == 3 and
      itemAt(3).ctx == "O" and itemAt(3).kind == "stream_replaced")
    .then(rebuildStep(3)).then(rebuildStep(3)).then(copyStep(3)).then(commitStep(3))
    .then(publish(msg("D"))).then(copyStep(3)).then(commitStep(3))
    .expect(itemAt(6).ctx == "N" and itemAt(6).kind == "register" and
      itemAt(7).ctx == "N" and itemAt(7).kind == "stream_replaced" and
      itemAt(9).ctx == "N" and itemAt(9).kind == "copy" and itemAt(9).src == 4)
    .then(readNext("N"))
    .expect(client("N").sid == mailbox.sid and client("N").restoredThrough == 2 and
      client("N").rseq == 0 and client("N").mseq == 0 and client("N").srcSeq == 0 and
      client("N").accAt == -1 and client("N").streamGaps == 1 and actPoint("N") == 6)
    .then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .expect(client("N").rseq == 6 and activated("N"))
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
    .then(writerPass(1, false)).then(publish(msg("G")))
    .then(copyStep(1)).then(commitStep(1)).then(copyStep(1)).then(commitStep(1))
    .then(handleLive("R"))
    .expect(settled and promiseFor("s2") and fate.get(("s2", 2)) == "repository_withheld")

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
    .then(restore(3, 2)).then(rebuildStep(1)).then(rebuildStep(1))
    .then(readNext("O")).then(readNext("O")).then(readNext("O")).then(readNext("O")).then(readNext("O"))
    .then(readNext("O")).then(readNext("O"))
    .expect(settled and promiseFor("s1") and fate.get(("s1", 3)) == "retention" and copiesOnce)

  run mergedReadKeepsSelectedMailboxesTest = initProfile("restartFanoutRestore")
    .then(registerN).then(copyStep(1)).then(restartOwner).then(restoreFanout(1)).then(restartOwner)
    .then(rebuildStep(3)).then(startN).then(readNext("N")).then(readNext("N"))
    .expect(activated("N") and not(client("N").reading) and client("N").rseq == 5 and
      itemAt(3).ctx == "N" and itemAt(3).kind == "register" and itemAt(5).ctx == "O")

  run retainedExcludedTailTest = initProfile("restore")
    .then(restore(2, 2)).then(rebuildStep(1)).then(rebuildStep(1))
    .then(registerN).then(startN).then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .expect(not(client("N").reading) and client("N").rseq == 5 and
      itemAt(5).ctx == "O" and itemAt(5).kind == "rebuild_complete" and not(activated("N")))

  run restoredWatermarksVoidTest = initProfile("restartRestore")
    .then(registerN).then(startN).then(copyStep(1)).then(restartOwner).then(copyStep(2)).then(restore(2, 3))
    .then(restartOwner).then(readNext("N"))
    .expect(client("N").sid == 2 and client("N").accAt == -1 and client("N").regAt == -1)

  run excludedTailStartsReadTest = initProfile("restore")
    .then(registerN).then(startN).then(readNext("N"))
    .then(restoreFanout(1)).then(rebuildStep(1)).then(rebuildStep(1))
    .expect(not(client("N").reading) and heartbeatEnabled("N"))
    .then(heartbeat("N")).then(readNext("N"))
    .expect(not(client("N").reading) and client("N").rseq == 4)

  run firstWatermarkUsesCurrentEarlierPositionTest = initProfile("notificationsRestore")
    .then(tick).then(registerN).then(heartbeat("O")).then(readNext("O"))
    .then(startN).then(copyStep(1)).then(commitStep(1)).then(readNext("N")).then(readNext("N"))
    .expect(client("O").accAt == 1 and client("N").accAt == 1 and activated("N"))
    .then(restoreNotifications(3, false)).then(rebuildStep(1)).then(rebuildStep(1))
    .then(readNext("N")).then(readNext("N"))
    .expect(client("N").rseq == 0 and client("N").accAt == 1 and not(client("N").gapFlag))

  run firstWatermarkKeepsOriginalCaptureTest = initProfile("notificationsRestore")
    .then(registerN).then(tick).then(heartbeat("O")).then(readNext("O"))
    .expect(client("O").accAt == 1 and client("N").regAt == 0 and firstWatermark("N", 3) == 0)

  run firstWatermarkRejectsEarlierIdentityTest = initProfile("restore")
    .then(restore(0, 2)).then(registerN)
    .expect(client("N").sid == 2 and client("N").regAt == 0 and client("O").sid == 1 and
      client("N").accAt == -1 and firstWatermark("N", 3) == -1)

  run preactivationOwnCopyAdvancesFloorTest = initProfile("restore")
    .then(registerN).then(copyStep(1)).then(commitStep(1)).then(startN)
    .then(publish(msg("D"))).then(copyStep(1)).then(commitStep(1))
    .then(restore(5, 3)).then(rebuildStep(1)).then(rebuildStep(1))
    .then(readNext("N"))
    .expect(client("N").restoredThrough == 5 and itemAt(3).ctx == "N" and itemAt(3).kind == "register" and
      itemAt(5).ctx == "N" and itemAt(5).kind == "copy" and actPoint("N") == 10 and
      itemAt(10).ctx == "N" and itemAt(10).kind == "register" and itemAt(11).ctx == "N" and itemAt(11).kind == "rebuild_complete")
    .then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .expect(client("N").rseq == 3 and client("N").mseq == 0 and not(activated("N")))
    .then(readNext("N"))
    .expect(client("N").rseq == 4 and client("N").mseq == 0 and not(activated("N")))
    .then(readNext("N"))
    .expect(client("N").rseq == 5 and client("N").mseq == 5 and client("N").srcSeq == 4 and not(activated("N")))
    .then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .expect(client("N").rseq == 10 and client("N").mseq == 10 and activated("N"))
    .then(readNext("N"))
    .expect(client("N").rseq == 11 and client("N").mseq == 11 and activated("N"))
}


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
  invariant markerBeforeCompletion = markerBeforeCompletionHolds
  invariant mailboxSeqKept = mailboxSeqKeptHolds
  observation deliveredSeen = settledWith("delivered")
  observation retentionGapSeen = settledWith("retention")
  observation storeLossGapSeen = settledWith("store_loss")
}

module restoreStreamsDirectRegisteredK0Row {
  import promise.*

  action init = initProfile("restoreStreamsDirectRegisteredK0")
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
  invariant markerBeforeCompletion = markerBeforeCompletionHolds
  invariant mailboxSeqKept = mailboxSeqKeptHolds
  observation deliveredSeen = settledWith("delivered")
  observation retentionGapSeen = settledWith("retention")
  observation storeLossGapSeen = settledWith("store_loss")
}

module restoreStreamsDirectRegisteredK1Row {
  import promise.*

  action init = initProfile("restoreStreamsDirectRegisteredK1")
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
  invariant markerBeforeCompletion = markerBeforeCompletionHolds
  invariant mailboxSeqKept = mailboxSeqKeptHolds
  observation deliveredSeen = settledWith("delivered")
  observation retentionGapSeen = settledWith("retention")
  observation storeLossGapSeen = settledWith("store_loss")
}

module restoreStreamsDirectRegisteredK2Row {
  import promise.*

  action init = initProfile("restoreStreamsDirectRegisteredK2")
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
  invariant markerBeforeCompletion = markerBeforeCompletionHolds
  invariant mailboxSeqKept = mailboxSeqKeptHolds
  observation deliveredSeen = settledWith("delivered")
  observation retentionGapSeen = settledWith("retention")
  observation storeLossGapSeen = settledWith("store_loss")
}

module restoreStreamsDirectRegisteredK3UpRow {
  import promise.*

  action init = initProfile("restoreStreamsDirectRegisteredK3Up")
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
  invariant markerBeforeCompletion = markerBeforeCompletionHolds
  invariant mailboxSeqKept = mailboxSeqKeptHolds
  observation deliveredSeen = settledWith("delivered")
  observation retentionGapSeen = settledWith("retention")
  observation storeLossGapSeen = settledWith("store_loss")
}

module restoreStreamsTopicUnregisteredRow {
  import promise.*

  action init = initProfile("restoreStreamsTopicUnregistered")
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
  invariant markerBeforeCompletion = markerBeforeCompletionHolds
  invariant mailboxSeqKept = mailboxSeqKeptHolds
  observation deliveredSeen = settledWith("delivered")
  observation retentionGapSeen = settledWith("retention")
  observation storeLossGapSeen = settledWith("store_loss")
}

module restoreStreamsTopicRegisteredRow {
  import promise.*

  action init = initProfile("restoreStreamsTopicRegistered")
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
  invariant markerBeforeCompletion = markerBeforeCompletionHolds
  invariant mailboxSeqKept = mailboxSeqKeptHolds
  observation deliveredSeen = settledWith("delivered")
  observation retentionGapSeen = settledWith("retention")
  observation storeLossGapSeen = settledWith("store_loss")
}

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
  invariant markerBeforeCompletion = markerBeforeCompletionHolds
  invariant mailboxSeqKept = mailboxSeqKeptHolds
  observation deliveredSeen = settledWith("delivered")
  observation retentionGapSeen = settledWith("retention")
}

module notificationsRestoreDirectUnregisteredRow {
  import promise.*

  action init = initProfile("notificationsRestoreDirectUnregistered")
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
  invariant markerBeforeCompletion = markerBeforeCompletionHolds
  invariant mailboxSeqKept = mailboxSeqKeptHolds
  observation deliveredSeen = settledWith("delivered")
  observation retentionGapSeen = settledWith("retention")
  observation storeLossGapSeen = settledWith("store_loss")
}

module notificationsRestoreDirectRegisteredTickUnspentRow {
  import promise.*

  action init = initProfile("notificationsRestoreDirectRegisteredTickUnspent")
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
  invariant markerBeforeCompletion = markerBeforeCompletionHolds
  invariant mailboxSeqKept = mailboxSeqKeptHolds
  observation deliveredSeen = settledWith("delivered")
  observation retentionGapSeen = settledWith("retention")
  observation storeLossGapSeen = settledWith("store_loss")
}

module notificationsRestoreDirectRegisteredTickSpentRow {
  import promise.*

  action init = initProfile("notificationsRestoreDirectRegisteredTickSpent")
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
  invariant markerBeforeCompletion = markerBeforeCompletionHolds
  invariant mailboxSeqKept = mailboxSeqKeptHolds
  observation deliveredSeen = settledWith("delivered")
  observation retentionGapSeen = settledWith("retention")
  observation storeLossGapSeen = settledWith("store_loss")
}

module notificationsRestoreTopicUnregisteredRow {
  import promise.*

  action init = initProfile("notificationsRestoreTopicUnregistered")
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
  invariant markerBeforeCompletion = markerBeforeCompletionHolds
  invariant mailboxSeqKept = mailboxSeqKeptHolds
  observation deliveredSeen = settledWith("delivered")
  observation retentionGapSeen = settledWith("retention")
  observation storeLossGapSeen = settledWith("store_loss")
}

module notificationsRestoreTopicRegisteredTickUnspentRow {
  import promise.*

  action init = initProfile("notificationsRestoreTopicRegisteredTickUnspent")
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
  invariant markerBeforeCompletion = markerBeforeCompletionHolds
  invariant mailboxSeqKept = mailboxSeqKeptHolds
  observation deliveredSeen = settledWith("delivered")
  observation retentionGapSeen = settledWith("retention")
  observation storeLossGapSeen = settledWith("store_loss")
}

module notificationsRestoreTopicRegisteredTickSpentRow {
  import promise.*

  action init = initProfile("notificationsRestoreTopicRegisteredTickSpent")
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
  invariant markerBeforeCompletion = markerBeforeCompletionHolds
  invariant mailboxSeqKept = mailboxSeqKeptHolds
  observation deliveredSeen = settledWith("delivered")
  observation retentionGapSeen = settledWith("retention")
  observation storeLossGapSeen = settledWith("store_loss")
}

module restartRestoreDirectKeptUnregisteredRow {
  import promise.*

  action init = initProfile("restartRestoreDirectKeptUnregistered")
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
  invariant markerBeforeCompletion = markerBeforeCompletionHolds
  invariant mailboxSeqKept = mailboxSeqKeptHolds
  observation deliveredSeen = settledWith("delivered")
  observation retentionGapSeen = settledWith("retention")
}

module restartRestoreDirectKeptRegisteredRow {
  import promise.*

  action init = initProfile("restartRestoreDirectKeptRegistered")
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
  invariant markerBeforeCompletion = markerBeforeCompletionHolds
  invariant mailboxSeqKept = mailboxSeqKeptHolds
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
  invariant markerBeforeCompletion = markerBeforeCompletionHolds
  invariant mailboxSeqKept = mailboxSeqKeptHolds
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
  invariant markerBeforeCompletion = markerBeforeCompletionHolds
  invariant mailboxSeqKept = mailboxSeqKeptHolds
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
  invariant markerBeforeCompletion = markerBeforeCompletionHolds
  invariant mailboxSeqKept = mailboxSeqKeptHolds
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
  invariant markerBeforeCompletion = markerBeforeCompletionHolds
  invariant mailboxSeqKept = mailboxSeqKeptHolds
  observation deliveredSeen = settledWith("delivered")
  observation retentionGapSeen = settledWith("retention")
  observation storeLossGapSeen = settledWith("store_loss")
}

module restartRestoreDirectOlderRegisteredCopyKeptK2Row {
  import promise.*

  action init = initProfile("restartRestoreDirectOlderRegisteredCopyKeptK2")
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
  invariant markerBeforeCompletion = markerBeforeCompletionHolds
  invariant mailboxSeqKept = mailboxSeqKeptHolds
  observation deliveredSeen = settledWith("delivered")
  observation retentionGapSeen = settledWith("retention")
  observation storeLossGapSeen = settledWith("store_loss")
}

module restartRestoreDirectOlderRegisteredCopyKeptK3UpRow {
  import promise.*

  action init = initProfile("restartRestoreDirectOlderRegisteredCopyKeptK3Up")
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
  invariant markerBeforeCompletion = markerBeforeCompletionHolds
  invariant mailboxSeqKept = mailboxSeqKeptHolds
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
  invariant markerBeforeCompletion = markerBeforeCompletionHolds
  invariant mailboxSeqKept = mailboxSeqKeptHolds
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
  invariant markerBeforeCompletion = markerBeforeCompletionHolds
  invariant mailboxSeqKept = mailboxSeqKeptHolds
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
  invariant markerBeforeCompletion = markerBeforeCompletionHolds
  invariant mailboxSeqKept = mailboxSeqKeptHolds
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
  invariant markerBeforeCompletion = markerBeforeCompletionHolds
  invariant mailboxSeqKept = mailboxSeqKeptHolds
  observation deliveredSeen = settledWith("delivered")
  observation retentionGapSeen = settledWith("retention")
  observation storeLossGapSeen = settledWith("store_loss")
}

module restartFanoutRestoreDirectUnregisteredRow {
  import promise.*

  action init = initProfile("restartFanoutRestoreDirectUnregistered")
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
  invariant markerBeforeCompletion = markerBeforeCompletionHolds
  invariant mailboxSeqKept = mailboxSeqKeptHolds
  observation deliveredSeen = settledWith("delivered")
  observation retentionGapSeen = settledWith("retention")
}

module restartFanoutRestoreDirectRegisteredTickUnspentRow {
  import promise.*

  action init = initProfile("restartFanoutRestoreDirectRegisteredTickUnspent")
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
  invariant markerBeforeCompletion = markerBeforeCompletionHolds
  invariant mailboxSeqKept = mailboxSeqKeptHolds
  observation deliveredSeen = settledWith("delivered")
  observation retentionGapSeen = settledWith("retention")
}

module restartFanoutRestoreDirectRegisteredTickSpentRow {
  import promise.*

  action init = initProfile("restartFanoutRestoreDirectRegisteredTickSpent")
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
  invariant markerBeforeCompletion = markerBeforeCompletionHolds
  invariant mailboxSeqKept = mailboxSeqKeptHolds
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
  invariant markerBeforeCompletion = markerBeforeCompletionHolds
  invariant mailboxSeqKept = mailboxSeqKeptHolds
  observation deliveredSeen = settledWith("delivered")
  observation retentionGapSeen = settledWith("retention")
}

module restoreStreamsAgainTickUnspentRow {
  import promise.*

  action init = initProfile("restoreStreamsAgainTickUnspent")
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
  invariant markerBeforeCompletion = markerBeforeCompletionHolds
  invariant mailboxSeqKept = mailboxSeqKeptHolds
  observation deliveredSeen = settledWith("delivered")
  observation retentionGapSeen = settledWith("retention")
  observation storeLossGapSeen = settledWith("store_loss")
}

module restoreStreamsAgainTickSpentRow {
  import promise.*

  action init = initProfile("restoreStreamsAgainTickSpent")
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
  invariant markerBeforeCompletion = markerBeforeCompletionHolds
  invariant mailboxSeqKept = mailboxSeqKeptHolds
  observation deliveredSeen = settledWith("delivered")
  observation retentionGapSeen = settledWith("retention")
  observation storeLossGapSeen = settledWith("store_loss")
}

module restoreStreamsAgainTickUnspentK0Row {
  import promise.*

  action init = initProfile("restoreStreamsAgainTickUnspentK0")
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
  invariant markerBeforeCompletion = markerBeforeCompletionHolds
  invariant mailboxSeqKept = mailboxSeqKeptHolds
  observation deliveredSeen = settledWith("delivered")
  observation retentionGapSeen = settledWith("retention")
  observation storeLossGapSeen = settledWith("store_loss")
}

module restoreStreamsAgainTickUnspentK1Row {
  import promise.*

  action init = initProfile("restoreStreamsAgainTickUnspentK1")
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
  invariant markerBeforeCompletion = markerBeforeCompletionHolds
  invariant mailboxSeqKept = mailboxSeqKeptHolds
  observation deliveredSeen = settledWith("delivered")
  observation retentionGapSeen = settledWith("retention")
  observation storeLossGapSeen = settledWith("store_loss")
}

module restoreStreamsAgainTickUnspentK2Row {
  import promise.*

  action init = initProfile("restoreStreamsAgainTickUnspentK2")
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
  invariant markerBeforeCompletion = markerBeforeCompletionHolds
  invariant mailboxSeqKept = mailboxSeqKeptHolds
  observation deliveredSeen = settledWith("delivered")
  observation retentionGapSeen = settledWith("retention")
  observation storeLossGapSeen = settledWith("store_loss")
}

module restoreStreamsAgainTickUnspentK3UpRow {
  import promise.*

  action init = initProfile("restoreStreamsAgainTickUnspentK3Up")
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
  invariant markerBeforeCompletion = markerBeforeCompletionHolds
  invariant mailboxSeqKept = mailboxSeqKeptHolds
  observation deliveredSeen = settledWith("delivered")
  observation retentionGapSeen = settledWith("retention")
  observation storeLossGapSeen = settledWith("store_loss")
}

module restoreStreamsAgainTickSpentK0Row {
  import promise.*

  action init = initProfile("restoreStreamsAgainTickSpentK0")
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
  invariant markerBeforeCompletion = markerBeforeCompletionHolds
  invariant mailboxSeqKept = mailboxSeqKeptHolds
  observation deliveredSeen = settledWith("delivered")
  observation retentionGapSeen = settledWith("retention")
  observation storeLossGapSeen = settledWith("store_loss")
}

module restoreStreamsAgainTickSpentK1Row {
  import promise.*

  action init = initProfile("restoreStreamsAgainTickSpentK1")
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
  invariant markerBeforeCompletion = markerBeforeCompletionHolds
  invariant mailboxSeqKept = mailboxSeqKeptHolds
  observation deliveredSeen = settledWith("delivered")
  observation retentionGapSeen = settledWith("retention")
  observation storeLossGapSeen = settledWith("store_loss")
}

module restoreStreamsAgainTickSpentK2Row {
  import promise.*

  action init = initProfile("restoreStreamsAgainTickSpentK2")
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
  invariant markerBeforeCompletion = markerBeforeCompletionHolds
  invariant mailboxSeqKept = mailboxSeqKeptHolds
  observation deliveredSeen = settledWith("delivered")
  observation retentionGapSeen = settledWith("retention")
  observation storeLossGapSeen = settledWith("store_loss")
}

module restoreStreamsAgainTickSpentK3UpRow {
  import promise.*

  action init = initProfile("restoreStreamsAgainTickSpentK3Up")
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
  invariant markerBeforeCompletion = markerBeforeCompletionHolds
  invariant mailboxSeqKept = mailboxSeqKeptHolds
  observation deliveredSeen = settledWith("delivered")
  observation retentionGapSeen = settledWith("retention")
  observation storeLossGapSeen = settledWith("store_loss")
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

module notificationsRelandedTrace {
  import promise.*
  action init = initProfile("notificationsRestore")
  action step = traceStep(settled and client("N").st == "up" and everything.exists(i => src(i).lost and src(i).kind == "register"))
}

module notificationsAgainTrace {
  import promise.*
  var againSeen: bool
  action init = all { initProfile("notificationsRestore"), againSeen' = false }
  action step = all {
    traceStep(againSeen and settled),
    againSeen' = (againSeen or CONTEXTS.exists(c => client(c).rseq == 0 and client(c).floor > 0)),
  }
}
