# held-merge-close.sh

The proof boots the whole daemon over PostgreSQL and NATS.
GitHub's own-merge event moves a child held because its task stopped into `verifying`, without an architect's `done`.
Passing checks close the child.
A missing pass keeps it waiting.
A child parked on the board stays out of the workflow in `backlog` at generation 1 after its merge.

```sh
LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  [LEGION_E2E_NATS_BIN=<nats-server>] bash scripts/e2e/held-merge-close.sh     # → "held merge close e2e: PASS in <n>s", exit 0
```

The proof also covers Dispatch's echoes of the daemon's writes, an undo refused once, and a set-back of `done` on a merged child whose task still runs.
Runs on any Linux host with `go`, `awk` and `python3` (for [`lib/loopback-dsn.py`](./lib/loopback-dsn.md#libloopback-dsnpy)) — no Docker, no cluster, no agent, no GitHub — so a Legion pod, CI and a devbox all run it.
`LEGION_TEST_PG_DSN` is required and names the PostgreSQL the daemon migrates and runs on;
the script starts none.
The DSN's host must be loopback: `prerequisites` refuses one that is not with exit 2, before the driver is built and before the broker starts.
The broker is the run's own, as for [`parent-waits.sh`](./parent-waits.md#parent-waitssh).
The four checks below are [`lib/live-daemon-proof.sh`](./lib/live-daemon-proof.md#liblive-daemon-proofsh)'s, the run `parent-waits.sh` makes too.

| check | what it holds |
| :--- | :--- |
| `prerequisites` | `LEGION_TEST_PG_DSN` is set (the DSN itself is not printed), `go`, `awk` and `python3` are on PATH, the DSN names a loopback host ([`lib/loopback-dsn.sh`](./lib/loopback-dsn.md#libloopback-dsnsh)'s `require_loopback_dsn` reads it, and a host that is not `127.0.0.1`, `localhost` or `::1` ends the run with exit 2 before the driver is built), and a `nats-server` is named or built |
| `broker` | that `nats-server`, with JetStream, listening on a loopback address of the run's own and ready |
| `driver` | a test binary of `TestHeldMergeCloseLive` (`internal/daemon/held_merge_close_live_test.go`, `-tags e2e`) |
| `proof` | the seven scenarios below, each a subtest of its own on a child of its own, printing what it drove and what it read back between its own `== <subtest>` and `ok <subtest>`, or `FAIL <subtest> at <assertion>`, after which the next scenario still runs |

The driver boots the whole daemon through `run`, the function `legion start` calls, over that PostgreSQL and that broker, and seeds one root R implementing on an open pull request with base `main`, holding its tree's slot, its design gate approved, its implementer's claim and its architect's claim mid-launch, both of which the boot relaunches.
R's architect registers after relaunch for the scenarios that drive a status write.
The driver waits for the daemon to read the running issues' pull request links before it sends merges.
Seven children of R are recorded, one for each scenario, each handed to Legion at generation 1 with a plan of one task, `a`, whose steps are the implementer's and the reviewer's, on the child's own issue branch:
the six held ones stand held from `admitted` for their stopped task at the status `todo`, holding no slot, task `a` stopped before its first step;
f's child stands `implementing` at `in_progress` with a slot of its own, task `a` running at its implementer's step and its implementer's claim mid-launch.
No child has a pull request at the boot: each one's opens and merges as GitHub's envelopes say, the merge carrying its merge commit and GitHub's `merged_at`.
The project's `production_check` is off, so a merged child's close waits for the checks of its Verification document alone, as the workflow's own tests of these scenarios set it.
The Dispatch stand-in answers a verification read with a check compared with `main` at the child's merge commit.
It gives b a pass and the other waiting cases no result.
Where a scenario tests echoes, the driver sends the next issue events under the daemon's session in the order the stand-in took the writes.
Facts enter only as production's do:
each done and each echo as a `notifications.dispatch.issue.…` envelope on the `ENVOY_NOTIFICATIONS` stream, and the opening and the merge of each child's pull request as `notifications.github.….pr.<n>` envelopes on the same stream;
and the daemon's own HTTP routes for the architect's registration and readiness.
Each scenario reads `GET /legion/v1/state` and what the daemon wrote to the Dispatch stand-in, and the store for the `processed_events` row of each event it waits on and for the outbox's status rows of its child, which no route shows.
Every wait of a scenario is bounded, so a scenario that fails fails alone.

| subtest | driven by | read back as |
| :--- | :--- | :--- |
| `a-the-merge-stands-the-held-child-in-verifying` | GitHub opens and merges the stopped child's own pull request | the merge puts the child in `verifying` at generation 1, with a stored close wait and no architect `done` |
| `b-a-child-whose-check-passes-closes-on-its-checks` | the same, on the child whose check has a pass | the daemon writes `done` after its checks pass, with generation 1 unchanged |
| `c-a-check-with-no-pass-keeps-it-in-verifying-and-close-wait-md-names-it` | the same, on the child whose check has no result | the child stays in `verifying`, and `close-wait.md` names the check |
| `e-the-echoes-of-the-daemons-status-writes-leave-it-in-verifying` | the merge, then Dispatch's echo of the daemon's status writes | the child stays in `verifying` at generation 1, without a new run |
| `g-a-refused-first-status-write-still-leaves-dispatch-at-testing` | after the merge and counted read put the child in `verifying` at `testing`, the architect writes `done`; Dispatch refuses the first set-back with `409 ISSUE_CHANGED` | the daemon retries, the stand-in shows `testing`, and the child stays in `verifying` at generation 1 |
| `d-a-board-parked-child-stays-parked-at-its-merge` | a person parks the child in `backlog`, then GitHub merges its pull request | the child stays out of the workflow in `backlog` at generation 1, without a status write |
| `f-the-done-on-a-merged-running-child-is-set-back` | GitHub's events of the opening and the merge of the running child's pull request while it implements, then Dispatch's `issue.closed` event of the child at done, its actor R's architect's session; then Dispatch's echoes | the child still `implementing` after its merge; the first status write the stand-in takes of it after the done is `in_progress`, its earlier status; it stays `implementing` at generation 1, and after the echoes, over three seconds, it still does, never in `verifying` |

What the proof stands in for lies outside the change:
the broker is a native `nats-server`, Dispatch is the board the whole-daemon drivers share (`liveDispatch`, in `internal/daemon/dispatch_board_test.go`), grown to answer an issue's checks a test gives it (`verify`), to keep each `close-wait.md` the daemon uploads (`closeWaitsOf`) and to refuse one status write of an issue once (`refuseNextStatusWrite`), Envoy's listener is the package's `noticeListener`, GitHub is the harness's REST stand-in for R's pull request (`liveGitHub`, in `internal/daemon/live_issue_proof_test.go`), which answers each branch's ref and the create of an issue branch itself, the two Apps' tokens are placeholders, and no agent runs:
every claim is launched by the package's fake runtime, which provisions its own workspace so the daemon clones nothing.
R, its pull request, its slot, its design gate and its two claims, and each child's record, plan, hold, slot and claim, are seeded through the store, as every daemon test seeds its fixture.
The configuration, the store and its migrations, the HTTP API, the claim supervision, `openWorkflow`, the JetStream consumers, the admission pass and the outbox lanes, which make each status write, each read of a child's checks and each upload of its `close-wait.md`, are the real ones.
`HELD_MERGE_CLOSE_EVIDENCE_DIR` (default a fresh directory under `TMPDIR`, kept and printed) keeps the transcript, the `nats-server`'s log, the daemon's own, which the driver writes through `LEGION_E2E_DAEMON_LOG`, and the driver's output.

The verification case rejects a daemon that leaves a child held after its own merge.
The park case rejects a daemon that moves a parked child into the workflow, changes its `backlog` status or generation 1, or writes a status for it.
The retry case rejects a daemon that gives up after `ISSUE_CHANGED`.
The running-child case rejects a daemon that accepts the architect's `done`.
