# lib/kind-sandbox.sh

A throwaway kind cluster running Agent Sandbox's controller under gVisor, for a live proof of the Sandbox runtime on an amd64 Linux host.
`burstable-kind.sh`, `controller-sweep-kind.sh`, `share-volumes-kind.sh`, `shared-clone-kind.sh`, `task-placement-kind.sh`, `own-worktree-kind.sh`, `shared-review-kind.sh`, `sandbox-patch-answers-kind.sh`, `gateway-class-kind.sh`, `cache-remake-kind.sh`, `issue-pod-start-kind.sh`, `role-profile-kind.sh`, `claude-plugin-layout-kind.sh`, `automatic-upgrade-kind.sh`, `first-message-pod-kind.sh` and `issue-create-production-kind.sh` source it.

```sh
. "$root/scripts/e2e/lib/kind-sandbox.sh"     # sourced, never run
```

The caller defines `note` and `fail`, which exits, and calls `kind_sandbox_teardown` from its `EXIT` trap.
Ordinary callers pass the status [`lib/run-verdict.sh`](./run-verdict.md#librun-verdictsh)'s `run_status` gives the run, so a run a signal ended keeps the cluster's evidence as a failed run does.
`claude-plugin-layout-kind.sh` saves failure metadata and logs itself and passes zero to teardown, to exclude credential-bearing specs from the shared failure dump.
`LEGION_E2E_KIND` names the kind binary when it is not on `PATH`.

Each item below names a function, then what it does.

- `kind_sandbox_install_kind WORK`

  downloads kind v0.33.0 into `WORK` and verifies its SHA-256.
  It sets `kind_bin` and the digest-pinned `kind_node_image` that `kind_sandbox_create` uses.

- `kind_sandbox_create NAME WORK [VOLUMES]`

  creates the cluster `NAME`, its kubeconfig a file of `WORK` (`kind_kubeconfig`) and its context `kind-NAME` (`kind_context`);
  creates the `legion` namespace and checks kind's `standard` storage class.
  `VOLUMES`, where given, is a host directory that holds the node's local-path volumes, the ones that class makes: a kind `extraMounts` entry puts it at `/var/local-path-provisioner`, where kind's provisioner writes each volume, so a proof whose volumes outgrow the disk of docker's own storage puts them on a disk with room (`issue-pod-start-kind.sh`).
  `kind delete cluster` leaves the volumes' files there, for the caller to remove; without `VOLUMES` its volumes are on the node's own disk.
  Before it creates the cluster, a `kind_busybox` container (`--cpus 0.1 --memory 64m --userns=host`) reads the Docker host's own `/dev`, bound read-only at `/hostdev`, and prints `present` or `absent` for `/dev/kmsg`;
  any other output, an empty one included, or a probe that does not run, fails the call before kind runs.
  `--userns=host` runs the probe in the host's user namespace, as kind runs its node on a Docker daemon that remaps user namespaces; on any other daemon it is the default.
  kind's node is privileged, so it gets the host's devices, and its kubelet does not start without `/dev/kmsg`, which kind v0.33.0 leaves to the host ([kind#662](https://github.com/kubernetes-sigs/kind/issues/662)).
  On every host where `/dev/kmsg` is absent, whatever the reason (the Docker daemon beside an engineering microVM pod has none), an `extraMounts` entry puts the host's `/dev/null` at the node's `/dev/kmsg`, and a note says so;
  the kubelet then starts, and kind's node reads no out-of-memory message from the kernel, so its kubelet reports no node OOM event; a container the kernel kills for memory still ends `OOMKilled`.
  Where the host has it, the node reads the host's own, and without `VOLUMES` the cluster is made with no configuration file

- `kind_sandbox_route_pods`

  routes the node's pod range (`spec.podCIDR`) on the host through the node's address on the kind network, from a busybox container on the host's network with `NET_ADMIN`, so a container on the kind network, which a Docker host does not route into the cluster, reaches a pod's address;
  it adds that route only where the host has none for the range: a route already through the node stays as it was, and a route through anything else stops the run, since the harness changes no route it did not add.
  `automatic-upgrade-kind.sh` calls it, since its daemon reads a repository cache's health at the cache pod's address, and `kind_sandbox_teardown` removes only a route it added

- `kind_k ARGS…`

  `kubectl` against that kubeconfig and context alone, so the caller's kubeconfig and its current context are never read

- `kind_sandbox_install_agent_sandbox WORK`

  applies Agent Sandbox v1.0.3's release manifest, pinned by sha256, and waits for its controller's rollout

- `kind_sandbox_install_gvisor WORK`

  installs gVisor's dated release, pinned by sha512, into the node's containerd as the `runsc` handler with a `gvisor` RuntimeClass, and fails unless a `runtimeClassName: gvisor` pod's `dmesg` says `Starting gVisor`.
  The pod's whole log is read before it is matched: kubectl writes a log in several writes, so under the caller's `pipefail` a `grep -q` that exits at its first match lets kubectl die of `SIGPIPE` and fails the check on a log that holds the line

- `kind_sandbox_load_image IMAGE`

  pulls `IMAGE`, which must be named by digest, into the node's containerd, so a pod's start never waits on a registry

- `kind_sandbox_docker_name IMAGE`

  prints `IMAGE` by the full name containerd lists it under, as Docker names it: a first part that has no `.` or `:` and is not `localhost` is no registry, so the name is Docker Hub's, `docker.io/` goes before it, and a Docker Hub name of one part is `docker.io/library/<name>`

- `kind_sandbox_load_local_image TAG`

  loads the local Docker tag `TAG` into the node under that full name, tags it there by its digest, and prints the digest name a pod pulls it by.
  `own-worktree-kind.sh` and `task-placement-kind.sh` load a tagged `LEGION_E2E_IMAGE` with it

- `kind_sandbox_kubectl`

  prints the kubectl binary a container mounts: `LEGION_E2E_KUBECTL`, else the one on `PATH`, with its links resolved.
  The Docker daemon resolves the path, and a link in it, in its own filesystem, and a wrapper script around kubectl does not run as kubectl in a container.
  In a Legion pod, whose `kubectl` on `PATH` is such a wrapper and whose Docker daemon runs in another container, copy the static `/usr/local/bin/kubectl` to a directory the two containers share, such as one on `/work`, and name the copy in `LEGION_E2E_KUBECTL`.
  `own-worktree-kind.sh` and `task-placement-kind.sh` mount it in their driver containers

- `kind_sandbox_internal_kubeconfig FILE`

  writes the kubeconfig a container on the kind network reads, whose server is the node's address on that network

- `kind_sandbox_on_kind NAME WORK OPTION… -- COMMAND…`

  runs `COMMAND`, a static binary of `WORK`, in a busybox container named `<the cluster>-NAME` on the kind network beside the node, with `--cpus 2 --memory 2g`, `WORK` mounted at its own path, the caller's user and each `docker run` `OPTION`:
  the pods reach the kind network's containers, while a host firewall can drop what they send the host at the network's gateway.
  The command uses the digest-pinned BusyBox image `kind_busybox`; the caller's `EXIT` trap removes the container by name.
  `shared-clone-kind.sh`, `task-placement-kind.sh`, `shared-review-kind.sh`, `cache-remake-kind.sh` and `issue-pod-start-kind.sh` run their launch drivers in it

- `kind_sandbox_worker_image COMMIT`

  prints the worker image of `COMMIT` by digest.
  It looks up `test-<full commit SHA>` first, then the production tag `sha-<first 12 hex>`.
  The anonymous pull token reaches `curl` on standard input, not the command line.
  If neither tag resolves, the command returns 1 and prints nothing.
  `shared-clone-kind.sh`, `task-placement-kind.sh`, `shared-review-kind.sh` and `cache-remake-kind.sh` ask it for `HEAD` where `LEGION_E2E_IMAGE` is unset, and `issue-pod-start-kind.sh` for each arm's commit.
  `claude-plugin-layout-kind.sh` always asks it for `HEAD` and accepts no image override.

- `kind_sandbox_teardown STATUS EVIDENCE`

  removes the route `kind_sandbox_route_pods` added; when `STATUS` is not 0, writes the cluster's pods, the `legion` namespace's Sandboxes, volume claims, events and container logs to `EVIDENCE/cluster-at-failure.txt`; then deletes the cluster.
  It does nothing before `kind_sandbox_create` named a cluster, or once kind lists the cluster as gone;
  a listing that fails says neither, and the cluster is deleted all the same.
  kind's whole cluster list is read before the name is matched, for the reason the gvisor check's log is: kind writes a line per cluster, and a lookup that killed kind before its last line would leave the cluster running as one already gone
