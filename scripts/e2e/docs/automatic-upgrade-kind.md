# automatic-upgrade-kind.sh

This proof boots the Legion daemon and real workers on a private Kubernetes in Docker (kind) cluster with Agent Sandbox and gVisor.
The daemon starts on a worker image made from a published one and this checkout's plugins, and restarts configured with a second digest made by adding a label to the first image.
The driver verifies the image change itself, without changing resources or adding a role slot.

## Cases

- Published, dirty and unpushed run against separate issue pods.
  The driver records the checkout and origin commit IDs and confirms the expected working-copy state before each update.
  An operator obtains a controller grant and explicitly requests an update for that pod.
  The worker answers the actual round and the driver watches the old pod disappear and the new image start.

- Ordinary image drift runs without a replacement request.
  The daemon reads the real runtime's image-only drift and keeps the quiet pod.

- Stale target recreates the real Pod with a new Kubernetes identity, under the same Sandbox owner, after the old identity reaches the replacement call.
  The old request must not delete the new pod.

- An active turn and an asynchronous writer are separate cases.
  Each reaches a worker answer before the observation window.
  The writer starts in the answering turn, after the answer, under the pod's shared `/legion/scratch/tmp`.
  Oh My Pi's plugin reports background work when what it reads of its jobs changes and at the end of a run, and a run that waits on its job has not ended, so only a job that starts after the answering turn began is reported after that turn.
  The driver then needs two sweeps that hold the round on that reported writer, not on a missing report.
  The turn remains open or the writer keeps writing until the driver clears that activity.
  Then the pod must be replaced.

- The due case starts the implementer's task with a pushed commit, an unpushed local commit on top of it and an open person request.
  The driver records the pod, task, session, both commits and the request, then holds the implementer in its first turn.
  The daemon restarts on the new image, and the operator identity obtains a grant and requests the update for that pod; no controller session takes part.
  The worker does not answer, so the round reaches its bound while the local commit is still unpushed.
  The pod must be replaced at the bound.
  The round's `legion.dev/round-displaced-pod` mark only names that decision, so after it the API server must accept the eviction of the old pod by its UID, the old UID must be gone, and one pod with another UID must run on the new image.
  The implementer's first turn in the new pod must arrive with no prompt from the driver or a person, in the same session, carrying its earlier calls.
  The new workspace must hold the pushed commit, and the request must still be open.
  The report lists each recorded item before and after the replacement.

- The dirty case also closes a dirty child through its Dispatch close event and previews and releases the root through `legion project release`.
  The preview preserves the pod, processes and claim without publishing or recording a release.
  The release asks the role nothing and sends no push request; it stops the role and deletes the pod.

The driver observes worker-stream requests, Kubernetes operations and Dispatch asks and notices.
It also reads the actual pod identity, Sandbox ownership and the new image from Kubernetes.
The fixture's own `kubectl exec` uses a separate client.
The model stand-in attributes each turn by the role topic its worker addressing names as the role's own.
The project's controller gets no such addressing, so the final check fails on a controller launch and on every turn whose prompt names no own role topic.

## Run the proof

