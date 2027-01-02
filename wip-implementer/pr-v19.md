**Outcome:** Closing an issue, or changing its status, no longer waits while Dispatch ranks the whole project, so its time does not grow with the number of issues in the project. This pull request also carries #22015 (INFRA-7423): a close, a reopen and each other state write wait for their issue in line, without holding a database connection.

**This branch also holds #22605, #22631, #22016, #22438, #23152 and #22574,** which land before this pull request. Their changes are not part of this one and leave this diff once they are on `main`: the answer of an issue's create, its near-copy check, the turn in which the remaining writers wait for an issue or a document, the package `plans` for the work on an issue's plan, the fill of an owner at a server's start, and the verified close by an issue's own architect.

**Why:** INFRA-10403: each close read the order of the whole project twice, with the project locked, so a close took seconds in a large project. On `main` at `3309ecab5ea6`, one close through `PATCH` read 123 rows of `issues` with 20 issues in the order and 2,575 with 600. Through `PUT` of the state it read 194 and 3,717.

**Change:**
- A save that can move a project's order adds a row to `delivery_rank_order_wakes` and raises the project's revision. It no longer reads the order.
- The one server process that has the outbox's publisher hold reads the order after the commit, in a snapshot without the project's lock, and stores the `project.updated` event. Each project has a goroutine of its own, so a slow project does not hold up another.
- Several saves can share one event. An event is stored only if the rows that asked for it still wait, and if its revision is above the last published one. The keys do not decide, because an order can go away and come back.
- The publisher looks at the waiting rows at each commit's notice and every 5 s besides, so a lost notice does not hold an order back. It ends the read of an order after 5 s and tries again after 1 s, so a read that hangs does not silence its project.
- A save that cannot move the order, such as a step from in progress to testing or a new priority, raises no revision and sends no event. The same holds for a list of blockers that the issue already has. A new parent always sends an event, and so does a place on the board that gives the issue another rank, also where the order stays as it was. A project whose order holds none of the issues that the save affects gets none either: its readers would otherwise see that an issue hidden from them changed.
- A close no longer reads every issue of every project. It asked twice which projects a save can affect, with the SQL function `delivery_rank_order_projects`. From its sixth call on a connection, PostgreSQL 18 ran that function with a plan that reads the whole table `issues`. The save now asks with a statement of its own, which reads each affected issue by its key. The statement runs with the rights of the tables' owner (`store.OwnerFindsMovedRankOrders`, which the nine routes that reach it declare), so it also finds a project that the writer cannot see once requests run behind the row policies.
- A write can give an issue the status that it already has. If the issue still has a closing time beside an open status, that write reopens it and the closed issues above it. It now locks the projects whose order this moves, as each other reopening does, in `PATCH` and in the `PUT` of the state. The `PUT` still writes nothing for the person who set that state last. No rule of the database excludes such an issue. I do not know of one.
- **A switch of a project's visibility (#22141)** still tells each project that is linked to it to read its issues and its order again. `delivery_rank_order_wakes` holds three kinds of row since then, and the publisher does all of them. In one turn of a project it first finds the linked projects of a switch, then sends the event of an owed reread, then reads and sends the order. An order that was read before a reread is not sent after it: the daemon would take it, and nothing later would correct it. So an order is stored only if its revision is above the last order's and not below the last reread's.
- With planned blocker delivery on, which it is in no deployment today, an issue is also judged by its blocker's own blockers. A change of those then stages the projects of the issues that wait for the changed one. With it off, nothing more is staged.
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

- **The order follows each close:** every close on this branch got its event, the slowest 1.10 s after the close with 11,160 issues and 0.12 s with 1,336 (1,920 closes in two runs at `b880f37be131`, alone and beside other saves).
- **A read of the order stays below its limit of 5 s:** the publisher's slowest read took 0.62 s with 11,160 issues and 65 ms with 1,336, its `COMMIT` included, in the second of these runs.
- **A dead publisher holds the order back for seconds only:** with two real servers, I killed the one that publishes right after a save, three times. The other took over, and the event came 6.2 s after the save.
- **All tables,** the machine and the run in the pod that failed are on the issue: dispatch://INFRA-10403/comment/7f8fee57-f4af-410d-9e8b-cd8dc84b37a0

