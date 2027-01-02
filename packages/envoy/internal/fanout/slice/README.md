# The loop of one slice

`Take(ctx, cfg, takeover)` claims a slice and reads what its new owner starts from.
`New(cfg, dependencies).Run(ctx, start)` runs that slice for that one claim.
It reads the log in order, asks `route` who gets each message, sends each copy through `copywrite`, stores each session's row and moves the slice's place through `state`.
`Run` returns when `ctx` ends, with `ErrGiven` once `StorePlace` has given the slice back, or with `ErrClaimLost`, `ErrStoreChanged`, `ErrRowContradicts` or `state.ErrOwnerNumberLowered`.
After each of the last four the slice needs a new claim and a new `Start`.

## Boundaries

`Take` writes only the loss values, the place after a recovery, a note of a loss sign and why it waits.
`Start` names everything that it read.
The package needs inputs of the session records.
`records` gives `Entries`, `ListOrigin` and `Wakes.Records` in the program.
`Start.Lists` has to hold each name of another slice whose replacement chain can lead into this one, because the loop does not look such a name up.
It also has to hold each name to which a handover of the slice's own sessions leads, since a chain that leads nowhere leaves the mail with the session that handed over.
A handover that the loop itself reads can lead to a name whose list lies below the start, or bring a session of the slice names that led elsewhere at the start.
The loop then asks `History.At` for the session that handed over before it routes the next message, and waits at that message while a store gives no answer.
It does not ask for the successor, whose record already names every session that hands over to it next: with a thousand of them each handover would read all thousand.
A handover that is written again leads nobody anew, so the loop asks nothing.
Where a list, a row or a record stands and cannot be read, the loop goes on, and the session at the end of the chain gets one `chain_not_readable`.
Where that end is not known, the session that handed over gets it.
A record that the server lists and does not return counts as one that cannot be read, since a slice that asked again would wait for good.
The old-log pass hears of each mark through `Dependencies.Marked` and gives the owed copies through `Owed` and `CaughtUp`.
The pass decides its own order and pace.
`Dependencies.Renew` is the owning process's own renewal of the claim.
The log reader is the provisioned durable of the slice, since fan-out makes no consumer.
When another reading sets that durable back, the slice reads its claim before it opens the durable again.

## One goroutine

One goroutine, the core, owns the routing state, the sessions and the frontier, so no lock guards them.
Everything else reaches the core as an event in an unbounded queue.
A callback of the copy writer only appends an event, so it never blocks the writer.
Memory is bounded by the look-ahead: the slice reads at most `Config.Window` log messages above its place.

## A takeover

