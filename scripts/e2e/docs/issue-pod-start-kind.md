# issue-pod-start-kind.sh

- `issue-pod-start-kind.sh`

  on two throwaway kind clusters with Agent Sandbox v1.0.3 and gVisor, made one after the other on one GitHub-hosted runner at a branch's head alone, the second of two issue pods of `rust-lang/crates.io-index` that Legion's own loader, `sandboxOptions` and Sandbox runtime build runs its `workspace-init` in no more time at the head than at the base, the head's merge base with `main`, each arm on its own commit's worker image;
  at the head that pod's log gives each step's duration, and the durations add up to the run within 10 s, and in both arms its workspace holds the whole tree of a tip of the default branch with no change

```sh
bash scripts/e2e/issue-pod-start-kind.sh     # → "issue pod start kind e2e: PASS in <n>s", exit 0
bash scripts/e2e/issue-pod-start-small-kind.sh     # → "issue pod start small kind e2e: PASS in <n>s", exit 0
gh workflow run e2e.yaml --repo cybermonklabs/legion --ref <branch> -f script=issue-pod-start-kind     # the first, on a GitHub-hosted runner, at the branch's head
gh workflow run e2e.yaml --repo cybermonklabs/legion --ref <branch> -f script=issue-pod-start-small-kind     # the second, the same way, only once the first e2e run's head-worker-image job has printed its build run, which this run then finds and waits on
```

Where an issue pod of a large repository spends its start, and whether the head is no slower than the base.
Runs on an amd64 (x86_64) Linux host only, with `docker`, `go`, `git`, `kubectl`, `curl`, `jq`, `zstd` and a tar that supports `--zstd`, from a checkout whose `HEAD` is pushed to `cybermonklabs/legion`;
it installs kind and takes its node image as `shared-clone-kind.sh` does.
`.github/e2e-scripts.json` lists both scripts as hosted proofs, `dispatch_only`, for `shared-clone-kind.sh`'s reason:
each arm runs the worker image of its own commit; e2e.yaml's `head-worker-image` job builds the head's image for a dispatch at a branch's head, and the nightly's `main` may have none yet.

The run has two arms, `base` and then `head`, on the one host, so the ratio compares one machine with itself.
Each arm is a cluster of [`lib/kind-sandbox.sh`](./lib/kind-sandbox.md#libkind-sandboxsh)'s of its own, `legion-issue-pod-start-<pid>-<arm>`, made and deleted in turn, and deleted on any exit.
`head` is the checkout's commit, and `base` its merge base with `main`, as git reads it from `main`'s history and the head's, fetched without trees from `origin` ([`lib/merge-base.sh`](./lib/merge-base.md#libmerge-basesh)).
Each arm's pods run `ghcr.io/cybermonklabs/legion-worker:sha-<the first 12 hex of its commit>` by digest, and the run fails naming the tag when the registry has none:
e2e.yaml's `head-worker-image` job waits on a `worker-image.yaml` run dispatched on the branch at its head (dispatching one when none is queued, running or succeeded), which publishes the head's, before the proof starts, and `release.yaml` builds a `main` commit's only for a push whose paths call it, so a base without one needs `gh workflow run worker-image.yaml --repo cybermonklabs/legion --ref <a branch at the base>`.
Both arms run this checkout's script and driver, which build the same pod for both images, since the pod template, the init container's flags and its environment are the same at both commits.
The driver's `legion.yaml` gives each issue pod a CPU limit of 4 and a memory limit of 12Gi, requesting 500m and 2Gi, in both arms (`issuePodStartLiveResources`, `internal/daemon/issue_pod_start_kind_test.go`).
The memory limit leaves room for the checkout that gVisor counts against pod memory.

The node's local-path volumes go to a host directory with at least 30 GB free, through `kind_sandbox_create`'s `VOLUMES`:
`/mnt/legion-e2e`, made with `sudo`, on a GitHub-hosted runner (`RUNNER_ENVIRONMENT=github-hosted`), and a directory of the run's work directory elsewhere.
Before each arm the run reads that directory's free space, and it ends void, exit 2, naming the bytes it needs and has, below 30 GB.
After each arm's cluster is deleted, the run removes the arm's own subdirectory, which `kind delete cluster` leaves, by its exact path and with a busybox container, since the node and the pods wrote it as their own users.

|check|what it holds|
|:---|:---|
|`prerequisites`|an amd64 host, the tools, kind, and the volumes' host directory|
|`arms`|the head is `git rev-parse HEAD`, the base is GitHub's merge base of `main` and the head, and the registry has a worker image of each|
|`binaries`|a static test binary of `TestTwoIssuePodsStartLive` (`internal/daemon/issue_pod_start_live_test.go`, `-tags e2e`), which both arms run|
|`<arm>-disk`|the volumes' host directory has 30 GB free|
|`<arm>-cluster`, `<arm>-agent-sandbox`, `<arm>-gvisor`|as `burstable-kind.sh`'s, through the lib, with the arm's volumes on the host directory|
|`<arm>-images`|the arm's worker image, pulled into the node's containerd|
| `<arm>-launch` | The first pod runs under gVisor and releases its recorded volume; the second starts between two tip reads (T0 and T1) without an out-of-memory kill or init restart. |
| `<arm>-provision` | The second pod has one successful `workspace-init` init-container status. |
| `<arm>-times` | Kubernetes timestamps give the init container's run time and the elapsed time from pod creation to the start of `roles`. |
| `<arm>-log` | Both logs name the workspace path, and the head's step clock agrees with the measured run within 10 seconds. |
| `<arm>-workspace` | Jujutsu and Git report a clean checkout, with matching counts of tracked paths, tree entries, and files and links on disk. |
| `<arm>-start-commit` | The parent of the Jujutsu working-copy commit is `origin/<default branch>` and equals T1 or falls between T0 and T1 by Git ancestry. |
| `<arm>-refs` | The second clone has only the default branch, its own issue bookmark and the expected origin refs outside `refs/jj/`. |
| `<arm>-volumes` | The two claims are bound to different volumes. |
| `<arm>-teardown` | The arm's cluster and its volumes' subdirectory are gone. |
| `verdict` | The printed timings show that the head runs no longer than the base, except for the small proof's 10-second allowance. |

The agent is a sleep stub and the store answers for the first launch.
The repository is public and the roles' credential files hold placeholders.
`issue_pod_start_kind_test.go` checks the issue reservation and runtime configuration without a cluster.
Only the live proof sees the launches and the volumes.
`ISSUE_POD_START_EVIDENCE_DIR` (default a fresh `/tmp` directory, kept and printed) keeps the transcript and, for each arm, the `legion.yaml`, the driver's result, the second pod's manifest and its `workspace-init` log, and on a failure what the cluster held.
