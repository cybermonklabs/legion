**The look for another way to the same id and number: there is one, for a session and for the daemon.** It needs your decision, because it meets your condition: the outcomes are kept, and an older receipt ends a second text that nobody read.

**What happens at `f89de0f2210f`:**

1. A session sends text A. The service stores the copy and dies before it writes the outcome. The session hears `unavailable`, `maybe_stored`.
2. The session never repeats A. The holder reads A.
3. The mailbox is lost. The store of the outcomes is whole, but it has no outcome for A.
4. The session sends text B under the same id. It hears `delivered`, and B is stored.
5. The receipt of A comes late and ends B.

**How I know:** the engine's own tests with a service that dies after it stored the copy, in my pod (not on real servers): `TestZZALostMailboxAfterASendWithoutItsOutcome`. A minute pass between the steps changes nothing. If the sender repeats A before the loss, the outcome is written, and B hears `key_taken`.

**What I suggest: a known limit, and a pass.**

- Nothing is left that knows the words of A. That is the same reason as in the limit you accepted for a loss of both stores.
- All of this has to come together: a death between two writes, no repeat of A, a loss of the mailbox, and a receipt still on its way.
- The sender also has to break the rule of ids. `maybe_stored` asks it to repeat A, and an id stands for one message.

**I found no other way.** A mailbox set back to an older copy gets a new identity, and the words are compared whatever the identity. Two senders never share a copy id. An outcome that has passed its 72 hours leaves the same gap, with a receipt that would be 72 hours late.

**For the next change,** a third sentence is wrong: the comment of `Send` in `rolelease/send.go` says that Dispatch takes a taken key for a message that is stored.
