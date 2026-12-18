/// A lost base-conflict observation that the reconcile recovers (baseConflictLostObservationTest): from the model's
/// start, GitHub's answer that #2's head conflicts with the base is lost, #3's required check fails with its event
/// delivered, and the evaluator runs on Dispatch's records, which lack the conflict, so #4 stays held by #2. The
/// model's test delivers a passing check of #3; this run delivers a failed one, which changes no hold (no change
/// conflicts with head 3), so the posts on those records differ from the start's. The reconcile reads GitHub, and the
/// next evaluation frees #4.
module baseConflictLostObservation {
  import merge_window(PRS = Set(1, 2, 3, 4), HEADS = Set(1, 2, 3, 4, 5, 6, 7, 8)) as W from "../../../../../../tests/models/merge-window/merge_window"

  var phase: int
  var rankControl: W::RankControl

  action init = all { W::init, phase' = 0, rankControl' = W::rankControlAt(W::initialFacts) }
  action loseConflict = all { phase == 0, W::changeBaseConflict(2, true, false), phase' = 1 }
  action failUnrelatedCheck = all { phase == 1, W::checks(3, true, true), phase' = 2 }
  action evaluateRecords = all { phase == 2, W::evaluate, phase' = 3 }
  action readRepository = all { phase == 3, W::reconcile, phase' = 4 }
  action evaluateRead = all { phase == 4, W::evaluate, phase' = 5 }
  action idle = all { phase == 5, W::stutter, phase' = 5 }
  action step = all {
    any { loseConflict, failUnrelatedCheck, evaluateRecords, readRepository, evaluateRead, idle },
    rankControl' = W::rankControlOf(W::state),
  }
}
