/// Scripted runs of the merge-window model (tests/models/merge-window) that TestVerdictAgreesWithTheModel
/// replays, and the conflict-only sample it replays beside them. Each scripted module reaches one state that
/// a sampled trace need not reach, and each names it in a comment. Every state and every posted verdict in
/// these runs is the model's own, computed by merge_window.qnt: a module here chooses only the start and the
/// actions, in order, and adds no rule. `phase` orders the actions, so each run takes exactly one path.

/// The model's step with no explicit merge order, which TestVerdictAgreesWithTheModel samples: merge_window.qnt's
/// own `stepWith(false)`, the full model's step whose environment leaves out its four order events (addOrder,
/// completeIssue, failedOrdersRead and failedCompletionRead), since the window's runtime judges no explicit order
/// yet. It lists no action, so every other action the model adds is sampled here;
/// TestConflictOnlySampleTakesEveryNonOrderEvent requires that the sample takes each. The pipeline checks the
/// full model, orders included, and the replay fails on any order fact a trace carries.
module conflictOnlyWindow {
  import merge_window(PRS = Set(1, 2, 3, 4), HEADS = Set(1, 2, 3, 4, 5, 6, 7, 8)) as W from "../../../../../../tests/models/merge-window/merge_window"

  action init = W::init
  action step = W::stepWith(false)
}

/// Request 2 becomes a layer on 3's branch, in stack 1, and a later read of its stack is refused, then the
/// evaluator runs. Head 2 is Not judged on #2's stack, and #4, which conflicts with ready #2, is Not judged
/// on #2's state. Production keeps the refused read as the earlier stack with `stack` unread
/// (delivery/window_reconcile.go), which the replay projects.
module staleStackRead {
  import merge_window(PRS = Set(1, 2, 3, 4), HEADS = Set(1, 2, 3, 4, 5, 6, 7, 8)) as W from "../../../../../../tests/models/merge-window/merge_window"

  var phase: int

