# Advisory lock registry

`advisorystore` holds one row for each advisory lock that Dispatch takes (`families.go`, with the row's model in `rows.go` and its keys and statements in `statements.go`), and a Go call on its row takes its lock through that row's take (`take.go`).
Until every caller moves onto its row, callers in `store` and elsewhere still take the same keys through their older functions.
This file publishes the order in which a transaction takes those locks, and says how a take in a batch is timed.
The doc comments of `rows.go`, `take.go`, `batch.go`, `lockwait.go`, `timers.go`, `writeclock.go`, `recorder_testhooks.go` and `order.go` say how a row, a take, a wait, a timer, the write clock and a record work.

## The lock order

The lock order is learned from what runs, by the method of the Linux kernel's lock validator, lockdep (`order_testhooks.go`).
With `DISPATCH_LOCK_ORDER_RECORD` set to a directory, the registry of a test binary records each take of a traced connection with the classes that connection holds (`recorder_testhooks.go`).
Only a build with the `testhooks` tag holds the recorder and the graph, so the production server has neither.
A test binary that imports `store/storetest` hands the variable's value to the registry before its tests (`RecordTo`, in `storetest/lockorder.go`).

The order tests (`order_test.go`) read the records of that directory, build the graph of "taken after" between classes, and fail on each of these:

- a cycle of the graph;

- an edge that runs against `Order`;

- a test binary that `DISPATCH_LOCK_ORDER_PACKAGES` names and that wrote no record file.

Without `DISPATCH_LOCK_ORDER_RECORD`, they skip.

A class is a row's name, and a take of a key that its transaction creates is a take of that key's row.
`CreatedOwner` and `CreatedRoom` mark such a take, and the recorder writes its class as the row's name followed by ` (created)`, which says where the key came from and nothing more.
The graph counts that take as its row's at either end of an edge (`NewGraph`), so it adds every edge that another take of the row adds, and `Order` lists rows alone.
A key that its transaction made is no proof that no other transaction waits for the same lock: an issue's key can be guessed, and two keys can hash to one value.

A try never waits, so it adds no edge into what it took.
A create and a board move only try the `issue-rank` key of each of their projects, after their last owner lock (`boardrank.Lock`).
When another write holds such a key, they give every lock back, wait for the keys alone, keep them, and then only try their other locks.
So they never wait for the key while they hold an owner lock, nor for an owner lock while they hold the key.
A class that a try took orders the takes after it, as any held class does.

The recorder sees the holds of one connection.
So a wait between two connections, through a row lock or a pool, is not in the graph.

A write that takes one owner after another takes the project whose event it appends last, as `putThreadRead` takes its thread's owner and then the project's.
A project document's upload, rename and removal take `project-artifacts` before `owner-lock/artifact` (`docs.LockProjectArtifacts`, then the document's owner lock), so no taker makes the reverse edge that would let two writes wait on each other.
A document write takes its owner lock, then the document service's in-memory writer slot (`docs.JoinWrite`), then `project-copies` and `document-room`.
Most writers take their row locks and row writes, the owner row's among them, only in their write phase, after every advisory lock; some do not, such as `delivery.UpsertPullRequestHead` and the delivery-attempt routes.

A row that no recorded edge names stands where the code of its writers takes it; the comment of `Order` explains where several such rows stand.

`going-plan-writes` comes before the deploy, dependency, owner and rank locks.
A reversal takes it through `GoingRouteMutation.PrepareIssueWrite`, before the canonical route takes those locks, and keeps its reversal receipt in that transaction.
An approved call takes it first in a separate guard transaction (`serializeGoingWrites`), which stays open while the canonical route writes on another connection.
The recorder, which sees one connection's holds, can see the reversal's order but not the approved call's holds across those connections.
A reversal that waits for that lock holds no deploy key, so the call in flight can take the deploy keys of its own close and end.

