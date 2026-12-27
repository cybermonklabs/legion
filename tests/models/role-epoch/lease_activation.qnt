// The migration of a role from today's claims to the lease: prepare creates Activating, which
// grants nothing; quiescence is one predicate on the Activating record, no legacy write of the
// role after boundary B, which closing the listener's legacy gate establishes; the commit creates
// the Active lease with a first pair above every legacy epoch; an abort after the deadline deletes
// only Activating.
module lease_activation {
  import role_epoch.* from "./role_epoch"
  import lease_log.* from "./lease_log"
  import lease_replica.* from "./lease_replica"

  // Legacy writes of the role land while it has no lease and while Activating is only prepared.
  pure def legacyWritable(l: Lease): bool = l.state == "absent" or (l.state == "activating" and l.activation.phase == "prepared")

  // No legacy write of the role after the boundary B that quiescence read.
  def quiet(l: Lease): bool = l.activation.phase == "quiesced" and store.get(LEASE_ROLE) == l.activation.base

  // A legacy claim of the role, on today's claim key.
  action legacyClaim(s: str, p: str): bool = all {
    legacyWritable(lease),
    claim(LEASE_ROLE, s, p),
    apply({ ...now, outcome: { ...outcomeOf("legacyClaim", "claimed", lease), who: s } }),
  }

  // The legacy holder releases the role on today's claim key.
  action legacyRelease: bool = all {
    legacyWritable(lease),
    release(LEASE_ROLE),
    apply({ ...now, outcome: { ...outcomeOf("legacyRelease", "released", lease), who: store.get(LEASE_ROLE).session } }),
  }

  // A mover prepares: it creates Activating at the absent lease key.
  action prepare: bool = all {
    lease.state == "absent",
    commit({
      ...now,
      lease: { ...ABSENT_LEASE, state: "activating", activation: { id: lease.activation.id + 1, phase: "prepared", base: NOTHING, expired: false }, rev: lease.rev + 1 },
      outcome: outcomeOf("prepare", "activating", lease),
    }),
  }

  // The listener's gate closes the role's legacy writers and the move reads the legacy-base
  // reference: Activating is quiesced with that boundary.
  action quiesce: bool = all {
    lease.state == "activating",
    lease.activation.phase == "prepared",
    not(lease.activation.expired),
    commit({
      ...now,
      lease: { ...lease, activation: { ...lease.activation, phase: "quiesced", base: store.get(LEASE_ROLE) }, rev: lease.rev + 1 },
      world: { ...world, listener: "closed" },
      outcome: outcomeOf("quiesce", "quiesced", lease),
    }),
  }

  // The commit turns quiesced Activating into the Active lease: it takes the frozen legacy holder,
  // if any, at count 0 of the current generation, which is no holder change. The role stays on
  // the listener side and legacy conservatism holds until its own end. An open forward that the move
  // has not decided holds it.
  action commitActivation: bool = {
    val legacy = store.get(LEASE_ROLE)
    val first = { generation: world.object.generation, count: 0 }
    val holder = if (legacy.kind == "claim") legacy.session else ""
    all {
      lease.state == "activating",
      not(lease.activation.expired),
      quiet(lease),
      forward.sends.keys().forall(pub => forward.sends.get(pub).state != "accepting" or forward.sends.get(pub).moved != NOT_MOVED),
      grant({
        ...now,
        lease: { ...activeLease(holder, first), process: if (holder == "") "" else legacy.process, side: "listener", conservative: true, rev: lease.rev + 1 },
        outcome: { ...outcomeOf("commitActivation", "active", lease), who: holder },
      }),
    }
  }

  // The Activating deadline passes: the move can no longer commit.
  action deadlinePasses: bool = all {
    lease.state == "activating",
    not(lease.activation.expired),
    commit({ ...now, lease: { ...lease, activation: { ...lease.activation, expired: true } }, outcome: outcomeOf("deadlinePasses", "expired", lease) }),
  }

  // The abort deletes Activating and reopens the role's legacy gate.
  action abort: bool = all {
    lease.state == "activating",
    lease.activation.expired,
    commit({
      ...now,
      lease: { ...ABSENT_LEASE, activation: { ...NO_ACTIVATION, id: lease.activation.id }, rev: lease.rev + 1 },
      world: { ...world, listener: "open" },
      outcome: outcomeOf("abort", "aborted", lease),
    }),
  }

  // A claim on the role while it holds no Active lease answers unavailable and records nothing.
  action claimWithoutLease(who: str): bool = all {
    lease.state != "active",
    commit({ ...now, outcome: { ...outcomeOf("claim", "unavailable", lease), who: who } }),
  }

  action activationStep = any {
    nondet who = LEASE_SESSIONS.oneOf()
    any { legacyClaim(who, LEASE_PROCESS), legacyRelease, claimWithoutLease(who) },
    any { prepare, quiesce, commitActivation, deadlinePasses, abort },
  }
}
