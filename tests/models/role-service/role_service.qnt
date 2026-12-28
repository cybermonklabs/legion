// -*- mode: Bluespec; -*-
/// The rules by which Envoy's role service gives a role one holder, keeps its messages until the
/// holder confirms them, and tells the sender of each message that ends unread. One role, two
/// sessions, two replicas, two messages and one destination. README.md says what stands for what.
module role_service {

  /// The messages that can be sent in one behaviour, and the most sends, new holders, suspensions and
  /// lost stores in it. Each behaviour has one of the BUDGETS.
  type Budget = { messages: Set[str], sends: int, holders: int, suspends: int, losses: int }
  const BUDGETS: Set[Budget]

  /// The two sessions are alike, so "a" is the name of the one that holds the role first.
  pure val SESSIONS = Set("a", "b")
  pure def other(s: str): str = if (s == "a") "b" else "a"
  pure val NOBODY = "nobody"
  /// The send of a daemon is refused where no live or suspended session holds the role.
  pure val DAEMONS = "from a daemon"
  pure val MESSAGES = Set("from a session", DAEMONS)
  pure val STORES = Set("leases", "keys", "outcomes", "mailbox")

  /// kind is "none", "gap" (it only notes that a message expired), "released" or "held".
  type Lease = { kind: str, holder: str, epoch: int, handedBack: bool }
  /// The key of a suspended session's role, with the number of the mark that it was written for.
  /// crossed says that the key and the lease were written by two acts that did not see each other.
  type Key = { session: str, epoch: int, mark: int, crossed: bool }
  /// copy says whether the mailbox holds the message. stored counts its copies, and so numbers the
  /// newest one. fate is what became of that one: "unsent", "waits", "received", "told" or "lost".
  type Message = { copy: bool, stored: int, outcome: str, fate: str }
  /// The number of the standing mark or 0, whether the session runs, and kept: its owner heard that
  /// none waits, and a lease or a key gave the role to the session as the engine had read it. ended
  /// says that its mark ended less than one live window ago.
  type Suspension = { mark: int, runs: bool, kept: bool, ended: bool }
  /// An act that a replica has under way: the session or message that it is for, the epoch or the
  /// number of the copy that it read, the mark of the session or the key that it read, and its writes
  /// that are still to come. late says that a property forbids this act to change anything.
  type Act = { of: str, number: int, mark: int, todo: List[str], late: bool }

  /// epochs lists the epoch of every holder so far, in the order in which they got the role. owner
  /// is who holds the role by the answers given so far: a session, NOBODY, UNTOLD or LEAVING. harm
  /// names what a step did that a property forbids.
  type World = {
    budget: Budget, lease: Lease, key: Key, mail: str -> Message, suspended: str -> Suspension,
    epochs: List[int], owner: str, harm: Set[str],
    sends: int, suspends: int, losses: int,
  }

  var now: World
  /// The acts under way, at most one for each replica.
  var acts: Set[Act]
  /// The answer or the write of the last step. No rule and no property reads it.
  var said: str
  val view = (now, acts)

  pure val NO_LEASE: Lease = { kind: "none", holder: NOBODY, epoch: 0, handedBack: false }
  pure val NO_KEY: Key = { session: NOBODY, epoch: 0, mark: 0, crossed: false }
  pure val AWAKE: Suspension = { mark: 0, runs: true, kept: false, ended: false }
  /// The claim that wrote the lease has no answer yet.
  pure val UNTOLD = "untold"
  /// The holder has asked for its release and has no answer yet.
  pure val LEAVING = "leaving"

  pure val LEASE = "write the lease"
  pure val DROP_KEY = "delete the key"
  pure val KEY = "write the key"
  pure val RELEASE = "release the lease"
  pure val COPY = "store the copy"
  pure val STORED = "record the outcome stored"
  pure val CONFIRM = "delete the confirmed copy"
  pure val NOTICE = "tell the sender"
  pure val ENDED = "record the outcome ended"
  pure val GAP = "note the gap in the lease"
  pure val DELETE = "delete the ended copy"
  pure val ANSWER = "look into the mailbox and answer the owner"

