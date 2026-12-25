#!/usr/bin/env bash



set -Eeuo pipefail
# shellcheck source-path=SCRIPTDIR source=lib/subreaper.sh
. "$(dirname "$0")/lib/subreaper.sh"

pg_dsn=${CLEAN_SESSION_STOP_PG_DSN:-}
wanted=${CLEAN_SESSION_STOP_CHECKS:-}
evidence=${CLEAN_SESSION_STOP_EVIDENCE_DIR:-}
heartbeat_ms=${CLEAN_SESSION_STOP_HEARTBEAT_MS:-5000}
model_base_url=${LEGION_E2E_MODEL_BASE_URL:-}
model_key_file=${LEGION_E2E_MODEL_KEY_FILE:-}
model_id=${LEGION_E2E_MODEL_ID:-}
claude_model=${LEGION_E2E_CLAUDE_MODEL:-}
omp_bin=${LEGION_E2E_OMP_PATH:-}
claude_pin=${LEGION_E2E_CLAUDE_CODE_PIN:-/opt/legion/claude-code}
for variable in $(compgen -e); do
  case $variable in
    LEGION_E2E_SUBREAPER) ;;
    DISPATCH_* | ENVOY_* | LEGION_* | NATS_* | OMP* | PI_* | TMUX* | ANTHROPIC_* | CLAUDE_* | PGHOSTADDR | PGSERVICE | PGSERVICEFILE) unset "$variable" ;;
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
state=
measured=
declare -A latencies=()

checks=(
  "clean-stop-of-an-omp-role an Oh My Pi pane the daemon launched"
  "clean-stop-of-a-claude-role a Claude Code pane the daemon launched"
  "unseen-kill-waits-out-the-horizon a session of this script's own, outside any shim"
)

usage() {
  cat <<'EOF'
clean-session-stop-tmux.sh — the daemon's clean stop, measured (dispatch://INFRA-392)

  bash scripts/e2e/clean-session-stop-tmux.sh [--checks <name,name,…>] [--list]

--checks, or CLEAN_SESSION_STOP_CHECKS, runs only the named checks; unset, every check runs.
--list prints each check's name and the process it kills.
EOF
}

list_checks() {
  local row
  for row in "${checks[@]}"; do printf '%-36s %s\n' "${row%% *}" "${row#* }"; done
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

[ -n "$evidence" ] || evidence=$(mktemp -d "${TMPDIR:-/tmp}/clean-session-stop-evidence.XXXXXXXX")
mkdir -p "$evidence/logs" "$evidence/answers"
# shellcheck source-path=SCRIPTDIR source=lib/transcript.sh
. "$root/scripts/e2e/lib/transcript.sh"
transcript_to "$evidence/transcript.log"

work=$(mktemp -d "${TMPDIR:-/tmp}/clean-session-stop.$$.XXXXXXXX")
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
# shellcheck source-path=SCRIPTDIR source=lib/omp-home.sh
. "$root/scripts/e2e/lib/omp-home.sh"
# shellcheck source-path=SCRIPTDIR source=lib/host-tools.sh
. "$root/scripts/e2e/lib/host-tools.sh"

selected=()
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

natsd_pid=
listener_pid=
listener_keeper_pid=
daemon_pid=
daemon_keeper_pid=
control_pid=
control_fd=
database=
nats_address=
nats_url=
listener_port=
daemon_port=
claude_bin=
claude_version=
project=
ptoken=
state_dir=$work/state
omp_home=$work/omp-home
profile=clean-session-stop-$$
live_window=30s
gone_horizon=90s
gone_horizon_seconds=90
reap_interval=10s
clean_stop_limit_seconds=10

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
  [ -n "${1:-}" ] || return 0
  names_dir "$work" "${run_marks[@]}" "$1" || return 0
  signalable "$1" || return 0
  signal_group "$1" TERM
  stop_pid "$1"
}

