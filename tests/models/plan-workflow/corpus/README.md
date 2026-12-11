# The corpus of real plans

These are the plans that architect subagents wrote for twelve INFRA issues that closed in November
2026, for dispatch://INFRA-6542/spec#b-r-corpus (R7). The root's architect attached them to
dispatch://INFRA-6542 as dispatch://INFRA-6542/artifact/plan-corpus-md; this directory holds version 1
of that document: 14 plans, 8 normal and 6 optimized for speed.

- `<issue>-<variant>.md`: the plan's task blocks, in the order of its section of the document: each
  block's `:::plan_task{...}` line as its architect wrote it, with every attribute, and its closing
  `:::` line, with one blank line between blocks. A plan file holds no text of a block and no other
  line of the section, because this repository is public and that text names private
  infrastructure. The full text of each plan is the section of
  dispatch://INFRA-6542/artifact/plan-corpus-md at version 1 that its row below cites.
- `<issue>-<variant>.qnt`: the module `corpus_<issue>_<variant>` with `pure val PLAN`, the plan as a
  value of the type `Plan` of `../plan_form.qnt`, and the `quint test` `shapeTest`: the plan's shape
  by `shape(p)` of `../plan_form.qnt` is the number in the Model column below.
  The testing-role constructor is `Tester`, because `quint test` runs definitions whose names end in `Test`.
- `all.qnt`: the module `corpus` with `pure val CORPUS`, every plan in file order.

## Where each plan came from

| Plan file | Issue | Source | Variant |
| --- | --- | --- | --- |
| [INFRA-1042-normal.md](INFRA-1042-normal.md) | dispatch://INFRA-1042 | dispatch://INFRA-6542/artifact/plan-corpus-md@v1, section `## INFRA-1042, normal` | normal |
| [INFRA-1042-speed.md](INFRA-1042-speed.md) | dispatch://INFRA-1042 | dispatch://INFRA-6542/artifact/plan-corpus-md@v1, section `## INFRA-1042, speed` | speed |
| [INFRA-1232-normal.md](INFRA-1232-normal.md) | dispatch://INFRA-1232 | dispatch://INFRA-6542/artifact/plan-corpus-md@v1, section `## INFRA-1232, normal` | normal |
| [INFRA-1702-speed.md](INFRA-1702-speed.md) | dispatch://INFRA-1702 | dispatch://INFRA-6542/artifact/plan-corpus-md@v1, section `## INFRA-1702, speed` | speed |
| [INFRA-1742-normal.md](INFRA-1742-normal.md) | dispatch://INFRA-1742 | dispatch://INFRA-6542/artifact/plan-corpus-md@v1, section `## INFRA-1742, normal` | normal |
| [INFRA-2043-speed.md](INFRA-2043-speed.md) | dispatch://INFRA-2043 | dispatch://INFRA-6542/artifact/plan-corpus-md@v1, section `## INFRA-2043, speed` | speed |
| [INFRA-3193-normal.md](INFRA-3193-normal.md) | dispatch://INFRA-3193 | dispatch://INFRA-6542/artifact/plan-corpus-md@v1, section `## INFRA-3193, normal` | normal |
| [INFRA-3348-speed.md](INFRA-3348-speed.md) | dispatch://INFRA-3348 | dispatch://INFRA-6542/artifact/plan-corpus-md@v1, section `## INFRA-3348, speed` | speed |
| [INFRA-3585-normal.md](INFRA-3585-normal.md) | dispatch://INFRA-3585 | dispatch://INFRA-6542/artifact/plan-corpus-md@v1, section `## INFRA-3585, normal` | normal |
| [INFRA-4681-normal.md](INFRA-4681-normal.md) | dispatch://INFRA-4681 | dispatch://INFRA-6542/artifact/plan-corpus-md@v1, section `## INFRA-4681, normal` | normal |
| [INFRA-4681-speed.md](INFRA-4681-speed.md) | dispatch://INFRA-4681 | dispatch://INFRA-6542/artifact/plan-corpus-md@v1, section `## INFRA-4681, speed` | speed |
| [INFRA-479-normal.md](INFRA-479-normal.md) | dispatch://INFRA-479 | dispatch://INFRA-6542/artifact/plan-corpus-md@v1, section `## INFRA-479, normal` | normal |
| [INFRA-57-normal.md](INFRA-57-normal.md) | dispatch://INFRA-57 | dispatch://INFRA-6542/artifact/plan-corpus-md@v1, section `## INFRA-57, normal` | normal |
| [INFRA-988-speed.md](INFRA-988-speed.md) | dispatch://INFRA-988 | dispatch://INFRA-6542/artifact/plan-corpus-md@v1, section `## INFRA-988, speed` | speed |

## The modules that check each plan, and its last measured run

The approved target is root spec v47, issue spec v43, Verification v42 and plan v73.
The only production text remains `approved`. The Modules column names configured inputs, not completed results for this candidate.
INFRA-1232 normal is in `plan_workflow.qnt` and `deep.qnt`.
The `checks-test` leg of `model-plan-workflow` also runs its `shapeTest`.
The deep setups part checks it alone at the family's bounds on the compiled `family_data.qnt` with the plan as data, through the data-binding TLC kind (`quint-check.sh tlc-data`), in the job `plan-workflow-tlc` of the daily run and a deep dispatch.
The equality check `plan-workflow-equal-corpus-infra1232-normal-approved` checks the same plan and all 33 properties again in the weekly run and a deep dispatch, at the family's bounds: on the compile of `family_1232_approved.qnt` in the job `plan-workflow-equal-1232-compile`, on the compiled `family_data.qnt` with the plan as data in `plan-workflow-equal-1232-data`, and by comparing the two logs in `plan-workflow-equal-1232`, which reports the check.
The three other normal plans with corpus parts are INFRA-4681, INFRA-3193 and INFRA-3585.
Each corpus part checks its plan alone at the family's bounds on the compiled `family_data.qnt` with the plan as data, in the job `plan-workflow-tlc` of the daily run and a deep dispatch; the fast check typechecks the generated `corpus_INFRA_<n>_normal_approved.qnt` module that holds the same plan.
`sim_deep.qnt` includes all fourteen plans through `all.qnt`.
The model README (`../README.md`), "The deep run's parts", gives the current checker commands and result ids.

