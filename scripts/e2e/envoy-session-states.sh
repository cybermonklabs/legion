#!/usr/bin/env bash



set -Eeuo pipefail
# shellcheck source-path=SCRIPTDIR source=lib/subreaper.sh
. "$(dirname "$0")/lib/subreaper.sh"

pg_dsn=${ENVOY_SESSION_STATES_PG_DSN:-}
wanted=${ENVOY_SESSION_STATES_CHECKS:-}
evidence=${ENVOY_SESSION_STATES_EVIDENCE_DIR:-}
for variable in $(compgen -e); do
  case $variable in
    DISPATCH_* | ENVOY_* | NATS_* | OMP* | PI_* | ANTHROPIC_* | CLAUDE_* | PGHOSTADDR | PGSERVICE | PGSERVICEFILE) unset "$variable" ;;
  esac
done

root=$(cd "$(dirname "$0")/../.." && pwd)
check=setup
timeout_hook=
ran=0
passed=0
selection=all
reason=
answer=/dev/null
api_status=
measured_kill_latency=

checks=(
  "stalled-session-reads-unresponsive omp"
  "bus-outage-keeps-claims dispatch"
  "send-to-stalled-session-is-stored"
  "stored-deliveries-arrive-once omp dispatch model"
  "role-route-reaches-its-holder omp dispatch model"
  "role-claim-survives-lookups"
  "issue-claim-refuses-the-stalled-holder dispatch"
  "gone-only-past-the-horizon omp claude model"
  "every-plugin-shows-the-state omp claude model"
  "max-age-change-reaches-both-listeners"
  "unchanged-heartbeats omp claude"
)

usage() {
  cat <<'EOF'
envoy-session-states.sh — the pod proof of live, unresponsive and gone (dispatch://INFRA-392)

  bash scripts/e2e/envoy-session-states.sh [--checks <name,name,…>] [--list]

--checks, or ENVOY_SESSION_STATES_CHECKS, runs only the named checks; unset, every check runs.
--list prints each check's name and what it needs beyond the listener and NATS.
EOF
}

list_checks() {
  local row name rest
  for row in "${checks[@]}"; do
    name=${row%% *}
    rest=${row#* }
    [ "$rest" != "$row" ] || rest="nothing more"
    printf '%-42s %s\n' "$name" "$rest"
  done
}

while [ $# -gt 0 ]; do
  case $1 in
    --checks)
      [ $# -ge 2 ] || {
        echo "--checks needs a comma-separated list of check names" >&2
        exit 2
      }
      wanted=$2
      shift 2
      ;;
    --checks=*)
      wanted=${1#--checks=}
      shift
      ;;
    --list)
      list_checks
      exit 0
      ;;
    -h | --help)
      usage
      exit 0
      ;;
    *)
      usage >&2
      exit 2
      ;;
  esac
done

[ -n "$evidence" ] || evidence=$(mktemp -d "${TMPDIR:-/tmp}/envoy-session-states-evidence.XXXXXXXX")
mkdir -p "$evidence/logs" "$evidence/answers"
# shellcheck source-path=SCRIPTDIR source=lib/transcript.sh
. "$root/scripts/e2e/lib/transcript.sh"
transcript_to "$evidence/transcript.log"

secrets=
work=$(mktemp -d "${TMPDIR:-/tmp}/envoy-session-states.$$.XXXXXXXX")
export LEGION_E2E_RUN=$work

note() { echo "   $*"; }
fail() {
  echo "FAIL $check: $*" >&2
  exit 1
}
begin() { echo "== $1"; }
# shellcheck source-path=SCRIPTDIR source=lib/rig.sh
. "$root/scripts/e2e/lib/rig.sh"
# shellcheck source-path=SCRIPTDIR source=lib/model-endpoint.sh
. "$root/scripts/e2e/lib/model-endpoint.sh"
# shellcheck source-path=SCRIPTDIR source=lib/run-verdict.sh
. "$root/scripts/e2e/lib/run-verdict.sh"
# shellcheck source-path=SCRIPTDIR source=lib/nats-login.sh
. "$root/scripts/e2e/lib/nats-login.sh"
# shellcheck source-path=SCRIPTDIR source=lib/omp-home.sh
. "$root/scripts/e2e/lib/omp-home.sh"
# shellcheck source-path=SCRIPTDIR source=lib/host-tools.sh
. "$root/scripts/e2e/lib/host-tools.sh"

selected=()
needs=
if [ -z "$wanted" ]; then
  for row in "${checks[@]}"; do selected+=("${row%% *}"); done
else
  selection=$wanted
  IFS=, read -r -a asked <<<"$wanted"
  for name in "${asked[@]}"; do
    [ -n "$name" ] || continue
    found=
    for row in "${checks[@]}"; do [ "${row%% *}" != "$name" ] || found=1; done
    [ -n "$found" ] || fail "'$name' is no check of this proof; --list prints every name"
    selected+=("$name")
  done
  [ ${#selected[@]} -gt 0 ] || fail "--checks named no check"
fi
for name in "${selected[@]}"; do
  for row in "${checks[@]}"; do
    [ "${row%% *}" = "$name" ] || continue
    [ "${row#* }" = "$row" ] || needs="$needs ${row#* }"
  done
done
needs_omp=
needs_claude=
needs_dispatch=
needs_model=
case " $needs " in *" omp "*) needs_omp=1 ;; esac
case " $needs " in *" claude "*) needs_claude=1 ;; esac
case " $needs " in *" dispatch "*) needs_dispatch=1 ;; esac
case " $needs " in *" model "*) needs_model=1 ;; esac
[ -z "$needs_dispatch" ] || needs_omp=${needs_omp:-build-only}

natsd_pid=
listener_a_pid=
listener_b_pid=
listener_a_keeper_pid=
listener_b_keeper_pid=
dispatch_keeper_pid=
maxage_pid=
shortlistener_pid=
dispatch_pid=
exceptions_pid=
role_forwards_pid=
entry_writes_pid=
omp_pid=
omp_fd=
claude_pid=
claude_fd=
database=
nats_host=
nats_port=
nats_url=
port_a=
port_b=
short_port=
maxage_port=
dispatch_port=
dispatch_url=
omp_session=
claude_session=
claude_bin=
claude_version=
live_window=30s
gone_horizon=10m
dispatch_live_window=300
reap_interval=20s
role_reap_interval=20s
heartbeat_ms=5000
max_age=2h
max_age_shown=2h0m0s
older_bucket_max_age=5m
older_bucket_max_age_shown=5m0s
quiet_window=960
unchanged_per_session=145
fresh_bound_ms=15000
trust_least_ms=600000
trust_most_ms=900000
reg_full=
reg_unchanged=
settled_full=
settled_unchanged=
settled_at=
seen_last=
seen_state=

own_session() {
  local pidfile=$1
  shift
  setsid --fork sh -c "$record_pid_sh" record-pid "$pidfile" "$@"
}

agent_pid() {
  local waited=0 pid start
  while [ ! -s "$1" ]; do
    waited=$((waited + 1))
    [ "$waited" -lt 60 ] || return 1
    sleep 0.5
  done
  read -r pid start <"$1" || return 1
  [ -n "$start" ] || return 1
  started_at[$pid]=$start
  printf -v "$2" '%s' "$pid"
}

stop_agent() {
  local started=
  [ -n "${1:-}" ] || return 0
  names_dir "$work" "${run_marks[@]}" "$1" || return 0
  signalable "$1" || return 0
  kill -CONT "$1" 2>/dev/null || true
  if freeze_if "$1" "${started_at[$1]:-}" STOP; then
    started=$(proc_descendants "$1" "${started_at[$1]}") || started=
    kill -CONT "$1" 2>/dev/null || true
  fi
  signal_group "$1" TERM
  stop_pid "$1"
  [ -z "$started" ] || kill_held "$work" "${run_marks[@]}" <<<"$started" || true
}

cleanup() {
  local status=$1
  trap - EXIT INT TERM
  set +e
  stop_agent "$omp_pid"
  stop_agent "$claude_pid"
  stop_pid "$exceptions_pid"
  stop_pid "$role_forwards_pid"
  stop_pid "$entry_writes_pid"
  stop_pid "$dispatch_pid"
  stop_pid "$role_service_pid"
  stop_pid "$shortlistener_pid"
  stop_pid "$maxage_pid"
  stop_pid "$listener_a_pid"
  stop_pid "$listener_b_pid"
  stop_pid "$listener_a_keeper_pid"
  stop_pid "$listener_b_keeper_pid"
  stop_pid "$dispatch_keeper_pid"
  stop_pid "$calloutd_pid"
  stop_pid "$natsd_pid"
  stop_marked_processes "$work" || {
    echo "the run's sweep of its own processes failed (stop_marked_processes exited $?), so a process of the run may still be running" >&2
    [ "$status" -ne 0 ] || { status=1 check=process-sweep; }
  }
  if [ -n "$database" ]; then
    psql_env pg_dsn -X -q -v ON_ERROR_STOP=1 -c "drop database if exists \"$database\"" >/dev/null 2>&1 ||
      echo "could not drop database $database; drop it by hand" >&2
  fi
  rm -rf "$work" ${secrets:+"$secrets"}
  [ -z "$measured_kill_latency" ] ||
    echo "   measured SIGKILL-to-gone latency: ${measured_kill_latency}s"
  [ "$ran" -eq "$passed" ] || [ "$status" -ne 0 ] || status=1
  run_verdict "$status" \
    "envoy session states e2e: $ran checks ran, $passed passed — PASS ($selection, ${SECONDS}s, evidence: $evidence)" \
    "envoy session states e2e: $ran checks ran, $passed passed — FAIL at $check ($selection, ${SECONDS}s, evidence: $evidence)"
}
trap 'cleanup "$?"' EXIT
trap 'cleanup 130' INT
trap 'cleanup 143' TERM

run_check() {
  local name=$1
  check=$name
  begin "$name"
  reason=
  ran=$((ran + 1))
  if "check_${name//-/_}"; then
    passed=$((passed + 1))
    echo "PASS $name"
  else
    echo "FAIL $name: ${reason:-no reason recorded}" >&2
  fi
}

refuse() {
  reason=$1
  return 1
}

wait_until() {
  local limit=$1 what=$2 waited=0
  shift 2
  while [ "$waited" -lt "$((limit * 2))" ]; do
    if "$@" >/dev/null 2>&1; then return 0; fi
    waited=$((waited + 1))
    sleep 0.5
  done
  refuse "timed out after ${limit}s waiting for $what"
}

log_count() {
  local count
  count=$(grep -c -- "$2" "$1" 2>/dev/null) || count=0
  printf '%s\n' "$count"
}

log_count_at_least() { [ "$(log_count "$1" "$2")" -ge "$3" ]; }

api() {
  local port=$1 method=$2 path=$3 body=${4:-} slug
  slug=$(printf '%s' "$path" | tr -c '[:alnum:]' '_' | cut -c1-48)
  answer=$evidence/answers/$check.$port$slug.$RANDOM.json
  local -a args=(-sS --max-time 20 -o "$answer" -w '%{http_code}' -X "$method" -H "@$work/envoy-auth-header")
  [ -z "$body" ] || args+=(-H 'content-type: application/json' --data "$body")
  api_status=$(curl "${args[@]}" "http://127.0.0.1:$port$path" 2>>"$evidence/logs/curl.log") || api_status=000
  [ "$api_status" = 200 ]
}

registered() {
  local session=$1 body
  shift
  body=$(jq -cn --arg s "$session" --arg d "$work/registered" --arg t "rig $session" --args \
    '{session_id:$s,dir:$d,title:$t,self_subscribed:true,driving:true,topics:$ARGS.positional,
      delivery:{consumer:true}}' "$@")
  api "$port_a" POST /v1/interests/subscribe "$body" ||
    refuse "registering $session answered $api_status: $(head -c 200 "$answer")"
}

session_state() {
  local path=/v1/registry/$2
  [ -z "${3:-}" ] || path="$path?include=$3"
  state=
  api "$1" GET "$path" || true
  case $api_status in
    200) state=$(jq -r '.state' "$answer") ;;
    404) state=$(jq -r '.state // "gone"' "$answer") ;;
    *) return 1 ;;
  esac
}

state_is() { session_state "$1" "$2" "$3" && [ "$state" = "$4" ]; }

issue_holder_state_is() {
  dispatch_api GET "/api/v1/issues/$1" && [ "$(jq -r '.holder_state // "none"' "$answer")" = "$2" ]
}

listed() {
  local path=/v1/sessions
  [ -z "${3:-}" ] || path="$path?include=$3"
  api "$1" GET "$path" || return 1
  jq -e --arg s "$2" 'map(select(.session_id == $s)) | length == 1' "$answer" >/dev/null
}

last_seen() {
  api "$1" GET "/v1/registry/$2?include=unresponsive" || return 1
  jq -er '.last_seen' "$answer"
}

