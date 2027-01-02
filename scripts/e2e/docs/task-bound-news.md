# task-bound-news.sh

The live proof of INFRA-10393: a worker whose claim holds an active task binding hears an approved design's news only through the task path.
The driver boots the whole daemon through the same `run` function as `legion start`, on the approved version news harness of [`approved-version-news.sh`](approved-version-news.md#approved-version-newssh)'s part one.
It runs against the real Dispatch server this checkout builds, its events on a `nats-server` of the run's own, with the real HTTP API, PostgreSQL store, outbox and JetStream consumers, and claimant connections of its own.

The driver seeds one design-gated root at `implementing`.
The implementer's active task binding is a `task_agent_launches` row the driver inserts, as `newsReconcileRig.launch` in `internal/daemon/design_news_task_owned_test.go` does.
The daemon's own task path binds a launch only for a task attempt that Dispatch's task workflow reports (`store.ReserveTaskLaunch`), and the scratch Dispatch holds none for this tree.
The proof matches the seam's log line as written text, not as the Go constant, so the same proof builds on a tree without the seam, as a control.

| Step | What the driver checks |
| :--- | :--- |
| `i-the-implementers-claim-holds-an-active-task-launch` | The implementer's claim holds one task launch with `ended_at` null, and the architect's claim holds none. |
| `ii-the-workers-news-goes-only-through-the-task-path` | A person approves version 2 of the spec and the gate opens at version 2. The daemon queues the implementer no news-only supervise start and logs no legacy news-only start for it. It logs the seam's line (`QueueTaskClaimApprovalNews`) naming the claim. The implementer's connection is sent nothing, and its holder told rows stay below version 2, so the news stays owed. |
| `iii-the-architect-gets-its-news-start-and-begins-no-turn` | The architect gets its news start naming version 2. Its connection acks the prompt and begins no turn, so the start stays unconfirmed and the architect told rows stay below version 2. |
| `iv-another-version-then-a-restart-on-the-same-store` | A person approves version 3, which changes the Design section again, and the seam's line is logged for the worker again. The architect's news start stays held and unconfirmed. The daemon stops and boots again on the same store, and both connections say hello again. |
| `v-the-confirmed-resend-credits-no-old-news` | The held start is sent again, its news read again: it names version 3. Once a turn confirms it, its stored carried copy is never the copy of the prompt acked before the restart, and the architect told rows mark version 3 told only if the confirmed prompt carried it. Across both approvals and the restart, the implementer is queued no news-only start. |

No Bazel target runs this proof.
Supply a [loopback PostgreSQL](lib/loopback-dsn.md) address in `LEGION_TEST_PG_DSN`, or in `DATABASE_URL`, which the script copies to `LEGION_TEST_PG_DSN` when that is unset.
The script exits 2 during prerequisites if the address is outside loopback.
It starts a NATS server of its own with JetStream on a loopback port, and it needs jj 0.38 or later, as the daemon's boot does.

```sh
LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  bash scripts/e2e/task-bound-news.sh
```

The [proof script](../task-bound-news.sh) runs `TestATaskBoundWorkersNewsGoesOnlyThroughTheTaskPathLive` with the `e2e` build tag, with a deadline of 20 minutes.
It builds the driver and uses `LEGION_E2E_NATS_BIN` when supplied.
Otherwise it builds the NATS version pinned by Envoy.
The script prints the evidence directory and accepts `TASK_BOUND_NEWS_EVIDENCE_DIR` to set it explicitly.
The directory holds the transcript, proof output, NATS log and daemon log from the [shared runner](lib/live-daemon-proof.md).
