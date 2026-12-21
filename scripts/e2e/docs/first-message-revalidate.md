# first-message-revalidate.sh

This proof runs the whole daemon with Kubernetes pause configuration, a local worker runtime, a real listener, scratch Dispatch, PostgreSQL and NATS.
It queues first-message starts for two issues during a project pause, verifies that neither start is due, and moves one task to `left` before resuming.
The task that left must not acquire a worker; the still-live task must receive its message.
The second task is the positive control for resuming the queue.

```sh
LEGION_OMP_PATH=/opt/omp/bin/omp \
  LEGION_TEST_PG_DSN='postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable' \
  bash scripts/e2e/first-message-revalidate.sh
```

The workers run locally, not in Kubernetes.
Set `FIRST_MESSAGE_REVALIDATE_EVIDENCE_DIR` to keep the transcript.
For inputs and teardown see [lib/live-rig.sh](lib/live-rig.md).
