# v-refusal / v-refusal-combined: handoff of RefusalLead (stopped 2027-01-02T10:26Z)

State: design reading only. No test code, no patches, no rows, no logs. No subagent started. No nats-server started.
The worktree /work/wt-RefusalLead is removed.

## Facts found (verify against the live tree before use)

- Base read: origin/infra-3570/check-cases at 549cb1b1b113. The reader list names 188e631d1154.
- The two checks differ only in the run words' outside-merge check name (the plain one and the -combined one).
  Text and negative control are the same. The maps have 115 and 123 lines (header included).
- Time limit: bazel/casecap/graph.py sets DEFAULT = 60 s for each top-level test. Tests that have more time
  are listed in bazel/casecap/fragments/packages/daemon/internal/daemon/daemon_test.tsv (120 s). Do not add lines there.
- daemon_test has shards = 110, race on, deadline 120, services nats_jetstream_pool and postgres. A row can name any
  daemon_test_shard_N target: the wrapper skips the shard split when the test is selected by name
  (see the RefusalB part of tests/census/infra-3570/faults/v-refusal/notes.md).
- Each newObservedAttestationRig / newAttestationRigOn starts its own scratch Dispatch (startScratchDispatchOn),
  an in-process NATS with an ENVOY_NOTIFICATIONS stream, the git-backed GitHub stand-in and a daemon. It serves
  one issue (r.key). A comment in task_launch_role_refusal_test.go (above TestSelectedCustomPlanRolesAttestTheImplementation)
  says eight such rigs together outlast a daemon_test shard, so those cases were split into tests of at most three rigs.
  Plan for about three parallel rigs for each top-level test that must stay under 60 s.
- ReviewRange measured one such rig test at about 40 s with -race outside Bazel, of which about 18 s is the
  cmd/dispatch build and about 7 s the Dispatch template (notes.ReviewRange.md under out/v-review-range).
- Reusable helpers (packages/daemon/internal/daemon):
  - tasks_attestation_test.go: takeRefusalPlanGrant, refusalPlanWriter (architect DPoP route), publishRefusalPlan,
    taskRoleRuntimeStarts, takeAttestationTask (reads the real launch, placement, saved process and Dispatch binding),
    attestationTask.submit/send, attestationAttempt, requireAttestationInputs/Result, attestationPull, attestationProvider,
    approveAttestationCheck, recordAttestationCheck, awaitAttestationCheck, mergeAttestationInput, orderAttemptIDs,
    restartAttestation. TestDaemonLaunchRechecksStandingPassAndTeamAuthority (line 53) holds the parked-confirmation
    proxy for the stale-pass and lost-authority windows.
  - task_launch_role_refusal_test.go: TestRepositoryImplementationKeepsItsAssignedCheckerAcrossPlanEdits (line 32) has
    both routes (architect PUT of the plan and r.registerPlan relay), the role-file read counter through the observe hook,
    the missing-assignment notice read from Dispatch comments, the correction, and the two refused edits with
    plan/attempt/pull/read/start comparison (requireRefusedEdit, line 176). TestAssignedCheckerKeepsItsLaunchAfterARoleEdit
    (line 233) has the role variations and the edit after launch.
  - task_launch_registration_recovery_test.go:307-525: two teams (plan holder and taking team) with live role mailboxes
    (newRealServiceRigFor, readRefusalMailbox). It uses a stand-in GitHub and drives runSelectedTask directly, not the
    attestation rig. Joining it with the attestation rig is the main new fixture work for observations 4 and 23.

## Plan I had (not started)

- One file for each story group, each with its own identifier prefix, each top-level test with at most about three
  parallel rigs, subtests named for the observation rows. Proposed groups:
  selection refusals and both routes (obs 1, 2, 3, 5, 10, 20 writer part, 25 for faults 42/43);
  two-team launch refusals and notices (obs 4, 23, faults 15-20, 49-51, 53);
  child identity (obs 6, faults 21-23);
  case 7, generated default and role variants with the protected merge (obs 7, 21, 22, faults 6-9, 39-40, 44-48, 52, 54.x);
  combined merge, author independence and acceptance (obs 8, 9, 11, 12, faults 10, 24-26, 34);
  conflict recovery on an imported running plan (obs 13, faults 27-29 and the new bogus-wake fault);
  branch-only check, pull binding, pod placement, matrix (obs 14-17, faults 12, 14, 32, 35);
  needs-only reviewer, separate merges, no-merge delivery and close (obs 18, 19, 26, faults 30, 31, 41);
  stale start and lost authority (obs 20 daemon part, faults 37, 38).
- New patches the reader asks for: 41 (fabricated delivery in the no-pull scenario, refs fixed), 42/43 re-run after a
  known binding with the unchanged-plan comparison apart from the HTTP assertion, 1.1 split in two, 3 with readback of
  the substituted target, 29 variant that wakes a missing attester on the conflict, plus daemon-start checks for 49, 51, 52.
