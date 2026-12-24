// The configurations of follow_intent_core that the exhaustive stage checks: two instances each, at the
// main module's operation bound and change-id pool. BUDGET is the largest external-work budget whose
// combined invariant run TLC finished within 60 minutes. Each module re-exports every invariant, temporal
// property and observation of the core.

// Two hosts with one context, context 0, which is new to both: the races between the hosts on that
// context's head, both transfers and the restores. Each host has one instance, so only an instance's
// own entries and pending settle can block its decision.
module follow_intent_cross_host {
  import follow_intent_core(HOSTS = Set(0, 1), CONTEXTS = Set(0), INSTANCES = Set(0, 1), MAX_OPS = 12,
    IDS = 1.to(48), BUDGET = 12) as M from "./follow_intent"
  action init = M::init
  action step = M::step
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
module follow_intent_cross_context {
  import follow_intent_core(HOSTS = Set(0), CONTEXTS = Set(0, 1), INSTANCES = Set(0, 1), MAX_OPS = 12,
    IDS = 1.to(48), BUDGET = 12) as M from "./follow_intent"
  action init = M::init
  action step = M::step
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
