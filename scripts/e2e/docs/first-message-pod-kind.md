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

Run from an amd64 Linux checkout with Docker, kubectl, curl, jq, zstd, tar with zstd support, Git, bun, openssl and the head worker image available by digest:

```sh
LEGION_E2E_IMAGE='<head image>@sha256:<digest>' \
  bash scripts/e2e/first-message-pod-kind.sh
```

Without `LEGION_E2E_IMAGE`, the script names the head worker image of the checkout's commit.
The proof itself runs in a container of that image on the kind network, beside the run's PostgreSQL.
The daemon is on `dispatch_token_broker`: its `runtime.kubernetes.agent_secrets` is [`lib/kind-broker.sh`](./lib/kind-broker.md#libkind-brokersh)'s fake broker, which `bun` bundles and the cluster serves over https under a CA `openssl` makes.
No launch carries scratch Dispatch's bearer, and the script's last check fails a run in which the daemon registered no role's session at the broker.

The run creates its own kind cluster and PostgreSQL container and removes both at exit.
The PostgreSQL container gets `--cpus 2 --memory 2g --shm-size 1g` and keeps its data directory on `tmpfs`.
Its password is generated for the run and reaches PostgreSQL and the driver container through `--env-file` files written under `umask 077`.
The run removes PostgreSQL's file once the container has started, and the driver's file once the driver has exited, whatever its status.
The driver reaches PostgreSQL in that container's network namespace, so no port is published.
Set `FIRST_MESSAGE_POD_EVIDENCE_DIR` to choose the evidence directory.
Set `LEGION_E2E_RACE=1` to build the daemon test driver with the race detector; the listener runs separately without it.

## Exit and cleanup

The script installs its exit cleanup as soon as it has made the work directory.
INT and TERM end the run with status 130 and 143 through that cleanup, and a second INT or TERM during the cleanup does not stop it.
The cleanup first removes both credential files, before any step that can fail.
After a failure it saves the pods' logs, and it always saves the fake broker's log.
It deletes the kind cluster and checks with `kind get clusters` that the cluster is gone.
It removes a driver container that is still there and the PostgreSQL container with `docker rm -f -v`, each by its exact name.
A listing of all containers filtered on that exact name must then show none.
If the listing fails or still shows the container, the run fails and names the container.
The run also fails, and names the cluster, if `kind get clusters` fails or still lists it.
Last, a container gives the work directory's files back to the caller with `chown`, and the script removes the directory.
If that container fails, the script removes it by name, and the run fails and names the directory.

## Deadlines

Each Docker, kind and kubectl command of the script, except the driver, runs under `timeout -k 10 --verbose` with its own deadline.
A command past its deadline fails with a message that names the command and the deadline:

- 600 seconds to start PostgreSQL, for `kind_sandbox_teardown` and for the `chown` container.

- 300 seconds for the pods' logs after a failure.

- 120 seconds for each read of the fake broker's log: the count of registrations after the driver, and the copy at exit.

- 60 seconds for `psql`, `docker inspect`, `docker rm`, `docker ps` and `kind get clusters`.

- 10 seconds for each `pg_isready` probe, and never past the 90 seconds the run waits for PostgreSQL.

The driver has no deadline of its own.
It builds the daemon's test driver and runs it under `-test.timeout`, 90 minutes unless `LIVE_RIG_TEST_TIMEOUT` is set in the container.
The cluster setup in `lib/kind-sandbox.sh` and `lib/kind-broker.sh` has no deadline either.

## Unit test

`bash scripts/first-message-pod-kind.test.sh` runs the script against stand-in `docker`, `kind`, `kubectl` and `timeout` commands, with no Docker.
It keeps the real teardown and log helpers of `lib/kind-sandbox.sh` and `lib/kind-broker.sh`.
Bazel runs it as `//scripts:first_message_pod_kind_test`.
The stand-in `timeout` records the deadline of each call and waits at most a few seconds.
The test checks that:

- a passing run gives every Docker command but the driver a deadline, writes both env files with mode 600, proves both containers gone by an exact-name listing, and deletes the cluster and the work directory;

- an evidence directory that cannot be made, a failed driver and an INT during the driver each leave no work directory, container or cluster;

- a work directory that cannot be removed holds no credential file;

- a `docker rm` that fails or leaves the container, and a container listing that fails, fail the run and name the container;

- a hung PostgreSQL start, readiness probe, ownership repair or kubectl call ends at its deadline, and a cluster that the teardown could not delete fails the run by name.