`Take` claims first, and only then reads the place, the rows and the marks.
After a server's sudden end a store can get its new leader only once the slice has asked for the store's state, and nobody answers that question then.
So a start asks again each second within the time of one request (`logread.AwaitInfo`), and a start that gets no answer names the store in its error.
While the log's settings allow a removal other than by age, it waits, and the place says `settings`.
What a former owner stores between a reading and the claim would stay hidden from the new one.
A place, a mark or a mark's end of the former owner that lands after the claim is refused by the server.
Then `Take` looks at the log and reads the list entries, as "The look at a takeover" says.
While a note of a loss sign stands, it waits, and the place says `sign_note`.
It goes on by itself, and `ErrLossSign` or `ErrLogSettings` says only what it waited for when its context ended.
A row can name a list that `Entries` does not give: then `Take` looks for it at its number in the log.
If it stands nowhere, that is a sign of loss like one at the place, unless it ended by its age or the row names another log or other session records.
If it is a handover, `Take` also asks `History` for the lists of the names to which it leads.
A session record from before the session records came back can name an older list than the log, so `records` takes the newest one that the log or the row names instead.
It does the same for a session whose record is gone, as after a loss of the session records, and for one whose record names only lists under a log that nothing names any more, as after two recoveries in a row.
Such records also lack the name of each session that was replaced since, so mail to it would reach nobody.
Until the read service has compared the lists for the present session records (`done_for` of its duty `lists`), a slice that starts therefore finds the handovers in the log: one pass for each process reads the newest entry of every session, and goes back from there to the lowest place of a slice, or to the lowest mark of a session that is behind where that is lower.
While a slice has yet to start after a recovery, it goes back to the log's start, since that slice can go back further than its place.
After that it reads only the sessions that the duty names in `open`, but it still reads all while that lowest place lies below the log's end at the comparison (`log_last`).
A session that came back leads nowhere by its newest entry, so the comparison leaves no name for it, and mail from before its return still goes by its handover.
A duty whose record cannot be read counts as one that has not compared them.
A list that a session record has only begun counts once the log holds it, since its writer can end before the record names it.
A list that `Entries` cannot read ends nothing: its session gets one `chain_not_readable`.
`Entries` reads the records of all its sessions in one pass (`stores.Pass`): it asks for the state of the session records once before and once after, and once for the sessions that replaced others, or twice where the first answer names none.
Asked for after each record, those answers alone would hold up a slice of thousands of sessions for more than ten seconds, since the servers give them one at a time.
Where the store or a connection changed on the way, the whole pass counts for nothing, and the slice reads again.
A slice without a place starts where `look` says, and its place gets a new `began`.
Each owner logs the number at which it begins with the log's last number, how much it read for that and how long each step took (`took_ms`), and its own number once it has first read to the log's end.
A mark of an earlier stay is dropped: the move back began the old side at it, so its mail is settled there.
A gap that it still owes goes on under the new stay.
Each standing mark reaches the old-log pass before the first log message is read, so owed mail goes before later mail.

A copy of the former owner can land as late as 1,180 seconds after the claim, in the mailbox of any session.
So for `Config.Hold` the slice reads the mailbox stream onward from the place, by single reads at its leader.
The slice reads the mailboxes through `copywrite.Mailboxes`, as the copy writer does: an entry that a read does not find is gone only where the stream's leader says so.
Until the hold ends, the mailbox place never passes what the slice has read there.
A copy found this way is compared with the log and gets its row.
The log place does not wait for the hold.

## The first copy and the first row of a session

Before its first copy or row write for a session, an owner reads that session's newest copy once at the leader.
Only then does it judge whether a message is already copied, so a copy that landed late is not written again.
A session that is not quiet reads in its own lane, and quiet sessions read `Config.QuietReads` at a time.
So a live session never waits behind a hundred quiet ones.

A start stores each stored row that its loading changed, also when no mail comes for the session: under another log or mailbox identity, or with a later list.
It begins once the slice copies, or has completed everything that it read, and stores `Config.QuietReads` rows at a time.
These reads have a line of their own, and mail for a quiet session never waits in it.
The stored row's own identities say what is left to do, not the slice's place, so the next start does what a start that ended early has left.
A row whose list entry is 71 hours old waits for the session's next mail or list, since a write of it would tell a session that ended long ago of a lost row.

The same moment decides whether the session's row was lost, by the rules of `look`.
A `row_lost` gap that stands above the newest copy of the stay is not told again, also where a word or a gap with a number was stored after it.
A lost row gives the gap `row_lost` before the session's next copy and before its row.
A former owner's copy that landed first keeps its place below the gap, and the row names that copy's message beside the gap, so the message is not copied again.
Wherever a source message comes from the mailbox, `copywrite.Floor` gives it, since the newest entry can be a gap that names no message, or a word that was written late behind a higher number.
Only a first list that names no earlier writing, beside an empty mailbox, is new and gets no gap.
A list above the place that rests on an entry which the slice never saw gives `list_missing`.
Messages that ended by their age before the slice read them give each session with a list one `stood_still`.
These three gaps hold the log place until they are stored, or until their session's mark is.

## Lists

