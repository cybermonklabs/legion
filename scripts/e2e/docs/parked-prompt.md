# parked-prompt.sh

- `parked-prompt.sh`

  the prompt an agent parks behind a run of its own, kept by the whole daemon `legion start` boots as the task's held prompt (dispatch://INFRA-7662), over a PostgreSQL the caller names and a `nats-server` of the run's own, the architect's agent a raw shim of the driver's own on the daemon's worker stream, which answers no prompt by itself and passes every frame through the real shim's delivery dedupe:
  while the send of the pending operator's task has no answer, and while the prompt is held, a newer operator's task is refused `409` behind it, and the log holds the held line and no lost line;
  the held prompt's own turn settles the task as served, charged nothing, and the hold ends with the end `result`;
  a prompt whose turn never starts is not sent again at the end of the agent's own run; once the daemon's `get_state` question has been answered not streaming, the claim counts one failed send, and the task goes again under the same delivery id only at the next sweep;
  a late busy refusal of the held prompt ends the hold with the end `refusal`, and the task goes again when the run ends;
  and a prompt whose connection closes before an answer is lost to the transport as it was, and goes again at the shim's next hello.
  `--base-commit <rev>` makes the same run over a `git archive` of that commit, which is the negative control: each step but the last fails there, at the assertion its check's negative control names, and the last passes.
  Needs `go`, `git`, `jj` 0.38 or later, `awk`, `tar` and `python3`; no cluster, no agent, no bun and no tmux, so a Legion pod, a devbox and `e2e.yaml`'s hosted runner all run it

```sh
LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  [LEGION_E2E_NATS_BIN=<nats-server>] bash scripts/e2e/parked-prompt.sh     # → "parked prompt e2e: PASS in <n>s", exit 0
LEGION_TEST_PG_DSN=… \
  bash scripts/e2e/parked-prompt.sh --base-commit <rev>     # → "parked prompt negative control: PASS in <n>s", exit 0
```

