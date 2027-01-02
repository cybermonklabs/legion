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
    [[ $PATH == /example-go-of-the-module/bin:* ]] || { printf 'the builds would take the Go of the image\n'; exit 1; }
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
    case ${TEST_CORPUS_MODE:-} in
      in)
        [ "${LOADTEST_CORPUS_DUMP_IN:-}" = "$LISTS_WORK/dump-in/corpus-dump" ] &&
          [ -z "${LOADTEST_CORPUS_DUMP_OUT:-}" ] &&
          grep -qxF 'synthetic corpus dump' "$LOADTEST_CORPUS_DUMP_IN/toc.dat" &&
          jq -e '.after_first_boot == true' "$LOADTEST_CORPUS_DUMP_IN.json" >/dev/null || exit 2
        ;;
      out)
        [ "${LOADTEST_CORPUS_DUMP_OUT:-}" = "$LISTS_WORK/corpus-dump" ] &&
          [ -z "${LOADTEST_CORPUS_DUMP_IN:-}" ] || exit 2
        mkdir -p -- "$LOADTEST_CORPUS_DUMP_OUT"
        printf 'synthetic corpus dump\n' >"$LOADTEST_CORPUS_DUMP_OUT/toc.dat"
        printf '{"after_first_boot":true}\n' >"$LOADTEST_CORPUS_DUMP_OUT.json"
        ;;
    esac
    [ "${TEST_COMMAND_FAILURE:-}" != seed ] || exit 9
    printf 'seed-lists: 7 personal agent tokens\n' >"$root/logs/seed-lists.log"
    if [ "${TEST_COMMAND_FAILURE:-}" != cp ]; then
      printf '{}\n' >"$root/seed.meta.json"
    fi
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
if [ -n "${LOADTEST_CORPUS_DUMP_IN+x}${LOADTEST_CORPUS_DUMP_OUT+x}" ]; then
  printf 'run-step: corpus dump environment must not reach the measured step\n' >&2
  exit 2
fi
source "$(dirname -- "$0")/common.sh"
box_busy_reading() { printf '0.11\n'; }
export LOADTEST_QUIET_WAIT=0
wait_for_quiet_box
step=$LOADTEST_ROOT/runs/lists
mkdir -p -- "$step"
if [ "${TEST_COMMAND_FAILURE:-}" != gzip ]; then
  printf '%s\n' '{"time":"2026-12-19T10:00:00Z","severity":"INFO","message":"dispatch: request","method":"GET","route":"/api/v2/agents","path":"/api/v2/agents","status":200,"bytes":200,"elapsed_ms":2}' \
    'time=2026-12-19T10:00:00.000Z level=INFO msg="dispatch: request" method=GET route=/api/v2/agents path=/api/v2/agents status=200 bytes=100 elapsed_ms=2' >"$step/dispatch.log"
fi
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
  local source destination=${@: -1}
  local sources=()
  for source in "${@:3:$#-3}"; do
    case $source in --quiet | -r) continue ;; esac
    [ "${TEST_COLLECTION_FAILURE:-}" != upload ] || [[ $source != *.tgz ]] || return 9
    case $source in
      gs://example-build/source/*) source=$LISTS_WORK/source/${source##*/} ;;
    esac
    sources+=("$source")
  done
  case $destination in
    gs://example-build/out/fixture/*) destination=$TEST_UPLOADS/${destination#gs://example-build/out/fixture/} ;;
  esac
  if [[ $destination == */ ]]; then
    mkdir -p -- "$destination"
  else
    mkdir -p -- "$(dirname -- "$destination")"
  fi
  cp -R -- "${sources[@]}" "$destination"
}
curl() { cat >/dev/null; printf '[]\n'; }
go() { [ "${GOTOOLCHAIN:-} $*" = "auto -C $LISTS_WORK/src/packages/envoy env GOROOT" ] && printf '/example-go-of-the-module\n'; }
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
    *jsonb_array_length*) printf '22890 2026-12-19T10:00:00Z\n' ;;
  esac
}
function /usr/lib/postgresql/18/bin/pg_test_fsync { printf 'fdatasync 1\n'; }
export TEST_TOOL_FUNCTIONS=$work/tools.sh TEST_RUNNER=${TEST_RUNNER:-$here/lists-run.sh} TEST_FIXTURE=$work/fixture
declare -f git gcloud curl go jq tar /usr/lib/postgresql/18/bin/psql /usr/lib/postgresql/18/bin/pg_test_fsync >"$TEST_TOOL_FUNCTIONS"

