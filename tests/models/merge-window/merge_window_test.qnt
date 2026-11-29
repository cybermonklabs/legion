module merge_window_test {
  import merge_window(PRS = Set(1, 2, 3, 4), HEADS = Set(1, 2, 3, 4, 5, 6, 7, 8)).* from "./merge_window"

  // Each literal expectation catches a wrong decision in the model's pure rule.
  run rankTest = all {
    assert(compareRank(rank(0, "A", "V"), rank(1, "A", "U")) == -1),
    assert(compareRank(rank(1, "A", "U"), rank(1, "A", "V")) == -1),
    assert(compareRank(rank(1, "A", "B"), rank(1, "A", "a")) == -1),
    assert(compareRank(rank(1, "A", "U"), rank(1, "B", "V")) == 0),
    assert(compareRank(rank(1, "A", "U"), noPriority) == -1),
    assert(compareRank(rank(3, "A", "U"), noPriority) == -1),
    assert(compareRank(noPriority, noIssue) == -1),
    assert(compareRank(noIssue, noIssue) == 0),
  }

  // The rows of plan-window's TestReadyPullRequest (plan-window:311-325) that the model's records carry.
  // `ci-ok` stands for the required set; checksHead 0 is ChecksHead "".
  run readinessTest = {
    val p = initialPR(2)
    val moved = { ...p, head: 6, factsHead: 6, checksHead: 6 }
    all {
      assert(readiness(p) == { ready: true, unread: "" }),
      assert(readiness(moved) == { ready: false, unread: "" }),
      assert(readiness({ ...p, failedChecks: Set("ci-ok") }) == { ready: false, unread: "" }),
      assert(readiness({ ...moved, approvals: Set(6), checksHead: 2, failedChecks: Set("ci-ok") }) == { ready: true, unread: "" }),
      assert(ready({ ...p, failedChecks: Set("merge-window", "optional") })),
      assert(ready({ ...p, queued: true, approvals: Set(), failedChecks: Set("ci-ok") })),
      assert(ready({ ...moved, carriedFrom: Set(p.head) })),
      assert(readiness({ ...p, approvals: Set() }) == { ready: false, unread: "" }),
      assert(readiness({ ...p, unread: Set("reviews") }) == { ready: false, unread: "reviews" }),
      assert(readiness({ ...p, queued: true, unread: Set("reviews") }) == { ready: true, unread: "" }),
      assert(readiness({ ...p, checksHead: 0 }) == { ready: false, unread: "checks" }),
      assert(readiness({ ...p, unread: Set("checks") }) == { ready: false, unread: "checks" }),
      assert(readiness({ ...p, unread: Set("checks"), failedChecks: Set("ci-ok") }) == { ready: false, unread: "checks" }),
      assert(readiness({ ...p, factsHead: 6 }) == { ready: false, unread: "state" }),
      // No approval stands at the head, so Ready needs no checks fact.
      assert(readiness({ ...moved, unread: Set("checks") }) == { ready: false, unread: "" }),
      assert(readiness({ ...moved, checksHead: 0 }) == { ready: false, unread: "" }),
    }
  }

  run verdictTest = {
    val f = initialFacts
    val q = { ...f.prs.get(1), approvals: Set(1) }
    val active = { ...f, prs: f.prs.set(1, q) }
    all {
      assert(judge(f, 2).kind == "free"),
      assert(judge(active, 2).holders == Set(1)),
      assert(judge(active, 1).kind == "free"),
      assert(judge({ ...active, conflicts: Set() }, 2).kind == "free"),
      assert(judge({ ...active, prs: active.prs.setBy(1, p => { ...p, rank: rank(1, "B", "U") }) }, 2).kind == "free"),
      assert(judge({ ...active, prs: active.prs.setBy(1, p => { ...p, approvals: Set(5) }) }, 2).kind == "free"),
      assert(judge({ ...active, prs: active.prs.setBy(2, p => { ...p, queued: true }) }, 2).kind == "queued"),
    }
  }

  // Not judged only where a fact the verdict needs is unread (plan-window:399-405).
  run unreadTest = {
    val f = { ...initialFacts, prs: initialFacts.prs.setBy(1, p => { ...p, approvals: Set(1) }) }
    all {
      assert(judge({ ...f, prs: f.prs.setBy(2, p => { ...p, rank: { ...p.rank, known: false, unread: "issue" } }) }, 2).kind == "not-judged"),
      assert(judge({ ...f, prs: f.prs.setBy(2, p => { ...p, rank: noIssue }) }, 2).kind == "held"),
      assert(judge({ ...f, prs: f.prs.setBy(1, p => { ...p, rank: { ...p.rank, known: false, unread: "rank" } }) }, 2).kind == "not-judged"),
      assert(judge({ ...f, prs: f.prs.setBy(1, p => { ...p, unread: Set("checks") }) }, 2) == { number: 2, kind: "not-judged", holders: Set(), unread: Set("state") }),
      assert(judge({ ...f, prs: f.prs.setBy(1, p => { ...p, unread: Set("reviews") }) }, 2).kind == "not-judged"),
      assert(judge({ ...f, unreadConflicts: Set((2, 1)) }, 2) == { number: 2, kind: "not-judged", holders: Set(), unread: Set("conflict") }),
      assert(judge({ ...f, conflicts: Set(), prs: f.prs.setBy(1, p => { ...p, unread: Set("checks") }) }, 2).kind == "free"),
      // A missing answer about an unread Q names Q's state (plan-window:402).
      assert(judge({ ...f, unreadConflicts: Set((2, 1)), prs: f.prs.setBy(1, p => { ...p, unread: Set("checks") }) }, 2).unread == Set("state")),
      // Request 1 is approved only at old head 5: no approval at its head, so its unread checks hold nothing back.
      assert(judge({ ...initialFacts, prs: initialFacts.prs.setBy(1, p => { ...p, unread: Set("checks") }) }, 2).kind == "free"),
      // A queued request is ready whatever is unread, so it holds.
      assert(judge({ ...initialFacts, prs: initialFacts.prs.setBy(1, p => { ...p, queued: true, unread: Set("checks") }) }, 2).holders == Set(1)),
    }
  }

  run sharedHeadTest = {
    val f = { ...initialFacts, prs: initialFacts.prs
      .setBy(1, p => { ...p, approvals: Set(1) })
      .setBy(4, p => { ...p, head: 2, rank: rank(0, "B", "U") }) }
    val v = evaluateHead(f, 2)
    all {
      assert(v.members.keys() == Set(2, 4)),
      assert(v.members.get(2).holders == Set(1)),
      // R6 (spec version 15): 4 is not ready, so the head is judged at 2's rank and 4 shows 2's verdict.
      assert(v.members.get(4) == { number: 4, kind: "held", holders: Set(1), unread: Set() }),
      assert(not(v.passes)),
    }
  }

  // The deadlock the model found under R6 before the decision: 1 closed, every pair of distinct heads conflicts,
  // 4 shares 2's head, and 3 ranks between 2 and 4. Under the decided rule the head is judged at 2's rank, so 2
  // enters; under the old rule (each member keeps its own verdict) 2's head fails and 2 holds 3, so nothing enters.
  pure val deadlockFacts = { ...initialFacts,
    conflicts: tuples(HEADS, HEADS).filter(e => e._1 != e._2),
    prs: initialFacts.prs
      .setBy(1, p => { ...p, status: "closed" })
      .setBy(3, p => { ...p, rank: { ...p.rank, project: "A", boardRank: "V" } })
      .setBy(4, p => { ...p, head: 2, factsHead: 2, checksHead: 2 }) }
  action deadlockInit = all { state' = startState(deadlockFacts, List()) }
  run sharedHeadTopEntersTest = deadlockInit
    .then(evaluate)
    .then(inspect(and {
      top(2), current(state, 2), state.posted.get(2).verdict.passes,
      state.posted.get(2).verdict.members.get(4).kind == "free", admissible(2),
      state.posted.get(3).verdict.members.get(3).holders == Set(2),
    }))
    .then(enter(2, true))
    .then(inspect(state.facts.prs.get(2).queued))
  run sharedHeadOldRuleDeadlocksTest = deadlockInit
    .then(evaluateWith(true, false, false, false, false, true))
    .then(inspect(and {
      top(2), not(state.posted.get(2).verdict.passes),
      state.posted.get(2).verdict.members.get(4).holders == Set(3),
      not(admissible(2)), not(admissible(3)), not(admissible(4)),
      state.pending == Set(), state.recorded == state.facts,
    }))

  // No catalog answer lets a commit conflict with itself.
  run catalogHasNoSelfConflictTest = assert(CATALOG.forall(edges => edges.forall(e => e._1 != e._2)))

  run sharedQueuedHeadTest = {
    val f = { ...initialFacts, prs: initialFacts.prs
      .setBy(1, p => { ...p, approvals: Set(1) })
      .setBy(4, p => { ...p, head: 2, queued: true }) }
    val v = evaluateHead(f, 2)
    all {
      assert(v.members.get(4).kind == "queued"),
      assert(v.members.get(2).kind == "held"),
      assert(not(v.passes)),
    }
  }

  // A lost approval stays out of Dispatch's records: a later event of another kind does not carry it,
  // and only the reconcile's read of GitHub records it (plan-window:32-37).
  run lostEventNeedsReconcileTest = init.then(evaluate)
    .then(approve(1, false))
    .then(inspect(and { state.pending == Set(), state.facts.prs.get(1).approvals.contains(1), not(state.recorded.prs.get(1).approvals.contains(1)) }))
    .then(checks(3, false, true))
    .then(evaluate)
    .then(inspect(and { state.posted.get(2).verdict.members.get(2).kind == "free", not(current(state, 2)) }))
    .then(reconcile)
    .then(evaluate)
    .then(inspect(and { current(state, 2), state.posted.get(2).verdict.members.get(2).holders == Set(1) }))

  // A failed conflict read marks the pair the evaluator asked, and the next pass asks it again.
  run failedConflictReadTest = init.then(evaluate)
    .then(failedRead(4, "conflict", 2))
    .then(inspect(and { state.recorded.unreadConflicts == Set((4, 2)), state.facts.unreadConflicts == Set((4, 2)) }))
    .then(evaluate)
    .then(inspect(and { current(state, 4), state.posted.get(4).verdict.members.get(4).unread == Set("conflict"), state.pending == PRS }))
    .then(evaluate)
    .then(inspect(and { current(state, 4), state.facts.unreadConflicts == Set(), state.posted.get(4).verdict.members.get(4).holders == Set(2) }))

  run queueTest = init
    .then(enter(2, true))
    .then(build)
    .then(inspect(and { state.queue == List(2), state.groups == List({ members: List(2), result: "building" }) }))
    .then(groupResult(0, "passed"))
    .then(mergeGroup)
    .then(inspect(and { state.queue == List(), state.lastExit.cause == "landed", state.facts.prs.get(2).status == "landed" }))

  run queuedNotRemovedByEvaluationTest = init
    .then(enter(2, true))
    .then(approve(1, true))
    .then(evaluate)
    .then(inspect(and { state.queue == List(2), state.posted.get(2).verdict.members.get(2).kind == "queued" }))

  run groupResultsIndependentTest = init.then(enter(2, true)).then(enter(3, true)).then(build).then(build)
    .then(groupResult(0, "failed"))
    .then(inspect(state.groups.nth(0).result != state.groups.nth(1).result))

  // Request 4 rises above 1 and 2, so all four can enter; a fourth group exceeds the build limit.
  run buildLimitTest = init.then(enter(1, true)).then(enter(2, true)).then(enter(3, true))
    .then(changeRank(4, 0, "B")).then(evaluate).then(enter(4, true))
    .then(build).then(build).then(build)
    .then(inspect(and { state.queue.length() == 4, state.groups.length() == BUILD_LIMIT }))
    .then(build).fail()

  // A passed group of three merges only the first MERGE_LIMIT requests; the third stays queued.
  run mergeLimitTest = init.then(enter(1, true)).then(enter(2, true)).then(enter(3, true))
    .then(build).then(build).then(build)
    .then(groupResult(2, "passed"))
    .then(mergeGroup)
    .then(inspect(and {
      state.landed == Set(1, 2), state.queue == List(3),
      state.facts.prs.get(3).queued, state.facts.prs.get(3).status == "open", state.groups == List(),
    }))

  run staleApprovalMayEnterButDoesNotHoldTest = init
    .then(inspect(and { not(ready(state.facts.prs.get(1))), admissible(1) }))
    .then(enter(1, true))
    .then(inspect(ready(state.facts.prs.get(1))))

  run pushKeepsUnchangedConflictInputsTest = init.then(push(2, false, 6, true))
    .then(inspect(state.facts.conflicts.contains((4, 1))))

  run closedExitTest = init.then(enter(2, true)).then(closePR(2, true)).then(inspect(state.lastExit.cause == "closed"))
  run pushedExitTest = init.then(enter(2, true)).then(push(2, false, 6, true)).then(inspect(state.lastExit.cause == "head-pushed"))
  run personExitTest = init.then(enter(2, true)).then(removeByPerson(2, true)).then(inspect(state.lastExit.cause == "person"))
  run failedGroupExitTest = init.then(enter(2, true)).then(build).then(groupResult(0, "failed")).then(ejectGroup).then(inspect(state.lastExit.cause == "group-failed"))
  run timedOutGroupExitTest = init.then(enter(2, true)).then(build).then(groupResult(0, "timed-out")).then(ejectGroup).then(inspect(state.lastExit.cause == "group-timed-out"))
}
