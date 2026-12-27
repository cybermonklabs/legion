// Expiry of the first undecided copy of a project past its fixed deadline, by one lease
// compare-and-set that raises only the floor and installs the pending notice with its frozen read
// state; then the marker, the sender notice and the slot's clear, which the pending-notice pass
// makes while the role serves; a crash of the service and a file-store restart.
module lease_expiry {
  import role_epoch.* from "./role_epoch"
  import lease_log.* from "./lease_log"
  import lease_replica.* from "./lease_replica"

  // The leader's first data copy of p above the greater of its handled position and floor, or 0.
  pure def expiryTarget(l: Lease, m: Mailbox, p: str): int = {
    val pr = l.projects.get(p)
    val above = presentData(m, p).filter(s => s > max2(pr.handled, pr.floor) and not(covers(pr.range, s)))
    if (above == Set()) 0 else minOf(above)
  }

  // Expiry of p may decide: its target passed its deadline, its send is completed, no owed decision
  // holds it and the project's slot is empty.
  pure def mayExpire(l: Lease, m: Mailbox, b: Bucket, p: str): bool = {
    val s = expiryTarget(l, m, p)
    if (l.state != "active" or s == 0) false
    else all {
      not(accepting(b, m.entries.get(s).pub)),
      m.entries.get(s).age >= 1,
      owedKind(b, m, s) == "",
      l.projects.get(p).slot.kind == "",
    }
  }

  // The read state an expiry or loss decision freezes: unknown when s is at or below E, legacy
  // conservatism applies, or a lossy recovery left the publication's read state unknown.
  pure def readStateOf(l: Lease, b: Bucket, p: str, s: int, pub: int): str =
    if (s <= l.projects.get(p).exposed or l.conservative or recordUncertain(b, pub)) "unknown"
    else "unread"

  pure def expiredAt(l: Lease, b: Bucket, m: Mailbox, p: str, s: int, nonce: int): Lease = {
    val pr = l.projects.get(p)
    val pub = m.entries.get(s).pub
    setProject(l, p, {
      ...pr,
      floor: s,
      slot: { ...EMPTY_SLOT, kind: "expired", seq: s, pub: pub, readState: readStateOf(l, b, p, s, pub), nonce: nonce },
    })
  }

  action decideExpiry(name: str, p: str, s: int): bool = {
    val nonce = bucket.nonce + 1
    val l = expiredAt(lease, bucket, mailbox, p, s, nonce)
    val pub = mailbox.entries.get(s).pub
    commit({
      ...now,
      lease: l,
      bucket: recordDecided({ ...bucket, nonce: nonce }, pub, "expired"),
      ledger: decide(ledger, pub, p, "expired", l.projects.get(p).slot.readState, nonce),
      replicas: { ...replicas, expiry: NO_PAUSED },
      outcome: {
        ...outcomeOf(name, "expired", lease), project: p, seq: s, pub: pub, before: handledOf(lease, p), after: handledOf(l, p),
      },
    })
  }

  // Expiry of p reads the lease and makes its compare-and-set at once.
  action expire(p: str): bool = all {
    replicas.expiry.seq == 0,
    mayExpire(lease, mailbox, bucket, p),
    decideExpiry("expire", p, expiryTarget(lease, mailbox, p)),
  }

  // Expiry of p reads the lease and pauses before its compare-and-set.
  action expiryPause(p: str): bool = all {
    replicas.expiry.seq == 0,
    mayExpire(lease, mailbox, bucket, p),
    commit({
      ...now,
      replicas: { ...replicas, expiry: { project: p, seq: expiryTarget(lease, mailbox, p), rev: lease.rev } },
      outcome: { ...outcomeOf("expiryPause", "paused", lease), project: p, seq: expiryTarget(lease, mailbox, p) },
    }),
  }

  // The paused expiry makes its compare-and-set on the revision it read, or gives up.
  action expiryResume: bool = {
    val x = replicas.expiry
    all {
      x.seq > 0,
      if (lease.rev == x.rev) decideExpiry("expiryResume", x.project, x.seq)
      else commit({
        ...now,
        replicas: { ...replicas, expiry: NO_PAUSED },
        outcome: { ...outcomeOf("expiryResume", "retry", lease), project: x.project, seq: x.seq },
      }),
    }
  }

  // The mailbox holds the marker or the dead-letter record of the pending decision sl.
  pure def markerFound(n: Now, sl: Slot): bool =
    if (sl.kind == "refused") deadLettersOf(n.mailbox, sl.pub, originalOf(n.bucket, sl.pub)) != Set() else markedAs(n.mailbox, sl.pub, sl.kind)

