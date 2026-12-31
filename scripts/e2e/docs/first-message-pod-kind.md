# first-message-pod-kind.sh

This proof starts a whole daemon, a listener built from the checkout, scratch Dispatch, NATS and PostgreSQL.
It checks that PostgreSQL's `max_connections` is 400.
It launches the issue's agents in a real Legion Sandbox pod on a private kind cluster.
The model, GitHub App leases and leak-check download are test stand-ins; none supplies the message or the session transcript.

Before either message, the proof checks the real pod's role-init processes, the daemon's claims and the implementer's phase task in PostgreSQL.
It then sends a retained Envoy message and a Dispatch comment and checks that neither starts a worker before Dispatch makes its task ready.
The Envoy publish is repeated with the same key.
It then makes the tester's and the reviewer's Dispatch tasks ready and waits until Dispatch confirms each launch.
Through the PostgreSQL session reader it waits for each kept text in the session of that confirmed launch, in any of its inputs.
Once each start and its replays have settled, it checks that the issue pod runs one process for each role.
It then reads both sessions again and requires each kept text there exactly once, counted over every occurrence in every input.

Run from an amd64 Linux checkout with Docker, kubectl, curl, jq, zstd, tar with zstd support, Git, bun, openssl and the head worker image available by digest:

```sh
LEGION_E2E_IMAGE='<head image>@sha256:<digest>' \
  bash scripts/e2e/first-message-pod-kind.sh
```

Without `LEGION_E2E_IMAGE`, the script names the head worker image of the checkout's commit.
The proof itself runs in a container of that image on the kind network, beside the run's PostgreSQL.
The daemon is on `dispatch_token_broker`: its `runtime.kubernetes.agent_secrets` is [`lib/kind-broker.sh`](./lib/kind-broker.md#libkind-brokersh)'s fake broker, which `bun` bundles and the cluster serves over https under a CA `openssl` makes.
No launch carries scratch Dispatch's bearer, and the script's last check fails a run in which the daemon registered no role's session at the broker.

The run creates its own kind cluster and PostgreSQL container and removes both at exit.
The PostgreSQL container gets `--cpus 2 --memory 2g --shm-size 1g` and keeps its data directory on `tmpfs`.
Its password is generated for the run and reaches PostgreSQL and the driver container through `--env-file` files written under `umask 077`.
The run removes PostgreSQL's file once the container has started, and the driver's file once the driver has exited.
The driver reaches PostgreSQL in that container's network namespace, so no port is published.
The exit removes the container with `docker rm -f -v`.
Set `FIRST_MESSAGE_POD_EVIDENCE_DIR` to choose the evidence directory.
Set `LEGION_E2E_RACE=1` to build the daemon test driver with the race detector; the listener runs separately without it.
