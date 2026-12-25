// Recovery of retained evidence: the stream restored below old messages, the lease bucket
// recreated empty or restored with the stream, then reconciliation while admission waits, in this
// order: a pending expiry or recipient refusal whose copy is gone keeps its reason and notice id
// and gets one current-history lost marker that its slot records; each unsettled record whose
// copy is gone gets its lost marker and is ended lost; each orphan copy gets its record back with
// unknown read state; missing markers are repaired; a pending loss gets its marker again. Only
// then does the role serve, and each lost record's notice waits for its project's free slot. A
// retry of a publication whose record and copy were both lost is decided fresh under the new
// generation.
module lease_recovery {
  import role_epoch.* from "./role_epoch"
  import lease_log.* from "./lease_log"
  import lease_replica.* from "./lease_replica"

  // The stream as a restore with tail t brings it back: a new stream history holding the messages
  // stored at or below t.
  pure def restored(m: Mailbox, t: int): Mailbox =
    { ...m, history: m.history + 1, base: t, tail: t, entries: m.entries.keys().filter(s => s <= t and m.entries.get(s).present).mapBy(s => m.entries.get(s)) }

  // The lease after the stream came back with tail t: handled positions and floors clamped to t
  // separately, and a pending decision's marker counted only where the stream still holds it.
  pure def clamped(l: Lease, m: Mailbox, t: int): Lease = {
    ...l,
    projects: l.projects.keys().mapBy(p => {
      val pr = l.projects.get(p)
      {
        ...pr,
        handled: if (pr.handled < t) pr.handled else t,
        floor: if (pr.floor < t) pr.floor else t,
        slot: if (pr.slot.kind == "expired" or pr.slot.kind == "lost") { ...pr.slot, marker: hasMarker(m, pr.slot.pub) } else pr.slot,
      }
    }),
    rev: l.rev + 1,
  }

  // A pending expiry or recipient refusal whose copy the current history lacks, and whose sequence
  // names no current-history lost marker of its publication.
  pure def slotNeedsEvidence(m: Mailbox, sl: Slot): bool = all {
    sl.kind == "expired" or sl.kind == "refused",
    seqOf(m, sl.pub) == 0,
    not(hasEntry(m, sl.seq) and m.entries.get(sl.seq).kind == "loss" and m.entries.get(sl.seq).pub == sl.pub),
  }

  // An unsettled record whose copy is gone, and that no committed decision names yet, needs a
  // loss decision.
  pure def needsLoss(r: Record, pub: int, pr: Project): bool = r.state == "open"

  // A publication whose record holds an expiry or a loss lacks its stored marker, though its gap
  // is above its project's handled position and no pending decision or descriptor holds it.
  pure def markerMissing(l: Lease, m: Mailbox, b: Bucket, pub: int): bool = {
    val r = b.records.get(pub)
    val pr = l.projects.get(r.project)
    val s = seqOf(m, pub)
    all {
      r.state == "expired" or r.state == "lost",
      pr.slot.pub != pub,
      not(hasMarker(m, pub)),
      s == 0 or (s > pr.handled and not(covers(pr.range, s))),
    }
  }

  // The work of each class of reconciliation, which recovery takes class by class, and within a
  // class in the service's order: projects by name, records by publication, copies by sequence.
  pure def lossDue(l: Lease, m: Mailbox, b: Bucket, pub: int): bool =
    seqOf(m, pub) == 0 and needsLoss(b.records.get(pub), pub, l.projects.get(b.records.get(pub).project))
  pure def orphanAt(m: Mailbox, b: Bucket, s: int): bool = isData(m, s) and m.entries.get(s).present and not(b.records.keys().contains(m.entries.get(s).pub))
  pure def evidenceLeft(l: Lease, m: Mailbox): bool = PROJECTS.exists(p => slotNeedsEvidence(m, l.projects.get(p).slot))
  pure def lossLeft(l: Lease, m: Mailbox, b: Bucket): bool = b.records.keys().exists(pub => lossDue(l, m, b, pub))
  pure def orphanLeft(m: Mailbox, b: Bucket): bool = m.entries.keys().exists(s => orphanAt(m, b, s))
  pure def repairLeft(l: Lease, m: Mailbox, b: Bucket): bool = b.records.keys().exists(pub => markerMissing(l, m, b, pub))
  pure def lostSlotUnmarked(sl: Slot): bool = sl.kind == "lost" and not(sl.marker)
  pure def lostSlotLeft(l: Lease): bool = PROJECTS.exists(p => lostSlotUnmarked(l.projects.get(p).slot))

