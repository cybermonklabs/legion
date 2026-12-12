/// Tied ranks in a native stack: #3 (P1 B U), a pull request of #2's issue (ACME-2), is the lower layer of stack 1 and
/// #4, a pull request of #1's issue (ACME-1, P1 A U), at its own head, is the layer on #3's branch. Ready #4 lends its
/// rank to #3, so #3 counts at #1's rank, which strictly dominates its own at one board place, since ACME-1 was
/// created first (R1 at version 41). #1 ranks equal to that rank and #2 below it, so neither holds #3: #3 is free
/// though its change conflicts with heads 1 and 2, where at its own rank #1 would hold it.
module tiedTopsInAStack {
  import merge_window(PRS = Set(1, 2, 3, 4), HEADS = Set(1, 2, 3, 4, 5, 6, 7, 8)) as W from "../../../../../../tests/models/merge-window/merge_window"

  pure val startFacts = { ...W::initialFacts,
    conflicts: Set((3, 1), (3, 2)),
    prs: W::initialFacts.prs
      .setBy(1, p => { ...p, approvals: Set(1), rank: { ...p.rank, priority: 1, project: "A", boardRank: "U" } })
      .setBy(2, p => { ...p, rank: { ...p.rank, priority: 1, project: "B", boardRank: "U" } })
      .setBy(3, p => { ...p, stack: 1, rank: { ...p.rank, priority: 1, project: "B", boardRank: "U", issueKey: "ACME-2" } })
      .setBy(4, p => { ...p, baseRef: "p3", stack: 1, approvals: Set(4),
        rank: { ...p.rank, priority: 1, project: "A", boardRank: "U", issueKey: "ACME-1" } }) }

  var phase: int
  var rankControl: W::RankControl

  action init = all { W::state' = W::startState(startFacts, List()), phase' = 0, rankControl' = W::rankControlAt(startFacts) }
  action evaluatePass = all { phase == 0, W::evaluate, phase' = 1 }
  action idle = all { phase == 1, W::stutter, phase' = 1 }
  action step = all { any { evaluatePass, idle }, rankControl' = W::rankControlOf(W::state) }
}
