// -*- mode: Bluespec; -*-
/// The mark that an owner sets on the session of a suspended agent, the answers of fan-out and of
/// the role service to it, and what each reader concludes from it. README.md names what the model
/// leaves out.
///
/// Every act of more than one step is an `Op`: `at` counts its steps, and each step makes one read
/// or one write. A process that pauses is an op that no step picks. A process that stops loses its
/// ops and its memory.
module suspended_marks {
  // Session a has an owner of two processes, P and its successor Q. Session b's owner is S.
  pure val SESSIONS = Set("a", "b")
  pure val OWNERS = Set("P", "Q", "S")
  pure val SLICES = Set("F", "G")
  // Each thread and the process that it belongs to. X and Y mark sessions that are not modelled.
  pure val PROCESS_OF = Map(
    "P" -> "P", "Q" -> "Q", "S" -> "S", "F" -> "F", "G" -> "G",
    "judge" -> "R", "send" -> "R", "claim" -> "R",
    "renew" -> "D", "sign" -> "D", "leave" -> "D",
    "O" -> "O", "X" -> "X", "Y" -> "Y"
  )
  pure val STORES = Set("marks", "fanout", "roles", "mailbox", "log", "places")
  // The store of marks holds fewer than LIMIT keys, so that a write that replaces a key has room for
  // one more message. Fan-out refuses a new mark above LINE.
  pure val LINE = 6
  pure val LIMIT = 12
  pure val SENDS = 2
  pure val LOSSES = 2

  type Mark = { st: str, id: int, gen: int, rev: int }
  type Answer = { st: str, id: int, upTo: int, stores: int, rev: int }
  type Complete = { store: int, rev: int }
  // The last entry on the subject of a session's list: st is missing, list or end, sig the sign-in
  // that it names, gen the agent, and log the identity of the log at that sign-in or end, which a renewal
  // keeps. age is 0 when written, 1 once it must be written again, and 2 once the read service judged at
  // serial `judged` that no mark keeps it.
  type Entry = { st: str, sig: int, gen: int, n: int, log: int, age: int, judged: int }
  type Place = { box: int, n: int }
  // A message that its agent has not handled: n is its number in the log, 0 for a role message, and
  // c the number of its copy, 0 before it is copied.
  type Post = { s: str, sent: int, n: int, c: int, role: bool }
  // The owner's durable record: st is running, suspending, suspended, starting (the owner decided to
  // start the agent) or started (it runs, and the owner has not seen it sign in). mail and roles are the
  // answers on which the agent was frozen.
  type Record = { st: str, id: int, gen: int, mail: Answer, roles: Answer }
  type View = { known: bool, mark: Mark, mail: Answer, roles: Answer }
  type Op = {
    kind: str, at: int, s: str, id: int, gen: int, n: int, term: int, mark: Mark, answer: Answer, roles: Answer,
    complete: Complete,
    verdict: str, newest: int, serial: int
  }
  type World = {
    ids: str -> int, seqs: str -> int,
    marks: str -> Mark, complete: str -> Complete, others: int,
    mail: str -> Answer, roles: str -> Answer,
    lists: str -> Entry, places: str -> Place, posts: Set[Post],
    // Fan-out's store: the slice's term, how far it has read the log, and each session's newest copy (-1
    // while it is not known).
    slice: int, passed: int, newest: str -> int,
    lease: str -> { held: bool, rev: int },
    records: str -> Record, room: bool,
    // What each process holds in memory: an owner's reader and its undelivered changes, a slice
    // owner's term, the last number that a process of fan-out has asked the store of marks for and the
    // marks that it knows, and the sessions that fan-out and the role service have to look at.
    views: str -> View, news: str -> Set[str], terms: str -> int, asked: str -> { store: int, n: int },
    follows: str -> str -> Mark, todo: str -> Set[str],
    ops: str -> Op, down: Set[str],
    // The agent: silent without a heartbeat since `beat`, awake since its last sign-in, signed the sign-in
    // it runs under, left the one it ended.
    silent: str -> bool, beat: str -> int, awake: str -> int, signed: str -> int, left: str -> int,
    nextId: int, nextSig: int, serial: int, sends: int, losses: int,
    // The scene and its sessions, and how many steps the search has made.
    scene: str, scope: Set[str], age: int,
    // Ghosts. broken names each property that a step broke; seen names each situation reached.
    // cut is when the present mark was written, since when a session last began to be kept, freed
    // whether an end or an operator let its roles go, used every id a store held, gap whether mail was
    // lost that the agent has not heard of, owed the agents that a loss starts, and quiet and lostWakes
    // the sessions whose confirmed mark or "waits since" the servers lost without a word.
    broken: Set[str], seen: Set[str], cut: str -> int, since: str -> int, freed: str -> bool,
    used: Set[(int, str, int)], gap: str -> bool, owed: Set[str], quiet: Set[str], lostWakes: Set[str],
  }

  pure val NO_MARK: Mark = { st: "missing", id: 0, gen: 0, rev: 0 }
  pure val NO_ANSWER: Answer = { st: "missing", id: 0, upTo: 0, stores: 0, rev: 0 }
  pure val KNOWS_NONE: str -> Mark = SESSIONS.mapBy(_ => NO_MARK)
  pure val NO_COMPLETE: Complete = { store: 0, rev: 0 }
  pure val NO_ENTRY: Entry = { st: "missing", sig: 0, gen: 0, n: 0, log: 0, age: 0, judged: 0 }
  pure val NO_VIEW: View = { known: false, mark: NO_MARK, mail: NO_ANSWER, roles: NO_ANSWER }
  pure val IDLE: Op = {
    kind: "idle", at: 0, s: "a", id: 0, gen: 0, n: 0, term: 0, mark: NO_MARK, answer: NO_ANSWER, roles: NO_ANSWER,
    complete: NO_COMPLETE, verdict: "", newest: 0, serial: 0
  }

  pure def sessionOf(p: str): str = if (p == "S") "b" else "a"
  pure def isUp(x: World, p: str): bool = not(x.down.contains(p))
  pure def isIdle(x: World, t: str): bool = x.ops.get(t).kind == "idle" and isUp(x, PROCESS_OF.get(t))
  pure def begin(x: World, t: str, op: Op): World =
    if (isIdle(x, t)) { ...x, ops: x.ops.set(t, { ...op, at: 1 }) } else x
  pure def go(x: World, t: str, op: Op): World = { ...x, ops: x.ops.set(t, { ...op, at: op.at + 1 }) }
  pure def drop(x: World, t: str): World = { ...x, ops: x.ops.set(t, IDLE) }
  pure def breaks(x: World, property: str, isBroken: bool): World =
    if (isBroken) { ...x, broken: x.broken.union(Set(property)) } else x
  pure def sees(x: World, situation: str, isReached: bool): World =
    if (isReached) { ...x, seen: x.seen.union(Set(situation)) } else x
  pure def isOfTheMailbox(x: World, place: Place): bool = place.box == x.ids.get("mailbox")
  pure def frozen(x: World, s: str): bool = Set("suspended", "starting").contains(x.records.get(s).st)
  // A suspended agent is away until it has signed in again. A heartbeat before that is an old one.
  pure def isAway(x: World, s: str): bool = frozen(x, s) or (x.records.get(s).st == "started" and x.signed.get(s) == 0)
  pure def fill(x: World): int = x.others + SESSIONS.filter(s => x.marks.get(s).st != "missing").size() +
    SESSIONS.filter(s => x.complete.get(s).rev > 0).size()

  // What a reader concludes from the mark and `complete`, read in the store `store`.
  pure def keeps(mark: Mark, complete: Complete, store: int): bool =
    mark.st == "stands" or (mark.st == "missing" and complete.store != store)
  pure def kept(x: World, s: str): bool = keeps(x.marks.get(s), x.complete.get(s), x.ids.get("marks"))

