# owner-steps.sh

- `owner-steps.sh`

  the plan the owner of an issue gives picks which of today's steps run and in which order, and one call finishes a step, driven against the real Dispatch server this checkout builds, on a database of its own, and the whole daemon booted with `dispatch_url` at it, over a PostgreSQL the caller names and a `nats-server` of the run's own, with eight issues of one project:
  the owner writes `plan.md` with one task `a` whose steps are `implementer reviewer` through the real `dispatch artifact` command and gives it with `register_plan` before the gate opens, and the issue walks implementing, reviewing, retro and merging with no planner and no tester launched, and GitHub's merge takes it to `verifying`, where its close waits for its checks, or on through it to `done` once they pass;
  `dispatch steps --issue <KEY>`, run as a person, prints task `a`'s two steps, then the retro and the merge;
  an issue given no plan walks the project's default steps and holds their rows;
  an issue given `implementer reviewer tester` launches its steps in that order and walks them to its merge;
  One control finishes the default walk, checks its rows, deletes those rows, and requires the same check to fail.
  Another deletes an issue's plan rows before its gate opens.
  The refusal controls give a plan with an undefined role and the plan `tester implementer reviewer`.
  Both plans are refused `409 PLAN_REFUSED`.
  a sixth issue's implementer finishes its step with one `handoff_complete` carrying its report, which the daemon writes as the Dispatch handoff record under its session and the tester's task carries;
  that tester declares a wait on the pull request's checks, which stands until the fake GitHub settles them while the issue keeps its admission slot (R58);
  the controls of those two are a completion with no report, the same completion sent again and sent again with another report, the issue before the wait, and a seventh issue whose CI never settles.
  The eighth issue's pull request moves during acceptance, and the architect returns the task to testing after sign-off leaves it waiting for attestation.
  No GitHub, no cluster

```sh
LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  [LEGION_E2E_NATS_BIN=<nats-server>] bash scripts/e2e/owner-steps.sh     # → "owner steps e2e: PASS in <n>s", exit 0
```

