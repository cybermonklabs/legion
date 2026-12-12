/// Two projects' issues of one priority ranked apart by board rank, which the old comparator cannot do
/// (Verification v33, c-conformance): from the model's start, #3's issue (P1 B)
/// moves to board place `V`, and the evaluator runs. #3's change conflicts with ready #2 (P1 A U), which ranks above
/// it in one board order across projects (R1), so #3 is held by #2, where the code ranks the two equal and frees #3,
/// the rank control's verdict. Then #2's required check fails and the evaluator runs again: #2 is no longer ready, and
/// #3 is free, a state after the known failure that the replay must still compare.
module crossProjectRankGap {
  import merge_window(PRS = Set(1, 2, 3, 4), HEADS = Set(1, 2, 3, 4, 5, 6, 7, 8)) as W from "../../../../../../tests/models/merge-window/merge_window"

  var phase: int
  var rankControl: W::RankControl

  action init = all { W::init, phase' = 0, rankControl' = W::rankControlAt(W::initialFacts) }
  action rerank = all { phase == 0, W::changeRank(3, 1, "V"), phase' = 1 }
  action evaluateRank = all { phase == 1, W::evaluate, phase' = 2 }
  action failHolderCheck = all { phase == 2, W::checks(2, true, true), phase' = 3 }
  action evaluateAgain = all { phase == 3, W::evaluate, phase' = 4 }
  action idle = all { phase == 4, W::stutter, phase' = 4 }
  action step = all {
    any { rerank, evaluateRank, failHolderCheck, evaluateAgain, idle },
    rankControl' = W::rankControlOf(W::state),
  }
}
