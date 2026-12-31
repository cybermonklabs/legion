# daemon-go-job.sh

Run named Go tests and the e2e scripts of `scripts/e2e` in a Kubernetes build Job, including tests that need private inputs, an unpushed commit, a local patch, or the worker image.

The Job starts PostgreSQL 18 and, unless `--no-nats` is set, a NATS server with JetStream.
CI's Bazel targets with `services = ["postgres"]`, which hold these packages' tests, run on `//bazel/postgres:server`: `bazel/postgres/pg_server.sh` on the Bazel-pinned PostgreSQL 18.7.
Both PostgreSQL sidecars run the production worker image that `daemon-go-job.yaml` pins by digest.
That image holds PostgreSQL 18.7 with pgvector 0.8.7 and pg_textsearch 1.5.1, the versions `//bazel/postgres:server` runs, and its `postgresql.conf.sample` preloads pg_textsearch with `pg_textsearch.compress_segments` off.
Its entrypoint is `legion`, so each sidecar's command runs `initdb` on an empty data directory and starts `postgres` with settings from `.github/scripts/postgres-service-settings.sh --command`, listening on every address and with no Unix socket.
It uses the `en_US.utf8` locale, PostgreSQL's supported SCRAM password-hashing defaults for the default login, and a 1 GiB `/dev/shm`.
Both sidecars require password authentication over TCP, including connections from the test container over the pod's shared loopback interface.
Two differences remain:

- The sidecars keep dynamic shared memory in `/dev/shm` (`posix`), where `pg_server.sh` sets `dynamic_shared_memory_type=mmap`.

- Bazel's `postgres_bun` service runs on a separate server.
  The Job gives those tests a separate 4,096-iteration login on its primary server.

Before the first step, the Job reads each setting back and checks that the role is a superuser.
A mismatched setting or a role that is not a superuser stops the Job before it reports a test verdict.
It stops before any verdict unless each sidecar refuses a wrong password with PostgreSQL error code `28P01`.
The Job records the settings and the database's locale in `run.json`.
The Job exports the database URL that `ci.yaml` exports as `LEGION_TEST_PG_DSN`, `DISPATCH_TEST_DATABASE_URL`, `BROKER_TEST_DATABASE_URL`, and `LEGION_E2E_PG_DSN`.
The Job also runs CI's pg_stat server, `//bazel/postgres:server_pg_stat`, on port 5433, exported as `DISPATCH_PG_STAT_DATABASE_URL`.
The client uses `go list` in the tested module to resolve each package argument, including Go import paths, to one package in the checkout.
It asks Bazel for test rules in those packages at `--ref` with any `--patch` applied, and for the second server's arguments.
The client runs the query in Bazel's batch mode with its output base under `TMPDIR` and removes the output base at exit.
For a timed service test, it follows the evaluated `service` label to the executable that declares the environment and services.
It refuses the request if that referenced rule is missing.
A test runs on the pg_stat server when an evaluated rule sets `DISPATCH_TEST_DATABASE_URL_FROM` to `DISPATCH_PG_STAT_DATABASE_URL` and names the test in its `-test.run` list, as `api_pg_stat_test` does.
For a step with several packages, the client runs `go test -list` with the Job's race setting and nats-server stamp to find which test binaries contain each requested name.
It refuses a name absent from all the packages.
Only the packages that contain a test receive that name.
If the test binary cannot build or list its tests, the client prints Go's diagnostics and names the failed package before removing its temporary checkout.
The commit and input patch still contain the files named in those diagnostics.
The client groups packages only when they have the same server and test list.
It runs ordinary steps first and marks pg_stat steps with `"database": "pg_stat"` in `config.json`.
The client refuses a package it cannot resolve or for which Bazel returns no test rules.
One exception is a Go package added by `--patch` that has neither `BUILD` nor `BUILD.bazel` in its directory: it runs on the ordinary server and the Job records this in the step's error log.
The client also refuses a pg_stat rule without a readable test list, or a `select()` in an attribute that sets routing or the pg_stat server's options.
The Go Job has no Bazel build configuration with which to choose a branch of a `select()`.
For a pg_stat test rule, it also refuses repeated Go run filters and Go skip filters; either can make the test binary select a different set of tests.
For a whole-package step, the Job runs the two sets on their respective servers and reports their results under the same step number.
If Bazel's evaluated test rules declare the `//bazel/postgres:server_bun` service, named and whole-package steps use a separate login for that package's tests on the primary server.
That login uses 4,096 SCRAM iterations for Bun's SQL client, including Oh My Pi's session store.
Tests on the `pg_stat` server still use port 5433.
When packages declare different database requirements, `config.json` keeps one step and lists the invocations in `runs`.
The Job combines these invocations under that step number.
The client takes each package's product from the checkout directory that `go list` resolves it to, not from the step's working directory: a package in `packages/envoy` or beneath it is Envoy's, a package in `packages/daemon` or beneath it is the daemon's, and any other package is ordinary.
The NATS image helpers and the Envoy database skip check below follow that product.
The client splits a step by product and build tags first, in the order in which its packages first name each pair, and each part keeps only the requested tests that its own packages hold.
The tags of a package are the ones it lists and runs its tests with: `testhooks` for Envoy's outside `packages/envoy/infra`, none for any other.
Within one part, the client then groups packages as above: packages that hold different requested tests still become separate steps, unless their database requirements differ, in which case they share one step with `runs`.
So a step that mixes products or tags changes the step numbers in `config.json`, `run.json` and `verdict.tsv`.
`config.json` records the product of each Go step in `product`, its build tags in `go_tags`, and the checkout directory and import path of each of its packages in `package_metadata`.
The Job stops before its first step, and the client exits 3, when a Go step lacks its `product`, its `go_tags` or the `package_metadata` of one of its packages.
The Job runs the worker image, whose `/var/run/legion/private` is the root-owned, empty mount point an issue pod binds each role's own private directory over.
The Job mounts an empty directory of its own there, which its user can write, as a pod does: the leak guard of `legion gh`, of the relay and of the push step copies its check into that directory whenever it is there, and refuses where it cannot write it.
The runner sets `LEGION_PREPUSH_STRACE`, the strace recorder of the leak guard's push tests, to the build that `bazel/tools/prepush-strace/install.sh` makes, as CI does.
The worker image has no `make`, so the Job does not build it.
The bucket keeps one build under `out/builds/prepush-strace/<inputs>/`, where `<inputs>` is the hash that `install.sh --identity` prints on its `inputs=` line; it changes when `source.json`, `install.sh` or a patch under `bazel/tools/prepush-strace` changes.
The build depends on those inputs alone, so the path names no project, and the client of every project reads the same build.
That directory holds the binary as `strace` and the `install-identity.json` that `install.sh` wrote beside it, which records the inputs hash and the binary's SHA-256.
The client reads that file, refuses the run when no build of the current inputs is there, and records the binary's object, generation and SHA-256 and the inputs hash as `prepush_strace` in `config.json`.
A versioned bucket keeps the version that a replace or a delete leaves, and gcloud lists it; the client counts only the live object.
When gcloud cannot list or read that file, or cannot read the binary's generation, the client refuses with gcloud's error and says the read failed, not that the build is missing, and prints no rebuild command.
The client's checkout must hold the same `bazel/tools/prepush-strace` as the tree the Job tests (`--ref` with `--patch`), because the inputs hash is the checkout's; otherwise the client refuses the run.
The runner sets the variable only after the copy it fetched matches that SHA-256; on a mismatch it stops before any step.
`--dry-run` reads no recorder, and its `config.json` has `"prepush_strace": null`.
When the bucket holds no build of the current inputs, the client's refusal prints the command that builds a recorder and uploads it.
When that file records other inputs, the refusal prints the same command and says the objects there must be removed first: the upload never replaces an object.
Run it on a machine that has `make` and a glibc no newer than the worker image's, such as Ubuntu 24.04:

