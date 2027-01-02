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
On the cluster copy, `cluster.sh open-docs` and `--open-docs M` use the binary's reading, and `cluster.sh` reads its rows and bands from `loadgen open-docs-reading`.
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
Before it creates anything, `up` reads the namespace's ResourceQuotas and refuses the run's new claims when they do not fit the `requests.storage` room left, naming each claim and the quota's numbers (`cluster/cluster.sh --help`).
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
The cluster copy uses a runner pod for load and separate Postgres, two listeners and three-pod NATS hub pods.
As in production, Dispatch calls `dispatch-listener`, which runs Dispatch's own image; sessions, webhooks and the driver use `listener`, which runs `--listener-image`.
When fewer sessions register than the run plans, Dispatch calls `session-list` instead: its `roster-front` forwards to `dispatch-listener` and adds only the unregistered sessions to the lists.
`REPORT.md` names each listener's mean CPU, its CPU limit and its share of that limit; a full listener is reported without a new void rule.
Postgres defaults to production's tier (`up --pg-cpu`, `--pg-memory`, `--pg-compute-class`; `db-size` changes all three on a standing run), and Dispatch to one server of 16 CPUs and 32Gi (`--dispatch-replicas`, `--dispatch-cpu`, `--dispatch-memory`).
From 64 CPUs on Postgres gets the settings of the machine production moves to, and on a ComputeClass whose name ends in `-large` no other pod of the namespace shares its machine: `--pg-cpu 96 --pg-memory 624Gi --pg-compute-class dispatch-scratch-db-large`.
The listeners default to production's sizes (`--listener-cpu`, `--listener-memory`, `--dispatch-listener-cpu`, `--dispatch-listener-memory`): `dispatch-listener` requests and limits 500m CPU and 1Gi memory.
With `up --listener-compute-class CLASS`, `listener` runs on a machine of that ComputeClass that no other pod of the namespace shares, for an hour whose load a shared machine does not carry; the default is `none`, and a take-over without the flag keeps the run's class.
The runner takes 8 CPU and 16 Gi, or `up --runner-cpu`, `--runner-memory` and `--runner-compute-class`: a neighbour load at ten times receives some 80 GB a minute, more than a shared node gives one pod with room to spare.
`--pg-volume`, or `--source-size-gib` × `--claim-multiple`, sizes the Postgres claim with 30% free.
Postgres's own log has a claim of its own that goes with the pod, 64Gi or `--pg-log-volume`: a window at ten times writes about 100 MB of log a minute.
`--nats-image` sets the hub's NATS image, and `--nats-volume` each hub claim; a persistent disk's speed grows with its size (`cluster.sh -h`, "The hub's data volumes").
With `up --database cloudsql`, the run's database is one outside the pod, named by `--db-host`, `--db-port`, `--db-instance` and the login Secret `--db-login-secret`; the target guard refuses production's address and any instance outside `--instance-prefix`.
The runner uses credentials made for this copy.

**The migrate step.**
`up` probes Dispatch's image for `envoy-dispatch migrate`.
When present, every Dispatch start (`up`, step reset, `copy`, `start --reuse-copy`, `redeploy`, `replay-prepare`, `--fleet`, `--rollback-after-ddl`) and roll (`rollout`, `replay-mix --rollout-at`) first runs `migrate-<deployment>` (`manifests/dispatch-migrate.yaml`), then starts servers with `DISPATCH_MIGRATE_STEP=on` and waits for `/readyz`.
On a copy of production `loadgen warm-migrate` runs before that Job, for at most 1,800 s, and reads the rows that migrate looks up into the copy's memory; the Job runs whatever its result.
It does not run for `replay-mix --rollout-at`, whose Job runs while the replay measures the database.
A failed Job stops the command and logs to `logs/migrate-<deployment>.log`.
Builds without `migrate` migrate at boot and wait for `/healthz`.
`up --no-migrate-job` skips the Job, and then each of these starts and rolls refuses a database whose `release_pass_receipts` holds no receipt of the build's commit, as after a scrub: its servers would never be ready, and only the migrate step writes the receipts.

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
`loadgen restore` and `loadgen copy` each take an older snapshot only by name (`-accept-dump <snapshot time> -accept-dump-reason <text>`), and *copy.json*'s source records its age and the reason, which the judge prints beside that age.
`loadgen dump -dsn-file <file> -out <dir>` writes a dump of the same form from a database `dispatch-seed` seeded, so a small copy can prove each step first; its copy's source is of kind `seed`.
With `-of-copy` it dumps a copy that `loadgen copy -scrub-only` scrubbed and whose title check is recorded; a database restored from that dump is only multiplied, and its source record keeps production's snapshot, with the new restore's start as the start of the build.
With `-dump <dir> -dump-manifest-sha256 <hex>`, `loadgen restore` takes only the dump whose `manifest.json` has that SHA-256.
With `--dump-key-secret projects/<project>/secrets/<name>/versions/<number> --dump-manifest-sha256 <hex>` the prefix is a sealed dump's, `sealed/<snapshot>/`, whose objects are encrypted with a customer-supplied key.
The restore then mounts no bucket: `loadgen restore -dump-bucket` reads the key and the objects as that ServiceAccount, gives `pg_restore` each table's rows on standard input and writes no row to a file.
Before the first paid preparation, and again when either commit is another, `restore-proof.sh <release> <head>` proves that the head's migrations run on a restored dump of the release that production runs:
it restores that release's empty schema with `loadgen restore` on a new local server, as a login that is no superuser, and prints the last migration, the owners and the views read, or the migration that stopped.
On a machine for heavy runs the manual target `loadtest_restore_proof_run` runs it with the two commits of `restore-proof.request` at the repository root.
`cluster.sh copy` multiplies rows per project by `--multiple` (or the smallest multiple reaching 10× per item kind;
`cluster.sh --help`), scrubs private text, renames private project keys (recorded renamed in *copy.json*), and ranks source and copy;
each replica holds its own workflow plans and runs. *copy.json* records the dump, restore start, multiple and its rule, and ready time.
A document whose text the parser refuses does not stop the copy: each of its replicas keeps the room of its source, and *copy.json* counts them by refusal in `rooms_kept`.
On an unrestored database outside the pod, `--recovery-point` and `--build-start` supply the snapshot and build start;
`start --reuse-copy` restarts a finished copy, and a copy in the pod outlives its run only as a snapshot (`--snapshot`, then `--from-snapshot`).
A snapshot made without `cluster.sh snapshot` needs the label `dispatch-loadtest/copy` and the copy's *copy.json*, given as `--copy-record FILE`; a run writes the probe projects itself where that record names none.
A record that names no `ready_at` needs `--tree-fill-wait`, and the launch refuses it without.
Only the base's control (`shape --base-build`) takes a record with no `ready_at` and no `--tree-fill-wait`: it then counts from the record's `finished_at`, which comes before the copy is ready.
*copy-steps.json* holds each multiply step's end, which *REPORT.md*'s fill section times, not gated.
`loadgen copy -scrub-only` ends a copy after its scrub, before a multiple is chosen, so one scrub serves several copies of the database's disk.
Finish each of them with the same `-copy-id` and its own `-multiple N` (1 or more, once), by a build with the same scrub, before a server runs on it.
That second run refuses a database on which a server has started since the scrub, and keeps a ranking of the scrubbed copy that it finds in *copy.json*.
Before it multiplies, each copy ends the server's fill of `meaning_vectors` and builds the indexes that migrations leave to a server, since a server would do that work on the rows of every replica.
Its times count from the start of that second run; *copy.json* keeps the scrub's start as `scrub_started_at`.
The scrub's last step masks what is left of production's sessions: their titles, the names of their groups and tokens, the directory, host, machine, tmux session and pane of each origin, and the titles in delivery errors and delivery events.
So a `pg_dump` of the scrubbed database can be restored for each copy instead of a copy of its disk: the second run there scrubs, masks and checks nothing again.
`-scrub-only -fill-source` then ends the fills of `meaning_vectors` and of the stored keys on the scrubbed source, so the dump carries both and no restore of it writes them again; run on a copy whose scrub has ended, it does only what is missing.
While the fills run, each check that production added `NOT VALID` is dropped, since a stored row can break one; the command adds them back before it ends.
While the keys are written, the HNSW indexes of `embeddings` and the text indexes (GIN) of the filled tables are dropped too, since each row would enter its vector or its whole text again; the command builds them again with `-vector-index-memory-gib`, `-tuple-index-memory-gib` and `-tuple-index-workers`.
The second run on a restore of the dump goes on from there with the declared indexes, and it refuses a restore in which one of these fills is missing or half done or such a check or index is still away. On the database of the scrub or a copy of its disk, it ends the fills itself.
The disk still holds old row versions, index pages and log from before the scrub, which a superuser can read after the second run too; a dump carries none of them.
A copy of the disk also takes every other database of the server, above all the ranking copy `dispatch_rank`, a file copy of the unscrubbed source.
While the server holds one, `-scrub-only` records its scrub and ends with an error that names it: drop it (`loadgen copy -drop-rank-copy`), run the same command again, and copy the disk after that.
Keep the database's disk and each copy of it as closed as the source's dump.
Each part ends by emptying PostgreSQL's statistics of every table and analyzing it, since they hold values that the scrub replaced; `-check-complete` requires that step.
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
A file from another writer may also give `count`, the number of its keys, and `created_at`, an object with each key's time of creation: it is refused where the count is another number, or where `created_at` lacks a key, holds another one, or gives a time after the reading.
A project that production made since the recovery point stops nothing, and a made-up seed needs no file.
`--accept-private-projects FILE`, one project key a line, and `--accept-private-reason TEXT` keep the listed projects in the copy, unscrubbed, though production has closed them or closes them later; every other project is refused as before.
Give each command on the copy the same list and text: *copy.json* records how many projects are listed, how many of them are not public, and the text, which may hold none of the keys.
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
Where `-fill-source` has written them before the multiply, it writes none again, and refuses `-stored-keys empty`.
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
Before the multiply, and before the scrub, which empties `search_items`, `cluster.sh prepare` runs `loadgen copy-fills -before-multiply`, which counts by kind the rows of the dump's own `search_items`, the eligible items and the items still in `search_items_queue`, and writes the counts into *prepare.json* as `search_items_before_multiply`.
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
At the end of the scrub, `loadgen copy` samples session titles and origin folders of 24 characters or more, masks them, and counts the rows of every column that still hold one.
That is before a dump or a replica of the copy, so a run with `-scrub-only` needs the list below too.
A column that holds one stops the copy, unless `--title-check-accept LIST` of `cluster.sh copy`, `prepare` or `tenfold`, or the campaign's `-title-check-accept`, names it as `table.column`, a column whose text people or agents wrote themselves.
A copy of the replay's seed needs the list too, since that seed holds real rows; only `dispatch-seed`'s data has an empty sample, and its check is recorded as skipped.
The log and *copy.json*'s `title_check` name columns and counts, never a value.

