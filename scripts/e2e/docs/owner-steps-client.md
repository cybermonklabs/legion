# owner-steps-client.sh

The `owner-steps-client.sh` wrapper invokes `//scripts:owner_steps_client_test` and selects `TestOwnerStepsClientLive`.
There is no matching test function in this checkout.

The historical compatibility cases describe six issues in a local daemon connected to a Dispatch server built from the test checkout.
The fixture uses the plugin's daemon client (`createLegionDaemonClient`), mints grants with `mintClaimGrant`, and completes phases with `executePhaseOp`.
The former `stop_task` call could put an issue in `task-stopped`.
The historical scenario expected the stopped task's report to be refused as a handoff in `held`.
The current daemon answers requests to the former task-stop route with `410 ROUTE_REMOVED`.

The client fixture `scripts/e2e/owner-steps-client.ts` runs under Bun.
It imports `packages/pi-shared` from the selected tree, makes the calls that `packages/pi-legion/src/tools.ts` and `packages/pi-shared/src/legion-phase-ops.ts` make, and prints the answer or error as one JSON line.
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
The pinned client's direct `handoffComplete` call sends the commit and report through that client's request schema.
The phase runtime's branch-head lookup is the real `findPushedBranchHead`.

The `dispatch_owner_source` release repository in `MODULE.bazel` pins the first commit on main's first-parent history that contains the runtime pod floor (`api.DaemonAPIFloor()`; see [Contract discipline](../../../docs/kubernetes/contract-discipline.md)).
The fixture speaks contract 371: the first main build containing `20261218082828_one-call-completion` contains all seven entries in its squash, though the floor entry itself is numbered 365.
The pin supplies the client's own source, contract schemas and frozen Bun install.
The historical `olderClient` fixture checks the floor entry and the pinned client's contract separately.
An ordinary increase to the daemon's current contract needs no pin update.

If the floor changes, select the first main commit that contains the new entry, and update the pin and the expectations in `olderClient`.
If the existing `packages/daemon/internal/daemon/owner_order.txt` prefix does not reach that commit, refresh it with `bash scripts/daemon-contract-order.sh <pinned-commit>` from a checkout with main's history.
The driver stamps the saved first-parent prefix, then appends entries not in the prefix in ID order.

| Historical case | Driven by | Expected response | Control |
| :--- | :--- | :--- | :--- |
| `older-client-tree` | the pinned client archive and the driver's contract stamp | the floor is the pinned entry, and the archive reports the first main build's contract, at or above the floor and below the current daemon | an archive reporting another contract or a changed floor is refused |
| `control-client-plan-version-absent`, `client-register-plan` | `planRegister` with the architect's grant, version 1 of the first issue's `plan.md` | `200` with version 1 and one task `a` naming `implementer` and `tester` | the same call naming version 2, which Dispatch does not hold: `409 VERSION_NOT_IN_DISPATCH` |
| `client-phase-worker-refused` | `planRegister` and the former `taskStop` with the implementer's grant | each `403 ARCHITECT_REQUIRED` | the architect's `200` above |
| `client-return-to` | the tester's phase op `handoff_complete {verdict fail, return_to 1, report}` | taken; the issue stands in implementing and task `a`'s step 1 started a second time | `control-client-return-to-refused`: `return_to 2`, the tester's own place, is refused `409 RETURN_REFUSED` and the second issue stays in testing; its pass after that is taken |
| `older-client-reads` | the fourth issue's tester, registered with the test daemon and recorded under the pinned client's contract before restart | the pinned client reads state with its own claim credential, exposes `planRegister` and the former `taskStop`, parses the issue as held from testing, and gets `409 HANDOFF_NOT_CURRENT_PHASE` naming `held` on a stopped handoff. Registration at its own contract is refused `409`. | — |
| `client-stop-task` | the former `taskStop` of task `a` with the architect's grant | `200 {}` and the issue held `task-stopped` | task `zz`, which the plan does not hold: `404 TASK_NOT_FOUND` |
| `client-stopped-report-refused` | the stopped task's tester's phase op `handoff_complete` after the former `taskStop` call | `409 HANDOFF_NOT_CURRENT_PHASE`, naming `held` as the issue's phase | the second issue's taken pass |
| `control-<host>-report-required` | the fifth issue (`omp`) or the sixth (`claude`), given the plan `implementer tester`, its gate opened and its pull request opened; the implementer's `handoff_complete` through the host's tool with no `report` | refused for want of its report: the issue stands in implementing, no tester was launched, and the record check of `<host>-one-call-completion` fails on it | — |
| `<host>-one-call-completion` | the same call carrying its `report`, one JSON object naming `@-` as its head | taken; Dispatch holds one `implement` record of the issue, its author the session the implementer's claim registered and its body that report byte for byte; `dispatch handoff-read --issue <KEY> --phase implement` as the person prints it; the tester's task carries the report with the implementer, the session, the record's version and `Handoff commit: <head>` | `control-<host>-report-required` |
| `control-<host>-retry-changed` | the same call through the tool again, then with another report | `409 HANDOFF_ALREADY_RECORDED`, then `409 HANDOFF_RETRY_CHANGED`; the one record the first call wrote stands | the record check on the changed report |
| `<host>-declared-wait-gives-slot` | the tester's `declare_wait` through the host's tool on the pull request's checks, with a wake time two hours out | the declaration; `admission.active` names the issue no more, and the state's record of it names that wait | `control-<host>-slot-held-without-wait`: before the wait `admission.active` names the issue |
| `<host>-ci-settles-the-wait` | the fake GitHub's settlement of the pull request's checks on the run's broker; the host's reminder told of that delivery (`news` with its key) | the daemon tells the tester's role topic of that pull request; the host's report of the news on its wait is answered `{"ended":true}`; the issue takes its admission slot back, with no wait standing, before the wake time | `control-<host>-ci-unsettled-keeps-the-wait`: for three seconds before the settlement the tester is told nothing, its wait stands, the issue holds no slot, and its wake time is ahead |

The historical rig used two substitutes in addition to those in `internal/daemon/step_records_rig_test.go`.

- The rig registered the pane before restarting the test daemon and recorded the pinned client's contract on its claim.
  That daemon refused stale registrations and let already registered panes finish their turns before relaunching them.

- The rig ran each host's tool and reminder in Bun, one call at a time.
  It read the settlement from the tester's role topic and gave the reminder the delivery key.

The wrapper passes `OWNER_STEPS_CLIENT_EVIDENCE_DIR` to the runner as the directory for its transcript, logs and driver output.
