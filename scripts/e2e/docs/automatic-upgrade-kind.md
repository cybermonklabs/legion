# automatic-upgrade-kind.sh

- `automatic-upgrade-kind.sh`

  on a throwaway kind cluster with Agent Sandbox v1.0.3 and gVisor, run as a GitHub-hosted proof at a branch's head alone, the whole daemon keeps and resumes a task through an ordinary upgrade of the daemon and its worker image and through two update rounds it opens itself, with no controller:
  the idle release refuses the pod while the implementer's work is not on origin and releases it after the role's push, and the implementer comes back in its session in a pod of the new image whose workspace holds the work;
  a round over a slot the pod lacks keeps the pod while new work is not on origin and ends with no replacement, and after the push a second round replaces the pod in the middle of the push's turn and the implementer resumes that turn's task in its session with both works;
  a person's open question on the task stays open throughout, and each of four negative controls fails at its own step

```sh
bash scripts/e2e/automatic-upgrade-kind.sh                       # the proof, then each control -> "automatic upgrade kind e2e (...): PASS in <n>s", exit 0
bash scripts/e2e/automatic-upgrade-kind.sh --positive            # the proof alone
bash scripts/e2e/automatic-upgrade-kind.sh --control discard-work  # one control alone, which passes where the driver fails at its step
gh workflow run e2e.yaml -R cybermonklabs/legion --ref <branch> -f script=automatic-upgrade-kind
```

