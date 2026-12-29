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

In a running Oh My Pi that does not confirm its writes, a message ends even when its line belongs to the Retry.
So on such a release this schedule cannot show which attempt has the line, and the next one does.

`piRetryKilledAtTheRow` is `handled/retry-killed-at-the-row`, on Oh My Pi.
A message in `aside` and its Retry in `steer` wait for the end of the turn, and both attempts are in the journal.
[`host-records-row-freeze.ts`](host-records-row-freeze.md) stops the program as soon as the person's line is there, and the program is killed and started again.
A record can be faster, so the schedule goes on with further messages until one kill came before the record, and fails when none of 12 did.

After the restart both attempts must end with `done`, the person's own words must stand once, and the Retry is one card or nothing.
A copy of each must then change nothing.

`retry-killed-at-the-row.jsonl` says for each kill whether the line had a record.

**Control of the second schedule:** a build in which the line belongs to the newest attempt before it.
The first attempt then finds no line of its own after the restart, and the words show twice.
