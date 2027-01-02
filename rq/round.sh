#!/bin/bash
# round.sh <round> <head before> <T|N|D|E|R|V>: once the head has moved on from <head before>, one group of this round
D=/legion/scratch/tmp/rq; cd $D; r=$1; old=$2; g=$3
for k in $(seq 90); do [ "$(cat head)" != "$old" ] && break; sleep 5; done
[ "$(cat head)" != "$old" ] || { echo "the head did not move: nothing started"; exit 9; }
case $g in
T) exec bash again.sh T$r bash group.sh T T$r;;
N) prev=T; L=packages/envoy/loadtest; E=packages/envoy/internal/dispatch; mapfile -t S < <(python3 -I labels.py $(cat head) $E/refs); for x in loadtest_test loadtest_postgres_test loadtest_dispatch_db_test loadtest_seed_db_test; do S+=(//$L:$x); done; S+=(//packages/envoy/cmd/dispatch:dispatch_previous_schema_test //packages/envoy:squawk_migrations //packages/envoy:edited_migrations //:gazelle_test //:changelog_fragments_test //packages/envoy/checks/dead-code:deadcode_test //packages/envoy/checks/dead-code:unused_test); exec bash after.sh $prev$r bash again.sh N$r bash some.sh N$r "${S[@]}";;
D) exec bash after.sh N$r bash again.sh D$r bash group2.sh D D$r;;
E) exec bash after.sh D$r bash again.sh E$r bash group2.sh E E$r;;
S) E=packages/envoy/internal/dispatch; mapfile -t S < <(python3 -I labels.py $(cat head) $E/store | grep -v calibration); for n in 1 2 3 4 5 6 7 8; do S+=(//$E/store:store_down_files_${n}_test); done; exec bash after.sh N$r bash again.sh S$r bash some.sh S$r $(printf "%s\n" "${S[@]}" | sort -u);;
V) exec bash after.sh E$r bash again.sh V$r bash group.sh V V$r;;
esac
