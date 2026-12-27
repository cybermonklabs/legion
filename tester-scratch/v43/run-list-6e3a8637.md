# Run or carry at 6e3a8637, Verification v43

Head `6e3a86376585e7ac4a73cdcfbe79e1f589023ec7`, tree `647f8c2be61ce350b33434e0c2c4ad73095991bd`. One commit after `aced53b6`, where my last runs were. The whole diff is `diffs/last-6e3a.diff`. No test of this list has run at this head.

Product files changed: `internal/dispatch/outbox/lease.go` (the standby waits on the connection's change itself) and `internal/bus/window_batch.go` (a batch left open is closed again every second in its own connection life; a doc comment). The rest is tests, test helpers, documents and one golden file of the AWS component.

| Check | Decision | Why |
|---|---|---|
| c-order, every part | run | No qualifying pass: aced53b6 is recorded as failed. All nine case groups, the lease, order and window test files, controls 1 to 29, my own controls x01 to x13, the two-build roll, the old-server label, my standby test, the real-program drives |
| c-burst, pod test and window of 1 | run | `window_batch.go` and `lease.go` are on its path. Its feedback pair stays open, for INFRA-7159 |
| c-import | run | It reads the imports of every Go file, and Go files changed |
| c-stream | carry from aced53b6 (result 3129ca56, itself carried from the run at 565b5de3, result 0ee1d02b) | It drives the listener's stream writer: `internal/bus/stream.go`, `stream_batched.go`, `reconnecting.go`, the keeper, and `internal/bus/legacycap`. None changed since 565b5de3. The bus files that changed are `reply_path.go` (the shared-inbox flag is worked out where it is used, no longer kept in a field) and `window_batch.go` with its test, which no c-stream case calls. The stream generation is 10 here and 9 on main at a6b7ec3965, as at 565b5de3 |

An independent reader (Carry6e3a) challenged the carry before any run of c-stream or c-order: it stands. A later merge of main reopens it.
