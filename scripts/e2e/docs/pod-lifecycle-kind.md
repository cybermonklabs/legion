# pod-lifecycle-kind.sh

This proof boots the Legion daemon and real workers on a private Kubernetes in Docker (kind) cluster with Agent Sandbox and gVisor.
It removes and keeps issue pods only through the daemon's own routes: a restart, a child's close in Dispatch, and `legion project release`.
No update round, pod update request or worker's update answer takes part.

The daemon reaches Kubernetes as its own ServiceAccount, `legion:legion-daemon`, through the driver's proxy.
The API server audits every request of that account, each pod `exec`, `attach`, `portforward` and `log` request, and each write to a pod, a volume claim or a Sandbox.
Each step fails when the audit shows an `exec`, `attach` or `portforward` request of the daemon's account, or when the daemon writes a `workspace-work` or `read-unpushed` frame on the worker stream.
Each step also needs at least one audited request of the daemon's account, so an audit that records nothing fails instead of passing.
The audit counts the daemon's `pods/log` requests per step without failing on them: they read what a container wrote to its standard streams, not its workspace.
The fixture's own `kubectl exec` uses the cluster's admin account.

## Arms

- `lifecycle` holds the implementer's first turn open across a daemon restart and checks that the restored claim has the stored token, generation, pod and turn start.
  The restart is configured with a second image, and the healthy pod keeps its identity for three grace periods.
  It then closes a dirty child in Dispatch: the child's pod identity disappears from Kubernetes, its roles end, and its volume claim, which the pod owns, goes with it.
  A release without the operator token, and one with another token, are refused and change nothing.
  The dry run keeps the pod, the role processes and the claim and stores nothing.
  The release then waits while a turn runs, and stops the role and deletes the pod only after its bound.

- `background` holds the release on a background writer past its bound.
  While it waits, the driver records one act on the current pod and one on a pod identity the Sandbox does not run.
  The release forgets only the first record, as an act that took nothing, and keeps the other.

- `writer-ends` stops the writer inside a longer bound; the release then deletes the pod before the bound.

- `recovery` stops the daemon while a release waits on a running turn.
  With no new release command, the next boot continues the release, which deletes the pod after the turn ends and finishes once.

- `unknown-outcome` holds the pod deleting with a finalizer while an act on its Sandbox's volume stands.
  The release cannot tell whether that act was made, and leaves the pod and its Sandbox.

- The five `act-*` arms `act-completion`, `act-boot`, `act-forced`, `act-stopped` and `act-listed-held` reproduce a start over an act the release cannot settle.
  Each one leaves the pod deleting under the same finalizer as `unknown-outcome`, and lets the release leave the Sandbox.
  `act-completion` then waits only for the release's completion.
  `act-boot` also restarts the daemon.
  `act-forced` also has the operator start the tester.
  `act-stopped` also has the operator stop the implementer.
  `act-listed-held` waits for the release's start of the queued implementer, like `act-completion`. But its act's record carries the start that start writes, so the act is the start's own, and the release names the act among what it leaves.
  For two minutes after the trigger, nothing may suspend the Sandbox, evict its pod or replace it.
  The driver then removes the finalizer, and the act reads as made or not made.
  After that, the implementer must start exactly once with no operator step, or, in `act-stopped`, not at all.
  The run says `UNKNOWN` when the daemon's records do not hold the act on the pod the release judged, or when the act never reads as made or not made.
  A `FAIL` line names the start that fired: the last release start, resume start or operator request the daemon logged before the write.

- `act-forced-own` runs no release. The implementer's turn ends, the operator pauses the project, and the implementer's claim reads queued.
  The driver records an act on the volume of the issue's Sandbox whose record carries the start the resume will write. That start is read from the issue record and its plan in the daemon's store; the record's generation is the claim's generation plus one.
  The driver then holds the pod deleting under the finalizer, so the act cannot be read, and the operator resumes the project.
  The resume's start of the implementer must go on over its own act within five minutes: the daemon ends the pod or suspends its Sandbox. After the driver removes the finalizer, the implementer must run in a new pod.

