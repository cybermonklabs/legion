# lib/host-records-scenarios.ts

`Scenarios` drives the Claude schedules of the [relay proof](../host-records-relay.md) and [pod proof](../host-records-pod-kind.md).
`PiScenarios` reuses the host-independent schedules through its `PiHost` overrides.
The constructor takes the isolated rig, scripted model, observed relay, selection and async stack-operation callback.

`host` tracks each real host for cleanup.
`shown` requires the exact count of eligible durable rows; `committed` requires a single production completion record.
`boundary` matches production seam events, while `crash` checks the row and record state before killing and resuming the host.
`crash` takes a session message, a person's steer or aside, or a post on a followed topic.
For a person's message, it holds the row before it holds the completion, because the accepted attempt is appended first, and it compares the saved input UUID with the row.
The Claude `handled` kill schedules run it for a session message and then for a person's message, whose captures start with `person-`.
A pod resume must use a different pod UID and disposable disk.
Outage schedules require progress without settlement and then one durable effect after recovery.
The queue-operation control retains text and SQL byte positions without retaining a completed user row.

The remaining schedules cover burst ordering, bridge echoes, follows, record loss, keeper fencing and save behaviour.
The [Claude handled helper](host-records-claude-handled.md), and the transition and terminal helpers, hold the longer schedules.
Receipt measurements require `HOST_RECORDS_WORKLOAD_FILE`; they retain storage, arrival, durable receipt and reply times plus the periodic-only control's keeper events.
The records and events are read once, after the workload.
Samples stored during a running turn, or while an earlier message waited for its receipt, are counted in the summary but excluded from the bound.
The storage-to-receipt p99 must be at most 2,000 ms, and the periodic-only control must exceed it.
Unknown runners and missing required capabilities are refused rather than counted as passes.
`close()` kills tracked active hosts in reverse order; the shared entrypoint records verdicts and owns the model, relay and stack lifetimes.
