/// The explicit merge order runs of the merge-window model (tests/models/merge-window) that
/// TestExplicitOrderAgreesWithTheModel (model_order_test.go) replays against the window's explicit-order evaluator
/// (dispatch://INFRA-6540/spec, b-r-explicit-order). One module and one instance of the model: each behaviour starts in
/// one of the starts below, chosen at init and kept in `scenario`, and then takes only the model's own steps. Each start
/// is a fixture of the model's own tests and fixtures (merge_window_test.qnt, merge_window_checks.qnt), written out here
/// as data, and the posts of each start already show the composition it exists for, so a behaviour reaches that
/// composition at its first state, whatever steps it takes after. Every state and every posted verdict is the model's
/// own, computed by merge_window.qnt: this module adds no rule. `perProject` records the replay's rank control, as in
/// model_scenarios.qnt (merge_window.qnt, perProjectAt and perProjectOf).
module orderWindow {
  import merge_window(PRS = Set(1, 2, 3, 4), HEADS = Set(1, 2, 3, 4, 5, 6, 7, 8)) as W from "../../../../../../tests/models/merge-window/merge_window"

  var scenario: str
  var perProject: W::PerProject

  // `pair` (merge_window_test.qnt, orderPairFacts): B (#2, ACME-2) must merge after A (#1, ACME-1), both ready, and
  // nothing conflicts; #3 and #4 are closed. B is held for A, which is free with no order of its own. `closed`: A is
  // closed without a merge, which completes nothing, so B is still held. `unread`: A's completion was not read, so B is
  // Not judged on the order and named for no holder. `complete`: A completed its merge, which frees B.
  pure val pairFacts = { ...W::initialFacts,
    conflicts: Set(), mergeAfter: Set(("ACME-2", "ACME-1")),
    prs: W::initialFacts.prs
      .setBy(1, p => { ...p, approvals: Set(1) })
      .setBy(3, p => { ...p, status: "closed" })
      .setBy(4, p => { ...p, status: "closed" }) }
  pure val closedFacts = { ...pairFacts, prs: pairFacts.prs.setBy(1, p => { ...p, status: "closed" }) }
  pure val unreadFacts = { ...pairFacts, completionUnread: Set("ACME-1") }
  pure val completeFacts = { ...pairFacts, complete: Set("ACME-1") }
  // `cycle` (orderCycleFacts, the `order-cycle` fixture): B (#2, P1 board B) must merge after A (#1, P1 board V); A's
  // change conflicts with C (#3, P1 board U) and C's with B, all of project A; #4 is closed. A takes B's rank (direct
  // inheritance), so C holds neither: A is free, C is held by B for their conflict, and B is held for A's order.
  pure val cycleFacts = { ...W::initialFacts,
    conflicts: Set((1, 3), (3, 2)), mergeAfter: Set(("ACME-2", "ACME-1")),
    prs: W::initialFacts.prs
      .setBy(1, p => { ...p, approvals: Set(1), rank: { ...p.rank, project: "A", priority: 1, boardRank: "V" } })
      .setBy(2, p => { ...p, rank: { ...p.rank, project: "A", priority: 1, boardRank: "B" } })
      .setBy(3, p => { ...p, rank: { ...p.rank, project: "A", priority: 1, boardRank: "U" } })
      .setBy(4, p => { ...p, status: "closed" }) }
  // `chain` (orderChainFacts, the `order-chain` fixture): C (#3, P1 board B) must merge after B (#2, approved only at
  // an older head, so not ready), which must merge after A (#1, P1 board V); A's change conflicts with D (#4, P1 board
  // U) and D's with C. C's rank reaches A through B (transitive inheritance), so D holds A neither: A is free.
  pure val chainFacts = { ...W::initialFacts,
    conflicts: Set((1, 4), (4, 3)), mergeAfter: Set(("EXAMPLE-1", "ACME-2"), ("ACME-2", "ACME-1")),
    prs: W::initialFacts.prs
      .setBy(1, p => { ...p, approvals: Set(1), rank: { ...p.rank, project: "A", priority: 1, boardRank: "V" } })
      .setBy(2, p => { ...p, approvals: Set(5), rank: { ...p.rank, project: "A", priority: 1, boardRank: "a" } })
      .setBy(3, p => { ...p, rank: { ...p.rank, project: "A", priority: 1, boardRank: "B" } })
      .setBy(4, p => { ...p, approvals: Set(4), rank: { ...p.rank, project: "A", priority: 1, boardRank: "U" } }) }
  // `projects` and `projects-across` (orderProjectFacts): the dependent B (#2) is of project B at board U, and lends its
  // rank to A (#1, project A, board V), both P1, whose change conflicts with C (#3, project A). C at B's board place
  // ties with B's lent rank and holds nothing (`projects`); C at the earlier board place B ranks above it in one board
  // order across projects and holds A (`projects-across`), a comparison of two projects' issues of one priority.
  pure def projectFacts(holderBoard: str): W::Facts = { ...W::initialFacts,
    conflicts: Set((1, 3)), mergeAfter: Set(("ACME-2", "ACME-1")),
    prs: W::initialFacts.prs
      .setBy(1, p => { ...p, approvals: Set(1), rank: { ...p.rank, project: "A", priority: 1, boardRank: "V" } })
      .setBy(2, p => { ...p, rank: { ...p.rank, project: "B", priority: 1, boardRank: "U" } })
      .setBy(3, p => { ...p, rank: { ...p.rank, project: "A", priority: 1, boardRank: holderBoard } })
      .setBy(4, p => { ...p, status: "closed" }) }
  // `shared` (sharedOrderFacts): #2 and #4 share head 2 with different orders, ACME-2 after ACME-1 and ACME-3 after
  // EXAMPLE-1, whose open requests are #1 and #3; nothing conflicts. The one check applies both orders, so both
  // members are held for both predecessors. `impossible`: ACME-3 must merge after ACME-2, whose request #2 is at the
  // same head, so no entry can satisfy the order, and the head gets no success.
  pure val sharedFacts = { ...W::initialFacts,
    conflicts: Set(), mergeAfter: Set(("ACME-2", "ACME-1"), ("ACME-3", "EXAMPLE-1")),
    prs: W::initialFacts.prs
      .setBy(1, p => { ...p, approvals: Set(1) })
      .setBy(4, p => { ...p, head: 2, factsHead: 2, checksHead: 2, approvals: Set(2) }) }
  pure val impossibleFacts = { ...sharedFacts, mergeAfter: Set(("ACME-3", "ACME-2")) }
  // `queued-alias` (queuedAliasFacts, the `order-queued` fixture once its order is added): #2 is queued at head 2, and
  // #4, ready, shares the head; ACME-3, #4's issue, must merge after ACME-1, whose request #1 is open; #3 is closed.
  // #2 stays queued and the head passes for its stay, and #4 reports the order the check cannot enforce meanwhile.
  pure val queuedAliasFacts = { ...W::initialFacts,
    conflicts: Set(), mergeAfter: Set(("ACME-3", "ACME-1")),
    prs: W::initialFacts.prs
      .setBy(2, p => { ...p, queued: true })
      .setBy(3, p => { ...p, status: "closed" })
      .setBy(4, p => { ...p, head: 2, factsHead: 2, checksHead: 2, approvals: Set(2) }) }
  // `stack` (stackOrderFacts): #1 is the lower layer of #2, both ready in stack 1; ACME-2, the upper layer's issue,
  // must merge after EXAMPLE-1, whose request #3 is open, and after ACME-1, the lower layer's own issue; #4 is closed.
  // The run at head 2 lands both layers: it is held for EXAMPLE-1, and for ACME-1 as a separate entry, which the same
  // entry cannot satisfy. The lower layer's shorter run, requested at its own head, carries no order and is free.
  pure val stackFacts = { ...W::initialFacts,
    conflicts: Set(), mergeAfter: Set(("ACME-2", "EXAMPLE-1"), ("ACME-2", "ACME-1")),
    prs: W::initialFacts.prs
      .setBy(1, p => { ...p, approvals: Set(1), stack: 1 })
      .setBy(2, p => { ...p, baseRef: "p1", stack: 1 })
      .setBy(4, p => { ...p, status: "closed" }) }
  // The order of a lower layer also applies to every longer run that lands it.
  pure val stackLowerFacts = { ...stackFacts, mergeAfter: Set(("ACME-1", "EXAMPLE-1")) }
  // `queue-ahead`: B (#2, ACME-2) must merge after A (#1, ACME-1), and B's change conflicts with #3, an entry already in
  // the merge queue (R25); #4 is closed. B is held by #3 for the conflict and for A's order, each named apart.
  pure val queueAheadFacts = { ...W::initialFacts,
    conflicts: Set((2, 3)), mergeAfter: Set(("ACME-2", "ACME-1")),
    prs: W::initialFacts.prs
      .setBy(1, p => { ...p, approvals: Set(1) })
      .setBy(3, p => { ...p, queued: true })
      .setBy(4, p => { ...p, status: "closed" }) }

