#!/usr/bin/env bash
# Starts Envoy's real native mail services on servers of this run's own: three NATS servers, the broker as their sign-in
# service, a listener, the read service (catch-up) and the role service. Then one session of the client library signs in,
# opens its mail and follows a topic.
#
# WHAT THIS SCRIPT MAKES ITSELF, because no released program makes it: the stream ENVOY_MAILBOXES, the bucket envoy_transfers, and
# three subjects on the log: notifications.envoy.list.*, notifications.envoy.deadletter.*.* and notifications.envoy.notice.>.
# It also makes the role service's stores, gives the role groups to it, and writes fan-out's places
# where the checkout has no fan-out program.
# So a pass does not show that a deployment has any of them.
#
# Inputs: LEGION_TEST_PG_DSN, a loopback PostgreSQL (required); NATIVE_SERVICES_EVIDENCE_DIR, where the logs stay;
# NATIVE_SERVICES_STAY, a file. With it the services stay up after the session's pass until this script is ended, and the file
# names them, with logins for a host stack's own listener, its Dispatch and the listener beside that.
set -euo pipefail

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
build role-service packages/envoy ./cmd/role-service
build dev-oidc-issuer packages/envoy ./cmd/dev-oidc-issuer
build envoy-admin packages/envoy ./cmd/envoy-admin
fanout=''
if [ -d "$root/packages/envoy/cmd/fanout" ]; then
  fanout=yes
  build fanout packages/envoy ./cmd/fanout -tags hubruletest
fi
dispatch_identity_issuer_bin=$work/bin/dev-oidc-issuer
pass

begin nats
callout=$work/callout
seed=$callout/static.seed
mapfile -t route_ports < <(python3 -I - <<'PY'
import socket
held = [socket.socket() for _ in range(3)]
for each in held:
    each.bind(("127.0.0.1", 0))
print("\n".join(str(each.getsockname()[1]) for each in held))
PY
)
routes=$(printf ',nats://127.0.0.1:%s' "${route_ports[@]}")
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
note "three servers: $servers"
pass

begin stores
"$work/bin/nativestores" -servers "$servers" -seed-file "$seed" await 2>&1 | tee "$evidence/logs/nativestores.log" | sed 's/^/   /'
FIXTUREBUCKETS_NKEY_SEED_FILE=$seed "$work/bin/fixturebuckets" -url "${urls[0]}" -replicas 3 >"$evidence/logs/fixturebuckets.log" 2>&1 ||
  fail "the listener's buckets were not made"
"$work/bin/topologyrun" apply --servers "$servers" --seed-file "$seed" --set one --max-store-bytes 268435456 --placement-wait 180s \
  >"$evidence/logs/topology.log" 2>&1 || fail "the stores of the topology table were not made"
"$work/bin/nativestores" -servers "$servers" -seed-file "$seed" -mailboxes "$root/packages/envoy/nativeclient/testdata/mailbox-stream.json" stores 2>&1 | tee -a "$evidence/logs/nativestores.log" | sed 's/^/   /'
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
  --token "$hub_audience=$(account role-service)=$work/role-service-token" \
  --token "$hub_audience=$(account session-move)=$work/session-move-token" \
  --token "$hub_audience=$(account fanout)=$work/fanout-token"
pids+=("$dispatch_identity_issuer_pid")
pass

