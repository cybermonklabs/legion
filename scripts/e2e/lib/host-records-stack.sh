#!/usr/bin/env bash
set -euo pipefail
root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd -P)
work=${1:?expected the run directory}
evidence=$work
mkdir -p "$work/logs" "$work/bin" "$work/tmp"
work=$(cd "$work" && pwd -P)
fail() { printf 'host-records-stack: %s\n' "$*" >&2; exit 1; }
note() { printf '%s\n' "$*" >&2; }
timeout_hook=
# shellcheck source-path=SCRIPTDIR source=rig.sh
. "$root/scripts/e2e/lib/rig.sh"
# shellcheck source-path=SCRIPTDIR source=dispatch-identity.sh
. "$root/scripts/e2e/lib/dispatch-identity.sh"
database=host_records_$$_${RANDOM}
sessions=${database}_sessions
snapshot=${database}_snapshot
database_url=
sessions_url=
created=
snapshot_created=
run_database_url_env database_url LEGION_TEST_PG_DSN "$database" 'the proof creates and drops isolated databases' || fail "$database_url"
run_database_url_env sessions_url LEGION_TEST_PG_DSN "$sessions" 'the proof creates and drops isolated databases' || fail "$sessions_url"
cleanup() {
  local status=$? p
  trap - EXIT
  for p in "${!started_at[@]}"; do stop_pid "$p" || status=1; done
  if [ -n "$snapshot_created" ]; then psql_env LEGION_TEST_PG_DSN -Xq -v ON_ERROR_STOP=1 -c "drop database \"$snapshot\" with (force)" || status=1; fi
  if [ -n "$created" ]; then
    psql_env LEGION_TEST_PG_DSN -Xq -v ON_ERROR_STOP=1 -c "drop database \"$sessions\" with (force)" || status=1
    psql_env LEGION_TEST_PG_DSN -Xq -v ON_ERROR_STOP=1 -c "drop database \"$database\" with (force)" || status=1
  fi
  exit "$status"
}
trap cleanup EXIT
trap 'exit 143' TERM
trap 'exit 130' INT
build() {
  local name=$1 module=$2 package=$3
  shift 3
  if [ -n "${HOST_RECORDS_PREBUILT_DIR:-}" ]; then
    [ -x "$HOST_RECORDS_PREBUILT_DIR/$name" ] || fail "HOST_RECORDS_PREBUILT_DIR has no executable $name"
    cp "$HOST_RECORDS_PREBUILT_DIR/$name" "$work/bin/$name"
  else
    go -C "$root/$module" build "$@" -o "$work/bin/$name" "$package" >"$work/logs/build-$name.log" 2>&1 || fail "build $name; see $work/logs/build-$name.log"
  fi
}
build natsd packages/envoy ./internal/testnats/cmd/natsd
build fixturebuckets packages/envoy ./internal/testnats/cmd/fixturebuckets
build envoy-listener packages/envoy ./cmd/listener -ldflags '-X main.presenceIntervalBuild=2s'
build envoy-dispatch packages/envoy ./cmd/dispatch -tags testhooks
build dev-oidc-issuer packages/envoy ./cmd/dev-oidc-issuer
build legion packages/daemon ./cmd/legion
selected_hosts=,${HOST_RECORDS_HOSTS:?expected the selected packed hosts},
signs_in_with_the_broker=no
if [[ $selected_hosts == *,codex,* || ${HOST_RECORDS_NATIVE_SERVERS:-} == broker-in-the-file* ]]; then signs_in_with_the_broker=yes; fi
if [[ $signs_in_with_the_broker == yes ]]; then
  build calloutd packages/envoy ./internal/testnats/cmd/calloutd
