# The plan workflow (root spec version 40)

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

## Run it

The fast check is `ci.yaml`'s job `model-plan-workflow`.
It calls `.github/workflows/ci-job-models.yaml` with four legs: `checks`, `approved`, `witnesses` and `gen`.
The first three run Quint, and `gen` runs the generators' tests and TypeScript check.
GitHub names each leg `model-plan-workflow / model-plan-workflow (<leg>)`.
The declarations in `.dispatch/spec/plan-workflow.yaml` use `test.job: model-plan-workflow / model-plan-workflow`,
without the leg.

Selection uses `BAZEL_UNIT: model-plan-workflow/model-plan-workflow` and these `BAZEL_TARGETS`:
`//tests/models:bun_test_plan_workflow_gen`, `//tests/models:typecheck_plan_workflow_gen` and
`//.github/ci/jobs:model-plan-workflow_steps`.
`tests/models/BUILD.bazel` gives the first two targets the model's files as data.
`.github/ci/jobs/BUILD.bazel` gives the steps target the scripts, actions and model files that the job reads.
The `changes` job's `model_plan_workflow` output selects the caller in `ci.yaml`.

Each checker step has id `check-<check id>`.
Its declaration's selector is `plan-workflow <check id>`.
For example, `check-plan-workflow-approved-hold` reports `plan-workflow-approved-hold`.
No other step's id begins `check-`.
The last reporting steps use `.github/scripts/model-outcomes.sh` with `--leg plan-workflow-<leg>`, then
`.github/actions/dispatch-results` with its `outcomes` output.
The script fails when a check step that ran has no declaration, or a declared check of the leg has no step.

Run the commands below from the repository root with Bun and the pinned Quint.
`.github/actions/install-model-tools/install.sh <tools dir>` prints the settings to export
(`tests/models/README.md`, "Run a model").
The `approved` and `witnesses` legs enable Java in `.github/actions/install-model-tools`.
The action installs the pinned JRE and Apalache in the runner, not a repository image.
After tool installation succeeds, each leg starts the fixture's shared Apalache server on port 8822.
Their expected-violation commands require this Java-enabled setup, only in CI or a build Job, never in a development pod.
For that setup, `.github/actions/install-model-tools/install.sh --java <tools dir>` prints the settings to export.
Each Quint step calls `.github/scripts/quint-check.sh`.
The script reads the `status` of Quint's `--out` JSON because exit 1 can mean either a violation or an error.
`hold` accepts only `ok`.
The job reports one grouped result and names all properties checked.
A successful conjunction certifies every listed property within that run's bounds.
A failed group keeps its counterexample trace but does not certify the other properties.
For `violate`, simulator status `violation` passes immediately.
If the simulator gives `ok`, `--tlc-fallback` checks the same invariant in TLC.
The fast fallback uses the fixture's 2G heap and one worker, and passes only on TLC exit 12.
A simulator error or any other TLC exit fails the check.
On a violation the script prints the trace and keeps it under `$RUNNER_TEMP/traces`.
The approved leg uploads that directory as `trace-plan-workflow-approved-<attempt>`, including the expected violation's trace when its check passes.
Fast simulator calls use seed `0x6542`, 2,000 samples and 30 steps.
Test calls use one sample.

```text
# leg gen: the generators' tests and their types
bun test --preload @legion/test-fixtures/row-deadline --timeout 60000 tests/models/plan-workflow/gen
bunx tsc --noEmit -p tests/models/plan-workflow
# the Quint legs: the rest in the model's directory
cd tests/models/plan-workflow
# leg checks: the typecheck of each main module; the tests: the plan form, the witnesses and the findings, the planted
# faults, the planted faults under the deeper run's reduction, and the shape of the corpus plan the fast check holds
../../../.github/scripts/quint-check.sh typecheck plan_workflow.qnt
../../../.github/scripts/quint-check.sh typecheck deep.qnt
../../../.github/scripts/quint-check.sh typecheck sim_deep.qnt
../../../.github/scripts/quint-check.sh test workflow_test.qnt --seed 0x6542 --samples 1
../../../.github/scripts/quint-check.sh test faults_test.qnt --seed 0x6542 --samples 1
../../../.github/scripts/quint-check.sh test faults_deep_test.qnt --seed 0x6542 --samples 1
../../../.github/scripts/quint-check.sh test corpus/INFRA-1232-normal.qnt --seed 0x6542 --samples 1
# leg approved: hold the other 23 properties, then break noLostWork alone
../../../.github/scripts/quint-check.sh hold plan_workflow.qnt --seed 0x6542 --samples 2000 --steps 30 \
  attestedDone noOwnPass oneStepPerAgent startOrder mergeOrder doneStays oneFixPerHead fixAlone \
  closeOnlyWhenDone restartable completionOnFixtures onlyAllowedStartsOnFixtures oneRetroPerMergeOnFixtures \
  attestedMergeOnFixtures measureDecreases versionEditable versionOwned versionReferences \
  attestedMerge onlyAllowedStarts oneRetroPerMerge completion noSilentStuck
../../../.github/scripts/quint-check.sh violate plan_workflow.qnt --seed 0x6542 --samples 2000 --steps 30 --tlc-fallback --heap 2G --workers 1 noLostWork
# leg witnesses: each witness's negation on the fast check's module, which must break (violation)
../../../.github/scripts/quint-check.sh violate plan_workflow.qnt --seed 0x6542 --samples 2000 --steps 30 --tlc-fallback --heap 2G --workers 1 'not(<witness>)'
```

The `gen` leg runs the test command through
`.github/scripts/bun_test_run.py plan-workflow-gen bun test --preload @legion/test-fixtures/row-deadline --timeout 60000 tests/models/plan-workflow/gen` to retain its reports.
The checker commands above are unchanged by that wrapper.
The command loads the shared deadline preload and sets one 60-second guard for each test.
The tests use the shared temporary-directory and wait fixtures, without private per-row timeouts.

The non-witness fast check ids are:

| Leg | Check ids |
| --- | --- |
| `checks` | `plan-workflow-checks-typecheck-plan-workflow`, `plan-workflow-checks-typecheck-deep`, `plan-workflow-checks-typecheck-sim-deep`, `plan-workflow-checks-test-workflow`, `plan-workflow-checks-test-faults`, `plan-workflow-checks-test-faults-deep`, `plan-workflow-checks-test-corpus-infra1232-normal` |
| `approved` | `plan-workflow-approved-hold`, `plan-workflow-approved-no-lost-work` |
| `gen` | `plan-workflow-gen-test`, `plan-workflow-gen-typecheck` |

Each witness has its own `plan-workflow-witnesses-<name>` id, with the camel-case witness split by hyphens.
For example, `didFixNoCommit` reports `plan-workflow-witnesses-did-fix-no-commit`.
The witness table below lists all 24 source names.