case_run() (
  local name=$1 verdict=$2 failure=$3 gate=$4 want=$5 corpus=${6:-} command_failure=${7:-} status=0
  export LISTS_WORK=$work/$name TEST_UPLOADS=$work/$name/uploads TEST_INNER_VERDICT=$verdict TEST_COLLECTION_FAILURE=$failure
  export TEST_CORPUS_MODE=$corpus TEST_COMMAND_FAILURE=$command_failure
  export LISTS_HARNESS_COMMIT=1111111111111111111111111111111111111111 LOADTEST_DISPATCH_COMMIT=2222222222222222222222222222222222222222
  export LISTS_RUN=fixture LISTS_CPUS=2 LISTS_BUCKET=gs://example-build/out
  unset LISTS_CORPUS_DUMP_IN LISTS_CORPUS_DUMP_OUT LOADTEST_CORPUS_DUMP_IN LOADTEST_CORPUS_DUMP_OUT LOADTEST_MAX_BUSY_BEFORE
  [ -z "$gate" ] || export LOADTEST_MAX_BUSY_BEFORE=$gate
  mkdir -p -- "$LISTS_WORK"
  case $corpus in
    in)
      export LISTS_CORPUS_DUMP_IN=gs://example-build/source/corpus-dump
      mkdir -p -- "$LISTS_WORK/source/corpus-dump"
      printf 'synthetic corpus dump\n' >"$LISTS_WORK/source/corpus-dump/toc.dat"
      printf '{"after_first_boot":true}\n' >"$LISTS_WORK/source/corpus-dump.json"
      ;;
    out) export LISTS_CORPUS_DUMP_OUT=1 ;;
    inherited)
      export LOADTEST_CORPUS_DUMP_IN=$LISTS_WORK/foreign-in LOADTEST_CORPUS_DUMP_OUT=$LISTS_WORK/foreign-out
      mkdir -p -- "$LOADTEST_CORPUS_DUMP_IN" "$LOADTEST_CORPUS_DUMP_OUT"
      printf 'foreign input\n' >"$LOADTEST_CORPUS_DUMP_IN/sentinel"
      printf 'foreign output\n' >"$LOADTEST_CORPUS_DUMP_OUT/sentinel"
      printf '{}\n' >"$LOADTEST_CORPUS_DUMP_IN.json"
      printf '{}\n' >"$LOADTEST_CORPUS_DUMP_OUT.json"
      ;;
  esac
  bash -c 'source "$TEST_TOOL_FUNCTIONS"; source "$TEST_RUNNER"' >"$LISTS_WORK/runner.log" 2>&1 || status=$?
  if [ "$corpus" = inherited ]; then
    grep -qxF 'foreign input' "$LOADTEST_CORPUS_DUMP_IN/sentinel" || fail "$name changed the inherited input"
    grep -qxF 'foreign output' "$LOADTEST_CORPUS_DUMP_OUT/sentinel" || fail "$name changed the inherited output"
    grep -qxF '{}' "$LOADTEST_CORPUS_DUMP_IN.json" || fail "$name changed the inherited input metadata"
    grep -qxF '{}' "$LOADTEST_CORPUS_DUMP_OUT.json" || fail "$name changed the inherited output metadata"
    [ ! -e "$TEST_UPLOADS/foreign-out" ] && [ ! -e "$TEST_UPLOADS/foreign-out.json" ] ||
      fail "$name uploaded the inherited output"
  fi
  [ "$status" = "$want" ] || { cat "$LISTS_WORK/runner.log" >&2; fail "$name exited $status, want $want"; }
  [ "$(<"$LISTS_WORK/quiet-gate")" = "${gate:-0.10}" ] || fail "$name did not preserve the normal or explicit quiet gate"
  if [ -z "$gate" ]; then
    grep -q 'box stayed busier' "$LISTS_WORK/runner.log" || fail 'the normal quiet gate did not refuse the busy node'
    [ ! -f "$TEST_UPLOADS/report.md" ] || fail 'a refused quiet gate produced a route report'
  elif [ "$verdict" = 4 ]; then
    grep -q 'gave no verdict' "$LISTS_WORK/runner.log" || fail 'malformed input became a route verdict'
  fi
  if [ "$want" = 4 ]; then
    archive=$TEST_UPLOADS/logs.tgz
  else
    archive=$TEST_UPLOADS/stack-logs.tgz
  fi
  [ -z "$command_failure" ] || [ ! -f "$TEST_UPLOADS/report.md" ] || fail "$name produced a verdict after a command failed"
  if [ "$corpus" = in ]; then
    [ ! -e "$LISTS_WORK/dump-in/corpus-dump" ] || fail "$name retained the restored dump"
  elif [ "$corpus" = out ]; then
    grep -qxF 'synthetic corpus dump' "$TEST_UPLOADS/corpus-dump/toc.dat" || fail "$name did not retain the generated corpus"
    jq -e '.after_first_boot == true' "$TEST_UPLOADS/corpus-dump.json" >/dev/null || fail "$name lost the corpus metadata"
    if [ "$want" != 4 ]; then
      [ ! -e "$LISTS_WORK/corpus-dump" ] || fail "$name retained the uploaded dump"
    fi
  fi
  if [ -z "$failure" ]; then
    [ -f "$archive" ] || fail "$name did not collect the stable stack logs"
    mkdir -p -- "$LISTS_WORK/extracted"
    tar -xzf "$archive" -C "$LISTS_WORK/extracted"
    [ -f "$LISTS_WORK/extracted/root/logs/listener.out" ] || fail "$name omitted listener.out"
    [ -f "$LISTS_WORK/extracted/root/pg/log/postgres.log" ] || fail "$name omitted PostgreSQL logs"
    grep -qxF 'final buffered listener marker' "$LISTS_WORK/extracted/root/logs/listener.out" || fail "$name missed the writer's final marker"
    if [ "$want" != 4 ]; then
      grep -qF 'GET /api/v2/agents answered 200 2 times, a median 100 bytes' "$LISTS_WORK/runner.log" ||
        fail "$name did not read the agents request of each log form"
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

