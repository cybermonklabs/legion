# lib/v36-workflow.sh

The Dispatch workflow that [`v36-forward-repair.sh`](../v36-forward-repair.md) runs beside its daemons with `--workflow`, with no container and no network but the Bun registry.
Sourced by the driver, never run; it uses the driver's `work`, `evidence`, `root`, `base_path`, `build_procs`, `gh_bin`, its daemon tables and its helpers (`fail`, `note`, `driven`, `post`, `sql`, `claim_row`, `poll`, `calibrate`), and [`lib/rig.sh`](./rig.md#librigsh)'s process starts.

`workflow_build COMMIT` takes a whole `git archive` of the predecessor, runs `bun install --frozen-lockfile --ignore-scripts` in it for the fake secrets broker, and builds that tree's Dispatch (`./cmd/dispatch` with `-tags testhooks`), Envoy listener, `natsd` and `fixturebuckets`, and the GitHub fixture of [`lib/v36-github-fixture.go.txt`](./v36-github-fixture.md), copied into the tree's daemon module.
`workflow/build.json` keeps each binary's SHA-256 and the two sources the run reads from outside a build.
`workflow_build_dir` names where a build goes: `workflow_build_home` when it is set, else the world's own directory.
`workflow_rollout_build COMMIT` sets `workflow_build_home` to `$work/workflow-build-<first 12 hex>` and builds there once, so every case that needs the services of the commit under test shares one build (log `workflow-build-<12 hex>.log`).

`workflow_up COMMIT` starts one world for the whole run, each process marked with the run and stopped by the driver's teardown by PID and start time:
`natsd` with the notification stream, the buckets the listener copies, the listener on a held port, the fake broker `packages/dispatch/e2e/fake-broker.ts`, a bare repository `acme/widgets` with one commit, the GitHub fixture and its CONNECT proxy, and Dispatch on a held port on the run's PostgreSQL (database `v36_dispatch`), trusting `X-Dispatch-User`.
It then creates project `PROOF` with `acme/widgets` as its default repository.
Each token is generated for the run, kept in a mode-0600 file, and reaches a service through its environment (`--setting`), never its command line.
`workflow/up.json` holds the ports, the repository head and the proxy, and no secret.

Dispatch migrates its database at its first start; a loaded pod has taken from seconds to about eleven minutes for that, so the start waits up to 30 minutes for `/api/v1`.

`workflow_daemon_yaml PORT DIR [PROJECT]` prints the keys a workflow daemon adds to its `legion.yaml`: `daemon_url`, `dispatch_url` with `dispatch_token_broker: true` (the predecessor refuses a workflow on the shared bearer), the Envoy and NATS addresses, `admission_cap: 4` (one slot for each issue of the `workflow` producer), `projects: {PROJECT: {}}` (default `PROOF`), and two GitHub Apps whose token commands print a fixture release.
`workflow_project KEY` creates a Dispatch project with `acme/widgets` as its default repository, once per run.
`workflow_daemon_env` prints the daemon's added environment: `LEGION_GH_PATH` (the predecessor refuses a `gh` that is a script), the fixture's proxy and CA, and the fake broker as its secrets broker.

`workflow_plan ISSUE DAEMON [PLAN]` and `workflow_gate ISSUE DAEMON` are the two halves of `workflow_open_step ISSUE DAEMON [PLAN]`, which makes `ISSUE` the owner of an open step through the predecessor's own routes and Dispatch.
The project is the issue key's prefix.
The person creates the issue with a spec (unless the issue already exists) and moves it to `todo` with the label `legion`, the daemon admits it and launches its architect, the person uploads `plan.md` (`PLAN`, by default one task `a` with steps `implementer tester`), the architect's grant registers it (`POST /legion/v1/plans/register`), the person approves the spec, the architect's grant opens the gate (`POST /legion/v1/gates/register`), and the issue moves to `implementing` with its implementer running, working step 1 of task `a` and having taken its phase task (`pending_task_deliveries.confirmed_at` set).
`workflow_grant` mints the architect's grant from the `sessionId` and `secret` its stand-in wrote in `standin-<pid>.json`, with `tree` and `issue` named: without them the predecessor reads the body as a controller session's and answers `403 INVALID_SESSION_SECRET`.
A grant lives about a minute, so each route gets a fresh one.

