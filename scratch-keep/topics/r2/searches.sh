# searches.sh ORDERS SEED...: the table, the slow orders and three events deep, all from one-all.test.
O=/legion/scratch/tmp/core62/topics/r2; n=$1; shift; cd /legion/scratch/tmp/infra9024-r12.Vz7asB/topics/packages/envoy/nativeclient; export GOMAXPROCS=4 GOMEMLIMIT=2GiB
$O/one-all.test -test.run TestContention -test.v 2>&1 | grep -v '^=== ' | sed -E 's/^ *zz_[a-z_]*_test.go:[0-9]+: //' | cut -c1-420
for s in "$@"; do echo "== seed $s"; $O/one-all.test -test.run TestFollows_RandomOrdersWithSlowSaves -slow-follow-orders $n -slow-follow-seed $s -test.timeout 30m -test.v 2>&1 | grep -E '^--- |_test.go' | cut -c1-900; done
echo "== three events"; THREE=1 $O/one-all.test -test.run TestFollows_EveryOrderOfAFewEvents -test.timeout 50m -test.v > $O/three.log 2>&1; grep -E '^\s*--- FAIL|_test.go:[0-9]+: [^0-9]|^(PASS|FAIL|panic)' $O/three.log | cut -c1-330; grep -oE '[0-9]+ orders played' $O/three.log | awk '{s+=$1} END {print s" orders"}'
