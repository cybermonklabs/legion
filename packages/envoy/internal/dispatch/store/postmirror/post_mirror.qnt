// -*- mode: Bluespec; -*-
/// The mirror of a moved post's two sides while the base and release 1 serve one database.
///
/// A moved post is a message of the base and the comment of the same id. The mirror triggers
/// (migrations 20261227170023 to 20261227170055 and 20261227170106 to 20261227170108, functions
/// in 20261227170020 and 20261227170104, armed by 20261227170109) carry each write of one side to
/// the other in the writer's transaction, under its mirroring guard; the copy
/// (store.CopyMovedPosts, after the migrations) and release 1's vector copy
/// (docs.CopyMovedEmbeddings) carry what the base wrote before. The model holds, for two moved
/// posts and one post with no message side, each side's row, attempts, reference-queue mark and
/// window, each build's open transaction, and each copy's progress; the README names the rest.
module post_mirror {
  // ---------------------------------------------------------------------------------------------
  // Names and bounds.
  // ---------------------------------------------------------------------------------------------

  /// A moved post on an issue: its reference-queue mark is a pair.
  pure val P1 = "p1"
  /// A moved direct post to a session, with attempts: its mark is owed on the comment side alone.
  pure val P2 = "p2"
  /// A post release 1 writes that starts a direct conversation: it has no message side.
  pure val D = "d"
  pure val MOVED = Set(P1, P2)
  pure val POSTS = Set(P1, P2, D)
  pure val ON_ISSUE = Set(P1)
  pure val WITH_ATTEMPTS = Set(P2, D)
  pure val TARGET_A = "session:s1"
  pure val TARGET_B = "role:reviewer"
  pure val TARGETS = Set(TARGET_A, TARGET_B)

  pure val MESSAGE = "message"
  pure val COMMENT = "comment"
  pure val SIDES = Set(MESSAGE, COMMENT)

  pure val BASE = "base"
  pure val RELEASE1 = "release1"
  pure val BUILDS = Set(BASE, RELEASE1)

  /// The writes: the base's on the message side, release 1's on the comment side.
  pure val EDIT = "edit"
  pure val DELETE = "delete"
  pure val NEW_ATTEMPT = "attempt"
  pure val SETTLE = "settle"
  pure val TAKE = "take"
  pure val WITHDRAW = "withdraw"
  pure val KINDS = Set(EDIT, DELETE, NEW_ATTEMPT, SETTLE, TAKE, WITHDRAW)
  pure def kindsOf(b: str): Set[str] =
    if (b == BASE) Set(EDIT, DELETE, NEW_ATTEMPT, SETTLE) else Set(EDIT, DELETE, NEW_ATTEMPT, TAKE, WITHDRAW)

  /// An attempt's state: the relay's settle sends it, the session takes it, release 1 withdraws it.
  pure val PENDING = "pending"
  pure val SENT = "sent"
  pure val TAKEN = "taken"
  pure val WITHDRAWN = "withdrawn"

  /// The tables a trigger mirrors: the post's row, one attempt, the reference-queue mark.
  pure val ROW = "row"
  pure val ATTEMPT = "attempt"
  pure val OWED = "owed"

  /// The copies, in the order the copy's steps run: messages to comments, the pending windows'
  /// twins, the attempts, the marks with the rest of the copy, then release 1's vectors.
  pure val ROWS = "rows"
  pure val WINDOWS = "windows"
  pure val ATTEMPTS = "attempts"
  pure val MARKS = "marks"
  pure val VECTORS = "vectors"
  pure val WAITING = "waiting"
  pure val RUNNING = "running"
  pure val DONE = "done"

  /// Body versions an edit writes, 1 to MAX_BODY; a deleted row's body is -1.
  pure val MAX_BODY = 2
  pure val MAX_ATTEMPTS = 2
  pure val MAX_POST_ATTEMPTS = 4

  // ---------------------------------------------------------------------------------------------
  // Types.
  // ---------------------------------------------------------------------------------------------

  type Row = { stands: bool, body: int, deleted: bool }
  /// A window's row: whether it holds the vector of its text, and whether the parking holds it
  /// from every scan (next_attempt_at at 9999-12-31).
  type Window = { stands: bool, vector: bool, parked: bool }
  type Address = { target: str, number: int }
  type Attempt = { address: Address, assigned: bool, state: str, session: str }
  type Side = { row: Row, attempts: int -> Attempt, owed: bool, window: Window }
  /// A trigger to fire in the writer's transaction: the table it mirrors, the side written, the
  /// attempt, and whether the mirroring guard was on when that side was written.
  type Fire = { table: str, side: str, attempt: int, guarded: bool }
  /// A build's open transaction: its one post, that post's two sides as the transaction sees them,
  /// the triggers still to fire, the mirror's entries under its own guard, and whether it owed.
  type Tx = { open: bool, post: str, message: Side, comment: Side, firing: Set[Fire], echoes: int, owes: bool }

