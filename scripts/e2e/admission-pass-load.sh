#!/usr/bin/env bash
# The admission-pass load rig: the real daemon of each arm, at INFRA's size, under R3's load, on a
# PostgreSQL 18 and a JetStream of its own, driven by the daemon package's `-tags e2e` driver
# (packages/daemon/internal/daemon/admission_load_live_test.go). See
# scripts/e2e/docs/admission-pass-load.md for each mode, its inputs, and how to read its log.
#
# usage: admission-pass-load.sh <mode>
#   smoke             both arms at a small seed: every part of the rig once
#   c-coalesce | c-same-decisions | c-keeps-up
#                     one check, both arms
#   c-keeps-up-9x | c-hot-tree
#                     one check, head arm only
#   measure           the three checks, both arms
#
# It prints one `RESULT <check> <arm> pass|fail|not-run <reason>` line per check and arm and a
# closing `VERDICT` line, and exits 0 once it has printed the verdict, whatever the verdict (two
# arms whose migrations differ print `VERDICT not-run` before any build); it exits 1, with a FAIL
# line and no verdict, when it could not reach one (a build, a database, a patch or a driver that
# failed), and 2 for an input it refuses.
#
# It needs what scripts/e2e/admission-pass-load.yaml's Job gives it, one pod of 8 CPUs and 32 GiB in
# the build farm's builds namespace: PostgreSQL 18's server programs with pg_stat_statements, psql,
# tmux, jj, git, Go, tar and jq, and gcloud where LOAD_OUT_URL is set.
#
# Environment:
#   LOAD_WORK          scratch for everything the run writes (required); out/ holds each run's
#                      output, reports/<arm>/ the reports the judge reads, and judge.log
#   LOAD_HEAD          the head commit (required); its driver and stand-in drive both arms
#   LOAD_BASE          the base commit (required unless LOAD_BASE_REPORTS is set or the mode runs only the head)
#   LOAD_SOURCE        the git repository holding both commits (this checkout when unset)
#   LOAD_BASE_PATCH    an instrumentation-only patch (`git apply`) applied to the base tree before
#                      its build; its sha256 is printed on the base's ARM line
#   LOAD_BASE_REPORTS  a directory of an earlier run's base reports: the head arm runs alone and is
#                      judged against them (a rerun of the final head)
#   LOAD_DELAY_MS      the round-trip delay between each daemon and its PostgreSQL (1, the rig's
#                      model, for every run)
#   LOAD_LIVE_ISSUES_SLEEP  Y, the sleep each live records read of each arm's daemon takes after
#                      its query, for every caller, a Go duration (0s, which sleeps nothing;
#                      production's per-call time of the statement for a measured check)
#   LOAD_PASS_READ_SLEEP  X, the sleep each pass's read (admit's readPass) of each arm's daemon
#                      takes after its reads, a Go duration (0s, which sleeps nothing; a measured
#                      check runs at the X the calibration chose)
#   LOAD_SLEEP_PATCH   the rig-only patch that adds both sleeps to both arms' trees (`git apply`;
#                      scripts/e2e/admission-pass-load-read-sleeps.patch of this checkout by
#                      default); its sha256 is printed on each ARM line, and an arm it does not
#                      apply to is refused
#   LOAD_TURN_PATCH    the temporary rig-only patch that logs each fact holding the fact turn longer
#                      than 5 s (50 ms in a smoke, so its short run writes the line too). Each arm
#                      applies the patch of its own tree
#                      (scripts/e2e/admission-pass-load-turn-holder.patch of that arm's commit),
#                      because the patch instruments the tree it lives in; LOAD_TURN_PATCH names
#                      one patch for both arms instead. It is applied after the sleeps to the arms
#                      LOAD_TURN_PATCH_ARMS names (`base head`, the default, `head`, or `none`);
#                      the patch's sha256, or none, is printed on each ARM line, and an arm its
#                      patch does not apply to is refused by name
#   LOAD_RANK_PATCH    the temporary rig-only patch that logs each ask the rank reader takes,
#                      scripts/e2e/admission-pass-load-rank-reader.patch of this checkout by
#                      default, applied after the turn patch to the arms LOAD_RANK_PATCH_ARMS names
#                      (`base head`, the default, `head`, or `none`); its sha256, or none, is
#                      printed on each ARM line
#   LOAD_ARMS          the arms a smoke runs (`base head`, the default, `base` or `head`)
#   LOAD_SCALE         the seed's share of INFRA's size (1; 0.05 for a smoke)
#   LOAD_WINDOW        a Go duration replacing each mode's own load window
#   LOAD_GITHUB_MIX_FILE  measured GitHub mix JSON, reused for the head and controls
#   LOAD_ACK_RECORD    off: c-hot-tree's daemon keeps no acknowledgement record (a control)
#   LOAD_HOT_TREE_STOP burst-end: c-hot-tree stops the daemon at the burst's end, with no drain
#                      wait (the stop-before-drain control)
#   LOAD_OUT_URL       a gs:// prefix each run's output is copied to as it ends
#   LEGION_E2E_NATS_BIN  a nats-server to run in place of the pinned one
#   PGBIN              PostgreSQL's server programs (the newest /usr/lib/postgresql/*/bin)
set -euo pipefail

