#!/usr/bin/env bash
# smoke-role-takeover.sh — live proof that a role claim is weighed on the process that holds it:
# a second process that resumed a live session's id can neither take, release nor outlast that
# session's role (INFRA-783), and a soft claim naming a predecessor takes the role only from a
# predecessor that is gone or is the claimant's own client instance (INFRA-404, R8 and A5 of
# dispatch://INFRA-404/spec); and that once a session holding a role restarts, the role lookup
# and the session listing name the same holder (INFRA-2747).
#
# It builds natsd, fixturebuckets and the listener from this checkout, or uses binaries from the
# directory LEGION_ENVOY_STACK_BIN names. --base-rev and --listener-bin still choose the listener.
# It starts natsd on loopback, provisions its buckets with fixturebuckets, then starts the listener
# on loopback, as packages/envoy-client/test/envoy-stack.ts does. natsd listens on a loopback
# address it claims for itself (127.0.0.1 off Linux), which the smoke reads from its log.
# Real client processes drive each row:
#
#   - one Bun process per Oh My Pi Envoy extension instance (scripts/role-takeover/omp-client.ts),
#     each loading this checkout's extensions/envoy.ts against the stand-in host the package's own
#     suite uses, so each process is one client instance with one client instance id;
#   - the real Claude Code channel server (packages/claude-envoy/bin/envoy-channel.ts), one per
#     `claude` process, spawned and driven over MCP by scripts/role-takeover/claude-client.ts,
#     which is also the parent whose handoff file a `/clear` writes.
#
# No model provider, no credential and no container: `go` and `bun`. Every client reaches the
# listener through a recording proxy of its own (scripts/role-takeover/listener-proxy.ts), so what
# each client sent and what the listener answered it is read from a log rather than inferred.
#
# The listener runs with a live window of seconds (`session_live_window`), because every row now
# turns on whether a claim's holder is still answering for it: a holder renews its claim by
# registering, and a claim nobody renewed inside that window is the next claimant's to take. A
# row that waits that window out waits for the listener to say so — `role_unrenewed`, or the
# claim a refused process keeps asking for being granted — and never for a sleep.
#
# The rows, each printed with its outcome:
#
#   R8 row 1  a claim under the id that holds the role takes it once nobody has answered for
#             that claim inside the live window — an Oh My Pi plugin reload, which claims after
#             the window has passed, and a Claude Code channel server restart inside it, which
#             is refused 409 naming its own session and keeps asking until the window passes.
#   R8 row 2  an Oh My Pi fork gets its parent's role: the predecessor's live entry carries the
#             claimant's own client instance id (R6 case 2).
#   R8 row 3  an Oh My Pi move, in one process, to a session whose records name the held role gets
#             it, by the same case.
#   R8 row 4  a Claude Code `/clear` handoff gets the role: the deregistration removes the
#             process's own entry (R7), and the claim then finds no live predecessor (R6 case 1).
#   INFRA-783 a second process that resumed a live session's id is refused the role that session
#             holds (409 naming the holder), is granted it once the holder stops renewing the
#             claim and the window passes, and a release from the process that no longer holds
#             the claim frees nothing. The Oh My Pi story drives all three; the Claude Code
#             story drives the refusal, with the holder answering for its claim throughout, so
#             the second server's asking again leaves the role where it is.
#   R8 row 5  a claim naming a predecessor that is live inside another client instance is refused
#             409 naming it, in Oh My Pi (A5 scenario 1) and in the Claude Code `/clear` handoff
#             (A5 scenario 2).
#   A5        a refused process stays registered, and takes the role on its next session event
#             once the predecessor that held it is gone.
#   INFRA-783 an older client's hand-back marks a live holder's claim: a release of that role's
#             own lane topic, under the holder's own session id, stating no `client_instance_id`
#             — the shape a client built before this change sends — frees nothing, marks the
#             claim, and the lookup answers `handed_back`. The holder is a current client, which
#             reads a marked claim as a role it does not hold, so it claims the role back at its
#             next heartbeat and keeps taking the lane's messages.
#   INFRA-783 the same hand-back from an old-build client, which does not read the mark and so
#             never claims back, frees the role one live window plus up to one reap interval
#             later while that client is still registering: no registration renews a marked
#             claim, so its renewal lapses, and a claim the hand-back marked is the one kind a
#             pass frees while the session its holder registered under is still alive.
#   INFRA-783 a client that states no process at all keeps its role across several live windows:
#             a registration carrying no `client_instance_id` renews the claims of its own
#             session that name none, which is the shape every claim standing at a deploy is in.
#   INFRA-2747 a session that holds a role restarts: its process is killed, a new one starts
#             under the same session id and is granted the role once the live window passes, and
#             within 90 s of that process's first registration the role lookup and the session
#             listing name the same holder, or both name none. The lookup reads the claim record
#             and the listing the listener's copy of the role claims, so a copy that lost the
#             claim shows as the holder listed with no role.
#
# `--base-rev <rev>` builds the listener from that revision instead of the working copy, leaving
# every client as it is here. It reads the revision without touching this working copy:
# `jj --ignore-working-copy log` resolves it and `git archive` extracts packages/envoy. Against
# `main@origin` at b601d25b (2026-11-13) none of the eighteen rows fail. The eleven of seventeen
# that once failed there were counted in cybermonklabs/legion#2875 (277768d83e, 2026-11-07)
# against the main of that day, which did not yet have the listener rule those rows drive; main
# has carried that change since, so `--base-rev main@origin` is no longer a negative control for
# them. The INFRA-2747 row passes there too: with nothing taken out of its copy, that listener's
# copy names the restarted holder's role as the claim record does. That row's negative control is
# SMOKE_DROP_ROLE_FROM_COPY=1 against a scratch build, below. The revision must be a5f0cf479ba
# (2026-10-27) or newer: the listener is run with PORT=0 and its port is read from the `addr` of
# its "envoy-listener listening" line (local-stack.sh's listener_addr), which an older listener
# logs as the address it was configured with, `127.0.0.1:0`, rather than the one it bound. Such a
# run waits out the 90 s and refuses with "the listener reported no address it serves on".
#
# `--listener-bin <path>` runs that built listener in place of building one, so a control can run
# a scratch build; natsd and fixturebuckets still come from this checkout or the directory
# LEGION_ENVOY_STACK_BIN names. A path that is not an executable file is refused, and so is
# `--listener-bin` beside `--base-rev`, since each chooses the listener.
#
# SMOKE_DROP_ROLE_FROM_COPY=1 turns the INFRA-2747 row into its own control (c-live-restart of
# dispatch://INFRA-2747/verification): once the restarted process's claim is granted, the row asks
# the listener to take the role out of its copy (`POST /debug/role-copy/drop?role=<role>`, which
# only a scratch-tree patch serves, passed with `--listener-bin`) and fails saying so on any answer
# that is not a 2xx, and it sends that process nothing more, so only the listener's own repair of
# its copy can put the role back. A listener that repairs its copy within the window passes the
# row; one that does not lists the holder with no role until the window ends, and the row fails.
#
# Exit status: 0 PASS (every row held); 1 FAIL (the failing rows are listed); 2 refused (a
# prerequisite is missing or the configuration is invalid); 129, 130, 143 on SIGHUP, SIGINT,
# SIGTERM. See scripts/README.md.
set -euo pipefail

