#!/usr/bin/env bash
# shellcheck disable=SC2329
set -euo pipefail

cases=(migrate-step historical retired-metrics build-layouts record-without-key no-metadata migrate-fails readyz-timeout record-readers
  replay-reuse seed-reuse seed-boot-deadline start-dispatch seed-record corpus-options replay-manifest-reuse
  postgres-locks pg-statements step-name nats-module help)
case ${1:-} in
  -h | --help)
    printf 'usage: bash loadtest/stack.test.sh [CASE], from packages/envoy\n'
    printf '  -h, --help  print this help\n'
    printf '  CASE        run that case alone; with no CASE, every case runs:\n'
    printf '                %s\n' "${cases[@]}"
    exit 0
    ;;
esac

here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
fixtures=$here/testdata
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
retired_fill_creators=(20261101182501 20261109120100 20261117100016 20261124011834 20261201082431
  20261203101734 20261204124952 20261205103102 20261206010102 20261206095644)

fail() { printf 'FAIL: %s\n' "$*" >&2; exit 1; }

rig() {
  export LOADTEST_ROOT=$work/$1 LOADTEST_GOMAXPROCS=2 LOADTEST_PG_BINDIR=$work/$1/pgbin
  unset LOADTEST_DISPATCH_ENV LOADTEST_PG_DIRECT LOADTEST_ENVOY_RTT LOADTEST_SERVER_CPUS LOADTEST_DIE_FILE
  # shellcheck source=loadtest/stack.sh
  source "$here/stack.sh"
  mkdir -p -- "$BIN" "$LOGS" "$PGBIN" "$ROOT/tmp"
  printf '%s\n' '{"name":"loadtest-test","ports":{"postgres":10001,"proxy":10002,"dispatch":10003,"pprof":10004,"metrics":10005,"nats":10006,"listener":10007,"envoy_proxy":10008},"dispatch_token":"agent-token","listener_token":"listener-token"}' >"$STACK"
  printf 'SET_BY_STACK_TEST=from-file\n' >"$ROOT/dispatch.env"
  export LOADTEST_DISPATCH_ENV=$ROOT/dispatch.env
  trace=$ROOT/trace
  : >"$trace"
  printf '0\n' >"$ROOT/help-exit"
  printf '0\n' >"$ROOT/migrate-exit"
  cat >"$BIN/envoy-dispatch" <<'BASH'
#!/usr/bin/env bash
set -euo pipefail
root=$(dirname -- "$(dirname -- "$0")")
case "$*" in
  'migrate --help') echo probe >>"$root/trace"; exit "$(<"$root/help-exit")" ;;
  migrate) echo migrate >>"$root/trace"; declare -px >"$root/migrate.env"; echo 'migration output'; exit "$(<"$root/migrate-exit")" ;;
  '') echo launch >>"$root/trace"; declare -px >"$root/launch.env"; echo 'server output' ;;
  *) exit 2 ;;
esac
BASH
  chmod +x -- "$BIN/envoy-dispatch"

  check_port() { :; }
  postgres_locks_check() { :; }
  pid_of() { printf '123\n'; }
  running() { [ "$1" != dispatch ] || [ -f "$ROOT/launch.env" ]; }
  stop_one() { [ "$1" != dispatch ] || rm -f -- "$ROOT/launch.env"; }
  spawn() {
    local keep=false
    if [ "$1" = --append ]; then keep=true; shift; fi
    local output=$2
    local -n launch_env=$3
    shift 3
    "$keep" || : >"$output"
    env -i "${launch_env[@]}" "$@" >>"$output" 2>&1
  }

  curl() {
    [[ $1 == -fsS ]] || fail "curl must fail on HTTP errors: $*"
    case " $* " in
      *'/readyz '*)
        printf 'readyz\n' >>"$trace"
        if [ -f "$ROOT/readyz-timeout" ]; then
          return 22
        elif [ ! -f "$ROOT/readyz-replied" ]; then
          : >"$ROOT/readyz-replied"
          printf '{"ready":false}\n200'
        elif [ ! -f "$ROOT/readyz-redirected" ]; then
          : >"$ROOT/readyz-redirected"
          printf '{"ready":true}\n302'
        else
          printf '{"ready":true}\n200'
        fi
        ;;
      *'/healthz '*)
        printf 'healthz\n' >>"$trace"
        if [ ! -f "$ROOT/healthz-replied" ]; then
          : >"$ROOT/healthz-replied"
          printf '{"ok":true,"nats":false}\n'
        else
          printf '{"ok":true,"nats":true}\n'
        fi
        ;;
      *) fail "unexpected curl: $*" ;;
    esac
  }

  sleep() { if [ -f "$ROOT/readyz-timeout" ]; then SECONDS=$((SECONDS + 30)); fi; }
}

expect_trace() {
  local actual
  actual=$(<"$trace")
  [[ $actual == "$1" ]] || fail "expected events '$1', saw '$actual'"
}

launch() { launch_dispatch "$LOGS/dispatch.log" false '' "$BIN/envoy-dispatch" dispatch 120; }

case_migrate_step() (
  rig migrate-step
  printf '2\n' >"$ROOT/help-exit"
  local row layout
  for layout in dispatchd dispatch; do
    for row in '{"migrate", migrateCommand},' '{name: "migrate", run: migrateCommand},'; do
      write_fixture_record "$BIN/envoy-dispatch" "$row" "cmd/$layout"
      jq -e '.migrate_step == true' "$BIN/envoy-dispatch.json" >/dev/null || fail "writer did not record migrate_step=true for the row $row in cmd/$layout"
    done
  done
  launch
  expect_trace $'migrate\nlaunch\nreadyz\nreadyz\nreadyz\nhealthz\nhealthz'
  grep -qxF 'declare -x DISPATCH_MIGRATE_STEP="on"' "$ROOT/launch.env" || fail 'serving did not set step-on'
  ! grep -q DISPATCH_MIGRATE_STEP "$ROOT/migrate.env" || fail 'the step switch was set before migration'
  for pair in 'DATABASE_URL="postgres://postgres@127.0.0.1:10002/dispatch?sslmode=disable"' \
    'DISPATCH_AGENT_TOKEN="agent-token"' "DISPATCH_WEB_DIST=\"$ROOT/webdist\"" \
    'DISPATCH_IDENTITY="header:X-Dispatch-User"' 'DISPATCH_IDENTITY_HEADER_TRUSTED="1"' \
    'DISPATCH_PORT="10003"' 'DISPATCH_SERVER_URL="http://127.0.0.1:10003"' \
    'NATS_URLS="nats://127.0.0.1:10006"' 'ENVOY_MACHINE_ID="loadtest-test"' 'ENVOY_URL="http://127.0.0.1:10007"' \
    'ENVOY_TOKEN="listener-token"' "ENVOY_ACCOUNT_TOKEN_FILE=\"$RUN/dispatch-listener-token\"" \
    'SET_BY_STACK_TEST="from-file"'; do
    if ! grep -qxF "declare -x $pair" "$ROOT/migrate.env" || ! grep -qxF "declare -x $pair" "$ROOT/launch.env"; then
      fail "migration and server did not receive $pair"
    fi
  done
  ! grep -q '^declare -x DISPATCH_METRICS_ADDR=' "$ROOT/migrate.env" "$ROOT/launch.env" ||
    fail 'migrate-capable builds received the legacy metrics setting'
  [[ $(<"$LOGS/dispatch.log") == $'migration output\nserver output' ]] || fail 'launch did not preserve migration output'
  launch_dispatch "$LOGS/dispatch.log" false '' "$BIN/envoy-dispatch" dispatch 120 --append
  [[ $(<"$LOGS/dispatch.log") == $'migration output\nserver output\nmigration output\nserver output' ]] ||
    fail 'restart did not append both migration and serving output'
)

write_fixture_record() {
  local tree=$ROOT/tree table_row=$2 dir=${3:-cmd/dispatchd}
  rm -rf -- "$tree"
  mkdir -p -- "$tree/$dir" "$tree/internal/dispatch/store/migrations"
  : >"$tree/internal/dispatch/store/migrations/0001_first.up.sql"
  printf 'var other = []subcommand{\n\t{"migrate", unused},\n\t{name: "migrate", run: unused},\n}\nvar subcommands = []subcommand{\n\t%s\n}\n' \
    "$table_row" >"$tree/$dir/subcommands.go"
  go() { printf '%s: go1.27.3\n' "$2"; }
  write_build_json "$1" "$tree" head tree false '' '' false
}

identify_record() {
  # shellcheck disable=SC2016 # jq expands the filter's variable.
  json_set "$BIN/envoy-dispatch.json" '.dispatch_binary_sha256 = $sha' --arg sha "$(sha256_of "$BIN/envoy-dispatch")"
}

case_historical() (
  rig historical
  printf '2\n' >"$ROOT/help-exit"
  write_fixture_record "$BIN/envoy-dispatch" '{"routes", routesCommand},'
  jq -e '.migrate_step == false' "$BIN/envoy-dispatch.json" >/dev/null || fail 'writer did not record migrate_step=false'
  json_set "$BIN/envoy-dispatch.json" '.dispatch_pprof_overlay = true'
  launch
  expect_trace $'launch\nhealthz\nhealthz'
  ! grep -q DISPATCH_MIGRATE_STEP "$ROOT/launch.env" || fail 'historical binary was started step-on'
  grep -qxF 'declare -x LOADTEST_DISPATCH_PPROF_PORT="10004"' "$ROOT/launch.env" || fail 'historical pprof overlay lost its port'
  ! grep -q '^declare -x DISPATCH_METRICS_ADDR=' "$ROOT/launch.env" || fail 'historical binary received the retired metrics setting'
)

