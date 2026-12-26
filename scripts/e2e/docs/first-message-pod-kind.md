# first-message-pod-kind.sh

This proof starts a whole daemon, a listener built from the checkout, scratch Dispatch, NATS and PostgreSQL.
It checks that PostgreSQL's `max_connections` is 400.
It launches the issue's agents in a real Legion Sandbox pod on a private kind cluster.
The model, GitHub App leases and leak-check download are test stand-ins; none supplies the message or the session transcript.

Before either message, the proof checks the real pod's role-init processes, the daemon's claims and the implementer's phase task in PostgreSQL.
The fixture installs its final plan before it queues `Implement the issue.`, binding that delivery to the current implementing run's task, generation, role and recorded entry, including an entry of zero.
It records the run's launch-accounting baseline before the process starts, so the first actual launch establishes the run's profile.
It then sends a retained Envoy message and a Dispatch comment, reads each resulting session through the PostgreSQL session reader, and checks the first work input and the pod's process identity.
The Envoy publish is repeated with the same key while the tester's role registration is held, and each kept wake must be acknowledged by the daemon before that registration proceeds.
After the first-message start rows finish, the proof waits for the listener's retained-message cursor to pass the role's last kept copy with no outstanding claim or unconfirmed forward.
It then sends a distinct direct message to the same session and waits for that message in PostgreSQL, the session consumer's acknowledgement floor to pass it, and no pending or unacknowledged frames.
Only then does it require exactly one parsed work input containing the original Envoy marker.
The Dispatch comment still starts the future reviewer through its ordinary mention path.
First-input failures report whether parsed work input exists and which fixture-controlled text appears in input zero, without printing the raw transcript or other input text.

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
Set `FIRST_MESSAGE_POD_EVIDENCE_DIR` to choose the evidence directory.
Set `LEGION_E2E_RACE=1` to build the daemon test driver with the race detector; the listener runs separately without it.
