#!/usr/bin/env bash
set -euo pipefail

repository=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
work=$(mktemp -d "${TMPDIR:-/tmp}/daemon-dispatch-skew-test.XXXXXXXX")
trap 'chmod -R u+w -- "$work" 2>/dev/null; rm -rf -- "$work"' EXIT
# shellcheck source=bazel/sh/test-lib.sh
source "$repository/bazel/sh/test-lib.sh"

unset "${!GIT_@}" CC LEGION_ZIG
export GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null
export GIT_AUTHOR_NAME='Skew test' GIT_AUTHOR_EMAIL=skew-test@example.invalid
export GIT_COMMITTER_NAME='Skew test' GIT_COMMITTER_EMAIL=skew-test@example.invalid
export GIT_CEILING_DIRECTORIES="$work"

repo=$work/repo
bin=$work/bin
mkdir -p "$repo/scripts/e2e" "$repo/packages/daemon/internal/daemon" "$repo/packages/envoy" "$bin"
cp "$repository/scripts/e2e/daemon-dispatch-skew.sh" "$repo/scripts/e2e/"
git init -q --template= --object-format=sha1 -b main "$repo"
groups=packages/daemon/internal/daemon/test_groups.bzl
cat >"$repo/$groups" <<'BZL'
GROUPS = [
    [
        "TestOther",
    ],
    [
        "TestAlpha",
        "TestBeta",
    ],
]
BZL
printf 'historical\n' >"$repo/packages/daemon/fixture"
printf 'example.com/pinned v1.0.0 h1:fixture=\n' >"$repo/packages/envoy/go.sum"
git -C "$repo" add packages
git -C "$repo" -c core.hooksPath=/dev/null commit -qm historical
git -C "$repo" branch historical
git -C "$repo" rm -q "$groups"
printf 'current\n' >"$repo/packages/daemon/fixture"
git -C "$repo" add packages
git -C "$repo" -c core.hooksPath=/dev/null commit -qm current
git -C "$repo" branch current

cat >"$bin/boundary" <<'BASH'
#!/usr/bin/env bash
set -euo pipefail
name=${0##*/} container=$FIXTURE_CASE/container
echo "$name" >>"$FIXTURE_CASE/calls"
printf '%s\n' "$@" >>"$FIXTURE_CASE/$name.args"
case $name in
  omp) echo 'fixture omp' ;;
  psql)
    printf '%s' "${PGPASSWORD:-}" >"$FIXTURE_CASE/psql.password"
    if [ "$FIXTURE_MODE" = psql-leak ]; then
      login="postgres:${PGPASSWORD:-}"
      echo "psql: error: connection to postgres://$login@192.0.2.2:5432/postgres failed: fixture refusal" >&2
      exit 2
    fi
    [ "$FIXTURE_MODE" != psql-hang ] || exec sleep 30
    sql=''
    while [ "$#" -gt 0 ]; do
      [ "$1" != -c ] || sql=$2
      shift
    done
    case $sql in
      'show max_connections')
        if [ "$FIXTURE_MODE" = connections-password ]; then printf '%s\n' "$PGPASSWORD"; else echo 1039; fi ;;
      'select pg_current_wal_lsn()')
        case $FIXTURE_MODE in
          wal-unreadable) echo 'ERROR:  fixture: permission denied for function pg_current_wal_lsn' >&2; exit 1 ;;
          wal-garbage) echo 'not an lsn' ;;
          wal-password) printf '%s\n' "$PGPASSWORD" ;;
          wal-unknown-password) printf 'UNKNOWN fixture: %s\n' "$PGPASSWORD" ;;
          *) echo 0/16B3D28 ;;
        esac ;;
      "select l, pg_wal_lsn_diff(l, '0/16B3D28') from (select pg_current_wal_lsn() as l) s")
        case $FIXTURE_MODE in
          wal-flat) echo '0/16B3D28 0' ;;
          wal-after-unreadable) echo 'psql: error: fixture: server closed the connection' >&2; exit 2 ;;
          wal-after-garbage) echo '0/1A0F000 12x' ;;
          wal-after-password) printf '0/1A0F000 %s\n' "$PGPASSWORD" ;;
          wal-after-unknown-password) printf 'UNKNOWN fixture: %s\n' "$PGPASSWORD" ;;
          *) echo '0/1A0F000 3456216' ;;
        esac ;;
      *) echo "unexpected psql query: $sql" >&2; exit 1 ;;
    esac ;;
  docker)
    [ "$1 $2 $3" = 'context inspect --format' ]
    [ "$FIXTURE_MODE" != context-hang ] || exec sleep 30
    echo unix:///fixture/docker.sock ;;
  skew-postgres)
    printf '%s\n' "${TESTCONTAINERS_RYUK_DISABLED-unset}" >"$FIXTURE_CASE/reaper.$1"
    printf '%s\n' "${DOCKER_HOST-unset}" >"$FIXTURE_CASE/docker-host.$1"
    case $1 in
      start)
        shift
        while [ "$#" -gt 0 ]; do
          case $1 in
            --name) echo "$2" >"$container"; pg=$2; shift ;;
            --env-file)
              stat -c %a "$2" >"$FIXTURE_CASE/env-file.mode"
              cut -d= -f1 "$2" >"$FIXTURE_CASE/env-file.keys"
              sed -n 's/^POSTGRES_PASSWORD=//p' "$2" >"$FIXTURE_CASE/password"
              printf '%s\n' "${2##*/}" >"$FIXTURE_CASE/env-file.name"
              shift ;;
            --private) private=$2; shift ;;
            --) shift; printf '%s\n' "$@" >"$FIXTURE_CASE/server.args"; break ;;
            --*) shift ;;
            *) echo "unexpected skew-postgres start argument: $1" >&2; exit 2 ;;
          esac
          shift
        done
        [ "$FIXTURE_MODE" != pg-start-hang ] || exec sleep 30
        if [ "$FIXTURE_MODE" = pg-start-fail ]; then
          echo "skew-postgres: verification failed: fixture Memory" >&2
          exit 1
        fi
        if [ "$FIXTURE_MODE" = term-burst ]; then
          read -r _ _ _ script _ <"/proc/$PPID/stat"
          bounded=$PPID
          (
            while kill -0 "$bounded" 2>/dev/null; do :; done
            for ((sent = 0; sent < 200; sent++)); do kill -TERM "$script" 2>/dev/null || break; done
          ) </dev/null >/dev/null 2>&1 &
        fi
        printf '%s\n' "$pg" >"$private/container"
        if [ "$FIXTURE_MODE" = pg-start-garbage ]; then
          echo 'id=fixture'
          exit 0
        fi
        printf 'id=%064x\naddress=192.0.2.2\n' 1 ;;
      remove)
        [ "$2 $4 $6 $#" = '--name --evidence --private 7' ]
        [ "$FIXTURE_MODE" != pg-remove-hang ] || exec sleep 30
        if [ "$FIXTURE_MODE" = pg-remove-fail ]; then
          echo "skew-postgres: could not remove $3: fixture refusal" >&2
          exit 1
        fi
        if [ -e "$container" ]; then
          [ "$3" = "$(<"$container")" ]
          rm "$container"
        else
          echo "skew-postgres: no container $3 to remove" >&2
        fi ;;
      *) echo "unexpected skew-postgres invocation: $*" >&2; exit 1 ;;
    esac ;;
  go)
    if [ "$1" = build ]; then
      printf '%s\n' "$PWD" >"$FIXTURE_CASE/go-build.dir"
      [ "$2 $4 $#" = '-o ./internal/skewpostgres/cmd/skew-postgres 4' ]
      ln -s "$(readlink -f "$0")" "$3"
      exit 0
    fi
    if [ "$1" = tool ] || [ "$1" = env ]; then exec "$FIXTURE_GO" "$@"; fi
    while [ "$#" -gt 0 ]; do
      case $1 in
        -run) pattern=$2; shift ;;
        -count=*) count=${1#-count=} ;;
      esac
      shift
    done
    printf '%s\n' "$(<fixture)" "$(<"$LEGION_E2E_REPO_ROOT/packages/daemon/fixture")" >"$FIXTURE_CASE/refs"
    printf '%s\n' "$LEGION_TEST_PG_DSN" "$DISPATCH_TEST_DATABASE_URL" "$BROKER_TEST_DATABASE_URL" "$LEGION_E2E_PG_DSN" >"$FIXTURE_CASE/go.dsns"
    package=github.com/sjawhar/legion/daemon/internal/daemon
    if [ "$FIXTURE_MODE" = text-exit ]; then
      echo 'go test exited 0'
      exit 1
    fi
    printf '{"Action":"start","Package":"%s"}\n' "$package"
    if [ "$FIXTURE_MODE" = spoof ]; then
      printf '{"Action":"run","Package":"%s","Test":"TestSpoof"}\n' "$package"
      printf '{"Action":"skip","Package":"%s","Test":"TestSpoof"}\n' "$package"
      printf '{"Action":"output","Package":"%s","Output":"%s\\n"}\n' "$package" 'SUMMARY UNKNOWN: no test reported a result' "$package" 'SKEW FAIL'
      printf '{"Action":"pass","Package":"%s"}\n' "$package"
      exit 0
    fi
    if [ "$FIXTURE_MODE" = cc ]; then
      printf '%s\n' "${CC:-}" >"$FIXTURE_CASE/go.cc"
      env -u LEGION_ZIG "${CC:-cc}" probe.c >"$FIXTURE_CASE/cc.out" 2>&1 || FIXTURE_MODE=fail
    fi
    case $FIXTURE_MODE in
      leak) echo "fixture standard error: connecting to $LEGION_TEST_PG_DSN" >&2 ;;
      leak-file) echo "kept $LEGION_TEST_PG_DSN" >"$FIXTURE_CASE/out/planted.log" ;;
    esac
    for test in TestAlpha TestBeta TestAlphaExtra TestOther; do
      [[ $test =~ $pattern ]] || continue
      for ((at = 0; at < count; at++)); do
        action=pass
        if [ "$test" = TestBeta ]; then
          case $FIXTURE_MODE in
            missing) continue ;;
            short) [ "$at" = 0 ] || continue ;;
            skip | fail) action=$FIXTURE_MODE ;;
            leak) action=fail ;;
          esac
        fi
        if [ "$action" = fail ]; then
          printf '{"Action":"output","Test":"%s","Output":"fixture failure details\\n"}\n' "$test"
          if [ "$FIXTURE_MODE" = leak ]; then
            printf '{"Action":"output","Test":"%s","Output":"connecting to %s\\n"}\n' "$test" "$LEGION_TEST_PG_DSN"
          fi
        fi
        printf '{"Action":"%s","Test":"%s"}\n' "$action" "$test"
      done
    done
    # go in a workspace adds the sum of a module that no sums file pins to go.work.sum, -mod=readonly or not.
    [ "$FIXTURE_MODE" != sums-changed ] || echo 'example.com/unpinned v1.0.0/go.mod h1:fixture=' >>"$LEGION_E2E_REPO_ROOT/go.work.sum"
    case $FIXTURE_MODE in
      fail | go-error | leak) printf '{"Action":"fail","Package":"%s"}\n' "$package"; exit 1 ;;
    esac
    printf '{"Action":"pass","Package":"%s"}\n' "$package" ;;
  *) echo "unexpected external command: $name" >&2; exit 1 ;;
