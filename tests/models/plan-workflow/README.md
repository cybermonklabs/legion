# The plan workflow

A Quint model of the plan workflow of dispatch://INFRA-3570/spec at version 37, the version a person approved (its
requirements differ from version 32's only in R13 and R27, which add a read of a merge of main that resolved a conflict
after the last step, a step below the model's level: the R13 and R27 rows of the requirement map): an owner's plan of
tasks, their parts under sub-owners, the steps of each task and their agents, attestation, steps that run together,
returns, the fix after a failed CI check, joins, merges, the retro, the issue's close, and the owner's stop and later
version. The issue is dispatch://INFRA-6542 (requirements R1 to R7 of its spec). The model checks the approved text; a
variant, the rules the first model proposed (dispatch://INFRA-3570/comment/46a6d91d-47fc-4409-b633-b434af8a042b); a
second variant with a candidate rule for each of the three findings the first leaves (INFRA-6542 R5); and a corpus of
fourteen real plans.

It leaves out what Dispatch, GitHub, the deployment and an agent's text hold (see "Gaps" and the requirement map):
the text of a task, roles' models and prompts, records and pages, conflicts of a join, more than one CI check per task,
the production check, the issues beneath an issue, the next change's own run, and the daemon's code. The model is not
checked against the daemon's Go code.

## Run it

From the repository's root (`tests/models/README.md` has the command's rules):

```text
go -C tools run ./models/cmd/models validate
# typecheck, tests, simulate and the fault module; no TLC
go -C tools run ./models/cmd/models run plan-workflow --depth ci
# TLC: only in CI or a build Job
MODELS_JAVA=1 go -C tools run ./models/cmd/models run plan-workflow --depth deep
# the tests of gen/'s scripts, drift tests among them
bun test tests/models/plan-workflow/gen
```

