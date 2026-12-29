# lib/host-records-pi-handled.ts

Oh My Pi message-handling schedules called by `PiScenarios` in the [relay proof](../host-records-relay.md); the table also selects message-kind and side-question cases for the [pod proof](../host-records-pod-kind.md).
Each runner takes the scenario context and an evidence directory.

`messageKinds` kills topic posts, steer messages and asides before their effect, after the row and after the completion record.
It checks the row/record state at the boundary and one effect after recovery and an ordinary repeat.
A person's attempt is recorded before the message is handed over, so those kills are set only once the plugin holds at `before-hand`: the first append is not the completion.
For the kill after the completion of a topic post the plugin is held at `after-confirmRow` first, because the first append is that of the hand-over, and then after the append that names the completion's record.
`sideQuestion` compares provider calls, scratch Dispatch answers and records for answered, interrupted and answered-but-unrecorded questions.
`burstNextStep` requires all sixteen messages in stream order in both the saved journal and the next model input.
It lets the busy reply end only once the plugin has looked for each of them, and each line must be older than that end.
`twoRoutes` requires one event delivered through topic and direct routes to show once in either order, including while handling is pending.

`manyRecords` adds 20,001 synthetic completion records as load to a stopped journal; the oldest and subsequent messages under test are real.
It hides the event ids, the key and the marks of the oldest card, so that only the record can hold its copy back.
Then it takes that record out too, and the next copy must show, which proves that nothing else held it back.
`laterAttempts` ages the message's journal lines and its records by 71 and then 73 hours without moving the process clock.
It also sends a second message and at once gives the host a Retry of it under a deduplication key of its own, which must come as one card and stay at two rows after a restart and a repeat.
`age` does that for any number of messages, each by its own time, and fails when a message has no line or no record to make older.
`databaseAnswersAgain` holds the save of a session's message that the agent has read already.
A second message and a person's message come in that time.
The hold lasts until the program's log says that the plugin gave up its wait for the save, and then for that wait and 35 seconds more.
Until the store answers, none of the three may be answered or saved, and the agent may not get the two that came later.
Then each message must have one row, one record and one confirmed answer, also after a restart and after each time that Envoy brings it again.
It holds no step of the plugin, so it runs on the plugin as it ships.
**Control:** a build that answers before the store has the message fails in the first seconds.
`streamRestored` uses JetStream's own snapshot/restore and requires suppression to survive reused stream sequences.
The enclosing runner owns cleanup.
