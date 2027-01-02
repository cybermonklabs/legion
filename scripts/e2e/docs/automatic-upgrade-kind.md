# automatic-upgrade-kind.sh

The proof runs the whole daemon on a disposable kind cluster with Agent Sandbox and gVisor.
It changes the worker image in the daemon's configuration and restarts the same linked daemon in the test process.
An upgrade to a different daemon binary and pod replacement when it becomes due are separate checks.
The same task attempt continues in its session and issue pod with its unpushed work and open question.
The project's controller takes no turn.

```sh
bash scripts/e2e/automatic-upgrade-kind.sh                       # the proof, then each control -> "automatic upgrade kind e2e (...): PASS in <n>s", exit 0
bash scripts/e2e/automatic-upgrade-kind.sh --positive            # the proof alone
bash scripts/e2e/automatic-upgrade-kind.sh --control discard-work  # one control alone, which passes where the driver fails at its step
```

The driver is `packages/daemon/internal/daemon/automatic_upgrade_live_test.go` (`-tags e2e`), with its world in `automatic_upgrade_world_live_test.go` and the `legion.yaml` of each boot in `automatic_upgrade_config_test.go`.
It runs on a throwaway kind cluster with Agent Sandbox v1.0.3 and gVisor from [`lib/kind-sandbox.sh`](./lib/kind-sandbox.md#libkind-sandboxsh), `legion-upgrade-<pid>`, as [`role-profile-kind.sh`](./role-profile-kind.md#role-profile-kindsh) does.
The whole daemon boots its own Sandbox runtime and runs one task of a scratch project: one root in implementing, whose implementer runs on Oh My Pi in an issue pod.
The seed stores version 1 of the owner's plan before `startRoles` starts the worker: task `a`, running its `implementer` step, and task `b`, which needs `a` and so is the one task that merges, waiting with a `reviewer` step.
Task `a` starts on the issue's branch (`record.Store.AssignTaskBranch`).
The project's controller is the operator's (`controller: operator`), and the run starts none, so no controller can agree a minute or forward an approval.

The script builds a static listener and `fixturebuckets` in the driver's binary directory and passes that directory through `LEGION_E2E_PREBUILT_ENVOY`.
It builds the driver with cgo, since the test binary's SQL check parses statements with PostgreSQL's parser; the driver runs in the worker image, so that image's C library must be as new as the host's.
The shared fixture provisions each run's own NATS through the same server's loopback address and port before starting the listener.

The driver serves Git over TLS and a GitHub REST stand-in to the issue pod.
It reads the origin repository directly to check which commits are published.
The Dispatch stand-in records a question from the implementer's session in the issue's event history and publishes its `ask.opened` notification.
The model stand-in directs the implementer to commit work, then to read the workspace after the daemon restarts.

The script gives the driver container a route to the pods' addresses through the kind node and allows the Docker client 30 seconds to finish that command.

The model stand-in holds the implementer's turn after it commits work.
After the new daemon boots, the driver answers the original model request with a tool call that reads the implementer's workspace.
The driver reads the same task attempt and session from the daemon and checks that the daemon has recorded the end of that turn.

The proof starts from `LEGION_E2E_IMAGE` or [the worker image of the checkout's commit](./lib/kind-sandbox.md#libkind-sandboxsh).
If neither is available, run `gh workflow run release.yaml --ref main -f source_commit=<full-commit-sha>` and wait for its test image publisher.
The image the run upgrades to is built from it with one label more (`docker build`) and loaded into the kind node (`kind load docker-image`).
kind's load runs `ctr images import --all-platforms --digests` on the node, which names the image by its tag and by `import-<date>@<digest>` alone, so the `upgrade-image` step reads the digest the node's tag names (`ctr images ls`), tags it there as `docker.io/library/legion-e2e-upgrade@<digest>`, the reference the driver pins, and waits up to 30 s for the node's CRI to resolve that reference, so a pod's start finds it on the node with no registry pull.

Each step prints `== <step>`, what it read, and `ok <step>` or `FAIL <step>: <why>`; the first failure ends the driver.

|step|what it holds|
|:---|:---|
|`boot-on-the-image-the-run-starts-from`|the daemon loads the boot's file, seeds the task through its start path and serves|
|`the-task-holds-unpushed-work-and-an-open-person-request`|the implementer committed work 1 and origin does not hold it; the daemon records the implementer's question as open and waiting on a person; the driver reads the task, attempt, session and pod.|
|`the-daemon-and-worker-image-upgrade-drains-the-pod`|the daemon stops and boots with the second image in its configuration while the implementer is in a turn, and the issue pod stays on the first image|
|`the-task-resumes-in-its-session-with-its-unpushed-work`|the task attempt and session continue their turn in the original pod; the workspace still contains the commit, origin does not list it, and the implementer's question remains open.|
|`the-task-stays-in-its-pod-on-the-first-image`|the same issue pod and session remain on the first image for three minutes after the turn ends|
|`no-controller-took-a-turn`|the project's controller sent no model request and the cluster lists no controller pod; a request without a system prompt, as Oh My Pi's thinking probe sends, is no role's turn|

Each control runs the driver again on the same cluster with `LEGION_E2E_UPGRADE_CONTROL` set and requires both the expected failing step and the corresponding failure message.

|control|what it does|the step it fails at|
|:---|:---|:---|
|`controller-minute`|the driver adds a wait for a controller before the restart|`part1-the-controller-agrees-the-upgrade-minute`|
|`replace-unsafe`|the control deletes the original pod while it holds the unpushed commit|`the-task-stays-in-its-pod-on-the-first-image`|
|`discard-task`|the operator asks the current implementer to retry with a fresh session|`the-task-resumes-in-its-session-with-its-unpushed-work`|
|`discard-work`|the implementer abandons its local commit before the workspace read|`the-task-resumes-in-its-session-with-its-unpushed-work`|

It runs on an amd64 (x86_64) Linux host with `docker`, `go`, `git`, `bun`, `openssl`, `jq`, `kubectl`, `curl`, `zstd`, a tar with `--zstd`, `awk`, `sha256sum`, `sha512sum` and `python3`.
The daemon is on `dispatch_token_broker`: its `runtime.kubernetes.agent_secrets` is [`lib/kind-broker.sh`](./lib/kind-broker.md#libkind-brokersh)'s fake broker, which `bun` bundles and the cluster serves over https under a CA `openssl` makes, and the `broker-registrations` check fails a run in which the daemon registered no role's session there.
It installs kind and takes its node image as `shared-clone-kind.sh` does.
The cluster, the containers, the image it built and the work directory are deleted on any exit, and each run first deletes what an earlier run left in the `legion` namespace.
At exit, a listing must then show the image gone, as an exact-name listing must for each container ([`lib/kind-sandbox.sh`](./lib/kind-sandbox.md#libkind-sandboxsh)), and a removal that fails names what remains and fails a run that had passed.
`AUTOMATIC_UPGRADE_KIND_EVIDENCE_DIR` (default a fresh `/tmp` directory, kept and printed) keeps the transcript.
Each run's directory holds the driver's `proof.log`, `report.json` with the steps and task snapshots, each boot's file and daemon log, the model requests, the Git and GitHub request logs, and the cluster state on failure.
