# daemon-go-job.sh

Run named Go tests in a build Job on a checkout of a commit.
The Job starts PostgreSQL 18 and, unless `--no-nats` is set, a NATS server with JetStream.
The PostgreSQL server has the extensions installed by `legion-testpg`.
The test role is a superuser.
The server allows at most 1,055 connections and 10 prepared transactions.
The Job checks these values and records them in `run.json`.
The Job exports its PostgreSQL URL as `LEGION_TEST_PG_DSN`, `DISPATCH_TEST_DATABASE_URL`, and `BROKER_TEST_DATABASE_URL`, as the daemon and Envoy tests expect.
The Job runs the worker image, whose `/var/run/legion/private` is the root-owned, empty mount point an issue pod binds each role's own private directory over.
The Job mounts an empty directory of its own there, which its user can write, as a pod does: the leak guard of `legion gh`, of the relay and of the push step copies its check into that directory whenever it is there, and refuses where it cannot write it.

`LEGION_BUILD_JOB_SETTINGS` names an untracked JSON file with `bucket`, `labelDomain`, `managerKubeconfig`, `nodeSelector`, `owner` and `project`.
The optional `namespace` defaults to `builds`.
The bucket holds Job inputs and output, and the kubeconfig names the MultiKueue manager.
Both `owner` and `project` must be strings in that file; environment variables, including `LEGION_PROJECT`, do not supply either value.
Each must match `^[a-z]([a-z0-9_-]{0,61}[a-z0-9])?$`: a lower-case letter first, a lower-case letter or digit last, only lower-case letters, digits, `_` and `-` between, and at most 63 characters.
The client refuses missing or invalid values before uploading inputs or calling the cluster.
It writes both labels on the Job and its pod template, alongside the existing session and workload labels.

```json
{
  "bucket": "<bucket>",
  "labelDomain": "example.org",
  "managerKubeconfig": "/path/to/manager.kubeconfig",
  "nodeSelector": { "<node label>": "<value>" },
  "owner": "alice",
  "project": "acme"
}
```

```sh
LEGION_BUILD_JOB_SETTINGS=/path/to/settings.json scripts/e2e/daemon-go-job.sh --ref HEAD \
  --step 'packages/daemon:./internal/intake:TestAFreshConsumerStartsAtTheNextMessage' \
  --out /path/to/evidence
```

Repeat `--step` to run steps in order in one pod.
Each step is `<module directory>:<comma-separated packages>:<comma-separated top-level test names>`.
One step is one argument, which Linux caps at 128 KiB, so a package with more test names than fit splits across several steps.
The directory is relative to the repository root.
The Job's checkout (`lib/daemon-go-job-checkout.sh`) fetches the commit from GitHub at depth 1.
A commit that `origin/main` does not hold arrives in a bundle, and the Job fetches the commits of main that the bundle starts from at depth 1.
`origin/main` holds main's commits down to the checkout, without their files, so the checkout's merge base with it is the same as in a clone.
When a test reads an object of another commit, git fetches it from GitHub.
No other branch and no tag is fetched.
The history is cut at the checkout's commit and at the bundle's starting commits, and some reads beneath the cut answer otherwise than in a clone.
A short commit id, `HEAD~<n>`, `HEAD^` or `origin/main~<n>` names no commit beneath the cut, and `git merge-base --is-ancestor <commit> HEAD` answers no for a commit of main beneath it.
Name such a commit by its full id, as the store test reads the one `LEGION_BASE_SHA` names: git fetches that commit when the test first reads it.
A test that asks about the history beneath the checkout fetches that history first, as `packages/daemon/internal/daemon/delivery_rank_base_live_test.go` does.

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
The client prints `RESULT <name> pass|fail|skip|missing packages=<packages>` for each name and a final `VERDICT pass|fail|skip`.
The verdict is fail when a named test failed or is missing, or a step's Go exit was nonzero.
Otherwise it is skip when a named test skipped, and the line names each one: `VERDICT skip tests=<comma-separated names>`.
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
The client exits 0 for a passing verdict, 1 for a failed verdict, 2 for invalid input, 3 when the Job cannot provide evidence, and 4 for a skip verdict.
