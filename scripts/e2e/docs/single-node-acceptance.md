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

env LEGION_E2E_MODEL_ROUTE=key-file LEGION_E2E_ANTHROPIC_KEY_FILE="$model_key_file" \
  LEGION_E2E_MODEL_BASE_URL="$model_base_url" \
  SINGLE_NODE_REVIEW_APP_ID="$review_app_id" SINGLE_NODE_REVIEW_APP_SECRET="$review_app_profile" \
  bash scripts/e2e/single-node-acceptance.sh --scenario tree-stop --source "$candidate" [--control child-left-running]
# → "tree-stop: PASS (evidence: <dir>)", exit 0; with the control, "tree-stop: FAIL …", exit 1
```

On the proxy route, from an agent session's pod with Docker and a `gh` of the proof human, the run takes neither review input:

```sh
env LEGION_E2E_MODEL_ROUTE=key-file LEGION_E2E_ANTHROPIC_KEY_FILE="$model_key_file" \
  LEGION_E2E_MODEL_BASE_URL="$model_base_url" \
  bash scripts/e2e/single-node-acceptance.sh --scenario two-merges --expect refused --source "$baseline"

env LEGION_E2E_MODEL_ROUTE=key-file LEGION_E2E_ANTHROPIC_KEY_FILE="$model_key_file" \
  LEGION_E2E_MODEL_BASE_URL="$model_base_url" \
  bash scripts/e2e/single-node-acceptance.sh --scenario two-merges --expect two-merges --source "$candidate"