  // A change of a key is news to each process that follows it.
  pure def tell(x: World, s: str, key: str): World = { ...x,
    news: OWNERS.mapBy(p => if (sessionOf(p) == s and isUp(x, p)) x.news.get(p).union(Set(key)) else x.news.get(p)) }
  pure def lookAt(x: World, p: str, sessions: Set[str]): World =
    if (isUp(x, p)) { ...x, todo: x.todo.setBy(p, old => old.union(sessions)) } else x
  pure def tellSlice(x: World, s: str): World = SLICES.fold(x, (y, f) =>
    if (y.terms.get(f) == y.slice) lookAt(y, f, Set(s).intersect(known(y, f))) else y)
  pure def since(x: World, y: World): World = { ...y, serial: y.serial + 1,
    since: SESSIONS.mapBy(s => if (kept(y, s) and not(kept(x, s))) y.serial + 1 else y.since.get(s)) }
  pure def putMark(x: World, s: str, mark: Mark): World = {
    val rev = x.seqs.get("marks") + 1
    val y = { ...x, seqs: x.seqs.set("marks", rev), marks: x.marks.set(s, { ...mark, rev: rev }) }
    since(x, lookAt(tell(y, s, "mark"), "R", Set(s)))
  }
  pure def putStands(x: World, s: str, id: int, gen: int): World = {
    val key = (x.ids.get("marks"), s, id)
    val y = breaks(x, "endHolds", x.marks.get(s).st == "ended" and x.used.contains(key))
    putMark({ ...y, used: y.used.union(Set(key)), cut: y.cut.set(s, y.serial + 1), freed: y.freed.set(s, false) },
      s, { st: "stands", id: id, gen: gen, rev: 0 })
  }
  pure def putEnded(x: World, s: str, mark: Mark, reason: str): World = {
    putMark({ ...x, freed: x.freed.set(s, reason != "resumed") }, s, { ...mark, st: "ended" })
  }

  // ---- The owner. Its record is durable, and each change of it is one conditional write.
  pure def setRecord(x: World, s: str, record: Record): World = { ...x, records: x.records.set(s, record) }
  // The owner acts on what its reader gave it: each change, and in each pass all keys again.
  pure def take(x: World, p: str, key: str): World = {
    val s = sessionOf(p)
    val v = x.views.get(p)
    val view = if (key == "mark") { ...v, mark: x.marks.get(s) }
      else if (key == "mail") { ...v, mail: x.mail.get(s) }
      else { ...v, roles: x.roles.get(s) }
    { ...x, views: x.views.set(p, view), news: x.news.setBy(p, old => old.exclude(Set(key))) }
  }
  pure def deliver(x: World, p: str, key: str): World =
    if (isUp(x, p) and x.news.get(p).contains(key)) take(x, p, key) else x
  pure def breakReader(x: World, p: str): World = { ...x, news: x.news.set(p, Set()) }
  pure def readAll(x: World, p: str): World = begin(x, p, { ...IDLE, kind: "read", s: sessionOf(p) })
  pure def readStep(x: World, p: str, op: Op): World = {
    if (op.at == 1) go(take(x, p, "mark"), p, op)
    else if (op.at == 2) go(take(x, p, "mail"), p, op)
    else if (op.at == 3) go(take(x, p, "roles"), p, op)
    else drop({ ...x, views: x.views.setBy(p, v => { ...v, known: true }) }, p)
  }
  // The owner's other process takes the next message of the reader that both share.
  pure val RIVALS = Map("P" -> "Q", "Q" -> "P")
  pure def steal(x: World, p: str): World =
    if (not(isUp(x, RIVALS.get(p))) or x.ops.get(p).kind != "read") x else go(x, p, x.ops.get(p))
  // "The mark" is the one with the record's id. Another id under the key counts for nothing.
  pure def itsMarkStands(x: World, p: str): bool = {
    val mark = x.views.get(p).mark
    mark.st == "stands" and mark.id == x.records.get(sessionOf(p)).id
  }
  pure def says(x: World, p: str, answer: Answer, st: str): bool =
    answer.st == st and answer.id == x.records.get(sessionOf(p)).id
  // The owner gives the suspend up when mail waits, or when fan-out refuses the mark.
  pure def isTurnedDown(x: World, p: str): bool =
    says(x, p, x.views.get(p).mail, "waits") or says(x, p, x.views.get(p).mail, "refused") or
      says(x, p, x.views.get(p).roles, "waits")
  pure def owns(x: World, p: str): bool = isIdle(x, p) and x.views.get(p).known

  pure def suspend(x: World, p: str): World = {
    val s = sessionOf(p)
    val r = x.records.get(s)
    if (not(owns(x, p)) or r.st != "running" or x.signed.get(s) == 0 or x.views.get(p).mark.st == "stands") x
    else setRecord(x, s, { ...r, st: "suspending", id: 0 })
  }
  // Each write of a mark has a new id, which the record holds before the store does. The
  // key is read before the record that justifies the write.
  pure def mark(x: World, p: str): World = {
    val r = x.records.get(sessionOf(p))
    if (not(owns(x, p)) or r.st != "suspending" or itsMarkStands(x, p)) x
    else begin(x, p, { ...IDLE, kind: "mark", s: sessionOf(p) })
  }
  pure def markStep(x: World, p: str, op: Op): World = {
    val r = x.records.get(op.s)
    if (op.at == 1) go(x, p, { ...op, mark: x.marks.get(op.s) })
    else if (op.at == 2) {
      if (r.st != "suspending" or (op.mark.st == "stands" and op.mark.id == r.id)) drop(x, p)
      else go(setRecord({ ...x, nextId: x.nextId + 1 }, op.s, { ...r, id: x.nextId + 1 }), p,
        { ...op, id: x.nextId + 1, gen: r.gen })
    } else if (fill(x) < LIMIT and op.mark.rev == x.marks.get(op.s).rev)
      drop(take(putStands(x, op.s, op.id, op.gen), p, "mark"), p)
    else drop(x, p)
  }
  pure def itsMarkEnded(x: World, p: str): bool = {
    val seen = x.views.get(p).mark
    seen.st == "ended" and seen.id == x.records.get(sessionOf(p)).id
  }
  // The freeze is a step of the record, on the condition that it still holds the mark's id. The
  // record keeps both answers.
  pure def freeze(x: World, p: str): World = {
    val v = x.views.get(p)
    val r = x.records.get(sessionOf(p))
    if (not(owns(x, p)) or r.st != "suspending" or not(itsMarkStands(x, p)) or
        not(says(x, p, v.mail, "none")) or not(says(x, p, v.roles, "none"))) x
    else begin(x, p, { ...IDLE, kind: "freeze", s: sessionOf(p), id: r.id, answer: v.mail, roles: v.roles })
  }
  pure def freezeStep(x: World, p: str, op: Op): World = {
    val r = x.records.get(op.s)
    val isLost = x.marks.get(op.s).st != "stands" or x.marks.get(op.s).id != op.id
    if (r.st != "suspending" or r.id != op.id) drop(x, p)
    else drop(breaks(setRecord({ ...x, owed: if (isLost) x.owed.union(Set(op.s)) else x.owed }, op.s, { ...r, st: "suspended", mail: op.answer, roles: op.roles }),
      "frozenMissedNothing", x.posts.exists(m => m.s == op.s and m.sent < x.cut.get(op.s))), p)
  }
  pure def giveUp(x: World, p: str): World = {
    val s = sessionOf(p)
    if (not(owns(x, p)) or x.records.get(s).st != "suspending") x
    else setRecord(x, s, { ...x.records.get(s), st: "running" })
  }
  // A suspended agent sleeps on only while its mark stands and both answers are the ones on
  // which it was frozen, by content and by number.
  // Where the key of the mark is missing while the agent is away, `remark` reads that key by itself and
  // writes it again.
  pure def wake(x: World, p: str): World = {
    val s = sessionOf(p)
    val v = x.views.get(p)
    val r = x.records.get(s)
    val sleepsOn = itsMarkStands(x, p) and v.mail == r.mail and v.roles == r.roles
    if (not(owns(x, p)) or r.st != "suspended" or sleepsOn or v.mark.st == "missing") x
    else setRecord(x, s, { ...r, st: "starting" })
  }
  pure def remark(x: World, p: str): World = {
    val s = sessionOf(p)
    if (not(owns(x, p)) or not(isAway(x, s)) or x.views.get(p).mark.st != "missing" or
        x.complete.get(s).store != x.ids.get("marks")) x
    else begin(x, p, { ...IDLE, kind: "recover", s: s })
  }
  pure def startAgent(x: World, p: str): World = {
    val s = sessionOf(p)
    if (not(isIdle(x, p)) or not(x.room) or x.records.get(s).st != "starting") x
    else setRecord({ ...x, signed: x.signed.set(s, 0), owed: x.owed.exclude(Set(s)) }, s,
      { ...x.records.get(s), st: "started" })
  }
  pure def seeAgent(x: World, p: str): World = {
    val s = sessionOf(p)
    if (not(isIdle(x, p)) or x.records.get(s).st != "started" or x.signed.get(s) == 0) x
    else setRecord(x, s, { ...x.records.get(s), st: "running" })
  }
  // The key first, then the record, then a write on the revision that was read. So a
  // newer mark is either judged with its own record, or it refuses the write.
  pure def endMark(x: World, p: str): World = {
    val s = sessionOf(p)
    if (not(owns(x, p)) or x.views.get(p).mark.st != "stands" or x.records.get(s).st != "running") x
    else begin(x, p, { ...IDLE, kind: "end", s: s, verdict: "resumed" })
  }
  pure def endStep(x: World, t: str, op: Op): World = {
    if (op.at == 1) (if (x.marks.get(op.s).st == "stands") go(x, t, { ...op, mark: x.marks.get(op.s) }) else drop(x, t))
    else if (op.at == 2) (if (t == "O" or x.records.get(op.s).st == "running") go(x, t, op) else drop(x, t))
    else if (fill(x) >= LIMIT or op.mark.rev != x.marks.get(op.s).rev) drop(x, t)
    else { val y = putEnded(x, op.s, op.mark, op.verdict)
      drop(if (t == "O") y else take(y, t, "mark"), t) }
  }
  // The old agent's mark is ended before the owner starts a new agent for the session.
  pure def newAgent(x: World, p: str): World = {
    val s = sessionOf(p)
    val r = x.records.get(s)
    if (not(owns(x, p)) or r.st != "running" or x.left.get(s) == 0 or r.gen > 1 or x.views.get(p).mark.st == "stands") x
    else setRecord({ ...x, signed: x.signed.set(s, 0) }, s, { ...r, gen: 2 })
  }
  // Every mark again under a new id and an end for each other one, and only then `complete`. The
  // new id has other answers, so the agent starts. With n = 0 the act is that of a full reading for
  // one missing mark, which starts the agent also where the store refuses the mark.
  pure def recover(x: World, p: str): World = {
    val c = x.complete.get(sessionOf(p))
    if (not(owns(x, p)) or c.store == x.ids.get("marks")) x
    else begin(x, p, { ...IDLE, kind: "recover", s: sessionOf(p), n: x.ids.get("marks"), complete: c })
  }
  pure def recoverStep(x: World, p: str, op: Op): World = {
    val r = x.records.get(op.s)
    if (op.at == 1) (if (op.n == 0 and x.marks.get(op.s).st != "missing") drop(take(x, p, "mark"), p)
      else go(x, p, { ...op, mark: x.marks.get(op.s) }))
    else if (op.at == 2) {
      if (op.n == 0 and not(isAway(x, op.s))) drop(x, p)
      else if (r.st == "running") go(x, p, op)
      else go(setRecord({ ...x, nextId: x.nextId + 1 }, op.s, { ...r, id: x.nextId + 1 }), p,
        { ...op, id: x.nextId + 1, gen: r.gen })
    } else if (op.at == 3) {
      if (op.mark.rev != x.marks.get(op.s).rev or (fill(x) >= LIMIT and op.n > 0)) drop(x, p)
      else if (fill(x) >= LIMIT) drop(if (r.st == "suspended") setRecord(x, op.s, { ...r, st: "starting" }) else x, p)
      else if (op.id > 0) go(take(putStands(x, op.s, op.id, op.gen), p, "mark"), p, op)
      else if (op.mark.st == "stands") go(take(putEnded(x, op.s, op.mark, "resumed"), p, "mark"), p, op)
      else go(x, p, op)
    } else if (op.n == 0) drop(x, p)
    else completeWrite(x, p, op)
  }
  pure def completeWrite(x: World, t: str, op: Op): World = {
    val rev = x.seqs.get("marks") + 1
    if (op.complete.rev != x.complete.get(op.s).rev or fill(x) >= LIMIT) drop(x, t)
    else drop(since(x, { ...x, seqs: x.seqs.set("marks", rev),
      complete: x.complete.set(op.s, { store: op.n, rev: rev }) }), t)
  }

