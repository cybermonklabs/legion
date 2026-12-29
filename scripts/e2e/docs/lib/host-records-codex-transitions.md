# lib/host-records-codex-transitions.ts

Codex state-transition schedules called by `CodexScenarios` in the [relay proof](../host-records-relay.md).
Each exported runner takes the scenario context and evidence directory, and creates real local hosts through that context.
There is no [pod proof](../host-records-pod-kind.md) placement.

`legacyTakeover` runs the packed base plugin, seeds interrupted attempts and command states in its stopped private files, then requires candidate takeover without old writers or command re-execution.
A person's Retry in the other mode of a message that the base showed stays hidden, and the person is [told exactly once](host-records-retry-in-the-other-mode.md).
`forkedCards` uses real forks after a terminal step back and checks ancestor cutoffs, missing or corrupt ancestors, and controls that read only own files or past the cutoff.
It damages an ancestor between Codex's start and the first prompt, because a running plugin holds its ancestors open and knows their rows.
The source runs turns until its row ordinals have three digits, so that the past-cutoff control can write a later cutoff in place without moving the fork's rows.
`recordDeleted` rebuilds from queued and hook card rows; `quotedNative` requires quoted card/native-looking text to remain ordinary text.
`upgradedWithoutRecord` deletes the base release's `replay` file and gives the session to the [unseen post](host-records-unseen-post.md).

`follows` preserves backlog when host or listener state alone retains the topic.
`newSession` separates a new thread's follows and mail from its resumed predecessor.
It also brings one event to both threads, and each shows it once, also when it comes again.
`originCollision` reuses predicted scratch Dispatch identifiers in session mail in both source orders without suppressing genuine Dispatch events.

`expiryLosses` kills and resumes the host; `reconnectLosses` instead cuts its NATS gate.
`unreadMail` gives a Codex host to the [shared schedule](host-records-unread-losses.md) of mail that no listener read.
Both require keyed gaps, two independently recorded losses tied to conversation rows, and a quiet-session control.
`databaseRestore` snapshots and restores scratch Dispatch, requires increasing event IDs afterwards, and rewinds only the isolated sequence for its collision control.
All stored-state mutations are explicit fixture or negative-control inputs, with captures retained privately.
