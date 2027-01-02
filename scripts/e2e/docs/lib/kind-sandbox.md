# lib/kind-sandbox.sh

A throwaway kind cluster running Agent Sandbox's controller under gVisor, for a live proof of the Sandbox runtime on an amd64 Linux host.
`burstable-kind.sh`, `controller-exec-kind.sh`, `controller-sweep-kind.sh`, `share-volumes-kind.sh`, `shared-clone-kind.sh`, `shared-review-kind.sh`, `sandbox-patch-answers-kind.sh`, `gateway-class-kind.sh`, `cache-remake-kind.sh`, `issue-pod-start-kind.sh`, `role-profile-kind.sh`, `claude-plugin-layout-kind.sh`, `automatic-upgrade-kind.sh`, `first-message-pod-kind.sh`, `host-records-pod-kind.sh`, `hub-file-restart-kind.sh`, `issue-create-production-kind.sh` and `kind-case.sh` source it.

```sh
. "$root/scripts/e2e/lib/kind-sandbox.sh"     # sourced, never run
```

The caller defines `note` and `fail`, which exits, and calls `kind_sandbox_teardown` from its `EXIT` trap.
Each step of a caller's exit cleanup runs, also when an earlier step failed or passed its deadline:
the teardown, the removal of each of its containers with `kind_sandbox_remove_container`, the removal of an image it built, and the removal of its work directory.
A step that fails makes a run that had passed fail, and a run that had failed, or that a signal ended, keeps its status.
A caller that ends with [`lib/run-verdict.sh`](./run-verdict.md#librun-verdictsh)'s `run_verdict` then sets its check to the step, so the `FAIL` line names what remains:
`the teardown of kind cluster NAME`, `the removal of container NAME`, `the removal of image NAME`, `the removal of the work directory PATH`, or `issue-pod-start-kind.sh`'s `the removal of the arm's volumes in PATH`;
a run that had failed keeps its check and status, and the step's own line names what remains.
`first-message-pod-kind.sh`, `host-records-pod-kind.sh`, `issue-create-production-kind.sh` and `controller-exec-kind.sh` exit 1 instead when the run had passed.
A step reports a removal only after it has seen the thing gone.
What a cleanup reads after a failure for the evidence, such as pod lists and logs, is best effort:
a read that fails or passes its deadline is named on standard error or in its evidence file, and it changes no status.
`issue-pod-start-kind.sh` and `cache-remake-kind.sh` also delete each arm's cluster during the run, and a teardown that returns 1 there fails the arm's `<arm>-teardown` check.
So does an arm's volume directory that `issue-pod-start-kind.sh` could not remove there, and the exit cleanup then tries to remove it again.
Ordinary callers pass the status [`lib/run-verdict.sh`](./run-verdict.md#librun-verdictsh)'s `run_status` gives the run, so a run a signal ended keeps the cluster's evidence as a failed run does.
`claude-plugin-layout-kind.sh` saves failure metadata and logs itself and passes zero to teardown, to exclude credential-bearing specs from the shared failure dump.
`LEGION_E2E_KIND` names the kind binary when it is not on `PATH`.

A signal that comes outside any call of `kind_sandbox_deadline` ends the shell through its `EXIT` trap with no trap of the library's, and each call of that cleanup would then set the call's own trap for its length.
So every script that sources the library and sets no INT or TERM trap of its own sets an empty trap for both signals, so that bash ignores them, as its exit cleanup's second step, after it reads the status.
bash 5.2 can still end such a script before its `EXIT` trap's first line when a second TERM comes outside any call:
with no trap for TERM, the first TERM starts the `EXIT` trap, and bash ends at once on a TERM that comes before the cleanup sets that empty trap (`termsig_sighandler` in bash's `sig.c`).
Measured with bash 5.2.37 on the cleanup of each of the 15 proofs, a second TERM a tenth of a second after the cleanup began lost it in none of 150 runs, against 145 of 150 before this change.
Two TERMs sent back to back, as `timeout` sends them, lost it in 2 of 150 runs when the first came during a builtin, against 4 of 150 before, and in none of 150 during a call of the library.
A burst of 200 TERMs lost it in 6 of 75 runs during a builtin, against 13 of 75 before, and in none of 75 during a call.
For `hub-file-restart-kind.sh`, before is its cleanup without the empty trap on this library, whose own trap already ignores a second TERM that comes during a call:
a second TERM lost it in 5 of 5 runs during a builtin, and in none of 5 during a call.
Only a trap of the script's own closes that window, and [`lib/run-verdict.sh`](./run-verdict.md#librun-verdictsh) says why a proof sets none.

Each item below names a function, then what it does.

- `kind_sandbox_install_kind WORK`

  downloads kind v0.33.0 into `WORK` and verifies its SHA-256.
  It sets `kind_bin` and the digest-pinned `kind_node_image` that `kind_sandbox_create` uses.

- `kind_sandbox_create NAME WORK [VOLUMES] [AGENTS]`

  creates the cluster `NAME`, its kubeconfig a file of `WORK` (`kind_kubeconfig`) and its context `kind-NAME` (`kind_context`);
  creates the `legion` namespace and checks kind's `standard` storage class.
  `VOLUMES`, where given, is a host directory that holds the node's local-path volumes, the ones that class makes: a kind `extraMounts` entry puts it at `/var/local-path-provisioner`, where kind's provisioner writes each volume, so a proof whose volumes outgrow the disk of docker's own storage puts them on a disk with room (`issue-pod-start-kind.sh`).
  `kind delete cluster` leaves the volumes' files there, for the caller to remove; without `VOLUMES` its volumes are on the node's own disk.
  Before it creates the cluster, a `kind_busybox` container named `NAME-dev-probe` (`--cpus 0.1 --memory 64m --userns=host`) reads the Docker host's own `/dev`, bound read-only at `/hostdev`, and prints `present` or `absent` for `/dev/kmsg`;
  any other output, an empty one included, or a probe that does not run, fails the call before kind runs.
  `--userns=host` runs the probe in the host's user namespace, as kind runs its node on a Docker daemon that remaps user namespaces; on any other daemon it is the default.
  kind's node is privileged, so it gets the host's devices, and its kubelet does not start without `/dev/kmsg`, which kind v0.33.0 leaves to the host ([kind#662](https://github.com/kubernetes-sigs/kind/issues/662)).
  On every host where `/dev/kmsg` is absent, whatever the reason (the Docker daemon beside an engineering microVM pod has none), an `extraMounts` entry puts the host's `/dev/null` at the node's `/dev/kmsg`, and a note says so;
  the kubelet then starts, and kind's node reads no out-of-memory message from the kernel, so its kubelet reports no node OOM event; a container the kernel kills for memory still ends `OOMKilled`.
  Where the host has it, the node reads the host's own, and without `VOLUMES` and `AGENTS` the cluster is made with no configuration file.
  `AGENTS`, when it is not empty, gives the cluster a second node, `kind_agents_node`, which takes only pods that run under gVisor;
  a proof can then stop that node, and every other pod keeps running

- `kind_k ARGS…`

  `kubectl` against that kubeconfig and context alone, so the caller's kubeconfig and its current context are never read.
  It has no deadline of its own: callers use it for a `kubectl exec` or a wait that lasts as long as their proof needs

- `kind_sandbox_deadline LIMIT COMMAND…`

  runs `COMMAND` under `timeout -k 10 --verbose -- LIMIT`: past `LIMIT` seconds `timeout` sends TERM to `COMMAND`'s whole process group and, if `COMMAND` itself still runs 10 seconds later, KILL.
  The 10 seconds are the library's KILL grace; no caller sets another.
  The call then fails with the status `timeout` gives, 124 or 137, and prints `COMMAND… did not finish within LIMITs` on standard error.
  `timeout` runs in the background, in a process group of its own whose ID is its process ID, with the caller's standard input, and the shell waits for it with `wait`.
  `timeout` stops as soon as `COMMAND` itself ends, so a process that `COMMAND` started and that ignores TERM would outlive the deadline and could keep writing the call's output.
  On status 124 or 137 the call therefore sends KILL to that whole process group at once, and returns only when no process of the group still runs, so a capture reads no output that a process of the call still writes.
  That reconciliation can add up to 5 seconds, so such a call returns at most about 15 seconds after `LIMIT`.
  A group that still has a running process 5 seconds after KILL is named on standard error, and the call keeps its status.
  The call keeps `timeout`'s process ID, which is also its process group's ID, in one variable, `kind_sandbox_bounded`, from which `kind_sandbox_stop` takes both the process it sends TERM and the group it ends.
  bash sets `$!` in the step that starts `timeout`, before it can run a trap, and the call copies it to `kind_sandbox_bounded` in the next step.
  So that a trap between those steps finds the call, the call first notes in `kind_sandbox_launch` the `$!` it had before the start, and clears the note once it has copied the new one.
  bash runs a trap while `wait` waits, so an INT or TERM to the caller's process ID alone, or to its process group, runs the caller's trap at once, not at the deadline.
  A signal to the caller's process group does not reach `COMMAND`'s group, so the caller's cleanup stops the call with `kind_sandbox_stop`.
  Where the calling shell has no trap for INT or TERM, and in every subshell, the call sets one for its own length that first sets an empty trap for both signals, then stops `COMMAND` the same way and exits with status 130 or 143.
  That empty trap stays set when it exits the shell, so bash ignores a second INT or TERM during the caller's exit cleanup, rather than run a second `exit` that would end the cleanup, or end the shell with status 2 while the cleanup expands a `$(…)`, as bash 5.2 can for a signal it traps.
  The `--` ends `timeout`'s options, so `timeout` and the source scan of `lib/start-settings.test.ts` both read `LIMIT` as the duration and `COMMAND` as the program, though `LIMIT` is not literal text.
  A node or container that a killed `kind` or `docker` leaves is the caller's cleanup's to remove

- `kind_sandbox_capture [--stderr|--both] LIMIT COMMAND…`

  runs `kind_sandbox_deadline LIMIT COMMAND…` in the calling shell with its standard output in a file of `TMPDIR`, then sets `kind_sandbox_captured` to that output without its trailing newlines and returns the call's status.
  `--stderr` keeps the standard error alone and drops the standard output; `--both` keeps both.
  It sets that one variable, not one its caller names, so the source scan of `lib/start-settings.test.ts` still knows which names each call binds; the caller copies the output before its next capture.
  It is `kind_sandbox_captured=$(kind_sandbox_deadline LIMIT COMMAND…)` without the subshell: bash runs no trap while it reads a command substitution, so a signal to the script's process ID alone would wait for the call's deadline.
  No script runs a call of this library or of [`lib/kind-broker.sh`](./kind-broker.md#libkind-brokersh) under a deadline in a command substitution, a pipeline or a `( … )` subshell:
  each reads `kind_sandbox_captured`, `kind_sandbox_image` and `kind_broker_registration_count` in its own shell after the call.
  The one call that runs outside the script's shell is the token loop of `lib/kind-broker.sh`, a background shell of its own that waits for each of its calls the same way

- `kind_sandbox_stop`

  sends TERM to the `timeout` of the call that `kind_sandbox_deadline` waits for, if there is one, and waits for it to end.
  When the call has started `timeout` but not yet copied its process ID, `kind_sandbox_bounded` is empty and `$!` differs from the call's note in `kind_sandbox_launch`, so the stop takes `$!`;
  when the call has not started it yet, `$!` is the noted one, and there is nothing to stop.
  The two cases look alike only if the new `timeout` got the process ID of the shell's previous background command, which Linux hands out again only after it has gone round all its other free process IDs.
  `timeout` ends as soon as `COMMAND` itself ends, so the stop then sends KILL to the call's whole process group with `kind_sandbox_end_group`, which ends a child that ignores TERM.
  When `kind_sandbox_deadline` has already waited for `timeout`, the stop sends no TERM and ends the group alone.
  Ending the group can add up to 5 seconds to the stop, and a group that still runs then is named on standard error.
  It then removes the output file of a `kind_sandbox_capture` call that did not finish.
  It clears what it read only once it is done, so a second signal whose trap stops again repeats the stop.
  `kind_sandbox_teardown` calls it first, and `first-message-pod-kind.sh` and `host-records-pod-kind.sh` call it first in their exit cleanup, as `host-records-pod-kind.sh` does in the cleanup of its image preflight

- `kind_sandbox_end_group GROUP`

  sends KILL to process group `GROUP` while a process of it still runs, every tenth of a second, and returns when none runs.
  After 5 seconds it names the group on standard error and returns 1

- `kind_sandbox_group_runs GROUP`

  returns 0 if a process of group `GROUP` runs, read from each process's `/proc/PID/stat`; a zombie that waits for its parent does not count

- `kind_sandbox_wait PID`

  waits for `PID` and returns its status; a trap that returns does not end the wait

- `kind_k_within LIMIT ARGS…`

  `kind_k ARGS…` under `kind_sandbox_deadline LIMIT`

- `kind_k_capture [--stderr|--both] LIMIT ARGS…`

  `kind_k ARGS…` under `kind_sandbox_capture LIMIT`

- `kind_sandbox_install_agent_sandbox WORK`

  applies Agent Sandbox v1.0.3's release manifest, pinned by sha256, and waits for its controller's rollout

- `kind_sandbox_install_gvisor WORK`

  installs gVisor's dated release, pinned by sha512, into the node's containerd as the `runsc` handler with a `gvisor` RuntimeClass, and fails unless a `runtimeClassName: gvisor` pod's `dmesg` says `Starting gVisor`.
  The pod's whole log is read before it is matched: kubectl writes a log in several writes, so under the caller's `pipefail` a `grep -q` that exits at its first match lets kubectl die of `SIGPIPE` and fails the check on a log that holds the line

- `kind_sandbox_memory_volumes_as_gke`

  gives each later gVisor pod that has annotations gVisor's own mount annotations for its `emptyDir` volumes, as GKE's admission does, and fails unless such a pod's memory volume is a tmpfs inside it.
  Without them gVisor serves these volumes over its file server, which reports two links for every socket, and Claude Code then loads no mod, so no message reaches its model.

- `kind_sandbox_load_image IMAGE`

  pulls `IMAGE`, which must be named by digest, into the node's containerd, so a pod's start never waits on a registry

- `kind_sandbox_await_image NODE IMAGE`

  waits until the CRI of `NODE` resolves `IMAGE`, which the caller imported or tagged in the node's containerd: the CRI learns of it from containerd's events, a moment after `ctr` returns.
  It asks up to 30 times, with a second between two tries, and returns 1 when the last one fails

- `kind_sandbox_internal_kubeconfig FILE`

  writes the kubeconfig a container on the kind network reads, whose server is the node's address on that network

- `kind_sandbox_on_kind NAME WORK OPTION… -- COMMAND…`

  runs `COMMAND`, a static binary of `WORK`, in a busybox container named `<the cluster>-NAME` on the kind network beside the node, with `--cpus 2 --memory 2g`, `WORK` mounted at its own path, the caller's user and each `docker run` `OPTION`:
  the pods reach the kind network's containers, while a host firewall can drop what they send the host at the network's gateway.
  The command uses the digest-pinned BusyBox image `kind_busybox`; the caller's `EXIT` trap removes the container with `kind_sandbox_remove_container`.
  `shared-clone-kind.sh`, `shared-review-kind.sh`, `cache-remake-kind.sh` and `issue-pod-start-kind.sh` run their launch drivers in it

- `kind_sandbox_worker_image COMMIT`

  prints the worker image of `COMMIT` by digest and sets `kind_sandbox_image` to it.
  Every caller calls it in its own shell, with its standard output to `/dev/null`, and reads `kind_sandbox_image`, so its `curl` calls do not run in a command substitution.
  It looks up `test-<full commit SHA>` first, then the production tag `sha-<first 12 hex>`.
  The anonymous pull token reaches `curl` on standard input, not the command line.
  If neither tag resolves, or no pull token comes, the command returns 1 and prints nothing on standard output.
  `automatic-upgrade-kind.sh`, `role-profile-kind.sh`, `gateway-class-kind.sh`, `shared-clone-kind.sh`, `shared-review-kind.sh`, `cache-remake-kind.sh`, `issue-create-production-kind.sh` and `first-message-pod-kind.sh` ask it for `HEAD` where `LEGION_E2E_IMAGE` is unset, `host-records-pod-kind.sh` where neither `LEGION_E2E_IMAGE` nor `LEGION_E2E_LOCAL_IMAGE` is set, and `issue-pod-start-kind.sh` for each arm's commit.
  `claude-plugin-layout-kind.sh` asks it for `HEAD`, or for the ancestor that `CLAUDE_PLUGIN_LAYOUT_KIND_IMAGE_COMMIT` names when the checkout differs from that commit only in the driver package's Go tests and under `scripts/e2e` (see [its doc](../claude-plugin-layout-kind.md)).

- `kind_sandbox_remove_container NAME`

  removes the container `NAME` with `docker rm -f -v` by that exact name, and then lists all containers, stopped ones included, filtered on `^/NAME$`.
  It returns 0 only when that listing succeeds and shows no container.
  When the listing fails, or still shows the container, it returns 1 and prints, on standard error, the container, what `docker rm` said or its exit status, and the command that removes the container.
  A container that was never made is no failure: `docker rm` then fails, and the listing shows none.
  The exit cleanups of `first-message-pod-kind.sh`, `host-records-pod-kind.sh`, `issue-create-production-kind.sh` and each caller of `run_verdict` that starts containers call it for each container by name, and `host-records-pod-kind.sh` also for each container of its image preflight.

- `kind_sandbox_teardown STATUS EVIDENCE`

  first stops, with `kind_sandbox_stop`, a call that `kind_sandbox_deadline` still waits for.
  It does nothing more before `kind_sandbox_create` named a cluster.
  It removes the `/dev` probe's container `NAME-dev-probe` with `docker rm -f -v`, and a listing of all containers filtered on that exact name must then show none;
  if the listing fails or shows it, the teardown names the container and the command that removes it, and returns 1.
  When `STATUS` is not 0, it writes the cluster's pods, the `legion` namespace's Sandboxes, volume claims, events and container logs to `EVIDENCE/cluster-at-failure.txt`; then it deletes the cluster.
  It deletes nothing once kind lists the cluster as gone;
  a listing that fails says neither, so the teardown names the failed listing on standard error and deletes the cluster all the same.
  A delete that fails or passes its deadline names the cluster, what kind said last and the command that deletes the cluster, and the teardown then returns 1, even where kind no longer lists the cluster.
  A delete that exits 0 is not taken as proof that the cluster is gone:
  the teardown lists kind's clusters again, under a 60-second deadline, and returns 1, naming the cluster and the command that deletes it, when kind still lists the cluster or the listing fails or passes its deadline.
  kind's whole cluster list is read before the name is matched, for the reason the gvisor check's log is: kind writes a line per cluster, and a lookup that killed kind before its last line would leave the cluster running as one already gone

## Deadlines

Each Docker, kind, kubectl and curl command of the functions above runs under `kind_sandbox_deadline`, directly or through `kind_k_within`, `kind_sandbox_capture` or `kind_k_capture`, with these limits in seconds, and each has the 10-second KILL grace after its limit:

- `kind_sandbox_install_kind`: 600 for the download.

- `kind_sandbox_create`: 300 for the probe of the Docker host's `/dev`, 1200 for `kind create cluster`, whose own `--wait` is 180, 60 for `kind version`, and 120 for each `kubectl` call.

- `kind_sandbox_install_agent_sandbox`: 600 for the download, 120 for the apply, and 360 for the rollout, whose own `--timeout` is 300.

- `kind_sandbox_install_gvisor`: 600 for the download;
  300 for each `docker cp` and for the `docker exec` that restarts containerd;
  180 for the node's readiness wait and 240 for the check pod's, whose own timeouts are 120 and 180;
  60 for `runsc --version`, and 120 for each other `kubectl` call.

- `kind_sandbox_memory_volumes_as_gke`: 30 for each of up to 60 questions whether the policy is in force, 240 for the check pod's wait, whose own timeout is 180, and 120 for each other `kubectl` call.

- `kind_sandbox_load_image`: 1800 for `crictl pull`, and 120 for `crictl inspecti`.

- `kind_sandbox_await_image`: 10 for each `crictl inspecti`.

- `kind_sandbox_internal_kubeconfig`: 60.

- `kind_sandbox_worker_image`: 60 for each `curl`.

- `kind_sandbox_remove_container`: 60 for the `docker rm` and 60 for the listing.

- `kind_sandbox_teardown`: 60 for the probe container's `docker rm` and for its listing, 60 for `kind get clusters`, 120 for each `kubectl` read of the failure record, and 600 for `kind delete cluster`.

`kind_sandbox_on_kind`'s `docker run` has no deadline of this library's: it runs a caller's launch driver for as long as that caller's proof runs.
`kind_k` has none either.

Each caller's exit cleanup ignores INT and TERM, so a command of it that hung would keep it from the teardown, or from its end, for good.
So every Docker, kubectl and `sudo` command that an exit cleanup runs, before or after the teardown, runs under `kind_sandbox_deadline`, directly or through `kind_sandbox_capture`, `kind_k_within` or `kind_k_capture`:
60 seconds for each `docker rm`, `docker inspect`, `docker ps`, `docker image ls`, `docker logs` and `sudo`, 300 for a `kubectl` read of every pod's whole log, 180 for `share-volumes-kind.sh`'s `kubectl delete`, whose own `--timeout` is 120, 120 for `docker rmi` and each other `kubectl` call, and 600 for a container that gives the work directory or the arm's volumes back.
A command that passes its deadline is a failed step, and the cleanup goes on with the next one.
