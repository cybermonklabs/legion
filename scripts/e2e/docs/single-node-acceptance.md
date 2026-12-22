# single-node-acceptance.sh

One Legion deployment on this box, of its own for each run, drives one real issue end to end:
a real daemon on the tmux runtime, a scratch Dispatch, an Envoy listener and NATS, real Oh My Pi agents, and the real GitHub test repository.
It counts every git and GitHub write the daemon made during the run with [`daemon-writes.ts`](daemon-writes.md).
The same driver gives a slice's acceptance check both halves:
a run on a build of `main` shows the failure the slice fixes, and a run on the slice's heads shows it gone.

```sh
LEGION_E2E_MODEL_ROUTE=key-file LEGION_E2E_ANTHROPIC_KEY_FILE=<0600 file holding the gateway key> LEGION_E2E_MODEL_BASE_URL=<gateway base URL> \
SINGLE_NODE_REVIEW_APP_ID=<review App id> SINGLE_NODE_REVIEW_APP_SECRET=<its broker github-app secret> \
  bash scripts/e2e/single-node-acceptance.sh --scenario joined --expect writes --source <checkout of the build> [--kit <prebuilt binaries>]
# → "single-node acceptance joined: PASS (evidence: <dir>)", exit 0
```

**CI does not run this script.**
It runs on a devbox from the operator's own Oh My Pi session, whose `gh` is the proof human (`require_proof_human`, [`lib/workflow.sh`](lib/workflow.md#libworkflowsh)).
Run it in the foreground of that session, or as a service the session holds: each App's `token_command` asks the secrets broker as that session, and a run detached from it (`setsid nohup … &`) loses that identity and is refused.
The broker refuses a request that names no session, and the daemon runs each `token_command` with the run's own `HOME` and XDG directories and none of the session's variables, so each command first sets the driver's `HOME`, the broker's machine audience and helper socket, and `OMP_SESSION_ID` (`SN_OMP_SESSION_ID` when it is set, else the driver's own), and unsets `XDG_CONFIG_HOME` and `XDG_STATE_HOME`.

## What is the run's own

Each run makes a project key of its own, `SN<digits>`, and every branch it touches on the test repository is `legion/<KEY>` or `legion/<KEY>.<task>` of that project.
Its Postgres and NATS are docker containers of its own, named by the script's pid, with the limits [the overview](overview.md#running-the-proofs) gives.
Its Envoy listener, Dispatch, daemon, tmux server, state directory and Oh My Pi profile are under its work directory, and every process carries its mark (`LEGION_E2E_RUN`).
Nothing is shared with another run but the test repository and the secrets broker.
The daemon starts without the operator's own Oh My Pi session, Envoy, NATS, Dispatch, Legion and GitHub routing variables (`PI_*`, `OMP_*`, `OMPCODE`, `ENVOY_*`, `NATS_*`, `DISPATCH_*`, `LEGION_*` but the run's own inputs, `GH_CONFIG_DIR`, `GH_TOKEN`, `GH_HOST`, `GIT_CONFIG_*`) and without `SN_OMP_SESSION_ID`, which every pane would otherwise inherit from it; the driver keeps them, since its `gh` is the proof human.
An operator's `NATS_AUTH=broker` in a pane has the agent's plugin trade a machine identity the rig's broker does not prove, and the agent exits at its first turn; the rig's NATS takes no credential.

## The scenarios

