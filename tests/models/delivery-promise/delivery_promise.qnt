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
  // Each run starts from one profile: its contexts, its starting state and the environment
  // events it may take (README.md, "Profiles").
  pure val PROFILES = Set("window", "takeover", "move", "restore", "restartRestore", "restartFanoutRestore", "authority", "absence")
  pure val NEVER = 1000
  // The restored_through of a mailbox stream identity that no restore created: catch-up's tail
  // answer names none for it.
  pure val NO_RESTORE = -1

  // ------------------------------------------------------------------ state

  // One record of ENVOY_NOTIFICATIONS at a source position, its list index plus one.
  // kind "msg" carries topic; "follow" ctx and topic; "register" ctx and its accepted topics;
  // "retire" ctx and the position of the context record its writer read (named); "pass" is a
  // repository-authority pass record, ok when it names project P as read. term is the fan-out
  // term that wrote it under the copy fence, 0 for a record the catch-up service stores.
  // at is the retention-clock epoch it was stored in. lost marks a record a restore of the stream
  // lost: it keeps its position, which names the publication, and no reader finds it.
  type Src = { kind: str, ctx: str, topic: str, topics: Set[str], named: int, ok: bool, term: int, at: int, lost: bool }
  // One message of ENVOY_MAILBOXES at a mailbox sequence, its list index plus one: a "copy" of
  // the source at src, or a marker: "register" (the registration record at src),
  // "repository_withheld" (the withheld source at src), "stream_replaced" (cover holds the
  // unhandled sources whose record a restore lost together with every copy of them in its
  // session's mailboxes) or "rebuild_complete" (the rebuild after a restore passed the restore
  // boundary). term is the fan-out term that wrote it under the mailbox fence; at is the epoch it
  // was stored in.
  type Item = { ctx: str, kind: str, src: int, cover: Set[int], term: int, at: int, expired: bool }
  // ENVOY_MAILBOXES under its identity sid. restoredThrough is the restored_through of the
  // restore that created sid, from its recovery record: the restored stream's last sequence, so
  // each message at or below it is one the restore kept. It is NO_RESTORE for an identity that
  // no restore created.
  type Mailboxes = { sid: int, restoredThrough: int, items: List[Item] }
  // A fan-out process of one owner term. role: "idle", "acquiring", "active" (in its own
  // belief) or "stopped" after a refused write. It handles the record at cur in two steps:
  // "copy", then "commit" with the acknowledgement. applied holds the context and authority
  // records it applied; orev is the owner-key revision its state batches are conditional on.
  type Proc = { role: str, cur: int, step: str, applied: Set[int], orev: int }
  // A fence: the term it holds and the stream length when that term installed it.
  type Fence = { term: int, at: int }
  type OwnerKey = { term: int, phase: str, rev: int }
  type Checkpoint = { seq: int, applied: Set[int], term: int, rev: int }
  // The envoy_fanout owner key and checkpoint (one KV stream, revisions from kvRev), both
  // fences, the processes, the source acknowledgement floor, and copied: the sources whose copy
  // step completed, which only ackAfterDurable reads, as it reads cpBefore: the checkpoint seq
  // before a restore of envoy_fanout returned it to an older one, 0 when none. After a restore,
  // rebuildAt is the next source the rebuild copies again and rebuildTo the restore boundary;
  // rebuildTo is 0 when no rebuild runs.
  type Fanout = {
    owner: OwnerKey, cp: Checkpoint, kvRev: int, copyFence: Fence, mboxFence: Fence,
    procs: int -> Proc, acked: int, copied: Set[int], cpBefore: int, rebuildAt: int, rebuildTo: int,
  }
  // A context's client and its position record. st: "idle" (not started), "up", "waiting" (its
  // host handler waits), "stopped" (handler stopped by a change of scope) or "off" (session
  // away). sid, mseq, rseq, reg and srcSeq are mailbox_stream_id, mailbox_seq, read_seq, the
  // registration in force's record position and source_seq. restoredThrough is the
  // restored_through that catch-up's tail answer named with sid. reading is a catch-up read in
  // progress, which reports a retention gap when gapFlag. accAt is the epoch of its retention
  // watermark. live holds the mailbox sequences of buffered live frames.
  type Client = {
    st: str, sid: int, restoredThrough: int, mseq: int, rseq: int, reg: int, srcSeq: int,
    reading: bool, gapFlag: bool, accAt: int, offAt: int, live: List[int],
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

  pure val NO_SRC: Src = { kind: "", ctx: "", topic: "", topics: Set(), named: 0, ok: false, term: 0, at: 0, lost: false }
  pure def msg(topic: str): Src = { ...NO_SRC, kind: "msg", topic: topic }
  pure def follow(c: str, topic: str): Src = { ...NO_SRC, kind: "follow", ctx: c, topic: topic }
  pure def newItem(c: str, kind: str, i: int, cover: Set[int], term: int, at: int): Item =
    { ctx: c, kind: kind, src: i, cover: cover, term: term, at: at, expired: false }
  pure def max2(a: int, b: int): int = if (a > b) a else b
  pure def min2(a: int, b: int): int = if (a < b) a else b
  pure def markGap(f: (str, int) -> str, s: str, srcs: Set[int], kind: str): (str, int) -> str =
    srcs.fold(f, (g, i) => if (g.keys().contains((s, i))) g else g.put((s, i), kind))

  pure val IDLE: Client = {
    st: "idle", sid: 1, restoredThrough: NO_RESTORE, mseq: 0, rseq: 0, reg: 0, srcSeq: 0,
    reading: false, gapFlag: false, accAt: 0, offAt: 0, live: [],
  }
  pure val UP: Client = { ...IDLE, st: "up" }
  pure val START_PROCS: int -> Proc = Map(
    1 -> { role: "active", cur: 1, step: "copy", applied: Set(), orev: 1 },
    2 -> { role: "idle", cur: 0, step: "copy", applied: Set(), orev: 0 },
  )
  pure val START_FANOUT: Fanout = {
    owner: { term: 1, phase: "active", rev: 1 }, cp: { seq: 0, applied: Set(), term: 1, rev: 0 }, kvRev: 1,
    copyFence: { term: 1, at: 0 }, mboxFence: { term: 1, at: 0 },
    procs: START_PROCS, acked: 0, copied: Set(), cpBefore: 0, rebuildAt: 0, rebuildTo: 0,
  }

  // ------------------------------------------------------------------ profiles

  // The profiles that start after O handled two direct messages under stream 1 and take one
  // restore: restore of either form, or, after a restart of the owner's process, the form the
  // restart profile names.
  pure def restoreProfile(p: str): bool = p == "restore" or p == "restartRestore" or p == "restartFanoutRestore"

  pure def initialTopics(p: str, c: str): Set[str] =
    if (p == "window") (if (c == "N") Set() else Set("A"))
    else if (p == "authority") (if (c == "R") Set("G") else Set())
    else if (c == "O") Set("A")
    else Set()

  // The records the environment can publish.
  pure def menu(p: str): Set[Src] =
    if (p == "window") Set(msg("A"))
    else if (p == "takeover") Set(follow("O", "B"), msg("B"))
    else if (p == "move") Set(msg("A"), msg("B"))
    else if (restoreProfile(p)) Set(msg("D"))
    else if (p == "authority") Set(msg("G"))
    else Set(msg("A"))

  // How many times the environment can take each kind of event.
  pure def budgetsOf(p: str): str -> int =
    if (p == "window") Map("publish" -> 2, "lose" -> 1, "stall" -> 1)
    else if (p == "takeover") Map("publish" -> 2, "takeover" -> 1, "pass" -> 1)
    else if (p == "move") Map("publish" -> 2, "register" -> 1, "retire" -> 1)
    else if (p == "restore") Map("publish" -> 1, "register" -> 1, "restore" -> 1)
    else if (restoreProfile(p)) Map("publish" -> 1, "register" -> 1, "restart" -> 1, "restore" -> 1)
    else if (p == "authority") Map("publish" -> 2, "tick" -> 1, "pass" -> 1)
    else Map("publish" -> 2, "off" -> 1, "tick" -> 1, "expire" -> 1, "retire" -> 1)

  action initProfile(p: str): bool = all {
    PROFILES.contains(p),
    env' = { profile: p, now: 0, budget: budgetsOf(p) },
    stream' = if (restoreProfile(p)) [msg("D"), msg("D")] else [],
    mailbox' = {
      sid: 1,
      restoredThrough: NO_RESTORE,
      items: if (restoreProfile(p)) [newItem("O", "copy", 1, Set(), 1, 0), newItem("O", "copy", 2, Set(), 1, 0)] else [],
    },
    fanout' = if (restoreProfile(p)) {
      ...START_FANOUT,
      cp: { seq: 2, applied: Set(), term: 1, rev: 3 }, kvRev: 3, acked: 2, copied: Set(1, 2),
      procs: START_PROCS.set(1, { ...START_PROCS.get(1), cur: 3 }),
    } else START_FANOUT,
    clients' = CONTEXTS.mapBy(c =>
      if (restoreProfile(p) and c == "O") { ...UP, mseq: 2, rseq: 2, srcSeq: 2 }
      else if (initialTopics(p, c) != Set()) UP
      else IDLE),
    fate' = if (restoreProfile(p)) Map(("s1", 1) -> "delivered", ("s1", 2) -> "delivered") else Map(),
  }

  // ------------------------------------------------------------------ reads

  def profile: str = env.profile
  def now: int = env.now
  def src(i: int): Src = stream[i - 1]
  def items: List[Item] = mailbox.items
  def itemAt(q: int): Item = mailbox.items[q - 1]
  def proc(t: int): Proc = fanout.procs.get(t)
  def client(c: str): Client = clients.get(c)
  def allowed(k: str): bool = env.budget.keys().contains(k) and env.budget.get(k) > 0
  def spend(k: str): Env = { ...env, budget: env.budget.set(k, env.budget.get(k) - 1) }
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

  // P's freshness for the repository source at i: a pass naming P as read in the source's epoch
  // before it; else, when no pass at all is in that epoch before it, the first pass after it.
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

  // A pass is required while a repository source waits for one.
  def passRequired: bool = everything.exists(i => held(i))

  // ------------------------------------------------------------------ fan-out

  def recipient(p: Proc, c: str, i: int): bool = registeredIn(p.applied, c, i) and acceptsMsg(p.applied, c, i)

  // The mailbox messages fan-out writes for the record at i, before the copy-id check drops one
  // the mailbox stream already holds. A lost record gives none: fan-out cannot read it.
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

  def stored(w: Item): bool = items.indices().exists(a => items[a].ctx == w.ctx and items[a].kind == w.kind and items[a].src == w.src)

  // Whether the mailbox message at list index b repeats an earlier message of its mailbox: the
  // same kind for the same source, which a rebuild can store once more.
  def isRepeat(b: int): bool =
    items.indices().exists(a => a < b and items[a].ctx == items[b].ctx and items[a].kind == items[b].kind and items[a].src == items[b].src)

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

  // New records wait while a rebuild runs, so each mailbox keeps source order.
  def copyEnabled(t: int): bool =
    proc(t).role == "active" and proc(t).step == "copy" and proc(t).cur <= stream.length() and
    fanout.rebuildTo == 0 and not(held(proc(t).cur))

  // Copies, and markers, under the mailbox fence; a refused write stops the process.
  action copyStep(t: int): bool =
    val p = proc(t)
    val ws = writesFor(t, p.cur).select(w => not(stored(w)))
    val out = appendItems(ws)
    all {
      copyEnabled(t),
      if (ws.length() > 0 and fanout.mboxFence.term != t) all {
        fanout' = setProc(t, { ...p, role: "stopped" }),
        mailbox' = mailbox,
        clients' = clients,
      } else all {
        fanout' = {
          ...setProc(t, { ...p, step: "commit", applied: if (isContextRecord(src(p.cur)) or src(p.cur).kind == "pass") p.applied.union(Set(p.cur)) else p.applied }),
          copied: fanout.copied.union(Set(p.cur)),
        },
        mailbox' = { ...mailbox, items: out._1 },
        clients' = out._2,
      },
      env' = env, stream' = stream, fate' = fate,
    }

  def commitEnabled(t: int): bool = proc(t).role == "active" and proc(t).step == "commit"

  // The state batch with the checkpoint, conditional on the owner key's revision, then the
  // source acknowledgement, which so never passes the process's last accepted checkpoint.
  action commitStep(t: int): bool =
    val p = proc(t)
    all {
      commitEnabled(t),
      fanout' = if (fanout.owner.rev == p.orev) {
        ...setProc(t, { ...p, cur: p.cur + 1, step: "copy" }),
        cp: { seq: p.cur, applied: p.applied, term: t, rev: fanout.kvRev + 1 },
        kvRev: fanout.kvRev + 1,
        acked: max2(fanout.acked, p.cur),
      } else setProc(t, { ...p, role: "stopped" }),
      env' = env, stream' = stream, mailbox' = mailbox, clients' = clients, fate' = fate,
    }

  def acquireEnabled(t: int): bool =
    proc(t).role == "acquiring" and (
      fanout.copyFence.term < t or fanout.mboxFence.term < t or fanout.owner.rev == proc(t).orev)

  // Acquisition after the owner key's compare-and-set: both fences, in either order, then the
  // owner key active and recovery from the checkpoint.
  action installCopyFence(t: int): bool = all {
    proc(t).role == "acquiring", fanout.copyFence.term < t,
    fanout' = { ...fanout, copyFence: { term: t, at: stream.length() } },
    env' = env, stream' = stream, mailbox' = mailbox, clients' = clients, fate' = fate,
  }

  action installMailboxFence(t: int): bool = all {
    proc(t).role == "acquiring", fanout.mboxFence.term < t,
    fanout' = { ...fanout, mboxFence: { term: t, at: items.length() } },
    env' = env, stream' = stream, mailbox' = mailbox, clients' = clients, fate' = fate,
  }

  action activate(t: int): bool = all {
    proc(t).role == "acquiring", fanout.copyFence.term == t, fanout.mboxFence.term == t, fanout.owner.rev == proc(t).orev,
    fanout' = {
      ...setProc(t, { role: "active", cur: fanout.cp.seq + 1, step: "copy", applied: fanout.cp.applied, orev: fanout.kvRev + 1 }),
      owner: { term: t, phase: "active", rev: fanout.kvRev + 1 },
      kvRev: fanout.kvRev + 1,
    },
    env' = env, stream' = stream, mailbox' = mailbox, clients' = clients, fate' = fate,
  }

  action acquireStep(t: int): bool = any { installCopyFence(t), installMailboxFence(t), activate(t) }

  def rebuildEnabled(t: int): bool = proc(t).role == "active" and fanout.rebuildTo > 0

  // The records a process has passed: those before cur, and cur too once its copy step ran.
  def boundary(p: Proc): int = if (p.step == "commit") p.cur + 1 else p.cur

  // The process after the rebuild passed the record at i: that record applied, and cur past it
  // where the process starts again at the rebuild's position after a restore of envoy_fanout.
  def rebuilt(p: Proc, i: int): Proc = {
    ...p,
    cur: if (p.step == "copy" and p.cur == i) i + 1 else p.cur,
    applied: if (isContextRecord(src(i)) or src(i).kind == "pass") p.applied.union(Set(i)) else p.applied,
  }

  // One step of the rebuild after a restore, under the mailbox fence: the copies and markers of
  // the source at rebuildAt, or, once rebuildAt reaches the restore boundary, a rebuild_complete
  // marker in each registered mailbox. The rebuild writes no registration marker again, so after
  // a restore of ENVOY_MAILBOXES a context whose registration fan-out applied before the restore
  // activates at rebuild_complete, whether the restore kept its marker or lost it. The duplicate
  // window does not hold across a restore, so a copy the mailbox stream holds is stored once
  // more, a repeat.
  action rebuildStep(t: int): bool =
    val p = proc(t)
    val at = fanout.rebuildAt
    val ws = if (at < fanout.rebuildTo) writesFor(t, at).select(w => w.kind != "register")
      else COPY_ORDER.foldl([], (acc, c) =>
        if (registeredIn(p.applied, c, fanout.rebuildTo)) acc.append(newItem(c, "rebuild_complete", 0, Set(), t, now)) else acc)
    val out = appendItems(ws)
    all {
      rebuildEnabled(t),
      if (ws.length() > 0 and fanout.mboxFence.term != t) all {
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

  // The repository-authority writer's pass record, under the copy fence.
  action writerPass(t: int, ok: bool): bool = all {
    proc(t).role == "active",
    passRequired or allowed("pass"),
    if (fanout.copyFence.term == t) all {
      stream' = stream.append({ ...NO_SRC, kind: "pass", ok: ok, term: t, at: now }),
      env' = if (passRequired) env else spend("pass"),
      fanout' = fanout,
    } else all {
      stream' = stream, env' = env,
      fanout' = setProc(t, { ...proc(t), role: "stopped" }),
    },
    mailbox' = mailbox, clients' = clients, fate' = fate,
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

  // One step of a catch-up read: a new mailbox_stream_id restarts the view at the new stream's
  // first message, and the tail answer that names it names its restored_through too; otherwise
  // the read handles the next message of the view, or ends at the tail and moves the retention
  // watermark. Expired copies the read passes get the read's retention gap.
  action readNext(c: str): bool =
    val k = client(c)
    val q = nextVisible(c)
    val upto = if (q == 0) items.length() + 1 else q
    val f = if (k.gapFlag) markGap(fate, sessionOf(c), expiredBefore(c, upto), "retention") else fate
    all {
      readEnabled(c),
      if (k.sid != mailbox.sid) all {
        clients' = clients.set(c, { ...k, sid: mailbox.sid, restoredThrough: mailbox.restoredThrough, mseq: 0, rseq: 0 }),
        fate' = fate,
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
      { ...NO_SRC, kind: "register", ctx: c, topics: topicsOf(everything, c, g), at: now },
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
  // receipt durable, and N starts reading its merged view from read_seq 0, under the current
  // mailbox_stream_id and its restored_through. N's first watermark is the older of its
  // registration's and O's, or none when O's names an old stream.
  action startN: bool =
    val o = client("O")
    val acc = if (o.sid == mailbox.sid) min2(now, o.accAt) else -1
    all {
      startNEnabled,
      clients' = clients
        .set("O", { ...o, st: "stopped", reading: false, live: [] })
        .set("N", { ...UP, sid: mailbox.sid, restoredThrough: mailbox.restoredThrough, reg: registrationOf("N"), reading: true, gapFlag: now > acc, accAt: acc }),
      env' = env, stream' = stream, mailbox' = mailbox, fanout' = fanout, fate' = fate,
    }

  // ------------------------------------------------------------------ environment

  action publish(e: Src): bool = all {
    allowed("publish"), menu(profile).contains(e),
    stream' = stream.append({ ...e, at: now }),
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
    fanout' = {
      ...setProc(2, { ...proc(2), role: "acquiring", orev: fanout.kvRev + 1 }),
      owner: { term: 2, phase: "acquiring", rev: fanout.kvRev + 1 },
      kvRev: fanout.kvRev + 1,
    },
    env' = spend("takeover"), stream' = stream, mailbox' = mailbox, clients' = clients, fate' = fate,
  }

  // The owner's process restarts while ENVOY_MAILBOXES, ENVOY_NOTIFICATIONS and envoy_fanout stay
  // as they are, and keeps the owner key. It knows no position beyond its checkpoint, so it goes
  // on from there with the checkpoint's context and follow state: it handles again each source it
  // had passed after the checkpoint, the copy-id check dropping each copy the mailbox stream holds,
  // and a later restore rebuilds only up to the checkpoint, leaving those sources to normal copying
  // after rebuild_complete. It restarts only where it had passed a source after the checkpoint:
  // anywhere else its position and state are the checkpoint's, and a restart changes nothing.
  action restartOwner: bool =
    val t = fanout.owner.term
    all {
      allowed("restart"), proc(t).role == "active", boundary(proc(t)) > fanout.cp.seq + 1,
      fanout' = setProc(t, { ...proc(t), cur: fanout.cp.seq + 1, step: "copy", applied: fanout.cp.applied }),
      env' = spend("restart"), stream' = stream, mailbox' = mailbox, clients' = clients, fate' = fate,
    }

  // Step 1 of a change of scope: the library registers N, wider than O.
  action registerN: bool = all {
    allowed("register"),
    stream' = stream.append({ ...NO_SRC, kind: "register", ctx: "N", topics: Set("A", "B"), at: now }),
    env' = spend("register"), mailbox' = mailbox, fanout' = fanout, clients' = clients, fate' = fate,
  }

  // Step 4: the library retires O on O's connection.
  action retireO: bool = all {
    allowed("retire"), profile == "move", client("O").st == "stopped",
    stream' = stream.append({ ...NO_SRC, kind: "retire", ctx: "O", named: inForce(everything, "O", stream.length() + 1)._2, at: now }),
    env' = spend("retire"), mailbox' = mailbox, fanout' = fanout, clients' = clients, fate' = fate,
  }

  // The partition owner's absence retirement of a context whose session has been away for the
  // retention period, under the copy fence. It names the context record its writer read.
  action absenceRetire(t: int, c: str, named: int): bool = all {
    allowed("retire"), profile == "absence", proc(t).role == "active",
    client(c).st == "off", now > client(c).offAt,
    // TLC expands every disjunct of an action, also after an earlier one holds, so this guard reads
    // src(named) only behind an if, never as the second operand of an or.
    if (named == 0) true else (named <= stream.length() and src(named).ctx == c and isContextRecord(src(named))),
    if (fanout.copyFence.term == t) all {
      stream' = stream.append({ ...NO_SRC, kind: "retire", ctx: c, named: named, term: t, at: now }),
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

  // The newest source whose copy or source marker a mailbox stream holds. One partition writes
  // every copy in source order, so the stream holds every copy of each older source, and a
  // rebuild from this source misses none; 1 where it holds none.
  def rebuildFrom(kept: List[Item]): int = kept.foldl(1, (m, w) => max2(m, w.src))

  def lastContextRecord: int = everything.fold(0, (m, i) => if (isContextRecord(src(i))) max2(m, i) else m)

  // Whether the profile allows a restore of the form, "streams" or "fanout", now: within its
  // budget, and in a restart profile only after the restart and only in the form it names.
  def restoreAllowed(form: str): bool =
    allowed("restore") and not(allowed("restart")) and
    (if (profile == "restartRestore") form == "streams" else if (profile == "restartFanoutRestore") form == "fanout" else true)

  // ENVOY_MAILBOXES is restored from a snapshot of its first k messages under a new
  // mailbox_stream_id, whose next messages reuse the lost sequences, and whose recovery record
  // names k as restored_through; ENVOY_NOTIFICATIONS is restored from a snapshot of its first j
  // records, which loses the later ones; j is at or after the last context record (README.md,
  // "What it leaves out"). Fan-out stores a stream_replaced marker in each registered mailbox
  // before any later copy, covering the unhandled sources whose record is lost and of which no
  // mailbox of that session keeps a copy: a context reads a copy kept in another mailbox of its
  // session through its merged view, which it leaves only at an activation point above
  // restored_through, so the loss of its own copy is no store loss. Fan-out rebuilds from the
  // newest source the restored mailbox stream holds, never from its own newer checkpoint, up to
  // the source it had reached. The live frames of the old stream are discarded.
  action restore(k: int, j: int): bool =
    val t = if (proc(1).role == "active") 1 else 2
    val p = proc(t)
    val kept = items.slice(0, k)
    val markers = COPY_ORDER.foldl([], (acc, c) =>
      if (not(registeredIn(p.applied, c, boundary(p)))) acc
      else acc.append(newItem(c, "stream_replaced", 0,
        (j + 1).to(stream.length()).filter(i =>
          src(i).kind == "msg" and acceptsMsg(everything, c, i) and
          not(fate.keys().contains((sessionOf(c), i))) and
          not(kept.indices().exists(a => sessionOf(kept[a].ctx) == sessionOf(c) and kept[a].src == i))),
        t, now)))
    val cleared = CONTEXTS.mapBy(c => { ...client(c), live: [] })
    val written = markers.foldl((kept, cleared), (acc, w) =>
      (acc._1.append(w), acc._2.set(w.ctx, frame(acc._2.get(w.ctx), acc._1.length() + 1))))
    all {
      restoreAllowed("streams"), k >= 0, k <= items.length(), j >= lastContextRecord, j <= stream.length(),
      stream' = stream.foldl([], (acc, e) => acc.append(if (acc.length() < j) e else { ...e, lost: true })),
      mailbox' = { sid: mailbox.sid + 1, restoredThrough: k, items: written._1 },
      clients' = written._2,
      fanout' = { ...fanout, rebuildAt: rebuildFrom(kept), rebuildTo: boundary(p) },
      env' = spend("restore"), fate' = fate,
    }

  // envoy_fanout is restored from an older snapshot that holds the checkpoint at s and the
  // context and follow state applied by then. Its owner key is the one in force, since no profile
  // with a restore takes a takeover and a restart keeps the owner key. The restore stops the old
  // writers, and the owner's process starts again from the restored state: it rebuilds from the
  // source after s, at or before the oldest source whose copies the mailbox stream may lack, up to
  // the source it had reached, never from that newer position.
  action restoreFanout(s: int): bool =
    val t = if (proc(1).role == "active") 1 else 2
    val p = proc(t)
    val applied = fanout.cp.applied.filter(i => i <= s)
    val from = s + 1
    all {
      restoreAllowed("fanout"), p.role == "active", s >= 0, s < fanout.cp.seq,
      fanout' = {
        ...setProc(t, { ...p, cur: from, step: "copy", applied: applied }),
        cp: { ...fanout.cp, seq: s, applied: applied },
        cpBefore: fanout.cp.seq, rebuildAt: from, rebuildTo: boundary(p),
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
    nondet e = menu(profile).oneOf()
    publish(e),
    nondet c = CONTEXTS.oneOf()
    any { loseFrame(c), stall(c), goOff(c) },
    nondet named = 0.to(stream.length()).oneOf()
    absenceRetire(fanout.owner.term, "O", named),
    any { takeover, restartOwner, registerN, retireO, tick },
    nondet k = 0.to(items.length()).oneOf()
    any { nondet j = 0.to(stream.length()).oneOf() restore(k, j), expire(k) },
    nondet s = 0.to(stream.length()).oneOf()
    restoreFanout(s),
  }

  action fanoutStep: bool = nondet t = Set(1, 2).oneOf() any {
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

  // ------------------------------------------------------------------ fairness and the promise

  // Fairness: every action below is weakly fair, so a run stops only where none is enabled.
  // Environment events (publishing, frame loss, stalls, absence, takeover, restart, restore,
  // expiry, the clock, optional passes) are not; a stalled handler and an absent session come back.
  def fanoutBusy: bool =
    Set(1, 2).exists(t => copyEnabled(t) or commitEnabled(t) or acquireEnabled(t) or rebuildEnabled(t)) or passRequired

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
}

// The model the manifest checks: its initial states, its step and its properties.
module deliveryPromise {
  import promise.*

  action init = nondet p = PROFILES.oneOf() initProfile(p)
  action step = systemStep

  // Under the fairness of promise's fanoutBusy and clientBusy, each eligible message is
  // delivered or has an explicit gap: retention, store_loss, context_retired or
  // repository_withheld.
  invariant deliveredOrGap = settled implies SESSIONS.forall(s => promiseFor(s))

  // A full or stalled client window delays no other recipient: a session's promise holds once
  // fan-out and that session's own clients are done, whatever another session's client does.
  invariant othersUndelayed = SESSIONS.forall(s => quiescentFor(s) implies promiseFor(s))

  // A full client window causes no loss: no context's mailbox_seq passes a copy of its own
  // mailbox that its session neither handled nor has a gap for.
  invariant windowNoLoss = CONTEXTS.forall(c =>
    client(c).sid == mailbox.sid implies items.indices().forall(a =>
      (a < client(c).mseq and items[a].ctx == c and items[a].kind == "copy") implies
        fate.keys().contains((sessionOf(c), items[a].src))))

  // An accepted quiet follow applies after takeover: a process that believes it is active holds
  // every follow record below its position in its eligibility state.
  invariant quietFollowApplies = Set(1, 2).forall(t =>
    proc(t).role == "active" implies range(1, proc(t).cur).foldl(true, (ok, i) =>
      ok and (src(i).kind == "follow" implies proc(t).applied.contains(i))))

  // A former owner's writes are refused: the checkpoint stored after the owner key's last write
  // is the owner's, and each fan-out write in either stream carries the term of the fence in
  // force where it landed.
  invariant formerOwnerRefused = and {
    fanout.cp.rev > fanout.owner.rev implies fanout.cp.term == fanout.owner.term,
    items.indices().forall(a => items[a].term > 0 implies (
      if (a + 1 > fanout.mboxFence.at) items[a].term == fanout.mboxFence.term else items[a].term < fanout.mboxFence.term)),
    1.to(stream.length()).forall(i => src(i).term > 0 implies (
      if (i > fanout.copyFence.at) src(i).term == fanout.copyFence.term else src(i).term < fanout.copyFence.term)),
  }

  // A source is acknowledged only after its copies and its checkpoint are durable: no
  // acknowledgement passes the newest checkpoint stored, which a restore of envoy_fanout can
  // return to an older one, and each acknowledged source's copy step completed.
  invariant ackAfterDurable =
    fanout.acked <= max2(fanout.cp.seq, fanout.cpBefore) and 1.to(fanout.acked).forall(i => fanout.copied.contains(i))

  // Order: one partition writes each session's copies and source markers in source order; the
  // restore's markers name no source, and a repeat a rebuild stores is no new copy.
  invariant sourceOrder = items.indices().forall(a => items.indices().forall(b =>
    (a < b and items[a].src > 0 and items[b].src > 0 and not(isRepeat(b)) and
      sessionOf(items[a].ctx) == sessionOf(items[b].ctx)) implies items[a].src <= items[b].src))

  // Witnesses that each outcome, and the mechanisms the faults break, are reachable.
  observation deliveredSeen = settledWith("delivered")
  observation retentionGapSeen = settledWith("retention")
  observation storeLossGapSeen = settledWith("store_loss")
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
    .expect(settled and promiseFor("s1") and fate.get(("s1", 3)) == "store_loss")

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
    .expect(settled and promiseFor("s1") and fate.get(("s1", 3)) == "store_loss")

  // A restore lost D3's copy, which O had not handled, and kept its record: the rebuild from the
  // newest source the restored mailbox stream holds stores O's copy of D2 once more, a repeat,
  // copies D3 again, and O delivers it.
  run rebuiltCopyTest = initProfile("restore")
    .then(publish(msg("D"))).then(copyStep(1)).then(commitStep(1)).then(restore(2, 3))
    .then(rebuildStep(1)).then(rebuildStep(1)).then(rebuildStep(1))
    .then(readNext("O")).then(readNext("O")).then(readNext("O")).then(readNext("O"))
    .then(readNext("O")).then(readNext("O")).then(readNext("O")).then(readNext("O"))
    .expect(settled and promiseFor("s1") and fate.get(("s1", 3)) == "delivered")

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
    .expect(settled and promiseFor("s1") and fate.get(("s1", 4)) == "delivered" and activated("N"))

  // The restore comes before fan-out applies N's registration, so N's mailbox gets neither
  // stream_replaced nor rebuild_complete. Fan-out stores N's registration marker after the
  // rebuild, at sequence 6, above restored_through 2, and N activates at it.
  run markerAboveRestoreActivationTest = initProfile("restore")
    .then(registerN).then(restore(2, 3)).then(rebuildStep(1)).then(rebuildStep(1))
    .then(copyStep(1)).then(commitStep(1)).then(startN)
    .expect(client("N").restoredThrough == 2 and actPoint("N") == 6 and itemAt(6).kind == "register")
    .then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .expect(client("N").rseq == 4 and not(activated("N")))
    .then(readNext("N"))
    .expect(client("N").rseq == 6 and activated("N"))
    .then(readNext("N"))
    .expect(settled and promiseFor("s1"))

  // A restore of envoy_fanout returns its checkpoint and context state to before N's
  // registration: the rebuild stores O's copy of D2 once more, a repeat, applies N's
  // registration again, and N gets its own copy of D4.
  run fanoutRestoreTest = initProfile("restore")
    .then(registerN).then(copyStep(1)).then(commitStep(1))
    .then(restoreFanout(1)).then(rebuildStep(1)).then(rebuildStep(1)).then(rebuildStep(1))
    .then(publish(msg("D"))).then(copyStep(1)).then(commitStep(1))
    .then(startN).then(readNext("N")).then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .expect(settled and promiseFor("s1") and fate.get(("s1", 4)) == "delivered" and sourceOrder and
      items.indices().exists(b => isRepeat(b)))

  // The owner copied D3 past its checkpoint, then restarted: its position returns to the
  // checkpoint. A restore lost O's copy of D3 and kept its record, so the rebuild stores O's copy
  // of D2 once more, a repeat, and stops at the checkpoint, not at the position the owner had
  // reached before the restart; normal copying after rebuild_complete copies D3 again.
  run restartRestoreTest = initProfile("restartRestore")
    .then(publish(msg("D"))).then(copyStep(1)).then(restartOwner).then(restore(2, 3))
    .expect(fanout.rebuildAt == 2 and fanout.rebuildTo == 3)
    .then(rebuildStep(1)).then(rebuildStep(1)).then(copyStep(1)).then(commitStep(1))
    .then(readNext("O")).then(readNext("O")).then(readNext("O")).then(readNext("O"))
    .then(readNext("O")).then(readNext("O")).then(readNext("O")).then(readNext("O"))
    .expect(settled and promiseFor("s1") and fate.get(("s1", 3)) == "delivered" and sourceOrder)

  // The owner stored N's registration marker and restarted before its checkpoint took the
  // registration: its position and context state return to the checkpoint. The restore of
  // envoy_fanout then rebuilds from the restored checkpoint, storing O's copy of D2 once more, up
  // to the restarted owner's checkpoint, not to the position it had reached before the restart;
  // normal copying after rebuild_complete applies N's registration again, dropping the marker the
  // mailbox stream holds, and N gets its own copy of D4.
  run restartFanoutRestoreTest = initProfile("restartFanoutRestore")
    .then(registerN).then(copyStep(1)).then(restartOwner).then(restoreFanout(1))
    .expect(fanout.rebuildAt == 2 and fanout.rebuildTo == 3)
    .then(rebuildStep(1)).then(rebuildStep(1)).then(copyStep(1)).then(commitStep(1))
    .then(publish(msg("D"))).then(copyStep(1)).then(commitStep(1))
    .then(startN).then(readNext("N")).then(readNext("N")).then(readNext("N"))
    .expect(settled and promiseFor("s1") and fate.get(("s1", 4)) == "delivered" and sourceOrder and
      items.indices().exists(b => isRepeat(b)))

  // The new owner recovers a quiet follow from the checkpoint and copies the next B message;
  // the former owner's next state batch is refused.
  run quietFollowTest = initProfile("takeover")
    .then(publish(follow("O", "B"))).then(copyStep(1)).then(commitStep(1))
    .then(takeover).then(installCopyFence(2)).then(installMailboxFence(2)).then(activate(2))
    .then(publish(msg("B"))).then(copyStep(2)).then(commitStep(2)).then(handleLive("O"))
    .then(copyStep(1)).then(commitStep(1))
    .expect(settled and promiseFor("s1") and proc(1).role == "stopped" and quietFollowApplies and formerOwnerRefused)

  // A pass that names P as failed makes P stale for the next repository source, which R gets as
  // a repository_withheld gap.
  run withheldTest = initProfile("authority")
    .then(writerPass(1, false)).then(publish(msg("G")))
    .then(copyStep(1)).then(commitStep(1)).then(copyStep(1)).then(commitStep(1))
    .then(handleLive("R"))
    .expect(settled and promiseFor("s2") and fate.get(("s2", 2)) == "repository_withheld")

  // O returns after the retention period: its expired copy gets a retention gap, and the source
  // published while its context was retired gets a context_retired gap.
  run absenceTest = initProfile("absence")
    .then(publish(msg("A"))).then(copyStep(1)).then(commitStep(1))
    .then(goOff("O")).then(tick).then(expire(1)).then(absenceRetire(1, "O", 0))
    .then(publish(msg("A"))).then(copyStep(1)).then(commitStep(1)).then(copyStep(1)).then(commitStep(1))
    .then(connect("O")).then(readNext("O")).then(copyStep(1)).then(commitStep(1))
    .then(handleLive("O")).then(readNext("O")).then(readNext("O"))
    .expect(settled and promiseFor("s1") and fate.get(("s1", 1)) == "retention" and fate.get(("s1", 3)) == "context_retired")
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