  /// The order in which each act does its writes.
  pure val CLAIM_WRITES = [LEASE, DROP_KEY]
  pure val RELEASE_WRITES = [DROP_KEY, RELEASE]
  pure val SUSPEND_WRITES = [KEY, ANSWER]
  pure val SEND_WRITES = [COPY, STORED]
  pure val REFUSAL_WRITES = [NOTICE, ENDED, DELETE]
  pure val EXPIRY_WRITES = [NOTICE, ENDED, GAP, DELETE]


  /// Without an epoch a lease only notes a gap, and counts as none.
  pure def counts(l: Lease): bool = l.kind != "none" and l.kind != "gap"
  /// Any standing mark of the key's session keeps the role, also a later one than the key names.
  pure def markStands(w: World): bool = w.key.mark != 0 and w.suspended.get(w.key.session).mark != 0
  /// The epoch under which a lease or a key gives the role to session s, or 0.
  pure def givenEpoch(w: World, s: str): int =
    if (counts(w.lease)) { if (w.lease.holder == s) w.lease.epoch else 0 }
    else if (w.key.session == s and markStands(w)) w.key.epoch
    else 0

  def newest: int = if (now.epochs.length() == 0) 0 else now.epochs[now.epochs.length() - 1]
  /// The clock is above every epoch given so far, since each of them started at an earlier reading.
  def clock: int = newest + 1
  def nextEpoch: int =
    val last = if (now.lease.epoch > now.key.epoch) now.lease.epoch else now.key.epoch
    if (last + 1 > clock) last + 1 else clock

  def isSuspended(s: str): bool = now.suspended.get(s).mark != 0
  def runs(s: str): bool = now.suspended.get(s).runs
  def isReturning(s: str): bool = now.suspended.get(s).ended
  /// A key stands for a lost lease while its mark stands, and for one live window after that.
  def keyStands: bool = now.key != NO_KEY and (markStands(now) or isReturning(now.key.session))
  def keyHolds: bool = not(counts(now.lease)) and keyStands

  /// A choice about the time is free only where a decision reads it: a standing mark comes before both.
  def silences: Set[bool] =
    if (if (keyHolds) isReturning(now.key.session) else now.lease.kind == "held" and not(isSuspended(now.lease.holder)))
      Set(false, true)
    else Set(false)
  def windows: Set[bool] =
    if (now.lease.handedBack and not(isSuspended(now.lease.holder))) Set(false, true) else Set(false)

  /// How a session that is said to hold the role counts. After its mark has ended nobody knows for one
  /// live window whether a silent session comes back.
  def stateOf(s: str, silent: bool): str =
    if (isSuspended(s)) "suspended"
    else if (not(silent)) "live"
    else if (isReturning(s)) "unknown"
    else "silent"

  /// Who holds the role, for everybody but the session of a key. silent says that the holder has shown
  /// no presence for a live window, and over that one has passed since the hand-back.
  def holding(silent: bool, over: bool): { who: str, how: str, byKey: bool } =
    if (keyHolds) { who: now.key.session, how: stateOf(now.key.session, silent), byKey: true }
    else if (now.lease.kind != "held" or (now.lease.handedBack and over and not(isSuspended(now.lease.holder))))
      { who: NOBODY, how: "free", byKey: false }
    else { who: now.lease.holder, how: stateOf(now.lease.holder, silent), byKey: false }

  /// The answer to a claim of session s: "granted" is a new epoch, and "held" the present one again.
  def claimAnswer(s: str, hard: bool, silent: bool, over: bool): str =
    val h = holding(silent, over)
    if (h.who == s and not(h.byKey) and not(now.lease.handedBack)) "held"
    else if (Set(s, NOBODY).contains(h.who) or hard or (h.how == "silent" and not(h.byKey))) "granted"
    else if (h.how == "unknown" and not(h.byKey)) "unavailable"
    else "held_by_other"

  /// Whether session s may read, confirm, refuse or release under an epoch.
  def mayAct(s: str, epoch: int): str =
    if (counts(now.lease)) {
      if (now.lease.kind == "held" and now.lease.holder == s and now.lease.epoch == epoch) "yes" else "superseded"
    } else if (keyHolds and now.key.session != s) "superseded"
    else "claim_again"