`workflow_owns_step DB ISSUE TOKEN` reads whether the claim works an open step of the issue: the issue stands at `implementing`, a task of its generation is `running`, and the claim's `session_agent` names a step.

## Worker calls

These helpers make the calls of an unchanged worker, through the predecessor's routes, and serve the cases `reports`, `plans` and `old-clients`.

- `workflow_standin NAME TOKEN` prints the newest `standin-*.json` of the claim in the daemon's state directory: the stand-in's `sessionId` and registration `secret`.
- `workflow_grant_of NAME ISSUE FILE OUT` posts `/legion/v1/grants {sessionId, secret, tree, issue}` as that stand-in; `workflow_grant` takes the newest stand-in of a token.
- `workflow_github METHOD PATH BODY OUT` calls the GitHub fixture as the implement App (`ghs_implement_fixture`), through `--connect-to api.github.com:443:<fixture>` with the fixture's CA.
- `workflow_branch DB ISSUE` prints the branch the predecessor reads for the issue: the running task's `plan_tasks.branch`, else `legion/<issue>`.
- `workflow_push ISSUE BRANCH` commits one line to `CHANGES.md` on the branch in the fixture's bare repository and prints the commit; `workflow_open_pull ISSUE BRANCH` reuses an open pull request of the branch or opens one, and prints its number.
- `workflow_report_body ISSUE COMMIT` prints an implementer completion with a non-empty report; `workflow_complete NAME ISSUE TOKEN OUT REQUEST [FILE]` sends a completion to `POST /legion/v1/handoff/complete` with a fresh grant and prints the HTTP code, also for a refusal.
- `workflow_report NAME ISSUE` does the whole implementer report (push, pull request, completion) and prints `{code, commit, pull, branch, request, answer}`.
- `workflow_handoffs ISSUE` prints Dispatch's handoff records of the issue (`GET /api/v1/issues/<issue>/handoffs`), or `null` when Dispatch does not answer 200.
- `workflow_report_read DB ISSUE` reads back a report from either schema: the phases (with the repair's `source` columns), the claims, the pull requests, `processed_events` of `handoff:<issue>:%`, `core_events`, and the repair's staged reports and imports when those tables exist.

## A Dispatch of the commit under test

`workflow_rollout_dispatch COMMIT LABEL [copy|fresh]` starts a Dispatch built from `COMMIT` on database `LABEL_dispatch`: a `pg_dump` of the world's Dispatch database restored into it (`copy`, the default), or a new one.
It shares the world's NATS, listener and broker and its tokens, and sets `workflow_dispatch_override` to its port; `workflow_dispatch` prints the override or the world's Dispatch, and `workflow_person` and `workflow_daemon_yaml` read it, so the daemons started after it and the person's calls reach it.
The override is empty unless a case sets it, so a case that runs in its own subshell does not change another's world.
`workflow_rollout_stop LABEL` stops it by the PID and start time in `$work/procs` and clears the override.

## Producers

The driver calls `workflow_produce NAME DIR` for each name `workflow_producers` prints, in its own guarded subshell, after the workflow store's boots.
Each producer runs its own predecessor daemon on its own database `v36_fx_<name>` and its own Dispatch project, so the daemons of different stores never admit each other's issues on the shared Dispatch.
Every write is the predecessor's own: its API, its CLI, Dispatch as the person, or Envoy as another agent.
SQL only reads back, and holds the barriers below.
A producer writes `DIR/NAME.dump` (`pg_dump -Fc` after the daemon stopped), `DIR/NAME.manifest.json` and `DIR/NAME.readback.json`, and exits non-zero with one line in the driver's failure file when it made no dump.
`workflow_rows_of NAME` prints the rows a producer writes; `workflow_unknown_rows` prints the rows no producer makes, each with the source line that blocks it.

Each row runs in its own guarded subshell, so a failed row leaves only that row UNKNOWN.
A row is `observed` only when its readback reads the class as absent before the row formed it (the control that the readback can fail) and present in the dumped store.
Each manifest row holds `id`, `row`, `status`, `issue`, `tokens`, `readback.before`, `readback.after`, `control`, `detail` and, when not observed, `reason`.

| Producer (project) | Row `id` | Recipe | Readback that forms the row |
| --- | --- | --- | --- |
| `saved-work` (`SAVED`) | `operator`, `controller` | Admit and plan the issue; spawn the implementer by the operator route; suspend it (`legion claims suspend`, or the controller grant's `POST /legion/v1/agents/suspend`); open the gate, which queues the implementer's start behind the suspension; publish a role message to `notifications.role.<token>` through the Envoy listener (the new wake). | Claim suspended by that actor, no locator, the running session kept, and an unleased supervise start whose payload carries the phase task. `detail.newWake` records that the predecessor kept the stop for 120 s after the wake, with no new start and no new worker. |
| | | After the dump, the predecessor boots again on the same database (`control`): it keeps both claims stopped at boot; the controller's `POST /legion/v1/agents/resume` of the operator's stop; the operator's `legion claims resume`; the controller's resume of its own stop. | `control.oldBoot`, `control.resumeByAnotherActor`, `control.resumeByTheAllowedActor` with `continuedOnce`. |
| `ordinary-start` (`ORDER`) | `start` | Admit and plan; a driver connection takes `pg_advisory_lock(hashtext('legion.outbox.lifecycle:<issue>'))`, the key the predecessor's lease of a lifecycle row waits on; open the gate, which queues the implementer's start; the barrier holds until after the dump. | An unleased start with no attempt, no stopped claim on the issue, no running implementer. `control.startRow` is the row id; `control.oldDelivers` is whether the predecessor, booted again on the same database with the barrier released, delivered it once. |
| | `exit-wake` | Admit and plan; the architect reports its exit as its own session (`POST /legion/v1/claims/exit` with the claim's registration secret), which leaves the issue's tree root `suspended:exit` (a killed process is relaunched instead, and a role that is not the tree root retires); take the lane barrier; publish a role message to it. | An unleased start with `exitWake: true` for the architect suspended by `exit`. |
| `backlog` (`BACKLOG`) | `backlog` | Open the step; the person moves the issue to `backlog` in Dispatch. | The store records the issue in `backlog` while its claims exist; `readback.after` holds the claims and outbox rows as the predecessor left them. |
| `lease` (`LEASE`) | `lease` | Admit, plan and open the gate; once a notice row is queued, SIGSTOP the run's Envoy listener so the predecessor's next publish of it holds; SIGKILL the daemon while the row is leased (a reply lost before settlement); SIGCONT the listener after the dump. | A notice row with a lease token. |
| `plans` (`PLANS`) | `unstarted` | Open the step with tasks `a` (`implementer tester`) and `b` (`tester`, needing `a` by the block reference `dispatch://<issue>/artifact/plan-md#b-a`, the only form Dispatch takes). | Task `b` not started and with no implementer step. |
| | `one-task` | Open the step with a one-task plan whose document has two sections outside any task block. | The store's newest plan of the issue (`issue_plans`: `artifact_id`, `version`) with one task, and that version as Dispatch serves it (`GET /api/v1/artifacts/<id>/versions/<n>`, field `markdown`): its SHA-256, the headings outside any `:::plan_task` block (at least one), and exactly one block. `readback.after.artifact` and `readback.after.document` hold them; before the step opens the store holds no plan of the issue, so `readback.before` reads `formed: false` from the store. |
| | `returned` | Open the step; the implementer reports (push, pull request, completion); once the tester runs and has taken its task, it completes with `verdict: fail`, `returnTo: 1`. | Task `a` back at place 1 with its pass raised, and the implementer's phase completed. |
| | `joined` | Admit the issue, launch the architect, upload a plan whose task runs `tester+reviewer` together, and register it with the architect's grant. | The predecessor answers `409 PLAN_REFUSED` and records no plan and no joined step: the evidence that no store of it holds a joined member (`workflow_unknown_rows`). |
| `reports` (`REPORT`) | `resend`, `missing` | Open each step; push and open a pull request for each; a driver connection holds `lock table handoffs in exclusive mode` in Dispatch's database; both implementers complete; once Dispatch waits on the lock for both writes, SIGKILL the daemon; end the barrier (`pg_terminate_backend`). `detail.request` and `detail.standin` keep the exact request and the stand-in that sent it, for the resend. | Dispatch holds one more handoff record of each issue than before (`detail.handoffs`), and the store holds no completion of it. |
