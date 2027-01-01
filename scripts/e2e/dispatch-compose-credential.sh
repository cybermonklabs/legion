#!/usr/bin/env bash
set -Eeuo pipefail
set +x

pg_dsn=${LEGION_TEST_PG_DSN:-${DATABASE_URL:-}}
evidence=${DISPATCH_COMPOSE_CREDENTIAL_EVIDENCE_DIR:-}
for variable in $(compgen -e); do
  case $variable in
    AGENT_SECRETS_* | DISPATCH_* | ENVOY_* | NATS_* | DATABASE_URL | LEGION_TEST_PG_DSN) unset "$variable" ;;
  esac
done
root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
compose_file=$root/packages/envoy/deploy/compose/dispatch.compose.yml

refuse() {
  echo "dispatch-compose-credential: $*" >&2
  exit 2
}
[ -n "$pg_dsn" ] || refuse "name a Postgres server it may create databases on: LEGION_TEST_PG_DSN or DATABASE_URL"
unset PGHOSTADDR PGSERVICE PGSERVICEFILE
# shellcheck source=scripts/e2e/lib/loopback-dsn.sh
source "$root/scripts/e2e/lib/loopback-dsn.sh"
db_host=''
require_loopback_env db_host pg_dsn "this run creates and drops databases there, its own and dev-stack.sh's" --reject-sslpassword ||
  refuse "LEGION_TEST_PG_DSN or DATABASE_URL: ${db_host#pg_dsn }"
for tool in go psql curl jq python3; do
  command -v "$tool" >/dev/null || refuse "$tool is not on PATH"
done
source "$root/scripts/e2e/lib/docker-call.sh" || refuse "could not load the bounded Docker runner"
credential_docker() {
  local bound=$1 operation=$2
  shift 2
  docker_call "$bound" "dispatch-compose-credential: $operation exceeded $bound s" docker "$@"
}
docker_client_on_path || refuse "docker is not on PATH"
if ! version=$(credential_docker 30 "Docker server version" version --format '{{.Server.Version}}' 2>/dev/null &&
  [ "$rig_docker_complete" = yes ]) || ! docker_version_reported "$version"; then
  refuse "the Docker daemon did not report its server version"
fi
credential_docker 30 "docker compose version" compose version >/dev/null 2>&1 || refuse "docker compose cannot run"
# shellcheck source=packages/envoy/scripts/lib/rig-banner.sh
source "$root/packages/envoy/scripts/lib/rig-banner.sh"
# shellcheck source=packages/envoy/deploy/scripts/compose-refusal.sh
source "$root/packages/envoy/deploy/scripts/compose-refusal.sh"
# shellcheck source=scripts/e2e/lib/dispatch-compose-credential.sh
source "$root/scripts/e2e/lib/dispatch-compose-credential.sh"

[ -n "$evidence" ] || evidence=$(mktemp -d "${TMPDIR:-/tmp}/dispatch-compose-credential-evidence.XXXXXX")
mkdir -p "$evidence"
work=$(mktemp -d /tmp/dcc-work.XXXXXX)
chmod 0700 "$work"
dispatch_credential_write_limits "$work/limits.compose.yml"
run=$(od -An -N4 -tx1 /dev/urandom | tr -d ' \n')
project=dcc-$run
image_tag=dcc-$run
database=dcc_$run
echo "dispatch-compose-credential: evidence in $evidence"

