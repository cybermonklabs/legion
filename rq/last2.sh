#!/bin/bash
# last2.sh <T|N|D|F|G|S|V>: one group at the newest head, as <group>10; each waits until the one before it has handed over
D=/legion/scratch/tmp/rq; cd $D; E=packages/envoy/internal/dispatch; C=packages/envoy/cmd/dispatch; L=packages/envoy/loadtest; g=$1
lab() { python3 -I labels.py $(cat head) "$@"; }
case $g in
T) bash again.sh T10 bash group.sh T T10;;
N) mapfile -t S < <(lab $E/refs); for x in loadtest_test loadtest_postgres_test loadtest_dispatch_db_test loadtest_seed_db_test; do S+=(//$L:$x); done
   S+=(//$C:dispatch_previous_schema_test //packages/envoy:squawk_migrations //packages/envoy:edited_migrations //:gazelle_test //:changelog_fragments_test //packages/envoy/checks/dead-code:deadcode_test //packages/envoy/checks/dead-code:unused_test)
   bash after.sh T10 bash again.sh N10 bash some.sh N10 "${S[@]}";;
D) bash after.sh N10 bash again.sh D10 bash group2.sh D D10;;
F) mapfile -t S < <(lab $E/api/tests/{asks,conversations,documents,graph} $E/asks | sort -u); bash after.sh D10 bash again.sh F10 bash some.sh F10 "${S[@]}";;
G) mapfile -t S < <(lab $E/api/tests/{rest,routes,search,roundtrips} | sort -u); bash after.sh F10 bash again.sh G10 bash some.sh G10 "${S[@]}";;
S) mapfile -t S < <(lab $E/store | grep -v calibration | grep -v store_down_files | sort -u); bash after.sh G10 bash again.sh S10 bash some.sh S10 "${S[@]}";;
V) bash after.sh S10 bash again.sh V10 bash group.sh V V10;;
esac
python3 -I fails.py ${g}10.log 2>/dev/null | tail -30 | cut -c1-260
[ $g = T ] && bash cases.sh T10
exit 0
