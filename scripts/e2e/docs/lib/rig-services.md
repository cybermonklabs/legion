# lib/rig-services.sh

[`lib/tmux-deployment.sh`](tmux-deployment.md) uses the Dispatch start, and [`claude-backend-tmux.sh`](../claude-backend-tmux.md) the daemon configuration.
The callers keep their own daemon routes, App routes and Envoy settings.

- `pg_dsn DATABASE` prints the URL of one database of the run's Postgres, from `pg_url` and the query `pg_query`.
  Sourcing this file sets `pg_query` to `sslmode=disable`, which `start_postgres` replaces with its socket, and unsets `PGHOSTADDR`, `PGSERVICE` and `PGSERVICEFILE`, which libpq would follow in place of the URL.

- `start_scratch_dispatch BINARY [VAR=VALUE...]` starts a Dispatch built with `-tags testhooks` on a held port, on the run's Postgres, NATS and listener (`listener_host` and `port_listener`, the caller's), trusting `X-Dispatch-User` as a scratch Dispatch does.
  The server gets a scratch home, `rig_path` and each optional assignment, but receives none of `app_key_unsets`; the helper sets `dispatch_base`.

- `scratch_legion_config` prints the `legion.yaml` keys every scratch rig's daemon takes: the run's project, port, store, state directory, Oh My Pi, Envoy, NATS and Dispatch with `dispatch_token_broker`, the design gate off, `admission_cap: 1` and `worker_wakes_per_minute: 0`.

- `scratch_pane_env [NAME=VALUE...]` prints the `runtime.tmux.pane_env` block: the run's mark (`LEGION_E2E_RUN`), the four XDG base directories under the state directory, and each `NAME=VALUE` given, each value quoted by `jq`.
