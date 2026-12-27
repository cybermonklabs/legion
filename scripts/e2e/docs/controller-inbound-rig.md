# controller-inbound-rig.sh

This proof sends eight inputs to the controller of a scratch Legion project.

- An agent sends a session message and a role message through the listener, mentions the controller in Dispatch, and replies to its Dispatch thread.
  The daemon operator sends a task; this does not test task delivery under an agent's identity.

- A person sends a direct Dispatch message, mentions the controller role in a comment, and replies to its Dispatch thread.
  A separate settings read keeps an ordinary configured session and omits the controller's session.

The test asserts one transcript input per send, with a model reply on that input's branch.
It also checks that an invalid direct-message mode returns HTTP 400 and does not reach the session.
Dispatch settles a comment on an issue routed to the controller and an answer on a different agent's ask that the controller follows.
The person then sends the direct message and the same controller starts a turn before the test checks for copies.
Neither copy appears in the controller's inbox or transcript, and the ask's author receives the answer.
A direct message can appear as typed input rather than as an Envoy card.

The search send scenario reads the intake session while it does not hold a controller role.
It checks that the automatic search message reaches this ordinary session.
The same session then takes a controller role before Dispatch receives the next automatic search message.
The relay refuses that message without sending it.
A person then addresses an issue message directly to the same session and it starts a turn.
The rig checks both the inbox and transcript for the refused search message.
This scenario calls the Dispatch API directly.
It does not run an older browser tab.

## Run

Run in a build job with a private loopback PostgreSQL server and the pinned Oh My Pi executable.
The daemon's [live rig guide](../../../packages/daemon/internal/daemon/RIG.md) lists the tools and test database requirements.

```sh
bun install --frozen-lockfile &&
LEGION_TEST_PG_DSN="$LEGION_TEST_PG_DSN" LEGION_OMP_PATH="$LEGION_OMP_PATH" \
  bash scripts/e2e/controller-inbound-rig.sh
```

Unset `LEGION_E2E_MODEL_KEY_FILE` and `LEGION_E2E_MODEL_KEY_COMMAND`.
The proof uses the rig's scripted model, not a model service.

The script builds and runs this checkout's Envoy listener and Dispatch server.
Dispatch uses a separate database on the test server.
The real Legion daemon starts the root architect and controller through its worker shim.
Both sessions run the checkout's plugins in Oh My Pi.
The person signs in to the scratch server.
The thread root uses the test broker's credential for the actual controller session.

The last line of a passing run is `controller inbound rig e2e: PASS in <n>s (evidence: <dir>)`.
Set `CONTROLLER_INBOUND_EVIDENCE_DIR` to choose the directory.
See `proof.log` for each matched transcript entry and `dispatch.log` for the server log.
`listener.txt` and `dispatch.txt` name the source base and record the binaries' build settings.

For a build job that produces binaries for another host, follow the [checkout build instructions](./lib/live-rig.md).
The bundle also needs `driver`, `legion` and `fixturebuckets` from the same working tree.
