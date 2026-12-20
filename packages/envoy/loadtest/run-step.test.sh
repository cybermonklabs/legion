#!/usr/bin/env bash
# packages/envoy/loadtest/run-step.test.sh
#
# Proves, without a real stack, what run-step.sh, run-series.sh, restart-step.sh and stack.sh
# refuse and do on a LOADTEST_ROOT: one step or series at a time per root, each step's refusals
# before its build, the quiet-box gate, --before-window, and stack.sh's refusal of an old Postgres
# root and its stop of that root's own postgres alone. It fakes `go` on PATH and supplies
# PostgreSQL 18 prerequisite metadata in a fake bin directory.
# The fake `go` records each call with the name of the run that made it, and the
# first run's call blocks on a FIFO, so the first run stays inside `stack.sh setup` while the test
# starts a second run on the same root.
#
# On a live stack a second run-step.sh on the root of a running step stops that step's Dispatch
# and listener in its reset, and the first step then finishes with exit 0 and a row of connection
# failures: few of its writes commit, few of its requests get 2xx, and it has no CPU or heap
# profile. So the second run must be refused before it touches the stack:
# before `stack.sh setup`, whose first build is the fake `go` call this test watches for.
#
# Asserts that: (a) a second run-step.sh is refused while a run-step.sh holds the root; (b) a
# run-series.sh is refused while a run-step.sh holds it; (c) a run-step.sh is refused while a
# run-series.sh holds it; (d) once the first run has exited, a new run on the root is not refused;
# (e) a --replay step refuses --events, a --dispatch-commit that names no commit, and a missing
# LOADTEST_REPLAY_ISSUE, before its build; (f) a step and a series refuse two CPU lists that
# overlap, and a step a CPU list taskset refuses, before their build; (g) a step, a --replay step
# and a series refuse a LOADTEST_GOMAXPROCS (--gomaxprocs) other than the server list's CPU count,
# naming both numbers, before their build; (h) a step whose loadgen run refused it before its
# window, for a GOMAXPROCS (meta.json) other than the server list's CPU count, closes on that
# refusal and not on the generic failure; (i) a step refused at a flag check (also one whose --out
# comes after the refused flag), at the lock another run holds (naming that run's pid), by the
# stack.sh setup it runs, at that GOMAXPROCS refusal, and one whose loadgen run ended before its
# window, each leave a not-run record beside the step directory with their exit status, their
# reason and their last lines; (j) a run of a step's name after its not-run record is not refused
# for it, opens its window and leaves no record; (k) common.sh's wait_for_window on a run-step.sh
# prints the start of the window it opens, and, for one that the stack.sh setup refuses while the
# wait polls it, returns non-zero at its first check after the step ended, having asked to sleep
# under a second from its last poll before the end, with the record's exit status and reason; on the
# quiet-box gate, its readings faked through the faked stack's `loadgen box-busy`: (l) a step whose
# box reads at or under LOADTEST_MAX_BUSY_BEFORE starts at once, after one reading, and loadgen run
# gets that reading and the bar beside the step's own box_busy_before, read after it; (m) a step
# whose box reads busy and then quiet waits, says so, and starts, naming both readings, which
# loadgen run gets; (n) a step whose box stays busy past LOADTEST_QUIET_WAIT is refused before its
# reset, and its not-run record carries every reading, the bar and the wait; (o) the bar follows
# LOADTEST_MAX_BUSY_BEFORE and the wait LOADTEST_QUIET_WAIT (0: one reading, then the refusal); (p)
# a step, a series and a restart step whose generator list, with the server list, asks for more
# CPUs than the pod's CPU quota are refused before their build, naming the quota, both lists and
# the list auto gives, the step's not-run record carries that refusal, and restart-step.sh refuses
# it itself, before it starts its step; on the faked stack, (q) a step beside
# LOADTEST_SERVER_CPUS under a CPU quota whose generator list is unset, and one whose list is auto,
# run loadgen run on the list auto gives, while with no quota an unset list stays unset.
# (r) a replay drains after the load and before stopping Dispatch, skips a failed load,
# and keeps its counters and drain record when the drain reached its bound; (s) under
# LOADTEST_COMPARISON_REPORTS=1 a comparison step creates pg_stat_statements after its reset and
# before its statement collector, starts that collector through start_sampler with the stack's
# direct Postgres port, its -keep and its ready and stop files, stops it after the drain and waits
# for its file before Dispatch stops, and then writes the two reports; a collector that exits 3
# before its first reading leaves pg-statements-refused.json and the step goes on, one that exits
# 2 or 1 fails the step and leaves none; a step that is not a comparison, and a calibration step
# (the variable unset), start no collector and write neither report; (t) a
# --before-window script that exits 1 stops the step after reset and before loadgen run (which it
# never calls), stopping dispatch and failing naming the script, while one that exits 0 lets
# loadgen run follow; and on stack.sh itself, (u) `stack.sh start` on a root whose data directory
# holds PostgreSQL 16 data exits non-zero, naming that data and a fresh LOADTEST_ROOT, and leaves
# the root's PG_VERSION and stack.json as they were; with a link to bash as the root's recorded
# postgres, (v) `stack.sh stop postgres` on a root whose pidfile names another root's postgres
# (the recorded executable, with another -D) exits 0 and leaves that process running; (w) `stack.sh
# stop` on a root whose pidfile names its own postgres (the recorded executable, with -D the root's
# pg/data) exits 0, and that process ended on SIGINT; and (x) replay-prepare's block-index wait
# leaves out the four unindexable documents of the pinned replay seed, and of that seed alone.
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
readonly run_step="${here}/run-step.sh"
readonly run_series="${here}/run-series.sh"
readonly restart_step="${here}/restart-step.sh"
temporary_dir="$(mktemp -d)"
readonly temporary_dir
readonly fake_bin_dir="${temporary_dir}/bin"
readonly calls_file="${temporary_dir}/go-calls"
readonly release_fifo="${temporary_dir}/release"

first_pid=""
cleanup() {
  if [[ -n "$first_pid" ]] && kill -0 "$first_pid" 2>/dev/null; then
    # Unblock the fake go, then stop the first run.
    { printf 'release\n' >"$release_fifo"; } 2>/dev/null &
    kill -TERM "$first_pid" 2>/dev/null || true
    wait "$first_pid" 2>/dev/null || true
  fi
  rm -rf "$temporary_dir"
}
trap cleanup EXIT

mkdir -p "$fake_bin_dir"
cat >"${fake_bin_dir}/go" <<'EOF'
#!/usr/bin/env bash
printf '%s go %s\n' "${LOADTEST_TEST_RUN:?}" "$*" >>"${LOADTEST_TEST_CALLS:?}"
if [[ "$LOADTEST_TEST_RUN" == first ]]; then
  read -r _ <"${LOADTEST_TEST_RELEASE:?}"
fi
exit 1
EOF
chmod +x "${fake_bin_dir}/go"

# Setup checks the native installation before its build. Supply only that prerequisite metadata:
# no database starts, and the fake go above still fails or waits at the first build.
readonly fake_pg_bin_dir="${temporary_dir}/pg/bin"
mkdir -p "$fake_pg_bin_dir" "${temporary_dir}/pg/share/extension" "${temporary_dir}/pg/lib"
cat >"${fake_pg_bin_dir}/pg_config" <<'EOF'
#!/usr/bin/env bash
case ${1:-} in
  --version) printf 'PostgreSQL 18.1\n' ;;
  --sharedir) printf '%s/../share\n' "${0%/*}" ;;
  --pkglibdir) printf '%s/../lib\n' "${0%/*}" ;;
  *) exit 1 ;;
esac
EOF
chmod +x "${fake_pg_bin_dir}/pg_config"
for tool in postgres initdb psql pg_dump pg_restore; do
  ln -s pg_config "${fake_pg_bin_dir}/$tool"
done
for extension in vector btree_gin pg_stat_statements pg_textsearch; do
  : >"${temporary_dir}/pg/share/extension/${extension}.control"
  : >"${temporary_dir}/pg/lib/${extension}.so"
done
printf "default_version = '1.5.1'\n" >"${temporary_dir}/pg/share/extension/pg_textsearch.control"
: >"${temporary_dir}/pg/share/extension/pg_textsearch--1.5.1.sql"
export LOADTEST_PG_BINDIR="$fake_pg_bin_dir"

# A checkout that holds what run-step.sh and stack.sh look for before the build.
readonly src="${temporary_dir}/src"
mkdir -p "${src}/packages/envoy/cmd/dispatch" "${src}/packages/envoy/internal/dispatch/store/migrations"
: >"${src}/packages/envoy/internal/dispatch/store/migrations/0001_init.up.sql"
git init -q "$src"

export PATH="${fake_bin_dir}:${PATH}"
export LOADTEST_SRC="$src"
export LOADTEST_TEST_CALLS="$calls_file"
export LOADTEST_TEST_RELEASE="$release_fifo"
# A cgroup root with no file: a pod with no CPU quota, whatever the box this test runs on
# (common.sh, CGROUP_ROOT), so every step's generator list is the one it gives. quota2 is a pod of
# CPUs 0 and 1 under a CPU quota of 2.
readonly no_cgroup="${temporary_dir}/no-cgroup" quota2="${temporary_dir}/cgroup-quota2"
mkdir -p "$no_cgroup" "$quota2"
printf '200000 100000\n' >"${quota2}/cpu.max"
printf '0-1\n' >"${quota2}/cpuset.cpus.effective"
export LOADTEST_CGROUP_ROOT="$no_cgroup"

# The comparison's reports are each row's own choice, whatever the shell running this test holds.
unset LOADTEST_COMPARISON_REPORTS LOADTEST_TEST_PG_STATEMENTS
step_args=(--events 0 --sessions 1 --requests 0)

# start_first ROOT CMD...: start CMD as the first run on ROOT and wait until it is inside the fake
# go, holding whatever it holds of the root.
start_first() {
  local root=$1
  shift
  : >"$calls_file"
  rm -f "$release_fifo"
  mkfifo "$release_fifo"
  LOADTEST_ROOT="$root" LOADTEST_TEST_RUN=first "$@" >"${temporary_dir}/first-output" 2>&1 &
  first_pid=$!
  local i
  for ((i = 0; i < 300; i++)); do
    grep -q '^first go ' "$calls_file" 2>/dev/null && return 0
    if ! kill -0 "$first_pid" 2>/dev/null; then
      cat "${temporary_dir}/first-output" >&2
      printf 'FAIL: the first run exited before it reached its build\n' >&2
      exit 1
    fi
    sleep 0.1
  done
  cat "${temporary_dir}/first-output" >&2
  printf 'FAIL: the first run did not reach its build within 30 s\n' >&2
  exit 1
}

