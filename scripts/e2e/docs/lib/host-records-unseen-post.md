# lib/host-records-unseen-post.ts

`unseenPost` upgrades a session that has its conversation and no longer has the base release's record of it.
The `lost-record/unseen-post` schedule of the [relay proof](../host-records-relay.md) runs it on Claude Code and Codex, and the [pod proof](../host-records-pod-kind.md) on Claude Code.
The caller supplies how the host follows a topic, shows words in exactly one row, leaves the base release and starts the head.

On the base release the session follows a topic and is shown one post of it.
The host stops, and the base release's record goes: its `replay` file is deleted, or it stays on the disk of the old pod.
A second post is then stored on the topic, and the schedule waits ten seconds, longer than the clock allowance of a follow.

Under the head the schedule requires:

- the second post shows once, although no record says since when the session follows the topic

- the first post does not show again, because its row is in the conversation, also when it comes through the stream and straight to the host

A host that takes its own start as the time since when it follows the topic confirms the second post without showing it, and fails.