The current fast limits are provisional: `checks` 6 minutes, `approved` 10, `witnesses` 10 and `gen` 5.
The approved leg now has the same provisional limit as the other Java-enabled leg, not a measured new budget.
Final-head measurements must establish the checker times and the five-minute fast-check bound.
The fast job has 35 concrete checker steps and 35 declarations: 7 checks, 2 approved-text checks, 24 witnesses and 2 generator checks.
All 24 properties remain checked: the hold checks 23, and the separate expected violation checks `noLostWork`.
These configured expectations are not exhaustive results or claims that every witness was reached at the final head.

`gen/`'s tests compare committed generated files with their writers.
`gen/texts.ts` now writes only `family_1232_approved.qnt` and the three `corpus_INFRA_<n>_normal_approved.qnt` modules.
The fast, exhaustive and simulator modules are `plan_workflow.qnt`, `deep.qnt` and `sim_deep.qnt` themselves.
The writers' commands are:

```text
bun tests/models/plan-workflow/gen/plans.ts write
bun tests/models/plan-workflow/gen/families.ts write <family>
bun tests/models/plan-workflow/gen/texts.ts write
```

`gen/deadends.ts` (the witness of R1 and R2, "Reductions") runs TLC, which needs Java, so it runs only in CI or in a
build Job, never in a development pod, with `MODELS_JAVA=1` and the settings that `install.sh --java <tools dir>`
prints; it refuses to run without them, naming each one missing:

```text
MODELS_JAVA=1 bun tests/models/plan-workflow/gen/deadends.ts [--budget SECONDS]
```

### The deep run's parts

The model has 21 approved-only parts in `formal-models-deep` of `.github/workflows/ci-job-models.yaml`.
`ci.yaml` calls that job on the daily schedule and on a deep dispatch.
No merge waits for it.
GitHub names a part `formal-models-deep / formal-models-deep (<part>)`.
Its declaration uses `test.job: formal-models-deep / formal-models-deep`.
The parts are:

- **setups**, `plan-workflow-setups-approved`: three TLC checks.
  The first holds the other 23 properties in `deep.qnt`.
  The second breaks `noLostWork` alone in that module.
  The third holds all 24 on INFRA-1232 normal alone at the family's bounds in `family_1232_approved.qnt`.

- **shard**, `plan-workflow-shard-approved-0` through `plan-workflow-shard-approved-15`: one TLC run per shard of
  `ci_shape_1232`.
  Each leg writes its shard before the run.

- **corpus**, `plan-workflow-corpus-INFRA-4681-normal-approved`, `plan-workflow-corpus-INFRA-3193-normal-approved` and
  `plan-workflow-corpus-INFRA-3585-normal-approved`: one TLC run per normal plan alone.

- **simulator**, `plan-workflow-simulator-approved`: two checks of `sim_deep.qnt`, seed `0x6542`, 2,000 samples and 60 steps.
  The first holds the other 23 properties.
  The second breaks `noLostWork` alone, with TLC fallback if sampling finds no counterexample.

The workflow's `HOLDS` contains the 18 historically `hold` properties other than `noLostWork`.
`DEEP_KEEPS` and `SIM_KEEPS` each add the five historically `violate` properties, for a 23-property hold.
`FAMILY_KEEPS` and `CORPUS_KEEPS` also add `noLostWork`, for a 24-property hold in those version-free scopes.
Shards still declare all 24 through `SHARD_HOLDS`, `VERSION_HOLDS` and `SHARD_KEEPS` from `gen/families.ts`.
The generator's historical catalogues and exports do not change to match the jobs' per-run classification.
The version-enabled `version-slot` fixture reaches the known loss in the fast, deep setups and simulator modules.
Their standalone checks retain that expected violation's trace without exempting removed tasks or changing the unconditional Work property.
See "Lost work after a version removes a stopped task" for the plan, fixed-action evidence and pending cancellation decision.
The new whole-module exhaustive and sampled results, timings and limits remain unmeasured.
Every plan-workflow part now has a provisional limit of 360 minutes, including the simulator part with its TLC fallback.
No family expected-violation step is configured.
A new family break requires its own plan and trace at that part's bounds.
The historical results below do not establish that the final approved model holds the other properties.

The part-reading step sets `KIND`, `TEXT`, `SHARD` and `PLAN`, plus `OUTCOMES_MODEL`, `OUTCOMES_LEG` and
`OUTCOMES_SUFFIX` for reporting.
It leaves `KIND` empty after a tool-install failure, so checker steps skip.
The outcomes script appends `-approved`, `-approved-shard<n>` or `-infra<n>-normal-approved` to the step's check id.
These are the current result ids:

| Part | Check ids |
| --- | --- |
| `plan-workflow-setups-approved` | `plan-workflow-setups-deep-hold-approved`, `plan-workflow-setups-deep-no-lost-work-approved`, `plan-workflow-setups-family-hold-approved` |
| `plan-workflow-shard-approved-<n>`, n from 0 to 15 | `plan-workflow-shard-approved-shard<n>` |
| `plan-workflow-corpus-INFRA-4681-normal-approved` | `plan-workflow-corpus-infra4681-normal-approved` |
| `plan-workflow-corpus-INFRA-3193-normal-approved` | `plan-workflow-corpus-infra3193-normal-approved` |
| `plan-workflow-corpus-INFRA-3585-normal-approved` | `plan-workflow-corpus-infra3585-normal-approved` |
| `plan-workflow-simulator-approved` | `plan-workflow-simulator-hold-approved`, `plan-workflow-simulator-no-lost-work-approved` |

The 21 deep parts have 24 concrete checker steps and 24 declarations: 3 setups checks, 16 shards, 3 corpus checks and 2 simulator checks.
Together with the fast job, the model has 59 checks, each declared exactly once.

