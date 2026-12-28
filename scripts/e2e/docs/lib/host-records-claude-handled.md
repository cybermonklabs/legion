# lib/host-records-claude-handled.ts

Claude Code message-handling schedules called by `Scenarios` in the [relay proof](../host-records-relay.md), and three of them in the [pod proof](../host-records-pod-kind.md).
Each exported runner takes the shared scenario context and a started host.
They have no separate host, provider or record store.
`offers` waits until the listener lists the session as one that takes a person's messages in a mode, since Dispatch refuses a message in any other.

`messageKinds` kills session messages, topic posts, steer messages and asides at `findRow`, after row confirmation and after the completion append.
It checks the relay subject for topic posts, the person UUID saved for steer and aside input, and one row after recovery and new-sequence repeats.

In a pod the first four `handled` schedules kill session messages and a person's messages, so there it kills topic posts only.

`sideQuestion` uses a session with a connected mod: a terminal locally, and the Legion pane in a pod.
It cuts a question before its model request, while the model answers, after Dispatch has the answer but before the record, and after the record but before relay settlement.
Each of these questions waits until a card has shown, because only a connected mod shows one, and the registry can still hold the offer of the process before.
The model request count, scratch Dispatch reply count and host completion show whether a repeat ran, answered or recorded the question again.
The model request count reads only the last part of a prompt, because a start puts the messages of the last 72 hours before it.
A question cut before its record is passed over on restart and creates no conversation card.
A second question with the same words is a positive control for both counts.

`twoRoutes` sends one event through its topic and the session's direct subject in both orders, and while the first copy waits behind a busy turn.
The same words under two event IDs show twice in the control.
`manyRecords` appends 20,001 valid completion records while the host is stopped and hides the old card's identity and marks from its transcript row.
The retained old record suppresses its repeat; removing that one record makes the original event show again.

`laterAttempts` ages three handled messages of a person while the host is stopped, their conversation lines and their records, by 71 hours, 73 hours and one hour.
Dispatch creates a Retry of each message, and the host also gets that attempt's frame directly, because the stream could drop it as a repeat.
The 71-hour attempt stays suppressed, while the 73-hour attempt shows as a card.
The third Retry has an event id and a deduplication key of its own, so it is a message of its own and shows after one hour.
Each row of a message, the person's own and the card, must carry an input UUID that one of its attempts saved, and no attempt may have saved another.
Each attempt then comes again, before and after a restart, and adds no row.

`streamRestored` takes JetStream's own backup while one frame is unanswered, handles four later messages, stops the host and the listener, and restores that backup.
A new message must then reuse the sequence of a handled one and still show, and every handled message must stay in one row when it comes again.
Four are needed, because a start puts messages of its own on the stream.

All schedules retain normal host captures, relay frames, records and event boundaries.
Expected control results are in `negative-controls.jsonl`, with side-question, later-attempt and stream-restore evidence in their named files.