The exhaustive stage runs TLC, which needs Java. It runs only at `deep`, and only off the pod: in CI, on a dispatch of
`ci.yaml` with `formal-models-deep=true` and `formal-models-models=plan-workflow` (`.github/ci-notes/ci.md`, "A dispatch
can run the formal models at deep depth"), or in a build Job. Never in a development pod. `ci-results.yaml`'s scheduled
run on `main` runs at `deep` only the models that a program check under `.dispatch/spec` names; no program check names
this model, and that run's step `select` refuses a model whose leg needs Bun, as this model's families do. `models job`
prints no Job for this model at `deep`: it refuses a model whose depth runs families (`tests/models/README.md`, "Build
Jobs").

`gen/report.ts` (the results of "Results") and `gen/deadends.ts` (the witness of R1 and R2, "Reductions") run TLC too,
so they run only in a build Job, with `MODELS_JAVA=1`. Each reads the tools from the environment, as the models
command prints them, and refuses to run without them, naming each one missing:

```text
while IFS='=' read -r key value; do export "$key=$value"; done < <(go -C tools run ./models/cmd/models tools --java)
MODELS_JAVA=1 bun tests/models/plan-workflow/gen/report.ts report.md [<unit>...] [--budget SECONDS]
MODELS_JAVA=1 bun tests/models/plan-workflow/gen/deadends.ts [--budget SECONDS]
```

### Where R4's depths are

| R4's depth | Manifest | Module | What it checks |
| --- | --- | --- | --- |
| `ci`, the fast check, the only model check a merge waits for | `depths.ci`: `simulate`, `faults`, `limit` 5m | `plan_workflow.qnt`, module `plan_workflow`; `faults_ci.qnt`, module `faults_ci` | the typecheck of `plan_workflow.qnt` and `faults_ci.qnt`; `quint test` of `workflow_test.qnt`, `faults_test.qnt` and the `ci` input `corpus/INFRA-1232-normal.qnt`; Quint's simulator on `plan_workflow` at seed `0x6542`, 2,000 samples of 30 steps, for the `hold` properties, the witnesses and the `violate` properties, over the three texts, the setups of `examples.qnt` (`FIXTURES` and `WITNESSES`), each with its own bounds, and the corpus plan INFRA-1232 normal (three tasks, five steps) with one failed report for each step and no other act of the environment or the owner, every move of Legion running to quiescence (`REDUCE` with the scope `all`, see "Reductions"); and every planted fault of a Quint property in one call of `faults_ci`, 10,000 samples of 30 steps (see "Rules and planted faults"). No TLC |
| `deep`, exhaustive, off the merge path | `depths.deep.exhaustive` | `deep.qnt`, module `deep` | as `plan_workflow`, with one refused merge for each task and one defect on INFRA-1232 normal, and only the daemon's one-transaction chains and the moves with no daemon code yet run to quiescence (the scope `chains+uncoded`, which the daemon's future code must keep, see "Reductions"): the `hold` properties in one TLC run, each `violate` property, each witness and each planted fault's patch, each TLC run within its kind's bound in `timeouts` (see "Depths"); and one shard of each family, `approved` and `variant2`, in each run (see "Depths") |
| `deep`, simulator, twelve tasks and three levels of parts | `depths.deep.simulate` | `sim_deep.qnt`, module `sim_deep` | every interleaving, every bound 1: the example plans of `examples.qnt`, every corpus plan and the 20 plans of `plans/sim12.qnt` (each with twelve tasks of steps and 24 steps, under sub-owners in up to three levels; a seeded sample: Quint typechecks the plans of a module at each start, and the 200 plans an earlier sample held cost about five minutes of each start in the pod), with the setups; samples and steps in the manifest, and a new seed in each run; and `quint test` of the `deep` inputs: `faults_deep_test.qnt` (see "Rules and planted faults") and the files of the 13 other corpus plans |

`ci` runs no TLC. At `deep` the two stages run different modules, `deep` and `sim_deep` (the simulator needs the large
plans that TLC cannot hold), so a trace that the simulator finds does not stand for TLC there: decision 10 of the plan
of dispatch://INFRA-6551 has its runner let a simulated trace stand for TLC only where both stages of a depth run one
module (dispatch://INFRA-6542/comment/2c45ab2b-29bf-404c-b44b-bfacb2d6ea8b). "Depths" below gives the time of each
stage.

## Files

| File | What it holds |
| --- | --- |
| `plan_form.qnt` | The plan's types, everything derived from a plan, the refusals of root R14, and the shape count. |
| `workflow.qnt` | The state machine: constants, state, actions, rules (`RULES`), monitors, properties and witnesses. No instance. |
| `examples.qnt` | Hand-written plans: the root spec's two examples, the default steps, nested plans, the first model's small cases, and the setups `FIXTURES` (the fixture each planted fault runs from, and the two of finding 7) and `WITNESSES`. |
| `drop.qnt` | `DROP` and `FOCUS`, the two values a fault's patch changes. |
| `plan_workflow.qnt`, `deep.qnt`, `sim_deep.qnt` | The three main modules, each alone in its file (`quint verify` writes every module of its file into one string). |
| `faults_ci.qnt` | The module `faults_ci`: every planted fault of the manifest in one simulator call, each as the fault of its fixture's setup, with one witness `caught_<fault>` for each, under the `ci` (`all`) reading of the reduction, written by `gen/faults.ts` (see "Rules and planted faults"). |
| `faults_deep_test.qnt` | `quint test` (`deep` input): one fixed-action test for each planted fault of the manifest, from its fixture under the deeper run's reading of the reduction (`chains+uncoded`), checking that `enabledWork` offers every act (see "Rules and planted faults"). |
| `workflow_test.qnt`, `faults_test.qnt` | `quint test`: the plan form, each witness and each finding by fixed actions, and each planted fault by fixed actions, unreduced and reduced; and an act that the reduction's two scopes tell apart (`reduceScopeTest`). |
| `faults/*.patch` | One planted fault for each rule, refusal and action that a witness needs, written by `gen/faults.ts`. |
| `corpus/` | The corpus of real plans, with its own README. |
| `plans/` | Generated plan families (`gen/families.ts`). |
| `shards/` | One shard of a plan family, which `gen/families.ts shards <family> <count> <shard>` writes at run time: the plans i of the family with i mod count = shard in `plans_<shard>.qnt`, and the main modules `approved_<shard>.qnt` and `variant2_<shard>.qnt`, which the deeper run's TLC stage checks (see "Depths"). Not committed (`.gitignore`): a shard of `ci_shape_1232` of 16 is about 888 KB of Quint, 14 MB for all 16, so the deeper run's runner writes the shard it checks before its TLC run (dispatch://INFRA-6542/comment/5f011539-c026-4488-af3a-373acabd7163). |
| `gen/` | The scripts that write every generated file, and their tests (`bun test`). |
| `gen/report.ts` | Writes the per-text and per-plan results that `report.md` gives (`MODELS_JAVA=1`, in a build Job). |
| `gen/deadends.ts` | The witness of the reductions R1 and R2: the states where no work can happen, counted with and without them (`MODELS_JAVA=1`, in a build Job). |
| `gen/testdata/` | Recorded output of TLC and of the simulator, and an ITF trace, that the tests of `gen/report.ts` read. |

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
(an implementation step's commit) or a cleanup (an attesting step's commit, root R26). Every fact that depends only on
the plan is computed once at init and never changes.

Each action is a guard `canX` and an effect; `step` fires any enabled action, and `workEnabled` is exactly the union of
the guards, so that a state where nothing can happen is visible to an invariant.

| Action | Whose | What it states | Root |
| --- | --- | --- | --- |
| `startTask` | Legion | A task starts when each task it needs passed its last step, after a needed task's own merge unless the task attests it; from the joined work of its needs, main and its parent's start head; a sub-owner task starts its sub-owner. | R7, R8, R10, R24 |
| `acquire` | Legion | A ready step starts when its agent does no other step. | R6 |
| `pass`, `reportFailure` | agent | A step reports. An implementation step pushes a commit; an attesting step may push a cleanup; a pass on a task is recorded at the head the step read, with its agent; an agent passes no behaviour it wrote. A failure names its targets, or an earlier step, or none. | R7, R24, R26 |
| `settle` | Legion | Once every step of a group reported: the next group, or a return (to the named step, the first implementation step before, an attester's target's last implementation step, a sub-owner that adds its part), once for the group, or a stop with the owner told. | R7, R7a, R24, R25 |
| `rejoin` | Legion | An attesting task that failed a target runs again on the target's new work. | R24 |
| `confirm` | Legion | Variant: a stale pass runs again at the head that holds the write. | F-A |
| `tellAttested`, `takeHead` | Legion, agent | Legion tells a started task's agent the new attested head of a task it needs; the agent takes it when it chooses. | R24 |
| `lastDone`, `merge`, `refuseMerge` | Legion, GitHub | A task whose last step passed at its head, with each attester's counted pass holding its head, no fix and CI passed, is done, or starts its merger and its retro together; GitHub merges it after the tasks it needs are done, or refuses, which returns it. | R7, R12, R13, R24 |
| `subReport` | sub-owner | The sub-owner reports its task passed once its parts are done; its work is their joined work. | R10 |
| `ciReport`, `startFix`, `runFix`, `endFix`, `afterFix`, `ciNotice` | CI, Legion, agent | A CI result at a head; a fix of the first implementation step when the conditions of R7a hold, at most once for each check and head, in its agent's session; no other push while it runs; the three ways after it; the owner told when no fix can start. | R7, R7a |
| `stop`, `restart` | owner | The owner stops a task and its parts; a later version restarts a stopped task at its first step. | R16 |
| `reportDefect`, `nextChange`, `close` | role, Legion | A defect seen after the last step passed waits and starts the next change; the issue closes when every task is done, CI passed and no defect waits. | R22, R23 |

## The three texts

Each run is one plan under one text, chosen at init among the pairs the refusals accept.

- `approved`: dispatch://INFRA-3570/spec at version 37. Its rules for the workflow are those of version 32, which states
  the same text as version 30: version 32 changes from version 30 only which checks a testing step runs again at a later
  head (R26, R27), which is below the model's level (the R27 row below). Version 37 adds to R13 and R27 a read of a
  merge of main that resolved a conflict after the last step, which the model does not state (the R13 and R27 rows
  below), and it changes in its Design how R23's texts ship.
- `variant`: the approved text with the rules of the first model's early-start arm, ported from its sources
  (dispatch://INFRA-3570/artifact/workflow-model-v29-policies-tar-gz): a stale pass runs again at the head that holds the
  write, and a re-read whose only new commits are cleanups pushes nothing (F-A, `v-confirm-stale`, `v-cleanup-readonly`);
  an attester that wrote part of the judged change is replaced by a fresh agent of its role (`v-substitute`); a done
  task keeps its verdicts and a later failure of it is a defect (F-C, `v-late-defect`); joined steps that share an agent
  run in turn (F-E, `v-serialize-joined`); Legion tells every newly attested head, and a task that started early takes
  it before it is done (`v-notify-head`, `v-adopt-head`); an attesting task finishes only after its targets are done
  (`v-targets-done`); and the refusals change: any attester keyed to an implementation step of its target (F-B) and any
  cycle of waits among starts, reports, finishes and merges (F-D) are refused, two joined steps with one key are not.
- `variant2`: the variant, with each of its rules and refusals (`useVariant` holds for both), and a candidate rule for
  each of the three findings that the variant keeps (findings 1, 2 and 6 below), so that a person can decide the root's
  rules on evidence (INFRA-6542 R5). Only `variant2` applies them (`useVariant2`):
  - `v2-return-earlier` (finding 1): a failed attestation returns its task to the last implementation step at or before
    the failed step (where an implementation step runs together with the failed step, to their group, R25). Where
    there is none (a red test first, plan `stale`), the failure returns nothing: the task goes on to its next group,
    the step loses its pass, and it runs again after the implementation (`confirm`), so a later attestation must pass.
  - `v2-retro-once` (finding 2): a task's retro starts once; a later pass of its last step, after GitHub refused the
    merge, starts the merger alone.
  - `v2-ci-stop` (finding 6): where no fix can start because the task has no implementation step, Legion stops the task
    and tells its owner, so the run ends with the task stopped and its owner told.

## Properties

Each property states a paragraph of the issue spec's R2. A transition monitor (`broken` in `workflow.qnt`) reads the
state before and after each action and records the name of each property the action breaks; the monitors are written
from R2's words, not from the guards, so that a planted fault that removes a guard is still seen. `completion`,
`noSilentStuck` and `restartable` read the current state.

| R2 paragraph | Property | What it says | Kind in the manifest |
| --- | --- | --- | --- |
| Attestation | `attestedDone` | No implementation task becomes done unless each step that attests it has a current pass (its read holds the task's head), one of them by an agent that made none of its implementation commits. | hold |
| Attestation | `attestedMerge` | Every implementation task whose work a merge puts on main has such passes at that moment. | violate (finding) |
| Attestation | `noOwnPass` | No agent records a pass on behaviour it wrote (an implementation commit of the judged change). | hold |
| Agents | `oneStepPerAgent` | One agent does one step at a time, a fix included. | hold |
| Agents | `onlyAllowedStarts` | A step becomes ready only when its task's needs and its earlier steps allow it. | violate (finding) |
| Order | `startOrder` | A task starts only when what it needs allows it. | hold |
| Order | `mergeOrder` | A task merges only if it merges by itself, after each task it needs is done, and its merge adds to main exactly its own work not on main. | hold |
| Order | `doneStays` | A done task never leaves done. | hold |
| Work | `noLostWork` | At the close, each implementation commit is on main, or a later commit of the same step is. | hold |
| Fixes | `oneFixPerHead` | At most one fix for each check at each head. | hold |
| Fixes | `fixAlone` | While a fix runs, no other step pushes to its task. | hold |
| Retro and close | `oneRetroPerMerge` | Each merge has exactly one retro. | violate (finding) |
| Retro and close | `closeOnlyWhenDone` | The issue closes only when every task is done, CI passed at each task's head and no defect waits. | hold |
| Completion | `completion` | In every state some action can happen, or the issue closed, or a task stopped with its owner told and nothing else can happen. | violate (finding) |
| Completion | `noSilentStuck` | In every state some action can happen, or someone was told. | violate (finding) |
| Completion | `restartable` | While the owner has a later version left, every stopped task can start again. | hold |
| Completion | `measureDecreases` | Every step makes the completion measure smaller, so every run is finite: no cycle, and no step that changes nothing. | hold |
| Refusals | the refusal faults | Each refusal removed lets in a plan that breaks a property (see the faults); every plan the model admits keeps every hold property. | — |

`completionOnFixtures`, `onlyAllowedStartsOnFixtures`, `oneRetroPerMergeOnFixtures` and `attestedMergeOnFixtures` are
the four violate properties read only on the fixture setups marked for them, where the setup's text keeps them: each is
`hold`, and a planted fault that breaks one of them shows a stuck run, a wrong start, a second retro or a merge without
a current pass that the text itself does not give. The variant's setup of finding 7 marks `attestedMerge`, so its twin
checks that the variant keeps it. Variant2's setups of findings 1, 2 and 6 (`stale-variant2`, `independent-variant2`,
`stopped-variant2`) mark `onlyAllowedStarts`, `oneRetroPerMerge` and `completion`, so their twins check that variant2
keeps each on its finding's plan.

`measureDecreases` checks the completion measure (`measure` in `workflow.qnt`): a list of naturals compared in order,
first the budgets left (later versions, stops, refused merges, defects, failed CI results, failed reports), then the work
left (failed reports not acted on, returned targets, rechecks to wait for, commits not yet in each head and on main, in
the variant the passes that are or will be stale, CI results and fixes, the groups and steps left in each task, waiting
defects, notices and offers to send, the close). An act that moves work back (a return, a replay, a restart) is paid by
an entry above the ones it raises. A step that its task will still run (an idle step of a waiting task, or of a later
group of a running one) counts among the passes that will be stale as it will once ready, on its task's head, so that
a task's start or a group's advance raises no entry. A return to a later group (of a target, or one that ends a replay)
can leave a step of an earlier group ready or active: the steps left count it, and in the variant it counts as stale,
since it reports on whatever base its task then holds. A step that does not make the measure smaller breaks the
property: `broken` records `measure`. Each state stores its own measure (`measured`), so that each step computes the
measure of the state it reaches and no other. Such a list cannot get smaller forever, so where it holds every run is
finite, with no fairness assumption; where `completion` holds too, a run that cannot go on ends closed or with a task
stopped and its owner told. `measureDecreases` replaces the temporal property `terminates` (under weak fairness of the
step, every run reaches a state where no work can happen), by the decision of the issue's architect
(dispatch://INFRA-6542/comment/e55907af-2436-4beb-8b59-6854ba1ebdaa): it is one more invariant of the one TLC run of the
hold properties, where `terminates` cost a TLC run of its own, and the simulator checks it too.

## Witnesses

Each witness is a predicate on the state (a plain definition, so that `quint run --observation=<name>` and TLC look for it
and nothing else counts it); the check fails when no run reaches it, so no property holds only because its case never
happens.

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
| `didConfirm` | (variant) a stale pass ran again | `completion`, `measureDecreases` |
| `didSubstitute` | (variant) a fresh agent took an attesting step whose agent wrote part of the change | `noOwnPass` |
| `didAgentWait` | a ready step waited while its agent did another step | `oneStepPerAgent` |
| `didFix` | a fix pushed a commit | `fixAlone`, `oneFixPerHead`, `noLostWork` |
| `didFixNoCommit` | a fix ended with no commit and CI ran once more at the same head | `oneFixPerHead` |
| `didSubReport` | a sub-owner reported its task passed | `attestedDone`, `startOrder` |
| `didAddPart` | a sub-owner added a part after a return | `startOrder`, `completion` |
| `didStopNoReturn` | a failed step had nowhere to return and its owner was told | `completion`, `noSilentStuck` |
| `didStopAndRestart` | the owner stopped a task and a later version started it again | `restartable` |
| `didRestartedDone` | a restarted task reached done | `restartable`, `completion` |
| `didDefect` | a defect waited after the last step | `closeOnlyWhenDone` |
| `didNextChange` | the next change took a waiting defect | `closeOnlyWhenDone` |
| `didLateDefect` | (variant) a done task's later failure became a defect | `doneStays` |

## Rules and planted faults

Each rule the model states is one guard, named in `RULES` of `workflow.qnt` and written `rule(w, "<name>", ...)`, so
that dropping it removes exactly that guard. Each refusal of `refusals` in `plan_form.qnt` can be dropped the same way,
and so can the sub-owner's report (`action-subReport`), the control of the witness check. The dropped rule is a fact of
the run: its fault is the module's `DROP` when it is set, else its setup's `drop` (`dropOf`); the refusals of init read
it there (`admits`), and `facts` records it in the run's `info.drop`, which `rule` and `actionOn` read. A planted fault
is the patch `faults/<name>.patch`, which sets `DROP` (and `FOCUS`, the fault's fixture plan) in `drop.qnt`;
`gen/faults.ts` writes every patch. `faults_test.qnt` reaches each fault's violation by fixed actions on its fixture's
plan, unreduced and reduced. `repeat-attestation` and `take-offer` have no fixture: their runs start from every setup,
and their tests run plan `early`. The manifest's entry lists each fault whose break the ci simulation reaches, with the
one property it breaks.

`faults_ci.qnt` checks every fault of the manifest's entry in one call of Quint's simulator, where a patch costs one
call each, and each call parses and typechecks the model again. It binds `workflow.qnt` as `plan_workflow.qnt` does,
with no plan of `PLANS`, `DROP` and `FOCUS` "", and `SETUPS` holding each fault's fixture with `drop` set to the
fault; `repeat-attestation` and `take-offer` run from every setup of `plan_workflow.qnt`, the corpus plan's included.
Its `init` picks a fault, then one of its setups, and its witness `caught_<fault>` is reached in a run of the fault once
the manifest's property of the fault is broken. The fault draw is weighted by `weight` of `gen/faults.ts`, set from each
fault's rate of caught runs in `faults_ci`, so that 10,000 samples at seed 0x6542 and 30 steps reach each fault's
`caught_` witness at least 20 times (`report.md` gives each count). `gen/faults.ts` writes `faults_ci.qnt` from the
manifest, `FAULTS` and `plan_workflow.qnt`'s binding, and `gen/faults.test.ts` fails when the committed file differs.
Twice a planted fault was caught at `ci` and missed by the deeper run's TLC because its fixture ran reduced under
`chains+uncoded` (`fix-step-order` at `7ef94cc0` and `close-no-defect` at `07021c0f`). `faults_deep_test.qnt` (a
`quint-test` input at `deep`) is the deterministic test of that kind: one fixed-action test for each planted fault of
the manifest, starting from its fixture under `REDUCE_CHAINS_UNCODED`, where every act goes through one helper that
refuses any move `enabledWork` does not offer; `gen/faults.test.ts` fails when a manifest fault has no test there or the
file tests a fault not in the manifest. The per-fault patches stay for the `deep` depth, whose modules bind `DROP` and
`FOCUS` from `drop.qnt`.

| Rule | Root | What it keeps | Fault breaks |
| --- | --- | --- | --- |
| `start-needs` | R7 | A task starts only when what it needs passed its last step, and after a needed task's own merge unless it attests it. | `startOrder` |
| `part-parent` | R10 | A part starts only while its sub-owner's task runs. | `startOrder` |
| `part-added` | R10, R24 | A part that its sub-owner adds starts only once added. | `startOrder` |
| `agent-free` | R6 | A step, or a fix, starts only when its agent does no other step. | `oneStepPerAgent` |
| `fix-step-order` | R7a | A later implementation step waits while a fix runs or waits. | `onlyAllowedStartsOnFixtures` |
| `fix-only-push` | R7a | No other step pushes to a task's branch while its fix runs. | `fixAlone` |
| `own-pass` | R26 | An agent passes no task whose change holds its own implementation commit. | `noOwnPass` |
| `return-destination` | R7, R24 | A failure returns to the step it names, or the first implementation step before it, or an attester's target's last implementation step. | `onlyAllowedStartsOnFixtures` |
| `group-reported` | R25 | A group settles once, after every step of it reported. | `onlyAllowedStartsOnFixtures` |
| `default-common-head` | R25 | The default steps' acceptance starts only when the tester and the reviewer passed one head. | `onlyAllowedStartsOnFixtures` |
| `preserve-done` | R7 | A done task does not return, and no stop reaches it. | `doneStays` |
| `rejoin-repaired` | R24 | An attesting task reads a returned target again only after its implementation step passed again. | `completionOnFixtures` |
| `repeat-attestation` | R24 | Legion tells a new attested head after a failed attestation passed again. | `measureDecreases` |
| `take-offer` | R24 | An agent takes only a head Legion told it, in a started task. | `measureDecreases` |
| `last-at-head` | R7 | A task is done only when its last step passed at its head. | none (see below) |
| `all-attesters` | R7, R24, R26 | A task is done only when each step that attests it passed at a head that holds its head, by an agent with no commit of it. | `attestedDone` |
| `early-inputs` | R24 | A task that started before an input was attested is done only when that input is attested at a head it holds. | `attestedMergeOnFixtures` |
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
| `v-confirm-stale` | F-A | Variant: a stale pass runs again. | `completionOnFixtures` |
| `v-cleanup-readonly` | F-A | Variant: a re-read whose new commits are cleanups pushes nothing. | none |
| `v-substitute` | R26, variant | Variant: an attester that wrote part of the change is replaced by a fresh agent. | `completionOnFixtures` |
| `v-late-defect` | F-C | Variant: a done task's later failure is a defect. | `completionOnFixtures` (by fixed actions only) |
| `v-serialize-joined` | F-E | Variant: joined steps that share an agent run in turn. | `oneStepPerAgent` |
| `v-notify-head` | F-A, variant | Variant: Legion tells every newly attested head. | `completionOnFixtures` |
| `v-adopt-head` | F-A, variant | Variant: a task that started early takes each attested head of its inputs before it is done. | `attestedMergeOnFixtures` |
| `v-targets-done` | the early-start arm, variant | Variant: an attesting task finishes only after its targets are done. | `completionOnFixtures` |
| `v2-return-earlier` | finding 1, INFRA-6542 R5, variant2 | Variant2: a failed attestation returns its task to the last implementation step at or before the failed step; where there is none, it returns nothing, the task goes on and a later attestation must pass. | `onlyAllowedStartsOnFixtures` |
| `v2-retro-once` | finding 2, INFRA-6542 R5, variant2 | Variant2: a task's retro starts once; after a refused merge, the merger starts alone. | `oneRetroPerMergeOnFixtures` |
| `v2-ci-stop` | finding 6, INFRA-6542 R5, variant2 | Variant2: where no fix can start because the task has no implementation step, Legion stops the task and tells its owner. | `completionOnFixtures` |
| `refuse-cycle` | R14 | A task that needs itself through other tasks is refused. | `completionOnFixtures` |
| `refuse-needs-part` | R14 | A task that needs a part of another task is refused. | `completionOnFixtures` |
| `refuse-steps-and-owner` | R14 | A task with both steps and a sub-owner is refused. | `completionOnFixtures` |
| `refuse-unattested` | R14, R24 | An implementation task that no step attests is refused. | `attestedDone` |
| `refuse-attester-keyed` | R14, R24, R26 | An implementation task whose every attester has the key of its implementation step is refused (variant: any attester). | `completionOnFixtures` |
| `refuse-merge-wait` | R12, R14 | An attester of a task that merges by itself that needs a task waiting for that merge is refused. | `completionOnFixtures` |
| `refuse-joined-key` | R14, R25 | Two steps with one key among steps that run together are refused (approved text only). | none |
| `refuse-wait-cycle` | F-D | Variant: any cycle of waits among starts, reports, finishes and merges is refused. | `completionOnFixtures` |
| `action-subReport` | R10 | (the witness check's control) The sub-owner's report happens. | `completionOnFixtures`; `didSubReport` unreachable |

### Faults that break no property

R3 asks the README to say, for each such fault, whether a property is missing or the spec does not need the rule.

- `last-at-head`: a property is missing. R2 asks that attestations and CI be current at a task's done, but states nothing
  about the last step of a task that is no attester (an acceptance step) having read the head; the fault lets such a
  task be done on an acceptance of an older head.
- `ci-notice-once`: the spec does not need the rule for any property of R2: R2 asks that someone be told, not how often.
- `defect-after-last`, `next-change-done`: a property is missing. R2 states the close's conditions, not when a defect may
  be reported or when the next change starts; the faults let a defect be reported, or the next change start, earlier,
  and the close still waits for its conditions.
- `close-ci`: the spec does not need the rule given the others: a task is done only when CI passed at its head
  (`current-ci`), and nothing changes a done task's head, so the close's own CI condition is never the one that stops it.
- `v-cleanup-readonly`: the spec does not need the rule within the model's bounds: the budget of cleanup commits
  (`CLEANUPS`) already ends the re-reads it exists to end. Without that budget, `measureDecreases` is the property
  for it.
- `refuse-joined-key`: the spec does not need the rule: with the refusal dropped, R6's one-step-per-agent serialises
  the two joined steps, and every property holds (the first model's finding 6).
- `v-late-defect`: it breaks its property by fixed actions (`faults_test.qnt`), and random runs at the ci samples reach
  it too rarely to put in the manifest (measured rates in `report.md`).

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
    `close`. The `ci` run (`plan_workflow`) checks this reading, and so do the tests and the modules that `gen/` writes.
  - `chains+uncoded` (`REDUCE_CHAINS_UNCODED`: `acquire`, `lastDone`, `ciNotice` and `close`): an act of an agent, the
    environment or the owner may come before these four moves of Legion. The nine others run to quiescence:
    `startTask`, `settle`, `rejoin`, `tellAttested`, `confirm`, `startFix`, `runFix`, `afterFix` and `nextChange`, the
    two chains that one transaction of today's daemon makes and the moves with no daemon code yet (below). The deeper
    run (`deep`) checks this reading, by the decision of the issue's architect
    (dispatch://INFRA-6542/comment/9a789687-641b-4be4-8c0e-72478d9927b4).

  `plan_workflow` and `deep` use the reduction on their plans, each setup says whether it does (`reduce`: the fixtures
  do but `stopped`, `stopped-defect` and `shared-part`, the witness setups do not) and takes its module's scope, and
  `sim_deep` runs every interleaving of its plans (its fixtures read `all`). In both scopes the early CI pass of R1
  (below) comes only when nothing else can happen.
  Witness: each planted fault and each finding reaches its violation by fixed actions in both the reduced (`all`) and
  the unreduced model (`faults_test.qnt`, `workflow_test.qnt`), and each planted fault of the manifest reaches its
  violation from its fixture under `chains+uncoded` (`faults_deep_test.qnt`); `no-open-fix` needs, reduced, a plan where
  the agent is busy with another task (`sharedImplementer` in `faults_test.qnt`; its fixture `shared-part` runs every
  interleaving so `faults_ci` reaches it), and `fix-step-order` a plan whose second implementation step is ready while
  the first one's fix waits or runs (`laterImplementation`), where it breaks its property in `chains+uncoded` too
  (`fixStepOrderChainsTest`): there `afterFix` comes before `acquire`, so a step that is ready when a fix ends (the
  review of `reviewByImplementer`) starts only after Legion acted on that end.
  `reduceScopeTest` (`workflow_test.qnt`) shows the two scopes apart: an agent's pass while Legion's one enabled move
  is `acquire`, which `chains+uncoded` allows and `all` refuses.
  **What it assumes of an implementation:** each reaction of Legion to one event commits as one transaction, so that no
  agent, CI, GitHub or owner act lands between two of its moves of the scope. Today's daemon does that for two chains
  only: `startTask` with its first step made ready, and `settle` with its outcome and the retro's start. It makes the
  others in later transactions (a step's start reaching its agent, a dependent task's start after its need is done,
  every notice's delivery) or not at all yet (`rejoin`, `tellAttested`, `confirm`, `startFix`, `runFix`, `afterFix`,
  `nextChange`): dispatch://INFRA-6542/artifact/daemon-moves-md lists each move with its daemon function. A result
  under `all` (the `ci` run) holds for an implementation that commits every reaction as one transaction. A result under
  `chains+uncoded` (the deeper run) assumes only the two chains of today's daemon, and of the moves it has no code for
  yet, the requirement below. `report.md` gives the measurement of `REDUCE` narrowed to those two chains.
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
  other bound 0, and exits 1 when a count differs or a TLC run gives no count; `report.md` gives its counts at the head it
  names.
- **The witness-only flags behind `WITNESS_FLAGS` (R2).** `tookHead`, `joinedReturn` and `nextChanged` record the last
  act for the witnesses `didTakeHead`, `didJoinedReturn` and `didNextChange`, and change only when `WITNESS_FLAGS` is
  true. Each module that looks for a witness binds it true (`plan_workflow`, `deep`, `sim_deep`, `fault_basis` and the
  instances of `workflow_test.qnt`); a corpus unit of `gen/report.ts`, which checks no witness, binds it false. No guard,
  effect, monitor or property reads the flags, so with it false each run passes through states that differ only in
  them, with the same verdicts. Witness: `gen/deadends.ts`, as for R1 (it compares R1 and R2 on, against both off).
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

A run is a plan, a text, and these bounds (`Bounds` in `plan_form.qnt`): `k` failed reports for each step, `ciFails`
failed CI results for each named task, `cleanups` cleanup commits for each attesting step, `mergeRefusals` refused merges
for each task, `stops` and `versions` of the owner, and `defects` the retro or merger may report. A commit's id is its
step and its run, below ten runs. Every action is bounded by them, so every run ends (`measureDecreases`).

### Depths

`report.md` ("Results", below) gives the numbers of this section with the head and the Job that measured them; a number
measured elsewhere names its source here.

- **`ci`.** The fast check runs no TLC. It typechecks `plan_workflow.qnt` and `faults_ci.qnt`, runs the three
  `quint test` files, runs the simulator once for the `hold` properties together, once for the witnesses together and
  once for each `violate` property, and runs every planted fault in one call of `faults_ci` (see "Where R4's depths
  are"). On the Go command at a scratch tree of `main` `e778a6d6` with this entry,
  `models run plan-workflow --depth ci --enforce-limit` passed in the issue pod in 240 s (239.0 s wall time against the
  5m limit), with 94 PASS lines and no FAIL, NORESULT or NOTRUN (2026-12-03). At `bbd51734`, before the fault module was
  on its base, the same depth took 197 s in a build Job (`report.md`, "The fast check of 5 minutes or less"). The
  `formal-models` job measures its time on GitHub's runner at this pull request's head. To reach the two `violate`
  properties that only TLC found before without raising `ci`'s 30 steps, `examples.qnt` `WITNESSES` adds three reduced
  setups (`retro-refused` and `retro-refused-variant` for `oneRetroPerMerge`, and `done-target-refused` for
  `attestedMerge`) and `plan_workflow.qnt`'s `init` weights its setup draw (`WEIGHTS`, storing no weight in state so TLC
  starts from the same setups). At seed `0x6542`, 2,000 samples and 30 steps, the simulator breaks `attestedMerge` in 21
  traces (`approved`) and `oneRetroPerMerge` in 289 traces (261 in `approved`, 28 in `variant`), while reaching each of
  the 23 witnesses in at least 10 traces and keeping all 16 `hold` invariants.
- **R4's family.** The plans of INFRA-1232 normal's shape (three tasks, five steps, one level) whose steps run
  together only in groups that a test or review step opens and that hold no implementation step, whose needs form no
  cycle, whose keys follow the patterns of `gen/families.ts` and whose attesting steps attest what their task needs are
  the family `ci_shape_1232` of `gen/families.ts`: 16,377 plans up to the renaming of tasks. TLC checked every 16th of
  them (1,024 plans) with one failed report for each step, before R1 and R2: the hold invariants took 5 min 43 s for the
  approved text (1,771,739 distinct states) and 27 min 24 s for the variant (6,808,651). So TLC's list of every state
  does not fit the CI job for the whole family; the issue's architect has this measured, with the methods that may
  (dispatch://INFRA-6542/comment/a3fcd4a5-f852-4b9e-9bb1-ffee65f3bde0). At `e4cfeb32`, with the deeper run's scope
  `chains+uncoded` and the completion measure, one such shard takes TLC 16 to 19 minutes for the approved text and 37
  to 68 minutes for `variant2` (`report.md`, "The family of INFRA-1232's shape"): all 16 shards come to about 315 and
  860 minutes, which do not fit one 350-minute leg beside the other `deep` runs.
- **`deep`.** The runner takes a bound for each kind of TLC run (`depths.deep.exhaustive.timeouts`) and one for each
  family (its input's `timeout`), and it counts one transpile (`quint compile --target=tlaplus`) for the entry and one
  for each planted fault, at `timeouts.transpile`. The validator refuses a model whose `deep` bounds add up to more than
  21,000 s. At `deep` this model's two stages run different modules, so TLC runs each `violate` property, each witness
  and each planted fault itself: the hold run, 5 `violate` runs, 23 witness runs, 45 fault runs, 46 transpiles and the
  two families come to 19,157 s. Each bound is twice the longest time of its kind that the dispatched deep run measured
  on GitHub's runner at `16be535f` (run 47714741836, job 146288933254, 2026-12-06T23:14:09Z to 2026-12-07T01:46:35Z,
  every check passed), as the issue's architect decided
  (dispatch://INFRA-6542/comment/3283fb50-52c1-46c5-bd88-b0700f5a5db8): the `hold` run's TLC 251.3 s (`hold` 503 s), a
  `violate` run's 50.4 s (101 s), a witness's 51.3 s (103 s), a planted fault's TLC 6.5 s (13 s), a transpile 35.6 s
  (72 s), and shard 0 of each family, its generator, transpile and TLC together, 1,398.8 s for the approved text and
  4,542.2 s for `variant2` (2,798 s and 9,085 s). A check's time there includes the transpile it ran, and its kind's
  bound counts its TLC run alone (`tools/models/internal/runner/search.go`, `capture`); a family's bound counts its
  generator, transpile and TLC together (`runner/family.go`). No run reached its bound, so no kind needed a measure
  without one. The default `timeout`, 235 s, bounds no run: each kind this model runs has its own bound, and the model
  has no temporal property. The models command's whole `deep` run took 9,111 s there. Earlier, build Job
  `infra-6542-transpile-6624s` measured, on 2026-12-02, 23 transpiles of 32.6 s to 53.4 s, 22 faults' TLC of 2.1 s to
  6.7 s, and the hold run's TLC 261.9 s with a transpile of 39.9 s
  (dispatch://INFRA-6542/comment/1179f753-b8dd-4e8b-a0e1-307bb5ae9309). With the scope `chains+uncoded`, at `07021c0f`,
  the hold run of `deep.qnt` takes 76 s for the approved text (56,428 distinct states), 128 s for the variant (104,930)
  and 71 s for `variant2` (45,363), and each `violate` run 39 s to 124 s, each within the one 235 s bound that every TLC
  run then had. The models command's whole `run plan-workflow --depth deep` took 4,428 s at
  `07021c0f`, with one FAIL: TLC did not catch the planted fault `close-no-defect`, whose fixture `stopped-defect` ran
  reduced, and that fixture runs every interleaving since. The `deep` input `faults_deep_test.qnt` runs 19 of its 45
  tests once for each of the 2,000 samples because reduction R1's early CI pass (`recordStep`) is a nondeterministic
  choice on reduced fixtures with `ciFails: 0` (the other 26 run once); at `--seed=0x6542 --max-samples=2000`, the
  45 tests took 451 s (494 s wall). Each deeper run checks one shard of `ci_shape_1232` too (R4's family, above),
  under the approved text and under `variant2`: shard n of 16, where n is the GitHub run number mod 16. Its runner
  writes the shard with `bun tests/models/plan-workflow/gen/families.ts shards ci_shape_1232 16 <n>`, and TLC checks
  the `hold` invariants in one run on `shards/approved_<n>.qnt` and in one on `shards/variant2_<n>.qnt`. One shard took
  TLC 1,093 s to 1,253 s for the approved text (991,832 to 1,326,172 distinct states) and 2,306 s to 4,225 s for
  `variant2` (1,860,108 to 2,874,050), in build Jobs of 4 CPUs with TLC on 4 workers (shards 0, 3 and 11). The Go command
  ran the whole `deep` depth at `bbd51734`, with shard 0 of both families, in 7,306 s with every check passed, on a
  scratch tree of cybermonklabs/legion#6623: its longest TLC run of each kind was 186 s for the `hold` run, 54 s for a
  `violate` run, 51 s for a witness and 36 s for a planted fault, and the shards took 912 s and 2,848 s.
- **The corpus.** INFRA-1232 normal is at `ci`; every other plan is in the deeper run's simulator (`sim_deep.qnt`).
  With one failed report for each step, TLC's hold run ends, for the approved text and the variant, in 27 s and 35 s on
  INFRA-1232 normal, 95 s and 143 s on INFRA-4681 normal (two tasks, eight steps), 464 s and 1,237 s on INFRA-3193
  normal, and 839 s on INFRA-3585 normal's approved text; on every other text and plan it does not end within 1,800 s,
  and the simulator checks it. At `ci` the simulator and `quint test` check INFRA-1232 normal, and the deeper run's TLC
  stage (`deep.qnt`) holds it too. No other corpus plan fits that stage, whose one hold run has the `hold` bound, 503 s:
  at `5c0d7582`, in `deep.qnt` the hold run took 127 s; with INFRA-4681 normal or INFRA-3193 normal added it takes
  1,113 s or 1,648 s, and with INFRA-3585 normal it does not end within 3,600 s ("Corpus plans that the deeper run's TLC
  stage does not hold", below). `report.md` gives each plan's results, and the corpus README each plan's depth and the
  time of its last measured run.

## Findings

The model finds these in the approved text; each has a fixed-action test in `workflow_test.qnt` and a counterexample in
the exhaustive check (`report.md` has the traces).

1. **A return to a later step** (`onlyAllowedStarts`; approved text and variant; variant2 states a candidate rule,
   `v2-return-earlier`). In a task whose testing step comes before its implementation step (a red test first, plan
   `stale`), a failed test returns the task to its last implementation step (R24), which is later than the failed
   step; R7 returns a task only to an earlier step. The implementation step then starts though the step before it
   failed. Variant2's `v2-return-earlier` returns a failed attestation only to an implementation step at or before the
   failed step, and where there is none lets the task go on with the failed step to run again after the
   implementation (`variant2ReturnEarlierTest`).
2. **Two retros for one merge** (`oneRetroPerMerge`; approved text and variant; variant2 states a candidate rule,
   `v2-retro-once`). The last step starts the merger and the retro together (R13). When GitHub refuses the merge, the
   task returns, its last step passes again and starts a second retro; one merge has two retros (at `ci`, setups
   `retro-refused` in `approved` and `retro-refused-variant` in `variant`, both reduced on plan `independent` with one
   refused merge). Variant2's `v2-retro-once` starts a task's retro once, so the second pass of the last step starts
   the merger alone (`variant2RetroOnceTest`).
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
   tester's pass, task 1 returns and passes again, and the tester's task merges task 0's work with no current pass. At
   `ci`, `done-target-refused` reaches the same break with fewer choices (one implementation task, one tester, and two
   empty sub-owners, with no owner stops and one refused merge): a refused merge stops the tester, a later version
   restarts it while keeping its pass on done task 0, the restarted tester fails task 0 and drops its pass, and the
   merging sub-owner (needing task 0) merges task 0's work with no current pass. The variant records the failure as a
   defect of the issue and keeps the pass (F-C).

The variant keeps 1, 2 and 6 and removes 3, 4, 5 and 7. Variant2 states a candidate rule for each of 1, 2 and 6, on
top of the variant's rules; each rule's test in `workflow_test.qnt` runs its finding's acts in variant2 and the
finding's property holds at the end, and each rule is a planted fault whose twin its fixture checks. Whether the
root's architect takes a variant to the person is the architect's; `report.md` gives each property's result for each
text at each depth.

### Corpus plans that the deeper run's TLC stage does not hold

R7 lets the simulator check a corpus plan only when the plan's check does not fit the deeper run. These 13 plans do
not fit its TLC stage, so `sim_deep.qnt` checks each one (`report.md`, "Corpus plans in the deeper run's TLC stage",
gives every run):

- **INFRA-4681 normal and INFRA-3193 normal.** Added to `deep.qnt` as two setups (both texts, one failed report for
  each step and every other bound 0), at `5c0d7582`, the hold run ends in 1,113 s (739,723 states) and 1,648 s
  (904,374 states). The deeper run's `hold` bound is 503 s.
- **INFRA-3585 normal.** Added the same way, the hold run does not end within 3,600 s (2,831,761 states by then).
- **The other ten plans.** TLC's hold run does not end within 1,800 s, with one failed report for each step and every
  other bound 0, for at least one text, alone, with no fixture beside it (corpus/README.md gives the states).

With `deep`'s own bounds (one refused merge for each task and one defect), the hold run with INFRA-4681 normal,
INFRA-3193 normal or INFRA-3585 normal added does not end within 3,600 s. Decision 17 of dispatch://INFRA-6551 gives
each kind of TLC run its own bound, and those bounds are on the runner (`depths.deep.exhaustive.timeouts`). Placed again
against them, as the issue's architect decided (dispatch://INFRA-6542/comment/e6b0cf90-1b92-4712-b579-2cce064d9a18), no
candidate's hold run fits the `hold` bound of 503 s.

## The root spec's requirements

Each requirement of dispatch://INFRA-3570/spec at version 37 (approved), with the actions and properties that state it,
or the gap and its reason. A gap is a part that Dispatch, GitHub, the deployment or an agent's text holds, which the
model takes as an input or leaves out.

| Root | What the model states | Actions | Properties | Gap and reason |
| --- | --- | --- | --- | --- |
| R1 (w-tasks) | A plan of tasks with needs, given at one version. The owner is the planner; a planner step is a step of type Other. | `startTask` | `startOrder` | The version given by the `legion` tool and the plan document: the model's plan is fixed at init (`PLANS`). |
| R2 (w-steps) | Steps in order, each with a role's type; steps joined by `+` share a position and run on one head. | `startTask`, `settle` | `onlyAllowedStarts` | What each step must do is the task's text, which an agent reads: no state. |
| R3 (w-roles) | The type of a role: Impl, Test, Review, Other. The types drive returns (R7), the fix (R7a), the retro's agent (R13). | `reportFailure`, `settle`, `startFix` | `attestedDone` | A role's model and prompt, the deployment's list of types, the commit of R11 and the merge check of INFRA-4192: no state of the workflow. |
| R4 (w-prompt) | A return carries every report of its group; a fix gets the reports given to it. | `settle`, `afterFix` | `oneFixPerHead` | The words an agent's task holds: text, no state. |
| R5 (w-default) | The default steps `planner implementer tester+reviewer acceptance:owner` as a plan of one task. | (`examples.qnt`) | all | Which defaults a deployment sets, and the issue that gives no plan: the model takes a plan at init. |
| R6 (w-agents) | Keys: steps with one key share one agent; an unkeyed step has its own; `owner` is the task's owner; a return keeps the step's agent; one agent does one step at a time. | `acquire`, `startFix`, `runFix` | `oneStepPerAgent` | A lost session and the fresh agent that replaces it: an agent's identity is all the model reads, and a fresh agent made no commit, so a loss only widens who may attest. |
| R7 (w-carry-out) | Pass and fail; the next step on a pass; a task done when its last step passed at its head, each attester passed at a head holding it, no fix runs or waits and CI passed; a merging task done when its merge is on main; a done task does not return; start rules; returns to the named step or the first implementation step before; a stop with the owner told; a stopped task restarts when its owner changes it; only Legion starts a step. | `pass`, `reportFailure`, `settle`, `lastDone`, `merge`, `stop`, `restart` | `attestedDone`, `doneStays`, `startOrder`, `onlyAllowedStarts`, `completion` | The counts at which Legion tells the owner and the hooks that prompt agents: notices with no effect on the state. A testing step's decision on the checks at the head (its own runs, or an earlier pass that counts, R27) is its pass or fail. |
| R7a (w-fix) | A fix after a failed CI check: when it starts, its agent, its wait, its working copy, no other push while it runs, at most one per check per head, the three ways after it, and the notice when no fix starts. | `ciReport`, `startFix`, `runFix`, `endFix`, `afterFix`, `ciNotice` | `oneFixPerHead`, `fixAlone`, `completion` | One CI check per task: several checks of one task act alike for each head. The job's log, its name and address: text. |
| R8 (w-parallel) | Tasks that need nothing of each other run at one time, each on its own head; a task starts from the joined work of what it needs. | `startTask` | `startOrder` | A join that conflicts and its repair by the first step: the model has no conflict. One pod: no state. |
| R9 (w-place) | A test or review as a task of its own that needs other tasks and attests them. | `settle`, `rejoin` | `attestedDone` | Where the test runs: the task's text. |
| R10 (w-nested) | A sub-owner in place of steps; parts under it, which need parts of the same task; its report after its parts are done and joined; a task outside needs the whole task. | `startTask`, `subReport` | `startOrder`, `attestedDone` | The sub-owner's writing of its parts at a later version: the parts are in the plan from the start and start only once the sub-owner runs. |
| R11 (w-review-range) | — | — | — | The commit a review reads from: a range of text a reviewer reads, which changes no verdict's place. |
| R12 (w-merge) | Tasks that merge by themselves: `merges`, and a top task that no task needs; a merge holds the task's work not on main; the issue done when every task is done and its checks pass. | `lastDone`, `merge`, `close` | `mergeOrder`, `closeOnlyWhenDone` | — |
| R13 (w-retro-merge) | The last step starts the merger and the retro together once every attester passed; no step between; the retro returns no work; GitHub's refusal of a merge returns the task. | `lastDone`, `merge`, `refuseMerge` | `oneRetroPerMerge`, `mergeOrder` | The production check, which no task waits for: the issue's close abstracts it (R22). The merger's retries and waits for what GitHub waits for: GitHub's. The merge of main into a task in `Merging` and its read (since version 36): the model merges the head that the last step passed, and the read ends in `merge` or `refuseMerge`. |
| R14 (w-refusal) | The refusals a plan's structure decides (`refusals` in `plan_form.qnt`): a cycle of needs, a need of another task's part, a task with steps and a sub-owner, an implementation task no step attests, an implementation task whose every attester has an implementer's key, an attester of a separate merge that needs a task waiting for that merge, two joined steps with one key. | `init` | each refusal's planted fault (`refuse-*`), and every hold property over the plans admitted | Undefined roles, unlisted models, one agent on two models' roles, and an element that names steps: the deployment's lists and the script. A step that a later version adds: the model adds no step. |
| R15 (w-guidance) | — | — | — | The texts of an owner's prompt. |
| R16 (w-change) | The owner stops a task, which ends its running steps and its parts'; a later version restarts a stopped task at its first step. | `stop`, `restart` | `restartable`, `completion` | A version that changes only the text of a running task: text, no state. A version that adds a task: the model's plan holds its tasks from the start. |
| R17 (w-records) | — | — | — | The records of each step are Dispatch's; a simulator trace names each act (`quint run --mbt`). |
| R18 (w-visible) | — | — | — | Dispatch's pages. |
| R19 (w-experiment) | The first group (the owner's plan) and the second (the default steps). | — | — | The draw, and the third group, where the owner does the whole issue in one step: outside R24 and R26 by R19's own words. |
| R20 (w-in-flight) | — | — | — | A release's effect on running issues: the model runs one rule set from start to end. |
| R21 (w-own-pod) | — | — | — | Legion reads no `SEPARATE-POD` line. |
| R22 (w-done) | The close: every task done, each check passes, no defect waits; a defect starts the next change. | `close`, `reportDefect`, `nextChange` | `closeOnlyWhenDone`, `noLostWork` | The production check, the issues beneath, and the checks that Dispatch computes after the merge: Dispatch's. The next change's own run: a new generation, out of this model. |
| R23 (w-forward) | After the last step passed, the retro and the merge return no task for a defect their role sees; it waits as a defect. | `reportDefect`, `refuseMerge` | `oneRetroPerMerge`, `doneStays` | The texts of the roles, and the count that decides a refusal later. |
| R24 (w-attest) | Which steps attest which tasks; at least one attester that made none of a task's commits; a failed attestation returns each named task to its last implementation step, once per group; a sub-owner task returns to its sub-owner, which adds a part; verdicts kept; re-runs after a return; a task that needs an attesting task starts from the head its steps passed; a task that needs an implementation task starts before it is attested; notices of a failure and of a new attested head; no done and no merge before each early input is attested at a head the task holds. | `pass`, `reportFailure`, `settle`, `rejoin`, `tellAttested`, `takeHead`, `lastDone` | `attestedDone`, `attestedMerge` | — |
| R25 (w-together) | Joined steps start on one head and return once after every report, to the earliest step the reports name. | `settle` | `onlyAllowedStarts` | Each review's own range (R11); the round count. |
| R26 (w-own-work) | No pass where its recorder made an implementation commit of the judged change; cleanup commits change no behavior; the testing step keeps only an earlier pass that counts. | `pass`, `acquire` (variant) | `noOwnPass`, `attestedDone` | The subagent that reviews a cleanup commit, and a commit that changes behavior under an attester's hand, which goes back as a failed attestation: both are the attester's choice to fail. A person's commit: the model has none. |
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
    pass late, which the model's interleaving covers, or fail and return the task. The writer's own form, a sub-owner that
    adds the waiting parts in a later version of the plan, is a later version that adds parts, which the model does not
    state (R16's row above): the corpus plan holds the parts the writer gave at its first version.
- **A check that must name the branch of each merge.** INFRA-4681 normal and INFRA-4681 speed split one issue into
  several merges, and their writers noted that the Verification document needs a version whose checks name their branches
  (root R27) before such a plan runs. Which checks a branch has is Dispatch's (R27's row above). The model states each
  task's own checks as its testing step's verdict and its CI result, so it runs these plans as written; the Verification
  version is a precondition of the run, outside the model.

## Results

The model's results are not in git. `report.md`, the document dispatch://INFRA-6542/artifact/report-md, gives for each depth
and each text each property's result with each counterexample's trace, each witness, each planted fault, the corpus
plans and the measured states and times, each with the head and the build Job it comes from. Each measured head gets a
new version of it, which names that head.
