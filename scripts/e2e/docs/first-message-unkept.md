# first-message-unkept.sh

This proof runs the whole daemon with a real listener, scratch Dispatch, PostgreSQL, NATS and local Oh My Pi workers.
It publishes a message with `keep: false` to an assigned future role, waits for the listener's unkept wake to be acknowledged, and checks that no start or claim was created.
The listener then keeps the next message, and the role, started from its Dispatch task after the implementer's report, must receive that message once and never the unkept one.

```sh
LEGION_OMP_PATH=/opt/omp/bin/omp \
  LEGION_TEST_PG_DSN='postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable' \
  bash scripts/e2e/first-message-unkept.sh
```

The workers run locally, not in Kubernetes.
Set `FIRST_MESSAGE_UNKEPT_EVIDENCE_DIR` to keep the transcript.
For inputs and teardown see [lib/live-rig.sh](lib/live-rig.md).
