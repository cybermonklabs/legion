#!/bin/bash
# last.sh <T|O|N|S|W|E|V> [release]: one group of the last round at the head; each waits until the one before it has handed over
D=/legion/scratch/tmp/rq; cd $D; E=packages/envoy/internal/dispatch; C=packages/envoy/cmd/dispatch; L=packages/envoy/loadtest; g=$1; rm -f ${g}9.out ${g}9.log
lab() { python3 -I labels.py $(cat head) "$@"; }
case $g in
T) bash again.sh T9 bash group.sh T T9;;
O) bash after.sh T9 bash again.sh O9 bash older.sh O9 $2;;
N) mapfile -t S < <(lab $E/refs); for x in loadtest_test loadtest_postgres_test loadtest_dispatch_db_test loadtest_seed_db_test; do S+=(//$L:$x); done
   S+=(//$C:dispatch_previous_schema_test //packages/envoy:squawk_migrations //packages/envoy:edited_migrations //:gazelle_test //:changelog_fragments_test //packages/envoy/checks/dead-code:deadcode_test //packages/envoy/checks/dead-code:unused_test)
   bash after.sh O9 bash again.sh N9 bash some.sh N9 "${S[@]}";;
S) mapfile -t S < <(lab $E/store | grep -v calibration | grep -v store_down_files | sort -u); bash after.sh N9 bash again.sh S9 bash some.sh S9 "${S[@]}";;
W) S=(); for n in 1 2 3 4 5 6 7 8 9 10; do S+=(//$E/store:store_down_files_${n}_test); done; bash after.sh S9 bash again.sh W9 bash some.sh W9 "${S[@]}";;
E) mapfile -t S < <({ lab $E/upkeep; lab $C | grep -E ':(dispatch_test(_shard_[0-9]+)?|dispatch_memory_test|dispatch_multiprocess_test)$'; echo //$C:dispatch_alone_test; lab $C-seed; } | sort -u); bash after.sh W9 bash again.sh E9 bash some.sh E9 "${S[@]}";;
V) bash after.sh E9 bash again.sh V9 bash group.sh V V9;;
esac
python3 -I fails.py ${g}9.log 2>/dev/null | tail -25 | cut -c1-240