  // The nonce of the live loss decision on pub, which its marker holds, or 0.
  pure def lostNonce(g: Ledger, pub: int): int = liveDecisions(g).fold(0, (n, d) => if (d.pub == pub and d.kind == "lost") d.nonce else n)

  // A record that recovery ended lost, whose marker stands and whose notice is not stored, while
  // its project's slot is free.
  pure def noticeDue(l: Lease, m: Mailbox, b: Bucket, g: Ledger, pub: int): bool = {
    val r = b.records.get(pub)
    val nonce = lostNonce(g, pub)
    all {
      r.state == "lost",
      nonce > 0,
      hasMarker(m, pub),
      not(m.notices.exists(n => n.pub == pub and n.nonce == nonce)),
      l.projects.get(r.project).slot.kind == "",
    }
  }

  // The host's positions clamped to the recovered tail t, so it delivers the new history's markers.
  pure def clampedHost(h: Host, t: int): Host = { ...h, position: h.position.keys().mapBy(p => if (h.position.get(p) < t) h.position.get(p) else t) }

  // A record whose copy is gone names the lost marker that stands in for it in the current history.
  pure def repointed(b: Bucket, pub: int, at: int, history: int): Bucket =
    if (b.records.keys().contains(pub)) { ...b, records: b.records.setBy(pub, r => { ...r, seq: at, history: history }) } else b

  // The stream comes back with tail t, as a new stream history, while the lease bucket stays. The
  // service reconciles inside a generation move, so an Active lease's generation rises.
  action restoreStream(t: int): bool = {
    val m = restored(mailbox, t)
    val l = clamped(lease, m, t)
    val n = {
      ...now,
      mailbox: m,
      lease: if (lease.state == "active") { ...l, pair: { ...l.pair, generation: l.pair.generation + 1 } } else l,
      world: { ...world, host: clampedHost(world.host, t) },
      replicas: { ...replicas, recovering: true },
      outcome: { ...outcomeOf("restoreStream", "recovering", lease), seq: t },
    }
    all {
      not(replicas.recovering),
      t >= 1,
      t < mailbox.tail,
      if (lease.state == "active") grant(n) else commit(n),
    }
  }

  // The lease bucket is made again, empty, while the stream stays. A role with a retained copy
  // gets a vacant lease of the next generation at count 0, on the listener side, legacy
  // conservative, with zero project states; a role with none gets no lease. Every decision the
  // bucket held is lost with it, so a publication's copy can be decided again.
  action recreateLeaseBucket: bool = {
    val retained = PROJECTS.exists(p => presentData(mailbox, p) != Set())
    val l = recoveredLease(lease.pair.generation + 1)
    val n = {
      ...now,
      lease: if (retained) l else ABSENT_LEASE,
      bucket: { ...bucket, records: Map() },
      ledger: { ...ledger, erased: ledger.erased.union(ledger.decisions) },
      replicas: { ...replicas, recovering: true },
      outcome: outcomeOf("recreateLeaseBucket", "recovering", lease),
    }
    all {
      not(replicas.recovering),
      if (retained) grant(n) else commit(n),
    }
  }

