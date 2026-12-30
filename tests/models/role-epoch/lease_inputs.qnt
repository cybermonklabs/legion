// Native input claims with E, K and O: authority first, then handled, committed expiry and a
// pending refusal, then one compare-and-set that keeps K at least the replaced owner's E. Native
// attempts admit, end, or stop locally; an owner clear needs the exact current O and proof that
// its attempt cannot commit; an authorized-cancellation receipt needs that proof for every prior
// attempt. Legacy conservatism ends only after the exposure gate closes and boundary L is
// captured, and a lossy rollback to a pre-claim lease leaves every unsettled record's read state
// unknown.
module lease_inputs {
  import role_epoch.* from "./role_epoch"
  import lease_log.* from "./lease_log"
  import lease_replica.* from "./lease_replica"
  import lease_receipts.* from "./lease_receipts"
  import lease_recovery.* from "./lease_recovery"

  type ClaimAnswer = { result: str, lease: Lease }

  // In one claim compare-and-set: replacing a different O first keeps K at least E, then E rises
  // to s and the new O is installed.
  pure def claimed(pr: Project, attempt: str, who: str, s: int): Project = {
    ...pr,
    uncertain: if (pr.owner.attempt != "" and pr.owner.attempt != attempt) max2(pr.uncertain, pr.exposed) else pr.uncertain,
    exposed: max2(pr.exposed, s),
    owner: { attempt: attempt, session: who, seq: s },
  }

  pure def authorized(l: Lease, who: str, pair: Pair, p: str): bool =
    l.state == "active" and who == l.holder and pair == l.pair and SEES.get(who).contains(p)

  // The input-claim decision of attempt, bound to session who, its pair and sequence s. A claim that
  // is not the holder's at its pair, and one for a project that its token does not see, name that
  // cause: "refused" is the pending or owed refusal of the copy.
  pure def claimAnswer(l: Lease, m: Mailbox, b: Bucket, w: World, who: str, pair: Pair, attempt: str, s: int): ClaimAnswer = {
    val p = m.entries.get(s).project
    val pr = l.projects.get(p)
    val o = pr.owner
    if (l.state != "active" or who != l.holder or pair != l.pair) { result: "not_holder", lease: l }
    else if (not(authorized(l, who, pair, p))) { result: "forbidden", lease: l }
    else if (s <= pr.handled) { result: "handled", lease: l }
    else if (expiryCovers(pr, s)) { result: "expired", lease: l }
    else if (pr.slot.kind == "refused" and pr.slot.seq == s) { result: "refused", lease: l }
    else if (owedKind(b, m, s) != "") { result: if (owedKind(b, m, s) == "refused") "refused" else "expired", lease: l }
    else if (o.attempt == attempt and (o.session != who or o.seq != s)) { result: "conflict", lease: l }
    else if (o.attempt == attempt) { result: "authorized", lease: l }
    else { result: "authorized", lease: setProject(l, p, claimed(pr, attempt, who, s)) }
  }

  // An otherwise-valid claim: authority, an unhandled and uncovered sequence, no pending refusal,
  // no owed decision and no conflicting binding of the current O.
  pure def validClaim(l: Lease, m: Mailbox, b: Bucket, who: str, pair: Pair, attempt: str, s: int): bool = {
    val p = m.entries.get(s).project
    val pr = l.projects.get(p)
    all {
      authorized(l, who, pair, p),
      s > pr.handled,
      not(expiryCovers(pr, s)),
      not(pr.slot.kind == "refused" and pr.slot.seq == s),
      owedKind(b, m, s) == "",
      not(pr.owner.attempt == attempt and (pr.owner.session != who or pr.owner.seq != s)),
    }
  }

  action claimInput(name: str, who: str, pair: Pair, attempt: str, s: int): bool = {
    val a = claimAnswer(lease, mailbox, bucket, world, who, pair, attempt, s)
    val e = mailbox.entries.get(s)
    val bound = { session: who, pair: pair, pub: e.pub, seq: s, project: e.project, state: "authorized" }
    commit({
      ...now,
      lease: a.lease,
      world: if (a.result == "authorized" and not(world.attempts.keys().contains(attempt))) { ...world, attempts: world.attempts.put(attempt, bound) } else world,
      outcome: {
        ...outcomeOf(name, a.result, lease),
        who: who, pair: pair, project: e.project, seq: s, pub: e.pub, attempt: attempt,
        covered: expiryCovers(lease.projects.get(e.project), s) or owedKind(bucket, mailbox, s) == "expired",
        valid: validClaim(lease, mailbox, bucket, who, pair, attempt, s),
      },
    })
  }

  // The holder's host claims the copy at s under its next attempt id.
  action inputClaim(s: int): bool = {
    val fresh = ATTEMPTS.select(x => not(world.attempts.keys().contains(x)))
    all {
      isData(mailbox, s),
      mailbox.entries.get(s).present,
      fresh.length() > 0,
      claimInput("inputClaim", lease.holder, lease.pair, fresh[0], s),
    }
  }

