# lib/rig-services.sh

[`single-node-acceptance.sh`](../single-node-acceptance.md) and [`lib/tmux-deployment.sh`](tmux-deployment.md) share the Dispatch start, and `single-node-acceptance.sh` and [`claude-backend-tmux.sh`](../claude-backend-tmux.md) the daemon configuration.
Only `single-node-acceptance.sh` starts the PostgreSQL container; `lib/tmux-deployment.sh` starts a `legion-testpg` cluster of its own.
The callers keep their own daemon routes, App routes and Envoy settings.

- `rig_service_wait`, 300: the seconds `start_docker_postgres`'s container and `single-node-acceptance.sh`'s compose project are given to serve, since a loaded docker daemon takes minutes to start one.

- `session_environment_names` prints the exported names of an Oh My Pi session's own environment that a rig's processes must not inherit: `PI_*`, `OMP_*`, `OMPCODE`, `ENVOY_*`, `DISPATCH_*`, `LEGION_*` but the run's own inputs (`LEGION_E2E_*`, `LEGION_OMP_PATH`), `GH_CONFIG_DIR`, `GH_TOKEN`, `GH_HOST` and `GIT_CONFIG_*`.
  `single-node-acceptance.sh` keeps them in the driver for its proof human's `gh` and starts the daemon without them.

- `start_docker_postgres` starts the run's Postgres as the container `pg_container` names, from the pinned pgvector-textsearch image, with its data on a tmpfs, `--cpus 2 --memory 2g --shm-size 1g` and its password in an `--env-file`, and makes the daemon's database `legion` beside Dispatch's.
  It sets `rig_postgres_creating` before the create and clears it once docker answers an id, which it keeps in `rig_postgres_id`, so a teardown knows a create docker answered no id for; then `pg_url`.
  The container runs on Docker's default bridge network and publishes no host port ([A container a test starts publishes no host port that Docker chooses](../../../../docs/testing/a-container-a-test-starts-publishes-no-host-port-that-docker-chooses.md)).
  `pg_url` names the container's address there (`docker inspect`) and Postgres's own port, 5432, which the run's clients, all processes of this machine, dial.
  So the start refuses a `DOCKER_HOST`, or with none set the current Docker context's endpoint, that is not a local socket, and a context whose endpoint it cannot read; it dials that address once before it makes the daemon's database, and fails naming the address where this machine cannot reach it, as with a rootless Docker or one on another machine.

- `pg_dsn DATABASE` prints the URL of one database of the run's Postgres, from `pg_url` and the query `pg_query`.
  Sourcing this file sets `pg_query` to `sslmode=disable`, which `start_postgres` replaces with its socket, and unsets `PGHOSTADDR`, `PGSERVICE` and `PGSERVICEFILE`, which libpq would follow in place of the URL.

- `address_answers HOST PORT` succeeds when `HOST:PORT` accepts a TCP connection from this machine within 10 seconds: `start_docker_postgres`'s dial, bounded because a connect to an address nothing routes waits out the kernel's retries, minutes.

- `start_scratch_dispatch BINARY [VAR=VALUE...]` starts a Dispatch built with `-tags testhooks` on a held port, on the run's Postgres, NATS and listener (`listener_host` and `port_listener`, the caller's), trusting `X-Dispatch-User` as a scratch Dispatch does.
  The server gets a scratch home, `rig_path` and each optional assignment, but receives none of `app_key_unsets`; the helper sets `dispatch_base`.

- `scratch_legion_config` prints the `legion.yaml` keys every scratch rig's daemon takes: the run's project, port, store, state directory, Oh My Pi, Envoy, NATS and Dispatch with `dispatch_token_broker`, the design gate off, `admission_cap: 1` and `worker_wakes_per_minute: 0`.

- `scratch_pane_env [NAME=VALUE...]` prints the `runtime.tmux.pane_env` block: the run's mark (`LEGION_E2E_RUN`), the four XDG base directories under the state directory, and each `NAME=VALUE` given, each value quoted by `jq`.