case_retired_metrics() (
  rig retired-metrics
  printf '2\n' >"$ROOT/help-exit"
  write_fixture_record "$BIN/envoy-dispatch" '{"routes", routesCommand},'
  printf 'SET_BY_STACK_TEST=from-file\nDISPATCH_METRICS_ADDR=127.0.0.1:19991\nLOADTEST_METRICS_PORT=19992\n' >"$LOADTEST_DISPATCH_ENV"
  export DISPATCH_METRICS_ADDR=127.0.0.1:19993 LOADTEST_METRICS_PORT=19994
  check_port() { printf '%s %s\n' "$1" "$2" >>"$ROOT/checked-ports"; }
  local var p
  warn_retired_metrics_variables 2>"$ROOT/shell-notes"
  for var in DISPATCH_METRICS_ADDR LOADTEST_METRICS_PORT; do
    grep -qF "(variable=$var replacement=ports.dispatch would_refuse=true)" "$ROOT/shell-notes" || fail "the shell's $var drew no warning that names it: $(<"$ROOT/shell-notes")"
  done
  ! grep -qE '1999[34]' "$ROOT/shell-notes" || fail "a warning printed the value of a shell variable: $(<"$ROOT/shell-notes")"

  (launch) 2>"$ROOT/launch-notes" || fail "launch failed: $(<"$ROOT/launch-notes")"
  expect_trace $'launch\nhealthz\nhealthz'
  grep -qxF 'declare -x DISPATCH_METRICS_ADDR="127.0.0.1:19991"' "$ROOT/launch.env" || fail "the env file's DISPATCH_METRICS_ADDR line did not reach Dispatch"
  grep -qxF 'declare -x LOADTEST_METRICS_PORT="19992"' "$ROOT/launch.env" || fail "the env file's LOADTEST_METRICS_PORT line did not reach Dispatch"
  ! grep -qE '1999[34]' "$ROOT/launch.env" || fail "a retired metrics variable of the shell reached Dispatch"
  for var in DISPATCH_METRICS_ADDR LOADTEST_METRICS_PORT; do
    grep -qF "(variable=$var file=$LOADTEST_DISPATCH_ENV replacement=ports.dispatch would_refuse=true)" "$ROOT/launch-notes" || fail "the env file's $var line drew no warning that names the file and the variable: $(<"$ROOT/launch-notes")"
  done
  ! grep -qE '1999[12]' "$ROOT/launch-notes" || fail "a warning printed the value of an env file line: $(<"$ROOT/launch-notes")"
  grep -qx 'dispatch dispatch' "$ROOT/checked-ports" || fail 'launch checked no port of Dispatch'
  ! grep -q ' metrics$' "$ROOT/checked-ports" || fail "launch checked a metrics port: $(<"$ROOT/checked-ports")"
  for p in "${START_ORDER[@]}"; do ports_of "$p"; done >"$ROOT/start-ports"
  ! grep -qx metrics "$ROOT/start-ports" || fail 'stack.sh start checks a metrics port'

  stack_sh() { LOADTEST_PORT_RANGE_FILE=$ROOT/ephemeral-range bash -c 'set -euo pipefail; source "$1"; shift; "$@"' stack-test "$here/stack.sh" "$@"; }
  printf '32768 60999\n' >"$ROOT/ephemeral-range"
  stack_sh write_stack_json 2>"$ROOT/setup-notes" || fail "setup failed: $(<"$ROOT/setup-notes")"
  jq -e '.ports.metrics == 10005' "$STACK" >/dev/null || fail "setup dropped the recorded ports.metrics: $(jq -c .ports "$STACK")"
  grep -qF "(field=ports.metrics replacement=ports.dispatch would_refuse=true)" "$ROOT/setup-notes" || fail "setup did not warn of ports.metrics: $(<"$ROOT/setup-notes")"
  ! recorded_ports | grep -q '^metrics ' || fail 'the recorded ports that stack.sh checks include ports.metrics'
  printf '10005 10005\n' >"$ROOT/ephemeral-range"
  stack_sh check_ephemeral_ports "$(recorded_ports)" 2>"$ROOT/range-notes" || fail "the ephemeral-range check covered ports.metrics: $(<"$ROOT/range-notes")"
  if stack_sh check_ephemeral_ports 'metrics 10005' 2>/dev/null; then fail 'the ephemeral-range check passed a port inside the range'; fi
)

case_build_layouts() (
  rig build-layouts
  local layout pkg overlay fixture built old=dispatch
  PPROF_OVERLAY=$ROOT/pprof-overlay.go.txt
  printf 'package main\n\nconst overlaid = true\n' >"$PPROF_OVERLAY"
  git() {
    case $3 in
      rev-parse)
        if [[ $4 == *:packages/envoy ]]; then printf 'tree-%s\n' "${4%%:*}"; else printf '%s\n' "${6%'^{commit}'}"; fi
        ;;
      ls-tree) ;;
      archive) tar -C "$ROOT/commits/$4" -cf - "${@:5}" ;;
      *) fail "unexpected git: $*" ;;
    esac
  }
  go() {
    case $1 in
      build)
        [ -f "$4/subcommands.go" ] || { printf 'fake go: %s holds no %s/subcommands.go\n' "$PWD" "$4" >&2; return 1; }
        printf 'build %s\n' "$4" >>"$trace"
        printf 'envoy-dispatch of %s\n' "$4" >"$3"
        ;;
      version) printf '%s: go1.27.3\n' "$2" ;;
      *) fail "unexpected go: $*" ;;
    esac
  }
  for layout in new old old-pprof; do
    pkg=cmd/dispatchd overlay=true
    [ "$layout" = new ] || pkg=cmd/$old
    [ "$layout" != old-pprof ] || overlay=false
    fixture=$ROOT/commits/$layout/packages/envoy built=$ROOT/dispatch-src/$layout/packages/envoy
    mkdir -p -- "$fixture/$pkg" "$fixture/internal/dispatch/store/migrations"
    printf 'module example.invalid/envoy\n\ngo 1.21\n' >"$fixture/go.mod"
    : >"$fixture/internal/dispatch/store/migrations/0001_first.up.sql"
    printf 'var subcommands = []subcommand{\n\t{"migrate", migrateCommand},\n}\n' >"$fixture/$pkg/subcommands.go"
    [ "$overlay" = true ] || printf 'package main\n' >"$fixture/$pkg/pprof.go"
    : >"$trace"
    build_dispatch_at "$layout" "$BIN/dispatch-$layout"
    expect_trace "build ./$pkg"
    jq -e --argjson overlay "$overlay" '.migrate_step == true and .dispatch_pprof_overlay == $overlay' "$BIN/dispatch-$layout.json" >/dev/null ||
      fail "the $layout tree's build record is wrong: $(<"$BIN/dispatch-$layout.json")"
    if [ "$overlay" = true ]; then
      cmp -s -- "$PPROF_OVERLAY" "$built/$pkg/zz_loadtest_pprof.go" || fail "the $layout tree's server package got no pprof overlay"
    else
      [ ! -e "$built/$pkg/zz_loadtest_pprof.go" ] || fail "the $layout tree got the pprof overlay beside its own pprof.go"
    fi
    [ "$layout" = new ] || [ ! -e "$built/cmd/dispatchd" ] || fail "the $layout tree's export gained a cmd/dispatchd"
  done
)

