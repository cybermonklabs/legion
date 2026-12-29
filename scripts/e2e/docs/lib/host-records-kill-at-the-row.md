# lib/host-records-kill-at-the-row.ts

`killedAtTheRow` is `handled/kill-at-the-row` of the [relay proof](../host-records-relay.md) on Claude Code, Codex and Oh My Pi.
A message has its row in the conversation, its record is not written yet, and the host is killed there.
After a restart the message must have shown once.

It uses nothing of the plugin's own to hold a step, so it runs on the plugin as it ships.
Each host is stopped from outside, by the exact process id:

- **Claude Code**, behind the bridge: the message comes during a turn that the model holds.
  The plugin's own process is stopped, and then the turn goes on, so Claude Code writes the row and nobody can record it.

- **Codex**: Codex itself stands still until the message is in its queue and the plugin's process is stopped.
  Codex then goes on and writes the row.

- **Oh My Pi**: the plugin runs inside the program.
  With files, [`host-records-row-freeze.ts`](host-records-row-freeze.md) stops the whole program as soon as the row is saved; that race may need another message.
  With PostgreSQL, a trigger refuses a combined row-and-record batch so Oh My Pi saves its lines in order, then holds the record after the row commits.
  The watcher stops every thread, ends the stopped program's database connections and removes the trigger before the caller restarts it.

Each kill is made for a card and for a person's message.
While the plugin stands still, the host must not have answered for a message without a record.
An Oh My Pi release that does not confirm its writes can answer before the save, so a green run on it does not show that the answer waits for the record.
After the restart the message must be settled and have one row, and a copy of each after one more restart must change nothing.

`watchForRow` starts the watcher for any file and process.
The watcher is ended when the row does not come within two minutes, and it ends by itself after two and a half.
`kill-at-the-row.jsonl` says for each message whether it had a record and an answer at the kill.
