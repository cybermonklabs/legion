// -*- mode: Bluespec; -*-
/// One held item to one agent. Each try names a fence in the stream. After a try with no answer, a
/// marker under the try's own message id settles it: the stream says that the copy is stored, or it
/// stores the marker, which takes the id and moves the fence, so the copy can never be stored. If no
/// marker is answered while the stream still remembers the id, Dispatch moves the fence and sends a
/// notice in place of the item. The host is the worst one: it remembers no key. Time: 24-hour units.
module settle {
  const RULES: {
    marker: bool,     // an unanswered try is settled by a marker, not by a read
    fence: bool,      // the stream refuses a copy whose fence has moved
    inWindow: bool,   // a marker is believed only while the stream remembers the try's id
    newId: bool,      // the next try gets a message id of its own
    moveFirst: bool,  // the fence moves, and the stream is read, before a notice goes out
    settleAway: bool, // a try without an answer is settled also while the agent is away
    restored: bool,   // after a restore of either store, an item that is not settled counts as unknown
    fromFirst: bool,  // the first try is marked too, when the item was never held before
    readDup: bool,    // "duplicate" for the item's publish counts by the message that holds the id
    rowGuard: bool,   // a write of the row is refused if its try or its state has moved on
    neverTried: bool, // after a restore of Dispatch's database, an item shown as never tried is covered too
    moveAll: bool,    // after a restore of the stream, the fence of every item moves, not only an open try's
    oneCopy: bool     // the outbox's own copy of the same event waits while a try is open or unknown
  }
  const BUDGET: str -> int
  const LAST: int
  pure val WINDOW = 3

  /// `st`: "held", "open" (a try has no answer), "stored", "unknown", "told". `at`: the try's start.
  type Row = { st: str, try: int, at: int }
  /// `id`: the message id. `fence`: the fence that the copy names.
  type Copy = { at: int, id: int, fence: int, try: int }
  type Stream = { copies: Set[Copy], markers: Set[{ at: int, id: int }], fence: int }
  var now: int
  var row: Row
  var stream: Stream
  var flight: Set[Copy]
  var note: str
  var env: { up: bool, nats: bool, disp: bool, restored: bool }
  /// Answers that a slow process of Dispatch holds and has not yet written: a try, and what it became.
  var slow: Set[{ try: int, st: str }]
  var truth: { tries: int, stored: Set[int], shown: Set[int], opened: bool, afterOpen: bool }
  var dbCopy: List[Row]
  var streamCopy: List[Stream]
  var left: str -> int

  pure def spend(m: str -> int, k: str): str -> int = m.set(k, m.get(k) - 1)
  def has(k: str): bool = left.get(k) > 0
  pure def live(s: Stream, t: int): Set[Copy] = s.copies.filter(c => t - c.at < WINDOW)
  pure def aged(s: Stream, t: int): Stream =
    { ...s, copies: s.copies.filter(c => t - c.at < WINDOW), markers: s.markers.filter(m => t - m.at < WINDOW) }
  /// The stream takes a copy if it remembers no message under its id and the fence did not move.
  pure def takes(s: Stream, c: Copy, t: int, fenced: bool): bool = and {
    not(live(s, t).exists(o => o.id == c.id)), not(s.markers.exists(m => m.id == c.id and t - m.at < WINDOW)),
    fenced implies c.fence == s.fence,
  }
  action keepBackups = all { dbCopy' = dbCopy, streamCopy' = streamCopy }
  action keepSlow = slow' = slow
  /// The row takes an answer about try `t`, unless it has moved on.
  def rowAfter(t: int, st: str): Row = if (RULES.rowGuard and not(row.try == t and row.st == "open")) row else { ...row, st: st }
  pure def idOf(n: int, own: bool): int = if (own) n else 1

  action init = all {
    now' = 0, row' = { st: "held", try: 0, at: 0 }, stream' = { copies: Set(), markers: Set(), fence: 1 }, flight' = Set(),
    note' = "none", env' = { up: false, nats: true, disp: true, restored: false }, slow' = Set(),
    truth' = { tries: 0, stored: Set(), shown: Set(), opened: false, afterOpen: false },
    dbCopy' = [], streamCopy' = [], left' = BUDGET,
  }

  /// Dispatch marks the row, and publishes the item while the session is there. The answer can be
  /// lost, the copy can be on its way for any time, or it never left.
  action send = all {
    row.st == "held", env.up, env.nats, env.disp, has("try"),
    val n = truth.tries + 1
    val c = { at: now, id: idOf(n, RULES.newId), fence: stream.fence, try: n }
    val dup = live(stream, now).exists(o => o.id == c.id) or stream.markers.exists(m => m.id == c.id and now - m.at < WINDOW)
    nondet way = Set("answered", "lost", "late", "never").oneOf()
    all {
      way == "late" implies has("late"),
      stream' = if ((way == "answered" or way == "lost") and not(dup)) { ...stream, copies: stream.copies.union(Set(c)) } else stream,
      flight' = if (way == "late") flight.union(Set(c)) else flight,
      row' = if (way != "answered" and n == 1 and not(RULES.fromFirst)) row
        else { st: if (way == "answered") "stored" else "open", try: n, at: now },
      truth' = { ...truth, tries: n, stored: if ((way == "answered" or way == "lost") and not(dup)) truth.stored.union(Set(n)) else truth.stored },
      left' = if (way == "late") spend(spend(left, "try"), "late") else spend(left, "try"),
    },
    now' = now, note' = note, env' = env, keepBackups,
    keepSlow,
  }

