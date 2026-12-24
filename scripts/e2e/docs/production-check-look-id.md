# production-check-look-id.sh

- `production-check-look-id.sh`

  a production check's look report gives the look's secret id, which only that look's own task carries, and the daemon takes the look a report is of from that id and never from the turn the report came in (dispatch://INFRA-3518), driven through the whole daemon `legion start` boots, over a PostgreSQL the caller names and a `nats-server` of the run's own, each checking role's agent a raw shim of the driver's own on the daemon's worker stream:
  a report made in the late turn of a look's task is recorded against that look, and the daemon stops sending that task;
  a testing turn that starts while the first look's task is in flight is no report of that look, whatever it names;
  a report of a look its bound ended is taken until the next look starts, and one of a look the next look replaced is refused `409 CHECK_LOOK_NOT_OPEN`;
  a look's task ends with its look however the look ends, and a todo on an issue whose work merged starts its next change, which closes the open check as not run (D17 and D6 of the done-by-checks plan), so a report of that check's look is refused `409 CHECK_NOT_OPEN`;
  the boot on a store the release before left gives a new look id and a new task to each open look that `workflow.Engine.RepairOpenChecks` names, among them a look of a root out of the workflow whose look id the way back kept ("Rolling back the release whose look report gives its look id" in `docs/rollbacks/20261127171352_production_check_look_id.md`) and whose tester holds that id in a delivery that holds none, while a root that runs again keeps its look's id, and no text that release left reaches a connection;
  and no look id is in a route a role reads or in the daemon's log.
  `--base-commit <rev>` makes the same run over a `git archive` of that commit, which is the negative control: each step but `id hidden` fails there, at the assertion its check's negative control names.
  Needs `go`, `git`, `jj` 0.38 or later, `awk`, `tar` and `python3`; no cluster, agent, Bun or tmux.

```sh
LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  [LEGION_E2E_NATS_BIN=<nats-server>] bash scripts/e2e/production-check-look-id.sh     # → "production check look id e2e: PASS in <n>s", exit 0
LEGION_TEST_PG_DSN=… \
  bash scripts/e2e/production-check-look-id.sh --base-commit <rev>     # → "production check look id negative control: PASS in <n>s", exit 0
```

