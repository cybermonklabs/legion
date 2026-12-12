/// Scripted runs of the merge-window model (tests/models/merge-window) that TestVerdictAgreesWithTheModel
/// replays, and the conflict-only sample it replays beside them. Each scripted module reaches one state that
/// a sampled trace need not reach, and each names it in a comment. Every state and every posted verdict in
/// these runs is the model's own, computed by merge_window.qnt: a module here chooses only the start and the
/// actions, in order, and adds no rule. `phase` orders the actions, so each run takes exactly one path.
///
/// `rankControl` records the replay's rank control (merge_window.qnt, rankControlAt; Verification v33, c-conformance):
/// in each state, the verdicts the model's own definitions give under the retained old comparator,
/// and under the three rules between it and the model's, on the facts an evaluation of the state
/// before posts (rankControlOf), and at the start on the start's facts. A state's posts are the last evaluation's, so
/// the replay reads the control whose facts are the posts' facts: the state's own where its posts are new, and the
/// last one where they are not. It is test metadata: no rule, start or property of the model reads it.

/// The model's full step, which TestVerdictAgreesWithTheModel samples. It lists no action, so every
/// action the model adds is sampled here; TestConflictOnlySampleTakesEveryNonOrderEvent requires that
/// the sample takes each. It starts at the model's start, written out here so that the start's control can name
/// the start's facts.
module conflictOnlyWindow {
  import merge_window(PRS = Set(1, 2, 3, 4), HEADS = Set(1, 2, 3, 4, 5, 6, 7, 8)) as W from "../../../../../../tests/models/merge-window/merge_window"

  var rankControl: W::RankControl

  action init = all { W::state' = W::startState(W::initialFacts, List()), rankControl' = W::rankControlAt(W::initialFacts) }
  action step = all { W::step, rankControl' = W::rankControlOf(W::state) }
}
