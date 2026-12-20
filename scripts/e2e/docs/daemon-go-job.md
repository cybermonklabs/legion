# daemon-go-job.sh

Run named Go tests in a build Job on a checkout of a commit.
The Job starts PostgreSQL 18 and, unless `--no-nats` is set, a NATS server with JetStream.
The PostgreSQL server has the extensions installed by `legion-testpg`.
The test role is a superuser.
The server allows at most 1,055 connections and 10 prepared transactions.
The Job checks these values and records them in `run.json`.
The Job exports its PostgreSQL URL as `LEGION_TEST_PG_DSN`, `DISPATCH_TEST_DATABASE_URL`, and `BROKER_TEST_DATABASE_URL`, as the daemon and Envoy tests expect.

`LEGION_BUILD_JOB_SETTINGS` names an untracked JSON file with `bucket`, `labelDomain`, `managerKubeconfig`, `nodeSelector`, `owner` and `project`.
The optional `namespace` defaults to `builds`.
The bucket holds Job inputs and output, and the kubeconfig names the MultiKueue manager.

```sh
scripts/e2e/daemon-go-job.sh --ref HEAD \
  --step 'packages/daemon:./internal/intake:TestAFreshConsumerStartsAtTheNextMessage' \
  --out /path/to/evidence
```

Repeat `--step` to run steps in order in one pod.
Each step is `<module directory>:<comma-separated packages>:<comma-separated top-level test names>`.
One step is one argument, which Linux caps at 128 KiB, so a package with more test names than fit splits across several steps.
The directory is relative to the repository root.
The checkout is a full clone with `origin/main` available.

`--race` enables the Go race detector; it is off by default.
The runner enables cgo for Go tests.
When NATS is enabled, the runner passes `-p 1` to each Go test step because packages share one server.
`--patch <file>` applies a patch to the selected commit before the tests.
`--env LEGION_NAME=value` exports a value to each step and records it in `run.json`.
Do not pass credentials through `--env`.
The values are stored in the Job specification, the bucket's input `config.json` and `run.json`, and the output directory's `job.yaml`, `config.json` and `run.json`.
The runner owns `LEGION_TESTPG_DIR`, `LEGION_TEST_PG_DSN`, `LEGION_GO_JOB_ARTIFACTS`, `LEGION_TEST_NATS_URL` and `LEGION_TEST_NATS_MONITOR_URL`; `--env` refuses those names.
Tests may write files to `LEGION_GO_JOB_ARTIFACTS` for collection.
`--image` selects a worker image by digest.
`--timeout` sets the Go test timeout for each package's test binary (default `60m`).
`--deadline` sets the Job deadline in seconds (default `7200`).
The client waits at most the Job deadline plus `LEGION_DAEMON_GO_JOB_WAIT_SLACK` seconds, including queue time.
The slack defaults to 3600 seconds.
`--cpu` and `--memory` set requests and limits (defaults `8` and `32Gi`).
`--session` and `--session-title` identify the session on the Job.
The session defaults to `OMP_SESSION_ID`, and the title defaults to the session title reported by Envoy.
When Envoy cannot report the title, the Job uses `Daemon Go test Job`.
`--dry-run` renders and server-validates the Job without creating it.

`--out` must name a new or empty directory.
The output directory holds the Job manifest, `config.json` (the configuration the Job reads), `run.json`, `step-<n>.log`, `step-<n>.stderr.log`, `verdict.tsv`, and `artifacts/`.
The same run data, except the manifest, is copied to the bucket.
The client prints `RESULT <name> pass|fail|skip|missing|unknown packages=<packages>` for each name and a final `VERDICT pass|fail|unknown`.
The runner reads the test events from `go test -json`, each subtest's among them.
For each name, it reports the worst result among packages where the test itself emitted one: fail, then skip, then pass.
Go reports a test that passed when every one of its subtests skipped; the runner counts it a skip, at every depth, so a subtest whose own subtests all skipped is a skipped subtest of its parent.
A failing subtest still fails the test, and one passing subtest still makes it a pass.
A name that appears in no listed package is missing.
The package list names the packages that emitted a result for that name.
A nonzero Go exit makes the overall verdict fail even if every named test emitted a pass.
A `fail` or `missing` name fails the verdict.
A `skip` name is a test that skipped itself, or whose every subtest skipped, as the module's tests do where a prerequisite is missing (a real Oh My Pi, Docker, sudo): it is never a pass and never a failure.
Before its `RESULT` line the client prints `<name> skipped here: <lines>`: every line the test and its subtests printed in its step's log, in each package of the step, less `go test`'s own run and result lines.
The verdict is `pass` when no name failed or is unknown and at least one passed, and `unknown` when no name failed but some are unknown or none passed.

A test that reaches the NATS image helper starts a nats-server container through Docker, which the Job has none of.
When `LEGION_TEST_NATS_IMAGE_HELPER` is unset or empty, and the step's module holds `internal/testnats/cmd/imagehelpertests`, the runner runs that command in the module over the step's packages.
The command reads from the code which top-level tests reach the helper's client: its doc says how.
The runner runs the step without those tests (`go test -skip`), and prints `<name> not run here: needs the Docker image helper; CI runs it` for each.
Each is `unknown`, with the packages that hold it: neither passed nor failed.
The client prints the same line before its `RESULT` line.
A command that cannot read the module ends the Job with no verdict.
A REF whose module holds no such command runs every requested test.

The client waits for the Job to complete before it reports the final failed-pod count.
The client prints the final failed-pod count and records it in `run.json`.
The Job counts disruptions and retries them within its backoff limit.
A nonzero test-container exit that is not a disruption fails the Job without retry.
The client prints the failed Job's reason and message and exits 3.
The client checks the artifact archive's stored size before download and its local size before extraction.
It refuses an archive larger than 1 GiB.
The client exits 0 for a passing verdict, 1 for a failed verdict, 2 for invalid input, 3 when the Job cannot provide evidence, and 4 when no test failed but some are unknown or every test skipped.
