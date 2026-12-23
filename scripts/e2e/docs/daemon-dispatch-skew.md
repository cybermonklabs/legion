# daemon-dispatch-skew.sh

Run the Go tests of `packages/daemon/internal/daemon` at one commit against a Dispatch built from another commit.
The daemon's own tests then show whether a daemon of one commit works beside a Dispatch of the other.

```sh
scripts/e2e/daemon-dispatch-skew.sh --daemon-ref origin/main --dispatch-ref <commit> --group 1
scripts/e2e/daemon-dispatch-skew.sh --daemon-ref <tag> --dispatch-ref origin/main --run 'ScratchDispatch'
```

`--group <n>` runs `GROUPS[n-1]` of the daemon commit's `internal/daemon/test_groups.bzl` as `^(A|B|...)$`, the pattern that Bazel's `anchored()` gives `daemon_group<n>_test`.
The script reads that list with Python's `ast.literal_eval`.
`--run <regex>` gives a `go test -run` pattern instead.
Give exactly one of the two.
`--count <n>` runs each test `n` times; the default is 1.
`--out <dir>` keeps the logs in a new or empty directory: `go-test.json`, `go-test.stderr.log` and `verdict.tsv` for a local run, and the files of `daemon-go-job.sh` for a Job.

## A local run

The script makes a git worktree of each commit in a `mktemp -d` directory.
In the `packages/daemon` of the daemon worktree it runs `go test ./internal/daemon -race -count=<n> -run <regex>`.
`LEGION_E2E_REPO_ROOT` names the Dispatch worktree, so `testbuild` builds every Envoy command that the tests start from the `packages/envoy` of that worktree (`RootEnv` in `packages/daemon/internal/testbuild/testbuild.go`).
The daemon's test binary compiles against the `packages/envoy` of its own worktree, through `go.work` and the daemon module's `replace`.

It needs git, go, python3, psql, curl and a Docker that shares this machine's network, such as a rootful Docker on this Linux machine.
It starts its own PostgreSQL from CI's pgvector-textsearch image, with the settings and the `/dev/shm` of CI's Postgres service.
The container publishes no port ([A container a test starts publishes no host port that Docker chooses](../../../docs/testing/a-container-a-test-starts-publishes-no-host-port-that-docker-chooses.md#a-container-a-test-starts-publishes-no-host-port-that-docker-chooses)):
the script names the server at its address on Docker's bridge network, port 5432, in `LEGION_TEST_PG_DSN`, `DISPATCH_TEST_DATABASE_URL`, `BROKER_TEST_DATABASE_URL` and `LEGION_E2E_PG_DSN`, as the test legs of `ci.yaml` name theirs.
A `DOCKER_HOST`, or with none set the current Docker context's endpoint, that is not a local socket, a context whose endpoint cannot be read, or an address there that `psql` cannot reach, fails the run by name before any test starts; a build Job (`--job`, below) needs none of them.
The container is named `$DAEMON_DISPATCH_SKEW_PG_PREFIX-<random>`, and the default prefix is `daemon-dispatch-skew`.
The tests' `testnats` starts NATS containers of its own, as under Bazel, unless `LEGION_TEST_NATS_URL` and `LEGION_TEST_NATS_MONITOR_URL` name a server.
The tests that run the real Oh My Pi skip without `LEGION_TEST_OMP`, and CI names the build that the commit's `.omp-pin` pins.
Unless the caller's `LEGION_TEST_OMP` names an Oh My Pi, the script downloads that build for the daemon commit as [`.github/actions/install-omp`](../../../.github/actions/install-omp/action.yml) does, held to `ARG OMP_SHA256` of `packages/daemon/docker/worker.Dockerfile`.

## A run in a build Job

`--job`, which needs `--out`, runs the same tests through [`daemon-go-job.sh`](daemon-go-job.md), with `--race` and one `--step` for each count.
`--env LEGION_TEST_OMP=/opt/omp/bin/omp` names the Oh My Pi of the worker image, which is the build of that image's own `.omp-pin`.
A Job runs named top-level tests.
So the script turns a `--run` pattern into names with `go test -list` in a worktree of the daemon commit, and it refuses a pattern that holds `/`.
The Job checks out one commit, the daemon commit.
When the Dispatch commit is another commit, the script puts the whole tree of the Dispatch commit into that checkout as `.skew-dispatch/` through `--patch`, and `--env LEGION_E2E_REPO_ROOT=/scratch/src/.skew-dispatch` names it.
The patch copies each file that the daemon tree already holds (`git diff --find-copies-harder`) and carries the other files whole.
Before the Job starts, the script applies the patch to an index of the daemon commit.
It refuses the patch unless `.skew-dispatch/` then lists every mode, blob and path of the Dispatch commit.
The worker image holds no Docker, so a test that starts a NATS container of its own through `testnats` fails in a Job with `exec: "docker": executable file not found in $PATH`, whatever the two commits are.
Group 1 holds two such tests, `TestDaemonPermissionsOnRealServers` and `TestTheWorkflowConnectsAsTheNatsSeedTheDaemonResolved`, so `--job --group 1` always ends `SKEW FAIL`.
Run such a group locally, or name the group's other tests with `--run`.

## Output and exit status

While the tests run, the script prints go test's result lines, the package's own output and the whole output of each failed test.
Then it prints a `RESULT <name> FAIL|SKIP|MISSING pass=<p>/<count> fail=<f> skip=<s>` line for each test that did not pass every run, a `SUMMARY` line, and a last line `SKEW PASS` or `SKEW FAIL`.
A failed or skipped test fails the run.
So do a test that ran fewer times than `--count`, a name of the group that never ran, a nonzero go test exit, and a run in which no test reported a result (`SUMMARY UNKNOWN`).
A Job's verdict is the verdict of `daemon-go-job.sh`, which also fails a skipped or missing test.
The script exits 0 on `SKEW PASS`, 1 on a failed run, 2 on invalid input and 3 when it could not run the tests.
At exit, also after a failure or a signal, it removes both worktrees by their exact paths and the container by its name.
