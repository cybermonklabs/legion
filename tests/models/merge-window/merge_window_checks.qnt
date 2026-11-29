/// The models pipeline's two modules (dispatch://INFRA-6551). The simulator samples `merge_window_full`, the full
/// model; TLC checks every state of `merge_window_checks`, a fixture. Each names the properties of `merge_window`,
/// so both tools check one text, and each counts transitions, saturating at 3, to bound the race's length from
/// both sides: no behavior races in one transition, and one races in two.

module merge_window_full {
  import merge_window as W from "./merge_window"

  var transitions: int
  action init = all { W::init, transitions' = 0 }
  action step = all { W::step, transitions' = if (transitions < 3) transitions + 1 else 3 }

  val entryRespectsCurrent = W::entryRespectsCurrent
  val holdersReady = W::holdersReady
  val holdersHigher = W::holdersHigher
  val holdersConflict = W::holdersConflict
  val highestNeverHeld = W::highestNeverHeld
  val windowNeverDequeues = W::windowNeverDequeues
  val noRace = W::noRace
  val noRaceInOneTransition = transitions >= 2 or W::noRace
  val noRaceInTwoTransitions = transitions >= 3 or W::noRace
  val someEntered = W::someEntered
  val someHeld = W::someHeld
  val someFreed = W::someFreed
  val someLanded = W::someLanded
}

/// The fixture restricts the environment so that every state can be checked; its results do not establish the
/// properties of the unrestricted model.
module merge_window_checks {
  import merge_window as W from "./merge_window"

  var transitions: int

  // Requests 1 and 2 can enter: 1 on an approval at an old head, 2 approved at its head. 3 and 4 have a failed
  // required check. 4 conflicts with 2 above it, so 2 holds 4.
  pure val facts = { ...W::initialFacts, prs: W::PRS.mapBy(n => {
    val p = W::initialPR(n)
    { ...p, failedChecks: if (n == 3 or n == 4) Set("ci-ok") else Set() }
  }) }
  action init = all { W::state' = W::startState(facts, List()), transitions' = 0 }
  // Request 2 closes; its close or any queue move can be the one lost event.
  action closeHolder = { nondet delivered = Set(true, false).oneOf() W::closePR(2, delivered) }
  action step = all {
    any {
      closeHolder, W::evaluate, W::reconcile, W::enter1, W::enter2, W::enter3, W::enter4,
      W::build, W::resolveGroup, W::mergeGroup, W::ejectGroup, W::stutter,
    },
    transitions' = if (transitions < 3) transitions + 1 else 3,
  }

  val entryRespectsCurrent = W::entryRespectsCurrent
  val holdersReady = W::holdersReady
  val holdersHigher = W::holdersHigher
  val holdersConflict = W::holdersConflict
  val highestNeverHeld = W::highestNeverHeld
  val windowNeverDequeues = W::windowNeverDequeues
  val noRace = W::noRace
  val noRaceInOneTransition = transitions >= 2 or W::noRace
  val noRaceInTwoTransitions = transitions >= 3 or W::noRace
  val someEntered = W::someEntered
  val someHeld = W::someHeld
  val someFreed = W::someFreed
  val someLanded = W::someLanded
  temporal staleBecomesCurrent = W::staleBecomesCurrent
  temporal holderEventuallyReleased = W::holderEventuallyReleased
  temporal readyReachesQueue = W::readyReachesQueue
  temporal staleWithoutEvaluator = W::staleWithoutEvaluator
  temporal staleWithoutReconcile = W::staleWithoutReconcile
  temporal holderWithoutEvaluator = W::holderWithoutEvaluator
  temporal readyWithoutMerger = W::readyWithoutMerger
}
