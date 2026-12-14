# Advisory lock registry

`advisorystore` holds one row for each advisory lock that Dispatch takes (`rows.go`), and each Go call takes its lock through that row's take (`take.go`).
This file publishes the order in which a transaction takes those locks, and the access facts that a write reads before its locks, and says how a take in a batch is timed.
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
- `project-issue-dependencies`
- `deployment-issue-dependencies`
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
- `search-index-build`
- `merge-window-post-budget`
- `search-coverage-counts`
- `files-backfill`
- `duty-lease`
- `process-registry`
- `build-announce`
- `priority-members`
- `migration`
<!-- end of advisory lock order -->

## Access reads before a write's locks

Some writes read an access fact before their locks, and read it again under them, where the second read decides.
Each write that the list below names has a race test in `internal/dispatch/api/access_reads_under_locks_test.go`.
The test changes the fact while the write waits for its lock, and sees the write refused.

- A create reads its own project's visibility for a scoped caller on the pool (`projectVisibility`).
  It reads the visibility again in the statement after the project's owner lock, sent in the same batch (`store.LockOwnerAndRead` in `createIssueFrom`).
  A change of visibility takes that same owner lock.

- A create or a PATCH reads the project of a parent or a `blocked_by` target of another project before any lock (`foreignDependencyTargets`).
  It reads that project again under the dependency locks (`readCreateParent`, `validateIssueParent`, `writeBlockedBy`).

- A create's P0 check of a new issue with no priority under a parent runs on the pool, and again under the dependency locks (`refuseNewChildP0WithoutScope`).

- A PATCH that closes an issue, from a credential without the p0 scope, and that also makes the issue's own priority 0, clears it, or moves the issue under a parent, reads on the pool what the write does to the priority the issue passes down (`refuseP0BeforeSettlement`), before the close settles the issue's documents.
  It decides that again under the dependency locks, which every write of a priority or a parent takes first (`decidePatchP0` in `writeIssue`).
  Any other close makes no first read.

- A suggestion comment that mentions someone reads whether its issue is open on the pool (`refuseOwnerBeforeResolving`).
  It reads that again under the issue's owner lock (`lockCommentOwner`).
  A plain comment is taken on a closed issue.

- An upload to an issue reads whether the issue is open on the pool, before it reads the body (`refuseUploadToAClosedIssue`, through `refuseOwnerBeforeResolving`).
  It reads that again under the issue's owner lock (`requireOpenOwnerStatus` in `storeArtifact`).

- Results retraction reads the project of the check's issue before its transaction (`projectOfRetractedCheck`, which `withinProjectScope` asks beside the result's own issue).
  In its transaction it reads the result, takes the owner lock of the check's issue, and reads that project again (`refuseRetractionOfUncoveredCheck`).

- A result record reads the project of the check's issue on the pool (`resolveCheck` and `refuseUncoveredCheck` in `readResultRequest`).
  It reads that project again under both issues' owner locks (`refuseUncoveredCheck` in `recordResultUnderOwnerLocks`).

- A status change reads the project of the issue that its address names at admission (`withinProjectScope`).
  It reads that project again under the issue's owner lock (`issueProject` in `planStatusChangeUnderLocks`).

- A write of a project's controller reads the project's visibility at admission (`withinProjectScope`).
  It asks again whether the credential covers the project, on the visibility that it reads under the project's owner lock (`storeProjectController`).

The approve-only ask-answer gate reads its fact twice and has no race test, because no write can change that fact between the two reads.
It reads the ask's kind on the pool (`askKind` in `gateApproveOnlyAskAnswer`), and checks it again under the ask's owner lock (`approveOnlyAnswerRefusal`).
No server write changes an ask's kind; only migration `0035_drop_action_asks` ever did.

The access package's writes read a project's owner only under the project's owner lock (`access.LockForAccessWrite`, `access.ReadOwner`).
No route calls them yet.

`access.LockForAccessWrite` reads one access fact before its locks and stands on it.
It reads `access.RemovalOwes` once, with no lock, only to choose whether the write takes the removed person's approval lock before the project's owner lock.
That read never decides what the write writes.
`store.RecordMachineLoginRevocation` takes the approval lock itself without waiting, and refuses with `store.ErrMachineLoginApprovalInFlight` while another transaction holds it.
So a read that went stale costs one lock taken for nothing, or one refusal, and no wrong record.

