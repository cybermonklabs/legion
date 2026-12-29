#!/usr/bin/env bash
set -euo pipefail

readonly claude_heartbeat_ms=1000
readonly claude_quiet_heartbeat_ms=3600000
readonly omp_heartbeat_ms=600000
readonly omp_pass_deadline_ms=30000
# Every row's timing is counted in live windows, and the reaper sweeps six times in one. A window
# must be at least 4 times the longest step that has to land inside it. With 50 smoke targets on one
# hosted runner (INFRA-9347), the longest was 1.34 s, between two renewals of one holder.
readonly session_live_window=6s
readonly live_window_seconds="${session_live_window%s}"
readonly role_claim_reap_interval=1s
readonly curl_max_time=20
readonly client_reply_timeout=$((omp_pass_deadline_ms / 1000 + 10))
readonly listener_wait_timeout=$((2 * live_window_seconds))
readonly takeover_timeout=$((2 * live_window_seconds))
readonly stack_start_timeout=20

refuse() {
  printf 'smoke-role-takeover: %s\n' "$1" >&2
  exit 2
}

note() {
  printf '[%s] %s\n' "$(date -u +%H:%M:%SZ)" "$*"
}

now_ms() {
  local now=${EPOCHREALTIME/[.,]/}
  printf '%s' "$((10#$now / 1000))"
}

elapsed() {
  local ms=$(($2 - $1))
  printf '%d.%03ds' "$((ms / 1000))" "$((ms % 1000))"
}

script_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
readonly script_dir
repo_root="$(cd -- "${script_dir}/../../.." && pwd)"
readonly repo_root
readonly drivers="${script_dir}/role-takeover"
readonly channel_server="${repo_root}/packages/claude-envoy/bin/envoy-channel.ts"

# shellcheck source=packages/pi-envoy/scripts/local-stack.sh
source "${script_dir}/local-stack.sh"

# shellcheck source=packages/pi-envoy/scripts/listener-api.sh
source "${script_dir}/listener-api.sh"

# shellcheck source=scripts/e2e/lib/host-tools.sh
source "${repo_root}/scripts/e2e/lib/host-tools.sh"

readonly all_rows=(row1_omp row1_claude row2_fork row3_move row4_handoff row5_omp row6_predecessor
  row5_claude row7_handback_mark row8_handback_frees row9_no_instance row10_live_restart)
base_rev=""
listener_bin=""
rows=("${all_rows[@]}")
while (($# > 0)); do
  case "$1" in
    --base-rev)
      base_rev="${2:-}"
      shift 2 || refuse "--base-rev needs a revision"
      [[ -n "$base_rev" ]] || refuse "--base-rev needs a revision"
      ;;
    --listener-bin)
      listener_bin="${2:-}"
      shift 2 || refuse "--listener-bin needs a path"
      [[ -n "$listener_bin" ]] || refuse "--listener-bin needs a path"
      ;;
    --rows)
      [[ -n "${2:-}" ]] || refuse "--rows needs a comma-separated list of rows"
      IFS=, read -r -a rows <<<"$2"
      shift 2
      for row in "${rows[@]}"; do
        [[ " ${all_rows[*]} " == *" ${row} "* ]] || refuse "--rows names no row ${row}: choose from ${all_rows[*]}"
      done
      ;;
    *)
      refuse "unknown argument: $1"
      ;;
  esac
done
readonly base_rev
[[ -z "$base_rev" || -z "$listener_bin" ]] ||
  refuse "--base-rev and --listener-bin each choose the listener: give one of them"
if [[ -n "$listener_bin" ]]; then
  [[ -f "$listener_bin" && -x "$listener_bin" ]] ||
    refuse "--listener-bin ${listener_bin} is not an executable file"
  listener_bin="$(cd -- "$(dirname -- "$listener_bin")" && pwd)/$(basename -- "$listener_bin")"
fi
readonly listener_bin

