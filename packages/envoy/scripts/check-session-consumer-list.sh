#!/usr/bin/env bash
# shellcheck disable=SC2317,SC2329 # cleanup is trap-invoked
# check-session-consumer-list.sh — Proves on a real listener and a NATS server of its own that the
# listener's session consumer sweep reads the stream's whole consumer list when the server reports
# list positions as missing or as an unnamed stand-in, deletes the consumer of a gone session it
# reaches with the floor that consumer stood at, deletes nothing it was not handed, and deletes
# nothing when the list is refused.
#
# Builds and starts natsd (internal/testnats/cmd/natsd, its file store under the work directory, on
# a loopback address claimed for the run) and runs the listener under test against it through
# refillrig's list proxy (internal/testnats/cmd/refillrig listproxy), the listener's only way to
# the server: the proxy passes every byte on unchanged but the answers to the stream's consumer
# list, which it rewrites by a rules file the script moves into place before each listener run.
# The rewritten answers are controlled protocol input, shaped as nats-server v2.15.1 shapes them,
# not a reproduced cluster outage.
#
# The stream holds 513 consumers, in the server's list order (by name): the listener's durable at
# position 0, the consumers of 255 sessions registered through the listener at 1 to 255, and those
# of 257 sessions with no record (refillrig stale) at 256 to 512. Each case snapshots the stream
# (refillrig snapshot), checks that layout and writes its rules (refillrig listrules), starts the
# listener, waits for its sweep's first line, stops it, snapshots again and judges (refillrig
# listjudge). Each case prints one line:
#
#   verdict <case> PASS <what it saw>
#   verdict <case> FAIL <reasons>
#   verdict <case> INVALID <reason>   the run missed what it was to observe, or the layout differs
set -euo pipefail
# This rig's NATS is a throwaway server with no users. nats.go refuses an nkey when the server sends
# no nonce ("nats: nkeys not supported by the server"), so no process here inherits an operator's
# NATS_NKEY_SEED or NATS_NKEY_SEED_FILE.
unset NATS_NKEY_SEED NATS_NKEY_SEED_FILE

usage() {
  cat <<'EOF'
Usage: check-session-consumer-list.sh --listener <path> --work <dir>
                                      [--case missing-only|boundary|refusal|all] [--natsd-bin <path>]

Run the listener at <path> against a throwaway NATS server through a proxy that rewrites the
stream's consumer list answers, and prove, per case:
  missing-only  positions 256 to 511 reported missing: the sweep asks offsets 0, 256 and 512,
                deletes the stale consumer at 512 with its floor recorded, and deletes and
                records nothing for the missing ones
  boundary      the live consumer at position 100 replaced by the server's unnamed stand-in and
                reported missing, positions after 256 reported missing: the next offset is still
                256 and the stale consumer at 256 is deleted with its floor recorded
  refusal       the first page refused as a cluster with no meta leader refuses it: the sweep
                reports the error and deletes nothing; the grant probe's page passes unchanged

Options:
  --listener <path>   the listener binary under test (required)
  --work <dir>        evidence directory, new or empty (required)
  --case <case>       one case, or all (default) in the order above
  --natsd-bin <path>  run this natsd instead of building it; it must honor -a and -p

Exit status: 0 every verdict PASS, 1 a FAIL, 4 an INVALID and no FAIL, 2 usage, 3 environment.
Ports: CHECK_SCL_NATS_PORT (14242), CHECK_SCL_PORT (19040).
EOF
}

command_line=("$0" "$@")
case_name=all
listener_bin=""
natsd_bin=""
work_dir=""
while (($#)); do
  case "$1" in
    --help | -h)
      usage
      exit 0
      ;;
    --listener | --work | --case | --natsd-bin)
      if (($# < 2)); then
        printf 'ERR: %s needs a value\n' "$1" >&2
        usage >&2
        exit 2
      fi
      case "$1" in
        --listener) listener_bin=$2 ;;
        --work) work_dir=$2 ;;
        --case) case_name=$2 ;;
        --natsd-bin) natsd_bin=$2 ;;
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
case "$case_name" in
  missing-only | boundary | refusal) cases=("$case_name") ;;
  all) cases=(missing-only boundary refusal) ;;
  *)
    printf 'ERR: unknown case: %s\n' "$case_name" >&2
    exit 2
    ;;
esac
if [[ -z "$listener_bin" || -z "$work_dir" ]]; then
  printf 'ERR: --listener and --work are required\n' >&2
  usage >&2
  exit 2
