# Advisory lock registry

`advisorystore` holds one row for each advisory lock that Dispatch takes (`rows.go`), and each Go call takes its lock through that row's take (`take.go`).
This file publishes the order in which a transaction takes those locks, and the access facts that a write reads before its locks.
The doc comments of `rows.go`, `take.go`, `batch.go`, `lockwait.go`, `timers.go`, `recorder.go` and `order.go` say how a row, a take, a wait, a timer and a record work.

## The lock order

The lock order is learned from what runs, by the method of the Linux kernel's lock validator, lockdep (`order.go`).
With `DISPATCH_LOCK_ORDER_RECORD` set to a directory, the registry records each take of a traced connection with the classes that connection holds (`recorder.go`).
No production configuration sets the variable.
The tests' Postgres fixture hands its value to the registry (`storetest`, `RecordTo`), and package `store`'s own `TestMain` does the same for its tests.

CI's `dispatch-lock-order` job runs the server's concurrent write tests with the recorder on (`.github/scripts/dispatch-lock-order.sh`).
Then the order tests (`order_test.go`) build the graph of "taken after" between classes, and fail on each of these:

- a cycle of the graph that `KnownCycles` does not hold, a cycle through a listed cycle's exempt edge that is not that listed cycle among them;

- a listed cycle that no longer occurs;

- an edge that runs against `Order`;

- a test binary of the job that wrote no record file.

A class is a row's name, except for a take of a key that the transaction created and marked as created: that take has a class of its own.
The owner lock of an issue that a create numbers, and of a document that it creates, is such a class (`owner-lock/issue (created)`, `owner-lock/artifact (created)`, marked by `CreatedOwner`).
So is the room of a document that a create makes (`document-room (created)`, marked by `CreatedRoom`), whose id the create made itself.
A created class is marked only on a key that no other transaction can know before the commit: an id its transaction made itself, which no client supplied and no answer gave out before the commit.
So no other transaction can hold that key, and a take of it never waits.

A try never waits either.
Neither a try nor a take of a created class orders anything before what it took, so neither adds an edge into its class.
A class that either one took orders the takes after it, as any held class does.

The recorder sees the holds of one connection.
So a wait between two connections, through a row lock or a pool, is not in the graph.

One cycle is known and listed in `KnownCycles`:

- a create takes `owner-lock/project`, then `issue-rank`;

- a board PATCH that moves an issue takes `issue-rank`, then `owner-lock/issue`;

- an `/api/v1` read mark takes `owner-lock/issue`, then `owner-lock/project`.

One project and one issue of it meet all three writes, so the cycle can deadlock.
The change that `KnownCycles` names in `RemovedBy` removes the cycle at the board PATCH.
`Order` and the checks take out that write's edge, `issue-rank` to `owner-lock/issue`.

A call that waits for several owner advisory locks takes them in one round trip, one statement for each owner kind: documents, then issues, then projects (`store.LockOwners`).
Postgres sorts and deduplicates each kind's keys by the `hashtext` of each lock key.
So two writers of this build never take two owners in opposite orders.
The Inbox's mark, which takes a document and then an issue, never meets a call of this build over both in the other order.
A write that takes one owner after another takes the project whose event it appends last, as `putThreadRead` takes its thread's owner and then the project's.

A row that no recorded edge names stands where the code of its writers takes it; the comment of `Order` explains where several such rows stand.

The published order is `Order`, which `TestTheREADMEStatesThePublishedOrder` (`order_note_test.go`) holds this list to:

<!-- advisory lock order -->
- `lens-kind`
- `dependency-lock-gate`
- `project-issue-dependencies`
- `deployment-issue-dependencies`
- `dependency-tree`
- `person-marks`
- `machine-login-approvals`
- `access-group-name`
- `group-owner`
- `project-artifacts`
- `agent-artifacts`
- `pull-request-link-read`
- `owner-lock-gate`
- `owner-lock/artifact`
- `owner-lock/issue`
- `owner-lock/project`
- `spec-terms`
- `conditional-edit-queue`
- `project-copies`
- `decision-step`
- `decision-restore`
- `document-room`
- `document-room (created)`
- `issue-rank`
- `owner-lock/issue (created)`
- `owner-lock/artifact (created)`
- `priority-rank`
- `slack-channels`
- `session-owner`
- `test-hook`
- `storetest-template-hold`
- `storetest-template-build`
- `dashboard-assets`
- `deploy-program`
- `delivery-session-groups`
- `delivery-change-log`
- `legion-observations`
- `search-items`
- `merge-window-post-budget`
- `search-coverage-counts`
- `files-backfill`
- `duty-lease`
- `process-registry`
- `build-announce`
- `repo-rename`
- `priority-members`
- `migration`
<!-- end of advisory lock order -->

## Access reads before a write's locks

Some writes read an access fact before their locks, and read it again under them, where the second read decides.
Each such write has a race test in `internal/dispatch/api/access_reads_under_locks_test.go`.
The test changes the fact while the write waits for its lock, and sees the write refused.

- A create reads its own project's visibility for a scoped caller on the pool (`projectVisibility`).
  It reads the visibility again in the statement after the project's owner lock, sent in the same batch (`store.LockOwnerAndRead` in `createIssueFrom`).
  A change of visibility takes that same owner lock.

- A create or a PATCH reads the project of a parent or a `blocked_by` target of another project before any lock (`foreignDependencyTargets`).
  It reads that project again under the dependency locks (`readCreateParent`, `validateIssueParent`, `writeBlockedBy`).

- A create's P0 check of a new issue with no priority under a parent runs on the pool, and again under the dependency locks (`refuseNewChildP0WithoutScope`).

- A PATCH that closes an issue reads who may write its spec on the pool before the close's settlement (`spareSettlementOfARefusedClose`).
  It reads that again under the issue's owner lock (`refuseSpecWriterOfIssueWrite` in `writeIssue`).

- A suggestion comment that mentions someone reads whether its issue is open on the pool (`refuseOwnerBeforeResolving`).
  It reads that again under the issue's owner lock (`lockCommentOwner`).
  A plain comment is taken on a closed issue.

- Results retraction reads the project of the check's issue before its transaction (`projectOfRetractedCheck`, which `withinProjectScope` asks beside the result's own issue).
  In its transaction it reads the result, takes the owner lock of the check's issue, and reads that project again (`refuseRetractionOfUncoveredCheck`).

The access package's writes read a project's owner only under the project's owner lock (`access.LockForAccessWrite`, `access.ReadOwner`).
No route calls them yet.

`access.LockForAccessWrite` reads one access fact before its locks and stands on it.
It reads `access.RemovalOwes` once, with no lock, only to choose whether the write takes the removed person's approval lock before the project's owner lock.
That read never decides what the write writes.
`store.RecordMachineLoginRevocation` takes the approval lock itself without waiting, and refuses with `store.ErrMachineLoginApprovalInFlight` while another transaction holds it.
So a read that went stale costs one lock taken for nothing, or one refusal, and no wrong record.

The project that a request's address names is read once.
`withinProjectScope` (`internal/dispatch/api/project_scope.go`) reads it as the request's admission read.
A request admitted before a change of its project's visibility is ordered before that change, as an authorization at admission is.
A second read under the project's owner lock would make each scoped write wait on every writer of its project.
