# lib/host-records-scenarios.ts

`Scenarios` drives the Claude schedules of the [relay proof](../host-records-relay.md) and [pod proof](../host-records-pod-kind.md).
`PiScenarios` reuses the host-independent schedules through its `PiHost` overrides.
The constructor takes the isolated rig, scripted model, observed relay, selection and async stack-operation callback.

`host` tracks each real host for cleanup.
`shown` requires the exact count of eligible durable rows; `committed` requires a single production completion record.
A record belongs to a delivery only when their sources agree, because another source can carry a person's message id in a copy of its keys.
`boundary` matches production seam events, while `crash` checks the row and record state before killing and resuming the host.
`crash` takes a session message, a person's steer or aside, or a post on a followed topic.
For a person's message, and for every message on Oh My Pi, it holds the row before it holds the completion, because the accepted attempt or the hand-over is appended first.
For a person's message it also compares the saved input UUID with the row.
The Claude `handled` kill schedules run it for a session message and then for a person's message, whose captures start with `person-`.
A pod resume must use a different pod UID and disposable disk.
Outage schedules require progress without settlement and then one durable effect after recovery.
`after-exposure` refuses the step in which the host confirms a saved row: `confirmRow`, and on Oh My Pi, which reads the row back from its journal, `after-confirmRow`.
The queue-operation control retains text and SQL byte positions without retaining a completed user row.

`startup/keeper-message`, `receipt-time/database-save` and the local `receipt-time/periodic-save-control` set `localKeeper` and start the real loopback launcher and SQL keeper.
It sends one relay message and holds after the production row confirmation, then after the completion append.
At each hold, `shown` and `committed` read SQL and the relay must remain unsettled.
The completion's receipt must name the actual keeper generation and owner.
After SQL captures finish, the schedule releases the hold and requires `done`.
It also requires the real keeper to refuse a capability request for another session.
`startup-proof.json` retains both boundaries, the row, completion, capability and ordered relay answer.

The remaining schedules cover bridge echoes, follows, record loss, keeper fencing and save behaviour.
After an outage, `again` brings each message at a new sequence, so that a second row written late fails the schedule.
`burst-admission` runs behind a busy reply, first through the bridge, which gives Claude Code one message for each step and has to keep their order, and then at a terminal, which writes them into the running turn, so that the next model request has to hold all 16 in order.
A Claude Code that [stores a plugin's note late](host-records-claude-version.md) has no row of them before that request, so there the terminal half waits five seconds in place of the rows.
After its records are deleted, a session or its fork also gets a new message of its own.
`marked-card-fork` forks at a terminal, because the bridge of a Legion pane takes no second session id.
`bridge-repeat-echo` sends its first message until Claude Code takes it, because Claude Code can end its step before it takes the line.
`replacement-fence` and `lost-record/old-pod-saves` share `oldSavesRefused`, which requires `stale-owner` for a request and a save of the replaced pod, and unchanged stored bytes.
`follows/new-session` types `/clear` in a local terminal; in a pod it starts a second host.
A schedule whose row says `base` starts on the packed base plugin locally, in a terminal, and on the base image in a pod.
`take` sends a message and waits until its row stands and the relay has its answer, and `changeBuild` kills the host and resumes it on the other build.
`upgrade/cut-command` gives a custom `/` command with inline shell to the shared [cut command](host-records-cut-command.md).
The Claude [handled](host-records-claude-handled.md), [session](host-records-claude-sessions.md) and [Stop](host-records-claude-stop.md) helpers, and the transition and terminal helpers, hold the longer schedules.
`receipt` gives the started host to the shared [receipt replay](host-records-receipt-workload.md) and requires a storage-to-receipt p99 of at most 2,000 ms.
`run` reads the replay's `HOST_RECORDS_WORKLOAD_FILE` first, so an unusable file is refused before a host starts.
`periodic-save-control` needs a build whose launcher leaves each requested save to its tick every two seconds, and replays only the quiet part of the window.
Its p99 must exceed 2,000 ms.
That build writes a `periodic-only` line to `keeper-events.jsonl` in the proof directory for each save that it puts off, and the schedule fails without one, so an ordinary build cannot pass it.
Unknown runners and missing required capabilities are refused rather than counted as passes.
`close()` kills tracked active hosts in reverse order; the shared entrypoint records verdicts and owns the model, relay and stack lifetimes.
