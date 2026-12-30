# lib/host-records-return.ts

`returnAndBack` takes one session from the base release to the head, back to the base release and forward to the head again, for any host that supplies how it changes the build, follows and leaves a topic, and handles a message.
The `return-and-back` schedule of the [relay proof](../host-records-relay.md) runs it on Claude Code's terminal, on Codex and on Oh My Pi.
`return-on-the-database` runs it on Claude Code behind the bridge, with the launcher of each build and the session in PostgreSQL, as a pod keeps it.
The disk is emptied at each change of the build, so the session comes back from the database alone.
The base release writes a person's message as a plain line, and names it only in a file on that disk.
So such a message can show once more after the change, and the schedule requires that it does so at most once.
It needs no cluster.
A pod's own way back is `rollback/new-old-new` of the [pod proof](../host-records-pod-kind.md), which begins on the head.

On each build the session handles a session's message and a person's message.
Under the head for the first time, each message has one row.
Back on the base release, it follows a second topic and leaves the first one, both with the plugin's own tools.
The schedule brings one message there again that the head handled.
A base release that reads only its own list shows it once more, and one that looks into the conversation does not.
The schedule accepts both, waits up to 15 seconds for a second row, and writes which it saw to `return.jsonl`.
While the session is away, one post is stored on each topic.

Under the head again, the schedule requires:

- each of the six messages has as many rows as before this second upgrade, a second one from the base release included, also when it comes again through the stream and straight to the host

- the post on the second topic shows once, and the post on the topic that the agent left does not show

- the listener's row holds the same topics as at the end of the base release, so that release's follows replace the ones that the head kept