  pure val SCENARIOS = Set("pair", "closed", "unread", "complete", "cycle", "chain", "projects", "projects-across",
    "shared", "impossible", "queued-alias", "stack", "stack-lower", "queue-ahead")
  pure def factsOf(s: str): W::Facts =
    if (s == "closed") closedFacts else if (s == "unread") unreadFacts else if (s == "complete") completeFacts
    else if (s == "cycle") cycleFacts else if (s == "chain") chainFacts
    else if (s == "projects") projectFacts("U") else if (s == "projects-across") projectFacts("B")
    else if (s == "shared") sharedFacts else if (s == "impossible") impossibleFacts
    else if (s == "queued-alias") queuedAliasFacts else if (s == "stack") stackFacts
    else if (s == "stack-lower") stackLowerFacts
    else if (s == "queue-ahead") queueAheadFacts
    else pairFacts
  pure def queueOf(s: str): List[int] = if (s == "queued-alias") List(2) else if (s == "queue-ahead") List(3) else List()

  action init = {
    nondet s = SCENARIOS.oneOf()
    all { W::state' = W::startState(factsOf(s), queueOf(s)), scenario' = s, perProject' = W::perProjectAt(factsOf(s)) }
  }

  // The model's own environment steps of an explicit order and of the queue: an issue's merge completes, the read of
  // its completion fails, or an order is added; a request closes, or a person takes one out of the queue, with its
  // event delivered or lost.
  action env = {
    nondet delivered = Set(true, false).oneOf()
    nondet k = W::ORDER_ISSUES.oneOf()
    nondet x = W::ORDER_ISSUES.oneOf()
    nondet n = W::PRS.oneOf()
    any {
      W::completeIssue(k),
      W::failedCompletionRead(k),
      W::addOrder(k, x),
      W::closePR(n, delivered),
      W::removeByPerson(n, delivered),
    }
  }
  action step = all {
    any { env, W::evaluate, W::reconcile, W::enterAny, W::stutter },
    scenario' = scenario,
    perProject' = W::perProjectOf(W::state),
  }
}