stop_first() {
  printf 'release\n' >"$release_fifo"
  wait "$first_pid" 2>/dev/null || true
  first_pid=""
}

# expect_refused ROOT WHAT CMD...: CMD, run on ROOT while the first run holds it, exits non-zero
# and never reaches its build.
expect_refused() {
  local root=$1 what=$2
  shift 2
  local rc=0
  LOADTEST_ROOT="$root" LOADTEST_TEST_RUN=second "$@" >"${temporary_dir}/second-output" 2>&1 || rc=$?
  if grep -q '^second go ' "$calls_file"; then
    cat "${temporary_dir}/second-output" >&2
    printf 'FAIL: %s was not refused: it went on to stack.sh setup (its go build ran), so on a live stack it would reset the running step'"'"'s Dispatch and listener\n' "$what" >&2
    exit 1
  fi
  if ((rc == 0)); then
    cat "${temporary_dir}/second-output" >&2
    printf 'FAIL: %s exited 0 while another run held the root\n' "$what" >&2
    exit 1
  fi
}

# expect_record WHAT FILE STATUS REASON [LINE]: FILE is the not-run record of the step WHAT names,
# with exit status STATUS, a reason that holds REASON and, when LINE is given, a last line that holds
# LINE.
expect_record() {
  local what=$1 file=$2 status=$3 reason=$4 line=${5:-}
  if [[ ! -f $file ]]; then
    printf 'FAIL: %s left no not-run record at %s\n' "$what" "$file" >&2
    exit 1
  fi
  if ! jq -e --argjson s "$status" --arg r "$reason" --arg l "$line" \
    '.exit_status == $s and (.reason | contains($r)) and ($l == "" or ([.last_lines[] | select(contains($l))] | length > 0))' \
    "$file" >/dev/null; then
    cat "$file" >&2
    printf 'FAIL: %s: its not-run record does not hold exit status %s, a reason with "%s" and a last line with "%s"\n' \
      "$what" "$status" "$reason" "$line" >&2
    exit 1
  fi
  printf 'PASS: %s leaves a not-run record with its exit status and reason\n' "$what"
}

root="${temporary_dir}/root-a"
start_first "$root" bash "$run_step" first-step "${step_args[@]}"
expect_refused "$root" "a second run-step.sh on the root of a running run-step.sh" \
  bash "$run_step" second-step "${step_args[@]}"
printf 'PASS: a second run-step.sh is refused while a run-step.sh holds LOADTEST_ROOT\n'
expect_record "a run-step.sh refused at the lock a run-step.sh holds" "${root}/runs/second-step.not-run.json" 1 \
  "is in use by another run (pid ${first_pid},"
expect_refused "$root" "a run-series.sh on the root of a running run-step.sh" bash "$run_series"
printf 'PASS: a run-series.sh is refused while a run-step.sh holds LOADTEST_ROOT\n'
stop_first

root="${temporary_dir}/root-b"
start_first "$root" bash "$run_series"
expect_refused "$root" "a run-step.sh on the root of a running run-series.sh" \
  bash "$run_step" second-step "${step_args[@]}"
printf 'PASS: a run-step.sh is refused while a run-series.sh holds LOADTEST_ROOT\n'
expect_record "a run-step.sh refused at the lock a run-series.sh holds" "${root}/runs/second-step.not-run.json" 1 \
  "is in use by another run (pid ${first_pid},"
stop_first

# Once the first run has exited, the root is free again.
: >"$calls_file"
LOADTEST_ROOT="$root" LOADTEST_TEST_RUN=third bash "$run_step" third-step "${step_args[@]}" \
  >"${temporary_dir}/third-output" 2>&1 || true
if ! grep -q '^third go ' "$calls_file"; then
  cat "${temporary_dir}/third-output" >&2
  printf 'FAIL: a run-step.sh after the first run exited did not reach its build: the root stayed held\n' >&2
  exit 1
fi
printf 'PASS: a run on LOADTEST_ROOT after the first run exited is not refused\n'
expect_record "a run-step.sh whose stack.sh setup failed in its build" "${root}/runs/third-step.not-run.json" 1 \
  "run-step.sh exited 1 before the window opened, with no refusal of its own" "building envoy-dispatch"

# expect_refused_before_build WHAT PATTERN CMD...: CMD, on a free root, exits non-zero with PATTERN
# in its output and never reaches its build.
expect_refused_before_build() {
  local what=$1 pattern=$2
  shift 2
  : >"$calls_file"
  local rc=0
  LOADTEST_ROOT="${temporary_dir}/root-c" LOADTEST_TEST_RUN=fourth "$@" >"${temporary_dir}/fourth-output" 2>&1 || rc=$?
  if ((rc == 0)) || grep -q '^fourth go ' "$calls_file" || ! grep -qF -- "$pattern" "${temporary_dir}/fourth-output"; then
    cat "${temporary_dir}/fourth-output" >&2
    printf 'FAIL: %s was not refused before its build with "%s" (exit %d)\n' "$what" "$pattern" "$rc" >&2
    exit 1
  fi
  printf 'PASS: %s is refused before its build\n' "$what"
}
expect_refused_before_build "a --replay step with --events" "--events is not a replay flag" \
  bash "$run_step" replay-step --replay --events 1
expect_refused_before_build "a non-replay step with --window-end-burst" "--window-end-burst requires --replay" \
  bash "$run_step" burst-step "${step_args[@]}" --window-end-burst 480
for value in -1 3.5; do
  expect_refused_before_build "a replay step with --window-end-burst $value" "--window-end-burst '$value' is not a non-negative whole number" \
    bash "$run_step" burst-step --replay --window-end-burst "$value"
done
expect_refused_before_build "a --replay step with --dispatch-commit deadbeef" "--dispatch-commit 'deadbeef' names no commit" \
  bash "$run_step" replay-step --replay --dispatch-commit deadbeef
expect_refused_before_build "a --replay step without LOADTEST_REPLAY_ISSUE" "LOADTEST_REPLAY_ISSUE is required" \
  env -u LOADTEST_REPLAY_ISSUE bash "$run_step" replay-step --replay
expect_refused_before_build "a step with overlapping CPU lists" "LOADTEST_SERVER_CPUS='0' and LOADTEST_GENERATOR_CPUS='0' overlap on CPU 0" \
  env LOADTEST_SERVER_CPUS=0 LOADTEST_GENERATOR_CPUS=0 bash "$run_step" cpu-step "${step_args[@]}"
expect_refused_before_build "a step with a CPU list taskset refuses" "LOADTEST_GENERATOR_CPUS='4095' is a CPU list taskset refuses" \
  env LOADTEST_GENERATOR_CPUS=4095 bash "$run_step" cpu-step "${step_args[@]}"
expect_refused_before_build "a series with overlapping CPU lists" "overlap on CPU 0" \
  env LOADTEST_SERVER_CPUS=0 LOADTEST_GENERATOR_CPUS=0 bash "$run_series"
expect_refused_before_build "a step whose LOADTEST_GOMAXPROCS is not the server list's CPU count" \
  "LOADTEST_GOMAXPROCS=2 (run-step.sh --gomaxprocs) differs from LOADTEST_SERVER_CPUS='0', 1 CPU" \
  env LOADTEST_SERVER_CPUS=0 LOADTEST_GOMAXPROCS=2 bash "$run_step" cpu-step "${step_args[@]}"
expect_refused_before_build "a --replay step whose --gomaxprocs is not the server list's CPU count" \
  "LOADTEST_GOMAXPROCS=2 (run-step.sh --gomaxprocs) differs from LOADTEST_SERVER_CPUS='0', 1 CPU" \
  env LOADTEST_SERVER_CPUS=0 LOADTEST_REPLAY_ISSUE=INFRA-1 bash "$run_step" replay-step --replay --gomaxprocs 2
expect_refused_before_build "a series whose LOADTEST_GOMAXPROCS is not the server list's CPU count" \
  "LOADTEST_GOMAXPROCS=2 (run-step.sh --gomaxprocs) differs from LOADTEST_SERVER_CPUS='0', 1 CPU" \
  env LOADTEST_SERVER_CPUS=0 LOADTEST_GOMAXPROCS=2 bash "$run_series"
expect_refused_before_build "a step whose generator list is too wide for the pod's CPU quota" \
  "LOADTEST_GENERATOR_CPUS='1-3', 3 CPUs, and LOADTEST_SERVER_CPUS='0', 1 CPU, ask for 4 CPUs, more than the pod's CPU quota of 2 CPUs ('200000 100000' under ${quota2})" \
  env LOADTEST_CGROUP_ROOT="$quota2" LOADTEST_SERVER_CPUS=0 LOADTEST_GENERATOR_CPUS=1-3 bash "$run_step" cpu-step "${step_args[@]}"
expect_record "a step whose generator list is too wide for the pod's CPU quota" "${temporary_dir}/root-c/runs/cpu-step.not-run.json" 1 \
  "the pinned server side with them, since taskset reserves no CPU inside it. Set LOADTEST_GENERATOR_CPUS=auto, which is '1' here"
expect_refused_before_build "a series whose generator list is too wide for the pod's CPU quota" \
  "ask for 4 CPUs, more than the pod's CPU quota of 2 CPUs" \
  env LOADTEST_CGROUP_ROOT="$quota2" LOADTEST_SERVER_CPUS=0 LOADTEST_GENERATOR_CPUS=1-3 bash "$run_series"
# restart-step.sh settles the lists before its lock, so the refusal is its own, not its step's.
expect_refused_before_build "a restart step whose generator list is too wide for the pod's CPU quota" \
  "restart-step.sh: LOADTEST_GENERATOR_CPUS='1-3', 3 CPUs, and LOADTEST_SERVER_CPUS='0', 1 CPU, ask for 4 CPUs" \
  env LOADTEST_CGROUP_ROOT="$quota2" LOADTEST_SERVER_CPUS=0 LOADTEST_GENERATOR_CPUS=1-3 bash "$restart_step" restart-quota

