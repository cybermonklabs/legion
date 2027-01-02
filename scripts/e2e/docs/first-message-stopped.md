# first-message-stopped.sh

This proof runs the whole daemon with a real listener, scratch Dispatch, PostgreSQL, NATS and local Oh My Pi workers.
It moves one issue to Backlog, publishes a kept message to its future tester, waits for the daemon to acknowledge the wake and checks that no start or claim was created.
On a second issue the tester starts from its Dispatch task after the implementer's report and must receive its message through the same listener.

```sh
LEGION_OMP_PATH=/opt/omp/bin/omp \
  LEGION_TEST_PG_DSN='postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable' \
  bash scripts/e2e/first-message-stopped.sh
```

The workers run locally, not in Kubernetes.
Set `FIRST_MESSAGE_STOPPED_EVIDENCE_DIR` to keep the transcript.
For inputs and teardown see [lib/live-rig.sh](lib/live-rig.md).
