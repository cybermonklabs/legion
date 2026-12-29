# The publish order of Dispatch's outbox

`publish_order.qnt` states how the outbox takes one owner's events from their commit to their place in the stream, and what holds when a process stops, pauses or loses an answer on the way.
`tests/models/manifest.json` registers the core as `publish-order`, `publish-order-small`, `publish-order-release`, `publish-order-handover` and `publish-order-lookup`, and the companion boundaries as `publish-order-delivery` and `publish-order-role-service`.
`publish-order-lookup` declares its known order and destination losses as violations. Its fixed trace loses a live wake after a kill, marks the event without that copy, and delivers the late wake after a later session copy. `publish-order-role-service` uses a fixed stored-then-refused retry to expose its identity and lane-order violations. Lookup and role-service random holds retain their original simulation modules and budgets. Delivery holds use `publish_order_delivery_ci`, which forwards their original initialization, step action and properties with the same budgets.

`tests/models/publish-order-ci-targets.txt` fixes the 17 required model, replay and typecheck targets. `//tests/models:publish_order_ci_selection_test` compares per-input reachability with native reverse-dependency queries and fixed inventories. Its controls omit every dependency edge created by one BUILD declaration and require the exact resulting inventory shortfall. This checks dependency loss in the fixed inventory; it does not exercise pull-request selection by `bazel-diff`.
The full graph must agree with each native input query. Separate checks remove the model filegroup so its broad Go glob cannot hide a driver missing from a test's sources. The library checks require the outbox and listener libraries; `batch.go` also checks one production file's library membership. They do not check every production file's `srcs` membership. The listener's direct outbox dependency and `listener_lib` embed are required separately because its telemetry fixture and helper binaries supply alternate paths.
These queries require the joined listener tree; the model-only checkout does not contain the listener target or driver. The first external run must record elapsed time for all 20 genqueries and the inventory checker. No run has measured their cost.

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

- A process that stops in order, as it does on SIGTERM, hands off nothing more.
  Its record writes what NATS answered and lets the other events of the pass go.
  It gives the hold up, and the next take gets it at once.
  What it handed to NATS before the stop can still land.

- A process of the build before fast batches (`EARLIER`) sends every event alone, reads no highest id, and can read a pass after its hold ran out.

The faults of a run are a rollback, a kill, a hold that runs out, a send with no answer, a stopped batch, a failed record and a lost stream leader.
A kill and a hold that runs out can come in a pass or between two.
`FAULTS` is how many of them one run has at most.
An orderly stop is no fault: `STOPS` is how many of them one run has at most.

## Properties

| Property | What it says |
| --- | --- |
| `onlyCommitted` | The stream holds no event that did not commit. |
| `once` | The committed prefix of the stream holds each `(event, destination)` copy at most once. |
| `inOrder` | Each destination holds each event once within the stream's duplicate window, and in the owner's order, but for the exception below. |
| `sessionInOrder` | A session, which reads the topic and its own subject, hears no event before an earlier one (including live dependency wakes), but for the same exception. |
| `strictOrder` | Both, with no exception. |
| `sharedOrder` | `strictOrder` for the copies that both builds send. |
| `nothingLost` | A marked event is committed at each destination that both builds send it to. |
| `everyDestination` | A marked event is committed at each owed destination: static recorded recipients from commit, and live recipients or dependency wakes from the actual sending-pass read, never retroactively waived. |
| `everyEventPublished` | Every committed event is marked in the end. |

**The exception.** It takes three things together:

- a process that lost the hold and does not know it

- a copy that another process sent, which the first one's fast batch counts as stored before the stream has committed it

- a stream leader that is lost with that copy

The first process then sends a later copy, and the lost one can only come after it.
The stream then holds every event, but the Legion daemon ignores the one that comes late.
So the stream loses nothing, and that reader misses an event.

`residual` holds one pair for each such case: the later copy and the lost one.
The model adds a pair only as the leader takes the later copy while it no longer has the lost one.
The pair ends if the later copy is lost too.
`inOrder` and `sessionInOrder` allow an inversion only if exactly its own pair is there.
So a pair excuses no other copy, no other destination, no second copy and nothing that a kill, an orderly stop or a release does.
One lost copy can make a pair at the topic and another at the session.

