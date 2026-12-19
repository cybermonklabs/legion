# daemon-go-job.sh

Run named Go tests in a build Job on a checkout of a commit.
The Job starts PostgreSQL 18 and, unless `--no-nats` is set, a NATS server with JetStream.
CI's Bazel targets with `services = ["postgres"]`, which hold these packages' tests, run on `//bazel/postgres:server`: `bazel/postgres/pg_server.sh` on the Bazel-pinned PostgreSQL 18.7.
The Job runs `.github/workflows/ci.yaml`'s Postgres service image beside the tests instead, with that server's settings: the command line that `.github/scripts/postgres-service-settings.sh --command` prints, the `en_US.utf8` locale the image makes its database with, and the password verifier at one SCRAM iteration.
It also has the service's password and a 1 GiB `/dev/shm`.
Two differences remain:

- The image is PostgreSQL 18.6, not 18.7.

- The sidecars keep dynamic shared memory in `/dev/shm` (`posix`), where `pg_server.sh` sets `dynamic_shared_memory_type=mmap`.

Before the first step, the Job reads each setting back and checks that the role is a superuser.
A setting with another value stops the Job before any verdict.
The Job records the settings and the database's locale in `run.json`.
The Job exports the database URL that `ci.yaml` exports as `LEGION_TEST_PG_DSN`, `DISPATCH_TEST_DATABASE_URL`, `BROKER_TEST_DATABASE_URL`, and `LEGION_E2E_PG_DSN`.
The Job also runs CI's pg_stat server, `//bazel/postgres:server_pg_stat`: the same settings plus the arguments that target adds in `bazel/postgres/BUILD.bazel`, on port 5433, exported as `DISPATCH_PG_STAT_DATABASE_URL`.
A step runs on the server that CI runs its tests on.
A test runs on the pg_stat server where a `go_test_part` target of its package's `BUILD.bazel` at the commit sets `DISPATCH_TEST_DATABASE_URL_FROM` to `DISPATCH_PG_STAT_DATABASE_URL` and names the test in its `-test.run` list, as `api_pg_stat_test` does.
The client splits a step that names tests of both servers into two steps, the pg_stat tests second, and `config.json` marks such a step with `"database": "pg_stat"`.
The client refuses a step when such a target names no list it can read.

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
The runner owns `LEGION_TEST_PG_DSN`, `LEGION_E2E_PG_DSN`, `LEGION_GO_JOB_ARTIFACTS`, `LEGION_TEST_NATS_URL` and `LEGION_TEST_NATS_MONITOR_URL`; `--env` refuses those names.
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
The client prints `RESULT <name> pass|fail|skip|missing packages=<packages>` for each name and a final `VERDICT pass|fail`.
The runner reads the top-level test events from `go test -json`.
For each name, it reports the worst result among packages that emitted an event: fail, then skip, then pass.
A name that appears in no listed package is missing.
The package list names the packages that emitted a result for that name.
A nonzero Go exit makes the overall verdict fail even if every named test emitted a pass.
The client waits for the Job to complete before it reports the final failed-pod count.
The client prints the final failed-pod count and records it in `run.json`.
The Job counts disruptions and retries them within its backoff limit.
A nonzero test-container exit that is not a disruption fails the Job without retry.
The client prints the failed Job's reason and message and exits 3.
The client checks the artifact archive's stored size before download and its local size before extraction.
It refuses an archive larger than 1 GiB.
The client exits 0 for a passing verdict, 1 for a failed verdict, 2 for invalid input, and 3 when the Job cannot provide evidence.