  /// Nothing is delivered to a session that only a key names: it has to claim the role again first.
  def sendAnswer(m: str, silent: bool, over: bool): str =
    val h = holding(silent, over)
    if (h.how == "live" and not(h.byKey)) "delivered"
    else if (m != DAEMONS or h.how == "suspended") "stored"
    else if (h.how == "unknown") "unavailable"
    else if (now.mail.get(m).copy) "stored"
    else "refused"

  /// Whether the destination takes an effect once it has seen an epoch.
  pure def takes(seen: int, epoch: int): bool = epoch >= seen

  /// Whether a role of a suspended session still needs its key, or without a lease one for the present mark.
  def keyIsMissing(s: str): bool = if (counts(now.lease)) now.lease.holder == s and
      (now.key.session, now.key.epoch, now.key.mark) != (s, now.lease.epoch, now.suspended.get(s).mark)
    else now.key.session == s and now.key.mark != now.suspended.get(s).mark


  pure def harmIf(w: World, isHarm: bool, what: str): Set[str] = if (isHarm) w.harm.union(Set(what)) else w.harm

  /// The world after one write of an act. The last write of a claim gives its answer.
  pure def after(w: World, write: str, a: Act): World =
    if (write == LEASE) {
      ...w, lease: { kind: "held", holder: a.of, epoch: a.number, handedBack: false },
      key: { ...w.key, crossed: w.key.session == other(a.of) and w.key.mark != a.mark },
      epochs: w.epochs.append(a.number), owner: if (a.todo == [LEASE]) a.of else UNTOLD,
      suspended: w.suspended.set(other(a.of), { ...w.suspended.get(other(a.of)), kept: false }),
      harm: harmIf(w, a.late and w.owner == other(a.of) and w.suspended.get(other(a.of)).kept, "suspended role lost"),
    } else if (write == RELEASE) {
      ...w, lease: { ...NO_LEASE, kind: "released", epoch: a.number }, key: { ...w.key, crossed: w.key.mark != a.mark }, owner: NOBODY,
    } else if (write == KEY) {
      ...w, key: { session: a.of, epoch: a.number, mark: a.mark, crossed: givenEpoch(w, a.of) != a.number }
    } else if (write == DROP_KEY) {
      val isAnswer = a.todo == [DROP_KEY] and a.number != 0 and givenEpoch({ ...w, key: NO_KEY }, a.of) == a.number
      { ...w, key: NO_KEY, owner: if (isAnswer) a.of else w.owner }
    }
    else if (write == GAP) { ...w, lease: if (w.lease.kind == "none") { ...NO_LEASE, kind: "gap" } else w.lease }
    else if (write == ANSWER) {
      val was = w.suspended.get(a.of)
      val kept = w.owner == a.of and a.number != 0 and givenEpoch(w, a.of) == a.number
      if (was != { ...AWAKE, mark: a.mark } or MESSAGES.exists(m => w.mail.get(m).copy)) w
      else { ...w, suspended: w.suspended.set(a.of, { ...was, runs: false, kept: kept }) }
    }
    else {
      val m = w.mail.get(a.of)
      val present = m.copy and m.stored == a.number
      val written =
        if (write == COPY) { ...m, copy: true, stored: a.number, fate: "waits" }
        else if (write == STORED) { ...m, outcome: if (m.outcome == "none") "stored" else m.outcome }
        else if (write == NOTICE) { ...m, fate: if (m.stored == a.number) "told" else m.fate }
        else if (write == ENDED) { ...m, outcome: "ended" }
        else if (not(present)) m
        else { ...m, copy: false, fate: if (write == CONFIRM) "received" else m.fate }
      {
        ...w, mail: w.mail.set(a.of, written),
        harm: harmIf(w, a.late and Set(CONFIRM, NOTICE).contains(write), "former holder acted"),
      }
    }

  pure def has(a: Act, write: str): bool = a.todo.select(t => t == write) != []

