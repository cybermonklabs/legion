/// A refused read of #2's issue link, then the evaluator runs: from the model's start, #2 is ready and
/// conflicts with #3 through the pair (3, 2) and with #4 through (4, 2), and its rank is no longer read,
/// so #3 and #4 are Not judged on #2's issue.
module issueReadRefused {
  import merge_window(PRS = Set(1, 2, 3, 4), HEADS = Set(1, 2, 3, 4, 5, 6, 7, 8)) as W from "../../../../../../tests/models/merge-window/merge_window"

  var phase: int
  var rankControl: W::RankControl

  action init = all { W::init, phase' = 0, rankControl' = W::rankControlAt(W::initialFacts) }
  action refuseIssueRead = all { phase == 0, W::failedRead(2, "issue", 1), phase' = 1 }
  action evaluatePass = all { phase == 1, W::evaluate, phase' = 2 }
  action idle = all { phase == 2, W::stutter, phase' = 2 }
  action step = all { any { refuseIssueRead, evaluatePass, idle }, rankControl' = W::rankControlOf(W::state) }
}
