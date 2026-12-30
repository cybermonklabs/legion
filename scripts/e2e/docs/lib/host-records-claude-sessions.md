# lib/host-records-claude-sessions.ts

Claude Code schedules in which one session follows another, or one process follows another for the same session.
`Scenarios` calls them for the [relay proof](../host-records-relay.md) and the [pod proof](../host-records-pod-kind.md), with a started host.

`clearedSession` is the local `follows/new-session`.
It types `/clear` in the running terminal, so the process stays and the session changes.
`/new` is an alias of the same command in the pinned Claude Code, so it has no run of its own.
The session after `/clear` has to:

- take its own mail, in a conversation and a record of its own

- show an event that the session before it has handled, once, because the record of another session hides nothing

- get no post of the topic that only the session before it follows

- change no byte of the earlier session's record, and add nothing to it but that session's relay position

Then each session starts again by its id.
Each keeps its own messages in one row when they come again, and the earlier one gets the post that waited for it.
The schedule gives the plugin's server the directory in which Claude Code keeps the data of a plugin from `--plugin-dir`.
The hook that tells the server of the new session writes there.

`savedBetweenReads` is `lost-record/old-pod-saves`, in a pod only.
It holds the old pod's plugin before it looks for a new message's row, so nothing of that message is saved.
The replacement starts through a [database route](host-records-database-gate.md) that holds it once it has read the saved conversation, and before it reads the saved records.
There the old pod goes on: a launcher that still accepts its saves stores the row and the record now, and answers the message.
The schedule then requires:

- the message in one row of the replacement's own conversation file, and its answer from the replacement

- every record that the old pod had saved before

- `stale-owner` for each later save of the old pod, with the stored bytes unchanged

- one row for each message when it comes again

The replacement's own file is read as well as the stored one, because a row that the old pod stored is in the database and not in the replacement.
The launcher gives its two reads 30 seconds in all, so the old pod's step has to end within that time.
`between-the-reads.jsonl` holds the time of the hold and what the old keeper answered in it.

`upgradedWithoutRecord` gives a Claude Code session to the [unseen post](host-records-unseen-post.md).
Locally it deletes the base release's `replay` file; in a pod that file stays on the old pod's disk.
