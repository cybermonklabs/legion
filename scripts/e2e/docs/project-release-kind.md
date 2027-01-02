# project-release-kind.sh

This proof runs `TestInstalledProjectReleaseAuthority` against a private kind cluster.
It starts a whole daemon, scratch Dispatch, NATS, PostgreSQL and the pinned Envoy listener that [`lib/pinned-listener.sh`](./lib/live-rig.md#libpinned-listenersh) builds, and the daemon runs each issue's implementer in a real Legion Sandbox pod of the head worker image.
The model is a scripted stand-in that commits work, starts a background job or declares a wait, as each case needs; GitHub App leases and the leak-check download are stand-ins too.

The proof gives the project seven issue pods and starts one pod of another project:

- three eligible pods: an idle agent whose finished task left an unpublished commit and an uncommitted change, a pod whose role process was stopped, and an agent that runs a background job;

- two agents in a declared wait on an unfinished task, one under the default plan and one under an owner plan document;

- an agent between turns on an unfinished task;

- an agent between turns on an unfinished task whose issue a person moves to Backlog.

Each of these issues has a child issue in Backlog, so a finished task cannot close its issue before the release.

It runs `legion project release --dry-run`, then `legion project release`, each with `--bound 1s --wait 45s --json`.
A relay on the worker stream records any `read-unpushed` or `workspace-work` frame that the daemon sends to a pod, and the stand-in model records each prompt, so a workspace read or a request for consent fails the proof.
The proof reads pods and Sandboxes through the Kubernetes API and the role processes through `kubectl exec ps`; it compares the pod and Sandbox UIDs, the owner, the process and its start time, the claim, session and generation, and the task's attempt, launch and binding before the release and past its bound.
Each held case then clears one way: the pod's last holder exits, a new plan version drops the task, the task completes, or the Backlog stop ends the original process.
The subtests are `eligible`, `waiting`, `between-turn` and `r36`; the proof writes its records to `project-release.json` in the evidence directory.

Run from an amd64 Linux checkout with Docker, kubectl, curl, jq, zstd, tar with zstd support, Git, bun, openssl and the head worker image available by digest:

```sh
LEGION_E2E_IMAGE='<head image>@sha256:<digest>' \
  bash scripts/e2e/project-release-kind.sh
```

Without `LEGION_E2E_IMAGE`, the script names the head worker image of the checkout's commit.
A release run that publishes no image tag leaves the image only as its `worker-oci` artifact.
Download it, and set `LEGION_E2E_IMAGE_ARCHIVE` to the OCI archive in it, with `LEGION_E2E_IMAGE` naming that archive's digest.
The script then loads the archive into Docker, for the driver container, and into the node's containerd, in place of a pull.
It needs Docker's containerd image store, which resolves the digest after a load.
The driver container renders the rig's grants at the pinned revision and runs the check's exact command:

```sh
go test -C packages/daemon -tags=e2e -count=1 -parallel=1 -timeout=12m -v \
  -run '^TestInstalledProjectReleaseAuthority$/^(waiting|between-turn|eligible|r36)$' ./internal/daemon
```

The run creates its own kind cluster and PostgreSQL container and removes both at exit.
Set `PROJECT_RELEASE_EVIDENCE_DIR` to choose the evidence directory.
