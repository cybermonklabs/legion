# Dispatch load test

This harness drives Dispatch and Envoy APIs, notifications, dashboard streams and document editing on an isolated stack.
It replays captured writes or a saved production day against prepared data; the judge writes *REPORT.md* and *report.json*.

Choose the workflow that answers your question:

| Workflow | Use it to |
| --- | --- |
| [Local stack](#local-stack) | Compare builds or isolate failures on one Linux machine. |
| [Polls run](#polls-run) | Judge question-map and answers-poll latency at base/head commits. |
| [Open documents](#open-documents) | Hold a multiple of peak open documents and judge memory. |
| [Replay](#replay) | Replay captured writes on a restored seed, with optional simulated reads. |
| [Cluster copy](#cluster-copy) | Run a series, soak or replay on an isolated Kubernetes copy. |
| [VM deployment](#vm-deployment) | Drive the spec-loop on dedicated VMs and their database. |
| [Ten-times run](#ten-times-run) | Replay a saved mix at ten times on multiplied data and judge its limits. |
| [Results check](#the-github-fake-and-the-results-check) | Judge results reads and GitHub calls locally or at ten times. |

Past results: [historical readings](dispatch://INFRA-514/artifact/loadtest-historical-readings-2026-10-md), [CPU-quota and busy-box readings](dispatch://INFRA-592/artifact/loadtest-readings-cpu-quota-and-busy-box-md), [closed-issue readings](dispatch://INFRA-7294/artifact/loadtest-readings-of-closed-issues-md).
[Command help](#command-help) gives each command's flags, defaults, environment variables and output fields.

## Requirements

- Use quiet Linux for local runs: samplers read Linux process and cgroup data.

- Install the Go toolchain, `jq`, `curl`, `flock` and GNU `find` 4.9 or later.
  `stack.sh setup` builds the binaries and `nats-server`.

- Install a native PostgreSQL 18 whose bin directory holds `postgres`, `initdb`, `pg_config`, `psql`, `pg_dump` and `pg_restore`, with the extensions `vector`, `btree_gin` and `pg_textsearch` 1.5.1.
  The default is `/usr/lib/postgresql/18/bin`, as in the worker and browser images; `LOADTEST_PG_BINDIR` selects another.
  The stack installs none of these files and needs no Docker, Python or `uv`.

- Install `taskset` to pin the server or generator to a CPU list (the runtime must enforce the mask), and `git` to build a commit other than the checkout.

- Allow disk under `LOADTEST_ROOT` for binaries, Postgres data/templates and retained reports, logs and profiles.
  Its default is `dispatch-loadtest` under `TMPDIR` (or the system temporary directory).
  Use fresh PostgreSQL 18 data: another major's data is refused (`stack.sh --help`).

- Use one run at a time per `LOADTEST_ROOT`, the same root for every command of one local comparison, and stop the local stack when done.

Run examples from the repo root against **isolated test deployments**, never production.
Give credentials through help's file inputs, never command arguments.
Use absolute paths through the stack wrapper: the generator starts in `LOADTEST_ROOT`.

## Local stack

The local stack runs Postgres, a database latency proxy, NATS JetStream, the Envoy listener, and Dispatch on loopback.
Run one named step, inspect its results, then stop the stack:

```bash
packages/envoy/loadtest/run-step.sh smoke --events 1 --sessions 100 --requests 15
packages/envoy/loadtest/stack.sh status
packages/envoy/loadtest/stack.sh stop
```

The step script builds, starts and, if needed, seeds the stack; each step restores its database template, resets NATS and restarts listener and Dispatch.
It runs `envoy-dispatch migrate` before `/readyz` where supported; older builds migrate at boot (`stack.sh --help`).
The series builds once, resets between steps and writes one report:

```bash
packages/envoy/loadtest/run-series.sh
packages/envoy/loadtest/stack.sh stop
```

For comparisons, fix generator, seed, mix and limits.
Build and seed from this checkout; use `LOADTEST_DISPATCH_SRC` for the baseline:

```bash
packages/envoy/loadtest/stack.sh setup
packages/envoy/loadtest/stack.sh start
packages/envoy/loadtest/stack.sh seed
LOADTEST_DISPATCH_SRC="$baseline_checkout" packages/envoy/loadtest/run-step.sh before \
  --events 4 --sessions 400 --requests 60
packages/envoy/loadtest/run-step.sh after --events 4 --sessions 400 --requests 60
packages/envoy/loadtest/stack.sh stop
```

Both builds must open the seed.
Missing migrations refuse it; newer builds can migrate or backfill each restored copy.
Interleave at least five runs per build on one quiet machine and compare medians.

`run-step.sh --help` gives the schedule, restart and `--before-window` options; `restart-step.sh --help` restarts the listener.

### Read a step

Start with the step's *TABLES.md* in `LOADTEST_ROOT`'s runs directory; use summaries, logs and profiles to explain changes.
A step without a measurement window has an adjacent *.not-run.json*.
A *set aside* step kept or recorded no valid schedule and proves neither pass nor fail.
Unmeasured is not zero.
The record separates the Dispatch server's commit from the load-test image's own source commit and digest reference (`harness_commit` and `harness_image_ref`).
The image's build stamp or the binary's own embedded VCS revision supplies the harness commit; missing identity stays absent when a stored run is read again.

```bash
packages/envoy/loadtest/stack.sh loadgen tables -h
packages/envoy/loadtest/stack.sh loadgen step-check -h
packages/envoy/loadtest/stack.sh loadgen server-latency -h
```

`loadgen server-latency` judges each route's server time in *dispatch.log*: p95 ≤ 300 ms, p99 ≤ 1,000 ms, 5xx share ≤ 1/1,000.
With *summary.json*, it judges listed routes' 200s against their schedule.

### Conditional reads and server cost

Use `--route-mix routes-conditional.txt` on both comparison builds: baseline GETs plus GET-IF events/comments.
Route lines accept `<weight> <caller> <person|agent> <GET|GET-IF> <path>`.
GET-IF retains each reader/URL's ETag, primes twice before load (*conditional-prime.json*) and tolerates validated 304s; plain GET sends no validator.
Afterward, `stack.sh loadgen route-cost --step "$step_dir"` writes *route-cost.json*:
seven reads' server p95 and status counts over `[window_start, window_end)`.
Missing warm rows fail; no latency gate is added.
`loadgen route-cost -h` gives selection and refusals; [fixtures](testdata/route-cost/README.md) record expectations.

### Editors and the hold check

`run-step.sh --editors N` adds browser editors: Yjs peers on the document websocket, each typing into one of the first `--editor-docs` seeded specs.
They dial before the warm-up, and the step waits up to 2 min until every editor is synced (`run.log`:
`editors: <n> of <N> synced ...`), since an unsynced editor sends nothing.
An editor whose connection ends reconnects 1 s later with a new copy of the document and drops the edits the room had not stored, so a marker edit whose room closed with 4412 before storing it is lost, not resent.
Every 50th update is a marker; its durable latency runs from its send to the commit (not the WAL flush) of the transaction that stored its `doc_updates` row, read (`durable_probe.go`) from the row's copy that the trigger of [commit-trigger.sql](commit-trigger.sql) inserts in that transaction, since Dispatch rewrites a `doc_updates` row in place.
`stack.sh seed`, each step's reset and `cluster.sh`'s reset install the trigger, one small insert in each marker's transaction;
without it or `track_commit_timestamp = on` the probe does not start, and `editors.durable_note` says which.
Off the local stack the latency needs `loadgen` and Postgres on one clock. *summary.json* gives each marker's relay latency less its durable latency (`editors.delivery_over_store_ms`, over `editors.paired_markers`;
below 0, a delivery before the commit), each marker found and delivered or not (`editors.marker_deliveries`), and the edits read that the store never held (`editors.markers_delivered_not_found`). *TABLES.md*'s Store wait parts table reads `dispatch_rooms.hold_ms` on a build that serves it;
its Hold check judges each step with editors on the hold's own part, delivery beyond the store and delivery with the longest store wait (`hold_check.go`), and `loadgen tables -h` gives their limits and floors.

### Polls run

`polls-limits.sh` measures Dispatch's two polls, the question map and the answers poll, at ten times production's mean rates (`routes-polls.txt`), at a base and a head commit on one seed, and a negative control.
The seed is the stack's with the poll fixtures added (`stack.sh seed --polls`, which runs `loadgen seed-polls`); `polls-check.sh` checks the fixtures before each step's window, and `loadgen server-latency` judges each polls step.

```bash
packages/envoy/loadtest/polls-limits.sh "$base" "$head" "$out"
packages/envoy/loadtest/polls-limits.sh "$base" "$head" "$out" --step control --control-src "$head_copy_with_change"
```

Run it from a checkout of the head.
`polls-limits.sh --help` lists its steps, files and verdicts.
### Open documents
`loadgen open-docs` holds a multiple of production's peak open documents on Dispatch, each with its row's size and typing sockets.
It carries `open-docs-2026-11-30.json` ([Standing inputs](#standing-inputs), from `loadgen open-docs-day`); `loadgen open-docs-reading` prints it.
`loadgen open-docs-series` records Dispatch memory and open documents; `loadgen open-docs-judge` requires each process below 80% memory and documents at least 95% of target from warm-up through the window, with no missing reading.
On the cluster copy, `cluster.sh open-docs`, `--open-docs M`, and the pre-window phase (`loadgen open-docs-lists`) use the binary's reading, and `cluster.sh` reads its rows and bands from `loadgen open-docs-reading`.
Each command's `-h` gives its rules, files and fields.

## The embedding gate and the stub embedder

`loadgen seed-finish -url <dispatch-url> -token-file <path>` waits for meaning-search coverage after the seed, with `-embed-timeout` bounding the wait.
`loadgen stub-embed` serves Dispatch's Azure embeddings contract over HTTPS, with a generated certificate written to `-cert-out` for Dispatch's `SSL_CERT_FILE`.
It returns deterministic 1,536-dimensional vectors and checks the API key, API version, input kind, dimensions and batch limits.
`-throttle-every N` refuses every Nth decoded batch with HTTP 429.

Query calls (`input_type` `query`) use `-sample`, or the stated `-latency` fallback and `-no-record` reason.
Document batches (`input_type` `document`) use `-documents-latency` independently.
The `/loadgen/served` counters and `-describe` output distinguish `embed` queries from `embed_documents` batches.

`-query-delays <file>` adds a delay from the file to each successful query call, independently of those answer times: it deals the file's delays in a random order, each once before any repeats, so a short window keeps the file's quantiles.
The file holds one whole number of microseconds, 0 or more, per nonblank line: the non-null `embed_us` values of `GET /api/v2/search-records` for the measured window.
Where a server sends each search's text in two calls at once and takes the first answer, `embed_us` is the time of that answer: put `pairs` on the file's first line, over the times of at least 1,000 searches.
The calls of one text that arrive within 250 ms of its first then wait one draw, and the judge's reading records `pairs`; without that line each call draws its own.
Read every page of the window, since the route returns at most 500 records per page; `jq -r '.items[].embed_us // empty'` extracts each page's values.
A missing or unreadable file, an invalid or negative value, and a file with no times are refused before the stub takes its port.
Each drawn call's log line ends `, query delay <n>us`, including when its caller cancels during that delay.
Document batches and refusals draw no query delay.
Without `-query-delays`, no extra delay is added; with all timing options unset, every call is answered at once.
Each decoded request's line names its model as `model "<name>"`, so calls to two deployments can be counted separately.

```bash
packages/envoy/loadtest/stack.sh loadgen stub-embed -key-file "$embed_key_file" \
  -cert-out "$embed_certificate" -query-delays "$query_delays_file"
```

`LOADTEST_DISPATCH_ENV` can name a file containing these settings for the local stack:

```text
DISPATCH_EMBEDDER=azure
DISPATCH_AZURE_EMBED_ENDPOINT=https://127.0.0.1:8443
DISPATCH_AZURE_EMBED_KEY=<the key in the stub's -key-file>
DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE=1000000
SSL_CERT_FILE=<the stub's -cert-out>
```

## Replay

Use the [replay manifest](replay-2026-10-26.json), matching bundle and seed dump.
Search Dispatch for a manifest part's name without its archive suffix.
Set `LOADTEST_REPLAY_ISSUE` to its issue, and `DISPATCH_URL` and `DISPATCH_TOKEN_FILE` for downloads.
Replay sends writes only to the local stack.
Run one replay step, not a series:

These examples run both builds on one seed, so neither build may still run one of the ten one-time fills that Dispatch has retired.
A build runs none of them when `git merge-base --is-ancestor fd07553d <commit>` exits 0.
An older build needs a seed of its own: name it in `LOADTEST_DISPATCH_COMMIT` or `LOADTEST_DISPATCH_SRC`, run `stack.sh setup` and `stack.sh seed --force`, then its steps.
On the seed of a build that has dropped the fills' tables it cannot start; on a newer seed that still has them it would run its fills, and send its older SQL until they end, while a step measures it.
`run-step.sh` refuses that pair only where the older build lacks a migration that the seed holds.
Nothing checks that an older build's fills ended on its own seed: before its steps, run the query under Migrations in `docs/site/src/content/docs/dispatch/running-dispatch.md` on `dispatch_seed`, without the tables that its schema lacks.
It has to answer `0`, and no wait changes the answer, since `seed` stops Dispatch before it names the database `dispatch_seed`, and each step runs on a copy.
On another answer, run that older Dispatch on `dispatch_seed` itself: after `stack.sh reset`, run `stack.sh stop dispatch`, set `dispatch_db` to `dispatch_seed` in `$LOADTEST_ROOT/stack.json`, and run `stack.sh start-dispatch`.
Once the query answers `0`, run `stack.sh stop dispatch`, then the steps.

```bash
export LOADTEST_REPLAY_ISSUE DISPATCH_URL DISPATCH_TOKEN_FILE
packages/envoy/loadtest/run-step.sh replay-sample --replay --rate 0.05
packages/envoy/loadtest/stack.sh stop
```

The step builds and starts the stack, verifies and restores the inputs, and prepares a template for the Dispatch build under test.
It prepares only the seed dump whose SHA-256 `loadgen replay-creator-sql` accepts, giving its project creation to `person-seed` before the first migration, and reuses a template only where its record holds that preparation (`fixture_preparation`).
On the cluster copy, `replay-prepare` does the same, each replay step keeps *replay-prepared.json*, and the report prints its changed-event count, or *Unrecorded* without one.
It then resets from that template and replays every write of each selected issue within the chosen window, and writes the step tables; the source log holds writes alone, so any reads the replay adds are simulated.

`cluster.sh prepare --seed-manifest` also takes a seed whose manifest says `creator_event_prepared`: its dump holds that preparation, and may hold several projects.
It takes such a seed only where a *replay-\*.json* file beside this one names its `dump_sha256` and says the same of it.
`loadgen` carries those files, so add a new seed's manifest here, run `bazel run //:gazelle`, and build the loadtest image from that commit.

`stack.sh --help` gives the procedure to compare two Dispatch builds with replay, and `replay-get --from-dir` for parts you already have.
After restoring the bundle, inspect the plan without sending load.
The following uses the default root if `LOADTEST_ROOT` is unset:

```bash
packages/envoy/loadtest/stack.sh loadgen replay-plan \
  -replay-inputs "${LOADTEST_ROOT:-${TMPDIR:-/tmp}/dispatch-loadtest}/replay/bundle" \
  -replay-rate 0.05
```

For replay in Kubernetes, prepare the same inputs with the cluster script after bringing up the copy.
See [Cluster copy](#cluster-copy).

## Cluster copy

Use a dedicated namespace with permission to manage the copy's workloads, Jobs, Services, Secrets and volumes.
Check quota and storage against `cluster/cluster.sh --help`.
The worker needs `kubectl`, `gh` and read access to the deployment repo; help lists other tools and prebuilt binaries.
Use a Dispatch commit with an image and production's Postgres major.
Supply a stored-order checker commit if that build lacks one.

Set `LOADTEST_BILLING_LABEL_KEY`, for example to `accounting.example/session`, to label each pod of the copy with the session that runs `up`; `--attribute-spend` refuses to start without it.

Run the quick profile first:

```bash
packages/envoy/loadtest/cluster/cluster.sh all \
  --namespace "$test_namespace" --storage-class "$storage_class" \
  --dispatch-commit "$dispatch_commit" --pg-major "$pg_major" \
  --production-repo "$deployment_repo" --file-store-no-record "$file_store_why" \
  --chat-no-record "$chat_why" --gateway-no-record "$gateway_why" \
  --broker-no-record "$broker_why" --identity-no-record "$identity_why" --profile quick
```

`all` brings up and seeds the copy, runs the series, the soak and, given usable inputs, the replay phases, collects the results and tears the copy down.
Choose the full profile for the longer windows and refinement steps.
The cluster copy uses a runner pod for load and separate Postgres, listener, dispatch-listener and three-pod NATS hub pods.
Dispatch calls `dispatch-listener`, which runs Dispatch's own image; sessions, webhooks and the driver use `listener`, which runs `--listener-image`.
When `--registered-session-multiple` is below `--session-multiple`, Dispatch calls `session-list` instead: its `roster-front` forwards to `dispatch-listener` and adds only the unregistered sessions to the lists.
The second listener requests and limits 500m CPU and 1Gi memory, matching the live production `dispatch-listener` Deployment.
`REPORT.md` names each listener's mean CPU, its CPU limit and its share of that limit; a full listener is reported without a new void rule.
Postgres defaults to production's tier (`up --pg-cpu`, `--pg-memory`, `--pg-compute-class`), and Dispatch to one server of 16 CPUs and 32Gi (`--dispatch-replicas`, `--dispatch-cpu`, `--dispatch-memory`).
The runner takes 8 CPU and 16 Gi, or `up --runner-cpu`, `--runner-memory` and `--runner-compute-class`: a neighbour load at ten times receives some 80 GB a minute, more than a shared node gives one pod with room to spare.
`--pg-volume`, or `--source-size-gib` × `--claim-multiple`, sizes the Postgres claim with 30% free.
`--nats-image` sets the hub's NATS image, and `--nats-volume` each hub claim; a persistent disk's speed grows with its size (`cluster.sh -h`, "The hub's data volumes").
With `up --database cloudsql`, the run's database is one outside the pod, named by `--db-host`, `--db-port`, `--db-instance` and the login Secret `--db-login-secret`; the target guard refuses production's address and any instance outside `--instance-prefix`.
The runner uses credentials made for this copy.

**The migrate step.**
`up` probes Dispatch's image for `envoy-dispatch migrate`.
When present, every Dispatch start (`up`, step reset, `copy`, `start --reuse-copy`, `redeploy`, `replay-prepare`, `--fleet`, `--rollback-after-ddl`) and roll (`rollout`, `replay-mix --rollout-at`) first runs `migrate-<deployment>` (`manifests/dispatch-migrate.yaml`), then starts servers with `DISPATCH_MIGRATE_STEP=on` and waits for `/readyz`.
A failed Job stops the command and logs to `logs/migrate-<deployment>.log`.
Builds without `migrate` migrate at boot and wait for `/healthz`; `up --no-migrate-job` skips the Job.

**The layout.**
`up --layout split` runs `dispatch` (`api,rooms`) and `dispatch-worker` (`worker`) with separate replicas, sizes and pools (`--api-replicas`, `--api-cpu`, `--api-memory`, `--api-pools DISPATCH_POOL_SIZE_SHARED=48,...`, and `--worker-*`), saved in *state.json*.
Load Services target only `api` pods; cgroup samples name each Deployment.
The servers of a Deployment run on a node each and, where there are several, in two zones or more, as production's do.
A build whose `envoy-dispatch settings` list no `DISPATCH_ROLES` ignores the roles, so `up` refuses to split it.
Default `--layout all` runs one Deployment whose servers each take every role: `--dispatch-replicas` of them (1), each of `--dispatch-cpu` CPUs (16) and `--dispatch-memory` (32Gi).
`replay-prepare` requires `--layout all`, while `replay-mix` refuses `--fleet` and `--rollback-after-ddl` under `split`.
`replay-prepare`, `step`, `series` and `soak` refuse several servers of `--layout all`; the command `all` always brings up one.
`--grace-seconds` (35) and `--prestop-seconds` (5) set pod shutdown; both 0 disable production shutdown.

For a manual step, replace `all` above with `up`; then seed, run, collect and tear down:

```bash
packages/envoy/loadtest/cluster/cluster.sh seed --namespace "$test_namespace"
packages/envoy/loadtest/cluster/cluster.sh step --namespace "$test_namespace" smoke 1
packages/envoy/loadtest/cluster/cluster.sh collect --namespace "$test_namespace"
packages/envoy/loadtest/cluster/cluster.sh down --namespace "$test_namespace"
```

For a manual replay, use `replay-prepare` then `replay` in place of `seed` and `step`, with the artifact access of [Replay](#replay).
Browser typing, an option of a manual step or replay, needs a copy brought up with `--browsertype-commit`.
The reports are under `LOADTEST_CLUSTER_ROOT` on the worker.

Keep run commands in the PID namespace that started the copy.
Use `status` to inspect the lock and `hold` to keep an idle copy for later steps.
If a worker dies, a stale heartbeat does not prove abandonment.
Confirm that the run is abandoned before using `down --run ID` to delete its resources.

The sampler stops its role loops, pod lookups and exec streams before exiting after heartbeat loss or a TERM from `down`, including timeout-wrapped calls in other process groups.

## VM deployment

Use the [example deployment file](vm/deployment.example.json) to prepare a private configuration for a provisioned VM and Cloud SQL test deployment.
The file names the machines, container image digests, test database and its template, credentials, load parameters, and production addresses that must be unreachable.
The driver needs OS Login and a built generator at the path named by the config.
Build it with `packages/envoy/loadtest/stack.sh setup` if using the default path.
Keep the filled-in file outside the repository with permissions restricted to its owner.

Start the containers, verify the deployment and its isolation, prepare the seed, then run one step or the series:

```bash
packages/envoy/loadtest/vm/vm.sh up --config "$deployment_config"
packages/envoy/loadtest/vm/vm.sh check --config "$deployment_config"
packages/envoy/loadtest/vm/vm.sh seed --config "$deployment_config"
packages/envoy/loadtest/vm/vm.sh step --config "$deployment_config" smoke 1
packages/envoy/loadtest/vm/vm.sh collect --config "$deployment_config"
packages/envoy/loadtest/vm/vm.sh down --config "$deployment_config"
```

Stop if `check` reports a mismatch; use `series` in place of `step` for the full grid.
The seed holds the baseline and spec-loop populations, and a later run can adopt a complete one.
The workload runs on the load VM and resets the database and NATS state before each step.
Reports are collected under `LOADTEST_VM_ROOT` on the worker; `down` stops the containers, not the machines or database instance.

## Ten-times run

This workflow separates copying the data, replaying the workload, and judging the run.

**The copy.**
A fenced CronJob in the deployment repository dumps production's `dispatch` database at one snapshot with every credential column masked, plus an ordered SHA-256 manifest under its own prefix.
`cluster.sh restore --dump-bucket <bucket> --dump-prefix dumps/<snapshot>/` loads it into the copy's Postgres pod (production's major version, CPU and memory) as ServiceAccount `dispatch-copy-restore` (`--restore-service-account`), the namespace's only bucket reader, mounting only that prefix read-only via Cloud Storage FUSE CSI.
`loadgen restore` refuses manifest/part mismatches, snapshots over 24 h old, or missing Postgres extensions before loading, creating extensions before tables.
Before the first paid preparation, and again when either commit is another, `restore-proof.sh <release> <head>` proves that the head's migrations run on a restored dump of the release that production runs:
it restores that release's empty schema with `loadgen restore` on a new local server, as a login that is no superuser, and prints the last migration, the owners and the views read, or the migration that stopped.
On a machine for heavy runs the manual target `loadtest_restore_proof_run` runs it with the two commits of `restore-proof.request` at the repository root.
`cluster.sh copy` multiplies rows per project by `--multiple` (or the smallest multiple reaching 10× per item kind;
`cluster.sh --help`), scrubs private text, renames private project keys (recorded renamed in *copy.json*), and ranks source and copy;
each replica holds its own workflow plans and runs. *copy.json* records the dump, restore start, multiple and its rule, and ready time.
On an unrestored database outside the pod, `--recovery-point` and `--build-start` supply the snapshot and build start;
`start --reuse-copy` restarts a finished copy.
`loadgen copy -scrub-only` ends a copy after its scrub, before a multiple is chosen, so one scrub serves several copies of the database's disk.
Finish each of them with the same `-copy-id` and its own `-multiple N` (1 or more, once), by a build with the same scrub, before a server runs on it.
Its times count from the start of that second run; *copy.json* keeps the scrub's start as `scrub_started_at`.
Until that run ends, the database still holds production's session titles, session group names and token names, the directory, host, machine, tmux session and pane of each origin, and the titles in delivery errors and delivery events.
The disk also holds old row versions, index pages and log from before the scrub, which a superuser can read after that run too.
A copy of the disk also takes every other database of the server, above all the ranking copy `dispatch_rank`, a file copy of the unscrubbed source.
While the server holds one, `-scrub-only` records its scrub and ends with an error that names it: drop it (`loadgen copy -drop-rank-copy`), run the same command again, and copy the disk after that.
Keep the database and each copy of its disk as closed as the dump.
Each part ends by emptying PostgreSQL's statistics of every table and analyzing it, since they hold values that the scrub and the shift replaced; `-check-complete` requires that step.
*copy.json* and the copy's census name the commits that built `loadgen` for each part (`builds`), and the copy prints a line where they differ: the digests below leave out what the multiply replaces (*copy_multiply.go*).
Before its scrub's first write, a copy records digests of the scrub's code and rules, its seed and its `--private-projects`.
A resumed or reused copy whose scrub left no such record, or was made with others, is refused: restore the dump afresh and copy it under a new copy id.
Any change to the scrub's code, paused triggers or kept words, other than to a comment, makes earlier copies refuse.
The digests cover neither what the scrub calls in Dispatch's own packages, above all the document reader, nor the migrations, whose check and enum words the scrub keeps.
Before another image reuses a copy, compare both between the two commits; where they differ in what the scrub uses, restore the dump afresh and scrub it again.
The scrub replaces the projects that were private at the recovery point.
One that production closed later stands in the copy as it was written, so each command that makes a copy of production's data, starts one again or opens a window on it takes `--public-projects FILE`, and refuses a copy with a project that the file lacks.
Read the file in production, where every project's row is visible to the login:

```bash
psql "$PRODUCTION_READ_DSN" -XAtq -v ON_ERROR_STOP=1 -f packages/envoy/loadtest/public-projects.sql >public-projects.json
```

It holds the time of the reading and the keys of the public projects, never that of a private one or of one whose switch to private stands, and is good for 24 hours; an older, future, empty or unreadable file is refused.
A project that production made since the recovery point stops nothing, and a made-up seed needs no file.
The refusal gives the number of closed projects, no key, and the command that deletes the copy: delete it and take a newer recovery point, whose dump marks them private. Nothing deletes a copy by itself.
A project made by hand on the copy, as for `--create-project`, counts as closed unless its key is public in production.
`derive` takes the file, since it keeps one more copy; `recall` takes none, since it starts no server, keeps no copy and reads an instance that a checked command made.
When the scrub's rules change, take down each run that an older image opened, and start its campaign again with the new image: the check uses the `loadgen` that `up` put into the run.
Take down each run that an older `cluster.sh` seeded, too: `step`, `series`, `soak` and `open-docs` reset it from `dispatch_seed` and mark it as made up.
Load data by hand only into a new run: over data marked as made up, the check does not look at the database.
One copy at a time works on a database: from before it looks for a census until it ends, it holds a lock there on a session of its own, `loadgen-copy <copy id>` in `pg_stat_activity`.
A second one, with the same copy id or another, is refused at once with the name of that session.
Postgres frees the lock when the copy ends or its process dies; a copy that loses the session stops, and can go on under its copy id.
A database that holds one copy's census refuses every other copy id before it applies a migration or changes a row, and one that holds two refuses both, `-check-complete` too.
Until the scrub saves its first step the rows are still the source's: a second id could count and scrub them, and the first could then not go on. After that step no second id can go on, since the names that the scrub replaced cannot be classified again.
Go on with the copy id that the refusal names, or restore the dump afresh and copy it under a new one; a restore that no copy has counted takes any id.
A source whose server had not ended a move of a project's meaning vectors at the recovery point is refused before anything is written: a partition detached from `meaning_vectors` holds vectors that the copy would lose, and a `meaning_vectors_p_*_unchecked` table holds none and shows a move whose check had not ended.
Take another recovery point, or, where each project with such a table is public, run that server's Dispatch on the restored database until its pass over the partitions has ended, and then start the copy; a project that is not public stops the copy after that pass too.
A copy that stopped after its own rename ends such a move itself.
The scrub first empties the stored keys of row security (`copyEmptyColumns`) in each table that holds one, and a table without one is only read.
A start that goes on with a stopped scrub empties them again, since a migration that it applies first can turn such a trigger on and write rows.
With `-stored-keys carry`, the default, the multiply then has the server's own fill (`Store.FillKeys`) write them once, before the first replica, and each replica takes over its source's: only a session's id changes to the replica's session.
The copy then holds a row of `agent_sessions` for each session of its events, and `key_fills` with each step done.
*copy.json* records the rows, the seconds and the bytes of write-ahead log of each step in `key_fill`.
The fill has one walker, and no replica is written before it has ended; a multiply that stopped in it goes on where it was.
The scrub pauses the server's own background fill in `key_fill_control`, and the multiply ends that pause once every step has ended, every replica is written and the triggers are on again.
A server takes the keys for whole only then, so `-check-complete` refuses a copy with `carry` whose fill is paused or has a step that has not ended.
With `empty` the fill stays paused, so no server starts one during a run, and `-check-complete` refuses a copy where it is not.
*copy.json* records `carry` or `empty` as `stored_keys`, and a resumed multiply with the other value is refused.
A copy that `-scrub-only` ended takes the value of the run that multiplies it.
The triggers that fill the keys are off from the start of the scrub until the multiply ends, except in that fill and, with `carry`, in the tables whose rows the multiply does not take from a source row with keys (`copyStampedTables`).
With `empty` they are off again while `copy-fills` writes `search_items`.
With `empty`, or a schema without `key_fills`, a row of the copy has no stored key until a server writes it.
The one exception is a migration that writes rows at a start after the scrub has ended: the copy keeps the keys that it stores, which can name only the replacements that the scrub made.
The three triggers that a running server installs to count the writes of `embeddings` are off during that fill alone, which refuses to add rows to another table.
Each trigger ends in the normal mode, so the copy refuses a source that has one off or in another mode, and `-check-complete` refuses a copy that does.
In a table without such a trigger no server fills these columns, so the copy refuses a source with a value in one there.
It also refuses a source with a comment that has a `direct_session_id` or a `broadcast_id`: the schema admits such a comment one release before a server writes one, and the scrub's rules would take a private conversation's text for public.
Before a real copy, count the rows of `embeddings` with a stored key: `select count(*) from embeddings where num_nonnulls(subject_project, owner, parties, target_project_keys, target_owner_required, target_parties, copied_project_keys, copied_owner_required, copied_parties) > 0`.
Each of them goes into the HNSW indexes once more, since the scrub empties its keys before the multiply drops those indexes.
After migrations, before its census or any scrub or multiply step, every copy checks the live table and column catalog against its rules.
The same check runs again on resume; an unclassified column stops the copy with its table and column name, before a progress row or copied row is written.
It then runs *dump-counts.sql* once and records the counts in *copy.json*.
A project that is not public or whose switch to private stands, an issue or a document that only its author may read, a removed one too, or a document version that is stored packed, which the multiply cannot repeat, stops the copy before a source row is changed.
Logins that private rows alone hold, document versions whose text cannot be read, and a version pass that is not finished are only reported; `psql -X -f` runs the same file on any restored dump.
When the Dispatch image's migrate step has already completed, `loadgen copy -image-migrated -after-copy-fill search_items` checks compatibility before writing and does not run its compiled migrations.
It requires the complete version/name/checksum ledger of a supported server, a copy rule for every public table or its partitioned parent, and the triggers and functions that maintain the tables no longer filled by boot work.
The recognized migration ledgers are the `copy-ledger-*.json` files; recognizing a ledger does not bypass the table, column or behavior checks.
The `loadtest_copy_target_catalog_test` target checks table and column coverage against each server catalog under `testdata/fillcompat` and expects exactly the refusals that the `refusals.txt` beside it names.
A change that adds a rule for one of them removes its line there; the runtime guard refuses the same unclassified tables and columns before copying.
This mode records `image_migrated` in *copy.json* and leaves the search rebuild to `copy-fills`; copy ranking and `-mark-ready` recheck the ledger and require that copy's `search-fill` success record, even when a later invocation omits `-image-migrated`.
Image-migrated copies leave `text_trees` and its fill cursor empty by default, for the server's native fill.
`-write-display-trees` explicitly uses the load generator's parser instead, and *copy.json* records that choice as `write_display_trees`.
A resumed multiply must keep the same choice; completion requires the load generator's tree receipt only when that choice requested it.
Ordinary copies keep their existing display-tree build.
Before the multiply, after migrations and the scrub, this mode saves `search_sources`: eligible issue, document, comment, ask and message counts in the census progress record and *copy.json*.
A resumed copy keeps that baseline instead of counting already-multiplied rows.
Before the multiply, `cluster.sh prepare` runs `loadgen copy-fills -before-multiply`, which counts by kind the rows of the dump's own `search_items`, the eligible items and the items still in `search_items_queue`, and writes the counts into *prepare.json* as `search_items_before_multiply`.
A kind with no row counts 0, and for a database with no `search_items` the field says so.
The eligible documents leave out uploaded files: `text_files` counts those, and `text_files_unsearched` those of them with neither a row nor a queued write of it, which are all of them where production runs with `off`.
Rows that differ from the eligible items stop nothing: the dump's index can be stale, and the copy's is written anew.
Only a kind that `search_items` holds and the copy does not fill stops `prepare` before the multiply, because the copy would lack that part of production's search.
A stopped multiply accepts disabled triggers only from its own unfinished pause record, with the same copy ID and multiple.
The multiply restores them before it ends; completion, copy ranking, `copy-fills` and `-mark-ready` still require every required trigger enabled.
A resumed multiply refuses to go on from a pause that left on a trigger which this program pauses, and names the trigger: copy the dump again from its start.
The pause itself is refused while a trigger that the program does not name can still write an order boundary (`EventBoundaryCols`) before an insert.
With an image-migrated copy, `seed-finish` first waits for the last-started server's display-tree fill cursor to finish.
It then refuses missing trees among that fill's eligible texts, using its recorded cutoff, the preceding 30 days and the native source kinds.
Document versions are outside that fill; their first display reads store their trees.
The check logs the native parser version, cutoff and eligible text counts by kind.

The copy holds the text of each uploaded text file (`file_text`), with made-up words where the file is private.
A file whose text the source still owes is owed in each replica too. Where its bytes are only in production's file store, a server on the copy cannot read them: the text stays owed, and the server tries again after waits that grow to a day.
In a replica the issue keys in a file's text are the replica's own, while the stored file keeps those of its source.
By default it also holds the file's row of `search_items`, as a server with `DISPATCH_FILE_SEARCH=all` writes it.
For a copy of a production that stays at `off`, give the multiply `-file-search off`, and it writes none; a schema whose server cannot search files gets none either.
*copy.json* records `all` or `off` as `file_search`, a resumed multiply with the other value is refused, and `-check-complete` refuses a text file without its row only in a copy that records `all`.
PostgreSQL can refuse to index a file's text (an error of class 54), and the server then writes no row for that file either. The multiply and `copy-fills` leave such a file out, log its id with the error's code, and record it. `-check-complete` accepts exactly the recorded files, and prints how many they are, how many files hold a text and how many still wait for theirs.
Run each server of a copy that records `all` with `DISPATCH_FILE_SEARCH=all`: with `off`, its default, a server deletes the row of each file that is changed, renamed or moved.
`cluster.sh` refuses such a copy where the run's servers would have another value or none, `uploads` among them: `tenfold --reuse-copy`, `shape`, `failover` and a `run-job` of these before they create anything, and `start`, `redeploy`, `rollout` and `replay-mix` before they start or stop a server.
Each of them also refuses a record that is not one JSON object, as it cannot tell what the copy needs.
Give the setting with `--dispatch-env`, or with `--production-env` for a build that may not have it.
`copy`, `tenfold` and `prepare` set it themselves on the servers they start on the copy they made, where the build lists it, and refuse another value.
`loadgen campaign` refuses at its start a table with a shape whose `dispatch_env` does not set it to `all`, and names the shapes.
Run each server of a copy that records `off` with `off`: with `all` it writes the missing rows in the background for days.
A server built before cybermonklabs/legion#17938 has no such setting and searches files always, so it fills a copy that records `off` by itself: make a copy for it with `all`.

Keep Dispatch stopped after the multiply, then run `loadgen copy-fills -dsn-file FILE -target cloudsql|incluster -copy-id ID -out DIR -image-migrated -after-copy-fill search_items` with the same target guard flags as `copy`.
The command runs the harness's compiled search fill in bounded transactions, with its cursor in `loadtest_fills`, and prints each committed batch.
Each batch commits its rows, cursor and removal of those items from `search_items_queue` together.
It leaves other queued work and entries for items it did not write for the server's workers.
The target's insert triggers maintain word counts and long-text BM25 terms.
The command compares all five counts from live source tables with the recorded source times the multiple and with `search_items`.
Only equal counts produce the `search-fill` success step and remove the cursor schema.
`copy-fills.json` records these counts, start and end times, and measured rows per second overall and by kind, uploaded files apart from documents as `file`.
Before any server starts on the database, run the same guarded command with `-mark-serving` instead of `-copy-id ID -out DIR`; the cluster scripts do this for each start path.
The mark follows the database's newest image-copy census, requires that copy's successful fill, and survives cloning. Before a census exists, it does nothing.
The serving mark checks the target guard, the newest image-copy census and its matching success record, but does not recheck the older build's migration ledger.
Until that mark, a repeat checks counts without rewriting rows. A mismatch removes success, records the refusal, and requires a fresh copy; repeats return the same refusal.
After the mark, repeats accept the recorded success without recounting rows that a running server can change. A served copy without that success is refused by copy ID.
Start Dispatch only after both commands exit successfully, then let `seed-finish` wait for its remaining queues and boot work.

A server with the job `search upkeep` counts every search window and issue once, and no server embeds before that count ends.
One statement of the count may run 30 minutes; the server starts a count that was cut from its beginning, and records no end for it.
The count must be part of a saved database, so `seed-finish` waits for it first, and `seed-finish -only search_upkeep` waits for it alone.
It logs the times of the starts it saw and of the end (`search_upkeep count:`), and stops after the second start without an end.
A template, a freeze and a copy whose `copy.json` names `ready_at` are refused while `search_upkeep_state` does not read `marking and activated_at is not null`.

The fixtures under `testdata/fillcompat` contain the target's migrated schema and rows from its own compiled queue worker.
On a heavy-run machine, `FILL_COMPAT_OUT=DIR bash packages/envoy/loadtest/testdata/fillcompat/regenerate.sh FULL_SERVER_COMMIT` generates them twice and refuses, by name, any file (the database, the catalog or a file of expected rows) that differs between the two.
The manual `loadtest_fill_fixture_generate` target is a fixture generator, not a test; its 1,800-second bound does not change the 60-second check deadlines.
On a heavy-run machine, `bash packages/envoy/loadtest/testdata/fillcompat/server-step.sh SERVER_COMMIT --out DIR [--previous COMMIT]` writes one server's ledger, fixtures, registration, checksums and decision report to a new `DIR`.
Exit 0 means that every file was written and nothing is open; exit 3 means that every file was written and `report.txt` names the open decisions; any other exit means that nothing was written.
Without `--previous`, it compares against the newest other server whose ledger the tree holds, by newest migration version and then by migration count.
The manual `loadtest_server_step_generate` target reads `SERVER_COMMIT [--previous COMMIT]` from `server-step.request` at the repository root and writes to its test outputs.

The copy's two probe projects, `PROBEA` and `PROBEB`, are public, since production has no private project and Dispatch answers by other paths while one exists.
`cluster.sh probe-visibility --namespace <ns> private` makes both private for a replay with `--probe`, and `public` sets them back.
`replay-mix --probe` is refused while either is public; `replay-mix` without it, and `prepare`'s freeze, are refused while the copy holds a private project, a project whose switch to private stands, or a limited member.
A switch stands until its project has a newer row with state `cancelled` in `project_privacy_preparations`; making the project public in `projects.visibility` does not end it, and the refusal says so.
`tenfold --probe` and `shape --probe` make the two private themselves.
No write of the replay or of the open-documents drive goes to either project, so the counts that *copy.json* records for the probe hold after an unprobed replay.
See `cluster.sh restore --help`, `cluster.sh copy --help`, `stack.sh loadgen restore -h` and `stack.sh loadgen copy -h`.

**The title check.**
Before the time shift, `loadgen copy` samples session titles and origin folders of 24 characters or more; after it, and before any replica, it counts the rows of every column that still hold one.
A column that holds one stops the copy, unless `--title-check-accept LIST` of `cluster.sh copy`, `prepare` or `tenfold`, or the campaign's `-title-check-accept`, names it as `table.column`, a column whose text people or agents wrote themselves.
A copy of the replay's seed needs the list too, since that seed holds real rows; only `dispatch-seed`'s data has an empty sample, and its check is recorded as skipped.
The log and *copy.json*'s `title_check` name columns and counts, never a value.

**Where each run goes.**
Runs execute as Jobs in `dispatch-scratch` under `dispatch-scratch-runner` (`cluster.sh --help`, including EndpointSlices) with no Google identity;
only the restore Job reads the dump bucket.
`cluster.sh run-job` submits each manifest as the account that runs it;
the Cloud SQL shape campaign (`cloudsql-shapes.md`) runs it from INFRA's issue pod as `legion-infra-worker`, which RoleBinding `dispatch-scratch` admits.
Production data goes to no shared build namespace or bucket; single-machine checks without it (`stack.sh`) run in the build namespace.
Campaign recall checks require `-recall-launcher` with `-recall-command` and the launcher's three original `-recall-input` files.
The [campaign guide](cloudsql-shapes.md#prepared-recall-binding-and-retained-claims) describes the prepared build, session bounds and retained private evidence.
Before each shared run, and again as of its replay's start, a campaign checks with `loadgen neighbour-hours` that the calibrated hour still stands for the other databases' load; `-neighbour-releases` names the releases that changed that load, and a shared run whose second reading is missing or does not hold is void.
Before each copy, move and run on a dump, a campaign checks with `-public-projects` that every project of the copy is still public in production.
Where the hour no longer stands, the shared run stays queued and the other runs go on; where the public projects' reading ends before a Job's planned last check, that Job is not made and the campaign exits 5 for `-resume -public-projects FILE`.
Hand-run `cluster.sh recall` commands keep their existing forms.

1. Fetch the day's mix with read-only telemetry access, not the workload API.
   Use a worker with metadata-server Google credentials; the stack wrapper clears credential environment variables.

   ```bash
   packages/envoy/loadtest/stack.sh setup
   packages/envoy/loadtest/stack.sh loadgen mix-fetch \
     -from "$day_start" -to "$day_end" -out "$mix_dir" \
     -view "$request_log_view" -project "$cloud_project" \
     -sessions-query "$sessions_query" -requests-selector "$requests_selector" -prometheus-api "$prometheus_api"
   ```

   It compares the lines of each sampled minute with the request counter, `-requests-selector`, and marks the mix incomplete when they are far apart; no command reads an incomplete mix.
   Too many lines are no fault in a minute in which a server started or stopped, since the counter misses requests there.

   `-schedule-hours 22` (UTC hours, or `all`) also counts every request line of each hour named and writes `schedule-<day>T<HH>.json`, its per-minute counts and factors (`mix-fetch -h`).

   For a load set by agents, fetch each whole UTC day of a week, then let `loadgen mix-week` decide which days and hours count.
   It reads the request counter, the connected agents and the downtime from Managed Prometheus, and names the peak hour: the counted hour whose agents' requests have the most estimated database time for each connected agent.
   It writes `mix-week-<first day>-<last day>.json` and a table of every hour, `MIX-WEEK-<first day>-<last day>.md` (`mix-week -h`).
   Both also name the hours in which the agents write most and search most, for a step after the judged hour (`mix-agents -h`).

   ```bash
   packages/envoy/loadtest/stack.sh loadgen mix-week \
     -capture "$mix_dir/mix-$first_day.json" -capture "$mix_dir/mix-$next_day.json" -out "$mix_dir" \
     -prometheus-api "$prometheus_api" -requests-selector "$requests_selector" -connected-query "$connected_query" \
     -dispatch-down-query "$dispatch_down_query" -listener-down-query "$listener_down_query" \
     -few-agents-under "$few_agents" -once "$counted_once" -leave-out "$day $record_link $reason"
   ```

   Then read the week's peak hour whole, and make the run's mix from the week's file, that hour and its day's capture:

   ```bash
   packages/envoy/loadtest/stack.sh loadgen mix-fetch -whole-hour "$peak_hour" -week "$week_file" -out "$mix_dir" \
     -view "$request_log_view" -requests-selector "$requests_selector" -prometheus-api "$prometheus_api"
   packages/envoy/loadtest/stack.sh loadgen mix-agents -week "$week_file" -hour-count "$hour_file" -schedule "$schedule_file" \
     -capture "$capture_file" -target "$agents" -registered "$registered" -once "$counted_once" -judged-route "$method $route" \
     -rules-version "$rules_version" -rates-version "$rates_version" -closes "$closes_file" -out "$mix_dir"
   ```

   `closes_file` holds the closes of issues in each hour of the last three weeks: the one JSON value that the statement in `mix-agents -h` gives on production's database, read only.
   A rehearsal gives `-close-share 0.08` in its place; one of the two is required ([below](#the-closes-of-issues)).

   Read the hour 36 hours after its end or later: a socket's line is written when it closes, and the sockets open in the hour come from the lines of those hours.
   *mix-agents-<day>T<HH>.json* names its multiple M, `-target` over the hour's connected agents: agents' requests come M times, browsers' ten times and a `-once` client's once (`mix-agents -h`).
   The replay, `replay-plan` and `webhooks` refuse any other multiple or hour with it, and the first two any other schedule.
   All three take `-share S`, more than 0 and at most 1, to send that part of each planned rate, for a run that checks the setup; live and registered sessions, open sockets and the schedule's factors stay whole. Such a run decides nothing about the whole load, and a capture takes no share but 1.

   A step above that load needs a file of its own: run `mix-agents` again with the same inputs and `-target` times the step's factor, and give it to `shape`, or in a campaign's `-replay-args`, as `--headroom-mix 1.2=FILE`.
   The file holds no merges, so the step publishes the factor times `--merges-per-day`; the sessions that follow pull requests stay as in the measured hour.
   The steps after the measured hour have no schedule and send the hour's mean rate (`run -mean-rate`), and their reports say so.

2. Set `mix_file` to the mix JSON and export `LEGION_ISSUE` for the lock.
   Pin Job, Dispatch, listener and any `--nats-image` images by digest.
   `run-job` prints `tenfold`'s manifest.
   Its ConfigMap holds local inputs and stand-in sample fields that `loadgen sample-filter` keeps and the stand-in reads.
   Submit it with `kubectl create -f`: `kubectl apply` also copies the object into an annotation, which a day's mix takes past 256 KiB.
   `tenfold` runs `up`, `restore`, `copy`, `replay-mix` and `down`, on Cloud SQL too ([shapes](cloudsql-shapes.md)), where `--recovery-point` and `--build-start`, or `--reuse-copy`, may replace the restore (each beside `--private-projects none` and `--public-projects`); `--seed` swaps in synthetic data.
   `--private-projects` takes `none` alone: the copy refuses a restored database with a project that is not public (*dump-counts.sql*), and `--public-projects` ([the copy](#ten-times-run)) stops a copy with one that was closed since.
   `<up's flags>` here stand for up's flags and the stub embedder's:
   `--embed-sample FILE` or `--embed-no-record WHY --stub-embed-latency D`, and `--stub-embed-documents-latency D`.
   With a mix of `mix-agents`, set the rate and the session multiple to its `agents.multiple` and give its schedule; the mix sets the registered sessions, so leave `--registered-session-multiple` out.
   A phase before the window refuses that mix: `--phase-mix FILE` gives it a day's capture.
   `--share S` sends the share S, at most 1, of that mix's requests and webhooks in the window.
   A run at ten times takes no day's capture as its mix; for one at another multiple, `loadgen replay-plan -source mix` plans the rate.
   `cluster.sh tenfold --help` gives the flags.
   `-schedule FILE -schedule-start-minute N` (`--schedule` in `cluster.sh`) runs minute k of the window at `factor[N + k]` times the hour's mean (`loadgen run -h`).

   ```bash
   multiple=$(jq .agents.multiple "$mix_file")
   packages/envoy/loadtest/cluster/cluster.sh run-job \
     --name "$job_name" --namespace dispatch-scratch --image "$loadtest_image" \
     --active-deadline-seconds "$deadline_seconds" -- \
     tenfold --namespace dispatch-scratch <up's flags> --github-fake "$fake" --webhook-rates "$rates" \
     --file-store-no-record "$file_store_why" --legion-sample "$legion_sample" \
     --dump-bucket "$dump_bucket" --dump-prefix "$dump_prefix" --private-projects none --public-projects public-projects.json \
     --mix "$mix_file" --rate-multiple "$multiple" --session-multiple "$multiple" --mix-hour peak --schedule "$schedule_file" --duration 1h \
     --ci-backfill-commit "$backfill_commit" --ci-backfill-image "$backfill_image" \
     > "$job_manifest"
   ```

   - `replay-mix` drives the mix and writes Postgres pod CPU to *db-cpu.json* (`loadgen pod-cpu`).

   - Flags add merges (`--merges-per-day`, `--merge-views`, needing `--github-fake`), signed webhooks (`--webhook-rates`, refused unless of `-mix`'s day), access probes, faults and rolls.

   - `--create-project KEY` (`loadgen run`: `-mix-create-project KEY`) moves only issue creates.
     Prepare the copy project and memberships before the window.
     Empty keeps `original` spread.
     Plans/*summary.json.mix* record `mix_mode`, `create_project`, `creates_by_project` (planned/sent creates). *REPORT.md* names `original`/`one-project-creates`.

   - `--mix-top-up FILE` (`loadgen run` and `replay-plan`: `-mix-top-up FILE`) raises each named route to at least its file rate.
     Rates in the file already include the ten-times factor.
     Reads and writes use the same request builders, forms, search kinds, targets and pacing as their mix entry.
     The original requests keep their caller kinds and statuses, and the added share takes those of the file's source day.
     New routes take their entry from the file.
     The rate multiple comes from the original mix before these additions, and the load floors exclude added requests.
     With no file, plans, schedules and requests stay unchanged.
     Plans, *summary.json.mix.top_up*, *REPORT.md* and shape results name the mix rate, given rate, offered rate and counts.
     Unsupported routes above 100 requests a day at multiple 1 refuse together.
     Smaller unsupported routes remain named as left out, with their rates and share of the hour.
     A single-use write pool's capacity and shortfall are reported before load.
     `loadgen mix-top-up -mix "$newer_mix" -counts "$hourly_counters" -hour 2026-12-26T20:00:00Z -out "$top_up_file"` creates a new file without hand-entered rates.
     Its source records the day, hour, input hashes and counter basis, and each route retains its mix entry's exact/sample basis.
     `-counts` is JSON with `calls: [[{"method":"GET","route":"/api/v1/search"},{"20":3111.06}]]`.
     These are server request-counter counts, not request-log counts.
     An output name ending in `.gz` compresses the file for the run's ConfigMap.

   - *summary.json*'s `mix.differences` and *REPORT.md* name how the load is known to differ from the day's, whatever the share of each: which issues are changed, labels and `blocked_by`, one field in each change, the comments' texts, and the reads that the server refuses.
     The numbers come from the run's own plan.
     The database time of all issue changes in an hour bounds what the changes that are not sent would cost: divide it by 3,600 times the database's vCPUs for its share. A mix without `db_ms` gives no such bound.
     *REPORT.md* also names each route of the mix, however small, that the server refused in the run and not in production, by the two shares of refusals. That reading fails and voids nothing.

   - `--search-profile FILE` (`loadgen run` and `replay-plan`: `-search-profile FILE`) supplies aggregate search-text distributions from a dated production observation.
     Plans, summaries and reports pin the file's SHA-256, version, interval, population and exclusions.
     The named day's route rates, uniform rate multiple and recorded keyword/meaning scopes stay unchanged.
     The profile sets form and kinds by scope, space-word count by form and scope, then one maximum lexeme document-frequency class for the whole query from `mix_joint_with_words`.
     Every term and issue key comes from the copy.
     Counts sum `search_word_counts` over all projects; absent or unfinished kept counts cause one bounded preparation count over `search_items.search`, using the same English tokenizer.
     Preparation has a 45-minute total and statement bound, 64 MiB PostgreSQL work memory, progress for each step and an error naming the step.
     A one-project search draws a project-size row by its search share, then the nearest positive copy project by item share; the small and empty groups match those groups in the copy.
     Plans and reports list each group's wanted share, the selected project's actual share and its offered and sent searches.
     A copy with only one project states that every size group used the only project.
     Key classes take priority over the key's project matching the search filter, so the independently drawn key can name another copy project.
     Missing classes, forms or project groups stay unsent and are named with their production shares by default.
     Explicit `--search-replace-missing` replaces unavailable classes by the nearest class number, ties heavier, and absent project groups by the nearest available size.
     Replacement counts remain under the wanted form/class, separate from ordinary sent counts.
     Campaigns add this switch only for dry runs and refuse it by name for counted runs.
     `search-plan.json` and driver log lines give replaced and unsent share estimates before any request is sent.
     Runner preparation precedes neighbour load and warm-up.
     The driver reads a private copy/profile-pinned pool file outside the public step directory.
     Later steps in the same runner reuse that file when both identities match, without rescanning.
     Separate clone Jobs do not share private pool files.
     Other-word class weights use scoped counts plus pooled rare classes split by the cell's scoped word totals, evenly if both are empty.
     A profile without `other_word_classes` uses uniform eligible terms at or below the maximum and labels those weights modeled.
     Comma-separated lexemes preserve the profile's space-word count when a token contains several lexemes.
     The open-ended 16-word group uses 16 space words.
     Reports give production shares and offered and sent counts beside search timings, without a new verdict rule.
     Without a profile the generator remains available for diagnostics, but the plan and report explicitly state that its search text is not production's and proves no representative search workload.
     POST bodies, titles and other two-word consumers retain their title-word pools.
     Probe projects are excluded from project and key draws, while their indexed items remain in the all-project frequency denominator.
     Each capped key pool retains its full issue count, so larger projects keep their weight.
     A generated query past the server's 1,000-character bound stays unsent and is named as unavailable.
     Complete `search_word_projects` totals avoid recounting `search_items` when no project remains listed and any existing `search_items_fill` marker is done.
     Preparation records elapsed time, retained pool payload and whether counts came from kept tables or a bounded vector count.
     Pool payload is not process peak memory, and synthetic all-issue scaling bounds are not forecasts for a production-shaped copy.

   - Uploads to an issue, document edits, comments and issue changes take their content from the copy's writes of the mix's day (a seed's: its write-target window).
     An upload sends a file, a new document or a document's neighbouring version; comments preserve copied references and safe session replies, and redirect session mentions to registered sessions of the run.
     These uploads, edits and comments send a fresh `Idempotency-Key` for each request, as the client does.
     Each edit carries at most 40 operations; larger transitions pass through valid document texts in the document's next scheduled edits, without adding requests.
     Issue changes set the fields a copied change set, then restore their initial values. No change closes an issue.
     Plans and *summary.json.mix.write_content* count each route's sampled rows and exclusions, explain safety omissions in `not_replayed`, and name missing-content fallbacks in `fallback`.

   - Production `tenfold` needs `--github-fake`; with it, `tenfold` and the pre-window phase need `--webhook-rates` or `--webhook-no-record WHY`; `loadgen webhook-rates -split` needs `-split-why`.

   - Under `--layout split`, `--background-multiple M` (≤ copy multiple) adds the pre-window phase; a failed step, or an open-documents drive that does not stay open through step 4 and exit on SIGTERM with its report, stops the run naming its error.

   - Steps count covered background work at both window edges (`loadgen background`), giving reasons for excluded, inactive or unmeasured loops.

   - With `--github-fake`, `loadgen pr-subscribers` holds the day's peak PR subscriptions × multiple through teardown.

   - Stand-ins (`loadgen`) cover chat, model gateway, embedding, broker, merge window, file store, Legion and identity on a 04:00Z–04:00Z sample of the mix's day, or (all but Legion) `--<name>-no-record` plus a stated fallback.

   - `up --mix` and `replay-mix` refuse wrong-day samples up front; *stand-ins.json* records timings and counts.

   - With `--registered-session-multiple G` below `--session-multiple S`, each replay starts `loadgen roster-front` behind the `session-list` Service.
     Only Dispatch uses it.
     The driver, probes and pull-request subscribers keep the real listener.
     `roster-sessions.json` gives the driver and proxy the same registered and added ids.
     Registered ids include the copied-item authors with the most planned writes.
     Author-bound target pools use those registered authors without changing route rates.
     A comment's edit and a result's retraction that the day sent on a broker token go out as the item's author.
     The token then names that session and the person it is tied to, and `stub-broker` answers with them.
     Each author's token is a look-up of its own, and *summary.json*'s `refusals.codes` counts the requests that Dispatch refused for too many of them (`BROKER_TOKEN_RATE_LIMITED`).
     `shape` runs `loadgen mix-targets` on its clone after it wrote the pull request heads and before a Dispatch is up: it walks the planned load with the run's own draw, and ends the run where more than 5% of a route's requests by one kind of caller find no item. Its time and memory were measured on copies at 1 and at 2, not on a copy at 10.
     A plan with an empty eligible author pool is refused before load.
     Added ids come from distinct session actors in the copy's events, most recent first.
     A seed can fill a shortfall with generated ids, but a production copy cannot.
     `stand-ins.json` records both populations, the event shortfall, one added id's registry lookup and the write classes.
     The run measures neither the bus nor the real listener at the enlarged session count.
     The pre-window replay uses the same registrations.
     Headroom steps scale S but leave G unchanged.

   - People sign in via `stub-identity` (`loadtest/signin`); `DISPATCH_IDENTITY=header:X-Dispatch-User` stays where no issuer runs (local stack, `vm/vm.sh`).

   - Agents use `loadgen mix-credentials` files (`-h` lists them).
     Missing credentials refuse startup.

   - `replay-mix --help` lists flags/files.
     Logs list window-start Deployments, pods, endpoints and rolls.

   - **The CI lane** (`cluster/cilane.sh`): results routes read the copy's CI record (none copied) when `ci_lane_serving` is true, else the fake.
     `--ci-lane serve` (`--github-fake`, Postgres pod) or a serving restore switches it (`replay-mix --help`) when `/healthz` names the measured commit.
     A main lacking the spacing hook needs `--ci-backfill-*`: one parent (the `main` parent of the head's last merge) plus the head's hook files, checked by `run-job` (`git`) for the head's loadtest image.
     A failed switch, wrong window mode, or serving with no `ci_check_runs` row stops before load.

3. After the Job ends, read its run ID and time bounds, and run the judge with access to the Job's log: it reassembles and verifies the inputs from the log, reads the database's CPU (*db-cpu.json*, or Cloud Monitoring by `-instance` for a Cloud SQL database) and writes *REPORT.md* and *report.json*; `-floors tenfold` gates the load lines.

   ```bash
   packages/envoy/loadtest/stack.sh loadgen judge -floors tenfold -mix "$mix_file" \
     -step "$step_dir" -job "$job_name" -namespace dispatch-scratch \
     -project "$cloud_project" -run "$run_id" -from "$job_start" -to "$job_end"
   ```

   A scheduled run's *summary.json* (`mix.schedule`) and *REPORT.md* (`Schedule`) give each source minute's requests offered, dropped and sent.

   `stack.sh loadgen job-files-fetch -h` fetches the framed files without judging them; `stack.sh loadgen effects -h` gives the write-effects verdict.
   The run's copy and its disk are deleted with the run.

### Runs of the migrate step, the layout, the background work and the roll

These four runs use a seed, not production's data:
`tenfold --seed` writes the harness's seed into the copy's Postgres pod in place of the restore (`loadgen seed`, `seed-refs` and `seed-finish`, as `cluster.sh seed` does), then copies it at multiple 1 (`--seed-multiple N` for more) with no private project, the seed's creation time its snapshot; the replayed mix is step 1's.
On a seed, `replay-mix` stages 120 pull requests at the window's start (`loadgen run -attribution-stage 120`);
delivery reconcile moves them in one transaction of 120 events on one issue.
This needs `--github-fake` and `--merges-per-day`; `loadgen attribution-passes` writes *attribution-passes.json*.
Each run is one in-cluster `run-job` manifest in `dispatch-scratch`, judged as in step 3.
The bash array `up_flags` holds step 2's `<up's flags>` without the dump's and `--dispatch-image`, with `--pg-cpu 8 --pg-memory 32Gi --pg-compute-class none`, the file store's flag, `--legion-sample`, `--github-fake sample|0`, its image, and `--webhook-rates` or `--webhook-no-record`.
The seed's Postgres is smaller: Autopilot refuses over 30 CPU or 110Gi without a ComputeClass.
Give each image by digest: the build under test as `--dispatch-image`, an older build as `--seed-image`, and a roll's second build as `--to-image`, beside its commit as `--to-commit`.

Each run is this command with its own image, window and flags (`run_flags`):

```bash
packages/envoy/loadtest/cluster/cluster.sh run-job \
  --name "$job_name" --namespace dispatch-scratch --image "$loadtest_image" \
  --active-deadline-seconds "$deadline_seconds" -- \
  tenfold --namespace dispatch-scratch "${up_flags[@]}" --dispatch-image "$dispatch_image" --seed --merges-per-day 1450 \
  --mix "$mix_file" --rate-multiple 1 --session-multiple 1 --mix-hour peak --duration "$window" "${run_flags[@]}" > "$job_manifest"
```

| Run | `$dispatch_image`, `$window` | `run_flags` | Negative control |
| --- | --- | --- | --- |
| `c-copy-migrate`: an older build makes the seed, and the build under test, carrying `envoy-dispatch migrate`, starts on it, its migrate Job migrating the seed before any of its servers starts; the log gives the Job's completion beside each server pod's start | the build with migrate, `5m` | `--seed-image <digest of an older build>` | the same with `--no-migrate-job` |
| `c-copy-roles`: a short step with the roles apart | a build with roles, `10m` | `--layout split --api-replicas 2 --worker-replicas 1` | `--layout all` in their place, since `up` refuses every `--api-*` and `--worker-*` flag under it |
| `c-copy-background`: two runs from the same seed, both copied at 10, T and the other inputs fixed | the build under test | `--seed-multiple 10 --layout split --background-multiple M --phase-duration T --embed-pending N`: M 1 first, then M 10 with `--background-base "$base_start" --phase-pending "$phase_pending"` | none |
| `c-copy-rollout`: a roll to a second build at the step's midpoint, the roles apart; both builds carry the migrate step and the role setting | the first build, `20m` | `--layout split --api-replicas 2 --worker-replicas 2 --rollout-at 10m --to-commit "$to_commit" --to-image <digest of the second build>` | the same with `--grace-seconds 0 --prestop-seconds 0` |

`base_start` is the first background run's *background-start.json*; `phase_pending` is its `embedding_at_raise.pending` less its *background-held.json*'s `embedding.pending`.
Submit and judge that run before printing the second; the judge holds the pair to the `background.*` lines of [The limits the judge holds](#the-limits-the-judge-holds).

## Failover run

This run fails a scratch Cloud SQL instance over under the replay of a saved mix.
It tells whether Dispatch lost a write that it acknowledged, and how long each web server took to serve again after the failover's end.
It passes when every acknowledged write is there once and the slowest web server served a read and acknowledged a write within 60 s of that end.

You give these inputs:

| Input | Flag |
| --- | --- |
| A scratch instance that holds a finished copy, such as one that a [shape](cloudsql-shapes.md) run left with `--keep-instance`, the *copy.json* of that copy, `none`, and the [public projects](#ten-times-run) of the last 24 hours | `--instance`, `--reuse-copy`, `--private-projects`, `--public-projects` |
| The prefix of scratch instances' names, and production's database address, which is refused | `--instance-prefix`, `--prod-address` |
| The deployment's scratch-instance tool | `--tool-configmap`, `--tool-key`, `--scratch-sql-image` |
| The name part of the clone made before the load, and when the sweeper deletes it | `--earlier-part`, `--delete-after` |
| The Auth Proxy's image, ServiceAccount and Admin API address, and the runner's compute class | `--sql-proxy-*`, `--runner-compute-class` |
| The build under test and the layout of its servers: production's is three web servers and two workers | `--dispatch-commit`, `--layout split --api-replicas 3 --worker-replicas 2` |
| The saved mix, its hour, and the multiples that bring it to the rate to prove | `--mix`, `--mix-hour`, `--rate-multiple`, `--session-multiple` |
| Optional: the minute factors of that hour, from `loadgen mix-fetch -schedule-hours`, and the minute at which the load starts | `--schedule`, `--schedule-start-minute` |
| Production's database flags as `loadgen production-flags` read them, to which the instance is held before the load, and each difference to admit with its reason (both optional) | `--production-flags`, `--flag-differs` |
| The rest of `up`'s and `replay-mix`'s flags, as in [step 2 of the ten-times run](#ten-times-run) | `up_flags`, `replay_flags` |
| This harness's commit | `--harness-commit` |
| The requirement that no GitHub event of the delivery intake is lost in a failover, as the result is to name it, and the merge that gives it to the build, or `none` | `--intake-requirement`, `--intake-merge` |

The run takes no `--probe`: the writes of the access probe are not in its journal.
So the copy must hold no private project, as for every replay without `--probe`; `cluster.sh probe-visibility` makes its probe projects public.

With `--schedule` the load follows the hour's minutes and runs to the end of `--duration`.
Without it the load runs at the hour's mean and ends once the servers have served again and `--failover-tail` is over.
To hold a whole hour with the failover in its middle, give `--schedule "$schedule_file" --duration 1h --failover-lead 30m`.
The run refuses a schedule without 60 factors whose mean is 1, or with another `--duration` than the whole hour, before it starts anything.

With `--search-profile`, a search whose text the copy cannot give counts as offered and is not sent: over 5% of 1,000 searches or more make a run with `--schedule` not judged, and the load's log gives that share for each scope before the load starts.
The result counts the uploads to an issue as one route, whatever their form (a file or a document, new or a further version of one), so it does not show a form of under 5% of them that sent nothing.

1. Let every other run in the namespace end.
2. Start the run.
   Give `--make-regional` if the instance is zonal: Cloud SQL then copies the disk to a second zone, for which the run waits at most an hour.
   Give `--drop-neighbours` if a shared shape run left its neighbour databases there: the run refuses an instance that holds a database other than `dispatch` and the system's.

   ```bash
   packages/envoy/loadtest/cluster/cluster.sh failover --namespace "$test_namespace" \
     --instance "$instance" --instance-prefix "$scratch_prefix" --prod-address "$production_address" --reuse-copy "$copy_json" --private-projects none --public-projects public-projects.json \
     --tool-configmap "$tool_configmap" --tool-key "$tool_key" --earlier-part "$part" --delete-after "$delete_after" --keep-earlier \
     --sql-proxy-image "$proxy_image" --sql-proxy-service-account "$proxy_account" --sql-proxy-admin-address "$admin_address" \
     --dispatch-commit "$dispatch_commit" --layout split --api-replicas 3 --worker-replicas 2 \
     --mix "$mix_file" --mix-hour peak --rate-multiple "$rate" --session-multiple "$sessions" --duration 25m \
     --harness-commit "$harness_commit" --intake-merge "$intake_merge" --intake-requirement "$intake_requirement" "${up_flags[@]}" "${replay_flags[@]}"
   ```

   Under `LOADTEST_CLUSTER_ROOT` the run keeps its files in *steps/failover/failover*.
   Before it takes anything down, it also writes these files to the Job's log: *failover.md*, *failover.json*, *failover.log* (what the failover's command printed), *operation.txt* (the tool's line of Google's operation), *acknowledged.jsonl.gz*, *unacknowledged.jsonl.gz*, *people.jsonl.gz* and *failover-run.log.gz*.
   The journals name each person *person-N*: *people.jsonl* holds a salted digest of each login, by which a match finds the login in the database, so none of these files holds one.
   A run whose load or match fails writes those of them that it has.
   `loadgen job-files-fetch` gets them back from there.
   They hold no credential.

   A signal ends `cluster.sh` before it writes any of them: a Job at its deadline, or a deleted pod, takes the run down, and its journals go with the runner.
   So in a Job (`cluster.sh run-job`), set `--active-deadline-seconds` above the sum of these limits, and leave room for the shorter steps between them:

   - 6,360 s for `--make-regional`, or 9,960 s to start an instance that is regional
   - 9,960 s for each try of the clone, at most 3 tries, 300 s apart, and 9,960 s after each of the first two that fails, for deleting the instance that it left
   - the time that `up` takes
   - 4,800 s for the migrate Job, 2,400 s for finishing the seed on the copy, and 2,760 s for each rollout of a Deployment
   - 1,900 s for counting the copy's vectors before the load, and 1,900 s after it
   - 3,600 s for preparing the replay's credentials, and 3,600 s for giving the file store's stand-in its files
   - twice the sum of the warm-up, `--duration` and 9,980 s, which covers the load's start and end and the matches: the wait for the load begins again once the failover has ended; three times that sum with `--webhook-rates`
   - 9,960 s for the failover itself
   - 7,200 s for reading the background work before and after the load, and 7,200 s for the replay's judge
   - 3,600 s for writing the files
   - the time that `down` takes, and 9,960 s for the clone's delete without `--keep-earlier`
   - with `--github-fake`, 7,200 s for listing the copy's pull request heads
   - with `--drop-neighbours`, 3,600 s for its pod and the list of the databases, and 1,200 s for each neighbour database
   - with `--background-multiple`, 28,800 s for its counts and its list of documents, 4,500 s for starting and stopping its open documents, 180 s for stopping the web servers, and `--phase-duration` and 2,720 s, twice with `--webhook-rates`; they replace 3,600 s of the background work's reading

   Set `--delete-after` later than that too: the sweeper deletes the clone at that time, and the match needs it.
3. Read the exit status: 0 passed, 3 failed, 4 not judged, and 1 no verdict, or a pass of which a file did not reach the Job's log.
   Post *failover.md*.
   Compare its sent requests/s, and not only the offered ones, with the rate that the run had to prove: a request that the load could not send counts as offered all the same.
   The verdict holds the run to no rate.
   With `--schedule`, both rates are those of the whole window, and the verdict holds the load to what it offered, as below.
   The report also gives the time that the load ran and the time planned, the minutes in which it sent, and the minute in which the failover began beside the planned one: its factor, the requests/s offered and the writes/s acknowledged in it, without the run's own probes.
   For the minutes from that one to the end of the load after the servers' return it gives the requests sent beside those offered, in all and for each minute.
   They judge nothing, so read them before you accept a pass: those minutes can have sent little or nothing.
   Read the list of routes that sent under 95% too, and the line after it: a route of under 1,000 offered requests is never judged, so a pass can hide that a whole kind of write sent nothing.
   That line gives the requests that all these rarer routes sent of those offered, and the writes among them.
   The run's own probe writes are part of the writes acknowledged, and the report says how many they are.
4. To judge a run again, give `loadgen failover-match` the directory of its files, packed or not, where both instances and an Auth Proxy can be reached; `./stack.sh loadgen failover-match -h` describes its flags.
   Both instances must still be there: `--keep-earlier` keeps the clone until `--delete-after`.
   Judge it before the failed-over instance restarts again: a match on a database that has started once more is not judged, though a write that it finds missing still fails the run.
5. Delete the clone and the instance with `cluster.sh instance`.

The end of the failover is the earlier of two moments: the `endTime` that Google gives the failover's operation, which the tool prints, and the first new connection that the database accepted at its own address.
The connection came after the last attempt that found no new server, so the result gives the most and the least time that a server can have taken.
A limit that lies between the two makes the run not judged, as does an operation of another instance or type, or one with no `endTime` between the failover's start and the reading of its end.
The database is also asked through the Auth Proxy; that time is in the result, and the proxy's own delay stays in the servers' time.
The run is judged for one start of the database alone.
It is not judged where the two paths and the match saw more than one new start, where the proxy reached no new server, or where the old server answered a probe that was sent after the new one had answered.
A web server serves again with the first read and the first write that it answers after its last failed probe, so one that answers and fails again is not back yet.
The load must offer requests until every server has served again and the time after it is over.
A run whose load stopped offering them before that is not judged, though its last requests may have been answered later.

A schedule can make the load as low as nothing, so the servers' return is read from the run's own probes: one write a second to each web server, whatever the load does.
With a schedule the run is not judged in these cases too, and each reason names what it found:

- The load ended before its planned duration, or a signal stopped the run before the load's end.
- The schedule offered less than one write in a minute between the one in which the failover began and the one in which the load after the servers' return ended.
- The load sent under 95% of the requests that it offered in any other minute, or on a route of at least 1,000 offered requests. The report lists a rarer route, or one that is short by no more than its share of what the failover's minutes left unsent, but does not judge it.
- The database failed a probe, or its old server answered one, after the earlier of two moments: the end of the wait for the failover, or 60 s after the failover's end. A failure before that is part of the recovery.
- A web server failed a probe after the load that follows its return.

For the last two, one failed probe is enough.
*failover.json* holds each server and path under `later_failures`, with the number of failed probes and the time and the status or error of the first and the last.
Those errors can name the database's address and user, so *failover.md* leaves them out.
For the same reason it names only the field of *failover.json* that holds the error of the match, of its two controls or of the load: `match_error`, `earlier_control_error`, `double_control_error` or `load.error`.

A run without a schedule does not count a database path that fails again after its recovery.

The run looks for each acknowledged write by what only that write left: the event that its answer names, with the request's marker or the server's own time in it, and its row.
The server commits that event with the row.
The replay puts an upload's marker in the name of a new file or document, and in the summary of a further version of one that is there already.
The server and later writes add versions of their own to a new document, so only a version with the first one's author and text is the same upload a second time.
Any other version of that author that has no summary and that no answer names makes the upload not judged: the server gives a block with no id a new one each time, so the same upload can come back with another text.
A value that is not in its row counts as replaced only under a later event of the same value; otherwise the write is missing.
Two writes that name one event are one write there and one missing.
Four routes name no event:

- A deploy is looked for by its row, repository, program and commit.
- An issue's design-gate writes are judged together: the run compares the gate changes since the earlier copy, and the last gates, with every order in which the writes can have run. It cannot say which are lost or how many, so it counts one and names the issue.
- A read of a document and a read of a thread each leave one mark that the next one overwrites. A second write of the same mark leaves nothing to count.

PostgreSQL's log ends at one point when the old server dies.
So a write that was answered before another one was sent outlived that server if the other one did.
Where the rows are the same with a write lost and with none lost, and no later write shows that it outlived the old server, the write is not judged.
The run also pairs each version and each review that is new since the earlier copy, on a document that an edit or a plan review names, with an event of its own.
One with no event is a second row of the acknowledged write whose text and author it repeats, or whose reviewed version and reviewer; a write with no answer does not explain it.
One that repeats no such write makes the run not judged.
Two edits, plan reviews, claims, state changes or dismissals of one actor can look alike.
So an event of that kind that no answer names is a second copy of an acknowledged write beside it.
Where a write whose answer names no event could have left it, those acknowledged writes are not judged: one of them could be there twice.
An answer that names two such events of its own is a write that is there twice.
The server writes versions of its own under the last editor's name, such as the one that puts an answered question's wording back.
Such a version names no author, in its event and in its row, and is no copy of an edit.
A version that an upload left holds that upload's marker, so it is no copy of an edit, whether or not the upload was answered.
Any other version of that editor that no answer names and that does not list the editor as an author makes the run not judged.
So does a change of an issue's design gates that its writes, all with no answer, do not explain.
A write of a route that *failover_rules.go* has no rule for, or an answer without the ids that its rule needs, is not judged either.
One write that is not judged makes the run not judged, and one that is missing or doubled makes it fail.

Two controls run each time.
The same match on the clone made before the load must miss a write of each route that stores one.
On the database with one comment added twice, it must count one doubled write.

Five targets run the program on a Postgres 18 of their own, and CI runs none of them.
The drill runs it whole, with two Dispatch processes and an immediate stop and a restart in place of the failover, and then with each fault that it must find.
Its Postgres runs without `fsync`, so a pass says nothing about a machine that loses power or about Cloud SQL.
Another one checks what the program refuses before the load.
The last three run it with a schedule: over its whole window, with no load in the failover's minute, and with a database that goes away again after the servers' return:

```bash
bazel test //packages/envoy/loadtest:loadtest_failover_drill_test
bazel test //packages/envoy/loadtest:loadtest_failover_refusals_test
bazel test //packages/envoy/loadtest:loadtest_failover_schedule_test
bazel test //packages/envoy/loadtest:loadtest_failover_schedule_idle_test
bazel test //packages/envoy/loadtest:loadtest_failover_schedule_later_test
```

### The closes of issues

With a mix of `mix-agents`, the replay closes issues: each close is a `PATCH /api/v1/issues/{key}` that sets the status `done`.
The route keeps its planned rate and the closes take their share of it: the larger of their share in the hour that is sent and their share over all the days that count.
The file's `agents.closes` holds the share, its source and both counts.
Where the mix has `PUT /api/v2/issues/{key}/state` too, each of the two routes gets that share.

Before the window, the run chooses the issue of each close.
It draws an issue that closed in the last full week before the copy's snapshot, and takes the open issue with the nearest number of documents and files, and with an open question where the drawn one had one when it closed.
It leaves out an issue with an open child or an open pull request, and then sends a dry run of each close, which writes nothing: an issue whose close Dispatch refuses is replaced by the next nearest.
Each issue is closed once, and no other write of the replay names an issue held for a close, a document of it, or a question, comment, result or workflow row on it.
Reads can still name one.
A copy with too few such issues stops the run before the window, and the message gives both numbers.

*summary.json*'s `mix.closes` holds each close with its number of documents, its answer, its time and its count of `issue.closed` events.
*REPORT.md*'s "The closes of issues" gives the lines below, and each close over 2 s with its documents and its calls to GitHub.
Those calls are the field `github_calls` of the close's request line in the Dispatch pods' logs.
Production's share of such closes stands beside them when `mix-agents` was given it by `-closes-github-share`.

### One project's creates and board moves

Two added lines show whether creates, each of which holds its project's rank lock while it prepares the issue's text, make board moves in the same project slow:

```bash
-mix-change 'add POST /api/v1/issues like POST /api/v1/issues one-project per-hour=2570' \
-mix-change 'add PATCH /api/v1/issues/{key} like PATCH /api/v1/issues/{key} callers=user one-project per-hour=2020'
```

`like` names the route whose callers the line takes, and `callers=user` keeps the people among them, as a person's drag on the board sends no `actor`.
Both lines go to the project with the most creates in *copy.json*'s `write_targets`; of two with equal counts, to the first by key.
`one-project=KEY` names another, and a run takes one project.
`-share` multiplies `per-hour=N`, and `-rate-multiple` does not; a line takes `share=F` in place of `per-hour=N`, and then has that share of its source's rate, multiples included.
The lines draw from a random stream of their own, so the mix's own requests stay the same for a seed, with the lines and without them.

A create of the line carries `force`, since a create that the near-copy check refuses never takes the rank lock.
A board move sends `rank` with one neighbour, `before`, and no title.
The moved issue and the neighbour are two open issues of the project, and the neighbour is the first of its rank when the run starts.
With one neighbour, moves that run at the same time cannot make the server answer that the neighbours are not ordered.
A move is still refused with 409 `RANK_CONTENDED` when the issues around its place change in each of its three attempts.
Such a refusal counts as answered, is timed with the rest, and is no 5xx answer; `replay.<entry>.refused` reports how many there were, by code.
A board move has no marker in its event, so the run's check for lost and doubled events leaves it out.

*summary.json*'s `mix.entries` names the lines `POST /api/v1/issues one-project` and `PATCH /api/v1/issues/{key} board-move`, each with its `project`.
`replay-plan` and *report.json*'s `run.one_project` give the project, how it was chosen and its open issues.
A run with such a line passes no load at ten times (`load.one_project`).

## One-source lists

`loadgen one-source-lists` measures each list and each write of comments, questions, short answers and queued runs with an original build and then with later builds, first alone and then beside a load, and judges the later build.
It works on one or two copies whose servers it starts itself, writes to them, and keeps the result of each half in a file from which a later start goes on.
Its output holds names of tables, indexes and routes, ids, counts and times, and no text of a row, no login and no title.
With `-cluster-file` the servers and the load are those of a run of `cluster.sh`: `cluster.sh one-source-lists` starts it, the copies come from Secrets and the result of each half goes into a ConfigMap of its own, and into more of them where one cannot hold it.
`onesource/stored.sh` runs it on two copies of a stored dump of made-up rows.
`NO_MEANINGS=1` empties `meaning_vectors` there first, for a run whose older build serves while `20270101053000_meaning_vectors_item_vector` runs: that migration rewrites the table, and Dispatch ends a migration that holds a read or a save up for over three seconds.
It is started by the runner of tests outside the pod: `FROM` names the stored dump, and `BUILDS` each build as `<build>=<commit>`, in the order in which the copy meets them.
`MIX` names a file of *testdata/mix* with the mix of a day: then the program measures beside the load of that mix, at `RATE` and `SESSIONS` times the day, and each hour is judged.
Without a load nothing measures the times of the routes, so part 2 does not pass.
`OLDER_DAYS` moves the questions, their answers and what people wrote so many days back before the run, as if the dump were older, and their nodes and events with them.
With `OLDER_DAYS=now` it moves them as many whole days forward as leaves no row in the future.
With `PLAIN_LOGIN=1` the program, the servers and the load use a login that owns the database and is no superuser, as on Cloud SQL.
`GIVE_UP=1` gives the first half up before the run, as somebody does whose first copy was lost: then the second half measures both builds.
`KILL_AT` holds texts of the program's own log, with a semicolon between them: at the first line that holds the text the program is killed, and then it starts again.
`JUDGE_AGAIN`, such as `1=original 2=fill`, judges the hours of two builds once more after the run, each by the half in which it ran.
What stands behind the script's name goes to the program.
`loadgen seeded-copy` writes the *copy.json* and the credentials that such a load needs, since `loadgen copy` multiplies no database on the same machine.
`loadgen one-source-lists -h` gives its inputs.

`bridge` is a build between `original` and `before`, for a `before` that no longer holds the migrations of `main` that `original` lacks: each copy meets it on its way, its worker builds the indexes that it owes, and nobody measures it.
`middle` is such a build between `fill` and `graph`: the next rollout waits until its worker has copied the old messages.
`-half` with `-other-half-beside` is for two runs at one time, each with a half and a clone of its own.
Each one stores its own half alone.
The second one takes the items that the first one chose before it measures anything, and waits for the end of the first one before it judges part 2.

`-part-three-alone` runs part 3 on one copy, without a load and without part 2.
`deletion` compares `graph` with `deletes`, which may lack no index that a plan of `graph` uses.
`builds` compares any two builds under these two names, of which the later one may lack an index.
`-own-short-answers` takes a copy on which an earlier run of these programs made short answers.
`onesource/on_clone.sh` runs it on a masked copy with `PROGRAM=one-source-lists`.

`-rights-file` with `-rights-sha256` names a file with one `revoke` or `grant` on a function in each line, for a copy that came from a restore without rights.
The run carries out each line before its first server and passes over a function that is not there.
It ends where another line fails, and where everybody may still run a function that the file closes.

It ends with 0 only if each part passed.
It ends with 3 where a part failed, and with 4 where no part failed and something was not judged, such as part 3 without hours left or an item with fewer than 30 runs.
Another error ends it with 1.
0 says nothing of the processors of the database, which a call of its own judges.
The result says the same in one word, `passed`, `failed` or `not judged`, and why.

On copies of production (`-masked`) the run takes only the hours, the pace and the head of the plan.
With `-trial` it takes shorter ones too, goes on after a comparison that failed, or judges the second build: such a run tries the steps, its result says so, and it ends with 4 at best.

A stored half goes on only with the commits and the head that it names.
With another one the program ends, names both, and changes nothing: that run needs another name for its result.

`-copy-id` is the id of the copy of production from which a clone was made: the result of a half on another copy gets another name and does not count.
`-clone-id` is only the name that `-load-file` takes.

With `-cluster-file` the run waits for the Secret of each copy, and three hours say how long.
From `-first-clone-at` on the log says every ten minutes that the first copy is missing.
Two hours before `-second-clone-by` the run stops waiting for it, and no load of the first half starts that would end later than that.
At `-second-clone-until` it stops waiting for the second copy.
A half whose copy does not come in time has failed.

Where the cluster file names one Secret for both halves, they run one after the other on one copy.
The second half then finds what the load and the writes of the first one left: the result names for each table how many rows that added, changed and deleted.
Short answers of the first half and a difference that its servers left do not stop the second half.
Where the cluster file also names the pod of the database as `postgres`, its server starts again inside that pod after a `vacuum (analyze)` before each build that is measured, and the machine lets go of the files of the database, so that no build finds the pages that an earlier one read in memory.
The pod keeps its address, which the Secret has to name: the guard of the target refuses the address of a Service.

A write leaves rows behind, also a deleted comment.
So the writes go to open issues, and the largest document of no issue, that no list measures.
Beside the load, each build writes to the same.
Alone, each pass of the writes takes another issue of one size, and a new agent for each write: the pass after it would otherwise read what it left.
Ten issues are for the passes at the largest place, and ten at one in the middle.
An issue with fewer comments or questions than the largest of its ten is filled up first, and the log names both.
Where such a place has under nine tenths of the comments and questions of the largest one, the program names both sizes.

While a later build migrates, somebody writes beside it, and the result names the longest wait beside each migration.

The pages of a write are those that `pg_stat_statements` counted for three kinds of statements: those that the server sent up to its answer, the commits, and those that no server ever sent.
A trigger that waits for the end of its transaction runs the last kind, and `explain` leaves them out.
A statement that such a trigger and a server both send has one id in PostgreSQL, and counts as the server's.
Each statement counts with the median of its runs.
To tell them apart, the program holds each statement of one request for a moment: where the answer comes meanwhile, it did not need that statement.
What the server does by itself, or only after its answer, does not count: it meets whichever request comes next, and would make a write look dearer that is not.
The record keeps it aside all the same, since a statement that counts for a request with one build counts with both.
The time of the database's processors holds all of it.

A machine can be slow for some minutes, and the items that it meets then are not slower for it.
So the items that run alone run in rounds: ten runs of each list and each write, then ten of each again, three times for `-runs 30`.
The median of all runs counts, and the record keeps each round, with the time of the fixed calculation before and after it.
That calculation is a third of the one beside an hour of the load, and it runs between each two turns: its time after one turn is its time before the next.
Where it is over a tenth slower than at its best, a turn waits for a calm machine, in all at most `-calm-within` for one pass, which is 15 minutes unless the command says otherwise.
With `-calm-within 0` nobody runs the calculation, and no list has another turn: for a trial that asks only whether each step works.
A list whose turn ended beside a slow machine has another one, at most two times.
The calculation alone decides that, and the record keeps the turn that does not count.
A write has no second turn, since it would write more than the other build did.

Where two indexes are equally cheap, the sample that `analyze` took of a table decides which one the database uses.
No build is the cause of that, and two runs of one build can differ by it.
So part 3 measures both heads with the same statistics.
Before the first of them, the program runs `analyze` three times and keeps what it found each time in the schema `kept_statistics` of the copy itself: statistics hold frequent values of each column, so they go into no file and no log.
Round 1 of each head runs with the first set, round 2 with the second one and round 3 with the third one, and so do the rounds of an item that is named.
Autovacuum leaves the tables alone meanwhile.
Each restore also changes the row of each table in `pg_class`, which makes the open connections of a server plan anew.
The pages are compared over all rounds, and set by set too, as the rule below says.
Where the later build deletes a column, a table or an index, nothing comes back for it, and the run ends where anything else is missing.
The result names what has gone and each index that only the later build has.
A round after which the statistics are not those of its set is for a person.
Times compare only where the fixed calculation at its fastest is as fast with both builds, within a tenth.
Otherwise the result names both values, and no verdict by time counts, while one by pages does.
For part 2 the copy keeps its statistics from right before its first server, and where a statement runs another plan in the later build, the result says which plan those would have given.

Part 3 compares the head right before the deletion with the build that deletes.
An item fails that reads over a tenth and over ten pages more, or whose median is over a tenth and over 5 ms longer.
The time of a list and of a write is that of its statements, so a trigger that waits for the end of its transaction counts.
The server that answers alone does not wait for the disk at a commit (`synchronous_commit = off`), since that wait says nothing about a build.
Where the whole request of a write is over a tenth and over 5 ms longer and its statements are not, three more rounds run, and then the median of the request decides: no statement shows a trigger that only calculates.
An item that is named runs in three more rounds, once, and each of its runs counts.
For a write, its whole group runs again, on another issue of the same size.
Nobody can measure the head before the deletion after the `rollout`, so an item of that head gets its three more rounds before it in two cases: its two passes differ clearly, or its own rounds differ by over a tenth and over ten pages.
The result names what still differs between the two passes, which decides nothing.

No item passes while it reads over a tenth and over ten pages more, by the middle of all its rounds or by their average.
It fails where its rounds tell the two builds apart, which is so in four cases:

- The later build is over the limit by more than chance: of all the ways to deal the numbers of the rounds to the two builds, with the limit taken off those of the later one, fewer than one in eighty is as clear.

- With one set of statistics, each later round is over the limit against each earlier one.
  This does not count where a build differs from itself by as much with one set.

- The later build sends a statement in more requests than chance explains, at one in a hundred.

- Both builds have 12 rounds or more.

Otherwise it is open: nobody judges it, and the run ends with exit status 4.
An open item runs again on a fresh clone, where `-only` names it and `-rounds 12 -runs 120` gives each build 12 rounds of ten runs.
Then the numbers decide, and the result says that it holds for these items alone.

An item can be within the limit over all rounds and over it with one set of statistics.
It fails where the statements that run another plan in the later build are over the limit by themselves, and is open where they are so only together with statements whose plan the program does not see.
Otherwise it passes, as it does after 12 rounds, and the result names it.

A statement that not every request sends counts on average as often as each build sent it.
The result names each of them with the number of requests that sent it.
A question by an agent has words that only its own pass writes, since the server looks for questions like a new one and would find those of each earlier pass.

The pass of the server that ends overdue short answers reads each one of the last hour.
So the head before the deletion runs it after its writes, and the head that deletes runs it before its own, with as many short answers.
Its `rows` are those answers, and part 3 judges it like a list.

The result names how many comments and questions each issue of these writes held before the first of them, and how many the largest issue holds.
Where two issues of one size still differ, the later build gets the larger one.

Before anybody measures or reads, each build gives each old question, comment and message the index of its blocks.
The program waits for that, and stops once the rows that wait have not fallen for ten minutes, or after four hours.
A build can also write the windows of the meanings again, once for its release.
`one-source-lists` waits for the end of that too, at most `-index-within`, since it would work beside each measurement.
`values-kept` does not wait for the windows: it compares none, and says so.

`one-source-lists` also gives each older event its row of `event_delivery_state`, where the database has that table and lacks such rows: a later migration refuses a database without them, and the worker takes hours for the events of a large copy.
Each range of `-event-range` events has a transaction of its own, and eight run at once.
The default of 500,000 is for a copy at ten times, so give a small database a small number.
`values-kept` lets the worker do it and waits, so its log says how long a worker takes.

Where a program runs the migrations of a build itself, its log says once a minute what they run: the verbs of the statement with the names of the database's own tables and functions, how long it has run, and the tables that got the most rows since the last look.
At its end the log repeats how long the statements of each one ran, which tables refused it a lock, and how long the copying of the old messages took.
A release that turns old messages into comments leaves their nodes to its worker.
Until this issue's guard of comments stands, `values-kept` leaves such a comment without a node out of its comparison and posts how many there are (`comments_without_a_node_yet`).
If the migrations fail or a server does not start, the log gives the codes and the names of migrations, tables, constraints and settings in the errors of the build.
The rest of those words stays in the directory of the run, since it can hold values of a row.

After the start of each build both programs also look at the servers' own upkeep of the search (`search_upkeep_state.activated_at`), which a worker begins once it has counted every window and every issue.
Dispatch wants that before a newer release runs.
A release from migration `20270101114500` on then removes what did that work before, and until then each write does the work twice.
The programs wait for both for at most 30 minutes.
Without them `one-source-lists` measures nothing, and `values-kept` goes on and says so in its result, since neither of them is a value that it compares.

Another later migration links each follow of a comment's thread to its session, and refuses a follow that no event explains or whose last event says the opposite.
Both programs count these follows before each later build, as long as the database has not had that migration and still has their table.
Else the log says why nothing was looked at.
If there is one, the program ends before the build touches the database, and the clone stays as it is for a person to look at.
A masked copy without any follow ends it too, since such a copy shows nothing about them; a `-trial` goes on.

A migration or a newer server can also open steps of the fill of the stored keys again, mostly with a pause, and `-check-complete` then refuses the copy.
So after each start with a worker the program counts every open step as ended and lets none of them run, since almost every row has its keys from the copy.
The result names these steps for each build.
A copy whose rows have no keys keeps its pause.

`migrate` only notes an index of a large table, and the worker builds it after its start.
`one-source-lists` waits until each index that *index_build_declarations* names stands and is valid, before any `vacuum` and before it measures.
Every five minutes its log says how many are missing and which one is being built, and at the end how long the worker took for each.
It stops once no index build has moved and no index has come for 15 minutes.
Another job of the worker builds the indexes of `search_items`, and only the build itself knows which ones it wants.
So the program reads the worker's log: it waits from the line that says that the worker builds them to the line that says that they stand.
A worker that says nothing within a minute of its start has none to build.
An hour or a measurement alone in which an index of a table came, went or changed does not count, and runs again.

Before its first request, the load reads from the copy which items it may use, for each hour anew.
That may take `-load-ready-within`, 30 minutes.
Then the log names the statement that has run longest, by its id, its seconds and its tables.
The servers and the load go, what still runs in the database ends, and the hour begins once more, if the hours of the clones allow it.
A second load that is not ready in time ends the half as failed.
The result holds how long each load took to get ready and which hour needed a second try, and the program counts that time for the hours to come.

An hour breaks off where the load ends early, where too many requests miss their turn, or where the database forgot a counted statement because its `pg_stat_statements.max` is too low.
The log then says why, and the hour runs again; a broken hour of the later build also fails part 2.
It breaks off too where the judge's report is that of another hour or of another build.
Each hour that does not count stands in the record before the next one begins, and the result names it with the reason.
An hour of the later build that began and ended with an error is for a person.
Where a measure of the load says that it was less than that of ten times production, the result names the measure, and on copies of production nothing passes.

Each build runs the load four times.
The first time only warms the memory: the result names what was over its limit then, and nobody judges it.
The median of the three others decides about each number.
A server also deletes or folds rows once they are old enough, and the two copies are not equally old.
So the run counts the rows that are due for each such job before its first server starts, at the start of each hour, and after the last one.
Each hour counts in any case, and nobody waits for a job.
The result names each of the three hours after which a job of the copy's own rows had less to do than before it, and each in which a server counted the search again.
Where there is one, the hour gives no value for the processors of the original build, and it counts as it is for the later one.
Where the original build has no whole hour for them, the later build passes if it keeps both limits in three whole hours of its own.
A minute of the later build that is missing is never a pass.
Judged are each family of routes, each route that more than a thousand requests a day ask for, and the list of the questions that a session follows, which no route gives.
The result names the number of every other list and write beside them.
The judge's report gives each of them a line, with or without requests, so it is the list of what the program has to judge.
A number that the original build keeps within its limit, the later build has to keep too.
So with the share of answers 5xx: where both builds miss it, the result names both shares and the kinds of errors, and a person decides.
Where the original build misses the limit itself, the statements of one request decide: together they may read at most a tenth more pages and take on average at most a tenth longer, without the reads from disk and the waits for locks.
To know them, the program sends each list, each write and each judged route of reads alone, and takes the statements that the answer needed, those of a trigger at the end of a transaction too.
In the cluster no server has a worker meanwhile, and on one machine the server under load runs beside it.
One call of a statement counts with its mean in an hour.
The request is added up within each hour, and the median of the three sums counts.
A statement that an hour did not count, or whose counter began again in it, counts there with its mean of the other hours, and the result names it with the number of hours.
A call counts with what it takes alone where another family or another judged route sends the statement too, and where the hour counted over a tenth more calls than the known requests explain: many cheap calls of somebody else would hide a dear one.
For a family, each route counts by its share of the load.
A statement that the server sends only after its answer, or that a trigger and the server both send, stands aside from the sum.
The result lists each, and where one request causes over a tenth more of it, or only the later build sends it, a person decides.
A family or a route without a request in the hour, or whose number the judge took no limit for because a part of the load stands in for another service, is judged by its requests alone where the program can send it, and is for a person where it cannot.
Without a request in the hour it fails by the rule that part 3 has for requests alone: over a tenth and over ten pages more, or over a tenth and over 5 ms longer.
The result marks each such family that takes over a tenth longer and passes, and the run is not judged where so many of them do that it is no chance.
Where the program can send under nine tenths of a family alone, as with websockets, every statement of the database is held to the same rule: the family passes if none of them got dearer, and a person decides if one did.
The result names each statement that got dearer, that runs another plan or that only one build sends, however small it is, and the time of the whole request beside the sum.

A list that returns over a tenth fewer rows on the second copy, whose data are older, has to pass for each row too.
Where it takes more for each row, or returns none, the result asks for the statements of both builds from one moment on one copy.
The answers of an agent tell each of their rows: one that is missing with the later build has to be over seven days old by then.
The server refuses a start of these answers that is so old, and `-answers-stay` says how long both builds need it.

The list of an agent's answers begins 72 hours before the newest answer of the copy, but at most 5 days and 18 hours before the first half, since the server refuses a start over 7 days ago.
The second half takes the start that the first one stored.
With fewer than 12 hours of answers after it, or once the server is about to refuse it, nobody can compare this list: the run goes on without it, names it with the reason, and ends with 4 at best.
A later build can read these answers from rows that a copy comes without, and writes them at its first start.
So the run counts, with each build that it measures alone, how many answers each of the 200 sessions with the most of them gets.
If a session gets fewer from a later build than from the original one, nobody can compare the list either, and the result names the build.
`-answers` is a directory with what people decide about the copies, such as a mounted ConfigMap, and the run reads it again every ten minutes while it waits for an answer.
Each answer is a file of it, and none of them has to be there:

- `repair-1.sql`, `repair-2.sql` and so on repair rows of each copy, in this order, before any server starts on it and before the comparison of the rows with the graph.
  `repair-<n>.sha256` holds the SHA-256 of each.
  A file runs as one transaction and sets its own `statement_timeout`.
  Its first line is `-- rows <schema>.<table>=<number> ...`: it has to change exactly so many rows of these tables, or none where nothing is left to repair, and no other table.
  `=any` stands for a table that only its triggers change.
  After a file that names `public.comments`, the comparison reads every comment and not a tenth.
  Where a file stops, or rows still differ after one, the run looks for another file for two hours and then fails.
  Put the new file in the place of one that stopped, and behind one that ran: the second copy takes each file that is there.

- `one-time` says in each line, as `<table>_repair=wait` or `<table>_repair=beside`, what to do about work that a build does once for its release, beside its own load and never beside the other build's.
  Before the first measurement of each build the run names the tables whose rows wait for such work.
  It waits up to two hours for the end of the work of a table with `wait`, measures beside any other, and says so.

- `confirmed` says in each line, as `<family or route>=<dispatch://... of a comment or an answer>`, that a person knows that this family or route touches no table that this issue changes, and where they said so.
  It counts only for one that no request in the hour and no request alone could judge.

- `enough` holds the name of the first counted hour of the later build, `graph-1`, once somebody has read that the processors of the database keep their two limits in it.
  With `-enough-within` the run waits so long for the file where that hour keeps each of its own limits, and then the other two hours do not run.

On a server whose files the login may read, the result also holds the time that PostgreSQL's own processes used in an hour of each build, over the time of a fixed calculation on the same machine.
`-every-limit-missed` judges as if the original build missed every limit, so that what one request takes decides each number.
`loadgen one-source-lists -judge-stored <record>=<build> -judge-stored <record>=<build>` judges stored hours once more, without a database.

The run itself cannot judge the processors of the database, since Cloud SQL's own metric for a clone comes in a file once the clone is gone.
It gives each background pass's share of the processors for both builds, which no limit judges, and the hours that count.
`loadgen one-source-lists -half-log <log>... -clone-minutes first=<file> -clone-minutes second=<file>` then cuts these hours out of the files and holds the whole database to 65% at p95 of the minutes and 85% in the highest one.
Where the original build misses such a limit, the later build may be at most a tenth above it.
An hour that lacks a minute gives no value.
The median comes from the three hours of a build, and from two whole ones the worse for the later build counts; with fewer the call ends with `no result for the CPU`, which is not a pass.
An hour of the original build in which old work of the servers ran gives no value either, and one of the later build counts as it is.
Where the log says that the first hour of the later build was enough, that one hour has to keep both limits.
A minute that was read later comes in with one more `-clone-minutes` for the same half.
`loadgen cloudsql-cpu` writes such a file from Google's monitoring.

`loadgen values-kept` shows that the migrations of a build lose no value of a comment, a question or a request of the command bar.
It takes the servers of two or more builds and one copy: the last build but one serves, people and agents write through it while the last build migrates, and every row is saved through the API before and after.
It compares the two sets, and the facts of each row with those that it reads from `graph_nodes` and `graph_tuples` by itself.
The server does not show each row and each column to everybody, so the program also keeps a copy of the tables in the database, in the schema `values_kept`, until the migration is over.
It compares each column that a table has before and after, and each column that repeats a fact with the graph.
One changed row of that copy has to be named, or the run fails.
An answer that somebody gives during the migration has to be in the row and in the graph.
While it runs, it holds the lease under which a server deletes the runs of the command bar that are older than a week.
A column that the migration deletes is compared as it was with the graph, and a deleted column with values that nobody compares fails the run.
Where a migration of somebody else deletes a table or a column, `-main-deletes <table>[.<column>]=<migration>` leaves it out, and the run names each such entry before its result.
It refuses an entry for a table that it compares, and one for a migration that the run is to judge, which each `-our-migration` names.
A saved row is a fingerprint of each field, so its output holds no value either.
A copy can be migrated only once, so each run needs a fresh one; `PROGRAM=values-kept onesource/stored.sh` makes one from a stored dump of made-up rows.
`onesource/on_clone.sh` runs it in a Job of its own on a masked copy on another server, and then prints no line of a log, since one can hold a text of a row.
With `THEN`, which has the form of `BUILDS`, both scripts run the program once more on the same copy after the first run has passed, with the flags of `THEN_FLAGS` alone.
The short answers of the first run may still be there, so the second one runs with `-own-short-answers`.
With `-stops-on` it shows instead, each in a new small database, that the last build's migrations stop on each fault of `-stop` and name its row.

Both programs start each server with `DISPATCH_VERSION_PASS=off` and `DISPATCH_TABLE_COPIES=off`.
The environment file has to say `DISPATCH_FILE_SEARCH=all` or `DISPATCH_FILE_SEARCH=off`, as the copy was made, and both programs refuse a file that says neither.
`on_clone.sh` takes it as `FILE_SEARCH`; `stored.sh` gives `all`, as its databases of made-up rows need it.
In the cluster `up` needs both, each with a `--dispatch-env` of its own.

With `-masked` each program starts only where the log of the database can hold no text of a row, and only over an encrypted connection.

## The GitHub fake and the results check

`loadgen github-fake` answers Dispatch's REST calls and GraphQL queries at sampled GitHub delays or immediately.
Its test derives requests from server code.
Unknown paths and queries answer 501 and count as unhandled.
It counts requests by endpoint/token and installation budgets between window snapshots.
It logs a line for each counted request, with numbers in place of the repository and the commit.
`cluster.sh up --github-fake sample|0 --github-fake-image <ref>` gives the copy a throwaway App, one installation per repository owner and production-shaped rate-limit headers.
The copy runs production's merge window with `stub-merge-window` answering conflicts;
its listener uses production's GitHub route, `ENVOY_CI_VERIFY=on` and a throwaway webhook secret in state.json.

Add `-graphql-costs FILE` to `loadgen github-fake`, or `--github-fake-graphql-costs FILE` to `cluster.sh up`/`tenfold`, including through `run-job`.
The JSON array entries hold `kind`, `query_sha256`, optional `variables` (an object), integer `cost` ≥ 1 and measurement `source`.
`query_sha256` is lowercase SHA-256 of the exact request body's `query` string: no query normalization or wildcard prices.
The first fingerprint and named-variable match wins; unnamed variables do not restrict it, and explicit null is not absent.
Unreadable/malformed tables, missing required fields, invalid costs/fingerprints and exact duplicate entries refuse startup.
The price sets `rateLimit.cost`, rate-limit headers and GraphQL budget points; request/App counts stay requests, REST stays 1 and 304 stays free.
A query that no entry matches is charged what GitHub's published formula gives its text: one request for each connection under each parent node asked for, over 100, to the nearest whole point, at least 1.
It gave the cost GitHub itself answered for each of the 21 queries of the server measured on 26 December 2026.
*github-fake.json* records `graphql_pricing.table_sha256` over unchanged file bytes, `priced` request counts by kind, `unpriced` counts by fingerprint of the requests no entry matches, and `formula`, where GitHub publishes it.
Reports retain window deltas.
Missing/changed tables leave GraphQL budgets unmeasured; REST/App judgments stay unchanged.
The GraphQL line says how many of the window's requests the formula priced, and the report names their fingerprints.
Without a file the hash is empty; `[]` has a hash but prices nothing.
Cluster inputs must be readable, nonempty regular files ≤ 1 MiB; `run-job` also caps all carried inputs together at 1 MiB.
The wrapper preserves bytes in a read-only ConfigMap, mounts `/etc/github-fake/graphql-costs.json` and records `github_fake.graphql_costs.sha256` in *state.json*.
An exact match does not qualify unmeasured populated subtrees or broader query shapes.

`loadgen pr-heads` replicates source heads at the fake's SHAs; *seeded-heads.json* lists heads and checks.
Replicas remap typed commit keys and matching cached head identities, preserve parser versions and NULL debt, and replace reusable input digests with `''`.
On a headless seed copy, `-seed-repos` first creates clone heads with that no-input sentinel.
The fake (`-pg-file`) reads open, closed and merged heads from the copy's database, lists open heads, answers closed heads closed, and finds merged heads in searches.

`results-load.sh` runs the results check on one machine, with its own NATS, listener, token issuer, fake, a small project of heads and checks, and the judge.
At ten times, the same parts run in `tenfold` with `--github-fake`, `--github-fake-image` and `loadgen run`'s `-mix-change`.
`results-load.sh --help` gives both.

The merges driver is four `loadgen run` flags, beside `-github-fake`: `-merges-per-day N` publishes N merges a day as an open-loop Poisson process (1,450 is ten times the live hub's window), each told to the fake first; `-merge-heads` names *seeded-heads.json*, whose open heads of the deploy repository it merges; `-merge-settings` names *delivery-settings.json*; `-merge-views N` holds N views on `/ws/live`.
The run writes *merges.json*; `loadgen run -h` gives the rest.

## The limits the judge holds

`loadgen judge` writes one line a measure in *REPORT.md* and *report.json*: its state (pass, fail or unmeasured), its value, its limit, its reason and, for a percentile or a share, the counts it was decided on.
*report.json* also says whether the measure is gated (it decides the verdict) or reported.
A measure the run cannot read is *unmeasured*, never a pass.

| Measures | Limit |
| --- | --- |
| `family.<family>.<kind>.p95`, `family.<family>.<kind>.p99` | For each family and kind (reads or writes) the run's plan sent: at most 1 s and 2.5 s for search, 0.3 s and 1 s for a read, and 0.5 s and 2 s for a write, gated; unmeasured with no request in the window. |
| `family.<family>.<kind>.5xx_rate` | At most 1 answer in 1,000 a 5xx, for each family and kind the run's plan sent, gated. A `POST /api/v2/rum/forward` answered 503 `RUM_DISABLED`, as a server without RUM settings answers, is no failure here or in the two rows below; `replay.<entry>.rum_disabled` reports how many. |
| `route.<method> <pattern>.p95`, `route.<method> <pattern>.p99`, `route.<method> <pattern>.5xx_rate` | The limits of the route's family and kind and at most 1 answer in 1,000 a 5xx, alone, for each route but `GET /api/v1/projects/{key}/artifacts` the run's plan sends over 1,000 times a day, and for each route that a `--mix-change` adds to or moves to, whatever its count, gated; the day is the named one, or the mean day of a load by agents; reported where the hour the run replays holds no request of it. |
| `errors.all.5xx_rate` | At most 1 answer in 2,000 a 5xx over every request the server timed, gated. |
| `live.<path>.p99` | At most 1 s from an event's commit to its delivery on each path the server times (`events.DeliveryPaths`: a live socket's fresh frame, `socket`, and Envoy's bus acknowledging its publish, `bus`), gated; unmeasured with no delivery in the window. Where the scrapes hold no such series, as from a build without the harness's own, the run times each path itself, from the event's `created_at`, never later than its commit: `socket` to the arrival at the driver's live sockets, `bus` to the event row's `published_at`, an event still unpublished at the run's end counting as over the limit. |
| `results.p95`, `results.p99`, `results.5xx_rate` | At most 0.3 s, 1 s and 1 answer in 1,000 a 5xx over the results family (`GET /api/v1/issues/{key}/results` and `GET /api/v2/issues/{key}/checks` together), gated; unmeasured under 1,000 requests; each route's p95 and p99 are reported. |
| `results.github_requests_per_read` | At most 0 GitHub calls a results read, from Dispatch's GitHub call counter under the caller kind `results`, gated, in a run that names the fake. |
| `github.<installation>.<core\|graphql>.calls_per_hour`, `.busiest_hour`, `.f349`; `github.app.calls_per_hour` | At most 50% of the installation's hourly limit, gated; the busiest hour at most 80%, gated for a window of one hour and reported for any other; at most 40% (f349), reported; the App's own calls an hour, reported with no limit. |
| `github.fake.unhandled` | At most 0 requests the counted fake process answered 501 since it started, not just in the window. Gated in a run that names the fake; unmeasured without its counts at both window ends. |
| `copy.snapshot_to_build_hours`, `run.ready_to_start_hours` | At most 24 h from snapshot to build start and from copy ready to run start, gated under `-floors tenfold`. |
| `load.plan` | The mix file that `loadgen judge -mix` names (default: the step's one *mix-<day>.json*) holds a load by agents (schema 2), and its SHA-256 is the one that the run recorded. *REPORT.md*'s "The planned load" gives the versions of its rules, its days and hours with their reasons, each group's share and the routes left out. Gated under `-floors tenfold`. |
| `load.rate_multiple` | The run's rate multiple and session multiple are both the mix file's own. Gated under `-floors tenfold`. |
| `load.share` | The share of the load that the run sent (`-share`), 1 when it names none. Under 1 the line has no verdict, so the run passes no load, and each other line keeps its value and limit. It fails when the webhooks were sent at another share than the requests. Gated in both cases, and under `-floors tenfold`. |
| `load.one_project` | Only for a run with a `one-project` line. The line has no verdict and names the project, so the run passes no load at ten times, and each other line keeps its value and limit. Gated with `-floors tenfold` and without it. |
| `replay.<entry>.p50`, `.p95`, `.p99`, `.refused` | Only for a `one-project` line, beside each entry's reported `.offered`, `.sent`, `.answered`, `.dropped` and `.5xx`: the times that the replay measured for that line alone, p95 at most 0.5 s and p99 at most 2 s, both gated, and its 4xx answers by code, reported. Unmeasured when the replay sent under 95% of the line's offer. |
| `closes.count` | For a mix of `mix-agents`: the closes that answered 200 and wrote `issue.closed` are at least their planned count N less 4 × √N. A run whose closes became other changes of an issue fails here. A mix file that names no share fails, and one with the share 0 has no verdict. Gated with `-floors tenfold` and without it. |
| `closes.p95`, `.p99`, `.5xx_rate`, `.without_event` | Over those closes alone, timed at the replay: p95 at most 0.5 s and p99 at most 2 s; at most 1 request to close in 1,000 with a 5xx answer or none; and none that answered 200 and wrote no `issue.closed`. The p99's reason names the number of closes it rests on. Gated with `-floors tenfold` and without it. |
| `closes.p50`, `.slowest`, `.refused`, `.github_reads` | The closes' median and slowest time, the refused ones by code, and how many called GitHub, beside production's share where the mix file has it. Reported. |
| `load.peak_hour` | The database time for each connected agent in the mix file's peak hour is at least that of each other hour that counts, and the peak hour counts. Gated under `-floors tenfold`. |
| `load.route.<method> <route>` | The requests sent in the window are at least the planned count N less 4 × √N. The line fails too when the planned rate is under the required rate, or when the run holds no entry of a planned route. A route that the replay left out, with at most 100 requests on the mean day, has no verdict. Gated under `-floors tenfold`. |
| `route.<method> <pattern>.*`, `load.route.<method> <route>`: `pass, not yet explained: lighter than production` | The state in place of a pass where the run's `db_calls` or answer bytes of that route are under 80% of production's, or where production has a median and the run has none (not logged, or no request with success), until `loadgen judge -explained` (`loadgen judge -h`) gives the reason. `load.route_calls` is the number of routes compared, unmeasured with none and gated under `-floors tenfold`. |
| `load.open_sockets.GET <route>`, `load.socket_opens.GET <route>` | The mean number of sockets open in the window on `/ws/live` and on `/ws/doc/{room}` is within 5% of the number that the mix file says must be open, gated under `-floors tenfold`. The opens of either route against their planned count, where the plan holds one, are reported. |
| `load.live_sessions` | At least 22,890 mix sessions: the sessions' `listener` alone supplies `envoy_active_sessions`, less `pr-subscribers` sessions. The judge does not add `dispatch-listener`'s view of the same registry. Gated under `-floors tenfold`; unmeasured if either count is missing. |
| `load.sent_over_offered`, `load.live_sessions_over_scheduled` | At least 0.95 of the schedule sent, and at least 0.95 of the scheduled live sessions held, gated under `-floors tenfold`. |
| `load.registered_sessions`, `load.registered_sessions_over_scheduled` | A run that registers fewer sessions than it schedules uses these instead of `load.live_sessions_over_scheduled`. The listener holds at least 2,289 mix sessions and at least 0.95 of the scheduled registrations. `load.live_sessions` uses the fewest sessions Dispatch's `GET /api/v1/agents` listed in the window, read once a minute, less pull-request subscribers. The listed count is unmeasured after two consecutive failed reads or more than one failed read in ten. Missing subscriber evidence leaves it unmeasured too. Gated under `-floors tenfold`. |
| `load.session_senders_planned_but_silent`, `load.session_requests_under_another_id` | At most zero planned session ids that sent nothing and zero requests sent under a different id. The record separates registered and added sessions and reports their planned-over-listed counts. |
| `load.unregistered_session_writes` | At most zero writes from added or unknown session senders, or to unregistered session addressees. Item authors retain their identities. |
| `load.added_session_read_plan_share`, `load.daemon_writes` | The added ids' share of distinct ids planned for session-naming reads, and daemon writes, reported without gates. A daemon id is its credential, not a listener session. Modelled read clients are recorded separately from ids named in requests. |
| `db.cpu.p95_1m`, `db.cpu.max_1m` | The database's CPU over its limit in 1-minute means, p95 at most 0.65 and the highest at most 0.85, from *db-cpu.json* (the Postgres pod's samples) or *cloudsql-cpu.json* (Cloud Monitoring, for a database outside the pod), gated; unmeasured with no CPU file, no sample, or a minute of the window with no sample, except that a sampled minute over the highest-minute limit still fails that line. |
| `search.costs`, `search.<kind>.cores` | For each kind of search statement, the processor time of one, its rate and the two multiplied, beside the p95 of the requests that ran it. Processor time is execution time less I/O time and lock waits (*pg-statements.json*), and leaves out parallel workers. `search.costs` fails with the reason when a statement searches and is of no known kind, when `track_io_timing` is off, or when the processor time would be negative. Reported. |
| `deploy.write.p95`, `deploy.write.p99` | At most 0.5 s and 2 s over `POST /api/v1/deploys` and `POST /api/v2/deploys` together, gated; unmeasured under 100 writes. |
| `deploy.open_checks.ratio` | The copy's open issues with a live production or graph result over the source's, at least the copy's multiple, gated. |
| `deploy.lock_wait.max` | At most 2 s: the larger of consecutive sampled waits and `pg_locks.waitstart` age. Gated; unmeasured if over 5% of reads failed, the interval is unknown, or adding one interval could cross the limit. |
| `hub.dirty_age.p99`, `hub.recompute.p95`, `hub.recompute.p99` | At most 3 s, 0.3 s and 1 s, from the live hub's dirty-age and recompute series, gated; each unmeasured under 100 observations, and reported where the measured build exports no such series. The recompute series leaves out the hub's expiry of a view, which sends it with no recompute. |
| `hub.merges.unacked` | At most 0 refused, failed or unacknowledged envelopes, including merges the fake refused; a pending envelope gets one minute after the last merge. Gated; unmeasured if the driver made no envelope. |
| `hub.views`, `hub.github_requests_per_changed_head` | The delivery views the run opened (`-merge-views`), with how many a snapshot answered; and the requests the fake answered in the window over the merges published, unmeasured without the fake's counts at both ends of the window or with no merge; both reported. |
| `pods.restarts` | At most 0 container restarts over the window, gated. A restart seen fails; else a missing or unread listing is unmeasured, as is a pod gone before the end listing unless *pods-window-deleted.json*, a complete watch from the start listing's resourceVersion, holds its DELETED event, same UID, in the window. |
| `nats.store.<pod>.peak` | Each hub pod's peak use of its claim in GiB, at most the store watch's 80% stop line, reported, in a run that declares `hub_store`. |
| `delivery.attribution_pass` (`.largest_lane`, `.send_p50`, `.commit_to_last_ack`) | On a seed: staged window passes against 110 events; largest lane against 100. Send p50 uses the window histogram. Max commit-to-ack needs stamped batch evidence for every pass event, with each batch maximum in that pass; incomplete evidence is unmeasured. Reported. |
| `bus.stream` | The bus stream's `allow_batched` (set by `up --bus-allow-batched` or as made), `allow_atomic` and `dispatch.stream-generation`, or absent. Reported. |
| `ci_lane.mode` | The CI lane's mode at the window, whether and why the run switched it, and its backfill's start, end, heads written (its value), spacing, fake core limit, build, head and pod. Reported; a mode the setup did not choose fails, gated; unmeasured without *ci-lane.json*. |
| `effects.lost`, `effects.doubled`, `effects.number_gaps`, `effects.cross_project_cycles`, `effects.out_of_order`, `effects.missed_frames` | Each acknowledged write stored once, dense issue numbers, no cross-project cycle, and complete ordered subscriber frames: at most 0, gated (`loadgen effects -h`). An event that a later transaction wrote with an earlier write's marker, as an edit does for the approval request open on its document, is owed to the sockets open when it was written. A standing socket that the server ends, as it ends each at its greatest age, opens again as the web app does, with `since` its last event: an event that the server sends again then is delivered, and one that it does not send is missed. Missing evidence is unmeasured; the cycle line is reported when no link was created. |
| `probe.<family>.leaks` | At most 0 forbidden items, counts, ranks or events per family, gated. No read, failed control or unread count/rank is unmeasured; sockets also need both probe writes answered 2xx. |
| `standin.<key>.served` | Each stand-in the run started passes when alive as the window opens and once the replay has ended, by what it counted between the two (a call that its caller left in the warm-up is not counted; one that began in the warm-up and was left in the window is; where the count as the window opened is missing, the line is unmeasured, says so and gives the counts since before the warm-up), with at least one answer, no refusal or abandoned call (for `session_list` the line counts the callers that left while the real listener worked), and at least 0.95 of its publishes taken by the bus; otherwise, or with a sample not of the mix's day, it is unmeasured. Gated, but for `chat` and `model_gateway` when no call reached them. |
| `route.<method> <pattern>.p95`, `.p99` and their families' where the file store or the secrets broker is a stand-in | Each says how the stand-in was timed. A failure is reported and not gated where the stand-in's fallback answer alone is at the limit or over it for more of the line's requests than the limit lets pass. |
| `part.<name>` | A part the run ran whose file has no line of its own, unmeasured where that file is missing or unread, gated. |
| `background.<loop>.base`, `background.<loop>.start_deviation`, `background.<loop>.start_share` | With the pre-window phase and a base (`--background-base`, or at M 1 its own start), per gated loop: base ≥ 20 (Legion facts: pending events + workflow-stale issues), and start ÷ (M × base) within 0.1 of 1 (≥ 0.9 only for compaction sweep). Gated; missing count or mismatched T/CI lane leaves lines unmeasured, zero base leaves start unmeasured; loops stopped by CI lane mode have no line. |
| `background.pod.<pod>.stop_after_last_write`, `.stop_after_cutoff_write` | Each captured old UID stops within 120 s of its own receipt-confirmed send, under both Actual and frozen pre-scale Cutoff clocks. Unknown origins or uncertainty crossing the bound are unmeasured. |
| `background.pods.latest_stop_apart`, `.latest_stop_apart_cutoff` | The runs' chronologically latest old-pod stop delays, each from that UID's own origin, differ by at most 60 s under both clocks, using the full uncertainty intervals. |
| `background.rooms.held_at_stop` | Every room the open-documents drive held is connected when step 4 stops api and rooms pods, gated; derived in `judge-input.json`'s `background.prewindow.rooms` from *phase-rooms.json* (required by `phase` beside *phase.json*). |

The deploy lines appear when the mix holds a deploy write, and the hub lines for a run with *merges.json*.
The phase report separates replay offers from transport-confirmed sends and lists incomplete entries; neither count proves committed writes.
Its room and per-pod stop gates remain required without a comparison base; only cross-run comparisons need the base.
Phase send events and stop observations share the coordinator's `/proc/uptime` clock; probes bound sends without comparing host wall clocks.
`phase.json` records the cutoff, old pod UIDs and probes; producer reports retain attempts and receipts.
HTTP receipts need the tested server's additive `X-Dispatch-Process` response header; older builds remain usable but provide no positive receiver identity.
Broker acknowledgements and listener answers do not prove old-pod receipt;
unresolved sends remain unmeasured unless strictly dominated by a later confirmed send to the same UID.
A missing or unread file of a declared part makes its lines unmeasured.
`summary.json` names `probe`, `github_fake`, `merges` and `effects` from run flags;
`-step-parts` declares `pod_restarts`, `pg_statements`, `hub_store`, `pr_subscribers`, `layout`, `rollout`, `background`, `phase`, `webhooks`, `stand_ins`, `attribution`, `bus_stream` and `ci_lane`.
An edit, or an upload of a document's next version, may have landed where its reply was lost, was a 5xx or says that its `Idempotency-Key` is in flight or committed: the replay makes that document's next one from its newest version (*summary.json*'s `mix.edits.unanswered` counts them).
The effects lines count no such write as acknowledged.
The replay sends an edit drawn for a document that no edit can be made for to another of its documents, and *summary.json*'s `mix.edits` counts those (`moved`) and why no edit could be made (`no_edit_by`).
A refused claim of the mix is drawn for an issue a person holds or, where the copy holds none, for one that a session of the replay has claimed.
An entry the replay sent under 0.95 of its offer (`summary.json`'s `unmeasured_entries`) leaves every line over its route unmeasured:
its family and kind's, its route's, the results or deploy lines it belongs to, and `errors.all.5xx_rate`.
Sends count completed transport writes, including requests whose reply was lost, but not failed dials or authentication setup.
Routes quiet in the selected hour keep their lines, unmeasured and not gated, without added traffic.
Without `-floors tenfold` the load lines are reported and not gated.
`loadgen judge -h` gives its exit codes.
`GET /api/v1/projects/{key}/artifacts` is gated only with its family; its p95, p99 and largest answer are reported.
The judge's other lines are reported: the count, p50 and 5xx count of each family and kind and of each route of more than 1,000 requests a day, each pool's acquire p99, live delivery's p50 and the deliveries whose commit stamp did not come within 60 s, the outbox's oldest unsent age, the database's lock waits, disk operations and top statements, the replay's counts for each mix entry, and each family's p95 beside its request lines' p95.
`loadgen judge` writes no `open_docs.*` line; `loadgen open-docs-judge -h` gives that judge's clauses and limits.
The report's Disturbed pods section lists each pod of the run the cluster preempted, evicted or failed, and where in the step, and gates nothing (`cluster.sh --help`).

### Missing request lines

A server writes one line for each request it serves, as text or as JSON, and every reader here takes both.
A line can be lost: a server drops lines while the queue to its log is full, and a follow of its log can miss a rotation.
The servers' own histogram counts a request whose line was lost, so only a verdict that also reads the lines depends on them: the p95 and p99 of the search routes, which count each answer marked degraded above every limit, and `void.search.cold_graph`.

For each search route of the mix, `loadgen judge-input` sets the requests the driver made in the window beside the lines that the Dispatch pods' logs hold of those requests.
The driver sends each of them with a `User-Agent` of that run alone, so neither count holds a warm-up request, another caller's or another run's, and both hold a request sent in the window and answered after it.
The driver's count is of the requests it wrote to a connection, answered or not, which is never under the answered ones: a request that no server logged is missing, whatever became of it.
More lines than requests, which a request that the transport sent twice can give, count as none missing.

Each missing line counts as a request slower than the limit in the p95 and p99 of its route and its family.
Where that turns a pass into a miss the measure is unmeasured, and its reason names the route, both counts and the share; a miss stays a miss.
With a line missing, `void.search.cold_graph` takes the servers' own count of such answers (`envoy_dispatch_search_degraded_total`) where it is higher, and is unmeasured without one.
`route.<method> <pattern>.lines_missing` reports each search route's count, 0 included.
`void.search.<method> <pattern>.request_lines` reports the share of the driver's sent searches whose request lines were read.
At least 99.5% passes; less voids the reading even when the search's other limits already fail.
`void.server_metrics` reports every Dispatch server's metrics gap longer than two scrape intervals, with the server and its time bounds.
For Cloud Monitoring, the deciding CPU readings and `void.disk.write_limit` require every whole minute of the run's window by timestamp.
The disk-write reading needs both operations and bytes in each minute; absent minutes are named and never treated as zero.
Reports show each replay or neighbour minute above 105% of its schedule as a diagnostic, not a void or a run-limit failure.
`request_lines.dropped`, `.failed` and `.abandoned` report what the servers themselves counted of all their lines, a second reading that decides nothing, unmeasured for a build that counts none.

A reader that finds no request line in its window fails or leaves its reading unmeasured, and names the log.

The load acts as the people and sessions of the copy, so a request line of a scratch server can name a real person.
Such a line is made-up work: it says nothing about what that person did.

### Search slots

A Dispatch process has `DISPATCH_MEANING_SLOTS` slots for searches by meaning, 4 where its environment does not set it.
A search that finds none free waits up to 2 s for one, then answers by keywords alone.
*REPORT.md*'s Search slots section and *report.json*'s `search_slots` give four readings of the measured window that explain the searches that got no slot.
They have no limit, and they decide and void nothing.
`loadgen judge-input` reads them from *search-records.csv*, *pg-statements.json* and *pods-window-start.json*, and the section names what is missing where a reading is unmeasured.

- **The wait for a slot:** the searches that asked for a slot, the share that waited and the share that ended without one.
  The quantiles are over the searches that waited.
  A search of kinds that have no meaning index takes a slot only if one is free, and its record does not say that it found none.

- **The time a search holds its slot:** the sum of the steps of its record that run in the slot, which `searchStepPlaces` (`slot_readings.go`) names.
  The share of the slots in use is the sum over the window divided by the slots of all servers that serve searches, times the window's seconds.
  *pods-window-start.json* holds the environment that each of these pods ran with, and the slots of each pod are added up.
  Where the step holds no such listing, each server of *layout.json* counts with the default, and the section says so.
  The section also gives the lowest and the highest minute.
  The share is too low, since related-item checks hold slots too and no search record shows them.
  *related-checks.json*, where the step holds it, gives the seconds of the checks that a write ran, the waits for a slot included.

- **Parallel helpers that got no connection:** the share of the helpers that searches over the vector arms asked for and that got no connection, over the window and by the minute in which the search began.
  A server that writes no `statement_helpers` step leaves it unmeasured.
  The time of that step is the sum of the helpers' times, so it belongs to no sum of a search's steps.
- **Active sessions with no wait:** the database's sessions in state active that wait for nothing, in the samples taken while a search waited for a slot in vain and in all other samples.
  Such a session can still wait for a CPU, so the count is no reading of the CPU.

`loadgen pg-statements` counts the active sessions once a second (`-activity-interval`), on a connection of its own, and leaves out its own connections.
The `db.backends.*` lines, the limiting minutes and the 1-minute series take the first sample of each minute, so they compare with runs that sampled once a minute.

## List, ask and continuation workloads

[WORKLOADS.md](WORKLOADS.md) describes the ten-times, issue-list and ask corpora, the route mixes that read them, and the checks and Jobs that measure them.
It also says how to finish the retired one-time fills of an old replay dump.

## Command help
The executables accept both `--help` and `-h`; `natsmem` and `webhook-corpus`, which Go runs directly, print theirs on stderr.
For the generator examples, run the local setup first to build its binary.
| Program or helper | From `packages/envoy/loadtest` |
| --- | --- |
| loadgen | `./stack.sh loadgen --help` lists every command; `./stack.sh loadgen <command> -h` describes one and its flags. |
| browsertype, natsmem | `go run ./browsertype --help`, `go run ./natsmem -h` |
| cmd/webhook-corpus | `go run ./cmd/webhook-corpus -h`, `mix -h`, `scan -h`. [README](cmd/webhook-corpus/README.md): flags, inputs, exit statuses. |
| stack.sh, run-step.sh, run-series.sh, restart-step.sh, polls-limits.sh, polls-check.sh, restore-proof.sh, results-load.sh | `./<script> --help`, as `./stack.sh --help` |
| cluster/cluster.sh, cluster/render-nats.sh, vm/vm.sh, vm/sample.sh | `<path> --help`, as `cluster/cluster.sh --help` |
| [common.sh](common.sh) | Sourced, not executable: shared setup, locking, CPU checks and step-window helpers. |
| [replay.sh](replay.sh) | Sourced, not executable: replay helpers, whose entry points `./stack.sh --help` lists. |

## Standing inputs

| Input | Purpose |
| --- | --- |
| [Baseline routes](routes-2026-10-26-1719Z.txt) | Weighted routes for the synthetic GET workload. |
| [Spec-loop routes](routes-spec-loop-2026-11-03.txt) and [sensitivity routes](routes-spec-loop-sensitivity-2026-11-07.txt) | The loop's request mix and a variant using cheaper reads in place of meaning search. |
| [Polls routes](routes-polls.txt) | The question map and the answers poll at ten times production's mean rates, for the polls run. |
| [Open-documents reading](open-docs-2026-11-30.json) | Peak open documents on the file's day (size and sockets), embedded in `loadgen`, held by `loadgen open-docs` and printed by `loadgen open-docs-reading`. |
| [Broker calls](broker-calls-2026-11-30.json) | Request/status counts for routes calling the secrets broker and broker-token callers on the file's day, with capture commands; numbers only. |
| [Replay manifest](replay-2026-10-26.json) | Replay bundle and seed dump names/digests; `loadgen replay-input manifest` prints the embedded default for `cluster.sh replay-prepare`. |
| [Replay residual](cluster/replay-residual.md) | Gaps between captured workload and cluster replay; `loadgen replay-input residual` prints the embedded notes. |
| [Outage buckets](outage-2026-10-26-buckets.csv) | Reference input for code-path count comparison. |
| [Pull request subscriptions](pr-subscriptions-2026-11-30.json) | Peak PR subscriptions per session on the file's day, held by `loadgen pr-subscribers`. |
| [Loop-seed TSV](proposals-64796913-byid.tsv) | Proposal input for the spec-loop seed. |
| [Reference sample](refs-sample-2026-10-27.json) | Input shape for seeding document references. |
| [GitHub latency sample](githubfake/github-latency.json) | Real GitHub read timings and check-run counts served by the GitHub fake. |
| [Public projects](public-projects.sql) | The query on production that writes the file of `--public-projects` and `-public-projects`. |
| [Commit trigger](commit-trigger.sql) | Event commit and editor marker-copy triggers for test databases; embedded in `loadgen`, printed by `loadgen trigger-sql`. |
| [Request roles](request-roles.sql) | Roles that Dispatch's migrations make and that a dump leaves out; each restore of a dump or a seed makes them first where the server has none, since the dump's row policies and later migrations name them. |
| [VM configuration example](vm/deployment.example.json) | Placeholder deployment configuration for the VM driver. |
| [Cluster manifests](cluster/manifests/) | Kubernetes templates for the cluster copy. |

## Differences from production

- The local stack shares one host with its generator:
  one Dispatch process, NATS server and listener on a local PostgreSQL 18, behind a latency proxy by default.
  Its CPU limits, sandbox and network paths may differ from production's, so its results are no production capacity numbers.

- The default seed is synthetic.
  A project replay restores a reconstructed seed, not a live production database.
  The ten-times run's copy is production's data with its credential columns masked and its private text scrubbed, multiplied, so its largest issues and its spread of sizes are production's.
  The cluster and VM copies isolate the services but do not reproduce every production dependency.

- By default the cluster copy's database is a Postgres pod at production's major version, CPU and memory, not Cloud SQL: it has none of Cloud SQL's storage layer or agents, and the report names its database as the pod.

- Each hub pod's claim holds one run's writes, not production's retention, unless `--nats-volume` asks for more, and a store watch stops the run at 80% of a claim (`cluster.sh -h`, "The hub's data volumes").

- With `--github-fake`, the copy's GitHub is the fake: it answers at a sample's delays and does not hold GitHub's facts, only the shapes Dispatch decodes.
  Without it, the copy has no GitHub App, no fake and no seeded pull request heads.
  `--merges-per-day` has `loadgen delivery-settings` give a copy lacking delivery settings agent-infra's.

- Outside services are stand-ins, never production endpoints.
  Rewrite returns its input and Define a fixed sentence.
  Sampled service timings exclude recorded database waits and remain upper bounds on service time.
  `--file-store-sample` uses request lines of routes that can call storage, which do not distinguish stored bytes from database-held bytes.
  Embedding queries use their sample; document batches, which have no per-call record, take the positive `--stub-embed-documents-latency`.
  Legion replays failed reads as failures and holds publishing during the stopped-worker phase except its M-fold step-3 schedule.

- The copy's merge bot runs in `print`, where production's runs in `stage`: staging builds commits and pushes them through production's secrets broker, which no copy may reach.
  So the load has the bot's reads and records of each judgement and not the statements of its staging step.
  The copy has no ClickHouse event store and no decision model for the command bar: the one statement that production's workers send PostgreSQL for that store is not in the load.

- Service tokens use the copy's issuer and audience.
  The boot gives the stand-in's refusal of each refresh token the dump masks 30 s, and goes on.
  People sign in before the window, so their hourly confirmations come in one burst at the hour's end, not spread as production's are.
- Test identities and session delivery approximate real clients.
  Simulated dashboard streams do not hold a browser's query cache.
  Document editors run only when requested and simulate no formatting, deletions or awareness updates.

- Workloads on a stub embedder, as the local stack's, do not measure production's embedding service.

- Never use the load generator on production.
  An explicitly supplied foreign test stack does not get the local reset or process sampling.
  Commit-derived measurements need the [commit trigger](commit-trigger.sql), and commit-to-delivery and the editors' durable latency also `track_commit_timestamp`; without them the Hold check reads judgments 2 and 3 `UNKNOWN`, or `FAIL` on failing delivery limits, never `PASS`.

## Tests

Run the tests from `packages/envoy`, as CI does.
The cluster and VM tests run one part at a time; `--parts` lists them.
Each part of a `cluster_parts*.bzl` list, which `cluster_part_lists.bzl` registers, is a one-shard Bazel target, `cluster_<part>_test`.
The campaign's command, scheduling, rulings, recall, storage and catalog checks have separate `loadtest_campaign*_test` targets.
Neighbour seed and drive targets share helper-only fixtures; profile and comparison cases run in `loadtest_shape_report_test`.
`go test -run '^TestLoadgen' ./loadtest/` holds every `loadgen` command to a help that describes it and each of its flags.

```bash
cd packages/envoy
go test ./loadtest/...
bash loadtest/cluster/cluster.test.sh --parts
bash loadtest/cluster/cluster.test.sh <part>
bash loadtest/stack.test.sh
bash loadtest/vm/vm.test.sh --parts
bash loadtest/vm/vm.test.sh <part>
```