# The Claude Code channel server heartbeats on a timer of its own; the Oh My Pi extension's
# heartbeat is this script's to tick (`{"op":"heartbeat"}` in omp-client.ts), so its interval is
# set past the run and every Oh My Pi pass is driven. A Claude Code process that must keep
# answering for its claim gets the short interval, or is told to register through a tool
# (`renew_claude`); one that must stop answering gets the long one.
readonly claude_heartbeat_ms=1000
readonly claude_quiet_heartbeat_ms=3600000
readonly omp_heartbeat_ms=600000
# The deadline one Oh My Pi pass gets, set on its own rather than from the heartbeat above:
# ENVOY_PASS_DEADLINE_MS has a floor of 30 s (MIN_PASS_DEADLINE_MS in
# packages/envoy-client/src/envoy-settings.ts), and a pass that takes the heartbeat's ten minutes
# to be abandoned would hang a row instead of failing it.
readonly omp_pass_deadline_ms=30000
# The listener's own windows for this run.
#
# ENVOY_SESSION_LIVE_WINDOW is how long a registration keeps a session live and, with it, how long
# a claim stands renewed: the rows where a second process takes over wait it out, so it is seconds
# rather than the five minutes a deployment runs. It is the whole budget between a holder's last
# registration and a claimant's claim in the rows where the holder must still be answering, so
# each such row puts nothing between the two but that answer and the claim (below).
#
# ENVOY_ROLE_CLAIM_REAP_INTERVAL is the role claim reaper's period, short so that every row is
# swept several times. The one claim the reaper frees in this run is the one a hand-back marked:
# no registration renews a marked claim, so it goes within one more reap interval of its renewal
# lapsing, though the client that handed it back goes on registering that session id.
# ENVOY_SESSION_GONE_HORIZON keeps its hour-long default all the same, since every unmarked
# claim is kept while its holder's session reads short of `gone`, which is what leaves every
# other row's holder in its role.
#
# The rows that wait a window out still prove what they claim, and the reaper is why they are
# worth driving at all. A row where a claimant must be refused is decided inside the window: the
# holder answers for its claim immediately before the claim is made, so no pass can have touched
# it. A process that resumes a holder's session is started first, and a Claude Code channel
# server, which claims as it starts, has that claim held at its proxy until the holder has
# answered (start_claude's HOLD_PATH, release_held), so no process start falls inside the window.
# The held claim must still be answered inside the server's own call budget, two calls of 5 s,
# or the server gives it up, which the row reports by name (claims_answered).
# A row where the role must move reads the listener's own word for the move — the lookup's 404
# (`role_unrenewed`), or a claim granted — and that word reads the same whether the standing claim
# lapsed where it stood or a pass had already removed it. In both the role went to the process
# that kept asking for it, and in neither did it go to a process while another was still
# answering for the claim.
#
# What a row reads afterwards — the session the role's claim names, the process it names, whether
# the registry holds a session — is read whatever the holder's state (role_holder, role_instance,
# registered and unregistered in listener-api.sh): the claim and the registry entry stand past the
# window, and how long ago a session last registered is the script's own pace, which on a loaded
# machine can exceed the window between one registration and the reads that follow it. A read
# that needs the holder live (a message forwarded to it, the live_role_holder of the row that
# keeps a role across live windows) or a claim the reaper has not freed yet (the hand-back row's
# mark) follows the holder's registration directly.
readonly session_live_window=10s
readonly live_window_seconds="${session_live_window%s}"
readonly role_claim_reap_interval=2s
readonly curl_max_time=20
readonly client_reply_timeout=180
readonly listener_wait_timeout=60
# How long a refused Oh My Pi process is given to be granted the role once its holder stops
# renewing the claim: the live window above, the heartbeat passes that ask again inside it, and
# room for a loaded machine.
readonly takeover_timeout=90
# The live restart row's window (c-live-restart of dispatch://INFRA-2747/verification): from the
# restarted process's first registration, the role lookup and the session listing have one
# deployment heartbeat, 90 s, to name the same holder.
readonly live_restart_window=90

refuse() {
  printf 'smoke-role-takeover: %s\n' "$1" >&2
  exit 2
}

note() {
  printf '[%s] %s\n' "$(date -u +%H:%M:%SZ)" "$*"
}

# now_ms: the wall clock in milliseconds, the clock the recording proxy stamps each request with
# (`at`), so a time this script reads and one a client's log carries are read against each other.
now_ms() {
  local now=${EPOCHREALTIME/[.,]/}
  printf '%s' "$((10#$now / 1000))"
}

