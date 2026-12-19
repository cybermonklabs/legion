#!/usr/bin/env bash
# claude-served-load.sh: the Load row of c-output-durability on one session store, as a stand-in:
# a Job cannot run thousands of Claude Codes, and the row measures the store, which the bridge's own
# journal code drives. It runs copies of that code (claude-served-rows/load_test.go.txt, copied into
# packages/daemon/internal/claudebridge for the build alone), each over its own journal store, so
# its own connection, as a bridge holds, against a PostgreSQL this run starts: PostgreSQL 16 behind
# pgbouncer in transaction mode, the production session store's major version and connection
# settings, fetched as PGDG packages (claude-served-rows/fetch-postgres.ts). At each factor of
# --base the copies play one turn of a real served session's journal (claude-served-rows/
# load-turn.jsonl) every --period-ms, and the run records commits per turn and the store's commit
# times. A limit the store or the host meets at a count is a result, kept in summary.json.
#
# usage: bash scripts/e2e/claude-served-load.sh --out <dir> --base <n> [--factors 1,5,10]
#          [--turns 40] [--period-ms 4951] [--processes 4]
# Needs Linux on x86-64 with go, bun, xz, dpkg-deb, dpkg-query, jq and HTTPS to apt.postgresql.org
# and the release's own archive; never CI. Exit status: 0 every factor ran, 1 a step failed, 2 a
# refused input.
set +x
set -euo pipefail
umask 077

refuse() {
  printf 'claude-served-load: %s\n' "$1" >&2
  exit 2
}
fail() {
  printf 'FAIL %s\n' "$*" >&2
  exit 1
}
note() { printf '   %s\n' "$*"; }

out='' base='' factors=1,5,10 turns=40 period_ms=4951 processes=4
while (($#)); do
  case $1 in
    --out) out=${2:?}; shift 2 ;;
    --base) base=${2:?}; shift 2 ;;
    --factors) factors=${2:?}; shift 2 ;;
    --turns) turns=${2:?}; shift 2 ;;
    --period-ms) period_ms=${2:?}; shift 2 ;;
    --processes) processes=${2:?}; shift 2 ;;
    *) refuse "unknown argument $1" ;;
  esac
done
[[ -n $out ]] || refuse "--out is required"
[[ $base =~ ^[1-9][0-9]*$ ]] || refuse "--base takes a positive count, the day's peak of live sessions"
[[ $factors =~ ^[1-9][0-9]*(,[1-9][0-9]*)*$ ]] || refuse "--factors takes positive counts, comma-separated"
for n in "$turns" "$period_ms" "$processes"; do [[ $n =~ ^[1-9][0-9]*$ ]] || refuse "$n is not a positive count"; done
[[ ! -e $out || -z $(find "$out" -mindepth 1 -print -quit) ]] || refuse "$out exists and is not an empty directory"

root=$(cd "$(dirname "$0")/../.." && pwd)
mkdir -p "$out"
out=$(cd "$out" && pwd)
work=$(mktemp -d "${TMPDIR:-/tmp}/served-load.XXXXXX")
helper=$root/packages/daemon/internal/claudebridge/servedrowsload_test.go helper_copied=''
pg_bin='' pgdata=$work/pgdata
cleanup() {
  local status=$?
  trap - EXIT
  set +e
  [[ -z $helper_copied ]] || rm -f -- "$helper"
  [[ -z $pg_bin ]] || "$pg_bin/pg_ctl" -D "$pgdata" -m immediate stop >/dev/null 2>&1
  [[ -z ${bouncer_pid:-} ]] || kill "$bouncer_pid" 2>/dev/null
  rm -rf -- "$work"
  printf 'claude-served-load: exit %s (evidence %s)\n' "$status" "$out"
  exit "$status"
}
trap cleanup EXIT
mkdir -p "$out/logs"
echo "== fetch"
bun "$root/scripts/e2e/claude-served-rows/fetch-postgres.ts" "$work/pkg" >"$out/logs/fetch.log" 2>&1 ||
  fail "PostgreSQL 16 and pgbouncer were not fetched; see logs/fetch.log"
pkg=$work/pkg/root
export LD_LIBRARY_PATH=$pkg/usr/lib/x86_64-linux-gnu${LD_LIBRARY_PATH:+:$LD_LIBRARY_PATH}
pg_bin=$pkg/usr/lib/postgresql/16/bin
bouncer=$pkg/usr/sbin/pgbouncer
[[ -x $pg_bin/postgres && -x $bouncer ]] || fail "the packages hold no postgres or pgbouncer binary"
note "$(tr '\n' ';' <"$out/logs/fetch.log")"

free_port() { bun -e 'const s = Bun.listen({ hostname: "127.0.0.1", port: 0, socket: { data() {} } }); console.log(s.port); s.stop(true)'; }
pg_port=$(free_port) bouncer_port=$(free_port)