The runtime gives each canonical issue one owner and execution, with per-issue continuation, generation and close state.
Needs, part reports and commissioned inclusion references retain the run they consumed.
Done-run references remain fixed. Unfinished retired work resolves to its replacement execution.
Ordinary requests retain canonical task IDs, lifetime writes, authors and immutable records of earlier runs.
Repository-local merges retain actual commit/run subjects. Foreign consumers read revisions without joining unrelated Git histories.
`MAX_RUNS` is nine writes per step per execution, not nine lifetime writes.
The model README gives the run-offset commit formula and the source-level finite-measure argument.
`diagnose` records only actual interrupted routes or unresolved waits and tells each affected unit's managing owner the closed issue and merge.
`resumeAgents` preserves execution and repairs no route. `handOver` preserves a labelled child's selection and evidence without a new execution.
`ownerRepairReady` enables a required original R16 repair only after its same-issue role defect waits and the correct owner is told.
The new task remains owed after selection takes the defect. This is separate from the next-generation path.
The approved unit-scoped Completion exception also covers the exact held execution's own role defect while its actual interruption stands; other tasks, executions and causes stay owed.
Route recovery restores that report's obligation without deleting it or treating withdrawal as repair.
The separate `defectNotice` predicate audits a unique defect/owner receipt in the recording move, independently of interruption notices or `noSilentStuck`.

These runtime changes do not change any of the fourteen committed plan values or the counting convention below.
The source rows and Model-column shape rows remain unchanged for the generator's corpus-document consumer.
The generator does not infer corpus shape from later runtime slots or execution histories.

Root v45's R32 changes how a Bazel-target check result is produced, derived and recorded.
The model takes that result as an input. Its head binding, attestation, failure/fix, notices and close remain workflow behavior.
The model README gives the separate R32 clause delta and [v-ci-target] and [v-ci-target-production] links.
Those are agreed external proofs, not claims of merged implementation or passing outcomes.
The source-backed interruption and repair paths are described in the model README. This 33-property candidate has no completed full-batch, final-head or compiler-option proof recorded.

Final-head approved-text measurements remain pending for all fourteen corpus plans.
Every approved-source hold must check all 33 properties, including `noLostWork`, `externalInterruption` and `defectNotice`.
The source exports 43 witness predicates; the five-job/fifteen-facade/94-fast/520-deep inventory describes the 33-property/43-witness CI after the mapping update.
The new owner-7 route and one-credit resume cases, like `composition-interruption-defect`, are whole-model/fixed-test setups rather than new generated facades.
The earlier v44 evidence archive identified in `../README.md` records the 16-state manual-parent-close counterexample in its whole-model, deep-simulator and isolated composition-readiness holds.
No generic whole-model hold or complete-domain claim follows from passing fixed-action modules.
The earlier scope discussion remains at dispatch://INFRA-6542/comment/bfa5c156-fda7-49dc-9cdb-f0490f342d7d and dispatch://INFRA-6542/comment/c3aec705-ade5-4664-8a78-7fd85b0c18d8.
The Work question remains recorded at dispatch://INFRA-6542/comment/d59f0b99-fad0-4645-97df-35523c051ed1.
The 16-state trace remains evidence before external interruption, not an external-mechanism gap.
The targeted owner-repair measurement records a remaining 46-state Completion counterexample in `noticedChildDefectLacksMatchingOwnerProposalCandidateTest`.
Its `composition-interruption-defect` fixture has one defect, one later version and at most one extra original task slot.
The prepared repair belongs to issue 3's owner 9, but this trace's role defect belongs to interrupted issue 1's owner 7.
The scope question at dispatch://INFRA-6542/comment/59f4b1ec-385d-4f4b-86fc-1cc88954fb53 and dispatch://INFRA-6542/comment/5dc782df-286c-4efe-96e3-77e0acee68d1 is settled by the root's v40/v36 approval, dispatch://INFRA-6542/comment/a7df72c2-b874-4860-ba64-ece0de11bd63.
The measured b285bf01 trace and its old `not(completion)` expectation remain historical; new-source passing outcomes are not inferred from that archive.
This fixture finding is not proof that the workflow lacks a permitted recovery.
Its full logs, commands, bounds and trace are retained in dispatch://INFRA-6542/artifact/plan-workflow-owner-repair-measurement-tar-gz@v1.
Targeted repair/control observations do not establish full-batch, final-head or exhaustive corpus results.
Current corpus placement and limits remain provisional.
The historical 1,800-second and 27,000-second runs do not establish the corrected model's cutoff.
A pending measurement is neither a pass nor a negative result.

Three completed standalone runs of the root-version-40 model at
`6afc436aeeaf1d0c091e9b3eadbe3f6a15d80cdf` checked all 24 properties together:

