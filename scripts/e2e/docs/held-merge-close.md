# held-merge-close.sh

- `held-merge-close.sh`

  the owning architect's done on a merged child held with its task stopped stands that child in `verifying` at its merge, and nothing else changes, driven through the whole daemon `legion start` boots, over a PostgreSQL the caller names and a `nats-server` of the run's own, with each child's moves as Dispatch envelopes, the opening and the merge of its pull request as GitHub envelopes, and the architect's registration and readiness over the daemon's own HTTP routes:
  a child held from `admitted` for its stopped task (`holdReason: task-stopped`), whose own pull request merged in its generation, stands in `verifying` in the move its architect's done makes, and its checks then close it or keep it waiting;
  Dispatch's echoes of the daemon's status writes leave it there, and so does a status write Dispatch refuses once, `409 ISSUE_CHANGED`;
  a merge alone moves no such child, and the done on a merged child that is not held with its task stopped is set back as before.
  No GitHub, no cluster, no agent

```sh
LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  [LEGION_E2E_NATS_BIN=<nats-server>] bash scripts/e2e/held-merge-close.sh     # → "held merge close e2e: PASS in <n>s", exit 0
```

The proof holds two claims of the change.
Scenarios a, b, c, e and g hold the move: a child held with its task stopped whose own pull request merged, on which its owning architect writes done, stands in `verifying` at its generation, its checks close it or keep it waiting, and Dispatch's echoes of the daemon's status writes, a refused write among them, leave it there.
Scenarios d and f hold that nothing else changes: a merge with no done moves such a child nowhere, and the done on a merged child whose task runs is set back to the child's earlier status.
Runs on any Linux host with `go`, `awk` and `python3` (for [`lib/loopback-dsn.py`](./lib/loopback-dsn.md#libloopback-dsnpy)) — no Docker, no cluster, no agent, no GitHub — so a Legion pod, CI and a devbox all run it.
`LEGION_TEST_PG_DSN` is required and names the PostgreSQL the daemon migrates and runs on;
the script starts none.
The DSN's host must be loopback: `prerequisites` refuses one that is not with exit 2, before the driver is built and before the broker starts.
The broker is the run's own, as for [`parent-waits.sh`](./parent-waits.md#parent-waitssh).
The four checks below are [`lib/live-daemon-proof.sh`](./lib/live-daemon-proof.md#liblive-daemon-proofsh)'s, the run `parent-waits.sh` makes too.

| check | what it holds |
| :--- | :--- |
| `prerequisites` | `LEGION_TEST_PG_DSN` is set (the DSN itself is not printed), `go`, `awk` and `python3` are on PATH, the DSN names a loopback host ([`lib/loopback-dsn.sh`](./lib/loopback-dsn.md#libloopback-dsnsh)'s `require_loopback_dsn` reads it, and a host that is not `127.0.0.1`, `localhost` or `::1` ends the run with exit 2 before the driver is built), and a `nats-server` is named or installed |
| `broker` | that `nats-server`, with JetStream, listening on a loopback address of the run's own and ready |
| `driver` | a test binary of `TestHeldMergeCloseLive` (`internal/daemon/held_merge_close_live_test.go`, `-tags e2e`) |
| `proof` | the seven scenarios below, each a subtest of its own on a child of its own, printing what it drove and what it read back between its own `== <subtest>` and `ok <subtest>`, or `FAIL <subtest> at <assertion>`, after which the next scenario still runs |

The driver boots the whole daemon through `run`, the function `legion start` calls, over that PostgreSQL and that broker, and seeds one root R implementing on an open pull request with base `main`, holding its tree's slot, its plan given and its spec approved, its implementer's claim and its architect's claim mid-launch, both of which the boot relaunches.
R's architect registers on its relaunch and reports ready as the session that writes each done, and the driver waits for the daemon's boot fact, until which a merge's move waits for the boot's read of the running issues' links.
Seven children of R are recorded, one for each scenario, each handed to Legion at generation 1 with a plan of one task, `a`, whose steps are the implementer's and the reviewer's, on the child's own issue branch:
the six held ones stand held from `admitted` for their stopped task at the status `todo`, holding no slot, task `a` stopped before its first step;
f's child stands `implementing` at `in_progress` with a slot of its own, task `a` running at its implementer's step and its implementer's claim mid-launch.
No child has a pull request at the boot: each one's opens and merges as GitHub's envelopes say, the merge carrying its merge commit and GitHub's `merged_at`.
The project's `production_check` is off, so a merged child's close waits for the checks of its Verification document alone, as the workflow's own tests of these scenarios set it.
The Dispatch stand-in answers the results read of a's, b's, c's, e's and g's child with one `after_merge` check of the child's Verification document, compared with `main` at the child's merge commit, which has a pass for b and no result for the others, and answers that document's approval, its reviews and its version text as the close's read asks them.
Dispatch echoes none of the daemon's writes on the stand-in, so after each architect's done the driver feeds Dispatch's echo of each status write the stand-in took for the child, once the daemon's outbox holds no status row of it, in the order the stand-in took them, under the daemon's own session (`legion-daemon:<project>`), each the next event of the child's own sequence; a write an echo makes is echoed in turn.
Facts enter only as production's do:
each done and each echo as a `notifications.dispatch.issue.…` envelope on the `ENVOY_NOTIFICATIONS` stream, and the opening and the merge of each child's pull request as `notifications.github.….pr.<n>` envelopes on the same stream;
and the daemon's own HTTP routes for the architect's registration and readiness.
Each scenario reads `GET /legion/v1/state` and what the daemon wrote to the Dispatch stand-in, and the store for the `processed_events` row of each event it waits on and for the outbox's status rows of its child, which no route shows.
Every wait of a scenario is bounded, so a scenario that fails fails alone.

| subtest | driven by | read back as |
| :--- | :--- | :--- |
| `a-the-done-stands-the-held-merged-child-in-verifying` | GitHub's events of the opening and the merge of the held child's pull request, then Dispatch's `issue.closed` event of the child at done, its actor R's architect's session; then Dispatch's echoes | the pull request recorded open, then merged, and the child still held from `admitted` for its stopped task at `todo`; in the move the done made, the child in `verifying` at status `testing` and generation 1 with its stored wait (`closeWait`) waiting since the merge |
| `b-a-child-whose-check-passes-closes-on-its-checks` | the same, on the child whose one check has a pass; then Dispatch's echoes | the child in `verifying`, or already `done`; its checks close it: `done` at the status `done`, the stand-in's last status write of it the daemon's `done`; after the echoes, and over three seconds, still `done` at the status `done` and generation 1 |
| `c-a-check-with-no-pass-keeps-it-in-verifying-and-close-wait-md-names-it` | the same, on the child whose one check has no result; then Dispatch's echoes | the child in `verifying`; the newest `close-wait.md` the daemon uploaded names the check; over three seconds the child stays in `verifying` at `testing` and generation 1 with no `done` written |
| `e-the-echoes-of-the-daemons-status-writes-leave-it-in-verifying` | the same, on the child whose one check has no result, then Dispatch's echo of each status write the daemon posted for it | the child in `verifying`; at least one status written; after the echoes, and over three seconds, in `verifying` at `testing` and generation 1, no re-entry and no new generation, and the stand-in shows `testing` |
| `g-a-refused-first-status-write-still-leaves-dispatch-at-testing` | the stand-in armed to refuse the child's next status write once, `409` with Dispatch's `ISSUE_CHANGED` body, moving and recording nothing of it, as Dispatch refuses a write where an event that changes no status (the `close-wait.md` upload the move queues, or a comment) lands between the outbox's read of the issue and its write; then the same as c, and Dispatch's echoes of the writes the stand-in took | the child in `verifying`; the stand-in made the refusal; after the daemon's retry and the echoes the stand-in shows the child at `testing`, not `done`, and the child stands in `verifying` at generation 1 |
| `d-a-merge-with-no-done-leaves-the-held-child-held` | GitHub's events of the opening and the merge of the held child's pull request, and nothing else | over three seconds the child stays held from `admitted` for its stopped task at `todo` and generation 1, and the stand-in takes no status write of it |
| `f-the-done-on-a-merged-running-child-is-set-back` | GitHub's events of the opening and the merge of the running child's pull request while it implements, then Dispatch's `issue.closed` event of the child at done, its actor R's architect's session; then Dispatch's echoes | the child still `implementing` after its merge; the first status write the stand-in takes of it after the done is `in_progress`, its earlier status; it stays `implementing` at generation 1, and after the echoes, over three seconds, it still does, never in `verifying` |

What the proof stands in for lies outside the change:
the broker is a native `nats-server`, Dispatch is the board the whole-daemon drivers share (`liveDispatch`, in `internal/daemon/dispatch_board_test.go`), grown to answer an issue's checks a test gives it (`verify`), to keep each `close-wait.md` the daemon uploads (`closeWaitsOf`) and to refuse one status write of an issue once (`refuseNextStatusWrite`), Envoy's listener is the package's `noticeListener`, GitHub is the harness's REST stand-in for R's pull request (`liveGitHub`, in `internal/daemon/live_issue_proof_test.go`), which answers each branch's ref and the create of an issue branch itself, the two Apps' tokens are placeholders, and no agent runs:
every claim is launched by the package's fake runtime, which provisions its own workspace so the daemon clones nothing.
R, its pull request, its slot, its plan, the approval of its spec and its two claims, and each child's record, plan, hold, slot and claim, are seeded through the store, as every daemon test seeds its fixture.
The configuration, the store and its migrations, the HTTP API, the claim supervision, `openWorkflow`, the JetStream consumers, the admission pass and the outbox lanes, which make each status write, each read of a child's checks and each upload of its `close-wait.md`, are the real ones.
`HELD_MERGE_CLOSE_EVIDENCE_DIR` (default a fresh directory under `TMPDIR`, kept and printed) keeps the transcript, the `nats-server`'s log, the daemon's own, which the driver writes through `LEGION_E2E_DAEMON_LOG`, and the driver's output.

The negative controls run this script, with the same driver, at a pushed scratch commit whose daemon files other than tests are another commit's, and read which subtests failed, and at which assertion, from `proof.log`:

- At the merge base's daemon code, which sets the done back over a child its merge moved nowhere, a, b, c, e and g each fail at an assertion of their own (`a-verifying`, `b-moved`, `c-verifying`, `e-verifying` and `g-verifying`), and d and f pass.

- At the daemon code whose set-back of the done is queued at the held child's `todo` ahead of the move into `verifying`, e fails at `e-verifying-after-the-echoes`: Dispatch's echo of that `todo` runs the child again at a new generation.

- At the daemon code whose status write, refused `ISSUE_CHANGED` and read again at the done it observed, finishes without writing, g fails at `g-dispatch-shows-testing`: the stand-in is left at `done`.

- With a plant that lets the owning architect's done stand on a merged child that is not held with its task stopped, f fails at `f-set-back`.
