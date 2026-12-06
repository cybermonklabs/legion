# shellcheck shell=bash
# Sourced by process proofs, never run as a check. The caller supplies root, work, evidence,
# note and fail, as lib/rig.sh requires, and installs its own EXIT trap calling
# project_privacy_cleanup. All functions run in that shell, not a command substitution.
#
# project_privacy_prepare creates fixture files, identities, held endpoints and separate databases.
# project_privacy_build builds the real programs unless PROJECT_PRIVACY_BIN_DIR names prebuilt ones.
# project_privacy_start starts the persistent fixtures and two broker replicas, listener and harness.
# project_privacy_services_stop/start/restart retain the issuer, hub, fronts, sockets and all stores.
# project_privacy_broker_stop/start/restart INDEX operate on one replica (1 or 2).
# project_privacy_cleanup stops everything this library started and drops only databases it created.
# It retains files and logs for the caller to collect; it produces no proof verdict.

# shellcheck source=scripts/e2e/lib/rig.sh
. "$root/scripts/e2e/lib/rig.sh"
# shellcheck source=packages/envoy/scripts/lib/exec-env.sh
. "$root/packages/envoy/scripts/lib/exec-env.sh"

declare -A privacy_log_generation=()

_privacy_reset_log() {
  local name=$1 log="$evidence/logs/$1.log"
  privacy_log_generation[$name]=$((${privacy_log_generation[$name]:-0} + 1))
  if [ -f "$log" ]; then mv -- "$log" "$log.${privacy_log_generation[$name]}"; fi
}

_privacy_stop() {
  local variable=${1}_pid pid
  pid=${!variable:-}
  [ -n "$pid" ] || return 0
  stop_pid "$pid"
  wait "$pid" 2>/dev/null || true
  printf -v "$variable" '%s' ''
}

_privacy_json_address() {
  jq -Rner '[inputs | fromjson? | select(.message == "broker listening") | .addr][0] // empty' "$1"
}

_privacy_front_port() { report_port "$1" 'front listening addr=[^ ]*:'; }
_privacy_issuer_url() {
  jq -Rner '[inputs | capture("issuer listening url=(?<url>http://[^ ]+)")? | .url][0] // empty' "$1"
}
_privacy_http_ready() { curl --noproxy '*' -fsS --max-time 2 "$1" >/dev/null; }

# Normalize through libpq's existing loopback guard, including the dbname query override.
# The resulting keyword DSN can also carry pgx's pool cap without rewriting a URI by hand.
_privacy_database() {
  local -
  set +x
  local variable=$1 database_variable=$2 owned_variable=$3 name normalized host
  if [ -z "${!variable:-}" ]; then
    [ -n "${LEGION_TEST_PG_DSN:-}" ] || fail "LEGION_TEST_PG_DSN is required to create $variable"
    require_loopback_env host LEGION_TEST_PG_DSN 'this run creates and drops its own databases' || fail "$host"
    name="privacy_${database_variable,,}_${BASHPID}_${RANDOM}"
    run_database_url_env normalized LEGION_TEST_PG_DSN "$name" 'this run creates and drops its own databases' || fail "$normalized"
    psql_env LEGION_TEST_PG_DSN -X -v ON_ERROR_STOP=1 -v database="$name" >&2 <<'SQL' || fail "could not create the fixture database for $variable"
CREATE DATABASE :"database";
SQL
    printf -v "$owned_variable" '%s' 1
    printf -v "$database_variable" '%s' "$name"
    printf -v "$variable" '%s' "$normalized"
  else
    require_loopback_env host "$variable" 'the harness migrates this supplied database but never drops it' || fail "$host"
    name=$(psql_env "$variable" -X -At -v ON_ERROR_STOP=1 -c 'SELECT current_database()') || fail "could not read the database named by $variable"
    run_database_url_env normalized "$variable" "$name" 'the harness migrates this supplied database but never drops it' || fail "$normalized"
    printf -v "$variable" '%s' "$normalized"
  fi
}

