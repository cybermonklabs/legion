// -*- mode: Bluespec; -*-
/// Who holds which topic: one session with two contexts, one or two programs with a store each,
/// three topics, a move to the native path, a move back and a second move. Each request to catch-up
/// is one atomic step, and a program can stop between its commit and its answer.
/// follow-attempts-named holds what happens when a request goes twice or lands late: there each
/// change names what its library read, and is refused over anything newer. So here a library sends
/// only what it read last, and a refusal is a read. README.md names the rules and the code.
module lists {
  /// The calls and the events together, for one program and for two. An event is a stop, a change
  /// of access, a retirement, a loss, a collection, a lost store of a host, or a move back.
  const ONE: int
  const TWO: int

  pure val TOPICS = Set("O", "T", "X")

  /// The session's context at catch-up: "registered", "retired" (it still holds its follows),
  /// "lost" (a restore marked it), "collected" (its record is gone) or "new". Catch-up does not
  /// tell the last two apart. The host does: over a collected one it reports context_unknown.
  type Head = { state: str, follows: Set[str] }
  /// The newest move to the native path. "open": the next registration activates it. "latched":
  /// one did. "ended": the move tool ended it after that. "back": the session is on the old path
  /// again. topics is the row that the move tool read, or the row on the old path.
  type Move = { state: str, topics: Set[str] }
  /// A host's store. A topic that leaves the list is in dropped, written in the same step, until
  /// catch-up has a list without it or the session follows it again. took: the list has taken in
  /// the topics of the newest move.
  type Host = { list: Set[str], dropped: Set[str], took: bool }
  /// A program. up and has are what it knows of the head. current: nothing newer has committed,
  /// which the program does not know itself.
  type Program = { runs: bool, up: bool, has: Set[str], current: bool }

  pure val OFF: Program = { runs: false, up: false, has: Set(), current: false }

  var ctx: Head
  var move: Move
  var hosts: str -> Host
  var programs: str -> Program
  var left: int
  /// The session has its second context, or its second move, and gets no third.
  var spent: { access: bool, move: bool }

  // What the checks read.
  /// The topics that the session follows: called for or moved, and neither ended nor told lost.
  var due: Set[str]
  /// The topics whose last call ended them.
  var ended: Set[str]
  /// What was last followed for the session: by catch-up in either context, or on the old path.
  var followed: Set[str]
  /// A registration ended a follow in silence.
  var silent: bool

  def ids: Set[str] = hosts.keys()
  def onDisk: Set[str] = ids.map(p => hosts.get(p).list).flatten()

  /// The lists at the start, and the topics that the move brings.
  action setup(lists: str -> Set[str], moved: Set[str]): bool = all {
    ctx' = { state: "new", follows: Set() },
    move' = { state: "open", topics: moved },
    hosts' = lists.keys().mapBy(p => { list: lists.get(p), dropped: Set(), took: false }),
    programs' = lists.keys().mapBy(_ => OFF),
    left' = if (lists.keys().size() == 1) ONE else TWO,
    spent' = { access: false, move: false },
    due' = lists.keys().map(p => lists.get(p)).flatten().union(moved),
    ended' = Set(),
    followed' = Set(),
    silent' = false,
  }

  action init = {
    nondet ps = Set(Set("A"), Set("A", "B")).filter(x => if (x.size() == 1) ONE >= 0 else TWO >= 0).oneOf()
    nondet lists = ps.setOfMaps(Set(Set("O"), Set("O", "T"), Set("O", "X"))).oneOf()
    setup(lists, Set("O", "T"))
  }