fi
pack_claude() {
  local source=$1 dest=$2 path skill name
  mkdir -p "$dest/stage/packages" "$dest/packed" "$dest/plugin"
  bun "$source/packages/claude-envoy/scripts/build.ts" --out "$dest/stage/packages/claude-envoy" >"$dest/build-plugin.log" 2>&1 || fail "build the production Claude plugin from $source"
  shopt -s dotglob nullglob
  for path in "$source"/*; do [ "${path##*/}" = packages ] || ln -s "$path" "$dest/stage/${path##*/}"; done
  for path in "$source"/packages/*; do [ "${path##*/}" = claude-envoy ] || ln -s "$path" "$dest/stage/packages/${path##*/}"; done
  shopt -u dotglob nullglob
  ln -s "$source/packages/claude-envoy/node_modules" "$dest/stage/packages/claude-envoy/node_modules"
  mkdir -p "$dest/stage/packages/claude-envoy/scripts"
  cp "$source/packages/claude-envoy/scripts/pack-skills.sh" "$dest/stage/packages/claude-envoy/scripts/pack-skills.sh"
  for skill in "$dest/stage/packages/claude-envoy/skills/"*; do
    [ -d "$skill" ] || fail 'the built plugin has an unreadable skill'
    name=${skill##*/}
    rm -rf -- "$skill"
    [ ! -L "$source/packages/claude-envoy/skills/$name" ] || ln -s "../../../skills/$name" "$skill"
  done
  (cd "$dest/stage/packages/claude-envoy" && bun pm pack --destination "$dest/packed") >"$dest/pack-plugin.log" 2>&1 || fail 'pack the production Claude plugin'
  local tarballs=("$dest/packed/"*.tgz)
  [ "${#tarballs[@]}" = 1 ] && [ -f "${tarballs[0]}" ] || fail 'packing did not produce exactly one tarball'
  tar xzf "${tarballs[0]}" -C "$dest/plugin" --strip-components=1
  sha256sum "${tarballs[0]}" >"$dest/plugin.sha256"
}
if [[ $selected_hosts == *,claude,* ]]; then pack_claude "$root" "$work/head"; fi
base_plugin=
if [ -n "${HOST_RECORDS_BASE:-}" ]; then
  mkdir -p "$work/base-source"
  git -C "$root" archive "$HOST_RECORDS_BASE" | tar -x -C "$work/base-source"
  (cd "$work/base-source" && bun install --frozen-lockfile) >"$work/logs/install-base.log" 2>&1 || fail 'install the exact base tree dependencies'
  if [[ $selected_hosts == *,claude,* ]]; then
    pack_claude "$work/base-source" "$work/base"
    base_plugin=$work/base/plugin
  fi
  go -C "$work/base-source/packages/envoy" build -tags testhooks -o "$work/bin/dispatch-base" ./cmd/dispatch >"$work/logs/build-dispatch-base.log" 2>&1 || fail 'build the exact base Dispatch'
fi
sha256sum "$work/bin/"* >"$work/binaries.sha256"
claude_version=${HOST_RECORDS_CLAUDE_VERSION:?expected the version of Claude Code}
claude_package=${HOST_RECORDS_CLAUDE_PACKAGE:?expected the package files of that version}
cp "$claude_package/package"*.json "$work/"
claude=
if [ "${HOST_RECORDS_PLACEMENT:-local}" = local ] && [[ $selected_hosts == *,claude,* ]]; then
  mkdir "$work/claude-install"
  cp "$claude_package/package"*.json "$work/claude-install/"
  (cd "$work/claude-install" && npm ci --ignore-scripts --no-audit --no-fund) >"$work/logs/install-claude.log" 2>&1 || fail "install Claude $claude_version from its lockfile"
  case $(uname -m) in
    x86_64) claude_platform=linux-x64 ;;
    aarch64) claude_platform=linux-arm64 ;;
    *) fail "Claude Code has no pinned Linux package for $(uname -m)" ;;
  esac
  claude=$work/claude-install/node_modules/@anthropic-ai/claude-code-$claude_platform/claude
  "$claude" --version >"$work/claude-version.txt" 2>"$work/logs/claude-version.log" || fail 'run the installed Claude'
  [ "$(cat "$work/claude-version.txt")" = "$claude_version (Claude Code)" ] || fail "the actual Claude executable is not $claude_version"
