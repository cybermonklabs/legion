/// The runs of the merge-window model that TestWindowCarryAgreesWithTheModel (model_carry_test.go) drives the merge
/// window through: the sampled run of every step the replay drives, and scripted runs, each reaching a step of the
/// approval carry that a sampled run need not reach (carryScenarios), after the model's own tests of the rule
/// (merge_window_test.qnt: conflictFreeMergeCarriesApprovalTest, resolvingMergeCarriesApprovalTest,
/// conflictFreeMergeKeepsResolvedCarryTest, ownCommitClearsCarryTest, resolvingMergeHoldersReadyTest). Every step is one of the model's
/// actions (carry_actions.qnt).

/// Every step the replay drives, from carryStart. Its SCRIPT is never run.
module carrySample {
  import carryActions(SCRIPT = [{ kind: "idle", n: 0, failed: false, delivered: true, forward: false, resolved: false, head: 0 }]) as A from "./carry_actions"
  action init = A::initAt(A::carryStart)
  action step = A::sampled
}

/// #2, approved at its head 2, takes a forward merge of the base that resolved no conflict, at head 6: the approval
/// carries, so #2 is Not judged while its checks are read only at head 2, not ready while its required check runs at
/// head 6, and ready on its carried approval once the check passes there.
module cleanMergeCarriesApproval {
  import carryActions(SCRIPT = [
    { kind: "push", n: 2, failed: false, delivered: true, forward: true, resolved: false, head: 6 },
    { kind: "evaluate", n: 0, failed: false, delivered: true, forward: false, resolved: false, head: 0 },
    { kind: "reconcile", n: 0, failed: false, delivered: true, forward: false, resolved: false, head: 0 },
    { kind: "evaluate", n: 0, failed: false, delivered: true, forward: false, resolved: false, head: 0 },
    { kind: "checks", n: 2, failed: false, delivered: true, forward: false, resolved: false, head: 0 },
    { kind: "evaluate", n: 0, failed: false, delivered: true, forward: false, resolved: false, head: 0 }
  ]) as A from "./carry_actions"
  action init = A::initAt(A::carryStart)
  action step = A::scripted
}

/// #2's approval at head 2 carries across the conflict-resolving base merge at head 6 without a resolution read.
/// With required checks passed there, it is ready on its earlier approval; a new approval at head 6 also counts.
module resolvingMergeCarriesApproval {
  import carryActions(SCRIPT = [
    { kind: "push", n: 2, failed: false, delivered: true, forward: true, resolved: true, head: 6 },
    { kind: "reconcile", n: 0, failed: false, delivered: true, forward: false, resolved: false, head: 0 },
    { kind: "checks", n: 2, failed: false, delivered: true, forward: false, resolved: false, head: 0 },
    { kind: "evaluate", n: 0, failed: false, delivered: true, forward: false, resolved: false, head: 0 },
    { kind: "approve", n: 2, failed: false, delivered: true, forward: false, resolved: false, head: 0 },
    { kind: "evaluate", n: 0, failed: false, delivered: true, forward: false, resolved: false, head: 0 }
  ]) as A from "./carry_actions"
  action init = A::initAt(A::carryStart)
  action step = A::scripted
}

/// The resolving base merge has the same current-head check requirements as a clean base merge.
module resolvingMergeChecksMustBeCurrent {
  import carryActions(SCRIPT = [
    { kind: "push", n: 2, failed: false, delivered: true, forward: true, resolved: true, head: 6 },
    { kind: "evaluate", n: 0, failed: false, delivered: true, forward: false, resolved: false, head: 0 },
    { kind: "reconcile", n: 0, failed: false, delivered: true, forward: false, resolved: false, head: 0 },
    { kind: "evaluate", n: 0, failed: false, delivered: true, forward: false, resolved: false, head: 0 },
    { kind: "checks", n: 2, failed: false, delivered: true, forward: false, resolved: false, head: 0 },
    { kind: "evaluate", n: 0, failed: false, delivered: true, forward: false, resolved: false, head: 0 }
  ]) as A from "./carry_actions"
  action init = A::initAt(A::carryStart)
  action step = A::scripted
}

/// #2 starts at head 6, a resolving base merge of its approved head 2: it is ready and may hold conflicting work.
/// A clean base merge at head 7 preserves that carry once required checks pass there.
module cleanMergeKeepsResolvedCarry {
  import carryActions(SCRIPT = [
    { kind: "evaluate", n: 0, failed: false, delivered: true, forward: false, resolved: false, head: 0 },
    { kind: "push", n: 2, failed: false, delivered: true, forward: true, resolved: false, head: 7 },
    { kind: "reconcile", n: 0, failed: false, delivered: true, forward: false, resolved: false, head: 0 },
    { kind: "checks", n: 2, failed: false, delivered: true, forward: false, resolved: false, head: 0 },
    { kind: "evaluate", n: 0, failed: false, delivered: true, forward: false, resolved: false, head: 0 },
    { kind: "approve", n: 2, failed: false, delivered: true, forward: false, resolved: false, head: 0 },
    { kind: "evaluate", n: 0, failed: false, delivered: true, forward: false, resolved: false, head: 0 }
  ]) as A from "./carry_actions"
  action init = A::initAt(A::resolvedStart)
  action step = A::scripted
}

