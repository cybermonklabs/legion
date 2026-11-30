# Results of the plan-workflow model

This file holds what the model's checks found and what its numbers rest on. README.md says what the model states;
each number there that is not a count of the model's own text is measured here, with the head and the build Job (or
the GitHub job) that measured it. A build Job has 4 CPUs and 16 GiB, TLC runs with 4 workers and a 12 GiB heap, and
the tools are Quint 0.35.0, its Rust evaluator 0.8.0 and Apalache 0.62.4, as `.github/ci-tools.yaml` pins them.

`f1a663d5` holds the model's files that this file reports on; the commits after it change only README.md,
corpus/README.md and this file. Each run below names its head. From `be044c86` to `7ef94cc0` the deeper run gained
its own scope of the reduction; `ci` and every corpus plan read the same reduction as before by construction
(`REDUCE_OUTSIDE = REDUCE_ALL`, the empty set), and INFRA-1232 normal's state counts are equal at `be044c86` and at
`997cc243` (13,082 and 18,478). From `7ef94cc0` to `997cc243` only `gen/report.py` changed. From `997cc243` to
`f1a663d5` the planted fault `fix-step-order` got a new fixture (README.md, "Reductions"), so the modules that run the
fixtures (`ci`, `deep`, `sim_deep`) were measured again; a corpus plan alone runs no fixture and is the same model at
both heads.

## The runs of this file

| What | Command | Head | Where |
| --- | --- | --- | --- |
| Each text of `ci`, `deep` and `sim_deep` | `MODELS_JAVA=1 python3 tests/models/plan-workflow/gen/report.py <out> <unit>` | `f1a663d5` | one build Job for each unit (`infra6542-quint-5dg9l`, `-l22w2`, `-9dkhl`) |
| Each text of INFRA-1232 normal and INFRA-4681 normal | the same | `997cc243` | one build Job for each unit (`infra6542-quint-mwqwf`, `-gthcz`) |
| Each text of every other corpus plan | the same | `be044c86` | one build Job for each plan (`rp2-<plan>`) |
| The `ci` depth | `MODELS_JAVA=1 python3 tests/models/models.py run plan-workflow --depth ci` | `f1a663d5` | build Job `infra6542-quint-4lmkz`, 1,482 s, 278 PASS, 0 FAIL |
| The `deep` depth | `MODELS_JAVA=1 python3 tests/models/models.py run plan-workflow --depth deep` | `f1a663d5` | build Job `infra6542-quint-2kflp`, 5,077 s, 1,007 PASS, 0 FAIL |
| The `deep` depth before the fixture of `fix-step-order` changed | the same | `7ef94cc0` | build Job `infra6542-quint-zllkl`, 8,289 s, 1,006 PASS, 1 FAIL: TLC on `deep.qnt` found no violation of `onlyAllowedStartsOnFixtures` with the fault `fix-step-order` applied (README.md, "Reductions") |
| Each planted fault's trace, and the witness control | Quint's simulator and TLC on each fault applied alone | `f1a663d5` | build Job `infra6542-quint-dgc6b` |
| The simulator's traces of the corpus counterexamples | Quint's simulator, as `gen/report.py` runs it, with `--out-itf` | `7ef94cc0` | build Job `infra6542-quint-pvwf8` |
| The dead-end witness of R1 and R2 | `MODELS_JAVA=1 python3 tests/models/plan-workflow/gen/deadends.py` | `be044c86` | build Job `infra6542-quint-h8zqg` |

## Measurements the README cites

### The `ci` depth's time on GitHub's runner

The `formal-models` job of pull request #6306 at `be044c86` (job 141517251027), read from its log. The job runs the
models in manifest order (the fixture, this model, the airlock); it reached its 25-minute limit while this model's
exhaustive stage ran, so the airlock did not start.

| Part of the job | From | To | Time |
| --- | --- | --- | --- |
| Checkout, Go, caches, Elan, model tools | 22:22:00 | 22:22:46 | 46 s |
| `models_test.py` and the fixture model | 22:22:46 | 22:23:09 | 23 s |
| plan-workflow `typecheck` (one call, 44 checks) | 22:23:09 | 22:23:21 | 12 s |
| plan-workflow `test` (132 checks) | 22:23:21 | 22:24:42 | 1 min 21 s |
| plan-workflow `simulate`: 84 Quint calls (42 for the properties and witnesses, 42 for the planted faults) | 22:24:42 | 22:43:21 | 18 min 39 s |
| plan-workflow `exhaustive` (18 checks reported) | 22:43:21 | cancelled at 22:47:17 | more than 3 min 56 s |

The same run in a build Job at that head took 1,890 s for this model: `typecheck` and `test` 117 s, `simulate`
1,524 s, `exhaustive` 249 s. Each Quint call parses and typechecks the model again: `quint typecheck
plan_workflow.qnt` takes about 30 s in the pod, and about 13 s a call in the job above.

### The completion measure's cost

TLC, the 12 hold invariants, text `variant`, `REDUCE` whole, one failed report for each step and every other bound 0,
the four rows at the same time in four build Jobs (`infra6542-quint-vr9ms`, `-6jtw6`, `-lqlqb`, `-6sg7q`):

| Model | The 1,024 plans of `ci_shape_1232` from index 3 in steps of 16 | The 64-plan sample of `ci_shape_1232` |
| --- | --- | --- |
| the model of the research at `c4373a08`, with no measure | 3,691,312 states, 15 min 8 s | 193,411 states, 46 s |
| `d77d6ef7` with the measure's entry in `broken` set to `false` | 3,080,167 states, 14 min 35 s | 148,046 states, 40 s |
| `d77d6ef7` (the measure computed once for each transition) | 3,080,167 states, 55 min 25 s | 148,046 states, 2 min 27 s |
| `824cecaf` (the variant's entry reads the stale passes once per state) | 3,080,167 states, 33 min 25 s | 148,046 states, 1 min 34 s |

The measure is a function of the state, so the counts with and without it are equal. On the sample, variant, at
`824cecaf`, `measureDecreases` holds (148,046 states, 1 min 27 s) and `terminates` holds on the same module
(148,046 states, 2 min 23 s; Job `infra6542-quint-9jw7j`). At `d77d6ef7`, `measureDecreases` holds with the other
hold invariants on INFRA-1232 normal (13,082 and 18,478 states), on the sample's approved text (50,203), on the
approved shard of index 0 (915,246 states, 7 min 9 s) and on the `ci` module (102,754 states; Job
`infra6542-quint-qzjbx`).

### `REDUCE` narrowed (README.md, "Reductions")

TLC at `4553860080a4`, the hold run's distinct states and TLC's time; one failed report for each step and every other
bound 0 (Jobs `infra6542-quint-zr9tf` and `-x6vkr`). `all` is the reduction of `ci`; `chains` keeps inside it only
`startTask` and `settle`; `chains+uncoded` also `rejoin`, `tellAttested`, `confirm`, `startFix`, `runFix`, `afterFix`
and `nextChange`, the reading of the deeper run.

| Plans | Text | `all` | `chains` | `chains+uncoded` |
| --- | --- | --- | --- | --- |
| INFRA-1232 normal | approved | 13,082 (11 s) | 31,552 (33 s) | 16,344 (18 s) |
| INFRA-1232 normal | variant | 18,478 (20 s) | 153,610 (2 min 57 s) | 21,640 (27 s) |
| the 64-plan sample | approved | 50,203 (49 s) | 70,725 (1 min 0 s) | 65,243 (1 min 12 s) |
| the 64-plan sample | variant | 164,832 (3 min 33 s) | 422,831 (12 min 0 s) | 305,186 (9 min 11 s) |
| the shard of index 0 (1,024 plans) | approved | 915,246 (7 min 38 s) | 1,362,816 (15 min 23 s) | 1,229,024 (13 min 38 s) |

On these sets each of `attestedMerge`, `onlyAllowedStarts`, `oneRetroPerMerge`, `completion` and `noSilentStuck` has
the same verdict in the three scopes, and the hold invariants hold in all three: narrowing the reduction found no new
counterexample.

### A planted fault that random runs do not reach

`v-late-defect` with its patch, at `be044c86`, Quint's simulator on `plan_workflow` with `--invariant=completionOnFixtures`,
seed 0x6542, 30 steps: no violation in 2,000 samples (17 s) or in 20,000 samples (97 s; Job `infra6542-quint-bclxx`).
`faults_test.qnt` reaches it by fixed actions.

### The witness of the reductions R1 and R2

`gen/deadends.py` at `be044c86` (Job `infra6542-quint-h8zqg`, 1,298 s): equal counts of states where no work can
happen with R1 and R2 on and with both off.

```
INFRA-1232-normal approved R1 and R2 on: 347 states where no work can happen
INFRA-1232-normal approved R1 and R2 off: 347 states where no work can happen
INFRA-1232-normal approved: equal
INFRA-1232-normal variant R1 and R2 on: 401 states where no work can happen
INFRA-1232-normal variant R1 and R2 off: 401 states where no work can happen
INFRA-1232-normal variant: equal
ci_shape_1232_sample approved R1 and R2 on: 733 states where no work can happen
ci_shape_1232_sample approved R1 and R2 off: 733 states where no work can happen
ci_shape_1232_sample approved: equal
ci_shape_1232_sample variant R1 and R2 on: 1229 states where no work can happen
ci_shape_1232_sample variant R1 and R2 off: 1229 states where no work can happen
ci_shape_1232_sample variant: equal
```

### The numbers of R4's CI bound

The numbers of the README's "R4's CI bound" (16,377 plans; 1,771,739 and 6,808,651 states) are from the research of
dispatch://INFRA-6542/comment/7e58761b-757f-455f-97d7-f546b7038f66, which names its Jobs and its head (`c4373a08`
with the reductions it measured). They count plans and states of a family that no depth of the manifest checks whole.

### Corpus plans in the deeper run's TLC stage

TLC on `deep.qnt` at `5c0d7582` (the model's files of `f1a663d5`), `chains+uncoded`, each run with a bound of
3,600 s. First as committed, then with one corpus plan added: as two setups (both texts, one failed report for each
step and every other bound 0), or as a plan of `PLANS` with `deep`'s bounds (one failed report for each step, one
refused merge for each task, one defect). The hold run checks the 16 `hold` properties together. The 23 witness runs
check each witness's negation in a module that imports `deep`. README.md, "Corpus plans that the deeper run's TLC
stage does not hold", compares these times with the runner's 295 s.