  action init = all { W::init, phase' = 0 }
  action restackLayer = all { phase == 0, W::restack(2, "p3", 1, true), phase' = 1 }
  action refuseStackRead = all { phase == 1, W::failedRead(2, "stack", 1), phase' = 2 }
  action evaluatePass = all { phase == 2, W::evaluate, phase' = 3 }
  action idle = all { phase == 3, W::stutter, phase' = 3 }
  action step = any { restackLayer, refuseStackRead, evaluatePass, idle }
}

/// Tied tops at a shared head: #3 (P1 A U) and #4 (P1 B U) share head 3, both ready, and neither ranks
/// above the other. #1 (P1 A B) ranks above #3 only and #2 (P1 B B) above #4 only, and head 3's change
/// conflicts with heads 1 and 2. Each top is held, so head 3 is held by #1 and #2.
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

  action init = all { W::state' = W::startState(startFacts, List()), phase' = 0 }
  action evaluatePass = all { phase == 0, W::evaluate, phase' = 1 }
  action idle = all { phase == 1, W::stutter, phase' = 1 }
  action step = any { evaluatePass, idle }
}

/// Tied ranks in a native stack: the ranks of the module above, but #3 is the lower layer of stack 1 and
/// #4, at its own head, is the layer on #3's branch. Ready #4 lends its rank to #3, so #3 counts at
/// P1 A U and P1 B U, and neither #1 nor #2 ranks above both: #3 is free though its change conflicts with
/// heads 1 and 2.
module tiedTopsInAStack {
  import merge_window(PRS = Set(1, 2, 3, 4), HEADS = Set(1, 2, 3, 4, 5, 6, 7, 8)) as W from "../../../../../../tests/models/merge-window/merge_window"

  pure val startFacts = { ...W::initialFacts,
    conflicts: Set((3, 1), (3, 2)),
    prs: W::initialFacts.prs
      .setBy(1, p => { ...p, approvals: Set(1), rank: { ...p.rank, priority: 1, project: "A", boardRank: "B" } })
      .setBy(2, p => { ...p, rank: { ...p.rank, priority: 1, project: "B", boardRank: "B" } })
      .setBy(3, p => { ...p, stack: 1, rank: { ...p.rank, priority: 1, project: "A", boardRank: "U" } })
      .setBy(4, p => { ...p, baseRef: "p3", stack: 1, approvals: Set(4),
        rank: { ...p.rank, priority: 1, project: "B", boardRank: "U" } }) }

  var phase: int

  action init = all { W::state' = W::startState(startFacts, List()), phase' = 0 }
  action evaluatePass = all { phase == 0, W::evaluate, phase' = 1 }
  action idle = all { phase == 1, W::stutter, phase' = 1 }
  action step = any { evaluatePass, idle }
}

/// A holder's required check fails at its head while its approval stays: from the model's start, where
/// ready #2 holds #4, #2's check fails, then the evaluator runs. #2 is no longer ready, so #4 is free.
module failedHolderCheck {
  import merge_window(PRS = Set(1, 2, 3, 4), HEADS = Set(1, 2, 3, 4, 5, 6, 7, 8)) as W from "../../../../../../tests/models/merge-window/merge_window"

  var phase: int

  action init = all { W::init, phase' = 0 }
  action failCheck = all { phase == 0, W::checks(2, true, true), phase' = 1 }
  action evaluatePass = all { phase == 1, W::evaluate, phase' = 2 }
  action idle = all { phase == 2, W::stutter, phase' = 2 }
  action step = any { failCheck, evaluatePass, idle }
}

/// A ready request enters the queue on its passing verdict, then the evaluator runs: from the model's start,
/// #2 (P1 A U) enters and its `enqueued` event is delivered. Head 2's verdict is queued; #4 (P1 A a), which
/// conflicts with #2, stays held by it; and #3 (P1 B U), of another project at #2's priority, whose head
/// conflicts with #2's, is held by the queued #2, which does not rank above it: the window's spec, R25.
module queuedEntry {
  import merge_window(PRS = Set(1, 2, 3, 4), HEADS = Set(1, 2, 3, 4, 5, 6, 7, 8)) as W from "../../../../../../tests/models/merge-window/merge_window"

  var phase: int

  action init = all { W::init, phase' = 0 }
  action enterQueue = all { phase == 0, W::enter(2, true), phase' = 1 }
  action evaluatePass = all { phase == 1, W::evaluate, phase' = 2 }
  action idle = all { phase == 2, W::stutter, phase' = 2 }
  action step = any { enterQueue, evaluatePass, idle }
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

  action init = all { W::state' = W::startState(startFacts, List(3)), phase' = 0 }
  action evaluatePass = all { phase == 0, W::evaluate, phase' = 1 }
  action idle = all { phase == 1, W::stutter, phase' = 1 }
  action step = any { evaluatePass, idle }
}

/// A refused read of #2's issue link, then the evaluator runs: from the model's start, #2 is ready and
/// conflicts with #3 through the pair (3, 2) and with #4 through (4, 2), and its rank is no longer read,
/// so #3 and #4 are Not judged on #2's issue.
module issueReadRefused {
  import merge_window(PRS = Set(1, 2, 3, 4), HEADS = Set(1, 2, 3, 4, 5, 6, 7, 8)) as W from "../../../../../../tests/models/merge-window/merge_window"

  var phase: int

  action init = all { W::init, phase' = 0 }
  action refuseIssueRead = all { phase == 0, W::failedRead(2, "issue", 1), phase' = 1 }
  action evaluatePass = all { phase == 1, W::evaluate, phase' = 2 }
  action idle = all { phase == 2, W::stutter, phase' = 2 }
  action step = any { refuseIssueRead, evaluatePass, idle }
}

/// A refused read of #2's checks, then the evaluator runs: from the model's start, #2 is approved at its
/// head, so its readiness needs its checks, and it becomes a holder whose state was not read. Head 2 is
/// Not judged on #2's own checks (R8: a request's own unread readiness fact joins its verdict's unread
/// facts), and #4, which conflicts with #2 through the pair (4, 2), is Not judged on #2's state.
module checksReadRefused {
  import merge_window(PRS = Set(1, 2, 3, 4), HEADS = Set(1, 2, 3, 4, 5, 6, 7, 8)) as W from "../../../../../../tests/models/merge-window/merge_window"

  var phase: int

  action init = all { W::init, phase' = 0 }
  action refuseChecksRead = all { phase == 0, W::failedRead(2, "checks", 1), phase' = 1 }
  action evaluatePass = all { phase == 1, W::evaluate, phase' = 2 }
  action idle = all { phase == 2, W::stutter, phase' = 2 }
  action step = any { refuseChecksRead, evaluatePass, idle }
}

/// A refused conflict answer for the pair (4, 2), then the evaluator runs: from the model's start, #2 is
/// ready and ranks above #4, and the one answer that would hold #4 by #2 failed, so #4 is Not judged on
/// that conflict.
module conflictAnswerRefused {
  import merge_window(PRS = Set(1, 2, 3, 4), HEADS = Set(1, 2, 3, 4, 5, 6, 7, 8)) as W from "../../../../../../tests/models/merge-window/merge_window"

  var phase: int

  action init = all { W::init, phase' = 0 }
  action refuseConflictAnswer = all { phase == 0, W::failedRead(4, "conflict", 2), phase' = 1 }
  action evaluatePass = all { phase == 1, W::evaluate, phase' = 2 }
  action idle = all { phase == 2, W::stutter, phase' = 2 }
  action step = any { refuseConflictAnswer, evaluatePass, idle }
}

/// A member's own unread checks at a shared head: #3 is approved at head 2, which it shares with #2, and the
/// read of its checks failed, so it is not ready; #2, ready, is the head's top and is free. #3 keeps its own
/// verdict, Not judged on its checks, and head 2 fails (R8; merge_window.qnt, subjectUnread).
module sharedHeadOwnUnreadChecks {
  import merge_window(PRS = Set(1, 2, 3, 4), HEADS = Set(1, 2, 3, 4, 5, 6, 7, 8)) as W from "../../../../../../tests/models/merge-window/merge_window"

  pure val startFacts = { ...W::initialFacts,
    prs: W::initialFacts.prs
      .setBy(3, p => { ...p, head: 2, factsHead: 2, checksHead: 2, approvals: Set(2), unread: Set("checks") }) }

  var phase: int

  action init = all { W::state' = W::startState(startFacts, List()), phase' = 0 }
  action evaluatePass = all { phase == 0, W::evaluate, phase' = 1 }
  action idle = all { phase == 1, W::stutter, phase' = 1 }
  action step = any { evaluatePass, idle }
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

  action init = all { W::state' = W::startState(startFacts, List()), phase' = 0 }
  action evaluatePass = all { phase == 0, W::evaluate, phase' = 1 }
  action idle = all { phase == 1, W::stutter, phase' = 1 }
  action step = any { evaluatePass, idle }
}
