# Formal models

Each formal model of this repository lives in a directory of its own, with a README that holds its commands and bounds.
A model of a protocol across products lives under `tests/models/<protocol>/`, and a model of one package lives beside that package.

| Model | Kind | Directory | CI job |
| --- | --- | --- | --- |
| fixture | Quint | [`tests/models/fixture`](fixture/) | `model-fixture` |
| airlock | Lean | [`packages/envoy/internal/cipher/proxyrules/lean`](../../packages/envoy/internal/cipher/proxyrules/lean/) | `model-airlock` |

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

2. Set `RUNNER_TEMP` to a scratch directory, as CI does: `export RUNNER_TEMP=$(mktemp -d)`.
3. Run the commands the model's README gives, one block per step of its CI job.
   Run a multi-line block as a script (`bash -e`), as CI does.

## What a model's job and its README hold

CI runs each model's fast check in a job of its own: a job of [`ci.yaml`](../../.github/workflows/ci.yaml) named `model-<id>`, which calls [`.github/workflows/ci-job-models.yaml`](../../.github/workflows/ci-job-models.yaml) with `job: model-<id>`, where a job of the same id, named `fast` and carrying `if: inputs.job == 'model-<id>'`, holds its steps.
Its check run is `model-<id> / fast`.
The router's `changes` job runs it for a change to what it reads: a gate file, `.github/ci-gates/model-<id>.py`, names the model's directory, the code its README names, and every other file the job reads, and the job's Go commands add the Go packages they compile.
The job ends with the `ci-ok-report` step, as every job of `ci.yaml` does, and its `timeout-minutes` is its limit: the model's checks end within 5 minutes on the CI runner, and a model whose checks do not fit runs them as legs of a matrix, each a job within that limit.

Each step of the job is one checker command and one check, with an `id:` of its own, and the model's README gives the same command line:

- a Quint model: `quint typecheck`; `quint test`; the hold properties in one `quint run --invariants …` with a fixed seed; each violate property, and each witness as the run of its negation, in one `quint run --invariant …` that must find a violation; each temporal property in a `quint verify --backend=tlc --no-invariant --temporal …`; each planted fault applied alone with `git apply`, which must give a violation of the property it names, and reverted; the hold properties in `quint verify --backend=tlc --invariants …`; and each Go test that holds code to the model.
  A step that needs a trace reads the `status` of Quint's `--out` JSON with `jq`, since Quint exits 1 for a violation and for an error alike, and passes only on `violation`; where the simulator gives `ok`, it says the simulator gave no verdict and runs `quint verify --backend=tlc` with the same invariant, whose `violation` alone passes it.
  A step before the first TLC step starts the pinned `apalache-mc server` on `localhost:8822`, where Quint looks for one before it starts its own, and writes TLC's bounds to the JSON file `--tlc-config` names.
- a Lean model: `lake build`; its axioms check; each Go test that compares code with the model; each Go fuzz test for its fast fuzz time; and each mutant applied alone with `git apply` and reverted, whose patch's `# caught-by:` line names what must catch it.

The model's README names its kind (Quint or Lean), its protocol, its owner issue, the code paths it models, its properties with the kind of each (hold, violate, witness or temporal), its planted faults or mutants with the one property or theorem each must break, the Go tests that hold code to it, its deep parts, its bounds at each depth, and the exact commands of each step of its job.
The model's job, its deep parts and its README are the only places that hold its commands and bounds.

A new model adds its job to `ci-job-models.yaml` under a `ci.yaml` job of its own in this form, with its gate file, an output of the `changes` job and a line in `ci-ok`'s `needs:` ([joining a job to the router](../../docs/solutions/github/join-a-job-to-the-ci-router.md)), its README, and a line in the table above.