| Plan | Method | Distinct states | Queue at end | TLC time | Whole checker time | Last line | Retained log |
| --- | --- | --- | --- | --- | --- | --- | --- |
| INFRA-4681 normal | Exhaustive TLC, exit 0 | 325,972 | Empty | 2,812 s | 2,910 s | `== RESULT corpus-INFRA-4681_normal rc=0 seconds=2910` | dispatch://INFRA-6542/artifact/plan-workflow-corpus-4681-normal-6afc436a-log |
| INFRA-3193 normal | Exhaustive TLC, exit 0 | 474,067 | Empty | 4,923 s | 5,030 s | `== RESULT corpus-INFRA-3193_normal rc=0 seconds=5030` | dispatch://INFRA-6542/artifact/plan-workflow-corpus-3193-normal-6afc436a-log |
| INFRA-3585 normal | Exhaustive TLC, exit 0 | 21,567,090 | Empty | 21,625 s | 21,649 s | `== RESULT corpus-INFRA-3585_normal rc=0 seconds=21649` | dispatch://INFRA-6542/artifact/plan-workflow-corpus-3585-normal-6afc436a-log |

Each used one failed report per step, other counts zero, `chains+uncoded`, a 12 GiB heap and four TLC workers in a 4-CPU build Job.
These are completed individual results, not a success rate over the other searches.
They neither establish version 45's composition properties nor replace a result at its final head.

The source manifests, logs and exact index are in dispatch://INFRA-6542/artifact/plan-workflow-corrected-v40-corpus-parts-tar-gz.
The index is also available at dispatch://INFRA-6542/artifact/plan-workflow-corrected-v40-corpus-index-json.
The INFRA-3585 normal checker reported 21,649 s, 49 s beyond six hours on that build surface.
That is not a hosted-runner measurement or a limit for the final approved candidate.
Final-head GitHub measurements must determine the configured parts and their timeouts.

The family runs in 512 shards of 32 or 31 plans on the weekly schedule, at most 32 shard parts at once in a run.
Shards 0..255 report under `formal-models-deep / plan-workflow-shards-0`; shards 256..511 report under `formal-models-deep / plan-workflow-shards-256`.
Four shards of 64 plans of a 256-way split took TLC 1,366 to 14,129 s on GitHub's runner on the compiled module, which set that count (the model README, "The deep run's parts").
A shard part that passes four hours is a finding that splits the family further and retains every family plan.
No completed run of the 512 shard parts at the final approved candidate is claimed.

### Earlier v40 corpus measurements

The thirteen runs at `81e94ca571abe0917354629dbc3679a3a8d0b8fb` checked the 21 properties listed in their logs.
Each used one failed report per step, other counts zero, `chains+uncoded`, four TLC workers and a 12 GiB heap.
The build containers had four CPUs and 19 GiB of memory under gVisor.
These are build-Job times, not GitHub runner times.
They establish no version-45 composition result or final-head result.

The complete logs, source manifests and digest index are retained in:

- dispatch://INFRA-6542/artifact/plan-workflow-v40-corpus-terminal-records-tar-gz
- dispatch://INFRA-6542/artifact/plan-workflow-v40-corpus-terminal-index-json

| Plan | Observed result | TLC time | Last line of the checker log |
| --- | --- | --- | --- |
| INFRA-4681 normal | TLC exit 0; 325,972 distinct states; queue empty | 1,455 s | `== RESULT corpus-INFRA-4681_normal rc=0 seconds=1515` |
| INFRA-3193 normal | TLC exit 0; 474,067 distinct states; queue empty | 1,078 s | `== RESULT corpus-INFRA-3193_normal rc=0 seconds=1133` |
| INFRA-3585 normal | TLC exit 0; 21,567,090 distinct states; queue empty | 19,237 s | `== RESULT corpus-INFRA-3585_normal rc=0 seconds=19267` |
| INFRA-1042 normal | Exhaustive search did not finish within the 27,000 s bound | — | `== RESULT corpus-INFRA-1042_normal rc=124 seconds=27001` |
| INFRA-1042 speed | Exhaustive search did not finish within the 27,000 s bound | — | `== RESULT corpus-INFRA-1042_speed rc=124 seconds=27000` |
| INFRA-1702 speed | Exhaustive search did not finish within the 27,000 s bound | — | `== RESULT corpus-INFRA-1702_speed rc=124 seconds=27000` |
| INFRA-1742 normal | Exhaustive search did not finish within the 27,000 s bound | — | `== RESULT corpus-INFRA-1742_normal rc=124 seconds=27001` |
| INFRA-2043 speed | Exhaustive search did not finish within the 27,000 s bound | — | `== RESULT corpus-INFRA-2043_speed rc=124 seconds=27001` |
| INFRA-3348 speed | Exhaustive search did not finish within the 27,000 s bound | — | `== RESULT corpus-INFRA-3348_speed rc=124 seconds=27001` |
| INFRA-4681 speed | Exhaustive search did not finish within the 27,000 s bound | — | `== RESULT corpus-INFRA-4681_speed rc=124 seconds=27000` |
| INFRA-479 normal | Exhaustive search did not finish within the 27,000 s bound | — | `== RESULT corpus-INFRA-479_normal rc=124 seconds=27000` |
| INFRA-57 normal | Exhaustive search did not finish within the 27,000 s bound | — | `== RESULT corpus-INFRA-57_normal rc=124 seconds=27002` |
| INFRA-988 speed | Exhaustive search did not finish within the 27,000 s bound | — | `== RESULT corpus-INFRA-988_speed rc=124 seconds=27002` |

Every timed-out run remains in the table.
No timeout supplies an exhaustive hold verdict.
Three initially incomplete log files were recovered from Cloud Logging without rerunning a checker.
The successful rows require the retained TLC exit and empty queue, not the Job's terminal condition alone.

### Older variant measurements

