/// A refused conflict answer for the pair (4, 2), then the evaluator runs: from the model's start, #2 is
/// ready and ranks above #4, and the one answer that would hold #4 by #2 failed, so #4 is Not judged on
/// that conflict.
module conflictAnswerRefused {
  import merge_window(PRS = Set(1, 2, 3, 4), HEADS = Set(1, 2, 3, 4, 5, 6, 7, 8)) as W from "../../../../../../tests/models/merge-window/merge_window"

  var phase: int
  var rankControl: W::RankControl

  action init = all { W::init, phase' = 0, rankControl' = W::rankControlAt(W::initialFacts) }
  action refuseConflictAnswer = all { phase == 0, W::failedRead(4, "conflict", 2), phase' = 1 }
  action evaluatePass = all { phase == 1, W::evaluate, phase' = 2 }
  action idle = all { phase == 2, W::stutter, phase' = 2 }
  action step = all { any { refuseConflictAnswer, evaluatePass, idle }, rankControl' = W::rankControlOf(W::state) }
}
