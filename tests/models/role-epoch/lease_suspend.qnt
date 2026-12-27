// The suspend record of each session, in a bucket apart from the leases: its three steps, its second form
// while it is made again, the takes that mark a role in it before they commit the lease, the recovery that
// gives the roles back after a loss of the leases, and the pass that wakes a suspended session whose mark
// no record matches. The role has its Active lease from the start. A trace has at most four
// generations, each a number alone, without the keys and the stamps that lease_generation models.
module lease_suspend {
  import role_epoch.* from "./role_epoch"
  import lease_log.* from "./lease_log"
  import lease_replica.* from "./lease_replica"
  import lease_claims.* from "./lease_claims"
  import lease_suspend_state.* from "./lease_suspend_state"

  pure val SUSPEND_LAST_GENERATION = 4
  pure val SUSPEND_LAST_DAY = 3
  pure val SUSPEND_LAST_N = 3

  pure val FIRST_MARK: MarkId = { owner: "o1", binding: 1, n: 1 }
  pure def roleForm(id: MarkId, pair: Pair): SuspendForm = { id: id, roles: Map(LEASE_ROLE -> { pair: pair, leaving: false }) }
  pure def completeRecord(form: SuspendForm): SuspendRecord = { state: "complete", form: form, last: NO_FORM, freed: Set(), noted: 0, rev: 1 }

  // The backup of the leases that every trace starts with: the role as s2 held it before s1 took it.
  pure val SUSPEND_BACKUP: Lease = activeLease("s2", FIRST_PAIR)
  pure val SUSPEND_HELD: Lease = changedHolder(SUSPEND_BACKUP, "s1")

  pure def suspendNow(l: Lease, g: int): Now = {
    val n = servingNow(l, EMPTY_MAILBOX, Map(), 0)
    {
      ...n,
      world: { ...n.world, object: { ...n.world.object, generation: g }, snapshot: { ...n.world.snapshot, lease: SUSPEND_BACKUP } },
      ledger: { ...n.ledger, pairs: if (l.pair == NO_PAIR or l.pair == SUSPEND_HELD.pair) [FIRST_PAIR, SUSPEND_HELD.pair] else [FIRST_PAIR, SUSPEND_HELD.pair, l.pair] },
    }
  }

  // The states that a trace starts from: s1 holds the role and its mark stands (0). Or s1 stopped on the
  // answer that none waits with its record complete, its presence expired, and then nothing happened (1),
  // its mark was lost and its owner set the next one (2) or a pass read it absent (3), or a take marked the
  // role as leaving, the leases were lost and the recovery freed the role (4). Or the last happened while
  // the presence still reads live (5), or the record was lost with the leases (6). Or the leases were just
  // lost and their bucket is empty (7), or the first record of s1, which still runs, is not complete (8).
  pure val SUSPEND_STAGES = 8
  pure def suspendStart(stage: int): Now =
    if (stage == 4 or stage == 5) suspendNow({ ...activeLease("", { generation: 2, count: 0 }), rev: 1 }, 2)
    else if (stage == 6) suspendNow(ABSENT_LEASE, 2)
    else if (stage == 7) { val n = suspendNow(ABSENT_LEASE, 1) { ...n, replicas: { ...n.replicas, serving: false } } }
    else suspendNow(SUSPEND_HELD, 1)
  pure def suspendFixture(stage: int): SuspendState = {
    val standing = { state: "standing", id: FIRST_MARK, visible: true }
    val second = { ...FIRST_MARK, n: 2 }
    val marked = { ...NO_SUSPENDS, marks: NO_SUSPENDS.marks.set("s1", standing), issued: NO_SUSPENDS.issued.set("s1", FIRST_MARK) }
    val record = completeRecord(roleForm(FIRST_MARK, SUSPEND_HELD.pair))
    val stopped = {
      ...marked, running: Set("s2"), live: Set("s2"), records: marked.records.set("s1", record), answers: marked.answers.set("s1", FIRST_MARK),
      revs: 1, relies: Set("s1"),
    }
    val freed = {
      ...stopped, beats: stopped.beats.set("s2", 2), bereft: Set("s1"), owed: Set("s1"),
      records: stopped.records.set("s1", { ...record, state: "lost", form: leavingIn(record.form, SUSPEND_HELD.pair), freed: Set(LEASE_ROLE) }),
    }
    if (stage == 0) marked
    else if (stage == 1) stopped
    else if (stage == 2) { ...stopped, marks: stopped.marks.set("s1", { ...standing, id: second }), issued: stopped.issued.set("s1", second), owed: Set("s1") }
    else if (stage == 3) {
      ...stopped, marks: stopped.marks.set("s1", NO_MARK), records: stopped.records.set("s1", { ...record, noted: 1 }),
      gone: stopped.gone.set("s1", 1), woken: Set("s1"),
    }
    else if (stage == 4) freed
    else if (stage == 5) { ...freed, live: LEASE_SESSIONS, owed: Set() }
    else if (stage == 6) { ...freed, live: LEASE_SESSIONS, owed: Set(), records: NO_SUSPENDS.records, unkept: Set("s1") }
    else if (stage == 7) { ...stopped, held: "s1", served: 1 }
    else {
      ...marked, revs: 1, records: marked.records.set("s1", { ...record, state: "incomplete" }),
      makings: marked.makings.set("s1", { state: "stored", seen: { generation: 1, state: "active", holder: "s1", pair: SUSPEND_HELD.pair, rev: SUSPEND_HELD.rev }, record: 1 }),
    }
  }

