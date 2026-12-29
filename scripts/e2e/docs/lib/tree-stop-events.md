# lib/tree-stop-events.ts

Reads and writes the rig's `ENVOY_NOTIFICATIONS` stream for the `tree-stop` scenario of [`single-node-acceptance.sh`](../single-node-acceptance.md#the-tree-stop-scenario).
It talks to the rig's NATS directly, as Dispatch and the daemon do, with no credential, since the rig's NATS takes none.

```sh
bun scripts/e2e/lib/tree-stop-events.ts events --nats URL --project KEY --issue KEY
bun scripts/e2e/lib/tree-stop-events.ts withhold --nats URL --seq N
bun scripts/e2e/lib/tree-stop-events.ts deliver --nats URL --held FILE
bun scripts/e2e/lib/tree-stop-events.ts consumers --nats URL --project KEY
```

- `events` prints one JSON line for each stored Dispatch event of the issue, in stream order: `stream_seq`, `subject`, `event_id`, `type`, `dispatch_seq` (the event's own `seq`), `parent` and `changed` (from the event's payload).
  It reads both forms of the issue's subjects, `notifications.dispatch.issue.<KEY>.>` and `notifications.dispatch.issue.<PROJECT>.<KEY>.>`, each with one ordered consumer of its own, and fails when either holds more than the 1000 messages one read takes.
  A stored message under those subjects that is no Dispatch event of the issue is counted on stderr and left out.

- `withhold` takes the message at stream sequence `N` out of the stream and prints what `deliver` needs to store it again, so that no consumer takes the event at its own time.
  A message stored again under the event id of an event the daemon already applied is acknowledged as a duplicate before the workflow sees it (`packages/daemon/internal/intake/consume.go`), so an event that must reach the workflow late is held back rather than replayed.
  It prints `from_seq`, `subject`, `event_id` (the envelope's), `original_msg_id`, `header` (every header but the `Nats-*` ones, as pairs of a name and a value), `data` (the message's bytes in base64), `withheld` (the stream no longer answers `N`) and `stream_answer` (`no message found` when the stream holds no `N` after the delete, else empty).
  It refuses a message that carries no `event_id` before it deletes anything, and fails where the stream keeps the message.

- `deliver` stores the message `withhold` printed, read back from `FILE`: the same subject, the same bytes and the same headers, under a `Nats-Msg-Id` of its own (the original's, or `seq-N`, with `.late.<milliseconds>` added), so the stream's duplicate window does not drop it.
  It prints `from_seq`, `subject`, `event_id`, `original_msg_id`, `msg_id`, `stream`, `seq` (the copy's), `duplicate` (the stream's answer), and `same_subject` and `same_data`, which it reads back from the stored copy.
  The copy carries the original's event id and Dispatch sequence, and, since no consumer took the message before it was withheld, it is that event's first delivery, late.
  It refuses a `FILE` that is no answer of `withhold` whose message left the stream.

- `consumers` prints a JSON array of the daemon's Dispatch durable consumers on the stream: each whose name is `legion-go-<PROJECT>-dispatch`, or that name with a `~` generation suffix, or whose metadata names it.
  Each entry holds `name`, `filters`, `ack_floor` and `delivered` (stream sequences), `num_pending`, `num_ack_pending` and `num_redelivered`.
  An empty array means it found no such consumer.

It exits 0 with its answer, 1 when NATS or the stream refuses a read or a write, and 2 on a usage error.
