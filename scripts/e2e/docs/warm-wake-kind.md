# warm-wake-kind.sh

- `warm-wake-kind.sh`

  on one throwaway kind cluster with Agent Sandbox v1.0.3, gVisor and the CSI hostpath driver, an issue of `rust-lang/crates.io-index` whose pod Legion's own runtime released wakes on a volume made from the repository's warm snapshot, and its `workspace-init` adopts the warm workspace there, ending with a whole, clean workspace at the issue's start;
  the run prints, for the cold start and for the wake, the time from the pod's creation to its `roles` container's start, the run of its `workspace-init` and every step line of its log

```sh
bash scripts/e2e/warm-wake-kind.sh     # → "warm wake kind e2e: PASS in <n>s", exit 0
LEGION_E2E_IMAGE=ghcr.io/cybermonklabs/legion-worker@sha256:<64 hex> bash scripts/e2e/warm-wake-kind.sh     # the pods on a named worker image
WARM_WAKE_LOCAL_IMAGE=1 bash scripts/e2e/warm-wake-kind.sh     # the pods on an image built here from HEAD's merge base and this checkout's legion
WARM_WAKE_WAKES=3 bash scripts/e2e/warm-wake-kind.sh     # three wakes in turn on the one snapshot, each but the last released before the next
WARM_WAKE_COLDS=3 bash scripts/e2e/warm-wake-kind.sh     # three more cold starts after the first, each with the repository's cache Ready
WARM_WAKE_SETUP_SLEEP=9 WARM_WAKE_ROLES_DURING_FILL=1 bash scripts/e2e/warm-wake-kind.sh     # a setup command that sleeps 9 s, and each pod's roles container started beside workspace-init
WARM_WAKE_CLUSTER_PREFIX=legion-overlap WARM_WAKE_WORK_PARENT=/mnt/scratch bash scripts/e2e/warm-wake-kind.sh     # a cluster named apart from another run's, its volumes under another directory
```

How long a wake takes when the issue's new pod starts from a snapshot of a warm fill rather than from an empty volume, and whether the workspace it ends with is the one a cold start gives.
Runs on an amd64 (x86_64) Linux host only, with `docker`, `go`, `git`, `kubectl`, `curl`, `jq`, `zstd` and a tar that supports `--zstd`;
it installs kind and takes its node image as `shared-clone-kind.sh` does.
The CSI driver's images are `registry.k8s.io`'s, which `.github/ci-images.yaml` does not copy, so `.github/e2e-scripts.json` lists it under `elsewhere` and no CI job runs it.

The pods run `LEGION_E2E_IMAGE`, a worker image by digest, where it is set.
With `WARM_WAKE_LOCAL_IMAGE=1` they run an image the run builds on this host: the worker image of `HEAD`'s merge base with `main` ([`lib/merge-base.sh`](./lib/merge-base.md#libmerge-basesh)), with `/opt/legion/bin/legion` replaced by this checkout's `legion`, linked as `worker-image.yaml` links it (`main.revision`, the contract order `scripts/daemon-contract-order.sh --stamp HEAD` prints, and the plugin pair the base image's `legion version` names);
`kind load docker-image` puts it in the node, and the run names it there by the digest the node's containerd gave it (`ctr images tag` to `<image>@sha256:<digest>`), so the reference by digest the loader requires resolves with no pull.
Otherwise they run the worker image of the checkout's `HEAD`, `ghcr.io/cybermonklabs/legion-worker:sha-<the first 12 hex of HEAD>`, which `gh workflow run worker-image.yaml --repo cybermonklabs/legion --ref <branch>` publishes;
the run fails naming the tag where the registry has none.
The pods run `workspace-init` and the launcher from the image, so the image must hold the warm workspace's adoption (`internal/workspace`'s `warm.go`);
the runtime runs in the driver, built from this checkout.

