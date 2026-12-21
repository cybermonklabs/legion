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
# run loadgen run on the list auto gives, while with no quota an unset list stays unset; (r) a
# --before-window script that exits 1 stops the step after reset and before loadgen run (which it
# never calls), stopping dispatch and failing naming the script, while one that exits 0 lets
# loadgen run follow; and on stack.sh itself, (s) `stack.sh start` on a root whose data directory
# holds PostgreSQL 16 data exits non-zero, naming that data and a fresh LOADTEST_ROOT, and leaves
# the root's PG_VERSION and stack.json as they were; with a link to bash as the root's recorded
# postgres, (t) `stack.sh stop postgres` on a root whose pidfile names another root's postgres
# (the recorded executable, with another -D) exits 0 and leaves that process running; (u) `stack.sh
# stop` on a root whose pidfile names its own postgres (the recorded executable, with -D the root's
# pg/data) exits 0, and that process ended on SIGINT; (v) a --replay step passes --outbox-wait to
# loadgen run as -replay-outbox-wait; and on recipients-parity.sh over a faked stack and a faked
# psql: (w) a parity run's order of steps, seed check, renames (F = 0.2) and comparison, and the
# flags each step passes; (x) the seed check's stop on a refused count before the head, and its skip
# for a base that holds the rule, a scratch head and a base-only run; (y) the reuse of a kept base,
# and --compare-only; (z) the latency figures' stop and resume at a Job's deadline on a fake clock;
# (aa) replay-prepare's block-index wait leaves out the four unindexable documents of the pinned
# replay seed, and of that seed alone; and (bb) replay-prepare moves an older seed's
# loadtest.replay_ids and loadtest.replay_anchors into public on the template it makes or reuses,
# before Dispatch starts.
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
for extension in vector btree_gin pg_textsearch; do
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
  loadgen)
    case "$2" in
      box-busy)
        printf 'x\n' >>"${LOADTEST_ROOT}/box-busy-calls"
        reading=$(sed -n "$(wc -l <"${LOADTEST_ROOT}/box-busy-calls")p" "${LOADTEST_TEST_BUSY:-/dev/null}")
        echo "${reading:-0}"
        ;;
      run)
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
: >"${relay_root}/replay/last-reset.json"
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

# (r) --before-window runs after reset and before loadgen run: exiting 1 stops Dispatch and fails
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

# (v) --outbox-wait on a --replay step reaches loadgen run as -replay-outbox-wait.
rm -f "${relay_root}/loadgen-run-args"
: >"${relay_root}/end-window"
rc=0
"${relay_env[@]}" LOADTEST_TEST_LOADGEN=window bash "${relay_dir}/run-step.sh" outbox-step --replay --outbox-wait 15m \
  >"${temporary_dir}/outbox-output" 2>&1 || rc=$?
wait_arg=$(awk 'prev == "-replay-outbox-wait" { print; exit } { prev = $0 }' "${relay_root}/loadgen-run-args" 2>/dev/null || true)
if ((rc != 0)) || [[ $wait_arg != 15m ]]; then
  cat "${temporary_dir}/outbox-output" >&2
  printf 'FAIL: a --replay step with --outbox-wait 15m gave loadgen run -replay-outbox-wait %s (exit %d), not 15m\n' "${wait_arg:-nothing}" "$rc" >&2
  exit 1
fi
printf 'PASS: a --replay step passes --outbox-wait to loadgen run as -replay-outbox-wait\n'

