/// The runs of the merge-window model that TestWindowCarryAgreesWithTheModel (model_carry_test.go) drives the merge
/// window through: the sampled run of every step the replay drives, and scripted runs, each reaching a step of the
/// approval carry that a sampled run need not reach (carryScenarios), after the model's own tests of the rule
/// (merge_window_test.qnt: conflictFreeMergeCarriesApprovalTest, resolvingMergeNeedsNewApprovalTest,
/// conflictFreeMergeKeepsResolutionBarrierTest, resolvingMergeHoldersReadyTest). Every step is one of the model's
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

/// #2, approved at its head 2, takes a forward merge of the base that resolved a conflict, at head 6: with its required
/// check passed there, its approval does not carry and it is not ready, holding nothing; a new approval at head 6
/// makes it ready.
module resolvingMergeNeedsNewApproval {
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

/// #2 starts at head 6, a forward merge of the base into its approved head 2 that resolved a conflict: a pass holds no
/// pull request by it. A forward merge of the base that resolved no conflict, at head 7, keeps the barrier: with its
/// required check passed at head 7, the approval at head 2 still does not carry; a new approval at head 7 makes #2
/// ready.
module cleanMergeKeepsResolutionBarrier {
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

/// #2 has an approval at head 2 before it takes the real conflict-resolving forward merge at head 6. The linked
/// account that authored and committed that merge then approves head 6. That review is not an independent read:
/// the model keeps only the approval at head 2, barred by the resolving merge, and #2 stays not ready. A later
/// approval at head 6 by another account counts as the model's new approval and makes #2 ready.
module resolvingMergeNeedsIndependentReview {
  import carryActions(SCRIPT = [
    { kind: "evaluate", n: 0, failed: false, delivered: true, forward: false, resolved: false, head: 0 },
    { kind: "push", n: 2, failed: false, delivered: true, forward: true, resolved: true, head: 6 },
    { kind: "reconcile", n: 0, failed: false, delivered: true, forward: false, resolved: false, head: 0 },
    { kind: "checks", n: 2, failed: false, delivered: true, forward: false, resolved: false, head: 0 },
    { kind: "makerReview", n: 2, failed: false, delivered: true, forward: false, resolved: false, head: 0 },
    { kind: "evaluate", n: 0, failed: false, delivered: true, forward: false, resolved: false, head: 0 },
    { kind: "approve", n: 2, failed: false, delivered: true, forward: false, resolved: false, head: 0 },
    { kind: "evaluate", n: 0, failed: false, delivered: true, forward: false, resolved: false, head: 0 }
  ]) as A from "./carry_actions"
  action init = A::initAt(A::carryStart)
  action step = A::scripted
}
