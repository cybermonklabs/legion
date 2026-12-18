/// An unqueued holder's head conflicts with the base, then no longer does (baseConflictUnqueuedTest and
/// baseConflictClearedTest): from the model's start, GitHub answers that ready #2's head conflicts with the base and
/// the evaluator runs. #2 is not ready, with nothing unread, so it holds nothing: #4, whose change conflicts with
/// head 2, is free, and #2's own verdict is free too. Then #3's required check fails, an event that changes no hold
/// (no change conflicts with head 3), so the posts after the clear differ from the start's. The conflict clears, the
/// evaluator runs, and #2 holds #4 again.
module baseConflictHolderCleared {
  import merge_window(PRS = Set(1, 2, 3, 4), HEADS = Set(1, 2, 3, 4, 5, 6, 7, 8)) as W from "../../../../../../tests/models/merge-window/merge_window"

  var phase: int
  var rankControl: W::RankControl

  action init = all { W::init, phase' = 0, rankControl' = W::rankControlAt(W::initialFacts) }
  action conflictWithBase = all { phase == 0, W::changeBaseConflict(2, true, true), phase' = 1 }
  action evaluateConflict = all { phase == 1, W::evaluate, phase' = 2 }
  action failUnrelatedCheck = all { phase == 2, W::checks(3, true, true), phase' = 3 }
  action clearConflict = all { phase == 3, W::changeBaseConflict(2, false, true), phase' = 4 }
  action evaluateCleared = all { phase == 4, W::evaluate, phase' = 5 }
  action idle = all { phase == 5, W::stutter, phase' = 5 }
  action step = all {
    any { conflictWithBase, evaluateConflict, failUnrelatedCheck, clearConflict, evaluateCleared, idle },
    rankControl' = W::rankControlOf(W::state),
  }
}
