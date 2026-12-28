# Advisory lock registry

`advisorystore` holds one row for each advisory lock that Dispatch takes (`rows.go`), and each Go call takes its lock through that row's take (`take.go`).
Until every caller moves onto its row, callers in `store` and elsewhere still take the same keys through their older functions.
This file publishes the order in which a transaction takes those locks, and the access facts that a write reads before its locks, and says how a take in a batch is timed.
The doc comments of `rows.go`, `take.go`, `batch.go`, `lockwait.go`, `timers.go`, `recorder.go` and `order.go` say how a row, a take, a wait, a timer and a record work.

## The lock order

The lock order is learned from what runs, by the method of the Linux kernel's lock validator, lockdep (`order.go`).
With `DISPATCH_LOCK_ORDER_RECORD` set to a directory, the registry records each take of a traced connection with the classes that connection holds (`recorder.go`).
No production configuration sets the variable.
The tests' Postgres fixture hands its value to the registry (`storetest`, `RecordTo`), and package `store`'s own `TestMain` does the same for its tests.

`.github/scripts/dispatch-lock-order.sh`, run in a build Job with a real Postgres at the head under review, runs the server's concurrent write tests with the recorder on.
Then the order tests (`order_test.go`) build the graph of "taken after" between classes, and fail on each of these:

- a cycle of the graph that `KnownCycles` does not hold, a cycle through a listed cycle's exempt edge that is not that listed cycle among them;

- a listed cycle that no longer occurs;

- an edge that runs against `Order`;

- a test binary of that run that wrote no record file.

A class is a row's name, except for a take of a key that the transaction created and marked as created: that take has a class of its own.
The owner lock of an issue that a create numbers, and of a document that it creates, is such a class (`owner-lock/issue (created)`, `owner-lock/artifact (created)`, marked by `CreatedOwner`).
So is the room of a document that a create makes (`document-room (created)`, marked by `CreatedRoom`), whose id the create made itself.
A created class is marked only on a key whose lock no other transaction takes before the commit.
A document's id and its room's id are ids the create made itself, which no client supplied and no answer gave out before the commit.
An issue's key can be guessed, since it is its project's key and the next number.
But a write takes an issue's owner lock only once it has seen that issue exist, and an issue exists for another transaction only once its create committed: a write that locks an issue its request names reads first that the issue exists, as `requireIssueV2`, `refuseMissingIssue` and `refuseMissingPatchIssues` in `internal/dispatch/api` do, and every other write locks an issue that a row it read names, which names only an issue that exists.
So no other transaction can hold that key, and a take of it never waits.

A try never waits either.
Neither a try nor a take of a created class orders anything before what it took, so neither adds an edge into its class.
So a move between equal neighbours, which tries the `issue-rank` key of each of its projects after its owner locks (`boardrank.TryRankKeys`), adds no edge from an owner lock into `issue-rank`, and `issue-rank` keeps its place in the order.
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

A call that waits for several owner advisory locks takes them in one batch, one statement for each owner kind: documents, then issues, then projects (`store.LockOwners`).
Postgres sorts and deduplicates each kind's keys by the `hashtext` of each lock key.
So two writers of this build never take two owners in opposite orders.
The Inbox's mark, which takes a document and then an issue, never meets a call of this build over both in the other order.
A write that takes one owner after another takes the project whose event it appends last, as `putThreadRead` takes its thread's owner and then the project's.
A project document's upload, rename and removal take `project-artifacts` before `owner-lock/artifact` (`docs.LockProjectArtifacts`, then the document's owner lock), so no taker makes the reverse edge that would let two writes wait on each other.
A document write takes its owner lock, then the document service's in-memory writer slot (`docs.JoinWrite`), then `project-copies` and `document-room`.
Most writers take their row locks and row writes, the owner row's among them, only in their write phase, after every advisory lock; some do not, such as `markInboxReadThreads`, `delivery.UpsertPullRequestHead` and the delivery-attempt routes.

A row that no recorded edge names stands where the code of its writers takes it; the comment of `Order` explains where several such rows stand.

