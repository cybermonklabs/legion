/// The fast check's temporal instance (README, "The fast check at `ci`"). TLC checks each original temporal property
/// and its planted faults on this one module, at every depth, so a run transpiles it once and each fault's patched tree
/// once. It instantiates `merge_window` once, on requests 1 to 4 and heads 1 to 4, the requests and heads the five
/// scenarios below use between them, and its `init` chooses one scenario, which `scenario` names and no step changes.
/// Each scenario's facts close every request it does not use (`UNUSED`): a closed request is no subject, holds nothing,
/// cannot enter, and no other request is at its head (`closedTakeNoPart`, checked by the `<scenario>ClosedTest` runs).
/// The module steps through the model's own evaluator, reconcile and entry with a deterministic environment: at most
/// one environment event, enabled in its own scenario only, every merger's entry delivered, and a queue that lands its
/// first entry with no conflict answer at the new base, one of the worker's answers (`CATALOG`). Each property reads the
/// body that `merge_window` states (`staleSettles`, `holderReleased`, `readyEnters`, `topEnters`, `orderHolderReleased`)
/// under weak fairness of the evaluator, the reconcile, each request's entry and the queue, as the full model's do;
/// each fairness control removes the one fair action its property depends on. Every hold holds from each scenario, and
/// each control and planted fault is violated in the scenario the README's instance table names. This module is no
/// proof of the unrestricted model: the `deep` depth checks every property on the full environment and on the fixtures.
module merge_window_fast {
  import merge_window(PRS = Set(1, 2, 3, 4), HEADS = Set(1, 2, 3, 4)) as W from "./merge_window"

  // The scenario the start chose. Every step keeps it.
  var scenario: str

  pure val FAILED_HOLDER = "failed-holder"
  pure val SHARED_HEAD = "shared-head"
  pure val STACK_RANK = "stack-rank"
  pure val SHARED_LAYER = "shared-layer"
  pure val ORDER_RELEASE = "order-release"
  // The requests each scenario does not use. Its facts close each of them, as the tests' facts of these scenarios do.
  pure val UNUSED: str -> Set[int] = Map(
    FAILED_HOLDER -> Set(1, 3), SHARED_HEAD -> Set(1), STACK_RANK -> Set(1), SHARED_LAYER -> Set(1), ORDER_RELEASE -> Set(3, 4))
  pure def closedIn(s: str, f: W::Facts): W::Facts =
    { ...f, prs: f.prs.keys().mapBy(n => if (UNUSED.get(s).contains(n)) { ...f.prs.get(n), status: "closed" } else f.prs.get(n)) }

  /// failed-holder, the start of `temporal_scenarios` on requests 2 and 4: 2 is ready and holds 4, whose change
  /// conflicts with 2's head and whose required check failed, so only 2 can enter. The environment fails 2's required
  /// check while its approval stays, delivered or lost.
  pure val failedHolderFacts = closedIn(FAILED_HOLDER, { ...W::initialFacts,
    conflicts: Set((4, 2)),
    prs: W::initialFacts.prs.setBy(4, p => { ...p, failedChecks: Set("ci-ok") }) })
  /// The three deadlocks the window's decisions removed, on requests 2 to 4; there is no environment event. Under the
  /// decided rule the top ready request reaches the queue in each; each planted fault restores the rule before one
  /// decision and deadlocks its scenario.
  /// - shared-head (`sharedHeadTopEntersTest`): every pair of distinct heads conflicts, 4 shares 2's head, and 3 ranks
  ///   between 2 and 4. The head is judged at 2's rank, so 2 enters; shared-head-per-member fails 2's head.
  /// - stack-rank (`stackRunRankTest`, with the lower layer numbered 4): 2 is a P0 layer on the P1 layer 4, 3 ranks
  ///   between them, 4's change conflicts with 3, and 3's with 2. 2's run is judged at 2's rank and enters; no-inheritance
  ///   holds 4 by 3, and nothing enters (finding 1).
  /// - shared-layer (`sharedHeadLayerOldRuleDeadlocksTest`): 3 and 4 share head 4, 3 is the layer under 2, and 4 is ready
  ///   and conflicts with 2, which ranks above it. same-stack-alias-deadlock names 2 at head 4, and nothing enters
  ///   (finding 2).
  pure val sharedHeadFacts = closedIn(SHARED_HEAD, { ...W::initialFacts,
    conflicts: tuples(W::HEADS, W::HEADS).filter(e => e._1 != e._2),
    prs: W::initialFacts.prs
      .setBy(3, p => { ...p, rank: { ...p.rank, project: "A", boardRank: "V" } })
      .setBy(4, p => { ...p, head: 2, factsHead: 2, checksHead: 2 }) })
  pure val stackRankFacts = closedIn(STACK_RANK, { ...W::initialFacts,
    conflicts: Set((4, 3), (3, 2)),
    prs: W::initialFacts.prs
      .setBy(4, p => { ...p, rank: W::rank(1, "A", "U"), approvals: Set(4), stack: 1 })
      .setBy(2, p => { ...p, rank: W::rank(0, "A", "U"), approvals: Set(2), baseRef: "p4", stack: 1 })
      .setBy(3, p => { ...p, rank: W::rank(1, "A", "B"), approvals: Set(3) }) })
  pure val sharedLayerFacts = closedIn(SHARED_LAYER, { ...W::initialFacts,
    conflicts: Set((4, 2)),
    prs: W::initialFacts.prs
      .setBy(2, p => { ...p, baseRef: "p3", stack: 1, rank: W::rank(1, "A", "U") })
      .setBy(3, p => { ...p, head: 4, factsHead: 4, checksHead: 4, approvals: Set(3), rank: W::rank(1, "B", "U") })
      .setBy(4, p => { ...p, approvals: Set(4, 5), rank: { ...W::noPriority, issueKey: "ACME-3", boardRank: "V" } }) })
  /// order-release, on requests 1 and 2: 1 (ACME-1) and 2 (ACME-2) are ready, ACME-2 must merge after ACME-1, and
  /// nothing conflicts, so ACME-1 holds 2. The environment completes ACME-1's merge, which releases 2.
  pure val orderReleaseFacts = closedIn(ORDER_RELEASE, { ...W::initialFacts,
    conflicts: Set(), mergeAfter: Set(("ACME-2", "ACME-1")),
    prs: W::initialFacts.prs.setBy(1, p => { ...p, approvals: Set(1) }) })

