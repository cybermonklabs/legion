// -*- mode: Bluespec; -*-
/// One held send to one agent. Envoy keeps one long-lived record for it, which names the only try
/// that may be handed over and says whether it was offered. A relay claims the record before it
/// hands a copy over, and Dispatch replaces or retires a try only while the record is unclaimed. So
/// a copy of any other try is dead, whenever it lands. Each action writes one store. Time is in days.
module held_send {
  /// The rules. A false rule is a planted fault.
  const RULES: {
    mark: bool,         // Dispatch's row is marked before a try is recorded or sent
    claim: bool,        // the relay records the offer before it hands a copy over
    tryNamed: bool,     // the relay hands over only the try that the record names
    unclaimedOnly: bool,// a try is replaced or retired only while nobody was offered it
    retire: bool,       // Dispatch ends a send as not delivered only once the record names no try
    checked: bool,      // a restored record counts, and is offered, only once Dispatch checked it
    compare: bool,      // after its own restore, Dispatch takes each row from the record
    incarnation: bool,  // Dispatch can tell that its database was restored
    oldRefused: bool,   // the database refuses an older Dispatch's writes to a send that can be held
    oldRelayBlind: bool // an older listener does not see a held copy
  }
  const BUDGET: str -> int
  const LAST: int

  pure val WINDOW = 3
  pure val DAY = 1

  /// `on`: a try may be out, and `try`: the newest one, 0 where none is.
  type Row = { st: str, start: int, on: bool, try: int }
  /// `offer`: "none", "offered" or "taken". `store`: the record store in which it was last checked.
  type Record = { try: int, offer: str, store: int }
  type Copy = { at: int, try: int }
  type Env = { up: bool, disp: bool, nats: bool, build: str, relay: str, dbRestored: bool }

  var now: int
  var row: Row
  var rec: Record
  /// The identity of the record store, which a restore changes.
  var store: int
  var copies: Set[Copy]
  /// The tries on their way. An older Dispatch's have negative numbers.
  var flight: Set[int]
  var env: Env
  var dbCopy: List[Row]
  var recCopy: List[Record]
  var streamCopy: List[Set[Copy]]
  var left: str -> int
  /// What really happened: the tries made, and the restores that lost evidence.
  var truth: { tries: int, lost: Set[str] }
  /// The tries that the agent was shown. It shows one copy once: that is the host's part.
  var agent: Set[int]

  pure def live(cs: Set[Copy], t: int): Set[Copy] = cs.filter(c => t - c.at < WINDOW)
  pure def whole(r: Record, s: int): bool = RULES.checked implies r.store == s

  /// What Dispatch can conclude. "free": nobody was offered it. "offered": a relay handed it over, or
  /// may have, and may do so again. "taken": the agent has it. "unchecked": the record store was
  /// restored. "unknown": the offer's outcome, or the offers themselves, are lost.
  val knows: str =
    if (rec.offer == "taken" and (whole(rec, store) or (not(env.dbRestored) and rec.try == row.try))) "taken"
    else if (whole(rec, store)) {
      if (rec.offer == "none") "free"
      else if (live(copies, now).exists(c => c.try == rec.try)) "offered"
      else "unknown"
    }
    else if (row.on or (RULES.incarnation and env.dbRestored)) "unknown"
    else "unchecked"

  val waiting = row.st == "open" or row.st == "held"
  val runs = env.disp and env.nats and env.build == "new"

  pure def spend(m: str -> int, k: str): str -> int = m.set(k, m.get(k) - 1)
  def has(k: str): bool = left.get(k) > 0

