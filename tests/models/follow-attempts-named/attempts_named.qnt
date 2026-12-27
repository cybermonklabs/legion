// -*- mode: Bluespec; -*-
/// The variant of attempts.qnt in which each follow and unfollow names the newest change that the
/// library read. One context, one topic, one or two programs of the session. An attempt commits
/// only while what it names is still the newest change, so each commit ends every older attempt.
/// The model numbers no change. It keeps whether what a change names is still the newest, which is
/// all that catch-up asks, and which keeps the states few. README.md compares the two sets.
module attempts_named {
  /// The calls and the events together, for one program and for two. An event is a head lost, a
  /// program restarted, or an answer lost. A budget of -1 leaves that number of programs out.
  const ONE: int
  const TWO: int

  /// The context's head. up is false while no registration is in force (retired, lost, absent).
  type Head = { up: bool, follows: bool }
  /// A change that program by has sent: a follow (value true) or an unfollow, or a registration
  /// over a head that is not up. open: the library waits for its answer. live: what it names is
  /// still the newest change, or, once it is done (committed), it is the newest change itself.
  /// landing counts its attempts under way. answer is the one under way: "ok", "no" or none.
  type Change = {
    by: str, registers: bool, value: bool, open: bool, live: bool, done: bool, landing: int, answer: str,
  }
  /// A host's store. dropped: the topic left the list, and catch-up may still have it.
  type Host = { list: bool, dropped: bool }
  /// What a library knows of the head: up, and whether catch-up follows the topic. current: no
  /// other change came since, which the library itself does not know. stray: an attempt of an
  /// earlier run can still commit.
  type Library = { up: bool, has: bool, current: bool, stray: bool }

  var ctx: Head
  var hosts: str -> Host
  var libraries: str -> Library
  var changes: Set[Change]
  var left: int
  /// What the last call of any program asked for.
  var asked: bool
  /// An attempt committed over a change that it does not name.
  var late: bool

  def programs: Set[str] = hosts.keys()

  /// Each program runs and knows the head, and nothing is under way.
  action start(ps: Set[str], follows: bool): bool = all {
    ctx' = { up: true, follows: follows },
    hosts' = ps.mapBy(_ => { list: follows, dropped: false }),
    libraries' = ps.mapBy(_ => { up: true, has: follows, current: true, stray: false }),
    changes' = Set(),
    left' = if (ps.size() == 1) ONE else TWO,
    asked' = follows,
    late' = false,
  }

  action init = {
    nondet ps = Set(Set("A"), Set("A", "B")).filter(x => if (x.size() == 1) ONE >= 0 else TWO >= 0).oneOf()
    nondet follows = Set(true, false).oneOf()
    start(ps, follows)
  }

  // ---- what a library knows and wants ----

  pure def opens(p: str, cs: Set[Change]): Set[Change] = cs.filter(c => c.by == p and c.open)
  /// Program p waits for no answer any more. What has not landed stays under way.
  pure def closed(p: str, cs: Set[Change]): Set[Change] =
    cs.map(c => if (c.by == p) { ...c, open: false, answer: "" } else c).filter(c => c.open or c.landing > 0)

  /// Something that can still commit wants the opposite of the list. A stray can want anything.
  pure def opposed(p: str, h: Host, lib: Library, cs: Set[Change]): bool =
    lib.stray or opens(p, cs).exists(c => c.value != h.list)

  /// Over a head that is up, the library sends what the host wants until catch-up has it, and also
  /// while something that wants the opposite can still commit. A change that changes nothing
  /// commits too, and that ends the other one. Over a head that is not up it registers.
  def needsChange(p: str): bool = {
    val lib = libraries.get(p)
    not(lib.up) or lib.has != hosts.get(p).list or opposed(p, hosts.get(p), lib, changes)
  }