  action keepCatchup = all { ctx' = ctx, move' = move, spent' = spent }
  action keepChecks = all { due' = due, ended' = ended, followed' = followed, silent' = silent }
  action event = all { left > 0, left' = left - 1 }

  // ---- the agent, or a person's request, on either path ----

  action follow(p: str, t: str): bool = all {
    event,
    not(hosts.get(p).list.contains(t)),
    hosts' = hosts.setBy(p, h => { ...h, list: h.list.union(Set(t)), dropped: h.dropped.exclude(Set(t)) }),
    move' = if (move.state == "back") { ...move, topics: move.topics.union(Set(t)) } else move,
    due' = due.union(Set(t)), ended' = ended.exclude(Set(t)), silent' = silent,
    followed' = if (move.state == "back") followed.union(Set(t)) else followed,
    programs' = programs, ctx' = ctx, spent' = spent,
  }

  /// The topic leaves the list and is written as dropped in one step.
  action unfollow(p: str, t: str): bool = all {
    event,
    due.contains(t),
    hosts' = hosts.setBy(p, h => { ...h, list: h.list.exclude(Set(t)), dropped: h.dropped.union(Set(t)) }),
    move' = if (move.state == "back") { ...move, topics: move.topics.exclude(Set(t)) } else move,
    due' = due.exclude(Set(t)), ended' = ended.union(Set(t)), silent' = silent,
    followed' = if (move.state == "back") followed.exclude(Set(t)) else followed,
    programs' = programs, ctx' = ctx, spent' = spent,
  }

  // ---- a program ----

  /// What a flagged tail check gives: the follows of a head that is registered or retired, and over
  /// a head that catch-up does not have, the topics of a move that the session activated.
  def given(h: Host): Set[str] =
    if (ctx.state == "registered" or ctx.state == "retired") ctx.follows
    else if (ctx.state != "lost" and not(h.took) and (move.state == "latched" or move.state == "ended")) move.topics
    else Set()

  /// The program reads the head, and saves its joined list: its own and what the read gave, less
  /// each topic that it dropped. Over a head that is up it does not register.
  action readsHead(p: str): bool = {
    val up = ctx.state == "registered"
    all {
      hosts' = hosts.setBy(p, h => {
        list: h.list.union(given(h)).exclude(h.dropped),
        dropped: if (up) h.dropped.intersect(ctx.follows) else h.dropped,
        took: h.took or (move.state != "open" and ctx.state != "lost"),
      }),
      programs' = programs.set(p, { runs: true, up: up, has: if (up) ctx.follows else Set(), current: true }),
      left' = left,
      keepCatchup, keepChecks,
    }
  }
  action start(p: str): bool = all { not(programs.get(p).runs), move.state != "back", readsHead(p) }
  action read(p: str): bool = all { programs.get(p).runs, not(programs.get(p).current), readsHead(p) }

  /// The commit is the newest change, so no other program is current.
  def after(p: str, now: Program): str -> Program =
    ids.mapBy(q => if (q == p) now else { ...programs.get(q), current: false })

  /// A drop of p that commits ends the topic for the session, unless a list still holds it.
  def landed(p: str, topics: Set[str]): Set[str] = topics.exclude(hosts.get(p).dropped.exclude(onDisk))

