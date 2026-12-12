/// Two issues of one project at one priority and board place: #2's ACME-2 was created before #3's ACME-10
/// though its key sorts after it, and each change conflicts with the other's head. The model frees #2 and
/// holds #3 by #2. A key-first comparator instead holds #2 by #3; the old rank control frees both, so the
/// full comparison cannot count that held verdict as a known rank failure.
module creationBeforeKey {
  import merge_window(PRS = Set(1, 2, 3, 4), HEADS = Set(1, 2, 3, 4, 5, 6, 7, 8)) as W from "../../../../../../tests/models/merge-window/merge_window"

  pure val startFacts = { ...W::initialFacts,
    conflicts: W::initialFacts.conflicts.union(Set((2, 3))),
    prs: W::initialFacts.prs
      .setBy(3, p => { ...p, rank: { ...p.rank, project: "A", issueKey: "ACME-10" } }) }

  var phase: int
  var rankControl: W::RankControl

  action init = all { W::state' = W::startState(startFacts, List()), phase' = 0, rankControl' = W::rankControlAt(startFacts) }
  action evaluatePass = all { phase == 0, W::evaluate, phase' = 1 }
  action idle = all { phase == 1, W::stutter, phase' = 1 }
  action step = all { any { evaluatePass, idle }, rankControl' = W::rankControlOf(W::state) }
}