usage() {
  sed -n '/^# usage: /,/^#   measure /p' "$0" | sed 's/^# \{0,1\}//' >&2
  exit 2
}

[ "$#" -eq 1 ] || usage
mode=$1
case "$mode" in
  smoke | c-coalesce | c-same-decisions | c-keeps-up | c-keeps-up-9x | c-hot-tree | measure) ;;
  *) usage ;;
esac

here=$(cd "$(dirname "$0")" && pwd)
# shellcheck source-path=SCRIPTDIR source=lib/nats-server.sh
. "$here/lib/nats-server.sh"
# shellcheck source-path=SCRIPTDIR source=lib/port-range.sh
. "$here/lib/port-range.sh"
source_dir=${LOAD_SOURCE:-$(cd "$here/../.." && pwd)}
: "${LOAD_WORK:?LOAD_WORK must name a scratch directory for the run}"
: "${LOAD_HEAD:?LOAD_HEAD must name the head commit}"
work=$LOAD_WORK
out=$work/out
base_reports=${LOAD_BASE_REPORTS:-}
if [ -z "$base_reports" ] && [ "$mode" != c-keeps-up-9x ] && [ "$mode" != c-hot-tree ]; then
  : "${LOAD_BASE:?LOAD_BASE must name the base commit, or LOAD_BASE_REPORTS a directory of the base reports of an earlier run}"
fi
scale=${LOAD_SCALE:-1}
delay=${LOAD_DELAY_MS:-1}
live_issues_y=${LOAD_LIVE_ISSUES_SLEEP:-0s}
pass_read_x=${LOAD_PASS_READ_SLEEP:-0s}
sleep_patch=${LOAD_SLEEP_PATCH:-$here/admission-pass-load-read-sleeps.patch}
turn_patch=${LOAD_TURN_PATCH:-}
turn_arms=${LOAD_TURN_PATCH_ARMS:-base head}
case "$turn_arms" in
  'base head' | head | none) ;;
  *) echo "LOAD_TURN_PATCH_ARMS is '$turn_arms', want 'base head', head or none" >&2; exit 2 ;;
esac
rank_patch=${LOAD_RANK_PATCH:-$here/admission-pass-load-rank-reader.patch}
rank_arms=${LOAD_RANK_PATCH_ARMS:-base head}
case "$rank_arms" in
  'base head' | head | none) ;;
  *) echo "LOAD_RANK_PATCH_ARMS is '$rank_arms', want 'base head', head or none" >&2; exit 2 ;;
esac
if [ "$mode" = smoke ] && [ -z "${LOAD_SCALE:-}" ]; then
  scale=0.05
fi
case "$mode" in
  c-coalesce | c-same-decisions | c-keeps-up | c-keeps-up-9x | c-hot-tree | measure)
    : "${LOAD_LIVE_ISSUES_SLEEP:?a measured check runs at Y: set LOAD_LIVE_ISSUES_SLEEP}"
    : "${LOAD_PASS_READ_SLEEP:?a measured check runs at the X the calibration chose: set LOAD_PASS_READ_SLEEP}"
    ;;
