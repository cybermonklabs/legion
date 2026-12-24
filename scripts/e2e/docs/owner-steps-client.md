# owner-steps-client.sh

- `owner-steps-client.sh`

  the calls the `legion` tool makes for an owner's plan, made by the plugin's own daemon client (`createLegionDaemonClient` under bun, each grant from `mintClaimGrant`, each completion through the phase op `executePhaseOp`) against the whole daemon booted as [`owner-steps.sh`](./owner-steps.md#owner-stepssh) boots it, over six issues of one project:
  `register_plan` with the architect's grant is taken, and `register_plan` and `stop_task` with an implementer's are refused `403 ARCHITECT_REQUIRED`;
  a tester's `handoff_complete` with `return_to 1` returns task `a` to its step 1, and `return_to 2` is refused `409 RETURN_REFUSED`;
  `stop_task` holds the issue `task-stopped`, and the stopped task's report is refused `409 HANDOFF_NOT_CURRENT_PHASE`, as a report of the phase `held`;
  the pinned older plugin reads state during the turn its pane was in at upgrade, its report after the stop is refused, and its own registration in that turn is taken with a new secret, launching nothing, since the relaunch waits for the turn's end;
  each host's own `legion` tool, Oh My Pi's and Claude Code's, finishes an implementer's step with one `handoff_complete` carrying its report, which the daemon writes as the Dispatch handoff record under the implementer's session and the tester's task carries, and the tester's `declare_wait` on the pull request's checks gives the issue's admission slot back until the fake GitHub settles them and the host's own phase reminder reports that news.
  No GitHub, no cluster

```sh
bazel test //scripts:owner_steps_client_test
```

Bazel provides PostgreSQL, NATS, Dispatch and the two client trees.
The test runs with no Git checkout or download.
The driver is `TestOwnerStepsClientLive` (`internal/daemon/owner_steps_client_live_test.go`, `-tags e2e`), on the rig of [`owner-steps.sh`](./owner-steps.md#owner-stepssh) (`ownerStepsRig`) over six issues of one project of the run's own, with the project's `default_steps` named so the state the client reads carries the key.
Each call is one run of `scripts/e2e/owner-steps-client.ts` under bun:
it imports `packages/pi-shared` from the tree it is given, makes the call as `packages/pi-legion/src/tools.ts` and `packages/pi-shared/src/legion-phase-ops.ts` make it, and prints what the client answered or threw as one JSON line.
Its call `tool` runs a host's own `legion` tool with the call's arguments:
for `omp`, `createLegionTool` (`packages/pi-legion/src/tools.ts`), whose `declare_wait` tells pi-shared's `createPhaseReminder` as `packages/pi-legion/extensions/legion.ts` wires it;
for `claude`, `answerLegionTool` (`packages/claude-envoy/src/legion-tool.ts`), whose `declare_wait` tells the phase hook endpoint (`createPhaseHookEndpoint`, `packages/claude-envoy/src/legion-phase-hook.ts`).
Its call `news` tells that host's reminder that news reached the session, with the delivery's key, and the reminder reports it on the wait it holds (`POST /legion/v1/claims/wait-news`);
the script prints each answer of the daemon's as `told`.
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

The `dispatch_owner_source` release repository in `MODULE.bazel` pins the commit immediately before the newest contract entry.
The test reads that client's own contract and requires it to be one less than the daemon's.
The pinned tree uses its own frozen Bun install, not the current client's dependencies.

`owner_order.txt` in `packages/daemon/internal/daemon` records the contract IDs in first-parent order.
Refresh it with `bash scripts/daemon-contract-order.sh HEAD` on main when moving the pin.
The repository rule retains the IDs in this checkout and appends new ones in ID order.
Only this driver links that order; an unstamped driver fails the check.

| check | driven by | read back as | its control, which must fail the check |
| :--- | :--- | :--- | :--- |
| `older-client-tree` | the pinned client archive | the client's own contract is exactly one below the daemon's | a two-contract gap fails with instructions to refresh the pin |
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