  // The form once a take that read the lease at pair marked the role in it. The mark carries that pair, also
  // where the form had an older one, so that no backup of the lease that was taken counts as newer.
  pure def leavingIn(f: SuspendForm, pair: Pair): SuspendForm =
    if (names(f)) { ...f, roles: Map(LEASE_ROLE -> { pair: pair, leaving: true }) } else f
  // The form with the role at pair, which its session keeps.
  pure def keptIn(f: SuspendForm, pair: Pair): SuspendForm = if (names(f)) roleForm(f.id, pair) else f

  pure def suspendEvent(name: str, who: str, answer: str): SuspendEvent = { ...NO_SUSPEND_EVENT, name: name, who: who, answer: answer }
  // The state with its debts in the generation g. Where no record of x is left, only a standing mark shows
  // that x is suspended, and only a missing heartbeat in g that x did not claim its role again. Without
  // either, no evidence of the role is left, and no property asks for a wake.
  // Owed a wake, until the 72 hours of a mark that is gone are over, are the sessions owed one before, those
  // that nothing matches now and those that stopped on an answer without their role.
  pure def withDebts(s: SuspendState, g: int): SuspendState = {
    val bereft = s.bereft.filter(x => s.records.get(x) != NO_RECORD or (s.marks.get(x).state == "standing" and s.beats.get(x) < g))
    val expired = LEASE_SESSIONS.filter(x => not(s.live.contains(x)) and not(s.woken.contains(x)) and not(goneForGood(s, x)))
    { ...s, bereft: bereft, owed: expired.filter(x => s.owed.contains(x) or suspendUnmatchedAt(s, x) or (bereft.contains(x) and s.relies.contains(x))) }
  }

  action initSuspends: bool = suspends' = NO_SUSPENDS
  action keepSuspends: bool = suspends' = suspends
  action putSuspends(s: SuspendState, e: SuspendEvent): bool = suspends' = withDebts({ ...s, event: e }, world.object.generation)
  // A step that writes no lease.
  action commitSuspends(s: SuspendState, e: SuspendEvent): bool = all { putSuspends(s, e), commit({ ...now, outcome: NO_OUTCOME }) }
  // A step of x, of its owner or of its mark's bucket, after which x is owed what its state then shows.
  action commitOutside(x: str, s: SuspendState, e: SuspendEvent): bool = commitSuspends({ ...s, owed: s.owed.exclude(Set(x)) }, e)

  // The records' bucket with r as the record of x.
  pure def withRecordOf(s: SuspendState, x: str, r: SuspendRecord): SuspendState =
    { ...s, records: s.records.set(x, { ...r, rev: s.revs + 1 }), revs: s.revs + 1 }

  // The generation that a replica serves: until a recovery starts another one, the one before the loss.
  def servedGeneration: int = if (replicas.serving) world.object.generation else suspends.served
  def leaseSeen: LeaseSeen = { generation: servedGeneration, state: lease.state, holder: lease.holder, pair: lease.pair, rev: lease.rev }
  // A compare-and-set on the lease that seen shows would land.
  def leaseUnchanged(seen: LeaseSeen): bool = replicas.serving and seen == leaseSeen

  // --- The takes: another session's claim, the holder's release, and the reap of a holder that neither a
  // mark nor its presence protects.

  action takeRead(who: str): bool = all {
    replicas.serving,
    lease.holder != "",
    if (who == REAPER) suspends.marks.get(lease.holder).state != "standing" and not(suspends.live.contains(lease.holder)) else suspends.running.contains(who),
    commitSuspends({ ...suspends, takes: suspends.takes.set(who, { state: "read", seen: leaseSeen }) }, suspendEvent("takeRead", who, "read")),
  }

