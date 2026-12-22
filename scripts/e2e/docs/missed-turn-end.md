# missed-turn-end.sh

Run the whole daemon with this checkout's listener, scratch Dispatch, PostgreSQL, NATS and Oh My Pi workers.
The proof holds that a phase task queued on a worker in a turn of its own reaches that worker, under the delivery id it was queued with, within one sweep of the rig's runtime (2 seconds, `localObserveInterval`) and the agent's answer to its ask (`WorkerRPCTimeout`, 5 seconds) after the turn ends, when the daemon never reads that turn's `agent_end`.

```sh
LEGION_OMP_PATH=/opt/omp/bin/omp \
  LEGION_TEST_PG_DSN='postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable' \
  bash scripts/e2e/missed-turn-end.sh     # → "missed turn end e2e: PASS in <n>s (evidence: <dir>)", exit 0
```

Its row in `.github/e2e-scripts.json` is `dispatch_only`, so the nightly run skips it, and this starts one run at a branch's head on a GitHub-hosted runner:

```sh
gh workflow run e2e.yaml -R cybermonklabs/legion --ref <branch> -f script=missed-turn-end
```

The proof uses a scripted model, a GitHub stand-in and local worker processes, not Kubernetes issue pods.
Set `MISSED_TURN_END_EVIDENCE_DIR` to keep the transcript.
Other inputs, the five checks of the run and teardown follow [lib/live-rig.sh](lib/live-rig.md).

The driver is `TestAPhaseTaskHeldByAMissedTurnEndReachesItsWorkerLive` (`packages/daemon/internal/daemon/missed_turn_end_live_test.go`, `-tags e2e`).
It seeds the issue as `first-message-phase.sh` does: the issue in implementing with a plan of an implementer, a tester and a reviewer step, the implementer's claim mid-launch with its task, its predecessor delivery, and an open pull request.
The fixture records the issue's prior work start, since the implementer's phase is already open.
The implementer's turn calls the real `legion` tool's `handoff_complete`, and a proxy in front of the daemon holds that call until the third step.
The panes reach a model of the driver's own in front of the completion stand-in.
It holds the answer to two turns of the tester until the driver lets each go: the turn the tester's first message opens, and the turn testing's task opens.
Every other request goes to the completion stand-in.
The worker-stream relay drops the tester's next plain `agent_end` line once the driver arms it (`dropTurnEnd`, [`RIG.md`](../../../packages/daemon/internal/daemon/RIG.md)); an `agent_end` sent as an `rpc_chunk` sequence passes through.

When the model ends the tester's held turn, Oh My Pi starts a second run inside that turn before the turn's one `agent_end`.
In these runs it starts within about 50 milliseconds of the answer, as pi-legion's `session_stop` pass (`packages/pi-legion/extensions/legion.ts`) continues a turn, with one more run of the same session, when the daemon answers that the claim owes work.
The daemon logs it as `supervise: a turn ended … endRead=false` and then `supervise: a turn started … inOpenTurn=true`: log lines of a run inside the open turn, not an end the daemon read, so the tester stays `working` in the turn whose start step 2 read, with the same last turn start and no last turn end, and step 4 prints how many such starts it logged.
The `agent_end` the relay drops is the one that follows that run, the only one Oh My Pi sends for the turn, and that drop starts the last step's clock.

Each step prints what it drove and read between its `== <step>` and `ok <step> (<s>s)` lines.
A step that fails prints `FAIL <step> at <assertion> (<s>s)`, and no later step runs.

| step | assertions | what it holds |
| :--- | :--- | :--- |
| `the-implementers-completion-reaches-the-daemon-and-waits` | `implementer-claim`, `completion-held` | the implementer's turn reaches the model, the daemon holds its claim, and its `handoff_complete` reaches the proxy within 3 minutes, so testing stays closed |
| `the-testers-own-turn-starts-and-is-held` | `first-message`, `own-turn-at-the-model`, `turn-start-read`, `own-turn` | a kept role message to the tester's role starts the tester; the turn it opens reaches the model, which holds it; the daemon holds the tester `working` with its turn start recorded, logged `supervise: a turn started` for it with no delivery, and holds no task on it |
| `testing-is-queued-on-the-working-tester` | `handoff-taken`, `testing-opened`, `task-queued`, `task-held-behind-the-turn`, `transcript-before`, `implementer-turn-over` | the held `handoff_complete` goes and is taken; the issue moves to testing; the tester holds testing's task, neither delivered nor confirmed, while it is still `working` in the same turn; one read of the tester's transcript, within 30 seconds, holds the tester's own first message and not yet `Phase: testing`; the implementer's turn is over |
| `the-own-turn-ends-and-its-agent-end-is-dropped` | `end-dropped` | the model answers the tester's turn with text, and within 2 minutes the relay drops the tester's next plain `agent_end` line, the turn's one; that moment is the dropped end, and the step prints how many runs inside the open turn the daemon logged before the drop (one in every run so far: Oh My Pi's second run, above) |
| `the-held-task-reaches-the-worker-within-one-sweep` | `sent-within-one-sweep`, `same-delivery-confirmed`, `transcript`, `daemon-reconciled`, `no-end-read`, `ends-recorded` | within one sweep of the rig's runtime (2 seconds, `localObserveInterval`) and the agent's answer to its ask (`WorkerRPCTimeout`, 5 seconds) of the dropped end, a turn carrying testing's task reaches the model; the tester's pending task is the one queued, under the same id, and confirmed; the tester's transcript holds `Phase: testing`; the daemon's first `a turn that held an unread phase task is over` line after the dropped end comes before that turn reached the model and names that delivery and `testing`; the relay carried no plain `agent_end` line of the tester between the dropped end and that turn; the task's turn let go, the relay records the tester's next plain `agent_end` line within 2 minutes |

A task's turn that reaches the model later than 7 seconds after the dropped end fails `sent-within-one-sweep` when it arrives; the last step waits three probe intervals (90 seconds) only for a task that never arrives, and then fails at `sent-within-one-sweep`.
The rig's runtime reports each process to the daemon every 2 seconds (`localObserveInterval` in `packages/daemon/internal/daemon/localruntime_live_test.go`), where the tmux and Kubernetes runtimes report every `ProbeInterval`, 30 seconds.
Each report is a sweep of the claim (`observe`), which asks the agent whether its turn is over, so the step's bound is one rig sweep and that ask's bound, 7 seconds in all; in a production runtime one sweep is `ProbeInterval`.
On a failure at `sent-within-one-sweep` it prints what `legion claims list --json` says of the tester: its state, its last turn's start and end, and its pending task's id, phase, delivery and confirmation.
At the end of a pass it prints the same listing.

What the proof stands in for lies outside the rig:
the panes' model is the driver's, GitHub is the completion proof's REST stand-in, and the worker processes are local process groups.
The lost `agent_end` is the relay's drop, on the socket between the real shim and the daemon.
The daemon, its store and outbox, scratch Dispatch, the listener, the nats-server, the shims and the Oh My Pi sessions with their plugins are the real ones.
