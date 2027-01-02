#!/bin/bash
# last3.sh <D|F|G|S|V>: one group at the newest head, as <group>11; each waits until the one before it has handed over
D=/legion/scratch/tmp/rq; cd $D; E=packages/envoy/internal/dispatch; C=packages/envoy/cmd/dispatch; L=packages/envoy/loadtest; g=$1
lab() { python3 -I labels.py $(cat head) "$@"; }
case $g in
D) bash after.sh N10 bash again.sh D11 bash group2.sh D D11;;
F) mapfile -t S < <(lab $E/api/tests/{asks,conversations,documents,graph} $E/asks | sort -u); bash after.sh D11 bash again.sh F11 bash some.sh F11 "${S[@]}";;
G) mapfile -t S < <(lab $E/api/tests/{rest,routes,search,roundtrips} | sort -u); bash after.sh F11 bash again.sh G11 bash some.sh G11 "${S[@]}";;
S) mapfile -t S < <(lab $E/store | grep -v calibration | grep -v store_down_files | sort -u); bash after.sh G11 bash again.sh S11 bash some.sh S11 "${S[@]}";;
V) bash after.sh S11 bash again.sh V11 bash group.sh V V11;;
esac
python3 -I fails.py ${g}11.log 2>/dev/null | tail -30 | cut -c1-260
exit 0
