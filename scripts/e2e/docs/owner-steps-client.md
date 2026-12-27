# owner-steps-client.sh

- `owner-steps-client.sh`

  the calls the `legion` tool makes for an owner's plan, made by the plugin's own daemon client (`createLegionDaemonClient` under bun, each grant from `mintClaimGrant`, each completion through the phase op `executePhaseOp`) against the whole daemon booted with `dispatch_url` at the real Dispatch server, over six issues of one project:
  `register_plan` with the architect's grant is taken, and `register_plan` and `stop_task` with an implementer's are refused `403 ARCHITECT_REQUIRED`;
  a tester's `handoff_complete` with `return_to 1` returns task `a` to its step 1, and `return_to 2` is refused `409 RETURN_REFUSED`;
  `stop_task` holds the issue `task-stopped`, and the stopped task's report is refused `409 HANDOFF_NOT_CURRENT_PHASE`, as a report of the phase `held`;
  the pinned older plugin reads state during the turn its pane was in at upgrade, its report after the stop is refused, and its own registration is refused `409`;
  each host's own `legion` tool, Oh My Pi's and Claude Code's, finishes an implementer's step with one `handoff_complete` carrying its report, which the daemon writes as the Dispatch handoff record under the implementer's session and the tester's task carries, and the tester's `declare_wait` on the pull request's checks gives the issue's admission slot back until the fake GitHub settles them and the host's own phase reminder reports that news.
  No GitHub, no cluster

```sh
bazel test //scripts:owner_steps_client_test
```

Running `bash scripts/e2e/owner-steps-client.sh` also invokes this Bazel target.
Bazel provides PostgreSQL, NATS, Dispatch, the built `dispatch` CLI and both clients; the test does not fetch source or dependencies.
Each client is a bundle that a build action makes inside the client's own tree ([`lib/bundle-owner-client.sh`](../lib/bundle-owner-client.sh)), so all the code it runs but the program itself is that tree's:
`//scripts:owner_steps_client` holds this checkout's, and `//scripts:owner_steps_client_earlier` the pinned release's, built from that release's source and frozen install.
A bundle holds its tree's contract fixtures beside it, since the client counts its contract from the fixtures of the nearest checkout above its own file.
The driver is `TestOwnerStepsClientLive` (`internal/daemon/owner_steps_client_live_test.go`, `-tags e2e`), on the owner's rig (`ownerStepsRig`, in `internal/daemon/owner_steps_rig_test.go`) over six issues of one project of the run's own, with the project's `default_steps` named so the state the client reads carries the key.
Each call is one run of a client under bun.
`scripts/e2e/owner-steps-client-calls.ts` is the program of both, with fixed imports of `packages/pi-shared`.
`owner-steps-client.ts` is this checkout's entry, which adds the hosts' tools, and `owner-steps-client-earlier.ts` is the pinned release's, which has none, since the pinned install leaves the two plugins out.
The program makes the call as `packages/pi-legion/src/tools.ts` and `packages/pi-shared/src/legion-phase-ops.ts` make it, and prints what the client answered or threw as one JSON line.
The line also holds each contract that the client stated in `Legion-Plugin-Contract`, read off its requests, and the driver fails a call that stated any other than the daemon's own, or 371 for the pinned client.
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
The test checks the floor entry and the pinned client's contract separately; an ordinary increase to the daemon's current contract needs no pin update.

If the floor changes, select the first main commit that contains the new entry, and update the pin and the expectations in `olderClient`.
If the existing `packages/daemon/internal/daemon/owner_order.txt` prefix does not reach that commit, refresh it with `bash scripts/daemon-contract-order.sh <pinned-commit>` from a checkout with main's history.
The driver stamps the saved first-parent prefix, then appends entries not in the prefix in ID order.

