// -*- mode: Bluespec; -*-
/// The rules by which Envoy's role service gives a role one holder, keeps its messages until the
/// holder confirms them, and tells the sender of each message that ends unread. One role, two
/// sessions, two replicas, two messages and one destination. README.md says what stands for what.
module role_service {

  /// The messages that can be sent in one behaviour, and the most sends, new holders and lost stores
  /// in it. Each behaviour has one of the BUDGETS.
  type Budget = { messages: Set[str], sends: int, holders: int, losses: int }
  const BUDGETS: Set[Budget]

  /// The two sessions are alike, so "a" is the name of the one that holds the role first.
  pure val SESSIONS = Set("a", "b")
  pure val NOBODY = "nobody"
  /// The send of a daemon is refused where no live session holds the role.
  pure val DAEMONS = "from a daemon"
  pure val MESSAGES = Set("from a session", DAEMONS)
  pure val STORES = Set("leases", "outcomes", "mailbox")

  /// kind is "none", "gap" (it only notes that a message expired), "released" or "held".
  type Lease = { kind: str, holder: str, epoch: int, handedBack: bool }
  /// copy says whether the mailbox holds the message. stored counts its copies, and so numbers the
  /// newest one. fate is what became of that one: "unsent", "waits", "received", "told" or "lost".
  type Message = { copy: bool, stored: int, outcome: str, fate: str }
  /// An act that a replica has under way: the session or message that it is for, its new epoch or the
  /// number of the copy that it read, and its writes that are still to come. late says that a former
  /// holder asked for it.
  type Act = { of: str, number: int, todo: List[str], late: bool }

  /// epochs lists the epoch of every holder so far, in the order in which they got the role. owner
  /// is who holds the role by the answers given so far, or NOBODY. formerActed says that a former
  /// holder got a page or changed something.
  type World = {
    budget: Budget, lease: Lease, mail: str -> Message,
    epochs: List[int], owner: str, formerActed: bool,
    sends: int, losses: int,
  }

  var now: World
  /// The acts under way, at most one for each replica.
  var acts: Set[Act]
  /// The answer or the write of the last step. No rule and no property reads it.
  var said: str
  val view = (now, acts)

  pure val NO_LEASE: Lease = { kind: "none", holder: NOBODY, epoch: 0, handedBack: false }

  pure val LEASE = "write the lease"
  pure val COPY = "store the copy"
  pure val STORED = "record the outcome stored"
  pure val CONFIRM = "delete the confirmed copy"
  pure val NOTICE = "tell the sender"
  pure val ENDED = "record the outcome ended"
  pure val GAP = "note the gap in the lease"
  pure val DELETE = "delete the ended copy"

  /// The order in which each act does its writes.
  pure val SEND_WRITES = [COPY, STORED]
  pure val REFUSAL_WRITES = [NOTICE, ENDED, DELETE]
  pure val EXPIRY_WRITES = [NOTICE, ENDED, GAP, DELETE]


  /// Without an epoch a lease only notes a gap, and counts as none.
  pure def counts(l: Lease): bool = l.kind != "none" and l.kind != "gap"

  def newest: int = if (now.epochs.length() == 0) 0 else now.epochs[now.epochs.length() - 1]
  /// The clock is above every epoch given so far, since each of them started at an earlier reading.
  def clock: int = newest + 1
  def nextEpoch: int = if (now.lease.epoch + 1 > clock) now.lease.epoch + 1 else clock

  /// A choice about the time is free only where a decision reads it.
  def silences: Set[bool] = if (now.lease.kind == "held") Set(false, true) else Set(false)
  def windows: Set[bool] = if (now.lease.handedBack) Set(false, true) else Set(false)

  /// Who holds the role. silent says that the holder has shown no presence for a live window, and over
  /// that one has passed since the hand-back.
  def holding(silent: bool, over: bool): { who: str, how: str } =
    if (now.lease.kind != "held" or (now.lease.handedBack and over)) { who: NOBODY, how: "free" }
    else { who: now.lease.holder, how: if (silent) "silent" else "live" }

