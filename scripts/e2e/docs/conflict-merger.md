# conflict-merger.sh

- `conflict-merger.sh`

  a pull request that conflicts with its base once every step of its task has run is the merger's to resolve (cybermonklabs/legion#4979), on the default steps, whose last step is the acceptance, driven through the whole daemon `legion start` boots, over a PostgreSQL the caller names and a `nats-server` of the run's own, with the push onto the base, the merger's push and its synchronize, CI's settlement and the merge as GitHub envelopes and each role's registration, turns, sign-off and completions over the daemon's own HTTP routes and worker stream:
  in `accepting` the daemon's two reads a minute apart record the conflict and tell the architect once, in an informational message, with no `checks-red` notice and no merge request;
  the sign-off and `retro` ask nothing either, and the move into `merging` starts the merger and asks it on its own role topic to merge the base forward, while the implementer's topic takes no merge-forward message and the architect is told once in a `checks-red` notice naming `merging` and the merger;
  once the merger's merge of `main` lands, the merger gets the landing message and approval to merge the new head, and neither the tester nor the reviewer starts again;
  a required check that settles red on the new head is told to the merger and the architect, not the implementer;
  GitHub's merge moves the issue to `verifying`, and the read of its checks after the merge closes it, since the project runs no production check and the issue has no check to wait for.
  The daemon recorded `accepting`, `retro`, `merging`, `verifying` and `done` in order.
  The issue never returned to `implementing`, and the daemon did not write `in_progress`.
  A separate case merges another task's branch. The merger is told to hold, and the tester gets a new task while the issue stays in `merging`.


```sh
LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  [LEGION_E2E_NATS_BIN=<nats-server>] bash scripts/e2e/conflict-merger.sh     # → "conflict merger e2e: PASS in <n>s", exit 0
```

