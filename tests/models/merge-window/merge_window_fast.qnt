/// The fast check's temporal instances (README, "The fast check at `ci`"). TLC checks each original temporal property
/// and its planted faults on one of these, at every depth. Each module instantiates `merge_window` on the requests and
/// heads its scenarios need, starts from those scenarios, and steps through the model's own evaluator, reconcile and
/// entry with a deterministic environment: at most one environment event of the scenario's own, every merger's entry
/// delivered, and a queue that lands its first entry with no conflict answer at the new base, one of the worker's
/// answers (`CATALOG`). Each property reads the body that `merge_window` states (`staleSettles`, `holderReleased`,
/// `readyEnters`, `topEnters`, `orderHolderReleased`) under weak fairness of the evaluator, the reconcile, each
/// request's entry and the queue, as the full model's do; each fairness control removes the one fair action its
/// property depends on. These instances are no proof of the unrestricted model: the `deep` depth checks every
/// property on the full environment and on the fixtures.
///
/// Each `init` assigns its start as a literal of merge_window_fast_starts.qnt, the value of
/// `W::startState(<facts>, List())` for the facts below, which generate_fast_starts.py writes and
/// merge_window_fast_test.qnt checks: an `init` that computes the start makes Quint's TLA+ transpile walk the whole
/// evaluator (README, "Literal starts").

/// failed-holder, the start of `temporal_scenarios` on the two requests it reaches: 2 is ready and holds 4, whose
/// change conflicts with 2's head and whose required check failed, so only 2 can enter. The environment fails 2's
/// required check while its approval stays, delivered or lost: staleBecomesCurrent, holderEventuallyReleased,
/// readyReachesQueue, their five fairness controls that read no explicit order, and own-push-only.
module merge_window_fast_holder {
  import merge_window(PRS = Set(2, 4), HEADS = Set(2, 4)) as W from "./merge_window"
  import merge_window_fast_starts.failedHolderStart from "./merge_window_fast_starts"

