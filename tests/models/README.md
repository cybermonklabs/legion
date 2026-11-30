# Formal models

Keep a protocol model that spans products in `tests/models/<id>/`.
Keep a model of one package beside that package, as the [airlock](../../packages/envoy/internal/cipher/proxyrules/lean/) does.
A model under `packages/<product>/` can list only code from that product.

## Manifest

[`manifest.json`](manifest.json) lists the models.
The top-level `schema` is `1`, and `models` is the array of model entries.
Paths are relative to the repository root unless stated otherwise.

| Field | Meaning |
| --- | --- |
| `id` | Unique ID starting with a lowercase letter, with lowercase letters, digits and single hyphens. |
| `kind` | Checker family: `quint` or `lean`. |
| `protocol` | Sentence that says which protocol or code the model describes. |
| `owner` | Dispatch key of the issue that owns the model. |
| `dir` | Model directory. |
| `code` | Files or directories that the model describes. |
| `quint.main` | Main Quint file relative to `dir`. |
| `quint.module` | Main module in that file. |
| `quint.tests` | Files relative to `dir` that contain `quint test` checks, or an empty array. |
| `lean.exe` | Binary that `lake build` produces under `.lake/build/bin/`. |
| `lean.proofs` | File that declares the Lean theorems, relative to `dir`. |
| `lean.axioms_script` | Script that checks the theorems' axioms. |
| `lean.exe_env` | Environment variable that gives the Go tests the path to the built model. |
| `properties` | Nonempty array of properties with unique `name` identifiers and a `kind` of `hold`, `violate` or `witness`. |
| `properties[].theorem` | Qualified Lean theorem name. Only `hold` properties may name one. |
| `properties[].go_test` | Name of a `go_tests` entry to use instead of a Quint definition or Lean theorem. Only `hold` properties may name one. |
| `properties[].temporal` | Boolean on a Quint property. Set it to `true` exactly when the definition is declared `temporal`. |
| `go_tests` | Optional array of Go checks with a unique `name`, a Go `module` directory, a `package` relative to that module, and a `run` pattern. Lean models may also name a `fuzz` target. |
| `go_tests[].tags` | Optional array of Go build tags, each matching `[A-Za-z0-9_.]+`. |
| `faults` | Array of planted faults, each with a unique `name`, a unified diff `patch` that applies with `-p1`, and a `violates` property name. |
| `depths` | Bounds for two profiles: `ci` and `deep`. |
| `depths.<depth>.limit` | Positive Go duration from the first check to the last, excluding tool installation. Required at `ci` and at most `5m` there. Optional at `deep`. |
| `depths.<depth>.seeds` | Optional nonempty array of unsigned 64-bit integer strings for Go tests. Accepts decimal and `0x`, `0b` and `0o` prefixes. |
| `depths.<depth>.cases` | Optional positive integer for the number of fixed test cases. |
| `depths.<depth>.simulate` | Quint simulation settings: positive `samples` and `steps`, optional `main` and `module` overrides, and a `seed` string required at `ci` and forbidden at `deep`. |
| `depths.<depth>.exhaustive` | Quint exhaustive settings: positive TLC `workers`, JVM `heap` such as `2G`, and optional `main` and `module` overrides. |
| `depths.<depth>.exhaustive.timeout` | Positive Go duration for each TLC run, default `1800s`. |
| `depths.<depth>.exhaustive.timeouts` | Optional object that overrides `timeout` by run kind: `hold`, `violate`, `temporal`, `witness` or `fault`. |
| `depths.<depth>.fuzz` | Positive Go duration per Go fuzz target. Required at each Lean depth if any `go_tests` entry names a `fuzz` target; not allowed otherwise. |
| `inputs` | Array of additional test inputs, each with a `path`, a `depth` of `ci` or `deep`, and a `use` of `quint-test` or `go-test-data`. |

`validate` requires `README.md` in each model directory as a regular file, not a symlink or directory.

The validator checks the shape of `limit`. `run` does not enforce this limit.

The `go-tests` and `fuzz` stages set `LEGION_MODEL_INPUTS` for each Go command they run in the scratch tree.
The value lists the absolute paths of the selected `go-test-data` inputs in that tree, one path per line.
The value is empty if no such inputs are selected.
If the depth specifies `seeds`, each Go command gets `LEGION_MODEL_SEEDS` as comma-separated decimal integers.
If the depth specifies `cases`, each Go command gets `LEGION_MODEL_CASES` as a decimal count.
The runner leaves each variable unset when the depth does not specify its field.