A list counts from its first-writing number, or from its own where it names none.
Its own number and its write id say which entry it is, and never from where it counts.
An entry whose predecessor is not the one that the slice holds gives `list_chain_broken` before any copy by it, whoever owns the slice.
The same entry written back gives no gap, and the row takes its new number as both of its numbers.
The place passes an entry only after the row names it and each gap that it gives is stored.
A copy keeps the mailbox name and the list number of the list that judged it, also where it waits while a newer list comes.
A list without a project of the one before it gives one `project_removed` word for that project, before any copy by the new list.
A list that had ended by age when the new one came removes nothing.
The row tells of the word only once the mailbox holds it, so a stop in between leaves the word owed.

## Where a session's mail starts

Two kinds of list count from an earlier number: the first one of a session, and the first one of a stay that a move began.
For both, the slice stores a mark at that number, and the old-log pass brings the mail between it and the list.
The place waits until the start is stored, and copies of the session wait with it.

A move starts at the number in its `from`, capped by the bound of each identity part that changed since.
The mark names the message after that number, or the log's first one if that is higher.
The mark comes first, then the row's `from_change` with the list's own number as `from_list_log_seq`, then the first copy.
Only `from_change` says that a start was taken, so a later list of the same stay starts nothing.
A session that comes back later can name its move again.
Its mail then starts as any returning session's, and the note of the move stays.
If the log does not know the identity in `from`, the start is the log's first message, after the gap `before_first_copy`.

A session has a first list also when it comes back after its last one has ended by age, whether or not it ever moved.
For a first list the slice counts the direct mail on the session's five names, and keeps the counts in the mark.
The log's leader reads its last number before it counts, so the slice asks until two answers in a row count the same, and the number of the second is the last one that the counts cover.
They never change, and while a mark holds them the session is owed only its own direct mail from before the list.
What waits lies above the last message that the session's row names, and behind the end of the list entry that the row named before, 72 hours after the log stored that one.
The first list counts from there, but only for the mail on those names.
Its topics count from its own number.
A session for which nothing waits gets no mark.

The mark is stored before the slice searches for these messages, so the place goes on meanwhile.
Until then the row names no later list: the next owner reads a start without a mark again, and the row has to tell it where the session's last list before this one had ended.
Until the search has its answer, the age of what the slice owes counts from the list.
The number in the mark is only the lowest one that can be owed, so it is as old as the log.
A mark that stands already spares the count only where it owes the same stay's mail from below the list.
Each owner that holds such a mark searches once, and compares what it finds with the counts before the pass hears of the mark.
Until then nothing that a pass says of an older mark of the session counts: it neither ends this one nor gives it a new position.
If it finds fewer, it first looks at its own place, since a leader that has lost messages finds fewer too, and another server can still hold them.
A sign of loss stops the slice, and the search is made again once the sign is settled, also where another slice notes the sign while this one looks.
Without one a gap goes before the next copy: `before_first_copy`, or `stood_still` where the session has copies already.
It names the number below the next message that stands.
The mark stands until the gap is stored, also where none of the counted messages stands any more.
Then the mark rises to that one.
Once the last of them is served, the mark is written without the counts, and the list counts from its own number.
Where the log was recovered and the counts go past what it has kept, the gap is `stood_still`, since other messages can stand where counted ones were lost.

The log's leader goes through each block of the log between two messages of a name, and a search goes on there after fan-out has given it up.
So a process has one search under way at a time, and each has 5 minutes.
One that gets no answer, also because its connection ended, keeps its place until they are over.
The session's next one goes out only on a connection that still has 5 minutes, and goes on from what was found.
Until one has its answer the session waits, and no try gives its mail up.
A name's newest message comes from an index, and up to 100 messages from the list on are read one by one where the newest lies within 10,000 numbers of it.
Those need no search.