# elapsed FROM_MS TO_MS: the time between two now_ms readings, in seconds to the millisecond.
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

# The loopback stack this smoke shares with smoke-registration-stall.sh (--local-stack): how it
# builds the binaries, provisions natsd, starts the services and reads their bound ports.
# shellcheck source=packages/pi-envoy/scripts/local-stack.sh
source "${script_dir}/local-stack.sh"

# The listener's own HTTP surface: the raw calls every row drives a pre-INFRA-783 client with,
# and the readers of the role lookup and the registry each row states its outcome in. It reads
# `envoy_url`, `work` and `curl_max_time`, all set below.
# shellcheck source=packages/pi-envoy/scripts/listener-api.sh
source "${script_dir}/listener-api.sh"

base_rev=""
listener_bin=""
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

# SMOKE_DROP_ROLE_FROM_COPY=1 makes the live restart row its own control (row10_live_restart).
case "${SMOKE_DROP_ROLE_FROM_COPY:-}" in
  "" | 0) drop_role_from_copy=0 ;;
  1) drop_role_from_copy=1 ;;
  *) refuse "SMOKE_DROP_ROLE_FROM_COPY is 1 or unset, not '${SMOKE_DROP_ROLE_FROM_COPY}'" ;;
esac
readonly drop_role_from_copy

[[ -n "${EPOCHREALTIME:-}" ]] || refuse "bash 5 or later is required (EPOCHREALTIME)"

required=(bun curl jq)
[[ -n "$stack_bin" && -z "$base_rev" ]] || required=(go "${required[@]}")
[[ -z "$base_rev" ]] || required+=(jj git tar)
for tool in "${required[@]}"; do
  command -v "$tool" >/dev/null 2>&1 || refuse "${tool} is required"
done
for driver in listener-proxy.ts omp-client.ts host-stub.ts claude-client.ts; do
  [[ -r "${drivers}/${driver}" ]] || refuse "${drivers}/${driver} is not readable"
done
[[ -r "${repo_root}/packages/pi-envoy/extensions/envoy.ts" ]] ||
  refuse "the Oh My Pi extension under test is not readable"
[[ -r "$channel_server" ]] ||
  refuse "the Claude Code channel server (${channel_server}) is not readable"
[[ -f "${repo_root}/node_modules/nats/package.json" ]] ||
  refuse "${repo_root}/node_modules has no nats package: run bun install in the checkout"

# ---- scratch, processes and teardown ----------------------------------------------------------
work="$(mktemp -d "${TMPDIR:-/tmp}/smoke-role-takeover.XXXXXX")"
readonly work
mkdir -p "${work}/logs" "${work}/bin" "${work}/proxies"
readonly run_id="${RANDOM}${RANDOM}"

# Every process this run started, and every stdin this shell holds open for a client.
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

# end_scenario: stops every client and proxy the scenario started, so at most one scenario's
# processes are alive at a time.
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
      # Only regular diagnostics survive Bazel's removal of TMPDIR: no FIFOs, binaries or homes.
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

# wait_for SECONDS COMMAND...: polls COMMAND every 0.2 s; 1 once SECONDS have passed.
wait_for() {
  local seconds=$1
  shift
  poll_until "$seconds" 0.2 "$@"
}

# ---- the results -------------------------------------------------------------------------------
# One row of R8's table (or one of A5's own claims), its outcome and the evidence for it. A failed
# check never stops the run: every row is driven, so one run says which rows hold and which do not.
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

# expect WHAT ACTUAL EXPECTED: records the first failure of the row and goes on.
expect() {
  if [[ "$2" == "$3" ]]; then
    note "   ok: $1 — ${2}"
    return 0
  fi
  note "   FAILED: $1 — got ${2:-<empty>}, want ${3}"
  [[ -n "$current_failure" ]] || current_failure="$1 — got ${2:-<empty>}, want ${3}"
}

# expect_true WHAT COMMAND...: the same for a condition with no value to print.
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

# end_row: prints the row's verdict line, `PASS: <row> — <evidence>` or `FAIL: <row> — <its first
# failure>`, as the row ends. The end of the run lists each failed row again.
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

# ---- the services ------------------------------------------------------------------------------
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
  # A read of the object store alone: it moves no bookmark and never touches this working copy.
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
  # A build made elsewhere, such as a control's scratch tree, run as it is: nothing here builds
  # or copies it.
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

# natsd and the listener each bind ports the kernel chooses and report them, so no port of theirs
# is one this script picked and another process could have taken first.
set_natsd_argv "$natsd_exe" "${work}/nats-store" monitor
(exec env -i PATH="$PATH" HOME="${work}/nats-home" "${natsd_argv[@]}") \
  >"${work}/logs/natsd.log" 2>&1 &
service_pids+=($!)
wait_for 60 natsd_serving "${work}/logs/natsd.log" ||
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

# The two windows this run's listener carries are appended to the assignments local-stack.sh
# hands out, so the two smokes that share that file are run exactly as they were.
set_listener_env "$nats_url" "smoke-role-takeover-$$"
listener_env+=(
  ENVOY_SESSION_LIVE_WINDOW="$session_live_window"
  ENVOY_ROLE_CLAIM_REAP_INTERVAL="$role_claim_reap_interval"
)
(exec env -i PATH="$PATH" HOME="${work}/listener-home" "${listener_env[@]}" \
  "$listener_exe") >"${work}/logs/listener.log" 2>&1 &
service_pids+=($!)
wait_for 90 listener_addr "${work}/logs/listener.log" ||
  refuse "the listener reported no address it serves on: $(tail -n 5 "${work}/logs/listener.log")"