| `deep.qnt` | Hold run | `violate` runs | Witness runs | Job |
| --- | --- | --- | --- | --- |
| as committed | 127 s, 161,231 states | 28 s to 69 s | 29 s to 52 s (the 20 that the Job's log kept) | `infra6542-quint-df7md` |
| with INFRA-4681 normal as two setups | 1,113 s, 739,723 states | 43 s to 145 s | no result: Quint's flattener refused the module that negates the witnesses | `infra6542-quint-6njfs` |
| with INFRA-3193 normal as two setups | 1,648 s, 904,374 states | 31 s to 100 s | no result, the same | `infra6542-quint-7t29j` |
| with INFRA-3585 normal as two setups | no end in 3,600 s (2,831,761 states by then) | not run | not run | `infra6542-quint-q78db` |
| with INFRA-4681 normal in `PLANS` | no end in 3,600 s (2,821,018 states) | not run | not run | `infra6542-quint-rqpmx` |
| with INFRA-3193 normal in `PLANS` | no end in 3,600 s (2,517,768 states) | not run | not run | `infra6542-quint-5dlbf` |
| with INFRA-3585 normal in `PLANS` | no end in 3,600 s (2,989,816 states) | not run | not run | `infra6542-quint-4g5vp` |

## The approved text and the variant at each depth

The `violate` properties, each a finding of README.md, "Findings", by text and depth (the rows of "Each text and each
corpus plan" below; each `hold` property holds in both texts at `ci` and `deep`, and the simulator finds no violation
of one in `sim_deep`):

| Property | `ci`, approved | `ci`, variant | `deep`, approved | `deep`, variant | `sim_deep`, approved | `sim_deep`, variant |
| --- | --- | --- | --- | --- | --- | --- |
| `attestedMerge` | broken | holds | broken | holds | no violation | no violation |
| `onlyAllowedStarts` | broken | holds | broken | holds | broken | broken |
| `oneRetroPerMerge` | broken | broken | broken | broken | broken | broken |
| `completion` | broken | broken | broken | broken | broken | broken |
| `noSilentStuck` | broken | holds | broken | holds | broken | no violation |

The variant of R5 that this model states (the rules marked "Variant" in README.md, "Rules and planted faults") is the
one variant the root's architect can take to the person: it removes findings 3, 4, 5 and 7 and keeps findings 1, 2 and
6, which break `onlyAllowedStarts`, `oneRetroPerMerge` and `completion` in it too.

## The `ci` depth: `models.py run plan-workflow --depth ci`

The run exited 0 after 1,482 s, with 278 PASS, 0 FAIL, 0 NORESULT and 0 NOTRUN lines.

| Stage | Checks | Planted faults |
| --- | --- | --- |
| typecheck | 44 | 0 |
| test | 132 | 0 |
| simulate | 42 | 42 |
| exhaustive | 18 | 0 |

A `violate` property passes when the checker breaks it, as the manifest expects of a finding; a witness passes when the checker reaches it; a planted fault passes when it breaks the property it names.

| Property or witness | Stage | Verdict | What the checker said |
| --- | --- | --- | --- |
| `attestedDone` | simulate | PASS | no violation of attestedDone found |
| `noOwnPass` | simulate | PASS | no violation of noOwnPass found |
| `oneStepPerAgent` | simulate | PASS | no violation of oneStepPerAgent found |
| `onlyAllowedStarts` | simulate | PASS | onlyAllowedStarts was violated |
| `startOrder` | simulate | PASS | no violation of startOrder found |
| `mergeOrder` | simulate | PASS | no violation of mergeOrder found |
| `doneStays` | simulate | PASS | no violation of doneStays found |
| `noLostWork` | simulate | PASS | no violation of noLostWork found |
| `oneFixPerHead` | simulate | PASS | no violation of oneFixPerHead found |
| `fixAlone` | simulate | PASS | no violation of fixAlone found |
| `closeOnlyWhenDone` | simulate | PASS | no violation of closeOnlyWhenDone found |
| `completion` | simulate | PASS | completion was violated |
| `noSilentStuck` | simulate | PASS | noSilentStuck was violated |
| `restartable` | simulate | PASS | no violation of restartable found |
| `completionOnFixtures` | simulate | PASS | no violation of completionOnFixtures found |
| `onlyAllowedStartsOnFixtures` | simulate | PASS | no violation of onlyAllowedStartsOnFixtures found |
| `oneRetroPerMergeOnFixtures` | simulate | PASS | no violation of oneRetroPerMergeOnFixtures found |
| `attestedMergeOnFixtures` | simulate | PASS | no violation of attestedMergeOnFixtures found |
| `measureDecreases` | simulate | PASS | no violation of measureDecreases found |
| `didMerge` | simulate | PASS | observed didMerge |
| `didReturnAfterAttestation` | simulate | PASS | observed didReturnAfterAttestation |
| `didFix` | simulate | PASS | observed didFix |
| `didFixNoCommit` | simulate | PASS | observed didFixNoCommit |
| `didStalePass` | simulate | PASS | observed didStalePass |
| `didSubReport` | simulate | PASS | observed didSubReport |
| `didAddPart` | simulate | PASS | observed didAddPart |
| `didStopAndRestart` | simulate | PASS | observed didStopAndRestart |
| `didRestartedDone` | simulate | PASS | observed didRestartedDone |
| `didClose` | simulate | PASS | observed didClose |
| `didNoticeFailed` | simulate | PASS | observed didNoticeFailed |
| `didTakeHead` | simulate | PASS | observed didTakeHead |
| `didAgentWait` | simulate | PASS | observed didAgentWait |
| `didRetro` | simulate | PASS | observed didRetro |
| `didMergeRefused` | simulate | PASS | observed didMergeRefused |
| `didDefect` | simulate | PASS | observed didDefect |
| `didNextChange` | simulate | PASS | observed didNextChange |
| `didStopNoReturn` | simulate | PASS | observed didStopNoReturn |
| `didEarlyStart` | simulate | PASS | observed didEarlyStart |
| `didJoinedReturn` | simulate | PASS | observed didJoinedReturn |
| `didSubstitute` | simulate | PASS | observed didSubstitute |
| `didConfirm` | simulate | PASS | observed didConfirm |
| `didLateDefect` | simulate | PASS | observed didLateDefect |
| `attestedDone` | exhaustive | PASS | no violation of attestedDone found |
| `attestedMerge` | exhaustive | PASS | attestedMerge was violated |
| `noOwnPass` | exhaustive | PASS | no violation of noOwnPass found |
| `oneStepPerAgent` | exhaustive | PASS | no violation of oneStepPerAgent found |
| `startOrder` | exhaustive | PASS | no violation of startOrder found |
| `mergeOrder` | exhaustive | PASS | no violation of mergeOrder found |
| `doneStays` | exhaustive | PASS | no violation of doneStays found |
| `noLostWork` | exhaustive | PASS | no violation of noLostWork found |
| `oneFixPerHead` | exhaustive | PASS | no violation of oneFixPerHead found |
| `fixAlone` | exhaustive | PASS | no violation of fixAlone found |
| `oneRetroPerMerge` | exhaustive | PASS | oneRetroPerMerge was violated |
| `closeOnlyWhenDone` | exhaustive | PASS | no violation of closeOnlyWhenDone found |
| `restartable` | exhaustive | PASS | no violation of restartable found |
| `completionOnFixtures` | exhaustive | PASS | no violation of completionOnFixtures found |
| `onlyAllowedStartsOnFixtures` | exhaustive | PASS | no violation of onlyAllowedStartsOnFixtures found |
| `oneRetroPerMergeOnFixtures` | exhaustive | PASS | no violation of oneRetroPerMergeOnFixtures found |
| `attestedMergeOnFixtures` | exhaustive | PASS | no violation of attestedMergeOnFixtures found |
| `measureDecreases` | exhaustive | PASS | no violation of measureDecreases found |

| Planted fault | Property it breaks | Stage | Verdict | What the checker said |
| --- | --- | --- | --- | --- |
| `all-attesters` | `attestedDone` | simulate | PASS | caught: attestedDone was violated |
| `refuse-unattested` | `attestedDone` | simulate | PASS | caught: attestedDone was violated |
| `own-pass` | `noOwnPass` | simulate | PASS | caught: noOwnPass was violated |
| `agent-free` | `oneStepPerAgent` | simulate | PASS | caught: oneStepPerAgent was violated |
| `v-serialize-joined` | `oneStepPerAgent` | simulate | PASS | caught: oneStepPerAgent was violated |
| `start-needs` | `startOrder` | simulate | PASS | caught: startOrder was violated |
| `part-parent` | `startOrder` | simulate | PASS | caught: startOrder was violated |
| `part-added` | `startOrder` | simulate | PASS | caught: startOrder was violated |
| `separate-merge` | `mergeOrder` | simulate | PASS | caught: mergeOrder was violated |
| `merge-needs` | `mergeOrder` | simulate | PASS | caught: mergeOrder was violated |
| `preserve-done` | `doneStays` | simulate | PASS | caught: doneStays was violated |
| `no-open-fix` | `doneStays` | simulate | PASS | caught: doneStays was violated |
| `restart-stopped` | `doneStays` | simulate | PASS | caught: doneStays was violated |
| `fix-once` | `oneFixPerHead` | simulate | PASS | caught: oneFixPerHead was violated |
| `fix-only-push` | `fixAlone` | simulate | PASS | caught: fixAlone was violated |
| `close-done` | `closeOnlyWhenDone` | simulate | PASS | caught: closeOnlyWhenDone was violated |
| `close-no-defect` | `closeOnlyWhenDone` | simulate | PASS | caught: closeOnlyWhenDone was violated |
| `rejoin-repaired` | `completionOnFixtures` | simulate | PASS | caught: completionOnFixtures was violated |
| `current-ci` | `completionOnFixtures` | simulate | PASS | caught: completionOnFixtures was violated |
| `parts-done` | `completionOnFixtures` | simulate | PASS | caught: completionOnFixtures was violated |
| `v-confirm-stale` | `completionOnFixtures` | simulate | PASS | caught: completionOnFixtures was violated |
| `v-substitute` | `completionOnFixtures` | simulate | PASS | caught: completionOnFixtures was violated |
| `v-notify-head` | `completionOnFixtures` | simulate | PASS | caught: completionOnFixtures was violated |
| `v-targets-done` | `completionOnFixtures` | simulate | PASS | caught: completionOnFixtures was violated |
| `refuse-cycle` | `completionOnFixtures` | simulate | PASS | caught: completionOnFixtures was violated |
| `refuse-needs-part` | `completionOnFixtures` | simulate | PASS | caught: completionOnFixtures was violated |
| `refuse-steps-and-owner` | `completionOnFixtures` | simulate | PASS | caught: completionOnFixtures was violated |
| `refuse-attester-keyed` | `completionOnFixtures` | simulate | PASS | caught: completionOnFixtures was violated |
| `refuse-merge-wait` | `completionOnFixtures` | simulate | PASS | caught: completionOnFixtures was violated |
| `refuse-wait-cycle` | `completionOnFixtures` | simulate | PASS | caught: completionOnFixtures was violated |
| `action-subReport` | `completionOnFixtures` | simulate | PASS | caught: completionOnFixtures was violated |
| `fix-step-order` | `onlyAllowedStartsOnFixtures` | simulate | PASS | caught: onlyAllowedStartsOnFixtures was violated |
| `return-destination` | `onlyAllowedStartsOnFixtures` | simulate | PASS | caught: onlyAllowedStartsOnFixtures was violated |
| `group-reported` | `onlyAllowedStartsOnFixtures` | simulate | PASS | caught: onlyAllowedStartsOnFixtures was violated |
| `default-common-head` | `onlyAllowedStartsOnFixtures` | simulate | PASS | caught: onlyAllowedStartsOnFixtures was violated |
| `fix-eligible` | `onlyAllowedStartsOnFixtures` | simulate | PASS | caught: onlyAllowedStartsOnFixtures was violated |
| `fix-drained` | `onlyAllowedStartsOnFixtures` | simulate | PASS | caught: onlyAllowedStartsOnFixtures was violated |
| `merge-retro` | `oneRetroPerMergeOnFixtures` | simulate | PASS | caught: oneRetroPerMergeOnFixtures was violated |
| `early-inputs` | `attestedMergeOnFixtures` | simulate | PASS | caught: attestedMergeOnFixtures was violated |
| `v-adopt-head` | `attestedMergeOnFixtures` | simulate | PASS | caught: attestedMergeOnFixtures was violated |
| `repeat-attestation` | `measureDecreases` | simulate | PASS | caught: measureDecreases was violated |
| `take-offer` | `measureDecreases` | simulate | PASS | caught: measureDecreases was violated |

Notes the runner printed:

- note: plan-workflow attestedMerge simulate: no trace in 2000 samples of 30 steps; TLC decides
- note: plan-workflow oneRetroPerMerge simulate: no trace in 2000 samples of 30 steps; TLC decides

## Each property and the witnesses that reach its case

From README.md's witness table, with the `ci` run of this file: each witness is a reachability check there (the negation of the witness as an invariant, which the checker must break).

| Property | Witnesses | Reached at `ci` |
| --- | --- | --- |
| `attestedDone` | `didClose`, `didReturnAfterAttestation`, `didStalePass`, `didSubReport` | all |
| `attestedMerge` | `didMerge`, `didNoticeFailed`, `didEarlyStart`, `didTakeHead` | all |
| `closeOnlyWhenDone` | `didClose`, `didDefect`, `didNextChange` | all |
| `completion` | `didClose`, `didStalePass`, `didConfirm`, `didAddPart`, `didStopNoReturn`, `didRestartedDone` | all |
| `doneStays` | `didMergeRefused`, `didLateDefect` | all |
| `fixAlone` | `didFix` | all |
| `measureDecreases` | `didTakeHead`, `didConfirm` | all |
| `mergeOrder` | `didMerge` | all |
| `noLostWork` | `didClose`, `didFix` | all |
| `noOwnPass` | `didSubstitute` | all |
| `noSilentStuck` | `didStopNoReturn` | all |
| `oneFixPerHead` | `didFix`, `didFixNoCommit` | all |
| `oneRetroPerMerge` | `didRetro`, `didMergeRefused` | all |
| `oneStepPerAgent` | `didAgentWait` | all |
| `onlyAllowedStarts` | `didReturnAfterAttestation`, `didJoinedReturn` | all |
| `restartable` | `didStopAndRestart`, `didRestartedDone` | all |
| `startOrder` | `didEarlyStart`, `didSubReport`, `didAddPart` | all |

## The `deep` depth: `models.py run plan-workflow --depth deep`

The run exited 0 after 5,077 s, with 1,007 PASS, 0 FAIL, 0 NORESULT and 0 NOTRUN lines.

| Stage | Checks | Planted faults |
| --- | --- | --- |
| typecheck | 132 | 0 |
| test | 704 | 0 |
| simulate | 43 | 42 |
| exhaustive | 44 | 42 |

A `violate` property passes when the checker breaks it, as the manifest expects of a finding; a witness passes when the checker reaches it; a planted fault passes when it breaks the property it names.

| Property or witness | Stage | Verdict | What the checker said |
| --- | --- | --- | --- |
| `attestedDone` | simulate | PASS | no violation of attestedDone found |
| `noOwnPass` | simulate | PASS | no violation of noOwnPass found |
| `oneStepPerAgent` | simulate | PASS | no violation of oneStepPerAgent found |
| `onlyAllowedStarts` | simulate | PASS | onlyAllowedStarts was violated |
| `startOrder` | simulate | PASS | no violation of startOrder found |
| `mergeOrder` | simulate | PASS | no violation of mergeOrder found |
| `doneStays` | simulate | PASS | no violation of doneStays found |
| `noLostWork` | simulate | PASS | no violation of noLostWork found |
| `oneFixPerHead` | simulate | PASS | no violation of oneFixPerHead found |
| `fixAlone` | simulate | PASS | no violation of fixAlone found |
| `oneRetroPerMerge` | simulate | PASS | oneRetroPerMerge was violated |
| `closeOnlyWhenDone` | simulate | PASS | no violation of closeOnlyWhenDone found |
| `completion` | simulate | PASS | completion was violated |
| `noSilentStuck` | simulate | PASS | noSilentStuck was violated |
| `restartable` | simulate | PASS | no violation of restartable found |
| `completionOnFixtures` | simulate | PASS | no violation of completionOnFixtures found |
| `onlyAllowedStartsOnFixtures` | simulate | PASS | no violation of onlyAllowedStartsOnFixtures found |
| `oneRetroPerMergeOnFixtures` | simulate | PASS | no violation of oneRetroPerMergeOnFixtures found |
| `attestedMergeOnFixtures` | simulate | PASS | no violation of attestedMergeOnFixtures found |
| `measureDecreases` | simulate | PASS | no violation of measureDecreases found |
| `didMerge` | simulate | PASS | observed didMerge |
| `didReturnAfterAttestation` | simulate | PASS | observed didReturnAfterAttestation |
| `didFix` | simulate | PASS | observed didFix |
| `didFixNoCommit` | simulate | PASS | observed didFixNoCommit |
| `didStalePass` | simulate | PASS | observed didStalePass |
| `didSubReport` | simulate | PASS | observed didSubReport |
| `didAddPart` | simulate | PASS | observed didAddPart |
| `didStopAndRestart` | simulate | PASS | observed didStopAndRestart |
| `didRestartedDone` | simulate | PASS | observed didRestartedDone |
| `didClose` | simulate | PASS | observed didClose |
| `didNoticeFailed` | simulate | PASS | observed didNoticeFailed |
| `didTakeHead` | simulate | PASS | observed didTakeHead |
| `didAgentWait` | simulate | PASS | observed didAgentWait |
| `didRetro` | simulate | PASS | observed didRetro |
| `didMergeRefused` | simulate | PASS | observed didMergeRefused |
| `didDefect` | simulate | PASS | observed didDefect |
| `didNextChange` | simulate | PASS | observed didNextChange |
| `didStopNoReturn` | simulate | PASS | observed didStopNoReturn |
| `didEarlyStart` | simulate | PASS | observed didEarlyStart |
| `didJoinedReturn` | simulate | PASS | observed didJoinedReturn |
| `didSubstitute` | simulate | PASS | observed didSubstitute |
| `didConfirm` | simulate | PASS | observed didConfirm |
| `didLateDefect` | simulate | PASS | observed didLateDefect |
| `attestedDone` | exhaustive | PASS | no violation of attestedDone found |
| `attestedMerge` | exhaustive | PASS | attestedMerge was violated |
| `noOwnPass` | exhaustive | PASS | no violation of noOwnPass found |
| `oneStepPerAgent` | exhaustive | PASS | no violation of oneStepPerAgent found |
| `onlyAllowedStarts` | exhaustive | PASS | onlyAllowedStarts was violated |
| `startOrder` | exhaustive | PASS | no violation of startOrder found |
| `mergeOrder` | exhaustive | PASS | no violation of mergeOrder found |
| `doneStays` | exhaustive | PASS | no violation of doneStays found |
| `noLostWork` | exhaustive | PASS | no violation of noLostWork found |
| `oneFixPerHead` | exhaustive | PASS | no violation of oneFixPerHead found |
| `fixAlone` | exhaustive | PASS | no violation of fixAlone found |
| `oneRetroPerMerge` | exhaustive | PASS | oneRetroPerMerge was violated |
| `closeOnlyWhenDone` | exhaustive | PASS | no violation of closeOnlyWhenDone found |
| `completion` | exhaustive | PASS | completion was violated |
| `noSilentStuck` | exhaustive | PASS | noSilentStuck was violated |
| `restartable` | exhaustive | PASS | no violation of restartable found |
| `completionOnFixtures` | exhaustive | PASS | no violation of completionOnFixtures found |
| `onlyAllowedStartsOnFixtures` | exhaustive | PASS | no violation of onlyAllowedStartsOnFixtures found |
| `oneRetroPerMergeOnFixtures` | exhaustive | PASS | no violation of oneRetroPerMergeOnFixtures found |
| `attestedMergeOnFixtures` | exhaustive | PASS | no violation of attestedMergeOnFixtures found |
| `measureDecreases` | exhaustive | PASS | no violation of measureDecreases found |
| `didMerge` | exhaustive | PASS | observed didMerge |
| `didReturnAfterAttestation` | exhaustive | PASS | observed didReturnAfterAttestation |
| `didFix` | exhaustive | PASS | observed didFix |
| `didFixNoCommit` | exhaustive | PASS | observed didFixNoCommit |
| `didStalePass` | exhaustive | PASS | observed didStalePass |
| `didSubReport` | exhaustive | PASS | observed didSubReport |
| `didAddPart` | exhaustive | PASS | observed didAddPart |
| `didStopAndRestart` | exhaustive | PASS | observed didStopAndRestart |
| `didRestartedDone` | exhaustive | PASS | observed didRestartedDone |
| `didClose` | exhaustive | PASS | observed didClose |
| `didNoticeFailed` | exhaustive | PASS | observed didNoticeFailed |
| `didTakeHead` | exhaustive | PASS | observed didTakeHead |
| `didAgentWait` | exhaustive | PASS | observed didAgentWait |
| `didRetro` | exhaustive | PASS | observed didRetro |
| `didMergeRefused` | exhaustive | PASS | observed didMergeRefused |
| `didDefect` | exhaustive | PASS | observed didDefect |
| `didNextChange` | exhaustive | PASS | observed didNextChange |
| `didStopNoReturn` | exhaustive | PASS | observed didStopNoReturn |
| `didEarlyStart` | exhaustive | PASS | observed didEarlyStart |
| `didJoinedReturn` | exhaustive | PASS | observed didJoinedReturn |
| `didSubstitute` | exhaustive | PASS | observed didSubstitute |
| `didConfirm` | exhaustive | PASS | observed didConfirm |
| `didLateDefect` | exhaustive | PASS | observed didLateDefect |

| Planted fault | Property it breaks | Stage | Verdict | What the checker said |
| --- | --- | --- | --- | --- |
| `all-attesters` | `attestedDone` | simulate | PASS | caught: attestedDone was violated |
| `refuse-unattested` | `attestedDone` | simulate | PASS | caught: attestedDone was violated |
| `own-pass` | `noOwnPass` | simulate | PASS | caught: noOwnPass was violated |
| `agent-free` | `oneStepPerAgent` | simulate | PASS | caught: oneStepPerAgent was violated |
| `v-serialize-joined` | `oneStepPerAgent` | simulate | PASS | caught: oneStepPerAgent was violated |
| `start-needs` | `startOrder` | simulate | PASS | caught: startOrder was violated |
| `part-parent` | `startOrder` | simulate | PASS | caught: startOrder was violated |
| `part-added` | `startOrder` | simulate | PASS | caught: startOrder was violated |
| `separate-merge` | `mergeOrder` | simulate | PASS | caught: mergeOrder was violated |
| `merge-needs` | `mergeOrder` | simulate | PASS | caught: mergeOrder was violated |
| `preserve-done` | `doneStays` | simulate | PASS | caught: doneStays was violated |
| `no-open-fix` | `doneStays` | simulate | PASS | caught: doneStays was violated |
| `restart-stopped` | `doneStays` | simulate | PASS | caught: doneStays was violated |
| `fix-once` | `oneFixPerHead` | simulate | PASS | caught: oneFixPerHead was violated |
| `fix-only-push` | `fixAlone` | simulate | PASS | caught: fixAlone was violated |
| `close-done` | `closeOnlyWhenDone` | simulate | PASS | caught: closeOnlyWhenDone was violated |
| `close-no-defect` | `closeOnlyWhenDone` | simulate | PASS | caught: closeOnlyWhenDone was violated |
| `rejoin-repaired` | `completionOnFixtures` | simulate | PASS | caught: completionOnFixtures was violated |
| `current-ci` | `completionOnFixtures` | simulate | PASS | caught: completionOnFixtures was violated |
| `parts-done` | `completionOnFixtures` | simulate | PASS | caught: completionOnFixtures was violated |
| `v-confirm-stale` | `completionOnFixtures` | simulate | PASS | caught: completionOnFixtures was violated |
| `v-substitute` | `completionOnFixtures` | simulate | PASS | caught: completionOnFixtures was violated |
| `v-notify-head` | `completionOnFixtures` | simulate | PASS | caught: completionOnFixtures was violated |
| `v-targets-done` | `completionOnFixtures` | simulate | PASS | caught: completionOnFixtures was violated |
| `refuse-cycle` | `completionOnFixtures` | simulate | PASS | caught: completionOnFixtures was violated |
| `refuse-needs-part` | `completionOnFixtures` | simulate | PASS | caught: completionOnFixtures was violated |
| `refuse-steps-and-owner` | `completionOnFixtures` | simulate | PASS | caught: completionOnFixtures was violated |
| `refuse-attester-keyed` | `completionOnFixtures` | simulate | PASS | caught: completionOnFixtures was violated |
| `refuse-merge-wait` | `completionOnFixtures` | simulate | PASS | caught: completionOnFixtures was violated |
| `refuse-wait-cycle` | `completionOnFixtures` | simulate | PASS | caught: completionOnFixtures was violated |
| `action-subReport` | `completionOnFixtures` | simulate | PASS | caught: completionOnFixtures was violated |
| `fix-step-order` | `onlyAllowedStartsOnFixtures` | simulate | PASS | caught: onlyAllowedStartsOnFixtures was violated |
| `return-destination` | `onlyAllowedStartsOnFixtures` | simulate | PASS | caught: onlyAllowedStartsOnFixtures was violated |
| `group-reported` | `onlyAllowedStartsOnFixtures` | simulate | PASS | caught: onlyAllowedStartsOnFixtures was violated |
| `default-common-head` | `onlyAllowedStartsOnFixtures` | simulate | PASS | caught: onlyAllowedStartsOnFixtures was violated |
| `fix-eligible` | `onlyAllowedStartsOnFixtures` | simulate | PASS | caught: onlyAllowedStartsOnFixtures was violated |
| `fix-drained` | `onlyAllowedStartsOnFixtures` | simulate | PASS | caught: onlyAllowedStartsOnFixtures was violated |
| `merge-retro` | `oneRetroPerMergeOnFixtures` | simulate | PASS | caught: oneRetroPerMergeOnFixtures was violated |
| `early-inputs` | `attestedMergeOnFixtures` | simulate | PASS | caught: attestedMergeOnFixtures was violated |
| `v-adopt-head` | `attestedMergeOnFixtures` | simulate | PASS | caught: attestedMergeOnFixtures was violated |
| `repeat-attestation` | `measureDecreases` | simulate | PASS | caught: measureDecreases was violated |
| `take-offer` | `measureDecreases` | simulate | PASS | caught: measureDecreases was violated |
| `all-attesters` | `attestedDone` | exhaustive | PASS | caught: attestedDone was violated |
| `refuse-unattested` | `attestedDone` | exhaustive | PASS | caught: attestedDone was violated |
| `own-pass` | `noOwnPass` | exhaustive | PASS | caught: noOwnPass was violated |
| `agent-free` | `oneStepPerAgent` | exhaustive | PASS | caught: oneStepPerAgent was violated |
| `v-serialize-joined` | `oneStepPerAgent` | exhaustive | PASS | caught: oneStepPerAgent was violated |
| `start-needs` | `startOrder` | exhaustive | PASS | caught: startOrder was violated |
| `part-parent` | `startOrder` | exhaustive | PASS | caught: startOrder was violated |
| `part-added` | `startOrder` | exhaustive | PASS | caught: startOrder was violated |
| `separate-merge` | `mergeOrder` | exhaustive | PASS | caught: mergeOrder was violated |
| `merge-needs` | `mergeOrder` | exhaustive | PASS | caught: mergeOrder was violated |
| `preserve-done` | `doneStays` | exhaustive | PASS | caught: doneStays was violated |
| `no-open-fix` | `doneStays` | exhaustive | PASS | caught: doneStays was violated |
| `restart-stopped` | `doneStays` | exhaustive | PASS | caught: doneStays was violated |
| `fix-once` | `oneFixPerHead` | exhaustive | PASS | caught: oneFixPerHead was violated |
| `fix-only-push` | `fixAlone` | exhaustive | PASS | caught: fixAlone was violated |
| `close-done` | `closeOnlyWhenDone` | exhaustive | PASS | caught: closeOnlyWhenDone was violated |
| `close-no-defect` | `closeOnlyWhenDone` | exhaustive | PASS | caught: closeOnlyWhenDone was violated |
| `rejoin-repaired` | `completionOnFixtures` | exhaustive | PASS | caught: completionOnFixtures was violated |
| `current-ci` | `completionOnFixtures` | exhaustive | PASS | caught: completionOnFixtures was violated |
| `parts-done` | `completionOnFixtures` | exhaustive | PASS | caught: completionOnFixtures was violated |
| `v-confirm-stale` | `completionOnFixtures` | exhaustive | PASS | caught: completionOnFixtures was violated |
| `v-substitute` | `completionOnFixtures` | exhaustive | PASS | caught: completionOnFixtures was violated |
| `v-notify-head` | `completionOnFixtures` | exhaustive | PASS | caught: completionOnFixtures was violated |
| `v-targets-done` | `completionOnFixtures` | exhaustive | PASS | caught: completionOnFixtures was violated |
| `refuse-cycle` | `completionOnFixtures` | exhaustive | PASS | caught: completionOnFixtures was violated |
| `refuse-needs-part` | `completionOnFixtures` | exhaustive | PASS | caught: completionOnFixtures was violated |
| `refuse-steps-and-owner` | `completionOnFixtures` | exhaustive | PASS | caught: completionOnFixtures was violated |
| `refuse-attester-keyed` | `completionOnFixtures` | exhaustive | PASS | caught: completionOnFixtures was violated |
| `refuse-merge-wait` | `completionOnFixtures` | exhaustive | PASS | caught: completionOnFixtures was violated |
| `refuse-wait-cycle` | `completionOnFixtures` | exhaustive | PASS | caught: completionOnFixtures was violated |
| `action-subReport` | `completionOnFixtures` | exhaustive | PASS | caught: completionOnFixtures was violated |
| `fix-step-order` | `onlyAllowedStartsOnFixtures` | exhaustive | PASS | caught: onlyAllowedStartsOnFixtures was violated |
| `return-destination` | `onlyAllowedStartsOnFixtures` | exhaustive | PASS | caught: onlyAllowedStartsOnFixtures was violated |
| `group-reported` | `onlyAllowedStartsOnFixtures` | exhaustive | PASS | caught: onlyAllowedStartsOnFixtures was violated |
| `default-common-head` | `onlyAllowedStartsOnFixtures` | exhaustive | PASS | caught: onlyAllowedStartsOnFixtures was violated |
| `fix-eligible` | `onlyAllowedStartsOnFixtures` | exhaustive | PASS | caught: onlyAllowedStartsOnFixtures was violated |
| `fix-drained` | `onlyAllowedStartsOnFixtures` | exhaustive | PASS | caught: onlyAllowedStartsOnFixtures was violated |
| `merge-retro` | `oneRetroPerMergeOnFixtures` | exhaustive | PASS | caught: oneRetroPerMergeOnFixtures was violated |
| `early-inputs` | `attestedMergeOnFixtures` | exhaustive | PASS | caught: attestedMergeOnFixtures was violated |
| `v-adopt-head` | `attestedMergeOnFixtures` | exhaustive | PASS | caught: attestedMergeOnFixtures was violated |
| `repeat-attestation` | `measureDecreases` | exhaustive | PASS | caught: measureDecreases was violated |
| `take-offer` | `measureDecreases` | exhaustive | PASS | caught: measureDecreases was violated |

Notes the runner printed:

- note: plan-workflow attestedMerge simulate: no trace in 2000 samples of 60 steps; TLC decides

## Each text and each corpus plan: `gen/report.py`


### ci, approved

| Property | Checker | Result | Distinct states | Time |
| --- | --- | --- | --- | --- |
| `the 16 hold invariants together` | TLC | holds | 33041 | 30 s |
| `attestedMerge` | TLC | counterexample | 19695 | 26 s |
| `onlyAllowedStarts` | TLC | counterexample | 330 | 21 s |
| `oneRetroPerMerge` | TLC | counterexample | 8166 | 22 s |
| `completion` | TLC | counterexample | 601 | 21 s |
| `noSilentStuck` | TLC | counterexample | 550 | 22 s |

Counterexample of `attestedMerge` (TLC):

```
State 1: the run of 'done-target-restart', text 'approved'
State 2:
  state.pos.0: -1 -> 0
  state.phase.0: Wait -> Run
  state.sst.0: Idle -> Ready
State 3:
  state.pos.1: -1 -> 0
  state.phase.1: Wait -> Run
  state.sst.1: Idle -> Ready
State 4:
  state.sst.0: Ready -> Active
State 5:
  state.sst.1: Ready -> Active
State 6:
  state.head.0: {} -> {1}
  state.sst.0: Active -> Reported
  state.rep.0.ok: False -> True
  state.rep.0.rd: {} -> {1}
  state.writes.0: 0 -> 1
State 7:
  state.pos.0: 0 -> 1
  state.phase.0: Run -> Last
State 8:
  state.head.1: {} -> {11}
  state.sst.1: Active -> Reported
  state.rep.1.ok: False -> True
  state.rep.1.rd: {} -> {11}
  state.writes.1: 0 -> 1
State 9:
  state.pos.1: 0 -> 1
  state.phase.1: Run -> Last
  state.ci.1: 'none' -> 'pass'
State 10:
  state.pos.2: -1 -> 0
  state.head.2: {} -> {1, 11}
  state.phase.2: Wait -> Run
  state.base.2: {} -> {1, 11}
  state.sst.2: Idle -> Ready
  state.early.2: {} -> {0, 1}
State 11:
  state.sst.2: Ready -> Active
State 12:
  state.sst.2: Active -> Reported
  state.rep.2.ok: False -> True
  state.rep.2.rd: {} -> {1, 11}
  state.passes: {} -> {{agent: 3, rd: {1, 11}, step: 2, target: 0}, {agent: 3, rd: {1, 11}, step: 2, target: 1}}
State 13:
  state.pos.2: 0 -> 1
  state.phase.2: Run -> Last
  state.base.2: {1, 11} -> {}
State 14:
  state.phase.1: Last -> Done
State 15:
  state.phase.2: Last -> Stopped
  state.sst.2: Reported -> Idle
  state.rep.2.ok: True -> False
  state.rep.2.rd: {1, 11} -> {}
  state.notices: {} -> {<<2, 'stopped'>>}
  state.left.stops: 1 -> 0
State 16:
  state.pos.2: 1 -> -1
  state.phase.2: Stopped -> Wait
  state.passes: {{agent: 3, rd: {1, 11}, step: 2, target: 0}, {agent: 3, rd: {1, 11}, step: 2, target: 1}} -> {{agent: 3, rd: {1, 11}, step: 2, target: 1}}
  state.left.versions: 1 -> 0
  state.restarted: {} -> {2}
State 17:
  state.pos.2: -1 -> 0
  state.phase.2: Wait -> Run
  state.base.2: {} -> {1, 11}
  state.sst.2: Idle -> Ready
  state.early.2: {0, 1} -> {0}
State 18:
  state.sst.2: Ready -> Active
State 19:
  state.sst.2: Active -> Reported
  state.rep.2.failed: {} -> {0, 1}
  state.rep.2.rd: {} -> {1, 11}
  state.nfail.2: 0 -> 1
  state.passes: {{agent: 3, rd: {1, 11}, step: 2, target: 1}} -> {}
State 20:
  state.pos.0: 1 -> 0
  state.phase.0: Last -> Run
  state.base.0: {} -> {1}
  state.sst.0: Reported -> Ready
  state.rep.0.ok: True -> False
  state.rep.0.rd: {1} -> {}
  state.notices: {<<2, 'stopped'>>} -> {<<0, 'attestation-failed'>>, <<2, 'stopped'>>}
  state.waitOn.2: {} -> {0}
  state.repairing: {} -> {0}
  state.announce: {} -> {0}
  state.paused: {} -> {2}
State 21:
  state.sst.0: Ready -> Active
State 22:
  state.head.0: {1} -> {1, 2}
  state.sst.0: Active -> Reported
  state.rep.0.ok: False -> True
  state.rep.0.rd: {} -> {1, 2}
  state.writes.0: 1 -> 2
State 23:
  state.pos.0: 0 -> 1
  state.phase.0: Run -> Last
  state.base.0: {1} -> {}
  state.ci.0: 'none' -> 'pass'
  state.repairing: {0} -> {}
State 24:
  state.head.2: {1, 11} -> {1, 11, 2}
  state.base.2: {1, 11} -> {1, 11, 2}
  state.sst.2: Reported -> Ready
  state.rep.2.failed: {0, 1} -> {}
  state.rep.2.rd: {1, 11} -> {}
  state.waitOn.2: {0} -> {}
  state.paused: {2} -> {}
State 25:
  state.sst.2: Ready -> Active
State 26:
  state.sst.2: Active -> Reported
  state.rep.2.ok: False -> True
  state.rep.2.rd: {} -> {1, 11, 2}
  state.passes: {} -> {{agent: 3, rd: {1, 11, 2}, step: 2, target: 0}}
State 27:
  state.pos.2: 0 -> 1
  state.phase.2: Run -> Last
  state.base.2: {1, 11, 2} -> {}
  state.ci.2: 'none' -> 'pass'
State 28:
  state.offers.2: {} -> {1, 2}
  state.announce: {0} -> {}
State 29:
  state.phase.0: Last -> Done
State 30:
  state.phase.2: Last -> Merging
  state.retros.2: 0 -> 1
State 31:
  viol: {} -> {'attestedMerge'}
  state.merges.2: 0 -> 1
  state.phase.2: Merging -> Done
  state.mainSet: {} -> {1, 11, 2}
```

Counterexample of `onlyAllowedStarts` (TLC):

```
State 1: the run of 'stale', text 'approved'
State 2:
  state.pos.0: -1 -> 0
  state.phase.0: Wait -> Run
  state.sst.0: Idle -> Ready
State 3:
  state.sst.0: Ready -> Active
State 4:
  state.sst.0: Active -> Reported
  state.rep.0.failed: {} -> {0}
  state.nfail.0: 0 -> 1
State 5:
  viol: {} -> {'onlyAllowedStarts'}
  state.pos.0: 0 -> 1
  state.sst.1: Idle -> Ready
  state.repairing: {} -> {0}
  state.announce: {} -> {0}
```

Counterexample of `oneRetroPerMerge` (TLC):

```
State 1: the run of 'independent', text 'approved'
State 2:
  state.pos.0: -1 -> 0
  state.phase.0: Wait -> Run
  state.sst.0: Idle -> Ready
State 3:
  state.sst.0: Ready -> Active
State 4:
  state.head.0: {} -> {1}
  state.sst.0: Active -> Reported
  state.rep.0.ok: False -> True
  state.writes.0: 0 -> 1
State 5:
  state.pos.0: 0 -> 1
  state.base.0: {} -> {1}
  state.sst.1: Idle -> Ready
State 6:
  state.sst.1: Ready -> Active
State 7:
  state.sst.1: Active -> Reported
  state.rep.1.ok: False -> True
  state.rep.1.rd: {} -> {1}
  state.passes: {} -> {{agent: 2, rd: {1}, step: 1, target: 0}}
State 8:
  state.pos.0: 1 -> 2
  state.phase.0: Run -> Last
  state.base.0: {1} -> {}
State 9:
  state.ci.0: 'none' -> 'pass'
State 10:
  state.phase.0: Last -> Merging
  state.retros.0: 0 -> 1
State 11:
  state.phase.0: Merging -> Stopped
  state.sst.0: Reported -> Idle
  state.sst.1: Reported -> Idle
  state.rep.0.ok: True -> False
  state.rep.1.ok: True -> False
  state.rep.1.rd: {1} -> {}
  state.notices: {} -> {<<0, 'stopped'>>}
  state.left.stops: 1 -> 0
State 12:
  state.pos.0: 2 -> -1
  state.phase.0: Stopped -> Wait
  state.passes: {{agent: 2, rd: {1}, step: 1, target: 0}} -> {}
  state.left.versions: 1 -> 0
  state.restarted: {} -> {0}
State 13:
  state.pos.0: -1 -> 0
  state.phase.0: Wait -> Run
  state.base.0: {} -> {1}
  state.sst.0: Idle -> Ready
State 14:
  state.sst.0: Ready -> Active
State 15:
  state.head.0: {1} -> {1, 2}
  state.sst.0: Active -> Reported
  state.rep.0.ok: False -> True
  state.writes.0: 1 -> 2
  state.ci.0: 'pass' -> 'none'
State 16:
  state.pos.0: 0 -> 1
  state.base.0: {1} -> {1, 2}
  state.sst.1: Idle -> Ready
State 17:
  state.sst.1: Ready -> Active
State 18:
  state.sst.1: Active -> Reported
  state.rep.1.ok: False -> True
  state.rep.1.rd: {} -> {1, 2}
  state.passes: {} -> {{agent: 2, rd: {1, 2}, step: 1, target: 0}}
State 19:
  state.pos.0: 1 -> 2
  state.phase.0: Run -> Last
  state.base.0: {1, 2} -> {}
State 20:
  state.ci.0: 'none' -> 'pass'
State 21:
  state.phase.0: Last -> Merging
  state.retros.0: 1 -> 2
State 22:
  viol: {} -> {'oneRetroPerMerge'}
  state.merges.0: 0 -> 1
  state.phase.0: Merging -> Done
  state.mainSet: {} -> {1, 2}
```

Counterexample of `completion` (TLC):

```
State 1: the run of 'ineligible', text 'approved'
State 2:
  state.pos.0: -1 -> 0
  state.phase.0: Wait -> Run
  state.sst.0: Idle -> Ready
State 3:
  state.sst.0: Ready -> Active
State 4:
  state.head.0: {} -> {1}
  state.sst.0: Active -> Reported
  state.rep.0.ok: False -> True
  state.writes.0: 0 -> 1
State 5:
  state.pos.0: 0 -> 1
  state.base.0: {} -> {1}
  state.sst.1: Idle -> Ready
  state.sst.2: Idle -> Ready
State 6:
  state.sst.1: Ready -> Active
State 7:
  state.sst.2: Ready -> Active
State 8:
  state.sst.2: Active -> Reported
  state.rep.2.ok: False -> True
  state.rep.2.rd: {} -> {1}
  state.passes: {} -> {{agent: 2, rd: {1}, step: 2, target: 0}}
State 9:
  state.ci.0: 'none' -> 'pass'
```

Counterexample of `noSilentStuck` (TLC):

```
State 1: the run of 'ineligible', text 'approved'
State 2:
  state.pos.0: -1 -> 0
  state.phase.0: Wait -> Run
  state.sst.0: Idle -> Ready
State 3:
  state.sst.0: Ready -> Active
State 4:
  state.head.0: {} -> {1}
  state.sst.0: Active -> Reported
  state.rep.0.ok: False -> True
  state.writes.0: 0 -> 1
State 5:
  state.pos.0: 0 -> 1
  state.base.0: {} -> {1}
  state.sst.1: Idle -> Ready
  state.sst.2: Idle -> Ready
State 6:
  state.sst.1: Ready -> Active
State 7:
  state.sst.2: Ready -> Active
State 8:
  state.sst.2: Active -> Reported
  state.rep.2.ok: False -> True
  state.rep.2.rd: {} -> {1}
  state.passes: {} -> {{agent: 2, rd: {1}, step: 2, target: 0}}
State 9:
  state.ci.0: 'none' -> 'pass'
```

### ci, variant

| Property | Checker | Result | Distinct states | Time |
| --- | --- | --- | --- | --- |
| `the 16 hold invariants together` | TLC | holds | 69776 | 54 s |
| `attestedMerge` | TLC | holds | 69776 | 48 s |
| `onlyAllowedStarts` | TLC | holds | 69776 | 46 s |
| `oneRetroPerMerge` | TLC | counterexample | 24552 | 29 s |
| `completion` | TLC | counterexample | 18445 | 28 s |
| `noSilentStuck` | TLC | holds | 69776 | 52 s |

Counterexample of `oneRetroPerMerge` (TLC):

```
State 1: the run of 'late-return', text 'variant'
State 2:
  state.pos.0: -1 -> 0
  state.phase.0: Wait -> Run
  state.sst.0: Idle -> Ready
State 3:
  state.sst.0: Ready -> Active
State 4:
  state.head.0: {} -> {1}
  state.sst.0: Active -> Reported
  state.rep.0.ok: False -> True
  state.rep.0.rd: {} -> {1}
  state.writes.0: 0 -> 1
State 5:
  state.pos.0: 0 -> 1
  state.phase.0: Run -> Last
State 6:
  state.pos.1: -1 -> 0
  state.head.1: {} -> {1}
  state.phase.1: Wait -> Run
  state.base.1: {} -> {1}
  state.sst.1: Idle -> Ready
  state.early.1: {} -> {0}
State 7:
  state.sst.1: Ready -> Active
State 8:
  state.sst.1: Active -> Reported
  state.rep.1.ok: False -> True
  state.rep.1.rd: {} -> {1}
  state.passes: {} -> {{agent: 2, rd: {1}, step: 1, target: 0}}
  state.toTell.0.known: False -> True
  state.toTell.0.head: {} -> {1}
State 9:
  state.pos.1: 0 -> 1
  state.sst.2: Idle -> Ready
State 10:
  state.sst.2: Ready -> Active
State 11:
  state.sst.2: Active -> Reported
  state.rep.2.ret: -1 -> 0
  state.rep.2.rd: {} -> {1}
  state.nfail.2: 0 -> 1
State 12:
  state.pos.1: 1 -> 0
  state.sst.1: Reported -> Ready
  state.sst.2: Reported -> Idle
  state.rep.1.ok: True -> False
  state.rep.1.rd: {1} -> {}
  state.rep.2.ret: 0 -> -1
  state.rep.2.rd: {1} -> {}
State 13:
  state.ci.0: 'none' -> 'pass'
State 14:
  state.phase.0: Last -> Merging
  state.retros.0: 0 -> 1
State 15:
  state.sst.1: Ready -> Active
State 16:
  state.sst.1: Active -> Reported
  state.rep.1.failed: {} -> {0}
  state.rep.1.rd: {} -> {1}
  state.nfail.1: 0 -> 1
  state.passes: {{agent: 2, rd: {1}, step: 1, target: 0}} -> {}
State 17:
  state.pos.0: 1 -> 0
  state.phase.0: Merging -> Run
  state.base.0: {} -> {1}
  state.sst.0: Reported -> Ready
  state.rep.0.ok: True -> False
  state.rep.0.rd: {1} -> {}
  state.notices: {} -> {<<0, 'attestation-failed'>>}
  state.waitOn.1: {} -> {0}
  state.repairing: {} -> {0}
  state.announce: {} -> {0}
  state.paused: {} -> {1}
State 18:
  state.sst.0: Ready -> Active
State 19:
  state.head.0: {1} -> {1, 2}
  state.sst.0: Active -> Reported
  state.rep.0.ok: False -> True
  state.rep.0.rd: {} -> {1, 2}
  state.writes.0: 1 -> 2
  state.ci.0: 'pass' -> 'none'
State 20:
  state.pos.0: 0 -> 1
  state.phase.0: Run -> Last
  state.base.0: {1} -> {}
  state.repairing: {0} -> {}
State 21:
  state.ci.0: 'none' -> 'pass'
State 22:
  state.head.1: {1} -> {1, 2}
  state.base.1: {1} -> {1, 2}
  state.sst.1: Reported -> Ready
  state.rep.1.failed: {0} -> {}
  state.rep.1.rd: {1} -> {}
  state.waitOn.1: {0} -> {}
  state.paused: {1} -> {}
State 23:
  state.sst.1: Ready -> Active
State 24:
  state.sst.1: Active -> Reported
  state.rep.1.ok: False -> True
  state.rep.1.rd: {} -> {1, 2}
  state.passes: {} -> {{agent: 2, rd: {1, 2}, step: 1, target: 0}}
  state.toTell.0.head: {1} -> {1, 2}
State 25:
  state.phase.0: Last -> Merging
  state.retros.0: 1 -> 2
State 26:
  viol: {} -> {'oneRetroPerMerge'}
  state.merges.0: 0 -> 1
  state.phase.0: Merging -> Done
  state.mainSet: {} -> {1, 2}
```

Counterexample of `completion` (TLC):

```
State 1: the run of 'done-target-restart', text 'variant'
State 2:
  state.pos.0: -1 -> 0
  state.phase.0: Wait -> Run
  state.sst.0: Idle -> Ready
State 3:
  state.pos.1: -1 -> 0
  state.phase.1: Wait -> Run
  state.sst.1: Idle -> Ready
State 4:
  state.sst.0: Ready -> Active
State 5:
  state.sst.1: Ready -> Active
State 6:
  state.head.0: {} -> {1}
  state.sst.0: Active -> Reported
  state.rep.0.ok: False -> True
  state.rep.0.rd: {} -> {1}
  state.writes.0: 0 -> 1
State 7:
  state.pos.0: 0 -> 1
  state.phase.0: Run -> Last
State 8:
  state.head.1: {} -> {11}
  state.sst.1: Active -> Reported
  state.rep.1.ok: False -> True
  state.rep.1.rd: {} -> {11}
  state.writes.1: 0 -> 1
State 9:
  state.pos.1: 0 -> 1
  state.phase.1: Run -> Last
  state.ci.1: 'none' -> 'pass'
State 10:
  state.pos.2: -1 -> 0
  state.head.2: {} -> {1, 11}
  state.phase.2: Wait -> Run
  state.base.2: {} -> {1, 11}
  state.sst.2: Idle -> Ready
  state.early.2: {} -> {0, 1}
State 11:
  state.sst.2: Ready -> Active
State 12:
  state.sst.2: Active -> Reported
  state.rep.2.ok: False -> True
  state.rep.2.rd: {} -> {1, 11}
  state.passes: {} -> {{agent: 3, rd: {1, 11}, step: 2, target: 0}, {agent: 3, rd: {1, 11}, step: 2, target: 1}}
  state.toTell.0.known: False -> True
  state.toTell.0.head: {} -> {1}
  state.toTell.1.known: False -> True
  state.toTell.1.head: {} -> {11}
State 13:
  state.pos.2: 0 -> 1
  state.phase.2: Run -> Last
  state.base.2: {1, 11} -> {}
State 14:
  state.offers.2: {} -> {1}
  state.sent.0.known: False -> True
  state.sent.0.head: {} -> {1}
  state.toTell.0.known: True -> False
  state.toTell.0.head: {1} -> {}
State 15:
  state.offers.2: {1} -> {1, 11}
  state.sent.1.known: False -> True
  state.sent.1.head: {} -> {11}
  state.toTell.1.known: True -> False
  state.toTell.1.head: {11} -> {}
State 16:
  state.phase.1: Last -> Done
State 17:
  state.phase.2: Last -> Stopped
  state.sst.2: Reported -> Idle
  state.rep.2.ok: True -> False
  state.rep.2.rd: {1, 11} -> {}
  state.notices: {} -> {<<2, 'stopped'>>}
  state.left.stops: 1 -> 0
State 18:
  state.pos.2: 1 -> -1
  state.phase.2: Stopped -> Wait
  state.passes: {{agent: 3, rd: {1, 11}, step: 2, target: 0}, {agent: 3, rd: {1, 11}, step: 2, target: 1}} -> {{agent: 3, rd: {1, 11}, step: 2, target: 1}}
  state.offers.2: {1, 11} -> {}
  state.left.versions: 1 -> 0
  state.restarted: {} -> {2}
State 19:
  state.pos.2: -1 -> 0
  state.phase.2: Wait -> Run
  state.base.2: {} -> {1, 11}
  state.sst.2: Idle -> Ready
  state.early.2: {0, 1} -> {0}
State 20:
  state.sst.2: Ready -> Active
State 21:
  state.defects: 0 -> 1
  state.sst.2: Active -> Reported
  state.rep.2.ok: False -> True
  state.rep.2.rd: {} -> {1, 11}
  state.nfail.2: 0 -> 1
  state.notices: {<<2, 'stopped'>>} -> {<<1, 'late-defect'>>, <<2, 'stopped'>>}
State 22:
  state.pos.2: 0 -> 1
  state.phase.2: Run -> Last
  state.base.2: {1, 11} -> {}
  state.ci.2: 'none' -> 'pass'
State 23:
  state.ci.0: 'none' -> 'pass'
```



### INFRA-1042-normal, approved

| Property | Checker | Result | Distinct states | Time |
| --- | --- | --- | --- | --- |
| `the 12 hold invariants together` | TLC | does not fit the budget | 410,842 | 1800 s |
| `the 12 hold invariants together` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 51 s |
| `attestedMerge` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 49 s |
| `onlyAllowedStarts` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 47 s |
| `oneRetroPerMerge` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 43 s |
| `completion` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 47 s |
| `noSilentStuck` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 48 s |

### INFRA-1042-normal, variant

| Property | Checker | Result | Distinct states | Time |
| --- | --- | --- | --- | --- |
| `the 12 hold invariants together` | TLC | does not fit the budget | 387,353 | 1800 s |
| `the 12 hold invariants together` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 53 s |
| `attestedMerge` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 48 s |
| `onlyAllowedStarts` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 48 s |
| `oneRetroPerMerge` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 47 s |
| `completion` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 52 s |
| `noSilentStuck` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 52 s |



### INFRA-1042-speed, approved

| Property | Checker | Result | Distinct states | Time |
| --- | --- | --- | --- | --- |
| `the 12 hold invariants together` | TLC | does not fit the budget | 330,107 | 1800 s |
| `the 12 hold invariants together` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 147 s |
| `attestedMerge` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 146 s |
| `onlyAllowedStarts` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 146 s |
| `oneRetroPerMerge` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 149 s |
| `completion` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 153 s |
| `noSilentStuck` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 154 s |

### INFRA-1042-speed, variant

| Property | Checker | Result | Distinct states | Time |
| --- | --- | --- | --- | --- |
| `the 12 hold invariants together` | TLC | does not fit the budget | 251,077 | 1800 s |
| `the 12 hold invariants together` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 162 s |
| `attestedMerge` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 158 s |
| `onlyAllowedStarts` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 157 s |
| `oneRetroPerMerge` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 159 s |
| `completion` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 166 s |
| `noSilentStuck` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 166 s |



### INFRA-1232-normal, approved

| Property | Checker | Result | Distinct states | Time |
| --- | --- | --- | --- | --- |
| `the 12 hold invariants together` | TLC | holds | 13082 | 27 s |
| `attestedMerge` | TLC | holds | 13082 | 25 s |
| `onlyAllowedStarts` | TLC | holds | 13082 | 25 s |
| `oneRetroPerMerge` | TLC | holds | 13082 | 27 s |
| `completion` | TLC | counterexample | 7847 | 25 s |
| `noSilentStuck` | TLC | holds | 13082 | 30 s |

Counterexample of `completion` (TLC):

```
State 1: the run of 'INFRA-1232-normal', text 'approved'
State 2:
  state.phase.1: Wait -> Run
  state.pos.1: -1 -> 0
  state.sst.1: Idle -> Ready
State 3:
  state.phase.0: Wait -> Run
  state.pos.0: -1 -> 0
  state.sst.0: Idle -> Ready
State 4:
  state.sst.0: Ready -> Active
State 5:
  state.sst.1: Ready -> Active
State 6:
  state.head.0: {} -> {1}
  state.sst.0: Active -> Reported
  state.rep.0.ok: False -> True
  state.rep.0.rd: {} -> {1}
  state.writes.0: 0 -> 1
State 7:
  state.phase.0: Run -> Last
  state.pos.0: 0 -> 1
State 8:
  state.head.1: {} -> {11}
  state.sst.1: Active -> Reported
  state.rep.1.ok: False -> True
  state.rep.1.rd: {} -> {11}
  state.writes.1: 0 -> 1
State 9:
  state.phase.1: Run -> Last
  state.pos.1: 0 -> 1
  state.ci.1: 'none' -> 'pass'
State 10:
  state.head.2: {} -> {1, 11}
  state.phase.2: Wait -> Run
  state.pos.2: -1 -> 0
  state.base.2: {} -> {1, 11}
  state.sst.2: Idle -> Ready
  state.early.2: {} -> {0, 1}
State 11:
  state.sst.2: Ready -> Active
State 12:
  state.sst.2: Active -> Reported
  state.rep.2.ok: False -> True
  state.rep.2.rd: {} -> {1, 11}
  state.passes: {} -> {{rd: {1, 11}, agent: 3, step: 2, target: 0}, {rd: {1, 11}, agent: 3, step: 2, target: 1}}
State 13:
  state.pos.2: 0 -> 1
  state.sst.3: Idle -> Ready
State 14:
  state.sst.3: Ready -> Active
State 15:
  state.sst.3: Active -> Reported
  state.rep.3.ok: False -> True
  state.rep.3.rd: {} -> {1, 11}
  state.passes: {{rd: {1, 11}, agent: 3, step: 2, target: 0}, {rd: {1, 11}, agent: 3, step: 2, target: 1}} -> {{rd: {1, 11}, agent: 3, step: 2, target: 0}, {rd: {1, 11}, agent: 3, step: 2, target: 1}, {rd: {1, 11}, agent: 4, step: 3, target: 0}, {rd: {1, 11}, agent: 4, step: 3, target: 1}}
State 16:
  state.pos.2: 1 -> 2
  state.sst.4: Idle -> Ready
State 17:
  state.phase.1: Last -> Done
State 18:
  state.sst.4: Ready -> Active
State 19:
  state.sst.4: Active -> Reported
  state.rep.4.ret: -1 -> 0
  state.rep.4.rd: {} -> {1, 11}
  state.nfail.4: 0 -> 1
State 20:
  state.pos.2: 2 -> 0
  state.sst.2: Reported -> Ready
  state.sst.3: Reported -> Idle
  state.sst.4: Reported -> Idle
  state.rep.2.ok: True -> False
  state.rep.2.rd: {1, 11} -> {}
  state.rep.3.ok: True -> False
  state.rep.3.rd: {1, 11} -> {}
  state.rep.4.ret: 0 -> -1
  state.rep.4.rd: {1, 11} -> {}
State 21:
  state.sst.2: Ready -> Active
State 22:
  state.sst.2: Active -> Reported
  state.rep.2.failed: {} -> {0, 1}
  state.rep.2.rd: {} -> {1, 11}
  state.nfail.2: 0 -> 1
  state.passes: {{rd: {1, 11}, agent: 3, step: 2, target: 0}, {rd: {1, 11}, agent: 3, step: 2, target: 1}, {rd: {1, 11}, agent: 4, step: 3, target: 0}, {rd: {1, 11}, agent: 4, step: 3, target: 1}} -> {{rd: {1, 11}, agent: 4, step: 3, target: 0}, {rd: {1, 11}, agent: 4, step: 3, target: 1}}
State 23:
  state.phase.0: Last -> Run
  state.pos.0: 1 -> 0
  state.base.0: {} -> {1}
  state.sst.0: Reported -> Ready
  state.rep.0.ok: True -> False
  state.rep.0.rd: {1} -> {}
  state.notices: {} -> {<<0, 'attestation-failed'>>}
  state.waitOn.2: {} -> {0}
  state.repairing: {} -> {0}
  state.announce: {} -> {0}
  state.paused: {} -> {2}
State 24:
  state.sst.0: Ready -> Active
State 25:
  state.head.0: {1} -> {1, 2}
  state.sst.0: Active -> Reported
  state.rep.0.ok: False -> True
  state.rep.0.rd: {} -> {1, 2}
  state.writes.0: 1 -> 2
State 26:
  state.phase.0: Run -> Last
  state.pos.0: 0 -> 1
  state.base.0: {1} -> {}
  state.ci.0: 'none' -> 'pass'
  state.repairing: {0} -> {}
State 27:
  state.head.2: {1, 11} -> {1, 11, 2}
  state.base.2: {1, 11} -> {1, 11, 2}
  state.sst.2: Reported -> Ready
  state.rep.2.failed: {0, 1} -> {}
  state.rep.2.rd: {1, 11} -> {}
  state.waitOn.2: {0} -> {}
  state.paused: {2} -> {}
State 28:
  state.sst.2: Ready -> Active
State 29:
  state.sst.2: Active -> Reported
  state.rep.2.ok: False -> True
  state.rep.2.rd: {} -> {1, 11, 2}
  state.passes: {{rd: {1, 11}, agent: 4, step: 3, target: 0}, {rd: {1, 11}, agent: 4, step: 3, target: 1}} -> {{rd: {1, 11, 2}, agent: 3, step: 2, target: 0}, {rd: {1, 11}, agent: 4, step: 3, target: 0}, {rd: {1, 11}, agent: 4, step: 3, target: 1}}
State 30:
  state.pos.2: 0 -> 1
  state.sst.3: Idle -> Ready
State 31:
  state.sst.3: Ready -> Active
State 32:
  state.sst.3: Active -> Reported
  state.rep.3.ok: False -> True
  state.rep.3.rd: {} -> {1, 11, 2}
  state.passes: {{rd: {1, 11, 2}, agent: 3, step: 2, target: 0}, {rd: {1, 11}, agent: 4, step: 3, target: 0}, {rd: {1, 11}, agent: 4, step: 3, target: 1}} -> {{rd: {1, 11, 2}, agent: 3, step: 2, target: 0}, {rd: {1, 11, 2}, agent: 4, step: 3, target: 0}, {rd: {1, 11}, agent: 4, step: 3, target: 1}}
State 33:
  state.pos.2: 1 -> 2
  state.sst.4: Idle -> Ready
State 34:
  state.offers.2: {} -> {1, 2}
  state.announce: {0} -> {}
State 35:
  state.phase.0: Last -> Done
State 36:
  state.sst.4: Ready -> Active
State 37:
  state.sst.4: Active -> Reported
  state.rep.4.ok: False -> True
  state.rep.4.rd: {} -> {1, 11, 2}
State 38:
  state.phase.2: Run -> Last
  state.pos.2: 2 -> 3
  state.base.2: {1, 11, 2} -> {}
  state.ci.2: 'none' -> 'pass'
State 39:
  state.offers.2: {1, 2} -> {}
```

### INFRA-1232-normal, variant

| Property | Checker | Result | Distinct states | Time |
| --- | --- | --- | --- | --- |
| `the 12 hold invariants together` | TLC | holds | 18478 | 35 s |
| `attestedMerge` | TLC | holds | 18478 | 33 s |
| `onlyAllowedStarts` | TLC | holds | 18478 | 36 s |
| `oneRetroPerMerge` | TLC | holds | 18478 | 35 s |
| `completion` | TLC | holds | 18478 | 35 s |
| `noSilentStuck` | TLC | holds | 18478 | 34 s |



### INFRA-1702-speed, approved

| Property | Checker | Result | Distinct states | Time |
| --- | --- | --- | --- | --- |
| `the 12 hold invariants together` | TLC | does not fit the budget | 645,355 | 1800 s |
| `the 12 hold invariants together` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 47 s |
| `attestedMerge` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 47 s |
| `onlyAllowedStarts` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 45 s |
| `oneRetroPerMerge` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 45 s |
| `completion` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 51 s |
| `noSilentStuck` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 50 s |

### INFRA-1702-speed, variant

| Property | Checker | Result | Distinct states | Time |
| --- | --- | --- | --- | --- |
| `the 12 hold invariants together` | TLC | does not fit the budget | 441,366 | 1800 s |
| `the 12 hold invariants together` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 60 s |
| `attestedMerge` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 58 s |
| `onlyAllowedStarts` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 58 s |
| `oneRetroPerMerge` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 57 s |
| `completion` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 59 s |
| `noSilentStuck` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 60 s |



### INFRA-1742-normal, approved

| Property | Checker | Result | Distinct states | Time |
| --- | --- | --- | --- | --- |
| `the 12 hold invariants together` | TLC | does not fit the budget | 2,261,856 | 1800 s |
| `the 12 hold invariants together` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 15 s |
| `attestedMerge` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 15 s |
| `onlyAllowedStarts` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 14 s |
| `oneRetroPerMerge` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 13 s |
| `completion` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | counterexample: completion | | 11 s |
| `noSilentStuck` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 15 s |

### INFRA-1742-normal, variant

| Property | Checker | Result | Distinct states | Time |
| --- | --- | --- | --- | --- |
| `the 12 hold invariants together` | TLC | does not fit the budget | 1,857,955 | 1800 s |
| `the 12 hold invariants together` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 14 s |
| `attestedMerge` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 14 s |
| `onlyAllowedStarts` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 14 s |
| `oneRetroPerMerge` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 13 s |
| `completion` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 14 s |
| `noSilentStuck` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 15 s |



### INFRA-2043-speed, approved

| Property | Checker | Result | Distinct states | Time |
| --- | --- | --- | --- | --- |
| `the 12 hold invariants together` | TLC | does not fit the budget | 1,676,139 | 1800 s |
| `the 12 hold invariants together` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 17 s |
| `attestedMerge` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 17 s |
| `onlyAllowedStarts` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 17 s |
| `oneRetroPerMerge` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 16 s |
| `completion` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | counterexample: completion | | 17 s |
| `noSilentStuck` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 17 s |

### INFRA-2043-speed, variant

| Property | Checker | Result | Distinct states | Time |
| --- | --- | --- | --- | --- |
| `the 12 hold invariants together` | TLC | does not fit the budget | 1,360,268 | 1800 s |
| `the 12 hold invariants together` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 17 s |
| `attestedMerge` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 17 s |
| `onlyAllowedStarts` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 17 s |
| `oneRetroPerMerge` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 17 s |
| `completion` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 18 s |
| `noSilentStuck` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 17 s |



### INFRA-3193-normal, approved

| Property | Checker | Result | Distinct states | Time |
| --- | --- | --- | --- | --- |
| `the 12 hold invariants together` | TLC | holds | 244416 | 464 s |
| `attestedMerge` | TLC | holds | 244416 | 442 s |
| `onlyAllowedStarts` | TLC | holds | 244416 | 514 s |
| `oneRetroPerMerge` | TLC | holds | 244416 | 529 s |
| `completion` | TLC | holds | 244416 | 576 s |
| `noSilentStuck` | TLC | holds | 244416 | 628 s |

### INFRA-3193-normal, variant

| Property | Checker | Result | Distinct states | Time |
| --- | --- | --- | --- | --- |
| `the 12 hold invariants together` | TLC | holds | 418120 | 1237 s |
| `attestedMerge` | TLC | holds | 418120 | 937 s |
| `onlyAllowedStarts` | TLC | holds | 418120 | 915 s |
| `oneRetroPerMerge` | TLC | holds | 418120 | 917 s |
| `completion` | TLC | holds | 418120 | 796 s |
| `noSilentStuck` | TLC | holds | 418120 | 966 s |



### INFRA-3348-speed, approved

| Property | Checker | Result | Distinct states | Time |
| --- | --- | --- | --- | --- |
| `the 12 hold invariants together` | TLC | does not fit the budget | 460,346 | 1800 s |
| `the 12 hold invariants together` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 65 s |
| `attestedMerge` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 72 s |
| `onlyAllowedStarts` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 66 s |
| `oneRetroPerMerge` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 70 s |
| `completion` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 78 s |
| `noSilentStuck` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 76 s |

### INFRA-3348-speed, variant

| Property | Checker | Result | Distinct states | Time |
| --- | --- | --- | --- | --- |
| `the 12 hold invariants together` | TLC | does not fit the budget | 250,316 | 1800 s |
| `the 12 hold invariants together` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 77 s |
| `attestedMerge` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 78 s |
| `onlyAllowedStarts` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 72 s |
| `oneRetroPerMerge` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 73 s |
| `completion` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 77 s |
| `noSilentStuck` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 80 s |



### INFRA-3585-normal, approved

| Property | Checker | Result | Distinct states | Time |
| --- | --- | --- | --- | --- |
| `the 12 hold invariants together` | TLC | holds | 724732 | 839 s |
| `attestedMerge` | TLC | holds | 724732 | 947 s |
| `onlyAllowedStarts` | TLC | holds | 724732 | 1039 s |
| `oneRetroPerMerge` | TLC | holds | 724732 | 1139 s |
| `completion` | TLC | counterexample | 118378 | 177 s |
| `noSilentStuck` | TLC | holds | 724732 | 807 s |

Counterexample of `completion`:

```
State 1: the run of 'INFRA-3585-normal', text 'approved'
State 2:
  state.phase.1: Wait -> Run
  state.pos.1: -1 -> 0
  state.sst.1: Idle -> Ready
State 3:
  state.phase.0: Wait -> Run
  state.pos.0: -1 -> 0
  state.sst.0: Idle -> Ready
State 4:
  state.sst.0: Ready -> Active
State 5:
  state.sst.1: Ready -> Active
State 6:
  state.head.0: {} -> {1}
  state.sst.0: Active -> Reported
  state.rep.0.ok: False -> True
  state.rep.0.rd: {} -> {1}
  state.writes.0: 0 -> 1
State 7:
  state.phase.0: Run -> Last
  state.pos.0: 0 -> 1
State 8:
  state.head.1: {} -> {11}
  state.sst.1: Active -> Reported
  state.rep.1.ok: False -> True
  state.rep.1.rd: {} -> {11}
  state.writes.1: 0 -> 1
State 9:
  state.phase.1: Run -> Last
  state.pos.1: 0 -> 1
  state.ci.1: 'none' -> 'pass'
State 10:
  state.head.2: {} -> {1, 11}
  state.phase.2: Wait -> Run
  state.pos.2: -1 -> 0
  state.base.2: {} -> {1, 11}
  state.sst.2: Idle -> Ready
  state.early.2: {} -> {0, 1}
State 11:
  state.sst.2: Ready -> Active
State 12:
  state.head.2: {1, 11} -> {1, 11, 21}
  state.sst.2: Active -> Reported
  state.rep.2.ok: False -> True
  state.rep.2.rd: {} -> {1, 11, 21}
  state.writes.2: 0 -> 1
State 13:
  state.phase.2: Run -> Last
  state.pos.2: 0 -> 1
  state.base.2: {1, 11} -> {}
State 14:
  state.head.3: {} -> {1, 11, 21}
  state.phase.3: Wait -> Run
  state.pos.3: -1 -> 0
  state.base.3: {} -> {1, 11, 21}
  state.sst.3: Idle -> Ready
  state.sst.4: Idle -> Ready
  state.early.3: {} -> {0, 1, 2}
State 15:
  state.sst.3: Ready -> Active
State 16:
  state.sst.4: Ready -> Active
State 17:
  state.sst.3: Active -> Reported
  state.rep.3.failed: {} -> {0}
  state.rep.3.rd: {} -> {1, 11, 21}
  state.nfail.3: 0 -> 1
State 18:
  state.sst.4: Active -> Reported
  state.rep.4.failed: {} -> {0}
  state.rep.4.rd: {} -> {1, 11, 21}
  state.nfail.4: 0 -> 1
State 19:
  state.phase.0: Last -> Run
  state.pos.0: 1 -> 0
  state.base.0: {} -> {1}
  state.sst.0: Reported -> Ready
  state.rep.0.ok: True -> False
  state.rep.0.rd: {1} -> {}
  state.notices: {} -> {<<0, 'attestation-failed'>>}
  state.waitOn.3: {} -> {0}
  state.repairing: {} -> {0}
  state.announce: {} -> {0}
  state.paused: {} -> {3}
State 20:
  state.sst.0: Ready -> Active
State 21:
  state.head.0: {1} -> {1, 2}
  state.sst.0: Active -> Reported
  state.rep.0.ok: False -> True
  state.rep.0.rd: {} -> {1, 2}
  state.writes.0: 1 -> 2
State 22:
  state.phase.0: Run -> Last
  state.pos.0: 0 -> 1
  state.base.0: {1} -> {}
  state.ci.0: 'none' -> 'pass'
  state.repairing: {0} -> {}
State 23:
  state.head.3: {1, 11, 21} -> {1, 11, 2, 21}
  state.base.3: {1, 11, 21} -> {1, 11, 2, 21}
  state.sst.3: Reported -> Ready
  state.sst.4: Reported -> Ready
  state.rep.3.failed: {0} -> {}
  state.rep.3.rd: {1, 11, 21} -> {}
  state.rep.4.failed: {0} -> {}
  state.rep.4.rd: {1, 11, 21} -> {}
  state.waitOn.3: {0} -> {}
  state.paused: {3} -> {}
State 24:
  state.sst.3: Ready -> Active
State 25:
  state.sst.4: Ready -> Active
State 26:
  state.sst.3: Active -> Reported
  state.rep.3.ok: False -> True
  state.rep.3.rd: {} -> {1, 11, 2, 21}
  state.passes: {} -> {{rd: {1, 11, 2, 21}, agent: 3, step: 3, target: 0}, {rd: {1, 11, 2, 21}, agent: 3, step: 3, target: 1}, {rd: {1, 11, 2, 21}, agent: 3, step: 3, target: 2}}
State 27:
  state.sst.4: Active -> Reported
  state.rep.4.ok: False -> True
  state.rep.4.rd: {} -> {1, 11, 2, 21}
  state.passes: {{rd: {1, 11, 2, 21}, agent: 3, step: 3, target: 0}, {rd: {1, 11, 2, 21}, agent: 3, step: 3, target: 1}, {rd: {1, 11, 2, 21}, agent: 3, step: 3, target: 2}} -> {{rd: {1, 11, 2, 21}, agent: 3, step: 3, target: 0}, {rd: {1, 11, 2, 21}, agent: 3, step: 3, target: 1}, {rd: {1, 11, 2, 21}, agent: 3, step: 3, target: 2}, {rd: {1, 11, 2, 21}, agent: 4, step: 4, target: 0}, {rd: {1, 11, 2, 21}, agent: 4, step: 4, target: 1}, {rd: {1, 11, 2, 21}, agent: 4, step: 4, target: 2}}
State 28:
  state.pos.3: 0 -> 1
  state.sst.5: Idle -> Ready
State 29:
  state.offers.2: {} -> {1, 2}
  state.offers.3: {} -> {1, 2}
  state.announce: {0} -> {}
State 30:
  state.phase.0: Last -> Done
State 31:
  state.phase.1: Last -> Done
State 32:
  state.sst.5: Ready -> Active
State 33:
  state.sst.5: Active -> Reported
  state.rep.5.ok: False -> True
  state.rep.5.rd: {} -> {1, 11, 2, 21}
State 34:
  state.phase.3: Run -> Last
  state.pos.3: 1 -> 2
  state.base.3: {1, 11, 2, 21} -> {}
  state.ci.3: 'none' -> 'pass'
State 35:
  state.phase.3: Last -> Merging
  state.retros.3: 0 -> 1
State 36:
  state.head.2: {1, 11, 21} -> {1, 11, 2, 21}
  state.offers.2: {1, 2} -> {}
State 37:
  state.offers.3: {1, 2} -> {}
State 38:
  state.ci.2: 'none' -> 'pass'
```

### INFRA-3585-normal, variant

| Property | Checker | Result | Distinct states | Time |
| --- | --- | --- | --- | --- |
| `the 12 hold invariants together` | TLC | does not fit the budget | 1,338,920 | 1800 s |
| `the 12 hold invariants together` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 21 s |
| `attestedMerge` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 19 s |
| `onlyAllowedStarts` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 19 s |
| `oneRetroPerMerge` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 20 s |
| `completion` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 19 s |
| `noSilentStuck` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 20 s |



### INFRA-4681-normal, approved

| Property | Checker | Result | Distinct states | Time |
| --- | --- | --- | --- | --- |
| `the 12 hold invariants together` | TLC | holds | 137504 | 95 s |
| `attestedMerge` | TLC | holds | 137504 | 101 s |
| `onlyAllowedStarts` | TLC | holds | 137504 | 102 s |
| `oneRetroPerMerge` | TLC | holds | 137504 | 89 s |
| `completion` | TLC | holds | 137504 | 93 s |
| `noSilentStuck` | TLC | holds | 137504 | 94 s |

### INFRA-4681-normal, variant

| Property | Checker | Result | Distinct states | Time |
| --- | --- | --- | --- | --- |
| `the 12 hold invariants together` | TLC | holds | 175960 | 143 s |
| `attestedMerge` | TLC | holds | 175960 | 150 s |
| `onlyAllowedStarts` | TLC | holds | 175960 | 147 s |
| `oneRetroPerMerge` | TLC | holds | 175960 | 149 s |
| `completion` | TLC | holds | 175960 | 144 s |
| `noSilentStuck` | TLC | holds | 175960 | 135 s |



### INFRA-4681-speed, approved

| Property | Checker | Result | Distinct states | Time |
| --- | --- | --- | --- | --- |
| `the 12 hold invariants together` | TLC | does not fit the budget | 1,744,756 | 1800 s |
| `the 12 hold invariants together` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 14 s |
| `attestedMerge` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 14 s |
| `onlyAllowedStarts` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 14 s |
| `oneRetroPerMerge` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 14 s |
| `completion` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 15 s |
| `noSilentStuck` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 15 s |

### INFRA-4681-speed, variant

| Property | Checker | Result | Distinct states | Time |
| --- | --- | --- | --- | --- |
| `the 12 hold invariants together` | TLC | does not fit the budget | 1,380,254 | 1800 s |
| `the 12 hold invariants together` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 17 s |
| `attestedMerge` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 17 s |
| `onlyAllowedStarts` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 17 s |
| `oneRetroPerMerge` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 17 s |
| `completion` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 19 s |
| `noSilentStuck` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 19 s |



### INFRA-479-normal, approved

| Property | Checker | Result | Distinct states | Time |
| --- | --- | --- | --- | --- |
| `the 12 hold invariants together` | TLC | does not fit the budget | 395,785 | 1800 s |
| `the 12 hold invariants together` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 65 s |
| `attestedMerge` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 64 s |
| `onlyAllowedStarts` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 63 s |
| `oneRetroPerMerge` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 64 s |
| `completion` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 67 s |
| `noSilentStuck` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 68 s |

### INFRA-479-normal, variant

| Property | Checker | Result | Distinct states | Time |
| --- | --- | --- | --- | --- |
| `the 12 hold invariants together` | TLC | does not fit the budget | 368,997 | 1800 s |
| `the 12 hold invariants together` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 82 s |
| `attestedMerge` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 79 s |
| `onlyAllowedStarts` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 76 s |
| `oneRetroPerMerge` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 78 s |
| `completion` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 82 s |
| `noSilentStuck` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 89 s |



### INFRA-57-normal, approved

| Property | Checker | Result | Distinct states | Time |
| --- | --- | --- | --- | --- |
| `the 12 hold invariants together` | TLC | does not fit the budget | 461,857 | 1800 s |
| `the 12 hold invariants together` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 82 s |
| `attestedMerge` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 81 s |
| `onlyAllowedStarts` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 82 s |
| `oneRetroPerMerge` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 82 s |
| `completion` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 87 s |
| `noSilentStuck` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 87 s |

### INFRA-57-normal, variant

| Property | Checker | Result | Distinct states | Time |
| --- | --- | --- | --- | --- |
| `the 12 hold invariants together` | TLC | does not fit the budget | 558,450 | 1800 s |
| `the 12 hold invariants together` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 101 s |
| `attestedMerge` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 102 s |
| `onlyAllowedStarts` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 105 s |
| `oneRetroPerMerge` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 106 s |
| `completion` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 103 s |
| `noSilentStuck` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 111 s |



### INFRA-988-speed, approved

| Property | Checker | Result | Distinct states | Time |
| --- | --- | --- | --- | --- |
| `the 12 hold invariants together` | TLC | does not fit the budget | 264,359 | 1800 s |
| `the 12 hold invariants together` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 394 s |
| `attestedMerge` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 384 s |
| `onlyAllowedStarts` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 399 s |
| `oneRetroPerMerge` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 412 s |
| `completion` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 435 s |
| `noSilentStuck` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 424 s |

### INFRA-988-speed, variant

| Property | Checker | Result | Distinct states | Time |
| --- | --- | --- | --- | --- |
| `the 12 hold invariants together` | TLC | does not fit the budget | 168,869 | 1800 s |
| `the 12 hold invariants together` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 426 s |
| `attestedMerge` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 437 s |
| `onlyAllowedStarts` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 457 s |
| `oneRetroPerMerge` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 434 s |
| `completion` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 449 s |
| `noSilentStuck` | Quint simulator, --max-samples=500 --max-steps=200 --seed=0x6542 | no violation found | | 460 s |



### deep, approved

| Property | Checker | Result | Distinct states | Time |
| --- | --- | --- | --- | --- |
| `the 16 hold invariants together` | TLC | holds | 56301 | 70 s |
| `attestedMerge` | TLC | counterexample | 25156 | 50 s |
| `onlyAllowedStarts` | TLC | counterexample | 341 | 35 s |
| `oneRetroPerMerge` | TLC | counterexample | 10882 | 38 s |
| `completion` | TLC | counterexample | 748 | 32 s |
| `noSilentStuck` | TLC | counterexample | 694 | 29 s |

Counterexample of `attestedMerge` (TLC):

```
State 1: the run of 'done-target-restart', text 'approved'
State 2:
  state.pos.1: -1 -> 0
  state.phase.1: Wait -> Run
  state.sst.1: Idle -> Ready
State 3:
  state.pos.0: -1 -> 0
  state.phase.0: Wait -> Run
  state.sst.0: Idle -> Ready
State 4:
  state.sst.0: Ready -> Active
State 5:
  state.sst.1: Ready -> Active
State 6:
  state.head.0: {} -> {1}
  state.sst.0: Active -> Reported
  state.rep.0.ok: False -> True
  state.rep.0.rd: {} -> {1}
  state.writes.0: 0 -> 1
State 7:
  state.pos.0: 0 -> 1
  state.phase.0: Run -> Last
State 8:
  state.head.1: {} -> {11}
  state.sst.1: Active -> Reported
  state.rep.1.ok: False -> True
  state.rep.1.rd: {} -> {11}
  state.writes.1: 0 -> 1
State 9:
  state.pos.1: 0 -> 1
  state.phase.1: Run -> Last
  state.ci.1: 'none' -> 'pass'
State 10:
  state.pos.2: -1 -> 0
  state.head.2: {} -> {1, 11}
  state.phase.2: Wait -> Run
  state.base.2: {} -> {1, 11}
  state.sst.2: Idle -> Ready
  state.early.2: {} -> {0, 1}
State 11:
  state.sst.2: Ready -> Active
State 12:
  state.sst.2: Active -> Reported
  state.rep.2.ok: False -> True
  state.rep.2.rd: {} -> {1, 11}
  state.passes: {} -> {{agent: 3, rd: {1, 11}, step: 2, target: 0}, {agent: 3, rd: {1, 11}, step: 2, target: 1}}
State 13:
  state.pos.2: 0 -> 1
  state.phase.2: Run -> Last
  state.base.2: {1, 11} -> {}
State 14:
  state.phase.1: Last -> Done
State 15:
  state.phase.2: Last -> Stopped
  state.sst.2: Reported -> Idle
  state.rep.2.ok: True -> False
  state.rep.2.rd: {1, 11} -> {}
  state.notices: {} -> {<<2, 'stopped'>>}
  state.left.stops: 1 -> 0
State 16:
  state.pos.2: 1 -> -1
  state.phase.2: Stopped -> Wait
  state.passes: {{agent: 3, rd: {1, 11}, step: 2, target: 0}, {agent: 3, rd: {1, 11}, step: 2, target: 1}} -> {{agent: 3, rd: {1, 11}, step: 2, target: 1}}
  state.left.versions: 1 -> 0
  state.restarted: {} -> {2}
State 17:
  state.pos.2: -1 -> 0
  state.phase.2: Wait -> Run
  state.base.2: {} -> {1, 11}
  state.sst.2: Idle -> Ready
  state.early.2: {0, 1} -> {0}
State 18:
  state.sst.2: Ready -> Active
State 19:
  state.sst.2: Active -> Reported
  state.rep.2.failed: {} -> {0, 1}
  state.rep.2.rd: {} -> {1, 11}
  state.nfail.2: 0 -> 1
  state.passes: {{agent: 3, rd: {1, 11}, step: 2, target: 1}} -> {}
State 20:
  state.pos.0: 1 -> 0
  state.phase.0: Last -> Run
  state.base.0: {} -> {1}
  state.sst.0: Reported -> Ready
  state.rep.0.ok: True -> False
  state.rep.0.rd: {1} -> {}
  state.notices: {<<2, 'stopped'>>} -> {<<0, 'attestation-failed'>>, <<2, 'stopped'>>}
  state.waitOn.2: {} -> {0}
  state.repairing: {} -> {0}
  state.announce: {} -> {0}
  state.paused: {} -> {2}
State 21:
  state.sst.0: Ready -> Active
State 22:
  state.head.0: {1} -> {1, 2}
  state.sst.0: Active -> Reported
  state.rep.0.ok: False -> True
  state.rep.0.rd: {} -> {1, 2}
  state.writes.0: 1 -> 2
State 23:
  state.pos.0: 0 -> 1
  state.phase.0: Run -> Last
  state.base.0: {1} -> {}
  state.ci.0: 'none' -> 'pass'
  state.repairing: {0} -> {}
State 24:
  state.head.2: {1, 11} -> {1, 11, 2}
  state.base.2: {1, 11} -> {1, 11, 2}
  state.sst.2: Reported -> Ready
  state.rep.2.failed: {0, 1} -> {}
  state.rep.2.rd: {1, 11} -> {}
  state.waitOn.2: {0} -> {}
  state.paused: {2} -> {}
State 25:
  state.sst.2: Ready -> Active
State 26:
  state.sst.2: Active -> Reported
  state.rep.2.ok: False -> True
  state.rep.2.rd: {} -> {1, 11, 2}
  state.passes: {} -> {{agent: 3, rd: {1, 11, 2}, step: 2, target: 0}}
State 27:
  state.pos.2: 0 -> 1
  state.phase.2: Run -> Last
  state.base.2: {1, 11, 2} -> {}
  state.ci.2: 'none' -> 'pass'
State 28:
  state.offers.2: {} -> {1, 2}
  state.announce: {0} -> {}
State 29:
  state.phase.0: Last -> Done
State 30:
  state.phase.2: Last -> Merging
  state.retros.2: 0 -> 1
State 31:
  viol: {} -> {'attestedMerge'}
  state.merges.2: 0 -> 1
  state.phase.2: Merging -> Done
  state.mainSet: {} -> {1, 11, 2}
```

Counterexample of `onlyAllowedStarts` (TLC):

```
State 1: the run of 'stale', text 'approved'
State 2:
  state.pos.0: -1 -> 0
  state.phase.0: Wait -> Run
  state.sst.0: Idle -> Ready
State 3:
  state.sst.0: Ready -> Active
State 4:
  state.sst.0: Active -> Reported
  state.rep.0.failed: {} -> {0}
  state.nfail.0: 0 -> 1
State 5:
  viol: {} -> {'onlyAllowedStarts'}
  state.pos.0: 0 -> 1
  state.sst.1: Idle -> Ready
  state.repairing: {} -> {0}
  state.announce: {} -> {0}
```

Counterexample of `oneRetroPerMerge` (TLC):

```
State 1: the run of 'independent', text 'approved'
State 2:
  state.pos.0: -1 -> 0
  state.phase.0: Wait -> Run
  state.sst.0: Idle -> Ready
State 3:
  state.sst.0: Ready -> Active
State 4:
  state.head.0: {} -> {1}
  state.sst.0: Active -> Reported
  state.rep.0.ok: False -> True
  state.writes.0: 0 -> 1
State 5:
  state.pos.0: 0 -> 1
  state.base.0: {} -> {1}
  state.sst.1: Idle -> Ready
State 6:
  state.sst.1: Ready -> Active
State 7:
  state.sst.1: Active -> Reported
  state.rep.1.ok: False -> True
  state.rep.1.rd: {} -> {1}
  state.passes: {} -> {{agent: 2, rd: {1}, step: 1, target: 0}}
State 8:
  state.pos.0: 1 -> 2
  state.phase.0: Run -> Last
  state.base.0: {1} -> {}
State 9:
  state.ci.0: 'none' -> 'pass'
State 10:
  state.phase.0: Last -> Merging
  state.retros.0: 0 -> 1
State 11:
  state.phase.0: Merging -> Stopped
  state.sst.0: Reported -> Idle
  state.sst.1: Reported -> Idle
  state.rep.0.ok: True -> False
  state.rep.1.ok: True -> False
  state.rep.1.rd: {1} -> {}
  state.notices: {} -> {<<0, 'stopped'>>}
  state.left.stops: 1 -> 0
State 12:
  state.pos.0: 2 -> -1
  state.phase.0: Stopped -> Wait
  state.passes: {{agent: 2, rd: {1}, step: 1, target: 0}} -> {}
  state.left.versions: 1 -> 0
  state.restarted: {} -> {0}
State 13:
  state.pos.0: -1 -> 0
  state.phase.0: Wait -> Run
  state.base.0: {} -> {1}
  state.sst.0: Idle -> Ready
State 14:
  state.sst.0: Ready -> Active
State 15:
  state.head.0: {1} -> {1, 2}
  state.sst.0: Active -> Reported
  state.rep.0.ok: False -> True
  state.writes.0: 1 -> 2
  state.ci.0: 'pass' -> 'none'
State 16:
  state.pos.0: 0 -> 1
  state.base.0: {1} -> {1, 2}
  state.sst.1: Idle -> Ready
State 17:
  state.sst.1: Ready -> Active
State 18:
  state.sst.1: Active -> Reported
  state.rep.1.ok: False -> True
  state.rep.1.rd: {} -> {1, 2}
  state.passes: {} -> {{agent: 2, rd: {1, 2}, step: 1, target: 0}}
State 19:
  state.pos.0: 1 -> 2
  state.phase.0: Run -> Last
  state.base.0: {1, 2} -> {}
State 20:
  state.ci.0: 'none' -> 'pass'
State 21:
  state.phase.0: Last -> Merging
  state.retros.0: 1 -> 2
State 22:
  viol: {} -> {'oneRetroPerMerge'}
  state.merges.0: 0 -> 1
  state.phase.0: Merging -> Done
  state.mainSet: {} -> {1, 2}
```

Counterexample of `completion` (TLC):

```
State 1: the run of 'ineligible', text 'approved'
State 2:
  state.pos.0: -1 -> 0
  state.phase.0: Wait -> Run
  state.sst.0: Idle -> Ready
State 3:
  state.sst.0: Ready -> Active
State 4:
  state.head.0: {} -> {1}
  state.sst.0: Active -> Reported
  state.rep.0.ok: False -> True
  state.writes.0: 0 -> 1
State 5:
  state.pos.0: 0 -> 1
  state.base.0: {} -> {1}
  state.sst.1: Idle -> Ready
  state.sst.2: Idle -> Ready
State 6:
  state.sst.1: Ready -> Active
State 7:
  state.sst.2: Ready -> Active
State 8:
  state.sst.2: Active -> Reported
  state.rep.2.ok: False -> True
  state.rep.2.rd: {} -> {1}
  state.passes: {} -> {{agent: 2, rd: {1}, step: 2, target: 0}}
State 9:
  state.ci.0: 'none' -> 'pass'
```

Counterexample of `noSilentStuck` (TLC):

```
State 1: the run of 'ineligible', text 'approved'
State 2:
  state.pos.0: -1 -> 0
  state.phase.0: Wait -> Run
  state.sst.0: Idle -> Ready
State 3:
  state.sst.0: Ready -> Active
State 4:
  state.head.0: {} -> {1}
  state.sst.0: Active -> Reported
  state.rep.0.ok: False -> True
  state.writes.0: 0 -> 1
State 5:
  state.pos.0: 0 -> 1
  state.base.0: {} -> {1}
  state.sst.1: Idle -> Ready
  state.sst.2: Idle -> Ready
State 6:
  state.sst.1: Ready -> Active
State 7:
  state.sst.2: Ready -> Active
State 8:
  state.sst.2: Active -> Reported
  state.rep.2.ok: False -> True
  state.rep.2.rd: {} -> {1}
  state.passes: {} -> {{agent: 2, rd: {1}, step: 2, target: 0}}
State 9:
  state.ci.0: 'none' -> 'pass'
```

### deep, variant

| Property | Checker | Result | Distinct states | Time |
| --- | --- | --- | --- | --- |
| `the 16 hold invariants together` | TLC | holds | 104930 | 82 s |
| `attestedMerge` | TLC | holds | 104930 | 81 s |
| `onlyAllowedStarts` | TLC | holds | 104930 | 91 s |
| `oneRetroPerMerge` | TLC | counterexample | 32095 | 45 s |
| `completion` | TLC | counterexample | 22019 | 42 s |
| `noSilentStuck` | TLC | holds | 104930 | 80 s |

Counterexample of `oneRetroPerMerge` (TLC):

```
State 1: the run of 'late-return', text 'variant'
State 2:
  state.pos.0: -1 -> 0
  state.phase.0: Wait -> Run
  state.sst.0: Idle -> Ready
State 3:
  state.sst.0: Ready -> Active
State 4:
  state.head.0: {} -> {1}
  state.sst.0: Active -> Reported
  state.rep.0.ok: False -> True
  state.rep.0.rd: {} -> {1}
  state.writes.0: 0 -> 1
State 5:
  state.pos.0: 0 -> 1
  state.phase.0: Run -> Last
State 6:
  state.ci.0: 'none' -> 'pass'
State 7:
  state.pos.1: -1 -> 0
  state.head.1: {} -> {1}
  state.phase.1: Wait -> Run
  state.base.1: {} -> {1}
  state.sst.1: Idle -> Ready
  state.early.1: {} -> {0}
State 8:
  state.sst.1: Ready -> Active
State 9:
  state.sst.1: Active -> Reported
  state.rep.1.ok: False -> True
  state.rep.1.rd: {} -> {1}
  state.passes: {} -> {{agent: 2, rd: {1}, step: 1, target: 0}}
  state.toTell.0.known: False -> True
  state.toTell.0.head: {} -> {1}
State 10:
  state.phase.0: Last -> Merging
  state.retros.0: 0 -> 1
State 11:
  state.pos.1: 0 -> 1
  state.sst.2: Idle -> Ready
State 12:
  state.sst.2: Ready -> Active
State 13:
  state.sst.2: Active -> Reported
  state.rep.2.ret: -1 -> 0
  state.rep.2.rd: {} -> {1}
  state.nfail.2: 0 -> 1
State 14:
  state.pos.1: 1 -> 0
  state.sst.1: Reported -> Ready
  state.sst.2: Reported -> Idle
  state.rep.1.ok: True -> False
  state.rep.1.rd: {1} -> {}
  state.rep.2.ret: 0 -> -1
  state.rep.2.rd: {1} -> {}
State 15:
  state.sst.1: Ready -> Active
State 16:
  state.sst.1: Active -> Reported
  state.rep.1.failed: {} -> {0}
  state.rep.1.rd: {} -> {1}
  state.nfail.1: 0 -> 1
  state.passes: {{agent: 2, rd: {1}, step: 1, target: 0}} -> {}
State 17:
  state.pos.0: 1 -> 0
  state.phase.0: Merging -> Run
  state.base.0: {} -> {1}
  state.sst.0: Reported -> Ready
  state.rep.0.ok: True -> False
  state.rep.0.rd: {1} -> {}
  state.notices: {} -> {<<0, 'attestation-failed'>>}
  state.waitOn.1: {} -> {0}
  state.repairing: {} -> {0}
  state.announce: {} -> {0}
  state.paused: {} -> {1}
State 18:
  state.sst.0: Ready -> Active
State 19:
  state.head.0: {1} -> {1, 2}
  state.sst.0: Active -> Reported
  state.rep.0.ok: False -> True
  state.rep.0.rd: {} -> {1, 2}
  state.writes.0: 1 -> 2
  state.ci.0: 'pass' -> 'none'
State 20:
  state.pos.0: 0 -> 1
  state.phase.0: Run -> Last
  state.base.0: {1} -> {}
  state.repairing: {0} -> {}
State 21:
  state.head.1: {1} -> {1, 2}
  state.base.1: {1} -> {1, 2}
  state.sst.1: Reported -> Ready
  state.rep.1.failed: {0} -> {}
  state.rep.1.rd: {1} -> {}
  state.waitOn.1: {0} -> {}
  state.paused: {1} -> {}
State 22:
  state.sst.1: Ready -> Active
State 23:
  state.sst.1: Active -> Reported
  state.rep.1.ok: False -> True
  state.rep.1.rd: {} -> {1, 2}
  state.passes: {} -> {{agent: 2, rd: {1, 2}, step: 1, target: 0}}
  state.toTell.0.head: {1} -> {1, 2}
State 24:
  state.ci.0: 'none' -> 'pass'
State 25:
  state.phase.0: Last -> Merging
  state.retros.0: 1 -> 2
State 26:
  state.merges.0: 0 -> 1
  state.phase.0: Merging -> Done
  state.mainSet: {} -> {1, 2}
  viol: {} -> {'oneRetroPerMerge'}
```

Counterexample of `completion` (TLC):

```
State 1: the run of 'done-target-restart', text 'variant'
State 2:
  state.pos.0: -1 -> 0
  state.phase.0: Wait -> Run
  state.sst.0: Idle -> Ready
State 3:
  state.pos.1: -1 -> 0
  state.phase.1: Wait -> Run
  state.sst.1: Idle -> Ready
State 4:
  state.sst.0: Ready -> Active
State 5:
  state.sst.1: Ready -> Active
State 6:
  state.head.0: {} -> {1}
  state.sst.0: Active -> Reported
  state.rep.0.ok: False -> True
  state.rep.0.rd: {} -> {1}
  state.writes.0: 0 -> 1
State 7:
  state.pos.0: 0 -> 1
  state.phase.0: Run -> Last
  state.ci.0: 'none' -> 'pass'
State 8:
  state.head.1: {} -> {11}
  state.sst.1: Active -> Reported
  state.rep.1.ok: False -> True
  state.rep.1.rd: {} -> {11}
  state.writes.1: 0 -> 1
State 9:
  state.pos.1: 0 -> 1
  state.phase.1: Run -> Last
  state.ci.1: 'none' -> 'pass'
State 10:
  state.pos.2: -1 -> 0
  state.head.2: {} -> {1, 11}
  state.phase.2: Wait -> Run
  state.base.2: {} -> {1, 11}
  state.sst.2: Idle -> Ready
  state.early.2: {} -> {0, 1}
State 11:
  state.sst.2: Ready -> Active
State 12:
  state.sst.2: Active -> Reported
  state.rep.2.ok: False -> True
  state.rep.2.rd: {} -> {1, 11}
  state.passes: {} -> {{agent: 3, rd: {1, 11}, step: 2, target: 0}, {agent: 3, rd: {1, 11}, step: 2, target: 1}}
  state.toTell.0.known: False -> True
  state.toTell.0.head: {} -> {1}
  state.toTell.1.known: False -> True
  state.toTell.1.head: {} -> {11}
State 13:
  state.pos.2: 0 -> 1
  state.phase.2: Run -> Last
  state.base.2: {1, 11} -> {}
  state.ci.2: 'none' -> 'pass'
State 14:
  state.offers.2: {} -> {1}
  state.sent.0.known: False -> True
  state.sent.0.head: {} -> {1}
  state.toTell.0.known: True -> False
  state.toTell.0.head: {1} -> {}
State 15:
  state.offers.2: {1} -> {1, 11}
  state.sent.1.known: False -> True
  state.sent.1.head: {} -> {11}
  state.toTell.1.known: True -> False
  state.toTell.1.head: {11} -> {}
State 16:
  state.phase.0: Last -> Done
State 17:
  state.phase.2: Last -> Stopped
  state.sst.2: Reported -> Idle
  state.rep.2.ok: True -> False
  state.rep.2.rd: {1, 11} -> {}
  state.notices: {} -> {<<2, 'stopped'>>}
  state.left.stops: 1 -> 0
State 18:
  state.pos.2: 1 -> -1
  state.phase.2: Stopped -> Wait
  state.passes: {{agent: 3, rd: {1, 11}, step: 2, target: 0}, {agent: 3, rd: {1, 11}, step: 2, target: 1}} -> {{agent: 3, rd: {1, 11}, step: 2, target: 0}}
  state.offers.2: {1, 11} -> {}
  state.left.versions: 1 -> 0
  state.restarted: {} -> {2}
State 19:
  state.pos.2: -1 -> 0
  state.phase.2: Wait -> Run
  state.base.2: {} -> {1, 11}
  state.sst.2: Idle -> Ready
  state.early.2: {0, 1} -> {1}
State 20:
  state.sst.2: Ready -> Active
State 21:
  state.defects: 0 -> 1
  state.sst.2: Active -> Reported
  state.rep.2.ok: False -> True
  state.rep.2.rd: {} -> {1, 11}
  state.nfail.2: 0 -> 1
  state.notices: {<<2, 'stopped'>>} -> {<<0, 'late-defect'>>, <<2, 'stopped'>>}
State 22:
  state.pos.2: 0 -> 1
  state.phase.2: Run -> Last
  state.base.2: {1, 11} -> {}
```



### sim_deep, approved

| Property | Checker | Result | Distinct states | Time |
| --- | --- | --- | --- | --- |
| `the 16 hold invariants together` | Quint simulator, --max-samples=2000 --max-steps=60 --seed=0x6542 | no violation found | | 67 s |
| `attestedMerge` | Quint simulator, --max-samples=2000 --max-steps=60 --seed=0x6542 | no violation found | | 63 s |
| `onlyAllowedStarts` | Quint simulator, --max-samples=2000 --max-steps=60 --seed=0x6542 | counterexample: onlyAllowedStarts | | 18 s |
| `oneRetroPerMerge` | Quint simulator, --max-samples=2000 --max-steps=60 --seed=0x6542 | counterexample: oneRetroPerMerge | | 20 s |
| `completion` | Quint simulator, --max-samples=2000 --max-steps=60 --seed=0x6542 | counterexample: completion | | 19 s |
| `noSilentStuck` | Quint simulator, --max-samples=2000 --max-steps=60 --seed=0x6542 | counterexample: noSilentStuck | | 18 s |

Counterexample of `onlyAllowedStarts` (the simulator):

```
State 1: the run of 'stale', text 'approved'
State 2:
  state.phase.0: 'Wait' -> 'Run'
  state.pos.0: -1 -> 0
  state.sst.0: 'Idle' -> 'Ready'
State 3:
  state.left.stops: 1 -> 0
  state.notices: {} -> {<<0, 'stopped'>>}
  state.phase.0: 'Run' -> 'Stopped'
  state.sst.0: 'Ready' -> 'Idle'
State 4:
  state.left.versions: 1 -> 0
  state.phase.0: 'Stopped' -> 'Wait'
  state.pos.0: 0 -> -1
  state.restarted: {} -> {0}
State 5:
  state.phase.0: 'Wait' -> 'Run'
  state.pos.0: -1 -> 0
  state.sst.0: 'Idle' -> 'Ready'
State 6:
  state.ci.0: 'none' -> 'pass'
State 7:
  state.sst.0: 'Ready' -> 'Active'
State 8:
  state.nfail.0: 0 -> 1
  state.rep.0.failed: {} -> {0}
  state.sst.0: 'Active' -> 'Reported'
State 9:
  state.announce: {} -> {0}
  state.pos.0: 0 -> 1
  state.repairing: {} -> {0}
  state.sst.1: 'Idle' -> 'Ready'
  viol: {} -> {'onlyAllowedStarts'}
```

Counterexample of `oneRetroPerMerge` (the simulator):

```
State 1: the run of 'nested-repair', text 'approved'
State 2:
  state.phase.0: 'Wait' -> 'Run'
State 3:
  state.ci.0: 'none' -> 'pass'
State 4:
  state.phase.1: 'Wait' -> 'Run'
  state.pos.1: -1 -> 0
  state.sst.0: 'Idle' -> 'Ready'
State 5:
  state.sst.0: 'Ready' -> 'Active'
State 6:
  state.ci.1: 'none' -> 'pass'
State 7:
  state.ci.1: 'pass' -> 'none'
  state.head.1: {} -> {1}
  state.rep.0.ok: False -> True
  state.sst.0: 'Active' -> 'Reported'
  state.writes.0: 0 -> 1
State 8:
  state.ci.1: 'none' -> 'pass'
State 9:
  state.base.1: {} -> {1}
  state.pos.1: 0 -> 1
  state.sst.1: 'Idle' -> 'Ready'
State 10:
  state.sst.1: 'Ready' -> 'Active'
State 11:
  state.passes: {} -> {{agent: 2, rd: {1}, step: 1, target: 1}}
  state.rep.1.ok: False -> True
  state.rep.1.rd: {} -> {1}
  state.sst.1: 'Active' -> 'Reported'
State 12:
  state.base.1: {1} -> {}
  state.phase.1: 'Run' -> 'Last'
  state.pos.1: 1 -> 2
State 13:
  state.base.2: {} -> {1}
  state.head.2: {} -> {1}
  state.phase.2: 'Wait' -> 'Run'
  state.pos.2: -1 -> 0
  state.sst.2: 'Idle' -> 'Ready'
State 14:
  state.ci.2: 'none' -> 'pass'
State 15:
  state.phase.1: 'Last' -> 'Done'
State 16:
  state.sst.2: 'Ready' -> 'Active'
State 17:
  state.ci.2: 'pass' -> 'none'
  state.head.2: {1} -> {1, 21}
  state.rep.2.ok: False -> True
  state.sst.2: 'Active' -> 'Reported'
  state.writes.2: 0 -> 1
State 18:
  state.base.2: {1} -> {1, 21}
  state.pos.2: 0 -> 1
  state.sst.3: 'Idle' -> 'Ready'
State 19:
  state.ci.2: 'none' -> 'pass'
State 20:
  state.sst.3: 'Ready' -> 'Active'
State 21:
  state.passes: {{agent: 2, rd: {1}, step: 1, target: 1}} -> {{agent: 2, rd: {1}, step: 1, target: 1}, {agent: 7, rd: {1, 21}, step: 3, target: 2}}
  state.rep.3.ok: False -> True
  state.rep.3.rd: {} -> {1, 21}
  state.sst.3: 'Active' -> 'Reported'
State 22:
  state.base.2: {1, 21} -> {}
  state.phase.2: 'Run' -> 'Last'
  state.pos.2: 1 -> 2
State 23:
  state.phase.2: 'Last' -> 'Done'
State 24:
  state.ci.0: 'pass' -> 'none'
  state.head.0: {} -> {1, 21}
  state.phase.0: 'Run' -> 'Last'
State 25:
  state.ci.0: 'none' -> 'pass'
State 26:
  state.phase.0: 'Last' -> 'Merging'
  state.retros.0: 0 -> 1
State 27:
  state.left.mergeRefusals.0: 1 -> 0
  state.phase.0: 'Merging' -> 'Run'
  state.present: {0, 1, 2} -> {0, 1, 2, 3}
  state.repairing: {} -> {0}
State 28:
  state.phase.3: 'Wait' -> 'Run'
  state.pos.3: -1 -> 0
  state.sst.4: 'Idle' -> 'Ready'
State 29:
  state.sst.4: 'Ready' -> 'Active'
State 30:
  state.head.3: {} -> {41}
  state.rep.4.ok: False -> True
  state.sst.4: 'Active' -> 'Reported'
  state.writes.4: 0 -> 1
State 31:
  state.base.3: {} -> {41}
  state.pos.3: 0 -> 1
  state.sst.5: 'Idle' -> 'Ready'
State 32:
  state.ci.3: 'none' -> 'pass'
State 33:
  state.sst.5: 'Ready' -> 'Active'
State 34:
  state.passes: {{agent: 2, rd: {1}, step: 1, target: 1}, {agent: 7, rd: {1, 21}, step: 3, target: 2}} -> {{agent: 2, rd: {1}, step: 1, target: 1}, {agent: 7, rd: {1, 21}, step: 3, target: 2}, {agent: 9, rd: {41}, step: 5, target: 3}}
  state.rep.5.ok: False -> True
  state.rep.5.rd: {} -> {41}
  state.sst.5: 'Active' -> 'Reported'
State 35:
  state.base.3: {41} -> {}
  state.phase.3: 'Run' -> 'Last'
  state.pos.3: 1 -> 2
State 36:
  state.phase.3: 'Last' -> 'Done'
State 37:
  state.ci.0: 'pass' -> 'none'
  state.head.0: {1, 21} -> {1, 21, 41}
  state.phase.0: 'Run' -> 'Last'
  state.repairing: {0} -> {}
State 38:
  state.ci.0: 'none' -> 'pass'
State 39:
  state.phase.0: 'Last' -> 'Merging'
  state.retros.0: 1 -> 2
State 40:
  state.mainSet: {} -> {1, 21, 41}
  state.merges.0: 0 -> 1
  state.phase.0: 'Merging' -> 'Done'
  viol: {} -> {'oneRetroPerMerge'}
```

Counterexample of `completion` (the simulator):

```
State 1: the run of 'later-implementation', text 'approved'
State 2:
  state.phase.0: 'Wait' -> 'Run'
  state.pos.0: -1 -> 0
  state.sst.0: 'Idle' -> 'Ready'
State 3:
  state.sst.0: 'Ready' -> 'Active'
State 4:
  state.ci.0: 'none' -> 'fail'
  state.left.ciFails.0: 1 -> 0
State 5:
  state.ci.0: 'fail' -> 'fail-noticed'
  state.notices: {} -> {<<0, 'told'>>}
State 6:
  state.ci.0: 'fail-noticed' -> 'none'
  state.head.0: {} -> {1}
  state.rep.0.ok: False -> True
  state.sst.0: 'Active' -> 'Reported'
  state.writes.0: 0 -> 1
State 7:
  state.base.0: {} -> {1}
  state.pos.0: 0 -> 1
  state.sst.1: 'Idle' -> 'Ready'
State 8:
  state.sst.1: 'Ready' -> 'Active'
State 9:
  state.ci.0: 'none' -> 'pass'
State 10:
  state.passes: {} -> {{agent: 2, rd: {1}, step: 1, target: 0}}
  state.rep.1.ok: False -> True
  state.rep.1.rd: {} -> {1}
  state.sst.1: 'Active' -> 'Reported'
State 11:
  state.pos.0: 1 -> 2
  state.rep.1.rd: {1} -> {}
  state.sst.2: 'Idle' -> 'Ready'
State 12:
  state.sst.2: 'Ready' -> 'Active'
State 13:
  state.ci.0: 'pass' -> 'none'
  state.head.0: {1} -> {1, 21}
  state.rep.2.ok: False -> True
  state.sst.2: 'Active' -> 'Reported'
  state.writes.2: 0 -> 1
State 14:
  state.base.0: {1} -> {1, 21}
  state.pos.0: 2 -> 3
  state.sst.3: 'Idle' -> 'Ready'
State 15:
  state.sst.3: 'Ready' -> 'Active'
State 16:
  state.ci.0: 'none' -> 'pass'
State 17:
  state.passes: {{agent: 2, rd: {1}, step: 1, target: 0}} -> {{agent: 2, rd: {1}, step: 1, target: 0}, {agent: 4, rd: {1, 21}, step: 3, target: 0}}
  state.rep.3.ok: False -> True
  state.rep.3.rd: {} -> {1, 21}
  state.sst.3: 'Active' -> 'Reported'
State 18:
  state.base.0: {1, 21} -> {}
  state.phase.0: 'Run' -> 'Last'
  state.pos.0: 3 -> 4
```

Counterexample of `noSilentStuck` (the simulator):

```
State 1: the run of 'later-implementation', text 'approved'
State 2:
  state.phase.0: 'Wait' -> 'Run'
  state.pos.0: -1 -> 0
  state.sst.0: 'Idle' -> 'Ready'
State 3:
  state.sst.0: 'Ready' -> 'Active'
State 4:
  state.head.0: {} -> {1}
  state.rep.0.ok: False -> True
  state.sst.0: 'Active' -> 'Reported'
  state.writes.0: 0 -> 1
State 5:
  state.base.0: {} -> {1}
  state.pos.0: 0 -> 1
  state.sst.1: 'Idle' -> 'Ready'
State 6:
  state.sst.1: 'Ready' -> 'Active'
State 7:
  state.ci.0: 'none' -> 'pass'
State 8:
  state.passes: {} -> {{agent: 2, rd: {1}, step: 1, target: 0}}
  state.rep.1.ok: False -> True
  state.rep.1.rd: {} -> {1}
  state.sst.1: 'Active' -> 'Reported'
State 9:
  state.pos.0: 1 -> 2
  state.rep.1.rd: {1} -> {}
  state.sst.2: 'Idle' -> 'Ready'
State 10:
  state.sst.2: 'Ready' -> 'Active'
State 11:
  state.ci.0: 'pass' -> 'none'
  state.head.0: {1} -> {1, 21}
  state.rep.2.ok: False -> True
  state.sst.2: 'Active' -> 'Reported'
  state.writes.2: 0 -> 1
State 12:
  state.base.0: {1} -> {1, 21}
  state.pos.0: 2 -> 3
  state.sst.3: 'Idle' -> 'Ready'
State 13:
  state.sst.3: 'Ready' -> 'Active'
State 14:
  state.ci.0: 'none' -> 'pass'
State 15:
  state.passes: {{agent: 2, rd: {1}, step: 1, target: 0}} -> {{agent: 2, rd: {1}, step: 1, target: 0}, {agent: 4, rd: {1, 21}, step: 3, target: 0}}
  state.rep.3.ok: False -> True
  state.rep.3.rd: {} -> {1, 21}
  state.sst.3: 'Active' -> 'Reported'
State 16:
  state.base.0: {1, 21} -> {}
  state.phase.0: 'Run' -> 'Last'
  state.pos.0: 3 -> 4
```

### sim_deep, variant

| Property | Checker | Result | Distinct states | Time |
| --- | --- | --- | --- | --- |
| `the 16 hold invariants together` | Quint simulator, --max-samples=2000 --max-steps=60 --seed=0x6542 | no violation found | | 84 s |
| `attestedMerge` | Quint simulator, --max-samples=2000 --max-steps=60 --seed=0x6542 | no violation found | | 72 s |
| `onlyAllowedStarts` | Quint simulator, --max-samples=2000 --max-steps=60 --seed=0x6542 | counterexample: onlyAllowedStarts | | 20 s |
| `oneRetroPerMerge` | Quint simulator, --max-samples=2000 --max-steps=60 --seed=0x6542 | counterexample: oneRetroPerMerge | | 26 s |
| `completion` | Quint simulator, --max-samples=2000 --max-steps=60 --seed=0x6542 | counterexample: completion | | 20 s |
| `noSilentStuck` | Quint simulator, --max-samples=2000 --max-steps=60 --seed=0x6542 | no violation found | | 76 s |

Counterexample of `onlyAllowedStarts` (the simulator):

```
State 1: the run of 'later-implementation', text 'variant'
State 2:
  state.left.stops: 1 -> 0
  state.notices: {} -> {<<0, 'stopped'>>}
  state.phase.0: 'Wait' -> 'Stopped'
State 3:
  state.left.versions: 1 -> 0
  state.phase.0: 'Stopped' -> 'Wait'
  state.restarted: {} -> {0}
State 4:
  state.phase.0: 'Wait' -> 'Run'
  state.pos.0: -1 -> 0
  state.sst.0: 'Idle' -> 'Ready'
State 5:
  state.ci.0: 'none' -> 'pass'
State 6:
  state.sst.0: 'Ready' -> 'Active'
State 7:
  state.ci.0: 'pass' -> 'none'
  state.head.0: {} -> {1}
  state.rep.0.ok: False -> True
  state.sst.0: 'Active' -> 'Reported'
  state.writes.0: 0 -> 1
State 8:
  state.ci.0: 'none' -> 'fail'
  state.left.ciFails.0: 1 -> 0
State 9:
  state.ci.0: 'fail' -> 'fail-noticed'
  state.notices: {<<0, 'stopped'>>} -> {<<0, 'stopped'>>, <<0, 'told'>>}
State 10:
  state.base.0: {} -> {1}
  state.pos.0: 0 -> 1
  state.sst.1: 'Idle' -> 'Ready'
State 11:
  state.fix.0.from: {} -> {1}
  state.fix.0.st: 'none' -> 'wait'
  state.fixedAt: {} -> {0}
State 12:
  state.fix.0.st: 'wait' -> 'run'
State 13:
  state.ci.0: 'fail-noticed' -> 'none'
  state.fix.0.pushed: False -> True
  state.fix.0.st: 'run' -> 'ended'
  state.fixedAt: {0} -> {}
  state.head.0: {1} -> {1, 2}
  state.writes.0: 1 -> 2
State 14:
  state.base.0: {1} -> {1, 2}
  state.fix.0.from: {1} -> {}
  state.fix.0.pushed: True -> False
  state.fix.0.st: 'ended' -> 'none'
State 15:
  state.sst.1: 'Ready' -> 'Active'
State 16:
  state.head.0: {1, 2} -> {1, 11, 2}
  state.left.cleanups.1: 1 -> 0
  state.passes: {} -> {{agent: 2, rd: {1, 11, 2}, step: 1, target: 0}}
  state.rep.1.ok: False -> True
  state.rep.1.rd: {} -> {1, 11, 2}
  state.sst.1: 'Active' -> 'Reported'
  state.writes.1: 0 -> 1
State 17:
  state.ci.0: 'none' -> 'pass'
State 18:
  state.base.0: {1, 2} -> {1, 11, 2}
  state.pos.0: 1 -> 2
  state.sst.2: 'Idle' -> 'Ready'
State 19:
  state.sst.2: 'Ready' -> 'Active'
State 20:
  state.ci.0: 'pass' -> 'none'
  state.head.0: {1, 11, 2} -> {1, 11, 2, 21}
  state.rep.2.ok: False -> True
  state.sst.2: 'Active' -> 'Reported'
  state.writes.2: 0 -> 1
State 21:
  state.ci.0: 'none' -> 'pass'
State 22:
  state.base.0: {1, 11, 2} -> {1, 11, 2, 21}
  state.pos.0: 2 -> 3
  state.sst.3: 'Idle' -> 'Ready'
State 23:
  state.sst.3: 'Ready' -> 'Active'
State 24:
  state.nfail.3: 0 -> 1
  state.rep.3.failed: {} -> {0}
  state.rep.3.rd: {} -> {1, 11, 2, 21}
  state.sst.3: 'Active' -> 'Reported'
State 25:
  state.announce: {} -> {0}
  state.pos.0: 3 -> 2
  state.rep.2.ok: True -> False
  state.rep.3.failed: {0} -> {}
  state.rep.3.rd: {1, 11, 2, 21} -> {}
  state.repairing: {} -> {0}
  state.sst.2: 'Reported' -> 'Ready'
  state.sst.3: 'Reported' -> 'Idle'
State 26:
  state.sst.2: 'Ready' -> 'Active'
State 27:
  state.ci.0: 'pass' -> 'none'
  state.head.0: {1, 11, 2, 21} -> {1, 11, 2, 21, 22}
  state.rep.2.ok: False -> True
  state.sst.2: 'Active' -> 'Reported'
  state.writes.2: 1 -> 2
State 28:
  state.base.0: {1, 11, 2, 21} -> {1, 11, 2, 21, 22}
  state.pos.0: 2 -> 3
  state.repairing: {0} -> {}
  state.sst.3: 'Idle' -> 'Ready'
State 29:
  state.ci.0: 'none' -> 'pass'
State 30:
  state.sst.3: 'Ready' -> 'Active'
State 31:
  state.passes: {{agent: 2, rd: {1, 11, 2}, step: 1, target: 0}} -> {{agent: 2, rd: {1, 11, 2}, step: 1, target: 0}, {agent: 4, rd: {1, 11, 2, 21, 22}, step: 3, target: 0}}
  state.rep.3.ok: False -> True
  state.rep.3.rd: {} -> {1, 11, 2, 21, 22}
  state.sst.3: 'Active' -> 'Reported'
State 32:
  state.base.0: {1, 11, 2, 21, 22} -> {}
  state.phase.0: 'Run' -> 'Last'
  state.pos.0: 3 -> 4
State 33:
  state.base.0: {} -> {1, 11, 2, 21, 22}
  state.phase.0: 'Last' -> 'Run'
  state.pos.0: 4 -> 1
  state.probe.0: {} -> {1}
  state.probeBack.0.phase: 'Wait' -> 'Last'
  state.probeBack.0.pos: -1 -> 4
  state.sst.1: 'Reported' -> 'Ready'
State 34:
  state.sst.1: 'Ready' -> 'Active'
State 35:
  state.nfail.1: 0 -> 1
  state.passes: {{agent: 2, rd: {1, 11, 2}, step: 1, target: 0}, {agent: 4, rd: {1, 11, 2, 21, 22}, step: 3, target: 0}} -> {{agent: 4, rd: {1, 11, 2, 21, 22}, step: 3, target: 0}}
  state.rep.1.failed: {} -> {0}
  state.rep.1.ok: True -> False
  state.rep.1.rd: {1, 11, 2} -> {1, 11, 2, 21, 22}
  state.sst.1: 'Active' -> 'Reported'
State 36:
  state.pos.0: 1 -> 2
  state.probe.0: {1} -> {}
  state.probeBack.0.phase: 'Last' -> 'Wait'
  state.probeBack.0.pos: 4 -> -1
  state.rep.2.ok: True -> False
  state.rep.3.ok: True -> False
  state.rep.3.rd: {1, 11, 2, 21, 22} -> {}
  state.repairing: {} -> {0}
  state.sst.2: 'Reported' -> 'Ready'
  state.sst.3: 'Reported' -> 'Idle'
  viol: {} -> {'onlyAllowedStarts'}
```

Counterexample of `oneRetroPerMerge` (the simulator):

```
State 1: the run of 'five-tasks-B-merges', text 'variant'
State 2:
  state.left.stops: 1 -> 0
  state.notices: {} -> {<<2, 'stopped'>>}
  state.phase.2: 'Wait' -> 'Stopped'
State 3:
  state.left.versions: 1 -> 0
  state.phase.2: 'Stopped' -> 'Wait'
  state.restarted: {} -> {2}
State 4:
  state.phase.0: 'Wait' -> 'Run'
  state.pos.0: -1 -> 0
  state.sst.0: 'Idle' -> 'Ready'
State 5:
  state.ci.0: 'none' -> 'fail'
  state.left.ciFails.0: 1 -> 0
State 6:
  state.phase.1: 'Wait' -> 'Run'
  state.pos.1: -1 -> 0
  state.sst.2: 'Idle' -> 'Ready'
State 7:
  state.sst.2: 'Ready' -> 'Active'
State 8:
  state.sst.0: 'Ready' -> 'Active'
State 9:
  state.head.1: {} -> {21}
  state.rep.2.ok: False -> True
  state.sst.2: 'Active' -> 'Reported'
  state.writes.2: 0 -> 1
State 10:
  state.ci.0: 'fail' -> 'fail-noticed'
  state.notices: {<<2, 'stopped'>>} -> {<<0, 'told'>>, <<2, 'stopped'>>}
State 11:
  state.nfail.0: 0 -> 1
  state.sst.0: 'Active' -> 'Reported'
State 12:
  state.base.1: {} -> {21}
  state.pos.1: 0 -> 1
  state.sst.3: 'Idle' -> 'Ready'
State 13:
  state.ci.1: 'none' -> 'fail'
  state.left.ciFails.1: 1 -> 0
State 14:
  state.fix.1.from: {} -> {21}
  state.fix.1.st: 'none' -> 'wait'
  state.fixedAt: {} -> {1}
  state.notices: {<<0, 'told'>>, <<2, 'stopped'>>} -> {<<0, 'told'>>, <<1, 'told'>>, <<2, 'stopped'>>}
State 15:
  state.fix.1.st: 'wait' -> 'run'
State 16:
  state.sst.3: 'Ready' -> 'Active'
State 17:
  state.ci.1: 'fail' -> 'none'
  state.fix.1.st: 'run' -> 'ended'
State 18:
  state.nfail.3: 0 -> 1
  state.rep.3.failed: {} -> {1}
  state.rep.3.rd: {} -> {21}
  state.sst.3: 'Active' -> 'Reported'
State 19:
  state.ci.1: 'none' -> 'pass'
State 20:
  state.announce: {} -> {1}
  state.fix.1.from: {21} -> {}
  state.fix.1.st: 'ended' -> 'none'
  state.pos.1: 1 -> 0
  state.rep.2.ok: True -> False
  state.rep.3.failed: {1} -> {}
  state.rep.3.rd: {21} -> {}
  state.repairing: {} -> {1}
  state.sst.2: 'Reported' -> 'Ready'
  state.sst.3: 'Reported' -> 'Idle'
State 21:
  state.sst.2: 'Ready' -> 'Active'
State 22:
  state.ci.1: 'pass' -> 'none'
  state.fixedAt: {1} -> {}
  state.head.1: {21} -> {21, 22}
  state.rep.2.ok: False -> True
  state.sst.2: 'Active' -> 'Reported'
  state.writes.2: 1 -> 2
State 23:
  state.notices: {<<0, 'told'>>, <<1, 'told'>>, <<2, 'stopped'>>} -> {<<0, 'no-return'>>, <<0, 'told'>>, <<1, 'told'>>, <<2, 'stopped'>>}
  state.phase.0: 'Run' -> 'Stopped'
  state.sst.0: 'Reported' -> 'Idle'
State 24:
  state.base.1: {21} -> {21, 22}
  state.pos.1: 0 -> 1
  state.repairing: {1} -> {}
  state.sst.3: 'Idle' -> 'Ready'
State 25:
  state.sst.3: 'Ready' -> 'Active'
State 26:
  state.head.1: {21, 22} -> {21, 22, 31}
  state.left.cleanups.3: 1 -> 0
  state.passes: {} -> {{agent: 4, rd: {21, 22, 31}, step: 3, target: 1}}
  state.rep.3.ok: False -> True
  state.rep.3.rd: {} -> {21, 22, 31}
  state.sst.3: 'Active' -> 'Reported'
  state.toTell.1.head: {} -> {21, 22, 31}
  state.toTell.1.known: False -> True
  state.writes.3: 0 -> 1
State 27:
  state.announce: {1} -> {}
  state.sent.1.head: {} -> {21, 22, 31}
  state.sent.1.known: False -> True
  state.toTell.1.head: {21, 22, 31} -> {}
  state.toTell.1.known: True -> False
State 28:
  state.ci.1: 'none' -> 'pass'
State 29:
  state.base.1: {21, 22} -> {}
  state.phase.1: 'Run' -> 'Last'
  state.pos.1: 1 -> 2
State 30:
  state.phase.1: 'Last' -> 'Merging'
  state.retros.1: 0 -> 1
State 31:
  state.defects: 0 -> 1
  state.left.defects: 1 -> 0
State 32:
  state.base.1: {} -> {21, 22, 31}
  state.left.mergeRefusals.1: 1 -> 0
  state.phase.1: 'Merging' -> 'Run'
  state.pos.1: 2 -> 0
  state.rep.2.ok: True -> False
  state.rep.3.ok: True -> False
  state.rep.3.rd: {21, 22, 31} -> {}
  state.repairing: {} -> {1}
  state.sst.2: 'Reported' -> 'Ready'
  state.sst.3: 'Reported' -> 'Idle'
State 33:
  state.sst.2: 'Ready' -> 'Active'
State 34:
  state.ci.1: 'pass' -> 'none'
  state.head.1: {21, 22, 31} -> {21, 22, 23, 31}
  state.rep.2.ok: False -> True
  state.sst.2: 'Active' -> 'Reported'
  state.writes.2: 2 -> 3
State 35:
  state.base.1: {21, 22, 31} -> {21, 22, 23, 31}
  state.pos.1: 0 -> 1
  state.repairing: {1} -> {}
  state.sst.3: 'Idle' -> 'Ready'
State 36:
  state.ci.1: 'none' -> 'pass'
State 37:
  state.sst.3: 'Ready' -> 'Active'
State 38:
  state.passes: {{agent: 4, rd: {21, 22, 31}, step: 3, target: 1}} -> {{agent: 4, rd: {21, 22, 23, 31}, step: 3, target: 1}}
  state.rep.3.ok: False -> True
  state.rep.3.rd: {} -> {21, 22, 23, 31}
  state.sst.3: 'Active' -> 'Reported'
  state.toTell.1.head: {} -> {21, 22, 23, 31}
  state.toTell.1.known: False -> True
State 39:
  state.sent.1.head: {21, 22, 31} -> {21, 22, 23, 31}
  state.toTell.1.head: {21, 22, 23, 31} -> {}
  state.toTell.1.known: True -> False
State 40:
  state.base.1: {21, 22, 23, 31} -> {}
  state.phase.1: 'Run' -> 'Last'
  state.pos.1: 1 -> 2
State 41:
  state.phase.1: 'Last' -> 'Merging'
  state.retros.1: 1 -> 2
State 42:
  state.mainSet: {} -> {21, 22, 23, 31}
  state.merges.1: 0 -> 1
  state.phase.1: 'Merging' -> 'Done'
  viol: {} -> {'oneRetroPerMerge'}
```

Counterexample of `completion` (the simulator):

```
State 1: the run of 'multitarget', text 'variant'
State 2:
  state.phase.0: 'Wait' -> 'Run'
  state.pos.0: -1 -> 0
  state.sst.0: 'Idle' -> 'Ready'
State 3:
  state.sst.0: 'Ready' -> 'Active'
State 4:
  state.ci.0: 'none' -> 'fail'
  state.left.ciFails.0: 1 -> 0
State 5:
  state.ci.0: 'fail' -> 'none'
  state.head.0: {} -> {1}
  state.rep.0.ok: False -> True
  state.rep.0.rd: {} -> {1}
  state.sst.0: 'Active' -> 'Reported'
  state.writes.0: 0 -> 1
State 6:
  state.left.stops: 1 -> 0
  state.notices: {} -> {<<1, 'stopped'>>}
  state.phase.1: 'Wait' -> 'Stopped'
State 7:
  state.left.versions: 1 -> 0
  state.phase.1: 'Stopped' -> 'Wait'
  state.restarted: {} -> {1}
State 8:
  state.ci.0: 'none' -> 'pass'
State 9:
  state.phase.0: 'Run' -> 'Last'
  state.pos.0: 0 -> 1
State 10:
  state.phase.1: 'Wait' -> 'Run'
  state.pos.1: -1 -> 0
  state.sst.1: 'Idle' -> 'Ready'
State 11:
  state.sst.1: 'Ready' -> 'Active'
State 12:
  state.ci.1: 'none' -> 'pass'
State 13:
  state.ci.1: 'pass' -> 'none'
  state.head.1: {} -> {11}
  state.rep.1.ok: False -> True
  state.rep.1.rd: {} -> {11}
  state.sst.1: 'Active' -> 'Reported'
  state.writes.1: 0 -> 1
State 14:
  state.ci.1: 'none' -> 'pass'
State 15:
  state.phase.1: 'Run' -> 'Last'
  state.pos.1: 0 -> 1
State 16:
  state.base.2: {} -> {1, 11}
  state.early.2: {} -> {0, 1}
  state.head.2: {} -> {1, 11}
  state.phase.2: 'Wait' -> 'Run'
  state.pos.2: -1 -> 0
  state.sst.2: 'Idle' -> 'Ready'
State 17:
  state.ci.2: 'none' -> 'pass'
State 18:
  state.sst.2: 'Ready' -> 'Active'
State 19:
  state.ci.2: 'pass' -> 'none'
  state.head.2: {1, 11} -> {1, 11, 21}
  state.left.cleanups.2: 1 -> 0
  state.passes: {} -> {{agent: 3, rd: {1, 11, 21}, step: 2, target: 0}, {agent: 3, rd: {1, 11, 21}, step: 2, target: 1}}
  state.rep.2.ok: False -> True
  state.rep.2.rd: {} -> {1, 11, 21}
  state.sst.2: 'Active' -> 'Reported'
  state.toTell.0.head: {} -> {1}
  state.toTell.0.known: False -> True
  state.toTell.1.head: {} -> {11}
  state.toTell.1.known: False -> True
  state.writes.2: 0 -> 1
State 20:
  state.offers.2: {} -> {11}
  state.sent.1.head: {} -> {11}
  state.sent.1.known: False -> True
  state.toTell.1.head: {11} -> {}
  state.toTell.1.known: True -> False
State 21:
  state.base.2: {1, 11} -> {}
  state.phase.2: 'Run' -> 'Last'
  state.pos.2: 0 -> 1
State 22:
  state.ci.2: 'none' -> 'fail'
  state.left.ciFails.2: 1 -> 0
State 23:
  state.offers.2: {11} -> {}
  state.tookHead: False -> True
State 24:
  state.phase.1: 'Last' -> 'Done'
  state.tookHead: True -> False
State 25:
  state.phase.0: 'Last' -> 'Done'
State 26:
  state.ci.2: 'fail' -> 'fail-noticed'
  state.notices: {<<1, 'stopped'>>} -> {<<1, 'stopped'>>, <<2, 'told'>>}
State 27:
  state.defects: 0 -> 1
  state.left.defects: 1 -> 0
  state.notices: {<<1, 'stopped'>>, <<2, 'told'>>} -> {<<1, 'stopped'>>, <<1, 'told'>>, <<2, 'told'>>}
State 28:
  state.offers.2: {} -> {1}
  state.sent.0.head: {} -> {1}
  state.sent.0.known: False -> True
  state.toTell.0.head: {1} -> {}
  state.toTell.0.known: True -> False
State 29:
  state.offers.2: {1} -> {}
  state.tookHead: False -> True
```


## The simulator's traces of the corpus counterexamples

Each is the check of the table above that the simulator decided, run again the same way (the same seed, samples and steps) with `--out-itf`, printed state by state as the paths whose value changed.

### INFRA-1742-normal, approved: `completion`, Quint simulator (seed 0x6542, 500 samples of 200 steps)

```
State 0: the run of 'INFRA-1742-normal', text 'approved'
State 1:
  state.phase.0: "Wait" -> "Run"
  state.pos.0: -1 -> 0
  state.sst.0: "Idle" -> "Ready"
State 2:
  state.sst.0: "Ready" -> "Active"
State 3:
  state.head.0: [] -> [1]
  state.rep.0.ok: false -> true
  state.sst.0: "Active" -> "Reported"
  state.writes.0: 0 -> 1
State 4:
  state.base.0: [] -> [1]
  state.pos.0: 0 -> 1
  state.sst.1: "Idle" -> "Ready"
State 5:
  state.sst.1: "Ready" -> "Active"
State 6:
  state.nfail.1: 0 -> 1
  state.rep.1.failed: [] -> [0]
  state.rep.1.rd: [] -> [1]
  state.sst.1: "Active" -> "Reported"
State 7:
  state.announce: [] -> [0]
  state.pos.0: 1 -> 0
  state.rep.0.ok: true -> false
  state.rep.1.failed: [0] -> []
  state.rep.1.rd: [1] -> []
  state.repairing: [] -> [0]
  state.sst.0: "Reported" -> "Ready"
  state.sst.1: "Reported" -> "Idle"
State 8:
  state.sst.0: "Ready" -> "Active"
State 9:
  state.head.0: [1] -> [1, 2]
  state.rep.0.ok: false -> true
  state.sst.0: "Active" -> "Reported"
  state.writes.0: 1 -> 2
State 10:
  state.base.0: [1] -> [1, 2]
  state.pos.0: 0 -> 1
  state.repairing: [0] -> []
  state.sst.1: "Idle" -> "Ready"
State 11:
  state.sst.1: "Ready" -> "Active"
State 12:
  state.passes: [] -> [{"agent": 2, "rd": [1, 2], "step": 1, "target": 0}]
  state.rep.1.ok: false -> true
  state.rep.1.rd: [] -> [1, 2]
  state.sst.1: "Active" -> "Reported"
State 13:
  state.base.0: [1, 2] -> []
  state.phase.0: "Run" -> "Last"
  state.pos.0: 1 -> 2
State 14:
  state.base.1: [] -> [1, 2]
  state.early.1: [] -> [0]
  state.head.1: [] -> [1, 2]
  state.phase.1: "Wait" -> "Run"
  state.pos.1: -1 -> 0
  state.sst.2: "Idle" -> "Ready"
State 15:
  state.sst.2: "Ready" -> "Active"
State 16:
  state.base.2: [] -> [1, 2]
  state.early.2: [] -> [0]
  state.head.2: [] -> [1, 2]
  state.phase.2: "Wait" -> "Run"
  state.pos.2: -1 -> 0
  state.sst.4: "Idle" -> "Ready"
State 17:
  state.sst.4: "Ready" -> "Active"
State 18:
  state.head.2: [1, 2] -> [1, 2, 41]
  state.rep.4.ok: false -> true
  state.sst.4: "Active" -> "Reported"
  state.writes.4: 0 -> 1
State 19:
  state.base.2: [1, 2] -> [1, 2, 41]
  state.pos.2: 0 -> 1
  state.sst.5: "Idle" -> "Ready"
State 20:
  state.sst.5: "Ready" -> "Active"
State 21:
  state.ci.0: "none" -> "pass"
State 22:
  state.head.1: [1, 2] -> [1, 2, 21]
  state.rep.2.ok: false -> true
  state.sst.2: "Active" -> "Reported"
  state.writes.2: 0 -> 1
State 23:
  state.base.1: [1, 2] -> [1, 2, 21]
  state.pos.1: 0 -> 1
  state.sst.3: "Idle" -> "Ready"
State 24:
  state.passes: [{"agent": 2, "rd": [1, 2], "step": 1, "target": 0}] -> [{"agent": 2, "rd": [1, 2, 41], "step": 5, "target": 2}, {"agent": 2, "rd": [1, 2], "step": 1, "target": 0}]
  state.rep.5.ok: false -> true
  state.rep.5.rd: [] -> [1, 2, 41]
  state.sst.5: "Active" -> "Reported"
State 25:
  state.sst.3: "Ready" -> "Active"
State 26:
  state.base.2: [1, 2, 41] -> []
  state.phase.2: "Run" -> "Last"
  state.pos.2: 1 -> 2
State 27:
  state.nfail.3: 0 -> 1
  state.rep.3.failed: [] -> [1]
  state.rep.3.rd: [] -> [1, 2, 21]
  state.sst.3: "Active" -> "Reported"
State 28:
  state.announce: [0] -> [0, 1]
  state.pos.1: 1 -> 0
  state.rep.2.ok: true -> false
  state.rep.3.failed: [1] -> []
  state.rep.3.rd: [1, 2, 21] -> []
  state.repairing: [] -> [1]
  state.sst.2: "Reported" -> "Ready"
  state.sst.3: "Reported" -> "Idle"
State 29:
  state.sst.2: "Ready" -> "Active"
State 30:
  state.head.1: [1, 2, 21] -> [1, 2, 21, 22]
  state.rep.2.ok: false -> true
  state.sst.2: "Active" -> "Reported"
  state.writes.2: 1 -> 2
State 31:
  state.base.1: [1, 2, 21] -> [1, 2, 21, 22]
  state.pos.1: 0 -> 1
  state.repairing: [1] -> []
  state.sst.3: "Idle" -> "Ready"
State 32:
  state.sst.3: "Ready" -> "Active"
State 33:
  state.passes: [{"agent": 2, "rd": [1, 2, 41], "step": 5, "target": 2}, {"agent": 2, "rd": [1, 2], "step": 1, "target": 0}] -> [{"agent": 2, "rd": [1, 2, 21, 22], "step": 3, "target": 1}, {"agent": 2, "rd": [1, 2, 41], "step": 5, "target": 2}, {"agent": 2, "rd": [1, 2], "step": 1, "target": 0}]
  state.rep.3.ok: false -> true
  state.rep.3.rd: [] -> [1, 2, 21, 22]
  state.sst.3: "Active" -> "Reported"
State 34:
  state.base.1: [1, 2, 21, 22] -> []
  state.phase.1: "Run" -> "Last"
  state.pos.1: 1 -> 2
State 35:
  state.base.3: [] -> [1, 2, 21, 22, 41]
  state.early.3: [] -> [0, 1, 2]
  state.head.3: [] -> [1, 2, 21, 22, 41]
  state.phase.3: "Wait" -> "Run"
  state.pos.3: -1 -> 0
  state.sst.6: "Idle" -> "Ready"
  state.sst.7: "Idle" -> "Ready"
State 36:
  state.sst.6: "Ready" -> "Active"
State 37:
  state.sst.7: "Ready" -> "Active"
State 38:
  state.nfail.7: 0 -> 1
  state.rep.7.failed: [] -> [1, 2]
  state.rep.7.rd: [] -> [1, 2, 21, 22, 41]
  state.sst.7: "Active" -> "Reported"
State 39:
  state.passes: [{"agent": 2, "rd": [1, 2, 21, 22], "step": 3, "target": 1}, {"agent": 2, "rd": [1, 2, 41], "step": 5, "target": 2}, {"agent": 2, "rd": [1, 2], "step": 1, "target": 0}] -> [{"agent": 2, "rd": [1, 2, 21, 22], "step": 3, "target": 1}, {"agent": 2, "rd": [1, 2, 41], "step": 5, "target": 2}, {"agent": 2, "rd": [1, 2], "step": 1, "target": 0}, {"agent": 4, "rd": [1, 2, 21, 22, 41], "step": 6, "target": 0}, {"agent": 4, "rd": [1, 2, 21, 22, 41], "step": 6, "target": 1}, {"agent": 4, "rd": [1, 2, 21, 22, 41], "step": 6, "target": 2}]
  state.rep.6.ok: false -> true
  state.rep.6.rd: [] -> [1, 2, 21, 22, 41]
  state.sst.6: "Active" -> "Reported"
State 40:
  state.announce: [0, 1] -> [0, 1, 2]
  state.base.1: [] -> [1, 2, 21, 22]
  state.base.2: [] -> [1, 2, 41]
  state.notices: [] -> [[1, "attestation-failed"], [2, "attestation-failed"]]
  state.paused: [] -> [3]
  state.phase.1: "Last" -> "Run"
  state.phase.2: "Last" -> "Run"
  state.pos.1: 2 -> 0
  state.pos.2: 2 -> 0
  state.rep.2.ok: true -> false
  state.rep.3.ok: true -> false
  state.rep.3.rd: [1, 2, 21, 22] -> []
  state.rep.4.ok: true -> false
  state.rep.5.ok: true -> false
  state.rep.5.rd: [1, 2, 41] -> []
  state.repairing: [] -> [1, 2]
  state.sst.2: "Reported" -> "Ready"
  state.sst.3: "Reported" -> "Idle"
  state.sst.4: "Reported" -> "Ready"
  state.sst.5: "Reported" -> "Idle"
  state.waitOn.3: [] -> [1, 2]
State 41:
  state.sst.4: "Ready" -> "Active"
State 42:
  state.sst.2: "Ready" -> "Active"
State 43:
  state.head.2: [1, 2, 41] -> [1, 2, 41, 42]
  state.rep.4.ok: false -> true
  state.sst.4: "Active" -> "Reported"
  state.writes.4: 1 -> 2
State 44:
  state.base.2: [1, 2, 41] -> [1, 2, 41, 42]
  state.pos.2: 0 -> 1
  state.repairing: [1, 2] -> [1]
  state.sst.5: "Idle" -> "Ready"
State 45:
  state.sst.5: "Ready" -> "Active"
State 46:
  state.passes: [{"agent": 2, "rd": [1, 2, 21, 22], "step": 3, "target": 1}, {"agent": 2, "rd": [1, 2, 41], "step": 5, "target": 2}, {"agent": 2, "rd": [1, 2], "step": 1, "target": 0}, {"agent": 4, "rd": [1, 2, 21, 22, 41], "step": 6, "target": 0}, {"agent": 4, "rd": [1, 2, 21, 22, 41], "step": 6, "target": 1}, {"agent": 4, "rd": [1, 2, 21, 22, 41], "step": 6, "target": 2}] -> [{"agent": 2, "rd": [1, 2, 21, 22], "step": 3, "target": 1}, {"agent": 2, "rd": [1, 2, 41, 42], "step": 5, "target": 2}, {"agent": 2, "rd": [1, 2], "step": 1, "target": 0}, {"agent": 4, "rd": [1, 2, 21, 22, 41], "step": 6, "target": 0}, {"agent": 4, "rd": [1, 2, 21, 22, 41], "step": 6, "target": 1}, {"agent": 4, "rd": [1, 2, 21, 22, 41], "step": 6, "target": 2}]
  state.rep.5.ok: false -> true
  state.rep.5.rd: [] -> [1, 2, 41, 42]
  state.sst.5: "Active" -> "Reported"
State 47:
  state.base.2: [1, 2, 41, 42] -> []
  state.phase.2: "Run" -> "Last"
  state.pos.2: 1 -> 2
State 48:
  state.head.1: [1, 2, 21, 22] -> [1, 2, 21, 22, 23]
  state.rep.2.ok: false -> true
  state.sst.2: "Active" -> "Reported"
  state.writes.2: 2 -> 3
State 49:
  state.base.1: [1, 2, 21, 22] -> [1, 2, 21, 22, 23]
  state.pos.1: 0 -> 1
  state.repairing: [1] -> []
  state.sst.3: "Idle" -> "Ready"
State 50:
  state.sst.3: "Ready" -> "Active"
State 51:
  state.base.3: [1, 2, 21, 22, 41] -> [1, 2, 21, 22, 23, 41, 42]
  state.head.3: [1, 2, 21, 22, 41] -> [1, 2, 21, 22, 23, 41, 42]
  state.paused: [3] -> []
  state.rep.6.ok: true -> false
  state.rep.6.rd: [1, 2, 21, 22, 41] -> []
  state.rep.7.failed: [1, 2] -> []
  state.rep.7.rd: [1, 2, 21, 22, 41] -> []
  state.sst.6: "Reported" -> "Ready"
  state.sst.7: "Reported" -> "Ready"
  state.waitOn.3: [1, 2] -> []
State 52:
  state.sst.6: "Ready" -> "Active"
State 53:
  state.nfail.6: 0 -> 1
  state.passes: [{"agent": 2, "rd": [1, 2, 21, 22], "step": 3, "target": 1}, {"agent": 2, "rd": [1, 2, 41, 42], "step": 5, "target": 2}, {"agent": 2, "rd": [1, 2], "step": 1, "target": 0}, {"agent": 4, "rd": [1, 2, 21, 22, 41], "step": 6, "target": 0}, {"agent": 4, "rd": [1, 2, 21, 22, 41], "step": 6, "target": 1}, {"agent": 4, "rd": [1, 2, 21, 22, 41], "step": 6, "target": 2}] -> [{"agent": 2, "rd": [1, 2, 21, 22], "step": 3, "target": 1}, {"agent": 2, "rd": [1, 2, 41, 42], "step": 5, "target": 2}, {"agent": 2, "rd": [1, 2], "step": 1, "target": 0}, {"agent": 4, "rd": [1, 2, 21, 22, 41], "step": 6, "target": 1}, {"agent": 4, "rd": [1, 2, 21, 22, 41], "step": 6, "target": 2}]
  state.rep.6.failed: [] -> [0]
  state.rep.6.rd: [] -> [1, 2, 21, 22, 23, 41, 42]
  state.sst.6: "Active" -> "Reported"
State 54:
  state.passes: [{"agent": 2, "rd": [1, 2, 21, 22], "step": 3, "target": 1}, {"agent": 2, "rd": [1, 2, 41, 42], "step": 5, "target": 2}, {"agent": 2, "rd": [1, 2], "step": 1, "target": 0}, {"agent": 4, "rd": [1, 2, 21, 22, 41], "step": 6, "target": 1}, {"agent": 4, "rd": [1, 2, 21, 22, 41], "step": 6, "target": 2}] -> [{"agent": 2, "rd": [1, 2, 21, 22, 23], "step": 3, "target": 1}, {"agent": 2, "rd": [1, 2, 41, 42], "step": 5, "target": 2}, {"agent": 2, "rd": [1, 2], "step": 1, "target": 0}, {"agent": 4, "rd": [1, 2, 21, 22, 41], "step": 6, "target": 1}, {"agent": 4, "rd": [1, 2, 21, 22, 41], "step": 6, "target": 2}]
  state.rep.3.ok: false -> true
  state.rep.3.rd: [] -> [1, 2, 21, 22, 23]
  state.sst.3: "Active" -> "Reported"
State 55:
  state.base.1: [1, 2, 21, 22, 23] -> []
  state.ci.1: "none" -> "pass"
  state.phase.1: "Run" -> "Last"
  state.pos.1: 1 -> 2
State 56:
  state.sst.7: "Ready" -> "Active"
State 57:
  state.ci.2: "none" -> "pass"
State 58:
  state.passes: [{"agent": 2, "rd": [1, 2, 21, 22, 23], "step": 3, "target": 1}, {"agent": 2, "rd": [1, 2, 41, 42], "step": 5, "target": 2}, {"agent": 2, "rd": [1, 2], "step": 1, "target": 0}, {"agent": 4, "rd": [1, 2, 21, 22, 41], "step": 6, "target": 1}, {"agent": 4, "rd": [1, 2, 21, 22, 41], "step": 6, "target": 2}] -> [{"agent": 2, "rd": [1, 2, 21, 22, 23, 41, 42], "step": 7, "target": 0}, {"agent": 2, "rd": [1, 2, 21, 22, 23, 41, 42], "step": 7, "target": 1}, {"agent": 2, "rd": [1, 2, 21, 22, 23, 41, 42], "step": 7, "target": 2}, {"agent": 2, "rd": [1, 2, 21, 22, 23], "step": 3, "target": 1}, {"agent": 2, "rd": [1, 2, 41, 42], "step": 5, "target": 2}, {"agent": 2, "rd": [1, 2], "step": 1, "target": 0}, {"agent": 4, "rd": [1, 2, 21, 22, 41], "step": 6, "target": 1}, {"agent": 4, "rd": [1, 2, 21, 22, 41], "step": 6, "target": 2}]
  state.rep.7.ok: false -> true
  state.rep.7.rd: [] -> [1, 2, 21, 22, 23, 41, 42]
  state.sst.7: "Active" -> "Reported"
State 59:
  state.base.0: [] -> [1, 2]
  state.notices: [[1, "attestation-failed"], [2, "attestation-failed"]] -> [[0, "attestation-failed"], [1, "attestation-failed"], [2, "attestation-failed"]]
  state.paused: [] -> [3]
  state.phase.0: "Last" -> "Run"
  state.pos.0: 2 -> 0
  state.rep.0.ok: true -> false
  state.rep.1.ok: true -> false
  state.rep.1.rd: [1, 2] -> []
  state.repairing: [] -> [0]
  state.sst.0: "Reported" -> "Ready"
  state.sst.1: "Reported" -> "Idle"
  state.waitOn.3: [] -> [0]
State 60:
  state.sst.0: "Ready" -> "Active"
State 61:
  state.ci.0: "pass" -> "none"
  state.head.0: [1, 2] -> [1, 2, 3]
  state.rep.0.ok: false -> true
  state.sst.0: "Active" -> "Reported"
  state.writes.0: 2 -> 3
State 62:
  state.base.0: [1, 2] -> [1, 2, 3]
  state.pos.0: 0 -> 1
  state.repairing: [0] -> []
  state.sst.1: "Idle" -> "Ready"
State 63:
  state.sst.1: "Ready" -> "Active"
State 64:
  state.base.3: [1, 2, 21, 22, 23, 41, 42] -> [1, 2, 21, 22, 23, 3, 41, 42]
  state.head.3: [1, 2, 21, 22, 23, 41, 42] -> [1, 2, 21, 22, 23, 3, 41, 42]
  state.paused: [3] -> []
  state.rep.6.failed: [0] -> []
  state.rep.6.rd: [1, 2, 21, 22, 23, 41, 42] -> []
  state.rep.7.ok: true -> false
  state.rep.7.rd: [1, 2, 21, 22, 23, 41, 42] -> []
  state.sst.6: "Reported" -> "Ready"
  state.sst.7: "Reported" -> "Ready"
  state.waitOn.3: [0] -> []
State 65:
  state.sst.6: "Ready" -> "Active"
State 66:
  state.passes: [{"agent": 2, "rd": [1, 2, 21, 22, 23, 41, 42], "step": 7, "target": 0}, {"agent": 2, "rd": [1, 2, 21, 22, 23, 41, 42], "step": 7, "target": 1}, {"agent": 2, "rd": [1, 2, 21, 22, 23, 41, 42], "step": 7, "target": 2}, {"agent": 2, "rd": [1, 2, 21, 22, 23], "step": 3, "target": 1}, {"agent": 2, "rd": [1, 2, 41, 42], "step": 5, "target": 2}, {"agent": 2, "rd": [1, 2], "step": 1, "target": 0}, {"agent": 4, "rd": [1, 2, 21, 22, 41], "step": 6, "target": 1}, {"agent": 4, "rd": [1, 2, 21, 22, 41], "step": 6, "target": 2}] -> [{"agent": 2, "rd": [1, 2, 21, 22, 23, 41, 42], "step": 7, "target": 0}, {"agent": 2, "rd": [1, 2, 21, 22, 23, 41, 42], "step": 7, "target": 1}, {"agent": 2, "rd": [1, 2, 21, 22, 23, 41, 42], "step": 7, "target": 2}, {"agent": 2, "rd": [1, 2, 21, 22, 23], "step": 3, "target": 1}, {"agent": 2, "rd": [1, 2, 3], "step": 1, "target": 0}, {"agent": 2, "rd": [1, 2, 41, 42], "step": 5, "target": 2}, {"agent": 4, "rd": [1, 2, 21, 22, 41], "step": 6, "target": 1}, {"agent": 4, "rd": [1, 2, 21, 22, 41], "step": 6, "target": 2}]
  state.rep.1.ok: false -> true
  state.rep.1.rd: [] -> [1, 2, 3]
  state.sst.1: "Active" -> "Reported"
State 67:
  state.base.0: [1, 2, 3] -> []
  state.phase.0: "Run" -> "Last"
  state.pos.0: 1 -> 2
State 68:
  state.sst.7: "Ready" -> "Active"
State 69:
  state.passes: [{"agent": 2, "rd": [1, 2, 21, 22, 23, 41, 42], "step": 7, "target": 0}, {"agent": 2, "rd": [1, 2, 21, 22, 23, 41, 42], "step": 7, "target": 1}, {"agent": 2, "rd": [1, 2, 21, 22, 23, 41, 42], "step": 7, "target": 2}, {"agent": 2, "rd": [1, 2, 21, 22, 23], "step": 3, "target": 1}, {"agent": 2, "rd": [1, 2, 3], "step": 1, "target": 0}, {"agent": 2, "rd": [1, 2, 41, 42], "step": 5, "target": 2}, {"agent": 4, "rd": [1, 2, 21, 22, 41], "step": 6, "target": 1}, {"agent": 4, "rd": [1, 2, 21, 22, 41], "step": 6, "target": 2}] -> [{"agent": 2, "rd": [1, 2, 21, 22, 23, 41, 42], "step": 7, "target": 0}, {"agent": 2, "rd": [1, 2, 21, 22, 23, 41, 42], "step": 7, "target": 1}, {"agent": 2, "rd": [1, 2, 21, 22, 23, 41, 42], "step": 7, "target": 2}, {"agent": 2, "rd": [1, 2, 21, 22, 23], "step": 3, "target": 1}, {"agent": 2, "rd": [1, 2, 3], "step": 1, "target": 0}, {"agent": 2, "rd": [1, 2, 41, 42], "step": 5, "target": 2}, {"agent": 4, "rd": [1, 2, 21, 22, 23, 3, 41, 42], "step": 6, "target": 0}, {"agent": 4, "rd": [1, 2, 21, 22, 23, 3, 41, 42], "step": 6, "target": 1}, {"agent": 4, "rd": [1, 2, 21, 22, 23, 3, 41, 42], "step": 6, "target": 2}]
  state.rep.6.ok: false -> true
  state.rep.6.rd: [] -> [1, 2, 21, 22, 23, 3, 41, 42]
  state.sst.6: "Active" -> "Reported"
State 70:
  state.announce: [0, 1, 2] -> [0, 2]
  state.offers.3: [] -> [1, 2, 21, 22, 23]
State 71:
  state.announce: [0, 2] -> [0]
  state.offers.3: [1, 2, 21, 22, 23] -> [1, 2, 21, 22, 23, 41, 42]
State 72:
  state.offers.3: [1, 2, 21, 22, 23, 41, 42] -> []
State 73:
  state.passes: [{"agent": 2, "rd": [1, 2, 21, 22, 23, 41, 42], "step": 7, "target": 0}, {"agent": 2, "rd": [1, 2, 21, 22, 23, 41, 42], "step": 7, "target": 1}, {"agent": 2, "rd": [1, 2, 21, 22, 23, 41, 42], "step": 7, "target": 2}, {"agent": 2, "rd": [1, 2, 21, 22, 23], "step": 3, "target": 1}, {"agent": 2, "rd": [1, 2, 3], "step": 1, "target": 0}, {"agent": 2, "rd": [1, 2, 41, 42], "step": 5, "target": 2}, {"agent": 4, "rd": [1, 2, 21, 22, 23, 3, 41, 42], "step": 6, "target": 0}, {"agent": 4, "rd": [1, 2, 21, 22, 23, 3, 41, 42], "step": 6, "target": 1}, {"agent": 4, "rd": [1, 2, 21, 22, 23, 3, 41, 42], "step": 6, "target": 2}] -> [{"agent": 2, "rd": [1, 2, 21, 22, 23, 3, 41, 42], "step": 7, "target": 0}, {"agent": 2, "rd": [1, 2, 21, 22, 23, 3, 41, 42], "step": 7, "target": 1}, {"agent": 2, "rd": [1, 2, 21, 22, 23, 3, 41, 42], "step": 7, "target": 2}, {"agent": 2, "rd": [1, 2, 21, 22, 23], "step": 3, "target": 1}, {"agent": 2, "rd": [1, 2, 3], "step": 1, "target": 0}, {"agent": 2, "rd": [1, 2, 41, 42], "step": 5, "target": 2}, {"agent": 4, "rd": [1, 2, 21, 22, 23, 3, 41, 42], "step": 6, "target": 0}, {"agent": 4, "rd": [1, 2, 21, 22, 23, 3, 41, 42], "step": 6, "target": 1}, {"agent": 4, "rd": [1, 2, 21, 22, 23, 3, 41, 42], "step": 6, "target": 2}]
  state.rep.7.ok: false -> true
  state.rep.7.rd: [] -> [1, 2, 21, 22, 23, 3, 41, 42]
  state.sst.7: "Active" -> "Reported"
State 74:
  state.announce: [0] -> []
  state.offers.1: [] -> [1, 2, 3]
  state.offers.2: [] -> [1, 2, 3]
  state.offers.3: [] -> [1, 2, 3]
State 75:
  state.pos.3: 0 -> 1
  state.sst.8: "Idle" -> "Ready"
State 76:
  state.sst.8: "Ready" -> "Active"
State 77:
  state.ci.0: "none" -> "pass"
State 78:
  state.phase.0: "Last" -> "Done"
State 79:
  state.ci.2: "pass" -> "none"
  state.head.2: [1, 2, 41, 42] -> [1, 2, 3, 41, 42]
  state.offers.2: [1, 2, 3] -> []
State 80:
  state.offers.3: [1, 2, 3] -> []
State 81:
  state.ci.1: "pass" -> "none"
  state.head.1: [1, 2, 21, 22, 23] -> [1, 2, 21, 22, 23, 3]
  state.offers.1: [1, 2, 3] -> []
State 82:
  state.ci.1: "none" -> "pass"
State 83:
  state.nfail.8: 0 -> 1
  state.rep.8.rd: [] -> [1, 2, 21, 22, 23, 3, 41, 42]
  state.rep.8.ret: -1 -> 0
  state.sst.8: "Active" -> "Reported"
State 84:
  state.pos.3: 1 -> 0
  state.rep.6.ok: true -> false
  state.rep.6.rd: [1, 2, 21, 22, 23, 3, 41, 42] -> []
  state.rep.7.ok: true -> false
  state.rep.7.rd: [1, 2, 21, 22, 23, 3, 41, 42] -> []
  state.rep.8.rd: [1, 2, 21, 22, 23, 3, 41, 42] -> []
  state.rep.8.ret: 0 -> -1
  state.sst.6: "Reported" -> "Ready"
  state.sst.7: "Reported" -> "Ready"
  state.sst.8: "Reported" -> "Idle"
State 85:
  state.sst.6: "Ready" -> "Active"
State 86:
  state.sst.7: "Ready" -> "Active"
State 87:
  state.rep.7.ok: false -> true
  state.rep.7.rd: [] -> [1, 2, 21, 22, 23, 3, 41, 42]
  state.sst.7: "Active" -> "Reported"
State 88:
  state.ci.2: "none" -> "pass"
State 89:
  state.rep.6.ok: false -> true
  state.rep.6.rd: [] -> [1, 2, 21, 22, 23, 3, 41, 42]
  state.sst.6: "Active" -> "Reported"
State 90:
  state.pos.3: 0 -> 1
  state.sst.8: "Idle" -> "Ready"
State 91:
  state.sst.8: "Ready" -> "Active"
State 92:
  state.rep.8.ok: false -> true
  state.rep.8.rd: [] -> [1, 2, 21, 22, 23, 3, 41, 42]
  state.sst.8: "Active" -> "Reported"
State 93:
  state.base.3: [1, 2, 21, 22, 23, 3, 41, 42] -> []
  state.ci.3: "none" -> "pass"
  state.phase.3: "Run" -> "Last"
  state.pos.3: 1 -> 2
```

### INFRA-2043-speed, approved: `completion`, Quint simulator (seed 0x6542, 500 samples of 200 steps)

```
State 0: the run of 'INFRA-2043-speed', text 'approved'
State 1:
  state.phase.1: "Wait" -> "Run"
  state.pos.1: -1 -> 0
  state.sst.3: "Idle" -> "Ready"
State 2:
  state.sst.3: "Ready" -> "Active"
State 3:
  state.phase.0: "Wait" -> "Run"
  state.pos.0: -1 -> 0
  state.sst.0: "Idle" -> "Ready"
State 4:
  state.sst.0: "Ready" -> "Active"
State 5:
  state.head.0: [] -> [1]
  state.rep.0.ok: false -> true
  state.sst.0: "Active" -> "Reported"
  state.writes.0: 0 -> 1
State 6:
  state.base.0: [] -> [1]
  state.pos.0: 0 -> 1
  state.sst.1: "Idle" -> "Ready"
  state.sst.2: "Idle" -> "Ready"
State 7:
  state.sst.1: "Ready" -> "Active"
State 8:
  state.sst.2: "Ready" -> "Active"
State 9:
  state.passes: [] -> [{"agent": 3, "rd": [1], "step": 2, "target": 0}]
  state.rep.2.ok: false -> true
  state.rep.2.rd: [] -> [1]
  state.sst.2: "Active" -> "Reported"
State 10:
  state.passes: [{"agent": 3, "rd": [1], "step": 2, "target": 0}] -> [{"agent": 2, "rd": [1], "step": 1, "target": 0}, {"agent": 3, "rd": [1], "step": 2, "target": 0}]
  state.rep.1.ok: false -> true
  state.rep.1.rd: [] -> [1]
  state.sst.1: "Active" -> "Reported"
State 11:
  state.base.0: [1] -> []
  state.phase.0: "Run" -> "Last"
  state.pos.0: 1 -> 2
State 12:
  state.head.1: [] -> [31]
  state.rep.3.ok: false -> true
  state.rep.3.rd: [] -> [31]
  state.sst.3: "Active" -> "Reported"
  state.writes.3: 0 -> 1
State 13:
  state.phase.1: "Run" -> "Last"
  state.pos.1: 0 -> 1
State 14:
  state.base.3: [] -> [31]
  state.early.3: [] -> [1]
  state.head.3: [] -> [31]
  state.phase.3: "Wait" -> "Run"
  state.pos.3: -1 -> 0
  state.sst.5: "Idle" -> "Ready"
State 15:
  state.sst.5: "Ready" -> "Active"
State 16:
  state.base.4: [] -> [31]
  state.early.4: [] -> [1]
  state.head.4: [] -> [31]
  state.phase.4: "Wait" -> "Run"
  state.pos.4: -1 -> 0
  state.sst.6: "Idle" -> "Ready"
State 17:
  state.base.2: [] -> [31]
  state.early.2: [] -> [1]
  state.head.2: [] -> [31]
  state.phase.2: "Wait" -> "Run"
  state.pos.2: -1 -> 0
  state.sst.4: "Idle" -> "Ready"
State 18:
  state.sst.6: "Ready" -> "Active"
State 19:
  state.sst.4: "Ready" -> "Active"
State 20:
  state.head.3: [31] -> [31, 51]
  state.rep.5.ok: false -> true
  state.rep.5.rd: [] -> [31, 51]
  state.sst.5: "Active" -> "Reported"
  state.writes.5: 0 -> 1
State 21:
  state.base.3: [31] -> []
  state.phase.3: "Run" -> "Last"
  state.pos.3: 0 -> 1
State 22:
  state.passes: [{"agent": 2, "rd": [1], "step": 1, "target": 0}, {"agent": 3, "rd": [1], "step": 2, "target": 0}] -> [{"agent": 2, "rd": [1], "step": 1, "target": 0}, {"agent": 3, "rd": [1], "step": 2, "target": 0}, {"agent": 5, "rd": [31], "step": 4, "target": 1}]
  state.rep.4.ok: false -> true
  state.rep.4.rd: [] -> [31]
  state.sst.4: "Active" -> "Reported"
State 23:
  state.base.2: [31] -> []
  state.ci.2: "none" -> "pass"
  state.phase.2: "Run" -> "Last"
  state.pos.2: 0 -> 1
State 24:
  state.ci.3: "none" -> "pass"
State 25:
  state.head.4: [31] -> [31, 61]
  state.rep.6.ok: false -> true
  state.rep.6.rd: [] -> [31, 61]
  state.sst.6: "Active" -> "Reported"
  state.writes.6: 0 -> 1
State 26:
  state.base.4: [31] -> []
  state.phase.4: "Run" -> "Last"
  state.pos.4: 0 -> 1
State 27:
  state.ci.4: "none" -> "pass"
State 28:
  state.ci.1: "none" -> "pass"
State 29:
  state.ci.0: "none" -> "pass"
State 30:
  state.phase.0: "Last" -> "Merging"
  state.retros.0: 0 -> 1
State 31:
  state.mainSet: [] -> [1]
  state.merges.0: 0 -> 1
  state.phase.0: "Merging" -> "Done"
State 32:
  state.base.5: [] -> [1, 31, 51, 61]
  state.early.5: [] -> [1, 3, 4]
  state.head.5: [] -> [1, 31, 51, 61]
  state.phase.5: "Wait" -> "Run"
  state.pos.5: -1 -> 0
  state.sst.7: "Idle" -> "Ready"
  state.sst.8: "Idle" -> "Ready"
State 33:
  state.sst.7: "Ready" -> "Active"
State 34:
  state.sst.8: "Ready" -> "Active"
State 35:
  state.nfail.8: 0 -> 1
  state.rep.8.failed: [] -> [1, 3, 4]
  state.rep.8.rd: [] -> [1, 31, 51, 61]
  state.sst.8: "Active" -> "Reported"
State 36:
  state.nfail.7: 0 -> 1
  state.rep.7.failed: [] -> [4]
  state.rep.7.rd: [] -> [1, 31, 51, 61]
  state.sst.7: "Active" -> "Reported"
State 37:
  state.announce: [] -> [1, 3, 4]
  state.base.1: [] -> [31]
  state.base.3: [] -> [31, 51]
  state.base.4: [] -> [31, 61]
  state.notices: [] -> [[1, "attestation-failed"], [3, "attestation-failed"], [4, "attestation-failed"]]
  state.paused: [] -> [5]
  state.phase.1: "Last" -> "Run"
  state.phase.3: "Last" -> "Run"
  state.phase.4: "Last" -> "Run"
  state.pos.1: 1 -> 0
  state.pos.3: 1 -> 0
  state.pos.4: 1 -> 0
  state.rep.3.ok: true -> false
  state.rep.3.rd: [31] -> []
  state.rep.5.ok: true -> false
  state.rep.5.rd: [31, 51] -> []
  state.rep.6.ok: true -> false
  state.rep.6.rd: [31, 61] -> []
  state.repairing: [] -> [1, 3, 4]
  state.sst.3: "Reported" -> "Ready"
  state.sst.5: "Reported" -> "Ready"
  state.sst.6: "Reported" -> "Ready"
  state.waitOn.2: [] -> [1]
  state.waitOn.5: [] -> [1, 3, 4]
State 38:
  state.sst.5: "Ready" -> "Active"
State 39:
  state.sst.3: "Ready" -> "Active"
State 40:
  state.sst.6: "Ready" -> "Active"
State 41:
  state.ci.1: "pass" -> "none"
  state.head.1: [31] -> [31, 32]
  state.rep.3.ok: false -> true
  state.rep.3.rd: [] -> [31, 32]
  state.sst.3: "Active" -> "Reported"
  state.writes.3: 1 -> 2
State 42:
  state.base.1: [31] -> []
  state.ci.1: "none" -> "pass"
  state.phase.1: "Run" -> "Last"
  state.pos.1: 0 -> 1
  state.repairing: [1, 3, 4] -> [3, 4]
State 43:
  state.base.2: [] -> [31, 32]
  state.ci.2: "pass" -> "none"
  state.head.2: [31] -> [31, 32]
  state.phase.2: "Last" -> "Run"
  state.pos.2: 1 -> 0
  state.rep.4.ok: true -> false
  state.rep.4.rd: [31] -> []
  state.sst.4: "Reported" -> "Ready"
  state.waitOn.2: [1] -> []
State 44:
  state.sst.4: "Ready" -> "Active"
State 45:
  state.ci.3: "pass" -> "none"
  state.head.3: [31, 51] -> [31, 51, 52]
  state.rep.5.ok: false -> true
  state.rep.5.rd: [] -> [31, 51, 52]
  state.sst.5: "Active" -> "Reported"
  state.writes.5: 1 -> 2
State 46:
  state.base.3: [31, 51] -> []
  state.ci.3: "none" -> "pass"
  state.phase.3: "Run" -> "Last"
  state.pos.3: 0 -> 1
  state.repairing: [3, 4] -> [4]
State 47:
  state.passes: [{"agent": 2, "rd": [1], "step": 1, "target": 0}, {"agent": 3, "rd": [1], "step": 2, "target": 0}, {"agent": 5, "rd": [31], "step": 4, "target": 1}] -> [{"agent": 2, "rd": [1], "step": 1, "target": 0}, {"agent": 3, "rd": [1], "step": 2, "target": 0}, {"agent": 5, "rd": [31, 32], "step": 4, "target": 1}]
  state.rep.4.ok: false -> true
  state.rep.4.rd: [] -> [31, 32]
  state.sst.4: "Active" -> "Reported"
State 48:
  state.base.2: [31, 32] -> []
  state.ci.2: "none" -> "pass"
  state.phase.2: "Run" -> "Last"
  state.pos.2: 0 -> 1
State 49:
  state.ci.4: "pass" -> "none"
  state.head.4: [31, 61] -> [31, 61, 62]
  state.rep.6.ok: false -> true
  state.rep.6.rd: [] -> [31, 61, 62]
  state.sst.6: "Active" -> "Reported"
  state.writes.6: 1 -> 2
State 50:
  state.base.4: [31, 61] -> []
  state.ci.4: "none" -> "pass"
  state.phase.4: "Run" -> "Last"
  state.pos.4: 0 -> 1
  state.repairing: [4] -> []
State 51:
  state.base.5: [1, 31, 51, 61] -> [1, 31, 32, 51, 52, 61, 62]
  state.head.5: [1, 31, 51, 61] -> [1, 31, 32, 51, 52, 61, 62]
  state.paused: [5] -> []
  state.rep.7.failed: [4] -> []
  state.rep.7.rd: [1, 31, 51, 61] -> []
  state.rep.8.failed: [1, 3, 4] -> []
  state.rep.8.rd: [1, 31, 51, 61] -> []
  state.sst.7: "Reported" -> "Ready"
  state.sst.8: "Reported" -> "Ready"
  state.waitOn.5: [1, 3, 4] -> []
State 52:
  state.sst.8: "Ready" -> "Active"
State 53:
  state.sst.7: "Ready" -> "Active"
State 54:
  state.passes: [{"agent": 2, "rd": [1], "step": 1, "target": 0}, {"agent": 3, "rd": [1], "step": 2, "target": 0}, {"agent": 5, "rd": [31, 32], "step": 4, "target": 1}] -> [{"agent": 2, "rd": [1], "step": 1, "target": 0}, {"agent": 3, "rd": [1], "step": 2, "target": 0}, {"agent": 5, "rd": [31, 32], "step": 4, "target": 1}, {"agent": 9, "rd": [1, 31, 32, 51, 52, 61, 62], "step": 8, "target": 1}, {"agent": 9, "rd": [1, 31, 32, 51, 52, 61, 62], "step": 8, "target": 3}, {"agent": 9, "rd": [1, 31, 32, 51, 52, 61, 62], "step": 8, "target": 4}]
  state.rep.8.ok: false -> true
  state.rep.8.rd: [] -> [1, 31, 32, 51, 52, 61, 62]
  state.sst.8: "Active" -> "Reported"
State 55:
  state.passes: [{"agent": 2, "rd": [1], "step": 1, "target": 0}, {"agent": 3, "rd": [1], "step": 2, "target": 0}, {"agent": 5, "rd": [31, 32], "step": 4, "target": 1}, {"agent": 9, "rd": [1, 31, 32, 51, 52, 61, 62], "step": 8, "target": 1}, {"agent": 9, "rd": [1, 31, 32, 51, 52, 61, 62], "step": 8, "target": 3}, {"agent": 9, "rd": [1, 31, 32, 51, 52, 61, 62], "step": 8, "target": 4}] -> [{"agent": 2, "rd": [1], "step": 1, "target": 0}, {"agent": 3, "rd": [1], "step": 2, "target": 0}, {"agent": 5, "rd": [31, 32], "step": 4, "target": 1}, {"agent": 8, "rd": [1, 31, 32, 51, 52, 61, 62], "step": 7, "target": 1}, {"agent": 8, "rd": [1, 31, 32, 51, 52, 61, 62], "step": 7, "target": 3}, {"agent": 8, "rd": [1, 31, 32, 51, 52, 61, 62], "step": 7, "target": 4}, {"agent": 9, "rd": [1, 31, 32, 51, 52, 61, 62], "step": 8, "target": 1}, {"agent": 9, "rd": [1, 31, 32, 51, 52, 61, 62], "step": 8, "target": 3}, {"agent": 9, "rd": [1, 31, 32, 51, 52, 61, 62], "step": 8, "target": 4}]
  state.rep.7.ok: false -> true
  state.rep.7.rd: [] -> [1, 31, 32, 51, 52, 61, 62]
  state.sst.7: "Active" -> "Reported"
State 56:
  state.announce: [1, 3, 4] -> [1, 4]
  state.offers.5: [] -> [31, 51, 52]
State 57:
  state.phase.1: "Last" -> "Done"
State 58:
  state.announce: [1, 4] -> [4]
  state.offers.2: [] -> [31, 32]
  state.offers.3: [] -> [31, 32]
  state.offers.4: [] -> [31, 32]
  state.offers.5: [31, 51, 52] -> [31, 32, 51, 52]
State 59:
  state.phase.2: "Last" -> "Done"
State 60:
  state.base.5: [1, 31, 32, 51, 52, 61, 62] -> []
  state.ci.5: "none" -> "pass"
  state.phase.5: "Run" -> "Last"
  state.pos.5: 0 -> 1
State 61:
  state.announce: [4] -> []
  state.offers.5: [31, 32, 51, 52] -> [31, 32, 51, 52, 61, 62]
State 62:
  state.phase.5: "Last" -> "Merging"
  state.retros.5: 0 -> 1
State 63:
  state.offers.5: [31, 32, 51, 52, 61, 62] -> []
State 64:
  state.ci.4: "pass" -> "none"
  state.head.4: [31, 61, 62] -> [31, 32, 61, 62]
  state.offers.4: [31, 32] -> []
State 65:
  state.ci.3: "pass" -> "none"
  state.head.3: [31, 51, 52] -> [31, 32, 51, 52]
  state.offers.3: [31, 32] -> []
State 66:
  state.ci.3: "none" -> "pass"
State 67:
  state.ci.4: "none" -> "pass"
```

## Each planted fault and its trace

Each planted fault of the manifest entry, applied alone at the head, with the simulator at the `ci` depth's bounds (module `plan_workflow`, seed 0x6542, 2,000 samples of 30 steps) and `--out-itf`: the first trace that breaks the property the manifest names, state by state as the paths whose value changed (the stored measure left out).

### `start-needs` breaks `startOrder`

```
State 0: the run of 'early', text 'approved'
State 1:
  state.early.2: [] -> [0]
  state.phase.2: "Wait" -> "Run"
  state.pos.2: -1 -> 0
  state.sst.2: "Idle" -> "Ready"
  viol: [] -> ["onlyAllowedStarts", "startOrder"]
```

### `part-parent` breaks `startOrder`

```
State 0: the run of 'nested', text 'approved'
State 1:
  state.phase.1: "Wait" -> "Run"
  state.pos.1: -1 -> 0
  state.sst.0: "Idle" -> "Ready"
  viol: [] -> ["onlyAllowedStarts", "startOrder"]
```

### `part-added` breaks `startOrder`

```
State 0: the run of 'nested-repair', text 'approved'
State 1:
  state.phase.0: "Wait" -> "Run"
State 2:
  state.phase.1: "Wait" -> "Run"
  state.pos.1: -1 -> 0
  state.sst.0: "Idle" -> "Ready"
State 3:
  state.phase.3: "Wait" -> "Run"
  state.pos.3: -1 -> 0
  state.sst.4: "Idle" -> "Ready"
  viol: [] -> ["onlyAllowedStarts", "startOrder"]
```

### `agent-free` breaks `oneStepPerAgent`

```
State 0: the run of 'shared', text 'approved'
State 1:
  state.phase.1: "Wait" -> "Run"
  state.pos.1: -1 -> 0
  state.sst.1: "Idle" -> "Ready"
State 2:
  state.phase.0: "Wait" -> "Run"
  state.pos.0: -1 -> 0
  state.sst.0: "Idle" -> "Ready"
State 3:
  state.sst.1: "Ready" -> "Active"
State 4:
  state.sst.0: "Ready" -> "Active"
  viol: [] -> ["oneStepPerAgent"]
```

### `fix-step-order` breaks `onlyAllowedStartsOnFixtures`

```
State 0: the run of 'later-implementation', text 'approved'
State 1:
  state.phase.0: "Wait" -> "Run"
  state.pos.0: -1 -> 0
  state.sst.0: "Idle" -> "Ready"
State 2:
  state.sst.0: "Ready" -> "Active"
State 3:
  state.ci.0: "none" -> "pass"
State 4:
  state.ci.0: "pass" -> "none"
  state.head.0: [] -> [1]
  state.rep.0.ok: false -> true
  state.sst.0: "Active" -> "Reported"
  state.writes.0: 0 -> 1
State 5:
  state.base.0: [] -> [1]
  state.pos.0: 0 -> 1
  state.sst.1: "Idle" -> "Ready"
State 6:
  state.sst.1: "Ready" -> "Active"
State 7:
  state.ci.0: "none" -> "fail"
  state.left.ciFails.0: 1 -> 0
State 8:
  state.fix.0.from: [] -> [1]
  state.fix.0.st: "none" -> "wait"
  state.fixedAt: [] -> [0]
  state.notices: [] -> [[0, "told"]]
State 9:
  state.fix.0.st: "wait" -> "run"
State 10:
  state.passes: [] -> [{"agent": 2, "rd": [1], "step": 1, "target": 0}]
  state.rep.1.ok: false -> true
  state.rep.1.rd: [] -> [1]
  state.sst.1: "Active" -> "Reported"
State 11:
  state.pos.0: 1 -> 2
  state.rep.1.rd: [1] -> []
  state.sst.2: "Idle" -> "Ready"
State 12:
  state.sst.2: "Ready" -> "Active"
  viol: [] -> ["onlyAllowedStarts"]
```

### `fix-only-push` breaks `fixAlone`

```
State 0: the run of 'independent', text 'approved'
State 1:
  state.phase.0: "Wait" -> "Run"
  state.pos.0: -1 -> 0
  state.sst.0: "Idle" -> "Ready"
State 2:
  state.sst.0: "Ready" -> "Active"
State 3:
  state.ci.0: "none" -> "fail"
  state.left.ciFails.0: 2 -> 1
State 4:
  state.ci.0: "fail" -> "fail-noticed"
  state.notices: [] -> [[0, "told"]]
State 5:
  state.ci.0: "fail-noticed" -> "none"
  state.head.0: [] -> [1]
  state.rep.0.ok: false -> true
  state.sst.0: "Active" -> "Reported"
  state.writes.0: 0 -> 1
State 6:
  state.base.0: [] -> [1]
  state.pos.0: 0 -> 1
  state.sst.1: "Idle" -> "Ready"
State 7:
  state.sst.1: "Ready" -> "Active"
State 8:
  state.ci.0: "none" -> "fail"
  state.left.ciFails.0: 1 -> 0
State 9:
  state.fix.0.from: [] -> [1]
  state.fix.0.st: "none" -> "wait"
  state.fixedAt: [] -> [0]
State 10:
  state.fix.0.st: "wait" -> "run"
State 11:
  state.ci.0: "fail" -> "none"
  state.fixedAt: [0] -> []
  state.head.0: [1] -> [1, 11]
  state.left.cleanups.1: 1 -> 0
  state.passes: [] -> [{"agent": 2, "rd": [1, 11], "step": 1, "target": 0}]
  state.rep.1.ok: false -> true
  state.rep.1.rd: [] -> [1, 11]
  state.sst.1: "Active" -> "Reported"
  state.writes.1: 0 -> 1
  viol: [] -> ["fixAlone"]
```

### `own-pass` breaks `noOwnPass`

```
State 0: the run of 'ineligible', text 'approved'
State 1:
  state.phase.0: "Wait" -> "Run"
  state.pos.0: -1 -> 0
  state.sst.0: "Idle" -> "Ready"
State 2:
  state.sst.0: "Ready" -> "Active"
State 3:
  state.head.0: [] -> [1]
  state.rep.0.ok: false -> true
  state.sst.0: "Active" -> "Reported"
  state.writes.0: 0 -> 1
State 4:
  state.base.0: [] -> [1]
  state.pos.0: 0 -> 1
  state.sst.1: "Idle" -> "Ready"
  state.sst.2: "Idle" -> "Ready"
State 5:
  state.sst.2: "Ready" -> "Active"
State 6:
  state.sst.1: "Ready" -> "Active"
State 7:
  state.passes: [] -> [{"agent": 2, "rd": [1], "step": 2, "target": 0}]
  state.rep.2.ok: false -> true
  state.rep.2.rd: [] -> [1]
  state.sst.2: "Active" -> "Reported"
State 8:
  state.passes: [{"agent": 2, "rd": [1], "step": 2, "target": 0}] -> [{"agent": 1, "rd": [1], "step": 1, "target": 0}, {"agent": 2, "rd": [1], "step": 2, "target": 0}]
  state.rep.1.ok: false -> true
  state.rep.1.rd: [] -> [1]
  state.sst.1: "Active" -> "Reported"
  viol: [] -> ["noOwnPass"]
```

### `return-destination` breaks `onlyAllowedStartsOnFixtures`

```
State 0: the run of 'default', text 'approved'
State 1:
  state.phase.0: "Wait" -> "Run"
  state.pos.0: -1 -> 0
  state.sst.0: "Idle" -> "Ready"
State 2:
  state.sst.0: "Ready" -> "Active"
State 3:
  state.nfail.0: 0 -> 1
  state.rep.0.ret: -1 -> 2
  state.sst.0: "Active" -> "Reported"
State 4:
  state.pos.0: 0 -> 2
  state.sst.2: "Idle" -> "Ready"
  state.sst.3: "Idle" -> "Ready"
  viol: [] -> ["onlyAllowedStarts"]
```

### `group-reported` breaks `onlyAllowedStartsOnFixtures`

```
State 0: the run of 'default', text 'approved'
State 1:
  state.phase.0: "Wait" -> "Run"
  state.pos.0: -1 -> 0
  state.sst.0: "Idle" -> "Ready"
State 2:
  state.pos.0: 0 -> 1
  state.sst.1: "Idle" -> "Ready"
  viol: [] -> ["onlyAllowedStarts"]
```

### `default-common-head` breaks `onlyAllowedStartsOnFixtures`

```
State 0: the run of 'default', text 'approved'
State 1:
  state.phase.0: "Wait" -> "Run"
  state.pos.0: -1 -> 0
  state.sst.0: "Idle" -> "Ready"
State 2:
  state.sst.0: "Ready" -> "Active"
State 3:
  state.rep.0.ok: false -> true
  state.sst.0: "Active" -> "Reported"
State 4:
  state.pos.0: 0 -> 1
  state.sst.1: "Idle" -> "Ready"
State 5:
  state.sst.1: "Ready" -> "Active"
State 6:
  state.head.0: [] -> [11]
  state.rep.1.ok: false -> true
  state.sst.1: "Active" -> "Reported"
  state.writes.1: 0 -> 1
State 7:
  state.base.0: [] -> [11]
  state.pos.0: 1 -> 2
  state.sst.2: "Idle" -> "Ready"
  state.sst.3: "Idle" -> "Ready"
State 8:
  state.sst.2: "Ready" -> "Active"
State 9:
  state.sst.3: "Ready" -> "Active"
State 10:
  state.passes: [] -> [{"agent": 4, "rd": [11], "step": 3, "target": 0}]
  state.rep.3.ok: false -> true
  state.rep.3.rd: [] -> [11]
  state.sst.3: "Active" -> "Reported"
State 11:
  state.passes: [{"agent": 4, "rd": [11], "step": 3, "target": 0}] -> [{"agent": 3, "rd": [11], "step": 2, "target": 0}, {"agent": 4, "rd": [11], "step": 3, "target": 0}]
  state.rep.2.ok: false -> true
  state.rep.2.rd: [] -> [11]
  state.sst.2: "Active" -> "Reported"
State 12:
  state.pos.0: 2 -> 3
  state.rep.2.rd: [11] -> []
  state.rep.3.rd: [11] -> []
  state.sst.4: "Idle" -> "Ready"
State 13:
  state.sst.4: "Ready" -> "Active"
State 14:
  state.nfail.4: 0 -> 1
  state.rep.4.rd: [] -> [11]
  state.rep.4.ret: -1 -> 2
  state.sst.4: "Active" -> "Reported"
State 15:
  state.pos.0: 3 -> 2
  state.rep.2.ok: true -> false
  state.rep.3.ok: true -> false
  state.rep.4.rd: [11] -> []
  state.rep.4.ret: 2 -> -1
  state.sst.2: "Reported" -> "Ready"
  state.sst.3: "Reported" -> "Ready"
  state.sst.4: "Reported" -> "Idle"
State 16:
  state.sst.2: "Ready" -> "Active"
State 17:
  state.sst.3: "Ready" -> "Active"
State 18:
  state.head.0: [11] -> [11, 21]
  state.left.cleanups.2: 1 -> 0
  state.passes: [{"agent": 3, "rd": [11], "step": 2, "target": 0}, {"agent": 4, "rd": [11], "step": 3, "target": 0}] -> [{"agent": 3, "rd": [11, 21], "step": 2, "target": 0}, {"agent": 4, "rd": [11], "step": 3, "target": 0}]
  state.rep.2.ok: false -> true
  state.rep.2.rd: [] -> [11, 21]
  state.sst.2: "Active" -> "Reported"
  state.writes.2: 0 -> 1
State 19:
  state.head.0: [11, 21] -> [11, 21, 31]
  state.left.cleanups.3: 1 -> 0
  state.passes: [{"agent": 3, "rd": [11, 21], "step": 2, "target": 0}, {"agent": 4, "rd": [11], "step": 3, "target": 0}] -> [{"agent": 3, "rd": [11, 21], "step": 2, "target": 0}, {"agent": 4, "rd": [11, 31], "step": 3, "target": 0}]
  state.rep.3.ok: false -> true
  state.rep.3.rd: [] -> [11, 31]
  state.sst.3: "Active" -> "Reported"
  state.writes.3: 0 -> 1
State 20:
  state.base.0: [11] -> [11, 21, 31]
  state.pos.0: 2 -> 3
  state.rep.2.rd: [11, 21] -> []
  state.rep.3.rd: [11, 31] -> []
  state.sst.4: "Idle" -> "Ready"
  viol: [] -> ["onlyAllowedStarts"]
```

### `preserve-done` breaks `doneStays`

```
State 0: the run of 'stopped', text 'approved'
State 1:
  state.phase.0: "Wait" -> "Run"
  state.pos.0: -1 -> 0
  state.sst.0: "Idle" -> "Ready"
State 2:
  state.sst.0: "Ready" -> "Active"
State 3:
  state.rep.0.ok: false -> true
  state.sst.0: "Active" -> "Reported"
State 4:
  state.ci.0: "none" -> "pass"
State 5:
  state.phase.0: "Run" -> "Last"
  state.pos.0: 0 -> 1
State 6:
  state.phase.0: "Last" -> "Merging"
  state.retros.0: 0 -> 1
State 7:
  state.merges.0: 0 -> 1
  state.phase.0: "Merging" -> "Done"
State 8:
  state.defects: 0 -> 1
  state.left.defects: 1 -> 0
  state.notices: [] -> [[0, "told"]]
State 9:
  state.left.stops: 1 -> 0
  state.notices: [[0, "told"]] -> [[0, "stopped"], [0, "told"]]
  state.phase.0: "Done" -> "Stopped"
  state.rep.0.ok: true -> false
  state.sst.0: "Reported" -> "Idle"
  viol: [] -> ["doneStays"]
```

### `rejoin-repaired` breaks `completionOnFixtures`

```
State 0: the run of 'late-return', text 'approved'
State 1:
  state.phase.0: "Wait" -> "Run"
  state.pos.0: -1 -> 0
  state.sst.0: "Idle" -> "Ready"
State 2:
  state.sst.0: "Ready" -> "Active"
State 3:
  state.head.0: [] -> [1]
  state.rep.0.ok: false -> true
  state.rep.0.rd: [] -> [1]
  state.sst.0: "Active" -> "Reported"
  state.writes.0: 0 -> 1
State 4:
  state.ci.0: "none" -> "pass"
  state.phase.0: "Run" -> "Last"
  state.pos.0: 0 -> 1
State 5:
  state.base.1: [] -> [1]
  state.early.1: [] -> [0]
  state.head.1: [] -> [1]
  state.phase.1: "Wait" -> "Run"
  state.pos.1: -1 -> 0
  state.sst.1: "Idle" -> "Ready"
State 6:
  state.sst.1: "Ready" -> "Active"
State 7:
  state.nfail.1: 0 -> 1
  state.rep.1.failed: [] -> [0]
  state.rep.1.rd: [] -> [1]
  state.sst.1: "Active" -> "Reported"
State 8:
  state.announce: [] -> [0]
  state.base.0: [] -> [1]
  state.notices: [] -> [[0, "attestation-failed"]]
  state.paused: [] -> [1]
  state.phase.0: "Last" -> "Run"
  state.pos.0: 1 -> 0
  state.rep.0.ok: true -> false
  state.rep.0.rd: [1] -> []
  state.repairing: [] -> [0]
  state.sst.0: "Reported" -> "Ready"
  state.waitOn.1: [] -> [0]
State 9:
  state.paused: [1] -> []
  state.rep.1.failed: [0] -> []
  state.rep.1.rd: [1] -> []
  state.sst.1: "Reported" -> "Ready"
  state.waitOn.1: [0] -> []
State 10:
  state.sst.1: "Ready" -> "Active"
State 11:
  state.sst.0: "Ready" -> "Active"
State 12:
  state.ci.0: "pass" -> "none"
  state.head.0: [1] -> [1, 2]
  state.rep.0.ok: false -> true
  state.rep.0.rd: [] -> [1, 2]
  state.sst.0: "Active" -> "Reported"
  state.writes.0: 1 -> 2
State 13:
  state.base.0: [1] -> []
  state.phase.0: "Run" -> "Last"
  state.pos.0: 0 -> 1
  state.repairing: [0] -> []
State 14:
  state.passes: [] -> [{"agent": 2, "rd": [1], "step": 1, "target": 0}]
  state.rep.1.ok: false -> true
  state.rep.1.rd: [] -> [1]
  state.sst.1: "Active" -> "Reported"
State 15:
  state.pos.1: 0 -> 1
  state.sst.2: "Idle" -> "Ready"
State 16:
  state.sst.2: "Ready" -> "Active"
State 17:
  state.rep.2.ok: false -> true
  state.rep.2.rd: [] -> [1]
  state.sst.2: "Active" -> "Reported"
State 18:
  state.base.1: [1] -> []
  state.ci.1: "none" -> "pass"
  state.phase.1: "Run" -> "Last"
  state.pos.1: 1 -> 2
State 19:
  state.ci.0: "none" -> "pass"
```

### `repeat-attestation` breaks `measureDecreases`

```
State 0: the run of 'shared', text 'approved'
State 1:
  state.phase.1: "Wait" -> "Run"
  state.pos.1: -1 -> 0
  state.sst.1: "Idle" -> "Ready"
State 2:
  viol: [] -> ["measure"]
```

### `take-offer` breaks `measureDecreases`

```
State 0: the run of 'shared', text 'approved'
State 1:
  state.phase.1: "Wait" -> "Run"
  state.pos.1: -1 -> 0
  state.sst.1: "Idle" -> "Ready"
State 2:
  state.phase.0: "Wait" -> "Run"
  state.pos.0: -1 -> 0
  state.sst.0: "Idle" -> "Ready"
State 3:
  state.sst.1: "Ready" -> "Active"
State 4:
  state.tookHead: false -> true
  viol: [] -> ["measure"]
```

### `all-attesters` breaks `attestedDone`

```
State 0: the run of 'after-attester', text 'approved'
State 1:
  state.phase.0: "Wait" -> "Run"
  state.pos.0: -1 -> 0
  state.sst.0: "Idle" -> "Ready"
State 2:
  state.sst.0: "Ready" -> "Active"
State 3:
  state.head.0: [] -> [1]
  state.rep.0.ok: false -> true
  state.rep.0.rd: [] -> [1]
  state.sst.0: "Active" -> "Reported"
  state.writes.0: 0 -> 1
State 4:
  state.phase.0: "Run" -> "Last"
  state.pos.0: 0 -> 1
State 5:
  state.base.1: [] -> [1]
  state.early.1: [] -> [0]
  state.head.1: [] -> [1]
  state.phase.1: "Wait" -> "Run"
  state.pos.1: -1 -> 0
  state.sst.1: "Idle" -> "Ready"
State 6:
  state.sst.1: "Ready" -> "Active"
State 7:
  state.ci.0: "none" -> "pass"
State 8:
  state.phase.0: "Last" -> "Done"
  viol: [] -> ["attestedDone"]
```

### `early-inputs` breaks `attestedMergeOnFixtures`

```
State 0: the run of 'early-chain', text 'approved'
State 1:
  state.phase.0: "Wait" -> "Run"
  state.pos.0: -1 -> 0
  state.sst.0: "Idle" -> "Ready"
State 2:
  state.sst.0: "Ready" -> "Active"
State 3:
  state.head.0: [] -> [1]
  state.rep.0.ok: false -> true
  state.rep.0.rd: [] -> [1]
  state.sst.0: "Active" -> "Reported"
  state.writes.0: 0 -> 1
State 4:
  state.ci.0: "none" -> "pass"
  state.phase.0: "Run" -> "Last"
  state.pos.0: 0 -> 1
State 5:
  state.base.1: [] -> [1]
  state.early.1: [] -> [0]
  state.head.1: [] -> [1]
  state.phase.1: "Wait" -> "Run"
  state.pos.1: -1 -> 0
  state.sst.1: "Idle" -> "Ready"
State 6:
  state.base.2: [] -> [1]
  state.early.2: [] -> [0]
  state.head.2: [] -> [1]
  state.phase.2: "Wait" -> "Run"
  state.pos.2: -1 -> 0
  state.sst.2: "Idle" -> "Ready"
State 7:
  state.sst.1: "Ready" -> "Active"
State 8:
  state.sst.2: "Ready" -> "Active"
State 9:
  state.rep.2.ok: false -> true
  state.rep.2.rd: [] -> [1]
  state.sst.2: "Active" -> "Reported"
State 10:
  state.base.2: [1] -> []
  state.ci.2: "none" -> "pass"
  state.phase.2: "Run" -> "Last"
  state.pos.2: 0 -> 1
State 11:
  state.base.3: [] -> [1]
  state.early.3: [] -> [0]
  state.head.3: [] -> [1]
  state.phase.3: "Wait" -> "Run"
  state.pos.3: -1 -> 0
  state.sst.3: "Idle" -> "Ready"
State 12:
  state.phase.2: "Last" -> "Done"
State 13:
  state.sst.3: "Ready" -> "Active"
State 14:
  state.rep.3.ok: false -> true
  state.rep.3.rd: [] -> [1]
  state.sst.3: "Active" -> "Reported"
State 15:
  state.base.3: [1] -> []
  state.ci.3: "none" -> "pass"
  state.phase.3: "Run" -> "Last"
  state.pos.3: 0 -> 1
State 16:
  state.phase.3: "Last" -> "Merging"
  state.retros.3: 0 -> 1
State 17:
  state.mainSet: [] -> [1]
  state.merges.3: 0 -> 1
  state.phase.3: "Merging" -> "Done"
  viol: [] -> ["attestedMerge"]
```

### `no-open-fix` breaks `doneStays`

```
State 0: the run of 'shared-implementer', text 'approved'
State 1:
  state.phase.0: "Wait" -> "Run"
  state.pos.0: -1 -> 0
  state.sst.0: "Idle" -> "Ready"
State 2:
  state.sst.0: "Ready" -> "Active"
State 3:
  state.phase.1: "Wait" -> "Run"
  state.pos.1: -1 -> 0
  state.sst.2: "Idle" -> "Ready"
State 4:
  state.ci.0: "none" -> "pass"
State 5:
  state.ci.0: "pass" -> "none"
  state.head.0: [] -> [1]
  state.rep.0.ok: false -> true
  state.sst.0: "Active" -> "Reported"
  state.writes.0: 0 -> 1
State 6:
  state.sst.2: "Ready" -> "Active"
State 7:
  state.base.0: [] -> [1]
  state.pos.0: 0 -> 1
  state.sst.1: "Idle" -> "Ready"
State 8:
  state.sst.1: "Ready" -> "Active"
State 9:
  state.ci.0: "none" -> "fail"
  state.left.ciFails.0: 1 -> 0
State 10:
  state.fix.0.from: [] -> [1]
  state.fix.0.st: "none" -> "wait"
  state.fixedAt: [] -> [0]
  state.notices: [] -> [[0, "told"]]
State 11:
  state.ci.0: "fail" -> "none"
  state.fixedAt: [0] -> []
  state.head.0: [1] -> [1, 11]
  state.left.cleanups.1: 1 -> 0
  state.passes: [] -> [{"agent": 2, "rd": [1, 11], "step": 1, "target": 0}]
  state.rep.1.ok: false -> true
  state.rep.1.rd: [] -> [1, 11]
  state.sst.1: "Active" -> "Reported"
  state.writes.1: 0 -> 1
State 12:
  state.base.0: [1] -> []
  state.phase.0: "Run" -> "Last"
  state.pos.0: 1 -> 2
State 13:
  state.ci.0: "none" -> "pass"
State 14:
  state.phase.0: "Last" -> "Merging"
  state.retros.0: 0 -> 1
State 15:
  state.mainSet: [] -> [1, 11]
  state.merges.0: 0 -> 1
  state.phase.0: "Merging" -> "Done"
State 16:
  state.head.1: [] -> [21]
  state.rep.2.ok: false -> true
  state.sst.2: "Active" -> "Reported"
  state.writes.2: 0 -> 1
State 17:
  state.base.1: [] -> [21]
  state.pos.1: 0 -> 1
  state.sst.3: "Idle" -> "Ready"
State 18:
  state.sst.3: "Ready" -> "Active"
State 19:
  state.fix.0.st: "wait" -> "run"
State 20:
  state.ci.0: "pass" -> "none"
  state.fix.0.pushed: false -> true
  state.fix.0.st: "run" -> "ended"
  state.head.0: [1, 11] -> [1, 11, 2]
  state.writes.0: 1 -> 2
State 21:
  state.base.0: [] -> [1, 11, 2]
  state.fix.0.from: [1] -> []
  state.fix.0.pushed: true -> false
  state.fix.0.st: "ended" -> "none"
  state.phase.0: "Done" -> "Run"
  state.pos.0: 2 -> 1
  state.rep.1.ok: true -> false
  state.rep.1.rd: [1, 11] -> []
  state.sst.1: "Reported" -> "Ready"
  viol: [] -> ["doneStays"]
```

### `current-ci` breaks `completionOnFixtures`

```
State 0: the run of 'stopped', text 'approved'
State 1:
  state.phase.0: "Wait" -> "Run"
  state.pos.0: -1 -> 0
  state.sst.0: "Idle" -> "Ready"
State 2:
  state.sst.0: "Ready" -> "Active"
State 3:
  state.rep.0.ok: false -> true
  state.sst.0: "Active" -> "Reported"
State 4:
  state.phase.0: "Run" -> "Last"
  state.pos.0: 0 -> 1
State 5:
  state.phase.0: "Last" -> "Merging"
  state.retros.0: 0 -> 1
State 6:
  state.merges.0: 0 -> 1
  state.phase.0: "Merging" -> "Done"
```

### `separate-merge` breaks `mergeOrder`

```
State 0: the run of 'early-chain', text 'approved'
State 1:
  state.phase.0: "Wait" -> "Run"
  state.pos.0: -1 -> 0
  state.sst.0: "Idle" -> "Ready"
State 2:
  state.sst.0: "Ready" -> "Active"
State 3:
  state.head.0: [] -> [1]
  state.rep.0.ok: false -> true
  state.rep.0.rd: [] -> [1]
  state.sst.0: "Active" -> "Reported"
  state.writes.0: 0 -> 1
State 4:
  state.phase.0: "Run" -> "Last"
  state.pos.0: 0 -> 1
State 5:
  state.base.1: [] -> [1]
  state.early.1: [] -> [0]
  state.head.1: [] -> [1]
  state.phase.1: "Wait" -> "Run"
  state.pos.1: -1 -> 0
  state.sst.1: "Idle" -> "Ready"
State 6:
  state.base.2: [] -> [1]
  state.early.2: [] -> [0]
  state.head.2: [] -> [1]
  state.phase.2: "Wait" -> "Run"
  state.pos.2: -1 -> 0
  state.sst.2: "Idle" -> "Ready"
State 7:
  state.sst.2: "Ready" -> "Active"
State 8:
  state.sst.1: "Ready" -> "Active"
State 9:
  state.passes: [] -> [{"agent": 2, "rd": [1], "step": 1, "target": 0}]
  state.rep.1.ok: false -> true
  state.rep.1.rd: [] -> [1]
  state.sst.1: "Active" -> "Reported"
State 10:
  state.base.1: [1] -> []
  state.phase.1: "Run" -> "Last"
  state.pos.1: 0 -> 1
State 11:
  state.ci.0: "none" -> "pass"
State 12:
  state.phase.0: "Last" -> "Merging"
  state.retros.0: 0 -> 1
State 13:
  state.rep.2.ok: false -> true
  state.rep.2.rd: [] -> [1]
  state.sst.2: "Active" -> "Reported"
State 14:
  state.base.2: [1] -> []
  state.ci.2: "none" -> "pass"
  state.phase.2: "Run" -> "Last"
  state.pos.2: 0 -> 1
State 15:
  state.base.3: [] -> [1]
  state.head.3: [] -> [1]
  state.phase.3: "Wait" -> "Run"
  state.pos.3: -1 -> 0
  state.sst.3: "Idle" -> "Ready"
State 16:
  state.sst.3: "Ready" -> "Active"
State 17:
  state.phase.2: "Last" -> "Merging"
  state.retros.2: 0 -> 1
State 18:
  state.rep.3.ok: false -> true
  state.rep.3.rd: [] -> [1]
  state.sst.3: "Active" -> "Reported"
State 19:
  state.base.3: [1] -> []
  state.phase.3: "Run" -> "Last"
  state.pos.3: 0 -> 1
State 20:
  state.ci.3: "none" -> "pass"
State 21:
  state.phase.3: "Last" -> "Merging"
  state.retros.3: 0 -> 1
State 22:
  state.mainSet: [] -> [1]
  state.merges.0: 0 -> 1
  state.phase.0: "Merging" -> "Done"
  viol: [] -> ["mergeOrder"]
```

### `merge-needs` breaks `mergeOrder`

```
State 0: the run of 'early', text 'approved'
State 1:
  state.phase.0: "Wait" -> "Run"
  state.pos.0: -1 -> 0
  state.sst.0: "Idle" -> "Ready"
State 2:
  state.sst.0: "Ready" -> "Active"
State 3:
  state.head.0: [] -> [1]
  state.rep.0.ok: false -> true
  state.rep.0.rd: [] -> [1]
  state.sst.0: "Active" -> "Reported"
  state.writes.0: 0 -> 1
State 4:
  state.phase.0: "Run" -> "Last"
  state.pos.0: 0 -> 1
State 5:
  state.base.2: [] -> [1]
  state.early.2: [] -> [0]
  state.head.2: [] -> [1]
  state.phase.2: "Wait" -> "Run"
  state.pos.2: -1 -> 0
  state.sst.2: "Idle" -> "Ready"
State 6:
  state.base.1: [] -> [1]
  state.early.1: [] -> [0]
  state.head.1: [] -> [1]
  state.phase.1: "Wait" -> "Run"
  state.pos.1: -1 -> 0
  state.sst.1: "Idle" -> "Ready"
State 7:
  state.sst.1: "Ready" -> "Active"
State 8:
  state.sst.2: "Ready" -> "Active"
State 9:
  state.rep.2.ok: false -> true
  state.rep.2.rd: [] -> [1]
  state.sst.2: "Active" -> "Reported"
State 10:
  state.base.2: [1] -> []
  state.phase.2: "Run" -> "Last"
  state.pos.2: 0 -> 1
State 11:
  state.ci.2: "none" -> "pass"
State 12:
  state.passes: [] -> [{"agent": 2, "rd": [1], "step": 1, "target": 0}]
  state.rep.1.ok: false -> true
  state.rep.1.rd: [] -> [1]
  state.sst.1: "Active" -> "Reported"
State 13:
  state.base.1: [1] -> []
  state.ci.1: "none" -> "pass"
  state.phase.1: "Run" -> "Last"
  state.pos.1: 0 -> 1
State 14:
  state.phase.2: "Last" -> "Merging"
  state.retros.2: 0 -> 1
State 15:
  state.phase.1: "Last" -> "Merging"
  state.retros.1: 0 -> 1
State 16:
  state.mainSet: [] -> [1]
  state.merges.1: 0 -> 1
  state.phase.1: "Merging" -> "Done"
  viol: [] -> ["mergeOrder"]
```

### `merge-retro` breaks `oneRetroPerMergeOnFixtures`

```
State 0: the run of 'stopped', text 'approved'
State 1:
  state.phase.0: "Wait" -> "Run"
  state.pos.0: -1 -> 0
  state.sst.0: "Idle" -> "Ready"
State 2:
  state.sst.0: "Ready" -> "Active"
State 3:
  state.rep.0.ok: false -> true
  state.sst.0: "Active" -> "Reported"
State 4:
  state.phase.0: "Run" -> "Last"
  state.pos.0: 0 -> 1
State 5:
  state.ci.0: "none" -> "pass"
State 6:
  state.phase.0: "Last" -> "Merging"
State 7:
  state.merges.0: 0 -> 1
  state.phase.0: "Merging" -> "Done"
  viol: [] -> ["oneRetroPerMerge"]
```

### `parts-done` breaks `completionOnFixtures`

```
State 0: the run of 'nested', text 'approved'
State 1:
  state.phase.0: "Wait" -> "Run"
State 2:
  state.phase.1: "Wait" -> "Run"
  state.pos.1: -1 -> 0
  state.sst.0: "Idle" -> "Ready"
State 3:
  state.sst.0: "Ready" -> "Active"
State 4:
  state.head.1: [] -> [1]
  state.rep.0.ok: false -> true
  state.sst.0: "Active" -> "Reported"
  state.writes.0: 0 -> 1
State 5:
  state.base.1: [] -> [1]
  state.pos.1: 0 -> 1
  state.sst.1: "Idle" -> "Ready"
State 6:
  state.sst.1: "Ready" -> "Active"
State 7:
  state.head.0: [] -> [1]
  state.phase.0: "Run" -> "Last"
State 8:
  state.passes: [] -> [{"agent": 2, "rd": [1], "step": 1, "target": 1}]
  state.rep.1.ok: false -> true
  state.rep.1.rd: [] -> [1]
  state.sst.1: "Active" -> "Reported"
State 9:
  state.base.1: [1] -> []
  state.ci.1: "none" -> "pass"
  state.phase.1: "Run" -> "Last"
  state.pos.1: 1 -> 2
State 10:
  state.phase.1: "Last" -> "Done"
State 11:
  state.ci.0: "none" -> "pass"
State 12:
  state.phase.0: "Last" -> "Merging"
  state.retros.0: 0 -> 1
State 13:
  state.mainSet: [] -> [1]
  state.merges.0: 0 -> 1
  state.phase.0: "Merging" -> "Done"
```

### `fix-eligible` breaks `onlyAllowedStartsOnFixtures`

```
State 0: the run of 'independent', text 'approved'
State 1:
  state.phase.0: "Wait" -> "Run"
  state.pos.0: -1 -> 0
  state.sst.0: "Idle" -> "Ready"
State 2:
  state.sst.0: "Ready" -> "Active"
State 3:
  state.ci.0: "none" -> "fail"
  state.left.ciFails.0: 2 -> 1
State 4:
  state.fix.0.st: "none" -> "wait"
  state.fixedAt: [] -> [0]
  state.notices: [] -> [[0, "told"]]
  viol: [] -> ["onlyAllowedStarts"]
```

### `fix-once` breaks `oneFixPerHead`

```
State 0: the run of 'independent', text 'approved'
State 1:
  state.phase.0: "Wait" -> "Run"
  state.pos.0: -1 -> 0
  state.sst.0: "Idle" -> "Ready"
State 2:
  state.sst.0: "Ready" -> "Active"
State 3:
  state.ci.0: "none" -> "pass"
State 4:
  state.ci.0: "pass" -> "none"
  state.head.0: [] -> [1]
  state.rep.0.ok: false -> true
  state.sst.0: "Active" -> "Reported"
  state.writes.0: 0 -> 1
State 5:
  state.base.0: [] -> [1]
  state.pos.0: 0 -> 1
  state.sst.1: "Idle" -> "Ready"
State 6:
  state.sst.1: "Ready" -> "Active"
State 7:
  state.ci.0: "none" -> "fail"
  state.left.ciFails.0: 2 -> 1
State 8:
  state.fix.0.from: [] -> [1]
  state.fix.0.st: "none" -> "wait"
  state.fixedAt: [] -> [0]
  state.notices: [] -> [[0, "told"]]
State 9:
  state.fix.0.st: "wait" -> "run"
State 10:
  state.ci.0: "fail" -> "none"
  state.fix.0.st: "run" -> "ended"
State 11:
  state.passes: [] -> [{"agent": 2, "rd": [1], "step": 1, "target": 0}]
  state.rep.1.ok: false -> true
  state.rep.1.rd: [] -> [1]
  state.sst.1: "Active" -> "Reported"
State 12:
  state.fix.0.from: [1] -> []
  state.fix.0.st: "ended" -> "none"
State 13:
  state.base.0: [1] -> []
  state.phase.0: "Run" -> "Last"
  state.pos.0: 1 -> 2
State 14:
  state.ci.0: "none" -> "fail"
  state.left.ciFails.0: 1 -> 0
State 15:
  state.fix.0.from: [] -> [1]
  state.fix.0.st: "none" -> "wait"
  viol: [] -> ["measure", "oneFixPerHead"]
```

### `fix-drained` breaks `onlyAllowedStartsOnFixtures`

```
State 0: the run of 'independent', text 'approved'
State 1:
  state.phase.0: "Wait" -> "Run"
  state.pos.0: -1 -> 0
  state.sst.0: "Idle" -> "Ready"
State 2:
  state.sst.0: "Ready" -> "Active"
State 3:
  state.ci.0: "none" -> "pass"
State 4:
  state.ci.0: "pass" -> "none"
  state.head.0: [] -> [1]
  state.rep.0.ok: false -> true
  state.sst.0: "Active" -> "Reported"
  state.writes.0: 0 -> 1
State 5:
  state.base.0: [] -> [1]
  state.pos.0: 0 -> 1
  state.sst.1: "Idle" -> "Ready"
State 6:
  state.sst.1: "Ready" -> "Active"
State 7:
  state.ci.0: "none" -> "fail"
  state.left.ciFails.0: 2 -> 1
State 8:
  state.fix.0.from: [] -> [1]
  state.fix.0.st: "none" -> "wait"
  state.fixedAt: [] -> [0]
  state.notices: [] -> [[0, "told"]]
State 9:
  state.fix.0.st: "wait" -> "run"
State 10:
  state.ci.0: "fail" -> "none"
  state.fix.0.st: "run" -> "ended"
State 11:
  state.fix.0.from: [1] -> []
  state.fix.0.st: "ended" -> "none"
  viol: [] -> ["onlyAllowedStarts"]
```

### `restart-stopped` breaks `doneStays`

```
State 0: the run of 'shared', text 'approved'
State 1:
  state.phase.1: "Wait" -> "Run"
  state.pos.1: -1 -> 0
  state.sst.1: "Idle" -> "Ready"
State 2:
  state.phase.0: "Wait" -> "Run"
  state.pos.0: -1 -> 0
  state.sst.0: "Idle" -> "Ready"
State 3:
  state.sst.1: "Ready" -> "Active"
State 4:
  state.left.versions: 3 -> 2
  state.phase.0: "Run" -> "Wait"
  state.pos.0: 0 -> -1
  state.restarted: [] -> [0]
State 5:
  state.phase.0: "Wait" -> "Run"
  state.pos.0: -1 -> 0
State 6:
  state.rep.1.ok: false -> true
  state.sst.1: "Active" -> "Reported"
State 7:
  state.sst.0: "Ready" -> "Active"
State 8:
  state.ci.1: "none" -> "pass"
  state.phase.1: "Run" -> "Last"
  state.pos.1: 0 -> 1
State 9:
  state.phase.1: "Last" -> "Merging"
  state.retros.1: 0 -> 1
State 10:
  state.merges.1: 0 -> 1
  state.phase.1: "Merging" -> "Done"
State 11:
  state.rep.0.ok: false -> true
  state.sst.0: "Active" -> "Reported"
State 12:
  state.ci.0: "none" -> "pass"
  state.phase.0: "Run" -> "Last"
  state.pos.0: 0 -> 1
State 13:
  state.phase.0: "Last" -> "Merging"
  state.retros.0: 0 -> 1
State 14:
  state.left.versions: 2 -> 1
  state.phase.1: "Done" -> "Wait"
  state.pos.1: 1 -> -1
  state.rep.1.ok: true -> false
  state.restarted: [0] -> [0, 1]
  viol: [] -> ["doneStays"]
```

### `close-done` breaks `closeOnlyWhenDone`

```
State 0: the run of 'stopped', text 'approved'
State 1:
  state.phase.0: "Wait" -> "Run"
  state.pos.0: -1 -> 0
  state.sst.0: "Idle" -> "Ready"
State 2:
  state.sst.0: "Ready" -> "Active"
State 3:
  state.rep.0.ok: false -> true
  state.sst.0: "Active" -> "Reported"
State 4:
  state.phase.0: "Run" -> "Last"
  state.pos.0: 0 -> 1
State 5:
  state.ci.0: "none" -> "pass"
State 6:
  state.closed: false -> true
  viol: [] -> ["closeOnlyWhenDone"]
```

### `close-no-defect` breaks `closeOnlyWhenDone`

```
State 0: the run of 'stopped', text 'approved'
State 1:
  state.phase.0: "Wait" -> "Run"
  state.pos.0: -1 -> 0
  state.sst.0: "Idle" -> "Ready"
State 2:
  state.sst.0: "Ready" -> "Active"
State 3:
  state.rep.0.ok: false -> true
  state.sst.0: "Active" -> "Reported"
State 4:
  state.ci.0: "none" -> "pass"
State 5:
  state.phase.0: "Run" -> "Last"
  state.pos.0: 0 -> 1
State 6:
  state.phase.0: "Last" -> "Merging"
  state.retros.0: 0 -> 1
State 7:
  state.merges.0: 0 -> 1
  state.phase.0: "Merging" -> "Done"
State 8:
  state.defects: 0 -> 1
  state.left.defects: 1 -> 0
  state.notices: [] -> [[0, "told"]]
State 9:
  state.closed: false -> true
  viol: [] -> ["closeOnlyWhenDone"]
```

### `v-confirm-stale` breaks `completionOnFixtures`

```
State 0: the run of 'stale', text 'variant'
State 1:
  state.phase.0: "Wait" -> "Run"
  state.pos.0: -1 -> 0
  state.sst.0: "Idle" -> "Ready"
State 2:
  state.sst.0: "Ready" -> "Active"
State 3:
  state.passes: [] -> [{"agent": 1, "rd": [], "step": 0, "target": 0}]
  state.rep.0.ok: false -> true
  state.sst.0: "Active" -> "Reported"
  state.toTell.0.known: false -> true
State 4:
  state.sent.0.known: false -> true
  state.toTell.0.known: true -> false
State 5:
  state.pos.0: 0 -> 1
  state.sst.1: "Idle" -> "Ready"
State 6:
  state.sst.1: "Ready" -> "Active"
State 7:
  state.head.0: [] -> [11]
  state.rep.1.ok: false -> true
  state.rep.1.rd: [] -> [11]
  state.sst.1: "Active" -> "Reported"
  state.writes.1: 0 -> 1
State 8:
  state.phase.0: "Run" -> "Last"
  state.pos.0: 1 -> 2
State 9:
  state.ci.0: "none" -> "pass"
```

### `v-substitute` breaks `completionOnFixtures`

```
State 0: the run of 'oldinput', text 'variant'
State 1:
  state.phase.0: "Wait" -> "Run"
  state.pos.0: -1 -> 0
  state.sst.0: "Idle" -> "Ready"
State 2:
  state.sst.0: "Ready" -> "Active"
State 3:
  state.head.0: [] -> [1]
  state.rep.0.ok: false -> true
  state.sst.0: "Active" -> "Reported"
  state.writes.0: 0 -> 1
State 4:
  state.base.0: [] -> [1]
  state.pos.0: 0 -> 1
  state.sst.1: "Idle" -> "Ready"
State 5:
  state.sst.1: "Ready" -> "Active"
State 6:
  state.nfail.1: 0 -> 1
  state.rep.1.failed: [] -> [0]
  state.rep.1.rd: [] -> [1]
  state.sst.1: "Active" -> "Reported"
State 7:
  state.announce: [] -> [0]
  state.pos.0: 1 -> 0
  state.rep.0.ok: true -> false
  state.rep.1.failed: [0] -> []
  state.rep.1.rd: [1] -> []
  state.repairing: [] -> [0]
  state.sst.0: "Reported" -> "Ready"
  state.sst.1: "Reported" -> "Idle"
State 8:
  state.sst.0: "Ready" -> "Active"
State 9:
  state.head.0: [1] -> [1, 2]
  state.rep.0.ok: false -> true
  state.sst.0: "Active" -> "Reported"
  state.writes.0: 1 -> 2
State 10:
  state.base.0: [1] -> [1, 2]
  state.pos.0: 0 -> 1
  state.repairing: [0] -> []
  state.sst.1: "Idle" -> "Ready"
State 11:
  state.sst.1: "Ready" -> "Active"
State 12:
  state.passes: [] -> [{"agent": 2, "rd": [1, 2], "step": 1, "target": 0}]
  state.rep.1.ok: false -> true
  state.rep.1.rd: [] -> [1, 2]
  state.sst.1: "Active" -> "Reported"
  state.toTell.0.head: [] -> [1, 2]
  state.toTell.0.known: false -> true
State 13:
  state.announce: [0] -> []
  state.sent.0.head: [] -> [1, 2]
  state.sent.0.known: false -> true
  state.toTell.0.head: [1, 2] -> []
  state.toTell.0.known: true -> false
State 14:
  state.base.0: [1, 2] -> []
  state.ci.0: "none" -> "pass"
  state.phase.0: "Run" -> "Last"
  state.pos.0: 1 -> 2
State 15:
  state.phase.0: "Last" -> "Done"
State 16:
  state.base.1: [] -> [1, 2]
  state.head.1: [] -> [1, 2]
  state.phase.1: "Wait" -> "Run"
  state.pos.1: -1 -> 0
  state.sst.2: "Idle" -> "Ready"
State 17:
  state.sst.2: "Ready" -> "Active"
State 18:
  state.head.1: [1, 2] -> [1, 2, 21]
  state.rep.2.ok: false -> true
  state.sst.2: "Active" -> "Reported"
  state.writes.2: 0 -> 1
State 19:
  state.base.1: [1, 2] -> [1, 2, 21]
  state.pos.1: 0 -> 1
  state.sst.3: "Idle" -> "Ready"
State 20:
  state.sst.3: "Ready" -> "Active"
State 21:
  state.nfail.3: 0 -> 1
  state.rep.3.failed: [] -> [1]
  state.rep.3.rd: [] -> [1, 2, 21]
  state.sst.3: "Active" -> "Reported"
State 22:
  state.announce: [] -> [1]
  state.pos.1: 1 -> 0
  state.rep.2.ok: true -> false
  state.rep.3.failed: [1] -> []
  state.rep.3.rd: [1, 2, 21] -> []
  state.repairing: [] -> [1]
  state.sst.2: "Reported" -> "Ready"
  state.sst.3: "Reported" -> "Idle"
State 23:
  state.sst.2: "Ready" -> "Active"
State 24:
  state.head.1: [1, 2, 21] -> [1, 2, 21, 22]
  state.rep.2.ok: false -> true
  state.sst.2: "Active" -> "Reported"
  state.writes.2: 1 -> 2
State 25:
  state.base.1: [1, 2, 21] -> [1, 2, 21, 22]
  state.pos.1: 0 -> 1
  state.repairing: [1] -> []
  state.sst.3: "Idle" -> "Ready"
State 26:
  state.sst.3: "Ready" -> "Active"
State 27:
  state.ci.1: "none" -> "pass"
```

### `v-serialize-joined` breaks `oneStepPerAgent`

```
State 0: the run of 'serial', text 'variant'
State 1:
  state.phase.0: "Wait" -> "Run"
  state.pos.0: -1 -> 0
  state.sst.0: "Idle" -> "Ready"
  state.sst.1: "Idle" -> "Ready"
State 2:
  state.sst.1: "Ready" -> "Active"
State 3:
  state.sst.0: "Ready" -> "Active"
  viol: [] -> ["oneStepPerAgent"]
```

### `v-notify-head` breaks `completionOnFixtures`

```
State 0: the run of 'early', text 'variant'
State 1:
  state.phase.0: "Wait" -> "Run"
  state.pos.0: -1 -> 0
  state.sst.0: "Idle" -> "Ready"
State 2:
  state.sst.0: "Ready" -> "Active"
State 3:
  state.head.0: [] -> [1]
  state.rep.0.ok: false -> true
  state.rep.0.rd: [] -> [1]
  state.sst.0: "Active" -> "Reported"
  state.writes.0: 0 -> 1
State 4:
  state.phase.0: "Run" -> "Last"
  state.pos.0: 0 -> 1
State 5:
  state.base.2: [] -> [1]
  state.early.2: [] -> [0]
  state.head.2: [] -> [1]
  state.phase.2: "Wait" -> "Run"
  state.pos.2: -1 -> 0
  state.sst.2: "Idle" -> "Ready"
State 6:
  state.base.1: [] -> [1]
  state.early.1: [] -> [0]
  state.head.1: [] -> [1]
  state.phase.1: "Wait" -> "Run"
  state.pos.1: -1 -> 0
  state.sst.1: "Idle" -> "Ready"
State 7:
  state.sst.2: "Ready" -> "Active"
State 8:
  state.sst.1: "Ready" -> "Active"
State 9:
  state.passes: [] -> [{"agent": 2, "rd": [1], "step": 1, "target": 0}]
  state.rep.1.ok: false -> true
  state.rep.1.rd: [] -> [1]
  state.sst.1: "Active" -> "Reported"
State 10:
  state.base.1: [1] -> []
  state.phase.1: "Run" -> "Last"
  state.pos.1: 0 -> 1
State 11:
  state.ci.0: "none" -> "fail"
  state.left.ciFails.0: 1 -> 0
State 12:
  state.fix.0.from: [] -> [1]
  state.fix.0.st: "none" -> "wait"
  state.fixedAt: [] -> [0]
  state.notices: [] -> [[0, "told"]]
State 13:
  state.fix.0.st: "wait" -> "run"
State 14:
  state.ci.0: "fail" -> "none"
  state.fix.0.pushed: false -> true
  state.fix.0.st: "run" -> "ended"
  state.fixedAt: [0] -> []
  state.head.0: [1] -> [1, 2]
  state.writes.0: 1 -> 2
State 15:
  state.fix.0.from: [1] -> []
  state.fix.0.pushed: true -> false
  state.fix.0.st: "ended" -> "none"
  state.rep.0.rd: [1] -> [1, 2]
State 16:
  state.base.1: [] -> [1, 2]
  state.head.1: [1] -> [1, 2]
  state.phase.1: "Last" -> "Run"
  state.pos.1: 1 -> 0
  state.probe.1: [] -> [1]
  state.probeBack.1.phase: "Wait" -> "Last"
  state.probeBack.1.pos: -1 -> 1
  state.sst.1: "Reported" -> "Ready"
State 17:
  state.sst.1: "Ready" -> "Active"
State 18:
  state.rep.2.ok: false -> true
  state.rep.2.rd: [] -> [1]
  state.sst.2: "Active" -> "Reported"
State 19:
  state.base.2: [1] -> []
  state.ci.2: "none" -> "pass"
  state.phase.2: "Run" -> "Last"
  state.pos.2: 0 -> 1
State 20:
  state.ci.0: "none" -> "pass"
State 21:
  state.passes: [{"agent": 2, "rd": [1], "step": 1, "target": 0}] -> [{"agent": 2, "rd": [1, 2], "step": 1, "target": 0}]
  state.rep.1.rd: [1] -> [1, 2]
  state.sst.1: "Active" -> "Reported"
State 22:
  state.base.1: [1, 2] -> []
  state.phase.1: "Run" -> "Last"
  state.pos.1: 0 -> 1
  state.probe.1: [1] -> []
  state.probeBack.1.phase: "Last" -> "Wait"
  state.probeBack.1.pos: 1 -> -1
State 23:
  state.phase.0: "Last" -> "Done"
State 24:
  state.ci.1: "none" -> "pass"
State 25:
  state.phase.1: "Last" -> "Merging"
  state.retros.1: 0 -> 1
State 26:
  state.mainSet: [] -> [1, 2]
  state.merges.1: 0 -> 1
  state.phase.1: "Merging" -> "Done"
```

### `v-adopt-head` breaks `attestedMergeOnFixtures`

```
State 0: the run of 'early-chain', text 'variant'
State 1:
  state.phase.0: "Wait" -> "Run"
  state.pos.0: -1 -> 0
  state.sst.0: "Idle" -> "Ready"
State 2:
  state.sst.0: "Ready" -> "Active"
State 3:
  state.head.0: [] -> [1]
  state.rep.0.ok: false -> true
  state.rep.0.rd: [] -> [1]
  state.sst.0: "Active" -> "Reported"
  state.writes.0: 0 -> 1
State 4:
  state.ci.0: "none" -> "pass"
  state.phase.0: "Run" -> "Last"
  state.pos.0: 0 -> 1
State 5:
  state.base.2: [] -> [1]
  state.early.2: [] -> [0]
  state.head.2: [] -> [1]
  state.phase.2: "Wait" -> "Run"
  state.pos.2: -1 -> 0
  state.sst.2: "Idle" -> "Ready"
State 6:
  state.base.1: [] -> [1]
  state.early.1: [] -> [0]
  state.head.1: [] -> [1]
  state.phase.1: "Wait" -> "Run"
  state.pos.1: -1 -> 0
  state.sst.1: "Idle" -> "Ready"
State 7:
  state.sst.2: "Ready" -> "Active"
State 8:
  state.sst.1: "Ready" -> "Active"
State 9:
  state.rep.2.ok: false -> true
  state.rep.2.rd: [] -> [1]
  state.sst.2: "Active" -> "Reported"
State 10:
  state.base.2: [1] -> []
  state.phase.2: "Run" -> "Last"
  state.pos.2: 0 -> 1
State 11:
  state.base.3: [] -> [1]
  state.early.3: [] -> [0]
  state.head.3: [] -> [1]
  state.phase.3: "Wait" -> "Run"
  state.pos.3: -1 -> 0
  state.sst.3: "Idle" -> "Ready"
State 12:
  state.sst.3: "Ready" -> "Active"
State 13:
  state.rep.3.ok: false -> true
  state.rep.3.rd: [] -> [1]
  state.sst.3: "Active" -> "Reported"
State 14:
  state.base.3: [1] -> []
  state.ci.3: "none" -> "pass"
  state.phase.3: "Run" -> "Last"
  state.pos.3: 0 -> 1
State 15:
  state.phase.3: "Last" -> "Merging"
  state.retros.3: 0 -> 1
State 16:
  state.nfail.1: 0 -> 1
  state.rep.1.failed: [] -> [0]
  state.rep.1.rd: [] -> [1]
  state.sst.1: "Active" -> "Reported"
State 17:
  state.announce: [] -> [0]
  state.base.0: [] -> [1]
  state.notices: [] -> [[0, "attestation-failed"]]
  state.paused: [] -> [1]
  state.phase.0: "Last" -> "Run"
  state.pos.0: 1 -> 0
  state.rep.0.ok: true -> false
  state.rep.0.rd: [1] -> []
  state.repairing: [] -> [0]
  state.sst.0: "Reported" -> "Ready"
  state.waitOn.1: [] -> [0]
State 18:
  state.sst.0: "Ready" -> "Active"
State 19:
  state.ci.2: "none" -> "pass"
State 20:
  state.phase.2: "Last" -> "Done"
State 21:
  state.ci.0: "pass" -> "none"
  state.head.0: [1] -> [1, 2]
  state.rep.0.ok: false -> true
  state.rep.0.rd: [] -> [1, 2]
  state.sst.0: "Active" -> "Reported"
  state.writes.0: 1 -> 2
State 22:
  state.base.0: [1] -> []
  state.ci.0: "none" -> "pass"
  state.phase.0: "Run" -> "Last"
  state.pos.0: 0 -> 1
  state.repairing: [0] -> []
State 23:
  state.base.1: [1] -> [1, 2]
  state.head.1: [1] -> [1, 2]
  state.paused: [1] -> []
  state.rep.1.failed: [0] -> []
  state.rep.1.rd: [1] -> []
  state.sst.1: "Reported" -> "Ready"
  state.waitOn.1: [0] -> []
State 24:
  state.sst.1: "Ready" -> "Active"
State 25:
  state.mainSet: [] -> [1]
  state.merges.3: 0 -> 1
  state.phase.3: "Merging" -> "Done"
  viol: [] -> ["attestedMerge"]
```

### `v-targets-done` breaks `completionOnFixtures`

```
State 0: the run of 'after-attester', text 'variant'
State 1:
  state.phase.0: "Wait" -> "Run"
  state.pos.0: -1 -> 0
  state.sst.0: "Idle" -> "Ready"
State 2:
  state.sst.0: "Ready" -> "Active"
State 3:
  state.head.0: [] -> [1]
  state.rep.0.ok: false -> true
  state.rep.0.rd: [] -> [1]
  state.sst.0: "Active" -> "Reported"
  state.writes.0: 0 -> 1
State 4:
  state.phase.0: "Run" -> "Last"
  state.pos.0: 0 -> 1
State 5:
  state.base.1: [] -> [1]
  state.early.1: [] -> [0]
  state.head.1: [] -> [1]
  state.phase.1: "Wait" -> "Run"
  state.pos.1: -1 -> 0
  state.sst.1: "Idle" -> "Ready"
State 6:
  state.sst.1: "Ready" -> "Active"
State 7:
  state.passes: [] -> [{"agent": 2, "rd": [1], "step": 1, "target": 0}]
  state.rep.1.ok: false -> true
  state.rep.1.rd: [] -> [1]
  state.sst.1: "Active" -> "Reported"
  state.toTell.0.head: [] -> [1]
  state.toTell.0.known: false -> true
State 8:
  state.offers.1: [] -> [1]
  state.sent.0.head: [] -> [1]
  state.sent.0.known: false -> true
  state.toTell.0.head: [1] -> []
  state.toTell.0.known: true -> false
State 9:
  state.base.1: [1] -> []
  state.phase.1: "Run" -> "Last"
  state.pos.1: 0 -> 1
State 10:
  state.base.2: [] -> [1]
  state.head.2: [] -> [1]
  state.phase.2: "Wait" -> "Run"
  state.pos.2: -1 -> 0
  state.sst.2: "Idle" -> "Ready"
State 11:
  state.sst.2: "Ready" -> "Active"
State 12:
  state.rep.2.ok: false -> true
  state.rep.2.rd: [] -> [1]
  state.sst.2: "Active" -> "Reported"
State 13:
  state.base.2: [1] -> []
  state.ci.2: "none" -> "pass"
  state.phase.2: "Run" -> "Last"
  state.pos.2: 0 -> 1
State 14:
  state.phase.2: "Last" -> "Merging"
  state.retros.2: 0 -> 1
State 15:
  state.ci.1: "none" -> "pass"
State 16:
  state.phase.1: "Last" -> "Done"
State 17:
  state.ci.0: "none" -> "fail"
  state.left.ciFails.0: 1 -> 0
State 18:
  state.fix.0.from: [] -> [1]
  state.fix.0.st: "none" -> "wait"
  state.fixedAt: [] -> [0]
  state.notices: [] -> [[0, "told"]]
State 19:
  state.fix.0.st: "wait" -> "run"
State 20:
  state.ci.0: "fail" -> "none"
  state.fix.0.pushed: false -> true
  state.fix.0.st: "run" -> "ended"
  state.fixedAt: [0] -> []
  state.head.0: [1] -> [1, 2]
  state.writes.0: 1 -> 2
State 21:
  state.fix.0.from: [1] -> []
  state.fix.0.pushed: true -> false
  state.fix.0.st: "ended" -> "none"
  state.rep.0.rd: [1] -> [1, 2]
State 22:
  state.ci.0: "none" -> "pass"
```

### `refuse-cycle` breaks `completionOnFixtures`

```
State 0: the run of 'plain-cycle', text 'approved'
```

### `refuse-needs-part` breaks `completionOnFixtures`

```
State 0: the run of 'needs-part', text 'approved'
```

### `refuse-steps-and-owner` breaks `completionOnFixtures`

```
State 0: the run of 'owner-and-implementation', text 'approved'
State 1:
  state.phase.0: "Wait" -> "Run"
State 2:
  state.ci.0: "none" -> "pass"
  state.phase.0: "Run" -> "Last"
```

### `refuse-unattested` breaks `attestedDone`

```
State 0: the run of 'no-attester', text 'approved'
State 1:
  state.phase.0: "Wait" -> "Run"
  state.pos.0: -1 -> 0
  state.sst.0: "Idle" -> "Ready"
State 2:
  state.sst.0: "Ready" -> "Active"
State 3:
  state.head.0: [] -> [1]
  state.rep.0.ok: false -> true
  state.rep.0.rd: [] -> [1]
  state.sst.0: "Active" -> "Reported"
  state.writes.0: 0 -> 1
State 4:
  state.phase.0: "Run" -> "Last"
  state.pos.0: 0 -> 1
State 5:
  state.ci.0: "none" -> "pass"
State 6:
  state.phase.0: "Last" -> "Merging"
  state.retros.0: 0 -> 1
State 7:
  state.mainSet: [] -> [1]
  state.merges.0: 0 -> 1
  state.phase.0: "Merging" -> "Done"
  viol: [] -> ["attestedDone", "attestedMerge"]
```

### `refuse-attester-keyed` breaks `completionOnFixtures`

```
State 0: the run of 'both-author', text 'approved'
State 1:
  state.phase.0: "Wait" -> "Run"
  state.pos.0: -1 -> 0
  state.sst.0: "Idle" -> "Ready"
State 2:
  state.sst.0: "Ready" -> "Active"
State 3:
  state.head.0: [] -> [1]
  state.rep.0.ok: false -> true
  state.sst.0: "Active" -> "Reported"
  state.writes.0: 0 -> 1
State 4:
  state.base.0: [] -> [1]
  state.pos.0: 0 -> 1
  state.sst.1: "Idle" -> "Ready"
State 5:
  state.sst.1: "Ready" -> "Active"
State 6:
  state.nfail.1: 0 -> 1
  state.rep.1.failed: [] -> [0]
  state.rep.1.rd: [] -> [1]
  state.sst.1: "Active" -> "Reported"
State 7:
  state.announce: [] -> [0]
  state.pos.0: 1 -> 0
  state.rep.0.ok: true -> false
  state.rep.1.failed: [0] -> []
  state.rep.1.rd: [1] -> []
  state.repairing: [] -> [0]
  state.sst.0: "Reported" -> "Ready"
  state.sst.1: "Reported" -> "Idle"
State 8:
  state.sst.0: "Ready" -> "Active"
State 9:
  state.head.0: [1] -> [1, 2]
  state.rep.0.ok: false -> true
  state.sst.0: "Active" -> "Reported"
  state.writes.0: 1 -> 2
State 10:
  state.base.0: [1] -> [1, 2]
  state.pos.0: 0 -> 1
  state.repairing: [0] -> []
  state.sst.1: "Idle" -> "Ready"
State 11:
  state.sst.1: "Ready" -> "Active"
State 12:
  state.ci.0: "none" -> "pass"
```

### `refuse-merge-wait` breaks `completionOnFixtures`

```
State 0: the run of 'refused-merge', text 'approved'
State 1:
  state.phase.0: "Wait" -> "Run"
  state.pos.0: -1 -> 0
  state.sst.0: "Idle" -> "Ready"
State 2:
  state.sst.0: "Ready" -> "Active"
State 3:
  state.head.0: [] -> [1]
  state.rep.0.ok: false -> true
  state.rep.0.rd: [] -> [1]
  state.sst.0: "Active" -> "Reported"
  state.writes.0: 0 -> 1
State 4:
  state.phase.0: "Run" -> "Last"
  state.pos.0: 0 -> 1
State 5:
  state.ci.0: "none" -> "pass"
```

### `refuse-wait-cycle` breaks `completionOnFixtures`

```
State 0: the run of 'merge-cycle', text 'variant'
State 1:
  state.phase.1: "Wait" -> "Run"
  state.pos.1: -1 -> 0
  state.sst.1: "Idle" -> "Ready"
State 2:
  state.phase.0: "Wait" -> "Run"
  state.pos.0: -1 -> 0
  state.sst.0: "Idle" -> "Ready"
State 3:
  state.sst.1: "Ready" -> "Active"
State 4:
  state.sst.0: "Ready" -> "Active"
State 5:
  state.head.1: [] -> [11]
  state.rep.1.ok: false -> true
  state.rep.1.rd: [] -> [11]
  state.sst.1: "Active" -> "Reported"
  state.writes.1: 0 -> 1
State 6:
  state.ci.1: "none" -> "pass"
  state.phase.1: "Run" -> "Last"
  state.pos.1: 0 -> 1
State 7:
  state.head.0: [] -> [1]
  state.rep.0.ok: false -> true
  state.rep.0.rd: [] -> [1]
  state.sst.0: "Active" -> "Reported"
  state.writes.0: 0 -> 1
State 8:
  state.phase.0: "Run" -> "Last"
  state.pos.0: 0 -> 1
State 9:
  state.ci.0: "none" -> "pass"
```

### `action-subReport` breaks `completionOnFixtures`

```
State 0: the run of 'nested', text 'approved'
State 1:
  state.phase.0: "Wait" -> "Run"
State 2:
  state.phase.1: "Wait" -> "Run"
  state.pos.1: -1 -> 0
  state.sst.0: "Idle" -> "Ready"
State 3:
  state.sst.0: "Ready" -> "Active"
State 4:
  state.head.1: [] -> [1]
  state.rep.0.ok: false -> true
  state.sst.0: "Active" -> "Reported"
  state.writes.0: 0 -> 1
State 5:
  state.base.1: [] -> [1]
  state.pos.1: 0 -> 1
  state.sst.1: "Idle" -> "Ready"
State 6:
  state.sst.1: "Ready" -> "Active"
State 7:
  state.passes: [] -> [{"agent": 2, "rd": [1], "step": 1, "target": 1}]
  state.rep.1.ok: false -> true
  state.rep.1.rd: [] -> [1]
  state.sst.1: "Active" -> "Reported"
State 8:
  state.base.1: [1] -> []
  state.phase.1: "Run" -> "Last"
  state.pos.1: 1 -> 2
State 9:
  state.base.2: [] -> [1]
  state.head.2: [] -> [1]
  state.phase.2: "Wait" -> "Run"
  state.pos.2: -1 -> 0
  state.sst.2: "Idle" -> "Ready"
State 10:
  state.sst.2: "Ready" -> "Active"
State 11:
  state.head.2: [1] -> [1, 21]
  state.rep.2.ok: false -> true
  state.sst.2: "Active" -> "Reported"
  state.writes.2: 0 -> 1
State 12:
  state.base.2: [1] -> [1, 21]
  state.pos.2: 0 -> 1
  state.sst.3: "Idle" -> "Ready"
State 13:
  state.sst.3: "Ready" -> "Active"
State 14:
  state.ci.1: "none" -> "pass"
State 15:
  state.phase.1: "Last" -> "Done"
State 16:
  state.passes: [{"agent": 2, "rd": [1], "step": 1, "target": 1}] -> [{"agent": 2, "rd": [1], "step": 1, "target": 1}, {"agent": 7, "rd": [1, 21], "step": 3, "target": 2}]
  state.rep.3.ok: false -> true
  state.rep.3.rd: [] -> [1, 21]
  state.sst.3: "Active" -> "Reported"
State 17:
  state.base.2: [1, 21] -> []
  state.ci.2: "none" -> "pass"
  state.phase.2: "Run" -> "Last"
  state.pos.2: 1 -> 2
State 18:
  state.phase.2: "Last" -> "Done"
State 19:
  state.ci.0: "none" -> "pass"
```

## The negative controls of the checks

Each control of dispatch://INFRA-6542/artifact/verification-md that is not a planted fault above. The controls of
`c-witnesses` ran at `f1a663d5`; the others at `7ef94cc0`, whose files they read are the same at `f1a663d5` (the
corpus, its scripts, the README's tables and the variant's faults).

- **`c-properties`.** The planted faults are its controls. The weakened attestation is two of them: `own-pass` (an
  agent passes a task whose change holds its own implementation commit) breaks `noOwnPass`, and `all-attesters` (a
  task is done without a pass from each attester by an agent with no commit of it) breaks `attestedDone`; their traces
  are above.
- **`c-witnesses`.** The witness `didSubReport` as a reachability check, TLC on `plan_workflow` with the invariant
  `not(didSubReport)` (Job `infra6542-quint-dgc6b`): without a patch it is broken after 11,801 distinct states (the
  witness is reachable); with the patch of `action-subReport`, which takes the sub-owner's report out, it holds on the
  fault's fixture (35 distinct states): the witness is unreachable, and the check fails.
- **`c-faults`.** The planted faults themselves. Each fault that breaks no property is in README.md, "Faults that
  break no property", with its reason.
- **`c-coverage`.** A read of README.md's requirements table against the requirements of the root spec at version 30
  (each `**R<n>.**` of the spec against each row's first cell): 28 requirements, 28 rows, none unmapped. With the row of
  R16 taken out of a copy, the same read names R16 as unmapped and exits 1.
- **`c-candidates`.** The variant with `v-confirm-stale` taken out: the planted fault of that name breaks
  `completionOnFixtures`, the first model's counterexample of a stale pass that nothing runs again; its trace is above.
- **`c-corpus`**, in a copy of the files of this head:
  1. INFRA-1232 normal with the tester and the reviewer of `#root-verdict` taken out, so that no step attests
     `#rollout-evidence` or `#reader-record`: `refusals(p, "approved")` and `refusals(p, "variant")` both hold
     `unattested` (a `quint test` assertion that passes), while the plan as written has no refusal.
  2. `corpus/INFRA-1232-normal.md` with one `needs` value taken out of `#root-verdict`: `gen/plans.ts extract --check`
     on `plan-corpus.md` at version 1 names `corpus/INFRA-1232-normal.md:7` with the committed and the extracted line.
     Unchanged, it prints that each of the 14 plan files matches.
  3. `corpus/INFRA-1232-normal.qnt` with the task `#reader-record` and its step taken out: `gen/plans.test.ts` fails
     with `corpus/INFRA-1232-normal.qnt:15 differs from the script's output`, and the file's `shapeTest` fails (the
     shape of the value differs from the Model column).
  4. `corpus/README.md` with the row of INFRA-3193 normal taken out: `gen/plans.test.ts` fails, naming that row.
  5. README.md's gap of a task's repository is the bullet "A task's repository" of "Gaps of the plan form that the corpus writers reported"; taken out,
     no other line of the README names it.
