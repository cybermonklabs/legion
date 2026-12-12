/// A repository never read completely is Not judged before and at the bound, gives way past it, and
/// returns to ordinary verdicts after the reconcile's first complete read (neverReadRepositoryTest).
module neverReadRecovery {
  import merge_window(PRS = Set(1, 2, 3, 4), HEADS = Set(1, 2, 3, 4, 5, 6, 7, 8)) as W from "../../../../../../tests/models/merge-window/merge_window"

  pure val startFacts = { ...W::initialFacts, everRead: false }

  var phase: int
  var rankControl: W::RankControl

  action init = all { W::state' = W::startState(startFacts, List()), phase' = 0, rankControl' = W::rankControlAt(startFacts) }
  action ageToBound = all { phase == 0, W::readGap, phase' = 1 }
  action evaluateAtBound = all { phase == 1, W::evaluate, phase' = 2 }
  action agePastBound = all { phase == 2, W::readGap, phase' = 3 }
  action evaluatePastBound = all { phase == 3, W::evaluate, phase' = 4 }
  action readRepository = all { phase == 4, W::reconcile, phase' = 5 }
  action evaluateFirstRead = all { phase == 5, W::evaluate, phase' = 6 }
  action idle = all { phase == 6, W::stutter, phase' = 6 }
  action step = all {
    any { ageToBound, evaluateAtBound, agePastBound, evaluatePastBound, readRepository, evaluateFirstRead, idle },
    rankControl' = W::rankControlOf(W::state),
  }
}
