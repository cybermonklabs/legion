#!/usr/bin/env bash
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
base=''
while [ "$#" -gt 0 ]; do
  case "$1" in
    --base-commit) [ "$#" -ge 2 ] || { echo '--base-commit needs a revision' >&2; exit 2; }; base=$2; shift 2 ;;
    *) echo "unknown argument: $1" >&2; exit 2 ;;
  esac
done
if [ -n "${TEST_SRCDIR:-}" ]; then
  [ -z "$base" ] || { echo 'The Bazel proof uses its declared checkout, not --base-commit' >&2; exit 2; }
  base='Bazel checkout'
  LEGION_E2E_PG_DSN=${LEGION_TEST_PG_DSN:?the epoch proof needs the declared PostgreSQL service}
elif [ -z "$base" ]; then
  fetch=(--quiet --no-tags --filter=blob:none origin '+refs/heads/main:refs/remotes/origin/main')
  if [ "$(git -C "$root" rev-parse --is-shallow-repository)" = true ]; then
    fetch=(--unshallow "${fetch[@]}" "$(git -C "$root" rev-parse HEAD)")
  fi
  git -C "$root" fetch "${fetch[@]}"
  main=$(git -C "$root" rev-parse refs/remotes/origin/main)
  base=$(git -C "$root" merge-base HEAD "$main") || { echo 'UNKNOWN: no merge base with main' >&2; exit 1; }
fi
if [ -z "${TEST_SRCDIR:-}" ]; then
  base=$(git -C "$root" rev-parse --verify "$base^{commit}") || { echo 'UNKNOWN: base commit unavailable' >&2; exit 1; }
fi