fi
advertise=${HOST_RECORDS_ADVERTISE_HOST:-127.0.0.1}
real_services=
listener_nats_env=()
dispatch_listener_nats_env=()
dispatch_nats_env=()
if [ "${HOST_RECORDS_REAL_SERVICES:-}" = yes ]; then
  real_services=$work/services.json
  roles_at=listener
  services_script=$root/scripts/e2e/native-services.sh
  [ "${HOST_RECORDS_SERVER_SETS:-}" != one ] || services_script=$root/scripts/e2e/native-services-one-set.sh
  if [ "${HOST_RECORDS_NEW_SESSION_PATH:-native}" = legacy ]; then
    legacy_script=$root/scripts/e2e/native-services-new-sessions-on-the-relay.sh
    sed -e 's/BROKER_NATS_NEW_SESSION_PATH=native/BROKER_NATS_NEW_SESSION_PATH=legacy/' -e '/^begin session$/,/^pass$/d' "$services_script" >"$legacy_script"
    grep -q 'BROKER_NATS_NEW_SESSION_PATH=legacy' "$legacy_script" || fail "the services' script sets no path for new sessions"
    services_script=$legacy_script
  fi
  [ "${HOST_RECORDS_NATIVE_SERVERS:-}" != real ] || grep -q 'begin native-servers' "$services_script" || roles_at=service
  NATIVE_SERVICES_ROLES=$roles_at NATIVE_SERVICES_STAY=$real_services NATIVE_SERVICES_EVIDENCE_DIR=$(dirname "$work")/services start_process services bash "$services_script"
  await_start services "$services_pid" 1200 "Envoy's real services to be up" test -s "$real_services"
  service() { jq -er --arg name "$1" '.[$name]' "$real_services"; }
  nats_url=$(service servers)
  nats_monitor=
  service_tokens=$(service tokens)
  listener_nats_env=(NATS_SERVICE_TOKEN_FILE="$service_tokens/host-listener-hub-token")
  dispatch_listener_nats_env=(NATS_SERVICE_TOKEN_FILE="$service_tokens/dispatch-listener-hub-token")
  dispatch_nats_env=(NATS_SERVICE_TOKEN_FILE="$service_tokens/dispatch-hub-token" ENVOY_MACHINE_ID=dispatch)
  native_nats_url=$(jq -r '.nativeServers // empty' "$real_services")
  [ -z "$native_nats_url" ] || dispatch_nats_env+=(DISPATCH_NATIVE_NATS_URLS="$native_nats_url")
