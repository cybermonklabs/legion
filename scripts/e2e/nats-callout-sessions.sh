#!/usr/bin/env bash


set -Eeuo pipefail
set +x

pg_dsn=${LEGION_TEST_PG_DSN:-${DATABASE_URL:-}}
evidence=${NATS_CALLOUT_SESSIONS_EVIDENCE_DIR:-}
outputs=${TEST_UNDECLARED_OUTPUTS_DIR:-}
control=${NATS_CALLOUT_SESSIONS_CONTROL:-}
trace_clock() { printf 'callout-clock %s %s\n' "$EPOCHREALTIME" "$*"; }
trace_clock script-start
hosts=plugins
packed=false
wss=false
stack_args=()
if [ -n "${LEGION_CALLOUT_BIN:-}" ]; then
  stack_args+=(--binaries "${TEST_SRCDIR:?}/$LEGION_CALLOUT_BIN")
fi
for argument in "$@"; do
  case $argument in
    --real-hosts) hosts=real ;;
    --packed) packed=true ;;
    --wss) wss=true ;;
    *) stack_args+=("$argument") ;;
  esac
done
database_url_option=''
for ((argument_index = 0; argument_index < ${#stack_args[@]}; argument_index++)); do
  case ${stack_args[argument_index]} in
    --database-url)
      if ((argument_index + 1 < ${#stack_args[@]})); then
        database_url_option=${stack_args[argument_index + 1]}
      fi
      argument_index=$((argument_index + 1))
      ;;
    --database-url=*) database_url_option=${stack_args[argument_index]#--database-url=} ;;
    --binaries | --broker-bin | --dispatch-bin) argument_index=$((argument_index + 1)) ;;
  esac
done
pg_dsn=${database_url_option:-$pg_dsn}
for variable in $(compgen -e); do
  case $variable in
    AGENT_SECRETS_* | DISPATCH_* | ENVOY_* | NATS_* | OMP* | PI_* | ANTHROPIC_* | CLAUDE_* | CODEX_* | OPENAI_* | DATABASE_URL | LEGION_TEST_PG_DSN) unset "$variable" ;;
  esac
done
root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
drivers=$root/packages/pi-envoy/scripts/role-takeover
channel_server=$root/packages/claude-envoy/bin/envoy-channel.ts

refuse() {
  echo "nats-callout-sessions: $*" >&2
  exit 2
}
omp_install_refusal() {
  local tool=${1%@*} build=${1##*@} directory installed
  directory=${tool//[:\/]/-}
  case $2 in
    */"$directory"/*/bin/omp)
      installed=${2%/bin/omp}
      installed=${installed##*/}
      [ "$installed" = "$build" ] ||
        printf '%s is the mise install of %s at %s; .omp-pin names %s\n' "$2" "$tool" "$installed" "$build"
      ;;
  esac
}
codex_labels=(codex-env codex-file)
declare -A told_by=([omp]=env [claude]=file [codex-env]=env [codex-file]=file)
declare -A dials=([omp]=tcp [claude]=wss [codex-env]=tcp [codex-file]=tcp)
told_nothing=false
trusted=true
withheld=()
manifest_drops=()
case $control in
  "") ;;
  seedless) told_nothing=true ;;
  untrusted-hub) trusted=false ;;
  withhold-ack) withheld=(claude) ;;
  withhold-ack-codex) withheld=("${codex_labels[@]}") ;;
  manifest-drops-nats-auth) manifest_drops=(NATS_AUTH) ;;
  *) refuse "NATS_CALLOUT_SESSIONS_CONTROL is \"$control\"; the controls are seedless, untrusted-hub, withhold-ack, withhold-ack-codex and manifest-drops-nats-auth" ;;
esac
[ "${#withheld[@]}" = 0 ] || [ "$hosts" = plugins ] ||
  refuse "the $control control runs in the default mode alone: a real host answers what it is handed"
[ "$packed" = false ] || [ "$hosts" = plugins ] ||
  refuse "--packed is for the default mode: --real-hosts runs every plugin as packed already"
[ "$hosts" = plugins ] || { [ "$wss" = false ] && [ "$trusted" = true ]; } ||
  refuse "--wss and the untrusted-hub control are for the default mode: a real host dials the hub over TCP"
if [ "$hosts" = real ]; then
  dials[claude]=tcp
elif [ "$wss" = true ]; then
  for label in "${!dials[@]}"; do dials[$label]=wss; done
fi
dialled() {
  dial_url=$NATS_URLS
  dial_env=()
  [ "${dials[$1]}" = wss ] || return 0
  dial_url=$DEV_STACK_NATS_WSS_URL
  [ "$trusted" = false ] || dial_env=(NODE_EXTRA_CA_CERTS="$DEV_STACK_NATS_WSS_CA")
}
told() {
  told_env=()
  told_file=false
  [ "$told_nothing" = false ] || return 0
  case ${told_by[$1]} in
    env) told_env=(NATS_AUTH=broker) ;;
    file) told_file=true ;;
  esac
}
withholds() {
  local label
  for label in "${withheld[@]}"; do
    [ "$label" != "$1" ] || return 0
  done
  return 1
}
# shellcheck source=scripts/e2e/lib/process-tree.sh
source "$root/scripts/e2e/lib/process-tree.sh"
# shellcheck source=scripts/e2e/lib/codex-host.sh
source "$root/scripts/e2e/lib/codex-host.sh"
# shellcheck source=packages/envoy/scripts/lib/rig-banner.sh
source "$root/packages/envoy/scripts/lib/rig-banner.sh"
# shellcheck source=scripts/e2e/lib/host-tools.sh
source "$root/scripts/e2e/lib/host-tools.sh"
[ -n "$pg_dsn" ] || refuse "name a Postgres server it may create databases on: --database-url, LEGION_TEST_PG_DSN or DATABASE_URL"
unset PGHOSTADDR PGSERVICE PGSERVICEFILE
# shellcheck source=scripts/e2e/lib/loopback-dsn.sh
source "$root/scripts/e2e/lib/loopback-dsn.sh"
db_host=''
require_loopback_env db_host pg_dsn "this run creates and drops databases there" --reject-sslpassword ||
  refuse "effective --database-url, LEGION_TEST_PG_DSN or DATABASE_URL: ${db_host#pg_dsn }"
for tool in bun psql curl jq python3; do
  command -v "$tool" >/dev/null || refuse "$tool is not on PATH"
done
[ -f "$root/packages/pi-envoy/node_modules/@nats-io/transport-node/package.json" ] ||
  refuse "$root/packages/pi-envoy/node_modules has no @nats-io/transport-node package: run bun install"
