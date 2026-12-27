// A recipient refusal: it takes a handled receipt's checks, installs the refusal as the project's
// pending decision by a first compare-and-set, and moves the position past the copy by a second
// one only after its dead-letter record is stored.
module lease_refusal {
  import role_epoch.* from "./role_epoch"
  import lease_log.* from "./lease_log"
  import lease_replica.* from "./lease_replica"
  import lease_receipts.* from "./lease_receipts"

  // The record of the copy at s names another place: a recovery brought back the open record of an
  // earlier send under the same publication id.
  pure def namesAnotherCopy(b: Bucket, m: Mailbox, s: int): bool = {
    val pub = copyPub(m, b, s)
    all {
      isData(m, s),
      b.records.keys().contains(pub),
      not(accepting(b, pub)),
      { seq: b.records.get(pub).seq, history: b.records.get(pub).history } != { seq: s, history: m.entries.get(s).history },
    }
  }

  // The refusal decision of the holder for the copy at s: a handled receipt's checks, then a record that
  // names this copy, the copy that an input owner binds, which refuses it, and a free slot.
  pure def refusalAnswer(l: Lease, m: Mailbox, b: Bucket, s: int, nonce: int): ReceiptAnswer = {
    val p = copyProject(m, b, s)
    val pr = if (p == "") FRESH_PROJECT else l.projects.get(p)
    if (l.state != "active" or l.holder == "") answerOf("other_holder", "other_holder", l)
    else if (p == "" or not(SEES.get(l.holder).contains(p))) answerOf("not_owed", "unseen_project", l)
    else if (s <= pr.handled or expiryCovers(pr, s)) settledAt(pr, s, "current", l)
    else if (namesAnotherCopy(b, m, s)) answerOf("malformed", "another_copy", l)
    else if (owedKind(b, m, s) != "") answerOf("retry", "decision_owed", l)
    else if (pr.owner.attempt != "" and pr.owner.seq == s) answerOf("input_claimed", "input_claimed", l)
    else if (pr.slot.kind != "") answerOf("retry", "slot_busy", l)
    else if (accepting(b, copyPub(m, b, s))) answerOf("retry", "incomplete", l)
    else if (prefixBlocked(m, pr, p, s)) answerOf("retry", "prefix", l)
    else answerOf("installed", "installed", setProject(l, p, {
      ...pr,
      slot: { ...EMPTY_SLOT, kind: "refused", seq: s, pub: m.entries.get(s).pub, nonce: nonce, by: { holder: l.holder, pair: l.pair } },
    }))
  }

  // The holder refuses the copy at s.
  action refuse(s: int): bool = {
    val nonce = bucket.nonce + 1
    val a = refusalAnswer(lease, mailbox, bucket, s, nonce)
    val pub = copyPub(mailbox, bucket, s)
    val installed = a.reason == "installed"
    all {
      not(replicas.recovering),
      isData(mailbox, s),
      commit({
        ...now,
        lease: a.lease,
        bucket: if (installed) recordDecided({ ...bucket, nonce: nonce }, pub, "refused") else bucket,
        ledger: if (installed) decidedAs(ledger, { ...decision(pub, copyProject(mailbox, bucket, s), "refused", "", nonce), by: { holder: lease.holder, pair: lease.pair } }) else ledger,
        outcome: {
          ...outcomeOf("refuse", a.result, lease), who: lease.holder, pair: lease.pair, project: copyProject(mailbox, bucket, s), seq: s, pub: pub, position: a.position,
        },
      }),
    }
  }

  // The second compare-and-set moves p's position past its refused copy, or, when the copy left
  // the current history, past the lost marker that its slot records.
  action refusalMove(p: str): bool = {
    val pr = lease.projects.get(p)
    val sl = pr.slot
    all {
      sl.kind == "refused",
      sl.marker,
      not(replicas.recovering),
      pr.handled < sl.seq,
      commit({
        ...now,
        lease: setProject(lease, p, { ...pr, handled: sl.seq }),
        outcome: { ...outcomeOf("refusalMove", "moved", lease), project: p, seq: sl.seq, pub: sl.pub, before: pr.handled, after: sl.seq },
      }),
    }
  }

  action refusalStep = any {
    nondet seq = mailbox.entries.keys().oneOf()
    refuse(seq),
    nondet project = PROJECTS.oneOf()
    refusalMove(project),
  }
}