stack_pid=""
database_made=false
image_built=false
compose() {
  local operation=$1 bound=30
  if [[ $operation == build ]]; then bound=1200; fi
  credential_docker "$bound" "docker compose $operation" compose -p "$project" --env-file "$work/compose.env" -f "$compose_file" -f "$work/limits.compose.yml" "$@"
}
teardown() {
  local compose_status=0 image_status=0
  trap - EXIT
  trap '' INT TERM
  set +e
  if [ -s "$work/compose.env" ]; then
    compose logs --no-color >"$evidence/dispatch-container-last.log" 2>&1
    compose down -v --remove-orphans >"$evidence/compose-down.log" 2>&1 || {
      compose_status=$?
      echo "dispatch-compose-credential: Docker did not confirm removal of Compose project $project; see $evidence/compose-down.log" >&2
    }
  fi
  if [ "$image_built" != false ]; then
    credential_docker 30 "removing the Envoy image" image rm "ghcr.io/cybermonklabs/legion/envoy:$image_tag" >"$evidence/image-remove.log" 2>&1 || {
      image_status=$?
      echo "dispatch-compose-credential: Docker did not confirm removal of the Envoy image $image_tag; see $evidence/image-remove.log" >&2
    }
  fi
  [ "$database_made" = false ] || psql_env pg_dsn -Xq -c "drop database if exists $database with (force)" >/dev/null 2>&1
  if [ -n "$stack_pid" ] && kill -0 "$stack_pid" 2>/dev/null; then
    kill -TERM "$stack_pid"
    wait "$stack_pid" 2>/dev/null
  fi
  [ -z "${DEV_STACK_DIR:-}" ] || cp -R "$DEV_STACK_DIR/logs" "$evidence/stack-logs" 2>/dev/null
  case $work in /tmp/dcc-work.*) rm -rf -- "$work" ;; esac
  case ${stack_tmp:-} in /tmp/dcc-stack.*) rm -rf -- "$stack_tmp" ;; esac
  echo "dispatch-compose-credential: evidence kept in $evidence"
  return "$((compose_status != 0 ? compose_status : image_status))"
}
cleanup() {
  local status=$1 cleanup_status=0
  teardown || cleanup_status=$?
  exit "$((status != 0 ? status : cleanup_status))"
}
trap 'cleanup "$?"' EXIT
trap 'cleanup 130' INT
trap 'cleanup 143' TERM

started=$SECONDS
stamp() { echo "   [$((SECONDS - started)) s] $*"; }
wait_for() {
  local deadline=$((SECONDS + $1))
  shift
  until "$@"; do
    ((SECONDS < deadline)) || return 1
    sleep 1
  done
}

stack_log=$evidence/dev-stack.log
stamp "starting dev-stack.sh --callout (log $stack_log)"
stack_tmp=$(mktemp -d /tmp/dcc-stack.XXXXXX)
LEGION_TEST_PG_DSN=$pg_dsn TMPDIR=$stack_tmp bash "$root/packages/envoy/scripts/dev-stack.sh" --callout >"$stack_log" 2>&1 &
stack_pid=$!

stamp "building the Envoy image from this checkout with dispatch.compose.yml's build (log $evidence/image-build.log)"
printf '%s\n' "ENVOY_IMAGE_TAG=$image_tag" DATABASE_URL=postgres://placeholder DISPATCH_AGENT_TOKEN=placeholder \
  DISPATCH_SERVER_URL=http://placeholder NATS_URLS=nats://placeholder:4222 >"$work/compose.env"
image_built=true
compose build --build-arg "LEGION_COMMIT=$(git -C "$root" rev-parse HEAD)" dispatch >"$evidence/image-build.log" 2>&1 ||
  refuse "the Envoy image did not build; see $evidence/image-build.log"
stamp "image ghcr.io/cybermonklabs/legion/envoy:$image_tag built"

stack_ready() {
  rig_banner_complete "$stack_log" "${DEV_STACK_BANNER[@]}" && return 0
  kill -0 "$stack_pid" 2>/dev/null || {
    tail -n 30 "$stack_log" >&2
    refuse "dev-stack.sh stopped before it was ready"
  }
  return 1
}
wait_for 1200 stack_ready || refuse "dev-stack.sh was not ready within 20 minutes; see $stack_log"
rig_banner_read "$stack_log" "${DEV_STACK_BANNER[@]}" || refuse "the banner of $stack_log was not read"
for required in NATS_URLS ENVOY_URL ENVOY_TOKEN DEV_STACK_DIR DEV_STACK_CALLOUT DEV_STACK_NATS_MONITOR_URL; do
  [ -n "${!required:-}" ] || refuse "dev-stack.sh exported no $required"
done
dev_token=$DEV_STACK_DIR/dispatch-nats-token
[ -s "$dev_token" ] || refuse "dev-stack.sh --callout wrote no token for Dispatch at $dev_token"
stamp "dev-stack ready: hub $NATS_URLS behind the auth service"

