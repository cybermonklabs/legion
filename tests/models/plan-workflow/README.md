# The plan workflow

A Quint model of the plan workflow of dispatch://INFRA-3570/spec at version 37, the version a person approved (its
requirements differ from version 32's only in R13 and R27, which add a read of a merge of main that resolved a conflict
after the last step, a step below the model's level: the R13 and R27 rows of the requirement map): an owner's plan of
tasks, their parts under sub-owners, the steps of each task and their agents, attestation, steps that run together,
returns, the fix after a failed CI check, joins, merges, the retro, the issue's close, and the owner's stop and later
version. The issue is dispatch://INFRA-6542 (requirements R1 to R7 of its spec). The model checks the approved text; a
variant, the rules the first model proposed (dispatch://INFRA-3570/comment/46a6d91d-47fc-4409-b633-b434af8a042b); a
second variant with a candidate rule for each of the three findings the first leaves (INFRA-6542 R5); a third variant,
the second with one rule in place of its rule for a return, for the break the second shows over R4's family (INFRA-6542
R5); a fourth variant, the third with one rule more, for the break the third shows over R4's family (INFRA-6542 R5); and
a corpus of fourteen real plans.

It leaves out what Dispatch, GitHub, the deployment and an agent's text hold (see "Gaps" and the requirement map):
the text of a task, roles' models and prompts, records and pages, conflicts of a join, more than one CI check per task,
the production check, the issues beneath an issue, the next change's own run, and the daemon's code. The model is not
checked against the daemon's Go code.

## Run it

R4 and R6 of the issue's spec run the model as ordinary CI jobs, each check a step that runs a checker's own command:
the fast check, `ci.yaml`'s job `model-plan-workflow`, which each pull request that changes this directory or a file of
its jobs waits for, and the deeper run, off the merge path, the model's parts of the job `formal-models-deep` of the
same shared file, which `ci.yaml`'s job of that id calls ("The deep run's parts", below). The fast check is one job of
`.github/workflows/ci-job-models.yaml`, which every model's jobs share, keyed by its caller's id: `model-plan-workflow`,
in eight legs, `checks`, `approved`, `variant`, `variant2`, `variant3`, `variant4` and `witnesses`, which run Quint, and
`gen`, which runs the generators' tests and typecheck. `gen` is a leg of this job rather than the job of a caller of its
own in `ci.yaml`, which keeps its room, about 411 bytes a caller, for other models' callers. GitHub names each leg's
check run `model-plan-workflow / model-plan-workflow (<leg>)`, the leg being the matrix's one value, and the
declarations' `test.job` names `model-plan-workflow / model-plan-workflow`, without the leg. Each check is a step whose
id is `check-<check id>`, the check id being the `<check>` of its selector `plan-workflow <check>` in
`.dispatch/spec/plan-workflow.yaml`, which begins with the leg's name: the step `check-plan-workflow-approved-hold` is
the check `plan-workflow-approved-hold`. No other step's id begins `check-`. The job's last two steps report the leg's
checks to Dispatch: `.github/scripts/model-outcomes.sh` (with `--leg plan-workflow-<leg>`) writes one line
`<check id>=<outcome>` for each check step of the leg and fails the job where a check step that ran has no check or a
check of the leg has no step, and `.github/actions/dispatch-results` writes the result of each line.

These are the legs' commands, run from the repository's root with Bun and the pinned Quint
(`.github/actions/install-model-tools/install.sh <tools dir>` installs it and prints `QUINT` and the other settings to
export; `tests/models/README.md`, "Run a model"). Each Quint step is one call of `.github/scripts/quint-check.sh` from
the model's directory, whose header says what each kind runs and passes on: Quint exits 1 for a violation and for an
error alike, so the script reads the `status` of Quint's `--out` JSON, and `hold` passes only on `ok`, `violate` only
on `violation`; on a violation it prints the trace's states and keeps the trace under `$RUNNER_TEMP/traces`. Every
simulator run has the seed `0x6542`, 2,000 samples and 30 steps, and every test run one sample. Only the TLC half of
one step runs Java.

```text
# leg gen: the generators' tests and their types
bun test tests/models/plan-workflow/gen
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
# legs approved, variant, variant2, variant3 and variant4, on the text's own module, fast_<text>.qnt: the hold
# properties together with each violate property this run keeps in the text (the table below), which must hold (ok)
../../../.github/scripts/quint-check.sh hold fast_<text>.qnt --seed 0x6542 --samples 2000 --steps 30 attestedDone \
  noOwnPass oneStepPerAgent startOrder mergeOrder doneStays noLostWork oneFixPerHead fixAlone closeOnlyWhenDone \
  restartable completionOnFixtures onlyAllowedStartsOnFixtures oneRetroPerMergeOnFixtures attestedMergeOnFixtures \
  measureDecreases <each violate property kept in the text>
# and each violate property this run breaks in the text, alone, which must break (violation)
../../../.github/scripts/quint-check.sh violate fast_<text>.qnt --seed 0x6542 --samples 2000 --steps 30 <property>
# completion in the variant, where the simulator gives ok, so TLC decides: with the settings install.sh --java prints,
# after the step "Start the pinned Apalache server" (below)
../../../.github/scripts/quint-check.sh violate fast_variant.qnt --seed 0x6542 --samples 2000 --steps 30 --tlc-fallback \
  completion
# leg witnesses: each witness's negation on the fast check's module, which must break (violation)
../../../.github/scripts/quint-check.sh violate plan_workflow.qnt --seed 0x6542 --samples 2000 --steps 30 'not(<witness>)'
```

The variant leg runs Java and the pinned Apalache server for the TLC half of
`check-plan-workflow-variant-violate-completion`: its step "Start the pinned Apalache server", whose lines are the
fixture's step of that name (`tests/models/fixture/README.md`, "Run it"), starts the server on `localhost:8822` after
the install, and Quint's transpile uses it, where a server Quint started itself would write its log into the TLA+ that
Quint prints. With `--tlc-fallback`, where the simulator gives
`ok`, the script transpiles `fast_variant.qnt` with `--invariant completion`, runs TLC's own command on it with a heap of
12G and 4 workers, passes only on TLC's exit 12, an invariant broken, and keeps TLC's trace at
`$RUNNER_TEMP/traces/fast_variant-violate-completion-tlc.json`. In a pod, which holds no JDK, it refuses with exit 2
there.

Each leg's `timeout-minutes` is its checker steps' time in an issue pod of 2 CPUs on 2026-12-07, which is about 2.5
times GitHub's runner's (106.3 s on the runner for checks the pod ran in 215 to 285 s), rounded up to the minute, and 2
minutes for the checkout and the install of Quint (3 with Java), until GitHub's own times set it again: `checks` 6, the
typechecks 63.9 s and the tests 166.2 s; `approved` 5, the hold run 46.2 s and the five violate runs 94.6 s; `variant` 9,
the hold run 34.8 s and the simulator's runs of the two it breaks 46.8 s, and 4 minutes for the TLC half of
`completion`, which no pod runs (on GitHub's runner at `16be535f` a violate run's TLC took 50.4 s at most and a
transpile 35.6 s, "The two runs", 3.6 minutes at 2.5 times); `variant2` 3, the hold run 29.9 s; `variant3` 3 (provisional
until the dispatch on the branch measures it), the hold run 33 s; `variant4` 3 (provisional until the dispatch on the
branch measures it), the hold run 44 s; `witnesses` 10, the 23 runs of 16.4 s to 23.4 s each, 432.7 s (13 s to 18 s
each, 366 s, once `variant3` joined the texts of `plan_workflow.qnt`; not measured since `variant4` joined them); `gen`
5, the tests 9.3 s and the typecheck 2.1 s, and a frozen Bun install that took 86.83 s at most in the seven days to
2026-12-03 (`.github/ci-notes/ci.md`, "The Claude Envoy frozen Bun install budget").

Which `violate` properties each text's leg breaks and which it keeps is this run's own result at its seed and bounds:

