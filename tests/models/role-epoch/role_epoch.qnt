// The one-holder rule of Envoy's role claims, as a fencing guarantee.
module role_epoch {
  pure val ROLES = Set("r1", "r2")
  pure val SESSIONS = Set("s1", "s2")
  // The processes a claim or a renewal can name. A claim can also name none (NO_PROCESS).
  pure val PROCESSES = Set("p1", "p2")
  pure val NO_PROCESS = ""
  // Dispatch and the daemon, the destinations that commit a holder's effects in their own store.
  pure val DESTINATIONS = Set("dispatch", "daemon")
  // The clock's last reading, which keeps the state space finite.
  pure val MAX_CLOCK = 12

  pure val SERVING = "serving"
  // A restore has put the store back and the raise operation has not run: Envoy serves nothing.
  pure val RESTORED = "restored"

  // What Envoy keeps for a role. kind is "none" (the subject holds no message), "claim" or
  // "marker" (a delete marker, which keeps the deleted claim's epoch). tenure is the place of a
  // claim's epoch among the epochs given to its role.
  type RoleRecord = { kind: str, session: str, process: str, epoch: int, handedBack: bool, tenure: int }
  // An epoch as destinations compare it: the holder generation, then the count. A claim of
  // today's claims has generation 0 and its epoch as the count, so every lease epoch, whose
  // generation is at least 1, is above it.
  type Pair = { generation: int, count: int }
  // A claim Envoy answered: the holder, its epoch and that epoch's tenure. Tenures order the
  // holders of a role by when Envoy gave each its epoch, whatever the epochs say. A claim of
  // today's claims has generation 0; a lease holder's epoch is the lease's generation and count.
  type Holder = { session: str, process: str, generation: int, epoch: int, tenure: int }
  // A request in flight at a destination: the effect's holder and epoch, and the epoch the
  // destination read from Envoy for it (generation 0 and count 0 where Envoy answered no holder).
  type Request = { holder: Holder, read: Pair }
  // An effect committed, with the highest tenure that place had seen before it: at a destination
  // the highest tenure committed there, at an Envoy route the highest tenure Envoy had answered.
  type Commit = { holder: Holder, prior: int }
  // What a destination's commit step did: "committed" or "refused"; "none" after any other step.
  type CommitAttempt = { dest: str, role: str, request: Request, result: str, prior: int }
  // A raise of a restored claim, from its restored epoch to its new one.
  type EpochRaise = { from: int, to: int }

  pure val NOTHING: RoleRecord = { kind: "none", session: "", process: "", epoch: 0, handedBack: false, tenure: 0 }
  pure val NO_PAIR: Pair = { generation: 0, count: 0 }
  pure val NO_ATTEMPT: CommitAttempt = {
    dest: "", role: "", request: { holder: { session: "", process: "", generation: 0, epoch: 0, tenure: 0 }, read: NO_PAIR },
    result: "none", prior: 0,
  }

  var store: str -> RoleRecord
  // The older copy of the store that a restore brings back.
  var backup: str -> RoleRecord
  // One clock that only goes forward. An epoch is a reading of it.
  var clock: int
  var phase: str
  // Every epoch given to each role, in order. A restore and a new bucket keep it.
  var given: str -> List[int]
  var raises: str -> Set[EpochRaise]
  // The claims Envoy answered for each role, the former holders' as well as the current one's.
  var answered: str -> Set[Holder]
  // For each destination and role: the highest epoch it stored, its requests in flight and the
  // effects it committed.
  var stored: str -> str -> Pair
  var inflight: str -> str -> Set[Request]
  var committed: str -> str -> Set[Commit]
  // The effects each role's Envoy routes committed by a conditional write on the claim.
  var routeCommits: str -> Set[Commit]
  var lastCommit: CommitAttempt

