# phase-entry-converge.sh

The proof runs the whole daemon that `legion start` boots.
It uses the caller's PostgreSQL server and starts its own `nats-server`.
The implementer's push and GitHub's synchronize arrive as GitHub envelopes.
Each role uses the daemon's HTTP routes and worker stream for registration, turns, completions and backward moves, and takes each task the daemon publishes to its role's Envoy topic by writing the message's card on its worker stream.

Run one checks three stages:

1. The implementer takes its initial task from its card, which confirms it, before completing in that task's still-open turn.
   The tester's start waits for its paced launch, with entry 1's task queued on its claim.

2. The tester starts its own turn and moves the issue back to implementing.
   The driver requires the task of that entry and generation, then waits for its start row to be consumed.

3. The driver takes the issue-lane lock before the implementer's second push and completion create testing entry 2.
   The lock prevents entry 2's start from replacing the tester's unconfirmed, undelivered task of entry 1.
   The old-head completion is attributed to that held task and refused `409 HANDOFF_STALE_ENTRY`.
   Both turns end under the lock, and both obsolete tasks must retire unsent before the driver releases it.
   Entry 2's task then reaches the same tester session and its completion is accepted.
   The driver rejects the obsolete delivery ID.

Run two deletes a start row before any lane runs it.
With no further project fact, the daemon's entry sweep publishes that entry's task to the implementer's live session.
The final check reads the issue's `phaseEntry` and `givenEntry` from `GET /legion/v1/state`.

```sh
LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  [LEGION_E2E_NATS_BIN=<nats-server>] bash scripts/e2e/phase-entry-converge.sh     # → "phase entry converge e2e: PASS in <n>s", exit 0
```

