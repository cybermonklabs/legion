# Outbox throughput readings

Readings taken 2026-10-26/27 on a shared development machine under load from other test runs.
Treat the numbers as order-of-magnitude figures.

## Method

`TestTheOutboxHoldsManySendsOutstandingUnderRemoteLatency` (`throughput_test.go`):

- The test uses real Postgres and JetStream. The outbox sends through a TCP proxy.
- Each chunk waits for half of the configured 50 ms or 150 ms round trip on the proxy's fake
  clock. The test moves that clock to the next pending proxy deadline.
- The backlog spans 20 issues and fills one batch with another round of events left to drain.
  The historical runs below used two full batches (200 events).
- In the messages load, each event routes to `role:reviewer`. The stream acknowledges each
  forward to its self-subscribed holder. Half the events reply to a session's message, which
  takes an author lookup and sends a third copy. Before #2395, the role routes were core
  publishes to `notifications.role.reviewer`, confirmed by a flush.
- The busy-pool case holds all eight connections of a shared pool through the drain. The outbox
  uses the separate pool derived from it. The historical runs below used concurrent queries
  with `pg_sleep` to fill the shared pool instead.
- The single-issue burst: 100 events on one issue, every one of them bound for the same three
  destinations.
- The test logs the drain time and rate on the proxy clock, not the wall clock. Do not compare
  these numbers with the historical wall-time measurements below.
- A wrapper around each publish window counts unanswered sends (`outstandingSends`). The backlog
  cases hold answers until 20 sends are outstanding. A drain that waits for its answers before it
  issues enough sends cannot open this gate. The single-issue burst has no gate.

## Historical wall-time results

