# child-adoption.sh

The proof starts Legion with three occupied admission slots, a loopback PostgreSQL server and a test-owned NATS broker.
The Dispatch fixture serves each issue update in its history at the same revision it publishes on `ENVOY_NOTIFICATIONS`.
The daemon uses its real admission, outbox and worker routes, with a fake runtime recording the processes it starts.

| Case | What the proof reads back |
| :--- | :--- |
| `queued-root-leaves-the-line` | A root joins a live tree after a reparent event. Its parent gives up the slot, the child takes it and starts its own architect, and the parent's architect receives the child-status notice. |
| `reparented-root-waits-for-a-slot` | A second root joins the tree and waits without a slot or architect. It starts when a slot becomes free. The parent can reclaim a slot when both children move to backlog. |
| `held-under-an-unreleased-child` | A root beneath an unreleased child stays out of the admission queue without a slot or architect even when a slot is free. |
| `child-of-an-ancestry-held-root-waits-with-it` | A child follows its ancestry-held root and neither can take a free slot. |
| `ancestry-held-past-a-parked-root-on-its-chain` | A root remains held when a parked root lies between it and the live tree in Dispatch. |
| `ancestry-held-root-queues-once-its-parent-leaves` | A root takes a free slot after its unrecorded parent leaves the live tree's ancestry. |
| `a-root-that-ran-keeps-queueing` | A former root takes a free slot even when Dispatch shows it beneath an unreleased child. |
| `ancestry-held-root-queues-once-a-recorded-ancestor-leaves` | A root takes a free slot after its recorded ancestor leaves the live tree. |

```sh
LEGION_TEST_PG_DSN='postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable' \
  bash scripts/e2e/child-adoption.sh
```

The script requires a loopback PostgreSQL server supplied by the caller, git, jj, awk and Python 3.
It builds the Go test driver and `nats-server` if the caller supplies no binaries.
Set `CHILD_ADOPTION_EVIDENCE_DIR` to keep the transcript, proof log and service logs in a named directory.
