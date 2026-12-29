# task-copies.sh

- `task-copies.sh`

  the whole daemon gives each task of an owner's plan a working copy of its own, in the issue's one pod.
  A task that needs other tasks starts from the join of their work.
  When that join conflicts, the task's first step repairs it on its join branch.
  Dispatch, the PostgreSQL, the `nats-server` and `git` are real.
  GitHub, the runtime and the agents are stand-ins.
  Each of the eight values of `TASK_COPIES_CONTROL` makes one check fail or end `UNKNOWN`.
  No GitHub, no cluster

```sh
LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  bash scripts/e2e/task-copies.sh     # a pass ends with "task copies e2e: PASS in <n>s (evidence: <dir>)", exit 0
LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  TASK_COPIES_CONTROL=<control> bash scripts/e2e/task-copies.sh     # never passes: ends at the check the control names
```

The header of `scripts/e2e/task-copies.sh` holds the full walk of each check and the full text of each control.
The driver is `packages/daemon/internal/daemon/task_copies_live_test.go`.
It makes the run around its checks with `liveTasksRun` (`packages/daemon/internal/daemon/tasks_live_test.go`).

## Prerequisites

- A Linux host with `go`, `git`, `jj` 0.38 or later, `awk` and `python3`.
  The daemon's boot refuses to start without `go`, `git` and `jj`.

- It needs no `bun` and no `bun install`.
  The driver runs no `dispatch` CLI, and `go build` builds Dispatch.

- `LEGION_TEST_PG_DSN`, required: a PostgreSQL on this machine, at `127.0.0.1`, `localhost` or `::1`.
  The server must offer the `pgvector` extension, and the role must be allowed to create and drop databases.
  The driver creates Dispatch's database on that server, and drops it on exit.
  The script starts no database.

- `LEGION_E2E_NATS_BIN`, optional: the `nats-server` that the run starts.
  Without it, the run builds the pinned one into a directory of its own.

[`lib/live-daemon-proof.sh`](./lib/live-daemon-proof.md#liblive-daemon-proofsh) makes the run around the driver, and says what each of its checks refuses.
`task-copies.sh` makes that run under the label `task copies`, with the default driver deadline of 20 minutes.
Before that run, the script refuses a `TASK_COPIES_CONTROL` that names no control with `FAIL prerequisites` and exit 2.
It then exports `LEGION_E2E_REPO_ROOT`, the checkout that the driver builds Dispatch from.

## The checks

Each check prints `== <name>`, notes indented by three spaces, and one result line:

- `ok <name> (<s>s)`.

- `FAIL <name> (<s>s)`.

- `UNKNOWN <name> (<s>s): <why>`, when the check read nothing to judge.

The first result that is not `ok` ends the run.
The run boots one daemon over two issues of one project.
Both issues get the example plan (`examplePlan`, `packages/daemon/internal/daemon/tasks_rig_test.go`):

- `a` and `b` are `implementer reviewer`, and need nothing.

- `c` and `d` are `implementer:cd reviewer:r`.
  `c` needs `b`, and `d` needs `a` and `c`.

- `e` is `implementer tester`, and needs `d`.

On the second issue, `a` and `c` each change the one line of `x.txt` that `main` holds.

| check | what it holds |
| :--- | :--- |
| `two-tasks-two-copies` | separate copies: on the first issue, `a` and `b` work at one time in two directories, `a` in the issue's own working copy on `legion/<KEY>` and `b` in the copy of `legion/<KEY>.b` |
| `d-starts-from-the-join` | joined inputs: `d` starts at a commit that holds the last commits of `a`, `b` and `c`, and `e` starts at a commit that holds the last commit of every other task |
| `join-conflict-repaired` | conflict repair: GitHub refuses to join `c` into `legion/<KEY>.d.join`, `d`'s first step repairs the join, and then the join branch holds both lines of `x.txt` and no conflict marker |
| `one-pod` | on each issue, every launch went into the issue's one pod, so every `legion working-copy` an agent ran is in that pod, and each agent was launched once, plus once for each reviewer restart at a new head |

## Controls

`TASK_COPIES_CONTROL` names one control, and one check must fail under it.
Each control changes the driver's input, and no control edits the daemon's code.
A run with a control never passes.
It ends at the check that the control names.

| `TASK_COPIES_CONTROL` | what the driver changes | the check, and how it ends |
| :--- | :--- | :--- |
| `rows-deleted` | it deletes the example issue's plan rows once the plan is given | `two-tasks-two-copies` reads no task, `UNKNOWN` |
| `working-copy-drops-branch` | every agent runs `legion working-copy` with no branch, so it makes only the issue's own working copy | `two-tasks-two-copies` fails on `b`'s step |
| `no-needs` | `c` needs nothing, and `e` needs `b` and `d` | `d-starts-from-the-join` fails on `b`'s last commit |
| `starts-unrecorded` | it forgets the commit where `d`'s working copy started | `d-starts-from-the-join` reads no start, `UNKNOWN` |
| `no-repair` | the agent of `d`'s first step works with the repair taken out of its task | `join-conflict-repaired` fails on `c`'s last commit |
| `lasts-unrecorded` | it forgets the last commits of the second issue's `a` and `c` | `join-conflict-repaired` reads no need's commit, `UNKNOWN` |
| `implementer-gone` | the process of `d`'s implementer on the second issue ends during `d`'s first step, and the daemon launches it again | `one-pod` fails on the second launch |
| `calls-unread` | the check reads no call of the runtime | `one-pod` reads no launch, `UNKNOWN` |

A run with a control prints `   control TASK_COPIES_CONTROL=<control>: the check <check> must fail` before its first check.
If that check passes, the run ends with `FAIL control TASK_COPIES_CONTROL=<control>: the check <check> passed`.

## Real parts and stand-ins

| part | in this proof |
| :--- | :--- |
| Dispatch | the real server that this checkout's `packages/envoy` builds, on a database of its own |
| daemon | the whole daemon, with `dispatch_url` at that Dispatch |
| PostgreSQL, `nats-server`, `git` | real |
| GitHub | a fake REST API over a real git repository, with a person's review sent as an envelope on the broker |
| runtime | the Kubernetes runtime's fake: each issue's pod is a directory of the driver's own, and nothing calls a Kubernetes API |
| working copies | each agent whose task offers `legion working-copy --branch <task branch>` runs it: the driver makes the copy as that command does, with production's path helpers `sandbox.WorkspaceDir` and `workspace.TaskDir` |
| agents and models | none run: the driver plays each agent in the directory that its task names |
| the Apps' tokens, Envoy's listener | stand-ins of the driver's own |

No Sandbox and no shim runs.
The proof shows nothing about a real pod, its shim or its volume.
Nothing reaches github.com or a deployed Dispatch.

## Evidence

`TASK_COPIES_EVIDENCE_DIR` names the evidence directory.
By default, the run makes a fresh directory under `TMPDIR`, keeps it and prints its path.
It holds the files that [`lib/live-daemon-proof.sh`](./lib/live-daemon-proof.md#liblive-daemon-proofsh) lists, and Dispatch's `dispatch.log`.
Run the proof normally with no `TASK_COPIES_CONTROL`.
Set it explicitly to exercise a control.
