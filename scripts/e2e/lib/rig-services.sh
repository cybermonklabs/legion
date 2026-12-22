# shellcheck shell=bash disable=SC2154,SC2034 # the run's names (work, pg_container, the ports …) are the caller's; what it sets is the caller's to read
# Sourced, never run: the parts of a scratch rig on one box that the stage proofs starting one of
# their own (claude-backend-tmux.sh, single-node-acceptance.sh) start alike. Each caller keeps its
# own daemon route, App route and Envoy settings. docs/lib/rig-services.md says what each function
# reads and sets. The functions below run after lib/rig.sh (start_held, await_start, until_true)
# and the caller's fail.

# rig_service_wait is the seconds a container started here is given to serve: a loaded docker
# daemon takes minutes to start one.
rig_service_wait=300

# session_environment_names prints, one a line, the exported names of an Oh My Pi session's own
# environment that a rig's processes must not inherit: its session and profile (PI_*, OMP_*,
# OMPCODE), its Envoy and Dispatch (ENVOY_*, DISPATCH_*), its GitHub routing (GH_CONFIG_DIR,
# GH_TOKEN, GH_HOST, GIT_CONFIG_COUNT with its GIT_CONFIG_KEY_<n> and GIT_CONFIG_VALUE_<n>) and its
# Legion role (LEGION_*), all but the run's own inputs (LEGION_E2E_*, LEGION_OMP_PATH). The names
# are read from the exported environment, so a variable a later release adds is named too.
session_environment_names() {
  local name
  for name in $(compgen -e); do
    case $name in
      LEGION_E2E_* | LEGION_OMP_PATH) ;;
      PI_* | OMP_* | OMPCODE | ENVOY_* | DISPATCH_* | LEGION_*) printf '%s\n' "$name" ;;
      GH_CONFIG_DIR | GH_TOKEN | GH_HOST | GIT_CONFIG_COUNT | GIT_CONFIG_KEY_* | GIT_CONFIG_VALUE_*) printf '%s\n' "$name" ;;
    esac
  done
}

# start_docker_postgres starts the run's Postgres, the pg_textsearch image CI's Postgres services
# run, as the container pg_container names, with its data on a tmpfs, and makes the daemon's
# database legion beside Dispatch's. The password reaches the container through a file of the
# run's own that only its user reads (--env-file), not through docker's arguments, which every user
# of the machine can read until the container starts. It sets rig_postgres_creating before the
# create and clears it once docker answers an id, which it keeps in rig_postgres_id, so a teardown
# removes this container and no other, and knows a create docker answered no id for; then port_pg,
# its loopback port, and pg_url, from which a caller builds its DSNs.
start_docker_postgres() {
  (umask 077 && printf 'POSTGRES_USER=legion\nPOSTGRES_PASSWORD=%s\nPOSTGRES_DB=dispatch\n' "$(cat "$work/postgres-password")" >"$work/postgres.env")
  rig_postgres_creating=1
  rig_postgres_id=$(docker run -d --name "$pg_container" --cpus 2 --memory 2g --mount type=tmpfs,destination=/var/lib/postgresql \
    --env-file "$work/postgres.env" \
    -p "127.0.0.1::5432" ghcr.io/cybermonklabs/legion/ci@sha256:6f31c588b6e2967c443496f3f42d1dbdf62404963e0749e0bf52a12afc88b8c6 -c pg_textsearch.compress_segments=off) ||
    fail "docker could not start $pg_container"
  [ -n "$rig_postgres_id" ] || fail "docker started $pg_container and answered no id"
  rig_postgres_creating=
  port_pg=$(docker port "$rig_postgres_id" 5432/tcp | sed -n '1s/.*://p')
  [ -n "$port_pg" ] || fail "docker assigned Postgres no host port"
  until_true "$rig_service_wait" "Postgres to accept TCP connections" docker exec "$rig_postgres_id" pg_isready -h 127.0.0.1 -p 5432 -U legion -d dispatch
  docker exec "$rig_postgres_id" createdb -U legion legion
  pg_url="postgres://legion:$(cat "$work/postgres-password")@127.0.0.1:$port_pg"
}