  // The start of one scenario. `init` chooses among them; each is also an initializer of its own for the simulator.
  action startIn(s: str, f: W::Facts): bool = all { scenario' = s, W::state' = W::startState(f, List()) }
  action failedHolderInit = startIn(FAILED_HOLDER, failedHolderFacts)
  action sharedHeadInit = startIn(SHARED_HEAD, sharedHeadFacts)
  action stackRankInit = startIn(STACK_RANK, stackRankFacts)
  action sharedLayerInit = startIn(SHARED_LAYER, sharedLayerFacts)
  action orderReleaseInit = startIn(ORDER_RELEASE, orderReleaseFacts)
  action init = any { failedHolderInit, sharedHeadInit, stackRankInit, sharedLayerInit, orderReleaseInit }

  // The environment's two events, each in its own scenario: failed-holder fails 2's required check, delivered or
  // lost; order-release completes ACME-1's merge, Dispatch's own record. The deadlock scenarios have none.
  action failHolderCheck = all { scenario == FAILED_HOLDER, { nondet delivered = Set(true, false).oneOf() W::checks(2, true, delivered) } }
  action completePredecessor = all { scenario == ORDER_RELEASE, W::completeIssue("ACME-1") }
  action enterDelivered(n: int): bool = W::enter(n, true)
  action land: bool = all { W::state.queue.length() > 0, W::state' = W::landing(W::state, W::front(W::state.queue, 1), Set(), true) }
  action step = all {
    scenario' = scenario,
    any {
      failHolderCheck, completePredecessor, W::evaluate, W::reconcile, { nondet n = W::PRS.oneOf() enterDelivered(n) }, land,
      W::stutter,
    },
  }

  temporal fairMerger = W::PRS.forall(n => weakFair(enterDelivered(n), W::state))
  temporal fairQueue = weakFair(land, W::state)
  temporal fair = and { W::fairEvaluate, W::fairReconcile, fairMerger, fairQueue }
  temporal staleBecomesCurrent = fair implies W::staleSettles
  temporal holderEventuallyReleased = fair implies W::holderReleased
  temporal readyReachesQueue = fair implies W::readyEnters
  temporal topReachesQueue = fair implies W::topEnters
  temporal orderHolderEventuallyReleased = fair implies W::orderHolderReleased
  temporal staleWithoutEvaluator = and { W::fairReconcile, fairMerger, fairQueue } implies W::staleSettles
  temporal staleWithoutReconcile = and { W::fairEvaluate, fairMerger, fairQueue } implies W::staleSettles
  temporal holderWithoutEvaluator = and { W::fairReconcile, fairMerger, fairQueue } implies W::holderReleased
  temporal readyWithoutMerger = and { W::fairEvaluate, W::fairReconcile, fairQueue } implies W::readyEnters
  temporal topWithoutMerger = and { W::fairEvaluate, W::fairReconcile, fairQueue } implies W::topEnters
  temporal orderHolderWithoutEvaluator = and { W::fairReconcile, fairMerger, fairQueue } implies W::orderHolderReleased

  // Each request the scenario does not use takes no part: it stays closed in the inputs and in Dispatch's records, so
  // the rule never takes it for a subject or a holder and no post judges it or names it; it is never admissible, never
  // queued and never lands; and no other request is at its head.
  val closedTakeNoPart = UNUSED.get(scenario).forall(n => {
    val p = W::state.facts.prs.get(n)
    and {
      p.status == "closed", W::state.recorded.prs.get(n).status == "closed",
      not(W::subject(p)), not(W::holds(p)), not(W::unreadHolder(p)),
      W::HEADS.forall(h => {
        val v = W::state.posted.get(h).verdict
        and { not(v.members.keys().contains(n)), v.members.keys().forall(m => not(v.members.get(m).holders.contains(n))) }
      }),
      not(W::admissible(n)), not(p.queued), not(W::state.queue.indices().exists(i => W::state.queue.nth(i) == n)),
      not(W::state.landed.contains(n)),
      W::PRS.forall(m => m != n implies W::state.facts.prs.get(m).head != p.head),
    }
  })
  // The closed requests of each scenario take no part from its start through every step. `quint test` samples each
  // run's steps; the TLA+ that TLC checks leaves runs out.
  run failedHolderClosedTest = failedHolderInit.expect(closedTakeNoPart).then(12.reps(_ => step.expect(closedTakeNoPart)))
  run sharedHeadClosedTest = sharedHeadInit.expect(closedTakeNoPart).then(12.reps(_ => step.expect(closedTakeNoPart)))
  run stackRankClosedTest = stackRankInit.expect(closedTakeNoPart).then(12.reps(_ => step.expect(closedTakeNoPart)))
  run sharedLayerClosedTest = sharedLayerInit.expect(closedTakeNoPart).then(12.reps(_ => step.expect(closedTakeNoPart)))
  run orderReleaseClosedTest = orderReleaseInit.expect(closedTakeNoPart).then(12.reps(_ => step.expect(closedTakeNoPart)))
}
