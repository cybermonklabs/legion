# lib/host-records-pi-kill-in-save.ts

`killInTheSave` runs the `outage/killed-in-the-save` schedule of the [relay proof](../host-records-relay.md): the real Oh My Pi is killed while its store takes a message.
It holds no step of the plugin, so it runs on the plugin as it ships.

```sh
bash scripts/e2e/host-records-relay.sh --host pi --case outage --schedule killed-in-the-save \
  --evidence-dir /work/out/killed-in-the-save
```

The journal is in PostgreSQL, and a lock there holds one save: that of the message's own line, or that of its record.
Each is played with a session's message and with a person's message.
The agent has read the message by then, and Envoy must have no answer.
The program is killed there, and only then does the lock go.

After the restart the conversation must have the message exactly once, and Envoy must have its answer:

- If PostgreSQL has the line, nothing shows again.

- If it has not, the message comes again, and says that it may be a repeat.

A line whose save ends only after the kill counts as saved, so the schedule reads the store once more before the restart.
At the end the message comes once more, and nothing changes.

A record can go into the store together with its line.
Such a kill proves nothing about the record, so the schedule tries up to six times for each case, and fails when none came in the right save.
`killed-in-the-save.jsonl` has for each try what stood in the store and what the message says.

**Controls:** a build that answers before the store has the line fails at the first kill.
A build that does not save that it is handing a message over cannot say that it may be a repeat, and fails there.