A `hold` property must have no counterexample, a `violate` property must have one, and a `witness` must be reached.
A Quint property without `go_test` names a definition in the main module.
A witness is a state observation, not a temporal property.
Each fault names a `hold` or `witness` property of the same model.
Each Quint depth needs at least one of `simulate` or `exhaustive`.
Temporal properties, their faults, and faults on witnesses require `exhaustive` at both Quint depths.

### TLC time bounds

Each override must be a positive Go duration such as `90s` or `2h30m`.
A kind without an override uses `timeout`.
The `hold` bound applies to one run for all non-temporal `hold` invariants, not to each invariant separately.
TLC uses the same `hold` bound when it reruns an invariant after a combined violation.
A run that reaches its bound returns `NORESULT`.

The validator checks the 350-minute `deep` budget separately for each model.
For a Lean model, the budget counts the fuzz duration once per Go fuzz target.
For a Quint model, it adds the per-kind bounds for all TLC runs needed when the invariants hold and simulation finds every requested trace.
This counts the combined hold run, if needed, and one run for each temporal property, fault on a temporal property, and fault on a witness.
If simulation is absent or uses a different main file or module, the count also includes every non-temporal `violate` property, witness, and fault on a non-temporal `hold` property.
The count excludes properties and faults checked by Go.

## Commands

Use Python 3.10 or later and run these commands from the repository root.
`validate`, `list` and `run` need `git` on `PATH` to load the manifest and check fault patches.
`run --changed-since` also uses `git` to compare commits.

```sh
python3 tests/models/models.py validate
python3 tests/models/models.py list
python3 tests/models/models.py list --json
python3 tests/models/models.py tools
python3 tests/models/models.py run fixture --depth ci
python3 tests/models/models.py run fixture --depth sim --seed 0x51a7 --samples 10000 --steps 12
python3 tests/models/models.py run --all --depth deep --changed-since HEAD~1
```

`validate` checks paths, declarations, bounds and whether each fault patch applies to the current files.
It does not run the model checkers.
`list` prints each model and its settings, including the effective bounds for all five TLC run kinds.
`list --json` prints the manifest data without adding defaults.

### Run checks

Use `run <model>...` to check named models or `run --all` to check every model.
Put `go` on `PATH` for the `go-tests` and `fuzz` stages.
`--changed-since` also needs `go` when a changed path is under a Go test's module.

If `lake` is not on `PATH`, `run` uses elan from `$ELAN_HOME` or, if unset, `MODELS_TOOLS_DIR/elan`.
When needed, it installs elan there with [the elan installer](../../.github/actions/install-elan/install.sh).
The installer needs Linux (x86_64 or aarch64), GNU coreutils, bash 4.2 or later, curl, tar, and Python 3 with PyYAML.
Elan downloads the toolchain named in the model's `lean-toolchain` file.

Use `--depth ci` or `--depth deep` to choose the manifest profile.
The `ci` profile uses only `ci` inputs, and `deep` also uses `deep` inputs.
Use `--depth sim --seed S --samples N` to run only `simulate` on Quint models.
Set `--steps K` to override the model's `ci` step count, which defaults to 20 if the model does not specify it.
By default, `run` uses every stage for each selected model.
Repeat `--stage <stage>` or `--property <name>` to limit the run to the listed stages or properties.
A stage or property name must belong to at least one of the requested models.

| Model | Stage | What it checks |
| --- | --- | --- |
| Quint | `typecheck` | Types and effects of the main file and any main file overrides at the chosen depth. |
| Quint | `test` | The model's Quint tests and selected `quint-test` files, using the pinned Rust evaluator. |
| Quint | `simulate` | Samples executions for invariants, expected violations and witnesses, using the pinned Rust evaluator. |
| Quint | `exhaustive` | Checks each selected invariant, temporal property, expected violation and witness using TLC. |
| Lean | `build` | The selected Lean theorems and the build of the model executable. |
| Lean | `axioms` | Whether each selected theorem depends only on axioms Lean's kernel admits. |
| Both | `go-tests` | The properties that name a `go_test` entry. |
| Lean | `fuzz` | The properties whose Go tests name a fuzz target, for the selected depth's `fuzz` duration. |

