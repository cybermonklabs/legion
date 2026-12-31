# lib/host-records-pi-repeat.ts

The three `repeat` schedules of the [relay proof](../host-records-relay.md): the real Oh My Pi is killed with a message that its store does not have.
The plugin notes that it hands a message over, and only then does the agent get it.
So after a kill that note decides whether the message says that it may be a repeat.
The schedules hold no step of the plugin, so they run on the plugin as it ships.

```sh
bash scripts/e2e/host-records-relay.sh --host pi --case repeat --schedule killed-after-the-note \
  --evidence-dir /work/out/killed-after-the-note
```

`killed-after-the-note` and `killed-before-the-note` keep the journal in PostgreSQL, and a [lock there](host-records-pi-kill-in-save.md) holds one save.
Each runs with a session's message and with a person's message.
The message asks for a tool call that leaves a count.
Two more messages come behind it, one from a session and one from a person, and the program is killed while Envoy has no answer to any of the three.

- **After the note,** the lock holds the message's line.
  The agent has the message and has made the call.
  After the restart the message shows once, and says that it may be a repeat and what to check first.
  The scripted agent does as that line says, so the count stays one.

- **Before the note,** the lock holds the note itself.
  The agent has nothing.
  After the restart the message shows once without that line, and the agent makes the call for the first time.

In both, the later mail must show at once, without the line.
That is within 5 seconds after the message shows, or after the later mail itself comes, whichever is later: Envoy brings each message again at its own time.
At the end each of the three comes once more, and nothing changes.
`around-the-note.jsonl` holds the count at the kill and at the end, and how long the later mail took.

`killed-while-a-picture-loads` puts a proxy between the session and Dispatch, which holds the picture of a person's message.
The plugin has noted the message by then, and the agent has not got it.
The program is killed there.
After the restart the message must show once and say that it may be a repeat, because the program cannot tell whether the agent had it.

**Controls:**

- A build that does not note the hand-over fails `killed-after-the-note` with a session's message: it comes without the line, and the agent makes the call a second time.

- A build that never adds the line fails `killed-while-a-picture-loads`.

- A build that adds the line to each message that it shows after a start fails `killed-before-the-note`.
