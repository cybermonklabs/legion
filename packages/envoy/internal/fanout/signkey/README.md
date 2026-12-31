# The judgement of a noted sign of a loss

A slice that finds a confirmed sign of a loss notes it at `sign.<slice>`, and every slice stops.
This package says which store such a note is about, and whether what one server shows proves the noted message.

## Boundaries

The package is pure: it reads no server, writes nothing and has no NATS dependency.
`envoy-infra fanout sign` reads the servers, decides over all their answers and removes the note.
The service writes the notes and does not use this package.

## Invariants

- A note under an earlier store identity counts for nothing, and only a session copy that is newer than the note and names neither of its identities proves one earlier.
  Where nothing proves it, the store is `Unsettled`, and the note has to stay.

- `Right` needs the noted stored time as well as the noted digest or writer id.

- A message that is absent has ended by age only below the store's first message and from 71 hours on, the age of the service's `look.Judge`.
  A test holds the two ages together, since `look` depends on NATS and cannot be imported here.

- An answer that proves nothing is `Unknown`, the zero value.
