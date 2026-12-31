#!/usr/bin/env bash
set -euo pipefail

repository=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
work=$(mktemp -d "${TMPDIR:-/tmp}/daemon-dispatch-skew-test.XXXXXXXX")
trap 'rm -rf -- "$work"' EXIT
# shellcheck source=bazel/sh/test-lib.sh
source "$repository/bazel/sh/test-lib.sh"

unset "${!GIT_@}" CC LEGION_ZIG
export GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null
export GIT_AUTHOR_NAME='Skew test' GIT_AUTHOR_EMAIL=skew-test@example.invalid
export GIT_COMMITTER_NAME='Skew test' GIT_COMMITTER_EMAIL=skew-test@example.invalid
export GIT_CEILING_DIRECTORIES="$work"

repo=$work/repo
bin=$work/bin
mkdir -p "$repo/scripts/e2e" "$repo/packages/daemon/internal/daemon" "$bin"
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
    echo 1039 ;;
  docker)
    case $1 in
      run)
        [ "$2" = --detach ]
        printf '%s\n' "$@" >"$FIXTURE_CASE/docker-run.args"
        shift 2
        declare -A last=()
        settings=()
        while [ "$#" -gt 0 ]; do
          case $1 in
            --name) echo "$2" >"$container"; shift ;;
            --env-file)
              stat -c %a "$2" >"$FIXTURE_CASE/env-file.mode"
              cut -d= -f1 "$2" >"$FIXTURE_CASE/env-file.keys"
              sed -n 's/^POSTGRES_PASSWORD=//p' "$2" >"$FIXTURE_CASE/password"
              shift ;;
            --cpus | --memory | --memory-swap | --shm-size | --network) last[${1#--}]=$2; shift ;;
            -m) last[memory]=$2; shift ;;
            --cpus=* | --memory=* | --memory-swap=* | --shm-size=* | --network=*) flag=${1%%=*}; last[${flag#--}]=${1#*=} ;;
            --mount) settings+=("mount=$2"); shift ;;
            --mount=*) settings+=("mount=${1#*=}") ;;
            -e | --env) settings+=("env=$2"); shift ;;
            --env=*) settings+=("env=${1#*=}") ;;
            -e*) settings+=("env=${1#-e}") ;;
            -*) settings+=("unknown=$1") ;;
            *) break ;;
          esac
          shift
        done
        for flag in "${!last[@]}"; do settings+=("$flag=${last[$flag]}"); done
        printf '%s\n' "${settings[@]}" | LC_ALL=C sort >"$FIXTURE_CASE/docker-run.effective"
        echo fixture-container ;;
      exec) [ "$2" = "$(<"$container")" ] ;;
      inspect)
        [ "$2 $4" = "-f $(<"$container")" ]
        echo 192.0.2.2 ;;
      rm)
        [ "$2 $3 $4" = "--force --volumes $(<"$container")" ]
        rm "$container" ;;
      *) echo "unexpected Docker invocation: $*" >&2; exit 1 ;;
    esac ;;
  go)
    while [ "$#" -gt 0 ]; do
      case $1 in
        -run) pattern=$2; shift ;;
        -count=*) count=${1#-count=} ;;
      esac
      shift
    done
    printf '%s\n' "$(<fixture)" "$(<"$LEGION_E2E_REPO_ROOT/packages/daemon/fixture")" >"$FIXTURE_CASE/refs"
    printf '%s\n' "$LEGION_TEST_PG_DSN" "$DISPATCH_TEST_DATABASE_URL" "$BROKER_TEST_DATABASE_URL" "$LEGION_E2E_PG_DSN" >"$FIXTURE_CASE/go.dsns"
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
    case $FIXTURE_MODE in fail | go-error | leak) exit 1 ;; esac ;;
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
for name in go docker psql omp curl; do ln -s boundary "$bin/$name"; done
ln -s "$bin/boundary" "$repo/scripts/e2e/daemon-go-job.sh"

