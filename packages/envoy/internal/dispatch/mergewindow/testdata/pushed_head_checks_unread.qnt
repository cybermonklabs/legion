/// Checks read only at an older head are unread (pushedHeadUnreadChecksNotJudgedTest). #3 is
/// closed at head 6, so a push there keeps head 6's answers (merge_window.qnt, push), among them that #4's change
/// conflicts with head 6. From that start, #2 takes a forward merge of the base to head 6, which carries its approval at
/// head 2, and the evaluator runs before any checks event or reconcile: Dispatch holds only head 2's checks, so #2's
/// checks at head 6 are unread, head 6 is Not judged on #2's own checks (R8), and #4 (P1 A a), which #2 (P1 A U) ranks
/// above, is Not judged on #2's state, where the code's loader likewise finds no checks record at head 6. The reconcile
/// reads the running check at head 6, a passing check event follows, and the evaluator runs: #2 is ready and holds #4.
module pushedHeadChecksUnread {
  import merge_window(PRS = Set(1, 2, 3, 4), HEADS = Set(1, 2, 3, 4, 5, 6, 7, 8)) as W from "../../../../../../tests/models/merge-window/merge_window"

  pure val startFacts = { ...W::initialFacts,
    conflicts: W::initialFacts.conflicts.union(Set((4, 6))),
    prs: W::initialFacts.prs.setBy(3, p => { ...p, status: "closed", head: 6, factsHead: 6, checksHead: 6 }) }

  var phase: int
  var rankControl: W::RankControl

  action init = all { W::state' = W::startState(startFacts, List()), phase' = 0, rankControl' = W::rankControlAt(startFacts) }
  action pushHead = all { phase == 0, W::push(2, true, false, 6, true), phase' = 1 }
  action evaluateOlderChecks = all { phase == 1, W::evaluate, phase' = 2 }
  action readRepository = all { phase == 2, W::reconcile, phase' = 3 }
  action passChecks = all { phase == 3, W::checks(2, false, true), phase' = 4 }
  action evaluatePassed = all { phase == 4, W::evaluate, phase' = 5 }
  action idle = all { phase == 5, W::stutter, phase' = 5 }
  action step = all {
    any { pushHead, evaluateOlderChecks, readRepository, passChecks, evaluatePassed, idle },
    rankControl' = W::rankControlOf(W::state),
  }
}
