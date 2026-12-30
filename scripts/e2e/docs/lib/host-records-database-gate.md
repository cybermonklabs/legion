# lib/host-records-database-gate.ts

`DatabaseGate` is a TCP route to the isolated PostgreSQL that can hold one client between two of its transactions.
The [session helper](host-records-claude-sessions.md) uses it for `lost-record/old-pod-saves` of the [pod proof](../host-records-pod-kind.md).

`open(target, address)` listens on that address of the machine alone, and connects each client to `target`.
A pod reaches the machine's advertised address, so set `sessionDatabase` of the [host helper](host-records-host.md) to it and the gate's `port` to send one pod through the gate.
Every other pod keeps the direct address, so the gate never holds it.

`holdAfterReading(words)` waits for a connection that receives `words` and then the end of that transaction.
It holds the next statement of that connection, and `heldAt` then says since when.
The held client has no transaction open, so it keeps no lock and another client can write.
The words must stand in the first of the two reads only.
The bytes are read as they pass, so the connection must not be encrypted; the proof's own database URL has `sslmode=disable`.

`release()` sends the held statement on, and `close()` releases, closes every connection and stops listening.
A client whose target cannot be reached loses its connection.