```sh
dir=$(mktemp -d)/prepush-strace && bash bazel/tools/prepush-strace/install.sh "$dir" &&
  gcloud storage cp --if-generation-match=0 "$dir/bin/strace" "$dir/install-identity.json" \
    "gs://<bucket>/out/builds/prepush-strace/<inputs>/"
```

The runner puts first on `PATH` the jj that the tested tree's `.github/ci-tools.yaml` pins (its `jj` row), so a test of the pinned jj (`fixturegit.PinnedJJ`) runs that binary whatever jj the worker image ships.
The client reads the row from the tree the Job tests (`--ref` with `--patch`), fetches the binary with `.github/scripts/ci-tools.sh`, which holds it to the row's digest, and keeps one copy per digest under `out/builds/<project>/jj/<digest>/`.
It refuses a copy there that records another SHA-256 than the row's digest, and the runner puts the copy on `PATH` only after the bytes it fetched match it.
The runner reuses an executable on `PATH` only if both its version and SHA-256 match the pin; otherwise it checks and installs the staged copy before the tests.

Set `TMPDIR` to a writable scratch directory with room for temporary files.
The client refuses an unset or empty `TMPDIR` before it calls any helper or writes any files.
The scratch path cannot contain a newline, which Kubernetes' client cannot read as part of a manifest filename.

`LEGION_BUILD_JOB_SETTINGS` names an untracked JSON file with `bucket`, `labelDomain`, `managerKubeconfig`, `nodeSelector`, `owner` and `project`.
The client needs Bazel or Bazelisk, git, jq, gcc, ldd, sha256sum, Python 3, kubectl, and gcloud.
The optional `namespace` defaults to `builds`.
The kubeconfig names the MultiKueue manager.
`bucket` holds what runs share: the snapshots, the Go module archives, the jj and nats-server copies and the prepush strace recorder.
The optional `worker`, `{"cluster": "<worker>", "bucket": "<its build bucket>", "account": "<service account>"}`, names the worker cluster that runs the Job.
With it, the Job's pod template carries the annotation `<labelDomain>/cluster: <worker>`, which holds the Job and each retry of its pod to that worker, and the run's own inputs and outputs are in `worker.bucket`.
Set `worker.bucket` to the bare bucket name that the worker gives its build pods in `BUILD_IO_BUCKET`, without `gs://` or an object path; with `worker`, `bucket` must be a bare bucket name too.
If `worker.account` names a service account, the client uses it with `--impersonate-service-account` and `--verbosity=error` to write and read the run's own objects.
The account is for a `worker.bucket` that the client's own account cannot write, so the client refuses it when `worker.bucket` is `bucket`, whose shared objects the client writes as itself.
Without `worker`, MultiKueue picks the worker, and the run's inputs and outputs are in `bucket`.

```sh
TMPDIR=/path/to/scratch scripts/e2e/daemon-go-job.sh --ref HEAD \
  --step 'packages/daemon:./internal/intake:TestAFreshConsumerStartsAtTheNextMessage' \
  --out /path/to/evidence
```

