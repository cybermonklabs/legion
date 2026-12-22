#!/usr/bin/env bash
# shellcheck disable=SC2317,SC2329,SC2119 # cleanup is trap-invoked; start_listener takes extra environment only when given one
# e2e-refill.sh — Proves on the real listener and a real NATS server that the listener keeps its
# copy of a bucket while it reads the bucket again, and refuses its two list routes, with no
# active-sessions sample, while it cannot stand behind that copy (INFRA-261).
#
# Builds and starts a NATS server of its own (internal/testnats/cmd/natsd, its file store under the
# output directory, on a loopback address claimed for the run, 127.0.0.1 off Linux), gives each
# new store the buckets a listener copies with fixturebuckets (internal/testnats/cmd/fixturebuckets),
# since no listener creates one, and starts the listener, as e2e-local.sh does, and drives them with refillrig
# (internal/testnats/cmd/refillrig): it seeds the session and interest buckets, through the
# listener's registration route and straight into the buckets, deletes and recreates a bucket,
# polls GET /v1/sessions, GET /v1/interests/ and /metrics as fast as they answer, and judges each
# scenario from those polls and the listener's own log lines. With --binaries it builds none of
# these programs and runs those of a directory (the Bazel target's
# //packages/envoy/scripts:e2e_refill_binaries). Each scenario prints one line:
#
#   verdict <scenario> PASS <what it saw>
#   verdict <scenario> FAIL <reason>
#   verdict <scenario> INVALID <reason>   the run missed the window it was meant to observe
#
# The listener's watcher finds a recreated bucket itself: it reads its bucket's stream every 2 s,
# and a new stream starts a read of the new bucket at once. The reread and interrupt scenarios stop
# the listener while the rig recreates and fills a bucket, so that read reads all of it. In reread
# the listener reaches NATS through refillrig readhold, which holds that read under way until a
# poll of the recreated list has answered inside it. The monitor arms its 30 s ticker between the
# listener's ready and monitor-started lines; clear_tick schedules the phase between the bounded
# tick grid times. Ticker work can run late, so the judges reject logged self-health failures or
# rebuilds too. recreate-live checks that the watcher's finding and read precede the next bounded
# tick; it runs an INVALID shape again, up to 3 attempts in all.
set -euo pipefail
# This rig's NATS is a throwaway server with no users. nats.go refuses an nkey when the server sends
# no nonce ("nats: nkeys not supported by the server"), so no process here inherits an operator's
# NATS_NKEY_SEED or NATS_NKEY_SEED_FILE.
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
# Each part runs on a fresh stack and records its own verdict. Direct invocations
# keep the original scenario selection and combined verdicts.
readonly shard_parts=(reread 'interrupt(stop)' 'interrupt(restart)' recreate-live-shorter recreate-live-longer refuse-boot-empty refuse-outage)
shard_part=""
shard_index=0
if [[ "${TEST_TOTAL_SHARDS:-1}" != 1 ]]; then
  if [[ "$TEST_TOTAL_SHARDS" != "${#shard_parts[@]}" || ! "${TEST_SHARD_INDEX:-}" =~ ^[0-6]$ ||
        "$scenario" != all || "$interrupt_by" != both ]]; then
    printf 'ERR: expected %s refill shards of --scenario all --interrupt-by both\n' "${#shard_parts[@]}" >&2
    exit 2
  fi
  shard_index=$TEST_SHARD_INDEX
  shard_part=${shard_parts[shard_index]}
  : >"${TEST_SHARD_STATUS_FILE:?Bazel must supply TEST_SHARD_STATUS_FILE}"
fi
for binary in "$listener_bin" "$natsd_bin"; do
  if [[ -n "$binary" && ! -x "$binary" ]]; then
    printf 'ERR: not an executable: %s\n' "$binary" >&2
    exit 2
  fi
done
# resolve PATH sets resolved to PATH as the kernel resolves it once mkdir -p has made what is
# missing, and creates nothing: realpath -m follows each link where it meets it, keeps a missing
# name and applies a .. after it. The x keeps the name's own trailing newlines from the command
# substitution.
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

