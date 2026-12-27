# lib/host-records-terminal.ts

Terminal attribution and source-authority schedules selected through `Scenarios` in the [relay proof](../host-records-relay.md).
The [pod proof](../host-records-pod-kind.md) does not select these local-only rows.
Each function receives the scenario context and an already-started host.

`terminalRetained` exercises idle delivery, a busy terminal note and the composer after Stop.
It requires UUID-bound before-next and after-next production events, durable person attribution before the kill, and one row after resume and an ordinary repeat.
Its turn watcher is stopped in `finally`.

`sourceCollisions` varies sender, words and source while reusing event identifiers and keys.
Only the exact session-mail identity may be suppressed as a repeat.
`originCollision` publishes session-origin mail with a predicted scratch Dispatch event ID before the genuine event, and tests the reverse order too.
The genuine Dispatch event must remain distinct from the session-origin publication, while the same genuine event arriving through another route stays suppressed.
The sequence read and all publications use only the isolated proof stack.