**Limits:**
- **A close waits while an issue of the same project with very many copies of one open question is reopened.** Measured at `36f07430b9e8` on an issue with 1,600 documents, as the longest wait of a small close in another tree: with 120 copies 1.43 s (reopen by `PATCH`) and 1.10 s (by `PUT` of the state), with 1,600 copies 15.6 s (by `PATCH`; for `PUT`, whose reopen takes 14.3 s, there is no figure). A close in another project waited 0.2 s at most. The reopen takes the lock of the project's order when it opens, and opens the copies of the question after that. An order of that project comes later too while the reopen holds the lock, since the event of an order is stored under the same lock. It is late and not lost. For `PATCH`, `main` does the same since #21768. On one faster machine, with 1,600 copies, five reopens by `PATCH` took 2.3 s in the middle here and 2.4 s on `main`, and the longest wait of a small close beside them was 3.8 s here and 3.7 s on `main`. For `PUT`, it comes with this pull request (from #22015): on `main`, that route takes the lock after that work. Version 16 of the spec excepts this wait for a time. The last part of INFRA-7423 ends it, with its check `c-reopen-beside-closes`.
- No event comes while NATS cannot be reached, because no process has the publisher hold then. The rows wait, and the next holder publishes them.
- The publisher works on at most four projects at once.
- While a server of the version before this one still runs and has the publisher hold, the rows that a switch of a project's visibility leaves can wait until it stops, because that version may not know them. Until then the projects that are linked to it do not hear that its visibility changed. Nothing is lost: the next holder does those rows. The orders that a save asks for do not wait, because that version publishes them.
- While a server of the version before this one still runs, it can take a project's rows and send nothing, where the order is the one of the last event. The newest event is right then, but it names an older revision. So a daemon that read the order in between, while it was another one, keeps that one until the project's order moves again. This can happen only during a rollout.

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

The other commits are the main change, merges of `main`, and what those merges needed. `main` had split the document service, the outbox's role and the router into more files; `legion-carry` carried this branch across them without a conflict. The last of these moves, #22159, made five files of `issue_patch.go`: this pull request's own lines are the same before and after it, compared one by one. Eleven merges needed files by hand:
- #22574 had rewritten the description of `POST /issues/{key}/close`, below the line where this branch declares `OwnerFindsMovedRankOrders`. The route has that description and both owner's rules. That pull request changes who may close through this route, and lets the close post a comment. The close itself goes through the same save as every other close.
- #22631 had given the two routes that create an issue an owner's rule for the near-copy check, on the line where this branch had added its own. They declare all three: `OwnerFindsMovedRankOrders`, `OwnerWeighsRelatedTerms` and `OwnerReadsNearCopies`.
- #22605 had made `CreateIssue` return its answer or its error. A create still stages the projects whose order it moves, and now returns that step's error. It stores no event of an order.
- #11493 had made the reason of a state write a comment, which `apply` queues with the summary. The block that queued its message is gone, and the write still stages the projects whose order it can move.
- #22024 had added a constant to `issuekit/owner.go`, which #22015 deletes. The constant stands in `issuekit/issue_queries.go` now.
- #22020 had given seven of the routes that reach `OwnerFindsMovedRankOrders` a second owner's rule, `OwnerJudgesChecks`. They declare both.
- #22015 (INFRA-7423) had moved the locks of a state write into its opening, and #22305 had given a save the owner's rights to store the orders that it moves. The state write now locks in its opening each project whose order it can move (`LockRankProjects`), stages those that it moves (`MovedRankOrders`), and starts again if one of them is not locked. A save stores no order any more, so the owner's rule of #22305 is gone. Its test for a project that the writer does not see stays, and now runs the publisher after the save.
- #22141 publishes from the same rows as this pull request. The merge keeps one publisher, `api/issues/rank_order.go`, and gives it the rereads that a switch of visibility owes.
- #22065 had changed the linked-root test on `main`.
- #21896 had made the write of an issue's fields a list of steps. The merge takes that file and puts the changes of this branch into the steps.
- #21768 (INFRA-7423) had moved the locks of such a write into its opening, which waits for its turn without a connection. The opening locks the same projects as on `main`, and `prepareRest` then reads which of them the write can move (`movedRankOrders`). `main` also took the row in `projects` of each project whose order a save can move, because the save stored that order's event. A save stores no such event any more, so it takes the rows that its own events need: those of `ControllerFeed.Closed` and `ControllerFeed.Changed`. The list `ControllerFeed.Projects` is gone.

  **The later read names no project that the opening did not lock.** Its issues are among the opening's: an ancestor that reopens is one of the locked chain, and each neighbour that the board rewrites is one of `rankPlan.Owners`. Between the two reads only a new blocker link could add a project. Such a link starts at an issue that the read already reaches, or ends at one of the write's own issues. Its writer, a change of an issue or a create, first locks the projects of each end that exists already (`LockRankProjects`), and this write holds at least one of them. So the link's writer waits until this write has committed. No issue changes its project.

  If the second read does find a project that the opening did not lock, `PATCH` still takes the write: it stages that project too and writes a warning to the log. This is safe, because the commit raises that project's revision in the same transaction, and the publisher reads the order after it. The `PUT` of the state starts again instead. No test holds either.

