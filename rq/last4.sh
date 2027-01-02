#!/bin/bash
# last4.sh <T|V|N|S|D|F|G>: one group at the commit in head, as <group>13; each waits until the one before it has handed over
D=/legion/scratch/tmp/rq; cd $D; E=packages/envoy/internal/dispatch; C=packages/envoy/cmd/dispatch; L=packages/envoy/loadtest; g=$1
lab() { python3 -I labels.py $(cat head) "$@"; }
case $g in
T) bash again.sh T13 bash group.sh T T13;;
V) bash after.sh T13 bash again.sh V13 bash group.sh V V13;;
N) mapfile -t S < <(lab $E/refs); for x in loadtest_test loadtest_postgres_test loadtest_dispatch_db_test loadtest_seed_db_test; do S+=(//$L:$x); done
   S+=(//$C:dispatch_previous_schema_test //packages/envoy:squawk_migrations //packages/envoy:edited_migrations //:gazelle_test //:changelog_fragments_test //packages/envoy/checks/dead-code:deadcode_test //packages/envoy/checks/dead-code:unused_test)
   bash after.sh V13 bash again.sh N13 bash some.sh N13 "${S[@]}";;
S) mapfile -t S < <(lab $E/store | grep -v calibration | grep -v store_down_files | sort -u); bash after.sh N13 bash again.sh S13 bash some.sh S13 "${S[@]}";;
D) bash after.sh S13 bash again.sh D13 bash group2.sh D D13;;
F) mapfile -t S < <(lab $E/api/tests/{asks,conversations,documents,graph} $E/asks | sort -u); bash after.sh D13 bash again.sh F13 bash some.sh F13 "${S[@]}";;
G) mapfile -t S < <(lab $E/api/tests/{rest,routes,search,roundtrips} | sort -u); bash after.sh F13 bash again.sh G13 bash some.sh G13 "${S[@]}";;
esac
echo "ran at $(head -1 head)"; python3 -I fails.py ${g}13.log 2>/dev/null | tail -30 | cut -c1-260
[ $g = T ] && bash cases.sh T13
exit 0
