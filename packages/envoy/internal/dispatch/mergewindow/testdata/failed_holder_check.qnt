/// A holder's required check fails at its head while its approval stays: from the model's start, but for #1's
/// approval, which is dropped, ready #2 holds #4, #2's check fails, then the evaluator runs. #2 is no longer
/// ready, so #4 is free. Without that drop, the planted fault code-approval-alone counts #1's stale approval as
/// ready at the start, and the replay ends there, before the failed check this scenario exists to reach.
module failedHolderCheck {
  import merge_window(PRS = Set(1, 2, 3, 4), HEADS = Set(1, 2, 3, 4, 5, 6, 7, 8)) as W from "../../../../../../tests/models/merge-window/merge_window"

  pure val startFacts = { ...W::initialFacts, prs: W::initialFacts.prs.setBy(1, p => { ...p, approvals: Set() }) }

  var phase: int
  var rankControl: W::RankControl

  action init = all { W::state' = W::startState(startFacts, List()), phase' = 0, rankControl' = W::rankControlAt(startFacts) }
  action failCheck = all { phase == 0, W::checks(2, true, true), phase' = 1 }
  action evaluatePass = all { phase == 1, W::evaluate, phase' = 2 }
  action idle = all { phase == 2, W::stutter, phase' = 2 }
  action step = all { any { failCheck, evaluatePass, idle }, rankControl' = W::rankControlOf(W::state) }
}
