# Formal models

Each formal model of this repository lives in a directory of its own, with a README that holds its commands and bounds.
A model of a protocol across products lives under `tests/models/<protocol>/`, and a model of one package lives beside that package.

| Model | Kind | Directory | CI job | Deep parts |
| --- | --- | --- | --- | --- |
| fixture | Quint | [`tests/models/fixture`](fixture/) | `model-fixture` | `fixture-simulate`, `fixture-tlc` |
| airlock | Lean | [`packages/envoy/internal/cipher/proxyrules/lean`](../../packages/envoy/internal/cipher/proxyrules/lean/) | `model-airlock` | `airlock-fuzz` |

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
   Use `--java` only in CI or in a build Job: no pod holds a JDK, so the TLC commands of a model run only there.
   The installer needs Linux (x86_64 or aarch64) with GNU coreutils, bash 4.2 or later, curl, tar, and Python 3 with PyYAML.

   For a Lean model, [`.github/actions/install-elan/install.sh`](../../.github/actions/install-elan/install.sh) installs elan from its pinned row, and `lake` installs the toolchain the model's `lean-toolchain` names on its first build:

   ```bash
   bash .github/actions/install-elan/install.sh "$TMPDIR/elan"
   export ELAN_HOME="$TMPDIR/elan" PATH="$TMPDIR/elan/bin:$PATH"
   ```

2. Set `RUNNER_TEMP` to a scratch directory and `GITHUB_OUTPUT` to a file in it, as CI does: `export RUNNER_TEMP=$(mktemp -d) && export GITHUB_OUTPUT=$RUNNER_TEMP/output`.
   [`quint-check.sh`](../../.github/scripts/quint-check.sh) writes there `seed=<seed>` from its `test`, `hold` and `violate` kinds, and `itf=<path>`, the path at which it keeps a violation's trace, from `hold` and `violate`; CI's upload of a deep part's trace reads both.
3. Run the commands the model's README gives, one block per step of its CI job.
   Run a multi-line block as a script (`bash -e`), as CI does.

## What a model's job and its README hold

CI runs each model's fast check in a job of its own: a job of [`ci.yaml`](../../.github/workflows/ci.yaml) named `model-<id>`, which calls [`.github/workflows/ci-job-models.yaml`](../../.github/workflows/ci-job-models.yaml) with `job: model-<id>`, where a job of the same id, with no `name:` and carrying `if: inputs.job == 'model-<id>'`, holds its steps.
Its check run is `model-<id> / model-<id>`.
The router's `changes` job runs it for a change to what it reads: a gate file, `.github/ci-gates/model-<id>.py`, names the model's directory, the code its README names, and every other file the job reads, and the job's Go commands add the Go packages they compile.
The job ends with the outcomes step and the results step below, and then the `ci-ok-report` step, as every job of `ci.yaml` does, and its `timeout-minutes` is its limit: the model's checks end within 5 minutes on the CI runner, and a model whose checks do not fit runs them as legs of a matrix, each a job within that limit.

Each step of the job is one checker command and one check, with the `id:` `check-<check id>`, where the check id is `<id>-<what it shows>`, and the model's README gives the same command line; no other step's id begins `check-`:

