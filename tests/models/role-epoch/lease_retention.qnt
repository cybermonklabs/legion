// Time past a copy's fixed deadline, the deletion of handled copies, the purge of a settled
// admission record, and bounded compaction: the oldest contiguous eligible prefix of a project's
// expired copies gets one retention descriptor by a lease compare-and-set, and only then are its
// copies and markers deleted, apart from the last stored record of each role mailbox subject.
module lease_retention {
  import role_epoch.* from "./role_epoch"
  import lease_log.* from "./lease_log"
  import lease_replica.* from "./lease_replica"

  // A copy of p is eligible for compaction: it expired, its notice is no longer pending, and its
  // deadline is more than 72 hours old.
  pure def eligible(l: Lease, m: Mailbox, p: str, s: int): bool = {
    val pr = l.projects.get(p)
    all {
      s <= pr.floor,
      m.entries.get(s).age >= 2,
      pr.slot.seq != s,
    }
  }

  // A marker of p is eligible with its copy: that copy is covered by p's descriptor or eligible.
  pure def markerEligible(l: Lease, m: Mailbox, p: str, s: int): bool = {
    val c = seqOf(m, m.entries.get(s).pub)
    c > 0 and (covers(l.projects.get(p).range, c) or eligible(l, m, p, c))
  }

  // The last sequence of the oldest contiguous eligible prefix of p's messages above its handled
  // position and descriptor, or 0: its copies and their markers in stored order, so the prefix
  // ends at the trailing marker of its last eligible copy when no other message of p is between.
  pure def compactablePrefix(l: Lease, m: Mailbox, p: str): int = {
    val pr = l.projects.get(p)
    val messages = m.entries.keys().filter(s => m.entries.get(s).project == p and s > max2(pr.handled, pr.range.through))
    val ready = messages.filter(s => if (isData(m, s)) eligible(l, m, p, s) else markerEligible(l, m, p, s))
    maxOf(ready.filter(t => messages.forall(s => s > t or ready.contains(s))))
  }

  // The compaction decision for p, for a held or a vacant lease.
  pure def compactionTarget(l: Lease, m: Mailbox, p: str): int =
    if (l.state == "active") compactablePrefix(l, m, p) else 0

  // A copy passes its next age. Its deadline comes after every earlier copy's, and eligible
  // evidence outlives the compaction lag only where the compaction decision leaves it.
  action ageCopy(s: int): bool = {
    val e = mailbox.entries.get(s)
    all {
      isData(mailbox, s),
      e.present,
      e.age < 3,
      mailbox.entries.keys().forall(t => t >= s or not(isData(mailbox, t)) or not(mailbox.entries.get(t).present) or mailbox.entries.get(t).age > e.age),
      e.age < 2 or (s <= compactablePrefix(lease, mailbox, e.project) and s > compactionTarget(lease, mailbox, e.project)),
      commit({
        ...now,
        bucket: windowPassed(bucket),
        mailbox: { ...mailbox, entries: mailbox.entries.setBy(s, x => { ...x, age: x.age + 1 }) },
        outcome: { ...outcomeOf("ageCopy", "aged", lease), project: e.project, seq: s, pub: e.pub },
      }),
    }
  }

  // Compaction installs or widens p's retention descriptor over its compactable prefix. Widening
  // keeps from and derives a new range identity.
  action compact(p: str): bool = {
    val pr = lease.projects.get(p)
    val t = compactionTarget(lease, mailbox, p)
    val start = if (pr.range.through > 0) pr.range.from else pr.handled
    val widened = {
      ...pr,
      handled: pr.handled,
      range: { from: start, through: t, identity: { from: start, through: t, history: mailbox.history } },
      slot: pr.slot,
    }
    all {
      t > max2(pr.handled, pr.range.through),
      commit({
        ...now,
        lease: setProject(lease, p, widened),
        outcome: { ...outcomeOf("compact", "covered", lease), project: p, seq: t, before: pr.handled, after: widened.handled },
      }),
    }
  }

  // A stored copy or marker of its project's descriptor is deleted, unless it is its subject's anchor.
  action compactDelete(s: int): bool = {
    val e = mailbox.entries.get(s)
    val pr = lease.projects.get(e.project)
    all {
      e.present,
      s != anchor(mailbox, e.project),
      covers(pr.range, s),
      commit({
        ...now,
        mailbox: { ...mailbox, entries: mailbox.entries.setBy(s, x => { ...x, present: false }) },
        outcome: { ...outcomeOf("compactDelete", "deleted", lease), project: e.project, seq: s, pub: e.pub },
      }),
    }
  }

  // A copy at or below its project's handled position is deleted, unless it is its subject's anchor.
  action sweep(s: int): bool = {
    val e = mailbox.entries.get(s)
    all {
      isData(mailbox, s),
      e.present,
      s != anchor(mailbox, e.project),
      s <= lease.projects.get(e.project).handled,
      commit({
        ...now,
        mailbox: { ...mailbox, entries: mailbox.entries.setBy(s, x => { ...x, present: false }) },
        outcome: { ...outcomeOf("sweep", "deleted", lease), project: e.project, seq: s, pub: e.pub },
      }),
    }
  }

  pure def purgeDue(n: Now, pub: int): bool = {
    val r = n.bucket.records.get(pub)
    all {
      r.state != "open",
      r.answered,
      not(r.owed),
      PROJECTS.forall(p => n.lease.projects.get(p).slot.pub != pub),
    }
  }
  pure def admissionPurged(n: Now, pub: int): Now = {
    val r = n.bucket.records.get(pub)
    val b = heard(windowPassed(n.bucket), pub)
    {
      ...n,
      bucket: { ...b, purged: b.purged.union(Set(pub)), records: b.records.keys().exclude(Set(pub)).mapBy(k => b.records.get(k)) },
      outcome: { ...outcomeOf("purgeAdmission", "purged", n.lease), project: r.project, seq: r.seq, pub: pub },
    }
  }
  action purgeAdmission(pub: int): bool = all { purgeDue(now, pub), commit(admissionPurged(now, pub)) }

  // The host reports p's retention gap by its range identity, and suppresses an identity it saw.
  action deliverRange(p: str): bool = {
    val d = lease.projects.get(p).range
    val covered = dataOf(mailbox, p).filter(s => covers(d, s))
    val logged = covered.fold(world.host.log, (log, s) => log.append({ pub: mailbox.entries.get(s).pub, project: p, kind: "range" }))
    all {
      d.through > 0,
      not(world.host.ranges.contains(d.identity)),
      commit({
        ...now,
        world: { ...world, host: { ...world.host, ranges: world.host.ranges.union(Set(d.identity)), log: logged } },
        outcome: { ...outcomeOf("deliverRange", "reported", lease), project: p, seq: d.through },
      }),
    }
  }

  action ageStep = {
    nondet seq = mailbox.entries.keys().oneOf()
    ageCopy(seq)
  }

  action retentionStep = any {
    nondet project = PROJECTS.oneOf()
    any { compact(project), deliverRange(project) },
    nondet seq = mailbox.entries.keys().oneOf()
    any { compactDelete(seq), sweep(seq) },
    nondet pub = bucket.records.keys().oneOf()
    purgeAdmission(pub),
  }
}
