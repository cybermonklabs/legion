module merge_window_test {
  import merge_window.* from "./merge_window"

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

  run readinessTest = {
    val p = initialPR(2)
    all {
      assert(ready(p)),
      assert(not(ready({ ...p, head: 6, factsHead: 6, checksHead: 6 }))),
      assert(ready({ ...p, head: 6, factsHead: 6, checksHead: 6, carriedFrom: Set(p.head) })),
      assert(not(ready({ ...p, failedChecks: Set("ci-ok") }))),
      assert(ready({ ...p, failedChecks: Set("merge-window", "optional") })),
      assert(ready({ ...p, queued: true, approvals: Set(), failedChecks: Set("ci-ok") })),
      assert(ready({ ...p, approvals: Set(p.head), failedChecks: Set() })),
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

  run unreadTest = {
    val f = { ...initialFacts, prs: initialFacts.prs.setBy(1, p => { ...p, approvals: Set(1) }) }
    all {
      assert(judge({ ...f, prs: f.prs.setBy(2, p => { ...p, rank: { ...p.rank, known: false, unread: "issue" } }) }, 2).kind == "not-judged"),
      assert(judge({ ...f, prs: f.prs.setBy(2, p => { ...p, rank: noIssue }) }, 2).kind == "held"),
      assert(judge({ ...f, prs: f.prs.setBy(1, p => { ...p, rank: { ...p.rank, known: false, unread: "rank" } }) }, 2).kind == "not-judged"),
      assert(judge({ ...f, prs: f.prs.setBy(1, p => { ...p, unread: Set("checks") }) }, 2).kind == "not-judged"),
      assert(judge({ ...f, unreadConflicts: Set((2, 1)) }, 2).kind == "not-judged"),
      assert(judge({ ...f, conflicts: Set(), prs: f.prs.setBy(1, p => { ...p, unread: Set("checks") }) }, 2).kind == "free"),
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
      assert(v.members.get(4).kind == "free"),
      assert(not(v.passes)),
    }
  }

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

  run queueTest = init
    .then(enter2)
    .then(build)
    .then(inspect(and { state.queue == List(2), state.groups == List({ members: List(2), result: "building" }) }))
    .then(groupResult("passed"))
    .then(mergeGroup)
    .then(inspect(and { state.queue == List(), state.lastExit.cause == "landed", state.facts.prs.get(2).status == "landed" }))

  run queuedNotRemovedByEvaluationTest = init
    .then(enter2)
    .then(approve(1))
    .then(evaluate)
    .then(inspect(and { state.queue == List(2), state.posted.get(2).verdict.members.get(2).kind == "queued" }))

  run groupResultsIndependentTest = init.then(enter2).then(enter3).then(build).then(build)
    .then(groupResult("failed"))
    .then(inspect(state.groups.nth(0).result != state.groups.nth(1).result))

  run buildLimitTest = init.then(enter2).then(enter3).then(build).then(build).then(build).fail()

  run staleApprovalMayEnterButDoesNotHoldTest = init
    .then(inspect(and { not(ready(state.facts.prs.get(1))), admissible(1) }))
    .then(enter1)
    .then(inspect(ready(state.facts.prs.get(1))))

  run pushKeepsUnchangedConflictInputsTest = init.then(push(2, false, 6))
    .then(inspect(state.facts.conflicts.contains((4, 1))))

  run closedExitTest = init.then(enter2).then(closePR(2)).then(inspect(state.lastExit.cause == "closed"))
  run pushedExitTest = init.then(enter2).then(push(2, false, 6)).then(inspect(state.lastExit.cause == "head-pushed"))
  run personExitTest = init.then(enter2).then(removeByPerson(2)).then(inspect(state.lastExit.cause == "person"))
  run failedGroupExitTest = init.then(enter2).then(build).then(groupResult("failed")).then(ejectGroup).then(inspect(state.lastExit.cause == "group-failed"))
  run timedOutGroupExitTest = init.then(enter2).then(build).then(groupResult("timed-out")).then(ejectGroup).then(inspect(state.lastExit.cause == "group-timed-out"))
}
