/// An unfinished blocked_by prerequisite ranked up to the issue it blocks (R19 at version 41), which the old
/// comparator cannot do (Verification v33, c-conformance): from the model's start,
/// #4's issue (ACME-3, board a) becomes a start prerequisite of #1's issue (ACME-1, board B), #4 is approved at its
/// head, and the evaluator runs. #4 ranks at #1's board place, above #2 (board U), so #2, whose head #4's change
/// conflicts with, holds nothing of it, and #4 is free; the code ranks #4 at its own board place, holds it by #2,
/// and gives the rank control's verdict.
module blockedByRaised {
  import merge_window(PRS = Set(1, 2, 3, 4), HEADS = Set(1, 2, 3, 4, 5, 6, 7, 8)) as W from "../../../../../../tests/models/merge-window/merge_window"

  var phase: int
  var rankControl: W::RankControl

  action init = all { W::init, phase' = 0, rankControl' = W::rankControlAt(W::initialFacts) }
  action block = all { phase == 0, W::changeBlocking(4, 1, false), phase' = 1 }
  action approvePrerequisite = all { phase == 1, W::approve(4, true), phase' = 2 }
  action evaluatePass = all { phase == 2, W::evaluate, phase' = 3 }
  action idle = all { phase == 3, W::stutter, phase' = 3 }
  action step = all { any { block, approvePrerequisite, evaluatePass, idle }, rankControl' = W::rankControlOf(W::state) }
}
