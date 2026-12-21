# first-message-pod-kind.sh

This proof starts a whole daemon, a listener built from the checkout, scratch Dispatch, NATS and PostgreSQL.
It checks that PostgreSQL's `max_connections` is 400.
It launches the issue's agents in a real Legion Sandbox pod on a private kind cluster.
The model, GitHub App leases and leak-check download are test stand-ins; none supplies the message or the session transcript.

With no argument, the proof checks the real pod's role-init processes, the daemon's claims and the implementer's phase task in PostgreSQL before either message.
It then sends a retained Envoy message and a Dispatch comment, reads each resulting session through the PostgreSQL session reader, and checks the first work input and the pod's process identity.
The Envoy publish is repeated with the same key.

Run from an amd64 Linux checkout with Docker, a standalone `kubectl` binary on `PATH` (the driver mounts it in its container), curl, jq, zstd, tar with zstd support, Git, bun, openssl and the head worker image available by digest. Install the checkout's dependencies with `bun install --frozen-lockfile --ignore-scripts` first.

```sh
LEGION_E2E_IMAGE='<head image>@sha256:<digest>' \
  bash scripts/e2e/first-message-pod-kind.sh
```

Without `LEGION_E2E_IMAGE`, the script names the head worker image of the checkout's commit.
The proof itself runs in a container of that image on the kind network, beside the run's PostgreSQL.
The daemon is on `dispatch_token_broker`: its `runtime.kubernetes.agent_secrets` is [`lib/kind-broker.sh`](./lib/kind-broker.md#libkind-brokersh)'s fake broker, which `bun` bundles and the cluster serves over https under a CA `openssl` makes.
No launch carries scratch Dispatch's bearer, and the script's last check fails a run in which the daemon registered no role's session at the broker.

The run creates its own kind cluster and PostgreSQL container and removes both at exit.
Set `FIRST_MESSAGE_POD_EVIDENCE_DIR` to choose the evidence directory.
Set `LEGION_E2E_RACE=1` to build the daemon test driver with the race detector; the listener runs separately without it.

## Released architect's goal wake

Run the wrong-item control first:

```sh
LEGION_E2E_IMAGE='<head image>@sha256:<digest>' \
  bash scripts/e2e/first-message-pod-kind.sh released-goal-wake-wrong-item
```

Require a nonzero exit with `wrong goal wake reached the continued session` in `proof.log`. Dispatch makes another item on the same issue due first. The daemon must still release and resume the architect, and the same Oh My Pi session must record that other item's wake. A setup failure or timeout is not the expected failure.

Then run the selected item:

```sh
LEGION_E2E_IMAGE='<head image>@sha256:<digest>' \
  bash scripts/e2e/first-message-pod-kind.sh released-goal-wake
```

The test waits for Legion to delete the architect's pod and mark its claim released. A Dispatch check-in sets a time wait. The test follows the due event from Dispatch to the architect's role and into the original session's PostgreSQL transcript in a replacement pod. The card must contain the selected goal, issue, item, revision and wake ID. It then replays the exact stored envelope on the session's subject with a new JetStream sequence. The real host must acknowledge both copies but write only one card for that event.
