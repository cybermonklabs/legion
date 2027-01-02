**Outcome:** Closing an issue, or changing its status, no longer waits while Dispatch ranks the whole project, so its time does not grow with the number of issues in the project.

**Why:** INFRA-10403: each close read the order of the whole project twice, with the project locked, so a close took seconds in a large project. On `main` at `3309ecab5ea6`, one close through `PATCH` read 123 rows of `issues` with 20 issues in the order and 2,575 with 600. Through `PUT` of the state it read 194 and 3,717.

**Change:**
- A save that can move a project's order adds a row to `delivery_rank_order_wakes` and raises the project's revision. It no longer reads the order.
- The one server process that has the outbox's publisher hold reads the order after the commit, in a snapshot without the project's lock, and stores the `project.updated` event. Each project has a goroutine of its own, so a slow project does not hold up another.
- Several saves can share one event. An event is stored only if the rows that asked for it still wait, and if its revision is above the last published one. The keys do not decide, because an order can go away and come back.
- The publisher looks at the waiting rows at each commit's notice and every 5 s besides, so a lost notice does not hold an order back. It ends the read of an order after 5 s and tries again after 1 s, so a read that hangs does not silence its project.
- A save that cannot move the order, such as a step from in progress to testing or a new priority, raises no revision and sends no event. The same holds for a list of blockers that the issue already has. A new parent always sends an event, and so does a place on the board that gives the issue another rank, also where the order stays as it was. A project whose order holds none of the issues that the save affects gets none either: its readers would otherwise see that an issue hidden from them changed.
- A close no longer reads every issue of every project. It asked twice which projects a save can affect, with the SQL function `delivery_rank_order_projects`. From its sixth call on a connection, PostgreSQL 18 ran that function with a plan that reads the whole table `issues`. The save now asks with a statement of its own, which reads each affected issue by its key. The statement runs with the rights of the tables' owner (`store.OwnerFindsMovedRankOrders`, which the nine routes that reach it declare), so it also finds a project that the writer cannot see once requests run behind the row policies.
- A write can give an issue the status that it already has. If the issue still has a closing time beside an open status, that write reopens it and the closed issues above it. It now locks the projects whose order this moves, as each other reopening does. No rule of the database excludes such an issue. I do not know of one.
- **A switch of a project's visibility (#22141)** still tells each project that is linked to it to read its issues and its order again. `delivery_rank_order_wakes` holds three kinds of row since then, and the publisher does all of them. In one turn of a project it first finds the linked projects of a switch, then sends the event of an owed reread, then reads and sends the order. An order that was read before a reread is not sent after it: the daemon would take it, and nothing later would correct it. So an order is stored only if its revision is above the last order's and not below the last reread's.
- `GET /api/v2/projects/{key}/rank-order` still gives the order at the moment of the read.
- A reopen of an issue now settles its documents at once. Before, `MarkReopenOwedAskDocuments` marked them and started nothing, so they waited for the pass that runs once a minute. Until then, a question that somebody had deleted while the issue was closed stood open again.

**Proven by:** one probe over the real HTTP handlers, run on `main` at `c8e7e26a2f84` and on this branch at `b655c38577a2` in one Job on one machine, on copies of the same seeded database.

Time of a close in ms (p50 / p95 / slowest). "Size" is the number of issues in the project's order, and "saves" is how many other saves and closes start each second beside it.

| Size | Saves | `main` | This branch |
|---|---|---|---|
| 1,336 | none | 250 / 269 / 295 | 15 / 32 / 49 |
| 1,336 | 2 | 236 / 435 / 594 | 13 / 34 / 64 |
| 1,336 | 16 | 11,418 / 54,124 / 54,344 | 12 / 31 / 32 |
| 11,160 | none | 12,006 / 12,552 / 12,552 (5 closes) | 10 / 26 / 42 |
| 11,160 | 16 | not run | 12 / 43 / 46 |

- **The order follows each close:** every close on this branch got its event, the slowest 1.1 s after the save with 11,160 issues and 0.25 s with 1,336.
- **A dead publisher holds the order back for seconds only:** with two real servers, I killed the one that publishes right after a save, three times. The other took over, and the event came 6.2 s after the save.
- **All tables,** the machine and the run in the pod that failed are on the issue: dispatch://INFRA-10403/comment/7f8fee57-f4af-410d-9e8b-cd8dc84b37a0

