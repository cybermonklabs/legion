// The one-holder model of role_epoch with the role lease: today's claims, their migration to the
// lease and every lease concern, joined under one step. Each trace keeps one focus, chosen at its
// start, so that its steps reach that concern's schedules within the depth that the checks
// simulate: today's claims alone, activation, generations, receipts, expiry, recipient refusal,
// retention, recovery, input claims, legacy exposure, a prefix continuation, forwards, CONTROL,
// suspend marks or mark reads.
module role_epoch_lease_steps {
  import role_epoch.* from "./role_epoch"
  import lease_log.* from "./lease_log"
  import lease_replica.* from "./lease_replica"
  import lease_activation.* from "./lease_activation"
  import lease_claims.* from "./lease_claims"
  import lease_generation.* from "./lease_generation"
  import lease_receipts.* from "./lease_receipts"
  import lease_expiry.* from "./lease_expiry"
  import lease_refusal.* from "./lease_refusal"
  import lease_retention.* from "./lease_retention"
  import lease_delivery.* from "./lease_delivery"
  import lease_recovery.* from "./lease_recovery"
  import lease_inputs.* from "./lease_inputs"
  import lease_scan.* from "./lease_scan"
  import lease_mark_log.* from "./lease_mark_log"
  import lease_marks.* from "./lease_marks"
  import lease_mark_schedules.* from "./lease_mark_schedules"
  import lease_forward.* from "./lease_forward"
  import lease_control.* from "./lease_control"
  import lease_control_state.* from "./lease_control_state"
  import lease_safety as P from "./lease_safety"

  pure val FOCI = ["legacy", "migrate", "generation", "receipts", "expiry", "refusal", "retain", "recover", "inputs", "owner", "exposure", "scan", "forward", "control"]
  pure val MARK_FOCI = Set("suspend", "markread")

  // The concern a trace exercises.
  var focus: str

  pure val HOLDER_LEASE: Lease = activeLease("s1", FIRST_PAIR)
  pure def copies(spec: List[(str, int)]): int -> Entry = spec.indices().map(i => i + 1).mapBy(s => copyEntry(spec[s - 1]._1, s, spec[s - 1]._2))
  pure def openRecords(m: Mailbox): int -> Record =
    m.entries.keys().filter(s => isData(m, s)).map(s => m.entries.get(s).pub).mapBy(pub => { ...openRecord(m.entries.get(seqOf(m, pub)).project, seqOf(m, pub), m.history), answered: true })

  // Activation and today's claims: the role has no lease and its listener gate is open.
  pure val MIGRATE_NOW: Now = {
    val n = servingNow(ABSENT_LEASE, EMPTY_MAILBOX, Map(), 0)
    { ...n, world: { ...n.world, listener: "open" }, ledger: { ...n.ledger, pairs: [] } }
  }

  // The same, with the first generation's forward record at its start.
  pure val FORWARD_NOW: Now = { ...MIGRATE_NOW, forward: { ...NO_FORWARD, started: true } }

  pure val O1_MOVING: GenObject = { generation: 1, state: "moving", from: 0, stamp: NO_STAMP }
  pure val O2_MOVING: GenObject = { generation: 2, state: "moving", from: 1, stamp: FIRST_STAMP }
  pure val S2: Stamp = { kind: "serving", gen: 2, nonce: 1 }
  pure val O2_SERVING: GenObject = { generation: 2, state: "serving", from: 1, stamp: S2 }

  // Generation 2 serves after one move from generation 1.
  pure val GENERATION_SERVING_NOW: Now = {
    val l = activeLease("s1", { generation: 2, count: 1 })
    val b = {
      ...FIRST_BUCKET,
      generations: Map(1 -> { lease: true, complete: true, writes: Set(), rev: 1 }, 2 -> { lease: true, complete: true, writes: Set(), rev: 0 }),
      stamp: S2,
    }
    val n = servingNow(l, EMPTY_MAILBOX, Map(), 0)
    {
      ...n,
      bucket: b,
      world: { ...n.world, object: O2_SERVING, objects: Set(O1_MOVING, FIRST_OBJECT, O2_MOVING, O2_SERVING), snapshot: { lease: l, bucket: b, decisions: Set() } },
      ledger: { ...n.ledger, pairs: [FIRST_PAIR, l.pair] },
    }
  }

  // Generation 1 serves and an operator's advance has left the object moving to generation 2.
  pure val GENERATION_ADVANCED_NOW: Now = {
    val n = servingNow(HOLDER_LEASE, EMPTY_MAILBOX, Map(), 0)
    { ...n, world: { ...n.world, object: O2_MOVING, objects: Set(O1_MOVING, FIRST_OBJECT, O2_MOVING) } }
  }

  pure val RECEIPTS_NOW: Now = servingNow(HOLDER_LEASE, EMPTY_MAILBOX, Map(), 0)

