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
In place of the test names, `@<file>` names a file of top-level test names, one per line.
A list over 128 KiB needs the file, because the kernel refuses any one argument over 128 KiB.
The directory is relative to the repository root.
The checkout is a full clone with `origin/main` available.

`--race` enables the Go race detector; it is off by default.
The runner enables cgo for Go tests.
When NATS is enabled, the runner passes `-p 1` to each Go test step because packages share one server.
`go test` passes the `-run` pattern to each test binary as one argument, so a step whose pattern would pass 100,000 bytes runs as several `go test` commands, each with a part of its names.
The step's exit code is the first nonzero exit code of those commands.
`--patch <file>` applies a patch to the selected commit before the tests.
`--env LEGION_NAME=value` exports a value to each step and records it in `run.json`.
Do not pass credentials through `--env`.
The values are stored in the Job specification, the bucket's `config.json` and `run.json`, and the output directory's `job.yaml`, `config.json` and `run.json`.
The runner owns `LEGION_TESTPG_DIR`, `LEGION_TEST_PG_DSN`, `LEGION_GO_JOB_ARTIFACTS`, `LEGION_TEST_NATS_URL` and `LEGION_TEST_NATS_MONITOR_URL`; `--env` refuses those names.
Tests may write files to `LEGION_GO_JOB_ARTIFACTS` for collection.
`--image` selects a worker image by digest.
`--timeout` sets the Go test timeout for each run of a package's test binary (default `60m`).
`--deadline` sets the Job deadline in seconds (default `7200`).
The client waits at most the Job deadline plus `LEGION_DAEMON_GO_JOB_WAIT_SLACK` seconds, including queue time.
The slack defaults to 3600 seconds.
`--cpu` and `--memory` set requests and limits (defaults `8` and `32Gi`).
`--session` and `--session-title` identify the session on the Job.
The session defaults to `OMP_SESSION_ID`, and the title defaults to the session title reported by Envoy.
When Envoy cannot report the title, the Job uses `Daemon Go test Job`.
`--dry-run` renders and server-validates the Job without creating it.
It uploads nothing, so its manifest names the generation of `config.json` as `none`.
`--no-skips` makes a skipped test fail the verdict, for a run whose every named test must run.

`--out` must name a new or empty directory.
The output directory holds the Job manifest, `config.json`, `run.json`, `step-<n>.log`, `step-<n>.stderr.log`, `verdict.tsv`, and `artifacts/`.
`config.json` is the run configuration: the steps, the environment and the options.
The client uploads it, and the manifest carries only its generation and SHA-256, which the Job checks after it fetches the file.
The same run data, except the manifest, is copied to the bucket.
The client prints `RESULT <name> pass|fail|skip|missing packages=<packages>` for each name.
The runner reads the top-level test events from `go test -json`.
For each name, it reports the worst result among packages that emitted an event: fail, then skip, then pass.
A name that appears in no listed package is missing.
The package list names the packages that emitted a result for that name.
For a skip, `verdict.tsv` also holds what the test said in the packages where it skipped: its last five output lines there, the `t.Skip` message among them, or `no message`.
The client prints `SKIPPED <name> packages=<packages>: <message>` for each skipped name, then one final verdict:

- `VERDICT pass` when every named test passed and none skipped.

- `VERDICT skipped: <n> skipped, none failed` when some skipped and none failed or went missing; with `--no-skips` this is `VERDICT fail: <n> skipped under --no-skips`.

- `VERDICT fail` when a named test failed or is missing, or a `go test` command exited nonzero, even if every named test emitted a pass.

- `VERDICT unknown: no requested test ran to a result` when every named test is missing, so the run judged nothing.

The client waits for the Job to complete before it reports the final failed-pod count.
The client prints the final failed-pod count and records it in `run.json`.
The Job counts disruptions and retries them within its backoff limit.
A nonzero test-container exit that is not a disruption fails the Job without retry.
The client prints the failed Job's reason and message and exits 3.
The client checks the artifact archive's stored size before download and its local size before extraction.
It refuses an archive larger than 1 GiB.
The client exits 0 for `VERDICT pass` and for `VERDICT skipped` without `--no-skips`, 1 for `VERDICT fail`, 2 for invalid input, and 3 for `VERDICT unknown` or when the Job cannot provide evidence.