`going-plan-writes` comes before the dependency, rank and owner locks.
A reversal takes it through `goingRouteMutation.prepareIssueWrite`, before the canonical route takes those locks, and keeps its reversal receipt in that transaction.
An approved call takes it first in a separate guard transaction (`serializeGoingWrites`), which stays open while the canonical route writes on another connection.
The recorder sees the reversal's same-connection order, but not the approved call's holds across those connections.

`issue-rank` comes before `spec-terms` and `document-room`.
A PATCH that moves an issue's rank takes `issue-rank` first (`writeIssue`), then `spec-terms` when it also moves the issue under a spec root, or the rooms of the issue's documents when it closes an issue with an open ask.
The one write that takes a room and then `issue-rank` is a create, and its room is `document-room (created)`, which stands before `issue-rank`.

`spec-terms` has no single place against `document-room`.
No test of the lock-order lane takes it, since none of them configures a spec root.
Its writers take it before a document's room, as a PATCH that reopens an issue under the parent-status rule and the decisions step's restore do, and after one, as a settlement that carries an approval under a spec root does.
Each such pair first holds the owner lock of the same issue on the same key, so two of them take turns there and never deadlock.
So the place of `spec-terms` in `Order` claims no order against `document-room`.

The published order is `Order`, which `TestTheREADMEStatesThePublishedOrder` (`order_note_test.go`) holds this list to:

<!-- advisory lock order -->
- `duty-lease`
- `deploy-program`
- `migration`
- `event-ids-raise`
- `lens-kind`
- `going-agent`
- `going-runs`
- `going-plan-writes`
- `proven-sessions`
- `external-link`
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
- `document-room (created)`
- `issue-rank`
- `spec-terms`
- `conditional-edit-queue`
- `project-copies`
- `decision-step`
- `decision-restore`
- `document-room`
- `owner-lock/issue (created)`
- `owner-lock/artifact (created)`
- `priority-rank`
- `slack-channels`
- `session-owner`
- `test-hook`
- `storetest-template-hold`
- `storetest-template-build`
- `storetest-run`
- `dashboard-assets`
- `delivery-session-groups`
- `delivery-change-log`
- `legion-observations`
- `search-items`
- `github-snippet-cache`
- `search-index-build`
- `meaning-vector-index-build`
- `index-retirement`
- `meaning-vector-partition`
- `text-tree-partition`
- `merge-window-post-budget`
- `merge-bot-staging-start`
- `ci-merged-head`
- `session-moves`
- `ci-lane-controls`
- `ci-loss`
- `merge-window-base`
- `merge-window-readiness-policy`
- `merge-window-readiness-check`
- `push-waits`
- `backlink-counts-expansion`
- `backlink-counts-ask`
- `search-coverage-counts`
- `files-backfill`
- `hnsw-freeze-work`
- `process-registry`
- `build-announce`
- `meaning-vectors-owner`
- `priority-members`
- `clickhouse-migration`
- `deferred-index-build`
- `github-graphql-slot`
<!-- end of advisory lock order -->

## Access reads before a write's locks

An access fact decides whether a caller may see a write's target or make the write: a project's visibility and owner, the credential's coverage of the project, the caller's member kind, scopes, roles and bindings, the ownership of a run that the write names, and the open state of the owner that the write lands on.
Some writes read an access fact before their locks, and read it again under them, where the second read decides.
For each entry of the list below, `internal/dispatch/api/access_reads_under_locks_test.go` has a race test.
The test changes a fact that the entry reads twice while the write waits for its lock, and sees the write refused.

- A create that files a new issue reads its own project's visibility for a scoped caller on the pool (`projectVisibility`).
  It reads the visibility again in the statement after the project's owner lock, sent in the same batch (`store.LockOwnerAndRead` in `createIssueFrom`).
  A change of visibility takes that same owner lock.

- A create through `POST` issues that names priority 0, from a credential without the p0 scope, decides on the pool whether its caller is the project's controller (`controllerRole` in `refuseP0WithoutScope`).
  It decides that again after the project's owner lock (`refuseP0WithoutScope` in `createIssueFrom`), which a write of the controller takes too.

