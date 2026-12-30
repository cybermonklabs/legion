# seeds.sh SEED...: what the host hears on both libraries, 20,000 orders for each seed, one process at a time.
O=/legion/scratch/tmp/core62/topics/r2; cd /legion/scratch/tmp/infra9024-r12.Vz7asB/topics/packages/envoy/nativeclient
for b in "one-3 new" "sb-3 old"; do set -- $b "$@"; bin=$1 name=$2; shift 2; HEARD=$O/heard-$name.jsonl SEEDS="$*" ORDERS=20000 GOMAXPROCS=1 $O/$bin.test -test.run 'TestHeard$' -test.timeout 50m | tail -1; done
python3 $O/heard.py > $O/heard-seeds.txt; python3 $O/knows.py > $O/knows-seeds.txt; python3 $O/lastword.py > $O/lastword-seeds.txt; head -3 $O/heard-seeds.txt | cut -c1-200; head -3 $O/knows-seeds.txt; head -3 $O/lastword-seeds.txt | cut -c1-400
