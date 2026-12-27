// The suspend mark of a role's holder: its log and the reads replicas make of it, the claims, reaps
// and holder states that read it, a message's steps to stored, the owner's wakes and "none waits".
module lease_marks {
  import role_epoch.* from "./role_epoch"
  import lease_log.* from "./lease_log"
  import lease_replica.* from "./lease_replica"
  import lease_claims.* from "./lease_claims"
  import lease_receipts.* from "./lease_receipts"
  import lease_mark_log.* from "./lease_mark_log"
  import lease_expiry.* from "./lease_expiry"
  import lease_retention.* from "./lease_retention"
  def marks: Marks = replicas.marks
  pure def markClear(m: SuspendMark): bool = Set("ended", "absent").contains(m.state)
  pure def markReadable(l: MarksLog): bool = l.present and l.reconciled and not(l.barrier) and not(l.held) and l.cause == ""
  pure def cachedFence(m: Marks, r: int): int = if (m.fenceIDs.get(r) == m.log.identity) m.fences.get(r) else 0
  pure def readMarks(m: Marks, r: int, mode: str): MarkRead = {
    val v = m.views.get(r)
    val old = cachedFence(m, r)
    val fencing = mode == "fresh" or old == 0
    val landed = fencing and m.log.present and not(m.log.full)
    val fence = if (landed) m.log.seq + 1 else if (fencing) 0 else old
    val upTo = if (v.kind == "leader" or v.kind == "snapshot") m.log.seq + (if (landed) 1 else 0) else v.seq
    val record = if (v.kind == "leader") m.log.record else if (v.kind == "snapshot") NO_SUSPEND else v.record
    val current = v.kind == "leader" or v.kind == "snapshot" or v.identity == m.log.identity
    val accepted = markReadable(m.log) and current and fence > 0 and upTo >= fence
    val omitted = record.state == "absent"
    val confirmed = omitted and mode != "withhold" and m.log.record.state == "absent"
    {
      taken: true, mode: mode, fence: fence, landed: landed, upTo: upTo,
      state: if (not(accepted)) "unknown" else if (omitted) (if (confirmed) "absent" else "unknown") else record.state,
      record: record,
    }
  }
  pure def decisionMarkRead(m: Marks, r: int): MarkRead = readMarks(m, r, "fresh")
  pure def afterMarkRead(m: Marks, r: int, e: MarkRead): Marks = {
    val invalid = m.log.barrier or m.fenceIDs.get(r) != m.log.identity
    {
      ...m, log: { ...m.log, seq: m.log.seq + (if (e.landed) 1 else 0) },
      fences: m.fences.set(r, if (m.log.barrier) 0 else if (e.landed) e.fence else if (invalid) 0 else m.fences.get(r)),
      fenceIDs: m.fenceIDs.set(r, m.log.identity),
    }
  }
  def markEvent(kind: str, result: str, r: int, e: MarkRead): MarkEvent = {
    ...NO_MARK_EVENT, kind: kind, result: result, replica: r, read: e, owner: marks.log.owner,
    holder: lease.holder, process: lease.process, pair: lease.pair, revision: lease.rev, presence: marks.presence,
  }
  action markCommit(m: Marks, n: Now, raisesPair: bool): bool = {
    val stepped = { ...n, replicas: { ...n.replicas, marks: { ...m, witness: [], phase: if (marks.phase < 24) marks.phase + 1 else marks.phase } } }
    if (raisesPair) grant(stepped) else commit(stepped)
  }
  action markOnly(m: Marks, name: str, result: str): bool = markCommit(m, { ...now, outcome: outcomeOf(name, result, lease) }, false)