case_step_name() (
  export LOADTEST_ROOT=$work/step-name LOADTEST_SRC=$here
  unset LOADTEST_DIE_FILE
  local length name output status
  for length in 184 185 200 212 214; do
    printf -v name '%*s' "$length" ''
    name=${name// /s}
    status=0
    output=$(bash "$here/run-step.sh" "$name" --unknown value 2>&1) || status=$?
    ((status != 0)) || fail "run-step.sh accepted a step with unknown flags"
    if ((length == 184)); then
      [[ $output == *"unknown flag '--unknown'"* ]] ||
        fail "the boundary name did not reach flag validation: $output"
    else
      [[ $output == *"step name"* && $output == *"184"* && $output != *"unknown flag"* ]] ||
        fail "the $length-byte name was not refused before launch: $output"
    fi
  done
)

case_record_without_key() (
  rig record-without-key
  cp -- "$fixtures/build-record-before-migrate-step.json" "$BIN/envoy-dispatch.json"
  launch 2>"$ROOT/notes"
  expect_trace $'launch\nhealthz\nhealthz'
  [[ $(grep -cF "$BIN/envoy-dispatch.json" "$ROOT/notes") == 1 ]] || fail 'expected one note naming the build record'
  grep -F "$BIN/envoy-dispatch.json" "$ROOT/notes" | grep -qF 'stack.sh setup writes the migrate_step key' || fail 'note did not explain how to write the key'
)

case_no_metadata() (
  rig "no-metadata-$1"
  printf '%s\n' "$1" >"$ROOT/help-exit"
  launch
  if [ "$1" = 0 ]; then
    expect_trace $'probe\nmigrate\nlaunch\nreadyz\nreadyz\nreadyz\nhealthz\nhealthz'
    grep -qxF 'declare -x DISPATCH_MIGRATE_STEP="on"' "$ROOT/launch.env" || fail 'positive probe did not set step-on'
  else
    expect_trace $'probe\nlaunch\nhealthz\nhealthz'
    ! grep -q DISPATCH_MIGRATE_STEP "$ROOT/launch.env" || fail 'negative probe started step-on'
  fi
)

case_migrate_fails() (
  rig migrate-fails
  printf '{"migrate_step":true}\n' >"$BIN/envoy-dispatch.json"
  printf '7\n' >"$ROOT/migrate-exit"
  if (launch) 2>"$ROOT/notes"; then fail 'launch accepted a failed migration'; fi
  expect_trace migrate
  grep -F "migrate failed (exit 7); log: $LOGS/dispatch.log" "$ROOT/notes" >/dev/null || fail 'failure did not name migrate, its status and log'
  grep -qxF 'migration output' "$LOGS/dispatch.log" || fail 'migration output was lost on failure'
)

case_readyz_timeout() (
  rig readyz-timeout
  printf '{"migrate_step":true}\n' >"$BIN/envoy-dispatch.json"
  : >"$ROOT/readyz-timeout"
  if (launch) 2>"$ROOT/notes"; then fail 'launch accepted an unready server'; fi
  expect_trace $'migrate\nlaunch\nreadyz\nreadyz'
  grep -F "timed out after 30s waiting for Dispatch /readyz; log: $LOGS/dispatch.log" "$ROOT/notes" >/dev/null || fail 'timeout did not name /readyz, its bound and the log'
)

case_record_readers() (
  rig "$1"
  local record=$BIN/envoy-dispatch.json sha commit fixture_migration fixture_versions
  cp -- "$fixtures/$1.json" "$record"
  identify_record
  sha=$(jq -er .dispatch_binary_sha256 "$record")
  commit=$(jq -er .dispatch_commit "$record")
  fixture_migration=$(jq -er .newest_migration "$record")
  fixture_versions=$(jq -ec .migrations "$record")
  launch
  local pprof=DISPATCH_PPROF_PORT
  if jq -e '.dispatch_pprof_overlay == true' "$record" >/dev/null; then pprof=LOADTEST_DISPATCH_PPROF_PORT; fi
  grep -qxF "declare -x $pprof=\"10004\"" "$ROOT/launch.env" || fail 'launch_dispatch ignored the pprof overlay field'
  printf 'PASS: %s: launch_dispatch pprof\n' "$1"

  build_key
  [[ $BUILD_KEY == "${sha:0:16}" && $BUILD_COMMIT == "$commit" && $BUILD_MIGRATION == "$fixture_migration" ]] ||
    fail 'build_key did not read the build record'
  printf 'PASS: %s: build_key\n' "$1"

  mkdir -p -- "$ROOT/lib" "$ROOT/bundle" "$REPLAY_DIR"
  cp -- "$here/common.sh" "$ROOT/lib/common.sh"
  cat >"$ROOT/lib/stack.sh" <<'BASH'
#!/usr/bin/env bash
if [ "$1" = build-info ]; then echo 'checkout false'; fi
BASH
  printf '#!/usr/bin/env bash\necho "postgres (PostgreSQL) 18.6"\n' >"$PGBIN/postgres"
  cat >"$PGBIN/pg_dump" <<'BASH'
#!/usr/bin/env bash
if [ "${1:-}" = --version ]; then echo 'pg_dump (PostgreSQL) 18.6'; exit 0; fi
printf 'dump\n' >"${*: -1}"
BASH
  printf '%s\n' "$fixture_versions" >"$ROOT/ledger.json"
  cat >"$PGBIN/psql" <<'BASH'
#!/usr/bin/env bash
if [ "${1:-}" = --version ]; then echo 'psql (PostgreSQL) 18.6'; else cat "$(dirname -- "$(dirname -- "$0")")/ledger.json"; fi
BASH
  chmod +x -- "$PGBIN/psql"
  chmod +x -- "$ROOT/lib/stack.sh" "$PGBIN/postgres" "$PGBIN/pg_dump"
  cp -p -- "$BIN/envoy-dispatch" "$BIN/nats-server"
  cp -p -- "$BIN/envoy-dispatch" "$BIN/envoy-listener"
  cp -p -- "$BIN/envoy-dispatch" "$BIN/loadgen"
  build_commit() { echo checkout; }
  build_dirty() { echo false; }
  sql() {
    case "$2" in
      "select count(*) from pg_database where datname = "*)
        if [[ $2 == *"'$REPLAY_SEED_DB'" ]]; then echo 1; else echo 0; fi
        ;;
      'select max(version)'*) printf '%s\n' "$fixture_migration" ;;
      'select coalesce(json_agg'*) printf '%s\n' "$fixture_versions" ;;
      'select json_build_object('*) echo '{}' ;;
      'select to_regclass'*) echo f ;;
      checkpoint | 'drop database '* | 'create database '* | 'alter database '* | 'vacuum analyze'*) : ;;
      "insert into people (email) values ('person-seed')"* | 'do $$ begin'*) : ;;
      *) fail "unexpected SQL: $*" ;;
    esac
  }
  loadgen() {
    case $1 in
      seed | seed-refs | seed-finish | replay-seed) : ;;
      replay-check-seed) printf '{"passed":true}\n' >"${*: -1}" ;;
      *) fail "unexpected loadgen command: $*" ;;
    esac
  }
  # shellcheck disable=SC2034 # The replay commands read QUIET_SECONDS.
  wait_quiet() { QUIET_SECONDS=0; }
  start_listener() { :; }
  start_nats() { :; }
  start_postgres() { :; }
  build_dispatch_at() { cp -p -- "$BIN/envoy-dispatch" "$2"; cp -- "$record" "$2.json"; }

  rm -f -- "$ROOT/launch.env"
  cmd_seed
  jq -e --slurpfile build "$record" '.dispatch_build == $build[0] and
    .dispatch_commit == $build[0].dispatch_commit and .dispatch_binary_sha256 == $build[0].dispatch_binary_sha256' "$SEED_META" >/dev/null ||
    fail 'cmd_seed did not preserve the build record'
  printf 'PASS: %s: cmd_seed dispatch_build\n' "$1"

  bash -c 'source "$1"; resolve_paths; prepare_stack' _ "$ROOT/lib/common.sh"
  local compatible=$ROOT/compatible claims=$ROOT/seed-with-extra.json
  cp -- "$SEED_META" "$compatible"
  jq '.migrations += [99999999999999]' "$compatible" >"$claims"
  cp -- "$claims" "$SEED_META"
  if bash -c 'source "$1"; resolve_paths; prepare_stack' _ "$ROOT/lib/common.sh" 2>"$ROOT/prepare-notes"; then
    fail 'prepare_stack accepted a migration the build does not have'
  fi
  grep -F "Dispatch $commit" "$ROOT/prepare-notes" | grep -qF '99999999999999' || fail 'prepare_stack did not name the build and missing migration'
  printf 'PASS: %s: prepare_stack migrations\n' "$1"
  jq 'del(.migrations)' "$compatible" >"$SEED_META"
  local creator=20261101182501
  jq --argjson creator "$creator" '.migrations | map(select(. != $creator))' "$record" >"$ROOT/ledger.json"
  if bash -c 'source "$1"; resolve_paths; prepare_stack' _ "$ROOT/lib/common.sh" 2>"$ROOT/prepare-notes"; then
    fail 'prepare_stack accepted a missing creator with highest-only seed metadata'
  fi
  grep -qF "$creator" "$ROOT/prepare-notes" || fail 'prepare_stack did not read the template ledger'
  printf '%s\n' "$fixture_versions" >"$ROOT/ledger.json"
  bash -c 'source "$1"; resolve_paths; prepare_stack' _ "$ROOT/lib/common.sh"

  # shellcheck disable=SC2034 # cmd_replay_seed reads REPLAY_MIGRATION.
  REPLAY_MIGRATION=$fixture_migration
  cmd_replay_seed --bundle "$ROOT/bundle" --stock
  local fields='{dispatch_commit, dispatch_tree, dispatch_binary_sha256, patch, patch_sha256, go_version}'
  [[ $(jq -c "$fields" "$record") == "$(jq -c "$fields" "$ROOT/replay-seed/seed.meta.json")" ]] || fail 'replay-seed did not record the build fields'
  printf 'PASS: %s: replay-seed metadata\n' "$1"

  jq -n --argjson migration "$fixture_migration" '{migration:$migration, seed_dump_sha256:"fake-dump", check_passed:true}' >"$REPLAY_DIR/seed-restored.json"
  cmd_replay_prepare
  jq -e --arg key "${sha:0:16}" --arg sha "$sha" --arg commit "$commit" --argjson v "$fixture_migration" \
    '.key == $key and .dispatch_commit == $commit and .dispatch_binary_sha256 == $sha and .migration_before == $v and .migration_after == $v' \
    "$REPLAY_DIR/prepared/${sha:0:16}.json" >/dev/null || fail 'replay-prepare did not record the build fields'
  printf 'PASS: %s: replay-prepare metadata\n' "$1"
)

case_nats_module() (
  local layout=$1 repo=$work/nats-$1${2:+-$2} dispatch_src="" real_go old=dispatch
  real_go=$(command -v go)
  mkdir -p "$repo/packages/envoy/cmd" "$repo/packages/envoy/internal/testnats/cmd/fixturebuckets" \
    "$repo/packages/envoy/loadtest" "$repo/packages/envoy/internal/dispatch/store/migrations" "$repo/natssrc" "$repo/pgbin"
  export GOWORK=off GOTOOLCHAIN=local GOENV=off GOPROXY=off GOSUMDB=off GOFLAGS='-mod=readonly -buildvcs=false' CGO_ENABLED=0
  export LOADTEST_SRC=$repo LOADTEST_DISPATCH_SRC=$repo LOADTEST_ROOT=$repo/stack LOADTEST_PG_BINDIR=$repo/pgbin
  if [ "${2:-}" = old-dispatch-src ]; then
    dispatch_src=$repo-dispatch
    mkdir -p "$dispatch_src/packages/envoy/cmd/$old" "$dispatch_src/packages/envoy/internal/dispatch/store/migrations"
    printf 'module example.invalid/old\n\ngo 1.21\n' >"$dispatch_src/packages/envoy/go.mod"
    printf 'package main\n\ntype subcommand struct {\n\tname string\n\trun  func()\n}\n\nvar subcommands = []subcommand{\n\t{"migrate", nil},\n}\n\nfunc main() { _ = subcommands }\n' \
      >"$dispatch_src/packages/envoy/cmd/$old/subcommands.go"
    : >"$dispatch_src/packages/envoy/internal/dispatch/store/migrations/0001_first.up.sql"
    export LOADTEST_DISPATCH_SRC=$dispatch_src
  fi
  unset LOADTEST_DISPATCH_COMMIT
  unset LOADTEST_DISPATCH_ENV LOADTEST_PG_DIRECT LOADTEST_ENVOY_RTT LOADTEST_SERVER_CPUS LOADTEST_DIE_FILE
  unset LOADTEST_PG_PORT LOADTEST_PROXY_PORT LOADTEST_PROXY_STATS_PORT LOADTEST_NATS_PORT LOADTEST_NATS_MONITOR_PORT
  unset LOADTEST_LISTENER_PORT LOADTEST_DISPATCH_PORT LOADTEST_PPROF_PORT LOADTEST_METRICS_PORT LOADTEST_ENVOY_PROXY_PORT
  export LOADTEST_PORT_RANGE_FILE=$repo/ephemeral-ports
  printf '32768 60999\n' >"$LOADTEST_PORT_RANGE_FILE"
  case $layout in
    nested)
      cat >"$repo/packages/envoy/go.mod" <<'EOF'
module github.com/sjawhar/envoy

go 1.21

require (
	github.com/nats-io/nats-server/v2 v2.15.4
)

replace github.com/nats-io/nats-server/v2 => ../../natssrc
EOF
      ;;
    root)
      cat >"$repo/go.mod" <<'EOF'
module github.com/cybermonklabs/legion

go 1.21

require github.com/nats-io/nats-server/v2 v2.15.4

replace github.com/nats-io/nats-server/v2 => ./natssrc
EOF
      ;;
    *) fail "unknown NATS fixture layout: $layout" ;;
  esac
  printf 'module github.com/nats-io/nats-server/v2\n\ngo 1.21\n' >"$repo/natssrc/go.mod"
  cat >"$repo/natssrc/main.go" <<'EOF'
