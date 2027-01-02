# first-message-failed-keep.sh

This proof runs the whole daemon with a real listener, scratch Dispatch, PostgreSQL, NATS and local Oh My Pi workers.
One run denies the listener's NATS writes to the kept lane, checks the resulting 404 `unclaimed` and NATS permission refusal, waits for the earlier unkept wake to be acknowledged, and verifies that no worker starts.
A second run keeps a message with the ordinary listener grant, and the tester started from its Dispatch task must receive it.

```sh
LEGION_OMP_PATH=/opt/omp/bin/omp \
  LEGION_TEST_PG_DSN='postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable' \
  bash scripts/e2e/first-message-failed-keep.sh
```

Pass `denied` or `permitted` to run one case.
The workers run locally, not in Kubernetes.
Set `FIRST_MESSAGE_FAILED_KEEP_EVIDENCE_DIR` to keep the transcript.
For inputs and teardown see [lib/live-rig.sh](lib/live-rig.md).