  // The lease bucket comes back from its copy, under the next generation, with the stream at tail
  // t. Decisions the copy does not hold are lost with the newer lease state.
  action restoreBoth(t: int): bool = {
    val back = world.snapshot
    val m = restored(mailbox, t)
    all {
      not(replicas.recovering),
      t >= 1,
      t < mailbox.tail,
      grant({
        ...now,
        lease: { ...clamped(back.lease, m, t), pair: { generation: lease.pair.generation + 1, count: back.lease.pair.count }, rev: lease.rev + 1 },
        bucket: { ...bucket, records: back.bucket.records },
        mailbox: m,
        world: { ...world, host: clampedHost(world.host, t) },
        ledger: { ...ledger, erased: ledger.erased.union(ledger.decisions).exclude(back.decisions) },
        replicas: { ...replicas, recovering: true },
        outcome: { ...outcomeOf("restoreBoth", "recovering", lease), seq: t },
      }),
    }
  }

  // A pending expiry or recipient refusal whose copy is gone keeps its reason and nonce and gets
  // one current-history lost marker, whose sequence its slot and its record record: an expiry's
  // floor rises to it, and a refusal's position move passes it, never the copy's old sequence.
  action pendingEvidence(p: str): bool = {
    val pr = lease.projects.get(p)
    val sl = pr.slot
    val at = mailbox.tail + 1
    all {
      replicas.recovering,
      slotNeedsEvidence(mailbox, sl),
      not(PROJECTS.exists(q => PROJECT_RANK.get(q) < PROJECT_RANK.get(p) and slotNeedsEvidence(mailbox, lease.projects.get(q).slot))),
      at <= MAX_SEQ,
      commit({
        ...now,
        mailbox: { ...mailbox, tail: at, entries: mailbox.entries.put(at, markerEntry(p, sl.pub, "loss", at)) },
        bucket: repointed(bucket, sl.pub, at, mailbox.history),
        lease: setProject(lease, p, {
          ...pr,
          floor: if (sl.kind == "expired") max2(pr.floor, at) else pr.floor,
          slot: { ...sl, seq: at, marker: sl.kind == "expired" or sl.marker },
        }),
        outcome: { ...outcomeOf("pendingEvidence", "stored", lease), project: p, seq: at, pub: sl.pub },
      }),
    }
  }

  // The nonce of the publication's lost marker that the current history holds, or 0: the nonce of
  // the latest loss decision, which put the marker under its stable id.
  pure def heldLossNonce(m: Mailbox, g: Ledger, pub: int): int =
    if (m.entries.keys().exists(s => m.entries.get(s).present and m.entries.get(s).kind == "loss" and m.entries.get(s).pub == pub))
      maxOf(g.decisions.filter(d => d.pub == pub and d.kind == "lost").map(d => d.nonce))
    else 0

  // An unsettled record whose copy the current history lacks gets its current-history lost marker
  // and is ended lost, with unknown read state; its notice waits until the role serves. When the
  // history already holds its lost marker, the decision takes that marker's nonce and stores no
  // second one. Old coordinates give no floor, position or coverage, and stay only in the outcome
  // as a diagnostic.
  action reconcileRecord(pub: int): bool = {
    val r = bucket.records.get(pub)
    val held = heldLossNonce(mailbox, ledger, pub)
    val nonce = if (held > 0) held else bucket.nonce + 1
    val at = mailbox.tail + 1
    all {
      replicas.recovering,
      not(evidenceLeft(lease, mailbox)),
      lossDue(lease, mailbox, bucket, pub),
      not(bucket.records.keys().exists(q => q < pub and lossDue(lease, mailbox, bucket, q))),
      held > 0 or at <= MAX_SEQ,
      commit({
        ...now,
        mailbox: if (held > 0) mailbox else { ...mailbox, tail: at, entries: mailbox.entries.put(at, markerEntry(r.project, pub, "loss", at)) },
        bucket: recordDecided({ ...bucket, nonce: max2(bucket.nonce, nonce) }, pub, "lost"),
        ledger: decide(ledger, pub, r.project, "lost", "unknown", nonce),
        outcome: { ...outcomeOf("reconcileRecord", "lost", lease), project: r.project, seq: r.seq, pub: pub },
      }),
    }
  }

