# silent-worker-stopped.sh

- `silent-worker-stopped.sh`

  a worker that acknowledges prompts and neither answers them nor takes a turn is retired, relaunched on its session and, at the retirement bound, stopped, and an answer and a started turn each end its run of silent prompt failures, driven through the daemon package's idle rig with real processes under the real Sandbox runtime:
  four rows, each on a claim of its own issue, read the claim's counters from the daemon's API at each prompt's arrival and at each charge, the processes by their pids and the session each one resumed.
  Needs `jj` and `node`; the helper starts NATS for the run; no Oh My Pi, no bun, no Docker, no cluster and no tmux

```sh
LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  bash scripts/e2e/silent-worker-stopped.sh     # → "silent worker stopped e2e: PASS in <n>s", exit 0
```

On a GitHub-hosted runner, at a pushed branch:

```sh
gh workflow run e2e.yaml --repo cybermonklabs/legion --ref <branch> -f script=silent-worker-stopped
```

The prompt budget (`internal/supervise/budgets.go`) charges one silent failure when an acknowledged prompt starts no turn within the daemon's wait for it and draws no answer (`noTurn`, `chargePrompt`).
At `prompt_failure_limit` silent failures in a row the process is retired and its session relaunched, and at `prompt_retire_limit` retirements the claim fails with `prompt_retires_exhausted`.
An answer to a prompt ends the run of silent failures and keeps the retirements (`answeredLive`), and a turn that starts, whoever's input began it, clears both (`beginTurn`, and `confirmCarrying` for a turn that takes the task).
This proof holds each of those rules to what a real daemon does with a real launcher, a real shim and a real agent process.

## The backend

The daemon package's idle rig (`internal/daemon/idle_rig_test.go`) runs the real daemon `run` over an isolated PostgreSQL and NATS, the real Envoy listener, and the real Sandbox runtime over the rig's Kubernetes API stand-in (`issueSandboxAPI`).
The stand-in starts one real single-role `launcher.Run` per role of each pod it reports Ready.
Each launcher starts the launch adapter (`internal/daemon/testdata/launch-adapter`) as the role's `legion`.
The adapter puts the pod root of that role, a directory of the run's own, in front of each path of the start command under `/legion/`, `/opt/legion/` or `/var/run/legion/`, refuses any other change, writes a redacted diff of the launch, and execs the real `legion worker-shim` built from this checkout.
The shim starts the scripted agent (`internal/daemon/testdata/silent-worker-agent`), which the driver builds once, as its Oh My Pi, and carries the daemon's frames to it and its frames back, answering a repeated delivery itself as it does in a pod (`shimwire.Dedupe`).

The daemon runs the shipped limits, `prompt_failure_limit` 3 and `prompt_retire_limit` 2, on its real clock.
The driver sets `worker_rpc_timeout_seconds` to 8, which is also the daemon's wait for an acknowledged prompt's turn, `probe_interval_seconds` to 2, the sweep that sends a task again after a charge or a refusal, and `worker_wakes_per_minute` to 12 at a burst of 1, which paces each relaunch as a deployment does; it prints each value it sets.
Nothing hooks the daemon's budgets, timers or launches: only the agent's inputs to the protocol are scripted.
[`lib/live-daemon-proof.sh`](./lib/live-daemon-proof.md) starts one nats-server with JetStream and HTTP monitoring for the run, by default nats-server v2.15.4.
It gives the driver that server's client and monitoring endpoints in `LEGION_TEST_NATS_URL` and `LEGION_TEST_NATS_MONITOR_URL`, which `internal/testnats` uses for the rig.
The helper clears inherited `LEGION_TEST_NATS_URLS` and `LEGION_TEST_NATS_MONITOR_URLS` for the driver so a test pool cannot override the run's server.
`internal/testnats` requires nats-server 2.15.3 or later, and the driver prints the version it connected to.
No Docker or separate broker is needed; the helper stops the server and removes its store when the run ends.

## The scripted agent

Each process registers with `POST /legion/v1/claims/register` on this daemon's contract (`api.DaemonAPIVersion()`) and reports ready.
On a new session it writes its session file, and the rig's own service writes that file's `omp_session_files` row, so the pod's launcher finds the session a relaunch resumes; on a resume it reads the same session id back from that file.
At its start it tells the driver's control endpoint its pid, its parent's pid, which is the shim's, its session and whether it resumed.
It reports every prompt the shim forwards it, with its request id and delivery id, and answers it only once the driver answers that report:

- `silent`: the prompt acknowledged, and nothing more;

- `refuse`: the prompt answered with a failure;

- `take-turn`: the prompt acknowledged, then `agent_start`, then, once the driver ends the turn, `agent_end` and the prompt's result.

Outside any prompt the driver may signal it:

- `own-turn`: `agent_start` and, once the driver ends the turn, `agent_end`, with no prompt held and no delivery named;

- `late-turn`: the turn of the prompt it last answered `silent`, which Oh My Pi starts once an admitted prompt's pre-turn work is over: `agent_start`, then, once the driver ends the turn, `agent_end` and that prompt's result;

