# lib/host-records-pi-receipt.ts

Oh My Pi receipt measurements for the [relay proof](../host-records-relay.md) and [pod proof](../host-records-pod-kind.md), plus the local reconnect-loss schedule.
`receiptTime1x`, `receiptTime10x` and `reconnectLosses` take `PiScenarios` and an evidence directory.

Receipt runs require `HOST_RECORDS_WORKLOAD_FILE` with `source.query`, `source.window`, `source.count` and nonempty `events[{offsetMs}]` within one minute.
The schedule repeats that minute for ten minutes at 1x or 10x, adding sixteen messages every thirty seconds.
It requires the packed plugin's `after-append` event and waits for real relay settlement.
Journal and seam events are read at the end rather than for each timed sample.

Samples retain storage, host-arrival and durable-receipt times ordered by stream sequence.
Samples stored during a running turn or while an earlier receipt was pending are reported but excluded from the bound.
At least one sample must remain, and its storage-to-receipt p99 must be at most 2,000 ms.
The sample file and summary retain source and exclusion counts.

`reconnectLosses` requires the tested listener's keyed-gap wire, cuts only the host's NATS connection, expires real mail twice, and requires one journal card for each saved gap.
The expired messages themselves must not show, and ordinary restarts must not duplicate either loss notice.
