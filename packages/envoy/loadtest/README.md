# Dispatch load test

This harness drives Dispatch and Envoy API traffic, notifications, dashboard streams and document editing on an isolated stack.
It replays captured writes or a saved production day against prepared data.
The judge writes named limits and results to *REPORT.md* and *report.json*.

Choose the workflow that answers your question:

| Workflow | Use it to |
| --- | --- |
| [Local stack](#local-stack) | Compare builds or isolate a failure mechanism on one Linux machine. |
| [Polls run](#polls-run) | Hold Dispatch's question map and answers poll to their latency limits at a base and a head commit. |
| [Open documents](#open-documents) | Hold a multiple of production's peak of open documents open and judge Dispatch's memory under it. |
| [Replay](#replay) | Rerun captured project writes against a restored seed, with optional simulated reads. |
| [Cluster copy](#cluster-copy) | Run a load series, soak, or replay on a Kubernetes copy with separate resource limits. |
| [VM deployment](#vm-deployment) | Run the spec-loop workload against dedicated virtual machines and their database. |
| [Ten-times run](#ten-times-run) | Replay a saved production request mix at ten times its rate on a multiplied copy of production and judge it against the run's limits. |
| [Results check](#the-github-fake-and-the-results-check) | Judge the results reads and their GitHub calls against the GitHub fake, on one machine or at ten times. |

For past results, see the dated readings in Dispatch: the [historical load-test readings](dispatch://INFRA-514/artifact/loadtest-historical-readings-2026-10-md), the [CPU-quota and busy-box readings](dispatch://INFRA-592/artifact/loadtest-readings-cpu-quota-and-busy-box-md), and the [readings of closed issues](dispatch://INFRA-7294/artifact/loadtest-readings-of-closed-issues-md).
For flags, defaults, environment variables, output files and their fields, see [Command help](#command-help): every command documents itself.

## Requirements

- Use Linux and a quiet machine for local runs. The samplers read Linux process and cgroup data.

- Install the Go toolchain, `jq`, `curl`, `flock` and GNU `find` 4.9 or later. `stack.sh setup` builds the binaries and `nats-server`.

- Install a native PostgreSQL 18 whose bin directory holds `postgres`, `initdb`, `pg_config`, `psql`, `pg_dump` and `pg_restore`, with the extensions `vector`, `btree_gin` and `pg_textsearch` 1.5.1. The default is `/usr/lib/postgresql/18/bin`, as in the worker and browser images; `LOADTEST_PG_BINDIR` selects another. The stack installs none of these files and needs no Docker, Python or `uv`.

- Install `taskset` if you pin the server or generator to a CPU list. The runtime must enforce the affinity mask. `git` is optional for testing the current checkout, but required to build from another commit.

- Allow disk space under `LOADTEST_ROOT` for binaries, Postgres data and templates, and the reports, logs and profiles for every step you keep.
  The root defaults to a directory named `dispatch-loadtest` under `TMPDIR` (or the system temporary directory).
  Start PostgreSQL 18 on a fresh root: the stack refuses a root whose data another major wrote (`stack.sh --help`).

- Use one run at a time per `LOADTEST_ROOT`, the same root for every command of one local comparison, and stop the local stack when you are finished.

Run the examples from the repository root. Set the variables in the remote examples to values for the **isolated test deployment**, not production. Pass credentials through the file-based inputs command help gives, never on the command line.
Pass absolute paths to commands run through the stack wrapper: it starts the generator in `LOADTEST_ROOT`, not in your current directory.

## Local stack

The local stack runs Postgres, a database latency proxy, NATS JetStream, the Envoy listener, and Dispatch on loopback.
Run one named step, inspect its results, then stop the stack:

```bash
packages/envoy/loadtest/run-step.sh smoke --events 1 --sessions 100 --requests 15
packages/envoy/loadtest/stack.sh status
packages/envoy/loadtest/stack.sh stop
```

The step script builds the binaries, starts the stack, and seeds it if needed.
Each step restores the database template, starts NATS with a fresh store, and restarts the listener and Dispatch before sending load.
The stack runs a build's `envoy-dispatch migrate` first, then waits for `/readyz`; an older build migrates at boot (`stack.sh --help`).
For the standard grid, run the series instead: it builds once, resets between steps and writes one report across them.

```bash
packages/envoy/loadtest/run-series.sh
packages/envoy/loadtest/stack.sh stop
```

For a before-and-after comparison, keep the generator, seed, input mix, and resource limits fixed.
Build and seed first from the current checkout. Then set `LOADTEST_DISPATCH_SRC` to the baseline checkout for the first step only.

```bash
packages/envoy/loadtest/stack.sh setup
packages/envoy/loadtest/stack.sh start
packages/envoy/loadtest/stack.sh seed
LOADTEST_DISPATCH_SRC="$baseline_checkout" packages/envoy/loadtest/run-step.sh before \
  --events 4 --sessions 400 --requests 60
packages/envoy/loadtest/run-step.sh after --events 4 --sessions 400 --requests 60
packages/envoy/loadtest/stack.sh stop
```

Use a seed that both builds can open. A build missing migrations present in the seed is refused. A newer build can start migrations or backfills on each restored copy, which affects the comparison.
Interleave five or more runs of each build on the same machine in one session. Compare the two medians, not one run of each build.

To vary load within one window, use the schedule option in `run-step.sh --help`.
To restart Dispatch during load, use its restart options. To restart the listener, use `restart-step.sh --help`.
To check the database before a step's window opens, give `run-step.sh` a `--before-window` script: where it exits non-zero, the step is refused before its window.

### Read a step

Start with the step's *TABLES.md*, by default in `LOADTEST_ROOT`'s runs directory under the step's name, then use the raw summaries, logs and profiles to explain what changed.
If a step never opened its measurement window, look for the adjacent file ending in *.not-run.json*.
A step marked *set aside* cannot count as a pass or a failure: the generator did not keep or record its schedule.
An unmeasured table cell is not a measured zero.

```bash
packages/envoy/loadtest/stack.sh loadgen tables -h
packages/envoy/loadtest/stack.sh loadgen step-check -h
packages/envoy/loadtest/stack.sh loadgen server-latency -h
```

`loadgen server-latency` judges the server's own time per route from a step's *dispatch.log* request lines: p95 at most 300 ms, p99 at most 1,000 ms and at most 1 answer in 1,000 a 5xx, and, with the step's *summary.json*, each listed route's 200s against its schedule.

### Editors and the hold check

`run-step.sh --editors N` adds browser editors: Yjs peers on the document websocket, each typing into one of the first `--editor-docs` seeded specs.
They dial before the warm-up, and the step waits up to 2 min until every editor is synced (`run.log`: `editors: <n> of <N> synced ...`), since an editor that is not synced sends nothing.
An editor whose connection ends reconnects 1 s later with a new copy of the document and drops the edits the room had not stored, so a marker edit whose room closed with 4412 before storing it is lost, not resent.
Every 50th update of an editor is a marker, and its durable latency runs from its send to the commit of the transaction that stored its `doc_updates` row; the commit time leaves out the WAL flush and Dispatch's read of the commit's answer.
The probe (`durable_probe.go`) reads that commit from the row's copy in `public.loadtest_doc_update_commits`, which the `doc_updates` trigger of [commit-trigger.sql](commit-trigger.sql) inserts in the storing transaction, because Dispatch rewrites a `doc_updates` row in place, under a new `xmin`; a marker row with no copy is never found.
The trigger adds one small insert to each storing transaction of a marker row, and `stack.sh seed`, each step's reset and `cluster.sh`'s reset install it.
Without `track_commit_timestamp = on` or the trigger, the probe does not start and `editors.durable_note` says which.
The commit time is Postgres's clock, so off the local stack the latency needs `loadgen` and Postgres on one clock.
For each marker, *summary.json* takes each relay latency less its durable latency (`editors.delivery_over_store_ms`, over the `editors.paired_markers` markers with both); a value below 0 is a delivery before the edit's commit.
`editors.marker_deliveries` says whether the probe found each marker and whether another editor received it (delivered, not delivered or unknown), and `editors.markers_delivered_not_found` counts the edits an editor read that the store never held.
*TABLES.md*'s Store wait parts table reads each part of an update's wait for its store from `dispatch_rooms.hold_ms`, on a build that serves it.
Its Hold check judges each step with editors on the hold's own part, delivery beyond the store, and delivery with the longest store wait, each against its limits and floors (`hold_check.go`); `loadgen tables -h` gives their columns, limits and floors.

### Polls run

`polls-limits.sh` measures Dispatch's two polls, the question map and the answers poll, at ten times production's mean rates (`routes-polls.txt`), at a base and a head commit on one seed, and a negative control.
The seed is the stack's with the poll fixtures added (`stack.sh seed --polls`, which runs `loadgen seed-polls`); `polls-check.sh` checks the fixtures before each step's window, and `loadgen server-latency` judges each polls step.

```bash
packages/envoy/loadtest/polls-limits.sh "$base" "$head" "$out"
packages/envoy/loadtest/polls-limits.sh "$base" "$head" "$out" --step control --control-src "$head_copy_with_change"
```

Run it from a checkout of the head. `polls-limits.sh --help` lists its steps, files and verdicts.

### Open documents

`loadgen open-docs` holds a whole-number multiple of a reading of production's peak of open documents open on a Dispatch, each document at its row's size with its row's sockets, every socket typing.
The binary carries the reading of 2026-11-30 (`open-docs-2026-11-30.json`), which `loadgen open-docs-day` wrote from that day's access lines.
`loadgen open-docs-series` turns a run of the drive into a series of each Dispatch process's memory and the documents open, and `loadgen open-docs-judge` judges it: every process below 80% of its memory limit, the documents at 95% of the target within the warm-up and through the window, no reading missing.
On the cluster copy, `cluster.sh open-docs` runs the drive alone in a Job of its own, and `--open-docs M` runs it beside a step or a replay.
Each command's `-h` gives its rules, files and fields.

## Replay

Use the [replay manifest](replay-2026-10-26.json) with its matching bundle and seed dump.
The manifest lists part names and digests, not the issue that stores them. Search Dispatch for a bundle part's name without its archive suffix.
Set `LOADTEST_REPLAY_ISSUE` to the issue key. Set `DISPATCH_URL` and `DISPATCH_TOKEN_FILE` to download its artifacts.
Replay sends writes only to the local stack.

Run a single replay step, not a local series:

```bash
export LOADTEST_REPLAY_ISSUE DISPATCH_URL DISPATCH_TOKEN_FILE
packages/envoy/loadtest/run-step.sh replay-sample --replay --rate 0.05
packages/envoy/loadtest/stack.sh stop
```

The step builds and starts the stack, verifies and restores the inputs, and prepares a template for the Dispatch build under test.
It prepares only the seed dump whose SHA-256 `loadgen replay-creator-sql` accepts, giving its project creation to `person-seed` before the first migration, and reuses a template only where its record holds that preparation (`fixture_preparation`).
On the cluster copy, `replay-prepare` does the same, each replay step keeps *replay-prepared.json*, and the report prints its changed-event count, or *Unrecorded* without one.
It then resets from that template, replays the selected issues, and writes the step tables.
The selection keeps all writes for each selected issue within the chosen window.
The source log contains writes, not reads. Any reads the replay adds are simulated.

`stack.sh --help` gives the procedure to compare two Dispatch builds with replay, and `replay-get --from-dir` for parts you already have.
After restoring the bundle, inspect the plan without sending load. The following uses the default root if `LOADTEST_ROOT` is unset:

```bash
packages/envoy/loadtest/stack.sh loadgen replay-plan \
  -replay-inputs "${LOADTEST_ROOT:-${TMPDIR:-/tmp}/dispatch-loadtest}/replay/bundle" \
  -replay-rate 0.05
```

For replay in Kubernetes, prepare the same inputs with the cluster script after bringing up the copy. See [Cluster copy](#cluster-copy).

## Cluster copy

Use a dedicated namespace with permissions to create, inspect and delete the copy's resources, including its workloads, Jobs, Services, Secrets and volumes.
Check that the namespace quota fits the totals in `cluster/cluster.sh --help` and that the storage class can provision the volumes.
From the worker, provide `kubectl`, `gh`, and read access to the deployment repository. The script's help lists the remaining tools and prebuilt-binary options.
Supply the Dispatch commit whose image is available, and use the deployment's Postgres major version.
If the commit lacks the stored-order checker, provide its source commit as described in help.

Run the quick profile first:

```bash
packages/envoy/loadtest/cluster/cluster.sh all \
  --namespace "$test_namespace" --storage-class "$storage_class" \
  --dispatch-commit "$dispatch_commit" --pg-major "$pg_major" \
  --production-repo "$deployment_repo" --file-store-no-record "$file_store_why" --profile quick
```

`all` brings up the copy, seeds it, runs the series and soak, runs the replay phases when usable inputs are available, collects results and tears down the copy.
Choose the full profile for the longer windows and refinement steps.
The cluster copy uses a runner pod for load and a separate Postgres pod, listener, and three-pod NATS hub.
Postgres gets production's database tier by default (`up --pg-cpu`, `--pg-memory`, on a node of `--pg-compute-class`), and Dispatch production's CPU and the memory `up --dispatch-memory` gives it.
The Postgres claim is `--pg-volume`, or, for a run at a multiple, the source's size (`--source-size-gib`) times `--claim-multiple` with 30% free.
With `up --database cloudsql`, the run's database is one outside the pod, named by `--db-host`, `--db-port`, `--db-instance` and the login Secret `--db-login-secret`; the target guard refuses production's address and any instance outside `--instance-prefix`.
The runner uses credentials made for this copy.

**The migrate step.** `up` first runs a probe Job of Dispatch's image (`envoy-dispatch migrate --help`, with no env), which tells whether the image carries `envoy-dispatch migrate`.
For a build that carries it, every start of the copy's Dispatch on a database (`up`, a step's reset, `copy`, `start --reuse-copy`, `redeploy`, `replay-prepare`, and `replay-mix`'s `--fleet` builds and its `--rollback-after-ddl` build, each probed for itself) and every roll (`rollout`, `replay-mix --rollout-at`) first runs production's migrate Job, `migrate-<deployment>` (`manifests/dispatch-migrate.yaml`), and waits for it.
The build's servers start only after the Job completes, with `DISPATCH_MIGRATE_STEP=on`, and the copy waits for their `/readyz`.
A failed Job stops the command, naming the step's error, and `logs/migrate-<deployment>.log` keeps its log.
A build without the command migrates at boot, and the copy waits for `/healthz`.
`up --no-migrate-job` runs no Job for a build that carries the command, so its servers start on the database as it is.

**The layout.** `up --layout split` runs Dispatch as two Deployments: `dispatch` of the roles `api,rooms` and `dispatch-worker` of `worker`.
Each has its own replicas, pod size and pool sizes (`--api-replicas`, `--api-cpu`, `--api-memory`, `--api-pools DISPATCH_POOL_SIZE_SHARED=48,...`, and the same `--worker-*` flags), and state.json keeps them for every later render.
The Services the load generator calls select only the pods that serve `api`, and each Dispatch pod's cgroup samples name its Deployment.
`--layout all`, the default, is the one Deployment of every role.
`replay-prepare` and `all` take only the one Deployment, and `replay-mix` refuses `--fleet` and `--rollback-after-ddl` under `--layout split`.
`--grace-seconds` (default 35) and `--prestop-seconds` (default 5) are each Dispatch pod's grace period and `preStop` wait, production's by default; setting both to 0 rolls without production's shutdown.

To drive one step manually, bring up the copy with the same deployment flags. Then seed, run the step, collect, and tear down:

```bash
packages/envoy/loadtest/cluster/cluster.sh up \
  --namespace "$test_namespace" --storage-class "$storage_class" \
  --dispatch-commit "$dispatch_commit" --pg-major "$pg_major" \
  --production-repo "$deployment_repo" --file-store-no-record "$file_store_why"
packages/envoy/loadtest/cluster/cluster.sh seed --namespace "$test_namespace"
packages/envoy/loadtest/cluster/cluster.sh step --namespace "$test_namespace" smoke 1
packages/envoy/loadtest/cluster/cluster.sh collect --namespace "$test_namespace"
packages/envoy/loadtest/cluster/cluster.sh down --namespace "$test_namespace"
```

For a manual replay, use `replay-prepare` then `replay` in place of `seed` and `step`. Use the same artifact access settings as in [Replay](#replay).
Browser typing is a separate option for a manual step or replay. It needs a copy brought up with `--browsertype-commit`.
Read the phase and step reports under `LOADTEST_CLUSTER_ROOT` on the worker.

Keep run commands in the PID namespace that started the copy. Use `status` to inspect the lock and `hold` to keep an idle copy for later steps.
If a worker dies, a stale heartbeat does not prove abandonment. Confirm that the run is abandoned before using `down --run ID` to delete its resources.

## VM deployment

Use the [example deployment file](vm/deployment.example.json) to prepare a private configuration for a provisioned VM and Cloud SQL test deployment.
The file names the machines, container image digests, test database and its template, credentials, load parameters, and production addresses that must be unreachable.
The driver needs OS Login and a built generator at the path named by the config. Build it with `packages/envoy/loadtest/stack.sh setup` if using the default path.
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

Stop if `check` reports a mismatch. Use `series` in place of `step` for the full grid.
The seed includes the baseline and spec-loop populations. A later run can adopt a complete existing seed.
The workload runs on the configured load VM and resets the database and NATS state before each step.
Collect reports under `LOADTEST_VM_ROOT` on the worker. `down` stops the containers, not the machines or database instance.

## Ten-times run

This workflow separates copying the data, replaying the workload, and judging the run.

**The copy.** A fenced CronJob in the deployment repository writes a dump of production's `dispatch` database to a bucket: one `pg_dump` at one snapshot, with every credential column masked, under a prefix of its own with a manifest of its parts, their order and their SHA-256 sums.
`cluster.sh restore --dump-bucket <bucket> --dump-prefix dumps/<snapshot>/` loads it into the copy's Postgres pod, which has production's Postgres major version and the CPU and memory of production's database tier.
Its Job runs as the ServiceAccount `dispatch-copy-restore` (`--restore-service-account`), the one account of the namespace that may read the bucket, with the dump's prefix alone mounted read-only through the Cloud Storage FUSE CSI driver.
`loadgen restore` there refuses, before it loads anything, a manifest or part that differs from what the manifest names, a snapshot over 24 hours before its start, and an extension the pod's Postgres lacks; it creates the dump's extensions before its tables.
`cluster.sh copy` then multiplies the restored data inside each project by `--multiple`, or by the smallest whole multiple at which every kind of stored item reaches ten times its count of 2026-12-01 (`--baseline-documents`, `--baseline-comments` and `--baseline-asks` give the counts read from production), scrubs the text production marks private and renames each private project's key (`copy.json` names each private project by its new key), and ranks the source and the copy.
*copy.json* records the dump, the restore's start, the multiple and its rule, and the copy's ready time. Each replica holds its own copy of its issues' workflow plans and runs.
On a database outside the pod, `--recovery-point` and `--build-start` give `copy` the snapshot and the build's start, and `start --reuse-copy` brings a finished copy up again.
`cluster.sh restore --help`, `cluster.sh copy --help`, `stack.sh loadgen restore -h` and `stack.sh loadgen copy -h` give the flags.

**Where each run goes.** A run is a Job, never a developer's or an issue's pod.
It runs `cluster.sh` in the namespace `dispatch-scratch` as the ServiceAccount `dispatch-scratch-runner`, which holds the copy's rights and no Google identity; only the restore Job reads the dump's bucket.
A run holds production's data, so it never runs in a shared build namespace, and nothing of it goes to a shared build bucket.
The deployment's controller submits each run from the manifest `cluster.sh run-job` prints.
A check that runs on one machine and reads no copy of production, such as a `stack.sh` step, runs as a Job in the deployment's build namespace.

1. Fetch the day's mix with read-only telemetry access, not the workload API. Use a worker with metadata-server Google credentials; the stack wrapper clears credential environment variables.

   ```bash
   packages/envoy/loadtest/stack.sh setup
   packages/envoy/loadtest/stack.sh loadgen mix-fetch \
     -from "$day_start" -to "$day_end" -out "$mix_dir" \
     -view "$request_log_view" -project "$cloud_project" \
     -sessions-query "$sessions_query" -prometheus-api "$prometheus_api"
   ```

   `-schedule-hours 22` (UTC hours, or `all`) also counts every request line of each hour named and writes `schedule-<day>T<HH>.json`, its per-minute counts and factors (`mix-fetch -h`).

2. Set `mix_file` to the generated mix JSON and export `LEGION_ISSUE` for the run lock. Set the Job, Dispatch and listener images to digest references. `run-job` prints the manifest of the ten-times run, `tenfold`, with the local mix and input files in a ConfigMap; of each stand-in's sample it carries only the fields `loadgen sample-filter` keeps, those the stand-in reads.
   Submit it with `kubectl create -f`: `kubectl apply` also copies the object into an annotation, which a day's mix takes past 256 KiB.
   `tenfold` runs `up`, `restore`, `copy`, `replay-mix` and `down`. Cloud SQL uses `--recovery-point` and `--build-start`, or `--reuse-copy`; `--seed` replaces the restore with synthetic data.
   `<up's flags>` here stand for up's flags and the stub embedder's: `--embed-sample FILE` or `--embed-no-record WHY --stub-embed-latency D`, and `--stub-embed-documents-latency D`.
   Set the rate from `loadgen replay-plan -source mix`: `tenfold.rate_multiple` reaches 3,340 offered requests/s in `tenfold.hour`, rounded up to one decimal. The judge checks `load.rate_multiple`; `cluster.sh tenfold --help` gives the flags.
   `-schedule FILE -schedule-start-minute N` (`--schedule` in `cluster.sh`) runs minute k of the window at `factor[N + k]` times the hour's mean (`loadgen run -h`).

   ```bash
   rate_multiple=$(packages/envoy/loadtest/stack.sh loadgen replay-plan -source mix -mix "$mix_file" -copy "$copy_record" -mix-hour peak -duration 1m | jq .tenfold.rate_multiple)
   packages/envoy/loadtest/cluster/cluster.sh run-job \
     --name "$job_name" --namespace dispatch-scratch --image "$loadtest_image" \
     --active-deadline-seconds "$deadline_seconds" -- \
     tenfold --namespace dispatch-scratch <up's flags> --github-fake "$fake" --webhook-rates "$rates" \
     --file-store-no-record "$file_store_why" --legion-sample "$legion_sample" \
     --dump-bucket "$dump_bucket" --dump-prefix "$dump_prefix" --private-projects "$private_keys" \
     --mix "$mix_file" --rate-multiple "$rate_multiple" --session-multiple "$rate_multiple" --mix-hour peak --duration 1h \
     > "$job_manifest"
   ```

   `replay-mix` drives the mix. For in-cluster Postgres it records CPU in *db-cpu.json* (`loadgen pod-cpu`); Cloud SQL CPU is read separately from Cloud Monitoring.
   Its flags add merges (`--merges-per-day`, `--merge-views`, requiring `--github-fake`), signed webhooks (`--webhook-rates`, which `loadgen webhooks` refuses unless they are of its `-mix`'s day), access probes, faults and rolls.
   A `tenfold` of production's data needs `--github-fake`; with it, that run and the pre-window phase need `--webhook-rates` or `--webhook-no-record WHY`; `loadgen webhook-rates -split` needs `-split-why`.
   On `--layout split`, `--background-multiple` adds the pre-window phase; a failed step stops the run and names its error.
   An M above the copy's multiple is refused before the replay makes anything; `tenfold` refuses it before creating anything where the run gives or reuses the multiple.
   Each step counts covered background work at both window edges (`loadgen background`); excluded or unmeasured loops appear with reasons.
   With `--github-fake`, `loadgen pr-subscribers` holds the day's peak pull-request subscriptions times the multiple, from before the phase to teardown.
   Outside services have `loadgen` stand-ins: chat, model gateway, embedding, broker, merge window, file store, Legion and identity.
   Each takes a sample of the mix's day, 04:00Z to 04:00Z; all but Legion's may instead take a missing-day reason, `--<name>-no-record`, and a stated fallback.
   `up --mix`, which `tenfold` gives, and `replay-mix` refuse a sample of another day before making anything. Each step's *stand-ins.json* gives timing and served counts.
   People sign in to the copy's Dispatch through `stub-identity` as production's do (`loadtest/signin`); the header form (`DISPATCH_IDENTITY=header:X-Dispatch-User`) stays where no issuer runs, such as the local stack and `vm/vm.sh`.
   Agent requests present the copy's credential of each mix line's caller kind, from `loadgen mix-credentials` (its `-h` names the files), and a mix needing one the run lacks is refused before it starts.
   `cluster.sh replay-mix --help` gives each flag and, under "Output files", each file a step writes.
   The log also holds the copy's Deployments, pods and endpoints as the window starts, and each Deployment's rollout history after a roll.

3. After the Job ends, read its run ID and time bounds. Run the judge with access to the Job's log. It verifies and reassembles the inputs from the log, reads the database's CPU (*db-cpu.json*, or, for a Cloud SQL database, Cloud Monitoring by `-instance`), then writes *REPORT.md* and *report.json*. `-floors tenfold` gates the load lines.

   ```bash
   packages/envoy/loadtest/stack.sh loadgen judge -floors tenfold \
     -step "$step_dir" -job "$job_name" -namespace dispatch-scratch \
     -project "$cloud_project" -run "$run_id" -from "$job_start" -to "$job_end"
   ```

   A scheduled run's *summary.json* (`mix.schedule`) and *REPORT.md* (`Schedule`) give each source minute's requests offered, dropped and sent.

   `stack.sh loadgen job-files-fetch -h` fetches the framed files without judging them; `stack.sh loadgen effects -h` gives the write-effects verdict.
   The run's copy and its disk are deleted with the run.

### Runs of the migrate step, the layout, the background work and the roll

These four runs use a seed, not production's data: `tenfold --seed` writes the harness's seed into the copy's Postgres pod in place of the restore (`loadgen seed`, `seed-refs` and `seed-finish`, as `cluster.sh seed` does).
It then copies the seed at multiple 1 (`--seed-multiple N` for more) with no private project, taking the seed's own creation time as the copy's snapshot.
Nothing of production's database reaches the run; the replayed mix is step 1's.
On a seed, `replay-mix` stages 120 pull requests at the window's start (`loadgen run -attribution-stage 120`); delivery reconcile moves them in one transaction of 120 events on one issue. This needs `--github-fake` and `--merges-per-day`; `loadgen attribution-passes` writes *attribution-passes.json*.
Each run is one in-cluster `run-job` manifest in `dispatch-scratch`, judged as in step 3. The bash array `up_flags` holds step 2's `<up's flags>` without the dump's and `--dispatch-image`, with `--pg-cpu 8 --pg-memory 32Gi --pg-compute-class none`, the file store's flag, `--legion-sample`, `--github-fake sample|0`, its image, and `--webhook-rates` or `--webhook-no-record`.
The seed's Postgres is smaller: Autopilot refuses over 30 CPU or 110Gi without a ComputeClass.
Give each image by digest: the build under test as `--dispatch-image`, an older build as `--seed-image`, and a roll's second build as `--to-image`, beside its commit as `--to-commit`.

`c-copy-migrate` makes the seed with an older build whose migrations are behind the build under test (`--seed-image`). It then starts the build that carries `envoy-dispatch migrate` on that seed, so its migrate Job migrates the seed forward before any of its servers starts.
Its log gives the migrate Job's completion time beside each server pod's start time.
Its negative control is the same run with `--no-migrate-job`.

```bash
packages/envoy/loadtest/cluster/cluster.sh run-job \
  --name "$job_name" --namespace dispatch-scratch --image "$loadtest_image" \
  --active-deadline-seconds "$deadline_seconds" -- \
  tenfold --namespace dispatch-scratch "${up_flags[@]}" \
  --dispatch-image ghcr.io/cybermonklabs/legion/envoy@sha256:<digest of the build with migrate> \
  --seed --merges-per-day 1450 --seed-image ghcr.io/cybermonklabs/legion/envoy@sha256:<digest of an older build> \
  --mix "$mix_file" --rate-multiple 1 --session-multiple 1 --mix-hour peak --duration 5m \
  > "$job_manifest"
```

`c-copy-roles` runs a short step with the roles apart, on a build that carries the role setting.
Its negative control is the same run with `--layout all` in place of `--layout split --api-replicas 2 --worker-replicas 1`, since `up` refuses every `--api-*` and `--worker-*` flag under `--layout all`.

```bash
packages/envoy/loadtest/cluster/cluster.sh run-job \
  --name "$job_name" --namespace dispatch-scratch --image "$loadtest_image" \
  --active-deadline-seconds "$deadline_seconds" -- \
  tenfold --namespace dispatch-scratch "${up_flags[@]}" \
  --dispatch-image ghcr.io/cybermonklabs/legion/envoy@sha256:<digest of a build with roles> \
  --seed --merges-per-day 1450 --layout split --api-replicas 2 --worker-replicas 1 \
  --mix "$mix_file" --rate-multiple 1 --session-multiple 1 --mix-hour peak --duration 10m \
  > "$job_manifest"
```

For `c-copy-background`, run the following twice from the same seed, both copied at 10: first `background_multiple=1` and `base_flags=()`, then `background_multiple=10` and `base_flags=(--background-base "$base_start" --phase-pending "$phase_pending")`.
`base_start` is the first run's *background-start.json*; `phase_pending` is its `embedding_at_raise.pending` less *background-held.json*'s `embedding.pending`. Keep T and other inputs fixed.

```bash
packages/envoy/loadtest/cluster/cluster.sh run-job \
  --name "$job_name" --namespace dispatch-scratch --image "$loadtest_image" \
  --active-deadline-seconds "$deadline_seconds" -- \
  tenfold --namespace dispatch-scratch "${up_flags[@]}" \
  --dispatch-image "$dispatch_image" --seed --merges-per-day 1450 --seed-multiple 10 --layout split \
  --mix "$mix_file" --rate-multiple 1 --session-multiple 1 --mix-hour peak --duration "$window" \
  --background-multiple "$background_multiple" --phase-duration "$phase_duration" \
  --embed-pending "$embed_pending" "${base_flags[@]}" > "$job_manifest"
```

Submit and judge the first Job before printing the second; the judge holds the pair to the `background.*` lines of [The limits the judge holds](#the-limits-the-judge-holds).

`c-copy-rollout` rolls to a second build, `$to_commit`, at the step's midpoint with the roles apart. Both builds carry the migrate step and the role setting. Its negative control is the same run with `--grace-seconds 0 --prestop-seconds 0`.

```bash
packages/envoy/loadtest/cluster/cluster.sh run-job \
  --name "$job_name" --namespace dispatch-scratch --image "$loadtest_image" \
  --active-deadline-seconds "$deadline_seconds" -- \
  tenfold --namespace dispatch-scratch "${up_flags[@]}" \
  --dispatch-image ghcr.io/cybermonklabs/legion/envoy@sha256:<digest of the first build> \
  --seed --merges-per-day 1450 --layout split --api-replicas 2 --worker-replicas 2 \
  --mix "$mix_file" --rate-multiple 1 --session-multiple 1 --mix-hour peak --duration 20m \
  --rollout-at 10m --to-commit "$to_commit" \
  --to-image ghcr.io/cybermonklabs/legion/envoy@sha256:<digest of the second build> \
  > "$job_manifest"
```

## The GitHub fake and the results check

`loadgen github-fake` is the load stack's GitHub.
It answers each REST call and GraphQL query Dispatch's code sends (its test derives them from that code), at a sample of real GitHub reads' delays or at once, with one installation for each owner of the copy's repositories and production's installation's rate-limit headers.
It answers 501, and counts as unhandled, a path it has no route for and a GraphQL query it cannot read or answer.
It counts every other request by endpoint and token, and each installation's two budgets, for the run to read at the window's start and end.
On the cluster copy, `cluster.sh up --github-fake sample|0 --github-fake-image <ref>` runs it beside the copy and gives the copy's Dispatch a throwaway App that calls it.
With it, the copy also runs production's merge window for the repositories it holds, whose conflict questions `loadgen stub-merge-window` answers, and the copy's listener runs production's GitHub route with `ENVOY_CI_VERIFY=on` and a throwaway webhook secret kept in state.json.

`loadgen pr-heads` writes each replica issue's heads into `pull_request_heads`, with the source issue's heads and the fake's shas; *seeded-heads.json* lists those heads and their checks.
On the copy of a seed, which holds none, `-seed-repos` first gives each clone issue one.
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
| `family.<family>.<kind>.5xx_rate` | At most 1 answer in 1,000 a 5xx, for each family and kind the run's plan sent, gated. |
| `route.<method> <pattern>.p95`, `route.<method> <pattern>.p99`, `route.<method> <pattern>.5xx_rate` | The limits of the route's family and kind and at most 1 answer in 1,000 a 5xx, alone, for each route but `GET /api/v1/projects/{key}/artifacts` the run's plan sends over 1,000 times a day of the named day, gated. |
| `errors.all.5xx_rate` | At most 1 answer in 2,000 a 5xx over every request the server timed, gated. |
| `live.<path>.p99` | At most 1 s from an event's commit to its delivery on each path the server times (`events.DeliveryPaths`: a live socket's fresh frame, `socket`, and Envoy's bus acknowledging its publish, `bus`), gated; unmeasured with no delivery in the window. |
| `results.p95`, `results.p99` | At most 0.3 s and 1 s over the results family (`GET /api/v1/issues/{key}/results` and `GET /api/v2/issues/{key}/checks` together), gated; unmeasured under 1,000 requests; each route's p95 and p99 are reported. |
| `results.5xx_rate` | At most 1 answer in 1,000 a 5xx, gated, under the same floor. |
| `results.github_requests_per_read` | At most 0 GitHub calls a results read, from Dispatch's GitHub call counter under the caller kind `results`, gated, in a run that names the fake. |
| `github.<installation>.<core\|graphql>.calls_per_hour` | At most 50% of the installation's hourly limit, gated. |
| `github.<installation>.<core\|graphql>.busiest_hour` | At most 80% of the limit, gated for a window of one hour and reported for any other. |
| `github.<installation>.<core\|graphql>.f349` | At most 40% of the limit, reported. |
| `github.app.calls_per_hour` | The App's own calls an hour, reported with no limit. |
| `github.fake.unhandled` | At most 0 requests the counted fake process answered 501 since it started, not just in the window. Gated in a run that names the fake; unmeasured without its counts at both window ends. |
| `copy.snapshot_to_build_hours`, `run.ready_to_start_hours` | At most 24 h from snapshot to build start and from copy ready to run start, gated under `-floors tenfold`. |
| `load.rate_multiple` | The run's rate multiple at least R2's of the kept mix, the one at which the busiest hour of the lines the replay offers reaches 3,340 requests a second, rounded up to one decimal (`loadgen replay-plan -source mix` prints it as `tenfold`), gated under `-floors tenfold`. |
| `load.peak_offered_rps`, `load.day_rps`, `load.live_sessions` | At least 3,340 requests/s over the measured hour, 1,819/s over the day, and 22,890 mix sessions: the listener's `envoy_active_sessions` less `pr-subscribers` sessions. Gated under `-floors tenfold`; sessions unmeasured if either count is missing. |
| `load.sent_over_offered`, `load.live_sessions_over_scheduled` | At least 0.95 of the schedule sent, and at least 0.95 of the scheduled live sessions held, gated under `-floors tenfold`. |
| `db.cpu.p95_1m`, `db.cpu.max_1m` | The database's CPU over its limit in 1-minute means, p95 at most 0.65 and the highest at most 0.85, from *db-cpu.json* (the Postgres pod's samples) or *cloudsql-cpu.json* (Cloud Monitoring, for a database outside the pod), gated; unmeasured with no CPU file, no sample, or samples of under 90% of the window's minutes. |
| `deploy.write.p95`, `deploy.write.p99` | At most 0.5 s and 2 s over `POST /api/v1/deploys` and `POST /api/v2/deploys` together, gated; unmeasured under 100 writes. |
| `deploy.open_checks.ratio` | The copy's open issues with a live production or graph result over the source's, at least the copy's multiple, gated. |
| `deploy.lock_wait.max` | At most 2 s: the larger of consecutive sampled waits and `pg_locks.waitstart` age. Gated; unmeasured if over 5% of reads failed, the interval is unknown, or adding one interval could cross the limit. |
| `hub.dirty_age.p99`, `hub.recompute.p95`, `hub.recompute.p99` | At most 3 s, 0.3 s and 1 s, from the live hub's dirty-age and recompute series, gated; each unmeasured under 100 observations. The recompute series leaves out the hub's expiry of a view, which sends it with no recompute. |
| `hub.merges.unacked` | At most 0 refused, failed or unacknowledged envelopes, including merges the fake refused; a pending envelope gets one minute after the last merge. Gated; unmeasured if the driver made no envelope. |
| `hub.views`, `hub.github_requests_per_changed_head` | The delivery views the run opened (`-merge-views`), with how many a snapshot answered; and the requests the fake answered in the window over the merges published, unmeasured without the fake's counts at both ends of the window or with no merge; both reported. |
| `pods.restarts` | At most 0 container restarts over the window, gated. An observed restart fails; otherwise a missing or unread listing is unmeasured, as is a pod gone before the end listing unless *pods-window-deleted.json*, a complete watch from the start listing's resourceVersion, holds its DELETED event in the window with the same UID. |
| `nats.store.<pod>.peak` | Each hub pod's peak use of its claim in GiB, at most the store watch's 80% stop line, reported, in a run that declares `hub_store`. |
| `delivery.attribution_pass` (`.largest_lane`, `.send_p50`, `.commit_to_last_ack`) | On a seed: staged window passes against 110 events; largest lane against 100. Send p50 uses the window histogram. Max commit-to-ack needs stamped batch evidence for every pass event, with each batch maximum in that pass; incomplete evidence is unmeasured. Reported. |
| `bus.stream` | The bus stream's `allow_batched` (set by `up --bus-allow-batched` or as made), `allow_atomic` and `dispatch.stream-generation`, or absent. Reported. |
| `effects.lost`, `effects.doubled`, `effects.number_gaps`, `effects.cross_project_cycles`, `effects.out_of_order`, `effects.missed_frames` | Each acknowledged write stored once, dense issue numbers, no cross-project cycle, and complete ordered subscriber frames: at most 0, gated (`loadgen effects -h`). Missing evidence is unmeasured; the cycle line is reported when no link was created. |
| `probe.<family>.leaks` | At most 0 forbidden items, counts, ranks or events per family, gated. No read, failed control or unread count/rank is unmeasured; sockets also need both probe writes answered 2xx. |
| `standin.<key>.served` | Each stand-in the run started passes when alive at the window's start and end, with at least one answer and no refusal, abandoned call or failed publish; otherwise, or with a sample not of the mix's day, it is unmeasured. Gated. |
| `part.<name>` | A part the run ran whose file has no line of its own, unmeasured where that file is missing or unread, gated. |
| `background.<loop>.base`, `background.<loop>.start_deviation`, `background.<loop>.start_share` | With the pre-window phase and a base (`--background-base`, or at M 1 the run's own start), for each gated loop: a base of at least 20 in its unit (Legion facts: pending events plus workflow-stale issues), and start ÷ (M × base) within 0.1 of 1, or at least 0.9 for the compaction sweep, whose lower side alone is gated. Gated; a missing count or a base of another T leaves the lines unmeasured, and a zero base the start line. |
| `background.pod.<pod>.stop_after_last_write`, `background.pods.latest_stop_apart` | Each pod step 4 stopped, gone at most 120 s after the phase's last write (the server's compaction tail), and the base run's and this run's latest stops at most 60 s apart, gated. |

The deploy lines appear when the mix holds a deploy write, and the hub lines for a run with *merges.json*.
A missing or unread file of a declared part makes its lines unmeasured. `summary.json` names `probe`, `github_fake`, `merges` and `effects` from run flags; `-step-parts` declares `pod_restarts`, `pg_statements`, `hub_store`, `pr_subscribers`, `layout`, `rollout`, `background`, `phase`, `webhooks`, `stand_ins`, `attribution` and `bus_stream`.
An entry the replay sent under 0.95 of its offer (`summary.json`'s `unmeasured_entries`) leaves every line over its route unmeasured: its family and kind's, its route's, the results or deploy lines it belongs to, and `errors.all.5xx_rate`.
Without `-floors tenfold` the load lines are reported and not gated.
`loadgen judge -h` gives its exit codes.
`GET /api/v1/projects/{key}/artifacts` is gated only with its family; its p95, p99 and largest answer are reported.
The judge's other lines are reported: the count, p50 and 5xx count of each family and kind and of each route of more than 1,000 requests a day, each pool's acquire p99, live delivery's p50 and the deliveries whose commit stamp did not come within 60 s, the outbox's oldest unsent age, the database's lock waits, disk operations and top statements, the replay's counts for each mix entry, and each family's p95 beside its request lines' p95.
`loadgen judge` writes no `open_docs.*` line; `loadgen open-docs-judge -h` gives that judge's clauses and limits.
The report's Disturbed pods section lists each pod of the run the cluster preempted, evicted or failed, and where in the step, and gates nothing (`cluster.sh --help`).

## Command help

The executables accept both `--help` and `-h`; `natsmem` and `webhook-corpus`, which Go runs directly, print theirs on stderr.
For the generator examples, run the local setup first to build its binary.

| Program or helper | From `packages/envoy/loadtest` |
| --- | --- |
| loadgen | `./stack.sh loadgen --help` lists every command; `./stack.sh loadgen <command> -h` describes one and its flags. |
| browsertype | `go run ./browsertype --help` |
| natsmem | `go run ./natsmem -h` |
| cmd/webhook-corpus | `go run ./cmd/webhook-corpus -h`, `mix -h` and `scan -h` for its two subcommands; [its README](cmd/webhook-corpus/README.md) gives their flags, inputs and exit statuses. |
| stack.sh | `./stack.sh --help` |
| run-step.sh | `./run-step.sh --help` |
| run-series.sh | `./run-series.sh --help` |
| restart-step.sh | `./restart-step.sh --help` |
| polls-limits.sh | `./polls-limits.sh --help` |
| polls-check.sh | `./polls-check.sh --help` |
| results-load.sh | `./results-load.sh --help` |
| cluster/cluster.sh | `cluster/cluster.sh --help` |
| cluster/render-nats.sh | `cluster/render-nats.sh --help` |
| vm/vm.sh | `vm/vm.sh --help` |
| vm/sample.sh | `vm/sample.sh --help` |
| [common.sh](common.sh) | Sourced, not executable: shared setup, locking, CPU checks and step-window helpers. |
| [replay.sh](replay.sh) | Sourced, not executable: replay helpers, whose entry points `./stack.sh --help` lists. |

## Standing inputs

| Input | Purpose |
| --- | --- |
| [Baseline routes](routes-2026-10-26-1719Z.txt) | Weighted routes for the synthetic GET workload. |
| [Spec-loop routes](routes-spec-loop-2026-11-03.txt) and [sensitivity routes](routes-spec-loop-sensitivity-2026-11-07.txt) | The loop's request mix and a variant using cheaper reads in place of meaning search. |
| [Polls routes](routes-polls.txt) | The question map and the answers poll at ten times production's mean rates, for the polls run. |
| [Open-documents reading](open-docs-2026-11-30.json) | Production's peak of open documents of 2026-11-30, each document's size and sockets, which `loadgen open-docs` holds by default. |
| [Broker calls](broker-calls-2026-11-30.json) | Production Dispatch's request lines of 2026-11-30 from each route that calls the secrets broker, counted by status, and the requests of a broker token's callers, with the commands that read them; numbers only. |
| [Replay manifest](replay-2026-10-26.json) | Names and digests for the replay bundle and seed dump. |
| [Replay residual](cluster/replay-residual.md) | Differences between the captured workload and what the cluster replay reproduces. |
| [Outage buckets](outage-2026-10-26-buckets.csv) | Reference input for comparing code-path counts. |
| [Pull request subscriptions](pr-subscriptions-2026-11-30.json) | Production's peak of pull requests a session subscribed to on 2026-11-30, which `loadgen pr-subscribers` holds. |
| [Loop-seed TSV](proposals-64796913-byid.tsv) | Proposal input for the spec-loop seed. |
| [Reference sample](refs-sample-2026-10-27.json) | Input shape for seeding document references. |
| [GitHub latency sample](githubfake/github-latency.json) | The real GitHub reads whose times and check-run counts the GitHub fake answers with. |
| [Commit trigger](commit-trigger.sql) | Installs the load-test event commit rows and the copies of the editors' marker rows on a test database. |
| [VM configuration example](vm/deployment.example.json) | Placeholder deployment configuration for the VM driver. |
| [Cluster manifests](cluster/manifests/) | Kubernetes templates for the cluster copy. |

## Differences from production

- The local stack shares one host with its generator: one Dispatch process, NATS server and listener on a local PostgreSQL 18, behind a latency proxy by default. Its CPU limits, sandbox and network paths may differ from production's, so its results are no production capacity numbers.

- The default seed is synthetic. A project replay restores a reconstructed seed, not a live production database. The ten-times run's copy is production's data with its credential columns masked and its private text scrubbed, multiplied, so its largest issues and its spread of sizes are production's. The cluster and VM copies isolate the services but do not reproduce every production dependency.

- By default the cluster copy's database is a Postgres pod at production's major version, CPU and memory, not Cloud SQL: it has none of Cloud SQL's storage layer or agents, and the report names its database as the pod.

- Each hub pod's claim holds one run's writes, not production's retention, and a store watch stops the run at 80% of a claim (`cluster.sh -h`, "The hub's data volumes").

- With `--github-fake`, the copy's GitHub is the fake: it answers at a sample's delays and does not hold GitHub's facts, only the shapes Dispatch decodes.
  Without it, the copy has no GitHub App, no fake and no seeded pull request heads.
  `--merges-per-day` has `loadgen delivery-settings` give a copy lacking delivery settings agent-infra's.

- Outside services are stand-ins, never production endpoints. Rewrite returns its input and Define a fixed sentence. Sampled service timings exclude recorded database waits and remain upper bounds on service time.
  `--file-store-sample` uses request lines of routes that can call storage, which do not distinguish stored bytes from database-held bytes.
  Embedding queries use their sample; document batches, which have no per-call record, take the positive `--stub-embed-documents-latency`.
  Legion replays failed reads as failures and holds publishing during the stopped-worker phase except its M-fold step-3 schedule.

- Service tokens use the copy's issuer and audience. The boot gives the stand-in's refusal of each refresh token the dump masks 30 s, and goes on.
  People sign in before the window, so their hourly confirmations come in one burst at the hour's end, not spread as production's are.

- Test identities and session delivery approximate real clients. Simulated dashboard streams do not hold a browser's query cache. Document editors run only when requested and simulate no formatting, deletions or awareness updates.

- The local stack has no production embedding credentials; workloads on a stub embedder do not measure the production embedding service.

- Never use the load generator on production.
  An explicitly supplied foreign test stack does not get the local reset or process sampling.
  Commit-derived measurements require the [commit trigger](commit-trigger.sql) and commit-to-delivery latency also requires `track_commit_timestamp`.
  The editors' durable latency needs both, and without it the Hold check reads judgments 2 and 3 `UNKNOWN`, or `FAIL` on failing delivery limits, never `PASS`.

## Tests

Run the tests from `packages/envoy`, as CI does.
The cluster and VM tests run one part at a time; `--parts` lists them.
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
