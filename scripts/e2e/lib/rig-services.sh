# shellcheck shell=bash disable=SC2154,SC2034 # the run's names (work, pg_container, the ports …) are the caller's; what it sets is the caller's to read

# libpq reads each of these beside a URL, and each can send the connection to another server.
unset PGHOSTADDR PGSERVICE PGSERVICEFILE
pg_query=sslmode=disable
pg_dsn() { printf '%s/%s?%s' "$pg_url" "$1" "$pg_query"; }

start_scratch_dispatch() {
  local binary=$1 dispatch_token envoy_token
  shift
  dispatch_token=$(cat "$work/dispatch-token")
  envoy_token=$(cat "$work/envoy-token")
  mkdir -p "$work/dispatch-home"
  chmod 0700 "$work/dispatch-home"
  DATABASE_URL="$(pg_dsn dispatch)" \
    DISPATCH_AGENT_TOKEN="$dispatch_token" ENVOY_TOKEN="$envoy_token" \
    DISPATCH_IDENTITY=header:X-Dispatch-User DISPATCH_IDENTITY_HEADER_TRUSTED=1 \
    DISPATCH_LISTEN_HOST=127.0.0.1 NATS_URLS="nats://$nats_host:$port_nats" ENVOY_MACHINE_ID=dispatch-local \
    ENVOY_URL="http://$listener_host:$port_listener" \
    start_held dispatch port_dispatch DISPATCH_LISTEN_FD \
    --env 'DISPATCH_PORT={port}' --env 'DISPATCH_SERVER_URL=http://127.0.0.1:{port}' -- \
    env -u NATS_NKEY_SEED -u NATS_NKEY_SEED_FILE -u GH_PUBLIC_REPO_PAT -u SAMI_GH_PUBLIC_REPO_PAT "${app_key_unsets[@]}" \
    HOME="$work/dispatch-home" XDG_CONFIG_HOME="$work/dispatch-home/.config" PATH="$rig_path" "${dispatch_identity_dispatch_env[@]}" \
    "${dispatch_broker_dispatch_env[@]}" "$@" \
    "$binary"
  await_start dispatch "$dispatch_pid" 60 "the scratch Dispatch server" \
    curl -fsS "http://127.0.0.1:$port_dispatch/healthz"
  dispatch_base="http://127.0.0.1:$port_dispatch"
}

scratch_legion_config() {
  cat <<EOF
project: $project
port: $port_daemon
postgres_dsn: $(pg_dsn legion)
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
  $project: {}
gates:
  design: off
admission_cap: 1
# Keep wake pacing off so a start does not wait for a pacing turn.
worker_wakes_per_minute: 0
instructions: $work/instructions.md
EOF
}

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
