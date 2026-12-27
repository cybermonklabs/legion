// Sends that store a role copy, and handled receipts that validate the holder, its pair and its
// token's project, then the leader-stored prefix, and move one project's handled position by one
// lease compare-and-set.
module lease_receipts {
  import role_epoch.* from "./role_epoch"
  import lease_log.* from "./lease_log"
  import lease_replica.* from "./lease_replica"

  // A send's copy as the leader stores it, before its index key exists and with TTL never.
  pure def storedCopy(p: str, pub: int, history: int): Entry =
    { kind: "data", project: p, pub: pub, age: 0, ttl: "never", present: true, indexed: false, gapSeq: 0, history: history }

  // A send of project p stores its copy, writes its index key, completes its admission record and
  // answers the sender. Each new admission record writes the lease again, and the completion of a
  // stored copy does not.
  action publish(p: str): bool = {
    val pub = bucket.pubs + 1
    val s = mailbox.tail + 1
    all {
      lease.state == "active",
      not(replicas.recovering),
      s <= MAX_SEQ,
      commit({
        ...now,
        lease: rewritten(lease),
        mailbox: { ...mailbox, tail: s, entries: mailbox.entries.put(s, { ...storedCopy(p, pub, mailbox.history), indexed: true }) },
        bucket: { ...bucket, pubs: pub, records: bucket.records.put(pub, { ...openRecord(p, s, mailbox.history), generation: lease.pair.generation, answered: true }) },
        ledger: { ...ledger, answers: ledger.answers.put(pub, { seq: s, history: mailbox.history, generation: lease.pair.generation, project: p }) },
        outcome: { ...outcomeOf("publish", "stored", lease), project: p, seq: s, pub: pub },
      }),
    }
  }

  // A send of project p stops once the leader stored its copy: its admission record stays accepting,
  // no index key names the copy and the sender has no answer.
  action storeCopy(p: str): bool = {
    val pub = bucket.pubs + 1
    val s = mailbox.tail + 1
    all {
      lease.state == "active",
      not(replicas.recovering),
      s <= MAX_SEQ,
      commit({
        ...now,
        lease: rewritten(lease),
        mailbox: { ...mailbox, tail: s, entries: mailbox.entries.put(s, storedCopy(p, pub, mailbox.history)) },
        bucket: { ...bucket, pubs: pub, records: bucket.records.put(pub, { ...openRecord(p, s, mailbox.history), generation: lease.pair.generation, state: "accepting" }) },
        outcome: { ...outcomeOf("storeCopy", "accepting", lease), project: p, seq: s, pub: pub },
      }),
    }
  }

  // A send whose atomic publication answers ContainsDuplicateMessage or DuplicateMessageConflict
  // while the stream stored no message with its id. Only a leader read that finds the copy
  // answers the sender stored; otherwise the send is unavailable, and its record stays accepting and
  // names no copy.
  action publishDuplicate(p: str): bool = {
    val pub = bucket.pubs + 1
    val copied = seqOf(mailbox, pub) > 0
    all {
      lease.state == "active",
      not(replicas.recovering),
      mailbox.tail < MAX_SEQ,
      commit({
        ...now,
        lease: rewritten(lease),
        bucket: { ...bucket, pubs: pub, records: bucket.records.put(pub, { ...openRecord(p, 0, 0), generation: lease.pair.generation, state: "accepting" }) },
        outcome: { ...outcomeOf("publishDuplicate", if (copied) "stored" else "unavailable", lease), project: p, seq: seqOf(mailbox, pub), pub: pub },
      }),
    }
  }

  // A send while a move holds the role is unavailable and records nothing, also a send of a caller
  // that does not see its project, which a leased role refuses.
  action publishMoving(p: str, seen: bool): bool = all {
    lease.state == "activating",
    commit({ ...now, outcome: { ...outcomeOf(if (seen) "publish" else "publishUnseen", "unavailable", lease), project: p } }),
  }

