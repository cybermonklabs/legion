#!/usr/bin/env bash
# shellcheck disable=SC2317,SC2329,SC2119 # cleanup is trap-invoked; start_listener takes extra environment only when given one
set -euo pipefail
unset NATS_NKEY_SEED NATS_NKEY_SEED_FILE

usage() {
  cat <<'EOF'
Usage: e2e-refill.sh [--scenario reread|interrupt|refuse|recreate-live|all]
                     [--interrupt-by stop|restart|both]
                     [--binaries <dir>] [--listener-bin <path>] [--natsd-bin <path>]
                     [--out <dir>] [--during-refuse <command>] [--after-refuse <command>]

Run the listener and a throwaway NATS server and prove, per scenario:
  reread         a recreated bucket's re-read keeps every record until it completes (session
                 bucket, interest bucket, and a recreate with an identical record set)
  interrupt      a re-read that NATS interrupts removes nothing and is read again by the listener
                 itself (stop: SIGSTOP until the stopped read times out, 2 s into it in the test
                 build of the listener this mode starts, which reads again 500 ms later; restart:
                 kill and start NATS again)
  refuse         both lists answer the refilling 503 or a complete 200 during boot; the refilling
                 503, with no gauge sample, once NATS has been down past the 2-minute stale bound,
                 then a complete 200 once it is back; 200 [] and a 0 sample for empty buckets
  recreate-live  a session bucket recreated under a running listener, well before the next
                 self-health tick, is found and read by the watcher itself before that tick; no
                 list answer lacks a record of the old copy, or shows part of the new bucket while
                 the copy claims to follow it (an old stream shorter than the new one, and one
                 longer)

Options:
  --binaries <dir>             run refillrig, fixturebuckets, loopbackhost, the listener,
                               listener-quick-reread and natsd of this directory, built from this
                               checkout (the Bazel target's e2e_refill_binaries), and build none,
                               so go is not needed; the directory must share no tree with --out
  --listener-bin, --natsd-bin  run these binaries instead of building them from this checkout or
                               taking them from --binaries. The listener must log "self-health
                               monitor started"; natsd must honor -a and -p. A given listener runs
                               the interrupt(stop) phase too, at its own build's waits (a 10 s scan
                               idle timeout and a 5 s wait to read again in a production build).
  --out <dir>                  evidence directory (default $TEST_UNDECLARED_OUTPUTS_DIR/envoy-e2e-refill
                               under a Bazel test, else $TMPDIR/envoy-e2e-refill); its contents
                               are replaced
  --during-refuse <command>    run with bash -c while both lists refuse with NATS down, with
                               ENVOY_URL and the REFILL_RIG_* variables exported; its output goes
                               to <out>/refuse/during-refuse.log and NATS restarts once it exits
  --after-refuse <command>     the same, once both lists answer complete again
                               (<out>/refuse/after-refuse.log)

Exit status: 0 every verdict PASS, 1 a FAIL, 4 an INVALID and no FAIL, 2 usage, 3 environment.
Ports: E2E_REFILL_NATS_PORT (14232), E2E_REFILL_PORT (19030).
EOF
}

scenario=all
interrupt_by=both
listener_bin=""
natsd_bin=""
binaries=""
out_dir="${TEST_UNDECLARED_OUTPUTS_DIR:-${TMPDIR:-/tmp}}/envoy-e2e-refill"
during_refuse=""
after_refuse=""
while (($#)); do
  case "$1" in
    --help | -h)
      usage
      exit 0
      ;;
    --scenario | --interrupt-by | --binaries | --listener-bin | --natsd-bin | --out | --during-refuse | --after-refuse)
      if (($# < 2)); then
        printf 'ERR: %s needs a value\n' "$1" >&2
        usage >&2
        exit 2
      fi
      case "$1" in
        --scenario) scenario=$2 ;;
        --interrupt-by) interrupt_by=$2 ;;
        --binaries) binaries=$2 ;;
        --listener-bin) listener_bin=$2 ;;
        --natsd-bin) natsd_bin=$2 ;;
        --out) out_dir=$2 ;;
        --during-refuse) during_refuse=$2 ;;
        --after-refuse) after_refuse=$2 ;;
      esac
      shift 2
      ;;
    *)
      printf 'ERR: unknown option: %s\n' "$1" >&2
      usage >&2
      exit 2
      ;;
  esac
done
case "$scenario" in
  reread | interrupt | refuse | recreate-live | all) ;;
  *)
    printf 'ERR: unknown scenario: %s\n' "$scenario" >&2
    exit 2
    ;;
esac
case "$interrupt_by" in
  stop | restart | both) ;;
  *)
    printf 'ERR: unknown --interrupt-by: %s\n' "$interrupt_by" >&2
    exit 2
    ;;
esac
shard_index=""
if [[ "${TEST_TOTAL_SHARDS:-1}" != 1 ]]; then
  if [[ "${TEST_TOTAL_SHARDS}" != 2 || "${TEST_SHARD_INDEX:-}" != [01] || "$scenario" != all ]]; then
    printf 'ERR: expected two refill shards of --scenario all\n' >&2
    exit 2
  fi
  shard_index=$TEST_SHARD_INDEX
  : >"${TEST_SHARD_STATUS_FILE:?Bazel must supply TEST_SHARD_STATUS_FILE}"
