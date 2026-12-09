# Lock fixture

| | |
| --- | --- |
| Kind | Quint |
| Protocol | Two clients acquire an empty lock and release a lock they hold. |
| Owner issue | INFRA-6551 |
| Code it models | [`packages/envoy/modelreplay/fixturelock/lock.go`](../../../packages/envoy/modelreplay/fixturelock/lock.go) |
| Model | [`fixture.qnt`](fixture.qnt), module `fixture` |
| CI job | `model-fixture` of [`ci.yaml`](../../../.github/workflows/ci.yaml), whose steps are the job `model-fixture` of [`ci-job-models.yaml`](../../../.github/workflows/ci-job-models.yaml); its check run is `model-fixture / model-fixture` |
| Deep parts | the legs `fixture-simulate` and `fixture-tlc` of `formal-models-deep` of [`ci.yaml`](../../../.github/workflows/ci.yaml), whose steps are the job `formal-models-deep` of [`ci-job-models.yaml`](../../../.github/workflows/ci-job-models.yaml); their check runs are `formal-models-deep / formal-models-deep (fixture-simulate)` and `formal-models-deep / formal-models-deep (fixture-tlc)` |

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
It needs the pinned Quint on `PATH` and `QUINT_HOME` exported, and fails, never skips, without them.

## Bounds

| Depth | Simulator | TLC |
| --- | --- | --- |
| fast (the CI job) | seed `0x51a7`, 10000 samples, 12 steps, one thread | 1 worker, 2 GB heap |
| deep (the deep parts) | a new seed each run, 200000 samples, 30 steps, one thread | 2 workers, 4 GB heap |

## Deep parts

The deep parts check the hold properties alone, `mutex`, at the deep bounds above: the fast job decides the witness and the planted fault.
They run on the daily schedule on `main` and on `gh workflow run ci.yaml --ref <branch> -f formal-models-deep=true -f formal-models-models=fixture`, and no merge waits for them.
Each block below is the step of its leg with the id `check-<leg>`, line for line, and the check `<leg>` of [`.dispatch/spec/models.yaml`](../../../.dispatch/spec/models.yaml); run it as the "Run it" section below says.

1. `fixture-simulate`, the simulator part, at a new seed each run.
   The script's `hold` kind draws the seed, prints it and hands it to `--seed`, since Quint 0.35.0 prints a run's seed only where the run finds a violation; on one thread, that seed alone replays the run.
   On a violation it prints the states of the run's trace and keeps the trace at `$RUNNER_TEMP/traces/fixture-hold-mutex-<seed>.itf.json`, which a failed run keeps as its artifact `fixture-mutex-<seed>`, named by the model, the property and the seed.
   To replay a run, add `--seed <seed>` with the seed its log prints.

   ```bash
   ../../../.github/scripts/quint-check.sh hold fixture.qnt --samples 200000 --steps 30 mutex
   ```

2. `fixture-tlc`, the TLC part, through the script's `tlc` kind, TLC's own command, since Quint's TLC path keeps no trace and deletes its output.
   The script transpiles the model with Quint, writes a config with one `INVARIANT` line for `mutex`, and runs TLC from Apalache's jar with 2 workers and a 4 GB heap.
   `-dumpTrace json` writes TLC's trace of a violation to `$RUNNER_TEMP/traces/fixture-hold-tlc.json`, which a failed run keeps as its artifact `fixture-hold-tlc`.
   It runs only in CI or in a build Job, after the step "Start the pinned Apalache server", whose lines are the fast job's step of that name below:

   ```bash
   ../../../.github/scripts/quint-check.sh tlc --heap 4G --workers 2 hold fixture.qnt "$RUNNER_TEMP/traces/fixture-hold-tlc.json" mutex
   ```

## Run it