  // The old-record rule ends an accepting send that the stream holds no copy of, once no store can
  // land one. One write ends the record, answers it and records its loss as owed, whatever decision
  // holds the project's slot.
  action endSend(pub: int): bool = {
    val r = bucket.records.get(pub)
    val nonce = bucket.nonce + 1
    val b = windowPassed(bucket)
    all {
      lease.state == "active",
      not(replicas.recovering),
      accepting(bucket, pub),
      not(mailbox.entries.keys().exists(s => isData(mailbox, s) and mailbox.entries.get(s).present and mailbox.entries.get(s).pub == pub)),
      commit({
        ...now,
        bucket: { ...b, nonce: nonce, records: b.records.set(pub, { ...r, state: "lost", seq: 0, history: 0, original: NOWHERE, owed: true, ended: true, origin: "old_record" }) },
        ledger: decide(ledger, pub, r.project, "lost", "unknown", nonce),
        outcome: { ...outcomeOf("endSend", "lost", lease), project: r.project, pub: pub },
      }),
    }
  }

  // The service completes an accepting send from its stored copy: it writes the index key, then the
  // record, and answers the sender.
  action writeIndex(s: int): bool = {
    val e = mailbox.entries.get(s)
    all {
      isData(mailbox, s),
      e.present,
      accepting(bucket, e.pub),
      not(replicas.recovering),
      commit({
        ...now,
        mailbox: { ...mailbox, entries: mailbox.entries.setBy(s, x => { ...x, indexed: true }) },
        bucket: { ...bucket, records: bucket.records.setBy(e.pub, r => { ...r, state: "open", answered: true }) },
        ledger: { ...ledger, answers: ledger.answers.put(e.pub, { seq: s, history: e.history, generation: lease.pair.generation, project: e.project }) },
        outcome: { ...outcomeOf("writeIndex", "stored", lease), project: e.project, seq: s, pub: e.pub },
      }),
    }
  }

  // The project and publication of sequence s: the leader-stored copy's, else its admission
  // record's in the current history, else none.
  pure def copyProject(m: Mailbox, b: Bucket, s: int): str =
    if (isData(m, s)) m.entries.get(s).project
    else b.records.keys().fold("", (found, pub) => {
      val r = b.records.get(pub)
      if (r.seq == s and r.history == m.history) r.project else found
    })
  pure def copyPub(m: Mailbox, b: Bucket, s: int): int =
    if (isData(m, s)) m.entries.get(s).pub
    else b.records.keys().fold(0, (found, pub) => {
      val r = b.records.get(pub)
      if (r.seq == s and r.history == m.history) pub else found
    })

  // An undecided copy of p is stored above the greater of its handled position and floor and
  // below the target.
  pure def prefixBlocked(m: Mailbox, pr: Project, p: str, target: int): bool =
    presentData(m, p).exists(s => s > max2(pr.handled, pr.floor) and s < target and not(covers(pr.range, s)))

  // A handled receipt moves the position past s. It removes the descriptor once s is above its
  // through and the owner that s passes, and keeps E and K, which say nothing of a copy behind the
  // position.
  pure def progressed(pr: Project, s: int): Project = {
    ...pr,
    handled: s,
    range: if (s > pr.range.through) NO_DESCRIPTOR else pr.range,
    owner: if (pr.owner.seq <= s) NO_OWNER else pr.owner,
  }

  // A receipt's answer: its result, the reason behind it, the lease it leaves, the position that a
  // success names and whether it earns delivery credit.
  type ReceiptAnswer = { result: str, reason: str, lease: Lease, position: int, credit: bool }

  pure def answerOf(result: str, reason: str, l: Lease): ReceiptAnswer = { result: result, reason: reason, lease: l, position: 0, credit: false }
  // The canonical success of a copy that p's state shows decided: it names how far that state reaches.
  pure def settledAt(pr: Project, s: int, reason: str, l: Lease): ReceiptAnswer = {
    val bound = max2(pr.handled, pr.floor)
    { ...answerOf("success", reason, l), position: if (s > bound) pr.range.through else bound }
  }

