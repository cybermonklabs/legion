#!/usr/bin/env bash
# people-shared-sweep.sh: the forms of the two clean-ups on a plan kept from a nearly empty table, and on a fresh one
set -uo pipefail
U="${BROKER_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}"
psql "$U" -XAtc 'select version()'
M=packages/envoy/internal/cipher/logindb/migrations
at() { python3 -I - "$U" "$1" <<'P'
import sys, urllib.parse as u
p = u.urlsplit(sys.argv[1]); print(u.urlunsplit(p._replace(path="/" + sys.argv[2])))
P
}
psql "$U" -Xqc 'create database sweep_base'
for f in $(ls $M/*.up.sql | sort); do psql "$(at sweep_base)" -Xq -v ON_ERROR_STOP=1 -f "$f" || exit 1; done
psql "$(at sweep_base)" -Xq -v ON_ERROR_STOP=1 -c 'alter table session_paths set (autovacuum_enabled = false)' -c 'alter table session_lists set (autovacuum_enabled = false)'
for table in session_paths session_lists; do
  if [ $table = session_paths ]; then
    over="p.path = 'legacy' and p.used_at <= clock_timestamp() - interval '792 hours'"; over="not (p.path <> 'legacy' or p.used_at > clock_timestamp() - interval '792 hours')"; ord=p.used_at
    add() { echo "insert into session_paths (session, path, link, set_at, used_at) select 'ses_$1_'||md5(i::text), 'legacy', md5(i::text), now(), now() - interval '$2' + i * interval '1 millisecond' from generate_series(1, $3) i;"; }
    old='34 days' new='1 hour'
  else
    over="p.ends_at <= clock_timestamp()"; ord=p.ends_at
    add() { echo "insert into session_lists (session, id, access, projects, identity, ends_at) select 'ses_$1_'||md5(i::text), md5(i::text), 'person', '{ACME}', 'person:example', now() - interval '$2' + i * interval '1 millisecond' from generate_series(1, $3) i;"; }
    old='1 hour' new='-10 days'
  fi
  pick="from $table p where $over order by $ord limit \$1"; lock="for update skip locked"
  declare -A form=(
    [1main]="delete from $table p where p.session in (select p.session $pick) and $over"
    [2tree]="delete from $table where session in (select p.session $pick $lock)"
    [3array]="delete from $table where session = any(array(select p.session $pick $lock))"
    [4ctid]="delete from $table where ctid = any(array(select p.ctid $pick $lock))"
    [5cte]="with over as materialized (select p.session $pick $lock) delete from $table t using over where t.session = over.session"
  )
  for alive in 0 200000; do for stats in analyzed never; do for plan in kept fresh; do for f in 1main 2tree 3array 4ctid 5cte; do
    psql "$U" -Xqc 'drop database if exists sweep_run' -c 'create database sweep_run template sweep_base' >/dev/null
    { echo '\set ON_ERROR_STOP 0'; echo "set statement_timeout = '60s';"
      add few "$new" 20; [ $stats = analyzed ] && echo "analyze $table;"
      echo "prepare d(bigint) as ${form[$f]};"
      for i in 1 2 3 4 5 6 7; do echo 'execute d(1000);'; done
      echo "select 'generic_plans='||generic_plans from pg_prepared_statements where name = 'd';"
      add over "$old" 43400; [ $alive = 0 ] || add alive "$new" $alive
      [ $plan = fresh ] && echo "set plan_cache_mode = force_custom_plan;"
      echo 'begin;'; echo 'explain (analyze, costs off, timing off, buffers off) execute d(1000);'
      echo "select 'left='||count(*) from $table p where $over;"; echo 'rollback;'
    } > /tmp/sweep.sql
    psql "$(at sweep_run)" -XAtq -f /tmp/sweep.sql > /tmp/sweep.out 2>&1
    printf 'SWEEP %s alive=%s stats=%s plan=%s form=%s %s ms=%s deleted=%s\n' $table $alive $stats $plan $f "$(grep -o 'generic_plans=.*' /tmp/sweep.out)" "$(sed -n 's/^Execution Time: \(.*\) ms/\1/p' /tmp/sweep.out)" "$(sed -n 's/^left=//p' /tmp/sweep.out | awk '{print 43400-$1}')"
    [ $alive = 0 ] && grep -E -- '->|^Delete|InitPlan|SubPlan|CTE|Cond|Filter:|ERROR|Removed' /tmp/sweep.out | cut -c1-170 | sed 's/^/    /'
    grep -h ERROR /tmp/sweep.out | sed -n 1p
  done; done; done; done
  unset form
done
echo SWEEP_DONE