Use an x86-64 Linux runner with Docker, Go, Git, Bun, OpenSSL, `jq`, `kubectl`, `curl`, `zstd`, GNU tar with `--zstd`, `awk`, `sha256sum` and `sha512sum`.
The driver starts private PostgreSQL and NATS services, a model stand-in, a repository server and a [test secrets broker](./lib/kind-broker.md#libkind-brokersh).
It requires no production credentials.

The script builds the daemon and command from the recorded checkout.
It starts from a pinned published worker image.
It replaces that image's `/opt/legion/bin/legion` with the checkout's build, and its `/opt/legion/pi-envoy`, `/opt/legion/pi-legion`, `/opt/legion/claude-envoy` and `/opt/legion/codex-envoy` with the plugins packed and built from the checkout, as `packages/daemon/docker/worker.Dockerfile` builds them, and loads the result into the cluster without a registry.
A pod's launcher must match the pod layout the daemon writes, the daemon's image probe refuses a pi-envoy whose plugin interface differs from pi-legion's (`packages/pi-shared/src/interface.ts`), and the Codex plugin carries its own copy of Claude Envoy's channel server (`scripts/build.ts --codex-out … --dist`), so none of the five may stay the pinned image's.
`replacement-helper-read-logs-only` has no subject on this engine: it needs the old launcher's helper read, which the checkout's daemon and launcher no longer have (`packages/daemon/internal/api/contract_20261224003906_no-sandbox-check.go`).
The replacement image adds only a label to that first image.
`LEGION_E2E_IMAGE` overrides the pinned worker digest.
The Claude Envoy build needs the Bun of `.bun-version`: the script runs `bun` from `PATH` when it is that version, and otherwise mise's `bun@<pin>`.
The script removes both local images when the run ends.
The daemon runs in a container on the kind network, outside the cluster, and reads a repository cache's health at its pod's address.
A Docker host does not route the cluster's pod range, so once the cluster is up the script routes it through the kind node where the host has no route for it ([`kind_sandbox_route_pods`](./lib/kind-sandbox.md#libkind-sandboxsh)), and the teardown removes only that route.
Without it the read times out and the update round waits for the cache until its case gives up.
The script also gives the driver's container a route to the pods' addresses through the kind node.
Before each driver run, the script reads CoreDNS's `/ready` at its pod address from the driver's container, so a missing route fails at once.

```sh
bash scripts/e2e/automatic-upgrade-kind.sh
bash scripts/e2e/automatic-upgrade-kind.sh --positive
bash scripts/e2e/automatic-upgrade-kind.sh --case ordinary
bash scripts/e2e/automatic-upgrade-kind.sh --control replacement-stale-uid
```

With no arguments, the script runs the independent faults before the unchanged daemon.
`--case` runs one unchanged fixture; `--positive` runs them all.
`--control` applies a single production patch in a private copy of the recorded source.
Failure to build, provision a fixture, or observe the named operation does not prove a control.

| Control | Defect the driver rejects |
| :--- | :--- |
| `replacement-read-logs-only` | The replacement runs a checkout probe and discards the result except for a log.
The pod replacement completes but its trace fails. |
| `replacement-helper-read-logs-only` | The replacement makes a real read through the old launcher.
The pod replacement completes but the worker-stream trace fails. |
| `replacement-dirty-old-hold` | The clean, published fixture still replaces.
The dirty fixture is actually read and held. |
| `replacement-stale-uid` | The final runtime check accepts the newer pod as the old request's target. |
| `replacement-ignore-active-turn` | The acknowledged update removes the pod while the turn is still open. |
| `replacement-ignore-background-writer` | The acknowledged update removes the pod with a running writer and no active turn. |
| `replacement-treat-nonbreaking-drift-as-due` | Ordinary image-only drift opens a round, though no role waits for a new pod, and the quiet pod turns over without an explicit update request. |
| `close-guard` | The issue suspension that a child's close queues waits for a confirmation. |
| `release-read` | Project release runs a checkout read in the pod. |
| `dry-run-stops` | Project release preview stops a live role. |
| `replacement-unpushed-old-hold` | The replacement reads the pod's checkout and keeps a pod whose commits are not all on a remote. The due fixture is read and held, and the check fails once the bound of the due case's replacement passes with no accepted eviction of the old pod's UID, the old pod still standing and no new pod; an eviction, the old pod's end or a replacement within that bound fails the control as a hold that did not keep the pod. The same build replaces the due pod whose work is all on the remote. |
| `replacement-waits-for-the-controller` | The due replacement waits for a scheduling message from the project's controller, which never comes. |
| `replacement-loses-the-task` | The end of the round drops the delivery of the task the replacement cut off, and the daemon's note of what the relaunch ended. |
| `replacement-loses-the-session` | The resume after the round's replacement starts a new session. |
| `replacement-loses-the-pushed-work` | The driver resets origin's issue branch once the old pod is gone, so the new workspace lacks the pushed commit. This control changes the driver, not the daemon. |

Run it on a Linux host with a privileged Docker daemon, as the [on-demand proof guide](running-proofs.md#proof-scripts) says.

`AUTOMATIC_UPGRADE_KIND_EVIDENCE_DIR` sets where the script keeps the transcripts, daemon logs, CLI responses and `report.json` with case-level observer counts, pod identities and Kubernetes operations.
The script uses a private cluster and removes it after the run.
