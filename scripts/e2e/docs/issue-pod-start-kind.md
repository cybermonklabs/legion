# issue-pod-start-kind.sh

- `issue-pod-start-kind.sh`

  On two throwaway kind clusters with Agent Sandbox v1.0.3 and gVisor, made one after the other on the same amd64 Linux host, the second issue pod's `workspace-init` must run in no more time at the head than at the base, each arm on its own commit's worker image.
  At the head that pod's log gives each step's duration, and the durations add up to the run within 10 s.
  In both arms its workspace holds the whole tree of a tip of the default branch with no change.

```sh
bash scripts/e2e/issue-pod-start-kind.sh     # → "issue pod start kind e2e: PASS in <n>s", exit 0
bash scripts/e2e/issue-pod-start-small-kind.sh     # → "issue pod start small kind e2e: PASS in <n>s", exit 0
```

Where an issue pod of a large repository spends its start, and whether the head is no slower than the base.
Runs on an amd64 (x86_64) Linux host only, with `docker`, `go`, `git`, `kubectl`, `curl`, `jq`, `zstd` and a tar that supports `--zstd`, from a checkout whose `HEAD` is pushed to `cybermonklabs/legion`;
it installs kind and takes its node image as `shared-clone-kind.sh` does.
Before running either proof, make the worker image for each arm's commit available.

