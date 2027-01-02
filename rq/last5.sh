#!/bin/bash
# last5.sh <T|V|N|S|D|F|G>: one group at the commit in head, as <group>14; each waits until the one before it has handed over
D=/legion/scratch/tmp/rq; cd $D; E=packages/envoy/internal/dispatch; C=packages/envoy/cmd/dispatch; L=packages/envoy/loadtest; g=$1
lab() { python3 -I labels.py $(cat head) "$@"; }
case $g in
T) bash again.sh T14 bash group.sh T T14;;
V) bash after.sh T14 bash again.sh V14 bash group.sh V V14;;
N) mapfile -t S < <(lab $E/refs packages/envoy/cmd/dispatch-seed | sort -u); for x in loadtest_test loadtest_postgres_test loadtest_dispatch_db_test loadtest_seed_db_test; do S+=(//$L:$x); done
   S+=(//$C:dispatch_previous_schema_test //packages/envoy:squawk_migrations //packages/envoy:edited_migrations //:gazelle_test //:changelog_fragments_test //packages/envoy/checks/dead-code:deadcode_test //packages/envoy/checks/dead-code:unused_test)
   bash after.sh V14 bash again.sh N14 bash some.sh N14 "${S[@]}";;
S) mapfile -t S < <(lab $E/store | grep -v calibration | grep -v store_down_files | sort -u); bash after.sh N14 bash again.sh S14 bash some.sh S14 "${S[@]}";;
D) bash after.sh S14 bash again.sh D14 bash group2.sh D D14;;
F) mapfile -t S < <(lab $E/api/tests/{asks,conversations,documents,graph} $E/asks | sort -u); bash after.sh D14 bash again.sh F14 bash some.sh F14 "${S[@]}";;
G) mapfile -t S < <(lab $E/api/tests/{rest,routes,search,roundtrips} | sort -u); bash after.sh F14 bash again.sh G14 bash some.sh G14 "${S[@]}";;
esac
echo "ran at $(head -1 head)"; python3 -I fails.py ${g}14.log 2>/dev/null | tail -30 | cut -c1-260
[ $g = T ] && bash cases.sh T14
exit 0