# start_scratch_dispatch BINARY starts BINARY, a Dispatch server built with -tags testhooks, on a
# port the kernel chose and held until it serves (lib/rig.sh's start_held), on the run's Postgres,
# NATS and Envoy listener (pg_url, nats_host, port_nats, listener_host, port_listener), trusting the
# X-Dispatch-User header as a scratch Dispatch does. HOME and XDG_CONFIG_HOME are a scratch home, so
# the server reads no envoy.json of the operator's; they are the server's alone, set by its env, not
# the held-port helper's that runs it. Its environment holds none of app_key_unsets and runs on
# rig_path. It sets dispatch_base.
start_scratch_dispatch() {
  local binary=$1 dispatch_token envoy_token
  dispatch_token=$(cat "$work/dispatch-token")
  envoy_token=$(cat "$work/envoy-token")
  mkdir -p "$work/dispatch-home"
  chmod 0700 "$work/dispatch-home"
  DATABASE_URL="$pg_url/dispatch?sslmode=disable" \
    DISPATCH_AGENT_TOKEN="$dispatch_token" ENVOY_TOKEN="$envoy_token" \
    DISPATCH_IDENTITY=header:X-Dispatch-User DISPATCH_IDENTITY_HEADER_TRUSTED=1 \
    DISPATCH_LISTEN_HOST=127.0.0.1 NATS_URLS="nats://$nats_host:$port_nats" \
    ENVOY_URL="http://$listener_host:$port_listener" \
    start_held dispatch port_dispatch DISPATCH_LISTEN_FD \
    --env 'DISPATCH_PORT={port}' --env 'DISPATCH_SERVER_URL=http://127.0.0.1:{port}' -- \
    env -u NATS_NKEY_SEED -u NATS_NKEY_SEED_FILE -u GH_PUBLIC_REPO_PAT "${app_key_unsets[@]}" \
    HOME="$work/dispatch-home" XDG_CONFIG_HOME="$work/dispatch-home/.config" PATH="$rig_path" "${dispatch_identity_dispatch_env[@]}" \
    "${dispatch_broker_dispatch_env[@]}" \
    "$binary"
  await_start dispatch "$dispatch_pid" 60 "the scratch Dispatch server" \
    curl -fsS "http://127.0.0.1:$port_dispatch/api/v1"
  dispatch_base="http://127.0.0.1:$port_dispatch"
}

# scratch_legion_config prints the legion.yaml keys every scratch rig's daemon takes: the run's
# project, port, store, state directory, Oh My Pi, Envoy, NATS and Dispatch, the design gate off,
# so the architect's gate registration starts planning with no human approval, one issue admitted
# at a time and the wake pacing off. A caller adds its own keys (its worker backends, its
# github_apps block) and scratch_pane_env after it.
scratch_legion_config() {
  local project_settings=${1-'{}'}
  cat <<EOF
project: $project
port: $port_daemon
postgres_dsn: $pg_url/legion?sslmode=disable
state_dir: $state
operator_token_file: $work/operator-token
omp_invocation: mise x $pin -- omp
envoy_url: http://$listener_host:$port_listener
envoy_token_file: $work/envoy-token
nats_urls:
  - nats://$nats_host:$port_nats
dispatch_url: http://127.0.0.1:$port_dispatch
# The daemon's own Dispatch calls present the token it trades at the run's broker
# (lib/dispatch-broker.sh); dispatch_token_file is the panes' bearer alone.
dispatch_token_broker: true
dispatch_token_file: $work/dispatch-token
# The project's repository is no key of legion.yaml: the caller sets it as the project's default
# repository in Dispatch, and the daemon takes each issue's repository from Dispatch.
projects:
  $project: $project_settings
gates:
  design: off
admission_cap: 1
# The wake pacing off (INFRA-976): a proof starts many roles and waits on bounded times, and at
# the default of 8 wakes a minute every wake after the first would spend those waits queueing.
worker_wakes_per_minute: 0
instructions: $work/instructions.md
EOF
}

# scratch_pane_env [NAME=VALUE...] prints the runtime.tmux.pane_env block that holds every plain
# variable the run adds to its panes: the run's mark (LEGION_E2E_RUN, which the sweep reads the
# run's processes by, run_marks, lib/process-tree.sh, and which a pane inherits from no LEGION_*
# name of the daemon's), the four XDG base directories under the state directory, where an agent's
# configuration, cache, data and state belong to the run rather than to the operator whose
# environment a pane inherits, and each NAME=VALUE given. jq quotes each value as a JSON string,
# which YAML reads as a double-quoted scalar.
scratch_pane_env() {
  local pair
  local -a pane_env=("LEGION_E2E_RUN: $(jq -n --arg value "$work" '$value')")
  pane_env+=("XDG_CONFIG_HOME: $(jq -n --arg value "$state/home/.config" '$value')")
  pane_env+=("XDG_CACHE_HOME: $(jq -n --arg value "$state/home/.cache" '$value')")
  pane_env+=("XDG_DATA_HOME: $(jq -n --arg value "$state/home/.local/share" '$value')")
  pane_env+=("XDG_STATE_HOME: $(jq -n --arg value "$state/home/.local/state" '$value')")
  for pair in "$@"; do
    pane_env+=("${pair%%=*}: $(jq -n --arg value "${pair#*=}" '$value')")
  done
  printf 'runtime:\n  tmux:\n    pane_env:\n'
  printf '      %s\n' "${pane_env[@]}"
}