- Both own-act arms read `UNKNOWN`, not `PASS` or `FAIL`, unless the planted start equals the start the daemon wrote to the claim row, field by field (phase, generation, plan task, kind, subject, episode).
  `act-forced-own` also needs no project release record to stand. `act-listed-held` also needs the release to name the act's operation among what it leaves.
  The driver reads that written start from a poller it starts before the trigger, because a launch clears the claim's start columns as it runs.
  Their notes give the planted record, the claim row at the plant, the source of each planted value, the claim row the start wrote, and the newest `claim_launches` generation.

## Starts that replace a live pod

These arms check R44's replacement sentence, *"Only the matching pod can be replaced when due and when applicable turn and background-work holds end"*, on a pod the daemon replaces by itself, with no update round.
`start-turn`, `start-writer`, `start-stale` and both `start-lost-answer` arms give the issue's Sandbox a volume claim template the daemon does not render, check that the pod keeps running, and then have the operator start the issue's tester in that pod.
The start cannot run in the pod, so it replaces it.
On kind the Agent Sandbox API refuses that change, since a Sandbox's volume claim templates are immutable, so these arms fail before any start; their trigger needs a kept-volume microVM pod.
The `start-unbound-launcher` arms remove a launcher Secret instead; no added role or image change is the trigger of any of them.

- `start-turn` starts the tester while the implementer's turn runs, and `start-writer` while the implementer's background writer runs.
  For three minutes the pod must stay, the sibling's turn or writer must keep running, and nothing may suspend the Sandbox.
  Once the driver ends the turn or the writer, the pod must go, after that end, and the tester must run in the new pod with no recorded act left standing.

- `start-stale` holds the start's suspension of the Sandbox in a gate in front of the daemon's Kubernetes client, recreates the pod under the same Sandbox, and lets the suspension go as soon as the newer pod exists.
  The newer pod may go only under a suspension that names it; the driver counts the suspensions from the moment the gate caught the held one.
  The run says `UNKNOWN` in its `FAIL` line when the daemon's request with the held suspension ends before the driver lets it go, since a later suspension cannot then be told from a retry of the stale one.

- `start-lost-answer` lets the API server apply the start's suspension, withholds its answer from the daemon, and stops the daemon.
  The next boot must settle the start's recorded act, create the Sandbox once, and run the tester in the new pod.
  `start-lost-answer-no-sweep` runs the same steps on a copy whose update-round sweep settles no recorded act (`pod-lifecycle-kind/cases/start-lost-answer-no-sweep.patch`), as the deletion of the rounds leaves the daemon, so the settle must come from another path.

- `start-unbound-launcher` deletes the launcher Secret of a role other than the implementer and the tester while the implementer's turn runs, checks that the pod keeps running for 20 seconds, and has the operator start the tester.
  The trigger is a planted outside change to a launcher Secret; on kind the production triggers (a kept-volume disk-shape change) cannot fire, because a gVisor issue pod keeps no volume (`issuePod.disk` in `packages/daemon/internal/runtime/sandbox/podkind.go`).
  The start must not suspend the pod while the turn runs; the driver's gate holds the start's suspension to read the start's recorded act, then lets it go.
  On a daemon whose start waits for the pod's update round instead, the round ends the pod: the gate holds whichever comes first, an eviction of the pod or a suspension of its Sandbox that names it, and an update round that gives the unbound launchers among its reasons is the judgment.
  The run says `UNKNOWN` in its `FAIL` line when no act or update round gives the unbound launchers as its reason for the judged pod, or when the pod went before the start.
  A `-lost-answer` arm also says `UNKNOWN` when an update round judged the pod and no act stands in the daemon's records when the gate catches its write, since then no record can show whether the boot settles one.

- `start-unbound-launcher-idle` runs the same fault with the implementer between turns, where the replacement is correct: the start must replace the pod, and the tester must run in the new pod.

- `start-stale-unbound`, `start-lost-answer-unbound` and `start-lost-answer-no-sweep-unbound` run the steps of `start-stale` and the two `start-lost-answer` arms with the deleted launcher Secret as the trigger.
  Each `-idle` control of theirs runs the step of `start-unbound-launcher-idle`.