- A create or a PATCH reads the project of a parent or a `blocked_by` target of another project before any lock (`foreignDependencyTargets`), for a credential that names one project and for a caller whose viewer hides rows.
  For a credential that names one project, it reads that project again under the dependency locks (`readCreateParent`, `validateIssueParent`, `writeBlockedBy`, `writeNeedsChange`); a caller whose viewer hides rows is judged on its viewer before the locks alone (`referenceSeen`), which stands on the admission read below.

- A create's P0 check of a new issue with no priority under a parent, from a credential without the p0 scope, reads, on the pool and again under the dependency locks, the priority that the parent passes down and, for a credential that names one project, whether it covers the parent's project (`access.CredentialCovers`); unless such a credential does not cover it, it reads, where the parent passes down P0, the writer's rights to make the new issue P0 (`refuseNewChildP0WithoutScope`).

- A PATCH that closes an issue, from a credential without the p0 scope, and that also names priority 0, clears the issue's own priority, or names a parent, reads on the pool what the write does to the priority the issue passes down (`refuseP0BeforeSettlement`), before the close settles the issue's documents.
  It decides that again under the dependency locks, which a PATCH that writes a priority or a parent takes first (`decidePatchP0` in `writeIssueAttempt`, which `writeIssue` runs).
  Any other close makes no first read of what the issue passes down.

- An ask, a comment, an upload, a version or a review decides the owner's state under the owner's lock, through `lockOwnerForWrite` (`requireOpenOwnerStatus` or `lockCommentOwner`), which refuses a deleted project document 410 `ARTIFACT_DELETED`, and a closed issue where the write says so (`closedWrite`).
  A claim, a PATCH, a check result and a document rebuild read the owner's row for themselves under its lock, and refuse on their own.
  A comment or an ask on a project document reads whether the document is deleted on the pool (`documentOwnerForHandler`), and is refused under the lock when a delete commits while it waits.
  A suggestion comment that mentions someone reads whether its issue is open on the pool (`refuseOwnerBeforeResolving`), and an upload to an issue reads that on the pool before it reads the body (`refuseUploadToAClosedIssue`).
  Each of the two is refused under the issue's owner lock when the issue closes while it waits.
  A plain comment is taken on a closed issue.

- A rebuild reads whether its document is deleted on the pool (`loadArtifactForRequest` in `rebuildDocument`).
  It reads that again in the statement after the document's owner lock (`lockArtifactOwner` in `docs.RebuildDocument`).

- Results retraction reads the project of the check's issue before its transaction (`projectOfRetractedCheck`, which `withinProjectScope` asks beside the result's own issue).
  In its transaction it reads the result, takes the owner lock of the check's issue, and reads that project again (`refuseRetractionOfUncoveredCheck`).

- A result record reads the project of the check's issue on the pool, and the caller's viewer where the request carries one (`resolveCheck` and `refuseUncoveredCheck` in `readResultRequest`).
  It reads that project, and that viewer, again under both issues' owner locks (`refuseHiddenResultCheck` in `recordResultUnderOwnerLocks`, through `freshResultViewer`).

- A status change reads the project of the issue that its address names at admission (`withinProjectScope`).
  It reads that project again under the issue's owner lock (`issueProject` in `planStatusChangeUnderLocks`).

- A parent approval, `POST /api/v2/issues/{key}/parent-approvals`, reads the child's parent in its transaction before any lock (`lockParentApprover` in `takeParentApproval`, which `recordParentApproval` runs).
  In the statement after both issues' owner locks it reads again whether the child still has that parent, and reads the parent architect's claim and the visibility of the parent's project; it decides on those reads (`store.LockOwnersAndRead`).

- A write of a project's access, `PUT /api/v2/projects/{key}/access` and the `PUT` and `DELETE` of `/api/v2/projects/{key}/access/persons/{email}`, reads the project's owner on the pool and decides on it whether the caller may change the project's access (`access.ReadOwner` in `projectAccessWriter`, `mayChangeAccess`).
  It reads the owner again in its transaction once it holds the project's owner lock (`access.LockForAccessWrite` in `writeProjectAccess`), and decides again on that read; a change of owner takes the same lock (`access.SetOwner`).
  Both decisions read the caller's member kind once, at admission (`callerViewer`, the request's viewer).
  They stand on that read for `putMember`'s reason: no route makes a member restricted (409 `RESTRICTED_MEMBER_UNAVAILABLE`), so the kind can only widen.
  That holds only while that route refuses restricted: a route that makes a member restricted needs a second read of the caller's kind under the owner lock, and its race test.

