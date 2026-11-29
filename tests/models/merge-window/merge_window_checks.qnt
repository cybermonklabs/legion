/// The models pipeline's two modules (dispatch://INFRA-6551). The simulator samples `merge_window_full`, the full
/// model; TLC checks every state of `merge_window_checks`, five fixtures chosen at init. Each module names the
/// properties of `merge_window`, so both tools check one text, and each counts
/// transitions, saturating at 3, to bound the race's length from both sides: no behavior races in one transition,
/// and one races in two.

module merge_window_full {
  import merge_window(PRS = Set(1, 2, 3, 4), HEADS = Set(1, 2, 3, 4, 5, 6, 7, 8)) as W from "./merge_window"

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

/// TLC's fixtures. Each behavior starts in one of five fixed states, chosen at init, and has one environment action
/// (that fixture's), with the system's actions, the queue and the one lost event. They do not hold every action of
/// R5: TLC finishes no slice of the full environment at the ci setting (README, "TLC, the full environment"), so
/// those actions are checked by the simulator only. Each fixture exists for a property or a planted fault that the
/// others cannot reach. Their results do not establish the properties of the unrestricted model.
module merge_window_checks {
  import merge_window(PRS = Set(1, 2, 3, 4), HEADS = Set(1, 2, 3, 4, 5, 6, 7, 8)) as W from "./merge_window"

  var envSlice: str
  var transitions: int
  pure val SLICES = Set("close-holder", "failed-holder", "shared-head", "unread-issue", "top-ready")
  // Only 2 can enter, and 2 holds 4: staleBecomesCurrent, holderEventuallyReleased, the race, own-push-only and
  // window-dequeues. The environment closes 2, or (failed-holder) fails 2's required check while its approval
  // stays, which approval-only reads as still ready.
  pure val closeHolderFacts = { ...W::initialFacts, prs: W::PRS.mapBy(n => {
    val p = W::initialPR(n)
    { ...p, failedChecks: if (n == 3 or n == 4) Set("ci-ok") else Set() }
  }) }
  // The shared head of dispatch://INFRA-6534/spec R6: 2 is the top ready request, 3 shares 2's head and ranks
  // below 1, 1 is ready between them, and every pair of distinct heads conflicts: topReachesQueue and
  // shared-head-per-member. Request 4 is closed. The environment closes 1.
  pure val sharedFacts = { ...W::initialFacts,
    conflicts: tuples(W::HEADS, W::HEADS).filter(e => e._1 != e._2),
    prs: W::initialFacts.prs
      .setBy(1, p => { ...p, approvals: Set(1), rank: { ...p.rank, priority: 1, boardRank: "V" } })
      .setBy(3, p => { ...p, head: 2, factsHead: 2, checksHead: 2, rank: { ...p.rank, project: "A", boardRank: "a" } })
      .setBy(4, p => { ...p, status: "closed" }) }
  // 1 is ready and above 2, which conflicts with it, but 1's issue link is unread, so 2 is Not judged until the
  // reconcile reads it: unread-as-none reads the link as no issue and lets 2 enter. The environment closes 1.
  pure val unreadIssueFacts = { ...closeHolderFacts, prs: closeHolderFacts.prs
    .setBy(1, p => { ...p, approvals: Set(1), rank: { ...p.rank, known: false, unread: "issue" } }) }
  // 1 is ready at P0 and 3 (failed check, still a subject) does not conflict with it: ignore-conflicts names 1 as
  // 3's holder. The environment closes 1.
  pure val topReadyFacts = { ...closeHolderFacts, prs: closeHolderFacts.prs.setBy(1, p => { ...p, approvals: Set(1) }) }
  pure def factsOf(s: str): W::Facts =
    if (s == "shared-head") sharedFacts else if (s == "unread-issue") unreadIssueFacts
    else if (s == "top-ready") topReadyFacts else closeHolderFacts
  action init = { nondet s = SLICES.oneOf() all { W::state' = W::startState(factsOf(s), List()), envSlice' = s, transitions' = 0 } }

  action env = {
    nondet d = Set(true, false).oneOf()
    any {
      all { envSlice == "close-holder", W::closePR(2, d) },
      all { envSlice == "failed-holder", W::checks(2, true, d) },
      all { envSlice == "shared-head" or envSlice == "unread-issue" or envSlice == "top-ready", W::closePR(1, d) },
    }
  }
  action step = all {
    any {
      env, W::evaluate, W::reconcile, W::enterAny,
      W::build, W::resolveGroup, W::mergeGroup, W::ejectGroup, W::stutter,
    },
    envSlice' = envSlice,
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
  temporal topReachesQueue = W::topReachesQueue
  temporal staleWithoutEvaluator = W::staleWithoutEvaluator
  temporal staleWithoutReconcile = W::staleWithoutReconcile
  temporal holderWithoutEvaluator = W::holderWithoutEvaluator
  temporal readyWithoutMerger = W::readyWithoutMerger
  temporal topWithoutMerger = W::topWithoutMerger
}
