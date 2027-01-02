#!/usr/bin/env bash
# shellcheck disable=SC2317,SC2329 # cleanup runs in a trap
set -euo pipefail
umask 077
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
root=$(cd "$here/../../.." && pwd)
# shellcheck source-path=SCRIPTDIR source=lib/harness-settings.sh
source "$here/lib/harness-settings.sh"
# shellcheck source-path=SCRIPTDIR source=lib/pg-url.sh
source "$here/lib/pg-url.sh"
# shellcheck source-path=SCRIPTDIR source=lib/rig-banner.sh
source "$here/lib/rig-banner.sh"
mode=together
standalone=""
stack_args=()
while (($#)); do
  case "$1" in
    --harness-mode)
      mode=${2:?name together or split}
      shift 2
      ;;
    --standalone)
      standalone=${2:?name a prebuilt legion-harness}
      shift 2
      ;;
    --binaries | --dispatch-bin)
      stack_args+=("$1" "${2:?name a prebuilt binary or directory}")
      shift 2
      ;;
    --)
      shift
      break
      ;;
    -*)
      echo "harness-dispatch-check: unknown option $1" >&2
      exit 2
      ;;
    *) break ;;
  esac
done
[[ "$mode" == together || "$mode" == split ]] || {
  echo 'harness-dispatch-check: use together or split' >&2
  exit 2
}
if [[ -n "$standalone" ]]; then
  [[ ${#stack_args[@]} == 0 ]] || {
    echo 'harness-dispatch-check: standalone cannot take Dispatch binaries' >&2
    exit 2
  }
  for test in "$@"; do
    [[ "$test" == TestHarnessStackSession ]] || {
      echo 'harness-dispatch-check: feature tests need the actual Dispatch stack' >&2
      exit 2
    }
  done
fi
admin_dsn=${LEGION_TEST_PG_DSN:-${DATABASE_URL:-}}
: "${admin_dsn:?name the local fixture PostgreSQL server in LEGION_TEST_PG_DSN}"
work=$(mktemp -d "${TMPDIR:-/tmp}/harness-check.XXXXXX")
stack_pid=""
model_pid=""
stop_child() {
  local pid=$1
  if [[ -n "$pid" ]] && jobs -pr | grep -Fxq -- "$pid"; then kill -TERM "$pid"; fi
  if [[ -n "$pid" ]]; then wait "$pid" || true; fi
}
cleanup() {
  local rc=$1
  trap - EXIT
  trap '' INT TERM
  stop_child "$stack_pid"
  stop_child "$model_pid"
  if ((rc != 0)); then
    printf 'harness-dispatch-check: logs in %s\n' "$work" >&2
  else
    rm -rf -- "$work"
  fi
  exit "$rc"
}
trap 'cleanup "$?"' EXIT
trap 'cleanup 130' INT
trap 'cleanup 143' TERM

await() {
  local pid=$1 what=$2 deadline=$((SECONDS + 45))
  shift 2
  until "$@"; do
    if ! kill -0 "$pid" 2>/dev/null || ((SECONDS >= deadline)); then
      echo "harness-dispatch-check: $what not ready" >&2
      return 1
    fi
    sleep 0.1
  done
}
model_ready() { grep -q '^fake model listener on 127\.0\.0\.1:[1-9][0-9]*$' "$work/model.log"; }
env -i PATH="$PATH" HOME="$work" bun "$root/packages/dispatch/e2e/fake-model.ts" >"$work/model.log" 2>&1 &
model_pid=$!
await "$model_pid" 'fixture model' model_ready
model="http://$(sed -n 's/^fake model listener on //p' "$work/model.log")"
settings_ready() { [[ -s "$settings" ]]; }
start_standalone() {
  local instance=$1 refuse=$2
  runtime="$work/$instance"
  settings="$runtime/settings.json"
  env -i PATH="$PATH" HARNESS_ADMIN_DSN="$admin_dsn" HARNESS_REFUSE_DISPATCH="$refuse" \
    bash "$here/standalone-harness.sh" "$runtime" "$standalone" "$mode" "$model" http://127.0.0.1:1 >"$work/$instance.log" 2>&1 &
  stack_pid=$!
  await "$stack_pid" 'standalone harness' settings_ready
  harness_read_settings "$settings"
}
client() {
  env -i PATH="$PATH" HOME="$work" "$harness" client --legion --connect "${harness_values[0]#tcp://}" --token-file "${harness_values[1]}" "$@"
}
if [[ -n "$standalone" ]]; then
  harness=$standalone
  start_standalone rejected 1
  if client 'session/new {"cwd":"/","mcpServers":[],"_meta":{"dev.theorem.legion/workspace":null}}' >"$work/refusal.log" 2>&1; then
    echo 'FAIL: missing Dispatch caller admitted the request' >&2
    exit 1
  fi
  jq -eR 'fromjson? | select(.error.data.code == "auth_required")' "$work/refusal.log" ||
    {
      echo 'UNKNOWN: no credential refusal in control' >&2
      exit 1
    }
  stop_child "$stack_pid"
  stack_pid=""
  start_standalone accepted 0
else
  LEGION_TEST_PG_DSN="$admin_dsn" bash "$here/dev-stack.sh" --harness --harness-mode "$mode" \
    --harness-model-url "$model" "${stack_args[@]}" >"$work/stack.log" 2>&1 &
  stack_pid=$!
  await "$stack_pid" 'Dispatch development stack' rig_banner_complete "$work/stack.log" "${DEV_STACK_BANNER[@]}"
  rig_banner_read "$work/stack.log" "${DEV_STACK_BANNER[@]}"
  runtime="$DEV_STACK_DIR/harness"
  settings="$runtime/settings.json"
  harness_read_settings "$settings"
  harness="$DEV_STACK_DIR/bin/legion-harness"
  mcp_status=$(curl --noproxy '*' --max-time 5 -sS -o "$work/mcp-refusal.json" -w '%{http_code}' \
    -H 'Content-Type: application/json' -H 'Accept: application/json, text/event-stream' \
    -d '{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"c6-unauthorized","version":"1"}}}' \
    "${harness_values[3]}")
  [[ "$mcp_status" == 401 ]] ||
    {
      echo "FAIL: unauthenticated Dispatch MCP initialize returned HTTP $mcp_status, want 401" >&2
      exit 1
    }
  printf 'PASS: the real Dispatch MCP route refused an unauthenticated call\n'
fi

# This is a real model-tool call, not a check of a planned call or a mocked tool result.
curl --noproxy '*' -fsS -X PUT "$model/__fixture/rules" -H 'Content-Type: application/json' -d '
  [{"model":"dispatch-rig","once":true,"reply":{"toolUse":{"name":"bash","input":{"command":"printf ran > c6-tool-marker"}}}},
   {"model":"dispatch-rig","reply":{"text":"fixture complete"}}]' >/dev/null
session_params=$(jq -cn --arg dir "$runtime/workspace" '{cwd:$dir,mcpServers:[]}')
# ACP client references the first response's sessionId.
# shellcheck disable=SC2016
client "session/new $session_params" \
  'session/prompt {"sessionId":"$1.sessionId","prompt":[{"type":"text","text":"Run the C6 fixture tool."}]}' >"$work/tool.log"
[[ $(<"$runtime/workspace/c6-tool-marker") == ran ]]
jq -se 'any(.[]; .result.stopReason == "end_turn")' "$work/tool.log" >/dev/null
unset PGPASSWORD PGOPTIONS PGHOSTADDR
reader_dsn=$(<"${harness_values[2]}")
read_db() { psql -X -w "$@"; }
reader_info=$(pg_url_run "$reader_dsn" read_db -v ON_ERROR_STOP=1 -At -F '|' -c "
  SELECT current_database(), current_user,
    pg_has_role(current_user, 'agentsession_reader', 'MEMBER'),
    has_column_privilege('sessions', 'creation_attempt', 'SELECT'),
    has_table_privilege('events', 'INSERT'),
    has_any_column_privilege('session_mcp_servers', 'SELECT'),
    (SELECT count(*) FROM events WHERE kind = 'tool_result');")
IFS='|' read -r db login is_reader can_read_attempt can_write can_read_headers results <<<"$reader_info"
[[ $is_reader == t && $can_read_attempt == t && $can_write == f && $can_read_headers == f && $results == 1 ]]
printf 'PASS: authenticated Dispatch caller, one real tool result, reader cannot write or read MCP headers (%s mode)\n' "$mode"

if (($#)); then
  export LEGION_HARNESS_URL="${harness_values[0]}" DISPATCH_HARNESS_TOKEN_FILE="${harness_values[1]}"
  export DISPATCH_HARNESS_READER_DSN_FILE="${harness_values[2]}" DISPATCH_MCP_URL="${harness_values[3]}"
  export LEGION_HARNESS_BIN="$harness"
  pattern=$(
    IFS='|'
    echo "$*"
  )
  go -C "$root/packages/daemon" test -tags=dispatchstack ./internal/agentsession/e2e/dispatchfeatures -run "^($pattern)$" -count=1 -v | tee "$work/features.log"
  for test in "$@"; do
    grep -Fq -- "--- PASS: $test (" "$work/features.log" ||
      {
        echo "UNKNOWN: no passing result for $test" >&2
        exit 1
      }
  done
fi
stop_child "$stack_pid"
stack_pid=""
left=$(pg_url_run "$admin_dsn" read_db -v ON_ERROR_STOP=1 -Atqc \
  "SELECT (SELECT count(*) FROM pg_database WHERE datname = '$db') + (SELECT count(*) FROM pg_roles WHERE rolname = '$login');")
[[ $left == 0 && ! -e ${harness_values[1]} && ! -e ${harness_values[2]} ]]
printf 'PASS: fixture database, login and Dispatch credential are gone after exit\n'
