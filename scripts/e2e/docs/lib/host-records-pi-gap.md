# lib/host-records-pi-gap.ts

`toldOnReturn` is `gap/told-on-return` of the [relay proof](../host-records-relay.md), on Oh My Pi and with the listener of the head.
It needs no listener that names a lost message by its key; the `expiry` schedules need one.

A session handles a message and is stopped.
Then its mail is lost in one of two ways:

- `recreated`: the stream is deleted and made again with the same settings

- `purged`: three messages are stored for the session, and the stream is emptied

When the session comes back, the agent must be told once, and one more restart must not tell it again.
Mail after the loss must still arrive.
The plugin of the base release takes the same steps first, and `told-on-return.jsonl` holds the counts of both builds.

**Control:** a build that shows no notice.
The schedule then fails while it waits for the first one.
