# phase-entry-holds.sh

- `phase-entry-holds.sh`

  the daemon logs `workflow: the conflict state at a phase entry` at the two moves of an issue into held that no row of its transition table makes, and at the start of the task that replaces a stopped one, driven against the real Dispatch server this checkout builds, on a database of its own, and the whole daemon booted with `dispatch_url` at it, over a PostgreSQL the caller names and a `nats-server` of the run's own, with two issues of one project, each given the plan `implementer reviewer`:
  each issue's gate opens while no pull request of it is recorded, and the daemon writes no phase-entry line for it;
  the first issue's reviewer fails its claim in reviewing, and the hold writes one line, stamped with the time of `workflow: a phase is held`, naming the issue's pull request as the store holds it;
  the second issue's task `a` is stopped in reviewing, and the stop writes one line, stamped with the time of `workflow: a task is stopped`, naming that pull request;
  a later version of the second issue's plan gives task `b` in place of `a`, and the start of `b`'s first step writes one line whose pull request is exactly what the store answers for task `b`.
  No GitHub, no cluster

```sh
LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  [LEGION_E2E_NATS_BIN=<nats-server>] bash scripts/e2e/phase-entry-holds.sh     # → "phase entry holds e2e: PASS in <n>s", exit 0
```

The live proof of the phase-entry line at the moves into held that do not pass through the workflow's `arrive`, run before the change merges.
It runs on any Linux host with `go`, `git`, `jj` 0.38 or later (the daemon's boot refuses to start without them), `awk`, `bun` (after `bun install` at the checkout's root) and `python3` (for [`lib/loopback-dsn.py`](./lib/loopback-dsn.md#libloopback-dsnpy)) — no Docker, no cluster, no GitHub, no deployed Dispatch.
`LEGION_TEST_PG_DSN` is required, its host must be loopback, and, as for [`step-records.sh`](./step-records.md#step-recordssh), the driver also creates Dispatch's own database on that server and drops it on exit, so the DSN's role must be allowed to create and drop databases and the server must offer `pgvector`.
The script starts no database, and the broker is the run's own.
The four checks of the run are [`lib/live-daemon-proof.sh`](./lib/live-daemon-proof.md#liblive-daemon-proofsh)'s;
before them the script refuses a host with no `bun` or no `node_modules`, and exports `LEGION_E2E_REPO_ROOT`, the checkout the driver builds Dispatch from (`require_dispatch_cli`).

| check | what it holds |
| :--- | :--- |
| `prerequisites` | as for [`handoff-records.sh`](./handoff-records.md#handoff-recordssh) |
| `broker` | that `nats-server`, with JetStream, listening on a loopback address of the run's own and ready |
| `driver` | a test binary of `TestPhaseEntryHoldsLive` (`internal/daemon/phase_entry_holds_live_test.go`, `-tags e2e`) |
| `proof` | the checks below, each printing what it drove and what it read back between its own `== <name>` and one line `ok <name>` or `FAIL <name>` |

The rig is the live driver of an owner's plan (`newOwnerStepsLive`, `internal/daemon/owner_steps_live_test.go`, over `ownerStepsRig`), with two issues of one project of the run's own (`OS<6 hex>`), each created with a spec and seeded at admitted with no design gate and no pull request.
Each issue's owner gives the plan `implementer reviewer` with `register_plan`, and a person's approval of its spec, which its architect registers, opens its gate.
Each fact of GitHub reaches the daemon through its own reads and its own intake, never through a write to its store: the fake GitHub API lists an issue's pull request from its implementer's completion on, so the completion's own read of the branch records it.
The proof reads the daemon's JSON log, which the rig keeps, with the reader of the conflict proofs (`decisionLines`, `internal/daemon/decision_lines_live_test.go`), and holds each line to its exact keys (`wantKeys`): a key the line leaves out or adds fails the check.
The rig's JSON handler writes each value of the line as `encoding/json` does, as production's handler does, since no value of the line has a `String` or an `Error` method.
Each expected value comes from the drive, from the move's own line of the same commit, or from the record read back from the store, and never from the line under test.
The record is read in one transaction: the issue, the place of the task in its plan, the pull request `record.Store.PullRequestOfTask` answers for that task, the line of phases the task walks (`workflow.LineOf`), the issue's phases rows and whether its tree lingers.
Before each move into held and before the later version, the proof reads the record once more, and the pull request it names then must hold the same keys and conflict state as after the move, so the record read back is the record at the move.

| check | driven by | read back as | the fault it catches |
| :--- | :--- | :--- | :--- |
| `no-entry-before-a-pull-request` | each issue given its plan, and its gate opened into implementing | the move's line `workflow: phase changed` into implementing; the store holds no pull request of the issue's tasks; and the daemon wrote no `workflow: the conflict state at a phase entry` for the issue | a write that changes the phase of an issue with no pull request logs the line |
| `failed-claim-hold` | the first issue walked through its implementer's step, which opens its pull request, into reviewing; its reviewer takes its task; the reviewer's shim connection closes and the fake runtime reports its process gone, and the runtime refuses each relaunch of it, as `sub_architect_live_test.go`'s failure step does, until the claim fails | the claim failed with `launch_failure_limit` launch failures, each launch since the failure a refused `Resume` of the reviewer's claim; the line `workflow: a phase is held` of the issue from `reviewing` for the reviewer; exactly one `workflow: the conflict state at a phase entry` for the issue since the failure was driven, stamped with that line's time, with exactly these keys: the issue's `project`, `issue`, `tree` and `generation`, `task` `a`, `phase` `held`, `from` `reviewing`, `heldFrom` `reviewing`, `heldForChildren` `false`, the pull request's `repo`, `pullRequest`, `state`, `head` and `base` and each value of its conflict state the record holds, its `stateReadAt` among them, the task's `line` and `place`, and `treeLingers`; no `entry` | the hold of a failed claim (`claimFailed`) writes no line, or one at another moment, or names another pull request or a value the record does not hold |
| `stop-task-hold` | the second issue walked the same way into reviewing, its reviewer working; its architect's `stop_task` of task `a` (`POST /legion/v1/tasks/stop`) | `200`; the line `workflow: a task is stopped` of task `a` from `reviewing`; exactly one phase-entry line since the stop was driven, stamped with that line's time, with the keys `failed-claim-hold` names, held from `reviewing` for the stopped task; the outbox's `step_stop` then suspends the reviewer once its turn ends | the stop of a task (`stopTask`) writes no line, or one at another moment, or names another pull request or a value the record does not hold |
| `replacement-first-step` | Dispatch stores version 2 of the second issue's `plan.md` with a block `:::plan_task{#b steps="implementer reviewer"}` inserted, and version 3 with the block `a` deleted; the architect gives version 3 with `register_plan` | `200` with one task `b`; the line `workflow: a stopped task starts again at its first step` of task `b`; exactly one phase-entry line since version 3 was given, stamped no earlier than the request and no later than that line, with the keys of the record read back on task `b`: `phase` `implementing`, `from` `held`, no `heldFrom`, the `entry` and `entryRaisedAt` of the implementer's phases row, raised by the start, the pull request's keys and conflict state exactly as `PullRequestOfTask` answers for task `b` once the start committed, or none of them where it answers none, and task `b`'s `line` and `place` `{"kind":"step","position":1}` | the start of the task that replaces a stopped one names a pull request the store does not answer for it, names one where it answers none, or names no entry |

A move whose entered task has no pull request while another task of the issue has one has no route in this release, since `register_plan` refuses a plan of two tasks, so the unit tests of `internal/workflow` cover it and this proof does not.

## A control to run by hand

The control makes `failed-claim-hold` fail with the code changed.
Both moves into held write the issue through the workflow's writer of an issue with plan rows, `putStanding` in `packages/daemon/internal/workflow/scope.go`, which logs the line through its call of `logPhaseEntry` after the write.
Remove that call, the last one in `putStanding`:

```go
	if err := e.logPhaseEntry(ctx, tx, prior, written, task, s.walk); err != nil {
		return record.Issue{}, err
	}
```

`no-entry-before-a-pull-request` still passes, since it wants no line, and `failed-claim-hold` fails at its count of lines once it has read `workflow: a phase is held`, with a line of this form:

```text
the conflict state at the hold of <KEY> for its reviewer's failed claim: the daemon wrote 0 lines "workflow: the conflict state at a phase entry" for <KEY> since the move was driven, want one stamped <time>, the time of its line <the held line>: []
```

A change that drops the line at a stop alone, and not at a failed claim's hold, passes `failed-claim-hold` and fails `stop-task-hold` at the same count, with the stop's own words in place of the hold's.

What the proof stands in for is what [`step-records.sh`](./step-records.md#step-recordssh) stands in for.
`PHASE_ENTRY_HOLDS_EVIDENCE_DIR` (default a fresh directory under `TMPDIR`, kept and printed) keeps the transcript, the `nats-server`'s log, the daemon's own, Dispatch's (`dispatch.log`) and the driver's output.
