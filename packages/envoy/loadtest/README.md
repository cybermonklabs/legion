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
| [Ten-times run](#ten-times-run) | Replay a saved production mix at ten times its rate on a multiplied copy of production and judge it against the run's limits. |
| [Results check](#the-github-fake-and-the-results-check) | Judge the results reads and their GitHub calls against the GitHub fake, on one machine or at ten times. |

For past results, see the dated readings in Dispatch: the [historical load-test readings](dispatch://INFRA-514/artifact/loadtest-historical-readings-2026-10-md), the [CPU-quota and busy-box readings](dispatch://INFRA-592/artifact/loadtest-readings-cpu-quota-and-busy-box-md), and the [readings of closed issues](dispatch://INFRA-7294/artifact/loadtest-readings-of-closed-issues-md).
For flags, defaults, environment variables, output files and their fields, see [Command help](#command-help): every command documents itself.

## Requirements

- Use Linux and a quiet machine for local runs. The samplers read Linux process and cgroup data.

- Install the Go toolchain, `jq`, `curl`, `flock` and GNU `find` 4.9 or later. `stack.sh setup` builds the binaries and `nats-server`.

- Install a native PostgreSQL 18 whose bin directory holds `postgres`, `initdb`, `pg_config`, `psql`, `pg_dump` and `pg_restore`, with the extensions `vector`, `btree_gin` and `pg_textsearch` 1.5.1. The default is `/usr/lib/postgresql/18/bin`, as in the worker and browser images; `LOADTEST_PG_BINDIR` selects another. The stack installs none of these files and needs no Docker, Python or `uv`.

- Install `taskset` to pin the server or generator to a CPU list (the runtime must enforce the mask), and `git` to build a commit other than the checkout.

- Allow disk space under `LOADTEST_ROOT` for binaries, Postgres data and templates, and the reports, logs and profiles for every step you keep.
  The root defaults to a directory named `dispatch-loadtest` under `TMPDIR` (or the system temporary directory).
  Start PostgreSQL 18 on a fresh root: the stack refuses a root whose data another major wrote (`stack.sh --help`).

- Use one run at a time per `LOADTEST_ROOT`, the same root for every command of one local comparison, and stop the local stack when done.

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

The step script builds the binaries and starts and, if needed, seeds the stack; each step restores the database template, starts NATS with a fresh store and restarts the listener and Dispatch before sending load.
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

Use a seed both builds can open: a build missing the seed's migrations is refused, and a newer one can start migrations or backfills on each restored copy, which affects the comparison.
Interleave five or more runs of each build on the same machine in one session. Compare the two medians, not one run of each build.

`run-step.sh --help` gives the schedule, restart and `--before-window` options; `restart-step.sh --help` restarts the listener.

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
They dial before the warm-up, and the step waits up to 2 min until every editor is synced (`run.log`: `editors: <n> of <N> synced ...`), since an unsynced editor sends nothing.
An editor whose connection ends reconnects 1 s later with a new copy of the document and drops the edits the room had not stored, so a marker edit whose room closed with 4412 before storing it is lost, not resent.
Every 50th update is a marker; its durable latency runs from its send to the commit (not the WAL flush) of the transaction that stored its `doc_updates` row, read (`durable_probe.go`) from the row's copy that the trigger of [commit-trigger.sql](commit-trigger.sql) inserts in that transaction, since Dispatch rewrites a `doc_updates` row in place.
`stack.sh seed`, each step's reset and `cluster.sh`'s reset install the trigger, one small insert in each marker's transaction; without it or `track_commit_timestamp = on` the probe does not start, and `editors.durable_note` says which. Off the local stack the latency needs `loadgen` and Postgres on one clock.
*summary.json* gives each marker's relay latency less its durable latency (`editors.delivery_over_store_ms`, over `editors.paired_markers`; below 0, a delivery before the commit), each marker found and delivered or not (`editors.marker_deliveries`), and the edits read that the store never held (`editors.markers_delivered_not_found`).
*TABLES.md*'s Store wait parts table reads `dispatch_rooms.hold_ms` on a build that serves it; its Hold check judges each step with editors on the hold's own part, delivery beyond the store and delivery with the longest store wait (`hold_check.go`), and `loadgen tables -h` gives their limits and floors.

### Polls run

`polls-limits.sh` measures Dispatch's two polls, the question map and the answers poll, at ten times production's mean rates (`routes-polls.txt`), at a base and a head commit on one seed, and a negative control.
The seed is the stack's with the poll fixtures added (`stack.sh seed --polls`, which runs `loadgen seed-polls`); `polls-check.sh` checks the fixtures before each step's window, and `loadgen server-latency` judges each polls step.

```bash
packages/envoy/loadtest/polls-limits.sh "$base" "$head" "$out"
packages/envoy/loadtest/polls-limits.sh "$base" "$head" "$out" --step control --control-src "$head_copy_with_change"
```

Run it from a checkout of the head. `polls-limits.sh --help` lists its steps, files and verdicts.

### Open documents

`loadgen open-docs` holds a whole multiple of a reading of production's peak of open documents on a Dispatch, each with its row's size and sockets, every socket typing.
The binary carries `open-docs-2026-11-30.json` ([Standing inputs](#standing-inputs)), which `loadgen open-docs-day` wrote from a day's access lines.
`loadgen open-docs-series` turns a drive's run into a series of each Dispatch process's memory and the documents open, and `loadgen open-docs-judge` judges it: each process below 80% of its memory limit, the documents at 95% of the target within the warm-up and through the window, no reading missing.
On the cluster copy, `cluster.sh open-docs` runs the drive alone in a Job, `--open-docs M` beside a step or a replay, and the pre-window phase on `loadgen open-docs-lists`' documents.
Each command's `-h` gives its rules, files and fields.

## Replay

Use the [replay manifest](replay-2026-10-26.json) with its matching bundle and seed dump.
The manifest lists part names and digests, not the issue that stores them: search Dispatch for a bundle part's name without its archive suffix, then set `LOADTEST_REPLAY_ISSUE` to that issue's key, and `DISPATCH_URL` and `DISPATCH_TOKEN_FILE` to download its artifacts.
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
It then resets from that template and replays every write of each selected issue within the chosen window, and writes the step tables; the source log holds writes alone, so any reads the replay adds are simulated.

`stack.sh --help` gives the procedure to compare two Dispatch builds with replay, and `replay-get --from-dir` for parts you already have.
After restoring the bundle, inspect the plan without sending load. The following uses the default root if `LOADTEST_ROOT` is unset:

```bash
packages/envoy/loadtest/stack.sh loadgen replay-plan \
  -replay-inputs "${LOADTEST_ROOT:-${TMPDIR:-/tmp}/dispatch-loadtest}/replay/bundle" \
  -replay-rate 0.05
```

For replay in Kubernetes, prepare the same inputs with the cluster script after bringing up the copy. See [Cluster copy](#cluster-copy).

## Cluster copy

Use a dedicated namespace where you may create, inspect and delete the copy's workloads, Jobs, Services, Secrets and volumes.
Check that the namespace quota fits the totals in `cluster/cluster.sh --help` and that the storage class can provision the volumes.
From the worker, provide `kubectl`, `gh`, and read access to the deployment repository. The script's help lists the remaining tools and prebuilt-binary options.
Supply a Dispatch commit that has an image (`cluster.sh --help`), and use the deployment's Postgres major version.
If the commit lacks the stored-order checker, provide its source commit as described in help.

Run the quick profile first:

```bash
packages/envoy/loadtest/cluster/cluster.sh all \
  --namespace "$test_namespace" --storage-class "$storage_class" \
  --dispatch-commit "$dispatch_commit" --pg-major "$pg_major" \
  --production-repo "$deployment_repo" --file-store-no-record "$file_store_why" --profile quick
```

`all` brings up and seeds the copy, runs the series, the soak and, given usable inputs, the replay phases, collects the results and tears the copy down.
Choose the full profile for the longer windows and refinement steps.
The cluster copy uses a runner pod for load and a separate Postgres pod, listener, and three-pod NATS hub.
Postgres gets production's database tier by default (`up --pg-cpu`, `--pg-memory`, on a node of `--pg-compute-class`), and Dispatch production's CPU and the memory `up --dispatch-memory` gives it.
The Postgres claim is `--pg-volume`, or, for a run at a multiple, the source's size (`--source-size-gib`) times `--claim-multiple` with 30% free.
With `up --database cloudsql`, the run's database is one outside the pod, named by `--db-host`, `--db-port`, `--db-instance` and the login Secret `--db-login-secret`; the target guard refuses production's address and any instance outside `--instance-prefix`.
The runner uses credentials made for this copy.

**The migrate step.** `up` first probes Dispatch's image with a Job for `envoy-dispatch migrate`.
For a build that carries `envoy-dispatch migrate`, every start of the copy's Dispatch on a database (`up`, a step's reset, `copy`, `start --reuse-copy`, `redeploy`, `replay-prepare`, and `replay-mix`'s `--fleet` and `--rollback-after-ddl` builds, each probed) and every roll (`rollout`, `replay-mix --rollout-at`) first runs production's migrate Job, `migrate-<deployment>` (`manifests/dispatch-migrate.yaml`); the build's servers start, with `DISPATCH_MIGRATE_STEP=on`, once it completes, and the copy waits for their `/readyz`.
A failed Job stops the command, naming its error; `logs/migrate-<deployment>.log` keeps its log.
A build without the command migrates at boot, and the copy waits for `/healthz`; `up --no-migrate-job` runs no Job, so the servers start on the database as it is.

**The layout.** `up --layout split` runs Dispatch as two Deployments, `dispatch` of the roles `api,rooms` and `dispatch-worker` of `worker`, each with its own replicas, pod size and pool sizes (`--api-replicas`, `--api-cpu`, `--api-memory`, `--api-pools DISPATCH_POOL_SIZE_SHARED=48,...`, and the same `--worker-*` flags), which state.json keeps for every later render.
The Services the load generator calls select only the pods that serve `api`, and each Dispatch pod's cgroup samples name its Deployment.
`--layout all`, the default, is one Deployment of every role; `replay-prepare` and `all` take only that, and `replay-mix` refuses `--fleet` and `--rollback-after-ddl` under `--layout split`.
`--grace-seconds` (default 35) and `--prestop-seconds` (default 5) are each Dispatch pod's grace period and `preStop` wait, production's by default; both at 0 roll without production's shutdown.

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

For a manual replay, use `replay-prepare` then `replay` in place of `seed` and `step`, with the artifact access of [Replay](#replay).
Browser typing, an option of a manual step or replay, needs a copy brought up with `--browsertype-commit`. The reports are under `LOADTEST_CLUSTER_ROOT` on the worker.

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

Stop if `check` reports a mismatch; use `series` in place of `step` for the full grid.
The seed holds the baseline and spec-loop populations, and a later run can adopt a complete one.
The workload runs on the load VM and resets the database and NATS state before each step.
Reports are collected under `LOADTEST_VM_ROOT` on the worker; `down` stops the containers, not the machines or database instance.

## Ten-times run

This workflow separates copying the data, replaying the workload, and judging the run.

**The copy.** A fenced CronJob in the deployment repository writes a dump of production's `dispatch` database to a bucket: one `pg_dump` at one snapshot, with every credential column masked, under a prefix of its own with a manifest of its parts, their order and their SHA-256 sums.
`cluster.sh restore --dump-bucket <bucket> --dump-prefix dumps/<snapshot>/` loads it into the copy's Postgres pod, which has production's Postgres major version and the CPU and memory of production's database tier.
Its Job runs as the ServiceAccount `dispatch-copy-restore` (`--restore-service-account`), the one account of the namespace that may read the bucket, with the dump's prefix alone mounted read-only through the Cloud Storage FUSE CSI driver.
`loadgen restore` there refuses, before it loads anything, a manifest or part that differs from what the manifest names, a snapshot over 24 hours before its start, and an extension the pod's Postgres lacks; it creates the dump's extensions before its tables.
`cluster.sh copy` then multiplies the restored data inside each project by `--multiple`, or by the smallest whole multiple at which every kind of stored item reaches ten times its count in production (`cluster.sh --help` names the count flags), scrubs the text production marks private and renames each private project's key (`copy.json` names each private project by its new key), and ranks the source and the copy.
*copy.json* records the dump, the restore's start, the multiple and its rule, and the copy's ready time. Each replica holds its own copy of its issues' workflow plans and runs.
On a database outside the pod, `--recovery-point` and `--build-start` give `copy` the snapshot and the build's start, and `start --reuse-copy` brings a finished copy up again.
`cluster.sh restore --help`, `cluster.sh copy --help`, `stack.sh loadgen restore -h` and `stack.sh loadgen copy -h` give the flags.

**Where each run goes.** A run is a Job, never a developer's or an issue's pod.
It runs `cluster.sh` in the namespace `dispatch-scratch` as the ServiceAccount `dispatch-scratch-runner`, which holds the copy's rights (`cluster.sh --help`, EndpointSlices too) and no Google identity; only the restore Job reads the dump's bucket.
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
     --ci-backfill-commit "$backfill_commit" --ci-backfill-image "$backfill_image" \
     > "$job_manifest"
   ```

   `replay-mix` drives the mix and, on the copy's Postgres pod, writes the database's CPU into *db-cpu.json* (`loadgen pod-cpu`).
   Its flags add merges (`--merges-per-day`, `--merge-views`, requiring `--github-fake`), signed webhooks (`--webhook-rates`, which `loadgen webhooks` refuses unless they are of its `-mix`'s day), access probes, faults and rolls.
   A `tenfold` of production's data needs `--github-fake`; with it, that run and the pre-window phase need `--webhook-rates` or `--webhook-no-record WHY`; `loadgen webhook-rates -split` needs `-split-why`.
   On `--layout split`, `--background-multiple M`, at most the copy's multiple, adds the pre-window phase; a failed step stops the run and names its error.
   Each step counts covered background work at both window edges (`loadgen background`); excluded, inactive or unmeasured loops appear with reasons.
   With `--github-fake`, `loadgen pr-subscribers` holds the day's peak pull-request subscriptions times the multiple, from before the phase to teardown.
   Outside services have `loadgen` stand-ins: chat, model gateway, embedding, broker, merge window, file store, Legion and identity, each on a sample of the mix's day, 04:00Z to 04:00Z, or, all but Legion's, a missing-day reason (`--<name>-no-record`) and a stated fallback.
   `up --mix`, which `tenfold` gives, and `replay-mix` refuse a sample of another day before making anything; each step's *stand-ins.json* gives timing and served counts.
   People sign in to the copy's Dispatch through `stub-identity` as production's do (`loadtest/signin`); the header form (`DISPATCH_IDENTITY=header:X-Dispatch-User`) stays where no issuer runs, such as the local stack and `vm/vm.sh`.
   Agent requests present the copy's credential of each mix line's caller kind, from `loadgen mix-credentials` (its `-h` names the files), and a mix needing one the run lacks is refused before it starts.
   `cluster.sh replay-mix --help` gives each flag and, under "Output files", each file a step writes.
   The log also holds the copy's Deployments, pods and endpoints as the window starts, and each Deployment's rollout history after a roll.
   **The CI lane** (`cluster/cilane.sh`): results routes read the copy's CI record (none copied) where `ci_lane_serving` is true, else the fake.
   `--ci-lane serve` (`--github-fake`, Postgres pod) or a copy serving as restored switches it as production does (`replay-mix --help`), if Dispatch's `/healthz` names the measured commit.
   A main lacking the spacing hook needs the example's `--ci-backfill-*`: one parent, the `main` parent of the head's last merge, plus the head's hook files; `run-job` (with `git`) checks it for a Job of the head's loadtest image.
   A failed switch (until `--ci-lane serve`), a window mode other than the setup's, or serving with no `ci_check_runs` row stops before load.

3. After the Job ends, read its run ID and time bounds, and run the judge with access to the Job's log: it reassembles and verifies the inputs from the log, reads the database's CPU (*db-cpu.json*, or Cloud Monitoring by `-instance` for a Cloud SQL database) and writes *REPORT.md* and *report.json*; `-floors tenfold` gates the load lines.

   ```bash
   packages/envoy/loadtest/stack.sh loadgen judge -floors tenfold \
     -step "$step_dir" -job "$job_name" -namespace dispatch-scratch \
     -project "$cloud_project" -run "$run_id" -from "$job_start" -to "$job_end"
   ```

   A scheduled run's *summary.json* (`mix.schedule`) and *REPORT.md* (`Schedule`) give each source minute's requests offered, dropped and sent.

   `stack.sh loadgen job-files-fetch -h` fetches the framed files without judging them; `stack.sh loadgen effects -h` gives the write-effects verdict.
   The run's copy and its disk are deleted with the run.

### Runs of the migrate step, the layout, the background work and the roll

These four runs use a seed, not production's data: `tenfold --seed` writes the harness's seed into the copy's Postgres pod in place of the restore (`loadgen seed`, `seed-refs` and `seed-finish`, as `cluster.sh seed` does), then copies it at multiple 1 (`--seed-multiple N` for more) with no private project, the seed's creation time its snapshot; the replayed mix is step 1's.
On a seed, `replay-mix` stages 120 pull requests at the window's start (`loadgen run -attribution-stage 120`); delivery reconcile moves them in one transaction of 120 events on one issue. This needs `--github-fake` and `--merges-per-day`; `loadgen attribution-passes` writes *attribution-passes.json*.
Each run is one in-cluster `run-job` manifest in `dispatch-scratch`, judged as in step 3. The bash array `up_flags` holds step 2's `<up's flags>` without the dump's and `--dispatch-image`, with `--pg-cpu 8 --pg-memory 32Gi --pg-compute-class none`, the file store's flag, `--legion-sample`, `--github-fake sample|0`, its image, and `--webhook-rates` or `--webhook-no-record`.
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

### One history: the results history run

A told history replaces the fake's own heads for each repository it names: `POST /_githubfake/history` with commits and their parents and messages, branches and pull requests.
The fake then answers each read of that repository from it as GitHub would: a comparison of two commits, or of a branch and a commit, from their ancestry (its status, counts, merge base and commits with messages); a pull request and its commits; a commit's pull requests; a commit's message and parents; a branch's tip; and the default branch.
GraphQL answers from it too: `defaultBranchRef`, a pull request's `baseRef` at its base's tip, its `potentialMergeCommit` with that tip as first parent and its head as second, and a commit's `parents`.
A commit no branch reaches is answered too, as GitHub answers a commit of a deleted branch.
A comparison with neither `per_page` nor `page` lists the newest 250 commits, oldest first, with no `Link` header; with either it pages at `per_page` (250 when absent, at most 1,000), as GitHub answered when measured on 399 and 1,599 commits; a pull request's commits page at 30, at most 100.
GraphQL pull requests (`pullRequest` and the open `pullRequests` list) take their title, author, head and base refs and head commit from the history.
In a told repository, a name that is neither a whole sha nor one of its branches is answered as GitHub answers it on cybermonklabs/legion: a comparison naming it, its `git/ref/heads` and its `git/commits` 404 `Not Found`, and the commit and its pull requests 422 `No commit found for SHA: <name>`.
A whole sha the history lacks keeps the fake's own answer: such shas stand for production's commits, which the copy's results and the mix's writes name and the history does not model.
`POST /_githubfake/moves` puts a branch at a commit of the history: a push, a forced push or, with its pull request, a merge; `GET /_githubfake/moves` lists the moves the fake took, with their times.
`POST /_githubfake/rules` arms a rule: it counts the requests of one route class to one repository that name all (or any) of given commits or refs, and may answer the first N of them a status in place of the read; a status with no N is refused, 400.
`GET /_githubfake/counts` gives each rule's counts and every request's dependency of a results answer: CI, a commit's pull requests, the default branch, merge state, commit messages (a pull request's commits, a commit, and a comparison of 100 or more a page, which a comparison with no `per_page` is), on-branch (a comparison with a branch side under 100 a page, and `git/ref/heads`), a fixed-commit comparison, another page of two commits, the App's token path, or other.
A GraphQL query counts by the fields it selects, the first that applies in this order: `ci` (statusCheckRollup, checkSuites, checkRuns, status), `merge_state` (mergeable, mergeStateStatus), `commit_messages` (message, messageHeadline, messageBody), `on_branch` (defaultBranchRef, baseRef, headRef, ref, refs), else `other`.
A fixed-commit comparison (`fixed_comparison`) is `compare/<whole sha>...<whole sha>?per_page=1&page=2` with no other parameter, the one comparison a results read may send; any other comparison of two whole shas under 100 a page counts as `comparison_other_page` (`githubfake.DependencyComparisonOtherPage`).
`GET /_githubfake/ci-made` answers when every head's CI was last made.
`GET /_githubfake/requests?after=<seq>` lists the requests the fake counted after that seq, oldest first, at most 1,000 an answer: each one's seq, time received, class, path, query, dependency, and the repository, commits and pull request numbers it names; ask again after the last seq until it answers none.
It counts no request to itself. `GET /_githubfake/counts` gives the last seq as `last_request`.
`POST /_githubfake/merge-groups` with `{repo, base, number}` makes the commit GitHub's merge queue tests that pull request with (first parent the base's tip, second the pull request's head), holds it as the branch `gh-readonly-queue/<base>/pr-<number>-<base tip>`, moves no other branch, and answers `head_sha`, `head_ref`, `base_sha` and `base_ref`; it refuses a repository with no told history, a pull request the history lacks, and a base that is not the pull request's.
A repository with no told history is answered as before.

`loadgen results-history-plan -heads seeded-heads.json` plans one history from the seeded heads and prints its counts, with no network: it is the run's dry run.
Each issue's heads are fed by events, left to the one-time history fill (one in ten issues, each one the fill reaches, and a fill-class head gets no CI event), or left out of both.
The left-out issues are as many of the copy's own issues with a seeded head as qualify, up to one in twenty — the share rounds to a whole issue, so a plan of 90 issues leaves out at most 4 — and never one with a planned result; in every run the harness writes one more for this (below).
A left-out head is one that neither `envoy-dispatch results-fill` nor the CI lane's backfill reaches, since neither takes a list of heads to skip: it is merged more than 30 days before `loadgen pr-heads` read the copy, or closed unmerged, on an issue that is closed, either more than 30 days before that read or holding no merged pull request, that holds no explicit link, and whose Verification document holds at least one check, since Dispatch takes no new document on a closed issue.
The backfill lists open heads, the former heads of open pull requests and heads merged within 30 days; the fill settles open issues, issues with explicit links, and issues closed in the last 30 days that hold a merged pull request.
`loadgen pr-heads` writes into *seeded-heads.json* the time it read the copy (`read_at`) and each issue's closed time, explicit links and Verification checks (`issues`); the plan's `left_out` holds that rule, the issues it left out, how many qualified and, by reason, why the others did not, and the issue the harness wrote for this run (`written`), which is always one of them, so `results.withheld` is measured even where none of the copy's own qualifies.
The plan holds the commits the window's pushes carry, so a result written before the window at a commit off the branch stays off it until a fed push carries it; it marks the results that sit on commits a later move carries, the ones the judge counts nos and changed answers on.
It also holds merges of open heads, base and default-branch pushes, stale nos, a forced push, a late push fed after the later push to its branch, and the result writes, one of whose pair read the fake refuses once.
The stale nos are 24 issues' `after_merge` results (or none where the window's repository holds fewer than 21 such issues), each written before the window at a commit of its own that holds the issue's merge and that no push carries: the window's push of the default branch then leaves more than 20 stored nos behind, past the intake's 20 reads a push, so Dispatch keeps the rest unread (`read_bound`) and answers them `not_recorded`.
The window reads each stale issue every 5 s, only from when Dispatch's `branch_tips` names that push's tip, until three reads in a row know its answer; the judge reads those reads from that push's `StoredAt` until the next `main` move reaches the fake, reports the later ones, and takes the stored state of the fact just before and just after each read (`branch_commit_reads` and the stored `branch_tips` tip), so a read counts only where both readings agree, and the plan leaves at least 15 minutes between the stale push and the next move.
The forced push's intake comparison, of the branch's old tip and the forced tip, is the one request the fake refuses once (a rule matching both).
`loadgen results-history-feed` tells the fake the history, arms count-only rules on the left-out heads' facts, and writes a Verification document on each issue with a planned result; a left-out issue keeps its own.
It then posts, signed, through the listener's GitHub route: one completed check run per run of each head not left out, with its suite's completed `check_suite` and its `workflow_run` of attempt 1, exactly as the fake answers them (`githubfake.HeadCIOf`); and the fed heads' `pull_request`, `merge_group` and `push` events.
With `-results` it writes the results planned before the window.
`loadgen results-history-window` runs the window's steps at their offsets and retries the refused write after its `Retry-After`; with `-pg-file` it polls `branch_tips` after each move until it names the move's tip.
It reads the results routes of four classes of issue, each read named in its User-Agent: complete issues, the stale nos, issues a move put a result commit on a branch for, and at most 10 left-out issues, read one at a time, each with the matches of its watches while it was in flight.
The moves the plan judges (Verification v29's "No move of the default branch reuses a stored no at the old tip") come in two parts. Every `main` move but the late push has a result of its own, on an issue with a merged pull request, at a commit that move brings and that holds that merge, written before the move and answered no (`other_commit`) before it; from the move's `StoredAt` until the next `main` move reaches the fake, the window reads that result on both routes, and a read that starts after `StoredAt` and answers the commit off the branch fails the line. The one branch basis the server builds comes from the default branch alone (`internal/dispatch/api/results_merge.go:190-194`, `results_comparison.go:444`), so a side base's move can carry no basis of its own: the plan moves a non-default base only where it can place v29's result (the base has a merged pull request on an issue that can carry an `after_merge` result, and the push brings a commit after that merge that no planned move carries to `main`), lists the others with the reason (`side_bases_not_moved`), and adds the synthetic base `loadgen-side-1` where no seeded base qualifies. v29 asks for at least one such result, not a push of every base.
The late push is excluded from that rule, since `late[1]` is stored first and a correct build never stores `late[0]`'s tip; its own gated control, `results.moves.late_push`, reads the intake's comparison for it in the fake's request log, `branch_tips` still naming `late[1]`, and the planned result on `late[0]`'s commit answering as `main`'s capture does.
`loadgen results-history-capture -label before|head|main` reads both routes of every issue of a seeded head that the plan captures (`results-history-plan -capture`, 0 by default: every one, the event-fed and filled issues and each issue with a whole head among them) and keeps the part of each answer that its merge-hold, on-branch, commit-message and CI answers decide; a 200 that is no results answer is kept as that route's `parse_error`, apart from a status, and a non-200 or a timeout (status 0) keeps its status.
Its first `-serial` reads (200 by default) run one at a time, each between two quiet spans of one length (the read before's, at least 250 ms) with no read in flight; the record keeps each read's span and brackets as sequence numbers of the fake's request log and the log's rows over them, and the rest run `-concurrency` at a time, which the run sets to 8.
A request of the fake is charged to such a read only when it names the read issue's commits or pull request numbers and no request naming them appears in either bracket; a read with one in a bracket is ambiguous, counted and reported, and more than one serial read in ten ambiguous leaves the per-dependency lines unmeasured. The quiet brackets are a sample of what the read sent, not proof of the caller.
The census (`results.get.comparison_census`) ties the window's GETs to the log instead: for each GET whose access line reports `k` comparison calls, the log must hold `k` fixed-shape compares (`per_page=1&page=2`, the two whole shas of a pair of that issue) in the GET's span widened by a tolerance of 1 s each side; more than `k` is reported, fewer fails, a row eligible for two GETs makes both ambiguous, and more than one claiming GET in ten ambiguous leaves the census unmeasured. The skew between the fake's clock and Dispatch's is measured once a run and reported, and a skew above the tolerance leaves the census unmeasured.
Two limits stand apart. A request that names no issue (a repository or token read, a hook delivery) can be tied to no GET, so for those Dispatch's own `github_calls` on each GET is the only measure. And a whole sha the history lacks keeps the fake's old answer, which is not always `behind`, so for an off-plan commit the fake is no independent oracle: the main-equality line can only show that both builds agree with it.
Each command's `-h` gives its flags.

On the cluster copy, `cluster.sh replay-mix --results-history` (and `tenfold`) runs these beside the replay.
Before the window: beside the CI lane's setup, before the stand-ins and the pull request subscribers start, the copy's listener rolls to `ENVOY_GITHUB_BODIES=on`, so each `pull_request`, `pull_request_review` and `push` envelope it publishes carries GitHub's body (unset, the listener sends none, and a build that reads the bodies finds none); *results-history-listener.json* records the setting before (null where unset), the value set and when, and the run puts the setting before back once the window's jobs have stopped, and on its way out when a step stops it, recording the restore or why it could not.
Then, before the fill and before the run's own load, `loadgen results-history-written` writes this run's left-out issue straight into the copy's Postgres (*results-history-written.json*): a closed issue with `closed_at` more than 30 days old, no explicit link, a Verification document whose `after_merge` and `before_merge` checks hold one carrying `ci_check`, and one merged `pull_request_heads` row whose `merged_at` is more than 30 days old and whose `checked_at` and `attribution_rule` are current, so the delivery reconcile skips it; it has no CI row, no check row and no unread row, and the plan places its head and merge long ago in the history with a filler commit after them.
v29 asks for that issue in every run, beside the copy's own left-out ones; a run that cannot write it fails `results.withheld`, naming why.
Then the plan (which takes that record as `-written`), the feed, the one-time history fill, the results before the window and the `before` capture.
The manifest `up` renders keeps production's listener settings; the run sets this one on the Deployment and waits for its roll, as the CI lane's switch sets its own.
In the window: the window driver beside `loadgen run`. After it: the `head` capture, and, with `--results-history-main-commit` and `--results-history-main-image`, `main`'s build on the same store and fake for the `main` capture.
`--results-fill before-window|at-minute:<m>|off` places `envoy-dispatch results-fill`, run once from the image under test in a Dispatch pod as an operator runs it: before the window (the default with `--results-history`), started at minute `m` of the judged window, so the sends it makes from then until the window ends fall inside the judged hour (the run waits for it after the window, which moves no send into the hour; its record says when it ended), or not at all.
It also runs alone, beside any replay on a copy with `--github-fake` and its own Postgres pod (outside the pod, Dispatch's command builds its database address, so an exec'd command has none); *results-history-fill.json* records its placement, its start (stamped once a Dispatch pod was found to run it in, so a fill that never started records none), end, exit and last line, or that the build has no such command, and the judge reads it alone for `results.fill` and `results.sends.*`. With `--results-fill` and no `--results-history` that record and its log *results-history-fill.log* are the step's only results-history files.
`--results-history` needs `--github-fake` and refuses `--merges-per-day`, whose merges move the fake's history with no push event.
`loadgen webhooks -history-plan` sends a push the day's deliveries make to the default branch of a repository the history models to `loadgen-base` instead, so no made-up commit moves a modelled branch.
For a modelled repository it builds each `pull_request` and `merge_group` delivery from the told history instead of making one up: the `closed` action draws a merged or closed pull request of the history and carries its merge, every other action an open one, each body carries the history's head sha, head and base refs, title and author, and a merge group carries the commit the fake makes on the base's tip at that moment (`POST /_githubfake/merge-groups`), so Part 1's intake records a tip the history holds.
It names no left-out head; *webhooks.json* counts the heads no delivery names (`history_left_out_heads`) and the redirected pushes (`base_pushes_redirected`).
`results-load.sh --results-history [--main-dispatch BINARY] [--results-fill PLACEMENT]` runs the same phases on one machine, its listener with `ENVOY_GITHUB_BODIES=on` too, its capture's first 200 reads one at a time between quiet brackets.

Verification's negative controls run the same command on another build, or with a switch:

| Control | Build or switch | The line it fails |
| --- | --- | --- |
| The results read answers `unread` for each CI check of a whole head | a control branch's `envoy` image (`image-candidate-build.yaml`) | `results.answers.ci_unread_whole_heads` |
| The results read's non-CI GitHub requests come back, its whole-handler `results` tag kept | a control branch's image | `results.complete_reads.github_calls`, `results.get.non_comparison_sends`, `results.get.sends.<dependency>` |
| The results route's CI read comes back | the branch `control/INFRA-3663-ci-read-reverted`, Part 1's head with the results route's event-mode CI check off, imaged like the head | `results.get.sends.ci`, `results.get.non_comparison_sends`, and `results.withheld`'s check-runs watch on the written issue's head, which the judge reports by name |
| No one-time history fill | `--results-fill off` | `results.answers.differ_from_main` |
| The result write reads no pair | a control branch's image | `results.answers.differ_from_main` |
| A refused pair read at a result write records the result unread | a control branch's image | `results.refused_write`, `results.answers.differ_from_main` |

Leaving out `--ci-lane serve` does not make the CI-read control: on a copy whose CI lane is restored serving, the run switches the lane to serving all the same (`ci_lane.mode` reads serving), so the results route still reads the stored CI record.
The control is the reverting build named above.
Every gated line of the results family names Verification v29's `c-results-load` and the passage it judges in its reason.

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
| `results.p95`, `results.p99`, `results.5xx_rate` | At most 0.3 s, 1 s and 1 answer in 1,000 a 5xx over the results family (`GET /api/v1/issues/{key}/results` and `GET /api/v2/issues/{key}/checks` together), gated; unmeasured under 1,000 requests; each route's p95 and p99 are reported. |
| `results.route.<method> <pattern>.p95`, `.p99`, `.5xx_rate` | Under the `results_history` part, each results route alone at most 0.3 s, 1 s and 1 answer in 1,000 a 5xx, gated, also with no results route in the mix; unmeasured with no request of the route in the window. |
| `results.github_requests_per_read` | At most 0 GitHub calls a results read, from Dispatch's GitHub call counter under the caller kind `results`, gated, in a run that names the fake; reported under the `results_history` part, where a GET may send a required comparison of two fixed commits. A step that holds only *results-history-fill.json* keeps it gated. |
| `results.history.<count>` | The results history's counts, reported: `seeded_heads`, `whole_heads`, `runs`, `events`, `fill_heads`, `left_out_issues` and `left_out_written` (the issues the harness writes for the run, counted apart) from the plan and the feed; `branch_moves` (the moves the fake took), `late_pushes` and `side_bases_not_moved`; `results_recorded` and `results_on_fed_and_filled` (writes whose last try was recorded); `nos_before_moves` (results the plan put on commits a window move carries that the before capture answers `other_commit`) and `answers_moves_changed` (those of them the head capture answers `at_basis`); `refused_reads` and `refused_retries` (each refusal rule's refusals, and its matches after one: the forced push's rule names the intake's own pair, its old tip and the forced tip). |
| `results.history.counts` | At least 1 of each of the seeded heads, whole heads, results on fed and filled heads, nos before the moves and answers the moves changed, gated; a 0, or a carried result whose write was not recorded, leaves it unmeasured: the run does not count. |
| `results.complete_reads.v1`, `.v2` | At least 1 complete-evidence read of each route answered 200, gated. A read of a filled issue counts only after the fill ended. |
| `results.complete_reads.github_calls`, `.not_known` | At most 0: the `github_calls` of the complete-evidence reads' access lines, and their answers' not-known items, gated; the first unmeasured unless every complete-evidence read has an access line with `github_calls`. |
| `results.get.non_comparison_sends` | At most 0: over every results GET access line of the build under test, `github_calls` less `github_comparison_calls` (0 where the line has none), and the requests of the fake's log charged to a serial capture read — those naming the read issue's commits or pull request numbers in the read's span and in neither of its quiet brackets — other than `compare/<sha>...<sha>?per_page=1&page=2` between two full shas (`githubfake.DependencyFixedComparison`) or the App's token. Gated; unmeasured with no such line, with lines that write no `github_calls`, or where more than one serial read in ten is ambiguous (a request naming the read issue sits in a bracket). |
| `results.get.sends.<dependency>` | At most 0 requests for CI, a commit's pull requests, a default branch, merge state, commit messages or whether a commit is on a branch (`githubfake.Dependency*`), charged to the head capture's serial reads as above, whatever `github_calls` Dispatch wrote. Gated; unmeasured on the same ambiguous share. |
| `results.get.comparison_census` | At most 0 window GETs whose access line claims `k` comparison calls and whose span, widened by the stated tolerance of 1 s each side, holds fewer than `k` unambiguous fixed-shape compares of a pair of that issue in the fake's request log; more than `k` is reported, not failed. Gated; unmeasured above a tenth of the claiming GETs ambiguous (a log row eligible for two GETs), and above the tolerance of the run-wide skew between the fake's clock and Dispatch's, which the run measures once and reports. |
| `results.answers.ci_unread_whole_heads` | At most 0 of the plan's expected subjects whose CI reads `unread`, on either route. A whole head enters the expected subjects when its pull request links an issue whose Verification document holds a check carrying `ci_check`; the subject is (issue, that check's block id, repository, head sha). A whole head with no linked issue, or whose document has no such check, is excluded, counted and named (`ci_subjects_excluded`, with the reason). Gated; each route of the head capture must hold each expected subject, and a missing one leaves the line unmeasured, counted and named. |
| `results.answers.differ_from_main` | At most 0 answers that differ, over the plan's fed and filled issues and both routes, between the head capture and main's. Each issue and route needs a 200 with a parseable body in both captures: a missing issue, a missing route key, a non-200 (a 503, or status 0 for a timeout) or a `parse_error` in either capture is missing evidence, counted and named, and the line is unmeasured while any is missing, so two failed answers are never compared. Gated; unmeasured without the main capture. |
| `results.stale_no` | At most 0 breaches: each stale read comes after `branch_tips` named the push's tip that leaves the stale nos behind and has `github_calls` 0; each answers a stale result `unknown` with reason `not_recorded` until it turns known, and then as the fake's tip at the read's time says (`at_basis` where it holds the commit and the commit holds the basis's merge, else `other_commit`), never unknown again; at least one answers it not known, and each turns known. Gated; unmeasured with no stale read or no stored tip. |
| `results.withheld` | At most 0 breaches: each answer of the written left-out issue that needs a missing fact is not known with its cause (the cause line `dispatch: a results read could not learn a fact its answer rests on`, carrying its access line's `log_id` and naming a commit of that head); every read of a left-out issue sends 0; no watch of a withheld fact matched since it was armed (`commit_pulls` of the head, `pulls/{n}` and the head's check runs, window-wide); and no `failed_by` in the head capture's *results-history-unread-head.json* names a results GET's `log_id`. The left-out heads are heads merged over 30 days before `loadgen pr-heads` read the copy or closed unmerged, on issues closed over 30 days before that read or holding no merged pull request, with no explicit link and with a Verification document holding at least one check: neither `envoy-dispatch results-fill` (open issues, issues with explicit links, and issues closed in the last 30 days that hold a merged pull request) nor the CI lane's backfill (open heads, former heads of open pull requests, and heads merged within 30 days) nor the delivery reconcile (`leftOutRefusals`: a head whose `checked_at` is null or whose `attribution_rule` is below the build's version) reaches them, and no other issue, push or merge of the run names their commits. Gated; it fails a run that could not write its own left-out issue, naming why, and is unmeasured where no head qualifies (naming the plan's rule and the issues each condition refused), where the record is not the head's or misses one of the five homes of unread facts, or where the fake reports no count of a watch. |
| `results.refused_write` | At most 0 breaches: the refused write's first try answered 503 `GITHUB_UNREADABLE` with a `Retry-After`, the fake refused its planned pair read once, a later try recorded it, and its result stands on both routes in both the head capture and main's as in main's. Gated. |
| `results.moves.no_reused` | At most 0 results standing `other_commit` in a window read made after the fake's tip at the read's time was stored (`stored_at`, when `branch_tips` first named it) whose commit that tip holds and that hold the basis's merge commit. Gated; unmeasured where a move `branch_tips` never named was not passed by a later stored move on its branch, or where a stored move has no read made while it was the fake's tip. |
| `results.moves.late_push` | At most 0 breaches of the late push's own control: the intake's comparison for it in the fake's request log after its delivery, `branch_tips` still naming the later push's tip after that delivery, and the planned result on the late push's commit answering as `main`'s capture does. Gated; a missing observation leaves it unmeasured. |
| `results.moves.side_base` | At most 0 designated reads of the result at a side base's commit that change to `at_basis` while `main`'s reference is unchanged, and at most 0 side moves whose own result the window never read after Dispatch stored the new tip. Gated; unmeasured with no stored side tip or no read after it. |
| `results.fill` | The history fill's placement, exit and last line (*results-history-fill.json*), gated: it fails a fill that exited non-zero, never started, or, placed at a minute, ended after the window; a fill turned off passes; a build without the fill is unmeasured. |
| `results.sends.<caller>` | Reported: `result_writes`, the `github_calls` of the window's result writes' access lines (`POST` of either results route); and the window's `envoy_dispatch_github_requests_total` of the callers `webhook_intake` (`intake`), `results` (`get_comparisons`), `results_history_fill` (`fill`) and `results_repair` (`repair`). |
| `github.<installation>.<core\|graphql>.calls_per_hour`, `.busiest_hour`, `.f349`; `github.app.calls_per_hour` | At most 50% of the installation's hourly limit, gated; the busiest hour at most 80%, gated for a window of one hour and reported for any other; at most 40% (f349), reported; the App's own calls an hour, reported with no limit. |
| `github.fake.unhandled` | At most 0 requests the counted fake process answered 501 since it started, not just in the window. Gated in a run that names the fake; unmeasured without its counts at both window ends. |
| `copy.snapshot_to_build_hours`, `run.ready_to_start_hours` | At most 24 h from snapshot to build start and from copy ready to run start, gated under `-floors tenfold`. |
| `load.rate_multiple` | At least the kept mix's multiple at which the busiest hour of the lines the replay offers reaches 3,340 requests a second, rounded up to one decimal (`loadgen replay-plan -source mix` prints it as `tenfold`), gated under `-floors tenfold`. |
| `load.peak_offered_rps`, `load.day_rps`, `load.live_sessions` | At least 3,340 requests/s over the measured hour, 1,819/s over the day, and 22,890 mix sessions: the listener's `envoy_active_sessions` less `pr-subscribers` sessions. Gated under `-floors tenfold`; sessions unmeasured if either count is missing. |
| `load.sent_over_offered`, `load.live_sessions_over_scheduled` | At least 0.95 of the schedule sent, and at least 0.95 of the scheduled live sessions held, gated under `-floors tenfold`. |
| `db.cpu.p95_1m`, `db.cpu.max_1m` | The database's CPU over its limit in 1-minute means, p95 at most 0.65 and the highest at most 0.85, from *db-cpu.json* (the Postgres pod's samples) or *cloudsql-cpu.json* (Cloud Monitoring, for a database outside the pod), gated; unmeasured with no CPU file, no sample, or samples of under 90% of the window's minutes. |
| `deploy.write.p95`, `deploy.write.p99` | At most 0.5 s and 2 s over `POST /api/v1/deploys` and `POST /api/v2/deploys` together, gated; unmeasured under 100 writes. |
| `deploy.open_checks.ratio` | The copy's open issues with a live production or graph result over the source's, at least the copy's multiple, gated. |
| `deploy.lock_wait.max` | At most 2 s: the larger of consecutive sampled waits and `pg_locks.waitstart` age. Gated; unmeasured if over 5% of reads failed, the interval is unknown, or adding one interval could cross the limit. |
| `hub.dirty_age.p99`, `hub.recompute.p95`, `hub.recompute.p99` | At most 3 s, 0.3 s and 1 s, from the live hub's dirty-age and recompute series, gated; each unmeasured under 100 observations. The recompute series leaves out the hub's expiry of a view, which sends it with no recompute. |
| `hub.merges.unacked` | At most 0 refused, failed or unacknowledged envelopes, including merges the fake refused; a pending envelope gets one minute after the last merge. Gated; unmeasured if the driver made no envelope. |
| `hub.views`, `hub.github_requests_per_changed_head` | The delivery views the run opened (`-merge-views`), with how many a snapshot answered; and the requests the fake answered in the window over the merges published, unmeasured without the fake's counts at both ends of the window or with no merge; both reported. |
| `pods.restarts` | At most 0 container restarts over the window, gated. A restart seen fails; else a missing or unread listing is unmeasured, as is a pod gone before the end listing unless *pods-window-deleted.json*, a complete watch from the start listing's resourceVersion, holds its DELETED event, same UID, in the window. |
| `nats.store.<pod>.peak` | Each hub pod's peak use of its claim in GiB, at most the store watch's 80% stop line, reported, in a run that declares `hub_store`. |
| `delivery.attribution_pass` (`.largest_lane`, `.send_p50`, `.commit_to_last_ack`) | On a seed: staged window passes against 110 events; largest lane against 100. Send p50 uses the window histogram. Max commit-to-ack needs stamped batch evidence for every pass event, with each batch maximum in that pass; incomplete evidence is unmeasured. Reported. |
| `bus.stream` | The bus stream's `allow_batched` (set by `up --bus-allow-batched` or as made), `allow_atomic` and `dispatch.stream-generation`, or absent. Reported. |
| `ci_lane.mode` | The CI lane's mode at the window, whether and why the run switched it, and its backfill's start, end, heads written (its value), spacing, fake core limit, build, head and pod. Reported; a mode the setup did not choose fails, gated; unmeasured without *ci-lane.json*. |
| `effects.lost`, `effects.doubled`, `effects.number_gaps`, `effects.cross_project_cycles`, `effects.out_of_order`, `effects.missed_frames` | Each acknowledged write stored once, dense issue numbers, no cross-project cycle, and complete ordered subscriber frames: at most 0, gated (`loadgen effects -h`). Missing evidence is unmeasured; the cycle line is reported when no link was created. |
| `probe.<family>.leaks` | At most 0 forbidden items, counts, ranks or events per family, gated. No read, failed control or unread count/rank is unmeasured; sockets also need both probe writes answered 2xx. |
| `standin.<key>.served` | Each stand-in the run started passes when alive at the window's start and end, with at least one answer and no refusal, abandoned call or failed publish; otherwise, or with a sample not of the mix's day, it is unmeasured. Gated. |
| `part.<name>` | A part the run ran whose file has no line of its own, unmeasured where that file is missing or unread, gated. |
| `background.<loop>.base`, `background.<loop>.start_deviation`, `background.<loop>.start_share` | With the pre-window phase and a base (`--background-base`, or at M 1 the run's own start), for each gated loop: a base of at least 20 in its unit (Legion facts: pending events plus workflow-stale issues), and start ÷ (M × base) within 0.1 of 1, or at least 0.9 for the compaction sweep, whose lower side alone is gated. Gated; a missing count or a base of another T or CI lane mode leaves the lines unmeasured, and a zero base the start line. A loop the run's CI lane mode stops has no line. |
| `background.pod.<pod>.stop_after_last_write`, `background.pods.latest_stop_apart` | Each pod step 4 stopped, gone at most 120 s after the phase's last write (the server's compaction tail), and the base run's and this run's latest stops at most 60 s apart, gated. |

The deploy lines appear when the mix holds a deploy write, and the hub lines for a run with *merges.json*.
The `results.history.*`, `results.complete_reads.*`, `results.get.*`, `results.answers.*`, `results.stale_no`, `results.withheld`, `results.refused_write` and `results.moves.no_reused` lines appear for a step that holds *results-history-plan.json* or declares `results_history`, and `results.fill` and `results.sends.*` also for a step that holds only *results-history-fill.json*; they read the plan, *results-history-feed.json*, *-window.json*, *-fill.json*, the head capture's *results-history-unread-head.json*, the captures *results-history-answers-{before,head,main}.json* (`loadgen results-history-capture -h`), and the access lines of *final-metrics-\*.log* and *results-history-dispatch-\*.log* but *results-history-dispatch-main.log*.
A missing or unread file of a declared part makes its lines unmeasured. `summary.json` names `probe`, `github_fake`, `merges` and `effects` from run flags; `-step-parts` declares `pod_restarts`, `pg_statements`, `hub_store`, `pr_subscribers`, `layout`, `rollout`, `background`, `phase`, `webhooks`, `stand_ins`, `attribution`, `bus_stream`, `ci_lane` and `results_history`.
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
| browsertype, natsmem | `go run ./browsertype --help`, `go run ./natsmem -h` |
| cmd/webhook-corpus | `go run ./cmd/webhook-corpus -h`, `mix -h` and `scan -h` for its two subcommands; [its README](cmd/webhook-corpus/README.md) gives their flags, inputs and exit statuses. |
| stack.sh, run-step.sh, run-series.sh, restart-step.sh, polls-limits.sh, polls-check.sh, results-load.sh | `./<script> --help`, as `./stack.sh --help` |
| cluster/cluster.sh, cluster/render-nats.sh, vm/vm.sh, vm/sample.sh | `<path> --help`, as `cluster/cluster.sh --help` |
| [common.sh](common.sh) | Sourced, not executable: shared setup, locking, CPU checks and step-window helpers. |
| [replay.sh](replay.sh) | Sourced, not executable: replay helpers, whose entry points `./stack.sh --help` lists. |

## Standing inputs

| Input | Purpose |
| --- | --- |
| [Baseline routes](routes-2026-10-26-1719Z.txt) | Weighted routes for the synthetic GET workload. |
| [Spec-loop routes](routes-spec-loop-2026-11-03.txt) and [sensitivity routes](routes-spec-loop-sensitivity-2026-11-07.txt) | The loop's request mix and a variant using cheaper reads in place of meaning search. |
| [Polls routes](routes-polls.txt) | The question map and the answers poll at ten times production's mean rates, for the polls run. |
| [Open-documents reading](open-docs-2026-11-30.json) | Production's peak of open documents on the file's day, each document's size and sockets, which `loadgen open-docs` holds by default. |
| [Broker calls](broker-calls-2026-11-30.json) | Production Dispatch's request lines of the file's day from each route that calls the secrets broker, counted by status, and the requests of a broker token's callers, with the commands that read them; numbers only. |
| [Replay manifest](replay-2026-10-26.json) | Names and digests for the replay bundle and seed dump. |
| [Replay residual](cluster/replay-residual.md) | Differences between the captured workload and what the cluster replay reproduces. |
| [Outage buckets](outage-2026-10-26-buckets.csv) | Reference input for comparing code-path counts. |
| [Pull request subscriptions](pr-subscriptions-2026-11-30.json) | Production's peak of pull requests a session subscribed to on the file's day, which `loadgen pr-subscribers` holds. |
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

- Workloads on a stub embedder, as the local stack's, do not measure production's embedding service.

- Never use the load generator on production.
  An explicitly supplied foreign test stack does not get the local reset or process sampling.
  Commit-derived measurements need the [commit trigger](commit-trigger.sql), and commit-to-delivery and the editors' durable latency also `track_commit_timestamp`; without them the Hold check reads judgments 2 and 3 `UNKNOWN`, or `FAIL` on failing delivery limits, never `PASS`.

## Tests

Run the tests from `packages/envoy`, as CI does.
The cluster and VM tests run one part at a time; `--parts` lists them.
Each part of a `cluster_parts*.bzl` list, which `cluster_part_lists.bzl` registers, is a one-shard Bazel target, `cluster_<part>_test`.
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