dispatch://INFRA-3518's live proof that the report of a production check's look gives the look's secret id, which only that look's own task carries, and that the daemon takes the look a report is of from that id, never from the turn the report came in.
It runs on any Linux host with `go`, `git`, `jj` 0.38 or later (the daemon's boot refuses to start without them), `awk`, `tar` and `python3` (for [`lib/loopback-dsn.py`](./lib/loopback-dsn.md#libloopback-dsnpy)) — no Docker, no cluster, no kube context, no bun, no agent and no tmux — so a Legion pod, CI and a devbox all run it.
`LEGION_TEST_PG_DSN` is required and names the PostgreSQL the daemon migrates and runs on;
the script starts none.
The DSN's host must be loopback: `prerequisites` refuses one that is not with exit 2, before the driver is built and before the broker starts.
The broker is the run's own: the `nats-server` `LEGION_E2E_NATS_BIN` names, or the `v2.15.4` that `packages/envoy` pins, which the script builds into a directory of its own, started with JetStream on a port the kernel picks for it (`-p -1`, read back from its log) and stopped on any exit.
The four checks below are [`lib/live-daemon-proof.sh`](./lib/live-daemon-proof.md#liblive-daemon-proofsh)'s.

| check | what it holds |
| :--- | :--- |
| `prerequisites` | what [`conflict-no-takeover.sh`](./conflict-no-takeover.md#conflict-no-takeoversh)'s holds, in the same words and with the same refusals |
| `broker` | that `nats-server`, with JetStream, listening on a loopback address of the run's own and ready |
| `driver` | a test binary of `TestProductionCheckLookIDLive` (`internal/daemon/production_check_look_id_live_test.go`, `-tags e2e`) |
| `proof` | the six steps below, each printing what it drove and what it read back between its own `== <name>` and `ok <name>`, or `FAIL <name> at <assertion>`; a step of parts prints each part between `-- <part>: <what>` and `ok <part>` or `FAIL <part> at <assertion>`, where `<part>` is `part <n>` or, for the one part no check numbers, `fresh session`, and fails naming each part that failed |

The driver boots the whole daemon through `run`, the function `legion start` calls, afresh for each part and each other step that drives a check.
The independent cases run concurrently, each on its own PostgreSQL database and a real loopback NATS JetStream server of its own.
The archived-base control uses the shell's broker, runs in order and retains the step and part markers that the script checks.
Each fixture is a tree of a project of its own: a root in `accepting` and its child under `production_check: tester`, or, where a part checks a root, that root alone.
The checked issue reaches testing as production's does, and closes merged as `internal/api/handoff_check_route_test.go`'s fixture closes it:
GitHub's merge of its pull request arrives while it is in testing, and a person then moves it to `done` on Dispatch, which opens the check and starts its first look on the tester's claim.
Facts enter only as production's do: GitHub's and Dispatch's envelopes on the `ENVOY_NOTIFICATIONS` stream;
the daemon's own HTTP routes for each role's registration, readiness, grants and reports, the operator's suspension and resume and the controller's fresh session;
and the daemon's worker stream.
Each report is the raw JSON body the plugin's `handoff_complete` sends (`checkOpenedAt`, `lookId`, `verdict`, `summary`, `wakeAt`), and the look id it gives is read from the look's task as it reached the role's connection.
The checking role's agent is a raw shim of the driver's own: it answers the protocol negotiation and the state probe as the real shim and Oh My Pi do, answers busy (`session_busy`) a prompt that arrives in a turn, and hands every other prompt to the step, which answers it late, busy or not at all.
A look's bound and a look's wake are brought forward by SQL on `outbox.next_at`, and a store an older daemon would have left is written by SQL while no daemon runs.

| step | what it holds |
| :--- | :--- |
| `late turn` | c-late-turn: a report the checking role makes in the turn of the open look's task is recorded against that look, also when the turn match fails, and the daemon then stops sending that task and clears the claim's prompt counts: a look-2 send that runs out of its deadline after the prompt reached the agent (part 1), the same with the daemon restarted between that prompt and its turn (part 2), an implementer's check seeded as one opened before the rule that the tester checks production (part 3), and, on the wall clock, an acknowledged prompt whose turn starts while its next send is in flight (part 4) |
| `testing turn behind the close` | c-no-id: a tester's testing turn that starts while the first look's task is in flight sends a pass with no look id, with a look id it made up and with no `check_opened_at`; each is refused and records nothing, and the look's own task reaches the connection after that turn and its report is taken |
| `ended look` | c-ended-look: a report of a look its bound ended is taken until the next look starts, and one of a look the next look replaced is refused `409 CHECK_LOOK_NOT_OPEN`, while the same report with the next look's id is taken |
| `task ends with its look` | c-task-ends: the task of a look the turn match fails for ends with its look — by its report, its bound, an operator's hold the next look's start meets, a claim failed once its prompt failures ran out, or the next change a todo on a merged child starts, whose next merge opens a check of its own (parts 1 to 5) — and the next look's task takes its place, also behind an acknowledged prompt whose turn starts late (part 6); a todo on a merged root inside its linger (part 7) and on a merged child under its live tree (part 8) starts the issue's next change, which closes the open check not_run (D17 and D6 of the done-by-checks plan), so the look's report from the session of its turn, after that turn, is refused `409 CHECK_NOT_OPEN` and records nothing; the change's next merge (part 9) and a move to backlog (part 10, a child and then a root) leave that check as the change closed it, the move queuing the issue close and suspension rows a twin with no check queues; and the ready after a fresh session sends nothing of a look that ended |
| `upgrade` | c-upgrade: each part writes into the store, with the daemon stopped, what a daemon of the release before leaves there, its tester's claim registered on that release's plugin contract, and boots the daemon on it, whose stale-plugin lane relaunches the tester (or the operator's resume launches it, or the look's new start resumes it) and whose agent registers on this change's contract; the boot gives a look id and a new task to the open look of each part listed next, none of which has a look id of its own (`workflow.Engine.RepairOpenChecks` says which looks get one), keeping its number and the check open — an open look (part 1), the last look, whose pass closes the check (part 2), a look whose tester the operator holds and resumes after the boot, the boot's start row waiting on that hold (part 3), an id made for the previous look, which the release before's wake leaves in place when it starts the next look after a rollback (part 4), a look beside a start row of it that release queued, which waits on `a delivery is already pending` and finishes without acting whether it runs after the boot's row or before it (part 6), an id made for the check a later merge replaced (part 7) and a task written with no `check_opened_at` (part 8) — and a look that ended at the operator's hold is left to its next look (part 5); no text that release left reaches a connection, the look's new task does, and a report with its look id is taken, while one with the stale id of parts 4 and 7 is refused `409 CHECK_LOOK_NOT_OPEN`; and parts 9 and 10 run on a root whose look id the way back kept ("Rolling back the release whose look report gives its look id" in `docs/rollbacks/20261127171352_production_check_look_id.md`): with the root out of the workflow and its tester holding this change's task of the look in a delivery that holds no look id, the boot gives the look a new id and a new task, and a report with the kept id is refused `409 CHECK_LOOK_NOT_OPEN` and records nothing (part 9), and a root that still runs again when the way back runs — the state 8a83649a leaves once a person's todo re-admits it, which the part writes before the way back — keeps the id through the boot, which sends no task of the look, and the tester's report with that id is taken and recorded (part 10) |
| `id hidden` | c-id-hidden, the last step: no look id the run saw is in any body of `GET /legion/v1/state`, of the record route `read_record` calls or of an answer to a report, each read before a look's task is sent, after a busy answer to it, after its report and after the next look starts, nor in the daemon's whole log of the run; the same search over the task texts that reached the connections finds each id; and at least one body read carries `check.openedAt`, and the log holds the line `workflow: production check opened`, which every run writes |

`--base-commit <rev>` takes the tree of that commit with `git archive` into a directory of the run's own under `TMPDIR`, lays this checkout's driver file over it, and makes the same four checks there in a subshell whose root is that tree, with `PRODUCTION_CHECK_LOOK_ID_BASE=1`, so the daemon the driver builds is the base's.
The driver names no Go symbol the base lacks: it reads the routes as raw JSON and each column the change adds by SQL, and under that variable it sends no `lookId`, which the base daemon's strict decoder refuses, reads no look id, reads and writes no column the change adds, and runs only the parts each check's negative control names.
That run must fail, and the script's `negative-control` check reads its `proof.log` for each step failing at the assertion its check's negative control names, with the refusal that control names:
`late turn` at part 1's `report` (`409 HANDOFF_ALREADY_RECORDED`) and part 3's (`409 CHECK_LOOK_NOT_SERVED`), `testing turn behind the close` at `no-id-refusal` and `ended look` at part 1's `report` (each `409 CHECK_LOOK_NOT_SERVED`), `task ends with its look` at the `next-look` of parts 2, 3 and 4, and `upgrade` at the `seeded-text` of parts 1, 2, 3, 5 and 8 and of each half of part 6, where the text the release before left reaches the tester's connection once its claim is ready.
Parts 7 to 10 of `task ends with its look` hold D17 and D6, which came after the base, and do not run there.
It prints what part 4 of `late turn` and what `id hidden`, which has nothing to search at the base, did there as they came.
An empty `<rev>` is refused with exit 2; the DSN is read with the same loopback guard before the tree is taken, and a refusal of the base run (exit 2) is the script's own exit 2; and a `proof.log` an earlier run left in the evidence directory is removed before the base run, so only that run's steps are read.

What the proof stands in for lies outside the rule:
The broker for each case is a dedicated instance of the pinned NATS server running in the test process.
GitHub is the REST stand-in the whole-daemon drivers share (`liveGitHub`, in `internal/daemon/live_issue_proof_test.go`), Dispatch is their board (`liveDispatch`), Envoy's listener is the package's `noticeListener`, the two Apps' tokens are placeholders, and no agent runs.
every claim is launched by the package's fake runtime, whose sweep of the claims' processes the driver makes itself, and each role the proof acts as is driven over the daemon's own worker stream and HTTP routes.
The configuration, the store and its migrations, the HTTP API, the claim supervision with its worker stream and its timers, `openWorkflow`, the boot's repair of the open checks, the JetStream consumers and the outbox lanes are the real ones.
The worker runs inside the driver, so each send has a one-second deadline.
The driver waits for the outbox before asserting that a move wrote no Dispatch status, and separately watches the worker stream in the cases that check for unwanted sends.
`PRODUCTION_CHECK_LOOK_ID_EVIDENCE_DIR` (default a fresh directory under `TMPDIR`, or `/tmp` when it is unset, kept and printed) keeps the transcript, the shell's NATS log, each case's daemon log (`daemon-look-*.log`), the combined daemon log (`LEGION_E2E_DAEMON_LOG`), and the driver's output.
With `--base-commit`, it also keeps the base run's and the negative control's own transcript.
the run's work directory, the driver binary among it, is under `TMPDIR` too.
