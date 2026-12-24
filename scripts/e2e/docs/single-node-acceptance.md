# single-node-acceptance.sh

One Legion deployment on this box, of its own for each run, drives one real issue end to end:
a real daemon on the tmux runtime, a scratch Dispatch, the Envoy listener and NATS of [`packages/envoy/deploy/compose/single-node.compose.yml`](../../../packages/envoy/deploy/compose/single-node.compose.yml), real Oh My Pi agents, and the real GitHub test repository.
The same driver gives a slice's acceptance check both halves:
a run on a build of `main` shows the failure the slice fixes, and a run on the slice's heads shows it gone.

```sh
LEGION_E2E_MODEL_ROUTE=key-file LEGION_E2E_ANTHROPIC_KEY_FILE=<0600 file holding the gateway key> LEGION_E2E_MODEL_BASE_URL=<gateway base URL> \
SINGLE_NODE_REVIEW_APP_ID=<review App id> SINGLE_NODE_REVIEW_APP_SECRET=<its broker github-app secret> \
  bash scripts/e2e/single-node-acceptance.sh --scenario two-merges --expect two-merges --source <checkout of the build> [--kit <prebuilt binaries>]
# → "single-node acceptance two-merges: PASS (evidence: <dir>)", exit 0
```

**CI does not run this script.**
It runs on a devbox from the operator's own Oh My Pi session, whose `gh` is the proof human (`require_proof_human`, [`lib/workflow.sh`](lib/workflow.md#libworkflowsh)).
Run it in the foreground of that session, or as a service the session holds: each App's `token_command` asks the secrets broker as that session, and a run detached from it (`setsid nohup … &`) loses that identity and is refused.

## What is the run's own

Each run draws a project key of its own, `SN` and eight random characters; the shared runner's single-node `create` refuses one under which the test repository already holds a branch or a pull request, or whose branches or pull requests cannot be listed whole.
Every branch the run touches is one the shared runner's manifest owns for one of its issues ([`staging-run.ts`](staging-run.md)): `legion/<KEY>`, a task's branch, a later give of a task's name, and each of those with its `.join` branch.

Its Envoy listener and NATS are `single-node.compose.yml` of `--source`, under a compose project of the run's own (`docker compose -p legion-sna-<random>-<pid>`), with a file of the run's own beside it.
That file gives NATS, the bucket one-shot and the listener their ports, their container names and the run's own loopback address, adds `envoy_ci_state` (the bucket the GitHub webhook route opens) to the buckets made, gives the listener the image of `--source`'s commit, the webhook route and the review App as its verdict App, and gives NATS `cpus: 1` and `mem_limit: 512m` and the listener `cpus: 2` and `mem_limit: 1g`.
For `engine-events` only, the override mounts a rendered NATS configuration and the daemon receives the matching seed.
The address is one of `127.0.0.0/8` that [`packages/envoy/scripts/lib/nats-host.sh`](../../../packages/envoy/scripts/lib/nats-host.sh)'s `claim_nats_host` claims for the run, released at its teardown: NATS's `--addr` and health check, the buckets' and the listener's NATS URL, the listener's `ENVOY_LISTEN_HOST` and health check, and every URL the daemon, Dispatch and the relay reach them at.
The listener image is built from `--source`'s own `packages/envoy/docker/Dockerfile`, once per commit, as `legion-sna-envoy:<commit>`, and the run checks the image's revision label is that commit; a `--source` with changes no commit holds, an untracked file among them, is refused.
The image stays on the box after the run, as a build cache of that commit; remove one with `docker image rm legion-sna-envoy:<commit>`.
The ports are picked free on that address just before compose binds them, since compose takes no held socket, and no other stack binds there.