  // Project a has three expired copies with their markers and notices, the last one not yet more
  // than 72 hours past its deadline; project b has an expired copy whose notice is pending and a
  // fresh copy, the mailbox subject's last record.
  pure val RETAIN_NOW: Now = {
    val m = {
      ...EMPTY_MAILBOX,
      tail: 8,
      entries: Map(
        1 -> copyEntry("a", 1, 2),
        2 -> markerEntry("a", 1, "marker", 2, 1),
        3 -> copyEntry("a", 2, 2),
        4 -> markerEntry("a", 2, "marker", 4, 1),
        5 -> copyEntry("b", 3, 2),
        6 -> copyEntry("a", 4, 1),
        7 -> markerEntry("a", 4, "marker", 7, 1),
        8 -> copyEntry("b", 5, 0),
      ),
      notices: Set(
        { pub: 1, nonce: 1, reason: "expired", readState: "unread", original: { seq: 1, history: 1 } },
        { pub: 2, nonce: 2, reason: "expired", readState: "unread", original: { seq: 3, history: 1 } },
        { pub: 4, nonce: 4, reason: "expired", readState: "unread", original: { seq: 6, history: 1 } },
      ),
    }
    val l = {
      ...HOLDER_LEASE,
      projects: Map(
        "a" -> { ...FRESH_PROJECT, floor: 6 },
        "b" -> { ...FRESH_PROJECT, floor: 5, slot: { ...EMPTY_SLOT, kind: "expired", seq: 5, pub: 3, readState: "unread", nonce: 3 } },
      ),
    }
    val records = openRecords(m).keys().mapBy(pub => { ...openRecords(m).get(pub), state: if (pub == 5) "open" else "expired", ended: pub != 3 and pub != 5 })
    val n = servingNow(l, m, records, 5)
    {
      ...n,
      bucket: { ...n.bucket, nonce: 4 },
      ledger: { ...n.ledger, decisions: Set(1, 2, 3, 4).map(pub => decision(pub, if (pub == 3) "b" else "a", "expired", "unread", pub)) },
    }
  }

  pure val FIRST_HOLDER: Refuser = { holder: "s1", pair: FIRST_PAIR }
  pure val DECIDED_AT_RECOVERY: Set[Decision] = Set(decision(1, "a", "handled", "", 0), decision(2, "a", "expired", "unread", 1))

  // Project a handled its first copy and has an expiry of its second pending without a marker;
  // project b's three copies are unsettled. The bucket's copy predates the last admission.
  pure val RECOVER_NOW: Now = {
    val m = { ...EMPTY_MAILBOX, tail: 5, entries: copies([("a", 0), ("a", 0), ("b", 0), ("b", 0), ("b", 0)]) }
    val l = {
      ...HOLDER_LEASE,
      projects: Map(
        "a" -> { ...FRESH_PROJECT, handled: 1, floor: 2, slot: { ...EMPTY_SLOT, kind: "expired", seq: 2, pub: 2, readState: "unread", nonce: 1 } },
        "b" -> FRESH_PROJECT,
      ),
    }
    val records = openRecords(m).keys().mapBy(pub => { ...openRecords(m).get(pub), state: if (pub == 1) "handled" else if (pub == 2) "expired" else "open", ended: pub == 1 })
    val n = servingNow(l, m, records, 5)
    {
      ...n,
      world: {
        ...n.world,
        snapshot: { lease: l, bucket: { ...n.bucket, records: records.keys().exclude(Set(5)).mapBy(pub => records.get(pub)) }, decisions: DECIDED_AT_RECOVERY },
        host: { ...n.world.host, position: Map("a" -> 1, "b" -> 4) },
      },
      ledger: {
        ...n.ledger,
        decisions: DECIDED_AT_RECOVERY,
        answers: records.keys().mapBy(pub => { seq: pub, history: 1, generation: 1, project: records.get(pub).project }),
      },
    }
  }