cleanup() {
  local status=$1 p name
  trap - EXIT INT TERM
  set +e
  stop_agent "$control_pid"
  stop_pid "$daemon_pid"
  [ -z "$ptoken" ] || TMUX_TMPDIR="$work/tmux" tmux -L "legion-$ptoken" kill-server >/dev/null 2>&1
  stop_pid "$listener_pid"
  stop_pid "$natsd_pid"
  stop_pid "$daemon_keeper_pid"
  stop_pid "$listener_keeper_pid"
  stop_marked_processes "$work" || {
    echo "the run's sweep of its own processes failed (stop_marked_processes exited $?), so a process of the run may still be running" >&2
    [ "$status" -ne 0 ] || { status=1 check=process-sweep; }
  }
  if [ -n "$database" ]; then
    psql "$pg_dsn" -X -q -v ON_ERROR_STOP=1 -c "drop database if exists \"$database\"" >/dev/null 2>&1 ||
      echo "could not drop database $database; drop it by hand" >&2
  fi
  rm -rf "$work"
  for name in "${!latencies[@]}"; do
    echo "   measured SIGKILL-to-gone latency, $name: ${latencies[$name]}"
  done
  [ "$ran" -eq "$passed" ] || [ "$status" -ne 0 ] || status=1
  run_verdict "$status" \
    "clean session stop e2e: $ran checks ran, $passed passed — PASS ($selection, ${SECONDS}s, evidence: $evidence)" \
    "clean session stop e2e: $ran checks ran, $passed passed — FAIL at $check ($selection, ${SECONDS}s, evidence: $evidence)"
}
trap 'cleanup "$?"' EXIT
trap 'cleanup 130' INT
trap 'cleanup 143' TERM

run_check() {
  local name=$1
  check=$name
  begin "$name"
  reason=
  measured=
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

api() {
  local method=$1 path=$2 slug
  slug=$(printf '%s' "$path" | tr -c '[:alnum:]' '_' | cut -c1-48)
  answer=$evidence/answers/$check$slug.$RANDOM.json
  api_status=$(curl -sS --max-time 20 -o "$answer" -w '%{http_code}' -X "$method" \
    -H "@$work/envoy-auth-header" "http://127.0.0.1:$listener_port$path" 2>>"$evidence/logs/curl.log") || api_status=000
  [ "$api_status" = 200 ]
}

session_state() {
  state=
  api GET "/v1/registry/$1?include=unresponsive" || true
  case $api_status in
    200) state=$(jq -r '.state' "$answer") ;;
    404) state=$(jq -r '.state // "gone"' "$answer") ;;
    *) return 1 ;;
  esac
}

state_is() { session_state "$1" && [ "$state" = "$2" ]; }

last_seen() {
  api GET "/v1/registry/$1?include=unresponsive" || return 1
  jq -er '.last_seen' "$answer"
}

serving() { curl -fsS --max-time 3 -H "@$work/envoy-auth-header" "http://127.0.0.1:$1/v1/sessions"; }


agent_descendant() {
  case $2 in
    omp) launched "$1" "$omp_bin" ;;
    claude) launched "$1" "$claude_bin" ;;
    *)
      printf 'no agent program is named %s\n' "$2"
      return 1
      ;;
  esac
}

parent_pid() {
  local stat
  stat=$(cat "/proc/$1/stat") || return 1
  read -r -a stat <<<"${stat##*) }"
  printf '%s\n' "${stat[1]}"
}

shimmed() {
  local pid=$1 depth=0
  local -a args
  while [ -n "$pid" ] && [ "$pid" != 0 ] && [ "$pid" != 1 ] && [ "$depth" -lt 12 ]; do
    if process_args "$pid" args; then
      printf '     %s %s\n' "$pid" "${args[0]} ${args[1]-}" >&2
      [ "${args[1]-}" != worker-shim ] || return 0
    fi
    pid=$(parent_pid "$pid") || return 1
    depth=$((depth + 1))
  done
  return 1
}

gone_within() {
  local session=$1 killed=$2 limit=$3 now elapsed
  while :; do
    session_state "$session" || true
    now=$(date +%s%3N)
    elapsed=$((now - killed))
    if [ "$state" = gone ]; then
      measured="${elapsed}ms"
      latencies[$check]=$measured
      note "GET /v1/registry/$session?include=unresponsive answered $api_status, $(jq -c '{state, error} | with_entries(select(.value != null))' "$answer"), ${elapsed}ms after the SIGKILL (the limit is ${limit}s)"
      [ "$elapsed" -le "$((limit * 1000))" ] ||
        refuse "the session reached gone ${elapsed}ms after the SIGKILL, past the ${limit}s this issue's acceptance allows" || return 1
      return 0
    fi
    if [ "$elapsed" -gt 60000 ]; then
      refuse "the session read '${state:-no answer}' 60s after the SIGKILL and never reached gone; the daemon's clean stop did not land" || return 1
    fi
    sleep 0.1
  done
}

