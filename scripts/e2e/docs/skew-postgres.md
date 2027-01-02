# skew-postgres

`skew-postgres` starts, verifies and removes the PostgreSQL container of the daemon and Dispatch skew proof ([`daemon-dispatch-skew.sh`](daemon-dispatch-skew.md)), and records what it checked in the arm's evidence directory.
Its source is `packages/envoy/internal/skewpostgres`, and Bazel builds it as `//packages/envoy/internal/skewpostgres/cmd/skew-postgres`.
It starts the container with Testcontainers for Go, and checks every limit that Docker and the kernel inside the container report.
The test Docker of a `--grade-docker` Job cannot start a process in a running container: `docker exec` fails there with `error executing setns process`.
So `skew-postgres` starts no process in the container, uses no wait strategy of Testcontainers, and reads PostgreSQL only over Docker's bridge network, as the user `postgres` with the password of the env file.
It reads the container's kernel files with `pg_read_file` in the server process.
Messages go to standard error, each prefixed `skew-postgres: `, and so do the log lines of Testcontainers.

## Command line

```
skew-postgres start --image <ref to run> --pin <digest ref> --name <name> --prefix <prefix> \
  --env-file <absolute path>/postgres.env --evidence <dir> --private <dir> -- <postgres server arguments...>
skew-postgres remove --name <name> --evidence <dir> --private <dir>
```

`--image` is the reference Docker runs, the local tag of the image that the Bazel target declares; Testcontainers pulls only an image that is not present.
`--pin` is the digest reference of that image, `<repository>@sha256:<64 hexadecimal digits>`, which the evidence records.
`--evidence` is the arm's evidence directory and `--private` the arm's private directory.
A command line that is not one of these two forms exits 2 with the usage, before any Docker call.

Both commands work on the Docker that `DOCKER_HOST` names.
Each command makes one Testcontainers Docker provider and makes every Docker call, the container's create and start included, through that provider's one client.
The provider names `bridge` as its default network, as `testcontainers.GenericContainer` does, so the container is on Docker's bridge network and Testcontainers creates no network of its own.
Before either command creates or removes a container, it reads that client's Docker endpoint, within 10 s, and exits 2 with the reason when `DOCKER_HOST` is empty, when the endpoint is another Docker, or when no answer comes.
Testcontainers takes the `tc.host` of `~/.testcontainers.properties` before `DOCKER_HOST`, moves on to another Docker when one does not answer, and falls back to `DOCKER_HOST` when its picked Docker stops answering as it makes a client.
A check of a separate client could therefore pass while the create or removal used another Docker; the one client that the check reads is the client that every later call uses.

## Start

Before any Docker call, `start` exits 2 with the reason when:

- `TESTCONTAINERS_RYUK_DISABLED` is not `true`, since Testcontainers' reaper, Ryuk, is one more container, pulled from a registry the test Docker cannot reach, that publishes a host port Docker chooses;

- the env file is not an absolute path with the base name `postgres.env`, or is not a regular file, a symbolic link included;

- the env file's mode is not 0600, or it is not exactly one line `POSTGRES_PASSWORD=<32 lowercase hexadecimal digits>`, a file with a NUL byte anywhere included;

- a flag or a server argument holds that password;

- `--name` does not start with `<prefix>-`;

- a write of `env-file.txt` or of the private directory fails.

It records the env file's mode and form in `env-file.txt` as `env_file_mode=600` and `env_file_form=one line POSTGRES_PASSWORD=<32 hexadecimal digits>`, or `env_file_form=UNKNOWN (not one line POSTGRES_PASSWORD=<32 hexadecimal digits>)`.
It writes, each with mode 0600, the password to `password`, the env file's path to `env-file`, and then the container's name to `intended-container` in the private directory, all before Docker creates the container.

