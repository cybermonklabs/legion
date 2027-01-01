#!/usr/bin/env bash
# What each lever of prepare's freeze is worth on a small server: generated rows only. Prints one JSON line per round.
# The ring of a VACUUM is at most an eighth of shared_buffers, so '1GB' and '16GB' are both 256 MB here (shared_buffers 2 GB) and only the direction carries over.
set -uo pipefail
q() { psql "$LEGION_TEST_PG_DSN" -X -q -v ON_ERROR_STOP=1 -At "$@"; }
now() { date +%s.%N; }
since() { awk -v a="$1" -v b="$(now)" 'BEGIN { printf "%.1f", b - a }'; }
q -c "select version()" -c "select name, setting, unit from pg_settings where name in ('shared_buffers','fsync','synchronous_commit','full_page_writes','wal_level','wal_compression','max_wal_size','checkpoint_timeout','data_checksums','vacuum_buffer_usage_limit','io_method','io_workers','effective_io_concurrency','maintenance_io_concurrency','wal_buffers','autovacuum') order by 1" || exit 1
q -c "create extension if not exists pg_visibility" || exit 1
T=(t1 t2 t3 t4) ROWS=${ROWS:-1300000}
# Each table: 1.3 GB, all of it in the table itself. An index is built before the first clean-up, as the multiply builds them: its scan marks the rows, so that
# the first clean-up no longer writes each page whole and freezes none. Without that scan (the first try, freeze2) a plain VACUUM froze every page.
t0=$(now)
for i in 1 2 3 4; do
  q -c "create table s$i (id bigint, note text, body text)" -c "alter table s$i alter body set storage plain" \
    -c "insert into s$i select g, repeat(md5(g::text), 6), (select string_agg(md5(g::text || k::text), '') from generate_series(1, 24) k) from generate_series(1, $ROWS) g" &
done; wait
echo "sources made in $(since "$t0") s: $(q -c "select pg_size_pretty(sum(pg_total_relation_size(c.oid))) from pg_class c where relname like 's_' and relkind = 'r'")"
stat() { q -c "select json_build_object('wal', pg_current_wal_insert_lsn() - '0/0', 'syncs', (select sum(fsyncs) from pg_stat_io where object = 'wal'), 'sync_ms', (select sum(fsync_time) from pg_stat_io where object = 'wal'),
  'vac_read', (select sum(read_bytes) from pg_stat_io where context = 'vacuum' and object = 'relation'), 'vac_written', (select sum(write_bytes) from pg_stat_io where context = 'vacuum' and object = 'relation'),
  'vac_read_ms', (select sum(read_time) from pg_stat_io where context = 'vacuum' and object = 'relation'), 'vac_write_ms', (select sum(write_time) from pg_stat_io where context = 'vacuum' and object = 'relation'))"; }
frozen() { q -c "select round(100.0 * sum((select count(*) filter (where all_frozen) from pg_visibility_map(r))) / sum(pg_relation_size(r) / 8192)) from (select c.oid::regclass r from pg_class c where relname in ('t1','t2','t3','t4')
  union all select c.reltoastrelid::regclass from pg_class c where relname in ('t1','t2','t3','t4')) x"; }
side() { # N SQL: the statement on each table, N at once
  local n=$1 sql=$2
  if ((n == 1)); then q -c "$sql t1, t2, t3, t4"; else printf '%s\n' "${T[@]}" | xargs -P "$n" -I{} psql "$LEGION_TEST_PG_DSN" -X -q -v ON_ERROR_STOP=1 -c "$sql {}"; fi
}
round() { # NAME FIRST N FREEZE
  local name=$1 first=$2 n=$3 sql=$4 a b t first_s before freeze_s check_s
  q -c "drop table if exists t1, t2, t3, t4"
  for i in 1 2 3 4; do q -c "create table t$i (like s$i)" -c "alter table t$i alter body set storage plain" -c "insert into t$i select * from s$i" & done; wait
  q -c checkpoint
  for i in 1 2 3 4; do q -c "create index on t$i (id)" & done; wait
  q -c checkpoint
  t=$(now); side 4 "$first" || return 1; first_s=$(since "$t")
  before=$(frozen); q -c checkpoint -c "select pg_stat_force_next_flush()" >/dev/null
  a=$(stat); t=$(now); side "$n" "$sql" || return 1; freeze_s=$(since "$t")
  t=$(now); q -c checkpoint; check_s=$(since "$t"); sleep 1; b=$(stat)
  jq -nc --arg name "$name" --argjson a "$a" --argjson b "$b" --arg f "$first_s" --arg z "$freeze_s" --arg c "$check_s" --arg before "$before" --arg after "$(frozen)" \
    '{round: $name, first_vacuum_s: ($f | tonumber), freeze_s: ($z | tonumber), checkpoint_s: ($c | tonumber), both_s: (($z | tonumber) + ($c | tonumber)), frozen_before_pct: $before, frozen_after_pct: $after}
     + ($b | with_entries(.value = ((.value // 0) - ($a[.key] // 0) | round)))'
}
for rep in 1 2; do
  round "$rep today" 'vacuum' 1 'vacuum (freeze, analyze)'
  round "$rep freeze in the first clean-up" 'vacuum (freeze)' 1 'vacuum (freeze, analyze)'
  round "$rep ring 64MB" 'vacuum' 1 "vacuum (freeze, analyze, buffer_usage_limit '64MB')"
  round "$rep ring 1GB (256 MB here)" 'vacuum' 1 "vacuum (freeze, analyze, buffer_usage_limit '1GB')"
  round "$rep no ring" 'vacuum' 1 'vacuum (freeze, analyze, buffer_usage_limit 0)'
  round "$rep two at once" 'vacuum' 2 'vacuum (freeze, analyze)'
  round "$rep four at once" 'vacuum' 4 'vacuum (freeze, analyze)'
  round "$rep four at once, no ring" 'vacuum' 4 'vacuum (freeze, analyze, buffer_usage_limit 0)'
done
# The words of a VERBOSE run, from which prepare's log takes each table's seconds and bytes.
q -c "drop table if exists t1, t2, t3, t4" -c "create table t1 (like s1)" -c "insert into t1 select * from s1 limit 2000"
q -c 'vacuum (freeze, analyze, verbose) t1' 2>&1 | cut -c1-200
echo "ended after $(since "$t0") s"
