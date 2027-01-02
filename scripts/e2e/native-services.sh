#!/usr/bin/env bash
# Starts Envoy's real native mail services on two sets of NATS servers of this run's own, as the first deployments have them:
# three servers with the log, and three with the layout `native`, which the hub component renders, for the mailboxes and the
# sessions' records. The broker is the sign-in service of both. Then come a listener, fan-out and the read service (catch-up).
# One session of the client library signs in, opens its mail and follows a topic.
#
# The topology program makes the stores on both sets, with the topology service's own login, and the lanes of the log.
# WHAT THIS SCRIPT STILL DOES BY HAND: the listener's buckets, the bucket envoy_transfers, the three settings of the log
# (deny_delete, deny_purge and its copies), and the list of private projects. Every role stays with the listener: no role service runs,
# since it takes one set of servers.
#
# Inputs: LEGION_TEST_PG_DSN, a loopback PostgreSQL (required); NATIVE_SERVICES_EVIDENCE_DIR, where the logs stay;
# NATIVE_SERVICES_STAY, a file. With it the services stay up after the session's pass until this script is ended, and the file
# names them, with logins for a host stack's own listener, its Dispatch and the listener beside that.
set -euo pipefail
[ "${NATIVE_SERVICES_ROLES:-listener}" = listener ] || { echo "the role service takes one set of NATS servers, and this run has two" >&2; exit 1; }

root=$(cd "$(dirname "$0")/../.." && pwd)
started=$SECONDS
check=setup
begin() { check=$1; echo "== $check"; }
note() { echo "   $*"; }
pass() { echo "ok $check, $((SECONDS - started))s into the run"; }
fail() {
  echo "FAIL $check: $*" >&2
  exit 1
}
evidence=${NATIVE_SERVICES_EVIDENCE_DIR:-}
stay=${NATIVE_SERVICES_STAY:-}
timeout_hook=''
work=''
pids=()
. "$root/scripts/e2e/lib/rig.sh"
. "$root/scripts/e2e/lib/dispatch-identity.sh"

