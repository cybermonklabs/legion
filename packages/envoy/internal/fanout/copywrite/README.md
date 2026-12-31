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

A write or a read that no server answers (`unanswered.Is`) ends no copy: the writer asks again, after a pause that grows from 10 to 250 ms, for as long as it takes.
The answer to another request counts as none too: it names another stream, session or number, or holds nothing of what was asked for.
The answer to a write counts only where it names the mailbox stream and a number above the newest one that the writer knows of the session.
The answer to a write into another session's mailbox can pass that test, and nothing in it shows that; the writer does not read each copy back for it, since that would double the requests of every copy.
Meanwhile the session's next copy waits.
After each such pause `Owned` says whether the session is still this process's; its error ends the copy with `Unknown` and nothing is written after it.
A refusal asks `Owned` nothing by itself: the number that it names leads to the copy of another writer, which proves or allows the copy.
An entry of another log does neither, since two log identities say nothing about which log is the later one.
So once a read after a write that was not accepted has found one, the writer asks `Owned` after each such write until the next `Known`, before it judges the copy, and an error ends the copy with `Unknown`.
Once would not do: another process can take the session over between the question and the next write, and what it writes first refuses that write.
Between that look and the write another process can still take the session; the copy's own number then decides.
`Noted` hears of each request that ended at its limit and of each whole wait.

A numbered refusal starts an exact read at the number NATS names.
A lost answer, or a refusal with no number, reads the session's newest copy from the stream leader with `last_by_subj`.
From there the writer follows the `Envoy-Mailbox-Before` links down to the known number and keeps what it read.
A gap's own number and the numbers of the copies below it all count, whatever stay or log stands between them.

What the writer read can prove that a queued copy stands already.
The copy is then not written, and its result names the nearest entry that proves it.

|Queued|Proved by|
|---|---|
|A message|An entry of the same stay and the same log with that number or a higher one. A gap counts with its last lost number, and not at all where it names none.|
|A `project_removed` word|The same `message_id` in any stay and any log, or an entry of the same stay and log with a higher number. An entry with the word's own number can be the word for another project, so it proves nothing.|
|A gap|The same `message_id` in the same stay and log.|

A stay is one `Change` under one complete log identity.
What the writer read stays with the session, so it also proves copies that are queued later, whether the server refused a write or no answer came.
Of the writes that the server accepted, only a `project_removed` word is kept with it: a later stay can owe the same word again.
`Known` drops all of it: a row can name a number below the entries that were read, and then says nothing of the ones between.
The next write behind them is refused, and reads them again.

A new owner knows the mailbox's newest number from its row, and nothing about the gaps and words below it: their numbers prove nothing.
One log entry can owe a gap and several words, and the owner before can have stored some of them and stopped before its row said so.
Before its first gap or `project_removed` word the writer therefore reads down from that number, that entry included, to the copy's proof, or to a message of another stay or with a lower number than the copy's.
No message is written late, so what one log entry owes stands above all earlier messages.
No gap and no word ends the read: a word that was written once more can stand above what a later entry owed.
A read that ended at the proof of one copy goes on from there for the next gap or word; one that ended at an earlier entry is the last for this `Known`.
A word that stands only in an earlier stay, below the entry that ended the last read, is written once more for the present stay, under the same `message_id`.

A copy whose session already holds an entry of a later stay is not written: another process has moved the session on.
The writer asks `Owned` once and ends the copy with `Unknown`, with `Owned`'s error too where it gives one.
For a gap or a `project_removed` word it first reads on down to the mailbox's oldest entry: whoever wrote the later stay had settled it, a word perhaps by the one of an earlier stay.
For a word it does so too where another owner wrote a gap, or a word with the same number, of the word's own stay: either can come after the word.
What this writer sent itself is no other owner's, also where its answer was lost.
Written behind such a gap, the word would become the newest entry that a row names, and the next owner would write the gap again.