note() { echo "   $*"; }
fail() { refuse "$*"; }
if [ "$hosts" = real ]; then
  for tool in go npm setsid mkfifo tmux; do
    command -v "$tool" >/dev/null || refuse "$tool is not on PATH"
  done
  model_base_url=${LEGION_E2E_MODEL_BASE_URL:-}
  model_key_file=${LEGION_E2E_MODEL_KEY_FILE:-}
  model_id=${LEGION_E2E_MODEL_ID:-}
  claude_model=${LEGION_E2E_CLAUDE_MODEL:-}
  omp_pin=$(<"$root/.omp-pin")
  omp_build=${omp_pin##*@}
  pinned_omp=$(mise where "$omp_pin" 2>/dev/null || true)
  if [ -n "${LEGION_E2E_OMP_PATH:-}" ]; then
    omp_bin=$LEGION_E2E_OMP_PATH
  elif [ -n "$pinned_omp" ] && [ -x "$pinned_omp/bin/omp" ]; then
    omp_bin=$pinned_omp/bin/omp
  else
    omp_bin=$(command -v omp || echo /opt/omp/bin/omp)
  fi
  claude_pin=${LEGION_E2E_CLAUDE_CODE_PIN:-/opt/legion/claude-code}
  # shellcheck source=scripts/e2e/lib/model-endpoint.sh
  . "$root/scripts/e2e/lib/model-endpoint.sh"
  [ -n "$model_base_url" ] || refuse "LEGION_E2E_MODEL_BASE_URL is required with --real-hosts: the endpoint both hosts call"
  if why=$(model_base_url_refusal "$model_base_url") && [ -n "$why" ]; then
    refuse "LEGION_E2E_MODEL_BASE_URL $why"
  fi
  [ -r "$model_key_file" ] || refuse "LEGION_E2E_MODEL_KEY_FILE names '$model_key_file', which cannot be read"
  [[ $model_id =~ ^anthropic/[^[:space:]]+$ ]] || refuse "LEGION_E2E_MODEL_ID is '$model_id'; it must be anthropic/<id>"
  [ -n "$claude_model" ] || refuse "LEGION_E2E_CLAUDE_MODEL is required with --real-hosts: the model id Claude Code runs"
  [[ -n "$omp_bin" && -x "$omp_bin" ]] || refuse "LEGION_E2E_OMP_PATH names '$omp_bin', which is no executable omp"
  omp_release=${omp_build%%-*}
  omp_reported=$("$omp_bin" --version 2>/dev/null | head -n 1) || true
  [ "$omp_reported" = "omp/$omp_release" ] ||
    refuse "$omp_bin prints --version '$omp_reported'; .omp-pin names $omp_pin (omp/$omp_release)"
  omp_real=$(realpath -e -- "$omp_bin")
  omp_refusal=$(omp_install_refusal "$omp_pin" "$omp_real")
  [ -z "$omp_refusal" ] || refuse "$omp_refusal"
  { [ -r "$claude_pin/package.json" ] && [ -r "$claude_pin/package-lock.json" ]; } ||
    refuse "LEGION_E2E_CLAUDE_CODE_PIN names $claude_pin, which holds no package.json and package-lock.json pinning @anthropic-ai/claude-code"
  claude_version=$(jq -er '.dependencies["@anthropic-ai/claude-code"]' "$claude_pin/package.json") ||
    refuse "$claude_pin/package.json pins no @anthropic-ai/claude-code"
  codex_base_url=${LEGION_E2E_CODEX_BASE_URL:-}
  codex_key_file=${LEGION_E2E_CODEX_KEY_FILE:-}
  codex_model=${LEGION_E2E_CODEX_MODEL:-}
  codex_bin=${LEGION_E2E_CODEX_PATH:-}
  codex_version=${LEGION_E2E_CODEX_VERSION:-}
  [ -n "$codex_base_url" ] || refuse "LEGION_E2E_CODEX_BASE_URL is required with --real-hosts: the OpenAI Responses-compatible endpoint Codex calls, its /v1 included"
  if why=$(model_base_url_refusal "$codex_base_url") && [ -n "$why" ]; then
    refuse "LEGION_E2E_CODEX_BASE_URL $why"
  fi
  [ -n "$codex_key_file" ] || refuse "LEGION_E2E_CODEX_KEY_FILE is required with --real-hosts: the file holding the key of LEGION_E2E_CODEX_BASE_URL"
  [ -r "$codex_key_file" ] || refuse "LEGION_E2E_CODEX_KEY_FILE names '$codex_key_file', which cannot be read"
  [ -n "$codex_model" ] || refuse "LEGION_E2E_CODEX_MODEL is required with --real-hosts: the model id Codex runs"
  [ -n "$codex_version" ] || refuse "LEGION_E2E_CODEX_VERSION is required with --real-hosts: the Codex CLI release the deployment pins"
  [ -n "$codex_bin" ] || refuse "LEGION_E2E_CODEX_PATH is required with --real-hosts: the codex binary of release $codex_version"
  [ -x "$codex_bin" ] || refuse "LEGION_E2E_CODEX_PATH names '$codex_bin', which is no executable codex"
  codex_reported=$("$codex_bin" --version 2>/dev/null | head -n 1) || true
  [ "$codex_reported" = "codex-cli $codex_version" ] ||
    refuse "$codex_bin prints --version '$codex_reported'; LEGION_E2E_CODEX_VERSION names codex-cli $codex_version"
  natives=$HOME/.omp/natives
fi

[ -n "$evidence" ] || evidence=$(mktemp -d "${TMPDIR:-/tmp}/nats-callout-sessions-evidence.XXXXXX")
mkdir -p "$evidence/answers"
scratch=$(mktemp -d "${TMPDIR:-/tmp}/nats-callout-sessions.XXXXXX")
work=$scratch
private_logs=$work/private-logs
if [ -n "$outputs" ]; then
  mkdir -p "$outputs/client-logs"
  ln -s "$outputs/client-logs" "$work/logs"
  for label in omp claude "${codex_labels[@]}"; do
    ln -s "logs/$label.out" "$work/$label.out"
  done
else
  mkdir -p "$work/logs"
fi
echo "nats-callout-sessions: evidence in $evidence${outputs:+, logs in $outputs} (hosts: $hosts${control:+, control: $control})"

stack_pid=""
scenario_pids=()
scenario_fds=()
transcripts=()
codex_tmux_sockets=()
cleanup_running=false
teardown() {
  local pid fd
  [ "$cleanup_running" = false ] || return 0
  cleanup_running=true
  trap - EXIT
  trap '' INT TERM
  set +e
  ! declare -F signal_clients >/dev/null || signal_clients CONT
  codex_stop
  for fd in "${scenario_fds[@]}"; do
    exec {fd}>&-
  done
  for pid in "${scenario_pids[@]}"; do
    for _ in $(seq 1 50); do
      kill -0 "$pid" 2>/dev/null || break
      sleep 0.1
    done
    kill -- "-$pid" 2>/dev/null || kill "$pid" 2>/dev/null
    wait "$pid" 2>/dev/null
  done
  if [ -n "$stack_pid" ] && kill -0 "$stack_pid" 2>/dev/null; then
    kill -TERM "$stack_pid"
    wait "$stack_pid" 2>/dev/null
  fi
  if [ -z "$outputs" ]; then
    cp -R "$work/logs" "$evidence/client-logs" 2>/dev/null
    for out in "$work"/*.out; do
      [ -f "$out" ] && cp "$out" "$evidence/client-logs/"
    done
  else
    mkdir -p "$evidence/client-logs"
  fi
  for log in "$private_logs"/*.log; do
    [ -f "$log" ] && cp "$log" "$evidence/client-logs/"
  done
  if [ -n "${claude_home:-}" ] && declare -F claude_transcript >/dev/null; then
    file=$(claude_transcript) && transcripts+=("$file")
  fi
  if [ -d "$work/real" ]; then
    mkdir -p "$evidence/sessions"
    for log in "$work"/real/*/rpc.log "$work"/real/*/stderr.log; do
      [ -f "$log" ] && cp "$log" "$evidence/sessions/$(basename "$(dirname "$log")")-$(basename "$log")"
    done
    for transcript in "${transcripts[@]}"; do
      [ -f "$transcript" ] && cp "$transcript" "$evidence/sessions/"
    done
  fi
  codex_clean
  [ -n "$outputs" ] || [ -z "${DEV_STACK_DIR:-}" ] || cp -R "$DEV_STACK_DIR/logs" "$evidence/stack-logs" 2>/dev/null
  case $scratch in
    "${TMPDIR:-/tmp}"/nats-callout-sessions.*) rm -rf -- "$scratch" ;;
  esac
  case ${claude_tmp:-} in
    /tmp/ncs-claude.*) rm -rf -- "$claude_tmp" ;;
  esac
  case ${stack_tmp:-} in
    /tmp/ncs-stack.*) rm -rf -- "$stack_tmp" ;;
  esac
  echo "nats-callout-sessions: evidence kept in $evidence"
}
cleanup() {
  teardown
  exit "$1"
}
trap 'cleanup "$?"' EXIT
trap 'cleanup 130' INT
trap 'cleanup 143' TERM

host_names=(bun python3)
[ "$hosts" = plugins ] || host_names+=(tmux)
host_bin=$(host_tools "$work/host-bin" "${host_names[@]}") ||
  refuse "a program the sessions start has no path of its own; host_tool said why above"
PATH=$host_bin:$PATH

pack_pi_envoy() {
  local tarball
  tarball=$(bash "$root/scripts/e2e/lib/pack-plugin.sh" pi-envoy "$work/pack" 2>"$work/logs/pack-pi-envoy.log") ||
    refuse "pi-envoy did not pack; see $work/logs/pack-pi-envoy.log"
  mkdir -p "$work/pi-envoy"
  tar xzf "$tarball" -C "$work/pi-envoy" --strip-components=1
  pi_plugin=$work/pi-envoy/dist/envoy.js
  [ -r "$pi_plugin" ] || refuse "the packed pi-envoy holds no dist/envoy.js"
}
build_claude_envoy() {
  claude_plugin=$work/claude-envoy
  (cd "$root" && bun packages/claude-envoy/scripts/build.ts --out "$claude_plugin") >"$work/logs/build-claude-envoy.log" 2>&1 ||
    refuse "claude-envoy did not build; see $work/logs/build-claude-envoy.log"
  [ -r "$claude_plugin/dist/envoy-channel.js" ] || refuse "$claude_plugin has no dist/envoy-channel.js"
}

omp_plugin_env=()
if [ "$packed" = true ]; then
  pack_pi_envoy
  mkdir -p "$work/pi-envoy/node_modules"
  ln -s "$root/packages/pi-envoy/node_modules/@oh-my-pi" "$work/pi-envoy/node_modules/@oh-my-pi"
  omp_plugin_env=(ROLE_TAKEOVER_PLUGIN="$pi_plugin")
  build_claude_envoy
  channel_server=$claude_plugin/dist/envoy-channel.js
  token_seconds=60
  export BROKER_ACCESS_TOKEN_SECONDS=$token_seconds
  note "pi-envoy packed, claude-envoy built; each session token lives $token_seconds s"
fi

if [ "$hosts" = real ]; then
  mkdir -p "$work/bin" "$work/real" "$work/bun-cache" "$private_logs"
  (umask 077 && tr -d '[:space:]' <"$model_key_file" >"$work/model-key")
  [ -s "$work/model-key" ] || refuse "LEGION_E2E_MODEL_KEY_FILE ($model_key_file) holds no key"
  model_key_preflight "$model_base_url" "$work/model-key" "$work/model-header" \
    "LEGION_E2E_MODEL_KEY_FILE ($model_key_file)"
  (umask 077 && tr -d '[:space:]' <"$codex_key_file" >"$work/codex-model-key")
  [ -s "$work/codex-model-key" ] || refuse "LEGION_E2E_CODEX_KEY_FILE ($codex_key_file) holds no key"
  responses_key_preflight "$codex_base_url" "$work/codex-model-key" "$work/codex-model-header" \
    "LEGION_E2E_CODEX_KEY_FILE ($codex_key_file)" "$codex_model"
  (cd "$root/packages/daemon" && go build -o "$work/bin/legion" ./cmd/legion) >"$private_logs/build-legion.log" 2>&1 ||
    refuse "legion did not build; see $evidence/client-logs/build-legion.log"
  pack_pi_envoy
  build_claude_envoy
  mkdir -p "$work/claude-code" "$work/npm-cache"
  cp "$claude_pin/package.json" "$claude_pin/package-lock.json" "$work/claude-code/" ||
    refuse "could not copy the Claude Code pin out of $claude_pin"
  (cd "$work/claude-code" && npm ci --ignore-scripts --omit=dev --no-audit --no-fund --cache "$work/npm-cache") \
    >"$private_logs/npm-claude-code.log" 2>&1 ||
    refuse "installing the Claude Code $claude_version that $claude_pin pins failed; see $evidence/client-logs/npm-claude-code.log"
  claude_bin=$work/claude-code/node_modules/@anthropic-ai/claude-code-linux-x64/claude
  [ -x "$claude_bin" ] || refuse "the install left no executable at $claude_bin"
  claude_reported=$("$claude_bin" --version) || refuse "the installed Claude Code does not run"
  [ "${claude_reported%% *}" = "$claude_version" ] ||
    refuse "the installed Claude Code prints --version '$claude_reported'; $claude_pin pins $claude_version"
  note "Claude Code $claude_reported from $claude_pin; $omp_reported ($omp_real) as .omp-pin names; $codex_reported ($codex_bin); pi-envoy packed, claude-envoy built, legion built"
fi

trace_clock codex-pack-start
codex_pack

trace_clock codex-pack-end
wait_for() {
  local deadline=$((SECONDS + $1))
  shift
  until "$@"; do
    ((SECONDS < deadline)) || return 1
    sleep 0.2
  done
}

trace_clock stack-launch-start
stack_log=$evidence/dev-stack.log
echo "nats-callout-sessions: starting dev-stack.sh --callout (log $stack_log)"
stack_tmp=$(mktemp -d /tmp/ncs-stack.XXXXXX)
stack_logs=${outputs:+$outputs/stack-logs}
LEGION_TEST_PG_DSN=$pg_dsn TMPDIR=$stack_tmp DEV_STACK_LOG_DIR=$stack_logs \
  bash "$root/packages/envoy/scripts/dev-stack.sh" --callout "${stack_args[@]}" >"$stack_log" 2>&1 &
stack_pid=$!
stack_ready() {
  rig_banner_complete "$stack_log" "${DEV_STACK_BANNER[@]}" && return 0
  kill -0 "$stack_pid" 2>/dev/null || {
    tail -n 30 "$stack_log" >&2
    refuse "dev-stack.sh stopped before it was ready"
  }
  return 1
}
wait_for 1200 stack_ready || refuse "dev-stack.sh was not ready within 20 minutes; see $stack_log"
trace_clock stack-banner-observed
grep "^callout-stack-clock " "$stack_log"
rig_banner_read "$stack_log" "${DEV_STACK_BANNER[@]}" || refuse "the banner of $stack_log was not read"
for required in AGENT_SECRETS_URL ENVOY_URL ENVOY_TOKEN NATS_URLS DEV_STACK_DIR DEV_STACK_PID \
  DEV_STACK_EXCHANGE_TOKEN_FILE DEV_STACK_POD_TOKEN_FILE DEV_STACK_REGISTRAR_TOKEN_FILE \
  DEV_STACK_NATS_MONITOR_URL DEV_STACK_NATS_WSS_URL DEV_STACK_NATS_WSS_CA; do
  [ -n "${!required:-}" ] || refuse "dev-stack.sh exported no $required"
done
stack_logs=${stack_logs:-$DEV_STACK_DIR/logs}
command -v natsprobe >/dev/null || refuse "natsprobe is not among the stack's binaries"

run=$(od -An -N4 -tx1 /dev/urandom | tr -d ' \n')
declare -A codex_session=()
if [ "$hosts" = plugins ]; then
  omp_session=ses_ncs_omp_$run
  claude_session=ses_ncs_claude_$run
  for label in "${codex_labels[@]}"; do
    codex_session[$label]=$(cat /proc/sys/kernel/random/uuid)
  done
else
  omp_session=""
  claude_session=$(cat /proc/sys/kernel/random/uuid)
fi
register_session() {
  local session=$1 code sent
  sent=$(mktemp -d "$work/register.XXXXXX")
  (umask 077 && printf 'Authorization: Bearer %s\n' "$(<"$DEV_STACK_REGISTRAR_TOKEN_FILE")" >"$sent/header")
  (umask 077 && jq -cn --rawfile p "$DEV_STACK_POD_TOKEN_FILE" --arg s "$session" \
    '{pod_token: ($p | sub("\n+$"; "")), session: $s}' >"$sent/body")
  code=$(curl -sS --max-time 20 -o "$evidence/answers/register-$session.json" -w '%{http_code}' \
    -X POST "$AGENT_SECRETS_URL/v1/oauth/exchange/pod-sessions" \
    -H "@$sent/header" -H 'Content-Type: application/json' --data-binary "@$sent/body") || code=unreachable
  rm -rf -- "$sent"
  [ "$code" = 200 ] || [ "$code" = 201 ] || [ "$code" = 204 ] ||
    refuse "registering the pod for $session answered $code: $(head -c 300 "$evidence/answers/register-$session.json")"
}
live_registration() {
  printf 'Authorization: Bearer %s' "$ENVOY_TOKEN" |
    curl -fs --max-time 5 -o /dev/null -H @- "$ENVOY_URL/v1/registry/$1"
}
trace_clock pod-registrations-start
[ -z "$omp_session" ] || register_session "$omp_session"
register_session "$claude_session"
for label in "${!codex_session[@]}"; do
  register_session "${codex_session[$label]}"
done
trace_clock pod-registrations-end
session_of() {
  case $1 in
    omp) printf '%s' "$omp_session" ;;
    claude) printf '%s' "$claude_session" ;;
    *) printf '%s' "${codex_session[$1]}" ;;
  esac
}

broker_env=(
  AGENT_SECRETS_URL="$AGENT_SECRETS_URL"
  AGENT_SECRETS_MACHINE_IDENTITY=kubernetes
  AGENT_SECRETS_MACHINE_TOKEN_FILE="$DEV_STACK_EXCHANGE_TOKEN_FILE"
)
over_wss=()
for label in omp claude "${codex_labels[@]}"; do
  [ "${dials[$label]}" = tcp ] || over_wss+=("$label")
done
[ "${#over_wss[@]}" = 0 ] || note "over $DEV_STACK_NATS_WSS_URL: ${over_wss[*]}"
heartbeat_ms=5000
client_reply_timeout=60
# shellcheck source=packages/pi-envoy/scripts/role-takeover/clients.sh
source "$root/packages/pi-envoy/scripts/role-takeover/clients.sh"

told omp
omp_auth=("${told_env[@]}")

close_held_fifos() {
  local fd
  for fd in "${scenario_fds[@]}"; do
    exec {fd}>&-
  done
}

isolated() {
  local variable
  for variable in $(compgen -e); do unset "$variable"; done
  while [ "$1" != -- ]; do
    export "${1?}"
    shift
  done
  shift
  exec "$@"
}

if [ "$hosts" = plugins ]; then
omp_home=$work/omp-home
mkdir -p "$omp_home/cwd"
dialled omp
jq -n --arg url "$ENVOY_URL" --arg token "$ENVOY_TOKEN" --arg nats "$dial_url" \
  '{envoy: {url: $url, token: $token, natsUrls: [$nats]}, dispatch: {enabled: false}}' \
  >"$omp_home/envoy.json"
client_fifo omp
(close_held_fifos && cd -- "$root/packages/pi-envoy" &&
  exec env -i PATH="$PATH" HOME="$omp_home" TMPDIR="$scratch" ENVOY_CONFIG_FILE="$omp_home/envoy.json" \
    ENVOY_HEARTBEAT_MS="$heartbeat_ms" ROLE_TAKEOVER_CWD="$omp_home/cwd" \
    ROLE_TAKEOVER_CLIENT_LOG="$work/logs/omp-notices.log" "${omp_plugin_env[@]}" "${broker_env[@]}" "${dial_env[@]}" "${omp_auth[@]}" \
    bun --preload "$root/packages/pi-shared/test/host-stub.ts" "$drivers/omp-client.ts") \
  <"$work/omp.stdin" >"${client_out[omp]}" 2>"$work/logs/omp.err" &
scenario_pids+=($!)
trace_clock omp-client-wait-start
wait_for 90 client_ready omp || refuse "the Oh My Pi client did not start: $(tail -n 10 "$work/logs/omp.err")"
trace_clock omp-client-ready
send omp "$(jq -cn --arg s "$omp_session" '{op: "start", session: $s}')"

claude_config=$work/claude-config
claude_state=$work/claude-state
mkdir -p "$claude_config" "$claude_state"
told claude
dialled claude
jq -n --arg url "$ENVOY_URL" --arg token "$ENVOY_TOKEN" --arg nats "$dial_url" --argjson named "$told_file" \
  '{envoy: ({enabled: true, url: $url, token: $token, natsUrls: [$nats]} + (if $named then {natsAuth: "broker"} else {} end)),
    dispatch: {enabled: false}}' >"$claude_config/envoy.json"
printf '%s\n' "${broker_env[@]}" "${dial_env[@]}" >"$work/claude.env"
claude_tmp=$(mktemp -d /tmp/ncs-claude.XXXXXX)
client_fifo claude
claude_flags=()
! withholds claude || claude_flags=(--withhold-inbox-answers true)
claude_startup=client_ready
if [ "$told_nothing" = true ] || [ "$trusted" = false ]; then
  claude_flags+=(--startup-stage transport-initialized)
  claude_transport_initialized() {
    grep -q '"transportInitialized":true' "${client_out[$1]}" 2>/dev/null
  }
  claude_startup=claude_transport_initialized
fi
(close_held_fifos && cd -- "$root/packages/claude-envoy" &&
  exec env -i PATH="$PATH" HOME="$work/bun-home" TMPDIR="$scratch" \
    bun "$drivers/claude-client.ts" --server "$channel_server" --session "$claude_session" \
    --state-dir "$claude_state" --config-dir "$claude_config" --heartbeat-ms "$heartbeat_ms" \
    --stderr "$work/logs/claude-channel.err" --env-file "$work/claude.env" --inbox "$claude_tmp/inbox" \
    "${claude_flags[@]}") \
  <"$work/claude.stdin" >"${client_out[claude]}" 2>"$work/logs/claude.err" &
scenario_pids+=($!)
trace_clock claude-client-wait-start
wait_for 120 "$claude_startup" claude ||
  refuse "the Claude Code client did not start: $(tail -n 10 "$work/logs/claude.err") $(tail -n 10 "$work/logs/claude-channel.err" 2>/dev/null)"
else
  omp_home=$work/real/omp
  mkdir -p "$omp_home/home/.config/legion" "$omp_home/home/.omp" "$omp_home/cwd" "$omp_home/sessions" "$omp_home/tmp"
  dialled omp
  jq -n --arg url "$ENVOY_URL" --arg token "$ENVOY_TOKEN" --arg nats "$dial_url" \
    '{envoy: {url: $url, token: $token, natsUrls: [$nats]}, dispatch: {enabled: false}}' \
    >"$omp_home/home/.config/legion/envoy.json"
  [ ! -d "$natives" ] || ln -sfT "$natives" "$omp_home/home/.omp/natives"
  mkfifo "$omp_home/stdin"
  exec {omp_fd}<>"$omp_home/stdin"
  scenario_fds+=("$omp_fd")
  (close_held_fifos && isolated PATH="$PATH" HOME="$omp_home/home" TMPDIR="$omp_home/tmp" OMP_SESSION_STORAGE=file \
    ANTHROPIC_BASE_URL="$model_base_url" ANTHROPIC_API_KEY="$(<"$work/model-key")" \
    ENVOY_HEARTBEAT_MS="$heartbeat_ms" "${broker_env[@]}" "${omp_auth[@]}" -- \
    setsid "$omp_bin" --mode rpc --no-ui --model "$model_id" --thinking off --cwd "$omp_home/cwd" \
    --session-dir "$omp_home/sessions" --no-extensions --no-skills --no-rules --tools= --no-lsp \
    --no-title -e "$pi_plugin") <"$omp_home/stdin" >"$omp_home/rpc.log" 2>"$omp_home/stderr.log" &
  scenario_pids+=($!)
  printf '%s\n' '{"type":"get_state","id":"ncs-state"}' >&"$omp_fd"
  rpc_state() {
    [ -f "$omp_home/rpc.log" ] &&
      jq -ecnR 'first(inputs | fromjson? | objects | select(.type == "response" and .id == "ncs-state"))' "$omp_home/rpc.log"
  }
  wait_for 120 rpc_state >/dev/null || refuse "Oh My Pi did not answer get_state: $(tail -n 10 "$omp_home/stderr.log")"
  state=$(rpc_state)
  omp_session=$(jq -r '.data.sessionId' <<<"$state")
  omp_transcript=$(jq -r '.data.sessionFile' <<<"$state")
  transcripts+=("$omp_transcript")
  [ -n "$omp_session" ] && [ "$omp_session" != null ] || refuse "Oh My Pi named no session id: $state"
  register_session "$omp_session"
  note "Oh My Pi session $omp_session"

  claude_home=$work/real/claude
  mkdir -p "$claude_home/home" "$claude_home/config" "$claude_home/cwd"
  claude_tmp=$(mktemp -d /tmp/ncs-claude.XXXXXX)
  told claude
  dialled claude
  jq -n --arg url "$ENVOY_URL" --arg token "$ENVOY_TOKEN" --arg nats "$dial_url" --argjson named "$told_file" \
    '{envoy: ({enabled: true, url: $url, token: $token, natsUrls: [$nats]} + (if $named then {natsAuth: "broker"} else {} end)),
      dispatch: {enabled: false}}' >"$claude_home/config/envoy.json"
  jq -n --arg bun "$host_bin/bun" --arg entry "$claude_plugin/dist/envoy-channel.js" \
    --arg data "$claude_home/config/envoy-plugin-data" \
    '{mcpServers: {legion: {command: $bun, args: [$entry], env: {CLAUDE_PLUGIN_DATA: $data}}}}' \
    >"$claude_home/config/mcp.json"
  plugin_dirs=(--plugin-dir "$claude_plugin")
  if [ -d "$claude_plugin/legion/roles/implementer" ]; then
    for plugin in legion superpowers compound-engineering; do
      plugin_dirs+=(--plugin-dir "$claude_plugin/legion/roles/implementer/$plugin")
    done
  fi
  mkfifo "$claude_home/stdin"
  exec {claude_fd}<>"$claude_home/stdin"
  scenario_fds+=("$claude_fd")
  (close_held_fifos && cd "$claude_home/cwd" && isolated PATH="$PATH" HOME="$claude_home/home" TMPDIR="$claude_tmp" \
    CLAUDE_CONFIG_DIR="$claude_home/config" \
    CLAUDE_CODE_DISABLE_BACKGROUND_TASKS=1 CLAUDE_CODE_DISABLE_CRON=1 \
    LEGION_ROLE=implementer LEGION_ISSUE=NCS-1 ENVOY_HEARTBEAT_MS="$heartbeat_ms" \
    ANTHROPIC_BASE_URL="$model_base_url" ANTHROPIC_API_KEY="$(<"$work/model-key")" "${broker_env[@]}" -- \
    setsid "$work/bin/legion" claude-bridge -- "$claude_bin" -p --input-format stream-json \
    --output-format stream-json --verbose --replay-user-messages --permission-mode bypassPermissions \
    --strict-mcp-config --mcp-config "$claude_home/config/mcp.json" "${plugin_dirs[@]}" \
    --session-id "$claude_session" --model "$claude_model") \
    <"$claude_home/stdin" >"$claude_home/rpc.log" 2>"$claude_home/stderr.log" &
  scenario_pids+=($!)
  jq -cn '{type: "prompt", id: "ncs-first", message: "Reply with the one word: ready."}' >&"$claude_fd"
  wait_for 240 live_registration "$claude_session" ||
    note "Claude Code's channel server has not registered $claude_session: $(tail -n 3 "$claude_home/stderr.log")"
  note "Claude Code session $claude_session"
fi

trace_clock codex-clients-start
codex_start

trace_clock codex-clients-started
ran=0
passed=0
pass() {
  ran=$((ran + 1))
  passed=$((passed + 1))
  echo "PASS $1"
}
failed() {
  ran=$((ran + 1))
  echo "FAIL $1: $2"
}

hub_connections() {
  local listed
  listed=$(curl -sf --max-time 10 "$DEV_STACK_NATS_MONITOR_URL/connz?auth=true&limit=1024") || return 1
  jq -ce --arg u "session/$1" '
    if (.connections | type) == "array" then [.connections[] | select(.authorized_user == $u)]
    else error("no list of connections") end' <<<"$listed" 2>/dev/null
}
admitted_as() {
  local listed
  listed=$(hub_connections "$1") && [ "$listed" != '[]' ]
}
session_ready() {
  admitted_as "$1" && live_registration "$1"
}
declare -A wss_looks=() wss_missed=()
dials_wss() {
  local listed
  listed=$(hub_connections "$1") &&
    jq -e 'length > 0 and all(.type == "websocket" and .tls_version != null)' <<<"$listed" >/dev/null
}
look_at_dial() {
  [ "${dials[$1]}" = wss ] || return 0
  wss_looks[$1]=$((${wss_looks[$1]:-0} + 1))
  wait_for 10 dials_wss "$2" || wss_missed[$1]+=" $3"
}

# shellcheck disable=SC2016 # jq's variables, not the shell's
readonly omp_entry_text='def text: if type == "string" then . else (map(.text? // empty) | join("\n")) end;
  select((.type == "custom_message" and .customType == "envoy-message")
    or (.type == "message" and .message.role == "user")) | (.content // .message.content | text)'
# shellcheck disable=SC2016 # jq's variables, not the shell's
readonly claude_entries='def text: if type == "string" then . else (map(select(.type? == "text") | .text) | join("\n")) end;
  inputs | fromjson? | objects | select(.type == "user" and (.isMeta | not) and .message.role == "user") | (.message.content | text)'
claude_transcript() {
  local file
  for file in "$claude_home/config/projects"/*/"$claude_session.jsonl"; do
    [ -f "$file" ] && { printf '%s\n' "$file"; return 0; }
  done
  return 1
}
omp_requests=0
omp_entries_error=$scratch/omp-entries-error
omp_answer() {
  jq -ecnR --arg id "$1" 'first(inputs | fromjson? | objects | select(.type == "response" and .id == $id))' \
    "$omp_home/rpc.log"
}
omp_entries() {
  local answer
  printf '{"type":"get_entries","id":"%s"}\n' "$1" >&"$omp_fd"
  wait_for 10 omp_answer "$1" >/dev/null || return 1
  answer=$(omp_answer "$1") || return 1
  if ! jq -e '.success == true' <<<"$answer" >/dev/null; then
    jq -r '.error // "an answer with success not true"' <<<"$answer" >"$omp_entries_error"
    return 1
  fi
  rm -f -- "$omp_entries_error"
  jq -r ".data.entries[]? | $omp_entry_text" <<<"$answer"
}
readonly client_messages='(.deliveries // []) + (.turns // [])'
received() {
  local file texts
  if [ "$hosts" = plugins ]; then
    send "$1" '{"op":"deliveries"}'
    jq -e --arg m "$2" "$client_messages | any(contains(\$m))" <<<"$reply" >/dev/null
  elif [ "$1" = omp ]; then
    omp_requests=$((omp_requests + 1))
    texts=$(omp_entries "ncs-entries-$omp_requests") && grep -qF -- "$2" <<<"$texts"
  elif [ "$1" = claude ]; then
    file=$(claude_transcript) && jq -rnR "$claude_entries" "$file" 2>/dev/null | grep -qF -- "$2"
  else
    codex_received "$1" "$2"
  fi
}
not_received() {
  if [ "$1" = omp ] && [ "$hosts" = real ] && [ -s "$omp_entries_error" ]; then
    printf "Oh My Pi's get_entries answered an error, so the host's record could not be read: %s" \
      "$(<"$omp_entries_error")"
  else
    printf "the host shows no message naming '%s'" "$2"
  fi
}

consumer() {
  curl -sf --max-time 10 "$DEV_STACK_NATS_MONITOR_URL/jsz?accounts=true&streams=true&consumers=true" |
    jq -c --arg c "s-$1" 'first(.account_details[]?.stream_detail[]?.consumer_detail[]? | select(.name == $c)) // empty'
}
delivered_through() {
  local state
  state=$(consumer "$1") || true
  jq -r '.delivered.stream_seq // 0' <<<"${state:-{\}}"
}
acked_past() {
  local state
  state=$(consumer "$1") && [ -n "$state" ] || return 1
  jq -er --argjson floor "$2" \
    'select(.delivered.stream_seq > $floor and .ack_floor.stream_seq >= .delivered.stream_seq and .num_ack_pending == 0) | .delivered.stream_seq' \
    <<<"$state"
}

send_to() {
  curl -sS --max-time 20 -o "$evidence/answers/$3.json" -w '%{http_code}' \
    -X POST "$ENVOY_URL/v1/messages/send" -H 'Content-Type: application/json' \
    -H @<(printf 'Authorization: Bearer %s' "$ENVOY_TOKEN") \
    -d "$(jq -cn --arg t "$1" --arg m "$2" \
      '{source: "agent", source_session: "nats-callout-sessions", target_session: $t, message: $m}')" ||
    printf unreachable
}

message_each() {
  local step=$1 label session marker code floor sequence acked
  local -A unready=()
  [ "$hosts" = real ] || send omp '{"op":"heartbeat"}'
  if [[ $step = receives || $step = receives-after-switch ]]; then
    trace_clock "registration-wait-start $step"
    for label in omp claude "${codex_labels[@]}"; do
      wait_for 60 session_ready "$(session_of "$label")" || unready[$label]=1
    done
    trace_clock "registration-wait-end $step"
  fi
  for label in omp claude "${codex_labels[@]}"; do
    session=$(session_of "$label")
    if [ -n "${unready[$label]:-}" ]; then
      if admitted_as "$session"; then
        failed "$step ($label)" "session/$session admitted, but not registered with the listener within 60 s"
      else
        failed "$step ($label)" "not admitted: the hub lists no connection admitted as session/$session$(codex_manifest_gap "$label")"
      fi
      look_at_dial "$label" "$session" "$step"
      continue
    fi
    marker="nats-callout-sessions $step $label $run"
    floor=$(delivered_through "$session")
    trace_clock "send-start $step $label"
    code=$(send_to "$session" "$marker" "$step-$label-send")
    trace_clock "send-returned $step $label $code"
    acked=false
    if [[ $code == 2* ]] && wait_for 45 acked_past "$session" "$floor" >/dev/null; then
      acked=true
    fi
    look_at_dial "$label" "$session" "$step"
    consumer "$session" >"$evidence/answers/$step-$label-consumer.json" || true
    if [ "$acked" = true ]; then
      sequence=$(acked_past "$session" "$floor")
      if ! admitted_as "$session"; then
        failed "$step ($label)" "s-$session acked stream sequence $sequence, but the hub lists no connection admitted as session/$session"
      elif ! wait_for 15 received "$label" "$marker"; then
        failed "$step ($label)" "s-$session acked stream sequence $sequence, but $(not_received "$label" "$marker")"
      else
        pass "$step ($label): s-$session acked stream sequence $sequence, admitted as session/$session"
      fi
    elif received "$label" "$marker"; then
      failed "$step ($label)" "not acked: the host shows the message, but s-$session acked nothing past stream sequence $floor within 45 s"
    elif admitted_as "$session"; then
      failed "$step ($label)" "admitted as session/$session, but the message (send answered $code) did not arrive"
    else
      failed "$step ($label)" "not admitted: the hub lists no connection admitted as session/$session (send answered $code)$(codex_manifest_gap "$label")"
    fi
  done
}

restart() {
  local what=$1 signal=$2 before reconnects
  before=$(grep -c "^dev-stack: $what restarted " "$stack_log" || true)
  reconnects=$(grep -c 'nats reconnected' "$stack_logs/listener.log" 2>/dev/null || true)
  # shellcheck disable=SC2153 # DEV_STACK_PID is the banner's, read above by name
  trace_clock "restart-signal $what $before"
  kill "-$signal" "$DEV_STACK_PID"
  restarted() { [ "$(grep -c "^dev-stack: $what restarted " "$stack_log" || true)" -gt "$before" ]; }
  wait_for 60 restarted || refuse "dev-stack.sh did not restart $what on SIG$signal; see $stack_log"
  echo "   $(grep "^dev-stack: $what restarted " "$stack_log" | tail -n 1)"
  if [ "$what" = natsd ]; then
    reconnected() { [ "$(grep -c 'nats reconnected' "$stack_logs/listener.log" 2>/dev/null || true)" -gt "${reconnects:-0}" ]; }
    wait_for 60 reconnected || refuse "the listener did not reconnect to the restarted natsd within 60 s; see $stack_logs/listener.log"
    trace_clock "listener-reconnect-observed $before"
  fi
}

signal_clients() {
  local signal=$1 pid children unread=0
  local -a pids=("${scenario_pids[@]}")
  while [ "${#pids[@]}" -gt 0 ]; do
    pid=${pids[0]}
    pids=("${pids[@]:1}")
    kill "-$signal" "$pid" 2>/dev/null || continue
    children=$(proc_children "$pid") || unread=1
    [ -z "$children" ] || mapfile -t -O "${#pids[@]}" pids <<<"$children"
  done
  return "$unread"
}
times_received() {
  send "$1" '{"op":"deliveries"}'
  times=$(jq --arg m "$2" "$client_messages | map(select(contains(\$m))) | length" <<<"$reply")
}
message_each_while_away() {
  local step=sent-while-away label session marker code times listed
  local -A away=() floors=() codes=()
  for label in omp claude "${codex_labels[@]}"; do
    floors[$label]=$(delivered_through "$(session_of "$label")")
  done
  signal_clients STOP || refuse "the children of a client's process could not be read, so a plugin may still run"
  restart natsd USR1
  for label in omp claude "${codex_labels[@]}"; do
    session=$(session_of "$label")
    codes[$label]=$(send_to "$session" "nats-callout-sessions $step $label $run" "$step-$label-send")
    away[$label]=$(hub_connections "$session") || away[$label]=unread
  done
  trace_clock clients-resume-start
  signal_clients CONT || refuse "the children of a client's process could not be read, so a plugin may still stand"
  trace_clock clients-resume-end
  for label in omp claude "${codex_labels[@]}"; do
    session=$(session_of "$label")
    marker="nats-callout-sessions $step $label $run"
    code=${codes[$label]}
    if [ "${away[$label]}" = unread ]; then
      failed "$step ($label)" "the hub's list of connections could not be read when the message was sent (send answered $code)"
    elif [ "${away[$label]}" != '[]' ]; then
      failed "$step ($label)" "the hub listed a connection admitted as session/$session when the message was sent (send answered $code)"
    elif [[ $code != 2* ]]; then
      failed "$step ($label)" "the send answered $code while the session was away"
    elif ! wait_for 60 acked_past "$session" "${floors[$label]}" >/dev/null; then
      failed "$step ($label)" "s-$session acked nothing past stream sequence ${floors[$label]} within 60 s of the session's return"
    else
      trace_clock "ack-observed $step $label"
      if listed=$(hub_connections "$session"); then
        printf 'callout-connection %s %s %s\n' "$step" "$label" "$(jq -c 'map({cid,start})' <<<"$listed")"
      fi
      look_at_dial "$label" "$session" "$step"
      times_received "$label" "$marker"
      if [ "$times" = 1 ]; then
        pass "$step ($label): sent with no connection admitted as session/$session, received once after the reconnect"
      else
        failed "$step ($label)" "the host shows the message $times times"
      fi
    fi
  done
}
cids() { jq -r '[.[].cid] | sort | join(",")' <<<"$1"; }
token_ends_at() {
  jq -r --argjson life "$token_seconds" \
    '[.[].start | sub("\\.[0-9]+"; "") | fromdate] | if length == 0 then empty else min + $life | floor end' <<<"$1"
}
outlived() {
  [ "$(date +%s)" -gt "$(($2 + 2))" ] && admitted_as "$1"
}
renewed_since() {
  local now
  now=$(hub_connections "$1") &&
    jq -en --argjson now "$now" --argjson before "$2" '[$now[].cid] - [$before[].cid] | length > 0' >/dev/null
}

trace_clock initial-readiness-start
message_each receives

if [ "$packed" = true ]; then
  declare -A connected=() token_ends=()
  for label in omp claude "${codex_labels[@]}"; do
    connected[$label]=$(hub_connections "$(session_of "$label")") || connected[$label]=unread
    [ "${connected[$label]}" = unread ] || token_ends[$label]=$(token_ends_at "${connected[$label]}")
  done
  for label in omp claude "${codex_labels[@]}"; do
    session=$(session_of "$label")
    if [ "${connected[$label]}" = unread ]; then
      failed "token-renewed ($label)" "the hub's list of connections could not be read before the renewal"
    elif [ -z "${token_ends[$label]}" ]; then
      failed "token-renewed ($label)" "the hub listed no connection of session/$session to renew"
    elif ! wait_for 75 renewed_since "$session" "${connected[$label]}"; then
      failed "token-renewed ($label)" "the hub lists no connection of session/$session but $(cids "${connected[$label]}") after 75 s"
    elif ! wait_for 75 outlived "$session" "${token_ends[$label]}"; then
      failed "token-renewed ($label)" "the hub lists no connection admitted as session/$session once the token of connection $(cids "${connected[$label]}") had ended"
    else
      pass "token-renewed ($label): the hub's connection of session/$session went from $(cids "${connected[$label]}") to $(cids "$(hub_connections "$session")"), and is admitted after the first one's token ended"
    fi
  done
  message_each receives-after-renewal
fi

restart listener USR2
message_each receives-after-listener-restart

restart natsd USR1
message_each receives-after-hub-restart
[ "$hosts" = real ] || message_each_while_away

if [ "$hosts" = plugins ]; then
  omp_session=ses_ncs_omp_next_$run
  claude_session=ses_ncs_claude_next_$run
  register_session "$omp_session"
  register_session "$claude_session"
  send omp "$(jq -cn --arg s "$omp_session" '{op: "switch", session: $s, reason: "new"}')"
  send claude "$(jq -cn --arg s "$claude_session" '{op: "clear", session: $s}')"
  for label in "${codex_labels[@]}"; do
    codex_session[$label]=$(cat /proc/sys/kernel/random/uuid)
    register_session "${codex_session[$label]}"
    send "$label" "$(jq -cn --arg s "${codex_session[$label]}" '{op: "new", session: $s}')"
  done
  message_each receives-after-switch
  for label in "${over_wss[@]}"; do
    if [ -z "${wss_missed[$label]:-}" ]; then
      pass "dials-wss ($label): at each of ${wss_looks[$label]} receives the hub listed the session's connection as a WebSocket over TLS"
    else
      failed "dials-wss ($label)" "the hub listed no connection of the session, or one that is no WebSocket over TLS, at${wss_missed[$label]}"
    fi
  done
fi

probe_in=""
probe() {
  local as=$1
  shift
  probe_rc=0
  if [ -n "$probe_in" ]; then
    probe_out=$(codex_probe "$probe_in" "$as" --servers "$NATS_URLS" "$@" 2>&1) || probe_rc=$?
  else
    probe_out=$(env -i PATH="$PATH" HOME="$work/probe-home" "${broker_env[@]}" AGENT_SECRETS_SESSION="$as" \
      natsprobe --servers "$NATS_URLS" "$@" 2>&1) || probe_rc=$?
  fi
  printf '%s\n' "$probe_out" >>"$evidence/answers/probe.txt"
}
probe_served() {
  local own=notifications.envoy.deliver.$1 served
  probe "$1" --subscribe "$own" --wait 1s
  served=$(printf '%s\n' "$probe_out" | sed -n 's/^served //p' | head -n1)
  { [ "$probe_rc" -eq 0 ] && [ "$served" = "$own" ]; } ||
    printf 'the probe as %s was not served its own channel %s (exit %s): %s' "$1" "$own" "$probe_rc" "$(head -c 300 <<<"$probe_out")"
}
probe_refused() {
  local other=notifications.envoy.deliver.$2 refusal
  probe "$1" --subscribe "$other" --wait 2s
  refusal=$(printf '%s\n' "$probe_out" | sed -n 's/^refused: //p' | head -n1)
  { [ "$probe_rc" -eq 3 ] && [ "$refusal" = "Permissions Violation for Subscription to \"$other\"" ]; } ||
    printf 'the probe as %s was not refused %s by name (exit %s): %s' "$1" "$other" "$probe_rc" "$probe_out"
}
mkdir -p "$work/probe-home"
why=$(probe_served "$omp_session")
[ -n "$why" ] || why=$(probe_refused "$omp_session" "$claude_session")
if [ -z "$why" ]; then
  pass "probe-refused-other-session: served notifications.envoy.deliver.$omp_session, refused: Permissions Violation for Subscription to \"notifications.envoy.deliver.$claude_session\""
else
  failed probe-refused-other-session "$why"
fi
for label in "${codex_labels[@]}"; do
  codex=${codex_session[$label]}
  probe_in=$label
  why=$(probe_served "$codex")
  [ -n "$why" ] || why=$(probe_refused "$codex" "$omp_session")
  probe_in=""
  [ -n "$why" ] || why=$(probe_refused "$omp_session" "$codex")
  if [ -z "$why" ]; then
    pass "probe-refused-other-session ($label): in its plugin server's environment, served notifications.envoy.deliver.$codex and refused the Oh My Pi session's; the Oh My Pi session refused notifications.envoy.deliver.$codex"
  else
    failed "probe-refused-other-session ($label)" "$why"
  fi
done

teardown
codex_transcripts_in_evidence

echo "nats-callout-sessions: $passed of $ran checks passed (hosts: $hosts${control:+, control: $control})"
[ "$ran" -gt 0 ] && [ "$passed" -eq "$ran" ]
