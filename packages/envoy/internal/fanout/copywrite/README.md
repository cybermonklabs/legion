# Conditional mailbox copies

`New` takes an existing JetStream handle and a mailbox identity.
It creates no stream.
The default stream is `ENVOY_MAILBOXES`, `QuietOpen` defaults to one, and each request ends at `RequestTimeout`, by default the limit of the client itself.

Call `Known(session, seq, at)` before queuing that session's copies.
`at` is nanoseconds since 1970; zero means that the row does not know the time.
`Known` answers whether it took effect: it changes nothing while a copy of the session has no result yet.
`Send` retains immutable copy inputs and calls its callback once for each settled request.
A session's next copy waits for its callback to return.
Copies of different sessions can proceed together.
Callbacks must not call `Close` or wait for a later copy of the same session.

Every write conditions on the last sequence under `notifications.envoy.mailbox.session.<session>.*`, across every context.
Only fan-out's copy headers and the two condition headers are published; sender headers are not forwarded.
No copy, gap or word carries a `Nats-Msg-Id`: the stream would drop, as a duplicate, a message that a second stay owes shortly after the first stay got it.
An ordinary success's `Result.At` is the writer's publish-start time, a conservative lower bound used by the quiet-session brake.
When settlement finds an already stored copy, `At` is that copy's server metadata time.

A write or a read that no server answers, or that a server cannot take for now (`unanswered.Is`), ends no copy: the writer asks again, after a pause that grows from 10 to 250 ms, for as long as it takes.
The answer to another request counts as none too: it names another stream, session or number, or holds nothing of what was asked for.
The answer to a write counts only where it names the mailbox stream and a number above the newest one that the writer knows of the session.
The answer to a write into another session's mailbox can pass that test, and nothing in it shows that; the writer does not read each copy back for it, since that would double the requests of every copy.
Meanwhile the session's next copy waits.
After each such pause `Owned` says whether the session is still this process's; its error ends the copy with `Unknown` and nothing is written after it.
A refusal asks `Owned` nothing by itself: the number that it names leads to the copy of another writer, which proves or allows the copy.
An entry of another log proves only the message or word that it is a copy of, and allows nothing, since two log identities say nothing about which log is the later one.
So once a read after a write that was not accepted has found one, the writer asks `Owned` after each such write until the next `Known`, before it judges the copy, and an error ends the copy with `Unknown`.
Once would not do: another process can take the session over between the question and the next write, and what it writes first refuses that write.
Between that look and the write another process can still take the session; the copy's own number then decides.
`Noted` hears of each request that ended at its limit and of each whole wait.
It does not hear of a refusal, which is an answer: where the server refuses one copy again and again, the log names its session once, after `Config.RefusedLong`.

A numbered refusal starts an exact read at the number NATS names.
A lost answer, or a refusal with no number, reads the session's newest copy from the stream leader with `last_by_subj`.
From there the writer follows the `Envoy-Mailbox-Before` links down to the known number and keeps what it read.
A gap's own number and the numbers of the copies below it all count, whatever stay or log stands between them.

What the writer read can prove that a queued copy stands already.
The copy is then not written, and its result names the entry that proves it.
A higher number proves nothing by itself: a former owner can have gone past a message that no mailbox got.

|Queued|Proved by|
|---|---|
|A message|Its own copy, with its `message_id`, its number and its `Change`, under any log. Or a gap of the same stay and log whose last lost number is that number or a higher one, where the log stored the message no later than the mailbox stored the gap.|
|A `project_removed` word|The same `message_id` in any stay and any log.|
|A gap|The same `message_id` in the same stay and log.|

A stay is one `Change` under one complete log identity.
A log that is restored keeps the number and the id of each message, so a copy that was made under the identity before is still the message's own.
What the writer read stays with the session, so it also proves copies that are queued later, whether the server refused a write or no answer came.
Of the writes that the server accepted, only a `project_removed` word is kept with it: a later stay can owe the same word again.
`Known` drops all of it: a row can name a number below the entries that were read, and then says nothing of the ones between.
The next write behind them is refused, and reads them again.

A message without such a proof is not written behind an entry of its own stay and log whose number is its own or a higher one.
It ends with `HeldBack`, and the result names the entry with the highest number: `Answer.Seq`, `Before`, `At`, `Header` and `Gap` are that entry's.
The writer does not judge why the message has no copy, and its caller must not count it as served.
A gap holds back no message that the log stored after it, since such a message stands at a number that is used again.
A gap that names no number holds nothing back, since it does not say where in the log it belongs: a message that stands nowhere is written behind it.

