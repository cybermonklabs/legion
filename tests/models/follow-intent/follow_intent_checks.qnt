// The configurations of follow_intent_core that the exhaustive stage checks: two instances each, at the
// main module's operation bound and change-id pool. Each module re-exports every invariant, temporal
// property and observation of the core.

// Two hosts with one context, context 0, which is new to both: the races between the hosts on that
// context's head, both transfers and the restores. Each host has one instance, so only an instance's
// own entries and pending settle can block its decision.
// HOST_BUDGET bounds the host follows and unfollows; ENV_BUDGET every other external event: crashes,
// availability and echo changes, refused host writes, transfer moves, retirement, collection, losses and
// restores. The core's BUDGET is their sum, so its own guard never binds before them.
module follow_intent_cross_host {
  import follow_intent_core(HOSTS = Set(0, 1), CONTEXTS = Set(0), INSTANCES = Set(0, 1), MAX_OPS = 12,
    IDS = 1.to(48), BUDGET = 1) as M from "./follow_intent"
  pure val HOST_BUDGET = 1
  pure val ENV_BUDGET = 0
  // A host's operation log holds its follows and unfollows; the rest of the spent budget is the
  // environment's.
  def hostSpent: int = Set(0, 1).fold(0, (n, h) => n + M::s.hosts.get(h).log.length())
  def envSpent: int = HOST_BUDGET + ENV_BUDGET - M::s.budget - hostSpent
  // The core's step, with each external action under its own budget.
  action boundedStep = any {
    nondet i = Set(0, 1).oneOf()
    any { M::protocol(i), all { envSpent < ENV_BUDGET, M::settleRefused(i) } },
    nondet k = M::s.calls.oneOf()
    nondet lost = Set(true, false).oneOf()
    any { M::sendChange(k, lost), M::retryChange(k) },
    nondet h = Set(0, 1).oneOf()
    nondet t = Set("O", "T1", "X").oneOf()
    nondet add = Set(true, false).oneOf()
    any { all { hostSpent < HOST_BUDGET, M::userChange(h, t, add) }, all { envSpent < ENV_BUDGET, M::crash(h) } },
    nondet c = Set(0).oneOf()
    nondet e = Set(true, false).oneOf()
    nondet f = Set(true, false).oneOf()
    nondet topic = Set("O", "T1", "X").oneOf()
    nondet g = Set(3, 4).oneOf()
    all { envSpent < ENV_BUDGET, any { M::retire(c), M::collect(c, topic), M::lose(c), M::availability(e, f), M::nextTransfer,
      M::forwardAgain, M::deleteTransferKey, M::collectLatch, M::restoreR1, M::restoreR2, M::restoreR3(g) } },
    M::s' = M::s
  }
  action init = M::init
  action step = boundedStep
  val noSilentDrop = M::noSilentDrop
  val registrationReadWhatItReplaced = M::registrationReadWhatItReplaced
  val changesWaitForStartAndSettle = M::changesWaitForStartAndSettle
  val latchAdoptionDoesNotRecordTransfer = M::latchAdoptionDoesNotRecordTransfer
  val adoptionWaitsForExplanations = M::adoptionWaitsForExplanations
  val resolvedReadKeepsCommittedDeltas = M::resolvedReadKeepsCommittedDeltas
  val lossOnlyForMissingTopics = M::lossOnlyForMissingTopics
  val noDroppedHostTopicReturns = M::noDroppedHostTopicReturns
  val noFollowedHostTopicLeaves = M::noFollowedHostTopicLeaves
  val idPoolNeverExhausted = M::idPoolNeverExhausted
  val addedDropsHaveUnfollowCalls = M::addedDropsHaveUnfollowCalls
  val noStaleAdoption = M::noStaleAdoption
  val storeFaultOnlyAfterRestore = M::storeFaultOnlyAfterRestore
  val storeFaultSignalledOnce = M::storeFaultSignalledOnce
  val contextIsNewOnlyOverAbsent = M::contextIsNewOnlyOverAbsent
  val contextIsNewOncePerBinding = M::contextIsNewOncePerBinding
  val waitOnlyWhenBlocked = M::waitOnlyWhenBlocked
  val allSafety = M::allSafety
  temporal unknownEventuallyResolves = M::unknownEventuallyResolves
  temporal droppedTopicEventuallyLeavesHead = M::droppedTopicEventuallyLeavesHead
  temporal heldTopicEventuallyInHeadOrSignalled = M::heldTopicEventuallyInHeadOrSignalled
  temporal waitEventuallyEnds = M::waitEventuallyEnds
  temporal erasedTransferSignalled = M::erasedTransferSignalled
  observation activationAndSettle = M::activationAndSettle
  observation crashBeforeSettleRecovery = M::crashBeforeSettleRecovery
  observation latchOnlyAdoption = M::latchOnlyAdoption
  observation lostHeadWithMissing = M::lostHeadWithMissing
  observation lostHeadWithoutMissing = M::lostHeadWithoutMissing
  observation challengeWithoutEcho = M::challengeWithoutEcho
  observation retiredHeadAdoption = M::retiredHeadAdoption
  observation supersededResent = M::supersededResent
  observation supersededNotResent = M::supersededNotResent
  observation restoredAnswerSeen = M::restoredAnswerSeen
  // droppedTopicEventuallyLeavesHead under fairTailCheck alone, without its premise that from some point
  // on no host's intent holds the topic; for comparison only.
  temporal droppedTopicTailCheckOnly =
    (M::fairProtocol and M::fairTailCheck and eventually(always(M::s.echo and not(M::s.storeFault) and M::refusalsEnd))) implies
    Set(0, 1).forall(i => M::TOPICS.forall(t => always((M::s.heads.get(M::ctx(i)).follows.contains(t) and
      M::dropped(M::s.hosts.get(M::host(i))).contains(t) and M::s.libs.get(i).phase != "down") implies
      eventually(not(M::s.heads.get(M::ctx(i)).follows.contains(t)) or
        not(M::dropped(M::s.hosts.get(M::host(i))).contains(t))))))
}

