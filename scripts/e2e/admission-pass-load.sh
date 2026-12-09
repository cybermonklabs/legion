#!/usr/bin/env bash
# The admission-pass load rig: the real daemon of each arm, at INFRA's size, under R3's load, on a
# PostgreSQL 18 and a JetStream of its own, driven by the daemon package's `-tags e2e` driver
# (packages/daemon/internal/daemon/admission_load_live_test.go). See
# scripts/e2e/docs/admission-pass-load.md for each mode, its inputs, and how to read its log.
#
# usage: admission-pass-load.sh <mode>
#   smoke             both arms at a small seed: every part of the rig once
#   calibration       the base arm at the c-keeps-up load for 5 minutes at delays 0, 1, 2 and 4 ms,
#                     then 8 and 16 where none reached a median handler stage of 2.0 s
#   c-coalesce | c-same-decisions | c-keeps-up
#                     one check, both arms
#   measure           the three checks, both arms
#
# It prints one `RESULT <check> <arm> pass|fail|not-run <reason>` line per check and arm and a
# closing `VERDICT` line, and exits 0 once it has printed the verdict, whatever the verdict; it
# exits 1, with a FAIL line and no verdict, when it could not reach one (a build, a database or a
# driver that failed), and 2 for an input it refuses.
#
# Environment:
#   LOAD_WORK          scratch for everything the run writes (required); out/ holds each run's
#                      output, reports/<arm>/ the reports the judge reads, and judge.log
#   LOAD_HEAD          the head commit (required); its driver and stand-in drive both arms
#   LOAD_BASE          the base commit (required unless LOAD_BASE_REPORTS is set)
#   LOAD_SOURCE        the git repository holding both commits (this checkout when unset)
#   LOAD_BASE_PATCH    an instrumentation-only patch (`git apply`) applied to the base tree before
#                      its build; its sha256 is printed on the base's ARM line
#   LOAD_BASE_REPORTS  a directory of an earlier run's base reports: the head arm runs alone and is
#                      judged against them (a rerun of the final head)
#   LOAD_DELAY_MS      the round-trip delay between each daemon and its PostgreSQL (0 for a smoke;
#                      required for a measured check, which runs at the calibration's choice)
#   LOAD_SCALE         the seed's share of INFRA's size (1; 0.05 for a smoke)
#   LOAD_WINDOW        a Go duration replacing each mode's own load window
#   LOAD_OUT_URL       a gs:// prefix each run's output is copied to as it ends
#   LEGION_E2E_NATS_BIN  a nats-server to run in place of the pinned one
#   PGBIN              PostgreSQL's server programs (the newest /usr/lib/postgresql/*/bin)
set -euo pipefail

usage() {
  sed -n '/^# usage: /,/^#                     one check, both arms/p' "$0" | sed 's/^# \{0,1\}//' >&2
  exit 2
}

[ "$#" -eq 1 ] || usage
mode=$1
case "$mode" in
  smoke | calibration | c-coalesce | c-same-decisions | c-keeps-up | measure) ;;
  *) usage ;;
esac

here=$(cd "$(dirname "$0")" && pwd)
source_dir=${LOAD_SOURCE:-$(cd "$here/../.." && pwd)}
: "${LOAD_WORK:?LOAD_WORK must name a scratch directory for the run}"
: "${LOAD_HEAD:?LOAD_HEAD must name the head commit}"
work=$LOAD_WORK
out=$work/out
base_reports=${LOAD_BASE_REPORTS:-}
if [ -z "$base_reports" ]; then
  : "${LOAD_BASE:?LOAD_BASE must name the base commit, or LOAD_BASE_REPORTS a directory of the base reports of an earlier run}"
fi
scale=${LOAD_SCALE:-1}
delay=${LOAD_DELAY_MS:-0}
if [ "$mode" = smoke ] && [ -z "${LOAD_SCALE:-}" ]; then
  scale=0.05
fi
case "$mode" in
  c-coalesce | c-same-decisions | c-keeps-up | measure)
    : "${LOAD_DELAY_MS:?a measured check runs at the delay the calibration chose: set LOAD_DELAY_MS}"
    ;;
esac
if [ -z "${PGBIN:-}" ]; then
  PGBIN=$(find /usr/lib/postgresql -maxdepth 2 -name bin -type d 2>/dev/null | sort -V | tail -n 1)