  pure def waitingMail(m: Marks, l: Lease, scope: Set[str]): Set[int] = m.mail.keys().filter(pub => {
    val mail = m.mail.get(pub)
    val pr = l.projects.get(mail.project)
    all { l.holder == "s1", scope.contains(mail.project), mail.stage == "stored", mail.seq > max2(pr.handled, pr.floor), mail.seq > 0 }
  })
  pure def indexedMail(m: Marks, l: Lease, scope: Set[str]): Set[int] = m.mail.keys().filter(pub => {
    val mail = m.mail.get(pub)
    val pr = l.projects.get(mail.project)
    all { l.holder == "s1", scope.contains(mail.project), Set("indexed", "stored").contains(mail.stage), mail.seq > max2(pr.handled, pr.floor), mail.seq > 0 }
  })
  pure def obligation(pub: int, mark: SuspendMark): MarkObligation = { pub: pub, binding: mark.binding, n: mark.n }
  pure def work(kind: str, pub: int, mark: SuspendMark): MarkWork = { kind: kind, pub: pub, binding: mark.binding, n: mark.n }
  pure def woke(m: Marks, o: MarkObligation): bool = m.wakes.exists(w => w.pub == o.pub and w.binding == o.binding and w.n == o.n)
  pure def wakeMail(m: Marks, pub: int, mark: SuspendMark): Marks = {
    val id = obligation(pub, mark)
    val scope = mark.projects
    val duplicate = woke(m, id)
    val wake = { pub: pub, binding: mark.binding, n: mark.n, project: m.mail.get(pub).project, revision: 0 }
    if (not(scope.contains(m.mail.get(pub).project)) or duplicate) m
    else { ...m, wakes: m.wakes.union(Set(wake)), settled: m.settled.union(Set(work("wake", pub, mark))) }
  }
  pure def wakeWaiting(m: Marks, l: Lease, mark: SuspendMark): Marks =
    waitingMail(m, l, PROJECTS).fold(m, (woken, pub) => wakeMail(woken, pub, mark))
  pure def excuseMark(m: Marks, mark: SuspendMark): Marks = {
    ...m, excused: m.excused.union(m.obligations.filter(o => o.binding == mark.binding and o.n == mark.n)),
  }

  action applySuspend(binding: int, n: int, projects: Set[str]): bool = {
    val record = { binding: binding, n: n, state: "standing", projects: projects, applied: marks.phase + 1 }
    all {
      not(marks.log.full), marks.log.present,
      markOnly({ ...marks, previous: marks.log.owner, obligations: marks.obligations.union(waitingMail(marks, lease, projects).map(pub => obligation(pub, record))), log: { ...marks.log, seq: marks.log.seq + 1, owner: record, record: record }, last: markEvent("markApply", "applied", 0, NO_MARK_READ) }, "markApply", "applied"),
    }
  }
  action rewriteSuspend: bool = all {
    marks.log.record.state == "standing", not(marks.log.full),
    markOnly({ ...marks, log: { ...marks.log, seq: marks.log.seq + 1 }, last: markEvent("markRewrite", "rewritten", 0, NO_MARK_READ) }, "markRewrite", "rewritten"),
  }
  action endSuspend(binding: int, n: int): bool = {
    val ends = marks.log.owner.binding == binding and marks.log.owner.n == n
    val ended = { ...marks.log.owner, state: "ended" }
    val excused = if (ends) excuseMark(marks, marks.log.owner) else marks
    all {
      not(marks.log.full),
      markOnly({ ...excused, log: { ...marks.log, seq: marks.log.seq + 1, owner: if (ends) ended else marks.log.owner, record: if (ends) ended else marks.log.record }, last: markEvent("markEnd", if (ends) "ended" else "other_binding", 0, NO_MARK_READ) }, "markEnd", if (ends) "ended" else "other_binding"),
    }
  }
  action removeSuspend: bool = {
    val excused = excuseMark(marks, marks.log.owner)
    markOnly({ ...excused, log: { ...marks.log, seq: marks.log.seq + 1, owner: NO_SUSPEND, record: NO_SUSPEND }, last: markEvent("markAbsent", "absent", 0, NO_MARK_READ) }, "markAbsent", "absent")
  }
  action markPresence(age: str): bool = markOnly({ ...marks, presence: age, last: markEvent("markPresence", age, 0, NO_MARK_READ) }, "markPresence", age)
  action freezeMarkView(r: int, kind: str): bool = {
    val view = { kind: kind, identity: marks.log.identity, seq: marks.log.seq, record: marks.log.record, leaseSeq: bucket.seq, indexed: indexedMail(marks, lease, PROJECTS) }
    markOnly({ ...marks, views: marks.views.set(r, view), last: markEvent("markView", kind, r, NO_MARK_READ) }, "markView", kind)
  }
  action catchUpMarkView(r: int): bool = all {
    marks.views.get(r).kind != "leader",
    markOnly({ ...marks, views: marks.views.setBy(r, v => { ...v, kind: "leader" }), last: markEvent("markCatchUp", "leader", r, NO_MARK_READ) }, "markCatchUp", "leader"),
  }
  action readSuspend(r: int, mode: str): bool = {
    val e = readMarks(marks, r, mode)
    val read = afterMarkRead(marks, r, e)
    markOnly({ ...read, last: markEvent("markRead", e.state, r, e) }, "markRead", e.state)
  }

