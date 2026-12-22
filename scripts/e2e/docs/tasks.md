# tasks.sh

- `tasks.sh`

  the whole daemon runs an owner's plan of several tasks in the order that the tasks' needs set.
  The four issues' run walks the example plan, tasks `a` to `e`, and three smaller plans.
  In the joined case, `a` and `b` each finish at their own pass. `c` tests and reviews their joined work, then merges after the daemon reads its approved head against both needs.
  Dispatch, the PostgreSQL, the `nats-server` and `git` are real.
  GitHub, the runtime and the agents are stand-ins.
  Each value of `TASKS_CONTROL` makes one check fail.
  No GitHub, no cluster

```sh
bun install     # once, at the checkout's root
LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  bash scripts/e2e/tasks.sh     # a pass ends with "tasks e2e: PASS in <n>s (evidence: <dir>)", exit 0
LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  TASKS_CONTROL=<control> bash scripts/e2e/tasks.sh     # never passes: ends at the check the control names
```

The header of `scripts/e2e/tasks.sh` holds the full walk of each check and the full text of each control.
The drivers are `packages/daemon/internal/daemon/tasks_live_test.go` and `tasks_joined_live_test.go`.

## Prerequisites

- A Linux host with `go`, `git`, `jj` 0.38 or later, `bun`, `awk` and `python3`.
  The daemon's boot refuses to start without `go`, `git` and `jj`.

- `node_modules` at the checkout's root, from `bun install`.
  The driver runs the `dispatch` CLI under `bun`.

- `LEGION_TEST_PG_DSN`, required: a PostgreSQL on this machine, at `127.0.0.1`, `localhost` or `::1`.
  The server must offer the `pgvector` extension, and the role must be allowed to create and drop databases.
  The driver creates Dispatch's database and the joined case's store on that server, and drops them on exit.
  The script starts no database.

- `LEGION_E2E_NATS_BIN`, optional: the `nats-server` that the run starts.
  Without it, the run builds the pinned one into a directory of its own.

