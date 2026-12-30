# Wakes and `delivery_ready`

`Notices` holds what one owner of a slice owes to projects' daemons: a wake for each session with unread copies that runs nowhere, and one `delivery_ready` for each session that came to the new path.
A new owner makes new `Notices`, and ends `Run` of the old ones before it gives the slice up.

## Boundaries

It writes no row and no place, and it reads neither the log nor a mailbox: the slice says what it copied and passed, and stores what `OweReady` returns.
It asks the slice for a session's project and its privacy at each send, so a project that turns private is never named on a public lane by a later try.
It tells the owner of a marked session through `Marks`, whose implementation writes the answer.
It logs nothing: `Slice.Failed` gets each failure.

## Wakes

- The first look at a session is 60 seconds after its first unread copy, and the next ones follow every 60 seconds until `NothingWaits`.
- A session is absent only if its newest presence is over 300 seconds old and the record of the presences' writer proves that a presence would be there.
- That record proves it only if it is at most 90 seconds old and its writer has gone on without a break for 300 seconds; without that proof, or after a failed read, nobody is woken.
- An absence gives one wake, and a look that does not find the session absent ends the absence.
- A takeover starts with no memory of the wakes sent, so it can wake a session a second time for one absence.
- `Copied` tells the owner of a marked session at once, whatever its presence, and the session gets no wake of its own while the mark stands.
- A copy for a replaced session is daemon input, which wakes neither that session nor its successor and reaches no mark's owner.
- When another session replaces one, the slice calls `NothingWaits` for the replaced one and `Copied` or `TakeUp` for the last one of the chain if inherited mail is unread.
- `WakeOwed` comes before the first try and `WakeDone` once the wake is accepted or nothing waits any more, so a caller can hold its place between the two.

## `delivery_ready`

- `OweReady` returns what the row must hold before the first list passes, also where no border is set, and a later first list replaces an earlier one.
- The notice goes out once the place has passed both that list and a message that the server stored at or after the border; the own clock never counts.
- `ReadyAccepted` comes only after acceptance, and the row loses the notice only then.
- A notice holds no place: a new owner gets it back from the row.

## Sends

- A refused or unanswered send is tried again every 5 seconds under the same message id, so a try that the server stored without an answer is not stored twice.
- A second absence gets a new message id, so the stream does not drop its wake as a repeat of the first.

## Load

- All looks and tries stand in one heap behind one timer, and at most 16 sessions are looked at or sent for at once.
- The looks that fall due together share one read of the writer's record, which comes before their presences.
- Every read goes to the leader of the presences' stream.