fi
for binary in "$listener_bin" "$natsd_bin"; do
  if [[ -n "$binary" && ! -x "$binary" ]]; then
    printf 'ERR: not an executable: %s\n' "$binary" >&2
    exit 2
  fi
done
if [[ -e "$work_dir" && (! -d "$work_dir" || -n "$(ls -A "$work_dir")") ]]; then
  printf 'ERR: --work %s must be a new or empty directory\n' "$work_dir" >&2
  exit 2
fi

script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
readonly script_dir
envoy_dir="$(cd "${script_dir}/.." && pwd)"
readonly envoy_dir

nats_port="${CHECK_SCL_NATS_PORT:-14242}"
listener_port="${CHECK_SCL_PORT:-19040}"
readonly nats_port listener_port
readonly listener_url="http://127.0.0.1:${listener_port}"
# NATS and the proxy listen on a loopback address of this run's own (lib/nats-host.sh), so no
# client of another stack on this machine reaches them, and none of this run's reaches another's.
# shellcheck source-path=SCRIPTDIR source=lib/nats-host.sh
. "${script_dir}/lib/nats-host.sh"
nats_url=""
proxy_url=""

# The listener runs under the machine id refillrig's records name (records.go machineID), so its
# durable is listener-e2e-refill, first in the server's list order. The live set fills the rest of
# the list's first page (nats-server v2.15.1 answers 256 positions a page, JSApiListLimit); the
# stale set the second and one position of a third. The stream holds pad_count messages, more than
# the stale set has, before the stale consumers are created, so each stale consumer starts inside it
# at a sequence of its own (refillrig stale) and has a floor no other stale consumer has.
readonly machine=e2e-refill
readonly live_count=255
readonly stale_count=257
readonly pad_count=$((stale_count + 7))
readonly sets="live=${live_count},stale=${stale_count}"
# The sweep's period for every listener run, so its first pass comes within 30 s of its start
# (the pass falls at a phase of the period the host name decides, cmd/listener sweepPhase).
readonly sweep_interval=30s
# The grant probe (bus.SessionConsumers.ProbeConsumerCalls) asks the list at this offset. The
# kept-role sweep probes at its first pass, inside its first 5 minutes, while no consumer call of
# the listener has succeeded yet (cmd/listener holdsConsumerGrant).
readonly probe_offset=2147483647
readonly probe_wait_seconds=330

mkdir -p "$work_dir"
work_dir="$(cd "$work_dir" && pwd)"
readonly work_dir
readonly bin_dir="${work_dir}/bin"
readonly nats_store_dir="${work_dir}/nats-store"
readonly lock_file="${work_dir}/run.lock"
readonly rig="${bin_dir}/refillrig"
readonly rules_file="${work_dir}/rules.json"
readonly proxy_log="${work_dir}/listproxy.jsonl"
readonly nats_log="${work_dir}/nats.log"
readonly standin_fixture="${envoy_dir}/internal/bus/testdata/consumer-list/all-offline.json"

nats_pid=""
proxy_pid=""
listener_pid=""
run_dir=""
listener_log=""
listener_start_offset=0
proxy_log_offset=0
listener_started=0
verdicts=()

say() { printf 'check-session-consumer-list: %s\n' "$*" >&2; }

# cleanup stops what this run started and exits with rc, the status the trap that ran it passes (as
# e2e-refill.sh's does).
cleanup() {
  local rc=$1
  trap - EXIT INT TERM
  set +e
  for pid in "$listener_pid" "$proxy_pid" "$nats_pid"; do
    if [[ -n "$pid" ]] && kill -0 "$pid" 2>/dev/null; then
      kill -CONT "$pid" 2>/dev/null
      kill "$pid" 2>/dev/null
      wait "$pid" 2>/dev/null
    fi
  done
  rm -rf "$nats_store_dir"
  release_nats_host
  exit "$rc"
}

for command in curl flock go setsid sha256sum; do
  command -v "$command" >/dev/null || {
    printf 'ERR: required command is unavailable: %s\n' "$command" >&2
    exit 3
  }
done

# The work directory belongs to one run at a time, as e2e-refill.sh's output directory does.
exec {lock_fd}>"$lock_file"
flock -n "$lock_fd" || {
  printf 'ERR: another run of check-session-consumer-list.sh is using %s\n' "$work_dir" >&2
  exit 3
}
trap 'cleanup "$?"' EXIT
trap 'cleanup 130' INT
trap 'cleanup 143' TERM