  // What a take that read the holder's lease at pair does with the holder's record r. A lost record is not
  // made again while its session's presence is expired, so the take then marks it as it stands.
  pure def takeAnswer(r: SuspendRecord, live: bool, pair: Pair, readable: bool): str = {
    val kept = entryOf(r.form).pair
    if (not(readable)) "unavailable"
    else if (r == NO_RECORD) "absent"
    else if (r.state == "lost" and not(live)) "marked"
    else if (pairBelow(kept, pair)) "remake"
    else if (pairBelow(pair, kept)) "again"
    else "marked"
  }

  // The take reads the holder's record and marks the role in each of its forms. A take that
  // cannot read the record, or finds it older or newer than the lease that it read, ends and changes nothing.
  action takeMark(who: str, readable: bool): bool = {
    val t = suspends.takes.get(who)
    val x = t.seen.holder
    val r = suspends.records.get(x)
    val answer = takeAnswer(r, suspends.live.contains(x), t.seen.pair, readable)
    val goesOn = if (Set("marked", "absent").contains(answer)) { ...t, state: "marked" } else NO_TAKE
    val s = { ...suspends, takes: suspends.takes.set(who, goesOn) }
    val marked = { ...withRecordOf(s, x, { ...r, form: leavingIn(r.form, t.seen.pair), last: leavingIn(r.last, t.seen.pair) }), taking: s.taking.set(x, t.seen.generation) }
    all {
      t.state == "read",
      commitSuspends(if (answer == "marked") marked else s, suspendEvent("takeMark", who, answer)),
    }
  }

  // The take commits the lease that it read.
  action takeCommit(who: str): bool = {
    val t = suspends.takes.get(who)
    val s = { ...suspends, takes: suspends.takes.set(who, NO_TAKE) }
    val taker = if (who == t.seen.holder or who == REAPER) "" else who
    all {
      t.state == "marked",
      if (leaseUnchanged(t.seen)) leasePasses(s, taker, suspendEvent("takeCommit", who, "granted"))
      else commitSuspends(s, suspendEvent("takeCommit", who, "conflict")),
    }
  }

  // Session who gets the role: it has no standing answer any more, and the role has a holder again.
  pure def withHolder(s: SuspendState, who: str): SuspendState =
    if (who == "") s else { ...s, answers: s.answers.set(who, NO_MARK_ID), bereft: Set() }
  // The lease passes to session who, or to nobody.
  action leasePasses(s: SuspendState, who: str, e: SuspendEvent): bool = all {
    putSuspends({ ...withHolder(s, who), unscoped: s.unscoped.exclude(Set(who, lease.holder)) }, e),
    grant({ ...now, lease: changedHolder(lease, who), outcome: NO_OUTCOME }),
  }

  // A take stops before its commit.
  action takeStop(who: str): bool = all {
    suspends.takes.get(who).state != "none",
    commitSuspends({ ...suspends, takes: suspends.takes.set(who, NO_TAKE) }, suspendEvent("takeStop", who, "stopped")),
  }

  // Session who claims a role that nobody holds, as at each heartbeat that finds its role without a holder.
  action claimVacant(who: str): bool = {
    val s = { ...suspends, live: suspends.live.union(Set(who)), beats: suspends.beats.set(who, world.object.generation) }
    all {
      replicas.serving,
      lease.holder == "",
      suspends.running.contains(who),
      if (lease.state == "active") leasePasses(s, who, suspendEvent("claimVacant", who, "granted"))
      else all {
        putSuspends(withHolder(s, who), suspendEvent("claimVacant", who, "created")),
        grant({ ...now, lease: activeLease(who, { generation: world.object.generation, count: 1 }), outcome: NO_OUTCOME }),
      },
    }
  }

  // Another process of the holder's session claims the role, which raises the pair and is no take. Its
  // lease records no scope where the client gives none.
  action claimAgain(x: str, scoped: bool): bool = all {
    replicas.serving,
    lease.holder == x,
    suspends.running.contains(x),
    putSuspends({ ...suspends, answers: suspends.answers.set(x, NO_MARK_ID), unscoped: if (scoped) suspends.unscoped.exclude(Set(x)) else suspends.unscoped.union(Set(x)) },
      suspendEvent("claimAgain", x, "granted")),
    grant({ ...now, lease: changedHolder(lease, x), outcome: NO_OUTCOME }),
  }

  // --- The making of a record: a read of the leases, the incomplete record, the lease written again, the
  // complete record.

