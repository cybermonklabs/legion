#!/usr/bin/env bash
# run-step.sh: run one named load step.
#
#   run-step.sh -h | --help
#
#   run-step.sh <name> --events <per s> --sessions <n> --requests <per s>
#     [--duration 180s] [--warmup 30s] [--group-warmup 0s] [--grace 20s] [--event-mix <preset or kind=w,...>]
#     [--route-mix <file>] [--human 0.1] [--live <n>] [--rng-seed <n>] [--xact-interval 10ms]
#     [--readers <file>] [--preflight <command>] [--before-generators <command>]
#     [--heap-samples] [--schedule <factor>x:<duration>,...] [--recovery-ref-p99 <ms>]
#     [--out <dir>] [--live-resume 0|1] [--live-stale <n>] [--restart-at <duration>]
#     [--mention-frac <0..1>] [--mentions <n>] [--envoy-rtt <duration>]
#     [--editors 0] [--editor-rate 2] [--editor-docs 10] [--before-window <script>] [--probe]
#
# --probe runs `loadgen probe` after the step's reset and before its `loadgen run`, on the clone the
# step measures: one write of each kind of the step's --event-mix, each with a marker, and one read
# with each identity (a person's header, the shared token, a personal token from tokens.json, which
# `stack.sh seed --corpus dispatch-seed` mints). A write or a read not answered 2xx, or a marked
# write with no row in public.loadtest_event_commits, refuses the step before its window opens
# (WORKLOADS.md, "The probe").
#
# The step name comes first and may contain only letters, digits, '.', '_' and '-'.
# --events and --requests are the write and GET rates per second (0 sends none); --sessions is
# the number of simulated sessions. --duration is the measured window, --warmup runs before it,
# and --grace is the wait for late receipts after the generators stop. --event-mix selects the
# write mix; --route-mix selects the GET mix file (default routes-2026-10-26-1719Z.txt).
# --human is the fraction of writes from people. --live sets the number of dashboard streams
# (default max(1, round(peak requests/s / 30))). --rng-seed seeds the schedules (default 1).
# --xact-interval sets the interval of the transaction-ID sampler (0 disables it).
# --schedule varies the load over the window: each factor multiplies --events and --requests
# for its duration; --duration, if given, must equal the schedule's total. --recovery-ref-p99
# sets the reference request p99 after a drop (default: the last three recovery windows).
# --live-resume 1 measures dashboard reconnects with a resume point. --live-stale makes that many
# sockets resume 12,600 events behind; it needs --live-resume 1, --restart-at and at least
# 12,600 events in the log (`stack.sh seed --min-events 13000`). --restart-at restarts Dispatch
# at an offset within the measured window. --mention-frac selects the fraction of comment
# writes that mention --mentions sessions (default 3). --editors sets the number of browser
# editors; --editor-rate is their updates/s per editor, and --editor-docs the number of seeded
# specs they can edit. See `loadgen run -h` for the underlying workload flags.
#
#   run-step.sh <name> --replay [--rate F] [--reads RHO] [--read-mix M] [--uploads U]
#     [--rng-seed N] [--from D --to D] [--roster N] [--keys-file FILE] [--warmup D]
#     [--gomaxprocs N] [--dispatch-commit REV] [--manifest FILE] [--heap-samples] [--out <dir>]
#     [--before-window <script>] [--preflight <command>] [--before-generators <command>]
#
# From a fresh checkout it sets up, starts and seeds the stack (stack.sh). Then, every step that is
# not part of a series: it rebuilds the binaries from this checkout (stack.sh setup, incremental) and
# refuses a build missing a migration in the seed. If either record lists only its highest
# migration, the check compares only those highest versions. A step of run-series.sh skips
# that: the series did it once, before its first step, and passes its build's commit and dirty flag
# in LOADTEST_SERIES_BUILD, which a run-step.sh that does not hold the series' lock (common.sh)
# ignores. Every step then resets the stack to the seed (stack.sh reset: database recreated from
# dispatch_seed, NATS on a fresh store, listener and Dispatch restarted), runs `loadgen run` and
# renders `loadgen tables` in the step directory, $LOADTEST_ROOT/runs/<name>/ unless --out names
# another (it must not exist or be empty). Dispatch's log is the step's dispatch.log. --envoy-rtt
# starts Dispatch with ENVOY_URL through a latency proxy of that round trip in front of the
# listener (see `stack.sh --help`); otherwise LOADTEST_ENVOY_RTT is cleared. See `loadgen run -h`
# for the generator flags and the files it writes.
# --preflight runs a Bash command after reset with the step directory appended as an argument, and
# --before-generators a Bash command in loadgen after listener setup, before the generators start.
# A non-zero exit from either stops the step before the window opens.
#
# Every flag takes a value but --replay and --heap-samples, which take none. --heap-samples passes
# -heap-samples to `loadgen run`: the sampler then reads Dispatch's heap profile every 15 s inside
# the window. It is off by default, since Dispatch writes that profile itself, so the read is
# charged to the CPU the step measures. Without it the heap columns of the tables show -.
#
# --before-window <script>, in either form, runs <script>, which must be an executable file, with
# the step directory as its one argument, after the reset and before `loadgen run`. Where it exits
# non-zero, the step stops Dispatch and is refused before its window, naming the script and its exit
# status, and leaves the not-run record below.
#
# A --replay step replays the LINUX bundle (`loadgen run -h`, `stack.sh --help`) instead: stack.sh setup
# (incremental; with --dispatch-commit, envoy-dispatch from that commit, a rev that names no commit
# refused before anything starts), start, replay-get (the manifest's parts; for a current build
# --manifest must name the manifest of a dump finished as WORKLOADS.md, Finishing the seed's one-time
# fills, says, since the default, replay-2026-10-26.json, is refused before transfer; compatibility
# and hashes are checked even for cached parts; LOADTEST_REPLAY_ISSUE names the issue the parts are
# file artifacts of and is required), replay-prepare (this build's template, once per build) and
# reset --replay, then `loadgen run -source replay` with the
# -replay-* flags: --rate, --reads, --read-mix, --uploads, --from, --to, --roster and --keys-file
# are -replay-rate, -replay-reads, -replay-read-mix, -replay-uploads, -replay-from, -replay-to,
# -replay-roster and -replay-keys-file. --rate selects the fraction of issues to replay, keeping
# each selected issue's writes whole; --reads adds reads per write using --read-mix. --uploads
# sets the share of versions with a diff to resend as whole-document uploads. --from and --to
# bound the window, --roster sets the session count and --keys-file restricts replay to listed
# issue keys. See `loadgen run -h` for defaults and accepted values. The generated-load flags
# are refused; the synthetic seed and its migration check are not used.
# Dispatch reaches Postgres directly (LOADTEST_PG_DIRECT=1) unless the environment sets
# LOADTEST_PG_DIRECT; --gomaxprocs sets LOADTEST_GOMAXPROCS. The reset's replay/last-reset.json is
# copied into the step directory.
#
# Dispatch (and the listener's latency proxy) are stopped when the step ends, pass or fail, so the
# box is idle between steps; Postgres, the proxy, NATS and the listener keep running (stack.sh stop
# stops them).
# listener.log and nats.log are copied into the step directory, along with envoy-proxy.log if
# --envoy-rtt is set. `loadgen tables -h` describes TABLES.md.
#
# One run at a time per LOADTEST_ROOT (common.sh): a run-step.sh or run-series.sh on a root that
# another run holds is refused before it touches the stack. A step in which a stack process exited,
# or whose commit rows (public.loadtest_event_commits) could not be read, fails: loadgen run exits
# non-zero naming why, and so does this script; it still renders TABLES.md, where the row carries
# the mark.
#
# A step that never opens its window leaves a record of that: every exit of a named step
# before the window, whatever refuses it (a flag, the lock another run holds, a
# step directory that already holds a step, the CPU checks, the build, the migration check, the
# quiet-box gate, the reset, the GOMAXPROCS refusal, `loadgen run` ending before the window, a
# signal), writes <step dir>.not-run.json beside the step directory:
#   name: the step name. step_dir: the step directory.
#   exit_status: the exit status, or null for a signal.
#   reason: the refusal message, or an explanation if the step did not report one.
#   at: the time the record was written (UTC).
#   last_lines: the last 40 lines the step wrote to stdout and stderr combined.
# An attempt removes the record an earlier one left as it starts. An attempt that opens its
# window leaves none. A help request, a call without a valid step name or a step killed by
# SIGKILL writes no record.
#
# The quiet-box gate (common.sh wait_for_quiet_box):
# after the lock and the stack, while Dispatch is stopped, the step reads how busy the box is with
# `loadgen box-busy`, the measure of meta.json's box_busy_before. Above LOADTEST_MAX_BUSY_BEFORE
# (default 0.10) it waits for the box to go quiet, reading it every 30 s until its pauses add up to
# LOADTEST_QUIET_WAIT seconds (default 900; each reading takes 5 s besides), and starts on the first
# reading at or under the bar; `loadgen run` gets
# every reading and the bar (-box-busy-gate, -box-busy-gate-max), which meta.json keeps beside the
# step's own box_busy_before, read after the gate as before. A box still busy past the wait refuses
# the step, and its not-run record carries every reading (box_busy_gate_readings), the bar
# (box_busy_gate_max) and the wait (box_busy_gate_wait_s).
#
# A step whose generator sent more than a tenth over its schedule in a second of the window, or
# recorded nothing scheduled of a kind it was to send, is set aside (see `loadgen run -h`):
# neither a pass nor a failure. This script says so first in its closing lines, and
# TABLES.md says so before its first table; it exits 0 for it, as for a step that ran, so a series
# goes on to its next step.
#
# Environment: LOADTEST_ROOT holds stack state and output (default ${TMPDIR:-/tmp}/dispatch-loadtest).
# LOADTEST_SRC names the source checkout (default: this checkout); LOADTEST_DISPATCH_SRC
# and LOADTEST_DISPATCH_COMMIT select Dispatch's checkout or commit (see `stack.sh --help`
# for those and other settings passed to the stack). common.sh documents the internal lock
# and refusal-record variables and the test overrides for CPU and cgroup reads.
#
# LOADTEST_SERVER_CPUS and LOADTEST_GENERATOR_CPUS (common.sh, CPU pinning) pin the stack and
# loadgen to two CPU lists. Before anything starts, a list taskset refuses, two lists that overlap,
# a generator list that with the server list asks for more CPUs than the pod's CPU quota, a
# LOADTEST_GOMAXPROCS (--gomaxprocs) other than the server list's CPU count and a runtime that
# does not enforce the pin (gVisor) are refused; beside the server list under a quota, a generator
# list that is unset or `auto` becomes the CPUs the quota leaves it, which this script names and
# exports (common.sh generator_cpus). Dispatch's GOMAXPROCS is the server list's CPU
# count when the list is set (common.sh gomaxprocs); meta.json records the GOMAXPROCS the running
# Dispatch was started with, read back from its environment, and a step where it is not the list's
# count is refused before its window opens (loadgen run), which this script says first.
#
# LOADTEST_STATS_SNAPSHOT=1 snapshots the dispatch database's write counters around the load. It
# is for dispatch://INFRA-7548's check c-heap-only, and job/issue-list-run.sh's heap-only mode sets
# it (WORKLOADS.md, "The issue list's checks in a Job"); no other caller does. After the reset and the
# probe, the step runs `vacuum (analyze)` on the database and writes stats-before.json; after
# `loadgen run`, once Dispatch has stopped, so that every backend has reported its counters, it
# writes stats-after.json; both in the step directory (stats_snapshot, below). Where the stack's
# PostgreSQL has pg_walinspect, the step also creates that extension in the database before the
# first snapshot and holds the WAL from it to the second with a replication slot, and writes
# stats-wal.json: the two snapshots' LSNs and pg_get_wal_stats' counts between them by resource
# manager and by record type, workload and background writes alike (stats_wal_hold and
# stats_wal_read, below). Unset or any other value, the step takes none.
set -euo pipefail

