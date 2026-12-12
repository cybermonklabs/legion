/// A member's own unread delivery rank at a shared head: #4 is at head 2, which it shares with #2, approved
/// only at the older head 5, and the read of its issue link failed. #2, ready, is the head's top and is free.
/// #4 keeps its own verdict, Not judged on its issue, and head 2 fails (R8; merge_window.qnt, subjectUnread).
module sharedHeadOwnUnreadRank {
  import merge_window(PRS = Set(1, 2, 3, 4), HEADS = Set(1, 2, 3, 4, 5, 6, 7, 8)) as W from "../../../../../../tests/models/merge-window/merge_window"

  pure val startFacts = { ...W::initialFacts,
    prs: W::initialFacts.prs
      .setBy(4, p => { ...p, head: 2, factsHead: 2, checksHead: 2, rank: { ...p.rank, known: false, unread: "issue" } }) }

  var phase: int
  var rankControl: W::RankControl

  action init = all { W::state' = W::startState(startFacts, List()), phase' = 0, rankControl' = W::rankControlAt(startFacts) }
  action evaluatePass = all { phase == 0, W::evaluate, phase' = 1 }
  action idle = all { phase == 1, W::stutter, phase' = 1 }
  action step = all { any { evaluatePass, idle }, rankControl' = W::rankControlOf(W::state) }
}