dispatch://INFRA-2800's live proof that the work of a phase entry reaches the worker that entry names (its R3, R4, R5, R6 and R9).
Runs on any Linux host with `go`, `git`, `jj` 0.38 or later (the daemon's boot refuses to start without them), `awk` and `python3` (for [`lib/loopback-dsn.py`](./lib/loopback-dsn.md#libloopback-dsnpy)) — no Docker, no cluster, no agent — so a Legion pod, CI and a devbox all run it.
`LEGION_TEST_PG_DSN` is required and names the PostgreSQL the daemon migrates and runs on;
the script starts none.
The DSN's host must be loopback: `prerequisites` refuses one that is not with exit 2, before the driver is built and before the broker starts.
The broker is the run's own: the `nats-server` `LEGION_E2E_NATS_BIN` names, or the `v2.15.4` that `packages/envoy` pins, which the script builds into a directory of its own, started with JetStream on a port the kernel picks for it (`-p -1`, read back from its log) and stopped on any exit.
The proof itself waits out one paced launch, one outbox retry backoff and one entry sweep.
The four checks below are [`lib/live-daemon-proof.sh`](./lib/live-daemon-proof.md#liblive-daemon-proofsh)'s, the run `conflict-no-takeover.sh` and `child-adoption.sh` make too.

| check | what it holds |
| :--- | :--- |
| `prerequisites` | `LEGION_TEST_PG_DSN` is set (the DSN itself is not printed), `go`, `awk` and `python3` are on PATH, the DSN names a loopback host ([`lib/loopback-dsn.sh`](./lib/loopback-dsn.md#libloopback-dsnsh)'s `require_loopback_dsn` reads it, and a host that is not `127.0.0.1`, `localhost` or `::1` ends the run with exit 2 before the driver is built), and a `nats-server` is named or built |
| `broker` | that `nats-server`, with JetStream, listening on a loopback address of the run's own and ready |
| `driver` | a test binary of `TestAPhaseEntryConvergesOnARunningDaemonLive` (`internal/daemon/phase_entry_converge_live_test.go`, `-tags e2e`) |
| `proof` | the five steps below, each printing what it drove and what it read back between its own `== <name>` and `ok <name>` |

The driver boots the whole daemon through `run`, the function `legion start` calls, over that PostgreSQL and that broker, and seeds one root implementing on an open pull request at its first head, holding its tree's slot, with its implementer's claim mid-launch, which the boot relaunches.
No `phases` row is seeded: every entry the proof reads is raised live, by the transitions its completions and its backward moves make.
Facts enter only as production's do:
the implementer's push and GitHub's synchronize of the pull request, as `notifications.github.…` envelopes on the `ENVOY_NOTIFICATIONS` stream;
the daemon's own HTTP routes for each role's registration, readiness, grants, completions and backward moves;
the daemon's worker stream for each role's turns, which the driver speaks as `legion worker-shim` does;
and each role's take of a task: the daemon publishes the task to the role's Envoy topic, the package's `noticeListener` stands in for the listener and hands it to the role's session, and the driver writes the card of that message on the worker stream, as Oh My Pi does.
The daemon is held to six wakes a minute in bursts of one (`convergeWakeRate`, `convergeWakeBurst`), so the boot's relaunch spends the burst and the next role's launch waits ten seconds, which is the wait run one's first check reads.

The implementer first takes the initial task that the workflow's ready repair publishes to its role.
The reader writes the task's card, which names the event id the listener stored the message under, and `AgentStart`.
The driver requires the same implementing delivery to be durably confirmed on a working claim before the first completion: the card's take is what confirms it and opens its turn.
The implementer keeps that task's turn open until both completions and the tester's stale completion finish.
An untaken initial task could otherwise remain pending in implementing and prevent the backward entry's task from being queued.

The tester starts a turn of its own and makes its backward move from that turn.
The test listener refuses publications to the tester and implementer until the obsolete tasks retire, giving the test deterministic pending records without relying on a turn to block delivery.
The engine takes a backward move from no role but the one running the issue's phase (`internal/workflow`'s `Engine.backward`, `BACKWARD_REFUSED`), so the move back of run one is the tester's, in `testing`, and the move back of run two is the reviewer's, in `reviewing`, each over `POST /legion/v1/phase/backward`.

Run one takes the issue-lane advisory transaction lock only after the implementing entry's start is consumed.
It holds the lock across the second implementing completion, the entry reads, the old-head completion and both turn ends.
Before the old-head completion, the driver requires `phaseEntry=2`, `givenEntry=1` and the original tester task.
That task must be unconfirmed, undelivered and in the issue's current generation and testing phase.
The claim must have `ServingGeneration=0`, so `Claim.ServingAt` attributes the completion to the held task's entry.

Open turns alone do not preserve that attribution, because `queue` can replace an unconfirmed obsolete task.
The refusal must name entries 1 and 2 and the old and current heads.
The tester's phase row must contain no verdict, handoff commit or handoff record.
The issue must remain in testing on entry 2.

The driver ends both turns while the lock remains held.
It waits for both obsolete tasks to retire and requires that neither session was handed a task.
Only then does it release the lock and accept entry 2's task on the tester's existing session.
Both lock-held scenarios retain rollback cleanup on every exit.
This checks completion attribution to a held task and the dropping of obsolete work.
The separate [`behind-entry-fence.sh`](./behind-entry-fence.md) proof retains the already-served stale-head and backward-move refusal cases.

The entry sweep's period is a Go constant with a test override the driver sets (`convergeEntrySweep`, two seconds), since the minute the shipped binary keeps (`entrySweepInterval`) would be most of the run;
nothing else of the sweep is changed.

| step | driven by | read back as |
| :--- | :--- | :--- |
| `run1-the-testers-start-waits-for-the-launch-the-pace-holds` | the implementer taking its initial task from its card, which confirms it, then completing at the first head while keeping that task's turn open, which hands testing to the tester and queues entry 1's task while the pace holds its launch | the same initial implementing delivery durably confirmed on the working claim, the tester's launch still waiting (`GET /legion/v1/state`'s `wakesWaiting`), no tester process started, its claim holding entry 1's task, and the state reading `phaseEntry` 1 and `givenEntry` 1 |
| `run1-the-testers-backward-move-queues-the-implementing-entry` | the paced launch, the tester's registration and readiness, the listener refusing task publications, and the tester's own turn's `POST /legion/v1/phase/backward` to `implementing` | entry 1's task held unpublished, and the pending implementing task matching the entry and generation raised by the move, with the correct phase and reason; the state reads matching `phaseEntry` and `givenEntry`, and the start row is consumed before the lock |
| `run1-the-held-entry-is-refused-and-dropped-unsent-before-entry-2-is-worked` | the issue-lane lock, the implementer's second push and completion, the tester's old-head completion, both turn ends under the lock, then release and entry 2's completion | `phaseEntry=2` and `givenEntry=1`, the original tester task unconfirmed and undelivered with `ServingGeneration=0`, exact `409 HANDOFF_STALE_ENTRY` naming both entries and heads, no tester verdict or handoff recorded, and the issue still in testing on entry 2; both obsolete tasks retire unsent before release; entry 2's task reaches the same session, never with the old delivery ID, the state reads 2 and 2, and its completion moves the issue to reviewing |
| `run2-a-start-row-deleted-before-any-lane-ran-it-loses-no-work` | the driver holding the advisory lock a lane takes before it claims a lifecycle row of the issue (`record.Postgres.ClaimRow`) and driving the reviewer's `POST /legion/v1/phase/backward` to `implementing` from its review task's turn, which raises the implementer's entry and writes that entry's start row; then deleting that row, letting the lock go, and nothing at all | the daemon's own entry sweep publishing that entry's task, with the reviewer's reason behind its `Reason:` label, to the implementer's live session, with no fact of the project arriving after the delete |
| `the-state-carries-the-phase-entry-and-the-entry-the-role-was-given` | one `GET /legion/v1/state` | the issue carrying `phaseEntry` and `givenEntry`, the two numbers a reader tells a role holding its work from one the daemon has still to reach by |

Run two drains the tasks the implementer's session took and no step read while the issue-lane lock is held.
The recovered task must name an `outbox:<id>` row above the deleted row and include the reviewer's reason.
These controls reject an older task that could otherwise be mistaken for the sweep's delivery.

What the proof stands in for lies outside the rule:
the broker is a native `nats-server`, GitHub is `liveGitHub` (in `internal/daemon/live_issue_proof_test.go`), a REST stand-in for the one pull request the proof drives, which answers that pull request's state, head, base and `mergeable`, the last mergeable throughout, its reviews as none and any repository with `main` as its default branch, and serves no branch rule at all, Dispatch is the board the whole-daemon drivers share (`liveDispatch`, in `internal/daemon/dispatch_board_test.go`), which holds the handoff record each completion names and takes the reason each backward move posts, Envoy's listener is the package's `noticeListener`, which stores each task the daemon publishes to a role for the session that holds it, the two Apps' tokens are placeholders, and no agent runs:
every claim is launched by the package's fake runtime, which provisions its own workspace so the daemon clones nothing, and each role the proof acts as is driven over the daemon's own worker stream and HTTP routes.
The issue, its pull request, its slot and the implementer's claim are seeded through the store, as every daemon test seeds its fixture.
The configuration, the store and its migrations, the HTTP API, the claim supervision and its worker stream, `openWorkflow`, the JetStream consumers, the outbox lanes and the entry sweep are the real ones.
`PHASE_ENTRY_CONVERGE_EVIDENCE_DIR` (default a fresh directory under `TMPDIR`, kept and printed) keeps the transcript, the `nats-server`'s log, the daemon's own, which the driver writes through `LEGION_E2E_DAEMON_LOG`, and the driver's `proof.log`.