| Leg | Breaks (each alone, `violation`) | Keeps (in the hold run, `ok`) | Measured by |
| --- | --- | --- | --- |
| `approved` | `attestedMerge`, `onlyAllowedStarts`, `oneRetroPerMerge`, `completion`, `noSilentStuck` | none | the simulator on `fast_approved.qnt` in the issue pod on 2026-12-07, seed `0x6542`, 2,000 samples, 30 steps: each run alone gave `violation` |
| `variant` | `oneRetroPerMerge`, `completion` | `attestedMerge`, `onlyAllowedStarts`, `noSilentStuck` | the simulator on `fast_variant.qnt`, the same seed and bounds: `oneRetroPerMerge` gave `violation`, the three kept ones `ok` each alone and `ok` with the hold properties; `completion` gave `ok` there (and at 10,000 samples), and TLC breaks it on the setup `done-target-restart-variant` (dispatch://INFRA-6542/artifact/report-md@v3, "ci, variant"), so its step passes `--tlc-fallback`, and passes only on TLC's exit 12 where the simulator gives `ok` |
| `variant2` | none | `attestedMerge`, `onlyAllowedStarts`, `oneRetroPerMerge`, `completion`, `noSilentStuck` | the simulator on `fast_variant2.qnt`, the same seed and bounds: each gave `ok` alone and with the hold properties |
| `variant3` | none | `attestedMerge`, `onlyAllowedStarts`, `oneRetroPerMerge`, `completion`, `noSilentStuck` | the simulator on `fast_variant3.qnt`, the same seed and bounds, in the issue pod on 2026-12-07: the hold run of the 16 `hold` properties with the five gave `ok` (33 s), and each of the five alone gave `ok` (25 s to 32 s each); `ok` is a sample with no trace, not a proof that none exists |
| `variant4` | none | `attestedMerge`, `onlyAllowedStarts`, `oneRetroPerMerge`, `completion`, `noSilentStuck` | the simulator on `fast_variant4.qnt`, the same seed and bounds, in the issue pod on 2026-12-07: the hold run of the 16 `hold` properties with the five gave `ok` (44 s), and each of the five alone gave `ok` (28 s to 31 s each); `ok` is a sample with no trace, not a proof that none exists |

Each of the 23 witnesses is reached in the simulator.

The generated files are written into the model's directory, and gen/'s tests fail when a committed file differs: the
corpus plans' modules, the plan families of `plans/`, and the per-text modules (`fast_<text>.qnt`, `deep_<text>.qnt`,
`sim_deep_<text>.qnt`, `family_1232_<text>.qnt` and `corpus_INFRA_<n>_normal_<text>.qnt`), which `gen/texts.ts` writes
from one place, each property of them by its name from `SHARD_HOLDS` and `VIOLATES` of `gen/families.ts`, and the
fast modules' weights from `plan_workflow.qnt`'s `WEIGHTS`:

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

