# dispatch-cause-paths-production.sh

- `dispatch-cause-paths-production.sh`

  The local-stack drives of the negative control of the production check of Dispatch's long transactions: real `envoy-dispatch` processes hold transactions open on an R1 path, at a moved lock wait's site and on a path of neither, and the check's own programs judge each window

```sh
LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  [DISPATCH_BIN=<envoy-dispatch>] [CAUSE_PATHS_EVIDENCE_DIR=<directory>] \
  bash scripts/e2e/dispatch-cause-paths-production.sh
# → "dispatch cause paths production e2e: PASS in <n>s: <n> subtests passed", exit 0
```

Runs on any Linux host with `go` and `python3` (for [`lib/loopback-dsn.py`](./lib/loopback-dsn.md#libloopback-dsnpy)), with no Docker.
CI runs it on a GitHub-hosted runner: `gh workflow run e2e.yaml --ref <branch> -f script=dispatch-cause-paths-production`, the `e2e` label on a pull request, or the nightly.
It builds `./cmd/dispatch` and runs `TestCausePathsProductionControls` of `packages/envoy/cmd/dispatch/cause_paths_production_e2e_test.go` (build tag `e2e`), each of whose subtests is one case of the check's negative control and is named after it.
The production run of the same programs is `packages/envoy/scripts/cause-paths-production.sh` (`packages/envoy/scripts/README.md`).

Each item below names an input and its default, then what it means.

- `LEGION_TEST_PG_DSN` — required

  a PostgreSQL server on `127.0.0.1`, `localhost` or `::1`, named as a login that may create a login and a database, with pgvector available.
  The test makes a login of its own (`cpp_<hex>`, no superuser), an empty database that login owns with the `vector` and `btree_gin` extensions, and starts two processes as that login, the first of which migrates the database at boot.
  It drops both when it ends.
  It must accept a plaintext connection: the relay forces `sslmode=disable` on the processes' URL even when this input requests TLS.
  The server must allow production's pool sizes for two processes.
  CI sets `max_connections=1030`.

- `DISPATCH_BIN` — unset

  the `envoy-dispatch` that serves, enumerates and judges; unset, the script builds `./cmd/dispatch` from this checkout's `packages/envoy`

- `CAUSE_PATHS_EVIDENCE_DIR` — unset

  the directory that keeps the evidence: for each window, its Cloud Logging export (`export-<n>-<case>.json`), its rollout events (`events-<n>-<case>.json`), the enumeration `serving-processes` wrote (`processes-<n>-<case>.json`) and the judge's report in JSON and in text (`report-<n>-<case>.json`, `report-<n>-<case>.txt`), and go test's output (`go-test.log`).
  Unset, it is the work directory's `evidence`

## How it drives the processes

Both processes are started by `startDispatchProcessWith`, with nothing of the caller's environment or home, with `DISPATCH_TEST_HOOKS=1`, and with a settle delay of 10 minutes, so no document settlement runs inside the test.
Both processes receive the same cookie-signing key, as a deployment's processes do.
The test first creates a project and one issue for each case that edits or retitles.

A held transaction is a real request whose transaction the test holds open with a table lock of its own: the test takes `lock table <table> in share mode` in a transaction of its own as the database's owner, sends the request, waits until exactly one backend of the processes' login waits on that lock inside a transaction, reads that transaction's identity (its backend's pid and start and its virtual transaction id, as the reader names it), and lets the table go 7 s after it saw the wait.
A request that waits there has already opened its transaction, after the locks it holds before `BEGIN`:

- the R1 path is an edit of an issue's spec, `POST /api/v1/artifacts/{id}/edits`, whose transaction opens in `applyEditsIn` and writes the document's next version into `artifact_versions` (the version insert's group), held on `artifact_versions`;

- the moved lock wait is a title change, `PATCH /api/v1/issues/{key}`, whose transaction opens in `writeIssue` once it holds the issue's owner before `BEGIN` (the owner lock's wait, which R1 does not find), held on `issues`.

The two edits that end near 5 s are real edits too, on the R1 version-insert path.
Both processes reach PostgreSQL through a TCP relay.
Once such an edit waits on the held table, the relay is armed on that backend's connection, identified by `pg_stat_activity.client_port`, to delay only its next `ReadyForQuery` with status `I` until 6.5 s after its `xact_start`.
The table lock is released at 4.6 s, so the edit commits on PostgreSQL between the observer's first read at 4.5 s and its look before 5 s at 4.95 s, with as much room as that leaves for the edit's statements after its wait.
The process cannot yet read the commit's `ReadyForQuery`.
While the relay still holds the edit's `ReadyForQuery` back, the test reads its backend's `state_change` once the backend is idle: when the transaction ended on the server.
A loaded runner can hold the edit's last statements past 5 s; such an edit was not short, and each case below takes what a correct watch writes of it: its window's one long transaction, with no gap and no coverage failure, or what a late look leaves (`longtxtest.LateLookFaults`), never a pass the edit's evidence does not allow.
For the first edit the observer's own connection is not delayed: its look before 5 s finds the transaction gone while the client's bound on its length is still within 5 s, which proves it short.
The case requires the window to pass with no long transaction, no coverage failure and no gap.
For the second edit the relay also holds back what PostgreSQL sends the observer's connection, identified the same way, from 4.65 s after the edit's `xact_start`, after the first read has answered, until 5.4 s, so the look before 5 s answers past 5 s and finds the transaction gone.
That case requires an unresolved record of that transaction identity, classified as R1 `version-insert`, its lower length below 5 s and its upper length above 5 s, and no confirmed long transaction; the first case's check must fail on its window.

Every other case is a call of the test hook `POST /api/v1/transactions/_test/fixture`, as `dispatch-transaction-observer.sh` makes them ([its document](dispatch-transaction-observer.md#how-it-drives-the-process)), and each fixture must complete its controlled work (`txobsFixtureFaults`).

Each window is judged after every drive has run, with the check's own programs:

- `envoy-dispatch serving-processes --from --to --events <events> --format json <export>`, which lists every process that served or stopped in the window;

- `envoy-dispatch cause-paths --local --from --to --processes <that list> --format json --text <report.txt> <export>`, the judge, which runs the reader `envoy-dispatch long-transactions` over the export naming each process with `--process`, classifies each long transaction and coverage record by the path table `internal/dispatch/causepaths/paths.json`, and prints JSON for the subtest and writes text in the same run.
  The judge's exit status must agree with its verdict.

The export wraps each process's stderr lines in the Cloud Logging entries the transaction observer's proof uses (the four captured transport entries of `internal/dispatch/longtx/testdata/cloud-logging-export.json`), each with its process's pod.
A local stack has no Kubernetes, so the test writes the rollout evidence a rollout would: a `Started` event for each process at its start and a `Killing` event at its kill, as GKE writes a pod's events to Cloud Logging.
`--local` judges no release, load or Query Insights, which a local stack does not have; the unit tests of `internal/dispatch/causepaths` cover those parts.
The tests share the database setup, fixture sender, incremental log reader, covered-record wait, export wrapper and command runner with `transaction_observer_e2e_test.go`.
The incremental reader keeps the records already parsed and reads only new complete lines; an unfinished line waits for its newline.

## The cases

Each item below names a subtest, then what it requires.

- `positive control: known short transactions with full coverage pass`

  an edit, a title change and a 4.9 s fixture, side by side, read as a pass with no long transaction, no coverage failure and no gap.
  Any coverage record in the window fails the subtest and is reported as short-case coverage noise, never accepted or thresholded away.
  The one exception is the 4.9 s fixture on a loaded runner: where its call returned 5 s or more after its send, its transaction was not known short, and its own records, held as the transaction observer's proof holds its 4.9 s case (`txobsHeldUnder5s`), may leave the window short of a pass; nothing else may

- `a 6 s hold on a path neither R1 nor a moved wait reaches is in the census and does not fail`

  a 6 s `pool-begin` fixture reads as a pass, its transaction classified as the census, and the census lists the fixture's path with its count and an age past 5 s

- `a 6 s hold on a moved lock wait R1 does not find does not pass`

  the title change held 7 s reads as a fail, its transaction, by the identity read while it waited, classified as a moved wait

- `a 6 s hold on an R1 path past the window's end is a confirmed long transaction`

  over the window from 1 s before the edit's send to 6 s after its wait was seen, while it was still open, the edit reads as a fail, classified as the R1 group `version-insert`

- `a 6 s hold on an R1 path from before the window through its end is a confirmed long transaction`

  over the window from 1 s to 6 s after the edit's wait was seen, which it opened before and outlasts, the edit reads as a fail on an R1 path

- `a late observation is nonpassing`

  a 5.3 s transaction beside the observer's connection held 5.8 s reads as no pass, with an unresolved coverage record

- `a failed observation is nonpassing`

  a 7 s transaction beside the observer's connection held 7.5 s reads as no pass, with a failed coverage record

- `an end before the look before 5 s, its answer held back past 5 s, is proven short`

  the real edit that commits at about 4.6 s, whose `ReadyForQuery` the relay holds back to 6.5 s, reads as a pass with no long transaction, no coverage failure and no gap.
  The look before 5 s is a deadline, never evidence, and a loaded runner can make it answer past 5 s: the edit then reads as a pass with the short record that look leaves, or, where no read found its backend idle first, with one unresolved record of it whose bounds straddle 5 s, never a long transaction (`longtxtest.LateLookFaults`)

- `an end interval straddling 5 s, the observer held across its look before 5 s, is settled short by its backend's state_change`

  the same edit with the observer's answers held back from 4.65 s to 5.4 s: by the client's clock its end interval straddles 5 s, but the late look finds its backend idle, whose `state_change`, no earlier than the commit, is within 5 s of the transaction's `xact_start`; it reads as a pass with no long transaction, no coverage failure and no gap, and the reader holds one `dispatch: transaction ended within 5s` record of its transaction naming that bound; the same check of a short record over the first edit's window, which needed none, fails, that window read without the first edit's short record where its own look came late.
  Where the edit ended past 5 s on the server, its case holds it to what the paragraph above the list says instead.

- `an export missing one serving process is nonpassing`

  over a window both processes served, the whole export reads as a pass of both; the export without the second process's lines, whose rollout events still name it, reads as no pass, the second process a missing process

- `a 6 s hold on an R1 path in another process that stops before its next record is found and marked incomplete`

  an edit through the second process is held, the second process is killed with SIGKILL after the reader's first record of it and within 9 s of its wait, and the window reads as no pass: the R1 transaction with no end record, and the second process's coverage interrupted

The judge leaves any coverage record incomplete whatever its path, and names the path it is of.

## The driver's negative control

A judge whose classification counts the moved wait's hold as the census fails the moved-wait subtest, and so the run.
To see it, remove `api.writeIssue` from every list of frames in `packages/envoy/internal/dispatch/causepaths/paths.json` (the owner lock's, the other moved waits' that name the title change's other locks, and the `held` catch-all's), build `./cmd/dispatch`, and run the script with `DISPATCH_BIN` naming that build: it exits 1 naming `TestCausePathsProductionControls/a_6_s_hold_on_a_moved_lock_wait_R1_does_not_find_does_not_pass`.

## What it does not prove

It does not read production: `packages/envoy/scripts/cause-paths-production.sh` runs the same programs over production's logs, rollout events and Query Insights once a release that holds the merge serves.
It holds one R1 path and one moved wait's site, not every site the path table names; the unit tests of `internal/dispatch/causepaths` classify the table's paths by their frames.

## In a build Job

Use a Linux build image with Go, PostgreSQL and the `vector` and `btree_gin` extensions installed.
Give the Job enough memory and connections for two real Dispatch processes.
The database must be started inside the Job on loopback, not supplied by production.
For example, from the repository root in the Job:

```sh
: "${PG_BIN:?directory holding initdb and pg_ctl}"
: "${TEST_PG_PORT:?unused loopback port in this Job}"
: "${EVIDENCE_DIR:?persistent output directory for this Job}"
export TMPDIR="${TMPDIR:?Job scratch directory}"
mkdir -p "$TMPDIR/postgres" "$EVIDENCE_DIR"
"$PG_BIN/initdb" -D "$TMPDIR/postgres/data" -U postgres --auth=trust
"$PG_BIN/pg_ctl" -D "$TMPDIR/postgres/data" -l "$EVIDENCE_DIR/postgres.log" \
  -o "-h 127.0.0.1 -p $TEST_PG_PORT -c max_connections=1030" -w start
trap '"$PG_BIN/pg_ctl" -D "$TMPDIR/postgres/data" -m immediate -w stop' EXIT
export LEGION_TEST_PG_DSN="postgres://postgres@127.0.0.1:$TEST_PG_PORT/postgres?sslmode=disable"
CAUSE_PATHS_EVIDENCE_DIR="$EVIDENCE_DIR/driver" \
  bash scripts/e2e/dispatch-cause-paths-production.sh
```

Retain the Job's source snapshot, its body, all result lines and `EVIDENCE_DIR`, on failure as well as success.