envoy_url="http://$(listener_addr "${work}/logs/listener.log")"
readonly envoy_url
wait_for 90 listener_healthy "$envoy_url" ||
  refuse "the listener did not become healthy: $(tail -n 5 "${work}/logs/listener.log")"
note "the listener is healthy at ${envoy_url}"

# The client processes every row is driven with, and the log readers each row states what a
# client sent in: one recording proxy and one process per client, the command channel to it, and
# the two ways a row makes a holder answer for its claim. It reads `work`, `drivers`,
# `repo_root`, `channel_server`, `envoy_url`, `nats_url`, the two Oh My Pi windows, the two
# client timeouts and `run_id`, all set above.
# shellcheck source=packages/pi-envoy/scripts/role-takeover/clients.sh
source "${drivers}/clients.sh"

# ---- the rows -----------------------------------------------------------------------------------
role_for() {
  printf 'smoke-takeover-%s-%s' "$1" "$run_id"
}

session_for() {
  printf 'ses_smoke_%s_%s' "$1" "$run_id"
}

# R8 row 1, Oh My Pi: the extension instance goes away without deregistering (a plugin reload
# leaves the session's registration standing) and a new instance comes up on the same session id,
# whose transcript records the claim. Its claim is under the id that holds the role, and the
# process that made the standing claim is gone: what grants it is that nobody renewed that claim
# inside the live window, which is the only thing that now hands a role to a second process
# claiming under the holder's own session id.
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
  # SIGKILL, so the registration outlives the instance, as it does across a reload.
  kill -KILL "${client_pid[omp-reload-1]}" 2>/dev/null || true
  wait "${client_pid[omp-reload-1]}" 2>/dev/null || true
  expect_true "the session is still registered after the instance is gone" registered "$session"

  # The reloaded instance starts while the window runs out: nothing renews the gone instance's
  # claim, and only a claim the listener reads as unrenewed is the next instance's to take.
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

# R8 row 1, Claude Code: the channel server is killed and another starts on the same session id,
# reading the role record this one wrote. Its claim names that same id as its predecessor, which
# is the id that holds the role.
#
# The restart happens inside the live window, where a `claude --resume` and a channel-server
# restart land: the gone server renewed its claim at its last registration, so that claim still
# stands and the first thing the restarted server hears is a 409 naming this very session. What
# the row proves is that it keeps asking — each heartbeat presses the record again — and is
# granted the role one window later, rather than being left roleless for the life of the
# process (dispatch://INFRA-783).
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
  # The restarted server starts before the first one goes, on the short heartbeat: the row turns
  # on the claim being pressed again, which is what each heartbeat does. It claims the role back
  # as it starts, and its proxy holds that claim, so how long a channel server takes to start is
  # no part of the window the claim must land in. Its registrations renew nothing meanwhile: a
  # registration renews only a claim its own process holds.
  start_claude cc-restart-2 "$session" "$state" "$claude_heartbeat_ms" /v1/roles/set
  # The claim is renewed at the last moment the first server has: the window the restarted
  # server's first claim is weighed inside starts here, and this row is about a claim made inside
  # it. The first server then goes and the held claim goes on to the listener, so the restarted
  # server hears the answer as it starts, inside its own call budget, and only then is up.
  renew_claude cc-restart-1
  send cc-restart-1 '{"op":"kill"}'
  release_held cc-restart-2
  claude_ready cc-restart-2
  note "   the restarted server's first claim waited $(first_claim_held_ms cc-restart-2 "$session" "$session") ms at its proxy"
  expect_true "the restarted server got the answer to the claim it made as it started" \
    claims_answered cc-restart-2
  # SIGKILL, so the gone server deregistered nothing: its registration and its claim outlive it.
  expect "the gone server sent no deregistration" "$(delete_answer cc-restart-1 "$session" deleted)" ""
  # A listener that grants the claim and one that refuses it both answer it; a listener that
  # never sees one leaves the status below empty, which is the row's failure to report.
  wait_for "$listener_wait_timeout" made_claim cc-restart-2 "$session" "$session" || true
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
  evidence "${session} kept ${role} across a channel server restart from client instance ${first} to ${second}: refused 409 naming ${session} inside the ${session_live_window} live window, asked again on each heartbeat, and granted once nobody had renewed ${first}'s claim"
  end_row
  end_scenario
}

# R8 row 2: a fork mints a new id in the same process, and its branch is a copy of its parent's,
# so it records the claim. The claim names the parent, whose live entry carries this same client
# instance id (R6 case 2).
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
  # The parent answers for its claim immediately before the fork claims, so the row turns on the
  # client instance the parent's entry carries and never on a window that ran out beneath it.
  renew_omp omp-fork "$parent"
  send omp-fork "$(jq -nc --arg s "$child" '{op:"switch",session:$s,reason:"fork"}')"
  expect "the fork claims naming its parent" "$(claim_status omp-fork "$child" "$parent")" "200"
  expect "the fork holds the role" "$(role_holder "$role")" "$child"
  expect_true "the parent's entry carried this instance's id" \
    test "$(instance_id omp-fork "$parent")" = "$(instance_id omp-fork "$child")"
  evidence "${child} took ${role} from ${parent}, live inside the window and registered by this same client instance $(instance_id omp-fork "$child")"
  end_row
  end_scenario
}

# R8 row 3: a move in the same process to a session whose records name the held role. The claim
# names the id the role was held under, whose live entry is this same client instance's.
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
  # As in row 2: the id the role is held under answers for its claim right before the move, so
  # the predecessor that claim names is live and is this instance's.
  renew_omp omp-move "$held"
  send omp-move "$(jq -nc --arg s "$moved" --arg r "$role" '{op:"switch",session:$s,reason:"resume",roles:[$r]}')"
  expect "the move claims naming the id the role was held under" "$(claim_status omp-move "$moved" "$held")" "200"
  expect "the session moved to holds the role" "$(role_holder "$role")" "$moved"
  evidence "${moved} took ${role} from the live ${held} inside one client instance $(instance_id omp-move "$moved")"
  end_row
  end_scenario
}

