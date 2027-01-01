# Owed start model

A worker of the Legion daemon is owed a start while it has work and no process.
This model states what starts such a worker, and what takes the start away: a pause and its resume, a restart of the daemon, the end of a pod, and an issue that leaves the workflow and comes back.
It checks that an owed start always has something that will make it, and that one debt never gives two starts.

## Files

| File | What it holds |
| --- | --- |
| `owed_start.qnt` | The model. The constant `STARTS` gives the places where a behaviour begins, each with its claims, its pod and its budget. |
| `owed_start_checks.qnt` | The instances that the checks run. |
| `faults/` | The planted faults, each a patch of `owed_start.qnt` that breaks the one property the manifest names. |

## What the model states

A claim is the daemon's record of one worker.
The model has two kinds, because two different things start them:

- **A task claim** (planner, implementer, reviewer) works on a Dispatch task.
  Only a read of the task roster starts it.

- **The architect** is started by rows of the outbox.

Each action is one step of one process.
Paths are below `packages/daemon/internal/`.

| Model action | Go it states |
| --- | --- |
| `workComes`, `workEnds`, `idleSessionEnds` | The environment: a worker gets work, does it, and its idle session ends. |
| `rowRuns` | The outbox runs the architect's start row (`outbox.supervise`, `daemon/outbox.go`). A pause holds the row (`outboxPauseFree`, `record/store.go`). |
| `rosterReads` | One read of a task by the roster (`taskIssueQueue.requestRoster`, `readRoster`, `daemon/task_reconcile.go`; `taskLaunchAllowed`, `runSelectedTask`, `daemon/task_launch.go`; `Machine.StartTaskProcess`, `supervise/machine.go`). |
| `runtimeAnswers` | The runtime starts the process, or the pod refuses it for want of a slot (`recordAwaitedPod`, `supervise/machine.go`; `deferRead`, `daemon/task_reconcile.go`). A new pod gets a slot for each claim that the issue has (`takeClaimSlots`, `runtime/sandbox/podkind.go`). |
| `pauseBegins` | A pause ends no session. It holds the start rows, each task start and the replacement of a pod (`taskWorkHold`, `daemon/task_launch.go`; `Machine.pauseGate`, `supervise/pause.go`; `readReplacement`, `daemon/podupdate.go`). |
| `pauseDropsStart` | The turn of a paced task start comes under the pause, and the start is given up (`wakeNow`, `supervise/wake.go`). |
| `resume` | The resume wakes the start rows and asks the roster for every task (`projectPause.Resumed`, `daemon/pause.go`). |
| `restart` | A daemon stops and the next one boots, with the roster read of the boot. |
| `bootRequeues`, `bootLaunches` | The boot finishes the launches that the last daemon left (`launchUnfinished`, `releaseUnfinishedClaim`, `daemon/boot_relaunch.go`; `Machine.ReleaseUnfinishedLaunchAt`, `supervise/machine.go`). |
| `issueLeaves`, `leaveEnds` | The leave queues a row that ends the session of each worker, and a person's leave also marks its claim as stopped in the database (`superviseIssueClaims`, `workflow/engine_workers.go`; `Engine.beginLinger`, `workflow/linger.go`; `store.QueueClaimStop`, `store/claims.go`). The row ends the session, or the release of the task does so before it (`releaseSelectedTask`, `daemon/task_launch.go`). |
| `issueComesBack` | The return waits for the end of the processes and gives the task to the worker anew. It raises the issue's generation, so a row of the leave that runs later does nothing (`outbox.supervise`). The first launch of the new attempt lifts the mark of the leave (`Machine.TakeNewTaskAttempt`, `supervise/budgets.go`; `Machine.LiftStopBefore`, `supervise/end.go`). |
| `roundReplacesPod` | The walk of the update rounds finds that every claim is read in the pod that a start waits for, and replaces that pod once no worker in it has an unfinished task (`walkPodUpdates`, `walkOwnsPod`, `groupPod`, `forgetLeftPods`, `readRoundHolds`, `daemon/podupdate.go`). |
| `podIsLost`, `podEnds` | A pod ends with the processes in it, and the roster reads the task of each (`Machine.displaced`, `endedFromOutside`, `queueEndedTaskClaim`, `supervise/repoint.go`; `taskClaimObservation`, `wakeTaskClaimSlot`, `daemon/task_launch_observation.go`). |

## Properties