A missing word is written whatever numbers stand, so a word can stand behind a higher number.
Whoever reads the mailbox therefore takes the session's log number from `Floor`, never from the newest entry alone.
`Floor` goes down from the newest entry, over words and over gaps that name no number, to the next message or numbered gap of the same stay and log.
It gives the entry with the highest number on that way.
The way ends also where the mailbox ends.
Where an entry cannot be read, or names none of its own mailbox below it, `Floor` gives an error and no number: what lies under it is not known.

A new owner knows the mailbox's newest number from its row, and nothing about the gaps and words below it: their numbers prove nothing.
One log entry can owe a gap and several words, and the owner before can have stored some of them and stopped before its row said so.
Before its first gap or `project_removed` word the writer therefore reads down from that number, that entry included, to the copy's proof, or to an earlier message: one of another stay or log, or one with a lower number than the copy's.
What one log entry owes stands above all earlier messages.
For a word, a message of another log is no earlier one: a word proves itself under any log, and the numbers of two logs do not compare.
The first word after a new log identity therefore reads past everything that the log before left.
Only a message that was written behind a gap without a number stands above what a later entry owed: the read can then miss that gap, which is told once more.
No gap and no word ends the read, since each can stand above what a later entry owed.
A read that ended at the proof of one copy goes on from there for the next gap or word; one that ended at an earlier message is the last for this `Known`.
No message starts this read, and it never reads an entry twice between two calls of `Known`.
A word that stands only in an earlier stay, below that message, is written once more for the present stay, under the same `message_id`.

A copy whose session already holds an entry of a later stay is not written: another process has moved the session on.
The writer asks `Owned` once and ends the copy with `Unknown`, with `Owned`'s error too where it gives one.
For a gap or a `project_removed` word it first reads on down to the mailbox's oldest entry: whoever wrote the later stay had settled it, a word perhaps by the one of an earlier stay.
For a word it does so too where another owner wrote a gap of the word's own stay, or an entry of it with the word's number or a higher one: each can come after the word.
What this writer sent itself is no other owner's, also where its answer was lost.
Written behind such a gap, the word would become the newest entry that a row names, and the next owner would write the gap again.

Each settled request receives one callback.
The `Answer`, `Before`, `At` and `Header` of a proved copy name the entry that stands, possibly later than the queued input in `Copy`.
Row writers take the stored identity from `Header` and `Answer`, not from `Copy`.
The entry can be a gap; `Result.Gap` then holds its decoded body.
A `Stored` result can name a copy at or below one already returned for that session.
A row writer ignores such a result for its row and history, but still settles the queued source message.

## A copy that is not stored

A server that answers with an error other than a wrong last number or a missing answer has decided.
The copy ends after one publish and one leader read that has not found it, and the caller decides when to send it again.
`Result.Cause` is the typed reason; `Result.Err` holds the server's text for a log line, never for a decision.
The leader can list an entry of the session and not give it out.
After twenty tries, a tenth of a second apart, that entry counts as missing, and the session's copies go on past it.
This holds for the newest entry and for each lower one that the writer reads, such as the copies of the log before.
Such an entry between the known one and the newest hides what stands below it, so there the copy ends with `RecoveryRequired`, and the caller reads the mailbox itself.
`Result.Damaged` of the first copy that stands after that is the entry's number, so that the caller can tell its session of the loss.
A copy that isn't stored doesn't carry the number: it stays with the session until one is.
An entry whose header cannot be parsed counts as missing at once, with the same two outcomes.
As the newest entry it also ends the copy with `RecoveryRequired`, and the caller can name its number to `Recover`.

|`Outcome`|`Cause`|Meaning|
|---|---|---|
|`Refused`|`StoreFull`|The stream or its account has no room: error 10077 with one of the stream's two limits, or 10002.|
|`Refused`|`OtherRefusal`|The server gave another reason, for example a message above the stream's size limit.|
|`HeldBack`|`NoCause`|The message stands under no log, although an entry of its stay and log has its number or a higher one.|
|`Unknown`|`NoAnswer`|`Owned` gave an error while no server answered or where another log's entry stands, or the writer or its connection was closed.|
|`Unknown`|`RecoveryRequired`|The mailbox cannot be read or contradicts the known number: a newest entry that the leader lists and does not give out, an entry between the known one and the newest that is gone or cannot be given out, an entry whose header cannot be parsed, a refusal that names number 0 for an empty mailbox, a broken chain or an entry of a later stay.|
|`Unknown`|`LowerNumber`|The session's newest number in the stream, `Answer.Seq`, lies below its own copy's; it is zero when the session has no copy left.|
|`Unknown`|`InvalidCopy`|The copy cannot be encoded; nothing was published.|
|`Unknown`|`SessionHeld`|An earlier copy of the session did not come to stand, so nothing was published.|
|`NotSent`|`NoCause`|`TakeBack` took the copy from the queue, or the writer was closed.|