Each settled request receives one callback.
The `Answer`, `Before`, `At` and `Header` of a proved copy name the entry that stands, possibly later than the queued input in `Copy`.
Row writers take the stored identity from `Header` and `Answer`, not from `Copy`.
The entry can be a gap; `Result.Gap` then holds its decoded body.
A `Stored` result can name a copy at or below one already returned for that session.
A row writer ignores such a result for its row and history, but still settles the queued source message.

A server that answers with an error other than a wrong last number or a missing answer has decided: the copy ends with `Refused` and that error.
Each outcome but `Stored` holds the session.
Each copy that waits behind the failed one then ends after it, unwritten, with `Unknown`, and so does each copy sent before `Known` takes effect: written behind a copy that does not stand, a later message would prove it.
`Known` ends the hold, from a callback too where no other copy of the session waits for its result.
Before that the caller establishes what stands, and after it sends again each copy that its row does not name, in order.
Unreadable copies, a broken chain, a lower number and a header that does not read end the copy with `Unknown`.
So does a refusal that names number 0 for a write to an empty mailbox: the server could not read whether the mailbox is empty, and each further write would get the same answer.
The server answers "not found" for an entry that it let go and for one that it holds and cannot read.
So after such an answer the writer asks the stream's leader for its state (`bus.HoldsSequence`): a number outside the stream, or in its list of removed ones, is the mailbox's end, and any other one is read once more and then ends the copy with `Unknown`.
The state that another server gives counts as no answer, and the writer asks again: a server that has just come back can lack the newest entries.
Where a stream cannot read its own first entry, that entry stays the first one, and everything behind it that ends by its age comes into the list.
With more than 100,000 removed entries the writer asks for no list, and an entry below the first one that the server can read is gone: the worst is a notice that stands twice, and the other answer would hold every session with old mail.
This package does not infer that mail it cannot read was delivered.
`Close` stops new admission and waits for queued work within its context.

A session with no known time, or a newest copy older than two minutes, is quiet, unless it is on hold: its copies end unwritten and need no place.
Quiet copies wait in encounter order once `QuietOpen` is reached; nonquiet sessions pass them.

## Live checks and control