readonly stack_bin="${LEGION_ENVOY_STACK_BIN:-}"
if [[ -n "$stack_bin" ]]; then
  [[ "$stack_bin" == /* ]] ||
    refuse "LEGION_ENVOY_STACK_BIN must name an absolute directory: ${stack_bin}"
  missing_stack_bins=()
  for binary in natsd fixturebuckets listener; do
    if [[ ! -f "${stack_bin}/${binary}" || ! -x "${stack_bin}/${binary}" ]]; then
      missing_stack_bins+=("$binary")
    fi
  done
  if ((${#missing_stack_bins[@]} > 0)); then
    refuse "LEGION_ENVOY_STACK_BIN=${stack_bin} lacks executable regular files: ${missing_stack_bins[*]}"
  fi
fi

case "${SMOKE_DROP_ROLE_FROM_COPY:-}" in
  "" | 0) drop_role_from_copy=0 ;;
  1) drop_role_from_copy=1 ;;
  *) refuse "SMOKE_DROP_ROLE_FROM_COPY is 1 or unset, not '${SMOKE_DROP_ROLE_FROM_COPY}'" ;;
esac
readonly drop_role_from_copy
live_restart_window=10
((drop_role_from_copy == 0)) || live_restart_window=90
readonly live_restart_window

[[ -n "${EPOCHREALTIME:-}" ]] || refuse "bash 5 or later is required (EPOCHREALTIME)"

required=(bun curl jq)
[[ -n "$stack_bin" && -z "$base_rev" ]] || required=(go "${required[@]}")
[[ -z "$base_rev" ]] || required+=(jj git tar)
for tool in "${required[@]}"; do
  command -v "$tool" >/dev/null 2>&1 || refuse "${tool} is required"
done
for driver in listener-proxy.ts omp-client.ts claude-client.ts kv-watch.ts; do
  [[ -r "${drivers}/${driver}" ]] || refuse "${drivers}/${driver} is not readable"
done
[[ -r "${repo_root}/packages/pi-shared/test/host-stub.ts" ]] ||
  refuse "${repo_root}/packages/pi-shared/test/host-stub.ts is not readable"
[[ -r "${repo_root}/packages/pi-envoy/extensions/envoy.ts" ]] ||
  refuse "the Oh My Pi extension under test is not readable"
[[ -r "$channel_server" ]] ||
  refuse "the Claude Code channel server (${channel_server}) is not readable"
[[ -f "${repo_root}/packages/pi-envoy/node_modules/@nats-io/transport-node/package.json" ]] ||
  refuse "${repo_root}/packages/pi-envoy/node_modules has no @nats-io/transport-node package: run bun install in the checkout"

work="$(mktemp -d "${TMPDIR:-/tmp}/smoke-role-takeover.XXXXXX")"
readonly work
mkdir -p "${work}/logs" "${work}/bin" "${work}/proxies"
readonly run_id="${RANDOM}${RANDOM}"

service_pids=()
scenario_pids=()
scenario_fds=()
passed=0

stop_pid() {
  local pid=${1:-} i
  [[ "$pid" =~ ^[1-9][0-9]*$ ]] || return 0
  kill -TERM "$pid" 2>/dev/null || return 0
  for ((i = 0; i < 25; i++)); do
    kill -0 "$pid" 2>/dev/null || break
    sleep 0.2
  done
  kill -KILL "$pid" 2>/dev/null || true
  wait "$pid" 2>/dev/null || true
}

end_scenario() {
  local fd pid
  for fd in "${scenario_fds[@]:-}"; do
    [[ -z "$fd" ]] || eval "exec ${fd}>&-" 2>/dev/null || true
  done
  scenario_fds=()
  for pid in "${scenario_pids[@]:-}"; do stop_pid "$pid"; done
  scenario_pids=()
}

cleanup() {
  local status=$?
  trap - EXIT
  set +e
  end_scenario
  local pid
  for pid in "${service_pids[@]:-}"; do stop_pid "$pid"; done
  if ((passed == 1)); then
    rm -rf "$work"
  elif [[ -n "${TEST_UNDECLARED_OUTPUTS_DIR:-}" ]]; then
    local destination file relative retained=1
    destination="$(mktemp -d "${TEST_UNDECLARED_OUTPUTS_DIR}/role-takeover.XXXXXX")"
    if [[ -n "$destination" ]]; then
      while IFS= read -r -d '' file; do
        relative="${file#"$work"/}"
        if ! mkdir -p "${destination}/$(dirname -- "$relative")" ||
          ! cp -- "$file" "${destination}/${relative}"; then
          printf 'smoke-role-takeover: could not retain %s\n' "$file" >&2
          retained=0
        fi
      done < <(
        find "$work" -maxdepth 1 -type f -name '*.out' -print0
        find "${work}/logs" "${work}/proxies" -type f -print0
      )
      if ((retained == 1)); then
        printf 'smoke-role-takeover: diagnostics copied to %s\n' "$destination"
      else
        printf 'smoke-role-takeover: some diagnostics could not be copied to %s\n' "$destination" >&2
      fi
    else
      printf 'smoke-role-takeover: could not retain diagnostics outside %s\n' "$work" >&2
    fi
  else
    printf 'smoke-role-takeover: kept %s (each client'"'"'s stdout, the listener and natsd logs, and every proxy'"'"'s request log)\n' "$work"
  fi
  exit "$status"
}
trap cleanup EXIT
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM

host_bin=$(host_tools "${work}/host-bin" bun) || refuse "bun has no path of its own; host_tool said why above"
PATH="${host_bin}:${PATH}"

wait_for() {
  local seconds=$1
  shift
  poll_until "$seconds" 0.2 "$@"
}

row_count=0
failed_rows=()
current_row=""
current_failure=""
current_evidence=""

begin_row() {
  current_row="$1"
  current_failure=""
  current_evidence=""
  note "== ${current_row}"
}

expect() {
  if [[ "$2" == "$3" ]]; then
    note "   ok: $1 — ${2}"
    return 0
  fi
  note "   FAILED: $1 — got ${2:-<empty>}, want ${3}"
  [[ -n "$current_failure" ]] || current_failure="$1 — got ${2:-<empty>}, want ${3}"
}

expect_true() {
  local what="$1"
  shift
  if "$@" >/dev/null 2>&1; then
    note "   ok: ${what}"
    return 0
  fi
  note "   FAILED: ${what}"
  [[ -n "$current_failure" ]] || current_failure="$what"
}

evidence() {
  current_evidence="$1"
}

end_row() {
  local outcome=PASS detail="$current_evidence"
  if [[ -n "$current_failure" ]]; then
    outcome=FAIL
    detail="$current_failure"
    failed_rows+=("${current_row} — ${current_failure}")
  fi
  row_count=$((row_count + 1))
  printf '%s: %s — %s\n' "$outcome" "$current_row" "$detail"
  current_row=""
}

note "scratch ${work}"
if command -v go >/dev/null 2>&1; then
  note "bun $(bun --version), $(go version)"
else
  note "bun $(bun --version)"
fi

listener_source="${repo_root}/packages/envoy"
listener_under_test="the listener built from this working copy"
if [[ -n "$base_rev" ]]; then
  base_commit="$(jj -R "$repo_root" --ignore-working-copy log -r "$base_rev" --no-graph -T commit_id 2>/dev/null)" ||
    refuse "jj could not resolve --base-rev ${base_rev} in ${repo_root}"
  [[ "$base_commit" =~ ^[0-9a-f]{40}$ ]] ||
    refuse "--base-rev ${base_rev} resolved to '${base_commit}', which is not one commit id"
  mkdir -p "${work}/base"
  git -C "$repo_root" archive "$base_commit" packages/envoy | tar -x -C "${work}/base" ||
    refuse "git archive ${base_commit} packages/envoy failed"
  listener_source="${work}/base/packages/envoy"
  listener_under_test="the listener built from ${base_rev}"
  note "the listener is built from ${base_rev} (${base_commit}); every client is this working copy's"
fi
readonly listener_source

if [[ -n "$stack_bin" ]]; then
  natsd_exe="${stack_bin}/natsd"
  fixturebuckets_exe="${stack_bin}/fixturebuckets"
  note "natsd and fixturebuckets are in ${stack_bin} (LEGION_ENVOY_STACK_BIN)"
else
  natsd_exe="${work}/bin/natsd"
  fixturebuckets_exe="${work}/bin/fixturebuckets"
  note "building natsd and fixturebuckets from ${repo_root}/packages/envoy"
  build_natsd "${repo_root}/packages/envoy" "$natsd_exe" &&
    build_fixturebuckets "${repo_root}/packages/envoy" "$fixturebuckets_exe" ||
    refuse "go build of natsd or fixturebuckets failed (the reason is above)"
fi
if [[ -n "$listener_bin" ]]; then
  listener_exe="$listener_bin"
  listener_under_test="the listener at ${listener_bin}"
  note "the listener is ${listener_bin} (--listener-bin); every client is this working copy's"
elif [[ -n "$stack_bin" && -z "$base_rev" ]]; then
  listener_exe="${stack_bin}/listener"
  listener_under_test="the listener at ${listener_exe}"
  note "the listener is ${listener_exe} (LEGION_ENVOY_STACK_BIN)"
else
  listener_exe="${work}/bin/listener"
  note "building the listener from ${listener_source}"
  build_listener "$listener_source" "$listener_exe" ||
    refuse "go build of the listener failed (the reason is above)"
fi
readonly natsd_exe fixturebuckets_exe listener_exe listener_under_test
((drop_role_from_copy == 0)) ||
  note "SMOKE_DROP_ROLE_FROM_COPY=1: the live restart row drops its role from the listener's copy of the role claims"

set_natsd_argv "$natsd_exe" "${work}/nats-store" monitor
(exec env -i PATH="$PATH" HOME="${work}/nats-home" "${natsd_argv[@]}") \
  >"${work}/logs/natsd.log" 2>&1 &
service_pids+=($!)
wait_for "$stack_start_timeout" natsd_serving "${work}/logs/natsd.log" ||
  refuse "natsd did not start: $(tail -n 5 "${work}/logs/natsd.log")"
natsd_address "${work}/logs/natsd.log" client nats_address ||
  refuse "natsd named no client address: $(tail -n 5 "${work}/logs/natsd.log")"
natsd_address "${work}/logs/natsd.log" monitor monitor_address ||
  refuse "natsd named no monitor address: $(tail -n 5 "${work}/logs/natsd.log")"
readonly nats_address monitor_address
readonly nats_url="nats://${nats_address}"
note "natsd serves ${nats_url} (monitoring ${monitor_address})"
provision_natsd "$fixturebuckets_exe" "$nats_url" "${work}/logs/fixturebuckets.log" ||
  refuse "fixturebuckets could not provision natsd: $(tail -n 5 "${work}/logs/fixturebuckets.log")"

set_listener_env "$nats_url" "smoke-role-takeover-$$"
listener_env+=(
  ENVOY_SESSION_LIVE_WINDOW="$session_live_window"
  ENVOY_ROLE_CLAIM_REAP_INTERVAL="$role_claim_reap_interval"
)
(exec env -i PATH="$PATH" HOME="${work}/listener-home" "${listener_env[@]}" \
  "$listener_exe") >"${work}/logs/listener.log" 2>&1 &
service_pids+=($!)
wait_for "$stack_start_timeout" listener_addr "${work}/logs/listener.log" ||
  refuse "the listener reported no address it serves on: $(tail -n 5 "${work}/logs/listener.log")"
envoy_url="http://$(listener_addr "${work}/logs/listener.log")"
readonly envoy_url
wait_for "$stack_start_timeout" listener_healthy "$envoy_url" ||
  refuse "the listener did not become healthy: $(tail -n 5 "${work}/logs/listener.log")"
note "the listener is healthy at ${envoy_url}"

# shellcheck source=packages/pi-envoy/scripts/role-takeover/clients.sh
source "${drivers}/clients.sh"

role_for() {
  printf 'smoke-takeover-%s-%s' "$1" "$run_id"
}

session_for() {
  printf 'ses_smoke_%s_%s' "$1" "$run_id"
}

row1_omp() {
  local role session first second
  role="$(role_for r1omp)"
  session="$(session_for r1omp)"
  begin_row "R8 row 1 — an Oh My Pi plugin reload claims under the id that holds the role"
  start_omp omp-reload-1
  send omp-reload-1 "$(jq -nc --arg s "$session" '{op:"start",session:$s,roles:[]}')"
  send omp-reload-1 "$(jq -nc --arg r "$role" '{op:"tool",name:"envoy_role_set",args:{role:$r}}')"
  expect "the first instance holds the role" "$(role_holder "$role")" "$session"
  first="$(instance_id omp-reload-1 "$session")"
  kill -KILL "${client_pid[omp-reload-1]}" 2>/dev/null || true
  wait "${client_pid[omp-reload-1]}" 2>/dev/null || true
  expect_true "the session is still registered after the instance is gone" registered "$session"

  start_omp omp-reload-2
  expect_true "nobody renewed the gone instance's claim inside the live window" \
    wait_for "$listener_wait_timeout" role_unrenewed "$role"
  send omp-reload-2 "$(jq -nc --arg s "$session" --arg r "$role" '{op:"start",session:$s,roles:[$r]}')"
  second="$(instance_id omp-reload-2 "$session")"
  expect "the reloaded instance is another client instance" \
    "$([[ -n "$second" && "$second" != "$first" ]] && echo different || echo same)" "different"
  expect "its claim under the holder's own id is granted" "$(claim_status omp-reload-2 "$session" "")" "200"
  expect "the session keeps the role" "$(role_holder "$role")" "$session"
  expect "the claim names the reloaded instance now" "$(role_instance "$role")" "$second"
  evidence "${session} kept ${role} across a reload from client instance ${first} to ${second}, granted because nobody renewed ${first}'s claim inside the ${session_live_window} live window"
  end_row
  end_scenario
}

row1_claude() {
  local role session state first second
  role="$(role_for r1cc)"
  session="$(session_for r1cc)"
  state="${work}/r1cc-plugin-data"
  begin_row "R8 row 1 — a Claude Code channel server restart claims under the id that holds the role"
  start_claude cc-restart-1 "$session" "$state" "$claude_quiet_heartbeat_ms"
  expect_true "the first channel server registered" wait_for "$listener_wait_timeout" registered "$session"
  send cc-restart-1 "$(jq -nc --arg r "$role" '{op:"tool",name:"envoy_role_set",args:{role:$r}}')"
  expect "the first channel server holds the role" "$(role_holder "$role")" "$session"
  first="$(instance_id cc-restart-1 "$session")"

  sleep "$((live_window_seconds + 2))" # PLANT P1: past the live window
  launch_claude cc-restart-2 "$session" "$state" "$claude_heartbeat_ms"
  claude_started cc-restart-2 120
  send cc-restart-1 '{"op":"kill"}'
  second="$(instance_id cc-restart-2 "$session")"
  expect "the restarted server is another client instance" \
    "$([[ -n "$second" && "$second" != "$first" ]] && echo different || echo same)" "different"
  expect "its first claim, made inside the window, is refused" \
    "$(first_claim_status cc-restart-2 "$session" "$session")" "409"
  expect "that refusal names this very session" \
    "$(first_claim_holder cc-restart-2 "$session" "$session")" "$session"
  claim_granted() {
    [[ "$(claim_status cc-restart-2 "$session" "$session")" == "200" ]]
  }
  expect_true "a later heartbeat's claim is granted once the window has passed with nobody answering for the standing claim" \
    wait_for "$takeover_timeout" claim_granted
  expect "the session keeps the role" "$(role_holder "$role")" "$session"
  expect "the claim names the restarted server now" "$(role_instance "$role")" "$second"
  send cc-restart-2 '{"op":"kill"}'
  expect_true "the session is still registered after the restarted server is killed too" \
    registered "$session"
  evidence "${session} kept ${role} across a channel server restart from client instance ${first} to ${second}: refused 409 naming ${session} inside the ${session_live_window} live window, asked again on each heartbeat, and granted once nobody had renewed ${first}'s claim; the session stayed registered after both servers were killed"
  end_row
  end_scenario
}

row2_fork() {
  local role parent child
  role="$(role_for r2)"
  parent="$(session_for r2parent)"
  child="$(session_for r2child)"
  begin_row "R8 row 2 — an Oh My Pi fork gets its parent's role"
  start_omp omp-fork
  send omp-fork "$(jq -nc --arg s "$parent" '{op:"start",session:$s,roles:[]}')"
  send omp-fork "$(jq -nc --arg r "$role" '{op:"tool",name:"envoy_role_set",args:{role:$r}}')"
  expect "the parent holds the role" "$(role_holder "$role")" "$parent"
  renew_omp omp-fork "$parent"
  sleep "$((live_window_seconds + 2))" # PLANT P9a: past the live window
  send omp-fork "$(jq -nc --arg s "$child" '{op:"switch",session:$s,reason:"fork"}')"
  expect "the fork claims naming its parent" "$(claim_status omp-fork "$child" "$parent")" "200"
  expect "the fork holds the role" "$(role_holder "$role")" "$child"
  expect_true "the parent's entry carried this instance's id" \
    test "$(instance_id omp-fork "$parent")" = "$(instance_id omp-fork "$child")"
  evidence "${child} took ${role} from ${parent}, whose registration named this same client instance $(instance_id omp-fork "$child")"
  end_row
  end_scenario
}

row3_move() {
  local role held moved
  role="$(role_for r3)"
  held="$(session_for r3held)"
  moved="$(session_for r3moved)"
  begin_row "R8 row 3 — an Oh My Pi move to a session whose records name the held role gets it"
  start_omp omp-move
  send omp-move "$(jq -nc --arg s "$held" '{op:"start",session:$s,roles:[]}')"
  send omp-move "$(jq -nc --arg r "$role" '{op:"tool",name:"envoy_role_set",args:{role:$r}}')"
  expect "the first session holds the role" "$(role_holder "$role")" "$held"
  renew_omp omp-move "$held"
  sleep "$((live_window_seconds + 2))" # PLANT P9b: past the live window
  send omp-move "$(jq -nc --arg s "$moved" --arg r "$role" '{op:"switch",session:$s,reason:"resume",roles:[$r]}')"
  expect "the move claims naming the id the role was held under" "$(claim_status omp-move "$moved" "$held")" "200"
  expect "the session moved to holds the role" "$(role_holder "$role")" "$moved"
  evidence "${moved} took ${role} from ${held} inside one client instance $(instance_id omp-move "$moved")"
  end_row
  end_scenario
}

row4_handoff() {
  local role before after state
  role="$(role_for r4)"
  before="$(session_for r4before)"
  after="$(session_for r4after)"
  state="${work}/r4-plugin-data"
  begin_row "R8 row 4 — a Claude Code /clear handoff gets the role"
  start_claude cc-handoff "$before" "$state" "$claude_quiet_heartbeat_ms"
  expect_true "the channel server registered" wait_for "$listener_wait_timeout" registered "$before"
  send cc-handoff "$(jq -nc --arg r "$role" '{op:"tool",name:"envoy_role_set",args:{role:$r}}')"
  expect "the session before the /clear holds the role" "$(role_holder "$role")" "$before"
  sleep "$((live_window_seconds + 2))" # PLANT P9c: past the live window
  send cc-handoff "$(jq -nc --arg s "$after" '{op:"clear",session:$s}')"
  wait_for "$listener_wait_timeout" made_claim cc-handoff "$after" "$before" || true
  expect_true "the deregistration removed this process's own entry" unregistered "$before"
  expect "the claim naming the pre-/clear id is granted" "$(claim_status cc-handoff "$after" "$before")" "200"
  expect "the session after the /clear holds the role" "$(role_holder "$role")" "$after"
  evidence "${after} took ${role} from ${before}, whose entry this process deregistered as client instance $(instance_id cc-handoff "$after") (the listener answered deleted=$(delete_answer cc-handoff "$before" deleted))"
  end_row
  end_scenario
}

row5_omp() {
  local role x left topic instance_a instance_b
  role="$(role_for r5omp)"
  x="$(session_for r5x)"
  left="$(session_for r5left)"
  topic="notifications.role.${role}"
  begin_row "INFRA-783 — a second Oh My Pi process in the live holder's session is refused the role"
  start_omp omp-a
  send omp-a "$(jq -nc --arg s "$x" '{op:"start",session:$s,roles:[]}')"
  send omp-a "$(jq -nc --arg r "$role" '{op:"tool",name:"envoy_role_set",args:{role:$r}}')"
  expect "process A holds the role under X" "$(role_holder "$role")" "$x"
  instance_a="$(instance_id omp-a "$x")"
  start_omp omp-b
  renew_omp omp-a "$x"
  sleep "$((live_window_seconds + 2))" # PLANT P2: past the live window
  send omp-b "$(jq -nc --arg s "$x" --arg r "$role" '{op:"start",session:$s,roles:[$r]}')"
  instance_b="$(instance_id omp-b "$x")"
  expect "process B is another client instance" \
    "$([[ -n "$instance_b" && "$instance_b" != "$instance_a" ]] && echo different || echo same)" "different"
  expect "process B registered X last" \
    "$([[ "$(registered_at omp-b "$x")" -gt "$(registered_at omp-a "$x")" ]] && echo later || echo earlier)" "later"
  expect "process B's claim under X is refused" "$(claim_status omp-b "$x" "")" "409"
  expect "the refusal names X as the holder" "$(claim_holder omp-b "$x" "")" "$x"
  expect "process A keeps the role" "$(role_claim_holder "$role")" "$x"
  expect "the claim names A's process" "$(role_claim_instance "$role")" "$instance_a"
  evidence "${x} kept ${role} with client instance ${instance_a}, which answers for the claim; ${instance_b}, which resumed ${x} and registered it last, was refused 409 naming ${x}"
  end_row

  begin_row "INFRA-783 — the second process is granted the role once the holder stops renewing its claim"
  granted_after_asking() {
    [[ "$(claim_status omp-b "$x" "")" == 200 ]] && return 0
    send omp-b '{"op":"heartbeat"}'
    return 1
  }
  poll_until "$takeover_timeout" 1 granted_after_asking || true
  expect "process B's claim under X is granted" "$(claim_status omp-b "$x" "")" "200"
  expect "the role is still held under X" "$(role_holder "$role")" "$x"
  expect "the listener names B's process as the one holding it now" "$(role_instance "$role")" "$instance_b"
  evidence "${instance_b} took ${role} under ${x} once ${instance_a} had left its claim unrenewed past the ${session_live_window} live window, asking again on each heartbeat pass while ${x} stayed live"
  end_row

  begin_row "INFRA-783 — a release from the process that no longer holds the claim frees nothing"
  send omp-a "$(jq -nc --arg s "$left" '{op:"switch",session:$s,reason:"new",roles:[null]}')"
  expect_true "process A handed the role topic back" \
    wait_for "$listener_wait_timeout" released omp-a "$x" "$topic"
  expect "the listener took the release" "$(release_status omp-a "$x" "$topic")" "200"
  expect "the release named A's process" "$(release_instance omp-a "$x" "$topic")" "$instance_a"
  expect "A's deregistration of X removed nothing either" "$(delete_answer omp-a "$x" deleted)" "false"
  expect "the role's claim still names X" "$(role_claim_holder "$role")" "$x"
  expect "and B's process" "$(role_claim_instance "$role")" "$instance_b"
  evidence "${instance_a} handed ${topic} back for ${x} and left the id; ${instance_b}'s claim of ${role} stood through it"
  end_row
  end_scenario
}

row6_predecessor() {
  local role q p z z2 instance_c instance_d
  role="$(role_for r6)"
  q="$(session_for r6q)"
  p="$(session_for r6p)"
  z="$(session_for r6z)"
  z2="$(session_for r6z2)"
  begin_row "R8 row 5 (A5 scenario 1) — an Oh My Pi claim naming a predecessor live inside another client instance is refused"
  start_omp omp-d
  send omp-d "$(jq -nc --arg s "$q" '{op:"start",session:$s,roles:[]}')"
  send omp-d "$(jq -nc --arg r "$role" '{op:"tool",name:"envoy_role_set",args:{role:$r}}')"
  send omp-d "$(jq -nc --arg s "$p" --arg r "$role" '{op:"switch",session:$s,reason:"resume",roles:[$r]}')"
  expect "process D moved the role from Q to P" "$(role_holder "$role")" "$p"
  instance_d="$(instance_id omp-d "$p")"

  start_omp omp-c
  tick_omp omp-d "$p"
  send omp-c "$(jq -nc --arg s "$p" '{op:"start",session:$s,roles:[]}')"
  tick_omp_stop omp-d
  instance_c="$(instance_id omp-c "$p")"
  expect "process C is another client instance" \
    "$([[ -n "$instance_c" && "$instance_c" != "$instance_d" ]] && echo different || echo same)" "different"
  sleep "$((live_window_seconds + 2))" # PLANT P3: past the live window
  send omp-c "$(jq -nc --arg s "$z" --arg r "$role" '{op:"switch",session:$s,reason:"fork",roles:[$r]}')"
  expect "process C's fork claim naming P is refused" "$(claim_status omp-c "$z" "$p")" "409"
  expect "the refusal names P as the holder" "$(claim_holder omp-c "$z" "$p")" "$p"
  expect "process D keeps the role" "$(role_claim_holder "$role")" "$p"
  expect "the claim names D's process" "$(role_claim_instance "$role")" "$instance_d"
  evidence "${z} was refused ${role} (409 naming ${p}), whose entry is live inside client instance ${instance_d}; ${instance_c}, which had resumed ${p}, did not take it"
  end_row

  begin_row "A5 — a refused Oh My Pi process stays registered"
  expect_true "the refused session is registered" registered "$z"
  expect "P's registration stayed with D when C left it" "$(delete_answer omp-c "$p" deleted)" "false"
  evidence "${z} is in the listener's registry with no role, and ${p}, which this process left, stayed registered to ${instance_d}"
  end_row

  begin_row "R8 row 5 — an Oh My Pi move in the refused process is refused too"
  tick_omp omp-d "$p"
  send omp-c "$(jq -nc --arg s "$z2" --arg r "$role" '{op:"tree",session:$s,roles:[$r]}')"
  tick_omp_stop omp-d
  expect "process C's move claim naming P is refused" "$(claim_status omp-c "$z2" "$p")" "409"
  expect "the refusal names P as the holder" "$(claim_holder omp-c "$z2" "$p")" "$p"
  expect "process D keeps the role" "$(role_claim_holder "$role")" "$p"
  evidence "${z2} was refused ${role} (409 naming ${p}) in the same process that was refused for ${z}"
  end_row

  begin_row "A5 — after the holder exits, the refused Oh My Pi process takes the role on its next session event"
  send omp-d '{"op":"shutdown"}'
  expect_true "process D's session left the registry when it shut down" \
    wait_for "$listener_wait_timeout" unregistered "$p"
  send omp-c "$(jq -nc --arg s "$z2" --arg r "$role" '{op:"tree",session:$s,roles:[$r]}')"
  expect "the claim the refused process makes now is granted" "$(claim_status omp-c "$z2" "")" "200"
  expect "the refused process now holds the role" "$(role_holder "$role")" "$z2"
  expect "the listener names C's process as the one holding it" "$(role_instance "$role")" "$instance_c"
  evidence "${z2} took ${role} on its next session event once ${p} had left the registry"
  end_row
  end_scenario
}

row5_claude() {
  local role x x2 state record instance_a instance_b
  role="$(role_for r5cc)"
  x="$(session_for r5ccx)"
  x2="$(session_for r5ccx2)"
  state="${work}/r5cc-plugin-data"
  record="${state}/roles/${x}.json"
  begin_row "INFRA-783 — a second Claude Code channel server in the live holder's session is refused the role"
  start_claude cc-a "$x" "$state" "$claude_quiet_heartbeat_ms"
  expect_true "process A's channel server registered" wait_for "$listener_wait_timeout" registered "$x"
  send cc-a "$(jq -nc --arg r "$role" '{op:"tool",name:"envoy_role_set",args:{role:$r}}')"
  expect "process A holds the role under X" "$(role_holder "$role")" "$x"
  instance_a="$(instance_id cc-a "$x")"
  sleep "$((live_window_seconds + 2))" # PLANT P5: past the live window
  launch_claude cc-b "$x" "$state" "$claude_quiet_heartbeat_ms"
  claude_started cc-b 120
  instance_b="$(instance_id cc-b "$x")"
  expect "process B is another client instance" \
    "$([[ -n "$instance_b" && "$instance_b" != "$instance_a" ]] && echo different || echo same)" "different"
  expect "process B's claim under X is refused" "$(first_claim_status cc-b "$x" "$x")" "409"
  expect "the refusal names X as the holder" "$(first_claim_holder cc-b "$x" "$x")" "$x"
  expect "process A keeps the role" "$(role_claim_holder "$role")" "$x"
  expect "the claim names A's process" "$(role_claim_instance "$role")" "$instance_a"
  expect_true "the refused server kept the role record of X, which is the live holder's" test -f "$record"
  evidence "${x} kept ${role} with client instance ${instance_a}; ${instance_b}, which resumed ${x}, was refused 409 naming ${x} and left the record of ${x} where its writer can still use it"
  end_row

  begin_row "R8 row 5 (A5 scenario 2) — a Claude Code /clear handoff naming a predecessor live inside another client instance is refused"
  send cc-b "$(jq -nc --arg t "notifications.team.smoke-takeover-${run_id}" \
    '{op:"repeat",name:"envoy_subscribe",args:{topics:[$t]},everyMs:250}')"
  registered_last() {
    [[ "$(registered_at cc-b "$x")" -gt "$(registered_done_at cc-a "$x")" ]]
  }
  expect_true "process B registered X last" wait_for "$listener_wait_timeout" registered_last
  send cc-a "$(jq -nc --arg s "$x2" '{op:"clear",session:$s}')"
  wait_for "$listener_wait_timeout" made_claim cc-a "$x2" "$x" || true
  wait_for 15 made_claim cc-a "$x2" "" || true
  expect "process B's entry stayed: A's deregistration of X removed nothing" "$(delete_answer cc-a "$x" deleted)" "false"
  expect "the listener said why it stayed" "$(delete_answer cc-a "$x" reason)" "the registration belongs to another client instance"
  expect "process A registered its new id" \
    "$([[ "$(registered_at cc-a "$x2")" -gt 0 ]] && echo registered || echo no)" "registered"
  expect "A's handoff claim naming X is refused" "$(claim_status cc-a "$x2" "$x")" "409"
  expect "the refusal names X as the holder" "$(claim_holder cc-a "$x2" "$x")" "$x"
  expect "A's re-assertion under its new id is refused too" "$(claim_status cc-a "$x2" "")" "409"
  expect "the role stays under X" "$(role_claim_holder "$role")" "$x"
  expect_true "the role record of X survived both refusals" test -f "$record"
  evidence "${x2} was refused ${role} twice (409 naming ${x}), whose entry is live inside client instance ${instance_b}; the claim of ${role} stayed under ${x}"
  send cc-b '{"op":"repeat-stop"}'
  send cc-b '{"op":"repeat-wait"}'
  end_row
  end_scenario
}

kv_log=""
start_kv_watch() {
  kv_log="${work}/kv-$1.jsonl"
  : >"$kv_log"
  (exec env -i PATH="$PATH" HOME="${work}/bun-home" TMPDIR="${TMPDIR:-/tmp}" \
    bun "${drivers}/kv-watch.ts" --nats "$nats_url" --bucket envoy_roles --out "$kv_log") \
    >"${work}/logs/kv-$1.log" 2>&1 &
  scenario_pids+=($!)
  wait_for 30 grep -qx 'kv-watch ready' "${work}/logs/kv-$1.log" ||
    refuse "the role bucket watch did not start: $(tail -n 5 "${work}/logs/kv-$1.log")"
}

kv_deleted() {
  jq -r -s --arg s "$1" --arg when "$2" '
    (to_entries | map(select(.value.op == "PUT" and .value.record.holder_session_id == $s))) as $claims
    | ($claims | map(select(.value.record.handed_back == true)) | first | .key) as $mark
    | ($claims | first | .value.subject) as $key
    | if $mark == null then "no" else
        [to_entries[] | select(.value.subject == $key and (.value.op == "DEL" or .value.op == "PURGE"))
          | select(if $when == "before" then .key < $mark else .key > $mark end)]
        | if length > 0 then "yes" else "no" end
      end' "$kv_log" 2>/dev/null
}

kv_wrote() {
  jq -e -s --arg s "$1" --arg i "$2" --argjson marked "$3" \
    'any(.[]; .op == "PUT" and .record.holder_session_id == $s
      and (.record.client_instance_id // "") == $i and (.record.handed_back // false) == $marked)' \
    "$kv_log" >/dev/null 2>&1
}

kv_first_instance() {
  jq -r -s --arg s "$1" \
    '[.[] | select(.op == "PUT" and .record.holder_session_id == $s)] | first
     | if . == null then "<none written>" else (.record.client_instance_id // "") end' \
    "$kv_log" 2>/dev/null
}

expect_marked_or_reaped() {
  local looked marked_claim
  looked="$(listener_get "/v1/roles/$1")"
  marked_claim="$(jq -r --arg s "$2" --arg i "$3" \
    'if .holder == $s and .client_instance_id == $i and .handed_back == true
       and (.reason // "holder_lapsed") == "holder_lapsed" and (.claim_released // false) == false
     then "marked" else (.reason // "") end' "${work}/answer.json")"
  if [[ "$looked" == 404 && "$marked_claim" == unclaimed ]]; then
    expect_true "the watch recorded the delete of the marked claim" \
      wait_for "$listener_wait_timeout" kv_mark_settled "$2"
  else
    expect "the lookup reports the claim, still the holder's process's, with the hand-back" "$marked_claim" "marked"
  fi
  expect "nothing renewed the marked claim, and nothing freed it inside the live window of its last renewal" \
    "$(kv_mark_kept "$2")" "kept"
}

kv_mark_outcome() {
  jq -r -s --arg s "$1" --argjson window "$((live_window_seconds * 1000))" '
    to_entries as $all
    | ($all | map(select(.value.op == "PUT" and .value.record.holder_session_id == $s
        and .value.record.handed_back == true)) | first) as $mark
    | if $mark == null then "unmarked" else
        $mark.value.subject as $key
        | ($mark.value.record.grant_id // "") as $grant
        | ($mark.value.record.renewed_at // 0) as $renewed
        | (if $renewed > 0 then $renewed else ($mark.value.record.claimed_at // 0) end) as $last
        | ($all | map(select(.key > $mark.key and .value.subject == $key))) as $later
        | if ($later | any(.value.op == "PUT" and (.value.record.grant_id // "") == $grant
              and (.value.record.renewed_at // 0) != $renewed)) then "renewed"
          else
            ($later | map(select(.value.op == "DEL" or .value.op == "PURGE")) | first) as $deleted
            | if $deleted == null then "held"
              elif ($deleted.value.stored - $last) < $window then "early \($deleted.value.stored - $last)"
              else "reaped \($deleted.value.stored - $last)" end
          end
      end' "$kv_log" 2>/dev/null
}

kv_mark_settled() {
  case "$(kv_mark_outcome "$1")" in
    reaped* | early* | renewed*) return 0 ;;
  esac
  return 1
}

kv_mark_kept() {
  local outcome
  outcome="$(kv_mark_outcome "$1")"
  case "$outcome" in
    held | reaped*) printf 'kept' ;;
    *) printf '%s' "$outcome" ;;
  esac
}

old_registrar=""
old_registrar_started=0
old_registrar_stopped=0
start_old_registrar() {
  local session="$1" instance="$2" log="$3"
  old_registrar_started="$(date +%s%3N)"
  (
    answer_file="${log}.answer.json"
    while :; do
      printf '%s %s\n' "$(old_register "$session" "$instance")" "$(date +%s%3N)" >>"$log"
      sleep 0.25
    done
  ) &
  old_registrar=$!
  scenario_pids+=("$old_registrar")
}

stop_old_registrar() {
  old_registrar_stopped="$(date +%s%3N)"
  stop_pid "$old_registrar"
}

registrations_kept() {
  awk -v window="$((live_window_seconds * 1000))" -v start="$old_registrar_started" \
    -v stop="$old_registrar_stopped" '
    $1 == "200" { if ($2 - last > gap) gap = $2 - last; last = $2; taken++; next }
    $1 != "503" { other++ }
    BEGIN { last = start }
    END {
      if (stop - last > gap) gap = stop - last
      if (taken == 0) print "no registration taken"
      else if (other > 0) print other " answered neither 200 nor 503"
      else if (gap >= window) print "a span of " gap " ms with no registration taken"
      else print "kept"
    }' "$1" 2>/dev/null
}

row7_handback_mark() {
  local role session topic instance claims
  role="$(role_for r7)"
  session="$(session_for r7)"
  topic="notifications.role.${role}"
  begin_row "INFRA-783 — an older client's hand-back marks a live holder's claim, which the holder claims back at its next heartbeat"
  start_omp omp-handback
  send omp-handback "$(jq -nc --arg s "$session" '{op:"start",session:$s,roles:[]}')"
  send omp-handback "$(jq -nc --arg r "$role" '{op:"tool",name:"envoy_role_set",args:{role:$r}}')"
  expect "the holder holds the role" "$(role_claim_holder "$role")" "$session"
  instance="$(instance_id omp-handback "$session")"
  start_kv_watch r7
  renew_omp omp-handback "$session"
  claims="$(claim_count omp-handback "$session" "")"
  expect "the old client's hand-back of the role's lane topic is taken" \
    "$(old_handback "$session" "$topic")" "200"
  expect "it removed no topic: the lane topic is the live holder's" \
    "$(jq -c '.removed' "${work}/answer.json")" "[]"
  marked() {
    kv_wrote "$session" "$instance" true
  }
  expect_true "the listener wrote the mark onto the holder's claim, which still names the holder's process" \
    wait_for "$listener_wait_timeout" marked
  expect "it deleted nothing of the claim before the mark" "$(kv_deleted "$session" before)" "no"
  expect_marked_or_reaped "$role" "$session" "$instance"

  claimed_again() {
    [[ "$(claim_count omp-handback "$session" "")" -gt "$claims" ]]
  }
  unmarked() {
    [[ "$(role_claim_holder "$role")" == "$session" && "$(role_claim_field "$role" handed_back)" != true ]]
  }
  sleep "$((live_window_seconds + 2))" # PLANT P10: past the live window
  renew_omp omp-handback "$session"
  expect_true "the holder claimed the role again on that heartbeat" \
    wait_for "$listener_wait_timeout" claimed_again
  expect "that claim is granted" "$(claim_status omp-handback "$session" "")" "200"
  expect_true "the lookup no longer reports the mark" wait_for "$listener_wait_timeout" unmarked
  expect "nothing renewed the marked claim, and nothing freed it inside the live window of its last renewal" \
    "$(kv_mark_kept "$session")" "kept"
  expect "the holder's own process holds the role" "$(role_claim_instance "$role")" "$instance"
  tick_omp omp-handback "$session"
  expect "a message on the role lane reaches that holder" \
    "$(listener_post /v1/messages/publish "$(jq -nc --arg t "$topic" \
      '{topic:$t,message:"a message for the role'"'"'s holder"}')")" "200"
  expect "the listener forwarded it to this holder" "$(jq -r '.holder // ""' "${work}/answer.json")" "$session"
  tick_omp_stop omp-handback
  evidence "an old client's hand-back of ${topic} marked ${session}'s claim of ${role} handed back without freeing it, and client instance ${instance} claimed the role again on its next heartbeat, cleared the mark and took the lane's next message"
  end_row
  end_scenario
}

row8_handback_frees() {
  local role session instance topic registrations
  role="$(role_for r8)"
  session="$(session_for r8)"
  instance="oldclient${run_id}"
  topic="notifications.role.${role}"
  registrations="${work}/r8-registrations.txt"
  begin_row "INFRA-783 — an older client's hand-back frees the role a live window and up to one reap interval later while that client still runs"
  start_kv_watch r8
  expect "the old client registers" "$(old_register "$session" "$instance")" "200"
  expect "its claim, which states no process, is granted" "$(old_claim "$session" "$role" "")" "200"
  written() {
    [[ "$(kv_first_instance "$session")" != "<none written>" ]]
  }
  expect_true "the listener wrote the claim" wait_for "$listener_wait_timeout" written
  expect "the claim it wrote names no process" "$(kv_first_instance "$session")" ""
  expect "its next registration is taken" "$(old_register "$session" "$instance")" "200"
  adopted() {
    kv_wrote "$session" "$instance" false
  }
  expect_true "that registration adopted the claim for its own process" \
    wait_for "$listener_wait_timeout" adopted
  start_old_registrar "$session" "$instance" "$registrations"
  expect "the hand-back of the role's lane topic is taken" "$(old_handback "$session" "$topic")" "200"
  expect "it removed no topic: the claim names a process this release cannot be" \
    "$(jq -c '.removed' "${work}/answer.json")" "[]"
  marked() {
    kv_wrote "$session" "$instance" true
  }
  expect_true "the listener wrote the mark onto the claim, which still names the client's process" \
    wait_for "$listener_wait_timeout" marked
  expect "it deleted nothing of the claim before the mark" "$(kv_deleted "$session" before)" "no"
  expect_marked_or_reaped "$role" "$session" "$instance"
  kill -STOP "$old_registrar" # PLANT P8: the registrar pauses past the live window
  sleep "$((live_window_seconds + 2))" # PLANT P8: past the live window
  kill -CONT "$old_registrar"

  role_freed() {
    [[ "$(role_reason "$role")" == "unclaimed" ]]
  }
  expect_true "the role came free after the hand-back while the client went on registering" \
    poll_until "$takeover_timeout" 1 role_freed
  expect_true "the watch recorded the delete of the marked claim" \
    wait_for "$listener_wait_timeout" kv_mark_settled "$session"
  expect "the reaper deleted the marked claim one live window or more after its last renewal, and nothing renewed it first" \
    "$(kv_mark_outcome "$session" | cut -d ' ' -f 1)" "reaped"
  expect "it names no holder" "$(role_holder "$role")" ""
  expect_true "the old client is registering still" registered "$session"
  stop_old_registrar
  expect "the old client's own loop kept its session registered throughout" "$(registrations_kept "$registrations")" "kept"
  evidence "${session}, registering as client instance ${instance} throughout ($(awk '$1 == "200"' "$registrations" | wc -l) registrations of its own loop taken, $(awk '$1 == "503"' "$registrations" | wc -l) answered register again), lost ${role} after the hand-back of ${topic} marked its claim: the watch recorded the mark, then the reaper's delete $(kv_mark_outcome "$session" | cut -d ' ' -f 2) ms after the claim's last renewal (live window ${session_live_window}, reap interval ${role_claim_reap_interval}), and no renewal of the marked claim between"
  end_row
}

row9_no_instance() {
  local role session held index registrations
  role="$(role_for r9)"
  session="$(session_for r9)"
  registrations="${work}/r9-registrations.txt"
  begin_row "INFRA-783 — a client that states no process keeps its role across several live windows"
  expect "the old client registers with no client_instance_id" "$(old_register "$session" "")" "200"
  expect "its claim, which states no process either, is granted" "$(old_claim "$session" "$role" "")" "200"
  expect "the claim is this session's" "$(role_claim_holder "$role")" "$session"
  expect "the claim names no process" "$(role_claim_instance "$role")" ""
  start_old_registrar "$session" "" "$registrations"
  held=held
  for ((index = 0; index < 3 * live_window_seconds; index++)); do
    ((index != 2)) || kill -STOP "$old_registrar" # PLANT P7: the registrar pauses past the live window
    ((index != 2 + live_window_seconds + 2)) || kill -CONT "$old_registrar"
    sleep 1
    [[ "$(role_holder "$role")" == "$session" ]] || held=lost
  done
  expect "the role was held at every second of three live windows" "$held" "held"
  expect "the role is still this session's" "$(role_holder "$role")" "$session"
  stop_old_registrar
  expect "the client's own loop kept its session registered throughout" "$(registrations_kept "$registrations")" "kept"
  expect "its claim still names no process" "$(role_claim_instance "$role")" ""
  expect "no hand-back marked it" "$(role_claim_field "$role" handed_back)" ""
  evidence "${session} held ${role} through $((3 * live_window_seconds))s, three ${session_live_window} live windows, of registrations that state no client_instance_id at all ($(awk '$1 == "200"' "$registrations" | wc -l) of its own loop taken), its claim naming no process throughout"
  end_row
}

row10_live_restart() {
  local role session first second registered deadline writes=0 dropped=0 drop_status
  local lookup_status lookup_holder list_status listed now agreed=0 reads=0 verdict
  local metrics since_drop=""
  role="$(role_for r10)"
  session="$(session_for r10)"
  begin_row "INFRA-2747 — after a restart under the holder's own id, the role lookup and the session listing name the same holder within ${live_restart_window}s"
  start_omp omp-restart-1
  send omp-restart-1 "$(jq -nc --arg s "$session" '{op:"start",session:$s,roles:[]}')"
  send omp-restart-1 "$(jq -nc --arg r "$role" '{op:"tool",name:"envoy_role_set",args:{role:$r}}')"
  expect "the first process holds the role" "$(role_holder "$role")" "$session"
  first="$(instance_id omp-restart-1 "$session")"
  kill -KILL "${client_pid[omp-restart-1]}" 2>/dev/null || true
  wait "${client_pid[omp-restart-1]}" 2>/dev/null || true
  expect_true "the session is still registered after its process was killed" registered "$session"

  start_omp omp-restart-2
  expect_true "nobody renewed the killed process's claim inside the live window" \
    wait_for "$listener_wait_timeout" role_unrenewed "$role"
  send omp-restart-2 "$(jq -nc --arg s "$session" --arg r "$role" '{op:"start",session:$s,roles:[$r]}')"
  second="$(instance_id omp-restart-2 "$session")"
  registered="$(first_registered_at omp-restart-2 "$session")"
  deadline=$((registered + live_restart_window * 1000))
  expect_true "the new process registered the session" test "$registered" -gt 0
  expect "the new process is another client instance" \
    "$([[ -n "$second" && "$second" != "$first" ]] && echo different || echo same)" "different"
  expect "its claim under the holder's own id is granted" "$(claim_status omp-restart-2 "$session" "")" "200"

  listed_holders() {
    jq -r --arg r "$role" '[.[] | select(any((.roles // [])[]; . == $r)) | .session_id] | join(",")' \
      "${work}/answer.json" 2>/dev/null || true
  }

  if ((drop_role_from_copy == 1)); then
    writes="$(claim_writes omp-restart-2 "$session")"
    drop_status="$(listener_post "/debug/role-copy/drop?role=${role}" '{}')"
    dropped="$(now_ms)"
    expect "the listener serves POST /debug/role-copy/drop and took the role out of its copy of the role claims" \
      "$([[ "$drop_status" == 2?? ]] && echo 2xx || echo "$drop_status")" "2xx"
    if [[ "$drop_status" != 2?? ]]; then
      note "   the drop route answered: $(head -c 300 "${work}/answer.json" 2>/dev/null | tr -d '\n')"
      end_row
      end_scenario
      return 0
    fi
    note "   the drop answered $(elapsed "$registered" "$dropped") after the new process's first registration"
    list_status="$(listener_get "/v1/sessions?include=unresponsive")"
    listed="$(listed_holders)"
    expect "the drop took the role out of the session listing" \
      "${list_status} naming ${listed:-nobody}" "200 naming nobody"
  fi

  while :; do
    lookup_status="$(listener_get "/v1/roles/${role}")"
    lookup_holder=""
    if [[ "$lookup_status" == 200 || "$lookup_status" == 404 ]]; then
      lookup_holder="$(jq -r '.holder // ""' "${work}/answer.json" 2>/dev/null || true)"
    fi
    list_status="$(listener_get "/v1/sessions?include=unresponsive")"
    listed=""
    [[ "$list_status" != 200 ]] || listed="$(listed_holders)"
    now="$(now_ms)"
    reads=$((reads + 1))
    if [[ ("$lookup_status" == 200 || "$lookup_status" == 404) && "$list_status" == 200 &&
      "$lookup_holder" == "$listed" ]]; then
      ((now > deadline)) || agreed=$now
      break
    fi
    ((now < deadline)) || break
    sleep 1
  done
  if ((agreed > 0)); then
    verdict="the same holder"
    ((dropped == 0)) || since_drop=" and $(elapsed "$dropped" "$agreed") after the drop"
    note "   the lookup (${lookup_status}) and the listing (${list_status}) named ${lookup_holder:-nobody} $(elapsed "$registered" "$agreed") after the new process's first registration${since_drop}, at reading ${reads}"
  else
    verdict="lookup ${lookup_status} naming ${lookup_holder:-nobody} and listing ${list_status} naming ${listed:-nobody} $(elapsed "$registered" "$now") after the first registration"
  fi
  expect "the role lookup and the session listing name the same holder within ${live_restart_window}s of the new process's first registration" \
    "$verdict" "the same holder"
  ((dropped == 0)) ||
    expect "the restarted process sent no registration and no claim after the drop" \
      "$(claim_writes omp-restart-2 "$session")" "$writes"

  note "   the listener's /healthz role_claim_repair: $(curl -sS --max-time "$curl_max_time" "${envoy_url}/healthz" 2>/dev/null |
    jq -c '.role_claim_repair // "absent"' 2>/dev/null)"
  metrics="$(curl -sS --max-time "$curl_max_time" "${envoy_url}/metrics" 2>/dev/null |
    grep '^envoy_role_claim_repair_' | paste -sd ';' - || true)"
  note "   its /metrics: ${metrics:-no envoy_role_claim_repair_* sample}"
  if ((dropped == 0)); then
    evidence "${session} restarted from client instance ${first} to ${second}, which took ${role} back once the live window passed; $(elapsed "$registered" "$agreed") after that process's first registration the lookup (${lookup_status}) and the listing (${list_status}) both named ${lookup_holder:-nobody}"
  else
    evidence "${session} restarted from client instance ${first} to ${second}, which took ${role} back once the live window passed; the row then took ${role} out of the listener's copy and sent that process nothing more, and $(elapsed "$registered" "$agreed") after its first registration ($(elapsed "$dropped" "$agreed") after the drop) the lookup (${lookup_status}) and the listing (${list_status}) both named ${lookup_holder:-nobody}"
  fi
  end_row
  end_scenario
}

started_at=$SECONDS
for row in "${rows[@]}"; do
  "$row"
done
note "every row is driven; the rows took $((SECONDS - started_at))s"

printf '\n'
if ((${#failed_rows[@]} > 0)); then
  printf 'did not hold: %s\n' "${failed_rows[@]}"
  printf '\n'
  printf 'SMOKE ROLE TAKEOVER FAIL: %d of %d rows did not hold against %s\n' \
    "${#failed_rows[@]}" "$row_count" "$listener_under_test"
  exit 1
fi
passed=1
printf 'SMOKE ROLE TAKEOVER PASS: all %d rows held against %s\n' \
  "$row_count" "$listener_under_test"