Quint `typecheck` and `test` give results for the model, not for its properties.
At `ci`, `quint run` uses the manifest's `simulate.seed`. At `sim`, it uses `--seed`.
Quint `test` uses the `simulate` sample count, or 10,000 if the depth has no `simulate` entry.
At `ci`, `test` also uses `simulate.seed`, or `0x51a7` if there is no `simulate` entry.
At `deep`, every call to `quint run` or `quint test` draws a new seed and includes it in each result row.
Lean `axioms`, `go-tests` and `fuzz` first need a successful build, even if you omit the `build` stage.
A successful `build` alone does not decide a theorem because Lean can build a proof that uses `sorry`.
The `axioms` stage checks for `sorryAx` and other unapproved axioms before a theorem can pass.
Go tests use the entry's build tags when resolving packages, listing tests and running them.
The `fuzz` stage reports the saved corpus for each target in Go's build cache.
If fuzzing finds a failing input, the result gives the path to a copy outside the scratch tree.
The runner saves the copy next to `--report`, or under the system temporary directory without a report.

### Quint search

Simulation checks the non-temporal `hold` invariants together and counts traces for all selected witnesses in a separate run.
If the invariant run stops at a violation, it fails only the invariants it names.
TLC decides the others, or simulation checks each alone if this run does not include `exhaustive`.
Each `violate` property has its own run.
A witness passes if at least one sampled trace reaches it.

A sampled search that finds no requested trace does not decide the check.
The exhaustive stage checks what simulation missed. The runner marks these simulation rows `DEFERRED`, with no verdict.
Without that stage, a completed but inconclusive search is `NOTRUN`.
TLC skips a witness, expected violation or fault that simulation decided only if both stages use the same main file and module.
TLC checks non-temporal `hold` invariants together. If the combined invariant fails, it checks each invariant alone.
TLC checks each temporal property, remaining expected violation and remaining witness separately.

### Planted faults

A planted fault is a patch that must break one named property.
The runner applies each patch with `-p1` in its own scratch tree.
The fault counts as caught only if the checker refutes its named property.
A Lean fault must fail the named theorem's build or axioms check, or the named Go comparison.
For a Lean property checked by Go, the planted-fault run uses `go-tests` with the seed corpus and does not fuzz.
A witness fault needs TLC to establish that no reachable state satisfies the witness.

Faults run concurrently. `--jobs N` limits the number running at once and defaults to the machine's CPU count.
When a Quint model runs TLC, the fault limit is `--jobs` divided by the number of TLC workers, rounded down to at least one.
Each TLC run gets its own local port for the Apalache server that Quint starts.
Use `--jobs 1` to run them in sequence.
The command, report and summary list fault verdicts in manifest order.

### Results

`run` prints one line per result, with the elapsed checker time when a process ran.
A check that did not start a checker omits `time=`.
When a check uses several checker commands, its time is the sum of those commands' wall times.
`--report <file>` writes JSON lines in the `go test -json` format.
Model checks write package output under `models:<id>` and properties use their manifest names as test names.
The report ends a property with `pass` only if a deciding stage passed and every non-deferred row for it passed.
Any `FAIL` row ends the property with `fail`.
Otherwise it has no terminal event.
For each property terminal event, `Elapsed` is the sum of its timed rows in seconds, or zero if none ran.
For each model terminal event, `Elapsed` is the total checker time, counting a check shared by several properties once.
`Elapsed` matches the printed time: two decimal places in a property frame and three in a model's `ok` or `FAIL` line.
The model's `FAIL` line is a frame. The `ok` line is plain output. Output events have no `Elapsed` field.
The report includes Go events from unpatched runs under their real package and test names, not from planted faults.

`run` prints a Markdown summary after the results and writes the same lines to a file only with `--summary <file>`.
The summary gives checker times and each model's total, counting a check shared by several properties once.
It lists `FAIL`, `NORESULT` and `NOTRUN` rows and properties not decided by this run.
It says all selected checks passed only when every selected property was decided and passed and no check failed or lacked a result.
A selected deciding stage that cannot give a property a result records `NORESULT`.
A model for which no selected check ran also records `NORESULT`.
`run` exits `1` for `FAIL` or `NORESULT`, `2` for incorrect usage, and `3` for `NOTRUN` if no check failed.
Otherwise it exits `0`.

