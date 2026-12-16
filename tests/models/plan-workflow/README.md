# The plan workflow — dispatch://INFRA-3570/spec, approved version 50

A Quint model targeting dispatch://INFRA-3570/spec at its newest approved version, v50.
The only production text is `approved`.
It represents tasks, canonical child workflows, qualified needs, steps and sessions, attestation, returns, CI fixes, merges, retros, later plans, retained work and external interruption.
The issue is dispatch://INFRA-6542, approved spec v44, Verification v42 and execution plan v77.
The root's v44 disposition approval remains dispatch://INFRA-3570/ask/f5bc1abb-8287-4c3b-a2df-466a3c8e612c.
The earlier scope approval remains dispatch://INFRA-6542/comment/f16c07b2-ce44-4fc3-89cf-a7661a7ec2da.
The current scope approval is dispatch://INFRA-6542/comment/1f6c41e8-3432-4b12-b190-63398a1790a5.
R32's approval is dispatch://INFRA-6534/ask/cd30e62e-9f3c-48cf-a743-8720f26236d7.
The own-defect scope and independent Defect notice property are approved in dispatch://INFRA-6542/comment/a7df72c2-b874-4860-ba64-ece0de11bd63 and bound by dispatch://INFRA-6542/comment/05a05084-c8d8-400b-ad61-ef6927a006f3.
The two-seed interruption-scope hold is approved in dispatch://INFRA-6542/comment/0f5b24ba-52c5-4d6b-a3ad-33ca2efe129f and bound by plan v67.
The two-seed composition-missing hold is approved in dispatch://INFRA-6542/comment/cd3416d9-a4dd-45a3-ba5a-828af846aaf4 and bound by plan v70.
This candidate exports 34 properties and 43 witness predicates.
The CI/declaration update maps both into the job inventory below, which records no passing result.

The reconciled runtime/CI snapshot below used base `a7a81c02addeb042a6d803eae70cff86d9095661`, owner-repair patch `b285bf01668b6c09a15e555762cc80b5c18671d233982e4d4dfcb6f5ba50948c` and CI patch `ec8798ca3c08da7a32fb62c4b6c93b6c9408763357b1e7b8711718926e992efa`.
Its `workflow.qnt` SHA-256 was `76d826b4455019281f9c838cd5021aed689781aa85187122271b8fc8a7c35cc8`; its `gen/families.ts` SHA-256 was `ab054887e0bf1527b8e35d5513866a2a258cccfcf4ac8166e22f6cabaa84acc8`.
The present source adds the readiness-monitor correction and the approved v40/v36 rules to the owner-repair source.
Those snapshot hashes and job counts identify earlier source, not this candidate or a passing result.
The earlier v44 evidence archive has SHA-256 `b830af35f0f4405a3ee7cf28feb024d0b4dcb61632e96e58e8afcfcb0f182a8d`.
Its 16-state manual-parent-close trace remains historical evidence before external interruption.
The owner-repair snapshot has a measured 46-state Completion counterexample; it is retained below as pre-v40 evidence, not proof that a lawful owner recovery was absent.
The 34-property candidate, compiler-option proof, final-head holds and hosted timing measurements have no passing result recorded here.
No generic whole-model hold or complete-domain claim is made.
No model-to-daemon refinement check is claimed.

Version 37 remains only in the fixed-action tests of historical findings 1–7.
No production run selects v37 or any of the four deleted variants.
All prior measurements, revisions, traces, plans and links remain in the historical sections below.
Those results do not transfer to v50 or to this candidate.

## Run it

| | |
| --- | --- |
| Kind | Quint |
| Protocol | The plan workflow of dispatch://INFRA-3570/spec at approved version 50: tasks, canonical child workflows, steps and sessions, attestation, returns, CI fixes, merges, retros, later plans, retained work and external interruption. |
| Owner issue | INFRA-6542 |
| Code it models | Legion's plan workflow as the root spec states it; no Go test holds code to this model, and no model-to-daemon refinement check is claimed. |
| Model | [`workflow.qnt`](workflow.qnt), module `workflow`, bound by the main modules [`plan_workflow.qnt`](plan_workflow.qnt) (the fast sampler), [`sim_deep.qnt`](sim_deep.qnt) (the deep sampler), [`deep.qnt`](deep.qnt) (the setups at their own bounds) and [`family_data.qnt`](family_data.qnt) (the family's bounds, its plans a constant) |
| Checks | the targets of [`BUILD.bazel`](BUILD.bazel), `//tests/models/plan-workflow:all` |
| Deep parts | `//tests/models/plan-workflow:properties_hold_in_the_deep_simulator`; the other parts of the deep run are no target ([The deep run's parts](#the-deep-runs-parts) says why) |

The approved integration procedure checks all 34 properties, including `lastStepPass`, `noLostWork`, `externalInterruption` and `defectNotice`.
No approved-text command expects lost work.
Only the `disposition-required` guard-off control expects the retained-domain loss.
Historical commands below are not current procedures.

Each check is one Bazel test target of [`BUILD.bazel`](BUILD.bazel), whose name says what it shows, and its block below is the target's command, line for line.
Run every check, or one, from the repository root:

```bash
bazel test //tests/models/plan-workflow:all
bazel test //tests/models/plan-workflow:reaches_did_merge
```

`:all` holds the deep part too; `--test_tag_filters=-merge-group-placement` leaves it out.
By hand, install the pinned tools as [`tests/models/README.md`](../README.md#run-a-model) says, with `--java` for the witnesses' TLC fallback, and run each Quint block from this directory, `tests/models/plan-workflow`, and the two generator blocks from the repository root.

CI runs the targets in the `test-arm64` legs of [`ci.yaml`](../../../.github/workflows/ci.yaml), as it runs every Bazel test: a pull request runs the targets its change reaches, and a merge group every required target, Bazel's test cache answering those whose files did not change ([the targets notes](../../../.github/ci-notes/ci-job-targets.md)).
A target's data names every file its check reads: its main or test module, every module that module imports, and `quint-check.sh` (the generators' targets: this directory's files and the shared test fixtures).
So a change to one of those files reaches the target, and a change to another module of this directory does not.
Every seed is fixed, so a pass of the same files stands, and the cache keeps it.
Each Quint check runs with the pinned Quint and its evaluator (`bazel/tools/defs.bzl`'s `quint` tool), and a witness with the pinned JRE and Apalache too (its `tlc` tool), for its TLC fallback; each is tagged `block-network`, so a checker that would fetch a tool fails rather than passing.
The deep part is tagged `merge-group-placement` and `merge-group-excluded`: the daily schedule of `ci.yaml` runs it, and so does `gh workflow run ci.yaml --ref <branch> -f job=test-arm64`, and no merge waits for it.

`quint-check.sh` reads Quint's JSON `status`, because exit 1 alone does not distinguish a violation from an error.
A hold requires `ok`.
A witness requires `violation` of its negation, with a trace of at least one state whose status is `violation`.
A witness with simulator `ok`, or with a `violation` whose trace has the status `ok`, uses the same-invariant TLC fallback; a `violation` with no trace, where the module's init admits no state, fails with no TLC run.
Errors are failures, not counterexamples.
A failed check keeps its trace among the test's outputs (`bazel-testlogs/tests/models/plan-workflow/<target>/test.outputs/`, and in CI the leg's `bazel-bep-test-arm64-<leg>` artifact).

The 43 witnesses have a target each, an independent reachability call.
Each v44 test module and each other test module is one `quint test` call, at seed `0x6542`, one sample.
Fifteen disposition and composition setups each have a typecheck target and one hold target, or two for `composition-interruption-scope` and `composition-missing`.
A generated `fixture_<name_with_underscores>_approved.qnt` selects exactly its named Setup, including that Setup's bounds.
It binds `REDUCE_ALL`, no fault, and witness flags; `REDUCE_ALL` reduces only a Setup that reduces, and composition-subset's runs every interleaving.
These facades are outputs of `gen/texts.ts write`, not copied alternate state machines.
The whole-model sampler and each named-fixture sampler are separate runs.
Their configured inputs are not evidence that either run passed.

The Java/TLC parts run on Bazel's private runtime, its `tlc` tool, which the root's v47 clarification puts outside the rule that keeps a JDK out of the development pod, or in CI or a build Job.
Witness fallback uses a 2G heap and one worker.
The seed is `0x6542`, with 2,000 samples and 30 steps for each fast simulator call, except 50 steps for the `didOwnDefectRecovery` call, since a run that reaches that witness takes more than 30 steps.
The holds of `composition-interruption-scope` and `composition-missing` are two calls each instead, of 1,000 samples, one at seed `0x6542` and one at `0x6543`, each a target of its own, so the fixture holds only where both pass.
Fixed-action test calls use one sample.
The generators' tests run under the shared deadline preload, which supplies one 60-second guard per test.
A hold names all 34 properties together, so a failed conjunction preserves its counterexample but certifies none of the other conjuncts.
A passing simulator hold shows only that none of its seeded runs breaks a listed property: it samples, it does not exhaust, and a change that reorders the model's nondeterministic choices draws other runs at the same seed; the deep run's setups part is the exhaustive check of those setups, within their bounds.

The 34 properties, which every hold block names in this order:

```text
attestedDone lastStepPass noOwnPass oneStepPerAgent startOrder mergeOrder doneStays noLostWork oneFixPerHead fixAlone closeOnlyWhenDone restartable completionOnFixtures onlyAllowedStartsOnFixtures oneRetroPerMergeOnFixtures attestedMergeOnFixtures measureDecreases returnAccounting verificationLifecycle defectNotice versionEditable versionOwned versionReferences identity composedWaits handoverAndClaims childWaitsAndReadiness dispositionRetained externalInterruption attestedMerge onlyAllowedStarts oneRetroPerMerge completion noSilentStuck
```

### The generators

From the repository root.

`gen_tests_pass`, the generator tests:

```bash
bun test --preload @legion/test-fixtures/row-deadline --timeout 60000 tests/models/plan-workflow/gen
```

`gen_typechecks`, the generators' TypeScript:

```bash
bun x tsc --noEmit -p tests/models/plan-workflow
```

### Typechecks

Every main module but the fixtures' own, which [The fixtures](#the-fixtures) typecheck.

`plan_workflow_typechecks`:

```bash
../../../.github/scripts/quint-check.sh typecheck plan_workflow.qnt
```

`deep_typechecks`:

```bash
../../../.github/scripts/quint-check.sh typecheck deep.qnt
```

`sim_deep_typechecks`:

```bash
../../../.github/scripts/quint-check.sh typecheck sim_deep.qnt
```

`family_data_typechecks`:

```bash
../../../.github/scripts/quint-check.sh typecheck family_data.qnt
```

`family_1232_approved_typechecks`:

```bash
../../../.github/scripts/quint-check.sh typecheck family_1232_approved.qnt
```

`corpus_infra_4681_normal_approved_typechecks`:

```bash
../../../.github/scripts/quint-check.sh typecheck corpus_INFRA_4681_normal_approved.qnt
```

`corpus_infra_3193_normal_approved_typechecks`:

```bash
../../../.github/scripts/quint-check.sh typecheck corpus_INFRA_3193_normal_approved.qnt
```

`corpus_infra_3585_normal_approved_typechecks`:

```bash
../../../.github/scripts/quint-check.sh typecheck corpus_INFRA_3585_normal_approved.qnt
```
### Tests

Each test module's own tests, fixed-action tests that one sample runs whole; the corpus plan's module holds the test of its shape.

`workflow_tests_pass`:

```bash
../../../.github/scripts/quint-check.sh test workflow_test.qnt --seed 0x6542 --samples 1
```

`workflow_rules_tests_pass`:

```bash
../../../.github/scripts/quint-check.sh test workflow_rules_test.qnt --seed 0x6542 --samples 1
```

`faults_tests_pass`:

```bash
../../../.github/scripts/quint-check.sh test faults_test.qnt --seed 0x6542 --samples 1
```

`faults_deep_tests_pass`:

```bash
../../../.github/scripts/quint-check.sh test faults_deep_test.qnt --seed 0x6542 --samples 1
```

`setup_groups_tests_pass`:

```bash
../../../.github/scripts/quint-check.sh test setup_groups_test.qnt --seed 0x6542 --samples 1
```

`v44_tests_pass`:

```bash
../../../.github/scripts/quint-check.sh test v44_test.qnt --seed 0x6542 --samples 1
```

`v44_continuation_tests_pass`:

```bash
../../../.github/scripts/quint-check.sh test v44_continuation_test.qnt --seed 0x6542 --samples 1
```

`faults_v44_tests_pass`:

```bash
../../../.github/scripts/quint-check.sh test faults_v44_test.qnt --seed 0x6542 --samples 1
```

`corpus_infra_1232_normal_tests_pass`:

```bash
../../../.github/scripts/quint-check.sh test corpus/INFRA-1232-normal.qnt --seed 0x6542 --samples 1
```
### The simulator hold

`properties_hold_in_the_simulator`:

```bash
../../../.github/scripts/quint-check.sh hold plan_workflow.qnt --seed 0x6542 --samples 2000 --steps 30 attestedDone lastStepPass noOwnPass oneStepPerAgent startOrder mergeOrder doneStays noLostWork oneFixPerHead fixAlone closeOnlyWhenDone restartable completionOnFixtures onlyAllowedStartsOnFixtures oneRetroPerMergeOnFixtures attestedMergeOnFixtures measureDecreases returnAccounting verificationLifecycle defectNotice versionEditable versionOwned versionReferences identity composedWaits handoverAndClaims childWaitsAndReadiness dispositionRetained externalInterruption attestedMerge onlyAllowedStarts oneRetroPerMerge completion noSilentStuck
```
### Witnesses

Each of the 43 witnesses of the Witnesses table, as the run of its negation, which must find a violation.

`reaches_did_merge`, the witness `didMerge`:

```bash
../../../.github/scripts/quint-check.sh violate plan_workflow.qnt --seed 0x6542 --samples 2000 --steps 30 --tlc-fallback --heap 2G --workers 1 'not(didMerge)'
```

`reaches_did_add_part`, the witness `didAddPart`:

```bash
../../../.github/scripts/quint-check.sh violate plan_workflow.qnt --seed 0x6542 --samples 2000 --steps 30 --tlc-fallback --heap 2G --workers 1 'not(didAddPart)'
```

`reaches_did_stop_no_return`, the witness `didStopNoReturn`:

```bash
../../../.github/scripts/quint-check.sh violate plan_workflow.qnt --seed 0x6542 --samples 2000 --steps 30 --tlc-fallback --heap 2G --workers 1 'not(didStopNoReturn)'
```

`reaches_did_confirm`, the witness `didConfirm`:

```bash
../../../.github/scripts/quint-check.sh violate plan_workflow.qnt --seed 0x6542 --samples 2000 --steps 30 --tlc-fallback --heap 2G --workers 1 'not(didConfirm)'
```

`reaches_did_return_after_attestation`, the witness `didReturnAfterAttestation`:

```bash
../../../.github/scripts/quint-check.sh violate plan_workflow.qnt --seed 0x6542 --samples 2000 --steps 30 --tlc-fallback --heap 2G --workers 1 'not(didReturnAfterAttestation)'
```

`reaches_did_fix`, the witness `didFix`:

```bash
../../../.github/scripts/quint-check.sh violate plan_workflow.qnt --seed 0x6542 --samples 2000 --steps 30 --tlc-fallback --heap 2G --workers 1 'not(didFix)'
```

`reaches_did_sub_report`, the witness `didSubReport`:

```bash
../../../.github/scripts/quint-check.sh violate plan_workflow.qnt --seed 0x6542 --samples 2000 --steps 30 --tlc-fallback --heap 2G --workers 1 'not(didSubReport)'
```

`reaches_did_retro`, the witness `didRetro`:

```bash
../../../.github/scripts/quint-check.sh violate plan_workflow.qnt --seed 0x6542 --samples 2000 --steps 30 --tlc-fallback --heap 2G --workers 1 'not(didRetro)'
```

`reaches_did_fix_no_commit`, the witness `didFixNoCommit`:

```bash
../../../.github/scripts/quint-check.sh violate plan_workflow.qnt --seed 0x6542 --samples 2000 --steps 30 --tlc-fallback --heap 2G --workers 1 'not(didFixNoCommit)'
```

`reaches_did_close`, the witness `didClose`:

```bash
../../../.github/scripts/quint-check.sh violate plan_workflow.qnt --seed 0x6542 --samples 2000 --steps 30 --tlc-fallback --heap 2G --workers 1 'not(didClose)'
```

`reaches_did_agent_wait`, the witness `didAgentWait`:

```bash
../../../.github/scripts/quint-check.sh violate plan_workflow.qnt --seed 0x6542 --samples 2000 --steps 30 --tlc-fallback --heap 2G --workers 1 'not(didAgentWait)'
```

`reaches_did_joined_return`, the witness `didJoinedReturn`:

```bash
../../../.github/scripts/quint-check.sh violate plan_workflow.qnt --seed 0x6542 --samples 2000 --steps 30 --tlc-fallback --heap 2G --workers 1 'not(didJoinedReturn)'
```

`reaches_did_stale_pass`, the witness `didStalePass`:

```bash
../../../.github/scripts/quint-check.sh violate plan_workflow.qnt --seed 0x6542 --samples 2000 --steps 30 --tlc-fallback --heap 2G --workers 1 'not(didStalePass)'
```

`reaches_did_cancellation`, the witness `didCancellation`:

```bash
../../../.github/scripts/quint-check.sh violate plan_workflow.qnt --seed 0x6542 --samples 2000 --steps 30 --tlc-fallback --heap 2G --workers 1 'not(didCancellation)'
```

`reaches_did_qualified_need`, the witness `didQualifiedNeed`:

```bash
../../../.github/scripts/quint-check.sh violate plan_workflow.qnt --seed 0x6542 --samples 2000 --steps 30 --tlc-fallback --heap 2G --workers 1 'not(didQualifiedNeed)'
```

`reaches_did_stop_and_restart`, the witness `didStopAndRestart`:

```bash
../../../.github/scripts/quint-check.sh violate plan_workflow.qnt --seed 0x6542 --samples 2000 --steps 30 --tlc-fallback --heap 2G --workers 1 'not(didStopAndRestart)'
```

`reaches_did_restarted_done`, the witness `didRestartedDone`:

```bash
../../../.github/scripts/quint-check.sh violate plan_workflow.qnt --seed 0x6542 --samples 2000 --steps 30 --tlc-fallback --heap 2G --workers 1 'not(didRestartedDone)'
```

`reaches_did_child_boundary`, the witness `didChildBoundary`:

```bash
../../../.github/scripts/quint-check.sh violate plan_workflow.qnt --seed 0x6542 --samples 2000 --steps 30 --tlc-fallback --heap 2G --workers 1 'not(didChildBoundary)'
```

`reaches_did_ready_before_verification`, the witness `didReadyBeforeVerification`:

```bash
../../../.github/scripts/quint-check.sh violate plan_workflow.qnt --seed 0x6542 --samples 2000 --steps 30 --tlc-fallback --heap 2G --workers 1 'not(didReadyBeforeVerification)'
```

`reaches_did_version`, the witness `didVersion`:

```bash
../../../.github/scripts/quint-check.sh violate plan_workflow.qnt --seed 0x6542 --samples 2000 --steps 30 --tlc-fallback --heap 2G --workers 1 'not(didVersion)'
```

`reaches_did_next_change`, the witness `didNextChange`:

```bash
../../../.github/scripts/quint-check.sh violate plan_workflow.qnt --seed 0x6542 --samples 2000 --steps 30 --tlc-fallback --heap 2G --workers 1 'not(didNextChange)'
```

`reaches_did_canonical_part`, the witness `didCanonicalPart`:

```bash
../../../.github/scripts/quint-check.sh violate plan_workflow.qnt --seed 0x6542 --samples 2000 --steps 30 --tlc-fallback --heap 2G --workers 1 'not(didCanonicalPart)'
```

`reaches_did_canonicalize`, the witness `didCanonicalize`:

```bash
../../../.github/scripts/quint-check.sh violate plan_workflow.qnt --seed 0x6542 --samples 2000 --steps 30 --tlc-fallback --heap 2G --workers 1 'not(didCanonicalize)'
```

`reaches_did_notice_failed`, the witness `didNoticeFailed`:

```bash
../../../.github/scripts/quint-check.sh violate plan_workflow.qnt --seed 0x6542 --samples 2000 --steps 30 --tlc-fallback --heap 2G --workers 1 'not(didNoticeFailed)'
```

`reaches_did_merge_refused`, the witness `didMergeRefused`:

```bash
../../../.github/scripts/quint-check.sh violate plan_workflow.qnt --seed 0x6542 --samples 2000 --steps 30 --tlc-fallback --heap 2G --workers 1 'not(didMergeRefused)'
```

`reaches_did_substitute`, the witness `didSubstitute`:

```bash
../../../.github/scripts/quint-check.sh violate plan_workflow.qnt --seed 0x6542 --samples 2000 --steps 30 --tlc-fallback --heap 2G --workers 1 'not(didSubstitute)'
```

`reaches_did_session_replacement`, the witness `didSessionReplacement`:

```bash
../../../.github/scripts/quint-check.sh violate plan_workflow.qnt --seed 0x6542 --samples 2000 --steps 30 --tlc-fallback --heap 2G --workers 1 'not(didSessionReplacement)'
```

`reaches_did_take_head`, the witness `didTakeHead`:

```bash
../../../.github/scripts/quint-check.sh violate plan_workflow.qnt --seed 0x6542 --samples 2000 --steps 30 --tlc-fallback --heap 2G --workers 1 'not(didTakeHead)'
```

`reaches_did_early_start`, the witness `didEarlyStart`:

```bash
../../../.github/scripts/quint-check.sh violate plan_workflow.qnt --seed 0x6542 --samples 2000 --steps 30 --tlc-fallback --heap 2G --workers 1 'not(didEarlyStart)'
```

`reaches_did_owner_only`, the witness `didOwnerOnly`:

```bash
../../../.github/scripts/quint-check.sh violate plan_workflow.qnt --seed 0x6542 --samples 2000 --steps 30 --tlc-fallback --heap 2G --workers 1 'not(didOwnerOnly)'
```

`reaches_did_interruption_recovery`, the witness `didInterruptionRecovery`:

```bash
../../../.github/scripts/quint-check.sh violate plan_workflow.qnt --seed 0x6542 --samples 2000 --steps 30 --tlc-fallback --heap 2G --workers 1 'not(didInterruptionRecovery)'
```

`reaches_did_defect`, the witness `didDefect`:

```bash
../../../.github/scripts/quint-check.sh violate plan_workflow.qnt --seed 0x6542 --samples 2000 --steps 30 --tlc-fallback --heap 2G --workers 1 'not(didDefect)'
```

`reaches_did_handover`, the witness `didHandover`:

```bash
../../../.github/scripts/quint-check.sh violate plan_workflow.qnt --seed 0x6542 --samples 2000 --steps 30 --tlc-fallback --heap 2G --workers 1 'not(didHandover)'
```

`reaches_did_canonical_admission`, the witness `didCanonicalAdmission`:

```bash
../../../.github/scripts/quint-check.sh violate plan_workflow.qnt --seed 0x6542 --samples 2000 --steps 30 --tlc-fallback --heap 2G --workers 1 'not(didCanonicalAdmission)'
```

`reaches_did_late_defect`, the witness `didLateDefect`:

```bash
../../../.github/scripts/quint-check.sh violate plan_workflow.qnt --seed 0x6542 --samples 2000 --steps 30 --tlc-fallback --heap 2G --workers 1 'not(didLateDefect)'
```

`reaches_did_disposition_refused`, the witness `didDispositionRefused`:

```bash
../../../.github/scripts/quint-check.sh violate plan_workflow.qnt --seed 0x6542 --samples 2000 --steps 30 --tlc-fallback --heap 2G --workers 1 'not(didDispositionRefused)'
```

`reaches_did_transfer`, the witness `didTransfer`:

```bash
../../../.github/scripts/quint-check.sh violate plan_workflow.qnt --seed 0x6542 --samples 2000 --steps 30 --tlc-fallback --heap 2G --workers 1 'not(didTransfer)'
```

`reaches_did_own_defect_recovery`, the witness `didOwnDefectRecovery`:

```bash
../../../.github/scripts/quint-check.sh violate plan_workflow.qnt --seed 0x6542 --samples 2000 --steps 50 --tlc-fallback --heap 2G --workers 1 'not(didOwnDefectRecovery)'
```

`reaches_did_subset_claim`, the witness `didSubsetClaim`:

```bash
../../../.github/scripts/quint-check.sh violate plan_workflow.qnt --seed 0x6542 --samples 2000 --steps 30 --tlc-fallback --heap 2G --workers 1 'not(didSubsetClaim)'
```

`reaches_did_composition_refused`, the witness `didCompositionRefused`:

```bash
../../../.github/scripts/quint-check.sh violate plan_workflow.qnt --seed 0x6542 --samples 2000 --steps 30 --tlc-fallback --heap 2G --workers 1 'not(didCompositionRefused)'
```

`reaches_did_legacy_scoped`, the witness `didLegacyScoped`:

```bash
../../../.github/scripts/quint-check.sh violate plan_workflow.qnt --seed 0x6542 --samples 2000 --steps 30 --tlc-fallback --heap 2G --workers 1 'not(didLegacyScoped)'
```

`reaches_did_manual_close`, the witness `didManualClose`:

```bash
../../../.github/scripts/quint-check.sh violate plan_workflow.qnt --seed 0x6542 --samples 2000 --steps 30 --tlc-fallback --heap 2G --workers 1 'not(didManualClose)'
```

`reaches_did_defect_notice`, the witness `didDefectNotice`:

```bash
../../../.github/scripts/quint-check.sh violate plan_workflow.qnt --seed 0x6542 --samples 2000 --steps 30 --tlc-fallback --heap 2G --workers 1 'not(didDefectNotice)'
```
### The fixtures

Each generated fixture facade's typecheck, then all 34 properties held on it.

`fixture_disposition_cancel_approved_typechecks`:

```bash
../../../.github/scripts/quint-check.sh typecheck fixture_disposition_cancel_approved.qnt
```

`fixture_disposition_invalid_approved_typechecks`:

```bash
../../../.github/scripts/quint-check.sh typecheck fixture_disposition_invalid_approved.qnt
```

`fixture_disposition_check_approved_typechecks`:

```bash
../../../.github/scripts/quint-check.sh typecheck fixture_disposition_check_approved.qnt
```

`fixture_composition_needs_approved_typechecks`:

```bash
../../../.github/scripts/quint-check.sh typecheck fixture_composition_needs_approved.qnt
```

`fixture_composition_cycle_approved_typechecks`:

```bash
../../../.github/scripts/quint-check.sh typecheck fixture_composition_cycle_approved.qnt
```

`fixture_composition_missing_approved_typechecks`:

```bash
../../../.github/scripts/quint-check.sh typecheck fixture_composition_missing_approved.qnt
```

`fixture_composition_handover_approved_typechecks`:

```bash
../../../.github/scripts/quint-check.sh typecheck fixture_composition_handover_approved.qnt
```

`fixture_composition_subset_approved_typechecks`:

```bash
../../../.github/scripts/quint-check.sh typecheck fixture_composition_subset_approved.qnt
```

`fixture_composition_views_approved_typechecks`:

```bash
../../../.github/scripts/quint-check.sh typecheck fixture_composition_views_approved.qnt
```

`fixture_composition_default_child_approved_typechecks`:

```bash
../../../.github/scripts/quint-check.sh typecheck fixture_composition_default_child_approved.qnt
```

`fixture_composition_readiness_approved_typechecks`:

```bash
../../../.github/scripts/quint-check.sh typecheck fixture_composition_readiness_approved.qnt
```

`fixture_composition_legacy_approved_typechecks`:

```bash
../../../.github/scripts/quint-check.sh typecheck fixture_composition_legacy_approved.qnt
```

`fixture_composition_interruption_approved_typechecks`:

```bash
../../../.github/scripts/quint-check.sh typecheck fixture_composition_interruption_approved.qnt
```

`fixture_composition_interruption_scope_approved_typechecks`:

```bash
../../../.github/scripts/quint-check.sh typecheck fixture_composition_interruption_scope_approved.qnt
```

`fixture_composition_labelled_handover_approved_typechecks`:

```bash
../../../.github/scripts/quint-check.sh typecheck fixture_composition_labelled_handover_approved.qnt
```

`properties_hold_on_fixture_disposition_cancel`:

```bash
../../../.github/scripts/quint-check.sh hold fixture_disposition_cancel_approved.qnt --seed 0x6542 --samples 2000 --steps 30 attestedDone lastStepPass noOwnPass oneStepPerAgent startOrder mergeOrder doneStays noLostWork oneFixPerHead fixAlone closeOnlyWhenDone restartable completionOnFixtures onlyAllowedStartsOnFixtures oneRetroPerMergeOnFixtures attestedMergeOnFixtures measureDecreases returnAccounting verificationLifecycle defectNotice versionEditable versionOwned versionReferences identity composedWaits handoverAndClaims childWaitsAndReadiness dispositionRetained externalInterruption attestedMerge onlyAllowedStarts oneRetroPerMerge completion noSilentStuck
```

`properties_hold_on_fixture_disposition_invalid`:

```bash
../../../.github/scripts/quint-check.sh hold fixture_disposition_invalid_approved.qnt --seed 0x6542 --samples 2000 --steps 30 attestedDone lastStepPass noOwnPass oneStepPerAgent startOrder mergeOrder doneStays noLostWork oneFixPerHead fixAlone closeOnlyWhenDone restartable completionOnFixtures onlyAllowedStartsOnFixtures oneRetroPerMergeOnFixtures attestedMergeOnFixtures measureDecreases returnAccounting verificationLifecycle defectNotice versionEditable versionOwned versionReferences identity composedWaits handoverAndClaims childWaitsAndReadiness dispositionRetained externalInterruption attestedMerge onlyAllowedStarts oneRetroPerMerge completion noSilentStuck
```

`properties_hold_on_fixture_disposition_check`:

```bash
../../../.github/scripts/quint-check.sh hold fixture_disposition_check_approved.qnt --seed 0x6542 --samples 2000 --steps 30 attestedDone lastStepPass noOwnPass oneStepPerAgent startOrder mergeOrder doneStays noLostWork oneFixPerHead fixAlone closeOnlyWhenDone restartable completionOnFixtures onlyAllowedStartsOnFixtures oneRetroPerMergeOnFixtures attestedMergeOnFixtures measureDecreases returnAccounting verificationLifecycle defectNotice versionEditable versionOwned versionReferences identity composedWaits handoverAndClaims childWaitsAndReadiness dispositionRetained externalInterruption attestedMerge onlyAllowedStarts oneRetroPerMerge completion noSilentStuck
```

`properties_hold_on_fixture_composition_needs`:

```bash
../../../.github/scripts/quint-check.sh hold fixture_composition_needs_approved.qnt --seed 0x6542 --samples 2000 --steps 30 attestedDone lastStepPass noOwnPass oneStepPerAgent startOrder mergeOrder doneStays noLostWork oneFixPerHead fixAlone closeOnlyWhenDone restartable completionOnFixtures onlyAllowedStartsOnFixtures oneRetroPerMergeOnFixtures attestedMergeOnFixtures measureDecreases returnAccounting verificationLifecycle defectNotice versionEditable versionOwned versionReferences identity composedWaits handoverAndClaims childWaitsAndReadiness dispositionRetained externalInterruption attestedMerge onlyAllowedStarts oneRetroPerMerge completion noSilentStuck
```

`properties_hold_on_fixture_composition_cycle`:

```bash
../../../.github/scripts/quint-check.sh hold fixture_composition_cycle_approved.qnt --seed 0x6542 --samples 2000 --steps 30 attestedDone lastStepPass noOwnPass oneStepPerAgent startOrder mergeOrder doneStays noLostWork oneFixPerHead fixAlone closeOnlyWhenDone restartable completionOnFixtures onlyAllowedStartsOnFixtures oneRetroPerMergeOnFixtures attestedMergeOnFixtures measureDecreases returnAccounting verificationLifecycle defectNotice versionEditable versionOwned versionReferences identity composedWaits handoverAndClaims childWaitsAndReadiness dispositionRetained externalInterruption attestedMerge onlyAllowedStarts oneRetroPerMerge completion noSilentStuck
```

`properties_hold_on_fixture_composition_missing_at_seed_0x6542`:

```bash
../../../.github/scripts/quint-check.sh hold fixture_composition_missing_approved.qnt --seed 0x6542 --samples 1000 --steps 30 attestedDone lastStepPass noOwnPass oneStepPerAgent startOrder mergeOrder doneStays noLostWork oneFixPerHead fixAlone closeOnlyWhenDone restartable completionOnFixtures onlyAllowedStartsOnFixtures oneRetroPerMergeOnFixtures attestedMergeOnFixtures measureDecreases returnAccounting verificationLifecycle defectNotice versionEditable versionOwned versionReferences identity composedWaits handoverAndClaims childWaitsAndReadiness dispositionRetained externalInterruption attestedMerge onlyAllowedStarts oneRetroPerMerge completion noSilentStuck
```

`properties_hold_on_fixture_composition_missing_at_seed_0x6543`:

```bash
../../../.github/scripts/quint-check.sh hold fixture_composition_missing_approved.qnt --seed 0x6543 --samples 1000 --steps 30 attestedDone lastStepPass noOwnPass oneStepPerAgent startOrder mergeOrder doneStays noLostWork oneFixPerHead fixAlone closeOnlyWhenDone restartable completionOnFixtures onlyAllowedStartsOnFixtures oneRetroPerMergeOnFixtures attestedMergeOnFixtures measureDecreases returnAccounting verificationLifecycle defectNotice versionEditable versionOwned versionReferences identity composedWaits handoverAndClaims childWaitsAndReadiness dispositionRetained externalInterruption attestedMerge onlyAllowedStarts oneRetroPerMerge completion noSilentStuck
```

`properties_hold_on_fixture_composition_handover`:

```bash
../../../.github/scripts/quint-check.sh hold fixture_composition_handover_approved.qnt --seed 0x6542 --samples 2000 --steps 30 attestedDone lastStepPass noOwnPass oneStepPerAgent startOrder mergeOrder doneStays noLostWork oneFixPerHead fixAlone closeOnlyWhenDone restartable completionOnFixtures onlyAllowedStartsOnFixtures oneRetroPerMergeOnFixtures attestedMergeOnFixtures measureDecreases returnAccounting verificationLifecycle defectNotice versionEditable versionOwned versionReferences identity composedWaits handoverAndClaims childWaitsAndReadiness dispositionRetained externalInterruption attestedMerge onlyAllowedStarts oneRetroPerMerge completion noSilentStuck
```

`properties_hold_on_fixture_composition_subset`:

```bash
../../../.github/scripts/quint-check.sh hold fixture_composition_subset_approved.qnt --seed 0x6542 --samples 2000 --steps 30 attestedDone lastStepPass noOwnPass oneStepPerAgent startOrder mergeOrder doneStays noLostWork oneFixPerHead fixAlone closeOnlyWhenDone restartable completionOnFixtures onlyAllowedStartsOnFixtures oneRetroPerMergeOnFixtures attestedMergeOnFixtures measureDecreases returnAccounting verificationLifecycle defectNotice versionEditable versionOwned versionReferences identity composedWaits handoverAndClaims childWaitsAndReadiness dispositionRetained externalInterruption attestedMerge onlyAllowedStarts oneRetroPerMerge completion noSilentStuck
```

`properties_hold_on_fixture_composition_views`:

```bash
../../../.github/scripts/quint-check.sh hold fixture_composition_views_approved.qnt --seed 0x6542 --samples 2000 --steps 30 attestedDone lastStepPass noOwnPass oneStepPerAgent startOrder mergeOrder doneStays noLostWork oneFixPerHead fixAlone closeOnlyWhenDone restartable completionOnFixtures onlyAllowedStartsOnFixtures oneRetroPerMergeOnFixtures attestedMergeOnFixtures measureDecreases returnAccounting verificationLifecycle defectNotice versionEditable versionOwned versionReferences identity composedWaits handoverAndClaims childWaitsAndReadiness dispositionRetained externalInterruption attestedMerge onlyAllowedStarts oneRetroPerMerge completion noSilentStuck
```

`properties_hold_on_fixture_composition_default_child`:

```bash
../../../.github/scripts/quint-check.sh hold fixture_composition_default_child_approved.qnt --seed 0x6542 --samples 2000 --steps 30 attestedDone lastStepPass noOwnPass oneStepPerAgent startOrder mergeOrder doneStays noLostWork oneFixPerHead fixAlone closeOnlyWhenDone restartable completionOnFixtures onlyAllowedStartsOnFixtures oneRetroPerMergeOnFixtures attestedMergeOnFixtures measureDecreases returnAccounting verificationLifecycle defectNotice versionEditable versionOwned versionReferences identity composedWaits handoverAndClaims childWaitsAndReadiness dispositionRetained externalInterruption attestedMerge onlyAllowedStarts oneRetroPerMerge completion noSilentStuck
```

`properties_hold_on_fixture_composition_readiness`:

```bash
../../../.github/scripts/quint-check.sh hold fixture_composition_readiness_approved.qnt --seed 0x6542 --samples 2000 --steps 30 attestedDone lastStepPass noOwnPass oneStepPerAgent startOrder mergeOrder doneStays noLostWork oneFixPerHead fixAlone closeOnlyWhenDone restartable completionOnFixtures onlyAllowedStartsOnFixtures oneRetroPerMergeOnFixtures attestedMergeOnFixtures measureDecreases returnAccounting verificationLifecycle defectNotice versionEditable versionOwned versionReferences identity composedWaits handoverAndClaims childWaitsAndReadiness dispositionRetained externalInterruption attestedMerge onlyAllowedStarts oneRetroPerMerge completion noSilentStuck
```

`properties_hold_on_fixture_composition_legacy`:

```bash
../../../.github/scripts/quint-check.sh hold fixture_composition_legacy_approved.qnt --seed 0x6542 --samples 2000 --steps 30 attestedDone lastStepPass noOwnPass oneStepPerAgent startOrder mergeOrder doneStays noLostWork oneFixPerHead fixAlone closeOnlyWhenDone restartable completionOnFixtures onlyAllowedStartsOnFixtures oneRetroPerMergeOnFixtures attestedMergeOnFixtures measureDecreases returnAccounting verificationLifecycle defectNotice versionEditable versionOwned versionReferences identity composedWaits handoverAndClaims childWaitsAndReadiness dispositionRetained externalInterruption attestedMerge onlyAllowedStarts oneRetroPerMerge completion noSilentStuck
```

`properties_hold_on_fixture_composition_interruption`:

```bash
../../../.github/scripts/quint-check.sh hold fixture_composition_interruption_approved.qnt --seed 0x6542 --samples 2000 --steps 30 attestedDone lastStepPass noOwnPass oneStepPerAgent startOrder mergeOrder doneStays noLostWork oneFixPerHead fixAlone closeOnlyWhenDone restartable completionOnFixtures onlyAllowedStartsOnFixtures oneRetroPerMergeOnFixtures attestedMergeOnFixtures measureDecreases returnAccounting verificationLifecycle defectNotice versionEditable versionOwned versionReferences identity composedWaits handoverAndClaims childWaitsAndReadiness dispositionRetained externalInterruption attestedMerge onlyAllowedStarts oneRetroPerMerge completion noSilentStuck
```

`properties_hold_on_fixture_composition_interruption_scope_at_seed_0x6542`:

```bash
../../../.github/scripts/quint-check.sh hold fixture_composition_interruption_scope_approved.qnt --seed 0x6542 --samples 1000 --steps 30 attestedDone lastStepPass noOwnPass oneStepPerAgent startOrder mergeOrder doneStays noLostWork oneFixPerHead fixAlone closeOnlyWhenDone restartable completionOnFixtures onlyAllowedStartsOnFixtures oneRetroPerMergeOnFixtures attestedMergeOnFixtures measureDecreases returnAccounting verificationLifecycle defectNotice versionEditable versionOwned versionReferences identity composedWaits handoverAndClaims childWaitsAndReadiness dispositionRetained externalInterruption attestedMerge onlyAllowedStarts oneRetroPerMerge completion noSilentStuck
```

`properties_hold_on_fixture_composition_interruption_scope_at_seed_0x6543`:

```bash
../../../.github/scripts/quint-check.sh hold fixture_composition_interruption_scope_approved.qnt --seed 0x6543 --samples 1000 --steps 30 attestedDone lastStepPass noOwnPass oneStepPerAgent startOrder mergeOrder doneStays noLostWork oneFixPerHead fixAlone closeOnlyWhenDone restartable completionOnFixtures onlyAllowedStartsOnFixtures oneRetroPerMergeOnFixtures attestedMergeOnFixtures measureDecreases returnAccounting verificationLifecycle defectNotice versionEditable versionOwned versionReferences identity composedWaits handoverAndClaims childWaitsAndReadiness dispositionRetained externalInterruption attestedMerge onlyAllowedStarts oneRetroPerMerge completion noSilentStuck
```

`properties_hold_on_fixture_composition_labelled_handover`:

```bash
../../../.github/scripts/quint-check.sh hold fixture_composition_labelled_handover_approved.qnt --seed 0x6542 --samples 2000 --steps 30 attestedDone lastStepPass noOwnPass oneStepPerAgent startOrder mergeOrder doneStays noLostWork oneFixPerHead fixAlone closeOnlyWhenDone restartable completionOnFixtures onlyAllowedStartsOnFixtures oneRetroPerMergeOnFixtures attestedMergeOnFixtures measureDecreases returnAccounting verificationLifecycle defectNotice versionEditable versionOwned versionReferences identity composedWaits handoverAndClaims childWaitsAndReadiness dispositionRetained externalInterruption attestedMerge onlyAllowedStarts oneRetroPerMerge completion noSilentStuck
```
### Times

Each target's time in its last local run, in seconds, beside the slowest time of the same check on GitHub's `ubuntu-24.04-arm` runner of 4 CPUs in #6306's runs 48364514902 and 48396934736, or the later run that measured a split module (`.github/ci-notes/ci.md` of that pull request).
The local runs ran all 95 fast targets at once on a host of 288 CPUs whose load average was near 1,000 from other work, so they are slower than GitHub's: the simulator hold took 273 s here and 161 s there.
Each target's deadline is about three times its time here, 600 s for a typecheck or a generator target, 900 s for a test module and 1,200 s for a hold or a witness, each under the 45 minutes within which a check ends on a CI runner of 4 CPUs.
In the local runs every witness was reached by the simulator, and none ran its TLC fallback.
A witness the simulator stops reaching runs its fallback on `plan_workflow.qnt`, whose transpile for TLC does not end within a fast check (the module's header says so, and a transpile of `family_data.qnt` by the stock Quint ran past 3,600 s here without ending), so such a target fails at its 1,200 s deadline rather than passing: a missed witness fails its check, by the deadline and not by a TLC verdict.

| Target | Here | GitHub, #6306 |
| --- | --- | --- |
| `corpus_infra_1232_normal_tests_pass` | 21 | 3 |
| `corpus_infra_3193_normal_approved_typechecks` | 148 | 45 |
| `corpus_infra_3585_normal_approved_typechecks` | 89 | 43 |
| `corpus_infra_4681_normal_approved_typechecks` | 77 | 44 |
| `deep_typechecks` | 117 | 52 |
| `family_1232_approved_typechecks` | 87 | 45 |
| `family_data_typechecks` | 98 | 45 |
| `faults_deep_tests_pass` | 223 | 103 |
| `faults_tests_pass` | 342 | 191 |
| `faults_v44_tests_pass` | 275 | 148 |
| `fixture_composition_cycle_approved_typechecks` | 111 | 50 |
| `fixture_composition_default_child_approved_typechecks` | 100 | 49 |
| `fixture_composition_handover_approved_typechecks` | 117 | 53 |
| `fixture_composition_interruption_approved_typechecks` | 93 | 53 |
| `fixture_composition_interruption_scope_approved_typechecks` | 117 | 51 |
| `fixture_composition_labelled_handover_approved_typechecks` | 99 | 51 |
| `fixture_composition_legacy_approved_typechecks` | 83 | 53 |
| `fixture_composition_missing_approved_typechecks` | 146 | 52 |
| `fixture_composition_needs_approved_typechecks` | 93 | 52 |
| `fixture_composition_readiness_approved_typechecks` | 97 | 50 |
| `fixture_composition_subset_approved_typechecks` | 132 | 51 |
| `fixture_composition_views_approved_typechecks` | 133 | 31 |
| `fixture_disposition_cancel_approved_typechecks` | 121 | 50 |
| `fixture_disposition_check_approved_typechecks` | 91 | 51 |
| `fixture_disposition_invalid_approved_typechecks` | 76 | 51 |
| `gen_tests_pass` | 55 | 9 |
| `gen_typechecks` | 9 | 2 |
| `plan_workflow_typechecks` | 111 | 51 |
| `properties_hold_in_the_simulator` | 273 | 161 |
| `properties_hold_on_fixture_composition_cycle` | 386 | 213 |
| `properties_hold_on_fixture_composition_default_child` | 243 | 133 |
| `properties_hold_on_fixture_composition_handover` | 287 | 146 |
| `properties_hold_on_fixture_composition_interruption` | 313 | 177 |
| `properties_hold_on_fixture_composition_interruption_scope_at_seed_0x6542` | 301 | 178 |
| `properties_hold_on_fixture_composition_interruption_scope_at_seed_0x6543` | 326 | 173 |
| `properties_hold_on_fixture_composition_labelled_handover` | 287 | 166 |
| `properties_hold_on_fixture_composition_legacy` | 242 | 131 |
| `properties_hold_on_fixture_composition_missing_at_seed_0x6542` | 298 | 148 |
| `properties_hold_on_fixture_composition_missing_at_seed_0x6543` | 301 | 139 |
| `properties_hold_on_fixture_composition_needs` | 363 | 198 |
| `properties_hold_on_fixture_composition_readiness` | 175 | 102 |
| `properties_hold_on_fixture_composition_subset` | 224 | 132 |
| `properties_hold_on_fixture_composition_views` | 177 | 53 |
| `properties_hold_on_fixture_disposition_cancel` | 251 | 129 |
| `properties_hold_on_fixture_disposition_check` | 140 | 72 |
| `properties_hold_on_fixture_disposition_invalid` | 257 | 131 |
| `reaches_did_add_part` | 128 | 60 |
| `reaches_did_agent_wait` | 154 | 54 |
| `reaches_did_cancellation` | 165 | 67 |
| `reaches_did_canonical_admission` | 115 | 57 |
| `reaches_did_canonical_part` | 112 | 51 |
| `reaches_did_canonicalize` | 178 | 74 |
| `reaches_did_child_boundary` | 117 | 55 |
| `reaches_did_close` | 112 | 54 |
| `reaches_did_composition_refused` | 121 | 79 |
| `reaches_did_confirm` | 110 | 56 |
| `reaches_did_defect` | 135 | 56 |
| `reaches_did_defect_notice` | 142 | 57 |
| `reaches_did_disposition_refused` | 106 | 54 |
| `reaches_did_early_start` | 103 | 55 |
| `reaches_did_fix` | 123 | 66 |
| `reaches_did_fix_no_commit` | 152 | 56 |
| `reaches_did_handover` | 149 | 58 |
| `reaches_did_interruption_recovery` | 144 | 56 |
| `reaches_did_joined_return` | 147 | 55 |
| `reaches_did_late_defect` | 100 | 52 |
| `reaches_did_legacy_scoped` | 166 | 59 |
| `reaches_did_manual_close` | 112 | 57 |
| `reaches_did_merge` | 134 | 52 |
| `reaches_did_merge_refused` | 116 | 56 |
| `reaches_did_next_change` | 150 | 52 |
| `reaches_did_notice_failed` | 98 | 55 |
| `reaches_did_own_defect_recovery` | 153 | 61 |
| `reaches_did_owner_only` | 114 | 69 |
| `reaches_did_qualified_need` | 106 | 58 |
| `reaches_did_ready_before_verification` | 154 | 67 |
| `reaches_did_restarted_done` | 103 | 56 |
| `reaches_did_retro` | 98 | 55 |
| `reaches_did_return_after_attestation` | 123 | 55 |
| `reaches_did_session_replacement` | 151 | 58 |
| `reaches_did_stale_pass` | 135 | 56 |
| `reaches_did_stop_and_restart` | 107 | 55 |
| `reaches_did_stop_no_return` | 132 | 56 |
| `reaches_did_sub_report` | 130 | 54 |
| `reaches_did_subset_claim` | 140 | 96 |
| `reaches_did_substitute` | 127 | 57 |
| `reaches_did_take_head` | 123 | 55 |
| `reaches_did_transfer` | 142 | 61 |
| `reaches_did_version` | 144 | 56 |
| `setup_groups_tests_pass` | 157 | not measured |
| `sim_deep_typechecks` | 98 | 66 |
| `v44_continuation_tests_pass` | 269 | 148 |
| `v44_tests_pass` | 292 | 152 |
| `workflow_rules_tests_pass` | 266 | 90 |
| `workflow_tests_pass` | 286 | 133 |

### The deep run's parts

The approved-only deep run has 596 logical parts: 82 daily parts, 512 shards and two equality parts.
The daily parts are 65 setups holds and twelve refusal probes, on one compile of `deep.qnt`, and the family part, three corpus parts and the simulator.
A deep part runs as a Bazel test target tagged `merge-group-placement` and `merge-group-excluded`, which the daily schedule of [`ci.yaml`](../../../.github/workflows/ci.yaml) (`37 16 * * *`) runs, and so does a dispatch that names its class, `gh workflow run ci.yaml --ref <branch> -f job=test-arm64` ([the targets notes](../../../.github/ci-notes/ci-job-targets.md#slow-tests-and-placements)).
That run has one schedule for every part, at most 12 `test-arm64` legs, and a leg's limit of 180 minutes (the pair limit of [`.github/ci/test-times.json`](../../../.github/ci/test-times.json)), within GitHub's 360 for a job; and a test target runs at most 4,200 seconds there, `test:ci --test_timeout`'s value for `eternal` in [`.bazelrc`](../../../.bazelrc).
A part that cannot end in those limits is no target: the run would select it and fail.

One part fits: the simulator, `properties_hold_in_the_deep_simulator`, all 34 properties on `sim_deep.qnt` at seed `0x6542`, 2,000 samples of 60 steps.
It installs no Java and has no TLC fallback.
As its target it took 873 s here, on the loaded host of [Times](#times), and its command by hand 1,082 s; its deadline is 4,200 s.

`properties_hold_in_the_deep_simulator`:

```bash
../../../.github/scripts/quint-check.sh hold sim_deep.qnt --seed 0x6542 --samples 2000 --steps 60 attestedDone lastStepPass noOwnPass oneStepPerAgent startOrder mergeOrder doneStays noLostWork oneFixPerHead fixAlone closeOnlyWhenDone restartable completionOnFixtures onlyAllowedStartsOnFixtures oneRetroPerMergeOnFixtures attestedMergeOnFixtures measureDecreases returnAccounting verificationLifecycle defectNotice versionEditable versionOwned versionReferences identity composedWaits handoverAndClaims childWaitsAndReadiness dispositionRetained externalInterruption attestedMerge onlyAllowedStarts oneRetroPerMerge completion noSilentStuck
```

No other part fits, so none is a target:

- Each part on the compiled family module, the family hold of INFRA-1232 normal, the three corpus parts and the 512 shards, reads one compile of `family_data.qnt` by the patched compile, which took 8,438 s, 141 minutes, on GitHub's `ubuntu-24.04-arm` runner in run 48592901212.
  A leg that compiles it has under 39 minutes left for its setup and its parts, and each part's TLC run is longer than that.
  The family hold's TLC took 7,220 s on GitHub's runner, in the compile route of the same plan in that run.
  The corpus parts took 2,812 s, 4,923 s and 21,625 s of TLC in a build Job of 4 CPUs on the root-v40 model ([`corpus/README.md`](corpus/README.md)), and GitHub's runner took 2.2 times a build Job's time on the compile, so each is past a test's 4,200 s.
  Four 64-plan shards took TLC 1,366 to 14,129 s each on GitHub's runner; at those times the 512 shards of 32 plans come to hundreds of runner-hours (an estimate from four shards, not a measurement of the 512), and the run's 12 legs of 180 minutes are 36.
- The 65 setups holds and the twelve refusal probes read one compile of `deep.qnt`, which took 7,742 s in a build Job of 4 CPUs at `a558b2f5`; at the family compile's ratio that is about 17,000 s on GitHub's runner, past a leg's 180 minutes before any hold starts.
- The two equality parts compile inside their check, by the compile route of `.github/scripts/plan-workflow-equality.sh`: 8,402 s for shard 0, and 8,391 s with 7,220 s of TLC for INFRA-1232 normal, on GitHub's runner in run 48592901212, each past a test's 4,200 s.

Those parts run by hand, in a build Job or on a host whose limits hold them, with the commands below.
Install the pinned tools with the patched compile and Java, and export what the installer prints:

```bash
tool_settings=$(bash .github/actions/install-model-tools/install.sh --java --patched-compile "$TMPDIR/model-tools") && {
  while IFS= read -r setting; do export "$setting"; done <<< "$tool_settings"
  export PATH="${QUINT%/*}:$PATH"
}
```

The patched compile needs `node`, `npm` and `git` on `PATH`, and the network, which `npm ci` reads its locked packages from ([`install.sh`](../../../.github/actions/install-model-tools/install.sh) says why stock Quint 0.35.0 cannot compile this model).
`quint-check.sh` runs `$QUINT_TLC_COMPILE` for each transpile, and Quint for every other command.
`WORK` below is a directory of your own, which holds the compiled modules, the data modules of the setups helper and the traces.

```text
# From the model directory. ALL_PROPERTIES is the list of "Run it". The family compile, once:
../../../.github/scripts/quint-check.sh compile family_data.qnt "$WORK/compiled/family_data.tla"
# COMPILED is that module, and SHA256 its SHA-256, which the compile writes beside it. The deep compile, once:
../../../.github/scripts/quint-check.sh compile deep.qnt "$WORK/compiled/deep.tla"
# One setups hold: GROUP is the names of one line of setup_groups.qnt, and FOCUS that line's name, or GROUP is
# INFRA-1232-normal and FOCUS plan. The helper reads the deep compile from $RUNNER_TEMP/compiled.
(cd ../../.. && RUNNER_TEMP="$WORK" PROBE=hold FOCUS_NAMES="$GROUP" HOLD_NAME="deep-hold-$FOCUS-approved" .github/scripts/plan-workflow-refusal.sh)
# The family hold of INFRA-1232 normal.
bun gen/families.ts corpus INFRA-1232-normal
../../../.github/scripts/quint-check.sh tlc-data hold "$COMPILED" "$SHA256" shards/plans_data_INFRA_1232_normal.tla FAMILY_PLANS=PlansData "$WORK/traces/family-hold-approved.json" $ALL_PROPERTIES
# SHARD is 0 through 511.
bun gen/families.ts shards ci_shape_1232 512 "$SHARD"
../../../.github/scripts/quint-check.sh tlc-data hold "$COMPILED" "$SHA256" "shards/plans_data_${SHARD}.tla" FAMILY_PLANS=PlansData "$WORK/traces/shard-approved-${SHARD}.json" $ALL_PROPERTIES
# PLAN is INFRA-4681-normal, INFRA-3193-normal or INFRA-3585-normal.
bun gen/families.ts corpus "$PLAN"
../../../.github/scripts/quint-check.sh tlc-data hold "$COMPILED" "$SHA256" "shards/plans_data_${PLAN//-/_}.tla" FAMILY_PLANS=PlansData "$WORK/traces/corpus-${PLAN}-approved.json" $ALL_PROPERTIES
# Shard 0 equality, after writing that shard above: both routes, then their comparison.
../../../.github/scripts/plan-workflow-equality.sh run shards/approved_0.qnt shards/plans_data_0.tla "$COMPILED" "$SHA256" "$WORK/traces/equal-shard-approved-0"
# INFRA-1232 normal equality: the compile route, which needs no family compile, and the data route, which needs it
# and the plan's data module above, beside each other, then the comparison of their two logs.
../../../.github/scripts/plan-workflow-equality.sh compile family_1232_approved.qnt "$WORK/traces/equal-1232"
../../../.github/scripts/plan-workflow-equality.sh data shards/plans_data_INFRA_1232_normal.tla "$COMPILED" "$SHA256" "$WORK/traces/equal-1232"
../../../.github/scripts/plan-workflow-equality.sh compare "$WORK/traces/equal-1232-compile.log" "$WORK/traces/equal-1232-data.log"
```

What each part checks, and what the earlier runs of them measured:

- The family compile compiles `family_data.qnt` once, by the patched compile, and writes the TLA+ module and its SHA-256 beside it.
  `family_data.qnt` binds `workflow` as a shard's main module does, with its plans the constant `FAMILY_PLANS`, so the compiled module holds no plan.
  gen/texts.ts writes this facade from the canonical family bounds and property lists; the committed-output drift test checks it too.
  Each TLC part on the family's bounds writes its own plans as a TLA+ data module with `gen/families.ts`, and runs TLC on the module with `CONSTANT FAMILY_PLANS <- PlansData` (`quint-check.sh tlc-data`).
  A part fails where the module is missing or its SHA-256 is not the one the compile gave.
  In a build Job of 4 CPUs, a compile takes about an hour whatever its plans: 3,812 s for this module with none, and 3,822 s and 3,881 s for one and eight plans.
  GitHub's runner is slower: on `ubuntu-24.04-arm` in run 48592901212, the compile step took 8,438 s and the job 8,484 s, 141.4 minutes.
- The deep compile compiles `deep.qnt` once, the same way.
  `FOCUS` is a set of names: a nonempty set selects each admitted setup of `deep.qnt` whose name it holds and each admitted plan setup whose `Plan.name` it holds, and a name that names neither selects nothing.
  The corpus plan's name is `INFRA-1232-normal`, so `FOCUS = Set("INFRA-1232-normal")` selects INFRA-1232 normal alone; a plan setup's own `Setup.name` stays `""`.
  The helper's `FOCUS_NAMES` and `HOLD_NAME` hold one such group on the same compile ([Refusals](#refusals)).
  Each of the twelve refusal checks below uses the same compile with its own data bindings.
  `.github/scripts/plan-workflow-refusal.sh` generates each data module and reads every property from `family_data.qnt`, in declaration order.
  The family hold remains on the separate compiled family module with INFRA-1232 normal as data, at the family's unchanged bounds.
  The 65 holds replace the one whole hold of an earlier layout: one binds the names of each group of `setup_groups.qnt`, and one binds `INFRA-1232-normal` alone, and `setup_groups_test.qnt` (the target `setup_groups_tests_pass`) checks that the groups and the plan together are the whole admitted population, each name once.
- The shards hold the family `ci_shape_1232` in 512 shards, 32 plans to shard 504 and 31 from 505.
  Each writes its shard's data module first, then checks every property `family_data.qnt` declares once, on the compiled module.
- The three corpus parts hold INFRA-4681 normal, INFRA-3193 normal and INFRA-3585 normal as separate exhaustive inputs, each on the compiled module with the plan as data.
- The two equality parts compile on purpose: each holds all 34 properties on the compile of a module that holds its plans and on the compiled family module with the same plans as data, and passes only where both route logs name the same properties, give the exit status 0, end a TLC search with no error and at least one distinct state, and agree in states generated, distinct states and depth (`.github/scripts/plan-workflow-equality.sh`).
  Shard 0's `run` tries the data route even after the compile route fails.
  INFRA-1232 normal's two routes run beside each other: `compile` needs no family compile, and `data` transpiles nothing and starts no Apalache server; `compare` reads their two logs, and fails where a route failed or kept no whole log.

INFRA-1232 normal's equality part is two routes because one GitHub job did not hold it: in run [48592901212](https://github.com/cybermonklabs/legion/actions/runs/48592901212) at `69d6e487`, job [149438874721](https://github.com/cybermonklabs/legion/actions/runs/48592901212/job/149438874721) on `ubuntu-24.04-arm` compiled `family_1232_approved.qnt` in 8,391 s, held all 33 properties with 8,599,492 states generated, 654,852 distinct states and depth 113 in 7,220 s of TLC, and was cancelled at GitHub's six-hour job limit 5,946 s into the data route, before any comparison.
The compile route alone took 15,611 s; the data route needs no compile of its own, so the two run beside each other.
In the same run, shard 0's equality job [149438874746](https://github.com/cybermonklabs/legion/actions/runs/48592901212/job/149438874746) passed: each route counted 497,824 states generated, 35,432 distinct states and depth 55, after an 8,402 s compile and TLC runs of 240 s and 242 s.
The corpus README's older table includes runs from model head `997cc243` (2026-11-30), with one failed report per step, every other bound 0 and that model's hold invariants; those measurements cover no part of today's model.

A deep setup includes the fixture's own budgets even when the facade's global versions/stops bound is zero.
The main `deep.qnt` reduction is `REDUCE_CHAINS_UNCODED`.
A generated fast fixture facade instead uses `REDUCE_ALL`, which reduces each fixture whose Setup reduces.
Those methods are not interchangeable evidence.

The TLC wrapper extends one compiled module, or the compiled module and a data module, declares each named invariant separately, and uses `-deadlock` and `-dumpTrace json`.
A hold passes only on TLC exit 0 with at least one distinct state counted.
The deep parts use a 12G heap and four workers, `quint-check.sh`'s defaults.
Fast fallback's smaller settings remain distinct.
Counterexamples stay in the log and in `$WORK/traces`.
The normal setups hold has no completed verdict at the refusal measurement head below: it still enumerates initial states.
Four shards of 64 plans of a 256-way split took TLC 1,366 to 14,129 s on GitHub's runner on the compiled module, with the same counts as a compile of each, so the family runs in 512 shards.
A shard part that passes four hours is a finding that splits the family further, without dropping any family plan.
The deep compile took 7,742 s in a build Job of 4 CPUs at `a558b2f5`, about twice the family compile's 3,812 s there, and the family compile's 8,438 s on GitHub's runner scales that to about 17,100 s, an estimate and no measurement.

The groups of `setup_groups.qnt` are provisional.
They pack the setups from one TLC run of each own setup alone, each process's seconds including its start, in build Jobs of 4 CPUs and 24 GiB at `a558b2f5`.
The 40 measured setups go first fit, longest first, into groups whose summed seconds are at most 3,600, so that three times a group's build-Job time stays under 180 minutes on GitHub's runner.
Three times is the family compile's measured ratio, 8,438 s on GitHub against 3,812 s in a build Job, about 2.2, with about a third more for runner variance; the sums also count each setup's own TLC start, which a group pays once.
This gives `group01`, `version-cycle` alone at 6,383 s; `group02`, five setups at 3,567 s; `group03`, twenty at 3,507 s; and `group04`, fourteen at 1,684 s.
`version-cycle` would take about 235 minutes on GitHub at the compile's ratio, so a measured time over 180 minutes is a finding, not a limit to raise.
Each of the 60 setups with no measurement has a group of its own, `group05` to `group64`, and `late-defect-twice-2` to `late-defect-twice-8`, whose initial state is `late-defect-twice-1`'s, share its `group62`.

The three added fixture facades are `composition-interruption`, `composition-interruption-scope` and `composition-labelled-handover`.
`composition-interruption-defect` is in `FIXTURES`, not a sixteenth generated facade or fixture target.
The new `composition-interruption-defect-route` and `composition-interruption-own-defect` are likewise whole-model/fixed-test setups, not additional generated facades.

### Refusals

The historical twelve-probe measurement below used scratch head `88c4da75bf9b139053c11caef529e355a13cd333`, in build Job `infra6542-probes-zzkjk`.
Each measured row checked the old 33 properties together on one compile of `deep.qnt`; it covers neither `lastStepPass` nor the monitor-expanded compiled module.
Each row is one run of `.github/scripts/plan-workflow-refusal.sh` on the compile of `deep.qnt`, by hand ([The deep run's parts](#the-deep-runs-parts) says why no CI leg holds it), with its own log and expected result.

All rows retain their setup's bounds and reduction, with `REDUCE_CHAINS_UNCODED` in the deep module.
`noBounds` sets every event budget to zero, with no CI tasks, review cap 3 and a hook at each fifth return.
`both-author` alone sets `k=1` on those bounds.
Runtime rules remain enabled except that the three keyed-as-written probes disable `v-substitute`.
Their `own-pass` rule stays enabled.
Structural probes bypass exactly the listed refusal reason sets, not every refusal.

| Focus | Refusal reason set | Bounds / reduction | Historical expected verdict | Historical break or hold | Distinct / depth |
| --- | --- | --- | --- | --- | --- |
| `both-author` | `attester-keyed` | `noBounds`, `k=1` / reduced | violation | `completionOnFixtures` | 17 / 13 |
| `ineligible` | `attester-keyed` | `noBounds` / reduced | violation | `completion` | 11 / 9 |
| `review-by-implementer` | `attester-keyed` | `noBounds` / reduced | violation | `completion` | 10 / 10 |
| `needs-added-part` | `needs-part` | `noBounds` / reduced | violation | `completionOnFixtures` | 24 / 17 |
| `owner-and-implementation` | `steps-and-owner` | `noBounds` / reduced | violation | `completionOnFixtures` | 4 / 3 |
| `steps-and-owner` | `steps-and-owner` | `noBounds` / reduced | hold | all 33 hold | 16 / 8 |
| `no-attester` | `unattested` | `noBounds` / reduced | violation | `attestedDone` | 12 / 9 |
| `merge-cycle` | `wait-cycle` | `noBounds` / reduced | violation | `completionOnFixtures` | 27 / 9 |
| `early-merge-cycle` | `wait-cycle` | `noBounds` / reduced | violation | `completion` | 24 / 12 |
| `plain-cycle` | `cycle`, `wait-cycle` | `noBounds` / reduced | violation | `completionOnFixtures`, initial state | not emitted / not emitted |
| `refused-merge` | `merge-wait`, `wait-cycle` | `noBounds` / reduced | violation | `completionOnFixtures` | 6 / 5 |
| `needs-part` | `needs-part`, `wait-cycle` | `noBounds` / reduced | violation | `completionOnFixtures`, initial state | not emitted / not emitted |

**Historical missing-audit finding: `steps-and-owner`.**
The old 33-property search held, generated 43 states, found 16 distinct states and exhausted its queue at depth 8.
The sub-owner branch of `startTask` bypasses `enter`, so this plan's declared `Tester` step never runs.
That hold establishes neither safe execution of both declarations nor that the refusal is unnecessary.
`workflow_test.qnt::ignoredDeclaredTesterTest` now takes the unchanged `REFUSED_EXAMPLES` setup through `startTask(0)`, `ciReport(0,"pass")`, `subReport(0)`, `lastDone(0)` and `merge(0)`, with only `refuse-steps-and-owner` bypassed.
At Done the declared Tester is still Idle with `noRep`; the independent transition audit records `lastStepPass`, while `attestedDone`, `attestedMerge` and `noOwnPass` retain their behavior.
The current probe therefore requires a named `lastStepPass` break while checking all 34 properties, not the historical hold.
No exhaustive 34-property measurement is recorded here; the setup, bounds, reductions, refusal and runtime rules are unchanged.
The three keyed probes break completion, not `noOwnPass`.
At the same head and bounds, `noOwnPass` alone exhaustively held for each keyed focus with substitution disabled.
With `DROP=refuse-attester-keyed`, substitution stays enabled.
Both the `noOwnPass`-only command and the same all-33 violation command then failed after completed nonempty holds: 44 distinct states for `both-author`, 26 for `ineligible` and 23 for `review-by-implementer`.
These are separate facts, not an own-work violation.
Spec v44 and task v74 approve Completion as the property protected by these keyed refusals, not an own-work violation.
The separate `c-properties` control still disables both own-pass and substitution and must break `noOwnPass`.
Each current keyed check runs all 34 properties and accepts only its prescribed named break: `completionOnFixtures` for `both-author`, `completion` for `ineligible` and `review-by-implementer`.
It runs the same all-property violation command with substitution enabled as its negative control.
The helper accepts that expected failure only on checker exit 1, a completed no-error TLC line, TLC's real exit-0 line, a positive distinct total, an empty queue and no invariant break.
It rejects tool failures, killed runs, missing modules/data, empty searches and incomplete logs.
A failed primary probe still fails the check after a valid control.
The already-measured `noOwnPass`-only commands are not repeated by the helper.
Logs and violation traces have distinct prefixes under `$RUNNER_TEMP/traces/refusal-<focus>`, with `-substitution` for a control.

Run one probe from the repository root after the deep compile (its module at `$RUNNER_TEMP/compiled/deep.tla`, its SHA-256 beside it) and the tool installation of [The deep run's parts](#the-deep-runs-parts):

```bash
PROBE=both-author .github/scripts/plan-workflow-refusal.sh
```

Set `PROBE` to any focus in the table, or to `hold` for the normal setups hold.
The helper generates `probe_data.tla` under a run-specific runner temporary directory and binds `DROP=ProbeDrop`, a string, and `FOCUS=ProbeFocus`, a TLA+ set of names.
Each refusal probe binds the set of its one setup, which names no plan of `deep.qnt`, so the probe starts from that setup alone.
With `PROBE=hold`, `FOCUS_NAMES` lists setup and plan names separated by spaces, and the hold binds that set; unset or empty, it binds the empty set, the whole population.
`HOLD_NAME` names that hold's data directory, log and trace under `$RUNNER_TEMP`, `deep-hold-approved` by default; it starts with a letter or digit and contains only letters, digits, `_` and `-`.
The helper refuses `FOCUS_NAMES` or `HOLD_NAME` with any other `PROBE`, even when empty, and refuses a focus name that is not letters, digits and `-`.

```bash
PROBE=hold FOCUS_NAMES='INFRA-1232-normal' HOLD_NAME=deep-corpus-approved .github/scripts/plan-workflow-refusal.sh
```

For a mixed group, use `FOCUS_NAMES='nested INFRA-1232-normal'` with a different `HOLD_NAME` so neither run overwrites the other's evidence.
The generator's direct form is `bun tests/models/plan-workflow/gen/families.ts probe <drop> [<focus name>...] --out <dir>`, with each name a separate argument; no names writes `ProbeFocus == {}`.

The helper reads the compile's SHA-256 sidecar, and the shared checker refuses a missing module or a different digest.
The helper performs no compile, retry or alternate check.
An expected violation requires TLC exit 12 and a listed invariant named as broken; the keyed probes and `steps-and-owner` additionally require their exact names above.
The normal hold with the empty drop and focus is still uncompleted at the measurement head, not a pass inferred from these probes.
`workflow_test.qnt` compares the selected Setup records for empty, singleton, corpus-only, grouped and unknown-name selections, with a refused plan and fixture kept out even when named.
Its singleton and corpus-only tests call the real `init` and compare the complete starting state against `initSetup` on the original Setup.
The generator tests check the TLA+ set values, and the helper test reads those generated bindings through the shared checker's wrapper with only TLC replaced.


### The modules of R4's two runs

| Run and method | Actual initial states | Composition case |
| --- | --- | --- |
| Fast whole-model simulator, `plan_workflow.qnt` | `FIXTURES.concat(WITNESSES)` and INFRA-1232 normal. `WEIGHTS` changes sampling only. Its weights 36 for `disposition-check`, 29 for `disposition-transfer` and 20 for `composition-interruption-defect-route` draw the setups that reach `didCancellation` and `didTransfer` in 30 steps, and `didOwnDefectRecovery` in 50, often enough for the simulator to reach each at seed `0x6542`. | Named composition inputs exist. A witness/trace must identify which one the run reached. |
| Fast named-fixture simulator | One original Setup per generated facade, with its own bounds and `REDUCE_ALL`. composition-subset's Setup runs every interleaving. | Each named case is isolated. A passing grouped run is sampled, not exhaustive. |
| Fast fixed-action tests, `v44_test.qnt`, `v44_continuation_test.qnt` and `faults_v44_test.qnt` | `v44_cases` binds the real workflow, with the selected Setup's `reduce` set false. | Deterministic paths, not runs through `step`'s reduced action selection. |
| Fast witness calls | One negated witness per command on `plan_workflow.qnt`, with TLC fallback, at 30 steps, or 50 for `didOwnDefectRecovery`. | Each observed witness gives its own reachable case, not a whole-module hold result. |
| Deep setups TLC, `deep.qnt` | Every fixture/witness Setup and INFRA-1232 normal. Fixture budgets override facade defaults. | Exhaustive only after a completed TLC run. |
| Deep simulator, `sim_deep.qnt` | Every example, all fourteen corpus plans, twenty `sim12` plans, and named setups. Plans run all interleavings with every budget 1. | Inline parts have canonical child identities. Dedicated handover/claims require the named inputs. |
| No-part family and its 512 shards | 16,377 plans of three tasks/five steps, one failed report per step, no versions/stops/other failures. | No part or composition. Exporting the properties establishes no composition case. |
| Three standalone corpus facades | Each original corpus plan alone, no extra Setup or composition input. | No new composition scenario. Unchanged corpus data is not expanded by new exports. |

## Files

| File | What it holds |
| --- | --- |
| `plan_form.qnt` | Plan, StepDef, Composition, Proposal, WorkRef and Disposition types. Canonical origins, alias resolution, composed needs and event wait graph. |
| `workflow.qnt` | The shared state machine, guards, actions, independent transition audits, 34 exported properties and 43 witness predicates. |
| `examples.qnt` | Existing plans, preserved historical finding fixtures, bounded proposals, dispositions and composition inputs. |
| `v44_cases.qnt` | Fixed-action helpers that call the same workflow. It disables reduction for those tests, rather than defining a second scheduler. |
| `v44_test.qnt`, `v44_continuation_test.qnt` | Plan/refusal regressions, retained-work controls, interruption scope/recovery, labelled handover and noticed-owner repair scenarios. `v44_continuation_test.qnt` holds the later tests of the one module `v44_test.qnt` was, in their order, from the requests for new work on, so that each module's `quint test` call is a check of its own of under five minutes on GitHub's runner. |
| `faults_v44_test.qnt` | Single-rule controls, including interruption and owner-repair faults. Earlier measured 67-case and 69-case results retain their own source identities under Results. |
| `workflow_test.qnt`, `workflow_rules_test.qnt`, `faults_test.qnt`, `faults_deep_test.qnt` | Existing plan, behavior, witness, historical-v37, version and planted-fault tests. `workflow_rules_test.qnt` holds the later tests of the one module `workflow_test.qnt` was, in their order, so that each module's `quint test` call is a check of its own of under five minutes on GitHub's runner. |
| `plan_workflow.qnt`, `deep.qnt`, `sim_deep.qnt` | Fast sampler, exhaustive setups, and deep sampler facades. |
| `family_1232_approved.qnt`, `corpus_INFRA_<n>_normal_approved.qnt` | Generated fixed-plan facades. No extra composition Setup. |
| `family_data.qnt` | Generated by `gen/texts.ts` from the canonical family bounds and properties: `workflow` on the constant `FAMILY_PLANS`, which each TLC part binds to its plans as data. |
| `fixture_<name>_approved.qnt` | The matching CI completion's generated one-Setup fast facade, written by `gen/texts.ts`. |
| `gen/faults.ts` | Executable TypeScript fault catalog with root citations, fixture, broken property or exact `why`. |
| `gen/families.ts`, `gen/plans.ts`, `gen/texts.ts` | Existing family, corpus and facade writers. |
| `gen/plan-shapes.json` | Committed regression shapes for `p662`, `p6406`, `p6031`, retaining their measured identity. |
| `gen/deadends.ts`, `gen/testdata/` | Existing Java/TLC reduction controls and recorded parser input. |
| `corpus/`, `plans/`, generated `shards/` | Original corpus, sampled/generated plan values and run-time family shards. |

The writer commands remain:

```text
bun tests/models/plan-workflow/gen/plans.ts write
bun tests/models/plan-workflow/gen/families.ts write <family>
bun tests/models/plan-workflow/gen/families.ts shards ci_shape_1232 512 <shard>
bun tests/models/plan-workflow/gen/families.ts corpus <plan>
bun tests/models/plan-workflow/gen/texts.ts write
MODELS_JAVA=1 bun tests/models/plan-workflow/gen/deadends.ts [--budget SECONDS]
```

The last command needs the Java-enabled tool settings and runs only in CI or a build Job.
`gen/families.ts plan ci_shape_1232 16 p6031 approved` still writes the named regression plan at the family bounds.
The committed shape check compares parent, sub-owner, needs, merges, attestation, added parts and each StepDef before writing.
The shapes' source remains `7fbb5e3a`.

## The plan form

`Plan` contains task/step maps.
`StepDef.pos` gives group order. Joined steps share that position and one pinned base.
`TaskDef.parent`, `sub`, `subAgent` and `added` preserve nested and reserved parts.
`Role` distinguishes Impl, Tester, Review and Other.
`Composition` supplies canonical issue metadata, source-scoped agents, reservations, scoped lifecycle budgets and structured requests.
Its `nextWork` map names each canonical issue's ordered continuation tasks. No root-list/child-map duplicate exists.
`Proposal` carries its owner, management fence, candidate Plan/presence, qualified refs, task dispositions, explicit legacy releases, defect withdrawals and `afterNotice`.
An omitted task is never itself a disposition.
`afterNotice` reserves a required owner-repair proposal for the named waiting role defects and their owner's notice.
`Composition.resumes` bounds agent resumes. `initialClosed` maps each earlier closed issue to its actual cause, `person` or `automatic`.

For an inline sub-owner task `t`, `childIssue` supplies a negative child-view identity unless an explicit child was supplied.
A part's `sourceIssue` is that canonical child, and `original` retains `(source issue, source block)`.
The mapping test `inlinePartCanonicalWorkflowMappingTest` applies the exact helpers to `nested`, `nestedRepair` and every `sim12` plan.
Two same-spelling blocks in different issues retain different original identities.
Aliases resolve before `composedPlan`, `repositoryContext` and `blockedEvents` build the complete candidate waits.
`workIssue` and `workRepository` assign each task and child view its canonical issue and effective repository.
Foreign revisions remain in `graph.revisions`. `repositoryMerges` preserves repository-local merge boundaries.

## State and actions

`WorkflowState.closed` is a set of canonical issues, and `generation` is keyed by issue.
`GraphState.closes` retains each issue's close history. `personMayClose` supplies bounded per-issue personal-close credits.
`RunRecord` preserves retired execution state under the original canonical task and its run ID.
Needs, parts, reports and captured holds retain run bindings. Done bindings remain fixed, while unfinished retired runs resolve to replacements.
`commissionedRefs` records the work instances a containing issue owes, without making another canonical owner.
`MergeRecord` retains the merging task/run, head, delivered commits, canonical work/run units, subjects and production-requiring issues.
Lifetime writes and historical authors remain separate from current sessions and per-execution capacity.
`Answer` retains the consumed request's kind, recipient, subject, fence, requested parent, task subset and command.
`requestOf`, `consumedRequests` and `answersTo` match a new refusal answer to that exact request, not an earlier similar answer.
`graph.interrupted` records `{unit, issue, merge}` causes. `graph.interruptNotices` also names the unit's current managing owner.
`graph.defectNotices` records `{defect, to}` receipts at the move that records each role-reported defect, with that issue's owner at recording time.
An old task-level `told` marker and an interruption notice cannot stand in for a different defect's receipt.
`interruptions` combines `deliveryRoutes`, `startWaits` and `mergeWaits` to find the units whose selected route or actual wait a personal close invalidated, the closed issue's own unmerged units among them, such as its own task or a sub-owner's task and its parts whose only route was that issue's merge; such a unit stays interrupted while no version gives it another route.
An already met or still-reachable readiness milestone stays usable. Parentage, or which issue owns a unit, alone is not an interruption.
Every `applyStep` runs `diagnose`, retains the exact current causes and adds any newly required managing-owner notices.
A labelled child's `handOver` changes containment, not its selected work or execution. It can follow either kind of ancestor close.
The recovery scenario uses a valid later selection. It adds integration work over finished original work without editing or silently rerunning it.
`closedOrInterrupted` is a Completion endpoint, not actual issue closure: an open issue reaches it holding an interrupted unit of its own or one it commissions at its current run, with every other close obligation met. `canClose` supplies no interruption exemptions to `closeEligible`.
`recoveredDefects` is witness-only event history: it records a defect that was waiting on its own actual interruption when a lawful R16 version repaired the route.
This history identifies the recovery event for `didOwnDefectRecovery`; it grants no execution permission or Completion exemption.
It is a finite `Set[int]`, initialized empty and preserved except at an accepted R16 route repair by that unit's owner.
Only `didOwnDefectRecovery` reads its membership. The update carries the old set forward or unions the qualifying defect IDs.
Whole-state preservation audits first replace this field by the constant empty set through `withoutRecoveryWitness`.
Thus no guard, exemption, close rule, Completion measure or property verdict depends on its value.
The field remains part of `wf::state` in every facade. With `WITNESS_FLAGS = false`, the family shards and standalone corpus facades keep it empty, so it creates no additional distinct states there.
`deep.qnt` and `sim_deep.qnt` set that flag true. Different histories can give otherwise equal states different subsets: at most \(2^D\) variants for a fixed projection with \(D\) eligible role-defect IDs.
No history-only action is added, and no measured state-count increase is claimed. The final batch measures the complete candidate.

| Action/helper | Actual effect | Root |
| --- | --- | --- |
| `startTask`, `acquire`, `doPass`, `doReportFailure`, `settle` | Existing steps, reports, returns and one agent at a time, using composed facts. | R6–R10, R24–R26 |
| `confirm`, `rejoin`, `tellAttested`, `takeHead` | Replay stale passes, reread rework, announce/adopt attested heads. | R7, R13, R24 |
| `lastDone`, `merge`, `refuseMerge`, `subReport` | Existing merge/retro and joined sub-owner reporting paths. `doMerge` alone creates required production looks. | R10–R13 |
| `ciReport`, `startFix`, `runFix`, `endFix`, `failFix`, `afterFix`, `ciNotice`, `rerunCi`, `returnByOwner` | Independent checks reserve one fix per check/head. The fix can itself fail. Returns are counted at settlement. | R7a |
| `stop`, `restart`, `proposeVersion`, `interruptVersion` | Owner actions and atomic candidate delivery/refusal. `ownerRepairReady` reserves a required repair until its noticed role defect exists and full selection validation succeeds. Required repairs cannot be consumed by `interruptVersion`. | R14, R16, R29 |
| `archive` | Records an abstract repository/tag/head/pushed tuple before cancellation. It refuses a conflicting tag. | R16 |
| `acknowledge`, `takeover`, `command` | Current holder/fence authorizes handover. Supported reparenting preserves execution. Stale commands receive refusal answers. | R30 |
| `claim`, `admit` | Assign original ready tasks or consume queued-start reservations without a second execution. | R28–R31 |
| `fileChild`, `readyChild`, `parkChild`, `invalidateChild` | Capture task-specific child boundaries, release parked holds without removing verification, and invalidate dependent readiness. | R31, Design |
| `checkEvidence`, `productionEvidence`, `remind` | Consume authoritative outcomes, invalidate agreed passes, reopen only scoped ended looks, and notify the relevant issue. Reopening fabricates no production pass. | R22 |
| `manualClose(i)`, `diagnose`, `interruptions` | Record the person's close without creating a pass. Diagnose only invalid selected delivery routes and unresolved waits, the closed issue's own unmerged units included, retain the interrupted work and notify each unit's managing owner. | R22, R28 |
| `loseSession`, `canonicalize` | Replace a lost current session with notice, or preserve represented execution across an abstract cutover. | R6, R20, R31 |
| `resumeAgents(i)` | Spend one resume credit without changing execution, selection or delivery routes. A resume does not repair an interruption. | R6, R17 |
| `handOver(i)` | Detach a labelled child of a personally or automatically closed tree while preserving selection, execution and evidence. Recompute its interruption causes without treating detachment as delivery. | R30, Design |
| `requestNewWork(r)`, `ordinaryRun`, `nextChange(i)`, `endNextChange(i)`, `close(i)` | Route a structured target request, distinguish actual merged work from an ordinary new run, preserve run history and scope continuation/closure to its canonical issue. | R22, R28, Design |

## The approved text

`plan_form.isV40`, `workflow.v40` and `v40Rule` are retained helper names.
The approved target is root v50. These retained helper names do not select a second production text.
The `v-`, `v2-`, `v3-` and `v4-` rule prefixes retain historical rule identity, not runtime variants.
The three main modules and generated facades bind only `approved`.
The detailed v40 return/replay/fix explanations remain below as source history.

### Later versions and wait-cycle refusals

`canProposeVersion` offers bounded pending proposals while workflow work exists and applies `ownerRepairReady` to required noticed-defect repairs.
`versionShape` retains the one-extra-task slot bound and fixed StepDefs.
`changedTasks` includes step membership/definition changes, not just TaskDef changes.
`versionRefusals` checks editability, current management authority, retained references, declarations, done-target attesters and the complete candidate's composition.
Selection computes its execution Plan through `executionPlan`, retaining transferred original work.
A refused/interrupted candidate activates none of its plan changes.
`composedWaits` also audits the unchanged execution and graph after refusal or interruption.
For `afterNotice != Set()`, each named waiting role defect must have its notice, current owner and same-issue original repair task.
The repair must be newly selected work, not a reserved next-generation task, and `versionRefusals` must be empty.
Before those conditions hold, neither delivery nor interrupted delivery can consume that required version.
Acceptance marks the cause taken but leaves the added task owed through its ordinary steps, attestation, CI and actual merge.
The 46-state finding below concerns another cause in the same bounded fixture, not proof that this owner operation is absent.

`doProposeVersion` commits selected facts, presence, original-work transfer bindings and explicit removed-task dispositions together.
`extendFacts`, the immutable `slots` universe and retained runtime maps keep metadata and writes for dormant or removed work.
`versionStoppedRemovalTest` now refuses unretained stopped implementation work.
It is no longer an approved-text loss test.

### Lost work after a version removes a stopped task

The complete original plan, 23-state trace, monitor correction, guarded 24-state probes and whole-module v40 TLC results are retained below.
The v44 control remains a different method from those measured runs.
`faults_v44_test.qnt::dispositionGuardOffRetainedDomainTest` drops only `disposition-required`.
It accepts removal without a disposition, retains writes/head for removed step 2, closes and requires `noLostWork` to break.
`v44_test.qnt::removedAuditFilterControlTest` also filters removed steps out of the Work audit through `control-filter-removed`.
The same loss then remains unseen, demonstrating the monitor defect that the real audit must not repeat.
This monitor-filter control is not an approved runtime or an exhaustive result.

`retainedCancellation` requires reason, matching repository, exact task head and an existing pushed archival tag covering that head.
`validTransfer` requires an accessible known destination with a manager and a different binding.
It changes the original task's binding, not the destination's management reservation.
A valid cancellation counts as explicit accounting, not merged delivery and never a check pass.
`dispositionRetained` separately observes archive/disposition immutability.
Actual remote tags, credentials, namespace and branch-deletion survival are [v-work-disposition], not claims about commit sets.

## Properties

The candidate exports 34 properties (29 holds and five formerly violate properties); every ordinary hold must name all of them. The configured source and the Bazel targets are not measured hold results and prove no runtime result.
The historical `hold`/`violate` labels below belong to old generator catalogs and measured revisions only.
`broken` reads effects and accumulates violations. Current-state properties inspect available actions and terminal states.
An independent monitor is not a completed check run.
A property with no reached composition case establishes no composition behavior.

| Property | Actual monitor or predicate |
| --- | --- |
| `attestedDone` | Newly Done implementation work requires `certificateRun` for its exact task/run, including current revisions and an independent covering pass. The owner-only experiment is exempt. |
| `lastStepPass` | On each newly Done transition, every member of the final declared group must be Reported, have a successful own report and have read a superset of the current task head and graph revisions (`readHead`). Step-free tasks owe no report, but declared steps of a sub-owner are not exempt. The audit uses structural group facts and recorded reports, not admission, `lastAtHead`, `finishChecks` or `rule`; it latches through the existing `viol` set. Earlier groups, incomplete/interrupted tasks and already Done/retired runs are not re-audited, and reporter identity need not match the current manager. |
| `attestedMerge` | Every newly merged implementation commit is audited against `certificateRun` for its retained task/run provenance. |
| `attestedMergeOnFixtures` | The preceding audit only on `Setup.twins` naming it. |
| `noOwnPass` | Each newly recorded Pass is compared with actual historical commit authors of implementation behavior outside main at the read. |
| `oneStepPerAgent` | `distinctAgents` counts actual active steps plus running fixes and their occupied sessions. |
| `onlyAllowedStarts` | New Ready/acquired steps are audited against current task/group/earlier reports and fix state. Also observes bad declarations and newly added attesters of Done tasks. |
| `onlyAllowedStartsOnFixtures` | The preceding audit only on the named twins. |
| `startOrder` | Every Wait-to-Run transition is compared with `mayStart`: present work, running parent, needs, reservation and captured boundary. |
| `mergeOrder` | Audits repository-local `mergesItself`, declared merge-input run milestones, exact new-main work and allowed input provenance. |
| `doneStays` | Retired Done runs and RunRecords remain immutable. Only the explicit closed-unmerged request boundary may start another execution of the same canonical task. |
| `noLostWork` | Lifetime writes cannot decrease. Each close audits implementation writers, including removed tasks and closed issues. A retained head of a task not removed is not lost under a person's close while it waits for a real merge, replacement or R16 disposition; it remains in the audit. Automatic close over unaccounted work, removal without disposition and erased retained work still break the property. |
| `oneFixPerHead` | Audits per-check fix reservations and delivery of a second failing check to an open fix. A changed head resets reservations. |
| `fixAlone` | Any write outside endFix or failFix while that task's fix runs records a violation. |
| `oneRetroPerMerge` | Audits per-execution merge/retro counts, phase preservation on defect reports and the current last implementer's retro agent. |
| `oneRetroPerMergeOnFixtures` | The same audit on the named twins. |
| `closeOnlyWhenDone` | Audits each automatic issue close against commissioned run milestones, current CI, included checks/looks, waiting causes and undelivered personal requests. Personal close fabricates no pass and is separate from automatic completion. |
| `completion` | `closedOrInterrupted`, a stopped-and-told open task, or substantive enabled work. Only a role defect of the exact execution held by an actual interruption shares the unit's exception. Other causes, tasks and executions remain owed; valid-route recovery restores the defect obligation. Real closure still receives no exemption. Fixture fifteen reaches the restored obligation and actual endpoint through `didOwnDefectRecovery`; `didDefectNotice` identifies its separate owner receipt. |
| `completionOnFixtures` | The same predicate on the named twins. |
| `noSilentStuck` | All participating issues are closed, substantive work is enabled, or a notice exists and every actual interruption has its exact managing-owner/unit/closed-issue/merge notice. A generic notice alone cannot cover an untold interrupted unit. |
| `restartable` | Before reduction chooses actions, each present stopped task of an open issue has a restart among otherMoves while a version budget remains. |
| `measureDecreases` | Each transition lowers the stored lexicographic list. The list includes new graph budgets, requests, child/evidence work and production work. Any nondecrease records `measure`. |
| `versionEditable` | An accepted changed version's actual task/ref edits were Wait or Stopped before acceptance. |
| `versionOwned` | Actual accepted changed/removed/added tasks belong to the proposing current authority. It does not call versionRefusals. |
| `versionReferences` | The actual accepted execution definition retains named needs/attestation targets/parents and present parents. |
| `identity` | Audits canonical executor multiplicity, origins/authors, source-scoped keys, reservations, alias/view uniqueness, commit run provenance and session-loss notices. |
| `composedWaits` | Reads accepted `badComposition`, overbroad starts, repository-foreign local commits and exact refusal/interruption preservation after delivery bookkeeping is excluded. |
| `handoverAndClaims` | Audits current holder/fence acknowledgement, supported containment, stale commands/plans, access refusals, owner-key binding and unchanged execution. Claims preserve selection, management and agreed checks. |
| `childWaitsAndReadiness` | Audits captured default boundaries, legal hold removal, selected sub-workflow reports, current owner passes and absence of unrelated waits. Newly starting child/continuation consumers wait for their work milestone; a later continuation does not retroactively rebind an already consumed Done input. |
| `dispositionRetained` | Every prior archive remains in the archive set. Every recorded disposition remains present and equal. It does not prove actual Git reachability. |
| `returnAccounting` | Audits task returns/review rounds, per-issue generations and threshold effects. It independently checks deferred review reports survive a fix barrier and count when the shared return occurs. General expected returns still use approved outcome helpers. |
| `verificationLifecycle` | Audits agreed scope, actual merge provenance, scoped look creation/reopening, failed evidence, close histories/credits, structured requests, canonical issue continuations and named cause lifecycles. |
| `externalInterruption` | `interruptionBroken` compares stored diagnosis with actual route/wait interruptions, audits managing-owner notices, rejects automatic closure of interrupted work, and checks resume preservation. Its independent defect-scope audit derives task/run/commissioned-reference eligibility rather than trusting the faultable exemption helper or notice history. |
| `defectNotice` | `defectNoticeBroken` requires each newly recorded role-reported defect's own receipt to the issue's owner in that move, and a receipt for every such defect still waiting. It is independent of Completion and `noSilentStuck`; interruption notices and reusable task-level markers do not satisfy it. `didDefectNotice` reaches its receipt case independently; fixture fifteen also reaches that receipt and the lawful recovery endpoint named by `didOwnDefectRecovery`. |

The four twins retain their existing Setup.twins scope.
A no-twin setup does not exercise a twin merely because the facade exports it.
The original measure argument and measured reduction controls are retained in the source history below.
The finite bounded model is not a proof for arbitrary plan size.

### Approved own-defect scope and legal run changes

Spec v40's R2 and Verification v36 distinguish the following cases.
All existing fixture-thirteen tests are reused, not copied: `unaffectedDefectBesideInterruptedTaskRemainsACompletionFindingTest`, `requiredOwnerRepairWaitsForItsNoticedCauseTest`, `noticedOwnerAddsOriginalRepairWithoutResumingInterruptedTaskTest` and `noticedDefectWithoutOwnerRepairFaultTest`.

| Fixture | Exact source and inputs | Required observation; no new passing run is claimed here |
| --- | --- | --- |
| Thirteen, restricted | Existing `INTERRUPTED_DEFECT_CASE`, no later version, task 6's unaffected role defect beside interrupted task 5. | Existing diagnostic still expects `not(completion)`. |
| Thirteen, legal repair | Existing `composition-interruption-defect`, one defect, one owner-9 version, one extra original slot. | The noticed owner adds original task 8, which stays owed after withdrawal and merges only its own work; task 5 stays interrupted and issue 3 stays open. |
| Fourteen | The same `composition-interruption-defect` setup, but the role report names interrupted task 0/run 0, owned by issue 1's manager 7. One defect, one owner-9 version, at most one extra slot, zero resume credit, no request. | `currentInterruptedViewRoleDefectWithinCompletionTest` and `currentInterruptedPartRoleDefectWithinCompletionTest` expect Completion with the report still waiting, both notices present, no real close and no next change. |
| Fifteen | `composition-interruption-defect-route`, one defect, one owner-7 version, one extra R16 integration slot. | `repairedRouteRestoresRoleDefectObligationUntilRealRepairTest` keeps the report unchanged when the route becomes valid, then performs its actual repair and automatic close. `didOwnDefectRecovery` independently reaches that endpoint. |
| Sixteen | `composition-interruption-own-defect`, fixture fourteen with exactly one resume credit; no other workflow input changes. | `resumeFixtureChangesOnlyRecordedCreditTest` compares the entire Setup after normalizing only its display name and resume credit. `invalidRouteResumeKeepsOwnDefectExecutionTest` checks the unchanged held run, work, report and classification. No resume is claimed on fixture fourteen. |

At this candidate's own source lines, `workflow.qnt:2809` is `ordinaryRun`, the canonical run increment.
Its normal caller is `requestNewWork` at `workflow.qnt:2833`; `canRequestNewWork` at `workflow.qnt:2792-2794` requires a configured request and a closed target issue.
`handOver` calls it at `workflow.qnt:2783` only under the planted `handover-selection` fault.
Fixtures fourteen and fifteen have no request; fixture sixteen adds only a resume, and resume changes no run.
R16 restart does not increment the canonical run, and the ordinary next change starts a distinct reserved task only after that issue's own work is Done.
Thus no legal run-changing action of these fixtures changes the held task's run while its interruption stands.
Run-only widening is an **equivalent mutant at these bounds**, not a detected fault.
The old `runId + 1` snapshot test is a predicate unit test only and supplies no legal-bound mutation evidence.

| Approved clause | Actions and independent predicate | Control or witness |
| --- | --- | --- |
| Only the interrupted unit, task and held execution share Completion's exception. | `interruptions`, commissioned run bindings, `completionDefectExempt`, independent `defectExemptionBroken`. | Actual wrong-task report on task 6; `otherTaskDefectExcludedFaultTest`. The fault retains the run comparison. |
| The exception lasts only while the route is actually invalid. | R16 `doProposeVersion`; the actual interruption predicate ends the exception without deleting or withdrawing the report. | `repairedRouteRestoresRoleDefectObligationUntilRealRepairTest`; `repairedRouteKeepsDefectExcludedFaultTest`. |
| Resume preserves the held execution and classification; no copied classification bit. | `resumeAgents`, actual route/wait predicate, unchanged task/run/report records. | Fixture sixteen's resume regression; `cachedExemptionClearedByResumeFaultTest`. |
| Interruption and defect notices are separate obligations. | Exact interruption notice in `noSilentStuck`; per-defect owner receipt in `defectNoticeBroken`. | `ownDefectStillNeedsInterruptionNoticeControlTest`; `ownDefectNoticeCannotUseInterruptionNoticeFaultTest`. |
| Cancellation, removal, resume and report withdrawal create no repair pass. | Existing disposition validation and retained-work audit; accepted repair work remains an ordinary obligation. | Reused disposition tests and owner-9 repair positive; fixture fifteen stays short of its endpoint until the actual correction merges. |
| Real close has no interruption or defect exemption. | Normal `canClose(..., Set())` behavior at `workflow.qnt:3013-3014`; unchanged `closeOnlyWhenDone`. | `realCloseReceivesCompletionExemptionFaultTest` closes over the waiting report and must break Retro and close. |
| Role defects are noticed in their recording move, interrupted or not. | `applyStep` at `workflow.qnt:4044` records a unique defect/owner receipt; `defectNoticeBroken` at `workflow.qnt:3814` independently audits it. | `roleDefectNoticeHasIndependentPositiveWitnessTest`, `didDefectNotice`, and the isolated missing-defect-notice fault with interruption notices kept. |

The seven required throwaway-branch controls are: reused `action-owner-defect`; actual wrong-task widening; stale exclusion after recovery; copied classification cleared by resume on sixteen; removed interruption notice on fourteen; removed defect notice on fourteen; and an exemption passed to real closure on fourteen.
The wrong-task control must fail the restricted diagnostic's original `not(completion)` expectation, beside the independent scope-audit failure.
The stale and copied-flag controls must fail the corresponding positive obligation/classification assertion.
Neither an error nor a fabricated other-run state counts as killing a legal-bound mutant.
The delivery's control modules give those exact failing assertions, while `faults_v44_test.qnt` supplies the property-breaking fault tests.


### Composition properties and reached cases

The following are source paths that reach the conditions, not final-head run verdicts.
Local observations are listed under Results and apply only to their identified sources.

| Property | Fixed-action cases and witnesses | Fast sampled methods | Post-merge methods |
| --- | --- | --- | --- |
| `identity` | `queuedParentAndChildViewOneExecutionTest`, `lostSessionPreservesCommitAuthorTest`, `qualifiedAttesterAndSourceScopedKeysTest`, `inlinePartCanonicalWorkflowMappingTest`. Witnesses `didCanonicalAdmission`, `didCanonicalPart`, `didSessionReplacement`. | Whole `plan_workflow` includes composition-views/session-loss/nested fixtures. Named `composition-views` is isolated separately. | `deep.qnt` includes those exact fixtures. `sim_deep` includes them and three-level inline parts in `sim12`. A witness trace must identify the actual input. |
| `composedWaits` | `qualifiedAcyclicNeedsTest`, `composedCycleRefusedAtomicallyTest`, `missingAndInaccessibleNeedsRefusedAtomicallyTest`, `aliasResolutionAndNonExecutableTest`, `interruptedCompositionActivatesNothingTest`. Witnesses `didQualifiedNeed`, `didCompositionRefused`. | Whole `plan_workflow`, plus named composition-needs/cycle/missing simulators. | Same fixtures in deep TLC and deep sampler. No completed v44 exhaustive result recorded. |
| `handoverAndClaims` | `acknowledgedHandoverPreservesExecutionTest`, `originalSubsetAndCompetingClaimTest`, `currentManagerCanChangeWaitingPartTest`, `releaseAndCanonicalizationPreserveLiveWorkerTest`, `originalCompositeSubsetKeepsSourceWorkTest`. Witnesses `didHandover`, `didSubsetClaim`, `didCanonicalize`. | Whole sampler, plus named composition-handover/subset simulators. | Exact fixtures in deep setups and deep sampler. Plain inline nesting alone does not reach handover/claim actions. |
| `childWaitsAndReadiness` | `defaultChildBoundaryAndLaterIndependentTaskTest`, `childReadinessIsNotVerificationTest`, `legacyWaitKeepsOnlyHeldTaskTest`, `unclaimedChildIsPlannedBeforeExecutionTest`, `explicitOwnerPlanHasNoGuessedChildWaitTest`, `joinedSubjectNeedsCurrentOwnerPassTest`. Witnesses `didChildBoundary`, `didReadyBeforeVerification`, `didLegacyScoped`. | Whole sampler, plus named default-child/readiness/legacy simulators. | Deep setups at own bounds, and same named inputs in deep sampler. |
| `dispositionRetained` | `cancellationRetainsRemovedWritesTest`, `laterArchiveKeepsEarlierTagTest`, plus `archivalTagsImmutableFaultTest`. Witnesses `didCancellation`, `didTransfer`. | Whole sampler, plus disposition-cancel/invalid/check matrix inputs. The dedicated transfer/retagging cases remain distinct. | Deep setups include the existing named disposition fixtures. A one-archive cancellation case alone cannot prove preservation across a second archive. |
| Changed Work and close | `cancellationWaitsForAgreedCheckTest`, `childVerificationHoldsCloseTest`, `manualCloseKeepsMissingChecksTest`, `actualMergeOpensProductionLookTest`, `cancellingChildViewKeepsAgreedVerificationTest`, `transferPreservesOriginalExecutionTest`, guard-off and monitor-filter controls. | Whole sampler and named disposition/check/readiness cases, with their own budgets. | Same setup universe in deep, but exhaustive evidence requires completed TLC. |
| `externalInterruption` | `interruptedChildStandsUntilItsOwnerSelectsARouteTest`, `interruptionScopedToInvalidRoutesAndWaitsTest`, `reachableUnmetMilestoneDoesNotInterruptTest`, `interruptionTellsCurrentManagingOwnerTest`, `finishedProducerWithUnreachableOpenCarrierIsInterruptedTest`. Witness `didInterruptionRecovery`. | Whole `plan_workflow`, plus isolated interruption, interruption-scope and labelled-handover facades. | The same fixtures in deep setups and the deep sampler. No completed full-batch or exhaustive result is recorded for this source. |
| Noticed-owner defect repair | `requiredOwnerRepairWaitsForItsNoticedCauseTest`, `noticedOwnerAddsOriginalRepairWithoutResumingInterruptedTaskTest`, `noticedDefectWithoutOwnerRepairFaultTest`. | `composition-interruption-defect` participates through the whole-model fixture draw, not a generated fixture facade. | Included in deep setups and the deep sampler. The alternate-cause candidate has a measured Completion break at its own source/bounds. |
| Own-defect scope and resume | Fixture fourteen's two actual role-report cases; fixture sixteen's exact-input and resume tests. | Both setups are in `FIXTURES`; fixture sixteen has its explicitly recorded one-credit input, never attributed to the measured no-credit fixture. | Same setups in deep and the sampler; source-level tests do not substitute for completed runs. |
| Own-owner route recovery and Defect notice | Fixture fifteen's complete legal repair; independent `didOwnDefectRecovery` and `didDefectNotice` witnesses. | Fixed-action tests plus independent witness-negation calls with the existing same-invariant fallback. | Final candidate evidence remains pending. |

The family, its 512 shards and standalone corpus facades establish none of the composition cases in this table.
Their composition properties can hold vacuously.
The `sim12` inline mapping is real canonicalization of its unchanged parts, not new foreign-reference/adoption inputs.

### Additional domain fixture paths

These are source cases, not observed verdicts.
The earlier sixteen named domain setups and extended `session-loss` setup remain. The correction adds the source paths listed next.
All remain in `FIXTURES`, so whole fast/deep modules include them at their own bounds.
The fifteen generated fixture facades, run by 32 fixture targets, do not isolate every setup in `FIXTURES`.
Of the first table below, the rows `new-work-request`, `defect-returned`, `defect-withdrawn`, `composition-approval`, `composition-reparent`, `composition-legacy-replace`, `composition-park`, `composition-invalidate` and the existing `session-loss` name tests of `v44_continuation_test.qnt`, and the others tests of `v44_test.qnt`.

| Setup | Positive test in `v44_test.qnt` or `v44_continuation_test.qnt` | Monitor / fault |
| --- | --- | --- |
| `session-resubstitute` | `lostSessionReviewGetsIndependentAgentTest` | completion / resubstitute-current |
| `ci-two-checks` | `twoChecksFixedByOneCommitTest`, `noCommitRerunKeepsChecksApartTest`, `ownerReturnBesideUntoldFailureTest` | oneFixPerHead, measureDecreases / fix-delivers |
| `fix-failure` | `failedFixReturnsToNamedStepTest`, `failedPushedFixDrainedStopsTest`, `failedPushedFixAfterGroupStopsTest`, `failedFixNoCommitDrainedStopsTest`, `drainedFixGoingOnNeedsCommonHeadTest` | returnAccounting / fix-failure |
| `returns-counted` | `joinedReturnCountsOnceTest` | returnAccounting / return-counts, returns-never-stop |
| `evidence-lifecycle` | `failedCheckAfterMergeRunsNextChangeTest`, `nextChangeEndsWhenItsCauseIsGoneTest`, `invalidatedPassHoldsCloseTest`, `failedProductionLookStartsNextChangeTest`, `failedResultAfterCloseTellsControllerTest` | verificationLifecycle / check-failure-next, evidence-invalidates, production-look, post-close-notifies, next-change-work, next-change-done |
| `new-work-request` | `newWorkRequestRunsOneNextChangeTest` | verificationLifecycle / next-change-work |
| `defect-returned` | `mergerReturnCarriesDefectTest`, `retroFindingOfOpenIssueStartsNextChangeTest`, `retroFindingsAfterCloseTellControllerTest` | verificationLifecycle / defect-exclusive |
| `defect-withdrawn` | `selectedTaskTakesWaitingDefectTest` | verificationLifecycle / no dedicated withdrawal fault |
| `composition-approval` | `pendingApprovalAndDeniedAccessHoldTest` | startOrder, handoverAndClaims / source-approval, execution-access |
| `composition-reparent` | `supportedReparentIncludesWorkflowTest`, `unsupportedParentRefusedTest` | handoverAndClaims / reparent-supported |
| `composition-handover-chain` | `earlierHolderAckDoesNotAuthorizeTest`, `currentHolderAckAuthorizesNextHandoverTest`, `returningHolderOldAckDoesNotAuthorizeTest`, `staleCommandAndPlanActOnNothingTest`, `currentManagerCommandActsTest` | handoverAndClaims / ack-current, management-fence |
| `composition-owner-key` | `ownerKeyedStepRunsByCurrentOwnerTest` | handoverAndClaims / owner-key-current |
| `composition-hold-cycle` | `holdCycleRegistrationRefusedTest`, `holdCycleVersionRefusedAtomicallyTest` | composedWaits / composition-holds |
| `composition-legacy-replace` | `explicitSelectionReplacesLegacyWaitTest`, `missingLegacyReplacementRefusedTest` | childWaitsAndReadiness / legacy-explicit-replace |
| `composition-park` | `parkedChildReleasesHoldKeepsCheckTest` | verificationLifecycle / park-keeps-verification |
| `composition-invalidate` | `invalidatedChildHoldsOnlyItsConsumerTest` | childWaitsAndReadiness / invalidation-scoped |
| Existing `session-loss` | `retroByLastImplementersCurrentAgentTest` | oneRetroPerMerge / retro-agent |

The shared workflow exports 34 properties and 43 witness predicates; the tables name source cases, not passing outcomes.
Every test of the second table is in `v44_continuation_test.qnt` but `laterCheckResultReopensProductionLookTest` and `unrelatedCheckCannotReopenProductionLookTest`, which are in `v44_test.qnt`.

| Setup or variant | Positive regression in `v44_continuation_test.qnt` or `v44_test.qnt` | Fault or audit |
| --- | --- | --- |
| `session-zero-review` | `stepZeroReviewAfterLostAuthorTest` | resubstitute-disjoint |
| `deferred-review` | `externalJoinedReviewDeferredToFixCountsTest` | deferred-review |
| `selected-reparent` | `selectedWorkflowReparentKeepsContinuingWorkerTest` | reparent-supported, handover-preserves |
| `legacy-part-replace` | `explicitPartReplacesLegacyWaitTest`, `explicitEmptyDependenciesReplaceLegacyWaitTest`, `missingLegacyReplacementRefusedTest` | legacy-part-specific |
| `issue-continuation` | `childCheckContinuesCanonicalIssueBesideParentTest`, `closedChildFailureNotifiesWithoutReopenTest` | cause-issue, issue-continuation |
| `request-cancel` | `cancelledPersonRequestRequeuesSameObligationTest`, `personClosesCancelledRequestWithoutPassTest` | request-obligation, request-requeue |
| `controller-cancel` | `controllerCanWithdrawCancelledRequestTest` | requestBroken, defectsBroken |
| `ordinary-root` | `closedUnmergedRootKeepsCanonicalRunHistoryTest` | run-history |
| `ordinary-child` | `mergedSiblingDoesNotClassifyUnmergedChildTest`, `closedChildInterruptsTheUnitsItsParentWaitsOnTest`, `closedChildInterruptionStandsAfterItsParentClosesTest` | request-classification; completion, externalInterruption |
| `detached-child` | `departedTreeChildRunsDetachedFromClosedRootTest` | request-routing, issue-close-scope |
| `request-empty-selected` | `selectedEmptyPlanRequestStartsNoDefaultTest`, `emptySelectedRequestUsesAuthoritativeOwnerPlanTest`, `personEndsEmptySelectedRequestWithoutPassTest` | request-obligation |
| `request-absent-plan` | `absentPlanRequestSelectsOriginalDefaultWorkTest` | request classification and ordinary-run audit |
| Scoped production variants | `laterCheckResultReopensProductionLookTest`, `childOnlyProductionLookReopensOnChildCheckTest`, `unrelatedCheckCannotReopenProductionLookTest` | production-reopen |
| Repository variants | `twoRepoChildMergesOwnCommitsForeignStartsAtReadinessTest`, `twoRepoParentClosesAfterChildMergeAndChecksTest` | repository-subjects, mergeOrder |
| Run-bound references | `consumedParentWaitAndNextChangeIgnoreChildRerunTest`, `unfinishedChildReplacedHoldsConsumerAndParentCloseTest`, `lateRunZeroReportRecordsDefectWithoutResettingRunOneTest` | commissionedRefs, RunRecord, reportRun |
| Personal-only progress | `manualCloseOnlyReportedByCompletionControlTest` | completion deliberately reports no substantive progress |
| Per-execution writes | `ordinaryRunRestoresWriteBudgetAndSeparatesCommitIdsTest` | writesInRun, commitAt, run-history |
| Historical merge subjects | `parentMergeHistorySurvivesChildDetachmentTest` | retained MergeRecord provenance |
| `composition-interruption` | `interruptedChildStandsUntilItsOwnerSelectsARouteTest`, `interruptionTellsCurrentManagingOwnerTest` | externalInterruption, noSilentStuck, noLostWork / interruption-notice, interruption-stands, interruption-open |
| `composition-interruption-scope` | `interruptionScopedToInvalidRoutesAndWaitsTest`, `reachableUnmetMilestoneDoesNotInterruptTest` | externalInterruption / interruption-scope |
| `composition-labelled-handover` | `labelledChildHandoverKeepsItsSelectionTest`, `labelledChildOfAutomaticallyClosedTreeIsHandedOverTest`, `historicalPersonalCloseRetainsItsInterruptionCauseTest`, `historicalNonpersonalCloseIsNotAPersonalInterruptionTest` | handoverAndClaims / handover-selection |
| `composition-interruption-defect` | `requiredOwnerRepairWaitsForItsNoticedCauseTest`, `noticedOwnerAddsOriginalRepairWithoutResumingInterruptedTaskTest` | completion / action-owner-defect. One defect and one version, with one extra original task slot. Not a generated facade. |
| `composition-interruption-defect-route` | `repairedRouteRestoresRoleDefectObligationUntilRealRepairTest` | Owner-7 route repair; report becomes owed and reaches the actual endpoint; stale-exemption control. |
| `composition-interruption-own-defect` | `resumeFixtureChangesOnlyRecordedCreditTest`, `invalidRouteResumeKeepsOwnDefectExecutionTest` | Fixture sixteen only: one resume credit; copied-flag control. |

## Witnesses

Every witness is a state predicate. Its CI call requires a violation of its negation.
Fixed-action tests inspect the same predicates, but do not replace independent witness reachability calls.
A typecheck does not reach a witness.

| Child requirement | Witnesses | Source run |
| --- | --- | --- |
| Child spec R3 — an interrupted unit's own defect becomes owed after lawful owner recovery and reaches Completion's endpoint through model actions. | `didOwnDefectRecovery` and `didDefectNotice`. | Fixture fifteen, `composition-interruption-defect-route`, in `repairedRouteRestoresRoleDefectObligationUntilRealRepairTest`. Independent witness calls must also reach both predicates; this source row is not a run result. |

| Witness | The case it reaches | For the properties |
| --- | --- | --- |
| `didMerge` | a task merged; `workflow_test.qnt::didMergeTest` reuses `independentMerged` to reach a successful declared final report and Done | `mergeOrder`, `attestedMerge`, `lastStepPass` |
| `didRetro` | a merger and its retro started | `oneRetroPerMerge` |
| `didMergeRefused` | GitHub refused a merge and the task returned | `oneRetroPerMerge`, `doneStays` |
| `didClose` | root issue 0 closed during this run, not merely in the input history | `closeOnlyWhenDone`, `noLostWork`, `completion`, `attestedDone` |
| `didReturnAfterAttestation` | a failed attestation returned its task | `attestedDone`, `onlyAllowedStarts` |
| `didJoinedReturn` | a group of several steps returned once after every report | `onlyAllowedStarts` |
| `didNoticeFailed` | Legion told a started task's agent that a task it needs failed its attestation | `attestedMerge` |
| `didEarlyStart` | a task started before a task it needs was attested | `startOrder`, `attestedMerge` |
| `didTakeHead` | an agent took an attested head it was told | `attestedMerge`, `measureDecreases` |
| `didStalePass` | a later write made a pass stale | `attestedDone`, `completion` |
| `didConfirm` | a stale pass ran again (`confirm`) | `completion`, `measureDecreases` |
| `didSubstitute` | a fresh agent took an attesting step whose agent wrote part of the change (`proposedAgent`) | `noOwnPass` |
| `didAgentWait` | a ready step waited while its agent did another step | `oneStepPerAgent` |
| `didFix` | a fix pushed a commit | `fixAlone`, `oneFixPerHead`, `noLostWork` |
| `didFixNoCommit` | a fix ended with no commit | `oneFixPerHead` |
| `didSubReport` | a sub-owner reported its task passed | `attestedDone`, `startOrder` |
| `didAddPart` | a sub-owner added a part after a return | `startOrder`, `completion` |
| `didStopNoReturn` | a failed step had nowhere to return and its owner was told | `completion`, `noSilentStuck` |
| `didStopAndRestart` | the owner stopped a task and a later version started it again | `restartable` |
| `didVersion` | the model accepted a later version with a nonempty plan change | `versionEditable`, `versionOwned`, `versionReferences` |
| `didRestartedDone` | a restarted task reached done | `restartable`, `completion` |
| `didDefect` | a defect waited after the last step | `closeOnlyWhenDone` |
| `didDefectNotice` | A role defect has its own owner receipt, not an interruption notice or an earlier generic marker. | `defectNotice` |
| `didNextChange` | the next change took a waiting defect | `closeOnlyWhenDone` |
| `didLateDefect` | a done task's later failure became a defect (`doReportFailure`) | `doneStays` |
| `didCancellation` | Root issue 0 closed automatically with a retained cancellation. | `noLostWork`, `closeOnlyWhenDone`, `dispositionRetained` |
| `didDispositionRefused` | Some version-refused notice with written work still unaccounted. | `noLostWork` |
| `didQualifiedNeed` | A task with an accepted qualified reference has started. | `composedWaits`, `startOrder` |
| `didCompositionRefused` | Qualified refusal endpoints were recorded. | `composedWaits` |
| `didHandover` | A management fence is greater than zero. | `handoverAndClaims` |
| `didSubsetClaim` | A granted original task reached Done. composition-subset and composition-composite-subset run every interleaving, since a claim takes only a waiting task and a reduced run starts each task before any claim. | `handoverAndClaims` |
| `didCanonicalAdmission` | A queued start was fenced and one reserved task is running. | `identity` |
| `didChildBoundary` | A captured task boundary is blocked by unready child work. | `childWaitsAndReadiness` |
| `didReadyBeforeVerification` | Child work is ready, a child check lacks a pass, and its consumer started. | `childWaitsAndReadiness`, `closeOnlyWhenDone` |
| `didLegacyScoped` | A task not named by the input legacy holds has started. | `childWaitsAndReadiness` |
| `didCanonicalPart` | A started part has the canonical source child identity. | `identity` |
| `didManualClose` | Root issue 0 closed explicitly by a person. | `closeOnlyWhenDone` |
| `didSessionReplacement` | The bounded lost-session budget was spent. | `identity` |
| `didCanonicalize` | The bounded cutover budget was spent. | `handoverAndClaims` |
| `didOwnerOnly` | Root issue 0 is closed in the owner-only experiment. | `attestedDone`, `closeOnlyWhenDone` |
| `didTransfer` | An original present task has the accepted destination binding. | `identity`, `noLostWork`, `dispositionRetained` |
| `didInterruptionRecovery` | An accepted later version removes a noticed interruption from an original unit while that unit remains present and open. It need not have completed the added integration work yet. | `externalInterruption`, `completion` |
| `didOwnDefectRecovery` | A role defect waited on its own interruption when a lawful R16 version repaired the route, then its bound repair really merged and its issue closed automatically. Witness-only history is never used to grant the exception. Its call runs 50 steps, since a run that reaches it takes more than 30. | `completion`, `externalInterruption`, `defectNotice` |

`didDispositionRefused` is not unique to archival failure: it also needs written unaccounted work and any version-refused notice.
`didHandover` observes a raised management fence, not every preservation field.
`didCanonicalPart` reaches original part identity without proving a foreign-reference claim.
`didSubstitute` sees any nonnegative substitution, including session replacement. The dedicated old substitution test identifies the independent-attester case.
Flags behind `WITNESS_FLAGS` still do not control guards or property verdicts.

## Rules and planted faults

`gen/faults.ts` is executable TypeScript, not a list inferred from comments.
Each entry states its exact DROP name, root citation, rule, primary fixture and either a breaking property or `why`.
The current catalog has 135 rules, seven refusal faults and four action faults: 146 planted faults.
Of these, 130 name a breaking property and 16 give a `why`; three of the latter have fixed-action behavior tests.
`gen/faults.test.ts` reads workflow declarations and the fixed-action test imports/assertions.
It compares rule/refusal/action names, fixtures, property names and actual test coverage.
No new program checks the prose clause map.
The existing `refuse-steps-and-owner` fault also breaks `lastStepPass` on `REFUSED_EXAMPLES`' unchanged `steps-and-owner` setup in `workflow_test.qnt::ignoredDeclaredTesterTest`.
Its primary `owner-and-implementation`/`completionOnFixtures` mapping and all existing fault tests remain unchanged.

The table below retains every catalog rule and its single-fault explanation.
The earlier source archive records 67 fault cases, and the later catalog-migration run records 69. Neither count is a result for this source.
Their positive counterparts use `v44_test.qnt` and `v44_continuation_test.qnt` and the real shared workflow through `v44_cases.qnt`.
None of these files is a second composition state machine.
Old deep fault tests use `enabledWork` under `REDUCE_CHAINS_UNCODED`.
The new v44 paths disable reduction and do not establish reduced sampler/TLC reachability by themselves.
Catalog `breaks` entries name the required monitor and test assertion, not a newly measured verdict.
Only the targeted cases under Results have recorded outcomes for this source.

| Rule / source | What the rule keeps | Actual single-fault result or catalog reason | Fixture and fixed-action test |
| --- | --- | --- | --- |
| `start-needs` (R7) | a task starts only when each task it needs passed its last step, after that task's own merge unless it attests it | `startOrder` | `early`<br>`faults_test.qnt::startNeedsTest`<br>`faults_test.qnt::startNeedsReducedTest`<br>`faults_deep_test.qnt::startNeedsDeepTest` |
| `part-parent` (R10) | a part starts only while its parent runs | `startOrder` | `nested`<br>`faults_test.qnt::partParentTest`<br>`faults_test.qnt::partParentReducedTest`<br>`faults_deep_test.qnt::partParentDeepTest` |
| `part-added` (R10, R24) | an added part starts only after its sub-owner adds it | `startOrder` | `nested-repair`<br>`faults_test.qnt::partAddedTest`<br>`faults_test.qnt::partAddedReducedTest`<br>`faults_deep_test.qnt::partAddedDeepTest` |
| `agent-free` (R6) | an agent takes a step or a fix only while it does no other | `oneStepPerAgent` | `shared`<br>`faults_test.qnt::agentFreeTest`<br>`faults_test.qnt::agentFreeReducedTest`<br>`faults_deep_test.qnt::agentFreeDeepTest` |
| `fix-step-order` (R7a) | no implementation step starts while a fix waits or runs, and no step starts after a fix ends until it returns | `onlyAllowedStartsOnFixtures` | `later-implementation`<br>`faults_test.qnt::fixStepOrderTest`<br>`faults_test.qnt::fixStepOrderReducedTest`<br>`faults_test.qnt::fixStepOrderChainsTest`<br>`faults_deep_test.qnt::fixStepOrderDeepTest` |
| `fix-only-push` (R7a) | no step of a task pushes while its fix runs | `fixAlone` | `independent`<br>`faults_test.qnt::fixOnlyPushTest`<br>`faults_test.qnt::fixOnlyPushReducedTest`<br>`faults_deep_test.qnt::fixOnlyPushDeepTest` |
| `own-pass` (R26) | an agent that wrote behavior of the judged change cannot pass it | No property: v-substitute gives an attesting step a fresh agent where its agent wrote behavior of the change that it judges, before the step starts, and refuse-attester-keyed refuses an attester with an implementer's key | No catalog fixture<br>Behavior-only or redundant rule, not a breaking fixed-action test. |
| `return-destination` (R7, R24) | a failed step names an earlier group of its task, and an attesting step names its failed targets | `onlyAllowedStartsOnFixtures` | `default`<br>`faults_test.qnt::returnDestinationTest`<br>`faults_test.qnt::returnDestinationReducedTest`<br>`faults_deep_test.qnt::returnDestinationDeepTest` |
| `group-reported` (R25) | a group settles only after each of its steps reported | `onlyAllowedStartsOnFixtures` | `default`<br>`faults_test.qnt::groupReportedTest`<br>`faults_test.qnt::groupReportedReducedTest`<br>`faults_deep_test.qnt::groupReportedDeepTest` |
| `default-common-head` (R25) | the default steps' tester and reviewer pass at one head before the acceptance starts | `onlyAllowedStartsOnFixtures` | `default`<br>`faults_test.qnt::defaultCommonHeadTest`<br>`faults_test.qnt::defaultCommonHeadReducedTest`<br>`faults_deep_test.qnt::defaultCommonHeadDeepTest` |
| `preserve-done` (R7) | a Done task neither returns nor stops | `doneStays` | `shared-stops`<br>`faults_test.qnt::preserveDoneTest`<br>`faults_test.qnt::preserveDoneReducedTest`<br>`faults_deep_test.qnt::preserveDoneDeepTest` |
| `rejoin-repaired` (R24) | an attesting task runs again only after each target it failed passed its implementation again | No property: v-confirm-stale runs a stale pass again: the pass of a re-read before the repair goes stale once the repair lands, and runs again at the head that holds it | No catalog fixture<br>Behavior-only or redundant rule, not a breaking fixed-action test. |
| `take-offer` (R24) | an agent takes a head only when Legion told it one | `measureDecreases` | No catalog fixture<br>`faults_test.qnt::takeOfferTest`<br>`faults_test.qnt::takeOfferReducedTest`<br>`faults_deep_test.qnt::takeOfferDeepTest` |
| `last-at-head` (R7) | a task finishes only when its last group read its head | No claimed guard-mutation break: `lastStepPass` now audits those reports, but `finishChecks` independently rejects stale steps | No catalog fixture<br>No counterexample from dropping only this guard is established. |
| `all-attesters` (R7, R24, R26) | a task finishes only when each step that attests it has a current pass by an agent that wrote none of it | `attestedDone` | `after-attester`<br>`faults_test.qnt::allAttestersTest`<br>`faults_test.qnt::allAttestersReducedTest`<br>`faults_deep_test.qnt::allAttestersDeepTest` |
| `no-open-fix` (R7a) | a task finishes only when no fix of it waits or runs | `doneStays` | `shared-part`<br>`faults_test.qnt::noOpenFixTest`<br>`faults_test.qnt::noOpenFixReducedTest`<br>`faults_deep_test.qnt::noOpenFixDeepTest` |
| `current-ci` (R7, R7a) | a task finishes only when CI passed at its head | `completionOnFixtures` | `stopped`<br>`faults_test.qnt::currentCiTest`<br>`faults_test.qnt::currentCiReducedTest`<br>`faults_deep_test.qnt::currentCiDeepTest` |
| `separate-merge` (R12) | a task that merges by itself goes to its merge, not straight to Done | `mergeOrder` | `early-chain`<br>`faults_test.qnt::separateMergeTest`<br>`faults_test.qnt::separateMergeReducedTest`<br>`faults_deep_test.qnt::separateMergeDeepTest` |
| `merge-needs` (R12) | a task merges only after each task it needs is Done | `mergeOrder` | `early`<br>`faults_test.qnt::mergeNeedsTest`<br>`faults_test.qnt::mergeNeedsReducedTest`<br>`faults_deep_test.qnt::mergeNeedsDeepTest` |
| `merge-retro` (R13) | the last step of a task that merges by itself starts the retro with the merger | `oneRetroPerMergeOnFixtures` | `stopped`<br>`faults_test.qnt::mergeRetroTest`<br>`faults_test.qnt::mergeRetroReducedTest`<br>`faults_deep_test.qnt::mergeRetroDeepTest` |
| `parts-done` (R10) | a sub-owner reports only after each of its parts is Done | `completionOnFixtures` | `nested`<br>`faults_test.qnt::partsDoneTest`<br>`faults_test.qnt::partsDoneReducedTest`<br>`faults_deep_test.qnt::partsDoneDeepTest` |
| `fix-eligible` (R7a) | a fix starts only for a task whose CI failed after its first implementation step | `onlyAllowedStartsOnFixtures` | `independent`<br>`faults_test.qnt::fixEligibleTest`<br>`faults_test.qnt::fixEligibleReducedTest`<br>`faults_deep_test.qnt::fixEligibleDeepTest` |
| `fix-once` (R7a) | one fix starts for each failing check at each head | `oneFixPerHead` | `independent`<br>`faults_test.qnt::fixOnceTest`<br>`faults_test.qnt::fixOnceReducedTest`<br>`faults_deep_test.qnt::fixOnceDeepTest` |
| `fix-drained` (R7a) | after a fix, its task returns only once no step of the task is active | `onlyAllowedStartsOnFixtures` | `independent`<br>`faults_test.qnt::fixDrainedTest`<br>`faults_test.qnt::fixDrainedReducedTest`<br>`faults_deep_test.qnt::fixDrainedDeepTest` |
| `ci-notice-once` (R7a) | Legion tells the owner once for each failing head for which no fix starts | No property: no state property counts the owner's notices | No catalog fixture<br>Behavior-only or redundant rule, not a breaking fixed-action test. |
| `restart-stopped` (R16) | only a stopped task restarts | `doneStays` | `shared-versions`<br>`faults_test.qnt::restartStoppedTest`<br>`faults_test.qnt::restartStoppedReducedTest`<br>`faults_deep_test.qnt::restartStoppedDeepTest` |
| `defect-after-last` (R22, R23) | the retro or the merger reports a defect only for a task at its merge or Done | No property: no property reads the phase at which a defect is reported | No catalog fixture<br>Behavior-only or redundant rule, not a breaking fixed-action test. |
| `next-change-done` (R22, Design) | the next change starts only once every task is Done and the merger of each merge ended its step | `verificationLifecycle` | `evidence-lifecycle`<br>`faults_v44_test.qnt::nextChangeBeforeMergerEndsFaultTest` |
| `close-done` (R22) | the issue closes only when every task is Done | `closeOnlyWhenDone` | `stopped`<br>`faults_test.qnt::closeDoneTest`<br>`faults_test.qnt::closeDoneReducedTest`<br>`faults_deep_test.qnt::closeDoneDeepTest` |
| `close-ci` (R22) | the issue closes only when CI passed at each task's head | No property: current-ci keeps it: each Done task passed CI at its head, and a Done task's head does not change | No catalog fixture<br>Behavior-only or redundant rule, not a breaking fixed-action test. |
| `close-no-defect` (R22) | the issue closes only when no defect waits | `closeOnlyWhenDone` | `stopped-defect`<br>`faults_test.qnt::closeNoDefectTest`<br>`faults_test.qnt::closeNoDefectReducedTest`<br>`faults_deep_test.qnt::closeNoDefectDeepTest` |
| `v-confirm-stale` (R7, R13, R24, F-A) | a pass that a later write makes stale runs again at the head that holds the write | `completionOnFixtures` | `stale`<br>`faults_test.qnt::confirmStaleTest`<br>`faults_test.qnt::confirmStaleReducedTest`<br>`faults_deep_test.qnt::vConfirmStaleDeepTest` |
| `v-cleanup-readonly` (R24, R26, F-A) | a step that runs again with only cleanup commits new to it pushes nothing | No property: no property limits a cleanup commit | No catalog fixture<br>Behavior-only or redundant rule, not a breaking fixed-action test. |
| `v-substitute` (R6, R24, R26) | a fresh agent takes an attesting step whose agent wrote behavior of the judged change | `completionOnFixtures` | `oldinput`<br>`faults_test.qnt::substituteTest`<br>`faults_test.qnt::substituteReducedTest`<br>`faults_deep_test.qnt::vSubstituteDeepTest` |
| `v-late-defect` (R7, R22, F-C) | a later failure of a Done task is a defect of the issue, not a return | `completionOnFixtures` | `multitarget`<br>`faults_test.qnt::lateDefectTest`<br>`faults_test.qnt::lateDefectReducedTest` |
| `v-serialize-joined` (R6, R14, F-E) | joined steps that share an agent run in turn | `oneStepPerAgent` | `serial`<br>`faults_test.qnt::serializeJoinedTest`<br>`faults_test.qnt::serializeJoinedReducedTest`<br>`faults_deep_test.qnt::vSerializeJoinedDeepTest` |
| `v-notify-head` (R24, F-A) | Legion tells every newly attested head | `completionOnFixtures` | `early-ci-fail`<br>`faults_test.qnt::notifyHeadTest`<br>`faults_test.qnt::notifyHeadReducedTest`<br>`faults_deep_test.qnt::vNotifyHeadDeepTest` |
| `v-adopt-head` (R24, F-A) | a task that started early takes in each newly attested head of its inputs before it finishes | `attestedMergeOnFixtures` | `early-chain-fail`<br>`faults_test.qnt::adoptHeadTest`<br>`faults_test.qnt::adoptHeadReducedTest`<br>`faults_deep_test.qnt::vAdoptHeadDeepTest` |
| `v-targets-done` (R7, R24, the first model's early-start arm) | an external attester's task finishes only after its targets are Done | `completionOnFixtures` | `after-attester-ci-fail`<br>`faults_test.qnt::targetsDoneTest`<br>`faults_test.qnt::targetsDoneReducedTest`<br>`faults_deep_test.qnt::vTargetsDoneDeepTest` |
| `v2-retro-once` (R13, finding 2, INFRA-6542 R5) | a task's retro starts once: a later pass of its last step, after GitHub refused the merge, starts the merger alone | `oneRetroPerMergeOnFixtures` | `retro-refused`<br>`faults_test.qnt::retroOnceTest`<br>`faults_test.qnt::retroOnceReducedTest`<br>`faults_deep_test.qnt::v2RetroOnceDeepTest` |
| `v2-ci-stop` (R7a, finding 6, INFRA-6542 R5) | before the retro and the merge, where no fix can start because the task has no implementation step, Legion stops the task and tells its owner | No property: the told owner's new run of the failed job (action-owner-ci) ends the wait that the stop ends: with the rule dropped the task waits at its head with its owner told, and a new run that passes lets it go on | No catalog fixture<br>Behavior-only or redundant rule, not a breaking fixed-action test. |
| `v3-return-together` (R7, R24, finding 8, INFRA-6542 R5) | returns that land on one task are decided together: a failed attestation names the last implementation step at or before the failed step, the task goes back to the earliest step that any of them names, and every later step of the task is reset | `onlyAllowedStartsOnFixtures` | `returns-together`<br>`faults_test.qnt::returnTogetherTest`<br>`faults_test.qnt::returnTogetherReducedTest`<br>`faults_test.qnt::returnTogetherReplayTest`<br>`faults_test.qnt::returnTogetherReplayReducedTest`<br>`faults_deep_test.qnt::v3ReturnTogetherDeepTest` |
| `v4-return-ends-replay` (R7, R24, finding 9, INFRA-6542 R5) | a return that lands on a task while a replay of its stale passes is open ends that replay: each replayed step that has not reported goes back to the report it had before, and runs again at the head that holds the rework once the task has passed its last step again | `completionOnFixtures` | `returns-together`<br>`faults_test.qnt::returnEndsReplayTest`<br>`faults_test.qnt::returnEndsReplayReducedTest`<br>`faults_deep_test.qnt::v4ReturnEndsReplayDeepTest` |
| `fail-records-verdicts` (R7, R24, INFRA-6542 plan v47) | a report records its verdict for each target that it attests and that is not done: a failure on each that it fails, and a pass on each other one, so that a report that fails only targets that are done passes its other targets | `completion` | `multitarget`<br>`faults_test.qnt::failRecordsVerdictsTest`<br>`faults_test.qnt::failRecordsVerdictsReducedTest` |
| `return-shares-rework` (R7a, R24, INFRA-6542 plan v47) | every return marks its task as under rework until it passes its last implementation step again: a settle's return by its own step, a return by another task's step, and a fix's first or second way, so that a later return shares that rework | `onlyAllowedStarts` | `returns-together`<br>`faults_test.qnt::returnSharesReworkTest`<br>`faults_test.qnt::returnSharesReworkReducedTest` |
| `rerun-failure-goes-on` (R7, R24, INFRA-6542 plan v47) | a failed replay with no earlier implementer counts one return and advances with its report | `returnAccounting` | `faults_v44_test.qnt::rerunFailureGoesOnDroppedTest`<br>Requires explicit `not(returnAccounting)` and exact `viol == Set("returnAccounting")`. Passed in the local 69-case catalog-migration run. |
| `merger-at-attested` (R7, R13, INFRA-6542 plan v47) | the last step of a task that merges by itself starts the merger and the retro once each step that attests the task has a current pass at its head, and the merge waits for the finish | No property: no property reads when the merger and the retro start: with the fault they start at the finish, as root spec version 37 says, the merge waits for the finish either way, and the task has one retro (v2-retro-once) | No catalog fixture<br>Behavior-only or redundant rule, not a breaking fixed-action test. |
| `replay-ended-notice` (R24, INFRA-6542 plan v47) | where a return ends a replayed step's run (v4-return-ends-replay), Legion tells that step's agent that the run ended and why | No property checks this ended-replay notice's recipient or reason. `defectNotice` covers role-defect receipts, not ended replay. | No catalog fixture<br>Behavior-only or redundant rule, not a breaking fixed-action test. |
| `return-waits-fix` (R7, R7a, INFRA-6542 plan v47) | a return waits for the open fix and shares its return instead of dropping the fix | `returnAccounting` | `faults_v44_test.qnt::returnWaitsFixDroppedTest`<br>Requires explicit `not(returnAccounting)` and exact `viol == Set("returnAccounting")`. Passed in the local 69-case catalog-migration run. |
| `add-wait-cycle` (R10, R14, INFRA-6542 plan v47) | Legion reads the waits at each part that a sub-owner adds, and refuses a part whose waits form a cycle with the tasks present: the plan keeps its tasks, the sub-owner is told, and the task of the return stops with its owner told | `completionOnFixtures` | `add-cycle`<br>`faults_deep_test.qnt::addWaitCycleDeepTest` |
| `version-wait-cycle` (R14, R16, INFRA-6542 plan v51) | Legion reads the candidate plan's waits when its owner proposes each later version, and refuses a cycle while retaining the accepted plan and its runtime and telling the proposing owner | `completionOnFixtures` | `version-cycle`<br>`faults_test.qnt::versionWaitCycleTest`<br>`faults_test.qnt::versionWaitCycleReducedTest`<br>`faults_deep_test.qnt::versionWaitCycleDeepTest` |
| `version-add-wait-cycle` (R14, R16, INFRA-6542 plan v53) | a later version that activates an additional reserved task is refused when the candidate's whole current graph has a wait cycle | `completionOnFixtures` | `version-add-cycle`<br>`faults_test.qnt::versionAddedCycleTest`<br>`faults_test.qnt::versionAddedCycleReducedTest`<br>`faults_deep_test.qnt::versionAddedCycleDeepTest` |
| `version-task-editable` (R16, INFRA-6542 plan v53) | a version changes or removes only waiting or stopped tasks, never running or done tasks | `versionEditable` | `version-editable`<br>`faults_test.qnt::versionEditableTest`<br>`faults_test.qnt::versionEditableReducedTest`<br>`faults_deep_test.qnt::versionEditableDeepTest` |
| `version-task-owner` (R16, INFRA-6542 plan v53) | a version changes or removes only tasks of its current managing authority, and only that authority adds its parts | `versionOwned` | `version-owner`<br>`faults_test.qnt::versionOwnedTest`<br>`faults_test.qnt::versionOwnedReducedTest`<br>`faults_deep_test.qnt::versionOwnedDeepTest` |
| `version-references` (R14, R16, INFRA-6542 plan v53) | a version retains each task that a surviving task names in parent, needs or attests, including the parent of each present part, rather than silently trimming references to a removed task | `versionReferences` | `version-reference`<br>`faults_test.qnt::versionReferencesTest`<br>`faults_test.qnt::versionReferencesReducedTest`<br>`faults_deep_test.qnt::versionReferencesDeepTest` |
| `refuse-cycle` (R14) | a plan where a task needs itself through other tasks is refused | No property: refuse-wait-cycle refuses every plan that this refusal refuses: a cycle of needs is a cycle of waits | No catalog fixture<br>Behavior-only or redundant rule, not a breaking fixed-action test. |
| `refuse-needs-part` (R14) | a plan where a task needs a part of another task, or a task of another level, is refused | `completionOnFixtures` | `needs-added-part`<br>`faults_test.qnt::refuseNeedsPartTest`<br>`faults_test.qnt::refuseNeedsPartReducedTest`<br>`faults_deep_test.qnt::refuseNeedsPartDeepTest` |
| `refuse-steps-and-owner` (R14) | a plan with a task that has both steps and a sub-owner is refused | `completionOnFixtures` | `owner-and-implementation`<br>`faults_test.qnt::refuseStepsAndOwnerTest`<br>`faults_test.qnt::refuseStepsAndOwnerReducedTest`<br>`faults_deep_test.qnt::refuseStepsAndOwnerDeepTest` |
| `refuse-unattested` (R14, R24) | a plan with an implementation task that no step attests is refused | `attestedDone` | `no-attester`<br>`faults_test.qnt::refuseUnattestedTest`<br>`faults_test.qnt::refuseUnattestedReducedTest`<br>`faults_deep_test.qnt::refuseUnattestedDeepTest` |
| `refuse-attester-keyed` (R14, R24, R26) | a plan where a step that attests an implementation task has the key of one of its implementers is refused | No property: v-substitute gives the keyed attester a fresh agent | No catalog fixture<br>Behavior-only or redundant rule, not a breaking fixed-action test. |
| `refuse-merge-wait` (R12, R14) | a plan where a step that attests a task that merges by itself needs a task that waits for that merge is refused | No property: refuse-wait-cycle refuses every plan that this refusal refuses: such a wait for a merge is a cycle of waits | No catalog fixture<br>Behavior-only or redundant rule, not a breaking fixed-action test. |
| `refuse-wait-cycle` (R14, F-D) | a plan with a cycle of waits among starts, reports, finishes and merges of the tasks that it holds at its start is refused | `completionOnFixtures` | `merge-cycle`<br>`faults_test.qnt::refuseWaitCycleTest`<br>`faults_test.qnt::refuseWaitCycleReducedTest`<br>`faults_deep_test.qnt::refuseWaitCycleDeepTest` |
| `action-subReport` (R10) | a sub-owner reports its parts' work (the control of the witness didSubReport) | `completionOnFixtures` | `nested`<br>`faults_test.qnt::disableSubReportTest`<br>`faults_test.qnt::disableSubReportReducedTest`<br>`faults_deep_test.qnt::actionSubReportDeepTest` |
| `action-restart` (R16) | a later version restarts a stopped task (the control of the property restartable) | `restartable` | `done-target-restart`<br>`faults_test.qnt::disableRestartTest`<br>`faults_test.qnt::disableRestartReducedTest`<br>`faults_deep_test.qnt::actionRestartDeepTest` |
| `action-owner-ci` (R7a, R2, dispatch://INFRA-6542/comment/6c23f196-ba13-4712-8dfa-e57b02328147) | after R7a's notice of a failed check that no fix takes, the told owner runs the job again at the same head, or returns the task to its last implementation step at or before its current position; no return is offered before any implementation step was reached | `completionOnFixtures` | `shared-part`<br>`faults_deep_test.qnt::actionOwnerCiDeepTest` |
| `disposition-required` (R16) | selection records the owner's explicit disposition for each removed task | `noLostWork` | `version-slot`<br>`faults_v44_test.qnt::dispositionGuardOffRetainedDomainTest` |
| `disposition-retention` (R16) | cancellation records a reason, repository and head covered by an immutable pushed archival tag | `noLostWork` | `disposition-cancel`<br>`faults_v44_test.qnt::dispositionRetentionFaultTest` |
| `disposition-transfer` (R16, R30) | a transfer binds original work to an accessible canonical workflow rather than losing its identity | `noLostWork` | `disposition-cancel`<br>`faults_v44_test.qnt::invalidTransferFaultTest` |
| `cancellation-no-pass` (R16, R22) | a cancellation does not count as an agreed check pass | `closeOnlyWhenDone` | `disposition-check`<br>`faults_v44_test.qnt::cancellationAsCheckPassFaultTest` |
| `retention-immutable` (R16) | later retention pushes preserve every previously retained archival tag | `dispositionRetained` | `composition-needs`<br>`faults_v44_test.qnt::archivalTagsImmutableFaultTest` |
| `close-agreed` (R22) | automatic close requires the root's agreed checks independently of task selection | `closeOnlyWhenDone` | `disposition-check`<br>`faults_v44_test.qnt::agreedCheckCloseFaultTest` |
| `close-included` (R22, R28) | included child verification and required unbound child work hold automatic close | `closeOnlyWhenDone` | `composition-readiness`<br>`faults_v44_test.qnt::readyChildOnlyCloseFaultTest` |
| `composition-cycle` (R14, R29) | registration checks complete event waits across the composition, not each issue alone | `composedWaits` | `composition-cycle`<br>`faults_v44_test.qnt::perIssueOnlyCycleFaultTest` |
| `composition-resolves` (R14, R29) | qualified needs resolve to selected accessible executable work within the supported composition | `composedWaits` | `composition-missing`<br>`faults_v44_test.qnt::missingNeedTakenFaultTest` |
| `affected-waits` (R29) | an open child does not hold unrelated parent task starts | `composedWaits` | `composition-needs`<br>`faults_v44_test.qnt::blanketOpenChildWaitFaultTest` |
| `repository-subjects` (R28, R29) | cross-repository input revisions are retained separately and do not join Git histories | `composedWaits` | `composition-needs`<br>`faults_v44_test.qnt::crossRepositoryHistoryJoinFaultTest` |
| `handover-ack` (R30) | a live or silent managing holder acknowledges the management handover | `handoverAndClaims` | `composition-handover`<br>`faults_v44_test.qnt::noAcknowledgementTakeoverFaultTest` |
| `handover-preserves` (R17, R30, R31) | management handover preserves all selected execution state and worker authorship | `handoverAndClaims` | `composition-handover`<br>`faults_v44_test.qnt::takeoverRestartsStepFaultTest` |
| `claim-source` (R30) | a subset claim changes execution assignments, not source work selection or management | `handoverAndClaims` | `composition-subset`<br>`faults_v44_test.qnt::subsetChangesSourcePlanFaultTest` |
| `claim-exclusive` (R30) | a competing task claim names its live holder and changes no assignment | `handoverAndClaims` | `composition-subset`<br>`faults_v44_test.qnt::competingClaimTakesLiveUnitFaultTest` |
| `canonical-admission` (R28, R30, R31) | parent-reference and child-view queued starts reserve one canonical execution | `identity` | `composition-views`<br>`faults_v44_test.qnt::duplicateQueuedViewExecutionFaultTest` |
| `start-reservation` (R30, R31) | a start uses the authoritative assignment or a current manager's atomic reservation | `identity` | `composition-views`<br>`faults_v44_test.qnt::startWithoutReservationFaultTest` |
| `management-fence` (R30, R31) | stale management requests and queued starts cannot act across a management handover | `handoverAndClaims` | `composition-handover`<br>`faults_v44_test.qnt::staleManagementStartFaultTest` |
| `default-child-boundary` (R31, Design) | a newly filed child holds the default task's next unsatisfied boundary | `childWaitsAndReadiness` | `composition-default-child`<br>`faults_v44_test.qnt::defaultChildBoundaryBypassFaultTest` |
| `child-file-preserves` (R31, Design) | filing a child preserves the default task's live worker | `childWaitsAndReadiness` | `composition-default-child`<br>`faults_v44_test.qnt::filedChildRestartsWorkerFaultTest` |
| `child-work-not-checks` (R10, R28, R31) | a work dependency waits on current joined child work, not the child's verification | `childWaitsAndReadiness` | `composition-readiness`<br>`faults_v44_test.qnt::childCheckBlocksWorkFaultTest` |
| `legacy-task-waits` (R31, Design) | legacy held task boundaries do not become an additional issue-wide gate on later work | `childWaitsAndReadiness` | `composition-legacy`<br>`faults_v44_test.qnt::legacyBlanketWaitFaultTest` |
| `manual-no-pass` (R16, R22) | a person's explicit close changes no agreed check evidence | `closeOnlyWhenDone` | `composition-readiness`<br>`faults_v44_test.qnt::manualCloseCreatesPassFaultTest` |
| `declaration-admission` (R3, R14, R19, R28) | admission validates role and model declarations, agent model consistency, experiment forms and canonical bindings | `onlyAllowedStarts` | `role-declarations`<br>`faults_v44_test.qnt::undeclaredRoleAdmissionFaultTest` |
| `lost-session-notice` (R6) | a fresh replacement of a lost session tells the task's owner | `identity` | `session-loss`<br>`faults_v44_test.qnt::lostSessionNoticeFaultTest` |
| `session-authorship` (R6, R17, R24, R26, R31) | session replacement changes current assignments without rewriting historical commit authors | `identity` | `session-loss`<br>`faults_v44_test.qnt::sessionReplacementRewritesAuthorshipFaultTest` |
| `cutover-preserves` (R20, R31) | a release or canonical conversion preserves selected definitions, progress, results and worker attempts | `handoverAndClaims` | `session-loss`<br>`faults_v44_test.qnt::canonicalizationRestartsWorkerFaultTest` |
| `subworkflow-selected` (R28, R30, R31) | unplanned child work is selected under its management reservation before its readiness report | `childWaitsAndReadiness` | `composition-unplanned`<br>`faults_v44_test.qnt::unplannedChildReportsReadyFaultTest` |
| `explicit-child-scope` (R29, R31, Design) | a matching step shape alone does not turn an explicit owner plan into default integration | `childWaitsAndReadiness` | `composition-explicit-child`<br>`faults_v44_test.qnt::explicitPlanGetsDefaultChildWaitFaultTest` |
| `owner-ready-at-subject` (R10, R24, R28) | joining a new revision subject makes a sub-workflow obtain its owner's current work pass again | `childWaitsAndReadiness` | `composition-current-owner-pass`<br>`faults_v44_test.qnt::changedSubjectKeepsOldOwnerPassFaultTest` |
| `attests-not-done` (R14, R16, R29) | a later selected composition introduces no new attester of a task already done | `onlyAllowedStarts` | `version-done-attester`<br>`faults_v44_test.qnt::doneTargetAttesterVersionFaultTest` |
| `ack-current` (R30) | only the current holder's acknowledgement at the current management fence authorizes a handover, not one of an earlier holder or fence | `handoverAndClaims` | `composition-handover-chain`<br>`faults_v44_test.qnt::earlierHolderAckFaultTest` |
| `reparent-supported` (R29, R30) | a takeover moves a workflow only under a parent that the composition holds, with no cycle of containment | `handoverAndClaims` | `composition-reparent`<br>`faults_v44_test.qnt::unsupportedParentFaultTest` |
| `source-approval` (R30) | a task starts only once its source issue's required approval stands; a parent's approval does not stand in for it | `startOrder` | `composition-approval`<br>`faults_v44_test.qnt::pendingApprovalStartFaultTest` |
| `execution-access` (R30) | a claim, a queued start or a start assigns no executor that lacks execution access to the source's work | `handoverAndClaims` | `composition-approval`<br>`faults_v44_test.qnt::deniedActorClaimFaultTest` |
| `owner-key-current` (R6, R30) | the first attempt of a step with the key owner is done by the task's current owner, also after a management handover | `handoverAndClaims` | `composition-owner-key`<br>`faults_v44_test.qnt::earlierOwnerDoesOwnerKeyedStepFaultTest` |
| `resubstitute-current` (R6, R24, R26) | an attesting step whose actual current agent, a replacement included, wrote part of the judged change gets another fresh agent | `completion` | `session-resubstitute`<br>`faults_v44_test.qnt::replacementReviewsOwnWriteFaultTest` |
| `composition-holds` (R14, R29, R31) | registration and each later selection read the child-boundary waits of the complete composition, legacy waits included | `composedWaits` | `composition-hold-cycle`<br>`faults_v44_test.qnt::cycleThroughLegacyWaitFaultTest` |
| `refusal-atomic` (R29) | a refused or interrupted registration activates none of its changes, its dispositions included | `composedWaits` | `composition-cycle`<br>`faults_v44_test.qnt::refusedVersionRecordsDispositionsFaultTest` |
| `refusal-answers` (R30) | a refused takeover, claim, queued start or command names to its requester the holder and the reason | `handoverAndClaims` | `composition-handover`<br>`faults_v44_test.qnt::silentRefusalFaultTest` |
| `return-counts` (R7, R25, Design) | Legion counts each return of a task once, a joined return once at its barrier, and a review round where a report asks for changes, and at the deployment's counts tells the owner and prompts the agents | `returnAccounting` | `returns-counted`<br>`faults_v44_test.qnt::uncountedJoinedReturnFaultTest` |
| `returns-never-stop` (R7) | a count of returns tells and prompts, and stops no task | `returnAccounting` | `returns-counted`<br>`faults_v44_test.qnt::countStopsTaskFaultTest` |
| `fix-delivers` (R7a) | each failure of a check at the task's head while a fix runs or waits goes to that fix, which reserves that check at the head | `oneFixPerHead` | `ci-two-checks`<br>`faults_v44_test.qnt::failureLeftToNoFixFaultTest` |
| `fix-failure` (R7, R7a) | a fix's own failed verdict returns the task to the step that its report names, or stops the task where it names none | `returnAccounting` | `fix-failure`<br>`faults_v44_test.qnt::failedFixVerdictIgnoredFaultTest` |
| `check-failure-next` (R22, Design) | after a merge, an agreed check or a production look that fails starts the same issue's next change and tells its owner at once | `verificationLifecycle` | `evidence-lifecycle`<br>`faults_v44_test.qnt::failedCheckQueuesNothingFaultTest` |
| `evidence-invalidates` (R22) | a failed or invalidated observation removes a formerly valid pass of the check | `verificationLifecycle` | `evidence-lifecycle`<br>`faults_v44_test.qnt::invalidatedPassKeptFaultTest` |
| `production-look` (R13, R22) | an actual merge of an issue that has a production check opens its look, and nothing else opens one | `verificationLifecycle` | `evidence-lifecycle`<br>`faults_v44_test.qnt::mergeOpensNoLookFaultTest` |
| `post-close-notifies` (R22, R23) | a failed result after the close tells the project's controller and reopens nothing | `verificationLifecycle` | `evidence-lifecycle`<br>`faults_v44_test.qnt::failureAfterCloseReopensFaultTest` |
| `next-change-work` (R22, Design) | a next change runs new work of the same issue through the ordinary scheduler: the owner's plan for it, or the default steps | `verificationLifecycle` | `evidence-lifecycle`<br>`faults_v44_test.qnt::nextChangeWithoutWorkFaultTest` |
| `defect-exclusive` (R13, R23, Design) | a return that carries a waiting defect takes it, so that the defect never also starts a next change | `verificationLifecycle` | `defect-returned`<br>`faults_v44_test.qnt::returnedDefectStillWaitsFaultTest` |
| `retro-agent` (R13, Design) | the retro is done by the actual current agent of the last implementation step, or by the task's owner where there is none | `oneRetroPerMerge` | `session-loss`<br>`faults_v44_test.qnt::retroByLostSessionFaultTest` |
| `park-keeps-verification` (R22, Design) | a child that the owner drops or parks releases its execution hold and keeps its agreed checks | `verificationLifecycle` | `composition-park`<br>`faults_v44_test.qnt::parkDropsChildCheckFaultTest` |
| `invalidation-scoped` (R31, Design) | an invalidated child readiness holds only the work that consumes it, not all parent work | `childWaitsAndReadiness` | `composition-invalidate`<br>`faults_v44_test.qnt::invalidationHoldsAllWorkFaultTest` |
| `legacy-explicit-replace` (R31, Design) | an accepted selection replaces only the legacy waits that it names, each by a declared dependency on the child's work | `childWaitsAndReadiness` | `composition-legacy`<br>`faults_v44_test.qnt::unnamedLegacyWaitDroppedFaultTest` |
| `production-reopen` (R22, Design) | a later pass or fail reopens only its issue's unobserved actual merged looks and creates no production pass | `verificationLifecycle` | `evidence-lifecycle`<br>`faults_v44_test.qnt::laterCheckLeavesProductionLookEndedFaultTest` |
| `resubstitute-disjoint` (R6, R24, R26) | replacement attesters use identities disjoint from every bounded lost-session identity, including step zero | `completion` | `session-zero-review`<br>`faults_v44_test.qnt::stepZeroReplacementCollisionFaultTest` |
| `deferred-review` (R7, R7a, R25) | a deferred review request retains its report and counts one review round when the shared fix return occurs | `returnAccounting` | `deferred-review`<br>`faults_v44_test.qnt::deferredReviewRoundLostFaultTest` |
| `legacy-part-specific` (R10, R31, Design) | a selected graph can replace a compatibility hold with valid dependencies, including one child part or none | `childWaitsAndReadiness` | `legacy-part-replace`<br>`faults_v44_test.qnt::validPartLegacyReplacementRefusedFaultTest` |
| `cause-issue` (R22, R28, Design) | a waiting cause retains the canonical issue of its failed work or authoritative check | `verificationLifecycle` | `issue-continuation`<br>`faults_v44_test.qnt::childCauseAssignedToRootFaultTest` |
| `issue-continuation` (R22, R29, Design) | child continuation waits for its own work/mergers, not unrelated parent work | `verificationLifecycle` | `issue-continuation`<br>`faults_v44_test.qnt::unrelatedParentBlocksChildChangeFaultTest` |
| `request-routing` (R22, Design) | a labelled child of a departed tree detaches on request, while a child of a running tree stays | `verificationLifecycle` | `detached-child`<br>`faults_v44_test.qnt::departedChildKeepsOldParentFaultTest` |
| `request-classification` (R22, R28, Design) | actual merges and retained implementation classify only the requested issue, never a sibling | `verificationLifecycle` | `ordinary-child`<br>`faults_v44_test.qnt::mergedSiblingClassifiesChildFaultTest` |
| `request-obligation` (R16, R22, Design) | an undelivered personal request holds automatic close even with an empty selected plan | `closeOnlyWhenDone` | `request-empty-selected`<br>`faults_v44_test.qnt::personRequestAutomaticallyClosedFaultTest` |
| `request-requeue` (R16, R22, Design) | cancellation of pending continuation work preserves the same person's request for a later generation | `verificationLifecycle` | `request-cancel`<br>`faults_v44_test.qnt::cancelledPersonRequestLostFaultTest` |
| `run-history` (R7, R17, R22, R28, Design) | an ordinary new run executes original canonical work and retains writes, authors and retired executions | `noLostWork` | `ordinary-root`<br>`faults_v44_test.qnt::ordinaryRunErasesEarlierWriteFaultTest` |
| `issue-close-scope` (R22, R28, Design) | a closed former root does not freeze an open detached child's execution | `completion` | `detached-child`<br>`faults_v44_test.qnt::closedRootFreezesDetachedChildFaultTest` |
| `interruption-notice` (R2, R22) | every interrupted unit's managing owner is told the exact closed issue and merge preventing delivery | `noSilentStuck` | `composition-interruption`<br>`faults_v44_test.qnt::interruptionWithoutNoticeFaultTest` |
| `interruption-scope` (R2, R22, R28) | a personal close interrupts invalid selected routes or unresolved waits, not units for parentage alone | `externalInterruption` | `composition-interruption-scope`<br>`faults_v44_test.qnt::interruptionByParentageFaultTest` |
| `interruption-stands` (R2, R22) | diagnosis remains while the route is invalid, including after agent resume | `externalInterruption` | `composition-interruption`<br>`faults_v44_test.qnt::interruptionClearedByResumeFaultTest` |
| `interruption-open` (R2, R16, R22) | interruption is not closure or delivery, and retained unmerged work stays in the Work audit | `noLostWork` | `composition-interruption`<br>`faults_v44_test.qnt::interruptedChildClosedFaultTest` |
| `handover-selection` (R2, R30, Design) | a labelled child's handover preserves its selected work, identity, execution and evidence without a new run | `handoverAndClaims` | `composition-labelled-handover`<br>`faults_v44_test.qnt::handoverStartsSecondExecutionFaultTest` |
| `action-owner-defect` (R2, R16, R22, Design) | the told owner supplies a valid version adding original independent repair work and taking the waiting role defect, leaving that work owed | `completion` | `composition-interruption-defect`<br>`faults_v44_test.qnt::noticedDefectWithoutOwnerRepairFaultTest` |
| `defect-exemption-standing` (R2, R16, R22) | a role defect stops sharing the exception when the actual interruption ends, despite its old notice | `externalInterruption` | `composition-interruption-defect-route`<br>`repairedRouteKeepsDefectExcludedFaultTest`; the positive owed-again assertion must fail with this fault. |
| `defect-exemption-scope` (R2, R22) | an interrupted task's exception cannot cover another task's defect; the fault retains the run check | `externalInterruption` | Actual task-6 report; the restricted task-6 diagnostic must fail with this fault. No run-only detection is claimed. |
| `defect-exemption-cached` (R2) | a resume cannot clear or widen the route-derived classification | `externalInterruption` | Fixture sixteen; `cachedExemptionClearedByResumeFaultTest`; the positive resume-classification assertion must fail. |
| `defect-notice` (R2, R22) | record each role-reported defect's own notice to the issue's owner in that move | `defectNotice` | Fixture fourteen; `ownDefectNoticeCannotUseInterruptionNoticeFaultTest`, with interruption notices kept. |
| `close-defect-exemption` (R22) | the real close receives no Completion exemption | `closeOnlyWhenDone` | Fixture fourteen; `realCloseReceivesCompletionExemptionFaultTest`. |
| `close-production` (R13, R22) | automatic close waits for every actual-merge production look of the issue and its included children to pass | `closeOnlyWhenDone` | `evidence-lifecycle`<br>`faults_v44_test.qnt::unpassedProductionLookCloseFaultTest` |
| `production-pending-notice` (R22) | when a production look ends, each target's owner is told that agreed checks still lack passes | No independent property checks the pending-check notice or its exact check-name payload. | `evidence-lifecycle`<br>`faults_v44_test.qnt::productionPendingNoticeFaultTest` |
| `retro-findings-notice` (R23) | findings from a retro that ends after close go to the project's controller without reopening the issue | No independent property checks this controller recipient. | `defect-returned`<br>`faults_v44_test.qnt::retroFindingsNoticeFaultTest` |
| `refusal-complete` (R14) | admission adds no refusal for an unlisted missing step; the fault adds missing-reviewer | No independent refusal-completeness property proves admission of every plan with no R14 reason. | `early`<br>`faults_v44_test.qnt::missingReviewerRefusalFaultTest` |


### Faults that break no property

A catalog `why` remains a missing-property or redundant-rule explanation, not a passing property-breaking test.
The table preserves valid catalog explanations.
The two returnAccounting corrections above replace obsolete `why` claims. Their catalog/module migration passed in the measured local run.
In particular, `own-pass` alone is redundant with `v-substitute` and keyed-attester refusal.
The `c-properties` combined control removes both own-pass and substitution in the production hold run.
It is not evidence that one ordinary DROP breaks `noOwnPass`.
The failed-replay and return/fix controls now expose returnAccounting violations.
Merger-start-time and replay-ended-notice controls remain distinct from property-breaking tests.
The `production-pending-notice`, `retro-findings-notice` and `refusal-complete` faults have fixed-action behavior tests, not property-breaking tests.
Their approved controls are `productionPendingChecksNoticeTest`, `retroFindingsAfterCloseTellControllerTest` and `missingReviewerPlanAdmittedTest` in `v44_continuation_test.qnt`.
These controls show notice presence versus absence, and admission versus an unlisted refusal; they add no independent monitor.
No unsearched fault gains an exhaustive conclusion from a simulator `ok` result.

## Reductions

The existing reductions and their measured controls are retained below.
`REDUCE_ALL` executes every enabled Legion reaction to quiescence before another actor.
`REDUCE_CHAINS_UNCODED` allows another actor before `acquire`, `lastDone`, `ciNotice` and `close`.
No new composition-specific scheduler replaces these scopes.
Graph actions are offered through the real `otherMoves`/`graphMoves`/`enabledWork` path.
The new fixed-action v44 helpers bind reduction false, so they are distinct evidence.
The CI fixture facades keep the original named Setup, with its own reduction, and use `REDUCE_ALL`.
`deep.qnt` retains each original Setup and uses `REDUCE_CHAINS_UNCODED`.
No earlier state count establishes equality of the current setup union or its seeded draw.

## Bounds

Original Bounds remain: per-step failed reports, CI failures on named tasks, cleanup writes, refused merges, and issue-wide stops, versions and defects.
`MAX_RUNS` is nine writes per step per execution, including pushes during stale-pass replays, not nine lifetime writes.
`writesInRun(s) = writes[s] - writesBeforeRun(s, currentRun)` while lifetime writes and authors remain retained.
`replacementWidth` is one more than the largest ID in the lifetime step domain. Let `W = 10 * replacementWidth`.
The next commit is `runId * W + stepId * 10 + (writesInRun + 1)`.
Decoding uses `(commit % W) / 10`, and `commitAt` locates a lifetime write in its original run.
Run 0 therefore retains historical values such as commit 1 and commit 21.
`ordinaryRunRestoresWriteBudgetAndSeparatesCommitIdsTest` exhausts run 0 and makes a distinct tenth lifetime write in run 1.
The lexicographic measure charges finite requests before request-funded capacity resets.
Its commit potential uses `lifetimeWrites + MAX_RUNS - writesInRun`.
Source reasoning about that finite measure is not a simulator proof.
If required work reaches the per-execution write bound, completion can report a counterexample rather than suppressing it.
The implementation is in workflow.qnt's `commitStride`, `nextCommit`, `commitAt`, `ordinaryRun` and `measure`.
The version API keeps its separate one-extra-task and fixed-StepDef candidate bound.
Composition adds finite request, approval, observation, reminder, archival, session-loss, cutover, resume and parkable-child inputs.
Bounds also supply fixed `reviewCap` and `hookEvery` settings, with defaults 3 and 5.
Continuation causes reserve bounded dormant tasks through `nextChanges` and `defaultNextWork`.
Each named fixture retains its own original Bounds and inputs.
The interruption-defect fixture sets only `defects = 1` and `versions = 1` above `noBounds`, with `reviewCap = 3` and `hookEvery = 5`.
Its required repair uses the existing one-extra-original-task slot. It does not widen that bound or create a next generation.
The family remains 16,377 plans with no parts.
The unchanged corpus remains fourteen inputs from twelve issues.
No input corpus plan was rewritten as a new foreign-composition example.

## The root spec's requirements

The clause map retains the original root-v44 inventory and adds the R32 delta of dispatch://INFRA-3570/spec at approved version 45, the R33 delta at approved version 48, the V49 delta of R13, R24 and R27 at approved version 49, and the V50 delta of R6 and two sentences of the Design part “Where it runs” at approved version 50, the current target.
The original v44 source body SHA-256 remains `3a447d2d8ed45f03de7021f179a880539be0fa64b738bcb782f0db4edf2a5fac`.
Its 812 stable IDs retain their original slices: 555 requirement clauses and 257 operational Design clauses.
A split clause retains its parent sentence's conditions. Read the cited sentence when the quote starts mid-sentence.
The source inventory is not an implementation verdict. Each row distinguishes monitored behavior, behavior without an independent monitor, external mechanisms and remaining domain findings.
No test or coverage gate is added for this prose.

A source ID `R22.L151.S6.C1` means requirement R22, line 151, sentence 6, clause 1 of that exact approved body.
The 169 original supplemental Design IDs also retain their v44 line anchors.
R32 uses the separate `V45.R32` namespace below: 24 new normative clause IDs and eight consequence-mapping row IDs.
R33 uses the separate `V48.R33` namespace below: 22 new normative clause IDs, with no consequence-mapping rows.
The V49 delta uses the separate `V49.R13`, `V49.R24` and `V49.R27` namespaces below: 15 new normative clause IDs for the sentences that v49 adds or changes in three paragraphs, with no consequence-mapping rows.
The V50 delta uses the separate `V50.R6` and `V50.D-RUN` namespaces below: one requirement clause ID for the sentence that v50 adds to R6, and two operational Design clause IDs for the two sentences that it changes in the pod-line paragraph, with no consequence-mapping rows.
These additions do not renumber the original 981 rows or change the original counter's expected counts.
The existing original-row counter checks those 981 rows only. R32's 32 rows are counted separately.
R33's 22 rows are counted separately from both.
The V49 delta's 15 rows are counted separately from all three, and the V50 delta's 3 rows separately from all four.
Root v49 replaces the original rows `R13.L111.S11.C1`–`R13.L111.S18`, `R24.L165.S4`–`R24.L165.S5` and `R27.L181.S8.C1`–`R27.L181.S9`.
Root v50 replaces the supplemental rows `D-RUN.L301.S4` and `D-RUN.L301.S6`, and adds one sentence to R6 after the sentence of `R6.L63.S8.C1`–`R6.L63.S8.C2`.
They stay verbatim and in order as v44 source history, with a note before each of their tables.
Design prefixes identify “Waits in a circle” (D-WAITS), “When an issue is done, and a defect after the last step” (D-DONE), and “One work graph, issue and task views” (D-GRAPH).
Action/helper symbols are in workflow.qnt unless prefixed otherwise.
`targets`, `original`, `resolveWork`, `issueDefs`, `composedPlan`, `blockedEvents`, `waitCycleWith`, `waitCycle`, `mergesBy`, `repositoryMerges`, `repositoryPlan`, `workIssue` and `workRepository` are in plan_form.qnt.
A fault column names the single DROP rule, not a claim of a completed checker run.
The current fault catalog and its tests are described above. A dash means no single planted fault exists, not a passing control.
Finding codes refer to the source limitations below. They are not permitted gaps or approved omissions.


### R1

| Exact clause ID and quote | Actual action/helper | Independent property | Planted fault | Source verdict / external proof |
| --- | --- | --- | --- | --- |
| `R1.L43.S1.C1` — The owner of an issue states the tasks of the issue in its plan | Plan.tasks / TaskDef.needs / initSetup / proposeVersion | startOrder, versionReferences | start-needs, version-references | Plan values represent the selected input. Document lookup is external [v-change]. |
| `R1.L43.S1.C2` — gives Legion the plan at one version | Plan.tasks / TaskDef.needs / initSetup / proposeVersion | startOrder, versionReferences | start-needs, version-references | Plan values represent the selected input. Document lookup is external [v-change]. |
| `R1.L43.S2` — A task says which tasks it needs. | Plan.tasks / TaskDef.needs / initSetup / proposeVersion | startOrder, versionReferences | start-needs, version-references | Plan values represent the selected input. Document lookup is external [v-change]. |
| `R1.L43.S3.C1` — The owner is the planner | Proposal.owner / versionRefusals / authority / doProposeVersion | versionOwned | version-task-owner | The selected Plan is owner-provided input, not an implicit planner phase. Planning text uses [v-guidance]. |
| `R1.L43.S3.C2` — it writes the tasks, what each task needs and what each must deliver | External mechanism | — | — | External: owner planning and task wording. [v-guidance] |
| `R1.L43.S3.C3` — a planner step runs only where the steps of a task name one, as the default steps do (R5) | enter / acquire / settle | onlyAllowedStarts | group-reported | StepDef contains only selected steps. The planner is Other, not an implicit runtime phase. |

### R2

| Exact clause ID and quote | Actual action/helper | Independent property | Planted fault | Source verdict / external proof |
| --- | --- | --- | --- | --- |
| `R2.L47.S1.C1` — A task states its steps in order | enter / acquire / settle | onlyAllowedStarts | group-reported | Stated |
| `R2.L47.S1.C2` — each step names a role | enter / acquire / settle | onlyAllowedStarts | group-reported | Stated |
| `R2.L47.S2` — Steps that the plan joins run together on one head (R25). | enter / acquire / settle | onlyAllowedStarts | group-reported | Group base is pinned by enter. Same-key agents serialize. |
| `R2.L47.S3` — The text of the task says what each step must do. | External mechanism | — | — | External: task wording. [v-steps] |

### R3

| Exact clause ID and quote | Actual action/helper | Independent property | Planted fault | Source verdict / external proof |
| --- | --- | --- | --- | --- |
| `R3.L51.S1` — A role is a type of work, a model, and a prompt in the style of Legion's role prompts. | External mechanism | — | — | External: prompt composition and deployment role configuration. RoleDef/model admission is stated by declarationRefusals, monitored by onlyAllowedStarts, fault declaration-admission. [v-own-role] |
| `R3.L51.S2` — The deployment gives a set of roles. | External mechanism | — | — | External: prompt composition and deployment role configuration. RoleDef/model admission is stated by declarationRefusals, monitored by onlyAllowedStarts, fault declaration-admission. [v-own-role] |
| `R3.L51.S3` — An owner can define a role in its plan, with a model that the deployment lists. | External mechanism | — | — | External: prompt composition and deployment role configuration. RoleDef/model admission is stated by declarationRefusals, monitored by onlyAllowedStarts, fault declaration-admission. [v-own-role] |
| `R3.L51.S4.C1` — Legion's list of types starts with design, planning, implementation, testing and review | External mechanism | — | — | External: type labels and recording. Role folds non-implementation/non-attesting types into Other. [v-own-role] |
| `R3.L51.S4.C2` — a deployment can add types | External mechanism | — | — | External: type labels and recording. Role folds non-implementation/non-attesting types into Other. [v-own-role] |
| `R3.L51.S5` — Legion records the type. | External mechanism | — | — | External: type labels and recording. Role folds non-implementation/non-attesting types into Other. [v-own-role] |
| `R3.L51.S6` — It uses the type for five things only. | Role / firstOf / lastOf / ownReturn / expectedRetroAgent | onlyAllowedStarts, oneRetroPerMerge | return-destination, fix-eligible, retro-agent | Return/fix/retro selection is modeled. Previous review commit and repository merge check use [v-review-range] [v-merge]. |
| `R3.L51.S7` — These are the returns of R7, the fix of R7a, the commit of R11, the retro of R13, and a repository's merge check. | Role / firstOf / lastOf / ownReturn / expectedRetroAgent | onlyAllowedStarts, oneRetroPerMerge | return-destination, fix-eligible, retro-agent | Return/fix/retro selection is modeled. Previous review commit and repository merge check use [v-review-range] [v-merge]. |
| `R3.L51.S8` — dispatch://INFRA-4192 defines that check. | External mechanism | — | — | External: repository merge-check implementation. [v-merge] |

### R4

| Exact clause ID and quote | Actual action/helper | Independent property | Planted fault | Source verdict / external proof |
| --- | --- | --- | --- | --- |
| `R4.L55.S1` — When Legion starts a step, the agent gets the prompt of its role and the task of that step. | External mechanism | — | — | External: actual launch prompt and reports in task text. [v-steps] |
| `R4.L55.S2` — The task names the issue and the working copy of the task. | External mechanism | — | — | External: actual launch prompt and reports in task text. [v-steps] |
| `R4.L55.S3` — It holds the text of the task block and what the steps before it reported. | External mechanism | — | — | External: actual launch prompt and reports in task text. [v-steps] |
| `R4.L55.S4` — After a return, it holds the report of the failed step. | External mechanism | — | — | External: actual launch prompt and reports in task text. [v-steps] |
| `R4.L55.S5` — The task of an implementation step also holds each check that a CI job runs and that fails at the head. | External mechanism | — | — | External: fix/failed-CI launch payload and working-copy paths. [v-fix] |
| `R4.L55.S6` — The task of a fix (R7a) names the working copy of the fix, in place of that of the task. | External mechanism | — | — | External: fix/failed-CI launch payload and working-copy paths. [v-fix] |
| `R4.L55.S7` — It also holds the check that failed, the head where it failed, and the name of its CI job. | External mechanism | — | — | External: fix/failed-CI launch payload and working-copy paths. [v-fix] |
| `R4.L55.S8` — It holds the address of the job's page on GitHub, which shows the job's log, where Dispatch has one. | External mechanism | — | — | External: fix/failed-CI launch payload and working-copy paths. [v-fix] |
| `R4.L55.S9` — The task of a step that starts while a fix runs or waits names that fix and its check. | External mechanism | — | — | External: fix/failed-CI launch payload and working-copy paths. [v-fix] |

### R5

| Exact clause ID and quote | Actual action/helper | Independent property | Planted fault | Source verdict / external proof |
| --- | --- | --- | --- | --- |
| `R5.L59.S1` — The deployment sets the default steps of each project. | External mechanism | — | — | External: deployment settings and selected-document retrieval. [v-steps] |
| `R5.L59.S2` — Legion reads the plan when the work of an issue starts. | External mechanism | — | — | External: deployment settings and selected-document retrieval. [v-steps] |
| `R5.L59.S3` — With no plan from its owner at that time, the issue has one task with the default steps. | gen/plans.ts DEFAULT_STEPS / examples.defaultPlan / initSetup | onlyAllowedStarts | declaration-admission | The supplied plan represents defaults. No issue admission lookup occurs in Quint [v-steps]. |
| `R5.L59.S4` — A task with no steps and no sub-owner gets them too. | gen/plans.ts DEFAULT_STEPS / examples.defaultPlan / initSetup | onlyAllowedStarts | declaration-admission | The supplied plan represents defaults. No issue admission lookup occurs in Quint [v-steps]. |
| `R5.L59.S5` — The first default is today's sequence up to the owner's acceptance, with the tester and the reviewer together (R25). | enter / acquire / settle | onlyAllowedStarts | group-reported | examples.defaultPlan pins tester+reviewer at position 2. |

### R6

Root v50 adds one sentence to R6, at line 65, after its sentence S8: `V50.R6.L65.S9` in “V50 — a fresh agent for another backend or role (R6), and the pod line's prompt parts” below.
The rows below keep their exact text and mapping at root v50: `R6.L63.S1`–`R6.L63.S8.C2` are sentences S1–S8 of line 65, and `R6.L63.S9` is its sentence S10.

| Exact clause ID and quote | Actual action/helper | Independent property | Planted fault | Source verdict / external proof |
| --- | --- | --- | --- | --- |
| `R6.L63.S1` — Each step can name a key for its agent. | assigned / declaredAgent / agent / subst / acquire | oneStepPerAgent, identity | agent-free, session-authorship | Numeric assigned sessions encode key selection. No monitor independently proves same-key assignment. |
| `R6.L63.S2` — Steps with one key have one agent, in one session, in any tasks of the plan. | assigned / declaredAgent / agent / subst / acquire | oneStepPerAgent, identity | agent-free, session-authorship | Numeric assigned sessions encode key selection. No monitor independently proves same-key assignment. |
| `R6.L63.S3` — A step with no key gets a fresh agent. | assigned / declaredAgent / agent / subst / acquire | oneStepPerAgent, identity | agent-free, session-authorship | Numeric assigned sessions encode key selection. No monitor independently proves same-key assignment. |
| `R6.L63.S4` — A step keeps its agent when its task returns to it. | assigned / declaredAgent / agent / subst / acquire | oneStepPerAgent, identity | agent-free, session-authorship | Numeric assigned sessions encode key selection. No monitor independently proves same-key assignment. |
| `R6.L63.S5.C1` — An agent does one step at a time | freeExcept / freeForStep / acquire / runFix | oneStepPerAgent | agent-free, v-serialize-joined | Stated |
| `R6.L63.S5.C2` — a step waits while its agent does another step | freeExcept / freeForStep / acquire / runFix | oneStepPerAgent | agent-free, v-serialize-joined | Stated |
| `R6.L63.S6.C1` — The key `owner` names the owner of the task | ownerKeyed / baseAgent / acquire / authority | handoverAndClaims | owner-key-current | First acquisition resolves the current manager. A bound step keeps that worker across later handovers. |
| `R6.L63.S6.C2` — which then does the step itself | ownerKeyed / baseAgent / acquire / authority | handoverAndClaims | owner-key-current | `ownerKeyedStepRunsByCurrentOwnerTest` covers first acquisition after handover. |
| `R6.L63.S7` — The session of a keyed agent can be lost, so that no store holds it. | loseSession / canLoseSession / agent | identity | lost-session-notice, session-authorship | Stated |
| `R6.L63.S8.C1` — Legion then starts a fresh agent for that key | loseSession / canLoseSession / agent | identity | lost-session-notice, session-authorship | Stated |
| `R6.L63.S8.C2` — tells the owner of the task, as today | loseSession / canLoseSession / agent | identity | lost-session-notice, session-authorship | Stated |
| `R6.L63.S9` — Where the agent of a step that attests made a commit in an implementation step of the change that the step judges, the step gets a fresh agent (R24). | proposedAgent / baseAgent / resubstitute / replacementWidth / acquire | noOwnPass, completion | v-substitute, resubstitute-current, resubstitute-disjoint | The current agent is checked again. Replacement ranges are disjoint even for step zero after session loss. |

### R7

| Exact clause ID and quote | Actual action/helper | Independent property | Planted fault | Source verdict / external proof |
| --- | --- | --- | --- | --- |
| `R7.L67.S1` — The agent of a step reports that the step ended. | doPass / doReportFailure | onlyAllowedStarts | return-destination | Reports are abstract inputs. Actual report authorization is external [v-return]. |
| `R7.L67.S2` — A step of the type testing passed when each check of its task that no CI job runs passes at the head it tested. | External mechanism | — | — | External: Dispatch derives individual non-CI check states. Quint consumes one verdict per testing step. [v-fix] |
| `R7.L67.S3` — Otherwise it failed. | External mechanism | — | — | External: Dispatch derives individual non-CI check states. Quint consumes one verdict per testing step. [v-fix] |
| `R7.L67.S4` — Legion reads these states as Dispatch publishes them. | External mechanism | — | — | External: Dispatch derives individual non-CI check states. Quint consumes one verdict per testing step. [v-fix] |
| `R7.L67.S5` — The agent of any other step reports that the step passed or failed. | doPass / doReportFailure | onlyAllowedStarts | return-destination | Reports are abstract inputs. Actual report authorization is external [v-return]. |
| `R7.L67.S6` — Legion starts the next step when a step passed, also while a fix runs or waits (R7a). | enter / acquire / settle | onlyAllowedStarts | group-reported | Stated |
| `R7.L67.S7` — A task is done when four things hold at the head of the task. | targets / certificateRun / attestedRun / mergerStarts / broken | attestedDone, attestedMerge, lastStepPass | all-attesters, refuse-steps-and-owner | The independent transition audit reads final declared reports, not finish guards. Actual non-CI check scope uses [v-checks-scope]. |
| `R7.L67.S8.C1` — Its last step passed there | lastAtHead / staleSteps / confirm / broken | lastStepPass | refuse-steps-and-owner | ignoredDeclaredTesterTest reaches Done with the unchanged declared Tester Idle/noRep and records the violation. |
| `R7.L67.S8.C2` — no later change of its work made that pass stale (R24) | lastAtHead / staleSteps / confirm / broken | lastStepPass | last-at-head, v-confirm-stale | lastStepCurrentHeadAuditTest and joinedLastStepReportAuditTest test newly-Done audit inputs at reached completion boundaries; no last-at-head mutation kill is claimed. |
| `R7.L67.S9` — Each step that attests it gave it a current pass at a head that holds the head of the task (R24). | targets / certificateRun / attestedRun / requiredAt | attestedDone, attestedMerge | all-attesters | Pass target and reporter carry run IDs. |
| `R7.L67.S10` — Each `before_merge` check of the branch of the task reads yes there (R27). | External mechanism | — | — | External: Dispatch branch/head check comparison. An aggregate testing verdict is not a per-check monitor. [v-checks-scope] |
| `R7.L67.S11` — No fix runs or waits. | finishChecks / fix | doneStays | no-open-fix | Stated |
| `R7.L67.S12` — Each check that a CI job runs must also pass at that head. | currentCi / finishChecks | completionOnFixtures | current-ci | Stated |
| `R7.L67.S13` — Where its work merges to main (R12), it is done when that merge is on main. | lastDone / doMerge | mergeOrder | separate-merge | Stated |
| `R7.L67.S14` — A done task does not return. | resetTarget / doneRuns / runBoundary / RunRecord | doneStays | preserve-done, run-history | A new ordinary run is an explicit closed-unmerged request boundary, not mutation of its retired Done execution. |
| `R7.L67.S15.C1` — It keeps the verdicts that it was done with | doReportFailure / liveTargets | completion, attestedMerge | v-late-defect, fail-records-verdicts | Stated |
| `R7.L67.S15.C2` — a later failure of a step that attests it is a defect of the issue (R22) | doReportFailure / liveTargets | completion, attestedMerge | v-late-defect, fail-records-verdicts | Stated |
| `R7.L67.S16` — Legion records that defect. | doReportFailure / liveTargets | completion, attestedMerge | v-late-defect, fail-records-verdicts | Stated |
| `R7.L67.S17` — A report that fails only tasks that are done counts as a pass of its step. | doReportFailure / liveTargets | completion, attestedMerge | v-late-defect, fail-records-verdicts | Stated |
| `R7.L67.S18` — Legion starts a task when each task that it needs passed its last step. | startTask / needsAllow / inputHead | startOrder | start-needs | Stated |
| `R7.L67.S19.C1` — Where a task that it needs merges by itself, a task that attests that task starts then too | startTask / needsAllow / inputHead | startOrder | start-needs | Stated |
| `R7.L67.S19.C2` — any other task starts when that merge is on main | startTask / needsAllow / inputHead | startOrder | start-needs | Stated |
| `R7.L67.S20` — A task that merges by itself merges only once each step that attests it and its last step have a current pass at its head (R24). | certificateRun / attestedRun / mergerStarts / lastAtHead / broken | attestedDone, attestedMerge, lastStepPass | all-attesters, refuse-steps-and-owner | The newly-Done audit includes merge transitions and every member of the final joined group. |
| `R7.L67.S21` — A task that needs a step that attests starts from the head that the step passed (R24). | startTask / inputHead / earlySatisfied | attestedMerge | v-adopt-head | Stated |
| `R7.L67.S22` — When a step failed, Legion returns the task to an earlier step, as it returns an issue to an earlier phase today. | localReturn / ownReturn / settle / resetTarget | onlyAllowedStarts | return-destination, v3-return-together | Stated |
| `R7.L67.S23` — That step is the one that the report of the failed step names. | localReturn / ownReturn / settle / resetTarget | onlyAllowedStarts | return-destination, v3-return-together | Stated |
| `R7.L67.S24` — With none named, it is the first step of the type implementation before the failed step. | localReturn / ownReturn / settle / resetTarget | onlyAllowedStarts | return-destination, v3-return-together | Stated |
| `R7.L67.S25.C1` — When that step runs or waits as a fix, Legion gives the report to the fix | resetTarget / groupReturn / Fix.held / Fix.reviews / afterFix | returnAccounting | return-waits-fix, deferred-review | The approved-text outcome audit detects the dropped return rule. Deferred review reports also have a direct causal-record audit. |
| `R7.L67.S25.C2` — starts no step | resetTarget / groupReturn / Fix.held / afterFix | onlyAllowedStarts, returnAccounting | return-waits-fix | `faults_v44_test.qnt::returnWaitsFixDroppedTest` passed locally with its original endpoint, exact returnAccounting violation and explicit property assertion. |
| `R7.L67.S26` — A return to another step waits until the fix ended (R7a). | resetTarget / groupReturn / Fix.held / afterFix | returnAccounting | return-waits-fix, deferred-review | The approved-text return audit detects the lost fix return. Causal review records survive the barrier and count at its shared return. |
| `R7.L67.S27` — A failed step that attests other tasks returns each task that it names instead (R24). | localReturn / ownReturn / settle / resetTarget | onlyAllowedStarts | return-destination, v3-return-together | Stated |
| `R7.L67.S28` — A failed step that attests its own task returns it as R24 says. | localReturn / ownReturn / settle / resetTarget | onlyAllowedStarts | return-destination, v3-return-together | Stated |
| `R7.L67.S29` — Where R24 gives it no step to return to, the task goes on. | ownReturn / replayOnward / settleOutcome / returnBroken | returnAccounting | rerun-failure-goes-on | The approved-text outcome audit detects the missing replay return. It is not an independent derivation of the destination. `faults_v44_test.qnt::rerunFailureGoesOnDroppedTest` passed in the local catalog-migration run. |
| `R7.L67.S30.C1` — A task with no such step and no task to return stops | stopOne / settleGroup | completion, noSilentStuck | return-destination | Completion observes a stopped present task with a notice. It does not validate exact notice recipients. |
| `R7.L67.S30.C2` — Legion tells the owner of the task | stopOne / settleGroup | completion, noSilentStuck | return-destination | Completion observes a stopped present task with a notice. It does not validate exact notice recipients. |
| `R7.L67.S31.C1` — Legion counts the returns of each task | settleOutcome / afterFixOutcome / countReturns | returnAccounting | return-counts | `returns` counts tasks in each settlement outcome once. |
| `R7.L67.S31.C2` — it stops no task for a count | countReturns / returnBroken | returnAccounting | returns-never-stop | `joinedReturnCountsOnceTest` retains Run at the configured threshold. |
| `R7.L67.S32.C1` — At the counts that the deployment sets, Legion tells the owner of the task | countReturns / thresholds / Bounds.reviewCap | returnAccounting | return-counts | Review-cap and hook firings are abstract threshold effects. Actual message delivery uses [v-return]. |
| `R7.L67.S32.C2` — prompts the agents of the task, as today | countReturns / thresholds / Bounds.hookEvery | returnAccounting | return-counts | Prompt wording and role-topic delivery use [v-return]. |
| `R7.L67.S33` — A stopped task starts again at its first step when its owner changes it (R16). | restartTasks / doRestart / doProposeVersion | restartable | action-restart | Stated |
| `R7.L67.S34` — Only Legion starts a step. | enter / acquire / settle | onlyAllowedStarts | group-reported | Only startTask/enter/confirm make steps Ready. API actor authorization is external [v-steps]. |

### R7a

| Exact clause ID and quote | Actual action/helper | Independent property | Planted fault | Source verdict / external proof |
| --- | --- | --- | --- | --- |
| `R7a.L71.S1` — The head of a task is the newest commit on its branch. | Head / readHead / commitOf | noLostWork | disposition-required | A head is a finite commit set, not actual Git [v-fix]. |
| `R7a.L71.S2` — A check that a CI job runs is a check whose block names that job in its `ci_check` attribute. | External mechanism | — | — | External: CI job mapping and Dispatch event interpretation. [v-fix-end] |
| `R7a.L71.S3` — Such a check fails at a head when its job ended there without a pass, by the states that Dispatch publishes. | External mechanism | — | — | External: CI job mapping and Dispatch event interpretation. [v-fix-end] |
| `R7a.L71.S4` — When it fails at the head of a task, Legion starts the first implementation step of the task again if three conditions hold. | fixEligible / startFix / runFix / afterFix | onlyAllowedStarts, oneFixPerHead, fixAlone | fix-eligible, fix-once, fix-only-push, fix-drained | Stated |
| `R7a.L71.S5` — The task runs and is not done. | fixEligible / startFix / runFix / afterFix | onlyAllowedStarts, oneFixPerHead, fixAlone | fix-eligible, fix-once, fix-only-push, fix-drained | Stated |
| `R7a.L71.S6` — A step after its first implementation step runs or waits, or its last step passed. | fixEligible / startFix / runFix / afterFix | onlyAllowedStarts, oneFixPerHead, fixAlone | fix-eligible, fix-once, fix-only-push, fix-drained | Stated |
| `R7a.L71.S7` — No implementation step of the task runs or waits. | fixEligible / startFix / runFix / afterFix | onlyAllowedStarts, oneFixPerHead, fixAlone | fix-eligible, fix-once, fix-only-push, fix-drained | Stated |
| `R7a.L71.S8` — This run is a fix. | fixEligible / startFix / runFix / afterFix | onlyAllowedStarts, oneFixPerHead, fixAlone | fix-eligible, fix-once, fix-only-push, fix-drained | Stated |
| `R7a.L73.S1.C1` — A fix is a new attempt of its step | startFix / runFix / agent / freeExcept | oneStepPerAgent, oneFixPerHead | agent-free, fix-once | Notice payload and attempt records use external checks [v-fix] [v-fix-end]. |
| `R7a.L73.S1.C2` — it keeps the agent of that step (R6) | startFix / runFix / agent / freeExcept | oneStepPerAgent, oneFixPerHead | agent-free, fix-once | Notice payload and attempt records use external checks [v-fix] [v-fix-end]. |
| `R7a.L73.S2` — It starts at once, except where its agent does another step. | startFix / runFix / agent / freeExcept | oneStepPerAgent, oneFixPerHead | agent-free, fix-once | Notice payload and attempt records use external checks [v-fix] [v-fix-end]. |
| `R7a.L73.S3.C1` — It then waits until that step ended, as R6 says | startFix / runFix / agent / freeExcept | oneStepPerAgent, oneFixPerHead | agent-free, fix-once | Notice payload and attempt records use external checks [v-fix] [v-fix-end]. |
| `R7a.L73.S3.C2` — Legion tells that agent of it at once | startFix / runFix / agent / freeExcept | oneStepPerAgent, oneFixPerHead | agent-free, fix-once | Notice payload and attempt records use external checks [v-fix] [v-fix-end]. |
| `R7a.L73.S4` — The fix works in a working copy of its own, made from the head of the task. | External mechanism | — | — | External: separate working copy. [v-fix] |
| `R7a.L73.S5` — It pushes its commits to the branch of the task. | doEndFix / graph.authors / writes | noLostWork | disposition-required | Commit sets abstract actual pushes [v-fix]. |
| `R7a.L73.S6` — No other step pushes there while the fix runs. | canPass / fix | fixAlone | fix-only-push | Stated |
| `R7a.L75.S1` — While a fix runs or waits, Legion tells the agent of each other step of the task of the fix and its check. | External mechanism | — | — | External: role behavior, messages, job log analysis and retry decision. v-fix separately checks launch payload and ordering. [v-fix-judge] |
| `R7a.L75.S2.C1` — Each such step leaves that failure to the fix | External mechanism | — | — | External: role behavior, messages, job log analysis and retry decision. v-fix separately checks launch payload and ordering. [v-fix-judge] |
| `R7a.L75.S2.C2` — its report does not fail for it | External mechanism | — | — | External: role behavior, messages, job log analysis and retry decision. v-fix separately checks launch payload and ordering. [v-fix-judge] |
| `R7a.L75.S3.C1` — A later step at that head gets the report of the fix (R4) | External mechanism | — | — | External: role behavior, messages, job log analysis and retry decision. v-fix separately checks launch payload and ordering. [v-fix-judge] |
| `R7a.L75.S3.C2` — it leaves that failure to the fix too | External mechanism | — | — | External: role behavior, messages, job log analysis and retry decision. v-fix separately checks launch payload and ordering. [v-fix-judge] |
| `R7a.L75.S4.C1` — The agent of the fix reads the log of the failed job | External mechanism | — | — | External: role behavior, messages, job log analysis and retry decision. v-fix separately checks launch payload and ordering. [v-fix-judge] |
| `R7a.L75.S4.C2` — decides whose failure it is | External mechanism | — | — | External: role behavior, messages, job log analysis and retry decision. v-fix separately checks launch payload and ordering. [v-fix-judge] |
| `R7a.L75.S5` — A failure outside the change gets no commit. | External mechanism | — | — | External: role behavior, messages, job log analysis and retry decision. v-fix separately checks launch payload and ordering. [v-fix-judge] |
| `R7a.L75.S6` — It gets at most the one more run of the job that the role texts allow for each head (dispatch://INFRA-1303/spec#b-a123c03e-6a20-4780-ae29-edb763cf3be1). | External mechanism | — | — | External: role behavior, messages, job log analysis and retry decision. v-fix separately checks launch payload and ordering. [v-fix-judge] |
| `R7a.L77.S1` — While an implementation step runs or waits, Legion gives its agent each failure at the head of the task. | ciReport / Fix.checks / checksOf | oneFixPerHead | fix-delivers | Check identities are independent. Launch text for the ordinary implementation step uses [v-fix]. |
| `R7a.L77.S2` — This holds for its first run and for a fix. | ciReport / startFix / Fix.checks | oneFixPerHead | fix-delivers | `twoChecksFixedByOneCommitTest` delivers the second failure while the fix waits. Actual payload uses [v-fix]. |
| `R7a.L77.S3` — Legion starts at most one fix for each check at each head. | startFix / fixedAt / ciReport / normalize | oneFixPerHead | fix-once, fix-delivers | `noCommitRerunKeepsChecksApartTest` retains separate reservations and notices for checks 0 and 100. |
| `R7a.L77.S4.C1` — A failure while Legion runs the retro or the merge starts no fix | fixEligible / atMerge | onlyAllowedStarts | fix-eligible | Stated |
| `R7a.L77.S4.C2` — the merger decides as R13 says | External mechanism | — | — | External: merger retry and return decision. [v-merge] |
| `R7a.L79.S1` — While a fix runs or waits, the other steps go on as R7 says, at the commit of the working copy of the task. | fixEligible / startFix / runFix / afterFix | onlyAllowedStarts, oneFixPerHead, fixAlone | fix-eligible, fix-once, fix-only-push, fix-drained | Stated |
| `R7a.L79.S2` — A later implementation step waits until the fix ended. | fixEligible / startFix / runFix / afterFix | onlyAllowedStarts, oneFixPerHead, fixAlone | fix-eligible, fix-once, fix-only-push, fix-drained | Stated |
| `R7a.L79.S3` — After a fix ended, Legion starts no step until no other step of the task runs. | fixEligible / startFix / runFix / afterFix | onlyAllowedStarts, oneFixPerHead, fixAlone | fix-eligible, fix-once, fix-only-push, fix-drained | Stated |
| `R7a.L79.S4` — It then acts in the first of these three ways that applies. | fixEligible / startFix / runFix / afterFix | onlyAllowedStarts, oneFixPerHead, fixAlone | fix-eligible, fix-once, fix-only-push, fix-drained | Stated |
| `R7a.L81.S1` — A step failed, and the fix did not get its report. | failFix / afterFixOutcome / groupReturn / earliest | onlyAllowedStarts, returnAccounting | fix-drained, fix-failure | Ordinary unhandled failures and the fix's own verdict enter first-way settlement. |
| `R7a.L81.S2` — That step is the fix, a step whose report names a step other than the fix's, or a step that failed after the fix ended. | failFix / fixFailed / afterFixOutcome | returnAccounting | fix-failure | `failedFixReturnsToNamedStepTest` supplies the fix's failed verdict and destination. |
| `R7a.L81.S3` — Legion returns the task as R7 says, to the earliest step that these reports send it to. | afterFixOutcome / groupReturn / fixStops / earliest / countReturns | onlyAllowedStarts, returnAccounting | fix-failure, return-destination | The return combines ordinary, held and failed-fix destinations; a failed fix that names no step stops the task in both orders (`fixStops`, #drained-fix-failure-completion-finding). |
| `R7a.L81.S4` — Where the fix made new commits, Legion returns the task to the earlier of that step and the step after the fix. | afterFixOutcome / groupReturn / earliest | onlyAllowedStarts, returnAccounting | fix-failure, fix-drained | A pushed fix also contributes its successor position to the earliest destination; with no named step there is no earlier step to compare, so a failed fix that names none stops the task. |
| `R7a.L81.S5` — The task of that step holds the report of each step that ended. | External mechanism | — | — | External: report content in next launch. [v-fix] |
| `R7a.L83.S1` — The fix made new commits, or it got the report of a failed step. | fixEligible / startFix / runFix / afterFix | onlyAllowedStarts, oneFixPerHead, fixAlone | fix-eligible, fix-once, fix-only-push, fix-drained | Stated |
| `R7a.L83.S2` — The steps after the step of the fix run again in order, at the head of the task. | fixEligible / startFix / runFix / afterFix | onlyAllowedStarts, oneFixPerHead, fixAlone | fix-eligible, fix-once, fix-only-push, fix-drained | Stated |
| `R7a.L85.S1.C1` — In each other case, each step keeps its result | fixEligible / startFix / runFix / afterFix | onlyAllowedStarts, oneFixPerHead, fixAlone | fix-eligible, fix-once, fix-only-push, fix-drained | Stated |
| `R7a.L85.S1.C2` — the task goes on as R7 says | fixEligible / startFix / runFix / afterFix | onlyAllowedStarts, oneFixPerHead, fixAlone | fix-eligible, fix-once, fix-only-push, fix-drained | Stated |
| `R7a.L87.S1` — Each act of the first or the second way counts as one return. | afterFixOutcome / countReturns / Fix.reviews | returnAccounting | return-counts, fix-failure, deferred-review | Causal external review reports survive a waiting fix and count at the shared return. |
| `R7a.L87.S2` — The third way counts as none. | afterFixOutcome / countReturns | returnAccounting | return-counts | No-commit/no-report continuation has no returned task. |
| `R7a.L87.S3` — A task whose last step passed waits until each check that a CI job runs passes at its head. | finishChecks / currentCi | completionOnFixtures | current-ci | Stated |
| `R7a.L87.S4` — It waits for a check whose job has not ended there. | finishChecks / currentCi | completionOnFixtures | current-ci | Stated |
| `R7a.L87.S5` — In the same way, the move of R15 of dispatch://INFRA-4843/spec waits for a check of which Legion holds no state yet. | External mechanism | — | — | External: separate design-gate move and missing Dispatch state. [v-fix-end] |
| `R7a.L87.S6` — When one fails there and R7a starts no fix for it, Legion tells the owner of the task. | ciNotice / canCiNotice | No independent monitor | ci-notice-once | Behavior only: the once-per-head guard is stated, but repeated notice counting lacks a property. |
| `R7a.L87.S7` — It tells one time for each check at each head. | ciNotice / canCiNotice | No independent monitor | ci-notice-once | Behavior only: the once-per-head guard is stated, but repeated notice counting lacks a property. |
| `R7a.L87.S8` — Before the retro and the merge, where such a check fails at the head of a task that has no implementation step, no fix can start. | fixEligible / ciNotice / stopOne | completion | v2-ci-stop | Single fault is redundant with told-owner actions. Not a property-breaking fault. |
| `R7a.L87.S9` — Legion then also stops the task, as R7 stops a task with no step to return to. | fixEligible / ciNotice / stopOne | completion | v2-ci-stop | Single fault is redundant with told-owner actions. Not a property-breaking fault. |
| `R7a.L87.S10` — Its owner can start it again with a later version of the plan (R16). | restartTasks / doRestart | restartable | action-restart | Stated |
| `R7a.L87.S11.C1` — During the retro and the merge, the merger decides as R13 says | External mechanism | — | — | External: merger decision. [v-merge] |
| `R7a.L87.S11.C2` — its return of such a task ends in the same stop (R7) | doRefuseMerge / resetTarget / stopOne | completion | return-destination | The no-return endpoint is modeled. |

### R8

| Exact clause ID and quote | Actual action/helper | Independent property | Planted fault | Source verdict / external proof |
| --- | --- | --- | --- | --- |
| `R8.L91.S1` — Tasks that do not need each other run at one time, each in its own working copy. | startTask / needsAllow / inputHead | startOrder | start-needs | Working-copy creation and Git conflicts are external [v-parallel]. |
| `R8.L91.S2.C1` — A task that needs other tasks starts from their joined work | startTask / needsAllow / inputHead | startOrder | start-needs | Working-copy creation and Git conflicts are external [v-parallel]. |
| `R8.L91.S2.C2` — the agent of its first step repairs a join that conflicts | External mechanism | — | — | External: actual conflicting Git join and its repair. [v-nested] |
| `R8.L91.S3` — Agents use the active workflow's assigned execution environment. | External mechanism | — | — | External: assigned execution environment and resource allocation. v-parallel checks one issue pod. [v-unplanned-takeover] |
| `R8.L91.S4` — A canonical child view alone starts no extra pod. | External mechanism | — | — | External: assigned execution environment and resource allocation. v-parallel checks one issue pod. [v-unplanned-takeover] |
| `R8.L91.S5` — Existing work environments are preserved under R31. | External mechanism | — | — | External: assigned execution environment and resource allocation. v-parallel checks one issue pod. [v-unplanned-takeover] |
| `R8.L91.S6` — A task-pod wish does not allocate one (R21). | External mechanism | — | — | External: assigned execution environment and resource allocation. v-parallel checks one issue pod. [v-unplanned-takeover] |

### R9

| Exact clause ID and quote | Actual action/helper | Independent property | Planted fault | Source verdict / external proof |
| --- | --- | --- | --- | --- |
| `R9.L95.S1` — A review or a test can be a step of one task. | targets / certificateRun / attestedRun | attestedDone, attestedMerge | all-attesters | Passes identify their source and target runs. |
| `R9.L95.S2` — It can also be a task of its own that needs other tasks, so that it reads their joined work. | targets / inputBindings / certificateRun / attestedRun | attestedDone, attestedMerge | all-attesters | External attesters retain the work instances they read. |
| `R9.L95.S3` — Either way it attests implementation work (R24). | targets / certificateRun / attestedRun | attestedDone, attestedMerge | all-attesters | A later ordinary run does not inherit an old run's pass. |
| `R9.L95.S4` — The text of such a task says where the test runs and how. | External mechanism | — | — | External: test location and procedure wording. [v-steps] |

### R10

| Exact clause ID and quote | Actual action/helper | Independent property | Planted fault | Source verdict / external proof |
| --- | --- | --- | --- | --- |
| `R10.L99.S1` — A task can name a sub-owner and its canonical child issue as a sub-workflow (R28). | original / issueDefs / initialGraph / admit | identity | canonical-admission, start-reservation | Stated |
| `R10.L99.S2.C1` — The sub-owner writes that workflow's parts | doProposeVersion / canSubReport / authority | versionOwned, childWaitsAndReadiness | version-task-owner, subworkflow-selected | Stated |
| `R10.L99.S2.C2` — selects their plan | doProposeVersion / canSubReport / authority | versionOwned, childWaitsAndReadiness | version-task-owner, subworkflow-selected | Stated |
| `R10.L99.S3.C1` — A part can need other executable work under R29 | resolveAlias / resolveWork / compositionRefusals / composedPlan / waitCycle | composedWaits | composition-resolves, composition-cycle | Nested inline parts use original(source issue, block) at every level. |
| `R10.L99.S3.C2` — can itself be a sub-workflow | resolveAlias / resolveWork / compositionRefusals / composedPlan / waitCycle | composedWaits | composition-resolves, composition-cycle | Nested inline parts use original(source issue, block) at every level. |
| `R10.L99.S4` — A parent reference and the child issue identify the same workflow, not copied plans or separately scheduled work. | original / issueDefs / initialGraph / admit | identity | canonical-admission, start-reservation | Stated |
| `R10.L99.S5` — The sub-owner reports that its work passed. | doSubReport / canSubReport / childReady / receiveHead | childWaitsAndReadiness, completionOnFixtures | parts-done, owner-ready-at-subject | Stated |
| `R10.L99.S6` — Its work is ready when the required parts finished, their work joins and its owner reported that pass, with current attestations as R24 requires. | doSubReport / canSubReport / childReady / receiveHead | childWaitsAndReadiness, completionOnFixtures | parts-done, owner-ready-at-subject | Stated |
| `R10.L99.S7` — The issue's verified completion still follows R22. | canClose(i) / commissionedRefs / graph.checks / looksFor | closeOnlyWhenDone | close-done, close-agreed, close-included | Automatic close uses the issue's current and commissioned executions, checks and actual-merge looks. |
| `R10.L99.S8` — Outside tasks may need specific executable parts instead of always waiting for the whole sub-workflow. | resolveAlias / resolveWork / compositionRefusals / composedPlan / waitCycle | composedWaits | composition-resolves, composition-cycle | Stated |

### R11

| Exact clause ID and quote | Actual action/helper | Independent property | Planted fault | Source verdict / external proof |
| --- | --- | --- | --- | --- |
| `R11.L103.S1` — Legion gives a review step the commit that the review before it on that task read. | External mechanism | — | — | External: launch supplies previous review commit. Rep.rd is not a previous-review launch parameter. [v-review-range] |

### R12

| Exact clause ID and quote | Actual action/helper | Independent property | Planted fault | Source verdict / external proof |
| --- | --- | --- | --- | --- |
| `R12.L107.S1` — The work of an issue merges to main as one change or as several, as its plan says. | repositoryMerges / mergesItself / canMerge / doMerge | mergeOrder | separate-merge, merge-needs | Canonical issue metadata determines effective repository boundaries. |
| `R12.L107.S2` — The work of a task merges when the task says so. | repositoryMerges / mergesItself / canMerge / doMerge | mergeOrder | separate-merge, merge-needs | Explicit merge choices remain part of the selected definition. |
| `R12.L107.S3` — It also merges when the task is of the top level and no other task needs it. | repositoryMerges / repositoryPlan / mergesItself | mergeOrder | separate-merge | Foreign repository consumers read revisions rather than carrying the producer's history. |
| `R12.L107.S4` — A merge holds the work of its task that is not on main. | mergeRecord / doMerge / mainSet | mergeOrder | merge-needs, repository-subjects | Actual delivered commits and task/run subjects are retained in MergeRecord. |
| `R12.L107.S5` — An issue is done when each of its tasks is done and the checks of its goal have passed (R22). | canClose(i) / commissionedRefs / graph.checks / looksFor | closeOnlyWhenDone | close-done, close-agreed, close-included | Automatic close is per issue, not a global allDone predicate. |

### R13

Root v49 replaces the forward-merge rule of rows `R13.L111.S11.C1`–`R13.L111.S18` below.
They keep their v44 text and mapping as source history. Their read of a resolution, recorded as an approving review of the new head, and their per-check rerun are no current obligation.
The current rule is `V49.R13.L113.S11.C1`–`V49.R13.L113.S15`, in “V49 — a forward merge of main (R13, R24 and R27)” below.
`R13.L111.S10` and `R13.L111.S19`–`R13.L111.S25` keep their exact text at root v49, as sentences S10 and S16–S22 of line 113.
The verdict cell of `R13.L111.S10` and `R13.L111.S19`–`R13.L111.S22` still names v44's conflict resolution, approving review and per-check rereads. At v49 a forward merge needs no Legion read of its resolution, no new approval and no rerun of a check by a step; a review that the repository requires stays required (`V49.R13.L113.S15`).

| Exact clause ID and quote | Actual action/helper | Independent property | Planted fault | Source verdict / external proof |
| --- | --- | --- | --- | --- |
| `R13.L111.S1` — Legion itself runs a retro and a merge for each task that merges. | lastDone / doMerge / retros | oneRetroPerMerge | merge-retro | Stated |
| `R13.L111.S2.C1` — Neither is a step of a plan | lastDone / doMerge / retros | oneRetroPerMerge | merge-retro | Stated |
| `R13.L111.S2.C2` — no plan leaves them out | lastDone / doMerge / retros | oneRetroPerMerge | merge-retro | Stated |
| `R13.L111.S3` — The last step of the task, which is the owner's acceptance where the task has one, starts the merger and the retro at the same time, once each step that attests the task has a current pass at its head (R24). | mergerStarts / canLastDone / lastDone | No independent monitor | merger-at-attested | Behavior only: the start-time property is missing. |
| `R13.L111.S4` — A task has one retro. | lastDone / retros | oneRetroPerMerge | v2-retro-once | Stated |
| `R13.L111.S5` — A later pass of its last step, after GitHub refused its merge, starts the merger alone. | lastDone / retros | oneRetroPerMerge | v2-retro-once | Stated |
| `R13.L111.S6` — No other step runs between that step and the merger, except a step whose pass went stale while the task waits at its merge (R24). | confirm / probeBack / takeHead / finishChecks | completion, attestedMerge | v-confirm-stale, v-adopt-head | Actual Git forward merges remain external [v-merge]. |
| `R13.L111.S7` — A pass goes stale there when the merger takes into the task's work a new head of a task that it needs, as it takes a forward merge of main. | confirm / probeBack / takeHead / finishChecks | completion, attestedMerge | v-confirm-stale, v-adopt-head | Actual Git forward merges remain external [v-merge]. |
| `R13.L111.S8.C1` — That step runs again at the new head while the task stays at its merge | confirm / probeBack / takeHead / finishChecks | completion, attestedMerge | v-confirm-stale, v-adopt-head | Actual Git forward merges remain external [v-merge]. |
| `R13.L111.S8.C2` — the merger merges once it passed again | confirm / probeBack / takeHead / finishChecks | completion, attestedMerge | v-confirm-stale, v-adopt-head | Actual Git forward merges remain external [v-merge]. |
| `R13.L111.S9.C1` — The retro moves no work back | endRetro / reportDefect / canMerge / canClose | oneRetroPerMerge, verificationLifecycle | merge-retro, defect-exclusive | Findings become named causes, not returns of the completed task. |
| `R13.L111.S9.C2` — it holds neither the merge nor the close | retroRunning / endRetro / canMerge / canClose | oneRetroPerMerge | retro-agent | `retroByLastImplementersCurrentAgentTest` merges while its retro runs. The close guard does not read retroRunning. |
| `R13.L111.S10` — A forward merge of main after that step moves no work back. | External mechanism | — | — | External: GitHub/merger decisions, conflict resolution, approving review and per-check rereads at an actual merged-forward head. [v-merge] |
| `R13.L111.S11.C1` — Where it resolved no conflict, it needs no new approval | External mechanism | — | — | External: GitHub/merger decisions, conflict resolution, approving review and per-check rereads at an actual merged-forward head. [v-merge] |
| `R13.L111.S11.C2` — the merger merges the new head once the checks that the repository requires pass | External mechanism | — | — | External: GitHub/merger decisions, conflict resolution, approving review and per-check rereads at an actual merged-forward head. [v-merge] |
| `R13.L111.S12.C1` — Where it resolved a conflict, those checks run again at the new head | External mechanism | — | — | External: GitHub/merger decisions, conflict resolution, approving review and per-check rereads at an actual merged-forward head. [v-merge] |
| `R13.L111.S12.C2` — an agent that made neither the merge nor a commit of an implementation step of the change reads the resolution | External mechanism | — | — | External: GitHub/merger decisions, conflict resolution, approving review and per-check rereads at an actual merged-forward head. [v-merge] |
| `R13.L111.S12.C3` — compares the pull request's own change before and after the merge | External mechanism | — | — | External: GitHub/merger decisions, conflict resolution, approving review and per-check rereads at an actual merged-forward head. [v-merge] |
| `R13.L111.S12.C4` — records that read as an approving review of the new head | External mechanism | — | — | External: GitHub/merger decisions, conflict resolution, approving review and per-check rereads at an actual merged-forward head. [v-merge] |
| `R13.L111.S13` — That approval is no new review round. | External mechanism | — | — | External: GitHub/merger decisions, conflict resolution, approving review and per-check rereads at an actual merged-forward head. [v-merge] |
| `R13.L111.S14` — Where neither the behavior nor an input of an existing check changed, the read is the whole review. | External mechanism | — | — | External: GitHub/merger decisions, conflict resolution, approving review and per-check rereads at an actual merged-forward head. [v-merge] |
| `R13.L111.S15.C1` — Where either changed, the task stays at its merge | External mechanism | — | — | External: GitHub/merger decisions, conflict resolution, approving review and per-check rereads at an actual merged-forward head. [v-merge] |
| `R13.L111.S15.C2` — the agent of the step that decides each affected check runs it again at the new head (R27) | External mechanism | — | — | External: GitHub/merger decisions, conflict resolution, approving review and per-check rereads at an actual merged-forward head. [v-merge] |
| `R13.L111.S15.C3` — the reading agent reviews the changed part before it approves | External mechanism | — | — | External: GitHub/merger decisions, conflict resolution, approving review and per-check rereads at an actual merged-forward head. [v-merge] |
| `R13.L111.S16` — The merger merges once those checks pass and that approval stands on the new head. | External mechanism | — | — | External: GitHub/merger decisions, conflict resolution, approving review and per-check rereads at an actual merged-forward head. [v-merge] |
| `R13.L111.S17` — A fault that the read or a check finds returns the task as R4 to R7 say. | External mechanism | — | — | External: GitHub/merger decisions, conflict resolution, approving review and per-check rereads at an actual merged-forward head. [v-merge] |
| `R13.L111.S18` — A review that the repository requires stays required (dispatch://INFRA-6534/ask/03b6f9b1-46cf-4d57-87a2-97e6037e006c, dispatch://INFRA-3570/ask/5a7ba87d-677d-416a-b809-0b44c780d07a, and R2 of dispatch://INFRA-6534/spec at version 39). | External mechanism | — | — | External: GitHub/merger decisions, conflict resolution, approving review and per-check rereads at an actual merged-forward head. [v-merge] |
| `R13.L111.S19` — When GitHub refuses a merge or takes it out of its merge queue, Legion's merger decides as today. | External mechanism | — | — | External: GitHub/merger decisions, conflict resolution, approving review and per-check rereads at an actual merged-forward head. [v-merge] |
| `R13.L111.S20` — It waits for what GitHub waits for, or it tries again. | External mechanism | — | — | External: GitHub/merger decisions, conflict resolution, approving review and per-check rereads at an actual merged-forward head. [v-merge] |
| `R13.L111.S21` — It returns the task as after a failed step (R7) only for a conflict that it cannot resolve, or for a check that the repository requires and that the change itself fails. | External mechanism | — | — | External: GitHub/merger decisions, conflict resolution, approving review and per-check rereads at an actual merged-forward head. [v-merge] |
| `R13.L111.S22` — It tells the owner of the task what only the owner or a person can change. | External mechanism | — | — | External: GitHub/merger decisions, conflict resolution, approving review and per-check rereads at an actual merged-forward head. [v-merge] |
| `R13.L111.S23` — After a merge, Legion opens the production check of the project as today, where the project has one. | doMerge / mergeIssue / graph.production | verificationLifecycle | production-look | `actualMergeOpensProductionLookTest` checks creation. Actual production launch uses [v-production]. |
| `R13.L111.S24.C1` — That check is no step of a plan either | doMerge / productionEvidence | verificationLifecycle | production-look | The look has no StepDef or task slot. |
| `R13.L111.S24.C2` — no task waits for it | productionEvidence / canStartTask / finishChecks | verificationLifecycle | production-look | Ordinary task scheduling does not read productionPasses. |
| `R13.L111.S25` — The issue waits for it (R22). | closeEligible / canClose / productionEvidence | closeOnlyWhenDone | close-production | Automatic close requires every created look to pass. `unpassedProductionLookCloseFaultTest` closes with an unpassed look and breaks the existing monitor. |

### R14

| Exact clause ID and quote | Actual action/helper | Independent property | Planted fault | Source verdict / external proof |
| --- | --- | --- | --- | --- |
| `R14.L115.S1` — Legion refuses a plan only when it cannot carry the plan out. | admits / planRefusals / declarationRefusals | No independent monitor | refusal faults | Behavior only: no biconditional refusal-completeness theorem exists. Catalog why entries distinguish redundant rules and missing properties. |
| `R14.L115.S2` — It refuses a task that needs itself through other tasks. | refusalsAt / waitCycle | completionOnFixtures | refuse-cycle | refuse-cycle is redundant with refuse-wait-cycle, not a single-fault break. |
| `R14.L115.S3` — It refuses a need that names no executable work, including a planner element. | resolveAlias / resolveWork / compositionRefusals / composedPlan / waitCycle | composedWaits | composition-resolves, composition-cycle | Stated |
| `R14.L115.S4` — Cross-issue work follows R29. | resolveAlias / resolveWork / compositionRefusals / composedPlan / waitCycle | composedWaits | composition-resolves, composition-cycle | Stated |
| `R14.L115.S5.C1` — It refuses a role that neither the deployment nor the plan defines | declarationRefusals / admits | onlyAllowedStarts | declaration-admission | Stated |
| `R14.L115.S5.C2` — a model that the deployment does not list | declarationRefusals / admits | onlyAllowedStarts | declaration-admission | Stated |
| `R14.L115.S6` — It refuses one agent on roles of two models. | declarationRefusals / admits | onlyAllowedStarts | declaration-admission | Stated |
| `R14.L115.S7` — It refuses a task with both steps and a sub-owner. | refusalsAt / admits / broken | completionOnFixtures, lastStepPass | refuse-steps-and-owner | The primary owner-and-implementation control and the ignored declared Tester execution cover separate consequences. |
| `R14.L115.S8.C1` — It refuses an implementation task that no step attests | planRefusals / refusalsAt / targets / certificateRun | attestedDone | refuse-unattested | The independent certificate audit detects the planted unattested admission. |
| `R14.L115.S8.C2` — a step that attests a task while it names the key of an implementation step of that task (R24) | refusalsAt / admits | No independent monitor | refuse-attester-keyed | Behavior only: v-substitute independently supplies an agent if this refusal is dropped. |
| `R14.L115.S9` — It refuses a plan in which a step that attests a task that merges by itself needs, directly or through other tasks, a task that waits for that merge. | resolveAlias / resolveWork / compositionRefusals / composedPlan / waitCycle | composedWaits | composition-resolves, composition-cycle | Local fixed-plan refusals use refuse-wait-cycle, version-wait-cycle and add-wait-cycle. refuse-merge-wait is redundant. |
| `R14.L115.S10` — It refuses a plan whose waits form a cycle. | resolveAlias / resolveWork / compositionRefusals / composedPlan / waitCycle | composedWaits | composition-resolves, composition-cycle | Local fixed-plan refusals use refuse-wait-cycle, version-wait-cycle and add-wait-cycle. refuse-merge-wait is redundant. |
| `R14.L115.S11` — The start of a task, the report of a step, the pass of a task's last step, the finish of a task and the merge of a task each wait for events that this spec names. | resolveAlias / resolveWork / compositionRefusals / composedPlan / waitCycle | composedWaits | composition-resolves, composition-cycle | Local fixed-plan refusals use refuse-wait-cycle, version-wait-cycle and add-wait-cycle. refuse-merge-wait is redundant. |
| `R14.L115.S12` — Among them are the waits that a task inherits for the attestation of the tasks that it needs. | resolveAlias / resolveWork / compositionRefusals / composedPlan / waitCycle | composedWaits | composition-resolves, composition-cycle | Local fixed-plan refusals use refuse-wait-cycle, version-wait-cycle and add-wait-cycle. refuse-merge-wait is redundant. |
| `R14.L115.S13` — The part "Waits in a circle" of the Design lists these waits. | resolveAlias / resolveWork / compositionRefusals / composedPlan / waitCycle | composedWaits | composition-resolves, composition-cycle | Local fixed-plan refusals use refuse-wait-cycle, version-wait-cycle and add-wait-cycle. refuse-merge-wait is redundant. |
| `R14.L115.S14` — Legion applies the refusal of such a cycle to each version of a plan (R16) and to each part that a sub-owner adds (R10). | resolveAlias / resolveWork / compositionRefusals / composedPlan / waitCycle | composedWaits | composition-resolves, composition-cycle | Local fixed-plan refusals use refuse-wait-cycle, version-wait-cycle and add-wait-cycle. refuse-merge-wait is redundant. |
| `R14.L115.S15` — It refuses a step, added by a later version, that attests a task that is done. | versionRefusals / doneTarget | onlyAllowedStarts | attests-not-done | Stated |
| `R14.L115.S16.C1` — It does not refuse two steps with one key that run together | freeForStep / acquire | oneStepPerAgent | v-serialize-joined | Stated |
| `R14.L115.S16.C2` — their one agent does them one after the other (R6) | freeForStep / acquire | oneStepPerAgent | v-serialize-joined | Stated |
| `R14.L115.S17` — The third group of an experiment (R19) is outside the refusals that R24 brings. | admits / certificateRun / Composition.experiment | attestedDone | declaration-admission | Owner-only exception is explicit. |
| `R14.L115.S18` — Legion refuses no plan for any other step that the plan lacks. | admits / admissionStepRefusals / refusalsAt / declarationRefusals | No independent monitor | refusal-complete | The fault adds missing-reviewer to admission and refuses earlyPlan despite no R14 reason. `missingReviewerPlanAdmittedTest` runs its first step without the fault. No refusal-completeness property proves every such plan accepted. |

### R15

| Exact clause ID and quote | Actual action/helper | Independent property | Planted fault | Source verdict / external proof |
| --- | --- | --- | --- | --- |
| `R15.L119.S1` — Legion gives each owner and sub-owner, in its prompt, the roles of its deployment and the guidance of its deployment. | External mechanism | — | — | External: owner/sub-owner prompt guidance. v-guidance checks composer inclusion. [v-guidance-judge] |
| `R15.L119.S2` — The prompt names the read of earlier plans of R17. | External mechanism | — | — | External: owner/sub-owner prompt guidance. v-guidance checks composer inclusion. [v-guidance-judge] |
| `R15.L119.S3` — Legion's own text asks the owner to decide, for each step, between a fresh agent and the agent of an earlier step. | External mechanism | — | — | External: owner/sub-owner prompt guidance. v-guidance checks composer inclusion. [v-guidance-judge] |
| `R15.L119.S4.C1` — It tells the owner that it is the planner (R1) | External mechanism | — | — | External: owner/sub-owner prompt guidance. v-guidance checks composer inclusion. [v-guidance-judge] |
| `R15.L119.S4.C2` — that each implementation task needs a step that attests it (R24) | External mechanism | — | — | External: owner/sub-owner prompt guidance. v-guidance checks composer inclusion. [v-guidance-judge] |
| `R15.L119.S4.C3` — that a task which builds on other work should need the step that attests that work, unless the owner chooses to start it early | External mechanism | — | — | External: owner/sub-owner prompt guidance. v-guidance checks composer inclusion. [v-guidance-judge] |
| `R15.L119.S5` — It tells owners to take responsibility for necessary unclaimed work under R30, rather than wait merely because another issue records it. | External mechanism | — | — | External: owner/sub-owner prompt guidance. v-guidance checks composer inclusion. [v-guidance-judge] |
| `R15.L119.S6` — Live claims require coordination, not duplicate execution. | External mechanism | — | — | External: owner/sub-owner prompt guidance. v-guidance checks composer inclusion. [v-guidance-judge] |

### R16

| Exact clause ID and quote | Actual action/helper | Independent property | Planted fault | Source verdict / external proof |
| --- | --- | --- | --- | --- |
| `R16.L123.S1` — An owner can give Legion a later version of its plan while the issue runs. | canProposeVersion / ownerRepairReady / versionRefusals / doProposeVersion | versionEditable, versionOwned, versionReferences, completion | version-task-editable, version-task-owner, version-references, action-owner-defect | Optional proposals retain their ordinary validation. An afterNotice repair waits for its named noticed role cause and current owner. |
| `R16.L123.S2` — A later version can add tasks. | canProposeVersion / ownerRepairReady / doProposeVersion | versionEditable, versionOwned, versionReferences, completion | version-task-editable, version-task-owner, action-owner-defect | The noticed-owner repair adds an original independently executable task, not a copied task or reserved next generation. Its work remains owed after withdrawal. |
| `R16.L123.S3` — It can change or remove a task that has not started, or that stopped. | versionRefusals / deliveredEdits / doProposeVersion | versionEditable, versionOwned, versionReferences | version-task-editable, version-task-owner, version-references | Interruption does not weaken these rules. Recovery adds integration work over finished retained work, or uses the existing stop/change rules for unfinished work. |
| `R16.L123.S4` — An owner can stop a task that it wrote and that is not done. | canStop / doStop / command / commandAllowed | doneStays, handoverAndClaims | preserve-done, management-fence | Direct stop denotes the current owner. Delivered commands carry actor/fence and reject stale authority. |
| `R16.L123.S5.C1` — Legion then ends each step that runs in that task and in its parts | doStop / stopOne | doneStays | preserve-done | Sessions remain in subst/assigned. No independent property checks every ended descendant. |
| `R16.L123.S5.C2` — each agent keeps its session | doStop / stopOne | doneStays | preserve-done | Sessions remain in subst/assigned. No independent property checks every ended descendant. |
| `R16.L123.S6` — Legion refuses a version that changes another task, with one exception. | versionRefusals / deliveredEdits | versionEditable | version-task-editable | Stated |
| `R16.L123.S7` — Legion takes a version that changes only the text of a running task. | External mechanism | — | — | External: task text, future launch text and answer listing running steps. The approved v35 v-change case does not itself exercise text-only updates: that part remains external evidence not established by this check. [v-change] |
| `R16.L123.S8.C1` — That task goes on | External mechanism | — | — | External: task text, future launch text and answer listing running steps. The approved v35 v-change case does not itself exercise text-only updates: that part remains external evidence not established by this check. [v-change] |
| `R16.L123.S8.C2` — no step of it ends or starts because of the version | External mechanism | — | — | External: task text, future launch text and answer listing running steps. The approved v35 v-change case does not itself exercise text-only updates: that part remains external evidence not established by this check. [v-change] |
| `R16.L123.S9` — Legion sends no running agent anything because of the version. | External mechanism | — | — | External: task text, future launch text and answer listing running steps. The approved v35 v-change case does not itself exercise text-only updates: that part remains external evidence not established by this check. [v-change] |
| `R16.L123.S10` — After the version, each task of a step that Legion gives an agent holds the new text (R4). | External mechanism | — | — | External: task text, future launch text and answer listing running steps. The approved v35 v-change case does not itself exercise text-only updates: that part remains external evidence not established by this check. [v-change] |
| `R16.L123.S11` — This covers a resume, a fresh agent after a lost session (R6), each later step, a return, a fix (R7a) and the retro. | External mechanism | — | — | External: task text, future launch text and answer listing running steps. The approved v35 v-change case does not itself exercise text-only updates: that part remains external evidence not established by this check. [v-change] |
| `R16.L123.S12` — Legion's answer to the version names each step of that task that runs or waits. | External mechanism | — | — | External: task text, future launch text and answer listing running steps. The approved v35 v-change case does not itself exercise text-only updates: that part remains external evidence not established by this check. [v-change] |
| `R16.L123.S13` — This holds also for the one task of an issue on the default steps (R5). | External mechanism | — | — | External: task text, future launch text and answer listing running steps. The approved v35 v-change case does not itself exercise text-only updates: that part remains external evidence not established by this check. [v-change] |
| `R16.L123.S14.C1` — Only its sub-owner changes the parts of a task | authority / versionRefusals | versionOwned | version-task-owner | Stated |
| `R16.L123.S14.C2` — Legion refuses a version of another owner that changes or removes them | authority / versionRefusals | versionOwned | version-task-owner | Stated |
| `R16.L123.S15` — An acknowledged whole-workflow handover transfers management authority for its tasks, without changing historical authorship or the running-task change rules. | takeover / authority / managementBroken | handoverAndClaims | handover-ack, handover-preserves, management-fence | Stated |
| `R16.L123.S16` — A subset execution claim transfers no such authority. | claim / claimAllowed | handoverAndClaims | claim-source, claim-exclusive | Stated |
| `R16.L125.S1` — An owner can cancel or rearrange tasks, including tasks with unmerged implementation work. | versionRefusals / doProposeVersion / accounted / retainedCancellation | noLostWork | disposition-required, disposition-retention, disposition-transfer | Stated |
| `R16.L125.S2` — A running task first stops through the rule above. | versionRefusals / doProposeVersion / accounted / retainedCancellation | noLostWork | disposition-required, disposition-retention, disposition-transfer | Stated |
| `R16.L125.S3` — Removing work records its explicit disposition: cancellation with the owner's reason, or transfer of the original work without copying its identity. | versionRefusals / doProposeVersion / accounted / retainedCancellation | noLostWork | disposition-required, disposition-retention, disposition-transfer | Stated |
| `R16.L125.S4` — Before cancellation removes an unmerged implementation head, that head must have a pushed archival tag in its repository. | versionRefusals / doProposeVersion / accounted / retainedCancellation | noLostWork | disposition-required, disposition-retention, disposition-transfer | Stated |
| `R16.L125.S5` — The disposition records the repository, head and tag. | versionRefusals / doProposeVersion / accounted / retainedCancellation | noLostWork | disposition-required, disposition-retention, disposition-transfer | Stated |
| `R16.L125.S6` — Legion neither rewrites nor deletes that tag. | archive / canArchive / graph.archives | dispositionRetained | retention-immutable | Stated |
| `R16.L125.S7` — A local-only head or a tag that does not reach it cannot satisfy retention. | versionRefusals / doProposeVersion / accounted / retainedCancellation | noLostWork | disposition-required, disposition-retention, disposition-transfer | Stated |
| `R16.L125.S8` — Cancellation need not merge or replace that work. | versionRefusals / doProposeVersion / accounted / retainedCancellation | noLostWork | disposition-required, disposition-retention, disposition-transfer | An accounted cancellation need not reach main. |
| `R16.L125.S9.C1` — It creates no pass | doProposeVersion / graph.checks / canClose(i) | closeOnlyWhenDone | cancellation-no-pass, close-agreed | noLostWork excludes a valid retained cancellation from required delivery, not from agreed verification. |
| `R16.L125.S9.C2` — is not delivery | accounted / retainedCancellation / doProposeVersion | noLostWork, closeOnlyWhenDone | disposition-required, cancellation-no-pass | Accounted cancellation is distinct from a merge and creates no check pass. |
| `R16.L127.S1` — Task changes, cancellation, regrouping and ownership transfer do not change the agreed checks or their need for passing results. | doProposeVersion / graph.checks / canClose | closeOnlyWhenDone | close-agreed, close-included, cancellation-no-pass | Selected task/view changes retain graph.checks. Subject validity of externally supplied passes is not computed here [v-work-disposition]. |
| `R16.L127.S2` — They cannot remove an agreed check by removing its task or child view. | doProposeVersion / graph.checks / canClose | closeOnlyWhenDone | close-agreed, close-included, cancellation-no-pass | Selected task/view changes retain graph.checks. Subject validity of externally supplied passes is not computed here [v-work-disposition]. |
| `R16.L127.S3` — A task reference that remains selected must still resolve under R29. | resolveAlias / resolveWork / compositionRefusals / composedPlan / waitCycle | composedWaits | composition-resolves, composition-cycle | Stated |
| `R16.L127.S4` — A change to the agreed verification follows its approval rules, not a plan edit. | External mechanism | — | — | External: approved Verification changes are external operations. [v-work-disposition] |
| `R16.L127.S5` — The automatic completion guarantee is that all agreed checks pass, not that every task or implementation commit is delivered. | canClose(i) / commissionedRefs / graph.checks / looksFor | closeOnlyWhenDone | close-done, close-agreed, close-included | Retained cancellations account for unmerged work without changing agreed checks. |
| `R16.L127.S6.C1` — A person's manual close under R22 is outside that guarantee | manualClose / diagnose / interruptions / closedOrInterrupted | closeOnlyWhenDone, externalInterruption, noSilentStuck | manual-no-pass, interruption-scope, interruption-notice | The close creates no pass. Only invalid selected routes and unresolved waits are interrupted, with the unit's managing owner told. The 16-state predecessor trace remains historical evidence. |
| `R16.L127.S6.C2` — creates no pass | manualClose(i) / graph.closes | closeOnlyWhenDone | manual-no-pass | No agreed evidence is created by personal closure. |

### R17

| Exact clause ID and quote | Actual action/helper | Independent property | Planted fault | Source verdict / external proof |
| --- | --- | --- | --- | --- |
| `R17.L131.S1` — Legion records each step: its issue, task, role, type, agent, model, attempt, start, end and result. | External mechanism | — | — | External: stored records and their read API. v-fix-end checks fix identity and start/end commits. [v-records] |
| `R17.L131.S2` — It also records the commit of the step's working copy at its start and at its end. | External mechanism | — | — | External: stored records and their read API. v-fix-end checks fix identity and start/end commits. [v-records] |
| `R17.L131.S3` — The record of a fix names the check that started it. | External mechanism | — | — | External: stored records and their read API. v-fix-end checks fix identity and start/end commits. [v-records] |
| `R17.L131.S4` — The record of a step that attests names each task that it attested and each task that it failed. | External mechanism | — | — | External: stored records and their read API. v-fix-end checks fix identity and start/end commits. [v-records] |
| `R17.L131.S5` — Records retain their canonical work and attempt identities across issue views and ownership changes. | takeover / authority / managementBroken | handoverAndClaims | handover-ack, handover-preserves, management-fence | Commit author and task origin preservation also use identity/session-authorship. Stored attempt histories use [v-workflow-identity]. |
| `R17.L131.S6` — One read gives these for an issue. | External mechanism | — | — | External: record queries, ratings, times and aggregates. [v-records] |
| `R17.L131.S7` — Each retro records a rating of the plan, with a reason. | External mechanism | — | — | External: record queries, ratings, times and aggregates. [v-records] |
| `R17.L131.S8` — For each finished issue of a project, one read gives its plan, each rating, its time, and its counts of failed steps and fixes. | External mechanism | — | — | External: record queries, ratings, times and aggregates. [v-records] |

### R18

| Exact clause ID and quote | Actual action/helper | Independent property | Planted fault | Source verdict / external proof |
| --- | --- | --- | --- | --- |
| `R18.L135.S1` — A person can read the tasks of an issue, the steps of each task and the state of each step. | External mechanism | — | — | External: existing page rendering and live canonical records. [v-workflow-views] |
| `R18.L135.S2.C1` — Parent and child views query the same records | External mechanism | — | — | External: existing page rendering and live canonical records. [v-workflow-views] |
| `R18.L135.S2.C2` — distinguish work readiness from pending verification | External mechanism | — | — | External: existing page rendering and live canonical records. [v-workflow-views] |

### R19

| Exact clause ID and quote | Actual action/helper | Independent property | Planted fault | Source verdict / external proof |
| --- | --- | --- | --- | --- |
| `R19.L139.S1` — The deployment can set an experiment for a project. | External mechanism | — | — | External: deployment selection and weighted random group draw. [v-experiment] |
| `R19.L139.S2` — Legion then draws one of three groups for each new issue, at random, with the shares that the deployment sets. | External mechanism | — | — | External: deployment selection and weighted random group draw. [v-experiment] |
| `R19.L139.S3` — In the first group the owner writes its plan. | Composition.experiment / declarationRefusals / admits / certificateRun | onlyAllowedStarts, attestedDone | declaration-admission | Owner-supplied Plan is authoritative input. |
| `R19.L139.S4` — In the second group the issue runs the default steps. | Composition.experiment / declarationRefusals / admits / certificateRun | onlyAllowedStarts, attestedDone | declaration-admission | Resolved default step values are input. |
| `R19.L139.S5` — Legion takes no plan from its owner there, except a version that changes only the text of the task `default` (dispatch://INFRA-1888). | declarationRefusals / versionRefusals / certificateRun | onlyAllowedStarts, attestedDone | declaration-admission | Text-only updates use [v-change]. |
| `R19.L139.S6` — In the third group the owner does the whole issue itself, in one step. | Composition.experiment / declarationRefusals / admits / certificateRun | onlyAllowedStarts, attestedDone | declaration-admission | The one-step owner form has its explicit attestation exception. |
| `R19.L139.S7` — The record of each issue says its group. | External mechanism | — | — | External: persisted assignment. [v-experiment] |

### R20

| Exact clause ID and quote | Actual action/helper | Independent property | Planted fault | Source verdict / external proof |
| --- | --- | --- | --- | --- |
| `R20.L143.S1` — A release changes no issue that runs. | canonicalize / managementBroken | handoverAndClaims | cutover-preserves | Actual released-writer migration is external [v-in-flight] [v-workflow-upgrade]. |
| `R20.L143.S2` — A project whose deployment and owners state nothing runs as today, with seven exceptions. | External mechanism | — | — | External: rollout from the previous release and default behavior. [v-in-flight] |
| `R20.L143.S3` — They are the fix of R7a, the testing step of R7, the close of R22, the texts of R23, the tester and the reviewer together in the default steps (R25), the retro beside the merge (R13), and canonical ownership and task-scoped child waits under R31. | External mechanism | — | — | External: rollout from the previous release and default behavior. [v-in-flight] |
| `R20.L143.S4` — An issue that runs at the release keeps the plan and the steps that it runs. | canonicalize / managementBroken | handoverAndClaims | cutover-preserves | Actual released-writer migration is external [v-in-flight] [v-workflow-upgrade]. |
| `R20.L143.S5` — The refusals of R14 that R24 brings, and its refusal of waits that form a cycle, apply to each plan that Legion is given after the release. | resolveAlias / resolveWork / compositionRefusals / composedPlan / waitCycle | composedWaits | composition-resolves, composition-cycle | Stated |
| `R20.L143.S6` — An issue that runs at the release gets the close of R22 at its merge. | canClose(i) / commissionedRefs / graph.checks / looksFor | closeOnlyWhenDone | close-done, close-agreed, close-included | The merge ends its task. Automatic issue close still requires the scoped checks and work. |
| `R20.L143.S7` — A release reopens no issue that an earlier release closed. | POST_CLOSE / applyStep / canonicalize | verificationLifecycle | post-close-notifies | canonicalize is unavailable after close. Only requestNewWork may reopen modeled work. Actual rollout uses [v-in-flight]. |

### R21

| Exact clause ID and quote | Actual action/helper | Independent property | Planted fault | Source verdict / external proof |
| --- | --- | --- | --- | --- |
| `R21.L147.S1` — An agent that wants a pod of its own for a task writes one line of a fixed form in its session. | External mechanism | — | — | External: pod-wish prompt, session line and no allocation. v-own-pod-read checks the transcript query. [v-own-pod] |
| `R21.L147.S2` — The line names the issue, the task and the reason. | External mechanism | — | — | External: pod-wish prompt, session line and no allocation. v-own-pod-read checks the transcript query. [v-own-pod] |
| `R21.L147.S3` — Legion gives the form of that line to each agent that it starts for an issue. | External mechanism | — | — | External: pod-wish prompt, session line and no allocation. v-own-pod-read checks the transcript query. [v-own-pod] |
| `R21.L147.S4.C1` — Legion starts no pod for the line | External mechanism | — | — | External: pod-wish prompt, session line and no allocation. v-own-pod-read checks the transcript query. [v-own-pod] |
| `R21.L147.S4.C2` — the work goes on in its assigned execution environment | External mechanism | — | — | External: pod-wish prompt, session line and no allocation. v-own-pod-read checks the transcript query. [v-own-pod] |

### R22

| Exact clause ID and quote | Actual action/helper | Independent property | Planted fault | Source verdict / external proof |
| --- | --- | --- | --- | --- |
| `R22.L151.S1` — A merge ends a task and not the issue. | doMerge / canClose(i) / commissionedRefs | closeOnlyWhenDone | close-done, close-agreed, close-included | doMerge records the actual event and marks its task Done. close(i) is a separate action. |
| `R22.L151.S2` — An issue is done when four things hold. | canClose(i) / commissionedRefs / graph.checks / looksFor | closeOnlyWhenDone | close-done, close-agreed, close-included | Retained agreed checks are independent of selected tasks. Actual merges determine required production looks. |
| `R22.L151.S3` — Each of its tasks is done or explicitly cancelled under R16. | versionRefusals / doProposeVersion / accounted / retainedCancellation | noLostWork | disposition-required, disposition-retention, disposition-transfer | Stated |
| `R22.L151.S4` — Each agreed check of its verification document passes, as Dispatch computes that. | canClose(i) / graph.checks / graph.checkPasses | closeOnlyWhenDone | close-agreed, close-included | The issue's own and included checks require authoritative passes. Dispatch's subject comparison uses [v-checks-scope]. |
| `R22.L151.S5` — Its production check passed for actual merges that require one. | doMerge / productionEvidence / canClose | closeOnlyWhenDone, verificationLifecycle | production-look | Each actual merge requiring a look creates one. The issue waits for its pass. |
| `R22.L151.S6.C1` — Each included sub-workflow's agreed verification passes | graph.checks / checkEvidence / canClose | closeOnlyWhenDone | close-included | Stated |
| `R22.L151.S6.C2` — no defect of it waits | waitingDefects / Defect.check / Defect.task / canClose | closeOnlyWhenDone, verificationLifecycle | close-no-defect, defect-exclusive | Named causes retain their source task/check. Any waiting cause prevents automatic close. |
| `R22.L151.S7` — Legion re-evaluates these conditions at a merge, at a plan selection that cancels work, and when required evidence changes. | canClose(i) / graphMoves / enabledWork | closeOnlyWhenDone, completion | close-done, close-agreed, close-included | The action set recomputes close availability from the resulting scoped state. |
| `R22.L151.S8` — It closes when all four hold, including when cancellation ends the remaining tasks without another merge. | canClose(i) / close(i) / commissionedRefs / looksFor | closeOnlyWhenDone, completion | close-done, close-agreed, close-included | Cancellation needs no invented merge or production pass. The close remains a separate enabled action. |
| `R22.L151.S9.C1` — An explicitly selected all-cancelled plan is not an absent plan | versionRefusals / doProposeVersion / accounted / retainedCancellation | noLostWork | disposition-required, disposition-retention, disposition-transfer | Empty selected presence is distinct from default input. |
| `R22.L151.S9.C2` — starts no default task | versionRefusals / doProposeVersion / accounted / retainedCancellation | noLostWork | disposition-required, disposition-retention, disposition-transfer | Empty selected presence is distinct from default input. |
| `R22.L151.S10` — Where the issue has no merge, no production look is opened or fabricated as a pass. | doMerge / graph.production / verificationBroken | verificationLifecycle | production-look | The monitor compares newly created looks with actual new merges exactly. |
| `R22.L151.S11.C1` — This changes no agreed Verification check | canClose(i) / graph.checks / graph.checkPasses | closeOnlyWhenDone | close-agreed, close-included | Required agreed scope remains independent of actual production-look creation. |
| `R22.L151.S11.C2` — a check without a valid pass still holds the close | canClose(i) / graph.checks / graph.checkPasses | closeOnlyWhenDone | close-agreed, close-included | Own and included check sets must be subsets of authoritative passes. |
| `R22.L151.S12` — Only these four or a person close an issue whose work merged. | canClose(i) / close(i) / manualClose(i) | closeOnlyWhenDone, verificationLifecycle | close-done, close-agreed, close-included, manual-no-pass | Automatic close and personal close record distinct histories. Personal close creates no pass. |
| `R22.L151.S13.C1` — A person's manual close is outside the automatic completion guarantee | manualClose / diagnose / interruptions / closedOrInterrupted | closeOnlyWhenDone, externalInterruption, noSilentStuck | manual-no-pass, interruption-scope, interruption-notice, interruption-stands | Interruption is not closure, delivery or a check pass. It persists until a valid route is selected. Unaffected work retains ordinary obligations. The measured role-defect case is F-INTERRUPTION-DEFECT. |
| `R22.L151.S13.C2` — creates no check pass | manualClose / applyStep | closeOnlyWhenDone | manual-no-pass | Stated |
| `R22.L151.S14` — Cancellation changes no check result or agreed verification scope. | doProposeVersion / graph.checks / graph.checkPasses | closeOnlyWhenDone, verificationLifecycle | cancellation-no-pass, close-agreed | Selection retains check scope and does not add authoritative passes. |
| `R22.L151.S15.C1` — An issue that waits holds no admission slot | External mechanism | — | — | External: admission-slot allocation. [v-done] |
| `R22.L151.S15.C2` — its state shows each thing that it waits for | External mechanism | — | — | External: public waiting-state projection. Quint exposes predicates, not a waiting-reason record. [v-done] |
| `R22.L151.S16` — A check that Dispatch computes as failed after a merge starts the next change of the same issue. | checkEvidence / newDefect / canNextChange / nextChange | verificationLifecycle | check-failure-next, next-change-work | `failedCheckAfterMergeRunsNextChangeTest` runs the owner's next task. |
| `R22.L151.S17` — So does a production check that fails, and a defect that a role reports after the last step of a task (R23). | productionEvidence / reportDefect / endRetro / nextChange | verificationLifecycle | check-failure-next, next-change-work | A failed look or a role finding creates a named continuation cause. A completed look has one result. |
| `R22.L151.S18` — Legion tells the owner of the issue of each at once. | checkEvidence / productionEvidence / reportDefect / applyStep / defectNotices | verificationLifecycle, defectNotice | check-failure-next, defect-notice | Role-reported defects get receipts keyed to defect ID and the issue owner in their recording move; waiting unnotified defects break the independent notice property. Transport and wording remain [v-done]. |
| `R22.L151.S19.C1` — The next change is new work of the same issue | nextChange(i) / nextTask / generation / addBranch | verificationLifecycle | next-change-work, cause-issue | Only the selected canonical issue's continuation branch becomes present. |
| `R22.L151.S19.C2` — the merged work does not return | preserve-done / doReportFailure | doneStays | preserve-done, v-late-defect | Stated |
| `R22.L151.S20` — It starts when no task of the issue runs. | canNextChange(i) / ownTasks / waitingIn / nextChangeOk | verificationLifecycle | next-change-done, issue-continuation | The issue's work and mergers gate its continuation. Unrelated parent work does not. |
| `R22.L151.S21` — Legion closes no issue over a failed check. | checkEvidence / graph.checkPasses / canClose(i) | closeOnlyWhenDone, verificationLifecycle | evidence-invalidates, close-agreed | A failed/pending agreed check loses its pass. A failed production look also holds automatic close. |
| `R22.L151.S22` — It tells the owner of the issue which checks have no pass when the production check ends. | productionEvidence / graph.checks / checkPasses / notices | No exact payload monitor | production-pending-notice | Fixed-action fault and approved controls end a look with pass and with none while a check lacks a pass; only the approved run records checks-pending. No independent notice monitor exists. Exact check names and message delivery use [v-done]. |
| `R22.L151.S23` — A check that is wrong changes only by a new version of the verification document, which a person approves. | External mechanism | — | — | External: approved Verification document update. [v-done] |
| `R22.L151.S24.C1` — After the issue closed, a failed check reopens nothing | afterClose(i) / checkEvidence / issueClosed | verificationLifecycle | post-close-notifies | `failedResultAfterCloseTellsControllerTest` retains root closure. `closedChildFailureNotifiesWithoutReopenTest` checks child closure separately. |
| `R22.L151.S24.C2` — Legion tells the project's controller | checkEvidence / afterClose / notices | verificationLifecycle | post-close-notifies | Authoritative check failure after close adds the controller notice without reopening. |
| `R22.L151.S25` — A request for new work on a closed issue whose work merged starts one next change of that issue. | requestNewWork / nextChange / nextTask | verificationLifecycle | next-change-work | `newWorkRequestRunsOneNextChangeTest` retains the original merged task. |
| `R22.L151.S26` — It never starts a new run of the whole tree. | requestNewWork / nextChangeOk / origins | verificationLifecycle | next-change-work | Only the next task is added. Existing phases and origins remain. |

### R23

| Exact clause ID and quote | Actual action/helper | Independent property | Planted fault | Source verdict / external proof |
| --- | --- | --- | --- | --- |
| `R23.L155.S1` — After the last step of a task passed, the retro and the merge return no task for a defect that their own role sees. | doReportDefect / canReportDefect | oneRetroPerMerge, doneStays | defect-after-last | The defect-phase fault has no breaking property. Defect report changes no task phase. |
| `R23.L155.S2` — The retro returns no task for any cause (R13). | doReportDefect / canReportDefect | oneRetroPerMerge, doneStays | defect-after-last | The defect-phase fault has no breaking property. Defect report changes no task phase. |
| `R23.L155.S3.C1` — The role reports the defect | doReportDefect / canReportDefect | oneRetroPerMerge, doneStays | defect-after-last | The defect-phase fault has no breaking property. Defect report changes no task phase. |
| `R23.L155.S3.C2` — its own work goes on | doReportDefect / canReportDefect | oneRetroPerMerge, doneStays | defect-after-last | The defect-phase fault has no breaking property. Defect report changes no task phase. |
| `R23.L155.S4` — The defect starts the next change of the issue (R22). | reportDefect / waitingDefects / endMerger / nextChange | verificationLifecycle | next-change-work | `retroFindingOfOpenIssueStartsNextChangeTest` runs the same-issue continuation path. |
| `R23.L155.S5` — The texts of these roles say so first. | External mechanism | — | — | External: role-text rollout and measured refusal policy. v-forward-judge checks role decisions. [v-forward-count] |
| `R23.L155.S6` — Legion refuses such a return only after a measurement shows that the roles still make it. | External mechanism | — | — | External: role-text rollout and measured refusal policy. v-forward-judge checks role decisions. [v-forward-count] |
| `R23.L155.S7` — Each other decision stays as it is. | External mechanism | — | — | External: role-text rollout and measured refusal policy. v-forward-judge checks role decisions. [v-forward-count] |
| `R23.L155.S8.C1` — A failed step returns its task | localReturn / ownReturn / settle / resetTarget | onlyAllowedStarts | return-destination, v3-return-together | Stated |
| `R23.L155.S8.C2` — the owner's acceptance is such a step (R7) | localReturn / ownReturn / settle / resetTarget | onlyAllowedStarts | return-destination, v3-return-together | Stated |
| `R23.L155.S9` — Three causes stay too: a check with no pass, a check that a CI job runs (R7a), and a merge that GitHub refuses (R13). | External mechanism | — | — | External: merger decision and return payload. [v-forward-judge] |
| `R23.L155.S10` — There a role waits, tries again or returns the task, as today. | External mechanism | — | — | External: merger decision and return payload. [v-forward-judge] |
| `R23.L155.S11` — Where it returns the task for such a cause, its report names the defect too. | refuseOutcome / Defect.state | verificationLifecycle | defect-exclusive | Returned role defects become returned causes, so no next change consumes them. Actual report payload uses [v-forward-judge]. |
| `R23.L155.S12.C1` — The check of the goal is the owner's | External mechanism | — | — | External: acceptance and retro read of goal/requirements. [v-forward-judge] |
| `R23.L155.S12.C2` — its acceptance reads the goal and each requirement before the last step passes, as dispatch://INFRA-6533/spec says in "The retro's other duties" | External mechanism | — | — | External: acceptance and retro read of goal/requirements. [v-forward-judge] |
| `R23.L155.S13` — Where the task has no acceptance step, the retro reports an unmet requirement as a defect, which starts the next change of the issue (R22). | endRetro / addDefects / nextChange | verificationLifecycle | next-change-work | The outcome is modeled. Reading the requirement and deciding it is unmet use [v-forward-judge]. |
| `R23.L155.S14` — A retro that ends after its issue closed sends its findings as R11 of dispatch://INFRA-5581/spec says. | endRetro / POST_CLOSE / notices | No dedicated recipient monitor | retro-findings-notice | `retroFindingsAfterCloseTellControllerTest` asserts controller notice without reopening; `retroFindingsNoticeFaultTest` drops it with no property break. A retro end with no finding after the close changes only retroRunning, which neither close reads, so the model takes it before the close. Actual delivery uses [v-forward-judge]. |
| `R23.L155.S15` — A new version of the design that a person approved moves the work as today. | External mechanism | — | — | External: design-gate API and approved new design. v35 v-change does not exercise that design-gate path. [v-change] |

### R24

Root v49 replaces rows `R24.L165.S4` and `R24.L165.S5` below with `V49.R24.L167.S4`: a forward merge of main makes no pass stale, whether or not it resolved a conflict.
The two rows keep their v44 text and mapping as source history. Their read of a resolved conflict as v44's R13 and R27 said is no current obligation.
The other `R24.L165` rows keep their exact text at root v49, where that paragraph is line 167.
The original `R24.L167` rows below are a different paragraph, line 167 of v44.

| Exact clause ID and quote | Actual action/helper | Independent property | Planted fault | Source verdict / external proof |
| --- | --- | --- | --- | --- |
| `R24.L159.S1` — A step of the type testing or review attests implementation work. | targets / certificateRun / attestedRun | attestedDone, attestedMerge | all-attesters | Each pass names the exact task/run it judges. |
| `R24.L159.S2` — In a task that has an implementation step, it attests that task. | targets / certificateRun / attestedRun | attestedDone, attestedMerge | all-attesters | Own-task attestation remains scoped to that execution. |
| `R24.L159.S3` — In a task that has none, it attests each task that its task needs, or those of them that its task names in `attests`. | targets / inputBindings / requiredAt / attestedRun | attestedDone, attestedMerge | all-attesters | Qualified target bindings retain consumed work instances. |
| `R24.L159.S4` — Each implementation task has at least one step that attests it, whose agent made none of the task's commits in an implementation step (R26). | targets / requiredAt / certificateRun / authored | attestedDone, attestedMerge | all-attesters, refuse-unattested | The independent certificate audit requires covering independent evidence. |
| `R24.L159.S5` — The owner chooses whether a tester, a reviewer or both attest it (dispatch://INFRA-3570/comment/752ddc0a-80f5-4bac-97f3-9eeb87c6520b). | targets / certificateRun / attestedRun | attestedDone, attestedMerge | all-attesters | Selected roles determine the declared attester set. |
| `R24.L161.S1` — When a step that attests fails, its report names each task that it attests and that failed. | localReturn / ownReturn / settle / resetTarget | onlyAllowedStarts | return-destination, v3-return-together | Stated |
| `R24.L161.S2` — Legion returns each such task that is not done, with that report, in the session of the agent of the step that it returns to. | localReturn / ownReturn / settle / resetTarget | onlyAllowedStarts | return-destination, v3-return-together | Stated |
| `R24.L161.S3` — A failed step of another task returns the task to its last implementation step. | localReturn / ownReturn / settle / resetTarget | onlyAllowedStarts | return-destination, v3-return-together | Stated |
| `R24.L161.S4` — A failed step of the task itself returns the task to the last implementation step that comes before that step or runs together with it (R25). | localReturn / ownReturn / settle / resetTarget | onlyAllowedStarts | return-destination, v3-return-together | Stated |
| `R24.L161.S5` — Where the task has no such implementation step, that failure returns nothing. | localReturn / ownReturn / settle / resetTarget | onlyAllowedStarts | return-destination, v3-return-together | Stated |
| `R24.L161.S6` — The task then goes on to its next step, which gets the report (R4). | localReturn / ownReturn / settle / resetTarget | onlyAllowedStarts | return-destination, v3-return-together | Stated |
| `R24.L161.S7` — The failed step keeps no pass on the task. | doReportFailure / passes | attestedDone, attestedMerge | fail-records-verdicts | Stated |
| `R24.L161.S8` — It runs again once the last step of the task passed. | staleStep / confirm | completion | v-confirm-stale | Stated |
| `R24.L161.S9.C1` — Each failure of that step in such a run again counts as one return of the task (R7) | replayOnward / settleOutcome / countReturns / returnBroken | returnAccounting | return-counts, rerun-failure-goes-on | Failed replay settlement contributes one returned task. The approved-text outcome audit detects a dropped advancement rule through the lost count. |
| `R24.L161.S9.C2` — the report goes with the task to its next step (R4) | External mechanism | — | — | External: next launch report payload. [v-return] |
| `R24.L161.S10.C1` — Where several steps that attest one task run at one head at the same time (R25), Legion returns that task once, after each of them reported there | localReturn / ownReturn / settle / resetTarget | onlyAllowedStarts | return-destination, v3-return-together | Stated |
| `R24.L161.S10.C2` — the return carries every report | localReturn / ownReturn / settle / resetTarget | onlyAllowedStarts | return-destination, v3-return-together | Stated |
| `R24.L161.S11` — A task can return at one time for reports of its own steps and of steps of other tasks. | localReturn / ownReturn / settle / resetTarget | onlyAllowedStarts | return-destination, v3-return-together | Stated |
| `R24.L161.S12` — Legion then returns it once, to the earliest step that any of these reports names. | localReturn / ownReturn / settle / resetTarget | onlyAllowedStarts | return-destination, v3-return-together | Stated |
| `R24.L161.S13` — Each step of the task from that step on runs again, in order, so that no step starts before the steps before it passed again. | localReturn / ownReturn / settle / resetTarget | onlyAllowedStarts | return-destination, v3-return-together | Stated |
| `R24.L161.S14` — A return can land on a task that an earlier return sent back and that has not passed its last implementation step again since. | localReturn / ownReturn / settle / resetTarget | onlyAllowedStarts | return-destination, v3-return-together | Stated |
| `R24.L161.S15.C1` — That return shares the rework of the earlier one | repairing / rework / resetTarget | onlyAllowedStarts | return-shares-rework | Stated |
| `R24.L161.S15.C2` — Legion starts no second return of the task | repairing / rework / resetTarget | onlyAllowedStarts | return-shares-rework | Stated |
| `R24.L161.S15.C3` — it gives the report of that return to the agent of the step that does the rework, on its Envoy role topic | External mechanism | — | — | External: actual Envoy report message. [v-returns-together] |
| `R24.L161.S16.C1` — A step that attests a task with a sub-owner returns it to its sub-owner | resetTarget / nextPart / refusedAdds | completionOnFixtures | add-wait-cycle | Stated |
| `R24.L161.S16.C2` — which adds a part, as after a refused merge | resetTarget / nextPart / refusedAdds | completionOnFixtures | add-wait-cycle | Stated |
| `R24.L161.S17` — After the implementation step of a returned task passed again, each step that attests that task runs again, in its own session, on what changed since it last read the task. | scheduleRechecks / rejoin / confirm | completion | rejoin-repaired, v-confirm-stale | rejoin-repaired is redundant with stale replay. |
| `R24.L163.S1` — Where the agent that a step names made a commit in an implementation step of the change that it would attest, Legion starts a fresh agent of that step's role for that step. | proposedAgent / authored / resubstitute / replacementWidth / acquire | noOwnPass, completion | v-substitute, resubstitute-current, resubstitute-disjoint | stepZeroReviewAfterLostAuthorTest covers the boundary of the fresh identity ranges. |
| `R24.L163.S2` — That change includes the work that it takes from other tasks. | proposedAgent / authored / base / readHead | noOwnPass, completion | v-substitute, resubstitute-current | `lostSessionReviewGetsIndependentAgentTest` judges an inherited implementation write. |
| `R24.L163.S3.C1` — Legion records which agent passed it | Pass.agent / agent / subst | noOwnPass, identity | session-authorship | Stated |
| `R24.L163.S3.C2` — that agent does each later run of the step (R6) | Pass.agent / agent / subst | noOwnPass, identity | session-authorship | Stated |
| `R24.L165.S1.C1` — A step that attests records its verdict for each task that it attests, at the head that it read (R17) | doPass / doReportFailure / stepsWithStalePass / staleSteps | attestedDone, completion | fail-records-verdicts, v-confirm-stale | Stated |
| `R24.L165.S1.C2` — a task that it passed keeps that pass until a later change of the task's work makes it stale | doPass / doReportFailure / stepsWithStalePass / staleSteps | attestedDone, completion | fail-records-verdicts, v-confirm-stale | Stated |
| `R24.L165.S2` — Such a change is a commit of an implementation step, a commit of another step that attests, or a join of the work of another task. | doPass / doReportFailure / stepsWithStalePass / staleSteps | attestedDone, completion | fail-records-verdicts, v-confirm-stale | Stated |
| `R24.L165.S3` — It also makes the pass of the task's last step stale. | doPass / doReportFailure / stepsWithStalePass / staleSteps | attestedDone, completion | fail-records-verdicts, v-confirm-stale | Stated |
| `R24.L165.S4` — A merge of main into the task that resolved no conflict makes no pass stale. | External mechanism | — | — | External: actual forward merge/conflict and pass carry. [v-merge] |
| `R24.L165.S5` — A merge of main that resolved a conflict is read as R13 and R27 say. | External mechanism | — | — | External: actual forward merge/conflict and pass carry. [v-merge] |
| `R24.L165.S6` — Legion runs each step whose pass is stale again, on what changed, at the head that holds the change. | confirm / confirmReady / defaultBarrier | completion | v-confirm-stale, default-common-head | Stated |
| `R24.L165.S7.C1` — It does so once the last step of the task passed | confirm / confirmReady / defaultBarrier | completion | v-confirm-stale, default-common-head | Stated |
| `R24.L165.S7.C2` — in the default steps once the tester and the reviewer both reported at one head with no failure | confirm / confirmReady / defaultBarrier | completion | v-confirm-stale, default-common-head | Stated |
| `R24.L165.S8.C1` — A step that runs again only to read commits that change no behavior (R26) pushes no commit | canPass / probeBack.readOnly | No independent monitor | v-cleanup-readonly | Behavior only: no property limits cleanup pushes. |
| `R24.L165.S8.C2` — Legion refuses a pass of such a run that pushed one | canPass / probeBack.readOnly | No independent monitor | v-cleanup-readonly | Behavior only: no property limits cleanup pushes. |
| `R24.L165.S9` — When a task returns while steps of it run again for a stale pass, Legion ends that run of each such step that has not reported, as R16 ends a step. | resetTarget / probe / rep / confirm | completion | v4-return-ends-replay | Stated |
| `R24.L165.S10` — Its agent keeps its session. | resetTarget / probe / rep / confirm | completion | v4-return-ends-replay | Stated |
| `R24.L165.S11.C1` — Legion tells that agent that the run ended and why | resetTarget / notices | No independent monitor | replay-ended-notice | Behavior only: no property checks exact recipient/reason. Actual message uses [v-returns-together]. |
| `R24.L165.S11.C2` — it takes no later report of that run | Rep.runs / reportRun / liveTargets / resolvedRun | doneStays, verificationLifecycle | v4-return-ends-replay, run-history | Late run-0 evidence records the old execution's defect without resetting run 1. Stored transport tokens use [v-workflow-identity]. |
| `R24.L165.S12` — Each such step keeps the stale pass that it had before. | resetTarget / probe / rep / confirm | completion | v4-return-ends-replay | Stated |
| `R24.L165.S13` — So it runs again at the head that holds the rework, once the last step of the task passed again. | resetTarget / probe / rep / confirm | completion | v4-return-ends-replay | Stated |
| `R24.L167.S1.C1` — A task that needs an attesting task, which is a task with steps that attest and no implementation step, starts from the head that its steps passed, joined with each commit that they pushed (R26) | inputHead / startTask / base | attestedMerge | v-adopt-head | Stated |
| `R24.L167.S1.C2` — the agent of its first step repairs a join that conflicts (R8) | External mechanism | — | — | External: Git conflict repair. [v-nested] |
| `R24.L167.S2` — The steps that attest it read that join with the rest of its change. | inputHead / startTask / base | attestedMerge | v-adopt-head | Stated |
| `R24.L167.S3` — The tasks that a task builds on are each task that it names in `needs`, and each task that a task holding it as a part, at any level, names there. | upstream / facts.tracked / facts.downstream | attestedMerge | v-adopt-head | Stated |
| `R24.L167.S4` — Each task that one of these tasks needs or holds as a part is also one, and so on. | upstream / facts.tracked / facts.downstream | attestedMerge | v-adopt-head | Stated |
| `R24.L167.S5` — A task that needs an implementation task starts when that task passed its own steps, before it is attested. | startTask / needsAllow / inputHead | startOrder | start-needs | Stated |
| `R24.L167.S6` — It also starts from the head of each task that it builds on and that a step attests, where each step that attests that task has a current pass at that head. | startTask / attestedAt | attestedMerge | v-adopt-head | Stated |
| `R24.L167.S7` — When a step that attests fails a task, Legion tells the agent of each started task that needs that task's work, directly or through other tasks, on its Envoy role topic: which task failed, and at which head. | tellFailure / recipients | No independent monitor | replay-ended-notice | Behavior only: abstract task notice has no per-agent/head payload. [v-attest] proves message recipients and heads externally. |
| `R24.L167.S8` — Each time a task is attested at a new head, Legion tells that head to the agent of each started task that needs its work, directly or through other tasks. | captureCertificates / tellAttested / toTell | completionOnFixtures | v-notify-head | Stated |
| `R24.L167.S9` — This includes its first attestation. | captureCertificates / tellAttested / toTell | completionOnFixtures | v-notify-head | Stated |
| `R24.L167.S10` — Legion stops and restarts none of them. | tellAttested / doTakeHead | doneStays | v-notify-head | Effects do not reset task phases. No dedicated stop/restart-on-notice fault. |
| `R24.L167.S11.C1` — Each agent decides when it takes such a head into its work | doTakeHead / earlySatisfied / finishChecks | attestedMerge | take-offer, v-adopt-head | Stated |
| `R24.L167.S11.C2` — it takes it before its task is done | doTakeHead / earlySatisfied / finishChecks | attestedMerge | take-offer, v-adopt-head | Stated |
| `R24.L167.S12` — For a task at its merge, the merger takes it (R13). | doTakeHead / earlySatisfied / finishChecks | attestedMerge | take-offer, v-adopt-head | Stated |
| `R24.L167.S13` — A task is not done, and does not merge, until its head holds the head of each task that it builds on and that a step attests, and each step that attests that task has a current pass at that head. | doTakeHead / earlySatisfied / finishChecks | attestedMerge | take-offer, v-adopt-head | Stated |
| `R24.L167.S14` — It is also not done until each step that attests it and its last step have a current pass at its own head. | certificateRun / attestedRun / mergerStarts / lastAtHead / broken | attestedDone, attestedMerge, lastStepPass | all-attesters, refuse-steps-and-owner | The independent audit checks the final declared group's own successful current reads, including graph revisions. |
| `R24.L167.S15` — A task whose steps attest other tasks and that has no implementation step is done only once each task that it attests is done. | targetsDone / finishChecks | completionOnFixtures | v-targets-done | Stated |
| `R24.L169.S1` — The third group of an experiment (R19) is outside this rule and R26. | admits / certificateRun / Composition.experiment | attestedDone | declaration-admission | The owner-only exception is explicit. |

### R25

| Exact clause ID and quote | Actual action/helper | Independent property | Planted fault | Source verdict / external proof |
| --- | --- | --- | --- | --- |
| `R25.L173.S1` — Steps of one task that the plan joins run together on one head. | enter / acquire / settle | onlyAllowedStarts | group-reported | Stated |
| `R25.L173.S2.C1` — When the step before them passed, Legion starts each of them at that head | enter / acquire / settle | onlyAllowedStarts | group-reported | Stated |
| `R25.L173.S2.C2` — a step whose agent does another step starts at that head when its agent is free (R6) | enter / acquire / settle | onlyAllowedStarts | group-reported | Stated |
| `R25.L173.S3.C1` — When one of them failed, Legion returns the task once, after each of them reported on that head, to the earliest step that the reports name (R7) | enter / acquire / settle | onlyAllowedStarts | group-reported | Stated |
| `R25.L173.S3.C2` — the return carries every report | enter / acquire / settle | onlyAllowedStarts | group-reported | Stated |
| `R25.L173.S4` — Where that step runs as a fix, the fix gets the reports (R7a). | fixEligible / startFix / runFix / afterFix | onlyAllowedStarts, oneFixPerHead, fixAlone | fix-eligible, fix-once, fix-only-push, fix-drained | Stated |
| `R25.L173.S5` — Each review step among them gets the commit that its own last run on that task read (R11). | External mechanism | — | — | External: previous review commit in launch. [v-review-range] |
| `R25.L173.S6` — Such a return counts as one review round where a report of it requests changes. | requestsChanges / Fix.reviews / countReturns / returnBroken | returnAccounting | return-counts, deferred-review | Both the joined barrier and an external review deferred to a fix retain one causal review round. |
| `R25.L173.S7` — The default steps put the tester and the reviewer together. | defaultPlan / defaultBarrier / acceptableSettlement | onlyAllowedStarts | default-common-head | Stated |
| `R25.L173.S8.C1` — The owner's acceptance then starts only when both passed the same head | defaultPlan / defaultBarrier / acceptableSettlement | onlyAllowedStarts | default-common-head | Stated |
| `R25.L173.S8.C2` — the owner reads that head once | defaultPlan / defaultBarrier / acceptableSettlement | onlyAllowedStarts | default-common-head | Stated |

### R26

| Exact clause ID and quote | Actual action/helper | Independent property | Planted fault | Source verdict / external proof |
| --- | --- | --- | --- | --- |
| `R26.L177.S1` — No agent passes behavior that it wrote. | canPass / authored / attestedRun / Pass.agent | noOwnPass | own-pass | own-pass alone remains redundant with substitution and refusal. |
| `R26.L177.S2` — An agent decides no check, and passes no task that it attests, at a head where it made a commit in an implementation step of the change. | canPass / authored / attestedRun / Pass.agent | noOwnPass | own-pass | The composite c-properties control removes both protections separately. |
| `R26.L177.S3` — A step that attests can push a commit that changes no behavior, such as wording, comments, names, formatting or documents. | canPass / CLEANUPS / doPass | noOwnPass | own-pass | Behavior classification is input [v-own-work]. |
| `R26.L177.S4` — Before it passes that head, a subagent of its own reviews that commit. | External mechanism | — | — | External: cleanup subagent and behavioral-change judgment. [v-own-work] |
| `R26.L177.S5` — When it is not sure that a commit changes no behavior, or its subagent does not agree, the change goes back to the implementer. | External mechanism | — | — | External: cleanup subagent and behavioral-change judgment. [v-own-work] |
| `R26.L177.S6` — A change of behavior goes back to the implementer as a failed attestation (R24). | localReturn / ownReturn / settle / resetTarget | onlyAllowedStarts | return-destination, v3-return-together | Agent classifies behavior externally [v-own-work]. |
| `R26.L177.S7` — Each role that decides at a head reads which agent recorded each pass there, by its session. | Pass.agent / passesAt / attestedRun / authored | noOwnPass, attestedDone | own-pass, all-attesters | Passes retain reporter and target run identities. |
| `R26.L177.S8` — A pass counts for nothing where its recorder made a commit in an implementation step of the change that the pass judged. | Pass.agent / attestedRun / authored | noOwnPass, attestedDone | own-pass, all-attesters | Historical authors are not rewritten by new sessions. |
| `R26.L177.S9.C1` — A person's commit has no agent | External mechanism | — | — | External: human-authored Git commits. The v35 cases do not directly supply a human-authored-commit row. [v-own-work] |
| `R26.L177.S9.C2` — it bars no agent | External mechanism | — | — | External: human-authored Git commits. The v35 cases do not directly supply a human-authored-commit row. [v-own-work] |
| `R26.L177.S10` — Dispatch's state of a check reads no recorder, as R11 of dispatch://INFRA-4930/spec at version 46 says. | External mechanism | — | — | External: Dispatch check result comparison. [v-checks-scope] |
| `R26.L177.S11.C1` — The testing step holds the rule there | External mechanism | — | — | External: role judgments and prompt-before-program policy. [v-own-work] |
| `R26.L177.S11.C2` — it keeps only an earlier pass that counts | External mechanism | — | — | External: role judgments and prompt-before-program policy. [v-own-work] |
| `R26.L177.S11.C3` — it runs each other check itself (R27) | External mechanism | — | — | External: role judgments and prompt-before-program policy. [v-own-work] |
| `R26.L177.S12.C1` — The role texts hold this rule | External mechanism | — | — | External: role judgments and prompt-before-program policy. [v-own-work] |
| `R26.L177.S12.C2` — no gate refuses such a pass until scored runs show that the texts fail | External mechanism | — | — | External: role judgments and prompt-before-program policy. [v-own-work] |

### R27

Root v49 replaces rows `R27.L181.S8.C1`–`R27.L181.S9` below with `V49.R27.L183.S8.C1`–`V49.R27.L183.S8.C3`: a forward merge of main is no change of the task's work, a pass that counts before it counts after it, and no testing or review round starts again for it.
The replaced rows keep their v44 text and mapping as source history. Their `git show --remerge-diff` read and rerun of changed checks are no current obligation.
`R27.L181.S1`–`R27.L181.S7.C2` and `R27.L181.S10`–`R27.L181.S17` keep their exact text at root v49, as sentences S1–S7 and S9–S16 of line 183.
The “Conflict resolution uses v-merge” verdict of `R27.L181.S1`–`R27.L181.S7.C2` refers to v44's read. The current merge procedure is [v49-merge].

| Exact clause ID and quote | Actual action/helper | Independent property | Planted fault | Source verdict / external proof |
| --- | --- | --- | --- | --- |
| `R27.L181.S1` — The testing step decides each `before_merge` check of the branch that it tests and that no CI job runs. | External mechanism | — | — | External: per-check negative controls, recorder validity and changed-input decisions. Conflict resolution uses v-merge. [v-own-work] |
| `R27.L181.S2` — Where no testing step attests a task, a step of review that attests it runs these checks. | External mechanism | — | — | External: per-check negative controls, recorder validity and changed-input decisions. Conflict resolution uses v-merge. [v-own-work] |
| `R27.L181.S3` — At the first head that it tests, it runs each such check with one negative control. | External mechanism | — | — | External: per-check negative controls, recorder validity and changed-input decisions. Conflict resolution uses v-merge. [v-own-work] |
| `R27.L181.S4` — At a later head, it runs each such check that has no earlier pass that counts (R26). | External mechanism | — | — | External: per-check negative controls, recorder validity and changed-input decisions. Conflict resolution uses v-merge. [v-own-work] |
| `R27.L181.S5` — For a check that has such a pass, it reads what changed since the head of that pass. | External mechanism | — | — | External: per-check negative controls, recorder validity and changed-input decisions. Conflict resolution uses v-merge. [v-own-work] |
| `R27.L181.S6` — It runs the check again, with one negative control, where the change can affect it. | External mechanism | — | — | External: per-check negative controls, recorder validity and changed-input decisions. Conflict resolution uses v-merge. [v-own-work] |
| `R27.L181.S7.C1` — Otherwise it decides whether the pass still holds at the new head | External mechanism | — | — | External: per-check negative controls, recorder validity and changed-input decisions. Conflict resolution uses v-merge. [v-own-work] |
| `R27.L181.S7.C2` — it runs the check again where the pass does not hold | External mechanism | — | — | External: per-check negative controls, recorder validity and changed-input decisions. Conflict resolution uses v-merge. [v-own-work] |
| `R27.L181.S8.C1` — A merge of main that resolved a conflict is read the same way | External mechanism | — | — | External: per-check negative controls, recorder validity and changed-input decisions. Conflict resolution uses v-merge. [v-own-work] |
| `R27.L181.S8.C2` — the reader reads the resolution (`git show --remerge-diff`) | External mechanism | — | — | External: per-check negative controls, recorder validity and changed-input decisions. Conflict resolution uses v-merge. [v-own-work] |
| `R27.L181.S8.C3` — compares the pull request's own change before and after the merge | External mechanism | — | — | External: per-check negative controls, recorder validity and changed-input decisions. Conflict resolution uses v-merge. [v-own-work] |
| `R27.L181.S8.C4` — runs again only the checks whose behavior or inputs changed | External mechanism | — | — | External: per-check negative controls, recorder validity and changed-input decisions. Conflict resolution uses v-merge. [v-own-work] |
| `R27.L181.S9` — Where none changed, no testing or review round starts again (dispatch://INFRA-6534/ask/03b6f9b1-46cf-4d57-87a2-97e6037e006c). | External mechanism | — | — | External: per-check negative controls, recorder validity and changed-input decisions. Conflict resolution uses v-merge. [v-own-work] |
| `R27.L181.S10` — A check can name the branches that it belongs to. | External mechanism | — | — | External: actual branch selection, due state and head comparison. [v-checks-scope] |
| `R27.L181.S11` — A part is a pull request of the issue on a branch that a check names. | External mechanism | — | — | External: actual branch selection, due state and head comparison. [v-checks-scope] |
| `R27.L181.S12` — The checks of a branch are the checks that name it, and for a branch that no check names, the checks that name no branch. | External mechanism | — | — | External: actual branch selection, due state and head comparison. [v-checks-scope] |
| `R27.L181.S13.C1` — A check of a part of the issue names the branch of that part | External mechanism | — | — | External: actual branch selection, due state and head comparison. [v-checks-scope] |
| `R27.L181.S13.C2` — it holds at the head of that part alone | External mechanism | — | — | External: actual branch selection, due state and head comparison. [v-checks-scope] |
| `R27.L181.S14` — A check that names no branch is a check of the whole issue. | External mechanism | — | — | External: actual branch selection, due state and head comparison. [v-checks-scope] |
| `R27.L181.S15.C1` — While a part of the issue is open, such a check is not yet due | External mechanism | — | — | External: actual branch selection, due state and head comparison. [v-checks-scope] |
| `R27.L181.S15.C2` — Dispatch compares it with no head | External mechanism | — | — | External: actual branch selection, due state and head comparison. [v-checks-scope] |
| `R27.L181.S15.C3` — no pass stands for it | External mechanism | — | — | External: actual branch selection, due state and head comparison. [v-checks-scope] |
| `R27.L181.S16` — Once no part is open, Dispatch compares it with each open head. | External mechanism | — | — | External: actual branch selection, due state and head comparison. [v-checks-scope] |
| `R27.L181.S17` — Where no pull request on the branches of a check is open, Dispatch compares the check with the final head of the one that merged last. | External mechanism | — | — | External: actual branch selection, due state and head comparison. [v-checks-scope] |

### R28

| Exact clause ID and quote | Actual action/helper | Independent property | Planted fault | Source verdict / external proof |
| --- | --- | --- | --- | --- |
| `R28.L185.S1` — A sub-issue is the sub-workflow that its parent includes, not a second execution of that work. | original / issueDefs / initialGraph / admit | identity | canonical-admission, start-reservation | Pages/record projections use external [v-workflow-identity] [v-workflow-views]. |
| `R28.L185.S2` — Its own page and its parent's workflow read the same canonical identity, selected definition, execution records, ownership and evidence. | original / issueDefs / initialGraph / admit | identity | canonical-admission, start-reservation | Pages/record projections use external [v-workflow-identity] [v-workflow-views]. |
| `R28.L185.S3` — A parent reference starts no independent copy. | original / issueDefs / initialGraph / admit | identity | canonical-admission, start-reservation | Pages/record projections use external [v-workflow-identity] [v-workflow-views]. |
| `R28.L185.S4` — Each level can include sub-issues in the same way. | original / issueDefs / initialGraph / admit | identity | canonical-admission, start-reservation | Pages/record projections use external [v-workflow-identity] [v-workflow-views]. |
| `R28.L187.S1` — Task work readiness and issue completion are different facts. | childReady / doSubReport / needsAllow | childWaitsAndReadiness | child-work-not-checks, owner-ready-at-subject | Stated |
| `R28.L187.S2` — Parts can finish, join and receive their owner's pass before deployment checks pass. | childReady / doSubReport / needsAllow | childWaitsAndReadiness | child-work-not-checks, owner-ready-at-subject | Stated |
| `R28.L187.S3` — Dependencies use the work milestones of R7, R10 and R24. | childReady / doSubReport / needsAllow | childWaitsAndReadiness | child-work-not-checks, owner-ready-at-subject | Stated |
| `R28.L187.S4` — Issue completion follows R22, including the manual-close exception. | canClose / closeEligible / manualClose / interruptions | closeOnlyWhenDone, completion, externalInterruption | close-agreed, close-included, manual-no-pass, interruption-scope | Work readiness is distinct from delivered work and verified close. A met milestone remains usable even while its producer's selected delivery route is interrupted. |
| `R28.L187.S5` — Both views show pending verification. | External mechanism | — | — | External: pending-verification rendering. [v-workflow-views] |
| `R28.L187.S6` — Neither a finished task nor a closed conversation manufactures a check pass. | doMerge / manualClose(i) / graph.checkPasses | closeOnlyWhenDone | manual-no-pass, cancellation-no-pass | Only authoritative checkEvidence adds an agreed check pass. |
| `R28.L189.S1` — A composition changes no repository's merge rules. | External mechanism | — | — | External: GitHub repository rules. [v-merge] |
| `R28.L189.S2` — A child may merge separately or contribute to a containing merge, as its plan states. | repositoryMerges / mergesItself / canMerge / doMerge | mergeOrder | separate-merge, merge-needs, repository-subjects | A foreign repository's work merges locally. Same-repository work may join its containing subject. |
| `R28.L189.S3` — Its evidence names the actual merge that contains its work. | MergeRecord / mergeRecord / looksFor / checkEvidence | closeOnlyWhenDone, verificationLifecycle | production-look, production-reopen | Retained task/run units and requiring issues identify the actual subject. Concrete Git/head comparison uses [v-workflow-identity] [v-checks-scope]. |
| `R28.L189.S4` — Merely adding an issue view creates no extra pull request, retro or production check. | original / issueDefs / initialGraph / admit | identity | canonical-admission, start-reservation | No view-specific task is allocated. Actual pull request creation is external [v-workflow-identity]. |

### R29

| Exact clause ID and quote | Actual action/helper | Independent property | Planted fault | Source verdict / external proof |
| --- | --- | --- | --- | --- |
| `R29.L193.S1` — Tasks can need original executable tasks in parent and child workflows. | resolveAlias / resolveWork / compositionRefusals / composedPlan / waitCycle | composedWaits | composition-resolves, composition-cycle | Stated |
| `R29.L193.S2` — The initial delivery supports one selected parent-child composition: its parent, descendants and sibling branches. | resolveAlias / resolveWork / compositionRefusals / composedPlan / waitCycle | composedWaits | composition-resolves, composition-cycle | Stated |
| `R29.L193.S3` — Aliases resolve before its wait graph is built. | resolveAlias / resolveWork / compositionRefusals / composedPlan / waitCycle | composedWaits | composition-resolves, composition-cycle | Stated |
| `R29.L193.S4` — It permits parent-to-child and child-to-parent dependencies when their complete event waits have no cycle. | resolveAlias / resolveWork / compositionRefusals / composedPlan / waitCycle | composedWaits | composition-resolves, composition-cycle | Stated |
| `R29.L193.S5` — A reference retains its issue and task identity. | resolveAlias / resolveWork / compositionRefusals / composedPlan / waitCycle | composedWaits | composition-resolves, composition-cycle | Stated |
| `R29.L193.S6` — Two issues can each have a task called `build` without sharing that task. | resolveAlias / resolveWork / compositionRefusals / composedPlan / waitCycle | composedWaits | composition-resolves, composition-cycle | Stated |
| `R29.L193.S7` — References resolve against selected plan versions, never unpublished edits. | resolveAlias / resolveWork / compositionRefusals / composedPlan / waitCycle | composedWaits | composition-resolves, composition-cycle | Stated |
| `R29.L193.S8` — Planner elements are not executable tasks. | resolveAlias / resolveWork / compositionRefusals / composedPlan / waitCycle | composedWaits | composition-resolves, composition-cycle | Stated |
| `R29.L195.S1` — Only affected tasks wait. | explicitStart / noBlanketWait / canStartTask | composedWaits, childWaitsAndReadiness | affected-waits, child-work-not-checks | Stated |
| `R29.L195.S2` — An open child stops no unrelated parent task, task acceptance or permitted merge. | explicitStart / noBlanketWait / canStartTask | composedWaits, childWaitsAndReadiness | affected-waits, child-work-not-checks | Stated |
| `R29.L195.S3` — The enclosing issue still waits for its included work and checks before closing. | canClose(i) / commissionedRefs / activeIssues / graph.checks | closeOnlyWhenDone | close-done, close-agreed, close-included | Consumed Done runs remain fixed. Unfinished retired work follows its replacement without adding unrelated parent work. |
| `R29.L195.S4` — A dependency across repositories supplies each repository's revision separately. | repository / receiveHead / graph.revisions / sameRepository | composedWaits | repository-subjects | Stated |
| `R29.L195.S5.C1` — It does not merge unrelated Git histories | repository / receiveHead / graph.revisions / sameRepository | composedWaits | repository-subjects | Stated |
| `R29.L195.S5.C2` — transfer a pass between repositories | Pass.target / graph.checks / checkEvidence / receiveHead | noOwnPass, closeOnlyWhenDone | repository-subjects, close-included | Passes are task-specific. Check evidence is authoritative per issue/check/subject. Actual repository comparison uses [v-parent-child-needs] [v-checks-scope]. |
| `R29.L197.S1` — Registration validates the complete candidate composition, including implicit group starts, readiness, attestation and merge waits. | compositionRefusals / holdViews / blockedEvents / waitCycleWith | composedWaits | composition-cycle, composition-holds | Registration and later selection include bound child holds. `holdCycleRegistrationRefusedTest` checks qualified cycle endpoints. |
| `R29.L197.S2` — Missing work, inaccessible work and cycles are refused with their qualified endpoints. | unresolved / compositionRefusals / graph.refusals | composedWaits | composition-resolves, composition-cycle | Missing/access/cycle endpoint assertions are in v44_test. There is no separate monitor of every endpoint payload. |
| `R29.L197.S3` — An interrupted or refused registration activates none of its changes. | doProposeVersion / interruptVersion / broken | composedWaits | refusal-atomic | The transition audit compares all state except delivery, budgets, notices, refusal endpoints and measure. |
| `R29.L197.S4` — A selected task cannot disappear while another selected plan needs it. | versionRefusals / referencesPresent / compositionRefusals | versionReferences, composedWaits | version-references, composition-resolves | The accepted definition retains local and qualified referenced work. |
| `R29.L197.S5` — Existing running-task change rules remain. | changedTasks / versionRefusals / deliveredEdits | versionEditable, versionOwned | version-task-editable, version-task-owner | Actual accepted changes are audited independently of the refusal guard. Text-only updates use [v-change]. |
| `R29.L199.S1` — The permanent identity and claim model does not require parentage. | resolveAlias / resolveWork / compositionRefusals / composedPlan / waitCycle | composedWaits | composition-resolves, composition-cycle | Identity uses issue/block qualification. Independent-group references are explicit refusals, not an implemented independent-group relationship. |
| `R29.L199.S2` — This delivery begins with parent-child relationships. | resolveAlias / resolveWork / compositionRefusals / composedPlan / waitCycle | composedWaits | composition-resolves, composition-cycle | Identity uses issue/block qualification. Independent-group references are explicit refusals, not an implemented independent-group relationship. |
| `R29.L199.S3` — Extending relationships across independent issue groups must not require copying tasks, replacing identities or another execution engine. | resolveAlias / resolveWork / compositionRefusals / composedPlan / waitCycle | composedWaits | composition-resolves, composition-cycle | Identity uses issue/block qualification. Independent-group references are explicit refusals, not an implemented independent-group relationship. |
| `R29.L199.S4` — A relationship this release cannot execute is refused explicitly, not silently ignored. | resolveAlias / resolveWork / compositionRefusals / composedPlan / waitCycle | composedWaits | composition-resolves, composition-cycle | Identity uses issue/block qualification. Independent-group references are explicit refusals, not an implemented independent-group relationship. |

### R30

| Exact clause ID and quote | Actual action/helper | Independent property | Planted fault | Source verdict / external proof |
| --- | --- | --- | --- | --- |
| `R30.L203.S1` — Teams take responsibility for original work rather than close an issue and copy its tasks. | original / issueDefs / initialGraph / admit | identity | canonical-admission, start-reservation | Stated |
| `R30.L203.S2` — The model has three cases. | original / issueDefs / initialGraph / admit | identity | canonical-admission, start-reservation | Stated |
| `R30.L205.S1.C1` — For an unplanned, unclaimed issue, the active owner can include it as a child workflow | takeover / canProposeVersion / subworkflow-selected | identity, childWaitsAndReadiness | canonical-admission, subworkflow-selected | Stated |
| `R30.L205.S1.C2` — plan its work before execution | takeover / canProposeVersion / subworkflow-selected | identity, childWaitsAndReadiness | canonical-admission, subworkflow-selected | Stated |
| `R30.L205.S2` — A queued independent start cannot also create another execution owner. | original / issueDefs / initialGraph / admit | identity | canonical-admission, start-reservation | Stated |
| `R30.L207.S1` — For an existing workflow, takeover changes its managing owner and, when requested, its parent. | takeover / reparentRefusal / runtimePlan / managementBroken | handoverAndClaims | reparent-supported, handover-preserves | A selected workflow may reparent. Full selected composition/default holds are validated while its worker continues unchanged. |
| `R30.L207.S2` — It retains its selected plan, position, branches, commits, sessions, attempts, verdicts, defects, questions and pending work. | takeover / sameExecution / managementBroken | handoverAndClaims | handover-preserves | Represented execution, named defects and authors remain. Actual branches, stored attempts and questions use [v-workflow-handover]. |
| `R30.L207.S3` — Prior admission is not by itself a reason to reject takeover of unclaimed work. | takeoverAllowed / takeover | handoverAndClaims | handover-ack | No prior-admission guard exists. Real stored-work admission uses [v-unplanned-takeover]. |
| `R30.L207.S4` — A live managing claim requires an acknowledged handover. | currentAck / acked / takeoverAllowed | handoverAndClaims | handover-ack, ack-current | The acknowledgement identifies current holder, requester and fence. Old acknowledgements authorize nothing. |
| `R30.L207.S5` — Current workers retain their identities and reports. | takeover / sameExecution / graph.authors | identity, handoverAndClaims | handover-preserves, session-authorship | Current worker reservations and all represented execution remain. |
| `R30.L207.S6.C1` — Changing the manager does not restart their steps | takeover / sameExecution | handoverAndClaims | handover-preserves | `acknowledgedHandoverPreservesExecutionTest` compares unchanged runtime. |
| `R30.L207.S6.C2` — turn another agent into their recorded author | graph.authors / managementBroken | identity, handoverAndClaims | session-authorship, handover-preserves | Commit authors remain immutable across replacement and handover. |
| `R30.L209.S1` — For a ready subset, a team claims the original executable tasks. | claim / claimAllowed | handoverAndClaims | claim-source, claim-exclusive | Task completion retains original IDs. Automatic close still requires all present tasks done. |
| `R30.L209.S2` — It does not take ownership of the source issue's entire plan. | claim / claimAllowed | handoverAndClaims | claim-source, claim-exclusive | Task completion retains original IDs. Automatic close still requires all present tasks done. |
| `R30.L209.S3` — Other source tasks and their management remain. | claim / claimAllowed | handoverAndClaims | claim-source, claim-exclusive | Task completion retains original IDs. Automatic close still requires all present tasks done. |
| `R30.L209.S4` — Completion records attach to the original tasks. | claim / claimAllowed | handoverAndClaims | claim-source, claim-exclusive | Task completion retains original IDs. Automatic close still requires all present tasks done. |
| `R30.L209.S5` — Completing that subset does not close the source issue's remaining work. | claim / claimAllowed | handoverAndClaims | claim-source, claim-exclusive | Task completion retains original IDs. Automatic close still requires all present tasks done. |
| `R30.L211.S1` — A claim is an execution assignment, not permission to rewrite another owner's plan or its requirements. | claim / claimAllowed | handoverAndClaims | claim-source, claim-exclusive | Stated |
| `R30.L211.S2` — An existing live task claim is not taken. | claim / claimAllowed | handoverAndClaims | claim-source, claim-exclusive | Stated |
| `R30.L211.S3.C1` — Claims, handovers and admission serialize against one ownership decision | claim / takeover / admit / command / versionRefusals | handoverAndClaims | management-fence, claim-exclusive | One atomic action commits each reservation or management decision. |
| `R30.L211.S3.C2` — fence stale starts and management commands | admissionAllowed / commandAllowed / versionRefusals | handoverAndClaims | management-fence | `staleCommandAndPlanActOnNothingTest` rejects delayed stop and plan delivery. |
| `R30.L211.S4` — Success leaves one execution of each unit. | executors / claim / admit / managementBroken | identity, handoverAndClaims | canonical-admission, claim-exclusive | Independent and parent-view starts share one reservation. |
| `R30.L211.S5.C1` — A competing request names its holder or unmet condition | Answer / requestOf / consumedRequests / answersTo / answered | handoverAndClaims | refusal-answers | The new answer must identify the exact consumed takeover, claim, queued start or command, including its recipient, subject and applicable fence/parent/subset fields. Every reason string is not independently compared. |
| `R30.L211.S5.C2` — changes nothing | managementBroken / sameExecution / consumedRequests | handoverAndClaims | handover-preserves, management-fence | Refusal consumes its request and records its own answer without changing execution. Similar earlier answers cannot stand in for it. |
| `R30.L211.S6.C1` — A refusal is no instruction to abandon necessary work | External mechanism | — | — | External: owner coordination guidance. v35 guidance cases do not directly exercise claim refusals. [v-guidance-judge] |
| `R30.L211.S6.C2` — the owner coordinates the handover or resolves the actual prerequisite | External mechanism | — | — | External: owner coordination guidance. v35 guidance cases do not directly exercise claim refusals. [v-guidance-judge] |
| `R30.L213.S1` — The initial supported relationships are those of R29. | resolveAlias / resolveWork / compositionRefusals / composedPlan / waitCycle | composedWaits | composition-resolves, composition-cycle | Stated |
| `R30.L213.S2` — Source requirements, approvals, access checks and independent attestation remain. | sourceApproved / accessAllowed / deniedActor / canPass | startOrder, handoverAndClaims, noOwnPass | source-approval, execution-access, all-attesters | `pendingApprovalAndDeniedAccessHoldTest` covers pending child approval and denied subset execution. |
| `R30.L213.S3` — Adoption preserves effective repository and human metadata unless a separately authorized change alters them. | takeover / repository / managementBroken | handoverAndClaims | handover-preserves | Repository remains represented and fixed. Actual human metadata is a preserved external projection checked by [v-workflow-handover]. |
| `R30.L213.S4` — The selected plan determines additional agents. | original / issueDefs / initialGraph / admit | identity | canonical-admission, start-reservation | Stated |
| `R30.L213.S5` — No default second pipeline starts merely because the source has an issue key. | original / issueDefs / initialGraph / admit | identity | canonical-admission, start-reservation | Stated |
| `R30.L213.S6` — Work can use the active team's available assigned capacity. | External mechanism | — | — | External: real assigned capacity and additional allocations. [v-unplanned-takeover] |
| `R30.L213.S7` — Genuinely additional resources follow existing allocation rules. | External mechanism | — | — | External: real assigned capacity and additional allocations. [v-unplanned-takeover] |

### R31

| Exact clause ID and quote | Actual action/helper | Independent property | Planted fault | Source verdict / external proof |
| --- | --- | --- | --- | --- |
| `R31.L217.S1` — Canonicalization preserves existing issue keys, published references, document versions, work identities, step attempts, sessions, workspaces, branches, results, experiment assignments and unanswered questions. | canonicalize / sameExecution / managementBroken | identity, handoverAndClaims | cutover-preserves | The abstract cutover preserves represented runtime. Actual stored identities, workspaces and metadata use [v-workflow-upgrade]. |
| `R31.L217.S2` — It starts no work solely because a record changes form. | canonicalize / sameExecution | handoverAndClaims | cutover-preserves | `releaseAndCanonicalizationPreserveLiveWorkerTest` compares unchanged execution. |
| `R31.L217.S3` — Each selected sub-workflow receives one child view of its original work. | childIssue / sourceIssue / issueDefs / original | identity | declaration-admission | `inlinePartCanonicalWorkflowMappingTest` checks nested and every sim12 inline part. Actual persistence uses [v-workflow-upgrade]. |
| `R31.L217.S4` — Existing stored forms follow the pinned-writer procedure below. | External mechanism | — | — | External: pinned producer and stored-form conversion. [v-workflow-upgrade] |
| `R31.L217.S5` — A published but unselected declaration starts no work until its owner selects it. | graph.unplanned / canProposeVersion / canSubReport | childWaitsAndReadiness | subworkflow-selected | Stated |
| `R31.L219.S1` — A legacy parent-wide wait becomes the explicit waits of the task/start records it actually held. | graph.holds / boundaryClear / fileChild | childWaitsAndReadiness | legacy-task-waits, default-child-boundary, explicit-child-scope | The supplied legacy bindings are task-specific. Actual stored-form extraction uses [v-child-wait-defaults]. |
| `R31.L219.S2` — Default integration and newly filed unbound children follow the Design below. | graph.holds / boundaryClear / fileChild | childWaitsAndReadiness | legacy-task-waits, default-child-boundary, explicit-child-scope | The supplied legacy bindings are task-specific. Actual stored-form extraction uses [v-child-wait-defaults]. |
| `R31.L219.S3` — Its held position and reports remain. | graph.holds / boundaryClear / fileChild | childWaitsAndReadiness | legacy-task-waits, default-child-boundary, explicit-child-scope | The supplied legacy bindings are task-specific. Actual stored-form extraction uses [v-child-wait-defaults]. |
| `R31.L219.S4` — It does not prevent the owner from adding unrelated work. | graph.holds / boundaryClear / fileChild | childWaitsAndReadiness | legacy-task-waits, default-child-boundary, explicit-child-scope | The supplied legacy bindings are task-specific. Actual stored-form extraction uses [v-child-wait-defaults]. |
| `R31.L219.S5` — In-flight plans retain their selected versions and steps under R20. | takeover / authority / managementBroken | handoverAndClaims | handover-ack, handover-preserves, management-fence | canonicalize and cutover-preserves preserve represented selected execution. |
| `R31.L219.S6` — There is one advancing writer for each canonical unit across restart, replay and interrupted takeover. | original / issueDefs / initialGraph / admit | identity | canonical-admission, start-reservation | Atomic actions model ownership decisions, not persistence replay. [v-workflow-upgrade] proves actual replay. |
| `R31.L219.S7.C1` — Capacity projections count a binding once | External mechanism | — | — | External: capacity projection counts and supplying allocation. [v-workflow-upgrade] |
| `R31.L219.S7.C2` — identify which execution allocation supplies it | External mechanism | — | — | External: capacity projection counts and supplying allocation. [v-workflow-upgrade] |
| `R31.L221.S1` — Readers precede writers of new stored forms. | External mechanism | — | — | External: readers-before-writers and client compatibility rollout. [v-workflow-upgrade] |
| `R31.L221.S2` — Already deployed clients retain readable issue, plan, step and result projections throughout rollout. | External mechanism | — | — | External: readers-before-writers and client compatibility rollout. [v-workflow-upgrade] |
| `R31.L221.S3` — New operations require compatible clients before activation. | External mechanism | — | — | External: readers-before-writers and client compatibility rollout. [v-workflow-upgrade] |
| `R31.L221.S4.C1` — Unsupported operations refuse explicitly | resolveAlias / resolveWork / compositionRefusals / composedPlan / waitCycle | composedWaits | composition-resolves, composition-cycle | Only explicitly represented unsupported references refuse. Actual incompatible client operations use [v-workflow-upgrade]. |
| `R31.L221.S4.C2` — commit no partial transfer | resolveAlias / resolveWork / compositionRefusals / composedPlan / waitCycle | composedWaits | composition-resolves, composition-cycle | Only explicitly represented unsupported references refuse. Actual incompatible client operations use [v-workflow-upgrade]. |
| `R31.L221.S5` — Once canonical work is selected, an obsolete independent sub-workflow scheduler or blanket child-start gate cannot act beside it. | original / issueDefs / initialGraph / admit | identity | canonical-admission, start-reservation | noBlanketWait separately uses affected-waits and legacy-task-waits. |

### R32 — target-derived results and their workflow consequences

Source: dispatch://INFRA-3570/spec#b-w-ci-target@v45, line 225 of the approved root-v45 source copy.
Issue spec v38's R4 and plan v61 make only producing, deriving and recording the target-derived result an external-input boundary.
They do not exclude the result's workflow consequences.
The agreed producer/derivation proofs are [v-ci-target] and [v-ci-target-production] in dispatch://INFRA-8642/artifact/verification-md@v2.
They are approved checks, not a claim that their implementation merged or that they passed.

The 24 normative IDs below form the v45 inventory delta.
`S` numbers the ten normative sentences of R32. `C` splits a sentence without dropping its conditions.
The pass alternatives of S5 remain subject to S6 and S7.
The source attribution after S10 is not a normative clause.

| New clause ID and exact source text | Boundary or actual model action | Property / planted fault | Source mapping or agreed external proof |
| --- | --- | --- | --- |
| `V45.R32.L225.S1.C1` — A check that a Bazel test proves names that test's target | External check-selector representation | — | [v-ci-target], [v-ci-target-production]. The model receives an opaque check ID, not a Bazel label. |
| `V45.R32.L225.S1.C2` — and a test case of it where it needs one | External named-case selection | — | [v-ci-target], especially the absent named-case row. Case parsing is not a workflow action. |
| `V45.R32.L225.S1.C3` — in place of a CI job in `ci_check` | External selector schema and recording | — | [v-ci-target]. The selector's concrete stored form is not a second workflow check implementation. |
| `V45.R32.L225.S2.C1` — Each CI job that runs Bazel tests reports to Dispatch, for each test target that it ran, the target's result from Bazel's own record of the run | External result production and recording | — | [v-ci-target] compares reporting with a real run's copied records. [v-ci-target-production] compares deployed derived results with real records. |
| `V45.R32.L225.S2.C2` — whether Bazel ran the test or reused a result from its local or remote cache | External execution/cache provenance | — | [v-ci-target] covers executed, reused-local and reused-remote reports. |
| `V45.R32.L225.S2.C3` — whether the target is tagged `external` | External target-tag reporting | — | [v-ci-target] includes a tagged target and a control that omits the tag. |
| `V45.R32.L225.S2.C4` — and the test cases that the target's test log holds | External log/case reporting | — | [v-ci-target] compares the reported cases with the copied test log. |
| `V45.R32.L225.S3.C1` — The CI job that selects the targets of a change reports each test target that the change did not select | External selection reporting | — | [v-ci-target]. An absent target report is not itself an authoritative not-selected report. |
| `V45.R32.L225.S3.C2` — with the base commit that the selection compared the head with | External selection/base provenance | — | [v-ci-target] records the compared base. The model does not derive a head's result from that base. |
| `V45.R32.L225.S4` — Dispatch derives such a check's result at a head from these reports, whichever job or share made them. | External derivation, then `ciReport` or `checkEvidence` consumes its result | `current-ci`, `evidence-invalidates` concern consumption, not derivation | [v-ci-target], [v-ci-target-production]. The HEAD consequence row below maps the model's current-head binding. |
| `V45.R32.L225.S5.C1` — Three results count as a pass | External pass classification | — | [v-ci-target] tests the three alternatives, with local/remote reuse as separate cases. |
| `V45.R32.L225.S5.C2` — the check's result names the one it used | External result provenance | — | Both agreed checks require the derived result to name how it was found. |
| `V45.R32.L225.S5.C3` — a pass that ran at the head | External executed-result derivation | — | [v-ci-target] row 1. Model consumption remains head-specific below. |
| `V45.R32.L225.S5.C4` — a pass that Bazel reused at the head | External cached-result derivation | — | [v-ci-target] rows 2 and 3, subject to the `external` exception in S6. |
| `V45.R32.L225.S5.C5` — for a target that the selection reported as not selected, that target's pass at the base commit | External not-selected/base-result derivation | — | [v-ci-target] row 4 and its false-not-selected control. |
| `V45.R32.L225.S6` — For a target tagged `external`, a reused pass does not count. | External cache-policy derivation | — | [v-ci-target] row 10 rejects reuse but retains S5's valid not-selected/base case. |
| `V45.R32.L225.S7.C1` — There is no pass when a selected target has no report at the head | External no-pass derivation | — | [v-ci-target] row 6. A base pass cannot fabricate a current CI or agreed-check pass. |
| `V45.R32.L225.S7.C2` — when the base commit has no pass for a target not selected | External no-pass derivation | — | [v-ci-target] row 5. The CLOSE consequence below still requires authoritative evidence. |
| `V45.R32.L225.S7.C3` — when a named test case did not run | External no-pass derivation | — | [v-ci-target] row 9 and the job-conclusion negative control. |
| `V45.R32.L225.S7.C4` — or when the target was skipped | External no-pass derivation | — | [v-ci-target] row 8. Missing or skipped work is not supplied as a model pass. |
| `V45.R32.L225.S8` — A fail at the head is a fail. | `ciReport`, `checkEvidence`; then the FIX, POSTMERGE or POSTCLOSE path below | `oneFixPerHead`, `verificationLifecycle` / `fix-delivers`, `check-failure-next`, `post-close-notifies` | Derivation is proved by [v-ci-target] row 7. Acting on that failure remains model behavior. |
| `V45.R32.L225.S9.C1` — Wherever this spec speaks of a check that a CI job runs (R4, R7, R7a, R23 and R27), a check that names a target is one | All eight consequence rows below use the existing check-result paths | Existing properties and planted faults listed separately below | This clause is not an external gap. Concrete prompt wording and transport retain their existing named external proofs. |
| `V45.R32.L225.S9.C2` — and it fails at a head when Dispatch derives a fail for it there | `currentCi`, `ciReport`, `startFix`, `checkEvidence` | `oneFixPerHead`, `verificationLifecycle` / `fix-delivers`, `check-failure-next` | The input is the derived verdict for that check and head, not the aggregate job's conclusion. |
| `V45.R32.L225.S10` — A check that no Bazel test proves keeps `ci_check`. | External legacy-selector representation; unchanged model result input | — | [v-ci-target] row 11 retains the existing job selector. It grants no workflow exemption. |

The eight `V45.R32.EFFECT` rows elaborate S8 and S9 under the existing workflow clauses.
They are additional mapping rows, not eight more normative source clauses.
Their source and test citations refer to the source identity at the start of this README.
Except for the targeted repair measurements under Results, these paths have no completed full-batch outcome recorded.

| New consequence row ID | Workflow obligation and actual source | Property | Planted fault | Existing test source, not a run verdict |
| --- | --- | --- | --- | --- |
| `V45.R32.EFFECT.HEAD` | `checksOf`, `ciTaskOf`, `currentCi` and `ciReport` bind CI to a task's current head. `normalize` clears CI and fix reservations when `readHead` changes. `checkEvidence` consumes agreed subject validity, not Bazel reports. | `completionOnFixtures`, `closeOnlyWhenDone`, `verificationLifecycle` | `current-ci`, `evidence-invalidates`. No dedicated CI-reset fault is claimed. | `workflow_rules_test.qnt::mergerAtAttestedTest`; `v44_test.qnt::twoChecksFixedByOneCommitTest`, `invalidatedPassHoldsCloseTest`; `faults_deep_test.qnt::currentCiDeepTest`. |
| `V45.R32.EFFECT.ATTESTATION` | A CI pass creates no step attestation. `doPass` records run-bound `Pass` values. `attestedRun` and `certificateRun` require current independent step evidence. `finishChecks` also requires current CI. | `attestedDone`, `attestedMerge`, `noOwnPass` | `all-attesters`, `v-confirm-stale`, `v-adopt-head` | `faults_test.qnt::allAttestersTest` supplies CI pass yet detects missing attestation. `workflow_test.qnt::didStalePassTest`; `faults_deep_test.qnt::allAttestersDeepTest`, `vAdoptHeadDeepTest`. |
| `V45.R32.EFFECT.FIX` | `ciReport` records failures and delivers later failures to an open fix. `startFix` checks eligibility, captures the head and reserves checks. `runFix`, `endFix`, `failFix` and `afterFix` retain the session, exclusive-write and return rules. | `oneFixPerHead`, `fixAlone`, `onlyAllowedStarts`, `returnAccounting` | `fix-once`, `fix-only-push`, `fix-delivers`, `fix-failure` | `v44_test.qnt::twoChecksFixedByOneCommitTest`, `noCommitRerunKeepsChecksApartTest`, `failedFixReturnsToNamedStepTest`; `faults_v44_test.qnt::failureLeftToNoFixFaultTest`, `failedFixVerdictIgnoredFaultTest`. |
| `V45.R32.EFFECT.NOTICE` | `startFix` records the implementation notice. Without an eligible fix, `ciNotice` records the owner's notice and the existing no-implementer stop. `captureCertificates`/`tellAttested` retain the distinct attested-head notice path. | `oneFixPerHead`, `noSilentStuck`, `completion`. Exact CI payloads are not independently monitored. | `fix-delivers`, `v2-ci-stop`. `ci-notice-once` has no repeated-notice counting property. | `workflow_test.qnt::v2CiStopTest`; `workflow_rules_test.qnt::notifyWhileFixWaitsTest`; `v44_test.qnt::noCommitRerunKeepsChecksApartTest`. Actual prompt/message delivery remains [v-fix], [v-return]. |
| `V45.R32.EFFECT.OWNER` | After a no-fix CI notice, `ownerMayAct`, `rerunCi` and `returnByOwner` retain current-head owner actions and the eligible implementation destination. A separate role-defect notice can enable `ownerRepairReady` and a fully validated original R16 repair. | `completionOnFixtures`, `completion`, `onlyAllowedStarts`, `returnAccounting` | `action-owner-ci`, `action-owner-defect` | `workflow_rules_test.qnt::ownerReturnBeforeImplementationTest`; `faults_deep_test.qnt::actionOwnerCiDeepTest`; `v44_continuation_test.qnt::requiredOwnerRepairWaitsForItsNoticedCauseTest`, `noticedOwnerAddsOriginalRepairWithoutResumingInterruptedTaskTest`. Targeted results do not establish a full fair-owner proof. |
| `V45.R32.EFFECT.CLOSE` | `finishChecks` requires current CI. `closeEligible`/`canClose` require commissioned work, authoritative own/included passes, waiting causes and actual production looks. Actual automatic close supplies no interruption exemption. | `closeOnlyWhenDone`, `verificationLifecycle` | `close-agreed`, `close-included`, `evidence-invalidates` | `v44_test.qnt::cancellationWaitsForAgreedCheckTest`, `childVerificationHoldsCloseTest`, `invalidatedPassHoldsCloseTest`; `faults_v44_test.qnt::agreedCheckCloseFaultTest`, `readyChildOnlyCloseFaultTest`. |
| `V45.R32.EFFECT.POSTMERGE` | `checkEvidence` records the same issue's waiting check cause and owner notice after actual merged work. `productionEvidence` and `nextChange` retain separate look/continuation roles. A noticed role defect can instead be taken by valid original R16 repair work. | `verificationLifecycle`, `returnAccounting`, `completion` | `check-failure-next`, `next-change-work`, `action-owner-defect` | `v44_test.qnt::failedCheckAfterMergeRunsNextChangeTest`, `nextChangeEndsWhenItsCauseIsGoneTest`; `v44_continuation_test.qnt::noticedOwnerAddsOriginalRepairWithoutResumingInterruptedTaskTest`; `faults_v44_test.qnt::failedCheckQueuesNothingFaultTest`. |
| `V45.R32.EFFECT.POSTCLOSE` | A later authoritative failure invokes `afterClose` through `checkEvidence`, records the controller notice and does not reopen the issue. | `verificationLifecycle` | `post-close-notifies` | `v44_test.qnt::failedResultAfterCloseTellsControllerTest`; `faults_v44_test.qnt::failureAfterCloseReopensFaultTest`. |

The new Design section, “A check that names its test” (root-v45 source lines 490–495), explains the same producer boundary.
It distinguishes changing job shares from target identity, executed results from cache reuse, and authoritative not-selected/base evidence from a missing report.
It also explains the `external` exception and the unchanged-input assumption behind cache and base-result reuse.
The model consumes the resulting check/head verdict. It does not prove Bazel input declarations or parse `test-results.jsonl`.
The Design assigns R32's implementation to its child after #7710. This mapping adds no model merge dependency or claim of merged implementation.

### R33 — who creates an issue

Source: dispatch://INFRA-3570/spec#b-w-issue-create@v48, lines 231, 233 and 235 of the approved root-v48 source copy.
That version's served content SHA-256 is `79d6d011bc62753d968f56d933cf90ee0a195bdfed4bd66fec548e5efb4194e2`.
Roots v49 and v50 leave R33's text unchanged, so these 22 clauses carry forward to the current target with this v48 source citation and hash as their provenance.
Dispatch's enforcement of who can create an issue, by credential, scope, route, client and grant, is an external permission boundary.
The model has no Dispatch credential, `issue-create` scope, HTTP create route or client-authorization state.
No action of the model creates an issue: `initialGraph` fixes `graph.issues` from the input composition and the plan's inline sub-workflows (`issueDefs`).
The named issue-creation procedures are [v-issue-create-scope], [v-issue-create-production], [c-issue-create-receiver], [c-issue-create-clients] and [c-issue-create-rollout] in dispatch://INFRA-4117/artifact/verification-md@v39.
They are approved checks, not a claim that the enforcement merged or was turned on, or that any of them passed.

R33's clauses on a role's own plans and tasks, on existing work and on the child view of a selected sub-workflow name behavior that R16 and R28–R31 already require.
Their rows reuse those requirements' existing mappings, and name each row they reuse.
R33 adds no model action, property, permission monitor or planted fault.
That the scope does not hold back a selected child view is a Dispatch rule: [v-issue-create-scope]'s plan-selection case is its agreed proof, and no model property checks it.

The 22 normative IDs below form the v48 inventory delta.
`L` is the source line of each of R33's three paragraphs. `S` numbers the sentences of each line from 1: three on line 231, five on line 233 and two on line 235.
`C` splits a sentence without dropping its conditions.
The source attribution after `L235.S2` is not a normative clause.

| New clause ID and exact source text | Boundary or actual model action | Property / planted fault | Source mapping or agreed external proof |
| --- | --- | --- | --- |
| `V48.R33.L231.S1` — Only a person, the project's controller and an actor that a person grants can create a Dispatch issue. | External Dispatch permission boundary | — | [v-issue-create-scope], [v-issue-create-production], [c-issue-create-receiver]. No model action creates an issue, so the model has no creator to restrict. |
| `V48.R33.L231.S2` — An architect, a planner, an implementer, a tester, a reviewer and a merger cannot. | External Dispatch permission boundary | — | [v-issue-create-scope] expects refusals of A's architect (creates 1 and 2) and implementer (create 3); [v-issue-create-production] expects an architect's refusal in production. These roles trade under the issue pods' account: [c-issue-create-receiver] expects that account's broker token to be refused (case 3), and [c-issue-create-rollout] requires that no issue-pod account hold the marker. The planner, tester, reviewer and merger are not separate cases. |
| `V48.R33.L231.S3.C1` — They manage their own plans and tasks | `canProposeVersion` / `ownerRepairReady` / `versionRefusals` / `doProposeVersion`; `canStop` / `doStop` / `command` / `commandAllowed` | `versionEditable`, `versionOwned`, `versionReferences`, `completion`, `doneStays`, `handoverAndClaims` / `version-task-editable`, `version-task-owner`, `version-references`, `action-owner-defect`, `preserve-done`, `management-fence` | Existing R16 behavior, with the mappings of `R16.L123.S1` (a later version of the owner's plan) and `R16.L123.S4` (a stop of a task it wrote). R33 changes neither. [c-issue-create-rollout] requires the deployed instructions to keep ordinary task management. |
| `V48.R33.L231.S3.C2` — comment and ask | External Dispatch credential and permission mechanism | — | Gap: Dispatch's `issue-create` rule refuses a create while leaving comment and ask operations available. The model represents no Dispatch credential or API permission. |
| `V48.R33.L231.S3.C3` — and claim, execute, take over or contribute to existing work under R29 and R30 | `takeover` / `takeoverAllowed` / `currentAck` / `sameExecution`; `claim` / `claimAllowed`; `executors` / `admit`; `resolveAlias` / `resolveWork` / `compositionRefusals` / `composedPlan` / `waitCycle` | `handoverAndClaims`, `identity`, `composedWaits` / `reparent-supported`, `handover-preserves`, `handover-ack`, `ack-current`, `claim-source`, `claim-exclusive`, `canonical-admission`, `composition-resolves`, `composition-cycle` | Existing R29 and R30 behavior, with the mappings of `R30.L207.S1`–`R30.L207.S4` (takeover), `R30.L209.S1`–`R30.L209.S5` (a claim of, and contribution to, a ready subset), `R30.L211.S4` (one execution of each unit) and `R30.L213.S1` (R29's relationships). R33 changes none of these actions, and none of them creates an issue. |
| `V48.R33.L233.S1.C1` — Dispatch enforces the rule on every route that creates an issue | External route enforcement | — | [v-issue-create-scope] sends each create to `POST /api/v1/issues` and `POST /api/v2/issues`, with a negative control that bypasses each route alone. [c-issue-create-receiver] adds the external-reference create. The model has no HTTP issue-creation route. |
| `V48.R33.L233.S1.C2` — for every client | External client paths | — | [c-issue-create-clients] uses the real sign-in and agent-token flows, and checks that old clients keep their behavior while enforcement is off. [c-issue-create-receiver] covers a person's sign-in, a personal agent token and a broker token. |
| `V48.R33.L233.S1.C3` — with the scope `issue-create` | External scope definition | — | [c-issue-create-receiver] and [c-issue-create-clients]. The model does not validate `issue-create`. |
| `V48.R33.L233.S2.C1` — A credential that holds `person` or `issue-create` creates an issue as today | External credential check | — | [v-issue-create-scope] expects creates 4 and 6–9 to answer 201 on both routes. [c-issue-create-receiver] expects case 1, a person's sign-in, to answer 201 with the setting on; its negative control (d) requires `issue-create` alone and must fail the check. |
| `V48.R33.L233.S2.C2` — within the access its holder already has | External access rule | — | [c-issue-create-clients] expects the grant to give no P0, approval or token-mint authority, and the read-only write fence to stay effective. [v-issue-create-scope] expects each 201 create to make one issue, in the project it names. |
| `V48.R33.L233.S3.C1` — Dispatch refuses a create from any other credential | External credential check | — | [v-issue-create-scope] creates 1, 2, 3, 5 and 10 on both routes; [c-issue-create-receiver] cases 2 and 3 on each path; [v-issue-create-production] the architect's probe. |
| `V48.R33.L233.S3.C2` — names the missing scope | External refusal answer | — | Each of those checks expects the refusal to answer `403 ISSUE_CREATE_SCOPE_REQUIRED` and name `issue-create`. |
| `V48.R33.L233.S3.C3` — and creates nothing | External refusal atomicity | — | [v-issue-create-scope] expects neither project's issue list to hold a new issue; [c-issue-create-receiver] expects no issue, parent link or event; [v-issue-create-production] expects no issue of the probe's title. |
| `V48.R33.L233.S4` — A person grants the scope to an agent token or a sign-in. | External grant paths | — | [c-issue-create-clients]: browser consent through the real sign-in path, and the agent-token mint and edit APIs, including removal and restoration of the grant. [v-issue-create-scope] create 8 uses such a token. |
| `V48.R33.L233.S5.C1` — A deployment grants it to its controller's credential | External broker and deployment grant | — | [v-issue-create-scope] creates 4, 6 and 9, the last after a resume and after a replacement; [c-issue-create-rollout] inspects each controller's service account and broker entry; [v-issue-create-production] reads the controller's first issue after the switch. |
| `V48.R33.L233.S5.C2` — for that controller's own project only | External project limit | — | [v-issue-create-scope] expects create 5, A's controller in B, to be refused; its negative control (c) lets the marker cover every project that the credential covers and must fail the check. |
| `V48.R33.L233.S5.C3` — and to no other Legion role | External role limit | — | [v-issue-create-scope] expects creates 1, 2, 3 and 10 to be refused, and its negative control (d) marks the issue pods' account; [c-issue-create-rollout] requires that no issue-pod account hold the marker and that an unmarked fallback account receive no grant. |
| `V48.R33.L235.S1.C1` — An owner divides its work into sub-workflows of its plan (R29) | `resolveAlias` / `resolveWork` / `compositionRefusals` / `composedPlan` / `waitCycle`; `childIssue` / `sourceIssue` / `issueDefs` / `original` | `composedWaits`, `identity` / `composition-resolves`, `composition-cycle`, `declaration-admission` | Existing R29 and R31 behavior, with the mappings of `R29.L193.S1` and `R31.L217.S3`. An inline sub-workflow is a task of the owner's plan with `sub` set. |
| `V48.R33.L235.S1.C2` — not into issues that it files | No model action creates an issue | — | `initialGraph` fixes `graph.issues`, so the model has no owner create to refuse. `fileChild` makes an input issue a filed child of the root and records no creator. [c-issue-create-rollout] requires the deployed owner instructions to use plans and sub-workflows rather than filing issues; [v-issue-create-scope] and [v-issue-create-production] expect an architect's create to be refused. |
| `V48.R33.L235.S2.C1` — The child view of a selected sub-workflow is a view of that plan's work | `childIssue` / `sourceIssue` / `issueDefs` / `original` | `identity` / `declaration-admission` | Existing R31 behavior, with the mapping of `R31.L217.S3`. |
| `V48.R33.L235.S2.C2` — not an issue that the owner creates | `original` / `issueDefs` / `initialGraph` / `admit` | `identity` / `canonical-admission`, `start-reservation` | Existing R28 behavior, with the mappings of `R28.L185.S1` and `R28.L185.S3`: the child view is the sub-workflow that its parent includes, and a parent reference starts no independent copy. |
| `V48.R33.L235.S2.C3` — so the scope does not hold back its creation | External Dispatch permission boundary; the model has no `issue-create` scope to apply | — | [v-issue-create-scope]: an architect that holds neither `person` nor `issue-create` selects a plan with a new inline sub-workflow, and the check expects one child view, with no independent admission or second execution; its negative control (f) applies the caller's create scope to the child view and must fail the check. [c-issue-create-rollout] observes child-view selection without either scope before enforcement. No model property checks this. |

The new Design section, “Who creates an issue” (root-v48 source lines 479–490), places the same boundary in Dispatch.
Both create routes share one refusal, which the setting `DISPATCH_ISSUE_CREATE_SCOPE`, off by default, turns on.
A deployment puts the broker's grant marker only on its controller's own service account, and the grant covers creates in that controller's own project alone.
The rollout deploys readers before writers: Dispatch with the setting off, then the clients, then the broker's grant and the controller accounts, then the skills and role prompts that tell an owner to file no issue.
The setting turns on last, once owners in production can declare sub-workflows; until then, the rule holds by instruction alone.
The child view of a selected sub-workflow (R31) follows the rules of the plan that selects it, not the create scope of a caller.
The model does not implement credentials, HTTP create routes, grants or deployment order.
Its existing child-view identity is mapped above.
This mapping adds no model merge dependency, and claims neither merged enforcement nor an active setting.

Two checks of dispatch://INFRA-4117, Verification v41, name cases of rows above. The rows stay as they are.
[c-controller-exchange] boots the daemon in the kind sandbox with a real broker and a real Dispatch, in five configurations of `exchange_audience`, `dispatch_token_broker` and the controller-only exchange setting.
Let A be an exchange audience that the broker accepts. In its configuration (3), with `exchange_audience` A, `dispatch_token_broker` off and the setting on, it expects only the controller's pod to hold a projected token with audience A, under the controller service account.
In that configuration it expects the controller to present the credential that the broker traded for its own session, again after a resume and after a replacement, and the issue-pod role and the daemon to present the same credential kind, owner, service, session, project, project scope and scopes as in configuration (1), where all three present the configured shared credential.
Configurations (2) to (5) all set `exchange_audience` A. It expects configuration (2), with `dispatch_token_broker` and the setting off, to match the base commit with the same configuration, and configuration (5), with both on, to match configuration (4), with `dispatch_token_broker` on and the setting off.
Its cases concern the controller's credential of `V48.R33.L233.S5.C1` and the other roles of `V48.R33.L233.S5.C3`. It sends no create, and the project limit of `V48.R33.L233.S5.C2` stays with [v-issue-create-scope].
[c-issue-create-other-writes] is the comment and ask case of `V48.R33.L231.S3.C2`.
With `DISPATCH_ISSUE_CREATE_SCOPE` on, it expects a Legion role's broker credential, which holds neither `person` nor `issue-create`, to get `403 ISSUE_CREATE_SCOPE_REQUIRED` on both create routes, with no issue added, and `201` on both comment routes and both ask routes, with one new comment or ask for each and the role's session as its actor.
Both stay gaps of the model: it has no controller credential, broker exchange, comment or ask. The “Gap” verdict of `V48.R33.L231.S3.C2` stands; this paragraph adds only its external procedure.
Neither check is claimed to have run or passed, and no implementation, deployment or active setting is claimed.

### V49 — a forward merge of main (R13, R24 and R27)

Source: dispatch://INFRA-3570/spec at approved version 49, lines 113 (R13), 167 (R24's stale-pass paragraph) and 183 (R27) of the approved root-v49 source copy.
That version's served content SHA-256 is `a0782bc7283a6c1e3252be873f80b8a553f14250b4d2365d4248911ba1bbfe04`.
Root v50 keeps these three paragraphs unchanged, at the same lines, so these 15 clauses carry forward to the current target with this v49 source citation and hash as their provenance.
The architect's direction, dispatch://INFRA-6542/comment/3fb079c9-7711-45ba-b760-290dd31aabaa, names these three paragraphs as the only change at v49, and the rows they replace as external mechanisms.

Whether a commit is a forward merge is a Git classification outside the model.
It rests on the commit's parent count, on whether a parent is a commit of main, and on a comparison of the commit's tree with the clean merge of its parents.
The repository's required checks, the merger's decisions at GitHub and its conflict resolution are external too, and so is the rule that a forward merge needs no read and no new approval.
The model's `Head` is a `Set[int]` of commit IDs (`workflow.qnt`), with no parent edges, trees or file contents.
`startTask` is the only action that reads `mainSet` into a task's head, and no action merges main forward into a started task.
So a valid forward merge is no input of the model, and this delta adds no model action for it.

A change of the task's work still enters the model only through the existing paths: the commit of a step or a fix, and `receiveHead` in `startTask`, `rejoin`, `confirm`, `doSubReport` and `doTakeHead`.
At a task's merge, the model's change of work is a head that a needed task offers and `doTakeHead` takes, as the rows `R13.L111.S6`–`R13.L111.S8.C2` map.
`stepsWithStalePass` marks a pass whose read does not hold its target's current head, and `staleSteps` selects each step of the task that must run again.
`confirm` runs such a step again at the head that holds the change, and `canMerge` requires `finishChecks`, which holds only when `staleSteps` is empty.
`behavior` keeps the implementation-step commits of a head; it reads the same commit IDs and no Git metadata.
The model has no commit that the merger makes. So the three commit classes of `V49.R13.L113.S13` have no model action of their own.
Their consequence under R24, a pass gone stale and its step run again while the task stays at its merge, is the existing stale-step path that `V49.R13.L113.S13.C4` names.
No model property checks Git classification, and no property checks that a forward merge starts no step.
This delta adds no model action, property, planted fault, bound or check.

The current merge procedure is [v49-merge], the `v-merge` check of root Verification v38; “Forward-merge verification at root v49” below gives its scope.
It has no case of a commit that merges nothing or of a merge of more than two parents, and its text names no parent order. The rows of those clauses name no external procedure.
[v49-merge] is an approved procedure, not a claim that it ran or passed, or that its implementation merged.

The 15 normative IDs below form the v49 inventory delta. They cover each sentence that v49 adds or changes in these paragraphs.
`L` is the root-v49 source line of each paragraph. `S` numbers the sentences of each line from 1. `C` splits a sentence without dropping its conditions.
`V49.R24.L167` is R24's stale-pass paragraph at root-v49 line 167, which the original inventory anchors at v44 line 165 (`R24.L165`). It is not the original `R24.L167` paragraph.
In `V49.R13.L113.S11` and `V49.R27.L183.S8`, the condition “whether or not it resolved a conflict” governs every clause of its sentence.
In `V49.R13.L113.S13`, C4 is the predicate of C1, C2 and C3.
The source attributions after sentence S22 of line 113 and sentence S16 of line 183 are not normative clauses.

The first table below names the original rows that each group of new rows replaces. The second maps each root-v49 sentence whose text v49 keeps to its original row.

| Paragraph | Current root-v49 rows | Original v44 rows they replace | What changed |
| --- | --- | --- | --- |
| R13, line 113 | `V49.R13.L113.S11.C1`–`V49.R13.L113.S11.C4` | `R13.L111.S11.C1`–`R13.L111.S16` | After a resolved conflict, v44 asked for a read of the resolution, recorded as an approving review of the new head, and a rerun of each affected check by its step. v49 asks for none of them, whether or not the merge resolved a conflict, and the required checks run again at the new head. A review that the repository requires stays required (`V49.R13.L113.S15`). |
| R13, line 113 | `V49.R13.L113.S12`, `V49.R13.L113.S13.C1`–`V49.R13.L113.S13.C4` | None: new at v49 | What a forward merge is, and three commit classes that are changes of the task's work. |
| R13, line 113 | `V49.R13.L113.S14` | `R13.L111.S17` | Only a required check finds the fault; no read does. |
| R13, line 113 | `V49.R13.L113.S15` | `R13.L111.S18` | The rule stays. It now cites dispatch://INFRA-1098/ask/f35102ef-7458-48f3-929a-775fbdcc09a4 and R2 of dispatch://INFRA-6534/spec at version 59. |
| R24, line 167 | `V49.R24.L167.S4` | `R24.L165.S4`, `R24.L165.S5` | No pass goes stale for a forward merge, whether or not it resolved a conflict. |
| R27, line 183 | `V49.R27.L183.S8.C1`–`V49.R27.L183.S8.C3` | `R27.L181.S8.C1`–`R27.L181.S9` | No read of the resolution and no rerun of changed checks; a pass that counts before the merge counts after it; the citation is the INFRA-1098 ask. |

| Root-v49 sentences whose text v49 keeps | Original rows that keep their text and mapping |
| --- | --- |
| R13, line 113, S1–S10 | `R13.L111.S1`–`R13.L111.S10` |
| R13, line 113, S16–S22 | `R13.L111.S19`–`R13.L111.S25` |
| R24, line 167, S1–S3 | `R24.L165.S1.C1`–`R24.L165.S3` |
| R24, line 167, S5–S12 | `R24.L165.S6`–`R24.L165.S13` |
| R27, line 183, S1–S7 | `R27.L181.S1`–`R27.L181.S7.C2` |
| R27, line 183, S9–S16 | `R27.L181.S10`–`R27.L181.S17` |

| New clause ID and exact source text | Boundary or actual model action | Property / planted fault | Source mapping or agreed external proof |
| --- | --- | --- | --- |
| `V49.R13.L113.S11.C1` — It needs no read of its resolution and no new approval | External merge and review mechanism; the model has no resolution, read or approving-review state | — | Replaces the conflict condition of `R13.L111.S11.C1` and the read and approval of `R13.L111.S12.C2`–`R13.L111.S14`, `R13.L111.S15.C3` and `R13.L111.S16`. [v49-merge] fifth run, cases one to three: nobody is asked to read the resolution or to approve the new head. Its control that asks the reviewer for a review of the merged-forward head must fail in those cases. |
| `V49.R13.L113.S11.C2` — and no step of the task runs again for it, whether or not it resolved a conflict | No model input: no action merges main forward into a started task, so `readHead`, `stepsWithStalePass` and `staleSteps` see no change | — | Replaces `R13.L111.S15.C1`–`R13.L111.S15.C2`, where the task stayed at its merge for the step that decides an affected check to run it again. No property checks that a forward merge starts no step. [v49-merge] fifth run, cases one to three: no step of the task starts again, and the task does not leave its merge. |
| `V49.R13.L113.S11.C3` — the checks that the repository requires run again at the new head | External repository-required checks at the merged-forward Git head | — | Replaces `R13.L111.S12.C1`, which ran them again only after a resolved conflict. The model's CI results bind to the task's model head (`V45.R32.EFFECT.HEAD`), which a forward merge does not change. [v49-merge] fifth run: the checks that the fake GitHub requires run at the new head. |
| `V49.R13.L113.S11.C4` — and the merger merges once they pass | External GitHub and merger decision | — | Replaces `R13.L111.S11.C2` and `R13.L111.S16`. `doMerge` adds the task's model head to `mainSet`; the merged-forward Git head is external. [v49-merge] fifth run: the merger merges once the required checks pass. |
| `V49.R13.L113.S12` — A forward merge is a commit with two parents, the task's head and a commit of main, in either order. | External Git classification: parent count, parent order and membership in main | — | New at v49. `Head` is a `Set[int]` with no parent edges, and `mainSet` holds only the model heads that `doMerge` merged. [v49-merge]'s fifth run merges forward in a real git repository. Its text names neither the parent count nor the parent order, so no case covers each order. |
| `V49.R13.L113.S13.C1` — A commit that merges nothing | External Git classification | — | New at v49. No case of [v49-merge] makes such a commit, and no named external procedure covers it. |
| `V49.R13.L113.S13.C2` — a merge of more than two parents | External Git classification | — | New at v49. No case of [v49-merge] makes such a merge, and no named external procedure covers it. |
| `V49.R13.L113.S13.C3` — and a merge whose parents merge cleanly but whose tree differs from that clean merge | External clean-merge and tree comparison | — | New at v49. [v49-merge] fifth run, case four: the merge does not conflict, but the merger's merge commit also edits a file of the task. Its control that takes that merge as a forward merge must fail in case four. |
| `V49.R13.L113.S13.C4` — are changes of the task's work (R24), not forward merges | Existing R24 staleness: `stepsWithStalePass` / `staleStep` / `staleSteps` / `confirm` / `finishChecks`; at a task's merge, `doTakeHead` / `receiveHead` | `attestedDone`, `completion`, `attestedMerge` / `fail-records-verdicts`, `v-confirm-stale`, `v-adopt-head` | Existing R24 and R13 behavior, with the mappings of `R24.L165.S1.C2`–`R24.L165.S3`, `R24.L165.S6` and `R13.L111.S6`–`R13.L111.S8.C2`. The classification is external, and the model has no commit that the merger makes: its change of work at a merge is a taken head. [v49-merge] fifth run, case four: the step that attests the task runs again at the new head while the task stays at its merge, and the merger merges only after that step passed there and the required checks passed. |
| `V49.R13.L113.S14` — A fault that a required check finds returns the task as R4 to R7 say. | External required-check fault and merger return decision | — | Replaces `R13.L111.S17`, where the read could also find the fault. The unchanged row `R13.L111.S21` keeps the merger's return decision external. [v49-merge]'s third run returns a task after one refusal of the fake GitHub; its text names no required check that fails at a merged-forward head. |
| `V49.R13.L113.S15` — A review that the repository requires stays required (dispatch://INFRA-1098/ask/f35102ef-7458-48f3-929a-775fbdcc09a4, which replaces dispatch://INFRA-6534/ask/03b6f9b1-46cf-4d57-87a2-97e6037e006c and the read that dispatch://INFRA-3570/ask/5a7ba87d-677d-416a-b809-0b44c780d07a asked for on its basis, and R2 of dispatch://INFRA-6534/spec at version 59). | External repository review rule | — | Replaces `R13.L111.S18`, which cited dispatch://INFRA-6534/ask/03b6f9b1-46cf-4d57-87a2-97e6037e006c, dispatch://INFRA-3570/ask/5a7ba87d-677d-416a-b809-0b44c780d07a and R2 of dispatch://INFRA-6534/spec at version 39. [v49-merge] fourth run: the fake GitHub requires a review, the merge waits, no task returns, and the owner gets one notice that names the missing review. |
| `V49.R24.L167.S4` — A forward merge of main (R13) makes no pass stale, whether or not it resolved a conflict. | No model input: a forward merge adds nothing to `readHead`, so `stepsWithStalePass` and `staleStep` find no stale pass for it | — | Replaces `R24.L165.S4`, which covered only a merge that resolved no conflict, and `R24.L165.S5`, which read a resolved conflict as v44's R13 and R27 said. The classification is external (`V49.R13.L113.S12`–`V49.R13.L113.S13.C4`). No property checks it. [v49-merge] fifth run, cases one to three, two of which resolve a conflict: no step of the task starts again. |
| `V49.R27.L183.S8.C1` — A forward merge of main (R13) is no change of the task's work | No model input; the model's changes of work are those of `V49.R13.L113.S13.C4` | — | Replaces `R27.L181.S8.C1`, which read a merge that resolved a conflict the same way as a change. The classification is external. [v49-merge] fifth run, cases one to three. |
| `V49.R27.L183.S8.C2` — a pass that counts at the head before it counts at the head after it, whether or not it resolved a conflict | External `before_merge` check pass at the merged-forward head | — | Replaces `R27.L181.S8.C2`–`R27.L181.S8.C4`: no `git show --remerge-diff` read, and no rerun of the checks whose behavior or inputs changed. The original R27 rows keep each `before_merge` check decision external. [v49-merge] fifth run, case three: the check of the task that no CI job runs does not run again, and its pass at the old head counts at the new head. |
| `V49.R27.L183.S8.C3` — and no testing or review round starts again for it (dispatch://INFRA-1098/ask/f35102ef-7458-48f3-929a-775fbdcc09a4) | No model input: no step of the task starts again (`V49.R13.L113.S11.C2`) | — | Replaces `R27.L181.S9`, which held only where nothing changed and cited dispatch://INFRA-6534/ask/03b6f9b1-46cf-4d57-87a2-97e6037e006c. [v49-merge] fifth run, cases one to three, and its control that asks the reviewer for a review of the merged-forward head. |

### V50 — a fresh agent for another backend or role (R6), and the pod line's prompt parts

Source: dispatch://INFRA-3570/spec at approved version 50, lines 65 (R6) and 315 (the pod-line paragraph of the Design part “Where it runs”) of the approved root-v50 source copy.
That version's served content SHA-256 is `36784676175636e07eabd3ae8c71bf5acbb55cded3de08d3c8f7c8449f595355`.
Root v50 is the model's current target.
The architect's direction, dispatch://INFRA-6542/comment/ec7f7b9f-47e5-4e1d-a76d-bffd390a98c4, names R6's new sentence as the only requirement that v50 changes; R6's `From:` line gains one ask, which is not a normative clause.
Root v50 also changes two sentences of the pod-line paragraph, which the supplemental rows `D-RUN.L301.S4` and `D-RUN.L301.S6` map, and the deployment's guidance for owners, which this map does not cover.

The model states keys, agents and two ways in which a step gets a fresh agent for its key.
`loseSession` gives one after a lost session and tells the owner (`session-lost`), as the rows `R6.L63.S7`–`R6.L63.S8.C2` map.
The substitution of an attester that made a commit in the change it judges gives the other (`v-substitute`, row `R6.L63.S9`).
The model has no backend, no session's system prompt and no role prompt: a session is a number (`agent`, `subst`), and a step's role is its `StepDef.role`.
So neither condition of R6's new sentence is an input of the model, and no action starts a fresh agent for it.
The two pod-line sentences name prompt files of the daemon, which are outside the model, as the original rows say.
This delta adds no model action, property, planted fault, bound or check.

[v50-own-pod] is the `v-own-pod` check of root Verification v39, dispatch://INFRA-3570/artifact/verification-md@v39, whose approved content SHA-256 is `c2bcd5ad0e97ff9aa78757767f4947fabc745ff2ed76fdc85ecd47dd1ab0b01e`.
It plants its marker in `roles/pod.md`, where Verification v35's [v-own-pod] planted it in `go/architect-common.md` and `go/worker-common.md`.
The original rows keep their [v-own-pod] citations of Verification v35; the two `V50.D-RUN` rows cite [v50-own-pod].
No check of root Verification v39 names R6's new sentence.
No run or pass of either check is claimed.

The three IDs below form the v50 inventory delta.
`L` is the root-v50 source line of each paragraph, and `S` numbers the sentences of each line from 1.
`V50.R6.L65.S9` is R6's sentence S9 at root v50; its sentence S10 is the original `R6.L63.S9`.

| New clause ID and exact source text | Boundary or actual model action | Property / planted fault | Source mapping or agreed external proof |
| --- | --- | --- | --- |
| `V50.R6.L65.S9` — Where the next step of a keyed agent runs on another backend than its session, or under another role on a backend whose resumed session keeps the system prompt of its first launch, as Claude Code does, Legion also starts a fresh agent for that key and tells the owner of the task, so that the step gets the prompt of its role (R4). | Gap: the model has no backend, no session's system prompt and no role prompt; its fresh agent for a key, with the owner's notice, follows only a lost session (`loseSession`) | — | New at v50. The model's fresh agent for a key after a lost session maps to `R6.L63.S8.C1`–`R6.L63.S8.C2` (`identity`; `lost-session-notice`); neither condition of this sentence starts it. No check of root Verification v39 names this sentence. |
| `V50.D-RUN.L315.S4` — A reply that waits ends with a line that starts with `WAITING`, as the role prompts in `packages/daemon/internal/prompts/roles` say. | External prompt text | — | Replaces `D-RUN.L301.S4`, which named `worker-common.md` in `packages/daemon/internal/prompts/go`. Agreed check [v50-own-pod]. |
| `V50.D-RUN.L315.S6` — That part is `roles/pod.md`, which the prompt of every role that works in an issue holds. | External composer | — | Replaces `D-RUN.L301.S6`, which named `architect-common.md` for an owner and a sub-owner and `worker-common.md` for the agent of a step. Agreed check [v50-own-pod]. |


### D-WAITS

| Exact clause ID and quote | Actual action/helper | Independent property | Planted fault | Source verdict / external proof |
| --- | --- | --- | --- | --- |
| `D-WAITS.L317.S1` — R14 refuses a plan whose waits form a cycle. | resolveAlias / resolveWork / compositionRefusals / composedPlan / waitCycle | composedWaits | composition-resolves, composition-cycle | Stated |
| `D-WAITS.L317.S2.C1` — Legion reads the waits from the selected plans of the complete composition | resolveAlias / resolveWork / compositionRefusals / composedPlan / waitCycle | composedWaits | composition-resolves, composition-cycle | Stated |
| `D-WAITS.L317.S2.C2` — it refuses the plan where an event waits for itself through them | resolveAlias / resolveWork / compositionRefusals / composedPlan / waitCycle | composedWaits | composition-resolves, composition-cycle | Stated |
| `D-WAITS.L317.S3` — It reads them at each version of the plan (R16) and at each part that a sub-owner adds (R10). | resolveAlias / resolveWork / compositionRefusals / composedPlan / waitCycle | composedWaits | composition-resolves, composition-cycle | Stated |
| `D-WAITS.L317.S4` — The events are the start of a task, the report of a step, the pass of a task's last step, the finish of a task and the merge of a task that merges by itself. | resolveAlias / resolveWork / compositionRefusals / composedPlan / waitCycle | composedWaits | composition-resolves, composition-cycle | Stated |
| `D-WAITS.L317.S5` — The finish of a task is the moment when each thing that R7 asks for done holds, but its merge. | resolveAlias / resolveWork / compositionRefusals / composedPlan / waitCycle | composedWaits | composition-resolves, composition-cycle | Stated |
| `D-WAITS.L317.S6` — A task is done at its merge where it merges by itself, and otherwise at its finish. | resolveAlias / resolveWork / compositionRefusals / composedPlan / waitCycle | composedWaits | composition-resolves, composition-cycle | Stated |
| `D-WAITS.L319.S1.C1` — The report of a step waits for the start of its task where the step is a first step | blockedEvents.nodeDeps(report) / enter / acquire | composedWaits, onlyAllowedStarts | composition-cycle, group-reported | nodeDeps is local to plan_form.blockedEvents. |
| `D-WAITS.L319.S1.C2` — otherwise for the report of each step of the group before it (R2, R25) | blockedEvents.nodeDeps(report) / enter / acquire | composedWaits, onlyAllowedStarts | composition-cycle, group-reported | The previous group's reports precede this group. |
| `D-WAITS.L320.S1` — The start of a task waits for the start of the task that it is a part of (R10). | blockedEvents.nodeDeps(start) / parentAllows | composedWaits, startOrder | composition-cycle, part-parent | The parent start edge is explicit. |
| `D-WAITS.L320.S2` — For each task that it needs, it waits for the merge of that task where that task merges by itself and this task does not attest it. | blockedEvents.nodeDeps(start) / prereqs / needsAllow | composedWaits, startOrder | composition-cycle, start-needs | prereqs selects the required merge event. |
| `D-WAITS.L320.S3` — Otherwise it waits for the pass of the last step of that task (R7). | blockedEvents.prereqs / needsAllow | composedWaits, startOrder | composition-cycle, start-needs | The alternate edge is the last-pass event. |
| `D-WAITS.L321.S1` — The pass of the last step of a task waits for the report of each step of its last group. | blockedEvents.nodeDeps(last) / lastAtHead | composedWaits | composition-cycle | Every last-group report is a dependency. |
| `D-WAITS.L321.S2.C1` — For a task with a sub-owner, it waits for the start of the task | blockedEvents.nodeDeps(last) / canSubReport | composedWaits, completionOnFixtures | composition-cycle, parts-done | Sub-owner work also waits for its own start. |
| `D-WAITS.L321.S2.C2` — for each part that the plan holds at that start to be done (R10) | blockedEvents.nodeDeps(last) / partsOf / canSubReport | composedWaits, completionOnFixtures | composition-cycle, parts-done | Initially held parts contribute their done events. |
| `D-WAITS.L322.S1.C1` — The finish of a task waits for the pass of its last step | blockedEvents.nodeDeps(finish) / finishChecks | composedWaits, attestedDone | composition-cycle, all-attesters | The finish event includes its last-pass event. |
| `D-WAITS.L322.S1.C2` — for the report of each step that attests it | blockedEvents.nodeDeps(finish) / attestersOf | composedWaits, attestedDone | composition-cycle, all-attesters | Attester report events are dependencies. |
| `D-WAITS.L322.S2.C1` — It also waits for the report of each step that attests a task that it builds on (R24) | blockedEvents.nodeDeps(finish) / upstream / attestersOf | composedWaits, attestedMerge | composition-cycle, v-adopt-head | Upstream attester reports contribute finish waits. |
| `D-WAITS.L322.S2.C2` — for each other task that its steps attest to be done (R7, R24) | blockedEvents.nodeDeps(finish) / taskAttests / targetsDone | composedWaits, completionOnFixtures | composition-cycle, v-targets-done | External targets contribute done events. |
| `D-WAITS.L323.S1.C1` — The merge of a task waits for the finish of the task | blockedEvents.nodeDeps(merge) / canMerge | composedWaits, mergeOrder | composition-cycle, merge-needs | Its own finish precedes merge. |
| `D-WAITS.L323.S1.C2` — for each task that it needs to be done (R12, R13) | blockedEvents.nodeDeps(merge) / mergeInputs / canMerge | composedWaits, mergeOrder | composition-cycle, merge-needs | Inputs consumed by parts also contribute merge waits. |
| `D-WAITS.L325.S7` — R14's refusal of a step that attests a task that merges by itself, and needs a task that waits for that merge, is one case of such a cycle. | waitCycle / planRefusals | completionOnFixtures | refuse-merge-wait | Single refuse-merge-wait fault is redundant with wait-cycle. |

### D-DONE

| Exact clause ID and quote | Actual action/helper | Independent property | Planted fault | Source verdict / external proof |
| --- | --- | --- | --- | --- |
| `D-DONE.L368.S1` — Three pieces build R22 and R23 on main, before a plan of several tasks is there. | External mechanism | — | — | External: external Dispatch comparison and coordinated release. v-checks-scope checks branch/head comparisons. [v-done] |
| `D-DONE.L368.S2` — dispatch://INFRA-5610 makes Dispatch compute the state of a check after the merge. | External mechanism | — | — | External: external Dispatch comparison and coordinated release. v-checks-scope checks branch/head comparisons. [v-done] |
| `D-DONE.L368.S3` — It also makes Dispatch read a check before the merge at the head of each open pull request of its issue. | External mechanism | — | — | External: external Dispatch comparison and coordinated release. v-checks-scope checks branch/head comparisons. [v-done] |
| `D-DONE.L368.S4` — Where none is open, it reads the final head of the newest merged one. | External mechanism | — | — | External: external Dispatch comparison and coordinated release. v-checks-scope checks branch/head comparisons. [v-done] |
| `D-DONE.L368.S5` — An issue can now have more than one pull request. | External mechanism | — | — | External: external Dispatch comparison and coordinated release. v-checks-scope checks branch/head comparisons. [v-done] |
| `D-DONE.L368.S6` — dispatch://INFRA-5580 builds the close, the next change and the call for a defect. | External mechanism | — | — | External: external Dispatch comparison and coordinated release. v-checks-scope checks branch/head comparisons. [v-done] |
| `D-DONE.L368.S7` — dispatch://INFRA-5581 changes the texts of the retro and of the merge. | External mechanism | — | — | External: external Dispatch comparison and coordinated release. v-checks-scope checks branch/head comparisons. [v-done] |
| `D-DONE.L368.S8` — The last two go into one release. | External mechanism | — | — | External: external Dispatch comparison and coordinated release. v-checks-scope checks branch/head comparisons. [v-done] |
| `D-DONE.L369.S1` — After its merge an issue waits in a phase of its own. | External mechanism | — | — | External: waiting phase and status projection. [v-done] |
| `D-DONE.L369.S2` — Dispatch shows the status `testing` for it. | External mechanism | — | — | External: waiting phase and status projection. [v-done] |
| `D-DONE.L370.S1` — The next change is a new generation of the same issue, on the branch of the issue, with one more pull request. | nextChange / generation / nextTask | verificationLifecycle | next-change-work | Same-issue modeled work is explicit. Actual branch and pull-request operations use [v-new-work]. |
| `D-DONE.L370.S2` — It runs the default steps, or the steps of a plan that the owner gives for it. | nextTask / defaultNextWork / nextChange | verificationLifecycle | next-change-work | Composition.nextWork supplies owner tasks. Further bounded causes receive generated default tasks. |
| `D-DONE.L370.S3` — Implementation requires attestation under R24, except R19's third group. | targets / certificateRun / attestedRun | attestedDone, attestedMerge | all-attesters | Continuation work follows the ordinary attestation path. |
| `D-DONE.L370.S4` — No particular testing or review role is required. | targets / certificateRun / attestedRun | attestedDone, attestedMerge | all-attesters | The selected plan can use a tester, reviewer or both. |
| `D-DONE.L370.S5` — It needs no new approval of the design, because the approved version still stands. | requestNewWork / nextChange / sourceApproved | startOrder, verificationLifecycle | source-approval, next-change-work | Continuation keeps source approval facts. No new design-approval action is required. |
| `D-DONE.L370.S6` — It waits for a slot as a second run of an issue does today. | External mechanism | — | — | External: admission allocation for the next change. [v-new-work] |
| `D-DONE.L371.S1` — The next change never starts before the merge of the reviewed work. | canNextChange(i) / mergedIn / ownTasks | verificationLifecycle | next-change-done | Actual merge provenance classifies the issue's reviewed work. |
| `D-DONE.L371.S2` — It starts after the merger ended its step, or one hour after the merge where the merger does not end it. | endMerger / ownTasks / canNextChange(i) | verificationLifecycle | next-change-done | endMerger abstracts either milestone. Actual timer delivery uses [v-done]. |
| `D-DONE.L371.S3` — While a task of the issue still runs, a failed check or a reported defect waits. | waitingIn / ownTasks / canNextChange(i) | verificationLifecycle | cause-issue, issue-continuation | A child cause need not wait for unrelated parent tasks. |
| `D-DONE.L371.S4.C1` — The owner can add a task for it to the plan | Proposal.afterNotice / ownerRepairReady / canProposeVersion / doProposeVersion | versionEditable, versionOwned, completion | version-task-editable, version-task-owner, action-owner-defect | The noticed owner adds original independent work through the existing R16 validator and one-extra-slot bound. The required proposal cannot be spent before its cause or as an interrupted delivery. |
| `D-DONE.L371.S4.C2` — withdraw the defect | Proposal.takes / ownerRepairReady / versionRefusals / doProposeVersion | verificationLifecycle, completion | defect-exclusive, action-owner-defect | Selection marks the named waiting cause taken at its new task. That task remains owed until its real work completes. The alternate-cause measured finding remains F-INTERRUPTION-DEFECT. |
| `D-DONE.L371.S5` — The next change starts when each task is done and a defect still waits. | canNextChange / nextChangeOk | verificationLifecycle | next-change-done | The independent lifecycle audit checks the before/after task sets and cause consumption. |
| `D-DONE.L372.S1` — A next change ends with no merge where its cause is gone before it opened a pull request. | causeGone / canEndNextChange / endNextChange | verificationLifecycle | — | `nextChangeEndsWhenItsCauseIsGoneTest` removes only the waiting next task. Task start abstracts pull-request opening. |
| `D-DONE.L372.S2` — A check that passes again is such a case. | checkEvidence / causeGone / endNextChange | verificationLifecycle | — | The next cause becomes gone. No dedicated no-merge-ending fault exists. |
| `D-DONE.L373.S1` — A role reports a defect with one call. | canReportDefect / doReportDefect | No independent monitor | defect-after-last | Behavior only: phase guard lacks an independent property. |
| `D-DONE.L373.S2` — Legion refuses the call until the last step of the task passed. | canReportDefect / doReportDefect | No independent monitor | defect-after-last | Behavior only: phase guard lacks an independent property. |
| `D-DONE.L373.S3` — At its acceptance an owner returns the work, as R7 says (dispatch://INFRA-5581/ask/c9abe479-f511-4c24-bc8d-b9bbf8bcc741). | localReturn / ownReturn / settle / resetTarget | onlyAllowedStarts | return-destination, v3-return-together | Stated |
| `D-DONE.L373.S4.C1` — A step that attests and fails a task that is done makes no call | doReportFailure / late | doneStays, completion | v-late-defect | Stated |
| `D-DONE.L373.S4.C2` — Legion records that failure as a defect of the issue (R7) | doReportFailure / late | doneStays, completion | v-late-defect | Stated |
| `D-DONE.L374.S1` — A defect never gets both a return and a next change. | Defect / refuseOutcome / defectsBroken | verificationLifecycle | defect-exclusive | Each named cause changes state through one consuming operation. |
| `D-DONE.L374.S2.C1` — Where a role returns the task, the report of that return carries the defect | refuseOutcome / Defect.state | verificationLifecycle | defect-exclusive | `mergerReturnCarriesDefectTest` changes the cause to returned. Actual report text uses [v-forward-judge]. |
| `D-DONE.L374.S2.C2` — the returned work takes it | refuseOutcome / waitingDefects | verificationLifecycle | defect-exclusive | A returned cause no longer belongs to waitingDefects. |
| `D-DONE.L375.S1` — Work that is owed after the merge and is no defect is a check. | External mechanism | — | — | External: Verification document contents and approval. [v-done] |
| `D-DONE.L375.S2` — The owner adds it to the verification document before its acceptance, with `when` after the merge. | External mechanism | — | — | External: Verification document contents and approval. [v-done] |
| `D-DONE.L375.S3` — Legion keeps no second list of open work. | External mechanism | — | — | External: Verification document contents and approval. [v-done] |
| `D-DONE.L376.S1` — A child issue that the owner filed and left in `backlog` or `triage` holds the close of its parent. | included / includedReady / canClose | closeOnlyWhenDone | close-included | Included unparked unbound children require ready work independently of their checks. Status projection uses [v-child-wait-defaults]. |
| `D-DONE.L376.S2` — A child that the owner drops goes to `icebox` or `done`. | External mechanism | — | — | External: actual child status operation. The v35 case does not directly exercise dropping/parking. [v-child-wait-defaults] |
| `D-DONE.L376.S3` — Dropping or parking it releases its execution hold, not its agreed verification. | parkChild / graph.holds / graph.checks | verificationLifecycle, childWaitsAndReadiness | park-keeps-verification | `parkedChildReleasesHoldKeepsCheckTest` releases the boundary and retains the check. |
| `D-DONE.L376.S4` — Its agreed checks remain required until an approved verification change removes them. | parkChild / verificationBroken / canClose | verificationLifecycle, closeOnlyWhenDone | park-keeps-verification | Modeled check scope is fixed. Approved document changes use [v-done]. |
| `D-DONE.L376.S5` — A child that waits only for its checks holds the close of its parent, and not the parent's own steps. | childReady / noBlanketWait / canClose | childWaitsAndReadiness, closeOnlyWhenDone | child-work-not-checks, close-included | Ready work and agreed passes are separate state. |
| `D-DONE.L376.S6` — A child's next change holds the dependent work whose inputs it invalidates, not unrelated parent tasks. | invalidateChild / graph.ready / graph.holds | childWaitsAndReadiness | invalidation-scoped | `invalidatedChildHoldsOnlyItsConsumerTest` keeps unrelated task 1 enabled. |
| `D-DONE.L376.S7` — An owner's `done` on a child whose work merged closes it only when its four things hold. | canClose(i) / commissionedRefs / looksFor / close(i) | closeOnlyWhenDone | close-included | The child's own scoped close requires its work, agreed verification and actual-merge production looks. Actual API projection uses [v-done] [v-child-wait-defaults]. |
| `D-DONE.L377.S1` — Legion stops no issue for a count of next changes, as it stops no task for a count of returns. | nextChange / generation / returnBroken | returnAccounting | return-counts, returns-never-stop | A continuation increases generation without stopping existing work. |
| `D-DONE.L377.S2` — At each `review_round_cap` next changes it tells the owner and the controller. | nextChange / thresholds / Bounds.reviewCap | returnAccounting | return-counts | Threshold effects are recorded as next-change tuples. Actual recipient delivery uses [v-done]. |
| `D-DONE.L378.S1` — A production check can end with no observation. | productionEvidence / productionEnded | No separate outcome monitor | — | res=none records the ended look. `failedCheckAfterMergeRunsNextChangeTest` reaches it. |
| `D-DONE.L378.S2` — A later result of a check then opens one more look. | checkEvidence / endedProductionLooks / lookIssues | verificationLifecycle | production-reopen | A same-issue pass/fail clears only its ended actual-merge looks. Pending or unrelated evidence creates no reopening or production pass. |
| `D-DONE.L378.S3` — Legion tells the owner again at its periodic turn while a check has no pass, so that an agent runs the check. | remind / remindersLeft / notices | No dedicated reminder monitor | — | `failedCheckAfterMergeRunsNextChangeTest` asserts a reminder. The timer and message use [v-done]. |
| `D-DONE.L378.S4.C1` — No deploy wakes a check on main | External mechanism | — | — | External: deployment-to-check event production. v35 has no explicit no-deploy-wakeup row. [v-done] |
| `D-DONE.L378.S4.C2` — this design adds none | External mechanism | — | — | External: deployment-to-check event production. v35 has no explicit no-deploy-wakeup row. [v-done] |
| `D-DONE.L378.S5` — So late evidence closes the issue with no act of a person. | checkEvidence / productionEvidence / canClose(i) / close(i) | closeOnlyWhenDone, verificationLifecycle | close-agreed, production-reopen | Late scoped evidence can enable automatic close without a personal-close action. |
| `D-DONE.L379.S1` — One design decides what makes the result of one check a pass, for all issues (dispatch://INFRA-4989/comment/20a5f825-18ad-48a1-8b5c-2fb49d71add6). | External mechanism | — | — | External: Dispatch owns result validity. The model consumes evidence and does not implement its computation. [v-done] |
| `D-DONE.L379.S2` — It is the approved dispatch://INFRA-4930/spec. | External mechanism | — | — | External: Dispatch owns result validity. The model consumes evidence and does not implement its computation. [v-done] |
| `D-DONE.L379.S3` — Its R36 says where a result after a merge counts, and who can record it. | External mechanism | — | — | External: Dispatch owns result validity. The model consumes evidence and does not implement its computation. [v-done] |
| `D-DONE.L379.S4.C1` — R22 reads that state | External mechanism | — | — | External: Dispatch owns result validity. The model consumes evidence and does not implement its computation. [v-done] |
| `D-DONE.L379.S4.C2` — does not decide it | External mechanism | — | — | External: Dispatch owns result validity. The model consumes evidence and does not implement its computation. [v-done] |
| `D-DONE.L380.S1` — That design lets no agent that made a commit of the change record a pass after the merge. | External mechanism | — | — | External: production agent selection and actual build-commit result. v35 v-production does not directly exercise every author exclusion. [v-production] |
| `D-DONE.L380.S2` — So the production check goes to an agent that made no commit of the change. | External mechanism | — | — | External: production agent selection and actual build-commit result. v35 v-production does not directly exercise every author exclusion. [v-production] |
| `D-DONE.L380.S3` — Today that is the tester's agent, which cannot push. | External mechanism | — | — | External: production agent selection and actual build-commit result. v35 v-production does not directly exercise every author exclusion. [v-production] |
| `D-DONE.L380.S4` — A result that reads production names the commit of the build that production runs. | External mechanism | — | — | External: production agent selection and actual build-commit result. v35 v-production does not directly exercise every author exclusion. [v-production] |
| `D-DONE.L381.S1` — After a close, a failed check is a new defect of the product. | checkEvidence / afterClose / POST_CLOSE | verificationLifecycle | post-close-notifies | Agreed-check failure sends the controller notice without reopening. A completed production look does not take a second verdict. |
| `D-DONE.L381.S2` — The project's controller routes it, as it routes each defect today. | afterClose / notices | verificationLifecycle | post-close-notifies | The decision to notify is modeled. Controller routing after receipt uses [v-done]. |
| `D-DONE.L382.S1` — The measurement of R23 is a count of returns. | External mechanism | — | — | External: 14-day live return measurement and consequent text/refusal release. v-forward-judge proves role decisions. [v-forward-count] |
| `D-DONE.L382.S2` — Each return takes a task from its retro or its merge back to an earlier step, for a defect that the role itself saw. | External mechanism | — | — | External: 14-day live return measurement and consequent text/refusal release. v-forward-judge proves role decisions. [v-forward-count] |
| `D-DONE.L382.S3` — The count covers 14 days before the release that holds the texts, and 14 days after it. | External mechanism | — | — | External: 14-day live return measurement and consequent text/refusal release. v-forward-judge proves role decisions. [v-forward-count] |
| `D-DONE.L382.S4` — A return with a second cause that stays (R23) does not count. | External mechanism | — | — | External: 14-day live return measurement and consequent text/refusal release. v-forward-judge proves role decisions. [v-forward-count] |
| `D-DONE.L382.S5` — A return from the retro counts whatever its cause, because the retro moves no work back (R13). | External mechanism | — | — | External: 14-day live return measurement and consequent text/refusal release. v-forward-judge proves role decisions. [v-forward-count] |
| `D-DONE.L383.S1` — The texts of R23 ship on their own tests. | External mechanism | — | — | External: 14-day live return measurement and consequent text/refusal release. v-forward-judge proves role decisions. [v-forward-count] |
| `D-DONE.L383.S2` — The runs of real agents (`v-forward-judge`) run after the merge, on a deployed release such as staging (dispatch://INFRA-3570/ask/91b6fcf2-ce70-46c1-8c08-a19bb7fb38dc). | External mechanism | — | — | External: 14-day live return measurement and consequent text/refusal release. v-forward-judge proves role decisions. [v-forward-count] |
| `D-DONE.L383.S3` — R23 is met when the count finds no such return in 14 days (`v-forward-count`). | External mechanism | — | — | External: 14-day live return measurement and consequent text/refusal release. v-forward-judge proves role decisions. [v-forward-count] |
| `D-DONE.L383.S4.C1` — Where the count finds one, the refusal is built | External mechanism | — | — | External: 14-day live return measurement and consequent text/refusal release. v-forward-judge proves role decisions. [v-forward-count] |
| `D-DONE.L383.S4.C2` — the count runs again after that release | External mechanism | — | — | External: 14-day live return measurement and consequent text/refusal release. v-forward-judge proves role decisions. [v-forward-count] |
| `D-DONE.L384.S2.C1` — An issue does not close at its merge | doMerge / canClose(i) / close(i) | closeOnlyWhenDone | close-agreed, close-included | Merge records task completion and its production look, not an issue close. |
| `D-DONE.L384.S2.C2` — reviewed work does not go back from the retro or the merge | doReportDefect / endRetro / addDefects | oneRetroPerMerge, doneStays | defect-after-last | A role finding records a cause for later work without returning the reviewed task. |
| `D-DONE.L388.S1` — Reviewed code with a known defect merges. | doReportDefect / canMerge | doneStays | defect-after-last | Stated |
| `D-DONE.L388.S2` — The defect then gets a change of its own: one more pull request, with its steps and one more merge. | nextChange / nextTask / startTask / doMerge | verificationLifecycle, attestedMerge | next-change-work | The next task uses the ordinary scheduler and merge path. Actual pull requests use [v-new-work]. |
| `D-DONE.L389.S1` — An issue stays open for days or weeks while a check is due. | canClose(i) / graph.checks / graph.checkPasses | closeOnlyWhenDone | close-agreed, close-included | Missing authoritative evidence holds automatic close. Actual elapsed time is external [v-done]. |
| `D-DONE.L389.S2` — It holds no slot in that time. | External mechanism | — | — | External: no admission slot while waiting. [v-done] |
| `D-DONE.L390.S1` — A parent issue stays open while a filed child waits in `backlog`. | fileChild / canClose(i) / childReady / commissionedRefs | closeOnlyWhenDone | close-done, close-included | Filed included work and its checks hold automatic close without imposing unrelated task waits. |
| `D-DONE.L391.S1` — A release reopens no issue that an earlier release closed. | POST_CLOSE / applyStep / canonicalize | verificationLifecycle | post-close-notifies | Release conversion is unavailable after close. Actual rollout uses [v-in-flight]. |
| `D-DONE.L391.S2` — The project's controller reads those issues one at a time. | External controller operation | — | — | External: deployed controller processing, not the model's failure-notification decision. [v-done] |
| `D-DONE.L392.S1` — Where the agent of the check's role also wrote the change, the production check starts a fresh agent, with no memory of the work. | External mechanism | — | — | External: production agent launch. [v-production] |
| `D-DONE.L395.S1` — A request for new work is one of three acts. | Request / requestArgs / requestNewWork | verificationLifecycle | request-routing, request-classification | Structured input identifies target issue, request ID, origin, label and active-tree state. Actual event admission uses [v-new-work]. |
| `D-DONE.L395.S2` — A person sets the closed issue's status to `todo`. | requestNewWork / Defect.by | verificationLifecycle | next-change-work | The person input retains its origin. CLI/status delivery uses [v-new-work]. |
| `D-DONE.L395.S3` — The project's controller sets it to `todo`. | requestNewWork / Defect.by | verificationLifecycle | next-change-work | The controller input uses the same continuation path. Actual status write uses [v-new-work]. |
| `D-DONE.L395.S4` — Or the owner of the parent issue runs a closed child again. | requestNewWork / Composition.requests | verificationLifecycle | next-change-work | An authorized parent-origin request can be supplied. Real parent authorization uses [v-new-work]. |
| `D-DONE.L395.S6` — After this release, a request on a closed issue whose work merged starts one next change of that issue. | requestNewWork / nextChange / nextTask | verificationLifecycle | next-change-work | `newWorkRequestRunsOneNextChangeTest` retains original merged work. |
| `D-DONE.L395.S7` — No request runs a merged tree whole again. | requestNewWork / nextChangeOk | verificationLifecycle | next-change-work | Only the next task becomes present. Existing phases and origins remain. |
| `D-DONE.L395.S8.C1` — The issue keeps its approved spec and its branch | requestNewWork / graph.approvals / nextChangeOk | verificationLifecycle | next-change-work | Approval facts remain. Actual spec/branch retention uses [v-new-work]. |
| `D-DONE.L395.S8.C2` — the other issues of the tree keep their work | nextChangeOk / origins / phase | verificationLifecycle | next-change-work | Existing task phases and original identities remain unchanged. |
| `D-DONE.L395.S9` — The change waits for a slot, as each next change does. | External admission mechanism | — | — | External: real capacity admission, not cause selection. [v-new-work] |
| `D-DONE.L395.S10` — Where the issue stands follows today's rules. | requestParent / requestNewWork / requestBroken | verificationLifecycle | request-routing | Current authoritative active/label inputs decide containment. |
| `D-DONE.L395.S11` — A child of a running tree stays in it. | Request.active / requestParent | verificationLifecycle | request-routing | Active-tree requests retain containment and original identities. |
| `D-DONE.L395.S12` — A labelled child of a tree that left the workflow becomes a root of its own. | requestParent / canHandOver / handOver / diagnose | verificationLifecycle, handoverAndClaims, externalInterruption | request-routing, handover-selection | Request routing and direct handover are distinct actions. A personally or automatically closed ancestor permits handover without a new run, default plan or discarded evidence. Detachment alone repairs no invalid route. |
| `D-DONE.L395.S13` — Legion tells the owner of the issue of the request, in the task or the notice that starts the change. | requestNewWork / Request.issue / notices | No exact payload monitor | — | The notice identifies the requested issue. Actual task wording uses [v-new-work]. |
| `D-DONE.L395.S14` — That text tells the owner to add checks for the new work to the issue's Verification document. | External mechanism | — | — | External: next-change task wording. [v-new-work] |
| `D-DONE.L395.S15` — The owner does this before the change's pull request merges, or before the change ends with no pull request. | External mechanism | — | — | External: owner Verification update and post-release measurement. v35 v-new-work has no count assertion. [v-new-work] |
| `D-DONE.L395.S16` — No program holds the owner to that. | External mechanism | — | — | External: owner Verification update and post-release measurement. v35 v-new-work has no count assertion. [v-new-work] |
| `D-DONE.L395.S17` — A count after the release shows how often an owner did not. | External mechanism | — | — | External: owner Verification update and post-release measurement. v35 v-new-work has no count assertion. [v-new-work] |
| `D-DONE.L395.S18` — A request that a person made ends with no pull request only when that person closes the issue. | personOwed / openRequest / deliveredBy / manualClose(i) | closeOnlyWhenDone, verificationLifecycle | request-obligation, request-requeue | An empty or cancelled selection cannot silently discharge the obligation. A genuine merge or the person's close settles it. |
| `D-DONE.L395.S19` — The owner alone cannot end it. | personOwed / versionRefusals / doProposeVersion | closeOnlyWhenDone, verificationLifecycle | request-obligation, request-requeue | Cancelled continuation work requeues the same person's request. Controller-origin withdrawal is separate. |
| `D-DONE.L395.S20` — A closed issue whose work never merged runs again as today. | mergedIn / ordinaryRun / runRecord / requestNewWork | doneStays, noLostWork, verificationLifecycle | request-classification, run-history | Original canonical tasks get new run IDs. Retired executions, writes, authors, siblings and prior Done runs remain retained. |
| `D-DONE.L395.S21` — After the release, the controller makes such a request for each issue that Legion closed too early and whose record shows missing work. | External controller operation | — | — | External: controller reads stored missing work and supplies an authorized request. [v-new-work] |
| `D-DONE.L395.S22` — It makes none where only a pass is missing. | External controller operation | — | — | External: controller request policy, not the model's supplied request transition. [v-new-work] |

### D-GRAPH

| Exact clause ID and quote | Actual action/helper | Independent property | Planted fault | Source verdict / external proof |
| --- | --- | --- | --- | --- |
| `D-GRAPH.L405.S1` — The graph distinguishes composition, prerequisites and execution assignment. | original / issueDefs / initialGraph / admit | identity | canonical-admission, start-reservation | Stated |
| `D-GRAPH.L405.S2` — An issue groups work and holds its conversation and requirements. | original / issueDefs / initialGraph / admit | identity | canonical-admission, start-reservation | Stated |
| `D-GRAPH.L405.S3` — A task is executable work. | original / issueDefs / initialGraph / admit | identity | canonical-admission, start-reservation | Stated |
| `D-GRAPH.L405.S4` — A sub-issue is the composite sub-workflow itself. | original / issueDefs / initialGraph / admit | identity | canonical-admission, start-reservation | Stated |
| `D-GRAPH.L405.S5` — A claim assigns execution. | original / issueDefs / initialGraph / admit | identity | canonical-admission, start-reservation | Stated |
| `D-GRAPH.L405.S6` — These are not three copies of a workflow. | original / issueDefs / initialGraph / admit | identity | canonical-admission, start-reservation | Stated |
| `D-GRAPH.L407.S1.C1` — The selected work definition is authoritative | graph.definition / origins / versions | identity, versionReferences | canonical-admission, version-references | Only accepted delivery replaces the selected definition. Actual document-version identity uses [v-workflow-identity]. |
| `D-GRAPH.L407.S1.C2` — its original issue, source block and selected document version identify it | graph.definition / origins / versions | identity, versionReferences | canonical-admission, version-references | Issue/block identity is explicit. Exact stored document version is an external projection checked by [v-workflow-identity]. |
| `D-GRAPH.L407.S2` — Existing issue requirements remain their reviewed requirements. | External mechanism | — | — | External: original requirement/text projection and scope. No claim/plan operation in the model changes graph.checks. [v-workflow-handover] |
| `D-GRAPH.L407.S3` — A new view of an inline group refers to its original task text and served requirements. | External mechanism | — | — | External: original requirement/text projection and scope. No claim/plan operation in the model changes graph.checks. [v-workflow-handover] |
| `D-GRAPH.L407.S4` — Parent instructions cannot silently replace either scope. | External mechanism | — | — | External: original requirement/text projection and scope. No claim/plan operation in the model changes graph.checks. [v-workflow-handover] |
| `D-GRAPH.L409.S1` — There is one active definition binding per canonical unit. | original / issueDefs / initialGraph / admit | identity | canonical-admission, start-reservation | Stated |
| `D-GRAPH.L409.S2` — Step attempts and progress are the original daemon records. | External mechanism | — | — | External: actual attempt persistence and query. [v-workflow-identity] |
| `D-GRAPH.L409.S3` — Issue status and nested displays derive from those facts and verification, not another lifecycle writer. | External mechanism | — | — | External: derived issue status and pages. [v-workflow-views] |
| `D-GRAPH.L409.S4.C1` — An issue record and a plan reference may be different handles | original / issueDefs / initialGraph / admit | identity | canonical-admission, start-reservation | Stated |
| `D-GRAPH.L409.S4.C2` — they resolve to the same executable work identity | original / issueDefs / initialGraph / admit | identity | canonical-admission, start-reservation | Stated |
| `D-GRAPH.L411.S1` — Managing a workflow and executing one task are separate assignments. | takeover / authority / managementBroken | handoverAndClaims | handover-ack, handover-preserves, management-fence | claim-source separately preserves the source plan under subset assignment. |
| `D-GRAPH.L411.S2` — A complete handover changes management authority. | takeover / authority / managementBroken | handoverAndClaims | handover-ack, handover-preserves, management-fence | claim-source separately preserves the source plan under subset assignment. |
| `D-GRAPH.L411.S3` — A subset claim changes only its executor. | takeover / authority / managementBroken | handoverAndClaims | handover-ack, handover-preserves, management-fence | claim-source separately preserves the source plan under subset assignment. |
| `D-GRAPH.L411.S4` — Both use authoritative work reservations and fencing, not the issue's coarse session annotation alone. | takeover / authority / managementBroken | handoverAndClaims | handover-ack, handover-preserves, management-fence | claim-source separately preserves the source plan under subset assignment. |
| `D-GRAPH.L413.S1` — A parent declaration may bind its sub-workflow to an existing child with `issue`: | original / issueDefs / initialGraph / admit | identity | canonical-admission, start-reservation | declarationRefusals rejects duplicate original/bound view. Original child identity is input, not a new task copy. |
| `D-GRAPH.L425.S1` — `backend` resolves to ACME-2's canonical workflow. | original / issueDefs / initialGraph / admit | identity | canonical-admission, start-reservation | declarationRefusals rejects duplicate original/bound view. Original child identity is input, not a new task copy. |
| `D-GRAPH.L425.S2` — The selected declaration chooses its sub-owner role. | original / issueDefs / initialGraph / admit | identity | canonical-admission, start-reservation | declarationRefusals rejects duplicate original/bound view. Original child identity is input, not a new task copy. |
| `D-GRAPH.L425.S3` — The child plan defines its parts. | original / issueDefs / initialGraph / admit | identity | canonical-admission, start-reservation | declarationRefusals rejects duplicate original/bound view. Original child identity is input, not a new task copy. |
| `D-GRAPH.L425.S4` — No second step counter, branch, pass or manager is created for the parent view. | original / issueDefs / initialGraph / admit | identity | canonical-admission, start-reservation | declarationRefusals rejects duplicate original/bound view. Original child identity is input, not a new task copy. |
| `D-GRAPH.L425.S5` — A conflicting declaration is refused. | original / issueDefs / initialGraph / admit | identity | canonical-admission, start-reservation | declarationRefusals rejects duplicate original/bound view. Original child identity is input, not a new task copy. |
| `D-GRAPH.L425.S6` — An inline group without an existing issue binding is associated with one child once, not recreated at every plan version. | original / issueDefs / initialGraph / admit | identity | canonical-admission, start-reservation | declarationRefusals rejects duplicate original/bound view. Original child identity is input, not a new task copy. |
| `D-GRAPH.L425.S7` — Historical source documents remain history, not competing live definitions. | original / issueDefs / initialGraph / admit | identity | canonical-admission, start-reservation | declarationRefusals rejects duplicate original/bound view. Original child identity is input, not a new task copy. |
| `D-GRAPH.L427.S1` — A task's logical identity retains its originating issue and block. | original / issueDefs / initialGraph / admit | identity | canonical-admission, start-reservation | Stated |
| `D-GRAPH.L427.S2` — Its execution attempt also retains generation, place and start count. | graph.runs / RunRecord / RunBindings / Pass.stepRun / Pass.runId | identity, doneStays, verificationLifecycle | run-history | Runtime run history and read stamps are explicit. Stored place/start-count encoding uses [v-workflow-identity] [v-workflow-upgrade]. |
| `D-GRAPH.L427.S6` — The implementation retains qualification through persistence, wait resolution, reports and provenance. | External mechanism | — | — | External: stored step-run representation. In-memory original/resolveWork retain qualification. [v-workflow-upgrade] |
| `D-GRAPH.L427.S7` — It extends the canonical step-run representation, rather than adding another role/task identity scheme. | External mechanism | — | — | External: stored step-run representation. In-memory original/resolveWork retain qualification. [v-workflow-upgrade] |
| `D-GRAPH.L429.S1` — Planning authority and execution assignment are separate. | takeover / authority / managementBroken | handoverAndClaims | handover-ack, handover-preserves, management-fence | Stated |
| `D-GRAPH.L429.S2` — Whole-workflow takeover transfers management of the existing definition. | takeover / authority / managementBroken | handoverAndClaims | handover-ack, handover-preserves, management-fence | Stated |
| `D-GRAPH.L429.S3` — Partial contribution executes an original task under that definition. | claim / claimAllowed | handoverAndClaims | claim-source, claim-exclusive | Stated |
| `D-GRAPH.L429.S4` — It does not silently change the source plan. | claim / claimAllowed | handoverAndClaims | claim-source, claim-exclusive | Stated |
| `D-GRAPH.L429.S5` — The same spelling of an agent key in separate plans does not accidentally identify their sessions. | declaredAgent / Composition.keys / sessions / badKeys | identity | declaration-admission | badKeys checks accidental cross-plan session identity on transitions. |
| `D-GRAPH.L429.S6` — Existing explicit agent selection and the one-step-at-a-time rule remain. | agent / freeExcept / acquire | oneStepPerAgent | agent-free | Stated |
| `D-GRAPH.L431.S1` — Work readiness is not a verified issue close. | childReady / boundaryClear / fileChild / canStartTask | childWaitsAndReadiness | default-child-boundary, child-file-preserves, child-work-not-checks | Stated |
| `D-GRAPH.L431.S2` — Task needs retain R7 and R24's meanings. | childReady / boundaryClear / fileChild / canStartTask | childWaitsAndReadiness | default-child-boundary, child-file-preserves, child-work-not-checks | Stated |
| `D-GRAPH.L431.S3` — A parent task needing one child task can proceed while other child tasks or production checks remain. | childReady / boundaryClear / fileChild / canStartTask | childWaitsAndReadiness | default-child-boundary, child-file-preserves, child-work-not-checks | Stated |
| `D-GRAPH.L431.S4` — The containing issue cannot close for that partial progress. | canClose(i) / commissionedRefs / graph.checks / looksFor | closeOnlyWhenDone | close-done, close-agreed, close-included | Automatic close checks the commissioned work and required included verification, not one consumer's readiness. |
| `D-GRAPH.L431.S5` — A human close remains an explicit act under R22, not evidence that requirements passed. | manualClose / diagnose / graph.closes / graph.checkPasses | closeOnlyWhenDone, externalInterruption | manual-no-pass, interruption-open | Personal close creates no evidence. Interrupted units retain their state, work and references without automatic closure or fabricated delivery. |
| `D-GRAPH.L433.S1` — Containing merges record which canonical work they include. | MergeRecord / mergeRecord / graph.merged | mergeOrder, verificationLifecycle | merge-needs, request-classification | Each actual event retains merger, head, delivered units, subjects and requiring issues. |
| `D-GRAPH.L433.S2` — Child verification resolves that actual subject. | MergeRecord.subjects / requiring / looksFor / checkEvidence | closeOnlyWhenDone, verificationLifecycle | production-look, production-reopen | Modeled provenance links containing merges to child looks. Dispatch's exact Git/head comparison uses [v-checks-scope]. |
| `D-GRAPH.L433.S3` — Source checks and head requirements are not weakened when work joins a containing merge. | graph.checks / MergeRecord.requiring / canClose(i) | closeOnlyWhenDone, verificationLifecycle | close-included, production-look | Included checks and scoped actual-merge looks both hold automatic close. |
| `D-GRAPH.L433.S4` — Moving ownership or adding an alias never copies a pass to another head, check, task or repository. | Pass.target / Pass.runId / takeover / graph.checkPasses | identity, handoverAndClaims | handover-preserves, session-authorship | Reporter/target run stamps remain immutable. Actual subject validation uses [v-workflow-identity]. |
| `D-GRAPH.L435.S1` — An issue's session annotation is not the same as a work claim. | graph.live / manager / executors / starts | handoverAndClaims | claim-exclusive, management-fence | Worker and queued-start reservations are separate from live management. |
| `D-GRAPH.L435.S2` — Claim operations read actual management reservations, worker claims and queued starts. | claimAllowed / takeoverAllowed / admissionAllowed | handoverAndClaims, identity | claim-exclusive, handover-ack, canonical-admission | Each operation reads represented reservations. Actual canonical storage uses [v-workflow-handover]. |
| `D-GRAPH.L435.S3` — They do not infer idle work from an empty issue claim alone. | graph.executors / graph.starts / claimAllowed | handoverAndClaims | claim-exclusive | A live executor survives an empty coarse management annotation. |
| `D-GRAPH.L435.S4` — The authoritative management reservation and execution-reservation index live in Dispatch's canonical work graph. | External mechanism | — | — | External: Dispatch reservation storage and daemon writer routing. [v-workflow-handover] |
| `D-GRAPH.L435.S5` — Each entry names the original work subject, current manager, worker/start reservation references and its fencing revision. | origins / manager / executors / starts / fence | identity, handoverAndClaims | management-fence, canonical-admission | Actual persistent entry encoding uses [v-workflow-handover]. |
| `D-GRAPH.L435.S6` — Daemons remain the writers of their actual task and step progress. | External mechanism | — | — | External: Dispatch reservation storage and daemon writer routing. [v-workflow-handover] |
| `D-GRAPH.L435.S7` — Their cached ownership cannot override this reservation. | commandAllowed / admissionAllowed / versionRefusals | handoverAndClaims | management-fence | Delayed old-fence commands, plans and starts cannot act. |
| `D-GRAPH.L437.S1` — A held issue-session claim, a manager or sub-owner reservation, a worker claim and a queued start are distinct signals. | takeover / authority / managementBroken | handoverAndClaims | handover-ack, handover-preserves, management-fence | Stated |
| `D-GRAPH.L437.S2` — Empty task lists or an empty issue annotation prove none of them absent. | takeover / authority / managementBroken | handoverAndClaims | handover-ack, handover-preserves, management-fence | Stated |
| `D-GRAPH.L437.S3` — An untaken start can be reassigned atomically. | takeover / authority / managementBroken | handoverAndClaims | handover-ack, handover-preserves, management-fence | Stated |
| `D-GRAPH.L437.S4` — A live manager acknowledges a management handover. | takeover / authority / managementBroken | handoverAndClaims | handover-ack, handover-preserves, management-fence | Stated |
| `D-GRAPH.L437.S5` — Replacing a live worker also requires its agreed handover or the ordinary authorized stop/return operation. | command / doStop / resetTarget / claimAllowed | handoverAndClaims | management-fence, claim-exclusive | Direct owner acts are authoritative inputs. Current workers remain reserved across management changes. Stored worker handover uses [v-workflow-handover]. |
| `D-GRAPH.L437.S6` — A silent or unresponsive holder remains a holder. | takeover / authority / managementBroken | handoverAndClaims | handover-ack, handover-preserves, management-fence | Stated |
| `D-GRAPH.L437.S7` — This feature adds no unilateral override. | takeover / authority / managementBroken | handoverAndClaims | handover-ack, handover-preserves, management-fence | Stated |
| `D-GRAPH.L437.S8` — Normal controller or operator escalation remains available. | External mechanism | — | — | External: controller/operator escalation. v35 case does not exercise escalation. [v-workflow-handover] |
| `D-GRAPH.L439.S1` — A management handover advances its management fence, not the task generation or existing step-attempt identity. | takeover / sameExecution / fence | handoverAndClaims | management-fence, handover-preserves | Runtime and next-change generation are unchanged. Stored attempt identity uses [v-workflow-handover]. |
| `D-GRAPH.L439.S2` — Current worker reservations remain valid unless the normal worker-transition protocol changes them. | takeover / graph.executors / sameExecution | handoverAndClaims | handover-preserves | Takeover preserves all existing worker reservations. |
| `D-GRAPH.L439.S3` — Admission and start producers must reserve in this same authoritative index before their starts act. | admit / reserved / startTask | identity | canonical-admission, start-reservation | A gated start requires its canonical reservation. |
| `D-GRAPH.L439.S4` — Replayed old-manager or independent-root starts therefore cannot create a second execution. | admissionAllowed / fence / executors | identity, handoverAndClaims | canonical-admission, management-fence | Queued starts carry the management fence at production. |
| `D-GRAPH.L441.S1.C1` — Takeover records its ownership transition | takeover / authority / managementBroken | handoverAndClaims | handover-ack, handover-preserves, management-fence | Stated |
| `D-GRAPH.L441.S1.C2` — fences competing admission before another start acts | takeover / authority / managementBroken | handoverAndClaims | handover-ack, handover-preserves, management-fence | Stated |
| `D-GRAPH.L441.S2` — An interrupted transition completes or rolls back from that record. | External mechanism | — | — | External: durable transaction recovery before/after ownership commit. [v-workflow-handover] |
| `D-GRAPH.L441.S3` — It does not use independent check-then-claim reads. | takeover / authority / managementBroken | handoverAndClaims | handover-ack, handover-preserves, management-fence | Stated |
| `D-GRAPH.L441.S4` — A manager change preserves active worker assignments. | takeover / authority / managementBroken | handoverAndClaims | handover-ack, handover-preserves, management-fence | Stated |
| `D-GRAPH.L441.S5` — A worker replacement follows normal stop, return and attempt rules instead of changing the recorded author of an existing attempt. | loseSession / doStop / doRestart / graph.authors | identity, handoverAndClaims | session-authorship, handover-preserves | Current-attempt actors are implicit. Actual stored-attempt transition and late report routing use [v-workflow-handover]. |
| `D-GRAPH.L443.S1` — For a newly filed child, containment alone determines included-work completion, not every leaf task's start. | childReady / boundaryClear / fileChild / canStartTask | childWaitsAndReadiness | default-child-boundary, child-file-preserves, child-work-not-checks | Stated |
| `D-GRAPH.L443.S2` — In an explicit owner plan, an unbound child imposes no guessed prerequisite on unrelated tasks. | childReady / boundaryClear / fileChild / canStartTask | childWaitsAndReadiness | default-child-boundary, child-file-preserves, child-work-not-checks | Stated |
| `D-GRAPH.L443.S3.C1` — Its work must be selected and assigned before execution | canProposeVersion / canSubReport / reserved / sourceApproved | childWaitsAndReadiness, startOrder | subworkflow-selected, source-approval, start-reservation | Canonical selection, source approval and assignment precede the original work's execution. |
| `D-GRAPH.L443.S3.C2` — the parent cannot close while required included work remains | canClose(i) / commissionedRefs / activeIssues | closeOnlyWhenDone | close-done, close-included | Parent completion follows its run-bound inclusion references and required checks. |
| `D-GRAPH.L443.S4` — The owner declares the dependencies of consumers before treating them as ready. | childReady / boundaryClear / fileChild / canStartTask | childWaitsAndReadiness | default-child-boundary, child-file-preserves, child-work-not-checks | Stated |
| `D-GRAPH.L445.S1` — The default one-task plan represents whole-issue integration. | childReady / boundaryClear / fileChild / canStartTask | childWaitsAndReadiness | default-child-boundary, child-file-preserves, child-work-not-checks | explicit-child-scope distinguishes an explicit plan with default-shaped steps from default integration. |
| `D-GRAPH.L445.S2` — An ordinary child without an explicit binding is therefore an input of that default task's next unsatisfied scheduling or completion boundary. | childReady / boundaryClear / fileChild / canStartTask | childWaitsAndReadiness | default-child-boundary, child-file-preserves, child-work-not-checks | explicit-child-scope distinguishes an explicit plan with default-shaped steps from default integration. |
| `D-GRAPH.L445.S3` — Its current worker is not restarted merely by filing the child. | childReady / boundaryClear / fileChild / canStartTask | childWaitsAndReadiness | default-child-boundary, child-file-preserves, child-work-not-checks | explicit-child-scope distinguishes an explicit plan with default-shaped steps from default integration. |
| `D-GRAPH.L445.S4` — The owner can replace the default with an explicit valid decomposition using the existing task-change rules. | childReady / boundaryClear / fileChild / canStartTask | childWaitsAndReadiness | default-child-boundary, child-file-preserves, child-work-not-checks | explicit-child-scope distinguishes an explicit plan with default-shaped steps from default integration. |
| `D-GRAPH.L445.S5` — Newly added independent tasks do not inherit its child wait. | childReady / boundaryClear / fileChild / canStartTask | childWaitsAndReadiness | default-child-boundary, child-file-preserves, child-work-not-checks | explicit-child-scope distinguishes an explicit plan with default-shaped steps from default integration. |
| `D-GRAPH.L447.S1` — Migration preserves each actual legacy held task/start as that task's explicit wait. | initialGraph / graph.holds / boundaryClear / noBlanketWait | childWaitsAndReadiness | legacy-task-waits | Actual extraction is [v-workflow-upgrade]. |
| `D-GRAPH.L447.S2` — It does not guess that every future task is affected. | initialGraph / graph.holds / boundaryClear / noBlanketWait | childWaitsAndReadiness | legacy-task-waits | Actual extraction is [v-workflow-upgrade]. |
| `D-GRAPH.L447.S3` — An explicit canonical graph selection can replace those compatibility waits with the declared valid dependencies. | Proposal.releases / keptHolds / versionRefusals / doProposeVersion | childWaitsAndReadiness | legacy-explicit-replace, legacy-part-specific | Valid whole-child, part-specific and empty dependencies replace named holds. Missing targets and cycles remain refused. |
| `D-GRAPH.L447.S4` — The old issue-wide stop is not retained as a second gate. | initialGraph / graph.holds / boundaryClear / noBlanketWait | childWaitsAndReadiness | legacy-task-waits | Actual extraction is [v-workflow-upgrade]. |
| `D-GRAPH.L449.S1` — The initial interface and proof cover a parent-child composition. | original / issueDefs / initialGraph / admit | identity | canonical-admission, start-reservation | Supported topology is explicit input. Independent groups refuse via composition-resolves. |
| `D-GRAPH.L449.S2.C1` — Identities remain globally qualified | original / issueDefs / initialGraph / admit | identity | canonical-admission, start-reservation | Supported topology is explicit input. Independent groups refuse via composition-resolves. |
| `D-GRAPH.L449.S2.C2` — task execution is not inherently owned by its document container | original / issueDefs / initialGraph / admit | identity | canonical-admission, start-reservation | Supported topology is explicit input. Independent groups refuse via composition-resolves. |
| `D-GRAPH.L449.S3` — Relationships across independent groups are an extension of the same operations, not a future close-and-copy mechanism. | original / issueDefs / initialGraph / admit | identity | canonical-admission, start-reservation | Supported topology is explicit input. Independent groups refuse via composition-resolves. |
| `D-GRAPH.L451.S5` — Legion uses its existing daemon and Dispatch graph, not a second workflow engine. | External mechanism | — | — | External: actual daemon/Dispatch execution engine. [v-workflow-identity] |
| `D-GRAPH.L453.S1` — The work-binding format's activation is the cutover. | External mechanism | — | — | External: binding format, transaction activation, projected status and API routing. [v-workflow-upgrade] |
| `D-GRAPH.L453.S2` — The responsible daemon and Dispatch create the child view with its canonical work reference and current execution-owner binding already committed. | External mechanism | — | — | External: binding format, transaction activation, projected status and API routing. [v-workflow-upgrade] |
| `D-GRAPH.L453.S3` — Its status is projected from that work. | External mechanism | — | — | External: binding format, transaction activation, projected status and API routing. [v-workflow-upgrade] |
| `D-GRAPH.L453.S4` — Work-control messages route through the canonical assignment. | External mechanism | — | — | External: binding format, transaction activation, projected status and API routing. [v-workflow-upgrade] |
| `D-GRAPH.L453.S5` — Normal conversation routes grant no execution ownership. | External mechanism | — | — | External: binding format, transaction activation, projected status and API routing. [v-workflow-upgrade] |
| `D-GRAPH.L453.S6` — Neither a Legion label nor a projected todo status can enqueue such a bound view through independent issue admission. | original / issueDefs / initialGraph / admit | identity | canonical-admission, start-reservation | Stated |
| `D-GRAPH.L455.S1` — Before activation, capable readers and the writer-produced fixture checks must stand for every participating component. | External mechanism | — | — | External: deployed-reader compatibility and feature cutover. Atomic runtime canonicalize models preservation only. [v-workflow-upgrade] |
| `D-GRAPH.L455.S2` — Binding existing work and disabling its old independent admission/child gate occur in the same feature cutover. | External mechanism | — | — | External: deployed-reader compatibility and feature cutover. Atomic runtime canonicalize models preservation only. [v-workflow-upgrade] |
| `D-GRAPH.L455.S3` — Afterward there is one advancing path. | External mechanism | — | — | External: deployed-reader compatibility and feature cutover. Atomic runtime canonicalize models preservation only. [v-workflow-upgrade] |
| `D-GRAPH.L455.S4` — Compatibility projections may remain for deployed readers, but no shadow scheduler remains. | External mechanism | — | — | External: deployed-reader compatibility and feature cutover. Atomic runtime canonicalize models preservation only. [v-workflow-upgrade] |
| `D-GRAPH.L455.S5` — An interrupted pre-commit conversion exposes no half-created independent child. | External mechanism | — | — | External: deployed-reader compatibility and feature cutover. Atomic runtime canonicalize models preservation only. [v-workflow-upgrade] |
| `D-GRAPH.L457.S1` — The known released fixture writer is legion-v26.112.0 at 4803fa099a4d9cf439f8814daa4d8f76bdf4ff65. | External mechanism | — | — | External: pinned writer legion-v26.112.0 / 4803fa099a4d9cf439f8814daa4d8f76bdf4ff65 and writer-produced fixture evidence. [v-workflow-upgrade] |
| `D-GRAPH.L457.S2` — Its validator refuses owner/part and multi-task plans, so it cannot be claimed as a writer of running inline sub-workflows. | External mechanism | — | — | External: pinned writer legion-v26.112.0 / 4803fa099a4d9cf439f8814daa4d8f76bdf4ff65 and writer-produced fixture evidence. [v-workflow-upgrade] |
| `D-GRAPH.L457.S3` — It supplies ordinary issue/child and held-parent fixtures. | External mechanism | — | — | External: pinned writer legion-v26.112.0 / 4803fa099a4d9cf439f8814daa4d8f76bdf4ff65 and writer-produced fixture evidence. [v-workflow-upgrade] |
| `D-GRAPH.L457.S4` — Unreleased inline prototypes are changed before their first canonical writer is enabled, not presented as released data. | External mechanism | — | — | External: pinned writer legion-v26.112.0 / 4803fa099a4d9cf439f8814daa4d8f76bdf4ff65 and writer-produced fixture evidence. [v-workflow-upgrade] |
| `D-GRAPH.L457.S5` — If another build actually writes an additional live form before cutover, the implementation records that producer's exact hash and adds its writer-produced fixture before activating the new format. | External mechanism | — | — | External: pinned writer legion-v26.112.0 / 4803fa099a4d9cf439f8814daa4d8f76bdf4ff65 and writer-produced fixture evidence. [v-workflow-upgrade] |
| `D-GRAPH.L457.S6` — Unsupported fixture setup is no pass, and unknown stored active forms are not discarded. | External mechanism | — | — | External: pinned writer legion-v26.112.0 / 4803fa099a4d9cf439f8814daa4d8f76bdf4ff65 and writer-produced fixture evidence. [v-workflow-upgrade] |
| `D-GRAPH.L459.S1` — For each removed task with implementation work, plan selection records the owner's cancellation reason and retained archival tags, or its original canonical work under a new binding. | versionRefusals / doProposeVersion / accounted / retainedCancellation | noLostWork | disposition-required, disposition-retention, disposition-transfer | Stated |
| `D-GRAPH.L459.S2` — The disposition is keyed by the original task. | versionRefusals / doProposeVersion / accounted / retainedCancellation | noLostWork | disposition-required, disposition-retention, disposition-transfer | Stated |
| `D-GRAPH.L459.S3` — It is not inferred from disappearance from a plan. | versionRefusals / doProposeVersion / accounted / retainedCancellation | noLostWork | disposition-required, disposition-retention, disposition-transfer | Stated |
| `D-GRAPH.L459.S4` — Selection and disposition commit together. | versionRefusals / doProposeVersion / accounted / retainedCancellation | noLostWork | disposition-required, disposition-retention, disposition-transfer | Stated |
| `D-GRAPH.L459.S5` — A missing required disposition or retained head leaves the selected plan unchanged. | versionRefusals / doProposeVersion / accounted / retainedCancellation | noLostWork | disposition-required, disposition-retention, disposition-transfer | Stated |
| `D-GRAPH.L459.S6` — Archival tags are separate from task and pull-request branches. | External mechanism | — | — | External: remote archival-tag reachability through branch deletion/reset and process restart. dispositionRetained monitors abstract archive immutability. [v-work-disposition] |
| `D-GRAPH.L459.S7` — Legion keeps them unchanged across branch deletion, branch reset, later work and restart. | External mechanism | — | — | External: remote archival-tag reachability through branch deletion/reset and process restart. dispositionRetained monitors abstract archive immutability. [v-work-disposition] |
| `D-GRAPH.L459.S8` — Moving the original work uses R30's preserved identity and authority rules. | validTransfer / executionPlan / doProposeVersion / authority | noLostWork, versionOwned, identity | disposition-transfer, version-task-owner | The source owner authorizes an original-task binding transfer to an accessible managed destination. This is not whole-workflow management takeover. |
| `D-GRAPH.L459.S9` — The formal model audits retained work records, including cancelled tasks. | versionRefusals / doProposeVersion / accounted / retainedCancellation | noLostWork | disposition-required, disposition-retention, disposition-transfer | Stated |
| `D-GRAPH.L459.S10` — Its delivery property explicitly excludes intentionally cancelled work. | versionRefusals / doProposeVersion / accounted / retainedCancellation | noLostWork | disposition-required, disposition-retention, disposition-transfer | Stated |
| `D-GRAPH.L459.S11` — Its automatic-close property still requires every agreed check to pass and excludes a person's manual close. | canClose(i) / graph.checks / manualClose(i) | closeOnlyWhenDone | close-agreed, close-included, manual-no-pass | The independent audit distinguishes automatic close from a personal act that creates no pass. |
| `D-GRAPH.L459.S12` — No removed-task filter may silently make either property true. | versionRefusals / doProposeVersion / accounted / retainedCancellation | noLostWork | disposition-required, disposition-retention, disposition-transfer | Stated |
| `D-GRAPH.L461.S1` — The responsible implementation worker prepares retention through its normal repository push credential before selection removes the work. | External mechanism | — | — | External: worker push credential, exact tag namespace and remote verification. canArchive models refusal of a conflicting immutable abstract tag. [v-work-disposition] |
| `D-GRAPH.L461.S2` — It pushes the head and a lightweight archival tag under `refs/tags/legion-cancelled/<opaque-work-id>/<head-sha>`. | External mechanism | — | — | External: worker push credential, exact tag namespace and remote verification. canArchive models refusal of a conflicting immutable abstract tag. [v-work-disposition] |
| `D-GRAPH.L461.S3` — The namespace uses the canonical opaque work id, not a private issue key. | External mechanism | — | — | External: worker push credential, exact tag namespace and remote verification. canArchive models refusal of a conflicting immutable abstract tag. [v-work-disposition] |
| `D-GRAPH.L461.S4` — The daemon verifies the remote tag reaches the recorded head before committing cancellation. | External mechanism | — | — | External: worker push credential, exact tag namespace and remote verification. canArchive models refusal of a conflicting immutable abstract tag. [v-work-disposition] |
| `D-GRAPH.L461.S5` — A tag already at that head is reusable. | External mechanism | — | — | External: worker push credential, exact tag namespace and remote verification. canArchive models refusal of a conflicting immutable abstract tag. [v-work-disposition] |
| `D-GRAPH.L461.S6` — A conflicting tag is refused, not overwritten. | External mechanism | — | — | External: worker push credential, exact tag namespace and remote verification. canArchive models refusal of a conflicting immutable abstract tag. [v-work-disposition] |
| `D-GRAPH.L461.S7` — The managing owner needs no repository push credential of its own. | External mechanism | — | — | External: worker push credential, exact tag namespace and remote verification. canArchive models refusal of a conflicting immutable abstract tag. [v-work-disposition] |
| `D-GRAPH.L461.S8` — Existing worker assignment and authorization rules determine who prepares that push. | External mechanism | — | — | External: worker push credential, exact tag namespace and remote verification. canArchive models refusal of a conflicting immutable abstract tag. [v-work-disposition] |
| `D-GRAPH.L463.S1` — The affected existing system statements include `first-phase-explanation-names-children-and-blockers`, `retro-hold-for-children`, `architects-can-adopt-unstarted-closed-tree-members`, `owner-plan-taken` and `earlier-owner-plan-not-taken`. | External mechanism | — | — | External: deployed system statements. The v35 procedure names real operations and evidence, not the five statement assertions explicitly. [v-workflow-production] |
| `D-GRAPH.L463.S2` — Their replacements describe task-specific waits, canonical ownership and retained execution. | External mechanism | — | — | External: deployed system statements. The v35 procedure names real operations and evidence, not the five statement assertions explicitly. [v-workflow-production] |
| `D-GRAPH.L463.S3` — The production-check role records them after deployment. | External mechanism | — | — | External: deployed system statements. The v35 procedure names real operations and evidence, not the five statement assertions explicitly. [v-workflow-production] |
| `D-GRAPH.L463.S4` — This amendment builds no continuing-intent controller. | External mechanism | — | — | External: deployed system statements. The v35 procedure names real operations and evidence, not the five statement assertions explicitly. [v-workflow-production] |

### Excluded source slices

The inventory’s 71 exclusions were reviewed against the source.
They are provenance citations, measured history, examples, current-code descriptions, lead-ins and external precedents.
No excluded normative rule was discarded. The D-WAITS example restates the wait edges already mapped above.
D-GRAPH.L427.S5 describes the old foreign-reference refusal, not the approved R29 behavior.
The normative D-GRAPH.L451.S5 statement remains a row even though the preceding precedent sentences are excluded.
The other operational Design sections repeat requirements but add details not indexed by the supplied three-section inventory.
The supplemental rows below preserve those details instead of treating absence from the inventory as permission to omit them.



### Supplemental operational Design clauses

The supplied inventory covers three Design subsections only.
The following source-line IDs extend that inventory without renumbering any of its 812 rows.
They identify exact additional source sentences in the same approved body.
Worked example plans and current-code descriptions are context, not replacement rules.
Each table cell carrying a fix outcome is an operational clause. Its Returns cell is recorded separately.
Root v50 replaces rows `D-RUN.L301.S4` and `D-RUN.L301.S6` below with `V50.D-RUN.L315.S4` and `V50.D-RUN.L315.S6` in “V50 — a fresh agent for another backend or role (R6), and the pod line's prompt parts” above.
The other `D-RUN.L301` rows keep their exact text at root v50, where that paragraph is line 315.

| Source ID and exact operational text | Actual action/helper | Independent monitor | Fault | Evidence or limitation |
| --- | --- | --- | --- | --- |
| `D-FORM.L232.S1` — The tasks are the task blocks of the issue's plan, which Dispatch has today with what a task needs and what it serves. | Plan / TaskDef / gen/plans.ts | No parser monitor | — | Plan values are input. Actual document blocks and served requirements use [v-steps] [v-change]. |
| `D-FORM.L232.S2` — A task block gets six attributes for the workflow: | TaskDef / StepDef / Composition | No parser monitor | — | The following rows distinguish modeled attributes from document parsing. [v-steps] |
| `D-FORM.L234.S1` — `steps`: the steps in order. | StepDef.pos / enter / settle | onlyAllowedStarts | group-reported | Ordered positions define groups. Parsing uses [v-steps]. |
| `D-FORM.L234.S2` — A step is a role, or a role and a key, as `implementer:cd`. | StepDef.role / declaredAgent / Composition.keys | oneStepPerAgent, identity | agent-free, declaration-admission | The supplied sessions encode role/key selection. Actual syntax uses [v-steps]. |
| `D-FORM.L234.S3` — Steps joined with `+` run together on one head, as `tester+reviewer` (R25). | StepDef.pos / enter / base / settle | onlyAllowedStarts | group-reported, default-common-head | Joined steps share a group and pinned read head. |
| `D-FORM.L235.S1` — `owner`: the role of a sub-owner, in place of `steps`. | TaskDef.sub / subAgent / planRefusals | startOrder | refuse-steps-and-owner | A sub-owner task has parts instead of ordinary steps. Role text uses [v-own-role]. |
| `D-FORM.L236.S1` — `issue`: the existing child issue identifying that same sub-workflow, when one is already named. | childIssue / issueDefs / IssueDef.view | identity | declaration-admission | A supplied binding refers to the existing canonical child. |
| `D-FORM.L236.S2` — An inline group receives one canonical child view under R31. | childIssue / issueDefs / sourceIssue | identity | declaration-admission | inlinePartCanonicalWorkflowMappingTest checks nested and sim12 inputs. |
| `D-FORM.L237.S1` — `parent`: the block that this task stands under in the tree of the issue. | TaskDef.parent / parentAllows | startOrder | part-parent | The executable parent relation is explicit. Actual tree lookup uses [v-steps]. |
| `D-FORM.L237.S2` — A part names its task with it. | TaskDef.parent / partsOf | startOrder | part-parent | A part starts only while its sub-owner task runs. |
| `D-FORM.L238.S1` — `merges`: the work of this task merges when it is done. | mergesBy / lastDone / doMerge | mergeOrder | separate-merge | The task follows its selected merge path. |
| `D-FORM.L239.S1` — `attests`: the tasks that the steps of this task attest, where they are not the tasks that it needs (R24). | TaskDef.attests / hasAttests / targets | attestedDone, attestedMerge | all-attesters | Explicit targets replace the default needed-task target set. |
| `D-FORM.L241.S1` — A role of an owner is a new block of the plan. | Composition.roles / roleIds / declarationRefusals | onlyAllowedStarts | declaration-admission | Role/model validity is modeled. Actual role-block schema uses [v-own-role]. |
| `D-FORM.L241.S2` — Its type and its model are attributes, and its prompt is its text. | RoleDef / declarationRefusals | onlyAllowedStarts | declaration-admission | Prompt text and actual model launch use [v-own-role]. |
| `D-FORM.L243.S1` — The plan is the document `plan.md` of the issue. | External document lookup | — | — | Agreed check [v-change]. The model takes a Plan value. |
| `D-FORM.L243.S2` — An owner gives it with the `legion` tool, by its document and its version, as it gives the document of the design gate today. | Proposal.owner / doProposeVersion | versionOwned | version-task-owner | Exact CLI/document version delivery uses [v-change]. |
| `D-FORM.L243.S3` — Legion carries out only a version that an owner gave it. | versions / graph.definition / doProposeVersion | versionOwned, versionEditable | version-task-owner, version-task-editable | Only selected accepted input changes execution. |
| `D-FORM.L243.S4` — The work of an issue starts at the moment when Legion starts its planner today. | initSetup / startTask | startOrder | start-needs | Actual admission/start event uses [v-steps]. |
| `D-FORM.L243.S5` — An agent reports the result of its step as a worker completes its phase today. | doPass / doReportFailure / settle | onlyAllowedStarts | group-reported | API/report transport uses [v-steps] [v-return]. |
| `D-FORM.L243.S6` — An owner stops a task with the same tool. | doStop / command / commandAllowed | handoverAndClaims, doneStays | management-fence, preserve-done | Actual CLI transport uses [v-change]. |
| `D-FORM.L289.S1` — A plan defines its own work and names original foreign work by qualified references under R29. | WorkRef / original / composedPlan | composedWaits, identity | composition-resolves | References retain issue/block identity. |
| `D-FORM.L289.S2` — A reference adds no copied task or second execution. | resolveWork / origins / admit | identity | canonical-admission | References decorate existing Plan slots. |
| `D-FORM.L289.S3` — Legion reads the parent of each task block, which is the node that it stands directly under. | TaskDef.parent / parentAllows | startOrder | part-parent | Actual selected tree parsing uses [v-steps]. |
| `D-FORM.L289.S4` — A task block whose parent is no task block of the same plan is a task at the top of the plan. | TaskDef.parent / initialTasks | startOrder | part-parent | Top-level executable input has parent=-1. Tree classification uses [v-steps]. |
| `D-FORM.L289.S5` — A task block whose parent is a task of the same plan with a sub-owner is a part of that task. | partsOf / parentAllows / referencesPresent | startOrder, versionReferences | part-parent, version-references | Executable parents must be sub-owner tasks. |
| `D-FORM.L289.S6` — A task block whose parent is a task of the same plan with no sub-owner, or an element, is an element. | Composition.elements / unresolved | composedWaits | composition-resolves | The input classifies non-executable elements. Actual classification uses [v-steps]. |
| `D-FORM.L289.S7` — Legion carries out the tasks at the top and the parts. | initialTasks / startTask / parentAllows | startOrder | part-parent, part-added | Execution uses selected top tasks and parts. |
| `D-FORM.L289.S8` — It does not carry out an element: a planner writes elements as the guide of the steps after it. | Composition.elements / unresolved | composedWaits | composition-resolves | A qualified need on an element is refused. Planner guide text uses [v-steps]. |
| `D-FORM.L289.S9` — Legion refuses an element that names `steps`, `owner` or `merges`, because it cannot carry that out. | External tree/schema validation | — | — | Agreed check [v-refusal]. Plan values contain executable slots, not malformed element attributes. |
| `D-FORM.L289.S10` — It refuses a need naming a planner element. | unresolved / Composition.elements | composedWaits | composition-resolves | aliasResolutionAndNonExecutableTest checks the non-executable refusal. |
| `D-FORM.L289.S11` — Executable parent-child work follows R29. | resolveWork / composedPlan / waitCycleWith | composedWaits | composition-cycle, composition-resolves | Complete selected event waits are checked. |
| `D-FORM.L289.S12` — Legion's answer to a later version names each task that the version adds. | External response payload | — | — | Agreed check [v-change]. Accepted presence is modeled, answer wording is not. |
| `D-FORM.L289.S13` — The requirement and its checks are in dispatch://INFRA-1888/spec#b-r-one-plan. | External document contract | — | — | Agreed check [v-change]. |
| `D-FORM.L291.S1` — Dispatch keeps the parent of each node in the tree of the issue (dispatch://INFRA-1253). | External persistence | — | — | Agreed check [v-steps]. TaskDef.parent is the supplied executable projection. |
| `D-FORM.L291.S2` — An agent sets the parent of a task block with `parent`, because a task block cannot hold another task block in the text. | External document syntax | — | — | Agreed check [v-steps]. |
| `D-FORM.L291.S3` — Legion reads the parent, the attributes and the text of each block at the one version that the owner gave. | graph.definition / versions | versionReferences | version-references | Exact versioned tree/text retrieval uses [v-change]. |
| `D-FORM.L291.S4` — Until Dispatch serves that tree, that is the version of the plan document. | External document retrieval | — | — | Agreed check [v-change]. |
| `D-FORM.L291.S5` — There the parent of a task block is the block that its `parent` names, and a task block with no `parent` stands at the top. | TaskDef.parent / referencesPresent | versionReferences | version-references | Actual syntax/default parsing uses [v-steps]. |
| `D-FORM.L291.S6` — After that, it is the plan of the tree at that version. | External versioned tree retrieval | — | — | Agreed check [v-change]. |
| `D-FORM.L291.S7` — Legion refuses a version when `parent` names a block of the plan that the version does not hold. | referencesPresent / parentsPresent / versionRefusals | versionReferences | version-references | Accepted executable parents must remain present. |
| `D-FORM.L291.S8` — It also refuses a version when Dispatch cannot give the plan of the tree at that version. | External failed lookup | — | — | Agreed check [v-change]. A failed document read supplies no candidate Plan. |
| `D-FORM.L293.S1` — The default steps are `planner`, `implementer`, `tester+reviewer` and `acceptance:owner`. | examples.defaultPlan / defaultNextWork / defaultShaped | onlyAllowedStarts | default-common-head, declaration-admission | Default steps pin tester/reviewer together before owner acceptance. |
| `D-FORM.L293.S2` — The role `acceptance` is the owner's reading of the finished work, which is today's accepting phase. | ownerKeys / baseAgent / acquire | handoverAndClaims | owner-key-current | First owner-key acquisition uses current authority. Actual acceptance prompt uses [v-steps]. |
| `D-FORM.L293.S3` — With Legion's retro and merge after them, that is today's seven phases, with the tester and the reviewer together and the retro beside the merge. | defaultPlan / lastDone / retroRunning | onlyAllowedStarts, oneRetroPerMerge | default-common-head, merge-retro | Runtime counts and retro assignment are explicit. |
| `D-FORM.L293.S4` — A planner writes the elements of its plan into the plan, under the block of the task that it plans. | External planner text | — | — | Agreed check [v-guidance]. |
| `D-FORM.L293.S5` — In the default steps with no plan from the owner, the planner first writes the block of the task `default`, with no `steps`. | External planner/document operation | — | — | Agreed check [v-steps]. defaultPlan represents the resolved steps. |
| `D-FORM.L293.S6` — So each plan has one form: its tasks at the top, and under each task its parts or the elements of its planner. | TaskDef.parent / partsOf / Composition.elements | startOrder, composedWaits | part-parent, composition-resolves | Actual tree encoding uses [v-steps]. |
| `D-FORM.L293.S7` — A planner step of an owner's plan also reports its plan to the steps after it. | doPass / settle | onlyAllowedStarts | group-reported | Report text in later launches uses [v-steps]. |
| `D-RUN.L299.S1` — The daemon carries the plan out, and a task takes the place of the issue as its unit of work. | startTask / settle / step | startOrder, onlyAllowedStarts | start-needs, group-reported | This is a design model, not daemon refinement. Real execution uses [v-steps]. |
| `D-RUN.L299.S2` — Agents run in the assigned environment of the active workflow. | External runtime allocation | — | — | Agreed check [v-unplanned-takeover]. |
| `D-RUN.L299.S3` — A child issue view does not require another environment. | External runtime allocation | — | — | Agreed check [v-unplanned-takeover]. |
| `D-RUN.L299.S4` — Existing environments and work remain under R31. | canonicalize / sameExecution | handoverAndClaims | cutover-preserves | Actual execution environment retention uses [v-workflow-upgrade]. |
| `D-RUN.L299.S5` — No second program runs in the pod. | External runtime/prompt contract | — | — | Agreed check [v-own-pod]. |
| `D-RUN.L299.S6` — The reasons, and what speaks for a program in the pod, are in dispatch://INFRA-3570/artifact/decisions-md. | External deployment contract | — | — | Agreed check [v-own-pod]. |
| `D-RUN.L301.S1` — An agent can register that it wants a pod of its own for a task (R21). | External session text | — | — | Agreed checks [v-own-pod] [v-own-pod-read]. |
| `D-RUN.L301.S2` — The line starts with the word `SEPARATE-POD`, and the issue, the task and the reason follow. | External prompt/session syntax | — | — | Agreed checks [v-own-pod] [v-own-pod-read]. |
| `D-RUN.L301.S3` — Legion's worker prompt asks for such a line today. | External composer | — | — | Agreed check [v-own-pod]. |
| `D-RUN.L301.S4` — A reply that waits ends with a line that starts with `WAITING` (`worker-common.md` in `packages/daemon/internal/prompts/go`). | External prompt text | — | — | Agreed check [v-own-pod]. |
| `D-RUN.L301.S5` — Legion's own part of each prompt gives the form (`Compose` in `packages/daemon/internal/prompts/prompts.go`). | External composer | — | — | Agreed check [v-own-pod]. |
| `D-RUN.L301.S6` — That part is `architect-common.md` for an owner and a sub-owner, and `worker-common.md` for the agent of a step. | External composer | — | — | Agreed check [v-own-pod]. |
| `D-RUN.L301.S7` — Legion does not read the line. | External runtime/session behavior | — | — | Agreed check [v-own-pod]. No model action consumes a pod wish. |
| `D-RUN.L301.S8` — So the line changes no plan and no task, and Legion tells nobody. | External runtime/session behavior | — | — | Agreed check [v-own-pod]. It is not a Plan or action input. |
| `D-RUN.L303.S1` — The wishes are read from the stored sessions, when a person or an agent of the deployment wants the count. | External session query | — | — | Agreed check [v-own-pod-read]. This is not a task-return count. |
| `D-RUN.L303.S2` — This deployment's transcript store holds the sessions of Legion's pods today, with the role of each message. | External storage | — | — | Agreed check [v-own-pod-read]. |
| `D-RUN.L303.S3` — One query there lists each line of an agent's own text that starts with the word. | External session query | — | — | Agreed check [v-own-pod-read]. |
| `D-RUN.L303.S4` — It counts no prompt, no task text and no tool call. | External query filtering | — | — | Agreed check [v-own-pod-read]. No return-accounting claim applies. |
| `D-RUN.L303.S5` — A line that lacks a field still counts. | External query filtering | — | — | Agreed check [v-own-pod-read]. |
| `D-RUN.L303.S6` — The step records of the same task (R17) show how the work went without the pod. | External persisted records | — | — | Agreed checks [v-records] [v-own-pod-read]. |
| `D-RUN.L303.S7` — A deployment with no such store reads the sessions that Legion keeps. | External fallback session read | — | — | Agreed check [v-own-pod-read]. No model session-store implementation is claimed. |
| `D-RETURNS.L307.S1` — When a step failed, the task returns to an earlier step of the same task, and the agent of that step gets the report. | canFail / localReturn / ownReturn / settle / resetTarget | onlyAllowedStarts, completion | return-destination, v3-return-together, add-wait-cycle | Invalid report has no state transition. Exact unchanged-refusal reporting is behavior, not a separate monitor. |
| `D-RETURNS.L307.S2` — A failed step that attests other tasks returns each task that it names to the last implementation step of that task (R24). | canFail / localReturn / ownReturn / settle / resetTarget | onlyAllowedStarts, completion | return-destination, v3-return-together, add-wait-cycle | Invalid report has no state transition. Exact unchanged-refusal reporting is behavior, not a separate monitor. |
| `D-RETURNS.L307.S3` — A failed step that attests its own task returns it to the last implementation step at or before the failed step. | canFail / localReturn / ownReturn / settle / resetTarget | onlyAllowedStarts, completion | return-destination, v3-return-together, add-wait-cycle | Invalid report has no state transition. Exact unchanged-refusal reporting is behavior, not a separate monitor. |
| `D-RETURNS.L307.S4` — Where there is none, as for a test that the plan puts before the implementation, the task goes on, and the test runs again once the last step passed. | canFail / localReturn / ownReturn / settle / resetTarget | onlyAllowedStarts, completion | return-destination, v3-return-together, add-wait-cycle | Invalid report has no state transition. Exact unchanged-refusal reporting is behavior, not a separate monitor. |
| `D-RETURNS.L307.S5` — Each later failure of that test counts as one return (R24). | replayOnward / settleOutcome / countReturns / returnBroken | returnAccounting | return-counts, rerun-failure-goes-on | Failed replay settlement counts one returned task. The former missing-property catalog reason is obsolete. |
| `D-RETURNS.L307.S6` — Returns that land on one task at one time go to the earliest step that any of them names, and each later step runs again (R24). | canFail / localReturn / ownReturn / settle / resetTarget | onlyAllowedStarts, completion | return-destination, v3-return-together, add-wait-cycle | Invalid report has no state transition. Exact unchanged-refusal reporting is behavior, not a separate monitor. |
| `D-RETURNS.L307.S7` — This is today's move of an issue back to an earlier phase (`Table` and `backwardRefusal` in `packages/daemon/internal/workflow`). | canFail / localReturn / ownReturn / settle / resetTarget | onlyAllowedStarts, completion | return-destination, v3-return-together, add-wait-cycle | Invalid report has no state transition. Exact unchanged-refusal reporting is behavior, not a separate monitor. |
| `D-RETURNS.L308.S1` — Legion refuses a report that names a step of another task, or a step that is not earlier, as it refuses such a move today. | canFail / localReturn / ownReturn / settle / resetTarget | onlyAllowedStarts, completion | return-destination, v3-return-together, add-wait-cycle | Invalid report has no state transition. Exact unchanged-refusal reporting is behavior, not a separate monitor. |
| `D-RETURNS.L308.S2` — The refusal changes nothing, and the agent reports again. | canFail / localReturn / ownReturn / settle / resetTarget | onlyAllowedStarts, completion | return-destination, v3-return-together, add-wait-cycle | Invalid report has no state transition. Exact unchanged-refusal reporting is behavior, not a separate monitor. |
| `D-RETURNS.L309.S1` — For a return by the merger (R13), each step of the task is an earlier step. | refuseOutcome / resetTarget | onlyAllowedStarts | return-destination | The bounded merger refusal returns to first implementation. Exact merger-selected destination uses [v-merge]. |
| `D-RETURNS.L309.S2` — The retro and the merge return no task for a defect that their own role sees (R23). | reportDefect / endRetro / addDefects | oneRetroPerMerge, verificationLifecycle | defect-exclusive | A role finding queues a cause without changing task phase. |
| `D-RETURNS.L310.S1` — A task with a sub-owner has no steps, so no step of it returns. | TaskDef.sub / taskSteps / planRefusals | startOrder | refuse-steps-and-owner | The validator refuses both steps and sub-owner. |
| `D-RETURNS.L310.S2` — A step that attests it returns it to its sub-owner (R24). | resetTarget / nextPart / refusedAdds | completionOnFixtures | add-wait-cycle | The sub-owner activates the next reserved repair part. |
| `D-RETURNS.L310.S3` — Each of its parts returns by these rules, with its own count. | settleOutcome / countReturns / returns | returnAccounting | return-counts | Returns are keyed by original task, including parts. |
| `D-RETURNS.L310.S4` — A refused merge of such a task goes to its sub-owner, which adds a part. | refuseOutcome / resetTarget / nextPart | completionOnFixtures | add-wait-cycle | The added part is checked against complete waits before activation. |
| `D-RETURNS.L311.S1` — Legion stops no task for a count of returns, as it stops no issue for one today (dispatch://INFRA-2551). | countReturns / returnBroken | returnAccounting | returns-never-stop | At a hook threshold the approved path retains task execution. |
| `D-RETURNS.L311.S2` — The two settings of today apply to each task. | Bounds.reviewCap / hookEvery / countReturns | returnAccounting | return-counts | Both settings apply per task. |
| `D-RETURNS.L312.S1` — The first setting is `review_round_cap`, 3 by default. | noBounds / planSetup / Bounds.reviewCap | returnAccounting | return-counts | Default reviewCap is 3. Focused fixtures can set it to 1. |
| `D-RETURNS.L312.S2` — At that count of failed steps of the type review, Legion tells the owner of the task. | requestsChanges / rounds / countReturns | returnAccounting | return-counts | The review-cap threshold effect records the owner notification decision. Actual delivery uses [v-return]. |
| `D-RETURNS.L312.S3` — It tells one time for each value of the setting. | countReturns / thresholds | returnAccounting | return-counts | The cap fires when the review count equals its setting. Settings are fixed during a run. |
| `D-RETURNS.L313.S1` — The second setting is the hooks of the deployment. | Bounds.hookEvery / countReturns | returnAccounting | return-counts | Deployment configuration is supplied input. Actual hook text uses [v-return]. |
| `D-RETURNS.L313.S2` — A hook prompts the agents of the roles that it names, by default at each fifth return of any kind. | noBounds / hookEvery / countReturns / thresholds | returnAccounting | return-counts | Default hookEvery is 5. Actual role-topic prompt delivery uses [v-return]. |
| `D-FIX.L329.S1` — A fix runs the implementation step of a task again while the other steps of the task go on (R7a). | startFix / runFix / canAcquire / afterFix | onlyAllowedStarts, oneStepPerAgent, fixAlone | fix-eligible, fix-step-order, fix-only-push | The fix uses firstOf and its current session. |
| `D-FIX.L331.S1` — Legion learns of a failed check from the event `check.state_changed` of dispatch://INFRA-4843 (its R5 and R8). | ciReport | oneFixPerHead | fix-delivers | A check outcome is authoritative input. Actual NATS/Dispatch delivery uses [v-fix-end]. |
| `D-FIX.L331.S2` — Legion reads no CI itself. | ciReport / checkEvidence | No transport monitor | — | Inputs represent published Dispatch states, not direct GitHub reads. [v-fix-end] |
| `D-FIX.L332.S1` — Legion applies R7a to the states that it holds at each event, and each time a step starts or ends. | legionMoves / canStartFix / recordStep | onlyAllowedStarts, oneFixPerHead | fix-eligible, fix-once | Enabled fixes are reconsidered after each transition. |
| `D-FIX.L332.S2` — So a failure that came while no fix could start starts one later, at the same head. | ci / fixEligible / canStartFix | onlyAllowedStarts, oneFixPerHead | fix-eligible, fix-once | The failed state persists until handled or superseded by a new head. |
| `D-FIX.L333.S1` — Dispatch derives the result of a check that a CI job runs from the job's check run. | External CI comparison | — | — | Agreed check [v-fix-end]. ciReport consumes the derived state. |
| `D-FIX.L333.S2` — The result holds the job's name and the address of its page, where GitHub gave one (`ciObserved` in `packages/envoy/internal/dispatch/api/results_ci.go`). | External result payload | — | — | Agreed checks [v-fix] [v-fix-end]. |
| `D-FIX.L333.S3` — When Legion starts a fix, it reads that result of the check at that head once. | startFix / Fix.checks / fixedAt | oneFixPerHead | fix-once | Exact result read/job payload uses [v-fix]. |
| `D-FIX.L333.S4` — Legion takes only the job's name and address from that read, and no pass or fail. | External result read | — | — | Agreed check [v-fix-end]. Published verdict input remains authoritative. |
| `D-FIX.L333.S5` — So R10 of INFRA-4843 holds. | External event/read separation | — | — | Agreed check [v-fix-end]. |
| `D-FIX.L333.S6` — Legion gives the name and the address to the fix (R4). | External launch payload | — | — | Agreed check [v-fix]. |
| `D-FIX.L334.S1` — Today Dispatch derives these results only at the newest head of the issue's pull request (`deriveCIResults` in the same file). | External result comparison | — | — | Historical source context. Actual per-head mechanism uses [v-checks-scope]. |
| `D-FIX.L334.S2` — R7a needs them at the head of each task. | ciTask / ciOf / currentCi / normalize | oneFixPerHead | fix-once, fix-delivers | Every check belongs to a task/head. Actual subject comparison uses [v-checks-scope]. |
| `D-FIX.L334.S3` — R4 of INFRA-4843 asks for states at each open head of an issue, and at each former head of an open pull request. | External check subjects | — | — | Agreed check [v-checks-scope]. |
| `D-FIX.L334.S4` — The plan of this work settles this with how CI runs on the commits of a task. | External CI/task integration | — | — | Agreed checks [v-fix-end] [v-checks-scope]. |
| `D-FIX.L335.S1` — Where the result holds no address, the task names the job and the head. | External launch payload | — | — | Agreed check [v-fix]. |
| `D-FIX.L335.S2` — The agent then finds the run from the head, with the read that R1 of dispatch://INFRA-1303 gives. | External agent GitHub read | — | — | Agreed check [v-fix-judge]. |
| `D-FIX.L336.S1` — While a fix runs, only the fix pushes to the branch of the task. | canPass / fixEnded / broken | fixAlone | fix-only-push | endFix and failFix are the only allowed writers while the fix runs. |
| `D-FIX.L336.S2` — So a fix made new commits when the head of the task at its end is not the head at its start. | Fix.from / Fix.pushed / fixEnded | fixAlone | fix-only-push | A pushed modeled commit extends the task head. Actual Git comparison uses [v-fix]. |
| `D-FIX.L337.S1` — Before a step starts after a fix, Legion moves the working copy of the task to the head of the task. | enter / base / readHead | onlyAllowedStarts | fix-step-order | The modeled group repins its read head. Actual checkout uses [v-fix]. |
| `D-FIX.L338.S1` — A review step that started at commit X ends with a review of X, also after a fix pushed. | base / Rep.rd / doPass | attestedDone | all-attesters | The report retains its original read. GitHub review attachment uses [v-fix] [v-review-range]. |
| `D-FIX.L338.S2` — Today the daemon refuses a review whose head is not the current head of the pull request (`refusesRound` in `packages/daemon/internal/workflow/review.go`). | External review API | — | — | Historical source context. Agreed check [v-fix]. |
| `D-FIX.L338.S3` — The build lets the review of X decide a review step that ran at the same time as a fix. | Rep.rd / doPass / afterFixOutcome | onlyAllowedStarts | fix-drained | Actual GitHub review ingestion uses [v-fix]. |
| `D-FIX.L338.S4` — R11 then keeps X for the next review. | External previous-review launch payload | — | — | Agreed check [v-review-range]. Rep.rd alone is not that launch argument. |
| `D-FIX.L339.S1` — The role texts of dispatch://INFRA-1303 allow one more run of a failed job for each head, across all roles (its R1). | External role decision | — | — | Agreed check [v-fix-judge]. |
| `D-FIX.L339.S2` — The agent of a step at the same time as a fix leaves the failure to the fix (R7a). | Fix.gotRep / Rep.toFix / settleGroup | onlyAllowedStarts | fix-drained | The workflow handles reports sent to a fix. Agent diagnosis uses [v-fix-judge]. |
| `D-FIX.L339.S3` — So a review and a fix do not both run a job again. | External agent retry coordination | — | — | Agreed check [v-fix-judge]. Model CI inputs do not count actual GitHub rerun requests. |
| `D-FIX.L340.S1` — Dispatch computes the state of a check from its results (dispatch://INFRA-4843, its R4). | External result computation | — | — | Agreed checks [v-fix-end] [v-checks-scope]. |
| `D-FIX.L340.S2` — In the model of dispatch://INFRA-1253, each result is a node (its R12). | External persistent graph | — | — | Agreed check [v-records]. |
| `D-FIX.L340.S3` — There a step of a workflow can be a node that results point at. | External result/attempt linkage | — | — | Agreed checks [v-records] [v-fix-end]. |
| `D-FIX.L340.S4` — So a fix needs no record outside that model. | External persistent record scheme | — | — | Agreed checks [v-records] [v-fix-end]. |
| `D-FIX.L341.S1` — R16 takes a later version of a plan that changes only the text of a running task, as dispatch://INFRA-1888 asks (its R1 and R2). | External task-text selection | — | — | Agreed check [v-change]. The concrete running_task_text_test.go case is listed below. |
| `D-FIX.L341.S2` — Such a version sends nothing to a fix or to a step at the same time as a fix. | External task-text delivery | — | — | Agreed check [v-change], plus the concrete text-only test listed below. |
| `D-FIX.L341.S3` — Each start task after it holds the new text. | External launch text | — | — | Agreed check [v-change], plus the concrete text-only test listed below. |
| `D-FIX.L341.S4` — That is a fix that starts later, also one that waits for its agent. | External launch text | — | — | Agreed checks [v-change] [v-fix]. |
| `D-FIX.L341.S5` — It is also a step that starts while a fix runs, and each step that runs again after a fix. | External launch text | — | — | Agreed checks [v-change] [v-fix]. |
| `D-FIX.L341.S6` — Legion's answer to the version names each step that runs or waits (R16), so it names the fix and the step at the same time. | External response payload | — | — | Agreed checks [v-change] [v-fix]. |
| `D-FIX.L347.OUTCOME1` — After the fix ended, it starts no step at X. (review With approval, while the fix runs, fix With new commits) | canAcquire / afterFixOutcome | onlyAllowedStarts | fix-step-order, fix-drained | An ended fix blocks new acquisition until settlement. |
| `D-FIX.L347.OUTCOME2` — When no step runs, the steps after the fix run again at the new head. (review With approval, while the fix runs, fix With new commits) | canAfterFix / afterFixOutcome / enter | onlyAllowedStarts | fix-drained | The pushed fix contributes its successor position. |
| `D-FIX.L347.RETURNS` — Returns: 1 | afterFixOutcome / countReturns | returnAccounting | return-counts | A pushed-fix return counts once. |
| `D-FIX.L348.OUTCOME1` — The review keeps its pass, and the steps after it go on at X. (review With approval, while the fix runs, fix With no commit) | afterFixOutcome / settle | onlyAllowedStarts | fix-drained | No push or failed report leaves the ordinary pass in place. |
| `D-FIX.L348.RETURNS` — Returns: 0 | afterFixOutcome / countReturns | returnAccounting | return-counts | No returned task is counted. |
| `D-FIX.L349.OUTCOME1` — The fix got the report. (review With changes, while the fix runs, fix With new commits) | settleGroup / Fix.gotRep / Fix.reviews / Rep.toFix | onlyAllowedStarts, returnAccounting | fix-drained, deferred-review | The open fix retains the failed report and its causal review record. |
| `D-FIX.L349.OUTCOME2` — The steps after the fix run again at the new head. (review With changes, while the fix runs, fix With new commits) | afterFixOutcome / enter / rework | onlyAllowedStarts, returnAccounting | fix-drained, return-shares-rework, deferred-review | Pushed fix and handled report share one return and one causal review round. |
| `D-FIX.L349.RETURNS` — Returns: 1 | afterFixOutcome / countReturns / Fix.reviews | returnAccounting | return-counts, deferred-review | The shared return counts once and discharges its retained review record. |
| `D-FIX.L350.OUTCOME1` — The fix got the report. (review With changes, while the fix runs, fix With no commit) | settleGroup / Fix.gotRep / Fix.reviews | onlyAllowedStarts, returnAccounting | fix-drained, deferred-review | The failed report and causal review record reach the open fix. |
| `D-FIX.L350.OUTCOME2` — The steps after the fix run again at X. (review With changes, while the fix runs, fix With no commit) | afterFixOutcome / enter | onlyAllowedStarts, returnAccounting | fix-drained, deferred-review | gotRep selects the fix's successor without a push and discharges the retained review round. |
| `D-FIX.L350.RETURNS` — Returns: 1 | afterFixOutcome / countReturns / Fix.reviews | returnAccounting | return-counts, deferred-review | The handled-report return and its deferred review round count once. |
| `D-FIX.L351.OUTCOME1` — It starts no step at X. (review With approval, after the fix ended, fix With new commits) | canAcquire / fix.st | onlyAllowedStarts | fix-step-order | No new step starts while the ended fix waits for settlement. |
| `D-FIX.L351.OUTCOME2` — When the review ended, the steps after the fix run again at the new head. (review With approval, after the fix ended, fix With new commits) | canAfterFix / afterFixOutcome | onlyAllowedStarts | fix-drained | Active review drains before the pushed-fix return. |
| `D-FIX.L351.RETURNS` — Returns: 1 | afterFixOutcome / countReturns | returnAccounting | return-counts | One pushed-fix return is counted. |
| `D-FIX.L352.OUTCOME1` — The task returns to the implementation step with the report, at the new head (R7). (review With changes, after the fix ended, fix With new commits) | afterFixOutcome / localReturn / earliest | onlyAllowedStarts, returnAccounting | return-destination, fix-failure | Unhandled failed reports contribute their earlier destination. |
| `D-FIX.L352.RETURNS` — Returns: 1 | afterFixOutcome / countReturns | returnAccounting | return-counts | The combined return is counted once. |
| `D-FIX.L353.OUTCOME1` — When the review ended, the steps after it go on at X, as R7 says. (review With approval, after the fix ended, fix With no commit) | afterFixOutcome / settle | onlyAllowedStarts | fix-drained | No fix return replaces the review's ordinary pass. |
| `D-FIX.L353.RETURNS` — Returns: 0 | afterFixOutcome / countReturns | returnAccounting | return-counts | The third outcome returns no task. |
| `D-FIX.L354.OUTCOME1` — The task returns to the implementation step with the report, at X (R7). (review With changes, after the fix ended, fix With no commit) | afterFixOutcome / localReturn / enter | onlyAllowedStarts, returnAccounting | return-destination, fix-failure | An unhandled failed report returns without requiring new commits. |
| `D-FIX.L354.RETURNS` — Returns: 1 | afterFixOutcome / countReturns | returnAccounting | return-counts | The first outcome counts one return. |
| `D-FIX.L356.S1` — A task that goes on at X is done only when each check that a CI job runs passes at X (R7). | checksOf / currentCi / finishChecks | completionOnFixtures | current-ci | Every independent CI check must pass at the current modeled head. |
| `D-FIX.L356.S2` — Where the agent of the implementation step does a step of another task, the fix waits until that step ended (R6). | canRunFix / freeExcept | oneStepPerAgent | agent-free | A waiting fix occupies no active session until free. |
| `D-FIX.L356.S3` — Where the review ended in that time, the fix starts with the review's report if it requested changes, and with none if it passed. | settleGroup / Fix.gotRep / runFix | onlyAllowedStarts | fix-drained | Reports can reach a waiting fix before it acquires its agent. |
| `D-FIX.L356.S4` — The first four rows then apply, as if the review ended while the fix ran. | afterFixOutcome / countReturns | onlyAllowedStarts, returnAccounting | fix-drained, return-counts | Wait/run timing shares the same settlement helper. |
| `D-FIX.L356.S5` — R14 refuses a plan in which one agent does the implementation step and the review of a task. | planRefusals / assigned / proposedAgent | noOwnPass | refuse-attester-keyed | Keyed-author refusal is redundant with fresh substitution. The catalog retains its why. |
| `D-RETRO.L360.S1` — The agent of the task's last implementation step does the retro, in its session, as the implementer does today. | lastDone / expectedRetroAgent / retroAgent | oneRetroPerMerge | retro-agent | The current replacement session, not a lost historical session, does the retro. |
| `D-RETRO.L360.S2` — The retro starts with the merger, the first time that the last step of the task passed, and it runs beside the merge (R13). | lastDone / retros / retroRunning | oneRetroPerMerge | merge-retro, v2-retro-once | Start-time ordering retains the cataloged merger-at-attested monitor limit. |
| `D-RETRO.L360.S3` — A later pass of the last step, after GitHub refused the merge, starts the merger alone. | lastDone / retros | oneRetroPerMerge | v2-retro-once | The existing retro is not restarted. |
| `D-RETRO.L360.S4` — Where the task has no implementation step, the owner of the task does it. | expectedRetroAgent / authority / lastDone | oneRetroPerMerge | retro-agent | The helper selects current task authority when lastOf is -1. |
| `D-RETRO.L361.S1` — The retro writes what it learned, as today, and it rates the plan (R17). | External retro text/record | — | — | Agreed check [v-records]. |
| `D-RETRO.L362.S1` — Legion merges as today: its merger merges the pull request at the commit that it read, under GitHub's rules. | doMerge / head / mainSet | mergeOrder | merge-needs | Actual GitHub rules and API operation use [v-merge]. |
| `D-RETRO.L362.S2` — A review step of a task that merges posts its review on that pull request, as the reviewer does today. | External GitHub review | — | — | Agreed check [v-merge]. |
| `D-RETRO.L362.S3` — After the merge, the production check goes to the agent of the last step of the task with the role that the project's setting names. | doMerge / graph.production | verificationLifecycle | production-look | The look is modeled. Actual production-agent selection uses [v-production]. |
| `D-RETRO.L362.S4` — Where the task has no such step, or that agent made a commit of the change, Legion starts a fresh agent of that role. | External production-agent launch | — | — | Agreed check [v-production]. This is not retro-agent selection. |
| `D-SUB.L399.S1` — A sub-owner is an agent with the prompt of its declared role. | External role prompt | — | — | Agreed check [v-nested]. |
| `D-SUB.L399.S2` — It manages the canonical child workflow in its assigned execution environment. | childIssue / authority / doSubReport | identity, childWaitsAndReadiness | subworkflow-selected | Actual environment/prompt uses [v-nested] [v-unplanned-takeover]. |
| `D-SUB.L400.S1` — Legion tells a sub-owner when one of its parts stops. | stopOne / notices / task parent | No exact recipient monitor | — | The abstract task notice identifies the stopped part. Actual sub-owner delivery uses [v-nested]. |
| `D-SUB.L400.S2` — A sub-owner sends a question to the owner above it. | External question routing | — | — | Agreed check [v-nested]. |
| `D-SUB.L400.S3` — Only the owner of the issue asks a person. | External question authorization | — | — | Agreed check [v-nested]. |
| `D-SUB.L401.S1` — When the parts of a task do not join, Legion refuses the sub-owner's report and tells it why. | External conflicting Git join | — | — | Agreed check [v-nested]. Commit sets do not represent conflicts. |
| `D-SUB.L401.S2` — The sub-owner adds a part that needs those parts, and the first step of that part repairs the join. | resetTarget / nextPart / refusedAdds | completionOnFixtures | add-wait-cycle | Reserved repair-part activation is modeled. Actual conflict repair uses [v-nested]. |


## Source findings and abstraction limits

Source-backed mappings and measured checks have separate scopes.
No completed whole-model result is recorded for this 34-property candidate.
The older owner-repair measurement contains the pre-v40 Completion counterexample below; it is not an external-mechanism gap.

### Owner-repair fixture Completion finding

F-INTERRUPTION-DEFECT is the measured candidate `noticedChildDefectLacksMatchingOwnerProposalCandidateTest`.
Its source is the owner-repair patch `b285bf01668b6c09a15e555762cc80b5c18671d233982e4d4dfcb6f5ba50948c` on base `a7a81c02addeb042a6d803eae70cff86d9095661`.
The scratch test imports the unchanged `composition-interruption-defect` fixture with no planted fault.
Quint 0.35.0 ran `quint test --seed=0x6542 --max-samples=1 --verbosity=3 scratch_owner_repair_other_cause_test.qnt`.
It exited 0 with `1 passing (3801ms)` because the test expects `not(completion)`, not because the model held Completion.
Its retained `test_noticedChildDefectLacksMatchingOwnerProposalCandidateTest_0.itf.json` has 46 states.

The fixture uses one role defect, one later version and at most one extra original task slot.
Its other `noBounds` failure, cleanup, merge-refusal and stop counts are zero. `reviewCap` is 3 and `hookEvery` is 5.
The one prepared version belongs to owner 9 and selects original repair task 8 in issue 3, with independent implementation/review steps.
It is not a universal repair input for every possible defect in that bounded fixture.

The recorded path closes parent issue 0 and interrupts tasks 0 and 1 in child issue 1 and task 5 in issue 3.
The single role defect names task 0's current run in issue 1, whose managing owner is 7, and that owner is told.
`ownerRepairReady` correctly refuses owner 9's issue-3 repair for owner 7's issue-1 cause.
Issue 1 has no actual merge, so `canNextChange(1)` is false.
No substantive workflow move remains. `completion` is false, `noSilentStuck` is true and the transition violation set is empty.
`closedOrInterrupted` exempts the interrupted execution's phase, writes and CI through `closeEligible`, but still counts this waiting role defect.

The scope question was recorded at dispatch://INFRA-6542/comment/59f4b1ec-385d-4f4b-86fc-1cc88954fb53 and dispatch://INFRA-6542/comment/5dc782df-286c-4efe-96e3-77e0acee68d1.
Spec v40 and Verification v36 settle it under the root's approval dispatch://INFRA-6542/comment/a7df72c2-b874-4860-ba64-ece0de11bd63: the exact interrupted execution's role defect belongs to that unit for Completion alone.
The historical run and its `not(completion)` result remain unchanged; current source instead expects Completion on this case and adds an independent Defect notice oracle.
This approval is no post-change model pass; the new candidate still needs build-Job proof.
This fixture finding is not proof that the workflow lacks a permitted recovery.
The evidence is dispatch://INFRA-6542/artifact/plan-workflow-owner-repair-measurement-tar-gz@v1, SHA-256 `fa500b4e467086d508278e892168282d278696ca07a278a128c4a5a4dabeecac`.
The archive retains the full logs, invocation records, ITF traces and candidate/control sources.

### Readiness-monitor finding and source correction

The retained 31-state `done-target-refused` hold trace from build Job `infra6542-w4-fxe6c57d` first records `childWaitsAndReadiness` at state 30.
The action is `subReport(3)`, with R1's fused CI pass, after task 3 already consumed task 0/run 0 and that run became Done.
A later continuation is not a new input of that already bound execution.
The former monitor incorrectly blocked every later progress boundary and demanded continuation Done rather than its work milestone.
The correction audits new Wait-to-Run consumption, including a sub-owner start whose position stays -1, and uses the declared need/work milestone.
`consumedDoneInputDoesNotWaitForLaterParentContinuationTest` replays the source acts with the three R1 CI arrivals expanded into explicit legal CI reports by the existing unreduced helpers.
`pendingContinuationStillBlocksNewSubworkflowStartTest`, `readyContinuationNeedNotMergeBeforeForeignConsumerStartsTest` and `consumerStartsBeforeChildMilestoneFaultTest` guard the other boundary cases.
The last test actually starts consumer 2 before child view 0 is ready under the reused `start-needs` fault and requires `onlyAllowedStarts`, `childWaitsAndReadiness` and `startOrder` to break.
All existing dynamic-default, worker-preservation and legacy-wait controls remain unchanged and must still break their named property.
These are source/expected outcomes, not local passing checks.

### Drained fix-failure Completion finding

The own-setup diagnostic Job `j30` held setup `fix-failure` alone at `a558b2f5`, with no planted fault, and TLC broke `completion` at depth 18 after 171 s.
The setup is the default plan's one task (planner, implementer, tester and reviewer joined, the owner's acceptance) with `k` 1 and one CI failure of check 0.
Its 18-state trace has these 17 acts: task 0 starts, the planner and the implementer each report and settle, the implementer writing commit 11; check 0 fails at head 11; a fix starts and runs; the tester passes at 11; the fix fails, pushes commit 12 and names no step; `afterFix` drains it, because the reviewer has not reported; the reviewer passes, reading 11; check 0 passes at 11 and 12.
No act was then enabled and no one was told.
`settle` needed both reports at the task's head, 11 and 12 (`default-common-head` in `acceptableSettlement`), and `confirm` needs no fix, while the drained fix waited for a settle to clear it.
The settle of the drained fix would also have returned the task to the step after the fix, where `afterFix` stops it when the group reported first.

The model now reads R7a's first way "as R7 says": a failed fix that names no step leaves no earlier step to return to, with or without new commits, so the task stops with its owner told once no other step runs, in both orders (`fixStops`).
That reading is the root architect's (dispatch://INFRA-3570/comment/e5739f1d-7666-436b-9812-5787bff6287f).
A drained fix that pushed, took a report, holds a step or failed is exempt from `default-common-head`, since its settle returns or stops the task and starts no next group; any other drained settle goes on to the next group and still needs every report at the task's head (`drainedFixGoingOnNeedsCommonHeadTest`).
`failedPushedFixDrainedStopsTest` in `v44_test.qnt` replays the 17 acts and ends in that stop, `failedPushedFixAfterGroupStopsTest` holds the order where the group reports first, and `failedFixNoCommitDrainedStopsTest` the drained fix with no new commit.
The first breaks `completion` on the model before the change.
The report and the decisions are dispatch://INFRA-6542/comment/0b906cba-fa3c-4a29-acee-a9dafeee61ba, dispatch://INFRA-6542/comment/9a891b65-4205-4065-86ee-6cd1ea6bb6a6 and dispatch://INFRA-6542/comment/f97f0100-140f-4a27-b128-a7a077b5ec23.
The family module binds no CI failure, so no family state holds a fix; only setups with a CI failure reach this path.



### Historical manual-parent-close finding

F-MANUAL-PARENT-CLOSE concerns R16's and R22's personal-close exception, R28's work/completion distinction, and the issue's Completion guarantee.
A person closes parent issue 0 while its child workflow still runs.
Consumer task 2 of parent issue 0 then cannot start.
The child finishes its steps, but its implementation commit never reaches the containing merge.
The child's automatic close remains blocked. No substantive work or notice remains.
The transition violation set is empty, but the completion state predicates fail.
Issue spec v38's R5 retains this as the trace before external interruption.
The implementation now diagnoses and notices that interruption and contains an R16 integration-recovery scenario. Its targeted evidence is distinct from a full hold.

The archived logs retain the same 16-state child-readiness case in three 31-property fixed-seed holds:

- `plan_workflow.qnt`, seed `0x6542`, 2,000 samples, 30 steps.
- `sim_deep.qnt`, seed `0x6542`, 2,000 samples, 60 steps.
- `fixture_composition_readiness_approved.qnt`, seed `0x6542`, 2,000 samples, 30 steps.

The proof archive identified above retains their logs and `*-hold-0x6542.itf.json` traces under `integrated/runner/traces/`.
The wrapper identifies a modified working copy at base `49b333fe0da6bbe29399f06c3b226b97b938b370`, not a clean result at that commit.
The question is dispatch://INFRA-6542/comment/bfa5c156-fda7-49dc-9cdb-f0490f342d7d.
The architect's reply is dispatch://INFRA-6542/comment/c3aec705-ade5-4664-8a78-7fd85b0c18d8.
The approved interruption scope is recorded in dispatch://INFRA-6542/comment/020a6d3b-c63d-4885-9456-ec87d459d24e and issue spec v38.
The earlier Work question remains recorded at dispatch://INFRA-6542/comment/d59f0b99-fad0-4645-97df-35523c051ed1.
The source archive predates that correction. It establishes no result for the later interruption or owner-repair source.
No final-head hold or complete-domain pass is established by those earlier records.

These line ranges identify the earlier v44 archive, not the current source's symbol positions.
Relevant source is `manualClose` at workflow.qnt:2574–2585, `canClose` at 2768–2791, and `moveOpen`/`enabledWork` at 2907–2921.
`NON_PROGRESS` excludes personal close and retro completion from substantive progress.
`completion` and `noSilentStuck` remain the state predicates at workflow.qnt:3753–3754.

### Corrected earlier source findings

The old D-LOOK-REOPEN, D-REQUEST-ROUTING and D-UNMERGED-RESTART omissions are no longer current findings.
`checkEvidence` and `endedProductionLooks` reopen scoped no-observation looks, with the production-reopen control.
`Request`, `requestParent` and `requestBroken` represent active-tree/label routing, with request-routing and request-classification controls.
`ordinaryRun`, `runRecord` and `runBoundary` preserve original identities and retired executions for closed-unmerged requests.
These are source mappings and deterministic regression paths, not a generic hold verdict.

### Explicit abstraction contracts

- `Plan` is the owner's selected executable input.
  Document retrieval, exact version identifiers, block syntax and role prompts use the named external checks.
- `checkEvidence` consumes Dispatch's authoritative state for the required actual issue/check/head or containing merge.
  The model does not recompute subject validity.
  [v-checks-scope], [v-workflow-identity] and [v-work-disposition] check the concrete mechanism.
- Direct owner actions denote current authorized owner input.
  Delayed management commands and proposals instead carry explicit actor/fence data.
  `commandAllowed`, `versionRefusals` and `managementBroken` reject old authority.
- Reports retain the target execution in `Rep.runs` and the reporter/target run IDs in `Pass`.
  Done bindings remain immutable. An unfinished retired dependency follows its replacement.
  Late evidence names its original run and does not reset a later execution.
  Stored token transport uses [v-workflow-identity], [v-workflow-handover] and [v-workflow-upgrade].
- `sameExecution` preserves represented non-graph execution state, apart from the bookkeeping measure.
  Stored branches, workspaces, questions and human metadata are external projections.
  Their concrete preservation uses [v-workflow-handover] and [v-workflow-upgrade].
- A disposition transfer changes the original task binding under its source owner's selection authority.
  It does not transfer the destination workflow's management reservation.
  Whole-workflow takeover is a separate fenced operation.
- A completed production look takes no second verdict.
  A no-observation look accepts no further outcome until a same-issue check pass/fail reopens it.
  A failed look may recover with a pass. Authoritative check failures after close notify the controller without reopening.

### Monitor and fault limits

The catalog retains reasons for genuinely missing monitors and redundant rules.
They include repeated CI notice, defect-report phase, readonly cleanup replay, merger start time and replay-ended notice.
The last-group-read monitor gap is closed by `lastStepPass`; a counterexample from dropping only `last-at-head` remains unestablished because stale-step guards also protect completion.
The old reasons for rerun-failure-goes-on and return-waits-fix are false for the corrected monitor: both break returnAccounting.
Their existing dropped-rule runs retain exact `viol == Set("returnAccounting")`.
The catalog/module migration moved both runs to `faults_v44_test.qnt` without changing their behavior and added explicit `not(returnAccounting)` assertions.
Both passed in the measured local 69-case fault run. This is not a final PR-head result.
`returnAccounting` also audits deferred causal review reports independently of the outcome helpers.
`verificationLifecycle` audits actual merge subjects, look creation/reopening, requests and per-issue closure.
The `close-production` fault removes only the production-pass conjunct of `canClose` and breaks `closeOnlyWhenDone`.
Pending-check notices, post-close retro recipients and refusal completeness have behavior controls but no independent properties.
Response reason strings, reminders, withdrawal and no-merge continuation outcomes still lack dedicated faults for every case.
Fixed-action assertions are not substitutes for independent monitors or exhaustive reachability.

### External proof

External rows name agreed checks, not completed results.
The check table below also names existing concrete source tests where available.
Partial existing tests do not establish the full approved procedure.
No unmerged driver or planned script is presented as code on main.
The canonical real-process driver belongs to dispatch://INFRA-4117 and is not yet on main.
There is no ordering dependency on that implementation or its results.
The interpretation is dispatch://INFRA-6542/comment/21201025-a25f-4e25-9172-ed30c5b265fa.

## Gaps of the plan form that the corpus writers reported

The original three findings and their sources remain below without erasing the original counts or plans.
They came from dispatch://INFRA-6542/artifact/plan-corpus-md at version 1 and dispatch://INFRA-6542/comment/f0d54734-4d92-4735-be87-79cc5cde75c5.
The follow-up source is dispatch://INFRA-3570/comment/77feb3f5-43f0-4957-a786-f394146b6cf6.

- **A task's repository.** The original inputs for INFRA-479 normal, INFRA-57 normal, INFRA-1042 normal and INFRA-3193 normal use task text to identify repositories.
  Their committed TaskDef values still supply one main.
  V44's explicit `Composition.issues.repository`, `receiveHead` and `graph.revisions` can represent qualified external revisions without joining unrelated histories.
  This does not retroactively enrich those corpus inputs.
  Actual repository resolution and Git operations are [v-parent-child-needs].
- **A wait on another issue.** INFRA-1042 normal's INFRA-635 dependency and INFRA-3348 speed's INFRA-3231 dependency keep their original corpus encoding.
  `blocked_by`, stacked branches, owner acceptance and later reserved-part addition remain historical input choices.
  V44 can now represent selected executable original tasks across one parent/descendant/sibling composition through WorkRef, selected-version resolution and complete event-cycle refusal.
  The old “no task can need another issue” statement is no longer a current model limitation.
  An unsupported independent-group relationship is explicitly refused, not copied or ignored.
  Actual references and cross-repository revisions are [v-parent-child-needs].
- **A check naming each merge branch.** INFRA-4681 normal and speed retain their unchanged plan inputs and original Verification precondition.
  Independent CI identities and step verdicts still do not compute Dispatch's per-branch result comparison.
  Agreed root/child checks survive task/view removal. Dispatch supplies their actual head/merge validity.
  The external branch/due-head mechanism is [v-checks-scope].

## Results

Whole-runtime results for the final approved candidate remain pending.
An earlier local run recorded 42 positive v44 scenarios and 31 fault controls passing.
Its evidence is dispatch://INFRA-6542/artifact/plan-workflow-v44-basic-parent-proof-tar-gz.
Those counts apply only to that artifact's source, not later source changes, a final head, samplers, witnesses or TLC.

The earlier v44 archive identified above records these local observations, not results for the current source or a pushed head:

| Check or method | Earlier local result |
| --- | --- |
| Main/generated facades | 19 typecheck commands exited 0. |
| Six unfiltered test modules | workflow 116, smoke faults 97, deep faults 46, corpus shape 1, v44 scenarios 116 and v44 faults 67 passed. |
| TypeScript and Biome | Both passed in the recorded local checks. |
| Generator tests | Initially 61 passed and 2 failed because helpers appeared between runs. A rerun after moving the same 60 helper lines before the first run recorded 63 passed and 0 failed. |
| Twelve original fixture holds | Eleven passed. composition-readiness found F-MANUAL-PARENT-CLOSE. |
| Whole fast and deep-simulator holds | Both failed on the same 16-state child-readiness case. |
| Forty independent witnesses and exhaustive v44 TLC | No completed result is recorded in this evidence. |
| Two existing returnAccounting controls | Both passed after moving to `faults_v44_test.qnt` in the later local 69-case catalog-migration run described below. |

The proof archive's `integrated/results.json` records the exact commands and logs.
It records the initial generator failure. The later helper-placement rerun recorded 63 passed and 0 failed.
These earlier observations do not establish a result for the current source or hosted timing limits.
The clause tables retain all 812 inventory IDs and 169 supplemental IDs exactly once.
Final-head runtime checks and hosted-runner measurements remain pending.
Historical v40/variant results below retain their own source identities and do not fill those fields.

| Evidence scope | Recorded observation |
| --- | --- |
| Earlier v44 source archive | Source-backed mapping plus the retained pre-interruption manual-parent-close counterexample. |
| Earlier local run | 42 positive scenarios and 31 fault controls passed for the linked artifact's source. |
| Earlier fast ordinary/fixture samplers and forty witness calls | The earlier sampler failures are explicit above. No final-head or complete witness result is claimed. |
| Earlier deep setups/family/shards/corpus/simulator | The earlier deep simulator has the 16-state counterexample. No current exhaustive result or generic hold is established. |
| Earlier CI configuration | 80 fast and 22 deep declarations, with eight fast jobs, before the interruption CI additions. These are not new-source timings. |
| #6306's CI configuration | 95 fast and 596 deep declarations, five fast jobs, twenty fixture legs and 43 witness calls in eleven legs. No completed full-batch result is recorded. |
| Current configuration | 95 fast Bazel targets and one deep target, the deep simulator, whose local results are under [Times](#times); the other 595 deep parts are no target ([The deep run's parts](#the-deep-runs-parts)). No completed full-batch deep result is recorded. |

### Local catalog-migration observations

The local run `infra6542-catalog-verify.TLT9Qq` records the completed two-control migration.
Its logs identify modified files at base `49b333fe0da6bbe29399f06c3b226b97b938b370`, not a clean result at that commit.
These observations are separate from the source archive's earlier 116 workflow and 67 fault cases.

| Check | Retained log | Local result |
| --- | --- | --- |
| Generator tests | `gen-test.log` | 63 passed, 0 failed. |
| TypeScript | `tsc.log` | Passed. |
| Biome | `biome.log` | Passed. Checked 12 files with no fixes. |
| `quint typecheck plan_workflow.qnt`, `faults_v44_test.qnt`, `workflow_test.qnt`, `examples.qnt` | Matching `tc-<module>.qnt.log` files | All four exited 0. |
| `quint test --seed=0x6542 --max-samples=1 workflow_test.qnt` | `test-workflow_test.qnt.log` | 114 passed, exit 0. |
| `quint test --seed=0x6542 --max-samples=1 faults_v44_test.qnt` | `test-faults_v44_test.qnt.log` | 69 passed, exit 0, including both moved controls. |

The moved controls retain exact `viol == Set("returnAccounting")` and explicit `not(returnAccounting)` assertions.
This local run does not establish final PR-head results, whole-model holds, witness reachability or hosted timing limits.

### Targeted owner-repair measurements

These build-Job observations use the owner-repair source and measurement archive named under F-INTERRUPTION-DEFECT.
They are not an unfiltered test-suite result, a final-head hold or a hosted timing measurement.
All used Quint 0.35.0, seed `0x6542` and one sample.

| Targeted command | Recorded result |
| --- | --- |
| `quint test --seed=0x6542 --max-samples=1 --verbosity=3 --match='requiredOwnerRepairWaitsForItsNoticedCauseTest\|noticedOwnerAddsOriginalRepairWithoutResumingInterruptedTaskTest' v44_test.qnt` | Exit 0. `2 passing (7465ms)`. The guard retains the required version until its noticed cause. The repair task then merges only its own work. |
| `quint test --seed=0x6542 --max-samples=1 --verbosity=3 --match=noticedDefectWithoutOwnerRepairFaultTest faults_v44_test.qnt` | Exit 0. `1 passing (4245ms)`. Removing the owner act exposes the intended Completion break. |
| `quint test --seed=0x6542 --max-samples=1 scratch_owner_repair_control_test.qnt` | Exit 1, `1 failed`, QNT508 at `not(restored::completion)`, as required for the restored-act negative control. |
| `quint test --seed=0x6542 --max-samples=1 --verbosity=3 --match=unaffectedDefectBesideInterruptedTaskRemainsACompletionFindingTest v44_test.qnt` | Exit 0. `1 passing (3739ms)`. This remains the separate restricted diagnostic with versions disabled. |
| `quint test --seed=0x6542 --max-samples=1 --verbosity=3 scratch_owner_repair_other_cause_test.qnt` | Exit 0. `1 passing (3801ms)`. Its 46-state trace expects and reaches the remaining Completion counterexample. |

The full batch, compiler-option proof and final-head verification have no completed result recorded.


### Remaining measurements

Final-head measurements of the approved model remain pending.
A pending measurement is neither a pass nor a negative result.
Historical tables retain their measured sources and do not supply these results.

| Current run or evidence | Remaining measurement |
| --- | --- |
| 95 fast targets, with fifteen generated fixture facades in 32 fixture targets | Hosted checker times on a CI runner; the local times are under [Times](#times). Every ordinary hold must check all 34 properties. F-INTERRUPTION-DEFECT remains pre-v40 measured evidence. |
| Deep setups and family | Final-head 34-property grouped holds, states, elapsed times and measured limits. No standalone approved-text expected loss. |
| Configured 512 family shards | Measure at the final v50 candidate; a shard part that passes four hours splits the family further. Keep every plan; no new cutoff or successful result is claimed. |
| Three standalone corpus parts | Final-head grouped 34-property results, states, elapsed times and measured limits. |
| Other ten corpus plans | New approved-source sizing and samples. Historical bounds establish no new cutoff. |
| sim_deep.qnt | Final-head grouped 34-property sampled hold, trace on failure, elapsed time and limit; no TLC expected-loss fallback. |
| Approved p6031 and removed-rule controls | Final-head approved result and both specified controls. The replay control must strand the tester outside its group with the issue open. |

The final approved-text evidence must name its measured commit and actual trace before `c-candidates` can pass.
The provisional pilot is not that evidence.

## Approved external verification checks

These are approved procedures, not run results.
The original citations identify dispatch://INFRA-3570/artifact/verification-md at version 35. R32 and R33 name their owning-child checks separately below.
The root-v49 forward-merge rule cites root Verification v38's `v-merge` as [v49-merge]. The original rows keep their v35 [v-merge] citations.
The quoted procedure lead-in preserves the check identity. Read the full check for its cases and negative control.
A row above that marks an omitted case does not claim that this approved procedure proves that case.

The following concrete tests were identified in main's source.
They are source references, not run results.
Each row states where its coverage is narrower than the approved check.

| Agreed check | Existing concrete test | Scope limit |
| --- | --- | --- |
| [v-change] | `packages/daemon/internal/daemon/running_task_text_test.go::TestALaterVersionChangesTheTextOfARunningTaskForEveryLaterStart` | Direct text-only update case. No immediate worker message, new text at later starts. Separate from v35's steps-change refusal. |
| [v-return] | `packages/daemon/internal/workflow/steps_return_test.go::TestAFailedStepReturnsAndNoCountStopsATask` and `packages/daemon/internal/daemon/hook_prompt_test.go::TestAHookPromptReachesItsRolesOwnTopicAndEndsTheRow` | Third-review notice, fifth-return hooks and role-topic delivery. Not the full four-task approved procedure. |
| [v-steps], [v-own-role] | `packages/daemon/internal/daemon/deployment_role_launch_test.go::TestADeploymentRoleLaunchesWithItsPromptAndModel` | Deployment-defined checker prompt/model, not an owner-defined role block. |
| [v-own-pod] | `packages/daemon/internal/prompts/common_part_test.go::TestEveryRoleComposesItsKindsCommonPart` | Common-part marker inclusion only. No real-agent or production session observation. |
| [v-review-range] | `packages/daemon/internal/workflow/review_range_plan_test.go::TestAReviewStepOfAnOwnersPlanIsToldTheCommitTheReviewBeforeItRead` | Previous-review head supplied to the next review, with deletion control. |
| [v-merge] | `packages/daemon/internal/workflow/retro_beside_merge_test.go::TestSignOffStartsTheMergerAndTheRetro`, `TestTheLastStepWithNoAcceptanceStartsTheMergerAndTheRetro`, `TestTheRetroBesideTheMergeStartsTheLastImplementationAgentOnItsOwnClaim` | Retro identity/concurrency cases, not the whole real-Git multiple-merge procedure. |
| [v-production] | `packages/daemon/internal/daemon/plan_production_check_test.go::TestAProductionCheckFollowsAPlan` | Reused/fresh tester and disabled production setting. No complete author-exclusion or two-merge case. |
| [v-parallel], [v-attest] | `packages/daemon/internal/workspace/task_copy_test.go::TestATasksWorkingCopyIsAWorkspaceOfTheIssuesClone` | Real task workspace/branch heads, not the full dependency/attestation workflow. |
| [v-checks-scope] | `packages/envoy/internal/dispatch/api/results_each_head_test.go::TestEachOpenHeadHoldsTheStateOfItsOwnResults`, `results_merged_heads_test.go::TestAMergedHeadStaysABasisWhileAPullRequestIsOpen`, `TestTheNewestMergedHeadIsASubjectWhereNoPullRequestIsOpen` | Open-head and merged-subject separation, not all branch-selection/due-state cases. |
| [v-done] | `packages/daemon/internal/daemon/done_by_checks_test.go::TestAnIssueClosesWhenTheChecksOfItsGoalPass` | Concrete root v-done consumer test, including post-close controller notice. |
| [v-in-flight], [v-workflow-upgrade] | `packages/daemon/internal/daemon/plan_in_flight_test.go::TestAnIssueThatRanBeforeTheReleaseGoesOn`, `plan_any_order_test.go::TestAnIssueOfTheReleaseBeforeGoesOn` | SQL/migration fixtures, not the required genuine pinned-writer canonical-upgrade fixture. |
| [v-workflow-views] | `packages/dispatch/e2e/steps.e2e.ts` — `the Steps tab lists each run of an issue’s steps, a running run as running`; `packages/dispatch/e2e/plan-tab.stub.e2e.ts` | Existing step/browser and recorded Plan-tab cases, not daemon-driven canonical parent/child identity. |
| [v-partial-work-claim] | `packages/daemon/internal/api/plan_test.go::TestRegisterPlanTakesAPlanAndRefusesWithReasons`, `TestAPlanOfAnEarlierOwnerIsNotTaken` | Ordinary plan authority only, not source-approval/access or competing-subset cases. |

No existing main implementation of the canonical real-process driver is claimed.
Its agreed identity, dependency, unplanned-work, handover, subset, upgrade, view, unbound-child and disposition checks remain the named [v-workflow-identity] through [v-work-disposition] procedures below.
dispatch://INFRA-4117 owns that implementation.
The model does not wait for that implementation or its results.

| Check | Exact procedure lead-in |
| --- | --- |
| [v-steps] | “The whole-daemon test that the plan writes: a real PostgreSQL and a real NATS server, with a fake runtime in place of agents.” |
| [v-return] | “A test of the daemon's engine with four tasks.” |
| [v-fix] | “A test of the daemon's engine with the fake runtime and fake check.state_changed events.” |
| [v-fix-end] | “A whole-daemon test with the fake runtime, a fake GitHub and a real Dispatch.” |
| [v-fix-judge] | “Runs of real agents, as the part Runs of real agents says, on real cases.” |
| [v-refusal] | “A table test of the plan validator.” |
| [v-agents] | “A whole-daemon test with the fake runtime.” |
| [v-own-role] | “A whole-daemon test with the fake runtime.” |
| [v-parallel] | “A whole-daemon test with the fake runtime and a real git repository, under the Kubernetes runtime's fake.” |
| [v-merge] | “A whole-daemon test with the fake runtime, a real git repository and a fake GitHub.” |
| [v-production] | “A whole-daemon test with the fake runtime and a fake GitHub.” |
| [v-own-pod] | “A test of the daemon's composer first plants a marker in the two prompt parts that hold the line, go/architect-common.md and go/worker-common.md.” |
| [v-own-pod-read] | “In production, the task text of one real issue of INFRA holds the form on a line of its own.” |
| [v-nested] | “A whole-daemon test with the fake runtime and a real git repository.” |
| [v-review-range] | “A test of the daemon's engine.” |
| [v-guidance] | “A test of the daemon's composer in packages/daemon, with planted text.” |
| [v-guidance-judge] | “Runs of real agents, as the part Runs of real agents says, on real cases.” |
| [v-order-judge] | “Runs of real agents, as the part Runs of real agents says, on real cases.” |
| [v-done] | “The test TestAnIssueClosesWhenTheChecksOfItsGoalPass of packages/daemon/internal/daemon runs at the head.” |
| [v-done-tasks] | “The test TestAFailedCheckOfAnEarlyMergeWaitsWhileAnotherTaskRuns of packages/daemon/internal/workflow runs at the head.” |
| [v-new-work] | “Two tests run at the head, and dispatch://INFRA-5580 builds both.” |
| [v-forward-judge] | “Runs of real agents, as the part Runs of real agents says, on real cases.” |
| [v-forward-count] | “A count from Dispatch's events and from the transcripts of Legion's roles, over the 14 days after the release that holds the texts of dispatch://INFRA-5581.” |
| [v-change] | “A test of the daemon's engine.” |
| [v-in-flight] | “A test that starts the daemon on a store that the release before wrote.” |
| [v-records] | “A whole-daemon test with the fake runtime.” |
| [v-experiment] | “A whole-daemon test with the fake runtime.” |
| [v-attest] | “A whole-daemon test with the fake runtime and a real git repository.” |
| [v-returns-together] | “A test of the daemon's engine with the fake runtime and fake check.state_changed events, on two plans.” |
| [v-together] | “A whole-daemon test with the fake runtime.” |
| [v-own-work] | “Runs of real agents, as the part Runs of real agents says, on real cases.” |
| [v-checks-scope] | “Tests of Dispatch's check results in packages/envoy, on an issue with two pull requests: one on the branch legion/KEY-p1, at head H1, and one on legion/KEY, at head H2.” |
| [v-real] | “In production, the owner of one real issue of INFRA writes a plan with two tasks or more.” |
| [v-workflow-identity] | “Run the driver's identity case.” |
| [v-parent-child-needs] | “Run the driver's dependency case.” |
| [v-unplanned-takeover] | “Run the driver's unplanned-work case.” |
| [v-workflow-handover] | “Run the driver's handover case on a planned workflow that previously ran independently.” |
| [v-partial-work-claim] | “Run the driver's subset case within the initial parent-child composition.” |
| [v-workflow-upgrade] | “Run the driver's upgrade case from a database genuinely written through legion-v26.112.0 at commit 4803fa099a4d9cf439f8814daa4d8f76bdf4ff65.” |
| [v-workflow-production] | “On the deployed release, record one real approved-work case for each distinct operation: planning an unclaimed issue inside an active workflow, preserving takeover of planned work, and contribution to an original ready subset within the supported parent-child composition.” |
| [v-workflow-views] | “Boot the branch's Dispatch and daemon with the real-process fixture.” |
| [v-child-wait-defaults] | “Run the driver's unbound-child cases.” |
| [v-work-disposition] | “Run the real-process driver's disposition cases.” |

### Target-result input verification

These are the agreed checks of dispatch://INFRA-8642, Verification v2.
That document retains the corresponding root Verification v36 checks.
Its content SHA-256 is `10b565a1496e54cb5bfc47f23bf13663d73f1113d7412490b16afb96b93d607d`.
No existing merged implementation or completed result is asserted.

| Agreed check | Approved proof scope |
| --- | --- |
| [v-ci-target] | Before merge: reporting and selection records compared with a copied real run; eleven derivation cases against a real Dispatch store; daemon failure/fix and CI-owned testing cases; four independent negative controls. |
| [v-ci-target-production] | After the implementing child's last merge: two real production heads compared with their run or selection/base records; a flipped target-status copy must produce a mismatch. |

### Issue-creation permission verification

These are the agreed checks of dispatch://INFRA-4117, Verification v39, which serve R33.
That document copies `v-issue-create-scope` and `v-issue-create-production` from root Verification v37 word for word.
Their results there stand only on that issue's own required heads and deployed subjects; the root repeats both checks at its own subjects.
Its content SHA-256 is `0fbb682f0b99c731ca8f3f7f1bcde35179ad6e794bf5eeb4cb7750e945f41938`.
No merged enforcement, active setting or completed result is asserted.

| Agreed check | Approved proof scope |
| --- | --- |
| [v-issue-create-scope] | Before merge, whole at the complete implementation carrier head: with the setting on, ten creates on both issue APIs across two public projects, from roles, controllers in and outside their own project, a person's sign-in, an `issue-create` agent token, a resumed and a replaced controller and a controller on the issue pods' account; an architect's selection of a plan with a new inline sub-workflow; create 1 again with the setting off; six negative controls. |
| [v-issue-create-production] | After deployment and activation in production: an architect's create probe must be refused, and the controller's first issue after the switch must have the controller's session as its actor; the same probe on a development Dispatch of the release before the scope must read as a fail. |
| [c-issue-create-receiver] | Before merge, at the receiver head and the complete implementation carrier head: boots with the setting unset, off, on and `yes`; three credentials on both issue APIs and an external-reference create; token rows read before and after migration; five negative controls. |
| [c-issue-create-clients] | Before merge, from the first head that lets a real client request or grant the scope, and at the complete implementation carrier head: real sign-in consent; agent-token mint, edit, removal and restoration; Settings saves; refused read-plus-`issue-create` mints; P0, token-mint and read-only limits; old clients with enforcement off; eight negative controls. |
| [c-issue-create-rollout] | After deployment and activation: released commits and applies in the approved order before the enforcement apply; each controller's account and broker entry; unmarked issue-pod entries; deployed owner, phase-worker and controller instructions; child-view selection without either scope before enforcement; the broker production script where a broker program changed; four planted development faults. |

Verification v41 of dispatch://INFRA-4117 holds two additional procedures that serve R33.
Its served content SHA-256 is `ed4d8110fda18018170978a2e0cd351a5ebdf6c523239fd179bebe7a76a91f83`; the scope below is from its v41 text.
No implementation, deployment, active setting or completed result is asserted.

| Agreed check | Approved proof scope |
| --- | --- |
| [c-controller-exchange] | Before merge, at the head that adds the daemon's controller-only exchange setting, at each later head that changes it, and at the complete implementation carrier head: in the repository's kind sandbox, the daemon with the Kubernetes runtime, a real broker and a real Dispatch, in five configurations of `exchange_audience`, `dispatch_token_broker` and the setting; each pod's service account and projected token audiences; the kind, owner, service, session, project, project scope and scopes of the credential that the controller, an issue-pod role and the daemon present, never its value; in configuration (3), the controller's credential after a resume and after a replacement; two configs that the daemon must refuse at load; four negative controls. |
| [c-issue-create-other-writes] | Before merge, at the complete implementation carrier head and before `DISPATCH_ISSUE_CREATE_SCOPE` turns on in any deployment: a real Dispatch and broker with a development database and the setting on; a Legion role's broker credential that holds neither `person` nor `issue-create`; a create on both issue APIs, and a comment and an ask on both API versions of an existing issue; the issue list, comments and asks after each request; two negative controls. |

### Forward-merge verification at root v49

[v49-merge] is the `v-merge` check of root Verification v38, dispatch://INFRA-3570/artifact/verification-md@v38.
Its served approved content SHA-256 is `84e171bb16e4a4401596b1e4bf1ba0d4b8abea1158b332ec192bd1058615a312`.
It serves `b-w-merge`, `b-w-retro-merge` and `b-w-change` of dispatch://INFRA-3570/spec.
The original rows keep their [v-merge] citations of Verification v35; the `V49` rows cite [v49-merge].
No run, pass or merged implementation of it is claimed.

| Agreed check | Approved proof scope |
| --- | --- |
| [v49-merge] | Before merge: a whole-daemon test with the fake runtime, a real git repository and a fake GitHub, in seven runs. Its third run has the fake GitHub refuse one merge, and its fourth run has the fake GitHub require a review. Its fifth run merges a task forward after main moved and the task's last step passed, in four cases: no conflict; a conflict whose resolution leaves the task's own change as it was; a conflict whose resolution changes the behavior of the task's own change and an input of a check of the task that no CI job runs; and no conflict, with a merge commit that also edits a file of the task, so that its tree differs from the clean merge of its parents. Its seventh run has the merger take a needed task's new head while a task waits at its merge. Seven negative controls, each alone; three concern the merge rules above: a review of the merged-forward head asked of the reviewer must fail cases one to three, the edited merge of case four taken as a forward merge must fail case four, and no run again of a stale step at the merge must fail the seventh run. Its text names no parent count or parent order, and it has no case of a commit that merges nothing or of a merge of more than two parents. |


[v-steps]: dispatch://INFRA-3570/artifact/verification-md@v35#b-v-steps
[v-return]: dispatch://INFRA-3570/artifact/verification-md@v35#b-v-return
[v-fix]: dispatch://INFRA-3570/artifact/verification-md@v35#b-v-fix
[v-fix-end]: dispatch://INFRA-3570/artifact/verification-md@v35#b-v-fix-end
[v-fix-judge]: dispatch://INFRA-3570/artifact/verification-md@v35#b-v-fix-judge
[v-refusal]: dispatch://INFRA-3570/artifact/verification-md@v35#b-v-refusal
[v-agents]: dispatch://INFRA-3570/artifact/verification-md@v35#b-v-agents
[v-own-role]: dispatch://INFRA-3570/artifact/verification-md@v35#b-v-own-role
[v-parallel]: dispatch://INFRA-3570/artifact/verification-md@v35#b-v-parallel
[v-merge]: dispatch://INFRA-3570/artifact/verification-md@v35#b-v-merge
[v-production]: dispatch://INFRA-3570/artifact/verification-md@v35#b-v-production
[v-own-pod]: dispatch://INFRA-3570/artifact/verification-md@v35#b-v-own-pod
[v-own-pod-read]: dispatch://INFRA-3570/artifact/verification-md@v35#b-v-own-pod-read
[v-nested]: dispatch://INFRA-3570/artifact/verification-md@v35#b-v-nested
[v-review-range]: dispatch://INFRA-3570/artifact/verification-md@v35#b-v-review-range
[v-guidance]: dispatch://INFRA-3570/artifact/verification-md@v35#b-v-guidance
[v-guidance-judge]: dispatch://INFRA-3570/artifact/verification-md@v35#b-v-guidance-judge
[v-order-judge]: dispatch://INFRA-3570/artifact/verification-md@v35#b-v-order-judge
[v-done]: dispatch://INFRA-3570/artifact/verification-md@v35#b-v-done
[v-done-tasks]: dispatch://INFRA-3570/artifact/verification-md@v35#b-v-done-tasks
[v-new-work]: dispatch://INFRA-3570/artifact/verification-md@v35#b-v-new-work
[v-forward-judge]: dispatch://INFRA-3570/artifact/verification-md@v35#b-v-forward-judge
[v-forward-count]: dispatch://INFRA-3570/artifact/verification-md@v35#b-v-forward-count
[v-change]: dispatch://INFRA-3570/artifact/verification-md@v35#b-v-change
[v-in-flight]: dispatch://INFRA-3570/artifact/verification-md@v35#b-v-in-flight
[v-records]: dispatch://INFRA-3570/artifact/verification-md@v35#b-v-records
[v-experiment]: dispatch://INFRA-3570/artifact/verification-md@v35#b-v-experiment
[v-attest]: dispatch://INFRA-3570/artifact/verification-md@v35#b-v-attest
[v-returns-together]: dispatch://INFRA-3570/artifact/verification-md@v35#b-v-returns-together
[v-together]: dispatch://INFRA-3570/artifact/verification-md@v35#b-v-together
[v-own-work]: dispatch://INFRA-3570/artifact/verification-md@v35#b-v-own-work
[v-checks-scope]: dispatch://INFRA-3570/artifact/verification-md@v35#b-v-checks-scope
[v-real]: dispatch://INFRA-3570/artifact/verification-md@v35#b-v-real
[v-workflow-identity]: dispatch://INFRA-3570/artifact/verification-md@v35#b-v-workflow-identity
[v-parent-child-needs]: dispatch://INFRA-3570/artifact/verification-md@v35#b-v-parent-child-needs
[v-unplanned-takeover]: dispatch://INFRA-3570/artifact/verification-md@v35#b-v-unplanned-takeover
[v-workflow-handover]: dispatch://INFRA-3570/artifact/verification-md@v35#b-v-workflow-handover
[v-partial-work-claim]: dispatch://INFRA-3570/artifact/verification-md@v35#b-v-partial-work-claim
[v-workflow-upgrade]: dispatch://INFRA-3570/artifact/verification-md@v35#b-v-workflow-upgrade
[v-workflow-production]: dispatch://INFRA-3570/artifact/verification-md@v35#b-v-workflow-production
[v-workflow-views]: dispatch://INFRA-3570/artifact/verification-md@v35#b-v-workflow-views
[v-child-wait-defaults]: dispatch://INFRA-3570/artifact/verification-md@v35#b-v-child-wait-defaults
[v-work-disposition]: dispatch://INFRA-3570/artifact/verification-md@v35#b-v-work-disposition
[v-ci-target]: dispatch://INFRA-8642/artifact/verification-md#b-v-ci-target@v2
[v-ci-target-production]: dispatch://INFRA-8642/artifact/verification-md#b-v-ci-target-production@v2
[v-issue-create-scope]: dispatch://INFRA-4117/artifact/verification-md#b-v-issue-create-scope@v39
[v-issue-create-production]: dispatch://INFRA-4117/artifact/verification-md#b-v-issue-create-production@v39
[c-issue-create-receiver]: dispatch://INFRA-4117/artifact/verification-md#b-c-issue-create-receiver@v39
[c-issue-create-clients]: dispatch://INFRA-4117/artifact/verification-md#b-c-issue-create-clients@v39
[c-issue-create-rollout]: dispatch://INFRA-4117/artifact/verification-md#b-c-issue-create-rollout@v39
[c-controller-exchange]: dispatch://INFRA-4117/artifact/verification-md#b-c-controller-exchange@v41
[c-issue-create-other-writes]: dispatch://INFRA-4117/artifact/verification-md#b-c-issue-create-other-writes@v41
[v49-merge]: dispatch://INFRA-3570/artifact/verification-md@v38#b-v-merge
[v50-own-pod]: dispatch://INFRA-3570/artifact/verification-md@v39#b-v-own-pod


## Historical results

These sections preserve prior measurements, commits, plans, traces, links and findings.
They describe older text and configuration, including expected `noLostWork` violations under v40.
Any procedure retained with measured evidence is historical, not a current instruction.
The current clause map and procedures are above.

### Corrected historical v40 corpus parts

At `6afc436aeeaf1d0c091e9b3eadbe3f6a15d80cdf`, each normal corpus part checked all 24 properties with TLC exit 0 and an empty queue.

| Plan | Distinct states | TLC seconds | Whole checker seconds |
| --- | --- | --- | --- |
| INFRA-4681 normal | 325,972 | 2,812 | 2,910 |
| INFRA-3193 normal | 474,067 | 4,923 | 5,030 |
| INFRA-3585 normal | 21,567,090 | 21,625 | 21,649 |

The third checker exceeded six hours by 49 seconds on its build surface.
It used four CPUs, 19 GiB of container memory, a 12 GiB heap and four workers under gVisor.
These are not GitHub runner measurements or v44 sizing results.
The manifests, exact invariant lists, digests and terminal lines are retained at:

- dispatch://INFRA-6542/artifact/plan-workflow-corrected-v40-corpus-parts-tar-gz
- dispatch://INFRA-6542/artifact/plan-workflow-corrected-v40-corpus-index-json
- dispatch://INFRA-6542/artifact/plan-workflow-corpus-3585-normal-6afc436a-log

### Earlier thirteen-run historical v40 index

The complete corpus index at `81e94ca571abe0917354629dbc3679a3a8d0b8fb` records all thirteen terminal lines.
Those runs checked 21 properties, not the current 31.
The three normal parts ended with TLC exit 0.
The other ten exhausted their 27,000-second bounds and establish no exhaustive hold verdict.
No timed-out input is excluded.
`corpus/README.md` retains every source-labelled terminal line.
The recorded source/shape consumer check passed on that historical record.
No checker was rerun to recover the initially incomplete logs.

- dispatch://INFRA-6542/artifact/plan-workflow-v40-corpus-terminal-records-tar-gz
- dispatch://INFRA-6542/artifact/plan-workflow-v40-corpus-terminal-index-json

### Historical sixteen-shard v40 measurement

These runs measured `6afc436aeeaf1d0c091e9b3eadbe3f6a15d80cdf`, not the corrected v44 source.

| Shards | Retained observation |
| --- | --- |
| 0 | Hold completed. 14,340,003 distinct states. TLC 30,096 s. Whole checker 30,268 s. |
| 2 | Hold completed. 11,072,453 distinct states. TLC 20,327 s. Whole checker 20,492 s. |
| 1, 3, 5–7, 10–15 | Reported historical observation: eleven failed Job conditions near the 30,600-second bound. The retained log archive holds no terminal Job status. Its logs show unfinished searches and no hold verdict. |
| 4, 8, 9 | Recovered logs end at about 07:18Z. No verdict. Termination cause is unknown, not an established timeout. |

All sixteen remain accounted for.
The source logs are dispatch://INFRA-6542/artifact/plan-workflow-v40-shards-6afc436a-2026-12-08-tar-gz@v1.
These measurements do not size v44 or justify a completed family hold.
The deep run now splits the family into 512 shards, on the measurement that "The deep run's parts" gives.

<details>
<summary>Frozen pre-v44 README evidence and configuration</summary>

#### The plan workflow (root spec version 40)

A Quint model of the plan workflow of dispatch://INFRA-3570/spec at version 40.
The only runtime text is `approved`.
It states tasks, parts under sub-owners, steps and agents, attestation, joined steps, returns, CI fixes, joins, merges,
the retro, the issue's close, stops and later versions of a plan.
The issue is dispatch://INFRA-6542 (requirements R1 to R7 of spec v30).
Root version 37 remains only in fixed-action tests of historical findings 1 to 7.
No production run checks version 37 or any of the four deleted variants.
Their measured results, plans and traces remain below as historical evidence, not measurements of the approved model.

It leaves out what Dispatch, GitHub, the deployment and an agent's text hold (see "Gaps" and the requirement map):
the text of a task, roles' models and prompts, records and pages, conflicts of a join, more than one CI check per task,
the production check, the issues beneath an issue, the next change's own run, and the daemon's code. The model is not
checked against the daemon's Go code.

##### Historical configuration context

The v40 fast interface had four legs: checks, approved, witnesses and gen.
Its configuration had 35 fast checks: 7 checks, 2 approved checks, 24 witnesses and 2 generator checks.
The 21 deep parts had 24 checks: 3 setups checks, 16 shards, 3 corpus checks and 2 simulator checks.
Together they declared 59 checks.
Those scopes checked 24 properties, with noLostWork separated as an expected violation in version-enabled scopes.
The fast seed was `0x6542`, with 2,000 samples, 30 steps and one sample for fixed-action tests.
The deep simulator used the same seed/samples and 60 steps.
The old provisional fast limits were 6/10/10/5 minutes for checks/approved/witnesses/gen.
The old deep limit was 360 minutes per part, including simulator fallback.
Fast fallback used a 2G heap and one worker.
Direct deep TLC and deep fallback used a 12G heap and four workers.
These are historical settings, not measured v44 limits.
The recorded family controls used `p662`, `p6406` and `p6031`, with shapes from `7fbb5e3a`.

##### Historical generator sizes

A `ci_shape_1232` shard in sixteen was about 888 KB of Quint, or 14 MB for all sixteen.
The source is dispatch://INFRA-6542/comment/5f011539-c026-4488-af3a-373acabd7163.
The recorded regression plans `p662`, `p6406` and `p6031` retain their committed shapes from `7fbb5e3a`.

##### The plan form

A plan (`Plan` in `plan_form.qnt`) is a map of tasks and a map of steps. A task has its parent (a sub-owner task, or none
at the top), whether it names a sub-owner in place of steps, its needs, `merges`, `attests`, and whether it is a part that
its sub-owner adds only after a return. A step has its task, its position (steps at one position run together on one
head, root R25), its role's type (implementation, testing, review, or other: planner, acceptance, design and every
other type) and its agent: steps with one key share an agent, an unkeyed step has its own, and the key `owner` is the
issue's owner for a task at the top and the sub-owner for a part (root R6). A plan from the corpus or a family is written
by a script; nobody writes one by hand.

##### State and actions

The state (`WorkflowState` in `workflow.qnt`) holds, for each task, its phase (waiting, running at a position, last step
passed, merging, done, stopped), its head as a set of commits, the head its current group read, and its fix; for each
step, its state, its report, its runs and its failures; the passes each attesting step recorded, with the head it read
and the agent that recorded it; main; each task's merges and retros; the notices Legion sent; the offers of an attested
head; the budgets of the environment; the waiting defects; whether the issue closed; and the completion measure of the
state itself (see "Properties"). A commit's id names its step, and so its task, its agent and whether it is behaviour
(an implementation step's commit) or a cleanup (an attesting step's commit, root R26).
`facts` computes the plan-derived fields at initialization and after acceptance of a later version.
`WorkflowState.versions` retains the accepted plan and pending proposals only in setups that supply proposals.

Each action is a guard `canX` and an effect; `step` fires any enabled action, and `workEnabled` is exactly the union of
the guards, so that a state where nothing can happen is visible to an invariant.

| Action | Whose | What it states | Root |
| --- | --- | --- | --- |
| `startTask` | Legion | A task starts when each task it needs passed its last step, after a needed task's own merge unless the task attests it; from the joined work of its needs, main and its parent's start head; a sub-owner task starts its sub-owner. | R7, R8, R10, R24 |
| `acquire` | Legion | A ready step starts when its agent does no other step. `proposedAgent` substitutes a fresh agent when the assigned agent authored behavior in the judged change. | R6, R24, R26 |
| `pass`, `reportFailure` | agent | A step reports. An implementation step pushes a commit; an attesting step may push a cleanup; a pass on a task is recorded at the head the step read, with its agent; an agent passes no behaviour it wrote. A failure names its targets, or an earlier step, or none. | R7, R24, R26 |
| `settle` | Legion | Reported groups advance, return together to their earliest destination, share existing rework, or stop with the owner told. An added part is refused if it creates a wait cycle. | R7, R7a, R10, R14, R24, R25 |
| `rejoin` | Legion | An attesting task that failed a target runs again on the target's new work. | R24 |
| `confirm` | Legion | A stale step runs again at a head that holds the change. `probeBack` retains the phase to resume, including `Merging`. | R7, R13, R24 |
| `tellAttested`, `takeHead` | Legion, agent | Legion tells a started task's agent the new attested head of a task it needs; the agent takes it when it chooses. | R24 |
| `lastDone`, `merge`, `refuseMerge` | Legion, GitHub | `mergerStarts` starts the merger and the task's one retro after current last-step and attester passes. `canMerge` also requires `finishChecks` and done needs. A refused merge returns the task. | R7, R12, R13, R24 |
| `subReport` | sub-owner | The sub-owner reports its task passed once its parts are done; its work is their joined work. | R10 |
| `ciReport`, `startFix`, `runFix`, `endFix`, `afterFix`, `ciNotice` | CI, Legion, agent | A CI result at a head; a fix of the first implementation step when the conditions of R7a hold, at most once for each check and head, in its agent's session; no other push while it runs; the three ways after it; the owner told when no fix can start. | R7, R7a |
| `stop`, `restart` | owner | The owner stops a task and its parts; a later version restarts a stopped task at its first step. | R16 |
| `proposeVersion` | owner | Delivers the next candidate while the workflow runs. `versionRefusals` checks its graph, references, ownership, editable task phases and new attestation targets. Refusal retains the accepted plan and runtime. | R14, R16 |
| `rerunCi`, `returnByOwner` | told owner | After an unhandled failed-check notice, runs the job again at the same head or returns to an implementation step already reached. | R7a, issue R1/R2 |
| `reportDefect`, `nextChange`, `close` | role, Legion | A defect seen after the last step passed waits and starts the next change; the issue closes when every task is done, CI passed and no defect waits. | R22, R23 |

##### The approved text

`plan_form.isV40` and `workflow.v40` take their names from root spec version 40 and identify `approved`, which states root spec version 50.
`v40Rule` applies its rules unless a test drops one.
The `v-`, `v2-`, `v3-` and `v4-` prefixes are retained rule names, not runtime variants.
`v37` is a test-only text in `workflow_test.qnt` for findings 1 to 7.
The three main modules and `gen/families.ts`'s `TEXTS` and `SHARD_TEXTS` select only `approved`.

The approved text replays stale passes (`confirm`, `v-confirm-stale`) and refuses cleanup-only replays that push
(`v-cleanup-readonly`, R24/R26).
`proposedAgent` substitutes an independent agent and retains that substitute for later runs (`v-substitute`, R6/R24/R26).
Done targets keep their verdicts, and later failures become defects (`doReportFailure`, `v-late-defect`, R7/R22).
Joined same-key steps run in turn (`freeForStep`, `v-serialize-joined`, R6/R14).
`captureCertificates` and `tellAttested` announce every new attested head, including the first and heads attested during a fix.
`earlySatisfied` requires consumers to hold their attested inputs (`v-notify-head`, `v-adopt-head`, R24).
`targetsDone` keeps an external attester's task unfinished until its targets are done (`v-targets-done`, R7/R24).

`ownReturn` selects an implementation step at or before a failed own-task attestation.
Without one, the task goes on and the failed step runs again after the last step passed (R7/R24).
`settle` combines returns in one report batch at one head and chooses their earliest destination (`v3-return-together`).
Returns from different heads apply in sequence and share unfinished rework through `repairing` (R24).
`resetTarget` ends open replays before a return and retains their stale reports and passes (`v4-return-ends-replay`).
`replay-ended-notice` records why those runs ended.
`v3ReturnTogetherTest` and `v4ReturnEndsReplayTest` check the repaired paths on `returnsTogether`.
Their planted faults retain the wrong-start and stranded-replay cases in `faults_test.qnt` and `faults_deep_test.qnt`.

`groupReturn` gives one destination for a task's own group, and both `settleGroup` and `settle` use it.
Failed reports and drained fixes name that destination first.
`replayOnward` gives a failed replay's next step (`rerun-failure-goes-on`).
It applies only where no failed report or drained fix names a step, no unhandled failure remains and no external return pauses the task.
So when a failed replay with no earlier implementation step and an external return settle together, the task goes once to the earlier of the two steps.
Each later step of the task is reset.
`replayForward` and `replayForwardImpl` in `examples.qnt` are the plans `p7056` and `p6621` of `ci_shape_1232`.
Neither plan joins `examplePlans` or `FIXTURES`.
`replayForwardTogetherTest` and `replayForwardImplTogetherTest` settle both returns at once.
`replayForwardOwnFirstTest` and `replayForwardImplOwnFirstTest` settle the task's own replay first.
Each of the four tests then checks that the middle step reports before the last implementer starts, and runs the plan to its merge and close.
`returnTogetherReplayTest` and `returnTogetherReplayReducedTest` drop `v3-return-together` on `replayForward` and break `onlyAllowedStarts`.

`lastDone` starts a merging task's merger and retro after its last step and attesters pass at its head
(`merger-at-attested`, R13).
The merge still waits for `finishChecks`.
`v2-retro-once` prevents a second retro after a refused merge (`v2RetroOnceTest`).
`ciNotice` stops a task with no implementation step only before its merge (`v2-ci-stop`, R7a).
`v2CiStopTest` checks that stop, and `ciStopBeforeMergeTest` checks the notice and owner's rerun at the merge.

###### Verdicts and shared rework

Two confirmed departures of historical `variant4` from version 40 have separate rules and fixed tests:

- `fail-records-verdicts` (R7/R24): `doReportFailure` records a verdict on every live target.
  It removes the pass of each failed target and records a pass on every other live target at the report's read head.
  A report that fails only done targets therefore passes its remaining targets.
  `failRecordsVerdictsTest` closes that case on `multitarget`.
  `failRecordsUnfailedPassTest` checks an unfailed live target when another live target fails.
  Dropping the rule breaks `completion` in `faults_test.qnt`'s `failRecordsVerdictsTest` and
  `failRecordsVerdictsReducedTest`.

- `return-shares-rework` (R7a/R24): `rework` marks returns from a task's own group and a fix's first or second way.
  `resetTarget` marks external returns too.
  A later return shares that work until the task passes its last implementation step again.
  `returnSharesReworkTest` checks a fix followed by an external failure on `returnsTogether`.
  The same-named fault test and `returnSharesReworkReducedTest` break `onlyAllowedStarts` when the rule is dropped.

`return-waits-fix` retains a return while a fix is open or awaits its end handling (R7/R7a).
`Fix.held`, `resetTarget`, `groupReturn` and `afterFix` apply the earliest pending destination.
`returnWaitsFixTest` checks a fix with no commit.
`returnSharesFixReworkTest` checks a return that shares a fix's new commits.
These behavior checks are separate from a property-breaking fault.

###### The told owner's failed-check actions

After `ciNotice` records `fail-noticed`, `ownerMayAct` offers the told owner two actions.
`rerunCi` gives a new result at the same head and charges another failure to `ciFails`.
`returnByOwner` returns to the last implementation position at or before the current position.
The decision treats that owner as a fair agent (issue R1/R2 and
dispatch://INFRA-6542/comment/6c23f196-ba13-4712-8dfa-e57b02328147).
`completion`, `stoppedAndTold` and `noSilentStuck` keep their existing endpoints.

`sharedPartRerunTest` and `sharedPartReturnTest` both close the `shared-part` case after a no-commit fix and another failure.
`independentRerunTest` and `independentReturnTest` close the `independent` case at its merge, with one retro.
The fault `action-owner-ci` removes both owner actions.
`actionOwnerCiDeepTest` then checks the stuck `shared-part` state through the deep reduction's `enabledWork` guard.

`ownerReturn` offers no return before the task reaches an implementation position.
`ownerReturnBeforeImplementationTest` checks the INFRA-57 normal regression.
Its task 21 remains at planner step 40, implementation step 41 stays idle, and a same-head rerun remains available.
`doPass` clears `repairing` when the last implementation step passes.
`ownerReturnAfterReworkTest` checks that rule on `oldinput` after a refused merge.
The next owner return resets the implementation instead of sharing completed rework, and the issue closes with one retro.

###### Later versions and wait-cycle refusals

A later version can add a reserved task, and it can change or remove a task that is waiting or stopped, its steps included.
Only the task's owner makes such a change: the issue's owner for a top task, and the sub-owner for a part.
This is R16 as the architect decided it
(dispatch://INFRA-6542/comment/d31d01b3-f79c-4375-85e9-0adcf2533ecd).
R16's change of only the text of a running task stays outside the model, because `Plan` holds no task text (R16's row in "The root spec's requirements").

R14's wait-cycle refusal is applied at three points:

- Initialization uses `refusals`, `refusalsAt` and `initialTasks` in `plan_form.qnt`, through `admits`.

- Adding a reserved part uses `facts.refusedAdds` and `resetTarget`'s `add-wait-cycle`.
  `addCycleTest` and `addWaitCycleTest` check that the initial plan runs before the cyclic part is refused.
  The existing tasks remain present, the sub-owner is told, and the returned task stops with its owner told.
  `addWaitCycleDeepTest` checks the fault that admits the cyclic part.

- Each proposed later version uses `versionRefusals` and `refusalsAt(candidate, text, present)`.
  `version-wait-cycle` removes only the delivery-time wait-cycle refusal in its fault tests.
  `version-add-wait-cycle` removes it only for a candidate that adds a task.
  Neither fault changes initial admission.

`Proposal` is `{ owner: int, plan: Plan, present: Set[int] }`.
Its `present` set is the candidate's current task graph, apart from the dormant R10 parts that its plan may reserve.
`proposal` in `examples.qnt` makes a proposal whose `present` set is its plan's `initialTasks`.
`Setup.proposals` is a bounded list in delivery order.
With proposals and version budget, `WorkflowState.versions[0]` holds the accepted plan and its presence, and later entries hold undelivered candidates.
Initialization admits only the initial plan, not those candidates.

`reservedPlan` overlays the initial plan on the tasks and steps of every proposal.
So the setup reserves each task and step that any proposal names, and the first definition of each ID wins.
With proposals and version budget, `initSetup` starts only from a setup whose reserved plan has at most one task beyond the initial plan.
Each reserved task's parent must then be absent or a reserved sub-owner.
`WorkflowState.slots` holds that reserved plan in such a setup, and is `[]` in every other setup.
The runtime maps cover every reserved task and step from initialization, so an added task starts from idle runtime.
`versionShape` in `plan_form.qnt` bounds each candidate by the reserved plan, as its comment states:

- A candidate holds only reserved tasks, and exactly the reserved steps of the tasks that it keeps.

- Each step ID keeps its first definition.
  There is no separate numeric step-slot bound.

- The initial plan may omit reserved steps of an existing task.
  A candidate that adds them changes that task under R16.

- Parent and sub-owner identities stay fixed.
  Needs, explicit merges and attestation targets may change.

`canProposeVersion` offers the delivery of the next candidate only when each of these holds:

- The text is the approved one, version budget remains and a candidate is pending.

- Some present task has left `Wait`.

- The candidate passes `versionShape` against `slots[0]`.

- Its `present` set lies within its plan's tasks and holds its plan's `initialTasks`.

- Its `present` set holds each task that is present now and that its plan keeps, and each task that its plan adds.

`otherMoves` offers `proposeVersion`, and `step` executes `doProposeVersion`.
An unchanged-plan `restart` is a separate action, not the whole version model.

`changedTasks` names each task of the accepted plan that the candidate removes or whose task record differs.
It also names each task whose set of steps differs, or one of whose `StepDef` values differs.
A candidate that only adds, removes or redefines a step therefore changes the task of that step.
`versionRefusals` returns these refusals of the candidate:

- `wait-cycle` and the other refusals of `refusalsAt(candidate, text, present)` (R14).

- `version-task`, where a changed task is neither waiting nor stopped (R16).

- `version-owner`, where a changed task, or a task that the version adds or makes present, has an owner other than the proposing owner (R16).

- `version-reference` (R14, R16), where a task of the candidate names an absent task as a need, an attestation target or a parent (`referencesPresent`).
  It also applies where a parent is no sub-owner (`referencesPresent`), or where a present task's parent is not present (`parentsPresent`).

- `attests-done`, where a step newly attests a task that is done (R14).

An accepted candidate becomes `versions[0]` and spends one version.
`extendFacts` takes the candidate's `facts` and keeps the last value of each entry for a task or step outside the candidate.
Heads of other tasks and main can still name the commits of such a task, and a removed stopped task keeps its session.
The candidate's `present` set becomes `WorkflowState.present`.
`restartTasks` restarts each stopped task that the version changes and keeps present, or adds.
It does so as the unchanged-plan restart does, without another version charge or session change.
`recordStep` then normalizes the state.
`retainSlots` keeps the `ci`, `base`, `probeBack`, `rep` and `fixedAt` entries of tasks and steps outside the accepted plan, which normalization would drop.
A removed task keeps its head, writes, notices and agent substitution.
`versionChanged` records a nonempty accepted change for the witness `didVersion`.

A refusal consumes the proposal and one version budget and records `(proposingOwner, "version-refused")`.
It retains the accepted plan, facts, presence, heads, reports, passes, agents and other runtime fields.
That path calls `applyStep` directly, without normalizing runtime state.

The fixtures in `FIXTURES` of `examples.qnt` that propose versions are:

- `version-cycle`: from `versionBase`, with version budget 2.
  `versionValid` changes tester 2's needs without a cycle.
  `versionCycle` also changes reviewer 3's needs and creates a cycle between the separate merges.

- `version-add-cycle`: `versionAddCycle` adds reserved task 4, whose review attests task 1.
  Task 1's finish then also needs that review, whose start waits for task 0's merge.
  So the candidate has a cross-merge wait cycle, although no accepted task definition changes.

- `version-slot`: `versionSlotAdded` adds reserved implementation task 2 with its own review, and `versionSlotBase` then removes it.
  The fixture has version budget 2 and one stop.

- `version-editable`: owner 0 removes task 0 of `shared`.
  Its tests propose that removal while task 0 runs or after it is done.

- `version-owner`: owner 77 removes waiting task 1, whose owner is 0.

- `version-reference`: owner 0 removes waiting implementation task 0 while task 1 still attests it.

`workflow_rules_test.qnt` checks each case:

- `versionPlansTest` checks the refusals of the `version-cycle` plans.
  `validVersionTest` checks acceptance while both implementers run, and `didVersion`.
  `refusedVersionTest` compares the whole state across the next refusal, then runs the retained plan to closure.
  Task 0 has already pushed before that refusal.

- `versionRunningTaskRefusedTest` refuses a change of a running task.
  `versionOtherOwnerRefusedTest` refuses another owner's change.
  `versionStoppedTaskTest` accepts a change of a stopped task and restarts that task.

- `versionAdditionTest` adds task 2 of `version-slot` and runs it to its merge.
  `versionWaitingRemovalTest` removes that task before it writes, then closes without lost work.
  `versionStoppedRemovalTest` removes it after a write and stop, then closes with only `noLostWork` violated.
  The stopped task keeps its head, writes, stop notice and agent in both the removal and the audit.

- `versionAddedCycleRefusedTest` refuses the candidate of `version-add-cycle`.
  Only the delivery list, the version budget, the owner's notice and the measure change, and the earlier plan then runs to closure.

- `versionRunningRemovalRefusedTest`, `versionDoneRemovalRefusedTest`, `versionForeignRemovalRefusedTest` and `versionRemovedReferenceRefusedTest` refuse the removal of a running task, a done task, another owner's task and an attested task.
  `versionRemovedNeedRefusedTest` refuses a removal that leaves a need on an absent task (`needs-part`).

- `versionSubownerRemovalTest` and `versionSubownerAdditionTest` accept a sub-owner's removal and addition of a part.
  `versionForeignDescendantsRefusedTest` refuses the issue owner's removal of a sub-owner's parts.
  `versionOrphanRefusedTest` refuses a candidate that keeps a part without its parent.
  `versionDescendantsTest` shows that `versionShape` admits such a plan and `referencesPresent` rejects it.

- `runningForeignStepChangeRefusedTest`, `runningOwnedStepChangeRefusedTest`, `foreignWaitingStepChangeRefusedTest` and `doneStepChangeRefusedTest` refuse step-only changes of a running task, another owner's task and a done task.
  `ownedWaitingStepChangeTest` and `ownedStoppedStepChangeTest` accept the owner's step change of a waiting or stopped task and run the new group to closure.

- `didVersionTest` reaches `didVersion` only through acts that `enabledWork` offers.

The planted faults have these fixed-action tests:

- `version-wait-cycle`: `versionWaitCycleTest` and `versionWaitCycleReducedTest` break `completion`, and `versionWaitCycleDeepTest` breaks `completionOnFixtures`.

- `version-add-wait-cycle`: `versionAddedCycleTest` and `versionAddedCycleReducedTest` break `completion`, and `versionAddedCycleDeepTest` breaks `completionOnFixtures`.

- `version-task-editable`: `versionEditableTest`, `versionEditableReducedTest`, `versionEditableDeepTest` and `runningStepChangeEditableFaultTest` break `versionEditable`.

- `version-task-owner`: `versionOwnedTest`, `versionOwnedReducedTest`, `versionOwnedDeepTest` and `foreignStepChangeOwnedFaultTest` break `versionOwned`.

- `version-references`: `versionReferencesTest`, `versionReferencesReducedTest` and `versionReferencesDeepTest` break `versionReferences`.

The plain and reduced fault tests are in `faults_test.qnt`, and the deep ones in `faults_deep_test.qnt`.
The two step-change fault tests are in `workflow_rules_test.qnt`, under `REDUCE_CHAINS_UNCODED`.

###### Lost work after a version removes a stopped task

The model of root spec version 40 has a `noLostWork` finding: it permits removal of a stopped task whose implementation commit never reaches main.
This section keeps that finding of the text before version 44, not permission to ignore removed tasks.
The owner approved root spec version 44 in dispatch://INFRA-3570/ask/f5bc1abb-8287-4c3b-a2df-466a3c8e612c.
R16 now requires an explicit disposition, including a pushed archival tag that reaches an unmerged implementation head before cancellation removes it.
R22 takes no check pass from cancellation.
The earlier direction in dispatch://INFRA-6542/comment/85debfe3-9bac-4190-aeaf-740cb41ff267 kept version 40's removal and its unconditional Work property unchanged until that decision.
The finding was reported in dispatch://INFRA-6542/comment/72907790-4797-4b7b-989e-e4474f215047.

The monitor fix was measured at commit `8761faa2077f2ceb161556ca5a1fe872a7a05792`.
There, `broken` audited every key in the retained `writes` map at closure, with retained role metadata, not only steps in the accepted plan.
For each implementation step that wrote, that text required its latest commit on main.
Each earlier commit of the same step was accounted for by its later commit on that branch.
Version 40's accepted removal neither merged nor replaced the removed step's work.
Earlier 24-property green runs predate this corrected audit and do not establish this case.

The fixed-action case at `8761faa2` used `examples.qnt::versionSlotBase`, with proposals `versionSlotAdded` and then `versionSlotBase`.
The base had tasks 0 and 1, each with one `Other` step, sharing agent 1.
The first proposal added task 2, implementation step 2 with agent 2 and review step 3 with agent 3.
Its fixture `version-slot` had `versions=2`, `stops=1`, every other fixture bound zero and no dropped rule.
There, `workflow_test.qnt::versionStoppedRemovalTest` used that fixture with `reduce=false` and these fixed actions:

1. Initialize `VERSION_SLOT`, then `startTask(0)` and `acquire(0)`.
2. Accept `versionSlotAdded` with `proposeVersion`.
3. Run `startTask(2)`, `acquire(2)`, `pass(2, true)` and `settle(2)`, writing commit 21 from implementation step 2.
4. Stop task 2, then accept `versionSlotBase` with the second `proposeVersion`, removing task 2 and steps 2 and 3.
5. Run `pass(0, false)`, `settle(0)`, `lastDone(0)`, `ciReport(0, "pass")` and `merge(0)`.
6. Run `startTask(1)`, `acquire(1)`, `pass(1, false)`, `settle(1)`, `lastDone(1)`, `ciReport(1, "pass")` and `merge(1)`.
7. Close the issue.

The retained final state has `writes[2]=1`, `head[2]={21}`, accepted steps `{0,1}`, `mainSet={}` and `closed=true`.
Only `noLostWork` is in `viol`.
The independently retained 23-state ITF trace is dispatch://INFRA-6542/artifact/plan-workflow-removed-work-8761faa2-itf-json.
That fixed-action trace is distinct from the whole-module TLC traces below.

The original fixed-action test alone does not establish reachability under a CI module's reduction.
`fixture` sets `reduce=true`, while `VERSION_SLOT` in the test explicitly sets it false.
`enabledWork` prioritizes Legion's in-scope moves, and `othersMayAct` delays owner actions until those moves finish.
Separate guarded fixed-path probes used source `7d5e5c660723308215fc76fc11b26d47d79f7d41` and the original `reduce=true` fixture.
Both passed with Quint 0.35.0, seed `0x6542` and one sample, under `REDUCE_ALL` and `REDUCE_CHAINS_UNCODED`.
Each transition first required its exact action label and arguments to be in `enabledWork`, then called the real action.
Unlike the unreduced regression, both paths start task 1 before acquiring step 0 and acquire review step 3 before stopping task 2.
Each guarded ITF trace has 24 states, keeps `info.reduce=true`, and finishes closed with only `noLostWork` violated.
Each final state has accepted steps `{0,1}` and an empty `mainSet`.
Both probe modules, both traces and their final-state summaries are in dispatch://INFRA-6542/artifact/plan-workflow-reduced-loss-7d5e5c66-tar-gz.
These are separate from the original 23-state unreduced regression trace.
They establish an admitted fixed path under each actual reduction, not a sampled or exhaustive whole-module result.

At `fa042e4e`, `plan_workflow.qnt`, `deep.qnt` and `sim_deep.qnt` included the original fixture with its own version and stop budgets.
The global `VERSIONS=0` and `STOPS=0` in the first two modules did not override that fixture.
The first and third used `REDUCE_ALL` for it, and `deep.qnt` used `REDUCE_CHAINS_UNCODED`.
Those scopes checked `noLostWork` alone as an expected violation, with a retained trace.
The version-free family, shard and standalone corpus modules contained neither that fixture nor later proposals.
They kept `noLostWork` in their all-24 hold conjunction.

The unchanged fast sampler at `8761faa2`, without fallback, was measured with this command:

```text
../../../.github/scripts/quint-check.sh violate plan_workflow.qnt --seed 0x6542 --samples 2000 --steps 30 noLostWork
```

The Quint run took 43 seconds and returned `status: ok`, with no sampled counterexample.
The expected-violation check exited 1 because that command had no fallback.
This is not evidence that no counterexample exists.
That version of the fast check kept the same sampler and enabled TLC fallback.
At `7d5e5c66`, the simulator's standalone call at seed `0x6542`, 2,000 samples and 60 steps stopped at a 300-second tool deadline.
It produced no verdict, so it established neither a pass nor a property violation.
The later whole-module results at `fa042e4e131506de530b9a1a58ff113a5cfd8c85` are:

| Scope and method | Checked properties | Result | Distinct states | TLC time | Whole checker time | Retained log |
| --- | --- | --- | --- | --- | --- | --- |
| `deep.qnt`, exhaustive TLC | Other 23 properties together | TLC exit 0, queue empty | 503,525 | 1,683 s | 1,789 s | dispatch://INFRA-6542/artifact/plan-workflow-deep-hold-fa042e4e-log |
| `deep.qnt`, exhaustive TLC | `noLostWork` alone | TLC exit 12, 21-state loss trace | 87,662 | 210 s | 299 s | dispatch://INFRA-6542/artifact/plan-workflow-deep-loss-fa042e4e-log |
| `family_1232_approved.qnt`, exhaustive TLC | All 24 properties on INFRA-1232 normal at the family bounds | TLC exit 0, queue empty | 33,528 | 79 s | 162 s | dispatch://INFRA-6542/artifact/plan-workflow-family-hold-fa042e4e-log |
| `plan_workflow.qnt`, direct exhaustive TLC | `noLostWork` alone | TLC exit 12, 22-state loss trace | 63,683 | 534 s | 644 s | dispatch://INFRA-6542/artifact/plan-workflow-fast-loss-fa042e4e-log |
| `sim_deep.qnt`, simulator then required TLC fallback | `noLostWork` alone, seed `0x6542`, 2,000 samples, 60 steps | Sampler `ok` after 526 s; fallback stopped in Quint's flattener with QNT404, before TLC | No TLC result | Not run | No successful checker verdict | dispatch://INFRA-6542/artifact/plan-workflow-sim-fallback-failure-fa042e4e-log |

Both whole-module loss traces end closed with the removed step's commit 21 outside the merged work.
They are separate from the retained 23-state fixed-action trace and the two 24-state guarded traces.
The first three TLC rows used a 12 GiB heap and four workers in 4-CPU, 19 GiB build containers under gVisor.
The direct fast TLC row used a 2 GiB heap and one worker.
These are build-Job timings, not GitHub runner timings or complete timings for the multi-check setups part.
They concern root version 40 and prove no composition case of version 44.
The simulator's fallback error named the shared `Test` constructor alias through multiple corpus namespaces; it was neither an invariant violation nor a TLC pass.

Version 44 ends the approved-text expected-loss instruction.
The recorded task decision is dispatch://INFRA-6542/comment/8d81493c-34a0-44cb-81e2-35804b7b965d:
`noLostWork` belongs in each full hold run, and the three obsolete expected-violation steps leave with their declarations.
The guard-off retained-domain test and its removed-step monitor control retain the loss case.



##### Historical completion argument

`measureDecreases` checks `measure` in `workflow.qnt`, a list of naturals compared lexicographically.
It counts remaining versions, stops, refused merges, defects, CI failures and failed reports before the work they can create.
It also counts the tasks with an unhandled failed check or a fix, the failing checks, repairs, rechecks, missing commits, stale passes, task steps and notices.
The owner's `returnByOwner` and a passing `rerunCi` lower the failing checks, and the tasks with an unhandled failure where no other check of the task still fails; a failing `rerunCi` spends a CI failure.
An action that moves work back must be paid by an earlier entry.
A step that its task will still run counts among the passes that will be stale, on its task's head.
A task's start or a group's advance therefore raises no stale-work entry.
A return to a later group, including one that ends a replay,
can leave a step of an earlier group ready or active: `taskRank` counts it and `staleWork` counts its stale read.
A step that does not make the measure smaller breaks the
property: `broken` records `measure`. Each state stores its own measure (`measured`), so that each step computes the
measure of the state it reaches and no other. Such a list cannot get smaller forever, so where it holds every run is
finite, with no fairness assumption; where `completion` holds too, a run that cannot go on ends closed or with a task
stopped and its owner told. `measureDecreases` replaces the temporal property `terminates` (under weak fairness of the
step, every run reaches a state where no work can happen), by the decision of the issue's architect
(dispatch://INFRA-6542/comment/e55907af-2436-4beb-8b59-6854ba1ebdaa): it is one more invariant of the one TLC run of the
hold properties, where `terminates` cost a TLC run of its own, and the simulator checks it too.

###### Version properties

Three more properties observe accepted later versions (R14, R16).
They state no paragraph of R2, so the table above leaves them out, and `gen/families.ts` lists them in `VERSION_HOLDS` beside `SHARD_HOLDS`.
Each is a transition monitor in `broken` that reads only a `proposeVersion` step that changes the accepted version (`acceptedVersion`).
It compares the accepted plans and presence before and after that step, and does not call `versionRefusals`.
A refusal keeps the accepted version, so it breaks none of them.

`didVersion` holds once the model accepts a nonempty change of a task definition or of presence, an added reserved task included (`versionChanged`).
An unchanged-plan restart, a refusal and a version that changes nothing do not set it.
`versionChanged` changes only where `WITNESS_FLAGS` is true.
In `workflow.qnt`, `didVersion` reads the flag, but guards and the completion measure do not.
`didVersionTest` reaches `didVersion` and checks that all three properties hold after the accepted addition.
"Later versions and wait-cycle refusals" names the tests of each planted fault.

##### Rules and planted faults

`workflow.qnt`'s `RULES`, `refusalFaults` and `actionOn` name the faults.
`DROP` selects one, and `facts` records it in `info.drop`.
Production modules bind `DROP = ""`.
The action faults remove the sub-owner's report, the unchanged-plan restart or both told-owner CI actions.
The catalog `FAULTS` in `gen/faults.ts` supplies each rule, root citation, breaking property and fixture, or a `why` entry.
The table below follows that catalog.

Property-breaking faults have fixed-action tests in `faults_test.qnt`, `faults_deep_test.qnt`, or both.
The deep tests start from their named `FIXTURES` setup under `REDUCE_CHAINS_UNCODED`.
`deep_fault.act` refuses any action absent from `enabledWork`.
`v-late-defect`, `fail-records-verdicts` and `return-shares-rework` have their breaking tests in `faults_test.qnt`, not the deep file.
The replay-ending fault uses the `chains+uncoded` reduced scope, where its stranded ready tester can occur.
`take-offer` has no catalog fixture and starts from plan `early`.
`gen/faults.test.ts` compares the catalog with the model, fixtures, test instances and broken properties.

Earlier reduction checks missed `fix-step-order` at `7ef94cc0` and `close-no-defect` at `07021c0f`.
The fixed-action deep tests retain those cases.
An earlier simulator search of `v-late-defect` found no break in 1,000 runs of 30 steps, but two in 1,000 of 50 steps.
Its deterministic tests do not rely on that search.

###### Faults that break no property

R3 requires a reason for every catalog entry with `why` instead of `breaks`.
A missing property is different from a rule subsumed by another rule.
The reasons below describe the historical catalog, not the current v44 monitor set or an exhaustive dropped-rule search.
An `ok` simulator search proves no absence of counterexamples.
No property coverage or exhaustive result is claimed for an unsearched fault.

- `own-pass`: substitution before acquisition (`v-substitute`) and `refuse-attester-keyed` already prevent the own-author pass.

- `rejoin-repaired`: `v-confirm-stale` repeats a premature read after the repair makes it stale.

- `last-at-head`: a property is missing for the last group's read head.
  `attestedDone` checks attester passes, not a non-attesting acceptance step's read.

- `ci-notice-once`: R2 requires notice but has no property counting repeated owner notices.

- `defect-after-last`: a property is missing for the phase in which a defect is reported.

- `next-change-done`: a property is missing for when the next change consumes a defect.
  The close still requires all tasks done.

- `close-ci`: `current-ci` already requires CI at each done task's head, and done heads do not change.

- `v-cleanup-readonly`: a property is missing that limits cleanup commits.
  The finite `CLEANUPS` budget bounds them but does not establish this rule.

- `v2-ci-stop`: the told owner's `rerunCi` can end the same wait (`action-owner-ci`).
  Removing the stop therefore does not by itself remove every completion action.

- `rerun-failure-goes-on`: a property is missing for where a failed replay goes.
  `rerunFailureGoesOnTest` checks advancement on `stale-twice`.
  `rerunFailureGoesOnDroppedTest` shows another replay at the same head without an R2 violation.

- `merger-at-attested`: no property checks when the merger and retro start.
  `mergerAtAttestedTest` and `mergerAtAttestedDroppedTest` distinguish the two start times.
  `canMerge` still waits for finish checks, and `v2-retro-once` still permits only one retro.

- `replay-ended-notice`: a property is missing for the notice's recipient and reason.
  `noSilentStuck` checks only that some notice exists.
  `replayEndedNoticeDroppedTest` shows the missing notice without claiming a property break.

- `return-waits-fix`: a property is missing for the fix state that a return discards.
  `returnWaitsFixDroppedTest` checks that loss and the existing transition properties.
  It is a semantic control, not a property-breaking test.

- `refuse-cycle`, `refuse-merge-wait`: `refuse-wait-cycle` already rejects these wait cycles.

- `refuse-attester-keyed`: `v-substitute` supplies a fresh agent if that refusal is dropped.

The four `*DroppedTest` controls above inspect the rule's behavior with exactly one `DROP`.
They do not assert an R2 violation and do not replace the `why` entries.
Restoring the dropped rule must invalidate their distinguishing expectation.

##### Reductions

- **Legion before the next act (`REDUCE`, `REDUCE_OUTSIDE`).** Legion is one state machine. It applies its rules at
  each event and each time a step starts or ends (root spec, "A fix beside a step"). With `REDUCE`, `step` fires one of
  Legion's enabled moves outside `REDUCE_OUTSIDE` while any is enabled, and every other enabled move only when none is:
  an act of an agent, the environment or the owner, and a move of Legion in `REDUCE_OUTSIDE`; every choice among the
  moves offered stays. It leaves out an agent's report, a CI result, GitHub's answer or an owner's stop that lands
  between two of Legion's reactions to one event. `plan_form.qnt` names the two scopes by the moves they leave out, so
  that a new move of Legion runs to quiescence in both until a decision moves it out:
  - `all` (`REDUCE_ALL`, the empty set): every move of Legion runs to quiescence, `startTask`, `acquire`, `settle`,
    `rejoin`, `tellAttested`, `confirm`, `lastDone`, `startFix`, `runFix`, `afterFix`, `ciNotice`, `nextChange` and
    `close`. The fast check (`plan_workflow`) checks this reading; `workflow_test.qnt`, `workflow_rules_test.qnt` and
    `faults_test.qnt` bind it in most of their instances, and `chains+uncoded` in the rest.
  - `chains+uncoded` (`REDUCE_CHAINS_UNCODED`: `acquire`, `lastDone`, `ciNotice` and `close`): an act of an agent, the
    environment or the owner may come before these four moves of Legion. The nine others run to quiescence:
    `startTask`, `settle`, `rejoin`, `tellAttested`, `confirm`, `startFix`, `runFix`, `afterFix` and `nextChange`, the
    two chains that one transaction of today's daemon makes and the moves with no daemon code yet (below). The deeper
    run (`deep`) checks this reading, and so do `faults_deep_test.qnt` and the shard modules that `gen/families.ts`
    writes, by the decision of the issue's architect (dispatch://INFRA-6542/comment/9a789687-641b-4be4-8c0e-72478d9927b4).

  `plan_workflow` and `deep` use the reduction on their plans, each setup says whether it does (`reduce`: the fixtures
  do but `stopped`, `stopped-defect` and `shared-part`, the witness setups do not) and takes its module's scope, and
  `sim_deep` runs every interleaving of its plans (its fixtures read `all`). In both scopes the early CI pass of R1
  (below) comes only when nothing else can happen.
  Fixed-action tests in `faults_test.qnt` and `workflow_test.qnt` compare reduced and unreduced paths.
  The catalog and `faults_deep_test.qnt` identify the faults tested through `enabledWork` under `chains+uncoded`.
  No deep fault test is claimed for `v-late-defect`, `fail-records-verdicts` or `return-shares-rework`.
  The `no-open-fix` fault
  needs, reduced, a plan where the agent is busy with another task (`sharedImplementer` in `faults_test.qnt`; its fixture
  `shared-part` runs every interleaving), and `fix-step-order` a plan whose second implementation step is ready while
  the first one's fix waits or runs (`laterImplementation`), where it breaks its property in `chains+uncoded` too
  (`fixStepOrderChainsTest`): there `afterFix` comes before `acquire`, so a step that is ready when a fix ends (the
  review of `reviewByImplementer`) starts only after Legion acted on that end. `v4-return-ends-replay` breaks its
  property reduced under `chains+uncoded`, where TLC found finding 9 (`returnEndsReplayReducedTest`); its acts are not
  open to `all`, where `acquire` runs to quiescence, so the replayed tester starts as soon as its replay opens, before
  another task's failure can return its task, and reports later.
  `reduceScopeTest` (`workflow_test.qnt`) shows the two scopes apart: an agent's pass while Legion's one enabled move
  is `acquire`, which `chains+uncoded` allows and `all` refuses.
  **What it assumes of an implementation:** each reaction of Legion to one event commits as one transaction, so that no
  agent, CI, GitHub or owner act lands between two of its moves of the scope. Today's daemon does that for two chains
  only: `startTask` with its first step made ready, and `settle` with its outcome and the retro's start. It makes the
  others in later transactions (a step's start reaching its agent, a dependent task's start after its need is done,
  every notice's delivery) or not at all yet (`rejoin`, `tellAttested`, `confirm`, `startFix`, `runFix`, `afterFix`,
  `nextChange`): dispatch://INFRA-6542/artifact/daemon-moves-md lists each move with its daemon function. A result
  under `all` (the fast check) holds for an implementation that commits every reaction as one transaction. A result under
  `chains+uncoded` (the deeper run) assumes only the two chains of today's daemon, and of the moves it has no code for
  yet, the requirement below. dispatch://INFRA-6542/artifact/report-md gives the measurement of `REDUCE` narrowed to
  those two chains.
  **What it requires of the daemon's future code:** each of `rejoin`, `tellAttested`, `confirm`, `startFix`, `runFix`,
  `afterFix` and `nextChange` must commit in one transaction with the reaction that starts it. If the code commits one
  of them in a later transaction, the deeper run's reading changes: that move joins `REDUCE_CHAINS_UNCODED`.
- **A CI pass that no CI failure can follow lands at the task's last step (R1).** With `REDUCE`, a CI pass for a task
  whose bounds give it no CI failure (`ciPassOnly`: `ciFails` is 0, or `ciTasks` does not name the task) is not offered
  while the task runs, unless nothing else can happen; the step that brings the task to its last group may set the pass
  at once, if that step left the task's head unchanged (`recordStep`), or leave it to come later. Nothing reads a pass
  while its task runs: only the checks past the last step and the close read it, and each write resets it. So each run
  maps to an R1 run through states that differ only in that CI value, with the same monitor verdicts (the step to the
  last group keeps both choices, so the measure's verdict on that step stays too), and every R1 run is a run of the
  unreduced model, with the pass reported just before the step that sets it. `DROP = "reduction-r1"` turns R1 off.
  Witness: `gen/deadends.ts` counts, with TLC, the states where no work can happen with R1 and R2 and without them, on
  INFRA-1232 normal and on `plans/ci_shape_1232_sample.qnt`, each text, with one failed report for each step and every
  other bound 0, and exits 1 when a count differs or a TLC run gives no count; dispatch://INFRA-6542/artifact/report-md
  gives its counts at the head it names.
- **The witness-only flags behind `WITNESS_FLAGS` (R2).**
  `tookHead`, `joinedReturn` and `nextChanged` record the last act for `didTakeHead`, `didJoinedReturn` and `didNextChange`.
  `versionChanged` records whether an accepted version changed the plan or its presence, for `didVersion`.
  These flags change only when `WITNESS_FLAGS` is true.
  Each module that looks for a witness binds it true (`plan_workflow`, `deep`, `sim_deep`, `fault_basis` and the instances of `workflow_test.qnt` and `workflow_rules_test.qnt`).
  A shard module of `gen/families.ts`, which checks no witness, binds it false.
  No guard, runtime decision or property reads the flags.
  With the flags disabled, states that differ only in these observations collapse without changing verdicts.
  Witness: `gen/deadends.ts`, as for R1 (it compares R1 and R2 on, against both off).
- **Plans up to renaming of tasks.** A generated family holds one plan for each class of plans that differ only in the
  names of their tasks (`canonicalise` in `gen/families.ts`). `canonicalise` tries every permutation of the tasks of a
  plan of up to seven tasks. Above 720 permutations that keep the tasks' refined colours, it keeps the refined order,
  which is not proved canonical: a sampled family of larger plans (`sim12`) may then hold two plans of one class.
  Witness: `gen/families.test.ts` maps every renaming of a nested plan to one plan, and the corpus plan INFRA-1232
  normal, canonicalised, is a member of `ci_shape_1232`.
- **Shards.** A family's plans are independent initial states: each state holds its plan, so no two plans share a state,
  and the reduction acts inside one plan's runs. A check of a family split into shards (every n-th plan) explores exactly
  the union of the shards' states, and finds exactly the union of their counterexamples.

##### Bounds

A run has the `Bounds` of `plan_form.qnt`: `k` failures per step, `ciFails` per named task, `cleanups` per attester,
`mergeRefusals` per task, and issue-wide `stops`, `versions` and `defects`.
`MAX_RUNS` is 9, and `commitOf` encodes the step and run in each commit.
`versions` bounds both unchanged-plan restarts and delivery of `Setup.proposals`.
The proposal structure has the separate `versionShape` input bound described above.
Where `measureDecreases` holds, each action lowers the finite completion measure.


##### Historical results

These results measured earlier source, not the final approved model.
Here `approved` means the old runtime text, root version 37.
`variant`, `variant2`, `variant3` and `variant4` name deleted modules and their measured policies.
The first variant kept findings 1, 2 and 6 and removed 3, 4, 5 and 7.
The second added return, retro and CI-stop rules but showed finding 8.
The third decided simultaneous returns together but showed finding 9.
The fourth ended open replays on a return and broke no property over the measured family bounds.
The approved text now states those rules plus the changes described in "The approved text".
The historical traces are on dispatch://INFRA-6542/artifact/plan-workflow-traces-2026-12-07-tar-gz.
dispatch://INFRA-6542/artifact/report-md holds the earlier per-property results and traces of findings 1 to 7.
An older row without a measured commit does not acquire one from the cutover.

The first variant ported the first model's early-start policies from
dispatch://INFRA-3570/artifact/workflow-model-v29-policies-tar-gz.
Its stale-pass replay, readonly cleanup replay, fresh-agent substitution, done-target defects, joined-key serialization,
head notices, input adoption and target-completion rules remain named in the current rule catalog.
It also refused keyed attesters and wait cycles.
The second variant added `v2-return-earlier`, `v2-retro-once` and `v2-ci-stop`.
The third replaced `v2-return-earlier` with `v3-return-together`
(dispatch://INFRA-6542/comment/ad4ee605-d7ce-4ec6-b41a-c360187f6478).
The fourth added `v4-return-ends-replay`
(dispatch://INFRA-6542/comment/33678eaa-e7a5-40f2-ac86-2c18e98e35ee).
None of these historical policies is a separate current runtime text.

###### Historical fast results

The old timeout calculation used the following measurements from a 2-CPU issue pod on 2026-12-07.
The runner took 106.3 s for checks that took 215 to 285 s in the pod.
The old limits used a factor of about 2.5, rounded to minutes, plus 2 minutes for checkout/install or 3 with Java.
`checks` was 6 minutes: typechecks 63.9 s and tests 166.2 s.
`approved` was 5: hold 46.2 s and five violation calls 94.6 s.
`variant` was 9: hold 34.8 s, two simulator calls 46.8 s and 4 minutes for the completion TLC fallback.
At `16be535f`, a violation's TLC took at most 50.4 s and its transpile 35.6 s.
Their scaled sum was 3.6 minutes.
`variant2` was 3 minutes, with a 29.9 s hold.
The provisional `variant3` and `variant4` limits were 3 minutes, with holds of 33 s and 44 s.
`witnesses` was 10: 23 calls of 16.4 to 23.4 s, totaling 432.7 s.
After `variant3` joined the old setup draw, they took 13 to 18 s each, totaling 366 s.
No witness timing after the fourth variant joined was recorded.
`gen` was 5: tests 9.3 s, typecheck 2.1 s and frozen Bun install at most 86.83 s in the week to 2026-12-03
(`.github/ci-notes/ci.md`, "The Claude Envoy frozen Bun install budget").
These are historical timings and limits, not final-head budgets.

Which `violate` properties each text's leg breaks and which it keeps is this run's own result at its seed and bounds:

| Leg | Breaks (each alone, `violation`) | Keeps (in the hold run, `ok`) | Measured by |
| --- | --- | --- | --- |
| `approved` | `attestedMerge`, `onlyAllowedStarts`, `oneRetroPerMerge`, `completion`, `noSilentStuck` | none | the simulator on `fast_approved.qnt` in the issue pod on 2026-12-07, seed `0x6542`, 2,000 samples, 30 steps: each run alone gave `violation` |
| `variant` | `oneRetroPerMerge`, `completion` | `attestedMerge`, `onlyAllowedStarts`, `noSilentStuck` | the simulator on `fast_variant.qnt`, the same seed and bounds: `oneRetroPerMerge` gave `violation`, the three kept ones `ok` each alone and `ok` with the hold properties; `completion` gave `ok` there (and at 10,000 samples), and TLC breaks it on the setup `done-target-restart-variant` (dispatch://INFRA-6542/artifact/report-md@v3, "ci, variant"), so its step passes `--tlc-fallback`, and passes only on TLC's exit 12 where the simulator gives `ok` |
| `variant2` | none | `attestedMerge`, `onlyAllowedStarts`, `oneRetroPerMerge`, `completion`, `noSilentStuck` | the simulator on `fast_variant2.qnt`, the same seed and bounds: each gave `ok` alone and with the hold properties |
| `variant3` | none | `attestedMerge`, `onlyAllowedStarts`, `oneRetroPerMerge`, `completion`, `noSilentStuck` | the simulator on `fast_variant3.qnt`, the same seed and bounds, in the issue pod on 2026-12-07: the hold run of the 16 `hold` properties with the five gave `ok` (33 s), and each of the five alone gave `ok` (25 s to 32 s each); `ok` is a sample with no trace, not a proof that none exists |
| `variant4` | none | `attestedMerge`, `onlyAllowedStarts`, `oneRetroPerMerge`, `completion`, `noSilentStuck` | the simulator on `fast_variant4.qnt`, the same seed and bounds, in the issue pod on 2026-12-07: the hold run of the 16 `hold` properties with the five gave `ok` (44 s), and each of the five alone gave `ok` (28 s to 31 s each); `ok` is a sample with no trace, not a proof that none exists |

###### Findings

Findings 1 to 7 describe the old approved text.
Their current `v37` tests in `workflow_test.qnt` are:

| Finding | Plan | Test and reduced counterpart |
| --- | --- | --- |
| 1 | `stale` | `forwardReturnFindingTest`, `forwardReturnReducedFindingTest` |
| 2 | `independent` | `secondRetroFindingTest`, `secondRetroReducedFindingTest` |
| 3 | `mergeCycle` | `mergeWaitCycleFindingTest`, `mergeWaitCycleReducedFindingTest` |
| 4 | `stale` | `staleAttestationFindingTest`, `staleAttestationReducedFindingTest` |
| 5 | `ineligible` | `keyedAttesterFindingTest`, `keyedAttesterReducedFindingTest` |
| 6 | `stopped` | `ciWithoutFixFindingTest`, `ciWithoutFixReducedFindingTest` |
| 7 | `multitarget` (`doneTargetRestart`) | `doneTargetRestartFindingTest`, `doneTargetRestartReducedFindingTest` |

The narrative below retains the historical variant test and fixture names.
They refer to the measured revisions, not executable variants at the current head.
Current approved-text tests are named in "The approved text".

1. **A return to a later step** (`onlyAllowedStarts`; approved text and variant; variant2 states a candidate rule,
   `v2-return-earlier`). In a task whose testing step comes before its implementation step (a red test first, plan
   `stale`), a failed test returns the task to its last implementation step (R24), which is later than the failed
   step; R7 returns a task only to an earlier step. The implementation step then starts though the step before it
   failed. Variant2's `v2-return-earlier` returns a failed attestation only to an implementation step at or before the
   failed step, and where there is none lets the task go on with the failed step to run again after the
   implementation (`variant2ReturnEarlierTest`).
2. **Two retros for one merge** (`oneRetroPerMerge`; approved text and variant; variant2 states a candidate rule,
   `v2-retro-once`). The last step starts the merger and the retro together (R13). When GitHub refuses the merge, the
   task returns, its last step passes again and starts a second retro; one merge has two retros (in
   `plan_workflow.qnt`, setups `retro-refused` in `approved` and `retro-refused-variant` in `variant`, both reduced on
   plan `independent` with one refused merge). Variant2's `v2-retro-once` starts a task's retro once, so the second pass
   of the last step starts the merger alone (`variant2RetroOnceTest`).
3. **Waits in a circle** (`completion`; variant refuses it, F-D). Two tasks merge by themselves, and each is attested by
   a task that needs both (plan `merge-cycle`): an attester of one waits for the other's merge to start (R7), and each
   merge waits for its own attester (R13).
4. **A stale pass that nothing runs again** (`completion`; variant fixes it, F-A). A pass read before a later write (a
   test before the implementation commit, or a reviewer's pass before a tester's cleanup in the same group) does not hold
   the task's head; R7 needs a current pass, and no rule runs the step again.
5. **An attester keyed to the implementer** (`completion`, `noSilentStuck`; variant refuses it, F-B, and substitutes a
   fresh agent). R14 admits a task whose tester has its implementer's key when a reviewer is independent; R26 bars the
   tester from passing, R7 needs both passes, and the task waits with nobody told.
6. **A failed CI check on a task with no implementation step** (`completion`; approved text and variant; variant2
   states a candidate rule, `v2-ci-stop`). R7a starts no fix there and tells the owner; the task waits for a CI pass
   that no step can make. Variant2's `v2-ci-stop` stops the task there and tells its owner, so the run ends with the
   task stopped and its owner told (`variant2CiStopTest`).
7. **A done target failed again** (`attestedMerge`; approved text). An attester that fails a task that is already done
   returns nothing (R7: a done task does not return) and loses its pass on it (R24). Alone, its own task stops and its
   owner is told. Once a stopped attesting task is started again by a later version (R16), it breaks `attestedMerge`.
   On `done-target-restart` (two implementation tasks and a tester that needs both), the tester passes both, task 0
   becomes done, the owner stops and restarts the tester, the restarted tester fails both, task 0 stays done without the
   tester's pass, task 1 returns and passes again, and the tester's task merges task 0's work with no current pass. In
   `plan_workflow.qnt`, `done-target-refused` reaches the same break with fewer choices (one implementation task, one
   tester, and two empty sub-owners, with no owner stops and one refused merge): a refused merge stops the tester, a
   later version restarts it while keeping its pass on done task 0, the restarted tester fails task 0 and drops its pass,
   and the merging sub-owner (needing task 0) merges task 0's work with no current pass. The variant records the failure
   as a defect of the issue and keeps the pass (F-C).
8. **Two returns that land on one task** (`onlyAllowedStarts` and `completion` over R4's family; `variant2`;
   `variant3` states a candidate rule, `v3-return-together`). On the family's plan `p6031` (`returnsTogether` in
   `examples.qnt`: task 0 a tester alone that needs tasks 1 and 2, and so attests task 1; task 1 an implementer, a
   tester and an implementer; task 2 one step of the owner), at the family's bounds (one failed report for each step,
   every other count 0, the scope `chains+uncoded`), Quint's simulator breaks `onlyAllowedStarts` in `variant2` in a
   trace of 29 states. Task 1's second implementer fails back to its tester's group, the tester passes again, the
   implementer pushes and task 1's last step passes; task 0 starts, and task 1's tester runs again on the new commit
   (`confirm`). Task 0's tester fails task 1, then task 1's own tester fails it, and the one settle of both groups (R25)
   returns task 1 twice, each return alone: to its first implementer for its own tester's failure (`v2-return-earlier`,
   `ownReturn`), and to its last implementer for task 0's (R24, `resetTarget`), which resets only the steps from the
   last implementer on, so that both implementation steps of task 1 are `Ready` at once (`returnsTogetherFindingTest`,
   and reduced, `returnsTogetherReducedFindingTest`). TLC breaks `onlyAllowedStarts` on shard 15 of the family over
   405,029 states and `completion` over 951,005 states, each on `p6031`, in `variant2`
   (dispatch://INFRA-6542/comment/189817be-5b75-4d8e-9c3f-251477967bfe). `variant3`'s `v3-return-together` decides the
   two returns together: task 1 goes back to its first implementer, the earlier step that they name, and every later
   step is reset, so that the first implementer alone is `Ready`; task 1 runs again, task 0's tester reads it again and
   task 0 merges (`variant3ReturnTogetherTest`). Quint's simulator on `p6031` alone at the family's bounds, seed
   `0x6542`, 2,000 samples and 30 steps, each `violate` property alone, in the issue pod on 2026-12-07: in `variant3`,
   `ok` for each of the five (93 s to 106 s each); in `variant2`, `violation` for `onlyAllowedStarts` (82 s) and `ok`
   for the other four, `completion` among them, which TLC breaks there: `ok` is a sample with no trace, not a proof
   that none exists. TLC breaks `completion` in `variant3` on `p6031` alone (finding 9).
9. **A return that lands on a task while a replay of its stale pass is open** (`completion` over R4's family;
   `variant3`, and `variant` too; `variant4` states a candidate rule, `v4-return-ends-replay`). On the family's plan
   `p6031` alone at the family's bounds (finding 8), TLC breaks `completion` in `variant3` in a trace of 41 states,
   over 7,901 distinct states, in build Job `infra6542-v3p-v5bnf` from the throwaway commit `ec2cbc23`, where the 16
   `hold` properties held together over 13,520 distinct states, and so did `attestedMerge`, `onlyAllowedStarts`,
   `oneRetroPerMerge` and `noSilentStuck`, each alone. Task 1 (implementer, tester, implementer) passes its last step,
   and a replay of its own tester's stale pass (`confirm`) puts it back to its tester (state 18 of the trace). The
   tester fails (20), and task 1 does its work again (21 to 31). A second replay puts the tester `Ready` at the new
   head (32). Task 0's tester, which started on the old head, then fails task 1 (33), and that settle (34) sends task
   1 back to its last implementation step (R24, `resetTarget`), whose `enter` resets only the steps from that step on:
   the replayed tester stays `Ready`, outside the task's group. Once task 1's last implementation step passes (36)
   and the task reaches `Last`, no act can finish the issue: `canAcquire` needs `Run`, `staleStep` needs the tester
   `Reported`, and `attestedAt` finds no pass of the tester at the head. The break comes from the replay and R24's
   return, not from `variant3`'s rule: TLC on `p6031` alone in `variant`, bound the same way (build Job
   `infra6542-v1p-tcg5r`, throwaway commit `b2580aad`, 11,979 distinct states), held the 16 `hold` properties
   together, and `attestedMerge`, `oneRetroPerMerge` and `noSilentStuck`; it broke `onlyAllowedStarts` in a trace of 9
   states (finding 1, the return to a later step), and `completion` in a trace of 35 states whose last state has the
   shape of `variant3`'s: task 1 `Last` at position 3 with its tester, step 2, `Ready`; task 0 `Last`; task 2 `Done`.
   `variant4`'s `v4-return-ends-replay` (R7, R24), as the root's architect decided
   (dispatch://INFRA-6542/comment/33678eaa-e7a5-40f2-ac86-2c18e98e35ee), ends the replay at the return: the replayed
   tester goes back to its report, with its old pass, so once task 1 has passed its last step again `staleStep` takes
   the stale pass and a replay runs the tester at the head that holds the rework; task 0's tester reads task 1 again
   (`rejoin`), both tasks are done and the issue closes (`variant4ReturnEndsReplayTest`, the trace's acts with the
   rule). With the rule dropped, `variant4` runs as `variant3`, and the trace's acts break `completion`
   (`returnEndsReplayTest`, unreduced; `returnEndsReplayReducedTest`, under `chains+uncoded`; and
   `v4ReturnEndsReplayDeepTest`, from the fixture `returns-together-variant4`). Quint's simulator on `p6031` alone at
   the family's bounds, seed `0x6542`, 2,000 samples and 30 steps, each property alone, in the issue pod on
   2026-12-07: in `variant4`, `ok` for each of the five `violate` properties (97 s to 114 s each); in `variant3`, `ok`
   for `onlyAllowedStarts` (108 s), as before. `ok` is a sample with no trace, not a proof that none exists: TLC breaks
   `completion` in `variant3`, where the simulator gave `ok`. TLC on `p6031` alone in `variant4` at the family's bounds
   (build Job `infra6542-v4p-tbx27`, throwaway commit `55186869`) held the 16 `hold` properties together, and each of
   the five `violate` properties alone, over 13,520 distinct states, each run in 158 s to 260 s. Over the family, each
   of the five held on all 16 shards (the shard row of `variant4` in [Historical deep results](#historical-deep-results)). The control run is TLC on
   `p6031` alone in `variant4` with `DROP = "v4-return-ends-replay"` (build Job `infra6542-v4ctl-h4hrt`, throwaway
   commit `20382807`, which adds only that module). It broke `completion` in a trace of 41 states over 7,990 distinct
   states, in 8 s of TLC. The last state of that trace is the last state of `variant3`'s 41-state trace in every field
   compared: the task phases `Last`, `Last` and `Done`, step 2 `Ready` and every other step `Reported`, the same
   failure counts and positions, the notice `attestation-failed` on task 1, and the issue open
   (dispatch://INFRA-6542/comment/b5eeeee7-aabc-4ecc-b99f-5835432c0e41). So at the family's bounds `variant4` holds
   every property over the family, and its rule removes the break.

These comparisons led to root version 40, which is approved.
They remain evidence at their measured commits.
They do not prove the changed approved model.
dispatch://INFRA-6542/artifact/report-md gives the earlier per-property results at its named heads.

###### Historical deep results

The table retains each former part's measured result and any fields that were still provisional.
Deleted module names identify the measured input.
They are not execution instructions.
The `SHARD_KEEPS` and `SHARD_TEXTS` references in historical rows describe those commits, not today's approved-only lists.

| Part and module | Text | Breaks (each alone, `violation`) | Keeps (in the one run, `ok`) | Measured by |
| --- | --- | --- | --- | --- |
| setups, `deep_approved.qnt` | `approved` | `attestedMerge`, `onlyAllowedStarts`, `oneRetroPerMerge`, `completion`, `noSilentStuck` | none | TLC, build Job `infra6542-setups-approved-88sw5` at `0fdebe00` (branch `infra-6542-measure2`), through that commit's script of one TLC run, whose run the `tlc` kind of `quint-check.sh` makes with the same arguments: the `hold` run held over 110,855 states in 83 s, and each `violate` run broke (388 to 27,501 states, 2 to 21 s), each with its `-dumpTrace json` file |
| setups, `deep_variant.qnt` | `variant` | `oneRetroPerMerge`, `completion` | `attestedMerge`, `onlyAllowedStarts`, `noSilentStuck` | the same, build Job `infra6542-setups-variant-c8dlf`: the `hold` run held over 104,959 states in 89 s; `onlyAllowedStarts` alone held over the same 104,959 states, since no variant setup reaches finding 1; `oneRetroPerMerge` and `completion` broke, each with its trace |
| setups, `deep_variant2.qnt` | `variant2` | none | `attestedMerge`, `onlyAllowedStarts`, `oneRetroPerMerge`, `completion`, `noSilentStuck` | the same, build Job `infra6542-setups-variant2-hrxjh`: the `hold` run held over 45,363 states in 45 s |
| setups, `family_1232_approved.qnt` | `approved` | `completion` | `attestedMerge`, `onlyAllowedStarts`, `oneRetroPerMerge`, `noSilentStuck` | TLC, exhaustive (dispatch://INFRA-6542/comment/052607c6-6b92-4f6a-b8e1-66c0bd59761c), and TLC as above in build Job `infra6542-setups-approved-88sw5`: the `hold` run held and `completion` alone broke, with its trace |
| setups, `family_1232_variant.qnt` | `variant` | none | `attestedMerge`, `onlyAllowedStarts`, `oneRetroPerMerge`, `completion`, `noSilentStuck` | TLC, exhaustive, as above, and TLC as above in build Job `infra6542-setups-variant-c8dlf`: the `hold` run held over 21,640 states in 20 s |
| setups, `family_1232_variant2.qnt` | `variant2` | none | `attestedMerge`, `onlyAllowedStarts`, `oneRetroPerMerge`, `completion`, `noSilentStuck` | TLC, exhaustive, as above, and TLC as above in build Job `infra6542-setups-variant2-hrxjh`: the `hold` run held over 21,640 states in 21 s |
| setups, `deep_variant3.qnt` | `variant3` | `completion` | `attestedMerge`, `onlyAllowedStarts`, `oneRetroPerMerge`, `noSilentStuck` | TLC, build Job `infra6542-su-variant3-fwjhl` from the throwaway commit `55186869`: `attestedMerge`, `onlyAllowedStarts`, `oneRetroPerMerge` and `noSilentStuck` each held alone over 59,119 states (129 s to 138 s), and `completion` broke alone over 34,678 states in 82 s, with its trace |
| setups, `family_1232_variant3.qnt` | `variant3` | none | `attestedMerge`, `onlyAllowedStarts`, `oneRetroPerMerge`, `completion`, `noSilentStuck` | the same, build Job `infra6542-su-variant3-fwjhl` from `55186869`: the hold run of the 16 `hold` properties with all five held over 21,640 states in 31 s, and each of the five held alone (30 s to 31 s) |
| setups, `deep_variant4.qnt` | `variant4` | none | `attestedMerge`, `onlyAllowedStarts`, `oneRetroPerMerge`, `completion`, `noSilentStuck` | TLC, build Job `infra6542-su-variant4-rcgrp` from the throwaway commit `55186869`: the hold run of the 16 `hold` properties with all five held over 58,744 states in 34 s, and each of the five held alone (31 s to 34 s) |
| setups, `family_1232_variant4.qnt` | `variant4` | none | `attestedMerge`, `onlyAllowedStarts`, `oneRetroPerMerge`, `completion`, `noSilentStuck` | the same, build Job `infra6542-su-variant4-rcgrp` from `55186869`: the hold run of the 16 `hold` properties with all five held over 21,640 states in 13 s, and each of the five held alone (12 s to 13 s) |
| setups, `shards/p662_approved.qnt` | `approved` | `onlyAllowedStarts` | none: breaks alone | Shard 6 at `4bbed013`, Job `infra6542-fam-b2s6-cvglv`: broke after 9,672 states. Plan-alone TLC remained unmeasured. Trace: dispatch://INFRA-6542/comment/189817be-5b75-4d8e-9c3f-251477967bfe and the historical trace archive. |
| setups, `shards/p6406_approved.qnt` | `approved` | `noSilentStuck` | none: breaks alone | The same shard and commit: broke after 219,567 states. Plan-alone TLC remained unmeasured. Trace: the same comment and archive. |
| setups, `shards/p6031_variant.qnt` | `variant` | `onlyAllowedStarts`, `completion` | none, as above | TLC on `p6031` alone, build Job `infra6542-v1p-tcg5r` from the throwaway commit `b2580aad` (11,979 states; finding 9): `onlyAllowedStarts` broke in 9 states and `completion` in 35 states |
| setups, `shards/p6031_variant2.qnt` | `variant2` | `onlyAllowedStarts`, `completion` | none: breaks alone | Shard 15 at `9e10eef6`, Job `infra6542-fam-v2s15-8r7zn`: broke after 405,029 and 951,005 states respectively. Plan-alone simulator: 29-state wrong-start trace, finding 8. Plan-alone TLC remained unmeasured. Traces: dispatch://INFRA-6542/comment/189817be-5b75-4d8e-9c3f-251477967bfe and the historical trace archive. |
| setups, `shards/p6031_variant3.qnt` | `variant3` | `completion` | none, as above | TLC on `p6031` alone, build Job `infra6542-v3p-v5bnf` from the throwaway commit `ec2cbc23` (finding 9): `completion` broke in a trace of 41 states over 7,901 distinct states |
| shard, `shards/approved_<n>.qnt` | `approved` | none alone | `attestedMerge`, `oneRetroPerMerge` | TLC, exhaustive, in build Jobs of 4 CPUs from the throwaway commit `55d12270`: each of the 16 shards held this list with the 16 `hold` properties, over 940,673 to 1,532,016 states in 1,107.8 s to 3,154.4 s (dispatch://INFRA-6542/comment/0a48321f-57d2-456c-8d21-048488487f66); the family's plan `p662` breaks `onlyAllowedStarts` and `p6406` breaks `noSilentStuck` (dispatch://INFRA-6542/comment/189817be-5b75-4d8e-9c3f-251477967bfe). Each shard's one run checks the list that `SHARD_KEEPS` of `gen/families.ts` names for the text |
| shard, `shards/variant4_<n>.qnt` | `variant4` | none alone | `attestedMerge`, `onlyAllowedStarts`, `oneRetroPerMerge`, `completion`, `noSilentStuck` | TLC, exhaustive, in build Jobs of 4 CPUs from the throwaway commit `55186869`, 2026-12-07: the one run of the 16 `hold` properties with `attestedMerge`, `oneRetroPerMerge` and `noSilentStuck` held on each of the 16 shards, over 1,728,408 to 3,271,988 distinct states, in 1,320 s to 6,428 s (Jobs `infra6542-v4s<n>-*`). `onlyAllowedStarts` alone held on each of the 16 shards, in 1,286 s to 6,460 s, and `completion` alone held on each of the 16, in 1,596 s to 6,694 s (Jobs `infra6542-v4o<n>-*`). Each such run checked the same states as its shard's kept-list run. So `SHARD_KEEPS` of `gen/families.ts` names all five for `variant4`, the measured list (dispatch://INFRA-6542/comment/661749b1-ed35-41ef-b811-2ad8bcc7ed89). `variant4` takes the place of `variant3` (`SHARD_TEXTS`), in which `p6031` breaks `completion` (finding 9). The 16 shards of `variant3` were measured before `variant4` took its place, from the throwaway commits `ec2cbc23` (kept list) and `75401983` (one property alone). The 16 `hold` properties with `attestedMerge`, `oneRetroPerMerge` and `noSilentStuck` held on each of the 16, over 1,860,108 to 3,742,241 distinct states, in 1,750 s to 5,362 s. `onlyAllowedStarts` alone held on each of the 16, in 1,932 s to 4,935 s. `completion` alone broke on each of the 16, each time on a plan of that shard, in traces of 29 or 30 states, after 786,608 to 1,003,747 distinct states, in 880 s to 1,445 s. The last state of each trace has the shape of finding 9 (dispatch://INFRA-6542/comment/902aafcd-9969-4018-9b2c-574013b60602). The 16 shards of `variant2` held `attestedMerge`, `oneRetroPerMerge` and `noSilentStuck` with the 16 `hold` properties in TLC, in build Jobs of 4 CPUs from the throwaway commit `c148bbc1`, over 1,860,108 to 3,760,945 states in 1,991.5 s to 5,983.5 s (dispatch://INFRA-6542/comment/0a48321f-57d2-456c-8d21-048488487f66), where `p6031` breaks `onlyAllowedStarts` and `completion` (finding 8) |
| corpus, `corpus_INFRA_4681_normal_approved.qnt`, `corpus_INFRA_3193_normal_approved.qnt`, `corpus_INFRA_3585_normal_approved.qnt` | `approved` | none alone | none | the text's kept set ([Historical fast results](#historical-fast-results)), which a corpus part keeps; TLC's run of the `hold` properties held on each plan alone (corpus README); on INFRA-3585 normal, the 16 `hold` properties held over 903,040 states in 885.7 s in TLC on a build Job of 4 CPUs, `infra6542-m3585n-approved-xqp7k`, from the throwaway commit `89909839` |
| corpus, `corpus_INFRA_4681_normal_variant.qnt`, `corpus_INFRA_3193_normal_variant.qnt`, `corpus_INFRA_3585_normal_variant.qnt` | `variant` | none alone | `attestedMerge`, `noSilentStuck` | as above; on INFRA-3585 normal, over 12,616,586 states in 18,132.3 s, build Job `infra6542-m3585n-variant-2qhhq`. So its leg's `timeout-minutes` is 360, GitHub's limit for a job: GitHub's runner takes 0.73 to 0.79 of a build Job's time (dispatch://INFRA-6542/spec at version 26, Design), about 13,200 to 14,300 s here, and a part whose doubled time passes 6 hours takes the limit itself, about 1.5 times its time (dispatch://INFRA-6542/comment/ed03ce48-481d-459c-9428-c151ae7016ee) |
| corpus, `corpus_INFRA_4681_normal_variant2.qnt`, `corpus_INFRA_3193_normal_variant2.qnt`, `corpus_INFRA_3585_normal_variant2.qnt` | `variant2` | none alone | `attestedMerge`, `onlyAllowedStarts`, `oneRetroPerMerge`, `completion`, `noSilentStuck` | as above; on INFRA-3585 normal, over 12,616,586 states in 11,276.7 s, build Job `infra6542-m3585n-variant2-bcdd4` |
| corpus, `corpus_INFRA_4681_normal_variant3.qnt`, `corpus_INFRA_3193_normal_variant3.qnt` | `variant3` | none alone | `attestedMerge`, `onlyAllowedStarts`, `oneRetroPerMerge`, `completion`, `noSilentStuck` | TLC from the throwaway commit `55186869`: INFRA-4681 normal held all 21 properties over 309,620 states in 1,066 s (build Job `infra6542-cq-infra4681n-variant3-4shmg`); INFRA-3193 normal held all 21 over 462,727 states in 551 s (build Job `infra6542-cq-infra3193n-variant3-w2h84`) |
| corpus, `corpus_INFRA_3585_normal_variant3.qnt` | `variant3` | none | all five | At `55186869`, all 21 properties held over 12,616,586 distinct states in 11,286 s of TLC. Job `infra6542-cq-infra3585n-variant3-xktww`. Logs: dispatch://INFRA-6542/artifact/plan-workflow-3585-variants-55186869-tar-gz. |
| corpus, `corpus_INFRA_4681_normal_variant4.qnt`, `corpus_INFRA_3193_normal_variant4.qnt` | `variant4` | none alone | `attestedMerge`, `onlyAllowedStarts`, `oneRetroPerMerge`, `completion`, `noSilentStuck` | TLC from the throwaway commit `55186869`: INFRA-4681 normal held all 21 properties over 309,620 states in 1,023 s (build Job `infra6542-cq-infra4681n-variant4-rrrb9`); INFRA-3193 normal held all 21 over 462,727 states in 1,998 s (build Job `infra6542-cq-infra3193n-variant4-fzkl7`) |
| corpus, `corpus_INFRA_3585_normal_variant4.qnt` | `variant4` | none | all five | At `55186869`, all 21 properties held over 12,616,586 distinct states in 20,116 s of TLC. Job `infra6542-cq-infra3585n-variant4-9thj7`. Logs: dispatch://INFRA-6542/artifact/plan-workflow-3585-variants-55186869-tar-gz. |
| simulator, `sim_deep_approved.qnt` | `approved` | `attestedMerge`, `onlyAllowedStarts`, `oneRetroPerMerge`, `completion`, `noSilentStuck` | none | provisional, as the setups' part |
| simulator, `sim_deep_variant.qnt` | `variant` | `onlyAllowedStarts`, `oneRetroPerMerge`, `completion` | `attestedMerge`, `noSilentStuck` | provisional, as above |
| simulator, `sim_deep_variant2.qnt` | `variant2` | none | `attestedMerge`, `onlyAllowedStarts`, `oneRetroPerMerge`, `completion`, `noSilentStuck` | provisional, as above |
| simulator, `sim_deep_variant3.qnt` | `variant3` | none | `attestedMerge`, `onlyAllowedStarts`, `oneRetroPerMerge`, `completion`, `noSilentStuck` | the simulator on `sim_deep_variant3.qnt` in the issue pod on 2026-12-07, seed `0x6542`, 2,000 samples, 60 steps: the hold run of the 16 `hold` properties with the five gave `ok` (121 s), and each of the five alone gave `ok` (107 s to 118 s each); `ok` is a sample with no trace, not a proof that none exists |
| simulator, `sim_deep_variant4.qnt` | `variant4` | none | `attestedMerge`, `onlyAllowedStarts`, `oneRetroPerMerge`, `completion`, `noSilentStuck` | the simulator on `sim_deep_variant4.qnt` in the issue pod on 2026-12-07, seed `0x6542`, 2,000 samples, 60 steps: the hold run of the 16 `hold` properties with the five gave `ok` (115 s), and each of the five alone gave `ok` (106 s to 113 s each); `ok` is a sample with no trace, not a proof that none exists |

At `9e10eef6`, INFRA-1232 normal was also checked alone at the family's bounds:

| Historical text | Result | Build Job and trace |
| --- | --- | --- |
| old `approved` | `completion` broke in 39 states after 11,111 distinct states searched. Each other formerly violate property held alone over 16,344 states. | `infra6542-fam-a2-9nhqc`. Trace: dispatch://INFRA-6542/comment/052607c6-6b92-4f6a-b8e1-66c0bd59761c. |
| `variant` | All 21 properties held together over 21,640 distinct states. | `infra6542-fam-a-swgpw`. |
| `variant2` | All 21 properties held together over 21,640 distinct states. | The same source report. |

The simulator found no break there at seed `0x6542`, 2,000 samples and 30 steps.
The exhaustive completion trace was longer than that sampled step bound.

The sixteen historical `variant3` shard counterexamples of `completion` were measured at `75401983`.
Each trace is in dispatch://INFRA-6542/artifact/plan-workflow-traces-2026-12-07-tar-gz.
The archive also holds `ec2cbc23`'s 41-state `p6031` trace and `b2580aad`'s two `p6031` traces.
The per-shard plans and trace lengths are:

| Shard | Plan | Trace states | Shard | Plan | Trace states |
| --- | --- | --- | --- | --- | --- |
| 0 | `p6480` | 29 | 8 | `p10680` | 29 |
| 1 | `p6417` | 29 | 9 | `p6425` | 29 |
| 2 | `p6434` | 30 | 10 | `p6458` | 29 |
| 3 | `p10771` | 29 | 11 | `p10763` | 29 |
| 4 | `p6500` | 29 | 12 | `p6508` | 29 |
| 5 | `p5957` | 30 | 13 | `p6397` | 29 |
| 6 | `p5766` | 30 | 14 | `p10638` | 29 |
| 7 | `p6375` | 29 | 15 | `p9855` | 30 |

###### Provisional v40 evidence before the final head

The `p6031` pilot ran at `e2ae34501c077aeba0025a87796b54fe8a9afa8e`, using model `fc0f3644`.
It used four TLC workers and a 12 GiB heap in Job `infra6542-v40p-b9jng`.
It predates the later-version refusal change and is not final-head evidence.

| Pilot input | Result | Trace and search |
| --- | --- | --- |
| Approved text, all 21 properties | Held over 33,244 distinct states. TLC exit 0, 26 s. | No counterexample. |
| Drop `v4-return-ends-replay`, `completion` alone | Broke. TLC exit 12, 10 s. | 42-state trace, 11,624 distinct states searched. Task 0 `Merging`, task 1 `Last`, task 2 `Done`. Task 1's replayed tester remained `Ready` outside its group, and the issue was open. |
| Drop `v3-return-together`, `onlyAllowedStarts` alone | Broke. TLC exit 12, 1 s. | 10-state trace, 82 distinct states searched. |

Full log: dispatch://INFRA-6542/artifact/plan-workflow-v40-p6031-pilot-log.
The 42-state pilot is separate from the historical 41-state `variant3` trace at `ec2cbc23`.
Approved Verification v27 requires the stranded-replayed-tester condition at the final head, not a fixed trace length.

The version change and the replay fix are integrated at `e8200296`.

For `VERSIONS=0`, a reading of the source at `e8200296` gives this argument, not a measurement:

- A setup with no version budget or no proposals starts with `slots` and `versions` at `[]` and `versionChanged` false.
  `initSetup` derives the same facts and runtime maps as at `81e94ca5`.

- The slot-count guard of `initSetup` holds with no reserved task, and its parent guard is skipped.

- `canProposeVersion` is false, `retainSlots` returns the result of `normalize` unchanged, and the three version monitors record nothing.

- `family_1232_approved.qnt` differs from `81e94ca5` only by the three version exports: 2,296 bytes at `81e94ca5` and 2,426 bytes at `e8200296`.

- The replay fix changes the source of `groupReturn`, `settleGroup` and `settle`.
  `settleGroup` alone keeps its earlier effect.
  Only a `settle` that combines a task's own failed replay with an external return to that task can now choose another step.

So, apart from that settlement, the erasure of the constant fields `slots` and `versionChanged` should give the `81e94ca5` transition system.
This is an inference, not an exhaustive TLC comparison or a claim of identical compiled output.
The version fixtures also change the setup union and the simulator's seeded choices, so earlier setup counts, sampled traces and timings do not transfer.

No old `VERSIONS=0` measurement transfers to `e8200296` without a final-head `p6031` comparison.
That run must give the 33,244 distinct states measured at `81e94ca5`, and both dropped-rule controls must still break.
That comparison remains pending.
The setups run with later versions must be measured again.

The family run at `81e94ca5` found a defect of the approved model at an intermediate head.
It is a finding at that head, not a final-head result.
The 16 shards of `ci_shape_1232` ran as ordinary hold runs with `DROP = ""`, not as planted-fault controls.
Each run had one failed report per step, and stops, versions, failed CI results and every other environment budget at zero.
Fifteen shards broke `onlyAllowedStarts`, each in a trace of 22 states.
Shard 6 gave no model result: its Job used up two failed pods, and the recovered log holds startup output only.
No family pass is recorded at that head.

| Shard | Failing plan | Distinct states before the break |
| --- | --- | --- |
| 0 | `p7056` | 435,536 |
| 1 | `p10881` | 439,524 |
| 2 | `p7026` | 433,686 |
| 3 | `p7027` | 433,165 |
| 4 | `p7028` | 399,871 |
| 5 | `p7429` | 425,718 |
| 7 | `p7255` | 445,844 |
| 8 | `p6744` | 415,553 |
| 9 | `p6745` | 419,218 |
| 10 | `p6618` | 436,426 |
| 11 | `p6619` | 412,953 |
| 12 | `p6620` | 395,688 |
| 13 | `p6621` | 429,131 |
| 14 | `p6878` | 443,666 |
| 15 | `p7055` | 429,481 |

Logs and TLC traces: dispatch://INFRA-6542/artifact/plan-workflow-shard-counterexamples-81e94ca5-tar-gz.

The cause was in the model, not in the words of version 40.
At `81e94ca5`, `settleGroup` advanced a failed replay to its next group where no implementation step came before the failed step.
`groupReturn` left out that destination, and `settle` used `groupReturn` to combine a task's own return with an external return in one settlement.
In `p7056`, task 1 has a Test, an Other and an Impl step.
Its replayed Test step and task 0's Test step both failed task 1 at one head.
One settlement made task 1's Other step at position 1 Ready, then applied the external return at position 2.
Both the Other and the Impl step were then Ready while the task's position was 2.
In `p6621` the middle step is an Impl step, and the same defect occurs.
Commit `133718cd` fixes it: `groupReturn` now gives both calculations the earlier step ("The approved text").

###### Historical corpus cutoff measurements

These measurements explain the former placement of the corpus plans.
Current CI retains three standalone corpus parts and INFRA-1232 normal in `deep.qnt`.
The other ten plans run in `sim_deep.qnt`, but their final approved-text exhaustive bounds remain unmeasured.
The old timeouts do not establish the new model's corpus cutoff.
dispatch://INFRA-6542/artifact/report-md, "Corpus plans in the deeper run's TLC stage", gives the historical runs:

- **INFRA-4681 normal and INFRA-3193 normal.** Added to `deep.qnt` as two setups (both texts, one failed report for
  each step and every other bound 0), at `5c0d7582`, the hold run ends in 1,113 s (739,723 states) and 1,648 s
  (904,374 states). Alone, each ends (corpus README), so each is a corpus part of the deep run, alone in each text.
- **INFRA-3585 normal.** Added the same way, the hold run does not end within 3,600 s (2,831,761 states by then).
  Alone, its run of the 16 `hold` properties ends in each text (at `89909839`: 903,040 states in 885.7 s for the
  approved text, 12,616,586 states in 18,132.3 s for the variant and in 11,276.7 s for the second variant), so it is a
  corpus part of the deep run too, alone in each text.
- **The other ten plans.** TLC's hold run does not end within 1,800 s, with one failed report for each step and every
  other bound 0, for at least one text, alone, with no fixture beside it (corpus/README.md gives the states). That is
  the first reading. In the later reading, TLC's run of the 16 `hold` properties with the text's kept `violate`
  properties, on each of the ten plans alone, one failed report for each step and every other bound 0, bounded at
  27,000 s, in build Jobs of 4 CPUs from the throwaway commit `229aeac5` (started 2026-12-07 11:58Z), did not end in
  any of the approved text, `variant` and `variant2`. Each of the 30 runs stopped at the bound (exit 124 of
  `timeout`). Each run's queue of states to search still grew over its last hour, except INFRA-2043 speed in the
  approved text: its queue fell from 1,847,367 to 1,780,433, and it had 22,018,340 distinct states at its last line.
  Those runs did not fit a six-hour part at that revision.
  Their pending searches are not passes or evidence for the changed approved model.
  Logs: dispatch://INFRA-6542/artifact/plan-workflow-corpus-27000s-2026-12-07-tar-gz at version 2
  (dispatch://INFRA-6542/comment/b5eeeee7-aabc-4ecc-b99f-5835432c0e41).
  The 10 `variant3` and 10 `variant4` Jobs from `9113348b`, started 2026-12-07 19:52Z, were stopped.
  They produced no completed bound measurement.
  They are neither timeouts nor passes.

With `deep.qnt`'s own bounds (one refused merge for each task and one defect), the hold run with INFRA-4681 normal,
INFRA-3193 normal or INFRA-3585 normal added does not end within 3,600 s.

###### Historical run sizing

- **The fast check.** To reach the two `violate` properties that only TLC found before without raising the simulator's
  30 steps, `examples.qnt` `WITNESSES` adds three reduced setups (`retro-refused` and `retro-refused-variant` for
  `oneRetroPerMerge`, and `done-target-refused` for `attestedMerge`) and `plan_workflow.qnt`'s `init` weights its setup
  draw (`WEIGHTS`, storing no weight in state so TLC starts from the same setups). At seed `0x6542`, 2,000 samples and
  30 steps, the simulator breaks `attestedMerge` in 21 traces (`approved`) and `oneRetroPerMerge` in 289 traces (261 in
  `approved`, 28 in `variant`), while reaching each of the 23 witnesses in at least 10 traces and keeping all 16 `hold`
  invariants. These counts are from before `variant3` joined the texts of `plan_workflow.qnt`, which adds its plan
  setup to the draw; with it, each of the 23 witness runs still gave `violation` in the issue pod on 2026-12-07. The
  witness runs are not measured since `variant4` joined the texts with its plan setup and its fixture.
- **R4's family.** The plans of INFRA-1232 normal's shape (three tasks, five steps, one level) whose steps run
  together only in groups that a test or review step opens and that hold no implementation step, whose needs form no
  cycle, whose keys follow the patterns of `gen/families.ts` and whose attesting steps attest what their task needs are
  the family `ci_shape_1232` of `gen/families.ts`: 16,377 plans up to the renaming of tasks. TLC checked every 16th of
  them (1,024 plans) with one failed report for each step, before R1 and R2: the hold invariants took 5 min 43 s for the
  approved text (1,771,739 distinct states) and 27 min 24 s for the variant (6,808,651). So TLC's list of every state
  does not fit the CI job for the whole family; the issue's architect has this measured, with the methods that may
  (dispatch://INFRA-6542/comment/a3fcd4a5-f852-4b9e-9bb1-ffee65f3bde0). At `e4cfeb32`, with the deeper run's scope
  `chains+uncoded` and the completion measure, one such shard takes TLC 16 to 19 minutes for the approved text and 37
  to 68 minutes for `variant2` (dispatch://INFRA-6542/artifact/report-md, "The family of INFRA-1232's shape"): all 16
  shards come to about 315 and 860 minutes.
- **The deeper run's TLC stage.** With the scope `chains+uncoded`, at `07021c0f`, the hold run of `deep.qnt` takes 76 s
  for the approved text (56,428 distinct states), 128 s for the variant (104,930) and 71 s for `variant2` (45,363), and
  each `violate` run 39 s to 124 s. On GitHub's runner at `16be535f` (run 47714741836, job 146288933254,
  2026-12-06T23:14:09Z to 2026-12-07T01:46:35Z, every check passed), the longest TLC run of each kind took 251.3 s for
  the `hold` run, 50.4 s for a `violate` run and 51.3 s for a witness, and the longest transpile (`quint compile
  --target=tlaplus`) 35.6 s; shard 0 of each family, its generator, transpile and TLC together, took 1,398.8 s for the
  approved text and 4,542.2 s for `variant2`. Earlier, build Job `infra-6542-transpile-6624s` measured, on 2026-12-02,
  23 transpiles of 32.6 s to 53.4 s and the hold run's TLC 261.9 s with a transpile of 39.9 s
  (dispatch://INFRA-6542/comment/1179f753-b8dd-4e8b-a0e1-307bb5ae9309).
- **The family's shards.** The former deep run checked each shard under the old approved text and `variant4`.
  `variant4` replaced `variant3`, which had replaced `variant2`.
  The historical main modules were `shards/approved_<n>.qnt` and `shards/variant4_<n>.qnt`.
  Their measured kept lists and commits are in "Historical deep results".
  The `hold` invariants alone took TLC 1,093 s to 1,253 s for the approved text (991,832 to 1,326,172 distinct states)
  and 2,306 s to 4,225 s for `variant2` (1,860,108 to 2,874,050), in build Jobs of 4 CPUs with TLC on 4 workers
  (shards 0, 3 and 11); with the kept lists, every shard held, the approved text's in 1,107.8 s to 3,154.4 s and
  `variant2`'s in 1,991.5 s to 5,983.5 s (dispatch://INFRA-6542/comment/0a48321f-57d2-456c-8d21-048488487f66).
- **`faults_deep_test.qnt`.** It runs 21 of its 48 tests once for each sample, because reduction R1's early CI pass
  (`recordStep`) is a nondeterministic choice on reduced fixtures with `ciFails: 0` (the other 27 run once;
  `v3ReturnTogetherDeepTest` and `v4ReturnEndsReplayDeepTest` are two of the 21). At `--seed=0x6542
  --max-samples=2000`, the 45 tests before `v3ReturnTogetherDeepTest` took 451 s (494 s wall). With `--max-samples 1`,
  Quint reported the 47 tests passing in 17.2 s, 33 s of wall time, in the issue pod of 2 CPUs on 2026-12-07.
- **The corpus.** INFRA-1232 normal is a plan of the fast check's module and of `deep.qnt`; INFRA-4681 normal,
  INFRA-3193 normal and INFRA-3585 normal each have a corpus part of the deep run, alone at the family's bounds
  ([Historical deep results](#historical-deep-results)); every plan is in the deeper run's simulator (`sim_deep.qnt`).
  With one failed report for each step, TLC's hold run ends, for the approved text and the variant, in 27 s and 35 s on
  INFRA-1232 normal, 95 s and 143 s on INFRA-4681 normal (two tasks, eight steps), 464 s and 1,237 s on INFRA-3193
  normal, and 839 s on INFRA-3585 normal's approved text; on every other text and plan it does not end within 1,800 s,
  and the simulator checks it. With no time limit, the run of the 16 `hold` properties on INFRA-3585 normal ends in each
  text, in 885.7 s, 18,132.3 s and 11,276.7 s (build Jobs of 4 CPUs from `89909839`; [Historical deep results](#historical-deep-results)).
  In `plan_workflow.qnt` the simulator checks INFRA-1232 normal, `quint test` checks its
  shape, and the deeper run's TLC stage (`deep.qnt`) holds it too. At `5c0d7582`, in `deep.qnt` the hold run took
  127 s; with INFRA-4681 normal or INFRA-3193 normal added it takes 1,113 s or 1,648 s, and with INFRA-3585 normal it
  does not end within 3,600 s ([Historical corpus cutoff measurements](#historical-corpus-cutoff-measurements), above).
  dispatch://INFRA-6542/artifact/report-md gives each plan's results, and the corpus README the module that checks each
  plan and the time of its last measured run.

##### Gaps of the plan form that the corpus writers reported

The writers of the corpus (dispatch://INFRA-6542/artifact/plan-corpus-md at version 1) reported three things the plan
form of the root spec at version 30 cannot say (dispatch://INFRA-6542/comment/f0d54734-4d92-4735-be87-79cc5cde75c5).

- **A task's repository.** No attribute names the repository of a task. INFRA-479 normal, INFRA-57 normal, INFRA-1042
  normal and INFRA-3193 normal span cybermonklabs/legion and the deployment repository, and each names the repository in
  the task's text. The model reads no text, so it states these plans as written: each task works on the issue's one main.
  What a second repository changes (a merge whose order across repositories matters, a need across repositories that goes
  through a task that merges, as INFRA-479's writer did) is not in the model. This stays a gap of the plan form
  (dispatch://INFRA-3570/comment/77feb3f5-43f0-4957-a786-f394146b6cf6).
- **A wait on another issue.** No task can need another issue, and the plan form gets no attribute for it
  (dispatch://INFRA-3570/comment/77feb3f5-43f0-4957-a786-f394146b6cf6). Work that depends on unmerged work starts at once,
  stacked on that work's branch; only its merge waits. The existing forms state the two cases:
  - INFRA-1042 normal waits for INFRA-635's contract, a root of its own, only at its merge. Where all of an issue's work
    needs the other issue, a `blocked_by` link on the issue holds the whole issue before its work starts, as Legion does
    today: outside the plan, and so outside this model, which starts at the plan.
  - INFRA-3348 speed waits for INFRA-3231's hold path, a root of its own, for one part. The task that needs it ends with
    the owner's acceptance step (`acceptance:owner`), and the owner passes that step only once the other issue merged and
    the task's head carries `main`. The model states that step as a step of type Other whose agent is the owner: it may
    pass late, which the model's interleaving covers, or fail and return the task.
    The writer instead proposed adding waiting parts in a later version.
    The model states such an addition as a later version that adds a reserved task, proposed by that task's owner ("Later versions and wait-cycle refusals").
    This historical corpus input holds the parts the writer supplied at its first version.
- **A check that must name the branch of each merge.** INFRA-4681 normal and INFRA-4681 speed split one issue into
  several merges, and their writers noted that the Verification document needs a version whose checks name their branches
  (root R27) before such a plan runs. Which checks a branch has is Dispatch's (R27's row above). The model states each
  task's own checks as its testing step's verdict and its CI result, so it runs these plans as written; the Verification
  version is a precondition of the run, outside the model.



</details>
