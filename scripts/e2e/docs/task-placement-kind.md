# task-placement-kind.sh

This proof checks where the Sandbox runtime starts a process and what it creates for each place.
Each arm launches three claims of one issue through `runtime.Spawn`, in a fresh kind cluster with Agent Sandbox and gVisor.
No Dispatch requests or model calls are made.

```sh
bash scripts/e2e/task-placement-kind.sh --unit
bash scripts/e2e/task-placement-kind.sh
```

The first command exercises the Python judge without Docker or Kubernetes.
The live run needs amd64 Linux, Docker, Git, kubectl, curl, jq, Python 3, zstd, and GNU tar with `--zstd`.
It also needs Go to build the driver, unless `LEGION_E2E_DRIVER` names a static Linux amd64 `-tags e2e` test binary built from the same checkout.
It installs kind and the pinned node image through [the kind Sandbox library](lib/kind-sandbox.md); `LEGION_E2E_KIND` selects an installed kind binary instead.
The driver container runs the kubectl that `command -v kubectl` finds, mounted read-only; `LEGION_E2E_KUBECTL` names another binary, such as a static kubectl where the one on `PATH` is a wrapper whose interpreter the BusyBox driver container lacks.
If `DOCKER_HOST` names a different filesystem namespace, set `TMPDIR` to an absolute path that the caller and the Docker daemon share at the same location: the driver container bind-mounts the run's work directory.

## Worker image

The image supplies both `workspace-init` and the launcher.
The script checks the loaded image's `org.opencontainers.image.revision` label against the checkout's `HEAD`.
By default it pulls the published worker image for that commit, by digest.
Set `LEGION_E2E_IMAGE` to use an explicit registry digest or a local Docker tag instead.
To build and use a local image from a committed checkout, run these commands from the repository root, with both Docker invocations using the same `DOCKER_HOST`:

```sh
revision=$(git rev-parse HEAD)
order=$(bash scripts/daemon-contract-order.sh --stamp "$revision")
image="legion-task-placement:$revision"
docker build --platform linux/amd64 -f packages/daemon/docker/worker.Dockerfile \
  --build-arg "LEGION_REVISION=$revision" --build-arg "LEGION_CONTRACT_ORDER=$order" \
  --label "org.opencontainers.image.revision=$revision" -t "$image" .
LEGION_E2E_IMAGE="$image" bash scripts/e2e/task-placement-kind.sh
```

The script loads a tagged image from Docker into kind, then uses the node's manifest digest to configure the runtime.
To build the driver on a different machine with enough memory, run this from the same commit and copy the resulting binary to the machine that runs kind:

```sh
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go -C packages/daemon test -c -tags e2e -o /absolute/path/task-placement.test ./internal/daemon
```

Set `LEGION_E2E_DRIVER=/absolute/path/task-placement.test` for the live run to use that file without rebuilding it.

## What the case reads

All three launches use the public `tmux/tmux` repository.
The driver reads the revision of `origin/master` from the issue pod's shared clone, then sends it with `legion/PLACE-1.b` and `legion/PLACE-1.d` in the placed launches.
Each stand-in agent records its own physical working directory (`pwd -P`), `LEGION_WORKSPACE`, and the pod's Kubernetes identifier, then stays running.
The driver checks the process with the runtime's probe and takes a separate inventory of the issue's Sandboxes, their pods, and directories under `/legion/workspaces` through working-copy depth.

| Launch | Expected pod | Expected process directory |
| --- | --- | --- |
| `issue` | The issue's pod: the pod its agent reports | `/legion/workspaces/tmux/tmux/place-1` |
| `worktree` | The issue's pod | `/legion/workspaces/tmux/tmux/place-1.b` |
| `pod` | A pod whose Sandbox owner is not the issue pod's | `/legion/workspaces/tmux/tmux/place-1.d` |

`LEGION_WORKSPACE` must name the issue copy for each agent.
The judge reads each pod's Sandbox from the pod's owner, and computes no Sandbox name.
The positive arm must list exactly the issue pod and the task pod, and exactly their two owners as the issue's Sandboxes.
The issue pod must hold only the issue and worktree copies; the task pod must hold only its issue-path copy and its task copy.

The control arms run first, in separate clusters.
`drop-worktree` omits the worktree place and must fail only `b-placement`; `drop-pod` omits the pod place and must fail only `d-placement`.
The omitted launch must use the issue copy, and the resource inventory must match the places actually requested in that arm.
Missing process or inventory evidence is `UNKNOWN`; it cannot satisfy a control.

`TASK_PLACEMENT_KIND_EVIDENCE_DIR` names the directory that keeps the transcript and each arm's driver log, observations, and worker image metadata.
The default is a fresh directory under `TMPDIR` or `/tmp`, printed at the end and kept after teardown.
A failed live arm also keeps cluster diagnostics.
