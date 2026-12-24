# controller-inbound-rig.sh

```sh
LEGION_TEST_PG_DSN='postgres://<user>@127.0.0.1:<port>/<scratch-database>?sslmode=disable' \
  CONTROLLER_INBOUND_EVIDENCE_DIR=<empty-directory> \
  bash scripts/e2e/controller-inbound-rig.sh
```

Use a scratch PostgreSQL database and a Linux host with Go, Bun, Git, Oh My Pi and NATS.
Set `LEGION_OMP_PATH` or `LEGION_E2E_NATS_BIN` if the installed binary is not on `PATH`.
The driver starts its own listener, Dispatch server and daemon from the checkout.
A scripted model drives the Oh My Pi panes without accessing a production service.
See [the common rig](../../../packages/daemon/internal/daemon/RIG.md) for the shared launcher and test database inputs.

`TestControllerInboundLive/escalation-custody` observes a held escalation on the parent architect's real transcript.
It repeats the same call and checks the notice appears once.
The daemon refuses to ask a person; the source architect opens its own Dispatch ask instead.
An ordinary addressed message reaches the controller before and after the escalation; the escalation never reaches it.

The script exits zero only after the scenario runs and passes and its processes stop.
The evidence directory contains `proof.log`, `daemon.log`, the listener build information and the pane logs.
