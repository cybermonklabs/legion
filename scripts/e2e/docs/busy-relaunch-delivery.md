# busy-relaunch-delivery.sh

- `busy-relaunch-delivery.sh`

  Tests task delivery during a turn, settlement, replacement, and the relaunch note. Five real Oh My Pi panes under the worker shim take Envoy cards from this checkout's listener and receive answers from a model stand-in:
  a task whose turn runs past the daemon's bound for the take of a published task reads confirmed while the turn runs, is charged nothing, is published once, and is retired at that turn's end;
  a task queued while a turn of Oh My Pi's own runs, the one an `async` bash job's result starts, is published once and read once, at that turn's next step;
  a newer task `legion claims deliver` queues during a late turn is taken and is published naming the task that turn took as the one it replaces, and a worker in no turn takes its task at once;
  and a phase worker and a root architect that die with a `task` subagent running, the architect a second time holding a task in its turn, and a worker that dies in its task's turn with an `async` bash job running each take a first task that names that work and the death, the root architect's catch-up opens with the same sentence, and each claim row's `ended_work` records it.
  `--control` makes the same run over a copy of the checkout with three planted patches applied, which is the negative control: four steps fail there, each at the assertion it names.
  Needs an Oh My Pi (`LEGION_OMP_PATH`), `git` and `jj` 0.38 or later; no cluster, no Claude Code and no tmux, so a Legion pod and a devbox both run it

```sh
LEGION_OMP_PATH=/opt/omp/bin/omp \
  LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  [LEGION_E2E_NATS_BIN=<nats-server>] bash scripts/e2e/busy-relaunch-delivery.sh     # → "busy relaunch delivery e2e: PASS in <n>s", exit 0
LEGION_OMP_PATH=/opt/omp/bin/omp LEGION_TEST_PG_DSN=… \
  bash scripts/e2e/busy-relaunch-delivery.sh --control     # → "busy relaunch delivery negative control: PASS in <n>s", exit 0
```