number=0
mode=pass
docker_host=''
run() {
  number=$((number + 1))
  case_dir=$work/case-$number
  mkdir -p "$case_dir/tmp"
  : >"$case_dir/calls"
  status=0
  output=$(PATH="$bin:$PATH" TMPDIR="$case_dir/tmp" LEGION_TEST_OMP="$bin/omp" DOCKER_HOST="${docker_host:-unix:///fixture/docker.sock}" \
    FIXTURE_CASE="$case_dir" FIXTURE_MODE="$mode" \
    bash "$repo/scripts/e2e/daemon-dispatch-skew.sh" --out "$case_dir/out" "$@" 2>&1) || status=$?
  check "$case_name: removes temporary worktrees and scratch files" "$(is "$(find "$case_dir/tmp" -mindepth 1 -print -quit)" '')"
  check "$case_name: keeps only its main worktree registered" "$(is "$(git -C "$repo" worktree list --porcelain | grep '^worktree ')" "worktree $(git -C "$repo" rev-parse --show-toplevel)")"
  check "$case_name: removes its container" "$(is "$(test ! -e "$case_dir/container" && echo true || echo false)" true)"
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
effective() { grep "^$1=" "$case_dir/docker-run.effective" || true; }
case_password() { cat "$case_dir/password" 2>/dev/null || true; }
holds() { grep -rlF -e "$1" -- "${@:2}" 2>/dev/null | wc -l; }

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
check "$case_name: gives its Postgres 2 CPUs, the last --cpus counted" "$(is "$(effective cpus)" cpus=2)"
check "$case_name: gives its Postgres 2 GiB, the last --memory counted" "$(is "$(effective memory)" memory=2g)"
check "$case_name: keeps its Postgres data directory on tmpfs" "$(is "$(effective mount)" mount=type=tmpfs,destination=/var/lib/postgresql)"
check "$case_name: keeps its Postgres /dev/shm at 1 GiB, the last --shm-size counted" "$(is "$(effective shm-size)" shm-size=1g)"
check "$case_name: gives its Postgres no other Docker setting" "$(is "$(cat "$case_dir/docker-run.effective")" "$(printf '%s\n' cpus=2 memory=2g mount=type=tmpfs,destination=/var/lib/postgresql network=bridge shm-size=1g)")"
check "$case_name: keeps its Postgres at 1039 connections" "$(has_args "$case_dir/docker-run.args" -c max_connections=1039)"
check "$case_name: puts no Postgres password in Docker's arguments" "$(is "$(grep -c POSTGRES_PASSWORD "$case_dir/docker-run.args" || true)" 0)"
check "$case_name: gives the Postgres password in a file only its user reads" "$(is "$(cat "$case_dir/env-file.mode" 2>/dev/null || true):$(cat "$case_dir/env-file.keys" 2>/dev/null || true)" 600:POSTGRES_PASSWORD)"
password=$(case_password)
first_password=$password
check "$case_name: generates a password of 32 hexadecimal digits" "$(is "$(grep -Ec '^[0-9a-f]{32}$' <<<"$password")" 1)"
check "$case_name: puts the password in no argument of any command" "$(is "$(holds "$password" "$case_dir"/*.args)" 0)"
check "$case_name: gives psql the password through PGPASSWORD" "$(is "$(cat "$case_dir/psql.password" 2>/dev/null || true)" "${password:-no password}")"
check "$case_name: gives the password in each of the four test database URLs" "$(is "$(grep -cF "postgres:${password:-no password}@192.0.2.2:5432/postgres?" "$case_dir/go.dsns")" 4)"

case_name='a remote DOCKER_HOST beside a local DOCKER_CONTEXT'
docker_host=tcp://fixture.invalid:2375 DOCKER_CONTEXT=local run --daemon-ref historical --dispatch-ref current --group 2
expect_status 3
check "$case_name: names the daemon" "$(contains "$output" 'tcp://fixture.invalid:2375, not a local socket')"
check "$case_name: calls no docker" "$(is "$(test -e "$case_dir/docker.args" && echo called || echo none)" none)"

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

mode=leak
case_name='a failed test that prints its database URL'
run --daemon-ref historical --dispatch-ref current --group 2
expect_status 1
password=$(case_password)
check "$case_name: keeps the failure details" "$(contains "$output" 'fixture failure details')"
r='\[redacted\]'
check "$case_name: prints the URL with its password redacted" "$(contains "$output" "connecting to postgres://postgres:$r@192\\.0\\.2\\.2:5432/")"
check "$case_name: keeps go test's standard error with its password redacted" "$(contains "$(cat "$case_dir/out/go-test.stderr.log" 2>/dev/null || true)" 'postgres:\[redacted\]@192\.0\.2\.2')"
check "$case_name: prints no copy of the password" "$(is "$(grep -cF -e "${password:-no password}" <<<"$output" || true)" 0)"
check "$case_name: writes no copy of the password under --out" "$(is "$(holds "${password:-no password}" "$case_dir/out")" 0)"
check "$case_name: generated a password to look for" "$(is "$(grep -Ec '^[0-9a-f]{32}$' <<<"$password")" 1)"

mode=leak-file
case_name='a file under --out that holds the password'
run --daemon-ref historical --dispatch-ref current --group 2
expect_status 3
check "$case_name: names the file" "$(contains "$output" "generated database password is in $case_dir/out/planted.log")"
check "$case_name: ends with SKEW FAIL" "$(is "${output##*$'\n'}" 'SKEW FAIL (exit 3)')"

mode=psql-leak
case_name='a psql diagnostic that holds the password'
run --daemon-ref historical --dispatch-ref current --group 2
expect_status 3
password=$(case_password)
check "$case_name: keeps the reason psql gave" "$(contains "$output" 'postgres:\[redacted\]@192\.0\.2\.2:5432/postgres failed: fixture refusal')"
check "$case_name: prints no copy of the password" "$(is "$(grep -cF -e "${password:-no password}" <<<"$output" || true)" 0)"
check "$case_name: generated a password to look for" "$(is "$(grep -Ec '^[0-9a-f]{32}$' <<<"$password")" 1)"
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

mode=go-error
case_name='nonzero Go exit despite passing test events'
run --daemon-ref current --dispatch-ref historical --run '^TestAlpha$'
expect_status 1
mode=pass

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