// One host with both contexts, context 0, new, and context 1, which the host ran before: the session
// snapshot against a context's adopted set, both transfers and the restores. No other host writes a
// context's head.
// HOST_BUDGET bounds the host follows and unfollows; ENV_BUDGET every other external event: crashes,
// availability and echo changes, refused host writes, transfer moves, retirement, collection, losses and
// restores. The core's BUDGET is their sum, so its own guard never binds before them.
module follow_intent_cross_context {
  import follow_intent_core(HOSTS = Set(0), CONTEXTS = Set(0, 1), INSTANCES = Set(0, 1), MAX_OPS = 12,
    IDS = 1.to(48), BUDGET = 1) as M from "./follow_intent"
  pure val HOST_BUDGET = 1
  pure val ENV_BUDGET = 0
  // A host's operation log holds its follows and unfollows; the rest of the spent budget is the
  // environment's.
  def hostSpent: int = Set(0).fold(0, (n, h) => n + M::s.hosts.get(h).log.length())
  def envSpent: int = HOST_BUDGET + ENV_BUDGET - M::s.budget - hostSpent
  // The core's step, with each external action under its own budget.
  action boundedStep = any {
    nondet i = Set(0, 1).oneOf()
    any { M::protocol(i), all { envSpent < ENV_BUDGET, M::settleRefused(i) } },
    nondet k = M::s.calls.oneOf()
    nondet lost = Set(true, false).oneOf()
    any { M::sendChange(k, lost), M::retryChange(k) },
    nondet h = Set(0).oneOf()
    nondet t = Set("O", "T1", "X").oneOf()
    nondet add = Set(true, false).oneOf()
    any { all { hostSpent < HOST_BUDGET, M::userChange(h, t, add) }, all { envSpent < ENV_BUDGET, M::crash(h) } },
    nondet c = Set(0, 1).oneOf()
    nondet e = Set(true, false).oneOf()
    nondet f = Set(true, false).oneOf()
    nondet topic = Set("O", "T1", "X").oneOf()
    nondet g = Set(3, 4).oneOf()
    all { envSpent < ENV_BUDGET, any { M::retire(c), M::collect(c, topic), M::lose(c), M::availability(e, f), M::nextTransfer,
      M::forwardAgain, M::deleteTransferKey, M::collectLatch, M::restoreR1, M::restoreR2, M::restoreR3(g) } },
    M::s' = M::s
  }
  action init = M::init
  action step = boundedStep
  val noSilentDrop = M::noSilentDrop
  val registrationReadWhatItReplaced = M::registrationReadWhatItReplaced
  val changesWaitForStartAndSettle = M::changesWaitForStartAndSettle
  val latchAdoptionDoesNotRecordTransfer = M::latchAdoptionDoesNotRecordTransfer
  val adoptionWaitsForExplanations = M::adoptionWaitsForExplanations
  val resolvedReadKeepsCommittedDeltas = M::resolvedReadKeepsCommittedDeltas
  val lossOnlyForMissingTopics = M::lossOnlyForMissingTopics
  val noDroppedHostTopicReturns = M::noDroppedHostTopicReturns
  val noFollowedHostTopicLeaves = M::noFollowedHostTopicLeaves
  val idPoolNeverExhausted = M::idPoolNeverExhausted
  val addedDropsHaveUnfollowCalls = M::addedDropsHaveUnfollowCalls
  val noStaleAdoption = M::noStaleAdoption
  val storeFaultOnlyAfterRestore = M::storeFaultOnlyAfterRestore
  val storeFaultSignalledOnce = M::storeFaultSignalledOnce
  val contextIsNewOnlyOverAbsent = M::contextIsNewOnlyOverAbsent
  val contextIsNewOncePerBinding = M::contextIsNewOncePerBinding
  val waitOnlyWhenBlocked = M::waitOnlyWhenBlocked
  val allSafety = M::allSafety
  temporal unknownEventuallyResolves = M::unknownEventuallyResolves
  temporal droppedTopicEventuallyLeavesHead = M::droppedTopicEventuallyLeavesHead
  temporal heldTopicEventuallyInHeadOrSignalled = M::heldTopicEventuallyInHeadOrSignalled
  temporal waitEventuallyEnds = M::waitEventuallyEnds
  temporal erasedTransferSignalled = M::erasedTransferSignalled
  observation activationAndSettle = M::activationAndSettle
  observation crashBeforeSettleRecovery = M::crashBeforeSettleRecovery
  observation latchOnlyAdoption = M::latchOnlyAdoption
  observation lostHeadWithMissing = M::lostHeadWithMissing
  observation lostHeadWithoutMissing = M::lostHeadWithoutMissing
  observation challengeWithoutEcho = M::challengeWithoutEcho
  observation retiredHeadAdoption = M::retiredHeadAdoption
  observation supersededResent = M::supersededResent
  observation supersededNotResent = M::supersededNotResent
  observation restoredAnswerSeen = M::restoredAnswerSeen
}