| Design | 50 ms idle | 50 ms busy | 150 ms idle | 150 ms busy | 50 ms burst | 150 ms burst |
|---|---|---|---|---|---|---|
| Old (`origin/main` at 1357b95c2, one synchronous publish and one write per destination) | 2.7 ev/s (5.3 run alone) | 3.0 ev/s | 1.7 ev/s | 1.9 ev/s | | |
| One window per batch, every send before any answer, one outcome write, outbox pool of its own | 1,100-1,340 ev/s | 1,100-1,230 ev/s | 540-570 ev/s | 480-540 ev/s | | |
| The same one-window design, the #2395 harness commit `bed0fdc4` (`main` at `c3d09eec` plus the burst cases), 2 cores, 2026-10-27 | 749.1 ev/s | 219.0 ev/s | 443.7 ev/s | 357.9 ev/s | 725.9 ev/s (100 in 138 ms) | 251.4 ev/s (100 in 398 ms) |
| Chains: each issue's sends to each destination one at a time, issues and destinations side by side (#2395, two runs on 2026-10-27) | 321-323 ev/s | 169-277 ev/s | 122-124 ev/s | 113-117 ev/s | 18.6 ev/s | 6.5 ev/s |
| Chains, role routes forwarded to the holder with a receipt (#2395, two runs on 2026-10-27) | 196-199 ev/s | 171-188 ev/s | 73-74 ev/s | 71-72 ev/s | 17.3-17.6 ev/s | 6.2 ev/s |
| The same, the #2395 head `891e854b`, same machine as the harness-commit row | 175.5 ev/s | 183.9 ev/s | 71.3 ev/s | 70.5 ev/s | 16.7 ev/s (100 in 5.99 s) | 6.2 ev/s (100 in 16.2 s) |

The results above predate the fake clock and the answer gate. The test checks the backlog's peak
count, and checks the order and destination counts in every case. It asserts no rate.
Chains cost one round trip per event per destination of one issue: a batch of the backlog holds
five events of each issue, so it takes five round trips, and a burst on one issue takes one round
trip per event. That lets each destination take an issue's events in order whatever fails
(`planChains`). With role routes forwarded to the holder and answered by its receipt, the
backlog cases took about 1.6 times as long as with role routes published to the role's topic,
and the burst cases about as long.

## Two real processes at the production step and ten times it

The historical `TestTheOutboxLoadSteps` benchmark used real `envoy-dispatch` processes on one
Postgres and one NATS (no added latency). It wrote comments on 40 issues through the processes'
HTTP API (alternating between them with two processes). One issue routed to a role whose holder
acknowledged every forward. The receiving session counted each event once at its first
arrival. The publish rate is distinct events received per second while writing; the latency runs
from the event's commit (`IssuedAt`) to that arrival. The burst writes 100 comments on one issue
through one process. Same file, same 2-core machine, 2026-10-27: "before" at the harness commit
`bed0fdc4` (`main` at `c3d09eec` plus this test), "after" at `891e854b`.

| Run | Processes | Before: published/s | Before: p50 / p99 ms | After: published/s | After: p50 / p99 ms |
|---|---|---|---|---|---|
| 4 events/s for 60 s | 1 | 4.00 | 9.2 / 19.7 | 4.00 | 9.2 / 19.9 |
| 40 events/s for 60 s | 1 | 40.00 | 8.9 / 1,063.3 | 39.99 | 8.4 / 530.4 |
| 4 events/s for 60 s | 2 | 4.00 | 10.8 / 19.7 | 4.00 | 9.8 / 34.7 |
| 40 events/s for 60 s | 2 | 39.99 | 12.4 / 1,271.3 | 39.99 | 10.6 / 1,054.4 |
| Burst of 100 on one issue, drain | 1 | 981 ms (p50 9.7, p99 70.4) | | 863 ms (p50 16.7, p99 29.8) | |
| Burst of 100 on one issue, drain | 2 | 728 ms (p50 10.1, p99 17.4) | | 1,462 ms (p50 17.7, p99 48.7) | |

The tester ran the same harness at `63e05008` (the head after two merges of `main`) on the same
kind of 2-core pod: 4 events/s p50 / p99 8.8 / 40.8 ms (one process) and 9.3 / 35.9 ms (two);
40 events/s 39.99 published/s with p99 1,153.8 ms (one) and 1,106.0 ms (two); the burst drained in
1,729 ms (one) and 732 ms (two). So the 40 events/s p99 moves between about 0.5 and 1.3 s from run
to run on this machine, before and after, and these runs show no change in latency either way;
the 530.4 ms reading above is one run, not an improvement.

Every step delivered every written event, the role holder's included, before and after, in every
run. The burst's drain time includes about one second of writing one comment after another. With
NATS on the same host a chain's round trip is about a millisecond, so ordering per destination
costs the steady steps nothing measurable; the remote-latency rows above are where it costs.

## Comment replies to the claimant and the thread (2026-10-27, sjawhar/legion#2366)

This change, as measured, sent a person's comment on an issue with no route to the session that
claimed the issue. When no session claimed the issue, it sends the comment to every session that
wrote the issue's primary document. It also sends a reply to every session in its thread and to
every session that wrote the thread's document. For the whole batch, it reads the threads'
sessions in one query (`loadCommentRecipients`) and the primary documents' sessions in one query
(`loadPrimaryDocumentAuthors`).

Since the merge with #2225, the claimant's copy comes from main's claimant route (the claim read
in the scan), on a routed issue too; no load here has a claimed routed issue, so each load's stream
count is unchanged and the runs below were not repeated.

On #2395's chains, the two queries are two of the batch's lookup statements (`loadLookups`), the
claimant route is `addClaimantRoute` and the primary document's sessions
`addPrimaryDocumentAuthors`. The three loads run in
`TestTheOutboxHoldsManySendsOutstandingUnderRemoteLatency` beside the burst, which runs on the
`messages` load alone, and their stream counts there include each role forward, which the stream
captures on the holder's agent subject. The rows below were measured before #2395 and were not
repeated on its chains.

Method of these historical runs: each of the three loads has 200 events across 20 issues,
so each batch of 100 has every kind of event in its load.

- `messages` (`seedThroughputBacklog`): the load of the Method section above.
- `comment replies` (`seedCommentReplyBacklog`): half are a person's replies in a comment thread,
  on 10 claimed issues with no route. Each thread is on a passage of the issue's document and
  holds the person's root comment and a reply from the session that wrote the document. The
  other half are messages on 10 issues routed to `role:reviewer`, as in the `messages` load.
