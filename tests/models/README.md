# Formal models

Each formal model of this repository lives in a directory of its own, with a README that holds its commands and bounds.
A model of a protocol across products lives under `tests/models/<protocol>/`, and a model of one package lives beside that package.

| Model | Kind | Directory | CI job | Deep parts |
| --- | --- | --- | --- | --- |
| fixture | Quint | [`tests/models/fixture`](fixture/) | `model-fixture` | `fixture-simulate`, `fixture-tlc` |
| airlock | Lean | [`packages/envoy/internal/cipher/proxyrules/lean`](../../packages/envoy/internal/cipher/proxyrules/lean/) | `model-airlock` | `airlock-fuzz` |

## Run a model

A person, an agent in a pod and CI run a model with the checker's own commands, at the pinned versions and with the same arguments, so each gets the same verdicts for the same commit.
Run each command from the repository root.

1. Install the pinned tools.
   For a Quint model, [`.github/actions/install-model-tools/install.sh`](../../.github/actions/install-model-tools/install.sh) installs Quint and its Rust evaluator, each from its row of [`.github/ci-tools.yaml`](../../.github/ci-tools.yaml) with its digest checked, and puts the evaluator where Quint looks for it, since Quint downloads it with no checksum when it finds none.
   It prints `NAME=value` lines: export them, and put Quint's directory on `PATH`:

   ```bash
   tool_settings=$(bash .github/actions/install-model-tools/install.sh "$TMPDIR/model-tools") && {
     while IFS= read -r setting; do export "$setting"; done <<< "$tool_settings"
     export PATH="${QUINT%/*}:$PATH"
   }
   ```

   With `--java` before the directory, it also installs the pinned Java runtime and Apalache's distribution, whose jar holds the TLC that Quint runs, and prints `JAVA_HOME` and `APALACHE_VERSION`; then also `export PATH="$JAVA_HOME/bin:$PATH"`, since Quint runs TLC as the `java` that `PATH` finds.
   Use `--java` only in CI or in a build Job: no pod holds a JDK, so the TLC commands of a model run only there.
   The installer needs Linux (x86_64 or aarch64) with GNU coreutils, bash 4.2 or later, curl, tar, and Python 3 with PyYAML.

   For a Lean model, [`.github/actions/install-elan/install.sh`](../../.github/actions/install-elan/install.sh) installs elan from its pinned row, and `lake` installs the toolchain the model's `lean-toolchain` names on its first build:

   ```bash
   bash .github/actions/install-elan/install.sh "$TMPDIR/elan"
   export ELAN_HOME="$TMPDIR/elan" PATH="$TMPDIR/elan/bin:$PATH"
   ```

2. Set `RUNNER_TEMP` to a scratch directory and `GITHUB_OUTPUT` to a file in it, as CI does: `export RUNNER_TEMP=$(mktemp -d) && export GITHUB_OUTPUT=$RUNNER_TEMP/output`.
   A deep part's step writes there what names its trace, such as the simulator's seed, which CI's upload of the trace reads.
3. Run the commands the model's README gives, one block per step of its CI job.
   Run a multi-line block as a script (`bash -e`), as CI does.

## What a model's job and its README hold

CI runs each model's fast check in a job of its own: a job of [`ci.yaml`](../../.github/workflows/ci.yaml) named `model-<id>`, which calls [`.github/workflows/ci-job-models.yaml`](../../.github/workflows/ci-job-models.yaml) with `job: model-<id>`, where a job of the same id, with no `name:` and carrying `if: inputs.job == 'model-<id>'`, holds its steps.
Its check run is `model-<id> / model-<id>`.
The router's `changes` job runs it for a change to what it reads: a gate file, `.github/ci-gates/model-<id>.py`, names the model's directory, the code its README names, and every other file the job reads, and the job's Go commands add the Go packages they compile.
The job ends with the `ci-ok-report` step, as every job of `ci.yaml` does, and its `timeout-minutes` is its limit: the model's checks end within 5 minutes on the CI runner, and a model whose checks do not fit runs them as legs of a matrix, each a job within that limit.

