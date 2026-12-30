# lib/host-records-relay-wire.ts

`Relay` publishes test mail and observes the real relay in the [local proof](../host-records-relay.md) and [pod proof](../host-records-pod-kind.md).
`Relay.open(rig, evidence)` connects to `rig.localNats` and subscribes to delivery, reply and host-frame subjects.
It records deliveries and replies, matching answers only to reply subjects seen in a delivery.
It subscribes to `_INBOX.*.*.>`, which reaches the listener's reply subjects (`_INBOX.<id>.<session>.<token>`, or one token more), and never to `_INBOX.>`.
That wider subject also covers the inbox of a consumer pull, and NATS keeps an ended pull's request for as long as anything listens there.
After a host's restart the next message then goes to that request, and the session gets it only after the consumer's 60-second ack wait.
It does not implement the listener or host's settlement rules.

`agent`, `person`, `retryPerson`, `messageThread`, `commandOutcome` and `interrupt` call the isolated listener or scratch Dispatch APIs.
`assertRecordedFirst` compares the end of a record with the size that the records' file had when the session's `done` came, so a host that answers before it writes fails; a session whose records are in the session database is not compared.
`offers` waits until the listener lists the session as one that takes a person's messages in a mode, since Dispatch refuses a message in any other.
`person` waits for that first, and fails with Dispatch's reason when Dispatch did not send the message.
`repliesTo` gives the words of every answer in a message's thread, also of one below another answer, so a second answer cannot hide.
`commandOutcome` reads the list of what people wrote to the session, because a message's own thread does not hold a command's result.
`heldTurn` answers the turn whose request the model holds: the newest running turn once no other turn frame has come for 1 s, since a start can run turns of its own first.
It counts only frames since the host's last launch, because a killed process never reports the end of its turn.
HTTP requests have a 30-second deadline; the shared `post` and `get` methods retain status and body evidence.
`ensureIssue` and `commentIssue` create the scratch project and issue traffic used by schedules.
`watchTurns` sends control watches until its returned stop function is called.
`observeReceipts` hands every delivery, reply and host frame to one observer until its returned stop function is called.
`Relay` then keeps and records none of them, so the [receipt replay](host-records-receipt-workload.md) writes its own evidence.

`publish` stores a fresh envelope in JetStream; `replay` republishes the same envelope at a new sequence as an ordinary repeat.
`replay` returns once the session has settled the copy from that sequence, because after a restart the listener brings the first copy again at the same time.
`settled` waits for any copy that came since a place in `deliveries`, so a schedule that kills a host can wait for that second copy.
`deliverDirectly` sends a relay-shaped frame to the host with an independent reply inbox and caller-selectable stream metadata.
Its reply subject names the session, because a session that connects with a broker token may answer only on `_INBOX.*.<session>.>`.
This direct path tests host decisions that stream or listener deduplication could otherwise conceal; it is not operator replay.
`laterAttempt` builds a Retry's frame as the listener stores it once its 72-hour duplicate window has passed: the same dedupe key under a new event id.
Within that window the listener answers the send with the first event and stores nothing.
Unless the caller names another stream, the frame names the stream `direct-host-delivery`, so its high sequence never becomes a position in the real stream.
The host therefore tells its agent, correctly, that the stream was recreated, and that notice in a transcript is no fault.
`redeliver` sends a delivery to its session once more with the stream, sequence and time of its first copy, so that notice does not come.
`expireStreamThrough` lets mail expire as production does.
It keeps the stream's retention just above the age of the next message that the listener's expiry walk has not read, until the walk's saved place has passed the given sequence.
Then it sets the retention to the age of that message, so that it dies and younger mail stays, and the original settings come back in `finally`.
A shorter life at the end would also take younger mail unread, such as the wake report that the listener stores ten seconds after a send that nobody answered.
The walk reads a message at two thirds of its life, so the retention during the walk must stay below one and a half times the age of the next message.
Mail that expires unread is told to every session placed before it, so a shorter way would warn the quiet control too.
`expireUnread` takes that shorter way, for the schedule that stops the listener first.
Shortening retention affects the isolated stream, not only the message whose sequence the caller supplies.
`holdMail` pauses the JetStream consumers of one session's own mail, for at most ten minutes, and returns the call that releases them.
The session stays registered and reachable meanwhile, so a Stop still arrives while a message waits in Envoy.
`storedMail` waits until the newest message to the session in the stream holds the given words.
`deleteInterestRow` purges only the named session's fixture interest row.

`delivery` waits for the observed frame, `done` requires a `done` reply and rejects `nak`, and `assertHeld` rejects either settled answer.
The listener sends a message again while no host answers it, so `answered` finds the copy that got `done`, whichever it is.
Subscription errors fail subsequent waits.
`close()` flushes and closes the proof's NATS connection.
