# parked-prompt.sh

- `parked-prompt.sh`

  a task whose prompt an agent parks behind a run of its own keeps its place in the whole daemon `legion start` boots (dispatch://INFRA-7662), over a PostgreSQL the caller names and a `nats-server` of the run's own, the architect's agent a raw shim of the driver's own on the daemon's worker stream, which answers no prompt by itself and passes every frame through the real shim's delivery dedupe:
  while the send of the pending operator's task is out, and after its wait ran out with no answer, a newer operator's task is refused `409` behind it;
  a send whose prompt got no answer counts no failed send;
  the parked prompt's own turn settles the task as served, charged nothing, from one prompt;
  a prompt whose turn never starts is sent again only after the daemon asked `get_state` and the agent said it is in no prompt, which counts one failed send;
  and a prompt whose connection closes before an answer is lost to the transport as it was, and goes again at the shim's next hello.
  `--base-commit <rev>` makes the same run over a `git archive` of that commit, which is the negative control: three steps fail there, each at the assertion the control names, and the last step passes.
  Needs `go`, `git`, `jj` 0.38 or later, `awk`, `tar` and `python3`; no cluster, no agent, no bun and no tmux, so a Legion pod, a devbox and `e2e.yaml`'s hosted runner all run it

```sh
LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  [LEGION_E2E_NATS_BIN=<nats-server>] bash scripts/e2e/parked-prompt.sh     # → "parked prompt e2e: PASS in <n>s", exit 0
LEGION_TEST_PG_DSN=… \
  bash scripts/e2e/parked-prompt.sh --base-commit <rev>     # → "parked prompt negative control: PASS in <n>s", exit 0
```

dispatch://INFRA-7662's live proof that the whole daemon, as `legion start` boots it, keeps the place of a task whose prompt its agent parks behind a run of its own.
Oh My Pi parks a prompt that reaches it while it runs a turn of its own, and answers it only once that run ends, so the daemon's send of the prompt gets no answer within its wait.
It runs on any Linux host with `go`, `git`, `jj` 0.38 or later (the daemon's boot refuses to start without them), `awk`, `tar` and `python3` (for [`lib/loopback-dsn.py`](./lib/loopback-dsn.md#libloopback-dsnpy)) — no Docker, no cluster, no kube context, no bun, no agent and no tmux — so a Legion pod, CI and a devbox all run it.
`LEGION_TEST_PG_DSN` is required and names the PostgreSQL the daemon migrates and runs on;
the script starts none.
The DSN's host must be loopback: `prerequisites` refuses one that is not with exit 2, before the driver is built and before the broker starts.
The broker is the run's own: the `nats-server` `LEGION_E2E_NATS_BIN` names, or the `v2.15.4` that `packages/envoy` pins, which the script builds into a directory of its own, started with JetStream on a port the kernel picks for it (`-p -1`, read back from its log) and stopped on any exit.
A whole run on a devbox at a load of about 1,300 took 396 s, 322 s of it building the driver and 61 s the five steps.
GitHub-hosted CI runs its row in `.github/e2e-scripts.json` by manual dispatch and each night, with a limit of 15 minutes, over twice the measured run.
The four checks below are [`lib/live-daemon-proof.sh`](./lib/live-daemon-proof.md#liblive-daemon-proofsh)'s.

| check | what it holds |
| :--- | :--- |
| `prerequisites` | what [`conflict-no-takeover.sh`](./conflict-no-takeover.md#conflict-no-takeoversh)'s holds, in the same words and with the same refusals |
| `broker` | that `nats-server`, with JetStream, listening on a loopback address of the run's own and ready |
| `driver` | a test binary of `TestParkedPromptLive` (`internal/daemon/parked_prompt_live_test.go`, `-tags e2e`) |
| `proof` | the five steps below, each printing what it drove and what it read back between its own `== <name>` and `ok <name>`, or `FAIL <name> at <assertion>`, and for each failed assertion one record `ASSERTION <name>\|<assertion>\|<words>` |

The driver boots the whole daemon through `run`, the function `legion start` calls, over that PostgreSQL and that broker, afresh for each step, so a step that fails ends there and the next one runs.
Each daemon runs its machines on the wall clock, with `worker_rpc_timeout_seconds` at 3 s, which is the send's wait for the prompt's answer.
Each fixture is a project of its own whose root stands in `accepting`, with the root's architect's claim a launch an earlier daemon never recorded, which the boot relaunches; the claim holds no task of its own.
The pending task and the newer task are operator's tasks (`POST /legion/v1/operator/claims/{token}/deliver`) to that claim, so no adoption of the working copy and no `get_state` go before their send.
The agent is a raw shim of the driver's own on the daemon's worker stream.
It answers the protocol negotiation and `get_state` as the real shim and Oh My Pi do (`isStreaming` true from its `agent_start` to its `agent_end`), and it never answers a prompt by itself: each step decides each answer.
Every prompt frame of the daemon's goes through the real shim's delivery dedupe (`shimwire.Dedupe.DaemonFrame`, `internal/shimwire/dedupe.go`), and every frame the stand-in agent writes through its `AgentFrame`, as `internal/shim`'s serve and pump pass them: a second prompt frame of a delivery the shim holds unanswered is not handed to the agent, and the agent's answer to the first is given to the second too.
The driver reads the daemon's lines by their text and takes no constant of `internal/supervise`.
Steps 1 to 4 share a setup that asserts nothing: the pending task's prompt reaches the shim, which starts a run of its own at once (`agent_start`, which names no delivery) and gives the prompt no answer, and the daemon takes that run for the task's while the send is out.

| step | assertion | what it holds |
| :--- | :--- | :--- |
| `the newer task during the send` | `replaced-during-send` | before the send's wait runs out, a newer operator's task is answered `409` with "a delivery is already pending", and the pending task keeps its id |
| `the send with no answer` | `no-failed-send`, `replaced-after-send` | the send's wait runs out with the run still going: the log holds `supervise: the prompt was lost to the transport; the delivery waits` for the delivery, the claim view's `sendFailures` stays 0 (`no-failed-send`), and a newer operator's task is answered `409` with the pending task kept under its id (`replaced-after-send`) |
| `the turn that settles the task` | `served`, `one-prompt` | the run ends, and the shim answers the prompt, starts its turn, ends it and sends its result: the task retires as served and is sent no more, the budgets read 0, and one prompt reaches the agent |
| `the turn that never starts` | `no-prompt-line`, `sent-again` | the run ends and no turn starts: within 23 s of the run's end the log holds one line `supervise: the agent is in no prompt, so the task's prompt that got no answer will start no turn; it counts as one failed send, and the task goes again under its id` for the delivery (`no-prompt-line`); the task's prompt frame then comes again under the same delivery id, with a `get_state` question between the run's end and it (`sent-again`). The shim's dedupe answers that send from its record of the delivery, whose `agent_start` it took for the prompt's turn, and that answer confirms the task, which clears its failed sends; so the step reads the line, and the unit tests of `internal/supervise` hold the count |
| `the lost connection` | `lost` | on a setup of its own with no run of the agent's, since a working claim's hello sends nothing: the pending task's prompt reaches the idle shim, which closes its connection before the send's wait runs out; one lost line and one failed send are recorded, and the task goes again at the shim's next hello |

`--base-commit <rev>` takes the tree of that commit with `git archive` into a directory of the run's own under `TMPDIR`, lays this checkout's driver file over it, and makes the same four checks there in a subshell whose root is that tree, so the daemon the driver builds is the base's.
The driver names no Go symbol the base lacks, so it builds there.
That run must fail, and the script's `negative-control` check reads its `proof.log` for the driver's own lines alone, never a `go test` line or a file and line prefix:
for each of the three steps below it requires a `FAIL <step> at <assertion>` line and an `ASSERTION <step>|<assertion>|<words>` record whose words hold the words named here, and it requires `ok the lost connection`.

| step | fails at | with the words | at the base |
| :--- | :--- | :--- | :--- |
| `the newer task during the send` | `replaced-during-send` | `the newer task was answered 200` | the newer task is answered `200` and takes the pending task's place, since the run confirmed the pending task |
| `the send with no answer` | `no-failed-send` | `the pending task counts sendFailures 1` | the send's end counts one failed send |
| `the turn that never starts` | `no-prompt-line` | `the log holds no line` | the bound takes the task back and sends it again with no question of the agent's |

`the turn that settles the task` and `the lost connection` pass at the base too, and the control requires that `the lost connection` does.
An empty `<rev>` is refused with exit 2; the DSN is read with the same loopback guard before the tree is taken, and a refusal of the base run (exit 2) is the script's own exit 2; and a `proof.log` an earlier run left in the evidence directory is removed before the base run, so only that run's steps are read.

What the proof stands in for lies outside the rule:
the broker is a native `nats-server`, GitHub is the REST stand-in the whole-daemon drivers share (`liveGitHub`, in `internal/daemon/live_issue_proof_test.go`), Dispatch is their board (`liveDispatch`), Envoy's listener is the package's `noticeListener`, the two Apps' tokens are placeholders, and no agent runs:
every claim is launched by the package's fake runtime, and the architect the proof acts as is driven over the daemon's own worker stream and HTTP routes.
The configuration, the store and its migrations, the HTTP API, the claim supervision with its worker stream and its timers, `openWorkflow`, the JetStream consumers and the outbox lanes are the real ones.
`PARKED_PROMPT_EVIDENCE_DIR` (default a fresh directory under `TMPDIR`, or `/tmp` when it is unset, kept and printed) keeps the transcript, the `nats-server`'s log, the daemon's own, which the driver writes through `LEGION_E2E_DAEMON_LOG`, and the driver's output, and with `--base-commit` the base run's and the negative control's own transcript;
the run's work directory, the driver binary among it, is under `TMPDIR` too.
