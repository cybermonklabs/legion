# Task-end live exercise

`task-end-live.sh` checks that the architect of a root is told each end of a task once: a `task-finished` notice for each task that ends done, is cancelled by a later plan version, or is stopped by a person.
The scratch target drives one root with three tasks, and the deployed target adds a tester `a` that attests `w` (see [Deployed target](#deployed-target)):

- `w` ends done.

- `r` waits for `s`, and a later plan version removes it with a reason.

- `s` runs, a person stops it by closing its release (`POST /api/v2/issues/{key}/tasks/{task}/release/close` with the attempt and its team run), and a later plan version removes it with a reason.

The root then closes.
It runs on two targets: `scratch`, a copy of the stack built from this checkout, and `deployed`, a running stack taken by its endpoints.

## How a notice reaches the architect

The daemon reads each end from Dispatch's task workflow (`packages/daemon/internal/daemon/task_finished.go`) and queues one outbox notice of kind `task-finished` (`packages/daemon/internal/record/outbox_notice_task_finished.go`).
The outbox publishes it to the architect's role topic, `notifications.role.<architect claim token>` (`packages/daemon/internal/daemon/outbox.go`, `deliverNotice`, the `topic` line and the `isTaskEnd` branch).
The Envoy listener forwards a role message to the role's holder alone (`packages/envoy/cmd/listener/delivery.go`, `roleTopicDelivery`).
The stream never stores a role topic (`packages/envoy/internal/bus/stream.go`, `RoleLane`), and the listener refuses a follow of one by any other session as a private lane (`packages/envoy/listenerwire/native/follow.go`, `FollowRefusal`).
So no other session can read a delivered notice without taking the architect's place.

What a reader can see is the daemon's record of the delivery.
When the listener answers the publish, `sendPublication` calls `recordRoleNotice` (`packages/daemon/internal/daemon/outbox.go`), which queues a worker-lane event of kind `notice` with the notice kind, the issue, the recipient role and the session that took it (`packages/daemon/internal/daemon/worker_events.go`, `describeRoleNotice`).
ClickHouse keeps the worker lane (`packages/envoy/internal/bus/clickhouse_durable.go`, `clickHouseFilters`) in `events.legion_worker_events`, which `legion_reader` reads through `events.legion_worker_events_public` (`packages/envoy/internal/dispatch/telemetry/REFERENCE.md`).
That event carries the SHA-256 of the notice's text, not the text, so it does not name the task or the outcome.
The deployed target names them by the window: it drives one end at a time and waits for its delivery before the next step.

## Scratch target

The scratch target runs `TestTaskEndLive` (build tag `e2e`) in `packages/daemon/internal/daemon`.
It uses the daemon tests' scratch PostgreSQL (`LEGION_TEST_PG_DSN`), NATS (`LEGION_TEST_NATS_URL`), a real Dispatch and the daemon.
The test plays the architect's plan writes and the workers, and a person for the stop and the verification result.
Its sidecar reads each notice that the listener accepted on the architect's role topic, the listener boundary of the daemon tests, and nothing the daemon wrote but did not deliver.
The test skips without `TASK_END_MODE`, which the script sets, and a skip is not a pass.

```sh
bash scripts/e2e/task-end-live.sh
bash scripts/e2e/task-end-live.sh --control wrong-topic
bash scripts/e2e/task-end-live.sh --control no-stop
```

`TASK_END_TEST_BINARY` names a test binary built with `go test -tags e2e -c ./internal/daemon` from `packages/daemon`, so the build and the runs can be apart.

## Deployed target

The deployed target creates a root issue in the project, with an approved spec, an approved `verification.md` and `plan.md`, and moves it to `todo` with the `legion` label.
Run it only on a project whose controller has agreed to a new root: a reserved test project refuses new work.
`plan.md` holds four tasks:

- `w`, the one work task: it writes one file to the issue branch and does not merge.

- `a`, a tester that needs and attests `w`, and ends done.

- `s`, a task of a role that holds no work (`TASK_END_STOP_ROLE`), which needs `a` and waits to be stopped.

- `r`, a tester that needs `s` and attests `w`, so it never runs.

A project allows one work task that does not merge, and each work task needs a task that attests it.
The real architect registers the plan, and real workers run `w`, `a` and `s`.
The script asks the architect for each removal in a comment on the root that gives the exact cancellation reason, and checks the reason on Dispatch's slot.
It sets nothing on the project.

The credential must hold Dispatch's approve scope, for the approvals of the spec and `verification.md`; without it Dispatch answers `OAUTH_SCOPE_REQUIRED`.
With `TASK_END_DISPATCH_VIA=cli` the script reads the scopes from `dispatch whoami` and stops before it creates anything when approve is missing.
The stop of `s` is a release close, which Dispatch takes only from a signed-in person or the project's daemon (`gateTaskCustodyWriter`, `packages/envoy/internal/dispatch/api/core/route_callers.go`).
A refused close prints `STOP REFUSED` with Dispatch's answer, and the `stopped` line reads `MISSING`.

| Setting | Meaning |
| --- | --- |
| `TASK_END_DISPATCH_VIA` | `cli` sends each Dispatch call through `dispatch api` (and each comment through `dispatch comment`) under the credential of the session that runs the script; unset, the script uses `TASK_END_DISPATCH_URL` and `TASK_END_DISPATCH_TOKEN_FILE`. |
| `TASK_END_DISPATCH_CWD` | With `TASK_END_DISPATCH_VIA=cli`, the directory to run `dispatch` from. |
| `TASK_END_DISPATCH_URL` | Dispatch's base URL. |
| `TASK_END_DISPATCH_TOKEN_FILE` | A file holding a person's Dispatch bearer token with the approve scope; the person must be a full member of the project. The token goes to `curl` on stdin only. |
| `TASK_END_PROJECT` | The project key. |
| `TASK_END_REPO` | The project's repository, `org/name`. |
| `TASK_END_STOP_ROLE` | The role of `s`, a role of the project that holds no work, `ci-reader` unless set. |
| `TASK_END_CLICKHOUSE_URL` | ClickHouse's HTTP interface, or the transcript store's SQL URL. |
| `TASK_END_CLICKHOUSE_TOKEN_FILE` | A file holding a bearer token for that URL, such as the transcript store's; it replaces the user and password. |
| `TASK_END_CLICKHOUSE_USER`, `TASK_END_CLICKHOUSE_PASSWORD_FILE` | A login that reads the worker lane: `legion_reader` for a project marked public, otherwise `legion_dispatch_reader` or a login with the same reads. |
| `TASK_END_CLICKHOUSE_TABLE` | The table to read, `events.legion_worker_events_public` unless set; set `events.legion_worker_events` for a private project. |
| `TASK_END_WINDOW` | Seconds to wait for each step of the real agents, 3600 unless set. |
| `TASK_END_NOTICE_WINDOW` | Seconds to wait for each delivery on the worker lane, 900 unless set. |
| `TASK_END_SETTLE` | Seconds to wait after the root closes, for a late or repeated notice, 120 unless set. |

```sh
bash scripts/e2e/task-end-live.sh --target deployed
bash scripts/e2e/task-end-live.sh --target deployed --control wrong-topic
bash scripts/e2e/task-end-live.sh --target deployed --control no-stop
```

## Expected observation

The script prints one table and checks each line.

| Step | Task | Outcome | Notices |
| --- | --- | --- | --- |
| `plan cancels defaults` (deployed) | the project's default tasks | `cancelled` | one for each default task that the first plan version cancels with a reason |
| `w passes` | `w` | `done` | 1 |
| `a passes` (deployed) | `a` | `done` | 1 |
| `plan removes r` | `r` | `cancelled`, with the reason of its plan version | 1 |
| `person stops s` | `s` | `stopped` | 1 |
| `plan removes s` | `s` | `cancelled`, with the reason of its plan version | 1 |
| `root closes` | | `closed` | |

A line with no notice reads `MISSING`, with two `REPEATED`, and a cancellation whose reason is not the plan version's reads `REASON`.
A notice that matches no end reads `UNEXPECTED`, and a second `stopped` notice for `s` reads `REPEATED`.
On the scratch target a notice that came after its window reads `LATE`.
The root must be closed after the removal of `s`, or the line reads `OPEN`.
The scratch target names the task and the outcome from each delivered notice.
The deployed target counts the deliveries in the window of each end, and reads the reason from Dispatch's slot.
A window is bounded by the worker lane's own delivery times: it holds the deliveries after the last one the lane held when the window opened, up to the last one it held when the next window opened.
So neither clock skew between this machine and the daemon nor a delivery in the same second as the next window's opening moves a notice to another end.
On the deployed target a second section, `GOAL CHECK`, lists each `goal-check` notice delivered to the architect during the run and the end of the architect's next turn (the worker lane's `prompt_result` of the architect).
It is a record, not a check: the project's interval decides whether a goal check falls in the run.

## Controls

Each control must fail at its `MISSING` line.

- `--control wrong-topic` reads a lane that gets no task end: on the scratch target the root implementer's role topic, on the deployed target the worker lane of the implementer role.
  Every line reads `MISSING`, the first `MISSING: w done w passes`.

- `--control no-stop` drives the fixture without the person's stop, so the end `s stopped` never happens.
  The check must fail at `MISSING: s stopped person stops s` within its window, not pass on the absence.

## Exit status

`0` for a passing default run.
`1` for a failing default run, and for a control that failed at its line, which it must.
`2` for a setup error, a skip, or a control the check did not catch.
`3` for a default run whose read enumerated no notice of the root at all: it prints `UNKNOWN` and proves nothing.

`TASK_END_EVIDENCE_DIR` names a parent directory for a fresh evidence directory per run; without it the script makes one under `TMPDIR`.
It holds `proof.log` and `summary.log`, and on the deployed target the worker-lane rows (`deliveries.tsv`, `goal-check.tsv`) and Dispatch's last workflow read (`workflow.json`).
