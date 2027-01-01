# The publish order of Dispatch's outbox

`publish_order.qnt` states how the outbox takes one owner's events from their commit to their place in the stream, and what holds when a process stops, pauses or loses an answer on the way.
`publish_order_delivery.qnt` states which send waits for which over several owners and every kind of destination, what a refusal comes to and when an event is marked.
`publish_order_role_service.qnt` states the sends through Envoy's role service, which the outbox uses where `Deps.RoleSender` is set.

`tests/models/manifest.json` registers them as seven entries:

- `publish-order`, `publish-order-small`, `publish-order-release`, `publish-order-handover` and `publish-order-lookup` are instances of the first module.

- `publish-order-delivery` and `publish-order-role-service` are the other two.

## The rules, and where the outbox has them

Two processes take one hold in turn.
Each event goes to its owner's topic and, for some events, to one session's own subject or to the topic of an issue that waits for the owner's.

| Rule | In the model | In the outbox |
| --- | --- | --- |
| A process takes the hold, and then reads the highest event id in a statement of its own. A take can wait for the hold's row while the holder goes on. | `ask`, `runOut`, `readHighest` | `Outbox.tryHold`, `Outbox.readPriorSends` |
| An event that may have been sent before goes alone, never in a batch. It may have been if its id is at or below that highest id, or if this process handed it to NATS and has not recorded it as published. | `alone` in `read`, `sent` | `priorSends`, `chainSend.batchable` |
| A run of other events goes as one fast batch, if it is long enough. | `handOff`, `MIN_BATCH` | `issueRun`, `minLaneBatch` |
| A copy for another key waits until each earlier event of the pass is in the topic. An answer frees the next sends at once. | `handOff`, `hear`, `canSend` | `planChains`, `chainSend.after`, `sendChains` |
| A batch that stops sends its rest again in the same pass, one event at a time. | `stop` | `chain.stopRun` |
| A single send with no answer fails. It holds back what follows it, and its event waits until it is due again. | `noAnswer`, `failed` | `holdRest` in `sendChains`, `Deps.backOffAttempt` |
| Each send first asks the process's own clock for the hold's deadline, which comes before the row runs out. Past it the pass sends nothing more and records nothing. | `handOffs`, `fence`, `fenceBatch`, `counted` | `Hold.Deadline`, `Client.WindowUntil`, `send.fenced`, `batchResult.fenced` |
| A pass reads only under the take that has the hold. | `mayRead` | `readBatchSQL` |
| The record counts what a fast batch's answer covered only while the take has the hold. It counts a single send's answer whoever has it. | `counted`, `record` | `recordBatch`, `outcome.marks` |
| After a record that failed, each event that the pass handed to NATS goes alone. | `recordFails` | `priorSends.note` |
| A process that stops in order hands off nothing more, records what NATS answered, lets the other events go and gives the hold up. | `shutDown` | `stopPass`, `Hold.Release` |
| The wake of an issue that waits is one of its event's own sends. The event is marked only once every send is answered. | `WAKE`, `complete`, `mark` | `taskDependentDestination`, `Deps.settleEvent` |
| A refused copy goes once more with its payload left out. A second refusal is final: it is recorded, and it settles the copy. | `refuse` | `Deps.replaceRefused`, `refused_destinations` |
| An owner's transaction locks the owner before it takes the event's id and its sequence. | `canBegin`, `write` | `Broker.QueueAppend` |

The faults of a run are a rollback, a kill, a hold that runs out under a live holder, a send with no answer, a stopped batch, a failed record and a lost stream leader.
`FAULTS` is how many of them one run has at most, and `STOPS` is how many orderly stops.

## Recipients

- **Recorded at the commit** (`commit`). Every pass takes the same recipients, whatever a lookup finds.

- **Looked up** (`commitUnrecorded`). Each pass looks the recipients up again, and the answer can change between two passes (`changeLookup`).
  This is every event while `DISPATCH_RECIPIENTS_AT_COMMIT` is off, which is the default.

