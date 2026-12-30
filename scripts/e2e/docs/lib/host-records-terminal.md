# lib/host-records-terminal.ts

Terminal attribution and source-authority schedules selected through `Scenarios` in the [relay proof](../host-records-relay.md).
The [pod proof](../host-records-pod-kind.md) does not select these local-only rows.
Each function receives the scenario context and an already-started host.
`startBusyTurn` begins a turn that the model holds, in a session that already takes a person's messages.

`terminalRetained` exercises idle delivery, a person's message to a busy terminal, and the composer after a Stop.
Idle delivery and the composer require UUID-bound before-next and after-next production events, durable person attribution before the kill, and one row after resume and an ordinary repeat.

Claude Code runs no hook of the plugin for a note that the plugin appends, so a busy message goes through other steps: `mod-before-write` once the attempt is saved, `mod-row-written` once the row has its UUID, and `mod-after-write` once that UUID is saved.
The proof can hold the first two and `after-confirmRow`, and the host is killed at each of them.
One more message has no kill before its answer: it requires `done` after both saves, and a card that comes in the same busy turn as one marked note.
The message has spaces at the end of its lines, an empty line and a tab, and the driver requires the stored words to equal those that Dispatch delivered.
In another case two equal messages wait when the host is killed between the first one's row and the save of its UUID, and each must get a row and a completion of its own.
Claude Code takes only text from a plugin, so a message with a picture that comes during a turn has to show once as its own text, also after a restart.
A Claude Code that [takes prompts in a turn](host-records-claude-version.md) has other steps, so there the message waits as a prompt until the held turn ends.
The host is then killed while it waits, before its row, before the rows of two equal messages, and between the row and the completion.
Every case requires one row for each message in all, one completion and `done`, also after a restart and an ordinary repeat.
The composer route needs a Stop, which a terminal under gVisor refuses, because its kernel reports no foreground process group.
Its turn watcher is stopped in `finally`.

`sourceCollisions` varies sender, words and source while reusing event identifiers and keys.
Only the exact session-mail identity may be suppressed as a repeat.
`originCollision` publishes session-origin mail with a predicted scratch Dispatch event ID before the genuine event, and tests the reverse order too.
The genuine Dispatch event must remain distinct from the session-origin publication, while the same genuine event arriving through another route stays suppressed.
The sequence read and all publications use only the isolated proof stack.
