/// The models pipeline's two modules. The simulator samples `merge_window_full`, the full
/// model; TLC checks every state of `merge_window_checks`, eighteen fixtures chosen at init. Each module names the
/// properties of `merge_window`, so both tools check one text, and each counts
/// transitions, saturating at 3, to bound the race's length from both sides: no behavior races in one transition,
/// and one races in two.

module merge_window_full {
  import merge_window(PRS = Set(1, 2, 3, 4), HEADS = Set(1, 2, 3, 4, 5, 6, 7, 8)) as W from "./merge_window"

  var transitions: int
  // The full model's start under either rank setting (R19), which no event changes.
  action init = all { W::settingsInit, transitions' = 0 }
  action step = all { W::step, transitions' = if (transitions < 3) transitions + 1 else 3 }
  // Directed replay source for the saved lost-enqueue regression, independent of simulator action/seed changes.
  // Keep the original choices: request 1 enters with its event lost, then request 2 enters with delivery.
  action lostEnqueueStep = {
    nondet n = (if (transitions == 0) Set(1) else Set(2)).oneOf()
    nondet delivered = (if (transitions == 0) Set(false) else Set(true)).oneOf()
    all { transitions < 2, W::enter(n, delivered), transitions' = transitions + 1 }
  }

  val entryRespectsCurrent = W::entryRespectsCurrent
  val holdersReady = W::holdersReady
  val holdersHigher = W::holdersHigher
  val holdersConflict = W::holdersConflict
  val highestNeverHeld = W::highestNeverHeld
  val windowNeverDequeues = W::windowNeverDequeues
  val stackNeverHoldsItself = W::stackNeverHoldsItself
  val queuedConflictNeverFree = W::queuedConflictNeverFree
  val orderEntrySafe = W::orderEntrySafe
  val orderConflictAcyclic = W::orderConflictAcyclic
  val queuedWorkPreserved = W::queuedWorkPreserved
  val capRespected = W::capRespected
  val capByRank = W::capByRank
  val giveWayOnlyPastReadGap = W::giveWayOnlyPastReadGap
  val noRace = W::noRace
  val noRaceInOneTransition = transitions >= 2 or W::noRace
  val noRaceInTwoTransitions = transitions >= 3 or W::noRace
  val someEntered = W::someEntered
  val someHeld = W::someHeld
  val someFreed = W::someFreed
  val someLanded = W::someLanded
  val someStackLanded = W::someStackLanded
  val someStackHeld = W::someStackHeld
  val someOrderHeld = W::someOrderHeld
  val someOrderReleased = W::someOrderReleased
  val someGaveWay = W::someGaveWay
}

/// TLC's fixtures. Each behavior starts in one of eighteen fixed states, chosen at init, and has one environment action
/// (that fixture's), with the system's actions, the queue and the one lost event. They do not hold every action of
/// R5: TLC finishes no slice of the full environment at the ci setting (README, "TLC, the full environment"), so
/// those actions are checked by the simulator only. Each fixture exists for a property or a planted fault that the
/// others cannot reach. Their results do not establish the properties of the unrestricted model. `stackInit`
/// starts from the four stack fixtures alone, the smallest TLC check of the stack rule and its controls, `orderInit`
/// from the three explicit-order fixtures alone, and `capGapInit` from the four fixtures of the queue cap, its tail
/// removal and the read gap alone.
module merge_window_checks {
  import merge_window(PRS = Set(1, 2, 3, 4), HEADS = Set(1, 2, 3, 4, 5, 6, 7, 8)) as W from "./merge_window"

  var envSlice: str
  var transitions: int
  pure val SLICES = Set("close-holder", "failed-holder", "shared-head", "unread-issue", "top-ready", "stack-run", "stack-rank",
    "stack-unready", "shared-layer", "order-cycle", "order-chain", "order-queued", "cap-full", "cap-rank", "give-way", "cap-tail",
    "base-conflict", "resolved-merge")
  pure val STACK_SLICES = Set("stack-run", "stack-rank", "stack-unready", "shared-layer")
  pure val ORDER_SLICES = Set("order-cycle", "order-chain", "order-queued")
  pure val CAP_GAP_SLICES = Set("cap-full", "cap-rank", "give-way", "cap-tail")
  // Only 2 can enter, and 2 holds 4: staleBecomesCurrent, holderEventuallyReleased, the race, own-push-only and
  // window-dequeues. The environment closes 2, or (failed-holder) fails 2's required check while its approval
  // stays, which approval-only reads as still ready.
  pure val closeHolderFacts = { ...W::initialFacts, prs: W::PRS.mapBy(n => {
    val p = W::initialPR(n)
    { ...p, failedChecks: if (n == 3 or n == 4) Set("ci-ok") else Set() }
  }) }
  // The shared head of the window's spec, R6: 2 is the top ready request, 3 shares 2's head and ranks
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
  // A two-layer stack: 2 is a layer on 1's branch, both in stack 1. The lower layer 1 is approved
  // only at an older head, so it is a subject and is not ready, and 3, at 1's priority and board place
  // in another project, ranks equal to it (one board order across projects, R1 of the window's spec at
  // version 37) and does not count against it. 3 ranks above 2, the run's only ready layer, and 1's change conflicts
  // with 3, so the run that 2's merge lands is held while 1 itself is free: someStackHeld, and the
  // top-layer-only fault, which reads 2's run as 2 alone and lets it enter on a verdict the
  // definitions refuse. The environment closes 3; both layers then enter and land as one:
  // someStackLanded.
  pure val stackRunFacts = { ...W::initialFacts,
    conflicts: Set((1, 3)),
    prs: W::initialFacts.prs
      .setBy(1, p => { ...p, stack: 1, rank: { ...p.rank, project: "B", priority: 1, boardRank: "B" } })
      .setBy(2, p => { ...p, baseRef: "p1", stack: 1, rank: { ...p.rank, project: "A", priority: 1, boardRank: "U" } })
      .setBy(3, p => { ...p, rank: { ...p.rank, project: "A", priority: 1, boardRank: "B" } })
      .setBy(4, p => { ...p, status: "closed" }) }
  // The case of the run-rank decision: the top layer
  // 2 ranks above 3, which ranks above the lower layer 1 and conflicts with it. 2's run is judged at
  // 2's rank, and 1 alone inherits it (the native-stack inheritance decision),
  // so 3 holds neither request, and 3 waits for 2. 1's change also conflicts with 2's head, which the
  // layers of one stack ignore: the no-stacks fault, which does not. The per-layer-rank fault, the rule
  // before the run-rank decision, and the no-inheritance fault, the rule before the inheritance decision,
  // each hold 1 by 3, and nothing enters: finding 1 of the findings report. The
  // environment dismisses 1's approval, the row with the lower layer unapproved; in `stack-unready`
  // it dismisses 2's, so 1 returns to its own rank and waits for 3.
  pure val stackRankFacts = { ...W::initialFacts,
    conflicts: Set((1, 3), (3, 2), (1, 2)),
    prs: W::initialFacts.prs
      .setBy(1, p => { ...p, approvals: Set(1), stack: 1, rank: { ...p.rank, project: "A", priority: 1, boardRank: "U" } })
      .setBy(2, p => { ...p, baseRef: "p1", stack: 1, rank: { ...p.rank, project: "A", priority: 0, boardRank: "U" } })
      .setBy(3, p => { ...p, rank: { ...p.rank, project: "A", priority: 1, boardRank: "B" } })
      .setBy(4, p => { ...p, status: "closed" }) }
  // Finding 2 of the findings report, with request 1 closed:
  // 3 and 4 share head 4, 3 is the layer under 2, and 4 is ready and conflicts with 2, which ranks above it.
  // 2 is in 3's stack, so it holds nothing at head 4, and 2's run and 4 can each enter. The same-stack-alias
  // fault, the rule before R7 (version 19), names 2 at head 4, and nothing enters. The environment moves 2
  // to the trunk, so 2 no longer needs 3 and then holds head 4 for its own conflict.
  pure val sharedLayerFacts = { ...W::initialFacts,
    conflicts: Set((4, 2)),
    prs: W::initialFacts.prs
      .setBy(1, p => { ...p, status: "closed" })
      .setBy(2, p => { ...p, baseRef: "p3", stack: 1, rank: W::rank(1, "A", "U") })
      .setBy(3, p => { ...p, head: 4, factsHead: 4, checksHead: 4, approvals: Set(3), rank: W::rank(1, "B", "U") })
      .setBy(4, p => { ...p, approvals: Set(4, 5), rank: { ...W::noPriority, issueKey: "ACME-3", boardRank: "V" } }) }
  // The three requests of the window's verification plan, c-explicit-order: 2 (B, P1 board B) must
  // merge after 1's issue (A, P1 board V), 1's change conflicts with 3 (C, P1 board U), and 3's with 2. All three
  // are ready and in project A; 4 is closed. B lends its rank to A, so 3 holds neither A nor, through it, a cycle:
  // A enters, 3 waits for B, and B waits for A. The no-order-inheritance fault holds A by 3, so the waits close the
  // cycle; the no-order-hold fault lets B enter first. The environment completes A's issue, which releases B; the
  // no-order-release fault keeps B held.
  pure val orderCycleFacts = { ...W::initialFacts,
    conflicts: Set((1, 3), (3, 2)), mergeAfter: Set(("ACME-2", "ACME-1")),
    prs: W::initialFacts.prs
      .setBy(1, p => { ...p, approvals: Set(1), rank: { ...p.rank, project: "A", priority: 1, boardRank: "V" } })
      .setBy(2, p => { ...p, rank: { ...p.rank, project: "A", priority: 1, boardRank: "B" } })
      .setBy(3, p => { ...p, rank: { ...p.rank, project: "A", priority: 1, boardRank: "U" } })
      .setBy(4, p => { ...p, status: "closed" }) }
  // A chain: 3 (C, P1 board B) must merge after 2's issue (B, approved only at an older head, so not ready), which
  // must merge after 1's issue (A, P1 board V). 1's change conflicts with 4 (D, P1 board U), and 4's with 3; 1, 3
  // and 4 are ready. C's rank passes through B, which is not ready, to A, so 4 holds A neither; the
  // no-order-inheritance fault holds A by 4 and closes the cycle through B. The environment completes A's issue.
  pure val orderChainFacts = { ...W::initialFacts,
    conflicts: Set((1, 4), (4, 3)), mergeAfter: Set(("EXAMPLE-1", "ACME-2"), ("ACME-2", "ACME-1")),
    prs: W::initialFacts.prs
      .setBy(1, p => { ...p, approvals: Set(1), rank: { ...p.rank, project: "A", priority: 1, boardRank: "V" } })
      .setBy(2, p => { ...p, approvals: Set(5), rank: { ...p.rank, project: "A", priority: 1, boardRank: "a" } })
      .setBy(3, p => { ...p, rank: { ...p.rank, project: "A", priority: 1, boardRank: "B" } })
      .setBy(4, p => { ...p, approvals: Set(4), rank: { ...p.rank, project: "A", priority: 1, boardRank: "U" } }) }
  // Work already queued: 2 is queued at head 2, and 4, ready, shares head 2; 1 is open and not ready, and 3 is
  // closed. The environment adds an explicit order after 2 entered, on 2's own issue or on 4's, with 1's issue as
  // the predecessor: 2 stays queued, and 4's check reports the order it cannot enforce while 2 stays (R18). The
  // order-after-entry fault holds the queued request or its alias for that order.
  pure val orderQueuedFacts = { ...W::initialFacts,
    conflicts: Set(),
    prs: W::initialFacts.prs
      .setBy(2, p => { ...p, queued: true })
      .setBy(3, p => { ...p, status: "closed" })
      .setBy(4, p => { ...p, head: 2, factsHead: 2, checksHead: 2, approvals: Set(2) }) }
  // R26 at its cap: 1 is queued, the cap is 1, 2 is closed, nothing conflicts, and 3 (P1 B U) and 4 (P0 A a) are ready,
  // so every other rule frees both and both wait for the cap: no-cap frees them (capRespected). The environment
  // removes 1 from the queue, which frees a place for 4.
  pure val capFullFacts = { ...W::initialFacts,
    conflicts: Set(), queueCap: 1,
    prs: W::initialFacts.prs
      .setBy(1, p => { ...p, queued: true })
      .setBy(2, p => { ...p, status: "closed" })
      .setBy(4, p => { ...p, approvals: Set(4), rank: { ...p.rank, priority: 0 } }) }
  // R26 with one free place: the same, at a cap of 2. 4 (P0) takes the place and 3 (P1) waits; cap-lowest-first gives
  // the place to 3 (capByRank). The environment removes 1, which frees a place for each.
  pure val capRankFacts = { ...capFullFacts, queueCap: 2 }
  // R8: the initial state, where 2 holds 4. The environment passes read gaps: past the second the window gives way,
  // and 4's head, which it would otherwise hold, passes (someGaveWay); early-give-way gives way at the first
  // (giveWayOnlyPastReadGap). The reconcile's complete read holds 4 again.
  pure val giveWayFacts = W::initialFacts
  // R4 and R26: 1, 2 and 3 are queued, GitHub builds a group of 1 (queueOf, groupsOf), 4 is ready outside and nothing
  // conflicts. The environment sets a cap of 1; the window then removes 2 and 3, the entries behind every group GitHub
  // builds, once, and they wait outside by rank.
  pure val capTailFacts = { ...W::initialFacts,
    conflicts: Set(),
    prs: W::initialFacts.prs
      .setBy(1, p => { ...p, queued: true }).setBy(2, p => { ...p, queued: true }).setBy(3, p => { ...p, queued: true })
      .setBy(4, p => { ...p, approvals: Set(4) }) }
  // Root R2 readiness controls. The first starts with 2 conflicting with the base and clears it.
  // The second is the result of a resolving forward merge from head 2 to head 6, with the worker's
  // all-distinct-pairs answer at that head; the environment approves the new head.
  pure val baseConflictFacts = W::withBaseConflict(closeHolderFacts, 2, true)
  pure val resolvedMergeFacts = { ...closeHolderFacts, conflicts: Set((4, 6)),
    prs: closeHolderFacts.prs.setBy(2, p => {
      ...p, head: 6, factsHead: 6, checksHead: 6, carriedFrom: Set(2), resolvedFrom: Set(2),
    }) }
  pure def factsOf(s: str): W::Facts =
    if (s == "shared-head") sharedFacts else if (s == "unread-issue") unreadIssueFacts
    else if (s == "top-ready") topReadyFacts else if (s == "stack-run") stackRunFacts
    else if (s == "stack-rank" or s == "stack-unready") stackRankFacts else if (s == "shared-layer") sharedLayerFacts
    else if (s == "order-cycle") orderCycleFacts else if (s == "order-chain") orderChainFacts
    else if (s == "order-queued") orderQueuedFacts
    else if (s == "cap-full") capFullFacts else if (s == "cap-rank") capRankFacts
    else if (s == "give-way") giveWayFacts else if (s == "cap-tail") capTailFacts
    else if (s == "base-conflict") baseConflictFacts else if (s == "resolved-merge") resolvedMergeFacts
    else closeHolderFacts
  pure def queueOf(s: str): List[int] =
    if (s == "order-queued") List(2) else if (s == "cap-full" or s == "cap-rank") List(1)
    else if (s == "cap-tail") List(1, 2, 3) else List()
  pure def groupsOf(s: str): List[W::Group] = if (s == "cap-tail") List({ members: List(1), result: "building" }) else List()
  pure def startOf(s: str): W::State = { ...W::startState(factsOf(s), queueOf(s)), groups: groupsOf(s) }
  action init = {
    nondet s = SLICES.oneOf()
    all { W::state' = startOf(s), envSlice' = s, transitions' = 0 }
  }

  // Quint's TLA+ translator requires each init to own its state assignments.
  action stackInit = {
    nondet s = STACK_SLICES.oneOf()
    all { W::state' = W::startState(factsOf(s), List()), envSlice' = s, transitions' = 0 }
  }
  action orderInit = {
    nondet s = ORDER_SLICES.oneOf()
    all { W::state' = W::startState(factsOf(s), queueOf(s)), envSlice' = s, transitions' = 0 }
  }
  action capGapInit = {
    nondet s = CAP_GAP_SLICES.oneOf()
    all { W::state' = startOf(s), envSlice' = s, transitions' = 0 }
  }

  action env = {
    nondet d = Set(true, false).oneOf()
    any {
      all { envSlice == "close-holder", W::closePR(2, d) },
      all { envSlice == "failed-holder", W::checks(2, true, d) },
      all { envSlice == "shared-head" or envSlice == "unread-issue" or envSlice == "top-ready", W::closePR(1, d) },
      all { envSlice == "stack-run", W::closePR(3, d) },
      all { envSlice == "stack-rank", W::dismiss(1, d) },
      all { envSlice == "stack-unready", W::dismiss(2, d) },
      all { envSlice == "shared-layer", W::restack(2, "main", 0, d) },
      all { envSlice == "order-cycle" or envSlice == "order-chain", W::completeIssue("ACME-1") },
      all { envSlice == "order-queued", W::addOrder("ACME-2", "ACME-1") },
      all { envSlice == "order-queued", W::addOrder("ACME-3", "ACME-1") },
      all { envSlice == "cap-full" or envSlice == "cap-rank", W::removeByPerson(1, d) },
      all { envSlice == "give-way", W::readGap },
      all { envSlice == "cap-tail", W::configureCap(1) },
      all { envSlice == "base-conflict", W::changeBaseConflict(2, false, d) },
      all { envSlice == "resolved-merge", W::approve(2, d) },
    }
  }
  action step = all {
    any {
      env, W::evaluate, W::reconcile, W::enterAny,
      W::build, W::resolveGroup, W::mergeGroup, W::ejectGroup, W::removeTail, W::stutter,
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
  val stackNeverHoldsItself = W::stackNeverHoldsItself
  val queuedConflictNeverFree = W::queuedConflictNeverFree
  val orderEntrySafe = W::orderEntrySafe
  val orderConflictAcyclic = W::orderConflictAcyclic
  val queuedWorkPreserved = W::queuedWorkPreserved
  val capRespected = W::capRespected
  val capByRank = W::capByRank
  val giveWayOnlyPastReadGap = W::giveWayOnlyPastReadGap
  val noRace = W::noRace
  val noRaceInOneTransition = transitions >= 2 or W::noRace
  val noRaceInTwoTransitions = transitions >= 3 or W::noRace
  val someEntered = W::someEntered
  val someHeld = W::someHeld
  val someFreed = W::someFreed
  val someLanded = W::someLanded
  val someStackLanded = W::someStackLanded
  val someStackHeld = W::someStackHeld
  val someOrderHeld = W::someOrderHeld
  val someOrderReleased = W::someOrderReleased
  val someGaveWay = W::someGaveWay
  temporal staleBecomesCurrent = W::staleBecomesCurrent
  temporal holderEventuallyReleased = W::holderEventuallyReleased
  temporal readyReachesQueue = W::readyReachesQueue
  temporal topReachesQueue = W::topReachesQueue
  temporal staleWithoutEvaluator = W::staleWithoutEvaluator
  temporal staleWithoutReconcile = W::staleWithoutReconcile
  temporal holderWithoutEvaluator = W::holderWithoutEvaluator
  temporal readyWithoutMerger = W::readyWithoutMerger
  temporal topWithoutMerger = W::topWithoutMerger
  temporal orderHolderEventuallyReleased = W::orderHolderEventuallyReleased
  temporal orderHolderWithoutEvaluator = W::orderHolderWithoutEvaluator

  // The `ci`-only names of the fast check's simulator run on these fixtures (README, "The fast check at `ci`"). Each
  // equals the definition it names, so the `ci` depth samples it here, with its planted faults (`<fault>-at-ci`, and
  // `approval-only` and `window-dequeues`), while the `deep` depth checks the definition itself on the full
  // environment, by the simulator and by TLC. None changes a property.
  val entryRespectsCurrentAtCi = entryRespectsCurrent
  val holdersReadyAtCi = holdersReady
  val holdersHigherAtCi = holdersHigher
  val holdersConflictAtCi = holdersConflict
  val highestNeverHeldAtCi = highestNeverHeld
  val windowNeverDequeuesAtCi = windowNeverDequeues
  val stackNeverHoldsItselfAtCi = stackNeverHoldsItself
  val queuedConflictNeverFreeAtCi = queuedConflictNeverFree
  val orderEntrySafeAtCi = orderEntrySafe
  val orderConflictAcyclicAtCi = orderConflictAcyclic
  val queuedWorkPreservedAtCi = queuedWorkPreserved
  val noRaceInOneTransitionAtCi = noRaceInOneTransition
  val capRespectedAtCi = capRespected
  val capByRankAtCi = capByRank
  val giveWayOnlyPastReadGapAtCi = giveWayOnlyPastReadGap
  val noRaceAtCi = noRace
  val noRaceInTwoTransitionsAtCi = noRaceInTwoTransitions
  val someEnteredAtCi = someEntered
  val someHeldAtCi = someHeld
  val someFreedAtCi = someFreed
  val someLandedAtCi = someLanded
  val someStackLandedAtCi = someStackLanded
  val someStackHeldAtCi = someStackHeld
  val someOrderHeldAtCi = someOrderHeld
  val someOrderReleasedAtCi = someOrderReleased
  val someGaveWayAtCi = someGaveWay

  // Model-local aliases for the shared runner (README, "Every original check and where it runs"). Each equals the
  // definition it names, so that a manifest property, whose name is unique across the model, can check that
  // definition again from `stackInit` or `orderInit`, the starts of the original stack and order checks. None
  // changes a property.
  val entryRespectsCurrentOnStacks = entryRespectsCurrent
  val holdersReadyOnStacks = holdersReady
  val holdersHigherOnStacks = holdersHigher
  val holdersConflictOnStacks = holdersConflict
  val highestNeverHeldOnStacks = highestNeverHeld
  val windowNeverDequeuesOnStacks = windowNeverDequeues
  val stackNeverHoldsItselfOnStacks = stackNeverHoldsItself
  val noRaceInOneTransitionOnStacks = noRaceInOneTransition
  temporal staleBecomesCurrentOnStacks = staleBecomesCurrent
  temporal holderEventuallyReleasedOnStacks = holderEventuallyReleased
  temporal readyReachesQueueOnStacks = readyReachesQueue
  temporal topReachesQueueOnStacks = topReachesQueue
  val entryRespectsCurrentOnOrders = entryRespectsCurrent
  val holdersReadyOnOrders = holdersReady
  val holdersHigherOnOrders = holdersHigher
  val holdersConflictOnOrders = holdersConflict
  val highestNeverHeldOnOrders = highestNeverHeld
  val windowNeverDequeuesOnOrders = windowNeverDequeues
  val stackNeverHoldsItselfOnOrders = stackNeverHoldsItself
  val orderEntrySafeOnOrders = orderEntrySafe
  val orderConflictAcyclicOnOrders = orderConflictAcyclic
  val queuedWorkPreservedOnOrders = queuedWorkPreserved
  val noRaceInOneTransitionOnOrders = noRaceInOneTransition
  temporal orderHolderEventuallyReleasedOnOrders = orderHolderEventuallyReleased
  temporal topReachesQueueOnOrders = topReachesQueue
  temporal readyReachesQueueOnOrders = readyReachesQueue
  temporal staleBecomesCurrentOnOrders = staleBecomesCurrent
  temporal orderHolderWithoutEvaluatorOnOrders = orderHolderWithoutEvaluator
  val someOrderHeldOnOrders = someOrderHeld
  val someOrderReleasedOnOrders = someOrderReleased
  // `<p>OnFixtures`: the eighteen fixtures from `init`, the starts of the original `ci-states.txt` rows and of the
  // original faults' observation matrices ("Fault co-violations"), with the four of the queue cap and the read gap
  // and the two readiness fixtures, which the `deep` depth checks here.
  val entryRespectsCurrentOnFixtures = entryRespectsCurrent
  val holdersReadyOnFixtures = holdersReady
  val holdersHigherOnFixtures = holdersHigher
  val holdersConflictOnFixtures = holdersConflict
  val highestNeverHeldOnFixtures = highestNeverHeld
  val windowNeverDequeuesOnFixtures = windowNeverDequeues
  val stackNeverHoldsItselfOnFixtures = stackNeverHoldsItself
  val queuedConflictNeverFreeOnFixtures = queuedConflictNeverFree
  val orderEntrySafeOnFixtures = orderEntrySafe
  val orderConflictAcyclicOnFixtures = orderConflictAcyclic
  val queuedWorkPreservedOnFixtures = queuedWorkPreserved
  val noRaceInOneTransitionOnFixtures = noRaceInOneTransition
  val capRespectedOnFixtures = capRespected
  val capByRankOnFixtures = capByRank
  val giveWayOnlyPastReadGapOnFixtures = giveWayOnlyPastReadGap
  temporal staleBecomesCurrentOnFixtures = staleBecomesCurrent
  temporal holderEventuallyReleasedOnFixtures = holderEventuallyReleased
  temporal readyReachesQueueOnFixtures = readyReachesQueue
  temporal topReachesQueueOnFixtures = topReachesQueue
  temporal orderHolderEventuallyReleasedOnFixtures = orderHolderEventuallyReleased
  // `<p>OnCapGap`: the four fixtures of the queue cap, its tail removal and the read gap, from `capGapInit`, which the
  // `deep` depth checks with the planted faults of those rules.
  val capRespectedOnCapGap = capRespected
  val capByRankOnCapGap = capByRank
  val giveWayOnlyPastReadGapOnCapGap = giveWayOnlyPastReadGap
  val windowNeverDequeuesOnCapGap = windowNeverDequeues
  val someGaveWayOnCapGap = someGaveWay
}