legion() {
  env -i PATH="$PATH" HOME="$omp_home" TMPDIR="$work/tmp" XDG_STATE_HOME="$work/xdg" LEGION_E2E_RUN="$work" \
    "$work/bin/legion" "$@" --config "$work/legion.yaml" --operator-token-file "$work/operator-token"
}

claim_json() {
  legion claims list --json 2>>"$evidence/logs/legion-cli.log" |
    jq -ce --arg t "$1" '.claims[] | select(.token == $t)'
}
claim_is() { claim_json "$1" | jq -e "$2" >/dev/null; }
claim_field() { claim_json "$1" | jq -r "$2"; }
claim_pane_pid() {
  local inc
  inc=$(claim_field "$1" '.locator.incarnation // empty') && [ -n "$inc" ] || return 1
  incarnation_pid "$inc"
}

ready_claim_filter='(.state == "running" or (.state == "starting" and .lastReady != null))
  and (.session // "") != "" and .locator != null
  and ($launch == "" or .locator.incarnation == $launch)'
claim_said_ready_in_launch() {
  claim_json "$1" | jq -e --arg launch "${2:-}" "$ready_claim_filter" >/dev/null
}
claim_launch() { claim_field "$1" '.locator.incarnation // empty'; }
ready_launch=
claim_ready_on_one_launch() {
  local token=$1 launch
  launch=$(claim_launch "$token") && [ -n "$launch" ] || { ready_launch=; return 1; }
  claim_said_ready_in_launch "$token" "$launch" || { ready_launch=; return 1; }
  claim_pane_pid "$token" >/dev/null || { ready_launch=; return 1; }
  if [ "$launch" != "$ready_launch" ]; then
    ready_launch=$launch
    return 1
  fi
}

daemon_said() {
  local count
  count=$(grep -c -- "$1" "$evidence/logs/daemon.log" 2>/dev/null) || count=0
  printf '%s\n' "$count"
}
daemon_said_at_least() { [ "$(daemon_said "$1")" -ge "$2" ]; }

stop_record=
clean_stop_recorded() {
  local session=$1 line
  for line in "the Envoy session of a role whose process is gone was stopped" \
    "the Envoy listener answered no registration of a dead role's session, so none was stopped"; do
    if grep -F -- "$line" "$evidence/logs/daemon.log" 2>/dev/null | grep -qF -- "$session"; then
      stop_record=$line
      return 0
    fi
  done
  return 1
}

spawn_claim() {
  local spawned
  spawned=$(legion claims spawn --json --tree "$tree" --issue "$1" --role "$2" \
    --prompt-file "$work/role-prompt.md" 2>>"$evidence/logs/legion-cli.log") ||
    return 1
  printf '%s\n' "$spawned" >"$evidence/answers/spawn-$1-$2.json"
  jq -er .token <<<"$spawned"
}

ensure_tree_root() {
  local token=legion-$ptoken-${tree,,}-architect
  if claim_json "$token" >/dev/null 2>&1; then
    printf '%s\n' "$token"
    return 0
  fi
  spawn_claim "$tree" architect
}

kill_the_agent() {
  local token=$1 name=$2 pane agent start
  pane=$(claim_pane_pid "$token") || return 1
  agent=$(agent_descendant "$pane" "$name") || return 1
  start=$(proc_start "$agent") && [ -n "$start" ] || return 1
  shimmed "$agent" || return 1
  freeze_if "$agent" "$start" KILL shimmed || return 1
  date +%s%3N
}

begin prerequisites
note "selection: $selection (${#selected[@]} checks)"
if ! command -v tmux >/dev/null; then
  note "no tmux on PATH; building one (scripts/e2e/lib/build-tmux.sh), which takes about nine minutes the first time"
  tmux_bin=$(bash "$root/scripts/e2e/lib/build-tmux.sh") ||
    fail "tmux could not be built: scripts/e2e/lib/build-tmux.sh named its own failure above"
  PATH="$tmux_bin:$PATH"
  export PATH
  note "tmux $(tmux -V | awk '{print $2}') from $tmux_bin"
fi
for tool in bun curl go jq npm od psql python3 setsid tar tmux; do
  command -v "$tool" >/dev/null || fail "$tool is required and is not on PATH"
done
[ -n "$model_base_url" ] ||
  fail "LEGION_E2E_MODEL_BASE_URL is required: the Anthropic-compatible endpoint this pod's model route answers on, which both harnesses call"
if why=$(model_base_url_refusal "$model_base_url") && [ -n "$why" ]; then
  fail "LEGION_E2E_MODEL_BASE_URL $why: name the model endpoint's base URL"
fi
[ -n "$model_key_file" ] ||
  fail "LEGION_E2E_MODEL_KEY_FILE is required: a file holding the key the model endpoint accepts"
[ -r "$model_key_file" ] ||
  fail "LEGION_E2E_MODEL_KEY_FILE names $model_key_file, which cannot be read"
[ -n "$model_id" ] || fail "LEGION_E2E_MODEL_ID is required: the anthropic/<id> the Oh My Pi panes run"
[[ $model_id =~ ^anthropic/[^[:space:]]+$ ]] ||
  fail "LEGION_E2E_MODEL_ID is '$model_id'; it must be anthropic/<id>, the provider Oh My Pi reaches the endpoint through"
[ -n "$claude_model" ] ||
  fail "LEGION_E2E_CLAUDE_MODEL is required: the model id Claude Code runs against that endpoint"
[[ $heartbeat_ms =~ ^[1-9][0-9]*$ ]] ||
  fail "CLEAN_SESSION_STOP_HEARTBEAT_MS is '$heartbeat_ms'; it must be a positive whole number of milliseconds"
[ -n "$pg_dsn" ] ||
  fail "CLEAN_SESSION_STOP_PG_DSN is required: a loopback PostgreSQL the run creates the daemon's own database in"
case $pg_dsn in
  postgres://* | postgresql://*) ;;
  *) fail "CLEAN_SESSION_STOP_PG_DSN must be a postgres:// or postgresql:// URL" ;;