  action makeRead(x: str): bool =
    commitSuspends({ ...suspends, makings: suspends.makings.set(x, { state: "read", seen: leaseSeen, record: 0 }) }, suspendEvent("makeRead", x, "read"))

  // The roles that a new form of r names for x: a role leaves only where its lease names another holder or
  // is vacant, so a missing lease takes none out.
  pure def rolesSeen(seen: LeaseSeen, r: SuspendRecord, x: str): str -> SuspendEntry =
    if (seen.state == "absent") r.form.roles
    else if (seen.holder == x) roleForm(r.form.id, seen.pair).roles
    else Map()

  // A session with a live presence gets the first record of its standing mark. Every other making keeps the
  // mark that the record names.
  def makingFor(x: str): MarkId =
    if (suspends.live.contains(x) and suspends.marks.get(x).state == "standing") suspends.marks.get(x).id else suspends.records.get(x).form.id
  // The record of x may be made for the mark id after a read of the lease that seen shows. A lost record
  // waits until the presence is live and each role that it lost has a holder again. The first record of a
  // mark needs a live presence, and where no complete form stands, one that was stored in this generation:
  // the agent that stored it claims by itself what the records no longer name.
  def mayMake(x: str, id: MarkId, seen: LeaseSeen): bool = {
    val r = suspends.records.get(x)
    val live = suspends.live.contains(x)
    if (r.state == "lost") live and (r.freed == Set() or seen.holder != "")
    else if (not(wasComplete(r))) live and suspends.beats.get(x) >= seen.generation
    else live or lastComplete(r).id == id
  }

  // The generation object is read after the leases: a making whose generation it no longer names ends.
  action makeStore(x: str): bool = {
    val k = suspends.makings.get(x)
    val r = suspends.records.get(x)
    val form = { id: makingFor(x), roles: rolesSeen(k.seen, r, x) }
    val gone = markGone(suspends, x)
    all {
      k.state == "read",
      if (world.object.generation != k.seen.generation) endMaking(x, "superseded")
      else all {
        form.id != NO_MARK_ID,
        not(endedFor(suspends.marks.get(x), form.id)),
        mayMake(x, form.id, k.seen),
        r.state != "complete" or r.form != form,
        commitSuspends(
          {
            ...withRecordOf(suspends, x, { ...r, state: "incomplete", form: form, last: lastComplete(r), freed: Set(), noted: if (gone) r.noted else 0 }),
            gone: suspends.gone.set(x, if (gone) suspends.gone.get(x) else 0),
            makings: suspends.makings.set(x, { ...k, state: "stored", record: suspends.revs + 1 }),
          },
          suspendEvent("makeStore", x, "stored")),
      },
    }
  }

  // The lease that the record names is written again unchanged, so that a take which read it before fails.
  action makeRewrite(x: str): bool = {
    val k = suspends.makings.get(x)
    all {
      k.state == "stored",
      names(suspends.records.get(x).form),
      if (leaseUnchanged(k.seen) and k.seen.holder == x) all {
        putSuspends({ ...suspends, makings: suspends.makings.set(x, { ...k, state: "rewritten" }) }, suspendEvent("makeRewrite", x, "rewritten")),
        commit({ ...now, lease: rewritten(lease), outcome: NO_OUTCOME }),
      } else endMaking(x, "conflict"),
    }
  }

  action makeComplete(x: str): bool = {
    val k = suspends.makings.get(x)
    val r = suspends.records.get(x)
    val written = k.state == "rewritten" or (k.state == "stored" and not(names(r.form)))
    all {
      written,
      if (r.rev != k.record or world.object.generation != k.seen.generation) endMaking(x, "conflict")
      else all {
        mayMake(x, r.form.id, k.seen),
        commitSuspends(
          {
            ...withRecordOf(suspends, x, { ...r, state: "complete", last: NO_FORM }),
            makings: suspends.makings.set(x, NO_MAKING), taking: suspends.taking.set(x, 0), unkept: suspends.unkept.exclude(Set(x)),
          },
          suspendEvent("makeComplete", x, "complete")),
      },
    }
  }

  // The making of x fails, and a later one begins again.
  action endMaking(x: str, answer: str): bool =
    commitSuspends({ ...suspends, makings: suspends.makings.set(x, NO_MAKING) }, suspendEvent("endMaking", x, answer))

  // --- The marks, the answer that none waits, and the presence.

