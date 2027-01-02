# first-message-revalidate.sh

This proof runs the whole daemon with Kubernetes pause configuration, a local worker runtime, a real listener, scratch Dispatch, PostgreSQL and NATS.
During a project pause it sends a kept message to the tester of each of two issues and records each implementer's report, and checks that the pause holds both testers' Dispatch task starts.
It moves one issue to Backlog before resuming.
The tester of the issue in Backlog must not start; the tester of the live issue is the positive control: it starts from its task after the resume and must receive its message.

```sh
LEGION_OMP_PATH=/opt/omp/bin/omp \
  LEGION_TEST_PG_DSN='postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable' \
  bash scripts/e2e/first-message-revalidate.sh
```

The workers run locally, not in Kubernetes.
Set `FIRST_MESSAGE_REVALIDATE_EVIDENCE_DIR` to keep the transcript.
For inputs and teardown see [lib/live-rig.sh](lib/live-rig.md).