- **A wake** (`changeWakes`). Each pass reads which issues wait, for recorded events too.
  An issue that no longer waits when the marking pass reads gets no wake, and the model does not count that as a loss.

- **Access** (`changeAccess`). Each pass asks whether a session's person may see the owner's project now, for recorded recipients too, and leaves the session's copy out if not (`leaveOutUnseenCopies`).
  The event is then marked without that copy, and the model does not count that as a loss.
  One pass judges all events of an owner alike, so access that comes back keeps the order (`accessThatComesBackKeepsTheOrderTest`).
  Where the question gets no answer, the copy fails as a send with no answer does.

`EARLIER` names the processes of the build that a release replaces.
That build has the same rules for the hold, for batches and for events sent before.
It does not ask for a session's access, and no instance with that build changes the access.
It also looks up the recipients of every event, whatever the commit recorded.
So the setting stays off until no process of that build is left, and the model has the same rule (`RECORDS`).
Nothing in the server enforces it.
With the setting off and the access unchanged the two builds act alike, so `publish-order-release` and `publish-order-handover` differ from `publish-order-small` only in their stops, their recipients and their planted fault.

## Properties

| Property | What it says |
| --- | --- |
| `onlyCommitted` | The stream holds no event that did not commit. |
| `once` | The committed part of the stream holds each copy at most once. |
| `inOrder` | Each destination holds the events in the owner's order. |
| `sessionInOrder` | No other key holds an event before the topic holds each earlier one. A copy kept for a role is kept only once each earlier topic copy is settled. |
| `strictOrder` | Both. |
| `nothingLost` | The stream holds each copy of a marked event that its commit recorded, and each one that the pass that marked it chose. A recorded copy for a session is not owed if that pass found that the session's person may not see the project. |
| `everyEventPublished` | Every committed event is marked in the end. |
| `directOrder` | `inOrder` without the copies that a role's lane kept. |
| `settledWhole` | Each copy owed of a marked event has its answer or was refused for good. A copy that is stored and has no answer is not settled. |
| `refusedIsFinal` | A copy that was refused for good is never delivered. |
| `laneOrder`, `settledStored` | Each role gets an owner's events in order, and the service has each copy that settled. |

Two of them are declared as violations, because the outbox breaks them today:

- `inOrder` of `publish-order-lookup`.
  A process sends the second event's session copy and is killed before its record.
  The next process looks the recipients up again, finds the session for the first event too, and sends that copy after the second's (`aLaterLookupBreaksTheOrderTest`).
  Recipients recorded at the commit keep the order over the same steps (`recordedRecipientsKeepTheOrderTest`).

- `inOrder` of `publish-order-delivery`.
  `handOverKept` lets an event settle when the handover of its kept copy failed and the connection answers a probe.
  A later event's forward then passes the kept copy (`aFailedKeptHandoverLeavesAnOpenOrderFailureTest`).
  The outbox's `doc.go` states this limit, and when it can occur.

A repair of the outbox changes the model and the declaration with it.

## Planted faults

Each patch in `faults/` breaks one rule, and the named property must then fail.
A fault with a scripted run is caught by that run.
The others are caught by the entry's searches.

