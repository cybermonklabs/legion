#!/usr/bin/env bash
# shellcheck disable=SC2329
set -euo pipefail

here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
fixtures=$here/testdata
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT

fail() { printf 'FAIL: %s\n' "$*" >&2; exit 1; }

rig() {
  export LOADTEST_ROOT=$work/$1 LOADTEST_GOMAXPROCS=2 LOADTEST_PG_BINDIR=$work/$1/pgbin
  unset LOADTEST_DISPATCH_ENV LOADTEST_PG_DIRECT LOADTEST_ENVOY_RTT LOADTEST_SERVER_CPUS LOADTEST_DIE_FILE LOADTEST_SIGNIN
  # shellcheck source=loadtest/stack.sh
  source "$here/stack.sh"
  eval "real_$(declare -f spawn)"
  mkdir -p -- "$BIN" "$LOGS" "$PGBIN" "$ROOT/tmp"
  printf '%s\n' '{"ports":{"postgres":10001,"proxy":10002,"dispatch":10003,"pprof":10004,"metrics":10005,"nats":10006,"listener":10007,"envoy_proxy":10008},"dispatch_token":"agent-token","listener_token":"listener-token"}' >"$STACK"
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
  '') echo launch >>"$root/trace"; declare -px >"$root/launch.tmp"; mv -- "$root/launch.tmp" "$root/launch.env"; echo 'server output' ;;
  *) exit 2 ;;
esac
BASH
  chmod +x -- "$BIN/envoy-dispatch"

  check_port() { :; }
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
  write_fixture_record "$BIN/envoy-dispatch" '{"migrate", migrateCommand},'
  jq -e '.migrate_step == true' "$BIN/envoy-dispatch.json" >/dev/null || fail 'writer did not record migrate_step=true'
  launch
  expect_trace $'migrate\nlaunch\nreadyz\nreadyz\nreadyz\nhealthz\nhealthz'
  grep -qxF 'declare -x DISPATCH_MIGRATE_STEP="on"' "$ROOT/launch.env" || fail 'serving did not set step-on'
  ! grep -q DISPATCH_MIGRATE_STEP "$ROOT/migrate.env" || fail 'the step switch was set before migration'
  for pair in 'DATABASE_URL="postgres://postgres@127.0.0.1:10002/dispatch?sslmode=disable"' \
    'DISPATCH_AGENT_TOKEN="agent-token"' "DISPATCH_WEB_DIST=\"$ROOT/webdist\"" \
    'DISPATCH_IDENTITY="header:X-Dispatch-User"' 'DISPATCH_IDENTITY_HEADER_TRUSTED="1"' \
    'DISPATCH_PORT="10003"' 'DISPATCH_SERVER_URL="http://127.0.0.1:10003"' \
    'NATS_URLS="nats://127.0.0.1:10006"' 'ENVOY_URL="http://127.0.0.1:10007"' \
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
  local tree=$ROOT/tree table_row=$2
  mkdir -p -- "$tree/cmd/dispatch" "$tree/internal/dispatch/store/migrations"
  : >"$tree/internal/dispatch/store/migrations/0001_first.up.sql"
  printf 'var other = []subcommand{\n\t{"migrate", unused},\n}\nvar subcommands = []subcommand{\n\t%s\n}\n' \
    "$table_row" >"$tree/cmd/dispatch/subcommands.go"
  go() { printf '%s: go1.27.3\n' "$2"; }
  write_build_json "$1" "$tree" head tree false '' '' false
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
  grep -qxF 'declare -x DISPATCH_METRICS_ADDR="127.0.0.1:10005"' "$ROOT/launch.env" || fail 'historical metrics address was dropped'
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

cookie_rig() {
  rig "$1"
  export LOADTEST_SIGNIN=cookie
  printf '{"migrate_step":true}\n' >"$BIN/envoy-dispatch.json"
  printf 'issuer listening url=http://127.0.0.1:10009\n' >"$LOGS/issuer.out"
  mkdir -p -- "${SIGNIN_SECRET_FILE%/*}"
  printf 'setup-sentinel\n' >"$SIGNIN_SECRET_FILE"
}

record_argv() {
  local tool recorders=$ROOT/recorders
  mkdir -p -- "$recorders"
  export STACK_TEST_ARGV=$ROOT/argv
  for tool in env setsid; do
    printf '#!/usr/bin/env bash\n{ printf "call %%s\\n" %q; printf "%%s\\n" "$@"; } >>"$STACK_TEST_ARGV"\nexec %q "$@"\n' \
      "$tool" "$(command -v "$tool")" >"$recorders/$tool"
    chmod +x -- "$recorders/$tool"
  done
  PATH=$recorders:$PATH
}

