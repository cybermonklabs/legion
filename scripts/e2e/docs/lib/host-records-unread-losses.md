# lib/host-records-unread-losses.ts

`unreadLosses` lets mail expire while no listener runs, for any host that supplies how it stops, starts, handles a message and counts its recorded losses.
The `unread-losses` schedule of the [relay proof](../host-records-relay.md) runs it on each host.

The listener cannot say whose such mail was, so it tells one notice for each position of a session.
The schedule therefore requires three things:

- The first loss is told once, and its notice says that more messages can be lost until the session takes its next one or starts again after a stop.

- A second loss with no handled message between the two brings no notice of its own, since the first one covers it.

- A third loss, after a handled message, is told.
  This is the control: a host or a listener that stops telling losses after the first one fails here.

A quiet session can also be told of such mail, so this schedule has no quiet control; `two-losses-quiet-control` has it.
