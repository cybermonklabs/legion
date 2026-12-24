# compose-step-setting.sh

- `compose-step-setting.sh`

  Every launcher of Dispatch's server in this checkout passes `DISPATCH_NATIVE_REMOVAL_STEP`, which `envoy-dispatch` refuses to start its server without:
  each file of the launcher list read either sets the step itself, starts the server through a named file that sets it, or starts no server, for a reason the table gives;
  `dispatch.compose.yml` renders the step `off` with no settings file;
  and a server started from `packages/envoy/scripts/dev-stack.sh`, from the load tests' `packages/envoy/loadtest/stack.sh`, and from `start_scratch_dispatch` of [`lib/rig-services.sh`](lib/rig-services.md), the Dispatch start of [`single-node-acceptance.sh`](single-node-acceptance.md), answers `/healthz` with `native_removal.setting` `false`, the value `off`.

```sh
LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  bash scripts/e2e/compose-step-setting.sh     # → "compose step setting e2e: PASS in <n>s", exit 0
```

On a GitHub-hosted runner, at a pushed branch (the [hosted runner guide](github-hosted-runner.md#proof-scripts)):

```sh
gh workflow run e2e.yaml --ref <branch> -f script=compose-step-setting -f "request_id=$(uuidgen)"
```

It runs on a Linux x86-64 host with `docker` and its `compose` plugin, `go`, `git`, `jq`, `curl`, `python3` (for [`lib/held-port.py`](lib/held-port.md#libheld-portpy)) and `bash` 5.1 or newer, and with `sudo` and `apt` when PostgreSQL 18 is not installed.
Its row in `.github/e2e-scripts.json` is `dispatch_only`: the list read holds a checkout's launchers to the table written for that checkout, so a launcher that a later change adds fails it until a row names it, and the proof is run at the head it judges.

Each item below names an input and its default, then what it means.

- `LEGION_TEST_PG_DSN`, else `DATABASE_URL` — required

  the PostgreSQL server `dev-stack.sh` makes and drops its two databases on, as that script's own usage says.

- `COMPOSE_STEP_SETTING_EVIDENCE_DIR` — a directory under the run's scratch directory

  where the run writes its evidence: `list-read.txt`, `compose-config.yml`, one `healthz-<start>.json` for each start, and `logs/`, each process's log.
  `dev-stack.sh`'s exports, which carry its scratch tokens, stay in the scratch directory.
  The scratch directory goes on a pass; on a failure, the run prints the last 40 lines of each log.

The run's checks, in order:

1. `compose-render` runs `docker compose config` over `packages/envoy/deploy/compose/dispatch.compose.yml` with placeholder values of its required settings and an empty settings file, so that no secret is printed, and requires the step's rendered value `off`.
   Where the compose file holds the NATS credential setting `NATS_SERVICE_TOKEN_FILE`, it prints that setting's rendered value too.

2. `dev-stack` starts `dev-stack.sh`, waits for its exports, and reads `/healthz` of the Dispatch they name.
   Where `dev-stack.sh` exits first, the run prints the lines of its log that name the step: `dev-stack.sh` prints Dispatch's log when Dispatch exits at its start.

3. `acceptance-rig` starts PostgreSQL in a container with `start_docker_postgres`, builds `envoy-dispatch` with `-tags testhooks` as `single-node-acceptance.sh` does, and calls `start_scratch_dispatch` with `DISPATCH_NATS_DISABLED=1`, since no NATS and no Envoy listener run here; it starts no agent.

4. `loadtest-stack` installs PostgreSQL 18 from PGDG when it is missing, with the pgvector and pg_textsearch 1.5.1 packages that `bazel/postgres/extensions.bzl` pins, checked against their sums, and PGDG's key checked against the sum `.github/docker/browser.Dockerfile` pins.
   It then runs `stack.sh setup` and `stack.sh start`, makes an empty `dispatch_seed` database in the stack's PostgreSQL, migrates it with the stack's own `envoy-dispatch migrate`, and runs `stack.sh reset`, which installs the commit trigger on a copy of that template and starts Dispatch from it, as each load-test step does.
   The migrated empty template stands in for `stack.sh seed`, whose writes take tens of minutes and have no bearing on the server's start.

5. `list-read` runs `git grep -l -E 'envoy-dispatch|[.]/cmd/dispatch|dispatchd' -- '*.sh' '*.ts' '*.yml' '*.yaml' ':!**/.changes/**'` from the checkout's root, and reads `scripts/e2e/testdata/compose-step-setting/launchers.tsv`: one tab-separated row of each listed file, `path`, `kind` and `detail`.
   A `sets` row prints each line of the file that names the step, a comment's left out; a `via` row prints those lines of the file its detail names, the file that sets the step for that start (a helper, a stack file or a test's helper); a `none` row prints its reason.
   The check fails, naming each, on a listed file with no row, a row of a file the read does not list, a `sets` or `via` row whose file holds no such line, a `none` row with no reason, and any other kind.
   It runs last, so that a start whose launcher lost the step fails at that start, with the server's own refusal.

Its negative controls are two changes made in a scratch commit at a branch that no pull request reads:
remove the step's line from `dev-stack.sh`'s Dispatch start, and the `dev-stack` check fails with the server's refusal naming `DISPATCH_NATIVE_REMOVAL_STEP`;
remove the step's line from a launcher a `sets` row names, and the `list-read` check fails, naming that file.