- `start-stale-unbound-controller` runs `start-stale-unbound` on the project controller's pod, which a daemon under `controller: daemon` launches; this arm and its control alone set that key.
  The driver deletes the controller's launcher Secret and checks that the pod keeps running for 20 seconds. It then ends the controller's agent process in that pod with SIGKILL, so no exit is reported.
  The daemon finds the generation gone, judges it a death and relaunches the controller into its Sandbox. Nothing on that path releases the claim, so the Sandbox and its pod still stand, and the launch must replace the pod over its unbound launcher.
  No operator request can start this arm. A stop of a controller releases the claim, which deletes the controller's Sandbox with its pod (hosted run 52260258907: "sandbox runtime: deleted a released claim's sandbox"). A fresh session of the controller is refused with `NOT_THE_CONTROLLER` (hosted run 52268831754), because only the daemon's controller keeper starts a controller, and only a queued or failed one.
  The gate holds the ending that names the controller's pod, and the driver recreates that pod and lets the ending go, as in `start-stale`.
  The replacement of a controller pod records no act, so the deleted Secret is the only reason the run plants.
  The run says `UNKNOWN` in its `FAIL` line when ps finds no agent process in the pod, when the death takes the pod or its Sandbox before any start, or when no start of the controller reaches an ending of its pod within five minutes of the death.
  Its `-idle` control lets the ending go at once: the pod must go, and the controller must run in a new pod.
  The control `controller-death-releases` patches the daemon so that the death of the controller's process releases its claim. The arm must then say `UNKNOWN` because the death took the pod, so a trigger that deletes the Sandbox cannot pass for a start over the live pod.
  Neither arm ends with `no-controller-took-a-turn`, since the controller takes turns.

## The update round's eviction

- `pod-round` lets the issue pod's update round end the pod.
  The driver binds the implementer's launcher Secret to another pod UID, has the operator start the tester, and waits for the start to wait for the pod's update round.
  The round marks the Sandbox with `legion.dev/round-displaced-pod`, and the next try of the start evicts the pod with a UID precondition.
  The driver's gate holds that eviction, recreates the pod, and lets the eviction go: the newer pod must stay for two minutes, and no eviction or suspension may end it unless it names the newer pod.
  `pod-round-idle` lets the eviction go at once: the judged pod must go under the daemon's eviction, which the API server answers 2xx.
  Both arms then need the tester to run in the issue's one new pod.
  The control `pod-round-no-precondition` (`--control pod-round-no-precondition`) plants `controls/pod-round-no-precondition.patch`, which sends the eviction with no UID precondition: the released eviction must take the newer pod, and the run must fail at that step.
  The run says `UNKNOWN` when no round's eviction reaches the gate within 15 minutes, or when the pod goes before it.

## Moved addresses

These arms check R20's sentence *"Running agents finish under their original attempts"* across a move of one of the four addresses a pod is handed: the worker stream (`move-stream-*`), the daemon's URL (`move-daemon-*`), Envoy's URL (`move-envoy-*`) and the NATS URL (`move-nats-*`).
Before the first boot the driver puts the address behind a port it holds, and between two boots it moves the address to a new port.
Kind proves the ordering only; the proof on the target runtime stays open.
Each arm says `UNKNOWN` in its `FAIL` line unless pod and process are the ones that came up, nothing replaced them first, the process holds the old address, the old port has the route the arm needs, and the turn runs at the move in the two arms that hold one.

- `move-<address>-reachable` forwards the old port to the new listener.
  For three minutes the pod, the process and its turn must stay, with no Sandbox suspension and no launch.
  Once the driver ends the turn, the turn's end must arrive from the process the move found, and the daemon must then replace that process exactly once, at the new address.

- `move-<address>-disconnected` closes the old port, so a connection to it is refused.
  For three minutes the pod, the process, its claim and its turn must stay, with no Sandbox suspension and no launch: loss of contact does not prove an exit.

- `move-<address>-idle` makes the same move with the implementer between turns: the daemon must replace the process at the new address.
  The arm reads the new address from the new pod's `--connect` flag for the stream, and from the Sandbox's address record of the new generation for the three others.

## Run the proof

