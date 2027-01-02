# first-message-pod-kind.sh

This proof starts a whole daemon, a listener built from the checkout, scratch Dispatch, NATS and PostgreSQL.
It checks that PostgreSQL's `max_connections` is 400.
It launches the issue's agents in a real Legion Sandbox pod on a private kind cluster.
The model, GitHub App leases and leak-check download are test stand-ins; none supplies the message or the session transcript.

Before either message, the proof checks the real pod's role-init processes, the daemon's claims and the implementer's phase task in PostgreSQL.
It then sends a retained Envoy message and a Dispatch comment and checks that neither starts a worker before Dispatch makes its task ready.
The Envoy publish is repeated with the same key.
It then makes the tester's and the reviewer's Dispatch tasks ready and waits until Dispatch confirms each launch.
Through the PostgreSQL session reader it waits for each kept text in the session of that confirmed launch, in any of its inputs.
Once each start and its replays have settled, it checks that the issue pod runs one process for each role.
It then reads both sessions again and requires each kept text there exactly once, counted over every occurrence in every input.

Run from an amd64 Linux checkout with Docker, Go, kubectl, curl, jq, zstd, tar with zstd support, Git, bun, openssl and the head worker image available by digest, after `bun install --frozen-lockfile` at the checkout's root.
The script refuses to start without `node_modules`, since the live rig packs the panes' plugins from the checkout only after the cluster is up and the image is loaded.
It also refuses a host `kubectl` that does not run in a container, such as a version manager's shim, since it mounts that file into its driver's container:

```sh
LEGION_E2E_IMAGE='<head image>@sha256:<digest>' \
  bash scripts/e2e/first-message-pod-kind.sh
```