  pure def maxOf(s: Set[int]): int = s.fold(0, (highest, e) => if (e > highest) e else highest)
  pure def maxTenure(commits: Set[Commit]): int = maxOf(commits.map(c => c.holder.tenure))
  pure def lastGiven(epochs: List[int]): int = if (epochs.length() == 0) 0 else epochs[epochs.length() - 1]
  pure def holderOf(rec: RoleRecord): Holder = { session: rec.session, process: rec.process, generation: 0, epoch: rec.epoch, tenure: rec.tenure }
  pure def legacyPair(epoch: int): Pair = { generation: 0, count: epoch }
  pure def holderPair(h: Holder): Pair = { generation: h.generation, count: h.epoch }
  pure def pairBelow(a: Pair, b: Pair): bool = a.generation < b.generation or (a.generation == b.generation and a.count < b.count)
  pure def pairAtLeast(a: Pair, b: Pair): bool = not(pairBelow(a, b))
  // The epoch E of the record a write replaces: a claim's or a marker's, else 0.
  pure def replacedEpoch(rec: RoleRecord): int = if (rec.kind == "none") 0 else rec.epoch
  // The epoch a read of the role answers: the standing claim's, else none.
  pure def servedEpoch(rec: RoleRecord): int = if (rec.kind == "claim") rec.epoch else 0
  pure def markerOf(rec: RoleRecord): RoleRecord = { ...NOTHING, kind: "marker", epoch: rec.epoch }

  // The first reading of the clock above e. A listener waits for it, so the clock moves to it.
  def readingAbove(e: int): int = if (clock > e) clock else e + 1
  def highestAnswered(r: str): int = maxOf(answered.get(r).map(h => h.tenure))
  def highestGiven: int = maxOf(ROLES.map(r => lastGiven(given.get(r))))
  // The clock condition: a restore and a new bucket come after a clock reading above each epoch
  // given before them.
  def pastEveryEpoch: int = if (clock > highestGiven) clock else highestGiven + 1

  action keepEffects = all {
    stored' = stored,
    inflight' = inflight,
    committed' = committed,
    routeCommits' = routeCommits,
    lastCommit' = NO_ATTEMPT,
  }

  action keepEpochs = all {
    given' = given,
    answered' = answered,
    clock' = clock,
  }

  action keepRecovery = all {
    backup' = backup,
    phase' = phase,
    raises' = raises,
  }

  action claimsInit = all {
    store' = ROLES.mapBy(_ => NOTHING),
    backup' = ROLES.mapBy(_ => NOTHING),
    clock' = 0,
    phase' = SERVING,
    given' = ROLES.mapBy(_ => List()),
    raises' = ROLES.mapBy(_ => Set()),
    answered' = ROLES.mapBy(_ => Set()),
    stored' = DESTINATIONS.mapBy(_ => ROLES.mapBy(_ => NO_PAIR)),
    inflight' = DESTINATIONS.mapBy(_ => ROLES.mapBy(_ => Set())),
    committed' = DESTINATIONS.mapBy(_ => ROLES.mapBy(_ => Set())),
    routeCommits' = ROLES.mapBy(_ => Set()),
    lastCommit' = NO_ATTEMPT,
  }

  // A raise: Envoy gives role r to session s and process p at the first clock reading above the
  // epoch of the record it replaces, and answers the claim with it.
  action giveEpoch(r: str, s: str, p: str): bool = {
    val e = readingAbove(replacedEpoch(store.get(r)))
    val tenure = given.get(r).length() + 1
    all {
      e <= MAX_CLOCK,
      store' = store.set(r, { kind: "claim", session: s, process: p, epoch: e, handedBack: false, tenure: tenure }),
      given' = given.set(r, given.get(r).append(e)),
      answered' = answered.set(r, answered.get(r).union(Set({ session: s, process: p, generation: 0, epoch: e, tenure: tenure }))),
      clock' = e,
    }
  }

  // A claim of role r by session s for process p, or for no process. A claim by the standing
  // claim's holder (its session and the same named process) keeps the epoch. Every other claim
  // changes the holder: one by another session, by another process of the holder's session, one
  // that names no process, and one over a claim that names none.
  action claim(r: str, s: str, p: str): bool = {
    val rec = store.get(r)
    all {
      phase == SERVING,
      if (rec.kind == "claim" and rec.session == s and rec.process == p and p != NO_PROCESS) all {
        store' = store.set(r, { ...rec, handedBack: false }),
        keepEpochs,
      } else giveEpoch(r, s, p),
      keepRecovery,
      keepEffects,
    }
  }

