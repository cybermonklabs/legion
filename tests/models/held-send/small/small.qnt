/// The smaller rule for one item to one agent. Every try goes out under one message id, while the agent is
/// there. A try with no answer is followed by another under the same id. Dispatch stops OWN units after the first
/// such try, and says that the item may have arrived. Until LATEST a person's Retry, or the outbox's own copy of
/// the same comment, may still go out under that id. After that nothing does. The stream remembers an id for WINDOW units.
/// The host remembers nothing. A kill, a release and a second process are in; a restore is not.
module small {
  const RULES: {
    oneId: bool,      // every try has the same message id
    stampFirst: bool, // the time of the first try is committed before the try goes out
    margin: bool,     // the last try leaves time for a publish that is on its way
    short: bool,      // a publish is on its way for less than one unit
    noRetry: bool,    // nothing goes out under the id after LATEST, no Retry and no copy of the same comment
    ownInside: bool,  // Dispatch's own limit is not longer than LATEST
    dupStored: bool   // "duplicate" settles the item as stored
  }
  const BUDGET: str -> int
  const LAST: int
  const OWNLIMIT: int
  pure val WINDOW = 4
  val LATEST = if (RULES.margin) WINDOW - 1 else WINDOW
  val OWN = if (RULES.ownInside) OWNLIMIT else LAST

  /// st: "held", "open" (a try had no answer), "stored", "stopped". first: the start of the first open try, or -1.
  var now: int
  var row: { st: str, first: int }
  /// What the stream took: the id, and when.
  var copies: Set[{ id: int, at: int, try: int }]
  var flight: Set[{ id: int, at: int, try: int }]
  var env: { up: bool, nats: bool }
  var tries: int
  var left: str -> int

  def has(k: str): bool = left.get(k) > 0
  pure def spend(m: str -> int, k: str): str -> int = m.set(k, m.get(k) - 1)
  val known = copies.filter(c => now - c.at < WINDOW)
  def remembers(id: int): bool = known.exists(c => c.id == id)

  action init = all {
    now' = 0, row' = { st: "held", first: -1 }, copies' = Set(), flight' = Set(), env' = { up: false, nats: true }, tries' = 0, left' = BUDGET,
  }

  /// One publish. It is answered, or its answer is lost, or it is late, or it never leaves. "killed": Dispatch
  /// dies after the publish and before it writes what came of it.
  action publish(who) = all {
    val n = tries + 1
    val c = { id: if (RULES.oneId) 1 else n, at: now, try: n }
    val dup = remembers(c.id)
    nondet way = Set("answered", "lost", "late", "never", "killed").oneOf()
    all {
      env.nats, has("try"), way == "late" implies has("late"),
      tries' = n,
      left' = if (way == "late") spend(spend(left, "try"), "late") else spend(left, "try"),
      copies' = if (Set("answered", "lost", "killed").contains(way) and not(dup)) copies.union(Set(c)) else copies,
      flight' = if (way == "late") flight.union(Set(c)) else flight,
      row' = if (way == "answered" and (not(dup) or RULES.dupStored)) { ...row, st: "stored" }
        else if (way == "killed" and not(RULES.stampFirst)) row
        else if (who == "person") row
        else { st: "open", first: if (row.first < 0) now else row.first },
    },
    now' = now, env' = env,
  }

  action send = all { Set("held", "open").contains(row.st), env.up, row.first < 0 or now < row.first + OWN, publish("dispatch") }
  action stop = all {
    row.st == "open", now >= row.first + OWN, row' = { ...row, st: "stopped" },
    now' = now, copies' = copies, flight' = flight, env' = env, tries' = tries, left' = left,
  }
  /// A person presses Retry on the stopped item in the same mode, or the outbox sends its own copy of the comment.
  action retry = all { row.st == "stopped", not(RULES.noRetry) or now < row.first + LATEST, env.up, publish("person") }
  /// A late publish arrives, and nobody hears its answer.
  action land = all {
    nondet c = flight.oneOf()
    all {
      flight' = flight.exclude(Set(c)),
      copies' = if (env.nats and (RULES.short implies now == c.at) and not(remembers(c.id))) copies.union(Set({ ...c, at: now })) else copies,
    },
    now' = now, row' = row, env' = env, tries' = tries, left' = left,
  }
  action world = all {
    nondet k = Set("up", "nats").oneOf()
    all {
      k == "nats" implies has("outage"),
      env' = if (k == "up") { ...env, up: not(env.up) } else { ...env, nats: not(env.nats) },
      left' = if (k == "nats" and env.nats) spend(left, "outage") else left,
    },
    now' = now, row' = row, copies' = copies, flight' = flight, tries' = tries,
  }
  action tick = all {
    now < LAST, now' = now + 1, row' = row, copies' = copies, flight' = flight, env' = env, tries' = tries, left' = left,
  }
  action step = any { send, stop, retry, land, world, tick }

  /// The stream takes the item once at most: the host is the worst one, and shows each copy.
  val once = copies.size() <= 1
  /// "Stored" is never said of an item that the stream did not take.
  val honest = row.st == "stored" implies copies.size() > 0
  /// Dispatch gives up only on an item whose result it does not know, and not before the stop is due.
  val patient = row.st == "stopped" implies (row.first >= 0 and now >= row.first + OWN)
  val safe = once and honest and patient
}