**Limits:**
- No event comes while NATS cannot be reached, because no process has the publisher hold then. The rows wait, and the next holder publishes them.
- The publisher works on at most four projects at once.
- While a server of the version before this one still runs, it can take a project's rows and send nothing, where the order is the one of the last event. The newest event is right then, but it names an older revision.

**Not proven:**
- The times in production. The figures come from a machine of the build cluster, where one read of an order takes about half as long as in production.
- The time of a close with documents. The comparison closes issues that have none. That the number of statements of a close does not grow with its documents is held by tests since #17511.
- The daemon's order reads in a project ten times as large. `GET rank-order` took 454 to 559 ms (p95) with 11,160 issues in the order, and 40 to 62 ms with 1,336. In production expect about twice that. So at ten times today's size some listings of the daemon would reach their limit of 1 s, write a warning and go by the order that the daemon has. The owed pass has 4 s. Both limits stay as they are: the architect decided that under dispatch://INFRA-10403/comment/78e6844c-9d3a-427f-b466-31a7105b4ebf.
- At 16 saves a second in one project, the bar holds only with a database about as fast as production's. In a pod with 2 CPUs the same load failed it.

**Commits apart from the main change:**

| Commit | What |
|---|---|
| `22be84f8d9` | The repair of the reopen |
| `7c4d4a7082`, `1448398dc1` | Five cleanups from the review of #17511, listed below |
| `5155f98bc7` | The repair of the intake test |
| `d3449dfa56` | What the review of #20868 left: tests and two sentences of `ARCHITECTURE.md`, in `packages/daemon` only |
| `da0fb71118`, `eb888e2394` | What the review of #22065 left in the linked-root test, see below |

The other commits are the main change, merges of `main`, and what those merges needed. `main` had split the document service, the outbox's role and the router into more files; `legion-carry` carried this branch across them without a conflict. The last merge needed one file by hand, the linked-root test, which #22065 had changed on `main`. The two before it were joined by hand too:
- #21896 had made the write of an issue's fields a list of steps. The merge takes that file and puts the changes of this branch into the steps.
- #21768 (INFRA-7423) had moved the locks of such a write into its opening, which waits for its turn without a connection. The opening locks the same projects as on `main`, and `prepareRest` then reads which of them the write can move (`movedRankOrders`). `main` also took the row in `projects` of each project whose order a save can move, because the save stored that order's event. A save stores no such event any more, so it takes the rows that its own events need: those of `ControllerFeed.Closed` and `ControllerFeed.Changed`. The list `ControllerFeed.Projects` is gone.

  **The later read names no project that the opening did not lock.** Its issues are among the opening's: an ancestor that reopens is one of the locked chain, and each neighbour that the board rewrites is one of `rankPlan.Owners`. Between the two reads only a new blocker link could add a project. Such a link starts at an issue that the read already reaches, or ends at one of the write's own issues. Its writer, a change of an issue or a create, first locks the projects of each end that exists already (`LockRankProjects`, or `LockRankOrders` for the state route), and this write holds at least one of them. So the link's writer waits until this write has committed. No issue changes its project.

  One race is left: another write can commit a blocker link between the opening's lock and the second read, and so add a project that the opening did not lock. The write is taken then: it stages that project too and writes a warning to the log. This is safe, because the commit raises that project's revision in the same transaction, and the publisher reads the order after it. No test holds this.

## Contract change census

What changes on the wire is the `project.updated` event whose `changed` is `["rank_order"]`:

| | Before | Now |
|---|---|---|
| When | in the transaction of the save, before the save's own event | after the save's commit, usually within a second |
| Actor | the person or session that saved | `system/dispatch` |
| How many | one for each save that changed the keys | one for one or more saves |
| Keys | always other keys than the last event's | can repeat them, with a higher `rank_order.revision` |
| `rank_revision` | the project's revision at the commit | the revision of the order in the event |

The answer of a status change names the events that the save stored (`write_recipients.event_ids`). It no longer names the order's event, because the save does not store it (`testdata/status-change/changed.json`).

Readers, from `git grep -n rank_order` and `git grep -n rank_revision` over the repository without tests:

