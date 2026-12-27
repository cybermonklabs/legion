# held-merge-close.sh

- `held-merge-close.sh`

  Dispatch alone commits the status of a merged child held with its task stopped, driven through the whole daemon `legion start` boots, over a PostgreSQL the caller names and a `nats-server` of the run's own, with each child's moves as Dispatch envelopes, the opening and the merge of its pull request as GitHub envelopes, and the architect's registration, readiness and close over the daemon's own HTTP routes:
  the owning architect's own `done` in Dispatch on such a child takes it out of the workflow at `done`, and the daemon writes no status of its own;
  the architect's `close_root` asks Dispatch's verified close once, and the child leaves the workflow on Dispatch's `issue.closed` event rather than on the answer of the request;
  a close Dispatch refuses is not asked again and leaves the child where it was;
  a merge alone moves no such child, and the `done` on a merged child whose task runs takes it out too, with no status written back.
  No GitHub, no cluster, no agent

```sh
LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  [LEGION_E2E_NATS_BIN=<nats-server>] bash scripts/e2e/held-merge-close.sh     # → "held merge close e2e: PASS in <n>s", exit 0
```

The proof holds two claims of the change.
Scenarios a, b and e hold the close: the architect's `done` in Dispatch, and the architect's `close_root`, each end a held merged child at `done` without the daemon writing a status, and the daemon takes the close from Dispatch's own event.
Scenarios c, d and f hold that nothing else changes: a refused close leaves the child held and is asked once, a merge with no close moves such a child nowhere, and the `done` on a merged child whose task runs takes it out at `done` with no status written back.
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
| `proof` | the six scenarios below, each a subtest of its own on a child of its own, printing what it drove and what it read back between its own `== <subtest>` and `ok <subtest>`, or `FAIL <subtest> at <assertion>`, after which the next scenario still runs |

The driver boots the whole daemon through `run`, the function `legion start` calls, over that PostgreSQL and that broker, and seeds one root R implementing on an open pull request with base `main`, holding its tree's slot, its design gate approved, its implementer's claim and its architect's claim mid-launch, both of which the boot relaunches.
R's architect registers on its relaunch and reports ready as the session that writes each `done` and calls each `close_root`, and the driver waits for the daemon's boot fact, until which a merge's move waits for the boot's read of the running issues' links.
Six children of R are recorded, one for each scenario, each handed to Legion at generation 1 with a plan of one task, `a`, whose steps are the implementer's and the reviewer's, on the child's own issue branch:
the five held ones stand held from `admitted` for their stopped task at the status `todo`, holding no slot, task `a` stopped before its first step;
f's child stands `implementing` at `in_progress` with a slot of its own, task `a` running at its implementer's step and its implementer's claim mid-launch.
No child has a pull request at the boot: each one's opens and merges as GitHub's envelopes say, the merge carrying its merge commit and GitHub's `merged_at`.
The project's `production_check` is off.
Facts enter only as production's do:
each `done` and each echo as a `notifications.dispatch.issue.…` envelope on the `ENVOY_NOTIFICATIONS` stream, and the opening and the merge of each child's pull request as `notifications.github.….pr.<n>` envelopes on the same stream;
and the daemon's own HTTP routes for the architect's registration, readiness, grant and `POST /legion/v1/roots/close`.
Each scenario reads `GET /legion/v1/state` and what the daemon asked of and wrote to the Dispatch stand-in, and the store for the `processed_events` row of each event it waits on and for the outbox's status rows of its child, which no route shows.
Every wait of a scenario is bounded, so a scenario that fails fails alone.

