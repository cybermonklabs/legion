# Old-log passes

This package gives the sessions of one slice that are behind the mail that the old log owes them, beside the slice's main reading.
A `Pass` serves one slice through the slice's old-log reader, for one claim.

## Boundaries

The pass reads the log, judges each message through `route`, and hands copies to the slice.
It writes no store: the slice stores the copies, the rows and the marks, on its own claim and through its own copy writer.
So an old-log copy waits for the same quiet brake as any other, and the slice skips a copy that the session already has.
The slice also carries a mark over from an earlier log identity and answers for lost mail, in its `Lost`.
The `Stores` from which a `Walker` finds the lists that counted at an old number are the caller's.
A pass leaves the list fields of rows alone.
`Run` ends with `logread.ErrSetBack` when another process set the reader back, and the caller checks its claim before it runs the pass again.
It ends with `ErrLogChanged` when the reader gives a message of another log than `Config.LogID` names, and the slice then needs a new claim.

## Who calls what

- `Join` is made for the slice's `Marked` call. It runs on the slice's goroutine and does not block.
- `Run` calls `Read` for each message that the pass reads, before any copy of it, so that the slice compares its number and time with the log again. `Read` does not block.
- `Run` calls `CaughtUp` on its own goroutine, and `RewriteBehind` on a second one, so a slow mark write holds up no reading.
- A third one reads new sessions' own mail. It and `Run`'s own goroutine both judge, and both call `Read`, `Owed`, `Lost` and `History.At`. No session is with both at one time.
- The slice calls `done` on its goroutine once per handed message.
- `Values` can be read from any goroutine.

## Invariants

- One pass runs at a time. It starts at the session whose turn is next: the one that has waited longest since its last turn, and among equals the one with the lowest mark.
- A session joins a pass when its mail starts at the pass's next number or at most 10,000 above it. Any other session waits until the pass ends and then gets its own.
- A pass gives way where a session waits that is too far above it to join and whose mail starts within 10,000 of its own first list, since that one needs little of the log. It does so only behind a block that it has read, so a row of such sessions cannot hold it at one place. Its sessions then wait behind that one and go on where they stood.
- A session that had a turn and comes back goes behind those that still wait for one, so a mailbox that refuses again and again keeps no other session from its turn, and gets its own each time the older ones have had theirs.
- A message is routed under the log's complete identity, as on the main reading, so one without an id of its own gets the same message id from both.
- Each message is judged at its own log number, by the lists that counted there. The rights are asked at that time and never taken from the main reading.
- A session with 1,000 copies read and not yet written leaves the pass. It gets a later one from the next number on, once those copies and their rows are stored.
- A session whose rights cannot be read leaves the pass at that message, and the others go on. It comes back at the same message once the list of private projects can be read.
- A mark moves at most once a minute, to the last message whose copies and rows are all stored, with the list that counted there and that message's stored time.
- When the reader is set back, each session leaves the pass as at its limit of unwritten copies. The next `Run` goes on behind the last message that this one has settled for it, also one that was not for it, and with the list that counted there. That position is kept in memory alone, so a new owner of the slice goes on at the stored mark.
- A message that the slice gives back ends the session's turn. A later turn starts again from the mark, and answers to an earlier turn count for nothing.

## A new session's own mail

From before its first list a new session is owed the mail on its own five names, and nothing else.
The pass reads those messages one by one at the log's leader, and nothing of the log between them.
After the last of them the session boards an ordinary pass at the number behind its list, with that list in force, so its topics count from the list on.
A mark that stands at the list or above it owes no such message.
A list that renews an earlier one stands for that one here.

- The pass reads one message of each such session in turn, beside a running pass, so neither waits for the other's end.
- These messages are judged like those of a pass, but by a state of their own, since a later number would put the other sessions' lists in force too early.
- The slice has found the numbers of these messages before the session's `Join`. The pass reads each one and then the log's identity, and takes no message from under another identity. A number without a message is a hole of the log.

## The lists at an old number

`Walker` is the package's `History`, and the only rule for the question which list counted at a number.
It takes a session's list from the mark where that one applies.
That one has no stored time in the pass, so it does not end by its age while the session is owed older mail.
Otherwise it starts from the row's two entries and those of the session record, and goes back from one entry to the one that it names before it, by number and write id.
An entry under an earlier log identity applies only up to the bound that `look.Ancestry` gives.
An entry that stands at the number itself is left to the pass, which reads it next and compares it with the one before.
The other sessions whose chains can lead to this one are found by the same rule, so mail for a replaced session follows the chain of its own number.
So are the names to which the session's own handover leads, since a chain that leads nowhere leaves the mail with the session that handed over.
Where the pass itself reads a handover to a name whose list it does not know, it asks for the lists of the session that handed over.
It does the same where the handover leads to a session of the pass, since the names that the other one had replaced now lead there too.
It does not ask for the successor again, whose record names every session that hands over to it next.
A walk that ends at an entry which ended by its age, or which is not there, gives no list for that name.
The pass then hands over one `chain_not_readable` before the session's first copy, and copies nothing by that name's lists.
A store that gives no answer ends no walk: the session waits, and the pass asks again.
A mark does not say when its list was stored. Where neither the log nor the row tells it, that list counts up to the next one that names it, and without such a next one it has ended.
A mark whose message has ended is moved up to the next one, and can then count from a list above itself.
Where the list that counted in between has ended too, nobody can say which topics the session followed there.
So that later list brings what goes to the session by its name from the mark on, and its topics from its own number on.
A session that comes back after the first list of its move has ended can name the same start again, and its new list counts from its own number.

## The hand-over

The slice says how far it has read, and the pass reads up to that number.
It then calls `CaughtUp` with the last number that it handed over.
The slice compares that with its own number on its own goroutine, where no message can come between.
If the slice has read no further, the session gets its mail live from there; otherwise the pass reads on and asks again.
The pass calls `CaughtUp` only after `Owed` for every message up to that number, so the slice knows the last owed copy before it ends the mark.

## The pace

The hub's budget is 4 old blocks a second, and each of the 8 slices has an eighth of it, however many programs run.
One pass starts a block at most every 2 seconds, and a new `Run` waits those 2 seconds first, so a slice that moves between programs brings no second budget.
A pass's start costs one block, and each further 8 MiB of stored messages costs one more.
A new session's own messages take blocks of the same budget in turn with the running pass: one for the first, and one for each further message more than 1,000 numbers above the last one charged.
A message at most 1,000 numbers below the list costs none, since the log's servers have just given it to every slice, and the pass that the session boards behind its list starts without one.
A message's stored size is taken from its subject, headers and body and the store's own 30 bytes, 34 with headers.
The estimate can miss one block per pass, since a pass can start inside a block, and the reader asks for up to half a block ahead of the pass.

## The late-copy value

`Values.Late` is the stored time of the oldest message that a session may still be owed, so its reader counts the age by the log's clock.
It counts copies in line and waits for unreadable rights.
It leaves out mail that waited for an absent session, unless that session's rights are unreadable, and mail that the mailbox refuses.
