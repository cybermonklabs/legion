/// Scripted runs of the merge-window model (tests/models/merge-window) that TestVerdictAgreesWithTheModel
/// replays, and the conflict-only sample it replays beside them. Each scripted module reaches one state that
/// a sampled trace need not reach, and each names it in a comment. Every state and every posted verdict in
/// these runs is the model's own, computed by merge_window.qnt: a module here chooses only the start and the
/// actions, in order, and adds no rule. `phase` orders the actions, so each run takes exactly one path.
///
/// `perProject` records the replay's rank control (merge_window.qnt, perProjectAt; Verification v28, c-conformance):
/// in each state, the verdicts the model's own rule gives under PER_PROJECT, the window's code's rank until INFRA-6648's
/// change to CompareRank, on the facts an evaluation of the state before posts (perProjectOf), and at the start on the
/// start's facts. A state's posts are the last evaluation's, so the replay reads the control whose facts are the posts'
/// facts: the state's own where its posts are new, and the last one where they are not. It is test metadata: no rule,
/// start or property of the model reads it.

/// The model's step with no explicit merge order, which TestVerdictAgreesWithTheModel samples: merge_window.qnt's
/// own `stepWith(false)`, the full model's step whose environment leaves out its four order events (addOrder,
/// completeIssue, failedOrdersRead and failedCompletionRead). It lists no action, so every other action the model
/// adds is sampled here; TestConflictOnlySampleTakesEveryNonOrderEvent requires that the sample takes each. It starts
/// under either rank setting (R19), as the full model's `settingsInit` does, written out here so that the start's
/// control can name the start's facts. The pipeline checks the full model, orders included.
module conflictOnlyWindow {
  import merge_window(PRS = Set(1, 2, 3, 4), HEADS = Set(1, 2, 3, 4, 5, 6, 7, 8)) as W from "../../../../../../tests/models/merge-window/merge_window"

  var perProject: W::PerProject

  action init = {
    nondet order = W::RANK_ORDERS.oneOf()
    val start = { ...W::initialFacts, rankOrder: order }
    all { W::state' = W::startState(start, List()), perProject' = W::perProjectAt(start) }
  }
  action step = all { W::stepWith(false), perProject' = W::perProjectOf(W::state) }
}

/// The model's start alone, under the default setting: the posts of the model's saved race
/// (tests/models/merge-window/traces/accepted-race.itf.json), which takes no evaluation and carries no perProject
/// of its own, so the replay reads this run's control of the start.
module modelStart {
  import merge_window(PRS = Set(1, 2, 3, 4), HEADS = Set(1, 2, 3, 4, 5, 6, 7, 8)) as W from "../../../../../../tests/models/merge-window/merge_window"

  var perProject: W::PerProject

