# parent-waits.sh

`parent-waits.sh` runs the daemon against a PostgreSQL database and a fresh NATS broker per case.
The Go tests drive a whole daemon through the Dispatch and GitHub stand-ins.
Most cases run on the current task wire: a task stand-in in front of the Dispatch board (`taskFront` in `parent_waits_tasks_live_test.go`) serves each issue's workflow snapshot, task takes, launch bindings, releases and the verified close.
It refuses to close a parent while a child is open (`CLOSE_CHILD_OPEN`), and it makes a task that needs a task bound to a child ready only once that child is done.
`TestComposedWorkflowOpenChildLive` in `composed_workflows_needs_live_test.go` checks the same readiness rule against real Dispatch.

```sh
bazel test //scripts:parent_waits_released_and_closed_test //scripts:parent_waits_no_child_input_test \
  //scripts:parent_waits_older_wire_test //scripts:parent_waits_held_boot_test \
  //scripts:parent_waits_stream_orders_test //scripts:parent_waits_restart_orders_test \
  //scripts:parent_waits_listing_orders_test
```

`bash scripts/e2e/parent-waits.sh --list-parts` lists the parts.
Pass a part to run it by hand, an exact Go test name after the part to run only that case, or no arguments to run every part.
For example, `bazel test //scripts:parent_waits_released_and_closed_test --test_arg=TestParentWaitsLive` runs only the released-child case on the original target.
Running by hand requires `go`, `awk`, `python3`, and `LEGION_TEST_PG_DSN` for a PostgreSQL server on loopback.
Set `LEGION_E2E_NATS_BIN` to use an existing `nats-server` executable.
Bazel supplies the database, broker and Go driver and gives each part a 60-second deadline.
The script compares `PARENT_WAITS_DECLARED_PARTS` from Bazel with its matrix and exits 2 when the lists differ.

| Part | Case | What the driver asserts |
| :--- | :--- | :--- |
| `released-and-closed` | `TestParentStartupCatchUpOnce` | An already slotted parent's architect registers and receives its startup catch-up before a held start gives it work. A start queued at boot and a saved, unmarked start from an older daemon each deliver the assignment without sending a second catch-up. A later answer reaches the same running architect in a new catch-up, and reissuing its start sends no third catch-up. |
| `released-and-closed` | `TestParentWaitsLive` | On a default plan with a preceding task, a task bound to the child and a tester that needs the child's result, the architect's todo releases the child and the child's task starts once. Only the tester waits: the parent keeps its slot and preceding attempt, a later owner plan's independent reviewer starts while the child is open, and the daemon never asks to take the tester before Dispatch makes it ready. Dispatch refuses the architect's close over the open child. The child's verified close starts the tester once and then the parent's own close at a later revision. The stand-in's final ledger holds the takes and close requests the case advertises and no other, and no effect happens twice (see below). |
| `released-and-closed` | `TestAClosedChildThatIsATreeOfItsOwnMovedToInProgressKeepsItsParentLive` | A person's move of a closed child that was a tree of its own to `in_progress` without a Legion label leaves the parent's work and durable outbox history undisturbed before and after the child's event. |
| `no-child-input` | `TestParentWaitsWithoutAChildInputLive` | A default plan and an owner plan that bind no task to their open child start their work beside it and keep their slots, with no wait on the child. Dispatch refuses each parent's own close while the child is open, and the child's close starts a new close decision at a later revision. The stand-in's final ledger holds the takes and close requests the case advertises and no other. |
| `older-wire` | `TestParentWaitsOnTheOlderWireLive` | Dispatch serves a plan whose tasks name no role (`PositionalPlan`), so admission judges the root's waits on its open children as without the task workflow. The release of a child moves the implementing root to `awaiting_children` with no slot, and its implementer and architect are told; the implementer's completion after the release is refused and changes nothing; and a root that already waited on its open child before the conversion keeps that wait. |
| `held-boot` | `TestAnEqualSequenceTodoListingOfAClosedOwnTreeChildKeepsItsParentLive` | An already-applied `todo` at the same sequence in the boot listing cannot replace the child's recorded close or disturb the parent's work. |
| `stream-orders` | `TestTheParentsWorkThroughEachStreamOrderOfItsChildsCloseLive` | Order rows 1 and 2, below. |
| `restart-orders` | `TestTheParentsWorkThroughARestartAroundItsChildsCloseLive` | Order rows 4 to 7, below. |
| `listing-orders` | `TestTheParentsWorkThroughABootListingAroundItsChildsCloseLive` | Order rows 8 to 12, below. |