  // An attempt that the host still runs or admitted asks again with its immutable binding: after
  // a lost answer, after a restart, or after O moved on.
  action replayClaim(attempt: str): bool = {
    val a = world.attempts.get(attempt)
    all {
      a.state == "authorized" or a.state == "admitted",
      claimInput("replayClaim", a.session, a.pair, attempt, a.seq),
    }
  }

  // A claim that binds the id of the current O to another copy of its project at s.
  action rebindClaim(attempt: str, s: int): bool = {
    val a = world.attempts.get(attempt)
    all {
      isData(mailbox, s),
      mailbox.entries.get(s).project == a.project,
      lease.projects.get(a.project).owner.attempt == attempt,
      s != lease.projects.get(a.project).owner.seq,
      claimInput("replayClaim", a.session, a.pair, attempt, s),
    }
  }

  action attemptTo(name: str, attempt: str, before: str, after: str): bool = all {
    world.attempts.get(attempt).state == before,
    commit({
      ...now,
      world: { ...world, attempts: world.attempts.setBy(attempt, x => { ...x, state: after }) },
      outcome: { ...outcomeOf(name, after, lease), who: world.attempts.get(attempt).session, seq: world.attempts.get(attempt).seq, pub: world.attempts.get(attempt).pub, attempt: attempt },
    }),
  }

  // The native host durably accepts the attempt's input.
  action nativeAdmit(attempt: str): bool = attemptTo("nativeAdmit", attempt, "authorized", "admitted")

  // The attempt joined without admission, or is otherwise proved unable to commit.
  action nativeEnd(attempt: str): bool = attemptTo("nativeEnd", attempt, "authorized", "ended")

  // A targeted local stop of session who: its role outcome is unknown.
  action localStop(who: str): bool = {
    val running = world.attempts.keys().filter(x => world.attempts.get(x).session == who and world.attempts.get(x).state == "authorized")
    all {
      running != Set(),
      commit({
        ...now,
        world: { ...world, attempts: world.attempts.keys().mapBy(x => if (running.contains(x)) { ...world.attempts.get(x), state: "stopped" } else world.attempts.get(x)) },
        outcome: { ...outcomeOf("localStop", "stopped", lease), who: who },
      }),
    }
  }

  // The proof an owner clear carries for its attempt: "join" once it cannot commit, "timeout" while
  // it may still commit, "admitted" once it committed.
  pure def proofOf(x: Attempt): str = if (x.state == "ended") "join" else if (x.state == "admitted") "admitted" else "timeout"

  // An owner clear of attempt: the exact current O and a join proof, then E falls to the greater
  // of the handled position, the floor and K, and O is removed. A clear that writes nothing names
  // why: another O, an admitted input, or no proof.
  action clearOwner(attempt: str): bool = {
    val x = world.attempts.get(attempt)
    val pr = lease.projects.get(x.project)
    val proof = proofOf(x)
    val current = authorized(lease, x.session, x.pair, x.project) and pr.owner.attempt == attempt
    val result = if (not(current)) "stale" else if (proof == "admitted") "admitted" else if (proof != "join") "unproved" else "cleared"
    commit({
      ...now,
      lease: if (result == "cleared") setProject(lease, x.project, { ...pr, exposed: max2(max2(pr.handled, pr.floor), pr.uncertain), owner: NO_OWNER }) else lease,
      outcome: { ...outcomeOf("clearOwner", result, lease), who: x.session, pair: x.pair, project: x.project, seq: x.seq, pub: x.pub, attempt: attempt },
    })
  }

  // The proofs an authorized-cancellation receipt for s can carry: "all" when every attempt on s
  // cannot commit, "current" when the current O's attempt on s cannot, "stop" after a local stop.
  pure def proofsFor(w: World, pr: Project, s: int): Set[str] = {
    val on = w.attempts.keys().filter(x => w.attempts.get(x).seq == s)
    Set(
      if (on.forall(x => w.attempts.get(x).state == "ended")) "all" else "",
      if (pr.owner.seq == s and pr.owner.attempt != "" and w.attempts.get(pr.owner.attempt).state == "ended") "current" else "",
      if (on.exists(x => w.attempts.get(x).state == "stopped")) "stop" else "",
    ).exclude(Set(""))
  }

  // The cancellation proof the receipt accepts: every prior possible attempt cannot commit. K cannot
  // stand in for the earlier ones, since a rollback can lose it.
  pure def cancellationProved(proof: str): bool = proof == "all"

  // The holder's authorized-cancellation receipt for the input at s.
  action cancelReceipt(s: int, proof: str): bool = {
    val p = mailbox.entries.get(s).project
    all {
      isData(mailbox, s),
      proofsFor(world, lease.projects.get(p), s).contains(proof),
      if (cancellationProved(proof)) receiptOf({ ...receiptBy("cancelReceipt", lease.holder, lease.pair, s), proof: proof }, "cancelled")
      else commit({ ...now, outcome: { ...receiptBy("cancelReceipt", lease.holder, lease.pair, s), result: "refused", project: p, proof: proof } }),
    }
  }

