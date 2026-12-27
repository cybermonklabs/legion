// Claims, releases, hand-back marks, reaps and adapter cuts on the Active lease, each one
// holder/epoch compare-and-set that keeps every project's evidence, and the destinations' fence on
// the lease's epoch pair.
module lease_claims {
  import role_epoch.* from "./role_epoch"
  import lease_log.* from "./lease_log"
  import lease_replica.* from "./lease_replica"

  // A holder change raises the count by one, keeps K at least E, and removes every O.
  pure def changedHolder(l: Lease, who: str): Lease = {
    ...l,
    holder: who,
    process: if (who == "") "" else LEASE_PROCESS,
    pair: { ...l.pair, count: l.pair.count + 1 },
    marked: false,
    projects: l.projects.keys().mapBy(p => {
      val pr = l.projects.get(p)
      { ...pr, uncertain: max2(pr.uncertain, pr.exposed), owner: NO_OWNER }
    }),
    rev: l.rev + 1,
  }

  // A release makes the lease vacant: a holder change that keeps positions, floors, pending
  // decisions and descriptors.
  pure def released(l: Lease): Lease = {
    val vacated = changedHolder(l, "")
    { ...vacated, projects: vacated.projects }
  }

  // Session who claims the role from another holder or from a vacant lease.
  action leaseClaim(who: str): bool = all {
    lease.state == "active",
    replicas.serving,
    who != lease.holder,
    grant({ ...now, lease: changedHolder(lease, who), outcome: { ...outcomeOf("claim", "granted", lease), who: who } }),
  }

  // The holder releases the role.
  action leaseRelease: bool = all {
    lease.state == "active",
    replicas.serving,
    lease.holder != "",
    grant({ ...now, lease: released(lease), outcome: { ...outcomeOf("release", "released", lease), who: lease.holder } }),
  }

  // The holder's hand-back marks the lease and keeps its epoch.
  action leaseHandBack: bool = all {
    lease.state == "active",
    lease.holder != "",
    not(lease.marked),
    commit({ ...now, lease: { ...lease, marked: true, rev: lease.rev + 1 }, outcome: { ...outcomeOf("handBack", "marked", lease), who: lease.holder } }),
  }

  // The reaper frees a marked holder's lease.
  action leaseReap: bool = all {
    lease.state == "active",
    lease.marked,
    grant({ ...now, lease: released(lease), outcome: { ...outcomeOf("reap", "released", lease), who: lease.holder } }),
  }

  // An adapter cut moves the serving side by one compare-and-set on the pair, the side and SideSeq.
  action adapterCut: bool = all {
    lease.state == "active",
    commit({
      ...now,
      lease: { ...lease, side: if (lease.side == "service") "listener" else "service", sideSeq: lease.sideSeq + 1, rev: lease.rev + 1 },
      outcome: outcomeOf("adapterCut", "cut", lease),
    }),
  }

  // A destination's request for an effect of holder h reads the lease's epoch pair.
  action leaseDestinationRead(d: str, h: Holder): bool = all {
    answered.get(LEASE_ROLE).contains(h),
    lease.state == "active",
    apply({ ...now, outcome: { ...outcomeOf("leaseDestinationRead", "read", lease), who: h.session, pair: holderPair(h) } }),
    inflight' = inflight.setBy(d, m => m.setBy(LEASE_ROLE, requests => requests.union(Set({ holder: h, read: lease.pair })))),
    store' = store,
    backup' = backup,
    clock' = clock,
    phase' = phase,
    given' = given,
    raises' = raises,
    answered' = answered,
    stored' = stored,
    committed' = committed,
    routeCommits' = routeCommits,
    lastCommit' = NO_ATTEMPT,
  }

  // The destination commits a lease holder's effect on its fence.
  action leaseDestinationCommit(d: str, q: Request): bool = all {
    destinationCommit(d, LEASE_ROLE, q),
    apply({ ...now, outcome: { ...outcomeOf("leaseDestinationCommit", "fenced", lease), who: q.holder.session, pair: holderPair(q.holder) } }),
  }

  action claimStep = any {
    nondet who = LEASE_SESSIONS.oneOf()
    leaseClaim(who),
    any { leaseRelease, leaseHandBack, leaseReap },
  }

  action fenceStep = {
    nondet dest = DESTINATIONS.oneOf()
    any {
      nondet holder = answered.get(LEASE_ROLE).oneOf()
      leaseDestinationRead(dest, holder),
      nondet request = inflight.get(dest).get(LEASE_ROLE).oneOf()
      leaseDestinationCommit(dest, request),
    }
  }
}
