# shared-review-kind.sh

- `shared-review-kind.sh`

  run as a GitHub-hosted proof at a branch's head alone, a Legion reviewer launched through the runtime's own `Spawn` at a recorded pull request head, as a real pane on a private tmux server and in an issue pod on a throwaway kind cluster with Agent Sandbox v1.0.3 and gVisor, reads that commit through `legion review-read file|diff` from the issue workspace's shared object store while the implementer's checkout holds a later edit;
  its reads keep their bytes under a display setting ordinary Git honours, run nothing but legion and the reader's Git and open no workspace configuration under strace, refuse a recorded head the store lacks, make no second clone, and read a moved head once the reviewer is started again at it, the implementer's checkout unchanged (check `c53-review-workspace`)

```sh
bash scripts/e2e/shared-review-kind.sh     # → "shared review kind e2e: PASS in <n>s (evidence: <dir>)", exit 0
gh workflow run e2e.yaml --ref <branch> -f script=shared-review-kind     # the same, on a GitHub-hosted runner, at the branch's head
```

Check `c53-review-workspace` on the build under proof: a reviewer reads the recorded pull request commit from the issue workspace's shared object store, never the implementer's working copy, a Git configuration the workspace supplies or a program the repository supplies, in tmux and in an issue pod.
Runs on an amd64 (x86_64) Linux host only, with `docker`, `go`, `git`, `kubectl`, `curl`, `jq`, `zstd`, a tar that supports `--zstd`, `dpkg-deb`, `tmux` and `strace`;
it installs kind and takes its node image as `shared-clone-kind.sh` does, and `.github/e2e-scripts.json` lists it as a hosted proof, `dispatch_only`, for that script's reason:
the pods run the worker image of the checkout's own commit, whose `legion review-read` is the reader under proof (`LEGION_E2E_IMAGE`, by digest, or `ghcr.io/cybermonklabs/legion-worker:sha-<the first 12 hex of HEAD>`, which e2e.yaml's `head-worker-image` job builds before the proof starts).
Its cluster is [`lib/kind-sandbox.sh`](./lib/kind-sandbox.md#libkind-sandboxsh)'s, `legion-shared-review-<pid>`, deleted on any exit.

Two arms run in turn, each a real reviewer launched through the runtime's own `Spawn` with the recorded head and base the daemon gives a reviewer (`runtime.SpawnSpec`'s `ReviewHead` and `ReviewBase`).
The tmux arm is `TestSharedReviewerInTmuxLive` (`internal/runtime/tmux/shared_review_live_test.go`, `-tags e2e`):
a reviewer pane on a private tmux server of the host (`newRig`), told the commits as the daemon tells a tmux reviewer (`specs.reviewerEnvironment`), over a shared clone and an implementer's checkout, a worktree of it at the recorded head, where the daemon's workspace layout puts them.
It makes every read under the pane agent's own environment and in its own working directory, and moves the head by starting the reviewer again on its session (`Resume`).
The pod arm's driver, `TestSharedReviewerInKindLive` (`internal/daemon/shared_review_live_test.go`, `-tags e2e`), launches the root architect of `REVIEW-1` on `octocat/Hello-World`, its implementer and its reviewer, all in the issue's one pod, and moves the head by launching the reviewer's next generation, which stops the first.
The script makes the commits there as the implementer, through the image's git wrapper, and every read as the reviewer, with `kubectl exec` in the `roles` container, inside the role's namespaces ([`lib/role-namespaces.sh`](../lib/role-namespaces.sh)'s `role_enter_sh`) and under its agent's own environment, read from `/proc/<agent>/environ`;
the driver and the script hand each other the pod, the commits, the moved head and the end of the script's reads through files, as `issue-pod-start-kind.sh`'s do.
A role's shim starts its agent only once the driver's worker stream acknowledges its hello, so the driver serves that stream until the script's last read in the pod, and a wait for the reviewer's agent fails at once, naming the driver's log, when the driver has ended.
The worker image has no strace, so the pod arm takes Debian trixie's, the release the image is built on: `strace` 6.13+ds-1 and `libunwind8` 1.8.1-0.1 from snapshot.debian.org, each package and each file pinned by sha256, copied into the reviewer's own `/tmp`, checked there, and run by the image's own loader with that directory as its library path, so no variable reaches a traced read.

Each observation is one file of the arm's evidence directory (`tmux/`, `pod/`), and one check that judges it the same way for both arms, named `<arm>-<observation>`;
a missing file, a missing or empty trace, or a byte other than the one expected fails it.
The fixture is `review-proof.txt`: `same-before`, `base`, `same-after` at the base, `recorded-one` in the middle at the recorded head and `recorded-two` at the moved head.

|check|what it holds|
|:---|:---|
|`binaries`, `strace-files`|a static test binary of the pod driver; the pinned strace and its libraries, each at its sha256|
|`tmux-driver`|`TestSharedReviewerInTmuxLive` passes and prints its own `--- PASS` line ([`lib/go-tests-passed.sh`](./lib/go-tests-passed.md#libgo-tests-passedsh)), having written the tmux arm's observations|
|`cluster`, `agent-sandbox`, `gvisor`, `images`|as `shared-clone-kind.sh`'s, through the lib|
|`pod-driver`, `pod-contracts`, `pod-commits`, `pod-strace`|the driver launched the architect and the implementer in one gVisor pod; the image's `legion version --contracts` names `review-shared-workspace` and its `legion review-read --help` answers; the implementer committed the base and the recorded head in its checkout; the pinned strace is in the reviewer's `/tmp`|
|`<arm>-launch`|the reviewer's agent was told the recorded head and base (`refs-1`), the workspace and the reader's Git (`launch-1`), and works in a directory outside the workspace and the shared clone|
|`pod-first-reads`|the script makes the pod arm's edits and reads at the recorded head, as the implementer and as the reviewer, and keeps each as the observation the checks after it judge, with the same functions as the tmux arm's|
|`<arm>-implementer-before`|after the review started, the implementer's checkout is at the recorded head and holds its edit `working-copy-edit`|
|`<arm>-recorded-file`|`legion review-read file review-proof.txt` prints the recorded head's bytes|
|`<arm>-baseline-diff`|`legion review-read diff` prints the full pull request diff from the base, three lines of context, and says on stderr why it is the full one|
|`<arm>-ordinary-diff`|with `diff.context=0` set in the shared clone's `.git/config`, ordinary `git diff`, run as the reviewer in the workspace, shows the change with no context, unlike the reviewer's diff|
|`<arm>-ordinary-trace`|under `strace -f -y -e trace=%file,%process`, ordinary `git diff` opens the shared clone's `.git/config`: the trace sees a configuration read|
|`<arm>-helper-trace`|the trace of `/bin/true`, run as the reviewer, shows its `execve`: the trace sees a program run|
|`<arm>-file-trace`, `<arm>-diff-trace`|under the setting, each read's bytes are those before it (`setting-file`, `setting-diff`), and its trace runs nothing but the legion the reviewer's `PATH` resolves, the legion that one runs and the reader's Git, runs that Git, reads the shared clone's `.git/objects`, and names nothing else of the clone or of the implementer's checkout, the two themselves only by a `stat`, nor resolves a relative path inside either|
|`<arm>-full-diff-without-prior`|`legion review-read diff <a previous head the store lacks>` prints the full diff and says the previous head is not in the store|
|`<arm>-missing-commit`|with `LEGION_REVIEW_HEAD` set to a commit the store lacks, `legion review-read file` exits non-zero, naming it, and prints no byte|
|`<arm>-implementer-after`|the implementer's checkout is still at the recorded head with its edit|
|`<arm>-moved-launch`|a commit onto the recorded head, made with Git's plumbing so no checkout moves, and the reviewer started again at it, told the moved head over the same base|
|`pod-moved-reads`|the script makes the pod arm's second edit and its reads at the moved head and keeps each as the observation the checks after it judge, with the same functions as the tmux arm's|
|`<arm>-moved-file`, `<arm>-moved-diff`, `<arm>-moved-local`|after a second edit of the implementer's checkout, the reads print the moved head's file and diff, and the checkout keeps the recorded head and holds `second-local-edit`|
|`<arm>-no-clone`|the state directory holds no `reviews/` (an issue pod's role-init makes it empty, to cover it) and one Git object store, the shared clone's|
|`pod-driver-end`|the script tells the driver its reads in the pod are done; the driver, whose worker stream served every one of them, exits 0 and prints its own `--- PASS` line ([`lib/go-tests-passed.sh`](./lib/go-tests-passed.md#libgo-tests-passedsh))|

The moved head is the driver's relaunch through the runtime, not the daemon's own: [`review-head-relaunch.sh`](./review-head-relaunch.md#review-head-relaunchsh) proves that a booted daemon sends a moved pull request to a review launched at the new commit.
What the pod arm stands in for lies outside the review read, as `shared-clone-kind.sh`'s does:
each agent is a sleep stub, the store answers for an issue's first launch, the repository is public, and the roles' gh files hold a placeholder token.
The runtimes, the loader, Agent Sandbox's pod, role-init's preparation of the review's objects, the image's `legion` and git, and gVisor are the real ones.
`SHARED_REVIEW_EVIDENCE_DIR` (default a fresh directory under `TMPDIR`, kept and printed) keeps the transcript, each arm's observations, each driver's log, the `legion.yaml` and the issue pod's manifest, and on a failure what the cluster held.
