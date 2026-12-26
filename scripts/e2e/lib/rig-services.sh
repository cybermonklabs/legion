# shellcheck shell=bash disable=SC2154,SC2034 # the run's names (work, pg_container, the ports …) are the caller's; what it sets is the caller's to read

# shellcheck source-path=SCRIPTDIR source=docker-call.sh
. "${BASH_SOURCE[0]%/*}/docker-call.sh"

rig_service_wait=300
rig_docker_wait=30
rig_build_wait=3600
rig_backend=

# A docker client on PATH is not a daemon: the team session image ships the client to sessions that run none.
docker_daemon() {
  local version
  version=$(docker_call "$1" '' docker version --format '{{.Server.Version}}' 2>/dev/null) && [ -n "$version" ]
}

# The run decides once: a daemon that starts or stops answering later must not move its queries or
# its cleanup to services it never started.
choose_rig_backend() {
  docker_call_require_python || return $?
  if docker_daemon "$rig_docker_wait"; then rig_backend=docker; else rig_backend=host; fi
}

rig_on_docker() {
  case $rig_backend in
    docker) return 0 ;;
    host) return 1 ;;
  esac
  fail "the run chose no backend for its Postgres and NATS (choose_rig_backend)"
}

# Every Docker call of a rig: only on the backend the run chose, and always under a bound, so a
# daemon that stops answering ends the call, not the run. A call its bound ends also stops the
# until_true poll it runs under (lib/rig.sh): the next poll would wait on the same daemon.
rig_docker() {
  local seconds=$rig_docker_wait status=0 docker_call_reason poll_stop
  if [ "${1:-}" = --within ]; then
    seconds=$2
    shift 2
  fi
  if [ "$rig_backend" != docker ]; then
    printf 'rig_docker: docker %s did not run: the run chose %s, not docker (choose_rig_backend)\n' "${1:-}" "${rig_backend:-no backend}" >&2
    status=2
    docker_call_reason=
  else
    poll_stop="docker ${1:-} did not end within $seconds s"
    docker_call "$seconds" "rig_docker: $poll_stop" docker "$@" || status=$?
    if [ "$docker_call_reason" = deadline ]; then until_true_stop=$poll_stop; fi
  fi
  docker_call_publish "$seconds" "${1:-}" "$status" "$docker_call_reason" || :
  return "$status"
}

# The run's Postgres, in its container or on legion-testpg's cluster, as the run chose; -i hands
# stdin to the container's psql.
rig_psql() {
  local stdin=() database=$1
  if [ "$database" = -i ]; then
    stdin=(-i)
    database=$2
    shift
  fi
  shift
  if rig_on_docker; then
    rig_docker exec "${stdin[@]}" "${rig_postgres_id:-$pg_container}" psql -U legion -d "$database" "$@"
  else
    psql "$@" "$pg_url/$database?sslmode=disable"
  fi
}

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

start_docker_postgres() {
  local port_status=0
  (umask 077 && printf 'POSTGRES_USER=legion\nPOSTGRES_PASSWORD=%s\nPOSTGRES_DB=dispatch\n' "$(cat "$work/postgres-password")" >"$work/postgres.env")
  rig_postgres_creating=1
  rig_docker --within "$rig_service_wait" run -d --name "$pg_container" --cpus 2 --memory 2g --shm-size 1g --mount type=tmpfs,destination=/var/lib/postgresql \
    --env-file "$work/postgres.env" \
    -p "127.0.0.1::5432" ghcr.io/cybermonklabs/legion/ci@sha256:9521c4ab0b2ae31cd2bcd7463955935f0d0ed836af89895f74ecc708a3314442 -c pg_textsearch.compress_segments=off >"$work/postgres-container-id" ||
    fail "docker could not start $pg_container within $rig_service_wait s"
  rig_postgres_id=$(<"$work/postgres-container-id")
  [ -n "$rig_postgres_id" ] || fail "docker started $pg_container and answered no id"
  rig_postgres_creating=
  rig_docker port "$rig_postgres_id" 5432/tcp >"$work/postgres-port" || port_status=$?
  [ "$port_status" = 0 ] ||
    fail "docker port for Postgres returned $port_status (${rig_docker_reason:-unreported}, bound $rig_docker_wait s)"
  port_pg=$(sed -n '1s/.*://p' "$work/postgres-port")
  [ -n "$port_pg" ] || fail "docker assigned Postgres no host port"
  until_true "$rig_service_wait" "Postgres to accept TCP connections" rig_docker exec "$rig_postgres_id" pg_isready -h 127.0.0.1 -p 5432 -U legion -d dispatch
  rig_docker exec "$rig_postgres_id" createdb -U legion legion
  pg_url="postgres://legion:$(cat "$work/postgres-password")@127.0.0.1:$port_pg"
}

start_scratch_dispatch() {
  local binary=$1 dispatch_token envoy_token
  shift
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
    "${dispatch_broker_dispatch_env[@]}" "$@" \
    "$binary"
  await_start dispatch "$dispatch_pid" 60 "the scratch Dispatch server" \
    curl -fsS "http://127.0.0.1:$port_dispatch/api/v1"
  dispatch_base="http://127.0.0.1:$port_dispatch"
}

scratch_legion_config() {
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
