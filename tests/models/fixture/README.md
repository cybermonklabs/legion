# Lock fixture

| | |
| --- | --- |
| Kind | Quint |
| Protocol | Two clients acquire an empty lock and release a lock they hold. |
| Owner issue | INFRA-6551 |
| Code it models | [`packages/envoy/modelreplay/fixturelock/lock.go`](../../../packages/envoy/modelreplay/fixturelock/lock.go) |
| Model | [`fixture.qnt`](fixture.qnt), module `fixture` |
| Checks | the targets of [`BUILD.bazel`](BUILD.bazel), `//tests/models/fixture:all`, and `//packages/envoy/modelreplay/fixturelock:fixturelock_test` |
| Deep parts | `//tests/models/fixture:mutex_holds_in_the_simulator_at_a_new_seed` and `//tests/models/fixture:mutex_holds_in_tlc_at_the_deep_bounds` |

The fixture is the template for a Quint model of this repository, not a model of a production lock.
It does not model fairness, timeouts or crashes.

## Properties

| Property | Kind | Checked by |
| --- | --- | --- |
| `mutex` | hold | The simulator and TLC: at most one client holds the lock at a time. |
| `bothEntered` | witness, a Quint `observation` | The simulator, as the run of its negation, `not(bothEntered)`, which must find a violation: both clients can hold the lock in turn. |
| `lockAgrees` | hold | The Go test below: the Go lock agrees with the model in every state of four traces. |

`lockTest` is the model's own test: one acquire, release and acquire sequence.
The model has no violate property and no temporal property.

## Planted fault

[`faults/acquire-without-guard.patch`](faults/acquire-without-guard.patch) removes the check for an empty lock, which lets a second client acquire it while the first holds it.
Applied alone, it must violate `mutex`.

## Go test

`TestTheLockAgreesWithTheFixtureModel` in [`packages/envoy/modelreplay/fixturelock`](../../../packages/envoy/modelreplay/fixturelock/) replays four Quint traces at seed `0x51a7` against the Go lock.
It compares the holders after every state, and checks that Go also refuses the actions the model disables in that state.
It needs the pinned Quint on `PATH` and `QUINT_HOME` exported, which its target's quint tool gives, and fails, never skips, without them.

## Bounds

| Depth | Simulator | TLC |
| --- | --- | --- |
| fast (every check but the deep parts) | seed `0x51a7`, 10000 samples, 12 steps, one thread | 1 worker, 2 GB heap |
| deep (the deep parts) | a new seed each run, 200000 samples, 30 steps, one thread | 2 workers, 4 GB heap |

## Checks

Run every check with `bazel test //tests/models/fixture:all //packages/envoy/modelreplay/fixturelock:fixturelock_test` from the repository root.
By hand, install the pinned tools as [`tests/models/README.md`](../README.md#run-a-model) says, with `--java` for the TLC checks, and run each block below from this directory, `tests/models/fixture`, but the planted fault's and the Go test's, which run from the repository root.
Each block is the command of the target named above it, line for line, but the Go test's: Bazel builds and runs that test's binary, and its block is the `go test` command that runs the same test.

Each Quint check is one call of [`.github/scripts/quint-check.sh`](../../../.github/scripts/quint-check.sh), whose header says what each kind runs and passes on.
Quint exits 1 for a violation and for an error alike, so the script reads the `status` of Quint's `--out` JSON: `hold` passes only on `ok`, and `violate` only on `violation`.
Where the simulator gives `violate` an `ok`, it found no trace, and with `--tlc-fallback` TLC decides at the fast bounds, `--heap 2G --workers 1`: the script transpiles the model with the same invariant, which Quint writes as `q_inv`, runs TLC's own command on it, and passes only on TLC's exit 12.
The simulator breaks `not(bothEntered)` and, with the fault applied, `mutex` at the fast bounds, so those two checks pass with no TLC run.
`mutex_holds_in_tlc` is the `tlc` kind: it passes only on TLC's exit 0, and keeps TLC's trace of a violation in the trace directory as `fixture-hold-tlc.json`.

`model_typechecks`:

```bash
../../../.github/scripts/quint-check.sh typecheck fixture.qnt
```

`model_tests_pass`:

```bash
../../../.github/scripts/quint-check.sh test fixture.qnt --seed 0x51a7 --samples 10000
```

`mutex_holds_in_the_simulator`:

```bash
../../../.github/scripts/quint-check.sh hold fixture.qnt --seed 0x51a7 --samples 10000 --steps 12 mutex
```

`both_clients_can_hold_the_lock_in_turn`, the witness `bothEntered`:

```bash
../../../.github/scripts/quint-check.sh violate fixture.qnt --seed 0x51a7 --samples 10000 --steps 12 --tlc-fallback --heap 2G --workers 1 'not(bothEntered)'
```

`mutex_catches_acquire_without_guard`, the planted fault `acquire-without-guard`, from the repository root:

```bash
git apply tests/models/fixture/faults/acquire-without-guard.patch
trap 'git apply -R tests/models/fixture/faults/acquire-without-guard.patch' EXIT
(cd tests/models/fixture && ../../../.github/scripts/quint-check.sh violate fixture.qnt --seed 0x51a7 --samples 10000 --steps 12 --tlc-fallback --heap 2G --workers 1 mutex)
```

`mutex_holds_in_tlc`:

```bash
../../../.github/scripts/quint-check.sh tlc --heap 2G --workers 1 hold fixture.qnt fixture-hold-tlc.json mutex
```

`//packages/envoy/modelreplay/fixturelock:fixturelock_test`, the property `lockAgrees`, from the repository root:

```bash
go -C packages/envoy test -count=1 -run '^TestTheLockAgreesWithTheFixtureModel$' -v ./modelreplay/fixturelock
```

## Deep parts

The deep parts check the hold properties alone, `mutex`, at the deep bounds above: the fast checks decide the witness and the planted fault.
The daily schedule of `ci.yaml` runs them, and so does `gh workflow run ci.yaml --ref <branch> -f job=test-arm64`; no merge waits for them.

`mutex_holds_in_the_simulator_at_a_new_seed`, at a new seed each run.
The script's `hold` kind draws the seed, prints it and hands it to `--seed`, since Quint 0.35.0 prints a run's seed only where the run finds a violation; on one thread, that seed alone replays the run.
On a violation it prints the states of the run's trace and keeps the trace as `fixture-hold-mutex-<seed>.itf.json` among the test's outputs.
To replay a run, add `--seed <seed>` with the seed its log prints.

```bash
../../../.github/scripts/quint-check.sh hold fixture.qnt --samples 200000 --steps 30 mutex
```

`mutex_holds_in_tlc_at_the_deep_bounds`, through the script's `tlc` kind, TLC's own command, with 2 workers and a 4 GB heap; `-dumpTrace json` keeps TLC's trace of a violation as `fixture-hold-tlc.json` among the test's outputs.

```bash
../../../.github/scripts/quint-check.sh tlc --heap 4G --workers 2 hold fixture.qnt fixture-hold-tlc.json mutex
```