| subtest | driven by | read back as |
| :--- | :--- | :--- |
| `a-the-done-takes-the-held-merged-child-out-at-done` | GitHub's events of the opening and the merge of the held child's pull request, then Dispatch's `issue.closed` event of the child at `done`, its actor R's architect's session | the pull request recorded open, then merged, and the child still held from `admitted` for its stopped task at `todo`; then the child out of the workflow at `done`, status `done`, generation 1, the stand-in taking no status write of it, and the same over three seconds |
| `b-close-root-asks-one-verified-close-and-the-child-leaves-on-dispatchs-event` | the same opening and merge, then R's architect's `POST /legion/v1/roots/close` of the child with a grant its session bought; then Dispatch's `issue.closed` event of the child under the daemon's own session | the stand-in took one close request of the child, at the revision the daemon read, and Dispatch shows the child `done`; over three seconds, before the event, the child stays held from `admitted` for its stopped task at `todo` and generation 1; after the event, out of the workflow at `done`, generation 1, with no status write of the daemon's own, and the same over three seconds |
| `c-a-refused-close-is-asked-once-and-leaves-the-child-held` | the stand-in armed to refuse the next close request of the child once, `409 CLOSE_CHECK_PENDING`; then the same opening, merge and `close_root` | the stand-in made the refusal; over three seconds the child stays held from `admitted` for its stopped task at `todo` and generation 1, the stand-in holds that one close request alone, and it took no status write of the child |
| `e-dispatchs-echo-of-the-close-leaves-it-done` | the same as a, then Dispatch's echo of the close under the daemon's own session (`legion-daemon:<project>`) | the child out of the workflow at `done`; after the echo, and over three seconds, still `done` at the status `done` and generation 1, no re-entry and no new generation, no status write of the daemon's own, and the stand-in shows `done` |
| `d-a-merge-with-no-done-leaves-the-held-child-held` | GitHub's events of the opening and the merge of the held child's pull request, and nothing else | over three seconds the child stays held from `admitted` for its stopped task at `todo` and generation 1, and the stand-in takes no status write of it |
| `f-the-done-on-a-merged-running-child-takes-it-out-too` | GitHub's events of the opening and the merge of the running child's pull request while it implements, then Dispatch's `issue.closed` event of the child at `done`, its actor R's architect's session; then Dispatch's echo of that close | the child still `implementing` after its merge; then out of the workflow at `done`, generation 1, with its slot released, and the stand-in taking no status write of it — no earlier status is written back; after the echo, over three seconds, it still stands there |

What the proof stands in for lies outside the change:
the broker is a native `nats-server`, Dispatch is the board the whole-daemon drivers share (`liveDispatch`, in `internal/daemon/dispatch_board_test.go`), grown to answer `POST /api/v2/issues/{key}/close` and `GET /api/v2/issues/{key}/close`, Dispatch's verified close, which commits `done` itself and publishes the `issue.closed` event under the daemon's session, and to refuse one close request of an issue once (`refuseNextCloseRequest`), Envoy's listener is the package's `noticeListener`, GitHub is the harness's REST stand-in for R's pull request (`liveGitHub`, in `internal/daemon/live_issue_proof_test.go`), which answers each branch's ref and the create of an issue branch itself, the two Apps' tokens are placeholders, and no agent runs:
every claim is launched by the package's fake runtime, which provisions its own workspace so the daemon clones nothing.
R, its pull request, its slot, its design gate and its two claims, and each child's record, plan, hold, slot and claim, are seeded through the store, as every daemon test seeds its fixture.
The configuration, the store and its migrations, the HTTP API, the claim supervision, `openWorkflow`, the JetStream consumers, the admission pass and the outbox lanes, which make each close request and each status write, are the real ones.
`HELD_MERGE_CLOSE_EVIDENCE_DIR` (default a fresh directory under `TMPDIR`, kept and printed) keeps the transcript, the `nats-server`'s log, the daemon's own, which the driver writes through `LEGION_E2E_DAEMON_LOG`, and the driver's output.

The negative controls run this driver over daemon code whose rule is broken, through `go test -overlay`, and read which subtests failed, and at which assertion, from `proof.log`:

- With `close_root` queuing an ordinary status write of `done` rather than a close request, b fails at `b-one-close-request` and c at `c-refusal-made`, each because the stand-in takes no close request of its child; a, d, e and f pass.

- With a session's out-of-workflow status kept rather than taken, so the issue stays in the workflow at the status Dispatch committed, a, e and f each fail at an assertion of their own (`a-done`, `e-done` and `f-out-at-done`).

- With the close request's answer taking the child out of the workflow at `done`, rather than Dispatch's `issue.closed` event, b fails at `b-waits-for-the-event`: the child leaves while the proof reads it over its three seconds before the event; a, c, d, e and f pass, since no other scenario reads the interval between the answer and the event.