Without `LEGION_E2E_IMAGE`, the script names the head worker image of the checkout's commit.
The proof itself runs in a container of that image on the kind network, beside the run's PostgreSQL.
The daemon is on `dispatch_token_broker`: its `runtime.kubernetes.agent_secrets` is [`lib/kind-broker.sh`](./lib/kind-broker.md#libkind-brokersh)'s fake broker, which the cluster serves over https under a CA `openssl` makes.
No launch carries scratch Dispatch's bearer, and the script's last check fails a run in which the daemon registered no role's session at the broker.
That check also fails the run when the broker's log cannot be read whole, as a read that fails or passes its deadline gives no count.

The run creates its own kind cluster and PostgreSQL container and removes both at exit.
The PostgreSQL container gets `--cpus 2 --memory 2g --shm-size 1g` and keeps its data directory on `tmpfs`.
Its password is generated for the run and reaches PostgreSQL and the driver container through `--env-file` files written under `umask 077`.
The run removes PostgreSQL's file once the container has started, and the driver's file once the driver has exited, whatever its status.
The driver reaches PostgreSQL in that container's network namespace, so no port is published.
Set `FIRST_MESSAGE_POD_EVIDENCE_DIR` to choose the evidence directory.
Set `LEGION_E2E_RACE=1` to build the daemon test driver with the race detector; the listener runs separately without it.

`.github/workflows/first-message-pod-kind.yaml` runs the script on a GitHub-hosted runner for a pull request that changes this script, the workflow or a first-message test of the daemon, and by hand through `workflow_dispatch`.
Without its `image` input it names the worker image of the head, or else the newest worker image among the head's 200 first-parent ancestors, and it uploads the evidence directory and the run's log.

## Exit and cleanup

The script installs its exit cleanup as soon as it has made the work directory.
INT and TERM end the run with status 130 and 143 through that cleanup, and a second INT or TERM during the cleanup does not stop it.
Each of those traps first sets an empty trap for both signals, so that bash ignores them, and only then exits, and the cleanup sets the empty trap again when it starts.
So a second signal that comes before or during the cleanup, as when `timeout` sends TERM to the script and then to its process group, runs no second `exit` that would end the cleanup at once.
bash 5.2 can end a shell with status 2 when a signal it traps comes while it expands a `$(…)` command substitution, and the cleanup has such substitutions, as in each call of `kind_sandbox_deadline`;
a signal that bash ignores cannot do that, so the cleanup ignores both signals rather than trap them with `:`.
That fault remains before the cleanup starts: a signal that comes while the script expands a `$(…)` can end it with no cleanup.
A command that the cleanup runs under `timeout` still stops on INT or TERM, since `timeout` sets its own handler for each, and the command starts with the default action for both.
An INT or TERM to the run's process ID alone, or to its process group, starts the cleanup at once, not at the deadline of the command that runs then.
The script and its libraries wait for each command under a deadline with `wait`, never in a command substitution, a pipeline or a subshell, where bash would hold the trap until the command ends.
The cleanup first stops that command with `kind_sandbox_stop`, which sends TERM to its `timeout` and then KILL to the command's whole process group, so a child that ignores TERM ends too.
The cleanup first removes both credential files, before any step that can fail.
After a failure it saves the pods' logs, and it always saves the fake broker's log.
It deletes the kind cluster and checks with `kind get clusters` that the cluster is gone.
It removes a driver container that is still there and the PostgreSQL container with [`lib/kind-sandbox.sh`](./lib/kind-sandbox.md#libkind-sandboxsh)'s `kind_sandbox_remove_container`, each by its exact name:
`docker rm -f -v`, and then a listing of all containers filtered on that exact name, which must show none.
If the listing fails or still shows the container, the run fails and names the container.
The library's teardown removes the `/dev` probe's container `first-message-pod-<pid>-dev-probe` the same way.
The run also fails, and names the cluster, if `kind get clusters` fails or still lists it.
Last, a container gives the work directory's files back to the caller with `chown`, and the script removes the directory.
That container has `--cpus 1 --memory 512m --network none` and the work directory as its one mount.
Before the `chown` it prints its own cgroup limits as a line `CLEANUP-CONTAINER-LIMITS cpu.max=<quota> <period> memory.max=<bytes>`, so each run records the limits the container had.
If that container fails, the script removes it by name, and the run fails and names the directory.
Each step runs, also when an earlier one failed or passed its deadline.
A step that fails makes a run that had passed exit 1, and a run that had failed, or that a signal ended, keeps its exit status.

## Deadlines

Every Docker, kind and kubectl command of the script and of the libraries it sources has a deadline, the driver and the cluster setup included, and so has every download and Bun command of the setup.
Each runs through [`lib/kind-sandbox.sh`](./lib/kind-sandbox.md#libkind-sandboxsh)'s `kind_sandbox_deadline`, `timeout -k 10 --verbose --` in a process group of its own, or its `kind_k_within` for `kubectl`;
the broker's `/healthz` checks are `curl --max-time 5` instead.
A command past its deadline gets TERM and, 10 seconds later, KILL; once the command itself has ended, KILL goes at once to any process of its group that still runs.
It fails with a message that names the command and the deadline, and the cleanup runs as after any other failure.
The script's own deadlines are:

- 7200 seconds for the driver container.
  That is the 90 minutes of its `-test.timeout`, `LIVE_RIG_TEST_TIMEOUT`'s default, which the script does not change, and 30 minutes for the container to start and build the daemon's test driver.
  The attached Docker CLI does not stop on TERM, so KILL ends it and the run fails with status 137;
  the cleanup then removes the driver container by name.

- 600 seconds to start PostgreSQL and for the `chown` container.

- 300 seconds for the pods' logs after a failure.

- 60 seconds for `psql`, `docker inspect`, `docker rm`, `docker ps` and `kind get clusters`.

- 10 seconds for each `pg_isready` probe, and never past the 90 seconds the run waits for PostgreSQL.

The cluster setup has the deadlines of [`lib/kind-sandbox.sh`](./lib/kind-sandbox.md#deadlines) and [`lib/kind-broker.sh`](./lib/kind-broker.md#deadlines).
Among them are 1200 seconds for `kind create cluster`, 1800 seconds for the worker image's pull into the node, 900 seconds for the `go build` of the fake broker, and 120 seconds for each read of the fake broker's log: the count of registrations after the driver, and the copy at exit.
The teardown has a deadline for each command, so a hung read of the cluster's failure record does not keep the cluster from its deletion.

## Unit test

`bash scripts/first-message-pod-kind.test.sh` runs the script against stand-in `docker`, `kind`, `kubectl` and `timeout` commands, with no Docker.
It keeps the real teardown and log helpers of `lib/kind-sandbox.sh` and `lib/kind-broker.sh`.
Each case is a part: `bash scripts/first-message-pod-kind.test.sh <part>` runs one, and `n/K` runs every Kth part from part n.
An `n/K` that is not two whole numbers with 1 <= n <= K exits 2, and so does a part name or an `n/K` that selects no part.
Bazel runs each part in its own target, `//scripts:first_message_pod_kind_test_part_1` to `_part_34`, so each target makes one run of the script and stays a small test on a loaded machine.
The stand-in `timeout` records the deadline of each call, the time it starts, whether it has `--foreground` and whether `--` ends its options, and waits at most a few seconds.
An interrupted call's deadline is the stand-in's 30 seconds.
A cleanup starts at once when the first command it runs under a deadline starts within 5 seconds of the stop, as the stand-in `timeout` records it.
The stop is the signal, the stand-in deadline of a hung `/dev` probe, or the TERM of an outer `timeout`.
Each case that checks this start also checks that the cleanup never stops:
no two of its commands under a deadline start 5 seconds or more apart, and the run ends within 5 seconds of the last one.
These bounds leave room for a loaded machine and still catch a delay of a few seconds before, between or after the cleanup's steps.
Each case that sends a signal also checks, by the process ID its stand-in records, that the call it stops still runs just before the signal and is stopped after it.
A process that has exited counts as ended, also before its parent waits for it.
Each hung `/dev` probe case checks that the probe started, and that the probe's child still runs at the probe's deadline:
the child's stand-in traps TERM and writes the time it takes the first TERM, which must be at or after the deadline, and a child that ended before the deadline writes nothing.
With that time, the stand-in writes the state of the probe's own process, the child's parent, which `timeout` runs, from `/proc/<pid>/status`:
`ended` when it has exited or is gone, `pending` when TERM is set in its `SigPnd` or `ShdPnd`, and `running` otherwise.
GNU `timeout` sends its TERM to the process it runs before it sends it to that process's group, so a child that takes the deadline's TERM finds its parent ended or with a TERM pending.
The case fails on `running`, since then the child's TERM came from some other sender, also one that sends it after the deadline's time.
No bound applies to the whole run, so a loaded machine slows a case without failing it:
a cleanup that waits for the call's deadline starts late, and the test kills a run still going 45 seconds after it begins to wait for the run's end, which then fails its status check.
The test checks that:

- a passing run gives every Docker, kind and kubectl command a deadline with `--` and without `--foreground`, the driver 7200 seconds, writes both env files with mode 600, proves both containers and the `/dev` probe's gone by an exact-name listing, gives the work directory back with one `chown` container that has 1 CPU, 512 MiB, no network, the work directory as its one mount and a deadline of 600 seconds, deletes the cluster and the work directory, and leaves no captured output file;

- an evidence directory that cannot be made and a failed driver each leave no work directory, container or cluster;

- an INT to the process group during the driver or during the PostgreSQL start exits 130, starts the cleanup at once, not at the command's deadline, and leaves no work directory, container or cluster;

- a TERM to the script's process ID alone during the driver exits 143, starts the cleanup at once, stops the driver's process and leaves no work directory, container or cluster;

- a burst of 200 TERMs to the script's process ID alone during the driver exits 143, runs the cleanup once, starts it at once, stops the driver's process and leaves no work directory, container or cluster;

- with the library's own `kind_sandbox_create`, an INT to the process ID alone or to the process group during the `/dev` probe, whose output is captured, exits 130, starts the cleanup at once and leaves no probe process, container, cluster, captured output file or work directory;

- a `/dev` probe whose own child keeps the output open past the deadline fails the run, starts the cleanup at once after that deadline, and the child, still running at the deadline, is stopped with it;

- a `/dev` probe whose own child ignores TERM fails the run and starts the cleanup at once after its deadline, and a TERM to the script's process ID alone during that probe exits 143 and starts the cleanup at once;
  in both, the call's whole process group is killed, that child included, the child still runs at the deadline or the TERM, and no container or captured output file is left;

- a read of the broker's log that fails after one registration line fails the run and names the unread log, and a read that succeeds counts that line;

- under `timeout 300 bash first-message-pod-kind.sh`, a hung driver ends with `timeout`'s status 124 after one cleanup, which starts at once after `timeout`'s TERM and leaves no container, cluster or work directory;
  the test sends `timeout` an ALRM half a second after the driver's stand-in records its process ID, or 20 seconds after the run starts if it has not by then;
  `timeout` takes that ALRM as its deadline, as it takes the ALRM of its own timer: it sends TERM to the script and then to the script's process group;
  the driver must still run just before that ALRM, and its process must be stopped after it;
  no bound applies to the whole run, since the test kills a run still going 45 seconds after the ALRM, and such a run fails the status check;
  under `timeout 60`, a failed driver keeps its status 3, and the cleanup runs once;

- a work directory that cannot be removed holds no credential file;

- a `docker rm` that fails or leaves the container, and a container listing that fails, fail the run and name the container;

- a hung driver, PostgreSQL start, readiness probe, ownership repair or kubectl call ends at its deadline and is named, and the cleanup removes the containers, the cluster and the work directory;

- with the library's own `kind_sandbox_create`, a hung probe of the Docker host's `/dev` or a hung `kind create cluster` ends at its deadline and is named, and the cleanup leaves no cluster, container or work directory, the probe's included;

- a hung `kind get clusters` in the teardown is named, and the cluster is deleted all the same;

- a `kind delete cluster` that removes the cluster and then fails, or then passes its deadline, fails the run and names the cluster and the failure, and the cleanup still removes PostgreSQL and the work directory;
  kind no longer lists the cluster in either, so the deletion's own status is what fails the run;

- a `kind delete cluster` that exits 0 and leaves the cluster, and a listing after the delete that fails or passes its 60-second deadline, fail the run and name the cluster, and the cleanup still removes PostgreSQL and the work directory.
