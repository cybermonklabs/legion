// -*- mode: Bluespec; -*-
/// Who holds which topic: one session whose access changes between two contexts, one or two
/// programs with a store each, three topics, a move to the native path, a move back and a second
/// move. Each request to catch-up is one atomic step, and a program can stop between its commit and
/// its answer. follow-attempts-named holds what happens when a request goes twice or lands late:
/// there each change names what its library read, and is refused over anything newer. So here a
/// library sends only what it read last. README.md names the rules, their limits and the code.
module lists {
  /// The calls and the events together, for one program and for two. An event is a stop, a change
  /// of access, a retirement, a collection, a restore, a lost store, a copy of a store that is put
  /// back later, or a move back.
  const ONE: int
  const TWO: int

  pure val TOPICS = Set("O", "T", "X")
  pure val CONTEXTS = Set("c1", "c2")
  pure def other(c: str): str = if (c == "c1") "c2" else "c1"

  /// A context at catch-up: "new", "registered", "retired" (it still holds its follows), "lost" (a
  /// restore marked it) or "collected". The last two hold no follows, and the host reports
  /// context_unknown over them, which tells the agent that catch-up lost the list.
  type Head = { state: str, follows: Set[str] }
  /// The newest move to the native path. "open": the next registration activates it. "latched":
  /// one did. "ended": the move tool ended it after that. "back": the session is on the old path
  /// again. topics is the row that the move tool read, or the row on the old path.
  type Move = { id: int, state: str, topics: Set[str] }
  /// A host's store. A topic that leaves the list is in dropped, written in the same step, until
  /// catch-up has a list without it or the session follows it again. took: the newest move whose
  /// topics the list has taken in. names: the last context that stood for this program.
  type Host = { list: Set[str], dropped: Set[str], took: int, names: str }
  /// A program, at work in context at. up and has are what it knows of that head. current: nothing
  /// newer has committed there, which the program does not know itself.
  type Program = { runs: bool, up: bool, has: Set[str], current: bool, at: str }

  pure val OFF: Program = { runs: false, up: false, has: Set(), current: false, at: "c1" }
  pure def told(h: Head): bool = h.state == "lost" or h.state == "collected"

  var heads: str -> Head
  /// The context that the session's access gives now.
  var access: str
  var move: Move
  var hosts: str -> Host
  var programs: str -> Program
  var left: int
  /// A copy of one host's store, made at an earlier step.
  var older: str -> Host

  // What the checks read.
  /// The context that last stood for the session's access.
  var last: str
  /// The topics that the session follows: called for or moved, and neither ended nor told lost.
  var due: Set[str]
  /// The topics whose last call ended them.
  var ended: Set[str]
  /// A registration ended a follow in silence.
  var silent: bool

  def ids: Set[str] = hosts.keys()
  def lists(stores: str -> Host): Set[str] = stores.keys().map(p => stores.get(p).list).flatten()
  def drops(stores: str -> Host): Set[str] = stores.keys().map(p => stores.get(p).dropped).flatten()

  /// The lists at the start, and the topics that the move brings.
  action setup(starts: str -> Set[str], moved: Set[str]): bool = all {
    heads' = CONTEXTS.mapBy(_ => { state: "new", follows: Set() }),
    access' = "c1", last' = "c1",
    move' = { id: 1, state: "open", topics: moved },
    hosts' = starts.keys().mapBy(p => { list: starts.get(p), dropped: Set(), took: 0, names: "c1" }),
    programs' = starts.keys().mapBy(_ => OFF),
    left' = if (starts.keys().size() == 1) ONE else TWO,
    older' = Map(),
    due' = starts.keys().map(p => starts.get(p)).flatten().union(moved),
    ended' = Set(),
    silent' = false,
  }

  action init = {
    nondet ps = Set(Set("A"), Set("A", "B")).filter(x => if (x.size() == 1) ONE >= 0 else TWO >= 0).oneOf()
    nondet starts = ps.setOfMaps(Set(Set("O"), Set("O", "T"), Set("O", "X"))).oneOf()
    setup(starts, Set("O", "T"))
  }

