# Dispatch load test

This harness measures Dispatch and Envoy under load on an isolated stack.
It drives API writes and reads, session notification delivery, and optionally dashboard streams and document editors.
It can also replay captured traffic against a prepared database.
Use the step reports to compare builds, find saturation, or check recovery after a restart.

Choose the workflow that answers your question:

| Workflow | Use it to |
| --- | --- |
| [Local stack](#local-stack) | Compare builds or isolate a failure mechanism on one Linux machine. |
| [Replay](#replay) | Rerun captured project writes against a restored seed, with optional simulated reads. |
| [Cluster copy](#cluster-copy) | Run a load series, soak, or replay on a Kubernetes copy with separate resource limits. |
| [VM deployment](#vm-deployment) | Run the spec-loop workload against dedicated virtual machines and their database. |
| [Ten-times run](#ten-times-run) | Replay a saved production request mix against a multiplied Cloud SQL scratch copy and judge it against the run's limits. |

For past results, see the dated readings in Dispatch: the [historical load-test readings](dispatch://INFRA-514/artifact/loadtest-historical-readings-2026-10-md) (seed timings, the 1x committed-rate spread, replay cores, connect timeouts, the sampler's cost, the quick profile's timing), the [CPU-quota and busy-box readings](dispatch://INFRA-592/artifact/loadtest-readings-cpu-quota-and-busy-box-md), and the [readings of closed issues](dispatch://INFRA-7294/artifact/loadtest-readings-of-closed-issues-md) (disk use, the proxy round trip, the loop-seed rehearsal, the replay's bytes and timings, the stored-order and typing runs, and the document-room steps).
For flags, defaults, environment variables and output definitions, see [Command help](#command-help).

## Requirements

- Use Linux and a quiet machine for local runs. The samplers read Linux process and cgroup data.

- Install the Go toolchain, `uv`, `gcc`, `jq`, `curl`, and `flock`. The local setup installs Postgres and pgvector from the `pgserver` wheel and builds the `btree_gin` extension. It does not need Docker.

- Install `taskset` if you pin the server or generator to a CPU list. The runtime must enforce the affinity mask. `git` is optional for testing the current checkout, but required to build from another commit.

- Allow disk space under `LOADTEST_ROOT` for binaries, Postgres data and templates, and the reports, logs and profiles for every step you keep. The root defaults to a directory named `dispatch-loadtest` under `TMPDIR` (or the system temporary directory).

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

### Read a step

Start with the step's *TABLES.md*, then use the raw summaries, logs and profiles to explain what changed.
The default location is under the runs directory in `LOADTEST_ROOT`, in a subdirectory named for the step.
If a step never opened its measurement window, look for the adjacent file ending in *.not-run.json*.
A step marked *set aside* cannot count as a pass or a failure: the generator did not keep or record its schedule.
An unmeasured table cell is not a measured zero.

```bash
packages/envoy/loadtest/stack.sh loadgen tables -h
packages/envoy/loadtest/stack.sh loadgen step-check -h
```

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

Use a dedicated namespace with permissions to create, inspect and delete the copy's resources, including its workloads, Services, Secrets and volumes.
Check that the namespace quota fits the totals in `packages/envoy/loadtest/cluster/cluster.sh --help` and that the storage class can provision the volumes.
From the worker, provide `kubectl`, `gh`, and read access to the deployment repository. The script's help lists the remaining tools and prebuilt-binary options.
Supply the Dispatch commit whose image is available, and use the deployment's Postgres major version.
If the commit lacks the stored-order checker, provide its source commit as described in help.

Run the quick profile first:

```bash
packages/envoy/loadtest/cluster/cluster.sh all \
  --namespace "$test_namespace" --storage-class "$storage_class" \
  --dispatch-commit "$dispatch_commit" --pg-major "$pg_major" \
  --production-repo "$deployment_repo" --profile quick
```

`all` brings up the copy, seeds it, runs the series and soak, runs the replay phases when usable inputs are available, collects results and tears down the copy.
Choose the full profile for the longer windows and refinement steps.
The cluster copy uses a runner pod for load and a separate Postgres pod, listener, and three-pod NATS hub.
The runner uses credentials made for this copy.

To drive one step manually, bring up the copy with the same deployment flags. Then seed, run the step, collect, and tear down:

```bash
packages/envoy/loadtest/cluster/cluster.sh up \
  --namespace "$test_namespace" --storage-class "$storage_class" \
  --dispatch-commit "$dispatch_commit" --pg-major "$pg_major" \
  --production-repo "$deployment_repo"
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
The load-test Job writes only to dedicated scratch instances. It does not create or delete the Cloud SQL instances and must never target production.
Use the approved scratch-copy process to create the multiply and ranking copies at the same recovery point and install their DSN Secrets in the test namespace.
The cluster driver checks the targets before allowing Dispatch to start.

1. Fetch a day's request mix with read-only access to the request log and monitoring data. This reads production telemetry, not the database or workload API. Run on a worker whose metadata service provides Google Application Default Credentials. The stack wrapper clears the caller's credential environment.

   ```bash
   packages/envoy/loadtest/stack.sh setup
   packages/envoy/loadtest/stack.sh loadgen mix-fetch \
     -from "$day_start" -to "$day_end" -out "$mix_dir" \
     -view "$request_log_view" -project "$cloud_project" \
     -sessions-query "$sessions_query" -prometheus-api "$prometheus_api"
   ```

2. Set `mix_file` to the generated mix JSON and export `LEGION_ISSUE` for the run lock. Supply the scratch Secret names, the expected scratch instance prefix, and the production address to reject. Set the Job, Dispatch and listener images to digest references. `run-job` prints the manifest, including the local mix file as a ConfigMap. Send it through the authorized Job submission process for the scratch namespace.

   ```bash
   packages/envoy/loadtest/cluster/cluster.sh run-job \
     --name "$job_name" --namespace "$test_namespace" --image "$loadtest_image" \
     --active-deadline-seconds "$deadline_seconds" -- \
     tenfold --namespace "$test_namespace" --database cloudsql --storage-class "$storage_class" \
     --dispatch-commit "$dispatch_commit" --dispatch-image "$dispatch_image" \
     --listener-image "$listener_image" --pg-major "$pg_major" \
     --dsn-secret "$copy_secret" --rank-dsn-secret "$rank_secret" \
     --prod-address "$production_address" --instance-prefix "$scratch_prefix" \
     --recovery-point "$recovery_point" --private-projects "$private_project_keys" --multiple 10 \
     --mix "$mix_file" --rate-multiple 10 --session-multiple 10 --mix-hour peak --duration 1h \
     > "$job_manifest"
   ```

   The Job brings up the copy, prepares the multiplied data, runs the mix, and tears down its Kubernetes resources.
   To use an already completed copy, replace `--multiple`, `--private-projects`, `--rank-dsn-secret`, and `--recovery-point` with `--reuse-copy` and its copy record. The Job checks that the record matches a completed copy.
   The replay can include the access probe and, when required, failure or rollout scenarios. See `packages/envoy/loadtest/cluster/cluster.sh replay-mix --help`.

3. After the Job ends, read its run ID and time bounds. Run the judge with access to the Job's log and the copy's Cloud SQL metrics. It verifies and reassembles the inputs from the log, reads the database CPU series, then writes *REPORT.md* and *report.json*.

   ```bash
   packages/envoy/loadtest/stack.sh loadgen judge \
     -step "$step_dir" -job "$job_name" -namespace "$test_namespace" \
     -project "$cloud_project" -run "$run_id" -instance "$scratch_instance" \
     -from "$job_start" -to "$job_end"
   ```

   Use `packages/envoy/loadtest/stack.sh loadgen job-files-fetch -h` to fetch the framed files without judging them. Use `packages/envoy/loadtest/stack.sh loadgen effects -h` for the write-effects verdict.
   Once you have the reports, remove the scratch instances through the process that provisioned them.

## Command help

The executables accept both `--help` and `-h`. For the generator examples, run the local setup first to build its binary. The browser typing command can be built and run directly with Go.

| Program or helper | From the repository root |
| --- | --- |
| loadgen | `packages/envoy/loadtest/stack.sh loadgen --help` lists every command. `packages/envoy/loadtest/stack.sh loadgen <command> -h` describes a command and its flags. |
| browsertype | `go -C packages/envoy run ./loadtest/browsertype --help` |
| stack.sh | `packages/envoy/loadtest/stack.sh --help` |
| run-step.sh | `packages/envoy/loadtest/run-step.sh --help` |
| run-series.sh | `packages/envoy/loadtest/run-series.sh --help` |
| restart-step.sh | `packages/envoy/loadtest/restart-step.sh --help` |
| answers-check.sh | `packages/envoy/loadtest/answers-check.sh --help` |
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
| [Replay manifest](replay-2026-10-26.json) | Names and digests for the replay bundle and seed dump. |
| [Replay residual](cluster/replay-residual.md) | Differences between the captured workload and what the cluster replay reproduces. |
| [Outage buckets](outage-2026-10-26-buckets.csv) | Reference input for comparing code-path counts. |
| [Loop-seed TSV](proposals-64796913-byid.tsv) | Proposal input for the spec-loop seed. |
| [Reference sample](refs-sample-2026-10-27.json) | Input shape for seeding document references. |
| [Commit trigger](commit-trigger.sql) | Installs the load-test event commit rows on a test database. |
| [VM configuration example](vm/deployment.example.json) | Placeholder deployment configuration for the VM driver. |
| [Cluster manifests](cluster/manifests/) | Kubernetes templates for the cluster copy. |

## Differences from production

- The local stack shares one host with its generator. Its single Dispatch process, NATS server and listener use local Postgres behind a latency proxy by default. The local stack runs PostgreSQL 16.2 (the `pgserver` wheel), while production Dispatch runs PostgreSQL 18 since 2026-10-28 (`POSTGRES_18`). Local runs compare before and after on one version; absolute numbers on PostgreSQL 18 come from the cluster load test. CPU limits, sandbox and network paths may also differ from production, so do not read local results as production capacity numbers.

- The default seed is synthetic. A project replay restores a reconstructed seed, not a live production database. The cluster and VM copies isolate the services but do not reproduce every production dependency.

- Test identities and session delivery approximate real clients. Simulated dashboard streams do not hold a browser's query cache. Document editors only run when requested and do not simulate formatting, deletions or awareness updates.

- The local stack has no production embedding credentials. Some workloads use a stub embedder. Those results do not measure the production embedding service.

- Never use the load generator on production. An explicitly supplied foreign test stack does not get the local reset or process sampling. Commit-derived measurements require the [commit trigger](commit-trigger.sql) and commit-to-delivery latency also requires `track_commit_timestamp`.

## Tests

Run the tests from `packages/envoy`, as CI does. The cluster and VM tests run one part at a time; `--parts` lists them.

```bash
cd packages/envoy
go test ./loadtest/...
bash loadtest/common.test.sh
bash loadtest/run-step.test.sh
bash loadtest/answers-check.test.sh
bash loadtest/cluster/cluster.test.sh --parts
bash loadtest/cluster/cluster.test.sh <part>
bash loadtest/vm/vm.test.sh --parts
bash loadtest/vm/vm.test.sh <part>
bash loadtest/vm/sample.test.sh
```