### The close orders

The three order parts race a child's close against its echoes, a restart or a boot listing on the task wire, one tree a row, in one daemon, beside a parent whose plan binds no task to its open child.
In every row an earlier release's own `testing` write of the child sits in the child's log before the close, as a historical input: the daemon writes no `testing` now.
Dispatch closes the child on the daemon's request.
The stand-in holds the child's events from that echo on, and in the restart and listing parts its parent's `child.status` events too, until the row sends or discards them.
The stand-in records an accepted close only after it has published the close's event and the parent's `child.status` event, so when a row reads the close, the stand-in already holds the close's event, and in the restart and listing parts the parent's event too.
The row then checks that the stand-in holds the echo, the close and any move of a person, in that order.
After the row's delivery it checks which of those events the stand-in sent, in which order, and which it discarded, and that it holds none.
Each row checks that Dispatch refuses the parent's close while the child is open, that the parent keeps its slot and preceding attempt, that only the task that declares the child's result waits, that it is taken once and only while ready, that the child's task is taken and closed once, that the parent is closed once, and that no effect happens twice for one input.
A row where a person moves the child to `in_progress` after the close (rows 6, 7, 10 and 11) adds no task: a bare `in_progress` requests no next change, so the child's passed task still stands and the daemon asks Dispatch to close the child again at the person's revision.
In rows 7, 10 and 11 the child's own architect then moves it to `testing`, a display stage no person writes (R47 in INFRA-3570); the display stage is no condition of the close.
Each of these rows checks the second close, that the declared consumer is taken only after it, and that the child's task is taken once.
After a restart the daemon relaunches the child's claim, so a restarted row counts the child's task takes, not its process starts.
The parent with no child input starts its work, keeps its slot, and has its own close refused until a person closes its child.

An effect here is something the daemon did, as the receiver saw it: a process the fake runtime started, a take or close the Dispatch stand-in accepted, or a notice the daemon published (its `outbox notice published` line).
Each case counts those effects; a notice row published twice, or a notice whose text matches one already published for the same issue and input, fails the case.
`TestParentWaitsLive` and `TestParentWaitsWithoutAChildInputLive` end by comparing the stand-in's final ledger with the takes and close requests they advertise, over 2 seconds: any take beyond them, a refused or not-ready attempt included, and any close request beyond them, fails the case.
A person's move of the child after its close is a new input: the notices the daemon writes after that move are counted apart from the ones before it.
A notice row the outbox writes but never publishes is not an effect and is listed, not counted: for example, a catch-up that a newer catch-up for the same architect replaced before it was sent.

| Row | Part | Order on the task wire | Held events the row sends |
| :--- | :--- | :--- | :--- |
| 1 | `stream-orders` | The earlier echo, then the close, reach the stream after the daemon asked the close. | The echo, then the close. |
| 2 | `stream-orders` | The close reaches the stream before the earlier echo. | The close, then the echo. |
| 4 | `restart-orders` | The daemon stops before the echo and the close reach it; they reach the stream while it is down. | The child's and the parent's, while the daemon is down. |
| 5 | `restart-orders` | The echo and the close never reach the stream; the boot's listing and the child's history carry them. | The parent's alone; the child's are discarded. |
| 6 | `restart-orders` | As row 5, with a person's move to `in_progress` after the close. | As row 5. |
| 7 | `restart-orders` | As row 6, with the child's own architect's move to `testing` after the person's move. | As row 5. |
| 8 | `listing-orders` | The boot lists the child as it stood before its close; the echo and the close reach the stream while the daemon is down. | As row 4. |
| 9 | `listing-orders` | As row 8, with the echo and the close reaching the stream only after the boot applied the listing. | The child's and the parent's, after the boot. |
| 10 | `listing-orders` | The boot lists a person's move to `in_progress` after the close, then the child's own architect's move to `testing`; their events reach the stream after the boot. | As row 9. |
| 11 | `listing-orders` | As row 10, with events that never reach the stream: the boot's listing and the child's history alone carry them. | As row 5. |
| 12 | `listing-orders` | The boot lists the close over the earlier echo; the events reach the stream after the boot. | As row 9. |