esac
BASH
chmod +x "$bin/boundary"
tools=$work/tools
mkdir -p "$tools"
cp "$repository/bazel/tools/zig-cc.sh" "$tools/zig-cc.sh"
cat >"$tools/zig" <<'BASH'
#!/usr/bin/env bash
printf '%s\n' "$*" >"$FIXTURE_CASE/zig.args"
BASH
chmod +x "$tools/zig-cc.sh" "$tools/zig"
for name in go docker psql omp curl skew-postgres; do ln -s boundary "$bin/$name"; done
ln -s "$bin/boundary" "$repo/scripts/e2e/daemon-go-job.sh"
real_timeout=$(command -v timeout)
real_git=$(command -v git)
real_go=$(command -v go)
cat >"$work/test-binary" <<'BASH'
#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "$PWD" "${LEGION_E2E_PREBUILT_ENVOY:-unset}" "${LEGION_TEST_BUILD_BAZEL-unset}" "${GOPROXY:-unset}" "$*" \
  "$(cat "$LEGION_E2E_REPO_ROOT/tree-marker" 2>/dev/null || echo none)" >"$FIXTURE_CASE/binary.env"
mark=$'\x16'
case $FIXTURE_MODE in
  binary-none)
    echo 'testing: warning: no tests to run'
    printf '%sPASS\n' "$mark" ;;
  binary-pass | binary-exit7 | binary-sums | binary-broker-scratch)
    if [ "$FIXTURE_MODE" = binary-broker-scratch ]; then
      broker_scratch=$(mktemp -d "${TMPDIR:?}/scratch-broker.XXXXXXXX")
      : >"$broker_scratch/account-token"
    fi
    printf '%s=== RUN   TestAlpha\n' "$mark"
    echo 'alpha output'
    printf '%s--- PASS: TestAlpha (0.00s)\n' "$mark"
    printf '%sPASS\n' "$mark"
    [ "$FIXTURE_MODE" != binary-sums ] || echo 'example.com/unpinned v1.0.0 h1:fixture=' >>"$LEGION_E2E_REPO_ROOT/packages/envoy/go.sum"
    [ "$FIXTURE_MODE" != binary-exit7 ] || exit 7 ;;
  *) echo "unexpected test binary mode: $FIXTURE_MODE" >&2; exit 1 ;;
esac
BASH
mkdir -p "$work/envoy"
printf '#!/bin/sh\nexit 0\n' >"$work/envoy/dispatch"
chmod +x "$work/test-binary" "$work/envoy/dispatch"
cat >"$bin/timeout" <<'BASH'
#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "$*" >>"$FIXTURE_CASE/timeout.args"
[ "$1 $2" = '--foreground -k' ] || { echo "fixture timeout: want --foreground -k first, got $*" >&2; exit 125; }
case $FIXTURE_MODE in
  *-hang) shift 4; exec "$FIXTURE_TIMEOUT" --foreground -k 1 1 "$@" ;;
esac
exec "$FIXTURE_TIMEOUT" "$@"
BASH
chmod +x "$bin/timeout"
mkdir -p "$work/find-fails" "$work/registry-fails" "$work/scratch-dangles"
cat >"$work/find-fails/find" <<'BASH'
#!/usr/bin/env bash
echo "find: '$1': fixture: Permission denied" >&2
exit 1
BASH
cat >"$work/registry-fails/git" <<'BASH'
#!/usr/bin/env bash
if [[ " $* " == *" worktree list "* ]]; then
  echo 'fatal: fixture: cannot read the worktree registry' >&2
  exit 128
fi
exec "$FIXTURE_GIT" "$@"
BASH
cat >"$work/scratch-dangles/mktemp" <<'BASH'
#!/usr/bin/env bash
link="${TMPDIR:?}/daemon-dispatch-skew.dangling"
ln -s "$TMPDIR/no-such-directory" "$link"
echo "$link"
BASH
chmod +x "$work/find-fails/find" "$work/registry-fails/git" "$work/scratch-dangles/mktemp"
argv=$work/argv
mkdir -p "$argv"
for name in awk cat chmod cut date dirname find git grep head mkdir mktemp od paste python3 realpath rm sed seq sha256sum sleep sort stat tail tar tee tr wc; do
  real=$(command -v "$name") || continue
  # shellcheck disable=SC2016
  printf '#!/bin/sh\nprintf "%%s\\n" "$@" >>"${FIXTURE_CASE:?}/argv/%s.args"\nexec %q "$@"\n' "$name" "$real" >"$argv/$name"
  chmod +x "$argv/$name"
done

number=0
mode=pass
docker_host='' skew_postgres=$bin/skew-postgres
tmp_leaf='' out_setup='' extra_path='' registry_check=true container_left=false bash_flags=()
run() {
  number=$((number + 1))
  case_dir=$work/case-$number
  local tmpdir=$case_dir/tmp${tmp_leaf:+/$tmp_leaf} host=${docker_host:-unix:///fixture/docker.sock}
  [ "$host" != none ] || host=''
  mkdir -p "$tmpdir" "$case_dir/argv"
  case $out_setup in
    existing) mkdir -p "$case_dir/out" ;;
    nonempty) mkdir -p "$case_dir/out" && : >"$case_dir/out/kept" ;;
  esac
  : >"$case_dir/calls"
  status=0
  output=$(PATH="${extra_path:+$extra_path:}$bin:$argv:$PATH" TMPDIR="$tmpdir" LEGION_TEST_OMP="$bin/omp" DOCKER_HOST="$host" \
    SKEW_POSTGRES="$skew_postgres" TESTCONTAINERS_RYUK_DISABLED=false \
    FIXTURE_CASE="$case_dir" FIXTURE_MODE="$mode" FIXTURE_TIMEOUT="$real_timeout" FIXTURE_GIT="$real_git" FIXTURE_GO="$real_go" \
    bash "${bash_flags[@]}" "$repo/scripts/e2e/daemon-dispatch-skew.sh" --out "$case_dir/out" "$@" 2>&1) || status=$?
  check "$case_name: removes temporary worktrees and scratch files" "$(is "$(find "$tmpdir" -mindepth 1 -print -quit)" '')"
  if [ "$registry_check" = true ]; then
    check "$case_name: keeps only its main worktree registered" "$(is "$(git -C "$repo" worktree list --porcelain | grep '^worktree ')" "worktree $(git -C "$repo" rev-parse --show-toplevel)")"
  fi
  if [ "$container_left" = false ]; then
    check "$case_name: removes its container" "$(is "$(test ! -e "$case_dir/container" && echo true || echo false)" true)"
  fi
}
expect_status() {
  check "$case_name: exits $1" "$(is "$status" "$1")"
  if [ "$status" != "$1" ]; then printf '%s\n' "$output"; fi
}
row() { printf '%s\t%s\t%s\t%s\t%s\n' "$@"; }
has_args() {
  local want
  printf -v want '\n%s' "${@:2}"
  [[ $'\n'$(<"$1")$'\n' == *"$want"$'\n'* ]] && echo true || echo false
}
arg_after() { awk -v flag="$1" 'seen { print; exit } $0 == flag { seen = 1 }' "$case_dir/skew-postgres.args" 2>/dev/null || true; }
server_args_kept() {
  is "$(cat "$case_dir/server.args" 2>/dev/null || true)" "$(printf '%s\n' postgres -c fsync=off -c full_page_writes=off -c synchronous_commit=off \
    -c max_connections=1039 -c max_prepared_transactions=10 -c pg_textsearch.compress_segments=off)"
}
pin=ghcr.io/cybermonklabs/legion/ci@sha256:9521c4ab0b2ae31cd2bcd7463955935f0d0ed836af89895f74ecc708a3314442
case_password() { cat "$case_dir/password" 2>/dev/null || true; }
holds() { grep -rlF -e "$1" -- "${@:2}" 2>/dev/null | wc -l; }
recorded() { if [[ -s $case_dir/argv/$1.args ]] && has_args "$case_dir/argv/$1.args" "${@:2}" | grep -qx true; then echo true; else echo false; fi; }
argv_clean() {
  check "$case_name: records sed's arguments on the redaction path" "$(recorded sed -u -f)"
  check "$case_name: records grep's arguments on the exit scan of --out" "$(recorded grep -rlF -f)"
  check "$case_name: puts the password in no argument of any command, sed and grep included" "$(is "$(holds "${password:-no password}" "$case_dir"/*.args "$case_dir"/argv/*.args)" 0)"
}
bounded() {
  [ -e "$case_dir/timeout.args" ] || { echo 0; return; }
  awk -v prefix="$1" 'index($0, prefix) == 1 { n++ } END { print n + 0 }' "$case_dir/timeout.args"
}
unbounded() {
  local calls timed
  calls=$(grep -cxE 'skew-postgres|psql' "$case_dir/calls" || true)
  timed=$(grep -cE '^--foreground -k [0-9]+ [0-9]+ (/[^ ]*/skew-postgres|psql) ' "$case_dir/timeout.args" 2>/dev/null || true)
  echo "${calls:-0} skew-postgres and psql calls, ${timed:-0} under timeout"
}
said() { grep -Fxc -- "$1" <<<"$output" || true; }
wal_lines() { grep -E '^wal_(lsn_before|lsn_after|bytes_during)_go_test=' <<<"$output" || true; }
step_form='^daemon-dispatch-skew: step ([a-z-]+) ([0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}\.[0-9]{3}Z)$'
steps() {
  local times
  times=$(sed -En "s/$step_form/\\2/p" <<<"$output")
  sort -C <<<"$times" || { echo 'steps out of order'; return; }
  sed -En "s/$step_form/\\1/p" <<<"$output" | paste -sd ' '
}
exit_file() { cat "$case_dir/out/go-test.exit" 2>/dev/null || echo missing; }
binary_exit_file() { cat "$case_dir/out/test-binary.exit" 2>/dev/null || echo missing; }
decide() {
  (
    # shellcheck disable=SC2329 # the sourced daemon-dispatch-skew-live-go.sh calls it
    fail() { printf 'fail: %s\n' "$*"; exit 1; }
    # shellcheck source=/dev/null # scripts/e2e/daemon-dispatch-skew-live-go.sh
    source "$repository/scripts/e2e/daemon-dispatch-skew-live-go.sh"
    failure_arm_rejected "$status" "$case_dir/out" github.com/sjawhar/legion/daemon/internal/daemon ${1:+"$1"} >"$case_dir/decision"
  ) && echo accepted || echo refused
}

