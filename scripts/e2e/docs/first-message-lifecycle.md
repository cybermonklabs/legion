# first-message-lifecycle.sh

This proof runs the whole daemon with Kubernetes pause configuration, local Oh My Pi workers, a real listener, scratch Dispatch, PostgreSQL and NATS.
During a project pause it marks one tree closed or gives an in-workflow tree a lingering deadline, publishes a kept message and checks that the acknowledged wake produced no start.
On a live tree the pause holds the tester's Dispatch task start after the implementer's report; after the pause ends the tester starts from that task and must receive its message.

```sh
LEGION_OMP_PATH=/opt/omp/bin/omp \
  LEGION_TEST_PG_DSN='postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable' \
  bash scripts/e2e/first-message-lifecycle.sh
```

Pass `closed` or `lingering` to run one case.
The workers run locally, not in Kubernetes.
Set `FIRST_MESSAGE_LIFECYCLE_EVIDENCE_DIR` to keep the transcript.
For inputs and teardown see [lib/live-rig.sh](lib/live-rig.md).
