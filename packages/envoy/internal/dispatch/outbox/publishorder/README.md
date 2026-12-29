# The publish order of Dispatch's outbox

`publish_order.qnt` states how the outbox takes one owner's events from their commit to their place in the stream, and what holds when a process stops, pauses or loses an answer on the way.
`tests/models/manifest.json` registers it three times: `publish-order`, `publish-order-small` and `publish-order-release`.

## What it states

Two processes take one hold in turn, and each event goes to the owner's topic and, for some events, to a second destination: one session's own subject.

- A process takes the hold, then reads the highest event id in a statement of its own, then reads its passes.
  A take can wait for the hold's row while the holder goes on.

- A pass hands off each destination's events in order.
  A run of events that nobody can have sent before goes as one fast batch, and every other event goes alone.
  An event may have been sent before if its id is at or below the highest id read after the take, or if this process handed it to NATS and has not seen it marked.

- A copy for the session waits until every earlier event of the pass is in the topic.
  The pass takes one answer at a time and sends at once what that answer frees.

- A batch that stops sends its rest again in the same pass, one event at a time.
  A send with no answer holds back what follows it, and its event waits until it is due again.

- The record marks what a fast batch's answer covered only while the take still has the hold.

- A process of the build before fast batches (`EARLIER`) sends every event alone, reads no highest id, and can read a pass after its hold ran out.

The faults of a run are a rollback, a kill, a hold that runs out, a send with no answer, a stopped batch, a failed record and a lost stream leader.
A kill and a hold that runs out can come in a pass or between two.
`FAULTS` is how many of them one run has at most.

## Properties

| Property | What it says |
| --- | --- |
| `onlyCommitted` | The stream holds no event that did not commit. |
| `inOrder` | Each destination holds each event once and in the owner's order, but for the exception below. |
| `sessionInOrder` | A session, which reads the topic and its own subject, hears no event before an earlier one, but for the same exception. |
| `strictOrder` | Both, with no exception. |
| `nothingLost` | A marked event is committed at each of its destinations. |
| `everyEventPublished` | Every committed event is marked in the end. |

**The exception.** It takes three things together:

- a process that lost the hold and does not know it

- a copy that another process sent, which the first one's fast batch counts as stored before the stream has committed it

- a stream leader that is lost with that copy

The first process then sends a later copy, and the lost one can only come after it.
No event is lost.

`residual` holds one pair for each such case: the later copy and the lost one.
The model adds a pair only as the leader takes the later copy while it no longer has the lost one.
The pair ends if the later copy is lost too.
`inOrder` and `sessionInOrder` allow an inversion only if exactly its own pair is there.
So a pair excuses no other copy, no other destination, no second copy and nothing that a kill or a release does.
One lost copy can make a pair at the topic and another at the session.

`strictOrder` shows that the exception is real and that it is the only one.
With two faults the model must break it.
With one fault, and beside the earlier build, it must hold.

## Instances

| Module | Bounds | Use |
| --- | --- | --- |
| `publish_order_ci` | 3 events, all for the session too, 2 faults | Random runs of `publish-order`, at both depths. |
| `publish_order_deep` | 2 events, 2 faults | The whole search of `publish-order` at `deep`. |
| `publish_order_small` | 2 events, 1 fault | The whole search of `publish-order-small` at `ci`, and `everyEventPublished` at `deep`. |
| `publish_order_small_deep` | 3 events, 1 fault | Its whole search at `deep`. |
| `publish_order_release` | 2 events, 1 fault, one process of the earlier build | The whole search of `publish-order-release` at `ci`. |
| `publish_order_release_deep` | 2 events, 2 faults, one process of the earlier build | Its whole search at `deep`. |
| `publish_order_replay` | 5 events, 4 faults, batches of at least 3 | Traces for the replay. |
| `publish_order_session_replay` | The same, straight to a fast batch for the session and then at random | Traces for the replay. |

Every other instance makes a batch of two events, so that few events reach it.
In the release's instances no batch is possible, which is the new build with its batches off.

Three events for the session are the fewest that can make a fast batch of its copies, since the answer for a topic send frees one copy at a time.
`sessionBatch` checks that the random runs reach one, and `publish_order_session_test.qnt` makes one step by step.

The faults that random runs seldom reach have scripted runs in the `_test.qnt` files.
Two of them widen the exception itself: `excuse-without-a-loss` excuses a copy that the leader still has, and `excuse-any-copy` lets one pair excuse everything.

## The replay

`../publish_order_model_test.go` runs the outbox's own take, read, sends and record on a real Postgres, one outbox for each process.
A stand-in for the stream gives each answer that the model gives.
After each step it compares what the outbox handed off, what the rows say and which events the outbox counts as sent before.
It has no process of the earlier build, whose code is not in this package.

## What it assumes of NATS

The assumptions come from the source of the pinned nats-server.
Neither the model nor the replay runs one.

- **Deduplication.** The stream never appends a copy whose message id it holds, however late that copy comes.
  The real stream forgets an id after its duplicate window.
  "Once" rests on this assumption: the model takes it and does not prove it.

- **One message id for each copy.** An event has the same id at one destination in every send, alone or in a batch, from either process.
  The replay checks that for the outbox.

- **A copy that is not committed yet.** A single publish beside it is refused.
  A fast batch counts it as stored.

- **A single publish's answer.** It comes only once the stream has committed the copy.

- **A lost leader.** The stream keeps every message that it committed, and loses all the others.

- **A fast batch.** The stream stores its messages in their order and never past a missing one.
  A new leader goes on with a batch only if the last message that arrived is one that it holds for that batch.

## What it cannot show

- It has one owner.
  It leaves out role forwards, delivery intents, refused messages and their stand-ins, and an event whose recipients could not be read.

- The destinations of its events never change.
  That is so for an event whose write recorded its recipients.
  A pass looks the others up again, so a new route or follower can change them between two passes.
  The earlier build looks up every event's, so the two builds can send one event to different destinations.

- It has no time.
  An event sent again after the duplicate window, and how soon an event is published, are outside it.

- It shows nothing for a new build that sends fast batches while a process of the earlier build can still send.
  There the new build can mark an event that the stream then loses: the fault `batches-beside-the-earlier-build` is that case.

- The whole searches have two or three events.
  Longer runs are only sampled.