Repeat `--step` to run steps in order in one pod.
Each Go step is `<working directory>:<comma-separated packages>:<comma-separated top-level test names>`; a script step is `script:scripts/e2e/<name>.sh` ([Script steps](#script-steps)).
A named step is one argument, which Linux caps at 128 KiB, so a longer explicit list must be split across steps.
To run a whole package, use a quoted step such as `--step 'packages/envoy:./internal/dispatch/api/tests/issues:*'`.
This form names one package, not a package pattern.
The Job reads the inventory of tests, fuzz seeds and examples that `go test -list` reports on the tested checkout.
During listing, the Job asks `testwait.SkipChildTests` to name the child tests whose parent-process markers are unset.
It removes those exact names from the whole-package inventory.
Every other listed test still needs a result.
It does not run benchmarks.
It uses the default Go build or the race build with `--race`, and for a package of `packages/envoy` outside its `infra` also `-tags testhooks`, the tag every test there builds with; tests that need another build tag are not in that inventory.
It records those names in `run.json` even if one does not produce a result.
The directory is relative to the repository root; optional `.` and empty path components do not change the working directory, and its nearest owning `go.mod` comes from the selected tree without searching above that tree.
Package queries and test-name discovery use the nearest `go.work` inside that checkout, or `GOWORK=off` when it has none; a workspace above the checkout does not govern the run.
Before the steps run, the Job reads the Go test rules of those packages in the tested checkout.
It builds the declared standalone fixtures for the `legion`, `dispatch`, and `quality` commands, the stock GitHub CLI programs, and the pinned database programs for `ompsessions`.
It also builds the change-base migration fixture of the daemon store (`DAEMON_MIGRATION_BASE_STATE`) and the Legion executable declared by the stream tests.
The runner sets three declared Bazel runfile variables itself: `LEGION_PREPUSH_STRACE` (above), `LEGION_TEST_NATS_IMAGE_HELPER` (below), and `TESTNATS_SERVER_<release>` for the staged nats-server release (below).
The fixture builder leaves unsupported runfile variables unset unless the caller supplies them with `--env`.
If the Job cannot supply a required fixture variable, it names the variable and its Bazel label and stops the affected step without a Go test result.
Fixture builds keep the downloader configuration that the tested checkout's root `.bazelrc` sets on a plain `common` or `build` line, not on a `build:<config>` line or in an imported file.
Otherwise the Job passes its own staged copy of `downloader.cfg` to Bazel `build` and `cquery`, so older commits still use the shared mirrors.
If that staged copy is missing or unreadable, the Job runs no Go tests and the client exits 3, even when the checkout sets its own configuration.
The Job passes `--config=race` to Bazel for a `--race` Job.
Fixture builds run each Go link (`GoLink`) in its own Bazel sandbox directory and set `HERMETIC_CC_TOOLCHAIN_CACHE_PREFIX=.zig-cache`, a path relative to that directory, so each link gets its own Zig cache.
Under gVisor, Zig links that share one cache can wait on its lock files forever.
The Job also builds in two passes: it first builds the compilation outputs of the fixtures in parallel, which compiles their Go packages and runs `nogo` on them.
It then builds the fixtures with `--jobs=1`, which runs the links, and builds any fixture that is not a Go program, one action at a time.
A failed or timed-out build stops the steps that need its fixtures, even if a previous build left the files in place.
Each build has 30 minutes to finish.
At that limit the Job interrupts the Bazel client, kills it if it does not stop within a minute, and records a notice.
The fixture step runs every Bazel command in Bazel's batch mode, so its builds start no Bazel server.
Each later Bazel command of the fixture step stops after 5 minutes.
To supply a fixture directly, pass its variable and path with `--env`.
`QUALITY_TEST_BINARY` takes an absolute path to the Quality executable.
The Job checks that the path names a file with the access the fixture needs before running any Go test command for that step, including whole-package inventory.
The Job streams fixture progress to the test container's log.
It saves the same output in `step-<n>.stderr.log` for each step that uses a fixture.
To choose the commit Bazel compares with, pass `--env LEGION_BASE_SHA=<full commit id>`.
Otherwise, the Job uses the merge base with the fetched `origin/main`.
Without a caller-supplied base, the Job passes `CI_COMPARISON_KIND=none` when the tested commit is on main or no merge base is available.
Fixture commands and the Envoy database-skip query share these settings, but the Go tests do not receive them.
With a change base, the Job stages that commit's migration files for the selected migration fixtures before Bazel builds them.
The Job does not run a test if all its selected Bazel targets require Docker, an unprivileged user namespace, or a service the Job does not provide.
It uses the targets' `requires-docker` and `requires-userns` tags and their declared Bazel service labels.
The Job provides `postgres` and `postgres_pg_stat` and supplies the `postgres_bun` login on its primary server.
It also provides the ordinary NATS services unless you pass `--no-nats`.
It provides no other service that `bazel/go/services.bzl` declares, such as `seaweedfs`, `nats_event_store`, `postgres17` or a ClickHouse service.
Tests in `packages/envoy/internal/dispatch/files` are CI only when their Bazel targets require `seaweedfs`.
This includes tests that do not use SeaweedFS themselves if their only target requires it.
Older checkouts whose NATS grant target declares `requires-docker` also report those tests as CI only.
The client prints `CI only, not run here` with the test name and what the Job lacks, including for completed steps when a different step fails setup.
If the Job cannot read the Bazel rules or write the test selection files, it runs no Go tests and the client exits 3.
If a Go test rule in a step's package declares a fixture incorrectly, the Job records that step as `setup_failed` and runs the other steps.
For example, the rule's fixture variable can name a Bazel label that the rule leaves out of its `data`.
The Job does the same if it cannot build or resolve a required fixture, read the prepared fixture environment, or use the test selection for that step.
For a whole-package step, the Job lists the package's tests with `go test -json -list` before it reads the test selection, so the test binary, including any `TestMain`, has already run once when a selection failure stops the step.
The client exits 3 and prints the affected step, the fixture labels or setup file path, the error, and any completed results.
The client prints the run's bucket output path.
The Job saves `run.json`, the completed step artifacts, and the error in `artifacts/step-<n>.setup_failed` at that path, not in the local `--out` directory.
It does not publish an overall test verdict.
The Job runs the checkout script and the runner (`lib/daemon-go-job-run.sh`) from the client's tree, not from the commit under test.
The Job reads its staged inputs from the run's bucket.
A test that reads a file of another commit can still fetch it from GitHub.
A module not in the cache can come from the module proxy.
A node that is not x86_64 builds nats-server itself, as below.
Its checkout (`lib/daemon-go-job-checkout.sh`) is made from two packs the client stages.
The snapshot pack holds an anchor commit of main, its whole tree, and the commits and trees of its history without their files; the anchor is the newest first-parent ancestor of the checkout's merge base with `origin/main` committed before the start of the base's six-hour UTC window.
The bucket keeps one snapshot per anchor under `out/builds/<project>/legion-snapshot/`, and the first client that needs it makes and uploads it.
The run's own pack holds the commits and trees of the checkout's and `origin/main`'s history that the anchor's lacks, and every file the checkout's tree adds to the anchor's, so the two packs hold the whole history without its files, as a clone filtered by `blob:none` holds it.
The client refuses a shallow checkout, whose history it could not send whole.
`origin/main` is the client's, so the history, the merge base, a short commit id, `HEAD~<n>`, `git merge-base --is-ancestor` and a history walk limited to a path, such as `git rev-list --first-parent origin/main -- <path>`, answer as in such a clone and read nothing from GitHub.
No other branch and no tag is there.
When a test reads a file of another commit, git fetches it from GitHub, as a filtered clone does.
The bucket keeps a Go module archive under `out/builds/<project>/gomodcache/`, one per set of Go workspace and module files and step directories.
If the archive does not exist, the client runs `go mod download` in the caller's module cache (`go env GOMODCACHE`) and packs the download files for that module set.
The archive holds the versioned downloads from Go's JSON output and cached `go.mod` metadata for versions named in the module graph.
It holds the `golang.org/toolchain` module of the Go release each step's workspace asks for, so a worker image with an older Go switches from it.
The Job keeps the default `GOPROXY`, so tests can fetch modules the cache lacks, including when a test builds another revision.
After the steps, `run.json` lists the module paths and versions with download files added to the cache in `go_module_cache_misses`, and counts them in `go_module_cache_miss_count`.
If the Job cannot measure the cache misses, it warns and omits both fields.
The client prints the count and list, or `Go module cache misses: not reported` if it cannot read them.
Neither a cache miss nor missing cache data changes the verdict.
The list shows downloads outside the staged cache, not a measurement of network traffic.
Steps of the daemon's packages use the Job's bundled image helper, whether or not the tested tree has a Go helper.
The bundled helper gives each request a separate loopback server, configuration and storage directory.
It appends to a supplied log path, uses a private log when that path is empty, and refuses a release other than the staged one without invoking Docker.
Steps of Envoy's packages can use the tested tree's Go helper if it supports running a staged binary as a process (`packages/envoy/internal/testnats/cmd/natsimage/process.go`).
The runner sets `LEGION_TEST_NATS_IMAGE_HELPER` to that helper and `TESTNATS_SERVER_<release>` to the absolute path of the staged binary.
The NATS server is the client's build of the nats-server the selected tree's nearest owning `go.mod` for `packages/envoy` names (below), which it keeps under `out/builds/<project>/nats-server/<key>/`, one per build: the key hashes all that shapes the build, which is the text of the client's `daemon_go_nats_copy` and the runner's `daemon_go_nats_build`, the Go release the build selects in that tree (`go env GOVERSION` there with `GOWORK=off`, so the `toolchain` line of `go.mod` and the client's own Go both count), that `go.mod` and `go.sum`, and, where the tree holds them, `packages/envoy/scripts/nats-server-stamp.sh` and the `bazel/go/nats_server_stamp.bzl` it reads.
The client runs on x86_64 Linux, as the build nodes do, and needs `go`, and PyYAML for `python3`, with which `.github/scripts/ci-tools.sh` reads the jj row; the build uses `CGO_ENABLED=0`, so the binary runs on the worker image whatever its C library.
Each copy the bucket shares records its SHA-256, and the Job checks each copy it fetches against the digest the client selected.
The client sets Cloud Storage Custom-Time when it uploads or reuses a snapshot or Go module archive, so the bucket can expire objects by last use instead of creation.
The cluster gives the build pod its regional bucket in `BUILD_IO_BUCKET`.
The snapshot and module copies in that bucket use `daemon-go-cache/<project>/` and a `.sha256-<digest>` suffix.
A regional upload sets Custom-Time.
Before downloading a regional snapshot or module archive, the pod tries to renew that generation's Custom-Time, then downloads the same generation.
A failed upload or renewal does not prevent the pod from using verified bytes.
The NATS server, jj and prepush strace recorder copies there use their source object names followed by `.sha256-<digest>`.
On a regional miss or digest mismatch, the pod reads the submitted generation from the source bucket.
After a regional snapshot or module digest mismatch, the pod uses verified source bytes to replace the corrupt generation only if it is still live.
If the submitted snapshot or module generation's download fails, the pod pins the current generation, verifies its bytes against the digest in the Job, and tries to renew that generation.
The pod stops without a cache-miss marker if either source download succeeds but its digest differs.
If neither source generation is readable before tests start, the pod writes a cache-miss marker.
The client submits at most one replacement Job within the original wait limit, and only when the marker matches the Job's sole failed pod and Kubernetes reports that pod's cache-miss exit.
If the client cannot pin the replacement inputs, it exits 3 without a verdict.
The run's own inputs (its pack, tools, configuration and patch) and its outputs are in the run's bucket: `worker.bucket`, or `bucket` without `worker`.

`--race` enables the Go race detector; it is off by default.
The runner enables cgo for Go tests.
It gives them the flags that the commit's `packages/envoy/scripts/nats-server-stamp.sh` prints; a commit without that script gets none.
When NATS is enabled, the runner passes `-p 1` to each Go test step because packages share one server.
The NATS server is the nats-server that the commit's nearest owning `go.mod` for `packages/envoy` names: the module and version its `replace` gives where it has one, or else the version its `require` gives.
Where that `go.mod` has the `replace`, it names the nats-server fork whose release the nats-hub image (`//bazel/images/nats-hub`) runs.
A commit without it gets the release its `require` names, or v2.15.4, the daemon's NATS test release, where that release is older, as semantic versioning orders them (v2.9.29 and v2.15.4-RC.1 come before v2.15.4), or where its `go.mod` requires no nats-server: an older `require` can be below the oldest server the daemon's NATS test pool accepts, and with no `require` the build would take whatever release the module proxy calls newest.
`lib/daemon-go-job-run.sh`'s `daemon_go_nats_build` builds the server with `go build -modfile` on a copy of that `go.mod` and its `go.sum`, under `CGO_ENABLED=0`, `GOWORK=off` and `GOFLAGS=-mod=mod`; it raises or adds the `require` in the copy with `go mod edit`, the build may add sums the commit's `go.sum` lacks, and the checkout's files do not change.
The build takes the same stamp flags, except where it raised or added the `require`: the stamp then names another nats-server than the one it builds.
The client runs it before it uploads the run's inputs, where the bucket holds no copy of that build, and a node that is not x86_64 runs it before the first step.
It prints the server's version, the module it was built from, and the `require` it raised or added where it did; the runner prints the copy's object where it fetched one.
A server that does not build stops the client with exit 2 before it uploads the run's inputs, or the Job before the first step.
`--patch <file>` applies a patch to the selected commit's working tree and index before the tests.
`git ls-files` then omits the files the patch deletes.
`--env NAME=value` adds a value to fixture preparation and to each step's environment.
`run.json` records it.
`LEGION_BASE_SHA` and `CI_COMPARISON_KIND` go to fixture preparation and the Envoy database-skip query.
`NAME` starts with an uppercase letter or `_` and can contain uppercase letters, digits and `_`.
Do not pass credentials through `--env`.
The values are stored in the bucket's input `config.json` and `run.json`, and the output directory's `config.json` and `run.json`.
The runner owns each name it sets in a step's environment, which `daemon-go-job.sh` lists, each name `daemon-go-job.yaml` sets in a container, such as `HOME` and `TMPDIR`, every `TESTNATS_SERVER_<release>`, and `BUILD_IO_BUCKET`, the bucket the cluster gives the pod.
`--env` refuses those names and each name a `--build-dispatch` sets.
Tests may write files to `LEGION_GO_JOB_ARTIFACTS` for collection.
`--image` selects a worker image by digest.
`--timeout` sets the Go test timeout for each package's test binary (default `60m`).
`--deadline` sets the Job deadline in seconds (default `7200`).
The client stops polling after the first read of the Job that starts at or after the Job deadline plus `LEGION_DAEMON_GO_JOB_WAIT_SLACK` seconds from the create, so queue time counts.
The slack defaults to 3600 seconds.
Pauses between reads, calls in flight and their retries can take the client past that cutoff, and collecting a completed Job's results takes longer still.
The client polls Kubernetes for the Job's state and downloads `verdict.tsv` only when the state is `Complete`.
Each client `gcloud` call has a 120-second limit, or 20 minutes for uploads of the run pack, tools, snapshot and Go module cache and for the artifact archive download.
The client sends `TERM` at the limit and sends `KILL` 10 seconds later if the call has not stopped.
`LEGION_DAEMON_GO_JOB_GCLOUD_TIMEOUT` can lower the 120-second limit to a whole number of seconds from 1 to 120.
The client does not forward this setting to the Job.
`--cpu`, `--memory` and `--disk` set the test container's requests and limits.
The defaults are `8`, `32Gi` and `20Gi`.
`--disk` is the container's ephemeral storage, in whole GiB from `3Gi` to `9999Gi`; the `/scratch` volume gets it less 2 GiB.
The defaults come from the runs that took them, 2026-12-14 to 2026-12-20.
Disk is their largest use, 17.6 GiB, plus a tenth, rounded up to a whole GiB.
Memory is the pod's high-water mark: without `--race` it reached 28.6 GiB, which plus a tenth gives 32 GiB.
Runs under `--race` reached the 32 GiB limit itself, so their unbounded peak is unmeasured, and they keep the 32 GiB they ran at.
For a `--race` run of several hundred tests of `./internal/daemon` or `./cmd/legion`, pass `--memory 40Gi`: race runs of 669 to 693 of their tests reached up to 31.4 GiB on December 11–13.
For large `./internal/store` runs such as the pause-hold test that used about 34 GiB, pass `--disk 48Gi`.
A per-minute sample of memory can sit well below the peak: a run of all of `./internal/dispatch/api` at 14 GiB was killed for memory, though no sample showed more than 11.8 GiB.
Some runs need more disk: from 2026-12-11 to 2026-12-13, a long store test wrote 33.9 GiB.
When the test container runs out of memory, the kernel kills it, and the client prints the failed Job's reason, which names the container's exit code 137, and exits 3.
A pod that writes more than its disk is evicted.
Pass a larger `--memory` or `--disk` for such runs; `--disk 60Gi` asks for the disk this script used before 2026-12-21.
`--session` and `--session-title` identify the session on the Job.
The session defaults to `OMP_SESSION_ID`, and the title defaults to the session title reported by Envoy.
When Envoy cannot report the title, the Job uses `Daemon Go test Job`.
`--dry-run` renders and server-validates the Job without creating it.

`--out` must name a new or empty directory.
The client resolves it as the filesystem does: its parent with each symbolic link followed, so `link/..` is the parent of the link's target, then its last name.
The client keeps its temporary checkout, Bazel output base, packs and the downloaded artifact archive in a work directory under `TMPDIR`.
It removes the work directory at exit.
A client that is killed cannot remove its directory, so each client first removes the directories that such clients left in the same place, and prints the path of each.
The lock is the proof that a client is dead: each client holds an exclusive `flock` on `client.lock` in its directory for as long as it or a process it started runs, and the kernel frees the lock when they end, however they end.
A client removes a directory only while it holds that lock itself, so it never removes the directory of a running client, in whichever PID namespace that client runs.
It also keeps every directory in which anything has changed in the last 60 minutes.
It keeps a symbolic link, another user's directory, and a directory without a `client.lock`, whatever its age: a client that cannot take its lock leaves none and prints a warning, and a client of a version without the lock left none, so remove such a directory by hand.
When it cannot read all of a directory, or cannot remove it, it prints a warning and runs on.
Clients on two machines must not share this place unless its filesystem carries `flock` between them: there a running client's lock looks free, and only the 60 minutes protect its directory.
Two gVisor sandboxes that mount one volume are two such machines, because each keeps its locks to itself.
The output directory holds the Job manifest, `config.json` (the configuration the Job reads), `run.json`, `step-<n>.log`, `step-<n>.stderr.log`, `verdict.tsv`, and `artifacts/`, which holds `step-<n>/evidence.tgz` for each script step.
The same run data, except the manifest, is copied to the run's bucket.
The Job copies a step's `step-<n>.log` and `step-<n>.stderr.log` to the bucket once the step, and for an Envoy step the `database-skips.sh` checker below, have written them, before it reads the step's results.
When the Job stops sooner, as when Go's output does not parse or Go cannot list a package's tests, it copies them as it exits, so each step it began leaves both logs there.
`step-<n>.log` holds each `go test -json` event on a line of its own.
The test container's standard output, which the cluster's log store keeps, holds the same events in batches: one JSON object per line, `{"daemon_go_batch":[...]}`, whose list holds the events of at most about one second.
A batch line is at most 15,000 bytes long before its newline: `daemon_go_run_tests` gives the batcher that limit, and the batcher writes a batch before a line would take it past the limit.
The key `daemon_go_batch` marks a batch, and no other line of standard output has it: `daemon_go_batch_program` in `scripts/e2e/lib/daemon-go-job-run.sh` is the one place that writes it.
The cluster's log store keeps a batch as a `jsonPayload` whose one field is `daemon_go_batch`.
A line that `go test` printed that is not a JSON object is a string in the list.
A line that does not fit in a batch of 15,000 bytes on its own goes to standard output on its own and unchanged, as each line did before batching.
The batcher caps its limit at 16,383 bytes, so the container runtime, which splits a log line of 16 KiB or more, never splits a batch.
A line that the batcher cannot parse as JSON, such as one nested deeper than Python's recursion limit or one that holds `NaN`, is a string in the list.
When the batcher cannot start, the Job writes each line of `step-<n>.log` to standard output unchanged, as before batching, and prints one warning.
When the pod is stopped, the Job sends SIGTERM to `go test`, and from then on writes each line to standard output as soon as it reads it, so a line that reaches `step-<n>.log` reaches standard output too unless the pod is killed in the same instant.
The Job then waits until `go test` and every process that holds its output have ended, and exits on the signal.
When the pod is stopped before the runner starts, the Job ends the bootstrap's processes at once and copies `bootstrap.log` to the bucket as it exits.
When the pod is stopped once the runner has started, the Job also uploads a copy of `bootstrap.log` as it stands, while the runner stops its step and uploads the step's logs, so that the bucket holds `bootstrap.log` even if the kubelet's SIGKILL comes before the Job ends.
The copy is only a fallback: it is uploaded only if no `bootstrap.log` is in the bucket yet, so it never replaces the whole log, nor the log of an earlier pod of the same Job.
After a stop, the Job ends what is left of the runner's processes, such as a script step, so that none of them keeps the log open, and then uploads the whole `bootstrap.log`, without waiting for the copy.
A stop that comes once the Job has begun that last upload changes nothing.
The runner, each step and `go test` start with SIGINT and SIGQUIT at their defaults, so a step can stop a child with SIGINT, as `lib/daemon-go-job-fixtures.py` stops a Bazel build that runs past its timeout.
To read a pod's events back from the log store, read the pod's entries in timestamp order, oldest first, and unpack the batches, where `$project` is the project of the cluster that ran the pod and `$pod` is the pod's name:

```sh
gcloud logging read --project="$project" --order=asc --format=json \
  "resource.type=\"k8s_container\" AND resource.labels.pod_name=\"$pod\" AND resource.labels.container_name=\"test\"" |
  jq -c '.[] | select(.resource.labels.container_name == "test") | (.jsonPayload.daemon_go_batch | arrays | .[] | fromjson? // .) // (.textPayload // .jsonPayload | fromjson? // .)'
```

It prints one line for each line that `go test` printed, the same whether the store keeps that line in a batch or in an entry of its own, and one line for each other entry of the container, as before batching.
It unpacks only a `jsonPayload` whose field `daemon_go_batch` is a list, so a `textPayload` that looks like a batch stays one line.
Without `--order=asc`, `gcloud logging read` prints the newest entry first, and the jq then prints each batch's lines in order but the batches in reverse.
With `--order=asc`, `gcloud` sets no `--freshness` bound, so the read finds a pod of any day that the log store keeps, not only of the last day.

The client prints `RESULT <name> pass|fail|skip|missing|not_run packages=<packages> skipped_subtests=<count>` for each name of a Go step, `PASS script:<path>` or `FAIL script:<path> exit <status>, its output in <out>/step-<n>.log` for each script step, and a final `VERDICT pass|fail|skip`.
For a script step whose evidence archive is missing, it also prints `NO-EVIDENCE script:<path>: no <out>/artifacts/step-<n>/evidence.tgz; see <out>/step-<n>.log and <out>/step-<n>.stderr.log`.
`run.json` records nonzero subtest skip counts by step and test.
For a step of Envoy's packages, the Job runs the shared `database-skips.sh` checker on its JSON log if the tested tree contains `packages/envoy/scripts/database-skips.sh`.
It reads the allowances and opt-in targets of each package in that package's own directory, whatever directory the step runs in.
The checker reads the `EXPECTED_SKIPS` allowance from the tested tree, even when that tree predates the checker's machine result or holds each test as a bare word where this tree holds JSON.
The Job applies the table to every Envoy package, even where its Bazel targets do not run a skip checker.
For a whole package, the selections from the two database servers together are the inventory of that build.
A whole-package step checks for stale allowance rows in both plain and race builds.
It leaves out opt-in tests and tests that another CI build declares but this Job build does not.
The Job queries Bazel in the tested checkout and uses the CI Go target resolver to identify tests selected only by by-hand entry points or by targets tagged `ci-excluded`.
The client prints `NOT RUN BY CI` with the opt-in target for those tests.
An opt-in skip does not change a whole-package verdict.
An explicitly named opt-in test that skips makes the verdict fail, even when it is the only selected test.
The client prints each checked skip and its reason.
An allowed skip does not change a passing verdict.
An unexpected test or subtest skip makes the verdict skip, even when Go reported its parent test as passing.
If every checked test in a package skipped, the checker cannot prove a pass.
The client prints `UNVERIFIED SKIP` for those tests and returns the skip verdict if nothing else failed.
The Job records one disposition per skip in `run.json` under `database_skip_checks` and saves the checker's usual output in the step's stderr log.
The Envoy subtest skip counts come from those same skip records.
A failing or missing named test, a nonzero Go exit, or a checker error makes the verdict fail.
Otherwise a skip verdict names the tests and subtests that skipped: `VERDICT skip tests=<comma-separated names>`.
If tests could not run, that verdict also reports their count as `not_run=<count>`, and the client returns 4 even if the other tests passed.

When the tested tree has no `packages/envoy/scripts/database-skips.sh`, the client names the missing file once and says the Envoy database skip rule is not applied.
The Job still reports skipped tests and counts skipped subtests, but a skipped subtest does not change its passing parent's verdict.

The runner reads the top-level test events from `go test -json`.
For a named step, the runner reports the worst result among packages that emitted a result: fail, then missing, then not run, then skip, then pass.
A name with no terminal event is missing unless it was CI-only.
`verdict.tsv` records CI-only names as `NOT_RUN`.
With `--no-nats`, a daemon test or subtest that needs the missing NATS image helper marks itself as not run.
A reported test with that mark is `NOT_RUN` only if its parent test finished without a failure.
A failed test or subtest still makes the verdict fail.
A mark does not count as a terminal event for an unfinished parent.
A whole-package step requires one terminal result per inventoried test from Go's own package import path, except tests recorded as CI-only in `run.json`.
When Go lists the package under an import path other than the one `package_metadata` records, the Job stops before it runs the package's tests, without a verdict.
An empty whole-package inventory or an extra, duplicate, or wrong-package result stops the Job without a verdict.
The client checks the returned step and inventory before writing `verdict.tsv` to the output directory.
The package list names the packages that emitted a result, or the packages that did not run a CI-only test.
A nonzero Go exit makes the overall verdict fail even if every named test emitted a pass.
The client waits for the Job to complete before it reports the final failed-pod count.
The client prints the final failed-pod count and records it in `run.json`.
The Job counts disruptions and retries them within its backoff limit.
A nonzero test-container exit that is not a disruption fails the Job without retry.
The client prints the failed Job's reason and message.
It exits 3 unless the Job meets the cache-miss replay conditions above.
A client-side `gcloud` or `kubectl` call can fail for a moment on a loaded host.
Where gcloud is a snap, snapd can stop a call before gcloud runs, with an error that holds `transient scope`; kubectl runs gcloud as its credential plugin.
So the client makes every `gcloud` and `kubectl` call but the create at most five times, 15 seconds apart; each try of a `gcloud` call has the limit above.
It makes a call again after any failure for the reads of the prepush strace recorder, for the server dry run, for the generation read of each uploaded input and of each shared copy after its upload or update, for the list of the run's Jobs, for each read of the created Job or of its verdict, logs, `run.json` and artifacts, whose target exists, and for the write-back of `run.json`, which overwrites the bucket's copy.
It makes a call again only after snapd's failure for each upload, whose repeat after a success would fail its `--if-generation-match=0` precondition, for each Custom-Time update, which names the generation it read, for each delete, and for each read of an object that may not exist yet: a shared copy before its upload, `bootstrap.log`, the cache-miss marker, and the step logs copied at exit.
When a call fails five times, the client prints `giving up after 5 tries:` and the call.
A call of the second kind stops at its first other failure, with only that failure's own error.
The client discards this output for the first read of each shared copy and for the step logs copied at exit.
The client makes each create once and never repeats a create that failed.
The API server names the Job (`generateName`), and a create whose answer is lost may still have made it.
So after a failed create the client lists the Jobs that carry this run's label, which no other run's Job carries, and uses the one Job there is.
When it finds none or more than one, or cannot list them, it exits 3 and says which.
The client keeps a Job whose `Complete` or `Failed` condition is true, or that Kubernetes has marked `SuccessCriteriaMet` or `FailureTarget`, also when it exits 3 or a signal stops it, because the Job holds the run's result.
The one finished Job it deletes is a Job it replaces after a cache miss, which it deletes before it submits the replacement.
Kubernetes deletes a finished Job one day after it finishes (`ttlSecondsAfterFinished`).
When the client exits 3 or a signal stops it, it deletes the Job only while a read shows it unfinished: the delete names that read's uid and resourceVersion, so the API server refuses it once the Job has changed.
When the client cannot confirm the Job unfinished, it leaves the Job and prints the command that deletes it.
When the client started the create and holds no Job at exit, it looks for one by the run's label, because a create whose answer was lost, or that a signal ended, can still have made one.
It deletes or keeps the one Job it finds, as above; it prints the command that deletes the run's Jobs by label when it finds none or cannot list them, and names the Jobs when it finds more than one.
The client checks the artifact archive's stored size before download and its local size before extraction.
It refuses an archive larger than 1 GiB.
After successful extraction into `--out`, the client deletes the archive immediately.
The client exits 0 for a passing verdict, 1 for a failed verdict, 2 for invalid input or an input it refuses before it creates the first Job, 3 when it cannot obtain evidence, which includes a failed upload of the run's own pack, patch, tools or configuration, a failed render or server check of the first Job, and a `run.json` that does not record each `--build-dispatch` build with its SHA-256, and 4 for a skip verdict.

## Script steps

`--step 'script:scripts/e2e/<name>.sh'` runs an e2e script of the tested tree (`--ref` with any `--patch`) as one step: `bash scripts/e2e/<name>.sh` from the tree's root.
Script steps and Go steps mix, and the Job runs them in the order given.
The guards of Dispatch's results reads run this way: `script:scripts/e2e/verification-results.sh` and `script:scripts/e2e/results-many-heads.sh`.
The client refuses a path that is not `scripts/e2e/<name>.sh`, a script the tested tree lacks, and a script whose doc, `scripts/e2e/docs/<name>.md` in the tested tree, is missing or has no `Tools:` or no `Cases:` field.
Each field is one line, outside a code block, that starts with its name and lists backticked names of letters, digits, `_`, `.`, `+` and `-`, separated by commas.
`Tools:` names the commands the script needs, such as `` Tools: `go`, `bun`, `psql`. ``, and `Cases:` names every case the script reports, such as `` Cases: `c1`, `c2`. ``
The client refuses a doc with more than one line that starts with either name, an empty one included, or a line that names anything else, such as a path.
`config.json` records each tool once, in the step's `tools`, and each case once, in its `cases`.

Before the first step, a Job with a script step installs Go and Bun as the tested tree pins them with `lib/pinned-toolchain.sh`, which `dispatch-spec-job.sh` also runs ([The toolchain](dispatch-spec-job.md#the-toolchain)).
Go is the release of `ARG GO_VERSION` in `packages/daemon/docker/worker.Dockerfile`, checked against `ARG GO_SHA256` beside it.
Bun is the release of `.bun-version`, checked against the `bun-linux-x64` row of `.github/ci-tools.yaml`.
The Job then runs `bun install --frozen-lockfile` at the tree's root, as the e2e docs ask, and `run.json` records both releases and their digests in `script_toolchain`.
A release it cannot install, or an install that fails, stops the Job before the first step.

Before a script runs, the Job looks for each of its tools on the step's `PATH` with `command -v`.
It installs none: when one is missing, the step fails with exit status 127, its log names each missing tool, and the script does not run.
Each script runs with these in its environment.

- `DATABASE_URL` names a database of its own, `script_step_<n>`, which the Job creates on its primary PostgreSQL server: `postgres://postgres:ci@localhost:5432/script_step_<n>?sslmode=disable`.

- `TMPDIR` names a directory of its own on the Job's disk.

- The installed Go and Bun come first on `PATH`, and `GOTOOLCHAIN` is `local`.

- Each `--env` value and each `--build-dispatch` binary is there under its own name.

- `LEGION_E2E_CASE_RECEIPTS` names a file of its own, outside its `TMPDIR`, where the script writes the name of each case it reports, one to a line.

- Standard input is empty.

The Go tests' database and NATS variables, `DISPATCH_TEST_DATABASE_URL`, `BROKER_TEST_DATABASE_URL`, `DISPATCH_PG_STAT_DATABASE_URL`, `LEGION_TEST_PG_DSN`, `LEGION_E2E_PG_DSN`, `LEGION_TEST_NATS_URL`, `LEGION_TEST_NATS_MONITOR_URL` and `JOB_NATS_SERVER`, are not in its environment.
A script step uses no NATS server of the Job's, so pass `--no-nats` for a Job of script steps alone.
For a script step the client stages the Go module downloads of `packages/envoy`, which the e2e scripts build.
`step-<n>.log` holds the script's standard output and error; `step-<n>.stderr.log` holds the Job's own notes on the step.
After the script, the Job archives what the script left in its `TMPDIR`, where the e2e scripts make their work and evidence directories, as `artifacts/step-<n>/evidence.tgz`; a script that removes its work directory when it passes leaves an archive without it.
The Job writes the archive under another name and renames it once `tar` succeeds, so an archive that fails leaves none: a missing tool is named in `step-<n>.log` and a failed archive in `step-<n>.stderr.log`, and the client prints `NO-EVIDENCE` for the step.
The step passes when the script exits 0 and its receipts name every case the step declares.
A step whose receipts do not name every one of them is UNKNOWN: the Job fails, `step-<n>.log` and `step-<n>.stderr.log` name each case it did not see, and the client exits 3, which it already uses when it cannot obtain the evidence of a run.
A receipt of a case the doc does not declare, and a step whose configuration declares no case, end the Job the same way.
A step whose tools are missing keeps its exit status 127, since its script never ran.
`run.json` records each step's exit status in `step_exit_codes`.

`--build-dispatch NAME=<commit>`, repeatable, builds `envoy-dispatch` from another commit, for a control that runs a script against that commit's server.
`<commit>` is a whole 40-hex commit, and `NAME` an upper-case variable name that no other `--build-dispatch`, no `--env` and no runner-owned name takes.
The client refuses it when no step is a script step.
In the Job, before the first step, it fetches `<commit>` at depth 1 from the tested checkout's `origin` into a directory of its own, and builds it with `go -C <that directory>/packages/envoy build -tags testhooks -o <bin>/<NAME> ./cmd/dispatch` under `GOTOOLCHAIN=auto`, so that the Go that commit's `go.mod` selects builds it.
It exports `NAME=<bin>/<NAME>` to every script step.
A commit `origin` lacks, or a build that fails, stops the Job before the first step: `bootstrap.log`, which the client prints, names the commit, and the client exits 3.
`config.json` names each commit in `build_dispatch`, `run.json` adds the binary's SHA-256 there, and the client prints `BUILD-DISPATCH <NAME> commit <commit> sha256 <sha256>`.
For example, `verification-results.sh` runs the server `DISPATCH_BIN` names in place of its own build:

```sh
TMPDIR=/path/to/scratch scripts/e2e/daemon-go-job.sh --ref <a commit> --no-nats \
  --step 'script:scripts/e2e/verification-results.sh' \
  --build-dispatch DISPATCH_BIN=<another commit> --out /path/to/evidence
# → BUILD-DISPATCH DISPATCH_BIN commit <another commit> sha256 <sha256>
#   PASS script:scripts/e2e/verification-results.sh, or FAIL script:scripts/e2e/verification-results.sh
#   exit <status>, its output in /path/to/evidence/step-1.log
```

A control that needs a server change no commit of `origin` holds runs on the tested tree with `--patch` instead, as `verification-results.md`'s negative control does.
