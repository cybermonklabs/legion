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

`workflow_daemon_yaml PORT DIR` prints the keys a workflow daemon adds to its `legion.yaml`: `daemon_url`, `dispatch_url` with `dispatch_token_broker: true` (the predecessor refuses a workflow on the shared bearer), the Envoy and NATS addresses, `admission_cap: 4` (one slot for each issue of the `workflow` producer), `projects: {PROOF: {}}`, and two GitHub Apps whose token commands print a fixture release.
`workflow_daemon_env` prints the daemon's added environment: `LEGION_GH_PATH` (the predecessor refuses a `gh` that is a script), the fixture's proxy and CA, and the fake broker as its secrets broker.

`workflow_plan ISSUE DAEMON` and `workflow_gate ISSUE DAEMON` are the two halves of `workflow_open_step ISSUE DAEMON`, which makes `ISSUE` the owner of an open step through the predecessor's own routes and Dispatch:
the person creates the issue with a spec and moves it to `todo` with the label `legion`, the daemon admits it and launches its architect, the person uploads `plan.md` (one task `a`, steps `implementer tester`), the architect's grant registers it (`POST /legion/v1/plans/register`), the person approves the spec, the architect's grant opens the gate (`POST /legion/v1/gates/register`), and the issue moves to `implementing` with its implementer running, working step 1 of task `a` and having taken its phase task (`pending_task_deliveries.confirmed_at` set).
`workflow_grant` mints the architect's grant from the `sessionId` and `secret` its stand-in wrote in `standin-<pid>.json`, with `tree` and `issue` named: without them the predecessor reads the body as a controller session's and answers `403 INVALID_SESSION_SECRET`.
A grant lives about a minute, so each route gets a fresh one.

`workflow_owns_step DB ISSUE TOKEN` reads whether the claim works an open step of the issue: the issue stands at `implementing`, a task of its generation is `running`, and the claim's `session_agent` names a step.