- a Quint model: the typecheck; the model's own tests; the hold properties in one simulator run with a fixed seed; each violate property, and each witness as the run of its negation, in one simulator run that must find a violation; each temporal property in TLC, one run for each, apart from the model's invariants; each planted fault applied alone with `git apply`, which must give a violation of the property it names, and reverted; the hold properties in TLC; and each Go test that holds code to the model.
  Each of these Quint checks is one call of [`.github/scripts/quint-check.sh`](../../.github/scripts/quint-check.sh), the same for every Quint model, from the model's directory; no model keeps a copy of it or a script of its own.
  Its kinds are `typecheck`, which runs `quint typecheck`; `test`, `quint test` at a seed and a count of samples; `hold`, one `quint run --invariants …` of a list of properties, which passes only where the `status` of Quint's `--out` JSON is `ok`; `violate`, one `quint run --invariant …` of one property or expression, which passes only on `violation`, and with `--tlc-fallback`, where the simulator gives `ok`, which is no verdict, runs TLC's own command on the module transpiled with the same invariant, which passes only on TLC's exit 12; and `tlc`, TLC's own command on the module Quint transpiles, which keeps TLC's trace and passes only on TLC's exit 0 for `hold`, and for `violation` only on 12, an invariant broken, or with `--temporal` only on 13, a temporal property broken; every other exit fails the step and the script names it.
  The script runs TLC itself rather than through `quint verify --backend=tlc`, whose `--out` reads `violation` for TLC's exits 10 to 14, an assumption, a deadlock, a liveness or an assertion break as well as an invariant's.
  A model with a temporal property gives it a step of its own, the `tlc` kind with `--temporal`, whose config holds one `PROPERTY` line for the property and no `INVARIANT` line, so that a broken invariant cannot stand for it: `quint-check.sh tlc hold --temporal <model>.qnt "$RUNNER_TEMP/traces/<id>-<property>-tlc.json" <property>`, the script's path spelled from the model's directory as its other steps spell it, at the job's TLC bounds (`--heap`, `--workers`), and for a planted fault that must break it, `tlc violation --temporal` with the same arguments after the patch is applied.
  Such a step runs only in CI or in a build Job, after the step that starts the Apalache server, as every TLC step does.
  The script reads the `--out` of Quint's simulator because Quint exits 1 for a violation and for an error alike, prints the trace of a violation, and its header gives each kind's arguments, options and exit statuses.
  A step before the first TLC step starts the pinned `apalache-mc server` on `localhost:8822`, where Quint looks for one before it starts its own.
- a Lean model: `lake build`; its axioms check; each Go test that compares code with the model; each Go fuzz test for its fast fuzz time; and each mutant applied alone with `git apply` and reverted, whose patch's `# caught-by:` line names what must catch it.

Each check step is one check of [`.dispatch/spec/models.yaml`](../../.dispatch/spec/models.yaml): a `type: check` node of that id that serves the model's `type: requirement` node there, with `procedure: program` and `test: {runner: models, selector: "<id> <check id>", job: model-<id> / model-<id>}`, whose `job` names the job as GitHub names its check run.
The outcomes step, `id: outcomes` with `if: ${{ !cancelled() }}` and `env: STEPS: ${{ toJSON(steps) }}`, runs [`.github/scripts/model-outcomes.sh`](../../.github/scripts/model-outcomes.sh) `<id> 'model-<id> / model-<id>'`, whose header gives its rules: it writes one line, `<check id>=<outcome>`, for each check step, its outcome as GitHub gives it, and fails the job, after it writes them, where a check step that ran has no check there or a check there has no step.
The results step, `Report the results of this job's spec checks`, runs [`.github/actions/dispatch-results`](../../.github/actions/dispatch-results/README.md) with `if: ${{ !cancelled() }}`, `continue-on-error: true` and `outcomes: ${{ steps.outcomes.outputs.outcomes }}`, so that Dispatch holds each check's result at the commit the job tested: a step's success is a pass, its failure a fail, and any other outcome, `skipped` and `cancelled` among them, a check that could not run.

CI runs every model's deep parts in one job, `formal-models-deep` of `ci.yaml`, whose steps are the job `formal-models-deep` of `ci-job-models.yaml`, each part a leg of its matrix named `<id>-<part>`, with a `timeout-minutes` of its own of 360 or less.
Each leg's check run is `formal-models-deep / formal-models-deep (<id>-<part>)`.
It runs on the daily schedule on `main`, and on a dispatch of a branch: `gh workflow run ci.yaml --ref <branch> -f formal-models-deep=true`, with `-f formal-models-models='<id> ...'` to run the parts of those models alone.
No pull request or merge group runs it, and no merge waits for it.
The job's gate, `.github/ci-gates/formal-models-deep.py`, names what its legs read.
Each part's check step prints the model, the commit and its bounds, and is one checker command, or one call of `quint-check.sh`, at the model's deep bounds:

