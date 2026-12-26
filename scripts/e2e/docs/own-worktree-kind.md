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
The driver container runs the kubectl that `command -v kubectl` finds, with its links resolved, mounted read-only; `LEGION_E2E_KUBECTL` names another binary.
A Legion pod needs it: its `kubectl` on `PATH` is a wrapper script, which does not run as kubectl in the container, and its Docker daemon, in another container, sees only the shared `/work`, so copy the static `/usr/local/bin/kubectl` to a directory on `/work` and name the copy in `LEGION_E2E_KUBECTL`.
The run's work and evidence directories are made under `TMPDIR`, or `/tmp`.
If `DOCKER_HOST` names a different filesystem namespace, set `TMPDIR` to an absolute path that the caller and the Docker daemon share at the same location: the driver container and the kind node bind-mount those directories.
The proof runs in a container of that image on the kind network, beside the run's PostgreSQL, and builds its driver and the rig's binaries there.

Where the Docker daemon has too little memory to compile the driver beside the cluster, build a kit from the same commit on a Go build machine, copy its directory to the kind host, and name that directory in `LIVE_RIG_PREBUILT`.
The script mounts it read-only at `/legion-kit` in the driver container, points `LEGION_E2E_PREBUILT_ENVOY`, `LEGION_E2E_LEGION_BINARY` and `LEGION_E2E_NATS_BIN` at it, and names the checkout in `LEGION_E2E_CHECKOUT_ROOT`, so the container builds no Go; the rig still packs its two plugins with Bun.
The kit holds the files [`lib/live-rig.sh`](./lib/live-rig.md#liblive-rigsh) takes from it (`driver`, `envoy-listener`, `grants.json`), the ones `internal/testbuild` takes (`listener`, `dispatch`, `fixturebuckets`), `legion` with `legiond` beside it, and `nats-server`.
`envoy-listener` and `grants.json` are the pinned listener and grants, made as the `pinned-listener` check makes them; their build information and revision must match the pins.
Keep the kit in a directory of its own, apart from the evidence directory, which the run writes into.
Build the rest from the checkout's root, one compile at a time:

```sh
export CGO_ENABLED=0 GOFLAGS=-p=1
go -C packages/daemon test -c -tags e2e -o "$KIT/driver" ./internal/daemon
go -C packages/daemon build -o "$KIT/legion" ./cmd/legion
go -C packages/daemon build -o "$KIT/legiond" ./cmd/legiond
go -C packages/envoy build -o "$KIT/listener" ./cmd/listener
go -C packages/envoy build -tags testhooks -o "$KIT/dispatch" ./cmd/dispatch
go -C packages/envoy build -o "$KIT/fixturebuckets" ./internal/testnats/cmd/fixturebuckets
GOWORK=off GOFLAGS='-mod=readonly -p=1' go -C packages/envoy build -o "$KIT/nats-server" github.com/nats-io/nats-server/v2
```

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
   The driver relaunches `t` again while the background writer writes, which is the last attach window.
4. With every attach window closed, `r`, whose relaunch joined the issue copy `a` works in, makes its first CodeGraph read, in this order: it waits while `.codegraph/legion-warm.lock` is held, reads `codegraph status --json`, and runs one read query (`codegraph query`).
   It runs no `sync`, `init`, `index` or `unlock`, as every role is told ([`roles/pod.md`](../../../packages/daemon/internal/prompts/roles/pod.md), "The `codegraph` index is Legion's").
   The judge's `codegraph-read` check requires the index to read `complete`, the action to be a read, and its exit to be 0: the issue's first launch builds the index, and a joining launch has no warm-up of its own.
   The arm's evidence holds the status, the lease and the warm-up's build record as they stood at the read, every invocation of the step, and what each action printed.
   Two processes reach the step: the relaunch that makes the joiner ends the replaced process's turn, and both wait on the same mark, so both run when it lands.
   Each invocation names itself by its process's `LEGION_GENERATION` and pid and writes a line as each action starts and another as it ends, so no invocation overwrites another's exit.
   The judge reads the invocation the joiner's live process made, and requires it to have run exactly one read, after the last attach window, exiting 0 — `v-own-worktree`'s one query.
   Separately it fails the check where **any** invocation ran a build, so a build in the process the relaunch replaced cannot hide behind the judged invocation's clean read.
5. The driver selects a second plan generation that moves `b` to `issue`, ends `b`'s process, and records the relaunch of that attempt.
6. The driver submits `b`'s report and `c`'s failing report of `b` through the daemon's Dispatch client, and records where `b`'s next attempt runs.
   The judge's `plan-change` check reads where that next attempt started; that `b`'s own launches stayed in `b`'s copy is `b-placement`'s, so an arm with no copy of `b`'s own fails that one alone.

A placed task's copy is named from Dispatch's place key, so the judge never builds that name or takes it from the process's own working directory.
It reads each observation against the launch binding the driver records beside it (`place` and `place_key` from Dispatch): the task's binding gives it a copy of its own, its process ran beside the issue copy rather than in it, and the attempt kept one directory across its relaunch.
   It takes that place only from the process the daemon bound the next attempt's launch to: `b`'s earlier process can still take a turn before the daemon stops it.

Each session prints its own working directory (`pwd -P`), `LEGION_WORKSPACE`, its pod's name, `POD_UID` and its process's `LEGION_GENERATION`.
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
| `joiner-builds` | the joiner runs `codegraph index` until it succeeds and then reads | `codegraph-read` |
| `placed` | none | nothing |

Missing or unreadable evidence is `UNKNOWN`, and never passes a control.
Set `OWN_WORKTREE_KIND_ARMS` to a space-separated list of arms to run only those.

## Evidence

`OWN_WORKTREE_KIND_EVIDENCE_DIR` holds the source revision, the worker image, each arm's observations, and, per arm, the daemon log, the stand-in's requests, the Git trace and the cluster state.
Without it, the script makes a directory and prints it at exit.