// Guided prefixes on cross_host: the step follows, with the core's own actions, the external events of
// one scripted row, in order, while every protocol step and call runs free; after the last event it runs
// free with no further external event. CASES names the rows that init may choose: 1, fault 17's spot; 2,
// fault 20's spot (both on unknownEventuallyResolves); 3, droppedTopicEventuallyLeavesHead's case; 4,
// erasedTransferSignalled's case; 5 to 8, the spots of faults 16 (resolvedReadKeepsCommittedDeltas), f7
// (storeFaultSignalledOnce), 28 (noStaleAdoption) and f8 (contextIsNewOnlyOverAbsent); 9, fault 20's spot after a texts fault on an adoption.
module follow_intent_guided_cross_host {
  import follow_intent_core(HOSTS = Set(0, 1), CONTEXTS = Set(0), INSTANCES = Set(0, 1), MAX_OPS = 12,
    IDS = 1.to(48), BUDGET = 4) as M from "./follow_intent"
  pure val CASES = Set(1, 2, 3, 4, 5, 6, 7, 8, 9)
  // The scripted rows (instance 0 is HA's on C0, instance 1 HB's on C0):
  //  1: start(0) readTail(0) decide(0) settle(0) begin(0) register(0) resolve(0) settle(0) retire(0)
  //     collect(0, "T1") start(1) readTail(1) decide(1) resolve(1): HB resolves T1's accepted set over the
  //     retired head, whose text T1 is collected (fault 17's spot; retired_partial's head, without its
  //     ordinary registration).
  //  2: start(0) readTail(0) decide(0) settle(0) begin(0) register(0) resolve(0) settle(0)
  //     availability(false, false) lose(0) recover(0, false) readTail(0) decide(0) echoChallenge(0)
  //     availability(true, false) readTail(0) decide(0) settle(0): HA's context is unknown (a challenge
  //     answer without its echo over the lost head) when it settles with no set and no entry, T1 being
  //     recorded (fault 20's spot; the earlier spot held the next registration back with a move back that
  //     never ends, which the temporal properties' premise now excludes).
  //  3: echo_host_unfollow: start(1) userChange(1, "O", false) start(0) readTail(0) decide(0) settle(0)
  //     begin(0) register(0) readTail(1) decide(1) resolve(1) settle(1) begin(1) register(1) settle(1).
  //  4: start(0) readTail(0) decide(0) settle(0) begin(0) register(0) resolve(0) settle(0) nextTransfer
  //     forwardAgain retire(0) start(1) readTail(1) decide(1) resolve(1) settle(1) begin(1) register(1)
  //     resolve(1) settle(1) restoreR3(3) recover(1, false) readTail(1) decide(1) signalStoreFault(1): HB
  //     saw T2's place, which R3 erased (r3_erased_transfer's transfers on one context).
  //  5: unknown_resolved: start(0) readTail(0) decide(0) settle(0) begin(0) register(0)
  //     availability(true, true) resolve(0) userChange(0, "X", true) sendTopic(0, "X", true, false)
  //     availability(true, false) retryTexts(0) resolve(0) settle(0) (fault 16's spot).
  //  6: case 4's transfers with R1 in place of R3: after restoreR1, HA reads C0's lost head, which the
  //     restored answer names T2, and registers it live; HB, which saw T2's place, reads the live head
  //     under T1's latch, signals the rollback, reads again and decides (fault f7's spot).
  //  7: HA activates and settles T1; lose(0); HB reads the lost head and decides the loss with T1
  //     unrecorded; nextTransfer forwardAgain; HB's registration activates T2 and HB settles it; restoreR1;
  //     HA registers C0's lost head again; HB reads the live head under T1's latch, below T2's place, and
  //     decides (fault 28's spot).
  //  8: echo_new_lost_other_host's start: HA activates T1 on C0; lose(0); availability(false, false); HB
  //     starts C0 and decides on a challenge answer without its echo (fault f8's spot, and fault 33's).
  //  9: a texts fault on an adoption: HA activates and settles T1; userChange(0, "X", true); HA's call
  //     commits and its scope registration commits {O, T1, X} with no transfer; availability(true, true);
  //     HB starts, adopts that head under T1's latch, and its texts read fails; availability(true, false)
  //     retryTexts(1) resolve(1) settle(1): HB's context is unknown when it settles the adoption with no
  //     entry (fault 20's spot, as case 2).
  var mode: int
  var phase: int
  action init = {
    nondet m = CASES.oneOf()
    all { M::init, mode' = m, phase' = 0 }
  }
  action free = any {
    nondet i = Set(0, 1).oneOf()
    M::protocol(i),
    nondet k = M::s.calls.oneOf()
    nondet lost = Set(true, false).oneOf()
    any { M::sendChange(k, lost), M::retryChange(k) },
  }
  action external = any {
    all { mode == 1, phase == 0, M::retire(0) },
    all { mode == 1, phase == 1, M::collect(0, "T1") },
    all { mode == 2, phase == 0, M::availability(false, false) },
    all { mode == 2, phase == 1, M::lose(0) },
    all { mode == 2, phase == 2, M::availability(true, false) },
    all { mode == 3, phase == 0, M::userChange(1, "O", false) },
    all { mode == 4, phase == 0, M::nextTransfer },
    all { mode == 4, phase == 1, M::forwardAgain },
    all { mode == 4, phase == 2, M::retire(0) },
    all { mode == 4, phase == 3, M::restoreR3(3) },
    all { mode == 5, phase == 0, M::availability(true, true) },
    all { mode == 5, phase == 1, M::userChange(0, "X", true) },
    all { mode == 5, phase == 2, M::availability(true, false) },
    all { mode == 6, phase == 0, M::nextTransfer },
    all { mode == 6, phase == 1, M::forwardAgain },
    all { mode == 6, phase == 2, M::retire(0) },
    all { mode == 6, phase == 3, M::restoreR1 },
    all { mode == 7, phase == 0, M::lose(0) },
    all { mode == 7, phase == 1, M::nextTransfer },
    all { mode == 7, phase == 2, M::forwardAgain },
    all { mode == 7, phase == 3, M::restoreR1 },
    all { mode == 8, phase == 0, M::lose(0) },
    all { mode == 8, phase == 1, M::availability(false, false) },
    all { mode == 9, phase == 0, M::userChange(0, "X", true) },
    all { mode == 9, phase == 1, M::availability(true, true) },
    all { mode == 9, phase == 2, M::availability(true, false) },
  }
  action step = any {
    all { free, mode' = mode, phase' = phase },
    all { external, mode' = mode, phase' = phase + 1 },
    all { M::s' = M::s, mode' = mode, phase' = phase },
  }
  // The case each row reaches: 1, a resolve over a retired head that misses a collected text; 2 and 9, a
  // settle with no entry of an instance whose context is unknown; 3, droppedTopicEventuallyLeavesHead's
  // antecedent; 4, erasedTransferSignalled's antecedent; 5, a settle after a failed texts read with a
  // change committed while unknown; 6, a decide after a signalled store fault; 7, a decide under a latch
  // the host has not recorded, at a place below one it saw; 8, a challenge without its echo over a head
  // that has a value or a lost mark.
  val caseReached = Set(0, 1).exists(i => {
    val l = M::s.libs.get(i)
    val h = M::s.hosts.get(M::host(i))
    val hd = M::s.heads.get(M::ctx(i))
    if (mode == 1) l.phase == "resolve" and l.answer.head.kind == "retired" and l.resolved.intersect(hd.collected) != Set()
    else if (mode == 2 or mode == 9) l.phase == "settle" and h.unknown.contains(M::ctx(i)) and M::s.entries.forall(e => e.i != i)
    else if (mode == 3) l.phase != "down" and hd.follows.exists(t => M::dropped(h).contains(t))
    else if (mode == 4) l.phase != "down" and h.seen.exists(x => M::erasedByR3(x.t)) and M::placesShownSinceR3
    else if (mode == 5) l.phase == "settle" and l.failedTexts and l.deltas != M::NO_DELTAS
    else if (mode == 6) l.phase == "decide" and l.faultSignalled != ""
    else if (mode == 7) l.phase == "decide" and l.answer.sessionPlace > 0 and l.answer.sessionPlace < l.seenHigh and
      not(h.recorded.contains(l.answer.latch)) and Set("live", "retired").contains(l.answer.head.kind)
    else l.phase == "echoChallenge" and l.answer.head.kind != "absent"
  })
  val noSilentDrop = M::noSilentDrop
  val registrationReadWhatItReplaced = M::registrationReadWhatItReplaced
  val changesWaitForStartAndSettle = M::changesWaitForStartAndSettle
  val latchAdoptionDoesNotRecordTransfer = M::latchAdoptionDoesNotRecordTransfer
  val adoptionWaitsForExplanations = M::adoptionWaitsForExplanations
  val resolvedReadKeepsCommittedDeltas = M::resolvedReadKeepsCommittedDeltas
  val lossOnlyForMissingTopics = M::lossOnlyForMissingTopics
  val noDroppedHostTopicReturns = M::noDroppedHostTopicReturns
  val noFollowedHostTopicLeaves = M::noFollowedHostTopicLeaves
  val idPoolNeverExhausted = M::idPoolNeverExhausted
  val addedDropsHaveUnfollowCalls = M::addedDropsHaveUnfollowCalls
  val noStaleAdoption = M::noStaleAdoption
  val storeFaultOnlyAfterRestore = M::storeFaultOnlyAfterRestore
  val storeFaultSignalledOnce = M::storeFaultSignalledOnce
  val contextIsNewOnlyOverAbsent = M::contextIsNewOnlyOverAbsent
  val contextIsNewOncePerBinding = M::contextIsNewOncePerBinding
  val waitOnlyWhenBlocked = M::waitOnlyWhenBlocked
  val allSafety = M::allSafety
  temporal unknownEventuallyResolves = M::unknownEventuallyResolves
  temporal droppedTopicEventuallyLeavesHead = M::droppedTopicEventuallyLeavesHead
  temporal heldTopicEventuallyInHeadOrSignalled = M::heldTopicEventuallyInHeadOrSignalled
  temporal waitEventuallyEnds = M::waitEventuallyEnds
  temporal erasedTransferSignalled = M::erasedTransferSignalled
  observation activationAndSettle = M::activationAndSettle
  observation crashBeforeSettleRecovery = M::crashBeforeSettleRecovery
  observation latchOnlyAdoption = M::latchOnlyAdoption
  observation lostHeadWithMissing = M::lostHeadWithMissing
  observation lostHeadWithoutMissing = M::lostHeadWithoutMissing
  observation challengeWithoutEcho = M::challengeWithoutEcho
  observation retiredHeadAdoption = M::retiredHeadAdoption
  observation supersededResent = M::supersededResent
  observation supersededNotResent = M::supersededNotResent
  observation restoredAnswerSeen = M::restoredAnswerSeen
  // droppedTopicEventuallyLeavesHead under fairTailCheck alone, without its premise that from some point
  // on no host's intent holds the topic; for comparison only.
  temporal droppedTopicTailCheckOnly =
    (M::fairProtocol and M::fairTailCheck and eventually(always(M::s.echo and not(M::s.storeFault) and M::refusalsEnd))) implies
    Set(0, 1).forall(i => M::TOPICS.forall(t => always((M::s.heads.get(M::ctx(i)).follows.contains(t) and
      M::dropped(M::s.hosts.get(M::host(i))).contains(t) and M::s.libs.get(i).phase != "down") implies
      eventually(not(M::s.heads.get(M::ctx(i)).follows.contains(t)) or
        not(M::dropped(M::s.hosts.get(M::host(i))).contains(t))))))
}

// Guided prefixes on cross_context: the step follows, with the core's own actions, the external events of
// one scripted row, in order, while every protocol step and call runs free; after the last event it runs
// free with no further external event. CASES names the rows that init may choose: 1, fault 17's spot; 2,
// fault 20's spot (both on unknownEventuallyResolves); 3, droppedTopicEventuallyLeavesHead's case; 4,
// erasedTransferSignalled's case; 5 to 8, the spots of faults 16 (resolvedReadKeepsCommittedDeltas), f7
// (storeFaultSignalledOnce), 28 (noStaleAdoption) and f8 (contextIsNewOnlyOverAbsent).
module follow_intent_guided_cross_context {
  import follow_intent_core(HOSTS = Set(0), CONTEXTS = Set(0, 1), INSTANCES = Set(0, 1), MAX_OPS = 12,
    IDS = 1.to(48), BUDGET = 5) as M from "./follow_intent"
  pure val CASES = Set(1, 2, 3, 4, 5, 6, 7, 8)
  // The scripted rows (instance 0 is HA's on C0, instance 1 HA's on C1):
  //  1: start(0) readTail(0) decide(0) settle(0) begin(0) register(0) crash(0) retire(0) collect(0, "T1")
  //     start(0) readTail(0) decide(0) resolve(0): HA resolves its own entry from T1's accepted set over the
  //     retired head, whose text T1 is collected (fault 17's spot; retired_restored_activating's start).
  //  2: start(0) readTail(0) decide(0) settle(0) begin(0) register(0) resolve(0) settle(0)
  //     availability(false, false) lose(0) recover(0, false) readTail(0) decide(0) echoChallenge(0)
  //     availability(true, false) readTail(0) decide(0) settle(0): C0 is unknown when HA settles it with
  //     no set and no entry, T1 being recorded (fault 20's spot, as on cross_host).
  //  3: start(1) userChange(0, "O", false): C1's head follows O, which HA dropped.
  //  4: r3_erased_transfer's HA part: start(0) readTail(0) decide(0) settle(0) begin(0) register(0)
  //     resolve(0) settle(0) nextTransfer forwardAgain retire(1) start(1) readTail(1) decide(1) settle(1)
  //     begin(1) register(1) resolve(1) settle(1) restoreR3(3) recover(1, false) readTail(1) decide(1)
  //     signalStoreFault(1).
  //  5: unknown_resolved, as on cross_host (fault 16's spot).
  //  6: restore_r1: case 4's row up to its settle(1), then restoreR1 recover(0, false) readTail(0)
  //     decide(0) signalStoreFault(0) readTail(0) decide(0) (fault f7's spot).
  //  7: start(0) readTail(0) decide(0) settle(0) begin(0) register(0) crash(0) lose(0) start(0)
  //     readTail(0) decide(0) loss(0) nextTransfer forwardAgain begin(0) register(0) resolve(0) settle(0)
  //     restoreR1 start(1) readTail(1) decide(1): HA, which saw T2's place and never recorded T1, reads
  //     C1's head, which R1 kept, under T1's latch (fault 28's spot).
  //  8: start(1) lose(1) availability(false, false) readTail(1) decide(1): a challenge answer without its
  //     echo over C1's lost mark (fault f8's spot).
  var mode: int
  var phase: int
  action init = {
    nondet m = CASES.oneOf()
    all { M::init, mode' = m, phase' = 0 }
  }
  action free = any {
    nondet i = Set(0, 1).oneOf()
    M::protocol(i),
    nondet k = M::s.calls.oneOf()
    nondet lost = Set(true, false).oneOf()
    any { M::sendChange(k, lost), M::retryChange(k) },
  }
  action external = any {
    all { mode == 1, phase == 0, M::crash(0) },
    all { mode == 1, phase == 1, M::retire(0) },
    all { mode == 1, phase == 2, M::collect(0, "T1") },
    all { mode == 2, phase == 0, M::availability(false, false) },
    all { mode == 2, phase == 1, M::lose(0) },
    all { mode == 2, phase == 2, M::availability(true, false) },
    all { mode == 3, phase == 0, M::userChange(0, "O", false) },
    all { mode == 4, phase == 0, M::nextTransfer },
    all { mode == 4, phase == 1, M::forwardAgain },
    all { mode == 4, phase == 2, M::retire(1) },
    all { mode == 4, phase == 3, M::restoreR3(3) },
    all { mode == 5, phase == 0, M::availability(true, true) },
    all { mode == 5, phase == 1, M::userChange(0, "X", true) },
    all { mode == 5, phase == 2, M::availability(true, false) },
    all { mode == 6, phase == 0, M::nextTransfer },
    all { mode == 6, phase == 1, M::forwardAgain },
    all { mode == 6, phase == 2, M::retire(1) },
    all { mode == 6, phase == 3, M::restoreR1 },
    all { mode == 7, phase == 0, M::crash(0) },
    all { mode == 7, phase == 1, M::lose(0) },
    all { mode == 7, phase == 2, M::nextTransfer },
    all { mode == 7, phase == 3, M::forwardAgain },
    all { mode == 7, phase == 4, M::restoreR1 },
    all { mode == 8, phase == 0, M::lose(1) },
    all { mode == 8, phase == 1, M::availability(false, false) },
  }
  action step = any {
    all { free, mode' = mode, phase' = phase },
    all { external, mode' = mode, phase' = phase + 1 },
    all { M::s' = M::s, mode' = mode, phase' = phase },
  }
  // The case each row reaches: 1, a resolve over a retired head that misses a collected text; 2 and 9, a
  // settle with no entry of an instance whose context is unknown; 3, droppedTopicEventuallyLeavesHead's
  // antecedent; 4, erasedTransferSignalled's antecedent; 5, a settle after a failed texts read with a
  // change committed while unknown; 6, a decide after a signalled store fault; 7, a decide under a latch
  // the host has not recorded, at a place below one it saw; 8, a challenge without its echo over a head
  // that has a value or a lost mark.
  val caseReached = Set(0, 1).exists(i => {
    val l = M::s.libs.get(i)
    val h = M::s.hosts.get(M::host(i))
    val hd = M::s.heads.get(M::ctx(i))
    if (mode == 1) l.phase == "resolve" and l.answer.head.kind == "retired" and l.resolved.intersect(hd.collected) != Set()
    else if (mode == 2 or mode == 9) l.phase == "settle" and h.unknown.contains(M::ctx(i)) and M::s.entries.forall(e => e.i != i)
    else if (mode == 3) l.phase != "down" and hd.follows.exists(t => M::dropped(h).contains(t))
    else if (mode == 4) l.phase != "down" and h.seen.exists(x => M::erasedByR3(x.t)) and M::placesShownSinceR3
    else if (mode == 5) l.phase == "settle" and l.failedTexts and l.deltas != M::NO_DELTAS
    else if (mode == 6) l.phase == "decide" and l.faultSignalled != ""
    else if (mode == 7) l.phase == "decide" and l.answer.sessionPlace > 0 and l.answer.sessionPlace < l.seenHigh and
      not(h.recorded.contains(l.answer.latch)) and Set("live", "retired").contains(l.answer.head.kind)
    else l.phase == "echoChallenge" and l.answer.head.kind != "absent"
  })
  val noSilentDrop = M::noSilentDrop
  val registrationReadWhatItReplaced = M::registrationReadWhatItReplaced
  val changesWaitForStartAndSettle = M::changesWaitForStartAndSettle
  val latchAdoptionDoesNotRecordTransfer = M::latchAdoptionDoesNotRecordTransfer
  val adoptionWaitsForExplanations = M::adoptionWaitsForExplanations
  val resolvedReadKeepsCommittedDeltas = M::resolvedReadKeepsCommittedDeltas
  val lossOnlyForMissingTopics = M::lossOnlyForMissingTopics
  val noDroppedHostTopicReturns = M::noDroppedHostTopicReturns
  val noFollowedHostTopicLeaves = M::noFollowedHostTopicLeaves
  val idPoolNeverExhausted = M::idPoolNeverExhausted
  val addedDropsHaveUnfollowCalls = M::addedDropsHaveUnfollowCalls
  val noStaleAdoption = M::noStaleAdoption
  val storeFaultOnlyAfterRestore = M::storeFaultOnlyAfterRestore
  val storeFaultSignalledOnce = M::storeFaultSignalledOnce
  val contextIsNewOnlyOverAbsent = M::contextIsNewOnlyOverAbsent
  val contextIsNewOncePerBinding = M::contextIsNewOncePerBinding
  val waitOnlyWhenBlocked = M::waitOnlyWhenBlocked
  val allSafety = M::allSafety
  temporal unknownEventuallyResolves = M::unknownEventuallyResolves
  temporal droppedTopicEventuallyLeavesHead = M::droppedTopicEventuallyLeavesHead
  temporal heldTopicEventuallyInHeadOrSignalled = M::heldTopicEventuallyInHeadOrSignalled
  temporal waitEventuallyEnds = M::waitEventuallyEnds
  temporal erasedTransferSignalled = M::erasedTransferSignalled
  observation activationAndSettle = M::activationAndSettle
  observation crashBeforeSettleRecovery = M::crashBeforeSettleRecovery
  observation latchOnlyAdoption = M::latchOnlyAdoption
  observation lostHeadWithMissing = M::lostHeadWithMissing
  observation lostHeadWithoutMissing = M::lostHeadWithoutMissing
  observation challengeWithoutEcho = M::challengeWithoutEcho
  observation retiredHeadAdoption = M::retiredHeadAdoption
  observation supersededResent = M::supersededResent
  observation supersededNotResent = M::supersededNotResent
  observation restoredAnswerSeen = M::restoredAnswerSeen
}

// cross_host with a step counter: every step, the do-nothing step too, counts, and the step stops at
// depth DEPTH.
module follow_intent_depth_cross_host {
  import follow_intent_core(HOSTS = Set(0, 1), CONTEXTS = Set(0), INSTANCES = Set(0, 1), MAX_OPS = 12,
    IDS = 1.to(48), BUDGET = 1) as M from "./follow_intent"
  pure val HOST_BUDGET = 0
  pure val ENV_BUDGET = 1
  pure val DEPTH = 20
  var depth: int
  // A host's operation log holds its follows and unfollows; the rest of the spent budget is the
  // environment's.
  def hostSpent: int = Set(0, 1).fold(0, (n, h) => n + M::s.hosts.get(h).log.length())
  def envSpent: int = HOST_BUDGET + ENV_BUDGET - M::s.budget - hostSpent
  // The core's step, with each external action under its own budget.
  action boundedStep = any {
    nondet i = Set(0, 1).oneOf()
    any { M::protocol(i), all { envSpent < ENV_BUDGET, M::settleRefused(i) } },
    nondet k = M::s.calls.oneOf()
    nondet lost = Set(true, false).oneOf()
    any { M::sendChange(k, lost), M::retryChange(k) },
    nondet h = Set(0, 1).oneOf()
    nondet t = Set("O", "T1", "X").oneOf()
    nondet add = Set(true, false).oneOf()
    any { all { hostSpent < HOST_BUDGET, M::userChange(h, t, add) }, all { envSpent < ENV_BUDGET, M::crash(h) } },
    nondet c = Set(0).oneOf()
    nondet e = Set(true, false).oneOf()
    nondet f = Set(true, false).oneOf()
    nondet topic = Set("O", "T1", "X").oneOf()
    nondet g = Set(3, 4).oneOf()
    all { envSpent < ENV_BUDGET, any { M::retire(c), M::collect(c, topic), M::lose(c), M::availability(e, f), M::nextTransfer,
      M::forwardAgain, M::deleteTransferKey, M::collectLatch, M::restoreR1, M::restoreR2, M::restoreR3(g) } },
    M::s' = M::s
  }
  action init = all { M::init, depth' = 0 }
  action step = all { depth < DEPTH, depth' = depth + 1, boundedStep }
  val noSilentDrop = M::noSilentDrop
  val registrationReadWhatItReplaced = M::registrationReadWhatItReplaced
  val changesWaitForStartAndSettle = M::changesWaitForStartAndSettle
  val latchAdoptionDoesNotRecordTransfer = M::latchAdoptionDoesNotRecordTransfer
  val adoptionWaitsForExplanations = M::adoptionWaitsForExplanations
  val resolvedReadKeepsCommittedDeltas = M::resolvedReadKeepsCommittedDeltas
  val lossOnlyForMissingTopics = M::lossOnlyForMissingTopics
  val noDroppedHostTopicReturns = M::noDroppedHostTopicReturns
  val noFollowedHostTopicLeaves = M::noFollowedHostTopicLeaves
  val idPoolNeverExhausted = M::idPoolNeverExhausted
  val addedDropsHaveUnfollowCalls = M::addedDropsHaveUnfollowCalls
  val noStaleAdoption = M::noStaleAdoption
  val storeFaultOnlyAfterRestore = M::storeFaultOnlyAfterRestore
  val storeFaultSignalledOnce = M::storeFaultSignalledOnce
  val contextIsNewOnlyOverAbsent = M::contextIsNewOnlyOverAbsent
  val contextIsNewOncePerBinding = M::contextIsNewOncePerBinding
  val waitOnlyWhenBlocked = M::waitOnlyWhenBlocked
  val allSafety = M::allSafety
  temporal unknownEventuallyResolves = M::unknownEventuallyResolves
  temporal droppedTopicEventuallyLeavesHead = M::droppedTopicEventuallyLeavesHead
  temporal heldTopicEventuallyInHeadOrSignalled = M::heldTopicEventuallyInHeadOrSignalled
  temporal waitEventuallyEnds = M::waitEventuallyEnds
  temporal erasedTransferSignalled = M::erasedTransferSignalled
  observation activationAndSettle = M::activationAndSettle
  observation crashBeforeSettleRecovery = M::crashBeforeSettleRecovery
  observation latchOnlyAdoption = M::latchOnlyAdoption
  observation lostHeadWithMissing = M::lostHeadWithMissing
  observation lostHeadWithoutMissing = M::lostHeadWithoutMissing
  observation challengeWithoutEcho = M::challengeWithoutEcho
  observation retiredHeadAdoption = M::retiredHeadAdoption
  observation supersededResent = M::supersededResent
  observation supersededNotResent = M::supersededNotResent
  observation restoredAnswerSeen = M::restoredAnswerSeen
}