fi
mkdir -p "$work/bin" "$out"
mark() { echo "MARK $(date -u +%FT%TZ) $*"; }
fail() {
  echo "FAIL $*" >&2
  exit 1
}

# upload copies one arm's output, as it is produced, to LOAD_OUT_URL (a gs:// prefix), where the
# Job's worker keeps nothing after the pod ends; with no LOAD_OUT_URL the output stays under
# LOAD_WORK alone.
upload() {
  local dir=$1 name=$2
  [ -n "${LOAD_OUT_URL:-}" ] || return 0
  tar -C "$dir" -czf "$work/$name.tgz" . || { mark "the output of $name was not packed"; return 0; }
  gcloud storage cp --quiet "$work/$name.tgz" "$LOAD_OUT_URL/$name.tgz" || mark "the output of $name did not reach $LOAD_OUT_URL"
}

pids=()
pg_data=''
cleanup() {
  local pid
  for pid in "${pids[@]}"; do kill -TERM "$pid" 2>/dev/null || true; done
  if [ -n "$pg_data" ]; then
    "$PGBIN/pg_ctl" --pgdata "$pg_data" --wait --mode fast stop >/dev/null 2>&1 || true
  fi
}
trap cleanup EXIT

for tool in go git tar psql tmux jj jq; do
  command -v "$tool" >/dev/null || fail "prerequisites: $tool is not on PATH"
done
[ -x "$PGBIN/initdb" ] || fail "prerequisites: no initdb under PGBIN ($PGBIN)"

head=$(git -C "$source_dir" rev-parse "$LOAD_HEAD^{commit}")
mark "admission-pass-load $mode: head $head, scale $scale, delay ${delay}ms, source $source_dir"

# Each arm's tree is its commit's archive, so neither arm reads the other's files.
tree_of() {
  local commit=$1 dir=$2
  rm -rf "$dir"
  mkdir -p "$dir"
  git -C "$source_dir" archive "$commit" | tar -x -C "$dir"
}

instrumented() {
  if grep -rqF 'daemon: live records refresh timing (temporary)' "$1/packages/daemon/internal/daemon"; then echo yes; else echo no; fi
}

tree_of "$head" "$work/head"
echo "ARM head commit=$head instrumented=$(instrumented "$work/head")"
if [ -z "$base_reports" ]; then
  base=$(git -C "$source_dir" rev-parse "$LOAD_BASE^{commit}")
  tree_of "$base" "$work/base"
  patch_hash=none
  if [ -n "${LOAD_BASE_PATCH:-}" ]; then
    [ -f "$LOAD_BASE_PATCH" ] || fail "prerequisites: LOAD_BASE_PATCH names no file: $LOAD_BASE_PATCH"
    patch_hash=$(sha256sum "$LOAD_BASE_PATCH" | awk '{print $1}')
    # git apply works outside a repository; the ceiling keeps it from taking a repository that
    # holds LOAD_WORK for the tree's own.
    (cd "$work/base" && GIT_CEILING_DIRECTORIES=$work git apply --verbose "$LOAD_BASE_PATCH") ||
      fail "prerequisites: the instrumentation patch does not apply to the base tree"
  fi
  echo "ARM base commit=$base patch=$patch_hash instrumented=$(instrumented "$work/base")"
  # Both arms run on one schema: the seed is written with the head's writers into a database the
  # head's migrations made, and the base daemon migrates it at its boot.
  migrations=packages/daemon/internal/store/migrations
  if ! diff -r -q "$work/base/$migrations" "$work/head/$migrations" >/dev/null; then
    echo "FAIL prerequisites: the two arms' migrations differ ($migrations); one seed cannot serve both" >&2
    echo "VERDICT not-run the two arms' migrations differ"
    exit 2
  fi
fi

# The builds: the driver and the OMP stand-in from the head once, each arm's legion from its tree.
mark "build the driver"
go -C "$work/head/packages/daemon" test -c -tags e2e -o "$work/bin/driver.test" ./internal/daemon || fail "build: the driver did not build"
go -C "$work/head/packages/daemon" build -o "$work/bin/omp-standin" ./internal/runtime/tmux/testdata/omp-standin.go || fail "build: the stand-in did not build"
arms=(head)
[ -n "$base_reports" ] || arms=(base head)
for arm in "${arms[@]}"; do
  mark "build $arm's legion"
  go -C "$work/$arm/packages/daemon" build -o "$work/bin/legion-$arm" ./cmd/legion || fail "build: $arm's legion did not build"
  (cd "$work/$arm" && bash scripts/daemon-contract.sh) >"$work/bin/contract-$arm" || fail "build: $arm's daemon contract could not be read"