  // The admitted attempt's session sends its handled receipt with the pair it claimed under.
  action completeAttempt(attempt: str): bool = {
    val x = world.attempts.get(attempt)
    all {
      x.state == "admitted",
      receiptOf({ ...receiptBy("completeAttempt", x.session, x.pair, x.seq), attempt: attempt }, "handled"),
    }
  }

  // A legacy path shows the copy at s while the role's old exposure gate is open.
  action legacyExpose(s: int): bool = all {
    lease.conservative,
    world.gate == "open",
    isData(mailbox, s),
    commit({ ...now, world: { ...world, exposed: world.exposed.union(Set(s)) }, outcome: { ...outcomeOf("legacyExpose", "shown", lease), seq: s } }),
  }

  // The old exposure gate closes and every registered issuer drains, which the lease records. A lease
  // that a rollback brought back records it again.
  action closeGate: bool = all {
    lease.conservative,
    not(lease.gated),
    commit({ ...now, lease: { ...lease, gated: true, rev: lease.rev + 1 }, world: { ...world, gate: "closed" }, outcome: outcomeOf("closeGate", "closed", lease) }),
  }

  // The leader's boundary L is captured after the gate closed.
  action captureBoundary: bool = all {
    lease.gated,
    lease.boundary == 0,
    commit({ ...now, lease: { ...lease, boundary: mailbox.tail, rev: lease.rev + 1 }, outcome: { ...outcomeOf("captureBoundary", "captured", lease), seq: mailbox.tail } }),
  }

  // Legacy conservatism ends: each project's E and K keep at least the captured L first.
  action endConservatism: bool = all {
    lease.conservative,
    lease.boundary > 0,
    commit({
      ...now,
      lease: { ...lease, conservative: false, gated: false, projects: lease.projects.keys().mapBy(p => {
        val pr = lease.projects.get(p)
        { ...pr, exposed: max2(pr.exposed, lease.boundary), uncertain: max2(pr.uncertain, lease.boundary) }
      }), rev: lease.rev + 1 },
      outcome: { ...outcomeOf("endConservatism", "ended", lease), seq: lease.boundary },
    }),
  }

  // A lossy rollback puts back the lease from before its input claims, under the next generation.
  // The decisions that the newer lease state held are lost with it, so every record the restored
  // lease does not settle is open again, with unknown read state, and a recovery at once keeps, as
  // owed, each decision that the mailbox or a sender notice still names.
  action restorePreClaim: bool = {
    val back = world.snapshot.lease
    val l = { ...back, pair: { generation: lease.pair.generation + 1, count: back.pair.count }, rev: lease.rev + 1 }
    val b = { ...bucket, records: bucket.records.keys().mapBy(pub => {
      val r = bucket.records.get(pub)
      val pr = back.projects.get(r.project)
      if (r.seq <= pr.handled or expiryCovers(pr, r.seq)) r else { ...r, state: "open", uncertain: true, owed: false, ended: false, origin: "" }
    }) }
    val g = { ...ledger, erased: ledger.erased.union(ledger.decisions).exclude(world.snapshot.decisions) }
    val named = b.records.keys().filter(pub => b.records.get(pub).state == "open" and decisionOf(l, mailbox, b, pub) != "")
    all {
      lease.state == "active",
      grant({
        ...now,
        lease: l,
        bucket: leftBehind({ ...b, records: b.records.keys().mapBy(pub => recovered(l, mailbox, b, g, pub)) }, l),
        ledger: named.fold(g, (h, pub) => decide(h, pub, b.records.get(pub).project, decisionOf(l, mailbox, b, pub), "unknown", nonceOf(mailbox, b, g, pub, decisionOf(l, mailbox, b, pub)))),
        outcome: outcomeOf("restorePreClaim", "restored", lease),
      }),
    }
  }

  action inputStep = any {
    nondet seq = mailbox.entries.keys().oneOf()
    inputClaim(seq),
    nondet attempt = world.attempts.keys().oneOf()
    any { replayClaim(attempt), nativeAdmit(attempt), nativeEnd(attempt), clearOwner(attempt), completeAttempt(attempt) },
    nondet who = LEASE_SESSIONS.oneOf()
    localStop(who),
    nondet seq = mailbox.entries.keys().oneOf()
    nondet proof = Set("all", "current", "stop").oneOf()
    cancelReceipt(seq, proof),
    nondet attempt = world.attempts.keys().oneOf()
    nondet seq = mailbox.entries.keys().oneOf()
    rebindClaim(attempt, seq),
  }

  action exposureStep = any {
    nondet seq = mailbox.entries.keys().oneOf()
    any { legacyExpose(seq), inputClaim(seq) },
    any { closeGate, captureBoundary, endConservatism, restorePreClaim },
    nondet attempt = world.attempts.keys().oneOf()
    nativeAdmit(attempt),
  }
}