  // The bucket's copy holds project a's expiry and project b's refusal of their first copies, both
  // pending. Since then both were settled and later receipts passed them, the sweep removed every
  // passed copy, no expiry marker is left, and each project keeps one unread copy.
  pure val SWEPT_NOW: Now = {
    val stored = copies([("a", 0), ("b", 0), ("a", 0), ("b", 0), ("a", 0), ("b", 0), ("a", 0)])
    val m = {
      ...EMPTY_MAILBOX,
      tail: 7,
      entries: stored.keys().mapBy(s => { ...stored.get(s), present: s > 4 }),
      deadLetters: Set({ pub: 2, seq: 2, history: 1, by: FIRST_HOLDER }),
      notices: Set(
        { pub: 1, nonce: 1, reason: "expired", readState: "unread", original: { seq: 1, history: 1 } },
        { pub: 2, nonce: 2, reason: "refused", readState: "", original: { seq: 2, history: 1 } },
      ),
    }
    val settled = {
      ...HOLDER_LEASE,
      projects: Map("a" -> { ...FRESH_PROJECT, handled: 3, floor: 1 }, "b" -> { ...FRESH_PROJECT, handled: 4 }),
    }
    val pending = {
      ...HOLDER_LEASE,
      projects: Map(
        "a" -> { ...FRESH_PROJECT, floor: 1, slot: { ...EMPTY_SLOT, kind: "expired", seq: 1, pub: 1, readState: "unread", nonce: 1 } },
        "b" -> { ...FRESH_PROJECT, slot: { ...EMPTY_SLOT, kind: "refused", seq: 2, pub: 2, nonce: 2, by: FIRST_HOLDER } },
      ),
    }
    val records = openRecords(m).keys().mapBy(pub => { ...openRecords(m).get(pub), state: if (pub == 1) "expired" else if (pub == 2) "refused" else if (pub < 5) "handled" else "open", ended: pub < 5 })
    val decisions = Set(decision(1, "a", "expired", "unread", 1), { ...decision(2, "b", "refused", "", 2), by: FIRST_HOLDER })
    val n = servingNow(settled, m, records, 7)
    {
      ...n,
      bucket: { ...n.bucket, nonce: 2 },
      world: {
        ...n.world,
        snapshot: { lease: pending, bucket: { ...n.bucket, nonce: 2, records: Set(1, 2).mapBy(pub => { ...records.get(pub), ended: false }) }, decisions: decisions },
        host: { ...n.world.host, position: Map("a" -> 3, "b" -> 4) },
      },
      ledger: {
        ...n.ledger,
        decisions: decisions.union(Set(decision(3, "a", "handled", "", 0), decision(4, "b", "handled", "", 0))),
        answers: records.keys().mapBy(pub => { seq: pub, history: 1, generation: 1, project: records.get(pub).project }),
      },
    }
  }

  // The bucket's copy holds three undecided records and predates the fourth. Since then project a's
  // first copy was received and its second expired, and project b's first was refused; each decision
  // stored its evidence and its notice, and project b keeps one unread copy.
  pure val DECIDED_NOW: Now = {
    val m = {
      ...EMPTY_MAILBOX,
      tail: 5,
      entries: copies([("a", 1), ("a", 1), ("b", 0), ("a", 0), ("b", 0)]).setBy(4, _ => markerEntry("a", 2, "marker", 4, 1)),
      deadLetters: Set({ pub: 3, seq: 3, history: 1, by: FIRST_HOLDER }),
      notices: Set(
        { pub: 2, nonce: 1, reason: "expired", readState: "unread", original: { seq: 2, history: 1 } },
        { pub: 3, nonce: 2, reason: "refused", readState: "", original: { seq: 3, history: 1 } },
      ),
    }
    val l = { ...HOLDER_LEASE, projects: Map("a" -> { ...FRESH_PROJECT, handled: 1, floor: 2 }, "b" -> { ...FRESH_PROJECT, handled: 3 }) }
    val open = openRecords(m)
    val records = open.keys().mapBy(pub => { ...open.get(pub), state: if (pub == 1) "handled" else if (pub == 2) "expired" else if (pub == 3) "refused" else "open", ended: pub < 4 })
    val n = servingNow(l, m, records, 5)
    {
      ...n,
      bucket: { ...n.bucket, nonce: 2 },
      world: {
        ...n.world,
        snapshot: { lease: HOLDER_LEASE, bucket: { ...n.bucket, nonce: 2, records: Set(1, 2, 3).mapBy(pub => open.get(pub)) }, decisions: Set() },
        host: { ...n.world.host, position: Map("a" -> 1, "b" -> 3) },
      },
      ledger: {
        ...n.ledger,
        decisions: Set(decision(1, "a", "handled", "", 0), decision(2, "a", "expired", "unread", 1), { ...decision(3, "b", "refused", "", 2), by: FIRST_HOLDER }),
        answers: records.keys().mapBy(pub => { seq: pub, history: 1, generation: 1, project: records.get(pub).project }),
      },
    }
  }

  // Project a has three fresh copies and no input claim yet.
  pure val INPUTS_NOW: Now = {
    val m = { ...EMPTY_MAILBOX, tail: 3, entries: copies([("a", 0), ("a", 0), ("a", 0)]) }
    servingNow(HOLDER_LEASE, m, openRecords(m), 3)
  }

  // The same, with attempt x1 of s1 holding project a's O at its first copy.
  pure val INPUTS_CLAIMED_NOW: Now = {
    val pr = { ...HOLDER_LEASE.projects.get("a"), exposed: 1, owner: { attempt: "x1", session: "s1", seq: 1 } }
    val l = { ...HOLDER_LEASE, projects: HOLDER_LEASE.projects.set("a", pr), rev: HOLDER_LEASE.rev + 1 }
    val x1 = { session: "s1", pair: l.pair, pub: 1, seq: 1, project: "a", state: "authorized" }
    { ...INPUTS_NOW, lease: l, world: { ...INPUTS_NOW.world, attempts: Map("x1" -> x1) } }
  }

