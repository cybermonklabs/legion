// -*- mode: Bluespec; -*-
/// One held send, one key, one agent. Dispatch's row, Envoy's stream and a long-lived witness in
/// Envoy's store decide together whether the key was stored. Time is in days: the stream keeps a
/// copy, and refuses its repeat, for WINDOW days, and a released send tries for one day.
module held_send {
  /// The rules the construction adds. A false rule is a planted fault or an earlier design.
  const RULES: {
    mark: bool,         // the row is marked before a publish leaves
    fence: bool,        // a publish carries the key's fence in this store, and a read first moves it
    witness: bool,      // Envoy's store records the key before the publish, and keeps its outcome
    resolver: bool,     // Envoy settles a witnessed key while Dispatch is down
    reconcile: bool,    // an ended row is checked against the witness before anyone relies on it
    incarnation: bool,  // Dispatch can tell that its own database was restored
    vouched: bool,      // a restored store counts only once Dispatch has checked its keys against its rows
    age: bool,          // an absent answer counts only inside the window
    refusalKeeps: bool, // a refused try leaves an earlier try's mark
    oldRefused: bool    // the database refuses an older build's writes to a send that can be held
  }
  /// How often each event of the environment may happen in one behaviour.
  const BUDGET: str -> int
  const LAST: int

  pure val WINDOW = 3
  pure val DAY = 1

  /// `on` and `at`: the mark of an unproven try.
  type Row = { st: str, start: int, on: bool, at: int }
  type Witness = { st: str, at: int }
  /// `vouched`: Dispatch has checked this store since it was made, so its witness is complete.
  type Nats = { id: int, copies: Set[int], fence: int, wit: Witness, vouched: bool }
  /// A publish on its way: the store and fence it names, and the build that sent it.
  type Sent = { id: int, fence: int, src: str }
  type Env = { up: bool, disp: bool, nats: bool, build: str, dbRestored: bool }

  var now: int
  var row: Row
  var nats: Nats
  var flight: Set[Sent]
  var env: Env
  var dbCopy: List[Row]
  var natsCopy: List[Nats]
  var left: str -> int
  /// What really happened: copies ever stored, and the events that destroyed evidence.
  var truth: { stored: int, lost: Set[str] }

  pure def live(copies: Set[int], t: int): Set[int] = copies.filter(c => t - c < WINDOW)
  pure def fresh(at: int, t: int): bool = not(RULES.age) or t - at < WINDOW

  /// What Dispatch can conclude about the key without a read.
  /// "never": no try is unproven. "pending": a try is unproven and a read can settle it.
  /// "stored": the witness says so. "unknown": no read can settle it any more.
  pure def known(r: Row, n: Nats, e: Env, t: int): str =
    val whole = not(RULES.vouched) or n.vouched
    if (RULES.witness and n.wit.st == "stored") "stored"
    else if (RULES.witness and whole) {
      if (n.wit.st == "pending") (if (fresh(n.wit.at, t)) "pending" else "unknown") else "never"
    }
    else if (r.on) (if (whole and fresh(r.at, t)) "pending" else "unknown")
    else if (RULES.incarnation and e.dbRestored) "unknown"
    else "never"

  val knows = known(row, nats, env, now)
  val waiting = row.st == "open" or row.st == "held"

  pure def spend(m: str -> int, k: str): str -> int = m.set(k, m.get(k) - 1)
  def has(k: str): bool = left.get(k) > 0

  action init = all {
    now' = 0,
    row' = { st: "held", start: 0, on: false, at: 0 },
    nats' = { id: 1, copies: Set(), fence: 0, wit: { st: "none", at: 0 }, vouched: true },
    flight' = Set(),
    env' = { up: false, disp: true, nats: true, build: "new", dbRestored: false },
    dbCopy' = [],
    natsCopy' = [],
    left' = BUDGET,
    truth' = { stored: 0, lost: Set() },
  }

  /// Dispatch, on a build that carries the rules.
  val runs = env.disp and env.nats and env.build == "new"

  action keepStores = all { dbCopy' = dbCopy, natsCopy' = natsCopy }

  /// The session registers again: the retry day starts.
  action release = all {
    runs, row.st == "held", env.up,
    row' = { ...row, st: "open", start: now },
    now' = now, nats' = nats, flight' = flight, env' = env, keepStores, left' = left, truth' = truth,
  }

