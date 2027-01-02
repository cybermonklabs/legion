# lib/tree-stop-events.ts

Reads and writes the isolated rig's `ENVOY_NOTIFICATIONS` stream for stop and replay checks.
It talks to the rig's NATS directly, as Dispatch and the daemon do, with no credential, since the rig's NATS takes none.

```sh
bun scripts/e2e/lib/tree-stop-events.ts events --nats URL --project KEY --issue KEY
bun scripts/e2e/lib/tree-stop-events.ts capture --nats URL --seq N --issue KEY --dispatch-seq N --dispatch-event ID
bun scripts/e2e/lib/tree-stop-events.ts withhold --nats URL --seq N
bun scripts/e2e/lib/tree-stop-events.ts deliver --nats URL --held FILE
bun scripts/e2e/lib/tree-stop-events.ts consumers --nats URL --project KEY
```

- `events` prints one JSON line for each stored Dispatch event of the issue, in stream order: `stream_seq`, `subject`, `event_id`, `type`, `dispatch_seq` (the event's own `seq`), `parent` and `changed` (from the event's payload).
  It reads both forms of the issue's subjects, `notifications.dispatch.issue.<KEY>.>` and `notifications.dispatch.issue.<PROJECT>.<KEY>.>`, each with one ordered consumer of its own, and fails when either holds more than the 1000 messages one read takes.
  A stored message under those subjects that is no Dispatch event of the issue is counted on stderr and left out.

- `capture` reads the stream message at `--seq` and leaves it in place.
  It requires the issue key, sequence and numeric event ID from Dispatch, independently of the stream message.
  Its output includes the fields that `withhold` prints, with `withheld: false`, plus `captured: true`, `issue`, `dispatch_seq` and `dispatch_event`.

- `withhold` takes the message at stream sequence `N` out of the stream and prints what `deliver` needs to store it again, so that no consumer takes the event at its own time.
  The daemon uses the event's Dispatch identity to settle its effect once, so use `withhold` when the scenario needs the first delivery to arrive late.
  It prints `from_seq`, `subject`, `event_id` (the envelope's), `original_msg_id`, `header` (every header but the `Nats-*` ones, as pairs of a name and a value), `data` (the message's bytes in base64), `withheld` (the stream no longer answers `N`) and `stream_answer` (`no message found` when the stream holds no `N` after the delete, else empty).
  It refuses a message that carries no `event_id` before it deletes anything, and fails where the stream keeps the message.

- `deliver` reads the `capture` or `withhold` output from `FILE` and republishes the same subject, bytes and ordinary headers with a new `Nats-Msg-Id`.
  For a capture it first checks that the original frame still matches the stream, and includes `issue`, `dispatch_seq` and `dispatch_event` in the receipt.
  It prints `from_seq`, `subject`, `event_id`, `original_msg_id`, `msg_id`, `stream`, `seq` (the copy's stream sequence), `duplicate` (the stream's answer), and `same_subject` and `same_data`, which it reads back from the stored copy.
  Compare the original and copy stream sequences with the daemon's intake receipt logs to prove it received both.

- `consumers` prints a JSON array of the daemon's Dispatch durable consumers on the stream: each whose name is `legion-go-<PROJECT>-dispatch`, or that name with a `~` generation suffix, or whose metadata names it.
  Each entry holds `name`, `filters`, `ack_floor` and `delivered` (stream sequences), `num_pending`, `num_ack_pending` and `num_redelivered`.
  An empty array means it found no such consumer.

It exits 0 with its answer, 1 when NATS or the stream refuses a read or a write, and 2 on a usage error.
