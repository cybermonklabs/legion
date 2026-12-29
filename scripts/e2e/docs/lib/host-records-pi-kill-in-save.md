# lib/host-records-pi-kill-in-save.ts

`killInTheSave` runs the `outage/killed-in-the-save` schedule of the [relay proof](../host-records-relay.md): the real Oh My Pi is killed while its store takes a message.
It holds no step of the plugin, so it runs on the plugin as it ships.

```sh
bash scripts/e2e/host-records-relay.sh --host pi --case outage --schedule killed-in-the-save \
  --evidence-dir /work/out/killed-in-the-save
```

The journal is in PostgreSQL, and a lock there holds one save.
The agent has read the message by then, and Envoy must have no answer.
The program is killed there, and only then does the lock go.
A check that fails lets the lock go too, so a red run ends at once.

There are six kills:

- in the save of the message's own line, with a session's message and with a person's message

- in the save of its record, with both

- in the save of a person's message, once the plugin has given up a wait for it.
  The schedule learns of that from the program's own log, which names the plugin's limit, so it holds no limit of its own.

- in the commit of a session's message

After the restart the conversation must have the message exactly once, and Envoy must have its answer:

- If PostgreSQL has the line, nothing shows again.
  That is so after the kill in the commit, which PostgreSQL ends without the program.

- If it has not, the message comes again, and says that it may be a repeat and what to check first.

At the end the message comes once more, and nothing changes.

A PostgreSQL trigger refuses a batch containing both the target line and its record.
Oh My Pi's ordered one-line fallback commits the line first, then the record waits on an advisory lock.
The record kills require that saved line and no completion at the first cut.
The line and commit kills keep their original boundaries.
`killed-in-the-save.jsonl` records what stood in the store and what the message says for each cut.

`whileHeld` and `untilHeld` serve the [repeat schedules](host-records-pi-repeat.md) too.

**Controls:** a build that answers before the store has the line fails at the first kill.
A build that does not save that it is handing a message over cannot say that it may be a repeat, and fails there.