registry_last_seen() {
  seen_last=
  seen_state=
  api "$1" GET "/v1/registry/$2?include=unresponsive,stopped" || return 1
  seen_last=$(jq -er '.last_seen | numbers' "$answer") || {
    seen_last=
    return 1
  }
  seen_state=$(jq -r '.state // empty' "$answer")
}

registrations() {
  reg_full=
  reg_unchanged=
  api "$1" GET /metrics || return 1
  reg_full=$(sed -n 's/^envoy_listener_registrations_total{path="full"} \([0-9][0-9]*\)$/\1/p' "$answer")
  reg_unchanged=$(sed -n 's/^envoy_listener_registrations_total{path="unchanged"} \([0-9][0-9]*\)$/\1/p' "$answer")
}

healthz_max_age_is() {
  api "$1" GET /healthz || return 1
  [ "$(jq -r '.session_max_age // empty' "$answer")" = "$2" ]
}

role_reason_is() {
  api "$1" GET "/v1/roles/$2" || true
  [ "$(jq -r '.reason // "held"' "$answer")" = "$3" ]
}

topics_hold() {
  api "$1" GET "/v1/registry/$2" || return 1
  jq -e --arg t "$3" '.topics | index($t)' "$answer" >/dev/null
}

nats_publish() {
  (cd "$root/scripts" && ESS_NATS_URL=$nats_url ESS_NATS_SEED=$nats_login_seed ESS_TOPIC=$1 ESS_BODY=$2 bun -e '
    import { readFileSync } from "node:fs";
    import { connect, nkeyAuthenticator } from "@nats-io/transport-node";
    const nc = await connect({
      servers: process.env.ESS_NATS_URL,
      authenticator: nkeyAuthenticator(readFileSync(process.env.ESS_NATS_SEED)),
    });
    nc.publish(process.env.ESS_TOPIC, process.env.ESS_BODY ?? "");
    await nc.flush();
    await nc.close();
  ')
}

role_record() {
  (cd "$root/scripts" && ESS_NATS_URL=$nats_url ESS_NATS_SEED=$nats_login_seed ESS_ROLE=$1 bun -e '
    import { readFileSync } from "node:fs";
    import { Kvm } from "@nats-io/kv";
    import { connect, nkeyAuthenticator } from "@nats-io/transport-node";
    const nc = await connect({
      servers: process.env.ESS_NATS_URL,
      authenticator: nkeyAuthenticator(readFileSync(process.env.ESS_NATS_SEED)),
    });
    const kv = await new Kvm(nc).open("envoy_roles");
    const entry = await kv.get(process.env.ESS_ROLE);
    if (entry !== null) process.stdout.write(new TextDecoder().decode(entry.value));
    await nc.close();
  ')
}

kv_entry() {
  (cd "$root/scripts" && ESS_NATS_URL=$nats_url ESS_NATS_SEED=$nats_login_seed ESS_BUCKET=$1 ESS_KEY=$2 bun -e '
    import { readFileSync } from "node:fs";
    import { Kvm } from "@nats-io/kv";
    import { connect, nkeyAuthenticator } from "@nats-io/transport-node";
    const nc = await connect({
      servers: process.env.ESS_NATS_URL,
      authenticator: nkeyAuthenticator(readFileSync(process.env.ESS_NATS_SEED)),
    });
    const kv = await new Kvm(nc).open(process.env.ESS_BUCKET);
    const entry = await kv.get(process.env.ESS_KEY);
    if (entry !== null && entry.operation === "PUT") process.stdout.write([entry.revision, entry.created.getTime()].join(" "));
    await nc.close();
  ') 2>>"$evidence/logs/kv-revision.log"
}

watch_exceptions() {
  : >"$work/exceptions.jsonl"
  # shellcheck disable=SC2016 # the bun program is passed verbatim; ${…} inside it is JavaScript's
  (cd "$root/scripts" && ESS_NATS_URL=$nats_url ESS_NATS_SEED=$nats_login_seed ESS_OUT=$work/exceptions.jsonl exec bun -e '
    import { appendFileSync, readFileSync } from "node:fs";
    import { connect, nkeyAuthenticator } from "@nats-io/transport-node";
    const nc = await connect({
      servers: process.env.ESS_NATS_URL,
      authenticator: nkeyAuthenticator(readFileSync(process.env.ESS_NATS_SEED)),
    });
    for await (const message of nc.subscribe("notifications.envoy.exceptions.>")) {
      appendFileSync(process.env.ESS_OUT, `${message.subject}\n`);
    }
  ') >>"$evidence/logs/exceptions.log" 2>&1 &
  exceptions_pid=$!
  record_start "$exceptions_pid" || true
}

begin prerequisites
model_base_url=${LEGION_E2E_MODEL_BASE_URL:-}
model_key_file=${LEGION_E2E_MODEL_KEY_FILE:-}
model_id=${LEGION_E2E_MODEL_ID:-}
claude_model=${LEGION_E2E_CLAUDE_MODEL:-}
omp_bin=${LEGION_E2E_OMP_PATH:-}
claude_pin=${LEGION_E2E_CLAUDE_CODE_PIN:-/opt/legion/claude-code}

note "selection: $selection (${#selected[@]} checks)"
for tool in bun curl go jq npm od openssl python3 tar; do
  command -v "$tool" >/dev/null || fail "$tool is required and is not on PATH"
done

if [ -n "$needs_model" ]; then
  [ -n "$model_base_url" ] ||
    fail "LEGION_E2E_MODEL_BASE_URL is required: the Anthropic-compatible endpoint this pod's model route answers on, which both agent runtimes call. Without it no agent can take a turn, and the selected checks include one that needs one"
  if why=$(model_base_url_refusal "$model_base_url") && [ -n "$why" ]; then
    fail "LEGION_E2E_MODEL_BASE_URL $why: name the model endpoint's base URL"
  fi
  [ -n "$model_key_file" ] ||
    fail "LEGION_E2E_MODEL_KEY_FILE is required: a file holding the key the model endpoint accepts"
  [ -r "$model_key_file" ] ||
    fail "LEGION_E2E_MODEL_KEY_FILE names $model_key_file, which cannot be read"
  [ -n "$model_id" ] ||
    fail "LEGION_E2E_MODEL_ID is required: the anthropic/<id> Oh My Pi runs"
  [[ $model_id =~ ^anthropic/[^[:space:]]+$ ]] ||
    fail "LEGION_E2E_MODEL_ID is '$model_id'; it must be anthropic/<id>, the provider Oh My Pi reaches the endpoint through"
  [ -n "$claude_model" ] ||
    fail "LEGION_E2E_CLAUDE_MODEL is required: the model id Claude Code runs against that endpoint"
fi
if [ -n "$needs_dispatch" ]; then
  [ -n "$pg_dsn" ] ||
    fail "ENVOY_SESSION_STATES_PG_DSN is required: a loopback PostgreSQL with pgvector the run creates its own database in. The selected checks include one that reads an issue claim"
  case $pg_dsn in
    postgres://* | postgresql://*) ;;
    *) fail "ENVOY_SESSION_STATES_PG_DSN must be a postgres:// or postgresql:// URL" ;;
  esac
  require_loopback_dsn db_host ENVOY_SESSION_STATES_PG_DSN "$pg_dsn" "the run creates and drops a database there" || fail "$db_host"
  command -v psql >/dev/null || fail "psql is required for the checks that read an issue claim"
fi
if [ -n "$needs_omp" ]; then
  [ -n "$omp_bin" ] || omp_bin=$(command -v omp || true)
  [ -n "$omp_bin" ] || { [ ! -x /opt/omp/bin/omp ] || omp_bin=/opt/omp/bin/omp; }
  [ -n "$omp_bin" ] ||
    fail "LEGION_E2E_OMP_PATH is required: no omp is on PATH and the worker image's /opt/omp/bin/omp is absent"
  [ -x "$omp_bin" ] || fail "LEGION_E2E_OMP_PATH names $omp_bin, which is not an executable file"
fi
if [ -n "$needs_claude" ]; then
  { [ -r "$claude_pin/package.json" ] && [ -r "$claude_pin/package-lock.json" ]; } ||
    fail "LEGION_E2E_CLAUDE_CODE_PIN names $claude_pin, which holds no package.json and package-lock.json pinning @anthropic-ai/claude-code; the worker image carries that pin and no Claude Code"
  claude_version=$(jq -er '.dependencies["@anthropic-ai/claude-code"]' "$claude_pin/package.json") ||
    fail "$claude_pin/package.json pins no @anthropic-ai/claude-code"
fi

mkdir -p "$work/bin" "$work/registered" "$work/home/.omp" "$work/agent" "$work/tmp" "$work/omp-cwd"
host_bin=$(host_tools "$work/host-bin" bun) || fail "bun has no path of its own; host_tool said why above"
PATH=$host_bin:$PATH
(
  umask 077
  od -An -N24 -tx1 /dev/urandom | tr -d ' \n' >"$work/envoy-token"
  od -An -N24 -tx1 /dev/urandom | tr -d ' \n' >"$work/dispatch-token"
  printf 'Authorization: Bearer %s\n' "$(cat "$work/envoy-token")" >"$work/envoy-auth-header"
)

if [ -n "$needs_model" ]; then
  secrets=$(mktemp -d -p /dev/shm envoy-session-states.XXXXXXXX) || fail "could not make a private directory in /dev/shm for the model key"
  (umask 077 && tr -d '[:space:]' <"$model_key_file" >"$secrets/model-key")
  [ -s "$secrets/model-key" ] || fail "LEGION_E2E_MODEL_KEY_FILE ($model_key_file) holds no key"
  model_key_preflight "$model_base_url" "$secrets/model-key" "$secrets/model-header" \
    "LEGION_E2E_MODEL_KEY_FILE ($model_key_file)"
  note "the model endpoint accepts the key; Oh My Pi runs $model_id, Claude Code $claude_model"
fi
note "work $work; evidence $evidence"
echo "ok prerequisites"

begin build
go -C "$root/packages/envoy" build -o "$work/bin/envoy-listener" ./cmd/listener ||
  fail "./cmd/listener did not build"
nats_login_build "$work/bin"
note "built the listener, natsd, fixturebuckets, calloutd and the role service from this checkout"
if [ -n "$needs_dispatch" ]; then
  go -C "$root/packages/envoy" build -tags testhooks -o "$work/bin/envoy-dispatch" ./cmd/dispatch ||
    fail "./cmd/dispatch did not build"
  note "built envoy-dispatch from this checkout"
fi
if [ -n "$needs_omp" ] || [ -n "$needs_claude" ]; then
  (cd "$root" && bun install --frozen-lockfile --ignore-scripts) >"$evidence/logs/bun-install.log" 2>&1 ||
    fail "bun install failed; see $evidence/logs/bun-install.log"
fi
if [ -n "$needs_omp" ]; then
  tarball=$(bash "$root/scripts/e2e/lib/pack-plugin.sh" pi-envoy "$work/pack" 2>"$evidence/logs/pack-pi-envoy.log") ||
    fail "pi-envoy did not pack; see $evidence/logs/pack-pi-envoy.log"
  mkdir -p "$work/pi-envoy"
  tar xzf "$tarball" -C "$work/pi-envoy" --strip-components=1
  note "pi-envoy $(jq -r .version "$work/pi-envoy/package.json") from this checkout"
fi
if [ -n "$needs_claude" ]; then
  mkdir -p "$work/claude-code" "$work/npm-cache" "$work/claude-config"
  cp "$claude_pin/package.json" "$claude_pin/package-lock.json" "$work/claude-code/" ||
    fail "could not copy the Claude Code pin out of $claude_pin"
  (cd "$work/claude-code" && npm ci --ignore-scripts --omit=dev --no-audit --no-fund --cache "$work/npm-cache") \
    >"$evidence/logs/npm-claude-code.log" 2>&1 ||
    fail "installing the Claude Code $claude_version that $claude_pin pins failed; see $evidence/logs/npm-claude-code.log"
  claude_bin=$work/claude-code/node_modules/@anthropic-ai/claude-code-linux-x64/claude
  [ -x "$claude_bin" ] || fail "the install left no executable at $claude_bin"
  installed=$("$claude_bin" --version) || fail "the installed Claude Code does not run"
  [ "${installed%% *}" = "$claude_version" ] ||
    fail "the installed Claude Code prints --version '$installed'; $claude_pin pins $claude_version"
  bun "$root/packages/claude-envoy/scripts/build.ts" --out "$work/claude-envoy" \
    >"$evidence/logs/build-claude-envoy.log" 2>&1 ||
    fail "packages/claude-envoy did not build; see $evidence/logs/build-claude-envoy.log"
  jq -n --arg bun "$host_bin/bun" --arg channel "$work/claude-envoy/dist/envoy-channel.js" \
    --arg data "$work/claude-config/plugins/data/claude-envoy-inline" \
    '{mcpServers:{legion:{command:$bun,args:[$channel],env:{CLAUDE_PLUGIN_DATA:$data}}}}' >"$work/claude-mcp.json"
  note "Claude Code $installed from $claude_pin, with this checkout's claude-envoy as its one MCP server"
fi
echo "ok build"

machine_id=envoy-session-states-$$
nats_login_prepare "$machine_id-a" "$machine_id-b" "$machine_id-maxage" "$machine_id-short"

start_natsd() {
  start_process natsd "$work/bin/natsd" -claim-for "$$" -p -1 -store_dir "$work/nats-store" "${nats_login_natsd_args[@]}"
  await_start natsd "$natsd_pid" 60 "natsd to be ready" grep -q 'Server is ready' "$evidence/logs/natsd.log"
  nats_address=$(report_address "$evidence/logs/natsd.log" 'Listening for client connections on ') ||
    fail "natsd logged no client address; see $evidence/logs/natsd.log"
  nats_host=${nats_address%:*}
  nats_port=${nats_address##*:}
  nats_url=nats://$nats_address
}

begin services
start_natsd
note "NATS on $nats_url, its JetStream store in $work/nats-store"
nats_login_serve "$work/bin"

restart_natsd() {
  start_process natsd "$work/bin/natsd" -a "$nats_host" -p "$nats_port" -store_dir "$work/nats-store" "${nats_login_natsd_args[@]}"
  wait_until 120 "natsd to be ready again" \
    log_count_at_least "$evidence/logs/natsd.log" 'Server is ready' 2
}

start_listener() {
  local letter=${1#listener_}
  local -a settings=(PATH="$PATH" HOME=/nonexistent LEGION_E2E_RUN="$work"
    ENVOY_API_TOKEN="$(cat "$work/envoy-token")" ENVOY_LISTEN_HOST=127.0.0.1 NATS_URLS="$nats_url"
    ENVOY_SESSION_LIVE_WINDOW="$live_window" ENVOY_SESSION_GONE_HORIZON="$gone_horizon"
    ENVOY_SESSION_REAP_INTERVAL="$reap_interval"
    ENVOY_ROLE_CLAIM_REAP_INTERVAL="$role_reap_interval")
  if [ "$letter" = a ]; then
    settings+=("${nats_login_listener_env[@]}")
  else
    settings+=(ENVOY_MACHINE_ID="$machine_id-$letter"
      NATS_SERVICE_TOKEN_FILE="$(nats_login_listener_token "$machine_id-$letter")")
  fi
  setting_flags "${settings[@]}"
  start_kept "$1" "$2" ENVOY_LISTEN_FD "${setting_flags[@]}" -- "$work/bin/envoy-listener"
}

serving() { curl -fsS --max-time 3 -H "@$work/envoy-auth-header" "http://127.0.0.1:$1/v1/sessions"; }

keep_port listener_a_keeper port_a
keep_port listener_b_keeper port_b
start_listener listener_a listener_a_keeper
await_start listener_a "$listener_a_pid" 60 "listener A to serve" serving "$port_a"
start_listener listener_b listener_b_keeper
await_start listener_b "$listener_b_pid" 60 "listener B to serve" serving "$port_b"
note "listener A on 127.0.0.1:$port_a, listener B on 127.0.0.1:$port_b"

set_max_age() {
  rm -f "$work/maxage.port"
  local -a settings=(PATH="$PATH" HOME=/nonexistent LEGION_E2E_RUN="$work"
    ENVOY_API_TOKEN="$(cat "$work/envoy-token")"
    ENVOY_MACHINE_ID="$machine_id-maxage" ENVOY_LISTEN_HOST=127.0.0.1
    NATS_SERVICE_TOKEN_FILE="$(nats_login_listener_token "$machine_id-maxage")"
    NATS_URLS="$nats_url" ENVOY_SESSION_MAX_AGE="$1")
  setting_flags "${settings[@]}"
  start_held maxage maxage_port ENVOY_LISTEN_FD "${setting_flags[@]}" -- "$work/bin/envoy-listener"
  await_start maxage "$maxage_pid" 60 "the maximum-age listener to serve" serving "$maxage_port"
  stop_pid "$maxage_pid"
  maxage_pid=
}

until_true 120 "listener A to read the new bucket's $max_age maximum age" \
  healthz_max_age_is "$port_a" "$max_age_shown"
until_true 120 "listener B to read the new bucket's $max_age maximum age" \
  healthz_max_age_is "$port_b" "$max_age_shown"
note "the session bucket's maximum age is $max_age, the age fixturebuckets created it with"
watch_exceptions

if [ -n "$needs_dispatch" ]; then
  start_role_service "$work/bin" "http://127.0.0.1:$port_a"
  note "the role service on $role_service_url"
  database=envoy_session_states_$$_$(od -An -N3 -tx1 /dev/urandom | tr -d ' \n')
  psql_env pg_dsn -X -q -v ON_ERROR_STOP=1 -c "create database \"$database\"" >/dev/null ||
    fail "could not create database $database in ENVOY_SESSION_STATES_PG_DSN"
  run_database_url database_url ENVOY_SESSION_STATES_PG_DSN "$pg_dsn" "$database" \
    "the run creates and drops a database there" || fail "$database_url"
  psql_env pg_dsn -X -q -v ON_ERROR_STOP=1 -c "\\connect \"$database\"" -c 'create extension if not exists vector' >/dev/null ||
    fail "the database $database has no pgvector; ENVOY_SESSION_STATES_PG_DSN must name a PostgreSQL carrying it"
  mkdir -p "$work/web-dist"
  keep_port dispatch_keeper dispatch_port
  dispatch_settings=(PATH="$PATH" HOME=/nonexistent LEGION_E2E_RUN="$work"
    XDG_CONFIG_HOME=/nonexistent XDG_DATA_HOME=/nonexistent
    DATABASE_URL="$database_url" DISPATCH_AGENT_TOKEN="$(cat "$work/dispatch-token")"
    DISPATCH_IDENTITY=header:X-Dispatch-User DISPATCH_IDENTITY_HEADER_TRUSTED=1
    DISPATCH_LISTEN_HOST=127.0.0.1 DISPATCH_SERVER_URL="http://127.0.0.1:$dispatch_port"
    DISPATCH_SIGNING_KEY="$(od -An -N32 -tx1 /dev/urandom | tr -d ' \n')"
    DISPATCH_WEB_DIST="$work/web-dist" NATS_URLS="$nats_url" "${nats_login_dispatch_env[@]}")
  setting_flags "${dispatch_settings[@]}"
  start_kept dispatch dispatch_keeper DISPATCH_LISTEN_FD "${setting_flags[@]}" -- \
    "$work/bin/envoy-dispatch"
  dispatch_url=http://127.0.0.1:$dispatch_port
  await_start dispatch "$dispatch_pid" 120 "Dispatch to serve" \
    curl -fsS --max-time 3 "$dispatch_url/healthz"
  note "Dispatch on $dispatch_url over the run's own database"
fi
echo "ok services"

dispatch_project=ESS$(od -An -N2 -tu2 /dev/urandom | tr -d ' \n')

dispatch_api() {
  local method=$1 path=$2 body=${3:-}
  answer=$evidence/answers/$check.dispatch.$RANDOM.json
  local -a args=(-sS --max-time 20 -o "$answer" -w '%{http_code}' -X "$method" -H @-)
  [ -z "$body" ] || args+=(-H 'content-type: application/json' --data "$body")
  api_status=$(printf 'Authorization: Bearer %s' "$(cat "$work/dispatch-token")" |
    curl "${args[@]}" "$dispatch_url$path" 2>>"$evidence/logs/curl.log") || api_status=000
  [ "$api_status" = 200 ] || [ "$api_status" = 201 ]
}

dispatch_person_login=ess-person
dispatch_person() {
  local method=$1 path=$2 body=${3:-} login=$dispatch_person_login
  answer=$evidence/answers/$check.person.$RANDOM.json
  local -a args=(-sS --max-time 20 -o "$answer" -w '%{http_code}' -X "$method" -H "X-Dispatch-User: $login")
  [ -z "$body" ] || args+=(-H 'content-type: application/json' --data "$body")
  api_status=$(curl "${args[@]}" "$dispatch_url$path" 2>>"$evidence/logs/curl.log") || api_status=000
  [ "$api_status" = 200 ] || [ "$api_status" = 201 ]
}

dispatch_cli() {
  local session=$1
  shift
  mkdir -p "$work/cli-home" "$work/cli-state"
  read_exec_env
  (exec_with_env PATH="$PATH" HOME="$work/cli-home" LEGION_E2E_RUN="$work" \
    XDG_CONFIG_HOME="$work/cli-home/config" XDG_STATE_HOME="$work/cli-state" \
    XDG_DATA_HOME="$work/cli-home/data" XDG_CACHE_HOME="$work/cli-home/cache" \
    DISPATCH_STATE_DIR="$work/cli-state/dispatch" DISPATCH_URL="$dispatch_url" \
    DISPATCH_TOKEN="$(cat "$work/dispatch-token")" DISPATCH_SESSION_ID="$session" \
    DISPATCH_HOST=omp -- "$work/pi-envoy/bin/dispatch" "$@")
}

make_issue() {
  local session=$1 title=$2
  dispatch_person GET /api/v1/whoami || return 1
  if ! dispatch_api POST /api/v2/projects \
    "$(jq -cn --arg k "$dispatch_project" --arg s "$session" --arg a "$dispatch_person_login" \
      '{key:$k,name:$k,default_assignee:$a,actor:{id:$s,kind:"session"}}')"; then
    { [ "$api_status" = 409 ] && jq -e '.code == "PROJECT_EXISTS"' "$answer" >/dev/null; } || return 1
  fi
  dispatch_api POST /api/v2/issues \
    "$(jq -cn --arg p "$dispatch_project" --arg t "$title" --arg s "$session" \
      '{project:$p,title:$t,force:true,spec:"A session-state proof issue.",actor:{id:$s,kind:"session"}}')" || return 1
  jq -er .key "$answer"
}

write_omp_profile() {
  local natives role url id key
  natives=$(omp_natives_dir)
  mkdir -p "$natives" "$work/home/.omp" "$work/agent"
  ln -sfT "$natives" "$work/home/.omp/natives"
  url=$model_base_url
  id=${model_id#*/}
  key="'!cat $secrets/model-key'"
  if [ -z "$needs_model" ]; then
    url=http://127.0.0.1:1
    id=rig-unreachable-model
    key=rig-unreachable-key
  fi
  {
    printf 'providers:\n  anthropic:\n'
    printf '    baseUrl: %s\n' "$url"
    printf '    auth: apiKey\n    api: anthropic-messages\n'
    printf '    apiKey: %s\n' "$key"
    printf '    models:\n'
    printf '      - {id: %s, name: %s, reasoning: true, input: [text], contextWindow: 200000, maxTokens: 8192}\n' \
      "$id" "$id"
  } >"$work/agent/models.yml"
  {
    echo 'defaultThinkingLevel: low'
    echo 'modelRoles:'
    for role in default smol slow vision plan commit tiny task advisor review oracle deep; do
      echo "  $role: anthropic/$id"
    done
  } >"$work/agent/config.yml"
}

omp_launch() {
  local label=$1
  local in=$work/$label.in out=$work/$label.out pidfile=$work/$label.pid fd
  rm -f "$in" "$pidfile"
  mkfifo "$in"
  : >"$out"
  own_session "$pidfile" \
    env -i PATH="$PATH" HOME="$work/home" TMPDIR="$work/tmp" PI_CODING_AGENT_DIR="$work/agent" LEGION_E2E_RUN="$work" \
    DISPATCH_URL="$dispatch_url" DISPATCH_TOKEN_FILE="$work/dispatch-token" \
    ENVOY_URL="http://127.0.0.1:$port_a" ENVOY_TOKEN_FILE="$work/envoy-token" \
    ENVOY_NATS_URL="$nats_url" ENVOY_HEARTBEAT_MS="$heartbeat_ms" \
    ENVOY_MACHINE_ID="$machine_id" "${nats_login_session_env[@]}" \
    "$omp_bin" --extension "$work/pi-envoy" --mode rpc \
    <"$in" >"$out" 2>"$evidence/logs/omp-$label.stderr.log" &
  exec {fd}<>"$in"
  printf -v "$3" '%s' "$fd"
  agent_pid "$pidfile" "$2"
}

rpc_answered() { [ -n "$(rpc_answer "$1" "$2")" ]; }

rpc_answer() { jq -r -R --arg id "$2" 'fromjson? | objects | select(.id == $id) | @json' "$1" | sed -n 1p; }

running() { kill -0 "$1" 2>/dev/null; }

omp_start() {
  write_omp_profile
  omp_launch omp omp_pid omp_fd
  wait_until 240 "Oh My Pi to print ready" grep -q '"type":"ready"' "$work/omp.out" ||
    refuse "Oh My Pi did not print ready$(running "$omp_pid" || printf ' and has gone'): $(tail -c 400 "$evidence/logs/omp-omp.stderr.log" 2>/dev/null)"
}

omp_stop() {
  [ -n "$omp_fd" ] || return 0
  exec {omp_fd}>&-
  omp_fd=
  stop_agent "$omp_pid"
  omp_pid=
  omp_session=
}

omp_ask() {
  local id="rig-$RANDOM-$RANDOM" extra=${2:-}
  [ -n "$extra" ] || extra='{}'
  jq -cn --arg t "$1" --arg id "$id" --argjson extra "$extra" '$extra + {type:$t,id:$id}' >&"$omp_fd"
  wait_until "${3:-240}" "Oh My Pi to answer $1" rpc_answered "$work/omp.out" "$id" || return 1
  rpc_answer "$work/omp.out" "$id"
}

omp_typed() { omp_ask prompt "$(jq -cn --arg m "$1" '{message:$m}')" "${2:-600}"; }

omp_turn() {
  local after
  after=$(($(log_count "$work/omp.out" '"type":"agent_end"') + 1))
  omp_typed "$1" "${2:-600}" || return 1
  wait_until "${2:-600}" "Oh My Pi to finish its turn" \
    log_count_at_least "$work/omp.out" '"type":"agent_end"' "$after"
}

omp_session_id() { omp_ask get_state | jq -r '.data.sessionId'; }
omp_session_file() { omp_ask get_state | jq -r '.data.sessionFile'; }

delivery_cards() {
  local count
  count=$(grep -F -e "$2" -- "$1" | grep -F -e '"custom_message"' | grep -c -F -e '"envoy-message"') ||
    count=0
  printf '%s\n' "$count"
}

stored_cards_landed() {
  [ "$(delivery_cards "$1" "mention $2")" -ge 1 ] && [ "$(delivery_cards "$1" "direct $2")" -ge 1 ]
}

agent_wakes_reported() {
  local count
  count=$(grep -F -e 'listener agent wake reported' -- "$evidence/logs/listener_a.log" |
    grep -c -F -e "\"session_id\":\"$1\"") || count=0
  printf '%s\n' "$count"
}

kept_role_card_landed() { [ "$(delivery_cards "$1" "role $2")" -ge 1 ]; }

# shellcheck disable=SC1003 # '\\' is tr's own spelling of one backslash, not an escaped quote
shows_state() {
  tr -d '\\' <"$1" | grep -q '"state"' || return 1
  tr -d '\\' <"$1" | grep -q '"last_seen"'
}

claude_start() {
  local session=$1 flag=--session-id url=$model_base_url model=$claude_model key
  [ "${2:-}" != --resume ] || flag=--resume
  if [ -n "$needs_model" ]; then
    key=$(cat "$secrets/model-key")
  else
    url=http://127.0.0.1:1
    model=rig-unreachable-model
    key=rig-unreachable-key
  fi
  rm -f "$work/claude.in" "$work/claude.pid"
  mkfifo "$work/claude.in"
  touch "$work/claude.out"
  local -a claude_settings=(PATH="$PATH" HOME="$work/home" TMPDIR="$work/tmp"
    CLAUDE_CONFIG_DIR="$work/claude-config" LEGION_E2E_RUN="$work"
    CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1 ANTHROPIC_BASE_URL="$url"
    ANTHROPIC_MODEL="$model" ANTHROPIC_API_KEY="$key"
    DISPATCH_URL="$dispatch_url" DISPATCH_TOKEN_FILE="$work/dispatch-token"
    ENVOY_URL="http://127.0.0.1:$port_a" ENVOY_TOKEN_FILE="$work/envoy-token"
    ENVOY_NATS_URL="$nats_url" ENVOY_HEARTBEAT_MS="$heartbeat_ms"
    ENVOY_MACHINE_ID="$machine_id" "${nats_login_session_env[@]}")
  read_exec_env
  (exec_with_env "${claude_settings[@]}" -- \
    setsid --fork sh -c "$record_pid_sh" record-pid "$work/claude.pid" \
    "$claude_bin" -p --input-format stream-json --output-format stream-json --verbose \
    --permission-mode bypassPermissions --strict-mcp-config --mcp-config "$work/claude-mcp.json" \
    --plugin-dir "$work/claude-envoy" --plugin-dir "$work/claude-envoy/legion/roles/implementer/legion" \
    --plugin-dir "$work/claude-envoy/legion/roles/implementer/superpowers" \
    --plugin-dir "$work/claude-envoy/legion/roles/implementer/compound-engineering" "$flag" "$session") \
    <"$work/claude.in" >>"$work/claude.out" 2>>"$evidence/logs/claude.stderr.log" &
  exec {claude_fd}<>"$work/claude.in"
  agent_pid "$work/claude.pid" claude_pid
}

claude_snapshot_shows_state() {
  cp -f "$work/claude.out" "$evidence/answers/$check.claude.out"
  shows_state "$evidence/answers/$check.claude.out"
}

claude_turn() {
  local after
  after=$(($(log_count "$work/claude.out" '"type":"result"') + 1))
  jq -cn --arg t "$1" '{type:"user",message:{role:"user",content:[{type:"text",text:$t}]}}' >&"$claude_fd"
  wait_until "${2:-600}" "Claude Code to finish its turn" \
    log_count_at_least "$work/claude.out" '"type":"result"' "$after"
}

claude_stop() {
  [ -n "$claude_fd" ] || return 0
  exec {claude_fd}>&-
  claude_fd=
  stop_agent "$claude_pid"
  claude_pid=
}

check_stalled_session_reads_unresponsive() {
  local before stalled
  omp_start || return 1
  omp_session=$(omp_session_id) || refuse "Oh My Pi named no session id" || return 1
  wait_until 180 "the Oh My Pi session to register live" state_is "$port_a" "$omp_session" '' live || return 1
  before=$(last_seen "$port_a" "$omp_session") ||
    refuse "no last_seen for $omp_session while it is live" || return 1
  kill -STOP "$omp_pid" || refuse "could not stop the Oh My Pi process" || return 1
  note "SIGSTOPped Oh My Pi (pid $omp_pid); its last registration was $before"
  wait_until 180 "the stalled session to read unresponsive" \
    state_is "$port_a" "$omp_session" unresponsive unresponsive || return 1
  stalled=$(last_seen "$port_a" "$omp_session")
  [ "$stalled" -ge "$before" ] ||
    refuse "the stalled session's last_seen moved backwards: $stalled, was $before" || return 1
  [ "$(date +%s%3N)" -gt "$((stalled + 30000))" ] ||
    refuse "it read unresponsive while its last registration $stalled was still inside the ${live_window} live window" || return 1
  ! listed "$port_a" "$omp_session" ||
    refuse "GET /v1/sessions lists the stalled session without include=unresponsive" || return 1
  ! api "$port_a" GET "/v1/registry/$omp_session" ||
    refuse "GET /v1/registry/<id> without include answered 200 for a stalled session" || return 1
  [ "$api_status" = 404 ] ||
    refuse "GET /v1/registry/<id> without include answered $api_status, not the 404 that names no live session" || return 1
  jq -e --arg s "$omp_session" '.error | startswith("no live session " + $s)' "$answer" >/dev/null ||
    refuse "the 404 body no longer begins 'no live session <id>': $(head -c 200 "$answer")" || return 1
  jq -e --arg l "$stalled" '.state == "unresponsive" and (.last_seen | tostring) == $l' "$answer" >/dev/null ||
    refuse "the 404 carries no unresponsive state beside last_seen $stalled: $(head -c 200 "$answer")" || return 1
  listed "$port_a" "$omp_session" unresponsive ||
    refuse "GET /v1/sessions?include=unresponsive does not list the stalled session" || return 1
  jq -e --arg s "$omp_session" --arg l "$stalled" \
    'map(select(.session_id == $s))[0] | .state == "unresponsive" and (.last_seen | tostring) == $l' "$answer" >/dev/null ||
    refuse "the listed row carries no unresponsive state beside last_seen $stalled" || return 1
  { session_state "$port_a" "$omp_session" unresponsive && [ "$state" = unresponsive ]; } ||
    refuse "GET /v1/registry/<id>?include=unresponsive did not answer state unresponsive" || return 1
  state_is "$port_b" "$omp_session" unresponsive unresponsive ||
    refuse "listener B reads the stalled session '$state', not unresponsive" || return 1
  [ "$(last_seen "$port_b" "$omp_session")" = "$stalled" ] ||
    refuse "listener B names another last_seen than listener A for the stalled session" || return 1
  stop_pid "$listener_b_pid"
  start_listener listener_b listener_b_keeper
  wait_until 60 "listener B to serve again" serving "$port_b" || return 1
  wait_until 60 "the restarted listener to read the stalled session unresponsive" \
    state_is "$port_b" "$omp_session" unresponsive unresponsive || return 1
  [ "$(last_seen "$port_b" "$omp_session")" = "$stalled" ] ||
    refuse "the restarted listener names another last_seen for the stalled session" || return 1
  note "stalled since $stalled: unresponsive on both listeners, and across listener B's restart"
  kill -CONT "$omp_pid" || refuse "could not continue the Oh My Pi process" || return 1
  wait_until 180 "the continued session to read live again" state_is "$port_a" "$omp_session" '' live || return 1
  wait_until 60 "listener B to read it live again" state_is "$port_b" "$omp_session" '' live || return 1
  [ "$(last_seen "$port_a" "$omp_session")" -gt "$stalled" ] ||
    refuse "the continued session's last_seen did not move past $stalled" || return 1
  note "SIGCONT returned it to live on both listeners"
}

check_bus_outage_keeps_claims() {
  local issue first second role=ess-outage-$$ outage=180 claimed_at record
  first=ses_ess_outage_first_$$
  second=ses_ess_outage_second_$$
  registered "$first" "notifications.agent.$first" || return 1
  registered "$second" "notifications.agent.$second" || return 1
  api "$port_a" POST /v1/roles/set "$(jq -cn --arg s "$first" --arg r "$role" '{session_id:$s,role:$r}')" ||
    refuse "the role claim was refused: $(head -c 200 "$answer")" || return 1
  issue=$(make_issue "$second" "Bus outage keeps the claims") ||
    refuse "could not create the proof's issue in Dispatch" || return 1
  dispatch_cli "$second" claim --issue "$issue" >"$evidence/answers/$check.claim.txt" 2>&1 ||
    refuse "the issue claim was refused: $(head -c 300 "$evidence/answers/$check.claim.txt")" || return 1
  claimed_at=$(role_record "$role" | jq -r '.claimed_at')
  wait_until 180 "both sessions to read unresponsive" state_is "$port_a" "$first" unresponsive unresponsive || return 1
  state_is "$port_a" "$second" unresponsive unresponsive ||
    refuse "the second session did not reach unresponsive before the outage" || return 1
  stop_pid "$natsd_pid"
  natsd_pid=
  note "stopped NATS for ${outage}s with both sessions stalled and both claims held"
  sleep "$outage"
  restart_natsd || return 1
  wait_until 180 "listener A to serve again after the outage" serving "$port_a" || return 1
  wait_until 180 "the first session to read unresponsive after the outage" \
    state_is "$port_a" "$first" unresponsive unresponsive || return 1
  state_is "$port_a" "$second" unresponsive unresponsive ||
    refuse "the second session reads '$state' after the outage, not unresponsive" || return 1
  ! api "$port_a" GET "/v1/roles/$role" ||
    refuse "the role lookup after the outage answered 200, not the lapsed-holder 404" || return 1
  [ "$api_status" = 404 ] ||
    refuse "the role lookup after the outage answered $api_status: $(head -c 200 "$answer")" || return 1
  jq -e --arg s "$first" '.holder == $s and .holder_state == "unresponsive" and .claim_released == false' "$answer" >/dev/null ||
    refuse "the role's claim did not survive the outage with its holder: $(head -c 300 "$answer")" || return 1
  record=$(role_record "$role")
  [ "$(jq -r '.holder_session_id' <<<"$record")" = "$first" ] ||
    refuse "envoy_roles names $(jq -r '.holder_session_id' <<<"$record") after the outage, not $first" || return 1
  [ "$(jq -r '.claimed_at' <<<"$record")" = "$claimed_at" ] ||
    refuse "the role's claimed_at moved across the outage: $(jq -r '.claimed_at' <<<"$record"), was $claimed_at" || return 1
  wait_until "$((dispatch_live_window + 60))" "Dispatch to read the issue claim's holder unresponsive after the outage" \
    issue_holder_state_is "$issue" unresponsive || return 1
  jq -e --arg s "$second" '.claim.actor.id == $s' "$answer" >/dev/null ||
    refuse "the issue claim did not survive the outage with its holder: $(jq -c '.claim' "$answer")" || return 1
  note "after a ${outage}s bus outage both sessions are unresponsive and keep the role claim and the issue claim"
}

check_send_to_stalled_session_is_stored() {
  local target=ses_ess_send_target_$$
  registered "$target" "notifications.agent.$target" || return 1
  wait_until 180 "the target to read unresponsive" state_is "$port_a" "$target" unresponsive unresponsive || return 1
  api "$port_a" POST /v1/messages/send \
    "$(jq -cn --arg t "$target" '{source:"agent",source_session:"ess-sender",target_session:$t,message:"A stored message for a stalled session."}')" ||
    refuse "the send to an unresponsive self-subscribed session answered $api_status, not 200: $(head -c 300 "$answer")" || return 1
  jq -e --arg t "$target" '.recipient == $t and .recipient_state == "unresponsive" and (.last_seen | numbers)' "$answer" >/dev/null ||
    refuse "the accepted send does not name the recipient's unresponsive state and its last_seen: $(head -c 300 "$answer")" || return 1
  note "the send was accepted with recipient_state unresponsive and last_seen $(jq -r .last_seen "$answer")"
}

check_stored_deliveries_arrive_once() {
  local role=ess-stored-$$ issue marker transcript mention direct published record claimed_at
  [ -n "$omp_pid" ] || omp_start || return 1
  [ -n "$omp_session" ] || omp_session=$(omp_session_id)
  wait_until 180 "the Oh My Pi session to be live" state_is "$port_a" "$omp_session" '' live || return 1
  transcript=$(omp_session_file) || refuse "Oh My Pi named no session file" || return 1
  api "$port_a" POST /v1/roles/set "$(jq -cn --arg s "$omp_session" --arg r "$role" '{session_id:$s,role:$r}')" ||
    refuse "the session could not take the role $role: $(head -c 200 "$answer")" || return 1
  issue=$(make_issue "$omp_session" "Stored deliveries arrive once") ||
    refuse "could not create the proof's issue" || return 1
  dispatch_cli "$omp_session" claim --issue "$issue" >"$evidence/answers/$check.claim.txt" 2>&1 ||
    refuse "the session could not claim $issue" || return 1
  record=$(role_record "$role")
  claimed_at=$(jq -r '.claimed_at' <<<"$record")
  marker=ess-stored-$RANDOM$RANDOM
  kill -STOP "$omp_pid" || refuse "could not stop Oh My Pi" || return 1
  wait_until 180 "the session to read unresponsive" state_is "$port_a" "$omp_session" unresponsive unresponsive || return 1
  dispatch_api POST "/api/v1/issues/$issue/comments" \
    "$(jq -cn --arg s "$omp_session" --arg m "$marker" \
      '{body:("mention " + $m),mentions:[{target:("session:" + $s)}],delivery:"steer",
        actor:{id:"ess-peer",kind:"session"}}')" ||
    refuse "the mention was refused $api_status: $(head -c 300 "$answer")" || return 1
  api "$port_a" POST /v1/messages/send \
    "$(jq -cn --arg t "$omp_session" --arg m "$marker" \
      '{source:"agent",source_session:"ess-peer",target_session:$t,message:("direct " + $m)}')" ||
    refuse "the direct message to the stalled session was refused $api_status: $(head -c 300 "$answer")" || return 1
  ! api "$port_a" POST /v1/messages/publish \
    "$(jq -cn --arg r "$role" --arg m "$marker" '{topic:("notifications.role." + $r),source:"agent",source_session:"ess-peer",message:("role " + $m)}')" ||
    refuse "the publish onto the role route of an unresponsive holder answered 200, as if that holder had taken it" || return 1
  [ "$api_status" = 202 ] ||
    refuse "the role publish answered $api_status, not 202 kept: $(head -c 300 "$answer")" || return 1
  jq -e --arg h "$omp_session" \
    '.kept == true and .kept_reason == "holder_lapsed" and .holder == $h and .holder_state == "unresponsive" and (.kept_until | numbers)' \
    "$answer" >/dev/null ||
    refuse "the role publish's 202 does not keep it for the unresponsive holder by name with a kept_until: $(head -c 300 "$answer")" || return 1
  record=$(role_record "$role")
  [ "$(jq -r '.holder_session_id' <<<"$record")" = "$omp_session" ] ||
    refuse "envoy_roles names $(jq -r '.holder_session_id' <<<"$record") after the kept publish, not $omp_session" || return 1
  [ "$(jq -r '.claimed_at' <<<"$record")" = "$claimed_at" ] ||
    refuse "the role's claimed_at moved at the kept publish: $(jq -r '.claimed_at' <<<"$record"), was $claimed_at" || return 1
  kill -CONT "$omp_pid" || refuse "could not continue Oh My Pi" || return 1
  wait_until 180 "the session to be live again" state_is "$port_a" "$omp_session" '' live || return 1
  wait_until 600 "the stored deliveries to reach the session's transcript" \
    stored_cards_landed "$transcript" "$marker" || return 1
  wait_until 60 "the registration that made the session live again to hand it the kept role copy" \
    kept_role_card_landed "$transcript" "$marker" || return 1
  sleep 30
  cp -f "$transcript" "$evidence/answers/$check.transcript.jsonl"
  mention=$(delivery_cards "$transcript" "mention $marker")
  direct=$(delivery_cards "$transcript" "direct $marker")
  published=$(delivery_cards "$transcript" "role $marker")
  { [ "$mention" -eq 1 ] && [ "$direct" -eq 1 ]; } ||
    refuse "the session's transcript holds $mention delivery cards for the mention naming $marker and $direct for the direct message; each stored delivery arrives exactly once" || return 1
  [ "$published" -eq 1 ] ||
    refuse "the transcript holds $published delivery cards for the role publish naming $marker, which the listener kept for its unresponsive holder; the kept copy arrives exactly once" || return 1
  [ "$(agent_wakes_reported "$omp_session")" -eq 0 ] ||
    refuse "the listener's log reports a wake for $omp_session, which has a record, for a stored message" || return 1
  [ ! -s "$work/exceptions.jsonl" ] ||
    refuse "an exception landed on notifications.envoy.exceptions.*: $(head -c 200 "$work/exceptions.jsonl")" || return 1
  note "the mention and the direct message each arrived once after SIGCONT; the role publish was kept 202 for the unresponsive holder with the claim standing, and the registration that made the holder live again handed it over once"
}


watch_role_forwards() {
  : >"$work/role-forwards.jsonl"
  # shellcheck disable=SC2016 # the bun program is passed verbatim; ${…} inside it is JavaScript's
  (cd "$root/scripts" && ESS_NATS_URL=$nats_url ESS_NATS_SEED=$nats_login_seed ESS_SUBJECT="notifications.agent.$1" \
    ESS_OUT=$work/role-forwards.jsonl exec bun -e '
    import { appendFileSync, readFileSync } from "node:fs";
    import { connect, nkeyAuthenticator } from "@nats-io/transport-node";
    const nc = await connect({
      servers: process.env.ESS_NATS_URL,
      authenticator: nkeyAuthenticator(readFileSync(process.env.ESS_NATS_SEED)),
    });
    const subscription = nc.subscribe(process.env.ESS_SUBJECT);
    await nc.flush();
    console.log(`subscribed ${process.env.ESS_SUBJECT}`);
    const decoder = new TextDecoder();
    for await (const message of subscription) {
      appendFileSync(process.env.ESS_OUT, `${decoder.decode(message.data).replace(/\s+/g, " ")}\n`);
    }
  ') >>"$evidence/logs/role-forwards.log" 2>&1 &
  role_forwards_pid=$!
  record_start "$role_forwards_pid" || true
  wait_until 60 "the watcher of notifications.agent.$1 to subscribe" \
    grep -q "subscribed notifications.agent.$1" "$evidence/logs/role-forwards.log"
}

role_forwards() {
  local count
  count=$(grep -F -e "$1" -- "$work/role-forwards.jsonl" | grep -c -F -e 'envoy.role.forward.') || count=0
  printf '%s\n' "$count"
}

role_forwards_at_least() { [ "$(role_forwards "$1")" -ge "$2" ]; }

outbox_event() {
  psql_env pg_dsn -X -At -q -v ON_ERROR_STOP=1 -c "\\connect \"$database\"" -c \
    "select $3 from event_delivery where issue_key = '$1' and type = 'comment.created'
       and actor ->> 'kind' = 'user' and payload::text like '%$2%'"
}

outbox_event_is() { [ "$(outbox_event "$1" "$2" "$3")" = "$4" ]; }

check_role_route_reaches_its_holder() {
  local role=ess-roleroute-$$ issue marker reached record claimed_at live held resumed attempts
  local event_id held_lines failed_lines
  [ -n "$omp_pid" ] || omp_start || return 1
  [ -n "$omp_session" ] || omp_session=$(omp_session_id)
  wait_until 180 "the Oh My Pi session to be live" state_is "$port_a" "$omp_session" '' live || return 1
  api "$port_a" POST /v1/roles/set "$(jq -cn --arg s "$omp_session" --arg r "$role" '{session_id:$s,role:$r}')" ||
    refuse "the session could not take the role $role: $(head -c 200 "$answer")" || return 1
  issue=$(make_issue "$omp_session" "A role route reaches its holder") ||
    refuse "could not create the proof's issue" || return 1
  dispatch_api PATCH "/api/v2/issues/$issue" \
    "$(jq -cn --arg s "$omp_session" --arg r "$role" '{route:("role:" + $r),actor:{id:$s,kind:"session"}}')" ||
    refuse "routing $issue to role:$role answered $api_status: $(head -c 300 "$answer")" || return 1
  watch_role_forwards "$omp_session" || return 1
  reached="(published_at is not null)::text || ' ' || (published_destinations && array['notifications.role.$role', 'notifications.role._.$role'])::text"
  marker=ess-roleroute-$RANDOM$RANDOM
  note "$issue is routed to role:$role, whose holder is the live $omp_session"
  dispatch_person POST "/api/v1/issues/$issue/comments" \
    "$(jq -cn --arg m "live $marker" '{body:$m}')" ||
    refuse "the person's comment on the routed issue answered $api_status: $(head -c 300 "$answer")" || return 1
  wait_until 180 "the role forward to reach the live holder" role_forwards_at_least "live $marker" 1 || return 1
  sleep 20
  live=$(role_forwards "live $marker")
  cp -f "$work/role-forwards.jsonl" "$evidence/answers/$check.forwards.jsonl"
  [ "$live" -eq 1 ] ||
    refuse "the live holder's agent subject carries $live role forwards naming 'live $marker'; a role-routed event reaches its holder exactly once" || return 1
  wait_until 60 "the event forwarded to the live holder to be published" \
    outbox_event_is "$issue" "live $marker" "$reached" 'true true' || return 1
  note "with the holder live, the person's comment was forwarded once to notifications.agent.$omp_session"
  record=$(role_record "$role")
  claimed_at=$(jq -r '.claimed_at' <<<"$record")
  kill -STOP "$omp_pid" || refuse "could not stop Oh My Pi" || return 1
  wait_until 180 "the holder to read unresponsive" \
    state_is "$port_a" "$omp_session" unresponsive unresponsive || return 1
  dispatch_person POST "/api/v1/issues/$issue/comments" \
    "$(jq -cn --arg m "stalled $marker" '{body:$m}')" ||
    refuse "the person's comment for the stalled holder answered $api_status: $(head -c 300 "$answer")" || return 1
  wait_until 180 "Dispatch to hold the event for the unresponsive holder" \
    outbox_event_is "$issue" "stalled $marker" "(coalesce(publish_error, '') like '%is unresponsive%')::text" true || return 1
  sleep 30
  held=$(role_forwards "stalled $marker")
  cp -f "$work/role-forwards.jsonl" "$evidence/answers/$check.forwards.jsonl"
  [ "$held" -eq 0 ] ||
    refuse "$held role forwards naming 'stalled $marker' landed on the stalled holder's agent subject; an event whose role holder is unresponsive is held, not pushed at it" || return 1
  outbox_event_is "$issue" "stalled $marker" "$reached" 'false false' ||
    refuse "the held event reads published and role-route-reached '$(outbox_event "$issue" "stalled $marker" "$reached")', not 'false false': $(outbox_event "$issue" "stalled $marker" "coalesce(publish_error, 'no error')")" || return 1
  note "the held event's reason is $(outbox_event "$issue" "stalled $marker" "coalesce(publish_error, 'none')")"
  record=$(role_record "$role")
  [ "$(jq -r '.holder_session_id' <<<"$record")" = "$omp_session" ] ||
    refuse "envoy_roles names $(jq -r '.holder_session_id' <<<"$record") while its holder's event waits, not $omp_session" || return 1
  [ "$(jq -r '.claimed_at' <<<"$record")" = "$claimed_at" ] ||
    refuse "the role's claimed_at moved while its holder was stalled: $(jq -r '.claimed_at' <<<"$record"), was $claimed_at" || return 1
  role_reason_is "$port_a" "$role" holder_lapsed ||
    refuse "the role lookup for the stalled holder answered $(head -c 200 "$answer")" || return 1
  jq -e --arg h "$omp_session" '.holder == $h and .holder_state == "unresponsive" and .claim_released == false' "$answer" >/dev/null ||
    refuse "the role lookup does not name the stalled holder, its state and its kept claim: $(head -c 300 "$answer")" || return 1
  kill -CONT "$omp_pid" || refuse "could not continue Oh My Pi" || return 1
  wait_until 180 "the holder to be live again" state_is "$port_a" "$omp_session" '' live || return 1
  wait_until 900 "the held event to be forwarded once the holder answers again" \
    role_forwards_at_least "stalled $marker" 1 || return 1
  sleep 30
  resumed=$(role_forwards "stalled $marker")
  cp -f "$work/role-forwards.jsonl" "$evidence/answers/$check.forwards.jsonl"
  [ "$resumed" -eq 1 ] ||
    refuse "$resumed role forwards naming 'stalled $marker' arrived after SIGCONT; a held event is forwarded exactly once" || return 1
  outbox_event_is "$issue" "stalled $marker" "$reached" 'true true' ||
    refuse "after SIGCONT the event reads published and role-route-reached '$(outbox_event "$issue" "stalled $marker" "$reached")', not 'true true'" || return 1
  attempts=$(outbox_event "$issue" "stalled $marker" attempt_count)
  [ "$attempts" -lt 10 ] ||
    refuse "the held event was tried $attempts times, the dead-letter threshold the outbox gives an event up at" || return 1
  [ "$(agent_wakes_reported "$omp_session")" -eq 0 ] ||
    refuse "the listener's log reports a wake for $omp_session, which has a record, for a held role forward" || return 1
  event_id=$(outbox_event "$issue" "stalled $marker" id)
  [ -n "$event_id" ] ||
    refuse "Dispatch's database names no event for 'stalled $marker'" || return 1
  held_lines=$(dispatch_log_lines "$evidence/logs/dispatch.log" "dispatch outbox: event waits for its role's holder" \
    "event_id=$event_id" "holder=$omp_session" holder_state=unresponsive) ||
    refuse "Dispatch's log could not be read: $evidence/logs/dispatch.log" || return 1
  [ -n "$held_lines" ] ||
    refuse "Dispatch's log does not say event $event_id waited for its unresponsive holder: $(dispatch_log_lines "$evidence/logs/dispatch.log" "dispatch outbox: event waits for its role's holder" "event_id=$event_id" | head -c 300)" || return 1
  failed_lines=$(dispatch_log_level_lines "$evidence/logs/dispatch.log" ERROR "event_id=$event_id") ||
    refuse "Dispatch's log could not be read: $evidence/logs/dispatch.log" || return 1
  [ -z "$failed_lines" ] ||
    refuse "Dispatch's log reports the held event as a failure: $(head -c 200 <<<"$failed_lines")" || return 1
  [ ! -s "$work/exceptions.jsonl" ] ||
    refuse "an exception landed on notifications.envoy.exceptions.*: $(head -c 200 "$work/exceptions.jsonl")" || return 1
  note "held through the stall over $attempts attempts, the role forward arrived once after SIGCONT with the claim untouched"
}

check_role_claim_survives_lookups() {
  local role=ess-lookup-$$ holder=ses_ess_lookup_holder_$$ heir=ses_ess_lookup_heir_$$
  local second=ses_ess_lookup_second_$$ i before after
  registered "$holder" "notifications.agent.$holder" "notifications.role.$role" || return 1
  api "$port_a" POST /v1/roles/set "$(jq -cn --arg s "$holder" --arg r "$role" '{session_id:$s,role:$r}')" ||
    refuse "the role claim was refused: $(head -c 200 "$answer")" || return 1
  before=$(role_record "$role")
  [ -n "$before" ] || refuse "envoy_roles holds no claim for $role after it was set" || return 1
  wait_until 180 "the holder to read unresponsive" state_is "$port_a" "$holder" unresponsive unresponsive || return 1
  for i in 1 2 3 4 5; do
    ! api "$port_a" GET "/v1/roles/$role" ||
      refuse "lookup $i answered 200 for a holder that has stopped answering" || return 1
    [ "$api_status" = 404 ] ||
      refuse "lookup $i answered $api_status: $(head -c 200 "$answer")" || return 1
    jq -e --arg h "$holder" \
      '.reason == "holder_lapsed" and .holder == $h and .holder_state == "unresponsive" and (.last_seen | numbers) and .claim_released == false' \
      "$answer" >/dev/null ||
      refuse "lookup $i does not name the holder, its unresponsive state, its last_seen and claim_released false: $(head -c 300 "$answer")" || return 1
  done
  ! api "$port_a" POST /v1/messages/publish \
    "$(jq -cn --arg r "$role" '{topic:("notifications.role." + $r),source:"agent",source_session:"ess-peer",message:"a publish onto a lapsed holder'\''s role"}')" ||
    refuse "the publish onto a lapsed holder's role answered 200, as if that holder had taken it" || return 1
  [ "$api_status" = 202 ] ||
    refuse "the publish answered $api_status, not 202 kept: $(head -c 200 "$answer")" || return 1
  jq -e --arg h "$holder" \
    '.kept == true and .kept_reason == "holder_lapsed" and .holder == $h and .holder_state == "unresponsive" and (.kept_until | numbers)' \
    "$answer" >/dev/null ||
    refuse "the publish's 202 does not keep it for the lapsed holder by name with a kept_until: $(head -c 300 "$answer")" || return 1
  [ "$(jq -r '.holder_session_id' <<<"$(role_record "$role")")" = "$holder" ] ||
    refuse "envoy_roles no longer names $holder after the kept publish" || return 1
  nats_publish "notifications.role.$role" "a direct publish onto a lapsed holder's role" \
    >"$evidence/logs/nats-publish.log" 2>&1 ||
    refuse "the direct nats publish on notifications.role.$role failed; see $evidence/logs/nats-publish.log" || return 1
  sleep "$((2 * ${role_reap_interval%s}))"
  after=$(role_record "$role")
  [ "$(jq -r '.holder_session_id' <<<"$after")" = "$holder" ] ||
    refuse "envoy_roles names $(jq -r '.holder_session_id' <<<"$after") after a reaper pass, not $holder" || return 1
  [ "$(jq -r '.claimed_at' <<<"$after")" = "$(jq -r '.claimed_at' <<<"$before")" ] ||
    refuse "the claim's claimed_at moved: $after, was $before" || return 1
  note "five lookups, a kept publish, a direct nats publish and a reaper pass left $role with $holder, claimed_at unchanged"
  registered "$heir" "notifications.agent.$heir" || return 1
  api "$port_a" POST /v1/roles/set \
    "$(jq -cn --arg s "$heir" --arg r "$role" --arg p "$holder" '{session_id:$s,role:$r,soft:true,previous_session_id:$p}')" ||
    refuse "a soft claim naming the stalled predecessor was refused $api_status: $(head -c 300 "$answer")" || return 1
  [ "$(jq -r '.holder_session_id' <<<"$(role_record "$role")")" = "$heir" ] ||
    refuse "the soft claim naming a predecessor did not take the role" || return 1
  wait_until 180 "the heir to read unresponsive" state_is "$port_a" "$heir" unresponsive unresponsive || return 1
  registered "$second" "notifications.agent.$second" || return 1
  api "$port_a" POST /v1/roles/set \
    "$(jq -cn --arg s "$second" --arg r "$role" '{session_id:$s,role:$r,soft:true}')" ||
    refuse "a soft claim with no named predecessor was refused for a holder past the live window: $(head -c 300 "$answer")" || return 1
  [ "$(jq -r '.holder_session_id' <<<"$(role_record "$role")")" = "$second" ] ||
    refuse "the soft claim with no named predecessor did not take the role" || return 1
  note "a soft claim took the role, with and without a named predecessor"
}

check_issue_claim_refuses_the_stalled_holder() {
  local issue holder=ses_ess_issue_holder_$$ other=ses_ess_issue_other_$$ out=$evidence/answers/$check
  registered "$holder" "notifications.agent.$holder" || return 1
  issue=$(make_issue "$holder" "An issue claim a stalled holder keeps") ||
    refuse "could not create the proof's issue" || return 1
  dispatch_cli "$holder" claim --issue "$issue" >"$out.claim.txt" 2>&1 ||
    refuse "the holder could not claim $issue: $(head -c 300 "$out.claim.txt")" || return 1
  wait_until "$((dispatch_live_window + 60))" "Dispatch to read the holder unresponsive" \
    issue_holder_state_is "$issue" unresponsive || return 1
  ! dispatch_cli "$other" claim --issue "$issue" >"$out.take.txt" 2>&1 ||
    refuse "another session took the claim of an unresponsive holder: $(head -c 300 "$out.take.txt")" || return 1
  grep -q 'unresponsive since' "$out.take.txt" ||
    refuse "the refused take does not say since when the holder is unresponsive: $(head -c 300 "$out.take.txt")" || return 1
  grep -q 'not gone' "$out.take.txt" ||
    refuse "the refused take does not say the holder is not gone: $(head -c 300 "$out.take.txt")" || return 1
  ! dispatch_cli "$other" claim --issue "$issue" --release >"$out.release.txt" 2>&1 ||
    refuse "another session released the claim of an unresponsive holder: $(head -c 300 "$out.release.txt")" || return 1
  grep -q 'unresponsive since' "$out.release.txt" ||
    refuse "the refused release does not name the holder's state and since when: $(head -c 300 "$out.release.txt")" || return 1
  dispatch_cli "$other" read --issue "$issue" >"$out.read.txt" 2>&1 ||
    refuse "dispatch read --issue failed: $(head -c 300 "$out.read.txt")" || return 1
  grep -q 'unresponsive since' "$out.read.txt" ||
    refuse "dispatch read --issue does not print 'unresponsive since <t>': $(grep -i claim "$out.read.txt" | head -c 300)" || return 1
  grep -q 'takeable at' "$out.read.txt" ||
    refuse "dispatch read --issue names no takeable time beside the claim: $(grep -i claim "$out.read.txt" | head -c 300)" || return 1
  note "$(grep -m1 'unresponsive since' "$out.read.txt")"
}

check_gone_only_past_the_horizon() {
  local role=ess-kill-$$ victim victim_pid victim_fd killed_at before_new topic boundary
  write_omp_profile
  omp_launch victim victim_pid victim_fd
  wait_until 240 "the victim session to print ready" grep -q '"type":"ready"' "$work/victim.out" || return 1
  printf '%s\n' '{"type":"get_state","id":"victim"}' >&"$victim_fd"
  wait_until 60 "the victim session to answer get_state" rpc_answered "$work/victim.out" victim || return 1
  victim=$(rpc_answer "$work/victim.out" victim | jq -r '.data.sessionId')
  [ -n "$victim" ] || refuse "the victim session named no id" || return 1
  wait_until 180 "the victim session to register live" state_is "$port_a" "$victim" '' live || return 1
  api "$port_a" POST /v1/roles/set "$(jq -cn --arg s "$victim" --arg r "$role" '{session_id:$s,role:$r}')" ||
    refuse "the victim could not take the role $role" || return 1
  rm -f "$work/shortlistener.port"
  local -a short_settings=(PATH="$PATH" HOME=/nonexistent LEGION_E2E_RUN="$work"
    ENVOY_API_TOKEN="$(cat "$work/envoy-token")"
    ENVOY_MACHINE_ID="$machine_id-short" ENVOY_LISTEN_HOST=127.0.0.1
    NATS_SERVICE_TOKEN_FILE="$(nats_login_listener_token "$machine_id-short")"
    NATS_URLS="$nats_url" ENVOY_SESSION_LIVE_WINDOW=30s ENVOY_SESSION_GONE_HORIZON=90s
    ENVOY_SESSION_REAP_INTERVAL=10s ENVOY_ROLE_CLAIM_REAP_INTERVAL=10s)
  setting_flags "${short_settings[@]}"
  start_held shortlistener short_port ENVOY_LISTEN_FD "${setting_flags[@]}" -- \
    "$work/bin/envoy-listener"
  await_start shortlistener "$shortlistener_pid" 60 "the short-horizon listener to serve" serving "$short_port"
  exec {victim_fd}>&-
  kill -KILL "$victim_pid" || refuse "could not kill the victim session" || return 1
  killed_at=$(date +%s)
  boundary=0
  gone_horizon_boundary "$victim" "$role" "$killed_at" || boundary=$?
  stop_pid "$shortlistener_pid"
  shortlistener_pid=
  [ "$boundary" -eq 0 ] || return 1
  topic=notifications.team.ess-$$.all
  claude_session=$(python3 -c 'import uuid; print(uuid.uuid4())')
  claude_start "$claude_session"
  claude_turn "Call the envoy_subscribe tool for the topic $topic, then reply with the word SUBSCRIBED." || return 1
  wait_until 240 "the Claude Code session to register" state_is "$port_a" "$claude_session" '' live || return 1
  topics_hold "$port_a" "$claude_session" "$topic" ||
    refuse "the Claude Code session holds no subscribed topic to lose and get back: $(jq -c '.topics' "$answer")" || return 1
  claude_turn "/clear" || return 1
  wait_until 120 "the cleared session id to be gone" state_is "$port_a" "$claude_session" unresponsive gone || return 1
  claude_stop
  claude_start "$claude_session" --resume
  claude_turn "Reply with the single word RESUMED." || return 1
  wait_until 240 "the resumed session to get its topics back" topics_hold "$port_a" "$claude_session" "$topic" || return 1
  note "/clear left the old id gone at once, and claude --resume brought its topics back"
  [ -n "$omp_pid" ] || omp_start || return 1
  before_new=$(omp_session_id)
  omp_ask new_session >/dev/null || refuse "new_session was refused" || return 1
  wait_until 120 "the session new_session left to be gone" state_is "$port_a" "$before_new" unresponsive gone || return 1
  omp_session=$(omp_session_id)
  note "new_session left $before_new gone at once and registered $omp_session"
}

gone_horizon_boundary() {
  local victim=$1 role=$2 killed_at=$3 victim_last_seen horizon_elapsed gone_at
  wait_until 120 "the killed session to read unresponsive" \
    state_is "$short_port" "$victim" unresponsive unresponsive || return 1
  victim_last_seen=$(last_seen "$short_port" "$victim") ||
    refuse "the unresponsive killed session names no last registration to measure its horizon from" || return 1
  role_reason_is "$short_port" "$role" holder_lapsed ||
    refuse "the role lookup for the killed-but-unresponsive holder answered $(head -c 200 "$answer")" || return 1
  jq -e --arg v "$victim" '.holder == $v and .claim_released == false' "$answer" >/dev/null ||
    refuse "the killed session lost its role claim while it was only unresponsive" || return 1
  wait_until 300 "the killed session to reach gone past its 90s horizon" \
    state_is "$short_port" "$victim" unresponsive gone || return 1
  gone_at=$(date +%s)
  measured_kill_latency=$((gone_at - killed_at))
  horizon_elapsed=$((gone_at - victim_last_seen / 1000))
  note "SIGKILL-to-gone latency: ${measured_kill_latency}s, and ${horizon_elapsed}s after the session's last registration (gone horizon 90s, a reaper pass every 10s)"
  [ "$horizon_elapsed" -ge 90 ] ||
    refuse "the killed session read gone ${horizon_elapsed}s after its last registration, inside its own 90s horizon" || return 1
  wait_until 120 "the role reaper to release the gone holder's claim" \
    role_reason_is "$short_port" "$role" unclaimed || return 1
  note "the role claim was released only once its holder was gone"
}

check_every_plugin_shows_the_state() {
  local peer=ses_ess_peer_$$ transcript ask
  ask="Call the envoy_sessions tool, then reply with the raw JSON row it gave for the session $peer and nothing else."
  registered "$peer" "notifications.agent.$peer" || return 1
  wait_until 180 "the peer to read unresponsive" state_is "$port_a" "$peer" unresponsive unresponsive || return 1
  [ -n "$omp_pid" ] || omp_start || return 1
  omp_turn "$ask" >"$evidence/answers/$check.omp.json" ||
    refuse "Oh My Pi would not answer the envoy_sessions turn" || return 1
  transcript=$(omp_session_file)
  cp -f "$transcript" "$evidence/answers/$check.transcript.jsonl"
  shows_state "$transcript" ||
    refuse "Oh My Pi's transcript shows no state and last_seen from envoy_sessions" || return 1
  grep -q "$peer" "$transcript" ||
    refuse "Oh My Pi's envoy_sessions answer does not name the unresponsive peer $peer" || return 1
  if [ -z "$claude_pid" ]; then
    claude_session=$(python3 -c 'import uuid; print(uuid.uuid4())')
    claude_start "$claude_session"
  fi
  claude_turn "$ask" || return 1
  if ! wait_until 120 "Claude Code's answer to carry the session's state" claude_snapshot_shows_state; then
    claude_turn "Call the envoy_sessions tool again for $peer and reply with its answer's state and last_seen fields verbatim, as JSON." || return 1
    wait_until 180 "Claude Code's second answer to carry the session's state" claude_snapshot_shows_state ||
      refuse "Claude Code's envoy_sessions answer shows no state and last_seen" || return 1
  fi
  grep -q "$peer" "$evidence/answers/$check.claude.out" ||
    refuse "Claude Code's envoy_sessions answer does not name the unresponsive peer $peer" || return 1
  note "both hosts showed the peer's state and its last_seen"
}

check_max_age_change_reaches_both_listeners() {
  local late=ses_ess_maxage_$$ stall=420
  set_max_age "$older_bucket_max_age"
  wait_until 120 "listener A to read the older bucket's $older_bucket_max_age maximum age" \
    healthz_max_age_is "$port_a" "$older_bucket_max_age_shown" || return 1
  wait_until 120 "listener B to read the older bucket's $older_bucket_max_age maximum age" \
    healthz_max_age_is "$port_b" "$older_bucket_max_age_shown" || return 1
  note "the bucket is at the older bucket's maximum age, which both listeners now report"
  set_max_age "$max_age"
  wait_until 120 "listener A to read the raised $max_age maximum age" \
    healthz_max_age_is "$port_a" "$max_age_shown" || return 1
  wait_until 120 "listener B to read the raised $max_age maximum age" \
    healthz_max_age_is "$port_b" "$max_age_shown" || return 1
  note "the raise to $max_age reached both running listeners' /healthz"
  registered "$late" "notifications.agent.$late" || return 1
  note "registered $late after the raise; stalling it ${stall}s, past the older bucket's maximum age"
  sleep "$stall"
  state_is "$port_a" "$late" unresponsive unresponsive ||
    refuse "a session stalled ${stall}s after the raise reads '$state', not unresponsive; at the older bucket's maximum age its key would be gone by now" || return 1
  state_is "$port_b" "$late" unresponsive unresponsive ||
    refuse "listener B reads the stalled session '$state', not unresponsive" || return 1
  set_max_age "$older_bucket_max_age"
  wait_until 120 "listener A to read the rolled-back $older_bucket_max_age maximum age" \
    healthz_max_age_is "$port_a" "$older_bucket_max_age_shown" || return 1
  wait_until 120 "listener B to read the rolled-back $older_bucket_max_age maximum age" \
    healthz_max_age_is "$port_b" "$older_bucket_max_age_shown" || return 1
  wait_until 300 "the stalled session to be gone under the rolled-back maximum age" \
    state_is "$port_a" "$late" unresponsive gone || return 1
  wait_until 120 "listener B to read it gone too" state_is "$port_b" "$late" unresponsive gone || return 1
  note "the rollback to $older_bucket_max_age reached both listeners, and the session stalled past it then reads gone"
}

check_unchanged_heartbeats() {
  local status=0
  omp_stop
  claude_stop
  unchanged_heartbeats_window || status=$?
  stop_entry_writes
  omp_stop
  claude_stop
  return "$status"
}

unchanged_heartbeats_window() {
  local before start=$evidence/answers/$check.start.json end=$evidence/answers/$check.end.json
  local writes=$evidence/answers/$check.entry-writes.jsonl tally=$evidence/answers/$check.entry-writes.json
  local full_start full_end unchanged_start unchanged_end want host session record was now
  local seen seen_at age joined settle_note watching='' delta=null puts total excess straddle other_unseen
  local full_delta=null went_full=0 written put at=() saw='' failed=()
  registrations "$port_a" ||
    refuse "listener A's /metrics answered $api_status before the sessions started: $(head -c 200 "$answer")" || return 1
  before=${reg_full:-0}
  omp_start || return 1
  omp_session=$(omp_session_id) || refuse "Oh My Pi named no session id" || return 1
  claude_session=$(python3 -c 'import uuid; print(uuid.uuid4())')
  claude_start "$claude_session" || refuse "Claude Code wrote no pid for its session" || return 1
  wait_until 180 "the Oh My Pi session to register live" state_is "$port_a" "$omp_session" '' live || return 1
  wait_until 240 "the Claude Code session to register live" state_is "$port_a" "$claude_session" '' live ||
    refuse "$reason with no turn: the session's registration and heartbeat are claude-envoy's channel server's (startChannelSession), which runs once Claude Code spawns its MCP servers$(running "$claude_pid" || printf ', and Claude Code has gone'): $(tail -c 400 "$evidence/logs/claude.stderr.log" 2>/dev/null)" || return 1
  wait_until 60 "both sessions' first registrations to count on the full path" \
    full_count_at_least "$((before + 2))" || return 1
  settled_full=
  settled_unchanged=
  settled_at=
  settle_note=
  if ! wait_until 120 "both sessions' heartbeats to settle on the unchanged path" registrations_settled 2; then
    settle_note="the full count did not settle before the window"
    reason=
    note "$settle_note: its last read was full ${reg_full:-none}, unchanged ${reg_unchanged:-none}"
  fi
  if watch_entry_writes "$writes" "$omp_session" "$claude_session"; then
    watching=1
  else
    failed+=("$reason")
  fi
  observe_heartbeats start "$start" "$settle_note" || failed+=("$reason")
  if ! hold_quiet_window "$quiet_window"; then
    failed+=("$reason")
    joined=$(printf '%s; ' "${failed[@]}")
    refuse "${joined%; }"
    return 1
  fi
  observe_heartbeats end "$end" || failed+=("$reason")
  stop_entry_writes
  full_start=$(jq -r .registrations.full "$start")
  full_end=$(jq -r .registrations.full "$end")
  unchanged_start=$(jq -r .registrations.unchanged "$start")
  unchanged_end=$(jq -r .registrations.unchanged "$end")
  want=$((2 * unchanged_per_session))
  if counted "$full_start" && counted "$full_end"; then
    full_delta=$((full_end - full_start))
  fi
  if counted "$unchanged_start" && counted "$unchanged_end"; then
    delta=$((unchanged_end - unchanged_start))
    [ "$delta" -ge "$want" ] ||
      failed+=("envoy_listener_registrations_total{path=\"unchanged\"} rose by $delta, from $unchanged_start to $unchanged_end, over the ${quiet_window}s window, under the $want of $unchanged_per_session for each of the two sessions")
  fi
  entry_writes_tally "$writes" "$start" "$end" "$delta" "$tally" || failed+=("$reason")
  for host in omp claude; do
    session=$(observed "$end" "$host" session_id)
    seen=$(observed "$end" "$host" last_seen)
    seen_at=$(observed "$end" "$host" last_seen_read_at_ms)
    if counted "$seen"; then
      age=$((seen_at - seen))
      [ "$age" -le "$fresh_bound_ms" ] ||
        failed+=("the $host session $session's last_seen $seen, answered with state $(observed "$end" "$host" last_seen_state), was ${age}ms older than the end read at $seen_at, past ${fresh_bound_ms}ms")
    fi
    for record in interest known; do
      was=$(observed "$start" "$host" "${record}_revision")
      now=$(observed "$end" "$host" "${record}_revision")
      mapfile -t at < <(record_puts "$tally" "$host" "$record")
      if counted "$was" && counted "$now" && [ "$now" != "$was" ] && [ "${#at[@]}" -eq 0 ]; then
        failed+=("the $host session $session's $(record_name "$record") moved from revision $was to $now over the window by no write the watcher saw: a watcher of the session's key in the buckets envoy_sessions, envoy_interests and envoy_known_sessions, started before the window's first read, sees each write that a bucket stored, and none that it refused")
      fi
    done
    mapfile -t at < <(record_puts "$tally" "$host" known)
    puts=$(jq -r --arg host "$host" \
      '.window.asked_ms as $asked | [.sessions[] | select(.host == $host) | .interest_puts_at_ms[]? | select(. <= $asked)] | length' "$tally")
    if counted "$puts" && [ "$puts" -gt "${#at[@]}" ]; then
      failed+=("the $host session $session's $(record_name interest) was written $puts times before the end read and its $(record_name known) ${#at[@]} times, where a full registration that writes the first writes the second too")
    fi
    if [ "${#at[@]}" -eq 0 ]; then
      failed+=("the $host session $session took no full registration in the ${quiet_window}s window, which lasts longer than the listener trusts a kept registration at the most: a listener trusts a kept registration for 10 to 15 minutes from the session's last full registration, so that trust ends inside the window for both sessions, and each session must take a full registration in the window, and can take a second one, since its trust can already be some minutes old when the window starts")
      continue
    fi
    went_full=$((went_full + ${#at[@]}))
    written=$(observed "$start" "$host" known_written_at_ms)
    counted "$written" || continue
    for put in "${at[@]}"; do
      age=$((put - written))
      if [ "$age" -lt "$trust_least_ms" ] || [ "$age" -gt "$((trust_most_ms + fresh_bound_ms))" ]; then
        failed+=("the $host session $session took the full path ${age}ms after the write of its known record before, where the listener trusts a kept registration for ${trust_least_ms}ms to ${trust_most_ms}ms and the heartbeat after that, at most ${fresh_bound_ms}ms later, takes the full path")
      fi
      saw+="the $host session took a full registration $((age / 1000))s after the write of its known record before; "
      written=$put
    done
  done
  if counted "$full_start" && counted "$full_end" &&
    { [ "$full_delta" -lt 0 ] || [ "$full_delta" -gt "$went_full" ]; }; then
    failed+=("envoy_listener_registrations_total{path=\"full\"} read $full_start at the window's start and $full_end at its end, and the two sessions' known records were written $went_full times, where a session takes the full path only when the listener's trust in its kept registration ends, and has that record written then: listener A's counter envoy_listener_registrations_total has no session label, so the check tells a session's full registration by the write of its known record, and the known record's writes count until the watcher stops, a moment after the end read, since the counter rises before a full registration writes that record")
  fi
  for record in interest known; do
    puts=$(jq -r --arg field "${record}_puts_at_ms" \
      '.window.asked_ms as $asked | [.sessions[] | .[$field][]? | select(. <= $asked)] | length' "$tally")
    if counted "$puts" && counted "$full_delta" && [ "$puts" -gt "$full_delta" ]; then
      failed+=("the two sessions had their $(record_name "$record") written $puts times before the end read, more often than the $full_delta full registrations listener A counted: a write other than a full registration's reached it")
    fi
  done
  if [ -n "$watching" ]; then
    straddle=$((2 * 2))
    other_unseen=2
    total=$(jq -r .entry_puts_total "$tally")
    excess=0
    if counted "$total" && counted "$delta" && [ "$((total - delta + other_unseen))" -gt 0 ]; then
      excess=$((total - delta + other_unseen))
    fi
    for host in omp claude; do
      session=$(observed "$tally" "$host" session_id)
      puts=$(observed "$tally" "$host" entry_puts)
      if counted "$puts" && [ "$((puts - excess))" -lt "$unchanged_per_session" ]; then
        failed+=("the $host session $session's entry in envoy_sessions was written $puts times over the ${quiet_window}s window, of which up to $excess may be writes other than its unchanged registrations, leaving $((puts - excess)) under the $unchanged_per_session asked of each session: an unchanged registration is one compare-and-swap of the session's entry, and the writes that may be something else are the two sessions' total less the rise of {path=\"unchanged\"}, plus two, and never fewer than 0: the two are the other session's heartbeats that the rise can hold and the watcher not see inside the window, one at each read")
      fi
    done
    if counted "$total" && counted "$delta" && counted "$full_delta" &&
      [ "$total" -gt "$((delta + full_delta + straddle))" ]; then
      failed+=("the two sessions' entries in envoy_sessions were written $total times over the ${quiet_window}s window, more often than the $delta unchanged and $full_delta full registrations listener A counted and the $straddle heartbeats that may straddle its two reads: a write other than a registration's reached them")
    fi
  fi
  joined=$(printf '%s; ' "${failed[@]}")
  [ "${#failed[@]}" -eq 0 ] || refuse "${joined%; }" || return 1
  note "over ${quiet_window}s: the end of the listener's trust in each session's kept registration, seen live; ${saw}$full_delta full registrations and $delta unchanged ones counted, the omp session's entry written $(observed "$tally" omp entry_puts) times and the claude session's $(observed "$tally" claude entry_puts), and both sessions fresh at the end read"
}

counted() { [[ $1 =~ ^[0-9]+$ ]]; }

full_count_at_least() { registrations "$port_a" && [ -n "$reg_full" ] && [ "$reg_full" -ge "$1" ]; }

registrations_settled() {
  local now
  registrations "$port_a" && [ -n "$reg_full" ] && [ -n "$reg_unchanged" ] || return 1
  now=$(date +%s%3N)
  if [ "$reg_full" != "$settled_full" ]; then
    settled_full=$reg_full
    settled_unchanged=$reg_unchanged
    settled_at=$now
    return 1
  fi
  [ "$((now - settled_at))" -ge "$((3 * heartbeat_ms))" ] &&
    [ "$((reg_unchanged - settled_unchanged))" -ge "$((2 * $1))" ]
}

observe_heartbeats() {
  local label=$1 out=$2 note_text=${3:-} asked_at metrics_at row host session seen_at interest interest_at
  local known known_written known_at sessions joined rows=() missing=()
  asked_at=$(date +%s%3N)
  if registrations "$port_a"; then
    [ -n "$reg_full" ] || missing+=("the envoy_listener_registrations_total{path=\"full\"} series on listener A's /metrics")
    [ -n "$reg_unchanged" ] || missing+=("the envoy_listener_registrations_total{path=\"unchanged\"} series on listener A's /metrics")
  else
    missing+=("listener A's /metrics, which answered $api_status")
  fi
  metrics_at=$(date +%s%3N)
  [ ! -e "$answer" ] || cp -f "$answer" "${out%.json}.metrics.txt"
  for row in "omp $omp_session" "claude $claude_session"; do
    read -r host session <<<"$row"
    registry_last_seen "$port_a" "$session" ||
      missing+=("the $host session $session's last_seen, which listener A answered $api_status: $(head -c 200 "$answer" 2>/dev/null)")
    seen_at=$(date +%s%3N)
    read -r interest _ <<<"$(kv_entry envoy_interests "$session")"
    interest_at=$(date +%s%3N)
    [ -n "$interest" ] ||
      missing+=("the $host session $session's interest row in envoy_interests (kv-revision.log has any error)")
    read -r known known_written <<<"$(kv_entry envoy_known_sessions "$session")"
    known_at=$(date +%s%3N)
    [ -n "$known" ] ||
      missing+=("the $host session $session's known record in envoy_known_sessions (kv-revision.log has any error)")
    rows+=("$(jq -cn --arg host "$host" --arg session "$session" --argjson seen "${seen_last:-null}" \
      --arg seen_state "$seen_state" --argjson seen_at "$seen_at" --argjson interest "${interest:-null}" \
      --argjson interest_at "$interest_at" --argjson known "${known:-null}" --argjson known_at "$known_at" \
      --argjson known_written "${known_written:-null}" \
      '{host:$host,session_id:$session,last_seen:$seen,
        last_seen_state:(if $seen_state == "" then null else $seen_state end),last_seen_read_at_ms:$seen_at,
        interest_revision:$interest,interest_read_at_ms:$interest_at,
        known_revision:$known,known_written_at_ms:$known_written,known_read_at_ms:$known_at}')")
  done
  sessions=$(printf '%s\n' "${rows[@]}" | jq -cs .)
  jq -n --arg label "$label" --arg note "$note_text" --arg listener "http://127.0.0.1:$port_a" \
    --arg nats "$nats_url" --argjson asked "$asked_at" --argjson at "$metrics_at" --argjson full "${reg_full:-null}" \
    --argjson unchanged "${reg_unchanged:-null}" --argjson sessions "$sessions" \
    '{observation:$label,note:(if $note == "" then null else $note end),listener:$listener,nats:$nats,
      registrations:{asked_at_ms:$asked,read_at_ms:$at,full:$full,unchanged:$unchanged},sessions:$sessions}' >"$out"
  note "$label read: full ${reg_full:-none}, unchanged ${reg_unchanged:-none}; $(jq -r '[.sessions[] | "\(.host) last_seen \(.last_seen) (\(.last_seen_state)), interest row revision \(.interest_revision), known record revision \(.known_revision)"] | join("; ")' "$out")"
  joined=$(printf '%s; ' "${missing[@]}")
  [ "${#missing[@]}" -eq 0 ] || refuse "the $label read is missing ${joined%; }; see $out" || return 1
}

observed() { jq -r --arg host "$2" --arg field "$3" '.sessions[] | select(.host == $host) | .[$field]' "$1"; }

record_puts() {
  jq -r --arg host "$2" --arg field "$3_puts_at_ms" '.sessions[] | select(.host == $host) | .[$field][]?' "$1"
}

record_name() {
  case $1 in
    interest) echo "interest row (envoy_interests)" ;;
    known) echo "known record (envoy_known_sessions)" ;;
  esac
}

watch_entry_writes() {
  local out=$1 prefix="\$KV." key bucket subjects=()
  shift
  for key in "$@"; do
    for bucket in envoy_sessions envoy_interests envoy_known_sessions; do subjects+=("$prefix$bucket.$key"); done
  done
  : >"$out"
  set -m
  # shellcheck disable=SC2016 # the bun program is passed verbatim; ${…} inside it is JavaScript's
  (cd "$root/scripts" && ESS_NATS_URL=$nats_url ESS_NATS_SEED=$nats_login_seed ESS_PREFIX=$prefix ESS_SUBJECTS="${subjects[*]}" \
    ESS_OUT=$out exec bun -e '
    import { appendFileSync, readFileSync } from "node:fs";
    import { Kvm, KvWatchInclude } from "@nats-io/kv";
    import { connect, nkeyAuthenticator } from "@nats-io/transport-node";
    const prefix = process.env.ESS_PREFIX;
    const subjects = process.env.ESS_SUBJECTS.split(" ");
    const nc = await connect({
      servers: process.env.ESS_NATS_URL,
      authenticator: nkeyAuthenticator(readFileSync(process.env.ESS_NATS_SEED)),
    });
    const kvm = new Kvm(nc);
    const watches = [];
    for (const subject of subjects) {
      const [bucket, ...key] = subject.slice(prefix.length).split(".");
      const kv = await kvm.open(bucket);
      watches.push({ bucket, entries: await kv.watch({ key: key.join("."), include: KvWatchInclude.UpdatesOnly }) });
    }
    console.log(`subscribed ${subjects.join(" ")}`);
    await Promise.all(watches.map(async ({ bucket, entries }) => {
      for await (const entry of entries) {
        const line = {
          received_at_ms: Date.now(),
          bucket,
          key: entry.key,
          operation: entry.operation,
          revision: entry.revision,
        };
        appendFileSync(process.env.ESS_OUT, `${JSON.stringify(line)}\n`);
      }
    }));
  ') </dev/null >>"$evidence/logs/entry-writes.log" 2>&1 &
  entry_writes_pid=$!
  set +m
  record_start "$entry_writes_pid" || true
  wait_until 60 "the watcher of ${subjects[*]} to subscribe" \
    grep -qxF "subscribed ${subjects[*]}" "$evidence/logs/entry-writes.log" ||
    refuse "$reason; its log ends: $(tail -c 300 "$evidence/logs/entry-writes.log" 2>/dev/null)"
}

stop_entry_writes() {
  stop_pid "$entry_writes_pid"
  entry_writes_pid=
}

entry_writes_tally() {
  local writes=$1 start=$2 end=$3 delta=$4 out=$5 from asked to sessions='' missing_observation=''
  from=$(jq -r .registrations.read_at_ms "$start" 2>/dev/null) || from=
  asked=$(jq -r .registrations.asked_at_ms "$end" 2>/dev/null) || asked=
  to=$(jq -r .registrations.read_at_ms "$end" 2>/dev/null) || to=
  counted "$from" || from=null
  counted "$asked" || asked=null
  counted "$to" || to=null
  if [ "$from" = null ] || [ "$asked" = null ] || [ "$to" = null ]; then
    missing_observation="the window's bounds, the start read's read_at_ms ($from) and the end read's asked_at_ms ($asked) and read_at_ms ($to)"
  elif [ ! -f "$writes" ]; then
    missing_observation="the watcher's file $writes, which is not there"
  elif ! sessions=$(jq -cn --arg omp "$omp_session" --arg claude "$claude_session" \
    --argjson from "$from" --argjson to "$to" '
      [inputs | select(.operation == "PUT" and .received_at_ms >= $from)] as $lines
      | [{host: "omp", session_id: $omp}, {host: "claude", session_id: $claude}]
      | map(. as $s
          | def puts($bucket): [$lines[] | select(.bucket == $bucket and .key == $s.session_id) | .received_at_ms];
          . + {entry_puts: (puts("envoy_sessions") | map(select(. <= $to)) | length),
            interest_puts_at_ms: puts("envoy_interests"),
            known_puts_at_ms: puts("envoy_known_sessions")})' \
    "$writes" 2>&1); then
    missing_observation="a count of the watcher's file $writes, which jq could not read: $(head -c 200 <<<"$sessions")"
    sessions=
  fi
  [ -n "$sessions" ] || sessions=$(jq -cn --arg omp "$omp_session" --arg claude "$claude_session" \
    '[{host: "omp", session_id: $omp}, {host: "claude", session_id: $claude}]
     | map(. + {entry_puts: null, interest_puts_at_ms: null, known_puts_at_ms: null})')
  jq -n --arg file "$writes" --argjson from "$from" --argjson asked "$asked" --argjson to "$to" --argjson sessions "$sessions" \
    --argjson delta "$delta" \
    '($sessions | map(.entry_puts)) as $puts
     | {file:$file,window:{from_ms:$from,asked_ms:$asked,to_ms:$to},sessions:$sessions,
        entry_puts_total:(if ($puts | map(select(. == null)) | length) > 0 then null else ($puts | add) end),
        unchanged_delta:$delta}' >"$out"
  [ -z "$missing_observation" ] || refuse "the entry-write tally is missing $missing_observation; see $out" || return 1
}

hold_quiet_window() {
  local from held status=0
  from=$(date +%s%3N)
  note "holding the quiet window: ${1}s with nothing started, stopped or changed"
  sleep "$1" || status=$?
  held=$((($(date +%s%3N) - from) / 1000))
  [ "$status" -eq 0 ] ||
    refuse "the quiet window's wait was interrupted, status $status, after ${held}s of ${1}s" || return 1
  [ "$held" -ge "$1" ] || refuse "the quiet window's wait ended after ${held}s of ${1}s" || return 1
}

for name in "${selected[@]}"; do
  run_check "$name"
done
check=summary
run_end