  // The same after attempt x2 claimed project a's first copy in place of x1, which still runs,
  // and joined without admission: K keeps x1's exposure.
  pure val INPUTS_REPLACED_NOW: Now = {
    val pr = { ...HOLDER_LEASE.projects.get("a"), exposed: 1, uncertain: 1, owner: { attempt: "x2", session: "s1", seq: 1 } }
    val l = { ...HOLDER_LEASE, projects: HOLDER_LEASE.projects.set("a", pr), rev: HOLDER_LEASE.rev + 2 }
    val x1 = { session: "s1", pair: l.pair, pub: 1, seq: 1, project: "a", state: "authorized" }
    { ...INPUTS_NOW, lease: l, world: { ...INPUTS_NOW.world, attempts: Map("x1" -> x1, "x2" -> { ...x1, state: "ended" }) } }
  }

  // The same, while legacy conservatism applies and the old exposure gate is open.
  pure val EXPOSURE_NOW: Now = {
    val l = { ...HOLDER_LEASE, conservative: true }
    { ...INPUTS_NOW, lease: l, world: { ...INPUTS_NOW.world, gate: "open", snapshot: { ...INPUTS_NOW.world.snapshot, lease: l } } }
  }

  // Project a's fresh copy lies behind the markers of its two settled expiries, which a scan reads
  // one page each, and behind two copies of project b.
  pure val SCAN_NOW: Now = {
    val m = {
      ...EMPTY_MAILBOX,
      tail: 7,
      entries: copies([("a", 1), ("a", 1), ("a", 0), ("a", 0), ("b", 0), ("b", 0), ("a", 0)])
        .setBy(3, _ => markerEntry("a", 1, "marker", 3, 1)).setBy(4, _ => markerEntry("a", 2, "marker", 4, 1)),
      notices: Set(
        { pub: 1, nonce: 1, reason: "expired", readState: "unread", original: { seq: 1, history: 1 } },
        { pub: 2, nonce: 2, reason: "expired", readState: "unread", original: { seq: 2, history: 1 } },
      ),
    }
    val l = { ...HOLDER_LEASE, projects: Map("a" -> { ...FRESH_PROJECT, floor: 2 }, "b" -> FRESH_PROJECT) }
    val open = openRecords(m)
    val records = open.keys().mapBy(pub => { ...open.get(pub), state: if (pub < 3) "expired" else "open", ended: pub < 3 })
    val n = servingNow(l, m, records, 7)
    {
      ...n,
      bucket: { ...n.bucket, nonce: 2 },
      ledger: { ...n.ledger, decisions: Set(decision(1, "a", "expired", "unread", 1), decision(2, "a", "expired", "unread", 2)) },
    }
  }

  pure val FIXTURES: str -> Set[Now] = Map(
    "legacy" -> Set(MIGRATE_NOW),
    "migrate" -> Set(MIGRATE_NOW),
    "generation" -> Set(GENERATION_SERVING_NOW, GENERATION_ADVANCED_NOW),
    "receipts" -> Set(RECEIPTS_NOW),
    "expiry" -> Set(RECEIPTS_NOW),
    "refusal" -> Set(RECEIPTS_NOW),
    "retain" -> Set(RETAIN_NOW),
    "recover" -> Set(RECOVER_NOW, SWEPT_NOW, DECIDED_NOW),
    "inputs" -> Set(INPUTS_NOW, INPUTS_CLAIMED_NOW, INPUTS_REPLACED_NOW),
    "owner" -> Set(INPUTS_CLAIMED_NOW, INPUTS_REPLACED_NOW),
    "exposure" -> Set(EXPOSURE_NOW),
    "scan" -> Set(SCAN_NOW),
    "forward" -> Set(FORWARD_NOW),
  )

  // A trace of focus f starts from today's claims at their start and the lease state start.
  action initWith(f: str, start: Now): bool = all {
    focus' = f,
    claimsInit,
    startLease(start),
  }