### Select by change

`--changed-since <rev>` compares the named commit with `HEAD`, not with uncommitted changes.
Changes to shared runner files or tool pins select every model that matches the stage and property filters.
Other changes select models that list the changed paths as model, code, fault, tool script or input paths.
Changes to a Go test's module pins, test package, compiled same-module packages or their embedded files also select its model.
The runner only lists a Go test's packages if a path changed within its module.
If Go cannot list those packages, the command selects the model and prints why.
No matching changes select no models.

### Scratch trees

Each checker runs from a scratch tree that preserves the model directory's repository-relative path.
Quint `typecheck`, `simulate` and `exhaustive` need only the model directory.
Quint `test` also copies the selected `quint-test` source files.
Only Lean checks, Go checks and faults that patch a `code` path copy the manifest's `code` paths.
The Lean axioms check uses the build's scratch tree and the declared axioms script.
Lean fault trees keep the baseline build's `.lake` directory so the fault does not need to rebuild the packages.
Go checks copy the test's fixed data inputs, its module's `go.mod` and `go.sum`, and its package and same-module dependencies.
Quint Go checks also copy `.github/ci-tools.yaml` so the replay harness can read the pins.
The runner removes scratch trees after the checks.

### Tools

`tools` uses [the pinned installer](../../.github/actions/install-model-tools/install.sh) to install Quint and its Rust evaluator.
The `run` command installs these tools only if it selects a Quint model.
The installer needs Linux (x86_64 or aarch64) with GNU coreutils, bash 4.2 or later, curl, tar, and Python 3 with PyYAML, and refuses with one line naming whatever is missing.
Set `MODELS_TOOLS_DIR` to choose an install directory.
If it is unset or empty, `tools` uses `legion-models-tools` in the system temporary directory (`$TMPDIR` when set).
`tools` creates the directory with mode `0700` and refuses it if you do not own it or if group or others can write to it.
The command prints four `NAME=value` lines: `QUINT`, `QUINT_VERSION`, `QUINT_HOME` and `QUINT_EVALUATOR_VERSION`.
Export those settings and add the directory that contains `QUINT` to `PATH`:

```bash
tool_settings=$(python3 tests/models/models.py tools) && {
  while IFS= read -r setting; do
    export "$setting"
  done <<< "$tool_settings"
  export PATH="${QUINT%/*}:$PATH"
}
```

`tools --java` also installs the pinned Java runtime and Apalache, and prints `JAVA_HOME` and `APALACHE_VERSION`.
The `exhaustive` stage runs TLC only with `MODELS_JAVA=1`, with `$JAVA_HOME/bin` first on `PATH`.
Without `MODELS_JAVA=1`, the runner prints `NOTRUN` for each check that still needs `exhaustive`.
Do not run Java in a development pod.

The `internal/modelreplay/fixturelock` test needs the pinned Quint on `PATH` and the exported `QUINT_HOME`.
It fails if Quint or its pinned evaluator is missing.
Run it from the repository root:

```sh
go -C packages/envoy test -count=1 -v ./internal/modelreplay/fixturelock
```

## Add a model

1. Use the [fixture](fixture/) as an example and put the new model in the directory that matches its scope.
2. Give the new model a README that says what it covers and what it leaves out.
3. Add the protocol, owner, properties, fault patches and bounds to the manifest.
4. Run `python3 tests/models/models.py validate` and inspect the entry with `python3 tests/models/models.py list`.
5. Check the model and confirm that each planted fault breaks the property it names.

Keep only the state that the properties read.
Keep each Quint `step` disjunction small. Use a few top-level branches with a nondeterministic choice inside each branch.
With a wide disjunction, Quint can spend most of a five-minute fast check parsing and checking types.

For a Quint model with a Go comparison, use [`modelreplay.Quint`](../../packages/envoy/internal/modelreplay/quint.go) to generate traces with a fixed seed and explicit bounds.
Use `modelreplay.Replay` to apply each recorded action in Go and compare the result with the model state.
Traces contain only the actions that the model took, so test refused actions separately if Go could allow more actions than the model.
The [lock test](../../packages/envoy/internal/modelreplay/fixturelock/lock_test.go) shows both comparisons.
Declare the repository files the test reads with `//ci:reads` comments after the package clause.
Name the Go check in `go_tests` and refer to it from a `hold` property's `go_test` field.