# A step refused at a flag check leaves its not-run record beside its step directory, also when the
# --out that names that directory comes after the refused flag.
rc=0
LOADTEST_ROOT="${temporary_dir}/root-c" LOADTEST_TEST_RUN=fifth bash "$run_step" flag-step --events 1 --sessions 1 \
  >"${temporary_dir}/fifth-output" 2>&1 || rc=$?
((rc == 1)) || { cat "${temporary_dir}/fifth-output" >&2; printf 'FAIL: a step without --requests exited %d, not 1\n' "$rc" >&2; exit 1; }
expect_record "a step refused at a flag check (no --requests)" "${temporary_dir}/root-c/runs/flag-step.not-run.json" 1 \
  "run-step.sh: --requests is required (0 sends no requests)" "run-step.sh: --requests is required"
rc=0
LOADTEST_ROOT="${temporary_dir}/root-c" LOADTEST_TEST_RUN=fifth bash "$run_step" flag-step --bogus 1 \
  --out "${temporary_dir}/elsewhere/flag-out" >"${temporary_dir}/fifth-output" 2>&1 || rc=$?
((rc == 1)) || { cat "${temporary_dir}/fifth-output" >&2; printf 'FAIL: a step with --bogus exited %d, not 1\n' "$rc" >&2; exit 1; }
expect_record "a step refused at a flag check before its --out" "${temporary_dir}/elsewhere/flag-out.not-run.json" 1 \
  "run-step.sh: unknown flag '--bogus'"

# A step that loadgen run refused before its window, its meta.json recording a GOMAXPROCS other
# than the server list's CPU count, closes on that refusal, naming both numbers, and not on the
# generic failure. The stack is faked: run-step.sh and common.sh are copied beside a stack.sh
# whose every command succeeds but `loadgen run`, which writes that meta.json and exits 1. The fake
# does what the steps after this one need under three variables: LOADTEST_TEST_SETUP=refuse refuses
# the setup, as stack.sh refuses a port that another process holds, once wait-polls in the root
# holds 15 polls of the test's wait_window or wait-returned is there, or after 1,200 looks 0.05 s
# apart; LOADTEST_TEST_LOADGEN=early ends `loadgen run` before it writes meta.json, as
# a failed dashboard probe does, while LOADTEST_TEST_LOADGEN=window opens a window 1.2 s in and
# holds it until the test creates end-window in the root (10 s at most); LOADTEST_TEST_BUSY names a
# file of readings, the Nth `loadgen box-busy` printing its Nth line, and 0 past its end or without
# it, as an idle box reads. Each `loadgen box-busy` is counted in box-busy-calls in the root, and
# each `loadgen run` writes its arguments, one a line, to loadgen-run-args there, and the
# LOADTEST_GENERATOR_CPUS it got ("unset" for none) to loadgen-run-generator-cpus.
readonly relay_dir="${temporary_dir}/relay"
readonly relay_root="${temporary_dir}/root-d"
mkdir -p "$relay_dir" "${relay_root}/replay" "${relay_root}/logs"
cp "$run_step" "${here}/common.sh" "$relay_dir/"
cat >"${relay_dir}/stack.sh" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
# shellcheck source=/dev/null
source "$(dirname -- "$0")/common.sh"
printf '%s\n' "$*" >>"${LOADTEST_ROOT}/stack-calls"
case "$1" in
  setup)
    if [ "${LOADTEST_TEST_SETUP:-}" = refuse ]; then
      for ((i = 0; i < 1200; i++)); do
        [ ! -e "${LOADTEST_ROOT}/wait-returned" ] || break
        if [ -f "${LOADTEST_ROOT}/wait-polls" ]; then
          mapfile -t polls <"${LOADTEST_ROOT}/wait-polls"
          ((${#polls[@]} < 15)) || break
        fi
        sleep 0.05
      done
      die "port 10004 (listener, for envoy-listener) is already in use by pid 1 (sleep)"
    fi
    ;;
  build-info) echo "abc123 false" ;;
  reset)
    printf '%s\n' reset >>"$LOADTEST_ROOT/comparison-calls"
    ;;
  pg-statements-extension)
    printf '%s\n' pg-statements-extension >>"$LOADTEST_ROOT/comparison-calls"
    ;;
  drain)
    printf '%s\n' "drain $3" >>"$LOADTEST_ROOT/comparison-calls"
    if [ "${LOADTEST_TEST_DRAIN:-}" = bound ]; then
      printf '{"reason":"bound","seconds":%s}\n' "$3" >"$2/drain.json"
      exit 1
    fi
    printf '{"reason":"drained"}\n' >"$2/drain.json"
    ;;
  stop)
    printf '%s\n' stop >>"$LOADTEST_ROOT/comparison-calls"
    ;;
  loadgen)
    case "$2" in
      box-busy)
        printf 'x\n' >>"${LOADTEST_ROOT}/box-busy-calls"
        reading=$(sed -n "$(wc -l <"${LOADTEST_ROOT}/box-busy-calls")p" "${LOADTEST_TEST_BUSY:-/dev/null}")
        echo "${reading:-0}"
        ;;
      pg-counters)
        printf '%s\n' "pg-counters $4" >>"$LOADTEST_ROOT/comparison-calls"
        printf '{}\n' >"$6/pg-counters-$4.json"
        ;;
      embed-pending | load-signal)
        printf '%s start\n' "$2" >>"$LOADTEST_ROOT/comparison-calls"
        : >"$6"
        until [ -f "$8" ]; do sleep 0.05; done
        printf '%s stop\n' "$2" >>"$LOADTEST_ROOT/comparison-calls"
        printf '[{"at":"2026-12-03T00:00:01.100Z","count":0}]\n' >"$4/$2.json"
        if [ "$2" = embed-pending ] && [ -f "$4/drain.json" ]; then
          jq --slurpfile meta "$4/meta.json" '. + ($meta[0] | {window_end_burst, stub_latency, pending_at_window_end, pending_read_at})
            | .embedding_drain_seconds_from_window_end = 1.1' "$4/drain.json" >"$4/drain.tmp"
          mv -- "$4/drain.tmp" "$4/drain.json"
        fi
        ;;
      pg-statements)
        # The collector: its arguments one a line in pg-statements-args, then, under
        # LOADTEST_TEST_PG_STATEMENTS=refuse, usage or fail, the exit at its start of a database
        # with no pg_stat_statements (3), a usage error (2) or a failed connection (1). Else it
        # takes its first reading, and once the stop file appears it writes its file a moment
        # later, so a step that did not wait for it stops Dispatch first.
        shift 2
        printf '%s\n' "$@" >"$LOADTEST_ROOT/pg-statements-args"
        printf '%s\n' "pg-statements start" >>"$LOADTEST_ROOT/comparison-calls"
        case ${LOADTEST_TEST_PG_STATEMENTS:-} in
          refuse)
            printf '%s\n' "loadgen pg-statements: the database dispatch has no pg_stat_statements extension" "a later line" >&2
            exit 3
            ;;
          usage)
            echo "loadgen pg-statements: -pg or -pg-file is required: the step's database" >&2
            exit 2
            ;;
          fail)
            echo "loadgen pg-statements: failed to connect to the step's database" >&2
            exit 1
            ;;
        esac
        : >"$4"
        until [ -f "$6" ]; do sleep 0.05; done
        sleep 0.3
        printf '{"reset":{"ok":true},"kept":{"window":[]}}\n' >"$2/pg-statements.json"
        printf '%s\n' "pg-statements stop" >>"$LOADTEST_ROOT/comparison-calls"
        ;;
      window-statement | upkeep-applied)
        printf '%s\n' "$2" >>"$LOADTEST_ROOT/comparison-calls"
        printf '{}\n' >"$4/$2.json"
        ;;
      enqueue-lag)
        printf '%s\n' enqueue-lag >>"$LOADTEST_ROOT/comparison-calls"
        printf '{}\n' >"$4/enqueue-lag.json"
        ;;
      run)
        printf '%s\n' run >>"$LOADTEST_ROOT/comparison-calls"
        shift 2
        printf '%s\n' "$@" >"${LOADTEST_ROOT}/loadgen-run-args"
        printf '%s\n' "${LOADTEST_GENERATOR_CPUS-unset}" >"${LOADTEST_ROOT}/loadgen-run-generator-cpus"
        while [ "$1" != -out ]; do shift; done
        case ${LOADTEST_TEST_LOADGEN:-gomaxprocs} in
          gomaxprocs)
            printf '%s\n' '{"gomaxprocs":"32","server_cpus":"0-1","server_cpu_count":2}' >"$2/meta.json"
            echo "loadgen run: refused before the window" >&2
            exit 1
            ;;
          early)
            echo "loadgen run: the dashboard probe failed: no stream answered" >&2
            exit 1
            ;;
          comparison)
            out=$2 end_burst=0 stub_latency=
            while (($# >= 2)); do
              case $1 in
                -replay-window-end-burst) end_burst=$2; shift ;;
                -stub-latency) stub_latency=$2; shift ;;
              esac
              shift
            done
            jq -n --argjson burst "$end_burst" --arg latency "$stub_latency" '{
              window_start: "2026-12-02T23:59:59Z", window_end: "2026-12-03T00:00:00Z",
              stub_latency: $latency, pending_at_window_end: 2,
              pending_read_at: "2026-12-03T00:00:00.100Z"
            } | if $burst > 0 then .window_end_burst = {issues: $burst, ok: $burst, failed: 0, late: 0} else . end' >"$out/meta.json"
            printf '{}\n' >"$out/summary.json"
            ;;
          window)
            printf '%s\n' '{"window_start":"0001-01-01T00:00:00Z"}' >"$2/meta.json"
            sleep 1.2
            printf '{"window_start":"%s"}\n' "$(date -u +%Y-%m-%dT%H:%M:%SZ)" >"$2/meta.json"
            for ((i = 0; i < 200; i++)); do
              [ ! -e "${LOADTEST_ROOT}/end-window" ] || break
              sleep 0.05
            done
            echo '{}' >"$2/summary.json"
            ;;
        esac
        ;;
    esac
    ;;
esac
EOF
chmod +x "${relay_dir}/stack.sh"
printf '{"prepared":{"comparison":true}}\n' >"${relay_root}/replay/last-reset.json"
# The stack's ports, of which a comparison step's statement collector reads Postgres's.
printf '{"ports":{"postgres":15432}}\n' >"${relay_root}/stack.json"
: >"${relay_root}/logs/listener.out"
: >"${relay_root}/logs/nats.out"
rc=0
env -u LOADTEST_SERVER_CPUS -u LOADTEST_GENERATOR_CPUS -u LOADTEST_GOMAXPROCS -u LOADTEST_MAX_BUSY_BEFORE -u LOADTEST_QUIET_WAIT \
  LOADTEST_ROOT="$relay_root" LOADTEST_REPLAY_ISSUE=INFRA-1 bash "${relay_dir}/run-step.sh" relay-step --replay \
  >"${temporary_dir}/relay-output" 2>&1 || rc=$?