here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
stack=$here/stack.sh
not_run_stack=$stack
# shellcheck source=packages/envoy/loadtest/common.sh
source "$here/common.sh"
case ${1:-} in
  -h | --help) help_text ;;
esac
resolve_paths
export LOADTEST_ENVOY_RTT=

[ $# -ge 1 ] || usage
name=$1
shift
case $name in
  -* | "") die "the step name comes first, before the flags, not '$name'" ;;
esac
[[ $name =~ ^[A-Za-z0-9._-]+$ ]] || die "step name '$name' may hold only letters, digits, '.', '_' and '-'"
((${#name} <= 184)) || die "step name must hold at most 184 ASCII characters so its sequence and full user-agent tag fit Dispatch's 256-byte access-log field"

replay=false
for flag in "$@"; do
  [ "$flag" = --replay ] && replay=true
done

out=$ROOT/runs/$name
for ((i = 1; i <= $#; i++)); do
  case ${!i} in
    --replay | --heap-samples | --probe) ;;
    --out)
      i=$((i + 1))
      if ((i <= $#)) && [ -n "${!i}" ]; then out=${!i}; fi
      ;;
    *) i=$((i + 1)) ;;
  esac
done
out=$(realpath -m -- "$out")

not_run_name=$name not_run_dir=$out not_run_file=$(not_run_record "$out")
rm -f -- "$not_run_file"
not_run_attempt=$(mktemp -d)
export LOADTEST_DIE_FILE=$not_run_attempt/refusal
exec > >(trap '' INT TERM HUP && exec tee -a -- "$not_run_attempt/output" 9>&-)
not_run_tee_out=$!
exec 2> >(trap '' INT TERM HUP && exec tee -a -- "$not_run_attempt/output" >&2 9>&-)
not_run_tee_err=$!
not_run_step_ours=false not_run_dispatch_up=false
not_run_wal_held=false

finish() {
  local status=$? refusal="" opened=false exit_status=null reason lines i gate='{}'
  set +e
  [ ! -s "$LOADTEST_DIE_FILE" ] || refusal=$(<"$LOADTEST_DIE_FILE")
  if $not_run_dispatch_up; then "$not_run_stack" stop dispatch envoy_proxy; fi
  if $not_run_wal_held; then stats_psql -c "select pg_drop_replication_slot('$stats_wal_slot')" >/dev/null 2>&1; fi
  if $not_run_step_ours && window_start "$not_run_dir" >/dev/null; then opened=true; fi
  exec >/dev/null 2>&1
  for ((i = 0; i < 100; i++)); do
    lock_pid_alive "$not_run_tee_out" || lock_pid_alive "$not_run_tee_err" || break
    sleep 0.05
  done
  if $opened; then
    rm -f -- "$not_run_file"
  else
    if ((status == 0)); then
      reason="${0##*/} was stopped by a signal (SIGTERM, SIGINT or SIGHUP) before the window opened"
    elif [ -n "$refusal" ]; then
      exit_status=$status reason=$refusal
    else
      exit_status=$status
      reason="${0##*/} exited $status before the window opened, with no refusal of its own: a command it ran failed (last_lines)"
    fi
    lines=$(tail -n 40 -- "$not_run_attempt/output")
    ((${#QUIET_READINGS[@]} == 0)) ||
      gate="{\"box_busy_gate_readings\":[$(quiet_readings ,)],\"box_busy_gate_max\":$QUIET_BAR,\"box_busy_gate_wait_s\":$QUIET_WAIT}"
    mkdir -p -- "$(dirname -- "$not_run_file")" &&
      jq -n --arg name "$not_run_name" --arg dir "$not_run_dir" --argjson status "$exit_status" \
        --arg reason "$reason" --arg at "$(date -u +%Y-%m-%dT%H:%M:%SZ)" --argjson gate "$gate" --arg lines "$lines" \
        '{name: $name, step_dir: $dir, exit_status: $status, reason: $reason, at: $at} + $gate +
          {last_lines: (if $lines == "" then [] else ($lines | split("\n")) end)}' >"$not_run_file.tmp" &&
      mv -f -- "$not_run_file.tmp" "$not_run_file"
  fi
  rm -rf -- "$not_run_attempt"
  exit "$status"
}
trap finish EXIT

args=()
have_events=false have_sessions=false have_requests=false
manifest="" gomaxprocs="" dispatch_rev="" probe=false event_mix=""
preflight="" before_window=""
while [ $# -gt 0 ]; do
  flag=$1
  if [ "$flag" = --replay ]; then
    shift
    continue
  fi
  if [ "$flag" = --heap-samples ]; then
    args+=(-heap-samples)
    shift
    continue
  fi
  if [ "$flag" = --probe ]; then
    $replay && die "--probe is not a replay flag: a --replay step sends the bundle's logged writes"
    probe=true
    shift
    continue
  fi
  [ $# -ge 2 ] || die "$flag needs a value"
  value=$2
  shift 2
  if [ "$flag" = --out ]; then
    [ -n "$value" ] || die "--out needs a directory, not ''"
    continue
  fi
  if [ "$flag" = --preflight ]; then
    preflight=$value
    continue
  fi
  if [ "$flag" = --before-window ]; then
    before_window=$(abs_file --before-window "$value")
    [ -x "$before_window" ] || die "--before-window names $before_window, which is not executable"
    continue
  fi
  if $replay; then
    case $flag in
      --events | --sessions | --requests | --duration | --grace | --event-mix | --route-mix | --readers | --human | --live | --editors | --editor-rate | --editor-docs)
        die "$flag is not a replay flag: a --replay step sends the bundle's logged writes"
        ;;
      --rate | --reads | --read-mix | --uploads | --from | --to | --roster) flag=--replay-${flag#--} ;;
      --keys-file)
        flag=--replay-keys-file
        value=$(abs_file --keys-file "$value")
        ;;
      --warmup | --rng-seed | --before-generators) ;;
      --gomaxprocs)
        [[ $value =~ ^[1-9][0-9]*$ ]] || die "--gomaxprocs '$value' is not a positive integer"
        gomaxprocs=$value
        continue
        ;;
      --dispatch-commit)
        dispatch_rev=$value
        continue
        ;;
      --manifest)
        manifest=$(abs_file --manifest "$value")
        continue
        ;;
      *) die "unknown flag '$flag'" ;;
    esac
  else
    case $flag in
      --events) have_events=true ;;
      --sessions) have_sessions=true ;;
      --requests) have_requests=true ;;
      --duration | --warmup | --group-warmup | --grace | --human | --live | --rng-seed | --xact-interval | --schedule | --recovery-ref-p99 | --live-stale | --restart-at | --mention-frac | --mentions) ;;
      --event-mix) event_mix=$value ;;
      --editors | --editor-rate | --editor-docs | --before-generators) ;;
      --live-resume)
        case $value in
          1) args+=(-live-resume) ;;
          0) ;;
          *) die "--live-resume takes 1 or 0, not '$value'" ;;
        esac
        continue
        ;;
      --envoy-rtt)
        [[ $value =~ ^[0-9]+(\.[0-9]+)?(ns|us|ms|s|m)$ ]] || die "--envoy-rtt takes a duration such as 200ms, not '$value'"
        LOADTEST_ENVOY_RTT=$value
        continue
        ;;
      --route-mix) value=$(abs_file --route-mix "$value") ;;
      --readers) value=$(abs_file --readers "$value") ;;
      *) die "unknown flag '$flag'" ;;
    esac
  fi
  args+=("-${flag#--}" "$value")