esac
mix_hash=none
case "$mode" in
  c-keeps-up-9x | c-hot-tree)
    : "${LOAD_GITHUB_MIX_FILE:?$mode runs the measured GitHub mix: set LOAD_GITHUB_MIX_FILE to the output of scripts/e2e/github_mix.py}"
    [ -f "$LOAD_GITHUB_MIX_FILE" ] || { echo "LOAD_GITHUB_MIX_FILE names no file: $LOAD_GITHUB_MIX_FILE" >&2; exit 2; }
    LOAD_GITHUB_MIX_FILE=$(cd "$(dirname "$LOAD_GITHUB_MIX_FILE")" && pwd)/$(basename "$LOAD_GITHUB_MIX_FILE")
    mix_hash=$(sha256sum "$LOAD_GITHUB_MIX_FILE" | awk '{print $1}')
    ;;&
  c-hot-tree) ;;
  *)
    [ "$mode" = c-keeps-up-9x ] || [ -z "${LOAD_GITHUB_MIX_FILE:-}" ] || { echo "LOAD_GITHUB_MIX_FILE is read only by c-keeps-up-9x and c-hot-tree; $mode runs its own rates" >&2; exit 2; }
    [ -z "${LOAD_HOT_TREE_STOP:-}" ] && [ -z "${LOAD_ACK_RECORD:-}" ] || { echo "LOAD_HOT_TREE_STOP and LOAD_ACK_RECORD are c-hot-tree's controls" >&2; exit 2; }
    ;;
esac
case "${LOAD_HOT_TREE_STOP:-}" in
  '' | burst-end) ;;
  *) echo "LOAD_HOT_TREE_STOP is burst-end or unset, not $LOAD_HOT_TREE_STOP" >&2; exit 2 ;;
esac
case "${LOAD_ACK_RECORD:-on}" in
  on | off) ;;
  *) echo "LOAD_ACK_RECORD is on or off, not $LOAD_ACK_RECORD" >&2; exit 2 ;;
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
# PostgreSQL's unix socket goes in a short directory of its own, which cleanup removes: a unix
# socket path holds at most 107 bytes, and a long LOAD_WORK puts $work/sock past it.
pg_socket_dir=$(umask 077 && mktemp -d /tmp/apl-pg.XXXXXXXX) ||
  fail "prerequisites: could not create a private PostgreSQL socket directory in /tmp"
cleanup() {
  local pid
  for pid in "${pids[@]}"; do kill -TERM "$pid" 2>/dev/null || true; done
  if [ -n "$pg_data" ]; then
    "$PGBIN/pg_ctl" --pgdata "$pg_data" --wait --mode fast stop >/dev/null 2>&1 || true
  fi
  rm -rf "$pg_socket_dir"
}
trap cleanup EXIT

for tool in go git tar psql tmux jj jq; do
  command -v "$tool" >/dev/null || fail "prerequisites: $tool is not on PATH"
done
[ -x "$PGBIN/initdb" ] || fail "prerequisites: no initdb under PGBIN ($PGBIN)"

head=$(git -C "$source_dir" rev-parse "$LOAD_HEAD^{commit}")
mark "admission-pass-load $mode: head $head, scale $scale, delay ${delay}ms, Y $live_issues_y, X $pass_read_x, source $source_dir"
# PostgreSQL's port for every arm. PostgreSQL can take neither a held socket nor port 0 with a
# report, so the port is fixed, held by no other proof, and below the machine's ephemeral port
# range (lib/port-range.sh): a gVisor pod's range is 16000-65535, and a port inside it can be held
# by a client socket of the run itself, which fails the server's bind.
pg_port=15100
ports_below_ephemeral_range "admission pass load" "$pg_port" ||
  fail "PostgreSQL's port $pg_port lies inside the ephemeral port range (above)"

# Each arm's tree is its commit's archive, so neither arm reads the other's files.
tree_of() {
  local commit=$1 dir=$2
  rm -rf "$dir"
  mkdir -p "$dir"
  git -C "$source_dir" archive "$commit" | tar -x -C "$dir"
}

# patch_tree applies the patch FILE to the arm's tree DIR, or refuses the arm by name, naming the
# files of FILE's diff that the arm's tree does not hold; git apply works outside a repository, and
# the ceiling keeps it from taking a repository that holds LOAD_WORK for the tree's own.
patch_tree() {
  local file=$1 dir=$2 what=$3 arm absent
  arm=$(basename "$dir")
  (cd "$dir" && GIT_CEILING_DIRECTORIES=$work git apply --verbose "$file") || {
    absent=$(files_absent "$file" "$dir")
    [ -z "$absent" ] || absent=": the $arm tree has no $absent"
    fail "prerequisites: $what does not apply to the $arm tree$absent"
  }
}

