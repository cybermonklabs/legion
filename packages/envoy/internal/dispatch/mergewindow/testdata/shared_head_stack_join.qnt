/// The shared-layer facts of merge_window_checks.qnt: #3 and #4 share head 4, #3 is the lower layer of
/// #2's read stack, and ready #2 would hold ready #4 by rank and conflict. The shared-head stack join
/// excludes #2, so both members at head 4 are free. Restacking #2 onto the trunk removes the join,
/// and the next evaluation holds both members by #2. No verdict or stack rule is defined here.
module sharedHeadStackJoin {
  import merge_window(PRS = Set(1, 2, 3, 4), HEADS = Set(1, 2, 3, 4, 5, 6, 7, 8)) as W from "../../../../../../tests/models/merge-window/merge_window"

  pure val startFacts = { ...W::initialFacts,
    conflicts: Set((4, 2)),
    prs: W::initialFacts.prs
      .setBy(1, p => { ...p, status: "closed" })
      .setBy(2, p => { ...p, baseRef: "p3", stack: 1, rank: W::rank(1, "A", "U") })
      .setBy(3, p => { ...p, head: 4, factsHead: 4, checksHead: 4, approvals: Set(3), rank: W::rank(1, "B", "U") })
      .setBy(4, p => { ...p, approvals: Set(4, 5), rank: { ...W::noPriority, issueKey: "ACME-3", boardRank: "V" } }) }

  var phase: int
  var rankControl: W::RankControl

  action init = all { W::state' = W::startState(startFacts, List()), phase' = 0, rankControl' = W::rankControlAt(startFacts) }
  action evaluateJoin = all { phase == 0, W::evaluate, phase' = 1 }
  action removeJoin = all { phase == 1, W::restack(2, "main", 0, true), phase' = 2 }
  action evaluateApart = all { phase == 2, W::evaluate, phase' = 3 }
  action idle = all { phase == 3, W::stutter, phase' = 3 }
  action step = all { any { evaluateJoin, removeJoin, evaluateApart, idle }, rankControl' = W::rankControlOf(W::state) }
}
