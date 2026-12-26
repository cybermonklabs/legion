#!/usr/bin/env bash
# shellcheck disable=SC2329
set -euo pipefail

here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
work=$(mktemp -d)
cleanup() {
  local file pid
  for file in "$work"/*/root/writer.pid; do
    [ -f "$file" ] || continue
    pid=$(<"$file")
    kill "$pid" 2>/dev/null || true
    for _ in $(seq 1 100); do
      [ -f "${file%/*}/writer.stopped" ] && break
      sleep 0.01
    done
  done
  rm -rf -- "$work"
}
trap cleanup EXIT
fail() { printf 'FAIL: %s\n' "$*" >&2; exit 1; }

fixture=$work/fixture/packages/envoy/loadtest
mkdir -p -- "$fixture"
cp -- "$here/../routes-INFRA-7293.txt" "$fixture/"
cp -- "$here/../common.sh" "$fixture/"
cat >"$fixture/stack.sh" <<'BASH'
#!/usr/bin/env bash
set -euo pipefail
root=$LOADTEST_ROOT
case $1 in
  setup)
    mkdir -p -- "$root/bin" "$root/home" "$root/logs" "$root/pg/log" "$root/runs" "$root/tmp"
    cat >"$root/bin/loadgen" <<'FRONT'
#!/usr/bin/env bash
set -euo pipefail
printf 'listening on fixture\n'
exec sleep 600
FRONT
    chmod +x -- "$root/bin/loadgen"
    printf '%s\n' '{"postgres_version":"postgres (PostgreSQL) 18.1","ports":{"listener":19020,"postgres":15432},"listener_token":"synthetic-listener"}' >"$root/stack.json"
    printf '%s\n' "${LOADTEST_MAX_BUSY_BEFORE:-0.10}" >"$LISTS_WORK/quiet-gate"
    printf 'PostgreSQL log marker\n' >"$root/pg/log/postgres.log"
    ;;
  start)
    (
      trap 'printf "final buffered listener marker\n" >>"$root/logs/listener.out"; : >"$root/writer.stopped"; exit 0' TERM
      while :; do
        printf 'listener heartbeat\n' >>"$root/logs/listener.out"
        sleep 0.01
      done
    ) </dev/null >/dev/null 2>&1 &
    printf '%s\n' "$!" >"$root/writer.pid"
    ;;
  seed)
    printf 'seed-lists: 7 personal agent tokens\n' >"$root/logs/seed-lists.log"
    printf '{}\n' >"$root/seed.meta.json"
    printf '%s\n' '{"issues":[{"plain_comment_ids":["11111111-1111-4111-8111-111111111111"],"anchored_comment_ids":["22222222-2222-4222-8222-222222222222"]}]}' >"$root/seed.json"
    printf 'seeded\n' >"$root/logs/dispatch-seed.log"
    printf 'seed done in 0 s\nthe first boot on the corpus reported /healthz ok after 0 s\nthe boot after the list seed reported /healthz ok after 0 s\n'
    ;;
  stop)
    [ "${TEST_COLLECTION_FAILURE:-}" != stop ] || exit 9
    kill "$(<"$root/writer.pid")" 2>/dev/null || true
    for _ in $(seq 1 500); do
      [ ! -f "$root/writer.stopped" ] || exit 0
      sleep 0.01
    done
    exit 8
    ;;
  loadgen)
    case $2 in
      roster-front)
        printf 'listening on fixture\n'
        exec sleep 600
        ;;
      accesslog)
        if [ "${TEST_INNER_VERDICT:-0}" = 4 ]; then
          printf 'malformed access-log input\n'
          exit 2
        fi
        if [ "${TEST_INNER_VERDICT:-0}" = 3 ]; then
          printf '1 of 1 routes fail the read limits\n'
          exit 1
        fi
        printf 'PASS: every one of 1 routes meets the read limits\n'
        ;;
      *) exit 2 ;;
    esac
    ;;
  *) exit 2 ;;
esac
BASH
cat >"$fixture/run-step.sh" <<'BASH'
#!/usr/bin/env bash
set -euo pipefail
source "$(dirname -- "$0")/common.sh"
box_busy_reading() { printf '0.11\n'; }
export LOADTEST_QUIET_WAIT=0
wait_for_quiet_box
step=$LOADTEST_ROOT/runs/lists
mkdir -p -- "$step"
printf '%s\n' 'time=2026-12-19T10:00:00.000Z level=INFO msg="dispatch: request" method=GET route=/api/v1/agents path=/api/v1/agents status=200 bytes=100 elapsed_ms=2' >"$step/dispatch.log"
printf '%s\n' '{"window_start":"2026-12-19T10:00:00Z","window_end":"2026-12-19T10:00:01Z"}' >"$step/meta.json"
printf '{}\n' >"$step/summary.json"
printf 'fixture table\n' >"$step/TABLES.md"
printf 'fixture run\n' >"$step/run.log"
printf 'probe: PASS\nstep lists done in 0 s\n'
BASH
chmod +x -- "$fixture/stack.sh" "$fixture/run-step.sh"

git() {
  if [[ $* == *' checkout '* ]]; then
    mkdir -p -- "$LISTS_WORK/src"
    cp -R -- "$TEST_FIXTURE/." "$LISTS_WORK/src/"
  fi
}
gcloud() {
  local source=${@: -2:1} destination=${@: -1}
  [ "${TEST_COLLECTION_FAILURE:-}" != upload ] || [[ $source != *.tgz ]] || return 9
  destination=$TEST_UPLOADS/${destination#gs://example-build/out/fixture/}
  mkdir -p -- "$(dirname -- "$destination")"
  cp -- "$source" "$destination"
}
curl() { cat >/dev/null; printf '[]\n'; }
tar() {
  [ "${TEST_COLLECTION_FAILURE:-}" != archive ] || [[ $* != *stack-logs.tgz* ]] || return 9
  command tar "$@"
}
jq() {
  if [[ $* == length ]]; then
    cat >/dev/null
    printf '22890\n'
  else
    command jq "$@"
  fi
}
function /usr/lib/postgresql/18/bin/psql {
  case ${*: -1} in
    */comment-settlement.sql)
      if [ "${TEST_COLLECTION_FAILURE:-}" = settlement ]; then
        printf 'a settlement read more rows of one table than its budget\n' >&2
        return 9
      fi
      ;;
    *jsonb_array_length*) printf '22890 2026-12-19T10:00:00Z\n' ;;
  esac
}
function /usr/lib/postgresql/18/bin/pg_test_fsync { printf 'fdatasync 1\n'; }
export TEST_TOOL_FUNCTIONS=$work/tools.sh TEST_RUNNER=$here/lists-run.sh TEST_FIXTURE=$work/fixture
declare -f git gcloud curl jq tar /usr/lib/postgresql/18/bin/psql /usr/lib/postgresql/18/bin/pg_test_fsync >"$TEST_TOOL_FUNCTIONS"

