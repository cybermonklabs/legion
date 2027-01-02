#!/bin/bash
# last7.sh <T|V|N|S|D|F|G>: one group at the commit in head, as <group>16; each waits until the one before it has handed over
D=/legion/scratch/tmp/rq; cd $D; E=packages/envoy/internal/dispatch; C=packages/envoy/cmd/dispatch; L=packages/envoy/loadtest; g=$1
lab() { python3 -I labels.py $(cat head) "$@"; }
case $g in
T) bash after.sh V16 bash again.sh T16 bash group.sh T T16;;
V) bash again.sh V16 bash group.sh V V16;;
N) mapfile -t S < <(lab $E/refs packages/envoy/cmd/dispatch-seed | sort -u); for x in loadtest_test loadtest_postgres_test loadtest_dispatch_db_test loadtest_seed_db_test; do S+=(//$L:$x); done
   S+=(//$C:dispatch_previous_schema_test //packages/envoy:squawk_migrations //packages/envoy:edited_migrations //:gazelle_test //:changelog_fragments_test //packages/envoy/checks/dead-code:deadcode_test //packages/envoy/checks/dead-code:unused_test)
   bash after.sh T16 bash again.sh N16 bash some.sh N16 "${S[@]}";;
S) mapfile -t S < <(lab $E/store | grep -v calibration | grep -v store_down_files | sort -u); bash after.sh N16 bash again.sh S16 bash some.sh S16 "${S[@]}";;
D) bash after.sh S16 bash again.sh D16 bash group2.sh D D16;;
F) mapfile -t S < <(lab $E/api/tests/{asks,conversations,documents,graph} $E/asks | sort -u); bash after.sh D16 bash again.sh F16 bash some.sh F16 "${S[@]}";;
G) mapfile -t S < <(lab $E/api/tests/{rest,routes,search,roundtrips} | sort -u); bash after.sh F16 bash again.sh G16 bash some.sh G16 "${S[@]}";;
esac
echo "ran at $(head -1 head)"; python3 -I fails.py ${g}16.log 2>/dev/null | tail -30 | cut -c1-260
[ $g = T ] && bash cases.sh T16
exit 0
