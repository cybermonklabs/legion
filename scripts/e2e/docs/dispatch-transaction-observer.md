# dispatch-transaction-observer.sh

- `dispatch-transaction-observer.sh`

  Dispatch's transaction log in a real `envoy-dispatch`, on real PostgreSQL connections as a login that is no superuser, read by the actual reader, `envoy-dispatch long-transactions`, over the process's own stderr log, live Cloud Logging exports and the full captured Cloud Logging fixture

```sh
LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  [DISPATCH_BIN=<envoy-dispatch>] [TRANSACTION_OBSERVER_EVIDENCE_DIR=<directory>] \
  bash scripts/e2e/dispatch-transaction-observer.sh
# → "dispatch transaction observer e2e: PASS in <n>s: <n> subtests passed", exit 0
```

Runs on any Linux host with `go` and `python3` (for [`lib/loopback-dsn.py`](./lib/loopback-dsn.md#libloopback-dsnpy)), with no Docker.
CI runs it on a GitHub-hosted runner: `gh workflow run e2e.yaml --ref <branch> -f script=dispatch-transaction-observer`, the `e2e` label on a pull request, or the nightly.
It builds `./cmd/dispatch` and runs `TestTransactionObserverLive` of `packages/envoy/cmd/dispatch/transaction_observer_e2e_test.go` (build tag `e2e`), each of whose subtests is one case or one negative control and is named after it.

Both transaction-log drivers use [`lib/dispatch-transaction-proof.sh`](#libdispatch-transaction-proofsh) for setup, the Go test run and the final verdict.

## lib/dispatch-transaction-proof.sh

Sourced, never run: `dispatch_transaction_proof ROOT TEST EVIDENCE ENV_PREFIX VERDICT_LABEL WORK_PREFIX` runs either transaction-log proof as its driver's last command.
The arguments select the checkout, top-level Go test, optional evidence directory, test environment prefix, verdict label and temporary directory prefix.
It checks the loopback database input, clears inherited server settings, builds the server unless `DISPATCH_BIN` names one, and runs the selected test with `-tags e2e`.
The output, verdict lines and exit codes are the drivers' existing ones: skips and missing top-level PASS lines fail even when `go test` exits 0.
Its exit trap keeps failed evidence without the binary and removes a passing run's work directory.

## Inputs

Each item below names an input and its default, then what it means.

- `LEGION_TEST_PG_DSN` — required

  a PostgreSQL server on `127.0.0.1`, `localhost` or `::1`, named as a login that may create a login and a database, with pgvector available.
  The test makes a login of its own (`txobs_<hex>`, no superuser and no member of `pg_read_all_stats`), an empty database that login owns with the `vector` and `btree_gin` extensions, and starts the process as that login, which migrates the database at boot.
  It drops both when it ends.
  The server must allow production's pool sizes for each process.
  CI sets `max_connections=1030`.
  Fixtures run concurrently, and the test refuses a scaled connection budget.

- `DISPATCH_BIN` — unset

  the `envoy-dispatch` that serves and that reads the log; unset, the script builds `./cmd/dispatch` from this checkout's `packages/envoy`

- `TRANSACTION_OBSERVER_EVIDENCE_DIR` — unset

  the directory that keeps the evidence: the process's log (`dispatch.log`), its Cloud Logging export (`dispatch.export.json`), the log as it stood 6.2 s into the 7 s case, each log a negative control feeds the reader, every answer of the reader (`reader-<n>-<label>.json`), `classifications.json` and go test's output (`go-test.log`).
  Unset, it is the work directory's `evidence`

## How it drives the process

The process is started by `startDispatchProcessWith`, with nothing of the caller's environment or home and with `DISPATCH_TEST_HOOKS=1`.
Every fixture is a call of the test hook `POST /api/v1/transactions/_test/fixture` as the test's signed-in person, `{way, hold_ms, fail, keep_ms}`, which `store.(*Pool).RunTransactionFixture` serves on the process's own connections.
Each way is a function of `internal/dispatch/store/transaction_fixture.go` that every record's path names first, and each fixture that can reads its transaction's identity (backend pid, backend start, virtual transaction id) from inside the transaction and answers it, so the test holds every record to the identity the database gave it, never to `xact_start` or a client's span.
The concurrent index build's fixture cannot: Postgres opens and commits the build's transactions within its one `CREATE INDEX CONCURRENTLY`, so the fixture reads its identity in a statement of its own on the build's connection just before the build, and the test holds the build's records to that backend's pid.
A fixture held 4 s or more lifts the whole-transaction deadline for its own transaction alone, with `store.liftTransactionDeadline`; the concurrent index build runs in no transaction block that could lift it, and the serving process sets no such deadline.
The explicit fixtures start their hold after `BEGIN` and the identity read.
COPY sends its row immediately, and that row's trigger lifts the deadline when needed and waits on the server.
The client does not wait before submitting the row.
No pool, session or other transaction loses the deadline, and `TestATransactionFixtureLiftsOnlyItsOwnTransactionsDeadline` in package store proves it.
The registry's fixture takes the registry's existing connection through `processes.(*Registration).AcquireForTestHook`, which only a process with test hooks hands the API, and the lease fixture takes a connection of the existing lease pool with no reservation of its own.
Before judging any window, the harness checks every authenticated fixture's result, including the exempt migration runner and concurrent index build: unexpected errors fail, deliberately failing implicit work must return its expected final error, identity counts and backend/vxid identities must match, and each request must last at least its controlled hold.
Live exports use only the four genuinely captured transport entries plus the process's lines.
The hand-added `r3-test-*` records, including an intentionally unended transaction, remain in the separate full fixture for exact-span checks and never enter a live export.

The windows run one after another, each judged with the actual reader as the process's local log and as the export, which must read the same records and verdict:

- idle, from the first acknowledgement after the process is healthy to the third

- every way of the inventory, the migration runner's and the concurrent index build's, held 4.9 s and committed

- every way and every other source of connections (leases, outbox, compaction, text trees, horizon, health probe, registry), held 6 s and committed;
  at 3 s the test reads the process's backends from `pg_stat_activity`, and after it waits for the registry's heartbeat to stamp the row again and for `/healthz`

- every way held 6 s and failed

- every way held 7 s, with the process's log read 6.2 s in

- every way held 16.2 s

- an unread response of 0.2 s left unread 5.7 s, two transactions in one simple-protocol message (5.3 s and 7.5 s), a batch that commits and goes on (6 s each), a pooled connection given back with its transaction open and a connection of `Dedicated` closed with its transaction open (6 s each), side by side

- an unread response whose transaction ends at 4.8 s, left unread 6.5 s

- the same unread response, with the observer's connection held 0.8 s by an observer-held fixture of a 0.1 s transaction, sent once the observer's backend has started a statement more than 4 s after the window's send (its `query_start`), which is the observer's first read of the response's transaction

- a 1.5 s probe and a 9 s idle transaction on the transaction observer's own connection

- a 5.3 s transaction beside the observer's connection held 5.8 s, then a 7 s transaction beside it held 7.5 s

- a 1.5 s probe and a 7 s idle transaction on the observer's own connection, whose backend the test ends (`pg_terminate_backend`) once that transaction's `own read` record is written, so the fixture's commit fails on the closed connection; then three acknowledgements after the window, and the observer's backends as `pg_stat_activity` lists them

After those acknowledgements, the test kills the process with SIGKILL.

Each hold of a transaction the test requires proven long is 6 s or more: the observer proves a transaction long only by a read that still finds it open past 5 s, and a loaded runner can make that read late, so each such hold leaves it a second past 5 s.

## The cases

Each item below names a subtest, then what it requires.

- `the process runs as a login with no statistics grant`

  the login is neither a superuser nor a member of `pg_read_all_stats`, and the process's backends log in as it, so every long-transaction record below is the observer reading its own login's backends

- `the hook refuses a caller with no credential and a way it does not know`

  401 or 403 with no credential, and 400 for an unknown way

- `the observer's connection is counted in the process's connection budget`

  with every fixture of the 6 s window open, the process holds one `dispatch-transaction-observer` connection, at most one health probe's, and no more than `store.ConnectionsPerTestProcess` in all

- `an idle process has full coverage, no record and makes no read`

  the reader passes the idle window with no record of the transaction log, and each acknowledgement that covers the window alone counts no read of Postgres's view, no failure and nothing incomplete, so the observer's own reads never ask for more

- `4.9 s commit logs nothing on every way, and the window passes`

  no way writes a record, and the reader passes the window: a known short transaction is no long transaction and no coverage record.
  The hold is a client sleep between round trips or a statement's own, so on a loaded runner a fixture's call can return 5 s or more after its send, and its transaction is then not known short: such a fixture may write its open line and its end line past 5 s, or what a late look leaves of a transaction that ended before 5 s (`txobsHeldUnder5s`, `longtxtest.LateLookFaults`), and its records may leave the window short of a pass, with no gap and no record no fixture wrote

- `6 s commit logs its line and its end on every way and every source`

  each way and each source, the registry's among them, writes exactly an open line at 5 s or past and an end line of 6 to 7 s, `end=commit` (`rollback` at a cut) and `seen=ready`, under the identity the fixture read, on its own `application_name`;
  the migration runner's and the concurrent index build's write nothing, and no other record is in the window

- `the registry's heartbeat and the health probe resume after their fixtures`

  the registry's row is stamped live after the fixture, within `processes.LiveWindow`, and `/healthz` answers 200

- `6 s rollback logs its line and its end=rollback on every way`

- `6.2 s into a 7 s transaction its line is in the log before it ends`

  the log as it stood 6.2 s in reads one open line of each way and no end, and the reader holds each as a long transaction with no end record;
  the whole log then reads its open line and its end of 7 to 8 s

- `16.2 s logs a line each 5 s under one id, and the middle span holds the 10 s line alone`

  three open lines within a second past 5, 10 and 15 s and an end line, under one identity;
  the span from 9 s after the last send to 14.5 s after the first, which starts after each transaction's first line and ends before its end, reads its 10 s line alone

- `unread response, one message, commit and go on, and closed connections`

  the unread response of 0.2 s writes nothing;
  of the two transactions of one message, the first, dated only by the message's `xact_start`, is an unresolved coverage record under its own identity whose bounds straddle 5 s, and the second is long under another, ended by its `COMMIT`;
  the batch's first transaction ends `unknown`, `seen=observed`, and its second `commit`, `seen=ready`, each under its own identity;
  each closed connection's transaction ends `closed=true end=rollback` at 6 to 7 s

- `an unread response ending at 4.8 s is found gone by the look before 5 s and logs nothing`

  the response unread past its transaction's end at 4.8 s writes no record and the window passes: the observer's look due 4.95 s after the candidate opened finds the transaction gone while the client's bound on its length is still within 5 s.
  That look is a deadline, never evidence, and a loaded runner can make it answer past 5 s: the response then has the short record that look leaves, which no window check counts, or one unresolved record of it whose bounds straddle 5 s, which leaves the window short of a pass, never a long transaction (`longtxtest.LateLookFaults`)

- `with the observer held across its look before 5 s, the same end is settled short by its backend's state_change`

  with that look held past 5 s, the client's bounds on the same response's length lie on both sides of 5 s, but the look finds its backend idle with no transaction, and the backend's `state_change`, no earlier than the transaction's end, is within 5 s of its `xact_start`: one `dispatch: transaction ended within 5s` record naming the transaction the fixture read, its `state_change`, `xact_start` and `bound_ms`, no coverage record and no long transaction, and the window passes;
  the observer-held fixture's 0.1 s transaction writes nothing, and the same check over the log without its short record fails

- `the observer's reads are bounded at the server and it never reads its own backend`

  the probe held past the observer's `statement_timeout` is ended by the server (SQLSTATE 57014);
  the 9 s idle transaction on the observer's own connection is one `own read` coverage record on that connection, and each acknowledgement written wholly inside it counts no read.
  Only its transaction deadline is lifted: the observer's normal `statement_timeout` stays in force, also checked by `TestTheObserverFixtureKeepsStatementBoundsWhileHoldingATransaction` in package store

- `a late observation and a failed one are coverage records, never a pass`

  the transaction the held observer reads late is one unresolved record from 0 to about 5.3 s naming no transaction;
  the one it cannot read is a `failed` record with its error, then an unresolved record of about 7 s;
  neither window passes or holds a long transaction

- `the observer's own backend ended by the server is coverage until a replacement reads it gone, and the span after passes`

  the fixture's probe was ended by the server (SQLSTATE 57014), it read one transaction on the backend the test ended, and its commit failed with the termination (57P01), the one error the fixture-completion guard requires of this run;
  the window holds that transaction's `own read` record and then, once the replacement connection read the old backend gone, an unresolved record from 0 to 7 to 9 s, both on the observer's connection, and does not pass;
  the span of the three acknowledgements after the window passes, each counting nothing incomplete, and the process then holds one observer connection, another backend than the ended one

- `a killed process is an interrupted gap`

  the span of the kill reads an `interrupted` gap of the process, and the log holds no stop record

- `the reader reads the captured Cloud Logging fixture's exact spans`

  over every span of `internal/dispatch/longtx/testdata/cloud-logging-export.json.spans.json`, the reader of the full captured export answers exactly the records written for it and, for a judged span, its verdict.
  The export's first four entries were captured with the `gcloud logging read` command `internal/dispatch/longtx/testdata/README.md` names

`classifications.json` records a separate entry for each transaction identity, from the actual reader verdict, beside the class that window's check expects.
The two transactions of one message remain separate `coverage` and `long` entries; the 4.8 s unread response is `short` read on time and `short` with the observer held, settled by its backend's `state_change`, the observer-held fixture beside it is `short`, and the transaction on the ended own backend is `coverage`.
A run of the 4.9 s window or of the 4.8 s unread response whose records its check takes from a late look, as its case above says, may read `long` (the 4.9 s window only) or `coverage` in place of `short`; its entry says so (`LateLook`).
The migration runner and the concurrent index build are `exempt`, never `short`.
Short implicit fixtures that return no identity are explicitly unnamed, rather than assigned a fabricated id.
Every entry keeps its identity source, fixture hold, reader transaction and records, and a class different from the expected one fails the test.

## Negative controls

Each control changes one input taken from the running, authenticated transactions of the windows above, never from a process that failed to start, and its subtest fails unless the check it names fails on that input.
The reader's controls change the captured log, not the code.

- `control: logging removed from one opening path fails the long case`

  the watched `pool-begin` fixture must first pass the positive 6 s assertion; removing its path's records from the captured input must then fail the same assertion

- `control: suppressing the pre-end and repeated records fails the 6 s and middle cases`

  the 6.2 s log with its open lines removed fails each way's pre-end check, and the whole log with the open lines of the middle span removed fails each way's middle check

- `control: a short transaction logged as long fails the 4.9 s case`

  a long-transaction record added for each 4.9 s fixture fails each way's check: an open line with no end line is neither none nor what a fixture whose call ran past 5 s may write

- `control: removed coverage records fail the idle window`

- `control: a dropped failure, late or own-read record still fails the reader`

  with every coverage record removed, the failed, late and ended-own-backend windows still fail, each with a `missing failure record` gap, since the acknowledgement after each counts the failure its record held;
  each window's own check of its records (the failed read's record and the unresolved one, the late record, the own-read record and the unresolved one) fails too

- `control: a later acknowledgement counting the ended backend incomplete fails the recovery`

  the whole log with the second acknowledgement after the ended own backend's window changed to `incomplete=1` fails the recovery's check

- `control: merging the two transactions' identities fails their cases`

  the one-message and the commit-and-go-on transactions written under one identity fail their checks

- `control: a long transaction with no end record stays open in every later span`

  with the 7 s transactions' end records removed, the span after their ends reads each as a long transaction with no end record and does not pass, where the whole log reads none of them there

- `control: a long-transaction record dropped from the captured export fails its exact spans`

  the captured export with its first long-transaction record removed fails the exact-span check of `the reader reads the captured Cloud Logging fixture's exact spans`

- `control: fixture checks reject early errors and missing work`

  copies of completed authenticated fixture results with an opening error, missing identity, early return or wrong deliberate error must fail the fixture-completion guard

The inventory's own negative control (`TestEveryConnectionTheDispatchServerOpensIsInTheTransactionInventory`, run on the base this pull request lands on) is not run here.

## What it does not prove

It runs on a server without TLS: `TestATLSBufferedQueryKeepsChannelBindingAndLogsNothing` in package store proves the watch under TLS with SCRAM channel binding, given `DISPATCH_TEST_TLS_DATABASE_URL`.
It does not prove production behavior: the spec's production check (`c-cause-paths-production` of dispatch://LINUX-2878/spec) checks the cause paths and moved lock waits against production's log, and records other long transactions for the later whole-server bound work.
