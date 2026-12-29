# lib/host-records-return.ts

`returnAndBack` takes one session from the base release to the head, back to the base release and forward to the head again, for any host that supplies how it changes the build, follows and leaves a topic, and handles a message.
The `return-and-back` schedule of the [relay proof](../host-records-relay.md) runs it on Claude Code's terminal and on Codex.
A pod's own way back is `rollback/new-old-new` of the [pod proof](../host-records-pod-kind.md).

On each build the session handles a session's message and a person's message.
Under the head for the first time, each message has one row.
Back on the base release, it follows a second topic and leaves the first one, both with the plugin's own tools.
The base release reads only its own list, so it shows a message that the head handled once more when it comes again.
The schedule brings one such message there and waits for its second row, so that the comparison under the head again has a repeated message in it.
While the session is away, one post is stored on each topic.

Under the head again, the schedule requires:

- each of the six messages has as many rows as before this second upgrade, also when it comes again through the stream and straight to the host

- the post on the second topic shows once, and the post on the topic that the agent left does not show

- the listener's row holds the same topics as at the end of the base release, so that release's follows replace the ones that the head kept