package main

func main() { println("fixture nats-server v2.15.4") }
EOF
  local package
  for package in cmd/dispatchd cmd/dispatch-seed cmd/listener cmd/dev-oidc-issuer internal/testnats/cmd/fixturebuckets loadtest; do
    mkdir -p "$repo/packages/envoy/$package"
    printf 'package main\n\nfunc main() {}\n' >"$repo/packages/envoy/$package/main.go"
  done
  printf 'package main\n\nvar subcommands = []string{}\n' >"$repo/packages/envoy/cmd/dispatchd/subcommands.go"
  : >"$repo/packages/envoy/internal/dispatch/store/migrations/0001_first.up.sql"
  printf '#!/usr/bin/env bash\nprintf "postgres (PostgreSQL) 18.6\\n"\n' >"$repo/pgbin/postgres"
  chmod +x "$repo/pgbin/postgres"
  source "$here/stack.sh"
  check_pg_bindir() { :; }
  build_commit() { printf 'fixture\n'; }
  build_dirty() { printf 'true\n'; }
  mkdir -p "$PGDATA"
  printf '18\n' >"$PGDATA/PG_VERSION"
  local module_file checksum
  module_file=$(GOWORK=off "$real_go" -C "$ENVOY_SRC" env GOMOD)
  checksum=$(sha256sum <"$module_file")
  cmd_setup
  [[ $("$BIN/nats-server" --version 2>&1) == 'fixture nats-server v2.15.4' ]] ||
    fail "$layout setup did not build the NATS version its module selects"
  [[ $(sha256sum <"$module_file") == "$checksum" ]] || fail "$layout setup changed module metadata"
  [ -z "$dispatch_src" ] || jq -e --arg src "$dispatch_src/packages/envoy" '.dispatch_src == $src and .migrate_step == true' "$BIN/envoy-dispatch.json" >/dev/null ||
    fail "$layout setup did not build Dispatch from the server package of $dispatch_src: $(<"$BIN/envoy-dispatch.json")"
)

case_replay_reuse() (
  rig replay-reuse
  local record=$BIN/envoy-dispatch.json dbs=$ROOT/dbs key template prepared fixture_migration fixture_ledger answer command
  cp -- "$fixtures/build-record-migrate-step.json" "$record"
  identify_record
  key=$(jq -r '.dispatch_binary_sha256[:16]' "$record")
  template=dispatch_replay_$key prepared=$REPLAY_DIR/prepared/$key.json
  fixture_migration=$(jq -r .newest_migration "$record")
  fixture_ledger=$(jq -c .migrations "$record")
  mkdir -p -- "$dbs" "$REPLAY_DIR"
  cp -p -- "$BIN/envoy-dispatch" "$BIN/nats-server"
  cp -p -- "$BIN/envoy-dispatch" "$BIN/envoy-listener"
  printf '{"migration":114,"seed_dump_sha256":"fake-dump","check_passed":true}\n' >"$REPLAY_DIR/seed-restored.json"
  sql() {
    local name
    case "$2" in
      "select count(*) from pg_database where datname = "*)
        name=${2#*"'"}
        name=${name%"'"}
        if [ -f "$dbs/$name" ]; then echo 1; else echo 0; fi
        ;;
      'select max(version)'*) printf '%s\n' "$fixture_migration" ;;
      'select coalesce(json_agg(version order by version)'*) printf '%s\n' "$fixture_ledger" ;;
      'select to_regclass'*) echo f ;;
      'drop database if exists '*) rm -f -- "$dbs/${2##* }" ;;
      'create database '*' template '*)
        name=${2#create database }
        cp -- "$dbs/${2##* }" "$dbs/${name%% *}"
        ;;
      'vacuum analyze') : ;;
      "insert into people (email) values ('person-seed')"* | 'do $$ begin'*) : ;;
      *) fail "unexpected SQL: $*" ;;
    esac
  }
  # shellcheck disable=SC2034 # The replay commands read QUIET_SECONDS.
  wait_quiet() { QUIET_SECONDS=0; }
  start_listener() { :; }
  start_nats() { :; }
  loadgen() {
    [[ $* == 'replay-checksum -db dispatch' ]] || fail "unexpected loadgen: $*"
    printf '{"md5":"old-pair"}\n'
  }

  : >"$dbs/$REPLAY_SEED_DB"
  local full_ledger=$fixture_ledger
  fixture_ledger='[114]'
  if (cmd_replay_prepare) 2>"$ROOT/notes"; then fail 'replay-prepare skipped the ledger of the restored seed'; fi
  { grep -qF "$REPLAY_SEED_DB" "$ROOT/notes" && grep -qF 20261101182501 "$ROOT/notes"; } ||
    fail "replay-prepare's refusal does not name the restored seed and the creator it lacks: $(<"$ROOT/notes")"
  expect_trace ''
  fixture_ledger=$full_ledger
  cmd_replay_prepare
  jq -e --argjson v "$fixture_migration" '.seed_dump_sha256 == "fake-dump" and .migration_before == $v' "$prepared" >/dev/null ||
    fail "replay-prepare did not record the seed at the migration its database holds: $(<"$prepared")"
  grep -qx launch "$trace" || fail 'replay-prepare recorded a template without starting the build under test'

  : >"$trace"
  cmd_replay_prepare
  expect_trace ''
  fixture_ledger='[114]'
  if (cmd_replay_prepare) 2>"$ROOT/notes"; then fail 'cached replay-prepare skipped the actual template ledger'; fi
  expect_trace ''
  if (cmd_reset_replay) 2>"$ROOT/notes"; then fail 'reset --replay skipped the actual template ledger'; fi
  expect_trace ''
  fixture_ledger=$full_ledger

  fixture_migration=99999999999999
  if (cmd_replay_prepare) 2>"$ROOT/notes"; then fail 'replay-prepare took a build older than the seed database'; fi
  grep -qF "older than the replay seed's 99999999999999" "$ROOT/notes" ||
    fail "the refusal does not name the migration the seed database holds: $(<"$ROOT/notes")"

  printf '\n' >>"$BIN/envoy-dispatch"
  json_set "$record" '.dispatch_commit = "old" | .migrations = [1,114] | .newest_migration = 114 | .migrate_step = false'
  identify_record
  key=$(jq -r '.dispatch_binary_sha256[:16]' "$record")
  template=dispatch_replay_$key prepared=$REPLAY_DIR/prepared/$key.json
  fixture_migration=114 fixture_ledger='[1,114]'
  : >"$trace"
  cmd_replay_prepare
  grep -qx launch "$trace" || fail 'an old build did not prepare its own old replay seed'
  jq -e '.migration_before == 114 and .migration_after == 114' "$prepared" >/dev/null ||
    fail "the old replay pair did not stay at migration 114: $(<"$prepared")"
  : >"$trace"
  cmd_replay_prepare
  expect_trace ''
  cmd_reset_replay
  grep -qx launch "$trace" || fail 'an old build did not start from its old replay template'
  jq -e --arg template "$template" '.template == $template and .migration == 114' "$REPLAY_DIR/last-reset.json" >/dev/null ||
    fail "the old replay reset did not record its template: $(<"$REPLAY_DIR/last-reset.json")"

  : >"$trace"
  for fixture_ledger in '[]' unreadable; do
    for command in cmd_replay_prepare cmd_reset_replay; do
      if ("$command") 2>"$ROOT/notes"; then fail "$command took an old template whose ledger is $fixture_ledger"; fi
      expect_trace ''
    done
  done
  fixture_ledger='[1,114]'
  for answer in '[]' null '["114x"]'; do
    json_set "$record" ".migrations = $answer"
    for command in cmd_replay_prepare cmd_reset_replay; do
      if ("$command") 2>"$ROOT/notes"; then fail "$command took a build record whose migrations are $answer"; fi
      expect_trace ''
    done
  done
  json_set "$record" '.migrations = [1,114] | del(.newest_migration)'
  for command in cmd_replay_prepare cmd_reset_replay; do
    if ("$command") 2>"$ROOT/notes"; then fail "$command took a build record without newest_migration"; fi
    [[ $(<"$ROOT/notes") == *"$record"*'stack.sh setup'* ]] ||
      fail "$command does not name the build record without newest_migration and stack.sh setup: $(<"$ROOT/notes")"
    expect_trace ''
  done
  json_set "$record" '.newest_migration = 114'
  printf '\n' >>"$BIN/envoy-dispatch"
  for command in cmd_replay_prepare cmd_reset_replay; do
    if ("$command") 2>"$ROOT/notes"; then fail "$command took the build record of another executable"; fi
    grep -qF 'stack.sh setup' "$ROOT/notes" || fail "$command does not say how to replace a stale build record: $(<"$ROOT/notes")"
    expect_trace ''
  done
  for answer in '{}' null; do
    printf '%s\n' "$answer" >"$record"
    for command in cmd_replay_prepare cmd_reset_replay; do
      if ("$command") 2>"$ROOT/notes"; then fail "$command took the build record $answer"; fi
      grep -qF 'stack.sh setup' "$ROOT/notes" || fail "$command does not say why it refused the build record $answer: $(<"$ROOT/notes")"
      expect_trace ''
    done
  done

)