# Inputs: SWITCH_HARNESS_DIR (else work/project-privacy), SWITCH_HARNESS_HOST (else loopback),
# SWITCH_HARNESS_PROJECTS (else PRIV,OTHER), SWITCH_HARNESS_DATABASE_URL and
# PROJECT_PRIVACY_BROKER_DATABASE_URL (else create two databases on LEGION_TEST_PG_DSN).
# PROJECT_PRIVACY_BIN_DIR may name prebuilt cipherd, listener, natsd, dev-oidc-issuer,
# dev-proxy-stands and switchharness.test. prepare itself starts only port keepers.
project_privacy_prepare() {
  local -
  set +x
  local PGHOSTADDR='' PGSERVICE='' PGSERVICEFILE=''
  local SCRIPT_DIR RUN_SUFFIX PROJECT_ACCESS CALLOUT BROKER_DATABASE_URL POSTGRES_QUERY
  [ "${privacy_prepared:-0}" = 0 ] || fail 'project_privacy_prepare was already called; use the restart functions'
  timeout_hook=${timeout_hook:-}
  : "${TMPDIR:?TMPDIR must name the scratch filesystem for this run}"
  WORK_DIR=${SWITCH_HARNESS_DIR:-$work/project-privacy}
  case "$WORK_DIR/" in "$TMPDIR/"*) ;; *) fail 'SWITCH_HARNESS_DIR must be under TMPDIR' ;; esac
  mkdir -p "$WORK_DIR" "$evidence/logs"
  chmod 700 "$WORK_DIR"
  privacy_prepared=1
  privacy_host=${SWITCH_HARNESS_HOST:-127.0.0.1}
  privacy_url_host=$privacy_host
  case "$privacy_url_host" in *:*) privacy_url_host="[$privacy_url_host]" ;; esac
  SWITCH_HARNESS_DIR=$WORK_DIR
  SWITCH_HARNESS_PROJECTS=${SWITCH_HARNESS_PROJECTS:-PRIV,OTHER}
  privacy_build=0
  if [ -z "${PROJECT_PRIVACY_BIN_DIR:-}" ]; then
    PROJECT_PRIVACY_BIN_DIR=$WORK_DIR/bin
    privacy_build=1
  fi
  privacy_owned_broker_db=0 privacy_owned_dispatch_db=0
  privacy_broker_db='' privacy_dispatch_db=''
  _privacy_database SWITCH_HARNESS_DATABASE_URL privacy_dispatch_db privacy_owned_dispatch_db
  _privacy_database PROJECT_PRIVACY_BROKER_DATABASE_URL privacy_broker_db privacy_owned_broker_db
  local dispatch_store broker_store
  dispatch_store=$(psql_env SWITCH_HARNESS_DATABASE_URL -X -At -v ON_ERROR_STOP=1 -c "SELECT current_database() || '@' || coalesce(inet_server_addr()::text, 'unix') || ':' || current_setting('port')") || fail 'could not identify the Dispatch store'
  broker_store=$(psql_env PROJECT_PRIVACY_BROKER_DATABASE_URL -X -At -v ON_ERROR_STOP=1 -c "SELECT current_database() || '@' || coalesce(inet_server_addr()::text, 'unix') || ':' || current_setting('port')") || fail 'could not identify the broker store'
  [ "$dispatch_store" != "$broker_store" ] || fail 'the broker and Dispatch require separate databases'

  # Reuse the local stack's actual identity and callout setup, without invoking its modes or
  # project_access_broker_setup (which also starts an unrelated Docker airlock).
  SCRIPT_DIR=$root/packages/envoy/scripts
  RUN_SUFFIX="privacy-$BASHPID-$RANDOM"
  PROJECT_ACCESS=true CALLOUT=true
  API_ACCOUNT=system:serviceaccount:harness:dispatch
  LISTENER_ACCOUNT=system:serviceaccount:harness:listener
  BROKER_AUDIENCE=legion-broker-pod EXCHANGE_AUDIENCE=legion-broker-exchange
  # shellcheck source=packages/envoy/scripts/lib/project-access-stack.sh
  . "$SCRIPT_DIR/lib/project-access-stack.sh"
  BROKER_DATABASE_URL=$PROJECT_PRIVACY_BROKER_DATABASE_URL POSTGRES_QUERY=''
  # shellcheck source=packages/envoy/scripts/lib/callout-stack.sh
  . "$SCRIPT_DIR/lib/callout-stack.sh"
  BROKER_POOL_DATABASE_URL="$PROJECT_PRIVACY_BROKER_DATABASE_URL pool_max_conns=10"
  SWITCH_HARNESS_BROKER_ACCESS_ACCOUNT=$BROKER_ACCESS_ACCOUNT
  SWITCH_HARNESS_BROKER_TOKEN_FILE=$WORK_DIR/dispatch-broker-token
  SWITCH_HARNESS_NATS_CREDS_FILE=$callout_dispatch_token
  SWITCH_HARNESS_LISTENER_TOKEN_FILE=$WORK_DIR/dispatch-listener-token
  privacy_listener_audience=legion-envoy-listener
  PROJECT_PRIVACY_LISTENER_TOKEN_FILE=$WORK_DIR/listener-broker-token
  PROJECT_PRIVACY_OPERATOR_TOKEN_FILE=$WORK_DIR/operator-nats-token
  PROJECT_PRIVACY_BUCKET_READER_TOKEN_FILE=$WORK_DIR/bucket-reader-nats-token
  PROJECT_PRIVACY_OUTSIDE_TOKEN_FILE=$WORK_DIR/outside-exchange-token
  PROJECT_PRIVACY_OUTSIDE_POD_TOKEN_FILE=$WORK_DIR/outside-pod-token
  PROJECT_PRIVACY_REGISTRAR_TOKEN_FILE=$WORK_DIR/registrar-token
  PROJECT_PRIVACY_JOB_TOKEN_FILE=$WORK_DIR/outside-job-token
  privacy_outside_account=system:serviceaccount:harness:outside
  privacy_registrar_account=system:serviceaccount:harness:registrar
  privacy_operator_account=system:serviceaccount:harness:nats-operator
  privacy_reader_account=system:serviceaccount:harness:private-project-reader
  PROJECT_PRIVACY_ISSUER_ARGS=("${callout_issuer_args[@]}"
    --token "$BROKER_AUDIENCE=$API_ACCOUNT=$SWITCH_HARNESS_BROKER_TOKEN_FILE"
    --token "$BROKER_AUDIENCE=$LISTENER_ACCOUNT=$PROJECT_PRIVACY_LISTENER_TOKEN_FILE"
    --token "$privacy_listener_audience=$API_ACCOUNT=$SWITCH_HARNESS_LISTENER_TOKEN_FILE"
    --token "$DISPATCH_AUDIENCE=$BROKER_ACCESS_ACCOUNT=$BROKER_ACCESS_TOKEN_FILE"
    --token "$BROKER_AUDIENCE=$privacy_registrar_account=$PROJECT_PRIVACY_REGISTRAR_TOKEN_FILE"
    --token "$EXCHANGE_AUDIENCE=$privacy_outside_account=$PROJECT_PRIVACY_OUTSIDE_TOKEN_FILE"
    --token "$BROKER_AUDIENCE=$privacy_outside_account=$PROJECT_PRIVACY_OUTSIDE_POD_TOKEN_FILE"
    --token "$EXCHANGE_AUDIENCE=system:serviceaccount:harness:outside-job=$PROJECT_PRIVACY_JOB_TOKEN_FILE"
    --token "$callout_audience=$privacy_operator_account=$PROJECT_PRIVACY_OPERATOR_TOKEN_FILE"
    --token "$callout_audience=$privacy_reader_account=$PROJECT_PRIVACY_BUCKET_READER_TOKEN_FILE")
  privacy_exchange_accounts="$privacy_outside_account=="
  privacy_logins="project-privacy-registrar=$privacy_registrar_account"
  privacy_registrars="$privacy_registrar_account=$privacy_outside_account"
  privacy_daemon_services=''
  local project lower daemon pod
  IFS=, read -r -a privacy_projects <<<"$SWITCH_HARNESS_PROJECTS"
  for project in "${privacy_projects[@]}"; do
    [[ "$project" =~ ^[A-Z][A-Z0-9]{1,9}$ ]] || fail "invalid fixture project key: $project"
    lower=${project,,}
    daemon="system:serviceaccount:harness:daemon-$lower"
    pod="system:serviceaccount:legion-$lower:worker"
    privacy_exchange_accounts+=" $daemon=$project=harness-owner@example.com=legion-daemon:$project $pod=$project=harness-owner@example.com"
    privacy_logins+=" legion-daemon-$lower=$daemon legion-worker-$lower=$pod"
    privacy_registrars+=" $daemon=$pod"
    privacy_daemon_services+=" daemon/-/-=$daemon"
    PROJECT_PRIVACY_ISSUER_ARGS+=(
      --token "$BROKER_AUDIENCE=$daemon=$WORK_DIR/$project-registrar-token"
      --token "$EXCHANGE_AUDIENCE=$daemon=$WORK_DIR/$project-daemon-exchange-token"
      --token "$callout_audience=$daemon=$WORK_DIR/$project-daemon-nats-token"
      --token "$BROKER_AUDIENCE=$pod=$WORK_DIR/$project-pod-token"
      --token "$EXCHANGE_AUDIENCE=$pod=$WORK_DIR/$project-exchange-token")
  done
  privacy_memory=$WORK_DIR/broker-memory.json
  if [ ! -f "$privacy_memory" ]; then
    (umask 077; jq -n --arg projects "$SWITCH_HARNESS_PROJECTS" '{secrets: ([$projects | split(",")[] | {name: ("switchharness/" + ascii_downcase + "-key"), tags: {owner: "shared", tier: "agent", "dispatch-project": .}, value: "disposable-project-value"}] + [{name: "switchharness/public-key", tags: {owner: "shared", tier: "agent"}, value: "disposable-public-value"}])}' >"$privacy_memory") || fail 'could not write the memory secret fixture'
  fi

  _privacy_keep privacy_dispatch_port SWITCH_HARNESS_DISPATCH_PORT
  _privacy_keep privacy_minter_port SWITCH_HARNESS_MINTER_PORT
  _privacy_keep privacy_listener_port PROJECT_PRIVACY_LISTENER_PORT
  SWITCH_HARNESS_DISPATCH_URL="http://$privacy_url_host:$SWITCH_HARNESS_DISPATCH_PORT"
  SWITCH_HARNESS_MINTER_URL="http://$privacy_url_host:$SWITCH_HARNESS_MINTER_PORT"
  PROJECT_PRIVACY_LISTENER_URL="http://$privacy_url_host:$PROJECT_PRIVACY_LISTENER_PORT"
  SWITCH_HARNESS_READY_FILE=$WORK_DIR/harness-ready.json
  privacy_nats_ready=$WORK_DIR/nats-ready.json
  # These arrays are the caller's extension points for additional real identities or controls.
  # Keep any additions for subsequent starts, so a restart changes no identity configuration.
  PROJECT_PRIVACY_BROKER_ENV=()
  PROJECT_PRIVACY_HARNESS_ENV=()
}

