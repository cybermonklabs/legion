# first-message-pod-kind.sh

This proof starts a whole daemon, a listener built from the checkout, scratch Dispatch, NATS and PostgreSQL.
It checks that PostgreSQL's `max_connections` is 400.
It launches the issue's agents in a real Legion Sandbox pod on a private kind cluster.
The model, GitHub App leases and leak-check download are test stand-ins; none supplies the message or the session transcript.

Before either message, the proof checks the real pod's role-init processes, the daemon's claims and the implementer's phase task in PostgreSQL.
It then sends a retained Envoy message and a Dispatch comment, reads each resulting session through the PostgreSQL session reader, and checks the first work input and the pod's process identity.
The Envoy publish is repeated with the same key.

Run from an amd64 Linux checkout with Docker, kubectl, curl, jq, zstd, tar with zstd support, Git, bun, openssl and the head worker image available by digest, after `bun install --frozen-lockfile` at the checkout's root.
The script refuses to start without `node_modules`, since the live rig packs the panes' plugins from the checkout only after the cluster is up and the image is loaded.
It also refuses a host `kubectl` that does not run in a container, such as a version manager's shim, since it mounts that file into its driver's container:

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
