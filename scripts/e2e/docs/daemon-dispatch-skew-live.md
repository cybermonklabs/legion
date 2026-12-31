# daemon-dispatch-skew-live.sh

The launcher of `//scripts:daemon_dispatch_skew_live_test`, a manual Bazel test for an isolated `--grade-docker` Job.
It runs [`daemon-dispatch-skew.sh`](daemon-dispatch-skew.md) twice against a scratch PostgreSQL in the Job's test Docker:
the pass arm runs one named database test, which must pass, and the failure arm runs a selector that matches no test, which the script must reject.
[The skew script's page](daemon-dispatch-skew.md#the-manual-bazel-test) gives the commands that make the test's two inputs and the flags of its Job.

## Before the test starts

The target takes the two packs from `@daemon_dispatch_skew_packs`, which the repository rule `skew_packs` (`bazel/skew_packs.bzl`) makes:
it links `daemon-pack` and `dispatch-pack` from the absolute directory that `RT_INPUTS` names, and its file `missing` names each pack that is not there.
When a pack is missing, the target is a small test that runs the launcher alone, and the launcher fails with `missing inputs:` and the names from `@daemon_dispatch_skew_packs//:missing`.
The launcher then refuses a run outside an isolated test Docker:
`LEGION_TEST_DOCKER_HOST` must name a socket `unix://<path>/legion-test-docker/docker.sock`, and `LEGION_TEST_NET_CGROUP` must be `/init/legion-test-net/tests`.
It sets `umask 077`.

The launcher reads the memory of the Job container's cgroup root, `/sys/fs/cgroup`.
That cgroup holds both the test's cgroup, `LEGION_TEST_NET_CGROUP`, and the test Docker's cgroup beside it, `/init/legion-test-net/dockerd`, so the guard below sees the tests and the Docker containers together, not the test container alone.
The root's `memory.max` must be 32 GiB, 34359738368 bytes;
another value, or a reading the launcher cannot take, stops the run before any arm starts.
`cgroups-start.txt` records `memory.max`, `cpu.max` and `memory.peak` of the root and of both cgroups below it, and the root's `memory.current` and the `anon`, `file` and `inactive_file` of its `memory.stat`.

## The memory guard

A guard process reads the cgroup root every second.
It takes the working set as `memory.current` less the `inactive_file` of `memory.stat`.
A working set above 30 GiB, or a reading it cannot take, stops the run;
a working set of exactly 30 GiB does not.
The guard writes the reason and its readings to `memory-guard.txt` and sends SIGTERM to the launcher.
If it cannot write that file, it prints the reason on standard error and still sends SIGTERM.
On SIGTERM, SIGINT or SIGHUP the launcher writes `interrupted.txt` and sends SIGTERM to the test's process group.
It sends SIGKILL if a process of the group still runs when Bash's `SECONDS` has grown by 20, which is 19 to 20 s later.
A `memory-guard.txt` that the guard wrote fails the run at exit, and the launcher prints it.

## The two arms

The test runs in its own session, which `setsid` starts, under `bazel/tools/with-tools.sh`, which puts the target's declared tools first on `PATH` and runs the launcher again with `--with-tools`.
That run checks that it leads its process group and that `/proc/self/cgroup` places it in `LEGION_TEST_NET_CGROUP`.
It writes the version and path of `python3`, which the skew script needs, to `python.txt`, and the Docker server's version to `docker-version.txt`.
It makes a scratch repository and imports the two packs into it with [`import-daemon-dispatch-skew-pack.sh`](import-daemon-dispatch-skew-pack.md):
the daemon commit `a8d1243215896292303a83ca01ebe3213e20485f` with the root tree `e1bb7969bac5f60267fcc32de148782c909a5b50`, and the Dispatch commit `05cdb479489f0cb6fca2362c549173e3d85161d2` with the root tree `96936e289b64c565941acc076dff9ca18bae9ab4`.
`sources.txt` holds what the import prints.
It copies `daemon-dispatch-skew.sh` into that repository, so the script takes the scratch repository as its root.

Each arm runs the script with those two commits, `--count 1` and an `--out` directory of its own.
[`daemon-dispatch-skew-docker.sh`](daemon-dispatch-skew-docker.md) is first on `PATH` as `docker`, and `TMPDIR` is in the arm's private directory.
The launcher sets `DAEMON_DISPATCH_SKEW_PG_PREFIX` to `skew-live-<random>-<arm>`, where `<random>` is the 8 random characters of the launcher's scratch directory, so the arm's container is named `skew-live-<random>-<arm>-<8 hexadecimal digits>`.

The pass arm runs `--run '^TestTheDaemonReadsNoVersionThatStoresNoMarkdownAsEmptyAgainstScratchDispatch$'`.
Once the wrapper has verified the arm's container, the launcher samples `pg_stat_database` through the wrapper's `--sample`, with a pause of 0.2 s between samples, appends each sample to `pg-stat-samples.tsv` and keeps the latest in `pg-stat-last.tsv`.
The failure arm runs `--run '^$'`, which matches no test.

After each arm, the launcher keeps two files from the script's output:
`go-failures.txt` holds the output blocks of failed tests and the `RESULT` lines from the script's log, at most the last 400 lines, and `go-test-stderr.txt` holds go test's standard error without its `go: downloading` lines, at most the last 200 lines.
It cuts each line to 1000 bytes and replaces each run of 32 hexadecimal digits, and the password of each `postgres://` or `postgresql://` URL, with `[redacted]`;
a 40-digit commit ID there keeps only its last 8 digits.

It then checks that the arm left nothing behind, and writes what it found to `cleanup.txt`:

- no container that the wrapper's `--list` finds by the arm's name prefix, stopped ones included;

- no registered worktree of the scratch repository beside its own;

- no work directory `daemon-dispatch-skew.*` of the script in the arm's `TMPDIR`, and no `postgres.env` below that directory;

- no file at the path of the env file that the script handed Docker, which the wrapper recorded.

A Docker listing that fails is UNKNOWN, and so is an arm in which the script never handed Docker an env file;
either fails the arm.
The launcher prints the arm's evidence files and the script's summary lines to the test log.

Each arm fails when a signal interrupted it, when its cleanup check failed, when the pass arm's sampler failed or when the wrapper never verified a running Postgres container.
The pass arm also requires:

- exit status 0;

- a `pg_stat_database` sample in `pg-stat-last.tsv`: the final one, which the wrapper takes before it removes the container, or else the last periodic one;

- periodic samples in `pg-stat-samples.tsv`;

- a periodic sample in which a database whose name starts with `dispatch_scratch_test_` has inserted rows (`tup_inserted` above 0), which `pg-stat-work.txt` records;

- exactly one passing terminal event of the named test in the script's `go-test.json`, which [`daemon-dispatch-skew-event.jq`](daemon-dispatch-skew-event.md) selects into `named-go-test.json`.

The failure arm requires exit status 1 and the script's lines `go test exited 0`, `SUMMARY UNKNOWN: no test reported a result` and `SKEW FAIL`, and then writes `failure.txt`.
When a check of an arm fails, the launcher writes the last 80 lines of the script's log, redacted and cut as above, to `unexpected.log`, and the test stops.

## At exit

At exit, also after a failure or a signal, the launcher:

1. Stops the memory guard.

2. Lists every container whose name starts with the run's prefix `skew-live-<random>-`, stopped ones included, and removes each one whose name has the form of an arm's container by that exact name.
   `final-census.txt` records the list and each removal.
   A leftover container, or a listing that fails, fails the run.

3. Records the cgroup readings again in `cgroups-final.txt`.

4. Searches every evidence file for the password of each arm, which the wrapper kept in the arm's private directory with mode 0600.
   `password-scan.txt` records `password scan: <n> files, <m> matches` and names each file that holds a password.
   A match, an arm that kept no password or a file the search cannot read fails the run.

5. Removes its scratch directory, with the scratch repository, the arms' private directories and those copies of the passwords.

## Evidence

The test's undeclared outputs directory, which Bazel archives, holds these files at its top level:

- `cgroups-start.txt` and `cgroups-final.txt`, the cgroup readings at the start and at exit;

- `python.txt` and `docker-version.txt`;

- `sources.txt`, the two imports;

- `memory-guard.txt`, when the guard stopped the run;

- `interrupted.txt`, when a signal stopped the run;

- `final-census.txt` and `password-scan.txt`.

Each of `pass/` and `failure/` holds:

- `exit.txt`, the script's exit status;

- `cleanup.txt`, the cleanup check;

- `env-file.txt`, `postgres-limits.txt`, `cleanup-control.txt` and `postgres-final.txt`, which the wrapper writes;

- `go-failures.txt`, and `go-test-stderr.txt` when the script wrote go test's standard error;

- `unexpected.log`, when a check of the arm failed.

`pass/` also holds `pg-stat-samples.tsv`, `pg-stat-last.tsv`, `pg-stat-final.tsv`, `pg-stat-work.txt` and `named-go-test.json`, and `failure/` holds `failure.txt`.
A run that stopped early lacks the files of the steps it did not reach.
