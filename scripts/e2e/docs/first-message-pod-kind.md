# first-message-pod-kind.sh

This proof starts a whole daemon, a listener built from the checkout, scratch Dispatch, NATS and PostgreSQL.
It checks that PostgreSQL's `max_connections` is 400.
It launches the issue's agents in a real Legion Sandbox pod on a private kind cluster.
The model, GitHub App leases and leak-check download are test stand-ins; none supplies the message or the session transcript.

With no argument, the script runs three cases in order:

1. `first-message` checks the pod's role-init processes, the daemon's claims and the implementer's phase task in PostgreSQL before either message. It sends a retained Envoy message twice with the same key and posts a Dispatch comment. It reads the resulting sessions from PostgreSQL and checks their first work input and pod process identity.
2. `released-goal-wake-wrong-item` makes a different item on the same issue due first. The architect must release and resume, and its original Oh My Pi session must record that other item's wake. The script requires the Go test to fail with `wrong goal wake reached the continued session`; a setup error, a skip, a timeout or an unexpected pass fails the run.
3. `released-goal-wake` makes the selected item due after the architect's claim is released and its original pod deleted. Dispatch targets the architect's role. The original session runs in a replacement pod and records the selected goal, issue, item, revision and wake ID. Replaying the exact stored envelope on the session's subject produces a new JetStream sequence; the host must acknowledge both deliveries and write only one card.

Run from an amd64 Linux checkout with Docker, a standalone `kubectl` binary on `PATH` (the driver mounts it in its container), curl, jq, zstd, tar with zstd support, Git, bun, openssl and the head worker image available by digest. Install the checkout's dependencies with `bun install --frozen-lockfile --ignore-scripts` first.

```sh
LEGION_E2E_IMAGE='<head image>@sha256:<digest>' \
  bash scripts/e2e/first-message-pod-kind.sh
```

Without `LEGION_E2E_IMAGE`, the script resolves the digest of the checkout's head worker image.
The existing `E2E proofs` workflow prepares that image before running the same no-argument command in the `first-message-pod-kind` job. To run it on a pushed branch:

```sh
gh workflow run e2e.yaml --repo cybermonklabs/legion --ref BRANCH -f script=first-message-pod-kind
```

The cases share one kind cluster, worker image and PostgreSQL container. Each gets its own database, NATS server and scratch Dispatch. The two wake cases reuse the first case's compiled test driver, pinned listener, listener grants and `nats-server`. The script clears the previous case's pods and volumes before the next case, and removes the cluster and container at exit.
The daemon trades through its own token broker; the pods use the kind cluster's [test secrets broker](./lib/kind-broker.md#libkind-brokersh) over HTTPS. Each case must register at least one pod session there.

Set `FIRST_MESSAGE_POD_EVIDENCE_DIR` to choose the evidence directory. With no selector, look for `<case>/proof.log` and `<case>/daemon.log` under it, alongside the shared `fake-broker.log`. The hosted job uploads them with `output.log` in the `e2e-first-message-pod-kind-<run-id>-<attempt>` artifact, including on failure.
Set `LEGION_E2E_RACE=1` to build the daemon test driver with the race detector; the listener runs separately without it.

To run one case, pass `first-message`, `released-goal-wake-wrong-item` or `released-goal-wake` as the sole argument. A single case writes `proof.log` directly under the evidence directory. The standalone wrong-item control exits nonzero; require the exact assertion in its `proof.log` before counting it as a successful control.