  // The receipt decision of session who with pair for sequence s. A refusal names its cause: another
  // holder, another pair of the holder's, or a copy that the holder's token does not see. While a
  // refusal holds the project's slot, the receipt of its copy and of every later one waits, also
  // after the refusal's position move, until the slot clears.
  pure def receiptAnswer(l: Lease, m: Mailbox, b: Bucket, who: str, pair: Pair, s: int): ReceiptAnswer = {
    val p = copyProject(m, b, s)
    val pr = if (p == "") FRESH_PROJECT else l.projects.get(p)
    if (l.state != "active" or l.holder == "" or who != l.holder) answerOf("other_holder", "other_holder", l)
    else if (pair != l.pair) answerOf("other_pair", "other_pair", l)
    else if (p == "") answerOf("not_owed", "no_copy", l)
    else if (not(SEES.get(who).contains(p))) answerOf("not_owed", "unseen_project", l)
    else if (pr.slot.kind == "refused" and pr.slot.seq <= s) answerOf("retry", "refusal_pending", l)
    else if (s <= pr.handled) settledAt(pr, s, "current", l)
    else if (expiryCovers(pr, s)) settledAt(pr, s, "covered", l)
    else if (owedKind(b, m, s) != "") answerOf("retry", "decision_owed", l)
    else if (accepting(b, copyPub(m, b, s))) answerOf("retry", "incomplete", l)
    else if (prefixBlocked(m, pr, p, s)) answerOf("retry", "prefix", l)
    else { ...answerOf("success", "moved", setProject(l, p, progressed(pr, s))), position: s, credit: true }
  }

  // The request of a receipt that action name sends: session who with pair for sequence s.
  def receiptBy(name: str, who: str, pair: Pair, s: int): Outcome = { ...outcomeOf(name, "", lease), who: who, pair: pair, seq: s }

  // The receipt that request names, which records a decision of kind on the publication when it
  // moves the position.
  action receiptOf(request: Outcome, kind: str): bool = {
    val s = request.seq
    val a = receiptAnswer(lease, mailbox, bucket, request.who, request.pair, s)
    val p = copyProject(mailbox, bucket, s)
    val pub = copyPub(mailbox, bucket, s)
    val moved = a.reason == "moved"
    commit({
      ...now,
      lease: a.lease,
      bucket: if (moved) recordDecided(bucket, pub, kind) else bucket,
      ledger: if (moved) decide(ledger, pub, p, kind, "", 0) else ledger,
      outcome: { ...request, result: a.result, project: p, pub: pub, before: handledOf(lease, p), after: handledOf(a.lease, p), position: a.position, credit: a.credit },
    })
  }

  // The current holder's receipt for sequence s.
  action receipt(s: int): bool = all { isData(mailbox, s), receiptOf(receiptBy("receipt", lease.holder, lease.pair, s), "handled") }

  // A receipt from a session that is not the holder, or with a pair that is not the lease's.
  action staleReceipt(who: str, pair: Pair, s: int): bool = all {
    isData(mailbox, s),
    who != lease.holder or pair != lease.pair,
    receiptOf(receiptBy("staleReceipt", who, pair, s), "handled"),
  }

  // Sends and receipts.
  action sendStep = any {
    nondet project = PROJECTS.oneOf()
    any { publish(project), storeCopy(project), publishDuplicate(project) },
    nondet seq = mailbox.entries.keys().oneOf()
    writeIndex(seq),
    nondet pub = bucket.records.keys().oneOf()
    endSend(pub),
  }

  // Sends to a role that a move holds.
  action movingSendStep = {
    nondet project = PROJECTS.oneOf()
    any { publishMoving(project, true), publishMoving(project, false) }
  }

  action receiptStep = {
    nondet seq = mailbox.entries.keys().oneOf()
    any {
      receipt(seq),
      nondet who = LEASE_SESSIONS.oneOf()
      nondet pair = ledger.pairs.indices().map(i => ledger.pairs[i]).oneOf()
      staleReceipt(who, pair, seq),
    }
  }
}