The live proof that the plan the owner of an issue gives picks which of today's steps run, run before the change merges.
It runs on any Linux host with `go`, `git`, `jj` 0.38 or later (the daemon's boot refuses to start without them), `awk`, `bun` (after `bun install` at the checkout's root) and `python3` (for [`lib/loopback-dsn.py`](./lib/loopback-dsn.md#libloopback-dsnpy)) — no Docker, no cluster, no GitHub, no deployed Dispatch.
A build Job runs it as the script step `script:scripts/e2e/owner-steps.sh` ([`daemon-go-job.sh`](./daemon-go-job.md#script-steps)), where the step's `DATABASE_URL` stands for `LEGION_TEST_PG_DSN`; the step needs these tools and judges the run by these checks:
Tools: `go`, `git`, `jj`, `awk`, `bun`, `python3`.
Cases: `prerequisites`, `broker`, `driver`, `proof`.
`LEGION_TEST_PG_DSN` is required, its host must be loopback, and, as for [`step-records.sh`](./step-records.md#step-recordssh), the driver also creates Dispatch's own database on that server and drops it on exit, so the DSN's role must be allowed to create and drop databases and the server must offer `pgvector`.
The script starts no database, and the broker is the run's own.
A run takes two to five minutes, most of it building Dispatch and the driver; two runs measured on a loaded host with a warm Go build cache took 44 s and 36 s, 7 to 17 s of it building the driver.
The four checks of the run are [`lib/live-daemon-proof.sh`](./lib/live-daemon-proof.md#liblive-daemon-proofsh)'s;
before them the script refuses a host with no `bun` or no `node_modules`, and exports `LEGION_E2E_REPO_ROOT`, the checkout the driver builds Dispatch from and runs the CLI out of.

| check | what it holds |
| :--- | :--- |
| `prerequisites` | as for [`handoff-records.sh`](./handoff-records.md#handoff-recordssh) |
| `broker` | that `nats-server`, with JetStream, listening on a loopback address of the run's own and ready |
| `driver` | a test binary of `TestOwnerStepsLive` (`internal/daemon/owner_steps_live_test.go`, `-tags e2e`) |
| `proof` | the checks below, each printing what it drove and what it read back between its own `== <name>` and one line `ok <name>` or `FAIL <name>` |

Nothing of the plan's path is stood in for.
Dispatch is the real server this checkout builds, the daemon is the whole daemon with `dispatch_url` at it, and `register_plan` reads the plan's version from Dispatch with the daemon's own client.
The rig is the package's rig of an owner's plan (`ownerStepsRig`, `internal/daemon/owner_steps_rig_test.go`), over eight issues of one project of the run's own (`OS<6 hex>`), each created with a spec and seeded at admitted with no design gate and no pull request, so nothing of an issue starts before a person approves its spec and its architect registers it.
Its walk takes the plan the owner gives and the answer of each step's agent (`walkSteps`), so a later check walks another plan or a failed step with the same rig.
Each fact of GitHub reaches the daemon through its own reads and its own intake, never through a write to its store: the fake GitHub API lists the issue's pull request from the implementer's completion on, so the completion's own read of the branch applies the opened; a review is a person's on the run's broker; the merge is GitHub's envelope there.
The owner writes with the real `dispatch` CLI under bun in the architect's session, and the reader of the steps is the same CLI as the person who set the project up, with their personal token.

| check | driven by | read back as | the fault it catches |
| :--- | :--- | :--- | :--- |
| `plan-written` | the owner's session writes `plan.md` on the first issue with one block `:::plan_task{#a steps="implementer reviewer"}` through `dispatch artifact` | the daemon's own client reads version 1 with one `plan_task` block `a` whose `steps` is `implementer reviewer` | Dispatch drops the `steps` attribute of a block, or keeps no blocks for a version |
| `plan-registered` | `POST /legion/v1/plans/register` with the architect's grant and version 1, while the issue stands at admitted | `200` with the plan at version 1 and one task `a` naming `implementer` and `reviewer` | the route refuses an owner's plan this release carries out, or reads another version |
| `walk-implementer-reviewer` | the spec approved and registered; the walk of the plan: the implementer's completion, a person's approving review, the retro, GitHub's merge | the issue stands in implementing, reviewing, retro and merging in turn, then leaves merging for `verifying`, where its close waits for its checks, or for `done` once they pass, and no planner and no tester was ever launched | the walk runs today's line, or a step the plan does not name |
| `steps-read` | `dispatch steps --issue <KEY>` as the person | the header `<KEY>: 4 steps in 1 tasks`, task `a`'s step 1 implementer and step 2 reviewer, then the retro and the merge, each ended `passed` with an agent | a step record names the task `default` or the place of today's line |
| `walk-default-steps` | the second issue, given no plan, walked from planning to its merge, the architect signing off its acceptance | the seven phases from planning to merging in turn, then `verifying` or `done`; `issue_plans` version 0 of the source `default`, `plan_tasks` task `default` ending `done`, `plan_steps` at places 1 to 5, one start of each step in `step_starts`, and the seven records of task `default` in `dispatch steps` | an issue with no plan gets no rows of the default steps, or its walk drops one |
| `control-default-rows-deleted` | the third issue, given no plan, finishes the default walk and passes `defaultRowsHold`; then `deletePlanRows` deletes that issue's rows from `plan_steps`, `plan_tasks` and `issue_plans` | the same `defaultRowsHold` check passes before deletion and fails afterward, saying that issue's `issue_plans` rows are `[]` | that check passes whatever the store holds |
| `control-refused` | `register_plan` of a plan whose task `a` names `implementer checker` | `409 PLAN_REFUSED` with the reason `step 2 of task a names the role checker, which neither Legion, the plan nor the repository's .legion/roles defines.`, and no plan rows | the route takes a role nobody defines |
| `control-no-plan-rows` | the fourth issue given the plan `implementer reviewer`, with its rows deleted before its spec is registered | it starts a planner, and the check of `walk-implementer-reviewer` fails on it, naming planning as its first step | that check passes on an issue that walks today's line |
| `control-tester-first` | `register_plan` of the fifth issue's plan whose task `a` names `tester implementer reviewer`, while it stands at admitted | `409 PLAN_REFUSED` with the one reason `step 1 of task a names tester, and no step before it names the role implementer, whose pull request tester reads; a role of the issue's plan that reports pass or fail needs none. This release of Legion does not carry it out yet.`, and no plan rows | the route takes a step that reads a pull request no step before it opens |
| `walk-any-order` | the fifth issue given the plan `implementer reviewer tester`, its spec approved and registered; the walk of the plan: the implementer's completion, a person's approving review, the tester's pass, the retro, GitHub's merge | its implementer, its reviewer and its tester first launched in that order, then its merger; `dispatch steps --issue <KEY>` as the person prints the header `<KEY>: 5 steps in 1 tasks`, task `a`'s step 1 implementer, step 2 reviewer and step 3 tester, then the retro and the merge, each ended `passed` with an agent | the walk runs the steps in the order of the default steps rather than the plan's, or the route refuses a plan in another order |
| `control-report-required` | the sixth issue given the plan `implementer tester`, its gate opened, and its implementer's completion at the head with no `report` | `400 HANDOFF_REPORT_REQUIRED`: the issue stands in implementing, no tester was launched, and the record check of `one-call-completion` fails on it | the route takes a completion of a phase whose record its role writes with no report, or the record check passes where no record was written |
| `one-call-completion` | the same completion carrying its `report`, one JSON object naming the head | `200`; Dispatch holds one `implement` record of the issue, its author the session the implementer's claim registered and its body that report byte for byte; `dispatch handoff-read --issue <KEY> --phase implement` as the person prints that record and its body; the tester's task carries the report with the implementer, the session, the record's version and `Handoff commit: <head>` | the worker has to write the record itself, the daemon writes it under another session or re-encodes the body, or the next step's task names only a command to read it |
| `control-retry-changed` | the same completion sent again, then sent again with another report | `409 HANDOFF_ALREADY_RECORDED`, then `409 HANDOFF_RETRY_CHANGED`; Dispatch still holds the one record the first call wrote, and the record check fails on the changed report | a retry after a lost answer writes a second record or advances the step again |
| `control-slot-held-without-wait` | the sixth issue after its tester took its task and before it declared a wait | `admission.active` names the issue and no wait of it stands, so the check of `declared-wait-keeps-slot` fails on it | that check passes whatever the state holds |
| `declared-wait-keeps-slot` | the tester's declaration through `POST /legion/v1/claims/wait` on the pull request's checks, with a wake time two hours out | `200` with the declaration; the state's record of the issue names that wait, and for three seconds after it does `admission.active` still names the issue: one slot serves one issue through its waits (R58) | a declared wait gives the issue's admission slot back, or the state says nothing of the wait |
| `ci-settles-the-wait` | the fake GitHub's settlement of the pull request's checks on the run's broker | the daemon tells the tester's role topic of that pull request; the session's news report answers `{"ended":true}`; no wait of the issue stands, `admission.active` still names it, and the clock is still before the wake time | CI's settlement reaches no waiting worker, or the wait ends only at its time |
| `control-ci-unsettled-keeps-the-wait` | the seventh issue walked the same way, its tester's wait declared and no settlement published | for three seconds the tester is told nothing, its wait stands, the issue keeps its slot, and its wake time is still ahead | the wait ends with no settlement, or a worker is woken before its wake time with nothing to read |
| `acceptance-wait-returns-to-testing` | the fake GitHub moves the eighth issue's pull request during acceptance; the architect signs off, then calls `request_backward_move` on the waiting task | no merge run on the old evidence; the same task, plan and branch return to testing; Dispatch records the tester, reviewer, fresh acceptance and merger at the new head | an acceptance waiting for attestation cannot return to testing, the new runs read the old head, or the old evidence starts a merger |

The default-row control runs `walkDefault` to the merge before it deletes any rows.
The unchanged `defaultRowsHold` must pass on that issue first.
Then `deletePlanRows` deletes only that issue's rows from `plan_steps`, `plan_tasks` and `issue_plans`.
The same checker must then report `<KEY>'s issue_plans rows are [], want one version 0 of the source default`.
The deletion follows the merge because a running step's completion requires its stored task and run.

The manual negative control makes an owner's two-step plan run the project's default line instead.
In `packages/daemon/internal/workflow/plan.go`, change only the condition in `planFirstStep`, immediately before its call to `passOverOwners`:

```diff
-	if takesNoPlan(group) {
+	if true {
```

Do not change `takesNoPlan` itself or the plan-registration path.
This forces the default-plan branch when the gate opens, after the owner registers `implementer reviewer`.
The branch removes the owner's plan and stores the project's default plan before its first task starts.
Run `bash scripts/e2e/owner-steps.sh` with the prerequisites above.
`plan-written` and `plan-registered` must pass first.
Expected failure (not recorded output): `walk-implementer-reviewer` fails with `first step is planning, want implementing`.
A failure before that assertion does not establish the control.
Restore the condition before the normal proof.

What the proof stands in for is what [`step-records.sh`](./step-records.md#step-recordssh) stands in for.
`OWNER_STEPS_EVIDENCE_DIR` (default a fresh directory under `TMPDIR`, kept and printed) keeps the transcript, the `nats-server`'s log, the daemon's own, Dispatch's (`dispatch.log`) and the driver's output.
