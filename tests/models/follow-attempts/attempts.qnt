// -*- mode: Bluespec; -*-
/// Which attempt of a change lands when: one context, one program, one topic. The program asks
/// again when an attempt has no answer, so up to two attempts of one change are under way, and each
/// can land late. Here a follow or an unfollow names nothing, as at a6c6d6e5, so the library has to
/// settle one before the next. It does everything else that is safe: a library that waits more is
/// covered too. attempts_named.qnt is the variant without that rule. README.md names the code.
module attempts {
  /// The follow and unfollow calls and the events together. An event is a head lost, a program
  /// restarted, an answer lost, or a registration that stops resolving.
  const BUDGET: int

  /// The context's head. up is false while no registration is in force (retired, lost, absent).
  /// reg is the registration in force, or the last one, and accepted is its list.
  type Head = { up: bool, reg: int, accepted: bool, follows: bool }
  /// A follow (value true), an unfollow, or a registration whose list holds the topic or not.
  /// under is the registration that it committed under: 0 while it has not committed, and GONE
  /// once that one no longer resolves. fits: the head is as the registration names it.
  type Change = { id: int, registers: bool, value: bool, under: int, fits: bool }
  /// Attempts under way that are alike, count of them. same: the registration that the library knew
  /// when it sent them is still in force. word is empty until an attempt lands: then "ok" under
  /// registration reg, "unknown" (a change over a head that is not up, or found under a
  /// registration that no longer resolves) or "no" (a registration that no longer fits). heard is
  /// false once the run that sent them is gone.
  type Attempt = { of: Change, same: bool, heard: bool, word: str, reg: int, count: int }
  /// What a run of the program knows: the registration in force (0 for none), whether catch-up
  /// follows the topic under it, how many attempts of the open change have no answer, and whether
  /// one was refused.
  type Library = { known: int, has: bool, unanswered: int, refused: bool }

  pure val GONE = -1
  pure val NONE: Change = { id: 0, registers: false, value: false, under: 0, fits: false }

  var ctx: Head
  /// What the last call wanted. Durable at the host, as the next two are.
  var wants: bool
  /// The follow or unfollow that is not settled, and the registration that has no answer.
  var change: Change
  var registration: Change
  var library: Library
  var underWay: Set[Attempt]
  var left: int
  /// A commit of a change that the library had ended.
  var late: bool

  /// A program that is registered, and has nothing under way.
  action start(follows: bool): bool = all {
    ctx' = { up: true, reg: 1, accepted: follows, follows: follows },
    wants' = follows,
    library' = { known: 1, has: follows, unanswered: 0, refused: false },
    change' = NONE,
    registration' = NONE,
    underWay' = Set(),
    left' = BUDGET,
    late' = false,
  }

  action init = {
    nondet follows = Set(true, false).oneOf()
    start(follows)
  }

  // ---- the attempts under way ----

  pure def more(s: Set[Attempt], a: Attempt, n: int): Set[Attempt] = {
    val alike = s.filter(b => { ...b, count: a.count } == a)
    val sum = alike.fold(n, (m, b) => m + b.count)
    s.exclude(alike).union(Set({ ...a, count: if (sum > 2) 2 else sum }))
  }
  pure def without(s: Set[Attempt], a: Attempt): Set[Attempt] =
    if (a.count > 1) s.exclude(Set(a)).union(Set({ ...a, count: a.count - 1 })) else s.exclude(Set(a))
  pure def each(s: Set[Attempt], becomes: Attempt => Attempt): Set[Attempt] =
    s.fold(Set(), (rest, a) => more(rest, becomes(a), a.count))

  // ---- numbers: the smallest one that nothing uses any more ----

  pure def free(used: Set[int]): int = 1.to(12).exclude(used).fold(12, (m, n) => if (n < m) n else m)
  def freeId: int = free(underWay.map(a => a.of.id).union(Set(change.id, registration.id)))
  def freeRegistration: int =
    free(underWay.map(a => Set(a.reg, a.of.under)).flatten().union(Set(ctx.reg, library.known, change.under, registration.under)))

  // ---- what a write does to a change, in each record of it ----

  /// The head is not as any registration named it.
  pure def unfit(c: Change): Change = { ...c, fits: false }
  /// Change id committed under registration reg.
  pure def committed(c: Change, id: int, reg: int): Change =
    { ...c, fits: false, under: if (c.id == id) reg else c.under }
  pure def unresolved(c: Change, reg: int): Change = { ...c, under: if (c.under == reg) GONE else c.under }

  // ---- the calls and the events ----

