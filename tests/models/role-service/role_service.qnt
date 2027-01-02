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
  /// copy says whether the mailbox holds a copy of the message. stored counts its copies, and so numbers
  /// the newest one. outcome is the answer that the send recorded: "none", "stored" or "refused". end
  /// is the end that stands beside it, NO_END, "confirmed", "expired" or "recipient_refused", and endOf
  /// the number of the copy that it was decided for. A copy that is stored where no end stands starts a
  /// generation of the message. fate is "unsent" before the first one, "waits" after it, and "lost" once
  /// the mailbox was lost with a copy in it. received is the number of the copy of this generation whose
  /// end "confirmed" was finished, or 0, and told is the end that its sender heard, or NO_END.
  /// readBy is the session whose receipt decided the end "confirmed" of the newest copy, or NOBODY, and
  /// readAt the epoch under which it read. readers are the sessions whose receipts confirmed the copies
  /// that a repeat replaced by a new copy, and anewFor is the session that held the role when the newest of
  /// those new copies was decided, or NOBODY.
  type Message = {
    copy: bool, stored: int, outcome: str, end: str, endOf: int, fate: str, received: int, told: str,
    readBy: str, readAt: int, readers: Set[str], anewFor: str,
  }
  /// An act that a replica has under way: the session or message that it is for, its new epoch or the
  /// number of the copy that it read, and its writes that are still to come. late says that a former
  /// holder asked for it. end is the end that an act for a message decides, or NO_END for one that only
  /// finishes an end. After DECIDE it is the end that the act finishes, or NO_END where it only deletes
  /// the copy, whoever decided that end. twin says that the other replica has the same act under way, so
  /// that a set can hold both. by is the session of a receipt and at the epoch under which it reads, until
  /// DECIDE, or NOBODY and 0.
  type Act = { of: str, number: int, todo: List[str], late: bool, end: str, twin: bool, by: str, at: int }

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
  pure val RENEW = "name a new copy in place of the confirmed one"
  pure val COPY = "store the copy"
  pure val STORED = "record the outcome stored"
  pure val DECIDE = "decide the end"
  pure val NOTICE = "tell the sender"
  pure val GAP = "note the gap in the lease"
  pure val DELETE = "delete the ended copy"

  /// The order in which each act does its writes.
  pure val SEND_WRITES = [COPY, STORED]
  /// A receipt, a refusal and the pass each decide the end of a copy. The writes after DECIDE finish the
  /// end that stands, as far as it needs them.
  pure val END_WRITES = [DECIDE, NOTICE, GAP, DELETE]

  /// No end stands, or an act has no end of its own.
  pure val NO_END = "none"
  /// What an act takes after DECIDE that leaves its copy alone.
  pure val GONE = "gone"
  /// A repeat that is decided anew names its new copy first, in place of the copy that a session confirmed.
  pure val RENEW_WRITES = [RENEW].concat(SEND_WRITES)
  /// Whether a write is needed for an end: the sender hears of each end but "confirmed", and the lease
  /// notes each expiry.
  pure def needs(write: str, end: str): bool =
    if (write == NOTICE) not(Set(NO_END, "confirmed").contains(end)) else if (write == GAP) end == "expired" else true
  pure val DECIDES_AT = END_WRITES.indices().fold(0, (at, i) => if (END_WRITES[i] == DECIDE) i else at)
  /// The writes of an act that would decide this end, up to DECIDE.
  pure def firstWrites(end: str): List[str] = END_WRITES.slice(0, DECIDES_AT + 1).select(w => w == DECIDE or needs(w, end))
  /// The writes that finish an end after DECIDE.
  pure def lastWrites(end: str): List[str] = END_WRITES.slice(DECIDES_AT + 1, END_WRITES.length()).select(w => needs(w, end))

  /// What the outcome of a message says of its copy numbered n, as rolelease's Outcome.EndFor does:
  /// "open" where no end stands, "decided" where it stands for this copy, "again" where it stands for an
  /// earlier copy, which a send stored again after that end, and "gone" where it stands for a later one.
  pure def endFor(x: Message, n: int): str =
    if (x.end == NO_END) "open" else if (x.endOf == n) "decided" else if (x.endOf < n) "again" else "gone"
  /// The end that an act finishes after DECIDE. It takes the end that stands, and finishes only the
  /// delete of a copy that was stored again. Where no end stands, it decides its own end, and it does so
  /// only while its copy is stored at its number. Else it leaves the copy: GONE.
  pure def taken(x: Message, a: Act): str =
    val says = endFor(x, a.number)
    if (says == "decided") x.end
    else if (says == "again") NO_END
    else if (says == "open" and a.end != NO_END and x.copy and x.stored == a.number) a.end
    else GONE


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

  /// The answer to a send for a new copy, which is not in the mailbox.
  def anewAnswer(m: str, silent: bool, over: bool): str =
    if (holding(silent, over).how == "live") "delivered"
    else if (m != DAEMONS) "stored"
    else "refused"

  /// Whether a repeat is decided anew: a session's receipt confirmed the newest copy, and the role is held by
  /// nobody or by a session that confirmed no copy of the message, under any epoch.
  def renews(x: Message, h: { who: str, how: str }): bool =
    x.end == "confirmed" and x.readBy != NOBODY and not(x.readers.union(Set(x.readBy)).contains(h.who))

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
        if (write == COPY) {
          if (m.copy) m
          else if (m.end != NO_END) { ...m, copy: true, stored: m.stored + 1 }
          else { ...m, copy: true, stored: m.stored + 1, fate: "waits", received: 0, told: NO_END }
        }
        else if (write == STORED) { ...m, outcome: if (m.outcome == "none") "stored" else m.outcome }
        else if (write == DECIDE) {
          if (endFor(m, a.number) != "open" or taken(m, a) == GONE) m
          else { ...m, outcome: "stored", end: a.end, endOf: a.number, readBy: a.by, readAt: a.at }
        }
        else if (write == NOTICE) { ...m, told: if (m.stored == a.number) a.end else m.told }
        else if (write == RENEW) {
          ...m, copy: false, received: if (present) a.number else m.received, outcome: "none", end: NO_END, endOf: 0,
          readBy: NOBODY, readAt: 0, readers: m.readers.union(Set(m.readBy)),
        }
        else if (not(present)) m
        else { ...m, copy: false, received: if (a.end == "confirmed") a.number else m.received }
      { ...w, mail: w.mail.set(a.of, written), formerActed: w.formerActed or a.late }
    }

  /// An act after a write, with the writes that it still has to do.
  pure def goesOn(a: Act): Set[Act] =
    if (a.todo.length() > 1) Set({ ...a, todo: a.todo.tail() }) else Set()
  /// An act that finishes the end that it takes for its copy. taken(x, a) must not be GONE.
  pure def finisher(x: Message, a: Act): Act = { ...a, end: taken(x, a), todo: lastWrites(taken(x, a)), by: NOBODY, at: 0 }
  /// The act that finishes the end that it takes for its copy, if it takes one.
  pure def finishing(x: Message, a: Act): Set[Act] = if (taken(x, a) == GONE) Set() else Set(finisher(x, a))
  /// The act after its write, if it has more to do. After DECIDE it finishes the end that it takes, and so
  /// does a send that could not record its outcome, since an end stands. A send names the copy that it
  /// stored, or the one that it found.
  pure def rest(w: World, write: str, a: Act): Set[Act] =
    if (write == DECIDE) {
      val x = w.mail.get(a.of)
      finishing(x, a)
    } else if (write == STORED) {
      val x = w.mail.get(a.of)
      if (x.end == NO_END) goesOn(a) else finishing(x, { ...a, end: NO_END })
    } else if (write == COPY) {
      val x = w.mail.get(a.of)
      goesOn({ ...a, number: if (x.copy) x.stored else x.stored + 1 })
    } else goesOn(a)

  pure def has(a: Act, write: str): bool = a.todo.select(t => t == write) != []

  /// The acts that go on after another one's write. A lease is written only over the record that the
  /// act read, so a claim that still had to write it ends here.
  pure def goOn(others: Set[Act], write: str): Set[Act] =
    if (Set(LEASE, GAP).contains(write)) others.filter(a => a.todo != [LEASE]) else others
  /// The acts under way with more of them. An act that is the same as one under way is its twin.
  pure def adding(acts: Set[Act], more: Set[Act]): Set[Act] =
    acts.union(more.map(a => { ...a, twin: acts.contains({ ...a, twin: false }) }))
  /// The acts under way after one of them ended. A twin whose act ended stands alone.
  pure def alone(acts: Set[Act]): Set[Act] =
    acts.map(a => { ...a, twin: a.twin and acts.contains({ ...a, twin: false }) })


  /// A step that no act has to go on with.
  action settle(w: World, what: str): bool = all { now' = w, acts' = acts, said' = what }

  action start(a: Act, what: str): bool = all { acts.size() < 2, now' = now, acts' = adding(acts, Set(a)), said' = what }

  /// Does the first write of an act and leaves the others to come.
  action write(w: World, a: Act, others: Set[Act], what: str): bool = all {
    others.size() < 2,
    now' = after(w, a.todo[0], a),
    acts' = adding(alone(goOn(others, a.todo[0])), rest(w, a.todo[0], a)),
    said' = if (a.todo[0] == DECIDE) endFor(w.mail.get(a.of), a.number) else what,
  }

  /// The replay may start with acts under way.
  action startWith(w: World, under: Set[Act]): bool = all { now' = w, acts' = under, said' = "nothing" }
  action startFrom(w: World): bool = startWith(w, Set())

  action begin(budget: Budget): bool = startFrom({
    budget: budget, lease: NO_LEASE,
    mail: MESSAGES.mapBy(_ => {
      copy: false, stored: 0, outcome: "none", end: NO_END, endOf: 0, fate: "unsent", received: 0, told: NO_END,
      readBy: NOBODY, readAt: 0, readers: Set(), anewFor: NOBODY,
    }),
    epochs: [], owner: NOBODY, formerActed: false,
    sends: 0, losses: 0,
  })

  action init = { nondet budget = BUDGETS.oneOf() begin(budget) }

  action nextWrite(a: Act): bool = all {
    a.todo[0] == LEASE implies (now.epochs.length() < now.budget.holders and (now.epochs == [] implies a.of == "a")),
    write(now, a, acts.exclude(Set(a)), a.todo[0]),
  }

  action crash(a: Act): bool = all { now' = now, acts' = alone(acts.exclude(Set(a))), said' = "crash" }

  action claim(s: str, hard: bool, silent: bool, over: bool): bool =
    val says = claimAnswer(s, hard, silent, over)
    if (says != "granted") settle(now, says)
    else all {
      now.epochs.length() < now.budget.holders,
      start({ of: s, number: nextEpoch, todo: [LEASE], late: false, end: NO_END, twin: false, by: NOBODY, at: 0 }, says),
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

  /// A receipt or a refusal names the copy that its holder read: the one that is stored now.
  def ending(m: str, end: str, isLate: bool): Act = {
    of: m, number: now.mail.get(m).stored, todo: firstWrites(end), late: isLate, end: end, twin: false, by: NOBODY, at: 0,
  }

  /// A receipt decides its end in a step of its own, so that it can come late. Its session may act, so it
  /// holds the lease, and the receipt names that session and the epoch of the lease.
  action receipt(m: str, isLate: bool): bool =
    if (not(now.mail.get(m).copy)) settle(now, "done")
    else start({ ...ending(m, "confirmed", isLate), by: now.lease.holder, at: now.lease.epoch }, "may confirm")

  action refusal(m: str, isLate: bool): bool =
    if (not(now.mail.get(m).copy)) settle(now, "done")
    else write(now, ending(m, "recipient_refused", isLate), acts, "may refuse")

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

  /// A send that finds an end recorded answers from it, and finishes the end for a copy that is still
  /// stored. A send that finds a copy but no outcome stores its copy after the read, where an end that
  /// stands by then makes the copy one that was stored again. One that finds no copy stores it as it
  /// reads: nothing ends a copy that is not there.
  ///
  /// A repeat after a session confirmed the newest copy is decided anew while the role is held by nobody or
  /// by a session that confirmed no copy of the message. It names a new copy in place of the confirmed one,
  /// stores it and records its outcome, and the acts that still had to store or record the old copy end. A
  /// refusal of that decision changes nothing. A new copy that has no outcome yet is not stored while a
  /// session that confirmed a copy before holds the role: the repeat hears the answer of the first copy,
  /// which the model does not keep apart, "first stored". Else it is decided as a copy with no outcome, and
  /// a refusal of it is not recorded.
  action send(m: str, silent: bool, over: bool): bool =
    val x = now.mail.get(m)
    val h = holding(silent, over)
    val says = sendAnswer(m, silent, over)
    val asked = { ...now, sends: now.sends + 1 }
    val act = { of: m, number: x.stored, todo: SEND_WRITES, late: false, end: NO_END, twin: false, by: NOBODY, at: 0 }
    val anew = anewAnswer(m, silent, over)
    val decided = { ...asked, mail: now.mail.set(m, { ...x, anewFor: if (x.readers == Set()) x.anewFor else h.who }) }
    if (x.outcome != "none" and renews(x, h)) {
      if (anew == "refused") settle(now, "anew refused")
      else all {
        now.sends < now.budget.sends,
        val old = acts.filter(a => a.of == m and (has(a, COPY) or has(a, STORED)))
        write({ ...asked, mail: now.mail.set(m, { ...x, anewFor: h.who }) }, { ...act, number: x.endOf, todo: RENEW_WRITES },
          acts.exclude(old), if (anew == "delivered") "anew delivered" else "anew stored"),
      }
    }
    else if (x.outcome != "none") {
      val answer = if (Set(NO_END, "confirmed").contains(x.end)) x.outcome else "ended"
      if (x.copy and taken(x, act) != GONE) start(finisher(x, act), answer) else settle(now, answer)
    }
    else if (x.readers.contains(h.who)) settle(now, "first stored")
    else all {
      now.sends < now.budget.sends,
      if (says == "refused" and x.readers != Set()) settle(now, says)
      else if (says == "refused") settle({ ...asked, mail: now.mail.set(m, { ...x, outcome: says }) }, says)
      else if (not(x.copy)) write(decided, act, acts, says)
      else all { acts.size() < 2, now' = decided, acts' = adding(acts, Set(act)), said' = says },
    }

  /// The minute pass finds a copy that is 72 hours old. That can be at any time, so it also finds each
  /// end that stands for a copy. It decides as it reads the copy, since DECIDE reads the outcome again.
  action expire(m: str): bool = all {
    now.mail.get(m).copy,
    write(now, ending(m, "expired", false), acts, "expired"),
  }

  /// What a message keeps when its outcome goes: its copy, and how its generation ended.
  pure def forgotten(x: Message): Message =
    { ...x, outcome: "none", end: NO_END, endOf: 0, readBy: NOBODY, readAt: 0, readers: Set(), anewFor: NOBODY }

  /// The outcome of a message goes 72 hours after its last write. The pass finishes each end an hour
  /// before that, so the outcome goes here only while no copy of the message is stored. Unlike a lost
  /// store, this ends no act under way. The outcome of the first copy, which names the sessions that
  /// confirmed a copy, goes with it.
  action age(m: str): bool =
    val x = now.mail.get(m)
    all {
      not(x.copy),
      x.outcome != "none",
      settle({ ...now, mail: now.mail.set(m, forgotten(x)) }, "aged"),
    }

  /// A store is made again, empty. No act goes on after that, since a write goes out only on the
  /// connection that made its read. An outcome names its mailbox, so it ends with it. A copy that
  /// outlives its outcome starts a new generation: its sender may have heard of an end before, and hears
  /// of the end of that copy again.
  action lose(store: str): bool = all {
    now.losses < now.budget.losses,
    val left =
      if (store == "leases") { ...now, lease: NO_LEASE }
      else if (store == "outcomes") {
        ...now, mail: MESSAGES.mapBy(m =>
          val x = forgotten(now.mail.get(m))
          if (x.copy) { ...x, fate: "waits", received: 0, told: NO_END } else x),
      }
      else {
        ...now, mail: MESSAGES.mapBy(m =>
          val x = now.mail.get(m)
          { ...forgotten(x), copy: false, fate: if (x.copy) "lost" else x.fate }),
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
      any { { nondet silent = silences.oneOf() nondet over = windows.oneOf() send(m, silent, over) }, expire(m), age(m) }
    },
    any { { nondet a = acts.oneOf() crash(a) }, { nondet store = STORES.oneOf() lose(store) } },
  }


  /// Each generation of a message that had a copy stored has a copy in the mailbox, was received, or its
  /// sender was told. The outcome "stored" stands only for a message that had a copy.
  val noMessageEndsUntold = MESSAGES.forall(m =>
    val x = now.mail.get(m)
    (x.fate == "waits" implies (x.copy or x.received != 0 or x.told != NO_END))
      and (x.outcome == "stored" implies x.fate != "unsent"))
  /// The first end that is decided is the end: no generation is both received and told, a told sender
  /// heard the end that stands, and a received generation has the end "confirmed" of the copy that was
  /// received. Once the outcome has gone by its age, no end stands to compare.
  val theFirstEndDecides = MESSAGES.forall(m =>
    val x = now.mail.get(m)
    and {
      x.received == 0 or x.told == NO_END,
      x.end == NO_END or x.told == NO_END or x.told == x.end,
      x.end == NO_END or x.received == 0 or (x.end, x.endOf) == ("confirmed", x.received),
    })

  /// Nothing else reads what the destination has seen. So each state tries each pair of holders: an
  /// effect of the later one arrives, and then one of the former.
  val noEffectOfAFormerHolder = now.epochs.indices().forall(later => now.epochs.indices().forall(former =>
    former < later implies not(takes(now.epochs[later], now.epochs[former]))))
  val noActOfAFormerHolder = not(now.formerActed)
  /// A session that confirmed a copy of a message confirms no new copy of it that was decided while it held
  /// the role. A new copy decided while nobody held the role, or for a session that left it unread, can
  /// still reach a session that read the message before.
  val noSecondCopyForAReader = MESSAGES.forall(m =>
    val x = now.mail.get(m)
    x.readers.contains(x.readBy) implies x.anewFor != x.readBy)

  /// A session that holds the role by its last answer may act, or hears "claim again" and wins its soft
  /// claim. While nobody holds the role by the answers, each soft claim wins.
  val noAgentShutOut = SESSIONS.forall(s => Set(s, NOBODY).contains(now.owner) implies
    val says = mayAct(s, newest)
    or {
      now.owner == s and says == "yes",
      (now.owner == NOBODY or says == "claim_again") and claimAnswer(s, false, false, false) == "granted",
    })


  val delivered = MESSAGES.exists(m => now.mail.get(m).received != 0)
  /// Only the end of an old message makes a lease that notes a gap.
  val endedByAge = now.lease.kind == "gap" and now.sends == 1 and
    MESSAGES.exists(m => now.mail.get(m).told == "expired" and not(now.mail.get(m).copy))
  val changedHands = now.lease.holder == "b"
}