  // The holder's registration renews its claim: the epoch stays.
  action renew(r: str): bool = {
    val rec = store.get(r)
    all {
      phase == SERVING,
      rec.kind == "claim",
      rec.process != NO_PROCESS,
      not(rec.handedBack),
      store' = store,
      keepEpochs,
      keepRecovery,
      keepEffects,
    }
  }

  // A registration of process p adopts its session's claim that names no process: a change of
  // holder, so a raise.
  action adopt(r: str, p: str): bool = {
    val rec = store.get(r)
    all {
      phase == SERVING,
      rec.kind == "claim",
      rec.process == NO_PROCESS,
      not(rec.handedBack),
      p != NO_PROCESS,
      giveEpoch(r, rec.session, p),
      keepRecovery,
      keepEffects,
    }
  }

  // A hand-back that states no process marks the claim handed back: no raise.
  action handBack(r: str): bool = {
    val rec = store.get(r)
    all {
      phase == SERVING,
      rec.kind == "claim",
      not(rec.handedBack),
      store' = store.set(r, { ...rec, handedBack: true }),
      keepEpochs,
      keepRecovery,
      keepEffects,
    }
  }

  // The claim's process releases it. The delete marker keeps the claim's epoch.
  action release(r: str): bool = {
    val rec = store.get(r)
    all {
      phase == SERVING,
      rec.kind == "claim",
      rec.process != NO_PROCESS,
      store' = store.set(r, markerOf(rec)),
      keepEpochs,
      keepRecovery,
      keepEffects,
    }
  }

  // A read of the role answers the standing claim and changes nothing.
  action readRole(r: str): bool = all {
    phase == SERVING,
    store' = store,
    keepEpochs,
    keepRecovery,
    keepEffects,
  }

  // A presence write of session s: the role records stay as they are.
  action writePresence(s: str): bool = all {
    phase == SERVING,
    store' = store,
    keepEpochs,
    keepRecovery,
    keepEffects,
  }

  // The reaper frees each lapsed claim of session s, which no longer runs, and each lapsed claim
  // handed back. Each marker keeps its claim's epoch.
  action reap(s: str): bool = {
    val reaped = ROLES.filter(r => store.get(r).kind == "claim" and (store.get(r).session == s or store.get(r).handedBack))
    all {
      phase == SERVING,
      reaped != Set(),
      store' = ROLES.mapBy(r => if (reaped.contains(r)) markerOf(store.get(r)) else store.get(r)),
      keepEpochs,
      keepRecovery,
      keepEffects,
    }
  }

  // A copy of the store, which a later restore brings back.
  action copyStore: bool = all {
    phase == SERVING,
    store' = store,
    backup' = store,
    phase' = phase,
    raises' = raises,
    keepEpochs,
    keepEffects,
  }

  // A restore of the older copy. Envoy serves nothing until the raise operation has run.
  action restore: bool = all {
    phase == SERVING,
    pastEveryEpoch <= MAX_CLOCK,
    store' = backup,
    backup' = backup,
    phase' = RESTORED,
    raises' = raises,
    given' = given,
    answered' = answered,
    clock' = pastEveryEpoch,
    keepEffects,
  }

