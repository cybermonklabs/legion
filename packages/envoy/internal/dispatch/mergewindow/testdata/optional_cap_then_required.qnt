/// Configured full queues enforce no cap while optional, preserve the queued conflict holder,
/// then enforce on a real rule-read transition, and become uncapped again when made optional.
module optionalCapThenRequired {
  import merge_window(PRS = Set(1, 2, 3, 4), HEADS = Set(1, 2, 3, 4, 5, 6, 7, 8)) as W from "../../../../../../tests/models/merge-window/merge_window"
  pure val f = { ...W::initialFacts, queueCap: 1, windowRequired: false, conflicts: Set((4, 1)),
    prs: W::initialFacts.prs.keys().mapBy(n => {
      val p = W::initialFacts.prs.get(n)
      { ...p, approvals: Set(n), queued: n <= 2,
        rank: { ...p.rank, project: "A", priority: 1, boardRank: Map(1 -> "B", 2 -> "U", 3 -> "V", 4 -> "a").get(n) } }
    }) }
  var phase: int
  var rankControl: W::RankControl
  action init = all { W::state' = W::startState(f, List(1, 2)), phase' = 0, rankControl' = W::rankControlAt(f) }
  action step = all {
    any {
      all { phase == 0, W::evaluate },
      all { phase == 1, W::changeWindowRequired(true) },
      all { phase == 2, W::evaluate },
      all { phase == 3, W::changeWindowRequired(false) },
      all { phase == 4, W::evaluate },
    },
    phase' = phase + 1, rankControl' = W::rankControlOf(W::state),
  }
}