- `unclaimed comments` (`seedUnclaimedCommentBacklog`): all are a person's comments on 20 issues
  with no route and no claim. A session wrote the primary document of each issue. Half are
  comments on the issue's conversation. The other half are replies in a thread on a passage of
  the primary document, which holds the person's root comment and a reply from a second session.
  Every batch runs `loadPrimaryDocumentAuthors` and `loadCommentRecipients`.

The trees and the runs:

- Main before #2225: `origin/main` at 1b8d5c13e, whose outbox package was the same as at this
  branch's merge base then (c3d09eec9); its `internal/bus` package had changes that head did not
  have. Head: c2a223fcb, before the merge with #2225. Main ran head's `throughput_test.go` in an
  exported copy of its tree. The rows marked "main" are that tree, not main as it is now.
- Postgres 17, 2 CPUs. Three runs of each tree, main and head in turn, back to back. Each run
  ran all three loads.
- Each cell is the range of the three runs, in events per second.

| Load | Tree | 50 ms idle | 50 ms busy | 150 ms idle | 150 ms busy | Destinations per event |
|---|---|---|---|---|---|---|
| `messages` | main | 445-693 | 550-610 | 420-437 | 366-386 | 2.5 |
| `messages` | head | 492-764 | 363-693 | 211-436 | 288-345 | 2.5 |
| `comment replies` | main | 391-572 | 337-394 | 324-379 | 315-332 | 1.75 (reply 1, message 2.5) |
| `comment replies` | head | 707-793 | 615-656 | 357-434 | 354-381 | 2.75 (reply 3, message 2.5) |
| `unclaimed comments` | main | 620-630 | 302-559 | 381-391 | 291-363 | 1 (comment 1, reply 1) |
| `unclaimed comments` | head | 676-856 | 604-682 | 438-447 | 305-383 | 2.5 (comment 2, reply 3) |

On main before #2225, a person's comment on an issue with no route reached only its issue topic.
It did not reach the claimant, the primary document's writer or the thread's sessions, so that
tree failed the test's count of stream messages: 250 of 450 for `comment replies` and 200 of 500
for `unclaimed comments`. It passed the 25 ev/s requirement in every case. Main now has #2225's
claimant route, so in the `comment replies` load today's main reaches the claimant too; the
claimant copy is main's, and what this change adds is the thread's sessions and the documents'
writers.

The `messages` load at 150 ms was lower on head in these three runs. Five more runs of that case
alone, main and head in turn, read 395-431 (idle) and 286-387 (busy) ev/s on main and 306-430
(idle) and 297-371 (busy) on head, so the difference is in the spread of the runs.

Judgement: against main before #2225, the change cost no measurable throughput: both comment loads
were as fast or faster on head, although each comment reached two or three destinations in place
of one, and the `messages` load was the same within the spread of the runs. Not re-measured
against main with #2225.

## The lane window: a lane's topic publishes as one fast batch

