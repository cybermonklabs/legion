/// A queued request and an unqueued alias at one head: #3 is queued at head 3, and #4, at head 3 too, is
/// ready and ranks above #3 (board V against a), so #4 is the head's top. #1 (board B, approved at its head)
/// ranks above #4, and head 3's change conflicts with head 1. #4 is held by #1 and #3 stays queued; the head's
/// one check passes for #3's stay in the queue (merge_window.qnt, evaluateHeadIn: a queued member preserves the
/// shared check's success), where a failing check would have GitHub eject #3. #4 is at P0 and #3 at P1, so the
/// code's priority first gives the same order.
module queuedAliasHeld {
  import merge_window(PRS = Set(1, 2, 3, 4), HEADS = Set(1, 2, 3, 4, 5, 6, 7, 8)) as W from "../../../../../../tests/models/merge-window/merge_window"

  pure val startFacts = { ...W::initialFacts,
    conflicts: Set((3, 1)),
    prs: W::initialFacts.prs
      .setBy(1, p => { ...p, approvals: Set(1) })
      .setBy(2, p => { ...p, approvals: Set() })
      .setBy(3, p => { ...p, queued: true, rank: { ...p.rank, boardRank: "a" } })
      .setBy(4, p => { ...p, head: 3, factsHead: 3, checksHead: 3, approvals: Set(3),
        rank: { ...p.rank, priority: 0, project: "A", boardRank: "V" } }) }

  var phase: int
  var rankControl: W::RankControl

  action init = all { W::state' = W::startState(startFacts, List(3)), phase' = 0, rankControl' = W::rankControlAt(startFacts) }
  action evaluatePass = all { phase == 0, W::evaluate, phase' = 1 }
  action idle = all { phase == 1, W::stutter, phase' = 1 }
  action step = all { any { evaluatePass, idle }, rankControl' = W::rankControlOf(W::state) }
}