The deep run is the model's 57 parts, each a leg of the job `formal-models-deep` of
`.github/workflows/ci-job-models.yaml`, which every model's deep parts share, keyed by its caller's id. `ci.yaml`'s job of
that id runs it on the daily schedule and on a deep dispatch, `gh workflow run ci.yaml --ref <branch> -f
formal-models-deep=true -f formal-models-models=plan-workflow`, and no merge waits for it. GitHub names each leg's check
run `formal-models-deep / formal-models-deep (<part>)`, the part being the matrix's one value. A part's name is
`plan-workflow-setups-<text>`, `plan-workflow-shard-<text>-<shard>`, `plan-workflow-corpus-<plan>-<text>` or
`plan-workflow-simulator-<text>`: the leg's step "Read the plan-workflow part's kind, text, shard, plan and
properties" reads them off it into the environment (`KIND`, `TEXT`, `SHARD`, `PLAN`) for the steps after it, with the
model id, the leg (`plan-workflow-<kind>`) and the suffix of the leg's check ids (`OUTCOMES_MODEL`, `OUTCOMES_LEG` and
`OUTCOMES_SUFFIX`) for its outcomes step, and leaves `KIND` empty where the install failed, so that each check step,
which tests it, reads `skipped` there. The job's matrix includes the 57 parts where its `models` input is empty or names
`plan-workflow`, by the test that its `exclude` entries apply to the other models' parts: 57 such entries would take
the file past the 64,000 bytes that `.github/scripts/check-workflow-files.sh` allows. Each text runs in each kind of
part, `variant3` and `variant4` too (INFRA-6542 R4 and R5;
dispatch://INFRA-6542/comment/f20ae85b-9c89-4082-bba1-ad4919a64f82;
dispatch://INFRA-6542/comment/33678eaa-e7a5-40f2-ac86-2c18e98e35ee), and the shards run two texts of the five. The
parts:

- **setups**, one leg for each text: TLC on `deep_<text>.qnt`, which is `deep.qnt` with `TEXTS` and `SETUPS` cut to
  the text, then on `family_1232_<text>.qnt`, INFRA-1232 normal alone at the family's bounds (bound as a shard's main
  module is, through `shardMainImports` of `gen/families.ts`: one failed report for each step, every other count 0,
  the scope `chains+uncoded`, no setup and no witness). A `violate` property counts as broken over the family only by a
  counterexample on a plan of the family at those bounds, and INFRA-1232 normal is one, so each break of this run is a
  break of the family; a trace at the wider bounds of `deep_<text>.qnt` is a result of its own, at its own bounds.
  Then each break over the family in the text gets a run of its own: TLC on `shards/<plan>_<text>.qnt`, the plan that
  breaks it alone at the family's bounds and reduction, bound as a shard is, with the property alone
  (dispatch://INFRA-6542/comment/5abb9447-e33d-47e4-89b6-6ef4b6a0fbee;
  dispatch://INFRA-6542/comment/595d3360-b040-404e-a182-c154aad99b9b). Today's breaks are `onlyAllowedStarts` on `p662`
  and `noSilentStuck` on `p6406` in `approved`, `onlyAllowedStarts` and `completion` on `p6031` in `variant` and in
  `variant2`, and `completion` on `p6031` in `variant3` (the table below). The leg writes each plan's module before its runs with the family-plan command, `bun
  tests/models/plan-workflow/gen/families.ts plan ci_shape_1232 16 <plan> <text>`, which writes the shard file that
  holds the plan, `shards/plans_<shard>.qnt`, as the `shards` command does, and the main module
  `shards/<plan>_<text>.qnt`: the plan alone (`PLANS = [shard::p<n>]`), the text alone, `REDUCE_CHAINS_UNCODED`,
  `K = 1` and every other count 0, `SETUPS = List()` and `WITNESS_FLAGS = false`, with each of the 16 `hold` properties
  and each of the five `violate` properties by its name, so that a step can name any of them. **The guard:** a plan's
  id is its place in the generator's output, so a change to the generator could give `p6031` to another plan without
  a sign. Before it writes anything, the command checks the plan against its committed shape in `gen/plan-shapes.json`
  (the plan's value in Quint but its name: each task's parent, sub-owner, needs, `merges` and attests, and each step's
  task, role, agent and place), and where they differ it fails, naming the plan id, the first place where they differ
  and both shapes; it refuses a plan id with no committed shape and a text that is none of the five. The shapes of
  `p662`, `p6406` and `p6031` were written once from the generator's output at `7fbb5e3a`, today's plans, which the
  shard runs measured; `gen/families.test.ts` checks that the command writes each of them as its shape, and that a
  shape that differs in one field fails, naming the plan.
- **shard**, 32 legs: shard 0 to 15 of `ci_shape_1232` in 16, in `approved` and in `variant4` (`SHARD_TEXTS` of
  `gen/families.ts`; `variant3` took the place of `variant2`, whose 16 shards are measured below, and `variant4` takes
  the place of `variant3`), each written by the leg before its one TLC run on `shards/<text>_<shard>.qnt`.
- **corpus**, fifteen legs: INFRA-4681 normal, INFRA-3193 normal and INFRA-3585 normal, the corpus plans other than
  INFRA-1232 normal whose TLC run of the `hold` properties alone ended in each text measured (corpus README, "The modules
  that check each plan", and the table below), in each text: TLC on `corpus_INFRA_<n>_normal_<text>.qnt`, the plan
  alone at the family's bounds, bound as a shard's main module is (`gen/texts.ts`).
- **simulator**, one leg for each text: Quint's simulator on `sim_deep_<text>.qnt`, which is `sim_deep.qnt` with
  `TEXTS` and `SETUPS` cut to the text, at seed `0x6542`, 2,000 samples and 60 steps, the bounds of the deep
  simulator's run of `sim_deep.qnt` at `16be535f` (the manifest entry's `depths.deep.simulate`).

Each part runs, for each text it checks, one run of the 16 `hold` properties with the `violate` properties that the
part keeps there, which must hold, and only in the setups' and the simulator's parts, one run of each `violate` property
that the part breaks there, alone, which must break, and in the setups' part one run of each break over the family on
its plan, which must break; a shard and a corpus part run no property alone. Each list of properties is in one place:
the `env:` of that step (`HOLDS`, and `DEEP_KEEPS`, `FAMILY_KEEPS`, `CORPUS_KEEPS` and
`SIM_KEEPS`, each a JSON map from the text to what the part keeps in it), which writes each list for the part's text
into the environment of the steps after it. They are not the job's `env:`, which would reach the go command of the
airlock's fuzz part that the job's gate pins whole (`.github/scripts/check-ci-filters.sh`, rule 5). For a shard,
`SHARD_HOLDS` and `SHARD_KEEPS` of `gen/families.ts` are the lists, which the shard's main module declares and its step
passes whole, and the step writes none of the maps' lists. Each violate step runs where its part's list keeps no such
property; one that the list skips is no check of the part, which the outcomes step passes over. Each leg's
`timeout-minutes` is provisional until a deep dispatch on the issue's branch measures each part: 360, GitHub's limit
for a job, for a TLC part (a run of one shard of `variant4` took TLC up to 6,694 s, about 112 minutes, in a build Job of
4 CPUs), and 60 for the simulator's.
`plan-workflow-corpus-INFRA-3585-normal-variant` takes 360 for another
reason, which the job's map names it for: its TLC run took 18,132.3 s in a build Job, about 13,200 to 14,300 s on
GitHub's runner, which takes 0.73 to 0.79 of a build Job's time (dispatch://INFRA-6542/spec at version 26, Design), and
a part whose doubled time passes GitHub's 6-hour limit for a job takes the limit itself
(dispatch://INFRA-6542/comment/ed03ce48-481d-459c-9428-c151ae7016ee), about 1.5 times its time there.

Each TLC step is one call of the `tlc` kind of `.github/scripts/quint-check.sh`, TLC's own command: it transpiles the
main module once (`quint compile --target=tlaplus --main <module> --invariant true`) through the pinned Apalache server
that the leg's step "Start the pinned Apalache server" starts before the TLC steps, writes a wrapper and its `.cfg` with
one `INVARIANT` line for each property, so that TLC names the property that broke, and runs Apalache's TLC with
`-deadlock` and `-dumpTrace json <trace file>`, with a heap of 12G and 4 workers. It passes only on TLC's exit status 0
for `hold` and 12 (an invariant broken) for `violation`; any other status fails, and the script names it. On a violation
the trace is in the log and in the trace file that the command names under `$RUNNER_TEMP/traces`; a simulator step
keeps its trace in that directory too, by module, property and seed (the script's header). The leg's last upload keeps
the directory as the artifact `trace-<part>-<attempt>`, so a leg's broken checks are one artifact, a file for each. The
`tlc` kind runs only with the settings that `install.sh --java <tools dir>` prints, in CI or in a build Job; in a
development pod, which holds no JDK, it refuses with exit 2. These are the parts' commands, from the model's directory:

```text
# part setups: the one run of deep_<text>.qnt, which must hold, then each violate property it breaks, alone
../../../.github/scripts/quint-check.sh tlc hold deep_<text>.qnt "$RUNNER_TEMP/traces/deep-hold-<text>.json" \
  attestedDone noOwnPass oneStepPerAgent startOrder mergeOrder doneStays noLostWork oneFixPerHead fixAlone \
  closeOnlyWhenDone restartable completionOnFixtures onlyAllowedStartsOnFixtures oneRetroPerMergeOnFixtures \
  attestedMergeOnFixtures measureDecreases <each violate property kept in the text>
../../../.github/scripts/quint-check.sh tlc violation deep_<text>.qnt \
  "$RUNNER_TEMP/traces/deep-violate-<text>-<property>.json" <property>
# and the same at the family's bounds
../../../.github/scripts/quint-check.sh tlc hold family_1232_<text>.qnt "$RUNNER_TEMP/traces/family-hold-<text>.json" \
  <the 16 hold properties> <each violate property kept in the text>
../../../.github/scripts/quint-check.sh tlc violation family_1232_<text>.qnt \
  "$RUNNER_TEMP/traces/family-violate-<text>-<property>.json" <property>
# and each break over the family in the text, on its plan alone: write the plan's module, which fails where the plan
# differs from its committed shape, then the property alone, which must break
bun gen/families.ts plan ci_shape_1232 16 <plan> <text>
../../../.github/scripts/quint-check.sh tlc violation shards/<plan>_<text>.qnt \
  "$RUNNER_TEMP/traces/plan-violate-<text>-<plan>-<property>.json" <property>
# part shard: write the shard, then one run of every property its main module declares
bun gen/families.ts shards ci_shape_1232 16 <shard>
module=shards/<text>_<shard>.qnt
mapfile -t properties < <(sed -n 's/^  val \([A-Za-z]*\) = wf::.*/\1/p' "$module")
../../../.github/scripts/quint-check.sh tlc hold "$module" "$RUNNER_TEMP/traces/shard-<text>-<shard>.json" \
  "${properties[@]}"
# part corpus: one run, which must hold
../../../.github/scripts/quint-check.sh tlc hold corpus_INFRA_<n>_normal_<text>.qnt \
  "$RUNNER_TEMP/traces/corpus-INFRA-<n>-normal-<text>.json" <the 16 hold properties> <each violate property kept>
# part simulator: the one run, which must give ok, then each violate property it breaks, alone, which must give violation
../../../.github/scripts/quint-check.sh hold sim_deep_<text>.qnt --seed 0x6542 --samples 2000 --steps 60 \
  <the 16 hold properties> <each violate property kept in the text>
../../../.github/scripts/quint-check.sh violate sim_deep_<text>.qnt --seed 0x6542 --samples 2000 --steps 60 <property>
```

Which `violate` properties each part breaks and keeps in each text is that run's own result at its bounds (the shards'
and the corpus' by the rule of dispatch://INFRA-6542/spec at version 26, Design, R6):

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
| setups, `shards/p662_approved.qnt` | `approved` | `onlyAllowedStarts` | none: the module's runs are its breaks alone | the break over the family: TLC on the approved text's shards (dispatch://INFRA-6542/comment/189817be-5b75-4d8e-9c3f-251477967bfe); TLC on the plan alone: not measured yet |
| setups, `shards/p6406_approved.qnt` | `approved` | `noSilentStuck` | none, as above | as above |
| setups, `shards/p6031_variant.qnt` | `variant` | `onlyAllowedStarts`, `completion` | none, as above | TLC on `p6031` alone, build Job `infra6542-v1p-tcg5r` from the throwaway commit `b2580aad` (11,979 states; finding 9): `onlyAllowedStarts` broke in 9 states and `completion` in 35 states |
| setups, `shards/p6031_variant2.qnt` | `variant2` | `onlyAllowedStarts`, `completion` | none, as above | the breaks over the family: TLC on shard 15 of `variant2`, over 405,029 and 951,005 states (finding 8; dispatch://INFRA-6542/comment/189817be-5b75-4d8e-9c3f-251477967bfe), and the simulator on the plan alone broke `onlyAllowedStarts` ("Findings"); TLC on the plan alone: not measured yet |
| setups, `shards/p6031_variant3.qnt` | `variant3` | `completion` | none, as above | TLC on `p6031` alone, build Job `infra6542-v3p-v5bnf` from the throwaway commit `ec2cbc23` (finding 9): `completion` broke in a trace of 41 states over 7,901 distinct states |
| shard, `shards/approved_<n>.qnt` | `approved` | none alone | `attestedMerge`, `oneRetroPerMerge` | TLC, exhaustive, in build Jobs of 4 CPUs from the throwaway commit `55d12270`: each of the 16 shards held this list with the 16 `hold` properties, over 940,673 to 1,532,016 states in 1,107.8 s to 3,154.4 s (dispatch://INFRA-6542/comment/0a48321f-57d2-456c-8d21-048488487f66); the family's plan `p662` breaks `onlyAllowedStarts` and `p6406` breaks `noSilentStuck` (dispatch://INFRA-6542/comment/189817be-5b75-4d8e-9c3f-251477967bfe). Each shard's one run checks the list that `SHARD_KEEPS` of `gen/families.ts` names for the text |
| shard, `shards/variant4_<n>.qnt` | `variant4` | none alone | `attestedMerge`, `onlyAllowedStarts`, `oneRetroPerMerge`, `completion`, `noSilentStuck` | TLC, exhaustive, in build Jobs of 4 CPUs from the throwaway commit `55186869`, 2026-12-07: the one run of the 16 `hold` properties with `attestedMerge`, `oneRetroPerMerge` and `noSilentStuck` held on each of the 16 shards, over 1,728,408 to 3,271,988 distinct states, in 1,320 s to 6,428 s (Jobs `infra6542-v4s<n>-*`). `onlyAllowedStarts` alone held on each of the 16 shards, in 1,286 s to 6,460 s, and `completion` alone held on each of the 16, in 1,596 s to 6,694 s (Jobs `infra6542-v4o<n>-*`). Each such run checked the same states as its shard's kept-list run. So `SHARD_KEEPS` of `gen/families.ts` names all five for `variant4`, the measured list (dispatch://INFRA-6542/comment/661749b1-ed35-41ef-b811-2ad8bcc7ed89). `variant4` takes the place of `variant3` (`SHARD_TEXTS`), in which `p6031` breaks `completion` (finding 9). The 16 shards of `variant3` were measured before `variant4` took its place, from the throwaway commits `ec2cbc23` (kept list) and `75401983` (one property alone). The 16 `hold` properties with `attestedMerge`, `oneRetroPerMerge` and `noSilentStuck` held on each of the 16, over 1,860,108 to 3,742,241 distinct states, in 1,750 s to 5,362 s. `onlyAllowedStarts` alone held on each of the 16, in 1,932 s to 4,935 s. `completion` alone broke on each of the 16, each time on a plan of that shard, in traces of 29 or 30 states, after 786,608 to 1,003,747 distinct states, in 880 s to 1,445 s. The last state of each trace has the shape of finding 9 (dispatch://INFRA-6542/comment/902aafcd-9969-4018-9b2c-574013b60602). The 16 shards of `variant2` held `attestedMerge`, `oneRetroPerMerge` and `noSilentStuck` with the 16 `hold` properties in TLC, in build Jobs of 4 CPUs from the throwaway commit `c148bbc1`, over 1,860,108 to 3,760,945 states in 1,991.5 s to 5,983.5 s (dispatch://INFRA-6542/comment/0a48321f-57d2-456c-8d21-048488487f66), where `p6031` breaks `onlyAllowedStarts` and `completion` (finding 8) |
| corpus, `corpus_INFRA_4681_normal_approved.qnt`, `corpus_INFRA_3193_normal_approved.qnt`, `corpus_INFRA_3585_normal_approved.qnt` | `approved` | none alone | none | the text's kept set ("Findings"), which a corpus part keeps; TLC's run of the `hold` properties held on each plan alone (corpus README); on INFRA-3585 normal, the 16 `hold` properties held over 903,040 states in 885.7 s in TLC on a build Job of 4 CPUs, `infra6542-m3585n-approved-xqp7k`, from the throwaway commit `89909839` |
| corpus, `corpus_INFRA_4681_normal_variant.qnt`, `corpus_INFRA_3193_normal_variant.qnt`, `corpus_INFRA_3585_normal_variant.qnt` | `variant` | none alone | `attestedMerge`, `noSilentStuck` | as above; on INFRA-3585 normal, over 12,616,586 states in 18,132.3 s, build Job `infra6542-m3585n-variant-2qhhq`. So its leg's `timeout-minutes` is 360, GitHub's limit for a job: GitHub's runner takes 0.73 to 0.79 of a build Job's time (dispatch://INFRA-6542/spec at version 26, Design), about 13,200 to 14,300 s here, and a part whose doubled time passes 6 hours takes the limit itself, about 1.5 times its time (dispatch://INFRA-6542/comment/ed03ce48-481d-459c-9428-c151ae7016ee) |
| corpus, `corpus_INFRA_4681_normal_variant2.qnt`, `corpus_INFRA_3193_normal_variant2.qnt`, `corpus_INFRA_3585_normal_variant2.qnt` | `variant2` | none alone | `attestedMerge`, `onlyAllowedStarts`, `oneRetroPerMerge`, `completion`, `noSilentStuck` | as above; on INFRA-3585 normal, over 12,616,586 states in 11,276.7 s, build Job `infra6542-m3585n-variant2-bcdd4` |
| corpus, `corpus_INFRA_4681_normal_variant3.qnt`, `corpus_INFRA_3193_normal_variant3.qnt` | `variant3` | none alone | `attestedMerge`, `onlyAllowedStarts`, `oneRetroPerMerge`, `completion`, `noSilentStuck` | TLC from the throwaway commit `55186869`: INFRA-4681 normal held all 21 properties over 309,620 states in 1,066 s (build Job `infra6542-cq-infra4681n-variant3-4shmg`); INFRA-3193 normal held all 21 over 462,727 states in 551 s (build Job `infra6542-cq-infra3193n-variant3-w2h84`) |
| corpus, `corpus_INFRA_3585_normal_variant3.qnt` | `variant3` | none alone | not measured yet (`CORPUS_KEEPS` holds all five until its build Job ends) | TLC: not measured yet |
| corpus, `corpus_INFRA_4681_normal_variant4.qnt`, `corpus_INFRA_3193_normal_variant4.qnt` | `variant4` | none alone | `attestedMerge`, `onlyAllowedStarts`, `oneRetroPerMerge`, `completion`, `noSilentStuck` | TLC from the throwaway commit `55186869`: INFRA-4681 normal held all 21 properties over 309,620 states in 1,023 s (build Job `infra6542-cq-infra4681n-variant4-rrrb9`); INFRA-3193 normal held all 21 over 462,727 states in 1,998 s (build Job `infra6542-cq-infra3193n-variant4-fzkl7`) |
| corpus, `corpus_INFRA_3585_normal_variant4.qnt` | `variant4` | none alone | not measured yet (`CORPUS_KEEPS` holds all five until its build Job ends) | TLC: not measured yet |
| simulator, `sim_deep_approved.qnt` | `approved` | `attestedMerge`, `onlyAllowedStarts`, `oneRetroPerMerge`, `completion`, `noSilentStuck` | none | provisional, as the setups' part |
| simulator, `sim_deep_variant.qnt` | `variant` | `onlyAllowedStarts`, `oneRetroPerMerge`, `completion` | `attestedMerge`, `noSilentStuck` | provisional, as above |
| simulator, `sim_deep_variant2.qnt` | `variant2` | none | `attestedMerge`, `onlyAllowedStarts`, `oneRetroPerMerge`, `completion`, `noSilentStuck` | provisional, as above |
| simulator, `sim_deep_variant3.qnt` | `variant3` | none | `attestedMerge`, `onlyAllowedStarts`, `oneRetroPerMerge`, `completion`, `noSilentStuck` | the simulator on `sim_deep_variant3.qnt` in the issue pod on 2026-12-07, seed `0x6542`, 2,000 samples, 60 steps: the hold run of the 16 `hold` properties with the five gave `ok` (121 s), and each of the five alone gave `ok` (107 s to 118 s each); `ok` is a sample with no trace, not a proof that none exists |
| simulator, `sim_deep_variant4.qnt` | `variant4` | none | `attestedMerge`, `onlyAllowedStarts`, `oneRetroPerMerge`, `completion`, `noSilentStuck` | the simulator on `sim_deep_variant4.qnt` in the issue pod on 2026-12-07, seed `0x6542`, 2,000 samples, 60 steps: the hold run of the 16 `hold` properties with the five gave `ok` (115 s), and each of the five alone gave `ok` (106 s to 113 s each); `ok` is a sample with no trace, not a proof that none exists |

Each part's name and the check ids its outcomes step reports, the `<check>` of the selector `plan-workflow <check>`:
each is the id of a check step of the part without `check-`, with the suffix that the part's name gives appended. The
steps are `check-plan-workflow-setups-deep-hold`, `check-plan-workflow-setups-deep-violate-<property>`,
`check-plan-workflow-setups-family-hold`, `check-plan-workflow-setups-family-violate-completion`,
`check-plan-workflow-setups-plan<n>-violate-<property>`, `check-plan-workflow-shard`, `check-plan-workflow-corpus`,
`check-plan-workflow-simulator-hold` and `check-plan-workflow-simulator-violate-<property>`, each `<property>` in lower
case with a `-` between its words (`only-allowed-starts`). The suffix is `-<text>` for the setups and the simulator,
`-<text>-shard<n>` for a shard, and `-<plan>-<text>` for a corpus part, the plan in lower case with its digits joined to
the word before them (`infra4681-normal`):

| Part | Check ids |
| --- | --- |
| `plan-workflow-setups-approved` | `plan-workflow-setups-deep-hold-approved`, `plan-workflow-setups-deep-violate-attested-merge-approved`, `plan-workflow-setups-deep-violate-only-allowed-starts-approved`, `plan-workflow-setups-deep-violate-one-retro-per-merge-approved`, `plan-workflow-setups-deep-violate-completion-approved`, `plan-workflow-setups-deep-violate-no-silent-stuck-approved`, `plan-workflow-setups-family-hold-approved`, `plan-workflow-setups-family-violate-completion-approved`, `plan-workflow-setups-plan662-violate-only-allowed-starts-approved`, `plan-workflow-setups-plan6406-violate-no-silent-stuck-approved` |
| `plan-workflow-setups-variant` | `plan-workflow-setups-deep-hold-variant`, `plan-workflow-setups-deep-violate-one-retro-per-merge-variant`, `plan-workflow-setups-deep-violate-completion-variant`, `plan-workflow-setups-family-hold-variant`, `plan-workflow-setups-plan6031-violate-only-allowed-starts-variant`, `plan-workflow-setups-plan6031-violate-completion-variant` |
| `plan-workflow-setups-variant2` | `plan-workflow-setups-deep-hold-variant2`, `plan-workflow-setups-family-hold-variant2`, `plan-workflow-setups-plan6031-violate-only-allowed-starts-variant2`, `plan-workflow-setups-plan6031-violate-completion-variant2` |
| `plan-workflow-setups-variant3` | `plan-workflow-setups-deep-hold-variant3`, `plan-workflow-setups-deep-violate-completion-variant3`, `plan-workflow-setups-family-hold-variant3`, `plan-workflow-setups-plan6031-violate-completion-variant3` |
| `plan-workflow-setups-variant4` | `plan-workflow-setups-deep-hold-variant4`, `plan-workflow-setups-family-hold-variant4` |
| `plan-workflow-shard-approved-<n>`, for each n of 0 to 15 | `plan-workflow-shard-approved-shard<n>` |
| `plan-workflow-shard-variant4-<n>`, for each n of 0 to 15 | `plan-workflow-shard-variant4-shard<n>` |
| `plan-workflow-corpus-INFRA-4681-normal-<text>`, for each text | `plan-workflow-corpus-infra4681-normal-approved`, `plan-workflow-corpus-infra4681-normal-variant`, `plan-workflow-corpus-infra4681-normal-variant2`, `plan-workflow-corpus-infra4681-normal-variant3`, `plan-workflow-corpus-infra4681-normal-variant4` |
| `plan-workflow-corpus-INFRA-3193-normal-<text>`, for each text | `plan-workflow-corpus-infra3193-normal-approved`, `plan-workflow-corpus-infra3193-normal-variant`, `plan-workflow-corpus-infra3193-normal-variant2`, `plan-workflow-corpus-infra3193-normal-variant3`, `plan-workflow-corpus-infra3193-normal-variant4` |
| `plan-workflow-corpus-INFRA-3585-normal-<text>`, for each text | `plan-workflow-corpus-infra3585-normal-approved`, `plan-workflow-corpus-infra3585-normal-variant`, `plan-workflow-corpus-infra3585-normal-variant2`, `plan-workflow-corpus-infra3585-normal-variant3`, `plan-workflow-corpus-infra3585-normal-variant4` |
| `plan-workflow-simulator-approved` | `plan-workflow-simulator-hold-approved`, `plan-workflow-simulator-violate-attested-merge-approved`, `plan-workflow-simulator-violate-only-allowed-starts-approved`, `plan-workflow-simulator-violate-one-retro-per-merge-approved`, `plan-workflow-simulator-violate-completion-approved`, `plan-workflow-simulator-violate-no-silent-stuck-approved` |
| `plan-workflow-simulator-variant` | `plan-workflow-simulator-hold-variant`, `plan-workflow-simulator-violate-only-allowed-starts-variant`, `plan-workflow-simulator-violate-one-retro-per-merge-variant`, `plan-workflow-simulator-violate-completion-variant` |
| `plan-workflow-simulator-variant2` | `plan-workflow-simulator-hold-variant2` |
| `plan-workflow-simulator-variant3` | `plan-workflow-simulator-hold-variant3` |
| `plan-workflow-simulator-variant4` | `plan-workflow-simulator-hold-variant4` |

### The modules of R4's two runs

| R4's run | Module | Its setups |
| --- | --- | --- |
| the fast check, the only model check a merge waits for | `plan_workflow.qnt`, module `plan_workflow` (its typecheck and the witnesses), and `fast_approved.qnt`, `fast_variant.qnt`, `fast_variant2.qnt`, `fast_variant3.qnt` and `fast_variant4.qnt` (the hold and violate runs of each text), each `plan_workflow` with `TEXTS` and `SETUPS` cut to its one text | the five texts over the setups of `examples.qnt` (`FIXTURES` and `WITNESSES`), each with its own bounds, and the corpus plan INFRA-1232 normal (three tasks, five steps) with one failed report for each step and no other act of the environment or the owner; every move of Legion runs to quiescence (the scope `all`, see "Reductions") |
| the deeper run, exhaustive | `deep.qnt`, module `deep` (its typecheck), and `deep_approved.qnt`, `deep_variant.qnt`, `deep_variant2.qnt`, `deep_variant3.qnt` and `deep_variant4.qnt` (the setups' part's TLC runs of each text), each `deep` with `TEXTS` and `SETUPS` cut to its one text | as `plan_workflow`, with one refused merge for each task and one defect on INFRA-1232 normal, and only the daemon's one-transaction chains and the moves with no daemon code yet run to quiescence (the scope `chains+uncoded`, which the daemon's future code must keep, see "Reductions"); INFRA-1232 normal alone at the family's bounds (`family_1232_<text>.qnt`); each plan of the family that breaks a `violate` property, alone at the family's bounds (`shards/<plan>_<text>.qnt`, which `gen/families.ts plan` writes); the shards of the family `ci_shape_1232` (see "The two runs"); and INFRA-4681 normal, INFRA-3193 normal and INFRA-3585 normal each alone at the family's bounds (`corpus_INFRA_<n>_normal_<text>.qnt`) |
| the deeper run, simulator, twelve tasks and three levels of parts | `sim_deep.qnt`, module `sim_deep` (its typecheck), and `sim_deep_approved.qnt`, `sim_deep_variant.qnt`, `sim_deep_variant2.qnt`, `sim_deep_variant3.qnt` and `sim_deep_variant4.qnt` (the simulator's part's runs of each text), each `sim_deep` with `TEXTS` and `SETUPS` cut to its one text | every interleaving, every bound 1: the example plans of `examples.qnt`, every corpus plan and the 20 plans of `plans/sim12.qnt` (each with twelve tasks of steps and 24 steps, under sub-owners in up to three levels; a seeded sample: Quint typechecks the plans of a module at each start, and the 200 plans an earlier sample held cost about five minutes of each start in the pod), with the setups |

## Files

| File | What it holds |
| --- | --- |
| `plan_form.qnt` | The plan's types, everything derived from a plan, the refusals of root R14, and the shape count. |
| `workflow.qnt` | The state machine: constants, state, actions, rules (`RULES`), monitors, properties and witnesses. No instance. |
| `examples.qnt` | Hand-written plans: the root spec's two examples, the default steps, nested plans, the first model's small cases, plan `p6031` of the family `ci_shape_1232` (`returnsTogether`, findings 8 and 9, apart from `examplePlans`, which `sim_deep.qnt` runs under each text), and the setups `FIXTURES` (the fixture each planted fault runs from, and the two of finding 7) and `WITNESSES`. |
| `plan_workflow.qnt`, `deep.qnt`, `sim_deep.qnt` | The three main modules, each alone in its file (`quint verify` writes every module of its file into one string). |
| `fast_approved.qnt`, `fast_variant.qnt`, `fast_variant2.qnt`, `fast_variant3.qnt`, `fast_variant4.qnt` | The fast check's module of each text alone: `plan_workflow.qnt` with `TEXTS` and `SETUPS` cut to that text, on which its hold run and its violate runs check that text's plans and setups only (see "Run it"). `gen/texts.ts` writes it, as each per-text module below. |
| `deep_approved.qnt`, `deep_variant.qnt`, `deep_variant2.qnt`, `deep_variant3.qnt`, `deep_variant4.qnt` | The deep run's setups part, one module for each text: `deep.qnt` with `TEXTS` and `SETUPS` cut to that text, every other binding as `deep.qnt` has it (see "The deep run's parts"). |
| `family_1232_approved.qnt`, `family_1232_variant.qnt`, `family_1232_variant2.qnt`, `family_1232_variant3.qnt`, `family_1232_variant4.qnt` | The setups part's run at the family's bounds, one module for each text: INFRA-1232 normal alone, bound as a shard's main module of `ci_shape_1232` is, so that each break of it is a break of the family. |
| `corpus_INFRA_4681_normal_<text>.qnt`, `corpus_INFRA_3193_normal_<text>.qnt`, `corpus_INFRA_3585_normal_<text>.qnt` | The deep run's corpus parts, one module for each plan and text (fifteen): the corpus plan alone, with one failed report for each step, every other count 0 and the scope `chains+uncoded`, no setup and no witness. |
| `sim_deep_approved.qnt`, `sim_deep_variant.qnt`, `sim_deep_variant2.qnt`, `sim_deep_variant3.qnt`, `sim_deep_variant4.qnt` | The deep run's simulator part, one module for each text: `sim_deep.qnt` with `TEXTS` and `SETUPS` cut to that text, every other binding as `sim_deep.qnt` has it. |
| `faults_deep_test.qnt` | `quint test`: one fixed-action test for each planted fault that breaks a property but `v-late-defect`, from its fixture under the deeper run's reading of the reduction (`chains+uncoded`), checking that `enabledWork` offers every act (see "Rules and planted faults"). |
| `workflow_test.qnt`, `faults_test.qnt` | `quint test`: the plan form, each witness and each finding by fixed actions, and each planted fault by fixed actions, unreduced and reduced; and an act that the reduction's two scopes tell apart (`reduceScopeTest`). |
| `corpus/` | The corpus of real plans, with its own README. |
| `plans/` | Generated plan families (`gen/families.ts`). |
| `shards/` | One shard of a plan family, which `gen/families.ts shards <family> <count> <shard>` writes at run time: the plans i of the family with i mod count = shard in `plans_<shard>.qnt`, and the main modules `approved_<shard>.qnt` and `variant4_<shard>.qnt`, which declare the `hold` properties and the `violate` properties the family keeps in the text (`SHARD_HOLDS` and `SHARD_KEEPS` of `gen/families.ts`), which the deep run's shard part checks in one TLC run (see "The deep run's parts"). And one plan of a family alone, which `gen/families.ts plan <family> <count> <plan> <text>` writes at run time, once the plan is the plan of its committed shape: the plans of its shard in `plans_<shard>.qnt`, and the main module `<plan>_<text>.qnt`, which declares every `hold` and every `violate` property, for the setups part's run of each break over the family on its plan. Not committed (`.gitignore`): a shard of `ci_shape_1232` of 16 is about 888 KB of Quint, 14 MB for all 16, so the deeper run writes the shard it checks before its TLC run (dispatch://INFRA-6542/comment/5f011539-c026-4488-af3a-373acabd7163). |
| `gen/` | The scripts that write every generated file, and their tests (`bun test`). |
| `gen/plan-shapes.json` | The committed shape of each plan of a family that `gen/families.ts plan` writes (`p662`, `p6406` and `p6031` of `ci_shape_1232`), by family and plan id: the plan's value in Quint but its name, written once from the generator's output at `7fbb5e3a`. The command fails where the plan that an id names differs from it (see "The deep run's parts"). |
| `gen/faults.ts` | The catalog of the planted faults, which `gen/faults.test.ts` holds to `workflow.qnt` and to the fixed-action tests (see "Rules and planted faults"). |
| `gen/texts.ts` | The writer of the 35 per-text modules above, from one place, which `gen/texts.test.ts` holds to the committed files. |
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

## The five texts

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
- `variant2`: the variant, with each of its rules and refusals (`useVariant` holds for it), and a candidate rule for
  each of the three findings that the variant keeps (findings 1, 2 and 6 below), so that a person can decide the root's
  rules on evidence (INFRA-6542 R5). `variant2`, `variant3` and `variant4` apply the last two (`useVariant2`), and only
  `variant2` the first:
  - `v2-return-earlier` (finding 1): a failed attestation returns its task to the last implementation step at or before
    the failed step (where an implementation step runs together with the failed step, to their group, R25). Where
    there is none (a red test first, plan `stale`), the failure returns nothing: the task goes on to its next group,
    the step loses its pass, and it runs again after the implementation (`confirm`), so a later attestation must pass.
  - `v2-retro-once` (finding 2): a task's retro starts once; a later pass of its last step, after GitHub refused the
    merge, starts the merger alone.
  - `v2-ci-stop` (finding 6): where no fix can start because the task has no implementation step, Legion stops the task
    and tells its owner, so the run ends with the task stopped and its owner told.
- `variant3`: `variant2` with one candidate rule in place of `v2-return-earlier`, for that rule's break over R4's
  family (finding 8 below), as the root's architect decided
  (dispatch://INFRA-6542/comment/ad4ee605-d7ce-4ec6-b41a-c360187f6478; INFRA-6542 R5). It applies the variant's rules
  and refusals (`useVariant`), `v2-retro-once` and `v2-ci-stop` (`useVariant2`), and not `v2-return-earlier`; its own
  rule applies in `variant3` and in `variant4` (`useVariant3`):
  - `v3-return-together` (finding 8; R7, R24): returns that land on one task are decided together. Each return names a
    step: a failed attestation of its own task the last implementation step at or before the failed step, as
    `v2-return-earlier` names it, and none where there is none, so the task goes on as there (`ownReturn`); an
    attester's failure of another task that task's last implementation step (R24); and every other failure what it
    names in the approved text. Where one settle returns a task both for its own group of the settle's batch (R25) and
    for an attester of another group, the task goes back to the earliest step that either names (`settle`), and
    `enter` resets every step of the task from that step on: its state goes back to `Idle`, `Ready` for the step's
    group, and its report to none, so that no later step is `Ready` until its earlier steps pass again. A return that
    lands on a task that an earlier return sent back, which has not passed its last implementation step again since,
    shares that rework, as in the other texts.

  `gen/families.ts` wrote each shard's main module for `variant3` in place of `variant2` (`SHARD_TEXTS`), until
  `variant4` took that place. Its fixture `returns-together-variant3` is a setup of `plan_workflow.qnt`,
  `deep.qnt` and `sim_deep.qnt`, as every fixture is, and of the modules cut to `variant3`: `fast_variant3.qnt`,
  `deep_variant3.qnt` and `sim_deep_variant3.qnt`. `variant3` runs in every run of the model, as the other texts do: the
  fast check's leg `variant3` and the deep run's setups, corpus and simulator parts (INFRA-6542 R4 and R5;
  dispatch://INFRA-6542/comment/f20ae85b-9c89-4082-bba1-ad4919a64f82).
- `variant4`: `variant3` with one candidate rule more, for `variant3`'s break of `completion` over R4's family
  (finding 9 below), as the root's architect decided
  (dispatch://INFRA-6542/comment/33678eaa-e7a5-40f2-ac86-2c18e98e35ee; INFRA-6542 R5). It applies every rule and
  refusal of `variant3` (`useVariant`, `useVariant2`, `useVariant3`); only `variant4` applies its own rule
  (`useVariant4`):
  - `v4-return-ends-replay` (finding 9; R7, R24): a return that lands on a task while a replay of its stale passes
    (`confirm`) is open ends that replay. Each replayed step that has not reported goes back to the report it had before
    the replay, so it runs again, at the head that holds the rework, once the task has passed its last step again. In
    the model the rule is in `resetTarget`, before `enter`: each step of the task's open replay (`probe`) whose state is
    not `Reported` goes back to `Reported`; `confirm` clears neither the step's report nor its pass, so the old stale
    pass is still there and `staleStep` takes the step again. The rule is not in `enter`, where `rejoin` and `afterFix`
    would end replays with no failure to pay for them in the completion measure (`measureDecreases`); only a settle
    that returns a task, whose failed report pays for it, and GitHub's refusal of a merge, which finds no replay open,
    call `resetTarget`.

  `gen/families.ts` writes each shard's main module for `variant4` in place of `variant3` (`SHARD_TEXTS`). Its fixture
  `returns-together-variant4` is a setup of `plan_workflow.qnt`, `deep.qnt` and `sim_deep.qnt`, and of the modules cut
  to `variant4`: `fast_variant4.qnt`, `deep_variant4.qnt` and `sim_deep_variant4.qnt`. `variant4` runs in every run of
  the model, as the other texts do: the fast check's leg `variant4` and the deep run's setups, shard, corpus and
  simulator parts (INFRA-6542 R4 and R5; dispatch://INFRA-6542/comment/33678eaa-e7a5-40f2-ac86-2c18e98e35ee).

## Properties

Each property states a paragraph of the issue spec's R2. A transition monitor (`broken` in `workflow.qnt`) reads the
state before and after each action and records the name of each property the action breaks; the monitors are written
from R2's words, not from the guards, so that a planted fault that removes a guard is still seen. `completion`,
`noSilentStuck` and `restartable` read the current state.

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
| Work | `noLostWork` | At the close, each implementation commit is on main, or a later commit of the same step is. | hold |
| Fixes | `oneFixPerHead` | At most one fix for each check at each head. | hold |
| Fixes | `fixAlone` | While a fix runs, no other step pushes to its task. | hold |
| Retro and close | `oneRetroPerMerge` | Each merge has exactly one retro. | violate (finding) |
| Retro and close | `oneRetroPerMergeOnFixtures` | `oneRetroPerMerge` on the fixture setups that name it. | hold |
| Retro and close | `closeOnlyWhenDone` | The issue closes only when every task is done, CI passed at each task's head and no defect waits. | hold |
| Completion | `completion` | In every state some action can happen, or the issue closed, or a task stopped with its owner told and nothing else can happen. | violate (finding) |
| Completion | `completionOnFixtures` | `completion` on the fixture setups that name it. | hold |
| Completion | `noSilentStuck` | In every state the issue is closed, or some action can happen, or someone was told. | violate (finding) |
| Completion | `restartable` | While the issue is open and the owner has a later version left, the owner's restart of each stopped task is among the moves the model offers (`otherMoves`), before the reduction picks the moves that `step` may take now. | hold |
| Completion | `measureDecreases` | Every step makes the completion measure smaller, so every run is finite: no cycle, and no step that changes nothing. | hold |
| Refusals | the refusal faults | Each refusal removed but `refuse-joined-key` lets in a plan that breaks a property (see the faults; `refuse-joined-key` breaks none, "Faults that break no property"); every plan the model admits keeps every hold property. | — |

`completionOnFixtures`, `onlyAllowedStartsOnFixtures`, `oneRetroPerMergeOnFixtures` and `attestedMergeOnFixtures` are
the four violate properties read only on the fixture setups marked for them, where the setup's text keeps them: each is
`hold`, and a planted fault that breaks one of them shows a stuck run, a wrong start, a second retro or a merge without
a current pass that the text itself does not give. The variant's setup of finding 7 marks `attestedMerge`, so its twin
checks that the variant keeps it. Variant2's setups of findings 1, 2 and 6 (`stale-variant2`, `independent-variant2`,
`stopped-variant2`) mark `onlyAllowedStarts`, `oneRetroPerMerge` and `completion`, so their twins check that variant2
keeps each on its finding's plan. Variant3's setup of finding 8 (`returns-together-variant3`, plan `p6031` at the
family's bounds) marks `onlyAllowedStarts`, so its twin checks that variant3 keeps it there. Variant4's setup of
finding 9 (`returns-together-variant4`, the same plan at the same bounds) marks `completion`, so its twin checks that
variant4 keeps it there.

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
| `didFixNoCommit` | a fix ended with no commit | `oneFixPerHead` |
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
and so can two actions (`actionOn`): the sub-owner's report (`action-subReport`), the control of the witness check, and
the owner's restart (`action-restart`), the control of `restartable`. The dropped rule is a fact of the run: it is the
module's `DROP` (`""` in the three main modules); the refusals of init read it (`admits`), and `facts` records it in
the run's `info.drop`, which `rule` and `actionOn` read. A planted fault is an instance of `workflow.qnt` that binds
`DROP` to the fault's name, in a `quint test` that takes fixed actions and fails unless the property of the table
below breaks (R3). `gen/faults.ts` holds the catalog of the faults, the rows of that table, and
`gen/faults.test.ts` holds the catalog to the model: it fails when the catalog and `workflow.qnt` name different faults,
when a fault names neither a property that `workflow.qnt` declares nor a reason, when a fixture is no fixture of
`examples.qnt`, or when a test of the two files below tests a fault that breaks no property, checks another property
than the catalog's, or leaves a fault that breaks a property with no test.

`faults_deep_test.qnt` holds one test for each fault that breaks a property but `v-late-defect`: it starts from the
fault's fixture under `REDUCE_CHAINS_UNCODED`, the deeper run's reading of the reduction, where every act goes through
one helper that refuses any move `enabledWork` does not offer. Twice a planted fault was caught by the fast check's
simulator and missed by the deeper run's TLC because its fixture ran reduced under `chains+uncoded` (`fix-step-order` at
`7ef94cc0` and `close-no-defect` at `07021c0f`); these tests are the deterministic check of that kind. `faults_test.qnt`
reaches each fault's violation by fixed actions on its fixture's plan, unreduced and reduced under `all`.
`v-late-defect` has its tests there alone (`lateDefectTest`, about 40 acts): random runs of its fixture at 30 steps did
not reach its break (none in 1,000 runs, and 2 in 1,000 at 50 steps). `repeat-attestation` and `take-offer` have no
fixture: their tests run plan `early`.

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
| `v-late-defect` | F-C | Variant: a done task's later failure is a defect. | `completionOnFixtures` |
| `v-serialize-joined` | F-E | Variant: joined steps that share an agent run in turn. | `oneStepPerAgent` |
| `v-notify-head` | F-A, variant | Variant: Legion tells every newly attested head. | `completionOnFixtures` |
| `v-adopt-head` | F-A, variant | Variant: a task that started early takes each attested head of its inputs before it is done. | `attestedMergeOnFixtures` |
| `v-targets-done` | the early-start arm, variant | Variant: an attesting task finishes only after its targets are done. | `completionOnFixtures` |
| `v2-return-earlier` | finding 1, INFRA-6542 R5, variant2 | Variant2: a failed attestation returns its task to the last implementation step at or before the failed step; where there is none, it returns nothing, the task goes on and a later attestation must pass. | `onlyAllowedStartsOnFixtures` |
| `v2-retro-once` | finding 2, INFRA-6542 R5, variant2 | Variant2, variant3 and variant4: a task's retro starts once; after a refused merge, the merger starts alone. | `oneRetroPerMergeOnFixtures` |
| `v2-ci-stop` | finding 6, INFRA-6542 R5, variant2 | Variant2, variant3 and variant4: where no fix can start because the task has no implementation step, Legion stops the task and tells its owner. | `completionOnFixtures` |
| `v3-return-together` | R7, R24, finding 8, INFRA-6542 R5, variant3 | Variant3 and variant4: returns that land on one task are decided together: a failed attestation of its own task names the last implementation step at or before the failed step (none where there is none: the task goes on), the task goes back to the earliest step that any of its returns names, and every later step of the task is reset. | `onlyAllowedStartsOnFixtures` |
| `v4-return-ends-replay` | R7, R24, finding 9, INFRA-6542 R5, variant4 | Variant4: a return that lands on a task while a replay of its stale passes is open ends that replay: each replayed step that has not reported goes back to the report it had before, and runs again at the head that holds the rework once the task has passed its last step again. | `completionOnFixtures` |
| `refuse-cycle` | R14 | A task that needs itself through other tasks is refused. | `completionOnFixtures` |
| `refuse-needs-part` | R14 | A task that needs a part of another task is refused. | `completionOnFixtures` |
| `refuse-steps-and-owner` | R14 | A task with both steps and a sub-owner is refused. | `completionOnFixtures` |
| `refuse-unattested` | R14, R24 | An implementation task that no step attests is refused. | `attestedDone` |
| `refuse-attester-keyed` | R14, R24, R26 | An implementation task whose every attester has the key of its implementation step is refused (variant: any attester). | `completionOnFixtures` |
| `refuse-merge-wait` | R12, R14 | An attester of a task that merges by itself that needs a task waiting for that merge is refused. | `completionOnFixtures` |
| `refuse-joined-key` | R14, R25 | Two steps with one key among steps that run together are refused (approved text only). | none |
| `refuse-wait-cycle` | F-D | Variant: any cycle of waits among starts, reports, finishes and merges is refused. | `completionOnFixtures` |
| `action-subReport` | R10 | (the witness check's control) The sub-owner's report happens. | `completionOnFixtures`; `didSubReport` unreachable |
| `action-restart` | R16 | (the control of `restartable`) A later version restarts a stopped task. | `restartable` |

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
  Witness: each planted fault and each finding reaches its violation by fixed actions in both the reduced (`all`) and
  the unreduced model (`faults_test.qnt`, `workflow_test.qnt`), and each planted fault that breaks a property but
  `v-late-defect` reaches its violation from its fixture under `chains+uncoded` (`faults_deep_test.qnt`); `no-open-fix`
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
- **The witness-only flags behind `WITNESS_FLAGS` (R2).** `tookHead`, `joinedReturn` and `nextChanged` record the last
  act for the witnesses `didTakeHead`, `didJoinedReturn` and `didNextChange`, and change only when `WITNESS_FLAGS` is
  true. Each module that looks for a witness binds it true (`plan_workflow`, `deep`, `sim_deep`, `fault_basis` and the
  instances of `workflow_test.qnt`); a shard module of `gen/families.ts`, which checks no witness, binds it false. No
  guard, effect, monitor or property reads the flags, so with it false each run passes through states that differ only
  in them, with the same verdicts. Witness: `gen/deadends.ts`, as for R1 (it compares R1 and R2 on, against both off).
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

### The two runs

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
- **The family's shards.** R4 has the deeper run check each of the 16 shards of `ci_shape_1232` (R4's family, above)
  under the approved text and under `variant4`, which takes the place of `variant3` there, as `variant3` took that of
  `variant2`, one shard of one text in each part. A part writes its shard with `bun
  tests/models/plan-workflow/gen/families.ts shards ci_shape_1232 16 <n>`, and TLC checks the `hold` invariants, with
  the `violate` properties that every shard of the text keeps (`SHARD_KEEPS`), in one run on `shards/approved_<n>.qnt`
  or on `shards/variant4_<n>.qnt` ("The deep run's parts").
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
  INFRA-3193 normal and INFRA-3585 normal each have a corpus part of the deep run, alone at the family's bounds ("The
  deep run's parts"); every plan is in the deeper run's simulator (`sim_deep.qnt`).
  With one failed report for each step, TLC's hold run ends, for the approved text and the variant, in 27 s and 35 s on
  INFRA-1232 normal, 95 s and 143 s on INFRA-4681 normal (two tasks, eight steps), 464 s and 1,237 s on INFRA-3193
  normal, and 839 s on INFRA-3585 normal's approved text; on every other text and plan it does not end within 1,800 s,
  and the simulator checks it. With no time limit, the run of the 16 `hold` properties on INFRA-3585 normal ends in each
  text, in 885.7 s, 18,132.3 s and 11,276.7 s (build Jobs of 4 CPUs from `89909839`; "The deep run's parts").
  In `plan_workflow.qnt` the simulator checks INFRA-1232 normal, `quint test` checks its
  shape, and the deeper run's TLC stage (`deep.qnt`) holds it too. At `5c0d7582`, in `deep.qnt` the hold run took
  127 s; with INFRA-4681 normal or INFRA-3193 normal added it takes 1,113 s or 1,648 s, and with INFRA-3585 normal it
  does not end within 3,600 s ("Corpus plans that the deeper run's TLC stage does not hold", below).
  dispatch://INFRA-6542/artifact/report-md gives each plan's results, and the corpus README the module that checks each
  plan and the time of its last measured run.

## Findings

The model finds 1 to 7 in the approved text, 8 in `variant2` and 9 in `variant3` over R4's family. Each of 1 to 8 has
a fixed-action test in `workflow_test.qnt`, and 9 the tests of the planted fault that takes its rule out of `variant4`
(`faults_test.qnt`, `faults_deep_test.qnt`); each has a counterexample in the exhaustive check
(dispatch://INFRA-6542/artifact/report-md has the traces of 1 to 7).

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
   of the five held on all 16 shards (the shard row of `variant4` in "The deep run's parts"). The control run is TLC on
   `p6031` alone in `variant4` with `DROP = "v4-return-ends-replay"` (build Job `infra6542-v4ctl-h4hrt`, throwaway
   commit `20382807`, which adds only that module). It broke `completion` in a trace of 41 states over 7,990 distinct
   states, in 8 s of TLC. The last state of that trace is the last state of `variant3`'s 41-state trace in every field
   compared: the task phases `Last`, `Last` and `Done`, step 2 `Ready` and every other step `Reported`, the same
   failure counts and positions, the notice `attestation-failed` on task 1, and the issue open
   (dispatch://INFRA-6542/comment/b5eeeee7-aabc-4ecc-b99f-5835432c0e41). So at the family's bounds `variant4` holds
   every property over the family, and its rule removes the break.

The variant keeps 1, 2 and 6, shows 9 on `p6031` too, and removes 3, 4, 5 and 7. Variant2 states a candidate rule for
each of 1, 2 and 6, on top of the variant's rules; each rule's test in `workflow_test.qnt` runs its finding's acts in
variant2 and the finding's property holds at the end, and each rule is a planted fault whose twin its fixture checks.
Variant2 shows 8 over the family, and variant3 states a candidate rule for it in place of `v2-return-earlier`, with its
test, its planted fault and its twin in the same way. Variant3 shows 9 over the family, and variant4 states a candidate
rule for it on top of variant3's rules, in the same way. Variant4 holds every property over R4's family at the family's
bounds (finding 9). Whether the root's architect takes a variant to the person is the architect's;
dispatch://INFRA-6542/artifact/report-md gives each property's result for each text, at the heads it names.

### Corpus plans that the deeper run's TLC stage does not hold

R7 lets the simulator check a corpus plan only when the plan's check does not fit the deeper run. `deep.qnt` holds only
INFRA-1232 normal of the corpus, and the corpus parts INFRA-4681 normal, INFRA-3193 normal and INFRA-3585 normal alone,
so `sim_deep.qnt` checks the other 10 plans by itself (dispatch://INFRA-6542/artifact/report-md, "Corpus plans in the
deeper run's TLC stage", gives every run):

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
  27,000 s is past the 6 hours of GitHub's limit for a job, so none of the ten fits a part, and each is a finding with
  its reason (R7), which the simulator checks. The logs and each run's last line are in
  dispatch://INFRA-6542/artifact/plan-workflow-corpus-27000s-2026-12-07-tar-gz at version 2
  (dispatch://INFRA-6542/comment/b5eeeee7-aabc-4ecc-b99f-5835432c0e41). The same runs in `variant3` and `variant4`, 20
  build Jobs from the throwaway commit `9113348b`, started 2026-12-07 19:52Z, are not ended yet. Their results go here
  when they end.

With `deep.qnt`'s own bounds (one refused merge for each task and one defect), the hold run with INFRA-4681 normal,
INFRA-3193 normal or INFRA-3585 normal added does not end within 3,600 s.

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

The model's results are not in git. R2 and R6 have the jobs of R4 give each property's result for each text, with each
counterexample's trace, in their logs, and report each check's result to Dispatch at the head it ran. The fast check's
job and the deep run's parts, legs of `formal-models-deep` ("The deep run's parts"), are in
`.github/workflows/ci-job-models.yaml`, the file that every model's jobs share (dispatch://INFRA-6551), with `ci.yaml`'s
callers `model-plan-workflow` and `formal-models-deep`, and each Quint and TLC step calls `.github/scripts/quint-check.sh`.
Each job and each part reports its checks through two last steps: `.github/scripts/model-outcomes.sh`, the script every
model's jobs share, holds the check steps to the checks of `.dispatch/spec/plan-workflow.yaml` and writes each one's
outcome, and `.github/actions/dispatch-results` writes them to Dispatch with the action's `outcomes` of
dispatch://INFRA-6586. The deep run's parts have not
run yet: the `formal-models-deep` dispatch on the issue's branch is their first run, which measures each part's time and
the breaks that the table there marks provisional. dispatch://INFRA-6542/artifact/report-md holds the earlier
measurements, each with the head and the build Job it comes from.