```

**CI does not run this script.**
The broker route runs on a devbox from the operator's own Oh My Pi session, whose `gh` is the proof human (`require_proof_human`, [`lib/workflow.sh`](lib/workflow.md#libworkflowsh)).
Run it in the foreground of that session, or as a service the session holds: each App's `token_command` asks the secrets broker as that session, and a run detached from it (`setsid nohup … &`) loses that identity and is refused.
The proxy route runs from an agent session's pod with Docker and a `gh` of the proof human ([The GitHub route](#the-github-route)).
It needs three things there: the pod's own broker identity, which the daemon keeps; a local Docker with `docker compose` that shares the pod's network; and a `gh` that acts as the proof human, which `require_proof_human` checks.
This script reads no `LEGION_E2E_PROOF_HUMAN_SECRET`, so a pod whose `gh` acts as its own role App is refused.
Every run, on either route, also needs the NATS CLI for `--expect two-merges`, and native `gh`, `jj`, `tmux` and `bun` on `PATH` or pinned by mise (`real_bin_path`, [`lib/rig.sh`](lib/rig.md)).
An operator's session keeps its broker session in the Envoy and Dispatch variables the daemon starts without, so there the airlock would refuse the daemon's GitHub calls.

## What is the run's own

Each run draws a project key of its own, `SN` and eight random characters; the shared runner's single-node `create` refuses one under which the test repository already holds a branch or a pull request, or whose branches or pull requests cannot be listed whole.
Every branch the run touches is one the shared runner's manifest owns for one of its issues ([`staging-run.ts`](staging-run.md)): `legion/<KEY>`, a task's branch, a later give of a task's name, and each of those with its `.join` branch.

Its Envoy listener and NATS are `single-node.compose.yml` of `--source`, under a compose project of the run's own (`docker compose -p legion-sna-<random>-<pid>`), with a file of the run's own beside it.
That file gives NATS, the bucket one-shot and the listener their ports, their container names and the run's own loopback address, adds `envoy_ci_state` (the bucket the GitHub webhook route opens) to the buckets made, gives the listener the image of `--source`'s commit, the webhook route and the route's verdict App (the review App on the broker route, the implement App on the proxy route), and gives NATS `cpus: 1` and `mem_limit: 512m` and the listener `cpus: 2` and `mem_limit: 1g`.
The address is one of `127.0.0.0/8` that [`packages/envoy/scripts/lib/nats-host.sh`](../../../packages/envoy/scripts/lib/nats-host.sh)'s `claim_nats_host` claims for the run, released at its teardown: NATS's `--addr` and health check, the buckets' and the listener's NATS URL, the listener's `ENVOY_LISTEN_HOST` and health check, and every URL the daemon, Dispatch and the relay reach them at.
The listener image is built from `--source`'s own `packages/envoy/docker/Dockerfile`, once per commit, as `legion-sna-envoy:<commit>`, and the run checks the image's revision label is that commit; a `--source` with changes no commit holds, an untracked file among them, is refused.
The image stays on the box after the run, as a build cache of that commit; remove one with `docker image rm legion-sna-envoy:<commit>`.
The ports are picked free on that address just before compose binds them, since compose takes no held socket, and no other stack binds there.

Its Postgres is a docker container of its own ([`lib/rig-services.sh`](lib/rig-services.md)'s `start_docker_postgres`), and its Dispatch, daemon, tmux server, state directory and Oh My Pi profile are under its work directory, every process carrying its mark (`LEGION_E2E_RUN`).
The Postgres container publishes no host port: the run reaches it at its address on Docker's default bridge network, so the run needs a Docker that shares this machine's network, a rootful Docker on this Linux machine, and refuses a `DOCKER_HOST`, or with none set the current Docker context's endpoint, that is not a local socket.
Each container's name ends in the driver's pid, which [`lib/leftovers.sh`](lib/leftovers.md) reads its owner from.
The run asks once whether a Docker daemon answers ([`choose_rig_backend`](lib/rig-services.md)) and refuses to start where none does within `rig_docker_wait`, since its Postgres, NATS and listener are containers.
Each later Docker call goes through `rig_docker` and ends at its bound: the Postgres container's start at `rig_service_wait`, the compose project's `up` at `rig_service_wait` plus `rig_docker_wait`, its `down` at `rig_service_wait`, the listener image's build at `rig_build_wait`, and every other call at `rig_docker_wait`.
A compose `up` that its bound ends leaves whether docker still makes its containers unknown, and the teardown says so.
The listener image is built only when docker answers that it has no such image; any other failure to read the image refuses the run.
Nothing is shared with another run but the test repository, the secrets broker, and the operator's Rust toolchain and Cargo homes, which every pane gets as `RUSTUP_HOME` and `CARGO_HOME` (by default `~/.rustup` and `~/.cargo`, resolved before the daemon's `HOME` moves).

The daemon starts without the operator's own Oh My Pi session, Envoy, NATS, Dispatch, Legion and GitHub routing variables (`session_environment_names`, and `NATS_*`), which every pane would otherwise inherit from it; the driver keeps them, since its `gh` is the proof human.
An operator's `NATS_AUTH=broker` in a pane has the agent's plugin trade a machine identity the rig's broker does not prove, and the agent exits at its first turn; the rig's NATS takes no credential.
The daemon and Dispatch starts strip the inherited role App secrets, read profiles and review App key variables with [`app_credential_unsets`](lib/github-apps.md#libgithub-appssh).
Green creates a disposable App key for only scratch Dispatch and passes it through its startup environment, never in an argument or the evidence directory.

In `v-forward-judge` and `v-own-work`, the daemon uses the native Oh My Pi executable from the subject's `.omp-pin`.
The run strips the caller's `LEGION_OMP_PATH` launcher override so the pane keeps the key the daemon registered for it.

The `v-forward-judge` and `v-own-work` scenarios route key-file inference through a loopback proxy to the managed gateway.
`model-attempts.jsonl` records each Anthropic Messages or OpenAI Responses request as it arrives and records its outcome separately under the same request ID.
An SDK retry count greater than zero identifies a retry, and `null` means the client supplied no usable count.
The records omit request bodies, response bodies, query parameters and credentials.

## The scenarios

- `two-merges`: `left` and `right` have no plan dependency on one another.
  Each is an `implementer` task with `merges="true"` that independently changes one file, and `left-review` and `right-review`, `reviewer` tasks that each need and attest one of them, review it before it merges its own pull request into the repository's default branch.
  The fixture keeps the right implementation step open until left merges and Dispatch records the start of `follow`.
  `follow` is a `follow-check` task (the plan's `plan_role`) with `merges="false"` that needs only `left`; after left merges, it reads left's delivered file without writing a commit or opening a pull request.
  Dispatch's steps read names each merge and retro run by the generated task it serves, `generated/<role>/<generation>/<block_id>`, whose block id ends `#<task>@<version>`; the driver and the judge read the task from it.
  `--expect refused` passes when the real architect's `register_plan` refuses the two merging tasks and no plan is selected.
  It is the control of a release that refuses two merging tasks, which predates the task model and reads only positional plans, so its plan gives the same work in positional form (`left` and `right` each `implementer reviewer` with `merges`, and `follow` `follow-check`).
  [`lib/plan-answer.ts`](lib/plan-answer.md) reads the result of the architect's own tool call.
  In `--expect two-merges`, the driver then signals and reaps only the original daemon process.
  It reuses the same binary, configuration, Postgres database, NATS JetStream and Envoy listener.
  The port keeper holds the same daemon socket throughout.
  The driver releases the right implementation handoff only after the new process owns that socket and answers `/healthz`.
  [`several-merges-judge.ts`](several-merges-judge.md) confirms the two merges, the dependent start, the restart, the required checks and the automatic close.
  It reads the panes' Oh My Pi session files under the profile's `agent/sessions` to learn when the right worker began, since a step's `started_at` is the time of its grant.
  The driver also runs the judge with one merge omitted from the same evidence and requires it to reject the result for seeing one merge.
  The run notes the daemon's writes as [`daemon-writes.ts`](daemon-writes.md) counts them, and judges nothing by them.

