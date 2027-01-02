#!/bin/bash
# The closes of INFRA-10403's head in one Job, on copies of the seeded databases of the earlier comparison.
set -eu
failed=0; root=$PWD; bins=$(mktemp -d); out=/work/compare; mkdir -p $bins $out
lscpu | grep -E 'Model name|^CPU\(s\)|MHz' || true; nproc
(cd packages/envoy && go test -vet=off -tags testhooks -c -o $bins/probe-head ./internal/dispatch/api/tests/closeprobe)
export PGHOST=127.0.0.1 PGPORT=5432 PGUSER=postgres PGPASSWORD=ci
psql -Xqc "create role legion_test superuser login" postgres || true
psql -Xq -f "$RT_INPUTS/roles.sql" postgres || true
psql -XAtc "select name||'='||setting from pg_settings where name in ('fsync','full_page_writes','synchronous_commit','shared_buffers','jit','max_connections')" postgres
for n in 1 10; do
  createdb order_x$n; pg_restore -j 4 --no-owner -d order_x$n "$RT_INPUTS/order_x$n.dump" 2> $out/restore-$n.err || true
  echo "restore of order_x$n: $(grep -c 'error:' $out/restore-$n.err || true) errors"; sed -n 1,6p $out/restore-$n.err
  psql -Xqc 'vacuum analyze' order_x$n
  psql -XAtc "select 'issues '||count(*)||' in order_x$n' from issues" order_x$n
done
row() { # row <tag> <1|10> <closes> <rate>
  local tag=$1 size=$2 closes=$3 rate=$4 db=row_$1
  createdb -T order_x$size $db
  echo "== $tag head size $size closes $closes rate $rate $(date -u +%H:%M:%S)"
  (cd $root/packages/envoy/internal/dispatch/api/tests/closeprobe && PUBLISHERS=1 ORDER_DB=$db CLOSES=$closes RATE=$rate timeout 1500 $bins/probe-head -test.run 'TestOrderProbe$' -test.count=1 -test.timeout 24m) > $out/row-$tag.log 2>&1 || { echo "the row ended with $?"; failed=1; }
  grep -E '^(ORDER|ALONE|BESIDE|---|FAIL|PASS|panic)|probe_test.go' $out/row-$tag.log | grep -v 'storetest: disp' | sed "s/$db/head x$size/" | cut -c1-260
  bash $root/scratch-compare/judge.sh $out/row-$tag.log $closes || failed=1
  dropdb --force $db
}
row a1 1 60 1; row a2 1 60 8; row a3 10 60 1; row a4 10 60 8
row c1 1 60 16; row c2 10 60 16; row c3 1 60 16; row c4 10 60 16
echo "== done $(date -u +%H:%M:%S)"
exit $failed