**Where each run goes.**
Runs execute as Jobs in `dispatch-scratch` under `dispatch-scratch-runner` (`cluster.sh --help`, including EndpointSlices) with no Google identity;
only the restore Job reads the dump bucket.
`cluster.sh run-job` submits each manifest as the account that runs it;
the Cloud SQL shape campaign (`cloudsql-shapes.md`) runs it from INFRA's issue pod as `legion-infra-worker`, which RoleBinding `dispatch-scratch` admits.
Production data goes to no shared build namespace or bucket; single-machine checks without it (`stack.sh`) run in the build namespace.
A campaign's `-prewarm-at`, and `--prewarm-at` of `shape`, count from the start of a restart step's load, its warm-up included.
`loadgen run` first makes its lists from the copy, 20 to 40 minutes at ten times: `cluster.sh` waits up to 3,600 s for them, then stops the run and fails the step with no load sent.
Both are refused unless they are at least 3 minutes past the warm-up and less than the warm-up and `-prewarm-duration` together: 35m fits a warm-up of 30m and a window of 30m, 20m does not.
The 3 minutes are for the load's set-up, which takes about a minute before the window opens, and for a window beside a neighbour load, which waits for the next full minute.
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
   Both also name the hours in which the agents write most and search most: a held run sends each as a step of its own after the judged hour (`mix-agents -h`; `cluster.sh -h`, `next`).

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
   With few counted days, `-highest-day` plans a route that is judged alone and had no request in the hour at its highest counted day in place of its mean day; the judge still requires the mean day's rate and names both.
   The replay and `replay-plan` refuse any other multiple, hour or schedule with it.
   `webhooks` takes a multiple and an hour of its own, since GitHub's deliveries do not follow the number of agents: `-hour peak -rate-multiple 10` sends ten times the hour with the most deliveries, shared among the events by the whole day's counts.
   All three take `-share S`, more than 0 and at most 1, to send that part of each planned rate, for a run that checks the setup; live and registered sessions, open sockets and the schedule's factors stay whole. Such a run decides nothing about the whole load, and a capture takes no share but 1.

   A step above that load needs a file of its own: run `mix-agents` again with the same inputs and `-target` times the step's factor, and give it to `shape`, or in a campaign's `-replay-args`, as `--headroom-mix 1.2=FILE`.
   The file holds no merges, so the step publishes the factor times `--merges-per-day`; the sessions that follow pull requests stay as in the measured hour.
   The steps after the measured hour have no schedule and send the hour's mean rate (`run -mean-rate`), and their reports say so.