| Entry | Fault | Property | Scripted run |
| --- | --- | --- | --- |
| `publish-order` | `publish-before-commit` | `onlyCommitted` | |
| `publish-order` | `session-before-topic` | `sessionInOrder` | |
| `publish-order` | `takeover-different-id` | `once` | `takeoverDifferentIDTest` |
| `publish-order` | `batch-and-single-id-forms` | `inOrder` | `batchAndSingleIdFormsTest` |
| `publish-order` | `batch-past-a-gap` | `inOrder` | `batchPastAGapTest` |
| `publish-order` | `send-past-the-hold` | `inOrder` | `sendPastTheHoldTest` |
| `publish-order` | `batch-of-sent-events` | `nothingLost` | `batchOfSentEventsTest` |
| `publish-order` | `highest-id-read-in-the-take` | `nothingLost` | `highestIdReadInTheTakeTest` |
| `publish-order` | `mark-after-the-hold` | `nothingLost` | `markAfterTheHoldTest`, `stopAfterTheHoldTest` |
| `publish-order` | `stop-marks-open-sends` | `nothingLost` | `stopMarksNoOpenSendTest` |
| `publish-order-small` | `deferred-event-never-due`, at `deep` alone | `everyEventPublished` | |
| `publish-order-release` | `recipients-recorded-beside-the-earlier-build` | `nothingLost` | `theEarlierBuildLooksRecipientsUpTest` |
| `publish-order-handover` | `recipients-recorded-beside-the-earlier-build` | `strictOrder` | `aHandoverKeepsTheSessionsOrderTest` |
| `publish-order-lookup` | `wake-left-out-of-the-settle` | `nothingLost` | `anEventSettlesWithItsWakeTest` |
| `publish-order-delivery` | `role-forward-on-a-key-of-its-own` | `directOrder` | `aKnownHolderSharesTheSessionAndIntentKeyTest` |
| `publish-order-delivery` | `sequence-outside-the-lock` | `directOrder` | `oneOwnerHasOneOpenTransactionTest` |
| `publish-order-delivery` | `mark-before-each-answer` | `settledWhole` | `anEventIsMarkedAfterItsLastAnswerTest` |
| `publish-order-delivery` | `mark-before-the-stored-copys-answer` | `settledWhole` | `aStoredCopyIsNotYetAnsweredTest` |
| `publish-order-delivery` | `refusal-not-settled` | `refusedIsFinal` | `aSecondRefusalIsFinalTest` |
| `publish-order-role-service` | `another-id-for-each-try` | `once` | `everyTryHasOneIDTest` |

`batch-and-single-id-forms` is the rule of `storedCopy`: a subject has an old and a new form, and a batch and a single send give a copy the message id of its old form.

## Instances

| Module | Bounds | Use |
| --- | --- | --- |
| `publish_order_ci` | 3 events, all for the session too, 2 faults, 1 stop | Random runs of `publish-order`, at both depths. |
| `publish_order_ci_straight` | The same, straight to the end with no fault | Its witnesses, at both depths. |
| `publish_order_deep` | 2 events, 2 faults, 1 stop | The whole search of `publish-order` at `deep`. |
| `publish_order_small` | 2 events, 1 fault | The whole search of `publish-order-small` at `ci`. |
| `publish_order_small_deep` | 3 events, 1 fault, 1 stop | Its whole search at `deep`. |
| `publish_order_small_stop` | 2 events, 1 fault, 1 stop | `everyEventPublished` at `deep`. |
| `publish_order_release` | 2 events, 1 fault, one process of the earlier build | The whole search of `publish-order-release` at `ci`. |
| `publish_order_release_deep` | The same with 2 faults | Its whole search at `deep`. |
| `publish_order_handover` | 2 events, 1 fault, 1 stop, one process of the earlier build | Random runs of `publish-order-handover` at `ci`, and its whole search at `deep`. |
| `publish_order_handover_straight` | The same, straight to the end with no fault | Its witness at `ci`. |
| `publish_order_lookup` | 2 events, 1 fault, a lookup, a wake and an access that change | Random runs of `publish-order-lookup`. |
| `publish_order_lookup_straight` | The same, straight to the order that a lookup breaks | Its violation. |
| `publish_order_delivery_ci` | 3 events of 2 owners | Random runs of `publish-order-delivery`. |
| `publish_order_role_service` | 2 events of 2 owners, 2 projects' roles | Random runs of `publish-order-role-service`. |
| `publish_order_replay` | 5 events, 4 faults, batches of at least 3 | Traces for the replay. |
| `publish_order_session_replay` | The same, first to a fast batch for the session | Traces for the replay. |
| `publish_order_fault_replay` | 12 faults, ten of them in a fixed order first | Traces for the replay. |
| `publish_order_stop_replay` | 4 faults and 4 stops, three stops and a failed send in a fixed order first | Traces for the replay. |
| `publish_order_deadline_replay` | 4 faults, a batch and a single send that meet the hold's deadline first | Traces for the replay. |