done
if ! $replay; then
  $have_events || die "--events is required (0 sends no writes)"
  $have_sessions || die "--sessions is required"
  $have_requests || die "--requests is required (0 sends no requests)"
fi
if [ -n "$dispatch_rev" ]; then
  dispatch_commit=$(git -C "$SRC" rev-parse --verify --quiet "$dispatch_rev^{commit}" 2>/dev/null) ||
    die "--dispatch-commit '$dispatch_rev' names no commit in $SRC"
fi
if $replay; then
  [ -n "${LOADTEST_REPLAY_ISSUE:-}" ] ||
    die "LOADTEST_REPLAY_ISSUE is required for a --replay step: set it to the issue the replay's parts are file artifacts of"
fi
[ -z "$gomaxprocs" ] || export LOADTEST_GOMAXPROCS=$gomaxprocs
check_cpu_pinning

lock_root "$ROOT"

if [ -e "$out" ] && [ -n "$(ls -A -- "$out")" ]; then
  die "$out already holds a step; remove it or name another step"
fi
not_run_step_ours=true

started=$SECONDS
if $replay; then
  export LOADTEST_PG_DIRECT=${LOADTEST_PG_DIRECT-1}
  [ -z "$dispatch_rev" ] || export LOADTEST_DISPATCH_COMMIT=$dispatch_commit
  get_args=()
  [ -z "$manifest" ] || get_args=(--manifest "$manifest")
  "$stack" setup
  "$stack" start
  "$stack" replay-get "${get_args[@]}"
  "$stack" replay-prepare
  BUILD=$("$stack" build-info)
