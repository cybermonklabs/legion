# Wakes and `delivery_ready`

`Notices` holds what one owner of a slice owes to projects' daemons: a wake for each mailbox with unread mail whose session runs nowhere, a wake for each direct message to a session without a list in force, and one `delivery_ready` for each session that came to the new path.
A new owner makes new `Notices`, and ends `Run` of the old ones before it gives the slice up.

## Boundaries

It writes no row and no place, and it reads neither the log nor a mailbox: the slice says what it copied and passed, whom a mailbox's unread mail waits for, and stores what `OweReady` returns.
It logs nothing: `Slice.Failed` gets each failure.

## A session's project

- `Projects` reads the entry `session.<id>` of Legion's agent registry at its stream's leader, and never makes the registry.
- A session has no project only where that leader has no entry for it, or a deleted one; a missing registry, no answer and an entry that cannot be used are failed reads.
- The entry names the project by its token and the list of private projects by its name, so the names are compared as tokens, and a private lane carries the full name.
- The private list comes from the caller's memory, and is asked again at each send, so a project that turns private is never named on a public lane by a later try.

## Wakes

- The first look at a mailbox is 60 seconds after its first unread copy, and the next ones follow every 60 seconds until nothing unread is left.
- A look asks `Slice.End` for the session at the end of the mailbox's chain, and wakes that one, never a replaced one.
- Only where that session is absent and not woken yet, or is present, the look asks `Slice.Unread` at the leaders, which can name a later end; so a woken session costs one read of its presence a minute.
- A session is absent only if its newest presence is over 300 seconds old and the record of the presences' writer proves that a presence would be there.
- That record proves it only if it is at most 90 seconds old and its writer has gone on without a break for 300 seconds; without that proof, or after a failed read, nobody is woken.
- A look reads the project last, once it would wake the session: where the project or the private list is not known, nobody is woken, nothing holds the place, and the next look asks again.
- A wake whose project can no longer be told private or public is dropped, and does not count, so the next look decides anew.
- An absence gives one wake for each mailbox, and a look that does not find the session absent ends the absence.
- A wake of one end of a chain does not count for the next end.
- A public project's wake is two messages with ids of their own: first on `notifications.legion.wake`, which every release of Legion's daemon reads, then on the project's own lane.
- A private project's wake goes to its private lane alone, and the wake of a session without a project to `notifications.legion.wake` alone.
- Where one lane refuses, only that one is tried again, and the wake is done once each lane has accepted it.
- A takeover starts with no memory of the wakes sent, so it can wake a session a second time for one absence.
- `WakeWithoutList` wakes a session for a direct message that it gets no copy of, since it has no list in force: it never had one, its list ended by its age, or it was moved back.
  That wake goes out at once and without a look at the presence, because a session on the old path has none here.
  A session that no project names gets none.
  Where the project, the private list or a lane gives no answer, the wake is tried again for ten minutes and then given up, so that one broken entry of the registry costs no more than that.
  Its id comes from the number and the time of its message, so the stream drops the wake that a new owner sends for the same message again.
- `WakeOwed` comes before the first try of a wake for unread mail, and `WakeDone` once a wake is accepted or dropped, or nothing waits any more, so a caller can hold its place between the two.

## `delivery_ready`

- It goes to the project's own lane alone, the private one of a private project, and for a session without a project to `notifications.legion.wake`, like its wake.
- While the project or the private list is not known, the notice stays owed.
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
- Every read goes to the leader of the presences' stream, and the writer's record is read as `look.StreamLeader` reads single messages.