  // ---- The operator ends a mark, or writes `complete` for an owner that is gone.
  pure def operatorEnds(x: World, s: str): World = begin(x, "O", { ...IDLE, kind: "end", s: s, verdict: "operator" })
  pure def operatorCloses(x: World): World =
    if (isUp(x, "P") or isUp(x, "Q")) x
    else begin(x, "O", { ...IDLE, kind: "close", s: "a", n: x.ids.get("marks"), complete: x.complete.get("a") })
  pure def closeStep(x: World, op: Op): World = {
    val y = completeWrite(x, "O", op)
    if (y.complete == x.complete) y else { ...y, freed: y.freed.set(op.s, true) }
  }

  // ---- Fan-out. A slice has one owner at a time, by the term on its key.
  pure def leads(x: World, f: str): bool = isUp(x, f) and x.terms.get(f) == x.slice
  // Each process of fan-out asks for the marks after the number that it has seen, and for
  // all of them from time to time, in a new store, and where the store's last number is below its own.
  // News is a mark that is not the one it knows, or that is gone.
  pure def ask(x: World, f: str, isWhole: bool): World = {
    val last = x.asked.get(f)
    val isAll = isWhole or last.store != x.ids.get("marks") or last.n > x.seqs.get("marks")
    val heard = SESSIONS.filter(s => if (isAll) x.marks.get(s) != x.follows.get(f).get(s) else x.marks.get(s).rev > last.n)
    val y = { ...x, asked: x.asked.set(f, { store: x.ids.get("marks"), n: x.seqs.get("marks") }),
      follows: x.follows.setBy(f, old => SESSIONS.mapBy(s => if (heard.contains(s)) x.marks.get(s) else old.get(s))) }
    if (not(isUp(x, f))) x else if (leads(x, f)) lookAt(y, f, heard) else y
  }
  pure def known(x: World, f: str): Set[str] = SESSIONS.filter(s => x.follows.get(f).get(s).st != "missing")
  // At the start of a slice, after a loss, and once a minute.
  pure def compare(x: World, f: str): World = if (leads(x, f)) lookAt(x, f, known(x, f)) else x
  pure def takeOver(x: World, f: str): World =
    if (not(isUp(x, f)) or leads(x, f)) x
    else {
      val y = { ...x, slice: x.slice + 1, terms: x.terms.set(f, x.slice + 1), ops: x.ops.set(f, IDLE) }
      sees(compare(y, f), "takeoverBesidePausedOwner",
        SLICES.exists(g => g != f and x.terms.get(g) == x.slice and x.ops.get(g).at > 1))
    }
  // The session has stated its topics in the present log. A list can come back with an older log.
  pure def isListed(x: World, s: str): bool = x.lists.get(s).st == "list" and x.lists.get(s).log == x.ids.get("log")
  // The session's last agent ended it, and no other has signed in.
  pure def hasEnded(x: World, s: str): bool = x.left.get(s) > 0 and x.records.get(s).gen == 1 and
    (x.signed.get(s) == 0 or x.signed.get(s) == x.left.get(s))
  // One step copies a message and raises the session's newest number.
  pure def copy(x: World, f: str): World = {
    val waiting = x.posts.filter(m => m.n > x.passed and m.c == 0)
    if (not(leads(x, f))) x
    else if (waiting == Set()) { ...x, passed: x.seqs.get("log") }
    else {
      val n = waiting.fold(x.seqs.get("log"), (low, m) => if (m.n < low) m.n else low)
      val now = waiting.filter(m => m.n == n)
      val isCopied = now.forall(m => x.lists.get(m.s).st == "list")
      val c = x.seqs.get("mailbox") + 1
      if (isCopied) now.fold({ ...x, passed: n, seqs: x.seqs.set("mailbox", c) }, (y, m) =>
        tellSlice({ ...y, posts: y.posts.exclude(now).union(Set({ ...m, c: c })), newest: y.newest.set(m.s, c) }, m.s))
      else now.fold({ ...x, passed: n, posts: x.posts.exclude(now) }, (y, m) =>
        { ...y, gap: y.gap.set(m.s, y.gap.get(m.s) or (y.lists.get(m.s).st == "missing" and not(hasEnded(y, m.s)))) })
    }
  }
  // After a start without a session's newest number the slice reads it from the mailbox.
  pure def readTail(x: World, f: str, s: str): World =
    if (not(leads(x, f)) or x.newest.get(s) >= 0) x
    else { ...x, newest: x.newest.set(s,
      x.posts.filter(m => m.s == s and not(m.role)).fold(0, (top, m) => if (m.c > top) m.c else top)) }
  pure def putMail(x: World, op: Op, st: str): World = {
    val rev = x.seqs.get("fanout") + 1
    tell({ ...x, seqs: x.seqs.set("fanout", rev), mail: x.mail.set(op.s,
      { st: st, id: if (st == "missing") 0 else op.mark.id, upTo: op.newest, stores: op.id, rev: rev }) }, op.s, "mail")
  }
  // The mailbox, the log and the store of places under which an answer holds, as one number.
  pure def storesOf(x: World): int = 100 * x.ids.get("mailbox") + 10 * x.ids.get("log") + x.ids.get("places")
  // The key that a look will write is read first, and the mark after it.
  pure def look(x: World, f: str, s: str): World =
    if (not(isIdle(x, f)) or not(leads(x, f)) or not(x.todo.get(f).contains(s))) x
    else begin({ ...x, todo: x.todo.setBy(f, old => old.exclude(Set(s))) }, f,
      { ...IDLE, kind: "look", s: s, term: x.terms.get(f), id: storesOf(x), answer: x.mail.get(s) })
  // What the slice's owner owes the mark in op. "Nothing waits" names the newest
  // copy that it was judged by, not the newest at the time of the write, and the stores that it holds
  // under. After a loss of one of them it becomes "waits since". A place of a lost mailbox
  // always means that mail waits, and a missing place counts as 0. An end counts only in its own log. A
  // new mark in a store that is fuller than LINE is refused; op.n is the fill level.
  pure def judgeMail(x: World, op: Op): str = {
    val entry = x.lists.get(op.s)
    val place = x.places.get(op.s)
    val newest = x.newest.get(op.s)
    val isAnswered = op.answer.id == op.mark.id and op.answer.st == "none"
    if (op.mark.st != "stands") "missing"
    else if (entry.st == "end" and entry.log == x.ids.get("log")) "ended"
    else if (op.answer.id == op.mark.id and op.answer.st != "none") op.answer.st
    else if (op.answer.id != op.mark.id and op.n > LINE) "refused"
    else if (not(isListed(x, op.s))) "waits"
    else if (isAnswered and op.answer.stores != op.id) "waits"
    else if (isAnswered and op.answer.upTo == newest) "none"
    else if (place.box != 0 and not(isOfTheMailbox(x, place))) "waits"
    else if (newest > place.n and x.posts.exists(m => m.s == op.s and m.c == newest)) "waits"
    else "none"
  }
  pure def lookStep(x: World, f: str, op: Op): World = {
    val isNew = op.mark.st == "stands" and op.answer.id != op.mark.id
    if (op.at == 1) go(x, f, { ...op, mark: x.marks.get(op.s) })
    else if (op.at == 2) go(x, f, { ...op, serial: if (isNew) x.seqs.get("log") else 0, n: fill(x) })
    else if (op.at == 3) {
      if (x.passed < op.serial or x.newest.get(op.s) < 0) x
      else go(x, f, { ...op, verdict: judgeMail(x, op), newest: x.newest.get(op.s), gen: x.lists.get(op.s).gen })
    } else if (op.verdict == "ended") {
      if (fill(x) < LIMIT and op.mark.rev == x.marks.get(op.s).rev)
        drop(breaks(putEnded(x, op.s, op.mark, "session"), "lateEndHarmless", op.gen != op.mark.gen), f)
      else drop(lookAt(x, f, Set(op.s)), f)
    } else if (op.verdict == op.answer.st and (op.verdict == "missing" or op.answer.id == op.mark.id)) drop(x, f)
    else if (op.term != x.slice or op.answer.rev != x.mail.get(op.s).rev) drop(lookAt(x, f, Set(op.s)), f)
    else drop(putMail(x, op, op.verdict), f)
  }
  // ---- The role service.
  pure def putRoles(x: World, op: Op, st: str): World = {
    val rev = x.seqs.get("roles") + 1
    tell({ ...x, seqs: x.seqs.set("roles", rev), roles: x.roles.set(op.s,
      { st: st, id: if (st == "missing") 0 else op.mark.id, upTo: 0, stores: 0, rev: rev }) }, op.s, "roles")
  }
  pure def compareRoles(x: World): World = lookAt(x, "R", x.scope)
  pure def judge(x: World, s: str): World =
    if (not(isIdle(x, "judge")) or not(x.todo.get("R").contains(s))) x
    else begin({ ...x, todo: x.todo.setBy("R", old => old.exclude(Set(s))) }, "judge",
      { ...IDLE, kind: "judge", s: s, answer: x.roles.get(s) })
  pure def judgeStep(x: World, op: Op): World = {
    val waits = x.posts.exists(m => m.s == op.s and m.role)
    if (op.at == 1) go(x, "judge", { ...op, mark: x.marks.get(op.s) })
    else if (op.at == 2) go(x, "judge", { ...op, verdict: if (op.mark.st != "stands") "missing" else if (waits) "waits" else "none" })
    else if (op.verdict == op.answer.st and (op.verdict == "missing" or op.answer.id == op.mark.id)) drop(x, "judge")
    else if (op.answer.rev != x.roles.get(op.s).rev) drop(lookAt(x, "R", Set(op.s)), "judge")
    else drop(putRoles(x, op, op.verdict), "judge")
  }
  // A send writes the message, and only then reads the mark. A claim that gives the session
  // a role whose mailbox holds a message is the same act.
  pure def send(x: World, s: str): World =
    if (x.sends >= SENDS) x else begin(x, "send", { ...IDLE, kind: "send", s: s })
  pure def addRolePost(x: World, s: str): World = { ...x, serial: x.serial + 1, sends: x.sends + 1,
    seqs: x.seqs.setBy("mailbox", n => n + 1),
    posts: x.posts.union(Set({ s: s, sent: x.serial + 1, n: 0, c: x.seqs.get("mailbox") + 1, role: true })) }
  pure def sendStep(x: World, op: Op): World = {
    if (op.at == 1) go(addRolePost(x, op.s), "send", op)
    else if (op.at == 2) go(x, "send", { ...op, answer: x.roles.get(op.s) })
    else if (op.at == 3) go(x, "send", { ...op, mark: x.marks.get(op.s) })
    else if (op.mark.st != "stands" or (op.answer.id == op.mark.id and op.answer.st == "waits")) drop(x, "send")
    else if (op.answer.rev != x.roles.get(op.s).rev) { ...x, ops: x.ops.set("send", { ...op, at: 2 }) }
    else drop(putRoles(x, op, "waits"), "send")
  }
  // A soft claim of another session on a role of session s reads `complete`, the mark, and last the
  // silence of the holder. It ends within 30 seconds, and a holder is silent after 300. So a holder that
  // it finds silent was silent when it read the mark.
  pure def claim(x: World, s: str): World =
    if (not(x.lease.get(s).held)) x
    else begin(x, "claim", { ...IDLE, kind: "claim", s: s, n: x.lease.get(s).rev })
  pure def claimStep(x: World, op: Op): World = {
    if (op.at == 1) go(x, "claim", { ...op, complete: x.complete.get(op.s) })
    else if (op.at == 2) go(x, "claim", { ...op, mark: x.marks.get(op.s), serial: x.serial })
    else if (op.at == 3) (if (x.silent.get(op.s) and x.beat.get(op.s) <= op.serial) go(x, "claim", op) else drop(x, "claim"))
    else if (keeps(op.mark, op.complete, x.ids.get("marks")) or op.n != x.lease.get(op.s).rev) drop(x, "claim")
    else {
      val y = { ...x, lease: x.lease.set(op.s, { held: false, rev: op.n + 1 }) }
      val isHeldBack = (kept(x, op.s) or isAway(x, op.s)) and not(x.freed.get(op.s)) and
        not(x.quiet.contains(op.s)) and op.serial >= x.since.get(op.s)
      val isAtWork = not(x.silent.get(op.s)) and x.awake.get(op.s) <= op.serial
      drop(sees(breaks(breaks(y, "markedKeepsRole", isHeldBack), "workingKeepsRole", isAtWork), "roleTakenAfterOwnerGone",
        not(isUp(x, "P")) and not(isUp(x, "Q")) and frozen(x, "a") and op.s == "a"), "claim")
    }
  }
  // ---- The read service, and the agent that signs in, handles its mail and leaves.
  pure def writeEntry(x: World, s: str, entry: Entry): World = {
    val n = x.seqs.get("log") + 1
    tellSlice({ ...x, seqs: x.seqs.set("log", n), lists: x.lists.set(s, { ...entry, n: n }) }, s)
  }
  pure def renew(x: World, s: str): World =
    if (x.lists.get(s).st != "list" or x.lists.get(s).age != 1) x
    else begin(x, "renew", { ...IDLE, kind: "renew", s: s, n: x.lists.get(s).n })
  pure def renewStep(x: World, op: Op): World = {
    val entry = x.lists.get(op.s)
    if (op.at == 1) go(x, "renew", { ...op, complete: x.complete.get(op.s) })
    else if (op.at == 2) go(x, "renew", { ...op, mark: x.marks.get(op.s), serial: x.serial })
    else if (op.n != entry.n) drop(x, "renew")
    else if (keeps(op.mark, op.complete, x.ids.get("marks")) or not(x.silent.get(op.s)))
      drop(writeEntry(x, op.s, { ...entry, age: 0 }), "renew")
    else drop({ ...x, lists: x.lists.set(op.s, { ...entry, age: 2, judged: op.serial }) }, "renew")
  }
  // An agent states its topics when it starts, and at its next heartbeat after a loss of the log, unless
  // it has ended its session. It can be marked before that heartbeat.
  pure def signIn(x: World, s: str): World =
    if (frozen(x, s) or (x.signed.get(s) != 0 and (isListed(x, s) or x.signed.get(s) == x.left.get(s)))) x
    else begin(x, "sign", { ...IDLE, kind: "sign", s: s, n: x.lists.get(s).n })
  // An agent hears that mail may be missing where its list is missing or of a lost log, where its place
  // is missing or names a lost mailbox, or where copies above its place are gone.
  pure def hears(x: World, s: str): bool = {
    val place = x.places.get(s)
    not(isListed(x, s)) or not(isOfTheMailbox(x, place)) or x.newest.get(s) > place.n
  }
  pure def signStep(x: World, op: Op): World = {
    val place = x.places.get(op.s)
    if (op.n != x.lists.get(op.s).n or frozen(x, op.s) or (x.signed.get(op.s) != 0 and isListed(x, op.s))) drop(x, "sign")
    else {
      val y = breaks(x, "wakesTold", x.gap.get(op.s) and not(hears(x, op.s)))
      val entry = { st: "list", sig: x.nextSig + 1, gen: x.records.get(op.s).gen, n: 0, log: x.ids.get("log"), age: 0, judged: 0 }
      drop(writeEntry({ ...y, nextSig: x.nextSig + 1, signed: x.signed.set(op.s, x.nextSig + 1), gap: x.gap.set(op.s, false),
        serial: x.serial + 1, silent: x.silent.set(op.s, false), awake: x.awake.set(op.s, x.serial + 1),
        places: if (isOfTheMailbox(x, place)) x.places
          else x.places.set(op.s, { box: x.ids.get("mailbox"), n: 0 }) }, op.s, entry), "sign")
    }
  }
  pure def handle(x: World, s: str): World = {
    val mine = x.posts.filter(m => m.s == s and m.c > 0)
    val place = x.places.get(s)
    if (frozen(x, s) or x.signed.get(s) == 0 or x.silent.get(s) or x.newest.get(s) < 0) x
    else { ...x, posts: x.posts.exclude(mine), gap: x.gap.set(s, x.gap.get(s) and not(hears(x, s))),
      places: if (isOfTheMailbox(x, place) and x.newest.get(s) <= place.n) x.places
        else x.places.set(s, { box: x.ids.get("mailbox"), n: x.newest.get(s) }) }
  }
  // The agent's own end names its sign-in. The same end can be sent again later. Only the
  // first agent leaves.
  pure def leave(x: World, s: str): World = {
    val sig = if (x.left.get(s) > 0) x.left.get(s) else x.signed.get(s)
    if (sig == 0 or (frozen(x, s) and x.left.get(s) == 0)) x
    else begin({ ...x, left: x.left.set(s, sig) }, "leave", { ...IDLE, kind: "leave", s: s, id: sig })
  }
  pure def leaveStep(x: World, op: Op): World = {
    val entry = x.lists.get(op.s)
    if (op.at == 1) (if (entry.st == "list" and entry.sig == op.id) go(x, "leave", { ...op, n: entry.n }) else drop(x, "leave"))
    else if (op.n != entry.n) drop(x, "leave")
    else drop(writeEntry(x, op.s, { ...entry, st: "end", sig: op.id, gen: 1, log: x.ids.get("log") }), "leave")
  }