  action keepCatchup = all { heads' = heads, access' = access, move' = move }
  action keepChecks = all { last' = last, due' = due, ended' = ended, silent' = silent }
  action event = all { left > 0, left' = left - 1 }

  // ---- the agent, or a person's request, on either path ----

  action follow(p: str, t: str): bool = all {
    event,
    not(hosts.get(p).list.contains(t)),
    hosts' = hosts.setBy(p, h => { ...h, list: h.list.union(Set(t)), dropped: h.dropped.exclude(Set(t)) }),
    move' = if (move.state == "back") { ...move, topics: move.topics.union(Set(t)) } else move,
    due' = due.union(Set(t)), ended' = ended.exclude(Set(t)), last' = last, silent' = silent,
    heads' = heads, access' = access, programs' = programs, older' = older,
  }

  /// The topic leaves the list and is written as dropped in one step.
  action unfollow(p: str, t: str): bool = all {
    event,
    due.contains(t),
    hosts' = hosts.setBy(p, h => { ...h, list: h.list.exclude(Set(t)), dropped: h.dropped.union(Set(t)) }),
    move' = if (move.state == "back") { ...move, topics: move.topics.exclude(Set(t)) } else move,
    due' = due.exclude(Set(t)), ended' = ended.union(Set(t)), last' = last, silent' = silent,
    heads' = heads, access' = access, programs' = programs, older' = older,
  }

  // ---- a program ----

  /// The program reads the context that its host's record names and context c, and saves its joined
  /// list: its own, what the named context follows and what c follows if a registration is in force
  /// there, less each topic that it dropped. A retired c that the record does not name gives
  /// nothing: its list is older than the session's. If c is up, the program does not register.
  action readsHeads(p: str, c: str): bool = {
    val h = hosts.get(p)
    val named = heads.get(h.names)
    val up = heads.get(c).state == "registered"
    val given = named.follows.union(if (up) heads.get(c).follows else Set())
    val now = {
      list: h.list.union(given).exclude(h.dropped),
      dropped: if (up) h.dropped.intersect(heads.get(c).follows) else h.dropped,
      took: if (move.state != "open" and (up or named.state == "registered" or named.state == "retired")) move.id else h.took,
      names: if (up) c else h.names,
    }
    // The limit of an older store: its record can name a context that is not the last one, and what
    // only the last one follows then ends without a word.
    val knowsLast = c != access or h.names == last or (up and c == last)
    // What is left to follow after a report, or where the record does not know the last context.
    val stands = lists(hosts.set(p, now)).union(if (up) heads.get(c).follows else Set())
      .union(if (move.state == "open" and h.took != move.id) move.topics else Set())
      .union(if (c != access) heads.get(last).follows else Set())
    all {
      hosts' = hosts.set(p, now),
      programs' = programs.set(p, { runs: true, up: up, has: if (up) heads.get(c).follows else Set(), current: true, at: c }),
      last' = if (up and c == access) c else last,
      due' = if (told(named) or told(heads.get(c)) or not(knowsLast)) due.intersect(stands) else due,
      // The limit of a return to a context that is not retired yet: it still follows what the
      // session ended since, and no read can tell that from what another program follows there.
      ended' = if (up and c != h.names) ended.exclude(heads.get(c).follows.exclude(h.dropped)) else ended,
      silent' = silent, left' = left, older' = older,
      keepCatchup,
    }
  }
  action start(p: str): bool = all { not(programs.get(p).runs), move.state != "back", readsHeads(p, access) }
  /// A running program reads again when something newer committed, in the context where it is, or
  /// goes to the one that the access gives now.
  action read(p: str, c: str): bool = {
    val q = programs.get(p)
    all { q.runs, c == access or c == q.at, not(q.current) or c != q.at, readsHeads(p, c) }
  }

  /// A commit in context c is the newest change there, so no other program is current in it.
  def after(p: str, now: Program, c: str): str -> Program = ids.mapBy(q =>
    if (q == p) now else if (programs.get(q).at == c) { ...programs.get(q), current: false } else programs.get(q))

  /// Over a head that is not up the host reports the gap, if there is one, and the library registers
  /// the list. A registration under an open move takes the moved topics alone, and the host adds
  /// them. If the host has taken in this move before, its list decides: it writes down each topic
  /// that the list lacks as dropped, and the library ends it.
  action register(p: str, stops: bool): bool = {
    val h = hosts.get(p)
    val c = programs.get(p).at
    val open = move.state == "open"
    val again = open and h.took == move.id
    val accepted = if (open) move.topics else h.list
    val now = {
      list: if (again) h.list else h.list.union(accepted).exclude(h.dropped),
      dropped: if (again) accepted.exclude(h.list) else h.dropped.intersect(accepted),
      took: move.id, names: c,
    }
    // The other program still brings what its list or the context that its record names holds. That
    // is no excuse for a program that has read the last context.
    val others = if (c == last and h.names == c) Set() else
      ids.exclude(Set(p)).map(q => hosts.get(q).list.union(heads.get(hosts.get(q).names).follows)).flatten()
    val gone = due.intersect(heads.get(last).follows).exclude(accepted.union(h.list).union(h.dropped).union(others))
    all {
      programs.get(p).runs, programs.get(p).current, not(programs.get(p).up),
      heads' = heads.set(c, { state: "registered", follows: accepted }),
      move' = if (open) { ...move, state: "latched" } else move,
      if (stops) all { event, programs' = after(p, OFF, c), hosts' = hosts } else all {
        left' = left,
        programs' = after(p, { runs: true, up: true, has: accepted, current: true, at: c }, c),
        hosts' = hosts.set(p, now),
      },
      last' = if (c == access) c else last,
      silent' = (silent or (c == access and gone != Set())),
      // The limit of a second activation: a stop before its answer leaves a registration in force
      // that the next start cannot tell from one that another program made.
      ended' = if (again and stops) ended.exclude(accepted.exclude(h.dropped)) else ended,
      due' = due, access' = access, older' = older,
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
      heads' = heads.setBy(q.at, h => { ...h, follows: now }),
      if (stops) all { event, programs' = after(p, OFF, q.at), hosts' = hosts } else all {
        left' = left,
        programs' = after(p, { ...q, has: now }, q.at),
        hosts' = if (follows) hosts else hosts.setBy(p, h => { ...h, dropped: Set() }),
      },
      access' = access, move' = move, older' = older,
      keepChecks,
    }
  }

  /// Only once the new context stands does the library retire the one that the session left.
  action retiresOld(p: str): bool = all {
    programs.get(p).runs, programs.get(p).up, programs.get(p).at == access,
    heads.get(other(access)).state == "registered",
    headsBecome(heads.setBy(other(access), h => { ...h, state: "retired" }), Set(other(access))),
    left' = left, move' = move, access' = access, ended' = ended,
  }

  // ---- the events ----

  action stop(p: str): bool = all {
    event,
    programs.get(p).runs,
    programs' = programs.set(p, OFF), hosts' = hosts, older' = older,
    keepCatchup, keepChecks,
  }

  /// The heads of these contexts change, and no program at work there knows it yet.
  action headsBecome(now: str -> Head, changed: Set[str]): bool = all {
    heads' = now,
    programs' = ids.mapBy(q =>
      if (changed.contains(programs.get(q).at)) { ...programs.get(q), current: false } else programs.get(q)),
    hosts' = hosts, older' = older, last' = last, due' = due, silent' = silent,
  }

  /// A new token answer gives the session its other context, or gives it the first one back.
  action changeAccess = all {
    event, heads.get(access).state != "new", move.state != "back",
    access' = other(access),
    heads' = heads, move' = move, hosts' = hosts, programs' = programs, older' = older,
    keepChecks,
  }
  action retire(c: str): bool = all {
    event, heads.get(c).state == "registered",
    headsBecome(heads.setBy(c, h => { ...h, state: "retired" }), Set(c)),
    move' = move, access' = access, ended' = ended,
  }
  action collect(c: str): bool = all {
    event, heads.get(c).state == "retired",
    headsBecome(heads.set(c, { state: "collected", follows: Set() }), Set(c)),
    move' = move, access' = access, ended' = ended,
  }
  /// A restore of catch-up's store marks the heads lost. It can lose the latch. An ended move stays
  /// ended. One that the move tool still has open is activated once more.
  action loseHeads(keepsLatch: bool): bool = all {
    event, CONTEXTS.exists(c => heads.get(c).follows != Set()),
    headsBecome(CONTEXTS.mapBy(c =>
      if (heads.get(c).state == "registered" or heads.get(c).state == "retired") { state: "lost", follows: Set() }
      else heads.get(c)), CONTEXTS),
    move' = if (move.state == "latched" and not(keepsLatch)) { ...move, state: "open" } else move,
    access' = access, ended' = ended,
  }

  /// A program whose store is lost sends nothing any more, and the agent is told why. Only a new
  /// session goes on, and it has none of the old follows. So for this session the program is gone.
  action storeLost(p: str): bool = {
    val rest = ids.exclude(Set(p)).mapBy(q => hosts.get(q))
    all {
      event,
      hosts' = rest, programs' = rest.keys().mapBy(q => programs.get(q)),
      older' = older.keys().exclude(Set(p)).mapBy(q => older.get(q)),
      due' = if (rest.keys() == Set()) Set() else due.exclude(hosts.get(p).list.exclude(lists(rest))),
      ended' = drops(rest), last' = last, silent' = silent,
      keepCatchup,
    }
  }

  /// An older conversation is put back, and with it the store as it was at an earlier step. Nobody
  /// tells the agent. The event is paid for when the copy is made.
  action copyStore(p: str): bool = all {
    event, older.keys() == Set(),
    older' = Map(p -> hosts.get(p)), hosts' = hosts, programs' = programs,
    keepCatchup, keepChecks,
  }
  action storeOld(p: str): bool = {
    val now = if (older.keys().contains(p)) hosts.set(p, older.get(p)) else hosts
    // A follow that never reached catch-up goes with the conversation that called for it.
    val stands = heads.get(last).follows.union(
      if (move.state == "back" or (move.state == "open" and ids.forall(q => now.get(q).took != move.id))) move.topics else Set())
    all {
      older.keys().contains(p),
      older' = Map(), hosts' = now, programs' = programs.set(p, OFF), left' = left,
      // The limit of a pending unfollow: the older store still has it, and sends it again, although
      // the session followed the topic since.
      due' = lists(now).union(due.intersect(stands)).exclude(drops(now)),
      ended' = drops(now), last' = last, silent' = silent,
      keepCatchup,
    }
  }

  action endMove = all {
    move.state == "latched",
    move' = { ...move, state: "ended" },
    heads' = heads, access' = access, left' = left, hosts' = hosts, programs' = programs, older' = older,
    keepChecks,
  }

  /// The session goes back to the old path, from the context that its hosts name. Its row there is
  /// what that context follows.
  action moveBack = all {
    event, move.id == 1, move.state != "open", heads.get(access).state == "registered",
    ids.forall(p => hosts.get(p).names == access),
    move' = { id: 1, state: "back", topics: heads.get(access).follows },
    heads' = CONTEXTS.mapBy(c => if (heads.get(c).state == "registered") { ...heads.get(c), state: "retired" } else heads.get(c)),
    programs' = ids.mapBy(_ => OFF), hosts' = hosts, access' = access, older' = older,
    keepChecks,
  }
  action moveAgain = all {
    move.state == "back",
    move' = { ...move, id: 2, state: "open" },
    heads' = heads, access' = access, left' = left, hosts' = hosts, programs' = programs, older' = older,
    keepChecks,
  }

  action step = {
    nondet p = ids.oneOf()
    nondet flag = Set(true, false).oneOf()
    nondet stops = Set(true, false).oneOf()
    nondet t = TOPICS.oneOf()
    nondet c = CONTEXTS.oneOf()
    any {
      any { start(p), read(p, c), register(p, stops), change(p, flag, stops), retiresOld(p) },
      any { follow(p, t), unfollow(p, t), stop(p), storeLost(p), copyStore(p), storeOld(p) },
      any { changeAccess, retire(c), collect(c), loseHeads(flag) },
      any { endMove, moveBack, moveAgain },
    }
  }

  // ---- the checks ----

  /// Each program runs where the access is, knows the head and has nothing left to send.
  val settled = ids != Set() and ids.forall(p => {
    val q = programs.get(p)
    q.runs and q.current and q.up and q.at == access
      and hosts.get(p).dropped == Set() and hosts.get(p).list.subseteq(q.has)
  })

  /// No registration for the session's access leaves out a topic that the session follows and its
  /// last context held, unless the other program still brings it.
  val noFollowEndsInSilence = not(silent)

  /// Once settled, catch-up follows each topic that the session follows.
  val everyFollowStands = settled implies due.subseteq(heads.get(access).follows)

  /// Once settled, a dropped topic is gone. With two programs the other one can bring it back, which
  /// a person accepted.
  val droppedTopicsStayGone = (settled and ids.size() == 1) implies ended.intersect(heads.get(access).follows) == Set()

  val safety = and { noFollowEndsInSilence, everyFollowStands, droppedTopicsStayGone }

  observation settledAtTheEnd = settled and left == 0
  observation settledAfterBothMoves = settled and move.id == 2 and access == "c2"
}