  action markAdmit(project: str): bool = {
    val pub = bucket.pubs + 1
    val mail = { project: project, stage: "admitted", seq: 0, admitted: marks.log.record, storedAt: 0, wakePending: false, answerEnded: false, ignored: false }
    all {
      pub <= 2,
      markCommit({ ...marks, mail: marks.mail.put(pub, mail), last: { ...markEvent("markAdmit", "admitted", 0, NO_MARK_READ), pub: pub, project: project } }, {
        ...now, bucket: { ...bucket, seq: bucket.seq + 1, pubs: pub, records: bucket.records.put(pub, openRecord(project, 0, mailbox.history)) },
        outcome: { ...outcomeOf("markAdmit", "admitted", lease), pub: pub, project: project },
      }, false),
    }
  }
  action markCopy(pub: int): bool = {
    val mail = marks.mail.get(pub)
    val seq = mailbox.tail + 1
    all {
      mail.stage == "admitted",
      markCommit({ ...marks, mail: marks.mail.set(pub, { ...mail, stage: "copied", seq: seq }), last: { ...markEvent("markCopy", "copied", 0, NO_MARK_READ), pub: pub, project: mail.project } }, {
        ...now, mailbox: { ...mailbox, tail: seq, entries: mailbox.entries.put(seq, storedCopy(mail.project, pub, mailbox.history)) },
        bucket: { ...bucket, records: bucket.records.setBy(pub, record => { ...record, seq: seq, original: { seq: seq, history: mailbox.history } }) },
        outcome: { ...outcomeOf("markCopy", "copied", lease), pub: pub, project: mail.project, seq: seq },
      }, false),
    }
  }
  action markIndex(pub: int): bool = {
    val mail = marks.mail.get(pub)
    all {
      mail.stage == "copied",
      markCommit({ ...marks, mail: marks.mail.set(pub, { ...mail, stage: "indexed" }), last: { ...markEvent("markIndex", "indexed", 0, NO_MARK_READ), pub: pub, project: mail.project } }, {
        ...now, mailbox: { ...mailbox, entries: mailbox.entries.setBy(mail.seq, entry => { ...entry, indexed: true }) }, bucket: { ...bucket, seq: bucket.seq + 1 },
        outcome: { ...outcomeOf("markIndex", "indexed", lease), pub: pub, project: mail.project, seq: mail.seq },
      }, false),
    }
  }
  action markStored(pub: int, r: int): bool = {
    val mail = marks.mail.get(pub)
    val e = readMarks(marks, r, "withhold")
    val read = afterMarkRead(marks, r, e)
    val current = { ...mail, stage: "stored", storedAt: marks.phase + 1 }
    val owed = lease.holder == "s1" and marks.log.owner.state == "standing" and marks.log.owner.projects.contains(mail.project)
    val stored = { ...read, mail: read.mail.set(pub, current), obligations: read.obligations.union(if (owed) Set(obligation(pub, marks.log.owner)) else Set()) }
    val wakeMark = if (e.state == "standing") e.record else NO_SUSPEND
    val wake = if (lease.holder == "s1" and wakeMark.state == "standing") wakeMail(stored, pub, wakeMark) else stored
    val written = if (owed and not(woke(wake, obligation(pub, marks.log.owner)))) { ...wake, withheld: wake.withheld.union(Set(work("wake", pub, marks.log.owner))) } else wake
    all {
      mail.stage == "indexed",
      markCommit({ ...written, last: { ...markEvent("markStored", "stored", r, e), pub: pub, project: mail.project, storeMark: if (e.taken) (if (e.state == "standing") e.record else NO_SUSPEND) else marks.log.record } }, {
        ...now, bucket: { ...bucket, seq: bucket.seq + 1, records: bucket.records.setBy(pub, record => { ...record, answered: true }) },
        ledger: { ...ledger, answers: ledger.answers.put(pub, { seq: mail.seq, history: mailbox.history, generation: lease.pair.generation, project: mail.project }) },
        outcome: { ...outcomeOf("markStored", "stored", lease), pub: pub, seq: mail.seq, project: mail.project },
      }, false),
    }
  }

