# lib/host-records-claude-sessions.ts

Claude Code schedules in which one session follows another, or one process follows another for the same session.
`Scenarios` calls them for the [relay proof](../host-records-relay.md), with a started host.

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

`upgradedWithoutRecord` gives a Claude Code session to the [unseen post](host-records-unseen-post.md).
It deletes the base release's `replay` file.
