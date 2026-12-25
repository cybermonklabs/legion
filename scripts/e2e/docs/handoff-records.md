# handoff-records.sh

- `handoff-records.sh`

  a phase's handoff is a record on its Dispatch issue, which the daemon writes from the report a worker's one completion carries (sjawhar/legion#2354), driven against the real Dispatch server this checkout builds, on a database of its own, and the whole daemon booted with `dispatch_url` at it, over a PostgreSQL the caller names and a `nats-server` of the run's own, through `POST /legion/v1/handoff/complete` and the real `dispatch` CLI:
  a 40 KB body reads back byte for byte and two writes are versions 1 and 2, a body one byte over the cap refused 413 `CAP_EXCEEDED` by Dispatch, which owns every bound, both through the CLI and sent raw;
  a planner's completion with no report is refused `HANDOFF_REPORT_REQUIRED`, and with its report it moves the issue on and is the plan record, written for the planner's session;
  the tester's report is the test record, and the reviewer's task names its version and session and carries it;
  each round of the implementer is a record of its own, and each tester task carries the report of the round it tests;
  the tester's, planner's and reviewer's completions carry the head their report names as `commit`, and no commit where the report names none;
  a claim of another issue gets no completion;
  with Dispatch stopped the completion is refused `DISPATCH_WRITE_FAILED`, once it is back the same completion lands and the issue's handoff list holds its one record, and that completion sent again is `HANDOFF_ALREADY_RECORDED`, or `HANDOFF_RETRY_CHANGED` with another report.
  No GitHub, no cluster

```sh
LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  [LEGION_E2E_NATS_BIN=<nats-server>] bash scripts/e2e/handoff-records.sh     # → "handoff records e2e: PASS in <n>s", exit 0
```

sjawhar/legion#2354's live proof that a phase's handoff is a record on its Dispatch issue (its A3, A6, A10 and the daemon's half of A7), which the integration issue after it runs again on main (A11).
It runs on any Linux host with `go`, `git`, `jj` 0.38 or later (the daemon's boot refuses to start without them), `awk`, `bun` (after `bun install` at the checkout's root) and `python3` (for [`lib/loopback-dsn.py`](./lib/loopback-dsn.md#libloopback-dsnpy)) — no Docker, no cluster, no GitHub, no deployed Dispatch.
`LEGION_TEST_PG_DSN` is required and names the PostgreSQL the daemon migrates and runs on;
the driver also creates Dispatch's own database on the same server and drops it on exit, so the DSN's role must be allowed to create and drop databases, and the server must offer the `pgvector` extension Dispatch's migrations create.
That server must be this machine's: the DSN's host must be loopback, and `prerequisites` refuses one that is not with exit 2, before the driver is built and before the broker starts.
The script starts no database.
The broker is the run's own, as for [`child-adoption.sh`](./child-adoption.md#child-adoptionsh).
A run takes two to four minutes, most of it building Dispatch and the driver.
The four checks are [`lib/live-daemon-proof.sh`](./lib/live-daemon-proof.md#liblive-daemon-proofsh)'s;
before them the script refuses a host with no `bun` or no `node_modules`, and exports `LEGION_E2E_REPO_ROOT`, the checkout the driver builds Dispatch from and runs the CLI out of.

| check | what it holds |
| :--- | :--- |
| `prerequisites` | `LEGION_TEST_PG_DSN` is set (the DSN itself is not printed), `go`, `awk` and `python3` are on PATH, the DSN names a loopback host ([`lib/loopback-dsn.sh`](./lib/loopback-dsn.md#libloopback-dsnsh)'s `require_loopback_dsn` reads it, and a host that is not `127.0.0.1`, `localhost` or `::1` ends the run with exit 2 before the driver is built), and a `nats-server` is named or built |
| `broker` | that `nats-server`, with JetStream, listening on a loopback address of the run's own and ready |
| `driver` | a test binary of `TestHandoffRecordsLive` (`internal/daemon/handoff_records_live_test.go`, `-tags e2e`) |
| `proof` | the steps below, each printing what it drove and what it read back between its own `== <name>` and `ok <name>` |

Nothing of the record path is stood in for.
The driver builds `packages/envoy`'s `cmd/dispatch` and runs it as `packages/dispatch/e2e/run-server.sh` does:
`DISPATCH_AGENT_TOKEN` (a token of the run's own, which the daemon's `dispatch_token_file` and the CLI's `DISPATCH_TOKEN` carry), NATS off (`DISPATCH_NATS_DISABLED=1`), the trusted identity header the setup writes through, no `DISPATCH_*`, `ENVOY_*` or `NATS_*` variable of the caller's shell, and a database `dispatch_handoff_records_<random>` of its own.
On it the driver creates a project of the run's own (`HR<6 hex>`, since a Dispatch project key is at most ten characters and the daemon's project is its Dispatch project), sets `acme/widgets` as its default repository, and creates seven issues.
It boots the whole daemon through `run`, the function `legion start` calls, with `dispatch_url` at that server, so its every Dispatch read and write
— the issue list, status writes and messages, and the record each completion's report becomes — goes to the real routes.
Four of the issues are seeded in the daemon's store, each the root of its own tree with its slot:
two in `planning`, one in `testing` and one `implementing` on open pull requests, each phase's worker a launch a previous daemon began, which the boot relaunches serving run 1.
Each worker is brought to ready over the daemon's worker stream as its pane's shim brings it (answering the daemon's negotiation and state probes, and taking each task the daemon publishes to its role on the package's `noticeListener`, Envoy's listener stand-in, as Oh My Pi takes the card: the card's `message_end` naming the stored message's event id, `agent_start` and its model's answer, starting a turn the step ends after its completion), registered under a session the step names, and completes with a grant minted for it over `POST /legion/v1/handoff/complete`, its report in the completion's `report`.
The daemon writes each record itself; the driver reads them back from Dispatch's own routes, and A6's records and the reviewer's read are the real `dispatch` CLI's (`bun packages/envoy-client/bin/dispatch.ts`) as that session (`DISPATCH_HOST=omp`, `DISPATCH_SESSION_ID`, `DISPATCH_URL`, `DISPATCH_TOKEN`), with a home, configuration file (absent) and session state of the run's own.

The `completion head` step seeds its two issues in the store on the default plan, both in `done`.
Each issue retains three retired claims, one each for the planner, tester and reviewer, with distinct sessions and ended runs at entry 1.
The issue's phase therefore differs from every claim's completion phase.
The `completion head` step's completions are the real `findHandoffReport` itself, run under bun by `completion-head.ts` as a pane's `handoff_complete` asks it.
The program reads the issue's record for the claim from the daemon (`GET /legion/v1/issues/<KEY>/record?claim=<token>`) with the shipped daemon client (`createLegionDaemonClient`, stating the contract this checkout's pi-legion speaks).
It reads as the operator, with the bearer of the file `LEGION_E2E_DAEMON_TOKEN_FILE` names (the daemon's `operator_token_file`) and no claim named, since every record read presents a credential of the daemon and the retired claims hold no registration secret.
It passes that record, with `stepCopy`'s step where the record lists tasks, and the report the file it is given holds, to `paneHandoffReport`, as pi-legion's extension makes the call.
So the phase each completion is of is the `completionPhase` the daemon selects for that claim, never one the role or the issue's phase gives, and its commit is the head the report names.
The program prints the completion that call would send as one line of JSON.

| step | driven by | read back as |
| :--- | :--- | :--- |
| `a6-a-40kb-handoff-reads-back-byte-identical-two-writes-are-versions-1-and-2` | two `handoff-write`s of 41 KB bodies (JSON objects with a proof list, non-ASCII text and literal escapes a re-encoding would change, ending in a newline) on the fifth issue, which no daemon holds | versions 1 and 2; `handoff-read` (the newest) and `handoff-read --version 1` print one metadata line, then each body byte for byte (sha256 printed) |
| `a6-control-a-body-one-byte-over-the-cap-is-refused` | `handoff-write` of a 262145-byte body, then the same body posted raw with the agent's bearer | the CLI exits non-zero carrying Dispatch's 413 `CAP_EXCEEDED`, which names 1 byte over the 262144-byte limit, since the server owns every bound and the CLI checks no length of its own; the raw post answers 413 `CAP_EXCEEDED`; the issue still lists versions 2 and 1 |
| `a3-a-planners-completion-with-no-report-is-refused` | the planner's completion with no `report` | 400 `HANDOFF_REPORT_REQUIRED`; for three seconds the issue stays in `planning`; `GET /api/v1/issues/<KEY>/handoffs` lists no record |
| `a3-control-the-planners-completion-with-its-report-is-recorded-under-its-session` | the same completion with its report | 200 and the issue in `implementing`; Dispatch holds one `plan` record, version 1, written for the planner's session, its body the report byte for byte |
| `a7-the-testers-report-is-the-record-the-reviewers-task-carries` | the relaunched tester taking its task, then its completion with verdict `pass` and its report | 200; Dispatch holds the report as version 1 of the `test` record, written for the tester's session; the issue moves to `reviewing`, and the reviewer the daemon starts takes a task the daemon publishes to its role that names `dispatch handoff-read --issue <KEY> --phase test --version 1`, the tester's session and the report, which the reviewer's own `handoff-read --version 1` prints as the tester's, byte for byte |
| `rounds-each-round-of-the-implementer-is-a-record-of-its-own` | the implementer's round-1 completion with its report; the tester the daemon starts failing the round with its own report; the implementer's round-2 completion at its new head with a new report | version 1 of the `implement` record, then `testing` and a tester task naming version 1 and carrying round 1's report; version 1 of the `test` record and `implementing` again; version 2 of the `implement` record, `testing`, and a tester task naming version 2 and carrying round 2's report |
| `completion head` | `completion-head.ts` under bun for each retained claim of the first completed issue, with a report naming a head of the run's own (40 lower-case hexadecimal characters derived from the run's issue key and the phase's word); then for each claim of the second issue, with a report naming no head; then the second issue's tester claim asked on the first issue | the driver's own read of each claimed record answers its issue at generation 1 in `done`, with the `completionPhase` of that claim's run (`planning`, `testing` or `reviewing`); each role's printed completion carries the head its report names as `commit`, beside the report; the control's three carry the report alone, with no `commit` in them at all; the other issue's claim exits 1 with no standard output and a refusal naming the missing `completionPhase` for that claim on standard error |
| `a10-with-dispatch-stopped-the-completion-is-refused` | the Dispatch process stopped (SIGINT); the planner's completion with its report | 502 `DISPATCH_WRITE_FAILED`; the issue still `planning` |
| `a10-control-dispatch-restarted-the-same-completion-lands` | Dispatch started again on the same database and port; the same completion | 200 and `implementing`; `GET /api/v1/issues/<KEY>/handoffs`, the list Conversation reads, holds one `plan` record, version 1, written for the planner's session, its body the report |
| `retry-the-landed-completion-sent-again-changed-is-refused` | that completion sent again with the same report, as a worker whose answer was lost sends it; then sent again with another report | 409 `HANDOFF_ALREADY_RECORDED`; then 409 `HANDOFF_RETRY_CHANGED`; Dispatch still holds the one record, the issue still `implementing` |

What the proof stands in for lies outside the records:
the broker is a native `nats-server`; GitHub is one REST stand-in, the daemon's (each repository with default branch `main`, the open pull request of the rounds step's branch at the head its implementer last pushed, and A7's pull request at its head, a full commit ID, on a base tip of its own, which the reviewer A7's pass starts is launched over; nothing else);
the Apps' tokens are placeholders; Envoy's listener is the package's `noticeListener`;
and no agent runs: the workflow's worker launches use the package's fake runtime, which provisions their workspaces.
The issues, pull requests, slots, the claims the boot relaunches, and the `completion head` step's retired claims and their ended runs are seeded through the store, as every daemon test seeds its fixture.
`HANDOFF_RECORDS_EVIDENCE_DIR` (default a fresh directory under `TMPDIR`, kept and printed) keeps the transcript, the `nats-server`'s log, the daemon's own, Dispatch's (`dispatch.log`) and the driver's output.
