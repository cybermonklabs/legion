// -*- mode: Bluespec; -*-
/// One held send to one agent. Dispatch's row, Envoy's stream and a long-lived record in Envoy's
/// store decide together what became of it. Time is in days: the stream keeps a copy, and refuses
/// its repeat, for WINDOW days, and a released send tries for one day.
module held_send {
  /// The rules the construction adds. A false rule is a planted fault or an earlier design.
  const RULES: {
    mark: bool,         // the row is marked before a try leaves
    fence: bool,        // a copy names its try's fence, and a marker moves the fence where no copy is stored
    storeNamed: bool,   // a fence names its store, so a restored store's new fences are its own
    witness: bool,      // Envoy's store records the try before it leaves, and keeps what became of it
    tryNamed: bool,     // an answer, a marker and the check after a restore settle only the try they name
    resolver: bool,     // Envoy settles a recorded try while Dispatch is down
    reconcile: bool,    // an ended row is checked against Envoy's record before anyone relies on it
    incarnation: bool,  // Dispatch can tell that its own database was restored
    vouched: bool,      // a restored store counts only once Dispatch has checked it
    moveOld: bool,      // that check moves the fences that the backup brought back
    age: bool,          // an absent answer counts only inside the window
    refusalKeeps: bool, // a refused try leaves an earlier try's mark
    offerMark: bool,    // the relay records an offer on the copy's fence before it hands the copy over
    offerChecked: bool, // the relay offers no copy from a restored store before Dispatch checked it
    withdraw: bool,     // Envoy takes back a copy that was never offered, while the session is away
    offerWhole: bool,   // only in the store that recorded all of the copy's offers
    oldRefused: bool    // the database refuses an older build's writes to a send that can be held
  }
  /// How often each event of the environment may happen in one behaviour.
  const BUDGET: str -> int
  const LAST: int

  pure val WINDOW = 3
  pure val DAY = 1

  /// A fence, and so the one try that names it.
  type Fence = { id: int, n: int }
  pure val NONE: Fence = { id: 0, n: 0 }
  /// `on` and `at`: the mark of an unproven try, and `try`: the newest one.
  type Row = { st: str, start: int, on: bool, at: int, try: Fence }
  type Record = { st: str, at: int, try: Fence }
  /// A stored copy: when, which one, and the fence it names.
  type Copy = { at: int, k: int, f: Fence }
  /// `vouched`: Dispatch has checked this store since it was made. `old`: the fences of earlier
  /// stores that a backup brought back. `offer`: what became of the newest copy, and `home`: the
  /// store it was first stored in.
  type Nats = { id: int, copies: Set[Copy], fence: int, old: Set[Fence], rec: Record, vouched: bool, offer: str, home: int }
  type Sent = { f: Fence, src: str }
  type Env = { up: bool, disp: bool, nats: bool, build: str, dbRestored: bool }

  var now: int
  var row: Row
  var nats: Nats
  var flight: Set[Sent]
  var env: Env
  var dbCopy: List[Row]
  var natsCopy: List[Nats]
  var left: str -> int
  /// What really happened: how many copies were ever stored, and the events that destroyed evidence.
  var truth: { stored: int, lost: Set[str] }
  /// The copies that the agent was shown. It shows one copy once: that is the host's part.
  var agent: Set[int]

  /// The fence is the last one of its subject in this store.
  pure def standing(n: Nats, f: Fence): bool =
    not(RULES.fence) or f == NONE or n.old.contains(f)
      or (if (RULES.storeNamed) f == { id: n.id, n: n.fence } else f.n == n.fence)
  /// The copies that a relay may still offer.
  pure def live(n: Nats, t: int): Set[Copy] = n.copies.filter(c => t - c.at < WINDOW and standing(n, c.f))
  pure def fresh(at: int, t: int): bool = not(RULES.age) or t - at < WINDOW
  pure def move(n: Nats): Nats = { ...n, fence: if (RULES.fence) n.fence + 1 else n.fence }

  /// What Dispatch can conclude without a marker. "never": no try is unproven. "pending": a marker
  /// can settle the unproven try. "unchecked": the store was restored. "unknown": nothing can tell.
  pure def known(r: Row, n: Nats, e: Env, t: int): str =
    val whole = not(RULES.vouched) or n.vouched
    val ours = not(e.dbRestored) and r.on and (RULES.tryNamed implies n.rec.try == r.try)
    if (RULES.witness and n.rec.st == "stored" and (whole or ours)) "stored"
    else if (RULES.witness and whole) {
      if (n.rec.st == "withdrawn") "withdrawn"
      else if (n.rec.st == "pending") (if (fresh(n.rec.at, t)) "pending" else "unknown")
      else "never"
    }
    else if (r.on and whole) (if (fresh(r.at, t)) "pending" else "unknown")
    else if (RULES.incarnation and e.dbRestored) "unknown"
    else if (not(whole)) (if (r.on and not(n.copies.exists(c => t - c.at < WINDOW and c.f == r.try))) "unknown" else "unchecked")
    else "never"

