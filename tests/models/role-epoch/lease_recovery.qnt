// Recovery of retained evidence: the stream restored below old messages, the lease bucket
// recreated empty or restored with the stream, then reconciliation while admission waits, in this
// order. Each orphan copy, a received one too, gets its record back with unknown read state. Each
// record keeps the decision that it holds or that a marker, a dead-letter record or a sender notice
// names, owed where a write of it is missing: first the records whose copy is kept, so that the
// evidence of the others knows which copies are undecided, and after the pending decisions the
// refusals, whose markers no position may carry past another's. A decision whose copy is gone keeps
// its reason and notice id and gets one piece of current-history evidence: a lost marker, which
// becomes its coordinate, or its own sequence where its project keeps an undecided copy. A
// completed record whose copy is gone and that nothing names is lost. Only then does the role serve, and each owed decision waits for its project's free slot and for the earlier copies. A
// retry of a publication whose record and copy were both lost is decided fresh under the new
// generation.
module lease_recovery {
  import role_epoch.* from "./role_epoch"
  import lease_log.* from "./lease_log"
  import lease_replica.* from "./lease_replica"
  import lease_receipts.* from "./lease_receipts"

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
        slot: if (pr.slot.kind == "expired" or pr.slot.kind == "lost") { ...pr.slot, marker: markedAs(m, pr.slot.pub, pr.slot.kind) } else pr.slot,
      }
    }),
    rev: l.rev + 1,
  }

  // Handled progress or the descriptor passed s, so no evidence at s is needed. Sequence 0 is no
  // place: a decision whose record names none has no evidence yet.
  pure def passed(pr: Project, s: int): bool = s > 0 and (s <= pr.handled or covers(pr.range, s))
  // The lease shows the message at s decided.
  pure def decidedAt(pr: Project, s: int): bool = passed(pr, s) or s <= pr.floor or (pr.slot.kind != "" and pr.slot.seq == s)
  // The current history keeps a copy of p that neither the lease nor its record's owed decision
  // shows decided.
  pure def undecidedKept(l: Lease, m: Mailbox, b: Bucket, p: str): bool = presentData(m, p).exists(s => not(decidedAt(l.projects.get(p), s)) and owedKind(b, m, s) == "")
  // The current history keeps pub's copy that lay at original.
  pure def copyKept(m: Mailbox, pub: int, original: Position): bool =
    isData(m, original.seq) and m.entries.get(original.seq).present and m.entries.get(original.seq).pub == pub and m.entries.get(original.seq).history == original.history

  // The evidence that a decision without its copy needs: the kind of the marker to store next, ""
  // for none, and the sequence that becomes the decision's coordinate, 0 where it keeps its own.
  type Placed = { store: str, at: int }
  pure val IN_PLACE: Placed = { store: "", at: 0 }
  // A decision commits only once every earlier copy of its project is decided. So where the history
  // keeps an undecided copy, a decided copy at or below the restored tail was removed after its
  // decision: its own sequence stands, and no marker above the tail may carry the floor or the
  // position past the undecided copy. A loss names no sequence and always takes a marker. A marker
  // that an earlier send of the publication left serves too: the stream answers another one under
  // its id as a duplicate. Sequence 0 is a decision whose record names no copy: it has no sequence
  // of its own to keep, so any marker under its id is its coordinate.
  pure def placeOf(l: Lease, m: Mailbox, b: Bucket, p: str, pub: int, kind: str, s: int): Placed = {
    val held = markersOf(m, pub, kind, NOWHERE)
    val own = kind != "lost" and s > 0 and s <= m.base and undecidedKept(l, m, b, p)
    if (held != Set()) { store: "", at: if (s == 0 or (m.entries.get(maxOf(held)).kind != "marker" and (not(own) or maxOf(held) == s))) maxOf(held) else 0 }
    else if (own) { store: if (kind == "expired") "marker" else "", at: 0 }
    else { store: if (kind == "expired") "bound" else "loss", at: m.tail + 1 }
  }
  pure def positionOf(m: Mailbox, d: Placed): Position = { seq: d.at, history: if (d.store != "") m.history else m.entries.get(d.at).history }
  // The mailbox once the evidence d of a decision on pub is stored.
  pure def withEvidence(m: Mailbox, p: str, pub: int, d: Placed): Mailbox =
    if (d.store == "") m else { ...m, tail: m.tail + 1, entries: m.entries.put(m.tail + 1, markerEntry(p, pub, d.store, m.tail + 1, m.history)) }

  // The evidence of p's pending decision, whose copy is gone from above the handled position.
  pure def slotPlace(l: Lease, m: Mailbox, b: Bucket, p: str): Placed = {
    val pr = l.projects.get(p)
    val sl = pr.slot
    if (sl.kind == "" or (sl.kind != "lost" and (passed(pr, sl.seq) or (isData(m, sl.seq) and m.entries.get(sl.seq).pub == sl.pub)))) IN_PLACE
    else placeOf(l, m, b, p, sl.pub, sl.kind, sl.seq)
  }
  // The pending decision d moves to its marker, which the slot or the record does not name yet.
  pure def slotMoves(m: Mailbox, b: Bucket, sl: Slot, d: Placed): bool = {
    val r = if (b.records.keys().contains(sl.pub)) b.records.get(sl.pub) else openRecord("", 0, 0)
    d.at > 0 and sl.kind != "lost" and (d.at != sl.seq or (r.project != "" and { seq: r.seq, history: r.history } != positionOf(m, d)))
  }
  pure def slotDue(l: Lease, m: Mailbox, b: Bucket, p: str): bool = {
    val d = slotPlace(l, m, b, p)
    d.store != "" or slotMoves(m, b, l.projects.get(p).slot, d)
  }

  // No decision of pub is in its record yet.
  pure def undecided(r: Record): bool = Set("open", "accepting").contains(r.state)
  // The record of pub names no copy: its send was not completed, and the copy is gone.
  pure def placeless(m: Mailbox, b: Bucket, pub: int): bool = {
    val r = b.records.get(pub)
    r.bound or (r.state == "accepting" and not(copyKept(m, pub, r.original)))
  }
  // The decision that another store names for the undecided record of pub, or "". A dead-letter
  // record names only a copy, so it tells of a send whose copy the record or a notice names.
  pure def namedElsewhere(l: Lease, m: Mailbox, b: Bucket, pub: int): str = {
    val r = b.records.get(pub)
    val pr = l.projects.get(r.project)
    val kept = copyKept(m, pub, r.original)
    val told = noticesOf(m, pub, r.original).map(n => n.reason)
    if (markersOf(m, pub, "expired", r.original) != Set()) "expired"
    else if (deadLettersOf(m, pub, r.original) != Set() and not(placeless(m, b, pub))) "refused"
    else if (told.contains("lost") and not(kept)) "lost"
    else if (told.contains("expired")) "expired"
    else if (told.contains("refused")) "refused"
    else if (markersOf(m, pub, "lost", r.original) != Set() and not(kept)) "lost"
    else if (not(placeless(m, b, pub)) and (covers(pr.range, r.original.seq) or (kept and r.original.seq <= pr.floor and not(passed(pr, r.original.seq))))) "expired"
    else ""
  }
  // The decision that recovery keeps or makes for the record of pub, or "" where its project's slot
  // holds it, a receipt settled it, its copy is kept undecided, or its send is not completed yet and
  // nothing names a decision, which the service goes on with once it serves.
  pure def decisionOf(l: Lease, m: Mailbox, b: Bucket, pub: int): str = {
    val r = b.records.get(pub)
    val sl = l.projects.get(r.project).slot
    val named = namedElsewhere(l, m, b, pub)
    if ((sl.kind != "" and sl.pub == pub) or Set("handled", "cancelled").contains(r.state)) ""
    else if (not(undecided(r))) r.state
    else if (named != "") named
    else if (r.state == "accepting" or copyKept(m, pub, r.original)) ""
    else "lost"
  }
  // Who a refusal of pub's copy names: the refuser of its stored dead-letter record.
  pure def refuserOf(m: Mailbox, b: Bucket, pub: int, kind: str): Refuser =
    if (kind == "refused") deadLettersOf(m, pub, b.records.get(pub).original).fold(NOBODY, (_, x) => x.by) else NOBODY
  // Its notice nonce: the record's, else a stored notice's, else its marker's, else a new one.
  pure def nonceOf(m: Mailbox, b: Bucket, g: Ledger, pub: int, kind: str): int = {
    val r = b.records.get(pub)
    val told = noticesOf(m, pub, r.original).filter(n => n.reason == kind).map(n => n.nonce)
    if (not(undecided(r))) decisionOn(g, pub).nonce
    else if (told != Set()) maxOf(told)
    else if (markersOf(m, pub, kind, r.original) != Set()) maxOf(g.decisions.filter(d => d.pub == pub and d.kind == kind).map(d => d.nonce))
    else b.nonce + 1
  }
  pure def recordPlace(l: Lease, m: Mailbox, b: Bucket, pub: int): Placed = {
    val r = b.records.get(pub)
    val kind = decisionOf(l, m, b, pub)
    val pr = l.projects.get(r.project)
    val passedAlready = passed(pr, r.seq) and not(r.state == "accepting" and placeless(m, b, pub))
    if (kind == "" or (kind == "lost" and r.state == "lost" and passedAlready) or (kind != "lost" and (copyKept(m, pub, r.original) or passedAlready))) IN_PLACE
    else placeOf(l, m, b, r.project, pub, kind, if (placeless(m, b, pub)) 0 else r.seq)
  }
  // The record of pub as recovery leaves it. A decision is owed until its place in the lease, its
  // notice and, for an expiry above the handled position, its marker are there. A decision that the
  // descriptor covers was told before its copy was removed, and owes nothing again, and neither does
  // one whose copy no record names, once its sender was told.
  pure def recovered(l: Lease, m: Mailbox, b: Bucket, g: Ledger, pub: int): Record = {
    val r = b.records.get(pub)
    val pr = l.projects.get(r.project)
    val kind = decisionOf(l, m, b, pub)
    val d = recordPlace(l, m, b, pub)
    val at = if (d.at > 0) positionOf(m, d) else { seq: r.seq, history: r.history }
    val nonce = nonceOf(m, b, g, pub, kind)
    val untold = not(m.notices.exists(n => n.pub == pub and n.reason == kind and (n.nonce == nonce or n.original == r.original)))
    val bound = placeless(m, b, pub)
    val unmarked = kind == "expired" and copyKept(m, pub, r.original) and not(passed(pr, r.seq)) and markersOf(m, pub, kind, r.original) == Set()
    val owed = if (kind == "lost") untold
      else not(covers(pr.range, at.seq) or (bound and (not(untold) or kind == "refused"))) and (untold or r.owed or undecided(r) or not(decidedAt(pr, at.seq)) or unmarked)
    if (kind == "") r
    else {
      ...r, state: kind, seq: at.seq, history: at.history, ended: r.ended or kind == "lost" or not(owed), bound: bound, owed: owed,
      origin: if (kind != "lost") "" else if (r.origin != "") r.origin else "recovery",
    }
  }

  // The turn of the record of pub: 0 with a decision and a kept copy, 1 with a refusal whose copy is
  // gone, and 2 for every other.
  pure def turnOf(l: Lease, m: Mailbox, b: Bucket, pub: int): int =
    if (decisionOf(l, m, b, pub) == "") 2 else if (copyKept(m, pub, b.records.get(pub).original)) 0 else if (decisionOf(l, m, b, pub) == "refused") 1 else 2

  // The work of each class, which recovery takes class by class and, within a class, in the
  // service's order: projects by name, records by turn and publication, copies by sequence.
  pure def recordDue(l: Lease, m: Mailbox, b: Bucket, g: Ledger, pub: int): bool = recordPlace(l, m, b, pub).store != "" or recovered(l, m, b, g, pub) != b.records.get(pub)
  // A decided copy whose record was purged owes nothing and gets none back.
  pure def orphanAt(l: Lease, m: Mailbox, b: Bucket, s: int): bool = {
    val e = m.entries.get(s)
    isData(m, s) and e.present and not(b.records.keys().contains(e.pub)) and not(b.purged.contains(e.pub) and decidedAt(l.projects.get(e.project), s))
  }
  pure def slotLeft(l: Lease, m: Mailbox, b: Bucket): bool = PROJECTS.exists(p => slotDue(l, m, b, p))
  pure def recordLeft(l: Lease, m: Mailbox, b: Bucket, g: Ledger): bool = b.records.keys().exists(pub => recordDue(l, m, b, g, pub))
  // The record of another publication comes before pub's, or before every one of turn t.
  pure def recordAhead(l: Lease, m: Mailbox, b: Bucket, g: Ledger, t: int, pub: int): bool =
    b.records.keys().exists(q => recordDue(l, m, b, g, q) and (turnOf(l, m, b, q) < t or (turnOf(l, m, b, q) == t and q < pub)))
  pure def orphanLeft(l: Lease, m: Mailbox, b: Bucket): bool = m.entries.keys().exists(s => orphanAt(l, m, b, s))

  // The host's positions clamped to the recovered tail t, so it delivers the new history's markers.
  pure def clampedHost(h: Host, t: int): Host = { ...h, position: h.position.keys().mapBy(p => if (h.position.get(p) < t) h.position.get(p) else t) }

  // Each recovery is a move, which advances the generation object outside the bucket to g.
  pure def advanced(w: World, g: int): World = { ...w, object: { ...w.object, generation: g } }

  // The stream comes back with tail t, as a new stream history, while the lease bucket stays. The
  // service reconciles inside a generation move, so an Active lease's generation rises.
  action restoreStream(t: int): bool = {
    val m = restored(mailbox, t)
    val l = clamped(lease, m, t)
    val g = world.object.generation + 1
    val n = {
      ...now,
      mailbox: m,
      lease: if (lease.state == "active") { ...l, pair: { ...l.pair, generation: g } } else l,
      bucket: leftBehind(bucket, l),
      world: { ...advanced(world, g), host: clampedHost(world.host, t) },
      ledger: { ...ledger, older: liveDecisions(ledger) },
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

  // The lease bucket is made again, empty, while the stream stays; a removed copy leaves no trace of
  // the decision that let the sweep remove it. A role whose streams prove an earlier lease, also
  // with no mail left, gets a vacant lease of the next generation at count 0, on the listener side,
  // legacy conservative, with zero project states; any other gets no lease. Every decision the
  // bucket held is lost with it, so a publication's copy can be decided again.
  action recreateLeaseBucket: bool = {
    val retained = leaseEvidence(mailbox)
    val g = world.object.generation + 1
    val l = recoveredLease(g)
    val n = {
      ...now,
      lease: if (retained) l else ABSENT_LEASE,
      mailbox: { ...mailbox, entries: mailbox.entries.keys().filter(s => mailbox.entries.get(s).present).mapBy(s => mailbox.entries.get(s)) },
      bucket: { ...bucket, purged: Set(), left: Set(), silent: Set(), records: Map() },
      world: advanced(world, g),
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
  // t. Decisions the copy does not hold are lost with the newer lease state, so the read state of
  // each record that the copy does not show ended is unknown.
  action restoreBoth(t: int): bool = {
    val back = world.snapshot
    val m = restored(mailbox, t)
    val g = world.object.generation + 1
    val l = clamped(back.lease, m, t)
    val kept = { ...ledger, erased: ledger.erased.union(ledger.decisions).exclude(back.decisions) }
    all {
      not(replicas.recovering),
      t >= 1,
      t < mailbox.tail,
      grant({
        ...now,
        lease: { ...l, pair: { generation: g, count: back.lease.pair.count }, rev: lease.rev + 1 },
        bucket: leftBehind({ ...bucket, purged: back.bucket.purged, records: back.bucket.records.keys().mapBy(pub => {
          val r = back.bucket.records.get(pub)
          { ...r, uncertain: r.uncertain or not(r.ended) }
        }) }, l),
        mailbox: m,
        world: { ...advanced(world, g), host: clampedHost(world.host, t) },
        ledger: { ...kept, older: liveDecisions(kept) },
        replicas: { ...replicas, recovering: true },
        outcome: { ...outcomeOf("restoreBoth", "recovering", lease), seq: t },
      }),
    }
  }

  // A pending decision whose copy is gone keeps its reason and nonce and gets its evidence, stored
  // once. Where that is a lost marker, the slot and the record take the marker's coordinates: an
  // expiry's floor rises to it, and a refusal's position move passes it, never the copy's old
  // sequence. Evidence that moves nothing writes no lease key.
  action pendingEvidence(p: str): bool = {
    val pr = lease.projects.get(p)
    val sl = pr.slot
    val d = slotPlace(lease, mailbox, bucket, p)
    val moves = slotMoves(mailbox, bucket, sl, d)
    val seen = { ...sl, marker: sl.kind != "refused" or sl.marker }
    all {
      replicas.recovering,
      not(orphanLeft(lease, mailbox, bucket)),
      not(recordAhead(lease, mailbox, bucket, ledger, 1, 0)),
      slotDue(lease, mailbox, bucket, p),
      not(PROJECTS.exists(q => PROJECT_RANK.get(q) < PROJECT_RANK.get(p) and slotDue(lease, mailbox, bucket, q))),
      d.store == "" or mailbox.tail < MAX_SEQ,
      commit({
        ...now,
        mailbox: withEvidence(mailbox, p, sl.pub, d),
        bucket: if (moves and bucket.records.keys().contains(sl.pub)) { ...bucket, records: bucket.records.setBy(sl.pub, r => { ...r, seq: d.at, history: positionOf(mailbox, d).history }) } else bucket,
        lease: if (moves) setProject(lease, p, { ...pr, floor: if (sl.kind == "expired") max2(pr.floor, d.at) else pr.floor, slot: { ...seen, seq: d.at } })
        else slotSeen(lease, p, seen),
        outcome: { ...outcomeOf("pendingEvidence", "stored", lease), project: p, seq: if (moves) d.at else sl.seq, pub: sl.pub },
      }),
    }
  }

  // A record keeps the decision that it holds or that another store names, with its evidence, or is
  // ended lost with one lost marker where its copy is gone and nothing names a decision. A decision
  // that the ledger lost with the bucket is live again under the nonce that survives, with unknown
  // read state. Old coordinates give no floor, position or coverage. The write goes into the new
  // generation, so the record is not left behind, and one that leaves the decision owed writes the lease
  // again.
  action reconcileRecord(pub: int): bool = {
    val r = bucket.records.get(pub)
    val d = recordPlace(lease, mailbox, bucket, pub)
    val kind = decisionOf(lease, mailbox, bucket, pub)
    val nonce = nonceOf(mailbox, bucket, ledger, pub, kind)
    val after = recovered(lease, mailbox, bucket, ledger, pub)
    all {
      replicas.recovering,
      not(orphanLeft(lease, mailbox, bucket)),
      turnOf(lease, mailbox, bucket, pub) == 0 or not(slotLeft(lease, mailbox, bucket)),
      recordDue(lease, mailbox, bucket, ledger, pub),
      not(recordAhead(lease, mailbox, bucket, ledger, turnOf(lease, mailbox, bucket, pub), pub)),
      d.store == "" or mailbox.tail < MAX_SEQ,
      commit({
        ...now,
        lease: if (after.owed and after != r) rewritten(lease) else lease,
        mailbox: withEvidence(mailbox, r.project, pub, d),
        bucket: { ...heard(bucket, pub), nonce: max2(bucket.nonce, nonce), records: bucket.records.set(pub, after) },
        ledger: if (undecided(r)) decidedAs(ledger, { ...decision(pub, r.project, kind, if (kind == "refused") "" else "unknown", nonce), by: refuserOf(mailbox, bucket, pub, kind) }) else ledger,
        outcome: { ...outcomeOf("reconcileRecord", kind, lease), project: r.project, seq: r.seq, pub: pub },
      }),
    }
  }

  // A retained copy with no admission record gets its record rebuilt from its wrapper, completed and
  // with its index key, and with unknown read state. It counts as answered only from the recovery's end.
  action reconcileOrphan(s: int): bool = {
    val e = mailbox.entries.get(s)
    all {
      replicas.recovering,
      orphanAt(lease, mailbox, bucket, s),
      not(mailbox.entries.keys().exists(t => t < s and orphanAt(lease, mailbox, bucket, t))),
      commit({
        ...now,
        mailbox: { ...mailbox, entries: mailbox.entries.setBy(s, x => { ...x, indexed: true }) },
        bucket: { ...bucket, records: bucket.records.put(e.pub, { ...openRecord(e.project, s, e.history), generation: lease.pair.generation, uncertain: true, rebuilt: true }) },
        outcome: { ...outcomeOf("reconcileOrphan", "rebuilt", lease), project: e.project, seq: s, pub: e.pub },
      }),
    }
  }

  // Reconciliation ends, and the role serves, once no class has work left: readiness waits for
  // the evidence and the owed decisions in their records, and for no notice. Each record that the
  // recovery rebuilt then counts as answered.
  action recoveryDone: bool = all {
    replicas.recovering,
    not(slotLeft(lease, mailbox, bucket)),
    not(recordLeft(lease, mailbox, bucket, ledger)),
    not(orphanLeft(lease, mailbox, bucket)),
    commit({
      ...now,
      bucket: { ...bucket, records: bucket.records.keys().mapBy(pub => {
        val r = bucket.records.get(pub)
        if (r.rebuilt) { ...r, answered: true, rebuilt: false } else r
      }) },
      replicas: { ...replicas, recovering: false },
      outcome: outcomeOf("recoveryDone", "serving", lease),
    }),
  }

  // A record's owed decision goes back into its project's free slot as it was committed, once no
  // earlier copy of the project is undecided, and an expiry that the lease does not show raises the
  // floor to its sequence; the ordinary pending-notice pass stores what is missing and clears the
  // slot. A loss names no sequence and waits for no copy.
  action installOwed(pub: int): bool = {
    val r = bucket.records.get(pub)
    val pr = lease.projects.get(r.project)
    val d = decisionOn(ledger, pub)
    val undecided = r.state != "lost" and not(decidedAt(pr, r.seq))
    all {
      not(replicas.recovering),
      lease.state == "active",
      r.owed,
      pr.slot.kind == "",
      not(undecided and prefixBlocked(mailbox, pr, r.project, r.seq)),
      commit({
        ...now,
        lease: setProject(lease, r.project, {
          ...pr,
          floor: if (undecided and r.state == "expired") r.seq else pr.floor,
          slot: {
            kind: r.state,
            seq: if (r.state == "lost") 0 else r.seq,
            pub: pub,
            readState: d.readState,
            nonce: d.nonce,
            marker: if (r.state == "refused") deadLettersOf(mailbox, pub, r.original) != Set() else markedAs(mailbox, pub, r.state),
            notice: mailbox.notices.exists(n => n.pub == pub and n.nonce == d.nonce),
            by: d.by,
          },
        }),
        outcome: { ...outcomeOf("installOwed", "installed", lease), project: r.project, pub: pub },
      }),
    }
  }

  // A sender retries a publication it got an answer for, or one that ended lost: the answer from its
  // record when the copy is stored or a lost marker stands in for it, a loss at once when the
  // old-record rule ended the record, a loss when recovery ended it and that loss's own notice is
  // stored, whether its slot is clear or not, no answer before it is, and a fresh decision when
  // recovery lost both record and copy.
  action retrySend(pub: int): bool = {
    // A silent record is none to a retry, whose send is then a new one.
    val previous = if (bucket.records.keys().contains(pub) and not(bucket.silent.contains(pub))) bucket.records.get(pub) else { ...openRecord("", 0, 0), generation: 0 }
    val p = if (previous.project != "") previous.project else ledger.answers.get(pub).project
    val s = mailbox.tail + 1
    // The stream takes a second copy of an id only 72 hours after the first.
    val b = heard(windowPassed(bucket), pub)
    all {
      not(replicas.recovering),
      ledger.answers.keys().contains(pub) or previous.state == "lost",
      seqOf(mailbox, pub) == 0 or previous.project != "",
      if (previous.project != "" and seqOf(mailbox, pub) > 0) commit({
        ...now,
        bucket: { ...bucket, records: bucket.records.setBy(pub, r => { ...r, answered: true }) },
        outcome: { ...outcomeOf("retrySend", "stored", lease), project: p, seq: seqOf(mailbox, pub), pub: pub, generation: lease.pair.generation },
      })
      else if (previous.state == "lost" and previous.origin == "recovery" and previous.owed and not(mailbox.notices.exists(n => n.pub == pub and n.nonce == decisionOn(ledger, pub).nonce))) commit({
        ...now,
        outcome: { ...outcomeOf("retrySend", "unavailable", lease), project: p, pub: pub },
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
        lease.state == "active",
        s <= MAX_SEQ,
        commit({
          ...now,
          lease: rewritten(lease),
          mailbox: { ...mailbox, tail: s, entries: mailbox.entries.put(s, { ...storedCopy(p, pub, mailbox.history), indexed: true }) },
          bucket: { ...b, records: b.records.put(pub, { ...openRecord(p, s, mailbox.history), generation: lease.pair.generation, answered: true }) },
          ledger: { ...ledger, erased: ledger.erased.union(ledger.decisions.filter(d => d.pub == pub)), answers: ledger.answers.put(pub, { seq: s, history: mailbox.history, generation: lease.pair.generation, project: p }) },
          outcome: { ...outcomeOf("retrySend", "stored", lease), project: p, seq: s, pub: pub },
        }),
      },
    }
  }

  action owedStep = {
    nondet pub = bucket.records.keys().oneOf()
    installOwed(pub)
  }

  action recoveryStep = any {
    nondet seq = mailbox.entries.keys().oneOf()
    any { restoreStream(seq), restoreBoth(seq), reconcileOrphan(seq) },
    nondet pub = bucket.records.keys().oneOf()
    any { reconcileRecord(pub), installOwed(pub) },
    nondet answer = ledger.answers.keys().union(bucket.records.keys()).oneOf()
    retrySend(answer),
    nondet project = PROJECTS.oneOf()
    pendingEvidence(project),
    any { recreateLeaseBucket, recoveryDone },
  }
}