Install the pinned tools as [`tests/models/README.md`](../README.md#run-a-model) says, from the repository root, with `RUNNER_TEMP` and `GITHUB_OUTPUT` set as its step 2 says (CI sets both).
Then run each block below from this directory, `tests/models/fixture`, the working directory of every step but `check-fixture-go-lock-agrees-with-the-model`, which runs from the repository root.
Each block below is the step of the CI job with the id `check-<check id>`, line for line, and the check of that id of [`.dispatch/spec/models.yaml`](../../../.dispatch/spec/models.yaml).
The TLC commands (`check-fixture-mutex-holds-in-tlc`, the start of the Apalache server, the TLC half of `check-fixture-both-clients-can-hold-the-lock-in-turn` and `check-fixture-mutex-catches-acquire-without-guard`, and the deep part `fixture-tlc`) run only in CI or in a build Job, since a pod has no JDK: in a pod the `tlc` kind, and `--tlc-fallback` where the simulator gives no verdict, refuse with exit 2, naming what the environment lacks.
The simulator breaks `not(bothEntered)` and, with the fault applied, `mutex` at the fast bounds, so those two steps pass in a pod too.

Each Quint step is one call of [`.github/scripts/quint-check.sh`](../../../.github/scripts/quint-check.sh), whose header says what each kind runs and passes on.
Quint exits 1 for a violation and for an error alike, so the script reads the `status` of Quint's `--out` JSON: `hold` passes only on `ok`, and `violate` only on `violation` with a trace in `--out-itf` of at least one state whose status is `violation`; a `violation` with no trace, which Quint gives where the module's init admits no state, fails the step with no TLC run, and one with a trace of the status `ok`, which Quint gives where a later sample's init gives no state, is no verdict, as `ok` is.
Where the simulator gives `violate` an `ok`, it found no trace, and with `--tlc-fallback` TLC decides at the fast bounds, `--heap 2G --workers 1`: the script transpiles the model with the same invariant, which Quint writes as `q_inv`, runs TLC's own command on it, passes only on TLC's exit 12, and keeps TLC's trace at `$RUNNER_TEMP/traces/fixture-violate-<property>-tlc.json`.
`check-fixture-mutex-holds-in-tlc` is the `tlc` kind, as the deep part `fixture-tlc` runs it at the fast bounds: it passes only on TLC's exit 0 with at least one distinct state counted, and keeps TLC's trace of a violation at the path the call gives.

Before the TLC steps, the step "Start the pinned Apalache server", which is no check:

```bash
missing=()
for setting in QUINT_HOME APALACHE_VERSION; do [[ -n ${!setting-} ]] || missing+=("$setting"); done
[[ ${#missing[@]} -gt 0 || -x $QUINT_HOME/apalache-dist-$APALACHE_VERSION/apalache/bin/apalache-mc ]] ||
  missing=("an executable $QUINT_HOME/apalache-dist-$APALACHE_VERSION/apalache/bin/apalache-mc")
if [[ ${#missing[@]} -gt 0 ]]; then
  echo "::error::the Apalache server cannot start: the environment lacks ${missing[*]}; export what '.github/actions/install-model-tools/install.sh --java <tools dir>' prints (tests/models/README.md, \"Run a model\")"
  exit 1
fi
(cd "$RUNNER_TEMP" && nohup "$QUINT_HOME/apalache-dist-$APALACHE_VERSION/apalache/bin/apalache-mc" server --port=8822 > "$RUNNER_TEMP/apalache-server.log" 2>&1 &)
for _ in $(seq 120); do
  if (: < /dev/tcp/localhost/8822) 2> /dev/null; then echo "the Apalache server answers on localhost:8822"; exit 0; fi
  sleep 1
done
cat "$RUNNER_TEMP/apalache-server.log"
echo "::error::the Apalache server did not answer on localhost:8822 within 120 s"
exit 1
```

`check-fixture-model-typechecks`:

```bash
../../../.github/scripts/quint-check.sh typecheck fixture.qnt
```

`check-fixture-model-tests-pass`:

```bash
../../../.github/scripts/quint-check.sh test fixture.qnt --seed 0x51a7 --samples 10000
```

`check-fixture-mutex-holds-in-the-simulator`:

```bash
../../../.github/scripts/quint-check.sh hold fixture.qnt --seed 0x51a7 --samples 10000 --steps 12 mutex
```

`check-fixture-both-clients-can-hold-the-lock-in-turn`, the witness `bothEntered`:

```bash
../../../.github/scripts/quint-check.sh violate fixture.qnt --seed 0x51a7 --samples 10000 --steps 12 --tlc-fallback --heap 2G --workers 1 'not(bothEntered)'
```

`check-fixture-mutex-catches-acquire-without-guard`, the planted fault `acquire-without-guard`:

```bash
git apply faults/acquire-without-guard.patch
trap 'git apply -R faults/acquire-without-guard.patch' EXIT
../../../.github/scripts/quint-check.sh violate fixture.qnt --seed 0x51a7 --samples 10000 --steps 12 --tlc-fallback --heap 2G --workers 1 mutex
```

`check-fixture-mutex-holds-in-tlc`:

```bash
../../../.github/scripts/quint-check.sh tlc --heap 2G --workers 1 hold fixture.qnt "$RUNNER_TEMP/traces/fixture-hold-tlc.json" mutex
```

`check-fixture-go-lock-agrees-with-the-model`, the property `lockAgrees`, from the repository root:

```bash
go -C packages/envoy test -count=1 -run '^TestTheLockAgreesWithTheFixtureModel$' -v ./modelreplay/fixturelock
```

Run a multi-line block as a script (`bash -e`), as CI does, so that its `exit`, its `trap` and its last test end that block alone.