- a Quint model's simulator part: the `hold` kind with no `--seed`. Quint 0.35.0 prints a run's seed only where the run finds a violation, so the script draws a new seed, prints it and hands it to `--seed`, and writes it to `GITHUB_OUTPUT` with the path of the trace it keeps on a violation: `$RUNNER_TEMP/traces/<id>-hold-<property>-<seed>.itf.json` for a part of one property, and `$RUNNER_TEMP/traces/<id>-hold-<seed>.itf.json` for a part of several, since one run of several does not say which broke.
- a Quint model's TLC part: the `tlc` kind, TLC's own command, `java … tlc2.TLC`, on the module `quint compile --target=tlaplus` writes against the pinned `apalache-mc server` a step before it starts, with `-dumpTrace json` at the path the call names, such as `$RUNNER_TEMP/traces/<id>-hold-tlc.json`, since Quint's TLC path keeps no trace.
- a Go fuzz test: `go test -fuzz` for its deep fuzz time, from the committed seeds and the corpus the part restores and, on `main`, saves with `actions/cache`.

A part that fails keeps its trace, or the input a fuzz test failed on, as an artifact of the run named by the model, the property or fuzz test, and the seed, and fails the run, which is the alert.

Each fixture or airlock part's one check step has the id `check-<id>-<part>`, and is the check `<id>-<part>` of `.dispatch/spec/models.yaml`, in the same form, whose `job` is `formal-models-deep / formal-models-deep`, the check run's name with no leg; a plan-workflow part runs several check steps, each a check of `.dispatch/spec/plan-workflow.yaml` (`tests/models/plan-workflow/README.md`, "The deep run's parts").
The job ends with the outcomes step and with the results step.
The outcomes step runs the script with the leg's model and, for a fixture or airlock part, `--leg <id>-<part>`, so that it takes the leg's one check step alone and none of the other legs' steps, which the leg skips; for a plan-workflow part, it passes the leg and the suffix that the part's read step writes (`OUTCOMES_LEG` and `OUTCOMES_SUFFIX`, as `--leg` and `--suffix`), so that it takes that part's several check steps.

The model's README names its kind (Quint or Lean), its protocol, its owner issue, the code paths it models, its properties with the kind of each (hold, violate, witness or temporal), its planted faults or mutants with the one property or theorem each must break, the Go tests that hold code to it, its deep parts, its bounds at each depth, and the exact commands of each step of its job.
A model's commands and bounds are held in several places, and a change of a command or a bound changes each place that holds it: the steps of its job and its deep parts in `ci-job-models.yaml`; its README, which gives each check step line for line; each check's `procedure_text` in `.dispatch/spec/models.yaml`, which gives its bounds; its gate file, `.github/ci-gates/model-<id>.py`, and `.github/ci-gates/formal-models-deep.py`, which pin each step that runs `go test` by its exact text; and the sections of `.github/ci-notes/ci.md` on its jobs, which give its bounds.
The README's "Deep parts" gives each part's check step as a block, line for line, as it gives the fast job's steps.

A new model adds its job to `ci-job-models.yaml` under a `ci.yaml` job of its own in this form, with its gate file, an output of the `changes` job and a line in `ci-ok`'s `needs:` ([joining a job to the router](../../docs/solutions/github/join-a-job-to-the-ci-router.md)), its deep parts as legs of `formal-models-deep`, whose steps gate on `matrix.part`, with what they read in that job's gate and its model in the map of that job's outcomes step, its checks in `.dispatch/spec/models.yaml` in the same form, under a requirement node of its own, its README, and a line in the table above.
A Quint model's gate reads `.github/scripts/quint-check.sh`, so a change to the script runs every Quint model's job, and `formal-models-deep`'s gate names it among what its legs read.
