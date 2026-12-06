/// Exhaustive depth bounds count every transition, including stutters: the race's minimality and the
/// bounded exhaustive check of the safety properties.
module race_bounds {
  import merge_window(PRS = Set(1, 2, 3, 4), HEADS = Set(1, 2, 3, 4, 5, 6, 7, 8)).* from "./merge_window"
  var depth: int

  // The full model's start under either rank setting (R19), which no event changes.
  action boundedInit = all { settingsInit, depth' = 0 }
  action boundedStep(limit: int): bool = any {
    all { depth < limit, step, depth' = depth + 1 },
    all { depth == limit, state' = state, depth' = depth },
  }
  action depthZero = boundedStep(0)
  action depthOne = boundedStep(1)
  action depthTwo = boundedStep(2)
  action depthThree = boundedStep(3)

  // Model-local aliases for the shared runner (README, "Every original check and where it runs"). Each equals the
  // definition of `merge_window` it names, declared here so that a manifest property, whose name is unique across
  // the model, can check it from `boundedInit` with `depthOne`, `depthTwo` or `depthThree`. None changes a property.
  val noRaceInDepthOne = noRace
  val noRaceInDepthTwo = noRace
  val entryRespectsCurrentInDepthThree = entryRespectsCurrent
  val holdersReadyInDepthThree = holdersReady
  val holdersHigherInDepthThree = holdersHigher
  val holdersConflictInDepthThree = holdersConflict
  val highestNeverHeldInDepthThree = highestNeverHeld
  val windowNeverDequeuesInDepthThree = windowNeverDequeues
  val stackNeverHoldsItselfInDepthThree = stackNeverHoldsItself
  val queuedConflictNeverFreeInDepthThree = queuedConflictNeverFree
  val orderEntrySafeInDepthThree = orderEntrySafe
  val orderConflictAcyclicInDepthThree = orderConflictAcyclic
  val queuedWorkPreservedInDepthThree = queuedWorkPreserved
  val capRespectedInDepthThree = capRespected
  val capByRankInDepthThree = capByRank
  val giveWayOnlyPastReadGapInDepthThree = giveWayOnlyPastReadGap
}