`strictOrder` shows that the exception is real and that it is the only one.
With two faults the model must break it.
With one fault, and beside an earlier build that finds the same recipients, it must hold.

**Recipient modes.** `commit` records static recipients at the event's commit, and `staticOwed` owes them from that commit. `commitUnmarked` leaves its recipients to a sending pass: the first read under the live hold freezes the selected set into `settledOwed` before any send can reach the stream. The read and this write share one model transition; `arrive` is a later transition. A kill immediately after that read preserves the fixed set, and later route changes add no recipient. `commitLive` models a genuinely live recipient path, owed from its actual read into `readOwed`. Live dependency wakes (`changeWakes`) are also owed from the actual sending-pass read on either recorded or bare events. A pass keeps its own `recipients` and `chosen` snapshots across route changes. These actions distinguish protocol modes; choosing one for a previous or head executable requires that executable's actual recipient rules.

In `publish_order_handover` (static recipients on the head build beside an earlier live-lookup build) and `publish_order_lookup_test.qnt` (both-live lookup and live dependency wakes), three open counterexamples remain:

- `everyDestination` (fault-free, two-build): the earlier build marks event 1 without the session copy that event 1's commit recorded.

- `strictOrder` (no leader loss, two-build): the earlier build sends event 2's session copy and loses its hold before recording, and the new build sends event 1's session copy after it.

- `bothLiveWithoutALostLeaderTest` (no leader loss, both-live): both passes read unmarked events live, the route adds the session for event 1 between passes, and the stream records `[topic(1), topic(2), session(2), session(1)]` with `residual == Set()`.

`sharedOrder` and `nothingLost` do not satisfy once-and-in-order for destinations that only one pass selects.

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
| `publish_order_release_deep` | 2 events, 2 faults, 1 stop, one process of the earlier build | Its whole search at `deep`. |
| `publish_order_handover` | 2 events, 1 fault, 1 stop, one process of the earlier build, different recipients | Random runs of `publish-order-handover` at `ci`, and its whole search at `deep`. |
| `publish_order_handover_straight` | The same, straight to the end with no fault | What it must reach at `ci`. |
| `publish_order_lookup` | 2 events, 1 fault, three recipient modes and changing live wakes | Random runs and scripted counterexamples of `publish-order-lookup`. |
| `publish_order_delivery` | 3 events across 2 owners, separate global id and owner sequence | Delivery identity, shared holder keys, refusal and handover diagnostics. |
| `publish_order_role_service` | 2 events across 2 owners and 2 project-role destinations | An unintegrated proposed service boundary, with no production-path claim. |
| `publish_order_replay` | 5 events, 4 faults, batches of at least 3 | Traces for the replay. |
| `publish_order_session_replay` | The same, straight to a fast batch for the session and then at random | Traces for the replay. |
| `publish_order_fault_replay` | 12 faults, through ten of them in a fixed order and then at random | Traces for the replay. |
| `publish_order_stop_replay` | 4 faults and 4 stops, through three stops and a failed send in a fixed order, then at random | Traces for the replay. |

Every other instance makes a batch of two events, so that few events reach it.
In the release's instances no batch is possible, which is the new build with its batches off.

Three events for the session are the fewest that can make a fast batch of its copies, since the answer for a topic send frees one copy at a time.
`sessionBatch` checks that `publish_order_ci_straight` reaches one, and `publish_order_session_test.qnt` makes one step by step.

The faults that random runs seldom reach have scripted runs in the `_test.qnt` files.
Two of them widen the exception itself: `excuse-without-a-loss` excuses a copy that the leader still has, and `excuse-any-copy` lets one pair excuse everything.

`stream` stores message ids: each id carries an event, a destination, one bit for the subject's id form (`old`) and a `retry` counter (`0` in the baseline).
`log` projects the copies from that stream.
The stream deduplicates by message id, and `once` detects a second stored copy whenever its message id differs.
A flight keeps the id parameters chosen at handoff, including while it is late.
The baseline uses `old: true, retry: 0` for every send, alone or in a batch, from either process.
This represents stable identity; it does not model the process registry or the choice to enable a new wire form.

