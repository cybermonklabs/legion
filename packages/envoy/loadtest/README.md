# Dispatch load test

This harness drives Dispatch and Envoy APIs, notifications, dashboard streams and document editing on an isolated stack.

| Workflow | Use it to |
| --- | --- |
| [Local stack](#local-stack) | Compare builds or isolate failures on one Linux machine. |
| [Polls run](#polls-run) | Judge question-map and answers-poll latency at base/head commits. |
| [Open documents](#open-documents) | Hold a multiple of peak open documents and judge memory. |
| [Replay](#replay) | Replay captured writes on a restored seed. |
| [Cluster copy](#cluster-copy) | Run a series, soak or replay on an isolated Kubernetes copy. |
| [VM deployment](#vm-deployment) | Drive the spec-loop on dedicated VMs and their database. |
| [Ten-times run](#ten-times-run) | Replay a saved mix at ten times on multiplied data. |
| [Results check](#the-github-fake-and-the-results-check) | Judge results reads and GitHub calls locally or at ten times. |
| [Lists and issue list](LISTS.md) | Judge the lists' and the issue list's read limits. |

[Command help](#command-help) gives each command's flags, defaults, environment variables and output fields.

## Requirements

- Use quiet Linux for local runs: samplers read Linux process and cgroup data.

- Install the Go toolchain, `jq`, `curl`, `flock` and GNU `find` 4.9 or later. `stack.sh setup` builds the binaries and `nats-server`; `stack.sh loadgen` builds nothing.

- Install PostgreSQL 18 with `postgres`, `initdb`, `pg_config`, `psql`, `pg_dump`, `pg_restore`, `vector`, `btree_gin` and `pg_textsearch` 1.5.1. `LOADTEST_PG_BINDIR` overrides `/usr/lib/postgresql/18/bin`. The stack installs none and needs no Docker, Python or `uv`.

- Install `taskset` for enforced CPU masks and `git` to build another commit.

- Allow disk for binaries, Postgres templates, reports, logs and profiles under `LOADTEST_ROOT` (default: `dispatch-loadtest` under `TMPDIR`).

- Use one run at a time per `LOADTEST_ROOT` and the same root for every command of one local comparison.

Run examples from the repo root against **isolated test deployments**; never use the load generator on production. Give credentials through help's file inputs, never command arguments.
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

For comparisons, fix generator, seed, mix and limits. Build and seed from this checkout; use `LOADTEST_DISPATCH_SRC` for the baseline:

```bash
packages/envoy/loadtest/stack.sh setup
packages/envoy/loadtest/stack.sh start
packages/envoy/loadtest/stack.sh seed
LOADTEST_DISPATCH_SRC="$baseline_checkout" packages/envoy/loadtest/run-step.sh before \
  --events 4 --sessions 400 --requests 60
packages/envoy/loadtest/run-step.sh after --events 4 --sessions 400 --requests 60
packages/envoy/loadtest/stack.sh stop
```

Both builds must open the seed. Missing migrations refuse it; newer builds can migrate or backfill each restored copy.
Interleave at least five runs per build on one quiet machine and compare medians.

`run-step.sh --help` gives the schedule, restart and `--before-window` options; `restart-step.sh` restarts the listener.

### Read a step

Start with the step's *TABLES.md* in `LOADTEST_ROOT`'s runs directory; use summaries, logs and profiles to explain changes.
A step without a measurement window has an adjacent *.not-run.json*. A *set aside* step kept or recorded no valid schedule and proves neither pass nor fail.

`loadgen server-latency` judges each route's server time in *dispatch.log*: p95 ≤ 300 ms, p99 ≤ 1,000 ms, 5xx share ≤ 1/1,000. With *summary.json*, it judges listed routes' 200s against their schedule.

### Conditional reads and server cost

Use `--route-mix routes-conditional.txt` on both comparison builds: baseline GETs plus GET-IF events/comments.
Route lines accept `<weight> <caller> <identity> <GET|GET-IF> <path>` and [LISTS.md](LISTS.md)'s forms.
GET-IF retains each reader/URL's ETag, primes twice before load (*conditional-prime.json*) and tolerates validated 304s; plain GET sends no validator.
`stack.sh loadgen route-cost --step "$step_dir"` then writes *route-cost.json*: seven reads' server p95 and status counts over `[window_start, window_end)`.
Missing warm rows fail; no latency gate is added. `loadgen route-cost -h` gives selection and refusals; [fixtures](testdata/route-cost/README.md) record expectations.

### Editors and the hold check

`run-step.sh --editors N` adds browser editors: Yjs peers on the document websocket, each typing into one of the first `--editor-docs` seeded specs.
They dial before the warm-up; the step waits up to 2 min for every editor to sync, as an unsynced one sends nothing.
An editor whose connection ends reconnects 1 s later with a new document copy and drops edits the room had not stored; a marker whose room closed with 4412 before storing it is lost, not resent.
Every 50th update is a marker; its durable latency runs from send to the commit (not the WAL flush) of the transaction storing its `doc_updates` row, read (`durable_probe.go`) from the copy [commit-trigger.sql](commit-trigger.sql)'s trigger inserts in that transaction, since Dispatch rewrites the row in place.
`stack.sh seed`, step resets and `cluster.sh` resets install the trigger, one small insert in each marker's transaction; without it or `track_commit_timestamp = on` the probe does not start, and `editors.durable_note` says which. Off the local stack the latency needs `loadgen` and Postgres on one clock.
*summary.json* gives each marker's relay latency less its durable latency (`editors.delivery_over_store_ms`, over `editors.paired_markers`; below 0, delivery before commit), each marker found and delivered or not (`editors.marker_deliveries`), and edits read that the store never held (`editors.markers_delivered_not_found`).
*TABLES.md*'s Store wait parts table reads `dispatch_rooms.hold_ms` where served; its Hold check judges each editor step on the hold's own part, delivery beyond the store and delivery with the longest store wait (`hold_check.go`); `loadgen tables -h` gives limits and floors.

### Polls run

`polls-limits.sh` measures the question map and answers poll at ten times production's mean rates (`routes-polls.txt`), at base and head commits on one seed, plus a negative control.
The seed adds poll fixtures to the stack's (`stack.sh seed --polls`, running `loadgen seed-polls`); `polls-check.sh` checks them before each step's window, and `loadgen server-latency` judges each polls step.

```bash
packages/envoy/loadtest/polls-limits.sh "$base" "$head" "$out"
packages/envoy/loadtest/polls-limits.sh "$base" "$head" "$out" --step control --control-src "$head_copy_with_change"
```

Run it from the head's checkout; `polls-limits.sh --help` lists steps, files and verdicts.

### Open documents

`loadgen open-docs` holds a multiple of production's peak open documents on Dispatch, each with its row's size and typing sockets.
It carries `open-docs-2026-11-30.json` ([Standing inputs](#standing-inputs), from `loadgen open-docs-day`).
`loadgen open-docs-series` records Dispatch memory and open documents; `loadgen open-docs-judge` requires each process below 80% memory and documents at least 95% of target from warm-up through the window, with no missing reading.
On the cluster copy, `cluster.sh open-docs`, `--open-docs M` and the pre-window phase (`loadgen open-docs-lists`) use the binary's reading; `cluster.sh` reads rows and bands from `loadgen open-docs-reading`.

## Replay

Use the [replay manifest](replay-2026-10-26.json), matching bundle and seed dump.
Search Dispatch for a manifest part's name without its archive suffix; set `LOADTEST_REPLAY_ISSUE` to its issue, and `DISPATCH_URL` and `DISPATCH_TOKEN_FILE` for downloads.
Replay sends writes only to the local stack. Run one replay step, not a series:

```bash
export LOADTEST_REPLAY_ISSUE DISPATCH_URL DISPATCH_TOKEN_FILE
packages/envoy/loadtest/run-step.sh replay-sample --replay --rate 0.05
packages/envoy/loadtest/stack.sh stop
```

The step builds and starts the stack, verifies and restores the inputs, and prepares a template for the Dispatch build under test.
It prepares only the seed dump whose SHA-256 `loadgen replay-creator-sql` accepts, giving its project creation to `person-seed` before the first migration, and reuses only a template whose record holds that preparation (`fixture_preparation`).
On the cluster copy, `replay-prepare` does the same; each replay step keeps *replay-prepared.json*, whose changed-event count the report prints, else *Unrecorded*.
It then resets from that template, replays every write of each selected issue in the chosen window and writes the step tables; the source log holds only writes, so any reads the replay adds are simulated.

`stack.sh --help` gives the procedure to compare two Dispatch builds with replay, and `replay-get --from-dir` for parts you have.
After restoring the bundle, inspect the plan without sending load:

```bash
packages/envoy/loadtest/stack.sh loadgen replay-plan \
  -replay-inputs "${LOADTEST_ROOT:-${TMPDIR:-/tmp}/dispatch-loadtest}/replay/bundle" \
  -replay-rate 0.05
```

## Cluster copy

Use a dedicated namespace with permission to manage the copy's workloads, Jobs, Services, Secrets and volumes.
Before it creates anything, `up` reads the namespace's ResourceQuotas and refuses the run's new claims when they do not fit the `requests.storage` room left, naming each claim and the quota's numbers (`cluster/cluster.sh --help`).
The worker needs `kubectl`, `gh` and read access to the deployment repo; help lists other tools and prebuilt binaries.
Use a Dispatch commit with an image and production's Postgres major, and a stored-order checker commit if that build lacks one.

Run the quick profile first:

```bash
packages/envoy/loadtest/cluster/cluster.sh all \
  --namespace "$test_namespace" --storage-class "$storage_class" \
  --dispatch-commit "$dispatch_commit" --pg-major "$pg_major" \
  --production-repo "$deployment_repo" --file-store-no-record "$file_store_why" \
  --chat-no-record "$chat_why" --gateway-no-record "$gateway_why" \
  --broker-no-record "$broker_why" --identity-no-record "$identity_why" --profile quick
```

`all` seeds the copy, runs the selected series, soak and replay, collects results and tears down.
A runner pod drives load; separate pods run Postgres, two listeners and the three-node NATS hub.
As in production, Dispatch calls `dispatch-listener`, which runs Dispatch's own image; sessions, webhooks and the generator use `listener`, which runs `--listener-image`.
Postgres defaults to production's tier (`up --pg-cpu`, `--pg-memory`, `--pg-compute-class`), Dispatch to production's CPU and `--dispatch-memory`, the listeners to production's sizes (`--listener-cpu`, `--listener-memory`, `--dispatch-listener-cpu`, `--dispatch-listener-memory`), the runner to `--runner-cpu` (8) and `--runner-memory` (16Gi).
`--pg-volume`, or `--source-size-gib` × `--claim-multiple`, sizes the Postgres claim with 30% free.
`--nats-image` sets the hub's NATS image, and `--nats-volume` each hub claim; a persistent disk's speed grows with its size (`cluster.sh -h`, "The hub's data volumes").
With `up --database cloudsql` (`--db-*` flags), the run's database is outside the pod; the target guard refuses production's address and instances outside `--instance-prefix`.
The runner uses credentials made for this copy; pods carry a billing label under `LOADTEST_BILLING_LABEL_KEY` (`cluster.sh --help`).

**The migrate step.** When `up` finds `envoy-dispatch migrate` in Dispatch's image, every Dispatch start and roll first runs `migrate-<deployment>` (`manifests/dispatch-migrate.yaml`), then starts servers with `DISPATCH_MIGRATE_STEP=on` and waits for `/readyz`.
A failed Job stops the command, logging to `logs/migrate-<deployment>.log`.
Builds without `migrate` migrate at boot and wait for `/healthz`; `up --no-migrate-job` skips the Job; `--migrate-deadline` (1800 s) bounds it and the rank Job.

**The layout.** `up --layout split` runs `dispatch` (`api,rooms`) and `dispatch-worker` (`worker`) with separate replicas, sizes and pools (`--api-*`, `--worker-*`), saved in *state.json*.
Load Services target only `api` pods; cgroup samples name each Deployment.
Default `--layout all` runs one Deployment; `replay-prepare` and `all` require it, while `replay-mix` refuses `--fleet` and `--rollback-after-ddl` under `split`.
`--grace-seconds` (35) and `--prestop-seconds` (5) set pod shutdown; 0 and 0 disable it.

For a manual step, replace `all` above with `up`; then seed, run, collect and tear down:

```bash
packages/envoy/loadtest/cluster/cluster.sh seed --namespace "$test_namespace"
packages/envoy/loadtest/cluster/cluster.sh step --namespace "$test_namespace" smoke 1
packages/envoy/loadtest/cluster/cluster.sh collect --namespace "$test_namespace"
packages/envoy/loadtest/cluster/cluster.sh down --namespace "$test_namespace"
```

For a manual replay, use `replay-prepare` then `replay` in place of `seed` and `step`, with [Replay](#replay)'s artifact access.
Browser typing in a manual step or replay needs a copy made with `--browsertype-commit`. Reports are under `LOADTEST_CLUSTER_ROOT` on the worker.

Keep run commands in the PID namespace that started the copy. `status` inspects the lock; `hold` keeps an idle copy for later steps.
If a worker dies, a stale heartbeat does not prove abandonment: confirm it before `down --run ID` deletes the run's resources.

## VM deployment

Use the [example deployment file](vm/deployment.example.json) to prepare a private configuration for a provisioned VM and Cloud SQL test deployment.
It names the machines, container image digests, test database and its template, credentials, load parameters, and production addresses that must be unreachable.
The driver needs OS Login and a generator built at the config's path; `stack.sh setup` builds it at the default path.
Keep the filled-in file outside the repository, with owner-only permissions.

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
The seed holds the baseline and spec-loop populations; a later run can adopt a complete one.
The workload runs on the load VM and resets the database and NATS state before each step.
Reports are collected under `LOADTEST_VM_ROOT` on the worker; `down` stops the containers, not the machines or database instance.

## Ten-times run

**The copy.** A CronJob in the deployment repo dumps production's `dispatch` database at one snapshot, credentials masked, with an ordered SHA-256 manifest.
`cluster.sh restore --dump-bucket <bucket> --dump-prefix dumps/<snapshot>/ --dump-stage-gib 500` loads it into the copy's Postgres pod as ServiceAccount `dispatch-copy-restore` (`--restore-service-account`), mounting only that prefix read-only via Cloud Storage FUSE CSI and copying it first onto the Job's own 500 GiB claim.
Before loading, `loadgen restore` refuses manifest/part mismatches, snapshots over 24 h old, missing extensions, or dump TOCs naming no PostgreSQL version, two, or another major.minor than the copy's.
`loadgen restore` and `loadgen copy` each take an older snapshot only by name (`-accept-dump <snapshot time> -accept-dump-reason <text>`), and *copy.json*'s source records its age and the reason.
`loadgen dump -dsn-file <file> -out <dir>` writes a dump of the same form from a database `dispatch-seed` seeded, so a small copy can prove each step first; its copy's source is of kind `seed`.
`cluster.sh copy` multiplies each project (`--multiple`, else least reaching 10× per kind), scrubs private text, renames private keys and ranks source/copy; replicas keep workflow plans/runs.
After migrations, before its census or any scrub or multiply step, every copy checks the live table and column catalog against its rules.
The same check runs again on resume; an unclassified column stops the copy with its table and column name, before a progress row or copied row is written.
Private Markdown keeps typed joins, sparse history and delta bases; checkpoints are atomic.
*copy.json* records renamed keys, dump/restore/ready times, the multiple's rule and `rooms_kept`, the replica documents whose text the parser refuses, by refusal: each keeps the room of its source; *copy-steps.json* the restore's stages and each multiply step's end, which REPORT.md's fill section times, not gated.
Keep families in `loadtest_copy_progress` across phases; no sibling is invented.
External (Cloud SQL) copies use `--recovery-point`/`--build-start`, or `--reuse-copy` to reuse a finished copy (`start`, `tenfold`); a copy in the pod outlives its run only as a snapshot (`--snapshot`, then `--from-snapshot`).
Before its scrub's first write, a copy records digests of the scrub's code and rules, its seed and its `--private-projects`.
A resumed or reused copy whose scrub left no such record, or was made with others, is refused: restore the dump afresh and copy it under a new copy id.
Any change to the scrub's code, paused triggers or kept words, other than to a comment, makes earlier copies refuse; `start --reuse-copy`, `snapshot`, `copy --resume` and `tenfold` also hold a finished copy to the projects that are private today, which `--private-projects` names.
A database that holds one copy's census refuses every other copy id before it applies a migration or changes a row, since a second would move the times again and lose what the first recorded of the indexes and constraints it dropped.
Go on with the copy id that the refusal names, or restore the dump afresh and copy it under a new one; a restore that no copy has counted takes any id.
The copy's two probe projects, `PROBEA` and `PROBEB`, are public, since production has no private project and Dispatch answers by other paths while one exists.
`cluster.sh probe-visibility --namespace <ns> private` makes both private for a replay with `--probe`, and `public` sets them back; `tenfold` sets them for its own window.
`replay-mix --probe` is refused while either is public, and `replay-mix` without it while the copy holds a private project or a limited member.
No write of the replay or of the open-documents drive goes to either project, so the counts that *copy.json* records for the probe hold after an unprobed replay.

**The title check.** Before the time shift scrubs actors' origins and session titles, `loadgen copy` samples up to 200 session titles, from the newest 100,000 events' actor origins and `session_titles`, and up to 200 origin directories, from those origins' `cwd`: values of 24 characters or more, not x's alone, and no Legion `Legion <role> · <KEY>` title.
The table `loadtest_copy.title_sample` holds the values from before the shift until the check is recorded, so a copy that stops in between counts the same sample when it goes on.
After the shift, before any replica, it reads every text, JSON, text-array and bytea column of every table outside the system schemas once, four tables at a time, and counts the rows holding a sampled value as written or JSON-escaped, ASCII letters in any case.
It leaves out the schema `loadtest_copy`, which holds the multiply's snapshots of rows from before the shift; the copy refuses to end, and `-check-complete` to pass, while that schema exists.
The log gives the sample sizes, each table's time, the total and the result; step `title-check` of `loadtest_copy_progress` and *copy.json*'s `title_check` record the sizes, the columns holding a value with their counts and the accepted ones, never a value.
A column holding one stops the copy before its replicas, naming each `table.column` (`schema.table.column` outside `public`) with its count; after reading them, resume with `-title-check-accept LIST` (`cluster.sh copy` or `tenfold --title-check-accept`), naming each column that holds a person's own public text, and the resume reads the recorded count.
A copy whose sample is empty stops, and no flag passes it, as does one resumed after `events` or `session_titles` shifted with neither the check recorded nor its sample stored; a seed copy whose sample is empty records the check as skipped.

**Where each run goes.** Runs are Jobs in `dispatch-scratch` under `dispatch-scratch-runner` (`cluster.sh --help`, including EndpointSlices) with no Google identity; only the restore Job reads the dump bucket.
The deployment's controller, never a developer's or issue's pod, submits `cluster.sh run-job` manifests.
Production data goes to no shared build namespace or bucket; single-machine checks without it (`stack.sh`) run in the build namespace.

1. Fetch the day's mix with read-only telemetry access, not the workload API, on a worker with metadata-server Google credentials; the stack wrapper clears credential environment variables.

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
   The replay, `replay-plan` and `webhooks` refuse any other multiple or hour with it, and the first two any other schedule.
   All three take `-share S`, more than 0 and at most 1, to send that part of each planned rate, for a run that checks the setup; live and registered sessions, open sockets and the schedule's factors stay whole. Such a run decides nothing about the whole load, and a capture takes no share but 1.

2. Set `mix_file` to the mix JSON, export `LEGION_ISSUE` for the lock and pin the Job, Dispatch, listener and any `--nats-image` image by digest. `run-job` prints `tenfold`'s manifest, whose ConfigMap holds local inputs and the sample fields `loadgen sample-filter` keeps for the stand-in.
   Submit it with `kubectl create -f`: `kubectl apply` also copies the object into an annotation, which a day's mix takes past 256 KiB.
   `tenfold` runs `up`, `restore`, `copy`, `replay-mix` and `down`; `--seed` replaces the restore with synthetic data.
   On a dump, a step that fails after the load keeps the copy and prints a line that starts `HOLD:`; `cluster.sh next` repeats that step, goes on or ends the run, and `--take-over` gives the held copy to a new Job.
   When the NATS image or volume differs from *state.json*, take-over's `bus` step checks quota with the old claims freed, stops the copy and unfinished window's clients, and replaces the hub and claims through `up`'s apply.
   A changed listener image or a run made with one listener also runs the step, applying both listeners before the hold; matching recorded settings skip it.
   Each window's *layout.json* and report name the hub image, disk and listeners that window used.
   `<up's flags>` stand for up's flags and the stub embedder's: `--embed-sample FILE` or `--embed-no-record WHY --stub-embed-latency D [--embed-query-delays FILE]`, and `--stub-embed-documents-latency D`.
   `run-job` refuses listeners of another size than production's, which it reads in the two `--production-…-namespace`s.
   The plan reads no row of the copy: its `made_up` names each value that the run reads there instead.
   When the mix's day ends after the copy's recovery point, upload sizes, the share of forced creates, deploy weights and a production copy's write targets come from the last full UTC day before that point; *copy.json*'s `write_targets` keeps the window `asked` for, and *summary.json* and the report give the uploads' day and the reason.
   With a mix of `mix-agents`, set the rate and the session multiple to its `agents.multiple` and give its schedule; the mix sets the registered sessions, so leave `--registered-session-multiple` out.
   The pre-window phase refuses that mix: `--phase-mix FILE` gives it a day's capture.
   `--share S` sends the share S, at most 1, of that mix's requests and webhooks in the window.
   `-schedule FILE -schedule-start-minute N` (`--schedule` in `cluster.sh`) runs minute k of the window at `factor[N + k]` times the hour's mean (`loadgen run -h`).

   ```bash
   multiple=$(jq .agents.multiple "$mix_file")
   packages/envoy/loadtest/cluster/cluster.sh run-job \
     --name "$job_name" --namespace dispatch-scratch --image "$loadtest_image" \
     --active-deadline-seconds "$deadline_seconds" \
     --production-listener-namespace "$listener_ns" --production-dispatch-namespace "$dispatch_ns" -- \
     tenfold --namespace dispatch-scratch <up's flags> --github-fake "$fake" --webhook-rates "$rates" \
     --file-store-no-record "$file_store_why" --legion-sample "$legion_sample" \
     --dump-bucket "$dump_bucket" --dump-prefix "$dump_prefix" --dump-stage-gib 500 --private-projects "$private_keys" \
     --mix "$mix_file" --rate-multiple "$multiple" --session-multiple "$multiple" --mix-hour peak --schedule "$schedule_file" --duration 1h \
     --ci-backfill-commit "$backfill_commit" --ci-backfill-image "$backfill_image" \
     > "$job_manifest"
   ```

   Flags add merges (`--merges-per-day`, `--merge-views`, needing `--github-fake`), signed webhooks (`--webhook-rates`, refused unless of `-mix`'s day), access probes, faults and rolls.
   Repeat `--mix-change C` to apply several changes in order; each reaches `replay-plan` and the measured runner.
   A held `next -- window NAME` accepts the same repeated flags and replaces that window's inherited changes with them.
   A change with `one-project` adds a line of its own that creates issues in one project, or moves that project's open issues on the board, beside the mix's own requests ([One project's creates and board moves](#one-projects-creates-and-board-moves)).
   Document reads couple owner/slug marginals over held pairs; *summary.json.mix.documents* reports feasible mass, deficit and offered/sent counts.
   Each document edit carries at most 40 operations; larger transitions pass through valid document texts in the document's next scheduled edits, without adding requests.
   `--create-project KEY` (`-mix-create-project KEY`) moves only creates to a prepared project; empty keeps `original`. *summary.json.mix* records `mix_mode`, `create_project` and `creates_by_project`.
   Production `tenfold` needs `--github-fake`; with it, `tenfold` and the pre-window phase need `--webhook-rates` ([30 November's](webhook-rates-2026-11-30.json)) or `--webhook-no-record WHY`.
   Split layout's `--background-multiple M` (≤ copy multiple) adds the phase: steps 0 to 3 and 5 to 7, with no step 4, open-documents drive or receipt probe; any failed step stops it.
   Steps count covered background work at both window edges (`loadgen background`), giving reasons for excluded, inactive or unmeasured loops.
   With `--github-fake`, `loadgen pr-subscribers` holds the day's peak PR subscriptions × multiple through teardown.
   Stand-ins cover chat, model gateway, embedding, broker, merge window, file store, Legion and identity from a 04:00Z–04:00Z sample of the mix's day; all but Legion allow `--<name>-no-record` with a fallback. Wrong-day samples refuse startup; *stand-ins.json* keeps timings/counts.
   With fewer sessions registered than planned (a mix of `mix-agents`, or `--registered-session-multiple` below `--session-multiple`), each replay starts `loadgen roster-front` behind the Service `session-list`.
   Only Dispatch uses it; the driver, probes and pull-request subscribers keep the real listener. *roster-sessions.json* gives the driver and the front the same registered and added ids; `cluster.sh --help` says how they are chosen.
   People sign in via `stub-identity` (`loadtest/signin`); `DISPATCH_IDENTITY=header:X-Dispatch-User` stays where no issuer runs (local stack, `vm/vm.sh`).
   Agents use `loadgen mix-credentials` files (`-h` lists them). Missing credentials refuse startup.
   A later shared-burst window can add `--pod-clocks on` (`off` by default, also accepted by a held window).
   The holder brackets each Dispatch container's `date` with two direct Postgres clock reads, verifies its identity after exec, watches replacements, and samples again after the existing 60 seconds plus two scrape intervals of drain.
   *pod-clocks.json* keeps all raw attempts, namespace/name, UID, container ID, restart count and start time.
   Its separate shared-burst report adds the largest measured inter-pod understatement, including the full bracket errors, to raw `live.bus` p99 and the completely stamped attribution pass's last-event time.
   Both adjusted values must be at most one second; missing census, watch, identity, clock or complete pass evidence is unmeasured.
   The report retains whether bracket uncertainty changes that verdict for the burst architect to review; the run's R3 judgments remain unchanged.
   Logs list window-start Deployments, pods, endpoints and rolls.
   **The CI lane** (`cluster/cilane.sh`): results routes read the copy's CI record (none copied) when `ci_lane_serving` is true, else the fake.
   `--ci-lane serve` (`--github-fake`, Postgres pod) or a serving restore switches it (`replay-mix --help`) when `/healthz` names the measured commit.
   Backfill spacing needs `settings_ci_backfill.go`'s declaration and `ci_backfill_pace.go`'s reader; older builds need `--ci-backfill-*`: the head's last-merge main parent plus its hook files, validated by `run-job`.
   A failed switch, wrong window mode, or serving with no `ci_check_runs` row stops before load.

3. After the Job ends, run the judge with its log access: it verifies/reassembles inputs and reads the database's CPU (`-instance` outside the pod), writing *REPORT.md* and *report.json*.
   `meta.json.harness_commit` identifies loadgen (`-harness-commit`, from the runner image or its build info); `-build-commit` identifies Dispatch.

   ```bash
   packages/envoy/loadtest/stack.sh loadgen judge -floors tenfold -mix "$mix_file" \
     -step "$step_dir" -job "$job_name" -namespace dispatch-scratch \
     -project "$cloud_project" -run "$run_id" -from "$job_start" -to "$job_end"
   ```

   A scheduled run's *summary.json* (`mix.schedule`) and *REPORT.md* (`Schedule`) give each source minute's requests offered, dropped and sent.

   `stack.sh loadgen job-files-fetch -h` fetches the framed files without judging; `stack.sh loadgen effects -h` gives the write-effects verdict.
   The run's copy and its disk are deleted with the run.

### Runs of the migrate step, the layout, the background work and the roll

These four runs use a seed: `tenfold --seed` writes the harness's seed into the copy's Postgres pod (as `cluster.sh seed` does), then copies it at multiple 1 (`--seed-multiple N` for more) with no private project, its creation time the snapshot; the mix is step 1's.
With the stub embedder's flags the seed starts it and `seed-finish` waits ≤ 1 h for an empty embedding queue, so copies hold its vectors (step 0's floor 0); `replay-mix` reuses it.
On a seed, `replay-mix` stages 120 pull requests at the window's start (`-attribution-stage`); delivery reconcile moves them in one 120-event transaction on one issue. This needs `--github-fake` and `--merges-per-day`; `loadgen attribution-passes` writes *attribution-passes.json*.
The bash array `up_flags` holds step 2's `<up's flags>` without the dump's and `--dispatch-image`, with `--pg-cpu 8 --pg-memory 32Gi --pg-compute-class none`, the file store's flag, `--legion-sample`, `--github-fake sample|0`, its image, and `--webhook-rates` or `--webhook-no-record`.
The seed's Postgres is smaller: Autopilot refuses over 30 CPU or 110Gi without a ComputeClass.

Each run is this command with its own image, window and flags (`run_flags`), judged as in step 3:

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
| `c-copy-migrate`: the build under test starts on an older build's seed, its migrate Job migrating it before any server starts; the log gives the Job's completion beside each server pod's start | the build with migrate, `5m` | `--seed-image <digest of an older build>` | the same with `--no-migrate-job` |
| `c-copy-roles`: a short step with the roles apart | a build with roles, `10m` | `--layout split --api-replicas 2 --worker-replicas 1` | `--layout all`, no `--api-*` or `--worker-*` |
| `c-copy-background`: two runs from the same seed, T and the other inputs fixed | the build under test | `--seed-multiple 10 --layout split --background-multiple M --phase-duration T --embed-pending N`: M 1 first, then M 10 with `--background-base "$base_start" --phase-pending "$phase_pending"` | none |
| `c-copy-rollout`: a roll to a second build at the step's midpoint, the roles apart; both builds carry the migrate step and the role setting | the first build, `20m` | `--layout split --api-replicas 2 --worker-replicas 2 --rollout-at 10m --to-commit "$to_commit" --to-image <digest of the second build>` | the same with `--grace-seconds 0 --prestop-seconds 0` |

`base_start` is the first run's bounded *background-start.json*; `phase_pending` is `embedding_at_raise.pending` less *background-held.json*'s `embedding.pending`. Keep that step's full ledgers and probes beside it.
Submit and judge that run before printing the second; the judge holds the pair to the `background.*` lines [below](#the-limits-the-judge-holds).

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
Its test derives requests from server code. Unknown paths and queries answer 501 and count as unhandled.
Each request's pricing, charged points and counts enter one snapshot. Deltas require the same nonzero process `started` at both ends.
`cluster.sh up --github-fake sample|0 --github-fake-image <ref>` gives the copy a throwaway App, one installation per repository owner and production-shaped rate-limit headers.
The copy runs production's merge window with `stub-merge-window` answering conflicts; its listener uses production's GitHub route, `ENVOY_CI_VERIFY=on` and a throwaway webhook secret in state.json.

Add `-graphql-costs FILE` to `loadgen github-fake`, or `--github-fake-graphql-costs FILE` to `cluster.sh up`/`tenfold`, also through `run-job`.
The JSON array entries hold `kind`, `query_sha256` (lowercase SHA-256 of the exact request body's `query`: no normalization or wildcard prices), optional `variables` (an object), integer `cost` ≥ 1 and measurement `source`.
The first fingerprint and named-variable match wins; unnamed variables do not restrict it, and explicit null is not absent.
Unreadable/malformed tables, missing required fields, invalid costs/fingerprints and exact duplicate entries refuse startup.
The price sets `rateLimit.cost`, rate-limit headers and GraphQL budget points; request/App counts stay requests, REST stays 1 and 304 stays free.
Unmatched queries answer at 1, unpriced.
*github-fake.json* records `graphql_pricing.table_sha256` over unchanged file bytes, `priced` request counts by kind and `unpriced` counts by fingerprint.
Reports retain window deltas. Missing/changed tables or unpriced window requests leave GraphQL budgets unmeasured, naming fingerprints/counts; REST/App judgments stay unchanged.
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
`-mix-change 'redraw <METHOD> <route> max-bytes=<n>|max-issues=<n>'` redraws lists' projects over N issues (`loadgen run -h`).

The merges driver uses `-merges-per-day N` (open-loop Poisson arrivals), `-merge-heads seeded-heads.json`, `-merge-settings delivery-settings.json` and `-merge-views N` (`/ws/live` views), beside `-github-fake`.
In *merges.json*, `attempts` include failed fake notifications; `merges` count successful notifications, `envelopes` planned messages, `written` complete transport frames with retries, and `acked` stream acknowledgements.
Webhook `attempts` include failed dials; `deliveries`/event `sent` count complete writes, `acked` 2xx. Older records lacking `attempts` do not prove writes. `minutes` counts each delivery in the minute it was planned for, dropped ones among the planned (`loadgen webhooks -h`).
With `-accepted FILE` the sender lists each 2xx answer, and `loadgen intake-check` fails if an id there is absent from a list of the handled ids. A delivery posted twice (`-twice-share`) is owed once either post got a 2xx.

`cluster/intake.sh` runs the webhook intake alone (receiver, Pub/Sub, listener) beside other runs in a namespace, with restarts, stops and events that fail, and judges it with `loadgen intake-judge`.
`cluster/intake.sh --help` gives each command, each input and what a pass means.

## The limits the judge holds

`loadgen judge` writes one line a measure in *REPORT.md* and *report.json*: its state (pass, fail or unmeasured; *REPORT.md* adds `(reported)` for a measure not deciding the verdict, *report.json*'s `gated` false), value, limit, reason and, for a percentile or share, the counts behind it.
*REPORT.md*'s `PostgreSQL:` line and *report.json*'s `run` give the versions (`postgres_version`, `dump_server_version`, `copy_server_version`), from *meta.json* and its `copy.postgres`.
Each `replay-mix`/`tenfold --report-note TEXT` (repeatable, deciding nothing) and applied `-mix-change` with its numbers is a line under *REPORT.md*'s header, in order, as in *report.json*'s `notes` or `run.mix_changes`.

| Measures | Limit |
| --- | --- |
| `family.<family>.<kind>.p95`, `.p99` | Per family and kind (reads or writes) the plan sent: at most 1 s and 2.5 s for search, 0.3 s and 1 s for reads, 0.5 s and 2 s for writes, gated; unmeasured with no request in the window. |
| `family.<family>.<kind>.5xx_rate` | At most 1 failure in 1,000 per family and kind, gated: the server's 5xx plus, per route, the replay's unanswered sends and answered 5xx beyond them (both in the reason); with no replay entry, the server's 5xx alone. A `POST /api/v2/rum/forward` answered 503 `RUM_DISABLED`, as a server without RUM settings answers, is no failure here or in the two rows below; `replay.<entry>.rum_disabled` reports how many. |
| `route.<method> <pattern>.p95`, `.p99`, `.5xx_rate` | Its family and kind's limits and at most 1 answer in 1,000 a 5xx, alone, for each route but `GET /api/v1/projects/{key}/artifacts` the plan sends over 1,000 times a day, and for each route that a `--mix-change` adds to or moves to, whatever its count; a redraw does not count. The day is the named one, or the mean day of a schema 2 mix file. Gated. |
| `errors.all.5xx_rate` | At most 1 failure in 2,000 over every request the server timed, counted as in the family lines, gated. |
| `live.<path>.p50`, `.p95`, `.p99`, `.before_start`; `live.client.p50`, `.p95`, `.p99` | Reported: the server's commit-to-delivery (p99 at most 1 s) on each path (`events.DeliveryPaths`: `socket`, a fresh live-socket frame; `bus`, a publish Envoy's bus acks), and deliveries with no commit stamp in 60 s. The client's, `created_at` to arrival on each replay socket, reconnects included, adds commit, network and clock skew; its p99, at most 1 s, is gated. |
| `results.p95`, `.p99`, `.5xx_rate` | At most 0.3 s, 1 s and 1 answer in 1,000 a 5xx over the results family (`GET /api/v1/issues/{key}/results` and `/api/v2/issues/{key}/checks` together), reported, as is each route's p95 and p99; unmeasured under 1,000 requests. |
| `results.github_requests_per_read` | At most 0 GitHub calls a results read (Dispatch's GitHub call counter, caller kind `results`), reported if the run names the fake. |
| `github.<installation>.<core\|graphql>.calls_per_hour`, `.busiest_hour`, `.f349`; `github.app.calls_per_hour` | At most 50% of the installation's hourly limit; the busiest hour at most 80%; at most 40% (f349); the App's own calls an hour, with no limit. Reported. |
| `github.fake.unhandled` | At most 0 requests the counted fake process answered 501 since it started, reported; unmeasured without both snapshots of the same process. |
| `copy.snapshot_to_build_hours`, `run.ready_to_start_hours` | At most 24 h from snapshot to build start and from copy ready to run start, gated under `-floors tenfold`; over it, `accepted_exception` (neither a pass nor a fail) for a dump taken with `-accept-dump`, or for the copy `loadgen judge -accept-copy-age <copy id> -accept-copy-age-reason <text>` names. |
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
| `load.open_sockets.GET <route>`, `load.socket_opens.GET <route>` | The mean number of sockets open in the window on `/ws/live` and on `/ws/doc/{room}` is within 5% of the number that the mix file says must be open, gated under `-floors tenfold`. The opens of either route against their planned count, where the plan holds one, are reported. |
| `load.live_sessions` | At least 22,890 mix sessions: the listener's `envoy_active_sessions` less `pr-subscribers` sessions. Gated under `-floors tenfold`; unmeasured without either count. |
| `load.sent_over_offered`, `.live_sessions_over_scheduled` | At least 0.95 of the schedule sent and of the scheduled live sessions held, gated under `-floors tenfold`. |
| `load.webhooks_window_missed`, `.webhooks_sent_over_planned` | Only for a run with the webhook sender. It planned deliveries over the whole window, and sent at least 0.95 of those planned in the minutes wholly in it; one dropped at its cap is not sent. Unmeasured for a record without these times. Gated under `-floors tenfold`. |
| `load.registered_sessions`, `load.registered_sessions_off_schedule`, `load.live_sessions_off_schedule` | Only for a run that registers fewer sessions than it schedules (a mix of `mix-agents`, or `--registered-session-multiple`), in place of `load.live_sessions_over_scheduled`. The listener holds at least 2,289 of them, and at most 5% more or fewer. `load.live_sessions` is then the fewest sessions that Dispatch's own `GET /api/v1/agents` listed in the window, read once a minute, and neither the fewest nor the most is over 5% from 22,890. Gated under `-floors tenfold`. |
| `db.cpu.p95_1m`, `.max_1m` | The database's CPU over its limit in 1-minute means, p95 at most 0.65 and highest at most 0.85, from *db-cpu.json* (`replay-mix`'s `loadgen pod-cpu`) or *cloudsql-cpu.json* (Cloud Monitoring, for a database outside the pod), gated; unmeasured with no sample, or samples of under 90% of the window's minutes. |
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
| `hub.dirty_age.p99`, `hub.recompute.p95`, `.p99` | At most 3 s, 0.3 s and 1 s, from the live hub's dirty-age and recompute series, reported; each unmeasured under 100 samples. The recompute series omits a view's expiry, sent with no recompute. |
| `hub.merges.unacked` | At most 0 refused, failed or unacknowledged envelopes, including merges the fake refused; a pending envelope gets one minute after the last merge. Reported; unmeasured if the driver made no envelope. |
| `hub.views`, `.github_requests_per_changed_head` | Opened delivery views and those a snapshot answered; fake window requests per successful merge notification. Reported; ratio unmeasured without same-process snapshots or a notified merge. |
| `pods.restarts` | At most 0 container restarts over the window, gated. A restart seen fails; else a missing or unread listing is unmeasured, as is a pod gone before the end listing unless *pods-window-deleted.json* holds its DELETED event, same UID, in the window. |
| `nats.store.<pod>.peak` | Each hub pod's peak claim use in GiB, at most the store watch's 80% stop line, reported if the run declares `hub_store`. |
| `delivery.attribution_pass` (`.largest_lane`, `.send_p50`, `.commit_to_last_ack`) | On a seed: staged window passes against 110 events; largest lane against 100. Send p50 is the median of `envoy_dispatch_outbox_publish_round_trip_seconds`; a build without that series leaves it unmeasured. Max commit-to-ack needs stamped batch evidence for every pass event, with each batch maximum in that pass; else unmeasured. Reported. |
| `bus.stream` | The stream's `allow_batched` (`--bus-allow-batched` or as made), `allow_atomic`, `dispatch.stream-generation`; each pod's lane window (`--outbox-lane-window`). Reported. |
| `outbox.healthz`, `.windows.<outcome>`, `.oldest_unsent.run_max`, `.over_60s`, `.dump` | Each pod's `/healthz` before load (`--outbox-lane-window` stops on a wrong answer); lane runs per outcome at both window edges; the oldest-unsent maximum and longest gap, naming any ≥ 60 s; SIGQUIT to each pod, standbys first, once the oldest unsent is ≥ 60 s with sends unchanged for 60 s (`goroutines-<pod>.log`). Reported. |
| `ci_lane.mode` | The CI lane's mode at the window, whether and why the run switched it, and its backfill's start, end, heads written (its value), spacing, fake core limit, build, head and pod. Reported; a mode the setup did not choose fails, gated; unmeasured without *ci-lane.json*. |
| `effects.lost`, `.doubled`, `.number_gaps`, `.cross_project_cycles`, `.out_of_order`, `.missed_frames` | Each acknowledged write stored once, dense issue numbers, no cross-project cycle, and complete ordered subscriber frames: at most 0, gated (`loadgen effects -h`). Missing evidence is unmeasured; the cycle line is reported when no link was created. |
| `probe.<family>.leaks` | At most 0 forbidden items, counts, ranks or events per family, gated. No read, failed control or unread count/rank is unmeasured; sockets also need both probe writes answered 2xx. |
| `standin.<key>.served` | Each started stand-in passes when alive at the window's start and end with at least one answer and no refusal, abandoned call or failed publish; otherwise, or with a sample not of the mix's day, unmeasured. Gated. |
| `part.<name>` | A part the run ran whose file has no line of its own, unmeasured where that file is missing or unread, gated. |
| `background.<loop>.base`, `.start_deviation`, `.start_share` | With the pre-window phase and a base (`--background-base`, or at M 1 its own start), per gated loop: base ≥ 20 (Legion facts: pending events + workflow-stale issues), and start ÷ (M × base) within 0.1 of 1 (compaction sweep: ≥ 0.9, its lines reported). Gated; missing count or mismatched T/CI lane leaves lines unmeasured, zero base the start; loops stopped by CI lane mode have no line. |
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
*REPORT.md*'s Disturbed pods section lists each run pod the cluster preempted, evicted or failed, and where in the step, and its Database readings each `--db-reading` statement's result at its window edges (*db-readings.json*, `db_readings`); both gate nothing (`cluster.sh --help`).

## Command help

The executables accept both `--help` and `-h`; `natsmem` and `webhook-corpus` print theirs on stderr.

| Program or helper | From `packages/envoy/loadtest` |
| --- | --- |
| loadgen | `./stack.sh loadgen --help` lists every command; `./stack.sh loadgen <command> -h` describes one and its flags. |
| browsertype, natsmem | `go run ./browsertype --help`, `go run ./natsmem -h` |
| cmd/webhook-corpus | `go run ./cmd/webhook-corpus -h`, `mix -h`, `scan -h`. [README](cmd/webhook-corpus/README.md): flags, inputs, exit statuses. |
| stack.sh, run-step.sh, run-series.sh, restart-step.sh, polls-limits.sh, polls-check.sh, results-load.sh | `./<script> --help` |
| cluster/cluster.sh, cluster/render-nats.sh, vm/vm.sh, vm/sample.sh | `<path> --help` |
| [common.sh](common.sh) | Sourced, not executable: shared setup, locking, CPU checks and step-window helpers. |
| [replay.sh](replay.sh) | Sourced, not executable: replay helpers, whose entry points `./stack.sh --help` lists. |

## Standing inputs

| Input | Purpose |
| --- | --- |
| [Baseline routes](routes-2026-10-26-1719Z.txt) | Weighted routes for the synthetic GET workload. |
| [Spec-loop routes](routes-spec-loop-2026-11-03.txt) and [sensitivity routes](routes-spec-loop-sensitivity-2026-11-07.txt) | The loop's request mix and a variant with cheaper reads in place of meaning search. |
| [Polls routes](routes-polls.txt) | The polls run's route mix. |
| [Open-documents reading](open-docs-2026-11-30.json) | Peak open documents on the file's day (size and sockets). |
| [Broker calls](broker-calls-2026-11-30.json) | Request/status counts for routes calling the secrets broker and broker-token callers on the file's day, with capture commands; numbers only. |
| [Replay manifest](replay-2026-10-26.json) | Replay bundle and seed dump names/digests; `loadgen replay-input manifest` prints the embedded default for `cluster.sh replay-prepare`. |
| [Replay residual](cluster/replay-residual.md) | Gaps between captured workload and cluster replay; `loadgen replay-input residual` prints the embedded notes. |
| [Outage buckets](outage-2026-10-26-buckets.csv) | Reference input for code-path count comparison. |
| [Pull request subscriptions](pr-subscriptions-2026-11-30.json) | Peak PR subscriptions per session on the file's day. |
| [Loop-seed TSV](proposals-64796913-byid.tsv) | Proposal input for the spec-loop seed. |
| [Reference sample](refs-sample-2026-10-27.json) | Input shape for seeding document references. |
| [GitHub latency sample](githubfake/github-latency.json) | Real GitHub read timings and check-run counts served by the fake. |
| [Commit trigger](commit-trigger.sql) | Event commit and editor marker-copy triggers for test databases; embedded in `loadgen`, printed by `loadgen trigger-sql`. |
| [VM configuration example](vm/deployment.example.json) | Placeholder deployment configuration for the VM driver. |
| [Cluster manifests](cluster/manifests/) | Kubernetes templates for the cluster copy. |

## Differences from production

- The local stack shares one host with its generator, its database behind a latency proxy by default. CPU, sandbox and network differ; results are not production capacity.

- Seeds are synthetic; project replay reconstructs one. The ten-times copy keeps production's large issues and size distributions. Cluster/VM isolation does not reproduce every dependency.

- The default cluster Postgres pod lacks Cloud SQL's storage and agents; reports name the pod.

- Each hub pod's claim holds one run's writes, not production's retention, unless `--nats-volume` asks for more, and a store watch stops the run at 80% of a claim (`cluster.sh -h`, "The hub's data volumes").

- `--github-fake` answers decoded shapes, not GitHub facts; without it, no App or seeded heads exist. `--merges-per-day` supplies missing copy delivery settings from agent-infra.

- Outside services, the local stack's embedder included, are stand-ins. Rewrite returns its input and Define a fixed sentence. Sampled service timings exclude recorded database waits and remain upper bounds on service time.
  `--file-store-sample` uses request lines of routes that can call storage, which do not distinguish stored bytes from database-held bytes.
  Embedding queries use their sample; document batches, which have no per-call record, take the positive `--stub-embed-documents-latency`.
  Legion replays failed reads as failures and holds publishing during the stopped-worker phase except its M-fold step-3 schedule.

- Service tokens use the copy's issuer and audience. The boot gives the stand-in's refusal of each refresh token the dump masks 30 s, and goes on.
  People sign in before the window, so their hourly confirmations come in one burst at the hour's end, not spread as production's are.

- Test identities and session delivery approximate real clients. Simulated dashboard streams do not hold a browser's query cache. Document editors simulate no formatting, deletions or awareness updates.

- An explicitly supplied foreign test stack does not get the local reset or process sampling.
  Commit-derived measurements need the [commit trigger](commit-trigger.sql), and commit-to-delivery also `track_commit_timestamp`; without them the Hold check reads judgments 2 and 3 `UNKNOWN`, or `FAIL` on failing delivery limits, never `PASS`.

## Tests

Run the tests from `packages/envoy`, as CI does.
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