echo "== store"
# The production session store's settings: PostgreSQL 16 with max_connections 2000 and an idle
# transaction ended after 5 minutes, its clients through a transaction-mode pooler with 52 server
# connections for a (database, login) pair, 10000 client connections, prepared statements kept
# across pooled transactions (1000), and a server connection kept for an hour. Memory and CPU are
# the Job's, not the production instance's.
"$pg_bin/initdb" -D "$pgdata" -U postgres --auth=trust --no-locale -E UTF8 >"$out/logs/initdb.log" 2>&1 || fail "initdb failed; see logs/initdb.log"
cat >>"$pgdata/postgresql.conf" <<EOF
listen_addresses = '127.0.0.1'
port = $pg_port
unix_socket_directories = '$work'
max_connections = 2000
idle_in_transaction_session_timeout = 300000
jit = off
EOF
"$pg_bin/pg_ctl" -D "$pgdata" -l "$out/logs/postgres.log" -w -t 60 start >/dev/null || fail "PostgreSQL did not start; see logs/postgres.log"
"$pg_bin/psql" -X -q -h 127.0.0.1 -p "$pg_port" -U postgres -c "create database load" postgres || fail "could not create the load database"
printf '"postgres" ""\n' >"$work/users.txt"
# pgbouncer holds a descriptor for each client and each server connection.
ulimit -n "$(ulimit -H -n)"
cat >"$work/pgbouncer.ini" <<EOF
[databases]
load = host=127.0.0.1 port=$pg_port dbname=load user=postgres
[pgbouncer]
listen_addr = 127.0.0.1
listen_port = $bouncer_port
unix_socket_dir =
auth_type = trust
auth_file = $work/users.txt
admin_users = postgres
pool_mode = transaction
max_client_conn = 10000
default_pool_size = 52
max_prepared_statements = 1000
server_lifetime = 3600
logfile = $out/logs/pgbouncer.log
EOF
"$bouncer" "$work/pgbouncer.ini" >/dev/null 2>&1 &
bouncer_pid=$!
for _ in $(seq 1 100); do
  "$pg_bin/pg_isready" -q -h 127.0.0.1 -p "$bouncer_port" -d load -U postgres && break
  sleep 0.1
done
"$pg_bin/pg_isready" -q -h 127.0.0.1 -p "$bouncer_port" -d load -U postgres || fail "pgbouncer did not answer; see logs/pgbouncer.log"
printf 'postgres://postgres@127.0.0.1:%s/load?sslmode=disable\n' "$bouncer_port" >"$work/dsn"
settings=$("$pg_bin/psql" -X -A -t -h 127.0.0.1 -p "$pg_port" -U postgres -d load -c \
  "select json_object_agg(name, setting) from pg_settings where name in ('server_version', 'max_connections', 'idle_in_transaction_session_timeout', 'shared_buffers', 'synchronous_commit', 'fsync')")
fd_limit=$(ulimit -n)
note "PostgreSQL $settings; pgbouncer on $bouncer_port, descriptors $fd_limit"

echo "== build"
[[ ! -e $helper ]] || fail "$helper exists; this script copies its helper there and removes it, and overwrites nothing"
cp -- "$root/scripts/e2e/claude-served-rows/load_test.go.txt" "$helper"
helper_copied=1
(cd "$root/packages/daemon" && go test -c -vet=off -o "$work/load.test" ./internal/claudebridge) >"$out/logs/build.log" 2>&1 ||
  fail "the Load harness did not build; see logs/build.log"
rm -f -- "$helper"
helper_copied=''

stat_commits() { "$pg_bin/psql" -X -A -t -h 127.0.0.1 -p "$pg_port" -U postgres -d load -c "select xact_commit from pg_stat_database where datname = 'load'"; }

# One process with no copies makes Oh My Pi's tables first, as the launcher's keeper does before
# any bridge writes; processes that each made them at once would race on PostgreSQL's catalog.
mkdir -p "$work/files-prepare"
OMP_SESSION_STORAGE=sql OMP_SESSION_SQL_DSN_FILE=$work/dsn SERVED_ROWS_LOAD_OUT=$work/prepare.jsonl \
  SERVED_ROWS_LOAD_COPIES=0 SERVED_ROWS_LOAD_FIRST=0 SERVED_ROWS_LOAD_TURNS=1 SERVED_ROWS_LOAD_PERIOD_MS=1 \
  SERVED_ROWS_LOAD_DIR=$work/files-prepare SERVED_ROWS_LOAD_TEMPLATE=$root/scripts/e2e/claude-served-rows/load-turn.jsonl \
  "$work/load.test" -test.run '^TestServedRowsLoad$' -test.timeout 0 >"$out/logs/prepare.log" 2>&1 ||
  fail "Oh My Pi's tables were not made; see logs/prepare.log"