  action hold = all {
    runs, row.st == "open", not(env.up),
    row' = { ...row, st: "held" },
    now' = now, nats' = nats, flight' = flight, env' = env, keepStores, left' = left, truth' = truth,
  }

  /// Mark, witness, fence, send. A crash can stop it after the mark or after the witness.
  action publish = all {
    runs, row.st == "open", env.up, now < row.start + DAY, knows == "never", (RULES.vouched implies nats.vouched), has("publish"),
    nondet reached = Set("marked", "witnessed", "sent").oneOf()
    val f = nats.fence + 1
    all {
      row' = if (RULES.mark) { ...row, on: true, at: now } else row,
      nats' = {
        ...nats,
        wit: if (RULES.witness and reached != "marked") { st: "pending", at: now } else nats.wit,
        fence: if (reached == "sent") f else nats.fence,
      },
      flight' = if (reached == "sent") flight.union(Set({ id: nats.id, fence: f, src: "new" })) else flight,
      left' = spend(left, "publish"),
      now' = now, env' = env, keepStores, truth' = truth,
    }
  }

  /// The server takes a publish, at once or late. It refuses a stale fence, a fence of another
  /// store and a repeated key.
  action commit = all {
    env.nats, flight != Set(),
    nondet p = flight.oneOf()
    nondet answered = Set(true, false).oneOf()
    val refused = RULES.fence and p.src == "new" and not(p.id == nats.id and p.fence == nats.fence)
    val stores = not(refused) and live(nats.copies, now) == Set()
    val settles = answered and env.disp and not(refused) and waiting
    all {
      flight' = flight.exclude(Set(p)),
      nats' = {
        ...nats,
        copies: if (stores) nats.copies.union(Set(now)) else nats.copies,
        wit: if (settles and RULES.witness and env.build == "new") { st: "stored", at: now } else nats.wit,
      },
      truth' = if (stores) { ...truth, stored: truth.stored + 1 } else truth,
      row' = if (settles) { ...row, st: "stored", on: false } else row,
      now' = now, env' = env, keepStores, left' = left,
    }
  }

  /// A publish that never reaches the server, or that the server refuses.
  action drop = all {
    flight != Set(),
    nondet p = flight.oneOf()
    nondet refused = Set(true, false).oneOf()
    val clears = refused and env.disp and not(RULES.refusalKeeps)
    all {
      flight' = flight.exclude(Set(p)),
      row' = if (clears) { ...row, on: false } else row,
      nats' = if (clears) { ...nats, wit: { ...nats.wit, st: "none" } } else nats,
      now' = now, env' = env, keepStores, left' = left, truth' = truth,
    }
  }

  pure def afterRead(n: Nats, t: int): { found: bool, nats: Nats } =
    val found = live(n.copies, t) != Set()
    {
      found: found,
      nats: {
        ...n,
        fence: if (RULES.fence) n.fence + 1 else n.fence,
        wit: if (not(RULES.witness)) n.wit else if (found) { st: "stored", at: t } else { st: "none", at: t },
      },
    }

  /// Move the fence, then read the stream through it. Dispatch does this for its own pending key.
  action resolve = all {
    runs, waiting or RULES.reconcile, knows == "pending", has("read"),
    val r = afterRead(nats, now)
    all {
      nats' = r.nats,
      row' = if (r.found) { ...row, st: "stored", on: false } else { ...row, on: false },
      left' = spend(left, "read"),
      now' = now, flight' = flight, env' = env, keepStores, truth' = truth,
    }
  }

  /// Envoy does the same while Dispatch is down, and the witness keeps the answer.
  action resolveInEnvoy = all {
    RULES.resolver, env.nats, nats.wit.st == "pending", fresh(nats.wit.at, now), has("read"),
    nats' = afterRead(nats, now).nats,
    left' = spend(left, "read"),
    now' = now, row' = row, flight' = flight, env' = env, keepStores, truth' = truth,
  }

  /// The witness already holds the answer.
  action settleFromWitness = all {
    runs, waiting or (RULES.reconcile and row.st == "absent"), knows == "stored",
    row' = { ...row, st: "stored", on: false },
    now' = now, nats' = nats, flight' = flight, env' = env, keepStores, left' = left, truth' = truth,
  }

  /// Once one store has checked the other after a restore, the doubt that the restore raised ends.
  /// A restored database reads the witness; a restored store takes what the database knows.
  action checkAfterRestore = all {
    runs, RULES.reconcile, RULES.witness,
    any {
      all {
        env.dbRestored, nats.vouched, knows == "never",
        env' = { ...env, dbRestored: false },
        row' = { ...row, on: false },
        nats' = nats,
        truth' = { ...truth, lost: truth.lost.exclude(Set("db")) },
      },
      all {
        not(env.dbRestored), not(nats.vouched), not(row.on),
        env' = env,
        row' = row,
        nats' = { ...nats, vouched: true, wit: { st: if (row.st == "stored") "stored" else "none", at: now } },
        truth' = { ...truth, lost: truth.lost.exclude(Set("nats")) },
      },
    },
    now' = now, flight' = flight, keepStores, left' = left,
  }

  /// The day is over and no try is unproven: the send ends as not stored.
  action stop = all {
    runs, row.st == "open", now >= row.start + DAY, knows == "never",
    row' = { ...row, st: "absent", on: false },
    now' = now, nats' = nats, flight' = flight, env' = env, keepStores, left' = left, truth' = truth,
  }

  /// A person retries an ended send, under the same key.
  action retry = all {
    env.disp, env.nats, has("retry"), row.st == "absent",
    if (env.build == "new") all {
      RULES.reconcile implies knows == "never",
      row' = { ...row, st: if (env.up) "open" else "held", start: now },
      flight' = flight,
    } else all {
      not(RULES.oldRefused),
      row' = { ...row, st: "open", start: now },
      flight' = flight.union(Set({ id: nats.id, fence: 0, src: "old" })),
    },
    left' = spend(left, "retry"),
    now' = now, nats' = nats, env' = env, keepStores, truth' = truth,
  }

  /// A rollback to a build that knows none of the rules, and the upgrade after it.
  action buildChanges = all {
    env.disp, has("old"),
    env' = { ...env, build: if (env.build == "new") "old" else "new" },
    left' = spend(left, "old"),
    now' = now, row' = row, nats' = nats, flight' = flight, keepStores, truth' = truth,
  }

  /// An older build publishes with no mark, witness or fence.
  action oldBuildPublishes = all {
    not(RULES.oldRefused), env.disp, env.nats, env.build == "old", waiting, now < row.start + DAY, has("publish"),
    row' = row,
    flight' = flight.union(Set({ id: nats.id, fence: 0, src: "old" })),
    left' = spend(left, "publish"),
    now' = now, nats' = nats, env' = env, keepStores, truth' = truth,
  }

  action oldBuildStops = all {
    not(RULES.oldRefused), env.disp, env.build == "old", waiting, now >= row.start + DAY,
    row' = { ...row, st: "absent" },
    now' = now, nats' = nats, flight' = flight, env' = env, keepStores, left' = left, truth' = truth,
  }

  action sessionChanges = all {
    has("session"),
    env' = { ...env, up: not(env.up) },
    left' = spend(left, "session"),
    now' = now, row' = row, nats' = nats, flight' = flight, keepStores, truth' = truth,
  }

  action dispatchStopsOrStarts = all {
    has("dispatchDown") or not(env.disp),
    env' = { ...env, disp: not(env.disp) },
    left' = if (env.disp) spend(left, "dispatchDown") else left,
    now' = now, row' = row, nats' = nats, flight' = flight, keepStores, truth' = truth,
  }

  action natsStopsOrStarts = all {
    has("natsDown") or not(env.nats),
    env' = { ...env, nats: not(env.nats) },
    left' = if (env.nats) spend(left, "natsDown") else left,
    now' = now, row' = row, nats' = nats, flight' = flight, keepStores, truth' = truth,
  }

  action backUp = any {
    all { dbCopy == [], has("dbRestore"), dbCopy' = [row], natsCopy' = natsCopy,
      now' = now, row' = row, nats' = nats, flight' = flight, env' = env, left' = left, truth' = truth },
    all { natsCopy == [], has("natsRestore"), env.nats, natsCopy' = [nats], dbCopy' = dbCopy,
      now' = now, row' = row, nats' = nats, flight' = flight, env' = env, left' = left, truth' = truth },
  }

  /// Dispatch's database goes back to its backup.
  action restoreDb = all {
    dbCopy != [], has("dbRestore"),
    row' = dbCopy[0],
    env' = { ...env, dbRestored: true },
    left' = spend(left, "dbRestore"),
    truth' = { ...truth, lost: truth.lost.union(Set("db")) },
    now' = now, nats' = nats, flight' = flight, keepStores,
  }

  /// Envoy's store goes back to its backup under a new identity.
  action restoreNats = all {
    natsCopy != [], has("natsRestore"),
    nats' = { ...natsCopy[0], id: nats.id + 1, vouched: false },
    left' = spend(left, "natsRestore"),
    truth' = { ...truth, lost: truth.lost.union(if (nats.wit.st == "pending" or row.on) Set("nats", "natsWhilePending") else Set("nats")) },
    now' = now, row' = row, flight' = flight, env' = env, keepStores,
  }

  /// A day passes. A pending key is settled inside its window while something that can settle it
  /// runs: that is the construction's one timing assumption.
  action tick = all {
    now < LAST,
    val at = if (RULES.witness and nats.wit.st == "pending") nats.wit.at else row.at
    val lastChance = knows == "pending" and now + 1 - at >= WINDOW
    val couldSettle = has("read") and (runs or (RULES.resolver and env.nats and nats.wit.st == "pending"))
    all {
      not(lastChance and couldSettle),
      truth' = if (not(lastChance)) truth
        else { ...truth, lost: truth.lost.union(Set(if (not(env.nats)) "natsDownForWindow" else "dispatchDownForWindow")) },
    },
    now' = now + 1,
    nats' = { ...nats, copies: live(nats.copies, now + 1) },
    row' = row, flight' = flight, env' = env, keepStores, left' = left,
  }

  action done = all {
    now' = now, row' = row, nats' = nats, flight' = flight, env' = env, keepStores, left' = left, truth' = truth,
  }

  action step = any {
    release, hold, publish, commit, drop, resolve, resolveInEnvoy, settleFromWitness, checkAfterRestore, stop, retry,
    buildChanges, oldBuildPublishes, oldBuildStops, sessionChanges, dispatchStopsOrStarts, natsStopsOrStarts,
    backUp, restoreDb, restoreNats, tick, done,
  }

  val newBuild = env.build == "new"
  /// The stream never stores the key twice.
  val once = truth.stored <= 1
  /// A send that Dispatch reports as not stored has no copy, now or later. With `reconcile`,
  /// Dispatch reports an ended row only after it has read the witness.
  val honestStop = (newBuild and row.st == "absent" and (RULES.reconcile implies knows == "never")) implies truth.stored == 0
  /// A send that Dispatch reports as stored has one.
  val honestStored = row.st == "stored" implies truth.stored > 0
  /// Dispatch never believes that a key was not tried while a copy of it is stored.
  val neverMeansNever = (newBuild and waiting and knows == "never") implies truth.stored == 0
  /// A send becomes unknown only after one of these events.
  pure val NAMED = Set("natsWhilePending", "natsDownForWindow")
  val unknownNow = newBuild and waiting and knows == "unknown"
  val unknownOnlyFromNamed = (newBuild and waiting and knows == "unknown") implies
    (truth.lost.exists(c => NAMED.contains(c)) or (truth.lost.contains("db") and truth.lost.contains("nats")))

  val safe = once and honestStop and honestStored and neverMeansNever and unknownOnlyFromNamed

  /// Behaviours the model must reach, or the properties say little.
  val lateOriginalOutlived = row.st == "absent" and flight.exists(p => p.src == "new" and p.fence < nats.fence)
  val lateOriginalOfOldStore = flight.exists(p => p.src == "new" and p.id < nats.id)
  val sentAfterLongWait = row.st == "stored" and truth.stored == 1 and row.start > WINDOW
  val settledByRead = row.st == "stored" and left.get("read") < BUDGET.get("read")
  val retriedAndStored = row.st == "stored" and left.get("retry") < BUDGET.get("retry")
  val unknownReached = newBuild and waiting and knows == "unknown"
}