esac
require_loopback_dsn db_host CLEAN_SESSION_STOP_PG_DSN "$pg_dsn" "the run creates and drops a database there" || fail "$db_host"
if [ -z "$omp_bin" ] && ! omp_bin=$(first_native omp); then
  [ -x /opt/omp/bin/omp ] ||
    fail "LEGION_E2E_OMP_PATH is required: $omp_bin, and the worker image's /opt/omp/bin/omp is absent"
  omp_bin=/opt/omp/bin/omp
fi
[ -x "$omp_bin" ] || fail "LEGION_E2E_OMP_PATH names $omp_bin, which is not an executable file"
omp_bin=$(native_program "$omp_bin") || fail "LEGION_E2E_OMP_PATH: $omp_bin"
{ [ -r "$claude_pin/package.json" ] && [ -r "$claude_pin/package-lock.json" ]; } ||
  fail "LEGION_E2E_CLAUDE_CODE_PIN names $claude_pin, which holds no package.json and package-lock.json pinning @anthropic-ai/claude-code; the worker image carries that pin and no Claude Code"
claude_version=$(jq -er '.dependencies["@anthropic-ai/claude-code"]' "$claude_pin/package.json") ||
  fail "$claude_pin/package.json pins no @anthropic-ai/claude-code"

mkdir -p "$work/bin" "$work/tmp" "$work/tmux" "$work/xdg" "$omp_home/.omp" "$state_dir"
chmod 0700 "$work/tmux" "$state_dir"
host_bin=$(host_tools "$work/host-bin" tmux bun) ||
  fail "tmux or bun has no path of its own; host_tool said why above"
(
  umask 077
  od -An -N24 -tx1 /dev/urandom | tr -d ' \n' >"$work/envoy-token"
  od -An -N24 -tx1 /dev/urandom | tr -d ' \n' >"$work/operator-token"
  printf 'Authorization: Bearer %s\n' "$(cat "$work/envoy-token")" >"$work/envoy-auth-header"
  tr -d '[:space:]' <"$model_key_file" >"$work/model-key"
)
[ -s "$work/model-key" ] || fail "LEGION_E2E_MODEL_KEY_FILE ($model_key_file) holds no key"
model_key_preflight "$model_base_url" "$work/model-key" "$work/model-header" \
  "LEGION_E2E_MODEL_KEY_FILE ($model_key_file)"