elif $LOCK_INHERITED && [ -n "${LOADTEST_SERIES_BUILD:-}" ]; then
  BUILD=$LOADTEST_SERIES_BUILD
else
  unset LOADTEST_SERIES_BUILD
  prepare_stack
fi
read -r commit dirty <<<"$BUILD"

stats_psql() {
  local bindir port
  bindir=$(jq -er .pg_bindir "$ROOT/stack.json") || die "step $name: $ROOT/stack.json names no pg_bindir, whose psql takes the stats snapshots"
  port=$(jq -er .ports.postgres "$ROOT/stack.json") || die "step $name: $ROOT/stack.json names no Postgres port"
  PGOPTIONS='-c statement_timeout=0' "$bindir/psql" -X -q -At -v ON_ERROR_STOP=1 -h 127.0.0.1 -p "$port" -U postgres -d dispatch "$@"
}

stats_snapshot() {
  [ "${LOADTEST_STATS_SNAPSHOT:-}" = 1 ] || return 0
  local table indexes
  table="(select row_to_json(s) from (
      select n_tup_ins, n_tup_upd, n_tup_hot_upd, n_tup_newpage_upd, n_tup_del, n_live_tup, n_dead_tup,
        last_vacuum, last_autovacuum, vacuum_count, autovacuum_count, autoanalyze_count, total_autovacuum_time,
        total_autoanalyze_time, pg_relation_size(relid) as heap_bytes, pg_indexes_size(relid) as indexes_bytes
      from pg_stat_user_tables where relid = to_regclass('public.%s')) s)"
  indexes="(select json_agg(json_build_object('name', indexrelname, 'bytes', pg_relation_size(indexrelid), 'idx_scan', idx_scan,
      'definition', pg_get_indexdef(indexrelid)) order by indexrelname) from pg_stat_user_indexes where relid = to_regclass('public.%s'))"
  # shellcheck disable=SC2059 # the formats are the two subqueries above, each filled with a table's name
  stats_psql -c "select json_build_object(
      'at', clock_timestamp(),
      'wal_lsn', pg_current_wal_lsn()::text,
      'wal', (select row_to_json(w) from pg_stat_wal w),
      'issues', $(printf "$table" issues),
      'indexes', $(printf "$indexes" issues),
      'issue_last_event', $(printf "$table" issue_last_event),
      'issue_last_event_indexes', $(printf "$indexes" issue_last_event))" >"$1" ||
    die "step $name: the stats snapshot to $1 failed"
}