The result columns below are historical.
Their `approved` text was root version 37, not the current approved model.
Each initial run used one failed report per step and other bounds 0.
TLC checked the hold properties within 1,800 s.
Commit `e0d42d1d2b05` added the table on 2026-12-06.
The INFRA-1232 normal figure of 13,082 states in 27 s and INFRA-4681 normal figure of 137,504 states in 95 s came from model head `997cc243` (2026-11-30), not the current 33-property family run.
They do not establish which current input is smallest.
Where it did not finish, the simulator checked each invariant at seed `0x6542`, 500 samples and 200 steps.
dispatch://INFRA-6542/artifact/report-md gives every row and trace.
At `be044c86`, the Jobs were `rp2-<plan>`, with the first column's plan name.
The two `997cc243` rows ran in `infra6542-quint-mwqwf` and `infra6542-quint-gthcz`
(dispatch://INFRA-6542/artifact/report-md@v3, "The runs of this document").
The later INFRA-3585 normal runs from `89909839` checked the 16 hold properties without a time limit.
Their states and times remain in the model README's "Historical deep results".

The 27,000-second column records the old approved text, `variant` and `variant2`, in that order.
Those runs checked the 16 hold properties plus each text's kept properties.
They ran from `229aeac5`.
Their logs are in dispatch://INFRA-6542/artifact/plan-workflow-corpus-27000s-2026-12-07-tar-gz at version 2.
The `variant3` and `variant4` large-plan Jobs from `9113348b` were stopped without completed bound measurements.
They are neither timeouts nor passes.

| Plan | Modules: current job, parts | Historical approved (v37) | Historical variant | Historical 27,000 s (approved, variant, variant2) | Initial measured head |
| --- | --- | --- | --- | --- | --- |
| [INFRA-1042-normal](INFRA-1042-normal.md) | `sim_deep.qnt`: `plan-workflow-tlc`, `plan-workflow-simulator-approved` | TLC: no end in 1800 s (410,842 states); simulator: no violation | TLC: no end in 1800 s (387,353 states); simulator: no violation | no end: 4,818,391 distinct states, 1,055,980 in the queue at 26948 s; no end: 3,910,167 distinct states, 937,446 in the queue at 26956 s; no end: 3,930,332 distinct states, 942,249 in the queue at 26956 s | `be044c86` |
| [INFRA-1042-speed](INFRA-1042-speed.md) | `sim_deep.qnt`: `plan-workflow-tlc`, `plan-workflow-simulator-approved` | TLC: no end in 1800 s (330,107 states); simulator: no violation | TLC: no end in 1800 s (251,077 states); simulator: no violation | no end: 3,942,278 distinct states, 1,640,795 in the queue at 26949 s; no end: 2,988,225 distinct states, 1,266,761 in the queue at 26916 s; no end: 2,994,035 distinct states, 1,260,118 in the queue at 26914 s | `be044c86` |
| [INFRA-1232-normal](INFRA-1232-normal.md) | `plan_workflow.qnt`: `model-plan-workflow`; `deep.qnt`, and `family_data.qnt` with the plan as data: `plan-workflow-tlc`, `plan-workflow-setups-approved`; `family_1232_approved.qnt`: `plan-workflow-equal-1232-compile`; `family_data.qnt` with the plan as data: `plan-workflow-equal-1232-data`; comparison: `plan-workflow-equal-1232`; `sim_deep.qnt`: `plan-workflow-tlc`, `plan-workflow-simulator-approved` | TLC: holds, 13,082 states, 27 s; `completion` broken | TLC: holds, 18,478 states, 35 s | not run: a part | `997cc243` |
| [INFRA-1702-speed](INFRA-1702-speed.md) | `sim_deep.qnt`: `plan-workflow-tlc`, `plan-workflow-simulator-approved` | TLC: no end in 1800 s (645,355 states); simulator: no violation | TLC: no end in 1800 s (441,366 states); simulator: no violation | no end: 3,566,806 distinct states, 1,488,489 in the queue at 26949 s; no end: 3,000,250 distinct states, 1,242,855 in the queue at 26971 s; no end: 2,830,863 distinct states, 1,162,431 in the queue at 26921 s | `be044c86` |
| [INFRA-1742-normal](INFRA-1742-normal.md) | `sim_deep.qnt`: `plan-workflow-tlc`, `plan-workflow-simulator-approved` | TLC: no end in 1800 s (2,261,856 states); simulator: `completion` broken | TLC: no end in 1800 s (1,857,955 states); simulator: no violation | no end: 24,824,647 distinct states, 4,037,423 in the queue at 26946 s; no end: 19,929,835 distinct states, 4,018,177 in the queue at 26946 s; no end: 19,458,593 distinct states, 3,896,521 in the queue at 26946 s | `be044c86` |
| [INFRA-2043-speed](INFRA-2043-speed.md) | `sim_deep.qnt`: `plan-workflow-tlc`, `plan-workflow-simulator-approved` | TLC: no end in 1800 s (1,676,139 states); simulator: `completion` broken | TLC: no end in 1800 s (1,360,268 states); simulator: no violation | no end: 22,018,340 distinct states, 1,780,433 in the queue at 26947 s; no end: 16,973,519 distinct states, 3,150,323 in the queue at 26947 s; no end: 16,436,398 distinct states, 2,997,793 in the queue at 26946 s | `be044c86` |
| [INFRA-3193-normal](INFRA-3193-normal.md) | `family_data.qnt` with the plan as data: `plan-workflow-tlc`, `plan-workflow-corpus-INFRA-3193-normal-approved`; `sim_deep.qnt`: `plan-workflow-tlc`, `plan-workflow-simulator-approved` | TLC: holds, 244,416 states, 464 s | TLC: holds, 418,120 states, 1237 s | not run: a part | `be044c86` |
| [INFRA-3348-speed](INFRA-3348-speed.md) | `sim_deep.qnt`: `plan-workflow-tlc`, `plan-workflow-simulator-approved` | TLC: no end in 1800 s (460,346 states); simulator: no violation | TLC: no end in 1800 s (250,316 states); simulator: no violation | no end: 7,682,465 distinct states, 3,028,333 in the queue at 26947 s; no end: 5,861,793 distinct states, 2,357,599 in the queue at 26951 s; no end: 5,831,930 distinct states, 2,343,724 in the queue at 26951 s | `be044c86` |
| [INFRA-3585-normal](INFRA-3585-normal.md) | `family_data.qnt` with the plan as data: `plan-workflow-tlc`, `plan-workflow-corpus-INFRA-3585-normal-approved`; `sim_deep.qnt`: `plan-workflow-tlc`, `plan-workflow-simulator-approved` | TLC: holds, 724,732 states, 839 s; `completion` broken | TLC: no end in 1800 s (1,338,920 states); simulator: no violation | not run: a part | `be044c86` |
| [INFRA-4681-normal](INFRA-4681-normal.md) | `family_data.qnt` with the plan as data: `plan-workflow-tlc`, `plan-workflow-corpus-INFRA-4681-normal-approved`; `sim_deep.qnt`: `plan-workflow-tlc`, `plan-workflow-simulator-approved` | TLC: holds, 137,504 states, 95 s | TLC: holds, 175,960 states, 143 s | not run: a part | `997cc243` |
| [INFRA-4681-speed](INFRA-4681-speed.md) | `sim_deep.qnt`: `plan-workflow-tlc`, `plan-workflow-simulator-approved` | TLC: no end in 1800 s (1,744,756 states); simulator: no violation | TLC: no end in 1800 s (1,380,254 states); simulator: no violation | no end: 12,048,027 distinct states, 3,126,599 in the queue at 26946 s; no end: 9,400,645 distinct states, 2,507,199 in the queue at 26947 s; no end: 8,799,015 distinct states, 2,320,016 in the queue at 26947 s | `be044c86` |
| [INFRA-479-normal](INFRA-479-normal.md) | `sim_deep.qnt`: `plan-workflow-tlc`, `plan-workflow-simulator-approved` | TLC: no end in 1800 s (395,785 states); simulator: no violation | TLC: no end in 1800 s (368,997 states); simulator: no violation | no end: 2,913,460 distinct states, 1,022,487 in the queue at 26949 s; no end: 2,448,641 distinct states, 884,355 in the queue at 26939 s; no end: 2,409,966 distinct states, 872,669 in the queue at 26941 s | `be044c86` |
| [INFRA-57-normal](INFRA-57-normal.md) | `sim_deep.qnt`: `plan-workflow-tlc`, `plan-workflow-simulator-approved` | TLC: no end in 1800 s (461,857 states); simulator: no violation | TLC: no end in 1800 s (558,450 states); simulator: no violation | no end: 3,228,312 distinct states, 1,160,917 in the queue at 26950 s; no end: 3,872,695 distinct states, 1,739,649 in the queue at 26953 s; no end: 4,131,878 distinct states, 1,847,507 in the queue at 26951 s | `be044c86` |
| [INFRA-988-speed](INFRA-988-speed.md) | `sim_deep.qnt`: `plan-workflow-tlc`, `plan-workflow-simulator-approved` | TLC: no end in 1800 s (264,359 states); simulator: no violation | TLC: no end in 1800 s (168,869 states); simulator: no violation | no end: 2,907,668 distinct states, 1,865,104 in the queue at 26953 s; no end: 2,306,281 distinct states, 1,473,332 in the queue at 26917 s; no end: 2,291,158 distinct states, 1,465,110 in the queue at 26962 s | `be044c86` |

The later variant3 and variant4 normal-plan results are historical too.
Each checked all 21 properties at `55186869`, not the changed approved model:

| Plan | Text | Distinct states | TLC time | Build Job |
| --- | --- | --- | --- | --- |
| INFRA-4681 normal | `variant3` | 309,620 | 1,066 s | `infra6542-cq-infra4681n-variant3-4shmg` |
| INFRA-3193 normal | `variant3` | 462,727 | 551 s | `infra6542-cq-infra3193n-variant3-w2h84` |
| INFRA-3585 normal | `variant3` | 12,616,586 | 11,286 s | `infra6542-cq-infra3585n-variant3-xktww` |
| INFRA-4681 normal | `variant4` | 309,620 | 1,023 s | `infra6542-cq-infra4681n-variant4-rrrb9` |
| INFRA-3193 normal | `variant4` | 462,727 | 1,998 s | `infra6542-cq-infra3193n-variant4-fzkl7` |
| INFRA-3585 normal | `variant4` | 12,616,586 | 20,116 s | `infra6542-cq-infra3585n-variant4-9thj7` |

The INFRA-3585 logs are in dispatch://INFRA-6542/artifact/plan-workflow-3585-variants-55186869-tar-gz.

Other later standalone measurements of the original three texts are retained separately.
These checked the 16 hold properties at one failed report per step, under `chains+uncoded`, with other counts 0.
The INFRA-4681 and INFRA-3193 times include their transpiles:

| Plan | Text | Distinct states | Elapsed time | Measured commit |
| --- | --- | --- | --- | --- |
| INFRA-4681 normal | old `approved` | 242,396 | 926.0 s, or 788.9 s on the Job's first pod | `860f35d3` |
| INFRA-4681 normal | `variant` | 309,620 | 1,566.6 s | `860f35d3` |
| INFRA-4681 normal | `variant2` | 309,620 | 1,282.7 s | `860f35d3` |
| INFRA-3193 normal | old `approved` | 274,387 | 991.5 s | `d45f6437` |
| INFRA-3193 normal | `variant` | 462,727 | 2,958.9 s | `d45f6437` |
| INFRA-3193 normal | `variant2` | 462,727 | 3,463.5 s | `d45f6437` |
| INFRA-3585 normal | old `approved` | 903,040 | 885.7 s | `89909839` |
| INFRA-3585 normal | `variant` | 12,616,586 | 18,132.3 s | `89909839` |
| INFRA-3585 normal | `variant2` | 12,616,586 | 11,276.7 s | `89909839` |

Sources: dispatch://INFRA-6542/comment/a4d39c12-7619-430c-a0d9-7bde83eacfed,
dispatch://INFRA-6542/comment/bc8a996b-4852-4922-9815-33bb2e63e57c and
dispatch://INFRA-6542/comment/37c20a26-3fb4-4fb9-8a30-adbead06ea70.
Variant and variant2 have equal state counts on INFRA-4681 and INFRA-3193 for the same reason.
Each task has one implementation step before its attesters, so `v2-return-earlier` selects the same step.
`MERGE_REFUSALS = 0` and `CI_FAILS = 0` give `v2-retro-once` and `v2-ci-stop` no case.

## How the files are made

Run these from the repository's root. The document holds the private text, so it goes in a
temporary directory and never in the repository. `dispatch api` answers JSON, and `jq` takes the
document's Markdown out of it.

```sh
doc="$(mktemp -d)/plan-corpus.md"
dispatch api --path /api/v1/issues/INFRA-6542/artifacts/plan-corpus-md/versions/1 | jq -r .markdown > "$doc"
bun tests/models/plan-workflow/gen/plans.ts extract --check "$doc"  # writes nothing; exits 1 and names each plan file that differs
bun tests/models/plan-workflow/gen/plans.ts extract "$doc"          # writes corpus/*.md
bun tests/models/plan-workflow/gen/plans.ts write                   # writes corpus/*.qnt
bun test --preload @legion/test-fixtures/row-deadline --timeout 60000 tests/models/plan-workflow/gen
(
  for f in tests/models/plan-workflow/corpus/INFRA-*.qnt; do
    .github/scripts/quint-check.sh test "$f" --seed 0x6542 --samples 1 || exit "$?"
  done
)
```

`extract --check` prints, for each plan file that differs, its name and its first differing line,
and exits 0 only when each of the 14 plan files is what `extract` writes from the document.

Nobody edits a `.qnt` file of this directory by hand. `gen/plans.test.ts` writes every `.qnt` file
again into a temporary directory and fails at the first line that differs from the committed file.

The generator tests also fail if a checked README source row or Model-column count differs from the committed plan.
Each corpus shape test fails when `shape(p)` differs from its documented Model-column counts.
The loop stops at the first failed test and returns its nonzero status from a subshell.
It does not exit the enclosing shell.

## How the script reads a plan

The script reads the `:::plan_task{...}` lines of a plan file and their attributes `#id`, `parent`,
`needs`, `steps`, `attests`, `merges` and `owner`, and no other attribute (the corpus has one more,
`serves`). It reads no text of a block, which the plan files do not hold.

- Each task block is a task. Tasks are numbered 0, 1, 2, … in the order of the blocks, and steps
  in the order of the blocks and then of the steps in `steps`.
- A block with `owner` is a task with a sub-owner (`sub: true`). A block whose `parent` names it is
  a part of that task. A block whose `parent` names a block with no `owner` is an element, which the
  plan form has none of: the script refuses the plan. It also refuses a `parent`, `needs` or
  `attests` that names no block of the plan.
- `needs`, `attests` and `parent` hold references `dispatch://.../artifact/<doc>#b-<id>`; the
  script takes the block id after `#b-`. `attests` present sets `hasAttests`. `merges="true"` sets
  `merges`.
- `steps` holds positions, separated by spaces; `+` joins steps into one position, which they share
  (`pos`). A step is `role` or `role:key`. `implementer` is `Impl`, `tester` is `Tester`, `reviewer`
  is `Review`, and each other role (`planner`, `acceptance`, `architect`, …) is `Other`. A block with
  neither `steps` nor `owner` gets R5's default steps, `planner implementer tester+reviewer
  acceptance:owner` (no corpus plan has one).
- Agents: the issue's owner is agent 0. Each task with a sub-owner gets its own agent (1, 2, … in
  block order). A step with the key `owner` takes the owner of its task: 0 for a task at the top,
  its parent's sub-owner for a part. Each other key gets one agent, shared by every step with that
  key in the plan. A step with no key gets an agent of its own.
- The added part of R24 (`added` in `../plan_form.qnt`): for each task with a sub-owner that a step
  outside it attests, or that merges by itself, the script adds one part for each failure that the
  model allows (one): `added: true`, steps `implementer tester` with fresh agents, and needs every
  part of that task that is not added. The model brings it in when the sub-owner gets a return
  (`resetTarget` in `../workflow.qnt`). A comment in each value names its added parts. The plans
  with added parts: INFRA-1042 speed (`search`, `bar`, `model-table`, `answer`), INFRA-1702 speed
  (`render`), INFRA-3348 speed (`clock`), INFRA-479 normal (`l-cutover`, `a-cutover`) and INFRA-57
  normal (`r-server`, `s-twobuilds`).

## The model's counting rule

`shape(p)` in `../plan_form.qnt` counts each field as follows. The counted tasks `ts` are every
task whose lineage (the task, its parent, its parent's parent, …) holds no added part, so the added
parts never count. The counted steps `ss` are the steps of the counted tasks.

- **Tasks:** the counted tasks, `ts.size()`. A task with a sub-owner counts, and so does each part.
- **Parts:** the counted tasks that have a parent, `ts.filter(t => p.tasks.get(t).parent != -1).size()`.
- **Depth:** the largest lineage of a counted task, `lineage(p, t).size()`: 1 for a plan with tasks
  at the top only, 2 when a task at the top has parts, and one more for each level of parts below.
- **Steps:** the counted steps, `ss.size()`. Each step of a `+` group counts as one step. A
  sub-owner is not a step.
- **Shared keys:** the agents that do steps in more than one counted task,
  `agents.filter(a => ss.filter(s => p.steps.get(s).agent == a).map(s => p.steps.get(s).task).size() > 1).size()`.
  An agent is that of a key, or the issue's owner (`role:owner` at the top), or a sub-owner
  (`role:owner` in its parts), or the agent of one step with no key, which is in one task only. So
  `acceptance:owner` in two tasks at the top is one shared key, and a key that only one task uses is
  none.
- **Separate merges:** the counted tasks that merge by themselves, `mergesBy(p, t)`: a task with
  `merges="true"`, or a task at the top that no task needs.
- **Longest chain:** the most counted tasks on one path of needs, where a need counts only between
  two tasks with the same parent: two tasks at the top, or two parts of one task
  (`needsOf(p, t).intersect(ts).filter(j => p.tasks.get(j).parent == p.tasks.get(t).parent)`). A
  task with no need counts 1. A need on a task with a sub-owner is one link to that task, and the
  chain does not go on through its parts. In a plan with a cycle of needs, which the model refuses,
  it is the most tasks on a path that visits no task twice.

## Shapes

For each plan: each field by the rule above (Model), the count in the section's `### Shape` of the
document (Writer), and for each difference its cause. `rule`: the writer counted another way.
`plan`: the plan as written differs from the writer's count. No difference in the corpus has the
cause `plan`.

The table of the comment dispatch://INFRA-6542/comment/f0d54734-4d92-4735-be87-79cc5cde75c5, which
lists the writers' counts, differs from the sections in four cells: INFRA-1042 speed has 3 levels
there and 2 in its section, INFRA-988 speed 4 there and 3 in its section, and INFRA-1232 normal and
INFRA-3585 normal 0 separate merges there and 1 in their sections. For both INFRA-1042 plans,
INFRA-479 normal and INFRA-57 normal, its longest chain is the writer's count through the parts.
The Writer column below gives the sections.

### INFRA-1042-normal

| Field | Model | Writer | Cause |
| --- | --- | --- | --- |
| Tasks | 15 | 15 | |
| Parts | 10 | 10 | |
| Depth | 2 | 2 (two task levels) | |
| Steps | 35 | 35 | |
| Shared keys | 4 | 4 (`db`, `retriever`, `sql-review`, `palette`) | |
| Separate merges | 1 | 1 (`release`) | |
| Longest chain | 3 | 3 (`retrieval` → `bar` → `release`); 7 through the parts | rule: the 7 goes on through the parts of `retrieval` and `bar` (`index` → `ranking` → `queries` → `rows` → `send` → `prove-offers` → `release`); the model's chain stays among tasks with one parent |

### INFRA-1042-speed

| Field | Model | Writer | Cause |
| --- | --- | --- | --- |
| Tasks | 30 | 30 | |
| Parts | 22 | 22 | |
| Depth | 2 | 2 (the tasks at the top, and the parts) | |
| Steps | 39 | 39 | |
| Shared keys | 9 | 8 (`gw`, `srch`, `bar`, `score`, `ans`, `wr`, `sr`, `ux`) | rule: the model also counts agent 0, the issue's owner, which does `acceptance:owner` in `bar-search` and in `threshold`; the writer counted named keys only |
| Separate merges | 9 | 9 | |
| Longest chain | 3 | 7; 3 at the top (`bar` → `answer` → `threshold`) | rule: the 7 goes through the parts of `bar` and `answer` (`bar-open` → `bar-page-actions` → `bar-proof` → `answer-stream` → `answer-ops` → `answer-proof-ui` → `threshold`); the model's chain stays among tasks with one parent |

### INFRA-1232-normal

| Field | Model | Writer | Cause |
| --- | --- | --- | --- |
| Tasks | 3 | 3 | |
| Parts | 0 | 0 | |
| Depth | 1 | 1 (one task level) | |
| Steps | 5 | 5 | |
| Shared keys | 0 | 0 | |
| Separate merges | 1 | 1 (`root-verdict`) | |
| Longest chain | 2 | 2 | |

### INFRA-1702-speed

| Field | Model | Writer | Cause |
| --- | --- | --- | --- |
| Tasks | 21 | 21 | |
| Parts | 6 | 6 | |
| Depth | 2 | 2 (the top level, and the parts of `render`) | |
| Steps | 55 | 55 | |
| Shared keys | 5 | 3 (`sr`, `wt`, `rt`) | rule: the model also counts agent 0, the issue's owner (`acceptance:owner` on 5 tasks at the top), and the sub-owner of `render` (`acceptance:owner` on 4 of its parts); the writer names both "in addition" and leaves them out of its 3 |
| Separate merges | 16 | 15 (the tasks with `merges`) | rule: the model also counts `render`, a task at the top that no task needs; the writer leaves it out because each of its parts merges by itself first, so its merge holds nothing |
| Longest chain | 3 | 3 | |

### INFRA-1742-normal

| Field | Model | Writer | Cause |
| --- | --- | --- | --- |
| Tasks | 4 | 4 | |
| Parts | 0 | 0 | |
| Depth | 1 | 1 | |
| Steps | 9 | 9 | |
| Shared keys | 2 | 2 (`d`, `r`) | |
| Separate merges | 1 | 0 | rule: the model counts `accept`, a task at the top that no task needs; the writer counted tasks with `merges` only, and says the issue merges once, when `accept` is done |
| Longest chain | 3 | 3 | |

### INFRA-2043-speed

| Field | Model | Writer | Cause |
| --- | --- | --- | --- |
| Tasks | 6 | 6 | |
| Parts | 0 | 0 | |
| Depth | 1 | 1 (one task level) | |
| Steps | 9 | 9 | |
| Shared keys | 0 | 0 | |
| Separate merges | 2 | 2 (`controls`, `prove`) | |
| Longest chain | 3 | 3 | |

### INFRA-3193-normal

| Field | Model | Writer | Cause |
| --- | --- | --- | --- |
| Tasks | 5 | 5 | |
| Parts | 0 | 0 | |
| Depth | 1 | 1 | |
| Steps | 15 | 15 | |
| Shared keys | 5 | 5 (`core`, `lr`, `ops`, `or`, `owner`) | |
| Separate merges | 3 | 3 (`gate` and the two roll-out tasks) | |
| Longest chain | 4 | 4 | |

### INFRA-3348-speed

| Field | Model | Writer | Cause |
| --- | --- | --- | --- |
| Tasks | 16 | 16 | |
| Parts | 4 | 4 | |
| Depth | 2 | 2 (two task levels) | |
| Steps | 20 | 20 | |
| Shared keys | 3 | 3 (`tr`, `clk`, `lab`) | |
| Separate merges | 3 | 3 (`follow-check`, `texts-check`, `clock`) | |
| Longest chain | 4 | 4 (inside `clock`) | |

### INFRA-3585-normal

| Field | Model | Writer | Cause |
| --- | --- | --- | --- |
| Tasks | 4 | 4 | |
| Parts | 0 | 0 | |
| Depth | 1 | 1 (one task level) | |
| Steps | 6 | 6 | |
| Shared keys | 1 | 1 (`pg`) | |
| Separate merges | 1 | 1 (`prove-access`) | |
| Longest chain | 3 | 3 | |

### INFRA-4681-normal

| Field | Model | Writer | Cause |
| --- | --- | --- | --- |
| Tasks | 2 | 2 | |
| Parts | 0 | 0 | |
| Depth | 1 | 1 | |
| Steps | 8 | 8 | |
| Shared keys | 1 | 1 (`owner`) | |
| Separate merges | 2 | 2 | |
| Longest chain | 1 | 1 | |

### INFRA-4681-speed

| Field | Model | Writer | Cause |
| --- | --- | --- | --- |
| Tasks | 8 | 8 | |
| Parts | 0 | 0 | |
| Depth | 1 | 1 (one task level) | |
| Steps | 14 | 14 | |
| Shared keys | 0 | 0 | |
| Separate merges | 3 | 3 (`references`, `bot-row` and the release task) | |
| Longest chain | 3 | 3 | |

### INFRA-479-normal

| Field | Model | Writer | Cause |
| --- | --- | --- | --- |
| Tasks | 23 | 23 | |
| Parts | 8 | 8 | |
| Depth | 2 | 1 level of nesting | rule: the writer counts the levels below the top; with the top, 2 |
| Steps | 42 | 42 | |
| Shared keys | 7 | 6 (`lnames`, `rw`, `ld`, `env`, `ai`, `rai`), "plus `owner`" | rule: the model counts agent 0, the issue's owner, in the 7: it does the `architect:owner` steps of four tasks and the `acceptance:owner` steps of two; the writer lists it apart |
| Separate merges | 11 | 11 | |
| Longest chain | 7 | 7 at the top; 9 with the parts on that path | rule: the 9 goes on through the parts of `l-cutover` and `a-cutover`; the model's chain stays among tasks with one parent |

### INFRA-57-normal

| Field | Model | Writer | Cause |
| --- | --- | --- | --- |
| Tasks | 25 | 25 | |
| Parts | 20 | 20 | |
| Depth | 4 | 3 levels below the top | rule: the writer counts the levels below the top; with the top, 4 (`release` → `r-server` → `s-twobuilds` → `tb-*`) |
| Steps | 54 | 54 | |
| Shared keys | 5 | 5 (4 named keys and `owner`) | |
| Separate merges | 13 | 13 (12 with `merges`, and `e2e`) | |
| Longest chain | 4 | 9 | rule: the 9 goes through the parts of `s-twobuilds`, `r-server` and `release` (`s-rig` → `tb-server` → `tb-test` → `s-test` → `r-rollout` → `r-replicas` → `r-measured` → `arm` → `e2e`); the model's longest is inside `release`, `r-server` → `r-rollout` → `r-replicas` → `r-measured` |

### INFRA-988-speed

| Field | Model | Writer | Cause |
| --- | --- | --- | --- |
| Tasks | 45 | 45 | |
| Parts | 30 | 30 | |
| Depth | 3 | 3 (three task levels) | |
| Steps | 86 | 86 | |
| Shared keys | 1 | 1 (`rig`) | |
| Separate merges | 21 | 21 | |
| Longest chain | 9 | 9 | |

[v-ci-target]: dispatch://INFRA-8642/artifact/verification-md#b-v-ci-target@v2
[v-ci-target-production]: dispatch://INFRA-8642/artifact/verification-md#b-v-ci-target-production@v2