for factor in ${factors//,/ }; do
  copies=$((base * factor))
  dir=$out/x$factor
  mkdir -p "$dir" "$work/files-x$factor"
  echo "== x$factor: $copies copies over $processes processes"
  commits_before=$(stat_commits)
  started=$(date +%s%3N)
  pids=()
  per=$(((copies + processes - 1) / processes))
  for ((p = 0; p < processes; p++)); do
    first=$((p * per))
    n=$((copies - first < per ? copies - first : per))
    ((n > 0)) || continue
    OMP_SESSION_STORAGE=sql OMP_SESSION_SQL_DSN_FILE=$work/dsn \
      SERVED_ROWS_LOAD_OUT=$dir/process-$p.jsonl SERVED_ROWS_LOAD_COPIES=$n SERVED_ROWS_LOAD_FIRST=$first \
      SERVED_ROWS_LOAD_TURNS=$turns SERVED_ROWS_LOAD_PERIOD_MS=$period_ms SERVED_ROWS_LOAD_DIR=$work/files-x$factor \
      SERVED_ROWS_LOAD_TEMPLATE=$root/scripts/e2e/claude-served-rows/load-turn.jsonl \
      "$work/load.test" -test.run '^TestServedRowsLoad$' -test.timeout 0 -test.v >"$dir/process-$p.log" 2>&1 &
    pids+=($!)
  done
  sleep $((period_ms * turns / 2000))
  "$pg_bin/psql" -X -A -h 127.0.0.1 -p "$bouncer_port" -U postgres pgbouncer -c 'show pools' >"$dir/pgbouncer-pools-mid.txt" 2>&1 || true
  "$pg_bin/psql" -X -A -t -h 127.0.0.1 -p "$pg_port" -U postgres -d load -c "select count(*) from pg_stat_activity where datname = 'load'" >"$dir/server-connections-mid.txt" 2>&1 || true
  status=0
  for pid in "${pids[@]}"; do wait "$pid" || status=1; done
  ended=$(date +%s%3N)
  commits_after=$(stat_commits)
  cat "$dir"/process-*.jsonl >"$dir/events.jsonl"
  jq -s --argjson factor "$factor" --argjson copies "$copies" --argjson started "$started" --argjson ended "$ended" \
    --argjson processStatus "$status" --argjson serverCommits "$((commits_after - commits_before))" '
    def pct(p): if length == 0 then null else sort | .[((length - 1) * p | floor)] end;
    [.[] | select(.event == "commit" and .op == "append" and .error == "") | .ms] as $appends
    | [.[] | select(.event == "commit" and .op == "replace" and .error == "") | .ms] as $replaces
    | [.[] | select(.event == "turn") | .commits] as $perTurn
    | {
        factor: $factor, copies: $copies, seconds: (($ended - $started) / 1000), processStatus: $processStatus,
        copiesOpen: ([.[] | select(.event == "copy_open")] | length),
        copiesFailed: ([.[] | select(.event == "copy_failed")] | length),
        firstCopyFailure: ([.[] | select(.event == "copy_failed") | .error] | first),
        turns: ($perTurn | length),
        commitsPerTurn: {mean: (if ($perTurn | length) > 0 then ($perTurn | add / length) else null end), p50: ($perTurn | pct(0.5)), max: ($perTurn | max)},
        appendCommitMs: {count: ($appends | length), p50: ($appends | pct(0.5)), p95: ($appends | pct(0.95)), p99: ($appends | pct(0.99)), max: ($appends | max)},
        replaceCommitMs: {count: ($replaces | length), p50: ($replaces | pct(0.5)), p95: ($replaces | pct(0.95)), max: ($replaces | max)},
        commitErrors: ([.[] | select(.event == "commit" and .error != "")] | length),
        firstCommitError: ([.[] | select(.event == "commit" and .error != "") | .error] | first),
        appendsFailed: ([.[] | select(.event == "append_failed")] | length),
        serverCommits: $serverCommits
      }' "$dir/events.jsonl" >"$dir/summary.json"
  rm -f "$dir"/process-*.jsonl
  gzip -f "$dir/events.jsonl"
  note "$(jq -c '{copies, copiesOpen, copiesFailed, commitsPerTurn, appendCommitMs, commitErrors}' "$dir/summary.json")"
done

jq -n --arg settings "$settings" --argjson fd "$fd_limit" --argjson base "$base" --arg factors "$factors" \
  --argjson turns "$turns" --argjson periodMs "$period_ms" --argjson processes "$processes" \
  --slurpfile counts <(cat "$out"/x*/summary.json) '{
    standIn: "a Job cannot run thousands of Claude Codes; the row measures the store, which copies of the bridge'"'"'s own journal code drive, each over its own store connection",
    store: {postgres: ($settings | fromjson), pooler: {mode: "transaction", defaultPoolSize: 52, maxClientConn: 10000, maxPreparedStatements: 1000, serverLifetime: 3600}, descriptors: $fd},
    base: $base, factors: $factors, turns: $turns, periodMs: $periodMs, processes: $processes,
    template: "claude-served-rows/load-turn.jsonl: one turn of a real served session (8 Append calls)",
    counts: $counts
  }' >"$out/summary.json"
cat "$out/summary.json"
