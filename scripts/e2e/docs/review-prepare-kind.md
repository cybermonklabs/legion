# review-prepare-kind.sh

This proof shows that a reviewer's `legion launcher role-init` in a real Sandbox issue pod prepares the recorded review commits (`workspace.PreparePodReviewObjects`) on a repository of a production history's size, and that the preparation lists no whole history.
It runs a whole daemon, a listener built from the checkout, scratch Dispatch, NATS and PostgreSQL, the fake secrets broker and the scripted model stand-in, as [`first-message-pod-kind.sh`](./first-message-pod-kind.md#first-message-pod-kindsh) does, against a private kind cluster with Agent Sandbox and gVisor and the head worker image by digest.

```sh
gh workflow run e2e.yaml --repo cybermonklabs/legion --ref <branch> -f script=review-prepare-kind
LEGION_E2E_IMAGE='<head image>@sha256:<digest>' bash scripts/e2e/review-prepare-kind.sh
```

The first runs it on a GitHub-hosted runner at the branch's head, where e2e.yaml's `head-worker-image` job builds the head's worker image first; `.github/e2e-scripts.json` lists it as `dispatch_only` with `head_worker_image`.
The second runs it from an amd64 Linux checkout with Docker, kind, kubectl, curl, jq, zstd, a tar with zstd support, Git, bun and openssl.
Without `LEGION_E2E_IMAGE`, the script names the head worker image of the checkout's commit.
The proof's driver, `TestReviewPreparationInIssuePod` (`internal/daemon/review_prepare_kind_live_test.go`, `-tags e2e`), runs in a container of that image on the kind network, beside the run's PostgreSQL.
The node's local-path volumes go to `/mnt/legion-e2e` on a GitHub-hosted runner and to the run's work directory elsewhere, and the run ends void, exit 2, below 20 GB free there.

## The repository

The driver generates the repository and serves it from a git server of its own: git's `http-backend` over TLS, under a CA of the run's own (`newUpgradeOrigin` and `serve`, `internal/daemon/automatic_upgrade_world_live_test.go`).
The daemon's `git_base_url` and `git_ca_file` name that server and its CA, so the repository cache, each pod's clone and each reviewer's fetch reach it and trust it for it alone.

Its default branch has the shape measured on a production repository's default branch (`productionReviewHistory`, `internal/daemon/review_prepare_history_test.go`):

- 1,856,310 commits over about 100 days of committer dates, with one root and a first-parent chain of 657,509 commits;

- 366,806 merges on the first-parent chain, each bringing a side branch, and 511,247 merges inside side branches, each a merge of a newer first-parent commit into the side branch;

- the side branches' lengths, the commits each brings that the first-parent chain does not hold, by the measured histogram: 3,725 of none, 150,024 of one, 186,359 of two, 10,568 of three, 6,204 of four, then 2,745, 1,987, 1,094, 764, 480 and 324 of five to ten, 1,780 of 11 to 63, and 752 of 64 or more, the longest of 108,251;

- the side branches' fork ages, the first-parent steps from the merge back to the oldest first-parent commit the side branch reaches, by the measured log2 buckets from one step to 65,536 or more.

The 11 to 63 bucket holds the side branches the other buckets leave of the 366,806, so the counts add up to the merges on the chain.
Its lengths fall off as 1/length² across the bucket.
The bucket of 64 or more holds the longest side branch and a Pareto tail from 64, scaled so that every length adds up to the 1,198,801 commits off the first-parent chain and capped at the longest.
The longest side branches take the oldest forks.
The measured history's 1,540 octopus merges are written as merges of two parents.
A work commit changes one small file of 32 directories of 32 files, so a work commit adds four objects (the commit, a blob and two trees) and a merge, which takes its first parent's tree, one.

The generator, `reviewHistory`, plans the history from a fixed seed and writes it as one `git fast-import` stream, so one seed gives one history.
After the stream it writes each case's head on its issue's branch.
The run records the repository's `git rev-list --count`, `--first-parent --count` and `--merges --count` of `main`, its roots and `git count-objects -v` in `generator.txt`, and fails where the first two differ from 1,856,310 and 657,509.
`TestTheReviewHistoryGeneratorWritesTheShapeItIsGiven`, an ordinary untagged test, writes a history of a small shape through the real `git fast-import`, and holds the counts git gives to the shape and the side branches git shows to each bucket of its lengths and fork ages.

## The rig

The GitHub stand-in answers the repository as `answerFirstMessageRepository` does: its default branch, the issue branches, no role file, and each case's pull request at the head and base the case sets.
A reviewer's launch reads its base from that answer (`readReviewBase`, `internal/daemon/github_reads.go`) and its head from the pull request the driver records (`recordFirstMessagePullRequest`).

The daemon launches through a test-owned wrapper of the Sandbox runtime (`reviewTraceRuntime`).
It keeps every method of the runtime but `Spawn` and `Resume`, which add `GIT_TRACE2_EVENT` to the launch environment of the reviewer of a case's issue alone.
The runtime puts a launch's environment in the role's (`internal/runtime/sandbox/manifest.go`), and role-init's runner passes its own environment, less git's configuration pairs, to every git it starts (`internal/workspace/config.go`).
So each git the reviewer's role-init starts writes its own trace2 events to a file of the case's trace directory, under `/legion/scratch/tmp/review-prepare-trace2` on the issue's volume.
The daemon's three reads that ask for the Sandbox runtime by its type find none in the wrapper: the shape of the state an unstated caller is served, and the state's cache and token counts.
No launch reads them.

## Two cases, two issues

Each case is the first launch of a reviewer in an issue pod of its own, whose role-init prepares the commits.
Both issues' implementers launch at the daemon's boot, so both pods clone the history from the repository cache before either case runs.
A second issue keeps each case's head on that issue's own branch, which the pod's clone fetches, and lets the second case move `main` after its pod made its clone.
A relaunch of one reviewer at a moved head would need a whole review round (a request for changes, a push and a tester's pass, as [`review-head-relaunch.sh`](./review-head-relaunch.md#review-head-relaunchsh) drives), and the clone would hold no second head.

- `both-present`

  the pull request's head H1 is a side branch of the measured history's typical shape on the issue's branch (a work commit forked 184 first-parent steps back, then a merge of a newer first-parent commit into it), and its base B0 is the origin's `main` when the pod was made.
  Before the launch the driver shows, as the implementer in the pod, that `git cat-file -e` finds both in the workspace's shared clone.

- `base-missing`

  once its pod holds its clone, the driver pushes 1,000 more first-parent steps onto the origin's `main`, with their side branches, in the generator's shape, so the pull request's base B1 is absent from the pod's clone.
  Its head H2 is a side branch of the same typical shape on the issue's branch, which the clone holds.
  Before the launch the driver shows B1 absent from the shared clone and H2 present, and after it the git server's log shows an upload-pack request between the launch and the verified line, beside the fetch role-init started in the trace.

## The checks

Each case passes only where all three hold, and the run passes only where both cases pass.

1. The pod's `roles` log holds role-init's line `role-init: recorded review commits verified in <workspace>: head <H>, base <B>` for the case's head, base and workspace, within 45 minutes of the launch.
   The bound is the most time role-init's own code gives the preparation: its `git init` of its own store and its `cat-file -e` of each commit run under `workspace.CommandTimeout`, five minutes each, and everything after them, the fetches and the ancestry walk, under one `workspace.CloneTimeout`, 30 minutes.
   A line naming `prepare the recorded review commits`, a reviewer claim that failed, or no verified line in the bound fails the case, and the run prints that line.

2. The reviewer's shim registered in the case's pod and its first input carries the Dispatch mention that launched it (`firstMessagePodInput`, `firstMessagePodOneProcess`).

3. The preparation listed no history.
   The driver reads every trace2 file of the launch from the pod and prints each git with its command line, its time and whether role-init started it, a top-level session id, or a git did, a nested one such as fetch's connectivity `rev-list`.
   The preparation is every process that started before role-init's verified line, after which role-init starts the role's shim.
   A history listing is a `rev-list` of the preparation that role-init started and that takes no `--no-walk`, such as `rev-list --topo-order --max-count=4096 <base> <head>`.
   The case fails on any, and the run prints each with its time beside the control's.

The control is one whole-history listing, `git -c core.commitGraph=false -c core.multiPackIndex=false rev-list --topo-order --max-count=1 <B> <H> --`, run in the case's pod as the implementer after the case, over the same shared clone, with no system or global git configuration, as role-init's reader runs its git.
Its time is the one git's own trace2 gives it.
A control under ten seconds ends the run void, exit 2, naming the time, since a listing that fast could hide in the preparation's time.
So does a launch whose trace directory holds no file, or no top-level `cat-file` of the preparation, since that trace shows nothing of it.

At `d4dbb8d2d4e8f350c2c52863964a8655c28446fc`, the commit before the preparation was bounded (cybermonklabs/legion#11473), the preparation runs `rev-list --topo-order` over the whole history at least once, so check 3 fails there and prints that listing.
On a fresh store, role-init itself still verifies the commits there, only slower, so checks 1 and 2 pass there too.

## Waits and bounds

| what | bound | from |
| :--- | :--- | :--- |
| both pods provisioned and their implementers registered | 120 minutes, cut to the test's deadline less 45 | the hosted job's room, which no verdict reads |
| the verified line (check 1) | 45 minutes from the launch | `3 × workspace.CommandTimeout + workspace.CloneTimeout` |
| the reviewer's registration and first input (check 2) | 10 minutes | `firstMessagePodInput` |
| the control | at least 10 seconds, or void | a listing shorter than that could hide in the preparation's time |
| the driver | `-test.timeout=200m` | the provisioning room, both cases and the generation |
| the job | 260 minutes | the driver, the cluster, the image load and the driver's build |

## Evidence

`REVIEW_PREPARE_EVIDENCE_DIR` (default a fresh directory under `RUNNER_TEMP`, kept and printed) holds the transcript (`transcript.log`), the driver's output (`proof.log`), the daemon's log (`daemon.log`), the git server's log (`origin.log`), `generator.txt` and the fake broker's log.
For each case, `both-present/` and `base-missing/` hold the pod's init container logs, the `roles` log (`roles.log`), every trace2 file of the launch (`trace2/`) and its summary (`trace.txt`), the control's trace (`control-trace2.json`) and `verdict.json`: the generation, the launch and verified times, the merge-base lines role-init wrote, the history listings, the control's time and the verdict.
A void run also leaves `void.txt`, which names why.