  pure val NO_ROW: Row = { stands: false, body: 0, deleted: false }
  pure val NO_WINDOW: Window = { stands: false, vector: false, parked: false }
  pure val NO_ATTEMPTS: int -> Attempt = Map()
  pure val NO_SIDE: Side = { row: NO_ROW, attempts: NO_ATTEMPTS, owed: false, window: NO_WINDOW }
  pure val NO_FIRES: Set[Fire] = Set()
  pure val IDLE: Tx = { open: false, post: "", message: NO_SIDE, comment: NO_SIDE, firing: NO_FIRES, echoes: 0, owes: false }

  // ---------------------------------------------------------------------------------------------
  // State.
  // ---------------------------------------------------------------------------------------------

  /// Each side of each post as committed.
  var db: (str, str) -> Side
  var txs: str -> Tx
  var copies: str -> str
  /// The message rows the running copy of messages read at its start.
  var snapshot: str -> Row
  /// The drains that indexed each moved post since the last write that owed it.
  var indexed: str -> int
  /// The mirror's entries under its own guard, committed.
  var echoes: int
  /// The moved posts a write committed on while the copy of messages ran.
  var duringCopy: Set[str]
  var nextBody: int

  var origins: (str, int) -> Address
  var routePhase: int
  // ---------------------------------------------------------------------------------------------
  // The rules the SQL states.
  // ---------------------------------------------------------------------------------------------

  pure def other(s: str): str = if (s == MESSAGE) COMMENT else MESSAGE
  pure def ownSide(b: str): str = if (b == BASE) MESSAGE else COMMENT
  pure def eligible(w: Window): bool = w.stands and not(w.vector) and not(w.parked)
  pure def sideOf(t: Tx, s: str): Side = if (s == MESSAGE) t.message else t.comment
  pure def withSide(t: Tx, s: str, v: Side): Tx = if (s == MESSAGE) { ...t, message: v } else { ...t, comment: v }

  /// A mirror trigger runs only outside the mirroring guard: a write the mirror makes fires none.
  pure def triggerRuns(guarded: bool): bool = not(guarded)

  /// A body write owes the post's reference-queue mark on its own side: a comment always, a
  /// message only on an issue (messages_refs_grammar_owed).
  pure def owesOn(p: str, s: str): bool = s == COMMENT or ON_ISSUE.contains(p)

  /// The mark is a pair only for a moved post on an issue (mirror_owed).
  pure def marksPair(p: str): bool = MOVED.contains(p) and ON_ISSUE.contains(p)

  /// A write that changes a moved direct post's comment row owes its mark, the mirror's and the
  /// copy's writes too: the mark is owed on the comment side alone, and its message's write owed
  /// none (the owed-record triggers' exception to the guard, 20261227170021).
  pure def owesUnpaired(p: str, before: Row, after: Row): bool = not(marksPair(p)) and after != before

  pure def localNext(side: Side, target: str): int =
    side.attempts.keys().fold(1, (count, k) => count + (if (side.attempts.get(k).address.target == target) 1 else 0))

  pure def allocatedAddress(side: Side, target: str): Address = { target: target, number: localNext(side, target) }

  pure def committedAttempts(attempts: int -> Attempt): int -> Attempt = attempts

  pure def allowed(side: Side, p: str, kind: str, k: int, target: str, body: int): bool = and {
    side.row.stands,
    not(side.row.deleted),
    if (kind == EDIT) body <= MAX_BODY
    else if (kind == DELETE) true
    else if (kind == NEW_ATTEMPT) WITH_ATTEMPTS.contains(p) and k == side.attempts.keys().size() + 1
      and k <= MAX_POST_ATTEMPTS and localNext(side, target) <= MAX_ATTEMPTS
    else if (kind == SETTLE) side.attempts.keys().contains(k) and side.attempts.get(k).state == PENDING
    else if (kind == TAKE) side.attempts.keys().contains(k) and side.attempts.get(k).state == SENT
      and side.attempts.keys().forall(j => side.attempts.get(j).state != TAKEN)
    else side.attempts.keys().contains(k) and Set(PENDING, SENT).contains(side.attempts.get(k).state),
  }

  pure def written(side: Side, kind: str, k: int, target: str, body: int): Side =
    if (kind == EDIT) { ...side, row: { ...side.row, body: body } }
    else if (kind == DELETE) { ...side, row: { ...side.row, body: -1, deleted: true } }
    else if (kind == NEW_ATTEMPT) { ...side, attempts: side.attempts.put(k,
      { address: allocatedAddress(side, target), assigned: true, state: PENDING, session: "s1" }) }
    else {
      val attempt = side.attempts.get(k)
      val state = if (kind == SETTLE) SENT else if (kind == TAKE) TAKEN else WITHDRAWN
      { ...side, attempts: side.attempts.set(k, { ...attempt, state: state }) }
    }