A close that reads live checks takes its deploy advisory keys before any owner or row lock and locks no deploy row.
Each closing step of a status change closes one issue in a transaction of its own, so it takes the keys of that issue's checks and gives them back at its commit.
`PUT /api/v2/issues/{key}/state` closes its issues in one transaction, so it takes the keys of all their checks together: repository by repository in Go string order, and each key once.
Where every live check of a repository names its program, the close takes the shared key of each, in Go string order.
Where one names no program, the close takes the repository's program-set key exclusively, then the shared key of the sampled program if the repository has exactly one program.
Such a check has no standing pass when the repository has no program or several programs.
The program keys exclude recorders that take only a program key until the close commits; the close still compares every sampled row's id, commit and deployment time.
The keys carry the repository's name: after a rename, a rerun of an earlier run is recorded under the new name's keys and can still change the row that the close read under the old name.
An older recorder's insert of a program never recorded before is outside this exclusion.
Deploy fan-out changes only its progress fields and can hold a deploy row while waiting for an issue owner without making the close wait for that row.

`dependency-tree` comes right after `deployment-issue-dependencies`, and before the owner and rank locks.
A write of the wait graph takes the deployment's lock once and keeps it to its commit, and takes the locks of its issue trees in rounds, each round in the ascending order of the keys.
A round that finds a tree it does not hold gives its tree locks back at its savepoint, so no write waits for a tree of a later round while it holds one of an earlier round.

`issue-rank` comes before `document-room` and `spec-terms`.
A PATCH that moves an issue's rank takes `issue-rank` after its last owner lock (`openIssueWrite`), then the rooms of the issue's documents when it closes an issue with an open ask, and `spec-terms` when it also moves the issue under a spec root.

`document-room` comes before `spec-terms`.
A version write takes its document's room, and takes its spec root's `spec-terms` only when it carries an approval under that root, as a settlement that carries an approval does.
With `spec-terms` first, a version write under a spec root would take its root's terms before its room, and one that carries no approval would wait for terms it never reads.
One writer takes them the other way: a PATCH that reopens an issue under the parent-status rule.
It first holds the owner lock of the same issue on the same key as a writer that takes them in the published order, so the two take turns there.

`person-nodes-session` and then `person-nodes-person` come after `priority-members` and `command-bar-item`, which other deferred triggers take, because the deferred trigger that takes them, `person_nodes_settle`, runs behind every other deferred trigger of a commit.
The triggers that tell it what a write changed are themselves deferred, and they only insert a note.
No trigger asks for another lock after them, and PostgreSQL's own lock for the notifications of a commit comes last of all, held by a transaction that waits for nothing more.
So a save that holds a row or another key while it waits for a person never waits in a circle.
`person_nodes_lock` takes the keys of one name in ascending order, for all the sessions or people of the commit at once.

The published order is `Order`, which `TestTheREADMEStatesThePublishedOrder` (`order_note_test.go`) holds this list to:

<!-- advisory lock order -->
- `duty-lease`
- `migration`
- `key-fill-batch-turn`
- `workflow-task-attempt-keys-fill`
- `event-ids-raise`
- `lens-kind`
- `going-agent`
- `going-runs`
- `going-plan-writes`
- `deploy-program-set`
- `deploy-program`
- `proven-sessions`
- `issue-create-external`
- `external-link`
- `project-issue-dependencies`
- `deployment-issue-dependencies`
- `dependency-tree`
- `person-marks`
- `machine-login-approvals`
- `access-group-name`
- `group-owner`
- `project-artifacts`
- `agent-artifacts`
- `repository-default-branch`
- `pull-request-link-read`
- `pull-request-head-identity`
- `owner-lock/artifact`
- `owner-lock/issue`
- `owner-lock/project`
- `issue-rank`
- `project-copies`
- `document-room`
- `spec-terms`
- `priority-rank`
- `slack-channels`
- `session-owner`
- `session-tie`
- `session-first-use`
- `test-hook`
- `storetest-template-hold`
- `storetest-template-build`
- `storetest-run`
- `dashboard-assets`
- `delivery-session-groups`
- `delivery-change-log`
- `legion-observations`
- `search-items`
- `recipients-catch-up`
- `github-snippet-cache`
- `search-index-build`
- `meaning-vector-index-build`
- `meaning-graph-builds`
- `index-retirement`
- `owed-index-build`
- `meaning-vector-partition`
- `text-tree-partition`
- `merge-window-post-budget`
- `merge-bot-staging-start`
- `session-moves`
- `ci-lane-controls`
- `ci-loss`
- `github-send-allowances`
- `merge-window-base`
- `merge-window-readiness-check`
- `push-waits`
- `backlink-counts-expansion`
- `backlink-counts-ask`
- `search-upkeep-recount`
- `search-coverage-counts`
- `files-backfill`
- `hnsw-freeze-work`
- `process-registry`
- `build-announce`
- `meaning-vectors-owner`
- `search-coverage-issue`
- `legion-fence-activation`
- `legion-fence-gate`
- `priority-members`
- `command-bar-item`
- `person-nodes-session`
- `person-nodes-person`
- `clickhouse-migration`
- `migration-run`
- `github-graphql-slot`
<!-- end of advisory lock order -->