  /// The agent follows the topic, or unfollows it.
  action call = all {
    left > 0,
    left' = left - 1,
    wants' = not(wants),
    ctx' = ctx, change' = change, registration' = registration, library' = library, underWay' = underWay, late' = late,
  }

  action event = all { left > 0, left' = left - 1, wants' = wants, late' = late }

  action loseHead = all {
    event,
    ctx.up,
    ctx' = { ...ctx, up: false },
    change' = unfit(change), registration' = unfit(registration),
    underWay' = each(underWay, a => { ...a, of: unfit(a.of), same: false }),
    library' = library,
  }

  /// A restore takes the evidence of a registration that is not in force.
  action stopResolving(reg: int): bool = all {
    event,
    reg > 0,
    reg != ctx.reg or not(ctx.up),
    change' = unresolved(change, reg), registration' = unresolved(registration, reg),
    underWay' = each(underWay, a => { ...a, of: unresolved(a.of, reg) }),
    ctx' = ctx, library' = library,
  }

  action loseAnswer(a: Attempt): bool = all {
    event,
    a.word != "",
    underWay' = without(underWay, a),
    ctx' = ctx, change' = change, registration' = registration, library' = library,
  }

  /// The program stops and starts. What it sent stays under way, and nobody hears its answer. The
  /// new run cannot tell how many attempts of the open change the earlier run left.
  action restart = all {
    event,
    library' = { known: 0, has: false, unanswered: 1, refused: false },
    underWay' = each(underWay.filter(a => a.word == ""), a => { ...a, same: false, heard: false }),
    ctx' = ctx, change' = change, registration' = registration,
  }

  // ---- the library sends ----

  action keepRest = all { ctx' = ctx, wants' = wants, left' = left, late' = late }

  /// The library opens a follow or an unfollow only once the one before it is settled. It need not
  /// wait for a registration.
  action openChange = all {
    change == NONE,
    if (library.known != 0) library.has != wants else (registration != NONE and registration.value != wants),
    change' = { ...NONE, id: freeId, value: wants },
    library' = { ...library, unanswered: 0, refused: false },
    registration' = registration, underWay' = underWay,
    keepRest,
  }

  /// The library reads the head and opens a registration that names what it read. It need not wait
  /// for a follow or an unfollow, but it waits for the registration before it.
  action openRegistration = all {
    registration == NONE,
    library.known == 0,
    registration' = { id: freeId, registers: true, value: wants, under: 0, fits: true },
    change' = change, library' = library, underWay' = underWay,
    keepRest,
  }

  /// The first attempt of an open change, or a repeat under the same id.
  action send(c: Change): bool = all {
    c != NONE,
    underWay.filter(a => a.of.id == c.id and a.heard).fold(0, (n, a) => n + a.count) < 2,
    underWay' = more(underWay, {
      of: c, same: not(c.registers) and ctx.up and library.known == ctx.reg, heard: true, word: "", reg: 0, count: 1,
    }, 1),
    library' = if (c.registers) library else { ...library, unanswered: library.unanswered + 1 },
    change' = change, registration' = registration,
    keepRest,
  }

  // ---- catch-up: one atomic decision for each attempt that lands ----

  /// Catch-up looks for the id in its log first. A registration that equals the one in force
  /// commits nothing. A follow or an unfollow over a head that is up always commits.
  action land(a: Attempt): bool = {
    val c = a.of
    val found = c.under != 0
    val equal = ctx.up and c.value == ctx.accepted and c.value == ctx.follows
    val commits = not(found) and (if (c.registers) c.fits and not(equal) else ctx.up)
    val reg = if (commits and c.registers) freeRegistration else if (found) c.under else ctx.reg
    val word =
      if (commits) "ok"
      else if (c.registers) (if ((found and ctx.up) or (c.fits and equal)) "ok" else "no")
      else if (found and c.under != GONE) "ok" else "unknown"
    val answered = if (a.heard) more(without(underWay, a), { ...a, word: word, reg: if (word == "ok") reg else 0 }, 1)
      else without(underWay, a)
    all {
      a.word == "",
      ctx' = if (not(commits)) ctx
        else if (c.registers) { up: true, reg: reg, accepted: c.value, follows: c.value }
        else { ...ctx, follows: c.value },
      change' = if (commits) committed(change, c.id, reg) else change,
      registration' = if (commits) committed(registration, c.id, reg) else registration,
      underWay' = if (commits) each(answered, o => {
        ...o, of: committed(o.of, c.id, reg), same: o.same and not(c.registers)
      }) else answered,
      late' = (late or (commits and c.id != change.id and c.id != registration.id)),
      wants' = wants, left' = left, library' = library,
    }
  }

  // ---- the library hears an answer ----

  /// An answer that nobody waits for changes nothing.
  action hearNothing(a: Attempt): bool = all {
    underWay' = without(underWay, a),
    change' = change, registration' = registration, library' = library,
    keepRest,
  }

  /// Any answer settles a registration: it names what it read, so an attempt that has not landed
  /// can commit only if nothing else committed.
  action hearRegistration(a: Attempt): bool = all {
    underWay' = without(underWay, a),
    registration' = NONE,
    library' = if (a.word == "ok") { ...library, known: a.reg, has: a.of.value } else library,
    change' = change,
    keepRest,
  }

  /// "ok" settles a change: its id is in the log. It is in force only under the registration that
  /// the library knows, so the library reads the answer once it knows one.
  action hearCommit(a: Attempt): bool = all {
    library.known != 0,
    underWay' = without(underWay, a),
    change' = NONE,
    library' = if (a.reg == library.known) { ...library, has: a.of.value } else library,
    registration' = registration,
    keepRest,
  }

  /// "unknown" settles a change only if the registration under which the attempt went out is still
  /// in force: then the head was up when the attempt landed, so catch-up found the id in its log
  /// under a registration that no longer resolves. Otherwise the change stays open, and goes again
  /// under the same id.
  action hearRefusal(a: Attempt): bool = {
    val inLog = a.same
    all {
      underWay' = without(underWay, a),
      change' = if (inLog) NONE else change,
      library' = {
        ...library, known: if (ctx.up) library.known else 0, unanswered: library.unanswered - 1, refused: true
      },
      registration' = registration,
      keepRest,
    }
  }

  /// A refused change whose every attempt has its answer has none left to land: it can end without
  /// a repeat.
  action endRefused = all {
    change != NONE,
    library.refused,
    library.unanswered == 0,
    library.known != 0,
    change' = NONE,
    library' = library, registration' = registration, underWay' = underWay,
    keepRest,
  }

  /// A read tells the library that its registration is no longer in force.
  action findHeadGone = all {
    library.known != 0,
    not(ctx.up),
    library' = { ...library, known: 0 },
    change' = change, registration' = registration, underWay' = underWay,
    keepRest,
  }

  action hear(a: Attempt): bool = all {
    a.word != "",
    if (a.of.id == registration.id) hearRegistration(a)
    else if (a.of.id != change.id) hearNothing(a)
    else if (a.word == "ok") hearCommit(a)
    else hearRefusal(a),
  }

  action step = any {
    any { openChange, openRegistration, send(change), send(registration), findHeadGone, endRefused },
    all {
      underWay != Set(),
      nondet a = underWay.oneOf()
      any { land(a), hear(a), loseAnswer(a), stopResolving(a.of.under) },
    },
    any { call, loseHead, restart, stopResolving(change.under) },
  }

  // ---- the checks ----

  /// The library has nothing left to do.
  val settled = and {
    change == NONE, registration == NONE, library.known != 0, library.has == wants,
    ctx.up, ctx.reg == library.known,
  }

  /// Once the library has nothing left to do, catch-up follows the topic exactly if the last call
  /// wanted it, also while attempts are still under way.
  val followsAsWanted = settled implies ctx.follows == wants

  /// No attempt commits once the library has ended its change.
  val nothingLandsLate = not(late)

  val safety = followsAsWanted and nothingLandsLate

  /// The last attempt of a change that has ended is still under way.
  observation strayWhileSettled = settled and underWay.exists(a => a.word == "")
  /// Every call and every event happened, and nothing is under way any more.
  observation settledAtTheEnd = settled and underWay == Set() and left == 0

  // Temporal: TLC alone checks this. The calls and the events end, since they have a budget.

  val vars = (ctx, wants, change, registration, library, underWay, left, late)

  action landsOne(registers: bool): bool = {
    nondet a = underWay.filter(x => x.of.registers == registers).oneOf()
    land(a)
  }
  action hearsOne(registers: bool): bool = {
    nondet a = underWay.filter(x => x.of.registers == registers).oneOf()
    hear(a)
  }

  /// Weak fairness alone: a step of the library or of catch-up that stays possible is taken.
  temporal fair = and {
    weakFair(openChange, vars), weakFair(openRegistration, vars), weakFair(findHeadGone, vars),
    weakFair(send(change), vars), weakFair(send(registration), vars),
    Set(true, false).forall(k => weakFair(landsOne(k), vars) and weakFair(hearsOne(k), vars)),
  }

  /// Every open change ends, and the topic is then as the last call wants it.
  temporal everyChangeEnds = fair implies eventually(always(settled and ctx.follows == wants))
}