A return can find older mail still in line, because the mailboxes refused it from before the end of the list.
Then its mark stays as it is, and the list in it does not end by its age while that mail is owed.
So the session gets what was in line, then all that came by that list until it returned, also on its topics, and after the gap `list_chain_broken` what comes by the new one.
Once a pass has caught up, the list ends by its age as any other, so a session that stays away gets nothing more on its topics.
Where such copies wait without a mark, the start waits until they are stored, and then finds that mail too.

A subagent's message that is read before its parent's first list is only noted in the row, with its number and time.
That list then gives `subagent_mail_before_list` before the first copy.
The subagent's messages from before the list are told and not copied, also where direct mail waited for the same list.
The list at which the slice takes the start of a move gives none: the old way delivered the messages from before the move's number, and the start copies those from it on.
A session that comes back later can name its move again, and that list gives the gap, since nothing copied what its subagents got in between.
This gap and its row name no log number, so it hides no direct mail that waited longer.

## The two places

The log place is the end of the completed prefix of the log.
A message is complete when each recipient has its copy and its row, or a stored mark.
A list entry is complete when the session's row names it.
The mailbox place never passes a copy without an answer, a copy whose row is not stored, or a copy of a message above the start of the look.
An ended copy that can still land keeps holding the mailbox place until a later copy of that session is stored or its mark ends.
The place is written at most once in each `Config.PlaceEvery` while it moves.
With nothing left to read it is written again after `Config.EmptyEvery`, with `empty_at` from the log leader's clock.

Beside the log place, the place stores the start of the next look: `look_seq`, `look_at` and a sum over the messages from there to the log place.
Only a good look under a lead of at least a minute raises the start, and only to what every session of the slice has got, or has in its mark.
A mark above the start goes back to the message after the start when the slice is taken, before the place moves.

No write of the place, for whatever reason, comes before each of these:

- The eight places' times were read within the last hour, and each gap that they ask for is answered or stored in a mark.
- The last good look began no more than 30 minutes ago; a new owner counts them from the place's last write.
- Where the message above the start is older than 30 minutes or has ended, or the place was lost, a good look under the present lead has succeeded.

Both clocks of the process count, and the later one decides.

## Copies and rows

The core gives the copy writer one copy of a session at a time and keeps the later ones itself.
The writer takes no number from `Known` or `Recover` while a copy of the session has no result, which can be one of an earlier run of the slice in the same process.
The slice then sends that session nothing and calls `Known` again after a pause, and `Recover` after it has judged the session's own copy once more.
Nothing is written behind a later stay, so what an earlier stay owed is skipped once the row names a copy of a later one of the same log.
The slice does not check whether such a message has its own copy.
A row of an earlier stay covers nothing that a later one owes.
A row is never written before the copy that it names is answered.
A row that its stored form refuses is logged as an error and not sent: it waits for the session's next change, and the log place waits with it.
A message whose own copy stands under an earlier identity of the log is served by it, and the row names that copy with the present identity.
A row's log number and its time come from one entry.
A copy gives its own number and `log_time`.
A gap of the same stay and log that names a higher number gives that number, and its own stored time as `gap_at`; every other gap of them leaves both as they are.
A gap of another stay or log gives no number.
A number from a gap covers only a message that the log stored no later than `gap_at`, since a later message stands at a number that is used again.
A row says what the mailbox holds up to its newest copy: after a `project_removed` word that was written late it names that word's entry and keeps the higher log number before it.

A message counts as served only by its own copy, by a gap that names it, or by a gap whose number covers it.
A later number of the session proves nothing of an earlier message.
So the slice reads the session's mailbox down to the first message that it can still owe, and keeps what each entry there names.
Each of these reads has its own limit and the way down as a whole has none, so a long mailbox takes longer and still comes to its end.
A copy under an earlier log identity serves its message where the number and the stored time are the same; another time at that number is no sign of loss.
Where a later entry of the stay stands and the message has no copy, the session gets one `copy_missing` in the message's place.
It also gets one for a message of which no copy can be made, whether it is behind or not; a forged message and a withheld one give none.
`Counts.Forged` counts each forged message by its reason, and the slice logs at most one line a minute, with the number, the subject and the reason of the newest one and never its text.
All eight slices read every message, so only the slice whose number is the message's number modulo eight counts it, and the sum over the slices is the number of forged messages.
A refused gap leaves its message owed, and the message is judged again.
Changes that wait for a row join its next write, and `Steps` still lists each copy number between.