  // ---- What the world does: mail, silence, age, room, stops and losses.
  pure def publish(x: World, s: str): World = {
    val n = x.seqs.get("log") + 1
    val r = x.records.get(s)
    val v = x.views.get("P")
    val isMarked = s == "a" and r.st == "suspending" and x.marks.get(s).id == r.id and x.marks.get(s).st == "stands"
    val step = if (x.mail.get(s).id != r.id and x.roles.get(s).id != r.id) "mailBeforeAnswers"
      else if (x.mail.get(s).id != r.id or x.roles.get(s).id != r.id) "mailBetweenAnswers"
      else if (v.mail.id != r.id or v.roles.id != r.id) "mailAfterAnswers" else "mailBeforeFreeze"
    if (x.sends >= SENDS) x
    else sees({ ...x, serial: x.serial + 1, sends: x.sends + 1, seqs: x.seqs.set("log", n),
      posts: x.posts.union(Set({ s: s, sent: x.serial + 1, n: n, c: 0, role: false })) }, step, isMarked)
  }
  pure def goSilent(x: World, s: str): World =
    if (x.silent.get(s)) x else { ...x, serial: x.serial + 1, silent: x.silent.set(s, true), beat: x.beat.set(s, x.serial + 1) }
  pure def expireEnd(x: World, s: str): World =
    if (x.marks.get(s).st != "ended") x
    else since(x, tell({ ...x, marks: x.marks.set(s, NO_MARK) }, s, "mark"))
  pure def ageList(x: World, s: str): World =
    if (x.lists.get(s).st != "list" or x.lists.get(s).age != 0) x
    else { ...x, lists: x.lists.setBy(s, entry => { ...entry, age: 1 }) }
  // A list ends by the log's age where the read service judged that nothing keeps it, or stood still
  // until then. A session's own end leaves the log by age too.
  pure def expireEntry(x: World, s: str): World = {
    val entry = x.lists.get(s)
    val isLate = entry.age == 2 or (entry.age == 1 and not(isUp(x, "D")))
    if (entry.st == "missing" or (entry.st == "list" and not(isLate))) x
    else tellSlice(sees(breaks({ ...x, lists: x.lists.set(s, NO_ENTRY) }, "listStays",
      entry.age == 2 and kept(x, s) and entry.judged >= x.since.get(s)),
      "listEndsInOutage", entry.st == "list" and entry.age == 1 and frozen(x, s)), s)
  }
  // A place ends 72 hours after it was last written, and each copy that it stood for has ended before.
  pure def expirePlace(x: World, s: str): World = if (not(frozen(x, s))) x else { ...x, places: x.places.set(s, { box: 0, n: 0 }) }
  pure def expireCopies(x: World, s: str): World = {
    val old = x.posts.filter(m => m.s == s and m.c > 0)
    if (old == Set()) x else { ...x, posts: x.posts.exclude(old), gap: x.gap.set(s, old.exists(m => not(m.role)) or x.gap.get(s)) }
  }
  pure def changeRoom(x: World): World = { ...x, room: not(x.room) }
  pure def markOther(x: World, t: str): World = begin(x, t, { ...IDLE, kind: "other", n: fill(x) })
  pure def otherStep(x: World, t: str, op: Op): World =
    if (op.n <= LINE and fill(x) < LIMIT) drop({ ...x, others: x.others + 1, seqs: x.seqs.setBy("marks", n => n + 1) }, t)
    else drop(x, t)
  pure def stop(x: World, p: str): World = { ...x, down: x.down.union(Set(p)),
    ops: x.ops.keys().mapBy(t => if (PROCESS_OF.get(t) == p) IDLE else x.ops.get(t)),
    views: OWNERS.mapBy(o => if (o == p) NO_VIEW else x.views.get(o)),
    news: OWNERS.mapBy(o => if (o == p) Set() else x.news.get(o)),
    terms: SLICES.mapBy(f => if (f == p) -1 else x.terms.get(f)),
    asked: SLICES.mapBy(f => if (f == p) { store: 0, n: 0 } else x.asked.get(f)),
    follows: SLICES.mapBy(f => if (f == p) KNOWS_NONE else x.follows.get(f)),
    todo: x.todo.keys().mapBy(o => if (o == p) Set() else x.todo.get(o)) }
  pure def start(x: World, p: str): World = {
    val y = { ...x, down: x.down.exclude(Set(p)) }
    if (p == "R") compareRoles(y) else y
  }
  // A lost store comes back empty under a new identity, and its numbers start again. No writer
  // reaches it before each connection from before is closed, so every act that was
  // under way is dropped. What a process holds in memory stays.
  pure def lose(x: World, stores: Set[str]): World = {
    val lost = x.posts.filter(m => (stores.contains("mailbox") and m.c > 0) or (stores.contains("log") and m.c == 0))
    val isStarted = Set("marks", "mailbox", "log", "places").exists(k => stores.contains(k))
    val y = { ...x, losses: x.losses + 1,
      ids: STORES.mapBy(k => x.ids.get(k) + (if (stores.contains(k)) 1 else 0)),
      seqs: STORES.mapBy(k => if (stores.contains(k)) 0 else x.seqs.get(k)),
      marks: if (stores.contains("marks")) SESSIONS.mapBy(_ => NO_MARK) else x.marks,
      complete: if (stores.contains("marks")) SESSIONS.mapBy(_ => NO_COMPLETE) else x.complete,
      freed: if (stores.contains("marks")) SESSIONS.mapBy(_ => false) else x.freed,
      others: if (stores.contains("marks")) 0 else x.others,
      mail: if (stores.contains("fanout")) SESSIONS.mapBy(_ => NO_ANSWER) else x.mail,
      slice: if (stores.contains("fanout")) 0 else x.slice,
      terms: if (stores.contains("fanout")) SLICES.mapBy(_ => -1) else x.terms,
      passed: if (stores.contains("fanout") or stores.contains("log")) 0 else x.passed,
      newest: if (stores.contains("fanout") or stores.contains("mailbox")) SESSIONS.mapBy(_ => -1) else x.newest,
      roles: if (stores.contains("roles")) SESSIONS.mapBy(_ => NO_ANSWER) else x.roles,
      posts: x.posts.exclude(lost),
      gap: SESSIONS.mapBy(s => x.gap.get(s) or lost.exists(m => m.s == s and not(m.role))),
      places: if (stores.contains("places")) SESSIONS.mapBy(_ => { box: 0, n: 0 }) else x.places,
      lists: if (stores.contains("log")) SESSIONS.mapBy(_ => NO_ENTRY) else x.lists,
      owed: if (isStarted) x.owed.union(SESSIONS.filter(s => frozen(x, s))) else x.owed,
      ops: x.ops.keys().mapBy(t => dropped(x, t)) }
    val z = SESSIONS.fold(since(x, y), (w1, s) =>
      lookAt(tell(tell(tell(w1, s, "mark"), s, "mail"), s, "roles"), "R", Set(s)))
    val isFrozen = SESSIONS.exists(s => x.records.get(s).st == "suspended")
    val seen = if (stores == STORES) Set("lostAll") else stores.map(k => if (k == "marks") "lostMarks"
      else if (k == "fanout") "lostFanout" else if (k == "roles") "lostRoles"
      else if (k == "mailbox") "lostMailbox" else if (k == "log") "lostLog" else "lostPlaces")
    if (isFrozen) { ...z, seen: z.seen.union(seen) } else z
  }
  // The log comes back from a backup that is older than the last sign-in of a second agent: the end of
  // the first one is the last entry again.
  pure def restoreLog(x: World): World = {
    val y = lose(x, Set("log"))
    { ...y, seqs: y.seqs.set("log", 2), lists: SESSIONS.mapBy(s => {
      val entry = x.lists.get(s)
      val old = { ...entry, n: if (s == "a") 1 else 2 }
      if (entry.st != "missing" and x.left.get(s) > 0) { ...old, st: "end", sig: x.left.get(s), gen: 1 } else old }) }
  }
  // The servers lose the last write of a store, which they had confirmed, and nobody hears of it. The
  // store keeps its identity, and its next write takes the lost number again.
  pure def loseQuietly(x: World, s: str): World =
    if (x.marks.get(s).st != "stands" or x.marks.get(s).rev != x.seqs.get("marks")) x
    else { ...x, losses: x.losses + 1, marks: x.marks.set(s, NO_MARK), quiet: x.quiet.union(Set(s)),
      seqs: x.seqs.setBy("marks", n => n - 1) }
  // The key of a lost "waits since" holds the answer again that stood before it. Its writer still
  // remembers the wake.
  pure def answerBefore(answer: Answer, frozenOn: Answer): Answer =
    if (frozenOn.id == answer.id) frozenOn else { ...answer, st: "none", upTo: -1, rev: answer.rev - 1 }
  pure def loseWake(x: World, s: str): World =
    if (x.mail.get(s).st == "waits" and x.mail.get(s).rev == x.seqs.get("fanout"))
      { ...x, losses: x.losses + 1, mail: x.mail.setBy(s, a => answerBefore(a, x.records.get(s).mail)),
        seqs: x.seqs.setBy("fanout", n => n - 1), lostWakes: x.lostWakes.union(Set(s)) }
    else if (x.roles.get(s).st == "waits" and x.roles.get(s).rev == x.seqs.get("roles"))
      { ...x, losses: x.losses + 1, roles: x.roles.setBy(s, a => answerBefore(a, x.records.get(s).roles)),
        seqs: x.seqs.setBy("roles", n => n - 1), lostWakes: x.lostWakes.union(Set(s)) }
    else x
  pure def dropped(_x: World, _t: str): Op = IDLE