else
  nats_config=()
  if [[ $signs_in_with_the_broker == yes ]]; then
    bun "$root/scripts/e2e/lib/host-records-codex-hub.ts" "$work/nats-callout"
    nats_config=(-c "$work/nats-callout/nats.conf")
  fi
  start_process nats "$work/bin/natsd" -a 127.0.0.1 -p -1 -m -1 -js -store_dir "$work/nats-store" "${nats_config[@]}"
  reported_nats() { report_address "$work/logs/nats.log" 'Listening for client connections on '; }
  until_true 30 'NATS to report its bound socket' reported_nats
  nats_address=$(reported_nats)
  nats_port=${nats_address##*:}
  nats_url=nats://127.0.0.1:$nats_port
  reported_nats_monitor() { report_address "$work/logs/nats.log" 'Starting http monitor on '; }
  until_true 30 'NATS to report its monitor socket' reported_nats_monitor
  nats_monitor="http://$(reported_nats_monitor)"
  advertised_nats_port=$nats_port
  if [ "$advertise" != 127.0.0.1 ]; then
    start_held nats_forward advertised_nats_port PROXY_LISTEN_FD --host "$advertise" -- socat ACCEPT-FD:3,fork "TCP:127.0.0.1:$nats_port"
  fi
  private_projects=()
  if grep -q -- '-private-projects' "$root/packages/envoy/internal/testnats/cmd/fixturebuckets/main.go"; then private_projects=(-private-projects); fi
  "$work/bin/fixturebuckets" -url "$nats_url" "${private_projects[@]}" >"$work/logs/fixturebuckets.log" 2>&1 || fail "provision the buckets; see $work/logs/fixturebuckets.log"
  nats_named=nats://$advertise:$advertised_nats_port
fi
nats_named=${nats_named:-${nats_url%%,*}}
dispatch_identity_issuer_bin=$work/bin/dev-oidc-issuer
dispatch_identity_start
keep_port listener_socket local_listener_port
access_broker=
access_broker_pid=
calloutd_pid=
broker_listener_env=()
if [ -n "$real_services" ]; then
  access_broker=$(service broker)
  broker_listener_env=(ENVOY_AGENT_SECRETS_URL="$access_broker" ENVOY_AGENT_SECRETS_ACCOUNT_TOKEN_FILE="$service_tokens/host-listener-broker-token")
elif [[ $selected_hosts == *,pi,* || $selected_hosts == *,codex,* ]]; then
  FAKE_BROKER_PORT='' start_process access_broker bun "$root/packages/dispatch/e2e/fake-broker.ts"
  await_start access_broker "$access_broker_pid" 120 'the scoped broker fixture to report its port' report_port "$work/logs/access_broker.log" 'fake broker listener on 127\.0\.0\.1:'
  access_broker="http://127.0.0.1:$(report_port "$work/logs/access_broker.log" 'fake broker listener on 127\.0\.0\.1:')"
  broker_listener_env=(ENVOY_AGENT_SECRETS_URL="$access_broker" ENVOY_AGENT_SECRETS_ACCOUNT_TOKEN_FILE="$work/dispatch-listener-token")
fi
if [[ $signs_in_with_the_broker == yes && -z $real_services ]]; then
  start_process calloutd "$work/bin/calloutd" -keys "$work/nats-callout" -nats "$nats_url" -introspect "$access_broker/v1/oauth/introspect"
  await_start calloutd "$calloutd_pid" 90 'calloutd to report ready' grep -q 'calloutd: ready' "$work/logs/calloutd.log"
fi
port_listener=$local_listener_port
if [ "$advertise" != 127.0.0.1 ]; then
  start_held listener_forward port_listener PROXY_LISTEN_FD --host "$advertise" -- socat ACCEPT-FD:3,fork "TCP:127.0.0.1:$local_listener_port"
fi
listener_gate_origins=$(printf ",http://127.0.0.%s:$port_listener" {2..32})
if [ -n "$access_broker" ]; then broker_listener_env+=(ENVOY_PUBLIC_URL="http://$advertise:$port_listener" ENVOY_PROOF_ORIGINS="${listener_gate_origins#,}"); fi
start_listener() {
  setting_flags LEGION_E2E_RUN="$work" TMPDIR="$work/tmp" PATH="$PATH" HOME="$work/listener-home" \
    NATS_URLS="$nats_url" ENVOY_LISTEN_HOST=127.0.0.1 ENVOY_ALLOWED_HOSTS="$advertise" \
    ENVOY_MACHINE_ID=host-records ENVOY_CONSUMER_NAMES=fixed "${listener_nats_env[@]}" "${broker_listener_env[@]}"
  start_kept listener listener_socket ENVOY_LISTEN_FD "${setting_flags[@]}" --env "PORT=$local_listener_port" -- "$work/bin/envoy-listener"
  await_start listener "$listener_pid" 90 'listener health' curl -fsS --max-time 5 "http://127.0.0.1:$local_listener_port/healthz"
}
start_listener
session_delivery=${HOST_RECORDS_SESSION_DELIVERY:-listener}
endpoints_env=()
delivery_env=()
switch_proof=$(dirname "$work")/dispatch-switch
case "$session_delivery" in
  listener) ;;
  envoy)
    [ -n "$real_services" ] || fail 'HOST_RECORDS_SESSION_DELIVERY=envoy needs HOST_RECORDS_REAL_SERVICES=yes'
    mkdir -p "$switch_proof"
    endpoints_env=(ENVOY_DISPATCH_ENDPOINTS=on)
    delivery_env=(DISPATCH_SESSION_DELIVERY=envoy)
    [[ ,${HOST_RECORDS_AGENT_PROJECTS:-}, != *,PRIV,* ]] || delivery_env+=(DISPATCH_PRIVATE_SWITCH=PRIV)
    ;;
  *) fail "HOST_RECORDS_SESSION_DELIVERY is listener or envoy, not $session_delivery" ;;