last=$(tail -n 1 "${temporary_dir}/relay-output")
if ((rc == 0)) || grep -q 'failed: loadgen run exited' "${temporary_dir}/relay-output" ||
  [[ $last != "run-step.sh: STEP relay-step IS REFUSED before its window opened, so nothing was measured: Dispatch ran with GOMAXPROCS 32 (meta.json gomaxprocs) pinned to LOADTEST_SERVER_CPUS='0-1', 2 CPUs: "* ]]; then
  cat "${temporary_dir}/relay-output" >&2
  printf 'FAIL: a step loadgen run refused for its GOMAXPROCS did not close on that refusal (exit %d)\n' "$rc" >&2
  exit 1
fi
printf 'PASS: a step refused for a GOMAXPROCS other than the server list'"'"'s CPU count closes on that refusal\n'

# The environment of a step on the faked stack.
relay_env=(env -u LOADTEST_SERVER_CPUS -u LOADTEST_GENERATOR_CPUS -u LOADTEST_GOMAXPROCS -u LOADTEST_MAX_BUSY_BEFORE
  -u LOADTEST_QUIET_WAIT LOADTEST_ROOT="$relay_root" LOADTEST_REPLAY_ISSUE=INFRA-1)

# A step whose loadgen run ends before its window, writing no meta.json: its record holds the
# refusal run-step.sh dies with and loadgen run's own line. Then the record of the step above,
# whose loadgen run did write meta.json, with no window in it.
rc=0
"${relay_env[@]}" LOADTEST_TEST_LOADGEN=early bash "${relay_dir}/run-step.sh" early-step --replay \
  >"${temporary_dir}/early-output" 2>&1 || rc=$?
((rc == 1)) || { cat "${temporary_dir}/early-output" >&2; printf 'FAIL: a step whose loadgen run ended before its window exited %d, not 1\n' "$rc" >&2; exit 1; }
expect_record "a step whose loadgen run ended before its window" "${relay_root}/runs/early-step.not-run.json" 1 \
  "run-step.sh: step early-step failed: loadgen run exited 1 before it wrote summary.json" \
  "loadgen run: the dashboard probe failed: no stream answered"
expect_record "a step loadgen run refused before its window for its GOMAXPROCS" "${relay_root}/runs/relay-step.not-run.json" 1 \
  "run-step.sh: STEP relay-step IS REFUSED before its window opened, so nothing was measured: Dispatch ran with GOMAXPROCS 32" \
  "loadgen run: refused before the window"

