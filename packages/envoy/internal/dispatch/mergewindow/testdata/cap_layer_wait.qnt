/// capStackTest's unapproved lower layer: ready #2 at board B is stacked on unapproved #1 at board V,
/// so #2 waits for layer #1 under a cap of 1. It takes no place and counts above no one; ready #3 at
/// board U takes the place (capBlockedLayerCountsAboveNoOneTest). Every check is passed at its head.
module capLayerWait {
  import merge_window(PRS = Set(1, 2, 3, 4), HEADS = Set(1, 2, 3, 4, 5, 6, 7, 8)) as W from "../../../../../../tests/models/merge-window/merge_window"

  pure val startFacts = { ...W::initialFacts,
    conflicts: Set(), queueCap: 1,
    prs: W::initialFacts.prs
      .setBy(1, p => { ...p, stack: 1, approvals: Set(), rank: { ...p.rank, priority: 1, boardRank: "V" } })
      .setBy(2, p => { ...p, stack: 1, baseRef: "p1", rank: { ...p.rank, priority: 0, boardRank: "B" } })
      .setBy(4, p => { ...p, status: "closed" }) }

  var phase: int
  var rankControl: W::RankControl

  action init = all { W::state' = W::startState(startFacts, List()), phase' = 0, rankControl' = W::rankControlAt(startFacts) }
  action evaluatePass = all { phase == 0, W::evaluate, phase' = 1 }
  action idle = all { phase == 1, W::stutter, phase' = 1 }
  action step = all { any { evaluatePass, idle }, rankControl' = W::rankControlOf(W::state) }
}