  // A retained copy with no admission record gets its record rebuilt from its wrapper, with
  // unknown read state.
  action reconcileOrphan(s: int): bool = {
    val e = mailbox.entries.get(s)
    all {
      replicas.recovering,
      not(evidenceLeft(lease, mailbox)),
      not(lossLeft(lease, mailbox, bucket)),
      orphanAt(mailbox, bucket, s),
      not(mailbox.entries.keys().exists(t => t < s and orphanAt(mailbox, bucket, t))),
      commit({
        ...now,
        bucket: { ...bucket, records: bucket.records.put(e.pub, { ...openRecord(e.project, s, mailbox.history), generation: lease.pair.generation, uncertain: true }) },
        outcome: { ...outcomeOf("reconcileOrphan", "rebuilt", lease), project: e.project, seq: s, pub: e.pub },
      }),
    }
  }

  // A missing marker is stored again under its stable identity from the record: an expiry gap
  // marker beside a retained copy, or a current-history loss marker, which the record then names,
  // when the copy is gone too.
  action repairMarker(pub: int): bool = {
    val r = bucket.records.get(pub)
    val at = mailbox.tail + 1
    all {
      replicas.recovering,
      not(evidenceLeft(lease, mailbox)),
      not(lossLeft(lease, mailbox, bucket)),
      not(orphanLeft(mailbox, bucket)),
      markerMissing(lease, mailbox, bucket, pub),
      not(bucket.records.keys().exists(q => markerMissing(lease, mailbox, bucket, q) and (seqOf(mailbox, q) < seqOf(mailbox, pub) or (seqOf(mailbox, q) == seqOf(mailbox, pub) and q < pub)))),
      at <= MAX_SEQ,
      commit({
        ...now,
        mailbox: { ...mailbox, tail: at, entries: mailbox.entries.put(at, markerEntry(r.project, pub, if (seqOf(mailbox, pub) == 0) "loss" else "marker", at)) },
        bucket: if (seqOf(mailbox, pub) == 0) repointed(bucket, pub, at, mailbox.history) else bucket,
        outcome: { ...outcomeOf("repairMarker", "stored", lease), project: r.project, seq: at, pub: pub },
      }),
    }
  }

  // A pending loss whose marker the current history lacks gets its lost marker again under its
  // nonce.
  action lossSlotMarker(p: str): bool = {
    val pr = lease.projects.get(p)
    val at = mailbox.tail + 1
    all {
      replicas.recovering,
      not(evidenceLeft(lease, mailbox)),
      not(lossLeft(lease, mailbox, bucket)),
      not(orphanLeft(mailbox, bucket)),
      not(repairLeft(lease, mailbox, bucket)),
      lostSlotUnmarked(pr.slot),
      not(PROJECTS.exists(q => PROJECT_RANK.get(q) < PROJECT_RANK.get(p) and lostSlotUnmarked(lease.projects.get(q).slot))),
      at <= MAX_SEQ,
      commit({
        ...now,
        mailbox: { ...mailbox, tail: at, entries: mailbox.entries.put(at, markerEntry(p, pr.slot.pub, "loss", at)) },
        lease: setProject(lease, p, { ...pr, slot: { ...pr.slot, marker: true } }),
        outcome: { ...outcomeOf("lossSlotMarker", "stored", lease), project: p, seq: at, pub: pr.slot.pub },
      }),
    }
  }

  // Reconciliation ends, and the role serves, once no class has work left: readiness waits for
  // the current-history lost markers, and for no notice.
  action recoveryDone: bool = all {
    replicas.recovering,
    not(evidenceLeft(lease, mailbox)),
    not(lossLeft(lease, mailbox, bucket)),
    not(orphanLeft(mailbox, bucket)),
    not(repairLeft(lease, mailbox, bucket)),
    not(lostSlotLeft(lease)),
    commit({ ...now, replicas: { ...replicas, recovering: false }, outcome: outcomeOf("recoveryDone", "serving", lease) }),
  }