  pure def advance(x: World, t: str): World = {
    val op = x.ops.get(t)
    if (op.kind == "idle") x
    else if (op.kind == "read") readStep(x, t, op)
    else if (op.kind == "mark") markStep(x, t, op)
    else if (op.kind == "freeze") freezeStep(x, t, op)
    else if (op.kind == "end") endStep(x, t, op)
    else if (op.kind == "recover") recoverStep(x, t, op)
    else if (op.kind == "close") closeStep(x, op)
    else if (op.kind == "look") lookStep(x, t, op)
    else if (op.kind == "judge") judgeStep(x, op)
    else if (op.kind == "send") sendStep(x, op)
    else if (op.kind == "claim") claimStep(x, op)
    else if (op.kind == "renew") renewStep(x, op)
    else if (op.kind == "sign") signStep(x, op)
    else if (op.kind == "leave") leaveStep(x, op)
    else otherStep(x, t, op)
  }

  // ---- "For good": the state that is reached once every part runs and nothing else happens. Each
  // part ends the acts under way and then makes its passes, by the same steps as above.
  pure def through(x: World, t: str): World =
    range(0, 8).foldl(x, (y, _) => if (y.ops.get(t).kind == "idle") y else advance(y, t))
  pure def finish(x: World): World = x.ops.keys().filter(t => x.ops.get(t).kind != "idle").fold(x, through)
  pure def leader(x: World): str = if (leads(x, "G")) "G" else "F"
  pure def copyAll(x: World): World = {
    val y = if (SLICES.exists(f => leads(x, f))) x else takeOver(x, "F")
    val f = leader(y)
    range(0, SENDS + 1).foldl(SESSIONS.fold(y, (z, s) => readTail(z, f, s)), (z, _) => copy(z, f))
  }
  pure def slicePass(x: World): World = {
    val f = leader(x)
    SESSIONS.fold(compare(ask(x, f, true), f), (y, s) => through(look(y, f, s), f))
  }
  pure def rolesPass(x: World): World = SESSIONS.fold(compareRoles(x), (y, s) => through(judge(y, s), "judge"))
  pure def ownerPass(x: World, p: str): World = {
    val told = through(readAll(Set("mark", "mail", "roles").fold(x, (y, k) => deliver(y, p, k)), p), p)
    val recovered = through(remark(through(recover(told, p), p), p), p)
    val seen = through(readAll(recovered, p), p)
    val decided = through(freeze(wake(if (isTurnedDown(seen, p) or itsMarkEnded(seen, p)) giveUp(seen, p) else seen, p), p), p)
    through(mark(through(endMark(seeAgent(startAgent(decided, p), p), p), p), p), p)
  }
  pure def agentPass(x: World, s: str): World = handle(through(signIn(x, s), "sign"), s)
  pure def round(x: World): World =
    SESSIONS.fold(ownerPass(ownerPass(rolesPass(slicePass(copyAll(x))), "P"), "S"), agentPass)
  pure def allUp(x: World): World =
    Set("P", "Q", "S", "F", "G", "R", "D").fold(x, (y, p) => if (isUp(y, p)) y else start(y, p))
  pure def settle(x: World): World = {
    range(0, 4).foldl(finish(copyAll(allUp({ ...x, room: true }))), (y, _) => round(y))
  }
  // The properties of that state: no agent sleeps while mail waits, without its list or without its
  // mark, no mark stands over an agent that runs, and each agent that slept through a loss has been
  // started and has signed in. And after one pass of each owner, no mark is missing while its agent is
  // away.
  pure def restsWell(x: World): World = {
    val y = settle(x)
    val z = ownerPass(ownerPass(finish(allUp(x)), "P"), "S")
    val isLeftOpen = x.scope.exists(s => isAway(z, s) and z.marks.get(s).st == "missing" and not(z.freed.get(s)))
    val sleepsOn = x.scope.exists(s => isAway(y, s) and (y.records.get(s).st != "suspended" or
      y.posts.exists(m => m.s == s) or not(isListed(y, s)) or y.marks.get(s).st != "stands"))
    val staysMarked = x.scope.exists(s => y.records.get(s).st == "running" and y.marks.get(s).st == "stands")
    breaks(breaks(breaks(breaks({ ...x, broken: y.broken.union(z.broken) }, "frozenHearsMail", sleepsOn),
      "endNotRefusedForGood", staysMarked), "markedKeepsRole", isLeftOpen),
      "startsAfterLoss", y.owed.intersect(x.scope) != Set())
  }