This test uses real agents rather than a fake runtime to check task delivery and relaunch notes.
A task given to a worker in a turn reaches it once, the turn that takes it settles it, and a newer task takes its place.
A relaunched process reads what ended — its turn, subagents and background jobs — in the first task it takes, or in an architect's catch-up. Its claim records the same facts.
It runs on any Linux host with `go`, `git`, `jj` 0.38 or later (the daemon's boot refuses to start without them), `awk`, `tar`, `bun` (after `bun install` at the checkout's root) and `python3` (for [`lib/loopback-dsn.py`](./lib/loopback-dsn.md#libloopback-dsnpy)), and `patch` and `sha256sum` for `--control` — no Docker, no cluster, no kube context, no Claude Code and no tmux, so a Legion pod and a devbox both run it.
`LEGION_OMP_PATH` and `LEGION_TEST_PG_DSN` are required and mean what they mean for [`provider-error-retry.sh`](./provider-error-retry.md#provider-error-retrysh), the DSN's host must be loopback as it must there, and the broker is the run's own.
The script exports `LEGION_E2E_REPO_ROOT`, the checkout the driver builds the Envoy listener and natsd from.
The four checks below are [`lib/live-daemon-proof.sh`](./lib/live-daemon-proof.md#liblive-daemon-proofsh)'s.

| check | what it holds |
| :--- | :--- |
| `prerequisites` | what [`claim-compaction.sh`](./claim-compaction.md#claim-compactionsh)'s holds, in the same words and with the same refusals |
| `broker` | that `nats-server`, with JetStream, listening on a loopback address of the run's own and ready |
| `driver` | a test binary of `TestABusyAgentIsSentItsTaskOnceAndARelaunchSaysWhatItEndedLive` (`internal/daemon/busy_relaunch_live_test.go`, `-tags e2e`) |
| `proof` | the seven steps below, each printing what it drove and what it read back between its own `== <name>` and `ok <name>`, or `FAIL <name> at <assertion>` |

The driver boots the whole daemon through `run`, the function `legion start` calls, and seeds five issues, each its own tree: an implementer's, a tester's, a planner's, a root architect's in `accepting` and a second implementer's, each with its worker mid-launch.
Each phase worker is seeded holding the task its phase's start left pending, and answers it before the first step, for the reason [`claim-compaction.sh`](./claim-compaction.md#claim-compactionsh)'s seed gives: admission's repair of a slotted worker holding no task.
Each pane is a real `omp --mode rpc` under the real `legion worker-shim`, started by the package's own local runtime (`internal/daemon/localruntime_live_test.go`), with this checkout's `@sjawhar/pi-envoy` and `@sjawhar/pi-legion` in an Oh My Pi profile of the run's own.
The daemon publishes each task to the role the claim holds over Envoy, and holds none while the agent is in a turn: each pane registers with this checkout's Envoy listener, on a `natsd` of the driver's own, and takes each task there as an Envoy card, at once when it is idle and at the next step of a running turn (`paneEnvoy`, in `internal/daemon/live_agent_proof_test.go`).
Oh My Pi writes the card's `message_end` on the worker stream, which is the daemon's word that the agent took the task; the front the daemon publishes through records the listener's answer to each publish, which a step reads back.
Each step runs as a subtest of its own, on a claim no earlier step left working, so a step that fails ends there and the next one runs.

What stands in is the model endpoint.
Each pane talks to a model stand-in of the driver's own, which answers every turn alike unless a step scripts a request: a `tool_use` answer, ported from the plugins' own pane harness (`packages/pi-shared/test/omp-harness.ts`), so a turn starts a `task` subagent of the `deep-worker` agent or an `async` bash job; or a request held open until the step lets it go or the process that asked dies, so a late turn runs while the step reads the claim, a turn of the agent's own runs while a task waits, and a subagent is alive when its process is killed.
A late turn's model request is held 20 s, past the daemon's bound for the take of a published task (`worker_rpc_timeout_seconds`) and one sweep of the local runtime, so a take the daemon missed would show as a charge and a second publish inside the hold.

| step | driven by | read back as |
| :--- | :--- | :--- |
| `busy-late-turn` | a task delivered to the implementer, its turn's model request held 20 s | `legion claims list --json` reading the task confirmed while the turn ran (`confirmed-in-turn`); no charge of the claim (`no-charge`); one publish of the task, stored for the claim's session (`published-once`); one turn carrying the task (`one-turn`); and the claim holding nothing after it (`retired`) |
| `busy-own-turn` | a task to the tester whose turn starts `sleep 20; echo …` as an `async` bash job and ends, then the turn the job's result starts, held at its model request, and a task delivered into it | one publish of the task (`published-once`), one request carrying it, read at that turn's next step (`one-turn`), and the claim holding nothing after it (`retired`) |
| `newer-task` | a late turn at the implementer, its task taken and its request held, and `legion claims deliver`, the built binary, while that request is held | the deliver taken (`accepted`), the newer task published naming the task the late turn took as the one it replaces (`replaces`), and each task read once (`one-turn`) |
| `idle-control` | a task delivered to the planner in no turn | its turn begun before the daemon's bound for the take ran out (`at-once`), with nothing charged (`no-charge`), one publish (`published-once`) and one turn (`one-turn`) |
| `relaunch-subagent-worker` | a task to the planner whose turn starts a `task` subagent, held, and ends; once the claim row's activity report names `subagent`, SIGKILL to the pane's process group | the first task the relaunched process takes naming the death and the subagent (`sentence`), and the claim row's `ended_work` recording the death, no turn and the kind `subagent` (`claim-row`) |
| `relaunch-subagent-architect` | the same at the root architect, then a second subagent and a task whose turn is held, and a second SIGKILL | each time the first task naming the death and the subagent (`sentence`), the second also the interrupted turn, the task, and that the daemon has no report of that turn, so its subagents and background jobs are gone, since Oh My Pi made its newest report, which names the subagent, before that turn began; the catch-up the daemon publishes at the new process's ready opening with the sentence (`catch-up`); and the claim row recording it, the second time with no report of the turn (`claim-row`) |
| `relaunch-task` | a task to the second implementer whose turn starts `sleep 600` as an `async` bash job and goes on, held; once the report names `async-job`, SIGKILL | the claim row recording the death, the task's turn and the kind `async-job` (`claim-row`), and the task published again behind the sentence naming the interrupted turn, the death and the background job (`sentence`) |

## The negative control

`--control` copies this checkout, without `.git`, `.jj`, `.codegraph` and `node_modules`, into a directory of the run's own under `TMPDIR`, gives the copy node_modules of its own with `bun install --frozen-lockfile --ignore-scripts`, and applies each planted patch of [`scripts/e2e/controls/busy-relaunch-delivery/`](../controls/busy-relaunch-delivery/) with `patch --batch --forward --fuzz=0 -p1`, each breaking the one rule a step proves:

| patch | what it breaks | the step and assertion that must fail |
| :--- | :--- | :--- |
| `newer-waits` | the daemon holds a newer task behind a task a turn took (`internal/supervise/delivery.go`, `queue`) | `newer-task` at `accepted` (`a delivery is already pending`) |
| `no-kind-words` | the relaunch sentence names no kind of background work (`internal/supervise/relaunch.go`, `relaunchSentence`) | `relaunch-subagent-worker` and `relaunch-subagent-architect` at `sentence` |
| `no-ended-work` | the store writes no claim row's `ended_work` (`internal/store/claims.go`) | `relaunch-task` at `claim-row`, which it reads before its sentence |

It then makes the same four checks in a subshell whose root is the copy, so the daemon, the `legion`, the Envoy listener and both plugins the driver builds are the mutant's.
That run must fail and reach its last step, and the script's `negative-control` check reads its `proof.log` for each of those four steps failing at its assertion, and prints what `busy-late-turn`, `busy-own-turn` and `idle-control` did there as it came.
The DSN is read with the same loopback guard before the checkout is copied, and a refusal of the control's run (exit 2) is the script's own exit 2; a patch that no longer applies fails the control's first check, naming it; and a `proof.log` an earlier run left in the evidence directory is removed before the control's run, so only that run's steps are read.
Each patch has a build check that applies it to a copy of the package it mutates and compiles the copy ([control patches](control-patches.md)).

What the proof stands in for lies outside the rule, and is what [`claim-compaction.sh`](./claim-compaction.md#claim-compactionsh) stands in for: the broker is a native `nats-server`, GitHub is the REST stand-in the whole-daemon drivers share, Dispatch is their board, the daemon's notices go to the package's `noticeListener` while its tasks go to the real Envoy listener, the two Apps' tokens are placeholders, and each pane's provider is a stand-in of the driver's own.
The issues, their claims, their slots and the task each phase worker's start left pending are seeded through the store, as every daemon test seeds its fixture.
The configuration, the store and its migrations, the HTTP API, the claim supervision with its worker stream and its timers, `openWorkflow`, the JetStream consumers, the outbox lanes and the Envoy listener are the real ones, and so are the agents and their deaths.
`BUSY_RELAUNCH_DELIVERY_EVIDENCE_DIR` (default a fresh directory under `TMPDIR`, or `/tmp` when it is unset, kept and printed) keeps the transcript, the `nats-server`'s log, the daemon's own, the Envoy listener's and `natsd`'s, each pane's output and the driver's output, and with `--control` the planted patches, their checksums and the negative control's own transcript;
the run's work directory, the driver binary among it, is under `TMPDIR` too.
