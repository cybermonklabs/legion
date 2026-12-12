/// Request 2 becomes a layer on 3's branch, in stack 1, and a later read of its stack is refused, then the
/// evaluator runs. Head 2 is Not judged on #2's stack, and #4, which conflicts with ready #2, is Not judged
/// on #2's state. Production keeps the refused read as the earlier stack with `stack` unread
/// (delivery/window_reconcile.go), which the replay projects.
module staleStackRead {
  import merge_window(PRS = Set(1, 2, 3, 4), HEADS = Set(1, 2, 3, 4, 5, 6, 7, 8)) as W from "../../../../../../tests/models/merge-window/merge_window"

  var phase: int
  var rankControl: W::RankControl

  action init = all { W::init, phase' = 0, rankControl' = W::rankControlAt(W::initialFacts) }
  action restackLayer = all { phase == 0, W::restack(2, "p3", 1, true), phase' = 1 }
  action refuseStackRead = all { phase == 1, W::failedRead(2, "stack", 1), phase' = 2 }
  action evaluatePass = all { phase == 2, W::evaluate, phase' = 3 }
  action idle = all { phase == 3, W::stutter, phase' = 3 }
  action step = all { any { restackLayer, refuseStackRead, evaluatePass, idle }, rankControl' = W::rankControlOf(W::state) }
}
