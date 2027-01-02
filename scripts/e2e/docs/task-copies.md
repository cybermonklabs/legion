# task-copies.sh

Tools: `go`, `git`, `jj`, `awk`, `python3`.
Cases: `two-tasks-two-copies`, `d-starts-from-the-join`, `join-conflict-repaired`, `one-pod`.

`task-copies.sh` boots the daemon against real Dispatch, PostgreSQL and NATS.
It uses a local Git origin and a controlled Kubernetes runtime.
The driver runs as part of `//scripts:task_copies_test` or through the script.

```sh
LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  bash scripts/e2e/task-copies.sh
```

The database server must listen on loopback, support Dispatch's extensions and permit creation and deletion of fixture databases.
The script starts NATS.
Set `LEGION_E2E_NATS_BIN` to supply the binary.
The script builds the daemon test driver and Dispatch when the caller supplies no builds.
Run it on Linux with jj 0.38 or newer.

## Checks

The two issues use the same native Dispatch plan.
A is placed in the issue's working copy and B in a separate worktree, and they produce independent work.
The daemon names each task that produces work its own branch, `legion/<KEY>.<task>`, so A also works in a copy of its own.
The daemon's brief alone gives A its working-copy command; the plan gives the command to each task placed in a worktree, whose brief names only the branch.
C waits for B's report and its separate review.
D waits for A and C and their reviews.
E waits for D and its review.
The second issue has A and C change the same line in `x.txt`.

| Check | Observation |
| :--- | :--- |
| `two-tasks-two-copies` | A and B simultaneously hold working claims. Their delivered working-copy instructions open different Git worktrees of the same clone. Each pushes its own exact commit. |
| `d-starts-from-the-join` | Dispatch records the input attempts and the daemon delivers the reported revisions. C starts at B's commit. D starts its own work from a commit containing A, B and C. E opens its worktree at a commit containing A, B, C and D. |
| `join-conflict-repaired` | Git reports an unresolved `x.txt` when D joins C into its worktree based on A. The agent resolves it. The repair has A and C as its parents, contains both intended lines and has no conflict markers. D's own commit follows the repair. |
| `one-pod` | Every observed launch uses the issue's single simulated pod, with one process launch per agent in this walk. |

The controlled runtime creates the issue copy with the production path helpers and carries the actual daemon spawn and resume calls.
The driver reads the working-copy command, its branch and the input revisions from the authorized task prompts, but it does not run the command.
It also requires the daemon's own sentence that names each task's branch, apart from the plan's command.
It points the task's branch at the start revision in the origin clone with `git update-ref`, and the simulated pod opens the working copy for that branch.
The driver then uses real Git to merge, commit and push.
Controlled workers register, start turns over the worker stream and report to Dispatch through the same routes as the running agents.
The test needs no Kubernetes cluster or external GitHub.

## Controls

Run a control with `TASK_COPIES_CONTROL=<name> bash scripts/e2e/task-copies.sh`.
Each control ends the run at its named check with a nonzero status.
`UNKNOWN` means the check could read no observation to judge.

| Control | Change | Expected check result |
| :--- | :--- | :--- |
| `rows-deleted` | Delete the first issue's selected native plan record, facts and task slots before admission. | `UNKNOWN two-tasks-two-copies` with no selected task population. |
| `working-copy-drops-branch` | Run the retained Git worktree driver with the branch argument dropped. | `FAIL two-tasks-two-copies` when A has no copy of its own. |
| `no-needs` | Remove C's needs and make E need B and D. | `FAIL d-starts-from-the-join` because D's start lacks B's commit. |
| `starts-unrecorded` | Remove the observed start head of D. | `UNKNOWN d-starts-from-the-join` with an empty start head. |
| `no-repair` | Suppress C's merge in D's agent after it receives the correct inputs. | `FAIL join-conflict-repaired` because there was no conflict on C's revision. |
| `lasts-unrecorded` | Remove the observed final commits of A and C from the repair check. | `UNKNOWN join-conflict-repaired` with no final commit for A. |
| `implementer-gone` | End D's exact process during its first turn. The daemon starts a new process for the same attempt and session under D's next launch. Before the agent repairs the join, the resumed session is first sent a relaunch delivery (`relaunch:` delivery ID, a message, no task launch), and the old launch has recorded the end of its process generation. | `FAIL one-pod` because D has two launches. |
| `calls-unread` | Hide the observed runtime calls and launches from the pod check. | `UNKNOWN one-pod` with no observed launches. |

## Evidence

The run prints `ok`, `FAIL` or `UNKNOWN` for each check it reaches.
A pass ends with `task copies e2e: PASS`.
Set `TASK_COPIES_EVIDENCE_DIR` to place the proof log, Dispatch and daemon logs, worker streams, workflow snapshots and report receipts in a specific directory.
The default directory is under `TMPDIR`.
