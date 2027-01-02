# Agent session replay and live attachment

`stream.qnt` models one durable log, two client connections, four commits, one listener loss and redial, and one forward-only reconnect per client. It models delivery by sequence number, not the contents of an Agent Client Protocol (ACP) frame. Some runtime events have no visible frame and others produce several; the Go burst test uses exactly one visible reply per event to check the sequence correspondence.

- A commit increments the durable head. While the listener is up it schedules a range read on each live connection. One scheduled read is enough even when several notifications arrive.
- Attachment captures the head. A load replays through it before responding; a forward-only resume starts at it and replays nothing.
- The transition to live schedules an initial range read. It catches commits made while the snapshot was read or replayed, before the connection became live.
- A live range read delivers `cursor + 1` until it reaches the head. Redial schedules a range read even when no new notification arrives after redial.
- Disconnect discards that connection's state. Reconnecting with `session/resume` uses a fresh head. `session/load` with an explicit replay sequence and checkpoint selection is covered in Go, not this model.

`StreamContiguous` checks each connection's sequence list. `ReplayBeforeResponse` checks the captured snapshot, not a head that may have advanced after capture. `CaughtUp` applies when the commit budget is spent, listening is restored and the particular live connection has no range read scheduled. `drain` is enabled exactly for live clients with a scheduled read; `redial` is enabled after listener loss. `CaughtUp` is a finite-state check, not a guarantee that an unfair scheduler runs a pending action.

The fault that drops the initial range read models the observable gap left by taking the snapshot before the connection can see notifications and then relying on later notifications alone. The runtime takes its global listener first and still needs its initial read because the connection is registered only after replay.

```sh
MODELS_JAVA=1 go -C tools run ./models/cmd/models run agentsession-stream --depth ci --enforce-limit
```