work=$(mktemp -d "${TMPDIR:-/tmp}/legion-epoch-proof.XXXXXXXX")
evidence=$work
timeout_hook=''
mkdir -p "$work/logs" "$work/base" "$work/a-state" "$work/b-state" "$work/base-state" "$work/a-xdg" "$work/b-xdg" "$work/base-xdg"
export LEGION_E2E_RUN="$work"
a_pid='' b_pid='' old_pid='' a_keeper_pid='' b_keeper_pid='' old_keeper_pid=''
a_port='' b_port='' old_port='' db_host=''
container="legion-epoch-proof-$$"
container_created=''
database=''
database_created=''
ok=''
note() { printf '%s\n' "$*"; }
fail() { printf 'FAIL: %s\n' "$*" >&2; exit 1; }
cleanup() {
  local pid log
  for pid in "${a_pid:-}" "${b_pid:-}" "${old_pid:-}"; do
    if [ -n "$pid" ]; then
      kill -CONT "$pid" 2>/dev/null || true
      kill -TERM "$pid" 2>/dev/null || true
      wait "$pid" 2>/dev/null || true
    fi
  done
  for pid in "${a_keeper_pid:-}" "${b_keeper_pid:-}" "${old_keeper_pid:-}"; do
    if [ -n "$pid" ]; then kill -TERM "$pid" 2>/dev/null || true; wait "$pid" 2>/dev/null || true; fi
  done
  if [ -n "$database_created" ]; then
    psql_env LEGION_E2E_PG_DSN -X -q -c "drop database if exists \"$database\" with (force)" >/dev/null 2>&1 || true
  fi
  if [ -n "$container_created" ]; then docker rm -f -v "$container" >/dev/null 2>&1 || true; fi
  if [ -n "$ok" ]; then
    rm -rf "$work"
  else
    for log in "$work"/logs/*.log; do [ ! -s "$log" ] || { echo "--- $log"; cat "$log"; }; done
    echo "evidence: $work" >&2
  fi
}
trap cleanup EXIT
# shellcheck source-path=SCRIPTDIR source=lib/rig.sh
. "$root/scripts/e2e/lib/rig.sh"
# shellcheck source-path=SCRIPTDIR source=lib/daemon-rig.sh
. "$root/scripts/e2e/lib/daemon-rig.sh"
unset PGHOSTADDR PGSERVICE PGSERVICEFILE
if [ -n "${TEST_SRCDIR:-}" ]; then
  [ -x "${LEGION_TEST_TMUX:?the Bazel target must declare tmux}" ] || fail 'the declared tmux is not executable'
  export LEGION_TMUX_PATH="$LEGION_TEST_TMUX"
else
  first_tmux=$(command -v tmux || true)
  mise_bin=$(command -v mise || true)
  if [ -n "$first_tmux" ] && {
    [ "$(head -c 2 "$first_tmux")" = "#!" ] || {
      [ -n "$mise_bin" ] && [ "$(readlink -f "$first_tmux")" = "$(readlink -f "$mise_bin")" ]
    }
  }; then
    PATH="$(real_bin_path "$work/realbin" tmux):$PATH"
  fi
fi
command -v tmux >/dev/null || fail 'tmux is required'
command -v psql >/dev/null || fail 'psql is required'

if [ -z "${LEGION_E2E_PG_DSN:-}" ]; then
  docker run -d --init --name "$container" --cpus 2 --memory 2g \
    -e POSTGRES_USER=legion -e POSTGRES_PASSWORD=legion -e POSTGRES_DB=legion \
    -p 127.0.0.1::5432 ghcr.io/cybermonklabs/legion/ci@sha256:979bccfde35445db618c65107d27d08c6c21339d8dc3ad4c830c6633947be0e4 >/dev/null
  container_created=1
  for ((i=0; i<60; i++)); do
    docker exec "$container" pg_isready -h 127.0.0.1 -U legion -d legion >/dev/null 2>&1 && break
    [ "$i" -lt 59 ] || fail 'Postgres did not become ready'
    sleep 1
  done
  port=$(docker port "$container" 5432/tcp)
  port=${port##*:}
  pg_user=legion
  pg_password=legion
  pg_login="$pg_user:$pg_password"
  LEGION_E2E_PG_DSN="postgres://$pg_login@127.0.0.1:$port/legion"
fi
export LEGION_E2E_PG_DSN
require_loopback_env db_host LEGION_E2E_PG_DSN 'this proof creates a database' || fail "$db_host"
database="epoch_${$}_$(od -An -N4 -tx1 /dev/urandom | tr -d ' \n')"
psql_env LEGION_E2E_PG_DSN -X -q -v ON_ERROR_STOP=1 -c "create database \"$database\""
database_created=1
run_database_url_env PROOF_DSN LEGION_E2E_PG_DSN "$database" 'this proof creates a database' || fail "$PROOF_DSN"
export PROOF_DSN
project="E$(od -An -N4 -tx1 /dev/urandom | tr -d ' \n' | tr a-f A-F)"

head_bin=$work/head-bin
if [ -n "${TEST_SRCDIR:-}" ]; then
  mkdir -p "$head_bin"
  cp -L -- "$TEST_SRCDIR/${LEGION_EPOCH_BIN:?}" "$head_bin/legion"
  cp -L -- "$TEST_SRCDIR/${LEGION_EPOCH_DAEMON_BIN:?}" "$head_bin/legiond"
  contracts=$("$head_bin/legion" version --contracts)
  [ "$("$head_bin/legiond" version --contracts)" = "$contracts" ] ||
    fail 'the declared launcher and daemon report different contracts'
  read -r field head_contract <<<"$contracts"
  [[ $field == contract && $head_contract =~ ^[1-9][0-9]*$ ]] ||
    fail 'legion version --contracts did not report a positive contract number'
  # On main the merge base is the checkout itself.
  base_bin=$head_bin
  base_root=$root
  base_contract=$head_contract
else
  base_bin=$work/base-bin
  base_root=$work/base
  git -C "$root" archive "$base" | tar -x -C "$base_root"
  go -C "$root/packages/daemon" build -o "$head_bin/" ./cmd/legion ./cmd/legiond
  base_commands=(./cmd/legion)
  # A caller can name a base from before the launcher and daemon were split.
  if [ -d "$base_root/packages/daemon/cmd/legiond" ]; then
    base_commands+=(./cmd/legiond)
  fi
  go -C "$base_root/packages/daemon" build -o "$base_bin/" "${base_commands[@]}"
  head_contract=$(bash "$root/scripts/daemon-contract.sh")
  base_contract=$(bash "$base_root/scripts/daemon-contract.sh")
fi
daemon_rig_plugin "$root" "$work/head-home" "$work/head-omp" "$work/operator-token" "$project" "$head_contract"
daemon_rig_plugin "$base_root" "$work/base-home" "$work/base-omp" "$work/base-token" "$project" "$base_contract"
keep_port a_keeper a_port
keep_port b_keeper b_port
keep_port old_keeper old_port
for name in a b old; do
  case "$name" in
    a) port=$a_port; state="$work/a-state"; token="$work/operator-token" ;;
    b) port=$b_port; state="$work/b-state"; token="$work/operator-token" ;;
    old) port=$old_port; state="$work/base-state"; token="$work/base-token" ;;
  esac
  cat >"$work/$name.yaml" <<EOF
project: $project
port: $port
postgres_dsn: $PROOF_DSN
state_dir: $state
operator_token_file: $token
worker_wakes_per_minute: 0
EOF
done

sql() { psql_env LEGION_E2E_PG_DSN -X -qAt -v ON_ERROR_STOP=1 -c "\\connect \"$database\"" -c "$1"; }
wait_health() {
  local pid=$1 port=$2 label=$3
  for ((i=0; i<120; i++)); do
    curl -fsS --max-time 2 "http://127.0.0.1:$port/healthz" >/dev/null 2>&1 && return
    kill -0 "$pid" 2>/dev/null || fail "$label exited before health"
    sleep 1
  done
  fail "$label did not serve within 120 seconds"
}
wait_exit() {
  local pid=$1 expected=$2 label=$3 status=0
  for ((i=0; i<150; i++)); do
    kill -0 "$pid" 2>/dev/null || break
    [ "$i" -lt 149 ] || fail "$label did not exit within 30 seconds"
    sleep 0.2
  done
  wait "$pid" || status=$?
  [ "$status" -eq "$expected" ] || fail "$label exited $status, expected $expected"
}
read_epoch() {
  local log=$1
  jq -Rsc '[split("\n")[] | fromjson? | select(.msg == "legion daemon took the leader epoch of its project") | .epoch] | if length == 1 then .[0] else error("expected exactly one epoch line") end' "$log"
}

start_kept a a_keeper LEGION_LISTEN_FD -- env -u OMP_PROFILE -u PI_PROFILE HOME="$work/head-home" XDG_STATE_HOME="$work/a-xdg" PATH="$(legion_path "$work/a-state")" LEGION_OMP_PATH="$work/head-omp" "$head_bin/legion" start --config "$work/a.yaml"
wait_health "$a_pid" "$a_port" A
e=$(read_epoch "$work/logs/a.log")
row=$(sql "select epoch from leader where project = '$project'")
[ "$e" = "$row" ] && [ "$e" -ge 1 ] || fail "A epoch $e differs from leader row $row"
boot=$(sql "select boot from leader where project = '$project'")
[ -n "$boot" ] || fail 'A has no recorded boot'
kill -STOP "$a_pid"
hold=$(sql "select pid from pg_stat_activity where application_name like 'legion $project boot % pid $a_pid host %'")
[[ "$hold" =~ ^[0-9]+$ ]] || fail "expected exactly one hold backend for A, found: $hold"
[ "$(sql "select pg_terminate_backend($hold, 10000)")" = t ] || fail 'could not end A hold backend'

start_kept b b_keeper LEGION_LISTEN_FD -- env -u OMP_PROFILE -u PI_PROFILE HOME="$work/head-home" XDG_STATE_HOME="$work/b-xdg" PATH="$(legion_path "$work/b-state")" LEGION_OMP_PATH="$work/head-omp" "$head_bin/legion" start --config "$work/b.yaml"
wait_health "$b_pid" "$b_port" B
b_epoch=$(read_epoch "$work/logs/b.log")
[ "$b_epoch" -eq "$((e+1))" ] || fail "B epoch $b_epoch, expected $((e+1))"
kill -TERM "$b_pid"
wait_exit "$b_pid" 0 B
b_pid=''
kill -CONT "$a_pid"
kill -TERM "$a_pid"
wait_exit "$a_pid" 1 A
a_pid=''
jq -Rse --argjson before "$e" --argjson after "$b_epoch" '[split("\n")[] | fromjson? | select(.msg == "legion daemon was deposed: another boot of its project took a newer leader epoch" and .epoch == $before and .storedEpoch == $after)] | length == 1' "$work/logs/a.log" >/dev/null || fail 'A did not log the deposal with both epochs'
[ "$(sql "select stopped_at is null from daemon_boot where id = $boot")" = t ] || fail 'A stamped its boot after the newer epoch'

start_kept a a_keeper LEGION_LISTEN_FD -- env -u OMP_PROFILE -u PI_PROFILE HOME="$work/head-home" XDG_STATE_HOME="$work/a-xdg" PATH="$(legion_path "$work/a-state")" LEGION_OMP_PATH="$work/head-omp" "$head_bin/legion" start --config "$work/a.yaml"
wait_health "$a_pid" "$a_port" 'A restart'
restart=$(jq -Rsc '[split("\n")[] | fromjson? | select(.msg == "legion daemon took the leader epoch of its project") | .epoch] | if length == 2 then .[1] else error("expected two A epochs") end' "$work/logs/a.log")
[ "$restart" -eq "$((e+2))" ] || fail "A restart epoch $restart, expected $((e+2))"
kill -TERM "$a_pid"
wait_exit "$a_pid" 0 'A restart'
a_pid=''

start_kept old old_keeper LEGION_LISTEN_FD -- env -u OMP_PROFILE -u PI_PROFILE HOME="$work/base-home" XDG_STATE_HOME="$work/base-xdg" PATH="$(legion_path "$work/base-state")" LEGION_OMP_PATH="$work/base-omp" "$base_bin/legion" start --config "$work/old.yaml"
wait_health "$old_pid" "$old_port" 'merge-base daemon'
"$base_bin/legion" state --json --port "$old_port" --operator-token-file "$work/base-token" >"$work/base-state.json" ||
  fail 'merge-base daemon state did not answer'
kill -TERM "$old_pid"
wait_exit "$old_pid" 0 'merge-base daemon'
old_pid=''
echo "PASS: A epoch $e was fenced by B epoch $b_epoch; restart epoch $restart; merge-base $base serves on migrated database"
ok=1
