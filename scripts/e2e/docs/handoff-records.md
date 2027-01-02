# handoff-records.sh

The script runs the live daemon and Dispatch against isolated databases on a local PostgreSQL server.
It checks that Dispatch preserves handoff bodies, records reports from task launches under the worker's session, and recovers a pending report after Dispatch restarts.

```sh
LEGION_TEST_PG_DSN='postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable' \
  bash scripts/e2e/handoff-records.sh
```

Run on Linux with Go, Git, Jujutsu 0.38 or later, `awk`, Bun, and Python 3.
Run `bun install` at the checkout root before running the script.
Supply a running PostgreSQL server through `LEGION_TEST_PG_DSN`.
The role needs permission to create and drop databases, and the server needs the `pgvector` extension for Dispatch migrations.
Use a loopback address.
The script rejects a remote database before it builds the driver or starts the broker.
The proof starts its own JetStream broker, as in [`child-adoption.sh`](./child-adoption.md#child-adoptionsh).
Set `LEGION_E2E_NATS_BIN` to use an existing `nats-server` binary.
The four checks use [`lib/live-daemon-proof.sh`](./lib/live-daemon-proof.md#liblive-daemon-proofsh).
The script sets `LEGION_E2E_REPO_ROOT` to locate the Dispatch source and command-line client.
It requires `bun` on `PATH` and `node_modules` at the checkout root.

| check | what it holds |
| :--- | :--- |
| `prerequisites` | `LEGION_TEST_PG_DSN` is set (the DSN itself is not printed), `go`, `awk` and `python3` are on PATH, the DSN names a loopback host ([`lib/loopback-dsn.sh`](./lib/loopback-dsn.md#libloopback-dsnsh)'s `require_loopback_dsn` reads it, and a host that is not `127.0.0.1`, `localhost` or `::1` ends the run with exit 2 before the driver is built), and a `nats-server` is named or built |
| `broker` | that `nats-server`, with JetStream, listening on a loopback address of the run's own and ready |
| `driver` | a test binary of `TestHandoffRecordsLive` (`internal/daemon/handoff_records_live_test.go`, `-tags e2e`) |
| `proof` | the steps below, each printing what it drove and what it read back between its own `== <name>` and `ok <name>` |

The driver builds `packages/envoy/cmd/dispatchd`, starts it on its own database, and creates a project with seven fixture issues.
The body-size cases use the shipped `dispatch` CLI with an isolated home.
The CLI and the direct write use `POST /api/v2/issues/<KEY>/handoffs`.
A body over the limit returns HTTP 413 `REQUEST_TOO_LARGE`.
`GET /api/v2/issues/<KEY>/handoffs` lists the records.
The latest read adds `phase=implement&sort=-version&limit=1&include=body`.
The reviewer's CLI uses a broker token bound to its registered session.
Dispatch's access log identifies that session on the list request and `GET /api/v2/handoffs/<ID>`.

The runtime cases connect Dispatch to the private JetStream broker and boot the daemon with its broker credential.
The planner, tester, and first implementation cases begin with a registered legacy worker.
The fixture uses the retained run's original position, entry, and process when it saves the source for import.
The handover event wakes the daemon to import it through Dispatch.
The retained worker completes through `POST /legion/v1/handoff/complete` with a grant minted for its registered session.
The daemon forwards the saved report under that session.
Dispatch supplies the successor launches.
The test registers workers over the daemon's worker stream and joins each task prompt to its saved launch.

The `completion head` step seeds its two issues in the store on the default plan, both in `done`.
Each issue retains three retired claims, one each for the planner, tester and reviewer, with distinct sessions and ended runs at entry 1.
The issue's phase therefore differs from every claim's completion phase.
The `completion head` step's completions are the real `findHandoffReport` itself, run under bun by `completion-head.ts` as a pane's `handoff_complete` asks it.
The program reads the issue's record for the claim from the daemon (`GET /legion/v1/issues/<KEY>/record?claim=<token>`) with the shipped daemon client (`createLegionDaemonClient`, stating the contract this checkout's pi-legion speaks).
It authenticates as the operator using the token file named by `LEGION_E2E_DAEMON_TOKEN_FILE`.
It passes that record, with `stepCopy`'s step where the record lists tasks, and the report the file it is given holds, to `paneHandoffReport`, as pi-legion's extension makes the call.
So the phase each completion is of is the `completionPhase` the daemon selects for that claim, never one the role or the issue's phase gives, and its commit is the head the report names.
The program prints the completion that call would send as one line of JSON.

| step | driven by | read back as |
| :--- | :--- | :--- |
| `a6-a-40kb-handoff-reads-back-byte-identical-two-writes-are-versions-1-and-2` | Write two 40,985-byte bodies through `handoff-write`, then read the newest body and version 1 through the CLI. | Both bodies match byte for byte. The direct v2 latest read retains the version 2 ID and exact body. |
| `a6-control-a-body-one-byte-over-the-cap-is-refused` | Write 262,145 bytes through the CLI and post the same body to `/api/v2/issues/<KEY>/handoffs`. | The Dispatch access log records the CLI POST returning HTTP 413 `REQUEST_TOO_LARGE`. The direct POST returns the same status and code. Both name the 262,144-byte limit. The v2 list retains the original IDs at versions 2 and 1. Substituting either ID while keeping both versions fails the identity check. |
| `a3-a-planners-completion-with-no-report-is-refused` | Submit a completion with no report as the same registered planner before and after its authenticated import. | The completion returns HTTP 409 `HANDOFF_NO_RUN` before import and HTTP 400 `HANDOFF_REPORT_REQUIRED` after import. Both refusals leave the report and successor absent. |
| `a3-control-the-planners-completion-with-its-report-is-recorded-under-its-session` | Submit the imported planner's original report, then approve version 1 of the issue's primary spec through Dispatch. | The receipt and version 1 handoff retain the worker, daemon actor and exact report. Dispatch cites the same primary spec and version before and after approval. Work stays absent before approval. In Dispatch's database the exact approval precedes the only work attempt, which receives a native prompt. |
| `a7-the-testers-report-is-the-record-the-reviewers-task-carries` | Submit the completion helper's report from the imported tester's launch, then run the versioned handoff command from the reviewer's prompt. | The prompt carries the tester's receipt, attempt, launch, session, handoff version and body. Dispatch identifies the reviewer on both reads. The command returns the original ID, author and body. The same command with the tester's credential yields the same report under a different authenticated caller. |
| `rounds-each-round-of-the-implementer-is-a-record-of-its-own` | Report from the imported implementer, return the work with a failed test, and report a second implementation at a distinct head. | The implementation reports have distinct receipts and handoff IDs at versions 1 and 2. Each tester receives its own round's report and an `implement` command for that version. After round two, both v2 detail reads return their original IDs, authors and bodies. |
| `completion head` | Run `completion-head.ts` for each retained tester, planner and reviewer claim, with and without a head. Repeat with a claim from the other issue. | The completion includes the exact report and its named head as `commit`, or omits `commit` when the report has no head. The other issue's claim exits 1 with no completion. The imported tester's receipt retains the head the same helper extracted in the reviewer case. |
| `a10-with-dispatch-stopped-the-completion-stays-pending` | Stop the Dispatch process and complete the imported planner's task. | The daemon answers HTTP 200 and retains the exact attempt, launch, session and report locally. The Dispatch database holds zero reports and handoffs for the completion, and no successor starts. |
| `a10-control-dispatch-restarted-the-same-completion-lands` | Restart Dispatch on the same database and port. | The daemon submits the pending report and retains its receipt. Dispatch holds one version 1 planner handoff and exactly one work successor launches. |
| `retry-the-landed-completion-sent-again-changed-is-refused` | Retry the original report and a changed body as the same registered planner through the daemon. Repeat both requests directly against Dispatch. | The daemon acknowledges the unchanged retry with HTTP 200 and refuses the changed body with HTTP 409 `HANDOFF_RETRY_CHANGED`. Dispatch returns the original receipt and refuses the changed body with HTTP 409 `RUN_REPORT_CONFLICT`. After each retry Dispatch lists only the original handoff, both stores keep the original report, and one work successor remains. |

The fixture uses a local GitHub REST stand-in for repository and pull request facts.
The fake runtime provisions workspaces and records process starts.
The worker shims connect to the daemon.
The fixture seeds the retained claims, the tester's pull request facts, and the completed issues used by `completion-head.ts`.

`HANDOFF_RECORDS_EVIDENCE_DIR` (default a fresh directory under `TMPDIR`, kept and printed) keeps the transcript, the `nats-server`'s log, the daemon's own, Dispatch's (`dispatch.log`) and the driver's output.