  /// The library learns something. A topic that catch-up follows goes on the list, unless the host
  /// dropped it. A dropped topic ends once catch-up does not follow it and no stray can bring it
  /// back. What the library waited for names an older change now, so it waits no longer.
  action learns(p: str, lib: Library, cs: Set[Change]): bool = all {
    libraries' = libraries.set(p, lib),
    hosts' = hosts.setBy(p, h => {
      list: h.list or (lib.has and not(h.dropped)),
      dropped: h.dropped and (not(lib.up) or lib.has or lib.stray),
    }),
    changes' = closed(p, cs),
  }

  /// A flagged tail check: the newest change, and what catch-up follows.
  def headNow(first: bool): Library =
    { up: ctx.up, has: ctx.up and ctx.follows, current: true, stray: first }

  // ---- the calls and the events ----

  /// The agent takes back what it asked for last. A topic that leaves the list is dropped in the
  /// same step.
  action call(p: str): bool = all {
    left > 0,
    left' = left - 1,
    hosts' = hosts.setBy(p, h => { list: not(h.list), dropped: h.list }),
    asked' = not(hosts.get(p).list),
    ctx' = ctx, libraries' = libraries, changes' = changes, late' = late,
  }

  action event = all { left > 0, left' = left - 1, asked' = asked, late' = late }

  /// The head is retired, or a restore puts back an older one and marks it lost. A challenge binds
  /// the revision, so a registration that names an earlier one is out.
  action loseHead = all {
    event,
    ctx.up,
    ctx' = { ...ctx, up: false },
    changes' = changes.map(c => if (c.registers or c.done) { ...c, live: false } else c),
    libraries' = programs.mapBy(p => { ...libraries.get(p), current: false }),
    hosts' = hosts,
  }

  action loseAnswer(c: Change): bool = all {
    event,
    c.answer != "",
    changes' = changes.exclude(Set(c)).union(Set({ ...c, answer: "" })),
    ctx' = ctx, hosts' = hosts, libraries' = libraries,
  }

  /// The program stops and starts. The new run has the host's list and its dropped topics alone,
  /// and reads the head before anything else.
  action restart(p: str): bool = all {
    event,
    learns(p, headNow(true), changes),
    ctx' = ctx,
  }

  // ---- the library ----

  action keepCatchup = all { ctx' = ctx, left' = left, asked' = asked, late' = late }

  /// A read finds a newer change than the one that the library knew. The library reads only while
  /// it waits for no answer: a read cannot tell it that its own unfollow committed, once another
  /// program has followed the topic again. So a change without an answer goes again under its id.
  action read(p: str): bool = all {
    opens(p, changes) == Set(),
    not(libraries.get(p).current),
    learns(p, headNow(false), changes),
    keepCatchup,
  }

  /// A new change goes out at any time and waits for no answer. A wish that is already open goes
  /// again under its id.
  action send(p: str): bool = {
    val lib = libraries.get(p)
    val wish = opens(p, changes).filter(c => c.value == hosts.get(p).list)
    val first = {
      by: p, registers: not(lib.up), value: hosts.get(p).list, open: true,
      live: lib.current, done: false, landing: 0, answer: "",
    }
    all {
      needsChange(p),
      wish.forall(c => c.landing < 2),
      changes' = if (wish == Set()) changes.union(Set({ ...first, landing: 1 }))
        else changes.exclude(wish).union(wish.map(c => { ...c, landing: c.landing + 1 })),
      hosts' = hosts, libraries' = libraries,
      keepCatchup,
    }
  }

  /// "ok" tells the library that its change committed. After "no" it reads the head, and what the
  /// host still wants goes out as a new change: a refused follow never ends in silence.
  action hear(c: Change): bool = all {
    c.answer != "",
    learns(c.by, if (c.answer == "ok") { up: true, has: c.value, current: c.live, stray: false } else headNow(false), changes),
    keepCatchup,
  }

  // ---- catch-up: one atomic decision for each attempt that lands ----

  /// Catch-up looks for the id first. An id that it finds is answered "ok", or "no" once the
  /// registration of that change no longer resolves. Only then it compares what the change names
  /// with the head, and commits on the head that it compared.
  action land(c: Change, resolves: bool): bool = {
    val commit = not(c.done) and c.live and c.registers != ctx.up
    val word = if (commit or (c.done and resolves)) "ok" else "no"
    val landed = {
      ...c, done: c.done or commit, landing: c.landing - 1,
      answer: if (not(c.open)) "" else if (c.answer != "") c.answer else word,
    }
    val others = changes.exclude(Set(c)).map(o => if (commit) { ...o, live: false } else o)
    all {
      c.landing > 0,
      ctx' = if (commit) { up: true, follows: c.value } else ctx,
      changes' = others.union(Set(landed)).filter(o => o.open or o.landing > 0),
      libraries' = if (commit) programs.mapBy(p => { ...libraries.get(p), current: false }) else libraries,
      late' = (late or (commit and not(c.live))),
      hosts' = hosts, left' = left, asked' = asked,
    }
  }

  action step = any {
    {
      nondet p = programs.oneOf()
      any { read(p), send(p), call(p), restart(p) }
    },
    all {
      changes != Set(),
      nondet c = changes.oneOf()
      nondet resolves = Set(true, false).oneOf()
      any { land(c, resolves), hear(c), loseAnswer(c) },
    },
    loseHead,
  }

  // ---- the checks ----

  /// Each library has nothing left to do, as far as it knows.
  val settled = ctx.up and programs.forall(p => not(needsChange(p)))

  /// Once the library has nothing left to do, catch-up follows the topic exactly if the last call
  /// asked for it, also while attempts are still under way. With two programs, the list of one can
  /// bring back what the other ended.
  val followsAsWanted = (settled and programs.size() == 1) implies ctx.follows == asked

  /// No attempt commits over a change that it does not name.
  val nothingLandsLate = not(late)

  val safety = followsAsWanted and nothingLandsLate

  /// An attempt of an earlier run is still under way while the library has nothing left to do.
  observation strayWhileSettled = settled and changes.exists(c => not(c.open) and not(c.done))
  observation settledAtTheEnd = settled and changes == Set() and left == 0

  // Temporal: TLC alone checks this. The calls and the events end, since they have a budget.

  val vars = (ctx, hosts, libraries, changes, left, asked, late)

  action landsOne(p: str): bool = {
    nondet c = changes.filter(x => x.by == p).oneOf()
    nondet resolves = Set(true, false).oneOf()
    land(c, resolves)
  }
  action hearsOne(p: str): bool = {
    nondet c = changes.filter(x => x.by == p).oneOf()
    hear(c)
  }

  /// Weak fairness alone: a step of a library or of catch-up that stays possible is taken.
  temporal fair = Set("A", "B").forall(p => and {
    weakFair(all { programs.contains(p), read(p) }, vars),
    weakFair(all { programs.contains(p), send(p) }, vars),
    weakFair(landsOne(p), vars), weakFair(hearsOne(p), vars),
  })

  /// Every open change ends, and with one program the topic is then as the last call wants it.
  temporal everyChangeEnds = fair implies
    eventually(always(settled and (programs.size() == 1 implies ctx.follows == asked)))
}