The approve-only ask-answer gate reads its fact twice and has no race test, because no write can change that fact between the two reads.
It reads the ask's kind on the pool (`askKind` in `gateApproveOnlyAskAnswer`), and checks it again under the ask's owner lock (`approveOnlyAnswerRefusal`).
`PUT /api/v2/asks/{id}/state` reads the same kind on the pool, and checks it again under that lock (`recordAnswer`).
No server write changes an ask's kind; of the server and its migrations, only migration `0035_drop_action_asks` ever did.

These writes read an access fact before their locks and stand on that read, each for the reason it gives:

- The answer to an external ref that Dispatch already imported into the create's own project (`respondWithExistingExternalIssue`, through `answerExistingExternalIssue` in `createIssueFrom`) writes no issue of the project, and, in a transaction of its own, takes only that issue's owner lock, which no change of visibility takes.
  So it stands on the create's reads of whether its caller may see the project (`projectVisibility` and the viewer's sight, in `createIssueFrom`), made on the pool and, for a credential that names one project, again under the project's owner lock when another create imported the ref after this one's first read of it.
  A ref imported into another project is refused 400 `EXTERNAL_PROJECT_MISMATCH`, also where another create imports it after this one's first read of it; where the request carries the caller's viewer (`viewerFrom`), as the create routes' sight gate makes it, the refusal names that issue only if the viewer sees its project, a read that words the refusal alone and that `answerExistingExternalIssue` makes before the create's locks or, for a ref imported after that first read, after the create's transaction rolled back.

- A subscriber removal, `DELETE` of an issue's or a document's subscriber in either API version (`unsubscribeIssueSession`, `unsubscribeArtifactSession`, `unsubscribeIssueSessionV2`, `unsubscribeArtifactSessionV2`), decides before any lock whether its caller may see the object's project.
  It decides that at admission, by the route's sight check (`sightPath`) or, for a credential scoped to projects, by `withinProjectScope`; a removal of an issue's subscriber by a caller without the person scope decides it again on the request's viewer, which admission resolved (`requireSeenIssue`).
  No read under a lock decides it again.
  A person, or a credential that holds the person scope, may remove another session's subscription (`subscriptionRemover`).
  Each right is the caller's own, read when the request is authenticated: a person's sign-in, or the scopes of the credential (`optionalActor`).
  Every removal stands on its admission read: a request admitted before a change of its project's visibility is ordered before that change.

- A write that names a run of the command bar reads the run's author and whether the run is live once (`withinGoingRun`).
  No server write changes a run's author, and only time ends its life: the POST inserts the run's row of `going_requests` with its `ends_at` (`contracts.GoingRunWindow` after the POST), and the run is live until then.
  The sweep deletes the row once `contracts.GoingRequestTTL` has passed since the POST: `goingRunsPastTheHour` selects it and `goRunGone` deletes it.

- The facts that the Envoy listener holds, such as a session's hand-off, are not rows of Dispatch, and no Dispatch lock orders them.

- A write of a project's controller (`putProjectController`) binds a controller only for that project's Legion daemon, whose credential names the project (`provesProjectDaemon`), and clears it for that daemon or for a credential that holds the person scope.
  Each right is the credential's own, read when the request is authenticated.
  Whether the caller may see the project is decided at admission, by the route's sight check (`sightProjectSettings`) or, for a credential scoped to projects such as the daemon's, by `withinProjectScope`.
  No read under the project's owner lock decides it again.
  The write stands on that admission read: a request admitted before a change of its project's visibility is ordered before that change.

- A push subscription, `POST /api/v2/me/push-subscriptions`, reads the caller's session generation on the pool and checks that the cookie's session is current (`CurrentSessionGeneration`), which is the cookie's authentication, before `pushstore.Put` stores the subscription with that generation and reads nothing again.
  Each send reads the recipient's generation again, `for share`, and deletes a subscription whose stored generation is lower (`sendOne` in `push/deliveries.go`), so a subscription stored for a session that ended while the write waited never gets a send.