  action keepBackups = all { dbCopy' = dbCopy, recCopy' = recCopy, streamCopy' = streamCopy }
  action keepEnvoy = all { rec' = rec, store' = store, copies' = copies }
  action keepWorld = all { now' = now, flight' = flight, truth' = truth, agent' = agent, keepBackups }

  action init = all {
    now' = 0,
    row' = { st: "held", start: 0, on: false, try: 0 },
    rec' = { try: 0, offer: "none", store: 1 },
    store' = 1,
    copies' = Set(),
    flight' = Set(),
    env' = { up: false, disp: true, nats: true, build: "new", relay: "new", dbRestored: false },
    dbCopy' = [],
    recCopy' = [],
    streamCopy' = [],
    left' = BUDGET,
    truth' = { tries: 0, lost: Set() },
    agent' = Set(),
  }

  /// The session registers again: the retry day starts.
  action release = all {
    runs, row.st == "held", env.up,
    row' = { ...row, st: "open", start: now },
    keepEnvoy, env' = env, left' = left, keepWorld,
  }

  action hold = all {
    runs, row.st == "open", not(env.up),
    row' = { ...row, st: "held" },
    keepEnvoy, env' = env, left' = left, keepWorld,
  }

  val mayReplace = whole(rec, store) and (RULES.unclaimedOnly implies rec.offer == "none")

  /// Mark, record, send. The record's write replaces the earlier try, and is refused once that try
  /// was offered. A crash can stop it after each step.
  action publish = all {
    runs, row.st == "open", env.up, now < row.start + DAY, mayReplace, knows != "taken", has("publish"),
    RULES.incarnation implies not(env.dbRestored),
    nondet reached = Set("marked", "recorded", "sent").oneOf()
    val n = truth.tries + 1
    all {
      row' = { ...row, on: RULES.mark or row.on, try: n },
      rec' = if (reached == "marked") rec else { try: n, offer: "none", store: store },
      flight' = if (reached == "sent") flight.union(Set(n)) else flight,
      truth' = { ...truth, tries: n },
      left' = spend(left, "publish"),
      store' = store, copies' = copies, now' = now, env' = env, keepBackups, agent' = agent,
    }
  }

  /// The stream stores a copy, at once or late. Nothing is refused here: a copy of another try is dead.
  action commit = all {
    env.nats, flight != Set(),
    nondet p = flight.oneOf()
    nondet answered = Set(true, false).oneOf()
    all {
      flight' = flight.exclude(Set(p)),
      copies' = copies.union(Set({ at: now, try: p })),
      row' = if (answered and env.disp and waiting and row.try == p) { ...row, st: "stored" } else row,
      rec' = rec, store' = store, now' = now, env' = env, left' = left, truth' = truth, agent' = agent, keepBackups,
    }
  }

  action drop = all {
    flight != Set(),
    nondet p = flight.oneOf()
    flight' = flight.exclude(Set(p)),
    row' = row, keepEnvoy, now' = now, env' = env, left' = left, truth' = truth, agent' = agent, keepBackups,
  }

  /// A relay hands a copy over: it claims the record, shows the copy, and records the
  /// acknowledgement. A crash can stop it after each step, and it may hand the same copy over again.
  action offer = all {
    env.nats, env.up, env.relay == "new", rec.offer != "taken", whole(rec, store), live(copies, now) != Set(),
    nondet c = live(copies, now).oneOf()
    nondet reached = Set("offered", "shown", "taken").oneOf()
    all {
      c.try < 0 or (RULES.tryNamed implies c.try == rec.try),
      reached == "taken" or has("answerLost"),
      rec' = if (reached == "taken") { ...rec, offer: "taken" } else if (RULES.claim) { ...rec, offer: "offered" } else rec,
      agent' = if (reached == "offered") agent else agent.union(Set(c.try)),
      left' = if (reached == "taken") left else spend(left, "answerLost"),
    },
    row' = row, store' = store, copies' = copies, now' = now, flight' = flight, env' = env, truth' = truth, keepBackups,
  }

  /// An older listener hands over what it sees, and records nothing.
  action oldRelayOffers = all {
    not(RULES.oldRelayBlind), env.nats, env.up, env.relay == "old", live(copies, now) != Set(),
    nondet c = live(copies, now).oneOf()
    agent' = agent.union(Set(c.try)),
    row' = row, keepEnvoy, now' = now, flight' = flight, env' = env, left' = left, truth' = truth, keepBackups,
  }

  /// Dispatch has Envoy retire the try: its copy expired unread, the session left, or the day ended.
  action retire = all {
    runs, mayReplace, rec.try != 0, RULES.incarnation implies not(env.dbRestored),
    row.st == "stored" or not(env.up) or now >= row.start + DAY,
    rec' = { ...rec, try: 0, offer: "none" },
    row' = row, store' = store, copies' = copies, env' = env, left' = left, keepWorld,
  }

  /// Dispatch reads the record back: a retired send waits again, and a taken one is delivered.
  action learn = all {
    runs,
    any {
      all { whole(rec, store), rec.try == 0, rec.offer == "none", row.on,
        row' = { ...row, on: false, try: 0, st: if (row.st == "stored") "held" else row.st } },
      all { knows == "taken", row.st != "taken", row' = { ...row, on: false, st: "taken" } },
    },
    keepEnvoy, env' = env, left' = left, keepWorld,
  }

  /// The day is over and the record names no try: the send ends as not delivered.
  action stop = all {
    runs, row.st == "open", now >= row.start + DAY, knows == "free", RULES.retire implies (rec.try == 0 and not(row.on)),
    RULES.incarnation implies not(env.dbRestored),
    row' = { ...row, st: "absent" },
    keepEnvoy, env' = env, left' = left, keepWorld,
  }

  /// After its own restore, Dispatch takes the row from the record. Without `incarnation` it cannot
  /// tell when, and compares the two at any time.
  action compareRow = all {
    runs, RULES.compare, RULES.incarnation implies env.dbRestored, whole(rec, store),
    row' = {
      ...row, try: rec.try, on: rec.try != 0 and rec.offer != "taken",
      st: if (rec.offer == "taken") "taken" else if (rec.try == 0) (if (row.st == "stored") "held" else row.st)
        else (if (row.st == "absent") "held" else row.st),
    },
    env' = { ...env, dbRestored: false },
    truth' = { ...truth, lost: truth.lost.exclude(Set("db")) },
    keepEnvoy, left' = left, now' = now, flight' = flight, agent' = agent, keepBackups,
  }

  /// After a restore of the record store, Dispatch writes the record of each send that has no try out.
  action checkRecord = all {
    runs, not(whole(rec, store)), knows == "unchecked" or knows == "taken",
    rec' = { try: 0, offer: if (knows == "taken" or row.st == "taken") "taken" else "none", store: store },
    row' = row, store' = store, copies' = copies, env' = env, left' = left, keepWorld,
  }

  /// A person retries a send that ended as not delivered.
  action retry = all {
    env.disp, env.nats, has("retry"), row.st == "absent",
    if (env.build == "new") all {
      knows == "free",
      row' = { ...row, st: if (env.up) "open" else "held", start: now },
      flight' = flight, truth' = truth,
    } else all {
      not(RULES.oldRefused),
      row' = { ...row, st: "open", start: now },
      flight' = flight.union(Set(-1 - truth.tries)), truth' = { ...truth, tries: truth.tries + 1 },
    },
    left' = spend(left, "retry"),
    keepEnvoy, now' = now, env' = env, agent' = agent, keepBackups,
  }

  /// An older Dispatch knows none of the rules.
  action oldBuildPublishes = all {
    not(RULES.oldRefused), env.disp, env.nats, env.build == "old", waiting, now < row.start + DAY, has("publish"),
    flight' = flight.union(Set(-1 - truth.tries)),
    truth' = { ...truth, tries: truth.tries + 1 },
    left' = spend(left, "publish"),
    row' = row, keepEnvoy, now' = now, env' = env, agent' = agent, keepBackups,
  }

  action buildChanges = all {
    has("old"),
    any {
      all { env.disp, env' = { ...env, build: if (env.build == "new") "old" else "new" } },
      env' = { ...env, relay: if (env.relay == "new") "old" else "new" },
    },
    left' = spend(left, "old"),
    row' = row, keepEnvoy, keepWorld,
  }

  action sessionChanges = all {
    has("session"),
    env' = { ...env, up: not(env.up) },
    left' = spend(left, "session"),
    row' = row, keepEnvoy, keepWorld,
  }

  action outage = all {
    any {
      all { has("dispatchDown") or not(env.disp), env' = { ...env, disp: not(env.disp) },
        left' = if (env.disp) spend(left, "dispatchDown") else left },
      all { has("natsDown") or not(env.nats), env' = { ...env, nats: not(env.nats) },
        left' = if (env.nats) spend(left, "natsDown") else left },
    },
    row' = row, keepEnvoy, keepWorld,
  }

  /// Each store is backed up at a moment of its own.
  action backUp = all {
    any {
      all { dbCopy == [], has("dbRestore"), dbCopy' = [row], recCopy' = recCopy, streamCopy' = streamCopy },
      all { recCopy == [], has("recRestore"), env.nats, recCopy' = [rec], dbCopy' = dbCopy, streamCopy' = streamCopy },
      all { streamCopy == [], has("streamRestore"), env.nats, streamCopy' = [copies], dbCopy' = dbCopy, recCopy' = recCopy },
    },
    row' = row, keepEnvoy, env' = env, left' = left, now' = now, flight' = flight, truth' = truth, agent' = agent,
  }

  action restoreDb = all {
    dbCopy != [], has("dbRestore"),
    row' = dbCopy[0],
    env' = { ...env, dbRestored: true },
    left' = spend(left, "dbRestore"),
    truth' = { ...truth, lost: truth.lost.union(Set("db")) },
    keepEnvoy, now' = now, flight' = flight, agent' = agent, keepBackups,
  }

  /// The record store goes back, under a new identity.
  action restoreRecord = all {
    recCopy != [], has("recRestore"),
    rec' = recCopy[0],
    store' = store + 1,
    left' = spend(left, "recRestore"),
    truth' = { ...truth, lost: truth.lost.union(Set("rec")).union(if (row.on) Set("recWhileOut") else Set()) },
    row' = row, copies' = copies, env' = env, now' = now, flight' = flight, agent' = agent, keepBackups,
  }

  /// The stream goes back, and old copies return.
  action restoreStream = all {
    streamCopy != [], has("streamRestore"),
    copies' = streamCopy[0],
    left' = spend(left, "streamRestore"),
    row' = row, rec' = rec, store' = store, env' = env, now' = now, flight' = flight, truth' = truth, agent' = agent, keepBackups,
  }

  /// A day passes, whatever is down.
  action tick = all {
    now < LAST,
    now' = now + 1,
    copies' = live(copies, now + 1),
    row' = row, rec' = rec, store' = store, env' = env, left' = left, flight' = flight, truth' = truth, agent' = agent, keepBackups,
  }

  action done = all { row' = row, keepEnvoy, env' = env, left' = left, keepWorld }

  action step = any {
    release, hold, publish, commit, drop, offer, oldRelayOffers, retire, learn, stop, compareRow, checkRecord, retry,
    oldBuildPublishes, buildChanges, sessionChanges, outage, backUp, restoreDb, restoreRecord, restoreStream, tick, done,
  }

  /// What Dispatch shows. A row counts only beside the record.
  val shows: str =
    if (env.build == "old") "old build"
    else if (knows == "taken") "delivered"
    else if (knows == "unknown") "unknown"
    else if (row.st == "absent" and knows == "free" and (RULES.retire implies rec.try == 0)) "not delivered"
    else "waiting"

  /// The agent is never shown the message twice.
  val shownOnce = agent.size() <= 1
  val honestDelivered = shows == "delivered" implies agent != Set()
  /// "Not delivered" is true, and stays true: no copy can be handed over.
  val honestNotDelivered = shows == "not delivered" implies (agent == Set() and not(live(copies, now).exists(c => c.try < 0 or (RULES.tryNamed implies c.try == rec.try))))
  /// "Free" is true: Dispatch sends again only where nobody was shown the message.
  val freeMeansUnseen = (env.build == "new" and knows == "free") implies agent == Set()
  /// An agent that was shown the message is never shown to Dispatch as still waiting, but for a claim.
  val nothingHidden = (shows == "waiting" and agent != Set()) implies (knows == "offered" or knows == "unchecked")
  /// "Unknown" follows only a lost acknowledgement or a restore of the record store.
  val unknownOnlyFromNamed = shows == "unknown" implies
    (rec.offer == "offered" or truth.lost.contains("recWhileOut") or (truth.lost.contains("db") and truth.lost.contains("rec")))

  val safe = shownOnce and honestDelivered and honestNotDelivered and freeMeansUnseen and nothingHidden and unknownOnlyFromNamed

  /// Behaviours the model must reach, or the properties say little.
  val lateCopyIsDead = live(copies, now).exists(c => c.try != rec.try) and agent == Set(rec.try) and agent != Set(0)
  val shownAfterExpiry = agent.exists(n => n > 1) and row.st == "taken" and now >= WINDOW
  val shownAfterRecordRestore = store > 1 and rec.store == store and rec.offer == "taken" and agent.exists(n => n == rec.try)
  val retriedAndShown = agent != Set() and left.get("retry") < BUDGET.get("retry")
  val saidNotDelivered = shows == "not delivered" and truth.tries > 0
  val unknownReached = shows == "unknown"
}
