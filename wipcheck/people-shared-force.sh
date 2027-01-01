#!/usr/bin/env bash
# people-shared-force.sh: planner settings under which a limited subquery stands on the inner side of a nested loop
set -uo pipefail
U="${BROKER_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}"
M=packages/envoy/internal/cipher/logindb/migrations
D=$(python3 -I - "$U" <<'P'
import sys, urllib.parse as u
p = u.urlsplit(sys.argv[1]); print(u.urlunsplit(p._replace(path="/force_base")))
P
)
psql "$U" -Xqc 'create database force_base'
for f in $(ls $M/*.up.sql | sort); do psql "$D" -Xq -v ON_ERROR_STOP=1 -f "$f" || exit 1; done
psql "$D" -Xq -v ON_ERROR_STOP=1 -c "insert into session_paths (session, path, link, set_at, used_at) select 'ses_'||i, 'legacy', i::text, now(), now() - interval '34 days' + i * interval '1 second' from generate_series(1, 1500) i" \
  -c "insert into session_lists (session, id, access, projects, identity, ends_at) select 'ses_'||i, i::text, 'person', '{ACME}', 'person:example', now() - interval '1 hour' + i * interval '1 second' from generate_series(1, 1500) i"
A="set enable_hashjoin=off; set enable_mergejoin=off; set enable_material=off; set enable_memoize=off;"
B="$A set enable_indexscan=off; set enable_bitmapscan=off; set enable_indexonlyscan=off;"
C="$B set enable_hashagg=off;"
E="$A set enable_hashagg=off; set enable_sort=off;"
for table in session_paths session_lists; do
  if [ $table = session_paths ]; then over="not (p.path <> 'legacy' or p.used_at > clock_timestamp() - interval '792 hours')"; ord=p.used_at; else over="p.ends_at <= clock_timestamp()"; ord=p.ends_at; fi
  pick="from $table p where $over order by $ord limit \$1 for update skip locked"
  for mode in force_generic_plan force_custom_plan; do for stats in never analyzed; do for s in none A B C E; do
    case $s in none) set_="" ;; A) set_=$A ;; B) set_=$B ;; C) set_=$C ;; E) set_=$E ;; esac
    for f in tree array ctid cte; do
      case $f in
        tree) q="delete from $table where session in (select p.session $pick)" ;;
        array) q="delete from $table where session = any(array(select p.session $pick))" ;;
        ctid) q="delete from $table where ctid = any(array(select p.ctid $pick))" ;;
        cte) q="with over as materialized (select p.session $pick) delete from $table t using over where t.session = over.session" ;;
      esac
      an=""; [ $stats = analyzed ] && an="analyze $table;"
      echo "$set_ set plan_cache_mode=$mode; begin; $an prepare d(bigint) as $q; explain (analyze, costs off, timing off, buffers off) execute d(1000); select 'left='||count(*) from $table; rollback;" > /tmp/force.sql
      psql "$D" -XAtq -f /tmp/force.sql > /tmp/force.out 2>&1
      echo "FORCE $table $mode $stats set=$s form=$f deleted=$(sed -n 's/^left=//p' /tmp/force.out | awk '{print 1500-$1}') ms=$(sed -n 's/^Execution Time: \(.*\) ms/\1/p' /tmp/force.out) locks=$(grep -o 'LockRows.*' /tmp/force.out | tr '\n' ' ') $(grep ERROR /tmp/force.out)"
      [ $f = tree ] && grep -E -- '->' /tmp/force.out | cut -c1-120 | sed 's/^/    /'
    done
  done; done; done
done
echo FORCE_DONE