  /// The acts that go on after another one's write. A lease and a key are written only over the
  /// record that the act read, so an act that still had to write that record ends here.
  pure def goOn(others: Set[Act], write: str): Set[Act] =
    if (Set(LEASE, RELEASE, GAP).contains(write)) others.filter(a => not(has(a, LEASE)) and not(has(a, RELEASE)))
    else if (Set(KEY, DROP_KEY).contains(write)) others.filter(a => not(has(a, KEY)) and not(has(a, DROP_KEY)))
    else others


  /// A step that no act has to go on with.
  action settle(w: World, what: str): bool = all { now' = w, acts' = acts, said' = what }

  action start(a: Act, what: str): bool = all { acts.size() < 2, now' = now, acts' = acts.union(Set(a)), said' = what }

  /// Does the first write of an act and leaves the others to come. After it has deleted the key, an
  /// act has read none.
  action write(w: World, a: Act, others: Set[Act], what: str): bool = all {
    others.size() < 2,
    now' = after(w, a.todo[0], a),
    acts' = goOn(others, a.todo[0]).union(
      if (a.todo.length() > 1) Set({ ...a, todo: a.todo.tail(), mark: if (a.todo[0] == DROP_KEY) 0 else a.mark }) else Set()),
    said' = what,
  }

  action startFrom(w: World): bool = all { now' = w, acts' = Set(), said' = "nothing" }

  action begin(budget: Budget): bool = startFrom({
    budget: budget, lease: NO_LEASE, key: NO_KEY,
    mail: MESSAGES.mapBy(_ => { copy: false, stored: 0, outcome: "none", fate: "unsent" }),
    suspended: SESSIONS.mapBy(_ => AWAKE),
    epochs: [], owner: NOBODY, harm: Set(),
    sends: 0, suspends: 0, losses: 0,
  })

  action init = { nondet budget = BUDGETS.oneOf() begin(budget) }

  action nextWrite(a: Act): bool = all {
    a.todo[0] == LEASE implies (now.epochs.length() < now.budget.holders and (now.epochs == [] implies a.of == "a")),
    write(now, a, acts.exclude(Set(a)), a.todo[0]),
  }

  action crash(a: Act): bool = all { now' = now, acts' = acts.exclude(Set(a)), said' = "crash" }

  /// A session has one call for its role under way at a time. After a release without an answer it
  /// repeats the release, and does not claim. A claim deletes a key only if it names another session.
  action claim(s: str, hard: bool, silent: bool, over: bool): bool =
    val says = claimAnswer(s, hard, silent, over)
    val todo = CLAIM_WRITES.select(w => if (w == LEASE) says == "granted" else now.key.session == other(s))
    val act = {
      of: s, number: if (says == "granted") nextEpoch else now.lease.epoch, mark: now.key.mark, todo: todo,
      late: not(hard) and now.owner == other(s) and now.suspended.get(other(s)).kept,
    }
    all {
      runs(s),
      not(now.owner == LEAVING and now.lease.holder == s),
      if (Set("held_by_other", "unavailable").contains(says)) settle(now, says)
      else if (todo == []) settle({ ...now, owner: s }, says)
      else if (says == "held") write(now, act, acts, says)
      else all { now.epochs.length() < now.budget.holders, start(act, says) },
    }

  /// A hand-back reads the lease alone and writes it over the record that it read, so it is one step.
  /// It frees the role once no mark stands, also in the window after the mark.
  action handBack: bool = all {
    now' = {
      val x = now.suspended.get(now.lease.holder)
      {
        ...now, lease: { ...now.lease, handedBack: true },
        suspended: now.suspended.set(now.lease.holder, { ...x, kept: x.kept and isSuspended(now.lease.holder) }),
      }
    },
    acts' = goOn(acts, LEASE),
    said' = "handed back",
  }

  /// The owner's answer covers no role that its session gives up.
  action release(s: str): bool = all {
    Set(s, LEAVING).contains(now.owner),
    acts.forall(a => a.of != s or not(has(a, LEASE))),
    write({ ...now, owner: LEAVING, suspended: now.suspended.set(s, { ...now.suspended.get(s), kept: false }) }, {
      of: s, number: now.lease.epoch, mark: now.key.mark, late: false,
      todo: RELEASE_WRITES.select(w => w == RELEASE or now.key != NO_KEY),
    }, acts, "releases"),
  }

  action receipt(m: str, isLate: bool): bool =
    if (not(now.mail.get(m).copy)) settle(now, "done")
    else start({ of: m, number: now.mail.get(m).stored, mark: 0, todo: [CONFIRM], late: isLate }, "may confirm")

  action refusal(m: str, isLate: bool): bool =
    if (not(now.mail.get(m).copy)) settle(now, "done")
    else write(now, { of: m, number: now.mail.get(m).stored, mark: 0, todo: REFUSAL_WRITES, late: isLate }, acts, "may refuse")

  /// A session names an epoch given so far, and hands the role back or releases it, reads the
  /// mailbox, or confirms or refuses a message.
  action holderCall(s: str, holder: int): bool =
    val says = mayAct(s, now.epochs[holder - 1])
    val isFormer = holder < now.epochs.length()
    all {
      runs(s),
      if (says != "yes") settle(now, says)
      else any {
        handBack,
        release(s),
        settle({ ...now, harm: harmIf(now, isFormer, "former holder acted") }, "page"),
        { nondet m = now.budget.messages.oneOf() any { receipt(m, isFormer), refusal(m, isFormer) } },
      },
    }

  action send(m: str, silent: bool, over: bool): bool =
    val x = now.mail.get(m)
    val says = sendAnswer(m, silent, over)
    val asked = { ...now, sends: now.sends + 1 }
    val act = { of: m, number: x.stored + 1, mark: 0, todo: SEND_WRITES, late: false }
    if (x.outcome != "none") settle(now, x.outcome)
    else if (says == "unavailable") settle(now, says)
    else all {
      now.sends < now.budget.sends,
      if (says == "refused") settle({ ...asked, mail: now.mail.set(m, { ...x, outcome: says }) }, says)
      else if (not(x.copy)) write(asked, act, acts, says)
      else all {
        acts.size() < 2,
        now' = asked,
        acts' = acts.union(Set({ ...act, number: x.stored, todo: [STORED] })),
        said' = says,
      },
    }

  /// The minute pass finds a copy that is 72 hours old. That can be at any time.
  action expire(m: str): bool = all {
    now.mail.get(m).copy,
    write(now, { of: m, number: now.mail.get(m).stored, mark: 0, todo: EXPIRY_WRITES, late: false }, acts, "expired"),
  }

  action suspend(s: str): bool = all {
    not(isSuspended(s)),
    now.suspends < now.budget.suspends,
    settle({
      ...now, suspends: now.suspends + 1, suspended: now.suspended.set(s, { ...AWAKE, mark: now.suspends + 1 }),
    }, "marked"),
  }

  /// The owner starts the session, and ends the mark only once it runs.
  action resume(s: str): bool =
    if (not(runs(s))) settle({ ...now, suspended: now.suspended.set(s, { ...now.suspended.get(s), runs: true }) }, "started")
    else all {
      isSuspended(s),
      val kept = now.suspended.get(s).kept and not(now.lease.handedBack)
      settle({ ...now, suspended: now.suspended.set(s, { ...AWAKE, kept: kept, ended: true }) }, "mark ended"),
    }

  action windowEnds(s: str): bool = all {
    isReturning(s),
    settle({ ...now, suspended: now.suspended.set(s, AWAKE) }, "one live window after the mark"),
  }

  /// The owner's request and the minute pass write a missing key. Then the engine looks into the
  /// mailbox and answers an owner that waits for it.
  action keepKey(s: str): bool =
    val todo = SUSPEND_WRITES.select(w => if (w == KEY) keyIsMissing(s) else runs(s) and not(now.suspended.get(s).kept))
    all {
      isSuspended(s),
      todo != [],
      start({ of: s, number: givenEpoch(now, s), mark: now.suspended.get(s).mark, todo: todo, late: false }, "keeps the key"),
    }

  /// The minute pass deletes a key if its role has another holder or was released, or if its time is
  /// over. Without a lease the key stands for it.
  action dropKey: bool =
    val isOld = (counts(now.lease) and now.lease.holder != now.key.session) or not(keyStands)
    all {
      now.key != NO_KEY,
      if (isOld) write(now, { of: NOBODY, number: 0, mark: 0, todo: [DROP_KEY], late: false }, acts, "key is old")
      else settle(now, "key stays"),
    }

  /// A store is made again, empty. No act goes on after that, since a write goes out only on the
  /// connection that made its read. An outcome names its mailbox, so it ends with it. A role whose
  /// lease and key are both lost is an accepted loss.
  action lose(store: str): bool = all {
    now.losses < now.budget.losses,
    val left =
      if (store == "leases") { ...now, lease: NO_LEASE }
      else if (store == "keys") { ...now, key: NO_KEY }
      else if (store == "outcomes") { ...now, mail: MESSAGES.mapBy(m => { ...now.mail.get(m), outcome: "none" }) }
      else {
        ...now, mail: MESSAGES.mapBy(m =>
          val x = now.mail.get(m)
          { ...x, copy: false, fate: if (x.copy) "lost" else x.fate, outcome: "none" }),
      }
    now' = {
      ...left, losses: now.losses + 1, suspended: SESSIONS.mapBy(s =>
        val x = now.suspended.get(s)
        { ...x, kept: x.kept and (now.losses == 0 or givenEpoch(left, s) != 0) }),
    },
    acts' = Set(),
    said' = "lost",
  }

  action step = any {
    { nondet a = acts.oneOf() nextWrite(a) },
    {
      nondet s = SESSIONS.oneOf()
      nondet hard = Set(false, true).oneOf()
      nondet silent = silences.oneOf()
      nondet over = windows.oneOf()
      claim(s, hard, silent, over)
    },
    {
      nondet s = SESSIONS.oneOf()
      nondet holder = 1.to(now.epochs.length()).oneOf()
      holderCall(s, holder)
    },
    {
      nondet m = now.budget.messages.oneOf()
      any { { nondet silent = silences.oneOf() nondet over = windows.oneOf() send(m, silent, over) }, expire(m) }
    },
    { nondet s = SESSIONS.oneOf() any { suspend(s), keepKey(s), resume(s), windowEnds(s) } },
    dropKey,
    any { { nondet a = acts.oneOf() crash(a) }, { nondet store = STORES.oneOf() lose(store) } },
  }


  val noMessageEndsUntold = MESSAGES.forall(m =>
    val x = now.mail.get(m)
    (x.fate == "waits" implies x.copy) and (x.outcome == "stored" implies x.fate != "unsent"))

  /// Nothing else reads what the destination has seen. So each state tries each pair of holders: an
  /// effect of the later one arrives, and then one of the former.
  val noEffectOfAFormerHolder = now.epochs.indices().forall(later => now.epochs.indices().forall(former =>
    former < later implies not(takes(now.epochs[later], now.epochs[former]))))
  val noActOfAFormerHolder = not(now.harm.contains("former holder acted"))
  val noSuspendedRoleLost = not(now.harm.contains("suspended role lost"))

  /// A running session that holds the role by its last answer may act, or hears "claim again" and wins
  /// its soft claim. While nobody holds the role by the answers, each soft claim wins. A crossed key
  /// that stands for a lost lease is the one accepted case.
  val noAgentShutOut = SESSIONS.forall(s => (runs(s) and Set(s, NOBODY).contains(now.owner)) implies
    val says = mayAct(s, newest)
    or {
      now.owner == s and says == "yes",
      (now.owner == NOBODY or says == "claim_again") and claimAnswer(s, false, true, true) == "granted",
      keyHolds and now.key.crossed,
    })


  val delivered = MESSAGES.exists(m => now.mail.get(m).fate == "received")
  /// Only the end of an old message makes a lease that notes a gap.
  val endedByAge = now.lease.kind == "gap" and now.sends == 1 and
    MESSAGES.exists(m => now.mail.get(m).fate == "told" and not(now.mail.get(m).copy))
  /// The leases are lost, and the key of a marked session keeps its role.
  val keptThroughALoss = SESSIONS.exists(s => now.lease.kind == "none" and givenEpoch(now, s) != 0)
  val changedHands = now.lease.holder == "b"
}