case_seed_reuse() (
  rig seed-reuse
  mkdir -p -- "$ROOT/migrations/20261101182501_directory.up.sql"
  [[ -z $(build_migration_versions "$ROOT/migrations") ]] || fail 'migration reader accepted a directory or an unmatched glob'
  : >"$ROOT/migrations/0114_old.up.sql"
  [[ $(build_migration_versions "$ROOT/migrations") == 114 ]] || fail 'migration reader did not read the real migration file'
  printf -- '-- pgmigrate:covers 0113_older.up.sql sha256:00 applied sha256:00\n' >"$ROOT/migrations/20261225000000_baseline.up.sql"
  [[ $(build_migration_versions "$ROOT/migrations") == $'113\n114\n20261225000000' ]] || fail 'migration reader left out the version that a baseline covers'
  rm -- "$ROOT/migrations/20261225000000_baseline.up.sql"
  local record=$fixtures/build-record-migrate-step.json versions creator answer command
  versions='[114,20261101182501,20261109120100,20261117100016,20261124011834,20261201082431,20261203101734,20261204124952,20261205103102,20261206010102,20261206095644,20261225111033]'
  jq --argjson versions "$versions" '.migrations = $versions | .newest_migration = 20261225111033' "$record" >"$BIN/envoy-dispatch.json"
  identify_record
  printf '%s\n' "$versions" >"$ROOT/ledger.json"
  printf '{"migration":20261225111033}\n' >"$SEED_META"
  printf '1\n' >"$ROOT/presence"
  stop_one() { printf 'stop %s\n' "$1" >>"$trace"; }
  start_nats() { printf 'nats\n' >>"$trace"; }
  start_listener() { printf 'listener\n' >>"$trace"; }
  start_dispatch() { printf 'dispatch\n' >>"$trace"; }
  install_commit_trigger() { printf 'trigger %s\n' "$1" >>"$trace"; }
  sql() {
    case "$2" in
      "select count(*) from pg_database where datname = 'dispatch_seed'")
        if [[ $(<"$ROOT/presence") == error ]]; then return 1; fi
        cat -- "$ROOT/presence"
        ;;
      'select coalesce(json_agg(version order by version)'*)
        [[ $1 == dispatch_seed ]] || fail "ordinary guard read $1 instead of dispatch_seed"
        if [[ $(<"$ROOT/ledger.json") == error ]]; then return 1; fi
        cat -- "$ROOT/ledger.json"
        ;;
      'select count(*) from events') echo 8000 ;;
      'drop database '* | 'create database '*) printf '%s\n' "$2" >>"$trace" ;;
      *) fail "unexpected SQL: $*" ;;
    esac
  }
  loadgen() { printf 'loadgen %s\n' "$1" >>"$trace"; }
  for answer in error '' unreadable 2 $'0\n1'; do
    printf '%s\n' "$answer" >"$ROOT/presence"
    for command in cmd_seed cmd_reset; do
      if ("$command") 2>"$ROOT/notes"; then fail "$command ran although the template lookup answered '$answer'"; fi
      expect_trace ''
      ! grep -qF 'no template database' "$ROOT/notes" || fail "$command read the template lookup '$answer' as an absent template"
    done
  done
  printf '0\n' >"$ROOT/presence"
  if (cmd_reset) 2>"$ROOT/notes"; then fail 'reset accepted an explicitly absent template'; fi
  grep -qF 'no template database dispatch_seed' "$ROOT/notes" || fail 'explicit absence did not identify the missing template'
  expect_trace ''
  printf '1\n' >"$ROOT/presence"
  printf '[114,20261225111033]\n' >"$ROOT/ledger.json"
  if (cmd_seed) 2>"$ROOT/notes"; then fail 'seed reused a template missing a creator'; fi
  expect_trace ''
  printf '%s\n' "$versions" >"$ROOT/ledger.json"
  for creator in "${retired_fill_creators[@]}"; do
    jq --argjson creator "$creator" 'map(select(. != $creator))' <<<"$versions" >"$ROOT/ledger.json"
    if (cmd_reset) 2>"$ROOT/notes"; then fail "reset accepted missing creator $creator below the ledger maximum"; fi
    grep -qF "$creator" "$ROOT/notes" && grep -qi 'seed again' "$ROOT/notes" ||
      fail 'reset refusal did not identify the creator and advise seeding again'
    expect_trace ''
  done
  printf '%s\n' "$versions" >"$ROOT/ledger.json"
  cmd_reset
  expect_trace $'stop dispatch\nstop listener\ndrop database if exists dispatch\ncreate database dispatch template dispatch_seed\ntrigger dispatch\nstop nats\nnats\nlistener\ndispatch'
  : >"$trace"
  cmd_seed
  expect_trace 'trigger dispatch_seed'
  json_set "$SEED_META" '.corpus = "issue-lists"'
  : >"$trace"
  cmd_seed --corpus issue-lists
  expect_trace 'trigger dispatch_seed'
  : >"$trace"
  if (cmd_seed --corpus dispatch-seed) 2>"$ROOT/notes"; then fail 'seed reused a template of another corpus'; fi
  grep -qF -- '--force --corpus dispatch-seed' "$ROOT/notes" || fail 'the refusal of another corpus did not say how to seed it'
  expect_trace ''
  printf '[114,20261225111033]\n' >"$ROOT/ledger.json"
  if (cmd_seed --corpus issue-lists) 2>"$ROOT/notes"; then fail 'seed reused a template of the same corpus missing a creator'; fi
  expect_trace ''
  : >"$trace"
  printf '[]\n' >"$ROOT/ledger.json"
  if (cmd_reset) 2>"$ROOT/notes"; then fail 'reset accepted an empty template ledger'; fi
  expect_trace ''
  printf 'error\n' >"$ROOT/ledger.json"
  if (cmd_reset) 2>"$ROOT/notes"; then fail 'reset accepted a failed ledger read'; fi
  expect_trace ''
  printf '\n' >"$ROOT/ledger.json"
  if (cmd_reset) 2>"$ROOT/notes"; then fail 'reset accepted an empty ledger response'; fi
  for malformed in null '{}' '[null]' '[-1]' '[1.5]' '[114] [20261225111033]'; do
    printf '%s\n' "$malformed" >"$ROOT/ledger.json"
    if (cmd_reset) 2>"$ROOT/notes"; then fail "reset accepted malformed ledger $malformed"; fi
    expect_trace ''
  done
  expect_trace ''
  printf '%s\n' "$versions" >"$ROOT/ledger.json"
  jq 'del(.migrations)' "$BIN/envoy-dispatch.json" >"$ROOT/highest.json"
  cp -- "$ROOT/highest.json" "$BIN/envoy-dispatch.json"
  git() {
    [[ $* == *'ls-tree --name-only '* ]] || fail "unexpected git: $*"
    printf '%s\n' 0114_old.up.sql 20261101182501_document_search_backfill.up.sql 20261225111033_new.up.sql
  }
  cmd_reset
  grep -qx dispatch "$trace" || fail 'highest-only build record did not use its own commit migrations'
  : >"$trace"
  printf '[114,20261225111033]\n' >"$ROOT/ledger.json"
  if (cmd_reset) 2>"$ROOT/notes"; then fail 'highest-only build record hid a missing creator'; fi
  expect_trace ''
  : >"$trace"
  printf '{"dispatch_commit":"old","newest_migration":114,"migrations":[1,114]}\n' >"$BIN/envoy-dispatch.json"
  printf '[1,114]\n' >"$ROOT/ledger.json"
  cmd_reset
  grep -qx 'dispatch' "$trace" || fail 'matching old build and seed did not start'
  : >"$trace"
  cmd_seed
  expect_trace 'trigger dispatch_seed'

  identify_record
  : >"$trace"
  cmd_reset
  grep -qx dispatch "$trace" || fail 'matching identified old build and seed did not start'
  : >"$trace"
  printf '\n' >>"$BIN/envoy-dispatch"
  for command in cmd_reset cmd_seed; do
    if ("$command") 2>"$ROOT/notes"; then fail "$command accepted a replaced binary with its old record"; fi
    grep -qF 'stack.sh setup' "$ROOT/notes" || fail 'stale-record refusal did not name stack.sh setup'
    expect_trace ''
  done
  identify_record
  cmd_reset
  grep -qx dispatch "$trace" || fail 'matching replacement binary and record did not start'
  : >"$trace"
  for answer in null '""' '"not-a-sha256"' '"0123456789abcdef"' 123; do
    json_set "$BIN/envoy-dispatch.json" ".dispatch_binary_sha256 = $answer"
    if (cmd_reset) 2>"$ROOT/notes"; then fail "reset accepted malformed present digest $answer"; fi
    grep -qF 'stack.sh setup' "$ROOT/notes" || fail 'malformed-digest refusal did not name stack.sh setup'
    expect_trace ''
  done

  rm -f -- "$BIN/envoy-dispatch.json"
  mkdir -p -- "$ROOT/checkout/packages/envoy/internal/dispatch/store"
  ln -s -- "$ROOT/migrations" "$ROOT/checkout/packages/envoy/internal/dispatch/store/migrations"
  # shellcheck disable=SC2034 # stack_build_migration_versions reads DISPATCH_SRC.
  DISPATCH_SRC=$ROOT/checkout
  cmd_reset
  grep -qx dispatch "$trace" || fail 'no-record reset did not use the Dispatch checkout migrations'
)

case_seed_boot_deadline() (
  rig seed-boot-deadline
  launch_dispatch() { printf 'deadline %s\n' "$6" >>"$trace"; }
  unset LOADTEST_DISPATCH_HEALTHZ_SECONDS
  seed_step start-dispatch
  export LOADTEST_DISPATCH_HEALTHZ_SECONDS=1800
  seed_step start-dispatch
  seed_step start-dispatch 7200
  expect_trace $'deadline 120\ndeadline 1800\ndeadline 7200'
)

case_start_dispatch() (
  rig start-dispatch
  json_set "$STACK" '.dispatch_db = "dispatch_kept"'
  printf '{"dispatch_commit":"new","migrations":[114,20261206095644]}\n' >"$BIN/envoy-dispatch.json"
  local kept_ledger='[114,20261206095644]'
  running() { [ "$1" = postgres ]; }
  start_dispatch() { printf 'start %s\n' "$3" >>"$trace"; }
  sql() {
    case "$1 $2" in
      "postgres select count(*) from pg_database where datname = 'dispatch_kept'") echo 1 ;;
      'dispatch_kept select coalesce(json_agg(version order by version)'*) printf '%s\n' "$kept_ledger" ;;
      *) fail "unexpected SQL: $*" ;;
    esac
  }
  cmd_start_dispatch
  expect_trace 'start dispatch_kept'
  json_set "$STACK" '.dispatch_log = $log' --arg log "$ROOT/dispatch.log"
  pid_of() { echo 41; }
  stop_one() { printf 'stop %s\n' "$1" >>"$trace"; }
  launch_dispatch() { printf 'launch %s %s\n' "${4##*/}" "$5" >>"$trace"; }
  : >"$trace"
  cmd_restart_dispatch 2>"$ROOT/notes"
  expect_trace $'stop dispatch\nlaunch envoy-dispatch dispatch_kept'
  : >"$trace"
  kept_ledger='[114]'
  if (cmd_start_dispatch) 2>"$ROOT/notes"; then fail 'start-dispatch started a build on a database that lacks a creator the build holds'; fi
  grep -qF 20261206095644 "$ROOT/notes" || fail 'the start-dispatch refusal did not name the missing creator'
  expect_trace ''
  if (cmd_restart_dispatch) 2>"$ROOT/notes"; then fail 'restart-dispatch started a build on a database that lacks a creator the build holds'; fi
  grep -qF 20261206095644 "$ROOT/notes" || fail 'the restart-dispatch refusal did not name the missing creator'
  expect_trace ''
  json_set "$STACK" '.dispatch_binary = "/elsewhere/older-dispatch"'
  cmd_restart_dispatch 2>"$ROOT/notes"
  expect_trace $'stop dispatch\nlaunch older-dispatch dispatch_kept'
)

