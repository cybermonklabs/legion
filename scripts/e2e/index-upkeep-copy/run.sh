#!/bin/bash
# The copy measurement's runner: one plan of cycle.py (mkplans.py writes them) on a copy that
# setup.py builds, under an owned PostgreSQL 18 with pgvector 0.8.7 instrumented by instrument.py.
# Run it as root in a builds Job whose image is the PostgreSQL 18 image of .github/ci-images.yaml's
# pgvector row, with a large disk at /scratch; scripts/e2e/docs/index-upkeep-cycle-copy.md says
# which runs it reruns and how.
# Env: RUNID (the run's name), LIVE (live rows), PARTS (load processes, default 30), PLAN (a plan
# file mkplans.py wrote), SHARED_BUFFERS (default 11GB), SETUP_SB and SETUP_MWM (the setup's own
# shared_buffers and build memory, default 32GB and 64GB). Results: /scratch/out, each file stored
# through the builds runner's RT_STORE, when set, as copy-measure/$RUNID/<file>.
set -euo pipefail
: "${RUNID:?}" "${LIVE:?}" "${PLAN:?}"
H=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
W=/scratch/work; PGDATA=/scratch/pgdata; OUT=/scratch/out
mkdir -p "$W" "$OUT"
cd "$W"
stamp() { date -u +%Y-%m-%dT%H:%M:%SZ; }
echo "start $(stamp) runid=$RUNID live=$LIVE node=$(hostname) cpus=$(nproc) mem=$(awk '/MemTotal/{print $2}' /proc/meminfo)kB"
lscpu | sed -n '1,25p' || true
df -B1 /scratch /dev/shm
export DEBIAN_FRONTEND=noninteractive
apt-get update -qq
apt-get install -y -qq --no-install-recommends python3 python3-numpy python3-psycopg2 build-essential \
  postgresql-server-dev-18 git ca-certificates curl >/dev/null
store() {
  [ -n "${RT_STORE:-}" ] || return 0
  local f
  for f in "$OUT"/*; do
    [ -f "$f" ] && env -i PATH="$PATH" TMPDIR="${TMPDIR:-/tmp}" "$RT_STORE" put "$f" "copy-measure/$RUNID/$(basename "$f")"
  done
}
finish() { rc=$?; cp -f /scratch/pg.log "$OUT/pg.log" 2>/dev/null || true
  df -B1 /scratch > "$OUT/df-end.txt"; echo "exit $rc $(stamp)" > "$OUT/exit.txt"; store || echo "store failed $(stamp)"; exit $rc; }
trap finish EXIT

# Production's pgvector, read on Cloud SQL PostgreSQL 18.7; the runs that chose the build setting
# ran v0.8.5 (scripts/e2e/docs/index-upkeep-cycle-copy.md records the difference).
git clone -q --depth 1 --branch v0.8.7 https://github.com/pgvector/pgvector /tmp/pgvector
python3 "$H/instrument.py" /tmp/pgvector
make -s -C /tmp/pgvector OPTFLAGS="" PG_CPPFLAGS="-DHNSW_BENCH -DHNSW_VACUUM_PROGRESS" -j"$(nproc)" >/dev/null
make -s -C /tmp/pgvector install >/dev/null
echo "pgvector built $(stamp)"

chown -R postgres:postgres /scratch
BIN=/usr/lib/postgresql/18/bin
gosu postgres $BIN/initdb -D "$PGDATA" -E UTF8 --locale=C.UTF-8 -U postgres >/dev/null
SB=${SHARED_BUFFERS:-11GB}
common="listen_addresses = 'localhost'
max_connections = 200
work_mem = 4MB
dynamic_shared_memory_type = posix
huge_pages = try
effective_io_concurrency = 16
maintenance_io_concurrency = 16
jit = off
track_io_timing = on
log_line_prefix = '%m [%p] %a '
log_checkpoints = on
log_lock_waits = on
log_temp_files = 0
log_autovacuum_min_duration = 0
deadlock_timeout = 1s
shared_preload_libraries = ''
"
setupconf="$common
shared_buffers = ${SETUP_SB:-32GB}
maintenance_work_mem = ${SETUP_MWM:-64GB}
max_worker_processes = 40
max_parallel_workers = 32
max_parallel_maintenance_workers = 30
wal_level = minimal
max_wal_senders = 0
fsync = off
full_page_writes = off
synchronous_commit = off
max_wal_size = 64GB
checkpoint_timeout = 30min
autovacuum = off
log_min_messages = warning
"
# Production's settings, read on 2026-12-16: shared_buffers 8940672 x 8kB, maintenance_work_mem
# 64MB, max_parallel_maintenance_workers 2, max_wal_size 1504MB, wal_compression off, vacuum_cost_limit 200,
# autovacuum_vacuum_cost_delay 2ms, effective_io_concurrency 16, work_mem 4MB.  max_worker_processes and
# max_parallel_workers are raised from production's 8 so a build can take 8 workers.
runconf="$common
shared_buffers = $SB
effective_cache_size = 82GB
maintenance_work_mem = 64MB
max_parallel_maintenance_workers = 2
max_worker_processes = 16
max_parallel_workers = 12
wal_level = replica
max_wal_senders = 0
wal_compression = off
max_wal_size = 1504MB
checkpoint_timeout = 5min
autovacuum = on
autovacuum_vacuum_cost_delay = 2ms
vacuum_cost_limit = 200
log_min_messages = info
"
pgstart() { printf '%s' "$1" > "$PGDATA/conf.d.conf"; grep -q conf.d.conf "$PGDATA/postgresql.conf" || echo "include = 'conf.d.conf'" >> "$PGDATA/postgresql.conf";
  gosu postgres $BIN/pg_ctl -D "$PGDATA" -l /scratch/pg.log -w -t 600 start; }
pgstop() { gosu postgres $BIN/pg_ctl -D "$PGDATA" -w -t 3600 -m fast stop; sync; }
DSN="host=localhost user=postgres dbname=postgres"
pgstart "$setupconf"
echo "setup start $(stamp)"
python3 "$H/setup.py" "$DSN" "$LIVE" "${PARTS:-30}" "$OUT/setup.json"
pgstop
pgstart "$runconf"
echo "setup done $(stamp)"
psql() { gosu postgres $BIN/psql -X -v ON_ERROR_STOP=1 -At "$@"; }
psql -c "select pg_size_pretty(pg_total_relation_size('embeddings')), (select count(*) from embeddings)" | tee "$OUT/size.txt"
python3 "$H/cycle.py" "$DSN" "$OUT" "$RUNID" "$PLAN"
echo "done $(stamp)"
