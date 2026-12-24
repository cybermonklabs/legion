# engine-cases.sh

`scripts/e2e/engine-cases.sh` runs one engine case by the name of its file.
`scripts/e2e/engine-cases.sh --list` lists every case in this checkout, one per line.
A daemon case is a shell file directly under `scripts/e2e/engine-cases/`, and runs as `engine-cases.sh CASE [ARGS…]`.
A Dispatch-tier case is a shell file under `scripts/e2e/engine-cases/dispatch/`, and runs as `engine-cases.sh dispatch/CASE [ARGS…]`.
The runner passes the arguments to the case, and passes back its output and exit status.
An unknown case or a malformed name exits 2.
To add a case, add its file; the list and the runner read the directory.

`bash scripts/e2e/engine-cases/test/runner.test.sh` tests the runner and the mode probe with stand-in `legion` binaries.

## Exit status and verdicts

A case prints `PASS`, `FAIL` or `UNKNOWN` first on its verdict line.
`PASS` exits 0 and `FAIL` exits 1.
`UNKNOWN` exits 3: the case could not read the fact it judges, so it is not a pass.
A case that judges a fact prints `UNKNOWN` when it cannot read that fact.
It prints `FAIL` only when the fact was read and differs.

## Daemon cases

### `a2-mode-probe`

`engine-cases.sh a2-mode-probe --source LEGION --issue KEY [--config FILE]` reads the issue's `mode` from `legion state --json`.
`--source` names the `legion` binary, or a directory that holds it, and `--config` names the `legion.yaml` it reads.
Mode `a2` prints `PASS` and mode `a1` prints `FAIL`.
A `legion state` that fails, or a state with no `mode` for the issue, prints `UNKNOWN`: a Legion build from before the A2 engine cannot give a pass.
The [`architect-a2`](lib/architect-a2.md) case uses this probe to wait until the daemon runs its issue in mode `a2`.

### `architect-a2`

`engine-cases.sh architect-a2 --source CHECKOUT` runs [`single-node-acceptance.sh`](single-node-acceptance.md) with `--scenario architect-a2`, on the single-node rig and its inputs.
[Its page](lib/architect-a2.md) describes the fixture, the judge and their controls.
On a source without A2 operations, such as `origin/main` before the A2 engine, the case fails at setup.

## Dispatch-tier cases

### `dispatch/engine-contract`

`DATABASE_URL=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable engine-cases.sh dispatch/engine-contract` proves three parts of Dispatch's engine contract.
It runs no daemon, agent or model.
The run resets the database's public schema, so `DATABASE_URL` must name a loopback PostgreSQL with pgvector that no one else uses.
It needs `go`, `bun` with this checkout's `node_modules`, `curl`, `psql`, `openssl` and `python3`.

The case builds `envoy-dispatch` with `-tags testhooks,engineanswerloss`, or takes `DISPATCH_BIN`.
It refuses a binary whose build information does not show the `engineanswerloss` tag.
It starts that Dispatch with `DISPATCH_ENGINE_ANSWER_LOSS=work_decision`, so Dispatch drops the answer of the first committed work decision after the commit.
It also starts `natsd` with the `ENVOY_NOTIFICATIONS` stream, and the fake Envoy and GitHub of `packages/dispatch/e2e`.
The driver [`lib/engine-contract.ts`](../lib/engine-contract.ts) makes project `ENG` with default mode `a2` and two A2 issues.
The daemon's role-holder publish names one architect session for both issues.

The driver reads each event from the stream, by its subject `notifications.dispatch.issue.ENG.<KEY>.<type>` ([`lib/nats-stream.ts`](../lib/nats-stream.ts)'s `subjectMessages`).
It counts distinct events by event ID.
It checks each engine payload against its definition in `packages/contracts/schemas/engine-events.schema.json` ([`lib/engine-events.ts`](../lib/engine-events.ts)).
Each case runs its control first:

- `session-requested`: control: the stream holds the issue's own `issue.created`.
  Control: a session request from a session that is not the custodian is refused `not_custodian` and publishes no `work.session_requested`.
  Then the architect's committed decision with one `session_request` publishes one `work.session_requested`.
  Its payload names the decision, the request, the role, the task and the issue's epochs and mode.

- `lost-answer`: the first committed decision gets no answer, because Dispatch closes the connection.
  Control: a decision under a new `Idempotency-Key`, at the record's current revision and with a new action ID, commits and publishes its own event.
  Then two retries with the first key and body get the same stored answer, with the record revision of the first commit.
  The stream still holds one `work.session_requested` for the first decision.

- `close-basis`: control: the issue whose Verification names only a `before_merge` check is refused verified close.
  The refusal is `close_basis_unmet` without an `after_merge` condition.
  Then verified close of the issue with a pending `after_merge` check answers 200 `refused` `close_basis_unmet`.
  It publishes an `issue.close_basis` that does not hold and names `after_merge`, and the issue does not become `done`.

A sentinel comment from another session ends each window in which an event must not appear.

The last line is `engine contract e2e: PASS` or `engine contract e2e: FAIL at <check>`.
`ENGINE_CONTRACT_EVIDENCE_DIR` keeps the logs (`logs/cases.log`, `logs/dispatch.log`, `logs/dispatch-buildinfo.txt` and each service's log).
Without it, a failed run keeps its work directory and prints its path.

## Where the runner is listed

`.github/e2e-scripts.json` lists `engine-cases.sh` under `elsewhere` with what its cases need, since its daemon cases need the single-node rig.
