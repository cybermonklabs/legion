# daemon-dispatch-skew-live.sh

The launcher of `//scripts/skew-live:daemon_dispatch_skew_live_test` and `//scripts/skew-live:daemon_dispatch_skew_live_failure_test`, small Bazel tests tagged `requires-docker`, which run in main's full run with the rest of `//...`.
It runs [`daemon-dispatch-skew.sh`](daemon-dispatch-skew.md) against a scratch PostgreSQL in the Job's test Docker, in two arms, each its own small Bazel target with a short timeout and a deadline of 60 s:
the pass arm, `//scripts/skew-live:daemon_dispatch_skew_live_test`, runs one named database test, which must pass, and the failure arm, `//scripts/skew-live:daemon_dispatch_skew_live_failure_test`, runs a selector that matches no test, which the script must reject.
[The skew script's page](daemon-dispatch-skew.md#the-bazel-test) lists the pages of the test's parts.

## Before the test starts

The two pinned commits come from the targets `daemon-pack` and `dispatch-pack` in `scripts/skew-live/BUILD.bazel`, which name each commit and its root tree.
Each is a `skew_pack` (`bazel/skew_build.bzl`), one build action of mnemonic `SkewPack` that runs [`fetch-daemon-dispatch-skew-pack.sh`](fetch-daemon-dispatch-skew-pack.md):
it fetches the commit by its ID from GitHub, checks that its root tree is the pinned tree, writes its objects as a pack, and downloads the Go modules that the commit's own module files pin.
A fetch or a download that fails makes the target fail to build, and the build log holds the script's message.
For each pack, before its own download, [`daemon-dispatch-skew-pack-module-files.sh`](daemon-dispatch-skew-pack-module-files.md) checks that the pack holds the pinned commit, with its root tree, every object of it and no other object, as the import of `skew-repo` does below.
It then writes the commit's `go.work`, its `go.work.sum`, and the `go.mod` and `go.sum` of each module that `go.work` uses.
`bazel/go/module-proxy.sh` downloads the modules those files name in its workspace mode, and go checks each download against the commit's `go.sum` and `go.work.sum` files.
A download that does not match fails the action with `<file>:<line>: go refused this pin of <module> <version>: its download does not match`.
So each module zip in `files.tar` is one that the pack's commit pins.
`files.tar` can also hold a `.mod` file that no sums file of the commit pins, which go checked against the public checksum database during the download;
a build that reads such a file adds its sum to `go.work.sum`, and [the build script](daemon-dispatch-skew-build.md) then exits 3.
The test takes no pack and no module tree: it takes the two commits' objects and checkouts from `skew-repo`, below, and the two binaries.
The target takes the Go SDK alone, the tool `go_sdk`, whose `go` comes first on the test binary's `PATH`, and not the tool `go`, which would bring `@go_module_proxy` into the test's inputs.
It also takes `//bazel/go:test2json`, the SDK's `cmd/test2json` built by one build action, as `SKEW_TEST2JSON`:
the SDK ships no prebuilt test2json, so `go tool test2json` would build one in each arm, inside its 60 s.

The target also takes the two binaries from the targets `daemon-build` and `dispatch-build`, each a `skew_go_build` of one pack, one build action of mnemonic `SkewGoBuild` that runs [`daemon-dispatch-skew-build.sh`](daemon-dispatch-skew-build.md) offline from that pack's own `files.tar`:
the daemon's test binary, `go test -c -race ./internal/daemon`, and Dispatch, `go build -tags testhooks ./cmd/dispatch`.
Each writes a record that names its commit, its command and the binary's sha256.
These actions declare every input and read no network, so they may run on remote executors, and the remote cache keeps their outputs.
A build that fails, or that changed a sums file, makes the target fail to build, and the build log holds go's message or the script's.

The target takes the two commits from the target `skew-repo`, a `skew_repo` of both packs, one build action of mnemonic `SkewRepo` that runs [`make-daemon-dispatch-skew-repo.sh`](make-daemon-dispatch-skew-repo.md).
It imports both packs into a scratch repository with [`import-daemon-dispatch-skew-pack.sh`](import-daemon-dispatch-skew-pack.md), which checks each commit, its root tree, every object of it and no other object.
It writes the repository's objects and its `shallow` file, each commit's checkout as a directory, and a record that names each commit, its root tree and its number of files and links.
So the test imports no pack, checks out no commit and copies no tree: the launcher borrows those objects, and the skew script reads each checkout in place, from the test's runfiles.
The action declares every input and reads no network, as the builds above do.

The launcher refuses a run outside an isolated test Docker:
`LEGION_TEST_DOCKER_HOST` must name a socket `unix://<path>/legion-test-docker/docker.sock`, and `LEGION_TEST_NET_CGROUP` must be `<prefix>/legion-test-net/tests` for any prefix, after the launcher collapses each run of slashes to one.
That is the form that the runner's `test-docker.sh` prints: main's full run gives `/legion-bazel/legion-test-net/tests`, and a job cgroup of `/` gives `//legion-test-net/tests`.
The refusal names the test Docker and both forms.
It also refuses a `SKEW_LIVE_ARM` other than `pass` or `failure`, by its value, the same way: before it calls Docker or writes evidence.
`//scripts:daemon_dispatch_skew_packs_test` runs the launcher with a Docker socket or a cgroup that is not the isolated one, and with an empty `SKEW_LIVE_ARM` and one of `both`.
It checks that the launcher refuses each by name before it calls Docker or writes evidence.
It also runs the launcher with `/job/legion-test-net/tests` in the pass arm and with `//legion-test-net/tests` in the failure arm, with a stand-in `docker` whose `docker version` fails, and checks that each run reaches `docker version`, records its own `/proc/self/cgroup`, which is not that cgroup, with no verdict, and writes no `memory-guard.txt`.
It checks that each run writes the same [step lines](#step-times) to the test log and to `timing.txt`: `launcher-start`, `tools-ready`, `exit-steps-start`, `census-done` and `exit-steps-done`, in that order, each with its UTC time to the millisecond, the times in order.
The stand-in `docker version` reads the test log while it runs, and the test fails when the line `tools-ready` is not there yet.
It sets `umask 077`.
That test also builds a fixture pack from the module tree that the pack's own files name, and fails to build it from a tree that lacks the version its `go.sum` pins, as [the module files' page](daemon-dispatch-skew-pack-module-files.md) describes.
It also calls the functions of `daemon-dispatch-skew-live-go.sh` that the launcher calls [below](#the-two-arms), with fixture packs and trees.
It checks that `link_skew_repo` borrows the objects of the fixture repository that `make-daemon-dispatch-skew-repo.sh` wrote, as the launcher does, into a shallow repository with the blobs of both pins, and that it refuses a record of another commit and objects that lack the pinned commits, each by name.
It checks that `keep_go_output` writes the exit status from the script's status file to the arm's `test-binary.exit`, or `UNKNOWN` when the script wrote none, a `go-failures.txt` that starts with the setup failure from the events, a `test-binary-stderr.txt` with no `go: downloading` line and no password, and, for 20 failed builds, the record's first 400 lines and a line that counts the rest.
It checks that `wal_floor` accepts a pass arm of at least 10485760 bytes of WAL and refuses less, 105568 and 0 among them, that `wal_ceiling` accepts a failure arm of at most 1048576 bytes and refuses more, 23709872 among them, and that both refuse a reading that is not a count.
It checks that `relay_script_output` passes each step line of a running stand-in script on to the test log and `timing.txt` before the script goes on, goes on after SIGTERM until the script ends, and keeps every line in the script log, the last one without a newline too;
with `timing.txt` a directory, it still prints each step line to the test log, names each step it could not write, and exits 1.
It checks that `check_build_record` accepts a fixture binary beside its record and refuses a changed binary by its sha256 and a record of another commit, as [the build script's page](daemon-dispatch-skew-build.md) describes.
It checks that `census_settled`, which decides whether [the census at exit](#at-exit) lists once, says yes when no arm started, when both arms recorded as `container` the names they recorded as `intended-container`, and for a test process group that has ended;
it says no, with the reason, for an arm that recorded no `container`, a `container` of another name, a signal, and a `setsid` process group that still runs.
It checks that `memory_events_clean`, which reads the `memory.events` line of the final evidence, accepts `oom_kill 0` and `oom_group_kill 0` with or without further fields such as `sock_throttled`, and refuses an OOM kill, a field that is no count and a cut line.
The launcher passes `keep_go_output` the script's `test-binary.exit`, `test-binary.json` and `test-binary.stderr.log`, and calls `failure_arm_rejected` with the name `test-binary`, so it reads the script's `test-binary.exit` and `test-binary.json`;
`//scripts:daemon_dispatch_skew_test` runs `failure_arm_rejected` with that name on the skew script's own files.

## The test log

Before it reads the cgroups, the launcher sends its standard output and standard error, and those of every process it starts, through a redactor:
an `awk` program that ignores SIGTERM, SIGINT and SIGHUP, so it keeps running while the launcher exits after a signal.
It runs under `-W interactive` where that `awk` takes the flag with exit status 0 and no message.
`mawk`, the `awk` of Ubuntu, reads a pipe in blocks of 4096 bytes without it, so a launcher that its deadline kills would leave none of its step lines in the log.
For each line, the redactor reads again the password that [`skew-postgres`](skew-postgres.md) kept for each arm, when there is one yet, and replaces each copy with `[redacted]`.
It also replaces each run of exactly 32 lowercase hexadecimal digits, the form of a generated password, so a password in a line written before `skew-postgres` kept its copy is redacted too.
Longer runs, such as a 40-digit commit or a 64-digit image ID, stay as they are.
Bazel's `test.log` gets only what the redactor prints.
At exit, the launcher closes its side of the redactor and waits for it to finish, up to 5 s and no later than its close deadline [below](#at-exit).
A redactor that still runs then, or one that exits with a status other than 0, fails the run.

The launcher records the cgroup root of its container, `/sys/fs/cgroup`, with no verdict:
in main's full run that root holds every concurrent test, so its readings are not this test's.
`cgroups-start.txt` records `memory.max`, `cpu.max` and `memory.peak` of the root, of the test's cgroup `LEGION_TEST_NET_CGROUP` and of the test Docker's cgroup beside it, and the root's `memory.current` and the `anon`, `file` and `inactive_file` of its `memory.stat`.
A reading it cannot take is recorded as `UNKNOWN` and does not stop the run.
The `--with-tools` run appends `process cgroup <its /proc/self/cgroup>; LEGION_TEST_NET_CGROUP <the collapsed value>; recorded, no verdict`.
The test's own memory has no bound here; the Postgres container keeps its 2 GiB limit, which `skew-postgres` checks.

## Step times

The launcher writes a line `daemon-dispatch-skew live: step <label> <UTC time to the millisecond>` to the test log and appends it to `timing.txt` when each step ends, so a slow arm, or one that its deadline stopped, shows where its time went.
A time that `date` cannot give is `UNKNOWN (date exited <n>)`, and a line it cannot append to `timing.txt` stops the run by name.
Each step runs from the line before it to its own line.

- `launcher-start`: the redactor runs and the outputs directory exists.

- `tools-ready`: `with-tools.sh` has put the tools on `PATH` and the `--with-tools` run has recorded its cgroup.

- `docker-version-done`: `python.txt` and `docker-version.txt` are written.

- `repo-linked`: the scratch repository borrows the objects of `skew-repo`, and the two checkouts are linked for the skew script.

- `records-checked`: both build records are checked.

- `arm-<arm>-start`: the arm's directories exist and the skew script starts.

- The skew script's own lines, `daemon-dispatch-skew: step <label> <time>`, as [its page](daemon-dispatch-skew.md#step-times) lists them.
  The script's output goes through `relay_script_output` of `daemon-dispatch-skew-live-go.sh`, which writes each line to the arm's private script log and, as each step line comes, prints it to the test log and appends it to `timing.txt`.
  The relay ignores SIGTERM, SIGINT and SIGHUP, so the step lines of a cleanup after a signal get through until the script exits, or until the SIGKILL of [Signals](#signals) stops the group, and a deadline keeps each line printed before it.
  A step line that the relay cannot append to `timing.txt` is in the test log all the same; the relay names it, and the arm fails.

- `arm-<arm>-script-done`: the skew script has exited and the relay has passed on its last line.

- `arm-<arm>-done`: the arm's checks have passed; the WAL bound follows.

- `exit-steps-start`, `census-done` and `exit-steps-done`: [at exit](#at-exit), around the census of step 1 and after the password scan of step 3.

A run that stopped early lacks the lines of the steps it did not reach.

## Signals

On SIGTERM, SIGINT or SIGHUP the launcher writes `interrupted.txt` and sends SIGTERM to the test's process group.
It sends SIGKILL if a process of the group still runs when Bash's `SECONDS` has grown by 10, which is 9 to 10 s later.

## The two arms

The test runs in its own session, which `setsid` starts, under `bazel/tools/with-tools.sh`, which puts the target's declared tools first on `PATH` and runs the launcher again with `--with-tools`.
That run checks that it leads its process group, and records its `/proc/self/cgroup` as above.
It writes the version and path of `python3`, which the skew script needs, to `python.txt`, and the Docker server's version to `docker-version.txt`.
`docker version` has 30 s, and a version it cannot read stops the run by name.
It makes a scratch repository and, with `link_skew_repo` of `daemon-dispatch-skew-live-go.sh`, points it at the objects of `skew-repo` through `objects/info/alternates` and copies in the `shallow` file.
`link_skew_repo` first checks the record of `skew-repo`: three lines, `skew repo`, then the daemon commit `a8d1243215896292303a83ca01ebe3213e20485f` with the root tree `e1bb7969bac5f60267fcc32de148782c909a5b50`, then the Dispatch commit `05cdb479489f0cb6fca2362c549173e3d85161d2` with the root tree `96936e289b64c565941acc076dff9ca18bae9ab4`, each with a positive number of files.
It then checks that the scratch repository gives each commit its root tree.
A record of another commit or tree, or objects that do not give a commit its tree, fail the run by name.
`sources.txt` holds the record.
The launcher links the two checkouts as `<commit>` in a directory of its own, the form that the skew script's `--prebuilt-trees` takes.
With `check_build_record`, it then checks each binary's record before any arm:
the record's first line must name the binary's kind, its second must be the commit and root tree the launcher pinned, its sixth must be `sums unchanged`, and its last must be a sha256 equal to the binary's.
The Dispatch record must also name the build tag `testhooks` and `vcs.revision=05cdb479489f0cb6fca2362c549173e3d85161d2`.
A record of another kind or commit, a record without those lines, or a binary whose sha256 is not its record's fails the run by name.
It checks the two side by side, and appends the daemon's record and then the Dispatch record to `sources.txt` when both are good.
It links the checked Dispatch binary as `dispatch` in a directory of its own, the form that `LEGION_E2E_PREBUILT_ENVOY` names.
Each arm runs the skew script with `--test-binary`, the checked daemon test binary, `--prebuilt-envoy`, that directory, and `--prebuilt-trees`, the directory of the two checkouts, so no arm compiles Go, checks out a commit or copies a tree:
[the skew script](daemon-dispatch-skew.md#the-prebuilt-form) checks that each checkout belongs to its commit and runs the binary in the daemon checkout, in place, under that test2json, which the launcher passes as `--test2json`, with `GOPROXY=off`, and the pinned test takes Dispatch from `LEGION_E2E_PREBUILT_ENVOY`.
It copies `daemon-dispatch-skew.sh` into that repository, so the script takes the scratch repository as its root.

Each arm runs the script with those two commits, `--count 1` and an `--out` directory of its own.
`SKEW_POSTGRES` names the target's [`skew-postgres`](skew-postgres.md) binary, which the script runs to start and remove its Postgres, and `TMPDIR` is in the arm's private directory.
The launcher exports `SKEW_ARM_EVIDENCE`, the arm's evidence directory, and `SKEW_ARM_PRIVATE`, the arm's private directory, which the script passes to `skew-postgres` as `--evidence` and `--private`.
The launcher sets `DAEMON_DISPATCH_SKEW_PG_PREFIX` to `skew-live-<random>-<arm>`, where `<random>` is the 8 random characters of the launcher's scratch directory, so the arm's container is named `skew-live-<random>-<arm>-<8 hexadecimal digits>`.

The pass arm runs `--run '^TestTheDaemonReadsNoVersionThatStoresNoMarkdownAsEmptyAgainstScratchDispatch$'`.
Once `skew-postgres` has verified the arm's container and written its name to `container` in the arm's private directory, the launcher samples `pg_stat_database` with `psql` at the container's `bridge_address` from `postgres-limits.txt`, with the password of the arm's private copy in `PGPASSWORD`, within 5 s a sample and with a pause of 0.2 s between samples.
It appends each sample to `pg-stat-samples.tsv` and keeps the latest in `pg-stat-last.tsv`.
These samples are supporting evidence with no pass or fail weight:
a test can create and drop its database between two samples, so their count of inserts depends on timing.
`pg-stat-sampler.txt` records the number of samples and the sampler's exit status.
The failure arm runs `--run '^$'`, which matches no test.

After each arm, the launcher keeps three files from the script's output.
`test-binary.exit` holds the test binary's exit status, which the script writes to its `--out` directory, or `UNKNOWN` when the script wrote no such file or one that is not a whole number.
[`daemon-dispatch-skew-go-failures.sh`](daemon-dispatch-skew-go-failures.md) writes `go-failures.txt` from that status, the tested package `github.com/sjawhar/legion/daemon/internal/daemon`, the script's log and its `test-binary.json`, at most its first 400 lines and then a line that counts the lines left out:
first one line for each failure, the `RESULT` lines from the script's log and each failed package and failed build in the script's `test-binary.json`, then each failed package and build with go's output for it and the output block of each failed test, each block at most its first and last 30 lines.
So a package that go could not load (`[setup failed]`), could not build (`[build failed]`), or whose test binary failed with no failed test (a bare `FAIL <package>`) is in the record too.
`test-binary-stderr.txt` holds the standard error of test2json, which merges the binary's own standard error into its events, without `go: downloading` lines, at most the last 200 lines.
It cuts each line to 1000 bytes and replaces each run of 32 hexadecimal digits, and the password of each `postgres://` or `postgresql://` URL, with `[redacted]`;
a 40-digit commit ID there keeps only its last 8 digits.
A log or standard error that the launcher cannot read, or a file it cannot write, fails the arm after the launcher prints the arm's evidence.
When the script wrote `test-binary.exit`, so the test binary ran, a missing standard error file fails the arm by name too.
Standard error whose every line is a `go: downloading` line gives an empty `test-binary-stderr.txt`, not a failure.

It then checks that the arm left nothing behind, and writes what it found to `cleanup.txt`:

- no container that `docker ps -a` finds by the arm's name prefix, stopped ones included, which the real Docker CLI lists at `LEGION_TEST_DOCKER_HOST` within 5 s;

- no registered worktree of the scratch repository beside its own;

- no work directory `daemon-dispatch-skew.*` of the script in the arm's `TMPDIR`, and no `postgres.env` below that directory;

- no file at the path of the env file that the script handed `skew-postgres`, which `skew-postgres` recorded.

A Docker listing that fails is UNKNOWN, and so is an arm in which the script never handed `skew-postgres` an env file;
either fails the arm.
The launcher prints the arm's evidence files and the script's summary lines other than its step lines, which the relay printed as they came, to the test log.

## The pass decision

Each arm fails when a signal interrupted it, when its cleanup check failed, when it could not keep the test binary's output, or when `skew-postgres` never verified a running Postgres container.
Otherwise the launcher checks two records of the arm and writes its verdict on each, also when the script's exit status is wrong.

`final-evidence.txt` checks `postgres-final.txt`, which `skew-postgres remove` writes before it removes the container.
It must hold exactly four lines:

- `memory.peak=` with a positive whole number;

- `memory.events=low <n>; high <n>; max <n>; oom <n>; oom_kill 0; oom_group_kill 0`, then any further `; <field> <n>` that the kernel adds, such as `sock_throttled`;

- `pg_stat_database=<n> rows in pg-stat-final.tsv` with `n` above 0, in both arms, where `pg-stat-final.tsv` holds a line `sample_utc` with a UTC time, the header, and exactly `n` rows, each a database name and four whole numbers;

- `final_reads_ms=` with at most 5000.

A missing file, a line that is UNKNOWN, or any other line fails the arm.

`database.txt` records the script's lines `postgres <name> on <address>:5432, max_connections 1039`, `test DSN postgres://postgres@<address>:5432/postgres?sslmode=disable`, `wal_lsn_before_go_test=`, `wal_lsn_after_go_test=` and `wal_bytes_during_go_test=`, and the verdict.
Each of those lines must be in the script's log exactly once.
`<name>` must be the container that `skew-postgres` verified, and `<address>` the `bridge_address` that it recorded for the container in `postgres-limits.txt`, so the test DSN points at the limited container.
In each arm, both WAL positions must be LSNs and the byte count a whole number; a reading that is UNKNOWN fails the arm.

The pass arm also requires exit status 0 and exactly one passing terminal event of the named test in the script's `test-binary.json`, which [`daemon-dispatch-skew-event.jq`](daemon-dispatch-skew-event.md) selects into `named-test.json`.
That event's `Package` must be `github.com/sjawhar/legion/daemon/internal/daemon`, the package's import path at the pinned daemon commit, whose module is `github.com/sjawhar/legion/daemon`.
The failure arm is judged from the script's files, not from its log, into which the script copies the package's output:
`failure_arm_rejected` of `daemon-dispatch-skew-live-go.sh` requires exit status 1, a `test-binary.exit` of `0`, an empty `verdict.tsv`, and a `test-binary.json` whose every line is a JSON object, with no event of a test whose action is `pass`, `fail` or `skip`, and exactly one terminal event of a package, a `pass` of `github.com/sjawhar/legion/daemon/internal/daemon`.
It writes its decision to `failure-decision.txt`, and the launcher then writes `failure.txt`.
Each arm is its own Bazel target, and `SKEW_LIVE_ARM` names it: `//scripts/skew-live:daemon_dispatch_skew_live_test` runs the pass arm and `//scripts/skew-live:daemon_dispatch_skew_live_failure_test` the failure arm.
After the pass arm, `wal_floor` requires its WAL bytes to be at least 10485760 (10 MiB), ten times 1048576, and appends its decision to the pass arm's `database.txt`.
After the failure arm, `wal_ceiling` requires its WAL bytes to be at most 1048576 (1 MiB), and appends its decision to the failure arm's `database.txt`.
So a pass of both targets shows that the pass arm wrote at least ten times the WAL of the failure arm, and at least 1 MiB.
Both readings are cumulative over the test binary's run, so no sampling gap can miss a write:
the failure arm runs no test, and a named test that wrote to another server leaves the limited server's WAL near the failure arm's.
The bounds sit between the counts of two grade runs of the earlier form, which ran the same test at the same pins:
the pass arm wrote 23709872 and 23710344 bytes, 2.26 times the floor, and the failure arm 105568 bytes in both, a tenth of the ceiling.
A pass arm whose test binary failed before any test wrote 0 bytes in two other runs.
Each arm's Postgres runs with `full_page_writes=off`, so a checkpoint during an arm adds no page images to its count.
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
After step 5 the launcher marks the exit status decided; a signal after that still appends the line and makes the launcher exit 1 at once.
The launcher keeps its handler installed for the whole exit, also while it starts each step's child, so no signal in that time is lost.
Steps 1 to 3 run in a child of their own process group, and so does step 5.
Bash's job control (`set -m`) gives the child its own process group when it starts it, and the child ignores those signals itself.
So a signal to the launcher's process group, such as the SIGTERM of `bazel/sh/deadline.sh`, does not reach the child or the processes it starts.
The child reads its standard input from `/dev/null`, as a background child without job control does.

Each step has a deadline.
Without a signal before the exit, the census of step 1 ends 15 s after the exit began, steps 1 to 3 together end at 20 s, step 4 at 25 s and step 5 at 27 s.
After a signal, the exit begins when the test's process group has stopped, at most 10 s after the signal.
The census then ends 12 s after the exit began or 19 s after the signal, whichever comes first, steps 1 to 3 end 22 s after the signal, step 4 at 27 s and step 5 at 29 s.
So all of them end before `bazel/sh/deadline.sh`, the target's outer runner, sends SIGKILL 30 s after its SIGTERM.
That SIGKILL reaches the launcher's process group only, so the launcher stops each child's process group itself, at the child's deadline, which comes first.
Steps 1 to 3 and step 5 each get at least 2 s, even when the exit begins after their deadline.
When steps 1 to 3 still run at their deadline, the launcher sends SIGKILL to their child's whole process group, so no process that the child started outlives it.
It then fails the run and goes on with steps 4 and 5, so the scratch directory and the private copies of the passwords are removed in any case.
The launcher waits for a process that the child started and left running as it waits for the child,
so such a process is also stopped at the deadline and fails the run.
A failed step makes a run that had not failed exit 1, and a run that had already failed keeps its exit status.

1. Reads the name of each arm's container, which `skew-postgres start` records in the arm's private directory before it starts the container.
   Each name must have the form `skew-live-<random>-<arm>-<8 hexadecimal digits>`, so the listing below covers it;
   a name of another form, or one it cannot read, is UNKNOWN and fails the run.
   `final-census.txt` starts with `intended containers: <names>`, or `intended containers: none` when no arm reached its start.
   The launcher then lists every container whose name starts with the run's prefix `skew-live-<random>-`, stopped ones included, and removes each one whose name has the form of an arm's container by that exact name.
   `skew-postgres start` makes one create, and records the name again as `container` in the private directory only after that create returned and the start was verified.
   So when no signal came, the test's process group has ended and each arm that recorded a name also recorded that name as `container`, no create can still be in flight:
   the launcher then lists once, and `final-census.txt` says so in the line after the intended containers.
   Otherwise that line names the reason, and the launcher lists again every second, so a container whose create was still in flight when the run stopped, and that Docker finishes within the census, is found too.
   Each listing has 2 s and each removal 3 s, less when the census deadline is nearer:
   a call gets the time left before that deadline less 1.1 s, which covers the 1 s between its SIGTERM and its SIGKILL, so no call runs past the deadline.
   A removal that would get less than 0.2 s is not tried.
   The census stops listing when less than 2.3 s is left, which is a 1 s pause and the shortest listing with its grace;
   so when it lists every second without a signal, it lists for about 13 of its 15 s.
   When the pause runs long, the next listing would get less than 0.2 s, and the census also stops there:
   the listings before it already covered the census.
   Only a first listing that would get less than 0.2 s is UNKNOWN (`no time left in the census budget`).
   `final-census.txt` then records each listing that failed or found a container and each removal, and a last line `none in <n> listings over <s> s` or `FAILED` with the leftovers.
   A leftover container, a listing that fails, or no time for the first listing fails the run.

2. Records the cgroup readings again in `cgroups-final.txt`, with no verdict: a reading it cannot take does not fail the run.

3. Searches the evidence files for the password of each arm, which `skew-postgres` kept in the arm's private directory with mode 0600.
   It first lists every evidence file but `password-scan.txt` itself;
   finding none is UNKNOWN and fails the run.
   It then writes `password-sha256.txt`, a line `<arm> <SHA-256 of the arm's password>` for each arm, and searches it together with the files it listed.
   With those hashes, a reader of the archived outputs can search `test.log` and every other file for a password without having the password.
   `password-scan.txt` lists each file it searched as `scanned <path>`, relative to the outputs directory, then records `password scan: <n> files, <m> matches` and names each file that holds a password.
   A match, an arm that kept no password or a file the search cannot read fails the run.

4. Closes its side of the redactor and waits for it, as [above](#the-test-log), and reads its exit status.

5. Removes its scratch directory, with the scratch repository, the arms' private directories and those copies of the passwords.

## Evidence

The test's undeclared outputs directory, which Bazel archives, holds these files at its top level:

- `cgroups-start.txt` and `cgroups-final.txt`, the cgroup readings at the start and at exit, and the process cgroup, with no verdict;

- `python.txt` and `docker-version.txt`;

- `sources.txt`, the record of `skew-repo` and the two build records;

- `interrupted.txt`, when a signal stopped the run;

- `final-census.txt`, `password-sha256.txt` and `password-scan.txt`;

- `timing.txt`, the [step lines](#step-times) of the launcher and the skew script.

Each of `pass/` and `failure/` holds:

- `exit.txt`, the script's exit status, and `test-binary.exit`, the test binary's;

- `cleanup.txt`, the cleanup check;

- `env-file.txt`, `postgres-limits.txt`, `cleanup-control.txt`, `postgres-final.txt` and `pg-stat-final.tsv`, which `skew-postgres` writes;

- `go-failures.txt`, and `test-binary-stderr.txt` when the script wrote the standard error of test2json;

- `final-evidence.txt` and `database.txt`, the two records of the pass decision;

- `unexpected.log`, when a check of the arm failed.

`pass/` also holds `pg-stat-samples.tsv`, `pg-stat-last.tsv`, `pg-stat-sampler.txt` and `named-test.json`, and its `database.txt` ends with the WAL floor's decision; `failure/` holds `failure-decision.txt` and `failure.txt`, and its `database.txt` ends with the WAL ceiling's decision.
A run that stopped early lacks the files of the steps it did not reach.

## What the full run cannot show

- The test's own memory.
  The test-net cgroup has no memory controller, and the cgroup root is shared with every concurrent test, so the launcher records both with no verdict.
  Only the Postgres container's limit and peak are this test's, and `skew-postgres` checks and records them.
  The builds' memory is the `SkewGoBuild` actions', which a remote executor bounds at 4 CPUs and 12 GiB and a local scheduler counts by their `resource_set`.

- That `go test` itself, rather than the same compiled binary under test2json, passes at the pins.
  The compile and vet are `go test -c`'s; the run is the test binary's result under test2json, which matches `go test -json` for the named and the empty selector only.
  The pinned `testbuild` package no longer compiles Dispatch in the test: it takes the prebuilt Dispatch from `LEGION_E2E_PREBUILT_ENVOY`, with its check of the build tag `testhooks`.

- That today's executors can still build the binaries, when the test takes them from the remote cache: the actions run again only when an input of their key changes.

- The network isolation of the test Docker.
  The launcher checks the form of the socket and of `LEGION_TEST_NET_CGROUP`, and records its own `/proc/self/cgroup` with no verdict; it reads no firewall rule.

- That the empty-selector arm rejects go test's own "no tests to run" path: it rejects a zero-test stream of the test binary.

- GitHub's availability: when `SkewPack` runs, a GitHub outage makes the target `FAILED TO BUILD` for no code reason.
  A failed action leaves only the target's label in the full run's failure record; the build log holds the script's or go's message.

- That the daemon commit stays fetchable: GitHub serves it only from `refs/pull/18706/head`.

- Until a full run at the branch head shows them: the test-net cgroup's path there, that a sandboxed `requires-network` action on the runner reaches GitHub and the Go module hosts, and the test's wall time under a full run's load.

- That an executor that builds the binaries again writes the same bytes: two uncached builds in output bases at different paths gave different sizes and sha256, as [the build script's page](daemon-dispatch-skew-build.md) records, so the launcher checks each binary against the record of the action that wrote it.

- That the WAL bounds hold for a changed test: the floor of 10485760 bytes and the ceiling of 1048576 come from the counts of the pinned test, 23709872 and 23710344 bytes in the pass arm against 105568 in the failure arm; a test change that writes much less, or a failure arm that writes much more, needs them set again.

- That no container is left when Docker finishes a create after the census's last listing.