| Planted fault | Detector |
| --- | --- |
| `takeover-different-id` | `takeoverDifferentIDTest` stores a head's batch copy, kills that head before its record and retries it alone from the other head. Sending the take-over copy under a different message id (`retry: p.take`) appends the same copy twice and breaks `once`. |
| `batch-and-single-id-forms` | `batchAndSingleIdFormsTest` stops a batch after its first copy is stored and retries that copy alone. Different ids for those sends break `inOrder`. |
| `deferred-event-never-due` | The deep TLC check of `everyEventPublished`, in `publish_order_small_stop`, must find an execution where committed event 1 remains deferred and unmarked. The fault keeps that event out of `comeDue`; it changes neither the fairness assumptions nor the property. |

`deferredEventBecomesDueTest` first asserts `rows.committed.contains(1) and rows.later.contains(1) and not(rows.marked.contains(1)) and not(published)`.
It then makes that event due and publishes every committed event.
This checks that the deferred state is reachable and that the baseline can leave it.
The `published` witness retains its meaning: every transaction ended, and every committed event is marked.

## The replay

`../publish_order_model_test.go` runs the outbox's own take, read, sends and record on a real Postgres, one outbox for each process.
A stand-in for the stream gives each answer that the model gives.
After each step it compares what the outbox handed off, what the rows say and which events the outbox counts as sent before.

For an orderly stop it ends the pass's context, lets the outbox write its record and releases the hold.
The other process must then take the hold with no wait.
A send that failed before the stop must leave a stored `next_attempt_at` between one second after the failure and five minutes after the record, with an attempt and a failure recorded.
A send cut off by the stop must leave `next_attempt_at` null, so it is due at once.
The replay reads and asserts these values before any timing override.
The model does not track which failed send an event waited behind, so it permits either timing for events with no copy left to send or hear of that have not reached every destination.
After the assertions, the replay writes that abstract choice into such rows so later steps can follow the trace.
That write supplies the timing for later replay steps; it proves no product behaviour.
The required stop trace fails if either behaviour is absent.
Its two stored-row checks also fail directly if the product releases the failed event or backs off the cut-off event.
The replay does not prove NATS's storage rules or the earlier binary's behaviour.
It does not check two actual builds against a real stream.

The test names the behaviours that its traces must hold, and the last three modules of the table reach each of them on a fixed path.

It has no process of the earlier build, whose code is not in this package.
What the model says of that build comes from its source alone.
Two-build replay belongs to the external harness in `packages/envoy/cmd/dispatch`, which identifies both executable commits and their actual recipient modes. Its trace mapping is below.

### Delivery replay

`../publish_order_delivery_model_test.go` consumes fixed modules in `publish_order_delivery_replay.qnt` through `modelreplay`. It runs the real outbox hold, `scanBatch`, recipient resolution, `sendChains`, `RoleClaims`, `Sessions`, `KeptLanes` and `Deps.Intents`. Its stream and HTTP listener are stand-ins. The issue-topic projection checks both legacy and project forms before it counts one abstract topic copy. Other adapters commit real project, document and record events, controller feeds, and marked and unmarked events whose live dependency link is added after commit. Each real envelope keeps its global id, owner sequence, owner and stored message id; record events retain their actual zero owner sequence. The HTTP front drops a response after the listener has accepted a send, and the retry must use one idempotency key.

The fixed modules cover another owner's progress, a legacy forward retried after a lost answer, a keep whose handover fails, one refusal followed by a stored stand-in, a terminal second refusal, and an HTTP duplicate retry. The refusal control offers storage past an unsettled refused predecessor and requires the judge to refuse it. Delivery `once` holds by construction in random runs because every retry reuses its storage id. Only the scripted different-id control stores the same copy twice and fails `once`; this entry has no planted fault for that property.

Known role holders, direct session copies and HTTP intents share one ordered holder key. Their identities still name their distinct copies. A keep uses the role-topic key until a holder is known. `directOrder` checks direct sends and `sessionInOrder` checks their topic precedence. The manifest declares `inOrder` as a simulated violation and runs `publish_order_delivery_kept_replay` through its drain at action 18. Finding that expected counterexample leaves the kept-handover repair obligation open.

