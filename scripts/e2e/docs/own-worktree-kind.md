# own-worktree-kind.sh

This proof runs verification check `v-own-worktree` for task placement on a private kind cluster with Agent Sandbox and gVisor.
It starts a whole daemon, a listener built from the checkout, scratch Dispatch, NATS and PostgreSQL, as [`first-message-pod-kind.sh`](./first-message-pod-kind.md#first-message-pod-kindsh) does.
Each task's agent is a real Oh My Pi session in a Legion Sandbox pod.
A scripted stand-in model decides each shell command a session runs and reads what it printed.
The daemon launches every task through its task workflow, from the plan the driver selects in Dispatch, so each launch takes its place from Dispatch's launch binding.

```sh
bash scripts/e2e/own-worktree-kind.sh --unit
LEGION_E2E_IMAGE='<head image>@sha256:<digest>' \
  bash scripts/e2e/own-worktree-kind.sh
```

The first command runs the judge's tests, with no Docker or Kubernetes.
The live run needs amd64 Linux with Docker, kubectl, curl, jq, zstd, tar with zstd support, Git, bun, openssl, Python 3 and a worker image.
Without `LEGION_E2E_IMAGE`, the script names the published worker image of the checkout's commit.
`LEGION_E2E_IMAGE` names a registry digest or a local Docker tag; the script loads a tag into kind and gives the pods the node's digest of it, as [`task-placement-kind.sh`](./task-placement-kind.md#task-placement-kindsh) does.
The proof runs in a container of that image on the kind network, beside the run's PostgreSQL, and builds its driver and listener there.

## The plan

| Task | Role | Place | Pod slot |
| --- | --- | --- | --- |
| `a` | implementer | absent | `implementer` |
| `t` | tester | `issue` | `tester` |
| `r` | reviewer | `issue` | `reviewer` |
| `b` | implementer | `worktree` | `merger` |
| `c` | reviewer of `b` | `issue` | `planner` |
| `d` | implementer | `pod` | `architect` |
| `j` | joiner of all, merges | `issue` | never starts |

The repository is the public `octocat/Hello-World`.
Dispatch binds `b` and `d`, which have no input, to the head of the repository's default branch.
It reads that head through its GitHub App client, which the driver points at a GitHub stand-in that answers it for this repository.

## What the driver does

1. `a` appends a line to the first tracked file of the issue copy, then writes a tick each second inside its own turn.
2. While `a` writes, the driver ends the processes of `t` and `r` (SIGTERM to their slot's `role-init`), and the daemon relaunches the same attempts.
   The driver records the ticks, the copy's `HEAD`, branch and edited file before and after, and the window of the attach.
3. The driver ends `a`'s turn; `a` starts a background writer and its turn ends.
   The driver relaunches `t` again while the background writer writes.
4. The driver selects a second plan generation that moves `b` to `issue`, ends `b`'s process, and records the relaunch of that attempt.
5. The driver submits `b`'s report and `c`'s failing report of `b` through the daemon's Dispatch client, and records where `b`'s next attempt runs.

Each session prints its own working directory (`pwd -P`), `LEGION_WORKSPACE`, its pod's name and `POD_UID`.
The driver reads the copies beside the issue copy and the issue's running pods.

Every pod of the run mounts a system Git configuration whose `trace2.eventTarget` is a world-writable directory.
So Git Trace2 records each Git command of the launcher, `role-init` and every agent in the issue pod, with its `cmd_ancestry`.
The judge leaves out the commands of an agent, and rejects a checkout, branch change, reset or status in an attach window.
The driver's own reads of the copy run with the trace turned off.

[`lib/own-worktree-judge.py`](../lib/own-worktree-judge.py) `placed` decides each arm from `<evidence>/<arm>.json`.

## Controls

Each control is a setting of the fixture, and runs on a rig of its own before the positive arm.

| Arm | Setting | Must fail |
| --- | --- | --- |
| `force-tester-copy` | `t` is `worktree` | `shared-copy`, `resources` |
| `wait-for-implementer` | `a`'s foreground writer stops before the attach | `overlap` |
| `reset-file` | the edited file is reset during the attach | `preserved` |
| `ignore-copy` | `b` is `issue` | `b-placement`, `resources` |
| `ignore-pod` | `d` is `issue` | `d-placement`, `resources` |
| `sandbox-status` | `git status` runs in the issue pod during the attach | `forbidden-trace` |
| `placed` | none | nothing |

Missing or unreadable evidence is `UNKNOWN`, and never passes a control.
Set `OWN_WORKTREE_KIND_ARMS` to a space-separated list of arms to run only those.

## Evidence

`OWN_WORKTREE_KIND_EVIDENCE_DIR` holds the source revision, the worker image, each arm's observations, and, per arm, the daemon log, the stand-in's requests, the Git trace and the cluster state.
Without it, the script makes a directory and prints it at exit.