The live proof that a pull request which conflicts with its base once every step of its task has run is the merger's to resolve (cybermonklabs/legion#4979), on the default steps, whose last step is the acceptance.
In `accepting` as the task's last step and in `retro` the daemon records a confirmed conflict and asks nobody;
the move into `merging` asks the merger, and the issue never goes back to the implementer for it.
Runs on any Linux host with `go`, `git`, `jj` 0.38 or later (the daemon's boot refuses to start without them), `awk` and `python3` (for [`lib/loopback-dsn.py`](./lib/loopback-dsn.md#libloopback-dsnpy)) — no Docker, no cluster, no agent — so a Legion pod, CI and a devbox all run it.
`LEGION_TEST_PG_DSN` is required and names the PostgreSQL the daemon migrates and runs on;
the script starts none.
The DSN's host must be loopback: `prerequisites` refuses one that is not with exit 2, before the driver is built and before the broker starts.
The broker is the run's own, as for [`conflict-no-takeover.sh`](./conflict-no-takeover.md#conflict-no-takeoversh).
The proof waits out the minute the daemon waits between a first conflicting read and its second (`internal/workflow`'s `conflictConfirmWait`), which no setting shortens, so a run takes more than a minute.
The four checks below are [`lib/live-daemon-proof.sh`](./lib/live-daemon-proof.md#liblive-daemon-proofsh)'s, the run `conflict-no-takeover.sh` makes too.

| check | what it holds |
| :--- | :--- |
| `prerequisites` | `LEGION_TEST_PG_DSN` is set (the DSN itself is not printed), `go`, `awk` and `python3` are on PATH, the DSN names a loopback host ([`lib/loopback-dsn.sh`](./lib/loopback-dsn.md#libloopback-dsnsh)'s `require_loopback_dsn` reads it, and a host that is not `127.0.0.1`, `localhost` or `::1` ends the run with exit 2 before the driver is built), and a `nats-server` is named or built |
| `broker` | that `nats-server`, with JetStream, listening on a loopback address of the run's own and ready |
| `driver` | a test binary of `TestAConflictPastTheReviewIsTheMergersLive` (`internal/daemon/conflict_merger_live_test.go`, `-tags e2e`) |
| `proof` | the cases below, each step printing what it drove and read back between `== <name>` and `ok <name>` |

In the forward-merge case the driver seeds one root in `accepting` on an open pull request at its approved head. Its required `ci` check passed, it holds its tree's slot, and the boot restarts its interrupted architect claim.
The daemon starts every other role itself: the implementer for `retro` and the merger for `merging`.
Facts enter only as production's do:
the push onto the base that asks the daemon to read every open pull request on it, the merger's push and its synchronize, each naming the implement App as its sender, CI's settlement and GitHub's merge as `notifications.github.…` envelopes on the `ENVOY_NOTIFICATIONS` stream;
the daemon's own HTTP routes for each role's registration, readiness and grants, the architect's sign-off and the implementer's completion of `retro`, which rates the plan;
and the daemon's worker stream for each role's turns, which the driver speaks as `legion worker-shim` does (`shimwire` frames).
A goroutine reads `GET /legion/v1/state` ten times a second over the whole run and keeps each phase the issue shows.
Those reads are samples: a phase shorter than a tenth of a second can fall between two of them, as `retro` can here, since the driver completes it at once.
So the order of the moves is read from the daemon's own `workflow: phase changed` lines, which it logs for each move of its transition table once the move commits.

| step | driven by | read back as |
| :--- | :--- | :--- |
| `a-merge-of-another-branch-holds-the-merger-and-restarts-testing` | the merger registers on a task already at its merge. GitHub reports a new two-parent head with one parent at the approved head and the other on another task's branch | the merger's role topic tells it to hold because the approval no longer stands. The tester's worker connection takes a task for the stale pass. The issue stays in `merging` at the new head |
| `step1-a-conflict-in-accepting-is-recorded-and-asks-nobody` | the architect registers, then a push onto the base makes GitHub answer `CONFLICTING` at the approved head | the daemon confirms the conflict on the second read. It sends one informational message to the architect's role topic and nothing on its connection. There is no `checks-red` notice or merge request. The issue stays in `accepting` |
| `step2-sign-off-and-retro-ask-nothing-and-merging-asks-the-merger` | the architect signs off, and the implementer completes `retro` with a plan rating. The listener knows `ses_merger` before the merger registers | there is no request in `retro`. In `merging` the daemon starts the merger, which takes its task. Only after it registers does its role topic take one merge-forward request. The architect gets one `checks-red` notice. Nothing goes to the implementer |
| `step3-the-mergers-push-lands-and-asks-no-review` | the merger pushes a merge of `main` and GitHub reports the new head as mergeable | the merger's role topic gets the landing message and approval to merge the new head. The record shows the merge forward landed. Nothing reaches the merger's connection. Neither the tester nor the reviewer starts. The issue stays in `merging` |
| `step4-a-red-check-in-merging-reaches-the-merger-and-not-the-implementer` | CI reports `ci` failed at the new head while the implementer's claim is idle | the merger's and architect's role topics get the settled checks. No other topic takes a message. The daemon logs no role message to the implementer. The issue stays in `merging` |
| `step5-githubs-merge-moves-the-issue-to-verifying-and-its-checks-close-it-which-never-entered-implementing` | GitHub reports the pull request merged at the new head | the daemon logs the moves from `accepting` to `retro`, `merging`, `verifying` and `done` in that order. State samples start at `accepting` and end at `done` and never show `implementing`. Dispatch receives no `in_progress` status, and neither the implementer nor the reviewer gets a merge-forward message |

Both pushes have two-parent compare responses for the old head and for `main` against the new head.
Only the forward merge's other parent is on `main`. This lets the two cases distinguish approval that always carries from approval that always resets.

What the proof stands in for lies outside the change:
the broker is a native `nats-server`, GitHub is a REST stand-in for the pull request (its `mergeable` as the driver sets it, the base branch's ruleset requiring `ci` and the branch otherwise unprotected, its reviews and the repository a launch reads, with a GraphQL root that knows no pull request), Dispatch is the board the whole-daemon drivers share (`liveDispatch`, in `internal/daemon/dispatch_board_test.go`), which keeps every status the daemon writes, Envoy's listener is the package's `noticeListener`, which, as the real listener does, names the session a role registered as the holder it stored a message for and refuses a publish to a role no session holds (`refuseUnheldRoles`), the two Apps' tokens are placeholders, and no agent runs:
every claim is launched by the package's fake runtime, which provisions its own workspace so the daemon clones nothing, and each role the proof acts as is driven over the daemon's own worker stream and HTTP routes.
Each case seeds the issue, its approved pull request, its slot, its released reviewer, and the interrupted claim the daemon restarts.
The configuration, the store and its migrations, the HTTP API, the claim supervision and its worker stream, `openWorkflow`, the JetStream consumers, the merge-state reads, the outbox lanes and the prompt bundle are the real ones.
The driver keeps the daemon's log in memory as the daemon writes it, and reads the daemon's decisions from the lines it logs for them.
The store is read for what no route shows: the pull request's record of the conflict and of the merge forward.
`CONFLICT_MERGER_EVIDENCE_DIR` (default a fresh directory under `TMPDIR`, kept and printed) keeps the transcript, the `nats-server`'s log and the daemon's own, which the driver writes through `LEGION_E2E_DAEMON_LOG`.
