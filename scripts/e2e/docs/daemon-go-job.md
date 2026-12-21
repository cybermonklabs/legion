# daemon-go-job.sh

Run named Go tests in a build Job on a checkout of a commit.
The Job starts PostgreSQL 18 and, unless `--no-nats` is set, a NATS server with JetStream.
The PostgreSQL server has the extensions installed by `legion-testpg`.
The test role is a superuser.
As on CI's servers, `template1` holds no `vector`: the runner drops the copy `legion-testpg` makes there as the cluster's superuser, so a migration that creates `vector` runs as the test role, which then owns it, as Dispatch's vector migration tests require.
The server allows at most 1,055 connections and 10 prepared transactions.
The Job checks these values and records them in `run.json`.
The Job exports its PostgreSQL URL as `LEGION_TEST_PG_DSN`, `DISPATCH_TEST_DATABASE_URL`, and `BROKER_TEST_DATABASE_URL`, as the daemon and Envoy tests expect.
The Job runs the worker image, whose `/var/run/legion/private` is the root-owned, empty mount point an issue pod binds each role's own private directory over.
The Job mounts an empty directory of its own there, which its user can write, as a pod does: the leak guard of `legion gh`, of the relay and of the push step copies its check into that directory whenever it is there, and refuses where it cannot write it.
The runner sets `LEGION_PREPUSH_STRACE`, the strace recorder of the leak guard's push tests, to the build that `.github/actions/install-strace/install.sh` makes, as CI does.
The worker image has no `make`, so the Job does not build it.
The bucket keeps one build under `out/builds/prepush-strace/<inputs>/`, where `<inputs>` is the hash that `install.sh --identity` prints on its `inputs=` line; it changes when `install-strace`'s `source.json`, `install.sh` or a patch changes.
The build depends on those inputs alone, so the path names no project, and the client of every project reads the same build.
That directory holds the binary as `strace` and the `install-identity.json` that `install.sh` wrote beside it, which records the inputs hash and the binary's SHA-256.
The client reads that file, refuses the run when no build of the current inputs is there, copies the binary into the run's input and records its object, generation, SHA-256 and inputs hash as `prepush_strace` in `config.json`.
A versioned bucket keeps the version that a replace or a delete leaves, and gcloud lists it; the client counts only the live object.
When gcloud cannot list or read that file, or cannot copy the binary, the client refuses with gcloud's error and says the read or copy failed, not that the build is missing, and prints no rebuild command.
The client's checkout must hold the same `.github/actions/install-strace` as the tree the Job tests (`--ref` with `--patch`), because the inputs hash is the checkout's; otherwise the client refuses the run.
The runner sets the variable only after the copy it fetched matches that SHA-256; on a mismatch it stops before any step.
`--dry-run` copies no recorder, and its `config.json` has `"prepush_strace": null`.
When the bucket holds no build of the current inputs, the client's refusal prints the command that builds a recorder and uploads it.
When that file records other inputs, the refusal prints the same command and says the objects there must be removed first: the upload never replaces an object.
Run it on a machine that has `make` and a glibc no newer than the worker image's, such as Ubuntu 24.04:

```sh
dir=$(mktemp -d)/prepush-strace && bash .github/actions/install-strace/install.sh "$dir" &&
  gcloud storage cp --if-generation-match=0 "$dir/bin/strace" "$dir/install-identity.json" \
    "gs://<bucket>/out/builds/prepush-strace/<inputs>/"
```

`LEGION_BUILD_JOB_SETTINGS` names an untracked JSON file with `bucket`, `labelDomain`, `managerKubeconfig`, `nodeSelector`, `owner` and `project`.
The client needs `gcc`, `ldd`, `sha256sum` and `python3` for `install.sh --identity`, beside git, jq, kubectl and gcloud.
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
The Job runs the checkout script and the runner (`lib/daemon-go-job-run.sh`) from the client's tree, not from the commit under test.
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
The NATS server is the nats-server that the commit's `packages/envoy/go.mod` names: the module and version its `replace` gives where it has one, or else the version its `require` gives.
Where `packages/envoy/go.mod` has that `replace`, it names the nats-server fork that the nats-hub image (`.github/nats-hub/nats-hub.Dockerfile`) is built from.
A commit without it gets the release its `require` names, or v2.15.4, the daemon's NATS test release, where that release is older, as semantic versioning orders them (v2.9.29 and v2.15.4-RC.1 come before v2.15.4), or where its `go.mod` requires no nats-server: an older `require` can be below the oldest server the daemon's NATS test pool accepts, and with no `require` the build would take whatever release the module proxy calls newest.
The runner builds the server before the first step with `go build -modfile` on a copy of that `go.mod` and its `go.sum`, under `GOWORK=off` and `GOFLAGS=-mod=mod`; it raises or adds the `require` in the copy with `go mod edit`, the build may add sums the commit's `go.sum` lacks, and the checkout's files do not change.
The runner prints the server's version, the module it was built from, and the `require` it raised or added where it did.
A server that does not build stops the Job before the first step.
`--patch <file>` applies a patch to the selected commit before the tests.
`--env LEGION_NAME=value` exports a value to each step and records it in `run.json`.
Do not pass credentials through `--env`.
The values are stored in the Job specification, the bucket's input `config.json` and `run.json`, and the output directory's `job.yaml`, `config.json` and `run.json`.
The runner owns `LEGION_TESTPG_DIR`, `LEGION_TEST_PG_DSN`, `LEGION_GO_JOB_ARTIFACTS`, `LEGION_TEST_NATS_URL`, `LEGION_TEST_NATS_MONITOR_URL` and `LEGION_PREPUSH_STRACE`; `--env` refuses those names.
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
The client exits 0 for a passing verdict, 1 for a failed verdict, 2 for invalid input or a refusal before it uploads the run's inputs (the prepush strace recorder refusals above among them), 3 when the Job cannot provide evidence, and 4 for a skip verdict.
