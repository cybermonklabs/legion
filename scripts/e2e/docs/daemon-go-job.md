# daemon-go-job.sh

Run named Go tests or shell commands in a build Job on a checkout of a commit.
The Job starts PostgreSQL 18 and, unless `--no-nats` is set, a NATS server with JetStream.
The PostgreSQL server has the extensions installed by `legion-testpg`.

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
The directory is relative to the repository root.
Use `-` as the test names to run every test in the named packages and judge the step by `go test`'s exit status.
Its result is named `package-<step number>`.
Use `--command '<shell command>'` to run a command in the checkout with the same environment as the Go tests.
Repeat it or mix it with `--step`; the Job runs both in the given order.
The checkout is a full clone with `origin/main` available.
The command's exit status decides its result, named `command-<step number>`.

`--race` enables the Go race detector; it is off by default.
The runner enables cgo for Go tests.
When NATS is enabled, the runner passes `-p 1` to each Go test step because packages share one server.
A shell command that runs Go tests against that server must pass `-p 1` itself.
`--patch <file>` applies a patch to the selected commit before the tests.
`--env LEGION_NAME=value` exports a value to each step and records it in `run.json`.
The runner owns `LEGION_TESTPG_DIR`, `LEGION_TEST_PG_DSN`, `LEGION_GO_JOB_ARTIFACTS`, `LEGION_TEST_NATS_URL` and `LEGION_TEST_NATS_MONITOR_URL`; `--env` refuses those names.
Tests may write files to `LEGION_GO_JOB_ARTIFACTS` for collection.
`--image` selects a worker image by digest; `--timeout` sets the per-step timeout (default `60m`), and `--deadline` sets the Job deadline in seconds (default `7200`).
`--cpu` and `--memory` set requests and limits (defaults `8` and `32Gi`).
`--session` and `--session-title` identify the session on the Job.
The session defaults to `OMP_SESSION_ID`, and the title defaults to the session title reported by Envoy.
When Envoy cannot report the title, the Job uses `Daemon Go test Job`.
`--dry-run` renders and server-validates the Job without creating it.

`--out` must name a new or empty directory.
The output directory holds the Job manifest, `run.json`, `step-<n>.log`, `verdict.tsv`, and `artifacts/`.
The same run data, except the manifest, is copied to the bucket.
The client prints `RESULT <name> pass|fail|skip|missing` for each name and a final `VERDICT pass|fail`.
A name passes only when its top-level pass line appears and its step exits successfully.
The client exits 0 for a passing verdict, 1 for a failed verdict, 2 for invalid input, and 3 when the Job cannot provide evidence.