  /// Over a head that is not up the host reports the gap, if there is one, and the library registers
  /// the list. The first registration under an open move takes the moved topics alone. The host and
  /// the library keep the accepted set.
  action register(p: str, stops: bool): bool = {
    val h = hosts.get(p)
    val accepted = if (move.state == "open") move.topics else h.list
    val told = ctx.state == "lost" or ctx.state == "collected"
    // What this program could know: over a new context its own list, and the move if it has not
    // taken that in, else also what the head holds. What it dropped it ends on purpose.
    val known = (if (ctx.state != "new") TOPICS else if (h.took) h.list else h.list.union(move.topics))
      .exclude(h.dropped)
    all {
      programs.get(p).runs, programs.get(p).current, not(programs.get(p).up),
      ctx' = { state: "registered", follows: accepted },
      move' = if (move.state == "open") { ...move, state: "latched" } else move,
      if (stops) all { event, programs' = after(p, OFF), hosts' = hosts } else all {
        left' = left,
        programs' = after(p, { runs: true, up: true, has: accepted, current: true }),
        hosts' = hosts.set(p, {
          list: h.list.union(accepted).exclude(h.dropped), dropped: h.dropped.intersect(accepted), took: true
        }),
      },
      silent' = (silent or (not(told) and not(followed.intersect(due).intersect(known).subseteq(accepted)))),
      due' = landed(p, if (told) due.intersect(accepted.union(onDisk))
        else if (ctx.state == "new") due.intersect(accepted.union(onDisk).union(move.topics)) else due),
      followed' = accepted, ended' = ended, spent' = spent,
    }
  }

  /// The library sends a follow for what the list has and catch-up lacks, or an unfollow for what
  /// the host dropped.
  action change(p: str, follows: bool, stops: bool): bool = {
    val q = programs.get(p)
    val topics = if (follows) hosts.get(p).list.exclude(q.has) else hosts.get(p).dropped
    val now = if (follows) q.has.union(topics) else q.has.exclude(topics)
    all {
      q.runs, q.current, q.up,
      topics != Set(),
      ctx' = { ...ctx, follows: now },
      if (stops) all { event, programs' = after(p, OFF), hosts' = hosts } else all {
        left' = left,
        programs' = after(p, { ...q, has: now }),
        hosts' = if (follows) hosts else hosts.setBy(p, h => { ...h, dropped: Set() }),
      },
      followed' = now, due' = if (follows) due else landed(p, due), ended' = ended, silent' = silent,
      move' = move, spent' = spent,
    }
  }

  // ---- the events ----

  action stop(p: str): bool = all {
    event,
    programs.get(p).runs,
    programs' = programs.set(p, OFF), hosts' = hosts,
    keepCatchup, keepChecks,
  }

  /// The head changes without a program: none is current any more.
  action headBecomes(now: Head): bool = all {
    ctx' = now,
    programs' = ids.mapBy(q => { ...programs.get(q), current: false }),
    hosts' = hosts, due' = due, followed' = followed, silent' = silent,
  }

  /// A new token answer gives the session its second context, whatever is unanswered in the first.
  /// After a loss or a collection the host cannot call that context new, so it reports it too.
  action changeAccess = all {
    event, not(spent.access), ctx.state != "new",
    headBecomes({ state: if (ctx.state == "lost" or ctx.state == "collected") "collected" else "new", follows: Set() }),
    spent' = { ...spent, access: true }, move' = move, ended' = ended,
  }
  action retire = all {
    event, ctx.state == "registered",
    headBecomes({ ...ctx, state: "retired" }),
    move' = move, spent' = spent, ended' = ended,
  }
  action collect = all {
    event, ctx.state == "retired",
    headBecomes({ state: "collected", follows: Set() }),
    move' = move, spent' = spent, ended' = ended,
  }
  /// A restore of catch-up's store marks the head lost. It can lose the latch. An ended move stays
  /// ended. One that the move tool still has open is activated once more, and brings back what the
  /// session ended since: README.md names that limit, and the checks ask no more of those topics.
  action loseHead(keepsLatch: bool): bool = all {
    event, ctx.state == "registered" or ctx.state == "retired",
    headBecomes({ state: "lost", follows: Set() }),
    move' = if (move.state == "latched" and not(keepsLatch)) { ...move, state: "open" } else move,
    ended' = if (move.state == "latched" and not(keepsLatch)) Set() else ended,
    spent' = spent,
  }

  /// The list and the dropped topics are lost together, and with them what only that list held.
  action loseStore(p: str): bool = all {
    event, not(programs.get(p).runs),
    hosts' = hosts.set(p, { list: Set(), dropped: Set(), took: false }),
    programs' = programs,
    due' = due.intersect(
      followed.union(if (move.state == "open" or move.state == "back") move.topics else Set())
        .union(ids.exclude(Set(p)).map(q => hosts.get(q).list).flatten())),
    ended' = Set(), followed' = followed, silent' = silent,
    keepCatchup,
  }

  action endMove = all {
    move.state == "latched",
    move' = { ...move, state: "ended" },
    ctx' = ctx, spent' = spent, left' = left, hosts' = hosts, programs' = programs,
    keepChecks,
  }

  /// The session goes back to the old path. Its row there is what its context follows.
  action moveBack = all {
    event, not(spent.move), move.state != "open", ctx.state == "registered",
    move' = { state: "back", topics: ctx.follows },
    ctx' = { ...ctx, state: "retired" },
    programs' = ids.mapBy(_ => OFF), hosts' = hosts,
    spent' = { ...spent, move: true },
    keepChecks,
  }
  action moveAgain = all {
    move.state == "back",
    move' = { ...move, state: "open" },
    hosts' = ids.mapBy(p => { ...hosts.get(p), took: false }),
    ctx' = ctx, spent' = spent, left' = left, programs' = programs,
    keepChecks,
  }

  action step = {
    nondet p = ids.oneOf()
    nondet flag = Set(true, false).oneOf()
    nondet stops = Set(true, false).oneOf()
    nondet t = TOPICS.oneOf()
    any {
      any { start(p), read(p), register(p, stops), change(p, flag, stops) },
      any { follow(p, t), unfollow(p, t), stop(p), loseStore(p) },
      any { changeAccess, retire, collect, loseHead(flag) },
      any { endMove, moveBack, moveAgain },
    }
  }

  // ---- the checks ----

  /// Each program runs, knows the head and has nothing left to send.
  val settled = ids.forall(p => {
    val q = programs.get(p)
    q.runs and q.current and q.up and hosts.get(p).dropped == Set() and hosts.get(p).list.subseteq(q.has)
  })

  /// No registration leaves out a topic that was followed, that the session still follows and that
  /// its program could know, unless a context_unknown report told the agent that catch-up lost its
  /// list.
  val noFollowEndsInSilence = not(silent)

  /// Once settled, catch-up follows each topic that the session follows.
  val everyFollowStands = settled implies due.subseteq(ctx.follows)

  /// Once settled, a dropped topic is gone. With two programs the list of the other one can bring
  /// it back, which a person accepted.
  val droppedTopicsStayGone = (settled and ids.size() == 1) implies ended.intersect(ctx.follows) == Set()

  val safety = and { noFollowEndsInSilence, everyFollowStands, droppedTopicsStayGone }

  observation settledAtTheEnd = settled and left == 0
  observation settledAfterBothMoves = settled and spent.move and spent.access
}