note "the model endpoint accepts the key; the Oh My Pi panes run $model_id, the Claude Code pane $claude_model"
project=CSS$(od -An -N4 -tu4 /dev/urandom | tr -d ' \n')
project=${project:0:10}
ptoken=${project,,}
tree=CSS-1
note "work $work; evidence $evidence; project $project"
echo "ok prerequisites"

begin build
go -C "$root/packages/daemon" build -o "$work/bin/legion" ./cmd/legion || fail "./cmd/legion did not build"
go -C "$root/packages/daemon" build -o "$work/bin/legiond" ./cmd/legiond || fail "./cmd/legiond did not build"
go -C "$root/packages/envoy" build -o "$work/bin/envoy-listener" ./cmd/listener ||
  fail "./cmd/listener did not build"
go -C "$root/packages/envoy" build -o "$work/bin/natsd" ./internal/testnats/cmd/natsd ||
  fail "./internal/testnats/cmd/natsd did not build"
go -C "$root/packages/envoy" build -o "$work/bin/fixturebuckets" ./internal/testnats/cmd/fixturebuckets ||
  fail "./internal/testnats/cmd/fixturebuckets did not build"
while IFS= read -r line; do note "$line"; done < <(
  bash "$root/scripts/e2e/lib/built-from.sh" "$root" "$work/bin/legion" "$work/bin/legiond" "$work/bin/envoy-listener"
) || fail "lib/built-from.sh could not say what the run built"
(cd "$root" && bun install --frozen-lockfile --ignore-scripts) >"$evidence/logs/bun-install.log" 2>&1 ||
  fail "bun install failed; see $evidence/logs/bun-install.log"

natives=$(omp_natives_dir)
mkdir -p "$natives"
ln -sfT "$natives" "$omp_home/.omp/natives"

profile_omp() {
  (cd "$work" && env -i PATH="$PATH" HOME="$omp_home" TMPDIR="$work/tmp" OMP_PROFILE="$profile" LEGION_E2E_RUN="$work" \
    "$omp_bin" "$@")
}

install_plugin() {
  local package=$1 tarball dest=$work/$1 name version
  tarball=$(bash "$root/scripts/e2e/lib/pack-plugin.sh" "$package" "$work/pack-$package" \
    2>"$evidence/logs/pack-$package.log") ||
    fail "$package did not pack; see $evidence/logs/pack-$package.log"
  mkdir -p "$dest"
  tar xzf "$tarball" -C "$dest" --strip-components=1
  name=$(jq -r .name "$dest/package.json")
  version=$(jq -r .version "$dest/package.json")
  profile_omp plugin install "$dest" >>"$evidence/logs/omp-plugin-install.log" 2>&1 ||
    fail "omp plugin install of $package failed; see $evidence/logs/omp-plugin-install.log"
  profile_omp plugin list --json |
    jq -e --arg n "$name" --arg v "$version" \
      '[.npm[]? | select(.name == $n and .version == $v and .enabled == true)] | length == 1' >/dev/null ||
    fail "$name@$version is not installed and enabled in the run's OMP profile $profile"
  note "$name@$version from this checkout, in OMP profile $profile"
}
install_plugin pi-envoy
install_plugin pi-legion

mkdir -p "$omp_home/.omp/profiles/$profile/agent"
{
  printf 'providers:\n  anthropic:\n'
  printf '    baseUrl: %s\n' "$model_base_url"
  printf '    auth: apiKey\n    api: anthropic-messages\n'
  printf "    apiKey: '!cat %s'\n" "$work/model-key"
  printf '    models:\n'
  printf '      - {id: %s, name: %s, reasoning: true, input: [text], contextWindow: 200000, maxTokens: 8192}\n' \
    "${model_id#*/}" "${model_id#*/}"
} >"$omp_home/.omp/profiles/$profile/agent/models.yml"
{
  echo 'defaultThinkingLevel: low'
  echo 'modelRoles:'
  for role in default smol slow vision plan commit tiny task advisor review oracle deep; do
    echo "  $role: anthropic/${model_id#*/}"
  done
} >"$omp_home/.omp/profiles/$profile/agent/config.yml"

