/// A member's own unread checks at a shared head: #3 is approved at head 2, which it shares with #2, and the
/// read of its checks failed, so it is not ready; #2, ready, is the head's top and is free. #3 keeps its own
/// verdict, Not judged on its checks, and head 2 fails (R8; merge_window.qnt, subjectUnread). #3's issue is of #2's
/// project, so no verdict of the run compares two projects' issues of one priority: #4 (P1 A a), whose change
/// conflicts with head 2, names #3's state beside its holder #2.
module sharedHeadOwnUnreadChecks {
  import merge_window(PRS = Set(1, 2, 3, 4), HEADS = Set(1, 2, 3, 4, 5, 6, 7, 8)) as W from "../../../../../../tests/models/merge-window/merge_window"

  pure val startFacts = { ...W::initialFacts,
    prs: W::initialFacts.prs
      .setBy(3, p => { ...p, head: 2, factsHead: 2, checksHead: 2, approvals: Set(2), unread: Set("checks"),
        rank: { ...p.rank, project: "A" } }) }

  var phase: int
  var rankControl: W::RankControl

  action init = all { W::state' = W::startState(startFacts, List()), phase' = 0, rankControl' = W::rankControlAt(startFacts) }
  action evaluatePass = all { phase == 0, W::evaluate, phase' = 1 }
  action idle = all { phase == 1, W::stutter, phase' = 1 }
  action step = all { any { evaluatePass, idle }, rankControl' = W::rankControlOf(W::state) }
}
