# lib/host-records-retry-in-the-other-mode.ts

`retriedInTheOtherMode` is `handled/retry-in-the-other-mode` of the [relay proof](../host-records-relay.md), on all three hosts, and `retry-in-the-other-mode-by-bridge` for a Legion pane of Claude Code.

While the agent works, a person sends a message and then retries it in the other mode, before the turn ends.
Dispatch's key of a message holds the mode, so the stream takes this Retry, and it reaches the session by the ordinary way.
The schedule runs the two orders, `steer` and then `aside`, and `aside` and then `steer`.

For each it requires:

- the person's own words stand in the conversation once, and the Retry is one card or nothing, because a session takes one attempt of a message in all

- both deliveries end with `done`

- after a kill and a restart, both come again and end with `done`, and the conversation has the same rows as before

`retry-in-the-other-mode.jsonl` holds what each delivery had answered while the turn ran, and whether the Retry came as a card.

**Control:** a build in which the Retry takes the line of the first attempt.
The first delivery then never ends, and the schedule fails while it waits for that `done`.
