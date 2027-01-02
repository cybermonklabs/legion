# first-message-scope.sh

Run the whole daemon with this checkout's listener, scratch Dispatch, PostgreSQL, NATS and local Oh My Pi workers.
The proof creates a real issue in another scratch Dispatch project and seeds its running task, then publishes kept messages to that issue, an unassigned role, an unknown issue and a token of another project.
It waits for each listener wake report to be acknowledged before checking that no worker was created.
It then sends a message to an assigned future role, records the implementer's report, and checks that the role started from its Dispatch task receives the message, using the same listener and claim reader.

```sh
LEGION_OMP_PATH=/opt/omp/bin/omp \
  LEGION_TEST_PG_DSN='postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable' \
  bash scripts/e2e/first-message-scope.sh
```

The worker processes run locally, not in Kubernetes.
Set `FIRST_MESSAGE_SCOPE_EVIDENCE_DIR` to keep the transcript.
For inputs and teardown see [lib/live-rig.sh](lib/live-rig.md).