## A row that is not the one the slice stored

After a refused or unanswered row write the slice reads the row, the owner and both store identities at their leaders.
An older or missing row is counted, logged and written back whole from memory, on the revision just read.
No field of an older row is taken over.
A row with a later copy is a former owner's late write: the slice takes its number and source message, keeps its own list, and writes the row again.
Any other row ends `Run` with `ErrRowContradicts`.

## Sessions that are behind

A copy that the mailboxes refuse puts its session behind at once.
A full mailbox store therefore stops no slice, and a session without mail stays untouched.
A copy that is slow, or that the copy writer still repeats for want of an answer, puts its session behind when the slice has read its whole look-ahead.
The mark names the first message whose copy is not stored, and the list that counts there.
A mark's number never moves without its list.
Where the slice does not know the list that counts at the new number, a lowered mark goes no lower than its own list counts, and a raised one names the next list that the slice knows, from which the pass finds the one that counts.
The place passes that message only after the mark is stored.
Later mail of the session is not copied live, since the mark owes it.
When owed copies fail, the pass hears of the same mark again and starts again from it.
The slice waits `Config.RetryEvery` after each failed copy of a session before it writes the next one, since the copy writer gives a refusal back at once.
The mark ends only after the last owed copy and its row are stored, and after the gap that it owes is answered.
A `stood_still` gap that the mailbox refuses stays owed in `owes_since` of the session's mark; each later write of the mark keeps it, and the session gets it before its next copy.
A `row_lost` or `list_missing` that the mailbox refuses becomes such a debt too, and the session then gets it as `stood_still`.
A mark write or end without an answer is repeated only after the claim is renewed.
Where the store refuses a place, a mark or the note of a loss, the slice reads its claim before its next owner write, and never while one is open.
`Runner.Standing` gives the stored marks and the end of the completed prefix to a caller on another goroutine.

## Wakes

`Dependencies.Wakes` lets the slice wake absent sessions through `notice`, which has the rules for when and on which lane.
The slice tells it each newest copy of a mailbox whose row is stored, and at the start the newest copy of each mailbox that is younger than the mailboxes' 72 hours.
Mail is unread while an entry stands above what the session or its successors have handled, by the session records at their leader.
An entry above it that the leader never gives out counts as unread, and so does one that names no earlier entry before it, because nobody can say what stands below.
A gap wakes nobody, and a daemon's instruction wakes only a session that no other one has replaced.
The session to wake is the end of the chain by the newest records, since the slice's own lists can be behind.
From the first try of a wake until its lanes have accepted it, the message of its copy holds the log place, if the place has not passed it yet.
A new owner takes up every unread copy, so a wake is never lost with the place above it.
A session whose presence, record or project is not known is not woken, and holds nothing; neither does a wake whose project can no longer be told private or public.
`Wakes.Project` reads a session's project, as `notice.Projects` does, and `Wakes.PrivateProjects` must answer from memory, because a wake that holds the place asks it at each try.
The first list of a session puts `ready_owed` into its row, which goes once `delivery_ready` is accepted or the session has moved back.

## Who follows a topic

`Runner.Listed` and `Runner.Followers` answer from another goroutine at once, from the lists that decide copies.
`Followers` names the slice's own sessions, each with the topics of its list that match, as the index of `route` names them: so an answer costs nothing for the rest of a long list.
The lists stand from the moment that the slice has loaded them, and `Listed` is true once they stand at the place that the slice took over.
A session whose list could not be read at the start, or is still to be found in the log, is not named, and the reading says that it is unresolved.
It is settled by the session's next entry.

