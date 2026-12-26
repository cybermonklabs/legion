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

  // A send of project p stores its copy and its admission record and answers the sender.
  action publish(p: str): bool = {
    val pub = bucket.pubs + 1
    val s = mailbox.tail + 1
    all {
      lease.state == "active",
      not(replicas.recovering),
      s <= MAX_SEQ,
      commit({
        ...now,
        mailbox: { ...mailbox, tail: s, entries: mailbox.entries.put(s, storedCopy(p, pub, mailbox.history)) },
        bucket: { ...bucket, pubs: pub, records: bucket.records.put(pub, { ...openRecord(p, s, mailbox.history), generation: lease.pair.generation, answered: true }) },
        ledger: { ...ledger, answers: ledger.answers.put(pub, { seq: s, history: mailbox.history, generation: lease.pair.generation, project: p }) },
        outcome: { ...outcomeOf("publish", "stored", lease), project: p, seq: s, pub: pub },
      }),
    }
  }

  // A send whose atomic publication answers ContainsDuplicateMessage or DuplicateMessageConflict
  // while the stream stored no message with its id. Only a leader read that finds the copy
  // answers the sender stored; otherwise the send answers retry.
  action publishDuplicate(p: str): bool = {
    val pub = bucket.pubs + 1
    val stored = seqOf(mailbox, pub) > 0
    all {
      lease.state == "active",
      not(replicas.recovering),
      mailbox.tail < MAX_SEQ,
      commit({
        ...now,
        bucket: { ...bucket, pubs: pub },
        outcome: { ...outcomeOf("publish", if (stored) "stored" else "retry", lease), project: p, seq: seqOf(mailbox, pub), pub: pub },
      }),
    }
  }

  // The index key of a stored copy.
  action writeIndex(s: int): bool = all {
    isData(mailbox, s),
    mailbox.entries.get(s).present,
    not(mailbox.entries.get(s).indexed),
    commit({
      ...now,
      mailbox: { ...mailbox, entries: mailbox.entries.setBy(s, e => { ...e, indexed: true }) },
      outcome: { ...outcomeOf("writeIndex", "stored", lease), seq: s, pub: mailbox.entries.get(s).pub },
    }),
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

  // A handled receipt moves the position past s. It keeps exposure evidence above the new
  // position and removes the descriptor once s is above its through.
  pure def progressed(pr: Project, s: int): Project = {
    ...pr,
    handled: s,
    range: if (s > pr.range.through) NO_DESCRIPTOR else pr.range,
    exposed: if (pr.exposed <= s) 0 else pr.exposed,
    uncertain: if (pr.uncertain <= s) 0 else pr.uncertain,
    owner: if (pr.owner.seq <= s) NO_OWNER else pr.owner,
  }

  type ReceiptAnswer = { result: str, reason: str, lease: Lease }

  pure def answerOf(result: str, reason: str, l: Lease): ReceiptAnswer = { result: result, reason: reason, lease: l }

  // The receipt decision of session who with pair for sequence s.
  pure def receiptAnswer(l: Lease, m: Mailbox, b: Bucket, who: str, pair: Pair, s: int): ReceiptAnswer = {
    val p = copyProject(m, b, s)
    val pr = if (p == "") FRESH_PROJECT else l.projects.get(p)
    if (l.state != "active" or l.holder == "") answerOf("refused", "no_lease", l)
    else if (who != l.holder or pair != l.pair) answerOf("refused", "other_pair", l)
    else if (p == "") answerOf("refused", "other_holder", l)
    else if (not(SEES.get(who).contains(p))) answerOf("refused", "other_holder", l)
    else if (pr.slot.kind == "refused" and pr.slot.seq == s) answerOf("retry", "refusal_pending", l)
    else if (s <= pr.handled) answerOf("success", "current", l)
    else if (expiryCovers(pr, s)) answerOf("success", "covered", l)
    else if (owedKind(b, m, s) != "") answerOf("retry", "decision_owed", l)
    else if (prefixBlocked(m, pr, p, s)) answerOf("retry", "prefix", l)
    else answerOf("success", "moved", setProject(l, p, progressed(pr, s)))
  }

  // A receipt of session who with pair for sequence s, which records a decision of kind on the
  // publication when it moves the position.
  action receiptOf(name: str, who: str, pair: Pair, s: int, kind: str): bool = {
    val a = receiptAnswer(lease, mailbox, bucket, who, pair, s)
    val p = copyProject(mailbox, bucket, s)
    val pub = copyPub(mailbox, bucket, s)
    val moved = a.reason == "moved"
    commit({
      ...now,
      lease: a.lease,
      bucket: if (moved) recordDecided(bucket, pub, kind) else bucket,
      ledger: if (moved) decide(ledger, pub, p, kind, "", 0) else ledger,
      outcome: {
        ...outcomeOf(name, a.result, lease),
        who: who, pair: pair, project: p, seq: s, pub: pub, before: handledOf(lease, p), after: handledOf(a.lease, p),
      },
    })
  }

  // The current holder's receipt for sequence s.
  action receipt(s: int): bool = all { isData(mailbox, s), receiptOf("receipt", lease.holder, lease.pair, s, "handled") }

  // A receipt from a session that is not the holder, or with a pair that is not the lease's.
  action staleReceipt(who: str, pair: Pair, s: int): bool = all {
    isData(mailbox, s),
    who != lease.holder or pair != lease.pair,
    receiptOf("staleReceipt", who, pair, s, "handled"),
  }

  // Sends and receipts.
  action sendStep = any {
    nondet project = PROJECTS.oneOf()
    any { publish(project), publishDuplicate(project) },
    nondet seq = mailbox.entries.keys().oneOf()
    writeIndex(seq),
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
