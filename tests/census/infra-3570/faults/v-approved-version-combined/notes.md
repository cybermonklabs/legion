# v-approved-version-combined (sha256 5b72fb6993b4141f531023718e0da7ae38c9c33cbcf537f9ee77e5bde32de82f)

- Target: no Bazel target or script runs TestFrozenApprovedVersionAuthoredSpecLaunchLive. It carries
  `//go:build e2e` and starts the composed workflow harness (newComposedOutside: the checkout's CLI, an
  in-process NATS, the real Dispatch, broker and daemon). scripts/proof-selection.tsv lists it as unrun:
  "it uses the composed workflow harness, and scripts/e2e/composed-workflows.sh does not select it".
  check_targets.py reads the map's row //packages/daemon/internal/daemon:daemon_test_shard_11 as
  NO_TARGET, so the row is a none row that names `go test -tags e2e` with the harness's services.
- The check's other rows still cover its words:
  - New K makes the old passes insufficient, for T's tester and T2's reviewer:
    TestBeforeMergePassStaysCurrentUntilTheCheckChangeIsApproved (controls 1 and 4),
    TestACheckerRunsAChangedCheckAgain, TestEachResultOfACheckIsJudgedAgainstItsOwnVersion,
    TestApprovingAVerificationChangeWakesCheckSettlementAtTheSameHead and
    TestAnyOtherChangeOfACheckMovesItsWords.
  - The implementer of U does not start while Spec v3 is not approved, and starts after a person
    approves it: TestFrozenApprovedVersionAuthoredSpecV3 refuses the early take ("Spec v3 has no
    personal approval") and confirms the implementer after the approval (control 2), with
    TestFrozenApprovedVersionEveryCitedRequirementNeedsApproval and
    TestFrozenApprovedVersionHigherApprovalDoesNotReleaseCitedDraft.
  - The implementer of C waits for the owner of P, whose record Dispatch shows:
    TestFrozenApprovedVersionChildWaitsForParentOwner (control 3).
  - What only the live test adds: the daemon's own launch of U's worker after the Dispatch grant. The
    grant is the start gate; the rows above see it refused and then given.