The table has no row 3, a person's move of the child to `todo` as Dispatch closes it.
That move requests new work (R22 in INFRA-3570), which the daemon does not record yet, so no live case asserts what follows it.

No live case holds a listing row behind an unrelated delivery stalled at the boot.
No live case answers the boot's history read with HTTP 503 and lets the refresher's retry read it again; `boot_listing_write_test.go` covers that retry.

The script runs `TestParentWaitsTemplate` once per invocation.
It creates a connection-disabled database template and drops it after the case runner returns.
Each case gets its own database cloned from the template and its own driver process.
Each case gives its Go driver a 50-second deadline, so a wait that never ends gives up and prints its diagnostics inside the part's 60-second Bazel deadline.
With Go test wrapping enabled, Bazel receives one JUnit report for the selected cases.
The script records the required case names before it starts them, so a missing case fails the report.

`PARENT_WAITS_EVIDENCE_DIR` defaults to a fresh directory under `TMPDIR`.
It holds `transcript.log`, the template and case output in `cases.log`, and one directory for each selected case, named by its step in the matrix.
Each case directory holds its transcript, `nats.log`, `daemon.log` and `proof.log`.

## Negative controls

Run each mutation separately with the same fixture.
A control must reach its named assertion and exit nonzero there.

- Treat a restoration as a new wake of the running architect.
  `TestParentStartupCatchUpOnce` reports two parent startup catch-ups.

- Suppress the answered wait's catch-up while leaving launch readiness and the recovered handout intact.
  `TestParentStartupCatchUpOnce/restored-at-boot` reports zero new parent catch-ups after the answer.

- Treat a task with no attempt as not ready while any child of the issue is open, in `taskGraphInputs` and in `launchSelectedTask`: a parent-wide wait.
  `TestParentWaitsLive`, `TestParentWaitsWithoutAChildInputLive` and the three order cases each give up at step 1 waiting for a parent's first implementer process; `held-boot` and `older-wire` pass.

- Drop `delegated` from the needs of `waiting` in the plan of `TestParentWaitsLive`.
  Step 1 fails: the daemon takes the consumer while the child is open.

- Set `refusesOpenChildren` to false in the task stand-in, so Dispatch closes a parent over an open child.
  `TestParentWaitsLive` gives up at step 4 waiting for the `CLOSE_CHILD_OPEN` answer to the architect's close.

- In the unbound todo path of `task_reconcile.go`, take a session's `todo` only where the snapshot names a parent task, and drop the check that a later event superseded it.
  `TestParentWaitsOnTheOlderWireLive` gives up at step 2 waiting for a message on the implementer's role topic.

- In `admit.go`, let `usesLegacyChildWaits` keep the child waits only on a Dispatch without the workflow route (`dispatch.NoRouteAtV2`), so admission drops the child wait of a plan that names no role.
  `TestParentWaitsOnTheOlderWireLive` gives up at step 2 waiting for a message on the implementer's role topic.

- Treat every task with no attempt and no bound child as ready, in `taskGraphInputs` and in `launchSelectedTask`.
  `TestParentWaitsLive` fails at step 1: the daemon asked to take `waiting` while it was not ready.

- After the daemon records a take, ask Dispatch to take the same task again.
  `TestParentWaitsLive` fails at step 5: the second take of `waiting` came while it was not ready.

- After each case's last advertised effect, send the task stand-in one more take and one more close request: a second take of `waiting` and a second close of the child in `TestParentWaitsLive`, and a second take of `checker` and a second close of the default parent in `TestParentWaitsWithoutAChildInputLive`.
  The stand-in accepts both, as Dispatch accepts a repeated take by the same team run and a close of an issue that is already closed.
  Each case fails at its final ledger check, which names the second take, made while the task was not ready, and the extra close.