done
if [ -n "${LEGION_E2E_NATS_BIN:-}" ]; then
  nats_bin=$LEGION_E2E_NATS_BIN
else
  nats_version=$(awk -F= '/^nats_version=/ {print $2; exit}' "$work/head/scripts/e2e/lib/live-daemon-proof.sh")
  [ -n "$nats_version" ] || fail "build: scripts/e2e/lib/live-daemon-proof.sh names no nats_version"
  GOBIN="$work/bin" go install "github.com/nats-io/nats-server/v2@$nats_version" || fail "build: nats-server $nats_version did not install"
  nats_bin=$work/bin/nats-server
fi
mark "nats-server $("$nats_bin" --version)"

# run_arm ARM TEST DIR runs the driver's TEST for ARM into DIR, on a PostgreSQL 18 and a
# nats-server of the run's own, both started fresh and stopped after it.
run_arm() {
  local arm=$1 test_name=$2 dir=$3 port=55433 status=0 nats_port
  rm -rf "$dir" "$work/pg" "$work/nats-store"
  mkdir -p "$dir" "$work/sock" "$work/nats-store"
  pg_data=$work/pg
  "$PGBIN/initdb" --pgdata "$pg_data" --username postgres --auth=trust --encoding=UTF8 --no-sync >"$dir/initdb.log" ||
    fail "$arm: initdb failed; see $dir/initdb.log"
  "$PGBIN/pg_ctl" --pgdata "$pg_data" --log "$dir/postgres.log" --wait --timeout 300 --options "-p $port -k $work/sock \
    -c listen_addresses=127.0.0.1 -c max_connections=300 -c shared_buffers=2GB -c shared_preload_libraries=pg_stat_statements \
    -c pg_stat_statements.max=10000 -c track_activity_query_size=65536 -c fsync=off -c synchronous_commit=off -c full_page_writes=off -c jit=off" start ||
    fail "$arm: PostgreSQL did not start; see $dir/postgres.log"
  local admin="postgres://postgres@127.0.0.1:$port/postgres?sslmode=disable"
  psql "$admin" -Atqc 'create extension pg_stat_statements' || fail "$arm: pg_stat_statements could not be created"
  mark "$arm: $(psql "$admin" -Atc 'select version()')"
  : >"$dir/nats.log"
  "$nats_bin" -js -a 127.0.0.1 -p -1 -sd "$work/nats-store" >>"$dir/nats.log" 2>&1 &
  local nats_pid=$!
  pids+=("$nats_pid")
  for _ in $(seq 1 120); do
    grep -q 'Server is ready' "$dir/nats.log" && break
    sleep 0.5
  done
  nats_port=$(awk -F: '/Listening for client connections on/ {print $NF; exit}' "$dir/nats.log")
  [ -n "$nats_port" ] || fail "$arm: the nats-server logged no client port; see $dir/nats.log"
  mark "$arm: $test_name, PostgreSQL on $port, JetStream on $nats_port, output $dir"
  local upload_pid=''
  if [ -n "${LOAD_OUT_URL:-}" ]; then
    # Keep raw evidence while the processes run, not only after the arm ends: a Spot reclaim
    # otherwise loses the arm's measurements together with its pod.
    (
      while sleep 60; do
        upload "$dir" "$(basename "$(dirname "$dir")")-$(basename "$dir")"
      done
    ) &
    upload_pid=$!
    pids+=("$upload_pid")
  fi
  # The driver runs in its package's directory, as go test runs a test, so it reads the committed
  # event mix from its testdata.
  (cd "$work/head/packages/daemon/internal/daemon" &&
    LEGION_E2E_NATS_URL="nats://127.0.0.1:$nats_port" LEGION_TEST_PG_DSN="$admin" \
      ADMISSION_LOAD_LEGION="$work/bin/legion-$arm" ADMISSION_LOAD_ARM="$arm" ADMISSION_LOAD_STANDIN="$work/bin/omp-standin" \
      ADMISSION_LOAD_CONTRACT="$(cat "$work/bin/contract-$arm")" ADMISSION_LOAD_OUT="$dir" ADMISSION_LOAD_DELAY_MS="$delay" \
      ADMISSION_LOAD_SCALE="$scale" ADMISSION_LOAD_WINDOW="${LOAD_WINDOW:-}" ADMISSION_LOAD_NATS_PID="$nats_pid" TMPDIR="$work/tmp-$arm" \
      bash -c 'mkdir -p "$TMPDIR" && exec "$0" -test.count=1 -test.timeout=3h -test.v -test.run "^$1\$"' "$work/bin/driver.test" "$test_name") \
    2>&1 | tee "$dir/proof.log" || status=$?
  if [ -n "$upload_pid" ]; then
    kill -TERM "$upload_pid" 2>/dev/null || true
    wait "$upload_pid" 2>/dev/null || true
  fi
  psql "$admin" -At --csv -c "select calls, total_exec_time, rows, query from pg_stat_statements where query like '%from issues%' order by calls desc" \
    >"$dir/pg-stat-statements.csv" || mark "$arm: pg_stat_statements was not read"
  kill -TERM "$nats_pid" 2>/dev/null || true
  wait "$nats_pid" 2>/dev/null || true
  "$PGBIN/pg_ctl" --pgdata "$pg_data" --wait --mode fast stop >/dev/null || true
  pg_data=''
  rm -rf "$work/pg" "$work/nats-store" "$work/tmp-$arm"
  mark "$arm: $test_name exited $status"
  upload "$dir" "$(basename "$(dirname "$dir")")-$(basename "$dir")"
}

