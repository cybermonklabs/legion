# daemon-dispatch-skew-docker.sh

The `docker` that [`daemon-dispatch-skew-live.sh`](daemon-dispatch-skew-live.md) puts first on `PATH` for each run of [`daemon-dispatch-skew.sh`](daemon-dispatch-skew.md).
It checks the script's PostgreSQL container before the script uses it, and records what it checked.
The test Docker of a `--grade-docker` Job cannot start a process in a running container: `docker exec` fails there with `error executing setns process`.
So the wrapper reads PostgreSQL only with `psql` over Docker's bridge network, as the user `postgres` with the password it kept, through `PGPASSWORD`.
It reads the container's kernel files with `pg_read_file` in the server process.
It runs the real `docker` program that `SKEW_DOCKER` names, writes its evidence to the arm's directory `SKEW_ARM_EVIDENCE` and keeps its private files in `SKEW_ARM_PRIVATE`.

## Modes

- `run` starts the script's Postgres ([below](#starting-the-scripts-postgres)).

- `exec <container> pg_isready ...` answers the script's readiness probe for the container that the wrapper verified:
  it runs `select 1` over the bridge network, and its exit status is the answer.
  Without a usable private copy of the password, it runs no `psql`, prints `skew Docker: no database password in the private copy of the env file; the readiness probe ran no psql` and exits 3, the status of a `pg_isready` that made no attempt.

