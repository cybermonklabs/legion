# owner-steps-client.sh

- `owner-steps-client.sh`

  the calls the `legion` tool makes for an owner's plan, made by the plugin's own daemon client (`createLegionDaemonClient` under bun, each grant from `mintClaimGrant`, each completion through the phase op `executePhaseOp`) against the whole daemon booted as [`owner-steps.sh`](./owner-steps.md#owner-stepssh) boots it, over six issues of one project:
  `register_plan` with the architect's grant is taken, and `register_plan` and `stop_task` with an implementer's are refused `403 ARCHITECT_REQUIRED`;
  a tester's `handoff_complete` with `return_to 1` returns task `a` to its step 1, and `return_to 2` is refused `409 RETURN_REFUSED`;
  `stop_task` holds the issue `task-stopped`, and the stopped task's report is refused `409 HANDOFF_NOT_CURRENT_PHASE`, as a report of the phase `held`;
  the plugin of the release before, which the run builds from main itself, reads this daemon's state within the turn its pane was in at the upgrade, its report after the stop is refused, and its own registration in that turn is taken with a new secret, launching nothing, since the relaunch waits for the turn's end;
  each host's own `legion` tool, Oh My Pi's and Claude Code's, finishes an implementer's step with one `handoff_complete` carrying its report, which the daemon writes as the Dispatch handoff record under the implementer's session and the tester's task carries, and the tester's `declare_wait` on the pull request's checks gives the issue's admission slot back until the fake GitHub settles them and the host's own phase reminder reports that news.
  No GitHub, no cluster

```sh
LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  [LEGION_E2E_NATS_BIN=<nats-server>] bash scripts/e2e/owner-steps-client.sh     # → "owner steps client e2e: PASS in <n>s", exit 0
```

The live proof that the plugin's own daemon client makes the calls of an owner's plan as the daemon takes them, and that the plugin of the release before reads this daemon's answers, run before the change merges.
It needs what [`owner-steps.sh`](./owner-steps.md#owner-stepssh) needs, and `tar`: before the checks of [`lib/live-daemon-proof.sh`](./lib/live-daemon-proof.md#liblive-daemon-proofsh) the script refuses a host with no `bun`, no `node_modules`, no `git` or no `tar`, and exports `LEGION_E2E_REPO_ROOT`.
The script starts no database, and the broker is the run's own.
One run measured on a loaded host (load 619 to 703) took 864 s: 72 s building the driver, 311 s building the plugin of the release before, and about seven minutes between the daemon's stop and the driver's pass, in the driver's cleanup.
The driver is `TestOwnerStepsClientLive` (`internal/daemon/owner_steps_client_live_test.go`, `-tags e2e`), on the rig of [`owner-steps.sh`](./owner-steps.md#owner-stepssh) (`ownerStepsRig`) over six issues of one project of the run's own, with the project's `default_steps` named so the state the client reads carries the key.
Each call is one run of `scripts/e2e/owner-steps-client.ts` under bun: it imports `packages/pi-shared` from the tree it is given, makes the call as `packages/pi-legion/src/tools.ts` and `packages/pi-shared/src/legion-phase-ops.ts` make it, and prints what the client answered or threw as one JSON line.
Its call `tool` runs a host's own `legion` tool with the call's arguments: for `omp`, `createLegionTool` (`packages/pi-legion/src/tools.ts`), whose `declare_wait` tells pi-shared's `createPhaseReminder` as `packages/pi-legion/extensions/legion.ts` wires it; for `claude`, `answerLegionTool` (`packages/claude-envoy/src/legion-tool.ts`), whose `declare_wait` tells the phase hook endpoint (`createPhaseHookEndpoint`, `packages/claude-envoy/src/legion-phase-hook.ts`).
Its call `news` tells that host's reminder that news reached the session, with the delivery's key, and the reminder reports it on the wait it holds (`POST /legion/v1/claims/wait-news`); the script prints each answer of the daemon's as `told`.
Both hosts run the same phase op and differ in their tool entry and in how their reminder keeps the wait, so one script runs either by its host argument.
Each session's reminder record is kept in a directory of its own, Oh My Pi's transcript entry as a file and Claude Code's state file (`phaseStallFile`), and each run restores it as the host's relaunch does, so the wait one run declares is the wait the next reports news on.
An Oh My Pi tool answers a refusal as its result's text, and the script reads the status and the code from its `failed with <status> <CODE>:`.

Each issue has a real colocated jj clone at the path `workspace.Location` gives it under the run's temporary state directory.
Its `legion/<issue>` bookmark tracks a local bare origin, and `@-` is the same real commit that the fake GitHub serves as the pull request's head.
That pull request is served mergeable and clean, with no review, as the rig's own pull requests are (`servedPullRead`).
Each Bun client runs in that issue's working copy under `fixturegit.Isolated`, with its own `LEGION_ISSUE`, `LEGION_WORKSPACE` and Dispatch session settings; `executePhaseOp` receives that environment, so its normal step-working-copy and task-directory checks still run.
The implementer's and tester's reports name the commit read from `@-` as their `head`, and each completion carries its report, which the phase op's real `paneHandoffReport` sends with that head as the commit.
The release before's direct `handoffComplete` call sends that commit with the record its worker wrote to Dispatch, by id and version, where its contract is below the one-call completion (`api.DaemonAPIOneCallCompletion`), and with the report from that entry on.
The phase runtime's branch-head lookup is the real `findPushedBranchHead`.

The plugin of the release before is built by the driver itself, in the first check: the newest commit of main's first-parent line whose daemon API contract, the number `scripts/daemon-contract.sh <rev>` prints for that commit, is below this checkout's.
In a run of a pull request that changes the contract, that is the main it merges into; in a run of one that keeps main's contract, and on main, it is the commit before the last change of the contract.
The walk reads `refs/remotes/origin/main` as the script fetched it, with main's whole history (below), and fetches nothing itself.
Which commit that is follows main's contract and this checkout's, so the driver holds that release only to what its own contract says: the number `scripts/daemon-contract.sh` prints for that tree, never one the driver names for it.
The commit is taken with `git archive` into a directory of the run's own and given `bun install --frozen-lockfile --ignore-scripts` there, as [`busy-relaunch-delivery.sh`](./busy-relaunch-delivery.md#busy-relaunch-deliverysh) takes its base tree, and the directory goes when the run ends.

The driver's daemon carries a merge order, as each driver that meets a plugin of another commit does ([`lib/live-daemon-proof.sh`](./lib/live-daemon-proof.md#liblive-daemon-proofsh)'s `STAMP` row names them), and an unstamped build numbers its entries by id.
Before the checks of [`lib/live-daemon-proof.sh`](./lib/live-daemon-proof.md#liblive-daemon-proofsh), the script fetches without blobs the history of `HEAD` and of main, main into `refs/remotes/origin/main`
— a shallow clone, as CI's checkout is, holds neither, and one that holds `HEAD`'s history fetches main alone —
and takes the order with `scripts/daemon-contract-order.sh --stamp HEAD`: main's order with this checkout's own entries after it, the order main takes if this checkout merges next.
It hands the order to the run, whose `driver` check builds with it (`build_daemon_driver OUT STAMP`).
A fetch or an order that fails is `FAIL prerequisites: …` and exit 1.
The order names the entries committed at `HEAD`, and the daemon refuses an order that does not name exactly the entries it was built with, so an entry file the checkout has not committed fails the run.

| check | driven by | read back as | its control, which must fail the check |
| :--- | :--- | :--- | :--- |
| `older-client-tree` | the walk of main and the build above | the commit, its date and subject, its contract and its tree | — |
| `control-client-plan-version-absent`, `client-register-plan` | `planRegister` with the architect's grant, version 1 of the first issue's `plan.md` | `200` with version 1 and one task `a` naming `implementer` and `tester` | the same call naming version 2, which Dispatch does not hold: `409 VERSION_NOT_IN_DISPATCH` |
| `client-phase-worker-refused` | `planRegister` and `taskStop` with the implementer's grant | each `403 ARCHITECT_REQUIRED` | the architect's `200` above |
| `client-return-to` | the tester's phase op `handoff_complete {verdict fail, return_to 1, report}` | taken; the issue stands in implementing and task `a`'s step 1 started a second time | `control-client-return-to-refused`: `return_to 2`, the tester's own place, is refused `409 RETURN_REFUSED` and the second issue stays in testing; its pass after that is taken |
| `older-client-reads` | the fourth issue's tester registered at this contract, its claim's `plugin_contract` set to the release before's while no daemon runs, and the daemon restarted; that release's client | the state of the issue in testing; `planRegister` and `taskStop` among its calls exactly when its contract is `api.OwnerPlanContract` (219) or later, the contract they arrived at; for its report after the owner's stop, `400 HANDOFF_RECORD_RETIRED` where its contract is below the one-call completion, which names the record its worker wrote, else `409 HANDOFF_NOT_CURRENT_PHASE` naming the phase `held`; its read of the issue held `task-stopped` parsed by its own schema, held from testing, and, below `api.OwnerPlanContract`, with no hold reason that contract added; its own registration at its contract, in its turn, answered `200` with a new secret whose hash the store holds, at its launch's generation, with no launch and no charge | — |
| `client-stop-task` | `taskStop` of task `a` with the architect's grant | `200 {}`, and the issue held `task-stopped` | task `zz`, which the plan does not hold: `404 TASK_NOT_FOUND` |
| `client-stopped-report-refused` | the stopped task's tester's phase op `handoff_complete` | `409 HANDOFF_NOT_CURRENT_PHASE`, its message naming the phase `held` of the issue: the workflow core keeps no stopped state and reads a held task as a phase no role works | the second issue's taken pass |
| `control-<host>-report-required` | the fifth issue (`omp`) or the sixth (`claude`), given the plan `implementer tester`, its gate opened and its pull request opened; the implementer's `handoff_complete` through the host's tool with no `report` | refused for want of its report: the issue stands in implementing, no tester was launched, and the record check of `<host>-one-call-completion` fails on it | — |
| `<host>-one-call-completion` | the same call carrying its `report`, one JSON object naming `@-` as its head | taken; Dispatch holds one `implement` record of the issue, its author the session the implementer's claim registered and its body that report byte for byte; `dispatch handoff-read --issue <KEY> --phase implement` as the person prints it; the tester's task carries the report with the implementer, the session, the record's version and `Handoff commit: <head>` | `control-<host>-report-required` |
| `control-<host>-retry-changed` | the same call through the tool again, then with another report | `409 HANDOFF_ALREADY_RECORDED`, then `409 HANDOFF_RETRY_CHANGED`; the one record the first call wrote stands | the record check on the changed report |
| `<host>-declared-wait-gives-slot` | the tester's `declare_wait` through the host's tool on the pull request's checks, with a wake time two hours out | the declaration; `admission.active` names the issue no more, and the state's record of it names that wait | `control-<host>-slot-held-without-wait`: before the wait `admission.active` names the issue |
| `<host>-ci-settles-the-wait` | the fake GitHub's settlement of the pull request's checks on the run's broker; the host's reminder told of that delivery (`news` with its key) | the daemon tells the tester's role topic of that pull request; the host's report of the news on its wait is answered `{"ended":true}`; the issue takes its admission slot back, with no wait standing, before the wake time | `control-<host>-ci-unsettled-keeps-the-wait`: for three seconds before the settlement the tester is told nothing, its wait stands, the issue holds no slot, and its wake time is ahead |

Two things are stood in for, beside what [`step-records.sh`](./step-records.md#step-recordssh) stands in for:

- no daemon of the release before registers the older pane: this daemon refuses a pane's first registration at any contract but its own and relaunches a pane of another contract once its turn ends and it has reported that it runs nothing, so the pane is one registered here whose claim the store records at the release before's contract, as that release leaves it;

- no Oh My Pi and no Claude Code process runs: each host's tool and reminder run in the script's own bun process, one call at a time, and the driver plays the session, reading the settlement off the tester's role topic and handing its key to the host's reminder as the host hands a delivery it injected.

`OWNER_STEPS_CLIENT_EVIDENCE_DIR` (default a fresh directory under `TMPDIR`, kept and printed) keeps the transcript, the `nats-server`'s log, the daemon's own, Dispatch's (`dispatch.log`) and the driver's output.
