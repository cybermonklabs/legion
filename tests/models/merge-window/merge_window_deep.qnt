/// The models pipeline's deep exhaustive module (dispatch://INFRA-6551): TLC checks every reachable state of the
/// full environment, every action of R5 with its per-behavior bound and the one lost event, on three requests,
/// which R3 allows. It keeps every definition, action and property of `merge_window`, so the planted faults patch
/// the call it runs. Two reductions keep the state small, each losing no behavior a property reads (README,
/// "The deep module"):
/// - Instance: requests 1, 2 and 4 and heads 1 to 6. Heads 6, 7 and 8 are interchangeable (no request starts at
///   one, no approval or initial conflict names one, and each catalog answer treats them alike), and a behavior
///   pushes once, so head 6 stands for all three.
/// - Queue: GitHub's merge queue by its effects. With three requests every prefix group can be built, so a group
///   result and its merge or ejection is one step: the queue's first one or two requests land, or one request is
///   ejected for a failed or timed-out group, with the same budgets. The group bookkeeping that the full model
///   carries between those steps is read by no property.
module merge_window_deep {
  import merge_window(PRS = Set(1, 2, 4), HEADS = Set(1, 2, 3, 4, 5, 6)) as W from "./merge_window"

  var transitions: int

  // A passed group of count requests merges them, count at most MERGE_LIMIT.
  action land(count: int): bool = {
    nondet edges = W::CATALOG.oneOf()
    nondet delivered = Set(true, false).oneOf()
    all {
      W::state.queue.length() >= count, W::lossAllowed(delivered),
      W::state' = W::landing(W::state, W::front(W::state.queue, count), edges, delivered),
    }
  }
  // A failed or timed-out group ejects its final request, the one at index.
  action eject(index: int, result: str): bool = {
    val event = if (result == "failed") "group-failed" else "group-timed-out"
    nondet delivered = Set(true, false).oneOf()
    all {
      W::budget(event), W::state.queue.indices().contains(index), W::lossAllowed(delivered),
      W::state' = W::ejection(W::touched(W::state, event), Set(W::state.queue.nth(index)), event, delivered),
    }
  }
  action queueResult = any {
    { nondet count = 1.to(W::MERGE_LIMIT).oneOf() land(count) },
    { nondet index = W::state.queue.indices().oneOf() nondet result = Set("failed", "timed-out").oneOf() eject(index, result) },
  }

  action init = all { W::init, transitions' = 0 }
  action step = all {
    any { W::environment, W::evaluate, W::reconcile, W::enterAny, queueResult, W::stutter },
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

  // The queue's fairness: a nonempty queue eventually lands or ejects a request, as the full model's fair build,
  // result, merge and ejection give.
  temporal fairQueue = weakFair(queueResult, W::state)
  temporal fair = and { W::fairEvaluate, W::fairReconcile, W::fairMerger, fairQueue }
  temporal staleBecomesCurrent = fair implies W::staleSettles
  temporal staleWithoutEvaluator = and { W::fairReconcile, W::fairMerger, fairQueue } implies W::staleSettles
  temporal staleWithoutReconcile = and { W::fairEvaluate, W::fairMerger, fairQueue } implies W::staleSettles
  temporal readyReachesQueue = fair implies W::readyEnters
  temporal readyWithoutMerger = and { W::fairEvaluate, W::fairReconcile, fairQueue } implies W::readyEnters
  temporal holderEventuallyReleased = fair implies W::holderReleased
  temporal holderWithoutEvaluator = and { W::fairReconcile, W::fairMerger, fairQueue } implies W::holderReleased
  temporal topReachesQueue = fair implies W::topEnters
  temporal topWithoutMerger = and { W::fairEvaluate, W::fairReconcile, fairQueue } implies W::topEnters
}
