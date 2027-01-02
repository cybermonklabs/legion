# The judgement of a noted sign of a loss

A slice that finds a confirmed sign of a loss notes it at `sign.<slice>`, and every slice stops.
This package says which store such a note is about, and whether what one server shows proves the noted message.

## Boundaries

The package is pure: it reads no server, writes nothing and has no NATS dependency.
`envoy-infra fanout sign` reads the servers, decides over all their answers and removes the note.
The service writes the notes, and uses this package for the sum alone.

## Invariants

- A note under an earlier store identity counts for nothing, and only a session copy that is newer than the note and names neither of its identities proves one earlier.
  Where nothing proves it, the store is `Unsettled`, and the note has to stay.

- A stored time counts in whole milliseconds, as a note holds it, and the server gives finer digits.

- `Right` needs the noted stored time as well as the noted digest.
  A list entry is right by its write id alone, since its noted time can be the one in the session's record, from before the log took it.
  A note that holds a stored time alone is right where the message at its number has that time.
  A mailbox entry is right by its id alone: the answer to a write names no time, so its note holds the writer's own clock.

- The note of a slice's stored place is right only where three things agree: the stored time at its start, the stored time at its number, and the sum between them.
  Start and number are often the same, and the sum then covers no message.
  Where a message above the start has ended by its age, nobody can form the sum again, and the answer is `EndedByAge`.

- `Sum` is the checksum that a place holds as `look_sum`.
  Every program that forms or checks it uses this function.

- A message that is absent has ended by age only below the store's first message and from 71 hours on, the age of the service's `look.Judge`.
  A test holds the two ages together, since `look` depends on NATS and cannot be imported here.

- An answer that proves nothing is `Unknown`, the zero value.