Each step of the job is one checker command and one check, with an `id:` of its own, and the model's README gives the same command line:

- a Quint model: `quint typecheck`; `quint test`; the hold properties in one `quint run --invariants …` with a fixed seed; each violate property, and each witness as the run of its negation, in one `quint run --invariant …` that must find a violation; each temporal property in a `quint verify --backend=tlc --no-invariant --temporal …`; each planted fault applied alone with `git apply`, which must give a violation of the property it names, and reverted; the hold properties in `quint verify --backend=tlc --invariants …`; and each Go test that holds code to the model.
  A step that needs a trace reads the `status` of Quint's `--out` JSON with `jq`, since Quint exits 1 for a violation and for an error alike, and passes only on `violation`; where the simulator gives `ok`, it says the simulator gave no verdict and runs `quint verify --backend=tlc` with the same invariant, whose `violation` alone passes it.
  A step before the first TLC step starts the pinned `apalache-mc server` on `localhost:8822`, where Quint looks for one before it starts its own, and writes TLC's bounds to the JSON file `--tlc-config` names.
- a Lean model: `lake build`; its axioms check; each Go test that compares code with the model; each Go fuzz test for its fast fuzz time; and each mutant applied alone with `git apply` and reverted, whose patch's `# caught-by:` line names what must catch it.

CI runs every model's deep parts in one job, `formal-models-deep` of `ci.yaml`, whose steps are the job `formal-models-deep` of `ci-job-models.yaml`, each part a leg of its matrix named `<id>-<part>`, with a `timeout-minutes` of its own of 360 or less.
Each leg's check run is `formal-models-deep / formal-models-deep (<id>-<part>)`.
It runs on the daily schedule on `main`, and on a dispatch of a branch: `gh workflow run ci.yaml --ref <branch> -f formal-models-deep=true`, with `-f formal-models-models='<id> ...'` to run the parts of those models alone.
No pull request or merge group runs it, and no merge waits for it.
The job's gate, `.github/ci-gates/formal-models-deep.py`, names what its legs read.
Each part's check step prints the model, the commit and its bounds, and is one checker command at the model's deep bounds:

- a Quint model's simulator part: the hold properties in one `quint run --invariants …` on one thread, at a seed the step draws, prints and hands to `--seed`, since Quint 0.35.0 prints a run's seed only where the run finds a violation, with `--out-itf` writing the trace to `<id>-<property>-<seed>.itf.json`.
- a Quint model's TLC part: the module `quint compile --target=tlaplus` writes, against the pinned `apalache-mc server` a step before it starts, run by TLC's own command, `java … tlc2.TLC`, with the config `quint verify --backend=tlc` writes and `-dumpTrace json <id>-<property>-tlc.json`, since Quint's TLC path keeps no trace.
- a Go fuzz test: `go test -fuzz` for its deep fuzz time, from the committed seeds and the corpus the part restores and, on `main`, saves with `actions/cache`.

A part that fails keeps its trace, or the input a fuzz test failed on, as an artifact of the run named by the model, the property or fuzz test, and the seed, and fails the run, which is the alert.

The model's README names its kind (Quint or Lean), its protocol, its owner issue, the code paths it models, its properties with the kind of each (hold, violate, witness or temporal), its planted faults or mutants with the one property or theorem each must break, the Go tests that hold code to it, its deep parts, its bounds at each depth, and the exact commands of each step of its job.
The model's job, its deep parts and its README are the only places that hold its commands and bounds.
The README's "Deep parts" gives each part's check step as a block, line for line, as it gives the fast job's steps.

A new model adds its job to `ci-job-models.yaml` under a `ci.yaml` job of its own in this form, with its gate file, an output of the `changes` job and a line in `ci-ok`'s `needs:` ([joining a job to the router](../../docs/solutions/github/join-a-job-to-the-ci-router.md)), its deep parts as legs of `formal-models-deep`, whose steps gate on `matrix.part`, with what they read in that job's gate, its README, and a line in the table above.