_privacy_keep() {
  local name=$1
  rm -f -- "$work/$name.port" "$work/$name.sock"
  start_process "$name" exec_with_env PATH="$PATH" TMPDIR="$TMPDIR" LEGION_E2E_RUN="$work" \
    -- python3 "$root/scripts/e2e/lib/held-port.py" keep --host "$privacy_host" \
    --port-file "$work/$name.port" --socket "$work/$name.sock"
  await_port_file "$name" "$work/$name.port" "$2"
}

project_privacy_build() {
  local -
  set +x
  [ "${privacy_prepared:-0}" = 1 ] || fail 'call project_privacy_prepare before project_privacy_build'
  if [ "$privacy_build" = 1 ]; then
    mkdir -p "$PROJECT_PRIVACY_BIN_DIR" "$WORK_DIR/go-build" "$WORK_DIR/go-mod"
    (
      cd "$root/packages/envoy" &&
        export GOCACHE="$WORK_DIR/go-build" GOMODCACHE="$WORK_DIR/go-mod" &&
        go build -o "$PROJECT_PRIVACY_BIN_DIR/" ./cmd/cipherd ./cmd/listener ./internal/testnats/cmd/natsd ./cmd/dev-oidc-issuer ./cmd/dev-proxy-stands &&
        go test -c -tags switchharness -o "$PROJECT_PRIVACY_BIN_DIR/switchharness.test" ./internal/dispatch/api/
    ) || fail 'could not build the process fixture programs'
  fi
  local binary
  for binary in cipherd listener natsd dev-oidc-issuer dev-proxy-stands switchharness.test; do
    [ -x "$PROJECT_PRIVACY_BIN_DIR/$binary" ] || fail "missing prebuilt fixture program: $PROJECT_PRIVACY_BIN_DIR/$binary"
  done
}