A refused condition is no cause of its own: it says what stands in the mailbox, not that the store will not take the copy.
`ENVOY_MAILBOXES` limits no single session, so a full mailbox always means a full store.
A refusal that names number 0 for a write to an empty mailbox says that the server could not read whether the mailbox is empty, and each further write would get the same answer.
Each outcome of a written copy but `Stored` holds the session.
Each copy that waits behind the failed one then ends after it, unwritten, with `SessionHeld`, and so does each copy sent before `Known` or `Recover` takes effect: a later message that stood would hold the failed one back for good.
Either call ends the hold, from a callback too where no other copy of the session waits for its result.
Before that the caller establishes what stands, and after it sends again each copy that its row does not name, in order.
`TakeBack` ends a session's waiting copies on the caller's goroutine and leaves the hold.

The server answers "not found" for an entry that it let go and for one that it holds and cannot read.
An error of the leader's store, code 10051 with status 500, counts the same.
So after such an answer `Mailboxes`, through which the writer and the slices read, asks the stream's leader for its state (`bus.HoldsSequence`): a number outside the stream, or in its list of removed ones, is the mailbox's end.
Any other one is read once more, and then counts as an entry that the leader cannot give out.
The read of a session's newest entry has no number to ask about, so there the leader's list of the session's subjects decides in the same way, and an entry that it lists and does not give out ends the copy with `RecoveryRequired`.
The state that another server gives counts as no answer, and the writer asks again: a server that has just come back can lack the newest entries.
Where a stream cannot read its own first entry, that entry stays the first one, and everything behind it that ends by its age comes into the list.
With more than 100,000 removed entries the writer asks for no list, and an entry below the first one that the server can read is gone: the worst is a notice that stands twice, and the other answer would hold every session with old mail.
This package does not infer that mail it cannot read was delivered.

An ended copy can still land, because an earlier publish of it can be in flight.
So after `Refused` or `NoAnswer`, a `Known` with a higher number does not raise the next write's condition: the server refuses that write, and the writer finds what landed.
After every other outcome, the number that `Known` gives is the condition.

## A copy after one that has ended

A lower number can mean that the own copy has ended by age, or that the stream has lost it, so the writer ends the copy with `LowerNumber` and the caller decides.
It does so too where the leader's last number lies below an entry that the writer reads: a leader that lags can still get that entry, so the search for a gap or a word doesn't end there.
`Recover(session, before, at, condition)` gives the writer both numbers, ends the hold and, like `Known`, answers whether it took effect.
The next copy names `before`, the own copy, in `Envoy-Mailbox-Before`, and is written on `condition`.
Where the own copy has ended, `condition` is the lower number; where it still stands and the leader only lagged, it is `before` again.
The copy that got `LowerNumber` is not kept: the caller sends it again.
`Recover` also works before any refusal, on a session that is not held.
Its `condition` must not lie above `before`: a newer copy is for `Known`, which has the refusal find and check it.
A later `Known` with the same own number keeps the condition, and the next stored copy makes one number of the two.
The writer then accepts a chain that ends at either number, since a copy that names the ended one cannot be followed further.
Any other number below the own one ends the copy again with `LowerNumber`.
`Recover` takes both numbers as given: after `Refused` or `NoAnswer`, call `Known`, which still finds a copy that lands late.

## Close and the quiet brake

`Close` stops new admission and waits for queued work within its context.

A session with no known time, or a newest copy older than two minutes, is quiet, unless it is on hold: its copies end unwritten and need no place.
Quiet copies wait in encounter order once `QuietOpen` is reached; nonquiet sessions pass them.

## Live checks and control

Run the package's `natslive` tests on its three-server `testnats` clusters.
`BenchmarkCopies` measures nonquiet sessions at 1, 100 and 1,000 sessions.
Run it with `-benchtime 2000x`: a test cluster keeps its stores in shared memory and fails a run that stores more than 16 MiB there.
The helper's file stores use shared memory in the pod, so these rates are not disk-capacity measurements.