fi
for binary in "$listener_bin" "$natsd_bin"; do
  if [[ -n "$binary" && ! -x "$binary" ]]; then
    printf 'ERR: not an executable: %s\n' "$binary" >&2
    exit 2
  fi
done
resolve() {
  resolved="$(realpath -m -- "$1" && printf x)" || return 1
  resolved=${resolved%$'\n'x}
}

if [[ -n "$binaries" ]]; then
  if [[ ! -d "$binaries" ]]; then
    printf 'ERR: --binaries names no directory: %s\n' "$binaries" >&2
    exit 2
  fi
  resolve "$binaries" || exit 2
  binaries=$resolved
  given=(refillrig fixturebuckets loopbackhost)
  [[ -n "$listener_bin" ]] || given+=(listener listener-quick-reread)
  [[ -n "$natsd_bin" ]] || given+=(natsd)
  for name in "${given[@]}"; do
    if [[ ! -x "${binaries}/${name}" || -d "${binaries}/${name}" ]]; then
      printf 'ERR: --binaries %s holds no executable %s\n' "$binaries" "$name" >&2
      exit 2
    fi
  done
fi

resolve "$out_dir" || {
  printf 'ERR: cannot resolve --out %s\n' "$out_dir" >&2
  exit 2
}
out_dir=$resolved

