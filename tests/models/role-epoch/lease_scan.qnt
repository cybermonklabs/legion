// A receipt whose stored prefix spans more than one page keeps a private read-only continuation:
// background work scans one page at a time between retry answers, and the continuation restarts
// only when the stream identity or its own project's state changes. The final receipt rereads the
// whole lease and makes its compare-and-set on that revision and pair.
module lease_scan {
  import role_epoch.* from "./role_epoch"
  import lease_log.* from "./lease_log"
  import lease_replica.* from "./lease_replica"
  import lease_receipts.* from "./lease_receipts"

  // The holder's receipt for s starts a continuation over a prefix of more than one page.
  action scanStart(s: int): bool = {
    val p = mailbox.entries.get(s).project
    val pr = lease.projects.get(p)
    val start = max2(pr.handled, pr.floor)
    all {
      replicas.scan.target == 0,
      isData(mailbox, s),
      mailbox.entries.get(s).present,
      lease.holder != "",
      s - start > 1,
      not(expiryCovers(pr, s)),
      commit({
        ...now,
        replicas: { ...replicas, scan: { project: p, target: s, start: start, position: start, base: pr, history: mailbox.history, rev: lease.rev } },
        ledger: { ...ledger, pages: 0, span: s - start },
        outcome: { ...outcomeOf("scanStart", "retry", lease), project: p, seq: s },
      }),
    }
  }

  // The continuation scans its next page; at the target the receipt makes its compare-and-set.
  action scanPage: bool = {
    val x = replicas.scan
    val pr = if (x.target > 0) lease.projects.get(x.project) else FRESH_PROJECT
    val own = pr != x.base or mailbox.history != x.history
    val stale = own
    val start = if (stale) max2(pr.handled, pr.floor) else x.start
    val ahead = (if (stale) start else x.position) + 1
    val blocked = isData(mailbox, ahead) and mailbox.entries.get(ahead).present and mailbox.entries.get(ahead).project == x.project and ahead < x.target and not(expiryCovers(pr, ahead))
    val pages = if (own) 1 else ledger.pages + 1
    val span = if (own) max2(1, x.target - start) else ledger.span
    val a = receiptAnswer(lease, mailbox, bucket, lease.holder, lease.pair, x.target)
    val pub = if (hasEntry(mailbox, x.target)) mailbox.entries.get(x.target).pub else 0
    val credited = if (a.reason == "moved") decide(ledger, pub, x.project, "handled", "", 0) else ledger
    all {
      x.target > 0,
      not(blocked),
      if (ahead >= x.target) commit({
        ...now,
        lease: a.lease,
        bucket: if (a.reason == "moved") recordDecided(bucket, pub, "handled") else bucket,
        ledger: { ...credited, pages: pages, span: span },
        replicas: { ...replicas, scan: NO_SCAN },
        outcome: { ...outcomeOf("scanPage", a.result, lease), who: lease.holder, pair: lease.pair, project: x.project, seq: x.target, pub: pub, before: pr.handled, after: handledOf(a.lease, x.project) },
      })
      else commit({
        ...now,
        ledger: { ...ledger, pages: pages, span: span },
        replicas: { ...replicas, scan: { ...x, start: start, position: ahead, base: pr, history: mailbox.history, rev: lease.rev } },
        outcome: { ...outcomeOf("scanPage", "retry", lease), project: x.project, seq: ahead },
      }),
    }
  }

  action scanStep = any {
    nondet seq = mailbox.entries.keys().oneOf()
    scanStart(seq),
    scanPage,
  }
}