# R8 row 4: a `/clear` mints a new id in one channel server process. The handoff deregisters the
# old id carrying this process's client instance id, which removes its own entry (R7), and the
# claim then finds no live predecessor (R6 case 1). The claim it is weighed against is still
# standing: this server claimed the role moments earlier and the handoff follows at once, so
# nothing has had a live window to lapse in.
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
  send cc-handoff "$(jq -nc --arg s "$after" '{op:"clear",session:$s}')"
  wait_for "$listener_wait_timeout" made_claim cc-handoff "$after" "$before" || true
  # What this row turns on is that the predecessor's entry is this process's own and goes, not
  # the body R7 added to say so; the body is in the evidence below.
  expect_true "the deregistration removed this process's own entry" unregistered "$before"
  expect "the claim naming the pre-/clear id is granted" "$(claim_status cc-handoff "$after" "$before")" "200"
  expect "the session after the /clear holds the role" "$(role_holder "$role")" "$after"
  evidence "${after} took ${role} from ${before}, whose entry this process deregistered as client instance $(instance_id cc-handoff "$after") (the listener answered deleted=$(delete_answer cc-handoff "$before" deleted))"
  end_row
  end_scenario
}

# INFRA-783, Oh My Pi. One story of two processes on one session id, which is what a continuation
# resuming a live session is: A holds the role under X and keeps answering for its claim, B
# resumes X and is held off, A then stops answering and B takes the role, and A's release on its
# way out frees nothing of B's.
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
  # A answers for its claim immediately before B claims, so B is weighed against a claim inside
  # the live window however long B's process took to start.
  renew_omp omp-a "$x"
  send omp-b "$(jq -nc --arg s "$x" --arg r "$role" '{op:"start",session:$s,roles:[$r]}')"
  instance_b="$(instance_id omp-b "$x")"
  expect "process B is another client instance" \
    "$([[ -n "$instance_b" && "$instance_b" != "$instance_a" ]] && echo different || echo same)" "different"
  expect "process B registered X last" \
    "$([[ "$(registered_at omp-b "$x")" -gt "$(registered_at omp-a "$x")" ]] && echo later || echo earlier)" "later"
  expect "process B's claim under X is refused" "$(claim_status omp-b "$x" "")" "409"
  expect "the refusal names X as the holder" "$(claim_holder omp-b "$x" "")" "$x"
  expect "process A keeps the role" "$(role_holder "$role")" "$x"
  expect "the listener names A's process as the one holding it" "$(role_instance "$role")" "$instance_a"
  evidence "${x} kept ${role} with client instance ${instance_a}, which answers for the claim; ${instance_b}, which resumed ${x} and registered it last, was refused 409 naming ${x}"
  end_row

  begin_row "INFRA-783 — the second process is granted the role once the holder stops renewing its claim"
  # Nothing renews A's claim from here: the Oh My Pi heartbeat is this script's to tick, and it
  # ticks no more for A. B's own registrations keep X live, so the lookup goes on naming X under
  # another process, which is the one refusal a heartbeat pass asks about again.
  # granted_after_asking: B's claim where it has been granted, and one more heartbeat pass where
  # it has not. It is a predicate `poll_until` drives, so B asks again on every pass of the
  # takeover budget until the claim lands.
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
  # A's branch records a release, so A ends its hold and hands the role topic back naming its own
  # process. A is the second process in X now — the standing claim is B's — and a release frees
  # the claims of the process that asks and no others, so B keeps the role. This is the incident
  # itself: the process whose claim is gone leaves, and the live holder is untouched by it.
  send omp-a "$(jq -nc --arg s "$left" '{op:"switch",session:$s,reason:"new",roles:[null]}')"
  expect_true "process A handed the role topic back" \
    wait_for "$listener_wait_timeout" released omp-a "$x" "$topic"
  expect "the listener took the release" "$(release_status omp-a "$x" "$topic")" "200"
  expect "the release named A's process" "$(release_instance omp-a "$x" "$topic")" "$instance_a"
  expect "A's deregistration of X removed nothing either" "$(delete_answer omp-a "$x" deleted)" "false"
  expect "the role is still held under X" "$(role_holder "$role")" "$x"
  expect "process B still holds it" "$(role_instance "$role")" "$instance_b"
  evidence "${instance_a} handed ${topic} back for ${x} and left the id; ${instance_b}'s claim of ${role} stood through it"
  end_row
  end_scenario
}