# files_absent lists the files FILE's diff changes that the tree DIR does not hold, comma
# separated, and nothing where it holds every one of them.
files_absent() {
  local file=$1 dir=$2 path
  while read -r path; do
    [ -e "$dir/$path" ] || printf '%s\n' "$path"
  done < <(sed -n 's|^--- a/||p' "$file" | sort -u) | paste -sd, - | sed 's/,/, /g'
}

# The temporary refresh timing line, in the non-test Go sources alone: the readers' tests and the
# fixtures hold its text too.
instrumented() {
  if grep -rqF --include='*.go' --exclude='*_test.go' 'daemon: live records refresh timing (temporary)' "$1/packages/daemon/internal/daemon"; then echo yes; else echo no; fi
}

[ -f "$sleep_patch" ] || fail "prerequisites: LOAD_SLEEP_PATCH names no file: $sleep_patch"
sleep_patch=$(cd "$(dirname "$sleep_patch")" && pwd)/$(basename "$sleep_patch")
sleep_hash=$(sha256sum "$sleep_patch" | awk '{print $1}')
turn_long=5s
[ "$mode" != smoke ] || turn_long=50ms
if [ -n "$turn_patch" ]; then
  [ -f "$turn_patch" ] || fail "prerequisites: LOAD_TURN_PATCH names no file: $turn_patch"
  turn_patch=$(cd "$(dirname "$turn_patch")" && pwd)/$(basename "$turn_patch")
fi
# turn_patch_of is the turn patch file an arm applies: the one LOAD_TURN_PATCH names, which both
# arms take, or, by default, the patch of that arm's own tree. The patch instruments the tree it
# lives in, and the arms are two commits whose instrumented sources differ, so one checkout's patch
# does not fit the other arm.
turn_patch_of() {
  if [ -n "$turn_patch" ]; then
    echo "$turn_patch"
  else
    echo "$work/$1/scripts/e2e/admission-pass-load-turn-holder.patch"
  fi
}
declare -A turn_hashes=()
# take_turn_patch applies ARM's turn patch to its tree, where LOAD_TURN_PATCH_ARMS names ARM, and
# keeps its sha256 for the arm's ARM line.
take_turn_patch() {
  local arm=$1 file
  turn_hashes[$arm]=none
  [[ " $turn_arms " == *" $arm "* ]] || return 0
  file=$(turn_patch_of "$arm")
  [ -f "$file" ] || fail "prerequisites: the $arm arm's turn patch names no file: $file"
  turn_hashes[$arm]=$(sha256sum "$file" | awk '{print $1}')
  patch_tree "$file" "$work/$arm" "the turn patch"
}
# turn_of is the sha256 of the turn patch an arm ran with, none where it ran without one.
turn_of() {
  echo "${turn_hashes[$1]:-none}"
}
rank_hash=none
if [ "$rank_arms" != none ]; then
  [ -f "$rank_patch" ] || fail "prerequisites: LOAD_RANK_PATCH names no file: $rank_patch"
  rank_patch=$(cd "$(dirname "$rank_patch")" && pwd)/$(basename "$rank_patch")
  rank_hash=$(sha256sum "$rank_patch" | awk '{print $1}')
fi
# rank_of is the rank patch's sha256 an arm runs with, none where it runs without one.
rank_of() {
  if [ "$rank_hash" != none ] && [[ " $rank_arms " == *" $1 "* ]]; then echo "$rank_hash"; else echo none; fi
}
tree_of "$head" "$work/head"
patch_tree "$sleep_patch" "$work/head" "the read sleeps patch"
take_turn_patch head
[ "$(rank_of head)" = none ] || patch_tree "$rank_patch" "$work/head" "the rank patch"
# c-hot-tree's daemon logs each acknowledgement (the rig's acknowledgement record) unless
# LOAD_ACK_RECORD=off, the control that leaves every envelope with no fact without a completion.
ack_hash=none
if [ "$mode" = c-hot-tree ] && [ "${LOAD_ACK_RECORD:-on}" != off ]; then
  ack_patch="$here/admission-pass-load-ack.patch"
  [ -f "$ack_patch" ] || fail "prerequisites: no acknowledgement observation patch"
  ack_hash=$(sha256sum "$ack_patch" | awk '{print $1}')
  patch_tree "$ack_patch" "$work/head" "the acknowledgement observation patch"