begin broker
printf '{"secrets": []}\n' >"$work/broker-secrets.json"
start_with_settings broker PATH="$PATH" HOME=/nonexistent TMPDIR="$work" \
  BROKER_API_ACCOUNTS="listener=$(account listener)$host_callers" \
  BROKER_DATABASE_URL="$database_url" \
  BROKER_DRAIN_SECONDS=0 \
  BROKER_EXCHANGE_ACCOUNTS="$(account agent)=NAT=ada@example.com" \
  BROKER_EXCHANGE_K8S_AUDIENCE="$exchange_audience" \
  BROKER_K8S_OIDC_AUDIENCE="$broker_audience" \
  BROKER_K8S_OIDC_ISSUER="$dispatch_identity_issuer_url" \
  BROKER_LISTEN_ADDR=127.0.0.1:0 \
  BROKER_MEMORY_SECRETS_FILE="$work/broker-secrets.json" \
  BROKER_METRICS_LISTEN_ADDR=127.0.0.1:0 \
  BROKER_NATS_ISSUER_SEED_FILE="$callout/issuer.seed" \
  BROKER_NATS_K8S_AUDIENCE="$hub_audience" \
  BROKER_NATS_LEGION_PROJECTS=NAT \
  BROKER_NATS_LISTENER_MACHINE_IDS="native-services${stay:+ host-records dispatch}" \
  BROKER_NATS_NATIVE_INSTALL="native-services 1.0.0" \
  BROKER_NATS_NEW_SESSION_PATH=native \
  BROKER_NATS_SEED_FILE="$callout/service.seed" \
  BROKER_NATS_SERVICES="listener/native-services/*=$(account listener) catchup-answer/-/*=$(account catchup) catchup-store/-/*=$(account catchup) role-service/-/*=$(account role-service) role-storage/-/*=$(account role-service) session-move/-/*=$(account session-move)${fanout:+ fanout/-/*=$(account fanout) fanout-answer/-/*=$(account fanout)}$host_services" \
  BROKER_NATS_SESSION_PROFILES=legacy,native \
  BROKER_NATS_URLS="$servers" \
  BROKER_NATS_XKEY_SEED_FILE="$callout/xkey.seed" \
  BROKER_POD_REGISTRARS="$(account registrar)=$(account agent)" \
  BROKER_PUBLIC_URL=http://127.0.0.1:0 \
  BROKER_SECRETS_PREFIX=e2e/agent-secrets/ \
  BROKER_SECRETS_STORE=memory \
  BROKER_SERVICE_LOGINS="legion-daemon=$(account registrar)" \
  BROKER_SIGNIN=off \
  -- "$work/bin/broker"
pids+=("$broker_pid")
await_start broker "$broker_pid" 90 "the broker to answer the servers' sign-in calls" \
  grep -q 'the NATS auth service is answering' "$evidence/logs/broker.log"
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

free_port() { python3 -I -c 'import socket; s = socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1])'; }

begin listener
listener_name=http://127.0.0.1:1
setting_flags PATH="$PATH" HOME=/nonexistent TMPDIR="$work" \
  ENVOY_LISTEN_HOST=127.0.0.1 ENVOY_MACHINE_ID=native-services NATS_URLS="$servers" \
  NATS_SERVICE_TOKEN_FILE="$work/listener-hub-token" \
  ENVOY_AGENT_SECRETS_URL="$broker_url" ENVOY_AGENT_SECRETS_ACCOUNT_TOKEN_FILE="$work/listener-broker-token" \
  ENVOY_PUBLIC_URL="$listener_name" \
  "${dispatch_identity_listener_env[@]}"
start_held listener listener_port ENVOY_LISTEN_FD "${setting_flags[@]}" --env 'PORT={port}' -- "$work/bin/envoy-listener"
pids+=("$listener_pid")
await_start listener "$listener_pid" 120 "the listener to be ready" curl -fsS --max-time 2 "http://127.0.0.1:$listener_port/readyz"
"$work/bin/nativestores" -servers "$servers" -seed-file "$seed" log 2>&1 | tee -a "$evidence/logs/nativestores.log" | sed 's/^/   /'
"$work/bin/topologyrun" apply --servers "$servers" --seed-file "$seed" --set one --max-store-bytes 268435456 --placement-wait 180s \
  >>"$evidence/logs/topology.log" 2>&1 || fail "fan-out's readers of the log were not made"
"$work/bin/nativestores" -servers "$servers" -seed-file "$seed" open 2>&1 | tee -a "$evidence/logs/nativestores.log" | sed 's/^/   /'
pass