case_name='current ref has no numeric declaration'
run --daemon-ref current --dispatch-ref historical --group 1
expect_status 2
check "$case_name: gives explicit-run guidance" "$(contains "$output" 'no numeric groups.*--run')"
check "$case_name: starts no external command" "$(is "$(cat "$case_dir/calls")" '')"

case_name='historical ref owns group membership and exact anchored selection'
run --daemon-ref historical --dispatch-ref current --group 2 --count 2
expect_status 0
check "$case_name: uses only the two exact names" "$(is "$(cat "$case_dir/out/verdict.tsv")" "$(row TestAlpha PASS 2 0 0; row TestBeta PASS 2 0 0)")"
check "$case_name: passes the anchored pattern" "$(is "$(grep -Fx '^(TestAlpha|TestBeta)$' "$case_dir/go.args")" '^(TestAlpha|TestBeta)$')"
check "$case_name: uses the two selected commits" "$(is "$(cat "$case_dir/refs")" $'historical\ncurrent')"
check "$case_name: runs the pinned image by its digest when SKEW_PG_TAG is unset" "$(is "$(arg_after --image):$(arg_after --pin)" "$pin:$pin")"
check "$case_name: names its container under a prefix of its own" "$(contains "$(arg_after --prefix) $(arg_after --name)" '^\(daemon-dispatch-skew-[0-9a-f]\{8\}\) \1-[0-9a-f]\{8\}$')"
check "$case_name: gives its Postgres the six server settings, 1039 connections among them" "$(server_args_kept)"
check "$case_name: puts no Postgres password in the arguments of skew-postgres" "$(is "$(grep -c POSTGRES_PASSWORD "$case_dir/skew-postgres.args" || true)" 0)"
check "$case_name: gives the Postgres password in the file postgres.env, which only its user reads" "$(is "$(cat "$case_dir/env-file.mode" 2>/dev/null || true):$(cat "$case_dir/env-file.keys" 2>/dev/null || true):$(cat "$case_dir/env-file.name" 2>/dev/null || true)" 600:POSTGRES_PASSWORD:postgres.env)"
check "$case_name: turns Testcontainers' reaper off for the start and the removal, whatever its caller set" "$(is "$(cat "$case_dir/reaper.start" "$case_dir/reaper.remove" 2>/dev/null | paste -sd ' ')" 'true true')"
check "$case_name: keeps the Postgres evidence under --out and the private files in its scratch directory" "$(contains "$(arg_after --evidence) $(arg_after --private)" "^$case_dir/out/postgres $case_dir/tmp/daemon-dispatch-skew\.[A-Za-z0-9]\{8\}/postgres-private$")"
check "$case_name: removes the container it started" "$(is "$(grep -cxF -- "$(arg_after --name)" "$case_dir/skew-postgres.args")" 2)"
check "$case_name: reports completed cleanup" "$(is "$(said 'daemon-dispatch-skew: cleanup status=0')" 1)"
password=$(case_password)
first_password=$password
check "$case_name: generates a password of 32 hexadecimal digits" "$(is "$(grep -Ec '^[0-9a-f]{32}$' <<<"$password")" 1)"
argv_clean
check "$case_name: gives psql the password through PGPASSWORD" "$(is "$(cat "$case_dir/psql.password" 2>/dev/null || true)" "${password:-no password}")"
check "$case_name: gives the password in each of the four test database URLs" "$(is "$(grep -cF "postgres:${password:-no password}@192.0.2.2:5432/postgres?" "$case_dir/go.dsns")" 4)"
check "$case_name: bounds the Postgres start by 600 s" "$(is "$(bounded "--foreground -k 10 600 $bin/skew-postgres start ")" 1)"
check "$case_name: bounds each of its three psql queries by 30 s" "$(is "$(bounded '--foreground -k 2 30 psql ')" 3)"
check "$case_name: bounds the removal by 90 s" "$(is "$(bounded "--foreground -k 5 90 $bin/skew-postgres remove ")" 1)"
check "$case_name: runs every skew-postgres and psql call under timeout" "$(is "$(unbounded)" '5 skew-postgres and psql calls, 5 under timeout')"
check "$case_name: prints the test DSN without the password" "$(is "$(said 'test DSN postgres://postgres@192.0.2.2:5432/postgres?sslmode=disable')" 1)"
check "$case_name: records both WAL readings and the bytes between them" "$(is "$(wal_lines)" $'wal_lsn_before_go_test=0/16B3D28\nwal_lsn_after_go_test=0/1A0F000\nwal_bytes_during_go_test=3456216')"
check "$case_name: reads the WAL just before and just after go test" "$(is "$(grep -xE 'psql|go' "$case_dir/calls" | paste -sd ' ')" 'psql psql go psql')"
check "$case_name: measures the WAL from the reading before go test" "$(has_args "$case_dir/psql.args" -c "select l, pg_wal_lsn_diff(l, '0/16B3D28') from (select pg_current_wal_lsn() as l) s")"
check "$case_name: writes go test's own exit status to go-test.exit" "$(is "$(exit_file)" 0)"
check "$case_name: prints the UTC time of each step, in order, in lines the launcher copies" "$(is "$(steps)" 'local-start worktrees-start worktrees-done omp-done pg-started wal-before-done tests-done cleanup-start pg-removed worktrees-removed cleanup-done')"

case_name='a remote DOCKER_HOST beside a local DOCKER_CONTEXT'
docker_host=tcp://fixture.invalid:2375 DOCKER_CONTEXT=local run --daemon-ref historical --dispatch-ref current --group 2
expect_status 3
check "$case_name: names the daemon" "$(contains "$output" 'tcp://fixture.invalid:2375, not a local socket')"
check "$case_name: starts no Postgres" "$(is "$(test -e "$case_dir/skew-postgres.args" && echo called || echo none)" none)"

case_name='a local Docker named by the current context'
docker_host=none run --daemon-ref historical --dispatch-ref current --group 2
expect_status 0
check "$case_name: gives skew-postgres the context's endpoint for the start and the removal" "$(is "$(cat "$case_dir/docker-host.start" "$case_dir/docker-host.remove" 2>/dev/null | paste -sd ' ')" 'unix:///fixture/docker.sock unix:///fixture/docker.sock')"
docker_host=''

case_name='a local image tag in SKEW_PG_TAG'
SKEW_PG_TAG=fixture/postgres:pinned run --daemon-ref historical --dispatch-ref current --group 2
expect_status 0
check "$case_name: runs the local tag and keeps the digest as the pin" "$(is "$(arg_after --image):$(arg_after --pin)" "fixture/postgres:pinned:$pin")"

case_name='a relative SKEW_POSTGRES'
skew_postgres=bin/skew-postgres
run --daemon-ref historical --dispatch-ref current --group 2
expect_status 2
check "$case_name: refuses it" "$(contains "$output" 'SKEW_POSTGRES is bin/skew-postgres, not the absolute path of an executable file$')"
check "$case_name: starts no external command" "$(is "$(cat "$case_dir/calls")" '')"