The run has two arms, `base` and then `head`, on the one host, so the ratio compares one machine with itself.
Each arm is a cluster of [`lib/kind-sandbox.sh`](./lib/kind-sandbox.md#libkind-sandboxsh)'s of its own, `legion-issue-pod-start-<pid>-<arm>`, made and deleted in turn, and deleted on any exit.
`head` is the checkout's commit, and `base` its merge base with `main`, as git reads it from `main`'s history and the head's, fetched without trees from `origin` ([`lib/merge-base.sh`](./lib/merge-base.md#libmerge-basesh)).
Each arm resolves its commit's worker image by digest.
If it is absent, run `gh workflow run release.yaml --ref main -f source_commit=<full-commit-sha>` and wait for its test image publisher.
Both arms run this checkout's script and driver, which build the same pod for both images, since the pod template, the init container's flags and its environment are the same at both commits.
The driver's `legion.yaml` gives the issue pod a CPU limit of 4 and a memory limit of 12Gi, requesting 500m and 2Gi, and the repository cache 2 CPUs and 4Gi, requesting 500m and 1Gi, the same in both arms (`issuePodStartLiveResources`, `internal/daemon/issue_pod_start_kind_test.go`):
the requests only place the pods on the runner's one node, and the memory limit leaves room for the tree the checkout writes, which gVisor counts as the pod's memory.

The node's local-path volumes, the cache's clone and each issue pod's clone and checkout, go to a host directory with at least 30 GB free, through `kind_sandbox_create`'s `VOLUMES`:
`/mnt/legion-e2e`, made with `sudo`, on a GitHub-hosted runner (`RUNNER_ENVIRONMENT=github-hosted`), and a directory of the run's work directory elsewhere.
Before each arm the run reads that directory's free space, and it ends void, exit 2, naming the bytes it needs and has, below 30 GB.
After each arm's cluster is deleted, the run removes the arm's own subdirectory, which `kind delete cluster` leaves, by its exact path and with a busybox container, since the node and the pods wrote it as their own users.
That container has a 600-second deadline, and the subdirectory must then be gone.
A removal that fails, passes its deadline or leaves the subdirectory fails the arm's `<arm>-teardown` check and keeps the path, so the exit cleanup tries the removal once more;
a second failure there is named, and it fails a run that had passed.

|check|what it holds|
|:---|:---|
|`prerequisites`|an amd64 host, the tools, kind, and the volumes' host directory|
|`arms`|the head is `git rev-parse HEAD`, the base is GitHub's merge base of `main` and the head, and the registry has a worker image of each|
|`binaries`|a static test binary of `TestTwoIssuePodsStartLive` (`internal/daemon/issue_pod_start_live_test.go`, `-tags e2e`), which both arms run|
|`<arm>-disk`|the volumes' host directory has 30 GB free|
|`<arm>-cluster`, `<arm>-agent-sandbox`, `<arm>-gvisor`|as `burstable-kind.sh`'s, through the lib, with the arm's volumes on the host directory|
|`<arm>-images`|the arm's worker image, pulled into the node's containerd|
|`<arm>-launch`|the driver writes the `legion.yaml` and launches the first issue root through the runtime's `Spawn` under `runtimeClassName: gvisor`; once the repository cache that launch made is Ready, it reads the volume the first pod's claim is bound to and ends the first pod through the runtime's `ReleaseIssue`; the script reads GitHub's tip of the default branch with `git ls-remote` (T0), the driver launches the second root, and the script reads the tip again once the driver returns (T1); each launch and the cache have 30 minutes; a container the kernel killed for memory (`OOMKilled`) fails the run, naming it, and so does a second pod whose `workspace-init` the kubelet restarted|
|`<arm>-provision`|the second pod has one `workspace-init=0` init-container status|
|`<arm>-times`|the run of the second pod's `workspace-init`, its `finishedAt` less its `startedAt`, and the time from the pod's creation to its `roles` container's start, which the driver reads from the pod as the API server holds it, in whole seconds|
|`<arm>-log`|`kubectl logs <pod> -c workspace-init` ends with its workspace line; at the head every step line has a duration, and the durations add up to the run within 10 s; at the base, the summary line's two durations, the transfer's and the history check's|
|`<arm>-workspace`|in the workspace, as the launched architect: `jj sparse list --ignore-working-copy` prints `.`, `jj diff --summary`, the one jj command that snapshots the working copy, prints nothing, `jj diff --stat --ignore-working-copy` prints only `0 files changed, 0 insertions(+), 0 deletions(-)`, `git status --porcelain --untracked-files=no` prints nothing, and `git ls-files \| wc -l`, `git ls-tree -r --name-only HEAD \| wc -l` and the count of files and links `find` lists outside `.git` and `.jj` are equal|
|`<arm>-start-commit`|`@-` is the clone's `origin/<default branch>`, and it is T1, or T0 is an ancestor of it and it an ancestor of T1, by `git merge-base --is-ancestor` in a scratch repository of the run's that fetched T1 with `git fetch --filter=tree:0`|
|`<arm>-refs`|outside `refs/jj/`, the second pod's clone holds its issue's bookmark `refs/heads/legion/START-2`, the default branch, `refs/remotes/origin/HEAD` and `refs/remotes/origin/<default branch>` alone|
|`<arm>-volumes`|the two pods' claims are bound to two different volumes|
|`<arm>-teardown`|the arm's cluster is deleted, by a `kind delete cluster` that succeeds within its deadline and a listing within its own deadline that no longer names the cluster, and its volumes' subdirectory is gone|
|`verdict`|prints, for each arm, `ARM <base\|head> commit=<sha> image=<image by digest> run=<s>s create-to-roles=<s>s` and the second pod's `workspace-init` log, then the ratio of the two runs; the head's run is at most the base's, with no added seconds|

What the proof stands in for lies outside the start, as `shared-clone-kind.sh`'s does:
the agent is a sleep stub, the store answers for an issue's first launch, the repository is public, and the roles' gh files hold a placeholder token.
The loader, the runtime, Agent Sandbox's pod, the repository cache, the init containers, git, jj and gVisor are the real ones.
`issue_pod_start_kind_test.go`, untagged, builds the proof's `legion.yaml` through the loader and its runtime through `sandboxOptions` and `sandbox.New` on every `go test`, and holds both pods' reservations, the providers Secret and the runtime's leak check reader (`kindProofOptions` in `burstable_kind_test.go`);
what the cluster holds only the live run sees.
`ISSUE_POD_START_EVIDENCE_DIR` (default a fresh `/tmp` directory, kept and printed) keeps the transcript and, for each arm, the `legion.yaml`, the driver's result, the second pod's manifest and its `workspace-init` log, and on a failure what the cluster held.

For the timing comparison, an equal or faster head passes, and a slower head fails.