# judge runs the driver's judge over the reports under DIR and prints its lines.
judge() {
  (cd "$work/head/packages/daemon/internal/daemon" &&
    ADMISSION_LOAD_REPORTS="$1" ADMISSION_LOAD_CHECKS="${checks[*]:-}" "$work/bin/driver.test" -test.count=1 -test.run '^TestAdmissionPassLoadJudge$') |
    grep -E '^(RESULT|VERDICT|CALIBRATION|FAIL|---)' | tee -a "$out/judge.log" || true
}

test_of() {
  case "$1" in
    smoke) echo TestAdmissionPassLoadSmoke ;;
    c-coalesce) echo TestAdmissionPassLoadCoalesce ;;
    c-same-decisions) echo TestAdmissionPassLoadSameDecisions ;;
    c-keeps-up) echo TestAdmissionPassLoadKeepsUp ;;
  esac
}

if [ "$mode" = calibration ]; then
  [ -z "$base_reports" ] || fail "prerequisites: a calibration runs the base arm, so LOAD_BASE_REPORTS names nothing for it"
  for d in 0 1 2 4 8 16; do
    if [ "$d" = 8 ] && ! grep -q '^CALIBRATION none' "$out/judge.log"; then
      break
    fi
    delay=$d run_arm base TestAdmissionPassLoadCalibration "$out/calibration/${d}ms/base"
    if [ "$d" = 4 ] || [ "$d" = 16 ]; then
      : >"$out/judge.log"
      judge "$out/calibration"
    fi
  done
else
  checks=("$mode")
  [ "$mode" != measure ] || checks=(c-coalesce c-same-decisions c-keeps-up)
  # Each check's run keeps its own directory (its daemon's log, its series, its statements); the
  # judge reads every report of an arm from one directory, reports/<arm>/.
  for arm in "${arms[@]}"; do
    mkdir -p "$out/reports/$arm"
    for check in "${checks[@]}"; do
      run_arm "$arm" "$(test_of "$check")" "$out/$check/$arm"
      if [ -f "$out/$check/$arm/$check.json" ]; then
        cp "$out/$check/$arm/$check.json" "$out/reports/$arm/"
      fi
    done
  done
  if [ -n "$base_reports" ]; then
    mkdir -p "$out/reports/base"
    cp -R "$base_reports/." "$out/reports/base/"
  fi
  : >"$out/judge.log"
  judge "$out/reports"
fi
upload "$out" run
grep -q '^VERDICT ' "$out/judge.log" || fail "the judge printed no verdict; see $out/judge.log"