  val knows = known(row, nats, env, now)
  val waiting = row.st == "open" or row.st == "held"

  pure def spend(m: str -> int, k: str): str -> int = m.set(k, m.get(k) - 1)
  def has(k: str): bool = left.get(k) > 0

  action init = all {
    now' = 0,
    row' = { st: "held", start: 0, on: false, at: 0, try: NONE },
    nats' = { id: 1, copies: Set(), fence: 0, old: Set(), rec: { st: "none", at: 0, try: NONE }, vouched: true, offer: "none", home: 1 },
    flight' = Set(),
    env' = { up: false, disp: true, nats: true, build: "new", dbRestored: false },
    dbCopy' = [],
    natsCopy' = [],
    left' = BUDGET,
    truth' = { stored: 0, lost: Set() },
    agent' = Set(),
  }

  /// Dispatch, on a build that carries the rules.
  val runs = env.disp and env.nats and env.build == "new"

  action keepBackups = all { dbCopy' = dbCopy, natsCopy' = natsCopy }
  action keepWorld = all { now' = now, flight' = flight, truth' = truth, agent' = agent, keepBackups }

  /// The session registers again: the retry day starts.
  action release = all {
    runs, row.st == "held", env.up,
    row' = { ...row, st: "open", start: now },
    nats' = nats, env' = env, left' = left, keepWorld,
  }

  action hold = all {
    runs, row.st == "open", not(env.up),
    row' = { ...row, st: "held" },
    nats' = nats, env' = env, left' = left, keepWorld,
  }

