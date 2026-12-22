# controller-inbound-rig.sh

By default, this proof sends three Dispatch inputs to the controller of a scratch Legion project:

1. A person's direct message to the controller session.
2. A person's comment that mentions the controller role explicitly.
3. A person's reply to an issue comment that the controller session authored. The reply names no mention or delivery target.

The test asserts one transcript input per send, with a model reply on that input's branch. It also checks that an invalid direct-message mode returns HTTP 400 and does not reach the session. A direct message can appear as typed input rather than as an Envoy card.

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

## Root architect death and project pause

Run these commands separately in Linux build Jobs with the same PostgreSQL, Oh My Pi and tool requirements as above. The controls also require `git show 0830f000a127` to work in the checkout, and must build from source (`LIVE_RIG_PREBUILT` unset).

```sh
bash scripts/e2e/controller-inbound-rig.sh s7
bash scripts/e2e/controller-inbound-rig.sh --control root-death
bash scripts/e2e/controller-inbound-rig.sh --control pause
bash scripts/e2e/controller-inbound-rig.sh --control resume
```

The `s7` scenario kills only the Oh My Pi process of a scratch root architect while its model turn is in progress. The daemon launches a replacement that resumes the same session and transcript. That transcript has one answered `worker-died` notice; the listener's payload names the architect and acceptance phase, with the cause, runtime account and failure counts.

The scenario pauses and resumes the project through the operator's HTTP routes. The daemon's state must show the same pause ID first open, then ended by the operator. Before the death and after each action, a separate Envoy role message must start a model turn in the same controller session. The test waits for any matching daemon outbox rows to settle before sending each post-action message. It requires zero `worker-died`, `project-paused` and `project-resumed` deliveries to that controller.

Each control rebuilds the driver in a fresh scratch copy, restoring only the selected original send and letting only that notice kind through the outbox's retirement check. The command succeeds only when the driver fails on the selected notice in the controller transcript, after checking the architect, pause, resume and live controller messages. A build failure, a missed receipt or a failed teardown fails the control.

Use a new `CONTROLLER_INBOUND_EVIDENCE_DIR` for each run. A control keeps `mutation.diff`, `install.log`, `proof.log` and `control.log` there, and prints the location of its scratch source copy.

## Escalation to a parent architect

Run `bash scripts/e2e/controller-inbound-rig.sh s9` under the same requirements.
The daemon applies a child architect's escalation of a held issue. The parent architect's transcript must show the escalation starting a turn.
The controller must answer a separate message before and after the escalation but must not receive the held notice.