- `rm` reads the final evidence of the verified container and then removes the container ([below](#removal)).

- `--sample <container>` prints one `pg_stat_database` sample: a line `sample_utc` with the time, the header `datname numbackends xact_commit tup_inserted tup_returned`, and one tab-separated row per database.
  A query that fails or returns no rows prints UNKNOWN with the reason and exits 1.

- `--list` prints the names of the arm's containers, stopped ones included, that `docker ps -a` finds by the name prefix `$DAEMON_DISPATCH_SKEW_PG_PREFIX-`.

Any other call, an `exec` of another command or container included, goes to Docker unchanged.

## Starting the script's Postgres

Before Docker starts anything, `run` refuses:

- a command line without the pinned image that `daemon-dispatch-skew.sh` names;

- a `--name` that does not start with the arm's prefix, `$DAEMON_DISPATCH_SKEW_PG_PREFIX-`;

- no env file, or one other than `$TMPDIR/daemon-dispatch-skew.<8 letters or digits>/postgres.env`, the script's;

- a second `--env-file`, and `-e`, `--env` or `--env-file=` in any form;

- an env file whose mode is not 0600, or that is not exactly one line `POSTGRES_PASSWORD=<32 lowercase hexadecimal digits>`, a file with a NUL byte anywhere included;

- an argument, to Docker or to the server, that holds that password.

The server's password is 32 hexadecimal digits that the script generates and writes to an env file under `umask 077`, which it gives Docker with `--env-file`.
So no command line holds the password, where another user of the machine could read it in `/proc`.
It records the env file's mode and form in `env-file.txt`, and the env file's path in the arm's private directory, where the launcher's cleanup check reads it.
It keeps a copy of the password in the arm's private directory, in a file of mode 0600.
Just before its `docker run`, it writes the container's name to `intended-container` in the arm's private directory, so the launcher's final census knows each container that a `docker run` may have created, even one whose create lands after the run stopped.
A name it cannot record fails the start before `docker run`.
It then starts the container from the image that `SKEW_PG_TAG` names, the local image that the Bazel target declares (`//bazel/images:ci_pgvector_textsearch`), with `--pull=never` and the script's other arguments.
That `docker run` has 120 s, and gets SIGKILL 5 s after its SIGTERM.
A `docker run` that fails or passes that bound fails the start by name, before any check, and the script's cleanup removes the container by its name.

## Checks of Docker's record

The wrapper reads with `docker inspect` what Docker records for the container, and writes it to `postgres-limits.txt`:
the container's name and ID, the pinned image and the image ID, `NanoCpus`, `Memory`, `MemorySwap`, `ShmSize`, `CgroupnsMode`, `Tmpfs` and `Mounts`.
The start fails by name unless:

- the container runs the image ID of `SKEW_PG_TAG`;

- `NanoCpus` is 2000000000, `Memory` is 2147483648 and `ShmSize` is 1073741824;

- `Mounts` is exactly one tmpfs at `/var/lib/postgresql`;

- `CgroupnsMode` is `private`, so `/sys/fs/cgroup` in the server is the container's own cgroup.

The wrapper records `MemorySwap` and does not check it.
The script sets no `--memory-swap`, so Docker records twice the memory limit, 4294967296, where its daemon supports swap limits, and -1 where it does not.
So, where its daemon supports swap limits, the server can use up to 2 GiB of swap on a host with swap.
A Docker inspection that fails, or a container ID that is not 64 hexadecimal digits, fails the start as UNKNOWN and names what the wrapper could not read.

## Checks of the kernel inside the container

The wrapper reads the container's address on Docker's bridge network, records it as `bridge_address=` in `postgres-limits.txt`, and waits up to 300 s for `select 1` to succeed there.
Each probe has at most 5 s and never more than the time left of the 300 s, less 200 ms for its SIGKILL, so no probe that starts near the end can answer after the deadline.
Only a server that does not answer yet is probed again.
When the private copy of the password is missing, or is not 32 hexadecimal digits, the wrapper runs no `psql` and stops waiting at once, since waiting cannot mend it.
An address that cannot be read is `bridge_address=UNKNOWN (<reason>)`.
Then it reads `/proc/self/cgroup`, `/sys/fs/cgroup/cpu.max`, `memory.max` and `memory.peak`, and `/proc/self/mountinfo` with `pg_read_file`, and the server's `data_directory`.
Each `psql` call has 5 s.
The standard error of `psql` goes to one file per wrapper process in the arm's private directory, which the process removes when it exits.
`postgres-limits.txt` records each value under its name.
Each line of a multi-line `/proc/self/cgroup` gets its own `cgroup_view=` prefix, and each line of `mountinfo` its own `mountinfo=` prefix, so the evidence keeps the whole `mountinfo`.
A value that the wrapper cannot read is UNKNOWN with the reason, such as a timeout or the first line of psql's error with any password replaced by `[redacted]`, and fails the start by its name.
When the bridge address cannot be read, the server does not answer within 300 s, or the private copy of the password cannot be used, every value is UNKNOWN with that reason, such as `UNKNOWN (not read: no database password in the private copy of the env file)`.
The start fails by name unless:

- `/proc/self/cgroup` is the single line `0::/`, the root of the server's private cgroup namespace;

- `cpu.max` is two CPUs: two positive whole numbers, the quota twice the period;

- `memory.max` is 2147483648, 2 GiB;

- `memory.peak` is a positive whole number;

- `data_directory` is an absolute path, and the mount that serves it is a tmpfs mounted at `/var/lib/postgresql`;

- the mount that serves `/dev/shm` is a tmpfs mounted there with `size=1048576k`, 1 GiB.

The wrapper finds the mount that serves each path as the kernel does: from the root mount through each parent directory, by parent mount ID, so a mount on an ancestor directory or stacked on top hides the mounts below it.
The root mount is the one mount at `/` whose parent ID is its own ID or names no mount in the list.
No root mount, two of them, or two mounts that could serve one step fail the check.
`postgres-limits.txt` records, for `data` and `shm`, the result of that walk, the chain of mount IDs and the line of the mount it found.

Last, the wrapper lists the arm's containers as `--list` does and records the result in `cleanup-control.txt`.
The start fails unless that list is exactly this container, so the launcher's cleanup check is known to find a live container.
Only then does the wrapper record the container as verified in the arm's private directory and print the container ID, as `docker run --detach` does.
The script gives its `docker run` 900 s, since this wrapper checks the started container's limits before it returns, which can take 300 s of readiness probes and more.
A failed write of `postgres-limits.txt` fails the start by that file name.
When the start fails after Docker started the container, the script's cleanup removes it, and that `rm` reads no final evidence, because the wrapper did not verify the container.

## Removal

For the verified container, `rm` first runs the wrapper again as `--final-evidence <container>`, a separate process with a budget of 4.5 s for its reads:

- the bridge address, at most 1.5 s;

- `memory.peak`, at most 1.5 s;

- `memory.events`, at most 1 s;

- in the pass arm, a `pg_stat_database` sample, with the time that is left.

The time limit of each read ends at least 200 ms before the budget does, and a read that would get less than 100 ms is not made and is UNKNOWN.
`postgres-final.txt` holds `memory.peak=`, `memory.events=` with its lines joined by `; `, `pg_stat_database=` and `final_reads_ms=`, the time the reads took.
`pg-stat-final.tsv` holds the sample, and `pg_stat_database=` gives its number of rows.
A read that times out or fails is UNKNOWN with the reason on its own line, and a read without a usable private copy of the password runs no `psql` and is `UNKNOWN (not read: <reason>)`;
without a bridge address, each read is UNKNOWN with the reason the address lookup failed.
In the failure arm, the line is `pg_stat_database=not read in this arm`.
A write that fails is reported on standard error.

`timeout` sends that process SIGTERM at 5 s and SIGKILL at 5.5 s.
Each `psql` and `docker inspect` of the wrapper gets SIGKILL 0.2 s after its own SIGTERM, so a read that ignores SIGTERM is killed too.
Then the wrapper runs the `docker rm` it was given, whatever the evidence reads did, with 60 s for it and SIGKILL 5 s after its SIGTERM.
The script's own deadline for that `docker rm`, 90 s, is longer than the 5.5 s of the evidence reads and the 65 s of the removal together.
`rm` of any other container goes to Docker at once.

## Unit test

`bash scripts/daemon-dispatch-skew-docker.test.sh` runs the wrapper against stand-in `docker` and `psql` commands, with no Docker.
Bazel runs it as `//scripts:daemon_dispatch_skew_docker_test`.
It checks:

- a valid start: the container ID it prints, the local image with `--pull=never` and no pinned digest, every argument of the script's `docker run` forwarded unchanged with the image as its pinned tag, the env file's record, the private copy of the password with mode 0600, the container's name recorded before `docker run`, `PGPASSWORD` as psql's only source of the password, no password in any Docker or `psql` argument, the recorded limits, bridge address, mount chains and `mountinfo`, and the 120 s bound of `docker run`;
  then a removal that reaches Docker under its 60 s bound after it records the final kernel readings and the final sample, and that leaves no `psql` error file;

- a `docker run` that fails, and one that hangs and ignores SIGTERM, which a stand-in `timeout` cuts to 1 s: both fail by name, the failed one after it recorded the container's name, and the hung one is not left running;

- a private copy of the password that is lost after the start wrote it and before the readiness probe: the start fails by the refusal within 8 s and runs no `psql`;

- a `docker rm` that hangs and ignores SIGTERM, cut to 1 s the same way, which fails after the final evidence is recorded and leaves no `docker rm` running;

- a valid start in a Docker that records `MemorySwap=-1`;

- the refusals before Docker starts anything:
  another image, a name without the arm's prefix, an env file in a deeper directory, an env file of mode 0644, seven malformed env files (a second line, uppercase hexadecimal letters, 31 digits, another key first, no newline, a carriage return, and a valid line followed by a NUL byte and another line), `-e`, `--env`, `--env=<value>`, `-e<value>`, a second `--env-file`, and the password in a Docker flag or in an argument of the server;
  a start that cannot write `env-file.txt` fails without a container too;

- the failures by name of a wrong `NanoCpus`, `Memory`, `ShmSize`, image, `Mounts` or `CgroupnsMode`, of each Docker inspection that fails, and of a short container ID;

- a container without a bridge address, which records the address and each kernel value as UNKNOWN with the reason;

- wrong kernel values: one CPU, `max`, a leading zero in the quota or in the period, `010 4`, which is two CPUs only when read as octal, a `memory.max` of 4 GiB, a `memory.peak` of 0, a nested cgroup, and a two-line `/proc/self/cgroup`, each line under its own key;

- each kernel value that cannot be read, a missing file or a `psql` error, with a password in psql's error redacted and no copy of it in the evidence or on standard error;
  and a read that hangs and ignores SIGTERM, which times out after 5 s and leaves no read running;

- 22 `mountinfo` layouts:
  6 that it accepts, such as the layout of a grade pod's Postgres container, a tmpfs stacked over an ext4 mount at the data directory's mount point and a tmpfs on an ext4 mount of `/var/lib`;
  and 16 that it refuses, such as an ext4 mount of `/var/lib` that hides the data tmpfs, a tmpfs mounted deeper at `/var/lib/postgresql/18`, no root mount, two root mounts even when the second holds every mount the paths need, a data mount whose parent is not in the list, two sibling mounts at one point, a mount at `/var/lib/postgres`, and a 512 MiB tmpfs at or stacked over `/dev/shm`;

- a start that cannot write `postgres-limits.txt`, and a cleanup listing that finds nothing or fails;

- removals that still reach Docker:
  in the failure arm, after a final read that fails, after final evidence that cannot be written, with no evidence directory and a full standard error, after a lost private password, and within 6 s when every final read hangs and ignores SIGTERM, when the bridge address lookup hangs, and when the write of `postgres-final.txt` blocks, with no hung read left running;
  and the removal of another container, which reads no final evidence;

- `--sample`, the readiness probe and `--list`;
  the readiness probe exits 2 for a server that does not answer, and exits 3 with the refusal, running no `psql`, without the private copy of the password.

It runs its cases in parallel, each in its own fixture directory, and a case that stops before its last check fails.
The test fails as UNKNOWN when it ran fewer than 90 cases or fewer than 313 checks passed.
The unit test does not wait out the 300 s readiness deadline.