The send rule. A lane's chain to the owner's topic family sends its run of plain publishes from its
next send as one JetStream fast batch (`laneRun`, `sendChains`): each send of the run goes to the
topic family, is no forward, intent relay or copy decided at send time, and has no earlier topic
send left to wait for. The run is cut at `Deps.LaneWindow` (`DISPATCH_OUTBOX_LANE_WINDOW`, 200 by
default, one batch of the outbox's 100 events with two topic subjects each) and before the first
send that is none of those. A run of fewer than 3 sends goes one at a time, since a fast batch costs
two round trips, its first message's answer and its commit's. Before the batch goes, the bus is
asked once for the run's refusals: an envelope past the max payload goes in its place as its
stand-in, counted and logged as a refusal, and any other refusal ends the run before that send,
which then goes alone. A lane has one batch in flight: its next run goes only once every send of the
run before it is answered, a stopped batch's rest included. A window of 1 is the base's send, one
publish at a time.

The outcome rule. The sends the batch's answers cover settle as reached, in the chain's order. Of
the rest: a stop (`bus.ErrBatchStopped`) sends them again at once, one at a time, in the same pass,
and counts no failure and no attempt; a denial settles the first as denied and holds the rest behind
it; a lost connection, a passed deadline or the pass's end settles them lost, and the event is
released; no answer (`bus.ErrNotAcknowledged`) settles the first as an unanswered send, backed off
with its attempt counted, and holds the rest behind it, and the next attempt's batch is skipped by the
stream for each message whose id it holds. A pass that ends waits for each batch it sent, so no
batch of a lane outlives it. `envoy_dispatch_outbox_windows_total{outcome}` counts each run handed
to a batch: `batch`, `stopped` and `one_at_a_time`.

### Readings, 2026-12-23

This Legion issue pod: gVisor (`linux 4.19.0-gvisor`), 2 CPUs, AMD EPYC 7B13, nothing else
building or testing. Each figure is one run.

`TestACommitOfManyEventsInOneLaneReachesTheBusWithinASecond` (`lane_window_test.go`, in `ALONE`):
real Postgres and JetStream, the stream set to allow fast batches, the outbox's client through a TCP
proxy that adds a 10 ms round trip on the wall clock. One transaction commits N events of one issue,
each bound for the issue's two subjects alone, so N events are 2N sends of one lane. T(N) runs from
the commit's return to the arrival of the last answer covering the last event. Each pass records its
rows' message id forms in one transaction before its first send (`recordChainForms`), so that write
is inside T(N).

| Tree | T(1) | T(50) | T(200) | T(200) − T(50) | Batches |
|---|---|---|---|---|---|
| Before the lane window (`3c2f8889` with the test) | 34.7 ms | 1,197.8 ms | 4,783.1 ms | 3,585.3 ms | none |
| The lane window, window 200 | 39.9 ms | 60.4 ms | 138.7 ms | 78.3 ms | 50: one of 100 sends; 200: two of 200, each covered |
| The lane window, window 1 | 34.9 ms | 1,188.0 ms | 4,770.9 ms | 3,582.9 ms | none |

The test asserts T(200) at most 1 s and T(200) − T(50) under 750 ms, half of 150 round trips; with a
window of 1 it fails both, as the tree before the change does: 400 sends cost a round trip each.

Stopped windows sent again one at a time, from the `lost` case of
`TestALaneWindowKeepsItsOrderThroughAFailedSend` (the 5th of 20 events lost on the way, its batch
stopped at the gap) and `TestAStoppedLaneRunReplaysItsSuffixBeforeTheNextRunBatches` (the same in
runs of 20 sends):

| Run | Sends in the stopped batch | Sent | Covered | Sent again one at a time | Later batches |
|---|---|---|---|---|---|
| Window 200 | 40 | 40 | 8 | 32 | 0 |
| Window 20 | 20 | 20 | 8 | 12 | 1, covered |

The c-burst run stopped no window (`stopped` 0).

The bus's own cost of a send, measured before the batch send by task w-measure and again after it by
task w-batch (`BenchmarkAWindowSendBesideConcurrentPublishes`, `internal/bus`, eight publishers
beside the timed sends, 5,000 sends a round, six rounds, medians in ns per send):

| Run | The window's send | Without the max-payload read | The read alone | Difference of medians |
|---|---|---|---|---|
| Before (the read on each send) | 26,110.5 | 11,140.5 | 2,444 | 14,970 |
| After (the window keeps its first read) | 12,729 | 11,952 | 2,077.5 | 777 |

The initial decision used the median of the six per-round differences, 14,137.5 ns.

The difference after is inside the spread of the rounds without the read (9,252 ns), so a send's
size check is no longer measurable beside the rest of the send.

## Order and crash safety

| Test | Old design | One window per batch | Chains | Lane batches (2026-12-23) |
|---|---|---|---|---|
| `TestABacklogPublishedAcrossANATSOutageKeepsItsOrder` (NATS down before the scan, then back) | Fails: an issue's subject held `[3 5 7 … 19 1]`, because event 1 was backed off | Passes: in id order, 0.5-0.7 s after NATS came back | Passes: each issue's events in id order on each destination | Passes |
| `TestABatchCutOffInFlightKeepsItsOrder` (connection cut with acknowledgements in flight at 150 ms round trip) | Fails on the first pipelined build: 100 events backed off, then reordered | Passes: every event released, no attempt counted, stream in id order with no duplicates | Passes: every event released, no attempt counted, each destination in id order, no duplicates | Passes: the first batch's answers frozen, then cut; every event released, no attempt counted, each destination in id order, no duplicates |
| `TestAnOutboxThatDiesBetweenAckAndMarkPublishesAgainWithoutDuplicates` | Passes | Passes: republished once the claim lapses, the stream's MsgId drops every repeat | Passes: republished once the dead holder's hold lapses, the stream's MsgId drops every repeat | Passes |
| `TestABackedOffEventHoldsBackOnlyItsDestination` (one session's subject fails for an event; or the session holds the issue's role and the stream does not acknowledge the forward of that event) | n/a | Fails: the session takes the later events first, `[2 3 1]` | Passes: the topic family takes the later events at once, the session all three in order; the role variant fails before the role forward, since the holder then receives nothing from the outbox | Passes, both variants |
| `TestAnIssuesEventsGoToEachDestinationOneAtATime` | n/a | n/a | Passes: nothing of an owner is marked or backed off until every answer of that owner is in | Passes with a window of 1, which the row states |
| `TestAnOutboxStoppedMidBatchMarksTheAnsweredAndReleasesTheRest` | n/a | Passes; fails if the outcome write uses the cancelled context | Passes | Passes: the topic family's batch covered and the second event's role forward unanswered at the stop; the first event marked, the second released, no attempt counted |
| `TestALaneWindowKeepsItsOrderThroughAFailedSend` (20 events in one window: the 5th lost on the way, the commit's answer lost, the 1st stored already, the 5th past the max payload, the 5th refused by the stream's max message size, a role forward after the 10th) | n/a | n/a | n/a | Passes: no event stored past a missing one, the stopped batch's rest sent again in the same pass, each event once and in order on each subject |
| `TestAStoppedLaneRunReplaysItsSuffixBeforeTheNextRunBatches` | n/a | n/a | n/a | Passes: the next run goes as a batch only once the stopped batch's rest is answered |
| `TestALaneSendsOneAtATimeWhileTheStreamRefusesBatchesAndBatchesOnceItTakesThem` | n/a | n/a | n/a | Passes: one at a time with no attempt counted, then one batch, one Warn line each |
| `TestAnOldServerGetsNoFastBatch` (version read 2.13.9) | n/a | n/a | n/a | Passes: every batch a stop with nothing sent, the lost 5th backed off, then each event once and in order |
| `TestAnOldServerGetsNoFastBatchOnThe210Image` (`natslive`, nats-server 2.10.29) | n/a | n/a | n/a | Passes: the stream reports no `allow_batched`, every batch a stop with nothing sent, the lost 5th backed off, then each event once and in order |

## What order consumers rely on

- The Legion daemon applies an issue's facts by their per-issue `seq` and drops one at or below the
  last it applied (`daemon/internal/workflow/engine.go`, `admit/admit.go`). So on the success
  path each issue's events must reach its subject in id order. A late older event is lost. One
  issue's ids commit in id order, since the broker draws them under the issue's row lock; two
  issues' ids do not, and no consumer of NATS relies on an order across issues
  (`TestOneIssuesEventsReachItsSubjectInSeqOrderWhileAnotherIssueCommitsAcrossThem`).
- The Envoy listener dedupes by `dedupe_key` and relies on no order (`cmd/listener/delivery.go`).
- The SSE stream reads Postgres, not NATS.

## Known limits, not addressed here

- A failed outcome write resends what it was for: an owner settled as its own chains finished, or
  every owner the batch's own write covers. JetStream drops the repeats by MsgId, a role forward's
  included, and a role's holder drops a repeat forward by its dedupe key.