The outbox's shortest batch has three sends.
The searches make a batch of two, so that few events reach it, but for `publish_order_lookup`, which makes none.
Three events for the session are the fewest that can make a fast batch of its copies, since the answer for a topic send frees one copy at a time.

## The replays

The Bazel targets of the outbox's two replays read their traces from archives that build actions make, `publish_order_traces` and `publish_order_delivery_traces`.
A replay fails where an archive is missing, holds another number of traces or belongs to no run of the test.
`models run` starts Quint in the test itself.

**The core.**
`../publish_order_model_test.go` runs the outbox's own take, read, sends and record on a real Postgres, one outbox for each process.
A stand-in for the stream gives each answer that the model gives, and a clock of its own tells each process whether it slept past its hold.
The outbox may read two answers that are in from two destinations in either order, and the order decides whether the session's copies go as a batch, so after each answer that says that a copy is stored the test waits until the pass has read it.
After each step the test compares what the outbox handed off, what the rows say and which events the outbox counts as sent before.
The traces take turns between the two storage modes of the delivery state, `compatibility` and `state-only`, and between recipients recorded at the commit and recipients looked up.
The test names the behaviours that its traces must hold, and fails if one is absent.
Its Bazel target replays four traces at a time, each on a database of its own.

The model does not follow which failed send an event waited for, so after an orderly stop it allows an event that is not due and one that is.
The test first checks the row that the outbox wrote, and then sets the row to the trace's choice so that later steps can follow it.

A failed send waits at least one second on the database's clock.
After each record the test moves that wait an hour ahead, so that only the trace ends it.
It finds the wait by the database's time from before the record, so a slow machine does not change what it finds.

**The delivery paths.**
`../publish_order_delivery_model_test.go` replays fixed paths of `publish_order_delivery_replay.qnt` on the outbox's hold, scan, recipient resolution, role claims, kept lanes and intents.
The stream and the listener's HTTP front are stand-ins.
The paths are another owner's progress, a forward to a role retried after a lost answer, a kept copy and its failed handover, a refusal with its stand-in and a final refusal, a mention retried over HTTP, the wakes, a controller feed, and a session, a role and a mention that share one mailbox.

The outbox records an owner's events in one statement, once the last send of that owner has its answer.
So each path marks an owner's events once that answer is in, in one `mark` step for each event, and the model and the outbox have the same steps.
After each step the test compares which events are published:

- While a copy that the pass chose for an owner has no answer, no event of that owner is published that the path has not marked.

- After the owner's last answer and before the `mark` step, the record can be on its way, so an event may be published or not.

- At the `mark` step and after it, the event is published, at a time on the database's clock that is not before its last answer.

To show that this comparison can fail, the test publishes an event too early in a transaction that it rolls back, and the step must then fail with the event's name.
It does so while a copy of the event is stored and has no answer, and at the `mark` step with a time from before the last answer.
The mention retried over HTTP runs the outbox's own loop: it has the comparison without the time, and not this control.

**The listener's drain.**
`packages/envoy/cmd/listener/publish_order_delivery_model_test.go` replays a kept copy, the role's next holder and the drain of the role's lane on the listener and a real NATS server.
The listener's tests import no package of Dispatch, so the test takes two copies that the outbox's own test recorded (`testdata/dispatch-kept-copies/TestTheOutboxHandsACopyOverPastTheCursorTheListenersDrainWrote.json`) and stores them as the outbox does.
The outbox's own sends to a role are in the replay of the delivery paths.

**Two builds.**
No test here runs the earlier build, whose code is not in this package.
What the model says of it comes from its source.
A test that runs two builds beside one stream can follow the model with this mapping:

| In the model | In such a test |
| --- | --- |
| `p1`, `p2` | The two builds under one hold. Take over in both directions. |
| `commit` | An event whose commit recorded its recipients. While the earlier build runs, no commit does. |
| `commitUnrecorded`, `changeLookup`, `changeWakes` | An event without that record, and a change of its recipients or of the issues that wait, between two passes. |
| `read`, `readHighest` | A pass, and the read of the highest event id after the take. |
| `arrive`, `replicate`, `hear` | A message that reaches the stream, its commit and its answer. |
| `fenceBatch`, and a send that `handOffs` fences | A process that was paused past its hold's deadline. |
| `record`, `recordFails` | The record in the database, and its failure. |
| `kill`, `shutDown`, `lapse`, `ask` | The processes and the hold. |
| `once`, `strictOrder`, `nothingLost` | The messages in the stream, by message id and by recipient. |