closed=$work/closed
token_dir=$closed/nats-token
mkdir -m 0700 "$closed"
mkdir -m 0755 "$token_dir"
cp "$dev_token" "$token_dir/token.new"
chmod 0644 "$token_dir/token.new"
mv "$token_dir/token.new" "$token_dir/token"
[ -s "$DEV_STACK_DIR/dispatch-listener-token" ] || refuse "dev-stack.sh wrote no listener token for Dispatch at $DEV_STACK_DIR/dispatch-listener-token"
cp "$DEV_STACK_DIR/dispatch-listener-token" "$closed/listener-token"
chmod 0644 "$closed/listener-token"
stamp "copied dev-stack's token for Dispatch as token, mode 0644, into a new 0755 directory under a 0700 one"

psql_env pg_dsn -Xq -v ON_ERROR_STOP=1 -c "create database $database" >/dev/null || refuse "could not create the database $database"
database_made=true
application_name='dcc-'$run'-$NAME-${NAME}-$$'
database_url=$(PG_DSN=$pg_dsn DATABASE=$database APPLICATION_NAME=$application_name LOOPBACK_DSN_HELPER=$root/scripts/e2e/lib/loopback-dsn.py python3 -B -c '
import os, runpy, sys
from urllib.parse import quote_from_bytes
guard = runpy.run_path(os.environ["LOOPBACK_DSN_HELPER"])
try:
    _, settings = guard["host_and_keywords"](os.environ["PG_DSN"], "this run creates and drops its database", reject_sslpassword=True)
    settings.update(dbname=os.environ["DATABASE"], application_name=os.environ["APPLICATION_NAME"])
    query = "&".join(
        key + "=" + quote_from_bytes(value.encode("utf-8", "surrogateescape"), safe="${}" if key == "application_name" else "")
        for key, value in sorted(settings.items())
    )
    uri = "postgres:///?" + query
    _, actual = guard["host_and_keywords"](uri, "this run creates and drops its database", reject_sslpassword=True)
    if actual != settings:
        raise guard["Refusal"]("cannot be rewritten without changing its connection settings")
except guard["Refusal"] as error:
    sys.exit("dispatch-compose-credential: database URI " + str(error))
print(uri)
')
listen_host=127.0.0.1
port=$(python3 -c 'import socket; s = socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1])')

ran=0 passed=0
pass() {
  ran=$((ran + 1)) passed=$((passed + 1))
  echo "PASS $1"
}
failed() {
  ran=$((ran + 1))
  echo "FAIL $1: $2"
}

render() {
  env -i PATH="$PATH" HOME="$work" LEGION_E2E_DOCKER_GUARD="$LEGION_E2E_DOCKER_GUARD" \
    ${1:+DISPATCH_NATS_TOKEN_DIR=$1} ENVOY_IMAGE_TAG=placeholder DATABASE_URL=postgres://placeholder \
    DISPATCH_AGENT_TOKEN=placeholder DISPATCH_SERVER_URL=http://placeholder NATS_URLS=nats://placeholder:4222 \
    python3 -S "$docker_call_program" 30 - "dispatch-compose-credential: docker compose config exceeded 30 s" \
    docker compose --env-file /dev/null -f "$compose_file" -f "$work/limits.compose.yml" config --format json
}
render_holds() {
  local name=$1 directory=$2 want_file=$3 want_source=$4 json=$evidence/render-$1.json
  render "$directory" >"$json" 2>"$evidence/render-$name.err" || {
    failed "render-$name" "docker compose config refused; see $evidence/render-$name.err"
    return
  }
  local got
  got=$(jq -r '.services.dispatch | [(.environment.NATS_SERVICE_TOKEN_FILE // "<absent>"),
    ([.volumes[] | select(.target == "/run/dispatch-nats") | "\(.source):\(if .read_only then "ro" else "rw" end)"] | join(","))] | join(" ")' "$json")
  if [ "$got" != "$want_file $want_source:ro" ]; then
    failed "render-$name" "the dispatch service gets '$got', want '$want_file $want_source:ro'"
  elif grep -qF -f "$token_dir/token" "$json"; then
    failed "render-$name" "the render holds the token's value"
  else
    pass "render-$name ($got)"
  fi
}
render_holds set "$token_dir" /run/dispatch-nats/token "$token_dir"
render_holds unset "" "" /dev/null

dispatch_up() {
  local name=$1 directory=$2
  local agent_token listener_token_file=$closed/listener-token nats_token_dir=$directory
  agent_token=$(od -An -N24 -tx1 /dev/urandom | tr -d ' \n')
  dispatch_credential_write_env "$work/compose.env"
  compose config --format json | nats_token_dir_refusal >"$evidence/scripts-check-$name.txt"
  [ ! -s "$evidence/scripts-check-$name.txt" ] ||
    refuse "up-dispatch.sh's check refuses the $name start: $(<"$evidence/scripts-check-$name.txt")"
  stamp "starting Dispatch from dispatch.compose.yml ($name)"
  compose up -d --no-build --pull never dispatch >"$evidence/compose-up-$name.log" 2>&1 ||
    refuse "docker compose up refused the $name start; see $evidence/compose-up-$name.log"
}
dispatch_down() {
  compose logs --no-color dispatch >"$evidence/dispatch-container-$1.log" 2>&1
  compose down -v >>"$evidence/compose-down.log" 2>&1
}
healthz() {
  curl -s --max-time 5 "http://$listen_host:$port/healthz" >"$work/healthz" 2>/dev/null && jq -e 'has("nats")' "$work/healthz" >/dev/null
}
nats_is() { healthz && jq -e --argjson want "$1" '.nats == $want' "$work/healthz" >/dev/null; }
running() {
  local container state
  container=$(compose ps -q dispatch) && [ -n "$container" ] &&
    state=$(credential_docker 30 "checking the Dispatch container state" inspect -f '{{.State.Running}}' "$container" 2>/dev/null) &&
    [ "$state" = true ]
}
dispatch_connections() {
  curl -sf --max-time 10 "$DEV_STACK_NATS_MONITOR_URL/connz?auth=true&limit=1024" |
    jq '[.connections[]? | select((.authorized_user // "") | startswith("dispatch/"))] | length'
}
refusal_lines() {
  cat "$DEV_STACK_DIR"/logs/broker*.log 2>/dev/null | grep -c 'natscallout: refused NATS connections.*no_credential' || true
}
served() {
  wait_for 300 healthz || {
    compose logs --no-color dispatch >"$evidence/dispatch-container-$1.log" 2>&1
    running || refuse "Dispatch refused to start ($1); see $evidence/dispatch-container-$1.log"
    refuse "Dispatch's /healthz answered nothing within 300 s ($1); see $evidence/dispatch-container-$1.log"
  }
  running || refuse "Dispatch's container stopped ($1)"
  check_runtime "$1"
}
check_runtime() {
  local name=$1 container answer
  container=$(compose ps -q dispatch) || {
    failed "runtime-$name" "docker compose could not name Dispatch's container"
    return 0
  }
  if ! credential_docker 30 "reading the Dispatch container limits" inspect --format '{"nano_cpus":{{.HostConfig.NanoCpus}},"cpu_quota":{{.HostConfig.CpuQuota}},"cpu_period":{{.HostConfig.CpuPeriod}},"memory":{{.HostConfig.Memory}}}' \
    "$container" >"$evidence/resources-$name.json" ||
    ! jq -e '.memory == 2147483648 and (.nano_cpus == 2000000000 or (.cpu_period > 0 and .cpu_quota / .cpu_period == 2))' \
      "$evidence/resources-$name.json" >/dev/null; then
    failed "runtime-$name" "Docker did not apply 2 CPUs and 2147483648 memory bytes"
  fi
  answer=$(credential_docker 30 "running a command in Dispatch's container" exec "$container" /bin/true 2>&1) || {
    failed "runtime-$name" "Docker cannot run a command in Dispatch's container: ${answer%$'\r'}"
    return 0
  }
  if ! credential_docker 30 "reading Dispatch's environment" exec "$container" cat /proc/1/environ |
    EXPECTED_DSN=$database_url EXPECTED_APPLICATION_NAME=$application_name LOOPBACK_DSN_HELPER=$root/scripts/e2e/lib/loopback-dsn.py python3 -B -c '
import os, runpy, sys
values = dict(item.split(b"=", 1) for item in sys.stdin.buffer.read().split(b"\0") if b"=" in item)
actual = values.get(b"DATABASE_URL", b"")
matches = actual == os.environ["EXPECTED_DSN"].encode("utf-8", "surrogateescape")
guard = runpy.run_path(os.environ["LOOPBACK_DSN_HELPER"])
try:
    _, settings = guard["host_and_keywords"](actual.decode("utf-8", "surrogateescape"), "this run checks its database URI")
    marker = settings.get("application_name", "")
    marker_matches = marker == os.environ["EXPECTED_APPLICATION_NAME"] and b"$" in actual
except guard["Refusal"]:
    marker_matches = False
print("DATABASE_URL bytes: " + ("match" if matches else "mismatch"))
print("dollar marker: " + ("match" if marker_matches else "mismatch"))
sys.exit(0 if matches and marker_matches else 1)
' >"$evidence/dsn-$name.txt"; then
    failed "runtime-$name" "Dispatch did not receive the original dollar-bearing DATABASE_URL"
  fi
}
check_token_file() {
  local name=$1 want=$2 record=$evidence/process-env-$1.txt container
  container=$(compose ps -q dispatch) && [ -n "$container" ] || {
    failed "$name-process" "docker compose could not name Dispatch's container"
    return 0
  }
  if ! credential_docker 30 "reading Dispatch's token-file setting" exec "$container" sh -c "tr '\\0' '\\n' </proc/1/environ | grep '^NATS_SERVICE_TOKEN_FILE=' || echo 'no NATS_SERVICE_TOKEN_FILE'" >"$record" 2>&1; then
    failed "$name-process" "the token-file setting of Dispatch's process could not be read: $(tr -d '\r' <"$record")"
  elif [ "$(<"$record")" != "$want" ]; then
    failed "$name-process" "Dispatch's process reads $(<"$record")"
  fi
}

before=$(dispatch_connections)
dispatch_up admitted "$token_dir"
served admitted
check_token_file admitted NATS_SERVICE_TOKEN_FILE=/run/dispatch-nats/token
if wait_for 120 nats_is true; then
  cp "$work/healthz" "$evidence/healthz-admitted.json"
  after=$(dispatch_connections)
  curl -sf --max-time 10 "$DEV_STACK_NATS_MONITOR_URL/connz?auth=true&limit=1024" >"$evidence/connz-admitted.json" || true
  if ((after > before)); then
    pass "admitted (/healthz \"nats\": true; the hub lists $after connections admitted as dispatch/…, $before before this Dispatch)"
  else
    failed admitted "/healthz says \"nats\": true, but the hub lists $after connections admitted as dispatch/…, $before before this Dispatch"
  fi
else
  cp "$work/healthz" "$evidence/healthz-admitted.json" 2>/dev/null
  failed admitted "Dispatch's /healthz did not say \"nats\": true within 120 s: $(cat "$work/healthz" 2>/dev/null)"
fi
running || failed admitted-stays-up "Dispatch's container stopped"
dispatch_down admitted

refused_before=$(refusal_lines)
dispatch_up refused ""
served refused
check_token_file refused 'no NATS_SERVICE_TOKEN_FILE'
refused_seen() {
  [ "$(refusal_lines)" -gt "$refused_before" ] &&
    compose logs --no-color dispatch 2>/dev/null | grep -qi 'authorization violation'
}
if wait_for 150 refused_seen && nats_is false; then
  cp "$work/healthz" "$evidence/healthz-refused.json"
  grep -h 'natscallout: refused NATS connections.*no_credential' "$DEV_STACK_DIR"/logs/broker*.log | tail -n 1 >"$evidence/refusal.log"
  compose logs --no-color dispatch 2>/dev/null | grep -i 'authorization violation' | head -n 1 >"$evidence/dispatch-refused.log"
  pass "refused (/healthz \"nats\": false; Dispatch logged: $(cut -c1-300 "$evidence/dispatch-refused.log"); the auth service logged: $(cut -c1-400 "$evidence/refusal.log"))"
else
  cp "$work/healthz" "$evidence/healthz-refused.json" 2>/dev/null
  failed refused "within 150 s Dispatch logged no authorization violation, the auth service logged no no_credential refusal after its start, or its /healthz did not say \"nats\": false: $(cat "$work/healthz" 2>/dev/null)"
fi
running || failed refused-stays-up "Dispatch's container stopped: Dispatch itself refused to start"
dispatch_down refused

stamp "done"
echo "dispatch-compose-credential: $passed of $ran checks passed"
[ "$passed" = "$ran" ]
