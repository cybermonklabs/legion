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
      M::forwardAgain, M::endTransfer, M::restoreR1, M::restoreR2, M::restoreR3(g) } },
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
      M::forwardAgain, M::endTransfer, M::restoreR1, M::restoreR2, M::restoreR3(g) } },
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
// erasedTransferSignalled's case.
module follow_intent_guided_cross_host {
  import follow_intent_core(HOSTS = Set(0, 1), CONTEXTS = Set(0), INSTANCES = Set(0, 1), MAX_OPS = 12,
    IDS = 1.to(48), BUDGET = 4) as M from "./follow_intent"
  pure val CASES = Set(1, 2, 3, 4)
  // The scripted rows (instance 0 is HA's on C0, instance 1 HB's on C0):
  //  1: start(0) readTail(0) decide(0) settle(0) begin(0) register(0) resolve(0) settle(0) retire(0)
  //     collect(0, "T1") start(1) readTail(1) decide(1) resolve(1): HB resolves T1's accepted set over the
  //     retired head, whose text T1 is collected (fault 17's spot; retired_partial's head, without its
  //     ordinary registration).
  //  2: start(0) readTail(0) decide(0) settle(0) begin(0) register(0) resolve(0) settle(0)
  //     availability(false, false) start(1) readTail(1) decide(1) availability(true, false) readTail(1)
  //     decide(1) resolve(1) settle(1) nextTransfer begin(1) register(1): HB's context is unknown when it
  //     settles T1 with no entry, and the pending move back holds its next registration (fault 20's spot).
  //  3: echo_host_unfollow: start(1) userChange(1, "O", false) start(0) readTail(0) decide(0) settle(0)
  //     begin(0) register(0) readTail(1) decide(1) resolve(1) settle(1) begin(1) register(1) settle(1).
  //  4: start(0) readTail(0) decide(0) settle(0) begin(0) register(0) resolve(0) settle(0) nextTransfer
  //     forwardAgain retire(0) start(1) readTail(1) decide(1) resolve(1) settle(1) begin(1) register(1)
  //     resolve(1) settle(1) restoreR3(3) recover(1, false) readTail(1) decide(1) signalStoreFault(1): HB
  //     saw T2's place, which R3 erased (r3_erased_transfer's transfers on one context).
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
    all { mode == 2, phase == 1, M::availability(true, false) },
    all { mode == 2, phase == 2, M::nextTransfer },
    all { mode == 3, phase == 0, M::userChange(1, "O", false) },
    all { mode == 4, phase == 0, M::nextTransfer },
    all { mode == 4, phase == 1, M::forwardAgain },
    all { mode == 4, phase == 2, M::retire(0) },
    all { mode == 4, phase == 3, M::restoreR3(3) },
  }
  action step = any {
    all { free, mode' = mode, phase' = phase },
    all { external, mode' = mode, phase' = phase + 1 },
    all { M::s' = M::s, mode' = mode, phase' = phase },
  }
  // The case each row reaches: 1, a resolve over a retired head that misses a collected text; 2, a settle
  // with no entry of an instance whose context is unknown; 3, droppedTopicEventuallyLeavesHead's
  // antecedent; 4, erasedTransferSignalled's antecedent.
  val caseReached = Set(0, 1).exists(i => {
    val l = M::s.libs.get(i)
    val h = M::s.hosts.get(M::host(i))
    val hd = M::s.heads.get(M::ctx(i))
    if (mode == 1) l.phase == "resolve" and l.answer.head.kind == "retired" and l.resolved.intersect(hd.collected) != Set()
    else if (mode == 2) l.phase == "settle" and h.unknown.contains(M::ctx(i)) and M::s.entries.forall(e => e.i != i)
    else if (mode == 3) l.phase != "down" and hd.follows.exists(t => M::dropped(h).contains(t))
    else l.phase != "down" and h.seen.exists(x => M::erasedByR3(x.t)) and M::placesShownSinceR3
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

// Guided prefixes on cross_context: the step follows, with the core's own actions, the external events of
// one scripted row, in order, while every protocol step and call runs free; after the last event it runs
// free with no further external event. CASES names the rows that init may choose: 1, fault 17's spot; 2,
// fault 20's spot (both on unknownEventuallyResolves); 3, droppedTopicEventuallyLeavesHead's case; 4,
// erasedTransferSignalled's case.
module follow_intent_guided_cross_context {
  import follow_intent_core(HOSTS = Set(0), CONTEXTS = Set(0, 1), INSTANCES = Set(0, 1), MAX_OPS = 12,
    IDS = 1.to(48), BUDGET = 4) as M from "./follow_intent"
  pure val CASES = Set(1, 2, 3, 4)
  // The scripted rows (instance 0 is HA's on C0, instance 1 HA's on C1):
  //  1: start(0) readTail(0) decide(0) settle(0) begin(0) register(0) crash(0) retire(0) collect(0, "T1")
  //     start(0) readTail(0) decide(0) resolve(0): HA resolves its own entry from T1's accepted set over the
  //     retired head, whose text T1 is collected (fault 17's spot; retired_restored_activating's start).
  //  2: start(0) readTail(0) decide(0) settle(0) begin(0) register(0) resolve(0) settle(0)
  //     availability(false, false) start(1) readTail(1) decide(1) availability(true, false) readTail(1)
  //     decide(1) settle(1) nextTransfer begin(1) register(1): C1 is unknown when HA settles it with no
  //     set and no entry, and the pending move back holds its next registration (fault 20's spot).
  //  3: start(1) userChange(0, "O", false): C1's head follows O, which HA dropped.
  //  4: r3_erased_transfer's HA part: start(0) readTail(0) decide(0) settle(0) begin(0) register(0)
  //     resolve(0) settle(0) nextTransfer forwardAgain retire(1) start(1) readTail(1) decide(1) settle(1)
  //     begin(1) register(1) resolve(1) settle(1) restoreR3(3) recover(1, false) readTail(1) decide(1)
  //     signalStoreFault(1).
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
    all { mode == 2, phase == 1, M::availability(true, false) },
    all { mode == 2, phase == 2, M::nextTransfer },
    all { mode == 3, phase == 0, M::userChange(0, "O", false) },
    all { mode == 4, phase == 0, M::nextTransfer },
    all { mode == 4, phase == 1, M::forwardAgain },
    all { mode == 4, phase == 2, M::retire(1) },
    all { mode == 4, phase == 3, M::restoreR3(3) },
  }
  action step = any {
    all { free, mode' = mode, phase' = phase },
    all { external, mode' = mode, phase' = phase + 1 },
    all { M::s' = M::s, mode' = mode, phase' = phase },
  }
  // The case each row reaches: 1, a resolve over a retired head that misses a collected text; 2, a settle
  // with no entry of an instance whose context is unknown; 3, droppedTopicEventuallyLeavesHead's
  // antecedent; 4, erasedTransferSignalled's antecedent.
  val caseReached = Set(0, 1).exists(i => {
    val l = M::s.libs.get(i)
    val h = M::s.hosts.get(M::host(i))
    val hd = M::s.heads.get(M::ctx(i))
    if (mode == 1) l.phase == "resolve" and l.answer.head.kind == "retired" and l.resolved.intersect(hd.collected) != Set()
    else if (mode == 2) l.phase == "settle" and h.unknown.contains(M::ctx(i)) and M::s.entries.forall(e => e.i != i)
    else if (mode == 3) l.phase != "down" and hd.follows.exists(t => M::dropped(h).contains(t))
    else l.phase != "down" and h.seen.exists(x => M::erasedByR3(x.t)) and M::placesShownSinceR3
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
      M::forwardAgain, M::endTransfer, M::restoreR1, M::restoreR2, M::restoreR3(g) } },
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
