# first-message-phase.sh

Run the whole daemon with this checkout's listener, scratch Dispatch, PostgreSQL, NATS and Oh My Pi workers.
The proof holds the tester's role registration so Envoy retains the first message. It completes the implementer's phase through the Legion tool and checks that the tester receives its testing task while that message is still pending.
After registration, the same tester session and process take the retained message once.

```sh
LEGION_OMP_PATH=/opt/omp/bin/omp \
  LEGION_TEST_PG_DSN='postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable' \
  bash scripts/e2e/first-message-phase.sh
```

The proof uses a scripted model, a GitHub stand-in and local worker processes, not Kubernetes issue pods.
Set `FIRST_MESSAGE_PHASE_EVIDENCE_DIR` to keep the transcript.
Other inputs and teardown follow [lib/live-rig.sh](lib/live-rig.md).