  action land = all {
    nondet c = flight.oneOf()
    nondet told = Set(true, false).oneOf()
    val lands = env.nats and takes(stream, c, now, RULES.fence)
    val dup = env.nats and not(lands) and (live(stream, now).exists(o => o.id == c.id) or stream.markers.exists(m => m.id == c.id and now - m.at < WINDOW))
    val held = live(stream, now).exists(o => o.id == c.id)
    all {
      told implies has("slow"),
      flight' = flight.exclude(Set(c)),
      stream' = if (lands) { ...stream, copies: stream.copies.union(Set({ ...c, at: now })) } else stream,
      truth' = if (lands) { ...truth, stored: truth.stored.union(Set(c.try)) } else truth,
      left' = if (told) spend(left, "slow") else left,
      slow' = if (told and (lands or (dup and (held or not(RULES.readDup))))) slow.union(Set({ try: c.try, st: "stored" })) else slow,
    },
    now' = now, row' = row, note' = note, env' = env, keepBackups,
  }

  /// A slow process of Dispatch writes its answer.
  action writeSlow = all {
    env.disp,
    nondet a = slow.oneOf()
    all { slow' = slow.exclude(Set(a)), row' = rowAfter(a.try, a.st) },
    now' = now, stream' = stream, flight' = flight, note' = note, env' = env, truth' = truth, left' = left, keepBackups,
  }

  /// The outbox's own copy of the same event goes out in full, once it reads the item as not delivered.
  /// It has no try number of the item, and shows as try 0.
  action otherCopy = all {
    has("other"), env.disp, env.nats, env.up, left' = spend(left, "other"),
    row.st == "unknown" or row.st == "open", not(RULES.oneCopy),
    truth' = { ...truth, shown: truth.shown.union(Set(0)) },
    now' = now, row' = row, stream' = stream, flight' = flight, note' = note, env' = env, keepBackups, keepSlow,
  }

  /// A marker settles the open try. Its own answer can be lost, and it is then sent again.
  action settleTry = all {
    row.st == "open", env.nats, env.disp, RULES.settleAway or env.up, RULES.inWindow implies now < row.at + WINDOW,
    nondet heard = Set(true, false).oneOf()
    nondet late = Set(true, false).oneOf()
    val id = idOf(row.try, RULES.newId)
    val found = live(stream, now).exists(c => c.id == id)
    all {
      heard or has("lost"), late implies (heard and has("slow")),
      left' = if (late) spend(left, "slow") else if (heard) left else spend(left, "lost"),
      slow' = if (late) slow.union(Set({ try: row.try, st: if (found) "stored" else "held" })) else slow,
      stream' = if (found or not(RULES.marker) or stream.markers.exists(m => m.id == id)) stream
        else { ...stream, markers: stream.markers.union(Set({ at: now, id: id })), fence: stream.fence + 1 },
      row' = if (not(heard) or late) row else if (found) { ...row, st: "stored" } else { ...row, st: "held" },
    },
    now' = now, flight' = flight, note' = note, env' = env, truth' = truth, keepBackups,
  }

  /// The stream may have forgotten the id. Dispatch moves the fence and looks for the copy. A copy that
  /// is there is stored. Otherwise nobody knows, and the item never goes out again.
  action giveUp = all {
    row.st == "open", env.nats, env.disp, now >= row.at + WINDOW,
    stream' = if (RULES.moveFirst) { ...stream, fence: stream.fence + 1 } else stream,
    row' = if (RULES.moveFirst and live(stream, now).exists(c => c.try == row.try)) { ...row, st: "stored" } else { ...row, st: "unknown" },
    now' = now, flight' = flight, note' = note, env' = env, left' = left, truth' = truth, keepBackups,
    keepSlow,
  }

  action notify = all {
    row.st == "unknown", env.nats, env.up, env.disp, note == "none", note' = "stored",
    now' = now, row' = row, stream' = stream, flight' = flight, env' = env, left' = left, truth' = truth, keepBackups,
    keepSlow,
  }
  action openLink = all {
    note == "stored", env.up, not(truth.opened), truth' = { ...truth, opened: true },
    now' = now, row' = row, stream' = stream, flight' = flight, note' = note, env' = env, left' = left, keepBackups,
    keepSlow,
  }