/// #2's approval carries across a forward merge of the base that resolved no conflict, at head 6, and #2 is ready on
/// it; the dismissal of its approval clears the carry, so #2 leaves the window, and a new approval at head 6 makes it
/// ready on that approval alone.
module dismissalClearsCarry {
  import carryActions(SCRIPT = [
    { kind: "push", n: 2, failed: false, delivered: true, forward: true, resolved: false, head: 6 },
    { kind: "reconcile", n: 0, failed: false, delivered: true, forward: false, resolved: false, head: 0 },
    { kind: "checks", n: 2, failed: false, delivered: true, forward: false, resolved: false, head: 0 },
    { kind: "evaluate", n: 0, failed: false, delivered: true, forward: false, resolved: false, head: 0 },
    { kind: "dismiss", n: 2, failed: false, delivered: true, forward: false, resolved: false, head: 0 },
    { kind: "evaluate", n: 0, failed: false, delivered: true, forward: false, resolved: false, head: 0 },
    { kind: "approve", n: 2, failed: false, delivered: true, forward: false, resolved: false, head: 0 },
    { kind: "evaluate", n: 0, failed: false, delivered: true, forward: false, resolved: false, head: 0 }
  ]) as A from "./carry_actions"
  action init = A::initAt(A::carryStart)
  action step = A::scripted
}

/// #2 keeps its carried approval after a resolving base merge even when the merge's own maker reviews the new head.
/// No review of the resolution is required for the earlier approval to carry.
module resolvingMergeMakerReviewDoesNotBlockCarry {
  import carryActions(SCRIPT = [
    { kind: "evaluate", n: 0, failed: false, delivered: true, forward: false, resolved: false, head: 0 },
    { kind: "push", n: 2, failed: false, delivered: true, forward: true, resolved: true, head: 6 },
    { kind: "reconcile", n: 0, failed: false, delivered: true, forward: false, resolved: false, head: 0 },
    { kind: "checks", n: 2, failed: false, delivered: true, forward: false, resolved: false, head: 0 },
    { kind: "makerReview", n: 2, failed: false, delivered: true, forward: false, resolved: false, head: 0 },
    { kind: "evaluate", n: 0, failed: false, delivered: true, forward: false, resolved: false, head: 0 }
  ]) as A from "./carry_actions"
  action init = A::initAt(A::carryStart)
  action step = A::scripted
}

/// An own commit carries no earlier approval, even with required checks passed at its new head.
/// A fresh approval at that head makes #2 ready.
module ownCommitDoesNotCarry {
  import carryActions(SCRIPT = [
    { kind: "push", n: 2, failed: false, delivered: true, forward: false, resolved: false, head: 6 },
    { kind: "reconcile", n: 0, failed: false, delivered: true, forward: false, resolved: false, head: 0 },
    { kind: "checks", n: 2, failed: false, delivered: true, forward: false, resolved: false, head: 0 },
    { kind: "evaluate", n: 0, failed: false, delivered: true, forward: false, resolved: false, head: 0 },
    { kind: "approve", n: 2, failed: false, delivered: true, forward: false, resolved: false, head: 0 },
    { kind: "evaluate", n: 0, failed: false, delivered: true, forward: false, resolved: false, head: 0 }
  ]) as A from "./carry_actions"
  action init = A::initAt(A::carryStart)
  action step = A::scripted
}

/// An own edit in a two-parent merge is an own commit too: its parents merge cleanly to a different tree.
/// The real Git construction differs from ownCommitDoesNotCarry, but the model takes the same non-carrying push.
module ownEditInCleanMergeDoesNotCarry {
  import carryActions(SCRIPT = [
    { kind: "ownMerge", n: 2, failed: false, delivered: true, forward: false, resolved: false, head: 6 },
    { kind: "reconcile", n: 0, failed: false, delivered: true, forward: false, resolved: false, head: 0 },
    { kind: "checks", n: 2, failed: false, delivered: true, forward: false, resolved: false, head: 0 },
    { kind: "evaluate", n: 0, failed: false, delivered: true, forward: false, resolved: false, head: 0 },
    { kind: "approve", n: 2, failed: false, delivered: true, forward: false, resolved: false, head: 0 },
    { kind: "evaluate", n: 0, failed: false, delivered: true, forward: false, resolved: false, head: 0 }
  ]) as A from "./carry_actions"
  action init = A::initAt(A::carryStart)
  action step = A::scripted
}