  action init = all { W::init, perProject' = W::perProjectAt(W::initialFacts) }
  action step = all { W::stutter, perProject' = W::perProjectOf(W::state) }
}

/// Request 2 becomes a layer on 3's branch, in stack 1, and a later read of its stack is refused, then the
/// evaluator runs. Head 2 is Not judged on #2's stack, and #4, which conflicts with ready #2, is Not judged
/// on #2's state. Production keeps the refused read as the earlier stack with `stack` unread
/// (delivery/window_reconcile.go), which the replay projects.
module staleStackRead {
  import merge_window(PRS = Set(1, 2, 3, 4), HEADS = Set(1, 2, 3, 4, 5, 6, 7, 8)) as W from "../../../../../../tests/models/merge-window/merge_window"

  var phase: int
  var perProject: W::PerProject

  action init = all { W::init, phase' = 0, perProject' = W::perProjectAt(W::initialFacts) }
  action restackLayer = all { phase == 0, W::restack(2, "p3", 1, true), phase' = 1 }
  action refuseStackRead = all { phase == 1, W::failedRead(2, "stack", 1), phase' = 2 }
  action evaluatePass = all { phase == 2, W::evaluate, phase' = 3 }
  action idle = all { phase == 3, W::stutter, phase' = 3 }
  action step = all { any { restackLayer, refuseStackRead, evaluatePass, idle }, perProject' = W::perProjectOf(W::state) }
}

/// Tied tops at a shared head: #3 (P1 A U) and #4 (P1 B U) share head 3, both ready, at one priority and one
/// board place, so neither ranks above the other. #1 (P1 A B) and #2 (P1 B B) rank above both, in one board order
/// across projects (R1 of the window's spec at version 37), and head 3's change conflicts with heads 1 and 2. Each
/// top is held, so head 3 is held by #1 and #2.
module tiedTopsAtSharedHead {
  import merge_window(PRS = Set(1, 2, 3, 4), HEADS = Set(1, 2, 3, 4, 5, 6, 7, 8)) as W from "../../../../../../tests/models/merge-window/merge_window"

  pure val startFacts = { ...W::initialFacts,
    conflicts: Set((3, 1), (3, 2)),
    prs: W::initialFacts.prs
      .setBy(1, p => { ...p, approvals: Set(1), rank: { ...p.rank, priority: 1, project: "A", boardRank: "B" } })
      .setBy(2, p => { ...p, rank: { ...p.rank, priority: 1, project: "B", boardRank: "B" } })
      .setBy(3, p => { ...p, rank: { ...p.rank, priority: 1, project: "A", boardRank: "U" } })
      .setBy(4, p => { ...p, head: 3, factsHead: 3, checksHead: 3, approvals: Set(3),
        rank: { ...p.rank, priority: 1, project: "B", boardRank: "U" } }) }

  var phase: int
  var perProject: W::PerProject

  action init = all { W::state' = W::startState(startFacts, List()), phase' = 0, perProject' = W::perProjectAt(startFacts) }
  action evaluatePass = all { phase == 0, W::evaluate, phase' = 1 }
  action idle = all { phase == 1, W::stutter, phase' = 1 }
  action step = all { any { evaluatePass, idle }, perProject' = W::perProjectOf(W::state) }
}

/// Tied ranks in a native stack: #3 (P1 A U) is the lower layer of stack 1 and #4 (P1 B U), at its own head, is
/// the layer on #3's branch. Ready #4 lends its rank to #3, so #3 counts at P1 A U and P1 B U, two equal ranks of
/// two projects at one board place. #1 (P1 A U) and #2 (P1 B U) rank equal to both, so neither holds #3: #3 is free
/// though its change conflicts with heads 1 and 2.
module tiedTopsInAStack {
  import merge_window(PRS = Set(1, 2, 3, 4), HEADS = Set(1, 2, 3, 4, 5, 6, 7, 8)) as W from "../../../../../../tests/models/merge-window/merge_window"

  pure val startFacts = { ...W::initialFacts,
    conflicts: Set((3, 1), (3, 2)),
    prs: W::initialFacts.prs
      .setBy(1, p => { ...p, approvals: Set(1), rank: { ...p.rank, priority: 1, project: "A", boardRank: "U" } })
      .setBy(2, p => { ...p, rank: { ...p.rank, priority: 1, project: "B", boardRank: "U" } })
      .setBy(3, p => { ...p, stack: 1, rank: { ...p.rank, priority: 1, project: "A", boardRank: "U" } })
      .setBy(4, p => { ...p, baseRef: "p3", stack: 1, approvals: Set(4),
        rank: { ...p.rank, priority: 1, project: "B", boardRank: "U" } }) }

  var phase: int
  var perProject: W::PerProject

  action init = all { W::state' = W::startState(startFacts, List()), phase' = 0, perProject' = W::perProjectAt(startFacts) }
  action evaluatePass = all { phase == 0, W::evaluate, phase' = 1 }
  action idle = all { phase == 1, W::stutter, phase' = 1 }
  action step = all { any { evaluatePass, idle }, perProject' = W::perProjectOf(W::state) }
}

/// A holder's required check fails at its head while its approval stays: from the model's start, where
/// ready #2 holds #4, #2's check fails, then the evaluator runs. #2 is no longer ready, so #4 is free.
module failedHolderCheck {
  import merge_window(PRS = Set(1, 2, 3, 4), HEADS = Set(1, 2, 3, 4, 5, 6, 7, 8)) as W from "../../../../../../tests/models/merge-window/merge_window"

  var phase: int
  var perProject: W::PerProject

  action init = all { W::init, phase' = 0, perProject' = W::perProjectAt(W::initialFacts) }
  action failCheck = all { phase == 0, W::checks(2, true, true), phase' = 1 }
  action evaluatePass = all { phase == 1, W::evaluate, phase' = 2 }
  action idle = all { phase == 2, W::stutter, phase' = 2 }
  action step = all { any { failCheck, evaluatePass, idle }, perProject' = W::perProjectOf(W::state) }
}

/// A ready request enters the queue on its passing verdict, then the evaluator runs: from the model's start,
/// #2 (P1 A U) enters and its `enqueued` event is delivered. Head 2's verdict is queued; #4 (P1 A a), which
/// conflicts with #2, stays held by it; and #3 (P1 B U), of another project at #2's priority and board place,
/// whose head conflicts with #2's, is held by the queued #2, which does not rank above it: the window's spec, R25.
module queuedEntry {
  import merge_window(PRS = Set(1, 2, 3, 4), HEADS = Set(1, 2, 3, 4, 5, 6, 7, 8)) as W from "../../../../../../tests/models/merge-window/merge_window"

  var phase: int
  var perProject: W::PerProject

  action init = all { W::init, phase' = 0, perProject' = W::perProjectAt(W::initialFacts) }
  action enterQueue = all { phase == 0, W::enter(2, true), phase' = 1 }
  action evaluatePass = all { phase == 1, W::evaluate, phase' = 2 }
  action idle = all { phase == 2, W::stutter, phase' = 2 }
  action step = all { any { enterQueue, evaluatePass, idle }, perProject' = W::perProjectOf(W::state) }
}

/// A queued request and an unqueued alias at one head: #3 is queued at head 3, and #4, at head 3 too, is
/// ready and ranks above #3 (P0 A V against P1 B U), so #4 is the head's top. #1 (P0 A U, approved at its
/// head) ranks above #4, and head 3's change conflicts with head 1. #4 is held by #1 and #3 stays queued; the
/// head's one check passes for #3's stay in the queue (merge_window.qnt, evaluateHeadIn: a queued member
/// preserves the shared check's success), where a failing check would have GitHub eject #3.
module queuedAliasHeld {
  import merge_window(PRS = Set(1, 2, 3, 4), HEADS = Set(1, 2, 3, 4, 5, 6, 7, 8)) as W from "../../../../../../tests/models/merge-window/merge_window"

  pure val startFacts = { ...W::initialFacts,
    conflicts: Set((3, 1)),
    prs: W::initialFacts.prs
      .setBy(1, p => { ...p, approvals: Set(1) })
      .setBy(2, p => { ...p, approvals: Set() })
      .setBy(3, p => { ...p, queued: true })
      .setBy(4, p => { ...p, head: 3, factsHead: 3, checksHead: 3, approvals: Set(3),
        rank: { ...p.rank, priority: 0, project: "A", boardRank: "V" } }) }

  var phase: int
  var perProject: W::PerProject

  action init = all { W::state' = W::startState(startFacts, List(3)), phase' = 0, perProject' = W::perProjectAt(startFacts) }
  action evaluatePass = all { phase == 0, W::evaluate, phase' = 1 }
  action idle = all { phase == 1, W::stutter, phase' = 1 }
  action step = all { any { evaluatePass, idle }, perProject' = W::perProjectOf(W::state) }
}

/// A refused read of #2's issue link, then the evaluator runs: from the model's start, #2 is ready and
/// conflicts with #3 through the pair (3, 2) and with #4 through (4, 2), and its rank is no longer read,
/// so #3 and #4 are Not judged on #2's issue.
module issueReadRefused {
  import merge_window(PRS = Set(1, 2, 3, 4), HEADS = Set(1, 2, 3, 4, 5, 6, 7, 8)) as W from "../../../../../../tests/models/merge-window/merge_window"

  var phase: int
  var perProject: W::PerProject

  action init = all { W::init, phase' = 0, perProject' = W::perProjectAt(W::initialFacts) }
  action refuseIssueRead = all { phase == 0, W::failedRead(2, "issue", 1), phase' = 1 }
  action evaluatePass = all { phase == 1, W::evaluate, phase' = 2 }
  action idle = all { phase == 2, W::stutter, phase' = 2 }
  action step = all { any { refuseIssueRead, evaluatePass, idle }, perProject' = W::perProjectOf(W::state) }
}

/// A refused read of #2's checks, then the evaluator runs: from the model's start, #2 is approved at its
/// head, so its readiness needs its checks, and it becomes a holder whose state was not read. Head 2 is
/// Not judged on #2's own checks (R8: a request's own unread readiness fact joins its verdict's unread
/// facts), and #4, which conflicts with #2 through the pair (4, 2), is Not judged on #2's state.
module checksReadRefused {
  import merge_window(PRS = Set(1, 2, 3, 4), HEADS = Set(1, 2, 3, 4, 5, 6, 7, 8)) as W from "../../../../../../tests/models/merge-window/merge_window"

  var phase: int
  var perProject: W::PerProject

  action init = all { W::init, phase' = 0, perProject' = W::perProjectAt(W::initialFacts) }
  action refuseChecksRead = all { phase == 0, W::failedRead(2, "checks", 1), phase' = 1 }
  action evaluatePass = all { phase == 1, W::evaluate, phase' = 2 }
  action idle = all { phase == 2, W::stutter, phase' = 2 }
  action step = all { any { refuseChecksRead, evaluatePass, idle }, perProject' = W::perProjectOf(W::state) }
}

/// A refused read of #2's reviews, then the evaluator runs: from the model's start, #2 is approved at its
/// head, and its readiness reads its reviews before its approval and its checks (merge_window.qnt, readiness), so it
/// becomes a holder whose state was not read. Head 2 is Not judged on #2's own reviews (R8: a request's own unread
/// readiness fact joins its verdict's unread facts), and #4, which conflicts with #2 through the pair (4, 2), is Not
/// judged on #2's state.
module reviewsReadRefused {
  import merge_window(PRS = Set(1, 2, 3, 4), HEADS = Set(1, 2, 3, 4, 5, 6, 7, 8)) as W from "../../../../../../tests/models/merge-window/merge_window"

  var phase: int
  var perProject: W::PerProject

  action init = all { W::init, phase' = 0, perProject' = W::perProjectAt(W::initialFacts) }
  action refuseReviewsRead = all { phase == 0, W::failedRead(2, "reviews", 1), phase' = 1 }
  action evaluatePass = all { phase == 1, W::evaluate, phase' = 2 }
  action idle = all { phase == 2, W::stutter, phase' = 2 }
  action step = all { any { refuseReviewsRead, evaluatePass, idle }, perProject' = W::perProjectOf(W::state) }
}

/// A refused conflict answer for the pair (4, 2), then the evaluator runs: from the model's start, #2 is
/// ready and ranks above #4, and the one answer that would hold #4 by #2 failed, so #4 is Not judged on
/// that conflict.
module conflictAnswerRefused {
  import merge_window(PRS = Set(1, 2, 3, 4), HEADS = Set(1, 2, 3, 4, 5, 6, 7, 8)) as W from "../../../../../../tests/models/merge-window/merge_window"

  var phase: int
  var perProject: W::PerProject

  action init = all { W::init, phase' = 0, perProject' = W::perProjectAt(W::initialFacts) }
  action refuseConflictAnswer = all { phase == 0, W::failedRead(4, "conflict", 2), phase' = 1 }
  action evaluatePass = all { phase == 1, W::evaluate, phase' = 2 }
  action idle = all { phase == 2, W::stutter, phase' = 2 }
  action step = all { any { refuseConflictAnswer, evaluatePass, idle }, perProject' = W::perProjectOf(W::state) }
}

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
  var perProject: W::PerProject

  action init = all { W::state' = W::startState(startFacts, List()), phase' = 0, perProject' = W::perProjectAt(startFacts) }
  action evaluatePass = all { phase == 0, W::evaluate, phase' = 1 }
  action idle = all { phase == 1, W::stutter, phase' = 1 }
  action step = all { any { evaluatePass, idle }, perProject' = W::perProjectOf(W::state) }
}

/// A member's own unread delivery rank at a shared head: #4 is at head 2, which it shares with #2, approved
/// only at the older head 5, and the read of its issue link failed. #2, ready, is the head's top and is free.
/// #4 keeps its own verdict, Not judged on its issue, and head 2 fails (R8; merge_window.qnt, subjectUnread).
module sharedHeadOwnUnreadRank {
  import merge_window(PRS = Set(1, 2, 3, 4), HEADS = Set(1, 2, 3, 4, 5, 6, 7, 8)) as W from "../../../../../../tests/models/merge-window/merge_window"

  pure val startFacts = { ...W::initialFacts,
    prs: W::initialFacts.prs
      .setBy(4, p => { ...p, head: 2, factsHead: 2, checksHead: 2, rank: { ...p.rank, known: false, unread: "issue" } }) }

  var phase: int
  var perProject: W::PerProject

  action init = all { W::state' = W::startState(startFacts, List()), phase' = 0, perProject' = W::perProjectAt(startFacts) }
  action evaluatePass = all { phase == 0, W::evaluate, phase' = 1 }
  action idle = all { phase == 1, W::stutter, phase' = 1 }
  action step = all { any { evaluatePass, idle }, perProject' = W::perProjectOf(W::state) }
}

/// Priority before board rank within one project, under the default setting: #1 (P0 A V), approved at its head,
/// ranks above #2 (P1 A U) by priority, though #2's board place is earlier, and #2's change conflicts with #1's head,
/// so #2 is held by #1. A rank order that compares board rank before priority frees #2.
module priorityBeforeBoard {
  import merge_window(PRS = Set(1, 2, 3, 4), HEADS = Set(1, 2, 3, 4, 5, 6, 7, 8)) as W from "../../../../../../tests/models/merge-window/merge_window"

  pure val startFacts = { ...W::initialFacts,
    prs: W::initialFacts.prs
      .setBy(1, p => { ...p, approvals: Set(1), rank: { ...p.rank, priority: 0, project: "A", boardRank: "V" } }) }

  var phase: int
  var perProject: W::PerProject

  action init = all { W::state' = W::startState(startFacts, List()), phase' = 0, perProject' = W::perProjectAt(startFacts) }
  action evaluatePass = all { phase == 0, W::evaluate, phase' = 1 }
  action idle = all { phase == 1, W::stutter, phase' = 1 }
  action step = all { any { evaluatePass, idle }, perProject' = W::perProjectOf(W::state) }
}

/// Two projects' issues of one priority ranked apart by board rank, which the window's code cannot do until
/// INFRA-6648's change to CompareRank (Verification v28, c-conformance): from the model's start, #3's issue (P1 B)
/// moves to board place `V`, and the evaluator runs. #3's change conflicts with ready #2 (P1 A U), which ranks above
/// it in one board order across projects (R1), so #3 is held by #2, where the code ranks the two equal and frees #3,
/// the rank control's verdict. Then #2's required check fails and the evaluator runs again: #2 is no longer ready, and
/// #3 is free, a state after the known failure that the replay must still compare.
module crossProjectRankGap {
  import merge_window(PRS = Set(1, 2, 3, 4), HEADS = Set(1, 2, 3, 4, 5, 6, 7, 8)) as W from "../../../../../../tests/models/merge-window/merge_window"

  var phase: int
  var perProject: W::PerProject

  action init = all { W::init, phase' = 0, perProject' = W::perProjectAt(W::initialFacts) }
  action rerank = all { phase == 0, W::changeRank(3, 1, "V"), phase' = 1 }
  action evaluateRank = all { phase == 1, W::evaluate, phase' = 2 }
  action failHolderCheck = all { phase == 2, W::checks(2, true, true), phase' = 3 }
  action evaluateAgain = all { phase == 3, W::evaluate, phase' = 4 }
  action idle = all { phase == 4, W::stutter, phase' = 4 }
  action step = all {
    any { rerank, evaluateRank, failHolderCheck, evaluateAgain, idle },
    perProject' = W::perProjectOf(W::state),
  }
}