  // The record stands complete for x's mark and says what the leases say.
  pure def answersNoneWaits(s: SuspendState, x: str, l: Lease): bool = {
    val m = s.marks.get(x)
    val r = s.records.get(x)
    all {
      m.state == "standing",
      m.visible,
      not(s.unscoped.contains(x)),
      r.state == "complete",
      r.form.id == m.id,
      r.form.roles == (if (l.holder == x) roleForm(m.id, l.pair).roles else Map()),
    }
  }
  action noneWaits(x: str): bool = all {
    replicas.serving,
    suspends.running.contains(x),
    suspends.answers.get(x) != suspends.marks.get(x).id,
    answersNoneWaits(suspends, x, lease),
    commitSuspends({ ...suspends, answers: suspends.answers.set(x, suspends.marks.get(x).id) }, suspendEvent("noneWaits", x, "none_waits")),
  }

  // The agent of x stops, on the answer that none waits or by a crash. Its presence still reads live.
  action stops(x: str): bool = {
    val relies = suspends.answers.get(x) != NO_MARK_ID and suspends.answers.get(x) == suspends.issued.get(x)
    all {
      suspends.running.contains(x),
      commitSuspends({ ...suspends, running: suspends.running.exclude(Set(x)), relies: if (relies) suspends.relies.union(Set(x)) else suspends.relies },
        suspendEvent("stops", x, if (relies) "suspended" else "crashed")),
    }
  }
  action expires(x: str): bool = all {
    suspends.live.contains(x),
    not(suspends.running.contains(x)),
    commitSuspends({ ...suspends, live: suspends.live.exclude(Set(x)) }, suspendEvent("expires", x, "expired")),
  }
  // A heartbeat of x, which claims nothing: its role has a holder, or the claim failed.
  action beats(x: str): bool = all {
    suspends.running.contains(x),
    suspends.beats.get(x) != servedGeneration,
    commitSuspends({ ...suspends, beats: suspends.beats.set(x, servedGeneration) }, suspendEvent("beats", x, "live")),
  }

  pure def unsuspended(s: SuspendState, x: str): SuspendState =
    { ...s, relies: s.relies.exclude(Set(x)), bereft: s.bereft.exclude(Set(x)), woken: s.woken.exclude(Set(x)), answers: s.answers.set(x, NO_MARK_ID) }
  action resumes(x: str): bool = all {
    not(suspends.running.contains(x)),
    commitOutside(x, {
      ...unsuspended(suspends, x), running: suspends.running.union(Set(x)), live: suspends.live.union(Set(x)), beats: suspends.beats.set(x, servedGeneration),
    }, suspendEvent("resumes", x, "live")),
  }

  // The owner of x sets its next mark: of a running agent, or again after its mark was lost. Under a new
  // binding generation it can use the same N.
  action setMark(x: str, rebound: bool, visible: bool): bool = {
    val before = suspends.issued.get(x)
    val id = if (rebound) { ...before, binding: before.binding + 1 } else { owner: "o1", binding: max2(before.binding, 1), n: before.n + 1 }
    all {
      suspends.marks.get(x).state != "standing",
      suspends.running.contains(x) or (before != NO_MARK_ID and absentFor(suspends.marks.get(x), before)),
      not(rebound) or before != NO_MARK_ID,
      id.n <= SUSPEND_LAST_N,
      id.binding <= 2,
      commitOutside(x, {
        ...suspends, marks: suspends.marks.set(x, { state: "standing", id: id, visible: visible }), issued: suspends.issued.set(x, id),
      }, suspendEvent("setMark", x, "standing")),
    }
  }
  // The owner writes the same mark again, whose visibility can have changed.
  action rewriteMark(x: str): bool = {
    val m = suspends.marks.get(x)
    all {
      m.state == "standing",
      commitOutside(x, { ...suspends, marks: suspends.marks.set(x, { ...m, visible: not(m.visible) }) }, suspendEvent("rewriteMark", x, "standing")),
    }
  }
  action endMark(x: str): bool = all {
    suspends.marks.get(x).state == "standing",
    commitOutside(x, { ...unsuspended(suspends, x), marks: suspends.marks.setBy(x, m => { ...m, state: "ended" }) }, suspendEvent("endMark", x, "ended")),
  }
  // The marks' bucket loses the mark of x or its end, and is empty or has the end of the mark before it.
  action loseMark(x: str, older: bool): bool = {
    val before = suspends.issued.get(x)
    all {
      endedFor(suspends.marks.get(x), before) or suspends.marks.get(x).state == "standing",
      not(older) or before.n > 1,
      commitOutside(x, {
        ...suspends, marks: suspends.marks.set(x, if (older) { state: "ended", id: { ...before, n: before.n - 1 }, visible: true } else NO_MARK),
      }, suspendEvent("loseMark", x, if (older) "older" else "absent")),
    }
  }
  // The records' bucket loses the record of x.
  action loseRecord(x: str): bool = all {
    suspends.records.get(x) != NO_RECORD,
    commitOutside(x, { ...suspends, records: suspends.records.set(x, NO_RECORD), unkept: suspends.unkept.union(Set(x)) }, suspendEvent("loseRecord", x, "absent")),
  }

