/// The runs of the merge-window model that TestWindowSequenceAgreesWithTheModel (model_sequence_test.go)
/// drives the merge window through: the sampled run of every step the replay drives, and scripted runs,
/// each reaching a step that a sampled run need not reach (sequenceScenarios). Every step is one of the
/// model's actions (sequence_actions.qnt), from the model's own start.

/// Every step the replay drives, a GitHub event delivered or lost. Its SCRIPT is never run.
module windowSequence {
  import windowActions(SCRIPT = [{ kind: "idle", n: 0, failed: false, delivered: true, priority: 0, board: "" }]) as A from "./sequence_actions"
  action init = A::init
  action step = A::sampled
}

/// The start of TestCapturedTraceIsAcceptedByTheModel's run (sequence_actions.qnt, capturedStart), at which its
/// -update-captured starts the window. Its SCRIPT is never run.
module capturedStartRun {
  import windowActions(SCRIPT = [{ kind: "idle", n: 0, failed: false, delivered: true, priority: 0, board: "" }]) as A from "./sequence_actions"
  action init = A::initAt(A::capturedStart)
  action step = A::idle
}

/// #1 is approved at its head and the event is lost: a pass changes nothing, the reconcile reads the
/// approval from GitHub, and the next pass holds #2 and #4 by #1.
module lostApprovalRecovered {
  import windowActions(SCRIPT = [
    { kind: "approve", n: 1, failed: false, delivered: false, priority: 0, board: "" },
    { kind: "evaluate", n: 0, failed: false, delivered: true, priority: 0, board: "" },
    { kind: "reconcile", n: 0, failed: false, delivered: true, priority: 0, board: "" },
    { kind: "evaluate", n: 0, failed: false, delivered: true, priority: 0, board: "" }
  ]) as A from "./sequence_actions"
  action init = A::init
  action step = A::scripted
}

/// #3's issue (P1, project B) moves to board place B, above #2 (P1, project A, board U); #2, free, enters the merge
/// queue, and a pass judges it queued. #3, whose head conflicts with #2's, is then held by the queued #2, which ranks
/// below it (the window's spec, R25). In the model's start #2 ranks above #3 at their one board place, since #2's issue
/// was created first (R1 at version 41), so the rank change leaves the hold to the queue place alone.
module queuedThenJudged {
  import windowActions(SCRIPT = [
    { kind: "rank", n: 3, failed: false, delivered: true, priority: 1, board: "B" },
    { kind: "enter", n: 2, failed: false, delivered: true, priority: 0, board: "" },
    { kind: "evaluate", n: 0, failed: false, delivered: true, priority: 0, board: "" }
  ]) as A from "./sequence_actions"
  action init = A::init
  action step = A::scripted
}

/// #1 is approved at its head, a pass holds #2 and #4 by it, it enters the merge queue, and a pass
/// judges it queued while it still holds #2 and #4, each of which it ranks above.
module queuedHolderJudged {
  import windowActions(SCRIPT = [
    { kind: "approve", n: 1, failed: false, delivered: true, priority: 0, board: "" },
    { kind: "evaluate", n: 0, failed: false, delivered: true, priority: 0, board: "" },
    { kind: "enter", n: 1, failed: false, delivered: true, priority: 0, board: "" },
    { kind: "evaluate", n: 0, failed: false, delivered: true, priority: 0, board: "" }
  ]) as A from "./sequence_actions"
  action init = A::init
  action step = A::scripted
}

/// #1 is approved at its head and holds #2 and #4; its required check then fails at its head, and the
/// next pass frees #2 and holds #4 by #2 alone.
module failedCheckReleasesHolder {
  import windowActions(SCRIPT = [
    { kind: "approve", n: 1, failed: false, delivered: true, priority: 0, board: "" },
    { kind: "evaluate", n: 0, failed: false, delivered: true, priority: 0, board: "" },
    { kind: "checks", n: 1, failed: true, delivered: true, priority: 0, board: "" },
    { kind: "evaluate", n: 0, failed: false, delivered: true, priority: 0, board: "" }
  ]) as A from "./sequence_actions"
  action init = A::init
  action step = A::scripted
}

/// #2's approval, the one #2 holds #4 by, is dismissed: #2 leaves the window and #4 is free.
module dismissalReleasesHolder {
  import windowActions(SCRIPT = [
    { kind: "dismiss", n: 2, failed: false, delivered: true, priority: 0, board: "" },
    { kind: "evaluate", n: 0, failed: false, delivered: true, priority: 0, board: "" }
  ]) as A from "./sequence_actions"
  action init = A::init
  action step = A::scripted
}

/// #4's issue rises to P0 at board place B, above #2 (P1 at board U), so #2 no longer ranks above #4 and holds it no
/// more: by board rank in the model (R1 at version 41), and by priority first in the window's code, alike. (Moved to
/// #4's board place, #2 would still rank above #4 there, since #2's issue was created first.)
module rankChangeReleasesHolder {
  import windowActions(SCRIPT = [
    { kind: "rank", n: 4, failed: false, delivered: true, priority: 0, board: "B" },
    { kind: "evaluate", n: 0, failed: false, delivered: true, priority: 0, board: "" }
  ]) as A from "./sequence_actions"
  action init = A::init
  action step = A::scripted
}

/// #3's issue (P1, project B) moves to board place `V`, and a pass holds #3 by ready #2 (P1, project A, board `U`),
/// which ranks above it in one board order across projects: a check run the window's code gives otherwise until
/// INFRA-6648's change to CompareRank (Verification v33, c-sequence). #2's required check then fails, and the next
/// pass frees #3: a step after the known failure that the replay must still drive and compare.
module crossProjectRankGap {
  import windowActions(SCRIPT = [
    { kind: "rank", n: 3, failed: false, delivered: true, priority: 1, board: "V" },
    { kind: "evaluate", n: 0, failed: false, delivered: true, priority: 0, board: "" },
    { kind: "checks", n: 2, failed: true, delivered: true, priority: 0, board: "" },
    { kind: "evaluate", n: 0, failed: false, delivered: true, priority: 0, board: "" }
  ]) as A from "./sequence_actions"
  action init = A::init
  action step = A::scripted
}

/// The entry-boundary regression: board U request 3 is free while request 2 moves to board V at P0.
/// Priority-first code holds 3 by 2. After that known refusal, the trace supplies an external entry,
/// and a later evaluation must still be compared. This module does not change the sampled action set.
module priorityRankEntryRefusal {
  import windowActions(SCRIPT = [
    { kind: "rank", n: 2, failed: false, delivered: true, priority: 0, board: "V" },
    { kind: "evaluate", n: 0, failed: false, delivered: true, priority: 0, board: "" },
    { kind: "enter", n: 3, failed: false, delivered: true, priority: 0, board: "" },
    { kind: "evaluate", n: 0, failed: false, delivered: true, priority: 0, board: "" }
  ]) as A from "./sequence_actions"
  action init = A::init
  action step = A::scripted
}