case_postgres_locks() (
  rig postgres-locks
  # shellcheck source=loadtest/stack.sh
  source "$here/stack.sh"
  local limit command up=false
  running() { [ "$1" = postgres ] && "$up"; }
  spawn() {
    local word
    up=true limit=64
    for word in "$@"; do [[ $word != max_locks_per_transaction=* ]] || limit=${word#*=}; done
  }
  check_port() { :; }
  check_cluster_locale() { :; }
  pid_of() { echo 123; }
  sql() {
    case "$2" in
      'show shared_preload_libraries') echo pg_textsearch ;;
      'show pg_textsearch.compress_segments') echo off ;;
      'show log_parameter_max_length') echo 0 ;;
      'show max_locks_per_transaction') echo "$limit" ;;
      'select 1') ;;
      *) fail "unexpected SQL: $*" ;;
    esac
  }
  mkdir -p -- "$PGDATA"
  touch -- "$PGDATA/postgresql.conf"
  start_postgres 0
  [ "$limit" = 64 ] || fail "Postgres started at $limit locks with no lock limit given, not at 64"
  start_postgres 0
  up=false
  start_postgres 0 256
  if (start_postgres 0) 2>"$ROOT/notes"; then fail 'start took a Postgres that still ran with the lock limit of a seed'; fi
  grep -qF "max_locks_per_transaction '256', not 64" "$ROOT/notes" || fail 'the refusal did not name both lock limits'
  start_postgres 0 256
  printf '{"schema":1,"seed":{"migration":1}}\n' >"$ROOT/replay.json"
  printf '#!/usr/bin/env bash\n' >"$BIN/loadgen"
  chmod +x -- "$BIN/loadgen"
  stack_set ".dispatch_log = \"$LOGS/dispatch.log\""
  export LOADTEST_REPLAY_ISSUE=LT-1
  for command in cmd_seed cmd_reset 'cmd_reset --replay' cmd_start_dispatch cmd_restart_dispatch \
    'cmd_restart_dispatch cold-restart' 'cmd_pg_statements table' cmd_replay_prepare "cmd_replay_get --manifest $ROOT/replay.json" \
    "cmd_replay_seed --bundle $ROOT" 'cmd_loadgen run'; do
    # shellcheck disable=SC2086 # One word for each argument of the command.
    if ($command) 2>"$ROOT/notes"; then fail "$command took a Postgres that still ran with the lock limit of a seed"; fi
    grep -qF "max_locks_per_transaction '256', not 64" "$ROOT/notes" || fail "$command did not refuse a Postgres at 256 locks: $(<"$ROOT/notes")"
  done
)

case_pg_statements() (
  rig pg-statements
  local command
  sql() { printf 'sql %s\n' "$1" >>"$trace"; }
  psql_db() { printf 'psql %s\n' "$1" >>"$trace"; }
  running() { return 1; }
  : >"$trace"
  for command in create reset table; do
    if (cmd_pg_statements "$command") 2>"$ROOT/notes"; then fail "pg-statements $command ran without the stack's Postgres"; fi
    grep -qF 'stack.sh start first' "$ROOT/notes" || fail "the pg-statements $command refusal did not name stack.sh start"
  done
  expect_trace ''
  running() { [ "$1" = postgres ]; }
  for command in create reset table; do cmd_pg_statements "$command"; done
  expect_trace $'sql dispatch\nsql dispatch\npsql dispatch'
)

case_seed_record() (
  rig seed-record
  local record=$BIN/envoy-dispatch.json damage seeded
  local -A reason=(
    [migrations-object]='cannot read the migrations in'
    [migration-zero]='cannot read the migrations in'
    [two-objects]='cannot read the Dispatch build record'
  )
  printf '#!/usr/bin/env bash\necho "postgres (PostgreSQL) 18.6"\n' >"$PGBIN/postgres"
  chmod +x -- "$PGBIN/postgres"
  running() { [ "$1" = postgres ]; }
  stop_one() {
    [ "$1" != postgres ] || printf 'stop postgres\n' >>"$trace"
    set_pid "$1" 0
  }
  jq() {
    if [ -f "$ROOT/disk-full" ] && [ -f /dev/stdout ]; then return 2; fi
    command jq "$@"
  }
  local checkpoints=taken refused_starts=0
  start_postgres() {
    printf 'postgres at %s locks\n' "${2:-the default}" >>"$trace"
    [ -n "${2:-}" ] || ((refused_starts-- <= 0)) || exit 1
  }
  start_dispatch() { :; }
  build_commit() { echo checkout; }
  build_dirty() { echo false; }
  local broken=none
  loadgen() {
    [ "${2:-}" != -h ] || return 0
    printf 'loadgen %s\n' "$1" >>"$trace"
    if [ "$broken:$1" = disk:seed-refs ]; then
      : >"$ROOT/disk-full"
      return 1
    fi
    [ "$1" != "$broken" ]
  }
  sql() {
    case "$2" in
      'select count(*) from pg_database'*) echo 0 ;;
      'select max(version)'*) echo 2 ;;
      'select coalesce(json_agg'*) echo '[1,2]' ;;
      'select json_build_object('*) echo '{}' ;;
      checkpoint)
        printf 'checkpoint\n' >>"$trace"
        [ "$checkpoints" = taken ]
        ;;
      'drop database '* | 'create database '* | 'alter database '*) printf '%s\n' "$2" >>"$trace" ;;
      *) fail "unexpected SQL: $*" ;;
    esac
  }
  cp -- "$fixtures/build-record-migrate-step.json" "$record"
  identify_record
  cmd_seed
  seeded=$'drop database if exists dispatch\ndrop database if exists dispatch_seed\ncreate database dispatch\nloadgen seed\nloadgen seed-refs\nloadgen seed-finish\nalter database dispatch rename to dispatch_seed'
  expect_trace "$seeded"

  unset LOADTEST_ISSUE_LIST_PROFILE
  local raised lowered written status
  raised=$'drop database if exists dispatch\ndrop database if exists dispatch_seed\ncheckpoint\nstop postgres\npostgres at 256 locks\ncreate database dispatch\nloadgen seed-issue-lists\nloadgen seed\nloadgen seed-refs'
  written=$'\nloadgen seed-tokens\nloadgen seed-finish'
  lowered=$'\ncheckpoint\nstop postgres\npostgres at the default locks'
  : >"$trace"
  cmd_seed --corpus issue-lists
  expect_trace "$raised$written$lowered"$'\nalter database dispatch rename to dispatch_seed'

  failed_seed() {
    : >"$trace"
    set +e
    (set -e; cmd_seed --corpus issue-lists) 2>"${2:-$ROOT/notes}"
    status=$?
    set -e
    [ "$status" -ne 0 ] || fail "seed passed although $1 failed"
  }
  broken=seed-refs
  for checkpoints in taken refused; do
    failed_seed "loadgen seed-refs, with its checkpoints $checkpoints,"
    expect_trace "$raised$lowered"
  done
  failed_seed 'loadgen seed-refs, with a standard error that takes nothing,' /dev/full
  expect_trace "$raised$lowered"
  broken=disk checkpoints=taken
  failed_seed 'loadgen seed-refs, on a disk that it filled,'
  expect_trace "$raised"$'\ncheckpoint\nstop postgres'
  grep -qF 'Dispatch did not stop cleanly' "$ROOT/notes" || fail 'a seed on a full disk did not say that it could not record the stop of Dispatch'
  command jq -e '.ports.postgres == 10001' "$STACK" >/dev/null || fail 'a full disk cost the stack its record of the ports'
  rm -- "$ROOT/disk-full"
  broken=none refused_starts=1
  failed_seed 'the last start of Postgres'
  expect_trace "$raised$written$lowered$lowered"
  refused_starts=0

  jq '.dispatch_binary_sha256 = "0"' "$record" >"$ROOT/another-binary.json"
  printf 'unreadable\n' >"$ROOT/unreadable.json"
  printf '{}\n' >"$ROOT/empty-object.json"
  printf 'null\n' >"$ROOT/null.json"
  jq '.dispatch_binary_sha256 = "unrecorded"' "$record" >"$ROOT/unrecorded.json"
  printf '%s\n' '{"migrations":[]}' >"$ROOT/no-migrations.json"
  jq '.migrations = {"v": 1}' "$record" >"$ROOT/migrations-object.json"
  jq '.migrations = [0]' "$record" >"$ROOT/migration-zero.json"
  jq 'del(.dispatch_binary_sha256)' "$record" >"$ROOT/no-digest.json"
  cat -- "$ROOT/no-digest.json" "$ROOT/no-digest.json" >"$ROOT/two-objects.json"
  cp -- "$ROOT/no-digest.json" "$record"
  : >"$trace"
  cmd_seed
  expect_trace "$seeded"

  # shellcheck disable=SC2034 # stack_build_migration_versions reads DISPATCH_SRC.
  DISPATCH_SRC=$ROOT/checkout
  mkdir -p -- "$DISPATCH_SRC/packages/envoy/internal/dispatch/store/migrations"
  : >"$DISPATCH_SRC/packages/envoy/internal/dispatch/store/migrations/0001_first.up.sql"
  for damage in another-binary unreadable absent empty-object null unrecorded no-migrations "${!reason[@]}"; do
    rm -f -- "$record"
    [ "$damage" = absent ] || cp -- "$ROOT/$damage.json" "$record"
    : >"$trace"
    if (cmd_seed) 2>"$ROOT/notes"; then fail "seed took a build whose record is $damage"; fi
    [[ $(<"$ROOT/notes") == *"${reason[$damage]-}"*'stack.sh setup'* ]] ||
      fail "the refusal of a build whose record is $damage does not say '${reason[$damage]-}' and stack.sh setup: $(<"$ROOT/notes")"
    expect_trace ''
  done
)

