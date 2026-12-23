#!/usr/bin/env bash
set -euo pipefail

pid=
daemon_pid=
daemon_keeper_pid=
retry_daemon_pid=
retry_keeper_pid=
second_daemon_pid=
second_keeper_pid=
retry_port=
proxy_pid=
proxy_port=
second_port=
ok=
container=
database=
database_created=
scratch=${TMPDIR:-/tmp}
if [ -n "${TEST_SRCDIR:-}" ]; then scratch=/tmp; fi
work=$(mktemp -d "$scratch/legion-e2e.XXXXXXXX")
evidence=$work
timeout_hook=
mkdir -p "$work/logs"
cleanup() {
  local log process
  local -a processes=("$pid" "$retry_daemon_pid" "$daemon_pid" "$second_daemon_pid"
    "$proxy_pid" "$daemon_keeper_pid" "$retry_keeper_pid" "$second_keeper_pid")
  for process in "${processes[@]}"; do
    if [ -n "$process" ]; then
      stop_pid "$process"
      wait "$process" 2>/dev/null || true
    fi
  done
  if [ -n "$database_created" ]; then
    database_sql "drop database if exists \"$database\" with (force)" ||
      echo "could not drop Stage 1 database $database" >&2
  fi
  if [ -n "$container" ]; then
    docker rm -f -v "$container" >/dev/null 2>&1 || true
  fi
  if [ -n "${ok:-}" ]; then
    rm -rf "$work"
  else
    for log in "$work"/logs/*.log; do
      [ -s "$log" ] || continue
      echo "--- $log"
      cat "$log" || true
    done
    echo "the run's workspace is $work"
  fi
  return 0
}

database_sql() {
  psql_env LEGION_E2E_PG_DSN -X -w -q -v ON_ERROR_STOP=1 -c "$1" >/dev/null
}

stop_daemon() {
  for i in $(seq 1 50); do
    kill -0 "$pid" 2>/dev/null || break
    [ "$i" = 50 ] && {
      echo "daemon ignored $1"
      kill -KILL "$pid" 2>/dev/null || true
      wait "$pid" 2>/dev/null || true
      exit 1
    }
    sleep 0.2
  done
  st=0
  wait "$pid" || st=$?
  [ "$st" = 0 ] || {
    echo "daemon exited $st on $1"
    exit 1
  }
  pid=
}

root=$(cd "$(dirname "$0")/../.." && pwd)
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
mkdir -p "$work/state" "$work/xdg" "$work/home"
fail() {
  echo "$*" >&2
  exit 1
}
wait_healthz() {
  local i status=0
  for i in $(seq 1 50); do
    curl -fs --max-time 2 "http://127.0.0.1:$port/healthz" >/dev/null && return 0
    if ! kill -0 "$pid" 2>/dev/null; then
      wait "$pid" || status=$?
      pid=
      echo "daemon exited ($status) before it answered /healthz${1:-}"
      exit 1
    fi
    sleep 0.2
  done
  echo "daemon never answered /healthz${1:-}"
  exit 1
}
held_by_daemon_and_keeper() {
  held_only_by "$port" "$pid" "$daemon_keeper_pid" ||
    fail "the socket the daemon serves on port $port is not held by exactly the daemon ($pid) and its keeper ($daemon_keeper_pid)${1:-}"
}
readyz_200() {
  local i status
  for i in $(seq 1 25); do
    : >"$work/readyz.json"
    status=$(curl -sS -o "$work/readyz.json" -w '%{http_code}' --max-time 2 \
      "http://127.0.0.1:$port/readyz") || status=000
    [ "$status" = 200 ] && return 0
    sleep 0.2
  done
  fail "GET /readyz${1:-} answered $status $(cat "$work/readyz.json"), want 200"
}
# shellcheck source-path=SCRIPTDIR source=lib/rig.sh
. "$root/scripts/e2e/lib/rig.sh"
host_legion() {
  cd "$root/packages/daemon"
  local first_tmux mise_bin
  first_tmux=$(command -v tmux || true)
  mise_bin=$(command -v mise || true)
  if [ -n "$first_tmux" ] && {
    [ "$(head -c 2 "$first_tmux")" = "#!" ] || {
      [ -n "$mise_bin" ] && [ "$(readlink -f "$first_tmux")" = "$(readlink -f "$mise_bin")" ]
    }
  }; then
    PATH="$(real_bin_path "$work/realbin" tmux):$PATH"
  fi
  command -v tmux >/dev/null || fail "tmux is required for a direct stage 1 run"
  go build -o "$work/legion" ./cmd/legion
  go build -o "$work/legiond" ./cmd/legiond
  bash "$root/scripts/e2e/lib/built-from.sh" "$root" "$work/legion" "$work/legiond" | sed 's/^/   /'
}

if [ -n "${TEST_SRCDIR:-}" ]; then
  : "${LEGION_TEST_PG_DSN:?the stage 1 target must declare the postgres service}"
  LEGION_E2E_PG_DSN=$LEGION_TEST_PG_DSN
  dsn_name=LEGION_TEST_PG_DSN
  binary="$TEST_SRCDIR/${LEGION_STAGE1_BIN:?the stage 1 target must declare the legion binary}"
  daemon="$TEST_SRCDIR/${LEGION_STAGE1_DAEMON_BIN:?the stage 1 target must declare the legiond binary}"
  [ -x "$binary" ] || fail "the declared legion binary is not executable: $binary"
  [ -x "$daemon" ] || fail "the declared legiond binary is not executable: $daemon"
  # Copy the pair: resolving a runfiles symlink would otherwise look for the sibling in the
  # Bazel output directory of the binary that was invoked.
  cp -L -- "$binary" "$work/legion"
  cp -L -- "$daemon" "$work/legiond"
  [ -x "${LEGION_TEST_TMUX:?the stage 1 target must declare tmux}" ] ||
    fail "the declared tmux is not executable: $LEGION_TEST_TMUX"
  export LEGION_TMUX_PATH="$LEGION_TEST_TMUX"
  contracts=$("$work/legion" version --contracts)
  [ "$("$work/legiond" version --contracts)" = "$contracts" ] ||
    fail "the declared legion and legiond binaries report different contracts"
  read -r field contract <<<"$contracts"
  [[ $field == contract && $contract =~ ^[1-9][0-9]*$ ]] ||
    fail "legion version --contracts did not report a positive contract number"
else
  host_legion
  dsn_name=LEGION_E2E_PG_DSN
  contract=$(bash "$root/scripts/daemon-contract.sh")
fi
command -v psql >/dev/null || fail "psql is required to create and drop the Stage 1 database"
export XDG_STATE_HOME="$work/xdg"
project="E2E$(( ($$ + $(date +%s)) % 1000000 ))"
keep_port daemon_keeper port

if [ -z "${LEGION_E2E_PG_DSN:-}" ]; then
  container=legion-e2e-pg-$$
  docker ps >/dev/null
  docker run -d --name "$container" --cpus 2 --memory 2g --shm-size 1g --mount type=tmpfs,destination=/var/lib/postgresql \
    -e POSTGRES_USER=legion -e POSTGRES_PASSWORD=legion \
    -e POSTGRES_DB=legion -p 127.0.0.1::5432 ghcr.io/cybermonklabs/legion/ci@sha256:979bccfde35445db618c65107d27d08c6c21339d8dc3ad4c830c6633947be0e4 >/dev/null
  for i in $(seq 1 40); do
    docker exec "$container" pg_isready -h 127.0.0.1 -p 5432 -U legion -d legion >/dev/null && break
    [ "$i" = 40 ] && {
      echo "postgres never became ready"
      exit 1
    }
    sleep 0.5
  done
  pgport=$(docker port "$container" 5432/tcp | head -1 | sed 's/.*://')
  LEGION_E2E_PG_DSN="postgres://legion:legion@127.0.0.1:$pgport/legion"
fi

unset PGHOSTADDR PGSERVICE PGSERVICEFILE
database=legion_e2e_stage1_$$_$(od -An -N3 -tx1 /dev/urandom | tr -d ' \n')
database_url=
run_database_url_env database_url LEGION_E2E_PG_DSN "$database" "Stage 1 creates and drops a database there" ||
  fail "$database_url"

case $- in *x*) dsn_traced=1 ;; *) dsn_traced=0 ;; esac
set +x
pg=$(DSN=$database_url NAME=$dsn_name python3 -B - "$root/scripts/e2e/lib/loopback-dsn.py" <<'PY'
import importlib.util
import os
import sys

spec = importlib.util.spec_from_file_location("loopback_dsn", sys.argv[1])
loopback = importlib.util.module_from_spec(spec)
spec.loader.exec_module(loopback)
host, options = loopback.host_and_keywords(os.environ["DSN"], "Stage 1 creates and drops a database there")
if not options.get("user") or not options.get("password"):
    sys.exit(f"{os.environ['NAME']} must name a user and password; the daemons have a private HOME")
port = options.get("port") or os.environ.get("PGPORT") or "5432"
address = f"[{host}]:{port}" if ":" in host else f"{host}:{port}"
proxied = dict(options, sslmode="disable")
del proxied["host"]
proxied.pop("port", None)


def yaml_contents(settings):
    return loopback.connection_string(settings).replace("'", "''")


print(host, port, address, yaml_contents(options),
      yaml_contents(dict(options, password="hunter2")), yaml_contents(proxied), sep="\n")
PY
)
{
  IFS= read -r pg_host
  IFS= read -r pg_port
  IFS= read -r pg_address
  IFS= read -r daemon_dsn
  IFS= read -r wrong_dsn
  IFS= read -r proxied_dsn
} <<<"$pg"
unset pg database_url
((dsn_traced == 0)) || set -x

database_sql "create database \"$database\"" || fail "could not create Stage 1 database $database"
database_created=1

(umask 077 && printf 'stage1-operator-%s\n' "$project" >"$work/operator-token")
cat >"$work/omp" <<'EOF'
#!/bin/sh
# The tmux boot gate reads one `omp --help` for --resume-in-cwd, which every pane resume carries.
if [ "$1" = --help ]; then
  echo "      --resume-in-cwd                   Keep the launch directory with a named --resume or --restore without moving the session file"
  echo "      --session-id=<value>              Resume the session with this id (a lowercase UUID), or start a new session under it"
  exit 0
fi
if [ "$1" = models ]; then
  echo LEGION_PLUGIN_LOADED=yes >&2
  echo "LEGION_PLUGIN_LOADED_FROM=file://$HOME/.omp/plugins/node_modules/@sjawhar/pi-legion/dist/legion.js" >&2
  echo LEGION_PLUGIN_ENVOY_INTERFACE=1 >&2
  echo LEGION_ENVOY_INTERFACE=1 >&2
  echo "LEGION_ENVOY_LOADED_FROM=file://$HOME/.omp/plugins/node_modules/@sjawhar/pi-envoy/dist/envoy.js" >&2
  [ -n "${LEGION_PROMPT_AGENTS:-}" ] && echo LEGION_PROMPT_AGENTS=resolved >&2
  [ -n "${LEGION_PROMPT_AGENTS:-}" ] && [ -z "${LEGION_SKIP_AGENT_MODELS:-}" ] && echo LEGION_AGENT_MODELS=resolved >&2
  [ -n "${LEGION_PROMPT_SKILLS:-}" ] && echo LEGION_PROMPT_SKILLS=resolved >&2
  exit 0
fi
echo "stage 1 launches no agent" >&2
exit 1
EOF
chmod 0755 "$work/omp"
export LEGION_OMP_PATH="$work/omp"
plugins="$work/home/.omp/plugins/node_modules/@sjawhar"
mkdir -p "$plugins/pi-legion" "$plugins/pi-envoy"
jq --argjson contract "$contract" '{name, version, legion: {daemonApiVersion: $contract}}' \
  "$root/packages/pi-legion/package.json" >"$plugins/pi-legion/package.json"
jq '{name, version}' "$root/packages/pi-envoy/package.json" >"$plugins/pi-envoy/package.json"
pane_home=(env -u OMP_PROFILE -u PI_PROFILE HOME="$work/home" PATH="$(legion_path "$work/state")")
retry_home=(env -u OMP_PROFILE -u PI_PROFILE HOME="$work/home" PATH="$(legion_path "$work/retry-state")")
second_home=(env -u OMP_PROFILE -u PI_PROFILE HOME="$work/home" PATH="$(legion_path "$work/second-state")")

cat >"$work/legion.yaml" <<EOF
project: $project
port: $port
postgres_dsn: '$daemon_dsn'
state_dir: $work/state
operator_token_file: $work/operator-token
admission_p0_bound: 3
# The wake pacing off (INFRA-976): this proof's waits are bounded, and at the default of 8 wakes a
# minute every wake after the first would spend those waits queueing for its turn.
worker_wakes_per_minute: 0
envoy_url: http://legion:fixture-envoy-password@127.0.0.1:9020
projects:
  FIXTURE: {}
github_apps:
  implement:
    app_id: "1001"
    private_key: |
      -----BEGIN PRIVATE KEY-----
      fixture
      -----END PRIVATE KEY-----
  review:
    app_id: "1002"
    private_key: |
      -----BEGIN PRIVATE KEY-----
      fixture
      -----END PRIVATE KEY-----
EOF

sed '/^postgres_dsn: /d' "$work/legion.yaml" >"$work/bad.yaml"
cat >>"$work/bad.yaml" <<EOF
postgres_dsn: '$wrong_dsn'
EOF
if "${pane_home[@]}" "$work/legion" start --config "$work/bad.yaml" 2>"$work/refusal.log"; then
  echo "expected refusal"
  exit 1
fi
grep -qF "$pg_address" "$work/refusal.log" || {
  echo "the refusal does not name the host that refused the password"
  exit 1
}
grep -q 'hunter2' "$work/refusal.log" && {
  echo "the refusal printed the password"
  exit 1
}

keep_port retry_keeper retry_port
python3 - "$pg_host" "$pg_port" "$work/proxy.port" <<'EOF' >>"$work/logs/proxy.log" 2>&1 &
import itertools, os, signal, socket, struct, sys, threading

host, port, port_file = sys.argv[1], int(sys.argv[2]), sys.argv[3]
signal.signal(signal.SIGTERM, lambda signum, frame: sys.exit(0))


def relay(source, sink):
    try:
        while data := source.recv(65536):
            sink.sendall(data)
    except OSError:
        pass
    try:
        sink.shutdown(socket.SHUT_WR)
    except OSError:
        pass


def forward(client):
    with client, socket.create_connection((host, port)) as server:
        back = threading.Thread(target=relay, args=(server, client), daemon=True)
        back.start()
        relay(client, server)
        back.join()


listener = socket.create_server(("127.0.0.1", 0))
with open(f"{port_file}.tmp", "w", encoding="ascii") as written:
    written.write(f"{listener.getsockname()[1]}\n")
os.replace(f"{port_file}.tmp", port_file)
for n in itertools.count(1):
    client, _ = listener.accept()
    if n <= 2:
        client.setsockopt(socket.SOL_SOCKET, socket.SO_LINGER, struct.pack("ii", 1, 0))
        client.close()
        print(f"connection {n}: reset", flush=True)
        continue
    print(f"connection {n}: forwarded to {host}:{port}", flush=True)
    threading.Thread(target=forward, args=(client,), daemon=True).start()
EOF
proxy_pid=$!
record_start "$proxy_pid" || fail "the database proxy exited before startup"
read_port_file "$work/proxy.port" "$proxy_pid" proxy_port ||
  fail "the proxy exited or held no port within ${port_file_seconds}s; see $work/logs/proxy.log"
mkdir -p "$work/retry-state"
sed -f /dev/stdin "$work/legion.yaml" >"$work/retry.yaml" <<EOF
s#^project: .*#project: ${project}R#
s#^port: .*#port: $retry_port#
/^postgres_dsn: /d
s#^state_dir: .*#state_dir: $work/retry-state#
EOF
cat >>"$work/retry.yaml" <<EOF
postgres_dsn: '$proxied_dsn host=127.0.0.1 port=$proxy_port'
EOF
unset daemon_dsn wrong_dsn proxied_dsn
start_kept retry_daemon retry_keeper LEGION_LISTEN_FD -- "${retry_home[@]}" "$work/legion" start --config "$work/retry.yaml"
pid=$retry_daemon_pid
port=$retry_port wait_healthz " behind the proxy"
port=$retry_port readyz_200 " behind the proxy"
waits=$(jq -Rnr '[inputs | fromjson? | objects
  | select(.msg == "boot probe failed transiently; waiting to run it again" and .probe == "Postgres store")
  | "\(.attempt) \(.retryIn)"] | join(", ")' "$work/logs/retry_daemon.log")
[ "$waits" = "1/10 1s, 2/10 2s" ] ||
  fail "the daemon behind the proxy logged the waits to open its store as '$waits', want '1/10 1s, 2/10 2s', one after each reset"
kill -TERM "$pid"
stop_daemon SIGTERM
kill -TERM "$proxy_pid"
wait "$proxy_pid"
proxy_pid=
kill -TERM "$retry_keeper_pid"
wait "$retry_keeper_pid"
retry_keeper_pid=

start_kept daemon daemon_keeper LEGION_LISTEN_FD -- "${pane_home[@]}" "$work/legion" start --config "$work/legion.yaml"
pid=$daemon_pid
wait_healthz
readyz_200
held_by_daemon_and_keeper
"$work/legion" state --json --port "$port" --operator-token-file "$work/operator-token" >"$work/state1.json"
jq -e --arg p "$project" \
  '.daemon.project == $p and .daemon.boots == 1 and .admission.cap == 4 and (.issues | length) == 0' \
  "$work/state1.json" || {
  echo "the first boot's state is not the project, boot 1, cap 4 and no issues stage 1 promises"
  exit 1
}
jq -e '(.capabilities | length) == 22
  and (.capabilities | map(select(.name == "resource-limits" and .status == "open"
    and .configLine == "capabilities.decided.resource-limits: \"<reason>\""
    and .source == "configuration")) | length) == 1
  and (.capabilities | map(select(.name == "pool-capacity" and .status == "present"
    and .source == "configuration")) | length) == 1
  and (.capabilities | map(select(.name == "repository-cache-room" and .status == "present"
    and .source == "caches")) | length) == 1
  and (.capabilities | map(select((.name != "resource-limits" and .name != "pool-capacity"
    and .name != "secrets" and .name != "model-fallback" and .name != "repository-cache-room")
    and has("source"))) | length) == 0' \
  "$work/state1.json" || {
  echo "the state does not carry the 22-row capability report with resource-limits, pool-capacity and repository-cache-room's sources under tmux"
  exit 1
}
jq -e '.settings.admission_p0_bound == 3
  and .settings.worker_boot_timeout_seconds == 120
  and .settings.runtime.name == "tmux"
  and .settings.envoy_url == "http://[a URL with credentials]"
  and ((.settings | has("postgres_dsn") or has("operator_token_file")) | not)
  and ([.. | strings | select(test("BEGIN|PRIVATE KEY|postgres://|password=|fixture-envoy-password|://[^/@ ]+:[^/@ ]+@"))] | length) == 0
  and (.settings.github_apps.implement | keys) == ["app_id", "installations"]' \
  "$work/state1.json" || {
  echo "the state does not carry the resolved settings with the fixture's admission_p0_bound, the masked envoy_url and no credential, credential file or App key"
  exit 1
}
want_p0_bound="P0 bound 3 in force, 3 in legion.yaml; none set while the daemon runs"
p0_state=$("$work/legion" state --port "$port" --operator-token-file "$work/operator-token") || fail "legion state --port $port exited $?, want 0"
p0_line=$(grep '^P0: ' <<<"$p0_state" || true)
case "$p0_line" in
*"$want_p0_bound"*) ;;
*) fail "legion state printed P0 line '$p0_line', want one that carries '$want_p0_bound'" ;;
esac
p0_rc=0
"$work/legion" project set-p0-bound --port "$port" --operator-token-file "$work/operator-token" \
  --bound 0 --reason "stage 1 floor check" >"$work/p0-bound-out.log" 2>"$work/p0-bound-err.log" || p0_rc=$?
[ "$p0_rc" = 1 ] ||
  fail "legion project set-p0-bound --bound 0 exited $p0_rc, want 1 (stderr: $(cat "$work/p0-bound-err.log"))"
grep -qF 'the daemon answered 400 Bad Request (INVALID_P0_BOUND): ' "$work/p0-bound-err.log" ||
  fail "legion project set-p0-bound --bound 0 stderr did not name the daemon's 400 INVALID_P0_BOUND: $(cat "$work/p0-bound-err.log")"
"$work/legion" legions --json |
  jq -e --arg p "$project" --argjson port "$port" 'map(select(.team == $p and .port == $port)) | length == 1' || {
  echo "the legions registry does not carry exactly one entry for $project on $port"
  exit 1
}
kill -TERM "$pid"
stop_daemon SIGTERM
jq -Rne '[inputs | fromjson? | objects | select(.cause == "terminated signal received")] | length > 0' \
  "$work/logs/daemon.log" >/dev/null ||
  fail "the signal control did not record the SIGTERM stop"

start_kept daemon daemon_keeper LEGION_LISTEN_FD -- "${pane_home[@]}" "$work/legion" start --config "$work/legion.yaml"
pid=$daemon_pid
wait_healthz " after restart"
readyz_200 " after restart"
held_by_daemon_and_keeper " after restart"
"$work/legion" state --json --port "$port" --operator-token-file "$work/operator-token" >"$work/state2.json"
jq -e '.daemon.boots == 2' "$work/state2.json" || {
  echo "the restart did not record a second boot"
  exit 1
}
[ "$(jq -r .daemon.firstBootAt "$work/state1.json")" = "$(jq -r .daemon.firstBootAt "$work/state2.json")" ] || {
  echo "firstBootAt changed across the restart: the store is not the same one"
  exit 1
}

keep_port second_keeper second_port
mkdir -p "$work/second-state" "$work/second-xdg"
sed -f /dev/stdin "$work/legion.yaml" >"$work/second.yaml" <<EOF
s#^port: .*#port: $second_port#
s#^state_dir: .*#state_dir: $work/second-state#
EOF
start_kept second_daemon second_keeper LEGION_LISTEN_FD -- "${second_home[@]}" XDG_STATE_HOME="$work/second-xdg" \
  "$work/legion" start --config "$work/second.yaml"
second_waited() {
  jq -Rne --arg p "$project" --arg holder "$1" '[inputs | fromjson? | objects
    | select(.msg == "boot probe failed transiently; waiting to run it again" and .probe == "project lock"
      and ((.detail // "") | startswith("project \($p) is held by another live daemon on this database: ")
        and contains(", pid \($holder), host ")))] | length > 0' "$work/logs/second_daemon.log"
}
second_took() {
  jq -Rne --arg p "$project" --argjson pid "$1" --arg msg "legion daemon took its project's hold" \
    '[inputs | fromjson? | objects | select(.msg == $msg and .project == $p and .pid == $pid)] | length > 0' \
    "$work/logs/second_daemon.log"
}
await_second() {
  local waited_pid=$1 limit=$2 what=$3 began=$SECONDS
  shift 3
  until "$@" >/dev/null 2>&1; do
    kill -0 "$waited_pid" 2>/dev/null ||
      fail "the second daemon exited before its log held $what; see $work/logs/second_daemon.log"
    ((SECONDS - began < limit)) ||
      fail "timed out after ${limit}s waiting for the second daemon's log to hold $what"
    sleep 0.5
  done
}
await_second "$second_daemon_pid" 30 \
  "a wait for project $project's hold naming the first daemon's pid $daemon_pid" second_waited "$daemon_pid"
kill -0 "$second_daemon_pid" 2>/dev/null ||
  fail "the second daemon exited while the first (pid $daemon_pid) held project $project; see $work/logs/second_daemon.log"
if curl -fs --max-time 2 "http://127.0.0.1:$second_port/healthz" >/dev/null; then
  fail "the second daemon answered /healthz on port $second_port while the first (pid $daemon_pid) held project $project"
fi
kill -TERM "$pid"
stop_daemon SIGTERM
pid=$second_daemon_pid
second_daemon_pid=
port=$second_port
await_second "$pid" 30 "its take of project $project's hold once the first daemon stopped" second_took "$pid"
wait_healthz " on the second daemon's port once the first stopped"
readyz_200 " on the second daemon's port once the first stopped"
"$work/legion" state --json --port "$port" --operator-token-file "$work/operator-token" >"$work/state3.json"
jq -e --arg p "$project" '.daemon.project == $p and .daemon.boots == 3' "$work/state3.json" ||
  fail "the second daemon's state is not project $project's third boot, one more than the restart's"
XDG_STATE_HOME="$work/second-xdg" "$work/legion" stop --config "$work/second.yaml"
stop_daemon "legion stop"
XDG_STATE_HOME="$work/second-xdg" "$work/legion" legions --json |
  jq -e --arg p "$project" 'map(select(.team == $p)) | length == 0' >/dev/null ||
  fail "the stopped daemon's registry entry remains"
jq -Rne '[inputs | fromjson? | objects | select(.msg == "control stop requested")] | length > 0' \
  "$work/logs/second_daemon.log" >/dev/null ||
  fail "the daemon did not log its control stop"
if jq -Rne '[inputs | fromjson? | objects | select(.cause == "terminated signal received")] | length > 0' \
  "$work/logs/second_daemon.log" >/dev/null; then
  fail "the daemon logged a SIGTERM during its control stop"
fi
kill -TERM "$second_keeper_pid"
wait "$second_keeper_pid"
second_keeper_pid=
kill -TERM "$daemon_keeper_pid"
wait "$daemon_keeper_pid"
daemon_keeper_pid=

database_sql "drop database \"$database\" with (force)" ||
  fail "could not drop Stage 1 database $database"
database_created=

ok=1
echo "stage 1 e2e: PASS"