# R8 row 5 (A5 scenario 1), Oh My Pi: a soft claim naming a predecessor that is live inside
# another client instance is refused.
#
# The live predecessor is built from two session ids rather than from one. Process D claims the
# role under Q and moves it to P, so the role is held under P by D's own process; process C then
# resumes P and forks away from it, and its fork's claim names P. Built the other way — one id,
# resumed by a second process that then takes the role under it — it proves this rule no longer:
# that second process is refused under that id now, and the claim it makes is decided on the
# standing claim rather than on the predecessor it names.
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
  # C's resume of P reads P's registration, which names the role's topic, and soft-claims the role
  # under P; that claim must be refused, as the second process in a live holder's session. D
  # answers for its claim immediately before it, so it is weighed against a claim renewed inside
  # the live window however long C's process took to start.
  renew_omp omp-d "$p"
  send omp-c "$(jq -nc --arg s "$p" '{op:"start",session:$s,roles:[]}')"
  instance_c="$(instance_id omp-c "$p")"
  expect "process C is another client instance" \
    "$([[ -n "$instance_c" && "$instance_c" != "$instance_d" ]] && echo different || echo same)" "different"
  # C registered P last, which is what a predecessor read would find; D answers again here, so
  # the predecessor C is about to name is live and is D's.
  renew_omp omp-d "$p"
  send omp-c "$(jq -nc --arg s "$z" --arg r "$role" '{op:"switch",session:$s,reason:"fork",roles:[$r]}')"
  expect "process C's fork claim naming P is refused" "$(claim_status omp-c "$z" "$p")" "409"
  expect "the refusal names P as the holder" "$(claim_holder omp-c "$z" "$p")" "$p"
  expect "process D keeps the role" "$(role_holder "$role")" "$p"
  expect "the listener names D's process as the one holding it" "$(role_instance "$role")" "$instance_d"
  evidence "${z} was refused ${role} (409 naming ${p}), whose entry is live inside client instance ${instance_d}; ${instance_c}, which had resumed ${p}, did not take it"
  end_row

  begin_row "A5 — a refused Oh My Pi process stays registered"
  expect_true "the refused session is registered" registered "$z"
  # A session a process leaves is gone at once where that entry was its own
  # (dispatch://INFRA-392), and stays where it was not: P belongs to D, so C's deregistration of
  # it removed nothing, which is what left a live predecessor for the claim above to be weighed
  # against.
  expect "P's registration stayed with D when C left it" "$(delete_answer omp-c "$p" deleted)" "false"
  evidence "${z} is in the listener's registry with no role, and ${p}, which this process left, stayed registered to ${instance_d}"
  end_row

  begin_row "R8 row 5 — an Oh My Pi move in the refused process is refused too"
  # As above: D answers immediately before the claim, so the predecessor it names is live and is
  # D's however long the rows above took.
  renew_omp omp-d "$p"
  send omp-c "$(jq -nc --arg s "$z2" --arg r "$role" '{op:"tree",session:$s,roles:[$r]}')"
  expect "process C's move claim naming P is refused" "$(claim_status omp-c "$z2" "$p")" "409"
  expect "the refusal names P as the holder" "$(claim_holder omp-c "$z2" "$p")" "$p"
  expect "process D keeps the role" "$(role_holder "$role")" "$p"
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

# INFRA-783 and R8 row 5 (A5 scenario 2), Claude Code. A holds the role under X and answers for
# its claim; B, a second `claude` of the same user, resumes X, reads the role record A wrote and
# is refused the role under that id; A then runs a `/clear` handoff whose claim names X, which B
# registers now, and that claim is refused by the predecessor rule.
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
  # B shares A's plugin data directory, as two `claude` processes of one user do, so it reads the
  # role record A wrote for X and claims it back under that same id as it boots. Its proxy holds
  # that claim until A has answered for its own, so how long B takes to start is no part of the
  # window B's claim is weighed inside; B is up only once that claim is answered.
  start_claude cc-b "$x" "$state" "$claude_heartbeat_ms" /v1/roles/set
  # A answers for its claim here rather than on a timer of its own: this row needs A's claim to
  # be inside the live window when B claims, and the row below needs B to have registered X
  # last, which two servers heartbeating against each other would settle by coin toss.
  renew_claude cc-a
  release_held cc-b
  claude_ready cc-b
  note "   B's first claim waited $(first_claim_held_ms cc-b "$x" "$x") ms at its proxy"
  expect_true "process B got the answer to the claim it made as it started" claims_answered cc-b
  wait_for "$listener_wait_timeout" made_claim cc-b "$x" "$x" || true
  # A answers for its claim again, now that B has made its first: B asks again on each heartbeat
  # from here, and this row is what happens while the holder is still answering — the role stays
  # with A's process, and B's asking changes nothing. B's next claim is granted once A's answer is
  # a live window old, so the role is read first, right behind that answer.
  renew_claude cc-a
  expect "process A keeps the role" "$(role_holder "$role")" "$x"
  expect "the listener names A's process as the one holding it" "$(role_instance "$role")" "$instance_a"
  instance_b="$(instance_id cc-b "$x")"
  expect "process B is another client instance" \
    "$([[ -n "$instance_b" && "$instance_b" != "$instance_a" ]] && echo different || echo same)" "different"
  # B's first claim, read on its own: every later one it makes while A answers is refused the
  # same way, and the row is about the first.
  expect "process B's claim under X is refused" "$(first_claim_status cc-b "$x" "$x")" "409"
  expect "the refusal names X as the holder" "$(first_claim_holder cc-b "$x" "$x")" "$x"
  expect_true "the refused server kept the role record of X, which is the live holder's" test -f "$record"
  evidence "${x} kept ${role} with client instance ${instance_a}; ${instance_b}, which resumed ${x}, was refused 409 naming ${x} and left the record of ${x} where its writer can still use it"
  end_row

  begin_row "R8 row 5 (A5 scenario 2) — a Claude Code /clear handoff naming a predecessor live inside another client instance is refused"
  # A answers again immediately before its handoff, so the role it hands off is still its own: B
  # asks again on each heartbeat and is granted once A's answer is a live window old. B's next
  # heartbeat registers X after that answer, which is what the wait below reads.
  renew_claude cc-a
  registered_last() {
    [[ "$(registered_at cc-b "$x")" -gt "$(registered_at cc-a "$x")" ]]
  }
  expect_true "process B registered X last" wait_for "$listener_wait_timeout" registered_last
  send cc-a "$(jq -nc --arg s "$x2" '{op:"clear",session:$s}')"
  # A listener that refuses the handoff's claim leaves the process holding a role it no longer
  # has, which its re-assertion then asks about; one that grants it makes no re-assertion at all,
  # and the empty status below is this row's failure to report.
  wait_for "$listener_wait_timeout" made_claim cc-a "$x2" "$x" || true
  wait_for 15 made_claim cc-a "$x2" "" || true
  expect "process B's entry stayed: A's deregistration of X removed nothing" "$(delete_answer cc-a "$x" deleted)" "false"
  expect "the listener said why it stayed" "$(delete_answer cc-a "$x" reason)" "the registration belongs to another client instance"
  expect "process A registered its new id" \
    "$([[ "$(registered_at cc-a "$x2")" -gt 0 ]] && echo registered || echo no)" "registered"
  expect "A's handoff claim naming X is refused" "$(claim_status cc-a "$x2" "$x")" "409"
  expect "the refusal names X as the holder" "$(claim_holder cc-a "$x2" "$x")" "$x"
  expect "A's re-assertion under its new id is refused too" "$(claim_status cc-a "$x2" "")" "409"
  expect "the role stays under X" "$(role_holder "$role")" "$x"
  expect_true "the role record of X survived both refusals" test -f "$record"
  evidence "${x2} was refused ${role} twice (409 naming ${x}), whose entry is live inside client instance ${instance_b}; the claim of ${role} stayed under ${x}"
  end_row
  end_scenario
}