_privacy_fixtures_start() {
  if [ "${privacy_fixtures_started:-0}" = 1 ]; then
    local name variable
    for name in privacy_issuer privacy_nats privacy_broker_front_1 privacy_broker_front_2; do
      variable=${name}_pid
      [ -n "${!variable:-}" ] && [ "$(proc_start "${!variable}")" = "${started_at[${!variable}]:-gone}" ] ||
        fail "$name stopped; create a new fixture run rather than silently replacing its trust or endpoint"
    done
    return 0
  fi
  privacy_fixtures_started=1
  _privacy_reset_log privacy_issuer
  start_process privacy_issuer exec_with_env PATH="$PATH" TMPDIR="$TMPDIR" LEGION_E2E_RUN="$work" \
    -- "$PROJECT_PRIVACY_BIN_DIR/dev-oidc-issuer" "${PROJECT_PRIVACY_ISSUER_ARGS[@]}"
  await_start privacy_issuer "$privacy_issuer_pid" 60 'the persistent issuer URL' _privacy_issuer_url "$evidence/logs/privacy_issuer.log"
  SWITCH_HARNESS_ISSUER_URL=$(_privacy_issuer_url "$evidence/logs/privacy_issuer.log")

  _privacy_reset_log privacy_nats
  rm -f -- "$privacy_nats_ready"
  start_process privacy_nats exec_with_env PATH="$PATH" TMPDIR="$TMPDIR" LEGION_E2E_RUN="$work" \
    -- "$PROJECT_PRIVACY_BIN_DIR/natsd" -a "$privacy_host" -p -1 -store_dir "$WORK_DIR/nats-store" \
    "${callout_natsd_args[@]}" -ready-file "$privacy_nats_ready"
  await_start privacy_nats "$privacy_nats_pid" 60 'NATS bound addresses and retained callout keys' \
    jq -e '.client_url != null and .monitor_url != null' "$privacy_nats_ready"
  SWITCH_HARNESS_NATS_URL=$(jq -er .client_url "$privacy_nats_ready")
  PROJECT_PRIVACY_NATS_MONITOR_URL=$(jq -er .monitor_url "$privacy_nats_ready")
  callout_broker_env=(BROKER_NATS_URLS="$SWITCH_HARNESS_NATS_URL"
    BROKER_NATS_SEED_FILE="$callout_dir/service.seed"
    BROKER_NATS_ISSUER_SEED_FILE="$callout_dir/issuer.seed"
    BROKER_NATS_XKEY_SEED_FILE="$callout_dir/xkey.seed"
    BROKER_NATS_SERVICES="listener/$LISTENER_MACHINE_ID/*=$LISTENER_ACCOUNT dispatch/dispatch-switchharness/*=$API_ACCOUNT operator/-/*=$privacy_operator_account private-projects/-/*=$privacy_reader_account$privacy_daemon_services"
    BROKER_NATS_K8S_AUDIENCE="$callout_audience")
  local index name port
  for index in 1 2; do
    name=privacy_broker_front_$index
    : >"$WORK_DIR/broker-$index-backend"
    _privacy_reset_log "$name"
    start_process "$name" exec_with_env PATH="$PATH" TMPDIR="$TMPDIR" LEGION_E2E_RUN="$work" \
      -- "$PROJECT_PRIVACY_BIN_DIR/dev-proxy-stands" front --listen "$privacy_url_host:0" \
      --backends-file "$WORK_DIR/broker-$index-backend"
    local variable=${name}_pid
    await_start "$name" "${!variable}" 30 "broker $index's persistent TCP front" _privacy_front_port "$evidence/logs/$name.log"
    port=$(_privacy_front_port "$evidence/logs/$name.log")
    printf -v "PROJECT_PRIVACY_BROKER_${index}_URL" '%s' "http://$privacy_url_host:$port"
  done
  SWITCH_HARNESS_BROKER_URL=$PROJECT_PRIVACY_BROKER_1_URL
}

