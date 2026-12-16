# Formal models

Each formal model of this repository lives in a directory of its own, with a README that holds its commands and bounds.
A model of a protocol across products lives under `tests/models/<protocol>/`, and a model of one package lives beside that package.

| Model | Kind | Directory | Bazel package | Deep parts |
| --- | --- | --- | --- | --- |
| fixture | Quint | [`tests/models/fixture`](fixture/) | `//tests/models/fixture` | `mutex_holds_in_the_simulator_at_a_new_seed`, `mutex_holds_in_tlc_at_the_deep_bounds` |
| plan-workflow | Quint | [`tests/models/plan-workflow`](plan-workflow/) | `//tests/models/plan-workflow` | `properties_hold_in_the_deep_simulator`; its other deep parts run by hand ([its README](plan-workflow/README.md#the-deep-runs-parts) says why) |
| airlock | Lean | [`packages/envoy/internal/cipher/proxyrules/lean`](../../packages/envoy/internal/cipher/proxyrules/lean/) | `//packages/envoy/internal/cipher/proxyrules` | `proxyrules_fuzz_deep_test` |

## Run a model

A person, an agent in a pod and CI run a model with the checker's own commands, at the pinned versions and with the same arguments, so each gets the same verdicts for the same commit.

The model's Bazel targets bring the pinned tools themselves, each held to its digest in [`.github/ci-tools.yaml`](../../.github/ci-tools.yaml): Quint and its Rust evaluator, the Java runtime and Apalache that TLC runs on, the Lean toolchain the model's `lean-toolchain` names, and Go ([`bazel/tools/defs.bzl`](../../bazel/tools/defs.bzl)).
Run every check of a model, or one, from the repository root:

```bash
bazel test //tests/models/fixture:all
bazel test //packages/envoy/internal/cipher/proxyrules:airlock_proofs_catch_each_lean_mutant
```

To run a check by hand, run the command its README block gives, from the directory the block names.
Install the pinned tools first.
For a Quint model, [`.github/actions/install-model-tools/install.sh`](../../.github/actions/install-model-tools/install.sh) installs Quint and its Rust evaluator, each from its row with its digest checked, and puts the evaluator where Quint looks for it, since Quint downloads it with no checksum when it finds none.
It prints `NAME=value` lines: export them, and put Quint's directory on `PATH`:

```bash
tool_settings=$(bash .github/actions/install-model-tools/install.sh "$TMPDIR/model-tools") && {
  while IFS= read -r setting; do export "$setting"; done <<< "$tool_settings"
  export PATH="${QUINT%/*}:$PATH"
}
```

With `--java` before the directory, it also installs the pinned Java runtime and Apalache's distribution, whose jar holds the TLC that the `tlc` kind of [`.github/scripts/quint-check.sh`](../../.github/scripts/quint-check.sh) runs, and prints `JAVA_HOME` and `APALACHE_VERSION`.
With `--patched-compile`, it also installs Quint's npm package with this repository's patch of its TLA+ compile, which the plan-workflow model's deep parts need, and prints `QUINT_TLC_COMPILE`; that needs `node`, `npm`, `git` and the network.
The installer needs Linux (x86_64 or aarch64) with GNU coreutils, bash 4.2 or later, curl, tar, and Python 3 with PyYAML.
For a Lean model, [`.github/actions/install-elan/install.sh`](../../.github/actions/install-elan/install.sh) installs elan from its pinned row, and `lake` installs the toolchain the model's `lean-toolchain` names on its first build:

```bash
bash .github/actions/install-elan/install.sh "$TMPDIR/elan"
export ELAN_HOME="$TMPDIR/elan" PATH="$TMPDIR/elan/bin:$PATH"
```

Run a multi-line block as a script (`bash -e`), as its target does.
A block that applies a planted fault reverts it when it ends; its target applies the fault in a copy of its files.

## What a model's targets and its README hold

Each check of a model is one Bazel test target in the model's package, whose name says what the check shows, and the model's README gives the same command, line for line, under the target's name; for a Go test, whose binary Bazel builds, the block is the `go test` command that runs the same tests.
Each target runs its checker's own command: [`tool_command_test`](../../bazel/tools/defs.bzl) runs it from the model's directory of a copy of the target's files, with the pinned tools, and a Go comparison is a `go_test` or a `go_test_part` of the package that holds the code.
A target's data names every file the check reads, so a change to one reaches the target, and Bazel's test cache answers a target whose files did not change.
A check that draws a new seed each run is tagged `external`, so that no run's pass stands for the next.
The targets are tagged `block-network`: a checker that would fetch a tool it cannot find fails rather than passing.

- A Quint model: the typecheck; the model's own tests; the hold properties in one simulator run with a fixed seed; each violate property, and each witness as the run of its negation, in one simulator run that must find a violation; each temporal property in TLC, one run for each, apart from the model's invariants; each planted fault applied alone with `git apply`, which must give a violation of the property it names; the hold properties in TLC; and each Go test that holds code to the model.
  Each Quint check is one call of [`.github/scripts/quint-check.sh`](../../.github/scripts/quint-check.sh), the same for every Quint model, from the model's directory; no model keeps a copy of it or a script of its own.
  Its kinds are `typecheck`, which runs `quint typecheck`; `test`, `quint test` at a seed and a count of samples; `hold`, one `quint run --invariants …` of a list of properties, which passes only where the `status` of Quint's `--out` JSON is `ok`; `violate`, one `quint run --invariant …` of one property or expression, which passes only on `violation`, and with `--tlc-fallback`, where the simulator gives `ok`, which is no verdict, runs TLC's own command on the module transpiled with the same invariant, which passes only on TLC's exit 12; `tlc`, TLC's own command on the module Quint transpiles, which keeps TLC's trace and passes only on TLC's exit 0, with at least one distinct state counted, for `hold`, and for `violation` only on 12, an invariant broken, or with `--temporal` only on 13, a temporal property broken; `compile`, the transpile alone, which writes the TLA+ module and its SHA-256; and `tlc-data`, the `tlc` run on a module `compile` wrote, its constants bound to the definitions of a TLA+ data module, so that a model compiled once checks each part's own data.
  A transpile runs `$QUINT_TLC_COMPILE` where it is set, the patched compile that `install.sh --patched-compile` installs for a model too large for stock Quint, and Quint otherwise.
  The script runs TLC itself rather than through `quint verify --backend=tlc`, whose `--out` reads `violation` for TLC's exits 10 to 14, an assumption, a deadlock, a liveness or an assertion break as well as an invariant's.
  Each transpile starts an Apalache server of its own on a free port of localhost and stops it after, so two checks that run at once share no server.
  The script reads the `--out` of Quint's simulator because Quint exits 1 for a violation and for an error alike, prints the trace of a violation and keeps it among the test's outputs, and its header gives each kind's arguments, options and exit statuses.
- A Lean model: `lake build`; its axioms check; each Go test that compares code with the model; each Go fuzz test for its fast fuzz time; and each mutant applied alone and reverted, whose patch's `# caught-by:` line names what must catch it.

A model's deep parts are targets too, tagged `merge-group-placement`, which keeps a test off pull requests, and `merge-group-excluded`, which keeps it off merge groups, the train and manual full dispatches of `main` ([the targets notes](../../.github/ci-notes/ci-job-targets.md#slow-tests-and-placements)).
So the daily schedule of [`ci.yaml`](../../.github/workflows/ci.yaml) runs them, and so does a dispatch that names their class, `gh workflow run ci.yaml --ref <branch> -f job=test-arm64`; no merge waits for them.
A deep part that fails fails the scheduled run, which is the alert, and its log and outputs, the trace or the failing case among them, are in that leg's `bazel-bep-test-arm64-<leg>` artifact.

The model's README names its kind (Quint or Lean), its protocol, its owner issue, the code paths it models, its properties with the kind of each (hold, violate, witness or temporal), its planted faults or mutants with the one property or theorem each must break, the Go tests that hold code to it, its deep parts, its bounds at each depth, and the exact command of each target.
A change of a command or a bound changes the target in the model's `BUILD.bazel` and the block in its README together.

A new model adds its package with its targets in this form, its README, a line in the table above, and its package's `all_files` in the `tree` of [`BUILD.bazel`](BUILD.bazel), which `bazel/tree-aggregates.sh` writes.

For a Quint model with a Go comparison, use [`modelreplay.Quint`](../../packages/envoy/modelreplay/quint.go) to generate traces with a fixed seed and explicit bounds.
It fails, and does not skip, when the pinned Quint is off `PATH` or the exported `QUINT_HOME` lacks its pinned evaluator.
Use `modelreplay.Replay` to apply each recorded action in Go and compare the result with the model state.
Traces contain only the actions that the model took, so test refused actions separately if Go could allow more actions than the model.
The [lock test](../../packages/envoy/modelreplay/fixturelock/lock_test.go) shows both comparisons.
Declare each repository file the test reads in the `data` of its `go_test` in the package's `BUILD.bazel`, and the pinned Quint as its tool (`tools = ["quint"]`), so a change to either reaches the test.
The package that holds the file makes it visible to the test's package: an `exports_files` entry for one file or a `filegroup` for several, with the test's package in its `visibility`.
The [lock test's target](../../packages/envoy/modelreplay/fixturelock/BUILD.bazel) names `//tests/models/fixture:fixture.qnt`, which [`tests/models/fixture/BUILD.bazel`](fixture/BUILD.bazel) exports to `//packages/envoy/modelreplay/fixturelock`.
