# first-message-removed.sh

This proof runs the whole daemon with Kubernetes pause configuration, local Oh My Pi workers, a real listener, scratch Dispatch, PostgreSQL and NATS. It removes the tester from a live plan either before the listener wake or after its start is queued during a project pause. The removed tester must not start; the remaining reviewer must receive its message through the same listener.

```sh
LEGION_OMP_PATH=/opt/omp/bin/omp \
  LEGION_TEST_PG_DSN='postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable' \
  bash scripts/e2e/first-message-removed.sh
```

Pass `before` or `after` to run one case. The workers run locally, not in Kubernetes. Set `FIRST_MESSAGE_REMOVED_EVIDENCE_DIR` to keep the transcript. For inputs and teardown see [lib/live-rig.sh](lib/live-rig.md).
