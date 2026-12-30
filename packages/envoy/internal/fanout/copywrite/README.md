# Conditional mailbox copies

`New` takes an existing JetStream handle and a mailbox identity.
It creates no stream.
The default stream is `ENVOY_MAILBOXES`, the request timeout is five seconds, one copy settles within eleven, and `QuietOpen` defaults to one.

Call `Known(session, seq, at)` before queuing that session's copies.
`at` is nanoseconds since 1970; zero means that the row does not know the time.
`Send` retains immutable copy inputs and calls its callback once for each settled request.
A session's next copy waits for its callback to return.
Copies of different sessions can proceed together.
Callbacks must not call `Close` or wait for a later copy of the same session.

Every write conditions on the last sequence under `notifications.envoy.mailbox.session.<session>.*`, across every context.
Only fan-out's copy headers and the two condition headers are published; sender headers are not forwarded.
No copy, gap or word carries a `Nats-Msg-Id`: the stream would drop, as a duplicate, a message that a second stay owes shortly after the first stay got it.
An ordinary success's `Result.At` is the writer's publish-start time, a conservative lower bound used by the quiet-session brake.
When settlement finds an already stored copy, `At` is that copy's server metadata time.

A numbered refusal starts an exact read at the number NATS names.
A lost answer reads the session's newest copy from the stream leader with `last_by_subj`, then follows exact `Envoy-Mailbox-Before` links back to the known number.
An identical write, or a copy naming the same log identity, message number and stay change, counts as stored.
A refusal establishes a floor from a standing entry of the queued copy's stay under the same complete log identity.
For a copy, the floor is its source number; for a gap, it is the decoded body's `LastLostLogSeq`, when present.
A valid present-stay, current-log gap with no lost number takes the newest qualifying copy below it in the verified mailbox chain.
A gap alone proves no source number; a copy from another stay or log supplies no fallback.
That floor covers every nongap copy of that stay and log at or below its number, including copies queued after the session's queue drained.
Each covered request still receives one `Stored` callback, whose `Answer`, `Before`, `At` and `Header` name the standing entry, possibly later than the queued input in `Copy`.
The standing entry can be a gap; its header is returned unchanged, without a synthetic source number.
`Result.Gap` holds the stored gap's decoded body on ordinary, recovered and covered-gap results; it is zero for nongap results.
Row writers take the stored identity from `Header` and `Answer`, not from `Copy`.
Gaps have no source and are never suppressed by this rule.
A `Stored` result can name a copy at or below one already returned for that session.
A row writer ignores such a result for its row and history, but still settles the queued source message.
An idle `Known` call retires a log's floor only when the row's mailbox copy number reaches or passes that floor's copy number.
A row update below the floor retains it.
The next nongap copy clears floors from any other stay; a queued gap is never suppressed and does not clear floors.
An earlier stay's standing entry supplies only the next write's condition, not a floor or a stored answer for the present stay.
Malformed standing headers establish no floor and hold the session with `Unknown`.
Otherwise the writer retries on the newest condition, up to the copy's limit.
A refused condition that names no number retries without advancing the known sequence.

## A copy that is not stored

A refusal for a reason of the store ends the copy at once, after one publish and one leader read that has not found it.
A second try would only load a store that is already full, so the caller decides when to send again.
A copy without an answer, or with a refused condition, goes on until `SettleTimeout`, which bounds one copy's whole settling.
No publish starts that the limit would cut short, so such a copy ends at most one `RequestTimeout` before it, or later only by its last leader read.
Eleven seconds hold two whole requests with their reads, and stay below the fifteen seconds in which a stopped replica's slices must copy again.
`Result.Cause` is the typed reason; `Result.Err` holds the server's text for a log line, never for a decision.

| `Outcome` | `Cause` | Meaning |
| --- | --- | --- |
| `Refused` | `StoreFull` | The stream, its account or its server has no room: error 10077 with one of the stream's two limits, 10002 or 10023. |
| `Refused` | `OtherRefusal` | The server gave another reason, for example a message above the stream's size limit. |
| `Unknown` | `NoAnswer` | No publish was stored or refused for a reason of the store, or the leader did not answer the read. |
| `Unknown` | `RecoveryRequired` | The mailbox contradicts the known number: an unreadable copy or a broken predecessor chain. |
| `Unknown` | `LowerNumber` | The session's newest number in the stream, `Answer.Seq`, lies below its own copy's; it is zero when the session has no copy left. |
| `Unknown` | `InvalidCopy` | The copy cannot be encoded; nothing was published. |
| `NotSent` | `NoCause` | `TakeBack` took the copy from the queue, or the writer was closed. |

A refused condition is no cause of its own: it says what stands in the mailbox, not that the store will not take the copy.
`ENVOY_MAILBOXES` limits no single session, so a full mailbox always means a full store.
`Refused` and `Unknown` hold the session: none of its later copies goes out before `Known` or `Recover`.
`TakeBack` ends a session's waiting copies on the caller's goroutine and leaves the hold.
Take them back before either call when the ended copy must go out again first.
After recovery is required, establish the mailbox's state before calling `Known`.

An ended copy can still land, because an earlier publish of it can be in flight.
So after `Refused` or `NoAnswer`, a `Known` with a higher number does not raise the next write's condition: the server refuses that write, and settlement finds the landed copy or its floor.
After `RecoveryRequired`, the number that `Known` gives is the condition.