  // ---- Start states: each is reached by the steps above from `ready`, and each lets begin only
  // the acts of its scene, so that a short search goes deep.
  pure val ready: World = {
    ids: STORES.mapBy(_ => 1), seqs: Map("marks" -> 2, "fanout" -> 0, "roles" -> 0, "mailbox" -> 0, "log" -> 2, "places" -> 0),
    marks: SESSIONS.mapBy(_ => NO_MARK), others: 0,
    complete: Map("a" -> { store: 1, rev: 1 }, "b" -> { store: 1, rev: 2 }),
    mail: SESSIONS.mapBy(_ => NO_ANSWER), roles: SESSIONS.mapBy(_ => NO_ANSWER),
    lists: Map("a" -> { st: "list", sig: 1, gen: 1, n: 1, log: 1, age: 0, judged: 0 },
      "b" -> { st: "list", sig: 2, gen: 1, n: 2, log: 1, age: 0, judged: 0 }),
    places: SESSIONS.mapBy(_ => { box: 1, n: 0 }), posts: Set(),
    slice: 1, passed: 2, newest: SESSIONS.mapBy(_ => 0), lease: SESSIONS.mapBy(_ => { held: true, rev: 1 }),
    records: SESSIONS.mapBy(_ => { st: "running", id: 0, gen: 1, mail: NO_ANSWER, roles: NO_ANSWER }), room: true,
    views: OWNERS.mapBy(_ => { ...NO_VIEW, known: true }), news: OWNERS.mapBy(_ => Set()),
    terms: Map("F" -> 1, "G" -> -1), asked: SLICES.mapBy(_ => { store: 1, n: 0 }), follows: SLICES.mapBy(_ => KNOWS_NONE), todo: Set("F", "G", "R").mapBy(_ => Set()),
    ops: PROCESS_OF.keys().mapBy(_ => IDLE), down: Set(),
    silent: SESSIONS.mapBy(_ => false), beat: SESSIONS.mapBy(_ => 0), awake: SESSIONS.mapBy(_ => 0), signed: Map("a" -> 1, "b" -> 2), left: SESSIONS.mapBy(_ => 0),
    nextId: 0, nextSig: 2, serial: 0, sends: 0, losses: 0, scene: "", scope: SESSIONS, age: 0,
    broken: Set(), seen: Set(), cut: SESSIONS.mapBy(_ => 0), since: SESSIONS.mapBy(_ => 0),
    freed: SESSIONS.mapBy(_ => false), used: Set(), gap: SESSIONS.mapBy(_ => false), owed: Set(), quiet: Set(), lostWakes: Set(),
  }
  pure val asleep: World = { ...settle(suspend(suspend(ready, "P"), "S")), silent: SESSIONS.mapBy(_ => true) }
  // Only session a sleeps, so its mark is the last write of its store.
  pure val alone: World = { ...settle(suspend(ready, "P")), silent: SESSIONS.mapBy(_ => true) }
  type Scene = { world: World, owners: Set[str], acts: Set[str] }
  pure val marked: World = through(mark(suspend(ready, "P"), "P"), "P")
  // The first agent has ended its session, and the second has signed in.
  pure val second: World = copy(agentPass(newAgent(through(leave(ready, "a"), "leave"), "P"), "a"), "F")
  // P has given its suspend up and is about to end the mark. Its successor Q has read all keys.
  pure val late: World = endMark(giveUp(through(readAll(through(readAll(marked, "P"), "P"), "Q"), "Q"), "P"), "P")
  pure val SCENES: str -> Scene = Map(
    "suspend" -> { world: ready, owners: Set("P"), acts: Set("suspend", "mail", "roleMail", "secondThoughts") },
    "freeze" -> { world: marked, owners: Set("P"), acts: Set("suspend", "mail", "roleMail", "reader") },
    "slice" -> { world: marked, owners: Set("P"), acts: Set("suspend", "mail", "slice") },
    "wake" -> { world: asleep, owners: Set("P"), acts: Set("suspend", "mail", "roleMail", "reader", "slice", "machines", "placeAges") },
    "logLoss" -> { world: ready, owners: Set("P"), acts: Set("suspend", "mail", "lose", "slice", "secondThoughts") },
    "owner" -> { world: marked, owners: Set("P", "Q"), acts: Set("suspend", "mail", "stopOwner", "marksAge", "operator", "claim", "secondThoughts") },
    "loss" -> { world: asleep, owners: Set("P", "Q"), acts: Set("mail", "lose", "stopOwner", "claim", "placeAges") },
    "lossInSuspend" -> { world: marked, owners: Set("P", "Q"), acts: Set("suspend", "mail", "lose", "claim", "secondThoughts") },
    "lossInSlice" -> { world: asleep, owners: Set("P"), acts: Set("mail", "lose", "slice", "placeAges") },
    "late" -> { world: late, owners: Set("P", "Q"), acts: Set("suspend", "claim", "secondThoughts", "steal") },
    "quiet" -> { world: alone, owners: Set("P", "Q"), acts: Set("suspend", "mail", "loseQuietly", "stopOwner", "claim", "machines") },
    "owners" -> { world: asleep, owners: Set("P", "S"), acts: Set("lose", "stopOwner", "claim") },
    "gone" -> { world: asleep, owners: Set("P", "Q"), acts: Set("lose", "stopOwner", "claim", "close") },
    "roles" -> { world: asleep, owners: Set("P"), acts: Set("suspend", "roleMail", "claim", "stopRoles", "operator") },
    "outage" -> { world: asleep, owners: Set("P"), acts: Set("mail", "listAges", "stopReads", "lose") },
    "agents" -> { world: second, owners: Set("P", "Q"), acts: Set("suspend", "mail", "leave", "marksAge", "lose") },
    "leaves" -> { world: marked, owners: Set("P"), acts: Set("suspend", "mail", "leave", "listAges", "slice") },
    "room" -> { world: { ...ready, others: 3 }, owners: Set("P", "S"), acts: Set("suspend", "others", "operator") }
  )

