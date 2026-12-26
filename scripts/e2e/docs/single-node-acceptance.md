# single-node-acceptance.sh

One Legion deployment on this box, of its own for each run, drives one real issue end to end:
a real daemon on the tmux runtime, a scratch Dispatch, the Envoy listener and NATS of [`packages/envoy/deploy/compose/single-node.compose.yml`](../../../packages/envoy/deploy/compose/single-node.compose.yml), real Oh My Pi agents, and the real GitHub test repository.
The same driver gives a slice's acceptance check both halves:
a run on a build of `main` shows the failure the slice fixes, and a run on the slice's heads shows it gone.

```sh
env LEGION_E2E_MODEL_ROUTE=key-file LEGION_E2E_ANTHROPIC_KEY_FILE="$model_key_file" \
  LEGION_E2E_MODEL_BASE_URL="$model_base_url" \
  SINGLE_NODE_REVIEW_APP_ID="$review_app_id" SINGLE_NODE_REVIEW_APP_SECRET="$review_app_profile" \
  bash scripts/e2e/single-node-acceptance.sh --scenario two-merges --expect refused --source "$baseline"

env LEGION_E2E_MODEL_ROUTE=key-file LEGION_E2E_ANTHROPIC_KEY_FILE="$model_key_file" \
  LEGION_E2E_MODEL_BASE_URL="$model_base_url" \
  SINGLE_NODE_REVIEW_APP_ID="$review_app_id" SINGLE_NODE_REVIEW_APP_SECRET="$review_app_profile" \
  bash scripts/e2e/single-node-acceptance.sh --scenario two-merges --expect two-merges --source "$candidate"
```

**CI does not run this script.**
It runs on a devbox from the operator's own Oh My Pi session, whose `gh` is the proof human (`require_proof_human`, [`lib/workflow.sh`](lib/workflow.md#libworkflowsh)).
Run it in the foreground of that session, or as a service the session holds: each App's `token_command` asks the secrets broker as that session, and a run detached from it (`setsid nohup … &`) loses that identity and is refused.

## What is the run's own

Each run draws a project key of its own, `SN` and eight random characters; the shared runner's single-node `create` refuses one under which the test repository already holds a branch or a pull request, or whose branches or pull requests cannot be listed whole.
Every branch the run touches is one the shared runner's manifest owns for one of its issues ([`staging-run.ts`](staging-run.md)): `legion/<KEY>`, a task's branch, a later give of a task's name, and each of those with its `.join` branch.

Its Envoy listener and NATS are `single-node.compose.yml` of `--source`, under a compose project of the run's own (`docker compose -p legion-sna-<random>-<pid>`), with a file of the run's own beside it.
That file gives NATS, the bucket one-shot and the listener their ports, their container names and the run's own loopback address, adds `envoy_ci_state` (the bucket the GitHub webhook route opens) to the buckets made, gives the listener the image of `--source`'s commit, the webhook route and the review App as its verdict App, and gives NATS `cpus: 1` and `mem_limit: 512m` and the listener `cpus: 2` and `mem_limit: 1g`.
The address is one of `127.0.0.0/8` that [`packages/envoy/scripts/lib/nats-host.sh`](../../../packages/envoy/scripts/lib/nats-host.sh)'s `claim_nats_host` claims for the run, released at its teardown: NATS's `--addr` and health check, the buckets' and the listener's NATS URL, the listener's `ENVOY_LISTEN_HOST` and health check, and every URL the daemon, Dispatch and the relay reach them at.
The listener image is built from `--source`'s own `packages/envoy/docker/Dockerfile`, once per commit, as `legion-sna-envoy:<commit>`, and the run checks the image's revision label is that commit; a `--source` with changes no commit holds, an untracked file among them, is refused.
The image stays on the box after the run, as a build cache of that commit; remove one with `docker image rm legion-sna-envoy:<commit>`.
The ports are picked free on that address just before compose binds them, since compose takes no held socket, and no other stack binds there.