- A change of a member's kind, `PUT /api/v2/members/{email}` (`putMember`), reads on the pool whether its caller is an administrator who is a full member (`requireAdmin`), before `access.SetMemberKind` takes its locks, and never reads it again.
  The route refuses the kind restricted (409 `RESTRICTED_MEMBER_UNAVAILABLE`), and it is the one server write of a member's kind, so no write makes the caller restricted while the change waits: the fact can only widen.
  That holds only while the route refuses restricted: a route that makes a member restricted needs a second read of the caller's kind under those locks, and its race test.

- Before a close settles an issue's documents, `settleIssueBeforeClose` (`issue_ask_lifecycle.go`) reads on the pool whether the issue is open (`issueStatus` with `pooledOwnerRead`), and settles its documents only then.
  It stands on that read: settling an issue's documents before its close is best effort, and the close goes on when settlement fails (it logs the failure and continues).
  A stale read either settles an issue that closed meanwhile, which is harmless, or skips settlement, which leaves the state of a failed settlement.

- A reasoning node reserved for its author is seen by its author alone.
  The write that makes a lens, a finding or a risk mints its id and sets its visibility and its author, and no later write changes either: a change of its state writes the node as the store holds it.

A write that takes no advisory lock, such as the near-copy refusal, the CI result on a project, and the agent-token mint and its PATCH (`createAgentToken`, `updateAgentTokenScopes`), which read the caller token's scopes at authentication, is outside the order this file publishes.

`access.LockForAccessWrite` reads one access fact before its locks and stands on it.
It reads `access.RemovalOwes` once, with no lock, only to choose whether the write takes the removed person's approval lock before the project's owner lock.
That read never decides what the write writes.
`store.RecordMachineLoginRevocation` takes the approval lock itself without waiting, and refuses with `store.ErrMachineLoginApprovalInFlight` while another transaction holds it.
So a read that went stale costs one lock taken for nothing, or one refusal, and no wrong record.

A request's admission reads what its caller sees: the caller's viewer (`requestViewer`, `internal/dispatch/api/graph_reader.go`) and, for some writes, whether the caller sees what the write names.
A search of the server's code for each call, on a write's path, of the helpers that read the caller's sight or a project's visibility finds these reads, each made while the write holds no lock, before its first lock or, in a write that retries, before an attempt's locks after an earlier attempt rolled back, unless its entry says otherwise:

- The sight gate (`holdToSight` and `holdToSightClass`, `internal/dispatch/api/sight.go`).
  For a write classed `sightFiltered`, `sightUntilPrivate` or `sightOpenOnly`, it reads the caller's viewer.
  For a write classed `sightPath` or `sightProjectSettings`, it reads the viewer, whether the row that the path names exists, and whether the caller sees it, unless `holdToSightClass` lets the route or the caller through without some of those reads, and it answers a row the caller does not see as one that does not exist.
  Beside the gate, every route classed `sightProjectSettings` also reads, through `holdOpenViewer` (`server.go`), whether the caller is a full member.
  For a write whose address names its project (`scopeProject`) from a caller whose credential names one project, the gate reads the viewer and runs none of `holdToSightClass`'s reads.

- `withinProjectScope` (`project_scope.go`) reads, for each write whose address names its project (`scopeProject`) from a caller whose credential names one project (`callerProject`), that project and its visibility.
  Each write it admits stands on that read as its admission; where a write that the first list or the last list below names reads the caller's viewer, or a project's visibility for the caller, again under a lock, its entry says so.

- The result record and its dry run read the visibility of the project of the check's issue, and the caller's viewer again through `freshResultViewer` (`resolveCheck`, `refuseUncoveredCheck`, `refuseHiddenResultCheck` and `refuseHiddenResultProject`, in `results.go` and `results_settled_check.go`); the first list's entry names the record's reads of both under its locks.

- `withinSeenTarget` (`seen_target.go`) reads whether the caller sees the ask whose id a path names, as an ask, a thread or a mark of either, or the issue of a comment's create.

- `withinSeenDocument` (`document_project.go`) reads whether the caller sees the document that the path of a route classed `sightUntilPrivate` names, the document of a mark among them.

- `resolveIDPrefixes` (`id_prefix.go`) reads, for a route whose path names an object by a prefix of its id, the object among those the caller sees.