Use an x86-64 Linux runner with Docker, Go, Git, Bun, OpenSSL, `jq`, `kubectl`, `curl`, `zstd`, GNU tar with `--zstd`, `awk`, `sha256sum` and `sha512sum`.
The driver starts private PostgreSQL and NATS services, a model stand-in, a repository server and a [test secrets broker](./lib/kind-broker.md#libkind-brokersh).
It requires no production credentials.
The run starts from the pinned published worker image of [`automatic-upgrade-kind.sh`](./automatic-upgrade-kind.md), and replaces its `pi-legion`, `pi-envoy` and `claude-envoy` plugins and its Go commands in `/opt/legion/bin` (`legion`, `legiond`, `legion-harness`, `legion-toolwrap`, `agent-secrets`, `legion-carry`) with those this checkout builds, so the image's probe and launcher speak the daemon's contract.
The second image adds only a label to the first, and `LEGION_E2E_IMAGE` overrides the pinned worker digest.
The script gives the cluster an audit policy and log through [`kind_sandbox_create`](./lib/kind-sandbox.md#libkind-sandboxsh)'s `AUDIT` argument.

```sh
bash scripts/e2e/pod-lifecycle-kind.sh
bash scripts/e2e/pod-lifecycle-kind.sh --arms
bash scripts/e2e/pod-lifecycle-kind.sh --arm recovery
bash scripts/e2e/pod-lifecycle-kind.sh --starts
bash scripts/e2e/pod-lifecycle-kind.sh --moves
bash scripts/e2e/pod-lifecycle-kind.sh --controls
bash scripts/e2e/pod-lifecycle-kind.sh --control release-stale-uid --control close-read
```

With no arguments, the script runs every arm, then every control, then every start arm, then every move arm.
`--arm` takes an arm, a start arm or a move arm, and the script fails at the first run that does not end as it must.
Each run builds the driver and the release command from the recorded commit, extracted afresh, and a control applies its one production patch to that copy.
A control runs its arm only up to the step it must fail, and skips earlier steps it does not need.
It passes only when the driver fails with the expected `FAIL` line and, where the patch logs one, the patched code's marker is in a boot's daemon log.
A direct read control runs `kubectl exec` through the daemon's own audited client; a helper read control writes a `workspace-work` frame to the role's launcher.
With `POD_LIFECYCLE_KIND_AUDIT_SANDBOXES=1`, the API server's audit policy also logs every request on `sandboxes` and `sandboxes/status`, reads included, at `RequestResponse`, ahead of the rule for the `legion` service accounts; unset, the policy is the same as without it.

| Control | Defect the driver rejects |
| :--- | :--- |
| `restore-restamps-turn` | The restart restores the open turn with a start one millisecond later. |
| `restore-read`, `restore-helper-read` | The restart reads the workspace of each restored implementer's pod. |
| `treat-nonbreaking-drift-as-due` | Ordinary image drift replaces the quiet pod (`automatic-upgrade-kind`'s patch). |
| `close-guard` | The child's close waits for a confirmation (`automatic-upgrade-kind`'s patch). |
| `close-read`, `close-helper-read` | The child's close reads the child's workspace. |
| `release-without-operator` | The release route accepts a caller without the operator token. |
| `dry-run-stops` | The dry run stops a live role (`automatic-upgrade-kind`'s patch). |
| `dry-run-read`, `dry-run-helper-read` | The dry run reads each pod's workspace. |
| `release-read` | The release reads the pod's checkout before it waits (`automatic-upgrade-kind`'s patch). |
| `release-helper-read` | The release reads the pod's workspace through the launcher before it waits. |
| `release-ignores-active-turn` | The release does not wait for a running turn. |
| `release-ignores-its-bound` | The release waits past its bound. |
| `release-skips-delete` | The release records the pod deleted without deleting it. |
| `release-ignores-background-writer` | The release does not wait for reported background work. |
| `release-stale-uid` | The release's settle reads an act on another pod identity as one that took nothing. |
| `release-not-resumed` | The boot does not continue an active release. |
| `release-resumed-twice` | The boot continues an active release twice. |
| `recovery-read`, `recovery-helper-read` | The boot's continuation reads each pod's workspace. |
| `release-settles-uncertain` | The release deletes the pod over an act whose outcome the runtime cannot tell. |

Run it on a Linux host with a privileged Docker daemon, as the [on-demand proof guide](running-proofs.md#proof-scripts) says.

`POD_LIFECYCLE_KIND_EVIDENCE_DIR` sets where the script keeps each run's transcript, daemon logs, release answers, `report.json` and `pod-lifecycle.json`, which holds each step's audit counts and the acts the audit recorded, and the API server's whole audit log, `audit.log.zst`.
The script uses a private cluster and removes it, and both images it made, after the run.