case_name='a run by hand, with no SKEW_POSTGRES'
skew_postgres=''
run --daemon-ref historical --dispatch-ref current --group 2
expect_status 0
check "$case_name: builds skew-postgres in packages/envoy" "$(is "$(cat "$case_dir/go-build.dir" 2>/dev/null || true)" "$repo/packages/envoy")"
check "$case_name: bounds the build by 600 s" "$(is "$(bounded '--foreground -k 10 600 go build -o ')" 1)"
check "$case_name: starts and removes its Postgres with the program it built" "$(contains "$(cat "$case_dir/timeout.args")" "^--foreground -k 5 90 $case_dir/tmp/daemon-dispatch-skew\.[A-Za-z0-9]\{8\}/skew-postgres remove ")"
skew_postgres=$bin/skew-postgres

case_name='current explicit regex keeps unanchored Go selection'
run --daemon-ref current --dispatch-ref historical --run Alpha
expect_status 0
check "$case_name: includes both matching tests" "$(is "$(cat "$case_dir/out/verdict.tsv")" "$(row TestAlpha PASS 1 0 0; row TestAlphaExtra PASS 1 0 0)")"
check "$case_name: keeps daemon and Dispatch ownership" "$(is "$(cat "$case_dir/refs")" $'current\nhistorical')"
password=$(case_password)
check "two runs generate two different passwords" "$(is "$([ -n "$first_password" ] && [ -n "$password" ] && [ "$password" != "$first_password" ] && echo different)" different)"

for mode in missing skip fail short; do
  case_name="historical group with $mode results"
  run --daemon-ref historical --dispatch-ref current --group 2 --count 2
  expect_status 1
  case $mode in
    missing) want=$(row TestBeta MISSING 0 0 0) ;;
    skip) want=$(row TestBeta SKIP 0 0 2) ;;
    fail) want=$(row TestBeta FAIL 0 2 0) ;;
    short) want=$(row TestBeta MISSING 1 0 0) ;;
  esac
  check "$case_name: reports the member's actual verdict" "$(is "$(cat "$case_dir/out/verdict.tsv")" "$(row TestAlpha PASS 2 0 0; printf '%s\n' "$want")")"
  if [ "$mode" = fail ]; then
    check "$case_name: includes failed-test output" "$(contains "$output" 'fixture failure details')"
  fi
done
mode=pass

mode=sums-changed
# The repository's own Git settings must not hide the new file: this one hides untracked files.
git -C "$repo" config status.showUntrackedFiles no
mkdir -p "$repo/.git/info"
for hidden in untracked ignored; do
  case_name="a go test that added a sum to the Dispatch worktree, $hidden"
  [ "$hidden" = untracked ] || printf 'go.work.sum\n' >>"$repo/.git/info/exclude"
  run --daemon-ref historical --dispatch-ref current --group 2
  expect_status 3
  check "$case_name: says a build read a module that its own commit does not pin" "$(is "$(said 'daemon-dispatch-skew: go test changed these sums files, so a build read a module that its own commit does not pin:')" 1)"
  if [ "$hidden" = untracked ]; then want='dispatch: ?? go.work.sum'; else want='dispatch: !! go.work.sum'; fi
  check "$case_name: names the Dispatch worktree's new go.work.sum" "$(is "$(said "$want")" 1)"
  check "$case_name: fails with exit 3, not the verdict of a run whose tests failed" "$(is "$(said 'SKEW FAIL (exit 3)')" 1)"
  check "$case_name: prints no SKEW PASS" "$(is "$(said 'SKEW PASS')" 0)"
done
git -C "$repo" config --unset status.showUntrackedFiles
rm -f -- "$repo/.git/info/exclude"
mode=pass

mode=leak
case_name='a failed test that prints its database URL'
run --daemon-ref historical --dispatch-ref current --group 2
expect_status 1
check "$case_name: reports completed cleanup despite the failed test" "$(is "$(said 'daemon-dispatch-skew: cleanup status=0')" 1)"
password=$(case_password)
check "$case_name: keeps the failure details" "$(contains "$output" 'fixture failure details')"
r='\[redacted\]'
check "$case_name: prints the URL with its password redacted" "$(contains "$output" "connecting to postgres://postgres:$r@192\\.0\\.2\\.2:5432/")"
check "$case_name: keeps go test's standard error with its password redacted" "$(contains "$(cat "$case_dir/out/go-test.stderr.log" 2>/dev/null || true)" 'postgres:\[redacted\]@192\.0\.2\.2')"
check "$case_name: prints no copy of the password" "$(is "$(grep -cF -e "${password:-no password}" <<<"$output" || true)" 0)"
check "$case_name: writes no copy of the password under --out" "$(is "$(holds "${password:-no password}" "$case_dir/out")" 0)"
check "$case_name: generated a password to look for" "$(is "$(grep -Ec '^[0-9a-f]{32}$' <<<"$password")" 1)"
argv_clean

mode=connections-password
case_name='the max_connections query returns the database password'
run --daemon-ref historical --dispatch-ref current --group 2
expect_status 3
password=$(case_password)
check "$case_name: prints the rejected value with its password redacted" "$(contains "$output" 'allows \[redacted\] connections, want 1039')"
check "$case_name: prints no copy of the password" "$(is "$(grep -cF -e "${password:-no password}" <<<"$output" || true)" 0)"

mode=leak-file
case_name='a file under --out that holds the password'
run --daemon-ref historical --dispatch-ref current --group 2
expect_status 3
check "$case_name: names the file" "$(contains "$output" "generated database password is in $case_dir/out/planted.log")"
check "$case_name: ends with SKEW FAIL" "$(is "${output##*$'\n'}" 'SKEW FAIL (exit 3)')"
password=$(case_password)
argv_clean

mode=psql-leak
case_name='a psql diagnostic that holds the password'
run --daemon-ref historical --dispatch-ref current --group 2
expect_status 3
password=$(case_password)
check "$case_name: keeps the reason psql gave" "$(contains "$output" 'postgres:\[redacted\]@192\.0\.2\.2:5432/postgres failed: fixture refusal')"
check "$case_name: prints no copy of the password" "$(is "$(grep -cF -e "${password:-no password}" <<<"$output" || true)" 0)"
check "$case_name: generated a password to look for" "$(is "$(grep -Ec '^[0-9a-f]{32}$' <<<"$password")" 1)"
argv_clean
mode=pass

mode=cc
case_name='a Zig cc tool whose LEGION_ZIG the daemon tests remove'
CC=$tools/zig-cc.sh LEGION_ZIG=$tools/zig TEST_TMPDIR=$work run --daemon-ref historical --dispatch-ref current --group 2
expect_status 0
check "$case_name: gives go test a cc tool in its work directory" "$(contains "$(cat "$case_dir/go.cc" 2>/dev/null || true)" "^$case_dir/tmp/daemon-dispatch-skew\.[A-Za-z0-9]*/cc/zig-cc$")"
check "$case_name: that cc tool runs the Zig binary with LEGION_ZIG unset" "$(contains "$(cat "$case_dir/zig.args" 2>/dev/null || true)" '^cc -target [^ ]* probe\.c$')"
check "$case_name: names the cc tool it made" "$(contains "$output" '^cc       .*/cc/zig-cc runs .*/zig-cc\.sh with LEGION_ZIG=.*/zig$')"

case_name='a Zig cc tool without LEGION_ZIG'
CC=$tools/zig-cc.sh LEGION_ZIG='' run --daemon-ref historical --dispatch-ref current --group 2
expect_status 3
check "$case_name: names LEGION_ZIG" "$(contains "$output" 'LEGION_ZIG names, and LEGION_ZIG is empty')"
check "$case_name: starts no external command" "$(is "$(cat "$case_dir/calls")" '')"
mode=pass

mode=cc tmp_leaf='a b'
case_name='a Zig cc tool with a space in the scratch path'
CC=$tools/zig-cc.sh LEGION_ZIG=$tools/zig run --daemon-ref historical --dispatch-ref current --group 2
expect_status 3
check "$case_name: names the space, quote or backslash in the scratch path" "$(contains "$output" 'tmp/a b/daemon-dispatch-skew\.[A-Za-z0-9]* holds a space, a quote or a backslash')"
check "$case_name: starts no external command" "$(is "$(cat "$case_dir/calls")" '')"
mode=pass tmp_leaf=''

for mode in wal-flat wal-unreadable wal-garbage wal-password wal-unknown-password wal-after-unreadable wal-after-garbage \
  wal-after-password wal-after-unknown-password; do
  case_name="WAL readings: $mode"
  run --daemon-ref historical --dispatch-ref current --group 2
  expect_status 0
  case $mode in
    wal-flat) want=$'wal_lsn_before_go_test=0/16B3D28\nwal_lsn_after_go_test=0/16B3D28\nwal_bytes_during_go_test=0' order='psql psql go psql' ;;
    wal-unreadable)
      reason='UNKNOWN (psql exited 1: ERROR:  fixture: permission denied for function pg_current_wal_lsn)'
      want="wal_lsn_before_go_test=$reason"$'\nwal_lsn_after_go_test=UNKNOWN (no reading before go test)\nwal_bytes_during_go_test=UNKNOWN (no reading before go test)'
      order='psql psql go' ;;
    wal-garbage)
      want=$'wal_lsn_before_go_test=UNKNOWN (not an LSN: not an lsn)\nwal_lsn_after_go_test=UNKNOWN (no reading before go test)\nwal_bytes_during_go_test=UNKNOWN (no reading before go test)'
      order='psql psql go' ;;
    wal-password)
      want=$'wal_lsn_before_go_test=UNKNOWN (not an LSN: [redacted])\nwal_lsn_after_go_test=UNKNOWN (no reading before go test)\nwal_bytes_during_go_test=UNKNOWN (no reading before go test)'
      order='psql psql go' ;;
    wal-unknown-password)
      want=$'wal_lsn_before_go_test=UNKNOWN (not an LSN: UNKNOWN fixture: [redacted])\nwal_lsn_after_go_test=UNKNOWN (no reading before go test)\nwal_bytes_during_go_test=UNKNOWN (no reading before go test)'
      order='psql psql go' ;;
    wal-after-unreadable)
      reason='UNKNOWN (psql exited 2: psql: error: fixture: server closed the connection)'
      want=$'wal_lsn_before_go_test=0/16B3D28\n'"wal_lsn_after_go_test=$reason"$'\n'"wal_bytes_during_go_test=$reason"
      order='psql psql go psql' ;;
    wal-after-garbage)
      reason='UNKNOWN (not an LSN and a byte count: 0/1A0F000 12x)'
      want=$'wal_lsn_before_go_test=0/16B3D28\n'"wal_lsn_after_go_test=$reason"$'\n'"wal_bytes_during_go_test=$reason"
      order='psql psql go psql' ;;
    wal-after-password)
      reason='UNKNOWN (not an LSN and a byte count: 0/1A0F000 [redacted])'
      want=$'wal_lsn_before_go_test=0/16B3D28\n'"wal_lsn_after_go_test=$reason"$'\n'"wal_bytes_during_go_test=$reason"
      order='psql psql go psql' ;;
    wal-after-unknown-password)
      reason='UNKNOWN (not an LSN and a byte count: UNKNOWN fixture: [redacted])'
      want=$'wal_lsn_before_go_test=0/16B3D28\n'"wal_lsn_after_go_test=$reason"$'\n'"wal_bytes_during_go_test=$reason"
      order='psql psql go psql' ;;
  esac
  check "$case_name: records the WAL readings it could take and names the others UNKNOWN" "$(is "$(wal_lines)" "$want")"
  check "$case_name: queries the WAL only around go test" "$(is "$(grep -xE 'psql|go' "$case_dir/calls" | paste -sd ' ')" "$order")"
