# first-message-receipt.sh

Run the whole daemon with this checkout's listener, a scratch Dispatch, PostgreSQL, a NATS server and real Oh My Pi workers.
The driver checks that future tester and reviewer claims are absent before a message and after daemon boot.
It sends an Envoy message and a Dispatch comment to those roles and checks that neither starts a worker.
After the implementer's report it waits until Dispatch confirms the tester's and the reviewer's launches, and checks that each message reaches the session of that launch exactly once, in one process.

```sh
LEGION_OMP_PATH=/opt/omp/bin/omp \
  LEGION_TEST_PG_DSN='postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable' \
  bash scripts/e2e/first-message-receipt.sh
```

The run uses the stand-in model and keeps its transcript under `FIRST_MESSAGE_RECEIPT_EVIDENCE_DIR` when set.
The remaining inputs and teardown follow [lib/live-rig.sh](lib/live-rig.md).
This receipt proof does not check predecessor completion, phase advancement or Kubernetes issue-pod placement.
