# parent-waits.sh

- `parent-waits.sh`

  A parent issue gives one task of its plan to a child issue.
  This proof shows what the child's status changes do to the parent's running work and to the parent's close.
  Each case runs a real Dispatch server, the real daemon and Dispatch's real plan registration, on a PostgreSQL server that the caller names.
  Stand-ins replace GitHub, the cluster and the agents (see [The rig](#the-rig)).

```sh
LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  bash scripts/e2e/parent-waits.sh     # → "parent waits e2e: PASS in <n>s", exit 0
```

Set `LEGION_E2E_NATS_BIN` to a `nats-server` binary to use that binary; otherwise the script finds or builds one.
The database user must be able to create databases, because each case makes its own.

## Words

- A **task-form plan** is a plan whose tasks each name a role (implementer, tester and so on). The daemon starts a task when Dispatch reports it ready.
- A **delegated task** names a child issue in its `child_issue` field. It completes when the child's close is verified, and at no other time (R10).
- A **verified close** is a close through `POST /api/v2/issues/{key}/close` that Dispatch accepts. Among its other rules, Dispatch accepts it only when the issue's work is merged (its delivery, R51), its checks pass (R22) and its children are closed (R41). Dispatch records it with the disposition `verified`.
- A **close by hand** is a person's move of an issue to `done`. It is not verified: it records no delivery and no passing check.
- A child is **on its next change** when it was moved back to `todo` after its work merged or after it closed, to start more work.
- A task **keeps working** when four things stay true: its attempt in Dispatch is the one it started on; the daemon's launch record for it has not ended; the fake runtime has not stopped its process; and the daemon has launched no other worker of that role for the issue.

## What it proves

In each case the parent's plan has a task `delegated` that names the child, and a task `waiting` that needs `delegated`.
The proof checks these rules:

- `waiting` starts only after Dispatch verifies the child's close (R10). A merge alone, or a close by hand, does not start it.
- The child's next change does not stop the parent's work. A parent task that runs when the child goes back to `todo` keeps working (R22).
- The two events of a child's next change (the move to `todo` and the merge of its pull request) can arrive in either order. An event can arrive a second time. A move can come from a session that is not the daemon's, so that it names neither a person nor the daemon. In none of these cases does `waiting` start, and no other work stops.
- While the child is open or on its next change, Dispatch refuses the parent's close with `CLOSE_CHILD_OPEN` (R41).
- A close of the child by hand removes only the `CLOSE_CHILD_OPEN` refusal from the parent. It does not complete `delegated`, and it gives the parent no delivery and no passing check. The parent's close still needs its own merge (R51) and its own passing check (R22).
- When a person moves a closed child back to `todo`, Dispatch moves the closed parent to `in_progress` in the same request. The daemon does not run the parent's finished tasks again (R41).

## Tools and the build Job

The script needs `go`, `awk`, `python3` (for [`lib/loopback-dsn.py`](./lib/loopback-dsn.md#libloopback-dsnpy)) and `bun` (the Dispatch rig needs it).
A build Job runs the script as the step `script:scripts/e2e/parent-waits.sh` ([`daemon-go-job.sh`](./daemon-go-job.md#script-steps)). In the Job, the step's `DATABASE_URL` is used as `LEGION_TEST_PG_DSN`.
The step needs the tools below, and it passes when the script's three stages below pass:
Tools: `go`, `awk`, `python3`, `bun`.
Cases: `prerequisites`, `driver`, `cases`.

`LEGION_TEST_PG_DSN` is required. The script starts no database.
The DSN's host must be a loopback address. If it is not, `prerequisites` stops the run with exit 2, before it builds anything.

## How a run goes

1. `prerequisites` checks the DSN and the tools, and finds or builds a `nats-server`.
2. `driver` builds the test binary of the daemon package (`internal/daemon`, tag `e2e`) once.
3. `cases` runs `TestParentWaitsTemplate` from that binary. This test makes a template database with the daemon's schema. Then it runs the script again with `LEGION_E2E_PARENT_WAITS_SCRIPT` set, and in that run the script runs its case.
4. The case runs through [`lib/live-daemon-proof.sh`](./lib/live-daemon-proof.md#liblive-daemon-proofsh) with its own NATS server. It passes when the test binary prints `--- PASS` for the case's test.

The script has one part, `task-form`. The part runs one Go test, `TestParentWaitsTaskFormLive`, with a deadline of 60 minutes; that test runs the four subtests in [The subtests](#the-subtests).
For this test the script sets two variables:
`LEGION_E2E_REPO_ROOT` is the checkout, and the rig builds the Dispatch server from it;
`LEGION_E2E_COMPOSED_EVIDENCE` is the case's evidence directory.
The script also unsets `LEGION_E2E_PARENT_WAITS_TEMPLATE`. The rig makes its own template database, and the test helper `testdb` refuses a process that both uses a template made by another process and makes one.

`bash scripts/e2e/parent-waits.sh --list-parts` lists the parts. Give a part's name as the only argument to run only that part.
Bazel runs the part as `//scripts:parent_waits_task_form_test` (size `enormous`, deadline 3600 s).
The Bazel test sets `PARENT_WAITS_DECLARED_PARTS` from `PARENT_WAITS_PARTS` in [`lib/proofs.bzl`](../lib/proofs.bzl). The script exits 2 when that list is not the same as its own list of parts.

## The rig

Each subtest calls `newComposedOutside` in `internal/daemon/composed_workflows_outside_live_test.go`. It starts:

- a Dispatch server built from the checkout, on its own database;
- a NATS server inside the test process;
- the credential broker;
- a GitHub stand-in that serves two repositories and their pull requests;
- the daemon. Its workers run under the test package's fake runtime and connect to the daemon over the daemon's worker stream.

The test makes the parent and the child in Dispatch. It uploads each plan as a document and selects it with `PUT /api/v2/issues/{key}/plans/{id}`, which is the request the daemon's planning makes.
No test writes a plan row or a daemon record directly.
Each status move is a Dispatch request. A person's move is `PATCH /api/v1/issues/{key}` made with a person's credential. A session's move is the same request made with the credential of a session that is not the daemon's.
The daemon reads the moves from Dispatch's events, as it does in production.
A verified close is `POST /api/v2/issues/{key}/close`, made with the daemon's session.

To check that a condition stays true, the test reads it once a second for 15 seconds. That time covers several passes of the daemon's admission and task loops.

## The subtests

| subtest | what happens | what it checks |
| :--- | :--- | :--- |
| `verified-close-then-person-reopen` | The parent runs `unrelated`. The child's work is reported, its check passes, and its pull request merges. The daemon then closes the child itself, and Dispatch verifies that close; the test reads this close and does not send one. Then a person moves the child to `todo`. The test sends that event again. | `waiting` does not start while the child is open. It starts after the verified close, and its input names the event of that close. `unrelated` keeps working after the close. After the move to `todo`, and after the event arrives again, `waiting` and `unrelated` keep working, and Dispatch refuses the parent's close with `CLOSE_CHILD_OPEN`. |
| `session-reopen-before-merge` | The child's work is reported and its check passes, but its pull request is still open. A session that is not the daemon's moves the child to `todo`. The test waits until the daemon's Dispatch consumer has acknowledged that event, then sends the event again and waits for that acknowledgement too. Then the pull request merges, the daemon closes the child itself, and Dispatch verifies that close. | The daemon ignores the session's `todo` on purpose (only a person's or the controller's `todo` changes the lifecycle of a task-form child). It applies nothing, and the child's record, the launches of the plan tasks and their slots stay the same. `waiting` does not start after the move. `unrelated` keeps working, and Dispatch refuses the parent's close with `CLOSE_CHILD_OPEN`. `waiting` starts after the verified close. |
| `manual-close` | The parent's own work is a task `own` that merges a pull request, and a check task `own-check`. The child's work is reported, and a person moves the child to `done`. | The child's close is not `verified`. Of the reasons Dispatch gives for refusing the parent's close, `CLOSE_CHILD_OPEN` goes away and every other reason stays. `waiting` does not start and `own` keeps working. Dispatch refuses the parent's close because its own pull request is open, and after that pull request merges, because its check has not passed (`CLOSE_CHECK_PENDING`). |
| `reopen-closed-child` | Dispatch runs with `DISPATCH_PARENT_STATUS_RULE_PROJECTS` set to the test's project, which turns on the rule that reopens closed parents. The child merges and its close is verified. The parent finishes `own`, `own-check` and `waiting`, merges, and its close is verified. Then a person moves the child to `todo`. | The parent is `in_progress` when the person's request returns. Dispatch refuses the parent's close with `CLOSE_CHILD_OPEN`. The daemon launches none of the parent's tasks again. The one launch it may add is the retro that the delivery of `own` owes (`generated/retro/<generation>/<key of own>`), and there is exactly one launch of that retro. |

## Evidence

The case's directory holds `proof.log`, `daemon.log` and the files that the rig writes:
each request to Dispatch and its answer, Dispatch's log, the log of each daemon, the events of the status moves, and the daemon's record of the child after each change to the child.

## What it no longer covers

Until 2026-12-28 this script also ran sixteen cases in eleven parts on positional plans. A positional plan is an older plan form whose tasks name no role.
Those cases proved the automatic children-first hold: the daemon kept a parent in `awaiting_children` while a child was open. They also proved that the hold was right whatever the order in which the child's close, its echo event, Dispatch's issue listing and a daemon restart arrived.
The daemon no longer runs positional plans: the upgrade import gives every task a role (R5), and only one workflow engine advances work (R69). A task-form plan gets no automatic children-first hold, so those cases and their test files were removed.
The unit tests in `internal/admit/started_parent_wait_test.go` still cover the hold's record rules.
