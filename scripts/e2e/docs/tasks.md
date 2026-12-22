# tasks.sh

- `tasks.sh`

  the whole daemon runs an owner's plan of several tasks in the order that the tasks' needs set.
  The four issues' run walks the example plan, tasks `a` to `e`, and three smaller plans.
  The joined case walks tasks `a`, `b` and `c`: `c`'s tester fails `a`, `a` is repaired, and `c`'s attestation gates the merge.
  The outside-merge case (`TASKS_CASE=outside-merge`) is INFRA-3570's check `v-outside-merge`: a failure that names work a person already merged stands.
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
LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  TASKS_CASE=outside-merge bash scripts/e2e/tasks.sh     # the outside-merge case alone
```

The header of `scripts/e2e/tasks.sh` holds the full walk of each check and the full text of each control.
The drivers are `packages/daemon/internal/daemon/tasks_live_test.go`, `tasks_joined_live_test.go` and, for the outside-merge case, `outside_merge_live_test.go`.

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
| `TASKS_CASE` names no case, or `TASKS_CASE=outside-merge` comes with a `TASKS_CONTROL` | `FAIL prerequisites`, exit 2 |
| no `bun` on `PATH`, or no `node_modules` at the checkout's root | `FAIL prerequisites`, exit 1 |
| a source edit that cannot be made ([Controls](#controls)) | `FAIL prerequisites` naming the control, exit 2 |

## The checks

Each check prints `== <name>`, notes indented by three spaces, and one result line:

- `ok <name> (<s>s)`.

- `FAIL <name> (<s>s)`.

- `UNKNOWN <name> (<s>s): <why>`, when the check read nothing to judge.

- `FAIL <name>, judged where the walk reached it`, for `joined-merge-gated`, `joined-stale-rejected`, `joined-review-sequence` and `joined-restart-replay`.
  The walk judges these four before their own turn.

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

The driver stops the daemon and boots it again on the same store four times during the walk.
Beside the joined issue, an issue of one task from the release before walks to done.

| check | what it holds |
| :--- | :--- |
| `joined-concurrent` | under the rules of task attestations, `a` and `b` run at one time, in two directories of the issue's one pod |
| `joined-start-after-own-pass` | `a` and `b` pass their own steps and stand neither done nor at their merge, and `c`'s tester starts |
| `joined-initial-ancestry` | `c`'s first joined head holds the final commits of `a` and `b` |
| `joined-only-a-returned` | `c`'s tester fails `a` and passes `b`, and only `a` goes back to its implementer, in its own session |
| `joined-fix-ancestry` | while `a`'s fix is pending, a resent first-attempt delivery and an approval of the first joined head start no review and no merge, and then `c`'s tester passes at a head that holds the fix |
| `joined-tester-session` | the second test runs on the tester's first claim and session, and the tester is launched once |
| `joined-review-sequence` | `c`'s reviewer starts once, only after the corrected test passed, and approves the corrected head |
| `joined-stale-rejected` | deliveries and approvals of an earlier attempt or head change no verdict, certificate or merge decision, and while `a`'s fix is pending no merge of `c` starts, no merger is launched and no merger claim is made |
| `joined-merge-gated` | an own-step pass attests nothing: the attestation predicate answers false for `a`, and no merge of `c` starts, no merger is launched and no merger claim is made, there and once `a`'s fix passed |
| `joined-post-fix-unattested` | in a fixture of the predicate, a certificate of `a`'s final commit does not attest `a`'s fixed commit |
| `joined-merge-ready` | after the approval, `c`'s merge gate admits the merge at the corrected head, where `c`'s tester and reviewer attested both inputs, making at most one start of `c`'s merge, one merger launch and one merger claim |
| `joined-retro-start` | `c`'s retro goes to the architect's pane at the approved head |
| `joined-merger-start` | a merger launched after the approval merges `c`, the gate's opening having made exactly one start of `c`'s merge, one merger launch and one merger claim, and the issue is done |
| `joined-restart-replay` | each of the four restarts keeps every task's state and place, every count of starts and every launch |
| `joined-old-one-task` | the old issue walks to done under the rules before task attestations, with its branch, working copy, claims and sessions unchanged |

### The outside-merge case

`TASKS_CASE=outside-merge` runs the driver `TestOutsideMergeLive` alone, in place of the four issues and the joined case.
It boots one daemon over one issue, with the real Envoy listener as the owner's message stream.
The issue's Verification document holds no check that `k`'s work fails.
Its plan has two tasks:

- `k` is `implementer`, and needs nothing.

- `f` is `tester`, and needs `k`.
  `f` attests `k`, and `f` alone merges.

Once `k`'s implementer passed and Legion opened `f`'s pull request, a person pushes a commit to `f`'s branch, so `f` holds work of its own, and merges `k`'s pull request to main through the fake GitHub, outside Legion's merge.
`f`'s tester then fails its step at `f`'s head, naming only `k`.
Its one `== <name>` line is `outside-merge-owner-subscribed`, the owner's session joining the listener.
Each failure in `proof.log` begins with the name of the part of the expected result that it breaks, and the run goes on past a failure where it can, so one run shows every part that does not hold:

| failure | what the run holds |
| :--- | :--- |
| `outside-merge-k-never-returns` | `k` does not return, and no step of `k` starts again |
| `outside-merge-f-fail-stands` | the record of `f`'s step keeps its fail, and `f`'s evidence of `k` stays a fail |
| `outside-merge-f-one-defect` | Legion records one defect of the issue that names `k` and holds the report of `f`'s tester |
| `outside-merge-owner-one-receipt` | the owner gets one message for that defect, counted apart from the one early `pr-merged` notice of `k`'s merge (`outside-merge-owner-early-notice`) |
| `outside-merge-f-merges-after-fail` | `f` goes on to its retro and its merge; only `f`'s merge is taken (`outside-merge-f-take`), and no take names `k`'s merge |
| `outside-merge-next-carries-defect` | once the issue is verifying and the merger has reported, the next change starts and carries that defect |

The case takes no `TASKS_CONTROL`.
Its negative controls are edits of the daemon's code, each applied by hand to the checkout before a run of its own.

## Own-step pass and attestation

Under the rules of task attestations, a task whose own steps passed stands `passed`, not done.
That pass lets a task that needs it start (`joined-start-after-own-pass`).
That pass does not let the merge start.
The merge gate admits the merge only when `c`'s tester and reviewer certified each input's recorded commit at a head that holds it.
`joined-merge-gated`, `joined-post-fix-unattested` and `joined-merge-ready` check this rule.
The driver asks the old workflow package's attestation predicate `workflow.TaskAttested`, which `packages/daemon/internal/workflow/attestation_gate.go` exports for this proof alone; the daemon decides with the workflow core's own predicate (`taskAttested` in `packages/daemon/internal/core/workflow/attest.go`).
The driver judges the merge gate, the workflow core's `mergeAttested`, by its effect: before the gate opens, no merge of `c` starts, no merger is launched and no merger claim is made; once `c`'s recorded place is its retro or its merge, or `c` is done, exactly one of each follows.
The core reads the gate only for the task that merges, at its last step (`passAttested` in `packages/daemon/internal/core/workflow/attest.go`), and it sends `c` back to its first attesting step whenever `c`'s join is no longer current or its work was rejected (`settlePass`), so this walk never brings `c` to its gate with an input unattested.
`joined-merge-never` shows the gate's closed side, and `joined-merge-rejoin` shows that `joined-review-sequence`'s read fails when `c` is rejoined at its merge once `a`'s fix passes: the issue stands in merging before `c`'s corrected test passed.
The old issue keeps the rules before task attestations, and records no certificate.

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
| `joined-needs-attested` | source edit | `joined-start-after-own-pass` |
| `joined-first-need-only` | the driver's | `joined-initial-ancestry` |
| `joined-return-both` | source edit | `joined-only-a-returned` |
| `joined-old-rejoin` | the driver's | `joined-fix-ancestry` |
| `joined-tester-new-session` | source edit | `joined-tester-session` |
| `joined-review-early` | source edit | `joined-fix-ancestry` |
| `joined-review-rejoin` | source edit | `joined-review-sequence` |
| `joined-stale-evidence` | the driver's | `joined-stale-rejected` |
| `joined-own-pass-is-attested` | source edit | `joined-merge-gated` |
| `joined-old-pass-attests` | source edit | `joined-post-fix-unattested` |
| `joined-merge-never` | source edit | `joined-merge-ready` |
| `joined-merge-rejoin` | source edit | `joined-review-sequence` |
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