  action initFocus(f: str): bool = if (MARK_FOCI.contains(f)) all {
    focus' = f,
    initMarkCorpus(f),
    initControls,
  } else if (f == "control") {
    nondet stage = 0.to(4).oneOf()
    all { initWith(f, CONTROL_NOW), controls' = controlFixture(stage) }
  } else {
    nondet start = FIXTURES.get(f).oneOf()
    all { initWith(f, start), initControls }
  }

  action legacyStep = all { claimsNext, apply({ ...now, outcome: NO_OUTCOME }) }

  action receiptOnly = {
    nondet seq = mailbox.entries.keys().oneOf()
    receipt(seq)
  }

  action expireOnly = {
    nondet project = PROJECTS.oneOf()
    expire(project)
  }

  action claimOnly = {
    nondet who = LEASE_SESSIONS.oneOf()
    leaseClaim(who)
  }

  action focusStep = any {
    all { focus == "legacy", legacyStep },
    all { focus == "migrate", any { activationStep, claimStep, fenceStep, adapterCut, movingSendStep } },
    all { focus == "generation", any { generationStep, claimOnly } },
    all { focus == "receipts", any { sendStep, receiptStep, ageStep, claimOnly } },
    all { focus == "expiry", any { sendStep, ageStep, expiryStep, settleStep, receiptOnly, owedStep } },
    all { focus == "refusal", any { sendStep, ageStep, refusalStep, settleStep, expireOnly, receiptOnly } },
    all { focus == "retain", any { retentionStep, ageStep, settleStep, deliveryStep, claimStep, receiptOnly } },
    all { focus == "recover", any { recoveryStep, settleStep, sendStep, deliveryStep, refusalStep } },
    all { focus == "inputs", any { inputStep, ageStep, expireOnly, settleStep, receiptOnly, claimOnly, restorePreClaim, owedStep } },
    all { focus == "owner", any { inputStep, ageStep, expireOnly } },
    all { focus == "exposure", any { exposureStep, ageStep, expireOnly } },
    all { focus == "scan", any { scanStep, receiptOnly } },
    all { focus == "forward", any { forwardStep, forwardStep, any { prepare, quiesce, commitActivation } } },
  }

  action step = all {
    focus' = focus,
    if (focus == "control") controlStep
    else all { if (MARK_FOCI.contains(focus)) markCorpusStep else focusStep, keepControls },
  }

  // A write of the mark changes no lease. While the mark stands, only another session's hard claim
  // takes the role from its holder; once it is ended or absent, the presence rules judge the holder.
  val suspendMarkClaims = {
    val e = marks.last
    val took = lease.holder != e.holder or lease.process != e.process
    val claims = e.kind == "markClaim"
    val other = e.holder != "" and e.who != e.holder
    all {
      Set("markApply", "markRewrite", "markEnd", "markAbsent").contains(e.kind) implies (lease.pair == e.pair and lease.holder == e.holder and lease.rev == e.revision),
      (claims and other and e.holder == "s1" and e.owner.state == "standing" and took) implies e.mode == "hard",
      (e.kind == "markReap" and e.holder == "s1" and e.owner.state == "standing") implies not(took),
      (claims and other and e.mode == "soft" and markClear(e.owner) and e.read.state != "unknown") implies e.result == (if (presenceLive(e.presence)) "held" else "granted"),
      (e.kind == "markReap" and markClear(e.owner) and e.read.state != "unknown" and e.holder != "") implies e.result == (if (Set("missing", "gone").contains(e.presence)) "released" else e.result),
      (claims and e.holder == e.who and e.process == e.requestedProcess) implies (e.result == "granted" and lease.pair == e.pair),
      (e.kind == "markRelease" or (claims and took)) implies lease.pair == { ...e.pair, count: e.pair.count + 1 },
    }
  }

  // A wake names a message in the project set of the mark it is for, and a message is woken for at
  // most once per mark, however often that mark is written again.
  val suspendMarkWakes = all {
    marks.wakes.forall(w => marks.mail.get(w.pub).project == w.project),
    marks.wakes.forall(w => marks.wakes.filter(v => v.pub == w.pub and v.binding == w.binding and v.n == w.n).size() <= 1),
    marks.wakes.forall(w => {
      val current = marks.log.owner
      val old = marks.previous
      if (w.binding == current.binding and w.n == current.n) current.projects.contains(w.project)
      else if (w.binding == old.binding and w.n == old.n) old.projects.contains(w.project)
      else true
    }),
  }

  // "None waits" is answered only on a read at or above its own fresh fence, with no message stored
  // before the mark still waiting.
  val P0 = marks.last.kind != "noneWaits" or marks.last.result != "none" or all {
    marks.last.preMark == Set(), marks.last.fresh, marks.last.upTo >= marks.last.fence,
  }

  // A message becomes stored with its wake when the mark that the store read stands for its project.
  val P1a = marks.last.kind != "markStored" or marks.last.holder != "s1" or marks.last.storeMark.state != "standing" or not(marks.last.storeMark.projects.contains(marks.last.project)) or woke(marks, obligation(marks.last.pub, marks.last.storeMark))

  // Whether the last step was a soft claim, a reap or a gone answer that takes the role.
  def markTakes: bool = {
    val e = marks.last
    if (e.kind == "markClaim") e.mode == "soft" and e.who != e.holder and lease.holder != e.holder
    else if (e.kind == "markReap") lease.holder != e.holder
    else e.kind == "markGone" and e.result == "gone"
  }

  // No soft claim, reap or gone answer passes over a mark that was applied before it.
  val P2 = not(markTakes and marks.last.holder == "s1" and marks.last.owner.state == "standing" and marks.last.owner.applied <= marks.phase)

  // A soft claim, reap or gone answer rests on a fence that its own read put and that landed.
  val P4 = markTakes implies {
    val read = marks.last.read
    read.landed and read.mode == "fresh" and read.fence > 0 and read.upTo >= read.fence and read.state != "unknown"
  }

  // Each waiting message in the scope of a standing mark is woken for, unless the mark ends, the
  // message is handled or expires, or a hard claim takes the role.
  temporal P1b = markFair implies 1.to(2).forall(pub => 1.to(2).forall(binding => 1.to(2).forall(n => {
    val o = { pub: pub, binding: binding, n: n }
    always(marks.obligations.contains(o) implies eventually(woke(marks, o) or marks.excused.contains(o)))
  })))

  // Each wake or "none waits" answer that an unread mark withheld is later given or dropped.
  temporal P3 = markFair implies Set("wake", "answer").forall(kind => 0.to(2).forall(pub => 0.to(2).forall(binding => 0.to(2).forall(n => {
    val w = { kind: kind, pub: pub, binding: binding, n: n }
    always(marks.withheld.contains(w) implies eventually(marks.settled.contains(w)))
  }))))

  // Once the marks can be read and written, a soft claim on a lapsed holder with no standing mark
  // is granted.
  temporal P5 = markFair implies and {
    always(marks.softReady implies eventually(marks.softDone)),
    eventually(always(markReadable(marks.log) and not(marks.log.full) and markClear(marks.log.owner))) implies
      always(marks.pendingSoft implies eventually(marks.softDone or not(markClear(marks.log.owner)))),
  }

  // The properties and witnesses of today's claims and the destinations' fences.
  val noFormerHolderAfterTheNewHoldersFirstCommit = claimsNoFormerHolderAfterTheNewHoldersFirstCommit
  val noFormerHolderAtAnEnvoyRouteAfterTheAnswer = claimsNoFormerHolderAtAnEnvoyRouteAfterTheAnswer
  val epochNeverRepeatsOrFalls = claimsEpochNeverRepeatsOrFalls
  observation holderChanged = claimsHolderChanged
  observation restoredAndRaised = claimsRestoredAndRaised
  observation refusedByTheEpochItRead = claimsRefusedByTheEpochItRead
  observation formerHolderCommitsInsideOneRead = claimsFormerHolderCommitsInsideOneRead

  // The lease properties over this model's state.
  val leaseEpochNeverRepeatsOrFalls = P::leaseEpochNeverRepeatsOrFalls(now)
  val firstLeaseExceedsLegacy = P::firstLeaseExceedsLegacy(now, R::given)
  val oneServingSide = P::oneServingSide(now)
  val formerHolderNeverMovesProgress = P::formerHolderNeverMovesProgress(now)
  val progressOnlyForSeenProjects = P::progressOnlyForSeenProjects(now)
  val oneDecisionPerMessage = P::oneDecisionPerMessage(now)
  val everyDecisionReachesSender = P::everyDecisionReachesSender(now)
  val toldDecisionNeverMadeAgain = P::toldDecisionNeverMadeAgain(now)
  val answeredWritesSurvive = P::answeredWritesSurvive(now)
  val staleWritesMissCurrentGeneration = P::staleWritesMissCurrentGeneration(now)
  val servesOnlyACompleteGeneration = P::servesOnlyACompleteGeneration(now)
  val noCreditPastUndecidedCopy = P::noCreditPastUndecidedCopy(now)
  val noExpiryPastUndecidedCopy = P::noExpiryPastUndecidedCopy(now)
  val handledRisesOnlyByReceipt = P::handledRisesOnlyByReceipt(now)
  val gapsKeepDurableEvidence = P::gapsKeepDurableEvidence(now)
  val protectedOriginalsKept = P::protectedOriginalsKept(now)
  val lossMarkersUseCurrentCoordinates = P::lossMarkersUseCurrentCoordinates(now)
  val gapBeforeLaterMail = P::gapBeforeLaterMail(now)
  val decidedCopyNeverData = P::decidedCopyNeverData(now)
  val everyRetainedCopyHasRecord = P::everyRetainedCopyHasRecord(now)
  val hostSeesWidenedCoverage = P::hostSeesWidenedCoverage(now)
  val retentionStaysBounded = P::retentionStaysBounded(now)
  val continuationCompletesWithinItsPages = P::continuationCompletesWithinItsPages(now)
  val sendAnswerIsStored = P::sendAnswerIsStored(now)
  val refusalPassesOnlyAfterDeadLetter = P::refusalPassesOnlyAfterDeadLetter(now)
  val refusalEarnsNoCredit = P::refusalEarnsNoCredit(now)
  val noAuthorityAfterExpiry = P::noAuthorityAfterExpiry(now)
  val knownUnreadIsTrue = P::knownUnreadIsTrue(now)
  val exposureCoversLiveAttempts = P::exposureCoversLiveAttempts(now)
  val cancellationProvesNoAttempt = P::cancellationProvesNoAttempt(now)
  val cancelledNeverAdmitted = P::cancelledNeverAdmitted(now)
  val validClaimAuthorized = P::validClaimAuthorized(now)
  val noticeKeepsFrozenReadState = P::noticeKeepsFrozenReadState(now)
  val activationGrantsNothingUntilCommit = P::activationGrantsNothingUntilCommit(now)
  val forwardRecordIsExact = P::forwardRecordIsExact(now)

  // A forward in the prefixed id form settled on another writer's copy.
  observation prefixedForwardStored = forward.observed.exists(o => forward.sends.get(o.pub).form == "prefixed" and forward.sends.get(o.pub).state == "stored")

  // A role passed from today's claims to an Active lease.
  observation leaseMigrated = lease.state == "active" and given.get(LEASE_ROLE).length() > 0

  // A replica serves after the generation moved twice.
  observation generationMovedTwice = replicas.serving and world.object.generation >= 3

  // A sender notice of an expiry decided in the trace is stored.
  observation senderNotified = mailbox.notices.exists(n => n.nonce > 4)

  // A descriptor widened past the range the host accepted.
  observation descriptorWidened = PROJECTS.exists(p => world.host.ranges.exists(r => r.from == P::stateOf(now, p).range.from and r.through < P::stateOf(now, p).range.through))

  // A current-history loss marker is stored.
  observation lossMarkerStored = mailbox.entries.keys().exists(s => P::LOST_MARKERS.contains(mailbox.entries.get(s).kind))

  // A recovery keeps a decision that the lease bucket lost and another store names.
  observation knownDecisionKept = outcome.name == "reconcileRecord" and outcome.result != "lost" and ledger.erased.exists(d => d.pub == outcome.pub and d.kind == outcome.result)

  // An input claim replaced a different owner and kept the earlier exposure in K.
  observation ownerReplaced = PROJECTS.exists(p => P::stateOf(now, p).owner.attempt != "" and P::stateOf(now, p).uncertain > 0)
}

// The main module: each trace takes one focus at its start. It names every property and witness
// itself, as the manifest's checks read them. It draws the focus as an index into FOCI, not from a
// set of names: under the pinned Rust evaluator, the set draw makes some counterexamples of a focus
// far rarer than the traces of that focus alone reach them.
//
// It imports a focus module only for its place in Quint's module order. The compiler to TLA+ handles
// modules by import depth and looks each definition up in the module it handled last, so one that
// renames its copies, as `S` does here, has to come after every module that imports them unqualified.
module role_epoch_lease {
  import role_epoch_lease_steps as S
  import lease_control as C from "./lease_control"
  import lease_marks as M from "./lease_marks"
  import role_epoch_lease_legacy as AfterFocusModules
  action init = { nondet i = 0.to(S::FOCI.length() - 1).oneOf() S::initFocus(S::FOCI[i]) }
  action step = S::step