Next it checks which Docker Testcontainers would use, as [Command line](#command-line) says.
It then creates and starts the container through that provider (`CreateContainer`, then `Start`) within 120 s: the image `--image`, the name `--name`, the server arguments as its command, and the password as `POSTGRES_PASSWORD` in the create request's environment, never in an argument.
The host configuration sets the network mode `bridge`, 2 CPUs (`NanoCPUs` 2000000000), 2 GiB of memory, a 1 GiB `/dev/shm`, one tmpfs mount at `/var/lib/postgresql` and a private cgroup namespace.
`testbridge.NoPublish` wraps that host configuration, so Docker publishes no port of the container.
The values the request sets and the values the checks expect are separate in the code, so a change of one fails the checks.

Then, in this order, the start fails by name unless:

- Docker's record of the container (`docker inspect`) shows the image ID of `--image`, `NanoCpus` 2000000000, `Memory` 2147483648, `ShmSize` 1073741824, exactly one tmpfs mount at `/var/lib/postgresql`, `CgroupnsMode` `private`, `NetworkMode` `bridge`, no port binding, `PublishAllPorts` false and no published host port;

- the container has an address on Docker's bridge network, and `select 1` answers there within 300 s, each attempt at most 5 s;

- the kernel inside the container shows `/proc/self/cgroup` as the single line `0::/`, a `cpu.max` of two CPUs (two positive whole numbers without a leading zero, the quota twice the period), a `memory.max` of 2147483648 and a positive whole `memory.peak`;

- the server's `data_directory` is an absolute path that a tmpfs mounted at `/var/lib/postgresql` serves, and a tmpfs mounted at `/dev/shm` with `size=1048576k` serves `/dev/shm`;

- `show max_connections` is `1039`, and `select count(*) from pg_database` returns a positive count;

- the containers that carry this process's Testcontainers session label, `org.testcontainers.sessionId`, in any state, are exactly this container, so no reaper or helper container runs beside it;

- the containers whose name starts with `<prefix>-`, in any state, are exactly this container.

`MemorySwap` and `Tmpfs` are recorded without a check.
The mount that serves a path is found as the kernel finds it: from the root mount through each parent directory, by parent mount ID, so a mount on an ancestor directory or stacked on top hides the mounts below it.
The root mount is the one mount at `/` whose parent ID is its own ID or names no mount in the list.
No root mount, two of them, or two mounts that could serve one step fail the check.
When `select 1` does not answer in time, the container's log goes to standard error with each run of 32 hexadecimal digits replaced by `[redacted]`.
A value that cannot be read is `UNKNOWN (<reason>)`, and a database error in a reason has the password replaced by `[redacted]`.

The evidence files of the start:

- `postgres-limits.txt`, written on success and on failure, one `key=value` per line:
  `container=`, `id=`, `image_pin=`, `image_id=`, `NanoCpus=`, `Memory=`, `MemorySwap=`, `ShmSize=`, `CgroupnsMode=`, `Tmpfs=`, `Mounts=`, `NetworkMode=`, `PortBindings=`, `bridge_address=`, `kernel_reader=pg_read_file in the Postgres server process`, one `cgroup_view=` per line of `/proc/self/cgroup`, `cpu.max=`, `memory.max=`, `memory.peak=`, `data_directory=`, one `mountinfo=` per line of `/proc/self/mountinfo`, then for `data` and `shm` the `_mount_resolution=`, `_mount_chain=` and `_mount=` lines, then `max_connections=`, `real_query=` and `session_containers=`;
  a step the start did not reach is `UNKNOWN (not read: the start stopped before this step)`, and a failed start adds one line `verification failed: <reason>`, the reason it also prints;

- `cleanup-control.txt`, the one line `docker ps -a matches while Postgres is running: <names>`, `none` for no container, or `UNKNOWN (<reason>)` when the list fails.

On success, `start` writes the name to `container` in the private directory, prints `id=<64 hexadecimal digits>` and `address=<IP address>` on standard output, and exits 0.
On a failure after Docker may have created the container, it removes the container by name with its anonymous volumes within 60 s, says on standard error whether a container of that name is left, and exits 1; it writes no `container` file.
This removal and `remove` both act by name, since a start that dies while Docker creates the container leaves no ID to act on.
So after a name conflict they would remove another container of that name; the random part of a name is 64 bits in a local run of `daemon-dispatch-skew.sh` with its default prefix, and more in the live test.

## Remove

`remove` first checks which Docker Testcontainers would use, as [Command line](#command-line) says.
Then, when `container` in the private directory names the container, it takes the final evidence within a budget of 4.5 s:

- the bridge address, at most 1.5 s;

- `memory.peak`, at most 1.5 s;

- `memory.events`, at most 1 s;

- a `pg_stat_database` sample, with the time that is left.

The time limit of each read ends at least 200 ms before the budget does, and a read that would get less than 100 ms is not made and is `UNKNOWN (not read: no time left of the 4.5 s removal budget)`.
Without a private `password` of 32 hexadecimal digits, no read is made, and each is `UNKNOWN (not read: no database password in the private copy of the env file)`.
Without a bridge address, each read is UNKNOWN with the reason the lookup failed.
`postgres-final.txt` holds `memory.peak=`, `memory.events=` with its lines joined by `; `, `pg_stat_database=<n> rows in pg-stat-final.tsv` or the UNKNOWN reason, and `final_reads_ms=`, the time the reads took.
`pg-stat-final.tsv` holds a line `sample_utc<tab><time>`, the header `datname numbackends xact_commit tup_inserted tup_returned`, and one tab-separated row per database.
A write that fails is reported on standard error, and the removal goes on.
The removal waits at most 5 s for the final evidence.

Then `remove` removes the container by name, forced and with its anonymous volumes, within 60 s, whatever the reads did.
It exits 0 when the container is gone, and also when no container has the name (`skew-postgres: no container <name> to remove`), since a failed start already removed it.
A removal that fails or passes 60 s, or a container of the name that is still listed afterwards, exits 1 with the reason.
A container that `container` does not name is removed without final evidence.

## Tests

`//packages/envoy/internal/skewpostgres:skewpostgres_test` runs the program's logic against a stand-in Docker and a stand-in database, with no Docker and no network.
It checks:

- a valid start: its standard output, every evidence file and private file with its mode, the container's name written before Docker starts the container, the request's image, name, command, environment and host configuration, the order of the Docker calls and of the queries, and the env file's password as the only password the database driver gets;
  then the removal's final evidence, its sample and the removal itself;

- a valid start in a Docker that records `MemorySwap=-1`;

- the refusals before any Docker call: command lines that are not the two forms, the reaper not off, an env file that is relative, has another base name, is a symbolic link, a directory or missing, has mode 0644 or 0400, or is one of seven malformed forms (a second line, uppercase hexadecimal letters, 31 digits, another key first, no newline, a carriage return, a NUL byte), the password in `--image`, `--pin`, `--name`, `--prefix` or a server argument, a name without the prefix, and an evidence or private file it cannot write;

- a Docker start that fails, fails after it created the container, hangs, or returns an error that holds the password, each followed by the removal of whatever it left;

- each wrong value of Docker's record: `NanoCpus`, `Memory`, `ShmSize`, the image, no mount, a bind mount, a second mount, the cgroup namespace, the network mode, a port binding, `PublishAllPorts` and a published port;

- each Docker reading that fails: a short container ID, an inspection that fails, hangs or has no host configuration, no image ID, and an image inspection that fails or has no ID;

- a missing bridge address and an address that is no IP address;

- a server that answers after two refused attempts, and one that never answers, with its log redacted on standard error, whose probe hangs, or whose log cannot be read;

- wrong kernel values: one CPU, `max`, a leading zero in the quota or in the period, `010 4`, a `memory.max` of 4 GiB or `max`, a `memory.peak` of 0, a nested cgroup, a two-line `/proc/self/cgroup` with each line under its own key, a relative data directory, 100 connections, and a count query that fails or returns no row;

- each kernel value that cannot be read, with the password in the database driver's error redacted, and a read that hangs until its deadline;

- 22 `mountinfo` layouts, 6 accepted and 16 refused, with the mount chains of a grade pod's Postgres container and the result of the walk for each refused layout;

- a session list with the reaper's container beside this one, with none, or that fails, and a cleanup listing that finds nothing, finds another container too, or fails;

- a start that cannot write `postgres-limits.txt`, `cleanup-control.txt` or the private `container` file, and a failed start whose removal fails;

- the Docker check, for the start and for the removal: an empty `DOCKER_HOST`, Testcontainers on another Docker, and a lookup that fails or hangs, each refused with exit 2 before a container is created or removed;

- the Docker that the real Testcontainers client connects to, with two stand-in Docker APIs on local sockets and one child process for each case, since Testcontainers picks its Docker once in a process: `DOCKER_HOST` alone gives that Docker, a `tc.host` in `~/.testcontainers.properties` gives its own Docker before `DOCKER_HOST`, and a `DOCKER_HOST` that does not answer gives another Docker;

- the container create of the real Testcontainers provider, with a stand-in Docker API on a local socket in a child process: the start creates no network, and the create request names no network but the default bridge;

- removals: after a final read that fails, within 6 s when every final read hangs or the bridge address lookup hangs, with no time left of the budget, after a lost or malformed private password, when the final evidence cannot be written (directories in the way, no evidence directory, or a pipe that nobody reads), of a container the start did not verify, of a missing container, and removals that fail, hang, leave the container listed or cannot list it.

After every case it checks that no password is on standard output, on standard error, in any evidence file, in any query or in any Docker argument.

`//packages/envoy/internal/skewpostgres/skewpostgresdocker:skewpostgresdocker_test` runs the real start and removal against the test Docker, with the image `//bazel/images:ci_pgvector_textsearch` loaded by its target.
It fails by name when `DOCKER_HOST` is empty; `with-tools.sh` sets it to CI's test Docker.
It is a small test with a deadline of 60 s, tagged `exclusive` and `requires-docker`, and its two cases run one after the other:

- a correct start passes every check, the real query returns a count, the session list is exactly that container, Docker lists the container, and the removal records the final evidence and leaves no container of that name;

- the same start with `Memory` 4 GiB, set by an extra customizer that wraps the host configuration modifier so `testbridge.NoPublish` still holds, fails with the `Memory` reason and leaves no container of that name.

Each case checks that no password reaches its output or evidence, and writes its evidence to the test's undeclared outputs.
