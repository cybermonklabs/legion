# The loop of one slice

`Take(ctx, cfg, takeover)` claims a slice and reads what its new owner starts from.
`New(cfg, dependencies).Run(ctx, start)` runs that slice for that one claim.
It reads the log in order, asks `route` who gets each message, sends each copy through `copywrite`, stores each session's row and moves the slice's place through `state`.
`Run` returns when `ctx` ends, or with `ErrClaimLost`, `ErrStoreChanged`, `ErrRowContradicts` or `state.ErrOwnerNumberLowered`.
After each of these errors the slice needs a new claim and a new `Start`.

## Boundaries

`Take` never writes, and `Start` names everything that it read.
The package needs two inputs of the session records, `Entries` and `ListOrigin`, and has stand-ins for them only in its tests.
`Start.Lists` has to hold each name of another slice whose replacement chain can lead into this one, because the loop does not look such a name up.
The old-log pass hears of each mark through `Dependencies.Marked` and gives the owed copies through `Owed` and `CaughtUp`.
The pass decides its own order and pace.
`Dependencies.Stored` hands on each session's newest copy once its row is stored.
`Dependencies.Renew` is the owning process's own renewal of the claim.
The log reader is the provisioned durable of the slice, since fan-out makes no consumer.
When another reading sets that durable back, the slice reads its claim before it opens the durable again.
A log hole stops the reading and leaves the decision to a later step.
The package notes the first subagent message before a session's list in its row, and does not write the gap that this note owes.

## One goroutine

One goroutine, the core, owns the routing state, the sessions and the frontier, so no lock guards them.
Everything else reaches the core as an event in an unbounded queue.
A callback of the copy writer only appends an event, so it never blocks the writer.
Memory is bounded by the look-ahead: the slice reads at most `Config.Window` log messages above its place.

## A takeover

`Take` claims first, and only then reads the place, the rows and the marks.
A log whose settings allow a removal other than by age ends it with `ErrLogSettings` before that reading.
What a former owner stores between a reading and the claim would stay hidden from the new one.
A place, a mark or a mark's end of the former owner that lands after the claim is refused by the server.
Then `Take` looks at the log at the place and reads the list entries.
A sign of loss ends it with `ErrLossSign`, and a place under another store identity with `ErrStoreChanged`.
A slice without a place starts where `look` says, and its place gets a new `began`.
A mark of an earlier stay is dropped.
Each standing mark reaches the old-log pass before the first log message is read, so owed mail goes before later mail.

A copy of the former owner can land as late as 1,180 seconds after the claim, in the mailbox of any session.
So for `Config.Hold` the slice reads the mailbox stream onward from the place, by single reads at its leader.
Until the hold ends, the mailbox place never passes what the slice has read there.
A copy found this way gets its row, and `Dependencies.Stored` hears of it.
The log place does not wait for the hold.

## The first copy and the first row of a session

Before its first copy or row write for a session, an owner reads that session's newest copy once at the leader.
Only then does it judge whether a message is already copied, so a copy that landed late is not written again.
A session that is not quiet reads in its own lane, and quiet sessions read `Config.QuietReads` at a time.
So a live session never waits behind a hundred quiet ones.

The same moment decides whether the session's row was lost, by the rules of `look`.
A lost row gives the gap `row_lost` before the session's next copy and before its row.
Only a first list that names no earlier writing, beside an empty mailbox, is new and gets no gap.
A list above the place that rests on an entry which the slice never saw gives `list_missing`.
Messages that ended by their age before the slice read them give each session with a list one `stood_still`.
These three gaps stay in memory while their session is behind, and hold the log place until they are stored.

## The two places

The log place is the end of the completed prefix of the log.
A message is complete when each recipient has its copy and its row, or a stored mark.
A list entry is complete when the session's row names it.
The mailbox place never passes a copy without an answer or a copy whose row is not stored.
An ended copy that can still land keeps holding the mailbox place until a later copy of that session is stored or its mark ends.
The place is written at most once in each `Config.PlaceEvery` while it moves.
With nothing left to read it is written again after `Config.EmptyEvery`, with `empty_at` from the log leader's clock.

## Copies and rows

The core gives the copy writer one copy of a session at a time and keeps the later ones itself.
A copy that the session's newest copy already covers is skipped, and the row takes the newest number.
A row is never written before the copy that it names is answered.
Changes that wait for a row join its next write, and `Steps` still lists each copy number between.

## A row that is not the one the slice stored

After a refused or unanswered row write the slice reads the row, the owner and both store identities at their leaders.
An older or missing row is counted, logged and written back whole from memory, on the revision just read.
No field of an older row is taken over.
A newer or contradictory row ends `Run` with `ErrRowContradicts`.

## Sessions that are behind

A copy that the mailboxes refuse, or that gets no answer, puts its session behind at once.
A full mailbox store therefore stops no slice, and a session without mail stays untouched.
A copy that is only slow puts its session behind when the slice has read its whole look-ahead.
The mark names the first message whose copy is not stored, and the list that counts there.
The place passes that message only after the mark is stored.
Later mail of the session is not copied live, since the mark owes it.
When owed copies fail, the pass hears of the same mark again and starts again from it.
The slice waits `Config.RetryEvery` after each failed copy of a session before it writes the next one, since the copy writer gives a refusal back at once.
The mark ends only after the last owed copy and its row are stored.
A mark write or end without an answer is repeated only after the claim is renewed.
`Runner.Standing` gives the stored marks and the end of the completed prefix to a caller on another goroutine.

## A slice that stands still

The place says once why it stands and since when, and the next write that moves it takes the reason away.
A log hole and a sign of loss in the mailboxes are such causes, both told as `loss_look`.

## A mailbox that names a lower number than the session's own copy

The slice sees this in a refusal, or in a new owner's first read, and `Dependencies.OwnCopies` judges the own copy.
A copy that has ended by its age, or is damaged, gives no gap: the next copy names it as the one before and is written on the lower number.
A copy that stands means a leader that lags or searches wrongly, so the slice repeats the write on the own number once the leader names it.
A copy above the end of the mailbox stream stops every copy of the slice until the stream reaches it.
A sign of loss stops every copy for good, and the recovery from it is not part of this package.
Until the own copy is judged its session waits alone, and it falls behind when no judgement comes.
A newest copy that cannot be read does the same.

## Hold points

`hold_natslive.go` gives the live tests a stop before a copy write, after a copy write, after a passed list, before the read of a newest copy and before each message of the mailbox reading.
Only builds with the tag `natslive` contain them.