  // The marker of p's pending decision: an expiry gap marker, a loss's current-history lost marker,
  // or a refusal's dead-letter record. One that is already stored, under its stable id or for the
  // same copy, is stored once. The store writes the mailbox and no lease key, so an expiry of the
  // other project that read the lease before it still commits.
  pure def markerDue(n: Now, p: str): bool = {
    val sl = n.lease.projects.get(p).slot
    all {
      sl.kind != "",
      not(n.replicas.recovering),
      not(sl.marker),
      sl.kind == "refused" or markerFound(n, sl) or n.mailbox.tail + 1 <= MAX_SEQ,
    }
  }
  pure def markerStored(n: Now, p: str): Now = {
    val sl = n.lease.projects.get(p).slot
    val s = n.mailbox.tail + 1
    val kind = if (sl.kind == "lost") "loss" else "marker"
    val original = originalOf(n.bucket, sl.pub)
    {
      ...n,
      mailbox: if (markerFound(n, sl)) n.mailbox
      else if (sl.kind == "refused") { ...n.mailbox, deadLetters: n.mailbox.deadLetters.union(Set({ pub: sl.pub, seq: original.seq, history: original.history, by: sl.by })) }
      else { ...n.mailbox, tail: s, entries: n.mailbox.entries.put(s, markerEntry(p, sl.pub, kind, s, n.mailbox.history)) },
      lease: slotSeen(n.lease, p, { ...sl, marker: true }),
      outcome: { ...outcomeOf("storeMarker", sl.kind, n.lease), project: p, seq: sl.seq, pub: sl.pub },
    }
  }
  action storeMarker(p: str): bool = all { markerDue(now, p), commit(markerStored(now, p)) }

  // The sender notice of p's pending decision, with the classification the decision froze. It is a
  // message too, and writes no lease key.
  pure def noticeDue(n: Now, p: str): bool = {
    val pr = n.lease.projects.get(p)
    val sl = pr.slot
    all {
      sl.kind != "",
      not(n.replicas.recovering),
      sl.marker,
      not(sl.notice),
      sl.kind != "refused" or pr.handled >= sl.seq,
    }
  }
  pure def noticeStored(n: Now, p: str): Now = {
    val sl = n.lease.projects.get(p).slot
    {
      ...n,
      mailbox: if (n.mailbox.notices.exists(x => x.pub == sl.pub and x.nonce == sl.nonce)) n.mailbox else { ...n.mailbox, notices: n.mailbox.notices.union(Set({ pub: sl.pub, nonce: sl.nonce, reason: sl.kind, readState: sl.readState, original: originalOf(n.bucket, sl.pub) })) },
      lease: slotSeen(n.lease, p, { ...sl, notice: true }),
      outcome: { ...outcomeOf("storeNotice", sl.kind, n.lease), project: p, seq: sl.seq, pub: sl.pub },
    }
  }
  action storeNotice(p: str): bool = all { noticeDue(now, p), commit(noticeStored(now, p)) }

  // The slot clears once its marker and notice are stored, and a refusal's once its position moved.
  // The same write takes the decision off its record's debts, and a loss's record keeps the marker
  // that told the recipient.
  pure def clearDue(n: Now, p: str): bool = {
    val pr = n.lease.projects.get(p)
    val sl = pr.slot
    all {
      sl.kind != "",
      not(n.replicas.recovering),
      sl.marker,
      sl.notice,
      sl.kind != "refused" or pr.handled >= sl.seq,
    }
  }
  pure def slotCleared(n: Now, p: str): Now = {
    val pr = n.lease.projects.get(p)
    val sl = pr.slot
    val held = if (sl.kind == "lost") markersOf(n.mailbox, sl.pub, sl.kind, NOWHERE) else Set()
    val told = { seq: maxOf(held), history: if (held == Set()) 0 else n.mailbox.entries.get(maxOf(held)).history }
    {
      ...n,
      lease: setProject(n.lease, p, { ...pr, slot: EMPTY_SLOT }),
      bucket: recordSettled(if (held == Set()) n.bucket else recordPlacedAt(n.bucket, sl.pub, told), sl.pub, sl.kind),
      outcome: { ...outcomeOf("clearSlot", sl.kind, n.lease), project: p, seq: sl.seq, pub: sl.pub },
    }
  }
  action clearSlot(p: str): bool = all { clearDue(now, p), commit(slotCleared(now, p)) }

  // A crash of the service loses its paused decisions and its continuations.
  action crash: bool = all {
    replicas.expiry.seq > 0 or replicas.scan.target > 0,
    commit({ ...now, replicas: { ...replicas, expiry: NO_PAUSED, scan: NO_SCAN }, outcome: outcomeOf("crash", "restarted", lease) }),
  }

  // The file-store servers restart and drop each copy whose TTL ran out.
  action fileStoreRestart: bool = {
    val lapsed = mailbox.entries.keys().filter(s => mailbox.entries.get(s).present and mailbox.entries.get(s).ttl == "deadline" and mailbox.entries.get(s).age >= 1)
    commit({
      ...now,
      mailbox: { ...mailbox, entries: mailbox.entries.keys().mapBy(s => {
        val e = mailbox.entries.get(s)
        if (lapsed.contains(s)) { ...e, present: false } else e
      }) },
      outcome: outcomeOf("fileStoreRestart", "restarted", lease),
    })
  }

  action expiryStep = any {
    nondet project = PROJECTS.oneOf()
    any { expire(project), expiryPause(project) },
    any { expiryResume, crash, fileStoreRestart },
  }

  action settleStep = {
    nondet project = PROJECTS.oneOf()
    any { storeMarker(project), storeNotice(project), clearSlot(project) }
  }
}