## How callers take their rows

A take that waits (`Take.waits`: neither a try nor a take that a statement embeds) lifts the role's default `statement_timeout` for its wait alone, and keeps a bound that its transaction or its session set of its own, unless that bound equals the default the connection recorded, which reads as no bound (`lockwait.go`), so a holder that rightly holds a lock past the default fails no waiter.
So each of these takes waits past the default: those of `access` (`access-group-name`, `group-owner`, `slack-channels`, `session-owner`, `session-tie`), `prioritystore` (`priority-rank`) and the dashboard (`dashboard-assets`); delivery's link reads (`pull-request-link-read`) of the window's park (through `lockParkableLinkReadsOf`), its deploy waits (`deploy-program-set` shared, then `deploy-program`, through `lockDeployProgram`) and, in a `testhooks` build alone, its session groups (`delivery-session-groups`, through `lockSessionGroups`); docs' room lock (`document-room`, through `lockDocumentRoom`, the opening of a room append, and `withRoomTx` when its caller waits, where it tries otherwise) and its project's copied asks (`project-copies`, through `lockProjectCopies`, which waits where no room is held and tries where one is); the merge window's post budget (`merge-window-post-budget`, through `lockPostBudget`); the GitHub snippet cache's publication (`github-snippet-cache`, through `LockGitHubSnippetCache`); and a GitHub send share's counts (`github-send-allowances`, through `LockGitHubSendAllowances`, the Locker that delivery and cievents hand `githubsend`).
Two of docs' waits lift the default the same way through `store`'s `QueueLockWait` rather than a take of this package: the owner lock that `lockArtifactOwner` takes through `store.HoldOwnerAndRead` (in a turn's opening it is a try, and the queue does the waiting), and the settlement's row fence (`lockSettlementFence`, a `for no key update` read of the document's block versions).
A third, the lock of a project's documents (`project-artifacts`, through `LockProjectArtifacts`), goes through `store.LockAdvisory`, which sends the registry's wait over its key (`WaitKeys`) under the same lift, and only tries the key in a turn's opening (`TryKeys`).
Delivery's locks of a head write and of the pass over stored pull requests go the same way: `repository-default-branch` (through `LockRepositoryHeadWrites`, and exclusive in the write of the branch), `pull-request-link-read` (through `lockHeadLinkReadOf` and `lockStoredPullRequestHeads`) and `pull-request-head-identity` (through `LockPullRequestHeadWrites`).
A write of a project's proven-sessions setting takes `proven-sessions` exclusive the same way (access's `lockProvenSessions`), and an issue's status or parent write takes it shared (sightkit's `lockProvenSessionsShared`).
So do `agent-artifacts`, `going-plan-writes`, `external-link`, `issue-create-external`, `person-marks` and `machine-login-approvals`, through `store.LockAdvisory` and `store.LockAdvisories`.
The registry times each of these takes as a statement over keys (below), and times no other take that goes through `store`, but for the locks of the dependency graph, the deploy locks of a close, and the tries of `issue-rank` that a create and a board move make (`Granted`, below).
The lift of each of these waits, those that go through `store` included, also sets a `client_connection_check_interval` of 1 s where none is in force, for the wait alone (`LiftDefaultStatementTimeout`), so a wait whose client is gone and whose cancel is lost ends within a second of the close and gives back the locks its transaction took.

