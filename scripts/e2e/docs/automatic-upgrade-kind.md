# automatic-upgrade-kind.sh

- `automatic-upgrade-kind.sh`

  on a throwaway kind cluster with Agent Sandbox v1.0.3 and gVisor, run as a GitHub-hosted proof at a branch's head alone, the whole daemon keeps a task's existing pod through an image-only upgrade and later replaces it through update rounds, with no controller:
  controlled daemon-clock jumps cross the former quiet periods with work first unpushed and then pushed, retaining the pod on its old image, the session and the person's open question;
  a round over a plan slot the pod lacks keeps unpushed work, and a later push permits a second round to replace the pod on the upgraded image with the same session and both commits;
  each of two negative controls must fail at its named step.

```sh
bash scripts/e2e/automatic-upgrade-kind.sh                       # the proof, then each control -> "automatic upgrade kind e2e (...): PASS in <n>s", exit 0
bash scripts/e2e/automatic-upgrade-kind.sh --positive            # the proof alone
bash scripts/e2e/automatic-upgrade-kind.sh --control replace-unsafe  # one control alone, which passes where the driver fails at its step
gh workflow run e2e.yaml -R cybermonklabs/legion --ref <branch> -f script=automatic-upgrade-kind
```

Image-only drift does not replace an admitted issue's pod, even after work is pushed.
An update round remains an explicit replacement route when the pod's workspace is safe.
The driver is `packages/daemon/internal/daemon/automatic_upgrade_live_test.go` (`-tags e2e`), with its world in `automatic_upgrade_world_live_test.go` and the `legion.yaml` of each boot in `automatic_upgrade_config_test.go`.
It runs on a throwaway kind cluster with Agent Sandbox v1.0.3 and gVisor from [`lib/kind-sandbox.sh`](./lib/kind-sandbox.md#libkind-sandboxsh), `legion-upgrade-<pid>`, as [`role-profile-kind.sh`](./role-profile-kind.md#role-profile-kindsh) does.
The whole daemon boots its own Sandbox runtime and runs one task of a scratch project: one root in implementing, whose implementer runs on Oh My Pi in an issue pod.
The seed stores version 1 with one task running its implementer step before `startRoles` starts the worker.
The project's controller is the operator's (`controller: operator`), and the run starts none, so no controller can agree a minute or forward an approval.

The script builds a static listener and `fixturebuckets` in the driver's binary directory and passes that directory through `LEGION_E2E_PREBUILT_ENVOY`.
The shared fixture provisions each run's own NATS through the same server's loopback address and port before starting the listener.

The run's world is the driver's own, in a container of the worker image on the kind network, every service bound on that container's address, which the pods reach:
git's `http-backend` over TLS under a CA of the run's, which the daemon's `git_base_url` and `git_ca_file` name, so every clone, fetch and push of the run reaches it and the driver reads each branch from the repository itself;
GitHub's REST stand-in, which answers the repository and its branches from that server;
the Dispatch stand-in of the live proofs, with Dispatch's `ask.opened` of a person's question on the task published on the stream the daemon consumes;
and a model stand-in, which scripts the implementer's acts with its own `bash` tool: a `jj commit` it does not push, a `jj git push` of the issue's branch, and a read of which commits its workspace holds.
The stand-in reads no word of a prompt or a daemon message: the driver's queue chooses the next act.
A push that follows an update round's keep waits on that keep's stored record (`idle_release_declines`).
Where an act must follow the driver's read, the stand-in holds that answer open, writing a ping every fifteen seconds, until the driver lets it go.

The image the run starts from is the one `ghcr.io/cybermonklabs/legion-worker` publishes for the checkout's commit (`sha-<first 12 hex>`), or `LEGION_E2E_IMAGE`; it is published for a branch's head alone, so the hosted row is `dispatch_only`.
The image the run upgrades to is built from it with one label more (`docker build`) and loaded into the kind node (`kind load docker-image`).
kind's load runs `ctr images import --all-platforms --digests` on the node, which names the image by its tag and by `import-<date>@<digest>` alone, so the `upgrade-image` step reads the digest the node's tag names (`ctr images ls`), tags it there as `docker.io/library/legion-e2e-upgrade@<digest>`, the reference the driver pins, and waits up to 30 s for the node's CRI to resolve that reference, so a pod's start finds it on the node with no registry pull.

The daemon uses the existing `overrides.clock` seam with a wall-plus-offset clock in the driver.
The driver advances it by 11 minutes and then 3 minutes, first with work unpushed and again after the push.
These jumps cross the former ten-minute default idle period and the configured two-minute backstop without sleeping through either.
Timer callbacks and ordinary launch backoffs still run between jumps so the real cluster can progress.
For thirty seconds after each jump, the driver checks retention across the daemon's ten-second reconciliation passes: the pod UID and old image, the claim's session and launch generation, the task's phase and generation, the open question, and no release mark, release record or decline.
Its next real workspace command must find the earlier commit.
`TestAdmittedPodsStayRunningWithoutIdleRelease` owns the full controlled-clock lifecycle, historical recovery, authority and storage matrix; this kind proof does not duplicate that matrix.

Each step prints `== <step>`, what it read, and `ok <step>` or `FAIL <step>: <why>`; the first failure ends the driver.

|step|what it holds|
|:---|:---|
|`boot-on-the-image-the-run-starts-from`|the daemon loads the boot's file, seeds the task through its start path and serves|
|`the-task-holds-unpushed-work-and-an-open-person-request`|the implementer committed work 1 and origin does not hold it; the daemon's record of the person's question is open on the person's turn; the task runs in one pod of the first image; the claim's session is recorded|
|`part1-the-daemon-and-worker-image-upgrade-drains-the-pod`|the daemon stops and boots again on the second image while the implementer is still in its first turn; the pod keeps running on the first image and no update round opens|
|`part1-the-unpushed-task-stays-across-former-quiet-periods`|the implementer is between turns; clock jumps retain the same pod, old image, session, launch generation, task and open question, with no release or decline|
|`part1-the-role-pushes-without-a-release`|an operator-delivered task opens a turn in the retained session; the implementer pushes work 1 to the issue branch, without releasing the pod|
|`part1-the-pushed-task-stays-across-former-quiet-periods`|the same retention checks hold across further clock jumps with the work pushed|
|`part1-the-session-continues-with-its-work-in-the-retained-pod`|an operator-delivered task opens a turn in the same session; the real workspace command finds work 1 and commits unpushed work 2|
|`part2-the-plan-names-a-slot-the-pod-was-built-without`|while the implementer's turn of work 2 runs, the driver writes the plan in force with a later step of `implementer-2`, a slot the pod was built without, and the daemon opens an update round over the pod|
|`part2-the-first-round-keeps-the-pod-with-unpushed-work`|the round's read finds work 2 and keeps the pod: the round ends with no replacement, the keep names the pod and the work, and origin does not hold work 2|
|`part2-the-role-pushes-the-work-in-a-later-turn`|a turn that opened after the keep pushes work 2, and origin's issue branch holds it|
|`part2-a-second-round-replaces-the-pod`|a second round opens over the pod and replaces it with a pod built with `implementer-2` and the upgraded image|
|`part2-the-task-resumes-in-its-session-with-its-work`|the implementer's first turn in the replacement pod carries its session's turns, the daemon lists the same session, and the pod's workspace holds work 1 and work 2; the task and the question are kept|
|`no-controller-took-a-turn`|the project's controller sent no model request and was never launched|

No build of this head names a numbered agent in a plan (`record.NameAgents`, and `plan.Supported` refuses keyed steps and more than one task), so the driver writes the plan in force itself, as a later build's `register_plan` would store it; the drift, the rounds, their reads, the keep, the replacement and the resume are the daemon's own.
The driver opens the push and continuation turns in part 1 through the operator's delivery API and records both acts in `report.json`.
Part 2's push still follows the first round's keep in a later turn.
If replacement recovery opens no verification turn within eight minutes, the driver delivers a continuation task through the same API and records it.

Each control runs the driver again on the same cluster with `LEGION_E2E_UPGRADE_CONTROL` set, and passes only where the driver fails at its step:

|control|what it does|the step it fails at|
|:---|:---|:---|
|`controller-minute`|the upgrade waits for the project's controller to agree its minute, which no controller of this run does|`part1-the-controller-agrees-the-upgrade-minute`|
|`replace-unsafe`|delete the retained pod behind the daemon's back after the first clock jump while work 1 is unpushed; the retention assertion must detect it|`part1-the-unpushed-task-stays-across-former-quiet-periods`|

The positive `part2-the-first-round-keeps-the-pod-with-unpushed-work` step covers the update round's workspace protection.
The positive `part2-the-task-resumes-in-its-session-with-its-work` step compares the session and its earlier tool-call history and reads both commits from the replacement's real workspace.

It runs on an amd64 (x86_64) Linux host with `docker`, `go`, `git`, `jq`, `kubectl`, `curl`, `zstd`, a tar with `--zstd`, `awk`, `sha256sum` and `sha512sum`.
It installs kind and takes its node image as `shared-clone-kind.sh` does.
The cluster, the containers, the image it built and the work directory are deleted on any exit, and each run first deletes what an earlier run left in the `legion` namespace.
`AUTOMATIC_UPGRADE_KIND_EVIDENCE_DIR` (default a fresh `/tmp` directory, kept and printed) keeps the transcript and, for each run under its own name, the driver's `proof.log`, `report.json` with every step, every snapshot of the task and every person's act, each boot's file and daemon log, every model request, the git server's and GitHub's request logs, and, on a failure, what the cluster held.