# cipherd has no inherited-listener option. Each replica therefore binds port zero behind its
# own persistent byte-for-byte front, as dev-airlock.sh does. Both use the first front as their
# public OAuth issuer and the same database; the fronts make no authorization decision.
project_privacy_broker_start() {
  local -
  set +x
  local index=$1 name variable address
  case "$index" in 1 | 2) ;; *) fail 'broker index must be 1 or 2' ;; esac
  name=privacy_broker_$index variable=privacy_broker_${index}_pid
  [ -z "${!variable:-}" ] || fail "broker $index already has a process; stop it before starting it"
  _privacy_reset_log "$name"
  start_process "$name" exec_with_env PATH="$PATH" TMPDIR="$TMPDIR" LEGION_E2E_RUN="$work" \
    BROKER_DATABASE_URL="$BROKER_POOL_DATABASE_URL" BROKER_LISTEN_ADDR=127.0.0.1:0 \
    BROKER_PUBLIC_URL="$PROJECT_PRIVACY_BROKER_1_URL" BROKER_METRICS_LISTEN_ADDR=127.0.0.1:0 \
    BROKER_DRAIN_SECONDS=0 BROKER_SIGNIN=off BROKER_SECRETS_STORE=memory \
    BROKER_SECRETS_PREFIX=switchharness/ BROKER_MEMORY_SECRETS_FILE="$privacy_memory" \
    BROKER_K8S_OIDC_ISSUER="$SWITCH_HARNESS_ISSUER_URL" BROKER_K8S_OIDC_AUDIENCE="$BROKER_AUDIENCE" \
    BROKER_API_ACCOUNTS="dispatch=$API_ACCOUNT listener=$LISTENER_ACCOUNT" \
    BROKER_PROJECT_ACCESS_URL="$SWITCH_HARNESS_DISPATCH_URL" BROKER_PROJECT_ACCESS_TOKEN_FILE="$BROKER_ACCESS_TOKEN_FILE" \
    BROKER_EXCHANGE_K8S_AUDIENCE="$EXCHANGE_AUDIENCE" BROKER_EXCHANGE_ACCOUNTS="$privacy_exchange_accounts" \
    BROKER_EXCHANGE_JOB_ACCOUNTS="system:serviceaccount:harness:outside-job=public,$SWITCH_HARNESS_PROJECTS=project-privacy-outside-job" \
    BROKER_SERVICE_LOGINS="$privacy_logins" BROKER_POD_REGISTRARS="$privacy_registrars" \
    BROKER_PRIVATE_PLACEMENT_NAMESPACES='legion-{key} legion-{key}-sessions' \
    "${callout_broker_env[@]}" "${PROJECT_PRIVACY_BROKER_ENV[@]}" -- "$PROJECT_PRIVACY_BIN_DIR/cipherd"
  await_start "$name" "${!variable}" 120 "broker $index's migrated database and bound API" _privacy_json_address "$evidence/logs/$name.log"
  address=$(_privacy_json_address "$evidence/logs/$name.log")
  printf '%s\n' "$address" >"$WORK_DIR/broker-$index-backend.tmp"
  mv -- "$WORK_DIR/broker-$index-backend.tmp" "$WORK_DIR/broker-$index-backend"
  await_start "$name" "${!variable}" 60 "broker $index's HTTP health" _privacy_http_ready "http://$address/healthz"
  await_start "$name" "${!variable}" 60 "broker $index's NATS auth service" \
    grep -q 'the NATS auth service is answering' "$evidence/logs/$name.log"
}