database=native_$(date -u +%H%M%S)_$$
database_made=''
cleanup() {
  local status=$1 name pid
  trap - EXIT INT TERM
  if [ "$status" -ne 0 ] && [ -n "$evidence" ]; then
    for name in "$evidence"/logs/*.log; do
      echo "---- the end of $(basename "$name")"
      tail -n 15 "$name" | cut -c1-600 || true
    done
  fi
  for pid in "${pids[@]}"; do kill -TERM -- "-$pid" 2>/dev/null || true; done
  sleep 2
  for pid in "${pids[@]}"; do kill -KILL -- "-$pid" 2>/dev/null || true; done
  if [ -n "$database_made" ]; then
    python3 "$root/scripts/e2e/lib/delivery-intents-db.py" env LEGION_TEST_PG_DSN -c "drop database \"$database\" with (force)" >/dev/null || true
  fi
  [ -z "$work" ] || rm -rf -- "${work:?}"
  echo "native services: $([ "$status" -eq 0 ] && echo PASS || echo "FAIL at $check") after $((SECONDS - started))s"
  exit "$status"
}
trap 'cleanup "$?"' EXIT
trap 'cleanup 130' INT
trap 'cleanup 143' TERM

begin prerequisites
[ -n "${LEGION_TEST_PG_DSN:-}" ] || fail "LEGION_TEST_PG_DSN is required"
for tool in bun curl python3 go; do command -v "$tool" >/dev/null || fail "$tool is not on PATH"; done
[ -d "$root/node_modules" ] || fail "run bun install --frozen-lockfile first"
work=$(mktemp -d "${TMPDIR:-/tmp}/native-services.XXXXXXXX")
[ -n "$evidence" ] || evidence=$work
mkdir -p "$work/bin" "$evidence/logs"
database_url=$(python3 "$root/scripts/e2e/lib/loopback-dsn.py" LEGION_TEST_PG_DSN "this run creates and drops a database there" --dbname "$database") ||
  fail "LEGION_TEST_PG_DSN names no loopback PostgreSQL"
python3 "$root/scripts/e2e/lib/delivery-intents-db.py" env LEGION_TEST_PG_DSN -c "create database \"$database\"" >/dev/null || fail "no database for the broker"
database_made=yes
pass

begin build
stamp=$("$root/packages/envoy/scripts/nats-server-stamp.sh")
build() {
  local name=$1 module=$2 package=$3
  shift 3
  go -C "$root/$module" build "$@" -o "$work/bin/$name" "$package" || fail "$package did not build"
}
# The stamp is flags of its own, so it stays unquoted.
# shellcheck disable=SC2086
build natsd packages/envoy ./internal/testnats/cmd/natsd $stamp
# shellcheck disable=SC2086
build fixturebuckets packages/envoy ./internal/testnats/cmd/fixturebuckets $stamp
build nativestores packages/envoy ./internal/testnats/cmd/nativestores
build topologyrun packages/envoy/infra ./cmd/topologyrun
build broker packages/envoy ./cmd/cipherd
build envoy-listener packages/envoy ./cmd/listener
build catchup packages/envoy ./cmd/catchup
build dev-oidc-issuer packages/envoy ./cmd/dev-oidc-issuer
build envoy-admin packages/envoy ./cmd/envoy-admin
build fanout packages/envoy ./cmd/fanout -tags hubruletest
dispatch_identity_issuer_bin=$work/bin/dev-oidc-issuer
pass

begin log-servers
callout=$work/callout
seed=$callout/static.seed
mapfile -t route_ports < <(python3 -I - <<'PY'
import socket
held = [socket.socket() for _ in range(6)]
for each in held:
    each.bind(("127.0.0.1", 0))
print("\n".join(str(each.getsockname()[1]) for each in held))
PY
)
routes=$(printf ',nats://127.0.0.1:%s' "${route_ports[@]:0:3}")
routes=${routes#,}
urls=()
for i in 1 2 3; do
  start_process "nats$i" "$work/bin/natsd" -a 127.0.0.1 -p -1 -n "envoy-$i" -store_dir "$work/nats-store-$i" \
    -cluster "nats://127.0.0.1:${route_ports[i - 1]}" -cluster_name envoy-local -routes "$routes" \
    -callout-keys "$callout" -callout-static-seed "$seed"
  pid_name=nats${i}_pid
  pids+=("${!pid_name}")
  await_start "nats$i" "${!pid_name}" 60 "server $i to take clients" report_address "$evidence/logs/nats$i.log" 'Listening for client connections on '
  urls+=("nats://$(report_address "$evidence/logs/nats$i.log" 'Listening for client connections on ')")
done
servers=$(IFS=,; echo "${urls[*]}")
note "three servers with the log: $servers"
"$work/bin/nativestores" -servers "$servers" -seed-file "$seed" await 2>&1 | tee "$evidence/logs/nativestores.log" | sed 's/^/   /'
pass

begin native-servers
mkdir -p "$work/native"
"$work/bin/nativestores" -rendered "$root/packages/envoy/infra/core/testdata/authorization-native.golden" -callout "$callout" -out "$work/native/accounts.conf" native-config ||
  fail "the native servers' configuration was not made"
native_routes=$(printf ', "nats://127.0.0.1:%s"' "${route_ports[@]:3:3}")
native_urls=()
for i in 1 2 3; do
  {
    printf 'listen: "127.0.0.1:-1"\nserver_name: "native-%s"\njetstream { store_dir: "%s" }\n' "$i" "$work/native/store-$i"
    printf 'cluster { name: "envoy-test-native", listen: "127.0.0.1:%s", no_advertise: true, routes: [%s] }\n' "${route_ports[i + 2]}" "${native_routes#, }"
    cat "$work/native/accounts.conf"
  } >"$work/native/server-$i.conf"
  start_process "native$i" "$work/bin/natsd" -c "$work/native/server-$i.conf"
  pid_name=native${i}_pid
  pids+=("${!pid_name}")
  await_start "native$i" "${!pid_name}" 60 "native server $i to take clients" report_address "$evidence/logs/native$i.log" 'Listening for client connections on '
  native_urls+=("nats://$(report_address "$evidence/logs/native$i.log" 'Listening for client connections on ')")
done
native_servers=$(IFS=,; echo "${native_urls[*]}")
note "three servers of the layout native: $native_servers"
"$work/bin/nativestores" -servers "$native_servers" -seed-file "$work/native/MAILBOXES.seed" await 2>&1 | tee -a "$evidence/logs/nativestores.log" | sed 's/^/   /'
"$work/bin/nativestores" -servers "$native_servers" -seed-file "$work/native/STORE.seed" await 2>&1 | tee -a "$evidence/logs/nativestores.log" | sed 's/^/   /'
pass

begin identity
hub_audience=envoy-nats
broker_audience=envoy-broker-e2e
exchange_audience=envoy-exchange-e2e
account() { echo "system:serviceaccount:e2e:$1"; }
host_tokens=()
host_services=''
host_callers=''
if [ -n "$stay" ]; then
  for name in host-listener dispatch-listener dispatch; do
    host_tokens+=(--token "$hub_audience=$(account "$name")=$work/$name-hub-token" --token "$broker_audience=$(account "$name")=$work/$name-broker-token")
  done
  host_services=" listener/host-records/*=$(account host-listener) dispatch-listener/dispatch/*=$(account dispatch-listener) dispatch/dispatch/*=$(account dispatch)"
  host_callers=" listener=$(account host-listener) dispatch=$(account dispatch)"
fi
dispatch_identity_start "${host_tokens[@]}" \
  --token "$hub_audience=$(account listener)=$work/listener-hub-token" \
  --token "$broker_audience=$(account listener)=$work/listener-broker-token" \
  --token "$hub_audience=$(account catchup)=$work/catchup-token" \
  --token "$hub_audience=$(account topology)=$work/topology-token" \
  --token "$hub_audience=$(account session-move)=$work/session-move-token" \
  --token "$hub_audience=$(account fanout)=$work/fanout-token"
pids+=("$dispatch_identity_issuer_pid")
pass

begin broker
printf '{"secrets": []}\n' >"$work/broker-secrets.json"
# The broker as the operator has set it: the agents' pods have these projects.
start_broker() {
  local name=$1 projects=$2 listen=$3 pid
  start_with_settings "$name" PATH="$PATH" HOME=/nonexistent TMPDIR="$work" \
    BROKER_API_ACCOUNTS="listener=$(account listener)$host_callers" \
    BROKER_DATABASE_URL="$database_url" \
    BROKER_DRAIN_SECONDS=0 \
    BROKER_EXCHANGE_ACCOUNTS="$(account agent)=$projects=ada@example.com" \
    BROKER_EXCHANGE_K8S_AUDIENCE="$exchange_audience" \
    BROKER_K8S_OIDC_AUDIENCE="$broker_audience" \
    BROKER_K8S_OIDC_ISSUER="$dispatch_identity_issuer_url" \
    BROKER_LISTEN_ADDR="$listen" \
    BROKER_MEMORY_SECRETS_FILE="$work/broker-secrets.json" \
    BROKER_METRICS_LISTEN_ADDR=127.0.0.1:0 \
    BROKER_NATS_ISSUER_SEED_FILE="$callout/issuer.seed" \
    BROKER_NATS_K8S_AUDIENCE="$hub_audience" \
    BROKER_NATS_LEGION_PROJECTS=NAT \
    BROKER_NATS_LISTENER_MACHINE_IDS="native-services${stay:+ host-records dispatch}" \
    BROKER_NATS_NATIVE_INSTALL="native-services 1.0.0" \
    BROKER_NATS_NEW_SESSION_PATH=native \
    BROKER_NATS_SEED_FILE="$callout/service.seed" \
    BROKER_NATS_SERVICES="listener/native-services/*=$(account listener) catchup-answer/-/*=$(account catchup) catchup-store/-/*=$(account catchup) topology/-/*=$(account topology) session-move/-/*=$(account session-move) fanout/-/*=$(account fanout) fanout-answer/-/*=$(account fanout)$host_services" \
    BROKER_NATS_SESSION_PROFILES=legacy,native \
    BROKER_NATS_URLS="$servers" \
    BROKER_NATIVE_NATS_URLS="$native_servers" \
    BROKER_NATS_XKEY_SEED_FILE="$callout/xkey.seed" \
    BROKER_POD_REGISTRARS="$(account registrar)=$(account agent)" \
    BROKER_PUBLIC_URL=http://127.0.0.1:0 \
    BROKER_SECRETS_PREFIX=e2e/agent-secrets/ \
    BROKER_SECRETS_STORE=memory \
    BROKER_SERVICE_LOGINS="legion-daemon=$(account registrar)" \
    BROKER_SIGNIN=off \
    -- "$work/bin/broker"
  pid=${name}_pid
  broker_pid=${!pid}
  pids+=("$broker_pid")
  await_start "$name" "$broker_pid" 90 "the broker to answer the servers' sign-in calls" \
    grep -q 'the NATS auth service is answering' "$evidence/logs/$name.log"
}
agent_projects=${HOST_RECORDS_AGENT_PROJECTS:-NAT}
[ "$agent_projects" != PRIV ] || agent_projects=NAT
start_broker broker "$agent_projects" 127.0.0.1:0
broker_url=$(python3 -I - "$evidence/logs/broker.log" <<'PY'
import json, sys
for line in open(sys.argv[1]):
    try:
        row = {key.lower(): value for key, value in json.loads(line).items()}
    except ValueError:
        continue
    if "broker listening" in (row.get("message"), row.get("msg")):
        print("http://" + row["addr"])
        break
PY
)
[ -n "$broker_url" ] || fail "the broker names no address"
note "the broker on $broker_url"
pass

# The topology program with the login of its service, as its Job on a deployment runs it.
topology() {
  local said=$1
  shift
  "$work/bin/topologyrun" apply "$@" --token-file "$work/topology-token" --max-store-bytes 268435456 --admit-wait 60s --placement-wait 180s \
    >>"$evidence/logs/topology.log" 2>&1 || fail "$said"
}

begin stores
FIXTUREBUCKETS_NKEY_SEED_FILE=$seed "$work/bin/fixturebuckets" -url "${urls[0]}" -replicas 3 >"$evidence/logs/fixturebuckets.log" 2>&1 ||
  fail "the listener's buckets were not made"
note "the listener's buckets made by hand"
topology "the stores beside the log were not made" --servers "$servers" --set today
topology "the stores of the native servers were not made" --servers "$native_servers" --set native
"$work/bin/nativestores" -servers "$servers" -seed-file "$seed" transfers 2>&1 | tee -a "$evidence/logs/nativestores.log" | sed 's/^/   /'
pass

listener_name=http://127.0.0.1:1
start_listener() {
  setting_flags PATH="$PATH" HOME=/nonexistent TMPDIR="$work" \
    ENVOY_LISTEN_HOST=127.0.0.1 ENVOY_MACHINE_ID=native-services NATS_URLS="$servers" \
    NATS_SERVICE_TOKEN_FILE="$work/listener-hub-token" \
    ENVOY_AGENT_SECRETS_URL="$broker_url" ENVOY_AGENT_SECRETS_ACCOUNT_TOKEN_FILE="$work/listener-broker-token" \
    ENVOY_PUBLIC_URL="$listener_name" \
    "${dispatch_identity_listener_env[@]}"
  start_held "$1" listener_port ENVOY_LISTEN_FD "${setting_flags[@]}" --env 'PORT={port}' -- "$work/bin/envoy-listener"
  pid_name=$1_pid
  pids+=("${!pid_name}")
  await_start "$1" "${!pid_name}" 120 "the listener to be ready" curl -fsS --max-time 2 "http://127.0.0.1:$listener_port/readyz"
}

begin log
start_listener listener_makes_the_log
kill -TERM -- "-$listener_makes_the_log_pid"
for ((i = 0; i < 60; i++)); do kill -0 "$listener_makes_the_log_pid" 2>/dev/null || break; sleep 1; done
kill -0 "$listener_makes_the_log_pid" 2>/dev/null && fail "the first listener did not stop"
"$work/bin/nativestores" -servers "$servers" -seed-file "$seed" lock-log 2>&1 | tee -a "$evidence/logs/nativestores.log" | sed 's/^/   /'
ENVOY_TOPOLOGY_ADD_LANES='notifications.envoy.list.*,notifications.envoy.notice.>,notifications.envoy.deadletter.*.*' \
  topology "the log's lanes and fan-out's readers were not made" --servers "$servers" --set today
sed -n '/ENVOY_NOTIFICATIONS/p' "$evidence/logs/topology.log" | tail -4 | cut -c1-200 | sed 's/^/   /'
pass

begin listener
start_listener listener
private_projects=
[[ ,${HOST_RECORDS_AGENT_PROJECTS:-}, != *,PRIV,* ]] || private_projects=PRIV
"$work/bin/nativestores" -servers "$servers" -seed-file "$seed" -private "$private_projects" private-projects 2>&1 | tee -a "$evidence/logs/nativestores.log" | sed 's/^/   /'
pass

begin fan-out
hub_build=$(python3 -I - "${urls[0]}" <<'PY'
import json, socket, sys
host, port = sys.argv[1].removeprefix("nats://").rsplit(":", 1)
with socket.create_connection((host, int(port)), 10) as held:
    line = held.makefile("rb").readline().decode()
info = json.loads(line.removeprefix("INFO "))
build = {"Version": info["version"], "GitCommit": info["git_commit"]}
print(json.dumps({"Patched": [build], "Marks": [{"Build": build, "Members": ["fix-numbered-old-block-get"]}]}))
PY
)
note "the servers' build, named to fan-out as one with its repair: $hub_build"
free_port() { python3 -I -c 'import socket; s = socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1])'; }
fanout_port=$(free_port)
start_with_settings fanout PATH="$PATH" HOME=/nonexistent TMPDIR="$work" \
  NATS_URLS="$servers" NATIVE_NATS_URLS="$native_servers" ENVOY_FANOUT_NATS_TOKEN_FILE="$work/fanout-token" ENVOY_FANOUT_HEALTH_PORT="$fanout_port" \
  ENVOY_FANOUT_INSTRUCTIONS_FROM=2026-01-01T00:00:00Z ENVOY_TEST_HUB_RULE="$hub_build" \
  -- "$work/bin/fanout"
pids+=("$fanout_pid")
await_start fanout "$fanout_pid" 120 "fan-out to be ready" curl -fsS --max-time 2 "http://127.0.0.1:$fanout_port/readyz"
"$work/bin/nativestores" -servers "$native_servers" -seed-file "$work/native/STORE.seed" placed 2>&1 | tee -a "$evidence/logs/nativestores.log" | sed 's/^/   /'
pass

begin read-service
catchup_port=$(free_port)
start_with_settings catchup PATH="$PATH" HOME=/nonexistent TMPDIR="$work" \
  ENVOY_CATCHUP_NATS_URLS="$servers" ENVOY_CATCHUP_NATIVE_NATS_URLS="$native_servers" ENVOY_CATCHUP_NATS_TOKEN_FILE="$work/catchup-token" ENVOY_CATCHUP_HEALTH_PORT="$catchup_port" \
  ENVOY_CATCHUP_OLD_MAIL_GIB=2 GOMEMLIMIT=3GiB \
  -- "$work/bin/catchup"
pids+=("$catchup_pid")
await_start catchup "$catchup_pid" 120 "the read service to be ready" curl -fsS --max-time 2 "http://127.0.0.1:$catchup_port/readyz"
pass

begin session
PROBE_BROKER="$broker_url" PROBE_ISSUER="$dispatch_identity_issuer_url" PROBE_SERVERS="$native_servers" PROBE_DIR="$work" \
  PROBE_ACCOUNT="$(account agent)" PROBE_REGISTRAR="$(account registrar)" \
  PROBE_LISTENER="http://127.0.0.1:$listener_port" PROBE_LISTENER_NAME="$listener_name" PROBE_SAY="$work/bin/nativestores" PROBE_SAY_SERVERS="$servers" PROBE_SEED_FILE="$seed" PROBE_MAIL_SEED_FILE="$work/native/MAILBOXES.seed" \
  PROBE_ENROL_AUDIENCE="$broker_audience" PROBE_EXCHANGE_AUDIENCE="$exchange_audience" \
  bun "$root/scripts/e2e/lib/native-mail-probe.ts" 2>&1 | tee "$evidence/logs/session.log" | cut -c1-900 || fail "a session of the client library got no native mail"
grep -q '"event":"token","path":"native"' "$evidence/logs/session.log" || fail "the session's token names another path than native"
pass

server_process_of() {
  case $1 in
    envoy-[123]) echo "nats${1#envoy-}" ;;
    native-[123]) echo "native${1#native-}" ;;
    *) fail "no server of this run is named $1" ;;
  esac
}
starts_again() {
  local process number url pid_name
  process=$(server_process_of "$1")
  number=${1##*-}
  case $1 in
    envoy-*)
      url=${urls[number - 1]}
      start_process "$process" "$work/bin/natsd" -a 127.0.0.1 -p "${url##*:}" -n "$1" -store_dir "$work/nats-store-$number" \
        -cluster "nats://127.0.0.1:${route_ports[number - 1]}" -cluster_name envoy-local -routes "$routes" \
        -callout-keys "$callout" -callout-static-seed "$seed"
      ;;
    native-*)
      url=${native_urls[number - 1]}
      sed "s|^listen: .*|listen: \"127.0.0.1:${url##*:}\"|" "$work/native/server-$number.conf" >"$work/native/server-$number-again.conf"
      start_process "$process" "$work/bin/natsd" -c "$work/native/server-$number-again.conf"
      ;;
  esac
  pid_name=${process}_pid
  pids+=("${!pid_name}")
  await_start "$process" "${!pid_name}" 60 "$1 to take clients again" bash -c "exec 3<>/dev/tcp/127.0.0.1/${url##*:}"
}

if [ -n "$stay" ]; then
  python3 -I - "$stay.tmp" <<PY
import json, sys
json.dump({
    "servers": "$servers", "broker": "$broker_url", "issuer": "$dispatch_identity_issuer_url", "tokens": "$work", "bin": "$work/bin",
    "agent": "$(account agent)", "registrar": "$(account registrar)", "seedFile": "$seed",
    "nativeServers": "$native_servers", "mailSeedFile": "$work/native/MAILBOXES.seed", "recordsSeedFile": "$work/native/STORE.seed", "clientsSeedFile": "$work/native/CLIENTS.seed",
    "enrolAudience": "$broker_audience", "exchangeAudience": "$exchange_audience", "hasFanout": True, "stopsServers": True,
}, open(sys.argv[1], "w"))
PY
  mv "$stay.tmp" "$stay"
  note "the services stay up until this script is ended"
  # A case writes the projects that the agents' pods keep, and the broker starts again with that setting, as an operator's change brings it.
  while :; do
    if [ -s "$work/broker-projects" ]; then
      projects=$(cat "$work/broker-projects")
      rm -f "$work/broker-projects"
      stop_pid "$broker_pid" || true
      start_broker broker_again "$projects" "${broker_url#http://}"
      printf '%s\n' "$projects" >"$work/broker-has"
      note "the agents' pods have $projects now"
    fi
    if [ -e "$work/native-stores-anew" ]; then
      rm -f "$work/native-stores-anew"
      code=0
      "$work/bin/topologyrun" apply --servers "$native_servers" --set native --token-file "$work/topology-token" --max-store-bytes 268435456 --admit-wait 60s --placement-wait 180s \
        >"$evidence/logs/topology-again.log" 2>&1 || code=$?
      { printf '%s\n' "$code"; tail -c 1500 "$evidence/logs/topology-again.log"; } >"$work/native-stores-made.tmp"
      mv "$work/native-stores-made.tmp" "$work/native-stores-made"
      note "the topology job ran again for the native servers and ended with $code"
    fi
    # A case stops one NATS server by its name, and starts it again with its store and its port.
    if [ -s "$work/server-stop" ]; then
      read -r server_name signal <"$work/server-stop"
      rm -f "$work/server-stop"
      server_process=$(server_process_of "$server_name")
      pid_name=${server_process}_pid
      signalled_at=$(date +%s%3N)
      kill "-$signal" -- "-${!pid_name}" 2>/dev/null || note "$server_name was gone before it got $signal"
      wait "${!pid_name}" 2>/dev/null || true
      printf '%s %s\n' "$signalled_at" "$(date +%s%3N)" >"$work/server-stopped.tmp"
      mv "$work/server-stopped.tmp" "$work/server-stopped"
      note "$server_name got $signal and is gone"
    fi
    if [ -s "$work/server-start" ]; then
      read -r server_name <"$work/server-start"
      rm -f "$work/server-start"
      started_from=$(date +%s%3N)
      starts_again "$server_name"
      printf '%s %s\n' "$started_from" "$(date +%s%3N)" >"$work/server-started.tmp"
      mv "$work/server-started.tmp" "$work/server-started"
      note "$server_name takes clients again"
    fi
    sleep 0.2 &
    wait "$!"
  done
fi