  action noneWaits(r: int): bool = {
    val e = readMarks(marks, 0, "withhold")
    val read = afterMarkRead(marks, 0, e)
    val v = marks.views.get(r)
    val fence = bucket.seq + 1
    val upTo = if (v.kind == "leader" or v.kind == "snapshot") fence else v.leaseSeq
    val accepted = upTo >= fence and v.kind != "snapshot"
    val visible = if (v.kind == "leader") indexedMail(marks, lease, marks.log.owner.projects) else v.indexed.filter(pub => marks.log.owner.projects.contains(marks.mail.get(pub).project))
    val answer = e.state == "standing" and accepted and visible == Set()
    val pending = work("answer", 0, marks.log.owner)
    val waiting = if (e.state == "standing" and accepted) waitingMail(marks, lease, e.record.projects) else Set()
    val woken = if (waiting != Set()) wakeWaiting(read, lease, e.record) else read
    val recorded = if (answer or waiting != Set()) { ...woken, settled: woken.settled.union(Set(pending)) }
      else { ...woken, withheld: woken.withheld.union(Set(pending)) }
    val before = waitingMail(marks, lease, marks.log.owner.projects)
    markCommit({ ...recorded, last: { ...markEvent("noneWaits", if (answer) "none" else "withheld", 0, e), fence: fence, upTo: upTo, fresh: fence > bucket.seq, preMark: before.filter(pub => marks.mail.get(pub).storedAt < marks.log.owner.applied) } }, {
      ...now, bucket: { ...bucket, seq: fence }, outcome: outcomeOf("noneWaits", if (answer) "none" else "withheld", lease),
    }, false)
  }

  pure def presenceLive(age: str): bool = Set("299", "300").contains(age)
  pure def presenceFresh(age: str): bool = age == "299"
  pure def reapDue(l: Lease, age: str): bool = Set("missing", "gone").contains(age) or (l.marked and not(presenceFresh(age)))
  pure def roleMark(e: MarkRead): str = e.state
  pure def softAnswer(l: Lease, who: str, process: str, mode: str, age: str, e: MarkRead): str =
    if (l.holder == "" or mode == "hard") "granted"
    else if (l.holder == who and l.process == process) "granted"
    else if (l.holder == who) (if (presenceFresh(age)) "held" else "granted")
    else if (presenceLive(age)) "held"
    else if (roleMark(e) == "standing") "held"
    else if (not(Set("ended", "absent").contains(roleMark(e)))) "unavailable"
    else "granted"
  action markClaim(who: str, process: str, mode: str, r: int): bool = {
    val needs = lease.holder != "" and lease.holder != who and mode == "soft" and not(presenceLive(marks.presence))
    val e = if (needs) decisionMarkRead(marks, r) else NO_MARK_READ
    val read = if (needs) afterMarkRead(marks, r, e) else marks
    val answer = softAnswer(lease, who, process, mode, marks.presence, e)
    val changes = answer == "granted" and (lease.holder != who or lease.process != process)
    val nextLease = if (changes) { ...changedHolder(lease, who), process: process } else lease
    val ready = needs and e.landed and e.state != "unknown" and markClear(marks.log.owner)
    val hard = mode == "hard" and who != lease.holder
    val claimedMarks = {
      ...read, pendingSoft: needs and answer == "unavailable", failedSoft: marks.failedSoft or (needs and answer == "unavailable"),
      softReady: marks.softReady or ready, softDone: marks.softDone or (ready and answer == "granted"),
      excused: if (hard) marks.excused.union(marks.obligations) else marks.excused,
      last: { ...markEvent("markClaim", answer, r, e), who: who, requestedProcess: process, mode: mode },
    }
    markCommit(claimedMarks, { ...now, lease: nextLease, bucket: { ...bucket, seq: bucket.seq + (if (changes) 1 else 0) }, outcome: { ...outcomeOf("markClaim", answer, lease), who: who } }, changes)
  }
  action markReap(r: int): bool = {
    val due = lease.holder != "" and reapDue(lease, marks.presence)
    val e = if (due) decisionMarkRead(marks, r) else NO_MARK_READ
    val read = if (due) afterMarkRead(marks, r, e) else marks
    val answer = if (not(due) or roleMark(e) == "standing") "kept" else if (Set("ended", "absent").contains(roleMark(e))) "released" else "withheld"
    val nextLease = if (answer == "released") released(lease) else lease
    markCommit({ ...read, last: markEvent("markReap", answer, r, e) }, { ...now, lease: nextLease, outcome: outcomeOf("markReap", answer, lease) }, answer == "released")
  }
  action markGone(r: int): bool = {
    val e = readMarks(marks, r, "fresh")
    val answer = if (lease.holder == "") "vacant" else if (presenceLive(marks.presence)) "live" else if (Set("missing", "gone").contains(marks.presence) and Set("ended", "absent").contains(e.state)) "gone" else "unresponsive"
    markOnly({ ...afterMarkRead(marks, r, e), last: markEvent("markGone", answer, r, e) }, "markGone", answer)
  }
  action markRelease: bool = {
    val vacated = released(lease)
    markCommit({ ...marks, last: markEvent("markRelease", "released", 0, NO_MARK_READ) }, { ...now, lease: vacated, outcome: { ...outcomeOf("markRelease", "released", lease), who: lease.holder } }, true)
  }
  action markHandBack: bool = markCommit({ ...marks, last: markEvent("markHandBack", "marked", 0, NO_MARK_READ) }, {
    ...now, lease: { ...lease, marked: true, rev: lease.rev + (if (lease.marked) 0 else 1) }, outcome: outcomeOf("markHandBack", "marked", lease),
  }, false)
  action markHandle(pub: int): bool = {
    val mail = marks.mail.get(pub)
    val answer = receiptAnswer(lease, mailbox, bucket, lease.holder, lease.pair, mail.seq)
    val moved = answer.reason == "moved"
    val handled = { ...marks, excused: marks.excused.union(marks.obligations.filter(o => o.pub == pub)), last: { ...markEvent("markHandle", answer.result, 0, NO_MARK_READ), pub: pub, project: mail.project } }
    markCommit(handled, {
      ...now, lease: answer.lease, bucket: if (moved) recordDecided(bucket, pub, "handled") else bucket,
      ledger: if (moved) decide(ledger, pub, mail.project, "handled", "", 0) else ledger,
      outcome: { ...outcomeOf("markHandle", answer.result, lease), who: lease.holder, pair: lease.pair, project: mail.project, pub: pub, seq: mail.seq },
    }, false)
  }