# command.txt records what ran: the command line, the checkout's revision, and the listener binary's
# digest and Go build information (its module, VCS revision and whether its tree was modified).
{
  printf 'command:'
  printf ' %q' "${command_line[@]}"
  printf '\ndirectory: %s\nstarted: %s\n' "$PWD" "$(date -u +%Y-%m-%dT%H:%M:%SZ)"
  printf 'checkout: %s\n' "$(git -C "$envoy_dir" rev-parse HEAD 2>/dev/null || echo unavailable)"
  printf 'listener: %s\n' "$listener_bin"
  printf 'listener sha256: %s\n' "$(sha256sum "$listener_bin" | cut -d' ' -f1)"
  printf 'listener build info:\n'
  go version -m "$listener_bin" 2>&1 || echo '  unavailable'
} >"${work_dir}/command.txt"

mkdir -p "$bin_dir"
claim_nats_host "$bin_dir" || exit 3
say "NATS address: ${nats_host}"
say "building refillrig, and natsd unless given"
if ! (
  cd "$envoy_dir" || exit 1
  go build -o "$rig" ./internal/testnats/cmd/refillrig || exit 1
  if [[ -z "$natsd_bin" ]]; then
    go build -o "${bin_dir}/natsd" ./internal/testnats/cmd/natsd || exit 1
  fi
); then
  say "ERR: refillrig or natsd did not build"
  exit 3
fi
natsd_binary="${natsd_bin:-${bin_dir}/natsd}"
readonly natsd_binary
say "listener: ${listener_bin}"
say "natsd: ${natsd_binary}"

# start_nats starts NATS on the run's address, port and store and returns once this server, not
# another one holding the port, answers at the address it reports (e2e-refill.sh's start_nats).
start_nats() {
  : >"$nats_log"
  setsid "$natsd_binary" -a "$nats_host" -p "$nats_port" -store_dir "$nats_store_dir" >"$nats_log" 2>&1 &
  nats_pid=$!
  local deadline=$((SECONDS + 60)) banner address
  while ((SECONDS < deadline)); do
    if ! kill -0 "$nats_pid" 2>/dev/null; then
      say "ERR: the NATS server this script started ended before it was ready"
      cat "$nats_log" >&2
      return 1
    fi
    if grep -q 'Server is ready' "$nats_log"; then
      address="$(sed -n 's/.*Listening for client connections on \([^ ]*:[0-9][0-9]*\)$/\1/p' "$nats_log" | head -n1)"
      if [[ "${address%:*}" != "$nats_host" ]]; then
        say "ERR: NATS reported host ${address%:*}, not ${nats_host} claimed for this run"
        return 1
      fi
      banner="$(curl -s --max-time 1 "telnet://${address}" </dev/null 2>/dev/null || true)"
      if [[ "$banner" == 'INFO '* ]]; then
        nats_url="nats://${address}"
        return 0
      fi
    fi
    sleep 0.25
  done
  say "ERR: NATS did not accept connections on ${nats_host}:${nats_port} within 60 seconds"
  return 1
}

stop_nats() {
  if [[ -n "$nats_pid" ]] && kill -0 "$nats_pid" 2>/dev/null; then
    kill -CONT "$nats_pid" 2>/dev/null || true
    kill "$nats_pid" 2>/dev/null || true
    wait "$nats_pid" 2>/dev/null || true
  fi
  nats_pid=""
}

# start_proxy starts the list proxy on the run's address, on a port of its own, relaying to NATS,
# with the setup rules, which rewrite nothing, and sets proxy_url once it prints where it listens.
start_proxy() {
  printf '{"case":"setup"}\n' >"$rules_file"
  "$rig" listproxy -listen "${nats_host}:0" -target "$nats_url" -rules "$rules_file" \
    -standin "$standin_fixture" -log "$proxy_log" >"${work_dir}/listproxy.out" 2>"${work_dir}/listproxy.err" &
  proxy_pid=$!
  local deadline=$((SECONDS + 30)) address
  while ((SECONDS < deadline)); do
    if ! kill -0 "$proxy_pid" 2>/dev/null; then
      say "ERR: the list proxy ended before it listened: $(tr '\n' ' ' <"${work_dir}/listproxy.err")"
      return 1
    fi
    address="$(sed -n 's/^listproxy listening on //p' "${work_dir}/listproxy.out" | head -n1)"
    if [[ -n "$address" ]]; then
      proxy_url="nats://${address}"
      return 0
    fi
    sleep 0.25
  done
  say "ERR: the list proxy did not listen within 30 seconds"
  return 1
}

