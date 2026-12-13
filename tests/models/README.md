# Formal models

Each formal model of this repository lives in a directory of its own, with a README that holds its commands and bounds.
A model of a protocol across products lives under `tests/models/<protocol>/`, and a model of one package lives beside that package.

| Model | Kind | Directory | CI job | Deep parts |
| --- | --- | --- | --- | --- |
| fixture | Quint | [`tests/models/fixture`](fixture/) | `model-fixture` | `fixture-simulate`, `fixture-tlc` |
| airlock | Lean | [`packages/envoy/internal/cipher/proxyrules/lean`](../../packages/envoy/internal/cipher/proxyrules/lean/) | `model-airlock` | `airlock-fuzz` |
| plan-workflow | Quint | [`tests/models/plan-workflow`](plan-workflow/) | `model-plan-workflow` | family compile, deep compile, 65 approved setups holds, 12 refusal probes, approved family hold, 512 approved shards, 3 approved corpus parts, approved simulator, 2 equality parts in 4 jobs |

## The plan-workflow model

The approved source targets root spec v50 under issue spec v44, Verification v42 and plan v77.
It exports 34 properties and 43 witness predicates; their proof and CI/declaration synchronization are separate from source declarations.
The job structure and counts below describe the current CI configuration, not a passing result.
The fast check is five jobs under the one `ci.yaml` job: `model-plan-workflow` with the legs `checks-typecheck`, `checks-typecheck-facades`, `checks-test`, `approved` and `gen`, `model-plan-workflow-tests` with the legs `workflow`, `rules`, `faults` and `setup-groups`, `model-plan-workflow-composition-tests` with the legs `workflow`, `continuation` and `faults`, `model-plan-workflow-witnesses` with a leg for each of eleven witness groups, and `model-plan-workflow-fixtures` with a leg for each of fifteen generated fixture cases, a second, at seed 0x6543, for `composition-interruption-scope`, a second for each of `composition-needs` and `composition-cycle`, whose typecheck and hold take a leg each, and a second and a third for `composition-missing`, whose typecheck takes a leg and whose hold two, one at each seed.
The approved-source procedure typechecks every main module, runs the model tests, checks all 34 properties, reaches all 43 witnesses, and tests and typechecks the generators.
Every hold must include `lastStepPass`, `noLostWork`, `externalInterruption` and the independent `defectNotice`; an old 33-property result proves no 34-property conjunction.
`lastStepPass` independently audits newly Done tasks' final declared-group reports at their current head and graph revisions, with no report obligation for step-free owners and no change to admission or runtime rules.
The unchanged ignored-Tester execution supplies its fault proof; the existing independent merge supplies its `didMerge` witness.
`model-plan-workflow-tests` runs `workflow_test.qnt`, `workflow_rules_test.qnt`, `faults_test.qnt` and `setup_groups_test.qnt`, and `model-plan-workflow-composition-tests` runs `v44_test.qnt`, `v44_continuation_test.qnt` and `faults_v44_test.qnt`, one test module to a leg, including the disposition, composition, interruption and noticed-owner repair cases.
`setup_groups_test.qnt` holds the deep run's setup groups, `setup_groups.qnt`, to the setups the model admits: their union selects exactly the population the empty focus set selects, no name is missing or held twice, and each group selects its own setups alone.
The catalog has 135 rules, seven refusal faults and four action faults, 146 planted faults in all: 130 name a breaking property and 16 explain why none breaks.
Three faults with missing properties have fixed-action behavior controls for pending-check notices, post-close retro recipients and refusal completeness.
`workflow_test.qnt` and `workflow_rules_test.qnt` hold, in their order, the tests of the one module whose `quint test` call took 261 s in run 48364514902.
`v44_test.qnt` and `v44_continuation_test.qnt` hold, in their order, the tests of the one module whose `quint test` call took 264 s in run 48396934736.
The eleven witness legs run three or four witnesses each, grouped so that each leg's checker steps, each at its slowest measured time, sum to at most 240 s.
Each of the fifteen existing generated fixture facades declares all 34 properties, and its CI hold names the added property too.
`gen/texts.ts write` writes those modules, and each module's init fails every run, with Quint's status error, where Legion admits no setup of the fixture's name or more than one.
The fifteen generated fixture facades include `composition-interruption`, `composition-interruption-scope` and `composition-labelled-handover`.
`composition-interruption-defect`, `composition-interruption-defect-route` and `composition-interruption-own-defect` are whole-model/fixed-test setups, not additional generated facades or fixture legs.
The fast simulator, fixture and witness calls use seed 0x6542, 2,000 samples and 30 steps, but the witness call of `didOwnDefectRecovery` runs 50 steps, and `composition-interruption-scope` and `composition-missing` each hold in two legs of 1,000 samples, at seeds 0x6542 and 0x6543.
Only the witness legs install pinned Java and Apalache and start the shared server.
Where a witness's sampler finishes with `ok`, or with a `violation` whose trace has the status `ok`, TLC checks the same invariant; a `violation` with no trace fails with no TLC run.
For measured legs, summing each checker step's slowest time over run 48364514902 at `792064e1` and run 48396934736 at `ee3d927f` gives at most 240 s, 20% under the 5 minutes within which they must end, which leaves room for a slower runner.
`v44_test.qnt` and `v44_continuation_test.qnt` took 152 s and 145 s in run 48420153892 at `592a603c` and 148 s each in run 48436404052 at `dccc402f`; `composition-missing`'s two hold legs of 1,000 samples took 148 s at seed 0x6542 and 139 s at seed 0x6543 in run 48436404052, where its one hold at seed 0x6542 and 2,000 samples had taken 238 s, 232 s and 244 s in runs 48364514902, 48396934736 and 48420153892.
A run at the final head measures each job.
Each leg's limit is the larger of its earlier one and twice its checker steps' slowest measured seconds plus its largest measured setup: 8 minutes for `checks-typecheck` and `checks-typecheck-facades`, 10 for each `workflow` leg, the `rules` and `continuation` legs and each witness leg, 7 for the `faults` leg of `model-plan-workflow-tests`, 6 for `checks-test`, `approved` and the `faults` leg of `model-plan-workflow-composition-tests`, 5 for `gen`, and 6 to 9 for the fixture legs.
The times of those two runs, which [`.github/ci-notes/ci.md`](../../.github/ci-notes/ci.md#what-model-plan-workflow-runs) gives leg by leg, set the legs and their limits; a new leg with no measured time keeps the limit of the leg it came from.
The eight typechecks are two legs of four: `checks-typecheck` typechecks `plan_workflow.qnt`, `deep.qnt`, `sim_deep.qnt` and `family_data.qnt`, and `checks-typecheck-facades` the family module and the three corpus modules.
The seven of them that ran in one leg in run 48364514902 at `792064e1` took 342 s of checker steps there; the typecheck of `family_data.qnt` has no measured time.
Version 37 runs only in the fixed-action tests of findings 1 to 7.
The four variants have no production executions; their measured results, plans, traces and commits remain historical evidence in the model's README.

Bazel selects the fast check through the one unit `model-plan-workflow/model-plan-workflow`, which each of the five jobs writes the same way, with `//tests/models:bun_test_plan_workflow_gen`, `//tests/models:typecheck_plan_workflow_gen` and `//.github/ci/jobs:model-plan-workflow_steps`.
The public filegroup `//tests/models:plan-workflow` holds the whole model directory.
The Bun targets declare that filegroup, including their non-source reads of the model README, corpus README and source plans, committed Quint plans and generator fixtures.
The steps target adds the tool installs, frozen Bun install inputs, report wrapper and upload, ci-ok reporting and shared model result reporting.
The router reads the called jobs' Bazel metadata, with no model-specific path filter, and runs all five jobs where it reaches a target of the unit.

The deep run keeps 596 approved-only logical parts: 65 setups holds on `deep.qnt` (64 groups of its own setups and the corpus plan INFRA-1232 normal alone), twelve refusal probes, INFRA-1232 normal at the family's bounds, each of the 512 shards, the normal corpus plans INFRA-4681, INFRA-3193 and INFRA-3585, the simulator (`sim_deep.qnt`), and two equality parts on shard 0 and INFRA-1232 normal.
Data routes use one compile of `family_data.qnt`; `plan-workflow-deep-compile` compiles `deep.qnt` once beside it, because `family_data.qnt` binds no setups, and every setups hold and refusal probe reads that one module; the equality parts compile their own modules on purpose.
The two equality parts use four jobs: shard 0 stays one job, and INFRA-1232 normal has independent compile and data routes followed by comparison.
The compile route starts without dependencies, alongside the family compile; the data route needs only the family compile; comparison needs both routes.
The weekly schedule runs the family compile, 512 shard parts at most 32 at once, and four equality jobs, so it still makes three compiles.
The daily schedule runs the family compile, the deep compile and 82 daily parts, with no equality job, so it still makes two compiles.
A deep dispatch runs both compiles, the 82 daily parts and four equality jobs, plus the other selected models; `formal-models-shards=true` adds the 512 shard parts.
The simulator uses seed 0x6542, 2,000 samples and 60 steps.
The approved-source deep procedures check all 34 properties on the setups, simulator, families, shards and standalone corpus modules.
The latter three have no composition input, so no composition or disposition result rests on them; the independent role-defect notice property also applies outside compositions.
The setups use TLC directly, and the simulator's one check runs in Quint's simulator alone.
Only the exhaustive plan-workflow routes install Java and Apalache; the family compile, the deep compile and the equality compile routes also install the patched compile and start the shared server.
The equality data route transpiles nothing and starts no Apalache server; comparison needs Go for reporting, not Java or Quint.
Matrix parts keep provisional 360-minute limits, the family compile keeps 283 minutes and the deep compile has a provisional 360; INFRA-1232's compile route has 360 minutes, its data route 240 and its comparison 15.
The [model README](plan-workflow/README.md#the-deep-runs-parts) gives the run that set these limits, the split's reason and the commands of the `run`, `compile`, `data` and `compare` modes.
The model README retains the measured pre-v40 46-state finding and states the approved scope correction, owner-7 recovery witness and separate one-credit resume fixture without claiming a new pass.
Old variant measurements do not prove these lists or limits.
The family run at `81e94ca5` broke `onlyAllowedStarts` on fifteen shards, a model defect that commit `133718cd` fixes (the model's README, "Provisional v40 evidence before the final head").
The setups legs have no expected family-plan violation run.
The retained parts keep their result ids and TLC trace uploads.
The CI has 95 fast checks and 596 deep checker steps, 691 declarations in total, with the current property/witness mapping; that mapping is not a passing result.
The approved fast leg, each fixture leg and each deep part upload the traces that their runs keep.
The shared outcomes/results steps read the declarations in [`.dispatch/spec/plan-workflow.yaml`](../../.dispatch/spec/plan-workflow.yaml) and, for the setups job, [`plan-workflow-setups.yaml`](../../.dispatch/spec/plan-workflow-setups.yaml), each under the check-run name of the job that holds its step, with no matrix leg.
The target `//.github/ci/jobs:formal-models-deep_steps` holds the model and the Bun setup that writes its shards.

## Run a model

A person, an agent in a pod and CI run a model with the checker's own commands, at the pinned versions and with the same arguments, so each gets the same verdicts for the same commit.
Run the install from the repository root, and each model's commands from the directory its README's "Run it" names: a Quint model's from the model's own directory, the working directory of its steps.

1. Install the pinned tools.
   For a Quint model, [`.github/actions/install-model-tools/install.sh`](../../.github/actions/install-model-tools/install.sh) installs Quint and its Rust evaluator, each from its row of [`.github/ci-tools.yaml`](../../.github/ci-tools.yaml) with its digest checked, and puts the evaluator where Quint looks for it, since Quint downloads it with no checksum when it finds none.
   It prints `NAME=value` lines: export them, and put Quint's directory on `PATH`:

   ```bash
   tool_settings=$(bash .github/actions/install-model-tools/install.sh "$TMPDIR/model-tools") && {
     while IFS= read -r setting; do export "$setting"; done <<< "$tool_settings"
     export PATH="${QUINT%/*}:$PATH"
   }
   ```

   With `--java` before the directory, it also installs the pinned Java runtime and Apalache's distribution, whose jar holds the TLC that the `tlc` kind of [`.github/scripts/quint-check.sh`](../../.github/scripts/quint-check.sh) runs, and prints `JAVA_HOME` and `APALACHE_VERSION`; then also `export PATH="$JAVA_HOME/bin:$PATH"`, since Apalache's server runs as the `java` that `PATH` finds, while the script runs TLC itself as `$JAVA_HOME/bin/java`.
   Use `--java` only in CI or a build Job for model checkers, never in the development pod.
   This restriction does not remove Bazel's private runtime, whose scope root v47 clarifies.
   The installer needs Linux (x86_64 or aarch64) with GNU coreutils, bash 4.2 or later, curl, tar, and Python 3 with PyYAML.

   For a Lean model, [`.github/actions/install-elan/install.sh`](../../.github/actions/install-elan/install.sh) installs elan from its pinned row, and `lake` installs the toolchain the model's `lean-toolchain` names on its first build:

   ```bash
   bash .github/actions/install-elan/install.sh "$TMPDIR/elan"
   export ELAN_HOME="$TMPDIR/elan" PATH="$TMPDIR/elan/bin:$PATH"
   ```

   The script writes the row it installed to `install-elan-row` in that directory, and a later run that finds the same row there, and the elan's version is the row's, installs nothing.
   Over a directory with no such marker, the marker of another row or an elan of another version, an elan home of your own among them, it installs the row's elan and keeps the toolchains already there.

2. Set `RUNNER_TEMP` to a scratch directory and `GITHUB_OUTPUT` to a file in it, as CI does: `export RUNNER_TEMP=$(mktemp -d) && export GITHUB_OUTPUT=$RUNNER_TEMP/output`.
   [`quint-check.sh`](../../.github/scripts/quint-check.sh) writes there `seed=<seed>` from its `test`, `hold` and `violate` kinds, and `itf=<path>`, the path at which it keeps a violation's trace, from `hold` and `violate`; CI's upload of a deep part's trace reads both.
3. Run the commands the model's README gives, one block per step of its CI job.
   Run a multi-line block as a script (`bash -e`), as CI does.

## What a model's job and its README hold

CI runs each model's fast check in a job of its own: a job of [`ci.yaml`](../../.github/workflows/ci.yaml) named `model-<id>`, which calls [`.github/workflows/ci-job-models.yaml`](../../.github/workflows/ci-job-models.yaml) with `job: model-<id>`, where a job of the same id, with no `name:` and carrying `if: inputs.job == 'model-<id>'`, holds its steps.
Its check run is `model-<id> / model-<id>`.
The router's `changes` job runs it where Bazel reaches a target of its unit: the Go comparison targets hold the closure of the code its README names, and `//.github/ci/jobs:model-<id>_steps` holds the model's directory, its scripts, actions, tool pins and the files its reporting steps read.
The job ends with the outcomes step and the results step below, and then the `ci-ok-report` step, as every job of `ci.yaml` does, and its `timeout-minutes` is its limit: the model's checks end within 5 minutes on the CI runner, and a model whose checks do not fit runs them as legs of a matrix, each a job within that limit.
Where the ids of checks that do not fit share a prefix, no leg can take part of them, since the outcomes step takes a leg's checks by the prefix of their ids.
Those checks run in further jobs of `ci-job-models.yaml`, as plan-workflow's do: each has an id of its own, carries `if: inputs.job == 'model-<id>'`, writes the model's `BAZEL_UNIT` and `BAZEL_TARGETS` as its first job does, and has the check run `model-<id> / <job id>`.

Each checker step has one `id:` of the form `check-<check id>`, where the check id is `<id>-<what it shows>`.
It runs one checker command and reports one check result.
The model's README gives the same command line, and no other step's id begins `check-`:

- a Quint model: the typecheck; the model's own tests; the hold properties together with the violate properties that this run keeps, in one simulator run with a fixed seed; each violate property that this run breaks, and each witness as the run of its negation, in a separate simulator run that must find a violation; each temporal property in TLC, one run for each, apart from the model's invariants; the planted faults; the hold properties in TLC; and each Go test that holds code to the model.
  The fixture applies each planted fault alone with `git apply`, checks the named property's violation, and reverts the patch.
  Plan-workflow instead selects a fault with `DROP` in a fixed-action `quint test`.
  A property-breaking fault's test fails unless its named property breaks.
  Its README documents each fault with no breaking property as a missing property or a rule the spec does not need.
  Each of these Quint checks is one call of [`.github/scripts/quint-check.sh`](../../.github/scripts/quint-check.sh), the same for every Quint model, from the model's directory; no model keeps a copy of it or a script of its own.
  Its kinds are `typecheck`, which runs `quint typecheck`; `test`, `quint test` at a seed and a count of samples; `hold`, one `quint run --invariants …` of a list of properties, which passes only where the `status` of Quint's `--out` JSON is `ok`; `violate`, one `quint run --invariant …` of one property or expression, which passes only on `violation` with a trace in `--out-itf` of at least one state whose status is `violation`, since Quint also reports `violation` with no trace where the module's init admits no state, which fails the step with no TLC run, and with a trace of the status `ok` where a later sample's init gives no state, which, like `ok`, is no verdict, and with `--tlc-fallback`, where the simulator gives no verdict, runs TLC's own command on the module transpiled with the same invariant, which passes only on TLC's exit 12; and `tlc`, TLC's own command on the module Quint transpiles, which keeps TLC's trace and passes only on TLC's exit 0 for `hold`, and then only where TLC counts at least one distinct state, and for `violation` only on 12, an invariant broken, or with `--temporal` only on 13, a temporal property broken; every other exit fails the step and the script names it.
  The script runs TLC itself rather than through `quint verify --backend=tlc`, whose `--out` reads `violation` for TLC's exits 10 to 14, an assumption, a deadlock, a liveness or an assertion break as well as an invariant's.
  A model with a temporal property gives it a step of its own, the `tlc` kind with `--temporal`, whose config holds one `PROPERTY` line for the property and no `INVARIANT` line, so that a broken invariant cannot stand for it: `quint-check.sh tlc hold --temporal <model>.qnt "$RUNNER_TEMP/traces/<id>-<property>-tlc.json" <property>`, the script's path spelled from the model's directory as its other steps spell it, at the job's TLC bounds (`--heap`, `--workers`), and for a planted fault that must break it, `tlc violation --temporal` with the same arguments after the patch is applied.
  Such a step runs only in CI or in a build Job, after the step that starts the Apalache server, as every TLC step does.
  The script reads the `--out` of Quint's simulator because Quint exits 1 for a violation and for an error alike, prints the trace of a violation, and its header gives each kind's arguments, options and exit statuses.
  A hold check reports the grouped property-list result and names the properties checked.
  A successful conjunction shows only that none of that run's seeded samples breaks a listed property: a sample, not an exhaustive check, which a change that reorders the model's nondeterministic choices can move.
  A failed group keeps its counterexample trace but does not certify the other properties.
  A step before the first TLC step starts the pinned `apalache-mc server` on `localhost:8822`, where Quint looks for one before it starts its own.
- a Lean model: `lake build`; its axioms check; each Go test that compares code with the model; each Go fuzz test for its fast fuzz time; and each mutant applied alone with `git apply` and reverted, whose patch's `# caught-by:` line names what must catch it.

Each check step is a check of `.dispatch/spec`: fixture and airlock use [models.yaml](../../.dispatch/spec/models.yaml), and plan-workflow uses [plan-workflow.yaml](../../.dispatch/spec/plan-workflow.yaml) and, for its setups job, [plan-workflow-setups.yaml](../../.dispatch/spec/plan-workflow-setups.yaml).
Its `type: check` node serves the model's `type: requirement` node in that file, with `procedure: program`.
Its `test: {runner: models, selector: "<id> <check id>", job: model-<id> / model-<id>}` names the job's check run without its matrix leg, and a check of a further job names that job's check run, `model-<id> / <job id>`.
The outcomes step, `id: outcomes` with `if: ${{ !cancelled() }}` and `env: STEPS: ${{ toJSON(steps) }}`, runs [`.github/scripts/model-outcomes.sh`](../../.github/scripts/model-outcomes.sh) `<id> 'model-<id> / model-<id>'`, or with a further job's own check-run name, whose header gives its rules: it writes one line, `<check id>=<outcome>`, for each check step, its outcome as GitHub gives it, and fails the job, after it writes them, where a check step that ran has no check there or a check there has no step.
The results step, `Report the results of this job's spec checks`, runs [`.github/actions/dispatch-results`](../../.github/actions/dispatch-results/README.md) with `if: ${{ !cancelled() }}`, `continue-on-error: true` and `outcomes: ${{ steps.outcomes.outputs.outcomes }}`, so that Dispatch holds each check's result at the commit the job tested: a step's success is a pass, its failure a fail, and any other outcome, `skipped` and `cancelled` among them, a check that could not run.

CI runs every model's deep parts under one job, `formal-models-deep` of `ci.yaml`, which calls `ci-job-models.yaml` with `job: formal-models-deep`, with jobs and matrix legs whose limits are at most 360 minutes.
The fixture's and the airlock's parts are the legs of that file's job `formal-models-deep`, each named `<id>-<part>`, whose check run is `formal-models-deep / formal-models-deep (<id>-<part>)`.
Plan-workflow's matrix parts are in `plan-workflow-tlc`, `plan-workflow-shards-0` and `plan-workflow-shards-256`, after `plan-workflow-compile`, and in `plan-workflow-setups`, after `plan-workflow-deep-compile`.
INFRA-1232 equality adds `plan-workflow-equal-1232-compile` with no dependency, `plan-workflow-equal-1232-data` after the family compile, and `plan-workflow-equal-1232` after both routes.
Their check-run names start with `formal-models-deep / ` followed by the job id; only matrix jobs add a leg (`tests/models/plan-workflow/README.md`, "The deep run's parts").
It runs in four ways, as [`.github/ci-notes/ci.md`](../../.github/ci-notes/ci.md#what-formal-models-deep-runs) gives them:

- the daily schedule on `main` (`37 16 * * *`): the fixture's and the airlock's parts, and plan-workflow's two compiles, 65 setups holds, twelve refusal probes, family part, three corpus parts and simulator part, with no shard part and no equality part;
- the weekly schedule on `main` (`7 0 * * 1`): plan-workflow's family compile, its 512 shard parts at most 32 at once, and four jobs for its two logical equality parts, and no other part;
- a deep dispatch of a branch, `gh workflow run ci.yaml --ref <branch> -f formal-models-deep=true`: both compiles, the 82 daily plan-workflow parts and four equality jobs, plus other selected models, with `-f formal-models-models='<id> ...'` to select models;
- a deep dispatch with `-f formal-models-shards=true` too: those parts and plan-workflow's 512 shard parts.

The bound of 32 shard parts at once is one run's: each of the two shard jobs runs at most 16 legs at once, so a weekly run and a dispatch with `formal-models-shards=true` that overlap can each run 32.
No pull request or merge group runs it, and no merge waits for it.
The target `//.github/ci/jobs:formal-models-deep_steps` holds what its legs read; its own job condition, not a changed path, selects the deep run.
Each part runs one or more checker steps at the model's deep bounds.
Each step prints the model, commit and bounds, and runs its declared check implementation:

- the fixture's simulator part: the `hold` kind with no `--seed`.
  Quint 0.35.0 prints a run's seed only where the run finds a violation.
  The script draws a new seed, prints it, passes it to `--seed`, and writes it to `GITHUB_OUTPUT`.
  On a violation it also writes the trace path: `$RUNNER_TEMP/traces/<id>-hold-<property>-<seed>.itf.json` for one property, or `$RUNNER_TEMP/traces/<id>-hold-<seed>.itf.json` for several.
  Plan-workflow's simulator instead passes fixed seed `0x6542`, 2,000 samples and 60 steps.
- a Quint model's TLC part: the `tlc` kind, TLC's own command, `java … tlc2.TLC`, on the module `quint compile --target=tlaplus` writes against the pinned `apalache-mc server` a step before it starts, with `-dumpTrace json` at the path the call names, such as `$RUNNER_TEMP/traces/<id>-hold-tlc.json`, since Quint's TLC path keeps no trace.
- plan-workflow's compile and its TLC parts on the family's bounds: `plan-workflow-compile` runs the `compile` kind once on `family_data.qnt`, with the patched compile, and keeps the TLA+ module and its SHA-256 as an artifact of the run; each shard part, corpus part and the family part's run of INFRA-1232 normal then runs the `tlc-data` kind, the data-binding TLC run on that module with the part's own plans as the TLA+ data module that `gen/families.ts` writes, bound by the configuration line `CONSTANT FAMILY_PLANS <- PlansData`, with no Quint, no transpile and no Apalache server.
  The kind refuses a module that is missing or whose SHA-256 is not the compile's, so a part whose compile or download failed fails and never passes.
- plan-workflow's deep compile runs the `compile` kind once on `deep.qnt`, with the same steps as the family compile, and keeps the module and its SHA-256 as the artifact `plan-workflow-deep-compiled`.
  Each leg of `plan-workflow-setups` downloads it, takes its SHA-256 from the compile job, and runs one hold of a group of setups, of the corpus plan alone, or one of the twelve separate refusal checks.
  [Refusals](plan-workflow/README.md#refusals) records their bounds, measured expectations and check IDs, including the bounded counterfactual coverage limitation and three substitution-on controls.
  These checks run daily and on deep dispatches, never in the weekly compile/shards/equality scope.
- plan-workflow's two equality parts: [`.github/scripts/plan-workflow-equality.sh`](../../.github/scripts/plan-workflow-equality.sh) holds every property twice on one part's plans, with the `tlc` kind on a compile that holds them and with `tlc-data` on the compiled family module.
  Shard 0 uses `run` in one job; INFRA-1232 normal uses its `compile` and `data` modes in two jobs and then `compare` in a third, which reports the check and fails where a route failed, was cancelled or kept no log.
  It passes only where both logs name the same properties, give the exit status 0, end a TLC search with no error and at least one distinct state, and agree in states generated, distinct states and depth.
- a Go fuzz test: `go test -fuzz` for its deep fuzz time, from the committed seeds and the corpus the part restores and, on `main`, saves with `actions/cache`.

A part that fails keeps its trace, or the input a fuzz test failed on, as an artifact of the run named by the model, the property or fuzz test, and the seed, and fails the run, which is the alert.

Each fixture or airlock part's one check step has the id `check-<id>-<part>`, and is the check `<id>-<part>` of `.dispatch/spec/models.yaml`, in the same form, whose `job` is `formal-models-deep / formal-models-deep`, the check run's name with no leg.
A plan-workflow part's check steps are declared in `.dispatch/spec/plan-workflow.yaml`, or in `.dispatch/spec/plan-workflow-setups.yaml` for the setups job.
Shard jobs use `formal-models-deep / plan-workflow-shards-0` or `formal-models-deep / plan-workflow-shards-256`; INFRA-1232 equality uses `formal-models-deep / plan-workflow-equal-1232`; the setups holds and refusal probes use `formal-models-deep / plan-workflow-setups`; other parts use `formal-models-deep / plan-workflow-tlc`.
The separate equality route jobs have no check steps or declarations.
Each declared-check job ends with the outcomes step and the results step.
The outcomes step runs [`.github/scripts/formal-models-deep-outcomes.sh`](../../.github/scripts/formal-models-deep-outcomes.sh) with the part's model and, for a fixture or airlock part, `--leg <id>-<part>`, taking that leg's check alone.
For a matrix plan-workflow part, it reads `OUTCOMES_LEG`, `OUTCOMES_SUFFIX` and `OUTCOMES_JOB` from the part's read step.
INFRA-1232 comparison sets them directly to `plan-workflow-equal`, `-corpus-infra1232-normal-approved` and `plan-workflow-equal-1232`, retaining its check id and selector.

The model's README names its kind (Quint or Lean), protocol, owner issue, modeled code paths, properties and their kinds (hold, violate, witness or temporal), and planted faults or mutants.
For each fault it names the property or theorem that must break, or documents the missing property or unnecessary rule, as plan-workflow does.
It also names the Go comparison tests, deep parts, bounds at each depth, and exact commands of each checker step.
A change to a command or bound updates every place that holds it: the job and deep parts in `ci-job-models.yaml`, the model's README, and each check's `procedure_text` in its declaration file.
Fixture and airlock use `.dispatch/spec/models.yaml`; plan-workflow uses `.dispatch/spec/plan-workflow.yaml` and `.dispatch/spec/plan-workflow-setups.yaml`.
Update the units' `BAZEL_TARGETS` and steps targets in `.github/ci/jobs/BUILD.bazel` for changed reads, and the job's bounds in `.github/ci-notes/ci.md`.
The README's "Deep parts" gives each part's check step as a block, line for line, as it gives the fast job's steps.

A new model adds its job to `ci-job-models.yaml` under a `ci.yaml` job of its own in this form, with `BAZEL_UNIT` and `BAZEL_TARGETS`, its steps target, an output of the `changes` job and a line in `ci-ok`'s `needs:` ([joining a job to the router](../../docs/solutions/github/join-a-job-to-the-ci-router.md)), its deep parts as legs of `formal-models-deep`, whose steps gate on `matrix.part`, with what they read in that job's steps target and its model in the `case` of `.github/scripts/formal-models-deep-outcomes.sh`, which that job's outcomes step runs, its checks under a requirement node in `.dispatch/spec`, its README, and a line in the table above.
Fixture and airlock declare their checks in `models.yaml`; plan-workflow declares its checks in `plan-workflow.yaml` and `plan-workflow-setups.yaml`.
A Quint model's steps target reads `.github/scripts/quint-check.sh`, so a change to the script runs every Quint model's job, and `formal-models-deep`'s steps target names it among what its legs read.

For a Quint model with a Go comparison, use [`modelreplay.Quint`](../../packages/envoy/modelreplay/quint.go) to generate traces with a fixed seed and explicit bounds.
It fails, and does not skip, when the pinned Quint is off `PATH` or the exported `QUINT_HOME` lacks its pinned evaluator.
Use `modelreplay.Replay` to apply each recorded action in Go and compare the result with the model state.
Traces contain only the actions that the model took, so test refused actions separately if Go could allow more actions than the model.
The [lock test](../../packages/envoy/modelreplay/fixturelock/lock_test.go) shows both comparisons.
Declare each repository file the test reads in the `data` of its `go_test` in the package's `BUILD.bazel`, so a change to that file reaches the test.
The package that holds the file makes it visible to the test's package: an `exports_files` entry for one file or a `filegroup` for several, with the test's package in its `visibility`.
The [lock test's target](../../packages/envoy/modelreplay/fixturelock/BUILD.bazel) names `//tests/models:fixture/fixture.qnt`, which [`tests/models/BUILD.bazel`](BUILD.bazel) exports to `//packages/envoy/modelreplay/fixturelock`.