## Carried: #22015 (INFRA-7423)

#22015 was approved at `8615c307b219`, and this branch holds that commit. It changes the same functions as this pull request, so the two land as one. Its description has the details: #22015.

**What people get:** Dispatch keeps answering while many state writes of one issue wait for each other. `PUT /api/v2/issues/{key}/state` held a database connection while it waited, so a busy issue could take all of them, and then every other request of the process waited too.

**What changes:**
- A state write waits for its turn in memory, without a connection. The writes of one issue take their turns in the order in which they came.
- It takes its locks when it opens: the deployments that its checks read, the trees of issues, the issues, their documents, and the projects whose order it can move. Before, it took the last two while it already worked.
- A close or a reopen claims all documents of its issues when it opens. Edits that came before it are stored first, and a message on the issue is answered meanwhile.
- A close that finds a document that it cannot read waits while Dispatch clears the document's room, and then closes past it. Before, it could answer `503 DOC_SERVICE_UNAVAILABLE`. Another close that comes in that time can still get that answer.
- A state write that waited is judged by what it finds when its turn comes. It can now succeed where its issue moved to another parent at each try, where it answered `409 PARENT_CONTENDED` before. Where the projects whose order it moves changed at each try, it answers `409 PARENT_CONTENDED` or `503 WRITE_CONFLICT`, where it was always `503` before.

**What this join takes out of #22015:** there, a state write also took the rows of each project that shares a blocker with its issue, because the save stored an event of those projects' orders. A save stores no such event any more, and such an order cannot move, so the write takes the rows of the projects alone whose controllers it tells something.

