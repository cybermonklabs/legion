/// Board order within one project at one priority, which the model and the window's code give alike: from the
/// model's start, the evaluator runs, and #4 (P1 A a), whose change conflicts with ready #2 (P1 A U), is held by #2.
/// A rank order that puts two issues of one project against their board order frees #4 (the planted fault
/// code-board-order-reversed).
module boardOrderInProject {
  import merge_window(PRS = Set(1, 2, 3, 4), HEADS = Set(1, 2, 3, 4, 5, 6, 7, 8)) as W from "../../../../../../tests/models/merge-window/merge_window"

  var phase: int
  var rankControl: W::RankControl

  action init = all { W::init, phase' = 0, rankControl' = W::rankControlAt(W::initialFacts) }
  action evaluatePass = all { phase == 0, W::evaluate, phase' = 1 }
  action idle = all { phase == 1, W::stutter, phase' = 1 }
  action step = all { any { evaluatePass, idle }, rankControl' = W::rankControlOf(W::state) }
}
