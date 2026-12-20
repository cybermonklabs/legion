# Dispatch load test

This harness measures Dispatch and Envoy under load on an isolated stack.
It drives API writes and reads, session notification delivery, and optionally dashboard streams, document editors and open documents.
It can replay captured traffic against a prepared database, and drive a saved day of production's requests at ten times its rate against a copy of production's data multiplied to ten times its counts.
A judge holds each run to its limits and writes *REPORT.md* and *report.json*.
Use the step reports to compare builds, find saturation, or check recovery after a restart.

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

For past results, see the dated readings in Dispatch: the [historical load-test readings](dispatch://INFRA-514/artifact/loadtest-historical-readings-2026-10-md) (seed timings, the 1x committed-rate spread, replay cores, connect timeouts, the sampler's cost, the quick profile's timing), the [CPU-quota and busy-box readings](dispatch://INFRA-592/artifact/loadtest-readings-cpu-quota-and-busy-box-md), and the [readings of closed issues](dispatch://INFRA-7294/artifact/loadtest-readings-of-closed-issues-md) (disk use, the proxy round trip, the loop-seed rehearsal, the replay's bytes and timings, the stored-order and typing runs, and the document-room steps).
For flags, defaults, environment variables, output files and their fields, see [Command help](#command-help): every command documents itself.

## Requirements

- Use Linux and a quiet machine for local runs. The samplers read Linux process and cgroup data.

- Install the Go toolchain, `jq`, `curl`, `flock` and GNU `find` 4.9 or later. `stack.sh setup` builds the binaries and `nats-server`.

- Install a native PostgreSQL 18 whose bin directory holds `postgres`, `initdb`, `pg_config`, `psql`, `pg_dump` and `pg_restore`, with the extensions `vector`, `btree_gin` and `pg_textsearch` 1.5.1. The default is `/usr/lib/postgresql/18/bin`, as in the worker and browser images; `LOADTEST_PG_BINDIR` selects another. The stack installs none of these files and needs no Docker, Python or `uv`.

- Install `taskset` if you pin the server or generator to a CPU list. The runtime must enforce the affinity mask. `git` is optional for testing the current checkout, but required to build from another commit.

- Allow disk space under `LOADTEST_ROOT` for binaries, Postgres data and templates, and the reports, logs and profiles for every step you keep.
  The root defaults to a directory named `dispatch-loadtest` under `TMPDIR` (or the system temporary directory).
  Start PostgreSQL 18 on a fresh root: the stack refuses a root whose data another major wrote (`stack.sh --help`).

- Use one run at a time per `LOADTEST_ROOT`. All commands in one local comparison must use the same root. Stop the local stack when you are finished with it.

Run the examples from the repository root. Set the variables in the remote examples to values for the **isolated test deployment**, not production. Use the file-based credential inputs from command help rather than passing credentials on the command line.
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
For the standard grid, run the series instead. It builds once, resets between steps, and writes a report across the steps.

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

To vary load within one window, use the schedule option in `packages/envoy/loadtest/run-step.sh --help`.
To restart Dispatch during load, use its restart options. To restart the listener, use `packages/envoy/loadtest/restart-step.sh --help`.
To check the database before a step's window opens, give `run-step.sh` a `--before-window` script: where it exits non-zero, the step is refused before its window.

### Read a step

Start with the step's *TABLES.md*, then use the raw summaries, logs and profiles to explain what changed.
The default location is under the runs directory in `LOADTEST_ROOT`, in a subdirectory named for the step.
If a step never opened its measurement window, look for the adjacent file ending in *.not-run.json*.
A step marked *set aside* cannot count as a pass or a failure: the generator did not keep or record its schedule.
An unmeasured table cell is not a measured zero.

```bash
packages/envoy/loadtest/stack.sh loadgen tables -h
packages/envoy/loadtest/stack.sh loadgen step-check -h
packages/envoy/loadtest/stack.sh loadgen server-latency -h
```

`loadgen server-latency` judges the server's own time per route from a step's *dispatch.log* request lines: p95 at most 300 ms, p99 at most 1,000 ms and at most 1 answer in 1,000 a 5xx, and, with the step's *summary.json*, each listed route's 200s against its schedule.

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
It then resets from that template, replays the selected issues, and writes the step tables.
The selection keeps all writes for each selected issue within the chosen window.
The source log contains writes, not reads. Any reads the replay adds are simulated.

For the procedure to compare two Dispatch builds with replay, see `packages/envoy/loadtest/stack.sh --help`.
If you already have the parts, `packages/envoy/loadtest/stack.sh --help` describes `replay-get --from-dir`.
After restoring the bundle, inspect the plan without sending load. The following uses the default root if `LOADTEST_ROOT` is unset:

```bash
packages/envoy/loadtest/stack.sh loadgen replay-plan \
  -replay-inputs "${LOADTEST_ROOT:-${TMPDIR:-/tmp}/dispatch-loadtest}/replay/bundle" \
  -replay-rate 0.05
```

For replay in Kubernetes, prepare the same inputs with the cluster script after bringing up the copy. See [Cluster copy](#cluster-copy).

## Cluster copy

Use a dedicated namespace with permissions to create, inspect and delete the copy's resources, including its workloads, Jobs, Services, Secrets and volumes.
Check that the namespace quota fits the totals in `packages/envoy/loadtest/cluster/cluster.sh --help` and that the storage class can provision the volumes.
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
For a build that carries it, every start of the copy's Dispatch on a database (`up`, a step's reset, `copy`, `start --reuse-copy`, `redeploy`, `replay-prepare`, and `replay-mix`'s `--fleet` builds and its `--rollback-after-ddl` build, each probed for itself) and every roll (`rollout`, `replay-mix --rollout-at`) first runs production's migrate Job, `migrate-<deployment>` (`manifests/dispatch-migrate.yaml`: the build's image, `/usr/local/bin/envoy-dispatch migrate`, the copy's Dispatch env, the namespace's default account), and waits for it.
The build's servers start only after the Job completes, with `DISPATCH_MIGRATE_STEP=on` and readiness on `/readyz`, and the copy waits for `/readyz`; one line of the log gives the Job's completion time beside each server pod's start time.
A failed Job stops the command, naming the step's error, and `logs/migrate-<deployment>.log` keeps its log.
A build without the command runs no migrate command: it migrates at boot and the copy waits for `/healthz`, as before the step.
`up --no-migrate-job` runs no Job for a build that carries the command, so its servers start on the database as it is.

**The layout.** `up --layout split` runs Dispatch as two Deployments: `dispatch` of the roles `api,rooms` and `dispatch-worker` of `worker`.
Each has its own replicas, pod size and pool sizes (`--api-replicas`, `--api-cpu`, `--api-memory`, `--api-pools DISPATCH_POOL_SIZE_SHARED=48,...`, and the same `--worker-*` flags), and state.json keeps them for every later render.
The pool settings are the rows of the pool table in `sizing_test.go` (`dispatchPoolTable`), which `TestClusterShSizesEachPoolOfThePoolTable` holds `cluster.sh` to.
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
`loadgen restore` there refuses a manifest or part that differs from what the manifest names, a dump whose snapshot is more than 24 hours before `--run-start` (default now), and an extension the dump creates that the pod's Postgres does not offer, before it loads anything; it then creates the dump's extensions before any of its tables.
`cluster.sh copy` then multiplies the restored data inside each project by `--multiple`, or by the smallest whole multiple at which every kind of stored item reaches ten times its count of 2026-12-01 (`--baseline-documents`, `--baseline-comments` and `--baseline-asks` give the counts read from production), holds the dump to the same 24 hours, scrubs the text production marks private and renames each private project's key (`copy.json` names each private project by its new key), and ranks the source and the copy.
*copy.json* records the dump it came from, the multiple and how it was chosen.
On a database outside the pod, `copy` takes the source's snapshot time from `--recovery-point`, and `start --reuse-copy` brings a finished copy up again.
`cluster.sh restore --help`, `cluster.sh copy --help`, `stack.sh loadgen restore -h` and `stack.sh loadgen copy -h` give the flags.

**Where each run goes.** A run is a Job, never a developer's or an issue's pod.
It runs `cluster.sh` in the namespace `dispatch-scratch` as the ServiceAccount `dispatch-scratch-runner`, which holds the copy's rights and no Google identity; only the restore Job reads the dump's bucket.
A run holds production's data, so it never runs in a shared build namespace, and nothing of it goes to a shared build bucket.
The deployment's controller submits each run from the manifest `cluster.sh run-job` prints.
A check that runs on one machine and reads no copy of production, such as a `stack.sh` step, runs as a Job in the deployment's build namespace.

1. Fetch a day's request mix with read-only access to the request log and monitoring data. This reads production telemetry, not the database or workload API. Run on a worker whose metadata service provides Google Application Default Credentials. The stack wrapper clears the caller's credential environment.

   ```bash
   packages/envoy/loadtest/stack.sh setup
   packages/envoy/loadtest/stack.sh loadgen mix-fetch \
     -from "$day_start" -to "$day_end" -out "$mix_dir" \
     -view "$request_log_view" -project "$cloud_project" \
     -sessions-query "$sessions_query" -prometheus-api "$prometheus_api"
   ```

2. Set `mix_file` to the generated mix JSON and export `LEGION_ISSUE` for the run lock. Set the Job, Dispatch and listener images to digest references. `run-job` prints the manifest of the ten-times run, `tenfold`, including the local mix file as a ConfigMap.
   Submit it with `kubectl create -f`, not `kubectl apply`: apply also writes the whole object into an annotation, and that annotation's 256 KiB limit refuses a ConfigMap holding a day's mix.
   `tenfold` runs `up`, `restore`, `copy`, `replay-mix` and `down` in one process on the copy's Postgres pod by default, with the claim sized by `--source-size-gib` and `--claim-multiple` and the `--baseline-*` counts defaulting to the read of production's; with `--database cloudsql` it runs on the database outside the pod, from `--recovery-point` or `--reuse-copy` in place of the restore; with `--seed` it writes the harness's seed in place of the restore and copies nothing of production (see the runs below).
   `cluster.sh tenfold --help` lists its flags.
   The rate multiple of the ten-times run is R2's: the one at which the kept mix's busiest hour of the lines the replay offers reaches 3,340 requests a second, rounded up to one decimal. `loadgen replay-plan -source mix` computes it from the mix and the copy record and prints it as `tenfold.rate_multiple`, with that hour (`tenfold.hour`) and its rate at multiple 1; set `rate_multiple` to it. The judge holds the run to it in `load.rate_multiple`.

   ```bash
   rate_multiple=$(packages/envoy/loadtest/stack.sh loadgen replay-plan -source mix -mix "$mix_file" -copy "$copy_record" -mix-hour peak -duration 1m | jq .tenfold.rate_multiple)
   packages/envoy/loadtest/cluster/cluster.sh run-job \
     --name "$job_name" --namespace dispatch-scratch --image "$loadtest_image" \
     --active-deadline-seconds "$deadline_seconds" -- \
     tenfold --namespace dispatch-scratch <up's flags> \
     --file-store-no-record "$file_store_why" --legion-sample "$legion_sample" \
     --dump-bucket "$dump_bucket" --dump-prefix "$dump_prefix" --private-projects "$private_keys" \
     --mix "$mix_file" --rate-multiple "$rate_multiple" --session-multiple "$rate_multiple" --mix-hour peak --duration 1h \
     > "$job_manifest"
   ```

   The Job brings up the copy, restores and multiplies the data, runs the mix, and tears down its Kubernetes resources.
   `replay-mix` replays the mix against the copy and, on the pod, writes the database's CPU over the window to *db-cpu.json* from the Postgres container's samples (`loadgen pod-cpu`); `--merges-per-day` and `--merge-views` add the merges driver beside it, which needs `--github-fake`.
   The replay can include the access probe and, when required, failure or rollout scenarios. See `packages/envoy/loadtest/cluster/cluster.sh replay-mix --help`.
   Every step counts the owed work of each Dispatch background loop the load test covers at the window's start and end (`loadgen background`), and its files list each loop it leaves out, with the reason.
   A loop whose count does not measure, such as a NATS intake with no `-nats`, is written unmeasured with its reason, and the report prints "unmeasured" in place of its count and the reason beside it.
   Every replay-mix embeds through `loadgen stub-embed` in the runner pod, from its start: `--embed-sample FILE` gives production's meaning searches of the named day, or `--embed-no-record WHY` with `--stub-embed-latency D` states why that record lacks the day and the time it answers at instead.
   With `--webhook-rates FILE` (`loadgen webhook-rates`' file of the named day's deliveries to production's listener; it needs `--github-fake`), `loadgen webhooks` posts GitHub deliveries signed with the listener's secret to the copy's listener through the warm-up and the window, at `--rate-multiple` times the day's rate of each event and action, each naming a head the copy holds, into *webhooks.json*.
   With `--background-multiple M --phase-duration T --embed-pending N` on a copy of `--layout split`, the pre-window phase's steps 0 to 7 run before the window, and a step that fails stops the run, naming it. *phase.json* keeps M, T, N, the stub embedder's answer time as *state.json* records it and each api and rooms pod's stop; each step also keeps the phase's counts (*background-before.json*, *background-drain.json*, *background-held.json*) and step 3's writes and webhook deliveries (*phase/*). `--background-base FILE`, the *background-start.json* of the same phase at multiple 1, gives each loop's base.
   On every run, the copy's answerer and the model gateway that Rewrite and Define call are `loadgen stub-chat`, and its secrets broker is `loadgen stub-broker`, in the runner pod. `up` takes for each a sample of production's record of the named day (`--chat-sample`, `--gateway-sample`, `--broker-sample`, each at most 1 MiB), or the words that state that record lacks the day (`--chat-no-record`, `--gateway-no-record`, `--broker-no-record`), and the stand-in then answers after its stated fallback; under `--github-fake`, the merge window's stand-in takes `--merge-window-sample` or `--merge-window-no-record` alike.
   People sign in to the copy's Dispatch as production's do, with Google: the copy sets production's `DISPATCH_SIGNIN_*` settings, whose issuer `https://accounts.google.com` each Dispatch pod alone resolves to `loadgen stub-identity` in the runner pod (its Service's cluster IP in the pods' host aliases, its certificate, made for the run, in `SSL_CERT_DIR`), with the run's own client, secret and domain.
   Every `loadgen` and `browsertype` of the runner and the open-documents drive signs its people in there through the server's `/auth/start` and `/auth/callback` (`LOADTEST_SIGN_IN_ISSUER`, `loadtest/signin`), and sends the session's cookies, so the server's cookie check and its hourly confirmation run on each request; `up --identity-sample FILE` gives production's sign-ins of the named day (Dispatch's `/auth/callback` lines that answered 302), from which each answer of the stand-in's token endpoint takes its time, or `--identity-no-record WHY` states why that record lacks the day, and the stand-in then answers after its stated fallback of 1 s.
   The header form (`DISPATCH_IDENTITY=header:X-Dispatch-User`) stays where no issuer runs: the local stack (`stack.sh`, `run-step.sh`, `results-load.sh`), the VM driver (`vm/vm.sh`), and the tests that start Dispatch so.
   Each step writes *layout.json* (the layout, each Deployment and each pod's roles), *background-start.json* and *background-end.json*, *stand-ins.json* (each stand-in's answer time, sampled or its fallback), *pods-window-start.json* and *pods-window-end.json* (every pod of the run as kubectl lists it as the window opens and at its end, from which the judge counts restarts), and, with `--rollout-at`, *rollout.json* (the migrate Job's completion and each pod's build, start, readiness and deletion). The judge's report renders them; `cluster.sh --help`, "Output files", gives their fields.
   The log also holds the copy's Deployments, pods and endpoints as the window starts, and each Deployment's rollout history after a roll.

3. After the Job ends, read its run ID and time bounds. Run the judge with access to the Job's log. It verifies and reassembles the inputs from the log, reads the database's CPU (*db-cpu.json*, or, for a Cloud SQL database, Cloud Monitoring by `-instance`), then writes *REPORT.md* and *report.json*, and exits 0 when every gated measure passes, 1 naming each failure and 2 naming each unmeasured one. `-floors tenfold` gates the load lines.

   ```bash
   packages/envoy/loadtest/stack.sh loadgen judge -floors tenfold \
     -step "$step_dir" -job "$job_name" -namespace dispatch-scratch \
     -project "$cloud_project" -run "$run_id" -from "$job_start" -to "$job_end"
   ```

   Use `packages/envoy/loadtest/stack.sh loadgen job-files-fetch -h` to fetch the framed files without judging them. Use `packages/envoy/loadtest/stack.sh loadgen effects -h` for the write-effects verdict.
   The run's copy and its disk are deleted with the run.

### Runs of the migrate step, the layout, the background work and the roll

These four runs use a seed, not production's data: `tenfold --seed` writes the harness's seed into the copy's Postgres pod in place of the restore (`loadgen seed`, `seed-refs` and `seed-finish`, as `cluster.sh seed` does).
It then copies the seed at multiple 1 (`--seed-multiple N` for more) with no private project, taking the seed's own creation time as the copy's snapshot.
Nothing of production's database reaches the run, and no dump is needed; the replayed mix is step 1's request mix.
Each run is one `run-job` manifest in `dispatch-scratch`, in-cluster, judged as in step 3; `<up's flags>` are the in-cluster flags of step 2 without the dump's, and `--pg-cpu 8 --pg-memory 32Gi --pg-compute-class none`.
The seed needs no Postgres at production's tier, the default, and an Autopilot cluster refuses a pod above 30 CPU or 110Gi unless a ComputeClass of its own admits it.
Give each image by digest: the build under test as `--dispatch-image`, an older build as `--seed-image`, and a roll's second build as `--to-image`, beside its commit as `--to-commit`.

`c-copy-migrate` makes the seed with an older build whose migrations are behind the build under test (`--seed-image`). It then starts the build that carries `envoy-dispatch migrate` on that seed, so its migrate Job migrates the seed forward before any of its servers starts.
Its log gives the migrate Job's completion time beside each server pod's start time.
Its negative control is the same run with `--no-migrate-job`.

```bash
packages/envoy/loadtest/cluster/cluster.sh run-job \
  --name "$job_name" --namespace dispatch-scratch --image "$loadtest_image" \
  --active-deadline-seconds "$deadline_seconds" -- \
  tenfold --namespace dispatch-scratch <up's flags> \
  --file-store-no-record "$file_store_why" --legion-sample "$legion_sample" \
  --dispatch-image ghcr.io/cybermonklabs/legion/envoy@sha256:<digest of the build with migrate> \
  --seed --seed-image ghcr.io/cybermonklabs/legion/envoy@sha256:<digest of an older build> \
  --mix "$mix_file" --rate-multiple 1 --session-multiple 1 --mix-hour peak --duration 5m \
  > "$job_manifest"
```

`c-copy-roles` runs a short step with the roles apart, on a build that carries the role setting.
Its negative control is the same run with `--layout all` in place of `--layout split --api-replicas 2 --worker-replicas 1`, since `up` refuses every `--api-*` and `--worker-*` flag under `--layout all`.

```bash
packages/envoy/loadtest/cluster/cluster.sh run-job \
  --name "$job_name" --namespace dispatch-scratch --image "$loadtest_image" \
  --active-deadline-seconds "$deadline_seconds" -- \
  tenfold --namespace dispatch-scratch <up's flags> \
  --file-store-no-record "$file_store_why" --legion-sample "$legion_sample" \
  --dispatch-image ghcr.io/cybermonklabs/legion/envoy@sha256:<digest of a build with roles> \
  --seed --layout split --api-replicas 2 --worker-replicas 1 \
  --mix "$mix_file" --rate-multiple 1 --session-multiple 1 --mix-hour peak --duration 10m \
  > "$job_manifest"
```

`c-copy-background` runs two steps from restores of one seed, at multiple 1 and then at multiple 10, each after the pre-window phase (`replay-mix --background-multiple`), whose counts the raise of each re-mark loop needs.
The step at multiple 10 takes the step at multiple 1's *background-start.json* as `--background-base`.

`c-copy-rollout` rolls to a second build, `$to_commit`, at the step's midpoint with the roles apart. Both builds carry the migrate step and the role setting. Its negative control is the same run with `--grace-seconds 0 --prestop-seconds 0`.

```bash
packages/envoy/loadtest/cluster/cluster.sh run-job \
  --name "$job_name" --namespace dispatch-scratch --image "$loadtest_image" \
  --active-deadline-seconds "$deadline_seconds" -- \
  tenfold --namespace dispatch-scratch <up's flags> \
  --file-store-no-record "$file_store_why" --legion-sample "$legion_sample" \
  --dispatch-image ghcr.io/cybermonklabs/legion/envoy@sha256:<digest of the first build> \
  --seed --layout split --api-replicas 2 --worker-replicas 2 \
  --mix "$mix_file" --rate-multiple 1 --session-multiple 1 --mix-hour peak --duration 20m \
  --rollout-at 10m --to-commit "$to_commit" \
  --to-image ghcr.io/cybermonklabs/legion/envoy@sha256:<digest of the second build> \
  > "$job_manifest"
```

## The GitHub fake and the results check

`loadgen github-fake` is the load stack's GitHub.
It answers each REST call and each GraphQL query Dispatch's code sends at the delay of a sample of real GitHub reads, or at once, with one installation for each owner of the copy's repositories and the rate-limit headers of production's installation; its test reads those calls and queries from Dispatch's code, so a new one with no answer fails it.
It answers 501, and counts as unhandled, a path it has no route for and a GraphQL query it cannot read or answer, such as one that asks for a field it does not hold.
It counts every other request by endpoint and token, and each installation's two budgets, and serves the counts to the run, which reads them at the window's start and end.
On the cluster copy, `cluster.sh up --github-fake sample|0 --github-fake-image <ref>` runs it beside the copy and gives the copy's Dispatch a throwaway App that calls it.
With it, the copy also runs production's merge window for the window's repositories it holds under their names, whose conflict questions `loadgen stub-merge-window` answers at times drawn from `--merge-window-sample`, production's worker's answers of the named day, or else after a stated 1 s; and the copy's listener runs production's GitHub route with `ENVOY_CI_VERIFY=on` and a throwaway webhook secret kept in state.json.

The copy keeps each pull request head once, so `loadgen pr-heads` writes each replica issue's heads as its source issue holds them, at the shas the fake answers, and lists every head in *seeded-heads.json*. The fake (`-pg-file`) reads the copy's open and merged heads from the copy's database at its start: it lists each repository's open pull requests, answers each at its head's sha, and finds its merged ones in a search of merged pull requests.
With `--ci-revisions-seed`, `loadgen ci-revisions-seed` then publishes each head's CI revision with the check runs the fake answers, waits until Dispatch has taken every one, and reads the results of a sample of the heads' issues back.

`results-load.sh` runs the results check on one machine: its own NATS, listener, token issuer, fake and the Dispatch binary named, a small project with heads and checks, the results route at a low rate with half its reads moved to the checks route, and the judge.
At ten times, the same parts run in `tenfold` with `--github-fake`, `--github-fake-image`, `--ci-revisions-seed` and `loadgen run`'s `-mix-change`.
`results-load.sh --help` gives both.

The merges driver is three flags of `loadgen run`, beside `-github-fake`: `-merges-per-day N` publishes N merges a day as an open-loop Poisson process (1,450 is ten times the live hub's window), each a pull request envelope closed and merged by an author of the copy's delivery population, which the fake is told of first so the server's read of the pull request finds it merged, and the completed run of the deploy workflow on the notification stream; `-merge-heads` names *seeded-heads.json*, whose open heads of the copy's deploy repository it merges; and `-merge-views N` holds N delivery views open on `/ws/live` meanwhile.
The run writes *merges.json*, and `loadgen run -h` gives the rest.

## The limits the judge holds

`loadgen judge` writes one line a measure in *REPORT.md* and *report.json*: its state (pass, fail or unmeasured), its value, its limit and, for a percentile or a share, the counts it was decided on.
*report.json* also says whether the measure is gated (it decides the verdict) or reported, and why a line is unmeasured.
A measure the run cannot read is *unmeasured*, never a pass.

| Measures | Limit |
| --- | --- |
| `family.<family>.<kind>.p95`, `family.<family>.<kind>.p99` | For each family and kind (its reads, or its writes) the run's plan sent: at most 1 s and 2.5 s for search, 0.3 s and 1 s for a read, and 0.5 s and 2 s for a write, gated; unmeasured with no request in the window. |
| `family.<family>.<kind>.5xx_rate` | At most 1 answer in 1,000 a 5xx, for each family and kind the run's plan sent, gated. |
| `route.<method> <pattern>.p95`, `route.<method> <pattern>.p99`, `route.<method> <pattern>.5xx_rate` | The limits of the route's family and kind and at most 1 answer in 1,000 a 5xx, alone, for each route the run's plan sends at more than 1,000 requests a day of the named day but `GET /api/v1/projects/{key}/artifacts`, gated. |
| `errors.all.5xx_rate` | At most 1 answer in 2,000 a 5xx over every request the server timed, gated. |
| `live.<path>.p99` | At most 1 s from an event's commit to its delivery on each path the server times (`events.DeliveryPaths`: a live socket's fresh frame, `socket`, and Envoy's bus acknowledging its publish, `bus`), gated; unmeasured with no delivery in the window. |
| `results.p95`, `results.p99` | At most 0.3 s and 1 s over the results family (`GET /api/v1/issues/{key}/results` and `GET /api/v2/issues/{key}/checks` together), gated; unmeasured under 1,000 requests; each route's p95 and p99 are reported. |
| `results.5xx_rate` | At most 1 answer in 1,000 a 5xx, gated, under the same floor. |
| `results.github_requests_per_read` | At most 0 GitHub calls a results read, from Dispatch's GitHub call counter under the caller kind `results`, gated, in a run that names the fake. |
| `github.<installation>.<core\|graphql>.calls_per_hour` | At most 50% of the installation's hourly limit, gated. |
| `github.<installation>.<core\|graphql>.busiest_hour` | At most 80% of the limit, gated for a window of one hour and reported for any other. |
| `github.<installation>.<core\|graphql>.f349` | At most 40% of the limit, reported. |
| `github.app.calls_per_hour` | The App's own calls an hour, reported with no limit. |
| `github.fake.unhandled` | At most 0 requests the fake answered 501 since it started, the server's start included (a path it has no route for, or a GraphQL query it cannot read or answer), gated, in a run that names the fake; unmeasured when the run did not read the fake's counts at both ends of a measured window. |
| `run.dump_age_hours` | At most 24 hours from the dump's snapshot to the run's start, gated under `-floors tenfold`. |
| `load.rate_multiple` | The run's rate multiple at least R2's of the kept mix, the one at which the busiest hour of the lines the replay offers reaches 3,340 requests a second, rounded up to one decimal (`loadgen replay-plan -source mix` prints it as `tenfold`), gated under `-floors tenfold`. |
| `load.peak_offered_rps`, `load.day_rps`, `load.live_sessions` | At least 3,340 requests a second over the measured hour, 1,819 a second over the day, and 22,890 live sessions, the listener's `envoy_active_sessions` at the window's end, gated under `-floors tenfold`; the sessions unmeasured where the run could not read the listener. |
| `load.sent_over_offered`, `load.live_sessions_over_scheduled` | At least 0.95 of the schedule sent, and at least 0.95 of the scheduled live sessions held, gated under `-floors tenfold`. |
| `db.cpu.p95_1m`, `db.cpu.max_1m` | The database's CPU over its limit in 1-minute means: p95 at most 0.65 and the highest at most 0.85, from the Postgres pod's samples (*db-cpu.json*) or, for a database outside the pod, Cloud Monitoring (*cloudsql-cpu.json*), gated; unmeasured with no CPU file, no sample, or samples of fewer than 90% of the window's minutes. |
| `deploy.write.p95`, `deploy.write.p99` | At most 0.5 s and 2 s over `POST /api/v1/deploys` and `POST /api/v2/deploys` together, gated; unmeasured under 100 writes. |
| `deploy.open_checks.ratio` | The copy's open issues with a live production or graph result over the source's, at least the copy's multiple, gated. |
| `deploy.lock_wait.max` | At most 2 s for the longest run of 1 s samples in which one backend waits on the deploy lock, gated; unmeasured when over 5% of the lock sampler's reads failed. |
| `hub.dirty_age.p99`, `hub.recompute.p95`, `hub.recompute.p99` | At most 3 s, 0.3 s and 1 s, from the live hub's dirty-age and recompute series, gated; each unmeasured under 100 observations. The recompute series times each recompute of a view and not the hub's expiry of a view, which encodes and sends it with no recompute, and each recompute line of *report.json* says so. |
| `hub.merges.unacked` | At most 0 envelopes the stream did not acknowledge, of the two each merge publishes: one it refused, one whose publish failed, one of a merge the fake refused to be told of, which is not published, or one with no acknowledgement a minute after the last merge, gated. |
| `hub.views`, `hub.github_requests_per_changed_head` | The delivery views the run opened (`-merge-views`), with how many a snapshot answered; and the requests the fake answered in the window over the merges published, unmeasured without the fake's counts at both ends of the window or with no merge; both reported. |
| `pods.restarts` | At most 0 container restarts in the window, from the run's pods listed at the window's start and end (*pods-window-start.json*, *pods-window-end.json*), each restarted container named with the reason its run ended, gated, in a run whose `summary.json` names its `pod_restarts` part. |
| `effects.lost`, `effects.doubled`, `effects.number_gaps`, `effects.cross_project_cycles`, `effects.out_of_order`, `effects.missed_frames` | At most 0 each, in a run that drove a mix: each acknowledged write in the database once, each project's created issue numbers dense and unique, no `blocked_by` cycle across projects, and each live subscriber's frames complete and in order (`loadgen effects -h`), gated; the number gaps, order and missed frames unmeasured where the run holds nothing to judge them on, and the cycle line reported, not gated, with its reason in a run that created no `blocked_by` link, as the replay creates none. |
| `probe.<family>.leaks` | At most 0 items, counts, ranks or events of the project the probe's reader may not see, for each family, gated, in a run with `-probe`; unmeasured where the family's control read failed. |

The deploy lines appear when the mix holds a deploy write, and the hub lines for a run with *merges.json*.
A part the run ran, as `summary.json`'s `parts` names it (`probe`, `github_fake`, `merges`, `effects` from `loadgen run`'s flags, and `pod_restarts` and `pg_statements` from its `-step-parts`), whose file the step lacks gives its lines unmeasured, naming the file.
An entry the replay sent under 0.95 of its offer (`summary.json`'s `unmeasured_entries`) leaves every line over its route unmeasured: its family and kind's, its route's, the results or deploy lines it belongs to, and `errors.all.5xx_rate`.
Without `-floors tenfold` the load lines are reported and not gated.
`loadgen judge` exits 0 when every gated line passes, 1 naming each that fails, 2 naming each unmeasured where none fails, 3 for an input it could not read or write and 4 for a flag it refused.
`GET /api/v1/projects/{key}/artifacts` has no gated line of its own: it is judged only with its family.
Its p95 and p99 over the window and its largest answer in the copy's request lines are reported, each on a line of the table and together on one line below it.
The judge's other lines are reported: the count, p50 and 5xx count of each family and kind and of each route of more than 1,000 requests a day, each pool's acquire p99, live delivery's p50 and the deliveries whose commit stamp did not come within 60 s, the outbox's oldest unsent age, the database's lock waits, disk operations and top statements, the replay's counts for each mix entry, and each family's p95 beside its request lines' p95.
`loadgen judge` writes no `open_docs.*` line: `loadgen open-docs-judge` judges the open documents on its own, and its `-h` gives each of its clauses and their limits.

## Command help

The executables accept both `--help` and `-h`.
For the generator examples, run the local setup first to build its binary.
The browser typing command, `natsmem` and `webhook-corpus` can be built and run directly with Go; `natsmem` and `webhook-corpus` print their help on stderr.

| Program or helper | From the repository root |
| --- | --- |
| loadgen | `packages/envoy/loadtest/stack.sh loadgen --help` lists every command. `packages/envoy/loadtest/stack.sh loadgen <command> -h` describes a command and its flags. |
| browsertype | `go -C packages/envoy run ./loadtest/browsertype --help` |
| natsmem | `go -C packages/envoy run ./loadtest/natsmem -h` |
| cmd/webhook-corpus | `go -C packages/envoy run ./loadtest/cmd/webhook-corpus -h`, and the same with `mix -h` or `scan -h` for its two subcommands; [its README](cmd/webhook-corpus/README.md) gives each form's flags, inputs and exit statuses. |
| stack.sh | `packages/envoy/loadtest/stack.sh --help` |
| run-step.sh | `packages/envoy/loadtest/run-step.sh --help` |
| run-series.sh | `packages/envoy/loadtest/run-series.sh --help` |
| restart-step.sh | `packages/envoy/loadtest/restart-step.sh --help` |
| polls-limits.sh | `packages/envoy/loadtest/polls-limits.sh --help` |
| polls-check.sh | `packages/envoy/loadtest/polls-check.sh --help` |
| results-load.sh | `packages/envoy/loadtest/results-load.sh --help` |
| cluster/cluster.sh | `packages/envoy/loadtest/cluster/cluster.sh --help` |
| cluster/render-nats.sh | `packages/envoy/loadtest/cluster/render-nats.sh --help` |
| vm/vm.sh | `packages/envoy/loadtest/vm/vm.sh --help` |
| vm/sample.sh | `packages/envoy/loadtest/vm/sample.sh --help` |
| [common.sh](common.sh) | Sourced, not executable. Its header documents shared setup, locking, CPU checks and step-window helpers. |
| [replay.sh](replay.sh) | Sourced, not executable. Its header documents replay helpers. `packages/envoy/loadtest/stack.sh --help` lists the replay entry points. |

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
| [Loop-seed TSV](proposals-64796913-byid.tsv) | Proposal input for the spec-loop seed. |
| [Reference sample](refs-sample-2026-10-27.json) | Input shape for seeding document references. |
| [GitHub latency sample](githubfake/github-latency.json) | The real GitHub reads whose times and check-run counts the GitHub fake answers with. |
| [Commit trigger](commit-trigger.sql) | Installs the load-test event commit rows on a test database. |
| [VM configuration example](vm/deployment.example.json) | Placeholder deployment configuration for the VM driver. |
| [Cluster manifests](cluster/manifests/) | Kubernetes templates for the cluster copy. |

## Differences from production

- The local stack shares one host with its generator. Its single Dispatch process, NATS server and listener use a local PostgreSQL 18 behind a latency proxy by default. CPU limits, sandbox and network paths may differ from production, so do not read local results as production capacity numbers.

- The default seed is synthetic. A project replay restores a reconstructed seed, not a live production database. The ten-times run's copy is production's data with its credential columns masked and its private text scrubbed, multiplied, so its largest issues and its spread of sizes are production's. The cluster and VM copies isolate the services but do not reproduce every production dependency.

- By default the cluster copy's database is a Postgres pod at production's major version, CPU and memory, not Cloud SQL: it has none of Cloud SQL's storage layer or agents, and the report names its database as the pod.

- With `--github-fake`, the copy's GitHub is the fake: it answers at a sample's delays and does not hold GitHub's facts, only the shapes Dispatch decodes.
  Without it, the copy has no GitHub App, no fake and no seeded pull request heads.

- The copy calls no model, no merge-window worker and no secrets broker: `loadgen stub-chat` answers the answerer and Rewrite and Define, `loadgen stub-merge-window` the window's conflict questions, and `loadgen stub-broker` the broker's routes Dispatch calls, holding no record, in the shapes Dispatch decodes, each at times drawn from production's record of the named day or at a stated fallback where that record lacks the day.
  A rewrite is the text as it stands and a definition a fixed sentence, and the stand-ins fail no call, since production's failed runs record no time.
  Production records Rewrite's and Define's time per run, with Dispatch's own work in it, so the copy's times for those routes are an upper bound.

- The copy's file store is `loadgen stub-file-store`, which Dispatch's own Cloud Storage client reaches in a universe of the copy's own: each version whose row holds no bytes is read as generated bytes of its recorded size (`loadgen file-store-rewrite` gives its row their hash), and each call waits a stated fallback, since production's record of its bucket holds no answer time; `up --file-store-no-record` gives the words that say so.
  Production's Legion daemons are `loadgen stub-legion`, which `replay-mix` names in each project's Legion setting: it answers each whole read at the times and sizes of `up --legion-sample`, production's whole read lines of the named day, and publishes each project's state events of that day at the run's multiple, each event as one message.

- People sign in at a stand-in of Google, not at Google: production's sign-in settings and the server's own code run, but the copy's Dispatch pods resolve Google's host to the stand-in, and a sampled answer time is that of the server's whole `/auth/callback`, an upper bound of Google's token endpoint's.
  Production runs no IAP door and sets no `DISPATCH_OIDC_*`, so the copy presents no IAP assertion and no cluster's projected token, as production's day holds none (`cluster_settings_test.go`, the stated differences).
  A restored person whose refresh token the dump masks to a plain value would be revoked at boot against the stand-in, which refuses tokens it never issued; the boot gives that 30 s and goes on.
  People sign in before the window, so a window of up to an hour sees their hourly confirmations in one burst at the hour's end, not spread over the hour as production's are.

- Test identities and session delivery approximate real clients. Simulated dashboard streams do not hold a browser's query cache. Document editors only run when requested and do not simulate formatting, deletions or awareness updates.

- The local stack has no production embedding credentials. Some workloads use a stub embedder. Those results do not measure the production embedding service.

- Never use the load generator on production. An explicitly supplied foreign test stack does not get the local reset or process sampling. Commit-derived measurements require the [commit trigger](commit-trigger.sql) and commit-to-delivery latency also requires `track_commit_timestamp`.

## Tests

Run the tests from `packages/envoy`, as CI does. The cluster and VM tests run one part at a time; `--parts` lists them.
`go test -run '^TestLoadgen' ./loadtest/` holds every `loadgen` command to a help that describes it and each of its flags.

```bash
cd packages/envoy
go test ./loadtest/...
bash loadtest/run-step.test.sh
bash loadtest/cluster/cluster.test.sh --parts
bash loadtest/cluster/cluster.test.sh <part>
bash loadtest/vm/vm.test.sh --parts
bash loadtest/vm/vm.test.sh <part>
bash loadtest/vm/sample.test.sh
```