- `joined` (Slice 2's case): two implementation tasks, `left` and `right`, each adding one file, and a task `combine` that needs both and is tested and reviewed before it merges.
  The architect registers the plan, the run waits for the issue to reach `done` (90 minutes at most), and the counter reads the whole run.
  `--expect writes` passes when the counter says `COUNT` with at least one write: the run on `main`, where the daemon creates the branches, joins the inputs and opens `combine`'s pull request.
  `--expect no-writes` passes only on `ZERO 0`: the run on Slice 2's heads, where the agents do that work.

- `two-merges` (Feature 3's case): three tasks, each with an implementer and a reviewer.
  `left` is marked `merges="true"`, so it merges by itself; `right` merges with `combine`; and `combine` needs both and, as a task that does not attest `left`, starts only once `left`'s merge is on the default branch.
  The plan so gives two merging tasks.
  `--expect refused` passes when the architect's `register_plan` answer is a refusal for the plan's merges ("tasks that merge"): the run on `main`, whose one-merge cap refuses it.
  `--expect two-merges` passes when the plan registers, the issue reaches `done`, [`several-merges-judge.ts`](several-merges-judge.md) passes the run's records, and the same judge fails them with `left`'s merge taken out (the one-merge control): the run on Feature 3's heads.
  The issue carries a Verification document with one check after the merges, so its close waits for that check's pass.

- `taken-merge` (S5's case): the `two-merges` plan and its Verification document, with two acts of a person on purpose, which the deployment's `instructions` tell every role to leave alone.
  Once the plan registers, the person links a draft pull request of their own to the issue (branch `sna-link/<KEY>`, outside the run's `legion/<KEY>-` branches), which holds the issue's close while it is linked and open; the run waits until the daemon's state holds it open and linked in the issue's set.
  The daemon reads a linked pull request only once Dispatch answers that its webhook App is installed on the repository, which the scratch Dispatch, holding no App key, cannot; so the daemon of this run reaches Dispatch through [`lib/webhook-app-answer.ts`](lib/webhook-app-answer.md), which answers that check and passes every other request on, and Dispatch takes DPoP proofs signed for its address (`DISPATCH_PROOF_ORIGINS`).
  Once `left`'s reviewer starts, the person squash-merges `left`'s own pull request as soon as GitHub takes the merge, so `left` enters its merge with its merge already made.
  The person finds `left`'s pull request by `left`'s step records (`pull_request`), or before any names it by the daemon's state (the set's `task`): its branch need not be `legion/<KEY>.left`, and was the issue's own `legion/<KEY>` in the runs of 2026-12-22.
  `--expect taken-merge` is the run on S5's head: it then waits for `combine`'s pull request to merge, removes the link, and waits for `done`.
  It passes when [`several-merges-judge.ts`](several-merges-judge.md) `--early-merge left --link-removed-at <the removal>` passes the run's records, and the same judge fails them with `combine`'s merger put on `left`'s merge (`--merger-ran left`, the merger control).
  `--expect merger-started` is the run on S5's base, a build without S5's take: it stops once `left`'s merge step is recorded, and passes when the judge fails the run because a merger agent ran `left`'s merge.
  There a link that holds the close makes the move into merging start a merger on a pull request GitHub already merged (`startMove`'s `mergeClosesAtMove` and `setHolds` in `workflow/engine_phase_start.go`), where S5 takes that merge and ends `left` alone.
  The base needs the read of a linked pull request on a plan of several merges (`pullRequestScopeIn` reading it on the standing task): without it the daemon refuses every read of the link (`mergingScopeOn`: "its plan of 3 tasks holds no one task that merges"), and the run fails at the wait for the link in the set.
  A person's merge that lands only after `left` entered its merge does not make the case: the judge says `UNKNOWN`, and the run fails.
  A merge made during the review leaves the reviewer no open pull request to review (`409 REVIEW_NO_PULL_REQUEST`), and on the builds of 2026-12-22 `left`'s review round never decided, so `left` never entered its merge.

- `taken-merge-implementing` (S5's case, the merge made earlier): the `taken-merge` run, with the person's merge of `left`'s own pull request made while `left`'s implementer works, as soon as GitHub takes it, and before the implementer's step ends, so its held completion ends at the merged head and S5's take follows.
  It takes the same `--expect` values and is judged by the same rules; a merge that lands only after the implementer's step ended does not make the case.

- `counter-control`: the counter's own controls on the live rig ([daemon-writes.md](daemon-writes.md#controls)), on one issue whose architect is told to register nothing.

The plan is the issue's document `plan-md`, version 1, and the deployment's `instructions` tell the architect to register it unchanged and to stop on a refusal.
The design gate is off, so the architect's `register_gate` opens the issue's work at once.
A run fails at once when the daemon gives up the architect's claim before it answers, and a run whose plan registers fails when the issue does not reach `done` within 90 minutes, when the relay stopped, or when the listener took none of its deliveries.

## Inputs

- `--source` names the Legion checkout whose daemon, Dispatch, listener and Oh My Pi plugins the run runs, and whose `.omp-pin` its panes run.
  The rig itself, the shared runner, the relay and the counter are this checkout's.

- `--kit`, optional, names prebuilt `legion`, `envoy-listener`, `envoy-dispatch` (`-tags testhooks`) and `fixturebuckets` of `--source`; [`lib/built-from.sh`](lib/built-from.md) refuses binaries stamped with another commit or tree.
  Without it the run builds them from `--source`.

- The model route of the Oh My Pi agents, as [claude-backend-tmux.sh](claude-backend-tmux.md) takes it: `LEGION_E2E_MODEL_ROUTE` (`key-file`, or `gateway` with `LEGION_E2E_MODEL_GATEWAY_URL`), `LEGION_E2E_ANTHROPIC_KEY_FILE` and `LEGION_E2E_MODEL_BASE_URL`.
  The key reaches no argv and no pane's environment.

- The role Apps: both take their installation tokens from the secrets broker's `github-app` secrets through `token_command`, as a deployed daemon does ([docs/deployment.md](../../../docs/deployment.md)).
  The implement App defaults to the deployment's own (`lib/github-apps.sh`), or `SINGLE_NODE_IMPLEMENT_APP_ID` and `SINGLE_NODE_IMPLEMENT_APP_SECRET`.
  `SINGLE_NODE_REVIEW_APP_ID` and `SINGLE_NODE_REVIEW_APP_SECRET` name the review App, which must be another App: GitHub refuses an App's approval of a pull request that App opened.
  Each App is proved against GitHub before the run writes anything (`read_app_logins`).

- `SINGLE_NODE_REPOSITORY`, the test repository (`sjawhar/legion-smoke` by default), and `SINGLE_NODE_EVIDENCE_DIR`, the evidence directory (a fresh one under `TMPDIR` by default).

- `SN_OMP_SESSION_ID`, optional, the Oh My Pi session each App's `token_command` names to the secrets broker in place of the driver's own `OMP_SESSION_ID` (above); the daemon starts without it.

## What the run does

1. Starts Postgres and NATS, provisions the listener's buckets, and starts the Dispatch identity issuer, the Dispatch broker stand-in ([`lib/dispatch-broker.sh`](lib/dispatch-broker.md)), the listener with its GitHub webhook route, for `taken-merge` [`lib/webhook-app-answer.ts`](lib/webhook-app-answer.md), and Dispatch.

2. Makes the project with the test repository as its default repository, installs `--source`'s `pi-envoy` and `pi-legion` into the run's profile, and starts the daemon (for `taken-merge`, with `dispatch_url` at the stand-in).

3. Installs the counter's outbox audit in the daemon's store, before any issue exists.

4. Starts [`lib/github-relay.ts`](lib/github-relay.md), which posts the run's pull request and check run deliveries to the listener, since GitHub cannot reach a listener on one box.

5. Creates, starts, watches and captures the issue with the shared runner [`staging-run.ts`](staging-run.md) on its `single-node` target.

6. Runs the counter, judges the scenario's expectation, and cleans up.

## Evidence

The evidence directory holds `transcript.log` (every check and note), `build-info.txt` (the commit and digest of each binary), `relay.jsonl`, `logs/` (each service's log, the daemon's among them), `transcripts/` (every Oh My Pi session), `counter/<label>/` (what the counter read and decided) and `runs/<case>/`:
the runner's manifest, its capture under `snapshots/end/` (Dispatch's issue, events, steps, handoffs, the selected plan, the pull requests with their reviews and checks), `register-plan-answer.txt`, `agent-turns.txt` (each session's assistant turns), `started-at`, `ended-at` and `cleanup.json`, and each judge's verdict (`judge.txt` and its control's).
A `taken-merge` run also keeps `early-merge.json` (the person's merge of `left`'s pull request), `left-steps-at-merge.json` (`left`'s step records once its merge step was recorded), `link-removed-at` and `webhook-app-answer.jsonl` (each webhook App check the stand-in answered).
Keep the transcripts private; share reviewed excerpts.

## Teardown

A stop signal (`TERM`, `INT`, `HUP`) runs the same teardown at once, also during the runner's 90-minute watch, which runs in the background while the script waits on it.
The `EXIT` trap first runs the runner's cleanup of each issue, which closes its open pull requests and deletes its branches on the test repository, and then closes every open pull request and deletes every branch of the run's project key, and a `taken-merge` run's linked pull request and its `sna-link/<KEY>` branch.
It then stops the relay and every service by its recorded pid, ends the private tmux server, removes the two containers by name, sweeps every process carrying the run's mark, and copies the transcripts.
The script's shell is a child subreaper ([`lib/subreaper.sh`](lib/subreaper.md)), so the sweep passes another session's process whose environment it cannot read by its line of parents.
A line that changes under the sweep, such as a short test binary of another session whose parent exits during the read, reads as one that may carry the run's mark; the sweep is tried three times, 10 s apart, and only a third failure fails the run, since a process of the run that cannot be read stays and fails each try.
A run that passed removes its work directory.