  val noFormerHolderAfterTheNewHoldersFirstCommit = S::noFormerHolderAfterTheNewHoldersFirstCommit
  val noFormerHolderAtAnEnvoyRouteAfterTheAnswer = S::noFormerHolderAtAnEnvoyRouteAfterTheAnswer
  val epochNeverRepeatsOrFalls = S::epochNeverRepeatsOrFalls
  val leaseEpochNeverRepeatsOrFalls = S::leaseEpochNeverRepeatsOrFalls
  val firstLeaseExceedsLegacy = S::firstLeaseExceedsLegacy
  val oneServingSide = S::oneServingSide
  val formerHolderNeverMovesProgress = S::formerHolderNeverMovesProgress
  val progressOnlyForSeenProjects = S::progressOnlyForSeenProjects
  val oneDecisionPerMessage = S::oneDecisionPerMessage
  val everyDecisionReachesSender = S::everyDecisionReachesSender
  val toldDecisionNeverMadeAgain = S::toldDecisionNeverMadeAgain
  val answeredWritesSurvive = S::answeredWritesSurvive
  val staleWritesMissCurrentGeneration = S::staleWritesMissCurrentGeneration
  val servesOnlyACompleteGeneration = S::servesOnlyACompleteGeneration
  val noCreditPastUndecidedCopy = S::noCreditPastUndecidedCopy
  val noExpiryPastUndecidedCopy = S::noExpiryPastUndecidedCopy
  val handledRisesOnlyByReceipt = S::handledRisesOnlyByReceipt
  val gapsKeepDurableEvidence = S::gapsKeepDurableEvidence
  val protectedOriginalsKept = S::protectedOriginalsKept
  val lossMarkersUseCurrentCoordinates = S::lossMarkersUseCurrentCoordinates
  val gapBeforeLaterMail = S::gapBeforeLaterMail
  val decidedCopyNeverData = S::decidedCopyNeverData
  val everyRetainedCopyHasRecord = S::everyRetainedCopyHasRecord
  val hostSeesWidenedCoverage = S::hostSeesWidenedCoverage
  val retentionStaysBounded = S::retentionStaysBounded
  val continuationCompletesWithinItsPages = S::continuationCompletesWithinItsPages
  val sendAnswerIsStored = S::sendAnswerIsStored
  val refusalPassesOnlyAfterDeadLetter = S::refusalPassesOnlyAfterDeadLetter
  val refusalEarnsNoCredit = S::refusalEarnsNoCredit
  val noAuthorityAfterExpiry = S::noAuthorityAfterExpiry
  val knownUnreadIsTrue = S::knownUnreadIsTrue
  val exposureCoversLiveAttempts = S::exposureCoversLiveAttempts
  val cancellationProvesNoAttempt = S::cancellationProvesNoAttempt
  val cancelledNeverAdmitted = S::cancelledNeverAdmitted
  val validClaimAuthorized = S::validClaimAuthorized
  val noticeKeepsFrozenReadState = S::noticeKeepsFrozenReadState
  val activationGrantsNothingUntilCommit = S::activationGrantsNothingUntilCommit
  temporal suspendMarkClaims = always(S::suspendMarkClaims)
  temporal suspendMarkWakes = always(S::suspendMarkWakes)
  temporal P0 = always(S::P0)
  temporal P1a = always(S::P1a)
  temporal P2 = always(S::P2)
  temporal P4 = always(S::P4)
  temporal P1b = S::P1b
  temporal P3 = S::P3
  temporal P5 = S::P5
  temporal minutePassSafety = always(M::minutePassSafety)
  val forwardRecordIsExact = S::forwardRecordIsExact
  val controlActsAtMostOnce = C::controlActsAtMostOnce
  val controlClaimsHaveOneWinner = C::controlClaimsHaveOneWinner
  val controlKnownResultReplays = C::controlKnownResultReplays
  val controlUncertainNeverRunsAgain = C::controlUncertainNeverRunsAgain
  val controlOnlyTheWinnerResolves = C::controlOnlyTheWinnerResolves
  val controlReuseHasNoEffect = C::controlReuseHasNoEffect
  val controlNoStartUnderActivation = C::controlNoStartUnderActivation
  val controlHeadCountsOperations = C::controlHeadCountsOperations
  val controlMoveDecidesEachOpenId = C::controlMoveDecidesEachOpenId
  val controlClosesWhatItDecided = C::controlClosesWhatItDecided