  /// Mark, record, fence, send. A crash can stop it after the mark or after the record.
  action publish = all {
    runs, row.st == "open", env.up, now < row.start + DAY, knows == "never", (RULES.vouched implies nats.vouched), has("publish"),
    nondet reached = Set("marked", "recorded", "sent").oneOf()
    val f: Fence = { id: nats.id, n: nats.fence + 1 }
    all {
      row' = { ...row, on: RULES.mark or row.on, at: now, try: f },
      nats' = {
        ...nats,
        rec: if (RULES.witness and reached != "marked") { st: "pending", at: now, try: f } else nats.rec,
        fence: if (reached == "sent") f.n else nats.fence,
      },
      flight' = if (reached == "sent") flight.union(Set({ f: f, src: "new" })) else flight,
      left' = spend(left, "publish"),
      now' = now, env' = env, keepBackups, truth' = truth, agent' = agent,
    }
  }

  /// The server takes a copy, at once or late, where the fence that the copy names still stands.
  action commit = all {
    env.nats, flight != Set(),
    nondet p = flight.oneOf()
    nondet answered = Set(true, false).oneOf()
    val stores = standing(nats, p.f)
    val settles = answered and env.disp and stores and waiting and (RULES.tryNamed implies (p.src == "old" or row.try == p.f))
    all {
      flight' = flight.exclude(Set(p)),
      nats' = {
        ...nats,
        copies: if (stores) nats.copies.union(Set({ at: now, k: truth.stored + 1, f: p.f })) else nats.copies,
        offer: if (stores) "none" else nats.offer,
        home: if (stores) nats.id else nats.home,
        rec: if (settles and RULES.witness and env.build == "new") { st: "stored", at: now, try: p.f } else nats.rec,
      },
      truth' = if (stores) { ...truth, stored: truth.stored + 1 } else truth,
      row' = if (settles) { ...row, st: "stored", on: false } else row,
      now' = now, agent' = agent, env' = env, keepBackups, left' = left,
    }
  }

  /// A copy that never reaches the server, or that the server refuses.
  action drop = all {
    flight != Set(),
    nondet p = flight.oneOf()
    nondet refused = Set(true, false).oneOf()
    val clears = refused and env.disp and not(RULES.refusalKeeps)
    all {
      flight' = flight.exclude(Set(p)),
      row' = if (clears) { ...row, on: false } else row,
      nats' = if (clears) { ...nats, rec: { ...nats.rec, st: "none" } } else nats,
      now' = now, env' = env, keepBackups, left' = left, truth' = truth, agent' = agent,
    }
  }

  /// The marker of try `f`: a duplicate where its copy is stored, else it moves the fence.
  pure def marker(n: Nats, f: Fence, t: int): { found: bool, nats: Nats } =
    val found = live(n, t).exists(c => RULES.tryNamed implies c.f == f)
    val after = if (found) n else if (n.old.contains(f)) { ...n, old: n.old.exclude(Set(f)) } else move(n)
    { found: found, nats: if (RULES.witness) { ...after, rec: { st: if (found) "stored" else "none", at: t, try: f } } else after }

  action settle = all {
    runs, waiting or RULES.reconcile, knows == "pending",
    val r = marker(nats, if (RULES.witness) nats.rec.try else row.try, now)
    all {
      nats' = r.nats,
      row' = if (r.found) { ...row, st: "stored", on: false, try: if (RULES.witness) nats.rec.try else row.try } else { ...row, on: false },
      env' = env, left' = left, keepWorld,
    }
  }

  /// Envoy does the same while Dispatch is down, and its record keeps the answer.
  action settleInEnvoy = all {
    RULES.resolver, env.nats, (RULES.vouched implies nats.vouched), nats.rec.st == "pending", fresh(nats.rec.at, now),
    nats' = marker(nats, nats.rec.try, now).nats,
    row' = row, env' = env, left' = left, keepWorld,
  }

  /// Envoy's record already holds the answer.
  action settleFromRecord = all {
    runs, waiting or (RULES.reconcile and row.st == "absent"), knows == "stored",
    row' = { ...row, st: "stored", on: false, try: nats.rec.try },
    nats' = nats, env' = env, left' = left, keepWorld,
  }

  /// A restored database: every row takes what Envoy's record says. Without `incarnation`, Dispatch
  /// cannot tell that it was restored, and does this at any time.
  action checkRestoredDb = all {
    runs, RULES.reconcile, RULES.witness, RULES.incarnation implies env.dbRestored, nats.vouched,
    knows == "never" or knows == "stored",
    env' = { ...env, dbRestored: false },
    row' = { ...row, on: false, try: nats.rec.try, st: if (knows == "stored") "stored" else if (row.st == "stored") "held" else row.st },
    nats' = nats, left' = left,
    truth' = { ...truth, lost: truth.lost.exclude(Set("db")) },
    now' = now, flight' = flight, agent' = agent, keepBackups,
  }

  /// A restored store: only the copy of the send's newest try counts, and only where that try was not
  /// settled otherwise. The check moves every other fence that the backup brought back.
  action checkRestoredNats = all {
    runs, RULES.reconcile, RULES.witness, RULES.incarnation implies not(env.dbRestored), not(nats.vouched),
    val counts = row.on or row.st == "stored"
    val found = nats.copies.exists(c => now - c.at < WINDOW and counts and (RULES.tryNamed implies c.f == row.try))
    all {
      not(row.on) or found,
      row' = if (row.on) { ...row, st: "stored", on: false } else row,
      nats' = {
        ...(if (RULES.moveOld) { ...move(nats), old: nats.old.filter(f => counts and f == row.try) } else nats),
        vouched: true,
        rec: { st: if (counts) "stored" else "none", at: now, try: row.try },
      },
      env' = env, left' = left,
      truth' = { ...truth, lost: truth.lost.exclude(Set("nats")) },
      now' = now, flight' = flight, agent' = agent, keepBackups,
    },
  }

  /// The day is over and no try is unproven: the send ends as not stored.
  action stop = all {
    runs, row.st == "open", now >= row.start + DAY, knows == "never",
    row' = { ...row, st: "absent", on: false },
    nats' = nats, env' = env, left' = left, keepWorld,
  }

  /// The relay offers a copy: it records the offer, hands the copy over, and records the
  /// acknowledgement. A crash can stop it after each step.
  action offer = all {
    env.nats, env.up, nats.offer != "taken", (RULES.offerChecked implies nats.vouched), live(nats, now) != Set(),
    nondet c = live(nats, now).oneOf()
    nondet reached = Set("offered", "shown", "taken").oneOf()
    all {
      reached == "taken" or has("answerLost"),
      nats' = if (RULES.offerMark or reached == "taken") { ...nats, offer: if (reached == "taken") "taken" else "offered" } else nats,
      agent' = if (reached == "offered") agent else agent.union(Set(c.k)),
      left' = if (reached == "taken") left else spend(left, "answerLost"),
    },
    now' = now, row' = row, flight' = flight, env' = env, keepBackups, truth' = truth,
  }

  pure def canWithdraw(n: Nats, e: Env): bool =
    RULES.withdraw and e.nats and (RULES.vouched implies n.vouched) and not(e.up) and n.offer == "none" and (RULES.offerWhole implies n.home == n.id)

  /// The session is away and nobody was offered the copy: Envoy takes it back by moving its fence.
  action withdraw = all {
    canWithdraw(nats, env), live(nats, now) != Set(),
    nats' = { ...move(nats), copies: Set(), old: Set(), rec: { ...nats.rec, st: "withdrawn", at: now } },
    row' = row, env' = env, left' = left, keepWorld,
  }

  /// Dispatch reads that, and the send waits again.
  action waitAgain = all {
    runs, knows == "withdrawn",
    row' = { ...row, st: "held", on: false, try: nats.rec.try },
    nats' = { ...nats, rec: { ...nats.rec, st: "none", at: now } },
    env' = env, left' = left, keepWorld,
  }

  /// A person retries an ended send.
  action retry = all {
    env.disp, env.nats, has("retry"), row.st == "absent",
    if (env.build == "new") all {
      RULES.reconcile implies knows == "never",
      row' = { ...row, st: if (env.up) "open" else "held", start: now },
      flight' = flight,
    } else all {
      not(RULES.oldRefused),
      row' = { ...row, st: "open", start: now },
      flight' = flight.union(Set({ f: NONE, src: "old" })),
    },
    left' = spend(left, "retry"),
    now' = now, nats' = nats, env' = env, keepBackups, truth' = truth, agent' = agent,
  }

  /// A rollback to a build that knows none of the rules, and the upgrade after it.
  action buildChanges = all {
    env.disp, has("old"),
    env' = { ...env, build: if (env.build == "new") "old" else "new" },
    left' = spend(left, "old"),
    row' = row, nats' = nats, keepWorld,
  }

  /// An older build publishes with no mark, record or fence.
  action oldBuildPublishes = all {
    not(RULES.oldRefused), env.disp, env.nats, env.build == "old", waiting, now < row.start + DAY, has("publish"),
    flight' = flight.union(Set({ f: NONE, src: "old" })),
    left' = spend(left, "publish"),
    row' = row, now' = now, nats' = nats, env' = env, keepBackups, truth' = truth, agent' = agent,
  }

  action oldBuildStops = all {
    not(RULES.oldRefused), env.disp, env.build == "old", waiting, now >= row.start + DAY,
    row' = { ...row, st: "absent" },
    nats' = nats, env' = env, left' = left, keepWorld,
  }

  action sessionChanges = all {
    has("session"),
    env' = { ...env, up: not(env.up) },
    left' = spend(left, "session"),
    row' = row, nats' = nats, keepWorld,
  }

  action dispatchStopsOrStarts = all {
    has("dispatchDown") or not(env.disp),
    env' = { ...env, disp: not(env.disp) },
    left' = if (env.disp) spend(left, "dispatchDown") else left,
    row' = row, nats' = nats, keepWorld,
  }

  action natsStopsOrStarts = all {
    has("natsDown") or not(env.nats),
    env' = { ...env, nats: not(env.nats) },
    left' = if (env.nats) spend(left, "natsDown") else left,
    row' = row, nats' = nats, keepWorld,
  }

  action backUp = any {
    all { dbCopy == [], has("dbRestore"), dbCopy' = [row], natsCopy' = natsCopy },
    all { natsCopy == [], has("natsRestore"), env.nats, natsCopy' = [nats], dbCopy' = dbCopy },
  }
  action backUpAll = all {
    backUp,
    now' = now, row' = row, nats' = nats, flight' = flight, env' = env, left' = left, truth' = truth, agent' = agent,
  }

  /// Dispatch's database goes back to its backup.
  action restoreDb = all {
    dbCopy != [], has("dbRestore"),
    row' = dbCopy[0],
    env' = { ...env, dbRestored: true },
    left' = spend(left, "dbRestore"),
    truth' = { ...truth, lost: truth.lost.union(Set("db")) },
    now' = now, nats' = nats, flight' = flight, agent' = agent, keepBackups,
  }

  /// Envoy's store goes back to its backup under a new identity, and holds the fences of the backup.
  action restoreNats = all {
    natsCopy != [], has("natsRestore"),
    val from = natsCopy[0]
    nats' = { ...from, id: nats.id + 1, vouched: false, old: if (RULES.storeNamed) from.old.union(Set({ id: from.id, n: from.fence })) else from.old },
    left' = spend(left, "natsRestore"),
    truth' = { ...truth, lost: truth.lost.union(Set("nats"))
      .union(if (nats.rec.st == "pending" or row.on) Set("natsWhilePending") else Set())
      .union(if (nats.offer != "taken" and truth.stored > 0) Set("natsWhileUnread") else Set()) },
    now' = now, row' = row, flight' = flight, env' = env, agent' = agent, keepBackups,
  }

  /// A day passes. While something that can do it runs, a pending try is settled inside its window,
  /// and an unread copy is offered or taken back before it expires: the one timing assumption.
  action tick = all {
    now < LAST,
    val at = if (RULES.witness and nats.rec.st == "pending") nats.rec.at else row.at
    val lastChance = knows == "pending" and now + 1 - at >= WINDOW
    val couldSettle = runs or (RULES.resolver and env.nats and nats.rec.st == "pending")
    val expires = live(nats, now).exists(c => now + 1 - c.at >= WINDOW)
    val undecided = expires and nats.offer == "none"
    val couldDecide = env.nats and ((env.up and (RULES.offerChecked implies nats.vouched)) or canWithdraw(nats, env))
    all {
      not(lastChance and couldSettle),
      not(undecided and couldDecide),
      truth' = { ...truth, lost: truth.lost
        .union(if (lastChance) Set(if (not(env.nats)) "natsDownForWindow" else "dispatchDownForWindow") else Set())
        .union(if (undecided and not(env.nats)) Set("natsDownAtExpiry") else Set())
        .union(if (undecided and env.nats and not(couldDecide) and (not(nats.vouched) or nats.home != nats.id)) Set("natsWhileUnread") else Set())
        .union(if (expires and nats.offer == "offered") Set("offeredUnheard") else Set()) },
    },
    agent' = agent,
    now' = now + 1,
    nats' = { ...nats, copies: nats.copies.filter(c => now + 1 - c.at < WINDOW and standing(nats, c.f)) },
    row' = row, flight' = flight, env' = env, keepBackups, left' = left,
  }

  action done = all { row' = row, nats' = nats, env' = env, left' = left, keepWorld }

  action step = any {
    release, hold, publish, commit, drop, settle, settleInEnvoy, settleFromRecord, checkRestoredDb, checkRestoredNats,
    stop, offer, withdraw, waitAgain, retry, buildChanges, oldBuildPublishes, oldBuildStops, sessionChanges,
    dispatchStopsOrStarts, natsStopsOrStarts, backUpAll, restoreDb, restoreNats, tick, done,
  }

  val newBuild = env.build == "new"
  /// A checked store never holds two copies that a relay may offer.
  val once = nats.vouched implies live(nats, now).size() <= 1
  /// The agent is never shown the message twice.
  val shownOnce = agent.size() <= 1
  /// A message whose copy expired before anybody was shown it waits again, or one of these events
  /// explains it. A restored store is judged once Dispatch checked it.
  pure val UNREAD = Set("natsDownAtExpiry", "natsWhileUnread", "offeredUnheard")
  val noSilentLoss = (not(env.dbRestored) and nats.vouched and row.st == "stored" and nats.rec.st != "withdrawn" and live(nats, now) == Set() and agent == Set())
    implies truth.lost.exists(c => UNREAD.contains(c))
  /// Envoy calls a message taken only when the agent was shown it.
  val honestTaken = nats.offer == "taken" implies agent != Set()
  /// A send that Dispatch reports as not stored was never shown, and has no copy that can be.
  val honestStop = (newBuild and row.st == "absent" and (RULES.reconcile implies knows == "never")) implies (agent == Set() and live(nats, now) == Set())
  /// A send that Dispatch reports as stored was.
  val honestStored = row.st == "stored" implies truth.stored > 0
  /// Dispatch sends only a message with no copy that anybody was, or can be, shown.
  val neverMeansNever = (newBuild and waiting and knows == "never") implies (live(nats, now) == Set() and agent == Set())
  /// A send becomes unknown only after one of these events.
  val unknownOnlyFromNamed = (newBuild and waiting and knows == "unknown") implies
    (truth.lost.contains("natsWhilePending") or truth.lost.contains("natsDownForWindow") or (truth.lost.contains("db") and truth.lost.contains("nats")))

  val safe = once and shownOnce and noSilentLoss and honestTaken and honestStop and honestStored and neverMeansNever and unknownOnlyFromNamed

  /// Behaviours the model must reach, or the properties say little.
  val lateCopyRefused = flight.exists(p => not(standing(nats, p.f)))
  val sentAfterLongWait = row.st == "stored" and truth.stored == 1 and row.start > WINDOW
  val retriedAndShown = agent != Set() and left.get("retry") < BUDGET.get("retry")
  val shownAfterWithdraw = truth.stored == 2 and agent == Set(2)
  val shownAfterRestore = nats.id > 1 and nats.vouched and nats.home == nats.id and agent != Set()
  val unknownReached = newBuild and waiting and knows == "unknown"
}