- **The Legion daemon** (`packages/daemon/internal/intake/decode.go`) takes an order only above the revision it has, so a repeated order changes nothing. It needs the new order before it gives a freed slot. Since #20868, which has merged, it reads the order itself before it gives a slot by that order.
- **Dispatch's web app** (`packages/dispatch/web/src/api/event-refresh.ts`) leaves out an event whose only change is `rank_order`. It needs no change.
- **Envoy's listener** passes the event on and does not read these fields.

Producers: the publisher in `packages/envoy/internal/dispatch/api/issues/rank_order.go` is the only one. A server of the version before this one still stores its events itself while both run. The publisher compares revisions, and it stores nothing where the old server took the rows, so the newest event never names an order that is gone.

**Until the daemon with #20868 is released,** the old daemon and this server work together, with one cost. The old daemon knows only the order of the last event, and that event now comes after the event of the close, usually within a second. A slot that the old daemon gives in that time goes by the order from before the close, so it can go to another issue than the first one. Nothing is lost, and the next order comes with its own event. The daemon with #20868 works with the server of today too, so the two can be released in either order. No migration.

## Tests that changed or went

- `TestAWriteThatKeepsTheOrderPublishesNothing` is now `TestAWriteThatChangesNoInputOfTheOrderPublishesNothing`. A save that changes an input and leaves the order as it was now brings an event with a higher revision.
- `RequirePublishedOrder` runs the publisher until nothing waits, and then looks. It also requires the actor `system/dispatch`.
- `TestARunOverTheOrdersOfProjectsLetsTheirWritesGoFirstOnlyOnce` is gone: the publisher no longer goes over the projects one after another.
- `TestTheOrderOfAProjectWaitsForItsRevisionWithoutTheProject` is now `TestTheOrderOfAProjectWaitsForTheProjectsRowWithoutTheProject`: the publisher no longer locks the project's revision, and it waits for the row in `projects` without the project's lock.
- `TestACreateDoesNotDeadlockWithABoardMoveThatPublishesItsProjectsOrder` is gone: a board move stores no event of the order any more, so that circle of locks cannot form. `TestRankWritersCoexistWithBothOwnerLockOrders` holds the locks that a create and a board move still share.
- `TestNoWriteMovesTheOrderAtTheSameRevision…` is the inventory of the writes that can move an order: each listed write, and 50 writes drawn from the fixed seed 10403, with planned delivery off and on. INVENTORY_RED
- New, each red without the rule that it names: `TestALateOrderIsNotPublishedOnceAnEarlierServerTookItsRows`, `TestAnOrderWhoseNoticeWasLostIsPublishedAtTheNextLook`, `TestAReadOfAnOrderThatNeverReturnsEndsAndIsTriedAgain`, `TestAnOrderReadBeforeARereadIsNotPublishedAfterIt`, `TestAStateWriteStagesOnlyForItsStepsThatMoveAnOrder`, `TestAWriteThatFeedsTwoControllersTakesTheirProjectsInTheOrderOfTheKeys`, and six rows of `TestAWriteStagesOnlyAProjectWhoseOrderHoldsAnIssueThatItAffects`.
- `TestAProjectWhoseRereadIsBeingTakenIsOwedAnotherByASwitch` is new beside the tests of #22141, because up to four projects now run at once. Those tests keep what they assert; only the function that starts the publisher has another name.
- Three tests expect another number of order events, because an event now follows each save that changes an input: the ordinary close in `TestTheCommittedOrderPlacesAnEligibleActiveIssueBeforeTheTodoOfItsRank` (3, was 2), the three steps of `TestTheCommittedOrderUsesTheBlockersVerifiedClose` (2, 3 and 4, were 1, 1 and 2), and `TestALinkWriteBesideAStatusWriteOfItsTargetsProjectPublishesTheOrderBothLeave` (1, was 2, since the two saves share one event).
- `TestAWithdrawnAskWhoseBlockLeftWhileClosedIsRestoredAtTheReopen` no longer starts the minute pass by hand after the reopen: that call hid the missing start. `TestAReopenSettlesTheDocumentThatAQuestionLeftBeforeTheClose` is new. Both fail without the repair. The two tests of a reworded question no longer make that call either, since they pass without it.
- A repair of a test that fails on `main` on a busy machine: `TestADispatchEventWhoseIssueKeepsFailingComesBackLaterEachTimeAndSettlesOnceItReconciles` in the daemon's `internal/intake` gave a write to the database 200 ms of real time. It failed so in a run for #20868. With the limit at 1 ms it fails 3 of 3 times with the same message. It now has the time that the test itself has, and passes 10 of 10.
- `TestANewIssueWaitsForItsBlockersProjectWithoutItsOwnProjectsRow` and `TestAnIssueWriteWaitsForAnotherProjectsRowWithoutItsOwn`, both new on `main`, are now `TestAnIssueWriteDoesNotWaitForTheRowOfAnotherProjectWhoseOrderItMoves`. On `main` a create, a close and a change of a blocker store the order's event of each project that they move, so they wait for those projects' rows. The new test has both halves, for a create, a change of priority and blocker, and a close: the save answers while another write still holds such a row, and once that write lets it go, the order's event follows. It also requires the event to the controller of the save's own project.
- `TestScratchDispatchLinkedRootAfterReopenAndUnlink`, which #22065 repaired on `main`, holds more. It says who holds the slot at each step: nobody while the issue is at `todo`, and the issue once it is `in_progress`. It wants exactly one move to `in_progress` in the outbox then, also after a later listing. The case `listing` runs one more listing with its owed pass and wants the issue started there: a readmitted root first owes the return of its members, so the pass that readmits it leaves the start to the next one. Before, the case would have stayed green if that root never started.
- `TestAWriteOfTheStatusThatAnIssueHasReopensItsParentAndMovesTheOrder` is new, for the issue with a closing time and an open status. Without the lock, both routes that change a status answer 503 `WRITE_CONFLICT` there.
- `TestACloseReadsNoOrder` stands in the package `closes`, where `main` has put the tests of a close.
- In the follow-up to #20868, the tests of a late order save the new order only once no roster read can still bring it to the daemon. The stand-in for Dispatch sends the request's key back on a refused status write and keeps that refusal for a repeat, as Dispatch does.

