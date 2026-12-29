# lib/host-records-pi-receipt.ts

Oh My Pi receipt measurements for the [relay proof](../host-records-relay.md) and [pod proof](../host-records-pod-kind.md), plus the local reconnect-loss schedule.
`receiptTime1x`, `receiptTime10x` and `reconnectLosses` take `PiScenarios` and an evidence directory.

Both receipt runs start one host and give it to the shared [receipt replay](host-records-receipt-workload.md), at 1x or 10x.
They refuse a workload file that the replay cannot use, and a packed plugin without the `after-append` event.
The session follows the replay's topics through its own Envoy tool.
The storage-to-receipt p99 must be at most 2,000 ms.
Replay messages carry no marker for the model door, because the door would read the whole journal for each one and load the store that the run measures.

`reconnectLosses` requires the tested listener's keyed-gap wire, cuts only the host's NATS connection, expires real mail twice, and requires one journal card for each saved gap.
It needs a release with the confirmed calls; another one runs the [loss notices](host-records-pi-losses.md) instead.
The expired messages themselves must not show, and ordinary restarts must not duplicate either loss notice.