  // 72 hours pass, in which passes read each mark as it is and gave each wake that was due, and the presence
  // of each stopped agent expired.
  action nextDay: bool = all {
    suspends.day < SUSPEND_LAST_DAY,
    suspends.owed == Set(),
    suspends.live == suspends.running,
    LEASE_SESSIONS.forall(x =>
      suspends.records.get(x) == NO_RECORD or (suspends.gone.get(x) > 0) == markGone(suspends, x)
    ),
    commitSuspends({ ...suspends, day: suspends.day + 1 }, suspendEvent("nextDay", "", "passed")),
  }

  // --- The minute pass.

  // The service takes a standing mark as one that the record r matches.
  pure def matchedBy(m: SuspendMark, r: SuspendRecord, scoped: bool, projectsRead: bool): bool = {
    val complete = if (r.state == "complete") r.form else if (r.state == "incomplete") r.last else NO_FORM
    all { m.visible, scoped, projectsRead, complete != NO_FORM, complete.id == m.id }
  }
  // The record's time is over: its mark ended for the record's N or a later one, or 72 hours passed since a
  // pass noted that the mark reads absent.
  pure def recordEnds(m: SuspendMark, r: SuspendRecord, day: int): str =
    if (r == NO_RECORD) ""
    else if (endedFor(m, r.form.id)) "ended"
    else if (absentFor(m, r.form.id) and r.noted > 0 and day > r.noted) "expired"
    else ""

  // The record of x ends, and with it what an answer of its time promised.
  pure def withoutRecord(s: SuspendState, x: str): SuspendState =
    { ...s, records: s.records.set(x, NO_RECORD), answers: s.answers.set(x, NO_MARK_ID), relies: s.relies.exclude(Set(x)) }

  // The pass over x wakes it, notes that its mark reads absent or takes that note out, or deletes its
  // record. projectsRead is false where no answer told the pass whether a project is public.
  action suspendPass(x: str, projectsRead: bool): bool = {
    val m = suspends.marks.get(x)
    val r = suspends.records.get(x)
    val ends = recordEnds(m, r, suspends.day)
    val absent = markGone(suspends, x)
    val noted = if (not(absent)) 0 else if (r.noted == 0) suspends.day else r.noted
    val gone = if (not(absent)) 0 else if (suspends.gone.get(x) == 0) suspends.day else suspends.gone.get(x)
    val wakes = not(suspends.live.contains(x)) and ends == "" and or {
      m.state == "standing" and not(matchedBy(m, r, not(suspends.unscoped.contains(x)), projectsRead)),
      absent and (r.state == "lost" or r.state == "complete" or r.last != NO_FORM),
    }
    val s = { ...suspends, gone: suspends.gone.set(x, gone), woken: if (wakes) suspends.woken.union(Set(x)) else suspends.woken }
    val kept = if (r == NO_RECORD or r.noted == noted) s else withRecordOf(s, x, { ...r, noted: noted })
    all {
      replicas.serving,
      commitSuspends(if (ends != "") withoutRecord(s, x) else kept, {
        ...suspendEvent("pass", x, if (ends != "") ends else if (wakes) (if (r.state == "lost") "wakes_lost" else "wakes") else "rests"),
        owed: suspends.owed.contains(x), matched: suspendMatchesAt(suspends, x, projectsRead), woke: wakes,
        late: goneForGood(suspends, x),
      }),
    }
  }

  // --- The loss of the leases and its recovery.

  action backUp: bool = all {
    replicas.serving,
    world.snapshot.lease != lease,
    putSuspends(suspends, suspendEvent("backUp", "", "copied")),
    commit({ ...now, world: { ...world, snapshot: { ...world.snapshot, lease: lease } }, outcome: NO_OUTCOME }),
  }

  // The bucket of the leases comes back from its backup, or empty. The operator's command advances the
  // generation object before a restored bucket is served. An empty one can be read under the generation
  // before.
  action loseLeases(restore: bool): bool = {
    val g = world.object.generation + 1
    val lost = { ...suspends, recovery: NOT_GIVEN, held: if (replicas.serving) lease.holder else suspends.held, served: servedGeneration }
    all {
      g <= SUSPEND_LAST_GENERATION,
      putSuspends(lost, suspendEvent("loseLeases", "", if (restore) "restored" else "empty")),
      commit({
        ...now,
        lease: if (restore) world.snapshot.lease else ABSENT_LEASE,
        world: if (restore) { ...world, object: { ...world.object, generation: g } } else world,
        replicas: { ...replicas, serving: false },
        outcome: NO_OUTCOME,
      }),
    }
  }

