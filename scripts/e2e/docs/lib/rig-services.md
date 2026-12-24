# lib/rig-services.sh

[`single-node-acceptance.sh`](../single-node-acceptance.md) and [`lib/tmux-deployment.sh`](tmux-deployment.md) share the PostgreSQL container and Dispatch starts.
The callers keep their own daemon routes, App routes and Envoy settings.

- `rig_service_wait`, 300: the seconds a container started here is given to serve, since a loaded docker daemon takes minutes to start one.

- `session_environment_names` prints the exported names of an Oh My Pi session's own environment that a rig's processes must not inherit: `PI_*`, `OMP_*`, `OMPCODE`, `ENVOY_*`, `DISPATCH_*`, `LEGION_*` but the run's own inputs (`LEGION_E2E_*`, `LEGION_OMP_PATH`), `GH_CONFIG_DIR`, `GH_TOKEN`, `GH_HOST` and `GIT_CONFIG_*`.
  `single-node-acceptance.sh` keeps them in the driver for its proof human's `gh` and starts the daemon without them.

- `start_docker_postgres` starts the run's Postgres as the container `pg_container` names, the pg_textsearch image CI's Postgres services run, with its data on a tmpfs, `--cpus 2 --memory 2g --shm-size 1g` and its password in an `--env-file`, and makes the daemon's database `legion` beside Dispatch's.
  It sets `rig_postgres_creating` before the create and clears it once docker answers an id, which it keeps in `rig_postgres_id`, so a teardown knows a create docker answered no id for; then `port_pg` and `pg_url`.

- `start_scratch_dispatch BINARY [VAR=VALUE...]` starts a Dispatch built with `-tags testhooks` on a held port, on the run's Postgres, NATS and listener (`listener_host` and `port_listener`, the caller's), trusting `X-Dispatch-User` as a scratch Dispatch does.
  The server gets a scratch home, `rig_path` and each optional assignment, but receives none of `app_key_unsets`; the helper sets `dispatch_base`.

- `scratch_legion_config [RUNTIME_TOKEN_FILE [CAP]]` prints the `legion.yaml` keys for a scratch daemon.
  The admission cap comes from `CAP`, then `rig_admission_cap`, then 1.
  `RUNTIME_TOKEN_FILE` adds the runtime credential file for architect scenarios.
  `rig_dispatch_daemon_url` overrides the local Dispatch URL, `rig_project_settings` sets the project's YAML mapping, and `rig_child_wait_limit` sets the admission deadline for a waiting child.

- `scratch_pane_env [NAME=VALUE...]` prints the `runtime.tmux.pane_env` block: the run's mark (`LEGION_E2E_RUN`), the four XDG base directories under the state directory, and each `NAME=VALUE` given, each value quoted by `jq`.