parts=(quiet archive verdict input stop tar upload corpus-in corpus-out corpus-out-failure inherited inherited-failure cp gzip)
if [ "${1:-}" = --parts ]; then
  printf '%s\n' "${parts[@]}"
  exit 0
fi
selected=("${parts[@]}")
[ $# = 0 ] || selected=("$1")
for part in "${selected[@]}"; do
  case $part in
    quiet) case_run default-quiet-gate 0 '' '' 4 ;;
    archive) case_run successful-inner 0 '' 0.12 0 ;;
    verdict) case_run route-failed-inner 3 '' 0.12 3 ;;
    input) case_run invalid-inner-input 4 '' 0.12 4 ;;
    stop) case_run failed-stop 0 stop 0.12 4 ;;
    tar) case_run failed-tar 3 archive 0.12 4 ;;
    upload) case_run failed-upload 3 upload 0.12 4 ;;
    corpus-in) case_run restored-corpus-no-leak 0 '' 0.12 0 in ;;
    corpus-out) case_run kept-corpus-no-leak 0 '' 0.12 0 out ;;
    corpus-out-failure) case_run failed-seed-keeps-owned-corpus 0 '' 0.12 4 out seed ;;
    inherited) case_run inherited-paths-success 0 '' 0.12 0 inherited ;;
    inherited-failure) case_run inherited-paths-failure 0 '' '' 4 inherited ;;
    cp) case_run missing-seed-metadata 0 '' 0.12 4 '' cp ;;
    gzip) case_run missing-step-access-log 0 '' 0.12 4 '' gzip ;;
    *) fail "choose one of: ${parts[*]}" ;;
  esac
done