- `markHiddenTargets` (`seen_target.go`) reads, in their handlers, whether the caller sees each document and each ask that the items of `PATCH /api/v2/me/marks` name (through `markHiddenMarkTargets`), and each ask whose id a thread of the named-thread form of `POST /api/v1/me/inbox/dismiss` names.

- `callerReadsIssue` (`document_project.go`) reads, for an upload to an issue (`POST` of `/api/v1` and `/api/v2/issues/{key}/artifacts`, through `refuseUploadToAClosedIssue`), whether the caller reads the issue's project.

- `requireSeenIssue` (`subscribers.go`) reads, for a removal of an issue's subscriber by a caller without the person scope, whether the caller sees the issue.

- An issue's create (`createIssueFrom`, `issue_create.go`), an outage join's among them, reads whether the caller's viewer sees the project it creates in (`viewer.Sees`, on the viewer that `callerViewer` reads where the request carries none), the project's visibility for a credential that names one project (`projectVisibility`), and, for a new issue with no priority under a parent, from a credential without the p0 scope, whether a credential that names one project covers the parent's project (`refuseNewChildP0WithoutScope`); the first list names the create's reads under its locks, the external ref's entry above names the read that words its refusal, and the last list below names its spec's pointer check.

- `allowedProjectLogin` (`issue_assignee.go`) reads, for a person that a restricted member names in an ask's `asked_of` or as an issue's assignee (`parseIssueAssignee`), whether that person is one of the people of the project that the member sees.

- `readsProjectOf` (`graph_reader.go`) reads, for an ask's rewrite (`POST /api/v2/asks/{id}/rewrites` and `.../instructed-rewrites`, and the same routes under `/api/v1`), whether the caller sees the ask's project.

- `gateDelegatedWrite` (`delegation_policy.go`) reads, for a write by a delegated credential, the project of each target that the write's request names, such as the comment, ask or message it replies to (`delegationTargets`), and refuses a target outside the credential's one project.

