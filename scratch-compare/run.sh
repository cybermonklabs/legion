#!/bin/bash
# The comparison of INFRA-10403 in one Job: the probes of two commits on copies of the same seeded databases.
set -eu
root=$PWD; bins=$(mktemp -d); out=/work/compare; mkdir -p $bins
lscpu | grep -E 'Model name|^CPU\(s\)|MHz' || true; nproc
(cd packages/envoy && go test -vet=off -tags testhooks -c -o $bins/probe-head ./internal/dispatch/api/tests/closeprobe &&
  go test -vet=off -tags testhooks,multiprocess -c -o $bins/takeover ./cmd/dispatch && go build -tags testhooks -o $bins/envoy-dispatch ./cmd/dispatch)
(cd "$RT_SECOND_ROOT/packages/envoy" && go test -vet=off -tags testhooks -c -o $bins/probe-base ./internal/dispatch/api/tests/closeprobe)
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
row() { # row <tag> <head|base> <1|10> <closes> <rate> [sample]
  local tag=$1 side=$2 size=$3 closes=$4 rate=$5 dir=$root pubs=1 db=row_$1
  [ $side = base ] && dir=$RT_SECOND_ROOT pubs=0
  createdb -T order_x$size $db
  echo "== $tag $side size $size closes $closes rate $rate $(date -u +%H:%M:%S)"
  if [ -n "${6:-}" ]; then SAMPLE_DSN=postgresql://postgres:ci@127.0.0.1:5432/postgres python3 -I $root/scratch-compare/locksample.py $db 60 $out/locks-$tag.raw > $out/locks-$tag.txt & fi
  (cd $dir/packages/envoy/internal/dispatch/api/tests/closeprobe && PUBLISHERS=$pubs ORDER_DB=$db CLOSES=$closes RATE=$rate timeout 1500 $bins/probe-$side -test.run 'TestOrderProbe$' -test.count=1 -test.timeout 24m) > $out/row-$tag.log 2>&1 || echo "the row ended with $?"
  wait; grep -E '^(ORDER|ALONE|BESIDE|---|FAIL|PASS|panic)|probe_test.go' $out/row-$tag.log | grep -v 'storetest: disp' | sed "s/$db/$side x$size/" | cut -c1-260
  [ -n "${6:-}" ] && cat $out/locks-$tag.txt
  dropdb --force $db
}
takeover() {
  createdb -T order_x10 row_take
  psql -Xqc "update projects set owner = (select min(email) from people where member_kind = 'full') where owner is null" row_take
  (cd $root/packages/envoy/cmd/dispatch && TAKEOVER_SERVER_BINARY=$bins/envoy-dispatch ORDER_DB=row_take timeout 1200 $bins/takeover -test.run 'TestTakeoverProbe$' -test.count=1 -test.timeout 19m) > $out/takeover.log 2>&1 || echo "the takeover ended with $?"
  grep -E '^(TAKEOVER|---|FAIL|PASS|panic)|takeover_probe_test.go' $out/takeover.log | cut -c1-260
}
[ "${ONLY:-}" = takeover ] && { takeover; grep -o '"severity":"ERROR".*' $out/takeover.log | cut -c1-400 | tail -5; echo "== done $(date -u +%H:%M:%S)"; exit 0; }
row a1 head 1 60 1; row b1 base 1 60 1; row a2 head 1 60 8; row b2 base 1 60 8
row a3 head 10 60 1; row a4 head 10 60 8
takeover
row c1 head 1 60 1; row c2 head 1 60 8 sample; row c3 head 10 60 1; row c4 head 10 60 8 sample
row b3 base 10 5 0
echo "== done $(date -u +%H:%M:%S)"
