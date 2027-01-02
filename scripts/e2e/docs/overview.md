# Overview

Each script here runs real binaries built from the checkout, or a worker image published for its commit or, where its guide allows, for an ancestor, against real dependencies on this box and fails loudly on the first step that does not hold.
Some are a stage's gate for the Go coordinator
— unit tests do not gate a stage, these do; others prove one capability end to end against the world it will run in.
A later stage's script lands beside these;
`lib/` holds what the stage scripts share:
standalone helpers they run, and the files they source, which `shellcheck` follows from this directory through `scripts/e2e/.shellcheckrc`:

- [`lib/rig.sh`](./lib/rig.md#librigsh)

- [`lib/rig-services.sh`](./lib/rig-services.md#librig-servicessh)

- [`lib/plan-answer.ts`](./lib/plan-answer.md#libplan-answerts)

- [`lib/dispatch-time.ts`](./lib/dispatch-time.md#libdispatch-timets)

- [`lib/process-tree.sh`](./lib/process-tree.md#libprocess-treesh)

- [`lib/workflow.sh`](./lib/workflow.md#libworkflowsh)

- [`lib/tmux-deployment.sh`](./lib/tmux-deployment.md#libtmux-deploymentsh)

- [`lib/tmux-proof.sh`](./lib/tmux-proof.md#libtmux-proofsh)

- [`lib/github-apps.sh`](./lib/github-apps.md#libgithub-appssh)

- [`lib/github-standin.ts`](./lib/github-standin.md#libgithub-standints)

- [`lib/claude-transcript.sh`](./lib/claude-transcript.md#libclaude-transcriptsh)

- [`lib/kind-sandbox.sh`](./lib/kind-sandbox.md#libkind-sandboxsh)

- [`lib/kind-microvm.sh`](./lib/kind-microvm.md#libkind-microvmsh)

- [`kind-case.sh`](./kind-case.md)

- [`lib/omp-home.sh`](./lib/omp-home.md#libomp-homesh)

This file uses semantic line breaks: one sentence per line, and a long sentence may break after a clause.
A blank line separates list items.
Add a new item next to the item it belongs with, never at the end of a list unless it belongs there, so two pull requests that add items or change different sentences do not conflict.

## The layout command

`bun scripts/semantic-line-breaks.ts scripts/e2e/README.md $(find scripts/e2e/docs -type f -name '*.md')` checks the layout of the guide and every page, including untracked ones, and `--write` fixes it.
`bun test scripts/semantic-line-breaks.guides.test.ts` runs the same layout check.

## Proof commands and Bazel tests

[Running end-to-end proofs](./running-proofs.md) has the build-cluster and local commands.
The entry scripts that [`lib/proofs.bzl`](../lib/proofs.bzl) lists also run as Bazel tests on declared inputs; see [its page](./lib/proofs.md#libproofsbzl).

## Running the proofs

Every `docker run` or `docker create` in these scripts or their Go drivers sets a CPU and a memory limit inline, and its container is removed when the run ends (an `EXIT` trap's `docker rm -f -v`, `--rm`, or a surviving reaper):
the proofs run on a shared devbox, where an unbounded container takes cores and memory from every other run there.
What an earlier run left stays for [`lib/leftovers.sh`](./lib/leftovers.md#libleftoverssh) to name to the operator.
Every scratch Postgres keeps its data directory on `tmpfs`, so no run leaves a volume behind, and tmpfs is charged to the container's memory.
Every scratch Postgres gets `--cpus 2 --memory 2g`.
A scratch PostgreSQL container using the default `dynamic_shared_memory_type=posix` also gets `--shm-size 1g` ([Containers a test starts](../../../docs/testing/containers-a-test-starts.md)).
Only `host-records-pod-kind.sh`'s PostgreSQL publishes a host port that Docker chooses, on loopback, because its stack takes only a loopback DSN ([its page](./host-records-pod-kind.md#selectors-and-pod-cases) says why).
NATS gets `--cpus 1` `--memory 512m`, except the sealed credential proof's NATS helpers, which get `--cpus 2` `--memory 512m`.
`single-node-acceptance.sh` runs `packages/envoy/deploy/compose/single-node.compose.yml` under a compose project of its own, with an override file the script writes that gives its NATS `cpus: 1` and `mem_limit: 512m` and its listener `cpus: 2` and `mem_limit: 1g`, and `docker compose down -v` removes the project's NATS volume when the run ends.
`one-machine-setup.sh` runs the same Compose file under the setup's own project name, with `packages/envoy/internal/singlenodetest/testdata/limits.compose.yml` over it, which limits each of its containers ([its page](./one-machine-setup.md)).
`dispatch-compose-credential.sh` and `//scripts:dispatch_compose_credential_live_test` apply a proof-only Compose override from `lib/dispatch-compose-credential.sh` that gives the proof `dispatch` service `cpus: 2` and `mem_limit: 2g` without adding production defaults to `dispatch.compose.yml`; the sealed live proof also bounds its helper containers, and its PostgreSQL is the server its Bazel target declares, not a container.
`broker-boot-recovery.sh`'s nginx sidecars get `--memory 256m` in every arm.
The original candidate positive and an already-fixed actual merge base get `--cpus 0.2` with one worker.
A genuinely pre-fix actual merge base gets `--cpus 0.1` with `worker_processes auto`.
The matched current-source paced and unpaced causal arms both get `--cpus 0.1` with one worker.
Each sidecar's network-namespace sampler has its own cgroup, `--cpus 0.1 --memory 64m`, and runs only `sh` and `cat`.
The proof's Docker owner/reaper serializes creates and starts, and removes objects by recorded ID, or by the exact random name for an unknown create; its EXIT trap removes no Docker objects.
A kind proof's test driver containers on the kind network get `--cpus 2 --memory 2g`:
each runs one static binary from the work directory, a Go test driver that runs the daemon against the cluster or, in `share-volumes-kind.sh`'s probe, `legion probe-boot`.
PostgreSQL and NATS containers that the kind proof scripts start with `docker run` use the service limits above.
Kind's node container, which `kind create cluster` starts ([`lib/kind-sandbox.sh`](./lib/kind-sandbox.md#libkind-sandboxsh)), has no limit, because the kubelet inside it reads the host's capacity, not a cgroup cap.
The exceptions to the 2g rule are the driver containers of `first-message-pod-kind.sh`, `issue-create-production-kind.sh`, `project-release-kind.sh`, `claude-plugin-layout-kind.sh`, `automatic-upgrade-kind.sh` and `role-profile-kind.sh`.
The first three driver containers get `--cpus 4 --memory 12g`: each runs [`lib/live-rig.sh`](./lib/live-rig.md#liblive-rigsh), which builds the listener and the daemon's driver inside it, and the driver runs the daemon, scratch Dispatch, NATS and the listener beside it.
A cold build of that driver, `go -C packages/daemon test -c -tags e2e ./internal/daemon` with the default compiler flags, peaks at about 8.2 GiB of anonymous memory, so the limit is 12g.
The other driver containers build nothing: they run binaries their scripts build on the host before the containers start.
`claude-plugin-layout-kind.sh`'s driver container gets `--cpus 4 --memory 6g`: its driver boots the daemon twice and runs NATS and the listener beside it.
The driver containers of `automatic-upgrade-kind.sh` and `role-profile-kind.sh` get `--cpus 4 --memory 6g` too.
`first-message-pod-kind.sh`'s cleanup container, which gives the run's files back to the caller with `chown` before the script removes them, gets `--cpus 1 --memory 512m`.
`host-records-pod-kind.sh`'s short reads of the candidate worker image, its `legion version`, Oh My Pi's version and the files that name its plugins' build commits and Claude Code pin, get `--cpus 1 --memory 512m` too.
`burstable-kind.sh`'s two issue pods each request 8 Gi of memory, with limits of 32 Gi and 8 Gi.
The scheduler places a pod only where its memory request fits in the node's remaining allocatable memory, which the kubelet derives from the node's capacity.
A memory cap on the kind node container can make the kernel kill pod processes before those pods reach their own memory limits.

No start in these scripts gives a service a secret in its command line, which every user of the machine reads for as long as the process runs (`ps` prints it).
A database password, a bearer token, a signing key or a model key reaches a service through its environment ([`lib/rig.sh`](./lib/rig.md#librigsh)'s `start_with_settings`, and the `--setting` list of `start_held` and `start_kept`), and a `docker run` takes a generated password through an `--env-file` written under `umask 077`.

Every `legion.yaml` a proof writes for a Go daemon sets `worker_wakes_per_minute: 0`, which turns the daemon's wake pacing off.
A proof starts roles and waits on bounded times, without requiring any wake to wait for a pacing turn.
The three kind proofs write no such file: the Go live tests they drive write theirs, and each launches through the Sandbox runtime itself, where no wake is paced.

Every stage proof marks each process it starts with `LEGION_E2E_RUN=$work` once its transcript runs, and its teardown and its checks that no process remains take only the processes that carry the mark ([`lib/process-tree.sh`](./lib/process-tree.md#libprocess-treesh)'s `marked_processes`):
a person's shell or `tail -f` working under the run's directory is never signalled or waited on.
A host that runs them needs GNU findutils 4.9 or later (`find -files0-from`, which Ubuntu 24.04 ships and 22.04's 4.8 does not): with an older `find` the port-holder read (`listening_holders`) and the leftovers check (`refuse_leftovers`) exit 2 at every call.

Each item in [the script documents](./) names a script, then what it proves.
