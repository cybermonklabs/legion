# lib/host-records-unread-losses.ts

`unreadLosses` lets mail expire unread, for any host that supplies how it stops, starts, handles a message and reads the rows of its conversation.
The `unread-losses` schedule of the [relay proof](../host-records-relay.md) runs it on each host.

After a notice nothing more is told until the session takes its next message or starts again after a stop.
The schedule counts the rows that tell a loss, so a host that only records one fails.

The first three losses happen while the session is stopped and no listener runs, so the listener cannot say whose that mail was:

- The first loss is told, and its notice says that more messages can be lost until then.

- A second loss before the session has taken a message is told once more, at the latest after the message that the session takes next.

- A third loss is told in the same way.
  A host or a listener that stops telling losses after an earlier one fails here.

After the second and the third loss the session takes one more message, and then the number of notices must still be two and three.

The last three losses happen while the session and the listener run.
`holdMail` keeps each message from the session, and the listener's expiry walk reads it before it expires, so the listener knows whose it was:

- The fourth loss is told while the session runs.

- The fifth and the sixth are not told for 15 seconds after each, because the session has taken no message since the fourth notice.
  A listener that tells each loss at once fails here.

- After the next message one more notice covers both, and a further message adds none.
  A listener that forgets the losses that waited fails here, and so does one that tells each of them.

A quiet session can also be told of such mail, so this schedule has no quiet control; `two-losses-quiet-control` has it.