case_cookie_secret() (
  cookie_rig "cookie-secret-$1"
  local secret=setup-sentinel stage
  if [ "$1" = dispatch-env ]; then
    secret=override=sentinel==
    printf 'DISPATCH_SIGNIN_CLIENT_SECRET=%s\n' earlier-sentinel "$secret" >>"$LOADTEST_DISPATCH_ENV"
  fi
  record_argv
  : >"$ROOT/readyz-replied"
  : >"$ROOT/readyz-redirected"
  : >"$ROOT/healthz-replied"
  spawn() { real_spawn "$@"; }
  sleep() { command sleep "$@"; }
  launch
  expect_trace $'migrate\nlaunch\nreadyz\nhealthz'
  for stage in migrate launch; do
    grep -qxF "declare -x DISPATCH_SIGNIN_CLIENT_SECRET=\"$secret\"" "$ROOT/$stage.env" ||
      fail "$stage did not receive the sign-in client secret"
    grep -qxF 'declare -x SET_BY_STACK_TEST="from-file"' "$ROOT/$stage.env" || fail "$stage lost the other LOADTEST_DISPATCH_ENV lines"
  done
  [[ $(grep '^call ' "$STACK_TEST_ARGV") == $'call env\ncall setsid\ncall env' &&
    $(grep -cxF 'DISPATCH_SIGNIN_CLIENT_ID=loadtest' "$STACK_TEST_ARGV") == 3 ]] ||
    fail 'the recorders did not see the arguments of the migration and of the server'
  ! grep -q sentinel "$STACK_TEST_ARGV" || fail 'an external command had a sign-in client secret in its arguments'
)

case_cookie_secret_unreadable() (
  cookie_rig "cookie-secret-unreadable-$1"
  if [ "$1" = migrate ]; then
    rm -- "$SIGNIN_SECRET_FILE"
    mkdir -p -- "$SIGNIN_SECRET_FILE/entry"
  else
    eval "rig_$(declare -f spawn)"
    spawn() { rm -- "$SIGNIN_SECRET_FILE"; rig_spawn "$@"; }
  fi
  if (launch) 2>"$ROOT/notes"; then fail 'launch accepted a sign-in client secret it could not read'; fi
  [ ! -e "$ROOT/$1.env" ] || fail "$1 ran without its sign-in client secret"
  grep -qF "$SIGNIN_SECRET_FILE" "$LOGS/dispatch.log" || fail 'the refusal did not name the secret file'
)

case_record_readers() (
  rig "$1"
  local record=$fixtures/$1.json sha commit fixture_migration fixture_versions
  sha=$(jq -er .dispatch_binary_sha256 "$record")
  commit=$(jq -er .dispatch_commit "$record")
  fixture_migration=$(jq -er .newest_migration "$record")
  fixture_versions=$(jq -ec .migrations "$record")
  cp -- "$record" "$BIN/envoy-dispatch.json"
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
  chmod +x -- "$ROOT/lib/stack.sh" "$PGBIN/postgres" "$PGBIN/pg_dump"
  cp -p -- "$BIN/envoy-dispatch" "$BIN/nats-server"
  cp -p -- "$BIN/envoy-dispatch" "$BIN/envoy-listener"
  cp -p -- "$BIN/envoy-dispatch" "$BIN/loadgen"
  db_exists() { [ "$1" = "$REPLAY_SEED_DB" ]; }
  build_commit() { echo checkout; }
  build_dirty() { echo false; }
  sql() {
    case "$2" in
      'select max(version)'*) printf '%s\n' "$fixture_migration" ;;
      'select coalesce(json_agg'*) printf '%s\n' "$fixture_versions" ;;
      'select json_build_object('*) echo '{}' ;;
      'select to_regclass'*) echo f ;;
      'drop database '* | 'create database '* | 'alter database '* | 'vacuum analyze'*) : ;;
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

