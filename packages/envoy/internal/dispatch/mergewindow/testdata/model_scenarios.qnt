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

/// The model's start alone: the posts of the model's saved race
/// (tests/models/merge-window/traces/accepted-race.itf.json), which takes no evaluation and carries no rankControl
/// of its own, so the replay reads this run's control of the start.
module modelStart {
  import merge_window(PRS = Set(1, 2, 3, 4), HEADS = Set(1, 2, 3, 4, 5, 6, 7, 8)) as W from "../../../../../../tests/models/merge-window/merge_window"

  var rankControl: W::RankControl

  action init = all { W::init, rankControl' = W::rankControlAt(W::initialFacts) }
  action step = all { W::stutter, rankControl' = W::rankControlOf(W::state) }
}

/// Request 2 becomes a layer on 3's branch, in stack 1, and a later read of its stack is refused, then the
/// evaluator runs. Head 2 is Not judged on #2's stack, and #4, which conflicts with ready #2, is Not judged
/// on #2's state. Production keeps the refused read as the earlier stack with `stack` unread
/// (delivery/window_reconcile.go), which the replay projects.
module staleStackRead {
  import merge_window(PRS = Set(1, 2, 3, 4), HEADS = Set(1, 2, 3, 4, 5, 6, 7, 8)) as W from "../../../../../../tests/models/merge-window/merge_window"

  var phase: int
  var rankControl: W::RankControl

  action init = all { W::init, phase' = 0, rankControl' = W::rankControlAt(W::initialFacts) }
  action restackLayer = all { phase == 0, W::restack(2, "p3", 1, true), phase' = 1 }
  action refuseStackRead = all { phase == 1, W::failedRead(2, "stack", 1), phase' = 2 }
  action evaluatePass = all { phase == 2, W::evaluate, phase' = 3 }
  action idle = all { phase == 3, W::stutter, phase' = 3 }
  action step = all { any { restackLayer, refuseStackRead, evaluatePass, idle }, rankControl' = W::rankControlOf(W::state) }
}

/// Tied tops at a shared head: #3 (P1 A U) and #4, a pull request of #3's issue (EXAMPLE-1), share head 3, both ready,
/// so neither ranks above the other: two pull requests of one issue rank equal (R1 at version 41). #1 (P1 A B) and #2
/// (P1 B B) rank above both, in one board order across projects (R1), and head 3's change conflicts with heads 1 and 2.
/// Each top is held, so head 3 is held by #1 and #2.
module tiedTopsAtSharedHead {
  import merge_window(PRS = Set(1, 2, 3, 4), HEADS = Set(1, 2, 3, 4, 5, 6, 7, 8)) as W from "../../../../../../tests/models/merge-window/merge_window"

  pure val startFacts = { ...W::initialFacts,
    conflicts: Set((3, 1), (3, 2)),
    prs: W::initialFacts.prs
      .setBy(1, p => { ...p, approvals: Set(1), rank: { ...p.rank, priority: 1, project: "A", boardRank: "B" } })
      .setBy(2, p => { ...p, rank: { ...p.rank, priority: 1, project: "B", boardRank: "B" } })
      .setBy(3, p => { ...p, rank: { ...p.rank, priority: 1, project: "A", boardRank: "U" } })
      .setBy(4, p => { ...p, head: 3, factsHead: 3, checksHead: 3, approvals: Set(3),
        rank: { ...p.rank, priority: 1, project: "A", boardRank: "U", issueKey: "EXAMPLE-1" } }) }

  var phase: int
  var rankControl: W::RankControl

  action init = all { W::state' = W::startState(startFacts, List()), phase' = 0, rankControl' = W::rankControlAt(startFacts) }
  action evaluatePass = all { phase == 0, W::evaluate, phase' = 1 }
  action idle = all { phase == 1, W::stutter, phase' = 1 }
  action step = all { any { evaluatePass, idle }, rankControl' = W::rankControlOf(W::state) }
}

/// The shared-layer facts of merge_window_checks.qnt: #3 and #4 share head 4, #3 is the lower layer of
/// #2's read stack, and ready #2 would hold ready #4 by rank and conflict. The shared-head stack join
/// excludes #2, so both members at head 4 are free. Restacking #2 onto the trunk removes the join,
/// and the next evaluation holds both members by #2. No verdict or stack rule is defined here.
module sharedHeadStackJoin {
  import merge_window(PRS = Set(1, 2, 3, 4), HEADS = Set(1, 2, 3, 4, 5, 6, 7, 8)) as W from "../../../../../../tests/models/merge-window/merge_window"

  pure val startFacts = { ...W::initialFacts,
    conflicts: Set((4, 2)),
    prs: W::initialFacts.prs
      .setBy(1, p => { ...p, status: "closed" })
      .setBy(2, p => { ...p, baseRef: "p3", stack: 1, rank: W::rank(1, "A", "U") })
      .setBy(3, p => { ...p, head: 4, factsHead: 4, checksHead: 4, approvals: Set(3), rank: W::rank(1, "B", "U") })
      .setBy(4, p => { ...p, approvals: Set(4, 5), rank: { ...W::noPriority, issueKey: "ACME-3", boardRank: "V" } }) }

  var phase: int
  var rankControl: W::RankControl

  action init = all { W::state' = W::startState(startFacts, List()), phase' = 0, rankControl' = W::rankControlAt(startFacts) }
  action evaluateJoin = all { phase == 0, W::evaluate, phase' = 1 }
  action removeJoin = all { phase == 1, W::restack(2, "main", 0, true), phase' = 2 }
  action evaluateApart = all { phase == 2, W::evaluate, phase' = 3 }
  action idle = all { phase == 3, W::stutter, phase' = 3 }
  action step = all { any { evaluateJoin, removeJoin, evaluateApart, idle }, rankControl' = W::rankControlOf(W::state) }
}

/// Tied ranks in a native stack: #3 (P1 B U), a pull request of #2's issue (ACME-2), is the lower layer of stack 1 and
/// #4, a pull request of #1's issue (ACME-1, P1 A U), at its own head, is the layer on #3's branch. Ready #4 lends its
/// rank to #3, so #3 counts at #1's rank, which strictly dominates its own at one board place, since ACME-1 was
/// created first (R1 at version 41). #1 ranks equal to that rank and #2 below it, so neither holds #3: #3 is free
/// though its change conflicts with heads 1 and 2, where at its own rank #1 would hold it.
module tiedTopsInAStack {
  import merge_window(PRS = Set(1, 2, 3, 4), HEADS = Set(1, 2, 3, 4, 5, 6, 7, 8)) as W from "../../../../../../tests/models/merge-window/merge_window"

  pure val startFacts = { ...W::initialFacts,
    conflicts: Set((3, 1), (3, 2)),
    prs: W::initialFacts.prs
      .setBy(1, p => { ...p, approvals: Set(1), rank: { ...p.rank, priority: 1, project: "A", boardRank: "U" } })
      .setBy(2, p => { ...p, rank: { ...p.rank, priority: 1, project: "B", boardRank: "U" } })
      .setBy(3, p => { ...p, stack: 1, rank: { ...p.rank, priority: 1, project: "B", boardRank: "U", issueKey: "ACME-2" } })
      .setBy(4, p => { ...p, baseRef: "p3", stack: 1, approvals: Set(4),
        rank: { ...p.rank, priority: 1, project: "A", boardRank: "U", issueKey: "ACME-1" } }) }

  var phase: int
  var rankControl: W::RankControl

  action init = all { W::state' = W::startState(startFacts, List()), phase' = 0, rankControl' = W::rankControlAt(startFacts) }
  action evaluatePass = all { phase == 0, W::evaluate, phase' = 1 }
  action idle = all { phase == 1, W::stutter, phase' = 1 }
  action step = all { any { evaluatePass, idle }, rankControl' = W::rankControlOf(W::state) }
}

/// A holder's required check fails at its head while its approval stays: from the model's start, but for #1's
/// approval, which is dropped, ready #2 holds #4, #2's check fails, then the evaluator runs. #2 is no longer
/// ready, so #4 is free. Without that drop, the planted fault code-approval-alone counts #1's stale approval as
/// ready at the start, and the replay ends there, before the failed check this scenario exists to reach.
module failedHolderCheck {
  import merge_window(PRS = Set(1, 2, 3, 4), HEADS = Set(1, 2, 3, 4, 5, 6, 7, 8)) as W from "../../../../../../tests/models/merge-window/merge_window"

  pure val startFacts = { ...W::initialFacts, prs: W::initialFacts.prs.setBy(1, p => { ...p, approvals: Set() }) }

  var phase: int
  var rankControl: W::RankControl

  action init = all { W::state' = W::startState(startFacts, List()), phase' = 0, rankControl' = W::rankControlAt(startFacts) }
  action failCheck = all { phase == 0, W::checks(2, true, true), phase' = 1 }
  action evaluatePass = all { phase == 1, W::evaluate, phase' = 2 }
  action idle = all { phase == 2, W::stutter, phase' = 2 }
  action step = all { any { failCheck, evaluatePass, idle }, rankControl' = W::rankControlOf(W::state) }
}

/// A ready request enters the queue on its passing verdict, then the evaluator runs: #2 (P1 A U) enters and its
/// `enqueued` event is delivered. Head 2's verdict is queued; #4 (P1 A a), which conflicts with #2, stays held by it;
/// and #3 (P1 B U), of another project at #2's priority and board place, whose head conflicts with #2's, is held by the
/// queued #2, which does not rank above it: the window's spec, R25. The start is the model's, but for #3's issue, the
/// issue A, which was created before #2's ACME-2, so #3 ranks above #2 at their one board place (R1 at version 41).
module queuedEntry {
  import merge_window(PRS = Set(1, 2, 3, 4), HEADS = Set(1, 2, 3, 4, 5, 6, 7, 8)) as W from "../../../../../../tests/models/merge-window/merge_window"

  pure val startFacts = { ...W::initialFacts, prs: W::initialFacts.prs.setBy(3, p => { ...p, rank: { ...p.rank, issueKey: "A" } }) }

  var phase: int
  var rankControl: W::RankControl

  action init = all { W::state' = W::startState(startFacts, List()), phase' = 0, rankControl' = W::rankControlAt(startFacts) }
  action enterQueue = all { phase == 0, W::enter(2, true), phase' = 1 }
  action evaluatePass = all { phase == 1, W::evaluate, phase' = 2 }
  action idle = all { phase == 2, W::stutter, phase' = 2 }
  action step = all { any { enterQueue, evaluatePass, idle }, rankControl' = W::rankControlOf(W::state) }
}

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

/// A refused read of #2's issue link, then the evaluator runs: from the model's start, #2 is ready and
/// conflicts with #3 through the pair (3, 2) and with #4 through (4, 2), and its rank is no longer read,
/// so #3 and #4 are Not judged on #2's issue.
module issueReadRefused {
  import merge_window(PRS = Set(1, 2, 3, 4), HEADS = Set(1, 2, 3, 4, 5, 6, 7, 8)) as W from "../../../../../../tests/models/merge-window/merge_window"

  var phase: int
  var rankControl: W::RankControl

  action init = all { W::init, phase' = 0, rankControl' = W::rankControlAt(W::initialFacts) }
  action refuseIssueRead = all { phase == 0, W::failedRead(2, "issue", 1), phase' = 1 }
  action evaluatePass = all { phase == 1, W::evaluate, phase' = 2 }
  action idle = all { phase == 2, W::stutter, phase' = 2 }
  action step = all { any { refuseIssueRead, evaluatePass, idle }, rankControl' = W::rankControlOf(W::state) }
}

/// A refused read of #2's checks, then the evaluator runs: from the model's start, #2 is approved at its
/// head, so its readiness needs its checks, and it becomes a holder whose state was not read. Head 2 is
/// Not judged on #2's own checks (R8: a request's own unread readiness fact joins its verdict's unread
/// facts), and #4, which conflicts with #2 through the pair (4, 2), is Not judged on #2's state.
module checksReadRefused {
  import merge_window(PRS = Set(1, 2, 3, 4), HEADS = Set(1, 2, 3, 4, 5, 6, 7, 8)) as W from "../../../../../../tests/models/merge-window/merge_window"

  var phase: int
  var rankControl: W::RankControl

  action init = all { W::init, phase' = 0, rankControl' = W::rankControlAt(W::initialFacts) }
  action refuseChecksRead = all { phase == 0, W::failedRead(2, "checks", 1), phase' = 1 }
  action evaluatePass = all { phase == 1, W::evaluate, phase' = 2 }
  action idle = all { phase == 2, W::stutter, phase' = 2 }
  action step = all { any { refuseChecksRead, evaluatePass, idle }, rankControl' = W::rankControlOf(W::state) }
}

/// A refused read of #2's reviews, then the evaluator runs: from the model's start, #2 is approved at its
/// head, and its readiness reads its reviews before its approval and its checks (merge_window.qnt, readiness), so it
/// becomes a holder whose state was not read. Head 2 is Not judged on #2's own reviews (R8: a request's own unread
/// readiness fact joins its verdict's unread facts), and #4, which conflicts with #2 through the pair (4, 2), is Not
/// judged on #2's state.
module reviewsReadRefused {
  import merge_window(PRS = Set(1, 2, 3, 4), HEADS = Set(1, 2, 3, 4, 5, 6, 7, 8)) as W from "../../../../../../tests/models/merge-window/merge_window"

  var phase: int
  var rankControl: W::RankControl

  action init = all { W::init, phase' = 0, rankControl' = W::rankControlAt(W::initialFacts) }
  action refuseReviewsRead = all { phase == 0, W::failedRead(2, "reviews", 1), phase' = 1 }
  action evaluatePass = all { phase == 1, W::evaluate, phase' = 2 }
  action idle = all { phase == 2, W::stutter, phase' = 2 }
  action step = all { any { refuseReviewsRead, evaluatePass, idle }, rankControl' = W::rankControlOf(W::state) }
}

/// A refused conflict answer for the pair (4, 2), then the evaluator runs: from the model's start, #2 is
/// ready and ranks above #4, and the one answer that would hold #4 by #2 failed, so #4 is Not judged on
/// that conflict.
module conflictAnswerRefused {
  import merge_window(PRS = Set(1, 2, 3, 4), HEADS = Set(1, 2, 3, 4, 5, 6, 7, 8)) as W from "../../../../../../tests/models/merge-window/merge_window"

  var phase: int
  var rankControl: W::RankControl

  action init = all { W::init, phase' = 0, rankControl' = W::rankControlAt(W::initialFacts) }
  action refuseConflictAnswer = all { phase == 0, W::failedRead(4, "conflict", 2), phase' = 1 }
  action evaluatePass = all { phase == 1, W::evaluate, phase' = 2 }
  action idle = all { phase == 2, W::stutter, phase' = 2 }
  action step = all { any { refuseConflictAnswer, evaluatePass, idle }, rankControl' = W::rankControlOf(W::state) }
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
  var rankControl: W::RankControl

  action init = all { W::state' = W::startState(startFacts, List()), phase' = 0, rankControl' = W::rankControlAt(startFacts) }
  action evaluatePass = all { phase == 0, W::evaluate, phase' = 1 }
  action idle = all { phase == 1, W::stutter, phase' = 1 }
  action step = all { any { evaluatePass, idle }, rankControl' = W::rankControlOf(W::state) }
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
  var rankControl: W::RankControl

  action init = all { W::state' = W::startState(startFacts, List()), phase' = 0, rankControl' = W::rankControlAt(startFacts) }
  action evaluatePass = all { phase == 0, W::evaluate, phase' = 1 }
  action idle = all { phase == 1, W::stutter, phase' = 1 }
  action step = all { any { evaluatePass, idle }, rankControl' = W::rankControlOf(W::state) }
}

/// Board rank before priority within one project (R1 at version 41), which the old comparator does not give
/// (Verification v33, c-conformance): #1 (P0 A V), approved at its head, ranks
/// below #2 (P1 A U) by board rank, though above it by priority, and #2's change conflicts with #1's head, so #2 is
/// free. The code orders by priority first, holds #2 by #1, and gives the rank control's verdict.
module boardBeforePriority {
  import merge_window(PRS = Set(1, 2, 3, 4), HEADS = Set(1, 2, 3, 4, 5, 6, 7, 8)) as W from "../../../../../../tests/models/merge-window/merge_window"

  pure val startFacts = { ...W::initialFacts,
    prs: W::initialFacts.prs
      .setBy(1, p => { ...p, approvals: Set(1), rank: { ...p.rank, priority: 0, project: "A", boardRank: "V" } }) }

  var phase: int
  var rankControl: W::RankControl

  action init = all { W::state' = W::startState(startFacts, List()), phase' = 0, rankControl' = W::rankControlAt(startFacts) }
  action evaluatePass = all { phase == 0, W::evaluate, phase' = 1 }
  action idle = all { phase == 1, W::stutter, phase' = 1 }
  action step = all { any { evaluatePass, idle }, rankControl' = W::rankControlOf(W::state) }
}

/// Board order within one project at one priority, which the model and the window's code give alike: from the
/// model's start, the evaluator runs, and #4 (P1 A a), whose change conflicts with ready #2 (P1 A U), is held by #2.
/// A rank order that puts two issues of one project against their board order frees #4 (the planted fault
/// code-board-order-reversed).
module boardOrderInProject {
  import merge_window(PRS = Set(1, 2, 3, 4), HEADS = Set(1, 2, 3, 4, 5, 6, 7, 8)) as W from "../../../../../../tests/models/merge-window/merge_window"

  var phase: int
  var rankControl: W::RankControl

  action init = all { W::init, phase' = 0, rankControl' = W::rankControlAt(W::initialFacts) }
  action evaluatePass = all { phase == 0, W::evaluate, phase' = 1 }
  action idle = all { phase == 1, W::stutter, phase' = 1 }
  action step = all { any { evaluatePass, idle }, rankControl' = W::rankControlOf(W::state) }
}

/// Two projects' issues of one priority ranked apart by board rank, which the old comparator cannot do
/// (Verification v33, c-conformance): from the model's start, #3's issue (P1 B)
/// moves to board place `V`, and the evaluator runs. #3's change conflicts with ready #2 (P1 A U), which ranks above
/// it in one board order across projects (R1), so #3 is held by #2, where the code ranks the two equal and frees #3,
/// the rank control's verdict. Then #2's required check fails and the evaluator runs again: #2 is no longer ready, and
/// #3 is free, a state after the known failure that the replay must still compare.
module crossProjectRankGap {
  import merge_window(PRS = Set(1, 2, 3, 4), HEADS = Set(1, 2, 3, 4, 5, 6, 7, 8)) as W from "../../../../../../tests/models/merge-window/merge_window"

  var phase: int
  var rankControl: W::RankControl

  action init = all { W::init, phase' = 0, rankControl' = W::rankControlAt(W::initialFacts) }
  action rerank = all { phase == 0, W::changeRank(3, 1, "V"), phase' = 1 }
  action evaluateRank = all { phase == 1, W::evaluate, phase' = 2 }
  action failHolderCheck = all { phase == 2, W::checks(2, true, true), phase' = 3 }
  action evaluateAgain = all { phase == 3, W::evaluate, phase' = 4 }
  action idle = all { phase == 4, W::stutter, phase' = 4 }
  action step = all {
    any { rerank, evaluateRank, failHolderCheck, evaluateAgain, idle },
    rankControl' = W::rankControlOf(W::state),
  }
}

/// An unfinished blocked_by prerequisite ranked up to the issue it blocks (R19 at version 41), which the old
/// comparator cannot do (Verification v33, c-conformance): from the model's start,
/// #4's issue (ACME-3, board a) becomes a start prerequisite of #1's issue (ACME-1, board B), #4 is approved at its
/// head, and the evaluator runs. #4 ranks at #1's board place, above #2 (board U), so #2, whose head #4's change
/// conflicts with, holds nothing of it, and #4 is free; the code ranks #4 at its own board place, holds it by #2,
/// and gives the rank control's verdict.
module blockedByRaised {
  import merge_window(PRS = Set(1, 2, 3, 4), HEADS = Set(1, 2, 3, 4, 5, 6, 7, 8)) as W from "../../../../../../tests/models/merge-window/merge_window"

  var phase: int
  var rankControl: W::RankControl

  action init = all { W::init, phase' = 0, rankControl' = W::rankControlAt(W::initialFacts) }
  action block = all { phase == 0, W::changeBlocking(4, 1, false), phase' = 1 }
  action approvePrerequisite = all { phase == 1, W::approve(4, true), phase' = 2 }
  action evaluatePass = all { phase == 2, W::evaluate, phase' = 3 }
  action idle = all { phase == 3, W::stutter, phase' = 3 }
  action step = all { any { block, approvePrerequisite, evaluatePass, idle }, rankControl' = W::rankControlOf(W::state) }
}

/// A complete repository read ages to the bound and then past it. At the bound #4 is still held by #2.
/// A cap is configured before the next gap, so the give-way must bypass it too. The reconcile renews the
/// complete read, and the next evaluation holds #4 again under the cap.
module readGapRecovery {
  import merge_window(PRS = Set(1, 2, 3, 4), HEADS = Set(1, 2, 3, 4, 5, 6, 7, 8)) as W from "../../../../../../tests/models/merge-window/merge_window"

  var phase: int
  var rankControl: W::RankControl

  action init = all { W::init, phase' = 0, rankControl' = W::rankControlAt(W::initialFacts) }
  action ageToBound = all { phase == 0, W::readGap, phase' = 1 }
  action evaluateAtBound = all { phase == 1, W::evaluate, phase' = 2 }
  action capRepository = all { phase == 2, W::configureCap(1), phase' = 3 }
  action agePastBound = all { phase == 3, W::readGap, phase' = 4 }
  action evaluatePastBound = all { phase == 4, W::evaluate, phase' = 5 }
  action readRepository = all { phase == 5, W::reconcile, phase' = 6 }
  action evaluateRenewedRead = all { phase == 6, W::evaluate, phase' = 7 }
  action idle = all { phase == 7, W::stutter, phase' = 7 }
  action step = all {
    any { ageToBound, evaluateAtBound, capRepository, agePastBound, evaluatePastBound, readRepository, evaluateRenewedRead, idle },
    rankControl' = W::rankControlOf(W::state),
  }
}

/// A repository never read completely is Not judged before and at the bound, gives way past it, and
/// returns to ordinary verdicts after the reconcile's first complete read (neverReadRepositoryTest).
module neverReadRecovery {
  import merge_window(PRS = Set(1, 2, 3, 4), HEADS = Set(1, 2, 3, 4, 5, 6, 7, 8)) as W from "../../../../../../tests/models/merge-window/merge_window"

  pure val startFacts = { ...W::initialFacts, everRead: false }

  var phase: int
  var rankControl: W::RankControl

  action init = all { W::state' = W::startState(startFacts, List()), phase' = 0, rankControl' = W::rankControlAt(startFacts) }
  action ageToBound = all { phase == 0, W::readGap, phase' = 1 }
  action evaluateAtBound = all { phase == 1, W::evaluate, phase' = 2 }
  action agePastBound = all { phase == 2, W::readGap, phase' = 3 }
  action evaluatePastBound = all { phase == 3, W::evaluate, phase' = 4 }
  action readRepository = all { phase == 4, W::reconcile, phase' = 5 }
  action evaluateFirstRead = all { phase == 5, W::evaluate, phase' = 6 }
  action idle = all { phase == 6, W::stutter, phase' = 6 }
  action step = all {
    any { ageToBound, evaluateAtBound, agePastBound, evaluatePastBound, readRepository, evaluateFirstRead, idle },
    rankControl' = W::rankControlOf(W::state),
  }
}

/// capStackTest's unapproved lower layer: ready #2 at board B is stacked on unapproved #1 at board V,
/// so #2 waits for layer #1 under a cap of 1. It takes no place and counts above no one; ready #3 at
/// board U takes the place (capBlockedLayerCountsAboveNoOneTest). Every check is passed at its head.
module capLayerWait {
  import merge_window(PRS = Set(1, 2, 3, 4), HEADS = Set(1, 2, 3, 4, 5, 6, 7, 8)) as W from "../../../../../../tests/models/merge-window/merge_window"

  pure val startFacts = { ...W::initialFacts,
    conflicts: Set(), queueCap: 1,
    prs: W::initialFacts.prs
      .setBy(1, p => { ...p, stack: 1, approvals: Set(), rank: { ...p.rank, priority: 1, boardRank: "V" } })
      .setBy(2, p => { ...p, stack: 1, baseRef: "p1", rank: { ...p.rank, priority: 0, boardRank: "B" } })
      .setBy(4, p => { ...p, status: "closed" }) }

  var phase: int
  var rankControl: W::RankControl

  action init = all { W::state' = W::startState(startFacts, List()), phase' = 0, rankControl' = W::rankControlAt(startFacts) }
  action evaluatePass = all { phase == 0, W::evaluate, phase' = 1 }
  action idle = all { phase == 1, W::stutter, phase' = 1 }
  action step = all { any { evaluatePass, idle }, rankControl' = W::rankControlOf(W::state) }
}

/// An unqueued holder's head conflicts with the base, then no longer does (baseConflictUnqueuedTest and
/// baseConflictClearedTest): from the model's start, GitHub answers that ready #2's head conflicts with the base and
/// the evaluator runs. #2 is not ready, with nothing unread, so it holds nothing: #4, whose change conflicts with
/// head 2, is free, and #2's own verdict is free too. Then #3's required check fails, an event that changes no hold
/// (no change conflicts with head 3), so the posts after the clear differ from the start's. The conflict clears, the
/// evaluator runs, and #2 holds #4 again.
module baseConflictHolderCleared {
  import merge_window(PRS = Set(1, 2, 3, 4), HEADS = Set(1, 2, 3, 4, 5, 6, 7, 8)) as W from "../../../../../../tests/models/merge-window/merge_window"

  var phase: int
  var rankControl: W::RankControl

  action init = all { W::init, phase' = 0, rankControl' = W::rankControlAt(W::initialFacts) }
  action conflictWithBase = all { phase == 0, W::changeBaseConflict(2, true, true), phase' = 1 }
  action evaluateConflict = all { phase == 1, W::evaluate, phase' = 2 }
  action failUnrelatedCheck = all { phase == 2, W::checks(3, true, true), phase' = 3 }
  action clearConflict = all { phase == 3, W::changeBaseConflict(2, false, true), phase' = 4 }
  action evaluateCleared = all { phase == 4, W::evaluate, phase' = 5 }
  action idle = all { phase == 5, W::stutter, phase' = 5 }
  action step = all {
    any { conflictWithBase, evaluateConflict, failUnrelatedCheck, clearConflict, evaluateCleared, idle },
    rankControl' = W::rankControlOf(W::state),
  }
}

/// A queued request whose head conflicts with the base stays ready (baseConflictQueuedTest): #2 enters the queue with
/// its `enqueued` event delivered, GitHub answers that its head conflicts with the base, and the evaluator runs. Head
/// 2's verdict is queued and passes; #4 stays held by #2; and #3, of another project at #2's priority and board place,
/// is held by the queued #2, which does not rank above it (R25 at any rank). The start is the model's, but for #3's
/// issue, the issue A, which was created before #2's ACME-2, so #3 ranks above #2 at their one board place (R1 at
/// version 41).
module baseConflictQueuedHolder {
  import merge_window(PRS = Set(1, 2, 3, 4), HEADS = Set(1, 2, 3, 4, 5, 6, 7, 8)) as W from "../../../../../../tests/models/merge-window/merge_window"

  pure val startFacts = { ...W::initialFacts, prs: W::initialFacts.prs.setBy(3, p => { ...p, rank: { ...p.rank, issueKey: "A" } }) }

  var phase: int
  var rankControl: W::RankControl

  action init = all { W::state' = W::startState(startFacts, List()), phase' = 0, rankControl' = W::rankControlAt(startFacts) }
  action enterQueue = all { phase == 0, W::enter(2, true), phase' = 1 }
  action conflictWithBase = all { phase == 1, W::changeBaseConflict(2, true, true), phase' = 2 }
  action evaluatePass = all { phase == 2, W::evaluate, phase' = 3 }
  action idle = all { phase == 3, W::stutter, phase' = 3 }
  action step = all { any { enterQueue, conflictWithBase, evaluatePass, idle }, rankControl' = W::rankControlOf(W::state) }
}

/// A lost base-conflict observation that the reconcile recovers (baseConflictLostObservationTest): from the model's
/// start, GitHub's answer that #2's head conflicts with the base is lost, #3's required check fails with its event
/// delivered, and the evaluator runs on Dispatch's records, which lack the conflict, so #4 stays held by #2. The
/// model's test delivers a passing check of #3; this run delivers a failed one, which changes no hold (no change
/// conflicts with head 3), so the posts on those records differ from the start's. The reconcile reads GitHub, and the
/// next evaluation frees #4.
module baseConflictLostObservation {
  import merge_window(PRS = Set(1, 2, 3, 4), HEADS = Set(1, 2, 3, 4, 5, 6, 7, 8)) as W from "../../../../../../tests/models/merge-window/merge_window"

  var phase: int
  var rankControl: W::RankControl

  action init = all { W::init, phase' = 0, rankControl' = W::rankControlAt(W::initialFacts) }
  action loseConflict = all { phase == 0, W::changeBaseConflict(2, true, false), phase' = 1 }
  action failUnrelatedCheck = all { phase == 1, W::checks(3, true, true), phase' = 2 }
  action evaluateRecords = all { phase == 2, W::evaluate, phase' = 3 }
  action readRepository = all { phase == 3, W::reconcile, phase' = 4 }
  action evaluateRead = all { phase == 4, W::evaluate, phase' = 5 }
  action idle = all { phase == 5, W::stutter, phase' = 5 }
  action step = all {
    any { loseConflict, failUnrelatedCheck, evaluateRecords, readRepository, evaluateRead, idle },
    rankControl' = W::rankControlOf(W::state),
  }
}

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

/// Checks read only at an older head are unread (pushedHeadUnreadChecksNotJudgedTest). #3 is
/// closed at head 6, so a push there keeps head 6's answers (merge_window.qnt, push), among them that #4's change
/// conflicts with head 6. From that start, #2 takes a forward merge of the base to head 6, which carries its approval at
/// head 2, and the evaluator runs before any checks event or reconcile: Dispatch holds only head 2's checks, so #2's
/// checks at head 6 are unread, head 6 is Not judged on #2's own checks (R8), and #4 (P1 A a), which #2 (P1 A U) ranks
/// above, is Not judged on #2's state, where the code's loader likewise finds no checks record at head 6. The reconcile
/// reads the running check at head 6, a passing check event follows, and the evaluator runs: #2 is ready and holds #4.
module pushedHeadChecksUnread {
  import merge_window(PRS = Set(1, 2, 3, 4), HEADS = Set(1, 2, 3, 4, 5, 6, 7, 8)) as W from "../../../../../../tests/models/merge-window/merge_window"

  pure val startFacts = { ...W::initialFacts,
    conflicts: W::initialFacts.conflicts.union(Set((4, 6))),
    prs: W::initialFacts.prs.setBy(3, p => { ...p, status: "closed", head: 6, factsHead: 6, checksHead: 6 }) }

  var phase: int
  var rankControl: W::RankControl

  action init = all { W::state' = W::startState(startFacts, List()), phase' = 0, rankControl' = W::rankControlAt(startFacts) }
  action pushHead = all { phase == 0, W::push(2, true, false, 6, true), phase' = 1 }
  action evaluateOlderChecks = all { phase == 1, W::evaluate, phase' = 2 }
  action readRepository = all { phase == 2, W::reconcile, phase' = 3 }
  action passChecks = all { phase == 3, W::checks(2, false, true), phase' = 4 }
  action evaluatePassed = all { phase == 4, W::evaluate, phase' = 5 }
  action idle = all { phase == 5, W::stutter, phase' = 5 }
  action step = all {
    any { pushHead, evaluateOlderChecks, readRepository, passChecks, evaluatePassed, idle },
    rankControl' = W::rankControlOf(W::state),
  }
}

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