  /// Any stored copy can be handed over at any time, and again. Copies come in stream order, so one that
  /// was stored before the notice is not first shown after it was opened, unless a store went back.
  action handOver = all {
    env.nats, env.up,
    nondet c = live(stream, now).oneOf()
    truth' = { ...truth, shown: truth.shown.union(Set(c.try)), afterOpen: truth.afterOpen or (truth.opened and not(truth.shown.contains(c.try))) },
    now' = now, row' = row, stream' = stream, flight' = flight, note' = note, env' = env, left' = left, keepBackups,
    keepSlow,
  }

  action world = all {
    any {
      all { has("session"), env' = { ...env, up: not(env.up) }, left' = spend(left, "session") },
      all { has("outage") or not(env.nats), env' = { ...env, nats: not(env.nats) }, left' = if (env.nats) spend(left, "outage") else left },
      all { has("down") or not(env.disp), env' = { ...env, disp: not(env.disp) }, left' = if (env.disp) spend(left, "down") else left },
    },
    now' = now, row' = row, stream' = stream, flight' = flight, note' = note, truth' = truth, keepBackups,
    keepSlow,
  }

  action backUp = all {
    any {
      all { has("dbRestore"), dbCopy == [], dbCopy' = [row], streamCopy' = streamCopy },
      all { has("streamRestore"), streamCopy == [], streamCopy' = [stream], dbCopy' = dbCopy },
    },
    now' = now, row' = row, stream' = stream, flight' = flight, note' = note, env' = env, truth' = truth, left' = left,
    keepSlow,
  }
  action restoreDb = all {
    has("dbRestore"), dbCopy != [], env.nats, left' = spend(left, "dbRestore"),
    val old = dbCopy[0]
    all {
      row' = if (not(RULES.restored) or old.st == "stored" or (not(RULES.neverTried) and old.st == "held" and old.try == 0)) old
        else if (live(stream, now) != Set()) { ...old, st: "stored", try: truth.tries } else { ...old, st: "unknown" },
      stream' = if (RULES.restored) { ...stream, fence: stream.fence + 1 } else stream,
    },
    env' = { ...env, restored: true }, now' = now, flight' = flight, note' = note, truth' = truth, keepBackups,
    keepSlow,
  }
  action restoreStream = all {
    has("streamRestore"), streamCopy != [], left' = spend(left, "streamRestore"),
    stream' = { ...aged(streamCopy[0], now), fence: if (RULES.restored and (RULES.moveAll or row.st == "open")) stream.fence + 1 else streamCopy[0].fence },
    row' = if (RULES.restored and row.st == "open")
        { ...row, st: if (live(aged(streamCopy[0], now), now).exists(c => c.try == row.try)) "stored" else "unknown" }
      else row,
    env' = { ...env, restored: true }, now' = now, flight' = flight, note' = note, truth' = truth, keepBackups,
    keepSlow,
  }

  /// Dispatch settles an open try as soon as it can, so no day passes while it still could.
  val couldSettle = row.st == "open" and env.nats and env.disp and (RULES.settleAway or env.up)
  action tick = all {
    now < LAST, not(couldSettle), now' = now + 1, stream' = aged(stream, now + 1),
    row' = row, flight' = flight, note' = note, env' = env, truth' = truth, left' = left, keepBackups,
    keepSlow,
  }
  action done = all {
    now' = now, row' = row, stream' = stream, flight' = flight, note' = note, env' = env, truth' = truth, left' = left, keepBackups,
    keepSlow,
  }
  action step = any { send, land, settleTry, writeSlow, otherCopy, giveUp, notify, openLink, handOver, world, backUp, restoreDb, restoreStream, tick, done }

  /// The item goes to the agent under one try at most, whatever the host remembers.
  val shownOnce = truth.shown.size() <= 1
  /// No copy is first shown after the agent opened the notice's link.
  val neverAfterOpen = not(truth.afterOpen)
  /// "Stored" is true, so nothing is lost silently.
  val storedIsTrue = row.st == "stored" implies truth.stored.contains(row.try)
  /// "Held, not sent" is true.
  val heldIsTrue = row.st == "held" implies truth.shown == Set()
  /// "Unknown" needs a try that nobody could settle for the whole window, or a restore.
  val unknownIsRare = row.st == "unknown" implies (now >= row.at + WINDOW or env.restored)
  /// Without a restore, "unknown" needs an outage of Envoy or of Dispatch: an agent that is away is not enough.
  val unknownNeedsOutage = (row.st == "unknown" and not(env.restored)) implies (left.get("outage") < BUDGET.get("outage") or left.get("down") < BUDGET.get("down"))
  val safe = unknownNeedsOutage and shownOnce and neverAfterOpen and storedIsTrue and heldIsTrue and unknownIsRare

  val resentWhole = truth.shown.exists(n => n > 1)
  val settledAway = row.st == "held" and row.try > 0 and not(env.up)
  val lateRefused = row.st == "held" and flight != Set()
  val told = truth.opened
  val foundLate = row.st == "stored" and now >= row.at + WINDOW
}
