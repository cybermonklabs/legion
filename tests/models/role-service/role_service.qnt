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
  /// The number of the standing mark or 0, whether the session runs, and kept: its owner heard that
  /// none waits, and a lease or a key gave the role to the session as the engine had read it.
  type Suspension = { mark: int, runs: bool, kept: bool }
  /// An act that a replica has under way: the session or message that it is for, the epoch or the
  /// number of the copy that it read, the mark of the session or the key that it read, and its writes
  /// that are still to come. late says that a property forbids this act to change anything. end is the
  /// end that an act for a message decides, or NO_END for one that only finishes an end. After DECIDE it
  /// is the end that the act finishes, or NO_END where it only deletes the copy, whoever decided that end.
  /// twin says that the other replica has the same act under way, so that a set can hold both. by is the
  /// session of a receipt and at the epoch under which it reads, until DECIDE, or NOBODY and 0.
  type Act = { of: str, number: int, mark: int, todo: List[str], late: bool, end: str, twin: bool, by: str, at: int }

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
  pure val AWAKE: Suspension = { mark: 0, runs: true, kept: false }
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
  pure val DECIDE = "decide the end"
  pure val NOTICE = "tell the sender"
  pure val GAP = "note the gap in the lease"
  pure val DELETE = "delete the ended copy"
  pure val RENEW = "name a new copy in place of the confirmed one"
  pure val ANSWER = "look into the mailbox and answer the owner"

  /// The order in which each act does its writes.
  pure val CLAIM_WRITES = [LEASE, DROP_KEY]
  pure val RELEASE_WRITES = [DROP_KEY, RELEASE]
  pure val SUSPEND_WRITES = [KEY, ANSWER]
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
  /// A key stands for a lost lease while its mark stands, and for one live window after that.
  def keyHolds(over: bool): bool =
    not(counts(now.lease)) and now.key != NO_KEY and (markStands(now) or not(over))

  /// A choice about the time is free only where a decision reads it: a standing mark comes before both.
  def isOpenKey: bool = now.key != NO_KEY and not(markStands(now))
  def silences: Set[bool] =
    if (now.lease.kind == "held" and not(isSuspended(now.lease.holder))) Set(false, true) else Set(false)
  def windows: Set[bool] =
    if (isOpenKey or (now.lease.handedBack and not(isSuspended(now.lease.holder)))) Set(false, true) else Set(false)

  /// Who holds the role, for everybody but the session of a key. silent says that the holder has shown
  /// no presence for a live window, and over that one has passed since the hand-back or the mark.
  def holding(silent: bool, over: bool): { who: str, how: str, byKey: bool } =
    val presence = if (silent) "silent" else "live"
    if (keyHolds(over))
      { who: now.key.session, how: if (markStands(now)) "suspended" else presence, byKey: true }
    else if (now.lease.kind != "held" or (now.lease.handedBack and over and not(isSuspended(now.lease.holder))))
      { who: NOBODY, how: "free", byKey: false }
    else { who: now.lease.holder, how: if (isSuspended(now.lease.holder)) "suspended" else presence, byKey: false }

  /// The answer to a claim of session s: "granted" is a new epoch, and "held" the present one again.
  def claimAnswer(s: str, hard: bool, silent: bool, over: bool): str =
    val h = holding(silent, over)
    if (h.who == s and not(h.byKey) and not(now.lease.handedBack)) "held"
    else if (Set(s, NOBODY).contains(h.who) or hard or (h.how == "silent" and not(h.byKey))) "granted"
    else "held_by_other"

  /// Whether session s may read, confirm, refuse or release under an epoch.
  def mayAct(s: str, epoch: int, over: bool): str =
    if (counts(now.lease)) {
      if (now.lease.kind == "held" and now.lease.holder == s and now.lease.epoch == epoch) "yes" else "superseded"
    } else if (keyHolds(over) and now.key.session != s) "superseded"
    else "claim_again"

  /// Nothing is delivered to a session that only a key names: it has to claim the role again first.
  def sendAnswer(m: str, silent: bool, over: bool): str =
    val h = holding(silent, over)
    if (h.how == "live" and not(h.byKey)) "delivered"
    else if (m != DAEMONS or h.how == "suspended" or now.mail.get(m).copy) "stored"
    else "refused"

  /// Whether the destination takes an effect once it has seen an epoch.
  pure def takes(seen: int, epoch: int): bool = epoch >= seen

  /// Whether the lease of a session that is suspended still needs its key.
  def keyIsMissing(s: str): bool = now.lease.holder == s and
    (now.key.session, now.key.epoch, now.key.mark) != (s, now.lease.epoch, now.suspended.get(s).mark)

  /// The answer to a send for a new copy, which is not in the mailbox.
  def anewAnswer(m: str, silent: bool, over: bool): str =
    val h = holding(silent, over)
    if (h.how == "live" and not(h.byKey)) "delivered"
    else if (m != DAEMONS or h.how == "suspended") "stored"
    else "refused"

  /// Whether a repeat is decided anew: a session's receipt confirmed the newest copy, and the role is held by
  /// nobody or by a session that confirmed no copy of the message, under any epoch.
  def renews(x: Message, h: { who: str, how: str, byKey: bool }): bool =
    x.end == "confirmed" and x.readBy != NOBODY and not(x.readers.union(Set(x.readBy)).contains(h.who))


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
      { ...w, mail: w.mail.set(a.of, written), harm: harmIf(w, a.late, "former holder acted") }
    }

  /// An act after a write, with the writes that it still has to do.
  pure def goesOn(a: Act): Set[Act] =
    if (a.todo.length() > 1) Set({ ...a, todo: a.todo.tail(), mark: if (a.todo[0] == DROP_KEY) 0 else a.mark }) else Set()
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

  /// The acts that go on after another one's write. A lease and a key are written only over the
  /// record that the act read, so an act that still had to write that record ends here.
  pure def goOn(others: Set[Act], write: str): Set[Act] =
    if (Set(LEASE, RELEASE, GAP).contains(write)) others.filter(a => not(has(a, LEASE)) and not(has(a, RELEASE)))
    else if (Set(KEY, DROP_KEY).contains(write)) others.filter(a => not(has(a, KEY)) and not(has(a, DROP_KEY)))
    else others
  /// The acts under way with more of them. An act that is the same as one under way is its twin.
  pure def adding(acts: Set[Act], more: Set[Act]): Set[Act] =
    acts.union(more.map(a => { ...a, twin: acts.contains({ ...a, twin: false }) }))
  /// The acts under way after one of them ended. A twin whose act ended stands alone.
  pure def alone(acts: Set[Act]): Set[Act] =
    acts.map(a => { ...a, twin: a.twin and acts.contains({ ...a, twin: false }) })


  /// A step that no act has to go on with.
  action settle(w: World, what: str): bool = all { now' = w, acts' = acts, said' = what }

  action start(a: Act, what: str): bool = all { acts.size() < 2, now' = now, acts' = adding(acts, Set(a)), said' = what }

  /// Does the first write of an act and leaves the others to come. After it has deleted the key, an
  /// act has read none.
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
    budget: budget, lease: NO_LEASE, key: NO_KEY,
    mail: MESSAGES.mapBy(_ => {
      copy: false, stored: 0, outcome: "none", end: NO_END, endOf: 0, fate: "unsent", received: 0, told: NO_END,
      readBy: NOBODY, readAt: 0, readers: Set(), anewFor: NOBODY,
    }),
    suspended: SESSIONS.mapBy(_ => AWAKE),
    epochs: [], owner: NOBODY, harm: Set(),
    sends: 0, suspends: 0, losses: 0,
  })

  action init = { nondet budget = BUDGETS.oneOf() begin(budget) }

  action nextWrite(a: Act): bool = all {
    a.todo[0] == LEASE implies (now.epochs.length() < now.budget.holders and (now.epochs == [] implies a.of == "a")),
    write(now, a, acts.exclude(Set(a)), a.todo[0]),
  }

  action crash(a: Act): bool = all { now' = now, acts' = alone(acts.exclude(Set(a))), said' = "crash" }

  /// A session has one call for its role under way at a time. After a release without an answer it
  /// repeats the release, and does not claim. A claim deletes a key only if it names another session.
  action claim(s: str, hard: bool, silent: bool, over: bool): bool =
    val says = claimAnswer(s, hard, silent, over)
    val todo = CLAIM_WRITES.select(w => if (w == LEASE) says == "granted" else now.key.session == other(s))
    val act = {
      of: s, number: if (says == "granted") nextEpoch else now.lease.epoch, mark: now.key.mark, todo: todo,
      late: not(hard) and now.owner == other(s) and now.suspended.get(other(s)).kept, end: NO_END, twin: false,
      by: NOBODY, at: 0,
    }
    all {
      runs(s),
      not(now.owner == LEAVING and now.lease.holder == s),
      if (says == "held_by_other") settle(now, says)
      else if (todo == []) settle({ ...now, owner: s }, says)
      else if (says == "held") write(now, act, acts, says)
      else all { now.epochs.length() < now.budget.holders, start(act, says) },
    }

  /// A hand-back reads the lease alone and writes it over the record that it read, so it is one step.
  action handBack: bool = all {
    now' = { ...now, lease: { ...now.lease, handedBack: true } },
    acts' = goOn(acts, LEASE),
    said' = "handed back",
  }

  /// The owner's answer covers no role that its session gives up.
  action release(s: str): bool = all {
    Set(s, LEAVING).contains(now.owner),
    acts.forall(a => a.of != s or not(has(a, LEASE))),
    write({ ...now, owner: LEAVING, suspended: now.suspended.set(s, { ...now.suspended.get(s), kept: false }) }, {
      of: s, number: now.lease.epoch, mark: now.key.mark, late: false, end: NO_END, twin: false, by: NOBODY, at: 0,
      todo: RELEASE_WRITES.select(w => w == RELEASE or now.key != NO_KEY),
    }, acts, "releases"),
  }

  /// A receipt or a refusal names the copy that its holder read: the one that is stored now.
  def ending(m: str, end: str, isLate: bool): Act = {
    of: m, number: now.mail.get(m).stored, mark: 0, todo: firstWrites(end), late: isLate, end: end, twin: false,
    by: NOBODY, at: 0,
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
  action holderCall(s: str, holder: int, over: bool): bool =
    val says = mayAct(s, now.epochs[holder - 1], over)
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
    val act = {
      of: m, number: x.stored, mark: 0, todo: SEND_WRITES, late: false, end: NO_END, twin: false, by: NOBODY, at: 0,
    }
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
      settle({ ...now, suspended: now.suspended.set(s, AWAKE) }, "mark ended"),
    }

  /// The owner's request and the minute pass write a missing key. Then the engine looks into the
  /// mailbox and answers an owner that waits for it.
  action keepKey(s: str): bool =
    val todo = SUSPEND_WRITES.select(w => if (w == KEY) keyIsMissing(s) else runs(s) and not(now.suspended.get(s).kept))
    all {
      isSuspended(s),
      todo != [],
      start({
        of: s, number: givenEpoch(now, s), mark: now.suspended.get(s).mark, todo: todo, late: false, end: NO_END, twin: false,
        by: NOBODY, at: 0,
      }, "keeps the key"),
    }

  /// The minute pass deletes a key if its role has another holder or was released, or if its time is
  /// over. Without a lease the key stands for it.
  action dropKey(over: bool): bool =
    val isOld = (counts(now.lease) and now.lease.holder != now.key.session) or (over and not(markStands(now)))
    all {
      now.key != NO_KEY,
      if (isOld) write(now, { of: NOBODY, number: 0, mark: 0, todo: [DROP_KEY], late: false, end: NO_END, twin: false, by: NOBODY, at: 0 }, acts, "key is old")
      else settle(now, "key stays"),
    }

  /// A store is made again, empty. No act goes on after that, since a write goes out only on the
  /// connection that made its read. An outcome names its mailbox, so it ends with it. A role whose
  /// lease and key are both lost is an accepted loss. A copy that outlives its outcome starts a new
  /// generation: its sender may have heard of an end before, and hears of the end of that copy again.
  action lose(store: str): bool = all {
    now.losses < now.budget.losses,
    val left =
      if (store == "leases") { ...now, lease: NO_LEASE }
      else if (store == "keys") { ...now, key: NO_KEY }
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
      nondet over = windows.oneOf()
      holderCall(s, holder, over)
    },
    {
      nondet m = now.budget.messages.oneOf()
      any { { nondet silent = silences.oneOf() nondet over = windows.oneOf() send(m, silent, over) }, expire(m), age(m) }
    },
    { nondet s = SESSIONS.oneOf() any { suspend(s), keepKey(s), resume(s) } },
    { nondet over = windows.oneOf() dropKey(over) },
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
  val noActOfAFormerHolder = not(now.harm.contains("former holder acted"))
  val noSuspendedRoleLost = not(now.harm.contains("suspended role lost"))
  /// A session that confirmed a copy of a message confirms no new copy of it that was decided while it held
  /// the role. A new copy decided while nobody held the role, or for a session that left it unread, can
  /// still reach a session that read the message before.
  val noSecondCopyForAReader = MESSAGES.forall(m =>
    val x = now.mail.get(m)
    x.readers.contains(x.readBy) implies x.anewFor != x.readBy)

  /// A running session that holds the role by its last answer may act, or hears "claim again" and wins
  /// its soft claim. While nobody holds the role by the answers, each soft claim wins. A crossed key
  /// that stands for a lost lease is the one accepted case.
  val noAgentShutOut = SESSIONS.forall(s => (runs(s) and Set(s, NOBODY).contains(now.owner)) implies
    val says = mayAct(s, newest, true)
    or {
      now.owner == s and says == "yes",
      (now.owner == NOBODY or says == "claim_again") and claimAnswer(s, false, true, true) == "granted",
      keyHolds(true) and now.key.crossed,
    })


  val delivered = MESSAGES.exists(m => now.mail.get(m).received != 0)
  /// Only the end of an old message makes a lease that notes a gap.
  val endedByAge = now.lease.kind == "gap" and now.sends == 1 and
    MESSAGES.exists(m => now.mail.get(m).told == "expired" and not(now.mail.get(m).copy))
  /// The leases are lost, and the key of a marked session keeps its role.
  val keptThroughALoss = SESSIONS.exists(s => now.lease.kind == "none" and givenEpoch(now, s) != 0)
  val changedHands = now.lease.holder == "b"
}
