# controller-inbound-rig.sh

This proof sends three Dispatch inputs to the controller of a scratch Legion project:

1. A person's direct message to the controller session.
2. A person's comment that mentions the controller role explicitly.
3. A person's reply to an issue comment that the controller session authored. The reply names no mention or delivery target.

The test asserts one transcript input per send, with a model reply on that input's branch. It also checks that an invalid direct-message mode returns HTTP 400 and does not reach the session. A direct message can appear as typed input rather than as an Envoy card.

The automatic-copy scenario submits a comment to an issue routed to the controller and answers an ask it follows.
It also publishes a comment on a topic the controller requested and comments on an issue the controller created.
The controller's transcript and inbox must not contain those four messages.
The architect receives the answer to its ask and the comment on the controller-created issue.
A later deliberate message must start a turn in the same controller session.

## Run

Run in a build job with a private loopback PostgreSQL server and the pinned Oh My Pi executable. The daemon's [live rig guide](../../../packages/daemon/internal/daemon/RIG.md) lists the tools and test database requirements.

```sh
bun install --frozen-lockfile &&
LEGION_TEST_PG_DSN="$LEGION_TEST_PG_DSN" LEGION_OMP_PATH="$LEGION_OMP_PATH" \
  bash scripts/e2e/controller-inbound-rig.sh
```

Unset `LEGION_E2E_MODEL_KEY_FILE` and `LEGION_E2E_MODEL_KEY_COMMAND`. The proof uses the rig's scripted model, not a model service.

The script builds and runs this checkout's Envoy listener and Dispatch server. Dispatch uses a separate database on the test server. The real Legion daemon starts the root architect and controller through its worker shim. Both sessions run the checkout's plugins in Oh My Pi. The person signs in to the scratch server. The thread root uses the test broker's credential for the actual controller session.

The last line of a passing run is `controller inbound rig e2e: PASS in <n>s (evidence: <dir>)`. Set `CONTROLLER_INBOUND_EVIDENCE_DIR` to choose the directory. See `proof.log` for each matched transcript entry and `dispatch.log` for the server log. `listener.txt` and `dispatch.txt` name the source base and record the binaries' build settings.

For a build job that produces binaries for another host, follow the [checkout build instructions](./lib/live-rig.md). The bundle also needs `driver`, `legion` and `fixturebuckets` from the same working tree.
