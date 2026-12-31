#!/usr/bin/env bash
set -euo pipefail

: "${R7_WORK:?R7_WORK must name a scratch directory for the run}"
here=$(cd "$(dirname "$0")" && pwd)
source_dir=${R7_SOURCE:-$(cd "$here/../../../../../.." && pwd)}
work=$R7_WORK
port=${R7_PGPORT:-55432}
now=${R7_NOW:-$(date -u +%Y-%m-%dT00:00:00Z)}
commit=$(git -C "$source_dir" rev-parse HEAD)
if [ -z "${PGBIN:-}" ]; then
  PGBIN=$(ls -d /usr/lib/postgresql/*/bin | sort -V | tail -n 1)
fi
mkdir -p "$work/bin" "$work/sock" "$work/run"
mark() { echo "MARK $(date -u +%FT%TZ) $*"; }
mark "r7.sh: source $source_dir at $commit, scale ${R7_SCALE:-1}, now $now, node ${NODE_NAME:-unknown}"
echo "RESULT r7 head=$commit node=${NODE_NAME:-unknown} scale=${R7_SCALE:-1} ten_times=1 after=${R7_AFTER:-5m} arms=[${R7_ARMS:-stated recorded sleep}]"

server_pid=""
cleanup() {
  if [ -n "$server_pid" ]; then kill -TERM "$server_pid" 2>/dev/null || true; fi
  "$PGBIN/pg_ctl" --pgdata "$work/pg" --wait --mode fast stop >/dev/null 2>&1 || true
}
trap cleanup EXIT
"$PGBIN/initdb" --pgdata "$work/pg" --username postgres --auth=trust --encoding=UTF8 --no-sync >"$work/initdb.log"
"$PGBIN/pg_ctl" --pgdata "$work/pg" --log "$work/pg-server.log" --wait --timeout 300 --options "-p $port -k $work/sock \
  -c listen_addresses=127.0.0.1 -c max_connections=400 -c shared_buffers=${R7_SHARED_BUFFERS:-2GB} \
  -c fsync=off -c full_page_writes=off -c synchronous_commit=off -c wal_level=minimal -c max_wal_senders=0 \
  -c max_wal_size=8GB -c huge_pages=off -c dynamic_shared_memory_type=mmap -c jit=off -c pg_textsearch.compress_segments=off" start
admin_url="postgres://postgres@127.0.0.1:$port/postgres?sslmode=disable"
url="postgres://postgres@127.0.0.1:$port/r7?sslmode=disable"
psql "$admin_url" -Atc 'select version()'
psql "$admin_url" -Atc 'create database r7'

cd "$source_dir/packages/envoy"
server=./cmd/dispatchd
[ -d "$source_dir/packages/envoy/cmd/dispatchd" ] || server=./cmd/dispatch
go build -ldflags "-X main.buildCommit=$commit" -o "$work/bin/server" "$server"
go build -o "$work/bin/legionbench" ./internal/dispatch/legion/legionbench/cmd
go test -c -tags farm,testhooks -o "$work/bin/legionbench.test" ./internal/dispatch/legion/legionbench
case " ${R7_ARMS:-stated recorded sleep} " in
  *" sleep "*)
    git -C "$source_dir" worktree add --detach "$work/sleep-src" "$commit" >/dev/null
    changes=$work/sleep-src/packages/envoy/internal/dispatch/store/advisorystore/rows.go
    before=$(grep -cE 'deliveryChangesDrainSQL\s*=\s*`select delivery_changes_drain\(\$1\)`$' "$changes" || true)
    sed -i -E 's/^(\s*deliveryChangesDrainSQL\s*=\s*)`select delivery_changes_drain\(\$1\)`$/\1`select drained.moved from (select delivery_changes_drain($1) as moved offset 0) drained cross join lateral pg_sleep(case when drained.moved > 0 then 0.15 else 0 end)`/' "$changes"
    slept='`select drained.moved from (select delivery_changes_drain($1) as moved offset 0) drained cross join lateral pg_sleep(case when drained.moved > 0 then 0.15 else 0 end)`'
    after=$(grep -cF "$slept" "$changes" || true)
    if [ "$before" != 1 ] || [ "$after" != 1 ]; then
      echo "FAIL r7 sleep: the edit of the drain's statement did not take (lines of the drain before: $before, of the drain with its sleep after: $after)"
      exit 1
    fi
    echo "RESULT r7 sleep edit store/advisorystore/rows.go:$(grep -nF "$slept" "$changes" | tr -d '\t')"
    (cd "$work/sleep-src/packages/envoy" && go build -ldflags "-X main.buildCommit=$commit" -o "$work/bin/server-sleep" "$server")
    ;;
esac
mark "built the server, the sleep control's server, legionbench and its test binary at $commit"

agent_token=$(od -An -N16 -tx1 /dev/urandom | tr -d ' \n')
(cd "$work/run" && exec env -i PATH="$PATH" HOME="$work/run" DATABASE_URL="$url" DISPATCH_AGENT_TOKEN="$agent_token" \
  DISPATCH_IDENTITY=header:X-Dispatch-User DISPATCH_IDENTITY_HEADER_TRUSTED=1 DISPATCH_LISTEN_HOST=127.0.0.1 \
  DISPATCH_PORT=58111 DISPATCH_WEB_DIST="$work/run" DISPATCH_NATS_DISABLED=1 "$work/bin/server" >"$work/server-migrate.log" 2>&1) &
server_pid=$!
started=$SECONDS
until curl -fsS http://127.0.0.1:58111/healthz >/dev/null 2>&1; do
  if ! kill -0 "$server_pid" 2>/dev/null || [ $((SECONDS - started)) -gt 900 ]; then
    echo "FAIL r7 the migrating server did not serve; the end of its log:"
    tail -n 40 "$work/server-migrate.log"
    exit 1
  fi
  sleep 1
done
kill -TERM "$server_pid"
wait "$server_pid" || true
server_pid=""
mark "migrated by the server"

"$work/bin/legionbench" load -database "$url" -state-url "http://legion-daemon.invalid:13370" -ten-times -first-read \
  -scale "${R7_SCALE:-1}" -seed "${R7_SEED:-5577}" -now "$now"
psql "$url" -Atc "select 'RESULT r7 size database=' || pg_size_pretty(pg_database_size(current_database()))"
mark "loaded"

status=0
first=1
for arm in ${R7_ARMS:-stated recorded sleep}; do
  server=$work/bin/server rate=1 gate=$arm
  case "$arm" in
    stated) ;;
    recorded) rate=1.5 ;;
    sleep) server=$work/bin/server-sleep ;;
    *)
      echo "FAIL r7 no arm is named $arm"
      status=1
      continue
      ;;
  esac
  if [ "$first" != 1 ]; then
    psql "$url" -Atc 'truncate issue_facts, issue_filings, issue_facts_cursor, issue_facts_computed, delivery_changes_pending'
  fi
  first=0
  mark "arm $arm: server $server, rate $rate"
  rc=0
  LEGIONBENCH_DATABASE_URL="$url" LEGIONBENCH_SERVER="$server" LEGIONBENCH_WORK="$work/run" LEGIONBENCH_ARM="$arm" \
    LEGIONBENCH_GATE="$gate" LEGIONBENCH_RATE="$rate" LEGIONBENCH_AFTER="${R7_AFTER:-5m}" \
    LEGIONBENCH_READ_TIMEOUT="${R7_READ_TIMEOUT:-30m}" \
    "$work/bin/legionbench.test" -test.run '^TestFarmChangeLockHolds$' -test.v -test.count=1 -test.timeout 3h || rc=$?
  mark "arm $arm exits $rc"
  if [ "$arm" = sleep ]; then
    if [ "$rc" -eq 0 ]; then
      echo "RESULT r7 sleep control failed on the hold as it must (the arm's lines above say by how much)"
    else
      echo "FAIL r7 sleep control did not fail on the drain's hold alone (the test exits $rc; the arm's lines above say why)"
    fi
  fi
  if [ "$rc" -ne 0 ]; then status=1; fi
done
mark "r7.sh exits $status"
exit "$status"