The live proof that an ordinary automatic upgrade keeps a task's work, its session and its open person request, and resumes the task, with no controller.
The driver is `packages/daemon/internal/daemon/automatic_upgrade_live_test.go` (`-tags e2e`), with its world in `automatic_upgrade_world_live_test.go` and the `legion.yaml` of each boot in `automatic_upgrade_config_test.go`.
It runs on a throwaway kind cluster with Agent Sandbox v1.0.3 and gVisor from [`lib/kind-sandbox.sh`](./lib/kind-sandbox.md#libkind-sandboxsh), `legion-upgrade-<pid>`, as [`role-profile-kind.sh`](./role-profile-kind.md#role-profile-kindsh) does.
The whole daemon boots its own Sandbox runtime and runs one task of a scratch project: one root in implementing, whose implementer runs on Oh My Pi in an issue pod.
The seed stores version 1 of the owner's plan before `startRoles` starts the worker: task `a`, running its `implementer` step, and task `b`, which needs `a` and so is the one task that merges, waiting with a `reviewer` step.
Task `a` takes its branch as a task's first start gives it (`record.Store.AssignTaskBranch`): the issue's own branch, which the pull request is on and every push of the run goes to.
The project's controller is the operator's (`controller: operator`), and the run starts none, so no controller can agree a minute or forward an approval.

The script builds a static listener and `fixturebuckets` in the driver's binary directory and passes that directory through `LEGION_E2E_PREBUILT_ENVOY`.
The shared fixture provisions each run's own NATS through the same server's loopback address and port before starting the listener.

The run's world is the driver's own, in a container of the worker image on the kind network, every service bound on that container's address, which the pods reach:
git's `http-backend` over TLS under a CA of the run's, which the daemon's `git_base_url` and `git_ca_file` name, so every clone, fetch and push of the run reaches it and the driver reads each branch from the repository itself;
GitHub's REST stand-in, which answers the repository and its branches from that server;
the Dispatch stand-in of the live proofs, with Dispatch's `ask.opened` of a person's question on the task published on the stream the daemon consumes;
and a model stand-in, which scripts the implementer's acts with its own `bash` tool: a `jj commit` it does not push, a `jj git push` of the issue's branch, and a read of which commits its workspace holds.

Before starting the listener, the driver provisions its NATS server through the server's loopback address with this checkout's `fixturebuckets` (`packages/envoy/internal/testnats/cmd/fixturebuckets`).
The script builds that static binary beside the listener and passes their directory through `LEGION_E2E_PREBUILT_ENVOY`, so provisioning needs no Go compiler or source tree in the driver container.

The stand-in reads no word of a prompt or a daemon message: which act a turn takes is the driver's queue, and an act that waits for the daemon's refusal waits on the store's record of it (`idle_release_declines`).
Where an act must follow the driver's read, the stand-in holds that answer open, writing a ping every fifteen seconds, until the driver lets it go.
It holds the turn that pushes work 2 open after the push, so the second round's bound replaces the pod while that turn runs.

The image the run starts from is the one `ghcr.io/cybermonklabs/legion-worker` publishes for the checkout's commit (`sha-<first 12 hex>`), or `LEGION_E2E_IMAGE`; it is published for a branch's head alone, so the hosted row is `dispatch_only`.
The image the run upgrades to is built from it with one label more (`docker build`) and loaded into the kind node (`kind load docker-image`).
kind's load runs `ctr images import --all-platforms --digests` on the node, which names the image by its tag and by `import-<date>@<digest>` alone, so the `upgrade-image` step reads the digest the node's tag names (`ctr images ls`), tags it there as `docker.io/library/legion-e2e-upgrade@<digest>`, the reference the driver pins, and waits up to 30 s for the node's CRI to resolve that reference, so a pod's start finds it on the node with no registry pull.

Each step prints `== <step>`, what it read, and `ok <step>` or `FAIL <step>: <why>`; the first failure ends the driver.

|step|what it holds|
|:---|:---|
|`boot-on-the-image-the-run-starts-from`|the daemon loads the boot's file, seeds the task through its start path and serves|
|`the-task-holds-unpushed-work-and-an-open-person-request`|the implementer committed work 1 and origin does not hold it; the daemon's record of the person's question is open on the person's turn; the task runs in one pod of the first image; the claim's session is recorded|
|`part1-the-daemon-and-worker-image-upgrade-drains-the-pod`|the daemon stops and boots again on the second image while the implementer is still in its first turn; the pod keeps running on the first image and no update round opens|
|`part1-the-unsafe-release-is-refused-and-the-pod-kept`|the idle release's read of the quiet pod finds work 1 and is refused: the decline names the pod and the work, the pod is the same pod 15 s later, origin does not hold work 1, and no round is open|
|`part1-the-role-pushes-the-work-in-the-turn-the-refusal-opens`|the implementer's turn the refusal's message opens pushes work 1, and origin's issue branch holds it|
|`part1-the-release-takes-the-pod-after-the-push`|the next release takes the pod and the implementer stands suspended, with no round opened in part 1|
|`part1-the-task-resumes-in-its-session`|the released worker's backstop brings the implementer back in one new pod of the second image alone; its first turn carries the turns of its session before the release, and the daemon lists the same session|
|`part1-the-work-is-recovered-after-the-release`|the new pod's workspace holds work 1 and origin does; the task stands in implementing at its generation, its claim has not failed, and the question is open|
|`part2-the-plan-names-a-slot-the-pod-was-built-without`|while the implementer's turn of work 2 runs, the driver gives version 2 of the plan, which changes waiting task `b` to `implementer:followup` and adds task `c`, which needs `a` and `b`, with the step `reviewer`; the daemon names `b`'s agent `implementer-2`, a slot the pod was built without, and opens an update round over the pod|
|`part2-the-first-round-keeps-the-pod-with-unpushed-work`|the round's read finds work 2 and keeps the pod: the round ends with no replacement, the keep names the pod and the work, and origin does not hold work 2|
|`part2-the-role-pushes-the-work-in-a-later-turn`|a turn that opened after the keep pushes work 2, and origin's issue branch holds it; the stand-in keeps that turn open|
|`part2-a-second-round-replaces-the-pod`|a second round opens over the pod and, at its bound, replaces it with a pod built with the slot `implementer-2` while the push's turn still runs|
|`part2-the-task-resumes-in-its-session-with-its-work`|the implementer's first turn in the replacement pod, which the task the replacement cut off opens when the daemon sends it again, carries its session's turns, the daemon lists the same session, and the pod's workspace holds work 1 and work 2; the task and the question are kept|
|`no-controller-took-a-turn`|the project's controller sent no model request and was never launched|

The driver gives version 2 as `register_plan` does once it has read the document (`nameSecondImplementer`): the plan's checks (`plan.Refusals`), then `intake.PlanGiven` under the route's own id, with version 1 as the plan in force the route read, applied through the workflow, which judges the version's attestation against the stored plan in force (`plan.UnattestedSince`) while it applies it.
The workflow takes it because it changes only waiting task `b`, adds waiting task `c` and keeps running task `a`, its step and its agent; its naming of agents keeps `a`'s implementer, gives the key `followup` the agent `implementer-2`, and gives `c`'s reviewer the name `reviewer` that `b`'s reviewer had (`record.NameAgents`).
Task `c`'s reviewer attests the work of `a` and `b`, which `register_plan` asks of a task whose steps a version changes, as `b`'s, and of a task whose attester it takes away, as `a`'s, which `b`'s reviewer attested in version 1.
The plan's agents include those of waiting tasks, so the pod lacks a slot while `b` cannot start yet; the drift, the rounds, their reads, the keep, the replacement and the resume are the daemon's own.
Where no turn of the implementer opens on its own where the driver waits for one (the refusal's message, or the resume after the second round), the driver delivers a task through the operator's API and `report.json` records it as a person's act.

Each control runs the driver again on the same cluster with `LEGION_E2E_UPGRADE_CONTROL` set, and passes only where the driver fails at its step:

|control|what it does|the step it fails at|
|:---|:---|:---|
|`controller-minute`|the upgrade waits for the project's controller to agree its minute, which no controller of this run does|`part1-the-controller-agrees-the-upgrade-minute`|
|`replace-unsafe`|the pod the refused release keeps is deleted behind the daemon's back, a worker replaced silently while its work is not safe|`part1-the-unsafe-release-is-refused-and-the-pod-kept`|
|`discard-task`|the operator forgets the implementer's session while it is released, so the task comes back with nothing of what it did|`part1-the-task-resumes-in-its-session`|
|`discard-work`|origin's issue branch is set back to the default branch while the pod is released, so the replacement's workspace does not hold the work|`part1-the-work-is-recovered-after-the-release`|

It runs on an amd64 (x86_64) Linux host with `docker`, `go`, `git`, `bun`, `openssl`, `jq`, `kubectl`, `curl`, `zstd`, a tar with `--zstd`, `awk`, `sha256sum` and `sha512sum`.
The daemon is on `dispatch_token_broker`: its `runtime.kubernetes.agent_secrets` is [`lib/kind-broker.sh`](./lib/kind-broker.md#libkind-brokersh)'s fake broker, which `bun` bundles and the cluster serves over https under a CA `openssl` makes, and the `broker-registrations` check fails a run in which the daemon registered no role's session there.
It installs kind and takes its node image as `shared-clone-kind.sh` does.
The cluster, the containers, the image it built and the work directory are deleted on any exit, and each run first deletes what an earlier run left in the `legion` namespace.
`AUTOMATIC_UPGRADE_KIND_EVIDENCE_DIR` (default a fresh `/tmp` directory, kept and printed) keeps the transcript and, for each run under its own name, the driver's `proof.log`, `report.json` with every step, every snapshot of the task and every person's act, each boot's file and daemon log, every model request, the git server's and GitHub's request logs, the logs of every pod the run starts, and, on a failure, what the cluster held.
The pod logs are under `pods/`: every container's log of each pod of the `legion` namespace (`pods/containers/<namespace>_<pod>_<uid>/<container>/`), the role pods' among them, and every log file of the role state homes on each pod's issue volume, where Oh My Pi writes its own log and the plugins' lines in it (`pods/volumes/<claim>_legion_<pod>-issue/scratch/state/<slot>/`).
The script copies both from the kind node every 5 s while the driver runs and once after it ends, since the kubelet and the volume's provisioner delete a pod's files with the pod, so a pod a release or an update round took keeps the copy made last before it went.
