# host-records-pod-kind

Run this proof on native amd64 Linux with privileged Docker.
An ordinary build Job or a gVisor issue pod does not provide that Docker daemon.
The driver uses the existing kind, Agent Sandbox and gVisor helpers.
It creates its own cluster and PostgreSQL container, deletes only its own resources, and retains evidence outside the checkout.

Run the [local keeper startup check](host-records-relay.md#local-keeper-startup-check) before building the worker image.
The same command runs in an issue pod and in the scratch job.
It uses the real pinned host, the packed plugin and a scripted model without a cluster.
`--host claude` checks the production keeper and isolated SQL too.

## Candidate image

The worker image must contain the selected source commit and production packed plugins.
The script inspects the image once and takes its ID and its labels from that one inspection.
The OCI revision label must be the checkout's `HEAD`.
Every read then runs a container of that image ID, with `--cpus 1 --memory 512m`, and each answer must match exactly:

- `legion version` prints `legion <version> commit <HEAD>`, and at most a second line that names the plugin versions.

- For Claude Code, `/opt/legion/claude-code/package.json` pins the `@anthropic-ai/claude-code` that `.claude-code-pin` names, `/opt/legion/claude-code/package-lock.json` installs that version, and `/opt/legion/claude-envoy/dist/build-commit` is `HEAD`.

- For Oh My Pi, the image's `dev.legion.omp-version` label is the full build `.omp-pin` pins, such as `18.18.6-sami.20261229-194819`.
  `/opt/omp/bin/omp --version` prints `omp/` and that build's release, its version before any `-` suffix, since a fork build prints only `omp/18.18.6`.
  `/opt/legion/pi-envoy/dist/build-commit` is `HEAD`.

A selection of both hosts makes six reads; Claude alone makes four and Oh My Pi alone three.
The script refuses the run, before it creates a cluster, unless it made every read its selection needs and compared each one.
`images/preflight.txt` in the evidence directory names the image, its ID, the commit and the reads it compared.
After kind loads the image, the node must hold it.
Either the node's own image ID, or the digest of one of its registry or imported names, is that ID, or the node's image has the same layers, creation time and configuration as the image the preflight inspected.
With Docker's classic image store, the image ID is the config digest, which is the node's image ID.
With the containerd image store, it is the digest of the manifest or index: the published route's node names the digest it pulled, but `kind load docker-image` exports the image again under another digest, so the local route compares the image's content.

Each host agent checks its executable's version again inside the pod.
When Pi starts a rollback on the base image, its agent omits the candidate version comparison because that image carries its own pin.

For a published test image, use the immutable digest from the workflow summary.
Run `release.yaml` by hand from `main`, with `source_commit` set to the full commit, to build test images; the publisher on main publishes `test-<full commit SHA>` after that build succeeds.

```sh
LEGION_E2E_IMAGE='ghcr.io/cybermonklabs/legion-worker@sha256:<digest>' \
  bash scripts/e2e/host-records-pod-kind.sh \
  --host claude --case conformance \
  --evidence-dir /tmp/host-records/claude-pod-conformance
```

A read-only scratch workflow can build the normal worker image locally instead.
Set its OCI revision label and production `LEGION_REVISION` build argument to the candidate's full SHA, and its `dev.legion.omp-version` label to the version after the `@` of the candidate's `.omp-pin`, as `release.yaml` does.
The local tag must end in that SHA.
Supply the normal worker Dockerfile's other release build arguments and `worker-notice-sources` context from the selected source.
This script does not invent a second worker build.

```sh
LEGION_E2E_LOCAL_IMAGE="host-records-worker:$commit" \
  bash scripts/e2e/host-records-pod-kind.sh \
  --host pi --case conformance \
  --evidence-dir /tmp/host-records/pi-pod-conformance
```

Set exactly one image variable.
The local route loads the image into kind with `kind load docker-image`.
The published route pulls by digest, and kind's node pulls the same digest.
Both routes then check the node's image against the image ID and record the image/cluster preflight.
Neither route writes to a registry.

### Image preflight alone

`HOST_RECORDS_PREFLIGHT_ONLY=1` stops the script with exit 0 after the image reads and the `--base-image` check, before it creates a work directory, a cluster or a container other than the reads.
Run it once for each host, with either image variable:

```sh
for host in pi claude; do
  HOST_RECORDS_PREFLIGHT_ONLY=1 \
    LEGION_E2E_IMAGE='ghcr.io/cybermonklabs/legion-worker@sha256:<digest>' \
    bash scripts/e2e/host-records-pod-kind.sh \
    --host "$host" --case conformance \
    --evidence-dir "/tmp/host-records-preflight-$host"
done
```

Omit `--host` to read for both hosts in one run.
Each evidence directory then holds `images/inspect.json`, `images/image-id.txt`, `images/preflight.txt` and the output of each read.
`HOST_RECORDS_VALIDATE_ONLY=1` stops earlier, before any read.

## Prerequisites

Required executables are Docker, Go, Bun, npm, psql, jq, curl, Python 3, socat, setsid, sha256sum, sha512sum, tar, Git, kubectl, zstd and timeout.
Install the checked-out frozen Bun workspace before the run.
The helpers download pinned kind, Sandbox and gVisor releases.
Claude pods install the committed pinned Claude npm lockfile into a disposable directory; Pi pods run `/opt/omp/bin/omp` directly without Claude npm setup or `LEGION_CLAUDE_SESSION_ID`.

## Selectors and pod cases

Options are `--host pi|claude`, `--case conformance|handled|upgrade|lost-record|follows|stop|rollback|receipt-time|all`, optional `--schedule`, `--base-image` and `--evidence-dir`.
Omitting `--host` runs every applicable host for the selected case and schedule.
Codex has no pod placement and is refused with exit 2.
Unknown and inapplicable schedules are refused with exit 2 before cluster creation.
`HOST_RECORDS_VALIDATE_ONLY=1` checks CLI selection without requiring Docker or kind.
`--base-image` must be an immutable digest (`<ref>@sha256:<64-hex>`) and is required whenever `rollback`, `upgrade/cut-command` or `lost-record/unseen-post` is selected (including `--case upgrade`, `--case lost-record` and `--case all`).

The launcher is the production `legion launcher`, controlled through its real launcher protocol.
Resume reads the transcript or journal and HostRecords from the isolated PostgreSQL database alone.
The root PostgreSQL connection is loopback on the VM, because the [stack helper](lib/host-records-stack.md) refuses a `LEGION_TEST_PG_DSN` whose host is not loopback before it creates and drops databases.
So the PostgreSQL container alone publishes port 5432 on `127.0.0.1`, at a host port Docker chooses, and the run reads that port with `docker port`, an exception to the rule that a test never lets Docker choose a host port for a container it starts.
The container gets `--cpus 2 --memory 2g --shm-size 1g` and keeps its data directory on `tmpfs`.
Its password is generated for the run and reaches PostgreSQL through an `--env-file` written under `umask 077`, which the run removes once the container has started.
The exit removes the container with `docker rm -f -v` ([Exit, deadlines and cleanup](#exit-deadlines-and-cleanup)).
Pods reach the forwarded services through the host gateway in the PostgreSQL container's `NetworkSettings.Networks.kind.Gateway` endpoint field.
The driver's own servers and forwards listen on that address alone, because the scratch Dispatch takes the person's name from a header.
`HOST_RECORDS_ADVERTISE_HOST` gives the address to the driver, which refuses a pod run (exit 2) where it is missing, no IPv4 address or `0.0.0.0`.
The SQL session store uses that container's kind-network IP.
For `old-pod-saves`, the replacement reaches the store through a [route on the VM](lib/host-records-database-gate.md) that can hold it.
For scoped Pi schedules, the [host helper](lib/host-records-host.md) mounts each phase's `token.json` and `key.pem` read-only at `/credentials`.
It removes the temporary Kubernetes Secret manifest after creation.
The [access helper](lib/host-records-access.md) describes the credential rotation and listener-state checks.

### Claude Code pod schedules

- `conformance`: `store-unavailable`, `read-failure`, `effect-before-record`, `replacement-fence`, `queue-operation-only`.

- `handled`: `effect-before-record`, `record-before-answer`, `after-answer`, `before-effect`, `message-kinds`, `side-question`, `nats-restore`, `answer-behind-a-proxy`.
  The first four run for a session message and for a person's message, and resume on a new pod and disk.
  The [Claude handled helper](lib/host-records-claude-handled.md) describes the next three; in a pod `message-kinds` kills topic posts only.
  `side-question` and `answer-behind-a-proxy` need a session that offers side questions, which a Legion pane does once Claude Code has connected to the plugin's socket.
  The [answer schedules](lib/host-records-answers.md) describe `answer-behind-a-proxy`, whose [proxy](lib/host-records-dispatch-gate.md) runs on the VM.

- `upgrade`: `keeper-blank-line`, `cut-command`.
  The [cut command](lib/host-records-cut-command.md) starts on the base image, goes to the candidate, back while a command runs, and forward again.

- `lost-record`: `record-deleted`, `quoted-native-line`, `unseen-post`, `old-pod-saves`, `old-launcher-saves`.
  `unseen-post` starts on the base image, which leaves its record on the old disk, and goes on with the candidate on a new one.
  [`old-launcher-saves`](lib/host-records-old-launcher.md) lets the old pod write on after its replacement took the session, and needs no message records.
  `old-pod-saves` lets the old pod go on with a message while its replacement stands between its read of the conversation and its read of the records.
  The [session helper](lib/host-records-claude-sessions.md) describes both.

- `follows`: `restart-backlog`, `new-session`.
  In a pod `new-session` starts a second host, because a new session of a Legion agent is a new process.

- `rollback`: `new-old-new`.

- `receipt-time`: `requested-save`, `periodic-save-control` (needs `HOST_RECORDS_WORKLOAD_FILE` described in [host-records-relay](host-records-relay.md)).
  The control needs an image whose launcher leaves each requested save to its periodic tick.
  It replays only the quiet part of the window, must exceed the 2,000 ms limit, and fails on an ordinary image.

### Oh My Pi pod schedules

- `conformance`: `store-unavailable`, `read-failure`, `effect-before-record`.

- `handled`: `effect-before-record`, `record-before-answer`, `after-answer`, `before-effect`, `message-kinds`, `side-question`, `shell-command`, `answer-behind-a-proxy`.

- `follows`: `restart-backlog`, `new-session`, `session-switch`, `listener-only-topic`, `role-kept`, `role-moved`, `role-released`, `access-changed`, `access-changed-role-moved`.

- `stop`: `still-in-envoy`.

- `rollback`: `new-old-new`.

- `receipt-time`: `requested-save` (needs `HOST_RECORDS_WORKLOAD_FILE`).

Excluded for Oh My Pi in pods: `lost-record` (Pi records live in the conversation journal) and Claude-specific keeper schedules (`replacement-fence`, `queue-operation-only`, `periodic-save-control`).

## Exit, deadlines and cleanup

Each image read runs as the container `host-records-read-<pid>`.
If a read fails, the script removes that container by name before it refuses the run.
Before the first read, the script installs a preflight cleanup for INT and TERM.
It stops the read that runs then with `kind_sandbox_stop`, and removes its container with [`lib/kind-sandbox.sh`](./lib/kind-sandbox.md#libkind-sandboxsh)'s `kind_sandbox_remove_container`, which runs `docker rm -f -v` by its exact name and proves it gone with an exact-name listing, as the exit cleanup does for PostgreSQL.
It then ends the run with status 130 or 143, also when the container may remain, which it names with the command that removes it.
A second INT or TERM that comes before the preflight cleanup sets an empty trap for both signals runs that cleanup again, and that run stops the read, removes its container and ends the run.
After the preflight, the script makes its work directory and installs its exit cleanup in place of the preflight's.
INT and TERM end the run with status 130 and 143 through that cleanup, and a second INT or TERM during the cleanup does not stop it.
Each of those traps first sets an empty trap for both signals, so that bash ignores them, and only then exits, and the cleanup sets the empty trap again when it starts.
So a second signal that comes before or during the cleanup, as when `timeout` sends TERM to the script and then to its process group, runs no second `exit` that would end the cleanup at once.
bash 5.2 can end a shell with status 2 when a signal it traps comes while it expands a `$(…)` command substitution, and the cleanup has such substitutions, as in each call of `kind_sandbox_deadline`;
a signal that bash ignores cannot do that, so both cleanups ignore both signals rather than trap them with `:`.
That fault remains before a cleanup starts: a signal that comes while the script expands a `$(…)` can end it with no cleanup.
A command that a cleanup runs under `timeout` still stops on INT or TERM, since `timeout` sets its own handler for each, and the command starts with the default action for both.
An INT or TERM to the run's process ID alone, or to its process group, starts the cleanup at once, not at the deadline of the command that runs then.
The script and [`lib/kind-sandbox.sh`](./lib/kind-sandbox.md#libkind-sandboxsh) wait for each command under a deadline with `wait`, never in a command substitution, a pipeline or a subshell, where bash would hold the trap until the command ends.
The cleanup first stops that command with `kind_sandbox_stop`, which sends TERM to its `timeout` and then KILL to the command's whole process group, so a child that ignores TERM ends too.
`kind_sandbox_deadline` keeps `timeout`'s process ID, which is also its process group's ID, in one variable, `kind_sandbox_bounded`, from which `kind_sandbox_stop` takes both the process it sends TERM and the group it ends.
bash sets `$!` in the step that starts `timeout`, before it can run a trap, and the call copies it to `kind_sandbox_bounded` in the next step.
So that a trap between those steps finds the call, the call first notes in `kind_sandbox_launch` the `$!` it had before the start, and clears the note once it has copied the new one.
When the call has started `timeout` but not yet copied its process ID, `kind_sandbox_bounded` is empty and `$!` differs from the call's note in `kind_sandbox_launch`, so the stop takes `$!`;
when the call has not started it yet, `$!` is the noted one, and there is nothing to stop.
The two cases look alike only if the new `timeout` got the process ID of the shell's previous background command, which Linux hands out again only after it has gone round all its other free process IDs.
The cleanup first removes PostgreSQL's env file, before any step that can fail.
It saves the pods at exit, deletes the kind cluster and checks with `kind get clusters` that the cluster is gone.
A read of the pods that fails or passes its deadline writes its standard error to `pods-at-exit.error.txt`.
It saves the PostgreSQL container's log and removes the container with `kind_sandbox_remove_container`: `docker rm -f -v` by its exact name.
A listing of all containers filtered on that exact name must then show none.
If the listing fails or still shows the container, the run fails and names the container.
The run also fails, and names the cluster, if `kind get clusters` fails or still lists it.
Last, the cleanup removes the work directory, and the run fails if it cannot.
Each step runs, also when an earlier one failed or passed its deadline.
A step that fails makes a run that had passed exit 1, and a run that had failed, or that a signal ended, keeps its exit status.

Each Docker, kind and kubectl command of the script and of [`lib/kind-sandbox.sh`](./lib/kind-sandbox.md#libkind-sandboxsh) has a deadline, the cluster setup and its downloads included.
Each runs through that library's `kind_sandbox_deadline`, `timeout -k 10 --verbose --` in a process group of its own, or its `kind_k_within` for `kubectl`.
In `kind_sandbox_deadline LIMIT COMMAND…`, the `--` ends `timeout`'s options, so `timeout` and the source scan of `lib/start-settings.test.ts` both read `LIMIT` as the duration and `COMMAND` as the program, though `LIMIT` is not literal text.
A command past its deadline gets TERM and, 10 seconds later, KILL; once the command itself has ended, KILL goes at once to any process of its group that still runs.
It fails with a message that names the command and the deadline.
The script's own deadlines are:

- 1800 seconds for `docker pull` of a published image and for `kind load docker-image` of a local one.

- 600 seconds to start PostgreSQL.

- 120 seconds for each image read, the node's `crictl inspecti` and the pods at exit.

- 60 seconds for `docker image inspect`, `docker network inspect`, `docker inspect`, `docker port`, `docker logs`, `docker rm`, `docker ps` and `kind get clusters`.

- 10 seconds for each `pg_isready` probe, and never past the 90 seconds the run waits for PostgreSQL.

The cluster setup and the teardown have the deadlines of [`lib/kind-sandbox.sh`](./lib/kind-sandbox.md#deadlines), a deadline for each command.
A `docker logs` past its deadline leaves that message in `postgres.log` and does not fail the run.

The relay, `bun scripts/e2e/host-records-relay.ts`, has no deadline of the script's, since its length grows with the schedules a run selects.
[`lib/host-records-runtime.ts`](../lib/host-records-runtime.ts)'s `command` and `commandToFile` give each command they run a deadline, 900 seconds where the caller names none, and its `until` gives each wait one.

## Evidence

Keep the evidence directory private.
It contains source identity, OCI image metadata and ID, host pins, preflight, raw launcher frames, pod UIDs and image IDs, local and SQL transcript/journal/record copies, sanitized source boundaries, relay frames and replies, negative controls and per-schedule verdicts under `<evidence-dir>/<host>/<case>/<schedule>/`.
`report.json` reports failure or refusal without treating either as a pass.
Failure evidence includes remaining pod and cluster state.
`postgres.log` holds the output of the isolated PostgreSQL container.
If that container does not become ready within 90 seconds, the script also prints its state and the last 100 lines of its log.
If a host's first pod does not open its control endpoint within 120 seconds, no later schedule starts.
A launcher `lastExit` for that generation also fails the startup gate immediately.
The driver saves that agent's `pod-<generation>.log` before cleanup, along with launcher frames and pod state.
The failed verdict includes `startupFailure` and `startupLog`.
The root report names `startupGate` and the schedules in `notRun`.
Scenario failures after startup still aggregate.
No production database, pod or session is used.

## Unit test

`bash scripts/host-records-pod-kind.test.sh` runs the script against stand-in `docker`, `kind`, `kubectl`, `bun`, `git` and `timeout` commands, with no Docker.
It keeps the real teardown helper of `lib/kind-sandbox.sh`.
Each case is a part: `bash scripts/host-records-pod-kind.test.sh <part>` runs one, and `n/K` runs every Kth part from part n.
An `n/K` that is not two whole numbers with 1 <= n <= K exits 2, and so does a part name or an `n/K` that selects no part.
Bazel runs each part in its own target, `//scripts:host_records_pod_kind_test_part_1` to `_part_33`, so each target makes one run of the script and stays a small test on a loaded machine.
The stand-in `timeout` records the deadline of each call, the time it starts, whether it has `--foreground` and whether `--` ends its options, and waits at most a few seconds.
An interrupted call's deadline is the stand-in's 30 seconds.
A cleanup after a signal starts at once when the first command it runs under a deadline starts within 5 seconds of the signal, as the stand-in `timeout` records it.
Each case that checks this start also checks that the cleanup never stops:
no two of its commands under a deadline start 5 seconds or more apart, and the run ends within 5 seconds of the last one.
These bounds leave room for a loaded machine and still catch a delay of a few seconds before, between or after the cleanup's steps.
Each case that sends a signal also checks, by the process ID its stand-in records, that the call it stops still runs just before the signal and is stopped after it.
A process that has exited counts as ended, also before its parent waits for it.
No bound applies to the whole run, so a loaded machine slows a case without failing it:
a cleanup that waits for the call's deadline starts late, and the test kills a run still going 45 seconds after it begins to wait for the run's end, which then fails its status check.
The test checks that:

- the image preflight makes six reads for both hosts, three for Oh My Pi and four for Claude Code, each of the image ID with `--cpus 1 --memory 512m` and a 120-second deadline;

- the preflight refuses a copy of the script that omits one read and its comparison, an image whose OCI revision is another commit, a lockfile of another Claude Code version, a lockfile that is not JSON, and another Oh My Pi build of the same release;

- a hung read or pull ends at its deadline;

- a TERM to the script's process ID alone, or to its process group, during an image read exits 143, starts the cleanup at once, removes the reader container by its exact name and proves it gone by an exact-name listing, and leaves no captured output file;

- a burst of 200 TERMs to the script's process ID alone during an image read exits 143, starts the preflight cleanup at once, proves the reader container gone by an exact-name listing, and leaves no container or captured output file;

- a passing run gives every Docker, kind and kubectl command a deadline with `--` and without `--foreground`, leaves no captured output file, gives `kind load docker-image` 1800 seconds, writes the env file with mode 600, proves the PostgreSQL container gone by an exact-name listing, and deletes the cluster and the work directory;

- a `docker rm` that fails, leaves the container or ignores TERM, and a container listing that fails, fail the run and name the container;

- a hung `docker logs`, readiness probe, PostgreSQL start, `kind load docker-image` or kind delete ends at its deadline and is named;

- a kind delete that removes the cluster and then hangs past its deadline fails the run and names the cluster, the delete and its deadline, and PostgreSQL is still removed;
  kind no longer lists the cluster, so the deletion's own status is what fails the run;

- a kind delete that exits 0 and leaves the cluster, and a listing after the delete that fails or passes its 60-second deadline, fail the run and name the cluster, and PostgreSQL and the work directory are still removed;

- a TERM to the process group during the PostgreSQL start exits 143, starts the cleanup at once, not at the start's deadline, and leaves no container, cluster or work directory;

- a TERM to the script's process ID alone during the PostgreSQL start, or during the read of its port, whose output is captured, exits 143, starts the cleanup at once and leaves no container, cluster, captured output file or work directory;

- a burst of 200 TERMs to the script's process ID alone during the PostgreSQL start exits 143, runs the cleanup once, starts it at once, and leaves no container, cluster, captured output file or work directory;

- a TERM to the process group during the relay, and a second TERM during the cleanup's hung `docker logs`, leave no container, cluster or work directory;
  each TERM comes while the relay or that `docker logs` still runs.