`faults/one-copy-in-flight.patch` adds a writer-wide mutex around each copy's write and settlement.

`faults/copy-with-message-id.patch` publishes each copy under its message id as `Nats-Msg-Id`.
`TestSettleDoesNotReuseTheSameSourceFromAnEarlierStay` must fail: the second stay's copy is not stored.

The other patches of `faults/` break what the writer keeps and what it proves:

|Patch|Must fail|
|---|---|
|`refusal-drops-first-only`: forgets what a refusal showed before the next waiting copy|`TestRefusalDiscardsBothWaitingCopiesWithoutPublishingAgain`|
|`refusal-floor-not-kept`: forgets it when the queue empties|`TestRefusalFloorCoversCopiesQueuedLater`|
|`gap-held-before-the-end-is-read`: ends a gap for a later stay without reading on|`TestWhatEntriesOweStandsOnceForTheNextOwner`|
|`held-before-the-end-is-read`: ends a word for a later stay without reading on|`TestAWordIsNotWrittenBehindWhatAnotherOwnerWroteAfterIt`|
|`nothing-kept-without-an-answer`: forgets it where no answer came|`TestWhatStandsIsKeptWithoutAnAnswerToo`|
|`known-keeps-what-was-read`: `Known` keeps the entries above its number, without the ones below them|`TestTwoOwnersStoreEachOwedWordOnceInOrder`|
|`floor-from-earlier-stay`: a higher number of another stay holds a message back|`TestRefusalFloorDoesNotCoverAnEarlierStay`|
|`same-source-from-earlier-stay`: a message's copy in another stay proves it|`TestSettleDoesNotReuseTheSameSourceFromAnEarlierStay`|
|`own-copy-of-one-log`: a message's own copy proves it under the present log alone|`TestAMessagesOwnCopyProvesItUnderAnyLog`|
|`later-copy-of-another-log-dropped`: forgets a later stay's copy that stands under another log|`TestALaterStaysCopyUnderAnotherLogIsKept`|
|`gap-floor-without-its-time`: a gap's last lost number counts for a message that the log stored later|`TestGapFloorNeedsItsStayLogAndLostNumber`|
|`gap-floor-ignored`: a gap's last lost number proves nothing|`TestRefusalGapFloorCoversWaitingCopies`|
|`gap-loses-copy-floor`: keeps only the newest entry of a read|`TestNoNumberGapKeepsTheQualifyingCopyFloor`|
|`broken-chain-ends-the-floor`: an entry of another session ends `Floor` as the mailbox's end does|`TestFloorGivesNoNumberWhereTheChainBreaks`|
|`gap-told-twice`: a gap never proves itself|`TestAGapStandsOnceForTwoOwners`|
|`known-gap-not-read`: a gap starts no read below the known number|`TestWhatEntriesOweStandsOnceForTheNextOwner`|
|`gap-not-looked-for-behind-its-message`: that read ends at a message with the gap's own number|`TestWhatEntriesOweStandsOnceForTheNextOwner`|
|`read-ends-at-an-earlier-word`: that read ends at the word of an earlier entry|`TestWhatEntriesOweStandsOnceForTheNextOwner`|
|`read-ends-at-a-proof`: a read that ended at a proof does not go on for the next gap or word|`TestWhatEntriesOweStandsOnceForTheNextOwner`|
|`own-word-counts-as-another-owners`: what this writer wrote counts as another owner's|`TestAnOwnersOwnWordStartsNoReadToTheEnd`|
|`word-below-another-log-not-read`: the read for a word ends at a message of another log|`TestEachProjectsRemovalWordOfOneEntryStandsOnce`|
|`removal-floor-by-number`: an entry with the word's own number proves it|`TestEachProjectsRemovalWordOfOneEntryStandsOnce`|
|`known-words-not-read`: the words below the known number are not read|`TestEachProjectsRemovalWordOfOneEntryStandsOnce`|
|`words-behind-a-gap-not-read`: that read ends at a gap|`TestEachProjectsRemovalWordOfOneEntryStandsOnce`|
|`own-word-not-kept`: forgets a word that it wrote itself|`TestEachProjectsRemovalWordOfOneEntryStandsOnce`|
|`floor-by-number`: a higher number proves a message|`TestAMissingMessageBelowALaterNumberIsHeldBack`|
|`word-by-floor`: a higher number proves a word|`TestAMissingWordBelowALaterNumberIsWritten`|
|`word-below-a-message-not-read`: the read for a word ends at any message of its stay|`TestAWordThatStandsBelowALaterNumberIsNotWrittenAgain`|
|`written-behind-another-owners-gap`: does not read on where another owner went past the word|`TestAWordIsNotWrittenBehindWhatAnotherOwnerWroteAfterIt`|
|`written-behind-a-later-stay`: writes a copy behind an entry of a later stay|`TestACopyIsNotWrittenBehindALaterStay`|
|`written-behind-another-log`: asks nothing where another log's entry stands|`TestOnlyTheSessionsProcessWritesBehindAnotherLog`|
|`another-log-asked-once`: asks only after the read that finds another log's entry|`TestAnotherLogsEntryIsAskedAboutUntilTheSessionIsKnownAnew`|
|`known-entry-read-again`: keeps the entry that `Known` named once more after each write that was not accepted|`TestAWriteThatIsTriedAgainKeepsNoEntryTwice`|
|`queue-goes-on-behind-a-failed-copy`: writes the copy that waits behind a failed one|`TestADefiniteRefusalEndsTheCopyAndHoldsItsSession`|
|`held-session-writes`: writes a copy that is sent while its session is held|`TestADefiniteRefusalEndsTheCopyAndHoldsItsSession`|
|`held-copy-skips-its-turn`: ends a copy of a held session inside `Send`|`TestACopyOfAHeldSessionEndsInTheSessionsTurn`|
|`taken-back-session-keeps-its-place`: a session whose copies are taken back before its turn keeps its quiet place|`TestASessionWhoseCopiesAreTakenBackBeforeItsTurnGivesItsPlaceBack`|
|`held-session-waits-for-a-quiet-place`: a session on hold can be quiet|`TestACopyOfAHeldSessionNeedsNoQuietPlace`|
|`known-before-the-last-result`: `Known` takes effect while a copy waits for its result|`TestKnownTakesEffectOnceNoCopyOfTheSessionIsWithoutAResult`|
|`unread-entry-counts-as-gone`: takes each "not found" for the mailbox's end|`TestAnEntryThatCannotBeReadIsNotTheMailboxesEnd`|
|`removed-entry-counts-as-held`: takes an entry that was removed inside the stream for one that cannot be read|`TestAnEntryThatCannotBeReadIsNotTheMailboxesEnd`|
|`missed-entry-read-once`: takes an entry that one read misses for one that cannot be read|`TestANewestEntryThatOneReadMissesIsReadAgain`|
|`another-server-counts-as-the-leader`: takes an entry for gone where another server than the leader answers|`TestOnlyTheStreamsLeaderSaysThatAnEntryIsGone`|
|`another-streams-state-counts`: takes an entry for gone where another stream's leader answers|`TestOnlyTheStreamsLeaderSaysThatAnEntryIsGone`|
|`another-entrys-answer-taken`: takes the entry of another number for the one that it asked for|`TestAReadThatGetsAnotherReadsAnswerIsAskedAgain`|
|`another-writes-answer-taken`: takes each answer to a write for its own|`TestAWriteThatGetsAnotherWritesAnswerIsSettled`|
|`another-sessions-newest-taken`: takes another session's entry for the newest one|`TestAReadThatGetsAnotherReadsAnswerIsAskedAgain`|
|`missed-newest-counts-as-none`: takes a newest entry that one read misses for an empty mailbox|`TestANewestEntryThatOneReadMissesIsReadAgain`|
|`refusal-at-zero-tried-again`: takes a refusal that names 0 for an empty mailbox|`TestARefusalAtZeroEndsTheCopyAndHoldsItsSession`|
|`missing-after-one-try`: takes an entry that the leader can't give out for missing at once|`TestACopyGoesBehindAnEntryThatTheLeaderNeverGivesOut`|
|`missing-entry-waited-for`: waits without a limit for an entry that the leader can't give out|`TestACopyGoesBehindAnEntryThatTheLeaderNeverGivesOut`|
|`definite-refusal-tried-again`: tries again after an error that decides|`TestADefiniteRefusalEndsTheCopyAndHoldsItsSession`|
|`refused-does-not-hold`: a refused session's next copy goes out|`TestFullStoreEndsTheCopyAndHoldsItsSession`|
|`condition-as-the-one-before`: puts the condition into the copy's header|`TestCopyAfterAnEndedOneNamesItAsTheOneBefore`|