  pure val failedHolderFacts = { ...W::initialFacts,
    conflicts: Set((4, 2)),
    prs: W::initialFacts.prs.setBy(4, p => { ...p, failedChecks: Set("ci-ok") }) }
  action init = all { W::state' = failedHolderStart }
  action failHolderCheck = { nondet delivered = Set(true, false).oneOf() W::checks(2, true, delivered) }
  action enterDelivered(n: int): bool = W::enter(n, true)
  action land: bool = all { W::state.queue.length() > 0, W::state' = W::landing(W::state, W::front(W::state.queue, 1), Set(), true) }
  action step = any {
    failHolderCheck, W::evaluate, W::reconcile, { nondet n = W::PRS.oneOf() enterDelivered(n) }, land, W::stutter,
  }

  temporal fairMerger = W::PRS.forall(n => weakFair(enterDelivered(n), W::state))
  temporal fairQueue = weakFair(land, W::state)
  temporal fair = and { W::fairEvaluate, W::fairReconcile, fairMerger, fairQueue }
  temporal staleBecomesCurrent = fair implies W::staleSettles
  temporal holderEventuallyReleased = fair implies W::holderReleased
  temporal readyReachesQueue = fair implies W::readyEnters
  temporal staleWithoutEvaluator = and { W::fairReconcile, fairMerger, fairQueue } implies W::staleSettles
  temporal staleWithoutReconcile = and { W::fairEvaluate, fairMerger, fairQueue } implies W::staleSettles
  temporal holderWithoutEvaluator = and { W::fairReconcile, fairMerger, fairQueue } implies W::holderReleased
  temporal readyWithoutMerger = and { W::fairEvaluate, W::fairReconcile, fairQueue } implies W::readyEnters
  temporal topWithoutMerger = and { W::fairEvaluate, W::fairReconcile, fairQueue } implies W::topEnters
}

/// The three deadlocks the window's decisions removed, on the three requests each reaches, chosen at init; there is no
/// environment event. Under the decided rule the top ready request reaches the queue in each (topReachesQueue); each
/// planted fault restores the rule before one decision and deadlocks its scenario.
/// - shared-head (`sharedHeadTopEntersTest`): every pair of distinct heads conflicts, 4 shares 2's head, and 3 ranks
///   between 2 and 4. The head is judged at 2's rank, so 2 enters; shared-head-per-member fails 2's head.
/// - stack-rank (`stackRunRankTest`, with the lower layer numbered 4): 2 is a P0 layer on the P1 layer 4, 3 ranks
///   between them, 4's change conflicts with 3, and 3's with 2. 2's run is judged at 2's rank and enters; no-inheritance
///   holds 4 by 3, and nothing enters (finding 1).
/// - shared-layer (`sharedHeadLayerOldRuleDeadlocksTest`): 3 and 4 share head 4, 3 is the layer under 2, and 4 is ready
///   and conflicts with 2, which ranks above it. same-stack-alias-deadlock names 2 at head 4, and nothing enters
///   (finding 2).
module merge_window_fast_top {
  import merge_window(PRS = Set(2, 3, 4), HEADS = Set(2, 3, 4)) as W from "./merge_window"
  import merge_window_fast_starts.sharedHeadStart from "./merge_window_fast_starts"
  import merge_window_fast_starts.stackRankStart from "./merge_window_fast_starts"
  import merge_window_fast_starts.sharedLayerStart from "./merge_window_fast_starts"

  pure val sharedHeadFacts = { ...W::initialFacts,
    conflicts: tuples(W::HEADS, W::HEADS).filter(e => e._1 != e._2),
    prs: W::initialFacts.prs
      .setBy(3, p => { ...p, rank: { ...p.rank, project: "A", boardRank: "V" } })
      .setBy(4, p => { ...p, head: 2, factsHead: 2, checksHead: 2 }) }
  pure val stackRankFacts = { ...W::initialFacts,
    conflicts: Set((4, 3), (3, 2)),
    prs: W::initialFacts.prs
      .setBy(4, p => { ...p, rank: W::rank(1, "A", "U"), approvals: Set(4), stack: 1 })
      .setBy(2, p => { ...p, rank: W::rank(0, "A", "U"), approvals: Set(2), baseRef: "p4", stack: 1 })
      .setBy(3, p => { ...p, rank: W::rank(1, "A", "B"), approvals: Set(3) }) }
  pure val sharedLayerFacts = { ...W::initialFacts,
    conflicts: Set((4, 2)),
    prs: W::initialFacts.prs
      .setBy(2, p => { ...p, baseRef: "p3", stack: 1, rank: W::rank(1, "A", "U") })
      .setBy(3, p => { ...p, head: 4, factsHead: 4, checksHead: 4, approvals: Set(3), rank: W::rank(1, "B", "U") })
      .setBy(4, p => { ...p, approvals: Set(4, 5), rank: { ...W::noPriority, issueKey: "ACME-3", boardRank: "V" } }) }
  // One assignment for each start, as the other fast modules assign theirs, and no set of them: Apalache 0.62.4's
  // conversion refused `init` as a choice from a set of these literals (`EXISTS3`, build Job model-mw-fast-w6hgm).
  action init = any { W::state' = sharedHeadStart, W::state' = stackRankStart, W::state' = sharedLayerStart }
  action enterDelivered(n: int): bool = W::enter(n, true)
  action land: bool = all { W::state.queue.length() > 0, W::state' = W::landing(W::state, W::front(W::state.queue, 1), Set(), true) }
  action step = any { W::evaluate, W::reconcile, { nondet n = W::PRS.oneOf() enterDelivered(n) }, land, W::stutter }

  temporal fairMerger = W::PRS.forall(n => weakFair(enterDelivered(n), W::state))
  temporal fairQueue = weakFair(land, W::state)
  temporal fair = and { W::fairEvaluate, W::fairReconcile, fairMerger, fairQueue }
  temporal topReachesQueue = fair implies W::topEnters
}

/// order-release, on the two requests it reaches: 1 (ACME-1) and 2 (ACME-2) are ready, ACME-2 must merge after ACME-1,
/// and nothing conflicts, so ACME-1 holds 2. The environment completes ACME-1's merge, which releases 2:
/// orderHolderEventuallyReleased, its fairness control orderHolderWithoutEvaluator, and no-order-release.
module merge_window_fast_order {
  import merge_window(PRS = Set(1, 2), HEADS = Set(1, 2)) as W from "./merge_window"
  import merge_window_fast_starts.orderReleaseStart from "./merge_window_fast_starts"

  pure val orderReleaseFacts = { ...W::initialFacts,
    conflicts: Set(), mergeAfter: Set(("ACME-2", "ACME-1")),
    prs: W::initialFacts.prs.setBy(1, p => { ...p, approvals: Set(1) }) }
  action init = all { W::state' = orderReleaseStart }
  action enterDelivered(n: int): bool = W::enter(n, true)
  action land: bool = all { W::state.queue.length() > 0, W::state' = W::landing(W::state, W::front(W::state.queue, 1), Set(), true) }
  action step = any {
    W::completeIssue("ACME-1"), W::evaluate, W::reconcile, { nondet n = W::PRS.oneOf() enterDelivered(n) }, land, W::stutter,
  }

  temporal fairMerger = W::PRS.forall(n => weakFair(enterDelivered(n), W::state))
  temporal fairQueue = weakFair(land, W::state)
  temporal fair = and { W::fairEvaluate, W::fairReconcile, fairMerger, fairQueue }
  temporal orderHolderEventuallyReleased = fair implies W::orderHolderReleased
  temporal orderHolderWithoutEvaluator = and { W::fairReconcile, fairMerger, fairQueue } implies W::orderHolderReleased
}