fi
echo "ARM head commit=$head sleep-patch=$sleep_hash turn-patch=$(turn_of head) rank-patch=$(rank_of head) ack-patch=$ack_hash github-mix=$mix_hash instrumented=$(instrumented "$work/head")"
if [ -z "$base_reports" ] && [ "$mode" != c-keeps-up-9x ] && [ "$mode" != c-hot-tree ]; then
  base=$(git -C "$source_dir" rev-parse "$LOAD_BASE^{commit}")
  tree_of "$base" "$work/base"
  patch_tree "$sleep_patch" "$work/base" "the read sleeps patch"
  take_turn_patch base
  [ "$(rank_of base)" = none ] || patch_tree "$rank_patch" "$work/base" "the rank patch"
  patch_hash=none
  if [ -n "${LOAD_BASE_PATCH:-}" ]; then
    [ -f "$LOAD_BASE_PATCH" ] || fail "prerequisites: LOAD_BASE_PATCH names no file: $LOAD_BASE_PATCH"
    patch_hash=$(sha256sum "$LOAD_BASE_PATCH" | awk '{print $1}')
    patch_tree "$(cd "$(dirname "$LOAD_BASE_PATCH")" && pwd)/$(basename "$LOAD_BASE_PATCH")" "$work/base" "the instrumentation patch"
  fi
  echo "ARM base commit=$base sleep-patch=$sleep_hash turn-patch=$(turn_of base) rank-patch=$(rank_of base) patch=$patch_hash instrumented=$(instrumented "$work/base")"
  # Both arms run on one schema: the seed is written with the head's writers into a database the
  # head's migrations made, and the base daemon migrates it at its boot.
  migrations=packages/daemon/internal/store/migrations
  if ! diff -r -q "$work/base/$migrations" "$work/head/$migrations" >/dev/null; then
    echo "VERDICT not-run the two arms' migrations differ ($migrations), so one seed cannot serve both"
    exit 0
  fi
fi

# The builds: the driver and the OMP stand-in from the head once, each arm's legion from its tree.
mark "build the driver"
go -C "$work/head/packages/daemon" test -c -tags e2e -o "$work/bin/driver.test" ./internal/daemon || fail "build: the driver did not build"
go -C "$work/head/packages/daemon" build -o "$work/bin/omp-standin" ./internal/runtime/tmux/testdata/omp-standin.go || fail "build: the stand-in did not build"
arms=(head)
[ -n "$base_reports" ] || [ "$mode" = c-keeps-up-9x ] || [ "$mode" = c-hot-tree ] || arms=(base head)
if [ "$mode" = smoke ] && [ -n "${LOAD_ARMS:-}" ]; then
  case "$LOAD_ARMS" in
    'base head' | head) ;;
    base) [ -z "$base_reports" ] || fail "prerequisites: a smoke of the base arm alone needs no LOAD_BASE_REPORTS" ;;
    *) fail "prerequisites: LOAD_ARMS is '$LOAD_ARMS', want 'base head', base or head" ;;
  esac
  read -r -a arms <<<"$LOAD_ARMS"
fi
# Each arm's binaries in a directory of their own: `legion start` execs the legiond beside the legion
# that runs, and an arm whose tree has no cmd/legiond runs its daemon in legion itself.
for arm in "${arms[@]}"; do
  mark "build $arm's legion"
  mkdir -p "$work/bin/$arm"
  go -C "$work/$arm/packages/daemon" build -o "$work/bin/$arm/legion" ./cmd/legion || fail "build: $arm's legion did not build"
  if [ -d "$work/$arm/packages/daemon/cmd/legiond" ]; then
    go -C "$work/$arm/packages/daemon" build -o "$work/bin/$arm/legiond" ./cmd/legiond || fail "build: $arm's legiond did not build"
  fi
  (cd "$work/$arm" && bash scripts/daemon-contract.sh) >"$work/bin/contract-$arm" || fail "build: $arm's daemon contract could not be read"
done
if [ -n "${LEGION_E2E_NATS_BIN:-}" ]; then
  nats_bin=$LEGION_E2E_NATS_BIN
