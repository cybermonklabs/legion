#!/usr/bin/env bash
# finish-c75a.sh: fetches the last archives of the round at c75a7308, checks every named test in them and writes the four records' text; records nothing.
set -uo pipefail
W=$(cat /legion/scratch/tmp/infra9586-tester-current); S=c75a7308; H=c75a7308b349b9ac117e0598d5f144d96d154b7d
for p in main faults labels roll-exact; do grep -q 'stored as gs' $W/logs/$S-$p.log || { echo "$p has not ended"; exit 1; }; [ -d $W/arch/$S/$p ] || bash $W/fetch.sh $W/logs/$S-$p.log $W/arch/$S/$p | cut -c1-110; done
timeout 200 python3 $W/rec/mkc75a.py $H 2>&1 | cut -c1-260