**The prices,** measured by the tester of INFRA-7423 before this join ([their report](dispatch://INFRA-7423/comment/ecd85cc9-0cf6-4d90-a84c-4447a12b8154)):
- A close that moves the order of its project, which is always its own, holds that project until it ends, the settlement of its documents included. A new issue in that project waits until then.
- Without a pause between the writes, two projects that share blockers stored about half as many state writes: 548 and 538 in 45 s, where it was 916 and 1,015. About twice as many other changes got through, and no write took longer than 2.9 s (7.7 s before). At ten times production's busiest minute there was no difference. I did not measure this again after the join.
- A close right after edits takes longer, since those edits are stored first: with 900 KB of text 1.4 s in the middle, 0.66 s before.

**Evidence:** its tests run here too, in the packages `issuestate`, `closes`, `projects` and `rest` of the table below. At `8615c307b219` its own runs passed (they are in its description), and in its last run in `ci` 475 of 476 tests passed. The other one was `//packages/dispatch:typecheck_app`, which failed on `main` too until #22584.

**Contract:** the published schema names `429 EDIT_QUEUE_FULL` on `PUT /api/v2/issues/{key}/state`. Nobody meets it until a later pull request of INFRA-7423 turns on a limit for requests. No program in this repository calls that route: the Legion daemon and the `dispatch` command change a state by `PATCH`. Both builds take the same lock keys, so the rollout needs no order.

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
- `TestNoWriteMovesTheOrderAtTheSameRevision…` is the inventory of the writes that can move an order: each listed write, and 50 writes drawn from the fixed seed 10403, with planned delivery off and on. Both parts pass at `c210dbf444db`.
- New, each red without the rule that it names: `TestALateOrderIsNotPublishedOnceAnEarlierServerTookItsRows`, `TestAnOrderWhoseNoticeWasLostIsPublishedAtTheNextLook`, `TestAReadOfAnOrderThatNeverReturnsEndsAndIsTriedAgain`, `TestAnOrderReadBeforeARereadIsNotPublishedAfterIt`, `TestAStateWriteStagesOnlyForItsStepsThatMoveAnOrder`, `TestAWriteThatFeedsTwoControllersTakesTheirProjectsInTheOrderOfTheKeys`, `TestAnOrderFollowsAnEventThatNamesNoRevision`, and ten cases of `TestAWriteStagesOnlyAProjectWhoseOrderHoldsAnIssueThatItAffects`.
- `TestAProjectWhoseRereadIsBeingTakenIsOwedAnotherByASwitch` is new beside the tests of #22141, because up to four projects now run at once. Those tests keep what they assert; only the function that starts the publisher has another name.
- `TestAStateWriteLocksTheProjectsOfThoseThatWaitForItsBlocker`, new with #22015, is now `TestAStateWriteOfAnIssueWhoseBlockerHasAnotherWaiterIsTaken`: the order of another project whose issue waits for the same blocker cannot move, so the write does not lock that project.
- `TestAPriorityWriteBesideANewLinkLosesNoRankRevision` adds its links below the blocker of the create, as it does for the change of a priority. Before, a new waiter of that blocker moved its order, and it does not any more. Both cases now look at the order of the project that the link adds.
- Three tests expect another number of order events, because an event now follows each save that changes an input: the ordinary close in `TestTheCommittedOrderPlacesAnEligibleActiveIssueBeforeTheTodoOfItsRank` (3, was 2), the three steps of `TestTheCommittedOrderUsesTheBlockersVerifiedClose` (2, 3 and 4, were 1, 1 and 2), and `TestALinkWriteBesideAStatusWriteOfItsTargetsProjectPublishesTheOrderBothLeave` (1, was 2, since the two saves share one event).
- `TestAWithdrawnAskWhoseBlockLeftWhileClosedIsRestoredAtTheReopen` no longer starts the minute pass by hand after the reopen: that call hid the missing start. `TestAReopenSettlesTheDocumentThatAQuestionLeftBeforeTheClose` is new. Both fail without the repair. The two tests of a reworded question no longer make that call either, since they pass without it.
- A repair of a test that fails on `main` on a busy machine: `TestADispatchEventWhoseIssueKeepsFailingComesBackLaterEachTimeAndSettlesOnceItReconciles` in the daemon's `internal/intake` gave a write to the database 200 ms of real time. It failed so in a run for #20868. With the limit at 1 ms it fails 3 of 3 times with the same message. It now has the time that the test itself has, and passes 10 of 10.
- `TestANewIssueWaitsForItsBlockersProjectWithoutItsOwnProjectsRow` and `TestAnIssueWriteWaitsForAnotherProjectsRowWithoutItsOwn`, both new on `main`, are now `TestAnIssueWriteDoesNotWaitForTheRowOfAnotherProjectWhoseOrderItMoves`. On `main` a create, a close and a change of a blocker store the order's event of each project that they move, so they wait for those projects' rows. The new test has both halves, for a create, a change of priority and blocker, and a close: the save answers while another write still holds such a row, and once that write lets it go, the order's event follows. It also requires the event to the controller of the save's own project.
- `TestScratchDispatchLinkedRootAfterReopenAndUnlink`, which #22065 repaired on `main`, holds more. It says who holds the slot at each step: nobody while the issue is at `todo`, and the issue once it is `in_progress`. It wants exactly one move to `in_progress` in the outbox then, also after a later listing. The case `listing` runs one more listing with its owed pass and wants the issue started there: a readmitted root first owes the return of its members, so the pass that readmits it leaves the start to the next one. Before, the case would have stayed green if that root never started.
- `TestAWriteOfTheStatusThatAnIssueHasReopensItsParentAndMovesTheOrder` is new, for the issue with a closing time and an open status. The order must follow, although the status that the write gives changes nothing. It sends the status by `PATCH`, by the `status-change` route and by the `PUT` of the state, each time as another person than the one who set it.
- `TestAnArchitectsCloseStagesTheOrdersThatItMoves` is new: no test closed an issue through `POST /issues/{key}/close` and looked at the orders that it stages. A refused close stages none, the close stages those of the issue's project and of the project whose issue waits for it, in the transaction of its comment, and the repeated close stages none.
- **Five tests wait for what now comes after the save, or for a clock.** None of them found a fault in the program:
  - `TestTheServedFenceRefusesADeposedDaemonsWrites` takes its picture of all rows only once every order is published. It was red in one run at `7d203419821c`. In eight repeats that printed what had changed, 156 rows had changed in all, and each was the publisher's event of the write before, or that project's row. It also compares the three tables of the orders now, so a refused write that stages an order makes it red. It does so on a build whose fence does that.
  - `waitForEveryEventPublished`, which the tests of the outbox use, first waits for the orders still to come.
  - The boot test of the parent status repair also waits for them before it compares two starts.
  - `TestIssuePolicyKeepsOwnerConnectedPreviousBuildWorking` runs a server of the version before this one, which starts first and has the publisher hold. It stops that server after the switch of visibility, waits until the other one has done the rows, and starts it again.
  - `TestACloseThatWaitsForTheCheckOfItsDocumentHoldsUpNoMessage` compared the end of a pause with a clock read before its wait, so it could hang on a slow machine. It reads the clock in the wait.
- `TestACloseReadsNoOrder` stands in the package `closes`, where `main` has put the tests of a close.
- In the follow-up to #20868, the tests of a late order save the new order only once no roster read can still bring it to the daemon. The stand-in for Dispatch sends the request's key back on a refused status write and keeps that refusal for a repeat, as Dispatch does.

## Cleanups from the review of #17511

They are in `7c4d4a7082`, and none changes what a close does. `1448398dc1` puts back one check of the settlement's timer that the first had taken out.

- `core.WithFenceRefusalSoFar` is gone. It kept a refusal of the fence that came after a close's outcome from changing the answer, and nothing that writes follows that outcome any more.
- Which documents of an issue owe a settlement is stated once, in `docs.DocumentsOwingSettlement`. The repair of an issue's asks had a copy of the rule. Its two queries for a document's newest version share `versions.NewestDocument`. The join in `refs/blocks.go` writes its own, as on `main`, because #22757 splits that file.
- `asks.DocumentsOfOpenRequests` is now `documentsNamedForApproval`, beside its only reader in `docs`.
- The three places that end a document's armed settlement because something newer decides share `supersedeSettlementLocked`.
- `TestACloseReadsACheckThatIsStoredAndNotYetInTheOpenDocument` asks for each route's exact refusal and for `d1 (no, no_result)`. Before, any 409 whose body held `d1` passed.

## Verification

All on the build cluster. This pull request's head is `0a726ed4fda0`. It holds `main` up to `96c9a9aeadf3`, #22605 at `4330ab2c1199`, #22631 at `d3c41ef6baf8`, #22016 at `30123f902fe9`, #22438 at `f6f55e26c459`, #23152 at `b689774f13c6` and #22574 at `1a03dae89544`.

`ci` runs almost only the small tests. So I also ran each larger test that Bazel names for this change, those with the server of an earlier release and those with a browser among them. Since `acc0ebbf140d`, which holds all these pull requests, only tests changed, `refs/blocks.go` went back to the text of `main`, and two lines moved: `OwnerRules` stands above `Handler` in the two routes that create an issue.

| What ran | At | Result |
|---|---|---|
| `ci`: 1,032 tests, 185 of the 226 of `cmd/dispatch` and those of the outbox among them | the head | passes |
| `go vet -tags testhooks` over all of `packages/envoy`, with its tests, and over `cmd/dispatch` with `issuerls_previous` too | the head | passes |
| `//:gazelle_test`, `projectowners_test`, and the test with a server of the release before: `dispatch_issue_rls_previous_test` | the head | passes |
| The tests that the checks `c-fixed` and `c-same` name | the head | passes |
| The other 41 tests of `cmd/dispatch`: the 24 parts of `dispatch_test`, more with a server of an earlier release, and memory bounds | 25 at the head, 16 at `acc0ebbf140d` | passes. The 16 ran again at the head: 14 pass, and the two that compare two builds are red there, see below |
| The 285 web tests of `packages/dispatch` that need a browser | 170 at `0b02192d0e91`, 115 at the head | passes |
| The other larger tests of `packages/envoy`, `packages/pi-legion`, `packages/daemon` and `scripts` that `ci` does not run | `acc0ebbf140d` to the head | passes, but for one part of the daemon's tests at the head, see below |
| The small tests that `ci` at `7d203419821c` had not run, 832 | `33211431a85f` | 817 pass. The 15 others ran again alone, at the head, and pass |
| This head merged with the merge train's group: both Go packages compile and vet, and the tests of `closes`, `delivery`, `projects`, `access`, `rest`, `issues`, `cmd/dispatch` and the contracts | `6c08521d98bd` | both packages compile and vet. 354 of the 358 tests pass. The four others are red in the same way on that group without this pull request, see below |

**Tests that were red first.** Four of the five tests named above could be red because of this change, and I repaired them. Other tests were red in Jobs that ran many at once, and passed alone or with few others, at the same commit or a later one. Nearly all had reached a limit of time: the 60 s that one test may take, or the deadline of the test binary. One, part 85 of the daemon's tests, had used 835,584 bytes of heap where 772,695 are allowed. Some had got a flag for Go tests from my own command. Six of them I also ran alone on `main`, and they pass there too; `docs_norace_joined_text_test`, for example, takes 26.4 s here and 26.5 s there.

**Larger tests that are red at the head.** I found none that fails because of this change:
- `daemon_test_shard_54`: the tests of this part share one limit of time, and it ended while `TestACancelledSlotRestoredAndPassedOnDispatchTellsEachEndTheDaemonRead` cleaned up. Two runs of `main` today are red in the same test in the same way, 53276013565 and 53280302521. It was red in two of three runs at the head and in none of two on `main` at `96c9a9aeadf3`; in the second red run the time ended in two other tests. So I measured the slow test alone, 20 times on each side. All 40 runs pass, and the median is 23.8 s at the head and 24.0 s on `main`.
- `dispatch_twobuild_same_test`: two of five runs at the head pass, and one of three on `main` at `96c9a9aeadf3`. Three reds, one here and two on `main`, are tests that wait for each other until the time ends, which #23031 repairs. In one run here four tests took longer than the 60 s that one test may take. In the last, `TestAKilledHeadsSendsAreFinishedOnceAfterARollback` saw one message two times. I explain that by a race in the test: it lets the stopped server's requests go on before the test's own listener has seen that server end. On `main`, with a listener that does not see it, the test is red three times of three with the same message. With a wait for it, the test passes 20 times of 20 at the head, and without the wait it passed 10 of 10 there and on `main`. The log of the red run holds no times, so that it was this race is not proven.
- `dispatch_twobuild_previous_test`: two of two runs at the head are red on a limit of time, each in another part. Its run on `main` is red on such a limit too, in a third part. At `acc0ebbf140d` it passes.

**The four that are red in the merge with the group**, each red there without this pull request too: `dispatch_role_failure_rollback_test` (#23031 with #22268), `projects_test_shard_1` (#21708), `dispatch_twobuild_same_test` (#22848), and `dispatch_twobuild_previous_test` (#22848 and #22379).

**The closes of the table above, measured once more at the head** by this issue's tester: 960 closes, the slowest took 66 ms.

Four earlier heads have results that are not repeated at this one: `7d203419821c`, before #23152 and #22574; `b3fa116bee7b`, before that, with an older #22631; `b880f37be131`, before #22016 and #22438; and `c210dbf444db`, before #22631.

| What ran | At | Result |
|---|---|---|
| The closes of the table above once more, this branch alone | `b880f37be131` | passes, in two runs of 960 closes: with 11,160 issues the slowest close took 80 ms and 179 ms, with 1,336 it took 40 ms and 61 ms. No event is missing. In the first run the probe counted each read of an order as failed, by a fault of its own; in the second, with that corrected, none of the 807 reads failed |
| The linked-root test of the daemon, with a real Dispatch | `b3fa116bee7b` | passes |
| The whole daemon against this server: the 112 shards of `internal/daemon`, `internal/admit`, `internal/intake`, `internal/workflow`, and the two scripts that compare Dispatch's order with the daemon's | `c210dbf444db` | 104 of the 112 shards pass, and the rest pass whole. Eight tests are red, all of them `main`'s, see below |

**The eight red tests of the daemon** at `c210dbf444db` are faults of the `main` that it held. This pull request changes no program file of `packages/daemon`.
- #22498 broke seven, and #22783, which the head holds now, has repaired them: `TestAHeldMessageWaitsForARoleWhoseIssueCameBackBeforeItsMachineRereadsItsMark`, `TestATaskEndWhoseCloseWasFreedKeepsItFreedAcrossTheWayBackAndTheRollForward`, `TestAnEndQueuedAtTheWayBackArrivesAfterTheRollForwardBesideTheNewEndOfItsRestoredSlot`, `TestAParkedTaskEndWhoseIssueIsGoneComesBackWithoutStoppingTheBootAndRunsAsAnyEndOfAGoneIssue`, `TestConcurrentRestoresAtTheBootsOfDaemonsOfTwoProjectsPutAParkedTaskEndBackOnce`, `TestATaskEndTheWayBackParksIsDeliveredOnceAfterTheRollForwardOverItsDoneRoot` and `TestATaskFinishedNoticeThatWaitsPastItsBoundBeforeItsFirstPublishCountsItsBoundFromThatPublish`.
- `TestACIFailureReachesASuccessorAfterAnAcceptedReplyWasLost` is red since #22153, and #22864 repairs it. On that `main` alone it fails five times of five.

**The new tests on a build without the rules that they name:**

| Build | At | What it leaves out | Result |
|---|---|---|---|
| `6599c5ebd5` | on `c8c4f389e2` | nine rules of the publisher and of a save, among them: an order is stored only if its rows still wait; an order from before a reread is not sent; the look every 5 s; the order in which projects are locked | red in `TestALateOrderIsNotPublishedOnceAnEarlierServerTookItsRows`, `TestAnOrderWhoseNoticeWasLostIsPublishedAtTheNextLook`, `TestAnOrderReadBeforeARereadIsNotPublishedAfterIt`, `TestAProjectWhoseRereadIsBeingTakenIsOwedAnotherByASwitch`, `TestAWriteThatFeedsTwoControllersTakesTheirProjectsInTheOrderOfTheKeys`, `TestTheOrderOfAProjectWaitsForTheProjectsRowWithoutTheProject` and `TestAWriteStagesOnly…` |
| `8cc4911c9d` | on `c8c4f389e2` | a save stages nothing | red in 16 cases of `TestNoWriteMovesTheOrderAtTheSameRevision…` with planned delivery off, and in 17 with it on |
| `3362ff2d33` | on `7cebd54e18` | the limit of 5 s on a read, and what a state write stages | red in `TestAReadOfAnOrderThatNeverReturnsEndsAndIsTriedAgain` and `TestAStateWriteStagesOnlyForItsStepsThatMoveAnOrder` |
| `a7ac2ccbef` | on `7cebd54e18` | a replaced list of blockers counts as a change | red in `TestAWriteStagesOnly…` and the case "a list of blockers replaced" of `TestNoWriteMoves…` |
| `0ff51e717a` | on `df9fc5436d` | an older event that names no revision; what a state write stages | red in `TestAnOrderFollowsAnEventThatNamesNoRevision` and `TestAStateWriteStagesOnlyForItsStepsThatMoveAnOrder` |
| `45551e75a5` | on `c210dbf444` | in the `PUT` of the state, an issue with a closing time counts as reopened also where the write gives it the status that it has | red only in "the PUT of the state" of `TestAWriteOfTheStatusThatAnIssueHasReopensItsParentAndMovesTheOrder`, with `409 PARENT_CONTENDED`. The `PATCH` and the `status-change` route are green there, and all three at `c210dbf444` |
| `26c4d135b7` | on `fc9132ac26` | links are followed to the end, and a change of blockers does not count as a move across the gate | red in `TestAWriteStagesOnly…` |

**The follow-up to #20868** (`d3449dfa56`) ran before the merge of `main`, on top of #20868, as `48e5afac75`, which is the same change: all 139 daemon targets pass, the 112 shards of `daemon` among them. Two broken daemons, one whose listing reads no order and one whose owed pass reads none, are red in the same tests as without the follow-up.

Checks: `dispatch results --issue INFRA-10403`, this pull request's head `0a726ed4fda06ea3021e8c40dec52202873da3a6`

Replaces #22015