| check | driven by | read back as | its control, which must fail the check |
| :--- | :--- | :--- | :--- |
| `older-client-tree` | the pinned client archive and the driver's contract stamp | the floor is the pinned entry, and the archive reports the first main build's contract, at or above the floor and below the current daemon | an archive reporting another contract or a changed floor is refused |
| `control-client-plan-version-absent`, `client-register-plan` | `planRegister` with the architect's grant, version 1 of the first issue's `plan.md` | `200` with version 1 and one task `a` naming `implementer` and `tester` | the same call naming version 2, which Dispatch does not hold: `409 VERSION_NOT_IN_DISPATCH` |
| `client-phase-worker-refused` | `planRegister` and `taskStop` with the implementer's grant | each `403 ARCHITECT_REQUIRED` | the architect's `200` above |
| `client-return-to` | the tester's phase op `handoff_complete {verdict fail, return_to 1, report}` | taken; the issue stands in implementing and task `a`'s step 1 started a second time | `control-client-return-to-refused`: `return_to 2`, the tester's own place, is refused `409 RETURN_REFUSED` and the second issue stays in testing; its pass after that is taken |
| `older-client-reads` | the fourth issue's tester, registered with the current daemon and recorded under the pinned client's contract before restart | the pinned client reads state using its own claim credential, exposes `planRegister` and `taskStop`, parses the held issue as held from testing, and gets `409 HANDOFF_NOT_CURRENT_PHASE` naming `held` on a stopped handoff; registration at its own contract is refused `409` | — |
| `client-stop-task` | `taskStop` of task `a` with the architect's grant | `200 {}`, and the issue held `task-stopped` | task `zz`, which the plan does not hold: `404 TASK_NOT_FOUND` |
| `client-stopped-report-refused` | the stopped task's tester's phase op `handoff_complete` | `409 HANDOFF_NOT_CURRENT_PHASE`, its message naming the phase `held` of the issue: the workflow core keeps no stopped state and reads a held task as a phase no role works | the second issue's taken pass |
| `control-<host>-report-required` | the fifth issue (`omp`) or the sixth (`claude`), given the plan `implementer tester`, its gate opened and its pull request opened; the implementer's `handoff_complete` through the host's tool with no `report` | refused for want of its report: the issue stands in implementing, no tester was launched, and the record check of `<host>-one-call-completion` fails on it | — |
| `<host>-one-call-completion` | the same call carrying its `report`, one JSON object naming `@-` as its head | taken; Dispatch holds one `implement` record of the issue, its author the session the implementer's claim registered and its body that report byte for byte; `dispatch handoff-read --issue <KEY> --phase implement` as the person prints it; the tester's task carries the report with the implementer, the session, the record's version and `Handoff commit: <head>` | `control-<host>-report-required` |
| `control-<host>-retry-changed` | the same call through the tool again, then with another report | `409 HANDOFF_ALREADY_RECORDED`, then `409 HANDOFF_RETRY_CHANGED`; the one record the first call wrote stands | the record check on the changed report |
| `<host>-declared-wait-gives-slot` | the tester's `declare_wait` through the host's tool on the pull request's checks, with a wake time two hours out | the declaration; `admission.active` names the issue no more, and the state's record of it names that wait | `control-<host>-slot-held-without-wait`: before the wait `admission.active` names the issue |
| `<host>-ci-settles-the-wait` | the fake GitHub's settlement of the pull request's checks on the run's broker; the host's reminder told of that delivery (`news` with its key) | the daemon tells the tester's role topic of that pull request; the host's report of the news on its wait is answered `{"ended":true}`; the issue takes its admission slot back, with no wait standing, before the wake time | `control-<host>-ci-unsettled-keeps-the-wait`: for three seconds before the settlement the tester is told nothing, its wait stands, the issue holds no slot, and its wake time is ahead |

Two things are stood in for, beside what [`step-records.sh`](./step-records.md#step-recordssh) stands in for:

- no historical daemon registers the older pane: the current daemon refuses stale registrations but lets an already registered pane finish its turn before relaunching it, so the rig registers the pane before the restart and records the pinned client's contract on its claim;

- no Oh My Pi and no Claude Code process runs: each host's tool and reminder run in the script's own bun process, one call at a time, and the driver plays the session, reading the settlement off the tester's role topic and handing its key to the host's reminder as the host hands a delivery it injected.

`OWNER_STEPS_CLIENT_EVIDENCE_DIR` (default a fresh directory under `TMPDIR`, kept and printed) keeps the transcript, the `nats-server`'s log, the daemon's own, Dispatch's (`dispatch.log`) and the driver's output.
