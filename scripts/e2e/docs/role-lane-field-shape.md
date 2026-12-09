# role-lane-field-shape.sh

Check `c-field-shape`: under a 1-minute load of at least L for each CPU, each of N runs of `TestRoleLaneForwardsOneRoleWithoutDelayingAnother` (`packages/envoy/cmd/listener`) hands the busier role's holder 400 of its 400 role messages, with no race report and no failure line.

```sh
bash scripts/e2e/role-lane-field-shape.sh --runs 8 --load-per-cpu L     # → "field shape: PASS: …", exit 0
bash scripts/e2e/role-lane-field-shape.sh --runs 8 --from-log <go test -v output> --status <its exit status>
```

## Running under load

Run the first form in a builds Job whose pod has no sandbox, never in an issue pod: it loads every CPU it can run on, and a gVisor pod's `/proc/loadavg` reads 0, so there the load never reaches L and the run fails.
Needs `go` with cgo for the race detector, `jq`, `awk`, `nproc`, `taskset` and GNU coreutils.
The checkout must contain the commit under test.
It records CPU affinity and `nproc`, then compiles the test packages once before starting load.
It then starts L busy loops for each CPU at once, and one more for each CPU every 10 s while the 1-minute load for each CPU is below L, up to four times as many loops and `ROLE_LANE_FIELD_LOAD_WAIT` seconds (default 900), and fails at once when the load has not reached L by then.
It prints the load at the start and at the end, and fails when either is below L.
It schedules N independent `ROLE_LANE_P99_REPORT_ONLY=1 go test -count=1 -race -timeout 40m -v -run '^TestRoleLaneForwardsOneRoleWithoutDelayingAnother$' ./cmd/listener/` processes in `packages/envoy`, with `CGO_ENABLED=1`.
Each process has its own deadline.
The same load continues across every scheduled process, including after a failure.
A failed repetition is not retried.

## Evidence

The evidence directory under `TMPDIR` holds each command, complete raw log, true status and JSON classification.
It also holds the combined `go-test.log`, `processes.jsonl`, load readings and `summary.json`.
Each holder receives through its real session consumer.
Arrival timestamps come from the recipient callback, and a concurrent collector drains its unchanged 256-frame buffer.
The test checks uniqueness and stored copies before its acknowledgement-floor and marker proof excludes extra delivery.
It prints `role lane: <n> of 400 messages received`, plus JSON after `role lane receipts:`.
That record includes received and missing event ids, the count published, and whether gathering completed.
In forced-loss mode, JSON after `role lane forcing:` identifies each listener, mode, actual loss count and dropped event id.
These witnesses precede gathering, which remains the base control's failure.

## Classification

Each process is a `clean pass`, `expected forced loss` or `inconclusive`.
A clean pass needs status 0, the row and package pass summaries, 400 unique events, and every other assertion.
Expected loss needs a gathering failure, status 1, both preceding count-1 witnesses, and a matching dropped id for every missing event.
Any other failure, cleanup failure, skip, race report or incomplete record is inconclusive.
Normal invocation passes only if every scheduled process is a clean pass and both load readings meet L.
The base-control driver reads the classifications and requires at least one expected loss and no inconclusive process.
The test reports p99 without judging it only when `ROLE_LANE_P99_REPORT_ONLY` is nonempty.
Normal runs and the separate forced control keep the p99 assertion active.

## Reading saved logs

`--from-log` reads saved or concatenated real process logs without measuring load.
Its supplied `--status` applies to every parsed repetition, so status 1 cannot turn a passing-looking log into a pass.
Exit statuses: 0 the check passes; 1 it fails, with `field shape: FAIL: …` naming each run below 400 of 400 and every other reason; 2 a usage error or a missing tool.