stats_wal_slot=loadtest_stats_window

stats_wal_hold() {
  local available
  available=$(stats_psql -c "select count(*) from pg_available_extensions where name = 'pg_walinspect'") ||
    die "step $name: could not read whether the stack's PostgreSQL has pg_walinspect"
  [ "$available" = 1 ] || return 0
  stats_psql -c 'create extension if not exists pg_walinspect' \
    -c "select pg_drop_replication_slot(slot_name) from pg_replication_slots where slot_name = '$stats_wal_slot'" \
    -c "select pg_create_physical_replication_slot('$stats_wal_slot', true)" >/dev/null ||
    die "step $name: could not create pg_walinspect and the replication slot $stats_wal_slot that keeps the WAL between the stats snapshots"
  not_run_wal_held=true
}

stats_wal_read() {
  $not_run_wal_held || return 0
  local from to
  from=$(jq -er .wal_lsn "$1") && to=$(jq -er .wal_lsn "$2") || die "step $name: the stats snapshots name no wal_lsn ($1, $2)"
  stats_psql -c "select json_build_object('from_lsn', '$from', 'to_lsn', '$to',
      'by_resource_manager', (select coalesce(json_agg(json_build_object('resource_manager', \"resource_manager/record_type\",
        'count', count, 'record_size', record_size, 'fpi_size', fpi_size, 'combined_size', combined_size)
        order by \"resource_manager/record_type\"), '[]'::json) from pg_get_wal_stats('$from', '$to')),
      'by_record_type', coalesce(json_agg(json_build_object('record_type', \"resource_manager/record_type\",
        'count', count, 'record_size', record_size, 'fpi_size', fpi_size, 'combined_size', combined_size)
        order by \"resource_manager/record_type\"), '[]'::json))
    from pg_get_wal_stats('$from', '$to', true)" >"$3" || die "step $name: pg_get_wal_stats between the stats snapshots ($from to $to) failed"
  stats_psql -c "select pg_drop_replication_slot('$stats_wal_slot')" >/dev/null || die "step $name: could not drop the replication slot $stats_wal_slot"
  not_run_wal_held=false
}

wait_for_quiet_box
gate_args=(-box-busy-gate "$(quiet_readings ,)" -box-busy-gate-max "$QUIET_BAR")

mkdir -p -- "$out"
box_busy=$(box_busy_reading)
not_run_dispatch_up=true
if $replay; then
  "$stack" reset --replay "$out/dispatch.log"
  cp -- "$ROOT/replay/last-reset.json" "$out/last-reset.json"
  args=(-source replay -events 0 -requests 0 -replay-inputs "$ROOT/replay/bundle" "${args[@]}")
else
  "$stack" reset "$out/dispatch.log"
fi
if [ -n "$preflight" ]; then
  bash -c "$preflight \"\$1\"" -- "$out" || die "--preflight command exited $?"
fi
if [ -n "$before_window" ]; then
  bw_rc=0
  "$before_window" "$out" || bw_rc=$?
  if ((bw_rc != 0)); then
    "$stack" stop dispatch envoy_proxy
    not_run_dispatch_up=false
    die "step $name refused before its window: --before-window script $before_window exited $bw_rc"
  fi
fi
if $probe; then
  probe_args=()
  [ -z "$event_mix" ] || probe_args=(-event-mix "$event_mix")
  "$stack" loadgen probe "${probe_args[@]}" ||
    die "step $name: the probe failed before the window (loadgen probe, above): a write of the step's mix or a read with one of its identities was not answered 2xx, or a marked write left no commit row, so the step could not drive and time its workload"
fi
if [ "${LOADTEST_STATS_SNAPSHOT:-}" = 1 ]; then
  stats_psql -c 'vacuum (analyze)' || die "step $name: the vacuum (analyze) before the first stats snapshot failed"
  stats_wal_hold
  stats_snapshot "$out/stats-before.json"
fi
rc=0
"$stack" loadgen run -name "$name" -out "$out" -build-commit "$commit" -build-dirty="$dirty" -box-busy-before "$box_busy" "${gate_args[@]}" "${args[@]}" || rc=$?
"$stack" stop dispatch envoy_proxy
not_run_dispatch_up=false
stats_snapshot "$out/stats-after.json"
stats_wal_read "$out/stats-before.json" "$out/stats-after.json" "$out/stats-wal.json"
cp -- "$ROOT/logs/listener.out" "$out/listener.log"
cp -- "$ROOT/logs/nats.out" "$out/nats.log"
[ -z "$LOADTEST_ENVOY_RTT" ] || cp -- "$ROOT/logs/envoy-proxy.out" "$out/envoy-proxy.log"

set_aside_note() {
  local why
  why=$(jq -er '.set_aside.why // empty' "$out/summary.json" 2>/dev/null) || return 0
  note "STEP $name IS SET ASIDE, neither a pass nor a failure: $why. Its rows describe the test bed, not Dispatch (summary.json set_aside, $out/arrivals.json); run it again where the generator keeps, and records, its schedule"
}

if ((rc != 0)); then
  if why=$(gomaxprocs_refusal "$out/meta.json"); then
    die "STEP $name IS REFUSED before its window opened, so nothing was measured: $why. stack.sh starts Dispatch with GOMAXPROCS at the list's CPU count unless a GOMAXPROCS line of LOADTEST_DISPATCH_ENV says otherwise (see $out/meta.json and $out/run.log)"
  fi
  [ -f "$out/summary.json" ] || die "step $name failed: loadgen run exited $rc before it wrote summary.json (its message above says why); see $out/run.log"
  "$stack" loadgen tables "$out" || true
  set_aside_note
  die "step $name failed: loadgen run exited $rc (its message above says why); $out/TABLES.md holds the step's row for diagnosis; see $out/run.log"
fi
"$stack" loadgen tables "$out"
set_aside_note
note "step $name done in $((SECONDS - started)) s: $out"
