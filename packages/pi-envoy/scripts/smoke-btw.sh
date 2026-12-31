#!/usr/bin/env bash
set -euo pipefail

readonly envoy_url="${ENVOY_URL:-http://127.0.0.1:9020}"
readonly dispatch_issue="${DISPATCH_SMOKE_ISSUE:?set DISPATCH_SMOKE_ISSUE to an open issue key}"
readonly mode="${MODE:-btw}"
readonly omp_bin="${OMP_BIN:-omp}"
readonly session_timeout=60
readonly answer_timeout=90
readonly teardown_timeout=15
readonly plugin_pkg="${HOME}/.omp/plugins/node_modules/@sjawhar/pi-envoy/package.json"

fail() {
  printf 'FAIL: %s\n' "$*" >&2
  exit 1
}

# shellcheck source-path=SCRIPTDIR source=../../../scripts/e2e/lib/operator-dispatch.sh
. "$(dirname "${BASH_SOURCE[0]}")/../../../scripts/e2e/lib/operator-dispatch.sh"

write_dispatch_header_file() {
  local output="$1"
  (umask 077 && printf '%s\n' "$dispatch_auth_header" >"$output")
}

skip() {
  printf 'SKIP: %s\n' "$*"
  exit 0
}

case "$mode" in
  btw|steer) ;;
  *) fail "MODE must be btw or steer, got ${mode}" ;;
esac

command -v "$omp_bin" >/dev/null 2>&1 || fail "$omp_bin is not on PATH"
command -v tmux >/dev/null 2>&1 || fail "tmux is required"
command -v curl >/dev/null 2>&1 || fail "curl is required"
command -v jq >/dev/null 2>&1 || fail "jq is required"
[[ -f "$plugin_pkg" ]] || fail "installed plugin not found at ${plugin_pkg}"
plugin_version="$(jq -er '.version' "$plugin_pkg" 2>/dev/null)" ||
  fail "could not read .version out of ${plugin_pkg}"
readonly plugin_version
[[ -x "$(dirname "$plugin_pkg")/bin/dispatch" ]] ||
  fail "installed plugin ${plugin_version} ships no bin/dispatch; install one that ships the dispatch CLI"

hex="$(od -An -N4 -tx1 /dev/urandom | tr -d ' \n')"
readonly hex
bearer=""
actor_session=""
if [[ -n "${DISPATCH_AUTH_HEADER:-}" ]]; then
  readonly dispatch_url="${DISPATCH_URL:-http://127.0.0.1:8766}"
  readonly dispatch_auth_header="$DISPATCH_AUTH_HEADER"
  readonly asker="human (${dispatch_auth_header%%:*} header)"
else
  command -v bun >/dev/null 2>&1 || fail "bun is required to resolve the Dispatch bearer; or set DISPATCH_AUTH_HEADER"
  operator_dispatch
  [[ -n "$operator_dispatch_url" ]] ||
    fail "no Dispatch to ask: ${operator_dispatch_notice}; set DISPATCH_URL with DISPATCH_TOKEN or DISPATCH_TOKEN_FILE, enable dispatch in ${operator_dispatch_file}, or set DISPATCH_AUTH_HEADER"
  readonly dispatch_url="$operator_dispatch_url"
  bearer="$operator_dispatch_token"
  readonly dispatch_auth_header="Authorization: Bearer ${bearer}"
  actor_session="${SMOKE_ACTOR_SESSION:-smoke-btw-${hex}}"
  readonly asker="agent session ${actor_session} (bearer)"
fi
readonly bearer actor_session

readonly session="legion-smoke-${hex}"
readonly message="smoke-${mode}-payload-${hex}"
workdir=""
secretdir=""
dispatch_header_file=""
request_file=""
response_file=""
session_created=0

cleanup() {
  if (( session_created )); then tmux kill-session -t "$session" 2>/dev/null || true; fi
  if [[ -n "$workdir" ]]; then rm -rf "$workdir"; fi
  if [[ -n "$secretdir" ]]; then rm -rf "$secretdir"; fi
  if [[ -n "$request_file" ]]; then rm -f "$request_file"; fi
  if [[ -n "$response_file" ]]; then rm -f "$response_file"; fi
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

http_status() {
  local output="$1"
  shift
  local status
  if status="$(curl --connect-timeout 2 --max-time 5 -sS -o "$output" -w '%{http_code}' "$@" 2>/dev/null)"; then
    printf '%s' "$status"
  else
    printf '000'
  fi
}

wait_for_session() {
  local deadline=$((SECONDS + session_timeout)) response session_id
  while (( SECONDS < deadline )); do
    response="$(curl --connect-timeout 2 --max-time 5 -fsS "${envoy_url}/v1/sessions?dir=${workdir}" 2>/dev/null || true)"
    session_id="$(jq -er --arg dir "$workdir" '.[] | select(.dir == $dir) | .session_id' <<<"$response" 2>/dev/null || true)"
    if [[ -n "$session_id" ]]; then printf '%s\n' "$session_id"; return 0; fi
    sleep 1
  done
  return 1
}

wait_for_reply() {
  local message_id="$1" deadline=$((SECONDS + answer_timeout)) output status
  output="$(mktemp)"
  while (( SECONDS < deadline )); do
    status="$(http_status "$output" -H "@${dispatch_header_file}" "${dispatch_url}/api/v1/issues/${dispatch_issue}/messages/${message_id}")"
    if [[ "$status" == "200" ]] && jq -e '.replies | length > 0' "$output" >/dev/null 2>&1; then
      rm -f "$output"
      return 0
    fi
    sleep 1
  done
  printf 'last reply response (%s): %s\n' "$status" "$(cat "$output")" >&2
  rm -f "$output"
  return 1
}

clear_read_error=""
wait_for_session_clear() {
  local session_id="$1" deadline=$((SECONDS + teardown_timeout)) response listed=0 rc
  local curl_error="${workdir}/teardown-curl.err"
  while (( SECONDS < deadline )); do
    if response="$(curl --connect-timeout 2 --max-time 5 -fsS "${envoy_url}/v1/sessions?dir=${workdir}" 2>"$curl_error")"; then
      rc=0
      jq -e --arg id "$session_id" 'if type == "array" then any(.[]; .session_id == $id) else error("not a list") end' \
        <<<"$response" >/dev/null 2>&1 || rc=$?
      case "$rc" in
        0) listed=1 ;;
        1) return 0 ;;
        *) clear_read_error="GET /v1/sessions answered a body that is not a session list: ${response:0:200}" ;;
      esac
    else
      clear_read_error="$(tr '\n' ' ' <"$curl_error")"
    fi
    sleep 1
  done
  (( listed )) && return 1
  return 2
}

