# Lock fixture

| | |
| --- | --- |
| Kind | Quint |
| Protocol | Two clients acquire an empty lock and release a lock they hold. |
| Owner issue | INFRA-6551 |
| Code it models | [`packages/envoy/modelreplay/fixturelock/lock.go`](../../../packages/envoy/modelreplay/fixturelock/lock.go) |
| Model | [`fixture.qnt`](fixture.qnt), module `fixture` |
| CI job | `model-fixture` of [`ci.yaml`](../../../.github/workflows/ci.yaml), whose steps are the job `model-fixture` of [`ci-job-models.yaml`](../../../.github/workflows/ci-job-models.yaml); its check run is `model-fixture / fast` |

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
| deep | a new seed each run, 200000 samples, 30 steps | 2 workers, 4 GB heap |

## Deep parts

1. The simulator part: `mutex`, `bothEntered` and the planted fault at the deep simulator bounds above, with no `--seed`, so Quint picks a new seed and prints it.
2. The TLC part: `mutex` at the deep TLC bounds above, `{"workers": 2, "maxHeap": "-Xmx4G"}`.

## Run it

Install the pinned tools as [`tests/models/README.md`](../README.md#run-a-model) says, from the repository root, with `RUNNER_TEMP` set to a scratch directory (CI sets it).
Each block below is the step of the CI job with the same id, line for line.
The TLC commands (`hold-tlc`, the start of the Apalache server, and the TLC half of `bothEntered` and `acquire-without-guard`) run only in CI or in a build Job, since a pod has no JDK.

A step that needs a trace reads the `status` of Quint's `--out` JSON with `jq`, since Quint exits 1 for a violation and for an error alike: only `violation` passes it.
Where the simulator gives `ok`, it found no trace, and TLC decides.
A hold step passes only on `ok`.

Before the TLC steps, the step "Start the pinned Apalache server and write TLC's fast bounds", which is no check:

```bash
echo '{"workers": 1, "maxHeap": "-Xmx2G"}' > "$RUNNER_TEMP/tlc-fast.json"
(cd "$RUNNER_TEMP" && nohup "$QUINT_HOME/apalache-dist-$APALACHE_VERSION/apalache/bin/apalache-mc" server --port=8822 > "$RUNNER_TEMP/apalache-server.log" 2>&1 &)
for _ in $(seq 120); do
  if (: < /dev/tcp/localhost/8822) 2> /dev/null; then echo "the Apalache server answers on localhost:8822"; exit 0; fi
  sleep 1
done
cat "$RUNNER_TEMP/apalache-server.log"
echo "::error::the Apalache server did not answer on localhost:8822 within 120 s"
exit 1
```

`typecheck`:

```bash
quint typecheck tests/models/fixture/fixture.qnt
```

`test`:

```bash
quint test --seed=0x51a7 --max-samples=10000 tests/models/fixture/fixture.qnt
```

`hold`:

```bash
rm -f "$RUNNER_TEMP/hold.json"
quint run --seed=0x51a7 --max-samples=10000 --max-steps=12 --n-threads=1 --invariants mutex --out "$RUNNER_TEMP/hold.json" tests/models/fixture/fixture.qnt || true
status=$(jq -r .status "$RUNNER_TEMP/hold.json")
echo "quint run --invariants mutex: $status"
[[ $status == ok ]]
```

`bothEntered`:

```bash
rm -f "$RUNNER_TEMP/bothEntered.json" "$RUNNER_TEMP/bothEntered-tlc.json"
quint run --seed=0x51a7 --max-samples=10000 --max-steps=12 --n-threads=1 --invariant 'not(bothEntered)' --out "$RUNNER_TEMP/bothEntered.json" tests/models/fixture/fixture.qnt || true
status=$(jq -r .status "$RUNNER_TEMP/bothEntered.json")
echo "quint run --invariant 'not(bothEntered)': $status"
if [[ $status == ok ]]; then
  echo "the simulator gave no verdict: no sampled trace reached bothEntered, so TLC decides"
  quint verify --backend=tlc --invariant 'not(bothEntered)' --tlc-config "$RUNNER_TEMP/tlc-fast.json" --out "$RUNNER_TEMP/bothEntered-tlc.json" tests/models/fixture/fixture.qnt || true
  status=$(jq -r .status "$RUNNER_TEMP/bothEntered-tlc.json")
  echo "quint verify --backend=tlc --invariant 'not(bothEntered)': $status"
fi
[[ $status == violation ]]
```

`acquire-without-guard`:

```bash
rm -f "$RUNNER_TEMP/acquire-without-guard.json" "$RUNNER_TEMP/acquire-without-guard-tlc.json"
git apply tests/models/fixture/faults/acquire-without-guard.patch
trap 'git apply -R tests/models/fixture/faults/acquire-without-guard.patch' EXIT
quint run --seed=0x51a7 --max-samples=10000 --max-steps=12 --n-threads=1 --invariant mutex --out "$RUNNER_TEMP/acquire-without-guard.json" tests/models/fixture/fixture.qnt || true
status=$(jq -r .status "$RUNNER_TEMP/acquire-without-guard.json")
echo "quint run --invariant mutex, with acquire-without-guard applied: $status"
if [[ $status == ok ]]; then
  echo "the simulator gave no verdict: no sampled trace violated mutex, so TLC decides"
  quint verify --backend=tlc --invariant mutex --tlc-config "$RUNNER_TEMP/tlc-fast.json" --out "$RUNNER_TEMP/acquire-without-guard-tlc.json" tests/models/fixture/fixture.qnt || true
  status=$(jq -r .status "$RUNNER_TEMP/acquire-without-guard-tlc.json")
  echo "quint verify --backend=tlc --invariant mutex, with acquire-without-guard applied: $status"
fi
[[ $status == violation ]]
```

`hold-tlc`:

```bash
rm -f "$RUNNER_TEMP/hold-tlc.json"
quint verify --backend=tlc --invariants mutex --tlc-config "$RUNNER_TEMP/tlc-fast.json" --out "$RUNNER_TEMP/hold-tlc.json" tests/models/fixture/fixture.qnt || true
status=$(jq -r .status "$RUNNER_TEMP/hold-tlc.json")
echo "quint verify --backend=tlc --invariants mutex: $status"
[[ $status == ok ]]
```

`lockAgrees`:

```bash
go -C packages/envoy test -count=1 -run '^TestTheLockAgreesWithTheFixtureModel$' -v ./modelreplay/fixturelock
```

Run a multi-line block as a script (`bash -e`), as CI does, so that its `exit`, its `trap` and its last test end that block alone.