# INFRA-783, Oh My Pi: an older client's hand-back of a role a live process holds. A release
# stating no `client_instance_id` is the shape a client built before this change sends, and it
# can free nothing here: the claim names a process, and a release that cannot say which process
# it is must not take the live holder's role. What it leaves instead is the mark — the lookup
# answers `handed_back`, no registration renews a marked claim, and the role claim reaper would
# free the role at its first pass past the live window, a live window and up to one reap
# interval later.
#
# This is where the design is weakest, so the row drives it on the live surface: the holder is a
# real Oh My Pi process, and what saves it is that a current client reads a marked claim as a
# role it does not hold (`roleHeldBy`) and claims again at its next heartbeat. The claim grant
# writes a fresh record, so the mark goes with the claim it was written on, and the holder has
# its role and its lane back.
row7_handback_mark() {
  local role session topic instance claims handback removed marked marked_holder marked_instance
  local marked_flag
  role="$(role_for r7)"
  session="$(session_for r7)"
  topic="notifications.role.${role}"
  begin_row "INFRA-783 — an older client's hand-back marks a live holder's claim, which the holder claims back at its next heartbeat"
  start_omp omp-handback
  send omp-handback "$(jq -nc --arg s "$session" '{op:"start",session:$s,roles:[]}')"
  send omp-handback "$(jq -nc --arg r "$role" '{op:"tool",name:"envoy_role_set",args:{role:$r}}')"
  expect "the holder holds the role" "$(role_holder "$role")" "$session"
  instance="$(instance_id omp-handback "$session")"
  # A holder that holds its role makes no claim at its heartbeat, so its claims are counted before
  # it answers below, and the one that counts after is its claim-back.
  claims="$(claim_count omp-handback "$session" "")"
  # The holder answers for its claim immediately before the hand-back arrives. No registration
  # renews a marked claim, so the reaper frees it a live window and up to one reap interval after
  # that answer: the hand-back and one lookup that reads the claim's holder, its process and its
  # mark follow the answer directly, and the row states what they said afterwards.
  renew_omp omp-handback "$session"
  handback="$(old_handback "$session" "$topic")"
  removed="$(jq -c '.removed' "${work}/answer.json")"
  marked="$(role_field "$role" "200 404" \
    '[.holder // "", .client_instance_id // "", (.handed_back == true | tostring)] | join("|")')"
  IFS='|' read -r marked_holder marked_instance marked_flag <<<"$marked"
  expect "the old client's hand-back of the role's lane topic is taken" "$handback" "200"
  expect "it removed no topic: the lane topic is the live holder's" "$removed" "[]"
  expect "the claim stands" "$marked_holder" "$session"
  expect "it is still the holder's own process's" "$marked_instance" "$instance"
  expect "the lookup reports the hand-back" "$marked_flag" "true"

  claimed_again() {
    [[ "$(claim_count omp-handback "$session" "")" -gt "$claims" ]]
  }
  unmarked() {
    [[ -z "$(role_handed_back "$role")" ]]
  }
  renew_omp omp-handback "$session"
  expect_true "the holder claimed the role again on that heartbeat" \
    wait_for "$listener_wait_timeout" claimed_again
  expect "that claim is granted" "$(claim_status omp-handback "$session" "")" "200"
  expect_true "the lookup no longer reports the mark" wait_for "$listener_wait_timeout" unmarked
  expect "the holder's own process holds the role" "$(role_instance "$role")" "$instance"
  # The holder answers for its claim immediately before the message is sent: the listener forwards
  # a role's message only to a holder inside the live window, and the reads above take the
  # script's own time.
  renew_omp omp-handback "$session"
  expect "a message on the role lane reaches that holder" \
    "$(listener_post /v1/messages/publish "$(jq -nc --arg t "$topic" \
      '{topic:$t,message:"a message for the role'"'"'s holder"}')")" "200"
  expect "the listener forwarded it to this holder" "$(jq -r '.holder // ""' "${work}/answer.json")" "$session"
  evidence "an old client's hand-back of ${topic} marked ${session}'s claim of ${role} handed back without freeing it, and client instance ${instance} claimed the role again on its next heartbeat, cleared the mark and took the lane's next message"
  end_row
  end_scenario
}

