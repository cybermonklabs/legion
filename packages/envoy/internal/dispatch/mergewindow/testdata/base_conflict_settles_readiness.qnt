/// A base conflict settles readiness before the checks and the approval carry are read (merge_window.qnt, readiness).
/// The start is the state the model reaches from its own start when #2 takes a forward merge of the base that
/// resolves a conflict, to head 6, the worker answering that head 6 and every other head conflict both ways; #2 is
/// approved at head 6; GitHub answers that head 6 conflicts with the base; and the reconcile reads GitHub. #2 stands
/// approved at its head, unqueued, with its required check still running there and its approval at head 2 behind the
/// resolving merge: without the conflict, each of those would need readiness code that is not on the window's base.
/// With it, #2 is not ready, with nothing unread, and holds nothing: #4, whose change conflicts with head 6 and which
/// #2 ranks above, is free.
module baseConflictSettlesReadiness {
  import merge_window(PRS = Set(1, 2, 3, 4), HEADS = Set(1, 2, 3, 4, 5, 6, 7, 8)) as W from "../../../../../../tests/models/merge-window/merge_window"

  pure val startFacts = { ...W::initialFacts,
    conflicts: W::initialFacts.conflicts.union(tuples(W::HEADS, W::HEADS).filter(e => e._1 != e._2 and (e._1 == 6 or e._2 == 6))),
    prs: W::initialFacts.prs
      .setBy(2, p => { ...p, head: 6, factsHead: 6, checksHead: 6, checkResults: W::results("running"),
        approvals: Set(2, 6), carriedFrom: Set(2), resolvedFrom: Set(2), baseConflict: true }) }

  var phase: int
  var rankControl: W::RankControl

  action init = all { W::state' = W::startState(startFacts, List()), phase' = 0, rankControl' = W::rankControlAt(startFacts) }
  action evaluatePass = all { phase == 0, W::evaluate, phase' = 1 }
  action idle = all { phase == 1, W::stutter, phase' = 1 }
  action step = all { any { evaluatePass, idle }, rankControl' = W::rankControlOf(W::state) }
}