done
mode=pass

for mode in pg-start-hang psql-hang context-hang pg-remove-hang; do
  case_name="a hanging call: $mode"
  docker_host='' container_left=false
  [ "$mode" != context-hang ] || docker_host=none
  [ "$mode" != pg-remove-hang ] || container_left=true
  run --daemon-ref historical --dispatch-ref current --group 2
  case $mode in
    pg-start-hang)
      expect_status 3
      check "$case_name: names the timed-out start" "$(contains "$output" 'could not start daemon-dispatch-skew-[0-9a-f-]* (skew-postgres start exited 124)$')"
      check "$case_name: runs no go test" "$(is "$(grep -cx go "$case_dir/calls" || true)" 0)"
      check "$case_name: still removes the container" "$(is "$(bounded "--foreground -k 5 90 $bin/skew-postgres remove ")" 1)" ;;
    psql-hang)
      expect_status 3
      check "$case_name: names the unreachable address" "$(contains "$output" '192\.0\.2\.2:5432, .* could not be reached from this process')" ;;
    context-hang)
      expect_status 3
      check "$case_name: bounds docker context inspect by 30 s" "$(is "$(bounded '--foreground -k 2 30 docker context inspect ')" 1)"
      check "$case_name: names the unread endpoint" "$(contains "$output" "could not read the current Docker context's endpoint")"
      check "$case_name: starts no container" "$(is "$(grep -cx go "$case_dir/calls" || true):$(test -e "$case_dir/skew-postgres.args" && echo started || echo none)" 0:none)" ;;
    pg-remove-hang)
      expect_status 3
      check "$case_name: names the container it could not remove" "$(contains "$output" 'could not remove the container daemon-dispatch-skew-[0-9a-f-]*$')"
      check "$case_name: ends with SKEW FAIL" "$(is "${output##*$'\n'}" 'SKEW FAIL (exit 3)')" ;;
  esac
  check "$case_name: runs every skew-postgres and psql call under timeout" "$(contains "$(unbounded)" '^\([0-9]*\) skew-postgres and psql calls, \1 under timeout$')"
done
mode=pass docker_host='' container_left=false

mode=pg-start-fail
case_name='a Postgres start that fails its checks'
run --daemon-ref historical --dispatch-ref current --group 2
expect_status 3
check "$case_name: names the failed start" "$(contains "$output" 'could not start daemon-dispatch-skew-[0-9a-f-]* (skew-postgres start exited 1)$')"
check "$case_name: keeps the reason skew-postgres gave" "$(is "$(said 'skew-postgres: verification failed: fixture Memory')" 1)"
check "$case_name: runs no go test" "$(is "$(grep -cx go "$case_dir/calls" || true)" 0)"
check "$case_name: still removes the container" "$(is "$(bounded "--foreground -k 5 90 $bin/skew-postgres remove ")" 1)"

mode=pg-start-garbage
case_name='a Postgres start that prints no address'
run --daemon-ref historical --dispatch-ref current --group 2
expect_status 3
check "$case_name: names what it printed" "$(contains "$output" 'skew-postgres start of daemon-dispatch-skew-[0-9a-f-]* printed other than one id=<64 hexadecimal digits> line and one address= line$')"
check "$case_name: runs no psql and no go test" "$(is "$(grep -cxE 'psql|go' "$case_dir/calls" || true)" 0)"
check "$case_name: still removes the container" "$(is "$(bounded "--foreground -k 5 90 $bin/skew-postgres remove ")" 1)"

mode=pg-remove-fail container_left=true
case_name='a removal that fails'
run --daemon-ref historical --dispatch-ref current --group 2
expect_status 3
check "$case_name: keeps the reason skew-postgres gave" "$(is "$(said "skew-postgres: could not remove $(arg_after --name): fixture refusal")" 1)"
check "$case_name: names the container it could not remove" "$(contains "$output" 'could not remove the container daemon-dispatch-skew-[0-9a-f-]*$')"
check "$case_name: ends with SKEW FAIL" "$(is "${output##*$'\n'}" 'SKEW FAIL (exit 3)')"
mode=pass container_left=false

case_name='an --out directory that cannot be listed'
out_setup=existing extra_path=$work/find-fails
run --daemon-ref historical --dispatch-ref current --group 2
expect_status 3
check "$case_name: says it could not list --out" "$(contains "$output" "UNKNOWN: could not list --out $case_dir/out (find exited 1)")"
check "$case_name: starts no external command" "$(is "$(cat "$case_dir/calls")" '')"
out_setup='' extra_path=''

case_name='an --out directory that holds a file'
out_setup=nonempty
run --daemon-ref historical --dispatch-ref current --group 2
expect_status 2
check "$case_name: refuses it" "$(contains "$output" "--out is not empty: $case_dir/out")"
check "$case_name: starts no external command" "$(is "$(cat "$case_dir/calls")" '')"
out_setup=''

case_name='a worktree registry that cannot be read at cleanup'
extra_path=$work/registry-fails registry_check=false
run --daemon-ref historical --dispatch-ref current --group 2
expect_status 3
check "$case_name: says the registry is UNKNOWN" "$(contains "$output" 'UNKNOWN: could not read the worktree registry of .*, so cannot tell whether .*/daemon is still registered')"
check "$case_name: ends with SKEW FAIL" "$(is "${output##*$'\n'}" 'SKEW FAIL (exit 3)')"
git -C "$repo" worktree prune
check "$case_name: leaves only registrations that git can prune" "$(is "$(git -C "$repo" worktree list --porcelain | grep '^worktree ')" "worktree $(git -C "$repo" rev-parse --show-toplevel)")"
extra_path='' registry_check=true

case_name='a scratch path that cannot be resolved'
extra_path=$work/scratch-dangles
run --daemon-ref historical --dispatch-ref current --group 2
expect_status 3
check "$case_name: names the scratch path" "$(contains "$output" 'could not resolve the scratch directory .*/daemon-dispatch-skew\.dangling$')"
check "$case_name: starts no external command" "$(is "$(cat "$case_dir/calls")" '')"
extra_path=''

case_name='a run under bash -x'
bash_flags=(-x)
run --daemon-ref historical --dispatch-ref current --group 2
bash_flags=()
expect_status 0
password=$(case_password)
check "$case_name: turns tracing off at its third line" "$(is "$(grep -c '^+' <<<"$output" || true)" 2)"
check "$case_name: prints no copy of the password" "$(is "$(grep -cF -e "${password:-no password}" <<<"$output" || true)" 0)"
check "$case_name: generated a password to look for" "$(is "$(grep -Ec '^[0-9a-f]{32}$' <<<"$password")" 1)"

mode=missing
case_name='local regex judges observed results without an expected-name list'
run --daemon-ref current --dispatch-ref historical --run '^Test(Alpha|Beta)$'
expect_status 0
check "$case_name: does not invent the absent member" "$(is "$(cat "$case_dir/out/verdict.tsv")" "$(row TestAlpha PASS 1 0 0)")"
mode=pass

case_name='local regex with no observed result'
run --daemon-ref current --dispatch-ref historical --run NoSuchTest
expect_status 1
check "$case_name: cannot prove a pass" "$(contains "$output" 'SUMMARY UNKNOWN')"
check "$case_name: writes go test's exit status 0 to go-test.exit" "$(is "$(exit_file)" 0)"
check "$case_name: is accepted as the failure arm" "$(is "$(decide)" accepted)"

mode=text-exit
case_name='go prints a text line "go test exited 0" and then exits 1 with no event'
run --daemon-ref current --dispatch-ref historical --run '^$'
expect_status 1
check "$case_name: keeps go's text line in its log" "$(is "$(said 'go test exited 0')" 1)"
check "$case_name: says SUMMARY UNKNOWN and SKEW FAIL" "$(is "$(said 'SUMMARY UNKNOWN: no test reported a result'):$(said 'SKEW FAIL')" 1:1)"
check "$case_name: writes go test's own exit status 1 to go-test.exit" "$(is "$(exit_file)" 1)"
check "$case_name: is refused as the failure arm" "$(is "$(decide)" refused)"
check "$case_name: names go-test.exit in the refusal" "$(contains "$(cat "$case_dir/decision")" 'go test exited 1, not 0')"

mode=spoof
case_name='a skipped test whose package output spoofs the empty arm and exits 0'
run --daemon-ref current --dispatch-ref historical --run '^$'
expect_status 1
check "$case_name: keeps the spoofed lines in its log" "$(is "$(said 'SUMMARY UNKNOWN: no test reported a result')" 1)"
check "$case_name: writes go test's exit status 0 to go-test.exit" "$(is "$(exit_file)" 0)"
check "$case_name: names the skipped test in verdict.tsv" "$(is "$(cat "$case_dir/out/verdict.tsv")" "$(row TestSpoof SKIP 0 0 1)")"
check "$case_name: is refused as the failure arm" "$(is "$(decide)" refused)"
check "$case_name: names verdict.tsv in the refusal" "$(contains "$(cat "$case_dir/decision")" 'verdict.tsv names a test')"

mode=go-error
case_name='nonzero Go exit despite passing test events'
run --daemon-ref current --dispatch-ref historical --run '^TestAlpha$'
expect_status 1
check "$case_name: writes go test's exit status 1 to go-test.exit" "$(is "$(exit_file)" 1)"
mode=pass

prebuilt=(--test-binary "$work/test-binary" --prebuilt-envoy "$work/envoy")
tested=github.com/sjawhar/legion/daemon/internal/daemon
mode=binary-broker-scratch
case_name='the prebuilt form: a test binary whose named test passes'
LEGION_TEST_BUILD_BAZEL=1 run --daemon-ref historical --dispatch-ref current --run '^TestAlpha$' "${prebuilt[@]}"
expect_status 0
check "$case_name: says SKEW PASS" "$(is "$(said 'SKEW PASS')" 1)"
check "$case_name: writes the binary's exit status 0 to test-binary.exit" "$(is "$(binary_exit_file)" 0)"
check "$case_name: says that the binary and the converter exited 0" "$(is "$(said 'test binary exited 0; go tool test2json exited 0')" 1)"
check "$case_name: records a pass of TestAlpha in verdict.tsv" "$(is "$(cat "$case_dir/out/verdict.tsv")" "$(row TestAlpha PASS 1 0 0)")"
check "$case_name: runs the binary in the daemon worktree's package directory" "$(contains "$(sed -n 1p "$case_dir/binary.env")" '/daemon/packages/daemon/internal/daemon$')"
check "$case_name: gives the binary the prebuilt Dispatch, no LEGION_TEST_BUILD_BAZEL and GOPROXY=off" "$(is "$(sed -n '2,4p' "$case_dir/binary.env")" "$(realpath "$work/envoy")"$'\n'unset$'\n'off)"
check "$case_name: gives the binary the test2json flags and the selector" "$(contains "$(sed -n 5p "$case_dir/binary.env")" '^-test.v=test2json -test.paniconexit0 -test.timeout=60m -test.count=1 -test.run \^TestAlpha\$$')"
mode=binary-none
case_name='the prebuilt form: a test binary that matches no test'
run --daemon-ref historical --dispatch-ref current --run '^$' "${prebuilt[@]}"
expect_status 1
check "$case_name: says SUMMARY UNKNOWN and SKEW FAIL" "$(is "$(said 'SUMMARY UNKNOWN: no test reported a result'):$(said 'SKEW FAIL')" 1:1)"
check "$case_name: writes the binary's exit status 0 to test-binary.exit" "$(is "$(binary_exit_file)" 0)"
check "$case_name: is accepted as the failure arm" "$(is "$(decide test-binary)" accepted)"
mode=binary-exit7
case_name='the prebuilt form: a test binary that prints a passing test and PASS, then exits 7'
run --daemon-ref historical --dispatch-ref current --run '^TestAlpha$' "${prebuilt[@]}"
expect_status 1
check "$case_name: writes the binary's own exit status 7 to test-binary.exit" "$(is "$(binary_exit_file)" 7)"
check "$case_name: says that the binary exited 7 and the converter 1, and SKEW FAIL" "$(is "$(said 'test binary exited 7; go tool test2json exited 1'):$(said 'SKEW FAIL')" 1:1)"
check "$case_name: holds a package fail event" "$(is "$(jq -r 'select(.Test == null and .Action == "fail") | .Package' "$case_dir/out/test-binary.json" 2>&1 | paste -sd ' ')" "$tested")"
printf '%s\n' "$output" >"$case_dir/script.log"
check "$case_name: gives a failure record line for the package" "$(contains "$(bash "$repository/scripts/e2e/daemon-dispatch-skew-go-failures.sh" --status 7 --package "$tested" "$case_dir/script.log" "$case_dir/out/test-binary.json")" "^FAILED package $tested")"
check "$case_name: is refused as the failure arm" "$(is "$(decide test-binary)" refused)"
check "$case_name: names test-binary.exit in the refusal" "$(contains "$(cat "$case_dir/decision")" 'the test binary exited 7, not 0')"
cp "$repo/scripts/e2e/daemon-dispatch-skew.sh" "$work/skew-kept.sh"
sed 's/|| status=\$value$/|| status=${statuses[0]}/' "$work/skew-kept.sh" >"$repo/scripts/e2e/daemon-dispatch-skew.sh"
check 'control: the copy takes the status from the converter' "$(is "$(cmp -s "$work/skew-kept.sh" "$repo/scripts/e2e/daemon-dispatch-skew.sh" && echo same || echo changed)" changed)"
case_name='control: the exit-7 binary under a copy that takes the status from the converter'
run --daemon-ref historical --dispatch-ref current --run '^TestAlpha$' "${prebuilt[@]}"
check "$case_name: writes 1, not 7, so the exit-7 check above fails on it" "$(is "$(binary_exit_file)" 1)"
cp "$work/skew-kept.sh" "$repo/scripts/e2e/daemon-dispatch-skew.sh"
mode=pass
case_name='the prebuilt form with --job'
run --daemon-ref historical --dispatch-ref current --run '^TestAlpha$' --job "${prebuilt[@]}"
expect_status 2
check "$case_name: is refused" "$(is "$(said 'daemon-dispatch-skew: --test-binary and --prebuilt-envoy run in local mode, not with --job')" 1)"
case_name='a test binary without a prebuilt Dispatch'
run --daemon-ref historical --dispatch-ref current --run '^TestAlpha$' --test-binary "$work/test-binary"
expect_status 2
check "$case_name: is refused" "$(is "$(said 'daemon-dispatch-skew: --test-binary and --prebuilt-envoy go together')" 1)"

trees=$work/trees
historical_commit=$(git -C "$repo" rev-parse historical)
current_commit=$(git -C "$repo" rev-parse current)
for ref in historical current; do
  commit=$(git -C "$repo" rev-parse "$ref")
  mkdir -p "$trees/$commit"
  git -C "$repo" archive "$commit" | tar -xf - -C "$trees/$commit"
  printf '%s tree\n' "$ref" >"$trees/$commit/tree-marker"
done
for copy in writable changed swapped unreadable; do cp -R "$trees" "$work/trees-$copy"; done
cp -rs "$trees" "$work/trees-linked"
printf 'example.com/pinned v1.0.0 h1:changed=\n' >"$work/trees-changed/$current_commit/packages/envoy/go.sum"
rm -rf -- "${work:?}/trees-swapped/$historical_commit"
cp -R "$trees/$current_commit" "$work/trees-swapped/$historical_commit"
chmod -R 0555 "$trees"
real_trees=$(realpath "$trees")
tree_state() { (cd "$trees" && find . -printf '%y %m %p %l\n' | LC_ALL=C sort && find . -type f -print0 | LC_ALL=C sort -z | xargs -0 sha256sum); }
trees_before=$(tree_state)
with_trees=("${prebuilt[@]}" --prebuilt-trees "$trees")
mode=binary-pass
case_name='the prebuilt form with --prebuilt-trees: a test binary whose named test passes'
run --daemon-ref historical --dispatch-ref current --run '^TestAlpha$' "${with_trees[@]}"
expect_status 0
check "$case_name: says SKEW PASS" "$(is "$(said 'SKEW PASS')" 1)"
check "$case_name: runs the binary in the package directory of the daemon tree, in place" "$(is "$(sed -n 1p "$case_dir/binary.env")" "$real_trees/$historical_commit/packages/daemon/internal/daemon")"
check "$case_name: gives the binary the Dispatch tree in place" "$(is "$(sed -n 6p "$case_dir/binary.env")" 'current tree')"
check "$case_name: makes no worktree and runs no tar" "$(is "$(grep -cx worktree "$case_dir/argv/git.args"):$(test -e "$case_dir/argv/tar.args" && echo tar || echo 'no tar')" '0:no tar')"
check "$case_name: leaves both read-only trees as they were" "$(is "$(tree_state)" "$trees_before")"
check "$case_name: prints the steps without worktrees-removed" "$(is "$(steps)" 'local-start worktrees-start worktrees-done omp-done pg-started wal-before-done tests-done cleanup-start pg-removed cleanup-done')"
git -C "$repo" symbolic-ref HEAD refs/heads/unborn
case_name="the prebuilt form with --prebuilt-trees in a repository whose HEAD names no commit, as the launcher's does"
run --daemon-ref historical --dispatch-ref current --run '^TestAlpha$' "${with_trees[@]}"
expect_status 0
check "$case_name: says SKEW PASS and names no sums file" "$(is "$(said 'SKEW PASS'):$(grep -cE '^(daemon|dispatch): ' <<<"$output")" 1:0)"
sed "s/'' | ?' '\\*) ;;/'') ;;/" "$work/skew-kept.sh" >"$repo/scripts/e2e/daemon-dispatch-skew.sh"
check 'control: the copy keeps the status lines that compare the index with HEAD' "$(is "$(grep -cF "'' | ?' '*) ;;" "$repo/scripts/e2e/daemon-dispatch-skew.sh")" 0)"
case_name='control: the passing test binary under that copy, in a repository whose HEAD names no commit'
run --daemon-ref historical --dispatch-ref current --run '^TestAlpha$' "${with_trees[@]}"
check "$case_name: fails the check of the daemon tree, so the pass above needs a check of the trees against the index alone" "$(is "$status:$(grep -cF "daemon-dispatch-skew: $real_trees/$historical_commit is no tree of $historical_commit: where " <<<"$output")" 3:1)"
cp "$work/skew-kept.sh" "$repo/scripts/e2e/daemon-dispatch-skew.sh"
git -C "$repo" symbolic-ref HEAD refs/heads/main
case_name='the prebuilt form with --prebuilt-trees of a link to each file'
run --daemon-ref historical --dispatch-ref current --run '^TestAlpha$' "${prebuilt[@]}" --prebuilt-trees "$work/trees-linked"
expect_status 0
check "$case_name: says SKEW PASS" "$(is "$(said 'SKEW PASS')" 1)"
check "$case_name: runs the binary in the directory that holds the files, not in the links" "$(is "$(sed -n 1p "$case_dir/binary.env")" "$real_trees/$historical_commit/packages/daemon/internal/daemon")"
test2json=$TEST_SRCDIR/${SKEW_TEST_TEST2JSON:?the test names the prebuilt test2json in SKEW_TEST_TEST2JSON}
mkdir -p "$work/converter"
printf '#!/bin/sh\nprintf "%%s\\n" "$@" >>"${FIXTURE_CASE:?}/test2json.args"\nexec %q "$@"\n' "$test2json" >"$work/converter/test2json"
chmod +x "$work/converter/test2json"
with_converter=("${with_trees[@]}" --test2json "$work/converter/test2json")
case_name='the prebuilt form with --test2json: a test binary whose named test passes'
run --daemon-ref historical --dispatch-ref current --run '^TestAlpha$' "${with_converter[@]}"
expect_status 0
check "$case_name: says SKEW PASS" "$(is "$(said 'SKEW PASS')" 1)"
check "$case_name: says that the binary and the prebuilt test2json exited 0" "$(is "$(said 'test binary exited 0; test2json exited 0')" 1)"
check "$case_name: runs the file that --test2json names, with -t and the daemon package" "$(is "$(sed -n 1,3p "$case_dir/test2json.args" 2>&1)" $'-t\n-p\n'"$tested")"
check "$case_name: records a pass of TestAlpha in verdict.tsv" "$(is "$(cat "$case_dir/out/verdict.tsv")" "$(row TestAlpha PASS 1 0 0)")"
mode=binary-exit7
case_name='the prebuilt form with --test2json: a test binary that prints a passing test and PASS, then exits 7'
run --daemon-ref historical --dispatch-ref current --run '^TestAlpha$' "${with_converter[@]}"
expect_status 1
check "$case_name: writes the binary's own exit status 7 to test-binary.exit" "$(is "$(binary_exit_file)" 7)"
check "$case_name: says that the binary exited 7 and the prebuilt test2json 1, and SKEW FAIL" "$(is "$(said 'test binary exited 7; test2json exited 1'):$(said 'SKEW FAIL')" 1:1)"
mode=pass
case_name='--test2json without a test binary'
run --daemon-ref historical --dispatch-ref current --run '^TestAlpha$' --test2json "$test2json"
expect_status 2
check "$case_name: is refused" "$(is "$(said 'daemon-dispatch-skew: --test2json goes with --test-binary and --prebuilt-envoy')" 1)"
check "$case_name: starts no external command" "$(is "$(cat "$case_dir/calls")" '')"
case_name='--test2json that is no executable file'
run --daemon-ref historical --dispatch-ref current --run '^TestAlpha$' "${prebuilt[@]}" --test2json "$work/envoy"
expect_status 2
check "$case_name: is refused" "$(is "$(said "daemon-dispatch-skew: --test2json is no executable file: $work/envoy")" 1)"
check "$case_name: starts no external command" "$(is "$(cat "$case_dir/calls")" '')"
mode=binary-sums
case_name='the prebuilt form with --prebuilt-trees: a test binary that changes the go.sum of the Dispatch tree'
run --daemon-ref historical --dispatch-ref current --run '^TestAlpha$' "${prebuilt[@]}" --prebuilt-trees "$work/trees-writable"
expect_status 3
check "$case_name: names the changed go.sum of the Dispatch tree alone" "$(is "$(grep -E '^(daemon|dispatch): ' <<<"$output")" 'dispatch:  M packages/envoy/go.sum')"
check "$case_name: fails with exit 3" "$(is "$(said 'SKEW FAIL (exit 3)')" 1)"
mode=binary-pass
case_name='the prebuilt form with --prebuilt-trees: a Dispatch tree whose go.sum differs from its commit'
run --daemon-ref historical --dispatch-ref current --run '^TestAlpha$' "${prebuilt[@]}" --prebuilt-trees "$work/trees-changed"
expect_status 3
check "$case_name: names that go.sum alone" "$(is "$(grep -E '^(daemon|dispatch): ' <<<"$output")" 'dispatch:  M packages/envoy/go.sum')"
sed '/GIT_INDEX_FILE=\$index git -C "\$root" read-tree/d' "$work/skew-kept.sh" >"$repo/scripts/e2e/daemon-dispatch-skew.sh"
check 'control: the copy reads no tree into the scratch index' "$(is "$(grep -c 'GIT_INDEX_FILE=$index git -C "$root" read-tree' "$repo/scripts/e2e/daemon-dispatch-skew.sh")" 0)"
case_name='control: the passing test binary under a copy that reads no tree into the scratch index'
run --daemon-ref historical --dispatch-ref current --run '^TestAlpha$' "${with_trees[@]}"
check "$case_name: fails the check of the daemon tree, so the pass above needs the index" "$(is "$status:$(said "daemon-dispatch-skew: $real_trees/$historical_commit is no tree of $historical_commit: where $historical_commit and $current_commit differ, git status lists ?? packages/daemon/fixture; ?? packages/daemon/internal/daemon/test_groups.bzl")" 3:1)"
sed 's/ -c core\.fileMode=false / /' "$work/skew-kept.sh" >"$repo/scripts/e2e/daemon-dispatch-skew.sh"
check 'control: the copy compares the modes of the files' "$(is "$(grep -c 'core.fileMode=false' "$repo/scripts/e2e/daemon-dispatch-skew.sh")" 0)"
case_name='control: the passing test binary under a copy that compares the modes of the read-only trees'
run --daemon-ref historical --dispatch-ref current --run '^TestAlpha$' "${with_trees[@]}"
check "$case_name: fails the check of the daemon tree, so the pass above needs core.fileMode=false" "$(is "$status:$(said "daemon-dispatch-skew: $real_trees/$historical_commit is no tree of $historical_commit: where $historical_commit and $current_commit differ, git status lists  M packages/daemon/fixture;  M packages/daemon/internal/daemon/test_groups.bzl")" 3:1)"
sed 's/for tree in "\${worktrees\[@\]}"; do/for tree in "$daemon_tree" "$dispatch_tree"; do/' "$work/skew-kept.sh" >"$repo/scripts/e2e/daemon-dispatch-skew.sh"
check 'control: the copy takes the trees for worktrees in its cleanup' "$(is "$(grep -c 'for tree in "$daemon_tree" "$dispatch_tree"; do' "$repo/scripts/e2e/daemon-dispatch-skew.sh")" 1)"
case_name='control: the passing test binary under a copy whose cleanup takes the trees for worktrees'
run --daemon-ref historical --dispatch-ref current --run '^TestAlpha$' "${with_trees[@]}"
check "$case_name: fails, so the pass above needs a cleanup that leaves the trees alone" "$(is "$status:$(grep -c 'exists but git lists no worktree there$' <<<"$output")" 3:2)"
cp "$work/skew-kept.sh" "$repo/scripts/e2e/daemon-dispatch-skew.sh"
case_name='the prebuilt form with --prebuilt-trees: a daemon tree of the Dispatch commit'
run --daemon-ref historical --dispatch-ref current --run '^TestAlpha$' "${prebuilt[@]}" --prebuilt-trees "$work/trees-swapped"
expect_status 3
check "$case_name: names the file that is not the daemon commit's" "$(is "$(said "daemon-dispatch-skew: $(realpath "$work/trees-swapped")/$historical_commit/packages/daemon/fixture is not the packages/daemon/fixture of $historical_commit, so $(realpath "$work/trees-swapped")/$historical_commit is no tree of $historical_commit")" 1)"
check "$case_name: runs no test binary and finishes its cleanup" "$(is "$(test -e "$case_dir/binary.env" && echo ran || echo 'not run'):$(steps)" 'not run:local-start worktrees-start cleanup-start cleanup-done')"
later_commit() {
  local index=$work/$1.index blob
  GIT_INDEX_FILE=$index git -C "$repo" read-tree historical
  blob=$(printf '%s\n' "$1" | git -C "$repo" hash-object -w --stdin)
  GIT_INDEX_FILE=$index git -C "$repo" update-index --add --cacheinfo "100644,$blob,packages/later"
  git -C "$repo" branch "$1" "$(git -C "$repo" commit-tree -p historical -m "$1" "$(GIT_INDEX_FILE=$index git -C "$repo" write-tree)")"
  git -C "$repo" rev-parse "$1"
}
later_a=$(later_commit later-a)
later_b=$(later_commit later-b)
later=$work/trees-later
for commit in "$later_a" "$later_b" "$historical_commit"; do
  mkdir -p "$later/$commit"
  git -C "$repo" archive "$commit" | tar -xf - -C "$later/$commit"
done
link_trees() {
  local dir=$work/$1
  mkdir -p "$dir"
  shift
  while [ "$#" -gt 0 ]; do
    ln -s "$later/$2" "$dir/$1"
    shift 2
  done
}
link_trees later-right "$later_a" "$later_a" "$later_b" "$later_b"
link_trees later-swapped "$later_a" "$later_b" "$later_b" "$later_a"
link_trees later-missing "$later_a" "$historical_commit" "$historical_commit" "$historical_commit"
link_trees later-extra "$later_a" "$later_a" "$historical_commit" "$later_a"
real_later=$(realpath "$later")
case_name='the prebuilt form with --prebuilt-trees of two commits that share their first file'
run --daemon-ref later-a --dispatch-ref later-b --run '^TestAlpha$' "${prebuilt[@]}" --prebuilt-trees "$work/later-right"
expect_status 0
check "$case_name: says SKEW PASS" "$(is "$(said 'SKEW PASS')" 1)"
check "$case_name: runs the binary in the package directory of the daemon commit's tree" "$(is "$(sed -n 1p "$case_dir/binary.env")" "$real_later/$later_a/packages/daemon/internal/daemon")"
case_name='the prebuilt form with --prebuilt-trees: the trees of two commits that share their first file, swapped'
run --daemon-ref later-a --dispatch-ref later-b --run '^TestAlpha$' "${prebuilt[@]}" --prebuilt-trees "$work/later-swapped"
expect_status 3
check "$case_name: names the file where the daemon tree is not the daemon commit's" "$(is "$(said "daemon-dispatch-skew: $(realpath "$work/later-swapped")/$later_a is no tree of $later_a: where $later_a and $later_b differ, git status lists  M packages/later")" 1)"
check "$case_name: runs no test binary and finishes its cleanup" "$(is "$(test -e "$case_dir/binary.env" && echo ran || echo 'not run'):$(steps)" 'not run:local-start worktrees-start cleanup-start cleanup-done')"
case_name='the prebuilt form with --prebuilt-trees: a daemon tree that lacks a file of its commit'
run --daemon-ref later-a --dispatch-ref historical --run '^TestAlpha$' "${prebuilt[@]}" --prebuilt-trees "$work/later-missing"
expect_status 3
check "$case_name: names the file it lacks" "$(is "$(said "daemon-dispatch-skew: $(realpath "$work/later-missing")/$later_a is no tree of $later_a: where $later_a and $historical_commit differ, git status lists  D packages/later")" 1)"
case_name='the prebuilt form with --prebuilt-trees: a Dispatch tree that holds a file its commit lacks'
run --daemon-ref later-a --dispatch-ref historical --run '^TestAlpha$' "${prebuilt[@]}" --prebuilt-trees "$work/later-extra"
expect_status 3
check "$case_name: names the file its commit lacks" "$(is "$(said "daemon-dispatch-skew: $(realpath "$work/later-extra")/$historical_commit is no tree of $historical_commit: where $historical_commit and $later_a differ, git status lists ?? packages/later")" 1)"
sed 's/^  \[ -z "\$changed" \] ||$/  true ||/' "$work/skew-kept.sh" >"$repo/scripts/e2e/daemon-dispatch-skew.sh"
check 'control: the copy takes each prebuilt tree without its comparison where the two commits differ' "$(is "$(grep -c '^  true ||$' "$repo/scripts/e2e/daemon-dispatch-skew.sh"):$(grep -c '^  true ||$' "$work/skew-kept.sh")" 1:0)"
case_name='control: the swapped trees of two commits that share their first file, under that copy'
run --daemon-ref later-a --dispatch-ref later-b --run '^TestAlpha$' "${prebuilt[@]}" --prebuilt-trees "$work/later-swapped"
check "$case_name: pass, and run the binary in the tree of the Dispatch commit, so the refusal above needs the comparison" "$(is "$status:$(said 'SKEW PASS'):$(sed -n 1p "$case_dir/binary.env")" "0:1:$real_later/$later_b/packages/daemon/internal/daemon")"
cp "$work/skew-kept.sh" "$repo/scripts/e2e/daemon-dispatch-skew.sh"
chmod 0000 "$work/trees-unreadable/$current_commit"
case_name='the prebuilt form with --prebuilt-trees: a Dispatch tree that cannot be read'
run --daemon-ref historical --dispatch-ref current --run '^TestAlpha$' "${prebuilt[@]}" --prebuilt-trees "$work/trees-unreadable"
expect_status 3
check "$case_name: names the tree it could not read" "$(is "$(said "daemon-dispatch-skew: could not read packages/daemon/fixture in the prebuilt tree $(realpath "$work/trees-unreadable")/$current_commit")" 1)"
check "$case_name: runs no test binary, finishes its cleanup and fails with exit 3" "$(is "$(test -e "$case_dir/binary.env" && echo ran || echo 'not run'):$(steps):$(said 'SKEW FAIL (exit 3)')" 'not run:local-start worktrees-start cleanup-start cleanup-done:1')"
chmod 0755 "$work/trees-unreadable/$current_commit"
check "$case_name: leaves the tree in place" "$(is "$(cat "$work/trees-unreadable/$current_commit/tree-marker")" 'current tree')"
mode=pass
case_name='--prebuilt-trees without a test binary'
run --daemon-ref historical --dispatch-ref current --run '^TestAlpha$' --prebuilt-trees "$trees"
expect_status 2
check "$case_name: is refused" "$(is "$(said 'daemon-dispatch-skew: --prebuilt-trees goes with --test-binary and --prebuilt-envoy')" 1)"
case_name='--prebuilt-trees that is no directory'
run --daemon-ref historical --dispatch-ref current --run '^TestAlpha$' "${prebuilt[@]}" --prebuilt-trees "$trees/$current_commit/tree-marker"
expect_status 2
check "$case_name: is refused" "$(is "$(said "daemon-dispatch-skew: --prebuilt-trees is no directory: $trees/$current_commit/tree-marker")" 1)"
mkdir -p "$work/one-tree"
ln -s "$trees/$historical_commit" "$work/one-tree/"
case_name='--prebuilt-trees that lacks the tree of the Dispatch commit'
run --daemon-ref historical --dispatch-ref current --run '^TestAlpha$' "${prebuilt[@]}" --prebuilt-trees "$work/one-tree"
expect_status 2
check "$case_name: is refused by the missing tree" "$(is "$(said "daemon-dispatch-skew: --prebuilt-trees holds no directory $current_commit: $(realpath "$work/one-tree")")" 1)"
check "$case_name: starts no external command" "$(is "$(cat "$case_dir/calls")" '')"

for selector in neither both zero negative fractional text; do
  case_name="invalid selector: $selector"
  case $selector in
    neither) args=() ;;
    both) args=(--group 1 --run Alpha) ;;
    zero) args=(--group 0) ;;
    negative) args=(--group -1) ;;
    fractional) args=(--group 1.5) ;;
    text) args=(--group other) ;;
  esac
  run --daemon-ref historical --dispatch-ref current "${args[@]}"
  expect_status 2
  check "$case_name: starts no external command" "$(is "$(cat "$case_dir/calls")" '')"
