# provider-error-retry.sh

The proof shows that the daemon retries tasks after transient provider errors and that an operator can retry a worker after a terminal provider error without an issue hold.

## Run the proof

```sh
LEGION_OMP_PATH=/opt/omp/bin/omp \
  LEGION_TEST_PG_DSN='postgres://test@127.0.0.1:5432/legion_test?sslmode=disable' \
  bash scripts/e2e/provider-error-retry.sh
```

Run from a Linux checkout with `bash`, `go`, `git`, `jj` 0.38 or later, `awk`, `tar`, `python3`, libpq and `bun`.
Run `bun install` at the checkout root before running the proof.
`LEGION_OMP_PATH` names the absolute path to the executable Oh My Pi binary, and the driver prints its version.
`LEGION_TEST_PG_DSN` names the caller's PostgreSQL server, which the daemon migrates and uses.
Set `LEGION_E2E_NATS_BIN` to use an existing `nats-server` executable instead of building the pinned one.
The run needs no Docker, Kubernetes context or tmux.

[`lib/live-daemon-proof.sh`](./lib/live-daemon-proof.md#liblive-daemon-proofsh) runs four checks.

| check | what it holds |
| :--- | :--- |
| `prerequisites` | `LEGION_TEST_PG_DSN` is set but not printed and names `127.0.0.1`, `localhost` or `::1`; `go`, `awk` and `python3` are on `PATH`; a `nats-server` is named or built; an unset or non-loopback database input is refused with exit 2 before building the driver or starting the broker; a missing or non-executable `LEGION_OMP_PATH` is refused with exit 1 before these checks |
| `broker` | The proof starts its own loopback `nats-server` with JetStream. |
| `driver` | The runner builds the daemon test binary with `-tags e2e` for `TestAProviderErrorKeepsTheTaskAndTheOperatorRetriesWhatItLeavesLive` in `packages/daemon/internal/daemon/provider_error_retry_live_test.go`. |
| `proof` | The runner runs that exact test and requires its `--- PASS` line; a skip or an unmatched test is not a pass. |

On success the script exits 0 and prints `provider error retry e2e: PASS in <n>s (evidence: <dir>)`.

## What the proof checks

The driver boots the whole daemon through `run`, the function `legion start` calls, and seeds three independent root issues in planning, implementing and testing.
Each claim starts mid-launch with a pending task so admission does not insert a different task before the proof starts.
The planner's pending task is the one the retry ladder measures.
The implementer and tester complete their pending tasks before the driver arms their providers.
The tester's fixture records a run of the `default` task at testing place 3, entry 1, and gives that entry to its claim.
The proof sets `launch_failure_limit` to `1` so one loss at that entry stops automatic restarts.

Each worker runs `omp --mode rpc` under `legion worker-shim` with this checkout's two plugins.
The daemon publishes tasks to the workers' roles through a real Envoy listener on a separate local `natsd`.
Oh My Pi writes the card's `message_end` on the worker stream, and the proof matches the daemon's take record to the event ID the listener returned.

The `overloaded` model endpoint returns HTTP 529 with `retry-after: 3600` so Oh My Pi surfaces the refusal without its own retries.
The `filtered` endpoint ends an OpenAI completion with `finish_reason: content_filter`, which Oh My Pi reports without an HTTP status.
The `malformed` endpoint returns HTTP 400 with an `invalid_request_error` body while armed and completes a turn successfully when disarmed.
Each worker has one model and its Oh My Pi overlay sets `retry.enabled: false`.
The ladder uses wall clock for the first three waits, 30 s, 60 s and 120 s.
`ladderClock` drives the 4-minute and 8-minute timers after 2 s each, and the driver still checks the original armed durations.

After a content filter, the pinned Oh My Pi [cools the filtered model for five minutes](https://github.com/cybermonklabs/oh-my-pi/blob/v18.18.6-sami.20261221-233719/packages/coding-agent/src/session/model-router.ts#L236-L245) and [waits for that route](https://github.com/cybermonklabs/oh-my-pi/blob/v18.18.6-sami.20261221-233719/packages/coding-agent/src/session/agent-session.ts#L5612-L5614) before it reads the retry card.
The proof checks the daemon's 30-second publication separately, then checks the worker's matching card take and the next model request after the cooldown.

The driver prints `== <name>` and `ok <name>` around each step.

| step | driven by | read back as |
| :--- | :--- | :--- |
| `step1-a-529-keeps-the-task-and-walks-the-30-60-120-ladder` | The planner's seeded task first meets HTTP 529 and is retried five times. | The first send comes from the stored delivery; each subsequent send follows the ladder's recorded wait; the same delivery reaches the same session under distinct publish keys and the worker takes all six matching cards; the provider receives the task, the claim keeps it without failing, and the issue is not held |
| `step2-the-sixth-turn-in-a-row-tells-the-architect-and-not-the-controller` | The planner's sixth provider error. | Exactly one `provider-errors` notice on the role topic of the issue's architect names six consecutive turns, and none on the project's controller's role topic (`notifications.role.legion-<project>-controller`), which the registered controller holds: a provider outage sends the controller no notice; the issue is not held. |
| `step3-a-content-filter-carries-no-status-and-the-task-goes-again` | An operator delivery to the warmed-up implementer whose provider now ends each turn with a content filter. | The first turn takes the task and reports no HTTP status; after 30 s the daemon republishes the same delivery to the same session under a new key; after the model cooldown the worker takes the new card and the provider receives the task again; the claim keeps the task, the issue stays `implementing`, and the architect gets no `held` notice |
| `step4-a-400-fails-the-claim-without-holding-the-issue` | An operator delivery to the warmed-up tester whose provider now returns HTTP 400. | The tester takes the published card and fails with cause `provider_error`, keeping that delivery; the issue stays in testing at generation 1, with its `default` task running at place 3, entry 1; there is no automatic launch or issue hold; the architect gets one `worker-died` naming the provider failure and one `worker-restarts-stopped` naming the claim, place, entry and limit, but no `held` notice |
| `step5-the-operator-stops-retries-and-reads-the-claims` | `legion claims stop` on the planner, `legion claims retry --fresh-session` on both workers, and `legion claims list` against the same daemon. | The planner retires, then takes its owed ladder task in a new session; after its provider is disarmed, the tester's workflow retry republishes the stored testing task to a new session; the tester takes the exact card, sends a model request carrying that task and settles the delivery; neither retry resumes the old session file and the tester's issue stays in testing at the same entry |

The proof uses the real daemon, PostgreSQL, JetStream, Envoy task listener, worker stream and agents.
GitHub, Dispatch, model responses and notice delivery use stand-ins; the driver reads the notices the daemon publishes to the notice stand-in.
Set `PROVIDER_ERROR_RETRY_EVIDENCE_DIR` to keep the logs in a directory of your choice.
By default the script prints and keeps a fresh evidence directory under `TMPDIR` or `/tmp`.
It contains `transcript.log`, `proof.log`, the daemon and broker logs, the listener and `natsd` logs, and each pane's output.
The runner also uses `TMPDIR` for its separate temporary work directory.