| Property | Kind | Claim |
| --- | --- | --- |
| `owedStartHasAWaker` | hold | A claim that is owed a start and has no process has something that will start it: a launch under way, a start row, a place in the boot's list, or a roster read that can start it. A resume and a return each ask for that read. |
| `oneDebtGivesOneStart` | hold | No process starts for a claim that is owed none. |
| `owedStartComes` | hold, temporal | An owed start comes at last, unless the project is paused or the issue is out of the workflow. It assumes that each step that the daemon or its runtime makes by itself is made at last, and that each worker ends its work. |

`owedStartHasAWaker` is the promise that a lost wake breaks, and a search finds its shortest counterexample.
`owedStartComes` also refuses a waker that never leads to a start.

## Planted faults

Each fault breaks the one property that its row names.
The steps are those of its shortest counterexample.

| Fault | What is wrong | Breaks | Steps |
| --- | --- | --- | --- |
| `resume-asks-no-roster` | The resume does not ask the roster again. Nothing in the daemon did this; the fault shows that only this read starts a worker after a pause. | `owedStartHasAWaker` | 3 |
| `requeue-marks-no-debt` | The boot puts an unfinished launch back in the queue and does not mark that it owes the launch, so the next restart loses it. | `owedStartHasAWaker` | 4 |
| `left-pod-still-counts` | A pod that only an ended worker used still counts as a pod of the issue, so no update round opens over the pod that a start waits for. | `owedStartHasAWaker` | 9 |
| `pod-end-leaves-the-claim-running` | A worker whose pod ended stays recorded as running. | `owedStartHasAWaker` | 3 |
| `stop-mark-outlives-the-return` | The start that a return makes does not lift the stop mark of the leave, so the next daemon reads the worker as stopped. | `owedStartHasAWaker` | 6 |
| `launch-keeps-the-debt` | A launch does not clear the mark that a boot owes it, so a later boot starts the worker again for nothing. | `oneDebtGivesOneStart` | 10 |

## Bounds

A behaviour begins in one of three places:

| Claims | Pod | What may happen at `ci` |
| --- | --- | --- |
| One implementer, owed its first start | Has its slot | New work once, two pauses, two restarts, one leave |
| One architect, owed its first start | Has its slot | New work once, two pauses, two restarts |
| Planner, implementer and reviewer, the planner owed its first start | None yet | New work twice, one lost pod |

A pause, a restart and a leave act on each claim whatever the others do, so a second claim beside the first would show nothing more.
Only the pod joins claims, so only the third place has more than one.
The `deep` depth has one more of most of these, and a pause in the third place.

## Assumptions

- **No clock.**
  Each step may happen at any time after it can happen, so the model checks also orders that the real delays make unlikely.

- **A roster read is used up.**
  A read under a pause, or while the issue is out of the workflow, starts nothing and does not come again by itself.
  In Go, a read that waits behind another one can come later and hide a lost wake.
  The model takes the worst case.

- **A launch may finish under a pause.**
  In Go, the gate holds a launch that has not reached the runtime.
  The model lets each launch wait or finish.

- **A restart is one step.**
  The end of the daemon, the boot and its first record are not divided.

- **A round of a pod is one step.**
  It opens and replaces the pod at once.

## What the model leaves out

- A pause's stop of a worker.
  The daemon makes none.
  It still ends the stops that an earlier release queued, and makes the starts that such a stop owes.

- A project release.
  It waits for unfinished tasks, and the next boot's roster read is the one of a restart.

- The rate and the order of paced starts.
  A paced start counts as launching.

- Launches that fail, and the budget that ends them.

- The reasons for which a roster read puts a start off and asks for itself again: a former agent of the task that still runs, a report that the launcher has not sent yet, or a worker that still runs in the issue's earlier tree.
  The model's read stays asked for only while the pod that refused the start stands.

- An architect that exits while its issue is open, or whose process dies.

- The project's controller, and a stop that a person asks.

- A take that Dispatch answers only after the return.

- A park of an issue in verification by the project's controller.
  Its return keeps the issue's generation.

- A worker's own exit.

- The comparison with the Go.
  No test replays the model's behaviours against the daemon's code.

## Run it

```sh
bazel test //tests/models:formal_model_owed_start
```

The target runs the `ci` depth: the simulation draws seeded behaviours and looks for each planted fault, and TLC goes through every state of the instance, 7,056 distinct states, the deepest after 23 steps.
`models run owed-start --depth deep` also checks `owedStartComes`, with the tools that [Tools](../README.md#tools) names.