  // After the role serves, a record that recovery ended lost, whose marker stands and whose notice
  // is not stored, gets its lost notice installed in its project's free slot under its marker's
  // nonce, the lowest publication first; the ordinary pending-notice pass stores the notice and
  // clears the slot.
  action lossNotice(pub: int): bool = {
    val r = bucket.records.get(pub)
    val pr = lease.projects.get(r.project)
    val nonce = lostNonce(ledger, pub)
    all {
      not(replicas.recovering),
      lease.state == "active",
      noticeDue(lease, mailbox, bucket, ledger, pub),
      not(bucket.records.keys().exists(q => q < pub and noticeDue(lease, mailbox, bucket, ledger, q))),
      commit({
        ...now,
        lease: setProject(lease, r.project, { ...pr, slot: { kind: "lost", seq: 0, pub: pub, readState: "unknown", nonce: nonce, marker: true, notice: false } }),
        outcome: { ...outcomeOf("lossNotice", "installed", lease), project: r.project, pub: pub },
      }),
    }
  }

  // A sender retries a publication it got an answer for: the answer from its record when the
  // copy is stored or a lost marker stands in for it, a loss when recovery ended the record lost,
  // and a fresh decision when recovery lost both record and copy.
  action retrySend(pub: int): bool = {
    val previous = if (bucket.records.keys().contains(pub)) bucket.records.get(pub) else { ...openRecord("", 0, 0), generation: 0 }
    val p = if (previous.project != "") previous.project else ledger.answers.get(pub).project
    val s = mailbox.tail + 1
    all {
      not(replicas.recovering),
      ledger.answers.keys().contains(pub),
      seqOf(mailbox, pub) == 0 or previous.project != "",
      if (previous.project != "" and seqOf(mailbox, pub) > 0) commit({
        ...now,
        bucket: { ...bucket, records: bucket.records.setBy(pub, r => { ...r, answered: true }) },
        outcome: { ...outcomeOf("retrySend", "stored", lease), project: p, seq: seqOf(mailbox, pub), pub: pub, generation: lease.pair.generation },
      })
      else if (previous.state == "lost") commit({
        ...now,
        bucket: { ...bucket, records: bucket.records.setBy(pub, r => { ...r, answered: true }) },
        outcome: { ...outcomeOf("retrySend", "lost", lease), project: p, pub: pub },
      })
      else if (previous.project != "") commit({
        ...now,
        bucket: { ...bucket, records: bucket.records.setBy(pub, r => { ...r, answered: true }) },
        outcome: { ...outcomeOf("retrySend", "stored", lease), project: p, seq: previous.seq, pub: pub, generation: lease.pair.generation },
      })
      else all {
        s <= MAX_SEQ,
        commit({
          ...now,
          mailbox: { ...mailbox, tail: s, entries: mailbox.entries.put(s, { kind: "data", project: p, pub: pub, age: 0, ttl: "never", present: true, indexed: false, gapSeq: 0 }) },
          bucket: { ...bucket, records: bucket.records.put(pub, { ...openRecord(p, s, mailbox.history), generation: lease.pair.generation, answered: true }) },
          ledger: { ...ledger, answers: ledger.answers.put(pub, { seq: s, history: mailbox.history, generation: lease.pair.generation, project: p }) },
          outcome: { ...outcomeOf("retrySend", "stored", lease), project: p, seq: s, pub: pub },
        }),
      },
    }
  }

  action recoveryStep = any {
    nondet seq = mailbox.entries.keys().oneOf()
    any { restoreStream(seq), restoreBoth(seq), reconcileOrphan(seq) },
    nondet pub = bucket.records.keys().oneOf()
    any { reconcileRecord(pub), repairMarker(pub), lossNotice(pub) },
    nondet answer = ledger.answers.keys().oneOf()
    retrySend(answer),
    nondet project = PROJECTS.oneOf()
    any { pendingEvidence(project), lossSlotMarker(project) },
    any { recreateLeaseBucket, recoveryDone },
  }
}