# The parity run (recipients-parity.sh) on a faked stack, (w) to (z). parity_dir holds copies of
# recipients-parity.sh, run-step.sh and common.sh beside a fake stack.sh and a fake polls-limits.sh,
# and pgbin, the case's Postgres bin directory (LOADTEST_PG_BINDIR, and pg_bindir in the root's
# stack.json), with a fake psql. Each fake appends its calls to parity_dir/calls, a line each:
# "stack <LOADTEST_DISPATCH_COMMIT, or checkout>|<arguments>", "psql <database>|<statement, or file
# FILE>" and "polls <LOADTEST_REUSE_SEED, or unset>|<arguments>". The fake setup writes a build
# record whose binary sha256 follows its commit, so each build has a template of its own; the fake
# loadgen run writes the step's meta.json, with its outbox wait, and its summary.json, and moves the
# clock file LOADTEST_PARITY_CLOCK on by LOADTEST_TEST_STEP_SECONDS; the fake polls-limits.sh writes
# a passing answers poll and moves the clock on by LOADTEST_TEST_POLLS_SECONDS; the fake loadgen
# recipients-parity writes its -out and exits with compare-exit (0 without it). The fake psql
# answers --version with PostgreSQL 18, the rule's probe from pgbin/probe, the count of refused
# versions from pgbin/refused, and each read of pg_database from pgbin/databases, and accepts every
# other statement; it reads and writes by paths beside itself, since common.sh starts psql under
# env -i. The case's checkout holds two commits: the base, and the head, which adds the guard's
# first migration.
readonly parity_dir="${temporary_dir}/parity" parity_src="${temporary_dir}/parity-src" parity_parts="${temporary_dir}/parity-parts"
readonly parity_pgbin="${parity_dir}/pgbin" parity_migrations="${temporary_dir}/parity-src/packages/envoy/internal/dispatch/store/migrations"
mkdir -p "$parity_pgbin" "${temporary_dir}/root-parity/replay" "${temporary_dir}/root-parity/logs" "$parity_parts" "$parity_migrations"
parity_root=$(cd "${temporary_dir}/root-parity" && pwd -P)
readonly parity_root
cp "$run_step" "${here}/common.sh" "${here}/recipients-parity.sh" "$parity_dir/"
cat >"${parity_dir}/stack.sh" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
here=$(dirname -- "$0")
printf 'stack %s|%s\n' "${LOADTEST_DISPATCH_COMMIT:-checkout}" "$*" >>"$here/calls"
root=$LOADTEST_ROOT
advance() { [ -z "${LOADTEST_PARITY_CLOCK:-}" ] || echo $(($(cat "$LOADTEST_PARITY_CLOCK") + $1)) >"$LOADTEST_PARITY_CLOCK"; }
case "$1" in
  setup)
    mkdir -p "$root/bin"
    printf '{"dispatch_binary_sha256":"%s"}\n' "$(printf '%s' "${LOADTEST_DISPATCH_COMMIT:-checkout}" | sha256sum | cut -c1-64)" \
      >"$root/bin/envoy-dispatch.json"
    ;;
  build-info) echo "abc123 false" ;;
  loadgen)
    case "$2" in
      box-busy) echo 0 ;;
      run)
        while [ "$1" != -out ]; do shift; done
        printf '%s\n' '{"window_start":"2026-12-20T10:00:00Z","replay":{"replay_seed_max_event_id":100,"outbox_wait":{"ended":"quiet","wait_s":31}}}' >"$2/meta.json"
        printf '%s\n' '{"replay":{"saturated":false}}' >"$2/summary.json"
        advance "${LOADTEST_TEST_STEP_SECONDS:-0}"
        ;;
      recipients-parity)
        while [ $# -gt 0 ]; do
          [ "$1" != -out ] || printf '%s\n' '{"latency":[]}' >"$2"
          shift
        done
        exit "$(cat "$here/compare-exit" 2>/dev/null || echo 0)"
        ;;
    esac
    ;;
esac
EOF
cat >"${parity_dir}/polls-limits.sh" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
here=$(dirname -- "$0")
printf 'polls %s|%s\n' "${LOADTEST_REUSE_SEED:-unset}" "$*" >>"$here/calls"
mkdir -p "$3"
printf '%s\n' '| GET /api/v1/agents/{session_id}/answers | 1 | pass |' >"$3/head-polls-latency.txt"
[ -z "${LOADTEST_PARITY_CLOCK:-}" ] || echo $(($(cat "$LOADTEST_PARITY_CLOCK") + ${LOADTEST_TEST_POLLS_SECONDS:-0})) >"$LOADTEST_PARITY_CLOCK"
EOF
cat >"${parity_pgbin}/psql" <<'EOF'
#!/usr/bin/env bash
bin=${0%/*}
db="" what=""
while [ $# -gt 0 ]; do
  case $1 in
    --version) echo 'psql (PostgreSQL) 18.1'; exit 0 ;;
    -d) db=$2; shift ;;
    -c) what=$2; shift ;;
    -f) what="file $2"; shift ;;
  esac
  shift
done
printf 'psql %s|%s\n' "$db" "$what" >>"$bin/../calls"
case $what in
  *to_regprocedure*) cat "$bin/probe" ;;
  *artifact_versions_authors_refusal*) cat "$bin/refused" ;;
  *"datname like"*) cat "$bin/databases" 2>/dev/null || true ;;
  *"datname = '"*)
    name=${what#*datname = \'}
    grep -cxF -- "${name%%\'*}" "$bin/databases" 2>/dev/null || true
    ;;
esac
exit 0
EOF
chmod +x "${parity_dir}/stack.sh" "${parity_dir}/polls-limits.sh" "${parity_pgbin}/psql"
jq -n --arg b "$parity_pgbin" '{pg_bindir: $b, ports: {postgres: 15432}}' >"${parity_root}/stack.json"
: >"${parity_root}/replay/last-reset.json"
: >"${parity_root}/logs/listener.out"
: >"${parity_root}/logs/nats.out"
git -C "$parity_src" init -q
git -C "$parity_src" -c user.name=test -c user.email=test@example.test commit -q --allow-empty -m base
parity_base=$(git -C "$parity_src" rev-parse HEAD)
printf -- '-- the shape rule\n' >"${parity_migrations}/20261220000000_artifact_versions_authors_shape.up.sql"
git -C "$parity_src" add -A
git -C "$parity_src" -c user.name=test -c user.email=test@example.test commit -q -m head
parity_head=$(git -C "$parity_src" rev-parse HEAD)
readonly parity_base parity_head b12=${parity_base:0:12} h12=${parity_head:0:12}
base_template=dispatch_replay_$(printf '%s' "$parity_base" | sha256sum | cut -c1-16)
readonly base_template base_db=parity_base_${b12}_f2000 head_db=parity_head_${h12}_f2000
parity_env=(env -u LOADTEST_SERVER_CPUS -u LOADTEST_GENERATOR_CPUS -u LOADTEST_GOMAXPROCS -u LOADTEST_MAX_BUSY_BEFORE
  -u LOADTEST_QUIET_WAIT -u LOADTEST_REPLAY_ISSUE -u LOADTEST_PARITY_CLOCK LOADTEST_ROOT="$parity_root"
  LOADTEST_SRC="$parity_src" LOADTEST_PG_BINDIR="$parity_pgbin")

# parity_run [NAME=VALUE...] -- ARGS...: recipients-parity.sh ARGS on the faked stack under the
# NAME=VALUE variables. Sets rc, out (what it wrote) and calls (what the fakes were asked).
parity_run() {
  local -a envs=()
  while [[ $1 != -- ]]; do
    envs+=("$1")
    shift
  done
  shift
  : >"${parity_dir}/calls"
  rc=0
  "${parity_env[@]}" "${envs[@]}" bash "${parity_dir}/recipients-parity.sh" "$@" >"${temporary_dir}/parity-output" 2>&1 || rc=$?
  out=$(<"${temporary_dir}/parity-output")
  calls=$(<"${parity_dir}/calls")
}

# parity_fail WHAT: the parity row WHAT failed: print what the run wrote and was asked, and stop.
parity_fail() {
  printf '%s\n--- calls ---\n%s\n' "$out" "$calls" >&2
  printf 'FAIL: %s (exit %d)\n' "$1" "$rc" >&2
  exit 1
}

# line_of TEXT: the number of the first call that holds TEXT, or 0.
line_of() {
  local n
  n=$(grep -nF -- "$1" <<<"$calls" | head -n 1 | cut -d: -f1)
  printf '%s\n' "${n:-0}"
}

# (w) A run of the head at F = 0.2: the base's prepare, the seed check on the base's template (its
# probe there, its copy and drop on postgres, the rule and the count in the copy), the base's step
# with the base's build, the rename to parity_base_<sha12>_f2000, the head's prepare and step with
# the checkout's build, the rename to parity_head_<sha12>_f2000, the comparison of the two with
# their step directories, and polls-limits.sh, in that order; both steps pass --rate as
# -replay-rate 0.2 and --outbox-wait 15m, the script prints each step's outbox wait, and it exports
# LOADTEST_REPLAY_ISSUE, which run-step.sh requires, where the caller set none.
printf 't\n' >"${parity_pgbin}/probe"
printf '0\n' >"${parity_pgbin}/refused"
: >"${parity_pgbin}/databases"
parity_run -- --base "$parity_base" --rate 0.2 --from-dir "$parity_parts"
base_step=${parity_root}/runs/parity-base-${b12}-0.2-1 head_step=${parity_root}/runs/parity-head-${h12}-0.2-1
order=(
  "stack ${parity_base}|replay-get --from-dir ${parity_parts}"
  "stack ${parity_base}|replay-prepare"
  "psql ${base_template}|select to_regprocedure('public.artifact_versions_authors_refusal(jsonb)') is null"
  "psql postgres|create database parity_seed_check template ${base_template}"
  "psql parity_seed_check|file ${parity_migrations}/20261220000000_artifact_versions_authors_shape.up.sql"
  "psql parity_seed_check|select count(*) from public.artifact_versions where public.artifact_versions_authors_refusal(authors) is not null"
  "psql postgres|drop database parity_seed_check"
  "stack ${parity_base}|loadgen run -name parity-base-${b12}-0.2-1 "
  "psql postgres|alter database dispatch rename to ${base_db}"
  "stack checkout|replay-get --from-dir ${parity_parts}"
  "stack checkout|replay-prepare"
  "stack checkout|loadgen run -name parity-head-${h12}-0.2-1 "
  "psql postgres|alter database dispatch rename to ${head_db}"
  "stack checkout|loadgen recipients-parity -base-db ${base_db} -head-db ${head_db} -base-step ${base_step} -head-step ${head_step} -out "
  "polls unset|${parity_base} ${parity_head} "
)
((rc == 0)) || parity_fail "a run of the head did not exit 0"
last=0
for call in "${order[@]}"; do
  at=$(line_of "$call")
  ((at > last)) || parity_fail "a run of the head did not ask, after line $last, for: $call"
  last=$at
done
for side in "${parity_base}|loadgen run -name parity-base" "checkout|loadgen run -name parity-head"; do
  run=$(grep -F -- "stack $side" <<<"$calls")
  [[ $run == *" -replay-rate 0.2 "* && $run == *" -replay-outbox-wait 15m"* ]] ||
    parity_fail "the step of 'stack $side' did not pass -replay-rate 0.2 and -replay-outbox-wait 15m"
done
[[ $out == *"outbox wait of ${base_step}: {\"ended\":\"quiet\",\"wait_s\":31}"* && $out == *"outbox wait of ${head_step}: "* ]] ||
  parity_fail "a run of the head did not print each step's outbox wait"
[[ $(jq -r .step "${parity_root}/parity/${base_db}.json") == "$base_step" && $(jq -r .step "${parity_root}/parity/${head_db}.json") == "$head_step" ]] ||
  parity_fail "a run of the head did not record each kept database's step"
printf 'PASS: a parity run prepares the base, checks the seed, runs and keeps the base step, then the head, compares them and runs the polls, each step at -replay-rate 0.2 with -replay-outbox-wait 15m\n'

# (x) The seed check: a count of 2 refused versions drops the copy and stops the run, naming 2,
# before the base's step and before anything of the head; a base template that holds the rule is
# not checked and the head follows; a scratch head's run and a base-only run do not check the seed.
printf '2\n' >"${parity_pgbin}/refused"
parity_run -- --base "$parity_base" --rate 0.2 --from-dir "$parity_parts"
((rc != 0)) && [[ $out == *"seed check: 2 artifact versions of the base's template ${base_template}"* ]] &&
  (($(line_of "psql postgres|drop database parity_seed_check") > $(line_of "psql parity_seed_check|select count(*)"))) &&
  (($(line_of "stack checkout|setup") == 0 && $(line_of "loadgen run") == 0)) ||
  parity_fail "a seed check that counted 2 refused versions did not drop its copy and stop before the head, naming 2"
printf 'f\n' >"${parity_pgbin}/probe"
parity_run -- --base "$parity_base" --rate 0.2 --from-dir "$parity_parts"
((rc == 0 && $(line_of "create database parity_seed_check") == 0 && $(line_of "stack checkout|replay-prepare") > 0)) &&
  [[ $out == *"holds the shape rule already"* ]] ||
  parity_fail "a base template that holds the rule was checked, or the head did not follow"
printf 't\n' >"${parity_pgbin}/probe"
parity_run -- --base "$parity_base" --rate 0.2 --from-dir "$parity_parts" --scratch-head
((rc == 0 && $(line_of "to_regprocedure") == 0 && $(line_of "stack checkout|loadgen run") > 0 && $(line_of "polls ") == 0)) ||
  parity_fail "a scratch head's run checked the seed, ran the polls, or ran no head step"
parity_run -- --base "$parity_base" --rate 0.2 --from-dir "$parity_parts" --base-only
((rc == 0 && $(line_of "to_regprocedure") == 0 && $(line_of "stack checkout|setup") == 0 && $(line_of "stack ${parity_base}|loadgen run") > 0)) &&
  [[ $out == *"replay.saturated of ${parity_root}/runs/parity-base-${b12}-0.2-"*": false"* ]] ||
  parity_fail "a base-only run checked the seed, touched the head, or ran no base step"
printf 'PASS: the seed check stops a base whose versions the head refuses before the head, and is skipped for a base that holds the rule, a scratch head and a base-only run\n'

# (y) A kept base is reused: a scratch head's run at the same base and F, with the base's database
# there, runs nothing of the base. --compare-only runs the comparison alone, on the kept databases
# and the steps their records name, and exits with its status.
printf '%s\n%s\n' "$base_db" "$head_db" >"${parity_pgbin}/databases"
parity_run -- --base "$parity_base" --rate 0.2 --from-dir "$parity_parts" --scratch-head
((rc == 0 && $(line_of "stack ${parity_base}|") == 0 && $(line_of "stack checkout|loadgen run") > 0)) && [[ $out == *"are kept: reused"* ]] ||
  parity_fail "a run at a kept base's base and F ran the base again"
kept_base=$(jq -r .step "${parity_root}/parity/${base_db}.json") kept_head=$(jq -r .step "${parity_root}/parity/${head_db}.json")
parity_run -- --base "$parity_base" --rate 0.2 --compare-only
((rc == 0 && $(line_of "-base-step ${kept_base} -head-step ${kept_head}") > 0)) &&
  ! grep -qE '\|(setup|replay-prepare|loadgen run)' <<<"$calls" ||
  parity_fail "--compare-only did not run the comparison alone on the recorded steps"
printf '1\n' >"${parity_dir}/compare-exit"
parity_run -- --base "$parity_base" --rate 0.2 --compare-only
((rc == 1)) || parity_fail "--compare-only did not exit with the comparison's failure"
rm -f "${parity_dir}/compare-exit"
printf 'PASS: a kept base is reused, and --compare-only runs the comparison alone on the kept databases and their steps\n'

# (z) The latency figures measured again, on a fake clock. Each replay step takes 3,960 s by it, as
# the estimate does; each polls run takes 5,000 s, more than the estimate's 4,680 s. A Job with
# 26,000 s left starts no answers figure (28,080 s); one with 52,000 s runs the six writes and five
# answers runs before the sixth would pass its deadline, and stops for a further Job; the next Job
# skips the finished writes and runs the answers from its first run under new directories; and a
# figure started first in a Job that cannot finish there stops for the architect.
readonly parity_clock="${temporary_dir}/parity-clock"
latency_state=${parity_root}/parity/latency-${b12}-${h12}-f2000.json
rm -f "$latency_state"
latency_job() {
  printf '%s\n' "$1" >"$parity_clock"
  parity_run LOADTEST_PARITY_CLOCK="$parity_clock" LOADTEST_TEST_STEP_SECONDS=3960 LOADTEST_TEST_POLLS_SECONDS="$3" -- \
    --base "$parity_base" --rate 0.2 --latency "$4" --deadline "$(($1 + $2))"
}
latency_job 0 26000 5000 answers,writes
((rc == 3 && $(line_of "polls ") == 0 && $(line_of "loadgen run") == 0)) && [[ $out == *"figure answers needs about 28080 s"* ]] ||
  parity_fail "a figure started in a Job with too little time left for its six runs"
latency_job 100000 52000 5000 writes,answers
runs=$(grep -F '|loadgen run ' <<<"$calls" | cut -d'|' -f1 | paste -sd' ')
polls=$(grep '^polls ' <<<"$calls")
first_dirs=$(cut -d' ' -f4 <<<"$polls" | sort)
((rc == 3)) && [[ $runs == "stack ${parity_base} stack checkout stack ${parity_base} stack checkout stack ${parity_base} stack checkout" ]] &&
  ! grep -q -- '-replay-outbox-wait' <<<"$calls" && (($(wc -l <<<"$polls") == 5)) &&
  [[ $(cut -d'|' -f1 <<<"$polls" | sort -u) == "polls 1" && $(grep -c -- '--step base$' <<<"$polls") == 3 ]] &&
  [[ $out == *"figure answers stopped part way"* ]] ||
  parity_fail "a Job with time for the writes and part of the answers did not run the six writes, base and head in turn with no outbox wait, and five answers runs on the kept seed, then stop for a further Job"
latency_job 200000 30000 4680 writes,answers
polls=$(grep '^polls ' <<<"$calls")
((rc == 0 && $(line_of "loadgen run") == 0 && $(wc -l <<<"$polls") == 6)) && [[ $out == *"figure writes: its six runs finished in an earlier Job"* ]] &&
  [[ -z $(comm -12 <(cut -d' ' -f4 <<<"$polls" | sort) <(printf '%s\n' "$first_dirs")) ]] &&
  (($(line_of "loadgen recipients-parity -remeasure answers") > $(grep -n '^polls ' <<<"$calls" | tail -n 1 | cut -d: -f1))) ||
  parity_fail "the next Job did not skip the finished writes and run the answers from their first run, under new directories, then judge them"
rm -f "$latency_state"
latency_job 0 29000 5000 answers
((rc == 4)) && [[ $out == *"tell the architect"* ]] ||
  parity_fail "a figure started first in a Job that cannot finish there did not stop for the architect"
printf 'PASS: a figure starts only with time for its six runs, one stopped part way runs again from its first run in the next Job, a finished one is skipped, and one that cannot finish in a fresh Job goes to the architect\n'

# (aa) replay-prepare's block-index wait (replay.sh wait_block_index_backfill), shipped as it is,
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
  # The fake counts the owed documents the query's own condition does not name.
  sql() {
    case $2 in
      *to_regclass*) printf 't\n' ;;
      *document_block_versions*)
        local id n=0
        for id in "${owed_docs[@]}"; do [[ $2 == *"'$id'"* ]] || n=$((n + 1)); done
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

# (bb) stack.sh replay-prepare (replay.sh cmd_replay_prepare, shipped as it is, its stack.sh helpers
# faked) on a seed whose id map is still loadtest.replay_ids: on the template it creates, after the
# copy and before Dispatch starts, it moves loadtest.replay_ids and loadtest.replay_anchors to
# public.loadtest_replay_ids and public.loadtest_replay_anchors in cluster.sh replay-prepare's one
# transaction, naming them; a template it reuses that still holds the old names gets the same move
# and no Dispatch; one that holds the public names gets no move.
(
  ROOT="${temporary_dir}/move-ids"
  mkdir -p "$ROOT/replay/prepared" "$ROOT/bin" "$ROOT/logs"
  source "${here}/common.sh"
  source "${here}/replay.sh"
  BIN=$ROOT/bin LOGS=$ROOT/logs
  # old_names: what the fake answers REPLAY_IDS_OLD_SQL; a name no function of replay.sh declares
  # local, since bash would hand the fake that local instead.
  calls=$ROOT/calls old_names=t
  sql() {
    printf '%s|%s\n' "$1" "$2" >>"$calls"
    case $2 in
      *"to_regclass('loadtest.replay_ids')"*) printf '%s\n' "$old_names" ;;
      *"to_regnamespace('loadtest')"*) printf 't\n' ;;
      *"max(version)"*) printf '200\n' ;;
    esac
  }
  need_stack() { :; }
  running() { :; }
  db_exists() { :; }
  binary_of() { printf '/bin/true\n'; }
  stop_one() { :; }
  start_nats() { :; }
  start_listener() { :; }
  start_dispatch() { printf 'start_dispatch|%s\n' "$3" >>"$calls"; }
  wait_block_index_backfill() { BLOCK_INDEX_EXCLUDED=null; }
  wait_quiet() { QUIET_SECONDS=0; }
  prune_prepared() { :; }
  json_set() { :; }
  printf '{"dispatch_binary_sha256":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef","dispatch_commit":"abc","newest_migration":200}\n' \
    >"$BIN/envoy-dispatch.json"
  printf '{"migration":114,"seed_dump_sha256":"aa","check_passed":true}\n' >"$ROOT/replay/seed-restored.json"
  template=dispatch_replay_0123456789abcdef
  move='begin; alter table loadtest.replay_ids set schema public; alter table public.replay_ids rename to loadtest_replay_ids; alter table loadtest.replay_anchors set schema public; alter table public.replay_anchors rename to loadtest_replay_anchors; do $$ begin drop schema loadtest; exception when dependent_objects_still_exist then null; end $$; commit'
  line_in() { { grep -nxF -- "$1" "$calls" || true; } | head -n 1 | cut -d: -f1; }
  : >"$calls"
  said=$(cmd_replay_prepare 2>&1)
  copy=$(line_in "postgres|create database $template template dispatch_replay_seed")
  moved=$(line_in "$template|$move")
  started=$(line_in "start_dispatch|$template")
  if [[ -z $copy || -z $moved || -z $started ]] || ((copy > moved || moved > started)) ||
    [[ $said != *"moved the seed's loadtest.replay_ids and loadtest.replay_anchors to public.loadtest_replay_ids and public.loadtest_replay_anchors"* ]]; then
    printf '%s\n--- calls ---\n%s\n' "$said" "$(<"$calls")" >&2
    printf 'FAIL: replay-prepare did not move an older seed'"'"'s id map and anchors into public on its template, after the copy and before Dispatch, naming them\n' >&2
    exit 1
  fi
  : >"$calls"
  said=$(cmd_replay_prepare 2>&1)
  if [[ -z $(line_in "$template|$move") || -n $(line_in "start_dispatch|$template") || $said != *"reused"* ]]; then
    printf '%s\n--- calls ---\n%s\n' "$said" "$(<"$calls")" >&2
    printf 'FAIL: replay-prepare did not move the id map of a template it reused that still held the old names\n' >&2
    exit 1
  fi
  old_names=f
  : >"$calls"
  cmd_replay_prepare 2>/dev/null
  if grep -qF 'alter table loadtest.replay_ids' "$calls"; then
    printf 'FAIL: replay-prepare moved the id map of a template that holds the public names\n' >&2
    exit 1
  fi
)
printf 'PASS: replay-prepare moves an older seed'"'"'s loadtest.replay_ids and loadtest.replay_anchors into public on the template it makes or reuses, before Dispatch starts, and leaves a template with the public names alone\n'

# (s) A root from an older Postgres must be refused without changing its data.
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

# (t) A stale pidfile must not make stop signal a different root's process using the same native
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

# (u) The positive control of (t): stop still stops this root's own postgres, a process of the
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
