# lib/host-records-unread-losses.ts

`unreadLosses` lets mail expire while no listener runs, for any host that supplies how it stops, starts, handles a message and reads the rows of its conversation.
The `unread-losses` schedule of the [relay proof](../host-records-relay.md) runs it on each host.

The listener cannot say whose such mail was, so one notice stands until the session takes its next message or starts again after a stop.
The schedule counts the rows that tell a loss, so a host that only records one fails.
It requires three things:

- The first loss is told, and its notice says that more messages can be lost until then.

- A second loss before the session has taken a message is told once more, at the latest after the message that the session takes next.

- A third loss is told in the same way.
  A host or a listener that stops telling losses after an earlier one fails here.

After the second and the third loss the session takes one more message, and then the number of notices must still be two and three.

A quiet session can also be told of such mail, so this schedule has no quiet control; `two-losses-quiet-control` has it.
