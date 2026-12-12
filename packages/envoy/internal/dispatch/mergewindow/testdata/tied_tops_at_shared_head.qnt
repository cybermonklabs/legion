/// Tied tops at a shared head: #3 (P1 A U) and #4, a pull request of #3's issue (EXAMPLE-1), share head 3, both ready,
/// so neither ranks above the other: two pull requests of one issue rank equal (R1 at version 41). #1 (P1 A B) and #2
/// (P1 B B) rank above both, in one board order across projects (R1), and head 3's change conflicts with heads 1 and 2.
/// Each top is held, so head 3 is held by #1 and #2.
module tiedTopsAtSharedHead {
  import merge_window(PRS = Set(1, 2, 3, 4), HEADS = Set(1, 2, 3, 4, 5, 6, 7, 8)) as W from "../../../../../../tests/models/merge-window/merge_window"

  pure val startFacts = { ...W::initialFacts,
    conflicts: Set((3, 1), (3, 2)),
    prs: W::initialFacts.prs
      .setBy(1, p => { ...p, approvals: Set(1), rank: { ...p.rank, priority: 1, project: "A", boardRank: "B" } })
      .setBy(2, p => { ...p, rank: { ...p.rank, priority: 1, project: "B", boardRank: "B" } })
      .setBy(3, p => { ...p, rank: { ...p.rank, priority: 1, project: "A", boardRank: "U" } })
      .setBy(4, p => { ...p, head: 3, factsHead: 3, checksHead: 3, approvals: Set(3),
        rank: { ...p.rank, priority: 1, project: "A", boardRank: "U", issueKey: "EXAMPLE-1" } }) }

  var phase: int
  var rankControl: W::RankControl

  action init = all { W::state' = W::startState(startFacts, List()), phase' = 0, rankControl' = W::rankControlAt(startFacts) }
  action evaluatePass = all { phase == 0, W::evaluate, phase' = 1 }
  action idle = all { phase == 1, W::stutter, phase' = 1 }
  action step = all { any { evaluatePass, idle }, rankControl' = W::rankControlOf(W::state) }
}