case_corpus_options() (
  rig corpus-options
  cp -- "$fixtures/build-record-migrate-step.json" "$BIN/envoy-dispatch.json"
  json_set "$BIN/envoy-dispatch.json" '.migrations = [1,2] | .newest_migration = 2'
  identify_record
  printf '#!/usr/bin/env bash\necho "postgres (PostgreSQL) 18.6"\n' >"$PGBIN/postgres"
  cat >"$PGBIN/pg_dump" <<'BASH'
#!/usr/bin/env bash
set -euo pipefail
if [ "${1:-}" = --version ]; then echo 'pg_dump (PostgreSQL) 18.6'; exit 0; fi
target=''
while [ $# -gt 0 ]; do
  if [ "$1" = -f ]; then target=$2; shift; fi
  shift
done
mkdir -- "$target"
printf 'corpus\n' >"$target/toc.dat"
BASH
  cat >"$PGBIN/pg_restore" <<'BASH'
#!/usr/bin/env bash
set -euo pipefail
if [ "${1:-}" = --version ]; then echo 'pg_restore (PostgreSQL) 18.6'; exit 0; fi
root=$(dirname -- "$(dirname -- "$0")")
cp -- "${*: -1}/toc.dat" "$root/restored-corpus"
BASH
  chmod +x -- "$PGBIN/postgres" "$PGBIN/pg_dump" "$PGBIN/pg_restore"
  running() { [ "$1" = postgres ]; }
  start_postgres() { :; }
  stop_one() { printf 'stop %s\n' "$1" >>"$trace"; }
  start_dispatch() { :; }
  loadgen() {
    case ${2:-} in
      -h) printf '  -issues n\n'; [[ $mode == *-old-loadgen ]] || printf '  -plan-only\n' ;;
      -plan-only) [[ " $* " != *' 400000 '* && " $* " != *' nosuch '* ]] || { echo "loadgen refuses $*" >&2; return 1; } ;;
    esac
  }
  build_commit() { echo checkout; }
  build_dirty() { echo false; }
  dispatch_seed_tree() { printf '%s\n' "$ROOT/corpus-tree"; }
  run_dispatch_seed() { :; }
  install_commit_trigger() { printf 'trigger %s\n' "$1" >>"$trace"; }
  local presence=1
  sql() {
    case "$2" in
      'select count(*) from pg_database'*) printf '%s\n' "$presence" ;;
      'select max(version)'*) echo 2 ;;
      'select coalesce(json_agg'*) echo '[1,2]' ;;
      'select json_build_object('*) echo '{}' ;;
      'select count(*) from events') echo 8000 ;;
      checkpoint) ;;
      'drop database '* | 'create database '* | 'alter database '*) printf '%s\n' "$2" >>"$trace" ;;
      *) fail "unexpected SQL: $*" ;;
    esac
  }
  local mode complaint occupied saved status meta
  local scale_meta='{"corpus":"issue-list-scale","migration":2,"counts":{"issues":600}}'
  for mode in wrong-corpus scale-polls scale-asks scale-min-events scale-profile scale-too-many lists-profile-unknown \
    scale-old-loadgen lists-profile-old-loadgen \
    kept-scale-polls kept-scale-asks kept-scale-min-events kept-scale-profile kept-scale-other-size both boot-zero boot-large input-missing input-file input-no-toc input-no-sidecar \
    input-invalid-json input-empty-json input-trailing-slash output-missing-parent output-file-parent output-unwritable-parent \
    output-trailing-slash output-path output-json output-booted output-booted-json \
    output-path-link output-json-link output-booted-link output-booted-json-link output-seeded output-seeded-no-meta; do
    unset LOADTEST_CORPUS_DUMP_IN LOADTEST_CORPUS_DUMP_OUT LOADTEST_CORPUS_BOOT_SECONDS LOADTEST_ISSUE_LIST_PROFILE
    export LOADTEST_ISSUE_LIST_ISSUES=600
    local -a args=(--force --corpus dispatch-seed)
    complaint='' occupied='' saved='' meta='{"corpus":"dispatch-seed","migration":2}'
    [[ $mode != kept-scale-* ]] || meta=$scale_meta args=()
    printf '%s\n' "$meta" >"$SEED_META"
    printf 'kept seed\n' >"$ROOT/seed.json"
    case $mode in
      wrong-corpus)
        export LOADTEST_CORPUS_DUMP_OUT=$ROOT/corpus-dump
        args=(--force)
        complaint=--corpus
        ;;
      scale-polls)
        args=(--force --corpus issue-list-scale --polls)
        complaint=--polls
        ;;
      scale-asks)
        printf '{}\n' >"$ROOT/asks.json"
        args=(--force --corpus issue-list-scale --asks-census "$ROOT/asks.json")
        complaint=--asks-census
        ;;
      scale-min-events)
        args=(--force --corpus issue-list-scale --min-events 13000)
        complaint=--min-events
        ;;
      scale-profile)
        export LOADTEST_ISSUE_LIST_PROFILE=tenfold
        args=(--force --corpus issue-list-scale)
        complaint=LOADTEST_ISSUE_LIST_PROFILE
        ;;
      scale-too-many)
        export LOADTEST_ISSUE_LIST_ISSUES=400000
        args=(--force --corpus issue-list-scale)
        complaint=400000
        ;;
      lists-profile-unknown)
        export LOADTEST_ISSUE_LIST_PROFILE=nosuch
        args=(--force --corpus issue-lists)
        complaint=nosuch
        ;;
      scale-old-loadgen)
        args=(--force --corpus issue-list-scale)
        complaint=-plan-only
        ;;
      lists-profile-old-loadgen)
        export LOADTEST_ISSUE_LIST_PROFILE=tenfold
        args=(--force --corpus issue-lists)
        complaint=-plan-only
        ;;
      kept-scale-polls)
        args=(--polls)
        complaint=--polls
        ;;
      kept-scale-asks)
        printf '{}\n' >"$ROOT/asks.json"
        args=(--asks-census "$ROOT/asks.json")
        complaint=--asks-census
        ;;
      kept-scale-min-events)
        args=(--min-events 13000)
        complaint=--min-events
        ;;
      kept-scale-profile)
        export LOADTEST_ISSUE_LIST_PROFILE=tenth
        complaint=LOADTEST_ISSUE_LIST_PROFILE
        ;;
      kept-scale-other-size)
        export LOADTEST_ISSUE_LIST_ISSUES=178440
        complaint='holds 600 issues'
        ;;
      both)
        export LOADTEST_CORPUS_DUMP_IN=$ROOT/old-corpus LOADTEST_CORPUS_DUMP_OUT=$ROOT/new-corpus
        mkdir -- "$LOADTEST_CORPUS_DUMP_IN"
        printf 'kept corpus\n' >"$LOADTEST_CORPUS_DUMP_IN/toc.dat"
        printf '{}\n' >"$LOADTEST_CORPUS_DUMP_IN.json"
        occupied=$LOADTEST_CORPUS_DUMP_IN.json
        complaint=LOADTEST_CORPUS_DUMP_IN
        ;;
      boot-zero)
        export LOADTEST_CORPUS_BOOT_SECONDS=0
        complaint=LOADTEST_CORPUS_BOOT_SECONDS
        ;;
      boot-large)
        export LOADTEST_CORPUS_BOOT_SECONDS=86401
        complaint=LOADTEST_CORPUS_BOOT_SECONDS
        ;;
      input-*)
        export LOADTEST_CORPUS_DUMP_IN=$ROOT/$mode
        case $mode in
          input-missing) ;;
          input-file) printf 'not a directory\n' >"$LOADTEST_CORPUS_DUMP_IN" ;;
          *)
            mkdir -- "$LOADTEST_CORPUS_DUMP_IN"
            [ "$mode" = input-no-toc ] || printf 'kept corpus\n' >"$LOADTEST_CORPUS_DUMP_IN/toc.dat"
            ;;
        esac
        [ "$mode" != input-trailing-slash ] || export LOADTEST_CORPUS_DUMP_IN=$LOADTEST_CORPUS_DUMP_IN/
        case $mode in
          input-missing | input-file | input-no-toc | input-trailing-slash) printf '{}\n' >"$LOADTEST_CORPUS_DUMP_IN.json" ;;
          input-invalid-json) printf '{invalid\n' >"$LOADTEST_CORPUS_DUMP_IN.json" ;;
          input-empty-json) : >"$LOADTEST_CORPUS_DUMP_IN.json" ;;
        esac
        if [ -f "$LOADTEST_CORPUS_DUMP_IN.json" ]; then occupied=$LOADTEST_CORPUS_DUMP_IN.json; fi
        ;;
      output-missing-parent)
        export LOADTEST_CORPUS_DUMP_OUT=$ROOT/missing-parent/corpus
        ;;
      output-file-parent)
        printf 'not a directory\n' >"$ROOT/file-parent"
        export LOADTEST_CORPUS_DUMP_OUT=$ROOT/file-parent/corpus
        ;;
      output-unwritable-parent)
        [ "$EUID" -ne 0 ] || continue
        mkdir -- "$ROOT/unwritable-parent"
        chmod 500 -- "$ROOT/unwritable-parent"
        export LOADTEST_CORPUS_DUMP_OUT=$ROOT/unwritable-parent/corpus
        ;;
      output-trailing-slash)
        export LOADTEST_CORPUS_DUMP_OUT=$ROOT/output-trailing-slash/
        ;;
      output-seeded | output-seeded-no-meta)
        export LOADTEST_CORPUS_DUMP_OUT=$ROOT/output-seeded
        args=(--corpus dispatch-seed)
        complaint=--force
        [ "$mode" != output-seeded-no-meta ] || rm -f -- "$SEED_META"
        ;;
      output-*)
        export LOADTEST_CORPUS_DUMP_OUT=$ROOT/$mode
        occupied=$LOADTEST_CORPUS_DUMP_OUT
        case ${mode%-link} in
          output-json) occupied+=.json ;;
          output-booted) occupied+=.booted ;;
          output-booted-json) occupied+=.booted.json ;;
        esac
        if [[ $mode == *-link ]]; then
          ln -s -- "$ROOT/missing-target" "$occupied"
        elif [ "$mode" = output-path ]; then
          mkdir -- "$occupied"
          printf 'kept corpus\n' >"$occupied/toc.dat"
        else
          printf '{"kept":true}\n' >"$occupied"
        fi
        ;;
    esac
    if [ -n "$occupied" ] && [ -f "$occupied" ]; then saved=$(<"$occupied"); fi
    : >"$trace"
    status=0
    (cmd_seed "${args[@]}") 2>"$ROOT/notes" || status=$?
    [ "$mode" != output-unwritable-parent ] || chmod 700 -- "$ROOT/unwritable-parent"
    [ "$status" -ne 0 ] || fail "seed accepted $mode corpus options"
    [ -z "$complaint" ] || grep -qF -- "$complaint" "$ROOT/notes" ||
      fail "seed refused $mode without naming $complaint: $(<"$ROOT/notes")"
    expect_trace ''
    if [ "$mode" = output-seeded-no-meta ]; then
      [ ! -e "$SEED_META" ] || fail 'seed wrote metadata before refusing an existing template'
    else
      [[ -f "$SEED_META" && $(<"$SEED_META") == "$meta" ]] ||
        fail "seed changed its metadata before refusing $mode"
    fi
    [[ -f "$ROOT/seed.json" && $(<"$ROOT/seed.json") == 'kept seed' ]] ||
      fail "seed deleted its existing inputs before refusing $mode"
    if [[ $mode == *-link ]]; then
      [[ -L $occupied && ! -e $occupied && $(readlink -- "$occupied") == "$ROOT/missing-target" ]] ||
        fail "seed changed the occupied symlink before refusing $mode"
    elif [ "$mode" = output-path ]; then
      [[ -f $occupied/toc.dat && $(<"$occupied/toc.dat") == 'kept corpus' ]] ||
        fail 'seed changed the occupied output directory'
    elif [ -n "$occupied" ]; then
      [[ -f $occupied && $(<"$occupied") == "$saved" ]] || fail "seed changed the sidecar before refusing $mode"
    fi
  done

  unset LOADTEST_CORPUS_DUMP_OUT LOADTEST_CORPUS_BOOT_SECONDS LOADTEST_ISSUE_LIST_PROFILE
  printf '%s\n' "$scale_meta" >"$SEED_META"
  for LOADTEST_ISSUE_LIST_ISSUES in 600 ''; do
    : >"$trace"
    cmd_seed
    expect_trace 'trigger dispatch_seed'
  done

  export LOADTEST_CORPUS_DUMP_IN=$ROOT/valid-input
  mkdir -- "$LOADTEST_CORPUS_DUMP_IN"
  printf 'restored corpus\n' >"$LOADTEST_CORPUS_DUMP_IN/toc.dat"
  printf '{"migration":2,"after_first_boot":true}\n' >"$LOADTEST_CORPUS_DUMP_IN.json"
  cmd_seed --force --corpus dispatch-seed
  [[ $(<"$ROOT/restored-corpus") == 'restored corpus' ]] || fail 'valid input corpus was not restored'
  jq -e '.corpus == "dispatch-seed" and .corpus_dump_in == {migration:2,after_first_boot:true}' "$SEED_META" >/dev/null ||
    fail 'valid input corpus was not recorded in the completed seed'
  [[ $(<"$LOADTEST_CORPUS_DUMP_IN.json") == '{"migration":2,"after_first_boot":true}' ]] ||
    fail 'restoring changed the input sidecar'

  unset LOADTEST_CORPUS_DUMP_IN
  local output_mode
  for output_mode in force new; do
    presence=1
    local -a args=(--force --corpus dispatch-seed)
    if [ "$output_mode" = new ]; then
      presence=0
      args=(--corpus dispatch-seed)
    fi
    export LOADTEST_CORPUS_DUMP_OUT=$ROOT/valid-output-$output_mode
    cmd_seed "${args[@]}"
    [[ -f $LOADTEST_CORPUS_DUMP_OUT/toc.dat && $(<"$LOADTEST_CORPUS_DUMP_OUT/toc.dat") == corpus ]] ||
      fail "valid $output_mode output corpus was not written"
    jq -e '.migration == 2 and .after_first_boot == true' "$LOADTEST_CORPUS_DUMP_OUT.json" >/dev/null ||
      fail "valid $output_mode output corpus did not retain the completed first boot"
    [[ ! -e $LOADTEST_CORPUS_DUMP_OUT.booted && ! -e $LOADTEST_CORPUS_DUMP_OUT.booted.json ]] ||
      fail "completed $output_mode output left temporary corpus paths"
  done
)