  /// The triggers a write fires: a moved post's row or attempt trigger, and its mark's where the
  /// mark is a pair. A post with no message side is no moved post: every trigger returns for it.
  pure def writeFires(p: str, s: str, kind: str, n: int, owes: bool): Set[Fire] =
    if (not(MOVED.contains(p))) NO_FIRES
    else {
      val mirroredItem = if (kind == EDIT or kind == DELETE) { table: ROW, side: s, attempt: 0, guarded: false }
                         else { table: ATTEMPT, side: s, attempt: n, guarded: false }
      if (owes and marksPair(p)) Set(mirroredItem, { table: OWED, side: s, attempt: 0, guarded: false }) else Set(mirroredItem)
    }

  pure def copyItem(f: Fire, src: Side, dst: Side): Side =
    if (f.table == ROW) { ...dst, row: src.row }
    else if (f.table == ATTEMPT) { ...dst, attempts: dst.attempts.put(f.attempt, src.attempts.get(f.attempt)) }
    else { ...dst, owed: src.owed }

  pure def assignedAttempts(attempts: int -> Attempt): int -> Attempt =
    attempts.keys().mapBy(k => { ...attempts.get(k), assigned: true })

  /// A message the copy has not reached is carried whole first: its row, its attempts, and its
  /// mark where the mark is a pair (mirror_carry_message).
  pure def carryWhole(p: str, src: Side, dst: Side): Side =
    { ...dst, row: src.row, attempts: assignedAttempts(src.attempts), owed: if (marksPair(p)) src.owed else dst.owed }

  pure def toComment(p: str, f: Fire, src: Side, dst: Side): Side = {
    val wrote = copyItem(f, src, if (dst.row.stands) dst else carryWhole(p, src, dst))
    { ...wrote, owed: wrote.owed or owesUnpaired(p, dst.row, wrote.row) }
  }

  pure def toMessage(f: Fire, src: Side, dst: Side): Side = copyItem(f, src, dst)

  pure def mirrored(p: str, f: Fire, src: Side, dst: Side): Side =
    if (f.side == MESSAGE) toComment(p, f, src, dst) else toMessage(f, src, dst)

  /// A drain's settle reaches the twin of a paired mark (mirror_owed on the delete).
  pure def settleTwin(twin: Side): Side = { ...twin, owed: false }

  /// A batch of the copy of messages writes each comment from its message row as it locks it
  /// (`for share`), so a write that committed after the batch's snapshot is the one it reads.
  pure def copySource(current: Row, read: Row): Row = current

  /// The copy's park-and-twin step, after the copy of messages, parks each pending
  /// message window, and gives it a comment twin with no vector where the comment side has none; a
  /// window embedded before it already reached its twin through the windows' mirror, which stands
  /// from before the arm.
  pure def parkMessage(w: Window): Window = if (w.stands and not(w.vector)) { ...w, parked: true } else w
  pure def twinOfPending(m: Window, c: Window): Window =
    if (m.stands and not(m.vector) and not(c.stands)) { stands: true, vector: false, parked: false } else c

  /// The vector copy gives a message window's vector to a comment twin that is missing or holds
  /// none (docs.CopyMovedEmbeddings).
  pure def copiedVector(m: Window, c: Window): Window =
    if (m.stands and m.vector and (not(c.stands) or not(c.vector))) { stands: true, vector: true, parked: c.stands and c.parked } else c

  // ---------------------------------------------------------------------------------------------
  // Derived state.
  // ---------------------------------------------------------------------------------------------

  val migrated = copies.get(MARKS) == DONE
  val copied = copies.keys().forall(c => copies.get(c) == DONE)
  /// Release 1 serves once the copy is done, after every migration of the release; the base serves
  /// throughout.
  def served(b: str): bool = b == BASE or migrated
  def lockedBy(p: str): bool = BUILDS.exists(b => txs.get(b).open and txs.get(b).post == p)
  val anyOpen = BUILDS.exists(b => txs.get(b).open)

  // ---------------------------------------------------------------------------------------------
  // Actions.
  // ---------------------------------------------------------------------------------------------