The cluster is [`lib/kind-sandbox.sh`](./lib/kind-sandbox.md#libkind-sandboxsh)'s, `legion-warm-wake-<pid>`, with the snapshot API and the CSI hostpath driver of [`lib/kind-csi-hostpath.sh`](./lib/kind-csi-hostpath.md#libkind-csi-hostpathsh), deleted on any exit.
The node's volumes — kind's local-path ones and the CSI driver's, which hold the cache's clone, each start's and the warm fill's clone and checkout, and the snapshot's tarball — go to a host directory with at least 40 GB free:
`/mnt/legion-e2e`, made with `sudo`, on a GitHub-hosted runner (`RUNNER_ENVIRONMENT=github-hosted`), and a directory of the run's work directory elsewhere.
Below 40 GB the run ends void, exit 2, naming the bytes it needs and has; after the cluster is deleted the run removes its subdirectory, by its exact path and with a busybox container.

The driver, `TestWarmWakeLive` (`internal/daemon/warm_wake_live_test.go`, `-tags e2e`), writes a `legion.yaml` the daemon's own loader reads, with the issue-pod start proof's reservations, `storage_class: csi-hostpath-sc` and `warm_volumes: true`, and builds the runtime through `sandboxOptions` (`internal/daemon/warm_wake_kind_test.go`, untagged, holds that file to the loader and the runtime on every `go test`).
It starts issue `WARM-1` three times over:

1. **cold**: a launch through the runtime's `Spawn`, which finds no warm snapshot and starts on an empty volume, and whose launch makes the repository cache;
   once the cache is Ready, the runtime's `ReleaseIssue`, the idle release's path, ends the pod.
2. **fill**: a warm fill of the repository through the runtime's own builder, `sandbox.Runtime.NewWarmFill`:
   a claim of the issue volume's class and size, a pod whose one init container is the issue pod's `workspace-init` run as `provision --issue LEGIONWARM-0`, with the issue pod's image, environment, provisioning Secret and cache, and, once that pod succeeded and is deleted, a VolumeSnapshot of the claim on `csi-hostpath-snapclass`, labelled `legion.dev/warm-repository=rust-lang.crates.io-index`, awaited ready to use, after which the claim is deleted.
3. **wake**: a launch of the same issue, whose pod's ephemeral claim the runtime makes from the newest ready snapshot of the repository (`dataSourceRef`).

With `WARM_WAKE_COLDS=<n>` the driver starts the issue cold `n` more times after the first, `cold2` on, each released before the next and before the fill, so each finds the repository's cache Ready, as a production pod's cold start does, where the first one's `workspace-init` waits for the cache its launch made.
With `WARM_WAKE_SETUP_SLEEP=<s>` the `legion.yaml` names a `runtime.kubernetes.setup` command that sleeps `s` seconds and prints `legion-e2e-setup-done`, a stand-in for a deployment's skills setup, and with `WARM_WAKE_ROLES_DURING_FILL=1` it turns `roles_during_fill` on, and the driver holds every pod to running its `roles` container as a sidecar beside `workspace-init`.
For each start the driver reads the `workspace-init` and `roles` logs with the kubelet's timestamps, and the verdict prints, from the pod's creation (whole seconds, as the API server stamps it), the moment of `workspace-init`'s last line, of the architect's `launcher: connected to the daemon` line, of its `[worker-shim] spawned` line, which comes before the setup command runs in the agent's start wrapper, and of the setup's line:
`TIMES roles-during-fill=<0|1> setup-sleep=<s> start=<name> create-to-roles-s=<s> fill-end-ms=<ms> connected-ms=<ms> spawned-ms=<ms> setup-done-ms=<ms> workspace-init-s=<s>`, `-1` for a line not read.
The evidence directory keeps each start's `roles` log too.

|check|what it holds|
|:---|:---|
|`prerequisites`|an amd64 host, the tools, kind, and the volumes' host directory|
|`image`|the pods' worker image, by digest|
|`binaries`|a static test binary of `TestWarmWakeLive`|
|`disk`|the volumes' host directory has 40 GB free|
|`cluster`, `agent-sandbox`, `gvisor`|as `issue-pod-start-kind.sh`'s, through the lib, with kind's local-path volumes and the CSI driver's on the host directory|
|`csi-hostpath`|the snapshot API, its controller, the CSI hostpath driver, `csi-hostpath-sc` and `csi-hostpath-snapclass`|
|`images`|the worker image, pulled into the node's containerd|
|`launch`|the driver's three starts; each launch, the cache's Ready, the fill's pod and the snapshot's readiness have 30 minutes; a container the kernel killed for memory (`OOMKilled`), a `workspace-init` the kubelet restarted, a cold claim made from a snapshot, a fill whose log has no `warm-stamp` step and a wake claim made from anything but the fill's snapshot each fail the run|
|`cold-start`|the cold claim names no data source and its `workspace-init` log no `warm-adoption` step, the control for the wake's check below; its times and step lines|
|`fill`|the fill's `workspace-init` log has its `warm-stamp` step; its run, the snapshot's time to ready and its restore size, and its step lines|
|`wake-claim`|the API server holds the wake's claim's `dataSourceRef` as `snapshot.storage.k8s.io/VolumeSnapshot/<the fill's snapshot>`; the time from the claim's creation to its volume's, the CSI driver's restore|
|`wake-log`|the wake's `workspace-init` log has its `warm-adoption` step and the adoption's line naming the warm fill's commit and the issue's start; its times and step lines|
|`wake-workspace`|in the workspace, as the launched architect, the issue-pod start proof's workspace check: `jj sparse list` prints `.`, `jj diff --summary` and `git status --porcelain --untracked-files=no` print nothing, `jj diff --stat` only `0 files changed`, and `git ls-files`, `git ls-tree -r HEAD` and `find` outside `.git` and `.jj` count the same files|
|`wake-start-commit`|`@-` is the commit the adoption moved onto and the clone's `origin/master`, since the issue has no branch on GitHub; the issue's bookmark `legion/WARM-1` is at `@`; the warm fill's commit is an ancestor of `@-`, and the run prints how many files differ between the two, the files the adoption wrote|
|`verdict`|prints `START <cold\|wake> … create-to-roles=<s>s create-to-init=<s>s workspace-init=<s>s claim-to-volume=<s>s` and each start's step lines, the fill's line and its step lines, and the two runs side by side|
|`teardown`|the cluster is deleted and its volumes' subdirectory removed|

On the CSI hostpath driver a snapshot is a tarball of its volume, and a volume made from one is that tarball unpacked before the pod starts, so the wake's `claim-to-volume` follows the volume's size, where a cloud disk's snapshot restores lazily; the `workspace-init` run is the part of the start the warm workspace changes.
The verdict requires the adoption and the clean workspace, and holds no ratio of the two runs: it reports them.
`WARM_WAKE_EVIDENCE_DIR` (default a fresh `/tmp` directory, kept and printed) keeps the transcript, the `legion.yaml`, the driver's result, the wake pod's manifest and the three `workspace-init` logs, and on a failure what the cluster held.