begin fan-out
if [ -n "$fanout" ]; then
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
  fanout_port=$(free_port)
  start_with_settings fanout PATH="$PATH" HOME=/nonexistent TMPDIR="$work" \
    NATS_URLS="$servers" ENVOY_FANOUT_NATS_TOKEN_FILE="$work/fanout-token" ENVOY_FANOUT_HEALTH_PORT="$fanout_port" \
    ENVOY_FANOUT_INSTRUCTIONS_FROM=2026-01-01T00:00:00Z ENVOY_TEST_HUB_RULE="$hub_build" \
    -- "$work/bin/fanout"
  pids+=("$fanout_pid")
  await_start fanout "$fanout_pid" 120 "fan-out to be ready" curl -fsS --max-time 2 "http://127.0.0.1:$fanout_port/readyz"
  step=placed
else
  step=places
fi
"$work/bin/nativestores" -servers "$servers" -seed-file "$seed" "$step" 2>&1 | tee -a "$evidence/logs/nativestores.log" | sed 's/^/   /'
pass

begin read-service
catchup_port=$(free_port)
start_with_settings catchup PATH="$PATH" HOME=/nonexistent TMPDIR="$work" \
  ENVOY_CATCHUP_NATS_URLS="$servers" ENVOY_CATCHUP_NATS_TOKEN_FILE="$work/catchup-token" ENVOY_CATCHUP_HEALTH_PORT="$catchup_port" \
  ENVOY_CATCHUP_OLD_MAIL_GIB=2 GOMEMLIMIT=3GiB \
  -- "$work/bin/catchup"
pids+=("$catchup_pid")
await_start catchup "$catchup_pid" 120 "the read service to be ready" curl -fsS --max-time 2 "http://127.0.0.1:$catchup_port/readyz"
pass

begin role-service
role_port=$(free_port)
start_with_settings role_service PATH="$PATH" HOME=/nonexistent TMPDIR="$work" \
  NATS_URLS="$servers" NATS_SERVICE_TOKEN_FILE="$work/role-service-token" ENVOY_ROLE_LISTEN_ADDR="127.0.0.1:$role_port" \
  -- "$work/bin/role-service"
pids+=("$role_service_pid")
await_start role_service "$role_service_pid" 120 "the role service to be ready" curl -fsS --max-time 2 "http://127.0.0.1:$role_port/readyz"
pass

begin session
PROBE_BROKER="$broker_url" PROBE_ISSUER="$dispatch_identity_issuer_url" PROBE_SERVERS="$servers" PROBE_DIR="$work" \
  PROBE_ACCOUNT="$(account agent)" PROBE_REGISTRAR="$(account registrar)" \
  PROBE_LISTENER="http://127.0.0.1:$listener_port" PROBE_LISTENER_NAME="$listener_name" PROBE_SAY="${fanout:+$work/bin/nativestores}" PROBE_SEED_FILE="$seed" \
  PROBE_ENROL_AUDIENCE="$broker_audience" PROBE_EXCHANGE_AUDIENCE="$exchange_audience" \
  bun "$root/scripts/e2e/lib/native-mail-probe.ts" 2>&1 | tee "$evidence/logs/session.log" | cut -c1-900 || fail "a session of the client library got no native mail"
grep -q '"event":"token","path":"native"' "$evidence/logs/session.log" || fail "the session's token names another path than native"
pass

if [ "${NATIVE_SERVICES_ROLES:-service}" = listener ]; then
  begin roles
  "$work/bin/nativestores" -servers "$servers" -seed-file "$seed" roles-to-listener 2>&1 | tee -a "$evidence/logs/nativestores.log" | sed 's/^/   /'
  pass
fi

if [ -n "$stay" ]; then
  python3 -I - "$stay.tmp" <<PY
import json, sys
json.dump({
    "servers": "$servers", "broker": "$broker_url", "issuer": "$dispatch_identity_issuer_url", "tokens": "$work", "bin": "$work/bin",
    "agent": "$(account agent)", "registrar": "$(account registrar)", "seedFile": "$seed",
    "enrolAudience": "$broker_audience", "exchangeAudience": "$exchange_audience", "hasFanout": "$fanout" != "",
}, open(sys.argv[1], "w"))
PY
  mv "$stay.tmp" "$stay"
  note "the services stay up until this script is ended"
  sleep infinity &
  wait "$!"
fi