  // Who holds the role after the loss, by the records and the lease l that came back, at the pairs that the
  // stores held. A record that keeps the role gives it back unless l is newer. A role that is leaving, and
  // one that a newer lease gives a session whose complete record does not name it, becomes vacant.
  pure def givenAfterLoss(s: SuspendState, l: Lease): SuspendGiven = {
    val proving = LEASE_SESSIONS.filter(x => names(lastComplete(s.records.get(x))))
    val keeping = proving.filter(x => keepsRole(s.records.get(x)))
    val pairOf = proving.mapBy(x => entryOf(lastComplete(s.records.get(x))).pair)
    val newer = l.state == "active" and proving.forall(x => pairBelow(pairOf.get(x), l.pair))
    val keeper = keeping.fold("", (best, x) => if (best == "" or pairBelow(pairOf.get(best), pairOf.get(x))) x else best)
    val unnamed = l.holder != "" and wasComplete(s.records.get(l.holder)) and not(proving.contains(l.holder))
    if (newer and unnamed) { source: "vacant", holder: "", lost: Set(l.holder), proven: false }
    else if (newer) { source: "lease", holder: l.holder, lost: Set(), proven: l.holder != "" and wasComplete(s.records.get(l.holder)) }
    else if (keeper != "") { source: "record", holder: keeper, lost: Set(), proven: true }
    else if (proving != Set()) { source: "vacant", holder: "", lost: proving, proven: false }
    else { source: "absent", holder: "", lost: Set(), proven: false }
  }

  // The recovery writes the records before the lease: the pair of the lease that it gives, or lost. One that
  // begins again between the two then finds the same holder, where a vacant lease written first would count
  // as newer than the take's mark and leave the session unwoken.
  action recoverRecords: bool = {
    val g = if (world.object.generation > suspends.served) world.object.generation else world.object.generation + 1
    val given = givenAfterLoss(suspends, lease)
    val pair = { generation: g, count: 1 }
    val records = LEASE_SESSIONS.mapBy(x => {
      val r = suspends.records.get(x)
      if (given.lost.contains(x)) { ...r, state: "lost", freed: Set(LEASE_ROLE), rev: suspends.revs + 1 }
      else if (given.holder == x and r != NO_RECORD) { ...r, form: keptIn(r.form, pair), last: keptIn(r.last, pair), rev: suspends.revs + 1 }
      else r
    })
    all {
      not(replicas.serving),
      suspends.recovery == NOT_GIVEN,
      putSuspends({ ...suspends, records: records, revs: suspends.revs + 1, recovery: given }, suspendEvent("recoverRecords", "", given.source)),
      commit({ ...now, world: { ...world, object: { ...world.object, generation: g } }, outcome: NO_OUTCOME }),
    }
  }

  // The recovery gives the role its lease in the new generation, which then serves. A lease that came back
  // keeps everything but its holder and its pair.
  action recoverLease: bool = {
    val g = world.object.generation
    val given = suspends.recovery
    val held = suspends.held
    val relied = held != "" and suspends.relies.contains(held) and not(suspends.unkept.contains(held))
    val answered = held != "" and (suspends.relies.contains(held) or (suspends.answers.get(held) != NO_MARK_ID and suspends.answers.get(held) == suspends.issued.get(held)))
    val back = if (lease.state == "active") lease else recoveredLease(g)
    val l = {
      ...back, holder: given.holder, process: if (given.holder == "") "" else LEASE_PROCESS,
      pair: { generation: g, count: if (given.holder == "") 0 else 1 }, rev: 1,
    }
    val s = {
      ...suspends, recovery: NOT_GIVEN, unscoped: Set(), taking: LEASE_SESSIONS.mapBy(_ => 0),
      bereft: if (given.holder != "") Set() else if (answered) suspends.bereft.union(Set(held)) else suspends.bereft,
    }
    val e = {
      ...suspendEvent("recoverLease", "", if (given.source == "record" and lease.state == "absent") "record_alone" else given.source), given: given.holder, held: held, proven: given.proven, relied: relied,
      taken: held != "" and suspends.taking.get(held) == suspends.served,
    }
    val serving = { ...now, replicas: { ...replicas, serving: true }, outcome: NO_OUTCOME }
    all {
      given != NOT_GIVEN,
      putSuspends(s, e),
      if (given.source == "absent") commit(serving) else grant({ ...serving, lease: l }),
    }
  }

