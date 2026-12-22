# provider-error-retry.sh

- `provider-error-retry.sh`

  a turn that ends in a provider error keeps its task, and the operator restarts the claims such turns leave (dispatch://INFRA-956 R2 and R3), driven through the whole daemon `legion start` boots, over a PostgreSQL the caller names and a `nats-server` of the run's own, with three real `omp --mode rpc` panes under the real `legion worker-shim`, each carrying this checkout's two plugins and answered by a model stand-in of the driver's own:
  a 529 keeps the task on the claim and the daemon sends it to the same session again after 30 s, 60 s and 120 s;
  the sixth such turn makes the daemon try to compact; the stand-in refuses the handoff, and the next refused turn starts one fresh session. Neither operation tells the controller. The sixth refusal in the fresh session does;
  an OpenAI `finish_reason: content_filter` with no fallback model left carries no HTTP status at all, so the task goes again after 30 s, holding the issue for nobody;
  the first HTTP 400 starts one fresh session. A 400 on that launch leaves a recorded failure and one `worker-died` notice from the owning workflow, with no hold;
  and `legion claims stop`, `legion claims retry --fresh-session` and `legion claims list`, the built binary against that daemon, drive and read the claims the first and the fourth leave.
  Needs an Oh My Pi (`LEGION_OMP_PATH`), `git` and `jj` 0.38 or later; no cluster and no tmux, so a Legion pod, a devbox and `e2e.yaml`'s hosted runner all run it

```sh
LEGION_OMP_PATH=/opt/omp/bin/omp \
  LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  [LEGION_E2E_NATS_BIN=<nats-server>] bash scripts/e2e/provider-error-retry.sh     # → "provider error retry e2e: PASS in <n>s", exit 0
```

dispatch://INFRA-956's live proof that a turn ending in a provider error keeps the worker's task (its R2) and that the operator restarts the claims such turns leave (its R3), with real agents rather than a fake runtime.
It runs on any Linux host with `go`, `git`, `jj` 0.38 or later (the daemon's boot refuses to start without them), `awk`, `tar`, `bun` (after `bun install` at the checkout's root) and `python3` (for [`lib/loopback-dsn.py`](./lib/loopback-dsn.md#libloopback-dsnpy)) — no Docker, no cluster, no kube context and no tmux, so a Legion pod, a devbox and `e2e.yaml`'s hosted runner all run it.
`LEGION_OMP_PATH` is required and names the Oh My Pi every pane runs, an absolute executable:
the proof launches real agents and guesses no build, and in a Legion worker pod that binary is the fleet's build rather than the branch's fetch, which the driver prints.
`LEGION_TEST_PG_DSN` is required and names the PostgreSQL the daemon migrates and runs on;
the script starts none, so CI's service, a devbox container and a pod's own embedded PostgreSQL all satisfy it on a loopback address.
The DSN's host must be loopback: `prerequisites` refuses one that is not with exit 2, before the driver is built and before the broker starts.
The broker is the run's own, as for [`conflict-no-takeover.sh`](./conflict-no-takeover.md#conflict-no-takeoversh).
The ladder's first three gaps are measured at 30 s, 60 s and 120 s of wall time between sends.
The driver shortens the last two gaps, and all retry waits during step 2, to two seconds on the daemon's clock. Step 3 still measures the real 30 s wait.
The four checks below are [`lib/live-daemon-proof.sh`](./lib/live-daemon-proof.md#liblive-daemon-proofsh)'s, the run `conflict-no-takeover.sh` and `child-adoption.sh` make too.

| check | what it holds |
| :--- | :--- |
| `prerequisites` | `LEGION_TEST_PG_DSN` is set (the DSN itself is not printed), `go`, `awk` and `python3` are on PATH, the DSN names a loopback host ([`lib/loopback-dsn.sh`](./lib/loopback-dsn.md#libloopback-dsnsh)'s `require_loopback_dsn` reads it, and a host that is not `127.0.0.1`, `localhost` or `::1` ends the run with exit 2 before the driver is built), and a `nats-server` is named or built; the script itself refuses a missing or non-executable `LEGION_OMP_PATH` before this |
| `broker` | that `nats-server`, with JetStream, listening on a loopback address of the run's own and ready |
| `driver` | a test binary of `TestAProviderErrorKeepsTheTaskAndTheOperatorRetriesWhatItLeavesLive` (`internal/daemon/provider_error_retry_live_test.go`, `-tags e2e`) |
| `proof` | the five steps below, each printing what it drove and what it read back between its own `== <name>` and `ok <name>` |

The driver boots the whole daemon through `run`, the function `legion start` calls, over that PostgreSQL and that broker. It seeds three issues, each the root of its own tree, with a planner, an implementer and a tester respectively.
Each of those workers is seeded mid-launch with the task its phase's start left pending on its claim, because admission starts the phase of a slotted worker that holds no task (`internal/admit/admit.go`'s `resumeSlottedWorkers`), which would otherwise hand the claim its phase's resume task before the driver gave it anything and have every deliver refused `a delivery is already pending`.
Step 1 measures the planner's task, which provider errors leave pending throughout step 2 and which the operator's fresh session receives in step 5. The other two providers answer their warm-up tasks before the driver arms them to refuse turns.
Each worker is a real `omp --mode rpc` under the real `legion worker-shim`, started by the package's own local runtime (`internal/daemon/localruntime_live_test.go`), which makes a pane a child process group rather than a tmux window, with this checkout's `@sjawhar/pi-envoy` and `@sjawhar/pi-legion` in an Oh My Pi profile of the run's own.
The agents register, report ready, take their tasks and report each turn's result over the daemon's own HTTP routes and worker stream, as they do in production.
What stands in is the model endpoint and nothing else: three HTTP stand-ins of the driver's own, one per pane.
`overloaded` answers turns with HTTP 529 and `retry-after: 3600`, above Oh My Pi's own retry cap. It refuses the handoff summary with HTTP 400 so the proof also covers compaction that does not succeed;
`filtered` streams text and then ends an OpenAI chat completion `finish_reason: content_filter`, which Oh My Pi reports with no HTTP status at all, and that role's chain names one model, so no fallback is left;
`malformed` answers armed turns with HTTP 400 and an `invalid_request_error` body. Unlike 401, 403, 408 and 429, this error does not take the same-session retry path.
Those two answer a turn that ends until the step that drives them arms them, which is how their claims answer the warm-up task the seed left pending; `overloaded` is armed from the start, because the task its claim holds at boot is the ladder step 1 measures.
Each pane's Oh My Pi overlay sets `retry.enabled: false` and `compaction.keepRecentTokens: 1`. The host reports every failed turn to the daemon, and the short transcript has turns that the daemon can ask it to summarize.

| step | driven by | read back as |
| :--- | :--- | :--- |
| `step1-a-529-keeps-the-task-and-walks-the-30-60-120-ladder` | nothing: the task the planner's claim has held since the daemon booted, whose stand-in answers 529 | the daemon's own first send of it, read off the delivery's read mark, then its five re-sends of that same task to that same session, each at its own armed wait (30 s, 60 s and 120 s of wall clock, then the two driven ones), the claim neither failed nor empty-handed, the issue not held, and the stand-in asked once per send for a request carrying the task itself |
| `step2-the-daemon-compacts-starts-fresh-and-then-tells-the-controller` | the sixth HTTP 529 on the same task; the stand-in refuses the daemon's handoff, refuses one more turn in the original session, then refuses six turns in the replacement | the attempted handoff completes with a recorded refusal and leaves the original session; the next error starts exactly one fresh session. Each read checks the recovery rows and the absence of `provider-errors` in the same outbox history. After six errors in the replacement, the controller's role topic receives exactly one notice naming the run and both operations. |
| `step3-a-content-filter-carries-no-status-and-the-task-goes-again` | one task delivered to the implementer once it has answered the warm-up task its seed left pending, with its stand-in then armed to end every turn with a content filter | the turn reported with no HTTP status at all, the task sent again after 30 s, the claim still holding it, the issue still `implementing` and its architect told nothing |
| `step4-the-daemon-retries-a-400-once-and-the-workflow-records-the-next-failure` | the tester's provider returns HTTP 400 on the first session and on the one the daemon starts to replace it | the first failure writes one fresh-session operation and no hold or `worker-died`; the second leaves a recorded provider failure and one `worker-died` decision for the owning testing step, with no held phase, held task, suspension or idle release. |
| `step5-the-operator-stops-retries-and-reads-the-claims` | `legion claims stop`, then `legion claims retry --fresh-session`, then `legion claims list`, and the same retry of the claim step 4 failed, each the built `legion` against that daemon | the planner is seen queued after the stop, its operator retry runs in a new session and receives the task its ladder kept, and the failed tester's claim runs again. |

What the proof stands in for lies outside the rule:
the broker is a native `nats-server`, GitHub is the REST stand-in the whole-daemon drivers share, Dispatch is their board (`liveDispatch`, in `internal/daemon/dispatch_board_test.go`), Envoy's listener is the package's `noticeListener`, the two Apps' tokens are placeholders, and each pane's provider is a stand-in.
The issues, their claims, their slots and the task each worker's start left pending are seeded through the store, as every daemon test seeds its fixture.
The configuration, the store and its migrations, the HTTP API, the claim supervision with its worker stream and its timers, `openWorkflow`, the JetStream consumers and the outbox lanes are the real ones, and so are the agents.
`PROVIDER_ERROR_RETRY_EVIDENCE_DIR` (default a fresh directory under `TMPDIR`, or `/tmp` when it is unset, kept and printed) keeps the transcript, the `nats-server`'s log, the daemon's own and the driver's output;
the run's work directory, the driver binary among it, is under `TMPDIR` too, since a pod's own disk is small and its `TMPDIR` names the issue's volume.