esac
keep_port dispatch_listener_socket port_dispatch_listener
start_dispatch_listener() {
  setting_flags LEGION_E2E_RUN="$work" TMPDIR="$work/tmp" PATH="$PATH" HOME="$work/dispatch-listener-home" \
    NATS_URLS="$nats_url" ENVOY_MACHINE_ID=dispatch ENVOY_CONSUMER_NAMES=fixed \
    ENVOY_API_TOKEN=host-records-isolated-listener "${dispatch_listener_nats_env[@]}" "${dispatch_identity_listener_env[@]}" "${endpoints_env[@]}"
  start_kept dispatch_listener dispatch_listener_socket ENVOY_LISTEN_FD "${setting_flags[@]}" --env "PORT=$port_dispatch_listener" -- "$work/bin/envoy-listener"
  await_start dispatch_listener "$dispatch_listener_pid" 90 'Dispatch listener health' curl -fsS --max-time 5 -H 'Authorization: Bearer host-records-isolated-listener' "http://127.0.0.1:$port_dispatch_listener/healthz"
}
start_dispatch_listener
serves_dispatch() {
  curl -fsS --max-time 5 -H 'Authorization: Bearer host-records-isolated-listener' "http://127.0.0.1:$port_dispatch_listener/healthz" >"$switch_proof/listener-health.json" &&
    jq -e '.dispatch_endpoints == true' "$switch_proof/listener-health.json" >/dev/null
}
requests_for_dispatch() {
  curl -fsS --max-time 10 -H 'Authorization: Bearer host-records-isolated-listener' "http://127.0.0.1:$port_dispatch_listener/metrics" >"$work/dispatch-listener-metrics.txt" &&
    grep '^envoy_dispatch_endpoint_requests_total' "$work/dispatch-listener-metrics.txt" >"$switch_proof/requests.txt"
}
psql_env LEGION_TEST_PG_DSN -Xq -v ON_ERROR_STOP=1 -c "create database \"$database\""
created=1
psql_env LEGION_TEST_PG_DSN -Xq -v ON_ERROR_STOP=1 -c "create database \"$sessions\""
agent_token=$(od -An -N24 -tx1 /dev/urandom | tr -d ' \n')
signing_key=$(od -An -N32 -tx1 /dev/urandom | tr -d ' \n')
mkdir -p "$work/web"
printf '<!doctype html><title>Host records proof</title>\n' >"$work/web/index.html"
keep_port dispatch_socket local_dispatch_port
broker_dispatch_env=()
if [ -n "$access_broker" ]; then broker_dispatch_env=(DISPATCH_AGENT_SECRETS_URL="$access_broker" DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE="$work/dispatch-listener-token"); fi
if [ -n "$real_services" ]; then broker_dispatch_env=(DISPATCH_AGENT_SECRETS_URL="$access_broker" DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE="$service_tokens/dispatch-broker-token" "${dispatch_nats_env[@]}"); fi
start_dispatch() {
  local binary=$1
  setting_flags LEGION_E2E_RUN="$work" TMPDIR="$work/tmp" PATH="$PATH" HOME="$work/dispatch-home" \
    DATABASE_URL="$database_url" DISPATCH_AGENT_TOKEN="$agent_token" \
    DISPATCH_IDENTITY=header:X-Dispatch-User DISPATCH_IDENTITY_HEADER_TRUSTED=1 \
    DISPATCH_SERVER_URL="http://127.0.0.1:$local_dispatch_port" DISPATCH_PROOF_ORIGINS="$dispatch_origin$gate_origins" \
    DISPATCH_WEB_DIST="$work/web" DISPATCH_SIGNING_KEY="$signing_key" NATS_URLS="$nats_url" \
    ENVOY_URL="http://127.0.0.1:$port_dispatch_listener" "${dispatch_identity_dispatch_env[@]}" \
    "${broker_dispatch_env[@]}" "${delivery_env[@]}"
  start_kept dispatch dispatch_socket DISPATCH_LISTEN_FD "${setting_flags[@]}" --env "DISPATCH_PORT=$local_dispatch_port" -- "$binary"
  await_start dispatch "$dispatch_pid" 120 'scratch Dispatch health' curl -fsS --max-time 5 "http://127.0.0.1:$local_dispatch_port/healthz"
  [ "$session_delivery" = envoy ] || return 0
  has_its_rights() {
    curl -sS --max-time 5 "http://127.0.0.1:$local_dispatch_port/readyz" >"$switch_proof/dispatch-ready.json" &&
      jq -e '.ready == true and .missing == []' "$switch_proof/dispatch-ready.json" >/dev/null
  }
  until_true 120 'Dispatch at envoy to miss no NATS right' has_its_rights
  until_true 90 'the listener beside Dispatch to serve the endpoints for Dispatch' serves_dispatch
  requests_for_dispatch && grep -q 'endpoint="sends_resolve"' "$switch_proof/requests.txt" || fail 'the listener beside Dispatch shows no count of the sends that Dispatch asks about'
}
port_dispatch=$local_dispatch_port
if [ "$advertise" != 127.0.0.1 ]; then
  start_held dispatch_forward port_dispatch PROXY_LISTEN_FD --host "$advertise" -- socat ACCEPT-FD:3,fork "TCP:127.0.0.1:$local_dispatch_port"
