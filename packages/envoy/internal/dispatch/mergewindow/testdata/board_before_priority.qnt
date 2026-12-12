/// Board rank before priority within one project (R1 at version 41), which the old comparator does not give
/// (Verification v33, c-conformance): #1 (P0 A V), approved at its head, ranks
/// below #2 (P1 A U) by board rank, though above it by priority, and #2's change conflicts with #1's head, so #2 is
/// free. The code orders by priority first, holds #2 by #1, and gives the rank control's verdict.
module boardBeforePriority {
  import merge_window(PRS = Set(1, 2, 3, 4), HEADS = Set(1, 2, 3, 4, 5, 6, 7, 8)) as W from "../../../../../../tests/models/merge-window/merge_window"

  pure val startFacts = { ...W::initialFacts,
    prs: W::initialFacts.prs
      .setBy(1, p => { ...p, approvals: Set(1), rank: { ...p.rank, priority: 0, project: "A", boardRank: "V" } }) }

  var phase: int
  var rankControl: W::RankControl

  action init = all { W::state' = W::startState(startFacts, List()), phase' = 0, rankControl' = W::rankControlAt(startFacts) }
  action evaluatePass = all { phase == 0, W::evaluate, phase' = 1 }
  action idle = all { phase == 1, W::stutter, phase' = 1 }
  action step = all { any { evaluatePass, idle }, rankControl' = W::rankControlOf(W::state) }
}