- `delivery-change-log`: a group write, which only a `testhooks` build has, queues its take ahead of the write, on the write's own batch, and tracks it there (`Batch.Track`, through delivery's `queueLockChanges`), so the registry times the take and records its hold as it does for a take sent alone.

- `document-room`: a settlement during the document service's shutdown waits for the room's lock at most 100 ms, under a `lock_timeout` of its own that it sets in a savepoint and gives back after the take, and answers an error while the lock stays held (`docs`' `lockSettlementCursor`); outside a shutdown a settlement waits for the lock as any take does.

- `search-coverage-counts`: the counts loop's fold and each group's recount take it inside a transaction of their own (`embedqueue`), each holding the lock through that whole transaction; the issue-state refresh before a recount takes no `search-coverage-counts` lock.

- A statement over keys of several takes: store's turn queue tries, or waits for, the keys of several takes of one row, or of the three owner rows together, in one statement, and learns which key was busy.
  It reads each take's keys from the take (`Take.Keys`): each `TakeKey` names its key in `Text`, the same for every spelling of it, and gives it in `SQL` as an advisory lock function's arguments, built from the row's key form, which takes the key the row's statements take (`TestEveryTakeKeyTakesItsRowsKey`).
  The registry builds the statement (`TryKeys`, `WaitKeys`) from the row's key form, over an array of the keys' inputs, so each row has one text for its wait and one for each mode it tries in, whatever the number of keys.
  The three owner rows share those texts: each row's key hashes the owner's kind and key (`issue:ACME-1`) under one namespace, so one statement binds and hashes that whole key, and takes an issue's, an artifact's and a project's keys together, as `owner_lock` does.
  A try takes its keys in the order given, in one mode, and goes on past a busy key; a row's exclusive try is the try its statements make, and its shared try a try of its statements that takes its key shared, as each row that lists one does.
  A wait sorts its keys by their numbers, the owner keys of the three rows together, exclusive before shared on equal numbers, in a materialized common table expression, which Postgres neither flattens nor reorders, and takes them in that order, exclusive and shared mixed.
  That is the order in which each of the row's own statements over several keys takes them (`owner_lock`, the link reads, repository-default-branch's shared take), so a wait and such a statement over the same keys take them in one order.
  A try of several keys learns at which of the keys it found busy a wait over them would stand first from the statement's `InLine`, which answers the indexes of the keys in the wait's order.
  repository-default-branch's statement over several repositories takes their keys shared only, and a transaction takes one repository's key exclusive, never several: an older build takes the shared keys in the order of the repositories' names, so an exclusive take of several of them across builds could deadlock.
  An issue-state close takes deploy-program-set keys exclusive and deploy-program keys shared, each in a call of its own, repository by repository in Go string order (above), so one close can hold several set keys exclusive, and hold a program key shared while it asks for a set key exclusive.
  A wait over two set keys, in any modes, could hold the one such a close asks for next while it asks for one the close holds; a wait over two program keys could hold the program key that a deploy write asks for while that write holds the set key the close asks for, and ask exclusive for a program key the close holds: either meets the close in 40P01 (each row's `Guards`).
  A wait over program keys all shared meets no such ring through granted locks: of the locks held, only a deploy write's one program key exclusive conflicts with it, and what that write asks for after its program key, the owner locks of the repository's projects, comes later in the published order.
  It can still queue behind a deploy write's exclusive request that itself waits; where that queue closes a cycle, Postgres reorders it at its deadlock check, so the wait ends in no 40P01, but it can wait until `deadlock_timeout`, and a shorter statement_timeout can end it first.
  `WaitKeys` panics for a wait for two keys exclusive of repository-default-branch, for a wait for two keys of deploy-program-set in any modes, and for a wait for two keys of deploy-program one or both of which are exclusive; it builds a wait for one repository-default-branch key exclusive and others shared, a shared wait over several of them, an exclusive wait for one repository spelled twice, which is one key, a shared wait over several deploy-program keys, and a wait for one deploy key in either mode.
  A row whose own statement takes several keys in the order of their text, session-owner by login, has no wait over keys: `WaitKeys` panics for it.
  The caller queues the statement as an item of a registry `Batch` on its own batch (`Batch.QueueKeys`, store's `LockBatch.QueueKeys`) and sends that batch through `Batch.Send`, part by part as store's `SendBatch` does, under the statement_timeout in force, which it sets around the statement itself.
  `Close` alone reads the results of a part that holds a statement over keys: their `Exec`, `Query` and `QueryRow`, and the readers of a `QueuedTake` given them, read nothing and answer an error.
  The statement's callback fills its answer (`KeyAnswer`) before the callback of the statement queued after it, so the read that the keys guard, queued right behind it, reads which keys it took.
  `Batch.Send` wraps the callbacks queued before it, and `Batch.Track` the callback of a take: one that fails on the client after it read its result cleanly, such as one that answers `pgx.ErrNoRows`, does not keep the statement from being read.
  Once such a callback returns, the registry closes the rows it opened through `Query` or `QueryRow` and left open: in `QueryExecModeExec` a result left open makes the reads after it, the probe's and the statement's among them, fail where rows are left in it, and read the results before their own where only its end is left.
  A failure that the callback answered, or that those rows hold, is one the registry cannot tell from the server's (`Batch.QueueKeys`).
  The registry times, holds and records the keys as one take of its own in a batch, as it does a take of several owners: one wait for each row of the keys, and, on a connection with the registry's tracer, one hold for each row's keys granted, which the transaction's end or the rollback of a savepoint begun before it ends, and one line on the lock-order record that takes each such row, tried or not.

## Timing a take in a batch

The registry times each take it sends (`timers.go`): `envoy_dispatch_advisory_lock_wait_seconds{lock}` and `envoy_dispatch_advisory_lock_hold_seconds{lock}`, labelled by the row's name alone.
`cmd/dispatch` registers the timers (`Instrument`) before it opens the store, so the takes of its boot are timed too.
A try, or a statement that embeds a take, sent on its own is timed by the client, from its send to its answer.
A polled try (`PollTry`) is the exception: its refused tries record nothing, and its grant records one wait from its first try's start through the grant, retry pauses included.
A try of several receipts' `ci-loss` keys (`TryCILosses`) times, holds and records the key of each receipt it answers.
A select that embeds a try of `backlink-counts-ask` for each of its rows (`TryBacklinkCountsMarkedAsks`, `TryBacklinkCountsAsksToFill`) does the same for each ask it answers.
Such a select holds only the keys of the rows it answers when it applies its try after its other conditions.
The try is then the only condition of an outer select over a subquery that holds the other conditions, and a `limit` or an `offset 0` in the subquery keeps Postgres from pulling the subquery up or moving the try down into it.

The locks of the dependency graph that a write takes in its turn (`store.LockDependencyGraph`, `store.LockDependencyTrees`), the deploy locks of a close (`delivery.LockCheckedDeploys`), and the `issue-rank` keys of a create and a board move (`boardrank.Lock`), go through statements of the store's queue, and the registry notes each grant (`Granted`).
Its wait runs from the write's first ask for that lock to the grant, with the waits in memory.
A write that gives its locks back to wait for another one takes them again later, and each grant counts.

A write's owner locks, and the keys that it takes through `store.LockAdvisory` and `store.LockAdvisories`, go through statements over keys (`Batch.QueueKeys`), timed as below, so an owner lock's timer shows the lock statement, its try or its wait in line, and not the write's wait in memory.
A try of several owners outside a turn (`store.TryLockOwners`) is the owner rows' try (`OwnerLocks` with `Tried`), sent alone and timed by the client.
A write's whole wait for its turn is store's `envoy_dispatch_owner_turn_wait_seconds{writer,outcome}`: the time from the write's start to its turn, or to the end of its wait, without the load of an edit's document (`Pool.RegisterTurnMetrics`).

pgx sends a batch as one pipeline, and Postgres sends its answers only at the batch's end, so no client clock can time one statement of a batch.
A take in a batch, including a queued try, is timed on the server's clock instead (`Batch.Send`); every take that waits and that no statement embeds goes through a batch.
Each part of a batch that holds a take starts with `select clock_timestamp()`, the server's time T0, against S, the client's clock at the start of the write carrying that statement, and a server time T is the client time S + (T - T0).
S comes from the write clock that `TraceConn` installs with the tracer (`TracePool` through it), never from the time pgx was handed the part.
The opening query's `pgx.QueryRewriter` arms the clock for this part after any deallocation round trip, without changing its SQL or server arguments, even on a connection without the tracer.
For frontend writes, S is the first flush after the latest frontend response read, above TLS.
A cold batch's preparation round trip ends in a response read before that flush, so preparation stays out of the hold.
So do the round trips in which the save of a take that waits has the wait's statements prepared under its lift, which pgx runs after the part's clock is armed (`lockwait.go`).
`QueryExecModeExec` sends the batch through `pgconn.ExecBatch`, which bypasses the frontend writer: S is its first transport write that can carry T0, and stays fixed until the part ends.
Later writes and TLS records cannot overwrite the selected start; a large write's later records can block on the network while the server already runs the part.
A part with no clock, or no eligible write for its own capture, logs an error, also where no timer is installed, and times nothing: its takes observe no wait and no hold, while the connection still keeps their holds for the skip rule and the lock-order recorder.
A take's start is the clock that the lift just before a take that waits answers, or a clock read just before a take that does not wait, and its grant is the clock that its own statement answers after its lock.
Its wait runs from its start to its grant, and its hold starts at its grant, also when a later statement of the batch fails.
A take whose statement fails waits from its start to its failure's arrival, and starts no hold.
A batched owner try that took no key answers no clock, and observes no wait.

A statement over keys (`Batch.QueueKeys`) gets no lift and no save or restore of its own, and its own rows carry the server's clock.
`Batch.Send` places one probe of the registry's own right before it: the part's `select clock_timestamp()` in a part with takes, and `select 1` elsewhere.
The probe goes out in the same pipeline as the statement over keys, so it costs no round trip of its own, save where pgx first prepares the probe on its own.
It takes no lock and waits for none, and it runs under the statement_timeout in force, like the statement behind it.
pgx hands a failure on to every read after it, so only the answer to a statement in front of the statement over keys in its pgx batch tells whether Postgres ran it.
`Batch.QueueKeys` says how the statement over keys answers: `ErrNotRun` where the registry knows it holds no key, `ErrNotRead` where it cannot read the answer and cannot tell that Postgres did not run the statement, and else its own answer.
One that answers either error observes no wait, starts no hold and adds no take to the recorder, as a take of the registry's in its place.
A statement over keys in a pgx batch that pgx never sent answers `ErrNotRun` where pgx runs none of that pgx batch's callbacks, as where it cannot encode an argument, or the part's context ended before the send in a mode that sends the pgx batch as a pipeline; and where, in `QueryExecModeExec` or `QueryExecModeSimpleProtocol`, pgx hands those callbacks a failure that it says it met before it sent anything (`pgconn.SafeToRetry`), as where the part's context ended before the send.
In `QueryExecModeExec` pgconn's failure to encode a message of the pgx batch, such as a statement of more than 65535 parameters, carries no such mark, so the registry cannot tell it from a failure after the send, and the statement answers `ErrNotRead`.
The start of a statement over keys is its own statement's start (`statement_timestamp()`), which each of its rows answers, and the clock of each row that answers a grant is that grant's.
That start is the statement's own in pgx's extended protocol, which binds and executes each statement of a batch on its own; the simple protocol joins the batch into one query, whose start every statement of it answers.
In a part with no take, it reads them against the S of the write that carries it, which its own `pgx.QueryRewriter` arms, or shares with a statement over keys queued before it in the same write, and takes its start for that S: so the time the statements queued before it in that write ran is missing from the client's clock of its grants, and its hold starts that much early.
In a part with takes, it reads them against the part's T0 and S.
Its wait runs from its start to its last grant, as a batched take's from the clock read just before it to its grant, or from S to the arrival of its own failure, also where that failure comes before its first row.
A try of keys that took none answers no row, and observes no wait, as a batched owner try that took none.
The context of each part that `Batch.Send` sends carries every statement over keys of its batch, so the part whose context ends counts each one that has not answered as cancelled, those of a later part that never goes out included; otherwise a statement over keys that has not answered when its part's results close observes no wait, starts no hold and adds no take to the recorder.

On a TLS connection the clock's carrier sits beneath TLS, so the final connection remains a `*tls.Conn` for pgx's SCRAM channel binding.
Only direct `ExecBatch` captures use the carrier's writes, and beneath TLS only a record that can carry T0, as Go's TLS client writes records in go1.27.3.
A part is armed after authentication and therefore after the TLS handshake; subsequent records each use their own transport write.
Beneath TLS 1.2 or earlier the record header names its type in the clear, and only an application data record counts, whatever its size.
Beneath TLS 1.3 every record's outer type is application data; the client's only post-handshake controls are its KeyUpdate answer, 27 bytes, and an alert, 24 bytes, while the first record that carries an opening T0 is at least 57 bytes, so a record of 27 bytes or fewer does not count.
`TestADirectPartTakesNoGoTLSControlRecord` drives a real Go client through a KeyUpdate request and its close alerts, and pins these sizes on the running Go.

A take in a batch sends its statement inside a select that answers the server's clock first, and hides that column from every reader of its result.
A test that finds a take waiting in `pg_stat_activity` reads that text from the take (`Take.SQL`); a statement that embeds a take embeds the row's own statement (`Take.Fragment`).

`Batch.Send`'s rule for its sender: the sender sends a part on one transaction, under the context that `Batch.Send` hands it, as one pgx batch or as several, which together hold the part's queued queries, or copies of them, in their order, and nothing else; it runs nothing else on the transaction between the pgx batches of the part; and it sends no pgx batch of the part after one failed, that is, after pgx's `Close` of one answered an error, so that the results it returns answer that failure on `Close`.
A copy, such as store's transactions send, serves as its query: a take is known by its timed text, and a statement over keys and its probe by their callbacks and the statement's rewriter.
The registry answers a sender that keeps the rule exactly.
A take whose statement has not run when one of those pgx batches ends stays open on its connection, and is timed and recorded as in one pgx batch when a later one runs its statement, against the part's T0, which the first of them carried, except that one that is the first statement of its pgx batch and that a fatal failure of the server's ends while it waits observes no wait.
A take whose statement has not run when the part's results close, or when its connection ends before that, observes no wait, starts no hold and adds no take to the recorder.
A statement over keys whose probe went out in an earlier pgx batch is the first statement of its own, which pgx hands no earlier failure, and answers as `Batch.QueueKeys` says; where it ran, it is timed, held and recorded as in one pgx batch.
A take that is the first statement of its pgx batch, which pgx answers no complete result but a failure that is not the server's, a fatal one of the server's, or one on a closed connection, holds nothing: pgx did not send its pgx batch, or the connection broke or ended, or the part's context ended, before it answered, so it observes no wait and starts no hold, while one that fails on the server, not fatally, with its connection left open keeps its own failure and its wait.
Any other sender, such as one that sends a pgx batch of a part after one failed, adds or reorders statements, runs other statements on the transaction between the pgx batches of a part, sends under another context, or sends across the end of the transaction, gets no exact answer from the registry, and rolls the transaction back on any failure.

When the Go context of a batch ends before a take of it answers, pgx closes the connection, and no clock arrives.
That take observes no wait, starts no hold and adds no take to the recorder.
Where the tracer saw its batch go out, `envoy_dispatch_advisory_lock_cancelled_total{lock}` counts one for each row of it with a key that its transaction does not already hold; a batch the tracer never saw go out, whose context ended before it had a connection or which went on a connection without the tracer, counts nothing.