# The output directory as the kernel names it: the run checks this path and then makes, locks and
# empties this same path.
resolve "$out_dir" || {
  printf 'ERR: cannot resolve --out %s\n' "$out_dir" >&2
  exit 2
}
out_dir=$resolved

# within A B: A is B or a path inside B.
within() {
  [[ "$2" == / || "$1" == "$2" || "$1" == "$2"/* ]]
}

# The run replaces what its output directory holds and writes its lock there, so it never shares a
# tree with the binaries it was given: the same directory, one inside the other, or either reached
# through a link to the other. It refuses before it creates or removes anything.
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
if [[ -n "$shard_part" ]]; then
  # Standalone shards share a network namespace and their listeners use 127.0.0.1.
  if [[ ! "$listener_port" =~ ^[0-9]{1,5}$ ]] || ((10#$listener_port < 1 || 10#$listener_port > 65535)); then
    printf 'ERR: invalid E2E_REFILL_PORT: %s\n' "$listener_port" >&2
    exit 2
  fi
  if ((10#$listener_port + ${#shard_parts[@]} - 1 > 65535)); then
    listener_port=$((10#$listener_port - shard_index))
  else
    listener_port=$((10#$listener_port + shard_index))
  fi
fi
readonly listener_port
readonly listener_url="http://127.0.0.1:${listener_port}"
# NATS listens on a loopback address of its own (127.0.0.1 off Linux), claimed for this script
# (lib/nats-host.sh) and passed to natsd at every start (-a), so while the interrupt and refuse
# scenarios hold it down, no other stack on this machine takes its address and port, and none of
# this run's clients reaches another stack's server. nats_url is the address the first start
# reports, and every later start must come back on it (start_nats).
# shellcheck source-path=SCRIPTDIR source=lib/nats-host.sh
. "${script_dir}/lib/nats-host.sh"
# shellcheck source-path=SCRIPTDIR source=lib/listener-rig.sh
. "${script_dir}/lib/listener-rig.sh"
nats_url=""

# An interrupted read has to outlast what NATS sends before the listener acknowledges
# more (the push consumer's 2 MB flow-control window: at most 6,715 of these session
# records in eight runs on arm64). Reread uses the relay instead of large fixtures to
# keep the read open until a poll observes it.
readonly reread_count=300
readonly reread_markers=8
readonly interrupt_count=20000
readonly interrupt_side_count=1000
readonly boot_count=12000
# recreate-live: same and chg sessions of this many each in the old bucket, which is created with
# this MaxAge (the listener adopts a bucket's, so the renewed session's old record expires within
# 30 s rather than the 2 hours of a bucket envoy-infra buckets creates, session.BucketMaxAge, and
# each shape waits out that much before its recreate; half of it, the stale bound, is well past the
# 4 s stop below); that record expires this long after the recreate; NATS is stopped this long from
# the watcher's finding, well under the 10 s the listener's JetStream requests wait, so the read of
# the new bucket comes after that expiry; the longer shape writes same and chg this many times more.
readonly live_count=3000
readonly live_ttl_seconds=30
readonly live_renewed_expiry_ms=3500
readonly live_stop_seconds=4
readonly live_pads=2
readonly outage_count=300
readonly outage_api_count=3
# The listener's default stale bound: 2 minutes (or half a bucket's MaxAge when shorter).
readonly stale_bound_seconds=120
# The outage shard gives the real listener both buckets with this MaxAge. Its stale
# bound is half that age. A direct run keeps the default, including for user hooks.
# TestListsRefuseAfterTheBoundWhileNATSIsDown checks the exact default on a test clock.
readonly shard_outage_ttl=72
# Minimum time to the next self-health tick when beginning each phase, in seconds. A reread took
# 2.3 s on a 4-CPU build Job. An interrupt by SIGSTOP of a 41,000-record bucket took 20.8 s on a
# 2-CPU arm64 build Job beside two stress-ng workers, 10 s of it the production scan idle timeout
# its stopped read waited out, and about 26 s on CI's arm64 leg. The listener that phase starts is
# now a test build whose stopped read times out after 2 s and is read again 500 ms later
# (listener-quick-reread), on 21,000 records. A run that exceeds this estimate and crosses the tick
# is INVALID, never a pass.
readonly reread_window=15
readonly interrupt_window=20
# How many answers each list's poll takes after the moment a judge holds the list to the bucket
# (wait_polls), so the judged window ends on answers past it rather than at a fixed time.
readonly after_polls=10
readonly refill_role="refill-rig"
readonly refill_holder="ses_refill_api_0"

# The path the overlap check read (resolve, above), as it is: every later use of the output
# directory is this one.
mkdir -p -- "$out_dir"
readonly out_dir
# Where refillrig, fixturebuckets and loopbackhost, and the listener and natsd unless given, come
# from: the --binaries directory, or the bin/ of the output directory, which this run builds.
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

# cleanup stops what this run started and exits with rc, the status the trap that ran it passes
# (cleanup_rig, lib/listener-rig.sh).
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

# The output directory belongs to one run at a time, as e2e-local.sh's does.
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
      # The Bazel target's listener_test_quick_reread (cmd/listener/BUILD.bazel) is this build.
      go build -ldflags "-X main.sessionScanIdleBuild=2s -X main.sessionRereadDelayBuild=500ms" \
        -o "${bin_dir}/listener-quick-reread" ./cmd/listener
    fi
    if [[ -z "$natsd_bin" ]]; then
      go build -o "${bin_dir}/natsd" ./internal/testnats/cmd/natsd
    fi
  )
fi
listener_binary="${listener_bin:-${bin_dir}/listener}"
# The listener the interrupt(stop) phase starts (run_interrupt): its session registry ends a read
# that delivers nothing for 2 s as timed out and reads the bucket again 500 ms later, so the phase
# does not wait out the production 10 s and 5 s for the read it stops.
interrupt_stop_listener_binary="${listener_bin:-${bin_dir}/listener-quick-reread}"
natsd_binary="${natsd_bin:-${bin_dir}/natsd}"
readonly interrupt_stop_listener_binary natsd_binary
say "listener: ${listener_binary}"
say "listener of interrupt (stop): ${interrupt_stop_listener_binary}"
say "natsd: ${natsd_binary}"

# provision gives this run's NATS the buckets a listener copies and the fixture's marker stream
# (fixturebuckets): no listener creates one of those buckets, and refillrig's
# seed -create and recreate act only on a server a fixture provisioned. Every start on an emptied
# store runs it before the listener starts.
provision() {
  if ! "$fixturebuckets" -url "$nats_url" >>"${run_dir}/fixturebuckets.log" 2>&1; then
    say "ERR: fixturebuckets could not provision ${nats_url}; see ${run_dir}/fixturebuckets.log"
    return 1
  fi
}

# await_line waits for the listener log line the arguments name (refillrig await) and prints its
# time, the time of the signal it sent (0 for none), and the offset past it.
await_line() {
  "$rig" await -log "$listener_log" "$@"
}

# await_start starts the log reader and waits for it to open and seek the log before returning.
# This guarantees it is armed before the listener continues; await_finish reaps it and reads its
# result. Both functions run in this shell, never a command substitution.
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

# wait_ready waits for both the listener to serve and the self-health monitor's ticker to be armed.
# The ticker starts after ready and before monitor started, which bounds every tick on its grid.
wait_ready() {
  local line
  line="$(await_line -offset "$listener_start_offset" -match 'envoy-listener ready' -timeout 180s)"
  ready_ns="${line%% *}"
  line="$(await_line -offset "$listener_start_offset" -match 'self-health monitor started' -timeout 10s)"
  monitor_ns="${line%% *}"
}

# fresh stops whatever runs, empties the store, and starts NATS for the scenario directory name,
# provisioned.
fresh() {
  run_dir="${out_dir}/$1"
  mkdir -p "$run_dir"
  nats_starts=0
  reset_nats
}

# Keep numbering NATS logs when a scenario needs a new store in the same directory.
reset_nats() {
  stop_listener
  stop_nats
  rm -rf "$nats_store_dir"
  start_nats
  provision
}

# poll_start polls one list (sessions, interests or metrics) into <run_dir>/<name>-<list>.jsonl
# until poll_stop.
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

# wait_whole waits until the list (sessions or interests) answers 200 with count rows.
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

# wait_polls waits until each poll file named after the first two arguments holds count answers
# begun after the Unix time in nanoseconds: the answers a judge reads past the moment it holds the
# list to the bucket, or past the stale bound. A line the poll is still writing is not counted. It
# fails 60 s after that moment, or after it was called when that is later.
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

# clear_tick finds an interval between the latest possible preceding scheduled tick and the
# earliest possible next one, leaving window seconds for the phase. The ticker starts between
# ready_ns and monitor_ns and keeps its 30 s grid. A start uncertainty with no such interval fails.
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

# sleep_until_ms sleeps until the Unix time in milliseconds, if it is still ahead.
sleep_until_ms() {
  local wait_ms=$(($1 - $(date +%s%N) / 1000000))
  ((wait_ms > 0)) || return 0
  sleep "$((wait_ms / 1000)).$(printf '%03d' $((wait_ms % 1000)))"
}

log_offset() {
  stat -c %s "$listener_log"
}

# verdict prints the scenario's verdict line and records it for the exit status.
verdict() {
  local name=$1 line=$2
  printf 'verdict %s %s\n' "$name" "$line"
  verdicts+=("${line%% *}")
  verdict_names+=("$name")
}

# combine folds the phase verdict lines given as "phase: line" into one: FAIL naming every phase
# that failed, else INVALID naming every phase that missed its window, else PASS with every
# phase's notes; phases are separated by " | ".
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

# judge runs refillrig judge, turning a rig error into an INVALID line, never a pass. Each command
# is recorded in <run_dir>/judge.commands, so the evidence can be judged again.
judge() {
  printf '%q ' "$rig" judge "$@" >>"${run_dir}/judge.commands"
  printf '\n' >>"${run_dir}/judge.commands"
  "$rig" judge "$@" 2>"${run_dir}/judge.err" || printf 'INVALID the rig could not judge: %s\n' "$(tr '\n' ' ' <"${run_dir}/judge.err")"
}

# start_readhold starts refillrig readhold on the run's NATS address, on a port of its own,
# relaying to NATS, and sets readhold_url once it prints where it listens.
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

# arm_readhold arms the relay for phase name on bucket kind, by a file moved into place whole, and
# waits up to 10 s for the relay's armed line of that phase past offset in its log.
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

# end_phase ends a reread phase in which the rig could not do what the arguments name: it continues
# the listener, stops the polls and sets phase_fatal, since what the next phase's buckets hold is
# then unknown.
end_phase() {
  kill -CONT "$listener_pid"
  poll_stop
  phase_result="INVALID the rig could not $*"
  phase_fatal=1
}

# reread_phase recreates one bucket clear of a self-health tick, polls both lists until the read
# of the new bucket has completed, and judges it into phase_result. The listener is stopped while
# the rig deletes, creates and fills the bucket, so the read its watcher begins once it runs again
# (its stream probe finds the new stream at once) reads the whole bucket, as one that a recreate
# between two probes gets. The relay holds that read from half its records on until the recreated
# list's poll has an answer that began inside it (refillrig release): the read waits for the
# observation, and only for it, never for a set time, so how long the read runs and how long an
# answer takes decide nothing. That poll starts once the listener has continued, so its observing
# answer waits behind no request the stop held. It runs in this shell, not a command substitution,
# so the pollers it starts are this shell's to stop on any exit.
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
  say "${name}: recreating the ${kind} bucket with ${after}, the listener stopped"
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
  # judge reread holds the list to the new bucket from 1 s after the read completed (its -settle);
  # the polls end once both lists have answered after_polls times past that.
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

# run_reread registers old and both through the listener, then recreates the session bucket
# holding both with changed titles and new, the interest bucket holding both with changed
# directories and new, and the session bucket again with the very records it holds, so only its
# creation time changes. A phase that could not recreate its bucket, or arm the relay, ends the
# scenario: what the next phase expects the buckets to hold is unknown. The listener reaches NATS
# through the relay in this scenario alone, and stops before it, so it never loses NATS before its
# shutdown.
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
  # Each phase: label|poll file name|bucket|the copy before|the bucket after|the other list's records.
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

# run_interrupt interrupts the read of a recreated 21,000-record session bucket the moment it
# begins: the listener is stopped while the rig recreates and fills the bucket, and the read its
# watcher begins once it runs again is the one interrupted, by SIGSTOP (mode stop) or SIGKILL and a
# restart (mode restart) of NATS, sent the moment that read's install line appears. Mode stop starts
# interrupt_stop_listener_binary, whose stopped read times out after 2 s and is read again 500 ms
# later; start_listener reads listener_binary, which this function's local names.
run_interrupt() {
  local mode=$1 n=$interrupt_count side=$interrupt_side_count offset line interrupted signal=STOP completed="" later tick_crossed=0 result
  local listener_binary=$listener_binary
  [[ "$mode" != stop ]] || listener_binary=$interrupt_stop_listener_binary
  fresh "interrupt-${mode}"
  start_listener
  wait_ready
  say "interrupt (${mode}): seeding old=${side} and both=${n} sessions, and their interests"
  "$rig" seed -nats "$nats_url" -buckets sessions -sets "old=${side},both=${n}" >&2
  # Every session has an interest, so no list row needs a bucket read to join one.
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
  # await_start returns only after the reader is armed.
  kill -CONT "$listener_pid"
  if await_finish; then
    line=$awaited
  else
    line="0 0 0"
  fi
  interrupted="$(cut -d' ' -f2 <<<"$line")"
  case "$mode" in
    stop)
      # Stopped, NATS sends nothing more, and once the listener has applied what it already
      # received, the session registry's scan idle timeout (2 s in the test build this mode starts)
      # ends the scan as timed out (or the watcher ends). Wait for its log and for
      # a list poll before continuing NATS.
      say "interrupt (stop): NATS stopped; waiting for the incomplete scan and a poll"
      await_line -offset "$offset" -after-ns "$interrupted" -timeout 60s \
        -match 'session registry cache warm-up@timed out' -match 'session registry watcher stopped' >/dev/null || true
      if ((interrupted > 0)); then
        wait_polls "$interrupted" 1 "${run_dir}/interrupt-sessions.jsonl"
      fi
      kill -CONT "$nats_pid"
      say "interrupt (stop): NATS continued $((($(date +%s%N) - interrupted) / 1000000)) ms after it was stopped"
      ;;
    restart)
      # A run whose read never began killed nothing: kill NATS here, so the wait cannot hang.
      kill -KILL "$nats_pid" 2>/dev/null || true
      wait "$nats_pid" 2>/dev/null || true
      nats_pid=""
      # Require an answer begun after the interruption before NATS can complete the read.
      # The judge checks that this answer still holds the complete old copy.
      say "interrupt (restart): NATS killed; waiting for the disconnect and a poll before restart"
      await_line -offset "$offset" -after-ns $((interrupted - 1000000000)) -match 'envoy nats disconnected' \
        -timeout 30s >/dev/null || true
      if ((interrupted > 0)); then
        wait_polls "$interrupted" 1 "${run_dir}/interrupt-sessions.jsonl"
      fi
      start_nats
      ;;
  esac
  # judge interrupt holds the list to the new bucket from 2 s after the last read that completed
  # (its -settle): the poll ends once it has answered after_polls times past that, and past any
  # read that completed while it waited.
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

# live_shape runs one attempt at one shape of recreate-live into phase_result, on a NATS and
# listener of its own, with its evidence in <out>/<dir>.
# The old session bucket has a 30 s MaxAge and holds hb, written so its old record expires 3.5 s
# after the recreate, and same and chg, written pads+1 times, which makes the old stream shorter (0)
# or longer (2) than the new one. The recreate lands 2 to 4 s after the latest possible scheduled
# tick, before the next, with the listener running, and 200 ms after one of the session watcher's
# stream probes, which it sends every 2 s from its first read. This leaves most of the 2 s interval
# for the larger fill to finish before the next probe finds the new stream. The new bucket holds
# new, chg at a changed value, same as it was and hb renewed. NATS is stopped for 4 s from the
# moment the watcher logs that finding, which holds
# the read of the new bucket back, so hb's old record expires after the copy stopped following and
# before the read delivers its renewal: the copy must keep it. A listener that finds a recreate only
# by the tick's Check fails both shapes.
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
  # The session bucket is empty, so its first read's warm-up line comes as the read begins, and
  # with it the watcher's first stream probe is armed.
  line="$(await_line -offset "$listener_start_offset" -match 'session registry cache warm-up' -timeout 10s)"
  probe_ms=$((${line%% *} / 1000000))
  now_ms=$(($(date +%s%N) / 1000000))
  monitor_ms=$((monitor_ns / 1000000))
  # The first tick at least live_ttl_seconds - 4 s ahead, so hb's write, live_ttl_seconds - 3.5 s
  # before the recreate, is still ahead too. Schedule from the later bound on ticker start.
  recreate_ms=$((monitor_ms + ((now_ms + live_ttl_seconds * 1000 - 4000 - monitor_ms) / 30000 + 1) * 30000 + 2000 + (2200 - (monitor_ms - probe_ms) % 2000) % 2000))
  say "recreate-live (${shape}): recreating the session bucket in $(((recreate_ms - now_ms) / 1000)) s, $(((recreate_ms - monitor_ms) % 30000)) ms after the latest possible self-health tick"
  sleep_until_ms $((recreate_ms + live_renewed_expiry_ms - live_ttl_seconds * 1000))
  renewed_from="$(date +%s%N)"
  "$rig" seed -nats "$nats_url" -buckets sessions -sets "hb=1:1" >&2
  renewed_to="$(date +%s%N)"
  # same and chg are written after hb, so their old records expire live_ttl_seconds - 22 s (8 s)
  # after the recreate: past the finding, about 1.8 s after it (the recreate lands 200 ms after a
  # probe), from which the copy keeps every record of the old copy until its read of the new bucket
  # completes, about 4 s later. A copy that still follows at 8 s loses them: missing rows.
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
  # judge recreate-live holds the list to the new bucket from 1 s after both the read and the fill
  # are done (its -settle): the poll ends once it has answered after_polls times past that.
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

# run_recreate_live runs each shape and folds the two into the scenario's verdict line.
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

# live_attempts runs one shape (live_shape) into phase_result. A shape whose verdict is INVALID runs
# again on a fresh NATS and listener, up to 3 attempts in all. A PASS or a FAIL ends the shape. The
# first attempt's evidence is in recreate-live/<shape>, a later one's in
# recreate-live/<shape>-attempt-<k>. When the shape took more than one attempt, its line says on
# which attempt it ended and quotes the INVALID reason of each earlier attempt. Three INVALIDs are
# INVALID, with all three reasons.
#
# A stop can miss the intended window if NATS has sent the whole new bucket before it arrives. A
# set of 3,000 makes the new bucket larger than the 2 MB initial push-consumer flow-control window,
# so the scan needs data beyond that window; the recreate starts 200 ms after a probe to give the
# larger fill most of the next probe interval. A missed window remains INVALID, never a PASS.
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

# run_hook runs a --during-refuse or --after-refuse command with the listener's URL and the seeded
# role's holder exported, its output in <run_dir>/<name>.log.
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

# list_answer prints what a list route answers right now: its status and body, cut short.
list_answer() {
  curl -sS --max-time 10 -D - "${listener_url}$1" 2>&1 | tr -d '\r' | grep -E '^(HTTP|Retry-After)|^[[{]' | cut -c1-200 | tr '\n' ' '
}

# refuse_boot starts on full buckets. Every list answer is the refilling 503 or the whole bucket.
refuse_boot() {
  say "refuse (boot): seeding ${boot_count} sessions and interests before the listener starts"
  "$rig" seed -nats "$nats_url" -create -buckets sessions,interests -sets "boot=${boot_count}" >&2
  poll_start boot sessions "boot=${boot_count}"
  poll_start boot interests "boot=${boot_count}"
  poll_start boot metrics "" -interval 20ms
  start_listener
  wait_ready
  wait_whole sessions "$boot_count"
  wait_whole interests "$boot_count"
  # judge boot reads the lists' answers after they are whole: the polls end once each has answered
  # after_polls times past that.
  wait_polls "$(date +%s%N)" "$after_polls" "${run_dir}/boot-sessions.jsonl" "${run_dir}/boot-interests.jsonl" \
    "${run_dir}/boot-metrics.jsonl"
  poll_stop
  phase_result="$(judge boot -sessions-obs "${run_dir}/boot-sessions.jsonl" \
    -interests-obs "${run_dir}/boot-interests.jsonl" -metrics-obs "${run_dir}/boot-metrics.jsonl" \
    -sets "boot=${boot_count}")"
}

# refuse_outage stops NATS past the stale bound and starts it again. With a fixture
# TTL, set both buckets' MaxAge before starting the listener, and judge the bound it implies.
refuse_outage() {
  local ttl=$1 bound=$stale_bound_seconds
  local sets down_ns restart_ns seeded_ns total=$((outage_count + outage_api_count))
  local ttl_flags=()
  if ((ttl > 0)); then
    "$rig" seed -nats "$nats_url" -create -buckets sessions,interests -ttl "${ttl}s" -sets "" >&2
    bound=$((ttl / 2))
    ttl_flags=(-ttl "${ttl}s")
  fi
  start_listener
  wait_ready
  sets="bulk=${outage_count},api=${outage_api_count}"
  seeded_ns="$(date +%s%N)"
  "$rig" seed -nats "$nats_url" -buckets sessions,interests -sets "bulk=${outage_count}" >&2
  "$rig" register -url "$listener_url" -sets "api=${outage_api_count}" -role "$refill_role" >&2
  wait_whole sessions "$total"
  wait_whole interests "$total"
  # Leave the CPU some room while polling the outage and any user hook.
  poll_start outage sessions "$sets" -interval 100ms
  poll_start outage interests "$sets" -interval 100ms
  poll_start outage metrics "" -interval 250ms
  # The judged window opens on an answer of each poll from before the outage.
  wait_polls "$(date +%s%N)" 1 "${run_dir}/outage-sessions.jsonl" "${run_dir}/outage-interests.jsonl" \
    "${run_dir}/outage-metrics.jsonl"
  down_ns="$(date +%s%N)"
  say "refuse (outage): NATS stopped; waiting past the ${bound} s bound"
  stop_nats
  # judge outage holds both lists to the refilling 503, and /metrics to no sample, from 5 s past
  # the bound (its -margin): NATS stays down until each poll has answered after_polls times past
  # that.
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
  # judge outage reads the lists' answers once NATS is back and they are whole: the polls end once
  # each has answered after_polls times past that.
  wait_polls "$(date +%s%N)" "$after_polls" "${run_dir}/outage-sessions.jsonl" "${run_dir}/outage-interests.jsonl" \
    "${run_dir}/outage-metrics.jsonl"
  # The judged window ends before the after-refuse hook runs: a hook may register a session of its
  # own (an MCP server's envoy_sessions check does), which is not a record the rig seeded.
  poll_stop
  run_hook after-refuse "$after_refuse"
  phase_result="$(judge outage -sessions-obs "${run_dir}/outage-sessions.jsonl" \
    -interests-obs "${run_dir}/outage-interests.jsonl" -metrics-obs "${run_dir}/outage-metrics.jsonl" \
    -sets "$sets" -down-ns "$down_ns" -restart-ns "$restart_ns" -seeded-ns "$seeded_ns" \
    -bound "${bound}s" "${ttl_flags[@]}")"
}

# refuse_empty checks that a complete read of nothing is 200 [] and a 0 sample.
refuse_empty() {
  local status_sessions status_interests metrics_text body
  start_listener
  wait_ready
  if ! wait_whole sessions 0 60 || ! wait_whole interests 0 60; then
    phase_result="FAIL the lists of empty buckets never answered 200 []: GET /v1/sessions $(list_answer /v1/sessions)"
  else
    status_sessions="$(curl -sS -o "${run_dir}/empty-sessions.json" -w '%{http_code}' "${listener_url}/v1/sessions")"
    status_interests="$(curl -sS -o "${run_dir}/empty-interests.json" -w '%{http_code}' "${listener_url}/v1/interests/")"
    metrics_text="$(curl -sS "${listener_url}/metrics" | grep -E '^envoy_active_(sessions|interests) ' | tr '\n' ' ')"
    body="$(cat "${run_dir}/empty-sessions.json") $(cat "${run_dir}/empty-interests.json")"
    if [[ "$status_sessions $status_interests" == "200 200" && "$body" == "[] []" &&
      "$metrics_text" == *"envoy_active_sessions 0 "* && "$metrics_text" == *"envoy_active_interests 0 "* ]]; then
      phase_result="PASS both lists 200 [], ${metrics_text% }"
    else
      phase_result="FAIL lists ${status_sessions} ${status_interests} ${body}, metrics: ${metrics_text:-no samples}"
    fi
  fi
}

run_refuse() {
  local name=$1 ttl=$2 parts=() phase
  shift 2
  fresh refuse
  for phase in "$@"; do
    ((${#parts[@]} == 0)) || reset_nats
    "refuse_$phase" "$ttl"
    parts+=("${phase}: ${phase_result}")
    say "${parts[-1]}"
  done
  verdict "$name" "$(combine "${parts[@]}")"
}

expected=()
if [[ -n "$shard_part" ]]; then
  expected=("$shard_part")
  case "$shard_part" in
    reread) run_reread ;;
    'interrupt(stop)') run_interrupt stop ;;
    'interrupt(restart)') run_interrupt restart ;;
    recreate-live-shorter)
      live_attempts shorter 0
      verdict recreate-live-shorter "$phase_result"
      ;;
    recreate-live-longer)
      live_attempts longer "$live_pads"
      verdict recreate-live-longer "$phase_result"
      ;;
    refuse-boot-empty) run_refuse refuse-boot-empty 0 boot empty ;;
    refuse-outage) run_refuse refuse-outage "$shard_outage_ttl" outage ;;
  esac
else
  if [[ "$scenario" == reread || "$scenario" == all ]]; then
    expected+=(reread)
    run_reread
  fi
  if [[ "$scenario" == interrupt || "$scenario" == all ]]; then
    if [[ "$interrupt_by" != restart ]]; then
      expected+=('interrupt(stop)')
      run_interrupt stop
    fi
    if [[ "$interrupt_by" != stop ]]; then
      expected+=('interrupt(restart)')
      run_interrupt restart
    fi
  fi
  if [[ "$scenario" == recreate-live || "$scenario" == all ]]; then
    expected+=(recreate-live)
    run_recreate_live
  fi
  if [[ "$scenario" == refuse || "$scenario" == all ]]; then
    expected+=(refuse)
    run_refuse refuse 0 boot outage empty
  fi
fi

stop_listener
stop_nats
status=0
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
