# child-adoption.sh

This proof boots the daemon over PostgreSQL and JetStream. It stores issue changes in a Dispatch stand-in and delivers their Dispatch envelopes over the notification stream. It reads the daemon's state and issue records after the consumer commits each event.

| Step | What the proof requires |
| :--- | :--- |
| `link-does-not-take-a-live-trees-member` | A committed link changes the parent shown by Dispatch, but it does not transfer execution from another live tree. |
| `queued-root-joins-on-parent-link` | A labelled root waits while admission is full. A committed link to a live parent puts it in that tree. When capacity is available, it starts on a slot with its own architect. |
| `parked-subtree-joins-without-starting` | A member and its descendant join the new tree at their original generations. The sibling stays in the old tree. Neither moved issue launches a worker. |

A parent link changes placement, not status. For paused work, set the issue's status separately in Dispatch with the appropriate authority before it can run.

```sh
LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  bash scripts/e2e/child-adoption.sh
```

The script uses the caller's PostgreSQL server and starts its own `nats-server`; set `LEGION_E2E_NATS_BIN` to use a specific binary. It requires Go, Git, jj 0.38 or later, awk and Python 3. `CHILD_ADOPTION_EVIDENCE_DIR` keeps the proof output in the named directory.

[`lib/live-daemon-proof.sh`](./lib/live-daemon-proof.md#liblive-daemon-proofsh) runs the prerequisites, broker, driver and proof checks. A passing run prints `child adoption e2e: PASS`; the first failing step names what it read instead.