## Cleanups from the review of #17511

They are in `7c4d4a7082`, and none changes what a close does. `1448398dc1` puts back one check of the settlement's timer that the first had taken out.

- `core.WithFenceRefusalSoFar` is gone. It kept a refusal of the fence that came after a close's outcome from changing the answer, and nothing that writes follows that outcome any more.
- Which documents of an issue owe a settlement is stated once, in `docs.DocumentsOwingSettlement`. The repair of an issue's asks had a copy of the rule. Which version of a document is its newest is stated once too, in `versions.NewestDocument`.
- `asks.DocumentsOfOpenRequests` is now `documentsNamedForApproval`, beside its only reader in `docs`.
- The three places that end a document's armed settlement because something newer decides share `supersedeSettlementLocked`.
- `TestACloseReadsACheckThatIsStoredAndNotYetInTheOpenDocument` asks for each route's exact refusal and for `d1 (no, no_result)`. Before, any 409 whose body held `d1` passed.

## Verification

On the build cluster, with Bazel, at this pull request's head `291430a90055`, which holds `main` up to `0c6e1552b6`. Every row that says "running" gets its result here when the run ends.

| What | Result |
|---|---|
| `go vet -tags testhooks` over `internal/dispatch/...` and `cmd/dispatch/...`, and `go vet -tags e2e` over the daemon's `internal/daemon` and `internal/intake`, each with its tests | running |
| `//:gazelle_test` | running |
| The linked-root test of the daemon, with a real Dispatch | running. At `da0fb71118`, before the check of the outbox and the last merge, both cases pass (`20270102T024533Z-da0fb71118af-ad6e`) |
| The test targets of Dispatch's server that the change reaches: documents, store, references, asks, outbox, ranks, and the HTTP tests, in 18 Jobs | running |
| The whole daemon against this server, in 9 Jobs: the 112 shards of `internal/daemon`, `internal/admit`, `internal/intake`, `internal/workflow`, and the two scripts that compare Dispatch's order with the daemon's | running |
| The tests that the checks `c-fixed` and `c-same` name | running |
| The closes of the table above once more, this head alone, since #21768 changed how a close takes its locks | running |

**The follow-up to #20868** (`d3449dfa56`) ran before the merge of `main`, on top of #20868, as `48e5afac75`, which is the same change: all 139 daemon targets pass, the 112 shards of `daemon` among them. Two broken daemons, one whose listing reads no order and one whose owed pass reads none, are red in the same tests as without the follow-up.

Checks: `dispatch results --issue INFRA-10403`, this pull request's head `291430a90055086e06b489ac32c050eb22023cdc`