## What the slice owes

`Runner.Owing` gives the last message read, the oldest one owed and the oldest one that is late, for `metrics` to make ages of.
A message at or below the written place is owed by a mark alone, also while the slice reads it again after a takeover.
Late are copies in the queue and copies that wait for the private list, by an open copy or by the reason of a mark.
A session that a new list or a move starts, a gap and an owed wake hold the place, and do not count as late.
Before a Runner runs, `Takeover.Waits` hears the same from `Take`, with the cause for which it waits.

## Gaps for a loss that nobody saw

A place that nobody wrote for 24 hours can hide a loss, whichever slice it belongs to, and so can one that is missing.
Then each session of this slice with a list gets `stood_still`, at the start and again in a slice that runs.
Mail that ended by its age above the start gives the same gap, also where it ended below the log place.
Two causes give one gap with the earlier `since`.
A standing gap spares its session only by `look.Spares`.
For that, and for the ids that stand, the mailbox of a session that is owed this gap is read down to the time of the gap's `since`, also below mail that was served.
Where a gap with the same id stands and does not spare the session, the new one begins a millisecond earlier: the copy writer counts a standing id as written.

## A slice that stands still

While the place's own message or the start shows a sign, or a gap is owed for an old place, the place says nothing, since each write would make it look young.
The place says once why it stands and since when, and the next write that moves it takes the reason away.
`sign_note` stands for a note of any slice under the present identities, and `loss_look` for a look that has no answer, a hole that is not settled, or a copy number above the mailboxes.

## The next connections, a stand and the end

`Move` has the claim renewed before the next write of a place, a mark or a sign, since a write of the old connections can still land.
A copy that waits over `Move` was judged on connections that the slice no longer has, so its message is judged again when its turn comes.
The list and the chain stay those of the message's place in the log, and the private list is the one that the new connections have read.
The message then goes out whole or cut, is left out, or waits for that list, as a new message does.
No `project_removed` word comes of it, since only a list takes a project away.
A gap and a `project_removed` word go out as they are, and waiting mail of the old log is asked of its pass again.
`Stand` stores the given stop once at the stored positions, and then the slice sends nothing until the next `Move`.
It reads on meanwhile, up to its look-ahead.
`Stand`, `Move` and a sign of loss take back what waits in the copy writer's queue.
A copy that the writer is already writing stays there until it has its result.
`Settle` ends both readings and returns when no write is open, or when its context ends.
`StorePlace` then looks once more and stores the place, and the log place covers only what is stored.
A look that takes more than half of the given time is not waited for: the older place stays, and the next owner reads more.
The mailbox place keeps the hold for a former owner's late copies.
A `StorePlace` without an answer lets the slice read on, and what an older reading still brings is dropped.

## Identities

Every log and mailbox identity here is `<envoy_stream_id>.<loss value>`.
`Take` draws a missing loss value only for empty mailboxes, or for a recovery that the stream's metadata names.
Beside copies it adopts the value that the newest copy of the present stream names.
Nothing of the mailboxes then counts as proven, and of the log only what "The draw of a loss value" proves.
After a recovery the place keeps the lower one of its stored mailbox number and the last one that the loss value has proved.
A value counts only once it reads back at the bucket's leader.
A number of an earlier identity means something only through `look.Ancestry`.
A row of an earlier log comes under the present one as a whole, with the mailbox changed or not:

- A log number above the last one that both logs have becomes that one, the row counts as a gap, and its time is the gap's own or else that of the newest entry.
- The removal's number is lowered to the same limit, and where the log is read again from a lower number, to that one.
- The note of a move's start goes if its list's number is above the lower of the two, since that list can be written back at another number and the messages before it are then owed.
- Under an unknown log the row keeps no number and no note.