For each scoped write that the list above does not name, `withinProjectScope` (`internal/dispatch/api/project_scope.go`) is the only read of the project that the request's address names.
It is the request's admission read.
A request admitted before a change of its project's visibility is ordered before that change, as an authorization at admission is.
A second read under the project's owner lock would make each scoped write wait on every writer of its project.

## Timing a take in a batch

The registry times each take it sends (`timers.go`): `envoy_dispatch_advisory_lock_wait_seconds{lock}` and `envoy_dispatch_advisory_lock_hold_seconds{lock}`, labelled by the row's name alone.
A take that goes out alone, a try or a statement that embeds a take, is timed by the client, from its send to its answer.

pgx sends a batch as one pipeline, and Postgres sends its answers only at the batch's end, so no client clock can time one statement of a batch.
A take in a batch, where every take that waits goes, is timed on the server's clock instead (`Batch.Send`).
Each part of a batch that holds a take starts with `select clock_timestamp()`, the server's time T0, against S, the client's clock at the start of the write carrying that statement, and a server time T is the client time S + (T - T0).
S comes from the write clock that `TraceConn` installs with the tracer (`TracePool` through it), never from the time pgx was handed the part.
The opening query's `pgx.QueryRewriter` arms the clock for this part after any deallocation round trip, without changing its SQL or server arguments, even on a connection without the tracer.
For frontend writes, S is the first flush after the latest frontend response read, above TLS.
A cold batch's preparation round trip ends in a response read before that flush, so preparation stays out of the hold.
`QueryExecModeExec` sends the batch through `pgconn.ExecBatch`, which bypasses the frontend writer: S is its first transport write that can carry T0, and stays fixed until the part ends.
Later writes and TLS records cannot overwrite the selected start; a large write's later records can block on the network while the server already runs the part.
A part with no clock, or no eligible write for its own capture, logs an error, also where no timer is installed, and times nothing: its takes observe no wait and no hold, while the connection still keeps their holds for the skip rule and the lock-order recorder.
A take's start is the clock that the lift just before a take that waits answers, or a clock read just before a take that does not wait, and its grant is the clock that its own statement answers after its lock.
Its wait runs from its start to its grant, and its hold starts at its grant, also when a later statement of the batch fails.
A take whose statement fails waits from its start to its failure's arrival, and starts no hold.
A batched owner try that took no key answers no clock, and observes no wait.

On a TLS connection the clock's carrier sits beneath TLS, so the final connection remains a `*tls.Conn` for pgx's SCRAM channel binding.
Only direct `ExecBatch` captures use the carrier's writes, and beneath TLS only a record that can carry T0, as Go's TLS client writes records in go1.27.3.
A part is armed after authentication and therefore after the TLS handshake; subsequent records each use their own transport write.
Beneath TLS 1.2 or earlier the record header names its type in the clear, and only an application data record counts, whatever its size.
Beneath TLS 1.3 every record's outer type is application data; the client's only post-handshake controls are its KeyUpdate answer, 27 bytes, and an alert, 24 bytes, while the first record that carries an opening T0 is at least 57 bytes, so a record of 27 bytes or fewer does not count.
`TestADirectPartTakesNoGoTLSControlRecord` drives a real Go client through a KeyUpdate request and its close alerts, and pins these sizes on the running Go.

A take in a batch sends its statement inside a select that answers the server's clock first, and hides that column from every reader of its result.
A test that finds a take waiting in `pg_stat_activity` reads that text from the take (`Take.SQL`); a statement that embeds a take embeds the row's own statement (`Take.Fragment`).

When the Go context of a batch ends before a take of it answers, pgx closes the connection, and no clock arrives.
That take observes no wait, starts no hold and adds no take to the recorder.
Where the tracer saw its batch go out, `envoy_dispatch_advisory_lock_cancelled_total{lock}` counts one for each row of it with a key that its transaction does not already hold; a batch the tracer never saw go out, whose context ended before it had a connection or which went on a connection without the tracer, counts nothing.
