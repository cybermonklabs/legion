# lib/rig-services.sh

The parts of a scratch rig on one box that the stage proofs starting one of their own start alike: [`claude-backend-tmux.sh`](../claude-backend-tmux.md) and [`single-node-acceptance.sh`](../single-node-acceptance.md).
Each caller keeps its own daemon route, App route and Envoy settings.
It is sourced, never run, after [`lib/rig.sh`](rig.md#librigsh) and the caller's `fail`.

- `rig_service_wait`, 300: the seconds a container started here is given to serve, since a loaded docker daemon takes minutes to start one.

- `session_environment_names` prints the exported names of an Oh My Pi session's own environment that a rig's processes must not inherit: `PI_*`, `OMP_*`, `OMPCODE`, `ENVOY_*`, `DISPATCH_*`, `LEGION_*` but the run's own inputs (`LEGION_E2E_*`, `LEGION_OMP_PATH`), `GH_CONFIG_DIR`, `GH_TOKEN`, `GH_HOST` and `GIT_CONFIG_*`.
  `claude-backend-tmux.sh` unsets them in a role's process; `single-node-acceptance.sh` starts its daemon without them.

- `start_docker_postgres` starts the run's Postgres as the container `pg_container` names, the pg_textsearch image CI's Postgres services run, with its data on a tmpfs, `--cpus 2 --memory 2g` and its password in an `--env-file`, and makes the daemon's database `legion` beside Dispatch's.
  It sets `rig_postgres_creating` before the create and clears it once docker answers an id, which it keeps in `rig_postgres_id`, so a teardown knows a create docker answered no id for; then `port_pg` and `pg_url`.

- `start_scratch_dispatch BINARY` starts a Dispatch built with `-tags testhooks` on a held port, on the run's Postgres, NATS and listener (`listener_host` and `port_listener`, the caller's), trusting `X-Dispatch-User` as a scratch Dispatch does, with a scratch home, none of `app_key_unsets` and `rig_path`, and sets `dispatch_base`.

- `scratch_legion_config` prints the `legion.yaml` keys every scratch rig's daemon takes: the run's project, port, store, state directory, Oh My Pi, Envoy, NATS and Dispatch with `dispatch_token_broker`, the design gate off, `admission_cap: 1` and `worker_wakes_per_minute: 0`.

- `scratch_pane_env [NAME=VALUE...]` prints the `runtime.tmux.pane_env` block: the run's mark (`LEGION_E2E_RUN`), the four XDG base directories under the state directory, and each `NAME=VALUE` given, each value quoted by `jq`.

`lib/claude-backend-choices.test.ts` runs `start_docker_postgres` through `claude-backend-tmux.sh`'s `start_postgres` against a stand-in `docker`, `session_environment_names` through `drop_role_environment`, and `start_scratch_dispatch`, `scratch_legion_config` and `scratch_pane_env` through that script's service and config rows.