mkdir -p "$work/claude-code" "$work/npm-cache"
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
note "Claude Code $installed from $claude_pin, with this checkout's claude-envoy as its pane plugin"
echo "ok build"

begin services
start_process natsd "$work/bin/natsd" -p -1 -store_dir "$work/nats-store"
await_start natsd "$natsd_pid" 60 "natsd to be ready" grep -q 'Server is ready' "$evidence/logs/natsd.log"
nats_address=$(report_address "$evidence/logs/natsd.log" 'Listening for client connections on ') ||
  fail "natsd logged no client address; see $evidence/logs/natsd.log"
nats_url=nats://$nats_address
note "NATS on $nats_url, its JetStream store in $work/nats-store"
provision_fixture_buckets "$work/bin/fixturebuckets" "$nats_url" "$evidence/logs/fixturebuckets.log"

keep_port listener_keeper listener_port
listener_settings=(PATH="$PATH" HOME=/nonexistent LEGION_E2E_RUN="$work"
  ENVOY_API_TOKEN="$(cat "$work/envoy-token")"
  ENVOY_MACHINE_ID="clean-session-stop-$$" ENVOY_LISTEN_HOST=127.0.0.1 NATS_URLS="$nats_url"
  ENVOY_SESSION_LIVE_WINDOW="$live_window" ENVOY_SESSION_GONE_HORIZON="$gone_horizon"
  ENVOY_SESSION_REAP_INTERVAL="$reap_interval")
setting_flags "${listener_settings[@]}"
start_kept listener listener_keeper ENVOY_LISTEN_FD "${setting_flags[@]}" -- "$work/bin/envoy-listener"
await_start listener "$listener_pid" 60 "the Envoy listener to serve" serving "$listener_port"
note "the listener on 127.0.0.1:$listener_port judges records with a ${live_window} live window and a ${gone_horizon} gone horizon, against sessions that heartbeat every ${heartbeat_ms}ms"

database=clean_session_stop_$$_$(od -An -N3 -tx1 /dev/urandom | tr -d ' \n')
psql "$pg_dsn" -X -q -v ON_ERROR_STOP=1 -c "create database \"$database\"" >/dev/null ||
  fail "could not create database $database in CLEAN_SESSION_STOP_PG_DSN"
run_database_url database_url CLEAN_SESSION_STOP_PG_DSN "$pg_dsn" "$database" \
  "the run creates and drops a database there" || fail "$database_url"