- `counter-control`: [the counter's controls on the live rig](daemon-writes.md#controls).
  The idle issue shows the difference between no observation and observed zero.
  A separate issue supplies a disposable pull request for the role and daemon review writes, on a source whose `legion` tool still has `submit_review`;
  a source without the daemon review route uses its branch creation on admission instead.
  A source of the task model has neither: its run shows UNKNOWN and ZERO, then fails `control-positive` as UNKNOWN, since it counted no daemon write.

- `tree-stop`: a person's move of a child out from under a root, followed by the late first delivery of the event that first put it there, must leave the child out of that root's stop.
  [The tree-stop scenario](#the-tree-stop-scenario) says how the run shows it.

In `two-merges` and the review control, the plan is the issue's document `plan-md`, version 1: in task form for `--expect two-merges`, and in positional form for `--expect refused` and the review control; the deployment's `instructions` tell the architect to register it unchanged.
The design gate is off, so the issue's work needs no approval, and Dispatch reads the approval of the issue's documents itself, so there is nothing to register.
The driver fails when the relay has ended before a runner call or ends while the runner waits, with the relay's last line.
`two-merges` also fails if the architect's claim fails before its plan answer.
The positive run requires `done` within 90 minutes and listener receipts for both GitHub merges.

## The tree-stop scenario

The run makes three issues with the shared runner: the roots P and Q, and C, which the rig's person (`dispatch_human`) puts under P before any of them starts.
It stops the daemon before that move and starts it again after, so no consumer takes Dispatch's `issue.updated` of it, and takes that message out of the stream while the daemon is down ([`lib/tree-stop-events.ts`](lib/tree-stop-events.md) `withhold`), which proves it is held by the stream's own answer that the sequence is gone.
C still reaches the daemon under P, since every Dispatch issue event carries the issue's parent and the person's start of C comes next.
In this scenario the daemon's `admission_cap` is 3, so P, C and Q can each hold a slot, and the deployment's `instructions` tell every role to stand by: no plan, no write to any repository and no change to any issue.

The run starts P, then C, then Q, and waits for a live session of each.
The runner starts P and Q; the person starts C (status `todo` and the `legion` label), since Dispatch takes that change of a child in a Legion tree from a person and refuses it from an agent session other than the tree's architect, such as the runner's (`STATUS_WRITE_NOT_PERMITTED`).
The person then moves C from under P to under Q, and the run waits for the daemon's Dispatch durable consumer to acknowledge Dispatch's `issue.updated` of that move.
It restarts the daemon on its kept port, waits for it to answer `/healthz`, and waits for a live session of C on the new daemon.
It then stores the held `issue.updated` that put C under P back on the stream (`deliver`), which reaches the daemon for the first time after C's move to Q.
It waits up to 300 s for the daemon's consumer to acknowledge that event and up to 60 s more for the daemon's store to hold it as applied, since an event intake acknowledged as a duplicate of an applied one never reaches the workflow.
It waits up to 600 s for a live session of P, records the live sessions of P and of C, and the person moves P to backlog.

A session is live when the daemon's claim list (`legion claims list`) shows its claim `running` with that session and no `processGone`, and its tmux pane holds a process that is not a zombie.
The CLI states its own contract, so the daemon answers each claim in the claim words, and `running` is a claim that is ready, working or idle.
A session has ended when its claim is not `running` and its pane holds no live process.
The observations, each read from the rig:

- P's stop: every session of P that was live before the stop has ended within 300 s of the backlog move, read from the claim list and the panes every 3 s;

- C keeps running: each session of C that was live before the stop is still live, with the same session, at every read until 60 s after the last of P's sessions ended;

- Dispatch shows C under Q after the stop.

The run reads no catalog of the daemon's database: the tree tables, the tree columns of `issues` and `claims` and the tree write fence are part of this daemon's store, and the scenario checks what the daemon does, not what its store holds.

The run prints `tree-stop: PASS` only when every observation held, and only once its teardown held.
It prints `tree-stop: FAIL C stopped after P's stop: …` when a session of C ended, and `tree-stop: FAIL …` naming each other observation that failed.
It prints `tree-stop: UNKNOWN …` naming what it did not observe: no session of P ended, P never reached backlog, no session of P or of C was live before the stop, the daemon had already applied the held event so its delivery would be a duplicate, the daemon's consumer did not acknowledge the late event, the daemon applied no fact of it, or the run ended at a step before its verdict.
A FAIL or an UNKNOWN exits non-zero.

`--control child-left-running` runs the same scenario but counts C's sessions among the sessions P's stop must end, as if the stop had left one of P's own children running.
A daemon that keeps C running under Q leaves those sessions live, so the run must print `tree-stop: FAIL … stayed live past 300s (--control child-left-running counts C's sessions among them)`.
Any other verdict under the control means the run did not show that its read of P's sessions tells a live session from an ended one.
The scenario's control as a whole is a scratch build: a commit on the head, on a branch of its own since `--source` must hold no uncommitted change, whose daemon puts C back under P when the late `issue.updated` comes, though it already applied C's move to Q.
`--scenario tree-stop --source <checkout of that commit>` must print `tree-stop: FAIL C stopped after P's stop: …`.

## The GitHub route

The run takes the broker route where `SINGLE_NODE_REVIEW_APP_ID` and `SINGLE_NODE_REVIEW_APP_SECRET` are both set, and the proxy route where neither is (`read_github_route`).
On the broker route the review role acts as a second App, through the broker's release of that App's `github-app` secret, as on a devbox.
The proxy route is for a pod whose secrets broker serves no review App, such as an agent session's: both roles act as the implement App, and `legion.yaml`'s `github_apps` names that App alone with `one_app_for_both_roles: true`.

The proxy route defaults to the Airlock transport.
Each role's `token_command` ([`write_github_apps --proxy`](lib/github-apps.md#libgithub-appssh)) runs `agent-secrets GITHUB_WRITE`, or `GITHUB_READ` for a read-only request, narrowed to the test repository.
The daemon and its panes hold placeholders, which the secrets broker's Airlock proxy replaces with a token.
The daemon runs inside one `agent-secrets GITHUB_WRITE --target <repository>` run of just under six hours ([`lib/airlock.sh`](lib/airlock.md#libairlocksh)).
Inside that run the run's certificate bundle is copied to `airlock-bundle.pem` in the work directory, which every pane gets as `GIT_SSL_CAINFO`.
The daemon's trade with the Dispatch broker stand-in is set inside that run too, so the airlock run itself asks the real broker.
The project's settings carry `review_on_github: comment`, since GitHub refuses an App's approval of its own pull request, so each review the daemon posts to GitHub is a comment.
The listener's verdict App is the implement App, which writes the `legion-verdict` check run on this route.
Scratch Dispatch's adapter reads GitHub inside an `agent-secrets GITHUB_READ --target <repository>` run of its own.
Each time the daemon serves, at its start and after each restart, the run reads the end of the daemon's grant (`airlock_grant_end`) and starts a guard (`airlock_guard`).
The guard ends the daemon and its tmux server five minutes before that end, or at the first airlock refusal in the daemon's log, and writes why to `pane-endpoint-violation.txt` in the evidence directory.
A refusal is any proxy answer `airlock: <reason> (answer <id>)`, the words `placeholder after the swap`, or a refused `CONNECT`, which Go's HTTP client reports as `Proxy Authentication Required` and curl, and so `git`, as `CONNECT tunnel failed, response 407`; an `airlock:` answer without an answer id asks the caller to make the call again and is no refusal.
The next runner call or wait of the run then ends it with `ABORT`, naming why; so does a runner call that ends after the guard wrote why, and a run that reaches its end with that file not empty ends with `ABORT`, not `PASS`.
A `tree-stop` verdict after the guard fired is `UNKNOWN`.
Before each deliberate stop of the daemon the run ends the guard, and the guard of each new daemon watches the earliest end of all the daemons' grants, since a pane that a new daemon adopts keeps the proxy settings it started with.
The run's notes name each role's App by its login and id, and the route's broker profiles (`note_github_route`).

Set `SINGLE_NODE_PROXY_TRANSPORT=release` when a build-service pod can read installation token releases from `agent-secrets` and reach GitHub directly.
The device running the rehearsal must have no HTTPS or all-protocol proxy configured for this transport.
The daemon reads `LEGION_IMPLEMENT_APP` for writes and `LEGION_IMPLEMENT_APP_READ` for reads, each scoped to the test repository.
Each command returns the installation's token and expiry, which the daemon uses to renew its lease.
Scratch Dispatch uses the same read profile and renews its own lease through the loopback adapter.
In the pod, the driver's `gh` uses the proof human's credential, and mise's `gh` path resolves to the native client that the daemon and its workers use with their own App tokens.
Both transports use the implement App for both roles and set `review_on_github: comment` for runs that may reach a review.

The historical `--expect refused` control uses the same App but leaves `review_on_github` at the source release's default.
The releases that refuse two separately merging tasks also refuse `review_on_github: comment` at startup.
The control requires `register_plan` to refuse the plan, Dispatch to leave it unselected, and GitHub to show no pull requests for the run's branches.

With `--expect two-merges`, the driver judges Dispatch's steps, the merges and the required checks.
On the proxy route no GitHub review decides a round, so a run there also fails unless GitHub shows a `COMMENT` review by the review role's App with a body that is not blank on each of the two merged pull requests (`proxy_comment_reviews`); a reply in a review thread is a `COMMENT` review with an empty body, so it does not count.
The counter's controls attribute each review write by its records, and both of their reviews are comments.
`tree-stop` writes nothing to GitHub, and `relay-control` starts no daemon.

What the proxy route does not prove: the reviewer acts under the implementer's identity, so no check of this run shows a separate reviewer identity on GitHub.
A run that must show the review App acting as itself takes the broker route.

## Inputs

- `--source` names the Legion checkout whose daemon, Dispatch, listener and Oh My Pi plugins the run runs, whose `single-node.compose.yml` brings up its Envoy, and whose `.omp-pin` its panes run.
  The rig itself, the shared runner, the relay, the counter and the judge are this checkout's.

- `--kit`, optional, names prebuilt `legion`, its sibling `legiond` if `--source` has `packages/daemon/cmd/legiond`, and `envoy-dispatch` (`-tags testhooks`).
  [`lib/built-from.sh`](lib/built-from.md) refuses binaries stamped with another commit or tree.
  Without it the run builds them from `--source`.

- `--control child-left-running`, optional and with `--scenario tree-stop` alone, runs that scenario's control ([The tree-stop scenario](#the-tree-stop-scenario)).

- The `bun` first on `PATH`, which must be the Bun release this checkout's `.bun-version` pins: the run starts the fake secrets broker on it, and refuses another release by name ([`pinned_bun`](lib/rig.md)).

- The model route of the Oh My Pi agents, as [claude-backend-tmux.sh](claude-backend-tmux.md) takes it: `LEGION_E2E_MODEL_ROUTE` (`key-file`, or `gateway` with `LEGION_E2E_MODEL_GATEWAY_URL`), `LEGION_E2E_ANTHROPIC_KEY_FILE` and `LEGION_E2E_MODEL_BASE_URL`.
  The key reaches no argv and no pane's environment.

- The role Apps, by one of two routes ([The GitHub route](#the-github-route)).
  On the broker route, where `SINGLE_NODE_REVIEW_APP_ID` and `SINGLE_NODE_REVIEW_APP_SECRET` are both set, both Apps take their installation tokens from the secrets broker's `github-app` secrets through `token_command`, as a deployed daemon does ([docs/deployment.md](../../../docs/deployment.md)).
  The implement App defaults to the deployment's own (`lib/github-apps.sh`), or `SINGLE_NODE_IMPLEMENT_APP_ID` and `SINGLE_NODE_IMPLEMENT_APP_SECRET`.
  The two review inputs name the review App, which must be another App: GitHub refuses an App's approval of a pull request that App opened.
  On the proxy route, where neither review input is set, both roles act as the implement App, the deployment's own or `SINGLE_NODE_IMPLEMENT_APP_ID`.
  The Airlock transport uses the broker's proxy profiles, and the release transport uses the default implement App release profiles.
  One review input without the other is refused by name, and no value is printed.
  Each App is proved against GitHub before the run writes anything (`read_app_logins`).

- With `--expect two-merges` and in `relay-control`: OpenSSL and a read of the test repository for the [loopback App adapter](lib/single-node-dispatch-github.md), which uses it for real GitHub reads for scratch Dispatch's delivery intake and check comparisons.
  On the broker route that read is the implement App's direct broker read profile (`SINGLE_NODE_IMPLEMENT_APP_SECRET` with `_READ` appended), narrowed to the test repository.
  On the proxy route the adapter takes `GITHUB_READ` through the Airlock transport or `LEGION_IMPLEMENT_APP_READ` through the release transport.
  The adapter does not require a live App private key, and it forwards no write.

- `SINGLE_NODE_REPOSITORY`, the test repository, which must be `sjawhar/legion-smoke` (the default): the run opens, merges and deletes GitHub objects there and refuses any other repository (`check_repository`).
  `SINGLE_NODE_EVIDENCE_DIR` is the evidence directory (a fresh one under `TMPDIR` by default).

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
On the proxy route a run whose airlock guard fired also holds `pane-endpoint-violation.txt`, which says why.

`tree-stop` keeps its three issues under `runs/tree-stop-p/`, `runs/tree-stop-q/` and `runs/tree-stop-c/`, and what it read under `tree-stop/`:
`issues.txt` (the keys of P, Q and C), `patches.jsonl` (Dispatch's answer to each of the person's writes), `reparent-event.json` and `move-event.json` (Dispatch's `issue.updated` putting C under P and under Q, as `tree-stop-events.ts events` reads them), `withheld-event.json` (the `withhold` answer, which `deliver` reads back), `c-sessions-before-move.tsv`, `late-event.json` (the `deliver` answer), `consumers-after-late-event.json`, `claims-before-stop.json` and `sessions-before-stop.tsv`, `p-stop.txt` (when P was moved and the status Dispatch then showed), `after-stop.log` (each read after the stop), `claims-after-stop.json`, `agent-turns.txt` and `verdict.txt`.
Keep the transcripts private; share reviewed excerpts.

## Teardown

One teardown runs once, from the run's last step or its `EXIT` trap, and a stop signal (`TERM`, `INT`, `HUP`) reaches it at once, also during the runner's 90-minute watch, which runs in the background while the script waits on it.
It stops the airlock guard of the proxy route, then what can write to the test repository: the relay, the daemon, and every pane by its process group, so an agent's `git push` in flight ends before the GitHub read-back.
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