project_privacy_broker_stop() {
  case "$1" in 1 | 2) ;; *) fail 'broker index must be 1 or 2' ;; esac
  : >"$WORK_DIR/broker-$1-backend.tmp"
  mv -- "$WORK_DIR/broker-$1-backend.tmp" "$WORK_DIR/broker-$1-backend"
  _privacy_stop "privacy_broker_$1"
}
project_privacy_broker_restart() {
  project_privacy_broker_stop "$1"
  project_privacy_broker_start "$1"
}

_privacy_listener_start() {
  local -
  set +x
  _privacy_reset_log privacy_listener
  start_process privacy_listener exec_with_env PATH="$PATH" TMPDIR="$TMPDIR" LEGION_E2E_RUN="$work" \
    ENVOY_API_TOKEN="$(python3 -c 'import secrets; print(secrets.token_hex(32))')" ENVOY_MACHINE_ID="$LISTENER_MACHINE_ID" \
    ENVOY_HOST_BRIDGE="$privacy_host" ENVOY_PUBLIC_URL="$PROJECT_PRIVACY_LISTENER_URL" \
    ENVOY_OIDC_ISSUER="$SWITCH_HARNESS_ISSUER_URL" ENVOY_OIDC_AUDIENCE="$privacy_listener_audience" \
    ENVOY_DISPATCH_PRINCIPAL="$API_ACCOUNT" \
    ENVOY_ALLOW_REMOTE_NATS=1 \
    ENVOY_AGENT_SECRETS_URL="$SWITCH_HARNESS_BROKER_URL" \
    ENVOY_AGENT_SECRETS_ACCOUNT_TOKEN_FILE="$PROJECT_PRIVACY_LISTENER_TOKEN_FILE" \
    NATS_URLS="$SWITCH_HARNESS_NATS_URL" "${callout_listener_env[@]}" \
    -- python3 "$root/scripts/e2e/lib/held-port.py" exec --from "$work/privacy_listener_port.sock" \
    --fd-env ENVOY_LISTEN_FD -- "$PROJECT_PRIVACY_BIN_DIR/listener"
  await_start privacy_listener "$privacy_listener_pid" 120 'the real listener serving /v1' _privacy_http_ready "$PROJECT_PRIVACY_LISTENER_URL/readyz"
}