stop_proxy() {
  if [[ -n "$proxy_pid" ]] && kill -0 "$proxy_pid" 2>/dev/null; then
    kill "$proxy_pid" 2>/dev/null || true
    wait "$proxy_pid" 2>/dev/null || true
  fi
  proxy_pid=""
}

# start_listener starts the listener on the proxy, its log in <run_dir>/listener.log, and records
# where this start's lines begin (listener_start_offset) and when it started. It runs in a session
# of its own, as e2e-refill.sh's does.
start_listener() {
  listener_log="${run_dir}/listener.log"
  touch "$listener_log"
  listener_start_offset="$(stat -c %s "$listener_log")"
  listener_started=$SECONDS
  PORT="$listener_port" \
    ENVOY_MACHINE_ID="$machine" \
    NATS_URLS="$proxy_url" \
    ENVOY_SESSION_CONSUMER_SWEEP_INTERVAL="$sweep_interval" \
    setsid "$listener_bin" >>"$listener_log" 2>&1 &
  listener_pid=$!
}

# await_line waits for the listener log line the arguments name, from this start's lines on
# (refillrig await).
await_line() {
  "$rig" await -log "$listener_log" -offset "$listener_start_offset" "$@" >/dev/null
}

# stop_listener ends the listener with SIGTERM, and with SIGKILL when its ordered shutdown has not
# ended it within 40 seconds (its own budget is 23), as e2e-refill.sh's does.
stop_listener() {
  if [[ -n "$listener_pid" ]] && kill -0 "$listener_pid" 2>/dev/null; then
    kill -CONT "$listener_pid" 2>/dev/null || true
    kill "$listener_pid" 2>/dev/null || true
    local waited=0
    while kill -0 "$listener_pid" 2>/dev/null && ((waited < 160)); do
      sleep 0.25
      waited=$((waited + 1))
    done
    kill -KILL "$listener_pid" 2>/dev/null || true
    wait "$listener_pid" 2>/dev/null || true
  fi
  listener_pid=""
}

# wait_probe waits for the proxy's log to hold the grant probe's request of the refusal case, up to
# probe_wait_seconds from the listener's start. It reads only the log past the size it had when the
# case's rules were moved into place (proxy_log_offset), and takes a line naming both the case and
# the probe's offset, in any field order. The last grep reads the rest through a process
# substitution, so its status alone is the answer: a match it stops reading at is never turned into
# a miss by the commands feeding it ending on a closed pipe.
wait_probe() {
  local deadline=$((listener_started + probe_wait_seconds))
  while ((SECONDS < deadline)); do
    if grep -qF "\"offset\":${probe_offset}" \
      < <(tail -c "+$((proxy_log_offset + 1))" "$proxy_log" 2>/dev/null | grep -F '"case":"refusal"'); then
      return 0
    fi
    kill -0 "$listener_pid" 2>/dev/null || return 1
    sleep 1
  done
  return 1
}

# verdict prints the case's verdict line, records it in <work>/verdicts.txt and for the exit
# status.
verdict() {
  local name=$1 line=$2
  printf 'verdict %s %s\n' "$name" "$line" | tee -a "${work_dir}/verdicts.txt"
  verdicts+=("${line%% *}")
}

# rig_snapshot snapshots the stream into <run_dir>/<name>.json, straight from NATS.
rig_snapshot() {
  local name=$1
  "$rig" snapshot -nats "$nats_url" -out "${run_dir}/${name}.json" -sets "$sets" -machine "$machine" \
    >&2 2>"${run_dir}/${name}.err"
}

# list_judge runs refillrig listjudge, turning a rig error into an INVALID line, never a pass. The
# command is recorded in <run_dir>/judge.commands, so the evidence can be judged again.
list_judge() {
  local name=$1
  local args=(listjudge -case "$name" -rules "${run_dir}/rules.json" -before "${run_dir}/before.json"
    -after "${run_dir}/after.json" -proxy-log "$proxy_log" -listener-log "$listener_log"
    -offset "$listener_start_offset")
  printf '%q ' "$rig" "${args[@]}" >>"${run_dir}/judge.commands"
  printf '\n' >>"${run_dir}/judge.commands"
  "$rig" "${args[@]}" 2>"${run_dir}/judge.err" ||
    printf 'INVALID the rig could not judge: %s\n' "$(tr '\n' ' ' <"${run_dir}/judge.err")"
}

