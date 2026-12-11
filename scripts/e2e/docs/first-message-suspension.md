# first-message-suspension.sh

This proof runs the whole daemon with a real listener, scratch Dispatch, PostgreSQL, NATS and local Oh My Pi workers. It starts a future tester with a retained message, suspends it through the operator route or a controller grant, and waits for a second kept wake to be acknowledged. The suspension must remain and no new process or start may appear. An authorized resume must start the same session once and deliver the held message.

```sh
LEGION_OMP_PATH=/opt/omp/bin/omp \
  LEGION_TEST_PG_DSN='postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable' \
  bash scripts/e2e/first-message-suspension.sh
```

Pass `operator` or `controller` to run one case. The controller route is driven with a registered controller grant; no controller process runs. The workers run locally, not in Kubernetes. Set `FIRST_MESSAGE_SUSPENSION_EVIDENCE_DIR` to keep the transcript. For inputs and teardown see [lib/live-rig.sh](lib/live-rig.md).