## What it assumes

The assumptions on NATS come from the source of the pinned nats-server.

- **Deduplication.** The stream never appends a copy whose message id it holds.
  The real stream forgets an id after its duplicate window of 72 hours.

- **A copy that is not committed yet.** A single publish beside it is refused, and a fast batch counts it as stored.

- **A single publish's answer.** It comes only once the stream has committed the copy.

- **A lost leader.** The stream keeps every message that it committed, and loses all the others.

- **A fast batch.** The stream stores its messages in their order and never past a missing one.
  A new leader goes on with a batch only if the last message that arrived is one that it holds for that batch.

- **The process's clock.** It runs while the process is paused.
  On a machine that was suspended the clock can stand still, and a process then sends past its hold: `send-past-the-hold` shows what that breaks.
  One message can still pass between the check of the deadline and its write to the socket, and the model does not have it.

## What it cannot show

- It has no time.
  An event sent again after the duplicate window, and how soon an event is published, are outside it.

- It has no orderly stop of the holder while another take waits for the hold's row.
  That take would get the hold as if it had asked after the stop.

- The hold, the batches and the stream's faults are in the core alone, which has one owner.
  The delivery paths and the role service have several owners and one process.

- The access of a session's person is in the core alone, and no replay changes it.
  Only scripted runs check the order beside it, since `inOrder` of `publish-order-lookup` is a declared violation.
  `TestARecordedRecipientGetsItsCopyOnlyWhileItsPersonMaySeeTheProject` checks the outbox.

- In the delivery paths each copy has an id of its own.
  A session's copy of a comment can go under the key of a mention of that comment, and is left out if that mention comes to the session (`decideUndecidedCopy`).

- It has no recipient lookup that comes back incomplete, which holds the owner's later events back (`event.incomplete` in `plan_chains.go`).

- It has no edit that waits for a mention that can still reach its session (`decideUndecidedCopy` in `intents_copy.go`).

- It has no send without an answer that is released at once because the connection changed or its probe failed (`releaseUnacknowledged` in `publisher.go`): the models and the replays assume a standing connection.

- It has no recipients that become fixed after the commit: `recordBatch` in `publisher.go` checks `event_recipients_written` for them, and `TestALateRecordLeavesAnEventSettledSinceItsReadOpen` covers that.

- A pass has one record.
  The outbox records several owners in one statement, and some owners before the others have ended (`settleOwners`).
  A session's copy whose answer came too late for the record is named there later, which sends nothing (`lateCopies`).

- It does not have what wakes a pass: a pass can start at any time.

- The role service has no replay.
  Dispatch uses it where `DISPATCH_ROLE_DELIVERY` is `service`, and otherwise sends to roles as the delivery paths do.
  A copy that a role's lane keeps again under a new id after an hour (`KeptAttemptMsgID`) is outside the module.
  So is a try that lands after the outbox gave up its answer.

- The whole searches have two or three events.
  Longer runs are only sampled.

- At `ci` the whole searches have one fault and no orderly stop.
  `deep`, which runs by hand, has both.

## The targets

`tests/models/publish-order-ci-targets.txt` lists the 17 targets that run and typecheck these models and their replays.
`//tests/models:publish_order_ci_selection_test` compares that list with what Bazel's dependency graph reaches from each input, and checks that it notices each declaration that is left out of a BUILD file.
It checks the graph, not which targets a pull request selects.
`.github/scripts/ci-required.py` selects the small tests of each changed package and has no rule for these targets, so a pull request that changes only the outbox does not run that check, and one that changes only `events`, `internal/bus`, `duty` or the delivery state's migrations runs none of these models and replays.
