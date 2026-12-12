/// A complete repository read ages to the bound and then past it. At the bound #4 is still held by #2.
/// A cap is configured before the next gap, so the give-way must bypass it too. The reconcile renews the
/// complete read, and the next evaluation holds #4 again under the cap.
module readGapRecovery {
  import merge_window(PRS = Set(1, 2, 3, 4), HEADS = Set(1, 2, 3, 4, 5, 6, 7, 8)) as W from "../../../../../../tests/models/merge-window/merge_window"

  var phase: int
  var rankControl: W::RankControl

  action init = all { W::init, phase' = 0, rankControl' = W::rankControlAt(W::initialFacts) }
  action ageToBound = all { phase == 0, W::readGap, phase' = 1 }
  action evaluateAtBound = all { phase == 1, W::evaluate, phase' = 2 }
  action capRepository = all { phase == 2, W::configureCap(1), phase' = 3 }
  action agePastBound = all { phase == 3, W::readGap, phase' = 4 }
  action evaluatePastBound = all { phase == 4, W::evaluate, phase' = 5 }
  action readRepository = all { phase == 5, W::reconcile, phase' = 6 }
  action evaluateRenewedRead = all { phase == 6, W::evaluate, phase' = 7 }
  action idle = all { phase == 7, W::stutter, phase' = 7 }
  action step = all {
    any { ageToBound, evaluateAtBound, capRepository, agePastBound, evaluatePastBound, readRepository, evaluateRenewedRead, idle },
    rankControl' = W::rankControlOf(W::state),
  }
}
