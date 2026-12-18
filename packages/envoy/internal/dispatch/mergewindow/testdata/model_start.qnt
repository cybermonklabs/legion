/// The model's start alone: the posts of the model's saved race
/// (tests/models/merge-window/traces/accepted-race.itf.json), which takes no evaluation and carries no rankControl
/// of its own, so the replay reads this run's control of the start.
module modelStart {
  import merge_window(PRS = Set(1, 2, 3, 4), HEADS = Set(1, 2, 3, 4, 5, 6, 7, 8)) as W from "../../../../../../tests/models/merge-window/merge_window"

  var rankControl: W::RankControl

  action init = all { W::init, rankControl' = W::rankControlAt(W::initialFacts) }
  action step = all { W::stutter, rankControl' = W::rankControlOf(W::state) }
}