dispatch://INFRA-7662's live proof that the whole daemon, as `legion start` boots it, keeps a prompt that its agent parks behind a run of its own as the task's held prompt, and settles the task from that prompt's turn.
Oh My Pi parks a prompt that reaches it while it runs a turn of its own, and answers it only once that run ends, so the daemon's send of the prompt gets no answer within its wait.
The daemon holds such a prompt: it writes the held line and no lost line, records no failed send, lets no newer task take the pending task's place, and ends the hold with a line that names how it ended.
It runs on any Linux host with `go`, `git`, `jj` 0.38 or later (the daemon's boot refuses to start without them), `awk`, `tar` and `python3` (for [`lib/loopback-dsn.py`](./lib/loopback-dsn.md#libloopback-dsnpy)) — no Docker, no cluster, no kube context, no bun, no agent and no tmux — so a Legion pod, CI and a devbox all run it.
`LEGION_TEST_PG_DSN` is required and names the PostgreSQL the daemon migrates and runs on;
the script starts none.
The DSN's host must be loopback: `prerequisites` refuses one that is not with exit 2, before the driver is built and before the broker starts.
The broker is the run's own: the `nats-server` `LEGION_E2E_NATS_BIN` names, or the pinned `v2.15.1` the script installs with `go install` into a GOBIN of its own, started with JetStream on a port the kernel picks for it (`-p -1`, read back from its log) and stopped on any exit.
A whole run at the head took 107 s in a Legion pod, 80 s of it building the driver and 25 s the six steps; the negative control over the merge base took 148 s.
GitHub-hosted CI runs its row in `.github/e2e-scripts.json` with the `e2e` label, by manual dispatch and each night, with a limit of 10 minutes: three times the measured run is under 6 minutes, and 10 minutes is the least limit a row there carries.
The four checks below are [`lib/live-daemon-proof.sh`](./lib/live-daemon-proof.md#liblive-daemon-proofsh)'s.

| check | what it holds |
| :--- | :--- |
| `prerequisites` | what [`conflict-no-takeover.sh`](./conflict-no-takeover.md#conflict-no-takeoversh)'s holds, in the same words and with the same refusals |
| `broker` | that `nats-server`, with JetStream, listening on 127.0.0.1 and ready |
| `driver` | a test binary of `TestParkedPromptLive` (`internal/daemon/parked_prompt_live_test.go`, `-tags e2e`) |
| `proof` | the six steps below, each printing what it drove and what it read back between its own `== <name>` and `ok <name>`, or `FAIL <name> at <assertion>`, and for each failed assertion one record `ASSERTION <name>\|<assertion>\|<words>` |

The driver boots the whole daemon through `run`, the function `legion start` calls, over that PostgreSQL and that broker, afresh for each step, so a step that fails ends there and the next one runs.
Each daemon runs its machines on the wall clock, so the daemon's wait for a held prompt's turn really runs out, and with `worker_rpc_timeout_seconds` at 3 s, which is both the send's wait for the prompt's answer and that wait for the turn.
Each fixture is a project of its own whose root stands in `accepting`, with the root's architect's claim a launch an earlier daemon never recorded, which the boot relaunches; the claim holds no task of its own.
The pending task and the newer task are operator's tasks (`POST /legion/v1/operator/claims/{token}/deliver`) to that claim, so no adoption of the working copy and no `get_state` go before their send, and the only `get_state` a step sees is the daemon's question at the end of the wait for a held prompt's turn.
The agent is a raw shim of the driver's own on the daemon's worker stream.
It answers the protocol negotiation and `get_state` as the real shim and Oh My Pi do, and it never answers a prompt by itself: each step decides each answer.
Every prompt frame of the daemon's goes through the real shim's delivery dedupe (`shimwire.Dedupe.DaemonFrame`, `internal/shimwire/dedupe.go`), and every frame the stand-in agent writes through its `AgentFrame`, as `internal/shim`'s serve and pump pass them: a second prompt frame of a delivery the shim holds unanswered is not handed to the agent, and the agent's answer to the first is given to the second too, so a daemon that sends the task again after a lost send still shows one prompt reaching the agent.
The driver reads the daemon's lines by their text and takes no constant of `internal/supervise`.
Steps 1 to 5 share a setup that asserts nothing: the pending task's prompt reaches the shim, which starts a run of its own at once (`agent_start`, which names no delivery) and gives the prompt no answer.

| step | assertion | what it holds |
| :--- | :--- | :--- |
| `the newer task during the send` | `replaced-during-send` | before the send's wait runs out, a newer operator's task is answered `409` with "a delivery is already pending", and the pending task keeps its id |
| `the hold` | `held-line` | the send's wait runs out with the run still going: the log holds the held line `supervise: the prompt got no answer within its wait; it is held as the task's prompt` for the delivery and no line `supervise: the prompt was lost to the transport; the delivery waits`, the claim view's `sendFailures` is 0, and a newer operator's task is answered `409` with the pending task kept under its id |
| `the turn that settles the task` | `hold-end-result` | the run ends, and the shim answers the prompt, starts its turn, ends it and sends its result: the task retires as served, the budgets read 0, one prompt reaches the agent, and, the step's last assertion, the log holds the hold-end line `supervise: the task's held prompt is no longer held` with the end `result` |
| `the turn that never starts` | `sent-at-run-end`, `release-failed-send`, `sent-at-release`, `sent-at-sweep` | the run ends and no turn starts: no prompt frame reaches the shim within one wait after the run's end (`sent-at-run-end`); the daemon then asks `get_state`, the shim answers `isStreaming` false, and the claim view's `sendFailures` reads 1 (`release-failed-send`); no prompt frame comes within one wait of that answer (`sent-at-release`); and the next sweep sends the task's prompt frame under the same delivery id (`sent-at-sweep`) |
| `the late busy refusal` | `hold-end-refusal` | during the run the shim refuses the parked prompt with code `session_busy`: the hold-end line names the end `refusal` within 20 s, the task is not sent while the run goes on and goes again when it ends, and the budgets read 0 |
| `the lost connection` | `lost` | on a setup of its own with no run of the agent's, since a working claim's hello sends nothing: the pending task's prompt reaches the idle shim, which closes its connection before the send's wait runs out; the lost line and one failed send are recorded, no held line is, and the task goes again at the shim's next hello |

`--base-commit <rev>` takes the tree of that commit with `git archive` into a directory of the run's own under `TMPDIR`, lays this checkout's driver file over it, and makes the same four checks there in a subshell whose root is that tree, so the daemon the driver builds is the base's.
The driver names no Go symbol the base lacks, so it builds there.
That run must fail, and the script's `negative-control` check reads its `proof.log` for the driver's own lines alone, never a `go test` line or a file and line prefix:
for each of the five steps below it requires a `FAIL <step> at <assertion>` line and an `ASSERTION <step>|<assertion>|<words>` record whose words hold the words named here, and it requires `ok the lost connection`.

| step | fails at | with the words | at the base |
| :--- | :--- | :--- | :--- |
| `the newer task during the send` | `replaced-during-send` | `the newer task was answered 200, and the pending task is the newer task` | the newer task is answered `200` and takes the pending task's place, since the run confirmed the pending task |
| `the hold` | `held-line` | `the log holds no held line and one lost line, and the pending task counts sendFailures 1` | the send's end writes the lost line and counts one failed send |
| `the turn that settles the task` | `hold-end-result` | `the log holds no hold-end line for delivery` | the task settles too, and only the hold-end line is missing |
| `the turn that never starts` | `sent-at-run-end` | `a prompt frame of the task came before any get_state question` | a prompt frame comes at the run's end, before any `get_state` |
| `the late busy refusal` | `hold-end-refusal` | `no hold-end line with the end refusal came within` | the connection waits on no answer of that request, so the refusal never reaches the claim |

The sixth step, `the lost connection`, passes at the base too, since the head keeps today's path there, and the control requires that it does.
An empty `<rev>` is refused with exit 2; the DSN is read with the same loopback guard before the tree is taken, and a refusal of the base run (exit 2) is the script's own exit 2; and a `proof.log` an earlier run left in the evidence directory is removed before the base run, so only that run's steps are read.

What the proof stands in for lies outside the rule:
the broker is a native `nats-server`, GitHub is the REST stand-in the whole-daemon drivers share (`liveGitHub`, in `internal/daemon/live_issue_proof_test.go`), Dispatch is their board (`liveDispatch`), Envoy's listener is the package's `noticeListener`, the two Apps' tokens are placeholders, and no agent runs:
every claim is launched by the package's fake runtime, and the architect the proof acts as is driven over the daemon's own worker stream and HTTP routes.
The configuration, the store and its migrations, the HTTP API, the claim supervision with its worker stream and its timers, `openWorkflow`, the JetStream consumers and the outbox lanes are the real ones.
`PARKED_PROMPT_EVIDENCE_DIR` (default a fresh directory under `TMPDIR`, or `/tmp` when it is unset, kept and printed) keeps the transcript, the `nats-server`'s log, the daemon's own, which the driver writes through `LEGION_E2E_DAEMON_LOG`, and the driver's output, and with `--base-commit` the base run's and the negative control's own transcript;
the run's work directory, the driver binary among it, is under `TMPDIR` too.
