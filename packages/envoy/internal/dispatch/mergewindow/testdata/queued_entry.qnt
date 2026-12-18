/// A ready request enters the queue on its passing verdict, then the evaluator runs: #2 (P1 A U) enters and its
/// `enqueued` event is delivered. Head 2's verdict is queued; #4 (P1 A a), which conflicts with #2, stays held by it;
/// and #3 (P1 B U), of another project at #2's priority and board place, whose head conflicts with #2's, is held by the
/// queued #2, which does not rank above it: the window's spec, R25. The start is the model's, but for #3's issue, the
/// issue A, which was created before #2's ACME-2, so #3 ranks above #2 at their one board place (R1 at version 41).
module queuedEntry {
  import merge_window(PRS = Set(1, 2, 3, 4), HEADS = Set(1, 2, 3, 4, 5, 6, 7, 8)) as W from "../../../../../../tests/models/merge-window/merge_window"

  pure val startFacts = { ...W::initialFacts, prs: W::initialFacts.prs.setBy(3, p => { ...p, rank: { ...p.rank, issueKey: "A" } }) }

  var phase: int
  var rankControl: W::RankControl

  action init = all { W::state' = W::startState(startFacts, List()), phase' = 0, rankControl' = W::rankControlAt(startFacts) }
  action enterQueue = all { phase == 0, W::enter(2, true), phase' = 1 }
  action evaluatePass = all { phase == 1, W::evaluate, phase' = 2 }
  action idle = all { phase == 2, W::stutter, phase' = 2 }
  action step = all { any { enterQueue, evaluatePass, idle }, rankControl' = W::rankControlOf(W::state) }
}