within() {
  [[ "$2" == / || "$1" == "$2" || "$1" == "$2"/* ]]
}

if [[ -n "$binaries" ]] && { within "$out_dir" "$binaries" || within "$binaries" "$out_dir"; }; then
  printf 'ERR: --out %s and --binaries %s overlap; give them separate directories\n' \
    "$out_dir" "$binaries" >&2
  exit 2
fi

script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
readonly script_dir
envoy_dir="$(cd "${script_dir}/.." && pwd)"
readonly envoy_dir

readonly nats_port="${E2E_REFILL_NATS_PORT:-14232}"
listener_port="${E2E_REFILL_PORT:-19030}"
if [[ "$shard_index" == 1 ]]; then
  if [[ ! "$listener_port" =~ ^[0-9]+$ ]] || ((10#$listener_port < 1 || 10#$listener_port > 65535)); then
    printf 'ERR: invalid E2E_REFILL_PORT: %s\n' "$listener_port" >&2
    exit 2
  fi
  listener_port=$((10#$listener_port == 65535 ? 65534 : 10#$listener_port + 1))
fi
readonly listener_port
readonly listener_url="http://127.0.0.1:${listener_port}"
# shellcheck source-path=SCRIPTDIR source=lib/nats-host.sh
. "${script_dir}/lib/nats-host.sh"
# shellcheck source-path=SCRIPTDIR source=lib/listener-rig.sh
. "${script_dir}/lib/listener-rig.sh"
nats_url=""

readonly reread_count=3000
readonly reread_markers=100000
readonly interrupt_count=20000
readonly interrupt_side_count=1000
readonly boot_count=40000
readonly live_count=3000
readonly live_ttl_seconds=30
readonly live_renewed_expiry_ms=3500
readonly live_stop_seconds=4
readonly live_pads=2
readonly outage_count=300
readonly outage_api_count=3
readonly stale_bound_seconds=120
readonly reread_window=15
readonly interrupt_window=20
readonly after_polls=10
readonly refill_role="refill-rig"
readonly refill_holder="ses_refill_api_0"

mkdir -p -- "$out_dir"
readonly out_dir
readonly bin_dir="${binaries:-${out_dir}/bin}"
readonly nats_store_dir="${out_dir}/nats-store"
readonly lock_file="${out_dir}/run.lock"
readonly rig="${bin_dir}/refillrig"
readonly fixturebuckets="${bin_dir}/fixturebuckets"

nats_pid=""
listener_pid=""
readhold_pid=""
readhold_dir=""
readhold_log=""
readhold_url=""
pollers=()
awaiter=""
awaiter_out=""
awaited=""
run_dir=""
listener_log=""
nats_starts=0
ready_ns=0
monitor_ns=0
tick_deadline_ns=0
listener_start_offset=0
verdicts=()
verdict_names=()
phase_result=""
phase_fatal=0

say() { printf 'e2e-refill: %s\n' "$*" >&2; }

cleanup() {
  cleanup_rig "$1" "${pollers[@]}" "$awaiter" "$listener_pid" "$readhold_pid" "$nats_pid"
}

required=(curl flock jq setsid)
[[ -n "$binaries" ]] || required+=(go)
for command in "${required[@]}"; do
  command -v "$command" >/dev/null || {
    printf 'ERR: required command is unavailable: %s\n' "$command" >&2
    exit 3
  }
done

exec {lock_fd}>"$lock_file"
flock -n "$lock_fd" || {
  printf 'ERR: another run of e2e-refill.sh is using %s; this run removed nothing.\n' "$out_dir" >&2
  exit 3
}
trap 'cleanup "$?"' EXIT
trap 'cleanup 130' INT
trap 'cleanup 143' TERM

rm -rf "$nats_store_dir" "${out_dir}/reread" "${out_dir}/interrupt-stop" \
  "${out_dir}/interrupt-restart" "${out_dir}/refuse" "${out_dir}/recreate-live"
if [[ -n "$binaries" ]]; then
  claim_nats_host "$bin_dir" "${bin_dir}/loopbackhost"
  say "NATS address: ${nats_host}"
  say "running refillrig and fixturebuckets, and the listener and natsd unless given, of ${binaries}"
else
  rm -rf "$bin_dir"
  mkdir -p "$bin_dir"
  claim_nats_host "$bin_dir"
  say "NATS address: ${nats_host}"
  say "building refillrig and fixturebuckets, and the listener and natsd unless given"
  (
    cd "$envoy_dir"
    go build -o "$rig" ./internal/testnats/cmd/refillrig
    go build -o "$fixturebuckets" ./internal/testnats/cmd/fixturebuckets
    if [[ -z "$listener_bin" ]]; then
      go build -o "${bin_dir}/listener" ./cmd/listener
      go build -ldflags "-X main.sessionScanIdleBuild=2s -X main.sessionRereadDelayBuild=500ms" \
        -o "${bin_dir}/listener-quick-reread" ./cmd/listener
    fi
    if [[ -z "$natsd_bin" ]]; then
      go build -o "${bin_dir}/natsd" ./internal/testnats/cmd/natsd
    fi
  )
fi
listener_binary="${listener_bin:-${bin_dir}/listener}"
interrupt_stop_listener_binary="${listener_bin:-${bin_dir}/listener-quick-reread}"
natsd_binary="${natsd_bin:-${bin_dir}/natsd}"
readonly interrupt_stop_listener_binary natsd_binary
say "listener: ${listener_binary}"
say "listener of interrupt (stop): ${interrupt_stop_listener_binary}"
say "natsd: ${natsd_binary}"

provision() {
  if ! "$fixturebuckets" -url "$nats_url" >>"${run_dir}/fixturebuckets.log" 2>&1; then
    say "ERR: fixturebuckets could not provision ${nats_url}; see ${run_dir}/fixturebuckets.log"
    return 1
  fi
}

await_line() {
  "$rig" await -log "$listener_log" "$@"
}

await_start() {
  awaiter_out=$1
  shift
  local ready="${awaiter_out}.ready" deadline=$((SECONDS + 30))
  rm -f -- "$ready"
  "$rig" await -log "$listener_log" -ready-file "$ready" "$@" >"$awaiter_out" &
  awaiter=$!
  while [[ ! -f "$ready" ]]; do
    if ! kill -0 "$awaiter" 2>/dev/null || ((SECONDS >= deadline)); then
      say "ERR: log awaiter did not become ready"
      return 1
    fi
    sleep 0.01
  done
}

await_finish() {
  local rc=0
  wait "$awaiter" 2>/dev/null || rc=$?
  awaiter=""
  awaited="$(cat "$awaiter_out")"
  return "$rc"
}

wait_ready() {
  local line
  line="$(await_line -offset "$listener_start_offset" -match 'envoy-listener ready' -timeout 180s)"
  ready_ns="${line%% *}"
  line="$(await_line -offset "$listener_start_offset" -match 'self-health monitor started' -timeout 10s)"
  monitor_ns="${line%% *}"
}

fresh() {
  stop_listener
  stop_nats
  rm -rf "$nats_store_dir"
  run_dir="${out_dir}/$1"
  mkdir -p "$run_dir"
  nats_starts=0
  start_nats
  provision
}

poll_start() {
  local name=$1 list=$2 sets=$3
  shift 3
  "$rig" poll -url "$listener_url" -list "$list" -sets "$sets" -out "${run_dir}/${name}-${list}.jsonl" "$@" &
  pollers+=("$!")
}

poll_stop() {
  local pid
  for pid in "${pollers[@]}"; do
    kill "$pid" 2>/dev/null || true
    wait "$pid" 2>/dev/null || true
  done
  pollers=()
}

wait_whole() {
  local list=$1 count=$2 path deadline=$((SECONDS + ${3:-120})) length
  path="/v1/sessions"
  [[ "$list" == interests ]] && path="/v1/interests/"
  while ((SECONDS < deadline)); do
    if length="$(curl -fsS --max-time 30 "${listener_url}${path}" 2>/dev/null | jq length 2>/dev/null)" &&
      [[ "$length" == "$count" ]]; then
      return 0
    fi
    sleep 0.5
  done
  say "ERR: GET ${path} did not answer ${count} rows within ${3:-120} seconds (last: ${length:-no answer})"
  return 1
}

wait_polls() {
  local after=$1 count=$2 file have deadline
  shift 2
  sleep_until_ms $((after / 1000000))
  deadline=$(($(date +%s%N) + 60000000000))
  for file in "$@"; do
    until have="$(jq -R --argjson after "$after" 'fromjson? | select(.start > $after) | .start' "$file" 2>/dev/null | wc -l)" &&
      ((have >= count)); do
      if (($(date +%s%N) >= deadline)); then
        say "ERR: ${file} holds ${have:-0} answers begun after ${after}, not ${count}, within 60 seconds"
        return 1
      fi
      sleep 0.1
    done
  done
}

clear_tick() {
  local window_ns=$(($1 * 1000000000)) interval=30000000000 margin=1500000000
  local now_ns tick_number previous_latest next_earliest
  if ((monitor_ns < ready_ns || monitor_ns - ready_ns + margin + window_ns >= interval)); then
    say "ERR: cannot place the phase between self-health ticks: monitor start bounds are too wide"
    return 1
  fi
  while :; do
    now_ns=$(date +%s%N)
    tick_number=$(((now_ns - monitor_ns) / interval + 1))
    previous_latest=$((monitor_ns + (tick_number - 1) * interval))
    next_earliest=$((ready_ns + tick_number * interval))
    if ((tick_number > 1 && now_ns < previous_latest + margin)); then
      sleep_until_ms $(((previous_latest + margin + 999999) / 1000000))
    elif ((now_ns + window_ns < next_earliest)); then
      tick_deadline_ns=$next_earliest
      return 0
    else
      sleep_until_ms $(((monitor_ns + tick_number * interval + margin + 999999) / 1000000))
    fi
  done
}

sleep_until_ms() {
  local wait_ms=$(($1 - $(date +%s%N) / 1000000))
  ((wait_ms > 0)) || return 0
  sleep "$((wait_ms / 1000)).$(printf '%03d' $((wait_ms % 1000)))"
}

log_offset() {
  stat -c %s "$listener_log"
}

verdict() {
  local name=$1 line=$2
  printf 'verdict %s %s\n' "$name" "$line"
  verdicts+=("${line%% *}")
  verdict_names+=("$name")
}

combine() {
  local entry phase line failed=() invalid=() passed=()
  for entry in "$@"; do
    phase="${entry%%: *}"
    line="${entry#*: }"
    case "$line" in
      FAIL*) failed+=("${phase}: ${line#FAIL }") ;;
      INVALID*) invalid+=("${phase}: ${line#INVALID }") ;;
      *) passed+=("${phase}: ${line#PASS }") ;;
    esac
  done
  if ((${#failed[@]})); then
    printf 'FAIL %s\n' "$(join_phases "${failed[@]}")"
  elif ((${#invalid[@]})); then
    printf 'INVALID %s\n' "$(join_phases "${invalid[@]}")"
  else
    printf 'PASS %s\n' "$(join_phases "${passed[@]}")"
  fi
}

join_phases() {
  local first=$1
  shift
  printf '%s' "$first" "${@/#/ | }"
}

judge() {
  printf '%q ' "$rig" judge "$@" >>"${run_dir}/judge.commands"
  printf '\n' >>"${run_dir}/judge.commands"
  "$rig" judge "$@" 2>"${run_dir}/judge.err" || printf 'INVALID the rig could not judge: %s\n' "$(tr '\n' ' ' <"${run_dir}/judge.err")"
}

start_readhold() {
  readhold_dir="${run_dir}/readhold"
  readhold_log="${run_dir}/readhold.jsonl"
  mkdir -p "$readhold_dir"
  : >"$readhold_log"
  "$rig" readhold -listen "${nats_host}:0" -target "$nats_url" -control "$readhold_dir" \
    -log "$readhold_log" >"${run_dir}/readhold.out" &
  readhold_pid=$!
  local deadline=$((SECONDS + 30)) address
  while ((SECONDS < deadline)); do
    if ! kill -0 "$readhold_pid" 2>/dev/null; then
      say "ERR: the relay ended before it listened"
      return 1
    fi
    address="$(sed -n 's/^readhold listening on //p' "${run_dir}/readhold.out" | head -n1)"
    if [[ -n "$address" ]]; then
      readhold_url="nats://${address}"
      return 0
    fi
    sleep 0.05
  done
  say "ERR: the relay did not listen within 30 seconds"
  return 1
}

stop_readhold() {
  if [[ -n "$readhold_pid" ]] && kill -0 "$readhold_pid" 2>/dev/null; then
    kill "$readhold_pid" 2>/dev/null || true
    wait "$readhold_pid" 2>/dev/null || true
  fi
  readhold_pid=""
}

arm_readhold() {
  local name=$1 kind=$2 offset=$3 arm deadline=$((SECONDS + 10))
  arm="$(mktemp "${readhold_dir}/arm.XXXXXX")"
  printf '{"phase":"%s","bucket":"%s"}\n' "$name" "$kind" >"$arm"
  mv -f -- "$arm" "${readhold_dir}/arm"
  until tail -c "+$((offset + 1))" -- "$readhold_log" |
    jq -e -R --arg phase "$name" 'fromjson? | select(.event == "armed" and .phase == $phase)' >/dev/null 2>&1; do
    if ((SECONDS >= deadline)); then
      say "ERR: the relay logged no armed line for ${name} within 10 seconds"
      return 1
    fi
    sleep 0.01
  done
}

end_phase() {
  kill -CONT "$listener_pid"
  poll_stop
  phase_result="INVALID the rig could not $*"
  phase_fatal=1
}

reread_phase() {
  local name=$1 kind=$2 before=$3 after=$4 steady=$5 universe=$6
  local registry="session registry" steady_list=interests offset holds_offset begin completed="" tick_crossed=0
  if [[ "$kind" == interests ]]; then
    registry="interest registry"
    steady_list=sessions
  fi
  phase_fatal=0
  offset="$(log_offset)"
  holds_offset="$(stat -c %s "$readhold_log")"
  poll_start "$name" "$steady_list" "$universe"
  clear_tick "$reread_window"
  say "${name}: recreating the ${kind} bucket with ${after} and ${reread_markers} delete markers, the listener stopped"
  kill -STOP "$listener_pid"
  if ! "$rig" recreate -nats "$nats_url" -bucket "$kind" -sets "$after" -markers "$reread_markers" >&2; then
    end_phase "recreate the ${kind} bucket"
    return 0
  fi
  if ! arm_readhold "$name" "$kind" "$holds_offset"; then
    end_phase "arm the relay for the ${kind} bucket"
    return 0
  fi
  kill -CONT "$listener_pid"
  poll_start "$name" "$kind" "$universe"
  if begin="$(await_line -offset "$offset" -match "${registry} bucket was recreated;" -timeout 75s)"; then
    if ! "$rig" release -obs "${run_dir}/${name}-${kind}.jsonl" -after-ns "${begin%% *}" \
      -release "${readhold_dir}/release" -timeout 10s >"${run_dir}/${name}-release.txt"; then
      say "${name}: no answer of the ${kind} list that began inside the read ended within 10 seconds; only the relay's limit ends its hold"
    fi
    completed="$(await_line -offset "$offset" -match "${registry} cache warm-up@completed" \
      -after-ns "${begin%% *}" -timeout 90s)" || completed=""
  fi
  if [[ -n "$completed" ]]; then
    if ((${completed%% *} >= tick_deadline_ns)); then
      tick_crossed=1
    fi
    wait_polls $((${completed%% *} + 1000000000)) "$after_polls" \
      "${run_dir}/${name}-sessions.jsonl" "${run_dir}/${name}-interests.jsonl"
  fi
  poll_stop
  if (($(date +%s%N) >= tick_deadline_ns)); then
    tick_crossed=1
  fi
  phase_result="$(judge reread -log "$listener_log" -offset "$offset" -registry "$registry" \
    -obs "${run_dir}/${name}-${kind}.jsonl" -before "$before" -after "$after" \
    -steady-obs "${run_dir}/${name}-${steady_list}.jsonl" -steady-sets "$steady" \
    -holds "$readhold_log" -holds-offset "$holds_offset" -phase "$name")"
  if ((tick_crossed)) && [[ "$phase_result" != FAIL* ]]; then
    phase_result="INVALID a self-health tick may have fallen before the observation window ended"
  fi
}

run_reread() {
  local n=$reread_count phases=() universe first second phase label name kind before after steady
  universe="old=${n},both=${n},new=${n}"
  first="old=${n}:1,both=${n}:1"
  second="both=${n}:2,new=${n}:2"
  fresh reread
  start_readhold
  start_listener NATS_URLS="$readhold_url"
  wait_ready
  say "reread: registering old and both, ${n} sessions each, through the listener"
  "$rig" register -url "$listener_url" -sets "old=${n},both=${n}" >&2
  wait_whole sessions $((2 * n))
  wait_whole interests $((2 * n))
  for phase in "session bucket|sessions|sessions|${first}|${second}|${first}" \
    "interest bucket|interests|interests|${first}|${second}|${second}" \
    "identical records|identical|sessions|${second}|${second}|${second}"; do
    IFS='|' read -r label name kind before after steady <<<"$phase"
    reread_phase "$name" "$kind" "$before" "$after" "$steady" "$universe"
    phases+=("${label}: ${phase_result}")
    say "${phases[-1]}"
    ((phase_fatal == 0)) || break
  done
  stop_listener
  stop_readhold
  verdict reread "$(combine "${phases[@]}")"
}

run_interrupt() {
  local mode=$1 n=$interrupt_count side=$interrupt_side_count offset line interrupted signal=STOP completed="" later tick_crossed=0 result
  local listener_binary=$listener_binary
  [[ "$mode" != stop ]] || listener_binary=$interrupt_stop_listener_binary
  fresh "interrupt-${mode}"
  start_listener
  wait_ready
  say "interrupt (${mode}): seeding old=${side} and both=${n} sessions, and their interests"
  "$rig" seed -nats "$nats_url" -buckets sessions -sets "old=${side},both=${n}" >&2
  "$rig" seed -nats "$nats_url" -buckets interests -sets "old=${side},both=${n},new=${side}" >&2
  wait_whole sessions $((n + side))
  wait_whole interests $((n + 2 * side))
  offset="$(log_offset)"
  poll_start interrupt sessions "old=${side},both=${n},new=${side}" -interval 200ms
  clear_tick "$interrupt_window"
  say "interrupt (${mode}): recreating the session bucket with both=${n}:2,new=${side}:2, the listener stopped"
  kill -STOP "$listener_pid"
  if ! "$rig" recreate -nats "$nats_url" -bucket sessions -sets "both=${n}:2,new=${side}:2" >&2; then
    kill -CONT "$listener_pid"
    poll_stop
    verdict "interrupt(${mode})" "INVALID the rig could not recreate the session bucket"
    return 0
  fi
  [[ "$mode" == stop ]] || signal=KILL
  await_start "${run_dir}/read.await" -offset "$offset" -match 'session registry bucket was recreated;' \
    -timeout 75s -signal "$signal" -pid "$nats_pid"
  kill -CONT "$listener_pid"
  if await_finish; then
    line=$awaited
  else
    line="0 0 0"
  fi
  interrupted="$(cut -d' ' -f2 <<<"$line")"
  case "$mode" in
    stop)
      say "interrupt (stop): NATS stopped; continuing it once the scan times out or the watcher ends"
      await_line -offset "$offset" -after-ns "$interrupted" -timeout 60s \
        -match 'session registry cache warm-up@timed out' -match 'session registry watcher stopped' >/dev/null || true
      kill -CONT "$nats_pid"
      say "interrupt (stop): NATS continued $((($(date +%s%N) - interrupted) / 1000000)) ms after it was stopped"
      ;;
    restart)
      kill -KILL "$nats_pid" 2>/dev/null || true
      wait "$nats_pid" 2>/dev/null || true
      nats_pid=""
      say "interrupt (restart): NATS killed; starting it again once the listener logs the lost connection"
      await_line -offset "$offset" -after-ns $((interrupted - 1000000000)) -match 'envoy nats disconnected' \
        -timeout 30s >/dev/null || true
      start_nats
      ;;
  esac
  if completed="$(await_line -offset "$offset" -match 'session registry cache warm-up@completed' \
    -after-ns "$interrupted" -timeout 120s)"; then
    while :; do
      if ((${completed%% *} >= tick_deadline_ns)); then
        tick_crossed=1
      fi
      wait_polls $((${completed%% *} + 2000000000)) "$after_polls" "${run_dir}/interrupt-sessions.jsonl"
      later="$(await_line -offset "$offset" -match 'session registry cache warm-up@completed' \
        -after-ns "${completed%% *}" -timeout 0s 2>/dev/null)" || break
      completed=$later
    done
  fi
  poll_stop
  if (($(date +%s%N) >= tick_deadline_ns)); then
    tick_crossed=1
  fi
  result="$(judge interrupt -log "$listener_log" -offset "$offset" \
    -obs "${run_dir}/interrupt-sessions.jsonl" -before "old=${side}:1,both=${n}:1" \
    -after "both=${n}:2,new=${side}:2" -interrupted-ns "$interrupted" -mode "$mode")"
  if ((tick_crossed)) && [[ "$result" != FAIL* ]]; then
    result="INVALID a self-health tick may have fallen before the observation window ended"
  fi
  verdict "interrupt(${mode})" "$result"
}

live_shape() {
  local shape=$1 pads=$2 dir=$3 n=$live_count pad offset line now_ms monitor_ms probe_ms recreate_ms
  local renewed_from renewed_to filled completed
  local before="same=${n}:1,chg=${n}:1,hb=1:1" after="new=${n}:2,chg=${n}:2,same=${n}:1,hb=1:2"
  local universe="same=${n},chg=${n},new=${n},hb=1"
  fresh "$dir"
  "$rig" seed -nats "$nats_url" -create -buckets sessions -ttl "${live_ttl_seconds}s" -sets "" >&2
  "$rig" seed -nats "$nats_url" -create -buckets interests -sets "$universe" >&2
  start_listener
  wait_ready
  line="$(await_line -offset "$listener_start_offset" -match 'session registry cache warm-up' -timeout 10s)"
  probe_ms=$((${line%% *} / 1000000))
  now_ms=$(($(date +%s%N) / 1000000))
  monitor_ms=$((monitor_ns / 1000000))
  recreate_ms=$((monitor_ms + ((now_ms + live_ttl_seconds * 1000 - 4000 - monitor_ms) / 30000 + 1) * 30000 + 2000 + (2200 - (monitor_ms - probe_ms) % 2000) % 2000))
  say "recreate-live (${shape}): recreating the session bucket in $(((recreate_ms - now_ms) / 1000)) s, $(((recreate_ms - monitor_ms) % 30000)) ms after the latest possible self-health tick"
  sleep_until_ms $((recreate_ms + live_renewed_expiry_ms - live_ttl_seconds * 1000))
  renewed_from="$(date +%s%N)"
  "$rig" seed -nats "$nats_url" -buckets sessions -sets "hb=1:1" >&2
  renewed_to="$(date +%s%N)"
  sleep_until_ms $((recreate_ms - 22000))
  for ((pad = 0; pad <= pads; pad++)); do
    "$rig" seed -nats "$nats_url" -buckets sessions -sets "same=${n}:1,chg=${n}:1" >&2
  done
  wait_whole sessions $((2 * n + 1)) 15
  offset="$(log_offset)"
  poll_start live sessions "$universe"
  await_start "${run_dir}/found.await" -offset "$offset" -match 'session registry bucket was recreated under its watcher' \
    -timeout 40s -signal STOP -pid "$nats_pid" -cont-after "${live_stop_seconds}s"
  sleep_until_ms "$recreate_ms"
  say "recreate-live (${shape}): recreating the session bucket with ${after}, the listener running"
  if ! "$rig" recreate -nats "$nats_url" -bucket sessions -sets "$after" -fill-log "${run_dir}/fill.json" >&2; then
    kill "$awaiter" 2>/dev/null || true
    await_finish || true
    kill -CONT "$nats_pid" 2>/dev/null || true
    poll_stop
    phase_result="INVALID the rig could not recreate the session bucket"
    return 0
  fi
  filled=$(date +%s%N)
  await_finish || say "recreate-live (${shape}): the watcher never logged that it found the recreate; NATS was not stopped"
  if completed="$(await_line -offset "$offset" -match 'session registry cache warm-up@completed' \
    -after-ns "$((recreate_ms * 1000000))" -timeout 60s)"; then
    completed=${completed%% *}
    wait_polls $((completed > filled ? completed + 1000000000 : filled + 1000000000)) "$after_polls" \
      "${run_dir}/live-sessions.jsonl"
  fi
  poll_stop
  phase_result="$(judge recreate-live -log "$listener_log" -offset "$offset" \
    -obs "${run_dir}/live-sessions.jsonl" -before "$before" -after "$after" \
    -fill-log "${run_dir}/fill.json" -ready-ns "$ready_ns" -monitor-ns "$monitor_ns" -renewed hb \
    -renewed-from-ns "$renewed_from" -renewed-to-ns "$renewed_to" -ttl "${live_ttl_seconds}s" -shape "$shape")"
}

run_recreate_live() {
  local phases=()
  live_attempts shorter 0
  phases+=("shorter old stream: ${phase_result}")
  say "${phases[-1]}"
  live_attempts longer "$live_pads"
  phases+=("longer old stream: ${phase_result}")
  say "${phases[-1]}"
  verdict recreate-live "$(combine "${phases[@]}")"
}

live_attempts() {
  local shape=$1 pads=$2 attempts=3 attempt=1 dir="recreate-live/$1" earlier="" word
  while :; do
    live_shape "$shape" "$pads" "$dir"
    if [[ "$phase_result" != INVALID* ]] || ((attempt == attempts)); then
      break
    fi
    earlier+="${earlier:+; }attempt ${attempt}: ${phase_result}"
    attempt=$((attempt + 1))
    dir="recreate-live/${shape}-attempt-${attempt}"
    say "recreate-live (${shape}): attempt $((attempt - 1)) was ${phase_result}; running attempt ${attempt} of ${attempts}"
  done
  if ((attempt > 1)); then
    word="${phase_result%% *}"
    phase_result="${word} on attempt ${attempt} of ${attempts} (${earlier}): ${phase_result#"${word} "}"
  fi
}

run_hook() {
  local name=$1 command=$2 rc=0
  [[ -n "$command" ]] || return 0
  say "running --${name}: ${command}"
  ENVOY_URL="$listener_url" \
    REFILL_RIG_ROLE="$refill_role" \
    REFILL_RIG_HOLDER="$refill_holder" \
    REFILL_RIG_SESSIONS=$((outage_count + outage_api_count)) \
    REFILL_RIG_DIR="$run_dir" \
    bash -c "$command" >"${run_dir}/${name}.log" 2>&1 || rc=$?
  say "--${name} exited ${rc}; its output is ${run_dir}/${name}.log"
  sed 's/^/  | /' "${run_dir}/${name}.log" >&2
}

list_answer() {
  curl -sS --max-time 10 -D - "${listener_url}$1" 2>&1 | tr -d '\r' | grep -E '^(HTTP|Retry-After)|^[[{]' | cut -c1-200 | tr '\n' ' '
}

run_refuse() {
  local parts=() sets down_ns restart_ns seeded_ns status_sessions status_interests body metrics_text
  local total=$((outage_count + outage_api_count)) bound=$stale_bound_seconds

  fresh refuse
  say "refuse (boot): seeding ${boot_count} sessions and interests before the listener starts"
  "$rig" seed -nats "$nats_url" -create -buckets sessions,interests -sets "boot=${boot_count}" >&2
  poll_start boot sessions "boot=${boot_count}"
  poll_start boot interests "boot=${boot_count}"
  poll_start boot metrics "" -interval 20ms
  start_listener
  wait_ready
  wait_whole sessions "$boot_count"
  wait_whole interests "$boot_count"
  wait_polls "$(date +%s%N)" "$after_polls" "${run_dir}/boot-sessions.jsonl" "${run_dir}/boot-interests.jsonl" \
    "${run_dir}/boot-metrics.jsonl"
  poll_stop
  parts+=("boot: $(judge boot -sessions-obs "${run_dir}/boot-sessions.jsonl" \
    -interests-obs "${run_dir}/boot-interests.jsonl" -metrics-obs "${run_dir}/boot-metrics.jsonl" \
    -sets "boot=${boot_count}")")
  say "${parts[-1]}"

  stop_listener
  stop_nats
  rm -rf "$nats_store_dir"
  start_nats
  provision
  start_listener
  wait_ready
  sets="bulk=${outage_count},api=${outage_api_count}"
  seeded_ns="$(date +%s%N)"
  "$rig" seed -nats "$nats_url" -buckets sessions,interests -sets "bulk=${outage_count}" >&2
  "$rig" register -url "$listener_url" -sets "api=${outage_api_count}" -role "$refill_role" >&2
  wait_whole sessions "$total"
  wait_whole interests "$total"
  poll_start outage sessions "$sets" -interval 100ms
  poll_start outage interests "$sets" -interval 100ms
  poll_start outage metrics "" -interval 250ms
  wait_polls "$(date +%s%N)" 1 "${run_dir}/outage-sessions.jsonl" "${run_dir}/outage-interests.jsonl" \
    "${run_dir}/outage-metrics.jsonl"
  down_ns="$(date +%s%N)"
  say "refuse (outage): NATS stopped; waiting past the ${bound} s bound"
  stop_nats
  wait_polls $((down_ns + (bound + 5) * 1000000000)) "$after_polls" "${run_dir}/outage-sessions.jsonl" \
    "${run_dir}/outage-interests.jsonl" "${run_dir}/outage-metrics.jsonl"
  say "refuse (outage): GET /v1/sessions answers: $(list_answer /v1/sessions)"
  say "refuse (outage): GET /v1/interests/ answers: $(list_answer /v1/interests/)"
  run_hook during-refuse "$during_refuse"
  restart_ns="$(date +%s%N)"
  start_nats
  say "refuse (outage): NATS started again"
  wait_whole sessions "$total" 60 || true
  wait_whole interests "$total" 60 || true
  wait_polls "$(date +%s%N)" "$after_polls" "${run_dir}/outage-sessions.jsonl" "${run_dir}/outage-interests.jsonl" \
    "${run_dir}/outage-metrics.jsonl"
  poll_stop
  run_hook after-refuse "$after_refuse"
  parts+=("outage: $(judge outage -sessions-obs "${run_dir}/outage-sessions.jsonl" \
    -interests-obs "${run_dir}/outage-interests.jsonl" -metrics-obs "${run_dir}/outage-metrics.jsonl" \
    -sets "$sets" -down-ns "$down_ns" -restart-ns "$restart_ns" -seeded-ns "$seeded_ns" \
    -bound "${bound}s")")
  say "${parts[-1]}"

  stop_listener
  stop_nats
  rm -rf "$nats_store_dir"
  start_nats
  provision
  start_listener
  wait_ready
  if ! wait_whole sessions 0 60 || ! wait_whole interests 0 60; then
    parts+=("empty: FAIL the lists of empty buckets never answered 200 []: GET /v1/sessions $(list_answer /v1/sessions)")
  else
    status_sessions="$(curl -sS -o "${run_dir}/empty-sessions.json" -w '%{http_code}' "${listener_url}/v1/sessions")"
    status_interests="$(curl -sS -o "${run_dir}/empty-interests.json" -w '%{http_code}' "${listener_url}/v1/interests/")"
    metrics_text="$(curl -sS "${listener_url}/metrics" | grep -E '^envoy_active_(sessions|interests) ' | tr '\n' ' ')"
    body="$(cat "${run_dir}/empty-sessions.json") $(cat "${run_dir}/empty-interests.json")"
    if [[ "$status_sessions $status_interests" == "200 200" && "$body" == "[] []" &&
      "$metrics_text" == *"envoy_active_sessions 0 "* && "$metrics_text" == *"envoy_active_interests 0 "* ]]; then
      parts+=("empty: PASS both lists 200 [], ${metrics_text% }")
    else
      parts+=("empty: FAIL lists ${status_sessions} ${status_interests} ${body}, metrics: ${metrics_text:-no samples}")
    fi
  fi
  say "${parts[-1]}"
  verdict refuse "$(combine "${parts[@]}")"
}

if [[ "$shard_index" != 1 ]]; then
  case "$scenario" in
    reread | all) run_reread ;;&
    interrupt | all)
      [[ "$interrupt_by" == restart ]] || run_interrupt stop
      [[ "$interrupt_by" == stop ]] || run_interrupt restart
      ;;&
    recreate-live | all) run_recreate_live ;;
  esac
fi
if [[ -z "$shard_index" || "$shard_index" == 1 ]]; then
  case "$scenario" in
    refuse | all) run_refuse ;;
  esac
fi

stop_listener
stop_nats
status=0
expected=()
if [[ "$shard_index" != 1 ]]; then
  [[ "$scenario" != reread && "$scenario" != all ]] || expected+=(reread)
  if [[ "$scenario" == interrupt || "$scenario" == all ]]; then
    [[ "$interrupt_by" == restart ]] || expected+=("interrupt(stop)")
    [[ "$interrupt_by" == stop ]] || expected+=("interrupt(restart)")
  fi
  [[ "$scenario" != recreate-live && "$scenario" != all ]] || expected+=(recreate-live)
fi
if [[ -z "$shard_index" || "$shard_index" == 1 ]]; then
  [[ "$scenario" != refuse && "$scenario" != all ]] || expected+=(refuse)
fi
if [[ "${verdict_names[*]}" != "${expected[*]}" ]]; then
  say "ERR: verdicts were ${verdict_names[*]:-none}; expected ${expected[*]:-none}"
  status=1
fi
for result in "${verdicts[@]}"; do
  case "$result" in
    FAIL) status=1 ;;
    INVALID) ((status == 1)) || status=4 ;;
  esac
done
say "evidence: ${out_dir}"
exit "$status"