  action markFull(full: bool): bool = markOnly({ ...marks, log: { ...marks.log, full: full }, last: markEvent("markFull", if (full) "full" else "room", 0, NO_MARK_READ) }, "markFull", if (full) "full" else "room")
  action markCause(cause: str): bool = {
    val missing = cause == "missing"
    val barrier = cause == "barrier"
    val held = cause == "held"
    val reconcile = cause == "reconcile"
    markOnly({ ...marks, log: { ...marks.log, present: not(missing), barrier: barrier, held: held, reconciled: not(reconcile), cause: if (Set("missing", "barrier", "held", "reconcile").contains(cause)) "" else cause }, last: markEvent("markCause", cause, 0, NO_MARK_READ) }, "markCause", cause)
  }
  action markRepairDelete: bool = all {
    marks.log.repair == 0,
    markOnly({ ...marks, log: { ...marks.log, present: false, reconciled: false, repair: 1 }, last: markEvent("markRepairDelete", "missing", 0, NO_MARK_READ) }, "markRepairDelete", "missing"),
  }
  action markRepairRestore: bool = all {
    marks.log.repair == 1,
    markOnly({ ...marks, log: { ...marks.log, present: true, identity: marks.log.identity + 1, seq: 1, record: NO_SUSPEND, reconciled: false, repair: 2 }, last: markEvent("markRepairRestore", "restored", 0, NO_MARK_READ) }, "markRepairRestore", "restored"),
  }
  action ownerWriteback: bool = all {
    marks.log.repair == 2,
    markOnly({ ...marks, log: { ...marks.log, seq: marks.log.seq + 1, record: marks.log.owner, repair: 3 }, last: markEvent("markWriteback", "written", 0, NO_MARK_READ) }, "markWriteback", "written"),
  }
  action endMarkUnreadability: bool = all {
    marks.log.repair == 0 or marks.log.repair == 3,
    not(markReadable(marks.log)) or marks.log.full,
    markOnly({ ...marks, log: { ...marks.log, present: true, barrier: false, held: false, full: false, reconciled: true, cause: "" }, last: markEvent("markReadable", "readable", 0, NO_MARK_READ) }, "markReadable", "readable"),
  }