Run the package's `natslive` tests on its three-server `testnats` clusters.
A control cannot run a shard, so `copywrite_control_test` holds the same cases as `copywrite_test` unsharded, and runs only under the controls.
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
|`held-before-the-end-is-read`: does not read on below the entry that decided|`TestEachProjectsRemovalWordOfOneEntryStandsOnce`|
|`nothing-kept-without-an-answer`: forgets it where no answer came|`TestWhatStandsIsKeptWithoutAnAnswerToo`|
|`known-keeps-what-was-read`: `Known` keeps the entries above its number, without the ones below them|`TestTwoOwnersStoreEachOwedWordOnceInOrder`|
|`floor-from-earlier-stay`: a higher number of another stay proves a copy|`TestRefusalFloorDoesNotCoverAnEarlierStay`|
|`same-source-from-earlier-stay`: the same number of another stay proves a copy|`TestSettleDoesNotReuseTheSameSourceFromAnEarlierStay`|
|`gap-floor-ignored`: a gap's last lost number proves nothing|`TestRefusalGapFloorCoversWaitingCopies`|
|`gap-loses-copy-floor`: keeps only the newest entry of a read|`TestNoNumberGapKeepsTheQualifyingCopyFloor`|
|`gap-told-twice`: a gap never proves itself|`TestAGapStandsOnceForTwoOwners`|
|`known-gap-not-read`: a gap starts no read below the known number|`TestWhatEntriesOweStandsOnceForTheNextOwner`|
|`gap-not-looked-for-behind-its-message`: that read ends at a message with the gap's own number|`TestWhatEntriesOweStandsOnceForTheNextOwner`|
|`read-ends-at-a-proof`: a read that ended at a proof counts as finished|`TestWhatEntriesOweStandsOnceForTheNextOwner`|
|`read-ends-at-an-earlier-word`: that read ends at the word of an earlier entry|`TestWhatEntriesOweStandsOnceForTheNextOwner`|
|`own-word-counts-as-another-owners`: a word whose answer was lost counts as another owner's|`TestAnOwnersOwnWordStartsNoReadToTheEnd`|
|`removal-floor-by-number`: an entry with the word's own number proves it|`TestEachProjectsRemovalWordOfOneEntryStandsOnce`|
|`known-words-not-read`: the words below the known number are not read|`TestEachProjectsRemovalWordOfOneEntryStandsOnce`|
|`words-behind-a-gap-not-read`: that read ends at a gap|`TestEachProjectsRemovalWordOfOneEntryStandsOnce`|
|`own-word-not-kept`: forgets a word that it wrote itself|`TestEachProjectsRemovalWordOfOneEntryStandsOnce`|
|`written-behind-another-owners-gap`: does not read on where another owner wrote a gap or a word of the same number|`TestAWordIsNotWrittenBehindWhatAnotherOwnerWroteAfterIt`|
|`written-behind-a-later-stay`: writes a copy behind an entry of a later stay|`TestACopyIsNotWrittenBehindALaterStay`|
|`written-behind-another-log`: asks nothing where another log's entry stands|`TestOnlyTheSessionsProcessWritesBehindAnotherLog`|
|`another-log-asked-once`: asks only after the read that finds another log's entry|`TestAnotherLogsEntryIsAskedAboutUntilTheSessionIsKnownAnew`|
|`known-entry-read-again`: keeps the entry that `Known` named once more after each write that was not accepted|`TestAWriteThatIsTriedAgainKeepsNoEntryTwice`|
|`queue-goes-on-behind-a-failed-copy`: writes the copy that waits behind a failed one|`TestADefiniteRefusalEndsTheCopyAndHoldsItsSession`|
|`held-session-writes`: writes a copy that is sent while its session is held|`TestADefiniteRefusalEndsTheCopyAndHoldsItsSession`|
|`held-copy-skips-its-turn`: ends a copy of a held session inside `Send`|`TestACopyOfAHeldSessionEndsInTheSessionsTurn`|
|`held-session-waits-for-a-quiet-place`: a session on hold can be quiet|`TestACopyOfAHeldSessionNeedsNoQuietPlace`|
|`known-before-the-last-result`: `Known` takes effect while a copy waits for its result|`TestKnownTakesEffectOnceNoCopyOfTheSessionIsWithoutAResult`|
|`unread-entry-counts-as-gone`: takes each "not found" for the mailbox's end|`TestAnEntryThatCannotBeReadIsNotTheMailboxesEnd`|
|`removed-entry-counts-as-held`: takes an entry that was removed inside the stream for one that cannot be read|`TestAnEntryThatCannotBeReadIsNotTheMailboxesEnd`|
|`missed-entry-read-once`: takes an entry that one read misses for one that cannot be read|`TestAnEntryThatCannotBeReadIsNotTheMailboxesEnd`|
|`another-server-counts-as-the-leader`: takes an entry for gone where another server than the leader answers|`TestOnlyTheStreamsLeaderSaysThatAnEntryIsGone`|
|`another-streams-state-counts`: takes an entry for gone where another stream's leader answers|`TestOnlyTheStreamsLeaderSaysThatAnEntryIsGone`|
|`another-entrys-answer-taken`: takes the entry of another number for the one that it asked for|`TestAReadThatGetsAnotherReadsAnswerIsAskedAgain`|
|`another-writes-answer-taken`: takes each answer to a write for its own|`TestAWriteThatGetsAnotherWritesAnswerIsSettled`|
|`another-sessions-newest-taken`: takes another session's entry for the newest one|`TestAReadThatGetsAnotherReadsAnswerIsAskedAgain`|
|`refusal-at-zero-tried-again`: takes a refusal that names 0 for an empty mailbox|`TestARefusalAtZeroEndsTheCopyAndHoldsItsSession`|
|`definite-refusal-tried-again`: tries again after an error that decides|`TestADefiniteRefusalEndsTheCopyAndHoldsItsSession`|
