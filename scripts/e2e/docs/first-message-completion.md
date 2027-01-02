# first-message-completion.sh

This proof runs the whole daemon with a real listener, scratch Dispatch, PostgreSQL, NATS and local Oh My Pi workers.
A report from another session for the implementer's attempt must get Dispatch's refusal `RUN_REPORT_FORBIDDEN` and leave the attempt unreported.
The implementer's own report then stands, and the tester starts from its Dispatch task and receives the retained message.
The tester's Legion tool then sends a task report with the implementer's report identity.
Dispatch must refuse it because a report requires the launch's exact worker session, and the implementer's receipt must stay unchanged.
The model and GitHub responses are stand-ins; Dispatch holds the handoff records.

```sh
LEGION_OMP_PATH=/opt/omp/bin/omp \
  LEGION_TEST_PG_DSN='postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable' \
  bash scripts/e2e/first-message-completion.sh
```

The workers run locally, not in Kubernetes.
Set `FIRST_MESSAGE_COMPLETION_EVIDENCE_DIR` to keep the transcript.
For inputs and teardown see [lib/live-rig.sh](lib/live-rig.md).