  pure def passWork(m: Marks, l: Lease): Marks = {
    val standing = m.log.record.state == "standing"
    val mark = m.log.record
    val visible = waitingMail(m, l, mark.projects).filter(pub => not(m.mail.get(pub).ignored))
    val given = if (standing) visible.fold(m, (woken, pub) => wakeMail(woken, pub, mark)) else m
    val ended = m.withheld.filter(w => not(standing) or w.binding != mark.binding or w.n != mark.n or (w.kind == "answer" and visible != Set()) or (w.kind == "wake" and not(visible.contains(w.pub))))
    val answers = if (standing and visible == Set()) m.withheld.filter(w => w.kind == "answer" and w.binding == mark.binding and w.n == mark.n) else Set()
    { ...given, settled: given.settled.union(ended).union(answers) }
  }
  pure def passState(n: Now, step: str, p: str, pub: int): PassWitness = {
    step: step, project: p, pub: pub,
    lease: n.lease, bucket: n.bucket, mailbox: n.mailbox, world: n.world, ledger: n.ledger,
    outcome: n.outcome, forward: n.forward,
    serving: n.replicas.serving, recovering: n.replicas.recovering, scanTarget: n.replicas.scan.target,
    wakes: n.replicas.marks.wakes,
  }
  type MinuteRun = { current: Now, witness: List[PassWitness] }
  pure def passWrite(acc: MinuteRun, updated: Now): MinuteRun = {
    current: updated,
    witness: acc.witness.append(passState(updated, updated.outcome.name, updated.outcome.project, updated.outcome.pub)),
  }
  pure def passHeld(start: Now, pub: int): bool =
    not(start.bucket.records.keys().contains(pub)) or accepting(start.bucket, pub) or
      (start.replicas.marks.mail.keys().contains(pub) and start.replicas.marks.mail.get(pub).wakePending)
  pure def passPendingProject(acc: MinuteRun, start: Now, p: str): MinuteRun = {
    val n = acc.current
    val sl = n.lease.projects.get(p).slot
    if (sl.kind == "") acc else {
      val marked = if (markerDue(n, p)) {
        val updated = markerStored(n, p)
        if (markerFound(n, sl)) { ...acc, current: updated } else passWrite(acc, updated)
      } else acc
      val told = if (not(passHeld(start, sl.pub)) and noticeDue(marked.current, p)) {
        val updated = noticeStored(marked.current, p)
        if (marked.current.mailbox.notices.exists(x => x.pub == sl.pub and x.nonce == sl.nonce)) { ...marked, current: updated }
        else passWrite(marked, updated)
      } else marked
      if (not(passHeld(start, sl.pub)) and clearDue(told.current, p)) passWrite(told, slotCleared(told.current, p)) else told
    }
  }
  pure def passAdmission(acc: MinuteRun, start: Now, pub: int): MinuteRun = {
    val n = acc.current
    val listed = start.bucket.records.get(pub)
    val mail = start.replicas.marks.mail.get(pub)
    if (listed.ended and mail.answerEnded and not(mail.wakePending) and n.bucket.records.keys().contains(pub) and purgeDue(n, pub))
      passWrite(acc, admissionPurged(n, pub))
    else acc
  }
  pure def minuteRun(start: Now, m: Marks, leader: bool): MinuteRun = {
    val empty = { ...start.replicas.marks, witness: [] }
    val n = { ...start, replicas: { ...start.replicas, marks: empty } }
    val initial: MinuteRun = {
      current: n,
      witness: [passState({ ...n, outcome: outcomeOf("passStart", "listed", n.lease) }, "passStart", "", 0)],
    }
    val owner = range(1, start.bucket.pubs + 1).foldl(initial, (acc, pub) => {
      val added = m.wakes.filter(w => w.pub == pub).exclude(start.replicas.marks.wakes)
      if (added == Set()) acc else {
        val current = acc.current
        val updated = {
          ...current, outcome: { ...outcomeOf("ownerWake", "stored", current.lease), pub: pub },
          replicas: { ...current.replicas, marks: { ...current.replicas.marks, wakes: current.replicas.marks.wakes.union(added) } },
        }
        passWrite(acc, updated)
      }
    })
    val drained = if (leader) ["a", "b"].foldl(owner, (acc, p) => passPendingProject(acc, start, p)) else owner
    if (leader) range(1, start.bucket.pubs + 1).foldl(drained, (acc, pub) =>
      if (start.bucket.records.keys().contains(pub) and start.replicas.marks.mail.keys().contains(pub)) passAdmission(acc, start, pub) else acc)
    else drained
  }
  def minuteBaselineSafe(w: PassWitness): bool = {
    val l = w.lease
    val b = w.bucket
    val m = w.mailbox
    val g = w.ledger
    val o = w.outcome
    val f = w.forward
    val live = liveDecisions(g)
    def state(p: str): Project = l.projects.get(p)
    def owed(pub: int): bool = b.records.keys().contains(pub) and b.records.get(pub).owed
    def attempts(pub: int): Set[Attempt] = w.world.attempts.keys().map(x => w.world.attempts.get(x)).filter(a => a.pub == pub)
    val receipts = Set("receipt", "staleReceipt", "completeAttempt", "cancelReceipt", "scanPage")
    all {
      g.pairs.indices().forall(i => i == 0 or pairBelow(g.pairs[i - 1], g.pairs[i])),
      (w.serving and l.state == "active" and g.pairs.length() > 0) implies l.pair == g.pairs[g.pairs.length() - 1],
      l.state == "active" implies pairBelow(legacyPair(lastGiven(given.get(LEASE_ROLE))), l.pair),
      not(l.state == "active" and w.world.listener == "open"),
      (receipts.contains(o.name) and o.after > o.before) implies (o.who == o.holder and o.pair == o.leasePair),
      (receipts.contains(o.name) and o.after > o.before) implies (SEES.keys().contains(o.who) and SEES.get(o.who).contains(o.project)),
      live.forall(d => live.forall(e => e.pub != d.pub or e == d)),
      live.forall(d => Set("expired", "lost", "refused").contains(d.kind) implies (
        m.notices.exists(n => n.pub == d.pub and n.nonce == d.nonce) or
        PROJECTS.exists(p => state(p).slot.pub == d.pub and state(p).slot.nonce == d.nonce) or owed(d.pub))),
      b.records.keys().forall(pub => {
        val told = noticesOf(m, pub, b.records.get(pub).original)
        told.size() <= 1 and live.forall(d => d.pub != pub or told.forall(n => n.reason == d.kind))
      }),
      w.serving implies g.answered.forall(write => b.generations.keys().contains(b.stamp.gen) and b.generations.get(b.stamp.gen).writes.contains(write)),
      (o.name == "attemptWrite" and o.result == "current") implies o.generation == w.world.object.generation,
      w.serving implies all {
        b.stamp.kind == "serving", b.generations.keys().contains(b.stamp.gen),
        b.generations.get(b.stamp.gen).complete,
        b.generations.get(b.stamp.gen).lease or not(b.generations.keys().exists(k => k < b.stamp.gen and b.generations.get(k).lease)),
      },
      PROJECTS.forall(p => dataOf(m, p).forall(s => s <= state(p).handled implies decidedPub(g, m.entries.get(s).pub))),
      PROJECTS.forall(p => dataOf(m, p).forall(s => s <= state(p).floor implies decidedPub(g, m.entries.get(s).pub))),
      o.after > o.before implies receipts.union(Set("refusalMove")).contains(o.name),
      w.recovering or live.forall(d => not(Set("expired", "lost").contains(d.kind)) or {
        val held = m.entries.keys().filter(s => m.entries.get(s).pub == d.pub and m.entries.get(s).project == d.project)
        val pr = state(d.project)
        val needed = pr.slot.pub != d.pub and not(owed(d.pub)) and held.exists(s => s > pr.handled)
        needed implies held.exists(s => (m.entries.get(s).present and m.entries.get(s).kind != "data") or covers(pr.range, s))
      }),
      PROJECTS.forall(p => dataOf(m, p).forall(s => (s > state(p).handled and not(covers(state(p).range, s))) implies m.entries.get(s).present)),
      m.entries.keys().forall(s => Set("bound", "loss").contains(m.entries.get(s).kind) implies m.entries.get(s).gapSeq == s),
      live.forall(d => not(Set("expired", "lost").contains(d.kind)) or seqOf(m, d.pub) > 0 or
        (b.records.keys().contains(d.pub) and b.records.get(d.pub).origin == "old_record") or
        (b.records.keys().contains(d.pub) and b.records.get(d.pub).seq <= state(d.project).handled) or
        m.entries.keys().forall(s => not(isData(m, s)) or m.entries.get(s).project != d.project or s <= m.base or
          m.entries.keys().exists(t => t < s and m.entries.get(t).kind != "data" and m.entries.get(t).pub == d.pub))),
      not(o.name == "deliver" and o.result == "data" and o.decided),
      w.recovering or m.entries.keys().forall(s => not(isData(m, s)) or not(m.entries.get(s).present) or b.records.keys().contains(m.entries.get(s).pub) or decidedPub(g, m.entries.get(s).pub)),
      PROJECTS.forall(p => {
        val desc = state(p).range
        not(desc.through > 0 and w.world.host.ranges.contains(desc.identity)) or
          1.to(MAX_SEQ).forall(s => not(covers(desc, s)) or w.world.host.ranges.exists(r => r.from < s and s <= r.through))
      }),
      m.entries.keys().forall(s => {
        val e = m.entries.get(s)
        e.age < 3 or not(e.present) or covers(state(e.project).range, s)
      }),
      if (w.scanTarget > 0) g.pages < g.span else g.pages <= g.span,
      (Set("publish", "publishDuplicate", "writeIndex", "retrySend").contains(o.name) and o.result == "stored") implies all {
        decidedPub(g, o.pub) or (hasEntry(m, o.seq) and m.entries.get(o.seq).kind != "marker" and m.entries.get(o.seq).pub == o.pub),
        o.generation == l.pair.generation,
      },
      live.forall(d => d.kind != "refused" or seqOf(m, d.pub) == 0 or seqOf(m, d.pub) > state(d.project).handled or m.deadLetters.exists(x => x.pub == d.pub)),
      live.forall(d => d.kind != "refused" or not(live.exists(e => e.pub == d.pub and e.kind == "handled"))),
      (Set("inputClaim", "replayClaim").contains(o.name) and o.result == "authorized") implies not(o.covered),
      live.forall(d => d.readState != "unread" or (attempts(d.pub).forall(a => a.state == "ended") and not(w.world.exposed.contains(seqOf(m, d.pub))))),
      w.world.attempts.keys().forall(x => {
        val a = w.world.attempts.get(x)
        val pr = state(a.project)
        val bound = if (pr.owner.attempt == x) max2(pr.exposed, pr.uncertain) else pr.uncertain
        a.state == "ended" or a.seq <= pr.handled or a.seq <= bound or recordUncertain(b, a.pub)
      }),
      live.forall(d => d.kind != "cancelled" or attempts(d.pub).forall(a => a.state == "ended")),
      live.forall(d => d.kind != "cancelled" or attempts(d.pub).forall(a => a.state != "admitted")),
      (o.name == "inputClaim" and o.valid) implies o.result == "authorized",
      m.notices.forall(n => g.decisions.exists(d => d.pub == n.pub and d.nonce == n.nonce and d.readState == n.readState)),
      l.state != "active" implies (l.holder == "" and l.pair == NO_PAIR),
      f.count == f.sends.keys().filter(pub => f.sends.get(pub).form == "legacy" and f.sends.get(pub).state == "accepting").size(),
      f.barrier == maxOf(f.observed.filter(x => f.sends.get(x.pub).form == "legacy" and f.sends.get(x.pub).state == "stored").map(x => x.at)),
    }
  }
  val minutePassSafety = all {
    minuteBaselineSafe(passState(now, "endpoint", "", 0)),
    marks.witness.indices().forall(i =>
      marks.witness[i].world.object.generation == world.object.generation and minuteBaselineSafe(marks.witness[i])),
  }
  action minutePass(r: int): bool = {
    val canRead = markReadable(marks.log) and marks.views.get(r).kind == "leader"
    val minuteMarks = if (canRead) passWork(marks, lease) else marks
    val minute = minuteRun(now, minuteMarks, marks.views.get(r).kind == "leader")
    val result = if (canRead) "readable" else "withheld"
    commit({
      ...minute.current, outcome: outcomeOf("markMinute", result, lease),
      replicas: { ...minute.current.replicas, marks: {
        ...minuteMarks, witness: minute.witness,
        last: markEvent("markMinute", result, r, NO_MARK_READ),
        phase: if (marks.phase < 24) marks.phase + 1 else marks.phase,
      } },
    })
  }
  action retrySoftClaim(r: int): bool = all {
    marks.pendingSoft, not(marks.retriedSoft), not(marks.log.full), markReadable(marks.log), marks.views.get(r).kind == "leader",
    val e = decisionMarkRead(marks, r)
    val read = afterMarkRead(marks, r, e)
    val answer = softAnswer(lease, "s2", "p1", "soft", marks.presence, e)
    val changes = answer == "granted" and lease.holder != "s2"
    val ready = e.landed and Set("ended", "absent").contains(e.state) and markClear(marks.log.owner)
    val nextLease = if (changes) changedHolder(lease, "s2") else lease
    markCommit({ ...read, pendingSoft: answer == "unavailable", retriedSoft: true, softReady: marks.softReady or ready, softDone: marks.softDone or (ready and answer == "granted"), last: { ...markEvent("markClaim", answer, r, e), who: "s2", requestedProcess: "p1", mode: "soft" } }, {
      ...now, lease: nextLease, outcome: { ...outcomeOf("markClaim", answer, lease), who: "s2" },
    }, changes),
  }
}