A mark of an unknown log stands at the log's first message: after two recoveries nothing says where that session's mail begins, and the pass judges each message by the session's own copies.
Before that mail the session gets `stood_still`, unless the message at the mark is as new as the log's first one, since the log then still holds everything from the mark on.

## Signs of loss

Once in each `Config.PlaceEvery` the slice reads every slice's note, looks at the message at its place, and compares numbers that it has read with the log.
The start of the look moves only to where the slice stood before such a look.
Under the lead of the last good look, the newest number read is enough, since no lead gives a number twice.
Under another lead, the look compares each number from the newest one of the last good look on.
It takes the numbers that it compares after the leader has told its age, since a message that arrives during a slow look can still come from the leader before.
A look in a lead's first minute is no good one: it lets the place move over new mail alone, and the next look compares the same numbers again.
A number counts as read whatever it was read for: new mail, the pass of a session that is behind, the comparison at the takeover, or a late copy.
Two times for one number are both compared.

A confirmed sign is noted in the bucket, and every slice then copies nothing and moves no place until the notes are gone.
While a note stands, each owner still compares the late copies that it finds, and writes its note for a message that is older than each one noted.

A hole of the log is settled by a look at the place, or by the leader, which can give the missing message out a moment later.
The slice asks for it again each `Config.RetryEvery` and goes on there without a takeover.

## The look at a takeover

Before its first write of a copy, a row, a mark or a place, a new owner compares the log with each number that the stores name.
These are the messages at the start of its look and at its place, each copy and each `copy_missing` gap of its sessions above the mailbox place, and the numbers of rows, marks and lists above the log place.
A copy counts whatever its own log number is, since the place can have passed that number after the loss.
The stored sum has to fit the messages between the start and the place, as long as each of them still stands, also where the start's own message has ended.
A sum that misses ends the claim, and the slice is taken again, where only the slice's own reading was wrong.
Below the start the owner reads only the numbers that copies and gaps name.
Numbers of rows, marks and lists at or below the place need no comparison: while those messages are the right ones, each lower one is right too.
Where the place is lost, the owner compares what each session's newest entry names instead.

A read of the mailboxes without an answer is repeated, and the owner waits.
An entry that the leader does not give out in twenty tries, a tenth of a second apart, counts as missing, also where the leader lists it.
An entry whose header cannot be parsed counts as missing at once, since another read gives the same header.
The slice logs it as an error, counts it in `Counts.MissingCopies` and goes on.
A number above the leader's last one is no answer, since a leader that is behind can still get that entry, and the slice asks again.

Until the place has reached the last number that the log's loss value has proved, each takeover compares that number too, and the first one before it writes the place.

## The draw of a loss value

After a recovery, `loss.log.through` is the last number below the first loss, less ten minutes.
The first loss is the earliest time of a note, or the time of the store's last entry where no note stands, and no later than the message at any slice's place.
A place without a message, or a recovery without that time, proves nothing, and `through` is 0.

A lost `loss.log` key is rebuilt with the value that the newest copy names.
While the leader lists an entry above that copy and does not give it out, no lost key is rebuilt, and `Take` ends with `ErrLossUnproven`.
Before that, the owner compares the highest number that the eight places name under this value.
The same message there gives `through` and `at`.
`before` is the value that the newest copy of the mailboxes before the recovery names, and only where the mailboxes alone were recovered: that copy names the log's present stream, and the present value is the one that new mailboxes give the log.
Without such a copy `before` is empty, and the proven number stands all the same.
Another message or none means that the log has lost its end since, so the key gets a new value, and the next owner keeps it although the newest copy still names the one before.
A message that has ended by its age gives `through` 0.
The note names the message by the digest that `signkey` compares.
A new owner that never held the message at its place writes its stored time alone.
A hole of the log is judged by the same look: mail that ended by its age gives `stood_still`, and a hole inside the log waits.
`Runner.Lost` takes the same report from the old-log pass for one session's mark.