wait_for_sleep_running() {
  local deadline=$((SECONDS + session_timeout))
  while (( SECONDS < deadline )); do
    [[ -e "$sleep_sentinel" ]] && return 0
    sleep 1
  done
  return 1
}

workdir="$(mktemp -d "/tmp/${session}.XXXXXX")"
secretdir="$(mktemp -d -p /dev/shm "${session}.XXXXXX")"
readonly tmux_socket="${workdir}/tmux.sock"
tmux() { command tmux -S "$tmux_socket" "$@"; }
dispatch_header_file="${secretdir}/dispatch-headers"
write_dispatch_header_file "$dispatch_header_file"
printf 'plugin version: %s (from %s)\n' "$plugin_version" "$plugin_pkg"
printf 'asking as %s\n' "$asker"
printf 'starting isolated OMP session %s in %s; watch it with: tmux -S %s attach -t %s\n' \
  "$session" "$workdir" "$tmux_socket" "$session"
launch_env=(-e "DISPATCH_URL=${dispatch_url}")
if [[ -n "$bearer" ]]; then
  token_file="${secretdir}/dispatch-token"
  (umask 077 && printf '%s' "$bearer" >"$token_file")
  launch_env+=(-e "DISPATCH_TOKEN_FILE=${token_file}")
fi
readonly sleep_sentinel="${workdir}/sleep-started"
readonly prompt="Run exactly this one bash command first, before anything else: touch ${sleep_sentinel} && sleep 45. When a Dispatch message arrives, follow its reply_with instruction exactly, running its dispatch command with bash; do not message any other session."
tmux new-session -d -s "$session" -x 220 -y 50 -c "$workdir" "${launch_env[@]}" "$omp_bin" "$prompt"
session_created=1

printf 'waiting up to %ss for this OMP session to register with Envoy\n' "$session_timeout"
target_session="$(wait_for_session)" || fail "session ${session} did not register under ${workdir}"
printf 'registered session: %s\n' "$target_session"

printf 'waiting up to %ss for the session to start its sleep\n' "$session_timeout"
wait_for_sleep_running || fail "session ${session} never started the sleep: $(tmux capture-pane -t "$session" -p | tail -5)"

request_file="$(mktemp)"
response_file="$(mktemp)"
jq -nc --arg body "$message" --arg target "session:${target_session}" --arg delivery "$mode" --arg actor "$actor_session" \
  '{body: $body, target: $target, delivery: $delivery} + (if $actor == "" then {} else {actor: {kind: "session", id: $actor}} end)' >"$request_file"
status="$(http_status "$response_file" -H "@${dispatch_header_file}" -X POST -H 'Content-Type: application/json' \
  --data-binary "@${request_file}" "${dispatch_url}/api/v1/issues/${dispatch_issue}/messages")"
if [[ "$status" == "404" ]]; then
  skip "Dispatch does not expose the targeted message route for ${dispatch_issue}; use a server that supports targeted messages before running the live smoke"
fi
if [[ "$status" == "400" && -n "$bearer" ]] && jq -e '.code == "ACTOR_KIND"' "$response_file" >/dev/null 2>&1; then
  skip "this Dispatch server requires a human-authenticated targeted message; use a server that accepts bearer-authored targets or set DISPATCH_AUTH_HEADER"
fi
[[ "$status" == "201" ]] || fail "targeted ${mode} POST returned ${status}: $(cat "$response_file")"
message_id="$(jq -er '.id' "$response_file")" || fail "targeted ${mode} POST had no message id: $(cat "$response_file")"
response_target="$(jq -er '.target' "$response_file")" || fail "targeted ${mode} POST had no target: $(cat "$response_file")"
[[ "$response_target" == "session:${target_session}" ]] || fail "Dispatch targeted ${response_target}, not this session ${target_session}"

printf 'waiting up to %ss for Dispatch reply to message %s\n' "$answer_timeout" "$message_id"
wait_for_reply "$message_id" || fail "no ${mode} reply arrived for ${message_id}"

printf 'killing isolated OMP session %s and checking Envoy teardown\n' "$session"
tmux kill-session -t "$session" || fail "tmux kill-session -t ${session} failed"
session_created=0
clear_rc=0
wait_for_session_clear "$target_session" || clear_rc=$?
case "$clear_rc" in
  0) ;;
  1) fail "session ${target_session} remained live after ${teardown_timeout}s" ;;
  *) fail "could not read Envoy's session list within ${teardown_timeout}s of the teardown, so whether session ${target_session} cleared is unproven: ${clear_read_error:-no read finished}" ;;
esac
printf 'PASS: %s delivery from Dispatch (asked as %s) reached only %s and replied on %s (plugin %s)\n' \
  "$mode" "$asker" "$target_session" "$dispatch_issue" "$plugin_version"
