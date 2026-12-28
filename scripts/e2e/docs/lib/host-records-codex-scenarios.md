# lib/host-records-codex-scenarios.ts

`openCodexScenarios(context)` prepares the pinned Codex installation and creates the runner used by the [relay proof](../host-records-relay.md).
The context supplies the isolated rig, relay, selection, evidence directory and async stack-operation callback.
Codex has no [pod proof](../host-records-pod-kind.md) placement.

`CodexScenarios` owns its scripted Responses model and tracks real `CodexHost` instances.
`shown`, `committed`, `settled` and `boundary` require exact independent rollout, production-record, relay-answer and seam evidence.
`names` distinguishes source identities and person-message identities; session mail also uses sender and words.
`repeated` republishes an ordinary repeat, while `handed` bypasses stream deduplication to exercise the host's own decision.
Neither is operator replay.

`run(schedule, dir)` dispatches every selected Codex row, including capture and transition helpers, and captures active hosts in `finally`.
Generic schedules cover crash boundaries, unavailable stores, queue and hook routes, long messages, server modes, bursts, collisions, side questions and stream restore.
`crash` holds the row before it holds the completion, because a person's queue run is appended first.
`topic-message` kills a post on a followed topic before its row, after the row and after the completion record.
An outage lasts 65 seconds, longer than the relay client takes to fail a delivery three times.
The long message has several paragraphs, because Dispatch takes at most 32,000 characters in one.
The record-count load changes isolated saved records, and the 71/73-hour cases change records and the message's rollout lines; the messages under test remain real.
`later-attempts` also brings a Retry with an event id and a deduplication key of its own, which is a message of its own and shows.
Each attempt then comes again, before and after a restart, and adds no row.
The record-count load also takes the card's marks out of its row, so that only the oldest record can suppress the repeat.
The stream backup is taken while a message is unanswered, so that its restore owes that message again.
Four messages are handled after the backup, since a start puts messages of its own on the stream, and a new one then has to reuse the sequence of one of the four.
Unknown runners are refused.

`close()` disposes tracked hosts in reverse order so a shared home's parent is last.
`stop()` separately stops the scripted model and must be called by the entrypoint after cleanup.