done

case_name='invalid count'
run --daemon-ref current --dispatch-ref historical --run Alpha --count 0
expect_status 2
check "$case_name: starts no external command" "$(is "$(cat "$case_dir/calls")" '')"

case_name='Job rejects a subtest regex'
run --daemon-ref current --dispatch-ref current --run TestAlpha/subtest --job
expect_status 2
check "$case_name: starts no external command" "$(is "$(cat "$case_dir/calls")" '')"

mode=term-burst
case_name='a burst of TERMs to the script alone as its PostgreSQL start returns'
run --daemon-ref historical --dispatch-ref current --group 2
expect_status 143
check "$case_name: runs its cleanup to the end" "$(is "${output##*$'\n'}" 'SKEW FAIL (exit 143)')"
mode=pass

case_name='a mutant that starts its Postgres with max_connections=100'
sed 's/-c max_connections=1039 /-c max_connections=100 /' "$repository/scripts/e2e/daemon-dispatch-skew.sh" >"$repo/scripts/e2e/daemon-dispatch-skew.sh"
run --daemon-ref historical --dispatch-ref current --group 2
check "$case_name: is the mutant" "$(is "$(grep -c -- '-c max_connections=100 ' "$repo/scripts/e2e/daemon-dispatch-skew.sh")" 1)"
check "$case_name: fails the check of the six server settings" "$(is "$(server_args_kept)" false)"
cp "$repository/scripts/e2e/daemon-dispatch-skew.sh" "$repo/scripts/e2e/"

blob=$(git -C "$repo" rev-parse "historical:$groups")
rm -f -- "$repo/.git/objects/${blob:0:2}/${blob:2}"
case_name='a declared but unreadable group blob is not absent'
run --daemon-ref historical --dispatch-ref current --group 2
expect_status 3
check "$case_name: starts no external command" "$(is "$(cat "$case_dir/calls")" '')"

tree=$(git -C "$repo" rev-parse historical:packages/daemon/internal/daemon)
rm -f -- "$repo/.git/objects/${tree:0:2}/${tree:2}"
case_name='an unreadable declaration tree is not absent'
run --daemon-ref historical --dispatch-ref current --group 2
expect_status 3
check "$case_name: starts no external command" "$(is "$(cat "$case_dir/calls")" '')"

summary 'daemon-dispatch-skew.sh selector and results'