# run_setup registers the live set through a first listener, which creates the stream, the
# listener's durable and each live session's consumer, stops it, and then creates the stale set's
# consumers straight on NATS. A live session's record stays well inside the listener's one-hour gone
# horizon for the whole run, so no sweep reads it gone. setup_problem names what failed.
setup_problem=""
run_setup() {
  run_dir="${work_dir}/setup"
  mkdir -p "$run_dir"
  start_listener
  if ! await_line -match 'envoy-listener ready' -timeout 180s; then
    setup_problem="the first listener logged no ready line within 180 s"
    return 1
  fi
  say "setup: registering ${live_count} live sessions through the listener"
  if ! "$rig" register -url "$listener_url" -sets "live=${live_count}" >&2; then
    setup_problem="the live sessions could not be registered through the listener"
    return 1
  fi
  stop_listener
  say "setup: creating ${stale_count} stale session consumers straight on NATS"
  if ! "$rig" stale -nats "$nats_url" -sets "stale=${stale_count}" -pad "$pad_count" >&2; then
    setup_problem="the stale session consumers could not be created"
    return 1
  fi
}

# run_case runs one case: the before snapshot and its rules (a layout that differs ends the case
# INVALID), a listener on those rules until its sweep's first line (and, for refusal, the grant
# probe), the after snapshot and the judgement. A new rules file is moved over the one the proxy
# reads, so no request reads half of it, and the proxy log's size just before that move is where
# the case's own entries begin (proxy_log_offset). A registration would create a consumer, and so
# tell the listener the grant holds and spare it the probe, so none is made.
run_case() {
  local name=$1 rules_out rc=0
  run_dir="${work_dir}/${name}"
  mkdir -p "$run_dir"
  if ! rig_snapshot before; then
    verdict "$name" "INVALID the rig could not snapshot the stream before the run: $(tr '\n' ' ' <"${run_dir}/before.err")"
    return 0
  fi
  rules_out="$("$rig" listrules -snapshot "${run_dir}/before.json" -case "$name" -machine "$machine" \
    -out "${run_dir}/rules.json" 2>"${run_dir}/listrules.err")" || rc=$?
  if ((rc == 4)); then
    verdict "$name" "$rules_out"
    return 0
  fi
  if ((rc != 0)); then
    verdict "$name" "INVALID the rig could not write the rules: $(tr '\n' ' ' <"${run_dir}/listrules.err")"
    return 0
  fi
  say "${name}: ${rules_out}"
  cp "${run_dir}/rules.json" "${rules_file}.next"
  proxy_log_offset="$(stat -c %s "$proxy_log")"
  mv -f "${rules_file}.next" "$rules_file"
  start_listener
  if await_line -match 'envoy-listener ready' -timeout 180s; then
    say "${name}: the listener is ready; waiting for its sweep's first line"
    await_line -match 'session consumer sweep pass' \
      -match 'session consumer sweep could not list the session consumers' -timeout 150s ||
      say "${name}: the listener logged no sweep line within 150 s"
    if [[ "$name" == refusal ]]; then
      say "${name}: waiting for the grant probe, up to ${probe_wait_seconds} s from the listener's start"
      wait_probe || say "${name}: no grant probe came"
    fi
  else
    say "${name}: the listener logged no ready line within 180 s"
  fi
  stop_listener
  if ! rig_snapshot after; then
    verdict "$name" "INVALID the rig could not snapshot the stream after the run: $(tr '\n' ' ' <"${run_dir}/after.err")"
    return 0
  fi
  verdict "$name" "$(list_judge "$name")"
}

start_nats || exit 3
start_proxy || exit 3
say "NATS: ${nats_url}; the listener reaches it through the list proxy at ${proxy_url}"
if run_setup; then
  for name in "${cases[@]}"; do
    run_case "$name"
  done
else
  say "setup failed: ${setup_problem}"
  for name in "${cases[@]}"; do
    verdict "$name" "INVALID the setup failed: ${setup_problem}"
  done
fi

stop_listener
stop_proxy
stop_nats
status=0
for result in "${verdicts[@]}"; do
  case "$result" in
    FAIL) status=1 ;;
    PASS) ;;
    *) ((status == 1)) || status=4 ;;
  esac
done
printf 'evidence: %s\n' "$work_dir"
exit "$status"
