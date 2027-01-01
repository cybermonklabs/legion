# daemon-dispatch-skew-live.sh

The launcher of `//scripts/skew-live:daemon_dispatch_skew_live_test`, a large Bazel test tagged `requires-docker`, which runs in main's full run with the rest of `//...`.
It runs [`daemon-dispatch-skew.sh`](daemon-dispatch-skew.md) twice against a scratch PostgreSQL in the Job's test Docker:
the pass arm runs one named database test, which must pass, and the failure arm runs a selector that matches no test, which the script must reject.
[The skew script's page](daemon-dispatch-skew.md#the-bazel-test) lists the pages of the test's parts.

## Before the test starts

The target takes the two packs from the targets `daemon-pack` and `dispatch-pack` in `scripts/skew-live/BUILD.bazel`, which name each pinned commit and root tree.
Each is a `skew_pack` (`bazel/skew_build.bzl`), one build action of mnemonic `SkewPack` that runs [`fetch-daemon-dispatch-skew-pack.sh`](fetch-daemon-dispatch-skew-pack.md):
it fetches the commit by its ID from GitHub, checks that its root tree is the pinned tree, writes its objects as a pack, and downloads the Go modules that the commit's own module files pin.
A fetch or a download that fails makes the target fail to build, and the build log holds the script's message.
For each pack, before its own download, [`daemon-dispatch-skew-pack-module-files.sh`](daemon-dispatch-skew-pack-module-files.md) checks that the pack holds the pinned commit, with its root tree, every object of it and no other object, as the launcher's import does below.
It then writes the commit's `go.work`, its `go.work.sum`, and the `go.mod` and `go.sum` of each module that `go.work` uses.
`bazel/go/module-proxy.sh` downloads the modules those files name in its workspace mode, and go checks each download against the commit's `go.sum` and `go.work.sum` files.
A download that does not match fails the action with `<file>:<line>: go refused this pin of <module> <version>: its download does not match`.
So each module zip in a tree is one that the pack's commit pins.
The tree can also hold a `.mod` file that no sums file of the commit pins, which go checked against the public checksum database during the download;
a build that reads such a file adds its sum to `go.work.sum`, and [below](#the-two-arms) the skew script fails the run on that.
The target `<pack>-modules` holds the result as a `GOPROXY=file://` tree, and `<pack>-commit` holds the commit and root tree that the files came from.
The test reads these two trees, and not `@go_module_proxy`, which holds the modules of main's own module files:
a module update on main removes from that tree the versions that the pinned commits need.
The target takes the Go SDK alone, the tool `go_sdk`, and not the tool `go`, which would bring `@go_module_proxy` into the test's inputs.

The target also takes the two binaries from the targets `daemon-build` and `dispatch-build`, each a `skew_go_build` of one pack, one build action of mnemonic `SkewGoBuild` that runs [`daemon-dispatch-skew-build.sh`](daemon-dispatch-skew-build.md) offline from that pack's own `files.tar`:
the daemon's test binary, `go test -c -race ./internal/daemon`, and Dispatch, `go build -tags testhooks ./cmd/dispatch`.
Each writes a record that names its commit, its command and the binary's sha256.
These actions declare every input and read no network, so they may run on remote executors, and the remote cache keeps their outputs.
A build that fails, or that changed a sums file, makes the target fail to build, and the build log holds go's message or the script's.

The launcher refuses a run outside an isolated test Docker:
`LEGION_TEST_DOCKER_HOST` must name a socket `unix://<path>/legion-test-docker/docker.sock`, and `LEGION_TEST_NET_CGROUP` must be `/init/legion-test-net/tests`.
`//scripts:daemon_dispatch_skew_packs_test` runs the launcher with a Docker socket or a cgroup that is not the isolated one.
It checks that the launcher refuses each by name before it calls Docker or writes evidence.
It sets `umask 077`.
That test also builds a fixture pack from the module tree that the pack's own files name, and fails to build it from a tree that lacks the version its `go.sum` pins, as [the module files' page](daemon-dispatch-skew-pack-module-files.md) describes.
It also calls the functions of `daemon-dispatch-skew-live-go.sh` that the launcher calls [below](#the-two-arms), with fixture packs and trees.
It checks that `add_pack_proxy` and `export_go_env` set `GOPROXY` to the daemon tree and then the Dispatch tree, with the Go environment below, and that they refuse a tree whose commit file names the other pack, a tree with no zip, a tree path with a comma and a pack of another commit, each by name and with no `GOPROXY`.
It checks that `keep_go_output` writes go test's exit status from the script's `go-test.exit` to the arm's `go-test.exit`, or `UNKNOWN` when the script wrote none, a `go-failures.txt` that starts with the setup failure from go test's events, a `go-test-stderr.txt` with no `go: downloading` line and no password, and, for 20 failed builds, the record's first 400 lines and a line that counts the rest.
It checks that `wal_comparison` accepts a pass arm of at least 1 MiB of WAL and at least ten times the failure arm's, and refuses less, and a reading that is not a count.
It checks that `check_build_record` accepts a fixture binary beside its record and refuses a changed binary by its sha256 and a record of another commit, as [the build script's page](daemon-dispatch-skew-build.md) describes.

## The test log

Before it reads the cgroups, the launcher sends its standard output and standard error, and those of every process it starts, through a redactor:
an `awk` program that ignores SIGTERM, SIGINT and SIGHUP, so it keeps running while the launcher exits after a signal.
For each line, the redactor reads again the password that the wrapper kept for each arm, when there is one yet, and replaces each copy with `[redacted]`.
It also replaces each run of exactly 32 lowercase hexadecimal digits, the form of a generated password, so a password in a line written before the wrapper kept its copy is redacted too.
Longer runs, such as a 40-digit commit or a 64-digit image ID, stay as they are.
Bazel's `test.log` gets only what the redactor prints.
At exit, the launcher closes its side of the redactor and waits for it to finish, up to 5 s and no later than its close deadline [below](#at-exit).
A redactor that still runs then, or one that exits with a status other than 0, fails the run.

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
It sends SIGKILL if a process of the group still runs when Bash's `SECONDS` has grown by 10, which is 9 to 10 s later.
A `memory-guard.txt` that the guard wrote fails the run at exit, and the launcher prints it.

## The two arms

The test runs in its own session, which `setsid` starts, under `bazel/tools/with-tools.sh`, which puts the target's declared tools first on `PATH` and runs the launcher again with `--with-tools`.
That run checks that it leads its process group and that `/proc/self/cgroup` places it in `LEGION_TEST_NET_CGROUP`.
It writes the version and path of `python3`, which the skew script needs, to `python.txt`, and the Docker server's version to `docker-version.txt`.
`docker version` has 30 s, and a version it cannot read stops the run by name.
It makes a scratch repository and, with `add_pack_proxy` of `daemon-dispatch-skew-live-go.sh`, imports the two packs into it with [`import-daemon-dispatch-skew-pack.sh`](import-daemon-dispatch-skew-pack.md):
the daemon commit `a8d1243215896292303a83ca01ebe3213e20485f` with the root tree `e1bb7969bac5f60267fcc32de148782c909a5b50`, and the Dispatch commit `05cdb479489f0cb6fca2362c549173e3d85161d2` with the root tree `96936e289b64c565941acc076dff9ca18bae9ab4`.
`sources.txt` holds what the import prints.
For each pack, the launcher then reads `modules/<pack>/commit`, which must be the commit and root tree it imported, and counts the module zips in the pack's module tree, which must be more than 0.
A tree from another commit, a tree with no zip, or a tree path with a `,`, `|`, `#`, `?`, `%` or a space, which a `GOPROXY` file URL would split or decode, fails the run by name.
It appends `skew pack: <n> module zips for commit <commit>, …` to `sources.txt`.
With `check_build_record`, it then checks each binary's record before any arm:
the record's first line must name the binary's kind, its second must be the commit and root tree the launcher imported, its sixth must be `sums unchanged`, and its last must be a sha256 equal to the binary's.
The Dispatch record must also name the build tag `testhooks` and `vcs.revision=05cdb479489f0cb6fca2362c549173e3d85161d2`.
A record of another kind or commit, a record without those lines, or a binary whose sha256 is not its record's fails the run by name.
It appends each record to `sources.txt`.
With `export_go_env`, it then sets the whole Go environment, offline:
`GOPROXY` is the daemon pack's tree and then the Dispatch pack's, as `file://` URLs separated by a comma;
`GOFLAGS` is `-modcacherw -mod=readonly`;
`GOSUMDB=off`, `GOENV=off`, `GOTOOLCHAIN=local`, and empty `GOWORK`, `GONOSUMDB`, `GONOPROXY`, `GOPRIVATE` and `GOINSECURE`;
and `GOMODCACHE`, `GOCACHE` and `GOPATH` are directories of their own under `TEST_TMPDIR`.
It records the order of the trees and the value of `GOFLAGS` in `sources.txt`.
One `GOPROXY` serves both builds:
go test puts its own `GOROOT/bin` first on the tests' `PATH` and passes its environment on, so the Dispatch build that the daemon's tests run reads the daemon's `GOPROXY`.
go falls back to the second tree only where the first lacks a file, and it checks each module it reads against the `go.sum` and `go.work.sum` files of the build that reads it.
A module that none of those files pins is not refused in a workspace: go adds its sum to `go.work.sum`, even with `-mod=readonly`.
So [the skew script](daemon-dispatch-skew.md#output-and-exit-status) exits 3, naming each file, when go test changed or added a `.sum` file in either commit's worktree.
Neither arm accepts exit 3, so no run passes in which a build read a module that its own commit does not pin.
It copies `daemon-dispatch-skew.sh` into that repository, so the script takes the scratch repository as its root.

Each arm runs the script with those two commits, `--count 1` and an `--out` directory of its own.
[`daemon-dispatch-skew-docker.sh`](daemon-dispatch-skew-docker.md) is first on `PATH` as `docker`, and `TMPDIR` is in the arm's private directory.
The launcher sets `DAEMON_DISPATCH_SKEW_PG_PREFIX` to `skew-live-<random>-<arm>`, where `<random>` is the 8 random characters of the launcher's scratch directory, so the arm's container is named `skew-live-<random>-<arm>-<8 hexadecimal digits>`.

The pass arm runs `--run '^TestTheDaemonReadsNoVersionThatStoresNoMarkdownAsEmptyAgainstScratchDispatch$'`.
Once the wrapper has verified the arm's container, the launcher samples `pg_stat_database` through the wrapper's `--sample`, with a pause of 0.2 s between samples, appends each sample to `pg-stat-samples.tsv` and keeps the latest in `pg-stat-last.tsv`.
These samples are supporting evidence with no pass or fail weight:
a test can create and drop its database between two samples, so their count of inserts depends on timing.
`pg-stat-sampler.txt` records the number of samples and the sampler's exit status.
The failure arm runs `--run '^$'`, which matches no test.

After each arm, the launcher keeps three files from the script's output.
`go-test.exit` holds go test's exit status, which the script writes to its `--out` directory, or `UNKNOWN` when the script wrote no such file or one that is not a whole number.
[`daemon-dispatch-skew-go-failures.sh`](daemon-dispatch-skew-go-failures.md) writes `go-failures.txt` from that status, the tested package `github.com/sjawhar/legion/daemon/internal/daemon`, the script's log and its `go-test.json`, at most its first 400 lines and then a line that counts the lines left out:
first one line for each failure, the `RESULT` lines from the script's log and each failed package and failed build in the script's `go-test.json`, then each failed package and build with go's output for it and the output block of each failed test, each block at most its first and last 30 lines.
So a package that go could not load (`[setup failed]`), could not build (`[build failed]`), or whose test binary failed with no failed test (a bare `FAIL <package>`) is in the record too.
`go-test-stderr.txt` holds go test's standard error without its `go: downloading` lines, at most the last 200 lines.
It cuts each line to 1000 bytes and replaces each run of 32 hexadecimal digits, and the password of each `postgres://` or `postgresql://` URL, with `[redacted]`;
a 40-digit commit ID there keeps only its last 8 digits.
A log or standard error that the launcher cannot read, or a file it cannot write, fails the arm after the launcher prints the arm's evidence.
When the script wrote `go-test.exit`, so go test ran, a missing standard error file fails the arm by name too.
Standard error whose every line is a `go: downloading` line gives an empty `go-test-stderr.txt`, not a failure.

It then checks that the arm left nothing behind, and writes what it found to `cleanup.txt`:

- no container that the wrapper's `--list` finds by the arm's name prefix, stopped ones included;

- no registered worktree of the scratch repository beside its own;

- no work directory `daemon-dispatch-skew.*` of the script in the arm's `TMPDIR`, and no `postgres.env` below that directory;

- no file at the path of the env file that the script handed Docker, which the wrapper recorded.

A Docker listing that fails is UNKNOWN, and so is an arm in which the script never handed Docker an env file;
either fails the arm.
The launcher prints the arm's evidence files and the script's summary lines to the test log.

## The pass decision

Each arm fails when a signal interrupted it, when its cleanup check failed, when it could not keep go test's output, or when the wrapper never verified a running Postgres container.
Otherwise the launcher checks two records of the arm and writes its verdict on each, also when the script's exit status is wrong.

`final-evidence.txt` checks `postgres-final.txt`, which the wrapper writes before it removes the container.
It must hold exactly four lines:

- `memory.peak=` with a positive whole number;

- `memory.events=low <n>; high <n>; max <n>; oom <n>; oom_kill 0; oom_group_kill 0`;

- in the pass arm, `pg_stat_database=<n> rows in pg-stat-final.tsv` with `n` above 0, where `pg-stat-final.tsv` holds a line `sample_utc` with a UTC time, the header, and exactly `n` rows, each a database name and four whole numbers;
  in the failure arm, `pg_stat_database=not read in this arm`;

- `final_reads_ms=` with at most 5000.

A missing file, a line that is UNKNOWN, or any other line fails the arm.

`database.txt` records the script's lines `postgres <name> on <address>:5432, max_connections 1039`, `test DSN postgres://postgres@<address>:5432/postgres?sslmode=disable`, `wal_lsn_before_go_test=`, `wal_lsn_after_go_test=` and `wal_bytes_during_go_test=`, and the verdict.
Each of those lines must be in the script's log exactly once.
`<name>` must be the container that the wrapper verified, and `<address>` the `bridge_address` that the wrapper recorded for it in `postgres-limits.txt`, so the test DSN points at the limited container.
In each arm, both WAL positions must be LSNs and the byte count a whole number; a reading that is UNKNOWN fails the arm.

The pass arm also requires exit status 0 and exactly one passing terminal event of the named test in the script's `go-test.json`, which [`daemon-dispatch-skew-event.jq`](daemon-dispatch-skew-event.md) selects into `named-go-test.json`.
That event's `Package` must be `github.com/sjawhar/legion/daemon/internal/daemon`, the package's import path at the pinned daemon commit, whose module is `github.com/sjawhar/legion/daemon`.
The failure arm is judged from the script's files, not from its log, into which the script copies the package's output:
`failure_arm_rejected` of `daemon-dispatch-skew-live-go.sh` requires exit status 1, a `go-test.exit` of `0`, an empty `verdict.tsv`, and a `go-test.json` whose every line is a JSON object, with no event of a test whose action is `pass`, `fail` or `skip`, and exactly one terminal event of a package, a `pass` of `github.com/sjawhar/legion/daemon/internal/daemon`.
It writes its decision to `failure-decision.txt`, and the launcher then writes `failure.txt`.
After both arms, `wal_comparison` requires the pass arm's WAL bytes to be at least 1 MiB, 1048576 bytes, and at least ten times the failure arm's, and appends its decision to the pass arm's `database.txt`.
Both readings are cumulative over go test, so no sampling gap can miss a write:
the failure arm runs no test, and a named test that wrote to another server leaves the limited server's WAL near the failure arm's.
The launcher judges the exit status first and the two records after it, so a run that fails both ways names its exit status.
When a check of an arm fails, the launcher writes the last 80 lines of the script's log, redacted and cut as above, to `unexpected.log`, and the test stops.

## At exit

At exit, also after a failure or a signal, the launcher runs the steps below.
A SIGTERM, SIGINT or SIGHUP during these steps does not stop them:
the launcher appends `skew run interrupted during its exit; the exit goes on and the run fails` to `interrupted.txt`, finishes the steps, and exits 1.
The launcher has one handler for those signals for the whole run.
It knows that the exit has begun when the exit's function `finish` is on Bash's call stack (`FUNCNAME`),
so a signal at the first instruction of the exit already gets this treatment, and no signal ends the exit with its steps undone.
The exit installs that handler again as its first command, since the handler of an interruption ignores the signals while it stops the test's process group.
After step 6 the launcher marks the exit status decided; a signal after that still appends the line and makes the launcher exit 1 at once.
The launcher keeps its handler installed for the whole exit, also while it starts each step's child, so no signal in that time is lost.
Steps 2 to 4 run in a child of their own process group, and so does step 6.
Bash's job control (`set -m`) gives the child its own process group when it starts it, and the child ignores those signals itself.
So a signal to the launcher's process group, such as the SIGTERM of `bazel/sh/deadline.sh`, does not reach the child or the processes it starts.
The child reads its standard input from `/dev/null`, as a background child without job control does.

Each step has a deadline.
Without a signal before the exit, the census of step 2 ends 15 s after the exit began, steps 2 to 4 together end at 20 s, step 5 at 25 s and step 6 at 27 s.
After a signal, the exit begins when the test's process group has stopped, at most 10 s after the signal.
The census then ends 12 s after the exit began or 19 s after the signal, whichever comes first, steps 2 to 4 end 22 s after the signal, step 5 at 27 s and step 6 at 29 s.
So all of them end before `bazel/sh/deadline.sh`, the target's outer runner, sends SIGKILL 30 s after its SIGTERM.
That SIGKILL reaches the launcher's process group only, so the launcher stops each child's process group itself, at the child's deadline, which comes first.
Steps 2 to 4 and step 6 each get at least 2 s, even when the exit begins after their deadline.
When steps 2 to 4 still run at their deadline, the launcher sends SIGKILL to their child's whole process group, so no process that the child started outlives it.
It then fails the run and goes on with steps 5 and 6, so the scratch directory and the private copies of the passwords are removed in any case.
The launcher waits for a process that the child started and left running as it waits for the child,
so such a process is also stopped at the deadline and fails the run.
A failed step makes a run that had not failed exit 1, and a run that had already failed keeps its exit status.

1. Stops the memory guard.

2. Reads the name of each arm's container, which the wrapper records in the arm's private directory before its `docker run`.
   Each name must have the form `skew-live-<random>-<arm>-<8 hexadecimal digits>`, so the listing below covers it;
   a name of another form, or one it cannot read, is UNKNOWN and fails the run.
   `final-census.txt` starts with `intended containers: <names>`, or `intended containers: none` when no arm reached its `docker run`.
   The launcher then lists every container whose name starts with the run's prefix `skew-live-<random>-`, stopped ones included, and removes each one whose name has the form of an arm's container by that exact name.
   It lists again every second, so a container whose create was still in flight when the run stopped is found too.
   Each listing has 2 s and each removal 3 s, less when the census deadline is nearer:
   a call gets the time left before that deadline less 1.1 s, which covers the 1 s between its SIGTERM and its SIGKILL, so no call runs past the deadline.
   A removal that would get less than 0.2 s is not tried.
   The census stops listing when less than 2.3 s is left, which is a 1 s pause and the shortest listing with its grace;
   so without a signal it lists for about 13 of its 15 s.
   When the pause runs long, the next listing would get less than 0.2 s, and the census also stops there:
   the listings before it already covered the census.
   Only a first listing that would get less than 0.2 s is UNKNOWN (`no time left in the census budget`).
   `final-census.txt` then records each listing that failed or found a container and each removal, and a last line `none in <n> listings over <s> s` or `FAILED` with the leftovers.
   A leftover container, a listing that fails, or no time for the first listing fails the run.

3. Records the cgroup readings again in `cgroups-final.txt`.

4. Searches the evidence files for the password of each arm, which the wrapper kept in the arm's private directory with mode 0600.
   It first lists every evidence file but `password-scan.txt` itself;
   finding none is UNKNOWN and fails the run.
   It then writes `password-sha256.txt`, a line `<arm> <SHA-256 of the arm's password>` for each arm, and searches it together with the files it listed.
   With those hashes, a reader of the archived outputs can search `test.log` and every other file for a password without having the password.
   `password-scan.txt` lists each file it searched as `scanned <path>`, relative to the outputs directory, then records `password scan: <n> files, <m> matches` and names each file that holds a password.
   A match, an arm that kept no password or a file the search cannot read fails the run.

5. Closes its side of the redactor and waits for it, as [above](#the-test-log), and reads its exit status.

6. Removes its scratch directory, with the scratch repository, the arms' private directories and those copies of the passwords.

## Evidence

The test's undeclared outputs directory, which Bazel archives, holds these files at its top level:

- `cgroups-start.txt` and `cgroups-final.txt`, the cgroup readings at the start and at exit;

- `python.txt` and `docker-version.txt`;

- `sources.txt`, the two imports, the module trees, the two build records, the order of the trees in `GOPROXY`, and `GOFLAGS`;

- `memory-guard.txt`, when the guard stopped the run;

- `interrupted.txt`, when a signal stopped the run;

- `final-census.txt`, `password-sha256.txt` and `password-scan.txt`.

Each of `pass/` and `failure/` holds:

- `exit.txt`, the script's exit status, and `go-test.exit`, go test's;

- `cleanup.txt`, the cleanup check;

- `env-file.txt`, `postgres-limits.txt`, `cleanup-control.txt` and `postgres-final.txt`, which the wrapper writes;

- `go-failures.txt`, and `go-test-stderr.txt` when the script wrote go test's standard error;

- `final-evidence.txt` and `database.txt`, the two records of the pass decision;

- `unexpected.log`, when a check of the arm failed.

`pass/` also holds `pg-stat-samples.tsv`, `pg-stat-last.tsv`, `pg-stat-sampler.txt`, `pg-stat-final.tsv` and `named-go-test.json`, and its `database.txt` ends with the WAL comparison; `failure/` holds `failure-decision.txt` and `failure.txt`.
A run that stopped early lacks the files of the steps it did not reach.
