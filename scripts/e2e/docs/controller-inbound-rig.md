# controller-inbound-rig.sh

Install the checkout's dependencies with `bun install --frozen-lockfile` and use a scratch PostgreSQL server on loopback.
Set `LEGION_TEST_PG_DSN` to that server and `LEGION_OMP_PATH` to the native Oh My Pi executable.
The script builds NATS if `LEGION_E2E_NATS_BIN` does not name a binary.
See [the common rig](../../../packages/daemon/internal/daemon/RIG.md) for shared inputs and build options.

```sh
CONTROLLER_INBOUND_EVIDENCE_DIR="$evidence" bash scripts/e2e/controller-inbound-rig.sh
```

The rig boots a daemon and its project controller with the pinned Envoy listener and a scripted model.
It uses the operator endpoints to pause and resume the project.
A message addressed to the controller reaches its transcript and the listener's stream before the pause.
The rig waits for the operator's pause to stop the controller and checks that the same session returns after the resume.
Another addressed message reaches that session's transcript and the listener's stream.
The test fails if a pause or resume notice appears in either place.

Run `bash scripts/e2e/controller-inbound-rig.sh --control pause` and `bash scripts/e2e/controller-inbound-rig.sh --control resume` with a new evidence directory for each.
Each control queues the old notice again and lets the sender publish that kind.
It applies its patch to a separate copy of the checkout.
It succeeds only if the proof fails with one receipt and one transcript card for that notice, and the rig tears down cleanly.
The controls build from their changed sources and do not accept `LIVE_RIG_PREBUILT`.

The evidence directory contains `proof.log`, `daemon.log`, the listener build information, and the pane logs.
A control also saves its patch, dependency installation log, and launcher log.
