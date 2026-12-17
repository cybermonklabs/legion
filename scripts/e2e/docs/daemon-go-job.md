# daemon-go-job.sh

Run named Go tests in a build Job on a checkout of a commit.
The Job starts PostgreSQL 18 and, unless `--no-nats` is set, a NATS server with JetStream.
The PostgreSQL server has the extensions installed by `legion-testpg`.
The test role is a superuser.
The server allows at most 1,030 connections and 10 prepared transactions.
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
The directory is relative to the repository root.
The checkout is a full clone with `origin/main` available.

`--race` enables the Go race detector; it is off by default.
The runner enables cgo for Go tests.
When NATS is enabled, the runner passes `-p 1` to each Go test step because packages share one server.
`--patch <file>` applies a patch to the selected commit before the tests.
`--env LEGION_NAME=value` exports a value to each step and records it in `run.json`.
Do not pass credentials through `--env`.
The values are stored in the Job specification, the bucket's `run.json`, and the output directory's `job.yaml` and `run.json`.
The runner owns `LEGION_TESTPG_DIR`, `LEGION_TEST_PG_DSN`, `LEGION_GO_JOB_ARTIFACTS`, `LEGION_TEST_NATS_URL` and `LEGION_TEST_NATS_MONITOR_URL`; `--env` refuses those names.
Tests may write files to `LEGION_GO_JOB_ARTIFACTS` for collection.
`--image` selects a worker image by digest.
`--timeout` sets the Go test timeout for each package's test binary (default `60m`).
`--deadline` sets the Job deadline in seconds (default `7200`).
The client stops polling after the first read of the Job that starts at or after the Job deadline plus `LEGION_DAEMON_GO_JOB_WAIT_SLACK` seconds from the create, so queue time counts.
The slack defaults to 3600 seconds.
Pauses between reads, calls in flight and their retries can take the client past that cutoff, and collecting a completed Job's results takes longer still.
`--cpu` and `--memory` set requests and limits (defaults `8` and `32Gi`).
`--session` and `--session-title` identify the session on the Job.
The session defaults to `OMP_SESSION_ID`, and the title defaults to the session title reported by Envoy.
When Envoy cannot report the title, the Job uses `Daemon Go test Job`.
`--dry-run` renders and server-validates the Job without creating it.

`--out` must name a new or empty directory.
The output directory holds the Job manifest, `run.json`, `step-<n>.log`, `step-<n>.stderr.log`, `verdict.tsv`, and `artifacts/`.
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
A client-side `gcloud` or `kubectl` call can fail for a moment on a loaded host.
Where gcloud is a snap, snapd can stop a call before gcloud runs, with an error that holds `transient scope`; kubectl runs gcloud as its credential plugin.
So the client makes every `gcloud` and `kubectl` call but the create at most five times, 15 seconds apart.
It makes a call again after any failure for the server dry run, for the generation read of each uploaded input, for the list of the run's Jobs, for each read of the created Job or of its verdict, logs, `run.json` and artifacts, whose target exists, and for the write-back of `run.json`, which overwrites the bucket's copy.
It makes a call again only after snapd's failure for each input upload, whose repeat after a success would fail its `--if-generation-match=0` precondition, for the delete, and for each copy of an object that may not exist yet: the verdict while the Job runs, `bootstrap.log`, and the step logs copied at exit.
When a call fails five times, the client prints `giving up after 5 tries:` and the call.
A call of the second kind stops at its first other failure, with only that failure's own error.
The client discards this output for the verdict copies made while the Job runs and for the step logs copied at exit.
The client makes the create once and never again, so it never makes a second Job.
The API server names the Job (`generateName`), and a create whose answer is lost may still have made it.
So after a failed create the client lists the Jobs that carry this run's label, which no other run's Job carries, and uses the one Job there is.
When it finds none or more than one, or cannot list them, it exits 3 and says which.
The client keeps a Job whose `Complete` or `Failed` condition is true, or that Kubernetes has marked `SuccessCriteriaMet` or `FailureTarget`, also when it exits 3 or a signal stops it, because the Job holds the run's result.
Kubernetes deletes a finished Job one day after it finishes (`ttlSecondsAfterFinished`).
When the client exits 3 or a signal stops it, it deletes the Job only while a read shows it unfinished: the delete names that read's uid and resourceVersion, so the API server refuses it once the Job has changed.
When the client cannot confirm the Job unfinished, it leaves the Job and prints the command that deletes it.
When the client started the create and holds no Job at exit, it looks for one by the run's label, because a create whose answer was lost, or that a signal ended, can still have made one.
It deletes or keeps the one Job it finds, as above; it prints the command that deletes the run's Jobs by label when it finds none or cannot list them, and names the Jobs when it finds more than one.
The client checks the artifact archive's stored size before download and its local size before extraction.
It refuses an archive larger than 1 GiB.
The client exits 0 for a passing verdict, 1 for a failed verdict, 2 for invalid input, and 3 when the Job cannot provide evidence.