  observation holderChanged = S::holderChanged
  observation restoredAndRaised = S::restoredAndRaised
  observation refusedByTheEpochItRead = S::refusedByTheEpochItRead
  observation formerHolderCommitsInsideOneRead = S::formerHolderCommitsInsideOneRead
  observation leaseMigrated = S::leaseMigrated
  observation generationMovedTwice = S::generationMovedTwice
  observation senderNotified = S::senderNotified
  observation descriptorWidened = S::descriptorWidened
  observation lossMarkerStored = S::lossMarkerStored
  observation knownDecisionKept = S::knownDecisionKept
  observation ownerReplaced = S::ownerReplaced
  observation prefixedForwardStored = S::prefixedForwardStored
}

// One module for each focus: the same model with that focus at every trace's start.
module role_epoch_lease_legacy {
  import role_epoch_lease_steps.*
  action init = initFocus("legacy")
}

module role_epoch_lease_migrate {
  import role_epoch_lease_steps.*
  action init = initFocus("migrate")
}

module role_epoch_lease_generation {
  import role_epoch_lease_steps.*
  action init = initFocus("generation")
}

module role_epoch_lease_receipts {
  import role_epoch_lease_steps.*
  action init = initFocus("receipts")
}

module role_epoch_lease_expiry {
  import role_epoch_lease_steps.*
  action init = initFocus("expiry")
}

module role_epoch_lease_refusal {
  import role_epoch_lease_steps.*
  action init = initFocus("refusal")
}

module role_epoch_lease_retain {
  import role_epoch_lease_steps.*
  action init = initFocus("retain")
}

module role_epoch_lease_recover {
  import role_epoch_lease_steps.*
  action init = initFocus("recover")
}

module role_epoch_lease_inputs {
  import role_epoch_lease_steps.*
  action init = initFocus("inputs")
}

module role_epoch_lease_owner {
  import role_epoch_lease_steps.*
  action init = initFocus("owner")
}

module role_epoch_lease_exposure {
  import role_epoch_lease_steps.*
  action init = initFocus("exposure")
}

module role_epoch_lease_scan {
  import role_epoch_lease_steps.*
  action init = initFocus("scan")
}

module role_epoch_lease_suspend {
  import role_epoch_lease_steps.*
  action init = initFocus("suspend")
}

module role_epoch_lease_markread {
  import role_epoch_lease_steps.*
  action init = initFocus("markread")
}

// Both corpora of the suspend mark, for TLC. The focus import is for the module order, as in the
// main module.
module role_epoch_lease_marks_finite {
  import role_epoch_lease_steps as S
  import lease_marks as M from "./lease_marks"
  import role_epoch_lease_legacy as AfterFocusModules
  action init = {
    nondet corpus = S::MARK_FOCI.oneOf()
    S::initFocus(corpus)
  }
  action step = S::step
  temporal suspendMarkClaims = always(S::suspendMarkClaims)
  temporal suspendMarkWakes = always(S::suspendMarkWakes)
  temporal P0 = always(S::P0)
  temporal P1a = always(S::P1a)
  temporal P2 = always(S::P2)
  temporal P4 = always(S::P4)
  temporal P1b = S::P1b
  temporal P3 = S::P3
  temporal P5 = S::P5
  temporal minutePassSafety = always(M::minutePassSafety)
}

module role_epoch_lease_forward {
  import role_epoch_lease_steps.*
  action init = initFocus("forward")
}

module role_epoch_lease_control {
  import role_epoch_lease_steps.*
  import lease_control.* from "./lease_control"
  action init = initFocus("control")
}
