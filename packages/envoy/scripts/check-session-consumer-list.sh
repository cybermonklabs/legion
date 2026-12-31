#!/usr/bin/env bash
# shellcheck disable=SC2317,SC2329 # cleanup is trap-invoked
set -euo pipefail
unset NATS_NKEY_SEED NATS_NKEY_SEED_FILE

usage() {
  cat <<'EOF'
Usage: check-session-consumer-list.sh --listener <path> --work <dir>
                                      [--case missing-only|boundary|refusal|all] [--natsd-bin <path>]

Run the listener at <path> against a throwaway NATS server through a proxy that rewrites the
stream's consumer list answers, and prove, per case:
  missing-only  positions 256 to 511 reported missing: the sweep asks offsets 0, 255 and 510,
                deletes the stale consumer at 512 with its floor recorded, and deletes and
                records nothing for the missing ones
  boundary      the live consumer at position 100 replaced by the server's unnamed stand-in and
                reported missing, positions after 256 reported missing: the next offset is still
                255 and the stale consumer at 256 is deleted with its floor recorded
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
# shellcheck source-path=SCRIPTDIR source=lib/nats-host.sh
. "${script_dir}/lib/nats-host.sh"
# shellcheck source-path=SCRIPTDIR source=lib/listener-rig.sh
. "${script_dir}/lib/listener-rig.sh"
nats_url=""
proxy_url=""

readonly machine=e2e-refill
readonly live_count=255
readonly stale_count=257
readonly pad_count=$((stale_count + 7))
readonly sets="live=${live_count},stale=${stale_count}"
readonly sweep_interval=30s
readonly probe_offset=2147483647
readonly probe_wait_seconds=330

mkdir -p "$work_dir"
work_dir="$(cd "$work_dir" && pwd)"
readonly work_dir
readonly bin_dir="${work_dir}/bin"
readonly nats_store_dir="${work_dir}/nats-store"
readonly lock_file="${work_dir}/run.lock"
readonly rig="${bin_dir}/refillrig"
readonly fixturebuckets="${bin_dir}/fixturebuckets"
readonly rules_file="${work_dir}/rules.json"
readonly proxy_log="${work_dir}/listproxy.jsonl"
readonly standin_fixture="${envoy_dir}/internal/bus/testdata/consumer-list/all-offline.json"

nats_pid=""
nats_starts=0
proxy_pid=""
listener_pid=""
run_dir="$work_dir"
listener_log=""
listener_start_offset=0
proxy_log_offset=0
listener_started=0
verdicts=()

say() { printf 'check-session-consumer-list: %s\n' "$*" >&2; }

cleanup() {
  cleanup_rig "$1" "$listener_pid" "$proxy_pid" "$nats_pid"
}

for command in curl flock go setsid sha256sum; do
  command -v "$command" >/dev/null || {
    printf 'ERR: required command is unavailable: %s\n' "$command" >&2
    exit 3
  }
done

exec {lock_fd}>"$lock_file"
flock -n "$lock_fd" || {
  printf 'ERR: another run of check-session-consumer-list.sh is using %s\n' "$work_dir" >&2
  exit 3
}
trap 'cleanup "$?"' EXIT
trap 'cleanup 130' INT
trap 'cleanup 143' TERM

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
say "building refillrig and fixturebuckets, and natsd unless given"
if ! (
  cd "$envoy_dir" || exit 1
  go build $(scripts/nats-server-stamp.sh) -o "$rig" ./internal/testnats/cmd/refillrig || exit 1
  go build $(scripts/nats-server-stamp.sh) -o "$fixturebuckets" ./internal/testnats/cmd/fixturebuckets || exit 1
  if [[ -z "$natsd_bin" ]]; then
    go build $(scripts/nats-server-stamp.sh) -o "${bin_dir}/natsd" ./internal/testnats/cmd/natsd || exit 1
  fi
); then
  say "ERR: refillrig, fixturebuckets or natsd did not build"
  exit 3
fi
natsd_binary="${natsd_bin:-${bin_dir}/natsd}"
listener_binary="$listener_bin"
readonly natsd_binary listener_binary
say "listener: ${listener_binary}"
say "natsd: ${natsd_binary}"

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

start_listener_on_proxy() {
  listener_started=$SECONDS
  start_listener NATS_URLS="$proxy_url" ENVOY_MACHINE_ID="$machine" \
    ENVOY_SESSION_CONSUMER_SWEEP_INTERVAL="$sweep_interval"
}

await_line() {
  "$rig" await -log "$listener_log" -offset "$listener_start_offset" "$@" >/dev/null
}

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

verdict() {
  local name=$1 line=$2
  printf 'verdict %s %s\n' "$name" "$line" | tee -a "${work_dir}/verdicts.txt"
  verdicts+=("${line%% *}")
}

rig_snapshot() {
  local name=$1
  "$rig" snapshot -nats "$nats_url" -out "${run_dir}/${name}.json" -sets "$sets" -machine "$machine" \
    >&2 2>"${run_dir}/${name}.err"
}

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

setup_problem=""
run_setup() {
  run_dir="${work_dir}/setup"
  mkdir -p "$run_dir"
  start_listener_on_proxy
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
  start_listener_on_proxy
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
if ! "$fixturebuckets" -url "$nats_url" -private-projects-synced >"${work_dir}/fixturebuckets.log" 2>&1; then
  say "ERR: fixturebuckets could not provision this run's NATS; see ${work_dir}/fixturebuckets.log"
  exit 3
fi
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
