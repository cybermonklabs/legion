/// A refused read of #2's reviews, then the evaluator runs: from the model's start, #2 is approved at its
/// head, and its readiness reads its reviews before its approval and its checks (merge_window.qnt, readiness), so it
/// becomes a holder whose state was not read. Head 2 is Not judged on #2's own reviews (R8: a request's own unread
/// readiness fact joins its verdict's unread facts), and #4, which conflicts with #2 through the pair (4, 2), is Not
/// judged on #2's state.
module reviewsReadRefused {
  import merge_window(PRS = Set(1, 2, 3, 4), HEADS = Set(1, 2, 3, 4, 5, 6, 7, 8)) as W from "../../../../../../tests/models/merge-window/merge_window"

  var phase: int
  var rankControl: W::RankControl

  action init = all { W::init, phase' = 0, rankControl' = W::rankControlAt(W::initialFacts) }
  action refuseReviewsRead = all { phase == 0, W::failedRead(2, "reviews", 1), phase' = 1 }
  action evaluatePass = all { phase == 1, W::evaluate, phase' = 2 }
  action idle = all { phase == 2, W::stutter, phase' = 2 }
  action step = all { any { refuseReviewsRead, evaluatePass, idle }, rankControl' = W::rankControlOf(W::state) }
}
