# lib/host-records-unanswered-records.ts

Two `outage` schedules of the [relay proof](../host-records-relay.md) for a session whose own message records give no answer.
The runner of each host supplies how it sends, starts, stops and reads a session.
`records-damaged` runs on Claude Code and Codex only, because Oh My Pi keeps its records in the conversation.

`silentRecords` is `records-silent`: the proof's control lets each read or each save of the records fail.
`damagedRecords` is `records-damaged`: one byte of the record of a handled message is changed in place, and later put back.
The change is in place so that nothing which the host writes meanwhile is lost.

## Steps

- **None waiting,** in `records-silent` only: each save fails for 75 seconds while the agent follows a topic, and the agent is told nothing.
  An idle session asks its records for nothing, so without the follow this step could not fail.
  The follow stands once the saves work again.

- **Running:** two messages come, and a copy of the handled one.

- **At a start:** the host is stopped, two messages come, and the host starts while the records still fail.

In the last two steps the schedule requires:

- no message shows or is settled, and the handled one does not show again

- the agent is told once, more than 60 seconds after the messages came or the host started, and the notice says why

- 20 seconds later there is still one notice

- once the records answer, the agent is told once, and each message shows once and in stored order

- the copy of the handled message is settled without a second row

On Claude Code the notice is a row of the conversation at once.
On Codex it waits in the plugin's inbox until the agent's next tool call, so the scripted agent makes one while the records still fail, and one after they answer.
A Claude Code that [stores a plugin's note late](host-records-claude-version.md) keeps it back in the same way, and the schedule then prompts the session so that the agent reads it.
Oh My Pi may keep the notice for the next turn too, so the schedule prompts it there as well.
The conversation itself must then hold each notice once.

## Evidence

`unanswered-records.jsonl` holds the time until each notice, its reason, and how many saves failed while no message waited.