2. Set `mix_file` to the mix JSON and export `LEGION_ISSUE` for the lock.
   Pin Job, Dispatch, listener and any `--nats-image` images by digest.
   `run-job` prints `tenfold`'s manifest, and refuses to without `LOADTEST_LOG_RUN` (`i<4 digits>-<number>`), the run that the servers' log lines name.
   Its Secret holds local inputs and stand-in sample fields that `loadgen sample-filter` keeps and the stand-in reads.
   The mix, the list of public projects and others of these files name projects, and the printed manifest holds them: write it under `umask 077`, and put it into no comment and no log.
   Submit it with `kubectl create -f`: `kubectl apply` also copies the object into an annotation, which a day's mix takes past 256 KiB.
   With `--accept-private-projects`, whose file names private projects, `run-job` prints no manifest and takes `--create`, which makes the Job itself.
   `tenfold` runs `up`, `restore`, `copy`, `replay-mix` and `down`, on Cloud SQL too ([shapes](cloudsql-shapes.md)), where `--recovery-point` and `--build-start`, or `--reuse-copy`, may replace the restore (each beside `--private-projects none` and `--public-projects`); `--seed` swaps in synthetic data.
   `--private-projects` takes `none` alone: the copy refuses a restored database with a project that is not public (*dump-counts.sql*), and `--public-projects` ([the copy](#ten-times-run)) stops a copy with one that was closed since.
   On a dump restored into the Postgres pod, a step that fails after the load keeps the copy and prints a line that starts `HOLD:`; `cluster.sh next` repeats that step, goes on or ends the run, and `--take-over` gives the held copy to a new Job.
   From a snapshot, `--hold-meaning-fill` holds the fill of `meaning_vectors` from the run's start, and each window's report says so; a copy that its own image migrated refuses it.
   A run with its Postgres in the namespace has an end at a fixed time with `cluster.sh end-run --job JOB --run ID --at TIME`, a Job of its own, whose ID is in JOB's log once `up` has begun; `--discard-copy` also deletes a finished copy that no snapshot holds.
   With `--database cloudsql --reuse-copy`, `--hold-before-window` holds the run in the same way on the finished copy in the instance; the hold ends an hour after the last command, every end takes the run down and leaves the copy, and `--take-over` and snapshots are refused.
   When the NATS image or volume differs from *state.json*, take-over's `bus` step checks quota with the old claims freed, stops the copy and unfinished window's clients, and replaces the hub and claims through `up`'s apply.
   A changed listener image or a run made with one listener also runs the step, applying both listeners before the hold; matching recorded settings skip it.
   Each window's *layout.json* and report name the hub image, disk and listeners that window used.
   `<up's flags>` here stand for up's flags and the stub embedder's:
   `--embed-sample FILE` or `--embed-no-record WHY --stub-embed-latency D [--embed-query-delays FILE]`, and `--stub-embed-documents-latency D`.
   `run-job` refuses listeners of another size than production's, which it reads in the two `--production-…-namespace`s.
   The plan reads no row of the copy: its `made_up` names each value that the run reads there instead.
   When the mix's day ends after the copy's recovery point, upload sizes, the share of forced creates, deploy weights and a production copy's write targets come from the last full UTC day before that point; *copy.json*'s `write_targets` keeps the window `asked` for, and *summary.json* and the report give the uploads' day and the reason.
   With a mix of `mix-agents`, set the rate and the session multiple to its `agents.multiple` and give its schedule; the mix sets the registered sessions, so leave `--registered-session-multiple` out.
   A phase before the window refuses that mix: `--phase-mix FILE` gives it a day's capture.
   `--share S` sends the share S, at most 1, of that mix's requests and webhooks in the window.
   GitHub's deliveries do not follow the number of agents, so `--webhook-hour HOUR|peak` and `--webhook-rate-multiple N` give them an hour and a multiple of their own: `peak` and 10 send ten times the day's busiest hour of deliveries.
   Without the two, the deliveries come at the mix's hour and at `--rate-multiple`.
   A run at ten times takes no day's capture as its mix; for one at another multiple, `loadgen replay-plan -source mix` plans the rate.
   `cluster.sh tenfold --help` gives the flags.
   `-schedule FILE -schedule-start-minute N` (`--schedule` in `cluster.sh`) runs minute k of the window at `factor[N + k]` times the hour's mean (`loadgen run -h`).
   With a day's capture, give the schedule's hour as `--mix-hour HH`: a check before the copy exists cannot tell the busiest hour, so it refuses `peak` beside a schedule.

   ```bash
   multiple=$(jq .agents.multiple "$mix_file")
   packages/envoy/loadtest/cluster/cluster.sh run-job \
     --name "$job_name" --namespace dispatch-scratch --image "$loadtest_image" \
     --active-deadline-seconds "$deadline_seconds" \
     --production-listener-namespace "$listener_ns" --production-dispatch-namespace "$dispatch_ns" -- \
     tenfold --namespace dispatch-scratch <up's flags> --github-fake "$fake" --webhook-rates "$rates" \
     --webhook-hour peak --webhook-rate-multiple 10 --file-store-no-record "$file_store_why" --legion-sample "$legion_sample" \
     --dump-bucket "$dump_bucket" --dump-prefix "$dump_prefix" --private-projects none --public-projects public-projects.json \
     --mix "$mix_file" --rate-multiple "$multiple" --session-multiple "$multiple" --mix-hour peak --schedule "$schedule_file" --duration 1h \
     --ci-backfill-commit "$backfill_commit" --ci-backfill-image "$backfill_image" \
     > "$job_manifest"
   ```

   - `replay-mix` drives the mix and writes Postgres pod CPU to *db-cpu.json* (`loadgen pod-cpu`).

   - Flags add merges (`--merges-per-day`, `--merge-views`, needing `--github-fake`), signed webhooks (`--webhook-rates`, refused unless of `-mix`'s day; `--webhook-hour` and `--webhook-rate-multiple` go with it), access probes, faults and rolls.

   - Repeat `--mix-change C` to apply several changes in order; each reaches `replay-plan` and the measured runner.
     A held `next -- window NAME` accepts the same repeated flags and replaces that window's inherited changes with them.
     A change `leave-out <METHOD> <route>` sends no request of that route: *REPORT.md* lists it with the routes that the run left out, and it has no `load.route` line.
     A change with `one-project` adds a line of its own that creates issues in one project, or moves that project's open issues on the board, beside the mix's own requests ([One project's creates and board moves](#one-projects-creates-and-board-moves)).

   - Before the load, the run asks the server which routes it serves (`GET /api/v2`, and `GET /api/v1` while it exists). It refuses to start when the planned load has a route that the server does not serve, and names each such route with its requests a day. A `leave-out` change takes a route out of the load.

   - Document reads couple owner/slug marginals over held pairs; *summary.json.mix.documents* reports feasible mass, deficit and offered/sent counts.
     The stand-ins for a day's owners and slugs that the copy lacks are chosen together, so that the chosen owners hold the chosen slugs.
     If the day names more owners than the copy holds, several of them share one stand-in.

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
     An output name ending in `.gz` compresses the file for the run's Secret.

   - `--mix-items FILE` (`loadgen run`, `replay-plan` and `mix-targets`: `-mix-items FILE`) draws each request's address from the items that production's requests of the mix's hour named, each by its number of requests.
     `loadgen mix-fetch -whole-hour` writes the file, for example *mix-items-2026-12-29T00.json*: it holds production's keys, slugs and ids, so keep it private.
     An item that the copy does not hold, or does not show, gives its requests to the held item of the same route whose answers are nearest in size.
     Each item is `[values, requests, bytes, plain]`: `bytes` is the median size of its answers as sent, and `plain` how many of its requests came from clients that take no gzip, which `mix-fetch` knows by their names: `curl`, `Python-urllib` and `https-probe`.
     A read of an item goes without gzip with the chance `plain` / `requests`, and one sent to another item with that item's. A file whose items have no `plain`, and a read drawn without an item, keep the share of the route's own `plain`. A browser's read always takes gzip.
     A read that names an issue in its query takes it from the items of `GET /api/v1/issues/{key}`.
     An edit goes to its own document at most as many times as in production's hour for each replica of the copy. The edits above that go to other documents, each the nearest in size and with the same limit.
     *summary.json*'s `mix.edits.items` gives both shares and the share on documents over 200,000 bytes, and `mix.edits.operations` the edits by their number of operations.
     A write that names its issue by key goes to that issue at most as many times as in production's hour for each replica of the copy. The writes above that go to other issues that take the write, as the mix draws them without the file and with the same limit. Reads have no limit.
     *summary.json*'s `mix.issue_writes` gives both shares and, where no other issue was free, the writes over the limit.
     Writes that use up their target, other writes that name it by an id, and the requests of the run's own sessions keep the mix's own draw.
     *summary.json*'s `mix.item_draws` gives, for each route, its items and requests, how many of each went to another item, and why a route fell back.
     The answers polls name sessions of the run, which the file does not hold: the file's `answered_polls` gives the share of the hour's polls with an answer over 200 bytes.
     That share of the polls goes round the sessions that people wrote to in the 72 hours that a poll reads, and the others go round the rest. *summary.json*'s `mix.item_polls` gives the share and both groups' sizes.
     A read of one issue's events asks for the page of the copy's events whose size is nearest to the item's median answer, and a read of the whole log goes on from the newest event that its session has read. *summary.json*'s `mix.event_reads` gives how each place was chosen and what the copy could not give.
     `run-job` gives the file a Secret of its own.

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
     A version 4 profile also holds `quotes`: the searches with words in double quotes or an `OR`, by scope, kinds, number of quoted parts, `OR`, words outside the quotes and their heaviest class, and the quoted parts by words, class of all their words together and class of the phrase.
     Those searches are not in `mix`; the two counts add up to `sample`.
     `quotes` has class limits of its own for the quoted parts; the words outside follow the profile's.
     Each quoted part of two or more words is a run of words of the copy's own items, in the same pair of classes as in production, counted on a sample of `search_items`; a pair of classes that the copy has no phrase for stays unsent and is named.
     The profile gives neither which parts stand together nor where an `OR` stands, so parts are drawn independently and an `OR` stands between all pieces; the report says so.
     Optional `repeats` (`within_minutes`, `share`) sends that share of the searches again with the text, scope, kinds and arm of a search of those minutes before.
     *summary.json* (`search.times`) and *REPORT.md* give the p50, p95 and p99 of the answered searches by kind (an issue key alone, one word, several words, quotes or `OR`) and arm (keywords only, by meaning).
     Preparation records elapsed time, retained pool payload and whether counts came from kept tables or a bounded vector count.
     Pool payload is not process peak memory, and synthetic all-issue scaling bounds are not forecasts for a production-shaped copy.

   - Uploads to an issue, document edits, comments and issue changes take their content from the copy's writes of the mix's day (a seed's: its write-target window).
     An upload sends a file, a new document or a document's neighbouring version; comments preserve copied references and safe session replies, and redirect session mentions to registered sessions of the run.
     These uploads, edits and comments send a fresh `Idempotency-Key` for each request, as the client does.
     Each edit carries at most 40 operations; larger transitions pass through valid document texts in the document's next scheduled edits, without adding requests.
     Issue changes set the fields a copied change set, then restore their initial values. No change closes an issue.
     Plans and *summary.json.mix.write_content* count each route's sampled rows and exclusions, explain safety omissions in `not_replayed`, and name missing-content fallbacks in `fallback`.

   - Production `tenfold` needs `--github-fake`; with it, `tenfold` and the pre-window phase need `--webhook-rates` ([30 November's](webhook-rates-2026-11-30.json)) or `--webhook-no-record WHY`; `loadgen webhook-rates -split` needs `-split-why`.

   - Under `--layout split`, `--background-multiple M` (≤ copy multiple) adds the pre-window phase: steps 0 to 3 and 5 to 7, with no step 4, open-documents drive or receipt probe; any failed step stops the run naming its error.

   - Steps count covered background work at both window edges (`loadgen background`), giving reasons for excluded, inactive or unmeasured loops.

   - With `--github-fake`, `loadgen pr-subscribers` holds the day's peak PR subscriptions × multiple through teardown.

   - Stand-ins (`loadgen`) cover chat, model gateway, embedding, broker, merge window, file store, Legion and identity on a 04:00Z–04:00Z sample of the mix's day, or (all but Legion) `--<name>-no-record` plus a stated fallback.

   - `up --mix` and `replay-mix` refuse wrong-day samples up front; *stand-ins.json* records timings and counts.

   - With fewer sessions registered than planned (a mix of `mix-agents`, or `--registered-session-multiple G` below `--session-multiple S`), each replay starts `loadgen roster-front` behind the `session-list` Service.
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

   - A later shared-burst window can add `--pod-clocks on` (`off` by default, also accepted by a held window).
     The holder brackets each Dispatch container's `date` with two direct Postgres clock reads, verifies its identity after exec, watches replacements, and samples again after the existing 60 seconds plus two scrape intervals of drain.
     *pod-clocks.json* keeps all raw attempts, namespace/name, UID, container ID, restart count and start time.
     Its separate shared-burst report adds the largest measured inter-pod understatement, including the full bracket errors, to raw `live.bus` p99 and the completely stamped attribution pass's last-event time.
     Both adjusted values must be at most one second; missing census, watch, identity, clock or complete pass evidence is unmeasured.
     The report retains whether bracket uncertainty changes that verdict for the burst architect to review; the run's R3 judgments remain unchanged.

   - `replay-mix --help` lists flags/files.
     Logs list window-start Deployments, pods, endpoints and rolls.

   - **The CI lane** (`cluster/cilane.sh`): results routes read the copy's CI record (none copied) when `ci_lane_serving` is true, else the fake.
     `--ci-lane serve` (`--github-fake`, Postgres pod) or a serving restore switches it (`replay-mix --help`) when `/healthz` names the measured commit.
     A main lacking the spacing hook needs `--ci-backfill-*`: one parent (the `main` parent of the head's last merge) plus the head's hook files, checked by `run-job` (`git`) for the head's loadtest image.
     A failed switch, wrong window mode, or serving with no `ci_check_runs` row stops before load.

3. After the Job ends, read its run ID and time bounds, and run the judge with access to the Job's log: it reassembles and verifies the inputs from the log, reads the database's CPU (*db-cpu.json*, or Cloud Monitoring by `-instance` for a Cloud SQL database) and writes *REPORT.md* and *report.json*; `-floors tenfold` gates the load lines.
   `meta.json.harness_commit` identifies loadgen (`-harness-commit`, from the runner image or its build info); `-build-commit` identifies Dispatch.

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
delivery reconcile moves them in one pass of 120 events on one issue, which the server commits in portions of 100.
This needs `--github-fake` and `--merges-per-day`; `loadgen attribution-passes` writes *attribution-passes.json*.
Each run is one in-cluster `run-job` manifest in `dispatch-scratch`, judged as in step 3.
The bash array `up_flags` holds step 2's `<up's flags>` without the dump's and `--dispatch-image`, with `--pg-cpu 8 --pg-memory 32Gi --pg-compute-class none`, the file store's flag, `--legion-sample`, `--github-fake sample|0`, its image, and `--webhook-rates` or `--webhook-no-record`.
The seed's Postgres is smaller: Autopilot refuses over 30 CPU or 110Gi without a ComputeClass.
Give each image by digest: the build under test as `--dispatch-image`, an older build as `--seed-image`, and a roll's second build as `--to-image`, beside its commit as `--to-commit`.

Each run is this command with its own image, window and flags (`run_flags`):

```bash
packages/envoy/loadtest/cluster/cluster.sh run-job \
  --name "$job_name" --namespace dispatch-scratch --image "$loadtest_image" \
  --active-deadline-seconds "$deadline_seconds" \
  --production-listener-namespace "$listener_ns" --production-dispatch-namespace "$dispatch_ns" -- \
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
   - 1,800 s for reading the rows that migrate looks up into memory, 4,800 s for the migrate Job, 2,400 s for finishing the seed on the copy, and 2,760 s for each rollout of a Deployment
   - 1,900 s for counting the copy's vectors before the load, and 1,900 s after it
   - 3,600 s for preparing the replay's credentials, and 3,600 s for giving the file store's stand-in its files
   - 3,600 s for the lists that the load makes from the copy before it begins
   - twice the sum of the warm-up, `--duration` and 9,980 s, which covers the load's start and end and the matches: the wait for the load begins again once the failover has ended; three times that sum with `--webhook-rates`
   - 9,960 s for the failover itself
   - 7,200 s for reading the background work before and after the load, and 7,200 s for the replay's judge
   - 3,600 s for writing the files
   - the time that `down` takes, and 9,960 s for the clone's delete without `--keep-earlier`
   - with `--github-fake`, 7,200 s for listing the copy's pull request heads
   - with `--drop-neighbours`, 3,600 s for its pod and the list of the databases, and 1,200 s for each neighbour database
   - with `--background-multiple`, 28,800 s for its counts and its list of documents, 4,500 s for starting and stopping its open documents, 180 s for stopping the web servers, 3,600 s for the lists of the phase's load, and `--phase-duration` and 2,720 s, twice with `--webhook-rates`; they replace 3,600 s of the background work's reading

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
In *merges.json*, `attempts` include failed fake notifications; `merges` count successful notifications, `envelopes` planned messages, `written` complete transport frames with retries, and `acked` stream acknowledgements.
Webhook `attempts` include failed dials; `deliveries`/event `sent` count complete writes, `acked` 2xx. Older records lacking `attempts` do not prove writes. `minutes` counts each delivery in the minute it was planned for, dropped ones among the planned (`loadgen webhooks -h`).
With `-accepted FILE` the sender lists each 2xx answer, and `loadgen intake-check` fails if an id there is absent from a list of the handled ids. A delivery posted twice (`-twice-share`) is owed once either post got a 2xx.

`cluster/intake.sh` runs the webhook intake alone (receiver, Pub/Sub, listener) beside other runs in a namespace, with restarts, stops and events that fail, and judges it with `loadgen intake-judge`.
`cluster/intake.sh --help` gives each command, each input and what a pass means.

## The limits the judge holds

`loadgen judge` writes one line a measure in *REPORT.md* and *report.json*: its state (pass, fail or unmeasured; *REPORT.md* adds `(reported)` for a measure not deciding the verdict, *report.json*'s `gated` false), value, limit, reason and, for a percentile or share, the counts behind it.
A measure the run cannot read is *unmeasured*, never a pass.
*REPORT.md*'s `PostgreSQL:` line and *report.json*'s `run` give the versions (`postgres_version`, `dump_server_version`, `copy_server_version`), from *meta.json* and its `copy.postgres`.
`run.lists_s` (*meta.json*'s `lists_s`) is how many seconds `loadgen run` took to make its lists before its load began; it gates nothing.
Each `replay-mix`/`tenfold --report-note TEXT` (repeatable, deciding nothing) and applied `-mix-change` with its numbers is a line under *REPORT.md*'s header, in order, as in *report.json*'s `notes` or `run.mix_changes`.

| Measures | Limit |
| --- | --- |
| `family.<family>.<kind>.p95`, `.p99` | Per family and kind (reads or writes) the plan sent: at most 1 s and 2.5 s for search, 0.3 s and 1 s for reads, 0.5 s and 2 s for writes, gated; unmeasured with no request in the window. |
| `family.<family>.<kind>.5xx_rate` | At most 1 failure in 1,000 per family and kind, gated: the server's 5xx plus, per route, the replay's unanswered sends and answered 5xx beyond them (both in the reason); with no replay entry, the server's 5xx alone. A `POST /api/v2/rum/forward` answered 503 `RUM_DISABLED`, as a server without RUM settings answers, is no failure here or in the two rows below; `replay.<entry>.rum_disabled` reports how many. |
| `route.<method> <pattern>.p95`, `.p99`, `.5xx_rate` | Its family and kind's limits and at most 1 answer in 1,000 a 5xx, alone, for each route but `GET /api/v1/projects/{key}/artifacts` the plan sends over 1,000 times a day, and for each route that a `--mix-change` adds to or moves to, whatever its count; a redraw does not count. The day is the named one, or the mean day of a schema 2 mix file. Gated. |
| `errors.all.5xx_rate` | At most 1 failure in 2,000 over every request the server timed, counted as in the family lines, gated. |
| `live.<path>.p50`, `.p95`, `.p99`, `.before_start`; `live.client.p50`, `.p95`, `.p99` | Reported: the server's commit-to-delivery (p99 at most 1 s) on each path (`events.DeliveryPaths`: `socket`, a fresh live-socket frame; `bus`, a publish Envoy's bus acks), and deliveries with no commit stamp in 60 s. Where the scrapes hold no such series, as from a build without the harness's own, the run times each path itself, from the event's `created_at`: `socket` to the arrival at the driver's live sockets, `bus` to the event row's `published_at`, an event still unpublished at the run's end counting as over the limit. The client's, `created_at` to arrival on each replay socket, reconnects included, adds commit, network and clock skew; its p99, at most 1 s, is gated. |
| `results.p95`, `.p99`, `.5xx_rate` | At most 0.3 s, 1 s and 1 answer in 1,000 a 5xx over the results family (`GET /api/v1/issues/{key}/results` and `/api/v2/issues/{key}/checks` together), reported, as is each route's p95 and p99; unmeasured under 1,000 requests. |
| `results.github_requests_per_read` | At most 0 GitHub calls a results read (Dispatch's GitHub call counter, caller kind `results`), reported if the run names the fake. |
| `github.<installation>.<core\|graphql>.calls_per_hour`, `.busiest_hour`, `.f349`; `github.app.calls_per_hour` | At most 50% of the installation's hourly limit; the busiest hour at most 80%; at most 40% (f349); the App's own calls an hour, with no limit. Reported. |
| `github.fake.unhandled` | At most 0 requests the counted fake process answered 501 since it started, reported; unmeasured without both snapshots of the same process. |
| `copy.snapshot_to_build_hours`, `run.ready_to_start_hours` | The hours from the dump's snapshot to the start of the copy's build, with the reason of a dump taken with `-accept-dump`, and from the copy's ready time to the run's start; no limit, reported; each unmeasured, naming the time that is missing. A seed's copy has no dump, so its first line is unmeasured. |
| `run.warmup_minutes` | At least 30 min of the same load before the window, gated under `-floors tenfold`. |
| `copy.migrate_job.<deployment>.duration`, `.task_run_starts_fill` | The copy's migrate and rank Jobs (*migrate-jobs.json*): start to end, and the pass's time and rows from the log; reported. |
| `copy.events.check_state_changed` | `check.state_changed`'s count and share of all events in *copy.json*'s census at the dump and the copy's multiple; reported. |
| `production.at_snapshot` | Under *REPORT.md*'s run line: issues, events and live sessions (an event in the 24 h before) at the snapshot beside the copy's, and each multiple; reported. |
| `production.peak` | Beside it, given `--production-peak FILE` (`loadgen production-peak -h`): production's busiest hour of the day before the snapshot and the listener's peak sessions beside the run's; reported. |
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
| `load.addresses_not_served` | The number of requests in the window that the server answered with a 404 for an unknown route, with a 410 for a route that ended, or with `QUERY_KEY_UNKNOWN`: at most 0. A 404 for an item that is missing does not count. The reason names each address (the route and the names of its query fields) with its count, and *REPORT.md* has a table of them. Gated with `-floors tenfold` and without it; no verdict for a run whose record does not count them. |
| `load.addresses_not_served_in_warmup` | Only where the warm-up had such requests: their number and addresses, as a warning. *loadgen*'s log names each address when the server first refuses it. Reported. |
| `load.addresses_without_a_route` | The requests of the window that the Dispatch pods' logs name `unmatched`, from any client, such as one to an address that the server no longer has: at most 0. The reason counts those of the load program. Gated with `-floors tenfold` and without it; unmeasured and not gated without the logs. |
| `load.no_address_on_purpose` | The requests of the window that no route matched and whose user agent is `loadtest-no-address`, which a program beside the load sends in place of production's requests without a route, and which the line above leaves out. Reported. |
| `load.sending_sessions` | The different sessions that sent a request in the window, by the `caller` of the Dispatch pods' request lines; the reason gives the number in the middle whole clock minute, the lowest and the highest. At least 90% of production's sessions in the replayed hour times the load's multiple of sessions. Production's numbers come from `loadgen judge -session-spread FILE`. With the file, gated with `-floors tenfold` and without it; without the file, reported. |
| `load.busiest_session_share` | The busiest session's share of all requests in the window: at most twice production's share in the replayed hour divided by the load's multiple of sessions. Gated as the line above. |
| `load.requests_without_session_share` | The share of the requests in the window that came from no session: from a user, a token, a shared token, a service or an anonymous caller. Its reason gives production's share. Reported. |
| each gated line: `set aside` | The state in place of a pass where *summary.json* holds `set_aside`, because the load program did not keep its schedule. A failed line keeps its state. *REPORT.md* begins with the program's reason, `loadgen judge` exits 2, and the run is neither a pass nor a failure. |
| `load.open_sockets.GET <route>`, `load.socket_opens.GET <route>` | The mean number of sockets open in the window on `/ws/live` and on `/ws/doc/{room}` is within 5% of the number that the mix file says must be open, gated under `-floors tenfold`. The opens of either route against their planned count, where the plan holds one, are reported. |
| `load.live_sessions` | At least 22,890 mix sessions: the listener's `envoy_active_sessions` less `pr-subscribers` sessions. Gated under `-floors tenfold`; unmeasured without either count. |
| `load.sent_over_offered`, `.live_sessions_over_scheduled` | At least 0.95 of the schedule sent and of the scheduled live sessions held, gated under `-floors tenfold`. |
| `load.webhooks_window_missed`, `.webhooks_sent_over_planned` | Only for a run with the webhook sender. It planned deliveries over the whole window, and sent at least 0.95 of those planned in the minutes wholly in it; one dropped at its cap is not sent. The sender's multiple and hour are its own and need not be the requests': the second line's reason names them. Unmeasured for a record without these times. Gated under `-floors tenfold`. |
| `load.webhooks_planned_rate` | Only for a run with the webhook sender. The rate that it planned for GitHub's deliveries is at least ten times that of the peak hour of its own rates file, the hour with the most deliveries, times the run's share (`-share`); any `-hour` and `-rate-multiple` that reach it pass. Events that the sender leaves out (`loadgen webhooks -h`) count on neither side. Unmeasured, and so no pass, for a record without the peak hour or the planned rate, as an older program writes it. Gated under `-floors tenfold`. |
| `load.registered_sessions`, `load.registered_sessions_off_schedule`, `load.live_sessions_off_schedule` | Only for a run that registers fewer sessions than it schedules (a mix of `mix-agents`, or `--registered-session-multiple`), in place of `load.live_sessions_over_scheduled`. The listener holds at least 2,289 of them, and at most 5% more or fewer. `load.live_sessions` is then the fewest sessions that Dispatch's own `GET /api/v1/agents` listed in the window, read once a minute, less those of `pr-subscribers`, which are no session of the mix; neither the fewest nor the most listed is over 5% from 22,890. Gated under `-floors tenfold`; `load.live_sessions` is unmeasured without the record of `pr-subscribers`. |
| `load.session_senders_planned_but_silent`, `load.session_requests_under_another_id` | At most zero planned session ids that sent nothing and zero requests sent under a different id. The record separates registered and added sessions and reports their planned-over-listed counts. |
| `load.unregistered_session_writes` | At most zero writes from added or unknown session senders, or to unregistered session addressees. Item authors retain their identities. |
| `load.added_session_read_plan_share`, `load.daemon_writes` | The added ids' share of distinct ids planned for session-naming reads, and daemon writes, reported without gates. A daemon id is its credential, not a listener session. Modelled read clients are recorded separately from ids named in requests. |
| `db.cpu.p95_1m`, `.max_1m` | The database's CPU over its limit in 1-minute means, p95 at most 0.65 and highest at most 0.85, from *db-cpu.json* (`replay-mix`'s `loadgen pod-cpu`) or *cloudsql-cpu.json* (Cloud Monitoring, for a database outside the pod), gated; unmeasured with no CPU file, no sample, or a minute of the window with no sample, except that a sampled minute over the highest-minute limit still fails that line. |
| `db.disk.<device>.writes_per_s`, `.bytes_per_s`, `.writes_per_s_peak_5s`, `.bytes_per_s_peak_5s` | Writes and bytes a second on each whole disk of the Postgres pod's node over the window, and their highest between two samples (*db-cpu.json*'s `disk`); reported, as every process on the node writes there. A left-out disk, or a reason alone, is one unmeasured line. |
| `db.connections.max` | The run's peak of connections to database `dispatch` (*summary.json* `resources.pg_conns_total.max`), at most Dispatch's share of production's max_connections, 1,453: 2,000 less the other databases' 544 and PostgreSQL's 3. The reason names the copy's own (*copy-meta.json*) and any use beyond it. Reported; unmeasured without the peak. |
| `runner.memory.peak` | The runner's highest working set over the run (*cgroup.jsonl*), beside its memory.max. Reported; unmeasured without a sample. |
| `nats.memory.<server>.peak` | Each NATS server's highest working set over the window (*cgroup.jsonl*). Its reason gives the first, the last and the growth an hour. Reported; `nats.memory.peak`, unmeasured, without a sample. |
| `text_tree_fill.rows_left_at_start` | The display tree fill's rows left at the window's start (0 once done), its start, end or progress and rate, from pod logs, and the wait: `seed-finish -skip-tree-fill`, then `--tree-fill-wait`. Reported. |
| `text_trees.rows_at_window_start`, `_end` | Rows of the fill's version in *background-start.json*, *-end.json*. Reported. |
| `db.wal.fsync_mean_ms.p95`, `.max` | The mean WAL fsync time of each window minute holding a fsync, from *pg-statements.json*'s `wal_fsync` (`pg_stat_io` object `wal`, `track_wal_io_timing` on). Reported; unmeasured without such a minute. |
| `db.slow_commits`, `db.slow_writes.<insert\|update\|delete\|select\|other>` | Statements of 1 s or more ending in the window (*postgres.log*'s `log_min_duration_statement` lines): COMMITs, and the rest by first word, with the highest and the minutes. Reported; unmeasured without a UTC-stamped *postgres.log* (*postgres-window.json* says why). |
| `copy.db.slow_*`, `seed.db.slow_*` | The same over the copy's and the seed's spans, from `postgres-<stage>.log` followed start to end (`postgres-<stage>.json`); reported, unmeasured with its reason. |
| `db.stall_minutes` | Window minutes with the database's CPU under 20% of the Postgres pod's cores (*db-cpu.json*), a mean WAL fsync above 50 ms and a COMMIT of 1 s or more, listed with the node, storage class and claim. Reported; unmeasured without one of the three readings. |
| `db.statement.<queryid>.time_share`; `route.GET /api/v1/issues.db_ms_share` | Top 10 statements' shares of all statements' window time (*pg-statements.json*'s edge readings) with query starts, partial on a dealloc rise; the list's `db_ms` share. Reported. |
| `search.costs`, `search.<kind>.cores` | For each kind of search statement, the processor time of one, its rate and the two multiplied, beside the p95 of the requests that ran it. Processor time is execution time less I/O time and lock waits (*pg-statements.json*), and leaves out parallel workers. `search.costs` fails with the reason when a statement searches and is of no known kind, when `track_io_timing` is off, or when the processor time would be negative. Reported. |
| `deploy.write.p95`, `.p99` | At most 0.5 s and 2 s over `POST /api/v1/deploys` and `/api/v2/deploys` together, reported; unmeasured under 100 writes. |
| `deploy.open_checks.ratio` | The copy's open issues with a live production or graph result over the source's, at least the copy's multiple, gated. |
| `deploy.lock_wait.max` | At most 2 s: the larger of consecutive sampled waits and `pg_locks.waitstart` age. Reported; unmeasured if over 5% of reads failed, the interval is unknown, or adding one interval could cross the limit. |
| `hub.dirty_age.p99`, `hub.recompute.p95`, `.p99` | At most 3 s, 0.3 s and 1 s, from the live hub's dirty-age and recompute series, reported; each unmeasured under 100 samples, or where the measured build exports no such series. The recompute series omits a view's expiry, sent with no recompute. |
| `hub.merges.unacked` | At most 0 refused, failed or unacknowledged envelopes, including merges the fake refused; a pending envelope gets one minute after the last merge. Reported; unmeasured if the driver made no envelope. |
| `hub.views`, `.github_requests_per_changed_head` | Opened delivery views and those a snapshot answered; fake window requests per successful merge notification. Reported; ratio unmeasured without same-process snapshots or a notified merge. |
| `pods.restarts` | At most 0 container restarts over the window, gated. A restart seen fails; else a missing or unread listing is unmeasured, as is a pod gone before the end listing unless *pods-window-deleted.json* holds its DELETED event, same UID, in the window. |
| `pods.disturbed` | At most 0 pods of the run that the cluster evicted, preempted or ended in the window, or whose name another pod has at its end, as an evicted `postgres-0` has, gated; the reason names each with its time and why. Unmeasured and not gated where the step holds no *disturbed-pods.json* or the events were not read. |
| `nats.store.<pod>.peak` | Each hub pod's peak claim use in GiB, at most the store watch's 80% stop line, reported if the run declares `hub_store`. |
| `delivery.attribution_pass` (`.largest_lane`, `.send_p50`, `.commit_to_last_ack`) | On a seed: staged window passes against 110 events; largest lane against 100. Send p50 is the median of `envoy_dispatch_outbox_publish_round_trip_seconds`; a build without that series leaves it unmeasured. Max commit-to-ack needs stamped batch evidence for every pass event, with each batch maximum in that pass; else unmeasured. Reported. |
| `bus.stream` | The stream's `allow_batched` (`--bus-allow-batched` or as made), `allow_atomic`, `dispatch.stream-generation`; each pod's lane window (`--outbox-lane-window`). Reported. |
| `outbox.healthz`, `.windows.<outcome>`, `.oldest_unsent.run_max`, `.over_60s`, `.dump` | Each pod's `/healthz` before load (`--outbox-lane-window` stops on a wrong answer); lane runs per outcome at both window edges; the oldest-unsent maximum and longest gap, naming any ≥ 60 s; SIGQUIT to each pod, standbys first, once the oldest unsent is ≥ 60 s with sends unchanged for 60 s (`goroutines-<pod>.log`). Reported. |
| `ci_lane.mode` | The CI lane's mode at the window, whether and why the run switched it, and its backfill's start, end, heads written (its value), spacing, fake core limit, build, head and pod. Reported; a mode the setup did not choose fails, gated; unmeasured without *ci-lane.json*. |
| `effects.lost`, `effects.doubled`, `effects.number_gaps`, `effects.cross_project_cycles`, `effects.out_of_order`, `effects.missed_frames` | Each acknowledged write stored once, dense issue numbers, no cross-project cycle, and complete ordered subscriber frames: at most 0, gated (`loadgen effects -h`). An event that a later transaction wrote with an earlier write's marker, as an edit does for the approval request open on its document, is owed to the sockets open when it was written. A standing socket that the server ends, as it ends each at its greatest age, opens again as the web app does, with `since` its last event: an event that the server sends again then is delivered, and one that it does not send is missed. Missing evidence is unmeasured; the cycle line is reported when no link was created. |
| `probe.<family>.leaks` | At most 0 forbidden items, counts, ranks or events per family, gated. No read, failed control or unread count/rank is unmeasured; sockets also need both probe writes answered 2xx. |
| `standin.<key>.served` | Each stand-in the run started passes when alive as the window opens and once the replay has ended, by what it counted between the two (a call that its caller left in the warm-up is not counted; one that began in the warm-up and was left in the window is; where the count as the window opened is missing, the line is unmeasured, says so and gives the counts since before the warm-up), with at least one answer, no refusal or abandoned call (for `session_list` the line counts the callers that left while the real listener worked), and at least 0.95 of its publishes taken by the bus; otherwise, or with a sample not of the mix's day, it is unmeasured. Gated, but for `chat` and `model_gateway` when no call reached them. |
| `route.<method> <pattern>.p95`, `.p99` and their families' where the file store or the secrets broker is a stand-in | Each says how the stand-in was timed. A failure is reported and not gated where the stand-in's fallback answer alone is at the limit or over it for more of the line's requests than the limit lets pass. |
| `part.<name>` | A part the run ran whose file has no line of its own, unmeasured where that file is missing or unread, gated. |
| `background.<loop>.base`, `.start_deviation`, `.start_share` | With the pre-window phase and a base (`--background-base`, or at M 1 its own start), per gated loop: base ≥ 20, and start ÷ (M × base) within 0.1 of 1 (compaction sweep: ≥ 0.9, its lines reported). Gated; missing count or mismatched T/CI lane leaves lines unmeasured, zero base the start; loops stopped by CI lane mode have no line. |
| `background.pod.<pod>.stop_after_last_write`, `.stop_after_cutoff_write` | Each captured old UID stops within 120 s of its own receipt-confirmed send, under both Actual and frozen pre-scale Cutoff clocks. Unknown origins or uncertainty crossing the bound are unmeasured. Reported. |
| `background.pods.latest_stop_apart`, `.latest_stop_apart_cutoff` | Each run's latest captured-old-pod stop minus its latest qualifying send to any captured old pod: delays differ by at most 60 s under both clocks. Full send and disappearance intervals apply. Reported. |
| `background.rooms.held_at_stop` | Every room the open-documents drive held is connected when step 4 stops api and rooms pods, reported, from *phase-rooms.json*, which `phase` then requires. |

Deploy lines appear when the mix holds a deploy write; hub lines, for a run with *merges.json*.
The phase report separates replay offers from transport-confirmed sends and lists incomplete entries; neither proves committed writes.
The harness's *phase.json* keeps M, T, N, step 0's floor and why, the stub embedder's record and an empty `pods`, so the judge emits no stop or room line and `part.phase` reads it alone. One with cutoff, old UIDs, stop bounds and probes is judged as above; *phase/{summary,merges,webhooks}.json*, *phase-rooms.json* and *phase-legion.json* keep full receipt ledgers. The Legion publisher's unknown-receiver tail ends only after its transport closes.
Such a record's stop and room lines need no base; its stops, probes and room bounds use the coordinator's `/proc/uptime`, not cross-host wall time. HTTP receipts need the server's `X-Dispatch-Process` header; broker acks and listener answers prove no old-pod receipt, and an unresolved send stays unmeasured unless a later confirmed send to the same UID dominates it.
`summary.json` names `probe`, `github_fake`, `merges` and `effects` from run flags; `-step-parts` declares `pod_restarts`, `pg_statements`, `hub_store`, `pr_subscribers`, `layout`, `rollout`, `background`, `phase`, `webhooks`, `stand_ins`, `attribution`, `bus_stream`, `ci_lane` and `outbox`.
An entry the replay sent under 0.95 of its offer (`summary.json`'s `unmeasured_entries`) leaves each line over its route unmeasured, `errors.all.5xx_rate` included.
`requests.sent` and mix entry/minute sends count each completed transport write once; `requests.last_sent` is the latest. Lost replies count; failed dials and auth setup do not.
Other judge lines are reported: the count, p50 and 5xx count of each family and kind and each route over 1,000 requests a day, `GET /api/v1/projects/{key}/artifacts`'s p95, p99 and largest answer, each pool's acquire p99, the outbox's oldest unsent age, the database's lock waits and disk operations, the replay's counts per mix entry, and each family's p95 beside its request lines' p95.
Histogram deltas retain boundary observations, with outside-count and collection-time bounds; only the guaranteed in-window population qualifies a sample floor. Request-line diagnostics use `[window_start, window_end)`.
A missing or unread file of a declared part makes its lines unmeasured.
An edit, or an upload of a document's next version, may have landed where its reply was lost, was a 5xx or says that its `Idempotency-Key` is in flight or committed: the replay makes that document's next one from its newest version (*summary.json*'s `mix.edits.unanswered` counts them).
The effects lines count no such write as acknowledged.
The replay sends an edit drawn for a document that no edit can be made for to another of its documents, and *summary.json*'s `mix.edits` counts those (`moved`) and why no edit could be made (`no_edit_by`).
A refused claim or release of the mix is drawn for an issue that a person holds.
Where the copy holds none, the run claims up to 8 open issues as a person before its plan is made, and no other write of a claim is drawn for them (*summary.json*'s `mix.person_claims`).
Routes quiet in the selected hour keep their lines, unmeasured and not gated, without added traffic.
Without `-floors tenfold` the load lines are reported and not gated.
`loadgen judge -h` gives its exit codes.
`loadgen judge` writes no `open_docs.*` line; `loadgen open-docs-judge -h` gives that judge's clauses and limits.
*REPORT.md*'s Disturbed pods section lists each run pod the cluster preempted, evicted or failed, and where in the step, and its Database readings each `--db-reading` statement's result at its window edges (*db-readings.json*, `db_readings`), which gates nothing (`cluster.sh --help`).
Its Database functions section gives the calls and time of each database function in the window, which `track_functions=pl` counts on the copy's Postgres and production does not.

### Missing request lines

A server writes one line for each request it serves, as text or as JSON, and every reader here takes both.
A line can be lost: a server drops lines while the queue to its log is full, and a follow of its log can miss a rotation.
The servers' own histogram counts a request whose line was lost, so only a verdict that also reads the lines depends on them: the p95 and p99 of the search routes, which count each answer marked degraded above every limit, `void.search.cold_graph`, and the requests without a route (`load.addresses_without_a_route`), which are counted in the lines alone.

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

### Answer sizes

*REPORT.md* begins with the routes that the run does not answer with production's size: each route with more than 1% of the run's requests whose median or p90 is under half or over twice production's.
It gives both numbers, the route's share of the requests, and its reason from `loadgen judge -explained`, or "no reason given".
It then names the limits that the route and its family met, and it counts the compared routes that are inside these bounds, with their share of the requests.
A route outside the bounds does not fail the run.

Sizes are bytes as sent, after gzip, and the table in the Answer sizes section gives the size before gzip beside them.
Production's sizes are of the replayed hour: from the items file that `loadgen judge-input -mix-items` names, or else from the `calls` of the mix file, which hold a p95 and no p90.
A route that neither file gives takes the mix file's day sample, and the section says so.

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
[LISTS.md](LISTS.md) describes the front of the listener (`loadgen roster-front`), the steps of `run-step.sh` and the server's time per route, and how `job/v1-evidence-build.sh` compares the answers of two builds.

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
| [Pull request subscriptions](pr-subscriptions-2026-11-30.json) | Peak PR subscriptions per session on the file's day. |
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