# INFRA-783, an old-build client throughout: the same hand-back, from a client that does not
# read the mark and so never claims back. It is driven by curl alone, because every client in
# this checkout would take the role straight back, which is the row above.
#
# The claim is made stating no process, as a client built before this change makes it, and the
# first registration that states one adopts it — the deploy's own sequence. From there the claim
# names a process, so the hand-back can free nothing and marks it, and the role comes free a
# live window and up to one reap interval later though this client goes on registering the
# whole time: nothing renews a marked claim again, and a marked claim is the one kind a pass
# frees while the session its holder registered under is still alive.
row8_handback_frees() {
  local role session instance topic registrations=0 refused=0
  role="$(role_for r8)"
  session="$(session_for r8)"
  instance="oldclient${run_id}"
  topic="notifications.role.${role}"
  begin_row "INFRA-783 — an older client's hand-back frees the role a live window and up to one reap interval later while that client still runs"
  expect "the old client registers" "$(old_register "$session" "$instance")" "200"
  expect "its claim, which states no process, is granted" "$(old_claim "$session" "$role" "")" "200"
  expect "the claim names no process yet" "$(role_instance "$role")" ""
  expect "its next registration is taken" "$(old_register "$session" "$instance")" "200"
  adopted() {
    [[ "$(role_instance "$role")" == "$instance" ]]
  }
  expect_true "that registration adopted the claim for its own process" \
    wait_for "$listener_wait_timeout" adopted
  expect "the hand-back of the role's lane topic is taken" "$(old_handback "$session" "$topic")" "200"
  expect "it removed no topic: the claim names a process this release cannot be" \
    "$(jq -c '.removed' "${work}/answer.json")" "[]"
  expect "the claim stands, marked handed back" "$(role_handed_back "$role")" "true"
  expect "the role is still held meanwhile" "$(role_holder "$role")" "$session"

  # free_after_registering: the role where the lookup already reports no claim on it, and one
  # more registration from this client where it does not, counted as taken or refused. It is a
  # predicate `poll_until` drives in this shell, so the client keeps registering for as long as the
  # wait runs: its session is live throughout and only the claim's own renewal — which no
  # registration moves now — decides.
  free_after_registering() {
    [[ "$(role_reason "$role")" == "unclaimed" ]] && return 0
    if [[ "$(old_register "$session" "$instance")" == 200 ]]; then
      registrations=$((registrations + 1))
    else
      refused=$((refused + 1))
    fi
    return 1
  }
  expect_true "the role came free a live window and up to one reap interval after the hand-back" \
    poll_until "$takeover_timeout" 1 free_after_registering
  expect "the lookup answers a role no record claims" "$(role_reason "$role")" "unclaimed"
  expect "it names no holder" "$(role_holder "$role")" ""
  expect "no registration the old client sent while it waited was refused" "$refused" "0"
  expect_true "the old client registered while it waited" test "$registrations" -gt 0
  evidence "${session}, registering as client instance ${instance} throughout (${registrations} registrations taken while it waited, none refused), lost ${role} within the ${session_live_window} live window of the hand-back of ${topic} that marked its claim and the ${role_claim_reap_interval} reap interval after it; the lookup answers unclaimed"
  end_row
}

# INFRA-783, an old-build client throughout: a client that states no process at all, which is
# the shape every claim standing at a deploy is in. Its claim names no process, and a
# registration that states none renews exactly the claims of its own session that name none, so
# the role stands through live window after live window of such registrations. Nothing adopts
# the claim meanwhile, because an absent instance names no process to adopt it with.
row9_no_instance() {
  local role session held index
  role="$(role_for r9)"
  session="$(session_for r9)"
  begin_row "INFRA-783 — a client that states no process keeps its role across several live windows"
  expect "the old client registers with no client_instance_id" "$(old_register "$session" "")" "200"
  expect "its claim, which states no process either, is granted" "$(old_claim "$session" "$role" "")" "200"
  expect "the claim names no process" "$(role_instance "$role")" ""
  held=held
  for ((index = 0; index < 3 * live_window_seconds; index++)); do
    old_register "$session" "" >/dev/null
    sleep 1
    [[ "$(live_role_holder "$role")" == "$session" ]] || held=lost
  done
  expect "the role was held at every second of three live windows" "$held" "held"
  expect "the role is still this session's" "$(role_holder "$role")" "$session"
  expect "its claim still names no process" "$(role_instance "$role")" ""
  expect "no hand-back marked it" "$(role_handed_back "$role")" ""
  evidence "${session} held ${role} through $((3 * live_window_seconds))s, three ${session_live_window} live windows, of registrations that state no client_instance_id at all, its claim naming no process throughout"
  end_row
}

# INFRA-2747 (c-live-restart of dispatch://INFRA-2747/verification): a session that holds a role
# restarts. Its Oh My Pi process is killed, so its registration and its claim outlive it, and a
# new process comes up under the same session id with the role in its transcript, as row 1's
# reload does, and is granted the role once nobody has renewed the killed process's claim inside
# the live window. From that process's first registration, the role lookup and the session
# listing have the live restart window to name the same holder, or both to name none. The two
# read different things: the lookup reads the claim record, and the listing reads the listener's
# copy of the role claims, so a copy that lost the claim shows as the holder listed with no role.
#
# The lookup's holder is read off its 200 and off its 404 alike: once the row stops driving the
# process nothing renews the claim, so ten seconds on its holder is lapsed — past the live
# window, not gone — and still holds the role, which the 404 (`holder_lapsed`) names. A reading
# counts only where the lookup answered 200 or 404 and the listing 200, each status read here
# rather than through role_field, which answers an empty holder for any other status and would
# take a 503 for "neither names one".
#
# SMOKE_DROP_ROLE_FROM_COPY=1 is the row's control. Once the claim is granted, the row asks the
# listener to take the role out of its copy (POST /debug/role-copy/drop, which only a scratch
# build serves) and fails saying so where it is not served, and from then on it drives the
# process no more: no heartbeat, so no registration renews the claim and writes it back into
# the copy. The comparison starts once the drop has answered, inside the same window, and what
# can put the role back inside it is then the listener's own repair of its copy alone.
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
  # SIGKILL, so the registration and the claim outlive the process, as they do across a crash.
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

  # listed_holders: the sessions whose row of the listing just read names the role, joined by
  # commas, so two rows naming it read as neither one holder nor none.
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

  # One reading: the lookup, whose holder is read off its answer before the listing overwrites
  # that, and then the listing.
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

  # The listener's own report of its repair of the copy, which the control reads put_back from.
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

# ---- the run ---------------------------------------------------------------------------------
started_at=$SECONDS
row1_omp
row1_claude
row2_fork
row3_move
row4_handoff
row5_omp
row6_predecessor
row5_claude
row7_handback_mark
row8_handback_frees
row9_no_instance
row10_live_restart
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