Each TLC step is one call of the `tlc` kind of `.github/scripts/quint-check.sh`, TLC's own command: it transpiles the
main module once (`quint compile --target=tlaplus --main <module> --invariant true`) through the pinned Apalache server
that the leg's step "Start the pinned Apalache server" starts before the TLC steps, writes a wrapper and its `.cfg` with
one `INVARIANT` line for each property, so that TLC names the property that broke, and runs Apalache's TLC with
`-deadlock` and `-dumpTrace json <trace file>`, with a heap of 12G and 4 workers. It passes only on TLC's exit status 0
for `hold` and 12 (an invariant broken) for `violation`; any other status fails, and the script names it. On a violation
the trace is in the log and in the trace file that the command names under `$RUNNER_TEMP/traces`; a simulator step
keeps its trace in that directory too, by module, property and seed (the script's header).
Every plan-workflow part installs Java and Apalache and starts the shared server, including the simulator part for its fallback.
That fallback uses the same 12G heap and 4 workers as the direct TLC calls.
The leg's last upload keeps the directory as `trace-<part>-<attempt>`, including an expected violation's trace when its check passes.
The `tlc` kind and TLC fallback need the settings that `install.sh --java <tools dir>` prints, only in CI or a build Job.
In a development pod, which holds no JDK, they refuse with exit 2.
These are the parts' commands, from the model's directory:

```text
# The variables below name the same property lists as the workflow.
HOLDS='attestedDone noOwnPass oneStepPerAgent startOrder mergeOrder doneStays oneFixPerHead fixAlone closeOnlyWhenDone restartable completionOnFixtures onlyAllowedStartsOnFixtures oneRetroPerMergeOnFixtures attestedMergeOnFixtures measureDecreases versionEditable versionOwned versionReferences'
DEEP_KEEPS='attestedMerge onlyAllowedStarts oneRetroPerMerge completion noSilentStuck'
FAMILY_KEEPS='noLostWork attestedMerge onlyAllowedStarts oneRetroPerMerge completion noSilentStuck'
CORPUS_KEEPS='noLostWork attestedMerge onlyAllowedStarts oneRetroPerMerge completion noSilentStuck'
SIM_KEEPS='attestedMerge onlyAllowedStarts oneRetroPerMerge completion noSilentStuck'
# part setups
../../../.github/scripts/quint-check.sh tlc hold deep.qnt "$RUNNER_TEMP/traces/deep-hold-approved.json" $HOLDS $DEEP_KEEPS
../../../.github/scripts/quint-check.sh tlc violation deep.qnt "$RUNNER_TEMP/traces/deep-violate-noLostWork-approved.json" noLostWork
../../../.github/scripts/quint-check.sh tlc hold family_1232_approved.qnt \
  "$RUNNER_TEMP/traces/family-hold-approved.json" $HOLDS $FAMILY_KEEPS
# part shard: SHARD is a number from 0 to 15
bun gen/families.ts shards ci_shape_1232 16 "$SHARD"
module=shards/approved_$SHARD.qnt
mapfile -t properties < <(sed -n 's/^  val \([A-Za-z]*\) = wf::.*/\1/p' "$module")
../../../.github/scripts/quint-check.sh tlc hold "$module" "$RUNNER_TEMP/traces/shard-approved-$SHARD.json" \
  "${properties[@]}"
# part corpus: PLAN is INFRA-4681-normal, INFRA-3193-normal or INFRA-3585-normal
../../../.github/scripts/quint-check.sh tlc hold "corpus_${PLAN//-/_}_approved.qnt" \
  "$RUNNER_TEMP/traces/corpus-$PLAN-approved.json" $HOLDS $CORPUS_KEEPS
# part simulator
../../../.github/scripts/quint-check.sh hold sim_deep.qnt --seed 0x6542 --samples 2000 --steps 60 $HOLDS $SIM_KEEPS
../../../.github/scripts/quint-check.sh violate sim_deep.qnt --seed 0x6542 --samples 2000 --steps 60 --tlc-fallback noLostWork
```


The family-plan command remains available for controls and investigation, although CI configures no expected family break:

```text
bun gen/families.ts plan ci_shape_1232 16 p6031 approved
```

It writes `shards/plans_15.qnt` and `shards/p6031_approved.qnt`, at the family's bounds and reduction.
The module declares all 24 properties.
Before writing, `writeFamilyPlan` checks the plan against `gen/plan-shapes.json` through `checkPlanShape`.
The guard compares every task's parent, sub-owner, needs, merges, attestation targets and added-part status.
It also compares every step's task, role, agent and position.
A changed shape fails with the plan id, the first difference and both shapes.
Missing shapes and texts other than `approved` are refused.
The committed shapes of `p662`, `p6406` and `p6031` came from `7fbb5e3a`.
`gen/families.test.ts` checks the outputs and a changed-shape control.

### The modules of R4's two runs

| R4's run | Module | Its setups |
| --- | --- | --- |
| the fast check, the only model check a merge waits for | `plan_workflow.qnt`, module `plan_workflow` | `approved` only, `FIXTURES` and `WITNESSES` from `examples.qnt`, and INFRA-1232 normal with one failed report per step and other counts 0. Plans use `REDUCE_ALL`. Each setup keeps its own bounds and reduction. `WEIGHTS` changes the simulator's draw, not TLC's initial states. |
| the deeper run, exhaustive | `deep.qnt`, `family_1232_approved.qnt`, `shards/approved_<n>.qnt` and the three `corpus_INFRA_<n>_normal_approved.qnt` modules | `approved` only. `deep.qnt` uses the fast setups and INFRA-1232 normal with one refused merge per task and one defect. Plans use `REDUCE_CHAINS_UNCODED`. Family and corpus modules use one failed report per step and other counts 0, no setup and no witness flag (`shardMainImports`). |
| the deeper run, simulator | `sim_deep.qnt`, module `sim_deep` | `approved` only, every example plan, all fourteen corpus plans and twenty sampled plans from `plans/sim12.qnt`. Each sampled plan has at least twelve step-bearing tasks, plus sub-owner and added tasks, with three levels of sub-owners. The generator draws twelve base step-bearing tasks and 24 base steps, then adds three to six sub-owner tasks and any reserved repair parts with their steps. Plans use every interleaving and each bound 1. Setups keep their own bounds and reduction, with scope `all`. |

## Files

| File | What it holds |
| --- | --- |
| `plan_form.qnt` | The plan's types, everything derived from a plan, the refusals of root R14, and the shape count. |
| `workflow.qnt` | The state machine: constants, state, actions, rules (`RULES`), monitors, properties and witnesses. No instance. |
| `examples.qnt` | Hand-written plans, `returnsTogether` (`p6031`), the replay-return regressions `replayForward` and `replayForwardImpl` (`p7056`, `p6621`), the `version*` proposal plans, and the approved-text `FIXTURES` and `WITNESSES`. |
| `plan_workflow.qnt`, `deep.qnt`, `sim_deep.qnt` | The three main modules, each alone in its file (`quint verify` writes every module of its file into one string). |
| `family_1232_approved.qnt` | INFRA-1232 normal alone at the family's bounds. Generated by `gen/texts.ts`. |
| `corpus_INFRA_4681_normal_approved.qnt`, `corpus_INFRA_3193_normal_approved.qnt`, `corpus_INFRA_3585_normal_approved.qnt` | The three corpus parts, each plan alone at the family's bounds. Generated by `gen/texts.ts`. |
| `faults_deep_test.qnt` | Fixed-action fault tests under `REDUCE_CHAINS_UNCODED`. The `deep_fault.act` helper requires every action to appear in `enabledWork`. |
| `workflow_test.qnt`, `faults_test.qnt` | Plan-form, witness, approved-rule and fault tests. Historical findings 1 to 7 use `v37`. Semantic controls in `workflow_test.qnt` inspect behavior without claiming an R2 violation. |
| `corpus/` | The corpus of real plans, with its own README. |
| `plans/` | Generated plan families (`gen/families.ts`). |
| `shards/` | Generated at run time, not committed. `gen/families.ts shards <family> <count> <shard>` writes `plans_<shard>.qnt` and `approved_<shard>.qnt`. `gen/families.ts plan <family> <count> <plan> approved` writes a shape-checked plan module. Each module declares the properties its checker names. A shard of `ci_shape_1232` in 16 was about 888 KB of Quint, 14 MB for all 16 (dispatch://INFRA-6542/comment/5f011539-c026-4488-af3a-373acabd7163). |
| `gen/` | The scripts that write every generated file, and their tests (`bun test`). |
| `gen/plan-shapes.json` | The committed shape of each plan of a family that `gen/families.ts plan` writes (`p662`, `p6406` and `p6031` of `ci_shape_1232`), by family and plan id: the plan's value in Quint but its name, written once from the generator's output at `7fbb5e3a`. The command fails where the plan that an id names differs from it (see "The deep run's parts"). |
| `gen/faults.ts` | The catalog of the planted faults, which `gen/faults.test.ts` holds to `workflow.qnt` and to the fixed-action tests (see "Rules and planted faults"). |
| `gen/texts.ts` | The writer of the four generated approved family/corpus modules, checked by `gen/texts.test.ts`. |
| `gen/deadends.ts` | The witness of the reductions R1 and R2: the states where no work can happen, counted with and without them (TLC, with `MODELS_JAVA=1`, in CI or in a build Job). |
| `gen/testdata/` | Recorded output of TLC that the tests of `gen/deadends.ts` read. |

## The plan form

A plan (`Plan` in `plan_form.qnt`) is a map of tasks and a map of steps. A task has its parent (a sub-owner task, or none
at the top), whether it names a sub-owner in place of steps, its needs, `merges`, `attests`, and whether it is a part that
its sub-owner adds only after a return. A step has its task, its position (steps at one position run together on one
head, root R25), its role's type (implementation, testing, review, or other: planner, acceptance, design and every
other type) and its agent: steps with one key share an agent, an unkeyed step has its own, and the key `owner` is the
issue's owner for a task at the top and the sub-owner for a part (root R6). A plan from the corpus or a family is written
by a script; nobody writes one by hand.

## State and actions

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

## The approved text

`plan_form.isV40` and `workflow.v40` identify `approved` as root spec version 40.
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

### Verdicts and shared rework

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

### The told owner's failed-check actions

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

### Later versions and wait-cycle refusals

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

`workflow_test.qnt` checks each case:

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
The two step-change fault tests are in `workflow_test.qnt`, under `REDUCE_CHAINS_UNCODED`.

### Lost work after a version removes a stopped task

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



## Properties

Each property states a paragraph of the issue spec's R2. A transition monitor (`broken` in `workflow.qnt`) reads the
state before and after each action and records the name of each property the action breaks; the monitors are written
from R2's words, not from the guards, so that a planted fault that removes a guard is still seen. `completion`,
`noSilentStuck` and `restartable` read the current state.
The Kind column retains the historical `hold` and `violate (finding)` classification used by the generators.
It is not the CI classification for every scope.
The fast, deep setups and simulator hold the other 23 properties and check `noLostWork` alone as an expected violation.
Version-free family, corpus and shard runs hold all 24 properties, the table's 21 and the three version properties below.
The approved-text finding and its fixed-action trace are in "Lost work after a version removes a stopped task".
New whole-module exhaustive results remain unmeasured here.


| R2 paragraph | Property | What it says | Kind |
| --- | --- | --- | --- |
| Attestation | `attestedDone` | No implementation task becomes done unless each step that attests it has a current pass (its read holds the task's head), one of them by an agent that made none of its implementation commits. | hold |
| Attestation | `attestedMerge` | Every implementation task whose work a merge puts on main has such passes at that moment. | violate (finding) |
| Attestation | `attestedMergeOnFixtures` | `attestedMerge` on the fixture setups that name it (the twins, below). | hold |
| Attestation | `noOwnPass` | No agent records a pass on behaviour it wrote (an implementation commit of the judged change). | hold |
| Agents | `oneStepPerAgent` | One agent does one step at a time, a fix included. | hold |
| Agents | `onlyAllowedStarts` | A step becomes ready only when its task's needs and its earlier steps allow it. | violate (finding) |
| Agents | `onlyAllowedStartsOnFixtures` | `onlyAllowedStarts` on the fixture setups that name it. | hold |
| Order | `startOrder` | A task starts only when what it needs allows it. | hold |
| Order | `mergeOrder` | A task merges only if it merges by itself, after each task it needs is done, and its merge adds to main exactly its own work not on main. | hold |
| Order | `doneStays` | A done task never leaves done. | hold |
| Work | `noLostWork` | At the close, each implementation commit is on main, or a later commit of the same step is, including steps removed by a later version. | hold |
| Fixes | `oneFixPerHead` | At most one fix for each check at each head. | hold |
| Fixes | `fixAlone` | While a fix runs, no other step pushes to its task. | hold |
| Retro and close | `oneRetroPerMerge` | Each merge has exactly one retro. | violate (finding) |
| Retro and close | `oneRetroPerMergeOnFixtures` | `oneRetroPerMerge` on the fixture setups that name it. | hold |
| Retro and close | `closeOnlyWhenDone` | The issue closes only when every task is done, CI passed at each task's head and no defect waits. | hold |
| Completion | `completion` | In every state some action can happen, the issue is closed, or a present task is stopped with its owner told (`stoppedAndTold`). | violate (finding) |
| Completion | `completionOnFixtures` | `completion` on the fixture setups that name it. | hold |
| Completion | `noSilentStuck` | In every state the issue is closed, or some action can happen, or someone was told. | violate (finding) |
| Completion | `restartable` | While the issue is open and the owner has a later version left, the owner's restart of each stopped task is among the moves the model offers (`otherMoves`), before the reduction picks the moves that `step` may take now. | hold |
| Completion | `measureDecreases` | Every step makes the completion measure smaller, so every run is finite: no cycle, and no step that changes nothing. | hold |
| Refusals | the refusal faults | The catalog distinguishes property-breaking refusals from refusals subsumed by other rules. Accepted plans are checked against the configured properties. | — |

The four fixture twins read their properties only on setups that name them in `Setup.twins` (`onFixtures`).
The approved `done-target-restart` fixture names `attestedMerge`.
`retro-refused` names `oneRetroPerMerge`, and `stopped-ci-fail` names `completion`.
`returns-together` names `onlyAllowedStarts` and `completion`.
`add-cycle`, `version-cycle` and `version-add-cycle` name `completion`.
These tests exercise the approved rules, not another run of the historical texts.

`measureDecreases` checks `measure` in `workflow.qnt`, a list of naturals compared lexicographically.
It counts remaining versions, stops, refused merges, defects, CI failures and failed reports before the work they can create.
It also counts unhandled failed checks and fixes, repairs, rechecks, missing commits, stale passes, task steps and notices.
Owner actions `rerunCi` and `returnByOwner` lower the unhandled-failure count.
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

### Version properties

Three more properties observe accepted later versions (R14, R16).
They state no paragraph of R2, so the table above leaves them out, and `gen/families.ts` lists them in `VERSION_HOLDS` beside `SHARD_HOLDS`.
Each is a transition monitor in `broken` that reads only a `proposeVersion` step that changes the accepted version (`acceptedVersion`).
It compares the accepted plans and presence before and after that step, and does not call `versionRefusals`.
A refusal keeps the accepted version, so it breaks none of them.

| Property | What it checks on an accepted version | Planted fault | Witness |
| --- | --- | --- | --- |
| `versionEditable` | Each task that the version changes or removes (`deliveredEdits`) was waiting or stopped before the step. | `version-task-editable` | `didVersion` |
| `versionOwned` | Each task that the version changes or removes has the proposing owner in the earlier plan. Each task that the version adds or makes present has that owner in `slots[0]`. | `version-task-owner` | `didVersion` |
| `versionReferences` | The new accepted plan names no absent task as a need, an attestation target or a parent, and each parent is a sub-owner (`referencesPresent`). Each present task's parent is present (`parentsPresent`). | `version-references` | `didVersion` |

`didVersion` holds once the model accepts a nonempty change of a task definition or of presence, an added reserved task included (`versionChanged`).
An unchanged-plan restart, a refusal and a version that changes nothing do not set it.
`versionChanged` changes only where `WITNESS_FLAGS` is true.
In `workflow.qnt`, `didVersion` reads the flag, but guards and the completion measure do not.
`didVersionTest` reaches `didVersion` and checks that all three properties hold after the accepted addition.
"Later versions and wait-cycle refusals" names the tests of each planted fault.

## Witnesses

Each witness is a predicate on the state.
The witness command checks its negation as an invariant, first in the simulator and then in TLC if the simulator finds no trace.
The check passes only when that invariant breaks, so no property holds only because its case never happens.

| Witness | The case it reaches | For the properties |
| --- | --- | --- |
| `didMerge` | a task merged | `mergeOrder`, `attestedMerge` |
| `didRetro` | a merger and its retro started | `oneRetroPerMerge` |
| `didMergeRefused` | GitHub refused a merge and the task returned | `oneRetroPerMerge`, `doneStays` |
| `didClose` | the issue closed | `closeOnlyWhenDone`, `noLostWork`, `completion`, `attestedDone` |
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
| `didNextChange` | the next change took a waiting defect | `closeOnlyWhenDone` |
| `didLateDefect` | a done task's later failure became a defect (`doReportFailure`) | `doneStays` |

## Rules and planted faults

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

| Rule | Root | What it keeps | Fault breaks |
| --- | --- | --- | --- |
| `start-needs` | R7 | A task starts only when what it needs passed its last step, and after a needed task's own merge unless it attests it. | `startOrder` |
| `part-parent` | R10 | A part starts only while its sub-owner's task runs. | `startOrder` |
| `part-added` | R10, R24 | A part that its sub-owner adds starts only once added. | `startOrder` |
| `agent-free` | R6 | A step, or a fix, starts only when its agent does no other step. | `oneStepPerAgent` |
| `fix-step-order` | R7a | A later implementation step waits while a fix runs or waits. | `onlyAllowedStartsOnFixtures` |
| `fix-only-push` | R7a | No other step pushes to a task's branch while its fix runs. | `fixAlone` |
| `own-pass` | R26 | An agent passes no behavior it wrote. | none: substitution and keyed-attester refusal subsume it |
| `return-destination` | R7, R24 | A failure returns to the step it names, or the first implementation step before it, or an attester's target's last implementation step. | `onlyAllowedStartsOnFixtures` |
| `group-reported` | R25 | A group settles once, after every step of it reported. | `onlyAllowedStartsOnFixtures` |
| `default-common-head` | R25 | The default steps' acceptance starts only when the tester and the reviewer passed one head. | `onlyAllowedStartsOnFixtures` |
| `preserve-done` | R7 | A done task does not return, and no stop reaches it. | `doneStays` |
| `rejoin-repaired` | R24 | An attesting task rereads returned work only after its repair. | none: `v-confirm-stale` repeats a premature read |
| `take-offer` | R24 | An agent takes only a head Legion told it, in a started task. | `measureDecreases` |
| `last-at-head` | R7 | A task is done only when its last step passed at its head. | none (see below) |
| `all-attesters` | R7, R24, R26 | A task is done only when each step that attests it passed at a head that holds its head, by an agent with no commit of it. | `attestedDone` |
| `no-open-fix` | R7a | A task is done only when no fix runs or waits. | `doneStays` |
| `current-ci` | R7, R7a | A task is done only when CI passed at its head. | `completionOnFixtures` |
| `separate-merge` | R12 | A task that merges by itself goes through the merger. | `mergeOrder` |
| `merge-needs` | R12 | A task merges only after each task it needs is done. | `mergeOrder` |
| `merge-retro` | R13 | The merger and the retro start together. | `oneRetroPerMergeOnFixtures` |
| `parts-done` | R10 | A sub-owner reports only once its parts are done. | `completionOnFixtures` |
| `fix-eligible` | R7a | A fix starts only when the task runs past its first implementation step, or its last step passed, and no implementation step runs or waits. | `onlyAllowedStartsOnFixtures` |
| `fix-once` | R7a | At most one fix for each check at each head. | `oneFixPerHead` |
| `fix-drained` | R7a | After a fix, Legion acts only once no other step of the task runs. | `onlyAllowedStartsOnFixtures` |
| `ci-notice-once` | R7a | The owner is told once for each check and head when no fix starts. | none |
| `restart-stopped` | R16 | A later version restarts only a stopped task. | `doneStays` |
| `defect-after-last` | R22, R23 | A role reports a defect only after the last step passed. | none |
| `next-change-done` | R22 | The next change starts only when every task is done. | none |
| `close-done` | R22 | The issue closes only when every task is done. | `closeOnlyWhenDone` |
| `close-ci` | R22 | The issue closes only when CI passed at each task's head. | none |
| `close-no-defect` | R22 | The issue closes only when no defect waits. | `closeOnlyWhenDone` |
| `v-confirm-stale` | R7, R13, R24, F-A | A stale pass runs again at a head that holds the write. | `completionOnFixtures` |
| `v-cleanup-readonly` | R24, R26, F-A | A cleanup-only replay pushes nothing. | none: no property limits cleanup commits |
| `v-substitute` | R6, R24, R26 | A fresh agent takes an attesting step whose agent wrote behavior in the judged change. | `completionOnFixtures` |
| `v-late-defect` | R7, R22, F-C | A done target's later failure is a defect, not a return. | `completionOnFixtures` |
| `v-serialize-joined` | R6, R14, F-E | Joined same-key steps run in turn. | `oneStepPerAgent` |
| `v-notify-head` | R24, F-A | Legion tells every newly attested head. | `completionOnFixtures` |
| `v-adopt-head` | R24, F-A | A consumer holds each attested input head before it finishes. | `attestedMergeOnFixtures` |
| `v-targets-done` | R7, R24 | An external attester's task finishes only after its targets are done. | `completionOnFixtures` |
| `v2-retro-once` | R13, finding 2 | A task has one retro. After a refused merge, the merger restarts alone. | `oneRetroPerMergeOnFixtures` |
| `v2-ci-stop` | R7a, finding 6 | An unhandled failed check stops a task with no implementation step before its merge. | none: the told owner's rerun also ends the wait |
| `v3-return-together` | R7, R24, finding 8 | Returns in one settle choose the earliest destination and reset its later steps. | `onlyAllowedStartsOnFixtures` |
| `v4-return-ends-replay` | R7, R24, finding 9 | A return ends open replays and retains their stale passes for later replay. | `completionOnFixtures` |
| `fail-records-verdicts` | R7, R24 | A failed report records failures and passes on all its live targets. | `completion` |
| `return-shares-rework` | R7a, R24 | Own-group returns and fixes mark unfinished rework that later returns share. | `onlyAllowedStarts` |
| `rerun-failure-goes-on` | R7, R24 | A failed replay with no earlier implementer advances with its report. | none: the post-failure destination property is missing |
| `merger-at-attested` | R7, R13 | Current last-step and attester passes start the merger and retro before finish checks. | none: no property checks their start time |
| `replay-ended-notice` | R24 | Legion tells the replayed agent that its run ended and why. | none: notice-content coverage is missing |
| `return-waits-fix` | R7, R7a | A return waits for the open fix's end and shares any fix return. | none: fix-preservation coverage is missing |
| `add-wait-cycle` | R10, R14 | A cyclic added part is refused, existing tasks remain, and the returned task stops with notice. | `completionOnFixtures` |
| `version-wait-cycle` | R14, R16 | A cyclic proposed version is refused at delivery, retaining accepted runtime and notifying its owner. | `completionOnFixtures` |
| `version-add-wait-cycle` | R14, R16 | A later version that activates an additional reserved task is refused when the candidate's whole current graph has a wait cycle. | `completionOnFixtures` |
| `version-task-editable` | R16 | A version changes or removes only waiting or stopped tasks, never running or done tasks. | `versionEditable` |
| `version-task-owner` | R16 | A version changes or removes only tasks written by its proposing owner, and only a sub-owner adds its parts. | `versionOwned` |
| `version-references` | R14, R16 | A version retains each task that a surviving task names in parent, needs or attests, including the parent of each present part, rather than silently trimming references to a removed task. | `versionReferences` |
| `refuse-cycle` | R14 | A cycle of needs is refused. | none: `refuse-wait-cycle` subsumes it |
| `refuse-needs-part` | R14 | A task that needs a part of another task is refused. | `completionOnFixtures` |
| `refuse-steps-and-owner` | R14 | A task with both steps and a sub-owner is refused. | `completionOnFixtures` |
| `refuse-unattested` | R14, R24 | An implementation task that no step attests is refused. | `attestedDone` |
| `refuse-attester-keyed` | R14, R24, R26 | Any attester keyed to an implementation step of its target is refused. | none: `v-substitute` supplies an independent agent |
| `refuse-merge-wait` | R12, R14 | An attester cannot need a task waiting for its target's separate merge. | none: `refuse-wait-cycle` subsumes it |
| `refuse-wait-cycle` | R14, F-D | Initial tasks cannot contain cyclic waits among starts, reports, last passes, finishes and merges. | `completionOnFixtures` |
| `action-subReport` | R10 | (the witness check's control) The sub-owner's report happens. | `completionOnFixtures`; `didSubReport` unreachable |
| `action-restart` | R16 | (the control of `restartable`) A later version restarts a stopped task. | `restartable` |
| `action-owner-ci` | R7a, issue R1/R2 | After an unhandled failed-check notice, the told owner reruns the job or returns to an implementation step already reached. | `completionOnFixtures` |

### Faults that break no property

R3 requires a reason for every catalog entry with `why` instead of `breaks`.
A missing property is different from a rule subsumed by another rule.
The reasons below describe the current catalog, not an exhaustive search of all dropped-rule models.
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

## Reductions

- **Legion before the next act (`REDUCE`, `REDUCE_OUTSIDE`).** Legion is one state machine. It applies its rules at
  each event and each time a step starts or ends (root spec, "A fix beside a step"). With `REDUCE`, `step` fires one of
  Legion's enabled moves outside `REDUCE_OUTSIDE` while any is enabled, and every other enabled move only when none is:
  an act of an agent, the environment or the owner, and a move of Legion in `REDUCE_OUTSIDE`; every choice among the
  moves offered stays. It leaves out an agent's report, a CI result, GitHub's answer or an owner's stop that lands
  between two of Legion's reactions to one event. `plan_form.qnt` names the two scopes by the moves they leave out, so
  that a new move of Legion runs to quiescence in both until a decision moves it out:
  - `all` (`REDUCE_ALL`, the empty set): every move of Legion runs to quiescence, `startTask`, `acquire`, `settle`,
    `rejoin`, `tellAttested`, `confirm`, `lastDone`, `startFix`, `runFix`, `afterFix`, `ciNotice`, `nextChange` and
    `close`. The fast check (`plan_workflow`) checks this reading; `workflow_test.qnt` and `faults_test.qnt` bind it
    in most of their instances, and `chains+uncoded` in the rest.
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
  Each module that looks for a witness binds it true (`plan_workflow`, `deep`, `sim_deep`, `fault_basis` and the instances of `workflow_test.qnt`).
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

## Bounds

A run has the `Bounds` of `plan_form.qnt`: `k` failures per step, `ciFails` per named task, `cleanups` per attester,
`mergeRefusals` per task, and issue-wide `stops`, `versions` and `defects`.
`MAX_RUNS` is 9. It bounds one step's writes in one execution, including optional pushes during stale-pass replays.
An ordinary new run gets fresh capacity. Its earlier writes and authors remain in the lifetime records.
Run 0 keeps commit numbers `s * 10 + n`. Run `r` adds `r * W`, where `W` is ten times the lifetime step-domain width.
The commit potential counts written commits and remaining capacity. The request term precedes it and pays for fresh capacity.
If the bound prevents a required push, completion reports a counterexample with that step's write count at the limit.
No result below establishes that the final approved model avoids this boundary.
`versions` bounds both unchanged-plan restarts and delivery of `Setup.proposals`.
The proposal structure has the separate `versionShape` input bound described above.
Where `measureDecreases` holds, each action lowers the finite completion measure.


## Historical results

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

### Historical fast results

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
No witness timing after the fourth variant joined was recorded here.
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

### Findings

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

### Historical deep results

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

### Provisional v40 evidence before the final head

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
That comparison is pending here.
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

### Historical corpus cutoff measurements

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

### Historical run sizing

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

## The root spec's requirements

Each requirement of dispatch://INFRA-3570/spec at version 40, with its current source symbols and properties, or an
out-of-model input with its reason.
The bounded proposal API is described in "Later versions and wait-cycle refusals", separately from external inputs.

| Root | What the model states | Actions | Properties | Gap and reason |
| --- | --- | --- | --- | --- |
| R1 (w-tasks) | `Plan` supplies tasks and needs. `Proposal` and `Setup.proposals` supply later candidate plans, each with its proposing owner and its `present` tasks. The owner is the planner. | `initSetup`, `startTask`, `proposeVersion` | `startOrder`, `completion` | Dispatch's document/tree version lookup and plan text are external inputs. |
| R2 (w-steps) | Steps in order, each with a role's type; steps joined by `+` share a position and run on one head. | `startTask`, `settle` | `onlyAllowedStarts` | What each step must do is the task's text, which an agent reads: no state. |
| R3 (w-roles) | `Role` distinguishes Impl, Tester, Review and Other. `roleOf` drives attestation, implementation returns and fix eligibility. | `reportFailure`, `settle`, `startFix` | `attestedDone` | Role models, prompts, deployment-defined types, the retro agent, review ranges and repository merge checks are external inputs. |
| R4 (w-prompt) | A return carries every report of its group; a fix gets the reports given to it. | `settle`, `afterFix` | `oneFixPerHead` | The words an agent's task holds: text, no state. |
| R5 (w-default) | The default steps `planner implementer tester+reviewer acceptance:owner` as a plan of one task. | (`examples.qnt`) | all | Which defaults a deployment sets, and the issue that gives no plan: the model takes a plan at init. |
| R6 (w-agents) | Keys share sessions. `agent` retains a substituted agent. `proposedAgent` replaces an attester that authored behavior in its judged change. Joined same-key steps serialize through `freeForStep`. | `acquire`, `startFix`, `runFix` | `oneStepPerAgent`, `noOwnPass` | Lost-session replacement and its notice are outside the modeled action set. |
| R7 (w-carry-out) | `finishChecks` requires current last-step and attester passes, no fix and current CI. `doReportFailure` keeps done-target verdicts and records later defects. `ownReturn`, `settle` and `resetTarget` apply earlier returns or stop with notice. Only Legion readies steps. | `pass`, `reportFailure`, `settle`, `lastDone`, `merge`, `restart` | `attestedDone`, `doneStays`, `startOrder`, `onlyAllowedStarts`, `completion` | Return counters, prompt hooks and individual testing-check decisions remain text or external inputs. |
| R7a (w-fix) | `fixEligible` controls the first implementer's fix. `afterFix` applies its three outcomes, retains pending returns and shares rework. `ciNotice` stops an implementation-free task before its merge, or tells its owner. The owner can rerun or return after that notice. | `ciReport`, `startFix`, `runFix`, `endFix`, `afterFix`, `ciNotice`, `rerunCi`, `returnByOwner` | `oneFixPerHead`, `fixAlone`, `completion` | One CI result per task/head abstracts separate checks. Working-copy contents, job name, address and log are external inputs. |
| R8 (w-parallel) | Tasks that need nothing of each other run at one time, each on its own head; a task starts from the joined work of what it needs. | `startTask` | `startOrder` | A join that conflicts and its repair by the first step: the model has no conflict. One pod: no state. |
| R9 (w-place) | A test or review as a task of its own that needs other tasks and attests them. | `settle`, `rejoin` | `attestedDone` | Where the test runs: the task's text. |
| R10 (w-nested) | `partsOf`, `present` and `subReport` model nested parts and their joined report. `resetTarget` adds reserved parts. `add-wait-cycle` refuses a newly cyclic part without admitting it. Proposal ownership follows `owner`: in a later version, only a part's sub-owner adds, changes or removes that part (`version-task-owner`). A candidate keeps the parent of each present part (`version-references`). | `startTask`, `subReport`, `refuseMerge`, `proposeVersion` | `startOrder`, `attestedDone`, `completionOnFixtures`, `versionOwned`, `versionReferences`, `versionSubownerAdditionTest`, `versionSubownerRemovalTest`, `versionForeignDescendantsRefusedTest`, `versionOrphanRefusedTest` | Initial parts, possible repair parts and the one reserved task that a later version can add are supplied as plan values. |
| R11 (w-review-range) | — | — | — | The commit a review reads from: a range of text a reviewer reads, which changes no verdict's place. |
| R12 (w-merge) | Tasks that merge by themselves: `merges`, and a top task that no task needs; a merge holds the task's work not on main; the issue done when every task is done and its checks pass. | `lastDone`, `merge`, `close` | `mergeOrder`, `closeOnlyWhenDone` | — |
| R13 (w-retro-merge) | `mergerStarts` starts the merger and one retro after current passes. `v2-retro-once` prevents another retro after refusal. `confirm` replays stale steps while retaining the merge phase in `probeBack`. The merge waits for `finishChecks`. | `lastDone`, `confirm`, `merge`, `refuseMerge` | `oneRetroPerMerge`, `mergeOrder` | GitHub's retry decisions, production checks, forward merges of main, conflict resolution and its independent read are external. Task-input head adoption is modeled by `takeHead`. |
| R14 (w-refusal) | `refusalsAt` checks structural refusals and the `waitCycle` graph. `admits` checks initial tasks. `add-wait-cycle` checks a new part. `versionRefusals` applies `refusalsAt` to each delivered candidate with its `present` tasks, an added reserved task included. It also refuses newly introduced done targets (`attests-done`) and dangling parent, needs or attests references (`version-reference`). Joined same-key steps are accepted (`joinedKeyTest`). | `initSetup`, `resetTarget`, `proposeVersion` | Cataloged refusal faults, `versionReferences`, `addWaitCycleDeepTest`, `versionWaitCycleTest`, `versionWaitCycleReducedTest`, `versionWaitCycleDeepTest`, `versionAddedCycleTest`, `versionAddedCycleReducedTest`, `versionAddedCycleDeepTest`, `versionAddedCycleRefusedTest`, `versionRemovedReferenceRefusedTest`, `versionRemovedNeedRefusedTest` | Deployment roles/models, cross-model agent validation, elements and Dispatch's tree lookup are external. |
| R15 (w-guidance) | — | — | — | The texts of an owner's prompt. |
| R16 (w-change) | `stop` ends unfinished descendant work without changing sessions. A later version adds a reserved task, or changes or removes a waiting or stopped task of its proposing owner, steps included (`changedTasks`). `versionRefusals` refuses any other change (`version-task`, `version-owner`), retains the accepted plan and runtime, and tells the proposing owner. `restartTasks` serves restarts and accepted stopped-task edits. A removed task keeps its runtime (`extendFacts`, `retainSlots`). | `stop`, `restart`, `proposeVersion` | `restartable`, `completion`, `versionEditable`, `versionOwned`, `versionReferences`, `validVersionTest`, `refusedVersionTest`, `versionRunningTaskRefusedTest`, `versionOtherOwnerRefusedTest`, `versionStoppedTaskTest`, `versionAdditionTest`, `versionWaitingRemovalTest`, `versionStoppedRemovalTest`, `versionRunningRemovalRefusedTest`, `versionDoneRemovalRefusedTest`, `versionForeignRemovalRefusedTest`, `ownedWaitingStepChangeTest`, `ownedStoppedStepChangeTest`, `runningForeignStepChangeRefusedTest`, `runningOwnedStepChangeRefusedTest`, `foreignWaitingStepChangeRefusedTest`, `doneStepChangeRefusedTest`, `didVersionTest` | R16's text-only change to a running task, delivery of new text and the answer listing running steps require task text/Dispatch state absent from `Plan`. |
| R17 (w-records) | — | — | — | The records of each step are Dispatch's; a simulator trace names each act (`quint run --mbt`). |
| R18 (w-visible) | — | — | — | Dispatch's pages. |
| R19 (w-experiment) | The first group (the owner's plan) and the second (the default steps). | — | — | The draw, and the third group, where the owner does the whole issue in one step: outside R24 and R26 by R19's own words. |
| R20 (w-in-flight) | — | — | — | A release's effect on running issues: the model runs one rule set from start to end. |
| R21 (w-own-pod) | — | — | — | Legion reads no `SEPARATE-POD` line. |
| R22 (w-done) | The close: every task done, each check passes, no defect waits; a defect starts the next change. | `close`, `reportDefect`, `nextChange` | `closeOnlyWhenDone`, `noLostWork` | The production check, the issues beneath, and the checks that Dispatch computes after the merge: Dispatch's. The next change's own run: a new generation, out of this model. |
| R23 (w-forward) | After the last step passed, the retro and the merge return no task for a defect their role sees; it waits as a defect. | `reportDefect`, `refuseMerge` | `oneRetroPerMerge`, `doneStays` | The texts of the roles, and the count that decides a refusal later. |
| R24 (w-attest) | `targets`, `doReportFailure` and `counted` record each target's verdict and recorder. `ownReturn` and `settle` combine returns. `rework` shares unfinished repairs. `resetTarget` ends replays and retains stale passes. `confirm`, `captureCertificates`, `tellAttested`, `takeHead`, `earlySatisfied` and `targetsDone` enforce replays, notices, adopted inputs and target completion. | `pass`, `reportFailure`, `settle`, `rejoin`, `confirm`, `tellAttested`, `takeHead`, `lastDone` | `attestedDone`, `attestedMerge`, `onlyAllowedStarts`, `completion` | Envoy notice payloads and session delivery are abstract notices. Conflict-sensitive merges of main remain outside the commit-set model. |
| R25 (w-together) | Joined steps start on one head and return once after every report, to the earliest step the reports name. | `settle` | `onlyAllowedStarts` | Each review's own range (R11); the round count. |
| R26 (w-own-work) | `proposedAgent`, `counted` and `canPass` prevent an agent's own-behavior pass. `v-cleanup-readonly` bars pushes on cleanup-only replays. Verdicts retain the recording agent. | `pass`, `reportFailure`, `acquire` | `noOwnPass`, `attestedDone` | The subagent's cleanup review and classification of a behavioral change are agent decisions. Human commits are absent. |
| R27 (w-checks) | A testing step decides at each head it tests: its pass there is its verdict on that head, recorded at that head. | `pass` | — | Each check, which the model does not state one by one: whether a testing step runs a check again at a later head, or keeps an earlier pass that counts (R26) where the change cannot affect it, is the step's judgment inside its one verdict at the head. Which branches a check names and when Dispatch compares it: Dispatch's. Which checks a merge of main that resolved a conflict runs again is the reader's judgment, as with the other carries of R26. |

## Gaps of the plan form that the corpus writers reported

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

## Results

Final-head measurements of the approved model are not supplied here.
A pending measurement is neither a pass nor a negative result.
The historical tables retain the measured sources and do not stand in for these fields:

| Current run or evidence | Remaining measurement |
| --- | --- |
| Fast `checks`, `approved`, `witnesses`, `gen` | Final-head results, checker times and the five-minute fast-check bound. The approved leg needs a 23-property hold result and a standalone `noLostWork` counterexample with its trace. |
| `deep.qnt` setups and `family_1232_approved.qnt` | The deep module's 23-property hold and standalone `noLostWork` counterexample, the family's 24-property hold, states, elapsed time and measured timeout. |
| Sixteen approved family shards | Each shard's grouped property-list result, states, elapsed time and measured timeout. |
| Three approved standalone corpus parts | Each plan's grouped property-list result, states, elapsed time and measured timeout. |
| Other ten corpus plans | New approved-text exhaustive bound measurements and simulator results beside each finding. Historical 27,000-second runs do not set this cutoff. |
| `sim_deep.qnt` | Final-head 23-property sampled hold and standalone `noLostWork` counterexample, its simulator or fallback TLC trace, elapsed time and measured timeout. |
| Approved `p6031` and removed-rule controls | Final-head all-property result and both controls. The replay control must strand the replayed tester outside its group with the issue open. No fixed trace length is required. |

The jobs report the one approved text through `.github/scripts/model-outcomes.sh` and
`.github/actions/dispatch-results`, against `.dispatch/spec/plan-workflow.yaml`.
Logs give each counterexample's trace, including expected violations whose checks pass.
The approved fast leg retains `$RUNNER_TEMP/traces` as `trace-plan-workflow-approved-<attempt>`.
The deep parts retain that directory as `trace-<part>-<attempt>`.
The final approved-text evidence must name its measured commit and actual trace before `c-candidates` can pass.
The provisional pilot is not that evidence.
