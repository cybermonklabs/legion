// Delivery to the holder's host in stored order: an undecided copy reaches it as data, a decided
// copy, one with an owed decision included, or a marker as a gap, and a decided copy only once its
// gap evidence is stored.
module lease_delivery {
  import role_epoch.* from "./role_epoch"
  import lease_log.* from "./lease_log"
  import lease_replica.* from "./lease_replica"

  // The host receives the next stored message of p above its position and the handled position.
  action deliver(p: str): bool = {
    val pr = lease.projects.get(p)
    val position = max2(world.host.position.get(p), pr.handled)
    val waiting = mailbox.entries.keys().filter(s => s > position and mailbox.entries.get(s).present and mailbox.entries.get(s).project == p)
    val s = minOf(waiting)
    val e = if (waiting == Set()) copyEntry(p, 0, 0) else mailbox.entries.get(s)
    val owed = owedKind(bucket, mailbox, s)
    val gap = e.kind != "data" or expiryCovers(pr, s) or owed != ""
    val evidence = e.kind != "data" or covers(pr.range, s) or mailbox.entries.keys().exists(t => mailbox.entries.get(t).present and mailbox.entries.get(t).kind != "data" and mailbox.entries.get(t).pub == e.pub)
    all {
      waiting != Set(),
      lease.state == "active",
      not(replicas.recovering),
      not(pr.slot.kind == "refused" and pr.slot.seq == s) and owed != "refused",
      not(gap) or evidence,
      commit({
        ...now,
        world: { ...world, host: { ...world.host, position: world.host.position.set(p, s), log: world.host.log.append({ pub: e.pub, project: p, kind: if (gap) "gap" else "data" }) } },
        outcome: { ...outcomeOf("deliver", if (gap) "gap" else "data", lease), project: p, seq: s, pub: e.pub, decided: e.kind == "data" and decidedPub(ledger, e.pub) },
      }),
    }
  }

  action deliveryStep = {
    nondet project = PROJECTS.oneOf()
    deliver(project)
  }
}