case_replay_manifest_reuse() (
  rig replay-manifest-reuse
  cp -- "$fixtures/build-record-migrate-step.json" "$BIN/envoy-dispatch.json"
  identify_record
  cp -p -- "$BIN/envoy-dispatch" "$BIN/loadgen"
  printf '{"schema":1,"seed":{"migration":114}}\n' >"$ROOT/manifest.json"
  export LOADTEST_REPLAY_ISSUE=INFRA-639
  replay_get_bundle() { printf 'download\n' >>"$trace"; }
  replay_fetch_parts() { printf 'seed-download\n' >>"$trace"; REPLAY_PARTS=(); }
  restore_replay_seed() { printf 'restore\n' >>"$trace"; }
  if (cmd_replay_get --manifest "$ROOT/manifest.json") 2>"$ROOT/notes"; then
    fail 'replay-get accepted a manifest older than a held creator'
  fi
  expect_trace ''
  grep -qF 20261101182501 "$ROOT/notes" || fail 'manifest refusal did not identify the missing creator'
  printf '{"dispatch_commit":"old","newest_migration":114,"migrations":[1,114]}\n' >"$BIN/envoy-dispatch.json"
  cmd_replay_get --manifest "$ROOT/manifest.json"
  expect_trace $'download\nseed-download\nrestore'
)

# shellcheck source=packages/envoy/loadtest/parser-flags.sh
# shellcheck disable=SC1091
source "$here/parser-flags.sh"

case_help() (
  local script=$1 flag status want flags
  flags=$(parser_flags "${@/#/$here/}")
  for want in --help -h; do
    grep -qx -- "$want" <<<"$flags" || fail "$script: its parser takes no $want: $flags"
  done
  for flag in --help -h; do
    status=0
    rm -rf -- "$work/help-root"
    (cd -- "$here/.." && LOADTEST_ROOT=$work/help-root LOADTEST_SERVER_CPUS=invalid "loadtest/$script" "$flag") \
      >"$work/help.out" 2>"$work/help.err" || status=$?
    ((status == 0)) || fail "$script $flag exited $status: $(<"$work/help.err")"
    [ ! -s "$work/help.err" ] || fail "$script $flag wrote to stderr: $(<"$work/help.err")"
    [ ! -e "$work/help-root" ] || fail "$script $flag made LOADTEST_ROOT before it printed its help"
    head -n 1 "$work/help.out" | grep -qF -- "${script##*/}" ||
      fail "$script $flag does not open with its usage: $(head -n 1 "$work/help.out")"
    while read -r want; do
      grep -qE -- "(^|[^-A-Za-z0-9])$want([^-A-Za-z0-9]|\$)" "$work/help.out" ||
        fail "$script $flag: the help names no $want, which its parser accepts"
    done <<<"$flags"
  done
)

case_help_replay_commands() (
  local args status
  for args in "" replay-get --wrong; do
    status=0
    "$here/replay.sh" ${args:+"$args"} >"$work/help.out" 2>"$work/help.err" || status=$?
    ((status == 2)) || fail "replay.sh $args exited $status, not 2"
    [ ! -s "$work/help.out" ] || fail "replay.sh $args wrote to stdout: $(<"$work/help.out")"
    grep -qF -- 'replay.sh --help' "$work/help.err" || fail "replay.sh $args does not name its help: $(<"$work/help.err")"
  done
)

case_help_replay_step() (
  local flag flags said named accepted
  "$here/run-step.sh" --help | sed -n '/run-step.sh <name> --replay/,/^From a fresh checkout/p' >"$work/replay.help"
  install -m 755 /dev/null "$work/value"
  flags=$(parser_flags "$here/run-step.sh")
  while read -r flag; do
    case $flag in -h | --help | --replay) continue ;; esac
    said=$(env -u LOADTEST_REPLAY_ISSUE LOADTEST_ROOT="$work/help-root" \
      "$here/run-step.sh" replay-flag --replay "$flag" "$work/value" 2>&1 </dev/null) && fail "run-step.sh --replay $flag ran a step"
    accepted=true named=false
    ! grep -qF -e "$flag is not a replay flag" -e "unknown flag '$flag'" <<<"$said" || accepted=false
    ! grep -qE -- "(^|[^-A-Za-z0-9])$flag([^-A-Za-z0-9]|\$)" "$work/replay.help" || named=true
    [ "$accepted" = "$named" ] ||
      fail "run-step.sh --replay accepts $flag: $accepted; the help's replay flags name it: $named; it said: $said"
  done <<<"$flags"
)

run_case() {
  local name=$1 output=$work/output status
  shift
  set +e
  (set -e; "$@") >"$output" 2>&1
  status=$?
  set -e
  if ((status != 0)); then
    printf 'FAIL: %s (exit %s)\n' "$name" "$status" >&2
    cat -- "$output" >&2
    failed=1
  else
    [[ $name != record-readers/* ]] || grep '^PASS: ' "$output"
    printf 'PASS: %s\n' "$name"
  fi
}

failed=0
[[ ${1:-all} == all || " ${cases[*]} " == *" $1 "* ]] || fail "unknown case: $1"
for name in "${cases[@]}"; do
  [[ ${1:-all} == all || $1 == "$name" ]] || continue
  case $name in
    no-metadata)
      run_case no-metadata/exit-0 case_no_metadata 0
      run_case no-metadata/exit-2 case_no_metadata 2
      ;;
    record-readers)
      for fixture in build-record-before-migrate-step build-record-migrate-step; do
        run_case "record-readers/$fixture" case_record_readers "$fixture"
      done
      ;;
    nats-module)
      for layout in nested root; do
        run_case "nats-module/$layout" case_nats_module "$layout"
      done
      run_case nats-module/old-dispatch-src case_nats_module root old-dispatch-src
      ;;
    help)
      run_case help/stack.sh case_help stack.sh replay.sh
      for script in replay.sh run-step.sh run-series.sh restart-step.sh read-limits.sh polls-check.sh polls-limits.sh \
        job/ask-comparison-run.sh job/continuation-run.sh job/issue-list-run.sh job/lists-run.sh \
        job/v2-tenfold-start-state.sh; do
        run_case "help/$script" case_help "$script"
      done
      run_case help/replay-commands case_help_replay_commands
      run_case help/replay-step case_help_replay_step
      ;;
    *) run_case "$name" "case_${name//-/_}" ;;
  esac
done
exit "$failed"
