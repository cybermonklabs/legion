# Dispatch verification on merge group commits

From the checkout root, run:

```sh
LEGION_TEST_PG_DSN='postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable' \
  CHECK_STATES_E2E_CASES=approval-merge-groups bash scripts/e2e/check-states.sh
```

Use the prerequisites in [`check-states.sh`](../../check-states.sh):
loopback PostgreSQL with `pgvector` and a role that can create databases, and the local build and runtime tools.
The group does not start a tester pane and does not run the `dispatch` command.
The runner builds or takes the driver (`CHECK_STATES_DRIVER`), Dispatch (`CHECK_STATES_DISPATCH_BIN`), and listener (`CHECK_STATES_LISTENER_BIN`).
Use the same driver and listener for the base, the fixed server, and each faulted server; set `CHECK_STATES_DISPATCH_BIN` to the Dispatch binary under test.
Use a fresh `CHECK_STATES_EVIDENCE_DIR` per run.
The group takes about 45 minutes, 31 of them in the `boot-recovery` watch.

The stack is the merge window on `acme/legion` and `acme/infra`, Dispatch's verification writer for both, and a merge queue on both.
The GitHub stand-in answers a `merge_queue` rule in each branch rules read.
It answers the merge queue read with the entries the row sets, one entry a page, so a reader that does not follow the page cursor misses every entry after the first.
It keeps each `Dispatch verification` run and each write of one.

Each member is an open pull request on `acme/legion` of an issue of its own, filed without a Legion run and assigned to the driver's person.
Its branch is not the issue's Legion branch, and its body names the issue, so it is not a Legion pull request.
The driver posts its `pull_request` delivery to the real listener and waits until Dispatch stores its head for its issue.
It records each result through the results route and the assignee's acceptance of the head through the steps route,
and waits until `GET /api/v2/verification` decides the pull request at its head as the row needs (`member-decisions`).
It writes no pull request, result, acceptance or merge group table.
A group commit is a real commit on `main`'s base that holds its members' changes.
The driver posts `merge_group` and `pull_request` `enqueued` and `dequeued` deliveries in GitHub's envelope.
Rows read what GitHub shows at a group commit from the stand-in alone.
In a run of this group alone, members A, B, D and E are #901 to #904 and H1 and H2 are #905 and #906.

- `queue-repository`: A and B pass their manual check `k1`, D fails it, and E passes `k1` but has no run of its CI check `kci` (job `ci`) at its head.
  The queue lists A, B and D, each in a group commit of itself and the entries before it, and the driver posts `enqueued` and `checks_requested` for each.
  The window records each group commit live at the `head_ref` of its delivery (`merge-group-recorded`).
  The group commit of A and B gets a completed success (`group-success`).
  The group commit of A, B and D gets a completed failure titled `#903 of this merge group does not pass` (`group-failure`).
  Then D is dequeued and its group destroyed, and E enters the queue after B.
  A `merge_group` run of `ci` at the group commit of A, B and E succeeds, and no producer for merge groups is configured,
  so it proves nothing: that group commit gets a failure titled `#904 of this merge group does not pass` (`no-producer`).

- `destroyed`: a group commit of A gets `checks_requested` and then `destroyed`, and the window records it destroyed (`destroyed-recorded`).
  A queue read then lists A in that group commit and B in the next one, as a read GitHub answers from before the destroy would.
  The next group commit gets success (`witness-group-run`), and 10 seconds later the destroyed one has no write (`destroyed-no-write`).

- `forged-queue-branch`: the driver pushes `gh-readonly-queue/main/pr-901-<base>` to the fixture origin at a commit that holds A's change.
  It posts that branch's `push` delivery and a `merge_group` run of `ci` that succeeds there, and the stand-in's branch listings name the branch.
  No queue entry lists the commit.
  A later queue read lists A and B in new group commits, and the group commit of A and B gets success (`witness-group-run`).
  10 seconds later the pushed commit has no write (`forged-no-write`).

- `boot-recovery`: H1 and H2 pass.
  The driver stops Dispatch, makes the queue list H1 and H2 in two group commits, one a page, and clears the window reconcile's served periods.
  No delivery names the group commits, no pull request waits for a queue read (`boot-queue-unrequested`), the window holds no record of the second group commit,
  and the period that holds the restart is not served (`boot-period-unserved`).
  So the one read of the queue at the start is the window reconcile's pass for that period.
  Within 3 minutes of the start, less than the reconcile's 5-minute period, both group commits get success (`boot-group-run`); the second is on the queue's second page.
  Then, for 30 minutes from the write and with no delivery, Dispatch sends GitHub no merge queue read apart from the window reconcile's (`no-queue-reads`).

## How the watch tells the window reconcile's reads apart

No header tells one caller of GitHub from another, so the stand-in logs, for each repository, each read of three kinds with its time:
a merge queue read (a GraphQL query that names `mergeQueue`) with its page cursor, a branch rules read (`GET /repos/<repo>/rules/branches/main`),
and a readiness census (a GraphQL query that names `pullRequests(states:OPEN` and `reviewRequests`).
Each pass of the window reconcile reads the queue and then the branch rules; each readiness sweep reads the queue and then the census.
So the watch counts only first-page queue reads, and requires of each repository that:

- each first-page queue read from the write to 30 minutes after it has a branch rules read or a census of the same repository within 60 seconds of it, and

- the repository has no more first-page queue reads than branch rules reads and censuses within 60 seconds of that span.

A read on a timer of its own falls outside those windows; an extra read beside a pass breaks the count.
The watch waits 60 seconds past its end before it counts, so a pass that started just before the end has its branch rules read logged.

## Controls

Run the unchanged group first against the fixed server.
Apply each of the following changes to production code alone in a separate scratch build.
Reuse the unchanged driver and fixtures.
The listed assertion must fail; a setup failure or a failure only in another row is not evidence.

- `queue-repository` / `group-failure`: In `DecideGroup` (`packages/envoy/internal/dispatch/verification/group.go`), skip the `decision.miss` call for a stored decision that does not pass, so a member that does not pass at its queued head counts as passing.
  The group commit of A, B and D gets success, not the failure that names #903.

- `forged-queue-branch` / `forged-no-write`: In `readWindowQueue` (`packages/envoy/internal/dispatch/delivery/window_queue.go`), list the repository's `gh-readonly-queue/` branches through GitHub's branch listing and record each as a queue entry:
  the branch's commit as its group commit and the `pr-<n>` pull request at the head Dispatch stores for it.
  The pushed commit is recorded as a group of A, which passes, and gets success.

- `boot-recovery` / `boot-group-run`: In `WindowReconcile.Run` (`packages/envoy/internal/dispatch/delivery/window_reconcile.go`), treat the first owed period as served at the start: set `due` to one interval after the start, so the first pass runs then.
  The group commits are recorded at that pass, 5 minutes after the start, and get no run within the 3-minute bound.