# wait-bin/sleep, which wait_window puts first on wait_for_window's PATH: it appends the poll its
# arguments ask for to WAIT_POLLS, then sleeps with WAIT_SLEEP, the real sleep (wait_window says
# how).
real_sleep=$(type -P sleep)
readonly wait_bin="${temporary_dir}/wait-bin" real_sleep
mkdir -p "$wait_bin"
cat >"${wait_bin}/sleep" <<'EOF'
#!/usr/bin/env bash
if [[ $# != 1 || ! $1 =~ ^[0-9]*[.]?[0-9]+$ ]]; then
  printf 'bad %s\n' "$*" >>"$WAIT_POLLS"
  kill -KILL "$PPID"
  exit 1
fi
state=ended
{ read -r stat <"/proc/$WAIT_STEP_PID/stat"; } 2>/dev/null && [[ ${stat##*) } != Z* ]] && state=ran
printf '%s %s\n' "$1" "$state" >>"$WAIT_POLLS"
if [[ $state == ended ]] && (($(grep -c ' ended$' "$WAIT_POLLS") >= 10)); then
  printf 'stopped\n' >>"$WAIT_POLLS"
  kill -KILL "$PPID"
  exit 1
fi
exec "$WAIT_SLEEP" "$1"
EOF
chmod +x "${wait_bin}/sleep"

# wait_window STEP PID: common.sh's wait_for_window STEP PID on the faked stack's root. Sets rc,
# window (what it printed) and said (what it said on stderr). Each sleep the wait starts between its
# checks of PID, by its name, through `command` or through env, is wait-bin's and one of its polls,
# which wait-polls in the root gets as "<seconds asked> ran", or "<seconds asked> ended" when PID
# had ended (gone, or a zombie) as the poll began. A sleep of anything but one plain number of
# seconds, which a row would misread, is logged as "bad <its arguments>", and a wait still polling
# 10 polls after PID ended is logged as "stopped"; either ends the wait with SIGKILL.
wait_window() {
  rc=0
  : >"${relay_root}/wait-polls"
  window=$(LOADTEST_ROOT="$relay_root" PATH="${wait_bin}:${PATH}" WAIT_POLLS="${relay_root}/wait-polls" \
    WAIT_STEP_PID="$2" WAIT_SLEEP="$real_sleep" bash -c 'source "$1"; resolve_paths; wait_for_window "$2" "$3"' wait \
    "${relay_dir}/common.sh" "$1" "$2" 2>"${temporary_dir}/wait-said") || rc=$?
  said=$(<"${temporary_dir}/wait-said")
}

# A step that its stack.sh setup refuses while wait_for_window waits on it. The setup refuses once
# the wait has logged 15 polls, so the step ends after as many polls however slowly the box runs
# either, and a wait that slows its polls as it goes has slowed by then. A wait whose polls
# wait_window cannot see gets the refusal after the setup's 1,200 looks, each of which starts a
# sleep, so a busy box stretches them as it stretches the wait's own start, and fails here on its
# zero polls rather than hanging. The wait returns non-zero at its first check after the step ended,
# giving the record's exit status and the message stack.sh died with, which the record holds as its
# reason. How soon is judged by what the wait asks for, not by the clock, which also counts the
# box's time to run the step's exit and the wait's read of the record: at most one of its polls
# begins after the end (one does when the step ends between a check and the sleep after it), and
# from the start of its last poll while the step ran through its return it asks to sleep under a
# second in all. A delay that is no sleep on the wait's PATH (a sleep by its path, `read -t`, a slow
# command) is not a poll this row sees.
rm -f "${relay_root}/wait-polls" "${relay_root}/wait-returned"
"${relay_env[@]}" LOADTEST_TEST_SETUP=refuse bash "${relay_dir}/run-step.sh" refused-step --replay \
  >"${temporary_dir}/refused-output" 2>&1 &
refused_pid=$!
wait_window refused-step "$refused_pid"
# A wait that returned before its 15th poll left the setup waiting for them: release it.
: >"${relay_root}/wait-returned"
wait "$refused_pid" || true
expect_record "a step its stack.sh setup refused" "${relay_root}/runs/refused-step.not-run.json" 1 \
  "stack.sh: port 10004 (listener, for envoy-listener) is already in use"
# polls: the wait's polls while the step ran; ended: its polls after the last of them; asked: the
# seconds it asked to sleep from the start of the last poll while the step ran through its return;
# stopped and bad: 1 when wait-bin/sleep ended the wait.
read -r polls ended asked stopped bad < <(awk '$1 == "stopped" { s = 1; next } $1 == "bad" { b = 1; next }
  $2 == "ran" { n++; last = $1; after = 0; ended = 0; next } { after += $1; ended++ }
  END { printf "%d %d %.2f %d %d\n", n, ended, last + after, s, b }' "${relay_root}/wait-polls")
if ((rc != 1 || polls == 0 || ended > 1)) || [[ -n $window ]] ||
  [[ $said != *"run-step.sh exited 1 at "*"stack.sh: port 10004 (listener, for envoy-listener) is already in use"* ]] ||
  ! awk -v s="$asked" 'BEGIN { exit !(s < 1) }'; then
  cat "${temporary_dir}/refused-output" >&2
  printf 'wait_for_window said: %s\n' "$said" >&2
  printf 'its polls (seconds asked, and whether the step had ended as each began):\n' >&2
  cat "${relay_root}/wait-polls" >&2
  printf 'FAIL: wait_for_window on a step its setup refused returned %d after %d polls while the step ran and %d after the end, asking to sleep %s s from the last poll while it ran on, not 1 at its first check after the end and under a second, with the record'"'"'s exit status and reason' \
    "$rc" "$polls" "$ended" "$asked" >&2
  ((bad == 1 || polls > 0)) || printf ' (with no poll while the step ran, this row cannot see how soon it noticed the end)' >&2
  ((stopped == 0)) || printf ' (stopped at its 10th poll after the end)' >&2
  ((bad == 0)) || printf ' (it asked a sleep this row cannot read as seconds)' >&2
  printf '\n' >&2
  exit 1
fi
printf 'PASS: wait_for_window returns at its first check after a refused step ends (%d of its polls began after the end), asking to sleep %s s from its last poll while the step ran, with its record'"'"'s exit status and reason\n' "$ended" "$asked"

# A step refused at a flag check, then run again with its flags right: its record does not make
# the run refuse its step directory, wait_for_window prints the start of the window the run opens,
# and once the step has ended no record of it is left.
rc=0
"${relay_env[@]}" bash "${relay_dir}/run-step.sh" win-step --replay --bogus 1 >"${temporary_dir}/win-output" 2>&1 || rc=$?
((rc == 1)) || { cat "${temporary_dir}/win-output" >&2; printf 'FAIL: a step with --bogus exited %d, not 1\n' "$rc" >&2; exit 1; }
expect_record "a --replay step refused at a flag check" "${relay_root}/runs/win-step.not-run.json" 1 \
  "run-step.sh: unknown flag '--bogus'"
"${relay_env[@]}" LOADTEST_TEST_LOADGEN=window bash "${relay_dir}/run-step.sh" win-step --replay \
  >"${temporary_dir}/win-output" 2>&1 &
win_pid=$!
wait_window win-step "$win_pid"
: >"${relay_root}/end-window"
win_rc=0
wait "$win_pid" || win_rc=$?
if ((rc != 0)) || [[ -z $window || $window == 0001* ||
  $window != "$(jq -r .window_start "${relay_root}/runs/win-step/meta.json" 2>/dev/null)" ]]; then
  cat "${temporary_dir}/win-output" >&2
  printf 'wait_for_window said: %s\n' "$said" >&2
  printf 'FAIL: wait_for_window did not print the start of the window that a run of win-step opened after its not-run record (exit %d, printed "%s")\n' \
    "$rc" "$window" >&2
  exit 1
fi
printf 'PASS: wait_for_window prints the start of the window a step opens\n'
if ((win_rc != 0)) || [[ -e "${relay_root}/runs/win-step.not-run.json" || ! -f "${relay_root}/runs/win-step/summary.json" ]]; then
  cat "${temporary_dir}/win-output" >&2
  printf 'FAIL: a run of win-step after its not-run record exited %d; its record is %s, and its summary.json %s\n' "$win_rc" \
    "$([[ -e "${relay_root}/runs/win-step.not-run.json" ]] && echo "still there" || echo "gone")" \
    "$([[ -f "${relay_root}/runs/win-step/summary.json" ]] && echo "written" || echo "missing")" >&2
  exit 1
fi
printf 'PASS: a run of a step'"'"'s name after its not-run record is not refused for it, and leaves no record once it opened its window\n'

# The quiet-box gate on the faked stack. gate_step STEP READINGS [NAME=VALUE...]: a --replay step
# whose `loadgen box-busy` readings are READINGS, space separated (the gate's, then the step's own
# box_busy_before; 0 past them), its loadgen run opening a window at once, under the NAME=VALUE
# variables. Sets rc, out (what the step wrote), calls (how many box-busy readings it took), before
# (the -box-busy-before loadgen run got) and gate (its -box-busy-gate and -box-busy-gate-max), the
# last two "none" when loadgen run did not run.
gate_step() {
  local step=$1 busy
  local -a readings
  read -ra readings <<<"$2"
  shift 2
  printf '%s\n' "${readings[@]}" >"${temporary_dir}/busy-readings"
  rm -f "${relay_root}/box-busy-calls" "${relay_root}/loadgen-run-args"
  : >"${relay_root}/end-window"
  rc=0
  "${relay_env[@]}" LOADTEST_TEST_BUSY="${temporary_dir}/busy-readings" LOADTEST_TEST_LOADGEN=window "$@" \
    bash "${relay_dir}/run-step.sh" "$step" --replay >"${temporary_dir}/gate-output" 2>&1 || rc=$?
  out=$(<"${temporary_dir}/gate-output")
  busy="${relay_root}/box-busy-calls"
  calls=0
  [[ ! -f $busy ]] || calls=$(wc -l <"$busy")
  before=none gate=none
  if [[ -f "${relay_root}/loadgen-run-args" ]]; then
    before=$(awk 'prev == "-box-busy-before" { print; exit } { prev = $0 }' "${relay_root}/loadgen-run-args")
    gate=$(awk 'prev == "-box-busy-gate" || prev == "-box-busy-gate-max" { printf "%s%s", sep, $0; sep = " " } { prev = $0 }' \
      "${relay_root}/loadgen-run-args")
  fi
}

# gate_fail WHAT: the gate row WHAT failed: print what the step wrote and what loadgen run got, and
# stop.
gate_fail() {
  printf '%s\n' "$out" >&2
  printf 'FAIL: %s (exit %d, %s box-busy readings, loadgen run got -box-busy-before %s and the gate %s)\n' \
    "$1" "$rc" "$calls" "$before" "$gate" >&2
  exit 1
}

# (l) A box at or under the bar: one reading, and the step starts at once. loadgen run gets that
# reading and the bar, and its -box-busy-before is the step's own reading, taken after the gate's.
gate_step gate-quiet "0.0400 0.0200"
((rc == 0 && calls == 2)) && [[ $gate == "0.0400 0.10" && $before == 0.0200 &&
  $out == *"run-step.sh: the box is 0.0400 busy (loadgen box-busy), at or under LOADTEST_MAX_BUSY_BEFORE=0.10: the step starts"* &&
  $out != *"waits for it to go quiet"* && ! -e "${relay_root}/runs/gate-quiet.not-run.json" ]] ||
  gate_fail "a step on a box 4% busy did not start at once on its one reading, with that reading and the bar passed to loadgen run"
printf 'PASS: a step on a quiet box starts at once, and loadgen run gets the reading and the bar beside its own box_busy_before\n'

# (m) A box busy, then quiet: the step says it waits, reads again after the pause, and starts,
# naming both readings, which loadgen run gets.
gate_step gate-wait "0.4200 0.0400 0.0200" LOADTEST_QUIET_WAIT=1
((rc == 0 && calls == 3)) && [[ $gate == "0.4200,0.0400 0.10" && $before == 0.0200 &&
  $out == *"run-step.sh: the box is 0.4200 busy (loadgen box-busy), above LOADTEST_MAX_BUSY_BEFORE=0.10: the step waits for it to go quiet, reading again in 1 s (0 of LOADTEST_QUIET_WAIT=1 s waited)"* &&
  $out == *"run-step.sh: the box is 0.0400 busy (loadgen box-busy), at or under LOADTEST_MAX_BUSY_BEFORE=0.10, after 1 s of waiting: the step starts, its readings 0.4200, 0.0400"* &&
  ! -e "${relay_root}/runs/gate-wait.not-run.json" ]] ||
  gate_fail "a step on a box 42% then 4% busy did not wait, say so, and start naming both readings"
printf 'PASS: a step on a busy box waits for it to go quiet and starts, naming both readings\n'

# (n) A box busy past the wait: the step is refused before its reset and its own box_busy_before
# read, and its not-run record carries every reading, the bar and the wait.
gate_step gate-busy "0.4200 0.4300" LOADTEST_QUIET_WAIT=1
((rc == 1 && calls == 2)) && [[ $gate == none && ! -e "${relay_root}/runs/gate-busy" ]] ||
  gate_fail "a step on a box busy past LOADTEST_QUIET_WAIT was not refused before its own box_busy_before and its reset"
expect_record "a step on a box busy past LOADTEST_QUIET_WAIT" "${relay_root}/runs/gate-busy.not-run.json" 1 \
  "run-step.sh: the box stayed busier than LOADTEST_MAX_BUSY_BEFORE=0.10 through LOADTEST_QUIET_WAIT=1 s, so the step is not run: 2 readings of loadgen box-busy, 0.4200, 0.4300." \
  "the box is 0.4200 busy (loadgen box-busy), above LOADTEST_MAX_BUSY_BEFORE=0.10: the step waits"
jq -e '.box_busy_gate_readings == [0.42, 0.43] and .box_busy_gate_max == 0.1 and .box_busy_gate_wait_s == 1' \
  "${relay_root}/runs/gate-busy.not-run.json" >/dev/null || {
  out=$(cat "${relay_root}/runs/gate-busy.not-run.json")
  gate_fail "the not-run record of a step on a box busy past the wait lacks its readings, the bar or the wait"
}
printf 'PASS: a step on a box busy past the wait is refused, its not-run record carrying every reading, the bar and the wait\n'

# (o) The bar follows LOADTEST_MAX_BUSY_BEFORE: a box 42% busy starts a step held to 0.50 at once
# (LOADTEST_QUIET_WAIT=0, so a bar not followed refuses it at once). The wait follows
# LOADTEST_QUIET_WAIT: under 0 a busy box is read once and refused, its later quiet reading unread.
gate_step gate-bar "0.4200" LOADTEST_MAX_BUSY_BEFORE=0.50 LOADTEST_QUIET_WAIT=0
((rc == 0 && calls == 2)) && [[ $gate == "0.4200 0.50" &&
  $out == *"run-step.sh: the box is 0.4200 busy (loadgen box-busy), at or under LOADTEST_MAX_BUSY_BEFORE=0.50: the step starts"* ]] ||
  gate_fail "a step on a box 42% busy under LOADTEST_MAX_BUSY_BEFORE=0.50 did not start at once, held to that bar"
gate_step gate-no-wait "0.4200 0.0400" LOADTEST_QUIET_WAIT=0
((rc == 1 && calls == 1)) && [[ $gate == none ]] ||
  gate_fail "a step on a busy box under LOADTEST_QUIET_WAIT=0 was not refused on its one reading"
expect_record "a step on a busy box under LOADTEST_QUIET_WAIT=0" "${relay_root}/runs/gate-no-wait.not-run.json" 1 \
  "through LOADTEST_QUIET_WAIT=0 s, so the step is not run: 1 reading of loadgen box-busy, 0.4200."
jq -e '.box_busy_gate_readings == [0.42] and .box_busy_gate_max == 0.1 and .box_busy_gate_wait_s == 0' \
  "${relay_root}/runs/gate-no-wait.not-run.json" >/dev/null || {
  out=$(cat "${relay_root}/runs/gate-no-wait.not-run.json")
  gate_fail "the not-run record of a step refused under LOADTEST_QUIET_WAIT=0 lacks its one reading or the wait"
}
printf 'PASS: the gate'"'"'s bar follows LOADTEST_MAX_BUSY_BEFORE and its wait LOADTEST_QUIET_WAIT\n'

# (q) The generator's list on the faked stack, beside LOADTEST_SERVER_CPUS=0. The pin's check takes
# a verdict kept for the test's own boot, so it times no loop. generator_step STEP CGROUP_ROOT
# [NAME=VALUE...]: gate_step's step on a quiet box (every reading 0), on the cgroup root
# CGROUP_ROOT, under the NAME=VALUE variables. Sets rc and out as gate_step does, and gen (the
# LOADTEST_GENERATOR_CPUS loadgen run got: "unset" for none, "none" when loadgen run did not run).
readonly boot_file="${temporary_dir}/boot_id" boot_id=0f1e2d3c-0000-4000-8000-0000000000aa
printf '%s\n' "$boot_id" >"$boot_file"
printf '{"boot_id":"%s","at":"2026-11-17T00:00:00Z","cpu":0,"unpinned_s":1.00,"pinned_s":2.10,"ratio":2.1,"tries":[]}\n' \
  "$boot_id" >"${relay_root}/affinity.json"
generator_step() {
  local step=$1 root=$2
  shift 2
  rm -f "${relay_root}/loadgen-run-generator-cpus"
  gate_step "$step" 0 LOADTEST_CGROUP_ROOT="$root" LOADTEST_SERVER_CPUS=0 LOADTEST_BOOT_ID_FILE="$boot_file" "$@"
  gen=$(cat "${relay_root}/loadgen-run-generator-cpus" 2>/dev/null || echo none)
}

# generator_fail WHAT: the row WHAT failed: print what the step wrote, and stop.
generator_fail() {
  printf '%s\n' "$out" >&2
  printf 'FAIL: %s (exit %d, loadgen run got LOADTEST_GENERATOR_CPUS %s)\n' "$1" "$rc" "$gen" >&2
  exit 1
}

# Under a quota of 2 on a pod of 0-1, the list unset and the list auto are CPU 1 alone, the CPU the
# quota leaves beside the server's 0, which check_cpu_lists exported; with no quota, unset pins
# nothing.
generator_step gen-unset "$quota2"
((rc == 0)) && [[ $gen == 1 &&
  $out == *"LOADTEST_GENERATOR_CPUS is unset, which beside LOADTEST_SERVER_CPUS under a CPU quota is auto: the generator runs on 1, 1 CPU of the pod outside LOADTEST_SERVER_CPUS='0'"* ]] ||
  generator_fail "a step beside LOADTEST_SERVER_CPUS=0 under a quota of 2, its generator list unset, did not run loadgen run on auto's CPU 1"
generator_step gen-auto "$quota2" LOADTEST_GENERATOR_CPUS=auto
((rc == 0)) && [[ $gen == 1 ]] ||
  generator_fail "a step with LOADTEST_GENERATOR_CPUS=auto under a quota of 2 did not run loadgen run on CPU 1"
generator_step gen-no-quota "$no_cgroup"
((rc == 0)) && [[ $gen == unset ]] ||
  generator_fail "a step beside LOADTEST_SERVER_CPUS=0 with no CPU quota pinned its generator"
printf 'PASS: beside the server list under a CPU quota, an unset or auto generator list is the list auto gives, and loadgen run gets it; with no quota an unset list stays unset\n'

comparison_step() {
  local step=$1 load=$2 drain=$3
  shift 3
  : >"$relay_root/comparison-calls"
  rc=0
  "${relay_env[@]}" LOADTEST_TEST_LOADGEN="$load" LOADTEST_TEST_DRAIN="$drain" \
    bash "$relay_dir/run-step.sh" "$step" --replay "$@" >"$temporary_dir/comparison-output" 2>&1 || rc=$?
}
comparison_step comparison-ok comparison drained --window-end-burst 480 --stub-latency 2s
if ((rc != 0)) || [[ $(<"$relay_root/comparison-calls") != $'reset\npg-counters start\nembed-pending start\nrun\ndrain 1800\nembed-pending stop\nstop\npg-counters end\nenqueue-lag' ]] ||
  ! jq -e '.reason == "drained" and .pending_at_window_end == 2 and .pending_read_at == "2026-12-03T00:00:00.100Z"
    and .window_end_burst.issues == 480 and .window_end_burst.ok == 480 and .stub_latency == "2s"
    and .embedding_drain_seconds_from_window_end == 1.1' "$relay_root/runs/comparison-ok/drain.json" >/dev/null ||
  ! jq -e 'length == 1' "$relay_root/runs/comparison-ok/embed-pending.json" >/dev/null; then
  cat "$temporary_dir/comparison-output" "$relay_root/comparison-calls" >&2
  exit 1
fi
printf 'PASS: a replay samples embeddings through the drain, records the backlog, and reads counters on either side\n'
assert_replay_args() {
  local recorded
  recorded=$'\n'$(<"$relay_root/loadgen-run-args")$'\n'
  if [[ $recorded != *$'\n-stub-latency\n'"$1"$'\n'* ||
        ( -n $2 && $recorded != *$'\n-replay-window-end-burst\n'"$2"$'\n'* ) ||
        ( -z $2 && $recorded == *$'\n-replay-window-end-burst\n'* ) ]]; then
    cat "$relay_root/loadgen-run-args" >&2
    printf 'FAIL: wanted stub latency %s and end burst %s in loadgen run\n' "$1" "${2:-absent}" >&2
    exit 1
  fi
}
assert_replay_args 2s 480
printf 'PASS: a comparison replay passes --window-end-burst and --stub-latency to loadgen run\n'

comparison_step comparison-failed early drained
if ((rc != 1)) || [[ $(<"$relay_root/comparison-calls") != $'reset\npg-counters start\nembed-pending start\nrun\nembed-pending stop\nstop' ]] ||
  [[ -e "$relay_root/runs/comparison-failed/drain.json" ]]; then
  cat "$temporary_dir/comparison-output" "$relay_root/comparison-calls" >&2
  exit 1
fi
printf 'PASS: a failed replay skips the drain and still stops the sampler\n'

comparison_step comparison-bound comparison bound --drain-bound 3 --window-end-burst 480 --stub-latency 2s
if ((rc != 1)) || [[ $(<"$relay_root/comparison-calls") != $'reset\npg-counters start\nembed-pending start\nrun\ndrain 3\nembed-pending stop\nstop\npg-counters end\nenqueue-lag' ]] ||
  ! jq -e '.reason == "bound" and .seconds == 3' "$relay_root/runs/comparison-bound/drain.json" >/dev/null; then
  cat "$temporary_dir/comparison-output" "$relay_root/comparison-calls" >&2
  exit 1
fi
printf 'PASS: a replay that reaches its drain bound fails and keeps its measurements\n'
assert_replay_args 2s 480

LOADTEST_SAMPLE_LOAD_SIGNAL=1 comparison_step calibration-ok comparison drained --stub-latency 40s
if ((rc != 0)) ||
  ! jq -e 'length == 1' "$relay_root/runs/calibration-ok/load-signal.json" >/dev/null ||
  [[ $(<"$relay_root/comparison-calls") != *$'embed-pending start\nload-signal start\nrun\ndrain 1800\n'* ]] ||
  grep -qxE 'pg-statements-extension|pg-statements start|window-statement|upkeep-applied' "$relay_root/comparison-calls" ||
  [[ -e "$relay_root/runs/calibration-ok/window-statement.json" || -e "$relay_root/runs/calibration-ok/upkeep-applied.json" ]]; then
  cat "$temporary_dir/comparison-output" "$relay_root/comparison-calls" >&2
  exit 1
fi
printf 'PASS: a calibration replay also samples the database load signal, and starts no statement collector and writes neither report\n'
assert_replay_args 40s ''

# calls_in_order LINE...: the step's comparison calls hold each LINE, in this order, among others.
calls_in_order() {
  local line i=0
  local -a calls
  mapfile -t calls <"$relay_root/comparison-calls"
  for line in "$@"; do
    while ((i < ${#calls[@]})) && [[ ${calls[i]} != "$line" ]]; do i=$((i + 1)); done
    ((i < ${#calls[@]})) || return 1
    i=$((i + 1))
  done
}

# collector_args_are STEP: STEP's statement collector got the step's directory, its ready and stop
# files, the stack's direct Postgres port and database dispatch, and the window statement's -keep.
collector_args_are() {
  local -a got
  [[ -f "$relay_root/pg-statements-args" ]] || return 1
  mapfile -t got <"$relay_root/pg-statements-args"
  ((${#got[@]} == 10)) && [[ ${got[0]} == -step && ${got[1]} == "$(realpath "$relay_root")/runs/$1" &&
    ${got[2]} == -ready-file && -n ${got[3]} && ${got[4]} == -stop-file && -n ${got[5]} &&
    ${got[6]} == -pg && ${got[7]} == "postgres://postgres@127.0.0.1:15432/dispatch?sslmode=disable" &&
    ${got[8]} == -keep && ${got[9]} == "window=insert into embedding_window_states" ]]
}

# report_fail WHAT: the report row WHAT failed: print what the step wrote and did, and stop.
report_fail() {
  cat "$temporary_dir/comparison-output" "$relay_root/comparison-calls" >&2
  [[ ! -f "$relay_root/pg-statements-args" ]] || cat "$relay_root/pg-statements-args" >&2
  printf 'FAIL: %s (exit %d)\n' "$1" "$rc" >&2
  exit 1
}

# (s) A comparison step: pg_stat_statements is created after the reset and before the collector
# starts; the collector's stop file comes after the drain, and its file is there before Dispatch
# stops (the fake writes it a moment after the stop file, then says it stopped); the two reports
# come once Dispatch has stopped.
rm -f "$relay_root/pg-statements-args"
LOADTEST_COMPARISON_REPORTS=1 comparison_step reports-ok comparison drained --window-end-burst 480 --stub-latency 2s
((rc == 0)) &&
  calls_in_order reset 'pg-counters start' pg-statements-extension 'pg-statements start' 'embed-pending start' run \
    'drain 1800' 'pg-statements stop' stop 'pg-counters end' enqueue-lag window-statement upkeep-applied &&
  collector_args_are reports-ok &&
  [[ -f "$relay_root/runs/reports-ok/pg-statements.json" && -f "$relay_root/runs/reports-ok/window-statement.json" &&
    -f "$relay_root/runs/reports-ok/upkeep-applied.json" && ! -e "$relay_root/runs/reports-ok/pg-statements-refused.json" ]] ||
  report_fail "a comparison step did not run its statement collector from after its reset to after its drain, before Dispatch stopped, and then both reports"
printf 'PASS: a comparison step creates pg_stat_statements, runs its statement collector through the drain and writes both reports after Dispatch stops\n'

# A collector that exits 3 at its start, a database with no pg_stat_statements: the step records the
# refusal, its status and the collector's first line, and goes on to its window and both reports.
rm -f "$relay_root/pg-statements-args"
LOADTEST_COMPARISON_REPORTS=1 LOADTEST_TEST_PG_STATEMENTS=refuse comparison_step reports-refused comparison drained \
  --window-end-burst 480 --stub-latency 2s
((rc == 0)) &&
  calls_in_order pg-statements-extension 'pg-statements start' 'embed-pending start' run 'drain 1800' stop window-statement upkeep-applied &&
  ! grep -qx 'pg-statements stop' "$relay_root/comparison-calls" &&
  jq -e '.exit_status == 3 and .first_line == "loadgen pg-statements: the database dispatch has no pg_stat_statements extension"' \
    "$relay_root/runs/reports-refused/pg-statements-refused.json" >/dev/null &&
  [[ ! -e "$relay_root/runs/reports-refused/pg-statements.json" ]] ||
  report_fail "a comparison step whose collector exited 3 at its start did not record pg-statements-refused.json and go on"
printf 'PASS: a comparison step whose statement collector refuses at its start records the refusal and goes on\n'

# A collector that exits 2 (a usage error) or 1 (no connection) at its start fails the step before
# its window, with no refusal recorded.
for failure in usage:2 fail:1; do
  step=reports-${failure%:*} status=${failure#*:}
  LOADTEST_COMPARISON_REPORTS=1 LOADTEST_TEST_PG_STATEMENTS=${failure%:*} comparison_step "$step" comparison drained
  ((rc == 1)) && ! grep -qx run "$relay_root/comparison-calls" && [[ ! -e "$relay_root/runs/$step/pg-statements-refused.json" ]] ||
    report_fail "a comparison step whose collector exited $status at its start did not fail before its window with no refusal recorded"
  expect_record "a comparison step whose collector exited $status at its start" "$relay_root/runs/$step.not-run.json" 1 \
    "run-step.sh: step $step: pg-statements exited $status before its first reading"
done

# A replay step on a build that serves no comparison starts no collector, the variable set or not.
printf '{"prepared":{"comparison":false}}\n' >"${relay_root}/replay/last-reset.json"
LOADTEST_COMPARISON_REPORTS=1 comparison_step reports-not-comparison comparison drained
printf '{"prepared":{"comparison":true}}\n' >"${relay_root}/replay/last-reset.json"
((rc == 0)) && [[ $(<"$relay_root/comparison-calls") == $'reset\nrun\nstop' ]] ||
  report_fail "a replay step that is not a comparison started a statement collector or a report"
printf 'PASS: a replay step that is not a comparison starts no statement collector\n'

# Exercise the Job's actual slot runner without the stack, stub or archive upload.
(
  # shellcheck source=jobs/compare-replay.sh
  source "$here/jobs/compare-replay.sh"
  export LOADTEST_ROOT="$temporary_dir/compare-job"
  mkdir -p "$LOADTEST_ROOT/bin"
  loadtest=$LOADTEST_ROOT parts=$LOADTEST_ROOT
  cat >"$loadtest/run-step.sh" <<'EOF'
set -euo pipefail
name=$1 commit= latency= burst=none
shift
while (($#)); do
  case $1 in
    --dispatch-commit) commit=$2; shift ;;
    --stub-latency) latency=$2; shift ;;
    --window-end-burst) burst=$2; shift ;;
  esac
  shift
done
printf '%s %s %s %s reports=%s\n' "$name" "$commit" "$latency" "$burst" "${LOADTEST_COMPARISON_REPORTS:-none}" >>"$LOADTEST_ROOT/slots"
out=$LOADTEST_ROOT/runs/$name
mkdir -p "$out"
if [[ $name == base-1 ]]; then
  printf '{"window_end_burst":{"issues":480,"ok":480,"failed":0,"late":1}}\n' >"$out/meta.json"
  exit 1
fi
printf '{"replay":{"saturated":false,"succeeded":{"ids":[1]}}}\n' >"$out/summary.json"
pending=288
if [[ $name == base-2 ]]; then pending=287; fi
printf '{"reason":"drained","pending_at_window_end":%d}\n' "$pending" >"$out/drain.json"
EOF
  cat >"$LOADTEST_ROOT/bin/loadgen" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
[ "$1" = replay-check-backlog ] && [ "$2" = -step ]
pending=$(jq -er .pending_at_window_end "$3/drain.json")
enough=true
if [[ ${4:-} == -base && $pending -lt 288 ]]; then enough=false; fi
printf '%s %s\n' "$pending" "$enough"
EOF
  chmod +x "$LOADTEST_ROOT/bin/loadgen"
  archive_step() { :; }
  BASE_COMMIT=base HEAD_COMMIT=head REPLAY_RATE=0.05 REPLAY_RNG_SEED=1 REPLAY_GOMAXPROCS=2
  calibrate=false REPLAY_WINDOW_END_BURST=480 stub_latency=2s saturations=0
  run_comparison >"$temporary_dir/job-output"
  calibrate=true stub_latency=40s
  run_slot cal-1 "$BASE_COMMIT" 1 >>"$temporary_dir/job-output"
  expected=$'base-1 base 2s 480 reports=1\nbase-1-burst-retry base 2s 480 reports=1\nhead-1 head 2s 480 reports=1\nbase-2 base 2s 480 reports=1\nhead-2 head 2s 480 reports=1\nbase-3 base 2s 480 reports=1\nhead-3 head 2s 480 reports=1\nbase-1-burst-960 base 2s 960 reports=1\nhead-1-burst-960 head 2s 960 reports=1\nbase-2-burst-960 base 2s 960 reports=1\nhead-2-burst-960 head 2s 960 reports=1\nbase-3-burst-960 base 2s 960 reports=1\nhead-3-burst-960 head 2s 960 reports=1\ncal-1 base 40s none reports=none'
  if [[ $(<"$LOADTEST_ROOT/slots") != "$expected" ]]; then
    cat "$LOADTEST_ROOT/slots" "$temporary_dir/job-output" >&2
    printf 'FAIL: the comparison did not forward the same settings, retry a late burst, double the burst for all six slots, or ask its steps alone for the two reports\n' >&2
    exit 1
  fi
)
printf 'PASS: the Job retries a late burst in place, doubles the burst for all six slots, asks its comparison steps alone for the two reports, and sends no burst in calibration\n'

# (t) --before-window runs after reset and before loadgen run: exiting 1 stops Dispatch and fails
# the step naming the script without calling loadgen run; exiting 0 lets loadgen run follow.
mkdir -p "${relay_root}/bin"
printf '{"migration":1,"migrations":[1],"build_commit":"abc123"}\n' >"${relay_root}/seed.meta.json"
printf '{"dispatch_commit":"abc123","migrations":[1]}\n' >"${relay_root}/bin/envoy-dispatch.json"

readonly bw_log="${relay_root}/before-window.log"
readonly bw_fail="${temporary_dir}/bw-fail.sh"
cat >"$bw_fail" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
printf 'before-window %s\n' "$1" >>"${LOADTEST_ROOT}/stack-calls"
printf '%s\n' "$1" >"${LOADTEST_ROOT}/before-window.log"
echo "bw-fail: seeded count short" >&2
exit 1
EOF
readonly bw_ok="${temporary_dir}/bw-ok.sh"
cat >"$bw_ok" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
printf 'before-window %s\n' "$1" >>"${LOADTEST_ROOT}/stack-calls"
printf '%s\n' "$1" >"${LOADTEST_ROOT}/before-window.log"
exit 0
EOF
chmod +x "$bw_fail" "$bw_ok"

: >"${relay_root}/stack-calls"
rm -f "${relay_root}/loadgen-run-args" "$bw_log"
: >"${relay_root}/end-window"
rc=0
env -u LOADTEST_SERVER_CPUS -u LOADTEST_GENERATOR_CPUS -u LOADTEST_GOMAXPROCS -u LOADTEST_MAX_BUSY_BEFORE -u LOADTEST_QUIET_WAIT \
  LOADTEST_ROOT="$relay_root" LOADTEST_TEST_LOADGEN=window \
  bash "${relay_dir}/run-step.sh" bw-fail-step "${step_args[@]}" --before-window "$bw_fail" \
  >"${temporary_dir}/bw-fail-output" 2>&1 || rc=$?
bw_fail_out=$(<"${temporary_dir}/bw-fail-output")
bw_fail_calls=$(<"${relay_root}/stack-calls")
if ((rc == 0)) || [[ -e "${relay_root}/loadgen-run-args" ]] ||
  [[ $bw_fail_out != *"$bw_fail"* ]] ||
  ! grep -q '^reset ' <<<"$bw_fail_calls" ||
  ! grep -q '^before-window ' <<<"$bw_fail_calls" ||
  ! grep -q '^stop dispatch envoy_proxy$' <<<"$bw_fail_calls" ||
  grep -q '^loadgen run ' <<<"$bw_fail_calls"; then
  printf '%s\n--- stack-calls ---\n%s\n' "$bw_fail_out" "$bw_fail_calls" >&2
  printf 'FAIL: --before-window exiting 1 did not stop after reset and before loadgen run naming %s (exit %d)\n' "$bw_fail" "$rc" >&2
  exit 1
fi
expect_record "a step whose --before-window script exited 1" "${relay_root}/runs/bw-fail-step.not-run.json" 1 \
  "$bw_fail" "bw-fail: seeded count short"
printf 'PASS: a --before-window script exiting 1 stops after reset, never calls loadgen run, stops dispatch and fails naming the script\n'

: >"${relay_root}/stack-calls"
rm -f "${relay_root}/loadgen-run-args" "$bw_log"
: >"${relay_root}/end-window"
rc=0
env -u LOADTEST_SERVER_CPUS -u LOADTEST_GENERATOR_CPUS -u LOADTEST_GOMAXPROCS -u LOADTEST_MAX_BUSY_BEFORE -u LOADTEST_QUIET_WAIT \
  LOADTEST_ROOT="$relay_root" LOADTEST_TEST_LOADGEN=window \
  bash "${relay_dir}/run-step.sh" bw-ok-step "${step_args[@]}" --before-window "$bw_ok" \
  >"${temporary_dir}/bw-ok-output" 2>&1 || rc=$?
bw_ok_out=$(<"${temporary_dir}/bw-ok-output")
bw_ok_calls=$(<"${relay_root}/stack-calls")
reset_line=$(grep -n '^reset ' <<<"$bw_ok_calls" | head -n1 | cut -d: -f1)
bw_line=$(grep -n '^before-window ' <<<"$bw_ok_calls" | head -n1 | cut -d: -f1)
run_line=$(grep -n '^loadgen run ' <<<"$bw_ok_calls" | head -n1 | cut -d: -f1)
if ((rc != 0)) || [[ ! -f "${relay_root}/loadgen-run-args" ]] || [[ ! -f "${relay_root}/runs/bw-ok-step/summary.json" ]] ||
  [[ -e "${relay_root}/runs/bw-ok-step.not-run.json" ]] ||
  [[ -z $reset_line || -z $bw_line || -z $run_line ]] ||
  ! ((reset_line < bw_line && bw_line < run_line)) ||
  [[ "$(cat "$bw_log")" != "${relay_root}/runs/bw-ok-step" ]]; then
  printf '%s\n--- stack-calls ---\n%s\n' "$bw_ok_out" "$bw_ok_calls" >&2
  printf 'FAIL: --before-window exiting 0 did not run between reset and loadgen run and let loadgen run follow (exit %d)\n' "$rc" >&2
  exit 1
fi
printf 'PASS: a --before-window script exiting 0 runs after reset with the step directory and lets loadgen run follow\n'

# (u) A root from an older Postgres must be refused without changing its data.
native_root="${temporary_dir}/native-pg/root"
# stack.sh on the native root, with the saved installation and no override. It runs with no time
# limit: each command starts dozens of processes, which a busy box stretches past any fixed limit.
# stack.sh bounds its own wait for a process (stop_one: 60 s, then SIGKILL), and the test target's
# deadline (BUILD.bazel) bounds the rest.
native_stack=(env -u LOADTEST_PG_BINDIR LOADTEST_ROOT="$native_root" bash "$here/stack.sh")
native_bin="${temporary_dir}/native-pg/install/bin"
mkdir -p "$native_bin" "$native_root/pg/data"
printf '16\n' >"$native_root/pg/data/PG_VERSION"
jq -n --arg b "$native_bin" '{pg_bindir: $b, postgres_version: "postgres (PostgreSQL) 18.1", ports: {postgres: 15432}}' >"$native_root/stack.json"
before=$(sha256sum "$native_root/pg/data/PG_VERSION" "$native_root/stack.json")
rc=0
out=$("${native_stack[@]}" start 2>&1) || rc=$?
if ((rc == 0)) || [[ $out != *"holds PostgreSQL 16 data"* || $out != *"fresh LOADTEST_ROOT"* ]] ||
  [[ $before != "$(sha256sum "$native_root/pg/data/PG_VERSION" "$native_root/stack.json")" ]]; then
  printf 'FAIL: a mismatched root was not refused unchanged: %s\n' "$out" >&2
  exit 1
fi
# start_fake_postgres PIDFILE HOLD DATA: start a fake postgres, the recorded executable (a link to
# bash) with -D DATA, which writes its pid into PIDFILE as its first act and then blocks on the FIFO
# HOLD, and wait until it has written it, so its command line is the fake's when stop reads it; a
# fake that ends first fails the test, and none can block before it writes. Sets fake_pid, a child
# of this shell, which reaps it as it ends, so /proc no longer holds it when stop_one looks. The
# fake takes SIGINT, stack.sh's stop signal for postgres, and SIGTERM, this test's own, at their
# defaults (env --default-signal), as postgres handles them whatever its parent ignored: an
# asynchronous command ignores SIGINT, and a test started as a background job runs with SIGINT
# ignored, which its bash cannot reset with trap.
start_fake_postgres() {
  local got stat
  # shellcheck disable=SC2016 # $$, $1 and $2 belong to the fake's bash, which expands them.
  env --default-signal=INT,TERM "$native_bin/postgres" -c 'printf "%s\n" "$$" >"$1" && read -r _ <"$2"' \
    _ "$1" "$2" -D "$3" &
  fake_pid=$!
  while :; do
    got=""
    { read -r got <"$1"; } 2>/dev/null || true
    [[ $got != "$fake_pid" ]] || return 0
    if ! { read -r stat <"/proc/$fake_pid/stat"; } 2>/dev/null || [[ ${stat##*) } == Z* ]]; then
      wait "$fake_pid" 2>/dev/null || true
      printf 'FAIL: the fake postgres with -D %s ended before it wrote its pid into %s\n' "$3" "$1" >&2
      exit 1
    fi
    sleep 0.1
  done
}

# (v) A stale pidfile must not make stop signal a different root's process using the same native
# executable. A stop that signals the fake ends it at once, so the row sees it gone.
ln -s "$(type -P bash)" "$native_bin/postgres"
mkfifo "${temporary_dir}/native-pg/hold"
mkdir -p "$native_root/run"
start_fake_postgres "$native_root/run/postgres.pid" "${temporary_dir}/native-pg/hold" \
  "${temporary_dir}/native-pg/other-data"
foreign_pid=$fake_pid
rc=0
out=$("${native_stack[@]}" stop postgres 2>&1) || rc=$?
alive_exe=$(readlink "/proc/$foreign_pid/exe" 2>/dev/null || true)
kill -TERM "$foreign_pid" 2>/dev/null || true
wait "$foreign_pid" 2>/dev/null || true
if ((rc != 0)) || [[ $alive_exe != "$(readlink -f "$native_bin/postgres")" ]]; then
  printf 'FAIL: stop touched another root using the same native executable: %s\n' "$out" >&2
  exit 1
fi
printf 'PASS: old Postgres data is refused unchanged and stop leaves another root alone\n'

# (w) The positive control of (v): stop still stops this root's own postgres, a process of the
# recorded executable whose -D is this root's data directory, which pid_of requires of both, with
# SIGINT, which ends the fake with status 130 (128 + 2). A stop that ends it otherwise, as
# stop_one's SIGKILL after 60 s would, fails.
own_data="$(cd "$native_root" && pwd -P)/pg/data"
own_pidfile="$native_root/run/postgres.pid"
mkfifo "${temporary_dir}/native-pg/own-hold"
start_fake_postgres "$own_pidfile" "${temporary_dir}/native-pg/own-hold" "$own_data"
own_pid=$fake_pid
rc=0
out=$("${native_stack[@]}" stop 2>&1) || rc=$?
if [[ -d "/proc/$own_pid" ]]; then
  kill -TERM "$own_pid" 2>/dev/null || true
  wait "$own_pid" 2>/dev/null || true
  printf 'FAIL: stop (exit %d) left this root'"'"'s own postgres (pid %s, -D %s) running: %s\n' "$rc" "$own_pid" "$own_data" "$out" >&2
  exit 1
fi
own_status=0
wait "$own_pid" || own_status=$?
if ((rc != 0 || own_status != 130)); then
  printf 'FAIL: stop exited %d and ended this root'"'"'s own postgres (pid %s) with status %d, not 0 and SIGINT'"'"'s 130: %s\n' \
    "$rc" "$own_pid" "$own_status" "$out" >&2
  exit 1
fi
printf 'PASS: stop stops this root'"'"'s own postgres with SIGINT\n'

# (x) replay-prepare's block-index wait (replay.sh wait_block_index_backfill), shipped as it is,
# against a faked sql: on the pinned seed with only its four unindexable documents owed, the wait
# passes, records the seed and the four, and owed_work owes nothing; on the pinned seed with one
# more document owed, and on another seed with the four owed, it still waits and fails at its bound.
(
  ROOT="${temporary_dir}/block-index-skip"
  mkdir -p "$ROOT"
  source "${here}/common.sh"
  source "${here}/replay.sh"
  pinned=$REPLAY_UNINDEXABLE_SEED_SHA256
  other=0000000000000000000000000000000000000000000000000000000000000000
  owed_docs=()
  # The fake leaves out only the IDs of an `artifact_id not in (…)` that follows the document
  # count's own `version is null`; an inverted filter, or one on the block_grammar_owed count,
  # leaves out nothing.
  sql() {
    case $2 in
      *to_regclass*) printf 't\n' ;;
      *document_block_versions*)
        local id n=0 skipped=""
        if [[ $2 =~ document_block_versions\ where\ version\ is\ null\ and\ artifact_id\ not\ in\ \(([^\)]*)\) ]]; then
          skipped=${BASH_REMATCH[1]}
        fi
        for id in "${owed_docs[@]}"; do [[ $skipped == *"'$id'"* ]] || n=$((n + 1)); done
        printf '%s\n' "$n"
        ;;
      *) printf '0\n' ;;
    esac
  }
  running() { [ "$1" = dispatch ]; }
  owed_docs=("${REPLAY_UNINDEXABLE_ARTIFACTS[@]}")
  # A wait that fails ends the shell it runs in (die), so it runs in one of its own, which leaves
  # what the next checks read in files.
  rc=0
  (
    wait_block_index_backfill db "$pinned" "$ROOT/log" 1
    printf '%s\n' "$BLOCK_INDEX_EXCLUDED" >"$ROOT/excluded.json"
    owed_work db
    printf '%s\n' "$OWED" >"$ROOT/owed"
  ) 2>"$ROOT/pinned.err" || rc=$?
  ((rc == 0)) || {
    printf 'FAIL: the pinned seed with only its four documents owed did not pass the wait (exit %d): %s\n' \
      "$rc" "$(<"$ROOT/pinned.err")" >&2
    exit 1
  }
  jq -e --arg seed "$pinned" --args '. == {seed_dump_sha256: $seed, artifact_ids: $ARGS.positional}' \
    "${REPLAY_UNINDEXABLE_ARTIFACTS[@]}" <"$ROOT/excluded.json" >/dev/null || {
    printf 'FAIL: the pinned seed'"'"'s wait recorded %s\n' "$(<"$ROOT/excluded.json")" >&2
    exit 1
  }
  [[ $(<"$ROOT/owed") == 0 ]] || {
    printf 'FAIL: owed_work on the pinned seed still owes %s rows\n' "$(<"$ROOT/owed")" >&2
    exit 1
  }
  for seed_case in "pinned 1" "other 4"; do
    read -r which want <<<"$seed_case"
    seed=$pinned
    owed_docs=("${REPLAY_UNINDEXABLE_ARTIFACTS[@]}" 11111111-1111-1111-1111-111111111111)
    if [[ $which == other ]]; then
      seed=$other
      owed_docs=("${REPLAY_UNINDEXABLE_ARTIFACTS[@]}")
    fi
    rc=0
    out=$(wait_block_index_backfill db "$seed" "$ROOT/log" 1 2>&1) || rc=$?
    if ((rc == 0)) || [[ $out != *"still owes $want block-index entries after 1 s"* ]]; then
      printf 'FAIL: the %s seed with %d owed documents was not held to its bound (exit %d): %s\n' \
        "$which" "${#owed_docs[@]}" "$rc" "$out" >&2
      exit 1
    fi
  done
)
printf 'PASS: replay-prepare'"'"'s block-index wait leaves out the four unindexable documents of the pinned seed alone\n'

# Preparation diagnostics run through this registered shell-test surface, with isolated dependencies.
# Cases: prepare-diagnostic-timeout, prepare-diagnostic-server-exit,
# prepare-diagnostic-query-failure, prepare-diagnostic-log-failure,
# prepare-diagnostic-upload-failure, prepare-diagnostic-capture-timeout,
# prepare-diagnostic-success and prepare-diagnostic-export-safety.
env -u LOADTEST_ROOT -u LOADTEST_SRC -u LOADTEST_DISPATCH_SRC -u LOADTEST_LOCK_TOKEN \
  bash "$here/jobs/compare-prepare.test.sh"
