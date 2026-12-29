# lib/host-records-pi-handled.ts

Oh My Pi message-handling schedules called by `PiScenarios` in the [relay proof](../host-records-relay.md); the table also selects message-kind and side-question cases for the [pod proof](../host-records-pod-kind.md).
Each runner takes the scenario context and an evidence directory.

`messageKinds` kills topic posts, steer messages and asides before their effect, after the row and after the completion record.
It checks the row/record state at the boundary and one effect after recovery and an ordinary repeat.
A person's attempt is recorded before the message is handed over, so those kills are set only once the plugin holds at `before-hand`: the first append is not the completion.
`sideQuestion` compares provider calls, scratch Dispatch answers and records for answered, interrupted and answered-but-unrecorded questions.
`burstNextStep` requires all sixteen messages in stream order in both the saved journal and the next model input.
It lets the busy reply end only once the plugin has looked for each of them, and each line must be older than that end.
`twoRoutes` requires one event delivered through topic and direct routes to show once in either order, including while handling is pending.

`manyRecords` adds 20,001 synthetic completion records as load to a stopped journal; the oldest and subsequent messages under test are real.
It hides the event ids, the key and the marks of the oldest card, so that only the record can hold its copy back.
Then it takes that record out too, and the next copy must show, which proves that nothing else held it back.
`laterAttempts` ages the message's journal lines and its records by 71 and then 73 hours without moving the process clock.
`modelWaitsForLine` locks the isolated SQL session row and requires no saved message or provider exposure while progress continues.
It refuses a release that cannot confirm a saved line, which answers before the save.
`databaseAnswersAgain` holds the same row for 20 seconds while a session's message and a person's message come, and requires that PostgreSQL saved neither in that time.
Once the row is free, each message must have one row and one record, also after a restart and after each time that Envoy brings it again.
A release that cannot confirm a saved line answers before the save, so the last count comes only once a later message is saved, which stands behind every earlier line.
It holds no step of the plugin, so it runs on the plugin as it ships, and with a release that cannot confirm a saved line.
`streamRestored` uses JetStream's own snapshot/restore and requires suppression to survive reused stream sequences.
The enclosing runner checks provider-before-save violations and owns cleanup.
