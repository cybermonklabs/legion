# lib/host-records-codex-nats.ts

NATS connection and stream faults used by Claude Code, Codex and Oh My Pi schedules in the [relay proof](../host-records-relay.md).
These helpers operate only on the isolated proof server.
The stream-restore and reconnect-loss rows that use them are local-only, not selected by the [pod proof](../host-records-pod-kind.md).

`NatsGate.open(target)` creates a loopback TCP route to the supplied NATS URL.
`cut()` refuses new connections and destroys its tracked sockets, `restore()` permits connections again, and `close()` cuts and closes the gate.
Only clients pointed at that gate lose their connection.

`backUpStream(connection, stream)` requests JetStream's own snapshot with consumer positions and acknowledges each received chunk.
The returned `StreamBackup` holds the server configuration, state and copied chunks.
`restoreStream(connection, backup)` deletes that named stream and uploads the snapshot through JetStream's restore API.
Both reject server errors, and snapshot/request waits use a 60-second bound.

Callers own the gate lifetime, backup memory and schedule evidence.
A restore is destructive to the current isolated stream and may reuse its sequence numbers; the schedules check that host identity does not depend on those numbers alone.
