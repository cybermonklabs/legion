module merge_window_test {
  import merge_window(PRS = Set(1, 2, 3, 4), HEADS = Set(1, 2, 3, 4, 5, 6, 7, 8)).* from "./merge_window"

  // Each literal expectation catches a wrong decision in the model's pure rule (R1 at version 41: board rank, then
  // creation time, then key).
  run rankTest = all {
    assert(compareRank(rank(0, "A", "V"), rank(1, "A", "U")) == 1),
    assert(compareRank(rank(1, "A", "U"), rank(1, "A", "V")) == -1),
    assert(compareRank(rank(1, "A", "B"), rank(1, "A", "a")) == -1),
    assert(compareRank(rank(1, "A", "U"), rank(1, "B", "V")) == -1),
    assert(compareRank(rank(1, "A", "U"), rank(1, "B", "U")) == -1),
    assert(compareRank(rank(1, "A", "U"), noPriority) == 0),
    assert(compareRank(rank(3, "A", "U"), noPriority) == 0),
    assert(compareRank(noPriority, noIssue) == -1),
    assert(compareRank(noIssue, noIssue) == 0),
  }

  // R1 orders board ranks across all
  // projects, and a pull request with no issue ranks lowest. Each case below fails on the rule before version 37,
  // which compared board ranks within one project only and ranked two projects' issues of one priority equal.

  // Two projects' issues of one priority are ordered by board rank, either way, and at one board place by creation. A
  // ready request of another project at one priority and an earlier board place holds the request whose change
  // conflicts with its head; one at a later board place holds nothing. A rank not read is still above none and below
  // none, and no known rank prunes it.
  run rankOneBoardOrderAcrossProjectsTest = {
    val f = { ...initialFacts, prs: initialFacts.prs.setBy(1, p => { ...p, approvals: Set(1) }) }
    val unread = { ...rank(1, "B", "B"), known: false, unread: "rank" }
    all {
      assert(compareRank(rank(1, "A", "B"), rank(1, "B", "U")) == -1),
      assert(compareRank(rank(1, "B", "U"), rank(1, "A", "B")) == 1),
      assert(compareRank(rank(1, "B", "B"), rank(1, "A", "U")) == -1),
      assert(compareRank(rank(1, "A", "U"), rank(1, "B", "U")) == -1),
      assert(judge({ ...f, prs: f.prs.setBy(1, p => { ...p, rank: rank(1, "B", "B") }) }, 2).holders == Set(1)),
      assert(judge({ ...f, prs: f.prs.setBy(1, p => { ...p, rank: rank(1, "B", "V") }) }, 2) == verdict(2, "free", Set(), Set())),
      assert(not(ranksAbove(RANK_RULE, Set(unread), Set(rank(1, "A", "U"))))),
      assert(not(ranksAbove(RANK_RULE, Set(rank(0, "A", "B")), Set(unread)))),
      assert(maximalRanks(RANK_RULE, Set(unread, rank(0, "A", "B"))) == Set(unread, rank(0, "A", "B"))),
    }
  }

  // A pull request with no issue ranks below every issue of either project, with a priority or none, and two with no
  // issue rank equal. Of ranks of both projects and no issue, only the earliest board place is strictly below no other.
  run rankNoIssueLowestTest = all {
    assert(Set(rank(0, "A", "a"), rank(1, "B", "a"), rank(5, "A", "a"), rank(5, "B", "a"))
      .forall(r => compareRank(r, noIssue) == -1 and compareRank(noIssue, r) == 1)),
    assert(compareRank(noIssue, noIssue) == 0),
    assert(maximalRanks(RANK_RULE, Set(rank(1, "A", "U"), rank(1, "B", "B"), rank(5, "B", "a"), noIssue)) == Set(rank(1, "B", "B"))),
  }

  // ## Rank and readiness at the window's spec version 41 (R1, R2 and R19; the model's spec at version 34, R2)
  //
  // R1 and R19: a pull request's delivery rank is its issue's own board rank, in one order across all projects, and
  // priority orders nothing. An unfinished start prerequisite (`blocked_by`) ranks at least as high as each issue that
  // it blocks. R2: outside the queue a pull request is ready only once every required check has passed at its head; a
  // required check still running, or not run, leaves it not ready.

  // Board rank decides across priorities and projects: four ranks of two projects at four priorities, one at each
  // board place, are one strict order by board place alone. A ready request at an earlier board place holds the request
  // whose change conflicts with its head, whatever the two priorities.
  run rankBoardAloneAcrossPrioritiesTest = {
    val order = List(rank(3, "B", "B"), rank(5, "A", "U"), rank(0, "B", "V"), rank(1, "A", "a"))
    val f = { ...initialFacts, prs: initialFacts.prs.setBy(1, p => { ...p, approvals: Set(1), rank: rank(3, "B", "B") }) }
    all {
      assert(order.indices().forall(i => order.indices().forall(j =>
        compareRank(order.nth(i), order.nth(j)) == (if (i < j) -1 else if (i > j) 1 else 0)))),
      assert(judge(f, 2) == verdict(2, "held", Set(1), Set())),
    }
  }

  // Priority orders nothing: two pull requests of one issue rank equal at any priorities, two issues at one board place
  // rank by creation at any priorities, in one project or two, and an issue with no priority (5) takes its board place
  // like any other. A ready P0 request at a later board place, or at the same one but created later, holds nothing of
  // the P1 request 2, whose change conflicts with its head.
  run rankPriorityIgnoredTest = {
    val f = { ...initialFacts, prs: initialFacts.prs.setBy(1, p => { ...p, approvals: Set(1) }) }
    all {
      assert(compareRank(rank(0, "A", "U"), rank(1, "A", "U")) == 0),
      assert(compareRank(rank(5, "A", "U"), rank(0, "B", "U")) == -1),
      assert(compareRank(rank(5, "A", "B"), rank(0, "B", "U")) == -1),
      assert(compareRank(rank(0, "A", "a"), rank(5, "A", "V")) == 1),
      assert(judge({ ...f, prs: f.prs.setBy(1, p => { ...p, rank: rank(0, "A", "V") }) }, 2) == verdict(2, "free", Set(), Set())),
      assert(judge({ ...f, prs: f.prs.setBy(1, p => { ...p, rank: rank(0, "B", "U") }) }, 2) == verdict(2, "free", Set(), Set())),
    }
  }

  // An issue's own rank is its board rank, then its creation time, then its key (R1).
  // Two issues at one board place rank by creation, the one created first above, whatever their priorities and
  // projects; two pull requests of one issue rank equal. Each issue's creation time follows its key's byte order, so
  // ACME-2 was created before EXAMPLE-1, and A before B. In the model's start, ready 2 (ACME-2, board U) holds 3
  // (EXAMPLE-1, board U), whose change conflicts with 2's head; were 3 a pull request of 2's issue, nothing would hold
  // it. An earlier board place still decides before creation.
  run rankTieByCreationTest = {
    val first = { ...rank(1, "A", "U"), issueKey: "ACME-2" }
    val later = { ...rank(1, "B", "U"), issueKey: "EXAMPLE-1" }
    val oneIssue = { ...initialFacts, prs: initialFacts.prs.setBy(3, p => { ...p, rank: initialFacts.prs.get(2).rank }) }
    all {
      assert(compareRank(first, later) == -1),
      assert(compareRank(later, first) == 1),
      assert(compareRank({ ...first, priority: 5 }, { ...later, priority: 0 }) == -1),
      assert(compareRank(rank(1, "A", "U"), rank(0, "B", "U")) == -1),
      assert(compareRank(first, first) == 0),
      assert(compareRank({ ...later, boardRank: "B" }, first) == -1),
      assert(maximalRanks(RANK_RULE, Set(first, later)) == Set(first)),
      assert(judge(initialFacts, 3) == verdict(3, "held", Set(2), Set())),
      assert(not(evaluateHead(initialFacts, 3).passes)),
      assert(judge(oneIssue, 3) == verdict(3, "free", Set(), Set())),
    }
  }

  // Pull request m of n's issue, in facts f: m takes n's rank, so the two rank equal, as two pull requests of one
  // issue do (R1 at version 41), where two issues at one board place rank by creation.
  pure def ofIssueOf(f: Facts, m: int, n: int): Facts = { ...f, prs: f.prs.setBy(m, p => { ...p, rank: f.prs.get(n).rank }) }
  // The model's start with 3 a pull request of 2's issue (ACME-2, board U): the two rank equal, so 2 holds nothing of 3,
  // whose change conflicts with 2's head, and every head but 4 passes. In the model's start itself 2 holds 3, which
  // ranks below it at board U by creation (rankTieByCreationTest).
  pure val oneIssueFacts: Facts = ofIssueOf(initialFacts, 3, 2)
  action oneIssueInit = all { state' = startState(oneIssueFacts, List()) }

  // The verdict reads the one rule. 1 (P1 board B), approved at its head, and 2 (P0 board U) are issues of one project,
  // and 2's change conflicts with 1's head: 1 ranks above 2 by board rank, holds it, and head 2 fails.
  pure val boardFacts: Facts = { ...initialFacts, prs: initialFacts.prs
    .setBy(1, p => { ...p, approvals: Set(1), rank: { ...p.rank, priority: 1, boardRank: "B" } })
    .setBy(2, p => { ...p, rank: { ...p.rank, priority: 0 } }) }
  run rankBoardVerdictTest = all {
    assert(judge(boardFacts, 2) == verdict(2, "held", Set(1), Set())),
    assert(not(evaluateHead(boardFacts, 2).passes)),
  }

  // Free places go by board rank, not by priority: 3 (P1 board U) ranks above 4 (P0 board a) and takes the one place.
  run capByBoardRankTest = {
    val f = { ...capFacts(2, true), prs: capFacts(2, true).prs.setBy(4, p => { ...p, rank: { ...p.rank, priority: 0, boardRank: "a" } }) }
    all {
      assert(evaluateHead(f, 3).members.get(3) == verdict(3, "free", Set(), Set())),
      assert(evaluateHead(f, 4).members.get(4) == capWaits(4, 1, 2, 0)),
    }
  }

  // R19: 4 (P1 board a), approved at its head, is an unfinished start prerequisite of 1's issue (ACME-1, board B), and
  // 2's change (board U) conflicts with 4's head. 4 ranks at least as high as 1, so its effective rank is 1's and it
  // holds 2. Finished, or with no blocked_by link, 4 keeps its own rank and holds nothing.
  pure def blockingFacts(blocks: Set[str], finished: bool): Facts = { ...initialFacts, conflicts: Set((2, 4)),
    prs: initialFacts.prs.setBy(4, p => { ...p, approvals: Set(4), rank: { ...p.rank, blocks: blocks, finished: finished } }) }
  run blockedByRaisesThePrerequisiteTest = {
    val raised = blockingFacts(Set("ACME-1"), false)
    val finished = blockingFacts(Set("ACME-1"), true)
    val unlinked = blockingFacts(Set(), false)
    all {
      assert(effectiveRanks(raised, chainsOf(raised)).get(4) == Set(raised.prs.get(1).rank)),
      assert(judge(raised, 2) == verdict(2, "held", Set(4), Set())),
      assert(not(evaluateHead(raised, 2).passes)),
      assert(effectiveRanks(finished, chainsOf(finished)).get(4) == Set(finished.prs.get(4).rank)),
      assert(judge(finished, 2) == verdict(2, "free", Set(), Set())),
      assert(judge(unlinked, 2) == verdict(2, "free", Set(), Set())),
    }
  }

  // The rule is transitive: 3 (EXAMPLE-1, board U), ready, is an unfinished start prerequisite of 4's issue (ACME-3),
  // which is one of 1's (ACME-1, board B), so 3 takes 1's rank too and holds 2 (board U), whose change conflicts with
  // 3's head. A finished prerequisite in the middle passes nothing on: with 4 finished, 3 takes 4's own rank, which is
  // below its own, and holds nothing.
  pure def blockingChainFacts(middleFinished: bool): Facts = { ...initialFacts, conflicts: Set((2, 3)), prs: initialFacts.prs
    .setBy(3, p => { ...p, rank: { ...p.rank, blocks: Set("ACME-3") } })
    .setBy(4, p => { ...p, rank: { ...p.rank, blocks: Set("ACME-1"), finished: middleFinished } }) }
  run blockedByTransitiveTest = {
    val chain = blockingChainFacts(false)
    val broken = blockingChainFacts(true)
    all {
      assert(effectiveRanks(chain, chainsOf(chain)).get(3) == Set(chain.prs.get(1).rank)),
      assert(effectiveRanks(chain, chainsOf(chain)).get(4) == Set(chain.prs.get(1).rank)),
      assert(judge(chain, 2) == verdict(2, "held", Set(3), Set())),
      assert(effectiveRanks(broken, chainsOf(broken)).get(3) == Set(broken.prs.get(3).rank)),
      assert(judge(broken, 2) == verdict(2, "free", Set(), Set())),
    }
  }

  // A failed read of a prerequisite's blocked_by facts leaves its effective rank unread, as a failed read of its rank
  // does (R8): 2, whose change conflicts with 4's head, is Not judged on it, and so is 4 itself. A dependant whose rank
  // was not read leaves its prerequisite's effective rank unread too, even with every conflict answer clean.
  // The prerequisite stays Not judged and its head fails, also through an unfinished intermediate prerequisite.
  run blockedByUnreadTest = {
    val raised = blockingFacts(Set("ACME-1"), false)
    val unread = { ...raised, prs: raised.prs.setBy(4, p => { ...p, rank: { ...p.rank, known: false, unread: "blocked-by" } }) }
    val dependantUnread = { ...raised, prs: raised.prs.setBy(1, p => { ...p, rank: { ...p.rank, known: false, unread: "rank" } }) }
    val cleanDependantUnread = { ...dependantUnread, conflicts: Set(), prs: dependantUnread.prs
      .setBy(1, p => { ...p, approvals: Set(1) }) }
    val chain = blockingChainFacts(false)
    val chainUnread = { ...chain, conflicts: Set(), prs: chain.prs
      .setBy(1, p => { ...p, approvals: Set(1), rank: { ...p.rank, known: false, unread: "rank" } }) }
    all {
      assert(judge(unread, 2) == verdict(2, "not-judged", Set(), Set("blocked-by"))),
      assert(judge(unread, 4) == verdict(4, "not-judged", Set(), Set("blocked-by"))),
      assert(unreadRanks(effectiveRanks(dependantUnread, chainsOf(dependantUnread)).get(4)) == Set("rank")),
      assert(judge(dependantUnread, 2) == verdict(2, "not-judged", Set(), Set("rank"))),
      assert(Set(1, 4).forall(n => ready(cleanDependantUnread.prs.get(n))) and cleanDependantUnread.prs.get(4).rank.known),
      assert(judge(cleanDependantUnread, 4) == verdict(4, "not-judged", Set(), Set("rank"))),
      assert(not(evaluateHead(cleanDependantUnread, 4).passes)),
      assert(Set(1, 3).forall(n => ready(chainUnread.prs.get(n))) and Set(3, 4).forall(n => chainUnread.prs.get(n).rank.known)),
      assert(blockedByLendersOf(chainUnread, 3) == Set(4)),
      assert(blockedByLendersOf(chainUnread, 4) == Set(1)),
      assert(unreadRanks(effectiveRanks(chainUnread, chainsOf(chainUnread)).get(3)) == Set("rank")),
      assert(judge(chainUnread, 3) == verdict(3, "not-judged", Set(), Set("rank"))),
      assert(not(evaluateHead(chainUnread, 3).passes)),
    }
  }

  // Dispatch's blocked_by links and an issue's status are its own records: one change of them per behavior, which no
  // transport loses and which wakes the evaluator. A failed read of them leaves the issue's rank unread until the
  // reconcile reads it again.
  run blockingEventTest = init
    .then(changeBlocking(4, 1, false))
    .then(inspect(and {
      state.facts.prs.get(4).rank.blocks == Set("ACME-1"), not(state.facts.prs.get(4).rank.finished),
      state.recorded == state.facts, state.pending == PRS, state.counts.get("blocking") == 1,
    }))
    .then(changeBlocking(4, 1, true)).fail()
  run blockedByFailedReadTest = init
    .then(failedRead(4, "blocked-by", 1))
    .then(inspect(and {
      not(state.facts.prs.get(4).rank.known), state.facts.prs.get(4).rank.unread == "blocked-by", state.recorded == state.facts,
    }))
    .then(reconcile)
    .then(inspect(state.recorded.prs.get(4).rank.known))

  // The inherited-tie fixture already has unfinished 3 (board a) blocking unfinished 4 (board B), so one
  // changeBlocking stays within the blocking budget. Closing 4's pull request leaves its issue unfinished.
  // With 2 reopened at board U, 3 takes the cap's one place through 4's rank. Finishing 4's issue must
  // remove that lending source: 2 takes the place and 3 waits, although its blocked_by link remains.
  run blockedByFinishedDependentStopsLendingTest = capInheritedTieInit
    .then(closePR(4, true))
    .then(reopen(2, true))
    .then(evaluate)
    .then(inspect({
      val f = state.facts
      val cx = ctxOf(f)
      and {
        not(f.prs.get(4).rank.finished), f.prs.get(3).rank.blocks == Set("ACME-3"),
        blockedByLendersOf(f, 3) == Set(4), cx.er.get(3) == Set(f.prs.get(4).rank),
        ranksAbove(RANK_RULE, cx.er.get(3), cx.er.get(2)),
        current(state, 2), current(state, 3),
        state.posted.get(3).verdict.members.get(3) == verdict(3, "free", Set(), Set()),
        state.posted.get(3).verdict.passes,
        state.posted.get(2).verdict.members.get(2) == capWaits(2, 0, 1, 0),
        not(state.posted.get(2).verdict.passes),
      }
    }))
    .then(changeBlocking(4, 4, true))
    .then(evaluate)
    .then(inspect({
      val f = state.facts
      val cx = ctxOf(f)
      and {
        f.prs.get(4).rank.finished, not(f.prs.get(3).rank.finished),
        f.prs.get(3).rank.blocks == Set("ACME-3"), blockedByLendersOf(f, 3) == Set(),
        cx.er.get(3) == Set(f.prs.get(3).rank), capSourceRanks(f, cx, 3) == Set(f.prs.get(3).rank),
        ranksAbove(RANK_RULE, cx.er.get(2), cx.er.get(3)),
        state.recorded == f, state.counts.get("blocking") == 1,
        current(state, 2), current(state, 3),
        state.posted.get(2).verdict.members.get(2) == verdict(2, "free", Set(), Set()),
        state.posted.get(2).verdict.passes,
        state.posted.get(3).verdict.members.get(3) == capWaits(3, 0, 1, 0),
        not(state.posted.get(3).verdict.passes),
      }
    }))

  // Adding the reciprocal link to the same fixture reaches a stored cycle without changing any action bound.
  // The raw issue ranks remain read, but neither closure has a known effective rank. Both subjects are
  // Not judged, not the free verdict that equal normalized ranks would give them. If the base's new
  // answers make 2 conflict with either cyclic request, 2 is Not judged on that comparison too.
  run blockedByCycleIsUnreadTest = capInheritedTieInit
    .then(reopen(2, true))
    .then(changeBlocking(4, 3, false))
    .then(mainMoves(true))
    .then(evaluate)
    .then(inspect({
      val f = state.facts
      val cx = ctxOf(f)
      val compared = f.conflicts.contains((2, 3)) or f.conflicts.contains((2, 4))
      and {
        f.prs.get(3).rank.blocks == Set("ACME-3"), f.prs.get(4).rank.blocks == Set("EXAMPLE-1"),
        f.prs.get(3).rank.known, f.prs.get(4).rank.known,
        not(f.prs.get(3).rank.finished), not(f.prs.get(4).rank.finished),
        state.recorded == f, state.counts.get("blocking") == 1,
        Set(3, 4).forall(n => and {
          current(state, n), judge(f, n).kind == "not-judged",
          judge(f, n).holders == Set(), judge(f, n).unread != Set(),
          state.posted.get(n).verdict.members.get(n) == judge(f, n),
          not(state.posted.get(n).verdict.passes),
          cx.er.get(n).filter(r => r.known) == Set(),
          capSourceRanks(f, cx, n).filter(r => r.known) == Set(),
          not(ranksAbove(RANK_RULE, cx.er.get(n), Set(f.prs.get(2).rank))),
          not(ranksAbove(RANK_RULE, Set(f.prs.get(2).rank), cx.er.get(n))),
          countsAgainst(RANK_RULE, cx.er.get(n), Set(f.prs.get(2).rank)),
          countsAgainst(RANK_RULE, Set(f.prs.get(2).rank), cx.er.get(n)),
        }),
        current(state, 2),
        if (compared) and {
          judge(f, 2).kind == "not-judged", judge(f, 2).holders == Set(), judge(f, 2).unread != Set(),
          state.posted.get(2).verdict.members.get(2).kind == "not-judged",
          not(state.posted.get(2).verdict.passes),
        } else judge(f, 2) == verdict(2, "free", Set(), Set()),
      }
    }))

  // A queue hold needs no rank comparison. Enter 4 before closing the cycle: its own check stays Queued,
  // and when the base's answers say 2 or 3 conflicts with it, the actual post must still name 4 as holder.
  // Without that conflict, cyclic 3 remains Not judged rather than gaining a free verdict.
  run blockedByCycleKeepsQueuedProtectionTest = capInheritedTieInit
    .then(enter(4, true))
    .then(reopen(2, true))
    .then(changeBlocking(4, 3, false))
    .then(mainMoves(true))
    .then(evaluate)
    .then(inspect({
      val f = state.facts
      val cx = ctxOf(f)
      and {
        state.queue == List(4), current(state, 4),
        state.posted.get(4).verdict.members.get(4) == verdict(4, "queued", Set(), Set()),
        state.posted.get(4).verdict.passes,
        Set(3, 4).forall(n => cx.er.get(n).filter(r => r.known) == Set()),
        Set(2, 3).forall(n => {
          val judged = judge(f, n)
          val posted = state.posted.get(n).verdict
          and {
            current(state, n),
            if (f.conflicts.contains((n, 4))) and {
              judged.kind == "held", judged.holders == Set(4),
              posted.members.get(n).kind == "held", posted.members.get(n).holders == Set(4),
              not(posted.passes),
            } else if (n == 3) and {
              judged.kind == "not-judged", posted.members.get(n).kind == "not-judged", not(posted.passes),
            } else judged == verdict(2, "free", Set(), Set()),
          }
        }),
      }
    }))

  // R2 (version 41): outside the queue every required check must have passed at the head. A required check still
  // running, or not run (missing, or not named at all), leaves the pull request not ready, and nothing is unread: the
  // checks fact was read at the head. Checks read only at an older head say nothing of this one, so
  // the checks at the head are unread, as with no checks fact. A queued pull request stays ready.
  run requiredCheckRunningOrMissingTest = {
    val p = initialPR(2)
    all {
      assert(readiness(p) == { ready: true, unread: "" }),
      assert(readiness({ ...p, checkResults: Map("ci-ok" -> "running") }) == { ready: false, unread: "" }),
      assert(readiness({ ...p, checkResults: Map("ci-ok" -> "missing") }) == { ready: false, unread: "" }),
      assert(readiness({ ...p, checkResults: Map() }) == { ready: false, unread: "" }),
      assert(readiness({ ...p, checkResults: Map("ci-ok" -> "running", "optional" -> "passed") }) == { ready: false, unread: "" }),
      assert(readiness({ ...p, head: 6, factsHead: 6, approvals: Set(6) }) == { ready: false, unread: "checks" }),
      assert(ready({ ...p, queued: true, checkResults: Map("ci-ok" -> "running") })),
    }
  }
  // GitHub runs a pushed head's required check. Until it passes there, the pull request is not ready. GitHub's facts
  // hold the check running at the pushed head, with nothing unread. Dispatch's records hold only the older head's
  // checks until a checks event or the reconcile, so the checks at the pushed head are unread there.
  // The reconcile reads the running check at the pushed head, and a passing check makes the pull request ready.
  run pushedHeadWaitsForItsChecksTest = init
    .then(push(2, true, false, 6, true))
    .then(inspect(and {
      state.facts.prs.get(2).carriedFrom == Set(2), readiness(state.facts.prs.get(2)) == { ready: false, unread: "" },
      state.recorded.prs.get(2).checksHead == 2, readiness(state.recorded.prs.get(2)) == { ready: false, unread: "checks" },
    }))
    .then(reconcile)
    .then(inspect(readiness(state.recorded.prs.get(2)) == { ready: false, unread: "" }))
    .then(checks(2, false, true))
    .then(inspect(and { ready(state.facts.prs.get(2)), ready(state.recorded.prs.get(2)) }))
  // R8 (the window's spec, b-r-unknown): a fact the window did not read gives no new success. After 2's forward push to
  // head 6, which carries its approval, and before any checks event or reconcile, 2's checks at head 6 are unread in
  // Dispatch's records (pushedHeadWaitsForItsChecksTest). So 2 is Not judged on its own checks, and 4, which 2 ranks
  // above and whose change conflicts with head 6, is Not judged on 2's state, not free. Once the reconcile and a passing
  // check read 2's checks at head 6, 2 is ready and holds 4. 3, closed, is at head 6, so the push keeps head 6's
  // answers (push: a head already present keeps its answers), among them that 4's change conflicts with head 6.
  pure val pushedHeadFacts = { ...initialFacts, conflicts: initialFacts.conflicts.union(Set((4, 6))),
    prs: initialFacts.prs.setBy(3, p => { ...p, status: "closed", head: 6, factsHead: 6, checksHead: 6 }) }
  action pushedHeadInit = all { state' = startState(pushedHeadFacts, List()) }
  run pushedHeadUnreadChecksNotJudgedTest = pushedHeadInit
    .then(push(2, true, false, 6, true))
    .then(evaluate)
    .then(inspect(and {
      state.posted.get(6).verdict.members.get(2) == verdict(2, "not-judged", Set(), Set("checks")),
      state.posted.get(4).verdict.members.get(4) == verdict(4, "not-judged", Set(), Set("state")),
      not(state.posted.get(4).verdict.passes),
    }))
    .then(reconcile)
    .then(checks(2, false, true))
    .then(evaluate)
    .then(inspect(and {
      current(state, 4), state.posted.get(4).verdict.members.get(4) == verdict(4, "held", Set(2), Set()),
      state.posted.get(6).verdict.members.get(2) == verdict(2, "free", Set(), Set()),
    }))
  // A checks event carries each required check's result at GitHub's head: passed, failed, still running or missing.
  run checkResultEventTest = init
    .then(reportChecks(2, "running", true))
    .then(inspect(and {
      state.facts.prs.get(2).checkResults == Map("ci-ok" -> "running"), not(ready(state.facts.prs.get(2))),
      state.recorded == state.facts,
    }))

  // The Go replays' rank control (Verification v33, c-conformance): the window's code orders by priority first, then
  // board rank within one project, ranks two projects' issues of one priority equal, ranks two issues at one board
  // place equal, and reads no blocked_by fact (CODE_RANK). Each of the three rules between it and the model's removes
  // one more of the code's gaps, so a replay can tell which gap a known failure comes from.
  run rankControlTest = {
    val crossTie = { ...initialFacts, prs: initialFacts.prs.setBy(1, p => { ...p, approvals: Set(1), rank: rank(1, "B", "B") }) }
    val raised = blockingFacts(Set("ACME-1"), false)
    val unread = { ...raised, prs: raised.prs.setBy(4, p => { ...p, rank: { ...p.rank, known: false, unread: "blocked-by" } }) }
    val start = rankControlAt(initialFacts)
    all {
      assert(compareRankIn(CODE_RANK, rank(1, "A", "B"), rank(1, "B", "U")) == 0),
      assert(compareRankIn(CODE_RANK, rank(1, "A", "B"), rank(1, "A", "U")) == -1),
      assert(compareRankIn(CODE_RANK, rank(0, "B", "a"), rank(1, "A", "B")) == -1),
      assert(compareRankIn(CODE_RANK, rank(5, "A", "a"), noIssue) == -1 and compareRankIn(CODE_RANK, noIssue, noIssue) == 0),
      // Two issues at one board place: the code ranks them equal, in one project or two, and the rule between that
      // fixes this gap alone orders them by creation.
      assert(compareRankIn(CODE_RANK, { ...rank(1, "A", "U"), issueKey: "ACME-2" }, { ...rank(1, "A", "U"), issueKey: "ACME-3" }) == 0),
      assert(compareRankIn(CODE_RANK, rank(1, "A", "U"), rank(1, "B", "U")) == 0),
      assert(compareRankIn({ ...RANK_RULE, blockedBy: false, byCreation: false }, rank(1, "A", "U"), rank(1, "B", "U")) == 0),
      assert(compareRankIn({ ...RANK_RULE, blockedBy: false }, rank(1, "A", "U"), rank(1, "B", "U")) == -1),
      // The model's start: 2 (ACME-2) and 3 (EXAMPLE-1) are at board U, and 3's change conflicts with 2's head. The code
      // ranks them equal and frees 3, as each rule that ranks two issues at one board place equal does; the rule between
      // that orders them by creation holds 3 by 2, as the model does. Every other head has one verdict under every rule.
      assert(start.code.get(3).members.get(3) == verdict(3, "free", Set(), Set())),
      assert(start.oneOrder.get(3) == start.code.get(3) and start.ownBoard.get(3) == start.code.get(3)),
      assert(start.ownRank.get(3).members.get(3) == verdict(3, "held", Set(2), Set())),
      assert(verdictsOf(initialFacts).get(3) == start.ownRank.get(3)),
      assert(HEADS.exclude(Set(3)).forall(h => verdictsUnder(CODE_RANK, initialFacts).get(h) == verdictsOf(initialFacts).get(h))),
      // With 3 a pull request of 2's issue, the start gives one verdict under every rule.
      assert(verdictsUnder(CODE_RANK, oneIssueFacts) == verdictsOf(oneIssueFacts)),
      // Two projects' issues of one priority: 1 (P1 B board B) holds 2 (P1 A board U) in one board order; the code
      // ranks them equal, and the rule between that fixes this gap alone holds 2 too.
      assert(verdictsOf(crossTie).get(2).members.get(2).holders == Set(1)),
      assert(rankControlAt(crossTie).code.get(2).members.get(2) == verdict(2, "free", Set(), Set())),
      assert(rankControlAt(crossTie).oneOrder.get(2).members.get(2).holders == Set(1)),
      // Priority first: 2 (P0) ranks above 1 (P1 board B) in the code and in the rule between, and below it by board
      // rank alone.
      assert(rankControlAt(boardFacts).oneOrder.get(2).members.get(2) == verdict(2, "free", Set(), Set())),
      assert(rankControlAt(boardFacts).ownBoard.get(2).members.get(2).holders == Set(1)),
      // blocked_by: the code reads no link, so 4 keeps its own rank and holds nothing, and its unread blocked_by
      // facts are no unread rank; the model's rule alone raises 4.
      assert(rankControlAt(raised).ownBoard.get(2).members.get(2) == verdict(2, "free", Set(), Set())),
      assert(rankControlAt(raised).ownRank.get(2).members.get(2) == verdict(2, "free", Set(), Set())),
      assert(rankControlAt(unread).code.get(2).members.get(2) == verdict(2, "free", Set(), Set())),
      assert(rankControlAt(unread).ownBoard.get(4).members.get(4).kind == "free"),
      assert(rankControlAt(unread).ownRank.get(4).members.get(4).kind == "free"),
    }
  }

  // The rows of plan-window's TestReadyPullRequest (plan-window:311-325) that the model's records carry, at the
  // window's spec version 41 (R2). `ci-ok` stands for the required set; checksHead 0 is ChecksHead "", and checks read
  // at another head than the head are no checks fact at the head, as Dispatch's loader joins them on the head.
  run readinessTest = {
    val p = initialPR(2)
    val moved = { ...p, head: 6, factsHead: 6, checksHead: 6 }
    all {
      assert(readiness(p) == { ready: true, unread: "" }),
      assert(readiness(moved) == { ready: false, unread: "" }),
      assert(readiness({ ...p, checkResults: Map("ci-ok" -> "failed") }) == { ready: false, unread: "" }),
      // Checks read only at an older head say nothing of this one, whether they passed or failed there, and checks
      // read at a head other than the one Dispatch holds say nothing of it either: the checks are unread.
      assert(readiness({ ...moved, approvals: Set(6), checksHead: 2, checkResults: Map("ci-ok" -> "failed") }) == { ready: false, unread: "checks" }),
      assert(readiness({ ...moved, approvals: Set(6), checksHead: 2 }) == { ready: false, unread: "checks" }),
      assert(readiness({ ...p, checksHead: 6 }) == { ready: false, unread: "checks" }),
      assert(ready({ ...p, checkResults: Map("ci-ok" -> "passed", "merge-window" -> "failed", "optional" -> "failed") })),
      assert(ready({ ...p, queued: true, approvals: Set(), checkResults: Map("ci-ok" -> "failed") })),
      assert(ready({ ...moved, carriedFrom: Set(p.head) })),
      assert(readiness({ ...p, approvals: Set() }) == { ready: false, unread: "" }),
      assert(readiness({ ...p, unread: Set("reviews") }) == { ready: false, unread: "reviews" }),
      assert(readiness({ ...p, queued: true, unread: Set("reviews") }) == { ready: true, unread: "" }),
      assert(readiness({ ...p, checksHead: 0 }) == { ready: false, unread: "checks" }),
      assert(readiness({ ...p, unread: Set("checks") }) == { ready: false, unread: "checks" }),
      assert(readiness({ ...p, unread: Set("checks"), checkResults: Map("ci-ok" -> "failed") }) == { ready: false, unread: "checks" }),
      assert(readiness({ ...p, factsHead: 6 }) == { ready: false, unread: "state" }),
      // No approval stands at the head, so Ready needs no checks fact.
      assert(readiness({ ...moved, unread: Set("checks") }) == { ready: false, unread: "" }),
      assert(readiness({ ...moved, checksHead: 0 }) == { ready: false, unread: "" }),
    }
  }

  // Root R2: a known base conflict is not an unread readiness, and holds nothing outside the queue.
  run baseConflictUnqueuedTest = init
    .then(changeBaseConflict(2, true, true))
    .then(evaluate)
    .then(inspect(and {
      readiness(state.facts.prs.get(2)) == { ready: false, unread: "" },
      not(unreadHolder(state.facts.prs.get(2))), not(namesHolder(4, 2)), current(state, 4), holdersReady,
    }))

  run baseConflictQueuedTest = init
    .then(enter(2, true))
    .then(changeBaseConflict(2, true, true))
    .then(evaluate)
    .then(inspect(and {
      ready(state.facts.prs.get(2)), state.posted.get(2).verdict.members.get(2).kind == "queued",
      state.posted.get(2).verdict.passes, namesHolder(3, 2), namesHolder(4, 2), queuedConflictNeverFree,
    }))

  run baseConflictClearedTest = init
    .then(changeBaseConflict(2, true, true))
    .then(inspect(not(ready(state.facts.prs.get(2)))))
    .then(changeBaseConflict(2, false, true))
    .then(evaluate)
    .then(inspect(and { ready(state.facts.prs.get(2)), namesHolder(4, 2), state.counts.get("base-conflict") == 2 }))

  // A carried approval makes the pushed head ready once its required check has passed there.
  run conflictFreeMergeCarriesApprovalTest = init
    .then(push(2, true, false, 6, true))
    .then(reconcile)
    .then(inspect(not(ready(state.facts.prs.get(2)))))
    .then(checks(2, false, true))
    .then(inspect(and {
      ready(state.facts.prs.get(2)), state.facts.prs.get(2).carriedFrom == Set(2),
      state.facts.prs.get(2).resolvedFrom == Set(), state.recorded == state.facts,
    }))

  run resolvingMergeCarriesApprovalTest = init
    .then(push(2, true, true, 6, true))
    .then(reconcile)
    .then(checks(2, false, true))
    .then(inspect(and {
      readiness(state.facts.prs.get(2)) == { ready: true, unread: "" }, state.facts.prs.get(2).approvals == Set(2),
      state.facts.prs.get(2).carriedFrom == Set(2), state.facts.prs.get(2).resolvedFrom == Set(2),
    }))

  // A base conflict holds nothing; a resolving base merge carries its earlier approval and may hold conflicting work.
  run baseConflictHoldersReadyTest = init
    .then(changeBaseConflict(2, true, true))
    .then(evaluate)
    .then(inspect(current(state, 4) and holdersReady))
  pure val resolvedHolderFacts = { ...initialFacts, prs: initialFacts.prs.setBy(2, p => {
    ...p, head: 6, factsHead: 6, checksHead: 6, carriedFrom: Set(2), resolvedFrom: Set(2),
  }), conflicts: Set((4, 6)) }
  action resolvedHolderInit = all { state' = startState(resolvedHolderFacts, List()) }
  run resolvingMergeHoldersReadyTest = resolvedHolderInit
    .then(evaluate)
    .then(inspect(current(state, 4) and holdersReady and ready(state.facts.prs.get(2)) and namesHolder(4, 2)))

  // The base-conflict fault can invent a holder above the sound top ready request.
  pure val readinessTopFacts: Facts = { ...initialFacts, conflicts: Set((2, 1)),
    prs: initialFacts.prs
      .setBy(1, p => { ...p, approvals: Set(1), baseConflict: true })
      .setBy(3, p => { ...p, status: "closed" }) }
  action readinessTopInit = all { state' = startState(readinessTopFacts, List()) }
  run baseConflictFaultCoViolationTest = readinessTopInit
    .then(evaluateWith({ ...SOUND, baseConflictReady: true }))
    .then(inspect(and { current(state, 2), top(2), namesHolder(2, 1), not(holdersReady), not(highestNeverHeld) }))

  run baseConflictBudgetTest = init
    .then(changeBaseConflict(2, true, true))
    .then(changeBaseConflict(2, false, true))
    .then(changeBaseConflict(2, true, true)).fail()
  run baseConflictLostObservationTest = init
    .then(changeBaseConflict(2, true, false))
    .then(checks(3, false, true))
    .then(evaluate)
    .then(inspect(and {
      state.facts.prs.get(2).baseConflict, not(state.recorded.prs.get(2).baseConflict),
      not(state.posted.get(4).facts.prs.get(2).baseConflict), not(current(state, 4)),
    }))
    .then(reconcile).then(evaluate)
    .then(inspect(and { current(state, 4), state.posted.get(4).facts.prs.get(2).baseConflict, not(namesHolder(4, 2)) }))

  run baseConflictAliasesTest = init
    .then(push(4, false, false, 2, true))
    .then(changeBaseConflict(2, true, true))
    .then(inspect(and {
      state.facts.prs.get(2).baseConflict, state.facts.prs.get(4).baseConflict,
      state.recorded.prs.get(2).baseConflict, state.recorded.prs.get(4).baseConflict,
    }))
    .then(changeBaseConflict(4, false, true))
    .then(inspect(and { not(state.facts.prs.get(2).baseConflict), not(state.recorded.prs.get(2).baseConflict) }))
  run pushReusesBaseConflictTest = init
    .then(changeBaseConflict(2, true, true))
    .then(push(4, false, false, 2, true))
    .then(inspect(state.facts.prs.get(4).baseConflict and state.recorded.prs.get(4).baseConflict))
  run resolvingMergeLostObservationTest = init
    .then(push(2, true, true, 6, false))
    .then(evaluate)
    .then(inspect(and {
      state.facts.prs.get(2).resolvedFrom == Set(2), state.recorded.prs.get(2).resolvedFrom == Set(),
      state.posted.get(4).facts.prs.get(2).resolvedFrom == Set(), not(current(state, 4)),
    }))
    .then(reconcile).then(evaluate)
    .then(inspect(and { current(state, 4), state.recorded.prs.get(2).resolvedFrom == Set(2), not(ready(state.facts.prs.get(2))) }))
  run conflictFreeMergeKeepsResolvedCarryTest = resolvedHolderInit
    .then(push(2, true, false, 7, true))
    .then(reconcile)
    .then(checks(2, false, true))
    .then(inspect(and {
      ready(state.facts.prs.get(2)), state.facts.prs.get(2).resolvedFrom == Set(2),
      state.facts.prs.get(2).approvals == Set(2), state.facts.prs.get(2).carriedFrom == Set(2, 6),
    }))

  run ownCommitClearsCarryTest = resolvedHolderInit
    .then(push(2, false, false, 7, true))
    .then(reconcile)
    .then(checks(2, false, true))
    .then(inspect(and {
      readiness(state.facts.prs.get(2)) == { ready: false, unread: "" },
      state.facts.prs.get(2).carriedFrom == Set(), state.facts.prs.get(2).resolvedFrom == Set(),
      state.facts.prs.get(2).approvals == Set(2), ready(approved(state.facts.prs.get(2), 7)),
    }))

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
      assert(judge({ ...f, prs: f.prs.setBy(1, p => { ...p, unread: Set("checks") }) }, 2) == verdict(2, "not-judged", Set(), Set("state"))),
      assert(judge({ ...f, prs: f.prs.setBy(1, p => { ...p, unread: Set("reviews") }) }, 2).kind == "not-judged"),
      assert(judge({ ...f, unreadConflicts: Set((2, 1)) }, 2) == verdict(2, "not-judged", Set(), Set("conflict"))),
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
    // 4 moves to 2's head, with its facts read there. It is approved only at the older head 5, so it is not ready
    // and nothing its readiness needs is unread. It is a pull request of 1's issue, so 1 does not rank above it.
    val f = { ...initialFacts, prs: initialFacts.prs
      .setBy(1, p => { ...p, approvals: Set(1) })
      .setBy(4, p => { ...p, head: 2, factsHead: 2, rank: initialFacts.prs.get(1).rank }) }
    val v = evaluateHead(f, 2)
    // The same move with 4's facts still read at its old head 4: its own `state` is unread.
    val stale = { ...f, prs: f.prs.setBy(4, p => { ...p, factsHead: 4 }) }
    all {
      assert(v.members.keys() == Set(2, 4)),
      assert(v.members.get(2).holders == Set(1)),
      // R6 (spec version 15): 4 is not ready, so the head is judged at 2's rank and 4 shows 2's verdict.
      assert(v.members.get(4) == verdict(4, "held", Set(1), Set())),
      assert(not(v.passes)),
      // R8: a member whose own readiness fact is unread keeps its own verdict (subjectUnread).
      assert(evaluateHead(stale, 2).members.get(4) == verdict(4, "not-judged", Set(), Set("state"))),
    }
  }

  // Like TestAPullRequestWhoseReviewsAreUnreadIsNotJudged in window_test.go: 1 has no approval and its reviews
  // were not read; 2 is ready at the same head. With no conflicts, 1 still keeps Not judged on its own reviews.
  run unreadReviewsWithoutApprovalIsASubjectTest = {
    val f = { ...initialFacts, conflicts: Set(), prs: initialFacts.prs
      .setBy(1, p => { ...p, approvals: Set(), unread: Set("reviews") })
      .setBy(2, p => { ...p, head: 1, factsHead: 1, checksHead: 1, approvals: Set(1) })
      .setBy(3, p => { ...p, status: "closed" })
      .setBy(4, p => { ...p, status: "closed" }) }
    val v = evaluateHead(f, 1)
    all {
      assert(ready(f.prs.get(2))),
      assert(v.members.keys() == Set(1, 2)),
      assert(v.members.get(1) == verdict(1, "not-judged", Set(), Set("reviews"))),
      assert(v.members.get(2) == verdict(2, "free", Set(), Set())),
      assert(not(v.passes)),
    }
  }

  // The ordinary start reaches an unapproved subject through a dismissal followed by a failed reviews read.
  run dismissedPullRequestWithUnreadReviewsIsPostedTest = init
    .then(dismiss(2, true))
    .then(failedRead(2, "reviews", 1))
    .then(evaluate)
    .then(inspect(and {
      state.facts.prs.get(2).approvals == Set(), state.posted.get(2).present, current(state, 2),
      state.posted.get(2).verdict.members.keys().contains(2),
      state.posted.get(2).verdict.members.get(2) == verdict(2, "not-judged", Set(), Set("reviews")),
      not(state.posted.get(2).verdict.passes),
    }))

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
    .then(evaluateWith({ ...SOUND, perMember: true }))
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
      assert(v.passes),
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

  run sustainedApprovalLossReleasesConflictHoldTest = init
    .then(inspect(namesHolder(4, 2)))
    .then(dismiss(2, true))
    .then(inspect(namesHolder(4, 2) and not(ready(state.facts.prs.get(2)))))
    .then(evaluate)
    .then(inspect(current(state, 4) and not(namesHolder(4, 2))))

  run restoredApprovalBeforeEvaluationKeepsConflictHoldTest = init
    .then(inspect(namesHolder(4, 2)))
    .then(dismiss(2, true))
    .then(approve(2, true))
    .then(evaluate)
    .then(inspect(and { current(state, 4), namesHolder(4, 2), admissible(2), not(admissible(4)) }))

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

  // 3 is a pull request of 2's issue, so 2 holds nothing of it and both enter on the start's posts.
  run groupResultsIndependentTest = oneIssueInit.then(enter(2, true)).then(enter(3, true)).then(build).then(build)
    .then(groupResult(0, "failed"))
    .then(inspect(state.groups.nth(0).result != state.groups.nth(1).result))

  // Request 4 rises to board place B before the pass, above 2 and below 1 (ACME-1, created first), which is not ready,
  // and 3 is a pull request of 2's issue, so every posted verdict passes and all four enter on those posts; a fourth
  // group exceeds the build limit. (After a pass with 1 and 2 queued, 4's conflicts with their heads would hold it at
  // any rank, R25.)
  run buildLimitTest = oneIssueInit.then(changeRank(4, 0, "B")).then(evaluate)
    .then(enter(1, true)).then(enter(2, true)).then(enter(3, true)).then(enter(4, true))
    .then(build).then(build).then(build)
    .then(inspect(and { state.queue.length() == 4, state.groups.length() == BUILD_LIMIT }))
    .then(build).fail()

  // A passed group of three merges only the first MERGE_LIMIT requests; the third stays queued. 3 is a pull request of
  // 2's issue, so it enters on the start's post.
  run mergeLimitTest = oneIssueInit.then(enter(1, true)).then(enter(2, true)).then(enter(3, true))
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

  run pushKeepsUnchangedConflictInputsTest = init.then(push(2, false, false, 6, true))
    .then(inspect(state.facts.conflicts.contains((4, 1))))

  run closedExitTest = init.then(enter(2, true)).then(closePR(2, true)).then(inspect(state.lastExit.cause == "closed"))
  run pushedExitTest = init.then(enter(2, true)).then(push(2, false, false, 6, true)).then(inspect(state.lastExit.cause == "head-pushed"))
  run personExitTest = init.then(enter(2, true)).then(removeByPerson(2, true)).then(inspect(state.lastExit.cause == "person"))
  run failedGroupExitTest = init.then(enter(2, true)).then(build).then(groupResult(0, "failed")).then(ejectGroup).then(inspect(state.lastExit.cause == "group-failed"))
  run timedOutGroupExitTest = init.then(enter(2, true)).then(build).then(groupResult(0, "timed-out")).then(ejectGroup).then(inspect(state.lastExit.cause == "group-timed-out"))

  // The dequeue is applied to the final record, after the evaluator's intermediate record was built.
  // The reconcile is a second window action, not the evaluator's dequeue branch.
  run windowFinalEvaluateExitDetectedTest = init.then(enter(2, true))
    .then(evaluateWith({ ...SOUND, dequeue: true }))
    .then(inspect(not(windowNeverDequeues)))
  run windowFinalReconcileExitDetectedTest = init.then(enter(2, false))
    .then(reconcileWith({ ...SOUND, reconcileDequeue: true }))
    .then(inspect(not(windowNeverDequeues)))

  run windowExternalLandingAllowedTest = init.then(enter(2, true)).then(build)
    .then(groupResult(0, "passed")).then(mergeGroup)
    .then(inspect(and { state.queue == List(), windowNeverDequeues }))
  run windowExternalEjectionAllowedTest = init.then(enter(2, true)).then(build)
    .then(groupResult(0, "failed")).then(ejectGroup)
    .then(inspect(and { state.queue == List(), windowNeverDequeues }))
  run windowExternalPersonAllowedTest = init.then(enter(2, true)).then(removeByPerson(2, true))
    .then(inspect(and { state.queue == List(), windowNeverDequeues }))
  run windowExternalCloseAllowedTest = init.then(enter(2, true)).then(closePR(2, true))
    .then(inspect(and { state.queue == List(), windowNeverDequeues }))
  run windowExternalPushAllowedTest = init.then(enter(2, true)).then(push(2, false, false, 6, true))
    .then(inspect(and { state.queue == List(), windowNeverDequeues }))
  run windowApprovedTailAllowedTest = tailInit.then(configureCap(1)).then(removeTail)
    .then(inspect(and { state.queue == List(1), windowNeverDequeues }))

  // ## Stacks
  //
  // The window's spec, stacks (R7), and plan-window:399-402 with Decisions 4 and 16:
  // a stack is a run of layers that one merge lands, read from the chain of base branches, and
  // judged at the rank of its highest ready layer, because the run lands at the rank it enters.
  // The layers of one stack hold nothing against each other.

  // Requests `lower` and `upper` become a stack: the upper layer's base is the lower layer's head
  // branch, and both carry stack `number`, read at their head and base.
  pure def stackOf(f: Facts, lower: int, upper: int, number: int): Facts = { ...f, prs: f.prs
    .setBy(lower, p => { ...p, stack: number })
    .setBy(upper, p => { ...p, baseRef: f.prs.get(lower).headRef, stack: number }) }
  // Requests 1 and 2 are a two-layer stack, both ready; 3 and 4 are closed.
  pure val twoLayerFacts: Facts = stackOf({ ...initialFacts, prs: initialFacts.prs
    .setBy(1, p => { ...p, approvals: Set(1) })
    .setBy(3, p => { ...p, status: "closed" })
    .setBy(4, p => { ...p, status: "closed" }) }, 1, 2, 1)
  action twoLayerInit = all { state' = startState(twoLayerFacts, List()) }

  // plan-window:399, `Evaluate` step 1: the branch a pull request lands on.
  run stackTrunkTest = {
    val p = initialPR(2)
    all {
      assert(trunkKnown(p) and trunkOf(p) == "main"),
      assert(trunkKnown({ ...p, baseRef: "p1", stack: 1 }) and trunkOf({ ...p, baseRef: "p1", stack: 1 }) == "main"),
      // A read that found no stack leaves the pull request on its own base, which is no trunk of
      // the window: it gets no verdict and holds nothing.
      assert(trunkKnown({ ...p, baseRef: "p1" }) and trunkOf({ ...p, baseRef: "p1" }) == "p1"),
      assert(not(subject({ ...p, baseRef: "p1" }))),
      // A stack not read at the head and base leaves the trunk unknown, unless the base is main.
      assert(not(trunkKnown({ ...p, baseRef: "p1", stackKnown: false }))),
      assert(subject({ ...p, baseRef: "p1", stackKnown: false })),
      assert(trunkKnown({ ...p, stackKnown: false })),
    }
  }

  // plan-window:400, `Evaluate` step 2: the landing run, bottom first.
  run stackChainTest = {
    val f = twoLayerFacts
    val closedBelow = { ...f, prs: f.prs.setBy(1, p => { ...p, status: "closed" }) }
    val cycle = { ...f, prs: f.prs.setBy(1, p => { ...p, baseRef: "p2" }) }
    // Decision 16: every layer the chain reaches is in the stack, so a lower layer needs no stack
    // fact of its own.
    val noFactBelow = { ...f, prs: f.prs.setBy(1, p => { ...p, stack: 0, stackKnown: false }) }
    all {
      assert(chainOf(f, 2).layers == List(1, 2)),
      assert(chainOf(f, 1).layers == List(1)),
      assert(chainOf(f, 2).reach == Set(1, 2) and not(chainOf(f, 2).broken)),
      assert(closedBelow.prs.get(2).baseRef == "p1" and chainOf(closedBelow, 2).broken),
      assert(chainOf(cycle, 2).broken),
      assert(chainOf(noFactBelow, 2).layers == List(1, 2)),
      assert(sameStack(noFactBelow, 1, 2)),
      assert(sameStack(f, 1, 2) and not(sameStack(f, 1, 3))),
    }
  }

  // R7: the layers of one stack hold nothing against each other, whichever way they conflict.
  run stackNoninteractionTest = {
    val f = { ...twoLayerFacts, conflicts: tuples(HEADS, HEADS).filter(e => e._1 != e._2) }
    all {
      assert(judge(f, 1).kind == "free"),
      assert(judge(f, 2).kind == "free"),
      assert(evaluateHead(f, 2).passes),
    }
  }

  // The case of the run-rank decision: a ready top
  // layer (2, board B) on a lower layer (1, board V) of lower rank, and a ready pull request (3, board U) between them
  // whose change conflicts with the lower layer's. The run is judged at the top layer's rank, so 3 does
  // not hold it, and 3 waits for the top layer.
  pure def rankStack(lowerApproved: bool): Facts = stackOf({ ...initialFacts,
    conflicts: Set((1, 3), (3, 2)),
    prs: initialFacts.prs
      .setBy(1, p => { ...p, rank: rank(1, "A", "V"), approvals: if (lowerApproved) Set(1) else Set() })
      .setBy(2, p => { ...p, rank: rank(0, "A", "B"), approvals: Set(2) })
      .setBy(3, p => { ...p, rank: rank(1, "A", "U"), approvals: Set(3) })
      .setBy(4, p => { ...p, status: "closed" }) }, 1, 2, 1)
  action rankStackInit = all { state' = startState(rankStack(true), List()) }

  run stackRunRankTest = {
    val approved = rankStack(true)
    val unapproved = rankStack(false)
    all {
      assert(compareRank(rank(0, "A", "B"), rank(1, "A", "U")) == -1),
      assert(compareRank(rank(1, "A", "U"), rank(1, "A", "V")) == -1),
      // Strictly dominated lower-layer ranks are removed from the run's effective rank.
      assert(runRanksWith(approved, chainsOf(approved), 2, false) == Set(rank(0, "A", "B"))),
      assert(runRanksWith(unapproved, chainsOf(unapproved), 2, false) == Set(rank(0, "A", "B"))),
      assert(judge(approved, 2).kind == "free"),
      assert(judge(unapproved, 2).kind == "free"),
      assert(judge(approved, 3).holders == Set(2)),
      assert(judge(unapproved, 3).holders == Set(2)),
      // The rule before the decision compared each layer at its own rank, and the two held each
      // other: nothing merged.
      assert(judgeAtOwnRanks(approved, 2).holders == Set(3)),
      assert(judgeAtOwnRanks(approved, 3).holders == Set(2)),
      // With no ready layer in the run, each layer counts at its own rank (R7), so 3 holds the run.
      assert(judge({ ...approved, prs: approved.prs.setBy(2, p => { ...p, approvals: Set() }) }, 2).holders == Set(3)),
    }
  }

  // Control: the lower-layer rank deadlock
  // under the rule before the native-stack inheritance decision
  // (noInheritance). The lower layer's own merge lands only itself, so that rule judges it at its own rank and 3
  // holds it. GitHub merges a layer only when every layer below it also meets the stack base's rules
  // (docs.github.com/en/pull-requests/reference/stacked-pull-requests, "Merge requirements"), so the free top
  // layer cannot enter while its lower layer is held, and with every fair action disabled the behavior stutters
  // here: TLC's three-state counterexample to topReachesQueue on the `stack-rank` fixture.
  run stackLowerLayerBlocksTheRunTest = rankStackInit.then(evaluateWith({ ...SOUND, noInheritance: true }))
    .then(inspect(and {
      state.posted.get(2).verdict.members.get(2).kind == "free",
      state.posted.get(1).verdict.members.get(1).holders == Set(3),
      state.posted.get(3).verdict.members.get(3).holders == Set(2),
      top(2), runMergeable(state.facts, 2),
      not(admissible(2)), not(admissible(1)), not(admissible(3)),
      state.pending == Set(), state.recorded == state.facts, readGitHub(state.facts) == state.facts, state.queue == List(),
    }))

  // A stack not read at a layer's head and base gives Not judged, never a pass; a queued layer
  // keeps Queued (plan-window:402).
  run stackUnreadTest = {
    val unread = { ...twoLayerFacts, prs: twoLayerFacts.prs.setBy(2, p => { ...p, stackKnown: false }) }
    all {
      assert(judge(unread, 2) == verdict(2, "not-judged", Set(), Set("stack"))),
      assert(not(evaluateHead(unread, 2).passes)),
      assert(judge({ ...unread, prs: unread.prs.setBy(2, p => { ...p, queued: true }) }, 2).kind == "queued"),
      // A broken chain gives the same unread fact.
      assert(judge({ ...twoLayerFacts, prs: twoLayerFacts.prs.setBy(1, p => { ...p, status: "closed" }) }, 2)
        == verdict(2, "not-judged", Set(), Set("stack"))),
    }
  }

  // A failed read of the stack is Not judged until the reconcile reads GitHub (plan-window:307).
  run stackReadRecoversTest = twoLayerInit.then(evaluate)
    .then(failedRead(2, "stack", 1))
    .then(evaluate)
    .then(inspect(and { current(state, 2), state.posted.get(2).verdict.members.get(2).unread == Set("stack") }))
    .then(reconcile)
    .then(evaluate)
    .then(inspect(and { current(state, 2), state.posted.get(2).verdict.members.get(2).kind == "free" }))

  // GitHub adds every layer of the run to the queue, in order, and merges them as one
  // ("Merging through a merge queue").
  run stackEntersAndLandsAsOneRunTest = twoLayerInit.then(evaluate)
    .then(inspect(admissible(2)))
    .then(enter(2, true))
    .then(inspect(and { state.queue == List(1, 2), state.facts.prs.get(1).queued, state.facts.prs.get(2).queued }))
    .then(build).then(build)
    .then(groupResult(1, "passed"))
    .then(mergeGroup)
    .then(inspect(and { state.landed == Set(1, 2), state.stackLanded, state.lastExit.cause == "landed" }))

  // The merge queue merges the front of a passed group, so a group of the bottom layer alone lands
  // it; GitHub then rebases the layer above onto the trunk ("Rebasing").
  run stackLowerLayerLandsFirstTest = twoLayerInit.then(evaluate).then(enter(2, true))
    .then(build)
    .then(groupResult(0, "passed"))
    .then(mergeGroup)
    .then(inspect(and {
      state.landed == Set(1), state.facts.prs.get(2).baseRef == "main", state.facts.prs.get(2).queued,
      chainOf(state.facts, 2).layers == List(2), not(state.stackLanded),
    }))

  // A layer that leaves the queue takes every queued layer above it with it
  // ("Merging through a merge queue").
  run stackEjectionTakesTheLayersAboveTest = twoLayerInit.then(evaluate).then(enter(2, true))
    .then(removeByPerson(1, true))
    .then(inspect(and {
      state.queue == List(), state.lastExit.members == Set(1, 2), state.lastExit.cause == "person",
      not(state.facts.prs.get(2).queued),
    }))

  // A change of a base branch or of a stack is an event like any other (plan-window:286), and the
  // run it makes is judged as one.
  run restackMakesARunTest = init.then(evaluate)
    .then(restack(2, "p1", 1, true))
    .then(evaluate)
    .then(inspect(and {
      chainOf(state.facts, 2).layers == List(1, 2), sameStack(state.facts, 1, 2),
      current(state, 2), state.posted.get(2).verdict.members.get(2).holders == Set(),
    }))

  // Control: the shared-layer deadlock
  // under the rule before R7 (version 19) (sameStackAlias): a head that a stack layer shares with another pull
  // request. 4 and 3 share head 4; 4 is ready and 2, which ranks above it and conflicts with it, holds it; 3 is
  // the layer under 2 and is not ready, so R6 gives it 4's verdict, which names 2 — a holder in 3's own stack.
  // The rule itself holds nothing of 3 against 2. GitHub then merges neither: 2's merge lands 3, whose head's
  // check fails, and 4 waits for 2. `sharedHeadLayerNamesNoStackHolderTest` is the decided rule on this state.
  pure val sharedHeadLayerFacts: Facts = { ...initialFacts,
    conflicts: Set((4, 2)),
    prs: initialFacts.prs
      .setBy(2, p => { ...p, baseRef: "p3", stack: 1, rank: rank(1, "A", "U") })
      .setBy(3, p => { ...p, head: 4, factsHead: 4, checksHead: 4, approvals: Set(3), rank: rank(1, "B", "U") })
      .setBy(4, p => { ...p, approvals: Set(4, 5), rank: { ...noPriority, issueKey: "ACME-3", boardRank: "V" } }) }
  run sharedHeadLayerTest = {
    val f = sharedHeadLayerFacts
    val v = evaluateHeadWith(f, 4, { ...SOUND, sameStackAlias: true })
    all {
      assert(chainOf(f, 2).layers == List(3, 2) and sameStack(f, 2, 3)),
      assert(not(ready(f.prs.get(3))) and ready(f.prs.get(4)) and ready(f.prs.get(2))),
      // The rule names no holder of 3: 2 is in its stack.
      assert(judge(f, 3).holders == Set()),
      // The old rule names 2 as 4's holder, though 3, the layer under 2, is at 4's head.
      assert(judgeWith(f, chainsOf(f), 4, { ...SOUND, sameStackAlias: true }).holders == Set(2)),
      // The old rule gives 3 the top ready subject's verdict, which names 2.
      assert(v.members.get(3).holders == Set(2)),
      assert(sameStack(f, 3, 2)),
    }
  }

  // Control: the same state with 1 closed, under the old rule. Head 4 names 2, so neither 2's run, which lands
  // 3, nor 3 nor 4 can enter, while 2 is the top ready request and GitHub would merge its run: every fair action
  // is disabled, and the behavior that stutters here violates topReachesQueue (the `shared-layer` fixture). Its
  // first post already names, at head 4, a holder in 3's stack, which stackNeverHoldsItself refuses.
  run sharedHeadLayerOldRuleDeadlocksTest = sharedLayerInit.then(evaluateWith({ ...SOUND, sameStackAlias: true }))
    .then(inspect(and {
      top(2), runMergeable(state.facts, 2),
      state.posted.get(4).verdict.members.get(3).holders == Set(2),
      state.posted.get(4).verdict.members.get(4).holders == Set(2),
      current(state, 4), not(holderOutsideStacks(state.facts, 4, 3, 2)),
      not(admissible(2)), not(admissible(3)), not(admissible(4)),
      state.pending == Set(), state.recorded == state.facts, readGitHub(state.facts) == state.facts, state.queue == List(),
    }))

  // The alias takes out only a stack mate by facts read now. With 2's stack not read at its head and base, 2's
  // trunk is unknown and 2 might hold 4, so head 4 is Not judged on 2's state, not free (R8). A layer at the head
  // that is no subject still counts: with 3 unapproved, 4 alone gets a verdict at head 4, and 2 holds nothing of
  // it, since 2's chain, read and whole, lands 3.
  run sharedHeadLayerAliasReadsOnlyCurrentStacksTest = {
    val unread = { ...sharedHeadLayerFacts, prs: sharedHeadLayerFacts.prs.setBy(2, p => { ...p, stackKnown: false }) }
    val u = evaluateHead(unread, 4)
    val unapproved = { ...sharedHeadLayerFacts, prs: sharedHeadLayerFacts.prs.setBy(3, p => { ...p, approvals: Set() }) }
    val w = evaluateHead(unapproved, 4)
    all {
      assert(sameStack(unread, 3, 2) and not(stackMates(unread, chainsOf(unread), 3, 2))),
      assert(u.members.get(4) == verdict(4, "not-judged", Set(), Set("state"))),
      assert(u.members.get(3).kind == "not-judged" and not(u.passes)),
      assert(w.members.keys() == Set(4) and w.members.get(4).kind == "free" and w.passes),
    }
  }

  // ## Native stacks: the native-stack inheritance decision
  //
  // The window's spec, stacks (R7, version 19): each open lower layer takes the
  // highest effective rank of any ready upper layer that still needs it, also when the lower
  // layer is requested alone; the rank is computed again when readiness or the stack changes; and
  // another pull request at a layer's head imports no holder from that layer's stack. In
  // `rankStack`, 1 (board `V`) is the lower layer, 2 (board `B`) the ready upper layer, and 3 (board `U`)
  // ranks between them, with 1's change conflicting with 3 and 3's with 2: the A, B and C of the
  // decision.

  // The lower layer requested alone takes the ready upper layer's rank, so 3 holds neither
  // request, and the lower layer can enter alone.
  run nativeStackLowerAloneTakesTheUpperRankTest = rankStackInit.then(evaluate)
    .then(inspect(and {
      state.posted.get(1).verdict.members.get(1).kind == "free",
      state.posted.get(2).verdict.members.get(2).kind == "free",
      state.posted.get(3).verdict.members.get(3).holders == Set(2),
      admissible(1), admissible(2), not(admissible(3)),
    }))
    .then(enter(1, true))
    .then(inspect(and { state.queue == List(1), state.facts.prs.get(1).queued, not(state.facts.prs.get(2).queued) }))

  // The complete run enters at the upper layer's rank, its layers in order.
  run nativeStackFullRunEntersTest = rankStackInit.then(evaluate)
    .then(enter(2, true))
    .then(inspect(and { state.queue == List(1, 2), state.facts.prs.get(1).queued, state.facts.prs.get(2).queued }))

  // The lower layer's rank is its own again, and 3 holds it, when the upper layer stops being
  // ready (its approval dismissed, or its required check failed), when it no longer needs the
  // lower layer (it moves to the trunk), or when its stack was not read at its head and base.
  run nativeStackRankLossTest = {
    val f = rankStack(true)
    all {
      assert(judge(f, 1).kind == "free"),
      assert(judge({ ...f, prs: f.prs.setBy(2, p => { ...p, approvals: Set() }) }, 1).holders == Set(3)),
      assert(judge({ ...f, prs: f.prs.setBy(2, p => { ...p, checkResults: Map("ci-ok" -> "failed") }) }, 1).holders == Set(3)),
      assert(judge({ ...f, prs: f.prs.setBy(2, p => { ...p, baseRef: "main", stack: 0 }) }, 1).holders == Set(3)),
      assert(judge({ ...f, prs: f.prs.setBy(2, p => { ...p, stackKnown: false }) }, 1).holders == Set(3)),
    }
  }

  // A lower layer of one project inherits an upper layer's rank of another, in one board order across projects (R1,
  // version 37). 1 (P1 `V`, project A) is the lower layer of 2 (P1 `U`, project B), so 2's earlier board place
  // strictly dominates 1's own rank and 1's ranks are 2's alone. 3, a pull request of 2's issue, ranks above 1's own
  // rank and equal to 2's, so it holds nothing: the lower layer's own rank gives 3 no order over the run. A holder at
  // 2's board place whose issue was created before 2's, 3 (P1 `U`, project A), holds the lower layer and the run (R1
  // at version 41), and so does one at an earlier board place than 2's, 3 (P1 `B`, project A), and one there at P0:
  // priority adds nothing.
  pure def mixedStack(holder: DeliveryRank): Facts = { ...rankStack(true), prs: rankStack(true).prs
    .setBy(1, p => { ...p, rank: rank(1, "A", "V") })
    .setBy(2, p => { ...p, rank: rank(1, "B", "U") })
    .setBy(3, p => { ...p, rank: holder }) }
  run nativeStackMixedProjectsTest = {
    val tied = mixedStack(rank(1, "B", "U"))
    val created = mixedStack(rank(1, "A", "U"))
    val across = mixedStack(rank(1, "A", "B"))
    val above = mixedStack(rank(0, "A", "B"))
    all {
      assert(compareRank(rank(1, "B", "U"), rank(1, "A", "V")) == -1),
      assert(compareRank(rank(1, "B", "U"), rank(1, "B", "U")) == 0),
      assert(effectiveRanks(tied, chainsOf(tied)).get(1) == Set(rank(1, "B", "U"))),
      assert(judge(tied, 1).kind == "free"),
      assert(judge(tied, 2).kind == "free"),
      assert(judge(tied, 3).kind == "free"),
      assert(compareRank(rank(1, "A", "U"), rank(1, "B", "U")) == -1),
      assert(judge(created, 1).holders == Set(3)),
      assert(judge(created, 2).holders == Set(3)),
      assert(compareRank(rank(1, "A", "B"), rank(1, "B", "U")) == -1),
      assert(judge(across, 1).holders == Set(3)),
      assert(judge(across, 2).holders == Set(3)),
      assert(judge(above, 1).holders == Set(3)),
      assert(judge(above, 2).holders == Set(3)),
    }
  }

  // A holder's rank is its effective rank too. 1 (board `V`) is the lower layer of a ready layer
  // 2 (board `B`), and 3 (board `U`) ranks above 1's own rank but below 2's. 3's change conflicts with 1, which
  // 2's run lands, so 1 holds 3.
  pure val holderStackFacts: Facts = stackOf({ ...initialFacts,
    conflicts: Set((3, 1)),
    prs: initialFacts.prs
      .setBy(1, p => { ...p, rank: rank(1, "A", "V"), approvals: Set(1) })
      .setBy(2, p => { ...p, rank: rank(0, "A", "B"), approvals: Set(2) })
      .setBy(3, p => { ...p, rank: rank(1, "A", "U"), approvals: Set(3) })
      .setBy(4, p => { ...p, status: "closed" }) }, 1, 2, 1)
  run nativeStackHolderTakesTheUpperRankTest = all {
    assert(judge(holderStackFacts, 3).holders == Set(1)),
    assert(judge(holderStackFacts, 1).kind == "free"),
    assert(judge(holderStackFacts, 2).kind == "free"),
  }

  // Work already in the queue keeps Queued (R4): the lower layer enters alone, the upper layer's
  // approval is then dismissed, and the next pass leaves the lower layer queued and frees 3: 3's change
  // conflicts only with 2's head, and 2 is no longer ready. The queued lower layer holds at any rank (R25), but
  // only a change that conflicts with its own head.
  run nativeStackQueuedLowerStaysQueuedTest = rankStackInit.then(evaluate)
    .then(enter(1, true))
    .then(dismiss(2, true))
    .then(evaluate)
    .then(inspect(and {
      state.queue == List(1), state.facts.prs.get(1).queued,
      current(state, 1), state.posted.get(1).verdict.members.get(1).kind == "queued",
      current(state, 3), state.posted.get(3).verdict.members.get(3).kind == "free",
    }))

  // At head 4, which 3 (the layer under 2) and 4 share, 2 is in 3's stack, so
  // it holds nothing there, and the head passes. A genuine holder outside the stack, 1 made ready
  // at board place B with a conflict from head 4, still holds the head, and is the only holder named.
  run sharedHeadLayerNamesNoStackHolderTest = {
    val f = sharedHeadLayerFacts
    val v = evaluateHead(f, 4)
    val g = { ...f, conflicts: f.conflicts.union(Set((4, 1))), prs: f.prs.setBy(1, p => { ...p, approvals: Set(1) }) }
    val w = evaluateHead(g, 4)
    all {
      assert(v.members.keys() == Set(3, 4)),
      assert(v.members.get(3).kind == "free" and v.members.get(4).kind == "free"),
      assert(v.passes),
      assert(w.members.get(3).holders == Set(1) and w.members.get(4).holders == Set(1)),
      assert(not(w.passes)),
    }
  }

  // The same state with 1 closed, so nothing outside the stack can enter: under the decided rule
  // 2's run, which lands 3, and 4 can each enter.
  pure val sharedLayerFacts: Facts = { ...sharedHeadLayerFacts, prs: sharedHeadLayerFacts.prs.setBy(1, p => { ...p, status: "closed" }) }
  action sharedLayerInit = all { state' = startState(sharedLayerFacts, List()) }
  run sharedHeadLayerStackEntersTest = sharedLayerInit.then(evaluate)
    .then(inspect(and { top(2), runMergeable(state.facts, 2), admissible(2), admissible(4), state.posted.get(4).verdict.passes }))
    .then(enter(2, true))
    .then(inspect(and { state.queue == List(3, 2), state.facts.prs.get(3).queued, state.facts.prs.get(2).queued }))

  // A run the upper layer's stack does not validate lends nothing and makes no stack mate. Here the lower
  // layer was read in another stack (2), so 1 keeps its own rank and 3 holds it, while 2's run, which its
  // chain still lands, stays free at 2's rank, and its layers still hold nothing against each other.
  run nativeStackOtherStackLendsNothingTest = {
    val f = { ...rankStack(true), prs: rankStack(true).prs.setBy(1, p => { ...p, stack: 2 }) }
    all {
      assert(not(stackRunValid(f, chainsOf(f), 2)) and sameStack(f, 1, 2) and not(stackMates(f, chainsOf(f), 1, 2))),
      assert(judge(f, 1).holders == Set(3)),
      assert(judge(f, 2).kind == "free"),
    }
  }

  // A head branch that two open pull requests carry is ambiguous: the code steps onto neither, so the chain
  // above it is broken, Not judged on its stack, and lends nothing. The model's head branches are distinct
  // and fixed, so only this test reaches the case.
  run stackAmbiguousBranchBreaksTheChainTest = {
    val f = { ...twoLayerFacts, prs: twoLayerFacts.prs.setBy(3, p => { ...p, status: "open", headRef: "p1" }) }
    all {
      assert(layerOn(f, "p1") == 0 and chainOf(f, 2).broken),
      assert(judge(f, 2) == verdict(2, "not-judged", Set(), Set("stack"))),
      assert(lendersOf(f, chainsOf(f), 1) == Set()),
    }
  }

  // The queued member's one check stays successful even when the unqueued alias has a known conflict.
  // Its conflict holder remains visible. Once the queued member leaves, that conflict still holds the alias. 3 is a
  // pull request of 2's issue, so only the queued 4 at head 2 holds it (queueReadClearsLostDepartureTest).
  pure val queuedConflictAliasFacts: Facts = { ...oneIssueFacts, prs: oneIssueFacts.prs
    .setBy(1, p => { ...p, approvals: Set(1) })
    .setBy(4, p => { ...p, head: 2, factsHead: 2, checksHead: 2, queued: true }) }
  action queuedConflictAliasInit = all { state' = startState(queuedConflictAliasFacts, List(4)) }
  run queuedConflictAliasPreservesSuccessAndHoldTest = queuedConflictAliasInit.then(evaluate)
    .then(inspect(and {
      current(state, 2), state.posted.get(2).verdict.passes,
      state.posted.get(2).verdict.members.get(4).kind == "queued",
      state.posted.get(2).verdict.members.get(2) == verdict(2, "held", Set(1), Set()),
    }))
    .then(removeByPerson(4, true)).then(evaluate)
    .then(inspect(and {
      current(state, 2), state.queue == List(), not(state.posted.get(2).verdict.passes),
      state.posted.get(2).verdict.members.get(2).holders == Set(1),
      not(admissible(2)),
    }))
  // An unread conflict-holder readiness remains Not judged/state on the unqueued alias, not Free.
  run queuedNotJudgedAliasPreservesSuccessAndDiagnosticTest = queuedConflictAliasInit
    .then(failedRead(1, "checks", 1)).then(evaluate)
    .then(inspect(and {
      current(state, 2), state.posted.get(2).verdict.passes,
      state.posted.get(2).verdict.members.get(4).kind == "queued",
      state.posted.get(2).verdict.members.get(2) == verdict(2, "not-judged", Set(), Set("state")),
    }))
  // Control for the strong property: the exact same held alias cannot make a known queued stay's check fail.
  // Fault injection changes only the posted conclusion, not the inputs or member diagnostics the property reads.
  pure def queuedStayConclusion(f: Facts, h: int, v: HeadVerdict): bool = queuedAt(f, h) implies v.passes
  action failQueuedConclusion = all {
    assert(queuedStayConclusion(state.facts, 2, state.posted.get(2).verdict)),
    state' = { ...state, posted: state.posted.setBy(2, p => { ...p, verdict: { ...p.verdict, passes: false } }) },
  }
  run queuedSharedConclusionPropertyControlTest = queuedConflictAliasInit
    .then(evaluate).then(failQueuedConclusion)
    .then(inspect(and {
      current(state, 2), state.posted.get(2).verdict.members.get(4).kind == "queued",
      state.posted.get(2).verdict.members.get(2).holders == Set(1), not(state.posted.get(2).verdict.passes),
      not(queuedStayConclusion(state.facts, 2, state.posted.get(2).verdict)),
    }))


  // ## Work already in the queue holds at any rank
  //
  // The window's spec, R25: a request whose head conflicts with an entry already in the merge queue waits,
  // whatever that entry's rank, until the entry leaves the queue, and the verdict names the entry as the holder.
  // The conflict is the one the worker answers for R3, asked of the entry's head. The layers of one stack, a
  // request at the same head, and a stack mate of another request at the head still hold nothing.

  // 2 (P1 board U, project A) is queued; 3, a pull request of 2's issue (equal rank), is ready and its change
  // conflicts with 2's head.
  // 4 (P1 board a, lower than 2) conflicts with 2's head too; 1 is approved only at an older head.
  pure val queueAheadFacts: Facts = { ...oneIssueFacts, prs: oneIssueFacts.prs.setBy(2, p => { ...p, queued: true }) }
  run queuedEntryHoldsAtAnyRankTest = {
    val f = queueAheadFacts
    // 4 ranks below 2 and 3 ranks equal to it: only the queue place makes 2 hold 3.
    val lower = { ...initialFacts, conflicts: Set((2, 4)), prs: initialFacts.prs.setBy(4, p => { ...p, queued: true }) }
    val unreadRank = { ...f, prs: f.prs.setBy(2, p => { ...p, rank: { ...p.rank, known: false, unread: "rank" } }) }
    all {
      assert(compareRank(f.prs.get(3).rank, f.prs.get(2).rank) == 0 and ready(f.prs.get(3))),
      assert(judge(f, 3) == verdict(3, "held", Set(2), Set())),
      assert(judge(f, 4) == verdict(4, "held", Set(2), Set())),
      assert(not(evaluateHead(f, 3).passes)),
      // A queued entry of lower rank holds a ready request of higher rank.
      assert(compareRank(lower.prs.get(2).rank, lower.prs.get(4).rank) == -1),
      assert(judge(lower, 2) == verdict(2, "held", Set(4), Set())),
      // An entry whose rank was not read still holds by its queue place.
      assert(judge(unreadRank, 3) == verdict(3, "held", Set(2), Set())),
      // No conflict with the entry's head: free. A queued request is not held by another queued entry.
      assert(judge({ ...f, conflicts: Set() }, 3) == verdict(3, "free", Set(), Set())),
      assert(judge({ ...f, prs: f.prs.setBy(3, p => { ...p, queued: true }) }, 3).kind == "queued"),
      // Once the entry leaves the queue, the rank rule alone decides: equal rank holds nothing.
      assert(judge(oneIssueFacts, 3) == verdict(3, "free", Set(), Set())),
    }
  }

  // The stack and shared-head exceptions of R7 stay: a queued lower layer holds nothing of the run above it, and a
  // queued request at the same head holds nothing of its alias. A shared head whose top ready request conflicts
  // with a lower-ranked queued entry is held for every unqueued member.
  run queuedEntryKeepsTheStackAndHeadExceptionsTest = {
    val lowerQueued = { ...twoLayerFacts, conflicts: tuples(HEADS, HEADS).filter(e => e._1 != e._2),
      prs: twoLayerFacts.prs.setBy(1, p => { ...p, queued: true }) }
    val alias = { ...initialFacts, conflicts: Set((2, 4)), prs: initialFacts.prs
      .setBy(4, p => { ...p, head: 2, factsHead: 2, checksHead: 2, queued: true }) }
    // 1 and 3 share head 1 and are both ready; 1 ranks top (board B); 4 (board a) is queued and head 1 conflicts
    // with it.
    val shared = { ...initialFacts, conflicts: Set((1, 4)), prs: initialFacts.prs
      .setBy(1, p => { ...p, approvals: Set(1) })
      .setBy(3, p => { ...p, head: 1, factsHead: 1, checksHead: 1, approvals: Set(1) })
      .setBy(4, p => { ...p, queued: true }) }
    val v = evaluateHead(shared, 1)
    all {
      assert(judge(lowerQueued, 2) == verdict(2, "free", Set(), Set())),
      assert(judge(alias, 2) == verdict(2, "free", Set(), Set())),
      assert(topsAt(shared, 1) == Set(1)),
      assert(v.members.get(1) == verdict(1, "held", Set(4), Set())),
      assert(v.members.get(3) == verdict(3, "held", Set(4), Set())),
      assert(not(v.passes)),
    }
  }

  // The hold lasts for the entry's stay: 2 enters, the next pass holds 3 for it, and once 2 lands the pass frees 3.
  // The landing is delivered and keeps the initial conflict answers, so the test takes no nondeterministic choice.
  action landTheFirstGroup = all {
    state' = landing(state, front(state.groups.nth(0).members, MERGE_LIMIT), initialFacts.conflicts, true),
  }
  run queuedEntryHoldsForItsStayTest = init
    .then(enter(2, true))
    .then(evaluate)
    .then(inspect(and {
      current(state, 3), state.posted.get(3).verdict.members.get(3) == verdict(3, "held", Set(2), Set()),
      not(admissible(3)), queuedConflictNeverFree, holdersHigher, highestNeverHeld,
    }))
    .then(build)
    .then(groupResult(0, "passed"))
    .then(landTheFirstGroup)
    .then(evaluate)
    .then(inspect(and {
      state.facts.prs.get(2).status == "landed", not(state.facts.prs.get(2).queued),
      current(state, 3), state.posted.get(3).verdict.members.get(3) == verdict(3, "free", Set(), Set()),
    }))

  // The properties read R25's exception: a ready top request held by a lower-ranked queued entry meets
  // holdersHigher, highestNeverHeld and queuedConflictNeverFree, though its holder ranks below it.
  action lowerQueuedInit = all {
    state' = startState({ ...initialFacts, conflicts: Set((2, 4)), prs: initialFacts.prs.setBy(4, p => { ...p, queued: true }) }, List(4)),
  }
  run queuedHolderMeetsTheHolderPropertiesTest = lowerQueuedInit
    .then(evaluate)
    .then(inspect(and {
      current(state, 2), state.posted.get(2).verdict.members.get(2) == verdict(2, "held", Set(4), Set()),
      top(2), not(rankedAbove(ctxOf(state.facts), 4, 2)),
      holdersReady, holdersHigher, holdersConflict, highestNeverHeld, stackNeverHoldsItself, queuedConflictNeverFree,
    }))

  // The planted fault no-queue-hold, the rule before R25: the pass frees 3, whose head conflicts with the queued
  // entry 2 of equal rank (3 is a pull request of 2's issue), so 3 could enter; queuedConflictNeverFree refuses it.
  run queueHoldFaultTest = oneIssueInit
    .then(enter(2, true))
    .then(evaluateWith({ ...SOUND, noQueueHold: true }))
    .then(inspect(and {
      current(state, 3), state.posted.get(3).verdict.members.get(3) == verdict(3, "free", Set(), Set()),
      admissible(3), not(queuedConflictNeverFree),
    }))

  // The queued-stay scope of queuedConflictNeverFree: 1 is queued at head 1 and is its top, 3 is its unqueued alias,
  // and 2 is queued too, with head 1 conflicting with 2's head. Head 1's check stays successful for 1's stay, and 3
  // shows the queued top's diagnostic, free, which gives no new success. Without its queued member the same head is
  // held by the queued entry 2.
  run queuedAliasAtAConflictingHeadTest = {
    val f = { ...initialFacts, conflicts: Set((1, 2)), prs: initialFacts.prs
      .setBy(1, p => { ...p, queued: true })
      .setBy(2, p => { ...p, queued: true })
      .setBy(3, p => { ...p, head: 1, factsHead: 1, checksHead: 1 }) }
    val v = evaluateHead(f, 1)
    val w = evaluateHead({ ...f, prs: f.prs.setBy(1, p => { ...p, queued: false, approvals: Set(1) }) }, 1)
    all {
      assert(topsAt(f, 1) == Set(1)),
      assert(v.members.get(1).kind == "queued" and v.members.get(3).kind == "free" and v.passes),
      assert(w.members.get(1) == verdict(1, "held", Set(2), Set()) and w.members.get(3).holders == Set(2) and not(w.passes)),
    }
  }

  // ## Queue reads
  //
  // A delivered `enqueued` or `dequeued` envelope schedules an authoritative read of GitHub's whole queue
  // (the window plan, "T3 final-review corrections"). When that read succeeds,
  // Dispatch's queue membership is GitHub's, and no other fact a lost event left out comes with it.

  // The saved race: request 1 enters and its `enqueued` event is lost, then request 2 enters on its stale Free
  // post. Entry happens before the refresh, so the race stands; the refresh that 2's queue move wakes reads GitHub's
  // whole queue, 1 and 2.
  run acceptedRaceQueueReadTest = init
    .then(enter(1, false))
    .then(inspect(and {
      state.facts.prs.get(1).queued, not(state.recorded.prs.get(1).queued), not(state.raceEntry),
      state.counts.get("lost") == 1, state.posted.get(2).verdict.passes, not(current(state, 2)),
      not(evaluateHead(state.facts, 2).passes), admissible(2),
    }))
    .then(enter(2, true))
    .then(inspect(and {
      state.raceEntry, not(state.badEntry), state.queue == List(1, 2),
      state.counts.get("lost") == 1, state.recorded == state.facts, state.pending == PRS,
      PRS.forall(n => state.recorded.prs.get(n).queued == state.facts.prs.get(n).queued),
    }))
    .then(evaluate)
    .then(inspect(and {
      current(state, 2), state.posted.get(2).verdict.members.get(2).kind == "queued",
      state.posted.get(2).verdict.passes, state.raceEntry, not(state.badEntry),
    }))
  // A dequeue reads the whole queue too: 2 enters, 1 enters with its event lost, and a person removes 2.
  run dequeueReadsTheWholeQueueTest = init
    .then(enter(2, true))
    .then(enter(1, false))
    .then(removeByPerson(2, true))
    .then(inspect(and {
      state.queue == List(1), state.recorded.prs.get(1).queued, not(state.recorded.prs.get(2).queued),
    }))
  // The queue read carries no other fact: a lost approval stays out of Dispatch's records after a delivered entry.
  run queueReadCarriesNoOtherFactTest = init
    .then(approve(1, false))
    .then(enter(2, true))
    .then(inspect(and {
      state.recorded.prs.get(2).queued, state.facts.prs.get(1).approvals.contains(1),
      not(state.recorded.prs.get(1).approvals.contains(1)),
    }))
  // A whole-queue read clears obsolete positives as well as filling missed enqueues. Losing a departure is
  // an old recorded snapshot, not an explicitly refused queue read; the latter is outside this model's schema.
  // The entrant is 1, ready at board place B with no conflict with head 2: the start's post holds 3 for the queued 4 (R25).
  run queueReadClearsLostDepartureTest = queuedConflictAliasInit
    .then(removeByPerson(4, false))
    .then(inspect(and {
      not(state.facts.prs.get(4).queued), state.recorded.prs.get(4).queued,
      state.posted.get(3).verdict.members.get(3).holders == Set(4), not(admissible(3)),
    }))
    .then(enter(1, true))
    .then(inspect(and {
      state.queue == List(1), not(state.recorded.prs.get(4).queued), state.recorded.prs.get(1).queued,
      PRS.forall(n => state.recorded.prs.get(n).queued == state.facts.prs.get(n).queued),
    }))

  // ## F1: a freed alias above a queued member must not escape queuedConflictNeverFree
  //
  // The window's spec, R25 and R3: a request whose head conflicts with a queued entry is never free while that
  // entry stays queued. When an unqueued alias is the only top at a head that also carries a queued member, and
  // that head conflicts with another queued entry, the sound evaluator holds the alias and the head still passes
  // for the queued member's stay. An evaluator fault that frees the alias there breaks spec R3, and
  // queuedConflictNeverFree must catch it. The queued-stay exemption is per member, only where the member's judged
  // top is itself queued (judgedFor .. inQueue), the one case production frees; a head-wide exemption that skips
  // every member wherever any request at the head is queued reads no member's kind and misses this fault.
  run queuedTopAliasAboveQueuedConflictCaughtTest = {
    // 1 (board B, top) and 3 (board U) share head 1; 3 is queued and 1 is its unqueued top alias; 2 is queued at head 2, and
    // head 1 conflicts with it.
    val f = { ...initialFacts, conflicts: Set((1, 2)), prs: initialFacts.prs
      .setBy(1, p => { ...p, approvals: Set(1) })
      .setBy(2, p => { ...p, queued: true })
      .setBy(3, p => { ...p, head: 1, factsHead: 1, checksHead: 1, queued: true }) }
    val cx = ctxOf(f)
    val v = evaluateHead(f, 1)
    // The fault frees the unqueued top alias 1, whose judged top (itself) is not queued.
    val vFreesTheAlias = { ...v, members: v.members.set(1, { ...v.members.get(1), kind: "free", holders: Set() }) }
    all {
      assert(topsAt(f, 1) == Set(1)),
      // The sound verdict already holds the top alias by the queued entry 2, and the head passes for 3's stay.
      assert(v.members.get(1) == verdict(1, "held", Set(2), Set())),
      assert(v.members.get(3).kind == "queued" and v.passes),
      // The sound verdict is accepted; the fault that frees the alias is caught.
      assert(queuedConflictFreeIn(f, cx, 1, v)),
      assert(not(queuedConflictFreeIn(f, cx, 1, vFreesTheAlias))),
    }
  }

  // ## F2: a queued entry whose trunk is unread is asked at any rank, as the R25 code does
  //
  // The window's spec, R25 and R8: an entry already in the merge queue holds a conflicting request at any rank for
  // its stay, even when its own trunk read failed; the request is then Not judged on the entry's state, never Free
  // (a failed read gives no new success, R8). byRank is countsAgainst, computed once: a queued-only question (asked
  // for the queue place, not by rank) reports only the entry's unread state, while a by-rank question also reports
  // the unread ranks, as the R25 code does.
  run queuedUnreadTrunkAskedAtAnyRankTest = {
    // 2 is a queued entry whose stack read failed and whose base is another branch, so its trunk is unread; it is
    // ready by its queue place and conflicts with 3 (the initial edge (3, 2)). 3, a pull request of 2's issue, ranks
    // equal to 2, so 2 is asked only for its queue place, not by rank.
    val queuedOnly = { ...oneIssueFacts, prs: oneIssueFacts.prs
      .setBy(2, p => { ...p, queued: true, stackKnown: false, baseRef: "p1" }) }
    // The same entry with its rank read as failed too: now the question is by rank, and the unread rank joins the
    // unread state.
    val byRank = { ...queuedOnly, prs: queuedOnly.prs
      .setBy(2, p => { ...p, rank: { ...p.rank, known: false, unread: "rank" } }) }
    all {
      assert(compareRank(queuedOnly.prs.get(2).rank, queuedOnly.prs.get(3).rank) == 0),
      assert(inQueue(queuedOnly, 2) and not(holds(queuedOnly.prs.get(2))) and unreadHolder(queuedOnly.prs.get(2))),
      assert(queuedOnly.conflicts.contains((3, 2))),
      // Queued-only question: Not judged on the entry's state alone, with no unread rank.
      assert(judge(queuedOnly, 3) == verdict(3, "not-judged", Set(), Set("state"))),
      // By-rank question: the unread rank joins the unread state.
      assert(judge(byRank, 3) == verdict(3, "not-judged", Set(), Set("rank", "state"))),
    }
  }

  // ## A subject whose own delivery rank is unread is Not judged, never Free (R8)
  //
  // The subject's unread delivery rank and readiness facts prevent a fresh success.
  // This remains true when no higher-ranked ready holder conflicts with its head.
  run subjectOwnUnreadRankNeverFreeTest = {
    // #2 is ready (approved at head 2, checks read) but its issue link read failed, so its rank is unknown. Its
    // change conflicts with #1 (edge (2, 1)), and #1 is approved only at an older head, so #1 is not a ready holder.
    val f = { ...initialFacts, prs: initialFacts.prs
      .setBy(2, p => { ...p, rank: { ...p.rank, known: false, unread: "issue" } }) }
    all {
      assert(ready(f.prs.get(2)) and not(f.prs.get(2).rank.known)),
      assert(f.conflicts.contains((2, 1)) and not(ready(f.prs.get(1)))),
      // The subject is Not judged on its own unread rank, not Free.
      assert(judge(f, 2) == verdict(2, "not-judged", Set(), Set("issue"))),
      // A readiness read failure is the subject's own uncertainty too: an unread checks fact with no conflict is
      // Not judged on "checks", as production adds readiness.Unread.
      assert(judge({ ...initialFacts, conflicts: Set(), prs: initialFacts.prs
        .setBy(2, p => { ...p, unread: Set("checks") }) }, 2) == verdict(2, "not-judged", Set(), Set("checks"))),
      // Control: with the rank read and no conflicting holder, the same subject is Free.
      assert(judge({ ...initialFacts, conflicts: Set() }, 2) == verdict(2, "free", Set(), Set())),
    }
  }

  // ## A member's own unread fact at a shared head keeps its own verdict (R8)
  //
  // A shared head is judged at its top ready request (R6), but a nonqueued member whose own stack, delivery rank
  // or readiness fact is unread keeps its own Not judged verdict, so the head's one check fails: a passing check
  // would let that member enter the queue too. The code keeps it so (window.go, judgeHead: `case w.queued(i),
  // own[k].subjectUnread`); the Go replay found the model's head verdict free there (README, "A member's own
  // unread fact at a shared head, found by the Go replay").
  run sharedHeadMemberOwnUnreadChecksTest = {
    // #3 is approved at head 2, which it shares with #2, and the read of its checks failed, so it is not ready and
    // its readiness names `checks`. #2, ready at head 2, is the head's top, and nothing holds it.
    val f = { ...initialFacts, prs: initialFacts.prs
      .setBy(3, p => { ...p, head: 2, factsHead: 2, checksHead: 2, approvals: Set(2), unread: Set("checks") }) }
    val read = { ...f, prs: f.prs.setBy(3, p => { ...p, unread: Set() }) }
    val v = evaluateHead(f, 2)
    all {
      assert(topsAt(f, 2) == Set(2) and readiness(f.prs.get(3)) == { ready: false, unread: "checks" }),
      assert(v.members.get(2) == verdict(2, "free", Set(), Set())),
      // #3 is Not judged on its own checks, and the head fails.
      assert(v.members.get(3) == verdict(3, "not-judged", Set(), Set("checks"))),
      assert(not(v.passes)),
      // Control: with its checks read, #3 is ready and free, and the head passes.
      assert(evaluateHead(read, 2).members.get(3) == verdict(3, "free", Set(), Set())),
      assert(evaluateHead(read, 2).passes),
    }
  }
  run sharedHeadMemberOwnUnreadRankTest = {
    // #4 shares head 2 with #2. It is approved only at the older head 5, so it is not ready and nothing its
    // readiness needs is unread, and the read of its issue link failed, so its own delivery rank is unread.
    val f = { ...initialFacts, prs: initialFacts.prs
      .setBy(4, p => { ...p, head: 2, factsHead: 2, checksHead: 2, rank: { ...p.rank, known: false, unread: "issue" } }) }
    val read = { ...f, prs: f.prs.setBy(4, p => { ...p, rank: initialFacts.prs.get(4).rank }) }
    val v = evaluateHead(f, 2)
    all {
      assert(topsAt(f, 2) == Set(2) and readiness(f.prs.get(4)) == { ready: false, unread: "" }),
      assert(v.members.get(2) == verdict(2, "free", Set(), Set())),
      // #4 is Not judged on its own issue link, and the head fails.
      assert(v.members.get(4) == verdict(4, "not-judged", Set(), Set("issue"))),
      assert(not(v.passes)),
      // Control: with its rank read, #4 shows its top #2's verdict, and the head passes (R6).
      assert(evaluateHead(read, 2).members.get(4) == verdict(4, "free", Set(), Set())),
      assert(evaluateHead(read, 2).passes),
    }
  }

  // R8 keeps unread member #2's own verdict at shared head 2: holder #3 ranks above #2, but not above queued top #1.
  // Take the nine actions without replacing their nondet choices.
  // The holder properties must judge #2 at its own ranks.
  // mainMoves picks its conflict answer: assert the held/queued state only for its all-distinct-pairs answer,
  // identified by (2, 3), but assert the three properties for every answer.
  run unreadMemberJudgedAtOwnRankTest = init
    .then(push(1, true, false, 2, true))
    .then(approve(1, true))
    .then(checks(1, false, true))
    .then(evaluate)
    .then(enter(1, true))
    .then(mainMoves(true))
    .then(changeRank(3, 1, "B"))
    .then(failedRead(2, "reviews", 3))
    .then(evaluate)
    .then(inspect(state.facts.conflicts.contains((2, 3)) implies and {
      holdChecked(state, 2),
      state.posted.get(2).verdict.members.get(2).kind == "held",
      state.posted.get(2).verdict.members.get(2).holders == Set(3),
      state.posted.get(2).verdict.members.get(1).kind == "queued",
    }))
    .then(inspect(and { holdersHigher, holdersConflict, stackNeverHoldsItself }))

  // ## The queue cap (R26) and the one tail removal (R4)
  //
  // The window's spec, R26: the window lets a ready request into the queue only while the queue holds fewer entries
  // than the repository's cap, and it lets in the highest effective rank first. A repository with no cap keeps the
  // rule before R26, so every case above, at cap 0, keeps its meaning.

  // Nothing conflicts. 1 is queued when queuedOne holds, else closed; 2 is closed; 3 (P1 B U) and 4 (P0 A B) are ready,
  // and 4 ranks above 3 by board rank.
  pure def capFacts(cap: int, queuedOne: bool): Facts = { ...initialFacts,
    conflicts: Set(), queueCap: cap,
    prs: initialFacts.prs
      .setBy(1, p => if (queuedOne) { ...p, queued: true } else { ...p, status: "closed" })
      .setBy(2, p => { ...p, status: "closed" })
      .setBy(4, p => { ...p, approvals: Set(4), rank: { ...p.rank, priority: 0, boardRank: "B" } }) }
  pure def capWaits(n: int, qlen: int, cap: int, above: int): PullRequestVerdict =
    { ...verdict(n, "waits-for-cap", Set(), Set()), wait: { length: qlen, cap: cap, above: above } }

  // At the cap, every request that every other rule frees waits, naming the queue's length, its cap and how many wait
  // above it. Under the cap, with a place for each, each is freed; with no cap, the rule before R26.
  run capFullTest = {
    val full = capFacts(1, true)
    all {
      assert(queueLength(full) == 1),
      assert(evaluateHead(full, 4).members.get(4) == capWaits(4, 1, 1, 0)),
      assert(evaluateHead(full, 3).members.get(3) == capWaits(3, 1, 1, 1)),
      assert(not(evaluateHead(full, 3).passes) and not(evaluateHead(full, 4).passes)),
      assert(evaluateHead(full, 1).passes),
      assert(evaluateHead({ ...full, queueCap: 3 }, 3).members.get(3) == verdict(3, "free", Set(), Set())),
      assert(evaluateHead({ ...full, queueCap: 0 }, 3).members.get(3) == verdict(3, "free", Set(), Set())),
      assert(evaluateHead({ ...full, queueCap: 0 }, 4).passes),
    }
  }

  // Free places go to higher effective rank first, and ready requests before ones that are not ready.
  run capFreePlacesByRankTest = {
    val onePlace = capFacts(2, true)
    // 4, a pull request of 3's issue (P1 board `U`, project B), ranks equal to 3: no order of rank, so the lower number
    // takes the place.
    val tied = ofIssueOf(onePlace, 4, 3)
    // 4 at P1 board `B` in project A ranks above 3 at P1 board `U` in project B, in one board order across projects
    // (R1, version 37), so 4 takes the place though its number is higher.
    val across = { ...onePlace, prs: onePlace.prs.setBy(4, p => { ...p, rank: { ...p.rank, priority: 1, boardRank: "B" } }) }
    // 4 is approved only at an older head, so it is not ready: the ready 3 takes the place, whatever 4's rank.
    val unready = { ...onePlace, prs: onePlace.prs.setBy(4, p => { ...p, approvals: Set(5) }) }
    all {
      assert(evaluateHead(onePlace, 4).members.get(4) == verdict(4, "free", Set(), Set())),
      assert(evaluateHead(onePlace, 3).members.get(3) == capWaits(3, 1, 2, 0)),
      assert(evaluateHead(tied, 3).members.get(3) == verdict(3, "free", Set(), Set())),
      assert(evaluateHead(tied, 4).members.get(4) == capWaits(4, 1, 2, 0)),
      assert(evaluateHead(across, 4).members.get(4) == verdict(4, "free", Set(), Set())),
      assert(evaluateHead(across, 3).members.get(3) == capWaits(3, 1, 2, 0)),
      assert(evaluateHead(unready, 3).members.get(3) == verdict(3, "free", Set(), Set())),
      assert(evaluateHead(unready, 4).members.get(4) == capWaits(4, 1, 2, 0)),
    }
  }

  // Cap entry follows R1's total order, effective rank then own rank, and conflict holds the effective rank alone.
  // 3 (EXAMPLE-1, board a)
  // is an unfinished blocked_by prerequisite of 4 (ACME-3, board B), so the two have one effective rank. With one free
  // place, 4's higher own rank goes before 3's lower number.
  pure val capInheritedTieFacts: Facts = { ...capFacts(1, false), prs: capFacts(1, false).prs
    .setBy(3, p => { ...p, rank: { ...p.rank, boardRank: "a", blocks: Set("ACME-3") } }) }
  run capInheritedTieByOwnRankTest = {
    val f = capInheritedTieFacts
    val cx = ctxOf(f)
    all {
      assert(not(f.prs.get(3).rank.finished) and f.prs.get(3).rank.blocks == Set("ACME-3")),
      assert(cx.er.get(3) == cx.er.get(4)),
      assert(compareRank(f.prs.get(4).rank, f.prs.get(3).rank) == -1),
      assert(evaluateHead(f, 4).members.get(4) == verdict(4, "free", Set(), Set())),
      assert(evaluateHead(f, 3).members.get(3) == capWaits(3, 0, 1, 0)),
    }
  }
  // At one board place too, the own rank's creation time decides: ACME-3 was created before EXAMPLE-1.
  run capInheritedTieByOwnCreationTest = {
    val f = { ...capInheritedTieFacts, prs: capInheritedTieFacts.prs.setBy(3, p => {
      ...p, rank: { ...p.rank, boardRank: "B" },
    }) }
    all {
      assert(ctxOf(f).er.get(3) == ctxOf(f).er.get(4)),
      assert(f.prs.get(3).rank.boardRank == f.prs.get(4).rank.boardRank),
      assert(compareRank(f.prs.get(4).rank, f.prs.get(3).rank) == -1),
      assert(evaluateHead(f, 4).members.get(4) == verdict(4, "free", Set(), Set())),
      assert(evaluateHead(f, 3).members.get(3) == capWaits(3, 0, 1, 0)),
    }
  }
  // One effective rank holds nothing either way, whatever the own ranks: holds compare effective ranks alone.
  run capInheritedTieHoldsNothingTest = {
    val f = { ...capInheritedTieFacts, conflicts: Set((3, 4), (4, 3)), queueCap: 0 }
    all {
      assert(ctxOf(f).er.get(3) == ctxOf(f).er.get(4)),
      assert(judge(f, 3) == verdict(3, "free", Set(), Set())),
      assert(judge(f, 4) == verdict(4, "free", Set(), Set())),
    }
  }
  // A lower layer's head takes places at its ready upper layer's whole rank (#7693's window.lend), so own ranks come
  // from its sources. 1 (board a) is the lower layer of 2 (board U), an unfinished prerequisite of 4: heads 1, 2 and 4
  // have one effective rank, and the sources of heads 1 and 2 have own ranks a and U, below 4's B. 4 takes the one
  // place, though 1 and 2 have lower numbers.
  run capInheritedTieBeforeStackTest = {
    val f = stackOf({ ...capInheritedTieFacts, prs: capInheritedTieFacts.prs
      .setBy(1, p => { ...p, status: "open", approvals: Set(1), rank: rank(1, "A", "a") })
      .setBy(2, p => { ...p, status: "open", approvals: Set(2),
        rank: { ...rank(1, "A", "U"), blocks: Set("ACME-3") } })
      .setBy(3, p => { ...p, status: "closed" }) }, 1, 2, 1)
    all {
      assert(ctxOf(f).er.get(1) == ctxOf(f).er.get(4)),
      assert(ctxOf(f).er.get(2) == ctxOf(f).er.get(4)),
      assert(evaluateHead(f, 4).members.get(4) == verdict(4, "free", Set(), Set())),
      assert(evaluateHead(f, 1).members.get(1) == capWaits(1, 0, 1, 0)),
      assert(evaluateHead(f, 2).members.get(2) == capWaits(2, 0, 1, 1)),
    }
  }
  // A shared head takes its entry rank from ready members only, not an unready member's higher own rank.
  run capInheritedTieAtSharedHeadTest = {
    val f = { ...capInheritedTieFacts, prs: capInheritedTieFacts.prs.setBy(2, p => {
      ...p, status: "open", head: 3, factsHead: 3, checksHead: 3, approvals: Set(5), rank: rank(0, "A", "B"),
    }) }
    all {
      assert(subjectsAt(f, 3) == Set(2, 3) and not(ready(f.prs.get(2))) and ready(f.prs.get(3))),
      assert(compareRank(f.prs.get(2).rank, f.prs.get(4).rank) == -1),
      assert(capRanksAt(f, ctxOf(f), 3) == capRanksAt(f, ctxOf(f), 4)),
      assert(evaluateHead(f, 4).members.get(4) == verdict(4, "free", Set(), Set())),
      assert(evaluateHead(f, 3).members.get(2) == capWaits(2, 0, 1, 0)),
      assert(evaluateHead(f, 3).members.get(3) == capWaits(3, 0, 1, 0)),
    }
  }
  // capByRank states the same order apart from the cap's walk (capEntryOf, entryAbove): the pass frees 4 and holds 3
  // for the cap, and a post that frees 3 in 4's place, the lower number at one effective rank, breaks it.
  action capInheritedTieInit = all { state' = startState(capInheritedTieFacts, List()) }
  run capInheritedTieByRankPropertyTest = capInheritedTieInit
    .then(inspect(and {
      current(state, 3), current(state, 4), state.posted.get(4).verdict.passes, not(state.posted.get(3).verdict.passes),
      capRespected, capByRank,
    }))
    .then(all { state' = { ...state, posted: state.posted
      .set(3, postAt(state.facts, 3, { members: Map(3 -> verdict(3, "free", Set(), Set())), passes: true }))
      .set(4, postAt(state.facts, 4, { members: Map(4 -> capWaits(4, 0, 1, 0)), passes: false })) } })
    .then(inspect(and { current(state, 3), current(state, 4), capRespected, not(capByRank) }))
  // The window's code before #7693 reads no blocked_by fact and falls back to the number at one rank (queuecap.go,
  // capOrder and readyBefore). 3 (EXAMPLE-1) and 4 (ACME-3) are both P0 in project A at board place B, and 3 is still
  // 4's prerequisite. Under the code's rule and the two rules after it (code, oneOrder, ownBoard) they are one rank, so
  // 3, the lower number, takes the place; the rule that orders one board place by creation (ownRank) gives it to 4, as
  // the model does. So a replay counts that difference as a known failure of the tie at one board place (rankCause),
  // which the allowance closes on a base with the one board order (README, "The allowance closes itself").
  run capInheritedTieRankControlTest = {
    val f = { ...capInheritedTieFacts, prs: capInheritedTieFacts.prs.setBy(3, p => {
      ...p, rank: { ...p.rank, priority: 0, project: "A", boardRank: "B" },
    }) }
    val c = rankControlAt(f)
    all {
      assert(verdictsOf(f).get(4).members.get(4) == verdict(4, "free", Set(), Set())),
      assert(verdictsOf(f).get(3).members.get(3) == capWaits(3, 0, 1, 0)),
      assert(c.ownRank.get(3) == verdictsOf(f).get(3) and c.ownRank.get(4) == verdictsOf(f).get(4)),
      assert(Set(c.code, c.oneOrder, c.ownBoard).forall(v => and {
        v.get(3).members.get(3) == verdict(3, "free", Set(), Set()), v.get(4).members.get(4) == capWaits(4, 0, 1, 0),
      })),
    }
  }

  // Two places, two requests freed: they may enter in either order, and the cap still holds.
  action capTwoPlacesInit = all { state' = startState(capFacts(2, false), List()) }
  run capTwoPlacesEitherOrderTest = capTwoPlacesInit
    .then(inspect(and { state.posted.get(3).verdict.passes, state.posted.get(4).verdict.passes, capRespected, capByRank }))
    .then(enter(3, true))
    .then(enter(4, true))
    .then(inspect(state.queue == List(3, 4)))
  run capTwoPlacesOtherOrderTest = capTwoPlacesInit
    .then(enter(4, true))
    .then(evaluate)
    .then(inspect(and { current(state, 3), state.posted.get(3).verdict.passes, capRespected, capByRank }))
    .then(enter(3, true))
    .then(inspect(state.queue == List(4, 3)))

  // A stack's run takes a place for each of its layers. 2 (board B) is a ready layer on 1 (board V), which takes 2's
  // rank; 3 (board U) is ready, and 4 is closed. Nothing conflicts.
  pure def capStack(lowerApprovals: Set[int]): Facts = stackOf({ ...initialFacts,
    conflicts: Set(), queueCap: 1,
    prs: initialFacts.prs
      .setBy(1, p => { ...p, rank: rank(1, "A", "V"), approvals: lowerApprovals })
      .setBy(2, p => { ...p, rank: rank(0, "A", "B"), approvals: Set(2) })
      .setBy(3, p => { ...p, rank: rank(1, "B", "U"), approvals: Set(3) })
      .setBy(4, p => { ...p, status: "closed" }) }, 1, 2, 1)
  run capStackTest = {
    // The lower layer, ready at the upper layer's rank, takes the one place; the upper layer then finds none.
    val ready = capStack(Set(1))
    // The lower layer is approved only at an older head: not ready, but the ready run at board B it carries goes first, and
    // a run that needs more places than the cap takes them when it is first and the queue is empty.
    val unready = capStack(Set(5))
    // The lower layer has no approval, so it is no subject: the run cannot enter, and the upper layer waits for it.
    val unapproved = capStack(Set())
    all {
      assert(evaluateHead(ready, 1).members.get(1) == verdict(1, "free", Set(), Set())),
      assert(evaluateHead(ready, 2).members.get(2) == capWaits(2, 0, 1, 0)),
      assert(evaluateHead(ready, 3).members.get(3) == capWaits(3, 0, 1, 1)),
      assert(evaluateHead(unready, 2).members.get(2) == verdict(2, "free", Set(), Set())),
      assert(evaluateHead(unready, 1).members.get(1) == verdict(1, "free", Set(), Set())),
      assert(evaluateHead(unready, 3).members.get(3) == capWaits(3, 0, 1, 0)),
      assert(evaluateHead(unapproved, 2).members.get(2) == { ...verdict(2, "waits-for-layer", Set(), Set()), lowerLayer: 1 }),
      assert(evaluateHead(unapproved, 3).members.get(3) == verdict(3, "free", Set(), Set())),
    }
  }

  // A shared head takes a place for each request at it; a request at the head of a queued one takes a place first,
  // since that head's check stays a success.
  run capSharedHeadTest = {
    val shared = { ...capFacts(2, true), prs: capFacts(2, true).prs.setBy(3, p => { ...p, head: 4, factsHead: 4, checksHead: 4, approvals: Set(4) }) }
    val alias = { ...capFacts(2, true), prs: capFacts(2, true).prs.setBy(3, p => { ...p, head: 1, factsHead: 1, checksHead: 1, approvals: Set(1) }) }
    all {
      assert(subjectsAt(shared, 4) == Set(3, 4)),
      assert(evaluateHead(shared, 4).members.get(4) == capWaits(4, 1, 2, 0)),
      assert(evaluateHead(shared, 4).members.get(3) == capWaits(3, 1, 2, 0)),
      assert(evaluateHead({ ...shared, queueCap: 3 }, 4).passes),
      assert(evaluateHead(alias, 1).passes),
      assert(evaluateHead(alias, 4).members.get(4) == capWaits(4, 1, 2, 0)),
    }
  }

  // The two cap properties fail on the rule before R26, the planted fault no-cap, and hold under the cap.
  action capFullInit = all { state' = startState(capFacts(1, true), List(1)) }
  run capRespectedTest = capFullInit
    .then(evaluate)
    .then(inspect(and { current(state, 3), capRespected, capByRank, not(admissible(3)), not(admissible(4)) }))
  run capBypassFaultTest = capFullInit
    .then(evaluateWith({ ...SOUND, noCap: true }))
    .then(inspect(and { current(state, 3), state.posted.get(3).verdict.members.get(3).kind == "free", admissible(3), not(capRespected) }))
  action capRankInit = all { state' = startState(capFacts(2, true), List(1)) }
  run capByRankTest = capRankInit
    .then(evaluate)
    .then(inspect(and {
      current(state, 4), state.posted.get(4).verdict.passes, not(state.posted.get(3).verdict.passes),
      capRespected, capByRank, admissible(4), not(admissible(3)),
    }))
  run capLowestFirstFaultTest = capRankInit
    .then(evaluateWith({ ...SOUND, capLowestFirst: true }))
    .then(inspect(and {
      current(state, 3), state.posted.get(3).verdict.members.get(3) == verdict(3, "free", Set(), Set()),
      state.posted.get(4).verdict.members.get(4) == capWaits(4, 1, 2, 0), capRespected, not(capByRank),
    }))
  // capRespected reads whether a head's check passes (R26: no window step lets a request in at the cap). 2 enters
  // under a cap of 1; 3 moves to 1's head, and 1's rank read fails, so the cap does not judge head 1: 3 is Free on
  // every other rule, but 1 is Not judged on its own rank, so the head's one check fails and lets no one in.
  run capRespectedReadsThePassTest = init
    .then(configureCap(1))
    .then(evaluate)
    .then(enter(2, true))
    .then(push(3, true, false, 1, true))
    .then(reconcile)
    .then(failedRead(1, "rank", 2))
    .then(evaluate)
    .then(inspect(and {
      current(state, 1), not(givesWay(state.facts)), queueLength(state.facts) == 1, state.facts.queueCap == 1,
      state.posted.get(1).verdict.members.get(3).kind == "free",
      state.posted.get(1).verdict.members.get(1).kind == "not-judged",
      not(state.posted.get(1).verdict.passes), capRespected,
    }))
  // R26 (README, "The queue cap and the read gap"): a layer whose run waits for a
  // lower layer that is not freed is not freed by every other rule, since its run cannot land (root R7), so it takes
  // no place and counts above no one. 1 (board B) is approved and stacked on 4, whose approval is dismissed; 3 (board U),
  // a pull request of 2's issue, is ready, and the cap of 1 has one free place: 1 waits for its layer 4, and 3 takes the
  // place.
  run capBlockedLayerCountsAboveNoOneTest = oneIssueInit
    .then(approve(1, true))
    .then(dismiss(4, true))
    .then(restack(1, "p4", 1, true))
    .then(configureCap(1))
    .then(evaluate)
    .then(inspect(and {
      current(state, 1), current(state, 3), not(givesWay(state.facts)),
      state.posted.get(1).verdict.members.get(1).kind == "waits-for-layer",
      state.posted.get(3).verdict.members.get(3).kind == "free",
      capRespected, capByRank,
    }))
  // (b): places go by effective rank, then the earliest ready, then the number, and the first head that does not fit
  // stops every head after it (queuecap.go, capOrder and admit), so a head of two requests is never passed by a head
  // of one of equal rank. 1 is queued under a cap of 2, so one place is free; 2 and 4 share head 2 and tie with 3, a
  // pull request of 2's issue (P1 at board place U): head 2 needs two places and stops, and 3 waits behind it, naming
  // the two above.
  pure val capTieFacts: Facts = { ...oneIssueFacts,
    conflicts: Set(), queueCap: 2,
    prs: oneIssueFacts.prs
      .setBy(1, p => { ...p, queued: true })
      .setBy(4, p => { ...p, head: 2, factsHead: 2, checksHead: 2, approvals: Set(2) }) }
  run capTieStopsEqualRanksTest = all { state' = startState(capTieFacts, List(1)) }
    .then(inspect(and {
      subjectsAt(state.facts, 2) == Set(2, 4),
      not(ranksAbove(RANK_RULE, capRanksAt(state.facts, ctxOf(state.facts), 2), capRanksAt(state.facts, ctxOf(state.facts), 3))),
      not(ranksAbove(RANK_RULE, capRanksAt(state.facts, ctxOf(state.facts), 3), capRanksAt(state.facts, ctxOf(state.facts), 2))),
      state.posted.get(2).verdict.members.get(2) == capWaits(2, 1, 2, 0),
      state.posted.get(2).verdict.members.get(4) == capWaits(4, 1, 2, 0),
      state.posted.get(3).verdict.members.get(3) == capWaits(3, 1, 2, 2),
      capRespected, capByRank,
    }))
    // A post that let 3 pass head 2, ahead of it in that order, breaks capByRank.
    .then(all { state' = { ...state, posted: state.posted.set(3,
      postAt(state.facts, 3, { members: Map(3 -> verdict(3, "free", Set(), Set())), passes: true })) } })
    .then(inspect(and { current(state, 3), not(capByRank) }))

  // R4: the one removal of the queue's tail when the cap first applies. 1, 2 and 3 are queued, GitHub builds a group
  // of 1, and 4 is ready outside; nothing conflicts. Only the entries behind the group GitHub builds leave.
  pure val tailFacts: Facts = { ...initialFacts, conflicts: Set(), prs: initialFacts.prs
    .setBy(1, p => { ...p, queued: true }).setBy(2, p => { ...p, queued: true }).setBy(3, p => { ...p, queued: true })
    .setBy(4, p => { ...p, approvals: Set(4) }) }
  action tailInit = all {
    state' = { ...startState(tailFacts, List(1, 2, 3)), groups: List({ members: List(1), result: "building" }) },
  }
  run tailRemovalTest = tailInit
    .then(inspect(and { not(state.tailPending), not(tailRemovalAllowed(state)) }))
    .then(configureCap(1))
    .then(inspect(and { state.tailPending, tailRemovalAllowed(state), tailBehindBuilds(state) == Set(2, 3) }))
    .then(removeTail)
    .then(inspect(and {
      state.queue == List(1), state.groups == List({ members: List(1), result: "building" }),
      state.lastExit == { members: Set(2, 3), cause: "window-tail", actor: "window" }, not(state.tailPending),
      not(state.facts.prs.get(2).queued), not(state.recorded.prs.get(3).queued), windowNeverDequeues,
      not(tailRemovalAllowed(state)),
    }))
    .then(evaluate)
    .then(inspect(and {
      state.queue == List(1), windowNeverDequeues, capRespected, capByRank,
      // The entries that left wait outside by rank: the queue is at its cap, so each waits for it.
      state.posted.get(2).verdict.members.get(2).kind == "waits-for-cap",
      state.posted.get(3).verdict.members.get(3).kind == "waits-for-cap",
      state.posted.get(4).verdict.members.get(4).kind == "waits-for-cap",
    }))
  // With no group built, every entry leaves; and the removal checks the members on the step, not the exit label, and
  // only while the cap first applies.
  run tailRemovalMembersTest = {
    val pre = { ...startState({ ...tailFacts, queueCap: 1 }, List(1, 2, 3)),
      groups: List({ members: List(1), result: "building" }), tailPending: true }
    val unbuilt = { ...pre, groups: List() }
    val dropOnly3 = { ...pre, queue: List(1, 2) }
    val dropTail = { ...pre, queue: List(1) }
    all {
      assert(tailBehindBuilds(unbuilt) == Set(1, 2, 3)),
      assert(windowExitAllowed(pre, dropTail, true)),
      assert(not(windowExitAllowed(pre, dropOnly3, true))),
      assert(not(windowExitAllowed(pre, dropTail, false))),
      assert(not(windowExitAllowed({ ...pre, tailPending: false }, dropTail, true))),
      assert(windowExitAllowed(pre, pre, false)),
    }
  }
  // No other window step removes a queued entry, the evaluator's included, even on the pass after the cap applies;
  // and nothing leaves during a give-way, or when the reads come back after one (R8).
  run noExtraTailRemovalTest = tailInit
    .then(configureCap(1))
    .then(evaluateWith({ ...SOUND, dequeue: true }))
    .then(inspect(not(windowNeverDequeues)))
  run noTailRemovalDuringGiveWayTest = tailInit
    .then(configureCap(1))
    .then(readGap)
    .then(readGap)
    .then(inspect(and { givesWay(state.facts), not(state.tailPending), not(tailRemovalAllowed(state)) }))
    .then(evaluate)
    .then(inspect(and { state.queue == List(1, 2, 3), windowNeverDequeues, giveWayOnlyPastReadGap }))
    .then(reconcile)
    .then(evaluate)
    .then(inspect(and {
      not(givesWay(state.facts)), state.queue == List(1, 2, 3), windowNeverDequeues, not(tailRemovalAllowed(state)),
      not(windowExitAllowed(state, { ...state, queue: List(1) }, true)),
    }))
  // The removal runs only while the cap first applies: an entry after the cap was set ends that, so entries admitted
  // under the cap never leave by it (R26). 3, a pull request of 2's issue, and then 2 enter under a cap of 2.
  run noTailRemovalAfterEntryTest = oneIssueInit
    .then(configureCap(2))
    .then(evaluate)
    .then(enter(3, true))
    .then(evaluate)
    .then(enter(2, true))
    .then(inspect(and { state.queue == List(3, 2), entryRespectsCurrent, not(tailRemovalAllowed(state)) }))
  // A give-way ends it too: when the reads come back, the window removes no queued entry (R8), here 4, which entered
  // during the give-way, or 2 and 3, which the cap first applying would have taken out.
  run noTailRemovalAfterGiveWayTest = tailInit
    .then(configureCap(1))
    .then(readGap)
    .then(readGap)
    .then(evaluate)
    .then(inspect(state.posted.get(4).verdict.passes))
    .then(enter(4, true))
    .then(reconcile)
    .then(inspect(and { state.queue == List(1, 2, 3, 4), not(tailRemovalAllowed(state)) }))

  run optionalCapKeepsOtherHoldsTest = {
    val full = { ...capFacts(1, true), windowRequired: false }
    val conflict = { ...full, conflicts: Set((4, 1)) }
    val unread = { ...full, prs: full.prs.setBy(4, p => { ...p, rank: { ...p.rank, known: false, unread: "rank" } }) }
    all {
      assert(enforcedCap(full) == 0 and queueLength(full) == full.queueCap),
      assert(evaluateHead(full, 3).passes and evaluateHead(full, 4).passes),
      assert(evaluateHead(conflict, 4).members.get(4) == verdict(4, "held", Set(1), Set())),
      assert(evaluateHead(unread, 4).members.get(4).kind == "not-judged"),
      assert(evaluateHead({ ...initialFacts, queueCap: 1, windowRequired: false }, 4).members.get(4).holders == Set(2)),
    }
  }
  action optionalCapInit = all { state' = startState({ ...capFacts(1, true), windowRequired: false }, List(1)) }
  run optionalCapApplicabilityTest = optionalCapInit
    .then(evaluate)
    .then(inspect(and { current(state, 4), state.posted.get(4).verdict.passes, capApplicability, capRespected, capByRank }))
  run capWhileOptionalFaultTest = optionalCapInit
    .then(evaluateWith({ ...SOUND, capWhileOptional: true }))
    .then(inspect(and { current(state, 4), postsKind(state, 4, "waits-for-cap"), not(capApplicability) }))
  // The property observes a forged optional cap verdict and queue effect without enabling a fault.
  run capApplicabilityReadsPostsTest = optionalCapInit
    .then(all { state' = { ...state, posted: state.posted.set(4,
      postAt(state.facts, 4, { members: Map(4 -> capWaits(4, 1, 1, 0)), passes: false })) } })
    .then(inspect(not(capApplicability)))
  run capApplicabilityReadsQueueEffectsTest = optionalCapInit
    .then(all {
      val pre = { ...state, tailPending: true, capStarted: true }
      state' = watched(pre, { ...pre, queue: List() }, true),
    })
    .then(inspect(not(capApplicability)))
  action optionalTailInit = all {
    state' = { ...startState({ ...tailFacts, windowRequired: false }, List(1, 2, 3)),
      groups: List({ members: List(1), result: "building" }) },
  }
  run optionalTailRemovalRefusedTest = {
    val pre = { ...startState({ ...tailFacts, queueCap: 1, windowRequired: false }, List(1, 2, 3)),
      groups: List({ members: List(1), result: "building" }), tailPending: true, capStarted: true }
    all {
      assert(not(tailRemovalAllowed(pre))),
      assert(not(windowExitAllowed(pre, { ...pre, queue: List(1) }, true))),
    }
  }
  run firstEnforcementOpensTailTest = optionalTailInit
    .then(configureCap(1))
    .then(evaluate)
    .then(inspect(and { not(state.capStarted), not(state.tailPending), not(tailRemovalAllowed(state)),
      state.queue == List(1, 2, 3), state.posted.get(4).verdict.passes, capApplicability }))
    .then(changeWindowRequired(true))
    .then(evaluate)
    .then(inspect(and { state.capStarted, state.tailPending, tailRemovalAllowed(state),
      postsKind(state, 4, "waits-for-cap"), capRespected, capByRank }))
    .then(removeTail)
    .then(changeWindowRequired(false))
    .then(evaluate)
    .then(inspect(and { state.queue == List(1), not(tailRemovalAllowed(state)), state.posted.get(4).verdict.passes, capApplicability }))
  run optionalEntryBeforeEnforcementTest = optionalTailInit
    .then(configureCap(1))
    .then(enter(4, true))
    .then(inspect(and { not(state.capStarted), not(state.tailPending) }))
    .then(changeWindowRequired(true))
    .then(inspect(and { state.capStarted, tailRemovalAllowed(state), state.queue == List(1, 2, 3, 4) }))
  run firstEnforcementEntryClosesTailTest = optionalTailInit
    .then(configureCap(1))
    .then(changeWindowRequired(true))
    .then(enter(4, true))
    .then(inspect(and { state.capStarted, not(state.tailPending), not(tailRemovalAllowed(state)) }))
  run firstEnforcementGiveWayClosesTailTest = optionalTailInit
    .then(configureCap(1))
    .then(changeWindowRequired(true))
    .then(readGap)
    .then(readGap)
    .then(reconcile)
    .then(inspect(and { state.capStarted, not(state.tailPending), not(tailRemovalAllowed(state)), state.queue == List(1, 2, 3) }))
  run firstEnforcementDuringGiveWayNeverTrimsTest = optionalTailInit
    .then(configureCap(1))
    .then(readGap)
    .then(readGap)
    .then(changeWindowRequired(true))
    .then(inspect(and { state.capStarted, not(state.tailPending), not(tailRemovalAllowed(state)) }))
  run reenableCapNeverOpensSecondTailTest = tailInit
    .then(configureCap(1))
    .then(removeTail)
    .then(changeWindowRequired(false))
    .then(changeWindowRequired(true))
    .then(inspect(and { state.capStarted, not(state.tailPending), not(tailRemovalAllowed(state)), state.queue == List(1) }))

  // ## The read gap (R8)
  //
  // After READ_GAP read gaps with no complete read, the window gives way: every head it would otherwise hold gets a
  // success that says it could not judge, and no hold applies, the cap's included. At the bound it gives no way yet.
  // A complete read judges every head again; a partial failed read gives no way and renews nothing.

  // initialFacts: 2 holds 4.
  run giveWayBoundaryTest = {
    val atGap = { ...initialFacts, readAge: READ_GAP }
    val past = { ...initialFacts, readAge: READ_GAP + 1 }
    all {
      assert(not(givesWay(initialFacts)) and not(givesWay(atGap)) and givesWay(past)),
      assert(evaluateHead(initialFacts, 4).members.get(4) == verdict(4, "held", Set(2), Set())),
      assert(evaluateHead(atGap, 4).members.get(4) == verdict(4, "held", Set(2), Set())),
      assert(evaluateHead(past, 4).members.get(4) == verdict(4, "gives-way", Set(), Set("repository"))),
      assert(evaluateHead(past, 4).passes),
      assert(evaluateHead(past, 2).members.get(2) == verdict(2, "gives-way", Set(), Set("repository"))),
      // A queued request stays queued.
      assert(evaluateHead({ ...past, prs: past.prs.setBy(2, p => { ...p, queued: true }) }, 2).members.get(2).kind == "queued"),
      // The planted fault early-give-way gives way at the bound.
      assert(evaluateHeadWith(atGap, 4, { ...SOUND, earlyGiveWay: true }).members.get(4).kind == "gives-way"),
    }
  }
  // The conflict and the cap hold nothing during a give-way.
  run giveWayHoldsNothingTest = {
    val capPast = { ...capFacts(1, true), readAge: READ_GAP + 1 }
    all {
      assert(evaluateHead(capPast, 3).members.get(3).kind == "gives-way" and evaluateHead(capPast, 3).passes),
      assert(evaluateHead(capPast, 1).members.get(1).kind == "queued"),
    }
  }
  // A head held by 2 gives way only once the gap has passed, and the complete read holds it again.
  run giveWayAfterGapTest = init
    .then(readGap)
    .then(evaluate)
    .then(inspect(and { current(state, 4), state.posted.get(4).verdict.members.get(4).holders == Set(2), not(someGaveWay), giveWayOnlyPastReadGap }))
    .then(readGap)
    .then(evaluate)
    .then(inspect(and {
      current(state, 4), state.posted.get(4).verdict.members.get(4).kind == "gives-way", state.posted.get(4).verdict.passes,
      someGaveWay, giveWayOnlyPastReadGap, admissible(4), holdersHigher, capRespected,
    }))
    .then(reconcile)
    .then(evaluate)
    .then(inspect(and {
      state.facts.readAge == 0, current(state, 4), state.posted.get(4).verdict.members.get(4).holders == Set(2),
      not(someGaveWay), giveWayOnlyPastReadGap, not(admissible(4)),
    }))
  // A partial failed read gives no way and renews no read: the gap passes later all the same.
  run partialFailedReadGivesNoWayTest = init
    .then(readGap)
    .then(failedRead(2, "reviews", 1))
    .then(evaluate)
    .then(inspect(and {
      state.facts.readAge == READ_GAP, current(state, 4), state.posted.get(4).verdict.members.get(4).kind == "not-judged",
      HEADS.forall(h => state.posted.get(h).verdict.members.keys().forall(n => state.posted.get(h).verdict.members.get(n).kind != "gives-way")),
      giveWayOnlyPastReadGap,
    }))
    .then(readGap)
    .then(evaluate)
    .then(inspect(and { givesWay(state.facts), state.posted.get(4).verdict.members.get(4).kind == "gives-way", giveWayOnlyPastReadGap }))
  // A repository never read completely is Not judged within the gap, gives way past it, and is judged once read.
  run neverReadRepositoryTest = {
    val never = { ...initialFacts, everRead: false }
    all {
      assert(evaluateHead(never, 2).members.get(2) == verdict(2, "not-judged", Set(), Set("repository"))),
      assert(not(evaluateHead(never, 2).passes)),
      assert(evaluateHead({ ...never, readAge: READ_GAP }, 2).members.get(2).kind == "not-judged"),
      assert(evaluateHead({ ...never, readAge: READ_GAP + 1 }, 2).members.get(2).kind == "gives-way"),
      assert(readGitHub(never).everRead and readGitHub(never).readAge == 0),
      assert(evaluateHead(readGitHub(never), 2).members.get(2) == verdict(2, "free", Set(), Set())),
    }
  }
  // The planted fault early-give-way gives way at the bound, which giveWayOnlyPastReadGap refuses.
  run earlyGiveWayFaultTest = init
    .then(readGap)
    .then(evaluateWith({ ...SOUND, earlyGiveWay: true }))
    .then(inspect(and { current(state, 4), state.posted.get(4).verdict.members.get(4).kind == "gives-way", not(giveWayOnlyPastReadGap) }))
  // An entry during a give-way respects the current passing verdict.
  action giveWayPastInit = all { state' = startState({ ...initialFacts, readAge: READ_GAP + 1 }, List()) }
  run giveWayEntryRespectsCurrentTest = giveWayPastInit
    .then(inspect(and { admissible(2), state.posted.get(2).verdict.members.get(2).kind == "gives-way" }))
    .then(enter(2, true))
    .then(inspect(and { entryRespectsCurrent, state.queue == List(2) }))
}

module merge_window_five_test {
  import merge_window(PRS = Set(1, 2, 3, 4, 5), HEADS = Set(1, 2, 3, 4, 5, 6, 7, 8)).* from "./merge_window"

  // The old form differs from holderHigherIn only in the outer forall in place of exists.
  pure def holderHigherOldIn(f: Facts, cx: Ctx, h: int, n: int, q: int): bool = or {
    inQueue(f, q),
    judgedFor(f, cx, h, n).forall(m => judgedRankSets(f, cx, m).exists(rs => rankedAboveAll(cx, q, rs))),
  }

  // Constructed by a directed run, not found by search.
  // Tied tops 3 and 5 have different run ranks: 3 lands ready layer 4 too, while 5 lands only itself.
  // Each top is held by a different holder, so the shared head posts both holders on both members.
  run tiedTopsWithDifferentRunRanksTest = init
    .then(changeRank(4, 1, "B"))
    .then(evaluate)
    .then(enter(4, true))
    .then(approve(1, true))
    .then(restack(3, "p4", 1, true))
    .then(push(5, true, false, 3, true))
    .then(checks(5, false, true))
    .then(evaluate)
    .then(inspect({
      val f = state.facts
      val cx = ctxOf(f)
      val v = state.posted.get(3).verdict
      and {
        holdChecked(state, 3),
        topsAt(f, 3) == Set(3, 5),
        not(ranksAbove(cx.rule, cx.er.get(3), cx.er.get(5))),
        not(ranksAbove(cx.rule, cx.er.get(5), cx.er.get(3))),
        cx.er.get(3) == Set(f.prs.get(3).rank), cx.er.get(5) == Set(f.prs.get(5).rank),
        compareRank(f.prs.get(3).rank, f.prs.get(5).rank) == 0,
        chainOf(f, 3).layers == List(4, 3), chainOf(f, 5).layers == List(5),
        judgedRankSets(f, cx, 3) == Set(Set(f.prs.get(4).rank)),
        judgedRankSets(f, cx, 5) == Set(Set(f.prs.get(5).rank)),
        judgeIn(f, cx, 3, SOUND) == verdict(3, "held", Set(1), Set()),
        judgeIn(f, cx, 5, SOUND) == verdict(5, "held", Set(2), Set()),
        v.members.keys() == Set(3, 5),
        v.members.get(3) == verdict(3, "held", Set(1, 2), Set()),
        v.members.get(5) == verdict(5, "held", Set(1, 2), Set()),
        not(inQueue(f, 1)), not(inQueue(f, 2)),
        not(holderHigherOldIn(f, cx, 3, 3, 2)), not(holderHigherOldIn(f, cx, 3, 5, 2)),
        holderHigherOldIn(f, cx, 3, 3, 1), holderHigherOldIn(f, cx, 3, 5, 1),
        Set(3, 5).forall(n => Set(1, 2).forall(q => holderHigherIn(f, cx, 3, n, q))),
        holdersHigher, safety,
      }
    }))
}