[`lib/live-daemon-proof.sh`](./lib/live-daemon-proof.md#liblive-daemon-proofsh) makes the run around the driver, and says what each of its checks refuses.
`tasks.sh` makes that run under the label `tasks`, with a driver deadline of 30 minutes.
Before that run, the script refuses these faults:

| fault | result |
| :--- | :--- |
| `TASKS_CONTROL` names no control | `FAIL prerequisites`, exit 2 |
| no `bun` on `PATH`, or no `node_modules` at the checkout's root | `FAIL prerequisites`, exit 1 |
| a source edit that cannot be made ([Controls](#controls)) | `FAIL prerequisites` naming the control, exit 2 |

## The checks

Each check prints `== <name>`, notes indented by three spaces, and one result line:

- `ok <name> (<s>s)`.

- `FAIL <name> (<s>s)`.

- `UNKNOWN <name> (<s>s): <why>`, when the check read nothing to judge.

- `FAIL <name>, judged where the walk reached it`, if a restart fails before `joined-restart-replay`'s turn.

The first result that is not `ok` ends the run.

### The four issues

The four issues' run boots one daemon over four issues of one project.
The first issue gets the example plan:

- `a` and `b` are `implementer reviewer`, and need nothing.

- `c` and `d` are `implementer:cd reviewer:r`.
  `c` needs `b`, and `d` needs `a` and `c`.

- `e` is `tester`, and needs `d`.

| check | issue | what it holds |
| :--- | :--- | :--- |
| `tasks-at-one-time` | first | `a` and `b` run at one time, each later task starts once its needs passed their own steps, and the issue merges with every launch in its one pod |
| `steps-read` | first | `dispatch steps` prints each task, its needs and the state of each step, while `a` and `b` run and again once the issue is done |
| `step-waits-for-agent` | second: `x` and `y` each `implementer:k`, `z` a `tester` that needs both | `y`'s step waits until the agent `k` is free, and then runs in `k`'s one session |
| `later-version` | third | version 2 adds, changes and removes tasks that have not started, and is taken, and version 3 changes the running task `a` and is refused `409 PLAN_REFUSED` |
| `cycle-refused` | fourth | a plan where `a` needs `b` and `b` needs `a` is refused `409 PLAN_REFUSED`, and no plan row is written |

### The joined case

The joined case runs on a daemon of its own, on the same broker and the same Dispatch.
The two daemons never run at one time.
The joined issue's plan has three tasks:

- `a` and `b` are `implementer`, and need nothing.

- `c` is `tester reviewer`, and needs `a` and `b`.

The driver reboots on the same store while `a` and `b` run, while `c` tests, after `c`'s test passes and after its review is approved.
Beside the joined issue, an issue of one task from the release before walks to done.

| check | what it holds |
| :--- | :--- |
| `joined-concurrent` | `a` and `b` run at one time in separate directories of the issue's one pod, with the new run's task rules enabled |
| `joined-start-after-own-pass` | `a` and `b` each stand done at their own pass; `c` waits for both |
| `joined-initial-ancestry` | `c`'s first working copy contains `a`'s and `b`'s final commits |
| `joined-review-sequence` | `c`'s reviewer starts once, at the head its tester passed, only after that pass |
| `joined-merge-gated` | `c`'s retro and merge do not start before review or while GitHub holds an answer about the approved head's ancestry |
| `joined-merge-ready` | after the answer, `c`'s gate opens at the approved head, with its own test pass, review approval and read of both needs recorded there, and no cross-task attestation or duplicate merger start |
| `joined-retro-start` | `c`'s retro goes to the architect's pane at the approved head |
| `joined-merger-start` | a merger launched after the approval merges `c`, the gate's opening having made exactly one start of `c`'s merge, one merger launch and one merger claim, and the issue is done |
| `joined-restart-replay` | each of the four restarts keeps every task's state and place, every count of starts and every launch |
| `joined-old-one-task` | the old issue walks to done under the rules before task attestations, with its branch, working copy, claims and sessions unchanged |

## The merge gate

Ordinary needs supply the commits for `c`'s join. They do not make `c` attest `a` or `b`, and both tasks are done at their own pass.
The driver pauses GitHub's answer to the comparison of `b`'s final commit with `c`'s approved head. It checks that `c` stays at the gate while that answer is missing and moves to its retro and merge once the read is recorded.
`joined-merge-early` skips the own-head check; `joined-merge-never` makes `gateInputsReady` wait for the merging task itself to be done.

## Controls

`TASKS_CONTROL` names one control, and one check must fail under it.
A run with a control never passes.
It ends at the check that the control names.
With a control of the joined case, the run walks the joined case before the four issues.
A control is one of two kinds:

- the driver's: the driver changes its own input.

- a source edit: the script edits the daemon's code before it builds.
  `control_edit` in the script holds the file, the function, the old text and the new text of each edit.

| `TASKS_CONTROL` | kind | the check that must fail |
| :--- | :--- | :--- |
| `c-needs-nothing` | the driver's | `tasks-at-one-time` |
| `rows-deleted` | the driver's | `tasks-at-one-time`, which ends `UNKNOWN` |
| `node-task-deleted` | the driver's | `steps-read` |
| `y-own-agent` | the driver's | `step-waits-for-agent` |
| `v3-changes-g` | the driver's | `later-version` |
| `cycle-cut` | the driver's | `cycle-refused` |
| `joined-shared-agent` | the driver's | `joined-concurrent` |
| `joined-own-pass-held` | source edit | `joined-start-after-own-pass` |
| `joined-first-need-only` | the driver's | `joined-initial-ancestry` |
| `joined-review-early` | the driver's | `joined-review-sequence` |
| `joined-merge-early` | source edit | `joined-merge-gated` |
| `joined-merge-never` | source edit | `joined-merge-ready` |
| `joined-retro-start-lost` | source edit | `joined-retro-start` |
| `joined-merger-start-lost` | source edit | `joined-merger-start` |
| `joined-replay-state-lost` | source edit | `joined-restart-replay` |
| `joined-one-task-replaced` | the driver's | `joined-old-one-task` |

A source edit needs a git checkout of the commit under test, with `git` and `python3` on `PATH`.
Its old text must occur in its file exactly once.
The file must hold no change of the checkout's own.
When the script makes the edit, it prints `   control <control>: edited <function> in <file> before the build` on stderr.
On every exit, the script puts the file back with `git checkout -- <file>`.

A run with a control prints `   control TASKS_CONTROL=<control>: the check <check> must fail` before its first check.
If that check passes, the run ends with `FAIL control TASKS_CONTROL=<control>: the check <check> passed`.

## Real parts and stand-ins

| part | in this proof |
| :--- | :--- |
| Dispatch | the real server that this checkout's `packages/envoy` builds, on a database of its own |
| daemon | the whole daemon, with `dispatch_url` at that Dispatch |
| `dispatch` CLI | the real CLI under `bun`, run as a person of the project |
| PostgreSQL, `nats-server`, `git` | real |
| GitHub | a fake REST API over a real git repository, with opened events, reviews and merges sent as envelopes on the broker |
| runtime | the Kubernetes runtime's fake: each issue's pod is a directory of the driver's own, and nothing calls a Kubernetes API |
| agents and models | none run: the driver plays each agent over the worker stream |
| the Apps' tokens, Envoy's listener | stand-ins of the driver's own |
| a restart | the driver stops the daemon and boots it again on the same store, and the fake pod and panes stay |
| the old issue | rows that a fixture writes on a store with the schema of the release before |

The proof shows nothing about a real pod, a real Kubernetes restart or a model session.
Nothing reaches github.com or a deployed Dispatch.

## Evidence

`TASKS_EVIDENCE_DIR` names the evidence directory.
By default, the run makes a fresh directory under `TMPDIR`, keeps it and prints its path.
It holds the files that [`lib/live-daemon-proof.sh`](./lib/live-daemon-proof.md#liblive-daemon-proofsh) lists, and Dispatch's `dispatch.log`.
On a failure, `proof.log` also holds what the rig saw: tasks, starts, directories, commits, launches, pull requests and the end of the daemon's log.
[A GitHub-hosted runner](./github-hosted-runner.md) runs the script with no `TASKS_CONTROL`.
A run with a control is made by hand.