case_page_scenario() (
  export LOADTEST_ROOT=$work/page-scenario LOADTEST_SRC=$work/page-scenario-source LOADTEST_CGROUP_ROOT=$work/page-scenario-cgroup
  unset LOADTEST_DISPATCH_SRC LOADTEST_SERVER_CPUS LOADTEST_GENERATOR_CPUS LOADTEST_GOMAXPROCS LOADTEST_SERIES_BUILD LOADTEST_LOCK_TOKEN LOADTEST_MAX_BUSY_BEFORE LOADTEST_QUIET_WAIT LOADTEST_DIE_FILE
  local scripts=$work/page-scenario-scripts input=$work/page-scenario-input
  mkdir -p -- "$scripts" "$input" "$LOADTEST_CGROUP_ROOT" "$LOADTEST_ROOT/bin" "$LOADTEST_ROOT/logs"
  cp -- "$here/run-step.sh" "$here/common.sh" "$scripts/"
  printf '{}\n' >"$input/scenario.json"
  printf '{"dispatch_commit":"fixture","migrations":[]}\n' >"$LOADTEST_ROOT/bin/envoy-dispatch.json"
  printf '{"build_commit":"fixture","migrations":[]}\n' >"$LOADTEST_ROOT/seed.meta.json"
  : >"$LOADTEST_ROOT/logs/listener.out"
  : >"$LOADTEST_ROOT/logs/nats.out"
  cat >"$scripts/stack.sh" <<'BASH'
#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "$*" >>"$LOADTEST_ROOT/stack-calls"
case "$1" in
  setup | start | seed | reset | stop) ;;
  build-info) printf 'fixture false\n' ;;
  loadgen)
    case "$2" in
      box-busy) printf '0\n' ;;
      run)
        shift 2
        printf '%s\n' "$@" >"$LOADTEST_ROOT/loadgen-run-args"
        out=
        while (($#)); do
          if [ "$1" = -out ]; then out=$2; break; fi
          shift
        done
        [ -n "$out" ]
        printf '{"window_start":"2026-12-12T14:55:00Z"}\n' >"$out/meta.json"
        printf '{}\n' >"$out/summary.json"
        ;;
      tables) ;;
      *) exit 2 ;;
    esac
    ;;
  *) exit 2 ;;
esac
BASH
  chmod +x -- "$scripts/stack.sh"
  (cd -- "$input" && bash "$scripts/run-step.sh" scenario --events 0 --sessions 1 --requests 0 \
    --page-scenario scenario.json --scenario-check-version v13)
  local -a args
  mapfile -t args <"$LOADTEST_ROOT/loadgen-run-args"
  local i scenario="" version=""
  for ((i = 0; i + 1 < ${#args[@]}; i++)); do
    case ${args[i]} in
      -page-scenario) scenario=${args[i + 1]} ;;
      -scenario-check-version) version=${args[i + 1]} ;;
    esac
  done
  [[ $scenario == "$(cd -- "$input" && pwd -P)/scenario.json" && $version == v13 ]] ||
    fail "page-scenario arguments reached loadgen as '$scenario' and '$version'"
  [ ! -e "$LOADTEST_ROOT/runs/scenario.not-run.json" ] || fail 'a completed scenario left a not-run record'
  rm -f -- "$LOADTEST_ROOT/loadgen-run-args"
  : >"$LOADTEST_ROOT/stack-calls"
  local status=0
  (cd -- "$input" && bash "$scripts/run-step.sh" missing --events 0 --sessions 1 --requests 0 \
    --page-scenario absent.json) >"$LOADTEST_ROOT/refusal" 2>&1 || status=$?
  ((status == 1)) || fail "a missing page scenario exited $status"
  [ ! -s "$LOADTEST_ROOT/stack-calls" ] || fail 'a missing page scenario reached the stack'
  [ ! -e "$LOADTEST_ROOT/loadgen-run-args" ] || fail 'a missing page scenario reached loadgen'
  jq -e --arg path absent.json \
    '.exit_status == 1 and (.reason | contains("--page-scenario names " + $path + ", which is not a file"))' \
    "$LOADTEST_ROOT/runs/missing.not-run.json" >/dev/null || fail 'the missing page scenario left no refusal record'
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
case ${1:-all} in
  all | migrate-step | historical | record-without-key | no-metadata | migrate-fails | readyz-timeout | cookie-secret | cookie-secret-unreadable | record-readers | page-scenario) ;;
  *) fail "unknown case: $1" ;;
esac
for name in migrate-step historical record-without-key no-metadata migrate-fails readyz-timeout cookie-secret cookie-secret-unreadable record-readers page-scenario; do
  [[ ${1:-all} == all || $1 == "$name" ]] || continue
  case $name in
    no-metadata)
      run_case no-metadata/exit-0 case_no_metadata 0
      run_case no-metadata/exit-2 case_no_metadata 2
      ;;
    cookie-secret)
      run_case cookie-secret/setup-file case_cookie_secret setup-file
      run_case cookie-secret/dispatch-env case_cookie_secret dispatch-env
      ;;
    cookie-secret-unreadable)
      run_case cookie-secret-unreadable/migrate case_cookie_secret_unreadable migrate
      run_case cookie-secret-unreadable/launch case_cookie_secret_unreadable launch
      ;;
    record-readers)
      for fixture in build-record-before-migrate-step build-record-migrate-step; do
        run_case "record-readers/$fixture" case_record_readers "$fixture"
      done
      ;;
    *) run_case "$name" "case_${name//-/_}" ;;
  esac
done
exit "$failed"