- Make `usesLegacyChildWaits` in `admit.go` return true for every plan, and in `record.ChildOpen` move the `ClosedByItsRecord` branch above the own-tree branch.
  In `closed-root-child`, the assertion that moving the child to `in_progress` leaves the parent's work unchanged fails before the child's event: the parent is in `awaiting_children` with no slot.
  With only the `usesLegacyChildWaits` change, `closed-root-child` passes: the failure comes from the branch order.
  The branch order alone changes nothing on the current wire, since admission there calls `SuppressImplicitChildWaits` and invents no child wait.

- For `equal-sequence-todo`, the regression is a boot listing that re-admits the closed child at its already-applied sequence.
  The boot listing keeps that row for a retained pass, since the recorded `done` differs from the listed `todo` (`admit.NeedsRetainedListing`), and `applyListed` reads it in the boot's recovery pass and in each owed admission pass.
  So the test reads the child only after an owed admission pass of the new boot.
  `applyListed` re-admits a listed `todo` only at an event sequence the record has not taken and with proof of a move back to `todo`; a listing proves no move, so removing the sequence check alone changes nothing.
  A control that re-admits there without both checks must reach the child-state assertion starting `equal-sequence todo listing re-admitted the committed close of own-tree child`, before the separate parent-work assertion.

- In `admit.go`, queue the child's admission notice (`workflow.ChildAdmittedNotice`) twice where admission gives a child its first phase.
  `TestParentWaitsLive` fails at its effect check: the daemon published the same notice for the child twice for the first input.
  `TestTheParentsWorkThroughABootListingAroundItsChildsCloseLive` fails the same way for its first tree's child.
  In that run the catch-up that a newer catch-up replaced is listed as a row the outbox wrote and never published, and is not counted.

- In the stream part, send row 2's held echo before its close.
  `TestTheParentsWorkThroughEachStreamOrderOfItsChildsCloseLive` fails at step 2 when it reads back the held events: row 2's child sent its echo before its close.

## Related tests

`packages/daemon/internal/record/closed_child_backlog_test.go` covers a child's move to backlog or triage before the event applies.
`packages/daemon/internal/daemon/boot_listing_write_test.go` covers selecting the author of a child's newest status change, reading history across an event page boundary, and retrying a listing after a server error.
Its boot and retry edit cases also check that a newer title edit cannot replay a person's already-applied move.
`packages/daemon/internal/workflow/linger_closed_member_test.go` covers a child whose own done close already closed its claims: the root's done close writes no second `issue_close` for them, also when a restart left them queued.
`packages/daemon/internal/daemon/task_launch_placed_tree_test.go` covers a child's own task, whose worker the launch places in the tree the child's issue is placed in, whether the launch creates the worker's claim or takes up a queued claim an earlier run left in another tree, so that no start for the child ends it as carried from another tree.
`packages/daemon/internal/daemon/task_launch_placement_wait_test.go` covers a launch that starts nothing until the child's tree is recorded.
`packages/daemon/internal/daemon/task_launch_moved_reuse_test.go` covers a child whose issue moves to another root while its task launches, with a worker the launch keeps or a new one: a move before the launch ends the kept worker before the launch confirms anything; a move while Dispatch confirms the launch starts nothing and gives the kept worker nothing in the tree the child left, and the next launch pass starts the task in the new tree.
`packages/daemon/internal/daemon/task_launch_closing_tree_test.go` covers a child that moves while the cleanup of the tree it left begins, and whose ready worker's process the launch would replace, since the next task asks for another model or reviews a pull request: the launch ends the worker first, and the new process starts in the child's new tree.
`packages/daemon/internal/daemon/task_launch_left_tree_test.go` covers a child that becomes its own root with a ready worker and a second worker in the tree it left: the launch ends both before the task starts, waits for a second worker's turn without cutting it, wakes the close of the tree the child left once nothing of the child runs there, and both claims come back in the child's own tree.