Its Postgres is a docker container of its own ([`lib/rig-services.sh`](lib/rig-services.md)'s `start_docker_postgres`), and its Dispatch, daemon, tmux server, state directory and Oh My Pi profile are under its work directory, every process carrying its mark (`LEGION_E2E_RUN`).
Each container's name ends in the driver's pid, which [`lib/leftovers.sh`](lib/leftovers.md) reads its owner from.
Nothing is shared with another run but the test repository, the secrets broker, and the operator's Rust toolchain and Cargo homes, which every pane gets as `RUSTUP_HOME` and `CARGO_HOME` (by default `~/.rustup` and `~/.cargo`, resolved before the daemon's `HOME` moves).

The daemon starts without the operator's own Oh My Pi session, Envoy, NATS, Dispatch, Legion and GitHub routing variables (`session_environment_names`, and `NATS_*`), which every pane would otherwise inherit from it; the driver keeps them, since its `gh` is the proof human.
An operator's `NATS_AUTH=broker` in a pane has the agent's plugin trade a machine identity the rig's broker does not prove, and the agent exits at its first turn; the rig's NATS takes no credential.
The daemon and Dispatch starts strip the inherited role App secrets, read profiles and review App key variables with [`app_credential_unsets`](lib/github-apps.md#libgithub-appssh).
Green creates a disposable App key for only scratch Dispatch and passes it through its startup environment, never in an argument or the evidence directory.

## The scenarios

- `two-merges`: `left` and `right` have no plan dependency on one another.
  Each independently changes one file, gets reviewed and merges its own pull request into the repository's default branch.
  The fixture keeps the right implementation step open until left merges and Dispatch records the start of `follow`.
  `follow` needs only `left`; after left merges, it reads left's delivered file without writing a commit or opening a pull request.
  `--expect refused` passes when the real architect's `register_plan` refuses the two merging tasks and no plan is selected.
  [`lib/plan-answer.ts`](lib/plan-answer.md) reads the result of the architect's own tool call.
  In `--expect two-merges`, the driver then signals and reaps only the original daemon process.
  It reuses the same binary, configuration, Postgres database, NATS JetStream and Envoy listener.
  The port keeper holds the same daemon socket throughout.
  The driver releases the right implementation handoff only after the new process owns that socket and answers `/healthz`.
  [`several-merges-judge.ts`](several-merges-judge.md) confirms the two merges, the dependent start, the restart, the required checks and the automatic close.
  The driver also runs the judge with one merge omitted from the same evidence and requires it to reject the result for seeing one merge.
  The run notes the daemon's writes as [`daemon-writes.ts`](daemon-writes.md) counts them, and judges nothing by them.

- `own-worktree`: verification check `v-own-worktree` ([`lib/own-worktree-rig.sh`](../lib/own-worktree-rig.sh)), on a plan of task-form tasks: `a` an implementer with no `workspace`, `t` a tester and `r` a reviewer with `issue`, `b` an implementer with `worktree`, `c` a tester of `b` with `issue`, and `j`, the joiner that needs them all and merges.
  Scratch Dispatch starts with `DISPATCH_TEST_HOOKS=1 DISPATCH_TEST_CREATE_STAGED=1`, since a Dispatch below block schema version 24 creates `workspace` only then, and the daemon starts with `GIT_TRACE2_EVENT` naming `git-trace2.jsonl` in the evidence directory.
  `--expect refused` adds `d`, an implementer with `pod`: the tmux daemon must refuse it at registration, naming `d` and its pod, and select no plan.
  `--expect placed` runs the plan without `d`.
  Files under `$LEGION_E2E_RUN` time the agents: `a` writes ticks into the issue's copy in its own turn and from a background job, `t`, `r` and `b` wait, and `c` fails `b`'s first attempt.
  The driver ends `t`'s and `r`'s processes while `a`'s turn writes, and `t`'s again while only the background job writes, so each attach is a relaunch of the same attempt; it records the tick counts, the issue copy's head, branch and edited file around each attach, and each attach's window.
  It then uploads plan-md version 2, which moves `b` to `issue`, lets the architect register it, ends `b`'s process, and records `b`'s relaunch and its next attempt.
  Each process's directory is read from its tmux pane, through the launch the daemon recorded for its task (`task_agent_launches`).
  [`lib/own-worktree-judge.py`](../lib/own-worktree-judge.py) judges the run; a second judgement adds a `git status` the driver ran in the first attach window from no agent's process, and must reject `forbidden-trace`.

- `counter-control`: [the counter's controls on the live rig](daemon-writes.md#controls).
  The idle issue shows the difference between no observation and observed zero.
  A separate issue supplies a disposable pull request for the role and daemon review writes;
  a source without the daemon review route uses its branch creation on admission instead.

In `two-merges` and the review control, the plan is the issue's document `plan-md`, version 1, and the deployment's `instructions` tell the architect to register it unchanged.
The design gate is off, so `register_gate` opens the issue's work at once.
The driver fails when the relay has ended before a runner call or ends while the runner waits, with the relay's last line.
`two-merges` also fails if the architect's claim fails before its plan answer.
The positive run requires `done` within 90 minutes and listener receipts for both GitHub merges.

## Inputs

- `--source` names the Legion checkout whose daemon, Dispatch, listener and Oh My Pi plugins the run runs, whose `single-node.compose.yml` brings up its Envoy, and whose `.omp-pin` its panes run.
  The rig itself, the shared runner, the relay, the counter and the judge are this checkout's.

- `--kit`, optional, names prebuilt `legion`, its sibling `legiond` if `--source` has `packages/daemon/cmd/legiond`, and `envoy-dispatch` (`-tags testhooks`).
  [`lib/built-from.sh`](lib/built-from.md) refuses binaries stamped with another commit or tree.
  Without it the run builds them from `--source`.

- The `bun` first on `PATH`, which must be the Bun release this checkout's `.bun-version` pins: the run starts the fake secrets broker on it, and refuses another release by name ([`pinned_bun`](lib/rig.md)).

- The model route of the Oh My Pi agents, as [claude-backend-tmux.sh](claude-backend-tmux.md) takes it: `LEGION_E2E_MODEL_ROUTE` (`key-file`, or `gateway` with `LEGION_E2E_MODEL_GATEWAY_URL`), `LEGION_E2E_ANTHROPIC_KEY_FILE` and `LEGION_E2E_MODEL_BASE_URL`.
  The key reaches no argv and no pane's environment.

- The role Apps: both take their installation tokens from the secrets broker's `github-app` secrets through `token_command`, as a deployed daemon does ([docs/deployment.md](../../../docs/deployment.md)).
  The implement App defaults to the deployment's own (`lib/github-apps.sh`), or `SINGLE_NODE_IMPLEMENT_APP_ID` and `SINGLE_NODE_IMPLEMENT_APP_SECRET`.
  `SINGLE_NODE_REVIEW_APP_ID` and `SINGLE_NODE_REVIEW_APP_SECRET` name the review App, which must be another App: GitHub refuses an App's approval of a pull request that App opened.
  Each App is proved against GitHub before the run writes anything (`read_app_logins`).

- Green only: OpenSSL and the implement App's direct broker read profile (`SINGLE_NODE_IMPLEMENT_APP_SECRET` with `_READ` appended), narrowed to the test repository.
  The [loopback App adapter](lib/single-node-dispatch-github.md) uses that token for real GitHub reads for scratch Dispatch's delivery intake and check comparisons.
  It does not require a live App private key, and it forwards no write.

- `SINGLE_NODE_REPOSITORY`, the test repository (`sjawhar/legion-smoke` by default), and `SINGLE_NODE_EVIDENCE_DIR`, the evidence directory (a fresh one under `TMPDIR` by default).

## What the run does

1. Starts Postgres, the Dispatch identity issuer, the Dispatch broker stand-in ([`lib/dispatch-broker.sh`](lib/dispatch-broker.md)), the compose project's NATS, buckets and listener, and Dispatch ([`lib/rig-services.sh`](lib/rig-services.md)'s `start_scratch_dispatch`).

2. Makes the project with the test repository as its default repository, installs `--source`'s `pi-envoy` and `pi-legion` into the run's profile, and starts the daemon with the keys every scratch rig's daemon takes (`scratch_legion_config`) and the run's App block.

3. Installs the counter's outbox audit in the daemon's store, before any issue exists.

4. Starts [`lib/github-relay.ts`](lib/github-relay.md), which posts the run's pull request and check run deliveries to the listener, since GitHub cannot reach a listener on one box.
   For `--expect two-merges`, read the installation through scratch Dispatch before creating the issue:
   Dispatch must see the fixture repository and not see the foreign repository used by the control.

5. Creates, starts, watches and captures the issue with the shared runner [`staging-run.ts`](staging-run.md) on its `single-node` target.

6. Judges the scenario's expectation and tears the run down.

## Evidence

The evidence directory holds `transcript.log` (every check and note), `build-info.txt` (the commit and digest of each binary), `relay.jsonl`, `logs/` (each service's log, the daemon's, the listener's, the compose project's and the listener image build's among them), `transcripts/` (every Oh My Pi session), `counter/<label>/` (what the counter read and decided) and `runs/<case>/`:
the runner's manifest, its capture under `snapshots/end/` (Dispatch's issue, events, steps, handoffs, the selected plan, the pull requests with their reviews and checks), `register-plan-answer.txt`, `agent-turns.txt` (each session's assistant turns), `judge.txt` and `judge-one-merge-control.txt`, `started-at`, `ended-at` and `cleanup.json`.
The positive `two-merges` run also holds `daemon-restart.json`, with the first pull request's GitHub merge time, the old and new process IDs, the kept port, and the times the daemon stopped, started and answered `/healthz`.
The final pull request capture supplies both GitHub merge timestamps; `judge.txt` shows both alongside the restart.
Keep the transcripts private; share reviewed excerpts.

## Teardown

One teardown runs once, from the run's last step or its `EXIT` trap, and a stop signal (`TERM`, `INT`, `HUP`) reaches it at once, also during the runner's 90-minute watch, which runs in the background while the script waits on it.
It stops what can write to the test repository first: the relay, the daemon, and every pane by its process group, so an agent's `git push` in flight ends before the GitHub read-back.
A pane list that fails while the run's tmux server still answers, or a pane group that survives `KILL`, fails the teardown.
If the run stopped while it waited on a runner command, it ends that runner and takes the lock the runner held in its run directory, which a runner ended by a signal leaves behind; a runner that survives `KILL` fails the teardown.
It then runs the shared runner's cleanup of each issue, which closes the pull requests and deletes the branches that issue's manifest owns and refuses any other, and reads back that GitHub holds none of the issue's branches and that each of its pull requests is closed.
Where a cleanup failed and wrote no record, the read-back takes the issue and its pull requests from the runner's manifest, so the objects left behind are named.
It then stops Dispatch and the other services by their recorded pids and sweeps every process carrying the run's mark, and reads GitHub back again: a command an agent ran in a session of its own ([`lib/own-group.md`](lib/own-group.md)) outlives its pane's group until the sweep, so a write it made after the first read-back shows only now, named.
It then takes the compose project down with its volume and the bucket image compose built for it (`down -v --rmi local`) and reads back that docker holds none of its containers, volumes and images, removes the Postgres container by the id docker answered, reading that back too, and releases the run's loopback address.
A create docker answered no id for, a Postgres `docker run` or a compose `up` cut off or failed before it answered, fails the teardown with its outcome unknown after the removal is tried: docker may still be making it, so its absence proves nothing.
A cleanup, a list, a read or a removal that fails fails the run: a passing run prints its `PASS` line only after the whole teardown held.
The script's shell is a child subreaper ([`lib/subreaper.sh`](lib/subreaper.md)), so the sweep passes another session's process whose environment it cannot read by its line of parents.
A line that changes under the sweep, such as a short test binary of another session whose parent exits during the read, reads as one that may carry the run's mark; the sweep is tried three times, 10 s apart, and only a third failure fails the run, since a process of the run that cannot be read stays and fails each try.
A run that passed removes its work directory.