_privacy_harness_exec() {
  local -
  set +x
  local -a settings=(PATH="$PATH" TMPDIR="$TMPDIR" LEGION_E2E_RUN="$work"
    SWITCH_HARNESS_PROCESS_PROOF=1 SWITCH_HARNESS_HOST="$privacy_host"
    SWITCH_HARNESS_DIR="$WORK_DIR" SWITCH_HARNESS_PROJECTS="$SWITCH_HARNESS_PROJECTS"
    SWITCH_HARNESS_DATABASE_URL="$SWITCH_HARNESS_DATABASE_URL"
    SWITCH_HARNESS_BROKER_URL="$SWITCH_HARNESS_BROKER_URL"
    SWITCH_HARNESS_BROKER_TOKEN_FILE="$SWITCH_HARNESS_BROKER_TOKEN_FILE"
    SWITCH_HARNESS_BROKER_ACCESS_ACCOUNT="$SWITCH_HARNESS_BROKER_ACCESS_ACCOUNT"
    SWITCH_HARNESS_LISTENER_URL="$PROJECT_PRIVACY_LISTENER_URL"
    SWITCH_HARNESS_LISTENER_TOKEN_FILE="$SWITCH_HARNESS_LISTENER_TOKEN_FILE"
    ENVOY_ALLOW_REMOTE_NATS=1
    SWITCH_HARNESS_NATS_URL="$SWITCH_HARNESS_NATS_URL" SWITCH_HARNESS_NATS_CREDS_FILE="$SWITCH_HARNESS_NATS_CREDS_FILE"
    SWITCH_HARNESS_ISSUER_URL="$SWITCH_HARNESS_ISSUER_URL" SWITCH_HARNESS_READY_FILE="$SWITCH_HARNESS_READY_FILE"
    SWITCH_HARNESS_DISPATCH_PORT="$SWITCH_HARNESS_DISPATCH_PORT" SWITCH_HARNESS_MINTER_PORT="$SWITCH_HARNESS_MINTER_PORT"
    DISPATCH_CLOSING_CONFIRMERS="${DISPATCH_CLOSING_CONFIRMERS:-}"
    DISPATCH_REPOSITORY_STOPPERS="${DISPATCH_REPOSITORY_STOPPERS:-}")
  if [ "${SWITCH_HARNESS_ACCESS_ACCOUNTS+x}" = x ]; then settings+=(SWITCH_HARNESS_ACCESS_ACCOUNTS="$SWITCH_HARNESS_ACCESS_ACCOUNTS"); fi
  # held-port.py always puts its socket at descriptor 3. Save Dispatch at 4 before acquiring
  # the minter's descriptor 3; both are copies of keepers' sockets, never released port numbers.
  cd "$root/packages/envoy/internal/dispatch/api" &&
    exec_with_env "${settings[@]}" "${PROJECT_PRIVACY_HARNESS_ENV[@]}" -- \
      python3 "$root/scripts/e2e/lib/held-port.py" exec --from "$work/privacy_dispatch_port.sock" \
      --fd-env SWITCH_HARNESS_DISPATCH_FD -- bash -c \
      'exec 4<&3; export SWITCH_HARNESS_DISPATCH_FD=4; exec "$@"' privacy-harness \
      python3 "$root/scripts/e2e/lib/held-port.py" exec --from "$work/privacy_minter_port.sock" \
      --fd-env SWITCH_HARNESS_MINTER_FD -- "$PROJECT_PRIVACY_BIN_DIR/switchharness.test" \
      -test.run '^TestSwitchHarnessServes$' -test.v -test.timeout 0
}