  action init = all {
    db' = Map(
      (P1, MESSAGE) -> { row: { stands: true, body: 0, deleted: false }, attempts: NO_ATTEMPTS, owed: true,
                         window: { stands: true, vector: false, parked: false } },
      (P1, COMMENT) -> NO_SIDE,
      (P2, MESSAGE) -> { row: { stands: true, body: 0, deleted: false },
                         attempts: Map(1 -> { address: { target: TARGET_A, number: 1 }, assigned: false, state: PENDING, session: "s1" }), owed: false,
                         window: { stands: true, vector: true, parked: false } },
      (P2, COMMENT) -> NO_SIDE,
      (D, MESSAGE) -> NO_SIDE,
      (D, COMMENT) -> { row: { stands: true, body: 0, deleted: false },
                        attempts: Map(1 -> { address: { target: TARGET_A, number: 1 }, assigned: true, state: SENT, session: "s1" }), owed: true,
                        window: NO_WINDOW },
    ),
    txs' = BUILDS.mapBy(b => IDLE),
    copies' = Set(ROWS, WINDOWS, ATTEMPTS, MARKS, VECTORS).mapBy(c => WAITING),
    snapshot' = MOVED.mapBy(p => NO_ROW),
    indexed' = MOVED.mapBy(p => 0),
    echoes' = 0,
    duringCopy' = Set(),
    nextBody' = 1,
    origins' = Map((P2, 1) -> { target: TARGET_A, number: 1 }, (D, 1) -> { target: TARGET_A, number: 1 }),
    routePhase' = 0,
  }

  /// A build opens its transaction and writes one statement on its own side of post p; the
  /// statement's own owed-record trigger owes the mark on that side.
  action write(b: str, p: str, kind: str, n: int, target: str): bool = {
    val s = ownSide(b)
    val before = db.get((p, s))
    val owes = (kind == EDIT or kind == DELETE) and owesOn(p, s)
    val after = { ...written(before, kind, n, target, nextBody), owed: before.owed or owes }
    val opened = { ...IDLE, open: true, post: p, message: db.get((p, MESSAGE)), comment: db.get((p, COMMENT)),
                   firing: writeFires(p, s, kind, n, owes), owes: owes }
    all {
      served(b),
      not(txs.get(b).open),
      not(lockedBy(p)),
      kindsOf(b).contains(kind),
      allowed(before, p, kind, n, target, nextBody),
      txs' = txs.set(b, withSide(opened, s, after)),
      nextBody' = if (kind == EDIT) nextBody + 1 else nextBody,
      origins' = if (kind == NEW_ATTEMPT) origins.put((p, n), allocatedAddress(before, target)) else origins,
      routePhase' = routePhase,
      db' = db,
      copies' = copies,
      snapshot' = snapshot,
      indexed' = indexed,
      echoes' = echoes,
      duringCopy' = duringCopy,
    }
  }

  /// One trigger fires in the writer's transaction. Outside the guard it sets the guard, writes the
  /// twin of what it mirrors where the twin differs, and sets the guard back; the twin's own
  /// trigger then fires under the guard.
  action fire(b: str, f: Fire): bool = {
    val t = txs.get(b)
    val twinSide = other(f.side)
    val dst = sideOf(t, twinSide)
    val src = sideOf(t, f.side)
    val assigned = if (f.side == MESSAGE and triggerRuns(f.guarded)) {
      if (not(dst.row.stands)) { ...src, attempts: assignedAttempts(src.attempts) }
      else if (f.table == ATTEMPT) { ...src, attempts: src.attempts.set(f.attempt, { ...src.attempts.get(f.attempt), assigned: true }) }
      else src
    } else src
    val wrote = if (triggerRuns(f.guarded)) mirrored(t.post, f, assigned, dst) else dst
    val echo = if (wrote != dst and triggerRuns(true)) Set({ table: f.table, side: twinSide, attempt: f.attempt, guarded: true }) else NO_FIRES
    all {
      t.open,
      t.firing.contains(f),
      txs' = txs.set(b, { ...withSide(withSide(t, f.side, assigned), twinSide, wrote), firing: t.firing.exclude(Set(f)).union(echo),
                          echoes: t.echoes + (if (f.guarded and triggerRuns(f.guarded)) 1 else 0) }),
      db' = db,
      copies' = copies,
      snapshot' = snapshot,
      indexed' = indexed,
      echoes' = echoes,
      duringCopy' = duringCopy,
      nextBody' = nextBody,
      origins' = origins,
      routePhase' = routePhase,
    }
  }

  /// A build commits its transaction once every trigger fired.
  action commit(b: str): bool = {
    val t = txs.get(b)
    all {
      t.open,
      t.firing == NO_FIRES,
      db' = db.set((t.post, MESSAGE), { ...t.message, attempts: committedAttempts(t.message.attempts) })
        .set((t.post, COMMENT), { ...t.comment, attempts: committedAttempts(t.comment.attempts) }),
      txs' = txs.set(b, IDLE),
      indexed' = if (MOVED.contains(t.post) and (t.owes or (t.comment.owed and not(db.get((t.post, COMMENT)).owed)))) indexed.set(t.post, 0)
                 else indexed,
      echoes' = echoes + t.echoes,
      duringCopy' = if (copies.get(ROWS) == RUNNING and MOVED.contains(t.post)) duringCopy.union(Set(t.post)) else duringCopy,
      copies' = copies,
      snapshot' = snapshot,
      nextBody' = nextBody,
      origins' = origins,
      routePhase' = routePhase,
    }
  }

  /// A build's drain claims post p's mark on side s, indexes the post and settles the mark, in one
  /// transaction: the base drains either side, release 1 the comment side.
  action drain(b: str, p: str, s: str): bool = {
    val own = { ...db.get((p, s)), owed: false }
    val twin = db.get((p, other(s)))
    val reached = if (marksPair(p) and s == MESSAGE and not(twin.row.stands)) carryWhole(p, own, twin) else twin
    val twinAfter = if (marksPair(p)) settleTwin(reached) else twin
    all {
      served(b),
      b == RELEASE1 implies s == COMMENT,
      db.get((p, s)).owed,
      not(lockedBy(p)),
      db' = db.set((p, s), own).set((p, other(s)), twinAfter),
      indexed' = if (MOVED.contains(p)) indexed.set(p, indexed.get(p) + 1) else indexed,
      echoes' = echoes + (if (twinAfter != twin and triggerRuns(true)) 1 else 0),
      txs' = txs,
      copies' = copies,
      snapshot' = snapshot,
      duringCopy' = duringCopy,
      nextBody' = nextBody,
      origins' = origins,
      routePhase' = routePhase,
    }
  }

  /// A build's embed scan claims post p's eligible window on side s and writes its vector, which
  /// the windows' mirror, standing before the copy, carries to the twin once the post's comment
  /// stands: the base scans either side, release 1 the comment side.
  action embed(b: str, p: str, s: str): bool = {
    val own = db.get((p, s))
    val twin = db.get((p, other(s)))
    val twinAfter = if (db.get((p, COMMENT)).row.stands) { ...twin, window: { stands: true, vector: true, parked: twin.window.stands and twin.window.parked } }
                    else twin
    all {
      served(b),
      b == RELEASE1 implies s == COMMENT,
      MOVED.contains(p),
      eligible(own.window),
      not(lockedBy(p)),
      db' = db.set((p, s), { ...own, window: { ...own.window, vector: true } }).set((p, other(s)), twinAfter),
      echoes' = echoes + (if (twinAfter != twin and triggerRuns(true)) 1 else 0),
      txs' = txs,
      copies' = copies,
      snapshot' = snapshot,
      indexed' = indexed,
      duringCopy' = duringCopy,
      nextBody' = nextBody,
      origins' = origins,
      routePhase' = routePhase,
    }
  }

  /// A batch of the copy of messages starts its statement: its snapshot holds the message rows
  /// committed now.
  action copyStart: bool = all {
    copies.get(ROWS) == WAITING,
    copies' = copies.set(ROWS, RUNNING),
    snapshot' = MOVED.mapBy(p => db.get((p, MESSAGE)).row),
    duringCopy' = Set(),
    db' = db,
    txs' = txs,
    indexed' = indexed,
    echoes' = echoes,
    nextBody' = nextBody,
    origins' = origins,
    routePhase' = routePhase,
  }

  /// The batch writes each moved post's comment row and commits. Its statement waits for any open
  /// writer of a row it locks, so it ends with no transaction open.
  action copyEnd: bool = all {
    copies.get(ROWS) == RUNNING,
    not(anyOpen),
    copies' = copies.set(ROWS, DONE),
    db' = MOVED.fold(db, (acc, p) => {
      val c = acc.get((p, COMMENT))
      val row = copySource(acc.get((p, MESSAGE)).row, snapshot.get(p))
      acc.set((p, COMMENT), { ...c, row: row, owed: c.owed or owesUnpaired(p, c.row, row) })
    }),
    snapshot' = snapshot,
    duringCopy' = duringCopy,
    txs' = txs,
    indexed' = indexed,
    echoes' = echoes,
    nextBody' = nextBody,
    origins' = origins,
    routePhase' = routePhase,
  }

  action copyWindows: bool = all {
    copies.get(ROWS) == DONE,
    copies.get(WINDOWS) == WAITING,
    not(anyOpen),
    copies' = copies.set(WINDOWS, DONE),
    db' = MOVED.fold(db, (acc, p) => {
      val m = acc.get((p, MESSAGE))
      val c = acc.get((p, COMMENT))
      acc.set((p, MESSAGE), { ...m, window: parkMessage(m.window) })
         .set((p, COMMENT), { ...c, window: twinOfPending(m.window, c.window) })
    }),
    snapshot' = snapshot,
    duringCopy' = duringCopy,
    txs' = txs,
    indexed' = indexed,
    echoes' = echoes,
    nextBody' = nextBody,
    origins' = origins,
    routePhase' = routePhase,
  }

  action copyAttempts: bool = all {
    copies.get(WINDOWS) == DONE,
    copies.get(ATTEMPTS) == WAITING,
    not(anyOpen),
    copies' = copies.set(ATTEMPTS, DONE),
    db' = MOVED.fold(db, (acc, p) => {
      val attempts = assignedAttempts(acc.get((p, MESSAGE)).attempts)
      acc.set((p, MESSAGE), { ...acc.get((p, MESSAGE)), attempts: attempts })
         .set((p, COMMENT), { ...acc.get((p, COMMENT)), attempts: attempts })
    }),
    snapshot' = snapshot,
    duringCopy' = duringCopy,
    txs' = txs,
    indexed' = indexed,
    echoes' = echoes,
    nextBody' = nextBody,
    origins' = origins,
    routePhase' = routePhase,
  }

  action copyOwed: bool = all {
    copies.get(ATTEMPTS) == DONE,
    copies.get(MARKS) == WAITING,
    not(anyOpen),
    copies' = copies.set(MARKS, DONE),
    db' = MOVED.filter(p => marksPair(p)).fold(db, (acc, p) =>
      acc.set((p, COMMENT), { ...acc.get((p, COMMENT)), owed: acc.get((p, MESSAGE)).owed })),
    snapshot' = snapshot,
    duringCopy' = duringCopy,
    txs' = txs,
    indexed' = indexed,
    echoes' = echoes,
    nextBody' = nextBody,
    origins' = origins,
    routePhase' = routePhase,
  }

  action copyVectors: bool = all {
    copies.get(MARKS) == DONE,
    copies.get(VECTORS) == WAITING,
    not(anyOpen),
    copies' = copies.set(VECTORS, DONE),
    db' = MOVED.fold(db, (acc, p) => acc.set((p, COMMENT),
      { ...acc.get((p, COMMENT)), window: copiedVector(acc.get((p, MESSAGE)).window, acc.get((p, COMMENT)).window) })),
    snapshot' = snapshot,
    duringCopy' = duringCopy,
    txs' = txs,
    indexed' = indexed,
    echoes' = echoes,
    nextBody' = nextBody,
    origins' = origins,
    routePhase' = routePhase,
  }

  action route: bool = all {
    migrated,
    not(lockedBy(P2)),
    routePhase < 3,
    db.get((P2, COMMENT)).attempts.keys().exists(k => db.get((P2, COMMENT)).attempts.get(k).address.target == TARGET_B),
    routePhase' = routePhase + 1,
    db' = if (routePhase == 0) db else SIDES.fold(db, (acc, side) => {
      val before = acc.get((P2, side))
      val attempts = before.attempts
      acc.set((P2, side), { ...before, attempts: attempts.keys().mapBy(k => {
        val attempt = attempts.get(k)
        if (routePhase == 2 or attempt.address.target == TARGET_B)
          { ...attempt, session: "s2" } else attempt
      }) })
    }),
    txs' = txs,
    copies' = copies,
    snapshot' = snapshot,
    indexed' = indexed,
    echoes' = echoes,
    duringCopy' = duringCopy,
    nextBody' = nextBody,
    origins' = origins,
  }

  action step = any {
    nondet writer = BUILDS.oneOf()
    nondet post = POSTS.oneOf()
    nondet kind = KINDS.oneOf()
    nondet attempt = 1.to(MAX_POST_ATTEMPTS).oneOf()
    nondet target = TARGETS.oneOf()
    write(writer, post, kind, attempt, target),
    nondet firing = BUILDS.oneOf()
    nondet fired = txs.get(firing).firing.oneOf()
    fire(firing, fired),
    nondet committer = BUILDS.oneOf()
    commit(committer),
    nondet drainer = BUILDS.oneOf()
    nondet drained = POSTS.oneOf()
    nondet drainSide = SIDES.oneOf()
    drain(drainer, drained, drainSide),
    nondet embedder = BUILDS.oneOf()
    nondet embedded = MOVED.oneOf()
    nondet embedSide = SIDES.oneOf()
    embed(embedder, embedded, embedSide),
    any { copyStart, copyEnd, copyWindows, copyAttempts, copyOwed, copyVectors },
    route,
  }

  // ---------------------------------------------------------------------------------------------
  // Properties.
  // ---------------------------------------------------------------------------------------------

  pure def sidesEqual(m: Side, c: Side, p: str): bool = and {
    m.row == c.row,
    m.attempts == c.attempts,
    m.window.stands == c.window.stands,
    m.window.vector == c.window.vector,
    marksPair(p) implies m.owed == c.owed,
  }

  /// Once every copy has run, each moved post's two sides are equal, whatever the interleaving.
  val sidesEqualAfterCopy = copied implies MOVED.forall(p => sidesEqual(db.get((p, MESSAGE)), db.get((p, COMMENT)), p))

  /// A write the mirror makes fires no further mirror.
  val noEcho = and {
    echoes == 0,
    BUILDS.forall(b => txs.get(b).echoes == 0 and txs.get(b).firing.forall(f => not(f.guarded))),
  }

  /// A write that commits while the copy of messages runs stands after it.
  val noLostWrite = copies.get(ROWS) == DONE implies duringCopy.forall(p => db.get((p, COMMENT)).row == db.get((p, MESSAGE)).row)

  /// A post with no message side gets none, committed or in a writer's transaction.
  val onlyMovedPostsMirror = and {
    db.get((D, MESSAGE)) == NO_SIDE,
    BUILDS.forall(b => txs.get(b).post == D implies txs.get(b).message == NO_SIDE),
  }

  /// After each commit a moved post on an issue that the copy of the marks reached owes on one side
  /// exactly while it owes on the other; a direct post's mark is owed on the comment side alone.
  val owedTogether = and {
    migrated implies MOVED.filter(p => marksPair(p)).forall(p => db.get((p, MESSAGE)).owed == db.get((p, COMMENT)).owed),
    POSTS.filter(p => not(ON_ISSUE.contains(p))).forall(p => not(db.get((p, MESSAGE)).owed)),
  }

  /// No drain indexes a moved post whose mark another drain settled since the write.
  val indexedOnce = MOVED.forall(p => indexed.get(p) <= 1)

  /// At most one row of each window is eligible, so each written text is embedded once.
  val embeddedOnce = MOVED.forall(p => not(eligible(db.get((p, MESSAGE)).window) and eligible(db.get((p, COMMENT)).window)))

  /// A write committed while the copy of messages ran, and the copy then committed.
  val writeDuringCopy = copies.get(ROWS) == DONE and duringCopy != Set()

  /// P1's moved comment and the vector of its window stand after the copy of messages while the
  /// park-and-twin step still waits: an embed of the message window before the park reached its
  /// twin through the windows' mirror.
  val embedBeforePark = and {
    copies.get(ROWS) == DONE,
    copies.get(WINDOWS) == WAITING,
    db.get((P1, COMMENT)).row.stands,
    db.get((P1, COMMENT)).window.vector,
  }

  val stableAttemptIdentity = {
    val originKeys = origins.keys()
    val committed = POSTS.fold(Set(), (kept, p) => {
      val side = if (MOVED.contains(p)) MESSAGE else COMMENT
      kept.union(db.get((p, side)).attempts.keys().map(k => (p, k)))
    })
    val retained = BUILDS.fold(committed, (kept, b) => {
      val t = txs.get(b)
      if (t.open) kept.union(t.message.attempts.keys().union(t.comment.attempts.keys()).map(k => (t.post, k)))
      else kept
    })
    and {
      POSTS.forall(p => {
        val views = Set(db.get((p, MESSAGE)).attempts, db.get((p, COMMENT)).attempts)
        views.forall(attempts => {
          val aliases = attempts.keys()
          and {
            aliases.forall(k => {
              val attempt = attempts.get(k)
              originKeys.contains((p, k)) and attempt.address == origins.get((p, k))
                and (not(migrated) or attempt.assigned)
            }),
            aliases.map(k => attempts.get(k).address).size() == aliases.size(),
          }
        })
      }),
      BUILDS.forall(b => {
        val t = txs.get(b)
        Set(t.message.attempts, t.comment.attempts).forall(attempts =>
          attempts.keys().forall(k =>
            originKeys.contains((t.post, k)) and attempts.get(k).address == origins.get((t.post, k))))
      }),
      originKeys.subseteq(retained),
    }
  }

  val targetLocalSeries = and {
    db.get((P2, COMMENT)).attempts.keys().contains(1),
    db.get((P2, COMMENT)).attempts.keys().exists(k =>
      db.get((P2, COMMENT)).attempts.get(k).address == { target: TARGET_B, number: 1 }
        and k != 1 and db.get((P2, MESSAGE)).attempts.keys().contains(k)
        and db.get((P2, MESSAGE)).attempts.get(k).address == origins.get((P2, k))),
    db.get((P2, MESSAGE)).attempts.get(1).address == { target: TARGET_A, number: 1 },
  }

  val mentionSessionTransition = routePhase == 3 and targetLocalSeries and stableAttemptIdentity

  // ---------------------------------------------------------------------------------------------
  // Tests.
  // ---------------------------------------------------------------------------------------------

  pure val P1_ROW = { table: ROW, side: MESSAGE, attempt: 0, guarded: false }
  pure val P1_MARK = { table: OWED, side: MESSAGE, attempt: 0, guarded: false }
  run migrateAll = copyStart.then(copyEnd).then(copyWindows).then(copyAttempts).then(copyOwed).then(copyVectors)

  /// A base edit that commits while the copy of messages runs stands in the comment after it.
  run writeDuringTheCopyStandsTest = init
    .then(copyStart)
    .then(write(BASE, P1, EDIT, 1, TARGET_A))
    .then(fire(BASE, P1_ROW))
    .then(fire(BASE, P1_MARK))
    .then(commit(BASE))
    .then(copyEnd)
    .expect(writeDuringCopy and noLostWrite and db.get((P1, COMMENT)).row.body == 1 and db.get((P1, COMMENT)).owed)

  /// A base write to a message the copy has not reached carries it whole, attempts included.
  run baseWriteCarriesThePostTest = init
    .then(write(BASE, P2, SETTLE, 1, TARGET_A))
    .then(fire(BASE, { table: ATTEMPT, side: MESSAGE, attempt: 1, guarded: false }))
    .then(commit(BASE))
    .expect(db.get((P2, COMMENT)).row == db.get((P2, MESSAGE)).row
      and db.get((P2, COMMENT)).attempts == Map(1 -> {
        address: { target: TARGET_A, number: 1 }, assigned: true, state: SENT, session: "s1" })
      and stableAttemptIdentity)

  /// A settle on either side settles the twin, so a second drain finds nothing to index.
  run aSettleReachesTheTwinTest = init
    .then(migrateAll)
    .then(drain(BASE, P1, COMMENT))
    .expect(not(db.get((P1, MESSAGE)).owed) and not(db.get((P1, COMMENT)).owed) and indexedOnce and owedTogether)

  /// Release 1's edit of a moved post reaches its message, and owes the mark on both sides.
  run aReleaseOneEditReachesTheMessageTest = init
    .then(migrateAll)
    .then(write(RELEASE1, P1, EDIT, 1, TARGET_A))
    .then(fire(RELEASE1, { table: ROW, side: COMMENT, attempt: 0, guarded: false }))
    .then(fire(RELEASE1, { table: OWED, side: COMMENT, attempt: 0, guarded: false }))
    .then(commit(RELEASE1))
    .expect(sidesEqualAfterCopy and db.get((P1, MESSAGE)).row.body == 1 and db.get((P1, MESSAGE)).owed and noEcho)

  /// Release 1's writes to a post with no message side fire no mirror.
  run aPostWithNoMessageSideStaysOneSidedTest = init
    .then(migrateAll)
    .then(write(RELEASE1, D, NEW_ATTEMPT, 2, TARGET_A))
    .then(commit(RELEASE1))
    .expect(onlyMovedPostsMirror and db.get((D, COMMENT)).attempts == Map(
      1 -> { address: { target: TARGET_A, number: 1 }, assigned: true, state: SENT, session: "s1" },
      2 -> { address: { target: TARGET_A, number: 2 }, assigned: true, state: PENDING, session: "s1" })
      and stableAttemptIdentity)

  /// A base edit of a moved direct post owes its mark on the comment side alone, after a drain of
  /// release 1 settled the mark the copy's write of its comment owed.
  run aBaseEditOfADirectPostOwesItsCommentTest = init
    .then(migrateAll)
    .then(drain(RELEASE1, P2, COMMENT))
    .then(write(BASE, P2, EDIT, 1, TARGET_A))
    .then(fire(BASE, { table: ROW, side: MESSAGE, attempt: 0, guarded: false }))
    .then(commit(BASE))
    .expect(db.get((P2, COMMENT)).owed and not(db.get((P2, MESSAGE)).owed) and owedTogether and indexed.get(P2) == 0)

  /// The park-and-twin step parks the pending message window and leaves its twin the one eligible
  /// row; the vector copy gives the embedded window's vector to its twin.
  run oneEligibleWindowTest = init
    .then(migrateAll)
    .expect(embeddedOnce and db.get((P1, MESSAGE)).window.parked and eligible(db.get((P1, COMMENT)).window)
            and db.get((P2, COMMENT)).window.vector and sidesEqualAfterCopy)

  /// A base embed of P1's message window after the copy of messages and before the park-and-twin
  /// step reaches the comment window through the windows' mirror.
  run embedBeforeParkReachesItsTwinTest = init
    .then(copyStart)
    .then(copyEnd)
    .then(embed(BASE, P1, MESSAGE))
    .expect(embedBeforePark and db.get((P1, COMMENT)).window.vector)

  run historicalAddressesSurviveRoutingTest = init
    .then(migrateAll)
    .then(write(RELEASE1, P2, NEW_ATTEMPT, 2, TARGET_B))
    .then(fire(RELEASE1, { table: ATTEMPT, side: COMMENT, attempt: 2, guarded: false }))
    .then(commit(RELEASE1))
    .then(route)
    .then(write(BASE, P2, SETTLE, 2, TARGET_A))
    .then(fire(BASE, { table: ATTEMPT, side: MESSAGE, attempt: 2, guarded: false }))
    .then(commit(BASE))
    .then(route)
    .then(route)
    .then(write(RELEASE1, P2, TAKE, 2, TARGET_A))
    .then(fire(RELEASE1, { table: ATTEMPT, side: COMMENT, attempt: 2, guarded: false }))
    .then(commit(RELEASE1))
    .expect(mentionSessionTransition and sidesEqualAfterCopy
      and db.get((P2, COMMENT)).attempts.get(2).state == TAKEN
      and db.get((P2, COMMENT)).attempts.get(1).session == db.get((P2, COMMENT)).attempts.get(2).session)

  run aRetryAdvancesOnlyItsOwnSeriesTest = init
    .then(migrateAll)
    .then(write(RELEASE1, P2, NEW_ATTEMPT, 2, TARGET_B))
    .then(fire(RELEASE1, { table: ATTEMPT, side: COMMENT, attempt: 2, guarded: false }))
    .then(commit(RELEASE1))
    .then(write(BASE, P2, NEW_ATTEMPT, 3, TARGET_A))
    .then(fire(BASE, { table: ATTEMPT, side: MESSAGE, attempt: 3, guarded: false }))
    .then(commit(BASE))
    .then(write(RELEASE1, P2, NEW_ATTEMPT, 4, TARGET_B))
    .then(fire(RELEASE1, { table: ATTEMPT, side: COMMENT, attempt: 4, guarded: false }))
    .then(commit(RELEASE1))
    .expect(stableAttemptIdentity and sidesEqualAfterCopy and db.get((P2, COMMENT)).attempts == Map(
      1 -> { address: { target: TARGET_A, number: 1 }, assigned: true, state: PENDING, session: "s1" },
      2 -> { address: { target: TARGET_B, number: 1 }, assigned: true, state: PENDING, session: "s1" },
      3 -> { address: { target: TARGET_A, number: 2 }, assigned: true, state: PENDING, session: "s1" },
      4 -> { address: { target: TARGET_B, number: 2 }, assigned: true, state: PENDING, session: "s1" }))
}