daemon_dsn=${database_url//\'/\'\'}
note "the daemon's store is the run's own database $database"
echo "ok services"

begin daemon
keep_port daemon_keeper daemon_port
cat >"$work/legion.yaml" <<EOF
project: $project
port: $daemon_port
postgres_dsn: '$daemon_dsn'
state_dir: $state_dir
operator_token_file: $work/operator-token
envoy_url: http://127.0.0.1:$listener_port
envoy_token_file: $work/envoy-token
nats_urls:
  - $nats_url
probe_interval_seconds: 5
worker_backends:
  implementer: claude
runtime:
  tmux:
    pane_env:
      ANTHROPIC_BASE_URL: "$model_base_url"
      ENVOY_HEARTBEAT_MS: "$heartbeat_ms"
      # The run's mark on every pane, which the sweep and the no-leftovers check read the run's
      # processes by (run_marks, lib/process-tree.sh): a pane inherits no LEGION_* name of the
      # daemon's, so the operator's pane variable is what puts it there.
      LEGION_E2E_RUN: "$work"
      # An agent's configuration, cache, data and state under the run's state directory, where
      # they were before a pane inherited the daemon's own environment.
      XDG_CONFIG_HOME: "$state_dir/home/.config"
      XDG_CACHE_HOME: "$state_dir/home/.cache"
      XDG_DATA_HOME: "$state_dir/home/.local/share"
      XDG_STATE_HOME: "$state_dir/home/.local/state"
EOF
cat >"$work/role-prompt.md" <<'EOF'
You are a role in a Legion proof of the daemon's clean session stop. You have no work to do. Reply
to every message with the single word `ready`, run no tools, and wait.
EOF
claude_claim_dir=$state_dir/claude/legion-$ptoken-css-2-implementer
(
  umask 077
  mkdir -p "$claude_claim_dir"
  printf '#!/bin/sh\nexec cat %s\n' "$work/model-key" >"$work/claude-key-command"
  jq -n --arg helper "$work/claude-key-command" --arg model "$claude_model" \
    '{apiKeyHelper: $helper, model: $model}' >"$claude_claim_dir/settings.json"
)
chmod 0700 "$work/claude-key-command"

start_kept daemon daemon_keeper LEGION_LISTEN_FD -- env -i PATH="$(legion_path "$state_dir" "$host_bin:$PATH")" \
  LEGION_E2E_RUN="$work" LEGION_LISTEN_FD=3 HOME="$omp_home" TMPDIR="$work/tmp" OMP_PROFILE="$profile" \
  TMUX_TMPDIR="$work/tmux" XDG_STATE_HOME="$work/xdg" LEGION_OMP_PATH="$omp_bin" \
  LEGION_CLAUDE_PATH="$claude_bin" LEGION_BUN_PATH="$host_bin/bun" \
  LEGION_CLAUDE_PLUGIN_DIR="$work/claude-envoy" \
  "$work/bin/legion" start --config "$work/legion.yaml"
await_start daemon "$daemon_pid" 300 "the daemon to answer /healthz" \
  curl -fsS --max-time 5 "http://127.0.0.1:$daemon_port/healthz"
note "the daemon serves on 127.0.0.1:$daemon_port, its private tmux server is legion-$ptoken under $work/tmux"
note "$(jq -R -c 'fromjson? | select(.msg == "legion daemon resolved Claude Code for the roles worker_backends puts on claude") | {claude, plugin}' \
  "$evidence/logs/daemon.log" | sed -n 1p)"
echo "ok daemon"

check_clean_stop_of_an_omp_role() {
  local token session killed launch
  token=$(ensure_tree_root) ||
    refuse "the architect claim could not be spawned: $(tail -c 300 "$evidence/logs/legion-cli.log")" || return 1
  ready_launch=
  wait_until 420 "the architect claim $token to say ready on the launch it still runs" claim_ready_on_one_launch "$token" || return 1
  launch=$ready_launch
  session=$(claim_field "$token" .session)
  [ -n "$session" ] && [ "$session" != null ] || refuse "the ready claim $token records no session" || return 1
  wait_until 120 "the architect's session to read live" state_is "$session" live || return 1
  note "claim $token is ready on session $session, pane $(claim_field "$token" .locator.tmux.pane)"
  claim_said_ready_in_launch "$token" "$launch" ||
    refuse "the architect claim $token left the launch $launch whose ready this proof saw, so the process it would kill never came up" || return 1
  killed=$(kill_the_agent "$token" omp) ||
    refuse "the architect pane runs no omp under a worker shim (its ancestry is above)" || return 1
  note "SIGKILLed the pane's omp process at $killed"
  gone_within "$session" "$killed" "$clean_stop_limit_seconds" || return 1
  wait_until 30 "the daemon to record its clean stop of $session" \
    clean_stop_recorded "$session" || return 1
  note "the daemon recorded the clean stop of $session: $stop_record"
}

check_clean_stop_of_a_claude_role() {
  local token session killed root launch
  root=$(ensure_tree_root) ||
    refuse "the tree's root architect could not be spawned: $(tail -c 300 "$evidence/logs/legion-cli.log")" || return 1
  note "the tree's root claim is $root"
  token=$(spawn_claim CSS-2 implementer) ||
    refuse "the implementer claim could not be spawned: $(tail -c 300 "$evidence/logs/legion-cli.log")" || return 1
  ready_launch=
  wait_until 600 "the implementer claim $token to say ready on the launch it still runs" claim_ready_on_one_launch "$token" || return 1
  launch=$ready_launch
  session=$(claim_field "$token" .session)
  [ -n "$session" ] && [ "$session" != null ] || refuse "the ready claim $token records no session" || return 1
  [ "$(claim_field "$token" .sessionFile)" != null ] ||
    refuse "the Claude Code claim $token registered no transcript" || return 1
  wait_until 120 "the implementer's session to read live" state_is "$session" live || return 1
  note "claim $token is ready on Claude Code session $session, transcript $(claim_field "$token" .sessionFile)"
  claim_said_ready_in_launch "$token" "$launch" ||
    refuse "the implementer claim $token left the launch $launch whose ready this proof saw, so the process it would kill never came up" || return 1
  killed=$(kill_the_agent "$token" claude) ||
    refuse "the implementer pane runs no claude under a worker shim (its ancestry is above)" || return 1
  note "SIGKILLed the pane's claude process at $killed"
  gone_within "$session" "$killed" "$clean_stop_limit_seconds" || return 1
  wait_until 30 "the daemon to record its clean stop of $session" \
    clean_stop_recorded "$session" || return 1
  note "the daemon recorded the clean stop of $session: $stop_record"
}

check_unseen_kill_waits_out_the_horizon() {
  local session killed_ms killed_at reading registered horizon_elapsed gone_at
  mkdir -p "$work/control-home/.omp" "$work/control-agent"
  ln -sfT "$natives" "$work/control-home/.omp/natives"
  cp "$omp_home/.omp/profiles/$profile/agent/models.yml" "$omp_home/.omp/profiles/$profile/agent/config.yml" \
    "$work/control-agent/"
  rm -f "$work/control.in" "$work/control.pid"
  mkfifo "$work/control.in"
  : >"$work/control.out"
  own_session "$work/control.pid" \
    env -i PATH="$PATH" HOME="$work/control-home" TMPDIR="$work/tmp" LEGION_E2E_RUN="$work" \
    PI_CODING_AGENT_DIR="$work/control-agent" \
    ENVOY_URL="http://127.0.0.1:$listener_port" ENVOY_TOKEN_FILE="$work/envoy-token" \
    ENVOY_NATS_URL="$nats_url" ENVOY_HEARTBEAT_MS="$heartbeat_ms" \
    ENVOY_MACHINE_ID="clean-session-stop-control-$$" \
    "$omp_bin" --extension "$work/pi-envoy" --mode rpc \
    <"$work/control.in" >"$work/control.out" 2>"$evidence/logs/control.stderr.log" &
  exec {control_fd}<>"$work/control.in"
  agent_pid "$work/control.pid" control_pid ||
    refuse "the control session wrote no pid" || return 1
  wait_until 300 "the control session to print ready" grep -q '"type":"ready"' "$work/control.out" || return 1
  printf '%s\n' '{"type":"get_state","id":"control"}' >&"$control_fd"
  wait_until 60 "the control session to answer get_state" \
    grep -q '"id":"control"' "$work/control.out" || return 1
  session=$(jq -r -R 'fromjson? | select(.id == "control") | .data.sessionId' "$work/control.out" | sed -n 1p)
  [ -n "$session" ] || refuse "the control session named no id" || return 1
  wait_until 180 "the control session to register live" state_is "$session" live || return 1
  registered=$(last_seen "$session") ||
    refuse "no last_seen for the control session while it is live" || return 1
  exec {control_fd}>&-
  control_fd=
  kill -KILL "$control_pid" || refuse "could not kill the control session" || return 1
  killed_ms=$(date +%s%3N)
  killed_at=$((killed_ms / 1000))
  note "SIGKILLed the control session (pid $control_pid, session $session), whose last registration was $registered"
  sleep "$clean_stop_limit_seconds"
  session_state "$session" || refuse "the listener would not answer for the control session" || return 1
  reading=$state
  [ "$reading" != gone ] ||
    refuse "the control session was gone ${clean_stop_limit_seconds}s after a kill nothing reported, so the ten seconds above measure the horizon rather than the daemon's clean stop" || return 1
  note "${clean_stop_limit_seconds}s after the kill the control session reads '$reading', not gone: nothing told the listener"
  wait_until 300 "the control session to reach gone past its ${gone_horizon} horizon" \
    state_is "$session" gone || return 1
  gone_at=$(date +%s)
  horizon_elapsed=$((gone_at - registered / 1000))
  measured="$((gone_at - killed_at))s"
  latencies[$check]="$measured (the horizon, not a clean stop)"
  note "the control session reached gone ${measured} after the kill, and ${horizon_elapsed}s after its last registration (gone horizon $gone_horizon, a reaper pass every $reap_interval)"
  [ "$horizon_elapsed" -ge "$gone_horizon_seconds" ] ||
    refuse "the control session read gone ${horizon_elapsed}s after its last registration, inside its own $gone_horizon horizon" || return 1
  control_pid=
}

for name in "${selected[@]}"; do
  run_check "$name"
done
check=summary
run_end
