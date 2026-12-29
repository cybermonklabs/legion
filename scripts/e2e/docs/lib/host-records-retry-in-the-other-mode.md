# lib/host-records-retry-in-the-other-mode.ts

`retriedInTheOtherMode` is `handled/retry-in-the-other-mode` of the [relay proof](../host-records-relay.md), on all three hosts, and `retry-in-the-other-mode-by-bridge` for a Legion pane of Claude Code.

While the agent works, a person sends a message and then retries it in the other mode, before the turn ends.
Dispatch's key of a message holds the mode, so the stream takes this Retry, and it reaches the session by the ordinary way.
The schedule runs the two orders, `steer` and then `aside`, and `aside` and then `steer`.

For each it requires:

- the person's own words stand in the conversation once, and the other attempt is one card or nothing, because Dispatch gives a session one attempt of a message in all

- a card never shows the attempt that Dispatch gave the session, since that one stands as the person's line

- both deliveries end with `done`

- after a kill and a restart, both come again and end with `done`, and the conversation has the same rows as before

`retry-in-the-other-mode.jsonl` holds what each delivery had answered while the turn ran, and whether the Retry came as a card.

`shownInEachMode` and `hiddenAndToldOnce` serve `upgrade/legacy-takeover` on Oh My Pi and Codex.
The base release shows one message in each mode.
After the upgrade a person retries each in the other mode.
The Retry must stay hidden, and the person must be told exactly once: one delivery error or one reply, which says that the session had the message before its plugin was updated.
After a restart and another copy of the Retry, that is still the only one.
`hidden-retries.jsonl` holds what the person was told.

`piRetryKilledAtTheRow` is `handled/retry-killed-at-the-row`, on Oh My Pi.
A message in `aside` and its Retry in `steer` wait for the end of the turn, and both attempts are in the journal.
With files, [`host-records-row-freeze.ts`](host-records-row-freeze.md) stops the program at the person's saved line; a record can win that race, so the schedule tries further messages.
With PostgreSQL, the row watcher holds the record behind the committed line, stops the process and removes its trigger before restart.

It does so twice: once with the first attempt given to the session before the Retry is sent, and once with the Retry sent before the first attempt can be accepted.
On PostgreSQL, the latter holds the first acceptance-attempt save until Dispatch has created the Retry, then lets the save continue.

After the restart both attempts must end with `done`, the person's own words must stand once, and the other attempt is one card or nothing.
A copy of each must then change nothing.

`retry-killed-at-the-row.jsonl` says for each kill which attempt Dispatch had given the session, and whether the line had a record.

**Control of the second schedule:** a build in which the line belongs to the newest attempt before it.
Where Dispatch gave the session the first attempt, that one then comes back as a card although it stands as the line.
