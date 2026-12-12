/// A queued request whose head conflicts with the base stays ready (baseConflictQueuedTest): #2 enters the queue with
/// its `enqueued` event delivered, GitHub answers that its head conflicts with the base, and the evaluator runs. Head
/// 2's verdict is queued and passes; #4 stays held by #2; and #3, of another project at #2's priority and board place,
/// is held by the queued #2, which does not rank above it (R25 at any rank). The start is the model's, but for #3's
/// issue, the issue A, which was created before #2's ACME-2, so #3 ranks above #2 at their one board place (R1 at
/// version 41).
module baseConflictQueuedHolder {
  import merge_window(PRS = Set(1, 2, 3, 4), HEADS = Set(1, 2, 3, 4, 5, 6, 7, 8)) as W from "../../../../../../tests/models/merge-window/merge_window"

  pure val startFacts = { ...W::initialFacts, prs: W::initialFacts.prs.setBy(3, p => { ...p, rank: { ...p.rank, issueKey: "A" } }) }

  var phase: int
  var rankControl: W::RankControl

  action init = all { W::state' = W::startState(startFacts, List()), phase' = 0, rankControl' = W::rankControlAt(startFacts) }
  action enterQueue = all { phase == 0, W::enter(2, true), phase' = 1 }
  action conflictWithBase = all { phase == 1, W::changeBaseConflict(2, true, true), phase' = 2 }
  action evaluatePass = all { phase == 2, W::evaluate, phase' = 3 }
  action idle = all { phase == 3, W::stutter, phase' = 3 }
  action step = all { any { enterQueue, conflictWithBase, evaluatePass, idle }, rankControl' = W::rankControlOf(W::state) }
}
