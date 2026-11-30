# Formal models

Keep a protocol model that spans products in `tests/models/<protocol>/`, with the directory name equal to the model ID.
Keep a model of one package beside that package, as the [airlock](../../packages/envoy/internal/cipher/proxyrules/lean/) does.
A model under `packages/<product>/` can only list code from that product.
Each model has a README that says what it covers and what it leaves out.

## Manifest

[`manifest.json`](manifest.json) is the list of models.
The top-level `schema` is `1`, and `models` is the array of model entries.
Paths are relative to the repository root unless stated otherwise.

| Field | Meaning |
| --- | --- |
| `id` | A unique model ID with lowercase letters, digits and single hyphens, starting with a letter. |
| `kind` | The checker family, `quint` or `lean`. |
| `dir` | The model's directory. |
| `code` | The modelled files or directories whose changes select this model. |
| `quint.main` | The main Quint file relative to `dir`. |
| `quint.module` | The main module in that file. |
| `quint.tests` | An array of files relative to `dir` that `quint test` runs, which can be empty. |
| `lean.exe` | The binary that `lake build` produces under `.lake/build/bin/`. |
| `lean.proofs` | The file relative to `dir` used to match build errors to theorems. |
| `lean.axioms_script` | The script that prints each theorem's axioms and rejects axioms beyond Lean's three. |
| `lean.exe_env` | The variable that tells the Go tests where to find the built model. |
| `properties` | A nonempty array of properties with unique identifier `name` values and a `kind` of `hold`, `violate` or `witness`. |
| `properties[].theorem` | A Lean theorem's qualified name for a property checked by the Lean build and axioms script. |
| `properties[].go_test` | The `go_tests[].name` entry to use instead of a Quint definition or Lean theorem. |
| `properties[].temporal` | An optional Boolean for a Quint definition that only the exhaustive stage checks when `true`. |
| `go_tests` | An optional array of Go checks, each with a unique `name`, a Go `module` directory, a `package` relative to that module, a `run` pattern and an optional `fuzz` target. |
| `faults` | An array of planted faults, each with a unique `name`, a unified diff `patch` that applies with `-p1`, and a `violates` property name. |
| `depths` | The two profiles, `ci` and `deep`. |
| `depths.<depth>.simulate` | Optional Quint bounds: `seed` as a string, `samples`, `steps`, and optional `main` and `module` overrides. |
| `depths.<depth>.exhaustive` | Optional Quint bounds: TLC `workers`, JVM `heap` (for example `2G`), and optional `main` and `module` overrides. |
| `depths.<depth>.exhaustive.timeout` | Optional positive Go duration (for example `1800s` or `4h`) for each TLC run at `ci` or `deep`. The default is `1800s`. A run that reaches this limit gives `NORESULT`. See [the deep budget and Job deadline](#tlc-time-bounds). |
| `depths.<depth>.fuzz` | The Go duration for a Lean model's fuzz stage. |
| `inputs` | An array whose entries have a `path`, a `depth` of `ci` or `deep`, and a `use` of `quint-test` or `go-test-data`. |

A `hold` property must have no counterexample, a `violate` property must have one, and a `witness` must be reached.
A Quint property without `go_test` names a definition in the main module.
For simulation, a witness is an observation and a `hold` or `violate` property is an invariant.
The exhaustive stage checks the selected non-temporal Quint `hold` invariants together in one TLC run per model and depth.
If TLC reports that the combined invariant was violated, the runner checks each invariant separately to identify the failures.
Each fault names a `hold` or `witness` property of the same model and runs alone in a scratch copy.
The fault counts as caught only when the checker refutes the named property.

A sampled search that finds no trace shows nothing about whether a trace exists.
So when a run has both the `simulate` and the `exhaustive` stage of a depth, simulation decides only what it finds.
If simulation finds no trace for a witness, an expected violation or a fault, it prints a `note:` line and gives no verdict, and TLC decides that check.
A trace that simulation finds is a run of the model: a reached witness and an expected violation pass, and a fault is caught when simulation refutes its named property.
Reaching a witness in the faulted model shows that the fault was not caught, so that fault fails.
When both stages run the same main file and module, TLC skips each check that a simulated trace decided.
When they run different entries, TLC checks every property, witness and fault itself.
TLC checks a fault only after its unpatched property passes.

Simulation still passes a `hold` invariant if it finds no violation, and fails it if it finds one.
TLC still checks the `hold` invariants, and it always checks temporal properties and their faults.
A checker error, such as a timeout, still gives `NORESULT`.
Without the exhaustive stage, as at the `sim` depth or with `--stage simulate`, a search that finds no trace fails its check.

The `ci` depth runs in the `formal-models` CI job.
The `deep` depth uses larger bounds, runs both sets of inputs and runs on main on a schedule.
A `quint-test` input adds a file for `quint test`.
A `go-test-data` input adds its absolute path to `LEGION_MODEL_INPUTS`, one path per line.

### TLC time bounds

The timeout applies to the combined run, individual checks, reruns after a violation and planted fault runs.
The validator rejects the manifest if the sum of the `deep` TLC and fuzz bounds exceeds 350 minutes.
It adds each Lean model's `deep` fuzz time and each Quint model's timeout multiplied by its number of TLC runs.
If both stages use the same main file and module, the count assumes simulation finds every trace it needs.
It counts one combined hold run if there are non-temporal hold invariants, plus each temporal property and each of its faults.
Otherwise it also counts each non-temporal witness and expected violation, and each non-temporal fault that TLC can check.
The count excludes reruns after a violation.

The Kubernetes Job and its pod use the same `activeDeadlineSeconds`.
The deadline is 1,800 seconds for setup plus the TLC timeout multiplied by the number of exhaustive-only runs.
The command rounds the deadline up to a whole second.
This count includes all planted fault runs that TLC can check because the Job does not simulate.

## Command

Use Python 3.10 or later and run these commands from the repository root.

```text
python3 tests/models/models.py validate
python3 tests/models/models.py list [--json]
python3 tests/models/models.py run (<model>... | --all) --depth ci|deep|sim [--seed S --samples N [--steps K]]
        [--stage <stage>]... [--property <name>]... [--changed-since <rev>] [--report <file>] [--summary <file>]
python3 tests/models/models.py job <model> --depth ci|deep --stage exhaustive --image <image> [--commit <sha>]
        [--node-selector KEY=VALUE]... [--runtime-class NAME] [--label KEY=VALUE]...
python3 tests/models/models.py tools [--java]
```

`validate` checks the manifest, including whether each fault applies to the current tree, without running a checker.
`list` prints the models and their fields, including the effective timeout at each exhaustive depth.
`list --json` prints the manifest as stored.
`run` installs the tools and then runs the selected checks.
The Quint stages are `typecheck`, `test`, `simulate`, `exhaustive` and `go-tests`.
The Lean stages are `build`, `axioms`, `go-tests` and `fuzz`.
The `sim` depth runs only Quint simulation with the requested seed and sample count.
If `--steps` is absent, `sim` uses the model's `ci` simulation step count or Quint's default of 20.
`--changed-since` selects models from the diff between the given revision and `HEAD`.
Go checks also select the model when an import or a local module replacement changes.
A change to the manifest, runner, tool pins, fetch helper or installer selects every model.
`--report` writes model verdicts and Go events in `go test -json` format.
`--summary` writes a Markdown line for each check, including its model, property or witness, any planted fault, and the verdict.

| Exit | Meaning |
| --- | --- |
| `0` | Every selected check passed. |
| `1` | A check failed (`FAIL`) or gave no result (`NORESULT`). |
| `2` | The manifest or command arguments are invalid. |
| `3` | No check failed, but at least one did not run (`NOTRUN`). |

A checker that exits without reporting a verdict does not pass.
A Go package that cannot build and a selected top-level Go test that skips or does not run give no result.

## Replay a Quint model against Go

Use [`modelreplay.Quint`](../../packages/envoy/modelreplay/quint.go) from `github.com/sjawhar/envoy/modelreplay` to generate Informal Trace Format (ITF) traces with a fixed seed and explicit bounds.
The helper fails the test if Quint or its pinned evaluator is missing, or if it cannot read the generated traces.
Use `modelreplay.Replay` with an adapter that applies each recorded action and compares Go with the resulting model state.
The adapter can read the state index, action, nondeterministic picks and decoded model variables.
Replay stops at the first adapter error and reports the state index and action.
Traces only contain actions the model took, so check refused actions separately if Go could allow more transitions than the model.
The [lock test](../../packages/envoy/modelreplay/fixturelock/lock_test.go) shows both comparisons.

Declare repository files the test reads with `//ci:reads` comments after the package clause.
In the manifest, name the Go check under `go_tests` and refer to it from a `hold` property's `go_test` field.
For a daemon replay, name the test `Test<Model>ModelAgreesWithTheCode` and use an exact `^Test…$` pattern in the manifest.
Add its name to `MODEL_REPLAY_TESTS` in `.github/scripts/ci_job_reads.py`.
Update both daemon-go `-skip` patterns to match the patterns that list derives.
Only `formal-models` runs the replay.
The runner copies the test's module and its repository-local `replace` targets before building with `GOWORK=off`.
Run just the Go check with `python3 tests/models/models.py run <model> --depth ci --stage go-tests`.

## Tools and Java

`tools` installs Quint and its Rust evaluator through [the pinned installer](../../.github/actions/install-model-tools/install.sh).
The tools directory is `$MODELS_TOOLS_DIR` or `${TMPDIR:-/tmp}/legion-models-tools`.
[The pin file](../../.github/ci-tools.yaml) supplies the versions and checksums for Quint, the Rust evaluator, Apalache, Temurin and elan.
The installer places the Rust evaluator under `QUINT_HOME` and, with `--java`, installs Apalache there and provides a Temurin Java runtime.
Quint must not fetch these tools because its downloads do not verify the pinned checksums.
If Quint says it is fetching the evaluator or downloading Apalache, the check returns `NORESULT`.
The Lean project's `lean-toolchain` pins its compiler, and the runner installs elan when `lake` is not on `PATH`.
The runner and the CI action use [the same elan installer](../../.github/actions/install-elan/install.sh).

Do not run Java in a development pod.
Without `MODELS_JAVA=1`, the exhaustive stage prints `NOTRUN` for each remaining check and includes the build Job command.
Set `MODELS_JAVA=1` only in CI or in a build Job that runs the exhaustive check.
The command installs Java and Apalache only if the selected checks include an exhaustive Quint check.
`job` prints a Kubernetes Job as JSON without submitting it or including credentials.
The Job fetches the one commit `--commit` names, which defaults to `HEAD`, from the public repository, and runs the same command with Java enabled.

Pass a Debian or Ubuntu image to the required `--image` option.
Before the fetch, the Job uses APT to install Python 3, PyYAML, Git, curl, CA certificates and patch from signed distribution packages.
The tools installer imports PyYAML to read the pins, and the runner uses patch to apply planted faults.
Your cluster's admission rules may require a node selector, a runtime class or pod template labels.
Replace the build class placeholder and adjust the placement options for your cluster:

```sh
python3 tests/models/models.py job fixture --depth ci --stage exhaustive \
  --image docker.io/library/debian:bookworm-slim@sha256:e67eeead736ff7bbe258ef088bff683635c561b1fcfefad0806c1df4ab49ce0e \
  --node-selector 'cloud.google.com/compute-class=<a build class>' --runtime-class gvisor
```

## Add a model

1. Copy the [fixture](fixture/) to the appropriate directory.
2. Describe the model's scope and omissions in its README.
3. Add the model's properties, fault patches and bounds to the manifest.
4. Run `validate` and the model at depth `ci`.
5. Check that each fault is caught by the property it names.
6. Check the exhaustive verdict in CI or a build Job if it did not run locally.