The outbox adapter stops its kept-handover replay before a drain. The separate `TestPublishOrderDeliveryModelReplaysRealListenerKeptDrain` in `cmd/listener` owns the literal `real listener kept drain` assertion through `publish_order_delivery_drain_replay` and its small Bazel target. The manifest requires both replay drivers. No run of the outbox target alone qualifies the complete destination-path requirement. The native wake adapters write a selected plan, grant attempts and joined pull-request heads through their real stores. The mixed-mailbox adapter detects early direct or HTTP handoffs while a legacy role forward remains unanswered and checks their distinct keys. Its driver writes the role and session copies to a stand-in mailbox in model order, so that mailbox order is not independent evidence. The actual HTTP request and answer boundary and shared NATS storage order remain unqualified; they need real executables calling a real listener, HTTP control and the listener's NATS proxy with independent storage observations. Previous/head transitions and concrete settling repairs also remain unqualified. These adapters are unexecuted.

### Two-build trace contract

| Model value or action | External replay obligation |
| --- | --- |
| Process `p1`, `p2` | Map to identified previous and head executables under one real publisher hold; run both takeover directions and head-to-head takeover. |
| `commit` | Commit the event and its recorded recipient rows together, owing that recorded set at commit. |
| `commitUnmarked` | Write no recipient mark; choose and freeze the set under the hold before that batch sends anything, with no later additions. |
| `commitLive` or a live wake | Use only for a path that the executable genuinely reads live; add obligations at that read and retain them. |
| `read`, `readHighest` | Observe the sending pass and the distinct sent-before read after taking the hold; retain its recipient snapshot. |
| `arrive`, `replicate`, `hear` | Drive the stream proxy and acknowledgement separately, retaining actual message ids and both issue-topic forms. |
| `record`, `recordFails` | Observe the real database record or its failure; do not replace it with inferred delivery. |
| `kill`, `shutDown`, `lapse`, `ask` | Control the actual processes and hold, checking stopped sends, due rows and takeover. |
| `stream`, `once`, `sessionInOrder`, `strictOrder`, `everyDestination` | Compare stored messages and actual recipients, preserving the exact settled combined-fault boundary; report every other counterexample as unmet. |

## What it assumes of NATS

The assumptions come from the source of the pinned nats-server.
Neither the model nor the replay runs one.

- **Deduplication.** The stream never appends a copy whose message id it holds, however late that copy comes.
  The real stream forgets an id after its duplicate window of 72 hours, and keeps a message no longer than that.
  "Once" rests on this assumption: the model takes it and does not prove it.

- **One message id for each copy.** An event keeps its stored id at one destination in every send, alone or in a batch, from either process.
  The model represents that identity and the two faults above change it.
  The replay checks the bus's stored id for each envelope it sees, and requires a copy sent both in a batch and alone.
  Its session uses the legacy subject, whose forms coincide.
  It does not exercise a subject whose single publish supplies an explicit old-form id while a batch derives an id from a different subject form.

- **A copy that is not committed yet.** A single publish beside it is refused.
  A fast batch counts it as stored.

- **A single publish's answer.** It comes only once the stream has committed the copy.

- **A lost leader.** The stream keeps every message that it committed, and loses all the others.

- **A fast batch.** The stream stores its messages in their order and never past a missing one.
  A new leader goes on with a batch only if the last message that arrived is one that it holds for that batch.

## What it cannot show

- The core `publish_order.qnt` models one owner and topic/session destinations to preserve its bounded exhaustive proofs.
  Companion module `publish_order_delivery.qnt` and its scripted tests and generated replay are registered, with the real listener-drain and complete destination coverage limits above.
  Companion module `publish_order_role_service.qnt` states only the proposed NATS role-service boundary: project-role addresses, retry ids and a payload-free retry. It remains explicitly unintegrated because this outbox has no role-service sender. Storage can precede a refusal, and retrying under another id exposes violations of `once` and `laneOrder`; the manifest declares both violations. Its scripted tests retain the same-id control and the two different-id failures.

- It has no time.
  An event sent again after the duplicate window, a reader that comes back after the stream dropped a message, and how soon an event is published are outside it.

- It has no orderly stop of the holder while another take waits for the hold's row.
  That take would get the hold as if it had asked after the stop.

- It shows nothing for a new build that sends fast batches while a process of the earlier build can still send.
  There the new build can mark an event that the stream then loses: the fault `batches-beside-the-earlier-build` is that case.

- The whole searches have two or three events.
  Longer runs are only sampled.

- At `ci` the whole searches have one fault and no orderly stop.
  There the stop has scripted runs, random runs and the replay, and `deep`, which runs by hand, searches it whole.
