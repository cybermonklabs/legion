# lib/host-records-transitions.ts

State-transition schedules called by `Scenarios` for the [relay proof](../host-records-relay.md) and, where selected, the [pod proof](../host-records-pod-kind.md).
Inputs are the shared scenario context and a real started host; these functions do not select placement or own the service stack.

`stopRetry` checks early withdrawal, a held message whose withdrawal cannot be saved, late side questions and Stops of a busy terminal against real records, rows and scratch Dispatch answers.
Its bridge half stops a turn while a person's message is in each of three places.
A message that the plugin has handed to the bridge, and that Claude Code has not got, is withdrawn: Dispatch shows the withdrawal, and no later model request holds the words, also after a restart.
A message that still waits in Envoy, whose session consumer the schedule pauses, is not the Stop's: it is not named, and it shows once afterwards.
A message that Claude Code already runs is not named either, and keeps its one row.
A Retry of the first then runs once, which shows that the reads for its words can find them.
Its terminal half stops the turn at three points of a person's message: between the note's save and its write, between its row and the save of the row's UUID, and while the records cannot be saved.
The first is withdrawn and never written, also once the held write is released; the second is handled by its one row; the third is `stop-not-known`.
On a Claude Code that [takes a plugin's prompt in a turn](host-records-claude-version.md) the message is a prompt and no note, so the first two points differ.
At the first it waits in Claude Code's own queue, and the Stop takes it out there.
At the second the busy turn has ended, the message has begun a turn of its own, and the Stop ends that turn before the message's completion is saved.
After a restart none of them changes the conversation again, and a Retry of the first and of the third runs once.
The note that tells the agent of a withdrawal quotes the message, so it does not count as a row of that message.
A terminal under gVisor refuses a Stop, so this half needs an ordinary Linux kernel.
Another session's message and a person's comment that mentions the session wait too, at the first Stop, at each Stop of the bridge half and at each point of the terminal half.
No Stop takes them away: each of them shows once, also after the restart.
Before each Stop of the terminal half the model calls a tool, so the stopped turn has work in it; a turn with no answer at all belongs to the [cut-off turns](host-records-claude-cut-off.md).
In a terminal the schedule prompts the session after each Stop first, because a newer Claude Code stores a plugin's row only with the next request.
`legacyTakeover` starts from the packed base plugin's files, adds interrupted-state fixtures while the host is stopped, and checks that the candidate neither reruns commands nor keeps writing the old state files.
Under the base plugin the session also handles a session's message with the ids of the next Dispatch event, and that event must show after the upgrade.
The one change that it allows there is the mark of the command that ran after the upgrade.
Claude Code lists every command to the model with its description, so the probe command's marker stands only in its body.
`quotedNative` deletes records and requires real marked cards, but not quoted card text or native-looking text, to suppress repeats.

`rollback` requires pod placement and an immutable base image.
On the base image the agent leaves a topic, and under the candidate again a post on that topic does not show, the listener does not list it, and the messages of both images show nothing when they come again.
It runs candidate, base and candidate hosts against the isolated SQL session store, checks that listener unavailability delays takeover, and checks that an old live keeper cannot overwrite the replacement's saved bytes.
`expiryLosses` uses real JetStream expiry for two losses, checks stable gap counts after restart, and keeps a quiet-session control.
`reconnectLosses` instead cuts only the losing session's NATS route twice, and uses the schedule's own host as the quiet control.
`unread-losses` runs the [shared schedule](host-records-unread-losses.md) of mail that no listener read.
`lossesTold` requires each Claude gap record to name one complete conversation row of its own, with no further row that tells a loss.
`requireKeyedGaps` refuses a listener without the keyed-gap capability.

`newEventsAfterRestore` restores scratch Dispatch for any host that supplies its follow, row, settlement and SQL operations; `databaseRestore` adapts Claude and Oh My Pi, and the [Codex transitions](host-records-codex-transitions.md) adapt Codex.
It stays inside the limits that the start repair states: at least three minutes between the last start before the backup and the start after the restore, more than one second after the latest start, and at most 500 drawn ids per second.
It holds the total of drawn ids to that limit, so that no single second can pass it.
It reads those times from the database's own clock, by which a start raises the ids, waits until they are inside the limits, and saves them in `event-id-restore.jsonl`.
The schedule therefore takes more than three minutes.
The restored start itself must raise the sequence above every lost id, and each new comment must show in a host that still holds the lost events' records.
Its negative control puts the sequence back to its position before the first lost comment, requires a new comment to draw that lost id, and requires that neither the stream nor the host shows it.
The control then puts the raised sequence back for later schedules.
Stored-state edits and controls are private proof inputs, not evidence that the real effects occurred.
