# lib/v36-workflow.sh

The Dispatch workflow that [`v36-forward-repair.sh`](../v36-forward-repair.md) runs beside its daemons with `--workflow`, with no container and no network but the Bun registry.
Sourced by the driver, never run; it uses the driver's `work`, `evidence`, `root`, `base_path`, `build_procs`, `gh_bin`, its daemon tables and its helpers (`fail`, `note`, `driven`, `post`, `sql`, `claim_row`, `poll`, `calibrate`), and [`lib/rig.sh`](./rig.md#librigsh)'s process starts.

`workflow_build COMMIT` takes a whole `git archive` of the predecessor, runs `bun install --frozen-lockfile --ignore-scripts` in it for the fake secrets broker, and builds that tree's Dispatch (`./cmd/dispatch` with `-tags testhooks`), Envoy listener, `natsd` and `fixturebuckets`, and the GitHub fixture of [`lib/v36-github-fixture.go.txt`](./v36-github-fixture.md), copied into the tree's daemon module.
`workflow/build.json` keeps each binary's SHA-256 and the two sources the run reads from outside a build.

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
| | `one-task` | Open the step with a one-task plan whose document has two sections outside any task block. | The registered plan of that artifact, with one task; `detail.document` holds the text and its SHA-256. |