Where the mailboxes alone have a new identity, the log gets a new loss value as well, although it lost nothing.
Each position in the log then belongs to an earlier identity, and that sends the slices back to the messages whose copies are gone.
The log keeps its `envoy_stream_id`, and `loss.log.through` is its last number.
This value is a hash of the value before it and of the mailboxes' identity, so each owner finds the same one and no second one is drawn.
`Take` writes it before the mailboxes' value and reads the two keys in the other order, so nobody sees the mailboxes' new value without it.
Before that, `Take` looks whether the log lost messages too.
It did where a note of it stands, and where the log no longer holds the same message at `loss.log.through`, at a number of one of the eight places, or at one that the newest 100 copies name.
Those copies are looked for among the newest 4,000 entries of the mailboxes.
Each of these numbers is compared by itself where it was stored under the log's present identity, and a message that has ended by its age is no sign.
Then `Take` leaves a note and draws neither value until the log has its own new identity, since a new value would end the note.

## A recovery

After a recovery of both stores or of the mailboxes alone, both loss values are drawn, each with the last number that is proven under the value before.
A slice sees such a recovery in each look and in each round of a wait, also while a note stands, and ends with `ErrStoreChanged`, so that its service takes it again.
The slice goes on from the lowest of its own place, the log's proven number and the last message before the mailboxes' proven time.
If it was behind when the mailboxes lost their end, it goes back further, since the lost copies were of messages from long before that time.
Its newest 100 copies in the mailboxes' proven part say so: where the one of the highest log number was stored more than `LossMargin` after its message, the slice starts with that message, since another session can have lost a copy of it.
A copy of an unknown log counts there as one of the log's first message.
Only the newest 4,000 entries of that part are looked through for them.
A slice without a copy there, or with an up-to-date one, keeps the other three numbers, so one with little mail does not read a day of the log again.
One place write stores that point under the new identities, before any copy.
A row's copy numbers are read anew from the mailbox, and a mark's position goes through `look.Ancestry.Owed`.
A copy from before the mailboxes' recovery no longer says that the start of its session's mail was copied, since the copies behind it can be gone.
`History` gives the list of a session whose row names only lists above that point.
Where `Entries` lacks the list entry that a row names under the present log, `Take` reads it from the log.

## A mailbox that names a lower number than the session's own copy

The slice sees this in a refusal, or in a new owner's first read, and `Dependencies.OwnCopies` judges the own copy.
A copy that has ended by its age gives no gap: the next copy names it as the one before and is written on the lower number.
A damaged copy gives its session the gap `row_lost` first, and stops nothing else.
A copy that stands means a leader that lags or searches wrongly, so the slice repeats the write on the own number once the leader names it.
A copy above the end of the mailbox stream stops every copy of the slice until the stream reaches it.
A sign of loss there is noted like one of the log, and the copy is judged again once the notes are gone.
Until the own copy is judged its session waits alone, and it falls behind when no judgement comes.

## A copy that stands and that nobody can read

The leader lists such an entry and does not give it out, or its header cannot be parsed.
Its session goes on behind it: the next copy is written on that entry's number, and the gap `row_lost` tells the session to look again at everything since the mailboxes' limit of age.
Where only a refused write shows an entry that the leader does not give out, that write's copy stands before the gap.
The same gap tells of a damaged entry below the newest one, which the slice meets on its way down the mailbox, and one gap tells of all that it meets on one way.
The next owner meets them again and tells nothing where a gap that it has read above them, in the same mailbox, begins as long before its own writing as the mailboxes keep an entry.
An entry that is gone and not damaged stays with the rule of `copy_missing`.

## Hold points

`hold_natslive.go` gives the live tests a stop before a copy write, after a copy write, after a passed list, before the read of a newest copy, before each message of the mailbox reading, after the count of a new session's waiting mail, before the comparison with it and before each message of the log is handed to the slice.
Only builds with the tag `natslive` contain them.