  // The raise operation gives each standing claim a raise, then Envoy serves the store.
  action raiseEpochs: bool = {
    val claims = ROLES.filter(r => store.get(r).kind == "claim")
    val raised = claims.mapBy(r => {
      val rec = store.get(r)
      { ...rec, epoch: readingAbove(rec.epoch), tenure: given.get(r).length() + 1 }
    })
    all {
      phase == RESTORED,
      store' = ROLES.mapBy(r => if (claims.contains(r)) raised.get(r) else store.get(r)),
      given' = ROLES.mapBy(r => if (claims.contains(r)) given.get(r).append(raised.get(r).epoch) else given.get(r)),
      answered' = ROLES.mapBy(r => if (claims.contains(r)) answered.get(r).union(Set(holderOf(raised.get(r)))) else answered.get(r)),
      raises' = ROLES.mapBy(r =>
        if (claims.contains(r)) raises.get(r).union(Set({ from: store.get(r).epoch, to: raised.get(r).epoch })) else raises.get(r)
      ),
      clock' = clock,
      backup' = backup,
      phase' = SERVING,
      keepEffects,
    }
  }

  // The role bucket is made again, empty.
  action newBucket: bool = all {
    phase == SERVING,
    pastEveryEpoch <= MAX_CLOCK,
    store' = ROLES.mapBy(_ => NOTHING),
    backup' = backup,
    phase' = phase,
    raises' = raises,
    given' = given,
    answered' = answered,
    clock' = pastEveryEpoch,
    keepEffects,
  }

  action keepEnvoy = all {
    store' = store,
    backup' = backup,
    clock' = clock,
    phase' = phase,
    given' = given,
    raises' = raises,
    answered' = answered,
  }

  // An effect of holder h (a renewal, a release or a hand-back mark) at one of Envoy's routes on
  // the list of role effects. The route commits it by a conditional write on the claim that it
  // read, and refuses it as superseded where its epoch is below the claim's.
  action routeEffect(r: str, h: Holder): bool = {
    val rec = store.get(r)
    all {
      phase == SERVING,
      answered.get(r).contains(h),
      routeCommits' = if (rec.kind == "claim" and h.epoch >= rec.epoch)
        routeCommits.set(r, routeCommits.get(r).union(Set({ holder: h, prior: highestAnswered(r) })))
      else routeCommits,
      stored' = stored,
      inflight' = inflight,
      committed' = committed,
      lastCommit' = NO_ATTEMPT,
      keepEnvoy,
    }
  }

  // A destination's request for an effect of holder h reads Envoy's epoch of role r. Its commit
  // is a later step, so a claim can land between the two.
  action destinationRead(d: str, r: str, h: Holder): bool = all {
    phase == SERVING,
    answered.get(r).contains(h),
    inflight' = inflight.setBy(d, m => m.setBy(r, requests => requests.union(Set({ holder: h, read: legacyPair(servedEpoch(store.get(r))) })))),
    stored' = stored,
    committed' = committed,
    routeCommits' = routeCommits,
    lastCommit' = NO_ATTEMPT,
    keepEnvoy,
  }

  // The destination commits request q's effect in one transaction, which refuses an effect whose
  // epoch pair is below the pair it stored or the pair the request read, and raises the stored pair.
  action destinationCommit(d: str, r: str, q: Request): bool = {
    val prior = maxTenure(committed.get(d).get(r))
    val accepted = pairAtLeast(holderPair(q.holder), stored.get(d).get(r)) and pairAtLeast(holderPair(q.holder), q.read)
    all {
      inflight.get(d).get(r).contains(q),
      inflight' = inflight.setBy(d, m => m.setBy(r, requests => requests.exclude(Set(q)))),
      if (accepted) all {
        stored' = stored.setBy(d, m => m.set(r, holderPair(q.holder))),
        committed' = committed.setBy(d, m => m.setBy(r, commits => commits.union(Set({ holder: q.holder, prior: prior })))),
        lastCommit' = { dest: d, role: r, request: q, result: "committed", prior: prior },
      } else all {
        stored' = stored,
        committed' = committed,
        lastCommit' = { dest: d, role: r, request: q, result: "refused", prior: prior },
      },
      routeCommits' = routeCommits,
      keepEnvoy,
    }
  }

  action claimsNext = any {
    nondet role = ROLES.oneOf()
    nondet session = SESSIONS.oneOf()
    nondet process = PROCESSES.union(Set(NO_PROCESS)).oneOf()
    any {
      claim(role, session, process),
      renew(role),
      adopt(role, process),
      handBack(role),
      release(role),
      readRole(role),
      writePresence(session),
      reap(session),
      any { copyStore, restore, raiseEpochs, newBucket },
    },
    nondet dest = DESTINATIONS.oneOf()
    nondet effectRole = ROLES.oneOf()
    any {
      nondet holder = answered.get(effectRole).oneOf()
      any { routeEffect(effectRole, holder), destinationRead(dest, effectRole, holder) },
      nondet request = inflight.get(dest).get(effectRole).oneOf()
      destinationCommit(dest, effectRole, request),
    },
  }

  // The properties are vals: `quint run` checks each declared invariant by itself, and a planted
  // fault's run must still write its traces, which TestTheOneHolderModelHoldsAndEachPlantedFaultBreaksIt
  // reads. `models run` names each property to Quint itself.
  //
  // The start, the step and the properties of this module carry names of their own because the
  // composition imports the module unqualified, beside a step and properties of its own. Quint's
  // compiler to TLA+ copies a definition once for each name it is reached by and then loses one of
  // the copies, so no module that it compiles may reach a definition by two names.

  // Each of the claims' three is a pure definition over the state that its caller passes, and the property
  // of that name reads this model's state.

  // For each role and destination, no effect of a former holder commits after the new holder's
  // first effect committed there.
  pure def claimsNoFormerHolderAfterTheNewHoldersFirstCommit(commits: str -> str -> Set[Commit]): bool =
    DESTINATIONS.forall(d => ROLES.forall(r => commits.get(d).get(r).forall(c => c.holder.tenure >= c.prior)))
  val noFormerHolderAfterTheNewHoldersFirstCommit = claimsNoFormerHolderAfterTheNewHoldersFirstCommit(committed)

  // At each Envoy route on the list, no effect of a former holder commits after Envoy answered the
  // new holder's claim.
  pure def claimsNoFormerHolderAtAnEnvoyRouteAfterTheAnswer(commits: str -> Set[Commit]): bool =
    ROLES.forall(r => commits.get(r).forall(c => c.holder.tenure >= c.prior))
  val noFormerHolderAtAnEnvoyRouteAfterTheAnswer = claimsNoFormerHolderAtAnEnvoyRouteAfterTheAnswer(routeCommits)

  // No epoch of a role repeats or goes down, after a restore too: the epochs given to a role rise
  // strictly, and while Envoy serves, a role's standing claim carries the latest of them.
  pure def claimsEpochNeverRepeatsOrFalls(epochsOf: str -> List[int], service: str, claims: str -> RoleRecord): bool = ROLES.forall(r => {
    val epochs = epochsOf.get(r)
    all {
      epochs.indices().forall(i => i == 0 or epochs[i - 1] < epochs[i]),
      service == SERVING and claims.get(r).kind == "claim" implies claims.get(r).epoch == lastGiven(epochs),
    }
  })
  val epochNeverRepeatsOrFalls = claimsEpochNeverRepeatsOrFalls(given, phase, store)

  // A role passed from one holder to another.
  observation claimsHolderChanged = ROLES.exists(r =>
    tuples(answered.get(r), answered.get(r)).exists(((a, b)) => a.session != b.session or a.process != b.process)
  )

  // A raise lifted a restored claim from an epoch below one given before it.
  observation claimsRestoredAndRaised = ROLES.exists(r =>
    raises.get(r).exists(x => given.get(r).indices().exists(i => x.from < given.get(r)[i] and given.get(r)[i] < x.to))
  )

  // The destination still stores the former holder's epoch, the former holder's request read the
  // new epoch from Envoy, no effect of the new epoch has committed there, and the commit of the
  // former holder's effect is refused.
  observation claimsRefusedByTheEpochItRead = {
    val q = lastCommit.request
    all {
      lastCommit.result == "refused",
      pairBelow(holderPair(q.holder), q.read),
      stored.get(lastCommit.dest).get(lastCommit.role) == holderPair(q.holder),
      committed.get(lastCommit.dest).get(lastCommit.role).forall(c => pairBelow(holderPair(c.holder), q.read)),
    }
  }

  // The gap the properties allow: a former holder's effect commits at a destination after Envoy
  // answered the new claim, in a request that read Envoy before that claim landed and before the
  // new holder's first effect committed there.
  observation claimsFormerHolderCommitsInsideOneRead = {
    val q = lastCommit.request
    all {
      lastCommit.result == "committed",
      q.holder.tenure < highestAnswered(lastCommit.role),
      pairAtLeast(holderPair(q.holder), q.read),
      lastCommit.prior <= q.holder.tenure,
    }
  }

  def holdsEverywhere: bool = claimsNoFormerHolderAfterTheNewHoldersFirstCommit and claimsNoFormerHolderAtAnEnvoyRouteAfterTheAnswer and claimsEpochNeverRepeatsOrFalls

  pure val S1_EPOCH_1: Holder = { session: "s1", process: "p1", generation: 0, epoch: 1, tenure: 1 }
  pure val S2_EPOCH_2: Holder = { session: "s2", process: "p1", generation: 0, epoch: 2, tenure: 2 }

  // A renewal, a presence write, a read and a hand-back mark keep the epoch; an adoption raises it.
  run keepsAndRaisesTest =
    claimsInit
      .then(claim("r1", "s1", "p1"))
      .then(renew("r1"))
      .then(writePresence("s1"))
      .then(readRole("r1"))
      .then(handBack("r1"))
      .expect(store.get("r1").epoch == 1 and given.get("r1") == [1])
      .then(claim("r2", "s2", NO_PROCESS))
      .then(adopt("r2", "p2"))
      .expect(store.get("r2").epoch == 2 and store.get("r2").process == "p2" and given.get("r2") == [1, 2] and holdsEverywhere)

  // s1's effect commits at Dispatch at epoch 1; s2's claim lands at epoch 2; s1's next request
  // reads epoch 2, and Dispatch refuses its effect though it stores epoch 1.
  run refusedByTheEpochItReadTest =
    claimsInit
      .then(claim("r1", "s1", "p1"))
      .then(destinationRead("dispatch", "r1", S1_EPOCH_1))
      .then(destinationCommit("dispatch", "r1", { holder: S1_EPOCH_1, read: legacyPair(1) }))
      .then(claim("r1", "s2", "p1"))
      .then(destinationRead("dispatch", "r1", S1_EPOCH_1))
      .then(destinationCommit("dispatch", "r1", { holder: S1_EPOCH_1, read: legacyPair(2) }))
      .expect(claimsRefusedByTheEpochItRead and claimsHolderChanged and holdsEverywhere)

  // s1's request reads epoch 1 before s2's claim lands, and its effect commits after Envoy
  // answered s2. Once s2's effect commits, s1's next effect is refused.
  run formerHolderCommitsInsideOneReadTest =
    claimsInit
      .then(claim("r1", "s1", "p1"))
      .then(destinationRead("daemon", "r1", S1_EPOCH_1))
      .then(claim("r1", "s2", "p1"))
      .then(destinationCommit("daemon", "r1", { holder: S1_EPOCH_1, read: legacyPair(1) }))
      .expect(claimsFormerHolderCommitsInsideOneRead and holdsEverywhere)
      .then(destinationRead("daemon", "r1", S2_EPOCH_2))
      .then(destinationCommit("daemon", "r1", { holder: S2_EPOCH_2, read: legacyPair(2) }))
      .then(destinationRead("daemon", "r1", S1_EPOCH_1))
      .then(destinationCommit("daemon", "r1", { holder: S1_EPOCH_1, read: legacyPair(2) }))
      .expect(lastCommit.result == "refused" and stored.get("daemon").get("r1") == legacyPair(2) and holdsEverywhere)

  // An Envoy route refuses the former holder's effect and commits the new holder's.
  run envoyRouteTest =
    claimsInit
      .then(claim("r1", "s1", "p1"))
      .then(claim("r1", "s2", "p1"))
      .then(routeEffect("r1", S1_EPOCH_1))
      .then(routeEffect("r1", S2_EPOCH_2))
      .expect(routeCommits.get("r1") == Set({ holder: S2_EPOCH_2, prior: 2 }) and holdsEverywhere)

  // A restore brings back s1's claim at epoch 1 after s2 got epoch 2; the raise gives it epoch 3.
  run restoredAndRaisedTest =
    claimsInit
      .then(claim("r1", "s1", "p1"))
      .then(copyStore)
      .then(claim("r1", "s2", "p1"))
      .then(restore)
      .expect(phase == RESTORED and store.get("r1").epoch == 1)
      .then(raiseEpochs)
      .expect(claimsRestoredAndRaised and store.get("r1").epoch == 3 and given.get("r1") == [1, 2, 3] and holdsEverywhere)
}