- `no-turn-result`: that prompt's `prompt_result` with `agentInvoked: false` and `status: "completed"`, Oh My Pi's completion of an admitted prompt that finished locally, an extension's command that started no turn.

The agent answers `negotiate_protocol` with success, and `get_state` with `isStreaming` true only while a scripted turn of its own runs.
While the agent holds a prompt unanswered the daemon charges nothing, since it arms its wait for the turn only at the acknowledgement, so the counters the driver reads at a prompt's arrival are what the last charge or answer left, and they cannot move before the driver answers.

## One delivery id, and what reaches the agent

A task keeps one delivery id for its whole life, and the shim answers a send of an id it holds from its record (`shimwire.Dedupe`).
Once the agent has acknowledged a prompt of the task and said nothing more, every later send of the task to that process is acknowledged by the shim and never reaches the agent.
The record ends only where the agent's answer says no turn ran (a refusal, a result that ran no turn) or that its turn ended in an error, where another task's send replaces it, or where the process is relaunched, whose shim holds none.
So the first send of a task to a process reaches the agent, and so does the first send after such an answer; the driver reads each of those at its arrival.
Every other charge of a run comes from a send the shim answered, which the agent never sees, so the driver reads it from the daemon.
The daemon charges each of those as it charges the first: at the shim's acknowledgement it asks the agent whether it is streaming, the scripted agent says it is not, and the acknowledgement arms the wait for the turn again (`acked` in `internal/supervise/table.go`).

## What each row reads