project_privacy_services_start() {
  [ "${privacy_fixtures_started:-0}" = 1 ] || fail 'call project_privacy_start before starting services again'
  _privacy_fixtures_start
  project_privacy_broker_start 1
  project_privacy_broker_start 2
  _privacy_listener_start
  _privacy_reset_log privacy_harness
  rm -f -- "$SWITCH_HARNESS_READY_FILE"
  start_process privacy_harness _privacy_harness_exec
  await_start privacy_harness "$privacy_harness_pid" 120 'the process-only switch harness ready-address file' \
    jq -e --arg dispatch "$SWITCH_HARNESS_DISPATCH_URL" --arg minter "$SWITCH_HARNESS_MINTER_URL" \
    --arg issuer "$SWITCH_HARNESS_ISSUER_URL" --arg broker "$SWITCH_HARNESS_BROKER_URL" --arg nats "$SWITCH_HARNESS_NATS_URL" \
    '.process_proof == true and .database_owned == false and .dispatch_url == $dispatch and .minter_url == $minter and .issuer_url == $issuer and .broker_url == $broker and .nats_url == $nats' "$SWITCH_HARNESS_READY_FILE"
  await_start privacy_harness "$privacy_harness_pid" 30 'the unchanged switchharness ready line' \
    grep -qx 'switchharness ready' "$evidence/logs/privacy_harness.log"
  _privacy_register_pods
  SWITCH_HARNESS_LISTENER_URL=$PROJECT_PRIVACY_LISTENER_URL
  SWITCH_HARNESS_PROCESS_PROOF=1 SWITCH_HARNESS_HOST=$privacy_host
  export SWITCH_HARNESS_PROCESS_PROOF SWITCH_HARNESS_HOST SWITCH_HARNESS_PROJECTS
  export SWITCH_HARNESS_DISPATCH_URL SWITCH_HARNESS_MINTER_URL SWITCH_HARNESS_ISSUER_URL
  export SWITCH_HARNESS_BROKER_URL SWITCH_HARNESS_BROKER_TOKEN_FILE SWITCH_HARNESS_BROKER_ACCESS_ACCOUNT
  export SWITCH_HARNESS_NATS_URL SWITCH_HARNESS_NATS_CREDS_FILE SWITCH_HARNESS_DATABASE_URL SWITCH_HARNESS_DIR SWITCH_HARNESS_READY_FILE
  export SWITCH_HARNESS_LISTENER_URL SWITCH_HARNESS_LISTENER_TOKEN_FILE
  export PROJECT_PRIVACY_LISTENER_URL PROJECT_PRIVACY_NATS_MONITOR_URL PROJECT_PRIVACY_BROKER_1_URL PROJECT_PRIVACY_BROKER_2_URL
  export PROJECT_PRIVACY_LISTENER_TOKEN_FILE PROJECT_PRIVACY_OPERATOR_TOKEN_FILE PROJECT_PRIVACY_BUCKET_READER_TOKEN_FILE
  export PROJECT_PRIVACY_OUTSIDE_TOKEN_FILE PROJECT_PRIVACY_OUTSIDE_POD_TOKEN_FILE PROJECT_PRIVACY_REGISTRAR_TOKEN_FILE PROJECT_PRIVACY_JOB_TOKEN_FILE
}

# Register the real pod binding through the broker's API, not a SQL seed. The persistent issuer
# keeps each account's two audience files on the same pod uid, including across service restarts.
_privacy_register_pod() {
  local -
  set +x
  local broker=$1 registrar=$2 pod=$3 session=$4 body
  body=$(jq -cn --rawfile token "$pod" --arg session "$session" '{pod_token: ($token | rtrimstr("\n")), session: $session}') || fail 'could not read the pod token fixture'
  curl --noproxy '*' -fsS --max-time 20 -X POST "$broker/v1/oauth/exchange/pod-sessions" \
    -H @<(printf 'Authorization: Bearer %s\n' "$(<"$registrar")") -H 'Content-Type: application/json' \
    --data-binary @- <<<"$body" > /dev/null || fail "could not register fixture pod session $session"
}
_privacy_register_pods() {
  _privacy_register_pod "$SWITCH_HARNESS_BROKER_URL" "$PROJECT_PRIVACY_REGISTRAR_TOKEN_FILE" "$PROJECT_PRIVACY_OUTSIDE_POD_TOKEN_FILE" project-privacy-outside
  local project
  for project in "${privacy_projects[@]}"; do
    _privacy_register_pod "$SWITCH_HARNESS_BROKER_URL" "$WORK_DIR/$project-registrar-token" "$WORK_DIR/$project-pod-token" "project-privacy-${project,,}-worker"
  done
}

project_privacy_start() {
  _privacy_fixtures_start
  project_privacy_services_start
}
project_privacy_services_stop() {
  _privacy_stop privacy_harness
  _privacy_stop privacy_listener
  project_privacy_broker_stop 2
  project_privacy_broker_stop 1
}
project_privacy_services_restart() {
  project_privacy_services_stop
  project_privacy_services_start
}

project_privacy_cleanup() {
  local -
  set +x
  local PGHOSTADDR='' PGSERVICE='' PGSERVICEFILE=''
  [ "${privacy_prepared:-0}" = 1 ] || return 0
  project_privacy_services_stop
  local name
  for name in privacy_broker_front_2 privacy_broker_front_1 privacy_nats privacy_issuer privacy_listener_port privacy_minter_port privacy_dispatch_port; do
    _privacy_stop "$name"
  done
  if [ "$privacy_owned_dispatch_db" = 1 ]; then
    psql_env LEGION_TEST_PG_DSN -X -v ON_ERROR_STOP=1 -v database="$privacy_dispatch_db" >&2 <<'SQL' || return
DROP DATABASE :"database";
SQL
    privacy_owned_dispatch_db=0
  fi
  if [ "$privacy_owned_broker_db" = 1 ]; then
    psql_env LEGION_TEST_PG_DSN -X -v ON_ERROR_STOP=1 -v database="$privacy_broker_db" >&2 <<'SQL' || return
DROP DATABASE :"database";
SQL
    privacy_owned_broker_db=0
  fi
}
