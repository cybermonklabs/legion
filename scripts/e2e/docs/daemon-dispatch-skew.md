# daemon-dispatch-skew.sh

Run the Go tests of `packages/daemon/internal/daemon` at one commit against a Dispatch built from another commit.
The daemon's own tests then show whether a daemon of one commit works beside a Dispatch of the other.

```sh
scripts/e2e/daemon-dispatch-skew.sh --daemon-ref origin/main --dispatch-ref <commit> --run 'ScratchDispatch'
scripts/e2e/daemon-dispatch-skew.sh --daemon-ref <tag> --dispatch-ref origin/main --run 'ScratchDispatch'
```

A Dispatch server applies no migration: it waits until `envoy-dispatch migrate` has run.
So a daemon commit whose tests do not run that step fails its database tests against a Dispatch commit whose server does not migrate at its start.
`git grep -q testdispatchstep <daemon commit> -- packages/daemon` succeeds on a commit whose tests run it.

`--group <n>` applies only to older daemon commits that declare numeric `GROUPS` in their own `test_groups.bzl`, which the script reads as `<daemon commit>:packages/daemon/internal/daemon/test_groups.bzl`.
It runs `GROUPS[n-1]` from that selected commit as `^(A|B|...)$`, the pattern that Bazel's `anchored()` gives `daemon_group<n>_test`.
The script reads that list with Python's `ast.literal_eval`.
When the selected commit has no such file, the script refuses with exit status 2 before compiling tests or starting services.
Use `--run <regex>` for those commits, including current main.
`--run <regex>` gives a `go test -run` pattern instead.
Give exactly one of the two.
`--count <n>` runs each test `n` times; the default is 1.
`--out <dir>` keeps the logs in a new or empty directory: `go-test.json`, `go-test.stderr.log`, `go-test.exit` and `verdict.tsv` for a local run (`test-binary.json`, `test-binary.stderr.log`, `test-binary.exit` and `verdict.tsv` in [the prebuilt form](#the-prebuilt-form)), and the files of `daemon-go-job.sh` for a Job.

## A local run

The script makes a git worktree of each commit in a `mktemp -d` directory.
In the `packages/daemon` of the daemon worktree it runs `go test ./internal/daemon -race -count=<n> -run <regex>`.
It adds the flags that the daemon worktree's `packages/envoy/scripts/nats-server-stamp.sh` prints, or none where that commit has no such script.
`LEGION_E2E_REPO_ROOT` names the Dispatch worktree, so `testbuild` builds every Envoy command that the tests start from the `packages/envoy` of that worktree (`RootEnv` in `packages/daemon/internal/testbuild/testbuild.go`).
The daemon's test binary compiles against the `packages/envoy` of its own worktree, through `go.work` and the daemon module's `replace`.

It needs git, go, python3, psql, curl, tar, sha256sum and a Docker that shares this machine's network, such as a rootful Docker on this Linux machine.
It starts its own PostgreSQL from the pinned pgvector-textsearch image through [`skew-postgres`](skew-postgres.md), a Go program that starts the container with Testcontainers: 2 CPUs, 2 GiB of memory, its data directory on tmpfs and a 1 GiB `/dev/shm`, as [the overview](overview.md#running-the-proofs) gives every scratch Postgres.
`SKEW_POSTGRES` names the program, and the script refuses, with exit status 2, a value that is not the absolute path of an executable file.
Without `SKEW_POSTGRES`, the script builds the program with `go build` in the `packages/envoy` of the checkout that holds the script, within 600 s.
It runs the image by the local tag that `SKEW_PG_TAG` names, or by its digest when `SKEW_PG_TAG` is unset, and passes the digest as `--pin`.
It sets no swap limit.
Docker then records `MemorySwap` as twice the memory limit, 4294967296, where its daemon supports swap limits, so the server can use up to 2 GiB of swap on a host with swap; a Docker without swap limit support records -1.
The server's password is 32 hexadecimal digits that the script generates and writes to an env file, `postgres.env`, under `umask 077`, which it gives `skew-postgres` with `--env-file`.
`skew-postgres` gives the password to Docker in the body of its create request.
The script keeps the password in three files of its scratch directory, all written under `umask 077`:
the env file, a file that holds the password alone, which its exit scan gives `grep -f`, and the `sed` script that redacts it.
So no command line holds the password, where another user of the machine could read it in `/proc`.
The script turns off shell tracing (`set +x`) at its third line, so `bash -x` prints no line that holds the password.
The script replaces that password with `[redacted]` in go test's JSON events, in go test's standard error and in the `psql` diagnostic of a server it cannot reach;
`skew-postgres` redacts the database log it prints when the server does not accept connections within 300 s.
Each call to `skew-postgres` and to `psql` has a deadline, through `timeout --foreground`, so the signal that the launcher sends to its process group still reaches the call:
30 s for `docker context inspect` and each `psql` query,
600 s for `skew-postgres start`, which checks the started container's limits before it returns, after up to 120 s for the start and 300 s for readiness,
and 90 s for `skew-postgres remove` at exit.
A call that passes its deadline fails the run by name with exit status 3.
A start that exits other than 0 fails the run by name with exit status 3; `skew-postgres` has then removed the container itself, and the script still calls `remove`.
The start prints one `id=<64 hexadecimal digits>` line and one `address=<IP address>` line, and any other output fails the run by name with exit status 3.
The script sets `TESTCONTAINERS_RYUK_DISABLED=true` for both calls, whatever its caller's environment holds, so Testcontainers starts no reaper container.
It passes `--evidence`, which is the arm's `SKEW_ARM_EVIDENCE` or else `postgres` in the log directory, and `--private`, which is the arm's `SKEW_ARM_PRIVATE` or else `postgres-private` in its scratch directory.
The container publishes no host port, so Docker chooses none:
the script names the server at its address on Docker's bridge network, port 5432, in `LEGION_TEST_PG_DSN`, `DISPATCH_TEST_DATABASE_URL`, `BROKER_TEST_DATABASE_URL` and `LEGION_E2E_PG_DSN`.
A `DOCKER_HOST`, or with none set the current Docker context's endpoint, that is not a local socket, a context whose endpoint cannot be read, or an address there that `psql` cannot reach, fails the run by name before any test starts; a build Job (`--job`, below) needs none of them.
The script exports the endpoint it checked as `DOCKER_HOST`, and `skew-postgres` starts and removes the container only on that Docker: it refuses before any create or removal when Testcontainers would use another ([`skew-postgres.md`](skew-postgres.md#command-line)).
Once the server answers, the script prints `postgres <name> on <address>:5432, max_connections 1039`
and `test DSN postgres://postgres@<address>:5432/postgres?sslmode=disable`, the URL it gives the tests without the password.
Just before go test it prints `wal_lsn_before_go_test=<LSN>`, the server's `pg_current_wal_lsn()`.
Just after go test it prints `wal_lsn_after_go_test=<LSN>` and `wal_bytes_during_go_test=<n>`, the bytes between the two readings from `pg_wal_lsn_diff`.
The WAL position covers every database of the server, so it also counts the writes of a test database that the test dropped before it ended.
A reading that fails, that is no LSN, or after go test that is not one LSN, one space and a whole number, is `UNKNOWN (<reason>)` on its line.
A reading of the wrong form shows in its reason on one line, with the password replaced by `[redacted]` and then cut to 80 characters.
The script does not judge these readings itself:
the pass arm of the Bazel test requires a positive count ([the launcher's pass decision](daemon-dispatch-skew-live.md#the-pass-decision)).
The container is named `$DAEMON_DISPATCH_SKEW_PG_PREFIX-<random>`, the script passes the prefix as `--prefix`, and the default prefix is `daemon-dispatch-skew-<8 hexadecimal digits>`, new for each run, so two runs on one Docker do not see each other's container under their prefix.
For the current daemon fixture, tests that take a pooled NATS server need client and monitoring URLs, which the script passes on from the caller's environment.
`LEGION_TEST_NATS_URLS` and `LEGION_TEST_NATS_MONITOR_URLS` name comma-separated servers in the same order.
When both plural settings are empty, the fixture reads `LEGION_TEST_NATS_URL` and `LEGION_TEST_NATS_MONITOR_URL` instead.
Every server you name must be a disposable `nats-server`, 2.15.3 or later, with JetStream: each test that takes a pooled server deletes all of that server's streams.
[`README.md`](../../../README.md) says how to start such a server.
With neither pair set, those tests fail.
The examples above select some of them, so at a daemon commit with this fixture they need one of these pairs.
Tests that use embedded servers need neither pair.
A test of a published release needs `LEGION_TEST_NATS_IMAGE_HELPER`, outside Bazel an absolute path, and `TESTNATS_SERVER_<release>` ([A Go test that opens a NATS client](../../../docs/testing/a-go-test-that-opens-a-nats-client.md)).
The selected daemon commit determines which fixture each test uses.
The tests that run the real Oh My Pi skip without `LEGION_TEST_OMP`.
Unless the caller sets that variable, the script downloads the build from the daemon commit's `.omp-pin` and checks it against `ARG OMP_SHA256` in that commit's worker Dockerfile.

When `CC` names a `zig-cc.sh`, as it does under a Bazel target with the `cc` tool, the script writes a `cc/zig-cc` in its scratch directory that sets `LEGION_ZIG` to the Zig binary and runs that `zig-cc.sh`, and gives go test that program as `CC`.
The daemon test binary's `TestMain` runs `fixtureenv.Guard` (`packages/daemon/internal/fixtureenv/fixtureenv.go`), which unsets each `LEGION_` variable that is not `LEGION_TEST_*`, `LEGION_E2E*` or on its keep list, `LEGION_ZIG` among them.
Without the program, `testbuild`'s own `go build` in the test process compiles `runtime/cgo` with a `zig-cc.sh` that cannot find its Zig binary.
The script refuses, with exit status 3, a `zig-cc.sh` without `LEGION_ZIG`, a path that does not resolve, and a path with a single quote.
It also refuses, with exit status 3, a scratch directory whose path holds whitespace, a quote or a backslash, since Go splits and unquotes `CC`:
set `TMPDIR` to a plain path.

## The prebuilt form

`--test-binary <file>` and `--prebuilt-envoy <directory>` go together, in a local run only; `--job` refuses them.
`<file>` is the daemon's test binary, as `go test -c -race ./internal/daemon` builds it, and `<directory>` holds an executable `dispatch`, as the pinned `testbuild` package takes it from `LEGION_E2E_PREBUILT_ENVOY`.
The script makes the same worktrees, the same Postgres and the same WAL readings as above, and compiles no test: it builds only `skew-postgres`, and only when `SKEW_POSTGRES` is unset, which the Bazel target sets.
In the daemon worktree's `packages/daemon/internal/daemon`, with `LEGION_TEST_BUILD_BAZEL` unset, it runs `go tool test2json -t -p github.com/sjawhar/legion/daemon/internal/daemon` in command mode over a `bash -c` wrapper that runs the binary with `-test.v=test2json -test.paniconexit0 -test.timeout=<60 × count>m -test.count=<count> -test.run <pattern>` and writes the binary's exact exit status to `test-binary.exit` in the `--out` directory.
The binary's environment is that of go test above, with `GOROOT/bin` first on `PATH`, `PWD` the package directory, `LEGION_E2E_PREBUILT_ENVOY=<directory>`, `GOPROXY=off`, `GOTOOLCHAIN=local` and `GOFLAGS=-mod=readonly`.
In command mode the converter marks the package `fail` when the process fails, also after a framed `PASS`, as `go test -json` does.
The script reads the status back from that file, writes `UNKNOWN` there in its place when the wrapper wrote no whole number, and prints `test binary exited <status>; go tool test2json exited <n>`.
`--test2json <file>` goes with `--test-binary`: the script then runs `<file>`, an executable build of the SDK's `cmd/test2json`, in place of `go tool test2json`, and the line ends `test2json exited <n>`.
The SDK ships no prebuilt test2json, so `go tool test2json` builds one into the go command's build cache before it runs it.
The converter exits 1 for any failed child, so the script requires it to exit 0 exactly when the status is 0, and exits 3 otherwise.
The verdict takes the status that the wrapper wrote to `test-binary.exit`, never the converter's.
This is the test binary's result under test2json, not a go test verdict.

`--prebuilt-trees <directory>` goes with `--test-binary` and `--prebuilt-envoy`.
`<directory>` holds a directory `<commit>` for the daemon commit and for the Dispatch commit, each a checkout of that commit without its `.git` file, as [`make-daemon-dispatch-skew-repo.sh`](make-daemon-dispatch-skew-repo.md) writes it; the script refuses a directory that lacks either.
The script makes no worktree and writes nothing into either checkout: it runs the test binary in the daemon checkout and gives the Dispatch checkout as `LEGION_E2E_REPO_ROOT`, each in place, so each checkout can be read-only.
To find each checkout, the script takes the first regular file that `git ls-tree -r` lists for the commit, resolves that file under `<directory>/<commit>` with `realpath`, and requires its `git hash-object` to be the commit's blob.
The directory that holds the resolved file is the checkout, so a checkout that is a link, or a tree of links to each file as a Bazel sandbox gives it, runs from the directory that holds the files.
Then the script compares the checkout with its commit at each path where the daemon commit and the Dispatch commit differ, as `git diff-tree` lists them, with the `git status` comparison that the check of the `.sum` files below makes: the checkout must hold each such file of its commit with the commit's contents, and no such file that its commit lacks.
So the checkout of the other commit fails, also when the two commits share their first file, as the two pinned commits do.
A first file that cannot be read or is not its commit's, or a difference at one of those paths, makes the script exit 3 before it starts Oh My Pi or a container.
The script compares no other file of the checkout: the build action that wrote it checks each commit out from that commit's tree and counts its files and links ([`make-daemon-dispatch-skew-repo.sh`](make-daemon-dispatch-skew-repo.md)), and these checks only tell the two checkouts apart and find their files.
The check of the `.sum` files [below](#output-and-exit-status) reads each commit's tree into a scratch index with `git read-tree`, and compares the checkout with that index alone, with `core.fileMode=false`: the check compares the contents of each `.sum` file, not its mode, since a Bazel output is mode 0555.
It drops the column of `git status` that compares the index with `HEAD`, since the scratch repository's `HEAD` names no commit of either tree.

## A run in a build Job

`--job` requires `--out` and `TMPDIR`.
It runs the same tests through [`daemon-go-job.sh`](daemon-go-job.md), with `--race` and one `--step` for each count.
`--env LEGION_TEST_OMP=/opt/omp/bin/omp` names the Oh My Pi of the worker image, which is the build of that image's own `.omp-pin`.
A Job runs named top-level tests.
So the script turns a `--run` pattern into names with `go test -list` in a worktree of the daemon commit, and it refuses a pattern that holds `/`.
The Job checks out one commit, the daemon commit.
When the Dispatch commit is another commit, the script puts the whole tree of the Dispatch commit into that checkout as `.skew-dispatch/` through `--patch`, and `--env LEGION_E2E_REPO_ROOT=/scratch/src/.skew-dispatch` names it.
The patch copies each file that the daemon tree already holds (`git diff --find-copies-harder`) and carries the other files whole.
Before the Job starts, the script applies the patch to an index of the daemon commit.
It refuses the patch unless `.skew-dispatch/` then lists every mode, blob and path of the Dispatch commit.
The worker image holds no Docker, and the Job does not run a test whose every Bazel target needs Docker, an unprivileged user namespace or a service the Job lacks: it reports that test as CI only ([`daemon-go-job.sh`](daemon-go-job.md)).
The Job supplies the pool's NATS server.
A test of a published release runs on the Job's own image helper, which runs the nats-server the Job staged and refuses, by name, a request for any other release.

## The Bazel test

`//scripts/skew-live:daemon_dispatch_skew_live_test` and `//scripts/skew-live:daemon_dispatch_skew_live_failure_test` are small tests tagged `requires-docker`, each with a short timeout and a deadline of 60 s, which main's full run runs with the rest of `//...`.
Each runs this script once against a PostgreSQL in the isolated test Docker, with the daemon commit `a8d1243215896292303a83ca01ebe3213e20485f` and the Dispatch commit `05cdb479489f0cb6fca2362c549173e3d85161d2`:
the first with one named database test, which must pass, and the second with a selector that matches no test, which the script must reject.
The two commits are the build targets `//scripts/skew-live:daemon-pack` and `//scripts/skew-live:dispatch-pack`, which fetch each commit by its ID from GitHub, and `//scripts/skew-live:skew-repo` checks each out into a directory for `--prebuilt-trees`.
The launcher records the memory and CPU limits of its container's cgroup with no verdict.
These pages describe the parts of the test:

- [`daemon-dispatch-skew-live.sh`](daemon-dispatch-skew-live.md), the target's launcher, which checks the two prebuilt binaries against their build records, runs the arm that `SKEW_LIVE_ARM` names, checks what the arm leaves behind and keeps the evidence.

- [`daemon-dispatch-skew-build.sh`](daemon-dispatch-skew-build.md), which builds one pack's binary, the daemon's test binary or Dispatch, offline in a `SkewGoBuild` action and writes its build record.

- [`skew-postgres`](skew-postgres.md), the Go program that starts the script's Postgres through Testcontainers, checks its limits, reads the server without `docker exec`, and takes the final evidence before it removes the container.

- [`fetch-daemon-dispatch-skew-pack.sh`](fetch-daemon-dispatch-skew-pack.md), which fetches one pinned commit and the Go modules it pins.

- [`make-daemon-dispatch-skew-pack.sh`](make-daemon-dispatch-skew-pack.md), which makes a pack of one commit and its tree.

- [`import-daemon-dispatch-skew-pack.sh`](import-daemon-dispatch-skew-pack.md), which checks such a pack and imports its commit into a scratch repository.

- [`make-daemon-dispatch-skew-repo.sh`](make-daemon-dispatch-skew-repo.md), which imports both packs and checks out each commit in a build action.

- [`daemon-dispatch-skew-event.jq`](daemon-dispatch-skew-event.md), which selects the named test's passing event from the test binary's events under test2json.

- [`daemon-dispatch-skew-pack-module-files.sh`](daemon-dispatch-skew-pack-module-files.md), which takes the module files of a pack's commit, from which the fetch script downloads the Go modules that the commit pins.

- [`daemon-dispatch-skew-go-failures.sh`](daemon-dispatch-skew-go-failures.md), which writes each arm's record of failed tests, builds and packages.

## Output and exit status

While the tests run, the script prints go test's result lines, the package's own output and the whole output of each failed test.
Then it prints a `RESULT <name> FAIL|SKIP|MISSING pass=<p>/<count> fail=<f> skip=<s>` line for each test that did not pass every run, a `SUMMARY` line, and a last line `SKEW PASS` or `SKEW FAIL`.
A failed or skipped test prevents a passing run.
So do a test that ran fewer times than `--count`, a nonzero go test exit, and a run in which no test reported a result (`SUMMARY UNKNOWN`).
In a local run, once go test has ended, the script writes go test's own exit status, a whole number and a newline, to `go-test.exit` in `--out`, before its verdict, and prints `go test exited <n>` for people;
a program that judges the run reads the file, since the log also holds whatever the tests printed.
In the prebuilt form the file is `test-binary.exit`, with the test binary's own exit status or `UNKNOWN`, and the line is `test binary exited <status>; go tool test2json exited <n>`, or `test2json exited <n>` with `--test2json`.
In a local run, after go test, the script lists each `.sum` file that go test changed or added in either tree, with `git status --untracked-files=all --ignored=matching`, so neither the repository's settings nor a `.gitignore` hides one.
In a workspace, go adds the sum of a module that no `go.sum` or `go.work.sum` of the build pins to `go.work.sum`, even with `-mod=readonly`, so such a file means a build read a module that its own commit does not pin, and no verdict on the tests holds.
The script then prints `daemon-dispatch-skew: go test changed these sums files, so a build read a module that its own commit does not pin:` and each file as `<daemon|dispatch>: <status> <path>`, and exits 3 with `SKEW FAIL (exit 3)`, not the exit 1 of a run whose tests failed.
`//scripts:daemon_dispatch_skew_test` runs it with a fake go that adds `go.work.sum` to the Dispatch worktree, once hidden by `status.showUntrackedFiles=no` and once by `.git/info/exclude`.
A group run also fails any enumerated member that never reported a result.
A local `--run` regex has no expected-name list, so it cannot detect a wholly absent test when other matching tests report results.
A Job enumerates top-level names even for `--run` and uses `daemon-go-job.sh`'s verdict, including its missing-test and skip rules.
Skipped or CI-only/not-run Job tests also prevent `SKEW PASS`.
If there is no ordinary failure, `daemon-go-job.sh` returns 4 for skips or not-run tests, and the skew script maps 4 to exit status 3.
A failed or missing test or a nonzero Go exit makes the Job return 1, even when other tests skip or do not run; the skew script also exits 1.
The script exits 0 on `SKEW PASS` and 1 on a failed run, including a local compile failure or a local run that reports no result.
It exits 2 on invalid input, and 3 when it reports a setup or log-collection failure, a `.sum` file that go test changed, or a Job skip verdict.
An `--out` that `find` cannot list is UNKNOWN and exits 3, as does a scratch directory whose real path cannot be resolved, which the script then removes by the path that `mktemp` gave.
At exit, also after a failure or a signal, it removes the container by its name with `skew-postgres remove`, then each worktree that it made, by its exact path; in the prebuilt form it made none, and it removes no checkout of `--prebuilt-trees`.
A removal that fails, and a worktree registry that git cannot read at exit, which is UNKNOWN, make a run that had not failed exit 3;
a run that had already failed keeps its exit status, and the cleanup still runs each later step.
It then searches `--out` for the password:
a match fails the run with exit status 3 and names each file that holds it, and a search that fails is UNKNOWN and also exits 3,
also when the run had already failed, so that a leaked password is never read as an ordinary failed run.
Last, it removes its scratch directory, and a removal that fails is named and handled as the other removals.
The cleanup ignores SIGINT, SIGTERM and SIGHUP.
SIGINT, SIGTERM and SIGHUP end the run with status 130, 143 and 129 through that cleanup, and each of their traps first ignores all three signals and only then exits.
So a second signal that comes before the cleanup starts does not run a second `exit` that would end the cleanup at once.

## Step times

When a step ends, the script prints `daemon-dispatch-skew: step <label> <UTC time to the millisecond>`, or `UNKNOWN (date exited <n>)` in place of a time that `date` cannot give.
The labels, in order, are `local-start`, once the arguments are checked;
`worktrees-start` and `worktrees-done`, around the two worktrees, or in the prebuilt form around the check of the two checkouts;
`omp-done`, once Oh My Pi is found or downloaded;
`pg-started`, once `skew-postgres start` has returned;
`wal-before-done`, after the connection check and the first WAL reading;
`tests-done`, once the tests have ended;
`cleanup-start` and `cleanup-done`, around the cleanup at exit, before its last `SKEW FAIL (exit <n>)` line;
and inside the cleanup, `pg-removed`, once `skew-postgres remove` has returned, when the run started a container, and `worktrees-removed`, once the worktrees that git lists are removed, when it lists any.
The prebuilt form makes no worktree, so it prints no `worktrees-removed`.
A run in a build Job, and a run that refuses its arguments, prints only `cleanup-start` and `cleanup-done`.
[The launcher](daemon-dispatch-skew-live.md#step-times) passes each of these lines on to its test log and its `timing.txt` as the script prints it.
`//scripts:daemon_dispatch_skew_test` checks that a passing group run prints the eleven lines in that order, with times in order, and that the prebuilt form with `--prebuilt-trees` prints the ten lines without `worktrees-removed`.

## Selector regression fixture

`bash scripts/daemon-dispatch-skew.test.sh` runs the real script against historical and current refs in a scratch Git repository.
It controls Go, service, Oh My Pi and Job execution boundaries without building packages, starting services or submitting Jobs.
It checks exact group selection, current-ref refusals, a remote `DOCKER_HOST`, that `skew-postgres` gets the current Docker context's endpoint as `DOCKER_HOST` for the start and the removal when none is set, explicit regex selection and missing, skipped, failed and incomplete results.
It checks that `go-test.exit` holds go test's exit status: 0 for a passing run and for a run with no test, 1 for a go that exits 1 after passing test events, and 1 for a go that prints the text line `go test exited 0` and then exits 1 with no event.
It runs `failure_arm_rejected` of [`daemon-dispatch-skew-live-go.sh`](daemon-dispatch-skew-live.md#the-pass-decision) on the files of three runs whose selector matches no test: it accepts the run in which go reported no test and exited 0, and refuses the go that printed `go test exited 0` and exited 1, and a go whose one test skipped, whose package output printed `SUMMARY UNKNOWN: no test reported a result` and `SKEW FAIL`, and which exited 0.
It runs the prebuilt form with a stand-in test binary that writes test2json's framing and its own environment, under the real `go tool test2json`.
For a binary whose named test passes, it checks `SKEW PASS`, a `test-binary.exit` of 0, the line `test binary exited 0; go tool test2json exited 0`, the verdict row, the daemon package directory, the prebuilt Dispatch, no `LEGION_TEST_BUILD_BAZEL`, `GOPROXY=off`, and the `-test.` flags with the selector.
For a binary that matches no test, it checks `SUMMARY UNKNOWN`, `SKEW FAIL`, a `test-binary.exit` of 0, and that `failure_arm_rejected` with the name `test-binary` accepts the run.
For a binary that prints a passing test and `PASS` and then exits 7, it checks a `test-binary.exit` of 7, the line `test binary exited 7; go tool test2json exited 1`, `SKEW FAIL`, a package `fail` event, a `FAILED package` line from the failure recorder, and a refusal that names `the test binary exited 7, not 0`.
As a control, a copy of the script that takes the status from the converter writes 1 for that binary, not 7.
It also checks that `--job` refuses the prebuilt form and that `--test-binary` needs `--prebuilt-envoy`.
With `--prebuilt-trees`, it runs the prebuilt form on two checkouts of the fixture's two commits, each with a file that the commit lacks, made read-only as Bazel makes its outputs.
A binary whose named test passes gets `SKEW PASS`, runs in the package directory of the daemon checkout, and finds the file of the Dispatch checkout in `LEGION_E2E_REPO_ROOT`; the script runs no `git worktree` and no `tar`, and both checkouts keep their names, modes and contents.
With a tree of links to each file of the two checkouts, the binary runs in the directory that holds the files.
In a repository whose `HEAD` names no commit, as the launcher's scratch repository, the passing binary still gets `SKEW PASS` and the script names no `.sum` file; as a control, a copy that keeps the lines of `git status` that compare the index with `HEAD` fails it with exit status 3 and names the `go.sum` of both checkouts.
A binary that changes the tracked `packages/envoy/go.sum` of a writable Dispatch checkout fails with exit status 3, and the script names that file alone as `dispatch:  M packages/envoy/go.sum`, and so does a Dispatch checkout whose `go.sum` differs from its commit.
As controls, the passing binary fails with exit status 3 under a copy of the script that reads no tree into the scratch index, which names the Dispatch `go.sum` as untracked;
under a copy without `core.fileMode=false`, which names the read-only Dispatch `go.sum` as changed;
and under a copy whose cleanup takes the two checkouts for worktrees, which names each as a path where git lists no worktree.
A daemon checkout that holds the Dispatch commit's files fails with exit status 3 and names the file that is not the daemon commit's, and a Dispatch checkout that cannot be read fails with exit status 3 and stays in place; neither runs the test binary.
The test also checks that `--prebuilt-trees` needs `--test-binary`, that a path that is no directory is refused, and that a directory that lacks the Dispatch commit's checkout is refused before any external command.
With `--test2json` naming a wrapper that records its arguments and runs the build of `//bazel/go:test2json`, the passing binary gets `SKEW PASS`, the line `test binary exited 0; test2json exited 0` and its verdict row, and the wrapper records `-t -p github.com/sjawhar/legion/daemon/internal/daemon`;
the binary that exits 7 gets a `test-binary.exit` of 7 and the line `test binary exited 7; test2json exited 1`.
`--test2json` without `--test-binary`, and a path that is no executable file, are refused before any external command.
A stand-in `skew-postgres` records its arguments and environment.
The test requires the pinned image by its digest, or the local tag of `SKEW_PG_TAG` with the digest as `--pin`, a container name under the prefix, exactly the six server settings with `max_connections=1039`, the env file `postgres.env` with mode 0600 and the one key `POSTGRES_PASSWORD`, the evidence and private directories, and `TESTCONTAINERS_RYUK_DISABLED=true` for the start and the removal although the caller set `false`.
A copy of the script that starts its Postgres with `max_connections=100` fails the check of the server settings.
It checks that a relative `SKEW_POSTGRES` is refused before any external command, and that without `SKEW_POSTGRES` the script builds the program in `packages/envoy` and runs the program it built.
The test fails when any argument of any stand-in command holds the password.
It checks that `psql` gets the password through `PGPASSWORD`, that the four test database URLs carry it, and that two runs use different passwords.
It checks that a failing test that prints its database URL with the password reaches the output and the files under `--out` with the password redacted, that a `psql` diagnostic that holds the password reaches the output redacted, and that a file under `--out` that holds the password fails the run with exit status 3 and is named.
It checks that with `CC` set to a copy of `bazel/tools/zig-cc.sh`, go test's `CC` still runs the Zig binary when `LEGION_ZIG` is unset, that a `zig-cc.sh` without `LEGION_ZIG` stops the run before any external command, and that a space in the scratch path stops it too.
Through a copy of `sed`, `grep` and each other command that records its arguments, it checks that `sed` redacts with `-f` and `grep` scans with `-f`, and that no argument of any command holds the password.
It checks that `bash -x` prints only the first two lines of the trace and no copy of the password.
The stand-in `psql` answers the WAL queries.
The test checks the order `psql`, `psql`, go, `psql`, both readings and the byte count, and the lines for a count of 0, a reading that fails, a reading that is no LSN, a reading after go test that fails, one that is not an LSN and a byte count, and a reading before and one after go test that hold the password, which the lines show as `[redacted]`.
A successful reply that begins with `UNKNOWN` and holds the password is data too: before and after go test, the lines show it as not an LSN, with the password as `[redacted]`.
A stand-in `timeout` records each deadline, so the test checks the bound of each `skew-postgres` and `psql` call and that every one of them runs under `timeout --foreground -k`.
With each call made to hang in turn, `skew-postgres start`, `psql`, `docker context inspect` and `skew-postgres remove`, the stand-in shortens the bound to 1 s, and each hung call fails the run by name.
A start that fails its checks and a start that prints no address fail the run by name, and the container is still removed;
a removal that fails makes the run exit 3 with `SKEW FAIL (exit 3)`.
It also checks an `--out` that `find` cannot list, an `--out` that holds a file, a worktree registry that git cannot read at exit, and a scratch path that does not resolve.
In the mode `term-burst`, the stand-in `skew-postgres start` starts a process that, once the script has reaped the call's `timeout`, sends 200 TERMs to the script alone;
the run must exit 143 and end with `SKEW FAIL (exit 143)`, and the cleanup must remove the container, both worktrees and the scratch files.
Bazel runs it as `//scripts:daemon_dispatch_skew_test`.