| Read | Where it comes from |
| :--- | :--- |
| the counters | `budgets.promptFailures` and `budgets.promptRetires` of `GET /legion/v1/operator/claims?token=`, with the claim's `generation`, `session` and `failure`, read at a prompt's arrival before its answer, at each charge and while a turn runs, and compared exactly |
| a charge | the daemon's `supervise: acknowledged, and no turn started within the wait` record of the claim, held to the pending task's delivery and to `outcome` `no_turn_started`, and then the counters once the daemon has taken the acknowledgement of the send after it (the pending task's `deliveredAt` later than the record), which only the shim gave, since no prompt reached the agent; that decision follows the charge's, so the claim read there holds what the charge left, and the wait the acknowledgement arms holds every send back for its length, so an answer or a turn the driver signals there meets no send in flight |
| the processes | the agent's reported pid and its shim's: the old ones gone and the new ones running (`kill -0`, a zombie counted as gone), and the session the new process reports it resumed |
| a turn's attribution | the pending task's `ConfirmedAt` as the store holds it (`store.ReadClaim`), and the daemon's `supervise: a turn started` record, which names the delivery only for a start that takes the task |
| an answer | the daemon's `supervise: a prompt whose wait for its turn ran out was answered with no turn; nothing more is charged` and `supervise: the agent refused the prompt` records of the delivery, and no `supervise: a turn started` record of the claim where no turn may start |
| the end | the claim failed, and for two relaunch pacings after it no process started for the claim, no launcher started for its pod and no prompt arrived |

## The rows

Each row prints `== <row>`, what it read and `ok <row> (<s>s)` only after every checkpoint read what it is held to, or `FAIL <row> at <checkpoints> (<s>s)`.
A row records every checkpoint that reads another value, goes on with its sequence where the sequence can go on, and fails at its end naming each mismatch.
Each runs as a subtest of its own, so a row that fails does not keep the next from running.
Counters are written failures/retirements.

| Row | What it drives | Held to |
| :--- | :--- | :--- |
| `silent-retire` | a task delivered through `POST /legion/v1/operator/claims/<token>/deliver`, every prompt that reaches the agent answered `silent` | 0/0 at the send that reaches the agent, then 1/0 and 2/0 at the next two charges with no prompt reaching it; the old process and its shim gone and a new process resuming the same session; 0/1 at the send that reaches it, 1/1 and 2/1 at the next two charges; the claim failed with `failure.cause` `prompt_retires_exhausted` and `failure.attempts` 3 and 2, the process gone, and no process, launcher start or prompt within two relaunch pacings |
| `answer-between` | the send answered `silent`; after two charges, `no-turn-result`; the next send `silent`; after the retirement, the send `silent`, after one charge `no-turn-result`, the next send `silent` | 0/0, 1/0 and 2/0, the daemon's record that it took the result for the prompt's answer, then 0/0 at the next send on the same process, 1/0 and 2/0 at its charges, and only the third silent charge relaunching the session; 0/1, 1/1, the same record, then 0/1 at the next send on the same process, 1/1 and 2/1 at its charges, and the third silent charge failing the claim at the retirement bound; no turn started in the row |
| `task-turn-resets` | `silent` and three charges, the third a relaunch; the relaunch's send `silent`, and after its charge, `late-turn`; then a new task, `silent` | 1/1 at the relaunch's charge; while the turn runs, 0/0, the pending task confirmed and the start record naming the task's delivery; the new task at 0/0, 1/0 and 2/0 on one process, its third silent charge relaunching the same session, and 0/1 there with the claim not failed |
| `own-turn-resets` | `silent` and three charges, the third a relaunch; the relaunch's first send `refuse`d, which ends the shim's record, so no prompt of the task is outstanding, and, after the daemon's record of that refusal, `own-turn`; the task, sent again at the turn's end, `silent` | 0/1 after the refusal; while the turn runs, 0/0, the pending task unconfirmed and the start record naming no delivery; 0/0 at the send after the turn, 1/0 and 2/0 at its charges on one process, the third silent charge relaunching the same session, and 0/1 there with the claim not failed |

In `answer-between` the answer is the one the agent can give: every send of the task since the prompt it acknowledged was the shim's to answer, so the only prompt of the task the agent holds is that one, and its result is the answer.
In `task-turn-resets` the turn is that prompt's own, started past the wait for it; the daemon takes the start, which names no delivery, for the prompt still outstanding (`turnAnswers`, `turnByPrompt`).
Each of the two is signalled after a charge, in the wait the shim's acknowledgement armed, so no send is in flight when it lands.

A send that reaches the agent before the driver signals its own turn is refused first, and the driver reads its refusal record and 0/1 again before it signals.
A send that reached the daemon's wire between the last refusal and the turn's start would have the daemon take the turn for the task's; the confirmed task or the start record naming a delivery then fails `own-turn-resets` with that reason, and the row never passes on it.

## Prerequisites

It runs on a Linux host with `go`, `git`, `jj` 0.38 or later, `awk`, `python3` and `node`: the rig makes its issue workspace with `jj`, and the shim adopts the working copy for each issue's phase task with it; a role's `PATH` is the one its pod is told, the launcher's directory and then the image's, so where `node` or `jj` is in none of the image's directories, `/opt/legion/bin`, `/opt/omp/bin`, `/opt/codegraph/bin`, `/usr/local/bin`, `/usr/bin` and `/bin` (a GitHub-hosted runner keeps its `jj` outside them), the driver links the run's own into the adapter's own directory, which leads that `PATH`.
It needs no Oh My Pi and no bun.
`LEGION_TEST_PG_DSN` is required and names the PostgreSQL the daemon migrates and runs on, on a loopback host.
The run's work directory, the driver's `TMPDIR`, must be outside `/legion`, `/opt/legion` and `/var/run/legion`: the adapter moves every path under those, and the driver refuses to start where its own files would be one, so a Legion issue pod, whose `TMPDIR` is under `/legion`, does not run it.
A GitHub-hosted runner and a `builds` Job run it.

## Evidence

`SILENT_WORKER_STOPPED_EVIDENCE_DIR` (default a fresh directory under `TMPDIR`, kept and printed) keeps:

- `transcript.log` and `proof.log`, the run's and the driver's output;

- `daemon.log`, the daemon's own log;

- `launch-adapter/`, the adapter's redacted diff of every launch, one file per issue, role and generation;

- `agent-reports.json`, the scripted agent's every report, of a start, a prompt, a turn and a signal, with the driver's every answer.

## Measured duration

The whole job took 11 min 29 s measured on a GitHub-hosted runner, the proof 405 s of it, before the rows read one delivery id per task; each row still waits out as many charges as it did then.
Its row in `.github/e2e-scripts.json` gives it 30 minutes, and the driver runs under a 25-minute deadline.

## Negative controls

Each control changes one rule of the budgets in a disposable copy of the pushed head and runs the same script; the row named is built to fail at the observation named:

| Control | Row that fails |
| :--- | :--- |
| `answeredLive` charges the answered failure as a silent one instead of ending the run | `answer-between`: the send after the first answer reads 0/1 on a new process, not 0/0 on the same one |
| `answeredLive` also clears `PromptRetires` | `answer-between`: the send after the second answer reads 0/0, not 0/1, and the third silent charge after it relaunches instead of failing the claim |
| `answeredLive` keeps `PromptFailures` | `answer-between`: the send after the first answer reads 2/0, not 0/0, and its first charge retires the process |
| `Charges` returns false for `OutcomeNoTurnStarted` | `silent-retire`: the first run's two charges read 0/0, not 1/0 and 2/0, and the wait for the turn runs out again on the same process with no process started: no retirement and no relaunch |
| `beginTurn` and `confirmCarrying` keep `PromptFailures` | `task-turn-resets`: 1/0, not 0/0, while the turn runs, and the new task's send reads 1/0 and its second silent charge retires its process |
| `beginTurn` and `confirmCarrying` keep `PromptRetires` | `task-turn-resets`: 0/1, not 0/0, while the turn runs, and the new task's third silent charge fails the claim |
| `beginTurn` clears the counters only for a start that takes the task, `confirmCarrying`'s clearing kept | `own-turn-resets`: 0/1, not 0/0, while the own turn runs, and the third silent charge after it fails the claim at the retirement bound instead of relaunching it |