## A copy after one that has ended

A lower number can mean that the own copy has ended by age, or that the stream has lost it, so the writer ends the copy with `LowerNumber` and the caller decides.
`Recover(session, before, at, condition)` gives the writer both numbers and ends the hold.
The next copy names `before`, the own copy, in `Envoy-Mailbox-Before`, and is written on `condition`.
Where the own copy has ended, `condition` is the lower number; where it still stands and the leader only lagged, it is `before` again.
The copy that got `LowerNumber` is not kept: the caller sends it again.
`Recover` also works before any refusal, on a session that is not held.
Its `condition` must not lie above `before`: a newer copy is for `Known`, which has the refusal find and check it.
A later `Known` with the same own number keeps the condition, and the next stored copy makes one number of the two.
Settlement then accepts a chain that ends at either number, since a copy that names the ended one cannot be followed further.
Any other number below the own one ends the copy again with `LowerNumber`.
`Recover` takes both numbers as given: after `Refused` or `NoAnswer`, call `Known`, which still finds a copy that lands late.
The loss classification, gaps and wrong-search alerts belong to the later recovery layer; this package does not infer that unreadable mail was delivered.

## Close and the quiet brake

`Close` stops new admission and waits for queued work within its context, including work held for recovery.

A session with no known time, or a newest copy older than two minutes, is quiet.
Quiet copies wait in encounter order once `QuietOpen` is reached; nonquiet sessions pass them.
A quiet copy that ends with an unanswered publish keeps its place until `Known` or `Recover` for its session; a refused one gives it back.

## Live checks and control

Run the package's `natslive` tests on its three-server `testnats` clusters.
`BenchmarkCopies` measures nonquiet sessions at 1, 100 and 1,000 sessions.
The helper's file stores use shared memory in the pod, so these rates are not disk-capacity measurements.

`faults/one-copy-in-flight.patch` adds a writer-wide mutex around each copy's write and settlement.
The short multi-session control applies this patch to a private build; no full-day fault run is required.
The patch also applies with `patch --batch --forward --fuzz=0 -p1`.

`faults/copy-with-message-id.patch` publishes each copy under its message id as `Nats-Msg-Id`.
`TestSettleDoesNotReuseTheSameSourceFromAnEarlierStay` must fail: the second stay's copy is not stored.

`faults/refusal-floor-not-kept.patch` clears the floors when a session's queue empties, leaving only the protection for copies already waiting.
Apply it to a private repository copy with `patch --batch --forward --fuzz=0 -p1`, then run `TestRefusalFloorCoversCopiesQueuedLater` with `-tags natslive`.
The control must fail because source copy 2 is written a second time after source copy 1's refusal.

`faults/floor-from-earlier-stay.patch` adopts a refusal floor without checking the standing copy's stay.
`TestRefusalFloorDoesNotCoverAnEarlierStay` must fail: sources 51 through 100 owed in a new stay must not be skipped because an earlier stay reached source 100.

`faults/same-source-from-earlier-stay.patch` settles a source match without checking its stay.
`TestSettleDoesNotReuseTheSameSourceFromAnEarlierStay` must fail: source 100 must be written again for the new stay, not taken as stored in the earlier one.

`TestStayChangeClearsTheRefusalFloor` establishes a floor in one stay, then checks that a lower source number in the next stay is still written.

`faults/gap-floor-ignored.patch` ignores a gap's last lost log number.
`TestRefusalGapFloorCoversWaitingCopies` must fail: a standing gap through source 50 covers queued sources 40 and 50, while source 51 is written.
`TestGapFloorNeedsItsStayLogAndLostNumber` checks earlier stays, other complete log identities, unknown lost numbers and bad headers.

`TestGapHeaderKeepsItsIdentity` checks that a gap's log identity comes from its source `Message`, and its change and message id come from the routed `Copy`.
`TestGapIsNotSettledByASourceCopy` checks that a same-source copy cannot replace the gap notice.
`TestInvalidHeaderDoesNotPublish` checks the encoder's error path, digest validation and the three sequence bounds.

`faults/refusal-drops-first-only.patch` forgets a refusal's standing floor before the next waiting copy.
`TestRefusalDiscardsBothWaitingCopiesWithoutPublishingAgain` requires one refused publish and no repeated stored copy.

`faults/settling-never-ends.patch` does not apply the limit.
`TestUnansweredCopyEndsAndItsLateLandingIsNotRepeated` must fail: a copy without an answer never ends.
The same test lands the very publish that got no answer, before and after `Known` names it.

`faults/refused-does-not-hold.patch` lets a refused session's next copy go out.
`TestFullStoreEndsTheCopyAndHoldsItsSession` must fail, on a store that `max_bytes` has really filled; it also requires one publish for the refused copy.

`faults/condition-as-the-one-before.patch` puts the condition into the copy's header.
`TestCopyAfterAnEndedOneNamesItAsTheOneBefore` must fail: the copy names 0 instead of the copy that has ended.
`TestRecoveredSessionFindsCopiesThatNameTheEndedOne` checks a lost answer and a former owner's copy under such a condition.

`faults/gap-loses-copy-floor.patch` ignores the qualifying copy below a no-number gap.
`TestNoNumberGapKeepsTheQualifyingCopyFloor` requires that copy's floor and refuses fallback from another stay or log.