fi
dispatch_origin="http://$advertise:$port_dispatch"
gate_origins=$(printf ",http://127.0.0.%s:$port_dispatch" {2..32})
start_dispatch "$work/bin/envoy-dispatch"
write_database_url() {
  DSN=$2 python3 -B - "$root/scripts/e2e/lib/loopback-dsn.py" >"$1" <<'PY' || fail "write ${1##*/}"
import importlib.util
import os
import sys
from urllib.parse import quote, urlencode

spec = importlib.util.spec_from_file_location("loopback_dsn", sys.argv[1])
loopback = importlib.util.module_from_spec(spec)
spec.loader.exec_module(loopback)
host, read = loopback.host_and_keywords(os.environ["DSN"], "the proof creates and drops isolated databases")
login = quote(read.get("user", ""), safe="")
if "password" in read:
    login += ":" + quote(read["password"], safe="")
address = f"[{host}]" if ":" in host else host
port = read.get("port") or "5432"
placed = ("user", "password", "host", "port", "dbname")
rest = urlencode({key: value for key, value in read.items() if key not in placed}, quote_via=quote)
print(f"postgres://{login}@{address}:{port}/{quote(read['dbname'], safe='')}" + (f"?{rest}" if rest else ""))
PY
}
write_database_url "$work/database-url" "$sessions_url"
write_database_url "$work/dispatch-database-url" "$database_url"
: >"$work/rig.json.tmp"
chmod 600 "$work/database-url" "$work/dispatch-database-url" "$work/rig.json.tmp"
jq -n --arg root "$root" --arg work "$work" --arg listener "http://$advertise:$port_listener" --arg dispatch "$dispatch_origin" --arg realServices "$real_services" --arg nats "$nats_named" --arg localNats "$nats_url" --arg natsMonitor "$nats_monitor" --arg database "$sessions" --arg databaseFile "$work/database-url" --arg dispatchDatabaseFile "$work/dispatch-database-url" --arg listenerBinary "$work/bin/envoy-listener" --arg accessBroker "$access_broker" --arg claude "$claude" --arg claudeVersion "$claude_version" --arg plugin "$work/head/plugin" --arg basePlugin "$base_plugin" --arg legion "$work/bin/legion" --arg token "$agent_token" '{root:$root,work:$work,listener:$listener,dispatch:$dispatch,nats:$nats,localNats:$localNats,natsMonitor:$natsMonitor,database:$database,databaseFile:$databaseFile,dispatchDatabaseFile:$dispatchDatabaseFile,listenerBinary:$listenerBinary,accessBroker:$accessBroker,realServices:$realServices,claude:$claude,claudeVersion:$claudeVersion,plugin:$plugin,basePlugin:$basePlugin,legion:$legion,agentToken:$token}' >"$work/rig.json.tmp"
mv "$work/rig.json.tmp" "$work/rig.json"
while IFS= read -r line; do
  [ "$line" != stop ] || break
  id=$(jq -er '.id | select(test("^[a-zA-Z0-9-]+$"))' <<<"$line")
  operation=$(jq -er .operation <<<"$line")
  case "$operation" in
    snapshot)
      stop_pid "$dispatch_pid"
      psql_env LEGION_TEST_PG_DSN -Xq -v ON_ERROR_STOP=1 -c "drop database if exists \"$snapshot\" with (force)"
      psql_env LEGION_TEST_PG_DSN -Xq -v ON_ERROR_STOP=1 -c "create database \"$snapshot\" template \"$database\""
      snapshot_created=1
      start_dispatch "$work/bin/envoy-dispatch"
      ;;
    restore-head|restore-base)
      [ -n "$snapshot_created" ] || fail 'no snapshot exists'
      stop_pid "$dispatch_pid"
      psql_env LEGION_TEST_PG_DSN -Xq -v ON_ERROR_STOP=1 -c "drop database \"$database\" with (force)"
      psql_env LEGION_TEST_PG_DSN -Xq -v ON_ERROR_STOP=1 -c "create database \"$database\" template \"$snapshot\""
      binary=$work/bin/envoy-dispatch
      [ "$operation" != restore-base ] || binary=$work/bin/dispatch-base
      [ -x "$binary" ] || fail 'the base Dispatch binary is missing'
      start_dispatch "$binary"
      ;;
    listeners-stop) stop_pid "$listener_pid"; stop_pid "$dispatch_listener_pid" ;;
    listeners-start) start_listener; start_dispatch_listener ;;
    listener-stop) stop_pid "$listener_pid" ;;
    listener-start) start_listener ;;
    listeners-pause) kill -STOP "$listener_pid" "$dispatch_listener_pid" ;;
    listeners-resume) kill -CONT "$listener_pid" "$dispatch_listener_pid" ;;
    *) fail "unknown stack operation $operation" ;;
  esac
  jq -n --arg id "$id" --arg operation "$operation" '{id:$id,operation:$operation,ok:true}' >"$work/command-$id.json.tmp"
  mv "$work/command-$id.json.tmp" "$work/command-$id.json"
done
if [ "$session_delivery" = envoy ]; then
  requests_for_dispatch || fail 'read the count of the requests for Dispatch at the end'
  awk '/endpoint="sends_resolve"/ && /outcome="(connected|no_receiver|stopped|handed_off)"/ && $NF > 0 { asked = 1 } END { exit !asked }' "$switch_proof/requests.txt" || note 'Dispatch at envoy asked the listener about no send'
fi