  var w: World
  // In a search a step that changes nothing is none. In a scripted run a refused act is a step too,
  // since a fault may let it pass.
  action act(x: World): bool = all { x != w, w' = { ...x, age: x.age + 1 } }
  action do(x: World): bool = w' = x
  action begins(scene: str): bool = w' = { ...SCENES.get(scene).world, scene: scene, scope: SCENES.get(scene).owners.map(sessionOf) }
  action init = {
    nondet scene = SCENES.keys().oneOf()
    begins(scene)
  }

  // Each group offers what the state can allow, so that few choices of a search are wasted. The acts
  // themselves decide.
  def owners: Set[str] = SCENES.get(w.scene).owners
  def sessions: Set[str] = owners.map(p => sessionOf(p))
  def offered(cause: str): bool = SCENES.get(w.scene).acts.contains(cause)
  action goesOn = {
    nondet t = PROCESS_OF.keys().filter(k => w.ops.get(k).kind != "idle").oneOf()
    act(advance(w, t))
  }
  def ownerChoices(p: str): Set[str] = {
    val s = sessionOf(p)
    val st = w.records.get(s).st
    val base = if (w.complete.get(s).store != w.ids.get("marks")) Set("recover")
      else if (isAway(w, s) and w.views.get(p).mark.st == "missing") Set("remark") else Set()
    if (not(owns(w, p))) Set()
    else if (st == "running") base
      .union(if (offered("suspend")) Set("suspend") else Set())
      .union(if (w.views.get(p).mark.st == "stands") Set("end") else Set())
      .union(if (w.left.get(s) > 0) Set("new") else Set())
    else if (st == "suspending") base.union(if (isTurnedDown(w, p) or itsMarkEnded(w, p)) Set("giveUp")
      else if (itsMarkStands(w, p)) Set("freeze") else Set("mark"))
    else if (st == "suspended") base.union(Set("wake"))
    else base.union(if (st == "starting") Set("start") else if (w.signed.get(s) > 0) Set("see") else Set())
  }
  action ownerActs = {
    nondet p = owners.filter(o => ownerChoices(o) != Set()).oneOf()
    nondet choice = ownerChoices(p).oneOf()
    if (choice == "recover") act(recover(w, p))
    else if (choice == "remark") act(remark(w, p))
    else if (choice == "suspend") act(suspend(w, p))
    else if (choice == "end") act(endMark(w, p))
    else if (choice == "new") act(newAgent(w, p))
    else if (choice == "mark") act(mark(w, p))
    else if (choice == "freeze") act(freeze(w, p))
    else if (choice == "giveUp") act(giveUp(w, p))
    else if (choice == "wake") act(wake(w, p))
    else if (choice == "start") act(startAgent(w, p))
    else act(seeAgent(w, p))
  }
  action ownerHears = {
    nondet p = owners.filter(o => w.news.get(o) != Set()).oneOf()
    nondet key = w.news.get(p).oneOf()
    act(deliver(w, p, key))
  }
  def serviceChoices(s: str): Set[str] =
    (if (w.passed < w.seqs.get("log")) Set("copy") else Set())
      .union(if (w.newest.get(s) < 0) Set("tail") else Set())
      .union(if (SLICES.exists(f => isUp(w, f) and w.asked.get(f) != { store: w.ids.get("marks"), n: w.seqs.get("marks") })) Set("ask") else Set())
      .union(if (SLICES.exists(f => isIdle(w, f) and leads(w, f) and w.todo.get(f).contains(s))) Set("look") else Set())
      .union(if (isIdle(w, "judge") and w.todo.get("R").contains(s)) Set("judge") else Set())
      .union(if (isIdle(w, "sign") and (w.signed.get(s) == 0 or not(isListed(w, s)))) Set("sign") else Set())
      .union(if (w.newest.get(s) > w.places.get(s).n or w.posts.exists(m => m.s == s and m.role)) Set("handle") else Set())
  action servicesAct = {
    nondet s = sessions.filter(k => serviceChoices(k) != Set()).oneOf()
    nondet choice = serviceChoices(s).oneOf()
    if (choice == "copy") act(copy(w, leader(w)))
    else if (choice == "tail") act(readTail(w, leader(w), s))
    else if (choice == "ask") { nondet f = SLICES.oneOf()
      act(ask(w, f, false)) }
    else if (choice == "look") act(look(w, leader(w), s))
    else if (choice == "judge") act(judge(w, s))
    else if (choice == "sign") act(signIn(w, s))
    else act(handle(w, s))
  }
  // What each part does from time to time, whether or not anything has changed.
  action passes = any {
    { nondet p = owners.oneOf()
      act(readAll(w, p)) },
    { nondet s = sessions.oneOf()
      act(renew(w, s)) },
    act(compare(w, leader(w))),
    act(ask(w, leader(w), true)),
    act(compareRoles(w)),
  }
  action stops(processes: Set[str]): bool = {
    nondet p = processes.oneOf()
    if (isUp(w, p)) act(stop(w, p)) else act(start(w, p))
  }
  def worldChoices: Set[str] = SCENES.get(w.scene).acts.filter(cause =>
    if (cause == "suspend") false
    else if (cause == "mail") w.sends < SENDS
    else if (cause == "roleMail") w.sends < SENDS and isIdle(w, "send")
    else if (cause == "claim") isIdle(w, "claim") and sessions.exists(s => w.lease.get(s).held)
    else if (cause == "lose") w.losses < LOSSES
    else if (cause == "loseQuietly") w.losses < LOSSES
    else if (cause == "steal") RIVALS.keys().exists(p => w.ops.get(p).kind == "read")
    else if (cause == "placeAges") sessions.exists(s => frozen(w, s) and w.places.get(s).box > 0)
    else if (cause == "marksAge") sessions.exists(s => w.marks.get(s).st == "ended" or w.posts.exists(m => m.s == s and m.c > 0))
    else if (cause == "secondThoughts") owners.exists(p => owns(w, p) and w.records.get(sessionOf(p)).st == "suspending")
    else true)
  action ofSession(cause: str, s: str): bool =
    if (cause == "mail") act(publish(w, s))
    else if (cause == "roleMail") act(send(w, s))
    else if (cause == "claim") act(if (w.silent.get(s)) claim(w, s) else goSilent(w, s))
    else if (cause == "leave") act(leave(w, s))
    else if (cause == "operator") act(operatorEnds(w, s))
    else if (cause == "placeAges") act(expirePlace(w, s))
    else if (cause == "loseQuietly") any { act(loseQuietly(w, s)), act(loseWake(w, s)) }
    else if (cause == "marksAge") act(if (w.marks.get(s).st == "ended") expireEnd(w, s) else expireCopies(w, s))
    else act(if (not(w.silent.get(s))) goSilent(w, s)
      else if (w.lists.get(s).age == 0 and w.lists.get(s).st == "list") ageList(w, s) else expireEntry(w, s))
  action worldActs = {
    nondet cause = worldChoices.oneOf()
    if (cause == "slice") any { stops(SLICES), { nondet f = SLICES.oneOf()
      act(takeOver(w, f)) } }
    else if (cause == "steal") { nondet t = RIVALS.keys().filter(k => w.ops.get(k).kind == "read").oneOf()
      act(steal(w, t)) }
    else if (cause == "reader") { nondet p = owners.oneOf()
      act(breakReader(w, p)) }
    else if (cause == "secondThoughts") { nondet p = owners.oneOf()
      act(giveUp(w, p)) }
    else if (cause == "others") { nondet t = Set("X", "Y").oneOf()
      act(markOther(w, t)) }
    else if (cause == "lose") any { act(lose(w, STORES)), act(restoreLog(w)), act(lose(w, Set("fanout", "mailbox"))),
      { nondet store = STORES.oneOf()
        act(lose(w, Set(store))) } }
    else if (cause == "machines") act(changeRoom(w))
    else if (cause == "close") act(operatorCloses(w))
    else if (cause == "stopOwner") stops(owners)
    else if (cause == "stopRoles") stops(Set("R"))
    else if (cause == "stopReads") stops(Set("D"))
    else { nondet s = sessions.oneOf()
      ofSession(cause, s) }
  }
  action step = if (w.age % 16 == 15) w' = { ...restsWell(w), age: w.age + 1 }
    else any { goesOn, goesOn, ownerActs, ownerHears, servicesAct, passes, worldActs }

  // ---- Properties. Each names the requirement that it proves (README.md).
  def holds(property: str): bool = not(w.broken.contains(property))
  val frozenMissedNothing = holds("frozenMissedNothing")
  val markedKeepsRole = holds("markedKeepsRole")
  val workingKeepsRole = holds("workingKeepsRole")
  val endHolds = holds("endHolds")
  val lateEndHarmless = holds("lateEndHarmless")
  val listStays = holds("listStays")
  val wakesTold = holds("wakesTold")
  val startsAfterLoss = holds("startsAfterLoss")
  val frozenHearsMail = holds("frozenHearsMail")
  val endNotRefusedForGood = holds("endNotRefusedForGood")

  // ---- The situations that a search must reach.
  observation agentFrozen = SESSIONS.exists(s => w.records.get(s).st == "suspended")
  observation mailBeforeAnswers = w.seen.contains("mailBeforeAnswers")
  observation mailBetweenAnswers = w.seen.contains("mailBetweenAnswers")
  observation mailAfterAnswers = w.seen.contains("mailAfterAnswers")
  observation mailBeforeFreeze = w.seen.contains("mailBeforeFreeze")
  observation takeoverBesidePausedOwner = w.seen.contains("takeoverBesidePausedOwner")
  observation lostMarkQuietly = w.quiet != Set()
  observation lostWakeQuietly = w.lostWakes != Set()
  observation lostMarks = w.seen.contains("lostMarks")
  observation lostFanout = w.seen.contains("lostFanout")
  observation lostRoles = w.seen.contains("lostRoles")
  observation lostMailbox = w.seen.contains("lostMailbox")
  observation lostLog = w.seen.contains("lostLog")
  observation lostPlaces = w.seen.contains("lostPlaces")
  observation lostAll = w.seen.contains("lostAll")
  observation roleTakenAfterOwnerGone = w.seen.contains("roleTakenAfterOwnerGone")
  observation listEndsInOutage = w.seen.contains("listEndsInOutage")
  observation secondAgentMarked = w.marks.get("a").st == "stands" and w.marks.get("a").gen == 2
}
