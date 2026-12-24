// Recovery of retained evidence: the stream restored below old messages, the lease bucket
// recreated empty or restored with the stream, then reconciliation while admission waits: each
// unsettled record whose copy is gone gets one loss decision, a committed pending decision keeps
// its reason and notice id, each orphan copy gets its record back with unknown read state, and
// loss markers are stored before new delivery. A retry of a publication whose record and copy
// were both lost is decided fresh under the new generation.
module lease_recovery {
  import role_epoch.* from "./role_epoch"
  import lease_log.* from "./lease_log"
  import lease_replica.* from "./lease_replica"

  // The copy of p's pending decision left the current history.
  pure def copyGone(m: Mailbox, sl: Slot): bool = sl.kind != "" and seqOf(m, sl.pub) == 0

  // The stream as a restore with tail t brings it back: a new stream history holding the messages
  // stored at or below t.
  pure def restored(m: Mailbox, t: int): Mailbox =
    { ...m, history: m.history + 1, base: t, tail: t, entries: m.entries.keys().filter(s => s <= t and m.entries.get(s).present).mapBy(s => m.entries.get(s)) }

  pure def hasMarker(m: Mailbox, pub: int): bool = m.entries.keys().exists(s => m.entries.get(s).present and m.entries.get(s).kind != "data" and m.entries.get(s).pub == pub)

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

  // The stream comes back with tail t, as a new stream history.
  action restoreStream(t: int): bool = {
    val m = restored(mailbox, t)
    all {
      not(replicas.recovering),
      t >= 1,
      t < mailbox.tail,
      commit({
        ...now,
        mailbox: m,
        lease: clamped(lease, m, t),
        world: { ...world, host: { ...world.host, position: world.host.position.keys().mapBy(p => if (world.host.position.get(p) < t) world.host.position.get(p) else t) } },
        replicas: { ...replicas, recovering: true },
        outcome: { ...outcomeOf("restoreStream", "recovering", lease), seq: t },
      }),
    }
  }

  // A missing marker is stored again under its stable identity from the record: an expiry gap
  // marker beside a retained copy, or a current-history loss marker when the copy is gone too.
  action repairMarker(pub: int): bool = {
    val r = bucket.records.get(pub)
    val at = mailbox.tail + 1
    all {
      replicas.recovering,
      markerMissing(lease, mailbox, bucket, pub),
      at <= MAX_SEQ,
      commit({
        ...now,
        mailbox: { ...mailbox, tail: at, entries: mailbox.entries.put(at, markerEntry(r.project, pub, if (seqOf(mailbox, pub) == 0) "loss" else "marker", at)) },
        outcome: { ...outcomeOf("repairMarker", "stored", lease), project: r.project, seq: at, pub: pub },
      }),
    }
  }

  // The lease bucket is made again, empty, while the stream stays: a vacant lease of the next
  // generation with no handled progress, no records and no pending decisions. Every decision it
  // held is lost with it, so a publication's copy can be decided again.
  action recreateLeaseBucket: bool = {
    val l = activeLease("", { generation: lease.pair.generation + 1, count: 0 })
    all {
      not(replicas.recovering),
      grant({
        ...now,
        lease: l,
        bucket: { ...bucket, records: Map() },
        ledger: { ...ledger, erased: ledger.erased.union(ledger.decisions) },
        replicas: { ...replicas, recovering: true },
        outcome: outcomeOf("recreateLeaseBucket", "recovering", lease),
      }),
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
        ledger: { ...ledger, erased: ledger.erased.union(ledger.decisions).exclude(back.decisions) },
        replicas: { ...replicas, recovering: true },
        outcome: { ...outcomeOf("restoreBoth", "recovering", lease), seq: t },
      }),
    }
  }

  // An unsettled record whose copy is gone, and that no committed decision names yet, needs a
  // loss decision.
  pure def needsLoss(r: Record, pub: int, pr: Project): bool = r.state == "open"

  // An unsettled record whose copy the current history lacks gets one loss decision with unknown
  // read state; its slot names the old coordinate only as a diagnostic.
  action reconcileRecord(pub: int): bool = {
    val r = bucket.records.get(pub)
    val pr = lease.projects.get(r.project)
    val nonce = bucket.nonce + 1
    all {
      replicas.recovering,
      seqOf(mailbox, pub) == 0,
      needsLoss(r, pub, pr),
      pr.slot.kind == "" or pr.slot.pub == pub,
      commit({
        ...now,
        lease: setProject(lease, r.project, { ...pr, slot: { kind: "lost", seq: r.seq, pub: pub, readState: "unknown", nonce: nonce, marker: false, notice: false } }),
        bucket: recordDecided({ ...bucket, nonce: nonce }, pub, "lost"),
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
      isData(mailbox, s),
      e.present,
      not(bucket.records.keys().contains(e.pub)),
      commit({
        ...now,
        bucket: { ...bucket, records: bucket.records.put(e.pub, { ...openRecord(e.project, s, mailbox.history), generation: lease.pair.generation, uncertain: true }) },
        outcome: { ...outcomeOf("reconcileOrphan", "rebuilt", lease), project: e.project, seq: s, pub: e.pub },
      }),
    }
  }

  // Reconciliation ends: every unsettled record whose copy is gone is decided, every retained copy
  // has a record, every decision whose copy is gone has its current-history marker stored, and
  // every expired copy's marker is stored again.
  action recoveryDone: bool = all {
    replicas.recovering,
    bucket.records.keys().forall(pub => seqOf(mailbox, pub) > 0 or not(needsLoss(bucket.records.get(pub), pub, lease.projects.get(bucket.records.get(pub).project)))),
    mailbox.entries.keys().forall(s => not(isData(mailbox, s)) or not(mailbox.entries.get(s).present) or bucket.records.keys().contains(mailbox.entries.get(s).pub)),
    PROJECTS.forall(p => not(copyGone(mailbox, lease.projects.get(p).slot)) or lease.projects.get(p).slot.marker),
    bucket.records.keys().forall(pub => not(markerMissing(lease, mailbox, bucket, pub))),
    commit({ ...now, replicas: { ...replicas, recovering: false }, outcome: outcomeOf("recoveryDone", "serving", lease) }),
  }

  // A sender retries a publication it got an answer for: the answer from its record when the
  // copy is stored, a loss when the record lost its copy, and a fresh decision when recovery lost
  // both.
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
        outcome: { ...outcomeOf("retrySend", "stored", lease), project: p, seq: seqOf(mailbox, pub), pub: pub, generation: lease.pair.generation },
      })
      else if (previous.project != "") commit({ ...now, outcome: { ...outcomeOf("retrySend", "lost", lease), project: p, pub: pub } })
      else all {
        s <= MAX_SEQ,
        commit({
          ...now,
          mailbox: { ...mailbox, tail: s, entries: mailbox.entries.put(s, { kind: "data", project: p, pub: pub, age: 0, ttl: "never", present: true, indexed: false, gapSeq: 0 }) },
          bucket: { ...bucket, records: bucket.records.put(pub, { ...openRecord(p, s, mailbox.history), generation: lease.pair.generation }) },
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
    any { reconcileRecord(pub), repairMarker(pub) },
    nondet answer = ledger.answers.keys().oneOf()
    retrySend(answer),
    any { recreateLeaseBucket, recoveryDone },
  }
}