case_run() (
  local name=$1 verdict=$2 failure=$3 gate=$4 want=$5 status=0
  export LISTS_WORK=$work/$name TEST_UPLOADS=$work/$name/uploads TEST_INNER_VERDICT=$verdict TEST_COLLECTION_FAILURE=$failure
  export LISTS_HARNESS_COMMIT=1111111111111111111111111111111111111111 LOADTEST_DISPATCH_COMMIT=2222222222222222222222222222222222222222
  export LISTS_RUN=fixture LISTS_CPUS=2 LISTS_BUCKET=gs://example-build/out
  unset LISTS_CORPUS_DUMP_IN LISTS_CORPUS_DUMP_OUT LOADTEST_MAX_BUSY_BEFORE
  [ -z "$gate" ] || export LOADTEST_MAX_BUSY_BEFORE=$gate
  mkdir -p -- "$LISTS_WORK"
  bash -c 'source "$TEST_TOOL_FUNCTIONS"; source "$TEST_RUNNER"' >"$LISTS_WORK/runner.log" 2>&1 || status=$?
  [ "$status" = "$want" ] || { cat "$LISTS_WORK/runner.log" >&2; fail "$name exited $status, want $want"; }
  [ "$(<"$LISTS_WORK/quiet-gate")" = "${gate:-0.10}" ] || fail "$name did not preserve the normal or explicit quiet gate"
  if [ "$name" = default-quiet-gate ]; then
    grep -q 'box stayed busier' "$LISTS_WORK/runner.log" || fail 'the normal quiet gate did not refuse the busy node'
    [ ! -f "$TEST_UPLOADS/report.md" ] || fail 'a refused quiet gate produced a route report'
    archive=$TEST_UPLOADS/logs.tgz
  elif [ "$failure" = settlement ]; then
    grep -q 'a settlement read more rows' "$LISTS_WORK/out/comment-settlement.log" || fail 'the settlement refusal was not retained'
    [ ! -f "$TEST_UPLOADS/report.md" ] || fail 'a refused settlement reached the load run'
    archive=$TEST_UPLOADS/logs.tgz
  elif [ "$verdict" = 4 ]; then
    grep -q 'gave no verdict' "$LISTS_WORK/runner.log" || fail 'malformed input became a route verdict'
    archive=$TEST_UPLOADS/logs.tgz
  else
    archive=$TEST_UPLOADS/stack-logs.tgz
  fi
  if [ -z "$failure" ] || [ "$failure" = settlement ]; then
    [ -f "$archive" ] || fail "$name did not collect the stable stack logs"
    mkdir -p -- "$LISTS_WORK/extracted"
    tar -xzf "$archive" -C "$LISTS_WORK/extracted"
    [ -f "$LISTS_WORK/extracted/root/logs/listener.out" ] || fail "$name omitted listener.out"
    [ -f "$LISTS_WORK/extracted/root/pg/log/postgres.log" ] || fail "$name omitted PostgreSQL logs"
    grep -qxF 'final buffered listener marker' "$LISTS_WORK/extracted/root/logs/listener.out" || fail "$name missed the writer's final marker"
    if [ "$verdict" != 4 ] && [ "$name" != default-quiet-gate ] && [ "$failure" != settlement ]; then
      [ -f "$TEST_UPLOADS/report.md" ] && [ -f "$TEST_UPLOADS/summary.json" ] || fail "$name lost the inner run evidence"
      grep -qxF "inner_exit_status=$verdict" "$TEST_UPLOADS/collection.txt" || fail "$name lost the inner verdict"
      (sha256sum -c <(sed -n '/^[0-9a-f]\{64\}  /p' "$TEST_UPLOADS/collection.txt")) || fail "$name recorded an incorrect digest"
    fi
    sha256sum "$archive"
    tar -tzf "$archive"
  else
    grep -qi 'collection' "$LISTS_WORK/runner.log" || fail "$name did not identify collection as the failed stage"
    grep -q "inner verdict $verdict" "$LISTS_WORK/runner.log" || fail "$name lost the inner verdict during collection"
    [ -f "$TEST_UPLOADS/report.md" ] || fail "$name lost the preserved report"
    [ ! -f "$TEST_UPLOADS/stack-logs.tgz" ] || fail "$name accepted an incomplete collection"
  fi
  printf 'PASS: %s (inner %s, final %s)\n' "$name" "$verdict" "$status"
)

parts=(quiet settlement archive verdict input stop tar upload)
if [ "${1:-}" = --parts ]; then
  printf '%s\n' "${parts[@]}"
  exit 0
fi
selected=("${parts[@]}")
[ $# = 0 ] || selected=("$1")
for part in "${selected[@]}"; do
  case $part in
    quiet) case_run default-quiet-gate 0 '' '' 4 ;;
    settlement) case_run failed-settlement 0 settlement 0.12 4 ;;
    archive) case_run successful-inner 0 '' 0.12 0 ;;
    verdict) case_run route-failed-inner 3 '' 0.12 3 ;;
    input) case_run invalid-inner-input 4 '' 0.12 4 ;;
    stop) case_run failed-stop 0 stop 0.12 4 ;;
    tar) case_run failed-tar 3 archive 0.12 4 ;;
    upload) case_run failed-upload 3 upload 0.12 4 ;;
    *) fail 'choose quiet, settlement, archive, verdict, input, stop, tar or upload' ;;
  esac
done