  action recoveryBeginsAgain: bool = all {
    suspends.recovery != NOT_GIVEN,
    commitSuspends({ ...suspends, recovery: NOT_GIVEN }, suspendEvent("recoveryBeginsAgain", "", "stopped")),
  }

  // Most steps are of s1, which most traces start suspended, and most takes are of s2. A take and a making
  // begin where none is under way, or now and then again, and only some of them stop in between.
  pure def suspendSession(pick: int): str = if (pick == 1) "s2" else "s1"

  action suspendTakeStep = {
    nondet pick = 1.to(4).oneOf()
    nondet chance = 1.to(4).oneOf()
    val who = if (pick <= 2) "s2" else if (pick == 3) "s1" else REAPER
    any {
      all { suspends.takes.get(who).state == "none", takeRead(who) },
      takeMark(who, chance > 1),
      takeCommit(who),
      all { chance == 1, takeStop(who) },
    }
  }

  action suspendMakeStep = {
    nondet pick = 1.to(4).oneOf()
    nondet chance = 1.to(4).oneOf()
    val x = suspendSession(pick)
    any {
      all { suspends.makings.get(x).state == "none" or chance == 1, makeRead(x) },
      makeStore(x),
      makeRewrite(x),
      makeComplete(x),
      noneWaits(x),
    }
  }

  // An agent stops soon after its answer, and its presence expires soon after it stopped.
  action suspendStopStep = {
    nondet pick = 1.to(4).oneOf()
    val x = suspendSession(pick)
    any { all { suspends.answers.get(x) != NO_MARK_ID, stops(x) }, expires(x) }
  }

  action suspendSessionStep = {
    nondet pick = 1.to(4).oneOf()
    nondet scoped = Set(true, false).oneOf()
    val x = suspendSession(pick)
    any { stops(x), beats(x), resumes(x), claimVacant(x), claimAgain(x, scoped) }
  }

  action suspendMarkStep = {
    nondet pick = 1.to(4).oneOf()
    nondet other = Set(true, false).oneOf()
    nondet visible = Set(true, false).oneOf()
    val x = suspendSession(pick)
    any { setMark(x, other, visible), rewriteMark(x), endMark(x), loseMark(x, other), loseRecord(x) }
  }

  action suspendPassStep = {
    nondet pick = 1.to(4).oneOf()
    nondet chance = 1.to(4).oneOf()
    suspendPass(suspendSession(pick), chance > 1)
  }

  action suspendLossStep = {
    nondet restore = Set(true, false).oneOf()
    any { loseLeases(restore), backUp }
  }

  // A trace holds 30 steps, and a take, a making and a recovery each need several in a row. So the steps
  // that end them come only in some turns.
  action suspendStep = {
    nondet turn = 1.to(6).oneOf()
    any {
      suspendTakeStep,
      suspendMakeStep,
      suspendStopStep,
      recoverLease,
      all { turn <= 2, recoverRecords },
      all { turn <= 3, suspendPassStep },
      all { turn == 3, any { nextDay, recoveryBeginsAgain } },
      all { turn == 4, suspendLossStep },
      all { turn == 5, suspendSessionStep },
      all { turn == 6, suspendMarkStep },
    }
  }

  // The safety properties of lease_suspend_state over this model's state.
  val suspendRoleHasOneHolder = suspendRoleHasOneHolderAt(suspends, now)
  val suspendRecoveryKeepsHolders = suspendRecoveryKeepsHoldersAt(suspends)
  val suspendUnmatchedIsWoken = suspendUnmatchedIsWokenAt(suspends)
  val suspendMatchedIsNotWoken = suspendMatchedIsNotWokenAt(suspends)
  val suspendGoneMarkWakesEnd = suspendGoneMarkWakesEndAt(suspends)

  // A record alone gave a suspended session its role back after a loss of the leases without a backup.
  observation suspendRecordGivesRoleBack = suspends.event.name == "recoverLease" and suspends.event.answer == "record_alone" and suspends.event.relied
  // A pass woke a session whose role the recovery had to free.
  observation suspendLostRoleIsWoken = suspends.event.name == "pass" and suspends.event.answer == "wakes_lost"
  // A pass deleted the record of a mark that had been absent for 72 hours.
  observation suspendAbsentMarkRecordEnds = suspends.event.name == "pass" and suspends.event.answer == "expired"
}