  /// The answer to a claim of session s: "granted" is a new epoch, and "held" the present one again.
  def claimAnswer(s: str, hard: bool, silent: bool, over: bool): str =
    val h = holding(silent, over)
    if (h.who == s and not(now.lease.handedBack)) "held"
    else if (Set(s, NOBODY).contains(h.who) or hard or h.how == "silent") "granted"
    else "held_by_other"

  /// Whether session s may read, confirm, refuse or release under an epoch.
  def mayAct(s: str, epoch: int): str =
    if (not(counts(now.lease))) "claim_again"
    else if (now.lease.kind == "held" and now.lease.holder == s and now.lease.epoch == epoch) "yes"
    else "superseded"

  def sendAnswer(m: str, silent: bool, over: bool): str =
    if (holding(silent, over).how == "live") "delivered"
    else if (m != DAEMONS or now.mail.get(m).copy) "stored"
    else "refused"

  /// Whether the destination takes an effect once it has seen an epoch.
  pure def takes(seen: int, epoch: int): bool = epoch >= seen

  /// The world after one write of an act. The write of a claim gives its answer.
  pure def after(w: World, write: str, a: Act): World =
    if (write == LEASE) {
      ...w, lease: { kind: "held", holder: a.of, epoch: a.number, handedBack: false },
      epochs: w.epochs.append(a.number), owner: a.of,
    }
    else if (write == GAP) { ...w, lease: if (w.lease.kind == "none") { ...NO_LEASE, kind: "gap" } else w.lease }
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
        formerActed: w.formerActed or (a.late and Set(CONFIRM, NOTICE).contains(write)),
      }
    }

  /// The acts that go on after another one's write. A lease is written only over the record that the
  /// act read, so a claim that still had to write it ends here.
  pure def goOn(others: Set[Act], write: str): Set[Act] =
    if (Set(LEASE, GAP).contains(write)) others.filter(a => a.todo != [LEASE]) else others


  /// A step that no act has to go on with.
  action settle(w: World, what: str): bool = all { now' = w, acts' = acts, said' = what }

  action start(a: Act, what: str): bool = all { acts.size() < 2, now' = now, acts' = acts.union(Set(a)), said' = what }

  /// Does the first write of an act and leaves the others to come.
  action write(w: World, a: Act, others: Set[Act], what: str): bool = all {
    others.size() < 2,
    now' = after(w, a.todo[0], a),
    acts' = goOn(others, a.todo[0]).union(if (a.todo.length() > 1) Set({ ...a, todo: a.todo.tail() }) else Set()),
    said' = what,
  }

  action startFrom(w: World): bool = all { now' = w, acts' = Set(), said' = "nothing" }

  action begin(budget: Budget): bool = startFrom({
    budget: budget, lease: NO_LEASE,
    mail: MESSAGES.mapBy(_ => { copy: false, stored: 0, outcome: "none", fate: "unsent" }),
    epochs: [], owner: NOBODY, formerActed: false,
    sends: 0, losses: 0,
  })

  action init = { nondet budget = BUDGETS.oneOf() begin(budget) }

  action nextWrite(a: Act): bool = all {
    a.todo[0] == LEASE implies (now.epochs.length() < now.budget.holders and (now.epochs == [] implies a.of == "a")),
    write(now, a, acts.exclude(Set(a)), a.todo[0]),
  }

  action crash(a: Act): bool = all { now' = now, acts' = acts.exclude(Set(a)), said' = "crash" }

  action claim(s: str, hard: bool, silent: bool, over: bool): bool =
    val says = claimAnswer(s, hard, silent, over)
    if (says != "granted") settle(now, says)
    else all {
      now.epochs.length() < now.budget.holders,
      start({ of: s, number: nextEpoch, todo: [LEASE], late: false }, says),
    }

  /// A hand-back and a release write the lease over the record that they read, so each is one step.
  action handBack: bool = all {
    now' = { ...now, lease: { ...now.lease, handedBack: true } },
    acts' = goOn(acts, LEASE),
    said' = "handed back",
  }

  action release: bool = all {
    now' = { ...now, lease: { ...NO_LEASE, kind: "released", epoch: now.lease.epoch }, owner: NOBODY },
    acts' = goOn(acts, LEASE),
    said' = "released",
  }

  action receipt(m: str, isLate: bool): bool =
    if (not(now.mail.get(m).copy)) settle(now, "done")
    else start({ of: m, number: now.mail.get(m).stored, todo: [CONFIRM], late: isLate }, "may confirm")

  action refusal(m: str, isLate: bool): bool =
    if (not(now.mail.get(m).copy)) settle(now, "done")
    else write(now, { of: m, number: now.mail.get(m).stored, todo: REFUSAL_WRITES, late: isLate }, acts, "may refuse")

  /// A session names an epoch given so far, and hands the role back or releases it, reads the
  /// mailbox, or confirms or refuses a message.
  action holderCall(s: str, holder: int): bool =
    val says = mayAct(s, now.epochs[holder - 1])
    val isFormer = holder < now.epochs.length()
    if (says != "yes") settle(now, says)
    else any {
      handBack,
      release,
      settle({ ...now, formerActed: now.formerActed or isFormer }, "page"),
      { nondet m = now.budget.messages.oneOf() any { receipt(m, isFormer), refusal(m, isFormer) } },
    }

  action send(m: str, silent: bool, over: bool): bool =
    val x = now.mail.get(m)
    val says = sendAnswer(m, silent, over)
    val asked = { ...now, sends: now.sends + 1 }
    val act = { of: m, number: x.stored + 1, todo: SEND_WRITES, late: false }
    if (x.outcome != "none") settle(now, x.outcome)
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
    write(now, { of: m, number: now.mail.get(m).stored, todo: EXPIRY_WRITES, late: false }, acts, "expired"),
  }

  /// A store is made again, empty. No act goes on after that, since a write goes out only on the
  /// connection that made its read. An outcome names its mailbox, so it ends with it.
  action lose(store: str): bool = all {
    now.losses < now.budget.losses,
    val left =
      if (store == "leases") { ...now, lease: NO_LEASE }
      else if (store == "outcomes") { ...now, mail: MESSAGES.mapBy(m => { ...now.mail.get(m), outcome: "none" }) }
      else {
        ...now, mail: MESSAGES.mapBy(m =>
          val x = now.mail.get(m)
          { ...x, copy: false, fate: if (x.copy) "lost" else x.fate, outcome: "none" }),
      }
    now' = { ...left, losses: now.losses + 1 },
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
    any { { nondet a = acts.oneOf() crash(a) }, { nondet store = STORES.oneOf() lose(store) } },
  }


  val noMessageEndsUntold = MESSAGES.forall(m =>
    val x = now.mail.get(m)
    (x.fate == "waits" implies x.copy) and (x.outcome == "stored" implies x.fate != "unsent"))

  /// Nothing else reads what the destination has seen. So each state tries each pair of holders: an
  /// effect of the later one arrives, and then one of the former.
  val noEffectOfAFormerHolder = now.epochs.indices().forall(later => now.epochs.indices().forall(former =>
    former < later implies not(takes(now.epochs[later], now.epochs[former]))))
  val noActOfAFormerHolder = not(now.formerActed)

  /// A session that holds the role by its last answer may act, or hears "claim again" and wins its soft
  /// claim. While nobody holds the role by the answers, each soft claim wins.
  val noAgentShutOut = SESSIONS.forall(s => Set(s, NOBODY).contains(now.owner) implies
    val says = mayAct(s, newest)
    or {
      now.owner == s and says == "yes",
      (now.owner == NOBODY or says == "claim_again") and claimAnswer(s, false, false, false) == "granted",
    })


  val delivered = MESSAGES.exists(m => now.mail.get(m).fate == "received")
  /// Only the end of an old message makes a lease that notes a gap.
  val endedByAge = now.lease.kind == "gap" and now.sends == 1 and
    MESSAGES.exists(m => now.mail.get(m).fate == "told" and not(now.mail.get(m).copy))
  val changedHands = now.lease.holder == "b"
}