Its Postgres is a docker container of its own ([`lib/rig-services.sh`](lib/rig-services.md)'s `start_docker_postgres`), and its Dispatch, daemon, tmux server, state directory and Oh My Pi profile are under its work directory, every process carrying its mark (`LEGION_E2E_RUN`).
Each container's name ends in the driver's pid, which [`lib/leftovers.sh`](lib/leftovers.md) reads its owner from.
Nothing is shared with another run but the test repository, the secrets broker, and the operator's Rust toolchain and Cargo homes, which every pane gets as `RUSTUP_HOME` and `CARGO_HOME` (by default `~/.rustup` and `~/.cargo`, resolved before the daemon's `HOME` moves).

The daemon starts without the operator's own Oh My Pi session, Envoy, NATS, Dispatch, Legion and GitHub routing variables (`session_environment_names`, and `NATS_*`), which every pane would otherwise inherit from it; the driver keeps them, since its `gh` is the proof human.
An operator's `NATS_AUTH=broker` would make a pane trade an identity the rig does not issue. Only `engine-events` sets NATS permissions for its proof users; the other scenarios continue without credentials.
No process the run starts inherits an App credential: the two broker secrets and their read profiles, a review App key command or key, and every `*PRIVATE_KEY*` variable ([`lib/github-apps.sh`](lib/github-apps.md#libgithub-appssh)'s `app_credential_unsets`).

## The scenarios

- `two-merges` (Feature 3's case): three tasks, each with an implementer and a reviewer.
  `left` is marked `merges="true"`, so it merges by itself; `right` merges with `combine`; and `combine` needs both and, as a task that does not attest `left`, starts only once `left`'s merge is on the default branch.
  The plan so gives two merging tasks.
  `--expect refused` passes when the architect's `register_plan` answer is a refusal for the plan's merges ("tasks that merge"): the run on `main`, whose one-merge cap refuses it.
  The answer is read by [`lib/plan-answer.ts`](lib/plan-answer.md), the text of the legion tool's result to the `register_plan` call by its id, as the production rehearsal reads it.
  `--expect two-merges` passes when the plan registers, the issue reaches `done`, [`several-merges-judge.ts`](several-merges-judge.md) passes the run's records, and the same judge fails them with `left`'s merge taken out (the one-merge control): the run on Feature 3's heads.
  The issue carries a Verification document with one check after the merges, so its close waits for that check's pass.
  The run notes the daemon's writes as [`daemon-writes.ts`](daemon-writes.md) counts them, and judges nothing by them.

- `counter-control`: the counter's own controls on the live rig ([daemon-writes.md](daemon-writes.md#controls)), on one issue whose architect is told to register nothing.
- `engine-events`: set a scratch issue to `todo`, read the typed event with the daemon broker identity, and prove the daemon and monitor NATS users see the same event while the daemon user without the engine subscription is refused.

- [`architect-a2`](lib/architect-a2.md): one planned implementation step and one pull request to `main`.
  After the implementation report, the architect requests a retro and a merger, binds the pull request, and only then sends the merger permission.
  The merger records the agreed `after_merge` check only after Dispatch confirms the protected merge.
  Verified close must be refused before the merge and again after the merge while the check is pending.
  The proof removes the task terminal event from a second copy of the captured facts and requires the judge to fail on that copy.
  Run it with `bash scripts/e2e/engine-cases.sh architect-a2 --source CHECKOUT`.
  A2 is supported only on the rig until E16; do not set it on a production project.

- [`backlog-freeze`](engine-cases.md) measures the two live writers, one staying in a turn and one detached, on a stopped A2 issue whose pull request is waiting in a native queue. The kit is from the same candidate in both arms. The control rebuilds its Legion binary without the pane writer drain.

For `two-merges`, the plan is the issue's document `plan-md`, version 1, and the deployment's `instructions` tell the architect to register it unchanged and to stop on a refusal.
The design gate is off for every scenario, so `two-merges` needs no human answer to the architect's `register_gate`.
A run fails at once when the daemon gives up the architect's claim before it answers, and when the relay has ended before a runner call or ends while the runner waits, with the relay's last line.
A run whose plan registers fails when the issue does not reach `done` within 90 minutes, or when the listener took none of the relay's deliveries.

## Inputs

- `--source` names the Legion checkout whose daemon, Dispatch, listener and Oh My Pi plugins the run runs, whose `single-node.compose.yml` brings up its Envoy, and whose `.omp-pin` its panes run.
  The rig itself, the shared runner, the relay, the counter and the judge are this checkout's.

- `--kit`, optional, names prebuilt `legion` and `envoy-dispatch` (`-tags testhooks`) of `--source`; [`lib/built-from.sh`](lib/built-from.md) refuses binaries stamped with another commit or tree.
  Without it the run builds them from `--source`.
  The `engine-events` scenario also needs Go with `--kit` to build its grant renderer and probe from `--source`.

- The model route of the Oh My Pi agents, as [claude-backend-tmux.sh](claude-backend-tmux.md) takes it: `LEGION_E2E_MODEL_ROUTE` (`key-file`, or `gateway` with `LEGION_E2E_MODEL_GATEWAY_URL`), `LEGION_E2E_ANTHROPIC_KEY_FILE` and `LEGION_E2E_MODEL_BASE_URL`.
  The key reaches no argv and no pane's environment.

- The role Apps: both take their installation tokens from the secrets broker's `github-app` secrets through `token_command`, as a deployed daemon does ([docs/deployment.md](../../../docs/deployment.md)).
  The implement App defaults to the deployment's own (`lib/github-apps.sh`), or `SINGLE_NODE_IMPLEMENT_APP_ID` and `SINGLE_NODE_IMPLEMENT_APP_SECRET`.
  `two-merges` and `counter-control` also require a distinct review App (`SINGLE_NODE_REVIEW_APP_ID` and `SINGLE_NODE_REVIEW_APP_SECRET`). `engine-events` uses the implement App alone.
  The rig proves the selected Apps against GitHub before it writes anything.

- `SINGLE_NODE_REPOSITORY`, the test repository (`sjawhar/legion-smoke` by default), and `SINGLE_NODE_EVIDENCE_DIR`, the evidence directory (a fresh one under `TMPDIR` by default).

## What the run does

1. Starts Postgres, the Dispatch identity issuer, the Dispatch broker stand-in ([`lib/dispatch-broker.sh`](lib/dispatch-broker.md)), the compose project's NATS, buckets and listener, and Dispatch ([`lib/rig-services.sh`](lib/rig-services.md)'s `start_scratch_dispatch`).

2. Makes the project with the test repository as its default repository, installs `--source`'s `pi-envoy` and `pi-legion` into the run's profile, and starts the daemon with the keys every scratch rig's daemon takes (`scratch_legion_config`) and the run's App block.

3. Installs the counter's outbox audit in the daemon's store, before any issue exists.

4. Starts [`lib/github-relay.ts`](lib/github-relay.md), which posts the run's pull request and check run deliveries to the listener, since GitHub cannot reach a listener on one box.

5. Creates, starts, watches and captures the issue with the shared runner [`staging-run.ts`](staging-run.md) on its `single-node` target.

6. Judges the scenario's expectation and tears the run down.

## Evidence

The evidence directory holds `transcript.log` (every check and note), `build-info.txt` (the commit and digest of each binary), `relay.jsonl`, `logs/` (each service's log, the daemon's, the listener's, the compose project's and the listener image build's among them), `transcripts/` (every Oh My Pi session), `counter/<label>/` (what the counter read and decided) and `runs/<case>/`:
the runner's manifest, its capture under `snapshots/end/` (Dispatch's issue, events, steps, handoffs, the selected plan, the pull requests with their reviews and checks), `register-plan-answer.txt`, `agent-turns.txt` (each session's assistant turns), `judge.txt` and `judge-one-merge-control.txt`, `started-at`, `ended-at` and `cleanup.json`.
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