else
  nats_version=$(awk -F= '/^nats_version=/ {print $2; exit}' "$work/head/scripts/e2e/lib/live-daemon-proof.sh")
  [ -n "$nats_version" ] || fail "build: scripts/e2e/lib/live-daemon-proof.sh names no nats_version"
  nats_bin=$work/bin/nats-server
  build_nats_server "$work/head/packages/envoy" "$nats_version" "$nats_bin" || fail "build: nats-server $nats_version did not build"
fi
mark "nats-server $("$nats_bin" --version)"

# run_arm ARM TEST DIR runs the driver's TEST for ARM into DIR, on a PostgreSQL 18 and a
# nats-server of the run's own, both started fresh and stopped after it.
run_arm() {
  local arm=$1 test_name=$2 dir=$3 port=$pg_port status=0 nats_port commit=$head
  [ "$arm" = head ] || commit=$base
  rm -rf "$dir" "$work/pg" "$work/nats-store"
  mkdir -p "$dir" "$work/nats-store"
  pg_data=$work/pg
  "$PGBIN/initdb" --pgdata "$pg_data" --username postgres --auth=trust --encoding=UTF8 --no-sync >"$dir/initdb.log" ||
    fail "$arm: initdb failed; see $dir/initdb.log"
  "$PGBIN/pg_ctl" --pgdata "$pg_data" --log "$dir/postgres.log" --wait --timeout 300 --options "-p $port -k $pg_socket_dir \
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
    # otherwise loses the arm's measurements together with its pod. bash runs the TERM trap once
    # the upload under way ends, so the arm's own last upload never races one cut short.
    (
      trap 'exit 0' TERM
      while :; do
        sleep 60 &
        wait $!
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
      ADMISSION_LOAD_LEGION="$work/bin/$arm/legion" ADMISSION_LOAD_ARM="$arm" ADMISSION_LOAD_STANDIN="$work/bin/omp-standin" \
      ADMISSION_LOAD_CONTRACT="$(cat "$work/bin/contract-$arm")" ADMISSION_LOAD_OUT="$dir" ADMISSION_LOAD_DELAY_MS="$delay" \
      ADMISSION_LOAD_LIVE_ISSUES_SLEEP="$live_issues_y" ADMISSION_LOAD_PASS_READ_SLEEP="$pass_read_x" ADMISSION_LOAD_SLEEP_PATCH="$sleep_hash" \
      ADMISSION_LOAD_TURN_PATCH="$(turn_of "$arm")" ADMISSION_LOAD_TURN_HOLD_LONG="$turn_long" ADMISSION_LOAD_RANK_PATCH="$(rank_of "$arm")" \
      ADMISSION_LOAD_COMMIT="$commit" \
      ADMISSION_LOAD_MODE="$mode" \
      ADMISSION_LOAD_ACK_PATCH="$ack_hash" \
      ADMISSION_LOAD_GITHUB_MIX_FILE="${LOAD_GITHUB_MIX_FILE:-}" ADMISSION_LOAD_HOT_TREE_STOP="${LOAD_HOT_TREE_STOP:-}" \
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
    ADMISSION_LOAD_REPORTS="$1" ADMISSION_LOAD_CHECKS="${checks[*]}" "$work/bin/driver.test" -test.count=1 -test.run '^TestAdmissionPassLoadJudge$') |
    grep -E '^(RESULT|VERDICT|TURNS|RANKS|FAIL|---)' | tee -a "$out/judge.log" || true
}

test_of() {
  case "$1" in
    smoke) echo TestAdmissionPassLoadSmoke ;;
    c-coalesce) echo TestAdmissionPassLoadCoalesce ;;
    c-same-decisions) echo TestAdmissionPassLoadSameDecisions ;;
    c-keeps-up) echo TestAdmissionPassLoadKeepsUp ;;
    c-keeps-up-9x) echo TestAdmissionPassLoadKeepsUp9x ;;
    c-hot-tree) echo TestAdmissionPassLoadHotTree ;;
  esac
}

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
elif [ "$mode" != c-keeps-up-9x ] && [ "$mode" != c-hot-tree ]; then
  # The base's reports alone, each <check>.json at the tar's root, for a later run of the head
  # arm alone (LOAD_BASE_REPORTS, the Job's BASE_REPORTS=<RUN>/base-reports.tgz).
  upload "$out/reports/base" base-reports
fi
: >"$out/judge.log"
judge "$out/reports"
upload "$out" run
grep -q '^VERDICT ' "$out/judge.log" || fail "the judge printed no verdict; see $out/judge.log"