- The document socket, `GET /ws/doc/{room}`, whose appends write the room's document, reads when it opens the caller's viewer (`holdUntilPrivate` with `documentSocketViewer`, read again where the socket's access epoch moved) and whether the caller reads the room's document (`seenDocumentSocket`, through `roomReadBy` and `callerReads`, `document_project.go`), and, while it stays open, at an interval (`roomReadInterval`), whether the caller's credential still reads the project of that document (`documentSocketStillReadsRoom`, through `canReadRoom`), a read that no lock orders; each append reads that again under the room's lock, as the last list below says.

- `pointerEnd` (`pointer_routes.go`, through `farEndUnseen` and `nodeSeenBy` in `sight.go`) tests whether the caller sees the far end of a `prevented_by` pointer, or of a `constrained_by` pointer to a constraint, against the viewer read at admission; every such pointer write but the append or retarget of a `prevented_by` pointer tests it before its first lock, and a risk's write (`writeRisk`, `reasoning_routes.go`) and a pre-mortem's conversion (`checkPremortemMap`, `premortem_convert.go`) test their far ends under their reasoning owner locks.

- The answer of an issue's create, PATCH, status write, status change or claim, once its transaction has ended, drops the keys of the parent and priority source of each issue it answers where the caller's viewer does not see their projects, or where that read fails (`projectWrittenIssue` and `projectIssueKeyFields` in `issue_visibility.go`, `projectStatusChangeKeys` in `status_change_answer.go`, through `hiddenIssueKeys` in `sight.go`), and a repeat of a keyed write drops them the same way from the answer it replays, with the keys of a kept conflict's issues and reasons (`projectKeptIssueKeys` in `issue_answer_replay.go`); these reads shape the answer and decide no write.

- The first list names the reads that the create and the PATCH make of a parent's or a `blocked_by` target's project (`foreignDependencyTargets`) and the access writes' read of a caller's member kind (`mayChangeAccess`), and the second names the member-kind change's (`requireAdmin`).

A definition (`POST /api/v2/definitions`, through `defineSubject` and `referenceTargets` in `definitions.go` and `reference_targets.go`), the agent-token mint (`tokenProjects`), going requests (`createGoingRequestFrom`, `going_routes.go`), related searches (`answerRelated`) and the delivery rank read what the caller sees too, and take no advisory lock.

Each of these reads that a write decides on while it holds no lock is the request's admission; where an entry above or a list below does not say that the write reads it again under a lock, the write stands on it as on an authorization at admission: a request admitted before a change of its project's visibility, or of what its caller sees, counts as ordered before that change, even where it commits after it.
A second read under the project's owner lock would make each such write that does not take that lock already wait on each write that holds it; one that takes it, such as `PUT /api/v1/projects/{key}/default-assignee`, stands on its admission read of what its caller sees by that rule too, though the lock puts a change of visibility that commits while it waits before it.
Where the controller rule admitted such a write, the write reads the project's controller again before it commits, as the list below says.

These writes read what the caller sees, or another access fact, again under one of their locks, as each entry says:

- Of the first list above, the create, the reads of a parent's or a `blocked_by` target's project for a credential that names one project, the P0 check of a new issue under a parent, the results retraction, the result record, the status change and the parent approval, as each entry says.

- The Inbox's mark-all (`POST /api/v1/me/inbox/read`, `.../read-by-type`, and `PATCH /api/v2/me/marks` with `read_through`) and the filter forms of its dismissal (`POST /api/v1/me/inbox/dismiss`, `.../dismiss-by-type`, and `PATCH /api/v2/me/marks` with `dismissed_through` or `dismissed: false`).
  Under the person's marks lock (`lockPersonMarks`), the read of the threads they mark computes the caller's visibility in its own snapshot (`access.ResolveArgumentSQL`), so the rows they act on are those the caller sees under the lock.

- A write of a document's text by a caller with a credential, such as a document's new version, a new document's upload or an issue create's spec, whose text adds a pointer to a block of another document that checks the issue tree (`ChecksIssueTree`).
  In the write's transaction, under the locks it holds by then, `refs.BlockTargets` resolves the caller's viewer again (`access.Resolve`, through `refuseBlockPointers` in `internal/dispatch/docs/mutation.go`) to judge which of the pointer's targets the caller sees.

- A status change, and a write through `writeIssue` (a PATCH, `POST /api/v2/issues/{key}/status-writes` and an outage's end).
  Under their locks, each reads the visibility of the projects of the ancestors that the parent-status rule reopens (`reopenedIssues`, `parent_status_rule.go`) and of its parent-status conflicts (`parentStatusConflictOf`); the status change reads that of the issues it leaves out (`readIssueWriteRows`), and a write through `writeIssue`, where its request asks, that of its open children in other projects (`refuseOpenForeignChildren`); for a credential that names one project, each judges those issues by whether it covers their projects (`access.CredentialCovers`).

- A document socket's append (`docs/room_appends.go`).
  Under the room's lock (`advisorystore.LockDocumentRoom`), `checkSocketProjectAccess` reads again whether the caller's credential reads the project of the room's document (`canReadRoom`), in a statement that computes the caller's visibility in its own snapshot (`access.ResolveArgumentSQL`).

- A settings write that the controller rule admits from a credential without the settings scope: each route that names `controllerRule` as the alternative of its scope (`OAuthAlternative`) or of a body field's authority, as `PATCH /api/v2/projects/{key}` does for `default_assignee` and `proven_sessions`.
  The rule reads on the pool whether the caller proves the session that the project binds as its controller (`controllerRole` in `admitController`, which `gateControllerRule` and `gateV2Authorities` run).
  Before each of the write's transactions commits, `recheckAdmittedController` reads that binding again under the share lock of the project's controller row (`lockControllerRole`), so a controller replaced or cleared before the write commits refuses it 403 `OAUTH_SCOPE_REQUIRED`, and nothing is written.

- A PATCH that closes an issue, from a credential other than a person's own, reads on the pool, before the close settles the issue's documents, whether its caller may remove the issue's `legion` label where the PATCH replaces the labels, and, where the parent-status rule holds for the issue's project, whether it may close the issue as a child of a Legion tree (`refuseUnauthorizedCloseBeforeSettlement`, through `checkLegionLabelRemoval` and `authorizeChildStatus`).
  It decides both again in its transaction after its owner locks (`authorizeChildStatus` and `checkLegionLabelRemoval` in `writeIssueAttempt`), and where the project's controller granted either, it reads that binding again under the share lock of the controller row before it writes (`lockProjectStatusControllerMatch`).
  So a controller cleared while the PATCH waits refuses it 403 `LEGION_LABEL_NOT_PERMITTED` or `STATUS_WRITE_NOT_PERMITTED`.

- A write through `writeIssue` that names status `done` (a PATCH among them), and each closing step of a status change (`readClosingChecks`), read on the pool whether the issue is open (`issueStatus` with `pooledOwnerRead` in `readCloseChecks`, `close_checks.go`).
  For an issue that is not open, `readCloseChecks` returns a nil read instead of reading its checks.
  Under the issue's owner lock, a write that now closes the issue calls `confirmCloseCheckRead` (`writeIssueAttempt`, `issue_patch.go`), which answers `errStaleCloseChecks` for that nil read.
  Both paths run through `writeIssue` (`issue_patch_rank.go`), which clears `call.closeRead` and retries, up to `closeCheckAttempts`, so the write reads and judges the close checks again.
  `TestACloseRechecksItsChecksWhenItsIssueReopensBetweenItsTwoReads` (`internal/dispatch/api/access_reads_under_locks_close_open_test.go`) reopens the issue between those reads, and checks that failing checks refuse the close while passing checks let it close.

Some writes test rows under their locks against the viewer read at admission, without reading the viewer again: a status change's left-out and conflicting issues, a rank neighbour, the far end of a risk or of a `prevented_by` pointer's append or retarget, a pre-mortem's checks, each person that a comment, an ask, an answer or an issue's message mentions (`visiblePersonMentions`, through `projectNamedPeople`), the issue that holds an external link a PATCH names (`refuseTakenExternalLinks`, which words its refusal alone), and a spec form's judgment in an approval request, a parent approval, an approval's answer or review, an upload's carried approval, a restore or a reopen's carry, which, for a viewer that is not open, judges the text against the project keys that viewer sees and the people of the judged document's project that it reads (`baseContext` in `spec_form.go`); in each but the restore, for a viewer that hides rows, it then tests which of the issues and documents its refusal names, and in a v1 approval request which issues its answer names, the caller sees (`heldTo` and `summaryFor`, through `hiddenIssueKeys` and a read of the documents' visibility), a test that decides no write, though a read that fails fails the write; a carry that the documents service makes with no viewer read judges against a viewer it builds of the version's restricted people (its authors and, outside a restored text, those whose answer or resolution changed one of its copied asks), where it has any; a restore that a repair makes with no viewer read is judged against every project and person; and a restore tests the issues and documents it names against a viewer it builds of the ask's project and stores those words in the ask's resolution.
A PATCH that moves an issue's rank reads the caller's viewer (`viewerAt` in `writeIssue`, which reads it where the request carries none) and tests its neighbours that way before its locks too, in its transaction (`boardrank.PlanMove` in `planBoardMove`); a PATCH that also closes the issue runs the same test on the pool first (`probeEqualMove`), whose only refusal is of an equal move while an earlier release rolls (`boardrank.ProbeOlderRelease`), not of a neighbour the caller does not see.

## Timing a take in a batch

The registry times each take it sends (`timers.go`): `envoy_dispatch_advisory_lock_wait_seconds{lock}` and `envoy_dispatch_advisory_lock_hold_seconds{lock}`, labelled by the row's name alone.
A take sent on its own, including a standalone try or a statement that embeds a take, is timed by the client, from its send to its answer.
A polled try (`PollTry`) is the exception: its refused tries record nothing, and its grant records one wait from its first try's start through the grant, retry pauses included (`store.pollSessionKey`).
A select that embeds a try of `backlink-counts-ask` for each of its rows times, holds and records the key of each ask it answers.
Each such select, the recount's and the fill's (`refs/kept_counts_worker.go`), applies its try after its other conditions, so it holds only the keys of the rows it answers.
In each, the try is the only condition of an outer select over a subquery that holds the other conditions, and the subquery's `limit` (the recount's) or `offset 0` (the fill's) keeps Postgres from pulling the subquery up or moving the try down into it.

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
